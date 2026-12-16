// Command policyd is MX Sentinel's Postfix policy delegation service. Postfix consults it at
// RCPT TO (check_policy_service) and it answers REJECT for mail that must not leave the relay
// — suspended senders, suppressed recipients, DSN loops back to the submitting server, and
// spam-sink domains — or DUNNO for everything else. See internal/policy for the checks.
//
// FAIL OPEN, ALWAYS: mail delivery must never depend on MX Sentinel being up. Postfix is
// configured with smtpd_policy_service_default_action = DUNNO, so if policyd is down or slow
// mail flows exactly as before. policyd itself answers DUNNO until its first successful load,
// and keeps serving the last good state if a reload fails.
//
// Wire it up on the relay host (deploy/postfix/policyd.cf):
//
//	smtpd_recipient_restrictions = reject_unknown_recipient_domain,
//	    check_policy_service { inet:127.0.0.1:10040, timeout=3s, default_action=DUNNO }
//
// Env:
//
//	MXS_POLICY_LISTEN         listen address (default :10040)
//	MXS_POLICY_SUSPENSION     off | dryrun | enforce (default enforce — each suspension row
//	                          still carries its own mode; abused writes dry-run rows by default)
//	MXS_POLICY_SUPPRESSION    off | dryrun | enforce (default enforce)
//	MXS_POLICY_SUPPRESSION_CATEGORIES  comma list (default invalid_recipient)
//	MXS_POLICY_DSNLOOP        off | dryrun | enforce (default enforce)
//	MXS_POLICY_UNROUTABLE     off | dryrun | enforce (default enforce)
//	MXS_POLICY_DEADDOMAIN     off | dryrun | enforce (default enforce): recipient domains
//	                          whose mail servers refused/timed out every connection
//	MXS_POLICY_DEAD_MIN_MESSAGES  messages that must have failed to connect (default 3)
//	MXS_POLICY_DEAD_MIN_SPAN  first-to-last failure span required (default 12h)
//	MXS_POLICY_RELOAD         reload interval (default 60s; dead domains every 10m)
//	MXS_TELEMETRY_HASHKEY     must equal telemetryd's key, or suppression never matches
package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/zezekim/mxsentinel/internal/config"
	"github.com/zezekim/mxsentinel/internal/obs"
	"github.com/zezekim/mxsentinel/internal/policy"
	chstore "github.com/zezekim/mxsentinel/internal/store/clickhouse"
	pgstore "github.com/zezekim/mxsentinel/internal/store/postgres"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "policyd:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load(os.Getenv("MXS_CONFIG"))
	if err != nil {
		return err
	}
	log := obs.NewLogger("policyd", cfg.LogLevel)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pcfg := policy.Config{
		Suspension:  policy.ParseMode(os.Getenv("MXS_POLICY_SUSPENSION"), policy.Enforce),
		Suppression: policy.ParseMode(os.Getenv("MXS_POLICY_SUPPRESSION"), policy.Enforce),
		DSNLoop:     policy.ParseMode(os.Getenv("MXS_POLICY_DSNLOOP"), policy.Enforce),
		Unroutable:  policy.ParseMode(os.Getenv("MXS_POLICY_UNROUTABLE"), policy.Enforce),
		DeadDomain:  policy.ParseMode(os.Getenv("MXS_POLICY_DEADDOMAIN"), policy.Enforce),
		HashKey:     []byte(os.Getenv("MXS_TELEMETRY_HASHKEY")),
	}
	cats := splitList(envOr("MXS_POLICY_SUPPRESSION_CATEGORIES", "invalid_recipient"))
	reload := envDur("MXS_POLICY_RELOAD", 60*time.Second)
	listen := envOr("MXS_POLICY_LISTEN", ":10040")
	if len(pcfg.HashKey) == 0 {
		log.Warn("MXS_TELEMETRY_HASHKEY is empty; suppression matches only if telemetryd also runs without a key")
	}

	metrics := obs.NewMetrics()
	decisions := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "mxs_policy_decisions_total", Help: "Policy decisions by check and outcome.",
	}, []string{"check", "outcome"})
	loaded := prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "mxs_policy_state_entries", Help: "Entries in the loaded policy state.",
	}, []string{"kind"})
	metrics.Registry.MustRegister(decisions, loaded)
	srv := obs.NewServer(cfg.HTTPAddr, metrics, log)
	srv.Start()
	defer func() {
		sctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()

	var pg *pgstore.Store
	if err := obs.Retry(ctx, log, "postgres", 30, 2*time.Second, func() (e error) {
		pg, e = pgstore.New(ctx, cfg.Postgres)
		return
	}); err != nil {
		return err
	}
	defer pg.Close()

	// Dead recipient domains come from ClickHouse telemetry. It is optional: policyd starts
	// and serves without it, and the dead-domain check simply abstains until a load succeeds.
	var dead atomic.Pointer[map[string]string]
	if pcfg.DeadDomain != policy.Off {
		minMsgs := envInt("MXS_POLICY_DEAD_MIN_MESSAGES", 3)
		minSpan := envDur("MXS_POLICY_DEAD_MIN_SPAN", 12*time.Hour)
		go runDeadDomains(ctx, log, cfg, &dead, minMsgs, minSpan, loaded)
	}

	var state atomic.Pointer[policy.State]
	load := func() {
		lctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		st, err := loadState(lctx, pg, cats, state.Load())
		if err != nil {
			log.Error("reload policy state (failed parts keep their previous data)", "err", err)
		}
		if d := dead.Load(); d != nil {
			st.DeadDomains = *d
		}
		state.Store(st)
		loaded.WithLabelValues("suspensions").Set(float64(len(st.Suspensions)))
		loaded.WithLabelValues("suppressed").Set(float64(len(st.Suppressed)))
		log.Debug("policy state loaded", "suspensions", len(st.Suspensions), "suppressed", len(st.Suppressed))
	}
	load()
	go func() {
		t := time.NewTicker(reload)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				load()
			}
		}
	}()

	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	go func() { <-ctx.Done(); _ = ln.Close() }()
	srv.SetReady(true)
	log.Info("policyd listening", "addr", listen, "suspension", pcfg.Suspension, "suppression", pcfg.Suppression,
		"suppression_categories", cats, "dsn_loop", pcfg.DSNLoop, "unroutable", pcfg.Unroutable, "dead_domain", pcfg.DeadDomain)

	res := newCachedResolver()
	var wg sync.WaitGroup
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				wg.Wait()
				return nil
			}
			log.Warn("accept", "err", err)
			time.Sleep(100 * time.Millisecond)
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			serve(ctx, conn, log, pcfg, &state, res, decisions)
		}()
	}
}

// serve handles one Postfix connection; Postfix reuses it for many requests.
func serve(ctx context.Context, conn net.Conn, log *slog.Logger, pcfg policy.Config, state *atomic.Pointer[policy.State], res policy.Resolver, decisions *prometheus.CounterVec) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	for {
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Minute))
		req, err := policy.ReadRequest(r)
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
				log.Debug("read policy request", "err", err)
			}
			return
		}
		dctx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
		d := policy.Decide(dctx, pcfg, state.Load(), res, req)
		cancel()

		outcome := "pass"
		switch {
		case d.DryRun:
			outcome = "would_reject"
			log.Info("policy dry-run: would reject", "check", d.Check, "detail", d.Detail,
				"queue_id", req["queue_id"], "client", req["client_address"])
		case strings.HasPrefix(d.Action, "REJECT"):
			outcome = "reject"
			log.Info("policy reject", "check", d.Check, "detail", d.Detail,
				"queue_id", req["queue_id"], "client", req["client_address"])
		}
		check := d.Check
		if check == "" {
			check = "none"
		}
		decisions.WithLabelValues(check, outcome).Inc()

		_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if _, err := fmt.Fprintf(conn, "action=%s\n\n", d.Action); err != nil {
			return
		}
	}
}

// runDeadDomains connects to ClickHouse (retrying in the background, never blocking mail)
// and refreshes the dead-domain set every 10 minutes. A failed refresh keeps the last set.
func runDeadDomains(ctx context.Context, log *slog.Logger, cfg config.Config, dead *atomic.Pointer[map[string]string], minMsgs int, minSpan time.Duration, loaded *prometheus.GaugeVec) {
	var ch *chstore.Store
	for ch == nil {
		c, err := chstore.New(ctx, cfg.ClickHouse)
		if err == nil {
			ch = c
			break
		}
		log.Warn("clickhouse unavailable; dead-domain check abstains until it connects", "err", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(30 * time.Second):
		}
	}
	defer ch.Close()
	refresh := func() {
		qctx, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		ds, err := ch.DeadRecipientDomains(qctx, 7*24*time.Hour, minMsgs, minSpan)
		if err != nil {
			log.Error("load dead recipient domains (keeping previous set)", "err", err)
			return
		}
		m := make(map[string]string, len(ds))
		for _, d := range ds {
			m[d.Domain] = fmt.Sprintf("%d messages failed to connect over %s, none accepted", d.Messages, d.Span.Round(time.Hour))
		}
		dead.Store(&m)
		loaded.WithLabelValues("dead_domains").Set(float64(len(m)))
		log.Info("dead recipient domains loaded", "count", len(m))
	}
	refresh()
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			refresh()
		}
	}
}

// loadState loads each part independently: if one query fails, that part keeps its previous
// value (prev) and the error is reported, so one broken table never disables the other checks.
func loadState(ctx context.Context, pg *pgstore.Store, cats []string, prev *policy.State) (*policy.State, error) {
	st := &policy.State{Suspensions: map[string]policy.Suspension{}, Suppressed: map[string]struct{}{}}
	var errs []error
	sus, err := pg.ActiveSenderSuspensions(ctx)
	if err != nil {
		errs = append(errs, err)
		if prev != nil {
			st.Suspensions = prev.Suspensions
		}
	}
	supp, err := pg.EnforcedSuppressionHashes(ctx, cats)
	if err != nil {
		errs = append(errs, err)
		if prev != nil {
			st.Suppressed = prev.Suppressed
		}
	}
	for _, s := range sus {
		k := policy.SuspKey(s.SASLUser, s.Sender)
		prev, seen := st.Suspensions[k]
		// Across tenants an enforce row wins over a dry-run row for the same pair.
		if seen && prev.Mode == policy.Enforce {
			continue
		}
		st.Suspensions[k] = policy.Suspension{Mode: policy.ParseMode(s.Mode, policy.DryRun), Reason: s.Reason, ID: s.ID}
	}
	// A recipient hash is a property of the address, not the tenant: one that bounced as
	// non-existent for anyone is non-existent for everyone on this relay.
	for _, hs := range supp {
		for h := range hs {
			st.Suppressed[h] = struct{}{}
		}
	}
	return st, errors.Join(errs...)
}

// cachedResolver resolves a domain's mail hosts with a TTL cache: 1h for answers, 5m for
// errors. Lookups are bounded by the caller's context.
type cachedResolver struct {
	r  *net.Resolver
	mu sync.Mutex
	m  map[string]cacheEntry
}

type cacheEntry struct {
	addrs []netip.Addr
	err   error
	until time.Time
}

func newCachedResolver() *cachedResolver {
	return &cachedResolver{r: net.DefaultResolver, m: map[string]cacheEntry{}}
}

func (c *cachedResolver) MailHostAddrs(ctx context.Context, domain string) ([]netip.Addr, error) {
	now := time.Now()
	c.mu.Lock()
	if e, ok := c.m[domain]; ok && now.Before(e.until) {
		c.mu.Unlock()
		return e.addrs, e.err
	}
	if len(c.m) > 50000 {
		c.m = map[string]cacheEntry{} // crude bound; the working set is a few thousand domains
	}
	c.mu.Unlock()

	addrs, err := c.lookup(ctx, domain)
	ttl := time.Hour
	if err != nil {
		ttl = 5 * time.Minute
		if ctx.Err() != nil {
			return nil, err // timed out: don't cache, don't decide
		}
	}
	c.mu.Lock()
	c.m[domain] = cacheEntry{addrs: addrs, err: err, until: now.Add(ttl)}
	c.mu.Unlock()
	return addrs, err
}

func (c *cachedResolver) lookup(ctx context.Context, domain string) ([]netip.Addr, error) {
	hosts := []string{domain}
	if mxs, err := c.r.LookupMX(ctx, domain); err == nil && len(mxs) > 0 {
		hosts = hosts[:0]
		for _, mx := range mxs {
			if mx.Host == "." || mx.Host == "" {
				return nil, errors.New("null MX") // Postfix's reject_unknown_recipient_domain owns this
			}
			hosts = append(hosts, mx.Host)
		}
	} else if err != nil {
		var dnsErr *net.DNSError
		if !errors.As(err, &dnsErr) || !dnsErr.IsNotFound {
			return nil, err
		}
	}
	var out []netip.Addr
	for _, h := range hosts {
		ips, err := c.r.LookupNetIP(ctx, "ip", h)
		if err != nil {
			continue
		}
		out = append(out, ips...)
	}
	if len(out) == 0 {
		return nil, errors.New("no addresses")
	}
	return out, nil
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func envDur(k string, def time.Duration) time.Duration {
	if v := os.Getenv(k); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return def
}

func envInt(k string, def int) int {
	var n int
	if _, err := fmt.Sscanf(os.Getenv(k), "%d", &n); err == nil && n > 0 {
		return n
	}
	return def
}
