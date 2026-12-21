-- Expand-only staged next SPKI fingerprint column for zero-downtime mesh peer TLS rotation.
ALTER TABLE peers ADD COLUMN IF NOT EXISTS fp_next text NOT NULL DEFAULT '';
