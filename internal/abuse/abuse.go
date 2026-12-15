// Package abuse decides when an individual outbound sender should be suspended at the relay.
//
// It is deliberately PURE: given per-sender message-level counts over several windows it
// returns a verdict. No I/O, no clocks beyond what the caller passes in, so the rules are
// exhaustively unit-tested and identical wherever they are evaluated (abused, the API's
// "what would trip" preview, tests replaying production data).
//
// # Why per sender, not per domain or per SASL login
//
// On this relay every SASL login is a whole cPanel server (cpanel-relay@<host>) carrying
// hundreds of accounts, and cPanel script mail arrives as <cpaneluser>@<server-hostname> — so
// keying on the login or on the from-domain lumps every account on a server into one bucket.
// The unit of abuse is therefore the pair (SASL login, envelope sender): it isolates one
// cPanel account (or one forwarded spam source on one server) without touching anybody else.
//
// # Counting
//
// All counts are MESSAGES (one per queue_id+recipient, judged by the final attempt), never
// delivery attempts — a deferred message retried 30 times must not count 30 times.
package abuse

import (
	"fmt"
	"strings"
	"time"
)

// Counts is the message-level outcome of one sender over one window.
type Counts struct {
	Messages   int // messages that reached a final or current state in the window
	Delivered  int
	Reputation int // bounced as spam / block / reputation (receivers think it's abuse)
	Hard       int // bounced as hard / invalid recipient (bad list hygiene)
}

func (c Counts) rate(n int) float64 {
	if c.Messages == 0 {
		return 0
	}
	return float64(n) / float64(c.Messages)
}

// Stats is one sender's counts across the evaluated windows.
type Stats struct {
	SASLUser string
	Sender   string // lower-cased envelope sender; never empty (null-sender DSNs are excluded)
	Hour     Counts
	Day      Counts
	Week     Counts
}

// Rule is one trip condition: within Window, at least MinCount bad messages AND at least
// MinRate of the window's messages were bad.
type Rule struct {
	Name     string
	Window   string // "1h" | "24h" | "7d"
	Kind     string // "reputation" | "hard"
	MinCount int
	MinRate  float64
}

// DefaultRules were calibrated by replaying 7 days of production telemetry (Dec 2026): they
// catch every sender that was 0–40% delivered with spam/block rejections, and none of the
// near-misses (legitimate senders with a handful of spam-folder rejections).
func DefaultRules() []Rule {
	return []Rule{
		{Name: "burst", Window: "1h", Kind: "reputation", MinCount: 10, MinRate: 0.50},
		{Name: "daily", Window: "24h", Kind: "reputation", MinCount: 20, MinRate: 0.30},
		{Name: "slow-drip", Window: "7d", Kind: "reputation", MinCount: 15, MinRate: 0.50},
		{Name: "bad-list", Window: "7d", Kind: "hard", MinCount: 40, MinRate: 0.40},
	}
}

// Verdict is the outcome of evaluating one sender.
type Verdict struct {
	Trip   bool
	Rule   Rule
	Counts Counts
	Rate   float64
}

// Reason is a short operator-facing explanation, also returned (truncated) in the SMTP reject.
func (v Verdict) Reason() string {
	what := "rejected as spam/blocked"
	if v.Rule.Kind == "hard" {
		what = "bounced as non-existent recipients"
	}
	bad := v.Counts.Reputation
	if v.Rule.Kind == "hard" {
		bad = v.Counts.Hard
	}
	return fmt.Sprintf("%d of %d messages in %s %s (%.0f%%, rule %s)",
		bad, v.Counts.Messages, v.Rule.Window, what, v.Rate*100, v.Rule.Name)
}

// Evaluate returns the first rule (in order) the sender trips, or a non-tripping verdict.
func Evaluate(s Stats, rules []Rule) Verdict {
	for _, r := range rules {
		var c Counts
		switch r.Window {
		case "1h":
			c = s.Hour
		case "24h":
			c = s.Day
		case "7d":
			c = s.Week
		default:
			continue
		}
		bad := c.Reputation
		if r.Kind == "hard" {
			bad = c.Hard
		}
		rate := c.rate(bad)
		if bad >= r.MinCount && rate >= r.MinRate {
			return Verdict{Trip: true, Rule: r, Counts: c, Rate: rate}
		}
	}
	return Verdict{}
}

// SuspensionFor returns how long a new suspension lasts given how many times this sender was
// already suspended in the lookback period: 24h, then 7d, then 30d.
func SuspensionFor(priorOffences int) time.Duration {
	switch {
	case priorOffences <= 0:
		return 24 * time.Hour
	case priorOffences == 1:
		return 7 * 24 * time.Hour
	default:
		return 30 * 24 * time.Hour
	}
}

// Key normalises the (SASL login, envelope sender) pair used everywhere a suspension is
// stored or looked up. Both halves are lower-cased and trimmed; an empty SASL login (mail
// submitted from an allowed network without auth) is kept as "".
func Key(saslUser, sender string) (string, string) {
	return strings.ToLower(strings.TrimSpace(saslUser)), strings.ToLower(strings.TrimSpace(sender))
}
