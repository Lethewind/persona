-- Session-level minute shards for task attribution (#33440, batch 11).
--
-- machine_usage rows are aggregated buckets with no session identity. The node
-- already partitions each report bucket by local session
-- (proto.UsageReportBucket.Sessions); these shards persist that split at the
-- same minute/model/launcher/agent/dir key, in the same transaction as the
-- parent bucket write. They are a decomposition of the parent totals, never an
-- extra ledger: every shard's four counts plus requests sum to its parent row.
--
-- Only minute (step = 60) shards are stored. Rollups delete the fine parent
-- rows after folding them, so the shards are removed with their parent minute
-- rows by the same retention/rollup windows; historical aggregated rows are
-- never reverse-derived. A row with session_id = '' is the node's unsplit
-- remainder and is not attributable to a task.
CREATE TABLE IF NOT EXISTS usage_session_shards (
    machine_id  text        NOT NULL,
    ts          timestamptz NOT NULL, -- the parent minute's start
    model       text        NOT NULL,
    launcher    text        NOT NULL DEFAULT '',
    agent       text        NOT NULL DEFAULT '',
    dir         text        NOT NULL DEFAULT '',
    session_id  text        NOT NULL,
    input       bigint      NOT NULL DEFAULT 0,
    cache_write bigint      NOT NULL DEFAULT 0,
    cache_read  bigint      NOT NULL DEFAULT 0,
    output      bigint      NOT NULL DEFAULT 0,
    requests    integer     NOT NULL DEFAULT 0,
    PRIMARY KEY (machine_id, ts, model, launcher, agent, dir, session_id)
);

CREATE INDEX IF NOT EXISTS usage_session_shards_ts ON usage_session_shards (ts);
CREATE INDEX IF NOT EXISTS usage_session_shards_session
    ON usage_session_shards (machine_id, session_id, ts);

-- Replacement semantics for a node's full window: the parent minute rows for
-- the re-sent window are replaced/deleted by the existing put path; shards are
-- replaced per exact key with an upsert in queueUsage. Pruning keeps parity
-- with machine_usage minute retention.
