CREATE TABLE IF NOT EXISTS manager_writer_leases (
    lease_key   text PRIMARY KEY CHECK (lease_key <> ''),
    epoch       bigint NOT NULL CHECK (epoch > 0),
    holder      text NOT NULL CHECK (holder <> ''),
    token       text NOT NULL CHECK (token <> ''),
    acquired_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    expires_at  timestamptz NOT NULL,
    released    boolean NOT NULL DEFAULT false,
    updated_at  timestamptz NOT NULL DEFAULT now()
) WITH (vacuum_truncate = false);

-- Including epoch and released in a non-partial unique index causes PostgreSQL to
-- acquire FOR UPDATE (LockTupleExclusive) whenever Acquire, Takeover, or Release
-- changes epoch or released, while Renew and Reclaim update only expires_at and
-- updated_at and therefore acquire FOR NO KEY UPDATE (compatible with FOR KEY SHARE
-- write fences).
CREATE UNIQUE INDEX IF NOT EXISTS manager_writer_leases_fence_idx
    ON manager_writer_leases (lease_key, epoch, released);

INSERT INTO manager_writer_leases (lease_key, epoch, holder, token, acquired_at, expires_at, released, updated_at)
SELECT
    key,
    epoch,
    holder,
    token,
    COALESCE(acquired_at, updated_at, clock_timestamp()),
    expires_at,
    released,
    COALESCE(updated_at, now())
FROM (
    SELECT
        s.key,
        CASE
            WHEN jsonb_typeof(s.value) = 'object' AND COALESCE(s.value->>'epoch', '') ~ '^[1-9][0-9]{0,17}$'
            THEN (s.value->>'epoch')::bigint
        END AS epoch,
        CASE
            WHEN jsonb_typeof(s.value) = 'object'
            THEN COALESCE(s.value->>'holder', '')
        END AS holder,
        CASE
            WHEN jsonb_typeof(s.value) = 'object'
            THEN COALESCE(s.value->>'token', '')
        END AS token,
        CASE
            WHEN jsonb_typeof(s.value) = 'object'
                 AND s.value ? 'acquired_at'
                 AND pg_input_is_valid(s.value->>'acquired_at', 'timestamptz')
            THEN (s.value->>'acquired_at')::timestamptz
        END AS acquired_at,
        CASE
            WHEN jsonb_typeof(s.value) = 'object'
                 AND s.value ? 'expires_at'
                 AND pg_input_is_valid(s.value->>'expires_at', 'timestamptz')
            THEN (s.value->>'expires_at')::timestamptz
        END AS expires_at,
        CASE
            WHEN jsonb_typeof(s.value) = 'object' AND lower(COALESCE(s.value->>'released', '')) IN ('true', 'false')
            THEN (s.value->>'released')::boolean
            ELSE false
        END AS released,
        s.updated_at
    FROM settings s
    WHERE s.key = 'assistant.writer_lease'
) AS legacy
WHERE epoch IS NOT NULL
  AND epoch > 0
  AND holder <> ''
  AND token <> ''
  AND expires_at IS NOT NULL
ON CONFLICT (lease_key) DO NOTHING;
