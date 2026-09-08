package report

import (
	"context"
	"fmt"
	"time"

	chstore "github.com/zezekim/mxsentinel/internal/store/clickhouse"
	pgstore "github.com/zezekim/mxsentinel/internal/store/postgres"
)

// DomainRow is one sending domain's message counts in the summary (top-domains table).
type DomainRow struct {
	Domain string `json:"domain"`
	Counts
}

// SummaryReport is a tenant-wide deliverability overview for a period: overall counts, a
// per-receiver-provider breakdown, and the highest-volume sending domains (with their rates).
// It's designed to drop straight into an admin dashboard/report (e.g. a WHMCS report page).
//
// Like the rest of the package this is counted in messages, which is what makes Overall
// identical to the figures on the dashboard overview.
type SummaryReport struct {
	PeriodStart time.Time     `json:"period_start"`
	PeriodEnd   time.Time     `json:"period_end"`
	Overall     Counts        `json:"overall"`
	Retries     Retries       `json:"retries"`
	Providers   []ProviderRow `json:"providers"`
	TopDomains  []DomainRow   `json:"top_domains"`
}

// BuildSummary assembles the tenant-wide summary. topN caps the top-domains table (<=0 → 15).
// The pgstore arg is currently unused (reserved for future score enrichment) but kept for
// signature symmetry with Build.
func BuildSummary(ctx context.Context, ch *chstore.Store, _ *pgstore.Store, tenantID string, since, until time.Time, topN int) (SummaryReport, error) {
	if topN <= 0 {
		topN = 15
	}
	r := SummaryReport{PeriodStart: since, PeriodEnd: until}

	// Overall totals. Taken from the tenant-wide rollup rather than summed from the
	// provider rows: a message addressed to two providers is counted once per provider,
	// so summing those rows would overstate the total.
	overall, err := ch.DeliveryOutcomes(ctx, tenantID, since, until)
	if err != nil {
		return SummaryReport{}, fmt.Errorf("delivery outcomes: %w", err)
	}
	r.Overall = countsFrom(overall)
	r.Retries = retriesFrom(overall)

	// Per-receiver-provider breakdown.
	pv, err := ch.MessageOutcomesByProvider(ctx, tenantID, "", since, until)
	if err != nil {
		return SummaryReport{}, fmt.Errorf("message outcomes by provider: %w", err)
	}
	for _, p := range pv {
		r.Providers = append(r.Providers, ProviderRow{Provider: p.Provider, Counts: countsFrom(p.MessageOutcomes)})
	}

	// Top sending domains by volume (MetricsByDomain returns rows ordered by total DESC).
	dm, err := ch.MetricsByDomain(ctx, tenantID, nil, since, until)
	if err != nil {
		return SummaryReport{}, fmt.Errorf("metrics by domain: %w", err)
	}
	for i, d := range dm {
		if i >= topN {
			break
		}
		r.TopDomains = append(r.TopDomains, DomainRow{
			Domain: d.FromDomain,
			Counts: Counts{Delivered: d.Delivered, Deferred: d.Deferred, Bounced: d.Bounced, Rejected: d.Rejected, Total: d.Total},
		})
	}

	return r, nil
}
