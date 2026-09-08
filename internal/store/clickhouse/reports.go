package clickhouse

import (
	"context"
	"fmt"
	"time"
)

// ProviderOutcomes is one receiving provider's share of the mail, counted in MESSAGES
// (see MessageOutcomes). Used by the deliverability report to show where a customer's
// mail lands — Gmail vs Microsoft vs Yahoo — on the same basis as the headline figures.
//
// A message attempted at two providers counts once against each: the grouping key is
// (message, provider), so per-provider totals can sum to slightly more than the tenant
// total. That is inherent to a per-recipient breakdown, not double counting.
type ProviderOutcomes struct {
	Provider string
	MessageOutcomes
}

// MessageOutcomesByProvider returns per-provider message outcomes for the window,
// most-volume first. fromDomain scopes the result to one sending domain; "" means the
// whole tenant.
func (s *Store) MessageOutcomesByProvider(ctx context.Context, tenantID, fromDomain string, since, until time.Time) ([]ProviderOutcomes, error) {
	where, args := messageOutcomeFilter(tenantID, since, until)
	if fromDomain != "" {
		where += " AND from_domain = ?"
		args = append(args, fromDomain)
	}

	query := fmt.Sprintf(`
WITH per_msg AS (
	SELECT queue_id, provider,%s
	FROM smtp_events
	WHERE %s
	GROUP BY queue_id, provider
)
SELECT provider,%s
FROM per_msg
GROUP BY provider
ORDER BY messages DESC`, perMessageAggregates, where, messageOutcomeProjection)

	rows, err := s.conn.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("clickhouse MessageOutcomesByProvider: %w", err)
	}
	defer rows.Close()

	var out []ProviderOutcomes
	for rows.Next() {
		var p ProviderOutcomes
		if err := scanMessageOutcomes(rows, &p.MessageOutcomes, &p.Provider); err != nil {
			return nil, fmt.Errorf("clickhouse MessageOutcomesByProvider scan: %w", err)
		}
		if p.Provider == "" {
			p.Provider = "other"
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
