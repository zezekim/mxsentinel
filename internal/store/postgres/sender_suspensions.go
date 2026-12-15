package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// SenderSuspension is one suspension episode of a (sasl_user, sender) pair. See
// migrations/postgres/00031_sender_suspensions.sql and internal/abuse.
type SenderSuspension struct {
	ID         string          `json:"id"`
	TenantID   string          `json:"tenant_id"`
	SASLUser   string          `json:"sasl_user"`
	Sender     string          `json:"sender"`
	Mode       string          `json:"mode"`
	Source     string          `json:"source"`
	Rule       string          `json:"rule"`
	Reason     string          `json:"reason"`
	Detail     json.RawMessage `json:"detail"`
	CreatedAt  time.Time       `json:"created_at"`
	ExpiresAt  time.Time       `json:"expires_at"`
	ReleasedAt *time.Time      `json:"released_at,omitempty"`
	ReleasedBy string          `json:"released_by,omitempty"`
	WHMHeld    bool            `json:"whm_held"`
	Active     bool            `json:"active"`
}

const senderSuspCols = `id, tenant_id, sasl_user, sender, mode, source, rule, reason, detail,
	created_at, expires_at, released_at, released_by, whm_held,
	(released_at IS NULL AND expires_at > now()) AS active`

func scanSenderSuspension(row pgx.Row) (SenderSuspension, error) {
	var s SenderSuspension
	err := row.Scan(&s.ID, &s.TenantID, &s.SASLUser, &s.Sender, &s.Mode, &s.Source, &s.Rule,
		&s.Reason, &s.Detail, &s.CreatedAt, &s.ExpiresAt, &s.ReleasedAt, &s.ReleasedBy, &s.WHMHeld, &s.Active)
	return s, err
}

// SuspendSenderInput is what abused (or an operator) records when suspending a sender.
type SuspendSenderInput struct {
	TenantID string
	SASLUser string
	Sender   string
	Mode     string // dryrun | enforce
	Source   string // auto | manual
	Rule     string
	Reason   string
	Detail   any
	Duration time.Duration
}

// SuspendSender opens a suspension episode for the pair. If one is already open (and not
// expired) it is left alone and created=false is returned — so abused can call this every
// tick without extending an existing suspension. Expired-but-unreleased rows are closed first.
func (s *Store) SuspendSender(ctx context.Context, in SuspendSenderInput) (SenderSuspension, bool, error) {
	detail, err := json.Marshal(in.Detail)
	if err != nil || in.Detail == nil {
		detail = []byte("{}")
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return SenderSuspension{}, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `UPDATE sender_suspensions SET released_at = expires_at, released_by = 'expired'
		WHERE tenant_id = $1 AND sasl_user = $2 AND sender = $3 AND released_at IS NULL AND expires_at <= now()`,
		in.TenantID, in.SASLUser, in.Sender); err != nil {
		return SenderSuspension{}, false, fmt.Errorf("close expired suspension: %w", err)
	}
	row := tx.QueryRow(ctx, `INSERT INTO sender_suspensions
			(tenant_id, sasl_user, sender, mode, source, rule, reason, detail, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, now() + make_interval(secs => $9))
		ON CONFLICT (tenant_id, sasl_user, sender) WHERE released_at IS NULL DO NOTHING
		RETURNING `+senderSuspCols,
		in.TenantID, in.SASLUser, in.Sender, in.Mode, in.Source, in.Rule, in.Reason, detail, in.Duration.Seconds())
	sus, err := scanSenderSuspension(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return SenderSuspension{}, false, tx.Commit(ctx)
	}
	if err != nil {
		return SenderSuspension{}, false, fmt.Errorf("insert suspension: %w", err)
	}
	return sus, true, tx.Commit(ctx)
}

// CountSenderSuspensions counts past episodes (any mode) of a pair since `since`; used to
// escalate the duration of repeat offences.
func (s *Store) CountSenderSuspensions(ctx context.Context, tenantID, saslUser, sender string, since time.Time) (int, error) {
	var n int
	err := s.Pool.QueryRow(ctx, `SELECT count(*) FROM sender_suspensions
		WHERE tenant_id = $1 AND sasl_user = $2 AND sender = $3 AND created_at >= $4`,
		tenantID, saslUser, sender, since).Scan(&n)
	return n, err
}

// ActiveSenderSuspensions returns every currently active suspension across tenants (policyd
// loads this set; it is small).
func (s *Store) ActiveSenderSuspensions(ctx context.Context) ([]SenderSuspension, error) {
	return s.querySenderSuspensions(ctx, `SELECT `+senderSuspCols+` FROM sender_suspensions
		WHERE released_at IS NULL AND expires_at > now()`)
}

// ListSenderSuspensions returns a tenant's suspensions, newest first.
func (s *Store) ListSenderSuspensions(ctx context.Context, tenantID string, activeOnly bool, limit int) ([]SenderSuspension, error) {
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	q := `SELECT ` + senderSuspCols + ` FROM sender_suspensions WHERE tenant_id = $1`
	if activeOnly {
		q += ` AND released_at IS NULL AND expires_at > now()`
	}
	q += ` ORDER BY created_at DESC LIMIT $2`
	return s.querySenderSuspensions(ctx, q, tenantID, limit)
}

func (s *Store) querySenderSuspensions(ctx context.Context, q string, args ...any) ([]SenderSuspension, error) {
	rows, err := s.Pool.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("query suspensions: %w", err)
	}
	defer rows.Close()
	var out []SenderSuspension
	for rows.Next() {
		sus, err := scanSenderSuspension(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sus)
	}
	return out, rows.Err()
}

// ReleaseSenderSuspension ends a suspension early. found=false if no open episode had that id.
func (s *Store) ReleaseSenderSuspension(ctx context.Context, tenantID, id, by string) (SenderSuspension, bool, error) {
	row := s.Pool.QueryRow(ctx, `UPDATE sender_suspensions SET released_at = now(), released_by = $3
		WHERE tenant_id = $1 AND id = $2 AND released_at IS NULL RETURNING `+senderSuspCols, tenantID, id, by)
	sus, err := scanSenderSuspension(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return SenderSuspension{}, false, nil
	}
	return sus, err == nil, err
}

// PromoteSenderSuspension flips a dry-run episode to enforce (operator confirms a detection).
func (s *Store) PromoteSenderSuspension(ctx context.Context, tenantID, id string) (bool, error) {
	tag, err := s.Pool.Exec(ctx, `UPDATE sender_suspensions SET mode = 'enforce'
		WHERE tenant_id = $1 AND id = $2 AND released_at IS NULL AND expires_at > now()`, tenantID, id)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// MarkSenderSuspensionWHMHeld records that the account was also held at the cPanel server.
func (s *Store) MarkSenderSuspensionWHMHeld(ctx context.Context, id string, held bool) error {
	_, err := s.Pool.Exec(ctx, `UPDATE sender_suspensions SET whm_held = $2 WHERE id = $1`, id, held)
	return err
}

// ReleasedWHMHeldSuspensions returns closed/expired episodes still marked whm_held, so abused
// can lift the WHM hold. Expired-but-open rows are included.
func (s *Store) ReleasedWHMHeldSuspensions(ctx context.Context) ([]SenderSuspension, error) {
	return s.querySenderSuspensions(ctx, `SELECT `+senderSuspCols+` FROM sender_suspensions
		WHERE whm_held AND (released_at IS NOT NULL OR expires_at <= now())`)
}

// SenderAllowEntry is one never-suspend pair. SASLUser "" matches any login.
type SenderAllowEntry struct {
	TenantID  string    `json:"tenant_id"`
	SASLUser  string    `json:"sasl_user"`
	Sender    string    `json:"sender"`
	Note      string    `json:"note"`
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
}

// AllowSender adds (or updates the note of) an allowlist entry.
func (s *Store) AllowSender(ctx context.Context, e SenderAllowEntry) error {
	_, err := s.Pool.Exec(ctx, `INSERT INTO sender_allowlist (tenant_id, sasl_user, sender, note, created_by)
		VALUES ($1, $2, $3, $4, $5) ON CONFLICT (tenant_id, sasl_user, sender) DO UPDATE SET note = EXCLUDED.note`,
		e.TenantID, e.SASLUser, e.Sender, e.Note, e.CreatedBy)
	return err
}

// RemoveSenderAllow deletes an allowlist entry.
func (s *Store) RemoveSenderAllow(ctx context.Context, tenantID, saslUser, sender string) (bool, error) {
	tag, err := s.Pool.Exec(ctx, `DELETE FROM sender_allowlist WHERE tenant_id = $1 AND sasl_user = $2 AND sender = $3`,
		tenantID, saslUser, sender)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// ListSenderAllowlist returns allowlist entries; tenantID "" returns all tenants (abused).
func (s *Store) ListSenderAllowlist(ctx context.Context, tenantID string) ([]SenderAllowEntry, error) {
	rows, err := s.Pool.Query(ctx, `SELECT tenant_id, sasl_user, sender, note, created_by, created_at
		FROM sender_allowlist WHERE $1 = '' OR tenant_id::text = $1 ORDER BY created_at DESC`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SenderAllowEntry
	for rows.Next() {
		var e SenderAllowEntry
		if err := rows.Scan(&e.TenantID, &e.SASLUser, &e.Sender, &e.Note, &e.CreatedBy, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// EnforcedSuppressionHashes returns every tenant's active suppression hashes in the given
// categories (policyd: reject RCPT to recipients that already hard-bounced). Keyed by tenant.
func (s *Store) EnforcedSuppressionHashes(ctx context.Context, categories []string) (map[string]map[string]struct{}, error) {
	rows, err := s.Pool.Query(ctx, `SELECT tenant_id::text, recipient_hash FROM suppression_entries
		WHERE (expires_at IS NULL OR expires_at > now()) AND category = ANY($1)`, categories)
	if err != nil {
		return nil, fmt.Errorf("enforced suppression: %w", err)
	}
	defer rows.Close()
	out := map[string]map[string]struct{}{}
	for rows.Next() {
		var t, h string
		if err := rows.Scan(&t, &h); err != nil {
			return nil, err
		}
		if out[t] == nil {
			out[t] = map[string]struct{}{}
		}
		out[t][h] = struct{}{}
	}
	return out, rows.Err()
}
