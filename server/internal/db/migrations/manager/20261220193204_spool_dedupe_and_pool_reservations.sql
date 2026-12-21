-- Expand-only persistence for resident-node offline spool deduplication and execution-pool concurrency reservations.
-- Valid kind values: db.SpoolDedupeKindNotify, db.SpoolDedupeKindHookEvent (server/internal/db/spool_dedupe.go).
CREATE TABLE IF NOT EXISTS node_spool_dedupe (
    machine_id text NOT NULL CHECK (machine_id <> ''),
    spool_id   text NOT NULL CHECK (spool_id <> ''),
    kind       text NOT NULL CHECK (kind IN ('notify', 'hook_event')),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    expires_at timestamptz NOT NULL,
    PRIMARY KEY (machine_id, spool_id, kind)
);
CREATE INDEX IF NOT EXISTS idx_node_spool_dedupe_expires_at ON node_spool_dedupe (expires_at);

CREATE TABLE IF NOT EXISTS execution_pool_reservations (
    reservation_id text PRIMARY KEY CHECK (reservation_id <> ''),
    pool_id        text NOT NULL CHECK (pool_id <> ''),
    group_name     text NOT NULL CHECK (group_name <> ''),
    holder         text NOT NULL DEFAULT '',
    writer_epoch   bigint NOT NULL DEFAULT 0 CHECK (writer_epoch >= 0),
    created_at     timestamptz NOT NULL DEFAULT clock_timestamp(),
    expires_at     timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_execution_pool_reservations_group_expires ON execution_pool_reservations (group_name, expires_at);
CREATE INDEX IF NOT EXISTS idx_execution_pool_reservations_expires_at ON execution_pool_reservations (expires_at);
