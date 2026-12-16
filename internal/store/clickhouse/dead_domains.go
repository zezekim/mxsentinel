package clickhouse

import (
	"context"
	"fmt"
	"time"
)

// DeadDomain is a recipient domain whose mail servers refused or timed out every
// connection the relay made over the window: no attempt ever got an SMTP answer.
type DeadDomain struct {
	Domain   string
	Messages uint64        // distinct queued messages that hit a connect failure
	Span     time.Duration // first to last connect failure
}

// DeadRecipientDomains returns recipient domains that, within the last `window`:
//   - had connect failures ("connect to host[ip]:25: Connection timed out/refused", "No
//     route to host", ...) for at least minMessages distinct messages,
//   - over at least minSpan between the first and last failure (so a short outage of a
//     healthy domain never qualifies), and
//   - produced no other outcome at all: not one delivery, nor any reply from an SMTP server.
//
// policyd rejects mail to these at RCPT; otherwise it sits in the queue for
// maximal_queue_lifetime (5 days) and then bounces anyway.
func (s *Store) DeadRecipientDomains(ctx context.Context, window time.Duration, minMessages int, minSpan time.Duration) ([]DeadDomain, error) {
	const q = `
SELECT lower(recipient_domain) AS d,
       uniqExactIf(queue_id, cf)                      AS msgs,
       dateDiff('second', minIf(event_time, cf), maxIf(event_time, cf)) AS span_s
FROM (
  SELECT recipient_domain, queue_id, event_time,
         (event_type IN ('deferred', 'bounced') AND smtp_code = 0 AND (
            response_text ILIKE 'connect to %'
            OR response_text ILIKE '%No route to host%'
            OR response_text ILIKE '%Network is unreachable%')) AS cf
  FROM smtp_events
  WHERE event_time > now() - toIntervalSecond(?)
    AND event_type != 'received' AND recipient_domain != '' AND queue_id != ''
)
GROUP BY d
HAVING countIf(NOT cf) = 0 AND msgs >= ? AND span_s >= ?
ORDER BY msgs DESC`
	rows, err := s.conn.Query(ctx, q, int64(window.Seconds()), minMessages, int64(minSpan.Seconds()))
	if err != nil {
		return nil, fmt.Errorf("dead recipient domains: %w", err)
	}
	defer rows.Close()
	var out []DeadDomain
	for rows.Next() {
		var d DeadDomain
		var span int64
		if err := rows.Scan(&d.Domain, &d.Messages, &span); err != nil {
			return nil, fmt.Errorf("dead recipient domains: %w", err)
		}
		d.Span = time.Duration(span) * time.Second
		out = append(out, d)
	}
	return out, rows.Err()
}
