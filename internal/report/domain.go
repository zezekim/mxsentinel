// Package report builds a per-domain deliverability report by aggregating the SMTP outcome
// counts, per-provider breakdown, health score, and seed-list inbox placement that MX Sentinel
// already collects. The same DomainReport feeds the dashboard's copy-to-clipboard report view
// and the WHMCS per-client stats block pushed by cpaneld.
//
// Everything here is counted in MESSAGES, not delivery attempts, so a report quotes the same
// figures as the dashboard overview. smtp_events holds one row per attempt and a deferred
// message is retried until it resolves, so attempt counts make merely-slow mail look failed:
// the same period can read 29% delivered by attempt and 80% delivered by message. See
// clickhouse.MessageOutcomes.
package report

import (
	"context"
	"fmt"
	"strings"
	"time"

	chstore "github.com/zezekim/mxsentinel/internal/store/clickhouse"
	pgstore "github.com/zezekim/mxsentinel/internal/store/postgres"
)

// Counts is the standard SMTP-outcome tally with derived rates, in messages. Every message
// falls in exactly one bucket, so the four sum to Total and the shares sum to 100%.
//
// Delivered counts messages that reached the recipient on any attempt; Bounced and Rejected
// count messages that failed permanently; Deferred counts messages still being retried, with
// no verdict yet.
type Counts struct {
	Delivered uint64 `json:"delivered"`
	Deferred  uint64 `json:"deferred"`
	Bounced   uint64 `json:"bounced"`
	Rejected  uint64 `json:"rejected"`
	Total     uint64 `json:"total"`
}

func countsFrom(o chstore.MessageOutcomes) Counts {
	return Counts{
		Delivered: o.DeliveredFinal,
		Deferred:  o.StillRetrying,
		Bounced:   o.Bounced,
		Rejected:  o.Rejected,
		Total:     o.Messages,
	}
}

func pct(n, total uint64) float64 {
	if total == 0 {
		return 0
	}
	return float64(n) / float64(total) * 100
}

// DeliveredPct etc. are the outcome shares of Total (0 when no volume).
func (c Counts) DeliveredPct() float64 { return pct(c.Delivered, c.Total) }
func (c Counts) BouncedPct() float64   { return pct(c.Bounced, c.Total) }
func (c Counts) DeferredPct() float64  { return pct(c.Deferred, c.Total) }
func (c Counts) RejectedPct() float64  { return pct(c.Rejected, c.Total) }

// Retries describes how much retrying it took to reach the delivered figure. It is the
// context that makes a per-message report honest: mail can be 99% delivered and still be
// arriving hours late.
type Retries struct {
	FirstAttemptDelivered uint64 `json:"first_attempt_delivered"`
	EverDeferred          uint64 `json:"ever_deferred"`
	DeferralEvents        uint64 `json:"deferral_events"`
}

func retriesFrom(o chstore.MessageOutcomes) Retries {
	return Retries{
		FirstAttemptDelivered: o.FirstAttemptDelivered,
		EverDeferred:          o.EverDeferred,
		DeferralEvents:        o.DeferralEvents,
	}
}

// FirstAttemptPct is the share of messages delivered without a single retry.
func (r Retries) FirstAttemptPct(total uint64) float64 { return pct(r.FirstAttemptDelivered, total) }

// AttemptsPerDeferred is the average number of deferral events per message that was ever
// deferred (0 when nothing was deferred).
func (r Retries) AttemptsPerDeferred() float64 {
	if r.EverDeferred == 0 {
		return 0
	}
	return float64(r.DeferralEvents) / float64(r.EverDeferred)
}

// ProviderRow is one receiver provider's share of a domain's mail.
type ProviderRow struct {
	Provider string `json:"provider"`
	Counts
}

// ScoreInfo is the domain's latest deliverability health score.
type ScoreInfo struct {
	Score      float64   `json:"score"`
	Grade      string    `json:"grade"`
	Coverage   float64   `json:"coverage"`
	ComputedAt time.Time `json:"computed_at"`
}

// PlacementRow is seed-list inbox placement for one provider (relay-wide, not per-domain —
// seed tests aren't per-customer-domain, so it's presented as an overall signal).
type PlacementRow struct {
	Provider string `json:"provider"`
	Inbox    uint64 `json:"inbox"`
	Spam     uint64 `json:"spam"`
	Missing  uint64 `json:"missing"`
	Total    uint64 `json:"total"`
}

func (p PlacementRow) InboxPct() float64 { return pct(p.Inbox, p.Total) }

// DomainReport is the full assembled report for one sending domain over a period.
type DomainReport struct {
	Domain      string         `json:"domain"`
	PeriodStart time.Time      `json:"period_start"`
	PeriodEnd   time.Time      `json:"period_end"`
	Core        Counts         `json:"core"`
	Retries     Retries        `json:"retries"`
	Providers   []ProviderRow  `json:"providers"`
	Score       *ScoreInfo     `json:"score,omitempty"`
	Placement   []PlacementRow `json:"placement,omitempty"`
}

// Build assembles a DomainReport from the stores. Sections that have no data (no score yet, no
// seed tests) are simply omitted — the report degrades gracefully rather than erroring.
func Build(ctx context.Context, ch *chstore.Store, pg *pgstore.Store, tenantID, domain string, since, until time.Time) (DomainReport, error) {
	domain = strings.ToLower(strings.TrimSpace(domain))
	r := DomainReport{Domain: domain, PeriodStart: since, PeriodEnd: until}

	// Core outcome counts — the same per-message rollup the overview headlines.
	core, err := ch.DeliveryOutcomesForDomain(ctx, tenantID, domain, since, until)
	if err != nil {
		return DomainReport{}, fmt.Errorf("core metrics: %w", err)
	}
	r.Core = countsFrom(core)
	r.Retries = retriesFrom(core)

	// Per-provider breakdown.
	if pv, perr := ch.MessageOutcomesByProvider(ctx, tenantID, domain, since, until); perr == nil {
		for _, p := range pv {
			r.Providers = append(r.Providers, ProviderRow{Provider: p.Provider, Counts: countsFrom(p.MessageOutcomes)})
		}
	}

	// Latest health score for this domain (match by name; omitted if none).
	if scores, serr := pg.LatestHealthScores(ctx, tenantID); serr == nil {
		for _, sc := range scores {
			if strings.EqualFold(sc.DomainName, domain) && sc.HasData {
				r.Score = &ScoreInfo{Score: sc.Score, Grade: sc.Grade, Coverage: sc.Coverage, ComputedAt: sc.ComputedAt}
				break
			}
		}
	}

	// Seed-list inbox placement (relay-wide, best-effort).
	if pl, plerr := ch.PlacementByProvider(ctx, tenantID, since); plerr == nil {
		for _, t := range pl {
			if t.Total == 0 {
				continue
			}
			r.Placement = append(r.Placement, PlacementRow{Provider: t.Provider, Inbox: t.Inbox, Spam: t.Spam, Missing: t.Missing, Total: t.Total})
		}
	}

	return r, nil
}
