-- Latest authoritative diagnostic for an open episode. reason_code remains
-- the stable episode reason used by notification identity and escalation.
ALTER TABLE supervised_jobs ADD COLUMN latest_reason_code text NOT NULL DEFAULT '';
