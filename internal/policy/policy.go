// Package policy implements the decision logic behind cmd/policyd, a Postfix SMTP access
// policy delegation service (https://www.postfix.org/SMTPD_POLICY_README.html) consulted at
// RCPT TO time. It stops mail that cannot or must not be delivered BEFORE the relay accepts
// it, instead of letting it bounce off a receiver and count against the shared IPs:
//
//   - suspended senders (internal/abuse → sender_suspensions)                → 550 5.7.1
//   - recipients on the suppression list (already bounced as non-existent)    → 550 5.1.1
//   - null-sender DSNs addressed back to the submitting cPanel server's own
//     hostname, which that server always refuses ("insufficient privileges")  → 550 5.7.1
//   - recipient domains whose every mail host resolves to 0.0.0.0/loopback/
//     private space (spam sinks; Postfix would loop or time out)             → 550 5.4.4
//   - recipient domains whose mail servers have refused or timed out EVERY
//     connection for a sustained period with no delivery at all (learned from
//     telemetry; such mail would sit in the queue for 5 days, then bounce)  → 550 5.4.1
//
// Every check has its own mode (off | dryrun | enforce). Dry-run returns DUNNO and reports
// what it would have done, so a check can be watched in production before it bites.
//
// The package is pure apart from the Resolver interface; State is swapped atomically by the
// daemon. Recipient addresses are only ever hashed (same keyed HMAC as internal/telemetry),
// never logged.
package policy

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/netip"
	"strings"
)

// Mode of one check.
type Mode string

const (
	Off     Mode = "off"
	DryRun  Mode = "dryrun"
	Enforce Mode = "enforce"
)

// ParseMode parses a mode, defaulting to def for empty/unknown input.
func ParseMode(s string, def Mode) Mode {
	switch Mode(strings.ToLower(strings.TrimSpace(s))) {
	case Off:
		return Off
	case DryRun:
		return DryRun
	case Enforce:
		return Enforce
	}
	return def
}

// Request is one policy delegation request (attribute → value).
type Request map[string]string

// ReadRequest reads one request: name=value lines terminated by an empty line. io.EOF means
// the client closed the connection cleanly between requests.
func ReadRequest(r *bufio.Reader) (Request, error) {
	req := Request{}
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			if err == io.EOF && len(req) == 0 && line == "" {
				return nil, io.EOF
			}
			return nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			return req, nil
		}
		if i := strings.IndexByte(line, '='); i > 0 {
			req[line[:i]] = line[i+1:]
		}
	}
}

// Suspension is one active sender suspension as policyd holds it.
type Suspension struct {
	Mode   Mode
	Reason string
	ID     string
}

// State is the reloadable data the checks consult.
type State struct {
	// Suspensions keyed by SuspKey(sasl_user, sender).
	Suspensions map[string]Suspension
	// Suppressed recipient hashes (keyed HMAC of the lower-cased address).
	Suppressed map[string]struct{}
	// DeadDomains: lower-cased recipient domains that have not accepted a single connection
	// over the learning window, with a short human description of the evidence.
	DeadDomains map[string]string
}

// SuspKey is the lookup key for a (SASL login, sender) pair.
func SuspKey(sasl, sender string) string {
	return strings.ToLower(strings.TrimSpace(sasl)) + "|" + strings.ToLower(strings.TrimSpace(sender))
}

// Resolver looks up the mail hosts for a domain. Implementations must be bounded in time;
// a lookup error makes the unroutable check abstain (fail open).
type Resolver interface {
	// MailHostAddrs returns every address the domain's MX hosts (or, with no MX, the domain
	// itself) resolve to.
	MailHostAddrs(ctx context.Context, domain string) ([]netip.Addr, error)
}

// Config selects the mode of each check.
type Config struct {
	Suspension  Mode // honoured per-row: a dry-run row never rejects even if this is enforce
	Suppression Mode
	DSNLoop     Mode
	Unroutable  Mode
	DeadDomain  Mode
	HashKey     []byte
}

// Decision is the policy verdict for one request.
type Decision struct {
	Action string // the Postfix action line value, e.g. "DUNNO" or "REJECT 5.1.1 ..."
	Check  string // which check decided ("" when nothing matched)
	DryRun bool   // a check matched but only in dry-run, so Action is DUNNO
	Detail string // operator-facing detail for logs (never contains a recipient address)
}

// Dunno is the neutral answer: let the rest of Postfix's restrictions decide.
var Dunno = Decision{Action: "DUNNO"}

// Decide evaluates a request. Only RCPT-stage requests are judged; anything else is DUNNO.
func Decide(ctx context.Context, cfg Config, st *State, res Resolver, req Request) Decision {
	if !strings.EqualFold(req["protocol_state"], "RCPT") {
		return Dunno
	}
	if st == nil {
		st = &State{} // not loaded yet: data-backed checks abstain, stateless checks still run
	}
	sender := strings.ToLower(strings.TrimSpace(req["sender"]))
	rcpt := strings.ToLower(strings.TrimSpace(req["recipient"]))
	sasl := strings.ToLower(strings.TrimSpace(req["sasl_username"]))
	rcptDomain := domainOf(rcpt)

	// 1. Suspended sender.
	if cfg.Suspension != Off && sender != "" {
		if s, ok := st.Suspensions[SuspKey(sasl, sender)]; ok {
			d := Decision{Check: "suspension", Detail: fmt.Sprintf("suspension=%s sender=%s sasl=%s: %s", s.ID, sender, sasl, s.Reason)}
			if cfg.Suspension == Enforce && s.Mode == Enforce {
				d.Action = "REJECT 5.7.1 Sender " + sender + " is suspended for abuse: " + clip(s.Reason, 180) + " - contact your hosting provider"
				return d
			}
			d.Action, d.DryRun = "DUNNO", true
			return d
		}
	}

	// 2. Bounce notice back to the submitting server's own hostname.
	if cfg.DSNLoop != Off && sender == "" && sasl != "" {
		if host := domainOf(sasl); host != "" && host == rcptDomain {
			d := Decision{Check: "dsn_loop", Detail: "null-sender DSN to submitting server hostname " + host}
			if cfg.DSNLoop == Enforce {
				d.Action = "REJECT 5.7.1 Bounce notices to " + host + " must be delivered locally, not via the relay"
				return d
			}
			d.Action, d.DryRun = "DUNNO", true
			return d
		}
	}

	// 3. Suppressed recipient.
	if cfg.Suppression != Off && rcpt != "" && len(st.Suppressed) > 0 {
		if _, ok := st.Suppressed[Hash(cfg.HashKey, rcpt)]; ok {
			d := Decision{Check: "suppression", Detail: "recipient on suppression list (domain " + rcptDomain + ")"}
			if cfg.Suppression == Enforce {
				d.Action = "REJECT 5.1.1 Recipient address previously bounced as non-existent and is suppressed"
				return d
			}
			d.Action, d.DryRun = "DUNNO", true
			return d
		}
	}

	// 4. Unroutable recipient domain.
	if cfg.Unroutable != Off && res != nil && rcptDomain != "" {
		addrs, err := res.MailHostAddrs(ctx, rcptDomain)
		if err == nil && len(addrs) > 0 && allUnroutable(addrs) {
			d := Decision{Check: "unroutable", Detail: "all mail hosts of " + rcptDomain + " resolve to unroutable addresses"}
			if cfg.Unroutable == Enforce {
				d.Action = "REJECT 5.4.4 Recipient domain " + rcptDomain + " has no routable mail server"
				return d
			}
			d.Action, d.DryRun = "DUNNO", true
			return d
		}
	}
	// 5. Recipient domain whose mail servers never accept a connection.
	if cfg.DeadDomain != Off && rcptDomain != "" {
		if ev, ok := st.DeadDomains[rcptDomain]; ok {
			d := Decision{Check: "dead_domain", Detail: rcptDomain + ": " + ev}
			if cfg.DeadDomain == Enforce {
				d.Action = "REJECT 5.4.1 Mail servers for " + rcptDomain + " are not accepting connections (" + clip(ev, 120) + ")"
				return d
			}
			d.Action, d.DryRun = "DUNNO", true
			return d
		}
	}
	return Dunno
}

// Hash is the recipient hash, identical to internal/telemetry's hasher.
func Hash(key []byte, addr string) string {
	addr = strings.ToLower(strings.TrimSpace(addr))
	if addr == "" {
		return ""
	}
	if len(key) > 0 {
		m := hmac.New(sha256.New, key)
		_, _ = m.Write([]byte(addr))
		return hex.EncodeToString(m.Sum(nil))
	}
	sum := sha256.Sum256([]byte(addr))
	return hex.EncodeToString(sum[:])
}

func allUnroutable(addrs []netip.Addr) bool {
	for _, a := range addrs {
		a = a.Unmap()
		if !(a.IsUnspecified() || a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() || a.IsMulticast()) {
			return false
		}
	}
	return true
}

func domainOf(addr string) string {
	if i := strings.LastIndexByte(addr, '@'); i >= 0 && i < len(addr)-1 {
		return addr[i+1:]
	}
	return ""
}

// clip bounds text placed in an SMTP reply and strips characters that would break it.
func clip(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e {
			return ' '
		}
		return r
	}, s)
	if len(s) > n {
		s = s[:n]
	}
	return s
}
