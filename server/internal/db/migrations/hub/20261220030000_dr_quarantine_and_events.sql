-- Expand-only disaster recovery quarantine state and event audit log for Hub DB.
-- Valid cause values: db.DRQuarantineCause* (server/internal/db/dr.go).
-- Valid event kind and outcome values: db.DREventKind*, db.DREventOutcome* (server/internal/db/dr.go).
CREATE TABLE IF NOT EXISTS hub_dr_quarantine (
    singleton     SMALLINT PRIMARY KEY DEFAULT 1 CHECK (singleton = 1),
    active        BOOLEAN NOT NULL DEFAULT FALSE,
    cause         TEXT NOT NULL DEFAULT '' CHECK (cause IN ('', 'dr_promote', 'self_fenced', 'manual')),
    promote_ref   TEXT NOT NULL DEFAULT '',
    local_term    BIGINT NOT NULL DEFAULT 0,
    observed_term BIGINT NOT NULL DEFAULT 0,
    observed_from TEXT NOT NULL DEFAULT '',
    reason        TEXT NOT NULL DEFAULT '',
    operator      TEXT NOT NULL DEFAULT '',
    activated_at  TIMESTAMPTZ,
    lifted_at     TIMESTAMPTZ,
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS hub_dr_events (
    seq         BIGSERIAL PRIMARY KEY,
    kind        TEXT NOT NULL CHECK (kind IN ('backup', 'verify', 'promote', 'self_fence', 'unquarantine')),
    outcome     TEXT NOT NULL CHECK (outcome IN ('ok', 'failed', 'active')),
    promote_ref TEXT NOT NULL DEFAULT '',
    operator    TEXT NOT NULL DEFAULT '',
    detail      JSONB NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(detail) = 'object'),
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS hub_dr_events_kind_created_idx ON hub_dr_events (kind, created_at DESC);
