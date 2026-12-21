-- Follow-up to 20261216101500_dispatch_wait_registry. The original migration created the outbox
-- without a claim lease; an earlier integrated head (same version number) may already have applied
-- that shape, and the create-table guard does not add columns to an existing table. Add the lease
-- columns idempotently so both fresh and upgraded databases converge. A live lease prevents a
-- second relay consumer from claiming a row between claim commit and delivery completion; an
-- expired lease lets a crashed owner's row be redelivered (at-least-once, EventID-deduped).
ALTER TABLE dispatch_wait_wake_outbox
    ADD COLUMN IF NOT EXISTS lease_owner text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS leased_at timestamptz,
    ADD COLUMN IF NOT EXISTS lease_until timestamptz;

CREATE INDEX IF NOT EXISTS idx_dispatch_wait_outbox_lease
    ON dispatch_wait_wake_outbox(lease_until)
    WHERE delivered_at IS NULL AND lease_until IS NOT NULL;
