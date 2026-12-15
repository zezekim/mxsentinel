-- +goose Up
-- Per-sender outbound suspensions (cmd/abused → cmd/policyd).
--
-- One row per suspension EPISODE of one (sasl_user, sender) pair — the unit of abuse on a
-- shared cPanel relay, where one SASL login is a whole server. abused writes rows when a
-- sender trips internal/abuse rules; policyd loads the active ones and REJECTs that sender
-- at RCPT time, before the mail can reach a receiver and hurt the shared IPs.
--
-- mode:   'dryrun'  — recorded and alerted, NOT enforced (policyd logs "would reject")
--         'enforce' — policyd rejects the sender
-- source: 'auto' (abused) | 'manual' (API / mxctl)
-- A row is active while released_at IS NULL AND expires_at > now(). Releasing early (API)
-- sets released_at/released_by; history is kept so repeat offences escalate the duration.
--
-- sender_allowlist: pairs abused must never suspend (sasl_user '' = any login). Manual
-- release from the dashboard can optionally add one.

CREATE TABLE sender_suspensions (
    id           UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id    UUID        NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    sasl_user    TEXT        NOT NULL DEFAULT '',
    sender       TEXT        NOT NULL,
    mode         TEXT        NOT NULL DEFAULT 'dryrun' CHECK (mode IN ('dryrun', 'enforce')),
    source       TEXT        NOT NULL DEFAULT 'auto' CHECK (source IN ('auto', 'manual')),
    rule         TEXT        NOT NULL DEFAULT '',
    reason       TEXT        NOT NULL DEFAULT '',
    detail       JSONB       NOT NULL DEFAULT '{}',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at   TIMESTAMPTZ NOT NULL,
    released_at  TIMESTAMPTZ,
    released_by  TEXT        NOT NULL DEFAULT '',
    whm_held     BOOLEAN     NOT NULL DEFAULT FALSE
);
CREATE INDEX idx_sender_susp_active ON sender_suspensions (expires_at) WHERE released_at IS NULL;
CREATE INDEX idx_sender_susp_pair ON sender_suspensions (tenant_id, sasl_user, sender, created_at DESC);
-- At most one live episode per pair.
CREATE UNIQUE INDEX uq_sender_susp_open ON sender_suspensions (tenant_id, sasl_user, sender) WHERE released_at IS NULL;

CREATE TABLE sender_allowlist (
    tenant_id  UUID        NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    sasl_user  TEXT        NOT NULL DEFAULT '',
    sender     TEXT        NOT NULL,
    note       TEXT        NOT NULL DEFAULT '',
    created_by TEXT        NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, sasl_user, sender)
);

-- +goose Down
DROP TABLE IF EXISTS sender_allowlist;
DROP TABLE IF EXISTS sender_suspensions;
