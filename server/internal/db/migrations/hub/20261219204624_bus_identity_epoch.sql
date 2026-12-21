ALTER TABLE bus_identities
    ADD COLUMN IF NOT EXISTS bus_epoch bigint NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS writer_epoch bigint NOT NULL DEFAULT 0;
