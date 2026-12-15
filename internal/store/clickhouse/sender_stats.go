package clickhouse

import (
	"context"
	"fmt"
)

// SenderWindowStats is one (tenant, SASL login, envelope sender) with MESSAGE-level outcome
// counts over the last 1h, 24h and 7d (a message is one queue_id+recipient, judged by its
// latest attempt; it is placed in a window by its first attempt). Feeds internal/abuse.
type SenderWindowStats struct {
	TenantID string
	SASLUser string
	Sender   string
	// [0]=1h [1]=24h [2]=7d
	Messages   [3]uint64
	Delivered  [3]uint64
	Reputation [3]uint64
	Hard       [3]uint64
}

// SenderWindowStats returns every sender with at least minMessages messages in the last 7
// days. Null-sender DSNs are excluded (they are not attributable to an abusive account).
func (s *Store) SenderWindowStats(ctx context.Context, minMessages int) ([]SenderWindowStats, error) {
	const q = `
WITH m AS (
  SELECT tenant_id, queue_id, recipient_hash,
         lower(argMax(sasl_username, event_time))  AS sasl,
         lower(argMax(envelope_from, event_time))  AS snd,
         min(event_time)                            AS t0,
         argMax(event_type, event_time)             AS fin,
         argMax(bounce_class, event_time)           AS bc,
         maxIf(1, event_type = 'delivered')         AS got
  FROM smtp_events
  WHERE event_time > now() - INTERVAL 7 DAY AND event_type != 'received' AND queue_id != ''
  GROUP BY tenant_id, queue_id, recipient_hash
)
SELECT toString(tenant_id), sasl, snd,
  countIf(t0 > now() - INTERVAL 1 HOUR), countIf(t0 > now() - INTERVAL 1 DAY), count(),
  countIf(got = 1 AND t0 > now() - INTERVAL 1 HOUR), countIf(got = 1 AND t0 > now() - INTERVAL 1 DAY), countIf(got = 1),
  countIf(got = 0 AND fin = 'bounced' AND bc IN ('spam','block','reputation') AND t0 > now() - INTERVAL 1 HOUR),
  countIf(got = 0 AND fin = 'bounced' AND bc IN ('spam','block','reputation') AND t0 > now() - INTERVAL 1 DAY),
  countIf(got = 0 AND fin = 'bounced' AND bc IN ('spam','block','reputation')),
  countIf(got = 0 AND fin = 'bounced' AND bc = 'hard' AND t0 > now() - INTERVAL 1 HOUR),
  countIf(got = 0 AND fin = 'bounced' AND bc = 'hard' AND t0 > now() - INTERVAL 1 DAY),
  countIf(got = 0 AND fin = 'bounced' AND bc = 'hard')
FROM m
WHERE snd != ''
GROUP BY tenant_id, sasl, snd
HAVING count() >= ?`
	rows, err := s.conn.Query(ctx, q, minMessages)
	if err != nil {
		return nil, fmt.Errorf("sender window stats: %w", err)
	}
	defer rows.Close()
	var out []SenderWindowStats
	for rows.Next() {
		var r SenderWindowStats
		if err := rows.Scan(&r.TenantID, &r.SASLUser, &r.Sender,
			&r.Messages[0], &r.Messages[1], &r.Messages[2],
			&r.Delivered[0], &r.Delivered[1], &r.Delivered[2],
			&r.Reputation[0], &r.Reputation[1], &r.Reputation[2],
			&r.Hard[0], &r.Hard[1], &r.Hard[2]); err != nil {
			return nil, fmt.Errorf("scan sender window stats: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
