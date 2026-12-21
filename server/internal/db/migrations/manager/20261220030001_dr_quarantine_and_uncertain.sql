-- Expand-only disaster recovery quarantine state, uncertain side-effect ledger,
-- event audit log, and prepared_approvals 'uncertain' state expansion for Manager DB.
-- Valid enum values: db.DR* and db.PreparedApproval* (server/internal/db/dr.go, prepared_approvals.go).
CREATE TABLE IF NOT EXISTS manager_dr_quarantine (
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

CREATE TABLE IF NOT EXISTS dr_uncertain_side_effects (
    seq          BIGSERIAL PRIMARY KEY,
    promote_ref  TEXT NOT NULL CHECK (promote_ref <> ''),
    source_table TEXT NOT NULL CHECK (source_table <> ''),
    row_key      TEXT NOT NULL CHECK (row_key <> ''),
    item_kind    TEXT NOT NULL CHECK (item_kind IN ('outbox_push', 'outbox_broadcast', 'prepared_approval', 'sent_message', 'sent_as_user', 'client_op', 'hub_push_sent', 'schedule', 'task')),
    prior_state  TEXT NOT NULL DEFAULT '' CHECK (prior_state IN ('', 'queued', 'composing', 'pending', 'executing', 'sending', 'leased')),
    state        TEXT NOT NULL DEFAULT 'uncertain' CHECK (state IN ('uncertain', 'confirmed_sent', 'discarded', 'reconciled')),
    summary      TEXT NOT NULL DEFAULT '',
    payload      BYTEA,
    note         TEXT NOT NULL DEFAULT '',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    resolved_at  TIMESTAMPTZ,
    UNIQUE (promote_ref, source_table, row_key)
);

CREATE INDEX IF NOT EXISTS dr_uncertain_side_effects_state_idx
    ON dr_uncertain_side_effects (state, seq)
    WHERE state = 'uncertain';

CREATE TABLE IF NOT EXISTS manager_dr_events (
    seq         BIGSERIAL PRIMARY KEY,
    kind        TEXT NOT NULL CHECK (kind IN ('backup', 'verify', 'promote', 'self_fence', 'unquarantine')),
    outcome     TEXT NOT NULL CHECK (outcome IN ('ok', 'failed', 'active')),
    promote_ref TEXT NOT NULL DEFAULT '',
    operator    TEXT NOT NULL DEFAULT '',
    detail      JSONB NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(detail) = 'object'),
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS manager_dr_events_kind_created_idx ON manager_dr_events (kind, created_at DESC);

ALTER TABLE prepared_approvals
    DROP CONSTRAINT IF EXISTS prepared_approvals_state_check,
    ADD CONSTRAINT prepared_approvals_state_check CHECK (
        state IN (
            'composing', 'pending', 'executing',
            'completed', 'denied', 'cancelled', 'withdrawn', 'expired', 'failed', 'uncertain'
        )
    );
