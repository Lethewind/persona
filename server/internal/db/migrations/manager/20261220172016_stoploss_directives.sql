-- Expand-only Manager sequence and table for persistent propagating drain/cancel stop-loss directives.
-- Enum CHECK values match proto constants: StopLossScope*, StopLossAction*, StopLossState*.
CREATE SEQUENCE IF NOT EXISTS stoploss_revision_seq START WITH 1 INCREMENT BY 1 NO CYCLE;

CREATE TABLE IF NOT EXISTS stoploss_directives (
    id           text PRIMARY KEY CHECK (length(id) BETWEEN 1 AND 128),
    scope_kind   text NOT NULL CHECK (scope_kind IN ('workflow', 'direction', 'launcher', 'model', 'machine')),
    scope_target text NOT NULL CHECK (length(scope_target) BETWEEN 1 AND 256),
    action_kind  text NOT NULL CHECK (action_kind IN ('drain', 'cancel')),
    state        text NOT NULL DEFAULT 'active' CHECK (state IN ('active', 'cleared', 'expired')),
    reason       text NOT NULL DEFAULT '' CHECK (length(reason) <= 512),
    created_by   text NOT NULL DEFAULT '' CHECK (length(created_by) <= 128),
    cleared_by   text NOT NULL DEFAULT '' CHECK (length(cleared_by) <= 128),
    revision     bigint NOT NULL DEFAULT nextval('stoploss_revision_seq') CHECK (revision >= 1),
    created_at   timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at   timestamptz NOT NULL DEFAULT clock_timestamp(),
    expires_at   timestamptz,
    cleared_at   timestamptz
);

CREATE INDEX IF NOT EXISTS idx_stoploss_directives_active_rev
    ON stoploss_directives (revision DESC)
    WHERE state = 'active';

CREATE INDEX IF NOT EXISTS idx_stoploss_directives_scope_active
    ON stoploss_directives (scope_kind, scope_target)
    WHERE state = 'active';
