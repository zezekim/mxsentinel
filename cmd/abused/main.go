// Command abused is the outbound-abuse guard. It finds individual senders whose mail real
// receivers are rejecting as spam (or that are mailing dead lists) and suspends them at the
// relay before they burn the shared IP pool's reputation.
//
// # What it keys on
//
// The unit of abuse is the pair (SASL login, envelope sender) — see internal/abuse. On this
// relay a SASL login is a whole cPanel server and cPanel script mail is sent as
// <cpaneluser>@<server-hostname>, so keying on the login or the from-domain (what the
// previous version did) lumps every account on a server together and never isolates the
// spammer.
//
// # How it works
//
// Every -interval it asks ClickHouse for MESSAGE-level outcomes per sender over 1h/24h/7d
// (internal/store/clickhouse SenderWindowStats), runs internal/abuse rules, and for a trip:
//
//  1. records a suspension episode in Postgres (sender_suspensions) — policyd loads these and
//     REJECTs the sender at RCPT time (mode=enforce) or only logs (mode=dryrun);
//  2. opens an incident (notifyd alerts on it);
//  3. optionally (-whm-hold, enforce mode only) holds the cPanel account's outgoing mail at
//     the WHM server, when the sender is <user>@<host> for a registered cPanel server.
//
// Durations escalate for repeat offences (24h → 7d → 30d) and suspensions expire on their
// own; WHM holds are lifted when the episode ends. State lives in Postgres + ClickHouse, so a
// restart loses nothing and slow-drip senders are caught over the 7-day window.
//
// Mode (MXS_ABUSE_MODE / -mode): off | dryrun (default) | enforce.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/zezekim/mxsentinel/internal/abuse"
	"github.com/zezekim/mxsentinel/internal/config"
	"github.com/zezekim/mxsentinel/internal/cpanel"
	"github.com/zezekim/mxsentinel/internal/crypto"
	"github.com/zezekim/mxsentinel/internal/obs"
	chstore "github.com/zezekim/mxsentinel/internal/store/clickhouse"
	pgstore "github.com/zezekim/mxsentinel/internal/store/postgres"
)

var (
	mode       = flag.String("mode", envOr("MXS_ABUSE_MODE", "dryrun"), "off | dryrun | enforce")
	interval   = flag.Duration("interval", envDur("MXS_ABUSE_INTERVAL", 2*time.Minute), "how often sender stats are re-evaluated")
	minVolume  = flag.Int("min-volume", 10, "ignore senders with fewer messages than this in 7 days")
	whmHold    = flag.Bool("whm-hold", envOr("MXS_ABUSE_WHM_HOLD", "false") == "true", "in enforce mode, also hold the cPanel account's outgoing mail via WHM")
	escalation = flag.Duration("escalation-lookback", 30*24*time.Hour, "prior suspensions within this period escalate the duration")
)

func main() {
	flag.Parse()
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "abused:", err)
		os.Exit(1)
	}
}

func run() error {
	switch *mode {
	case "off", "dryrun", "enforce":
	default:
		return fmt.Errorf("invalid -mode %q (off | dryrun | enforce)", *mode)
	}
	cfg, err := config.Load(os.Getenv("MXS_CONFIG"))
	if err != nil {
		return err
	}
	log := obs.NewLogger("abused", cfg.LogLevel)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv := obs.NewServer(cfg.HTTPAddr, obs.NewMetrics(), log)
	srv.Start()
	defer func() {
		sctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()

	if *mode == "off" {
		log.Info("abused disabled (mode=off)")
		srv.SetReady(true)
		<-ctx.Done()
		return nil
	}

	pg, err := pgstore.New(ctx, cfg.Postgres)
	if err != nil {
		return err
	}
	defer pg.Close()

	var ch *chstore.Store
	if err := obs.Retry(ctx, log, "clickhouse", 20, 3*time.Second, func() (e error) {
		ch, e = chstore.New(ctx, cfg.ClickHouse)
		return
	}); err != nil {
		return err
	}
	defer ch.Close()

	enc, _, err := crypto.NewEncryptor(cfg.Integration.EncryptionKey)
	if err != nil {
		return err
	}

	w := &worker{log: log, pg: pg, ch: ch, enc: enc, rules: abuse.DefaultRules()}
	srv.SetReady(true)
	log.Info("abused started", "mode", *mode, "interval", interval.String(), "whm_hold", *whmHold)

	ticker := time.NewTicker(*interval)
	defer ticker.Stop()
	w.tick(ctx)
	for {
		select {
		case <-ctx.Done():
			log.Info("abused shutting down")
			return nil
		case <-ticker.C:
			w.tick(ctx)
		}
	}
}

type worker struct {
	log   *slog.Logger
	pg    *pgstore.Store
	ch    *chstore.Store
	enc   *crypto.Encryptor
	rules []abuse.Rule
}

func (w *worker) tick(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, *interval)
	defer cancel()

	stats, err := w.ch.SenderWindowStats(ctx, *minVolume)
	if err != nil {
		w.log.Error("load sender stats", "err", err)
		return
	}
	allow, err := w.pg.ListSenderAllowlist(ctx, "")
	if err != nil {
		w.log.Error("load allowlist", "err", err)
		return // never suspend without knowing the allowlist
	}
	allowed := map[string]bool{}
	for _, a := range allow {
		allowed[a.TenantID+"|"+a.SASLUser+"|"+a.Sender] = true
	}

	for _, r := range stats {
		sasl, sender := abuse.Key(r.SASLUser, r.Sender)
		if exempt(sender) || allowed[r.TenantID+"|"+sasl+"|"+sender] || allowed[r.TenantID+"||"+sender] {
			continue
		}
		v := abuse.Evaluate(toStats(r), w.rules)
		if !v.Trip {
			continue
		}
		w.suspend(ctx, r.TenantID, sasl, sender, v)
	}
	if *whmHold {
		w.liftWHMHolds(ctx)
	}
}

func (w *worker) suspend(ctx context.Context, tenant, sasl, sender string, v abuse.Verdict) {
	prior, err := w.pg.CountSenderSuspensions(ctx, tenant, sasl, sender, time.Now().Add(-*escalation))
	if err != nil {
		w.log.Error("count prior suspensions", "tenant_id", tenant, "sender", sender, "err", err)
		return
	}
	dur := abuse.SuspensionFor(prior)
	detail := map[string]any{
		"rule": v.Rule, "counts": v.Counts, "rate": v.Rate, "prior_offences": prior,
		"duration": dur.String(),
	}
	sus, created, err := w.pg.SuspendSender(ctx, pgstore.SuspendSenderInput{
		TenantID: tenant, SASLUser: sasl, Sender: sender, Mode: *mode, Source: "auto",
		Rule: v.Rule.Name, Reason: v.Reason(), Detail: detail, Duration: dur,
	})
	if err != nil {
		w.log.Error("record suspension", "tenant_id", tenant, "sender", sender, "err", err)
		return
	}
	if !created {
		return // already suspended (or dry-run recorded) — nothing new
	}
	w.log.Warn("sender suspended", "tenant_id", tenant, "mode", *mode, "sasl_user", sasl,
		"sender", sender, "rule", v.Rule.Name, "reason", v.Reason(), "duration", dur.String(), "prior", prior)

	verb := "Suspended"
	sev := "critical"
	if *mode == "dryrun" {
		verb, sev = "Would suspend (dry-run)", "warning"
	}
	raw, _ := json.Marshal(map[string]any{
		"suspension_id": sus.ID, "mode": *mode, "sasl_user": sasl, "sender": sender,
		"reason": v.Reason(), "expires_at": sus.ExpiresAt, "detail": detail,
		"remediation": "Investigate the account (compromised script/password, purchased list). Release early or allowlist from Abuse → Suspensions.",
	})
	if _, _, err := w.pg.InsertIncident(ctx, pgstore.IncidentInput{
		TenantID:      tenant,
		SourceEventID: uuid.NewSHA1(uuid.NameSpaceOID, []byte("abuse:"+sus.ID)).String(),
		Kind:          "other",
		Severity:      sev,
		Domain:        domainOf(sender),
		Subject:       sender,
		Title:         fmt.Sprintf("%s outbound sender %s via %s", verb, sender, orDash(sasl)),
		Detail:        raw,
	}); err != nil {
		w.log.Error("open abuse incident", "tenant_id", tenant, "sender", sender, "err", err)
	}

	if *whmHold && *mode == "enforce" {
		w.holdAtWHM(ctx, tenant, sus)
	}
}

// holdAtWHM holds the cPanel account's outgoing mail when the sender is <user>@<host> and
// <host> is a registered cPanel server (the script-mail case) — or when the sender's domain
// belongs to a synced cPanel account on the server behind the SASL login.
func (w *worker) holdAtWHM(ctx context.Context, tenant string, sus pgstore.SenderSuspension) {
	servers, err := w.pg.GetTenantCpanelServers(ctx, tenant)
	if err != nil || len(servers) == 0 {
		return
	}
	local, dom := splitAddr(sus.Sender)
	saslHost := domainOf(sus.SASLUser)
	for _, srv := range servers {
		host := strings.ToLower(srv.Hostname)
		if host != saslHost && host != dom {
			continue
		}
		user := ""
		if dom == host {
			user = local // <cpaneluser>@<server-hostname>
		} else if acct, err := w.pg.LookupDomainAccount(ctx, dom); err == nil && acct.ServerID == srv.ID {
			user = acct.Username
		}
		if user == "" {
			return
		}
		cl, err := w.client(srv)
		if err != nil {
			w.log.Error("whm client", "server", host, "err", err)
			return
		}
		if err := cl.HoldOutgoingEmail(ctx, user); err != nil {
			w.log.Error("whm hold outgoing email", "server", host, "user", user, "err", err)
			return
		}
		_ = w.pg.MarkSenderSuspensionWHMHeld(ctx, sus.ID, true)
		w.log.Warn("held outgoing email at WHM", "tenant_id", tenant, "server", host, "user", user, "sender", sus.Sender)
		return
	}
}

func (w *worker) liftWHMHolds(ctx context.Context) {
	ended, err := w.pg.ReleasedWHMHeldSuspensions(ctx)
	if err != nil {
		w.log.Error("load ended whm holds", "err", err)
		return
	}
	for _, sus := range ended {
		servers, err := w.pg.GetTenantCpanelServers(ctx, sus.TenantID)
		if err != nil {
			continue
		}
		local, dom := splitAddr(sus.Sender)
		for _, srv := range servers {
			if strings.ToLower(srv.Hostname) != dom && strings.ToLower(srv.Hostname) != domainOf(sus.SASLUser) {
				continue
			}
			user := local
			if strings.ToLower(srv.Hostname) != dom {
				acct, err := w.pg.LookupDomainAccount(ctx, dom)
				if err != nil || acct.ServerID != srv.ID {
					continue
				}
				user = acct.Username
			}
			cl, err := w.client(srv)
			if err != nil {
				continue
			}
			if err := cl.ReleaseOutgoingEmail(ctx, user); err != nil {
				w.log.Error("whm release outgoing email", "server", srv.Hostname, "user", user, "err", err)
				continue
			}
			_ = w.pg.MarkSenderSuspensionWHMHeld(ctx, sus.ID, false)
			w.log.Info("released outgoing email at WHM", "tenant_id", sus.TenantID, "server", srv.Hostname, "user", user)
		}
	}
}

func (w *worker) client(srv pgstore.CpanelServer) (*cpanel.Client, error) {
	tok, err := w.enc.Open(srv.APIToken)
	if err != nil {
		return nil, err
	}
	return cpanel.New(cpanel.Config{Hostname: srv.Hostname, Port: srv.Port, Username: srv.Username, APIToken: tok, VerifySSL: srv.VerifySSL})
}

func toStats(r chstore.SenderWindowStats) abuse.Stats {
	c := func(i int) abuse.Counts {
		return abuse.Counts{Messages: int(r.Messages[i]), Delivered: int(r.Delivered[i]),
			Reputation: int(r.Reputation[i]), Hard: int(r.Hard[i])}
	}
	return abuse.Stats{SASLUser: r.SASLUser, Sender: r.Sender, Hour: c(0), Day: c(1), Week: c(2)}
}

// exempt senders are never suspended: role addresses whose mail is system-generated.
func exempt(sender string) bool {
	local, _ := splitAddr(sender)
	switch local {
	case "", "mailer-daemon", "postmaster", "root", "abuse":
		return true
	}
	return false
}

func splitAddr(a string) (string, string) {
	if i := strings.LastIndexByte(a, '@'); i >= 0 {
		return a[:i], a[i+1:]
	}
	return a, ""
}

func domainOf(a string) string { _, d := splitAddr(a); return d }

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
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
