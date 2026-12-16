package clickhouse

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// MessageOutcomes counts MESSAGES by their final fate, as opposed to the per-event
// counts everything else in analytics reports.
//
// The distinction matters a great deal here. smtp_events holds one row per delivery
// ATTEMPT, and a deferred message is retried until it delivers, hard-fails, or ages
// out — so a single stuck message can contribute hundreds of "deferred" rows. Counting
// events therefore understates delivery badly: over a representative 30 days this
// tenant logged 280k deferral events from just 9.4k messages (~30 retries each, worst
// case 333), dragging the event-level delivered share down to ~29% while ~80% of
// messages actually did get delivered.
//
// Every message lands in exactly one of DeliveredFinal / Bounced / Rejected /
// StillRetrying, so those four sum to Messages and their shares sum to 100%.
type MessageOutcomes struct {
	Messages              uint64
	FirstAttemptDelivered uint64
	DeliveredFinal        uint64
	Bounced               uint64
	Rejected              uint64
	PermanentlyFailed     uint64 // derived: Bounced + Rejected
	StillRetrying         uint64
	EverDeferred          uint64
	DeferralEvents        uint64
}

// The per-message rollup is shared by every outcome query: the inner SELECT collapses
// the event stream to one row per message (what its first and last attempt said, whether
// it ever succeeded, how many times it was deferred), and the outer SELECT buckets those
// rows. Grouped variants carry an extra key alongside queue_id, so a message attempted at
// two providers is counted once per provider.
const (
	perMessageAggregates = `
		argMin(event_type, event_time) AS first_type,
		argMax(event_type, event_time) AS final_type,
		maxIf(1, event_type = 'delivered')                    AS got_delivered,
		countIf(event_type = 'deferred')                      AS defers`

	messageOutcomeProjection = `
	count()                                                   AS messages,
	countIf(first_type = 'delivered')                         AS first_attempt_delivered,
	sum(got_delivered)                                        AS delivered_final,
	countIf(got_delivered = 0 AND final_type = 'bounced')     AS bounced,
	countIf(got_delivered = 0 AND final_type = 'rejected')    AS rejected,
	countIf(got_delivered = 0 AND final_type = 'deferred')    AS still_retrying,
	countIf(defers > 0)                                       AS ever_deferred,
	sum(defers)                                               AS deferral_events`
)

// messageOutcomeFilter builds the WHERE clause shared by the per-message rollups.
//
// 'received' events are excluded: they record acceptance into the relay, not an outbound
// delivery attempt, so counting them would inflate the denominator with messages that
// have not been attempted yet. Rows without a queue id cannot be tied to a message at all.
//
// Mail the relay did not carry for a customer is excluded too (nonCustomerMail):
//   - bounce notices the relay generated itself (null sender, no SASL login). Each one
//     restates a customer failure that is already counted, and those addressed to
//     cPanel hostnames are refused by design, so counting them double-counts failures;
//   - mail delivered to a local service (mx_host loopback), i.e. inbound DMARC reports
//     handed to the dmarcrelay transport, which would flatter the rate.
//
// since/until are optional; the zero value means unbounded on that side.
func messageOutcomeFilter(tenantID string, since, until time.Time) (string, []any) {
	var b strings.Builder
	b.WriteString("tenant_id = ? AND queue_id != '' AND event_type != 'received' AND NOT " + nonCustomerMail)
	args := []any{tenantID}
	if !since.IsZero() {
		b.WriteString(" AND event_time >= ?")
		args = append(args, since)
	}
	if !until.IsZero() {
		b.WriteString(" AND event_time <= ?")
		args = append(args, until)
	}
	return b.String(), args
}

// nonCustomerMail matches smtp_events rows that are not customer mail; see messageOutcomeFilter.
const nonCustomerMail = `((sasl_username = '' AND envelope_from = '') OR mx_host IN ('127.0.0.1', '::1', 'localhost'))`

// rowScanner is satisfied by both driver.Row and driver.Rows.
type rowScanner interface{ Scan(dest ...any) error }

// scanMessageOutcomes reads one messageOutcomeProjection row and fills the derived total.
func scanMessageOutcomes(sc rowScanner, o *MessageOutcomes, extra ...any) error {
	dest := make([]any, 0, len(extra)+8)
	dest = append(dest, extra...)
	dest = append(dest,
		&o.Messages,
		&o.FirstAttemptDelivered,
		&o.DeliveredFinal,
		&o.Bounced,
		&o.Rejected,
		&o.StillRetrying,
		&o.EverDeferred,
		&o.DeferralEvents,
	)
	if err := sc.Scan(dest...); err != nil {
		return err
	}
	o.PermanentlyFailed = o.Bounced + o.Rejected
	return nil
}

// DeliveryOutcomes reports how a tenant's messages ended up over the window.
func (s *Store) DeliveryOutcomes(ctx context.Context, tenantID string, since, until time.Time) (MessageOutcomes, error) {
	where, args := messageOutcomeFilter(tenantID, since, until)
	return s.messageOutcomes(ctx, where, args)
}

// DeliveryOutcomesForDomain is DeliveryOutcomes scoped to mail sent from one domain.
// It is the per-domain counterpart of the overview's headline figures, so a customer
// report and the dashboard quote the same number.
func (s *Store) DeliveryOutcomesForDomain(ctx context.Context, tenantID, fromDomain string, since, until time.Time) (MessageOutcomes, error) {
	where, args := messageOutcomeFilter(tenantID, since, until)
	where += " AND from_domain = ?"
	args = append(args, fromDomain)
	return s.messageOutcomes(ctx, where, args)
}

func (s *Store) messageOutcomes(ctx context.Context, where string, args []any) (MessageOutcomes, error) {
	query := fmt.Sprintf(`
WITH per_msg AS (
	SELECT queue_id,%s
	FROM smtp_events
	WHERE %s
	GROUP BY queue_id
)
SELECT%s
FROM per_msg`, perMessageAggregates, where, messageOutcomeProjection)

	var o MessageOutcomes
	if err := scanMessageOutcomes(s.conn.QueryRow(ctx, query, args...), &o); err != nil {
		return MessageOutcomes{}, fmt.Errorf("delivery outcomes: %w", err)
	}
	return o, nil
}
