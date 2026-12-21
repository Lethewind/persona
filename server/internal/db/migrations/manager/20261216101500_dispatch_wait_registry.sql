-- Dispatch condition-wait registry (wait line, todo_a3d20b5b63d14ca4 / PR #33476).
-- One row per deterministic wait key. The JSON body is the canonical dispatchwait.Record; the
-- columns are the optimistic-CAS fence and the indexes the recovery sweep needs. The table is
-- owned by the assistant manager set and is inert until the hub assembly wires the wait switch.
CREATE TABLE IF NOT EXISTS dispatch_wait_records (
    key                text PRIMARY KEY,
    wait_id            text NOT NULL,
    todo_id            text NOT NULL DEFAULT '',
    revision           text NOT NULL DEFAULT '',
    action_key         text NOT NULL DEFAULT '',
    attempt_id         text NOT NULL DEFAULT '',
    generation         bigint NOT NULL DEFAULT 0,
    condition          jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(condition) = 'object'),
    baseline_cursor    text NOT NULL DEFAULT '',
    baseline_value     text NOT NULL DEFAULT '',
    cursor             text NOT NULL DEFAULT '',
    deadline           timestamptz NOT NULL,
    outcome            text NOT NULL DEFAULT ''
                       CHECK (outcome IN ('', 'hit', 'timeout', 'cancelled', 'superseded')),
    wake_event_id      text NOT NULL DEFAULT '',
    wake_at            timestamptz,
    registered_at      timestamptz NOT NULL,
    updated_at         timestamptz NOT NULL,
    last_fault         text NOT NULL DEFAULT '',
    consumed_events    jsonb NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(consumed_events) = 'array'),
    body               jsonb NOT NULL CHECK (jsonb_typeof(body) = 'object')
);

-- Recovery sweep: open waits whose deadline has not passed, plus deadline expiry candidates.
CREATE INDEX IF NOT EXISTS idx_dispatch_wait_open
    ON dispatch_wait_records(deadline) WHERE outcome = '';

-- The single-wake outbox. A row is inserted in the same transaction that wins the open->hit CAS,
-- so a wake is never lost on a process crash. Delivery is at-least-once; the hub resume entrypoint
-- dedupes on (key, wake_event_id), which the state machine makes stable.
CREATE TABLE IF NOT EXISTS dispatch_wait_wake_outbox (
    event_id     text PRIMARY KEY,
    key          text NOT NULL,
    wait_id      text NOT NULL,
    todo_id      text NOT NULL DEFAULT '',
    generation   bigint NOT NULL DEFAULT 0,
    outcome      text NOT NULL DEFAULT 'hit',
    wake_at      timestamptz NOT NULL,
    body         jsonb NOT NULL CHECK (jsonb_typeof(body) = 'object'),
    delivered_at timestamptz,
    attempts     int NOT NULL DEFAULT 0,
    last_error   text NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_dispatch_wait_outbox_pending
    ON dispatch_wait_wake_outbox(wake_at) WHERE delivered_at IS NULL;
