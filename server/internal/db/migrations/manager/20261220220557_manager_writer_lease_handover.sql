-- Expand-only handover columns for zero-503 manager writer lease handover (W5-1a).
ALTER TABLE manager_writer_leases
    ADD COLUMN IF NOT EXISTS handover_to text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS takeback_token text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS handover_until timestamptz,
    ADD COLUMN IF NOT EXISTS probation boolean NOT NULL DEFAULT false;
