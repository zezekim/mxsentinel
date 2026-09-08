package clickhouse

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// DomainMetrics holds per-domain email outcome counts for a time period, in MESSAGES
// (see MessageOutcomes): Delivered is "ever reached the recipient", Bounced/Rejected are
// messages that gave up permanently, and Deferred is "still retrying, no verdict yet".
// The four sum to Total.
type DomainMetrics struct {
	FromDomain string
	Delivered  uint64
	Deferred   uint64
	Bounced    uint64
	Rejected   uint64
	Total      uint64
}

// MetricsByDomain returns message outcomes grouped by from_domain for the given tenant
// and time window. If domains is non-empty, results are filtered to only those domains
// (max 500). Backs per-cPanel-account metrics, the WHMCS push, and the report summary's
// top-domains table.
//
// These are per-MESSAGE counts, deliberately: they are quoted to customers alongside the
// overview's headline figures, and those are per-message too. Counting raw events here
// would report a domain whose mail is merely slow as one whose mail is failing — see
// MessageOutcomes for why the two differ by so much.
func (s *Store) MetricsByDomain(ctx context.Context, tenantID string, domains []string, since, until time.Time) ([]DomainMetrics, error) {
	var b strings.Builder
	where, args := messageOutcomeFilter(tenantID, since, until)
	b.WriteString(where)

	if len(domains) > 0 && len(domains) <= 500 {
		placeholders := make([]string, len(domains))
		for i, d := range domains {
			args = append(args, d)
			placeholders[i] = "?"
		}
		fmt.Fprintf(&b, " AND from_domain IN (%s)", strings.Join(placeholders, ","))
	}

	query := fmt.Sprintf(`
WITH per_msg AS (
	SELECT queue_id, from_domain,%s
	FROM smtp_events
	WHERE %s
	GROUP BY queue_id, from_domain
)
SELECT
	from_domain,
	sum(got_delivered)                                     AS delivered,
	countIf(got_delivered = 0 AND final_type = 'deferred') AS deferred,
	countIf(got_delivered = 0 AND final_type = 'bounced')  AS bounced,
	countIf(got_delivered = 0 AND final_type = 'rejected') AS rejected,
	count()                                                AS total
FROM per_msg
GROUP BY from_domain
ORDER BY total DESC`, perMessageAggregates, b.String())

	rows, err := s.conn.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("clickhouse MetricsByDomain: %w", err)
	}
	defer rows.Close()

	var out []DomainMetrics
	for rows.Next() {
		var m DomainMetrics
		if err := rows.Scan(&m.FromDomain, &m.Delivered, &m.Deferred, &m.Bounced, &m.Rejected, &m.Total); err != nil {
			return nil, fmt.Errorf("clickhouse MetricsByDomain scan: %w", err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("clickhouse MetricsByDomain rows: %w", err)
	}
	return out, nil
}

// AggregateByAccount sums DomainMetrics rows by cPanel account username.
// Summing is safe: each row counts distinct messages, and a message has one from_domain.
// domainMap maps domain → account username. Returns map[username]DomainMetrics
// where values are summed across all domains for that account.
func AggregateByAccount(rows []DomainMetrics, domainMap map[string]string) map[string]DomainMetrics {
	result := map[string]DomainMetrics{}
	for _, r := range rows {
		username, ok := domainMap[r.FromDomain]
		if !ok {
			continue
		}
		agg := result[username]
		agg.FromDomain = username
		agg.Delivered += r.Delivered
		agg.Deferred += r.Deferred
		agg.Bounced += r.Bounced
		agg.Rejected += r.Rejected
		agg.Total += r.Total
		result[username] = agg
	}
	return result
}
