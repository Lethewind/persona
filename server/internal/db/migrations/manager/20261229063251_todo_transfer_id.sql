-- Current writers checkpoint the route and revision with the assignment.
-- N-1 omits these columns on UPDATE and ON CONFLICT. A same-owner rewrite
-- and a round trip can have identical final rows. Prefer an extra alert
-- during mixed-version operation over losing the return to an earlier owner.
ALTER TABLE todo_supervision
    ADD COLUMN transfer_intent text NOT NULL DEFAULT '',
    ADD COLUMN transfer_supervisor text,
    ADD COLUMN transfer_source text,
    ADD COLUMN transfer_updated_at timestamptz;

UPDATE todo_supervision
SET transfer_supervisor = supervisor, transfer_source = supervisor_source, transfer_updated_at = updated_at;

-- Keep the same identity for reads, RETURNING and the next assignment CAS.
-- The fingerprint uses fixed-width components and the binary UTC instant.
ALTER TABLE todo_supervision ADD COLUMN transfer_id text GENERATED ALWAYS AS (
    CASE WHEN supervisor = transfer_supervisor AND supervisor_source = transfer_source
              AND updated_at = transfer_updated_at THEN transfer_intent
         ELSE 'legacy:' || md5(md5(todo_id) || md5(supervisor) || md5(supervisor_source)
                               || encode(timestamptz_send(updated_at), 'hex'))
    END
) STORED;
