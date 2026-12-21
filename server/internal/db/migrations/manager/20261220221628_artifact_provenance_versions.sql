-- Expand-only Manager tables for shared skill, memory file, rulebook, and project lesson
-- provenance versioning and unattended overwrite staging.
-- Enum CHECK values match assistantwire constants: ArtifactKind*, ProvenanceSource*, ProvenanceStageStatus*.

CREATE TABLE IF NOT EXISTS artifact_provenance_versions (
    artifact_id           text NOT NULL CHECK (length(artifact_id) BETWEEN 1 AND 256),
    version               bigint NOT NULL CHECK (version > 0),
    artifact_kind         text NOT NULL CHECK (artifact_kind IN ('memory_file', 'shared_skill', 'rulebook', 'project_lesson')),
    scope                 text NOT NULL DEFAULT '',
    name                  text NOT NULL CHECK (length(name) BETWEEN 1 AND 256),
    source                text NOT NULL CHECK (source IN ('owner_manual', 'automated_retro', 'skill_sync', 'agent_proposal', 'owner_rollback')),
    pinned_owner          boolean NOT NULL DEFAULT false,
    author                text NOT NULL DEFAULT '',
    machine_id            text NOT NULL DEFAULT '',
    session_ref           text NOT NULL DEFAULT '',
    lineage_id            text NOT NULL DEFAULT '',
    prev_digest           text NOT NULL DEFAULT '',
    content_digest        text NOT NULL CHECK (content_digest <> ''),
    content_text          text NOT NULL,
    content_bytes         bigint NOT NULL DEFAULT 0 CHECK (content_bytes >= 0),
    restored_from_version bigint NOT NULL DEFAULT 0 CHECK (restored_from_version >= 0),
    note                  text NOT NULL DEFAULT '',
    created_at            timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (artifact_id, version)
);

CREATE INDEX IF NOT EXISTS idx_artifact_provenance_versions_lookup
    ON artifact_provenance_versions (artifact_kind, scope, name, version DESC);

CREATE INDEX IF NOT EXISTS idx_artifact_provenance_versions_created
    ON artifact_provenance_versions (created_at DESC);

CREATE TABLE IF NOT EXISTS artifact_provenance_staged (
    stage_id         text PRIMARY KEY CHECK (length(stage_id) BETWEEN 1 AND 128),
    artifact_id      text NOT NULL CHECK (length(artifact_id) BETWEEN 1 AND 256),
    artifact_kind    text NOT NULL CHECK (artifact_kind IN ('memory_file', 'shared_skill', 'rulebook', 'project_lesson')),
    scope            text NOT NULL DEFAULT '',
    name             text NOT NULL CHECK (length(name) BETWEEN 1 AND 256),
    source           text NOT NULL CHECK (source IN ('automated_retro', 'agent_proposal', 'skill_sync')),
    base_version     bigint NOT NULL DEFAULT 0 CHECK (base_version >= 0),
    base_digest      text NOT NULL DEFAULT '',
    proposed_digest  text NOT NULL CHECK (proposed_digest <> ''),
    proposed_content text NOT NULL,
    author           text NOT NULL DEFAULT '',
    machine_id       text NOT NULL DEFAULT '',
    session_ref      text NOT NULL DEFAULT '',
    lineage_id       text NOT NULL DEFAULT '',
    reason           text NOT NULL DEFAULT '',
    status           text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'rejected')),
    decided_by       text NOT NULL DEFAULT '',
    created_at       timestamptz NOT NULL DEFAULT clock_timestamp(),
    decided_at       timestamptz
);

CREATE INDEX IF NOT EXISTS idx_artifact_provenance_staged_status_created
    ON artifact_provenance_staged (status, created_at DESC);

CREATE INDEX IF NOT EXISTS idx_artifact_provenance_staged_artifact_status
    ON artifact_provenance_staged (artifact_id, status);
