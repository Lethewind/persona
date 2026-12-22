package db

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	// ArtifactTextSnapshotMaxBytes bounds text snapshots (memory files, rulebooks, project lessons).
	ArtifactTextSnapshotMaxBytes = 512 << 10
	// ArtifactSkillArchiveMaxRawBytes bounds raw shared skill ZIP archives snapshotted in provenance (2 MiB).
	ArtifactSkillArchiveMaxRawBytes = 2 << 20
	// ArtifactSkillSnapshotMaxBytes bounds base64-encoded shared skill archive snapshots (2,796,204 bytes for 2 MiB raw ZIP).
	ArtifactSkillSnapshotMaxBytes = ((ArtifactSkillArchiveMaxRawBytes + 2) / 3) * 4
)

var (
	ErrArtifactProvenanceNotFound   = errors.New("artifact provenance record not found")
	ErrArtifactVersionConflict      = errors.New("artifact provenance version conflict")
	ErrArtifactContentTooLarge      = errors.New("artifact provenance snapshot exceeds size limit")
	ErrArtifactDigestMismatch       = errors.New("artifact provenance content digest mismatch")
	ErrArtifactStagedAlreadyDecided = errors.New("artifact provenance staged write already decided")
	ErrArtifactInvalidInput         = errors.New("invalid artifact provenance input")
)

const artifactProvenanceVersionCols = `artifact_id, version, artifact_kind, scope, name, source, pinned_owner, author,
	machine_id, session_ref, lineage_id, prev_digest, content_digest, content_text, content_bytes,
	restored_from_version, note, created_at`

const artifactProvenanceVersionSummaryCols = `artifact_id, version, artifact_kind, scope, name, source, pinned_owner, author,
	machine_id, session_ref, lineage_id, prev_digest, content_digest, '' AS content_text, content_bytes,
	restored_from_version, note, created_at`

const artifactProvenanceStagedCols = `stage_id, artifact_id, artifact_kind, scope, name, source, base_version,
	base_digest, proposed_digest, proposed_content, author, machine_id, session_ref, lineage_id, reason,
	status, decided_by, created_at, decided_at`

const artifactProvenanceStagedSummaryCols = `stage_id, artifact_id, artifact_kind, scope, name, source, base_version,
	base_digest, proposed_digest, '' AS proposed_content, author, machine_id, session_ref, lineage_id, reason,
	status, decided_by, created_at, decided_at`

// ArtifactProvenanceAppend specifies one immutable snapshot to append to an artifact's version chain.
type ArtifactProvenanceAppend struct {
	ArtifactID          assistantwire.ProvenanceArtifactID
	ArtifactKind        assistantwire.ArtifactKind
	Scope               string
	Name                string
	Source              assistantwire.ProvenanceSource
	PinnedOwner         bool
	Author              string
	MachineID           wireids.MachineID
	SessionRef          string
	LineageID           assistantwire.ProvenanceLineageID
	ContentDigest       string
	ContentText         string
	RestoredFromVersion int64
	Note                string
	ExpectedVersion     int64
}

// ArtifactProvenanceFilter scopes listing tracked artifacts' latest versions.
type ArtifactProvenanceFilter struct {
	ArtifactKind assistantwire.ArtifactKind
	Scope        string
	Name         string
	Limit        int
}

// ArtifactProvenanceStageCreate specifies one guarded automated write to stage for owner approval.
type ArtifactProvenanceStageCreate struct {
	StageID         assistantwire.ProvenanceStageID
	ArtifactID      assistantwire.ProvenanceArtifactID
	ArtifactKind    assistantwire.ArtifactKind
	Scope           string
	Name            string
	Source          assistantwire.ProvenanceSource
	BaseVersion     int64
	BaseDigest      string
	ProposedDigest  string
	ProposedContent string
	Author          string
	MachineID       wireids.MachineID
	SessionRef      string
	LineageID       assistantwire.ProvenanceLineageID
	Reason          string
}

// ArtifactContentDigest computes the canonical SHA-256 digest string for snapshot content.
func ArtifactContentDigest(content string) string {
	sum := sha256.Sum256([]byte(content))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func validateArtifactContentSize(kind assistantwire.ArtifactKind, content string) error {
	if strings.ContainsRune(content, 0) {
		return fmt.Errorf("%w: content contains NUL byte", ErrArtifactInvalidInput)
	}
	limit := ArtifactTextSnapshotMaxBytes
	if kind == assistantwire.ArtifactKindSharedSkill {
		limit = ArtifactSkillSnapshotMaxBytes
	}
	if len(content) > limit {
		return fmt.Errorf("%w: %d bytes exceeds %d-byte limit for %s", ErrArtifactContentTooLarge, len(content), limit, kind)
	}
	return nil
}

func validateProvenanceText(field, val string, maxLen int, required bool) error {
	if strings.ContainsRune(val, 0) {
		return fmt.Errorf("%w: %s contains NUL byte", ErrArtifactInvalidInput, field)
	}
	if required && val == "" {
		return fmt.Errorf("%w: %s is required", ErrArtifactInvalidInput, field)
	}
	if len(val) > maxLen {
		return fmt.Errorf("%w: %s exceeds %d bytes", ErrArtifactInvalidInput, field, maxLen)
	}
	return nil
}

// VerifyWriterLease checks that this manager's writer lease (when configured) is still valid.
// Callers use it as a pre-write fence before mutating remote node files or triggering fleet resyncs.
func (d *DB) VerifyWriterLease(ctx context.Context) error {
	if d == nil || d.sets == HubSet || d.writerLease.Load() == nil {
		return nil
	}
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		return checkProjectionWriter(ctx, tx)
	})
}

func (d *DB) artifactProvenanceTx(ctx context.Context, lockTarget string, fn func(pgx.Tx) error) error {
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := checkProjectionWriter(ctx, tx); err != nil {
			return err
		}
		if lockTarget != "" {
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('artifact_provenance:' || $1, 0))`, lockTarget); err != nil {
				return err
			}
		}
		return fn(tx)
	})
}

func scanArtifactProvenanceVersion(row pgx.Row) (assistantwire.ArtifactProvenanceVersion, error) {
	var out assistantwire.ArtifactProvenanceVersion
	err := row.Scan(
		&out.ArtifactID,
		&out.Version,
		&out.ArtifactKind,
		&out.Scope,
		&out.Name,
		&out.Source,
		&out.PinnedOwner,
		&out.Author,
		&out.MachineID,
		&out.SessionRef,
		&out.LineageID,
		&out.PrevDigest,
		&out.ContentDigest,
		&out.ContentText,
		&out.ContentBytes,
		&out.RestoredFromVersion,
		&out.Note,
		&out.CreatedAt,
	)
	if err != nil {
		return assistantwire.ArtifactProvenanceVersion{}, err
	}
	out.CreatedAt = out.CreatedAt.UTC()
	return out, nil
}

func scanArtifactProvenanceStaged(row pgx.Row) (assistantwire.ArtifactProvenanceStaged, error) {
	var out assistantwire.ArtifactProvenanceStaged
	var decidedAt sql.NullTime
	err := row.Scan(
		&out.StageID,
		&out.ArtifactID,
		&out.ArtifactKind,
		&out.Scope,
		&out.Name,
		&out.Source,
		&out.BaseVersion,
		&out.BaseDigest,
		&out.ProposedDigest,
		&out.ProposedContent,
		&out.Author,
		&out.MachineID,
		&out.SessionRef,
		&out.LineageID,
		&out.Reason,
		&out.Status,
		&out.DecidedBy,
		&out.CreatedAt,
		&decidedAt,
	)
	if err != nil {
		return assistantwire.ArtifactProvenanceStaged{}, err
	}
	out.CreatedAt = out.CreatedAt.UTC()
	if decidedAt.Valid {
		out.DecidedAt = decidedAt.Time.UTC()
	}
	return out, nil
}

func validateArtifactProvenanceAppend(in ArtifactProvenanceAppend) (string, string, string, string, error) {
	artifactID := strings.TrimSpace(string(in.ArtifactID))
	name := strings.TrimSpace(in.Name)
	scope := strings.TrimSpace(in.Scope)
	for _, check := range []struct {
		field string
		val   string
		max   int
		req   bool
	}{
		{"artifact_id", artifactID, 256, true},
		{"name", name, 256, true},
		{"scope", scope, 256, false},
		{"author", strings.TrimSpace(in.Author), 256, false},
		{"machine_id", strings.TrimSpace(string(in.MachineID)), 128, false},
		{"session_ref", strings.TrimSpace(in.SessionRef), 256, false},
		{"lineage_id", strings.TrimSpace(string(in.LineageID)), 256, false},
		{"note", strings.TrimSpace(in.Note), 1024, false},
	} {
		if err := validateProvenanceText(check.field, check.val, check.max, check.req); err != nil {
			return "", "", "", "", err
		}
	}
	if !in.ArtifactKind.Valid() || !in.Source.Valid() {
		return "", "", "", "", fmt.Errorf("%w: invalid artifact_kind or provenance source", ErrArtifactInvalidInput)
	}
	if in.ExpectedVersion < 0 || in.RestoredFromVersion < 0 {
		return "", "", "", "", fmt.Errorf("%w: expected_version and restored_from_version must be non-negative", ErrArtifactInvalidInput)
	}
	if err := validateArtifactContentSize(in.ArtifactKind, in.ContentText); err != nil {
		return "", "", "", "", err
	}
	digest := ArtifactContentDigest(in.ContentText)
	if want := strings.TrimSpace(in.ContentDigest); want != "" && want != digest {
		return "", "", "", "", ErrArtifactDigestMismatch
	}
	return artifactID, scope, name, digest, nil
}

// AppendArtifactProvenanceVersion atomically appends the next monotonic version for an artifact,
// enforcing writer-lease fencing, per-artifact advisory lock serialization, content size limits,
// digest verification, and optional optimistic CAS on ExpectedVersion.
func (d *DB) AppendArtifactProvenanceVersion(ctx context.Context, in ArtifactProvenanceAppend) (assistantwire.ArtifactProvenanceVersion, error) {
	artifactID, scope, name, digest, err := validateArtifactProvenanceAppend(in)
	if err != nil {
		return assistantwire.ArtifactProvenanceVersion{}, err
	}
	pinned := in.PinnedOwner || in.Source.IsOwner()
	contentBytes := int64(len(in.ContentText))

	var out assistantwire.ArtifactProvenanceVersion
	err = d.artifactProvenanceTx(ctx, artifactID, func(tx pgx.Tx) error {
		var latestVersion int64
		var prevDigest string
		err := tx.QueryRow(ctx, `
SELECT version, content_digest
FROM artifact_provenance_versions
WHERE artifact_id = $1
ORDER BY version DESC
LIMIT 1`, artifactID).Scan(&latestVersion, &prevDigest)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if in.ExpectedVersion > 0 && latestVersion != in.ExpectedVersion {
			return ErrArtifactVersionConflict
		}
		nextVersion := latestVersion + 1
		out, err = scanArtifactProvenanceVersion(tx.QueryRow(ctx, `
INSERT INTO artifact_provenance_versions (
	artifact_id, version, artifact_kind, scope, name, source, pinned_owner, author,
	machine_id, session_ref, lineage_id, prev_digest, content_digest, content_text,
	content_bytes, restored_from_version, note, created_at
) VALUES (
	$1, $2, $3, $4, $5, $6, $7, $8,
	$9, $10, $11, $12, $13, $14,
	$15, $16, $17, clock_timestamp()
)
RETURNING `+artifactProvenanceVersionCols,
			artifactID,
			nextVersion,
			string(in.ArtifactKind),
			scope,
			name,
			string(in.Source),
			pinned,
			strings.TrimSpace(in.Author),
			strings.TrimSpace(string(in.MachineID)),
			strings.TrimSpace(in.SessionRef),
			strings.TrimSpace(string(in.LineageID)),
			prevDigest,
			digest,
			in.ContentText,
			contentBytes,
			in.RestoredFromVersion,
			strings.TrimSpace(in.Note),
		))
		return err
	})
	return out, err
}

// LatestArtifactProvenanceVersion returns the latest immutable version snapshot for artifactID.
func (d *DB) LatestArtifactProvenanceVersion(ctx context.Context, artifactID assistantwire.ProvenanceArtifactID) (assistantwire.ArtifactProvenanceVersion, error) {
	id := strings.TrimSpace(string(artifactID))
	if id == "" {
		return assistantwire.ArtifactProvenanceVersion{}, ErrArtifactProvenanceNotFound
	}
	out, err := scanArtifactProvenanceVersion(d.pool.QueryRow(ctx, `
SELECT `+artifactProvenanceVersionCols+`
FROM artifact_provenance_versions
WHERE artifact_id = $1
ORDER BY version DESC
LIMIT 1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return assistantwire.ArtifactProvenanceVersion{}, ErrArtifactProvenanceNotFound
	}
	return out, err
}

// GetArtifactProvenanceVersion returns a specific version snapshot for artifactID.
func (d *DB) GetArtifactProvenanceVersion(ctx context.Context, artifactID assistantwire.ProvenanceArtifactID, version int64) (assistantwire.ArtifactProvenanceVersion, error) {
	id := strings.TrimSpace(string(artifactID))
	if id == "" || version <= 0 {
		return assistantwire.ArtifactProvenanceVersion{}, ErrArtifactProvenanceNotFound
	}
	out, err := scanArtifactProvenanceVersion(d.pool.QueryRow(ctx, `
SELECT `+artifactProvenanceVersionCols+`
FROM artifact_provenance_versions
WHERE artifact_id = $1 AND version = $2`, id, version))
	if errors.Is(err, pgx.ErrNoRows) {
		return assistantwire.ArtifactProvenanceVersion{}, ErrArtifactProvenanceNotFound
	}
	return out, err
}

// ListArtifactProvenanceArtifacts returns the latest version summary for each tracked artifact.
func (d *DB) ListArtifactProvenanceArtifacts(ctx context.Context, filter ArtifactProvenanceFilter) ([]assistantwire.ArtifactProvenanceVersion, error) {
	kind := strings.TrimSpace(string(filter.ArtifactKind))
	scope := strings.TrimSpace(filter.Scope)
	name := strings.TrimSpace(filter.Name)
	for _, check := range []struct {
		field string
		val   string
		max   int
	}{
		{"kind", kind, 64},
		{"scope", scope, 256},
		{"name", name, 256},
	} {
		if err := validateProvenanceText(check.field, check.val, check.max, false); err != nil {
			return nil, err
		}
	}
	lim := min(cmp.Or(max(filter.Limit, 0), 100), 500)
	rows, err := d.pool.Query(ctx, `
SELECT `+artifactProvenanceVersionSummaryCols+`
FROM (
	SELECT DISTINCT ON (artifact_id) `+artifactProvenanceVersionCols+`
	FROM artifact_provenance_versions
	ORDER BY artifact_id, version DESC
) latest
WHERE ($1 = '' OR artifact_kind = $1)
  AND ($2 = '' OR scope = $2)
  AND ($3 = '' OR name = $3)
ORDER BY created_at DESC, artifact_id ASC
LIMIT $4`,
		kind,
		scope,
		name,
		lim,
	)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (assistantwire.ArtifactProvenanceVersion, error) {
		return scanArtifactProvenanceVersion(row)
	})
}

// ListArtifactProvenanceHistory returns version summaries for one artifact, newest first.
func (d *DB) ListArtifactProvenanceHistory(ctx context.Context, artifactID assistantwire.ProvenanceArtifactID, limit int) ([]assistantwire.ArtifactProvenanceVersion, error) {
	id := strings.TrimSpace(string(artifactID))
	if id == "" {
		return nil, nil
	}
	if err := validateProvenanceText("artifact_id", id, 256, true); err != nil {
		return nil, err
	}
	lim := min(cmp.Or(max(limit, 0), 50), 500)
	rows, err := d.pool.Query(ctx, `
SELECT `+artifactProvenanceVersionSummaryCols+`
FROM artifact_provenance_versions
WHERE artifact_id = $1
ORDER BY version DESC
LIMIT $2`, id, lim)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (assistantwire.ArtifactProvenanceVersion, error) {
		return scanArtifactProvenanceVersion(row)
	})
}

// CreateArtifactProvenanceStaged records a guarded automated write as pending owner approval.
func (d *DB) CreateArtifactProvenanceStaged(ctx context.Context, in ArtifactProvenanceStageCreate) (assistantwire.ArtifactProvenanceStaged, error) {
	artifactID := strings.TrimSpace(string(in.ArtifactID))
	name := strings.TrimSpace(in.Name)
	scope := strings.TrimSpace(in.Scope)
	for _, check := range []struct {
		field string
		val   string
		max   int
		req   bool
	}{
		{"artifact_id", artifactID, 256, true},
		{"name", name, 256, true},
		{"scope", scope, 256, false},
		{"base_digest", strings.TrimSpace(in.BaseDigest), 128, false},
		{"author", strings.TrimSpace(in.Author), 256, false},
		{"machine_id", strings.TrimSpace(string(in.MachineID)), 128, false},
		{"session_ref", strings.TrimSpace(in.SessionRef), 256, false},
		{"lineage_id", strings.TrimSpace(string(in.LineageID)), 256, false},
		{"reason", strings.TrimSpace(in.Reason), 1024, false},
	} {
		if err := validateProvenanceText(check.field, check.val, check.max, check.req); err != nil {
			return assistantwire.ArtifactProvenanceStaged{}, err
		}
	}
	if !in.ArtifactKind.Valid() || !in.Source.IsStagedSource() {
		return assistantwire.ArtifactProvenanceStaged{}, fmt.Errorf("%w: invalid artifact_kind or staged source", ErrArtifactInvalidInput)
	}
	if in.BaseVersion < 0 {
		return assistantwire.ArtifactProvenanceStaged{}, fmt.Errorf("%w: base_version must be non-negative", ErrArtifactInvalidInput)
	}
	if err := validateArtifactContentSize(in.ArtifactKind, in.ProposedContent); err != nil {
		return assistantwire.ArtifactProvenanceStaged{}, err
	}
	digest := ArtifactContentDigest(in.ProposedContent)
	if want := strings.TrimSpace(in.ProposedDigest); want != "" && want != digest {
		return assistantwire.ArtifactProvenanceStaged{}, ErrArtifactDigestMismatch
	}
	stageID := strings.TrimSpace(string(in.StageID))
	if stageID == "" {
		var b [12]byte
		_, _ = rand.Read(b[:])
		stageID = "stg_" + hex.EncodeToString(b[:])
	}
	if err := validateProvenanceText("stage_id", stageID, 128, true); err != nil {
		return assistantwire.ArtifactProvenanceStaged{}, err
	}

	lineageID := strings.TrimSpace(string(in.LineageID))

	var out assistantwire.ArtifactProvenanceStaged
	err := d.artifactProvenanceTx(ctx, artifactID, func(tx pgx.Tx) error {
		if lineageID != "" {
			existing, qerr := scanArtifactProvenanceStaged(tx.QueryRow(ctx, `
SELECT `+artifactProvenanceStagedCols+`
FROM artifact_provenance_staged
WHERE artifact_id = $1
  AND status = 'pending'
  AND lineage_id = $2
  AND base_version = $3
ORDER BY created_at DESC, stage_id ASC
LIMIT 1`, artifactID, lineageID, in.BaseVersion))
			if qerr == nil {
				out = existing
				return nil
			}
			if !errors.Is(qerr, pgx.ErrNoRows) {
				return qerr
			}
		}
		var err error
		out, err = scanArtifactProvenanceStaged(tx.QueryRow(ctx, `
INSERT INTO artifact_provenance_staged (
	stage_id, artifact_id, artifact_kind, scope, name, source,
	base_version, base_digest, proposed_digest, proposed_content,
	author, machine_id, session_ref, lineage_id, reason,
	status, decided_by, created_at, decided_at
) VALUES (
	$1, $2, $3, $4, $5, $6,
	$7, $8, $9, $10,
	$11, $12, $13, $14, $15,
	'pending', '', clock_timestamp(), NULL
)
RETURNING `+artifactProvenanceStagedCols,
			stageID,
			artifactID,
			string(in.ArtifactKind),
			scope,
			name,
			string(in.Source),
			in.BaseVersion,
			strings.TrimSpace(in.BaseDigest),
			digest,
			in.ProposedContent,
			strings.TrimSpace(in.Author),
			strings.TrimSpace(string(in.MachineID)),
			strings.TrimSpace(in.SessionRef),
			lineageID,
			strings.TrimSpace(in.Reason),
		))
		return err
	})
	return out, err
}

// GetArtifactProvenanceStaged fetches one staged write proposal by stageID.
func (d *DB) GetArtifactProvenanceStaged(ctx context.Context, stageID assistantwire.ProvenanceStageID) (assistantwire.ArtifactProvenanceStaged, error) {
	id := strings.TrimSpace(string(stageID))
	if id == "" {
		return assistantwire.ArtifactProvenanceStaged{}, ErrArtifactProvenanceNotFound
	}
	out, err := scanArtifactProvenanceStaged(d.pool.QueryRow(ctx, `
SELECT `+artifactProvenanceStagedCols+`
FROM artifact_provenance_staged
WHERE stage_id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return assistantwire.ArtifactProvenanceStaged{}, ErrArtifactProvenanceNotFound
	}
	return out, err
}

// ListArtifactProvenanceStaged lists staged automated write summaries (omitting proposed_content),
// optionally filtered by status.
func (d *DB) ListArtifactProvenanceStaged(ctx context.Context, status assistantwire.ProvenanceStageStatus, limit int) ([]assistantwire.ArtifactProvenanceStaged, error) {
	statusStr := strings.TrimSpace(string(status))
	if err := validateProvenanceText("status", statusStr, 32, false); err != nil {
		return nil, err
	}
	lim := min(cmp.Or(max(limit, 0), 100), 500)
	rows, err := d.pool.Query(ctx, `
SELECT `+artifactProvenanceStagedSummaryCols+`
FROM artifact_provenance_staged
WHERE ($1 = '' OR status = $1)
ORDER BY created_at DESC, stage_id ASC
LIMIT $2`, statusStr, lim)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (assistantwire.ArtifactProvenanceStaged, error) {
		return scanArtifactProvenanceStaged(row)
	})
}

// DecideArtifactProvenanceStaged atomically transitions a staged write from expectedStatus to newStatus.
// Concurrent approve/reject calls race cleanly: only the first transitions the row, others receive
// ErrArtifactStagedAlreadyDecided.
func (d *DB) DecideArtifactProvenanceStaged(
	ctx context.Context,
	stageID assistantwire.ProvenanceStageID,
	expectedStatus, newStatus assistantwire.ProvenanceStageStatus,
	decidedBy string,
) (assistantwire.ArtifactProvenanceStaged, error) {
	id := strings.TrimSpace(string(stageID))
	if err := validateProvenanceText("stage_id", id, 128, true); err != nil {
		return assistantwire.ArtifactProvenanceStaged{}, err
	}
	if err := validateProvenanceText("decided_by", strings.TrimSpace(decidedBy), 256, false); err != nil {
		return assistantwire.ArtifactProvenanceStaged{}, err
	}
	if !expectedStatus.Valid() || !newStatus.Valid() || newStatus == assistantwire.ProvenanceStagePending {
		return assistantwire.ArtifactProvenanceStaged{}, fmt.Errorf("%w: invalid staged status transition", ErrArtifactInvalidInput)
	}

	var out assistantwire.ArtifactProvenanceStaged
	err := d.artifactProvenanceTx(ctx, "stage:"+id, func(tx pgx.Tx) error {
		row, err := scanArtifactProvenanceStaged(tx.QueryRow(ctx, `
UPDATE artifact_provenance_staged
SET status     = $3,
    decided_by = $4,
    decided_at = clock_timestamp()
WHERE stage_id = $1 AND status = $2
RETURNING `+artifactProvenanceStagedCols,
			id,
			string(expectedStatus),
			string(newStatus),
			strings.TrimSpace(decidedBy),
		))
		if err == nil {
			out = row
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		var exists int
		if qerr := tx.QueryRow(ctx, `SELECT 1 FROM artifact_provenance_staged WHERE stage_id = $1`, id).Scan(&exists); errors.Is(qerr, pgx.ErrNoRows) {
			return ErrArtifactProvenanceNotFound
		} else if qerr != nil {
			return qerr
		}
		return ErrArtifactStagedAlreadyDecided
	})
	return out, err
}

// ApproveAndAppendArtifactProvenanceStaged atomically transitions a pending staged write to approved
// AND appends the resulting version snapshot in one writer-lease-fenced transaction serialized by
// the artifact's advisory lock and row-level FOR UPDATE lock.
func (d *DB) ApproveAndAppendArtifactProvenanceStaged(
	ctx context.Context,
	stageID assistantwire.ProvenanceStageID,
	decidedBy string,
	in ArtifactProvenanceAppend,
) (assistantwire.ArtifactProvenanceStaged, assistantwire.ArtifactProvenanceVersion, error) {
	id := strings.TrimSpace(string(stageID))
	if err := validateProvenanceText("stage_id", id, 128, true); err != nil {
		return assistantwire.ArtifactProvenanceStaged{}, assistantwire.ArtifactProvenanceVersion{}, err
	}
	by := strings.TrimSpace(decidedBy)
	if err := validateProvenanceText("decided_by", by, 256, false); err != nil {
		return assistantwire.ArtifactProvenanceStaged{}, assistantwire.ArtifactProvenanceVersion{}, err
	}
	artifactID, scope, name, digest, err := validateArtifactProvenanceAppend(in)
	if err != nil {
		return assistantwire.ArtifactProvenanceStaged{}, assistantwire.ArtifactProvenanceVersion{}, err
	}
	pinned := in.PinnedOwner || in.Source.IsOwner()
	contentBytes := int64(len(in.ContentText))

	var decided assistantwire.ArtifactProvenanceStaged
	var appended assistantwire.ArtifactProvenanceVersion
	err = d.artifactProvenanceTx(ctx, artifactID, func(tx pgx.Tx) error {
		current, err := scanArtifactProvenanceStaged(tx.QueryRow(ctx, `
SELECT `+artifactProvenanceStagedCols+`
FROM artifact_provenance_staged
WHERE stage_id = $1
FOR UPDATE`, id))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrArtifactProvenanceNotFound
		}
		if err != nil {
			return err
		}
		if string(current.ArtifactID) != artifactID {
			return fmt.Errorf("%w: staged artifact_id mismatch", ErrArtifactInvalidInput)
		}
		if current.Status != assistantwire.ProvenanceStagePending {
			return ErrArtifactStagedAlreadyDecided
		}

		var latestVersion int64
		var prevDigest string
		err = tx.QueryRow(ctx, `
SELECT version, content_digest
FROM artifact_provenance_versions
WHERE artifact_id = $1
ORDER BY version DESC
LIMIT 1`, artifactID).Scan(&latestVersion, &prevDigest)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if current.BaseVersion > 0 {
			if latestVersion != current.BaseVersion || (current.BaseDigest != "" && prevDigest != current.BaseDigest) {
				return ErrArtifactVersionConflict
			}
		}
		if in.ExpectedVersion > 0 && latestVersion != in.ExpectedVersion {
			return ErrArtifactVersionConflict
		}

		decided, err = scanArtifactProvenanceStaged(tx.QueryRow(ctx, `
UPDATE artifact_provenance_staged
SET status     = 'approved',
    decided_by = $2,
    decided_at = clock_timestamp()
WHERE stage_id = $1 AND status = 'pending'
RETURNING `+artifactProvenanceStagedCols, id, by))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrArtifactStagedAlreadyDecided
		}
		if err != nil {
			return err
		}

		nextVersion := latestVersion + 1
		appended, err = scanArtifactProvenanceVersion(tx.QueryRow(ctx, `
INSERT INTO artifact_provenance_versions (
	artifact_id, version, artifact_kind, scope, name, source, pinned_owner, author,
	machine_id, session_ref, lineage_id, prev_digest, content_digest, content_text,
	content_bytes, restored_from_version, note, created_at
) VALUES (
	$1, $2, $3, $4, $5, $6, $7, $8,
	$9, $10, $11, $12, $13, $14,
	$15, $16, $17, clock_timestamp()
)
RETURNING `+artifactProvenanceVersionCols,
			artifactID,
			nextVersion,
			string(in.ArtifactKind),
			scope,
			name,
			string(in.Source),
			pinned,
			strings.TrimSpace(in.Author),
			strings.TrimSpace(string(in.MachineID)),
			strings.TrimSpace(in.SessionRef),
			strings.TrimSpace(string(in.LineageID)),
			prevDigest,
			digest,
			in.ContentText,
			contentBytes,
			in.RestoredFromVersion,
			strings.TrimSpace(in.Note),
		))
		return err
	})
	return decided, appended, err
}
