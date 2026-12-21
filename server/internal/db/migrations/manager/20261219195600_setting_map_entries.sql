-- Seed entries without changing the document an older writer may still own.
-- The first split write reconciles the entire snapshot under the parent lock,
-- including any legacy edits and removals since this backfill.
CREATE TABLE IF NOT EXISTS setting_map_entries (
    setting_key text NOT NULL REFERENCES settings(key) ON DELETE CASCADE,
    member text NOT NULL,
    payload jsonb NOT NULL, -- opaque: existing map members retain their complete, version-specific JSON shape
    PRIMARY KEY (setting_key, member)
) WITH (vacuum_truncate = false, toast.vacuum_truncate = false);

INSERT INTO setting_map_entries (setting_key, member, payload)
SELECT s.key, e.key, e.value
FROM settings s
CROSS JOIN LATERAL jsonb_each(CASE WHEN jsonb_typeof(s.value) = 'object' THEN s.value ELSE '{}'::jsonb END) e
WHERE s.key IN ('sessions.archived', 'assistant.acceptance', 'assistant.todo_stages')
ON CONFLICT DO NOTHING;
