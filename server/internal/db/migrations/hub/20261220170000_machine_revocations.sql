-- Expand-only machine revocation blacklist for compromised node one-click revocation.
CREATE TABLE IF NOT EXISTS machine_revocations (
    machine_id text PRIMARY KEY,
    machine_uid text NOT NULL DEFAULT '',
    reason text NOT NULL DEFAULT '',
    revoked_by text NOT NULL DEFAULT '',
    revoked_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS machine_revocations_uid_idx
    ON machine_revocations (machine_uid) WHERE machine_uid <> '';
