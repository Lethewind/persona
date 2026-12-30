package db

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/textfmt"
)

var (
	ErrArtifactNotFound          = errors.New("published artifact not found")
	ErrArtifactRevisionConflict  = errors.New("published artifact revision conflict")
	ErrArtifactDraftChanged      = errors.New("published artifact draft changed")
	ErrArtifactQuotaExceeded     = errors.New("published artifact quota exceeded")
	ErrArtifactAutoUpdateBlocked = errors.New("published artifact auto-update blocked")
	ErrArtifactInvalidState      = errors.New("published artifact invalid state")
	ErrArtifactOriginMismatch    = errors.New("published artifact did not originate from this conversation")
	ErrArtifactNotRevoked        = errors.New("published artifact is not revoked")
	ErrArtifactNotActive         = errors.New("published artifact is not active")

	// ErrArtifactOwnerEnrollmentRequired: a live interactive owner device that is not enrolled under any owner of
	// this registered hub. It wraps ErrOwnerAdmission, so a caller that only checks that keeps refusing it.
	ErrArtifactOwnerEnrollmentRequired = fmt.Errorf("%w: device not enrolled", ErrOwnerAdmission)
)

const artifactSingleUserPrefix = "hub:"

// ArtifactHumanCaller represents a verified live interactive human owner device.
type ArtifactHumanCaller struct {
	Issuer          string
	OwnerSubject    string
	CredentialID    string
	BindingRevision int64
	Registered      bool
}

// ArtifactHumanOwnerCredential reports whether a live device credential row belongs
// to an interactive human user device (and NOT a machine/node link, manager,
// assistant, extension, peer, pairing code, master, watch, scoped, or read-only token).
// The kind is compared trimmed and in lower case, so a differently written kind is not a way past the list.
func ArtifactHumanOwnerCredential(role, kind, machineID string) bool {
	kind = strings.ToLower(strings.TrimSpace(kind))
	if role != "full" || strings.TrimSpace(machineID) != "" {
		return false
	}
	if !OrdinaryOwnerCredential(role, kind) {
		return false
	}
	switch kind {
	case "node", "assistant", "readonly", "view", "view_link", "watch", "bus", "service", "connector", "bot":
		return false
	}
	return true
}

// AdmitArtifactHumanOwner verifies against live Postgres state (bypassing caches)
// that (credentialID, tokenHash) is an active, unexpired interactive human device
// credential, and resolves its owner_subject.
//
// On a registered hub (at least one owner_subjects row for issuer), the device must
// have a non-retired owner_bindings row; an interactive device with none gets
// ErrArtifactOwnerEnrollmentRequired (AutoEnrollArtifactOwnerDevice may bind it on
// a single-owner hub). On a single-user hub (no owner_subjects), only a live
// interactive human device (never master token, node/link, manager, or assistant
// credential) is admitted under "hub:<issuer>".
func (d *DB) AdmitArtifactHumanOwner(ctx context.Context, issuer, credentialID, tokenHash string) (ArtifactHumanCaller, error) {
	if issuer == "" || credentialID == "" || tokenHash == "" {
		return ArtifactHumanCaller{}, ErrOwnerAdmission
	}
	var role, kind, machineID string
	var subject *string
	var rev int64
	var retired bool
	err := d.pool.QueryRow(ctx, `SELECT t.role, t.kind, COALESCE(t.machine_id, ''), b.subject::text, COALESCE(b.revision, 0), b.retired_at IS NOT NULL
		FROM device_tokens t
		LEFT JOIN owner_bindings b ON b.credential_id = t.id AND b.issuer = $1
		WHERE t.id = $2 AND t.token_hash = $3
		  AND t.revoked_at IS NULL
		  AND (t.expires_at IS NULL OR t.expires_at > clock_timestamp())`,
		issuer, credentialID, tokenHash).Scan(&role, &kind, &machineID, &subject, &rev, &retired)
	if err != nil || retired || !ArtifactHumanOwnerCredential(role, kind, machineID) {
		return ArtifactHumanCaller{}, ErrOwnerAdmission
	}
	if subject != nil && *subject != "" {
		return ArtifactHumanCaller{
			Issuer:          issuer,
			OwnerSubject:    *subject,
			CredentialID:    credentialID,
			BindingRevision: rev,
			Registered:      true,
		}, nil
	}
	var single bool
	if err := d.pool.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM owner_subjects WHERE issuer = $1)`, issuer).Scan(&single); err != nil {
		return ArtifactHumanCaller{}, err
	}
	if !single {
		return ArtifactHumanCaller{}, ErrArtifactOwnerEnrollmentRequired
	}
	return ArtifactHumanCaller{
		Issuer:       issuer,
		OwnerSubject: artifactSingleUserPrefix + issuer,
		CredentialID: credentialID,
		Registered:   false,
	}, nil
}

// ResolveArtifactManagerOwner resolves the owner_subject for an assistant/manager
// bus call. On a registered hub, the manager must be bound in manager_owner_bindings;
// when issuer has exactly one owner subject and only the built-in assistant manager
// is registered (and was never explicitly unbound), it is bound automatically.
// On a single-user hub (no owner_subjects), returns "hub:<issuer>".
func (d *DB) ResolveArtifactManagerOwner(ctx context.Context, issuer, managerID string) (string, error) {
	if issuer == "" || managerID == "" {
		return "", ErrOwnerAdmission
	}
	b, err := d.EnsureSingleOwnerBuiltinManagerBinding(ctx, issuer, managerID)
	if err != nil {
		return "", err
	}
	if b != nil && b.Subject != "" {
		return b.Subject, nil
	}
	var single bool
	if err := d.pool.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM owner_subjects WHERE issuer = $1)`, issuer).Scan(&single); err != nil {
		return "", err
	}
	if !single {
		return "", ErrOwnerAdmission
	}
	return artifactSingleUserPrefix + issuer, nil
}

// lockArtifactSingleUser locks owner_subjects in SHARE mode when operating under a
// single-user "hub:<issuer>" subject so concurrent owner enrollment cannot race.
func lockArtifactSingleUser(ctx context.Context, tx pgx.Tx, issuer, ownerSubject string) error {
	if ownerSubject != artifactSingleUserPrefix+issuer {
		return nil
	}
	if _, err := tx.Exec(ctx, `LOCK TABLE owner_subjects IN SHARE MODE`); err != nil {
		return err
	}
	var single bool
	if err := tx.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM owner_subjects WHERE issuer = $1)`, issuer).Scan(&single); err != nil {
		return err
	}
	if !single {
		return ErrOwnerAdmission
	}
	return nil
}

// lockArtifactHumanCredential re-verifies a human owner credential inside a write transaction.
func lockArtifactHumanCredential(ctx context.Context, tx pgx.Tx, issuer, ownerSubject, credentialID string) error {
	if credentialID == "" {
		return nil
	}
	var role, kind, machineID string
	err := tx.QueryRow(ctx, `SELECT role, kind, COALESCE(machine_id, '') FROM (
		SELECT role, kind, machine_id, revoked_at, expires_at FROM device_tokens WHERE id = $1 FOR SHARE
	) AS locked WHERE revoked_at IS NULL AND (expires_at IS NULL OR expires_at > clock_timestamp())`, credentialID).
		Scan(&role, &kind, &machineID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !ArtifactHumanOwnerCredential(role, kind, machineID)) {
		return ErrOwnerAdmission
	}
	if err != nil {
		return err
	}
	if ownerSubject == artifactSingleUserPrefix+issuer {
		return nil
	}
	b, err := bindingIn(ctx, tx, issuer, credentialID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && (b.Subject == nil || *b.Subject != ownerSubject || b.Revoked)) {
		return ErrOwnerAdmission
	}
	return err
}

func artifactNetworkRank(level string) int {
	switch level {
	case "offline":
		return 0
	case "standard":
		return 1
	case "open":
		return 2
	default:
		return 99
	}
}

type PublishedArtifact struct {
	ArtifactID             string
	Issuer                 string
	OwnerSubject           string
	TokenHash              string
	TokenSealed            string
	Title                  string
	Summary                string
	Status                 string
	CurrentVersion         int
	Revision               int64
	NetworkLevel           string
	AllowDownloads         bool
	EntryPath              string
	ManifestJSON           json.RawMessage
	ContentSHA256          string
	TotalBytes             int64
	FileCount              int
	SourceKind             string
	SourceManager          string
	SourceMachine          string
	SourceMachineName      string
	SourceSession          string
	SourceSessionTitle     string
	SourceTodoID           string
	SourceTodoTitle        string
	AutoUpdateEnabled      bool
	AutoUpdateSourceKind   string
	AutoUpdateManager      string
	AutoUpdateMachine      string
	AutoUpdateConversation string
	ExpiresAt              *time.Time
	ExpiryReminderMuted    bool
	ViewCount              int64
	LastViewedAt           *time.Time
	RevokedAt              *time.Time
	RevokedByKind          string
	RevokedReason          string
	CreatedAt              time.Time
	UpdatedAt              time.Time
	// OwnerStateLocked makes the page's stored data read-only for the page and the assistant (#26565).
	OwnerStateLocked bool
	// GuestAppendEnabled lets anyone with the page's link add entries to its guest-append scope (#27556); off by default.
	GuestAppendEnabled bool
}

type PublishedArtifactVersion struct {
	ArtifactID     string
	Version        int
	Title          string
	NetworkLevel   string
	AllowDownloads bool
	EntryPath      string
	ManifestJSON   json.RawMessage
	ContentSHA256  string
	TotalBytes     int64
	FileCount      int
	ByKind         string
	ByActor        string
	Note           string
	CreatedAt      time.Time
}

type ArtifactInteractionBinding struct {
	Revision         int64  `json:"revision"`
	ContentSHA256    string `json:"content_sha256"`
	QuestionText     string `json:"question_text"`
	PublishLabel     string `json:"publish_label"`
	PublishAutoLabel string `json:"publish_auto_label,omitempty"`
	DeclineLabel     string `json:"decline_label"`
}

type PublishedArtifactDraft struct {
	DraftID                string
	Issuer                 string
	OwnerSubject           string
	SourceKind             string
	SourceManager          string
	SourceMachine          string
	SourceMachineName      string
	SourceConversation     string
	SourceSessionTitle     string
	SourceTodoID           string
	SourceTodoTitle        string
	AllowAutoUpdateOptIn   bool
	TargetArtifactID       string
	Status                 string
	Title                  string
	Summary                string
	NetworkLevel           string
	AllowDownloads         bool
	EntryPath              string
	ManifestJSON           json.RawMessage
	ContentSHA256          string
	TotalBytes             int64
	FileCount              int
	WarningsJSON           json.RawMessage
	SuggestedExpiryDays    int
	FallbackReason         string
	Revision               int64
	PublishedArtifactID    string
	PublishedVersion       int
	InteractionID          string
	InteractionBindingJSON json.RawMessage
	ExpiresAt              time.Time
	CreatedAt              time.Time
	UpdatedAt              time.Time
}

type PublishedArtifactPreview struct {
	TokenHash      string
	Issuer         string
	OwnerSubject   string
	TargetKind     string
	TargetID       string
	TargetRevision int64
	ExpiresAt      time.Time
	CreatedAt      time.Time
}

// AdminArtifactRow intentionally omits TokenHash and TokenSealed so administrators
// can never view or reconstruct capability URLs.
type AdminArtifactRow struct {
	ArtifactID        string
	OwnerSubject      string
	Title             string
	Status            string
	CurrentVersion    int
	Revision          int64
	NetworkLevel      string
	AllowDownloads    bool
	TotalBytes        int64
	FileCount         int
	AutoUpdateEnabled bool
	ViewCount         int64
	LastViewedAt      *time.Time
	ExpiresAt         *time.Time
	RevokedAt         *time.Time
	RevokedByKind     string
	RevokedReason     string
	CreatedAt         time.Time
	UpdatedAt         time.Time
	// StateBytes and StateKeys total the page's stored data in every scope (#26565); administrators never see keys or values.
	StateBytes int64
	StateKeys  int
}

type ArtifactDraftInput struct {
	DraftID             string
	Issuer              string
	OwnerSubject        string
	SourceKind          string
	SourceManager       string
	SourceMachine       string
	SourceMachineName   string
	SourceConversation  string
	SourceSessionTitle  string
	SourceTodoID        string
	SourceTodoTitle     string
	AllowAutoUpdateOpt  bool
	TargetArtifactID    string
	Title               string
	Summary             string
	NetworkLevel        string
	AllowDownloads      bool
	EntryPath           string
	ManifestJSON        json.RawMessage
	ContentSHA256       string
	TotalBytes          int64
	FileCount           int
	WarningsJSON        json.RawMessage
	SuggestedExpiryDays int
	FallbackReason      string
	ExpiresAt           time.Time
	Now                 time.Time
}

type ArtifactPublishInput struct {
	DraftID          string
	Issuer           string
	OwnerSubject     string
	ExpectedRevision int64
	ContentSHA256    string
	TokenHash        string
	TokenSealed      string
	ExpiresAt        *time.Time
	ExpiresAtSet     bool
	AutoUpdate       bool
	ByActor          string
	ByCredentialID   string
	MaxActivePerUser int
	MaxVersions      int
	Now              time.Time
}

type ArtifactAutoUpdateInput struct {
	ArtifactID     string
	Issuer         string
	OwnerSubject   string
	SourceKind     string
	Manager        string
	Machine        string
	MachineName    string
	Conversation   string
	SessionTitle   string
	TodoID         string
	TodoTitle      string
	Title          string
	Summary        string
	NetworkLevel   string
	AllowDownloads bool
	EntryPath      string
	ManifestJSON   json.RawMessage
	ContentSHA256  string
	TotalBytes     int64
	FileCount      int
	Note           string
	MaxVersions    int
	Now            time.Time
}

type ArtifactUpdatePatch struct {
	ExpectedRevision    int64
	Title               *string
	ExpiresAtSet        bool
	ExpiresAt           *time.Time
	AutoUpdateEnabled   *bool
	NetworkLevel        *string
	AllowDownloads      *bool
	ExpiryReminderMuted *bool
	OwnerStateLocked    *bool
	GuestAppendEnabled  *bool
	ByCredentialID      string
	Now                 time.Time
}

type ArtifactViewDelta struct {
	ArtifactID string
	Count      int64
	LastAt     time.Time
}

type ArtifactAuditEntry struct {
	ID            int64
	Issuer        string
	ArtifactID    string
	Action        string
	Administrator string
	Reason        string
	CreatedAt     time.Time
}

type ArtifactPermanentDeleteResult struct {
	ArtifactID    string
	OwnerSubject  string
	Title         string
	AuditID       int64
	RevokedDrafts []PublishedArtifactDraft
}

func newArtifactID(prefix string) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return prefix + hex.EncodeToString(b[:])
}

func scanPublishedArtifact(row pgx.Row) (PublishedArtifact, error) {
	var a PublishedArtifact
	err := row.Scan(
		&a.ArtifactID, &a.Issuer, &a.OwnerSubject, &a.TokenHash, &a.TokenSealed,
		&a.Title, &a.Summary, &a.Status, &a.CurrentVersion, &a.Revision,
		&a.NetworkLevel, &a.AllowDownloads, &a.EntryPath, &a.ManifestJSON, &a.ContentSHA256,
		&a.TotalBytes, &a.FileCount,
		&a.SourceKind, &a.SourceManager, &a.SourceMachine, &a.SourceMachineName,
		&a.SourceSession, &a.SourceSessionTitle, &a.SourceTodoID, &a.SourceTodoTitle,
		&a.AutoUpdateEnabled, &a.AutoUpdateSourceKind, &a.AutoUpdateManager, &a.AutoUpdateMachine, &a.AutoUpdateConversation,
		&a.ExpiresAt, &a.ExpiryReminderMuted, &a.ViewCount, &a.LastViewedAt,
		&a.RevokedAt, &a.RevokedByKind, &a.RevokedReason, &a.CreatedAt, &a.UpdatedAt,
		&a.OwnerStateLocked, &a.GuestAppendEnabled,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return PublishedArtifact{}, ErrArtifactNotFound
	}
	return a, err
}

const selectArtifactCols = `artifact_id, issuer, owner_subject, token_hash, token_sealed,
	title, summary, status, current_version, revision,
	network_level, allow_downloads, entry_path, manifest_json, content_sha256,
	total_bytes, file_count,
	source_kind, source_manager, source_machine, source_machine_name,
	source_session, source_session_title, source_todo_id, source_todo_title,
	auto_update_enabled, auto_update_source_kind, auto_update_manager, auto_update_machine, auto_update_conversation,
	expires_at, expiry_reminder_muted, view_count, last_viewed_at,
	revoked_at, revoked_by_kind, revoked_reason, created_at, updated_at,
	owner_state_locked, guest_append_enabled`

func scanPublishedDraft(row pgx.Row) (PublishedArtifactDraft, error) {
	var d PublishedArtifactDraft
	err := row.Scan(
		&d.DraftID, &d.Issuer, &d.OwnerSubject,
		&d.SourceKind, &d.SourceManager, &d.SourceMachine, &d.SourceMachineName,
		&d.SourceConversation, &d.SourceSessionTitle, &d.SourceTodoID, &d.SourceTodoTitle,
		&d.AllowAutoUpdateOptIn, &d.TargetArtifactID, &d.Status,
		&d.Title, &d.Summary, &d.NetworkLevel, &d.AllowDownloads,
		&d.EntryPath, &d.ManifestJSON, &d.ContentSHA256, &d.TotalBytes, &d.FileCount,
		&d.WarningsJSON, &d.SuggestedExpiryDays, &d.FallbackReason,
		&d.Revision, &d.PublishedArtifactID, &d.PublishedVersion,
		&d.InteractionID, &d.InteractionBindingJSON,
		&d.ExpiresAt, &d.CreatedAt, &d.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return PublishedArtifactDraft{}, ErrArtifactNotFound
	}
	return d, err
}

const selectDraftCols = `draft_id, issuer, owner_subject,
	source_kind, source_manager, source_machine, source_machine_name,
	source_conversation, source_session_title, source_todo_id, source_todo_title,
	allow_auto_update_opt_in, target_artifact_id, status,
	title, summary, network_level, allow_downloads,
	entry_path, manifest_json, content_sha256, total_bytes, file_count,
	warnings_json, suggested_expiry_days, fallback_reason,
	revision, published_artifact_id, published_version,
	interaction_id, interaction_binding_json,
	expires_at, created_at, updated_at`

// UpsertArtifactBlob records a content-addressed blob and refreshes its reference timestamp.
func (d *DB) UpsertArtifactBlob(ctx context.Context, sha256Hex string, sizeBytes int64, now time.Time) error {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	_, err := d.pool.Exec(ctx, `INSERT INTO published_artifact_blobs(sha256, size_bytes, created_at, last_referenced_at)
		VALUES($1, $2, $3, $3)
		ON CONFLICT (sha256) DO UPDATE SET last_referenced_at = GREATEST(published_artifact_blobs.last_referenced_at, EXCLUDED.last_referenced_at)`,
		sha256Hex, sizeBytes, now)
	return err
}

// UpsertArtifactBlobWithQuota records a blob only if adding it (when not already present)
// stays within maxTotalHubBytes (0 disables the check).
func (d *DB) UpsertArtifactBlobWithQuota(ctx context.Context, sha256Hex string, sizeBytes, maxTotalHubBytes int64, now time.Time) error {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM published_artifact_blobs WHERE sha256 = $1)`, sha256Hex).Scan(&exists); err != nil {
			return err
		}
		if exists {
			_, err := tx.Exec(ctx, `UPDATE published_artifact_blobs SET last_referenced_at = GREATEST(last_referenced_at, $2) WHERE sha256 = $1`, sha256Hex, now)
			return err
		}
		if maxTotalHubBytes > 0 {
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(781234901)`); err != nil {
				return err
			}
			var total int64
			if err := tx.QueryRow(ctx, `SELECT COALESCE(SUM(size_bytes), 0) FROM published_artifact_blobs`).Scan(&total); err != nil {
				return err
			}
			if total+sizeBytes > maxTotalHubBytes {
				return ErrArtifactQuotaExceeded
			}
		}
		_, err := tx.Exec(ctx, `INSERT INTO published_artifact_blobs(sha256, size_bytes, created_at, last_referenced_at)
			VALUES($1, $2, $3, $3)
			ON CONFLICT (sha256) DO UPDATE SET last_referenced_at = GREATEST(published_artifact_blobs.last_referenced_at, EXCLUDED.last_referenced_at)`,
			sha256Hex, sizeBytes, now)
		return err
	})
}

func (d *DB) HasArtifactBlobs(ctx context.Context, hashes []string) (map[string]bool, error) {
	out := make(map[string]bool, len(hashes))
	if len(hashes) == 0 {
		return out, nil
	}
	rows, err := d.pool.Query(ctx, `SELECT sha256 FROM published_artifact_blobs WHERE sha256 = ANY($1)`, hashes)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			return nil, err
		}
		out[h] = true
	}
	return out, rows.Err()
}

func (d *DB) ArtifactBlobStorageStats(ctx context.Context) (totalBytes int64, blobCount int64, err error) {
	err = d.pool.QueryRow(ctx, `SELECT COALESCE(SUM(size_bytes), 0), COUNT(*) FROM published_artifact_blobs`).Scan(&totalBytes, &blobCount)
	return totalBytes, blobCount, err
}

func (d *DB) CreateArtifactDraft(ctx context.Context, in ArtifactDraftInput, maxPendingPerOwner int) (PublishedArtifactDraft, error) {
	now := in.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if in.DraftID == "" {
		in.DraftID = newArtifactID("drf_")
	}
	if in.EntryPath == "" {
		in.EntryPath = "index.html"
	}
	if len(in.WarningsJSON) == 0 {
		in.WarningsJSON = json.RawMessage(`[]`)
	}
	if in.ExpiresAt.IsZero() {
		in.ExpiresAt = now.Add(7 * 24 * time.Hour)
	}
	var out PublishedArtifactDraft
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if err := lockArtifactSingleUser(ctx, tx, in.Issuer, in.OwnerSubject); err != nil {
			return err
		}
		if in.TargetArtifactID != "" {
			var status string
			var expiresAt *time.Time
			err := tx.QueryRow(ctx, `SELECT status, expires_at FROM published_artifacts
				WHERE issuer = $1 AND owner_subject = $2 AND artifact_id = $3 FOR SHARE`,
				in.Issuer, in.OwnerSubject, in.TargetArtifactID).Scan(&status, &expiresAt)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrArtifactNotFound
			}
			if err != nil {
				return err
			}
			if status != "active" || (expiresAt != nil && !expiresAt.After(now)) {
				return ErrArtifactNotActive
			}
		}
		if maxPendingPerOwner > 0 {
			var pendingCount int
			if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM published_artifact_drafts
				WHERE issuer = $1 AND owner_subject = $2 AND status = 'pending' AND expires_at > $3`,
				in.Issuer, in.OwnerSubject, now).Scan(&pendingCount); err != nil {
				return err
			}
			if pendingCount >= maxPendingPerOwner {
				return ErrArtifactQuotaExceeded
			}
		}
		var err error
		out, err = scanPublishedDraft(tx.QueryRow(ctx, `INSERT INTO published_artifact_drafts(
			draft_id, issuer, owner_subject,
			source_kind, source_manager, source_machine, source_machine_name,
			source_conversation, source_session_title, source_todo_id, source_todo_title,
			allow_auto_update_opt_in, target_artifact_id, status,
			title, summary, network_level, allow_downloads,
			entry_path, manifest_json, content_sha256, total_bytes, file_count,
			warnings_json, suggested_expiry_days, fallback_reason,
			revision, expires_at, created_at, updated_at
		) VALUES (
			$1, $2, $3,
			$4, $5, $6, $7,
			$8, $9, $10, $11,
			$12, $13, 'pending',
			$14, $15, $16, $17,
			$18, $19, $20, $21, $22,
			$23, $24, $25,
			1, $26, $27, $27
		) RETURNING `+selectDraftCols,
			in.DraftID, in.Issuer, in.OwnerSubject,
			in.SourceKind, in.SourceManager, in.SourceMachine, in.SourceMachineName,
			in.SourceConversation, in.SourceSessionTitle, in.SourceTodoID, in.SourceTodoTitle,
			in.AllowAutoUpdateOpt, in.TargetArtifactID,
			in.Title, in.Summary, in.NetworkLevel, in.AllowDownloads,
			in.EntryPath, in.ManifestJSON, in.ContentSHA256, in.TotalBytes, in.FileCount,
			in.WarningsJSON, in.SuggestedExpiryDays, in.FallbackReason,
			in.ExpiresAt, now))
		return err
	})
	return out, err
}

// UpdateOwnerArtifactDraft updates an existing pending owner_upload draft in place
// (e.g. when the owner goes back from preview, edits options or files, and previews again)
// without leaving an orphan pending draft or consuming an extra pending-draft slot.
func (d *DB) UpdateOwnerArtifactDraft(ctx context.Context, in ArtifactDraftInput, credentialID string) (PublishedArtifactDraft, error) {
	now := in.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if in.DraftID == "" {
		return PublishedArtifactDraft{}, ErrArtifactNotFound
	}
	if in.EntryPath == "" {
		in.EntryPath = "index.html"
	}
	if len(in.WarningsJSON) == 0 {
		in.WarningsJSON = json.RawMessage(`[]`)
	}
	if in.ExpiresAt.IsZero() {
		in.ExpiresAt = now.Add(7 * 24 * time.Hour)
	}
	var out PublishedArtifactDraft
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if err := lockArtifactSingleUser(ctx, tx, in.Issuer, in.OwnerSubject); err != nil {
			return err
		}
		if err := lockArtifactHumanCredential(ctx, tx, in.Issuer, in.OwnerSubject, credentialID); err != nil {
			return err
		}
		cur, err := scanPublishedDraft(tx.QueryRow(ctx, `SELECT `+selectDraftCols+` FROM published_artifact_drafts
			WHERE issuer = $1 AND owner_subject = $2 AND draft_id = $3 FOR UPDATE`,
			in.Issuer, in.OwnerSubject, in.DraftID))
		if err != nil {
			return err
		}
		if cur.SourceKind != "owner_upload" || cur.TargetArtifactID != in.TargetArtifactID {
			return ErrArtifactNotFound
		}
		if cur.Status != "pending" || !cur.ExpiresAt.After(now) {
			return ErrArtifactDraftChanged
		}
		if in.TargetArtifactID != "" {
			var status string
			var expiresAt *time.Time
			err := tx.QueryRow(ctx, `SELECT status, expires_at FROM published_artifacts
				WHERE issuer = $1 AND owner_subject = $2 AND artifact_id = $3 FOR SHARE`,
				in.Issuer, in.OwnerSubject, in.TargetArtifactID).Scan(&status, &expiresAt)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrArtifactNotFound
			}
			if err != nil {
				return err
			}
			if status != "active" || (expiresAt != nil && !expiresAt.After(now)) {
				return ErrArtifactNotActive
			}
		}
		out, err = scanPublishedDraft(tx.QueryRow(ctx, `UPDATE published_artifact_drafts
			SET title = $2, summary = $3, network_level = $4, allow_downloads = $5,
			    entry_path = $6, manifest_json = $7, content_sha256 = $8, total_bytes = $9, file_count = $10,
			    warnings_json = $11, suggested_expiry_days = $12, fallback_reason = $13,
			    revision = revision + 1, expires_at = $14, updated_at = $15
			WHERE draft_id = $1
			RETURNING `+selectDraftCols,
			cur.DraftID,
			in.Title, in.Summary, in.NetworkLevel, in.AllowDownloads,
			in.EntryPath, in.ManifestJSON, in.ContentSHA256, in.TotalBytes, in.FileCount,
			in.WarningsJSON, in.SuggestedExpiryDays, in.FallbackReason,
			in.ExpiresAt, now))
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM published_artifact_previews WHERE target_kind = 'draft' AND target_id = $1`, cur.DraftID)
		return err
	})
	return out, err
}

func (d *DB) BindArtifactDraftInteraction(ctx context.Context, issuer, managerID, draftID string, expectedRev int64, interactionID string, binding ArtifactInteractionBinding, now time.Time) error {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		cur, err := scanPublishedDraft(tx.QueryRow(ctx, `SELECT `+selectDraftCols+` FROM published_artifact_drafts WHERE issuer = $1 AND draft_id = $2 FOR UPDATE`, issuer, draftID))
		if err != nil {
			return err
		}
		if cur.SourceManager != managerID {
			return ErrArtifactNotFound
		}
		if cur.Status != "pending" || !cur.ExpiresAt.After(now) {
			return ErrArtifactDraftChanged
		}
		if cur.Revision != expectedRev {
			return ErrArtifactDraftChanged
		}
		if binding.PublishAutoLabel != "" && (!cur.AllowAutoUpdateOptIn || cur.SourceConversation == "") {
			return ErrArtifactInvalidState
		}
		binding.Revision = cur.Revision
		binding.ContentSHA256 = cur.ContentSHA256
		raw, err := json.Marshal(binding)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE published_artifact_drafts SET interaction_id = $1, interaction_binding_json = $2, updated_at = $3 WHERE draft_id = $4`,
			interactionID, raw, now, draftID)
		return err
	})
}

func (d *DB) GetPendingArtifactDraftByInteraction(ctx context.Context, issuer, interactionID string) (PublishedArtifactDraft, error) {
	return scanPublishedDraft(d.pool.QueryRow(ctx, `SELECT `+selectDraftCols+` FROM published_artifact_drafts WHERE issuer = $1 AND interaction_id = $2 AND status = 'pending'`, issuer, interactionID))
}

func (d *DB) GetArtifactDraftForOwner(ctx context.Context, issuer, ownerSubject, draftID string) (PublishedArtifactDraft, error) {
	return scanPublishedDraft(d.pool.QueryRow(ctx, `SELECT `+selectDraftCols+` FROM published_artifact_drafts WHERE issuer = $1 AND owner_subject = $2 AND draft_id = $3`, issuer, ownerSubject, draftID))
}

func (d *DB) ListArtifactDraftsForOwner(ctx context.Context, issuer, ownerSubject string, now time.Time) ([]PublishedArtifactDraft, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	rows, err := d.pool.Query(ctx, `SELECT `+selectDraftCols+` FROM published_artifact_drafts
		WHERE issuer = $1 AND owner_subject = $2 AND status = 'pending' AND expires_at > $3
		ORDER BY updated_at DESC`, issuer, ownerSubject, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PublishedArtifactDraft
	for rows.Next() {
		item, err := scanPublishedDraft(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (d *DB) DeclineArtifactDraftForOwner(ctx context.Context, issuer, ownerSubject, draftID string, expectedRev int64, credentialID string, now time.Time) (PublishedArtifactDraft, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var out PublishedArtifactDraft
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if err := lockArtifactSingleUser(ctx, tx, issuer, ownerSubject); err != nil {
			return err
		}
		if err := lockArtifactHumanCredential(ctx, tx, issuer, ownerSubject, credentialID); err != nil {
			return err
		}
		cur, err := scanPublishedDraft(tx.QueryRow(ctx, `SELECT `+selectDraftCols+` FROM published_artifact_drafts WHERE issuer = $1 AND owner_subject = $2 AND draft_id = $3 FOR UPDATE`, issuer, ownerSubject, draftID))
		if err != nil {
			return err
		}
		if cur.Status != "pending" {
			return ErrArtifactDraftChanged
		}
		if expectedRev > 0 && cur.Revision != expectedRev {
			return ErrArtifactDraftChanged
		}
		out, err = scanPublishedDraft(tx.QueryRow(ctx, `UPDATE published_artifact_drafts
			SET status = 'declined', revision = revision + 1, updated_at = $2
			WHERE draft_id = $1
			RETURNING `+selectDraftCols, draftID, now))
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM published_artifact_previews WHERE target_kind = 'draft' AND target_id = $1`, draftID)
		return err
	})
	return out, err
}

func (d *DB) WithdrawArtifactDraftByManager(ctx context.Context, issuer, ownerSubject, managerID, draftID, sourceKind, machineID, conversationID string, now time.Time) (PublishedArtifactDraft, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var out PublishedArtifactDraft
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		cur, err := scanPublishedDraft(tx.QueryRow(ctx, `SELECT `+selectDraftCols+` FROM published_artifact_drafts WHERE issuer = $1 AND owner_subject = $2 AND draft_id = $3 FOR UPDATE`, issuer, ownerSubject, draftID))
		if err != nil {
			return err
		}
		if cur.SourceManager != managerID {
			return ErrArtifactNotFound
		}
		if sourceKind == "agent_session" {
			if cur.SourceKind != "agent_session" || machineID == "" || conversationID == "" ||
				cur.SourceMachine != machineID || cur.SourceConversation != conversationID {
				return ErrArtifactNotFound
			}
		}
		if cur.Status != "pending" {
			out = cur
			return nil
		}
		out, err = scanPublishedDraft(tx.QueryRow(ctx, `UPDATE published_artifact_drafts
			SET status = 'withdrawn', revision = revision + 1, updated_at = $2
			WHERE draft_id = $1
			RETURNING `+selectDraftCols, draftID, now))
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM published_artifact_previews WHERE target_kind = 'draft' AND target_id = $1`, draftID)
		return err
	})
	return out, err
}

func trimArtifactVersions(ctx context.Context, tx pgx.Tx, artifactID string, maxVersions int) error {
	if maxVersions <= 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `DELETE FROM published_artifact_versions
		WHERE artifact_id = $1
		  AND version NOT IN (
			SELECT version FROM published_artifact_versions
			WHERE artifact_id = $1
			ORDER BY version DESC
			LIMIT $2
		  )`, artifactID, maxVersions)
	return err
}

// PublishArtifactDraft atomically publishes a pending draft (either creating a new
// published_artifacts row or publishing a new version onto target_artifact_id).
func (d *DB) PublishArtifactDraft(ctx context.Context, in ArtifactPublishInput) (PublishedArtifact, error) {
	now := in.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var out PublishedArtifact
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if err := lockArtifactSingleUser(ctx, tx, in.Issuer, in.OwnerSubject); err != nil {
			return err
		}
		if err := lockArtifactHumanCredential(ctx, tx, in.Issuer, in.OwnerSubject, in.ByCredentialID); err != nil {
			return err
		}
		draft, err := scanPublishedDraft(tx.QueryRow(ctx, `SELECT `+selectDraftCols+` FROM published_artifact_drafts
			WHERE issuer = $1 AND owner_subject = $2 AND draft_id = $3 FOR UPDATE`,
			in.Issuer, in.OwnerSubject, in.DraftID))
		if err != nil {
			return err
		}
		if draft.Status != "pending" || !draft.ExpiresAt.After(now) {
			return ErrArtifactDraftChanged
		}
		if draft.Revision != in.ExpectedRevision || draft.ContentSHA256 != in.ContentSHA256 {
			return ErrArtifactDraftChanged
		}

		autoUpdate := in.AutoUpdate && draft.AllowAutoUpdateOptIn && draft.SourceConversation != "" &&
			(draft.SourceKind == "assistant_tool" || draft.SourceKind == "agent_session")
		autoKind, autoMgr, autoMach, autoConv := "", "", "", ""
		if autoUpdate {
			autoKind = draft.SourceKind
			autoMgr = draft.SourceManager
			autoMach = draft.SourceMachine
			autoConv = draft.SourceConversation
		}

		byKind := "owner"
		switch draft.SourceKind {
		case "assistant_tool":
			byKind = "assistant_confirmed"
		case "agent_session":
			byKind = "agent_confirmed"
		}
		sourceKind := draft.SourceKind
		if sourceKind == "" {
			sourceKind = "owner_upload"
		}

		if draft.TargetArtifactID != "" {
			cur, err := scanPublishedArtifact(tx.QueryRow(ctx, `SELECT `+selectArtifactCols+` FROM published_artifacts
				WHERE issuer = $1 AND owner_subject = $2 AND artifact_id = $3 FOR UPDATE`,
				in.Issuer, in.OwnerSubject, draft.TargetArtifactID))
			if err != nil {
				return err
			}
			if cur.Status != "active" || (cur.ExpiresAt != nil && !cur.ExpiresAt.After(now)) {
				return ErrArtifactNotActive
			}
			nextVer := cur.CurrentVersion + 1
			// Preserve existing auto-update binding if already enabled and owner didn't opt into a new one.
			keepAuto := cur.AutoUpdateEnabled
			keepKind, keepMgr, keepMach, keepConv := cur.AutoUpdateSourceKind, cur.AutoUpdateManager, cur.AutoUpdateMachine, cur.AutoUpdateConversation
			if autoUpdate {
				keepAuto, keepKind, keepMgr, keepMach, keepConv = true, autoKind, autoMgr, autoMach, autoConv
			}
			expiresAt := cur.ExpiresAt
			if in.ExpiresAtSet || in.ExpiresAt != nil {
				expiresAt = in.ExpiresAt
			}
			out, err = scanPublishedArtifact(tx.QueryRow(ctx, `UPDATE published_artifacts
				SET title = $2, summary = $3, current_version = $4, revision = revision + 1,
				    network_level = $5, allow_downloads = $6, entry_path = $7,
				    manifest_json = $8, content_sha256 = $9, total_bytes = $10, file_count = $11,
				    source_kind = $12, source_manager = $13, source_machine = $14, source_machine_name = $15,
				    source_session = $16, source_session_title = $17, source_todo_id = $18, source_todo_title = $19,
				    auto_update_enabled = $20, auto_update_source_kind = $21, auto_update_manager = $22, auto_update_machine = $23, auto_update_conversation = $24,
				    expires_at = $25, updated_at = $26
				WHERE artifact_id = $1
				RETURNING `+selectArtifactCols,
				cur.ArtifactID, draft.Title, draft.Summary, nextVer,
				draft.NetworkLevel, draft.AllowDownloads, draft.EntryPath,
				draft.ManifestJSON, draft.ContentSHA256, draft.TotalBytes, draft.FileCount,
				sourceKind, draft.SourceManager, draft.SourceMachine, draft.SourceMachineName,
				draft.SourceConversation, draft.SourceSessionTitle, draft.SourceTodoID, draft.SourceTodoTitle,
				keepAuto, keepKind, keepMgr, keepMach, keepConv,
				expiresAt, now))
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO published_artifact_versions(
				artifact_id, version, title, network_level, allow_downloads,
				entry_path, manifest_json, content_sha256, total_bytes, file_count,
				by_kind, by_actor, note, created_at
			) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)`,
				out.ArtifactID, out.CurrentVersion, out.Title, out.NetworkLevel, out.AllowDownloads,
				out.EntryPath, out.ManifestJSON, out.ContentSHA256, out.TotalBytes, out.FileCount,
				byKind, in.ByActor, draft.Summary, now); err != nil {
				return err
			}
			if err := trimArtifactVersions(ctx, tx, out.ArtifactID, in.MaxVersions); err != nil {
				return err
			}
		} else {
			if in.MaxActivePerUser > 0 {
				var activeCount int
				if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM published_artifacts
					WHERE issuer = $1 AND owner_subject = $2 AND status = 'active'
					  AND (expires_at IS NULL OR expires_at > $3)`,
					in.Issuer, in.OwnerSubject, now).Scan(&activeCount); err != nil {
					return err
				}
				if activeCount >= in.MaxActivePerUser {
					return ErrArtifactQuotaExceeded
				}
			}
			artID := newArtifactID("art_")
			out, err = scanPublishedArtifact(tx.QueryRow(ctx, `INSERT INTO published_artifacts(
				artifact_id, issuer, owner_subject, token_hash, token_sealed,
				title, summary, status, current_version, revision,
				network_level, allow_downloads, entry_path, manifest_json, content_sha256,
				total_bytes, file_count,
				source_kind, source_manager, source_machine, source_machine_name,
				source_session, source_session_title, source_todo_id, source_todo_title,
				auto_update_enabled, auto_update_source_kind, auto_update_manager, auto_update_machine, auto_update_conversation,
				expires_at, created_at, updated_at
			) VALUES (
				$1, $2, $3, $4, $5,
				$6, $7, 'active', 1, 1,
				$8, $9, $10, $11, $12,
				$13, $14,
				$15, $16, $17, $18,
				$19, $20, $21, $22,
				$23, $24, $25, $26, $27,
				$28, $29, $29
			) RETURNING `+selectArtifactCols,
				artID, in.Issuer, in.OwnerSubject, in.TokenHash, in.TokenSealed,
				draft.Title, draft.Summary,
				draft.NetworkLevel, draft.AllowDownloads, draft.EntryPath, draft.ManifestJSON, draft.ContentSHA256,
				draft.TotalBytes, draft.FileCount,
				sourceKind, draft.SourceManager, draft.SourceMachine, draft.SourceMachineName,
				draft.SourceConversation, draft.SourceSessionTitle, draft.SourceTodoID, draft.SourceTodoTitle,
				autoUpdate, autoKind, autoMgr, autoMach, autoConv,
				in.ExpiresAt, now))
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO published_artifact_versions(
				artifact_id, version, title, network_level, allow_downloads,
				entry_path, manifest_json, content_sha256, total_bytes, file_count,
				by_kind, by_actor, note, created_at
			) VALUES ($1,1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`,
				out.ArtifactID, out.Title, out.NetworkLevel, out.AllowDownloads,
				out.EntryPath, out.ManifestJSON, out.ContentSHA256, out.TotalBytes, out.FileCount,
				byKind, in.ByActor, draft.Summary, now); err != nil {
				return err
			}
		}

		if _, err := tx.Exec(ctx, `UPDATE published_artifact_drafts
			SET status = 'published', published_artifact_id = $2, published_version = $3,
			    revision = revision + 1, updated_at = $4
			WHERE draft_id = $1`, draft.DraftID, out.ArtifactID, out.CurrentVersion, now); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM published_artifact_previews WHERE target_kind = 'draft' AND target_id = $1`, draft.DraftID)
		return err
	})
	return out, err
}

// ArtifactAutoUpdateSourceKindMatches reports whether an artifact's bound auto-update source_kind
// matches the caller's source_kind. Agent sessions must match an explicit "agent_session" binding
// (never inheriting assistant or legacy empty bindings).
func ArtifactAutoUpdateSourceKindMatches(boundKind, callerKind string) bool {
	if callerKind == "" {
		callerKind = "assistant_tool"
	}
	switch callerKind {
	case "agent_session":
		return boundKind == "agent_session"
	case "assistant_tool":
		return boundKind == "assistant_tool" || boundKind == ""
	default:
		return false
	}
}

// AutoUpdateArtifact commits an assistant or Agent-session auto-update strictly when ALL safety
// boundaries hold: active & unexpired, auto_update_enabled=true, exact (source_kind, manager,
// machine, conversation/session) match, no network-level widening, and no download escalation.
func (d *DB) AutoUpdateArtifact(ctx context.Context, in ArtifactAutoUpdateInput) (PublishedArtifact, error) {
	now := in.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if in.EntryPath == "" {
		in.EntryPath = "index.html"
	}
	sourceKind := in.SourceKind
	if sourceKind == "" {
		sourceKind = "assistant_tool"
	}
	if sourceKind != "assistant_tool" && sourceKind != "agent_session" {
		return PublishedArtifact{}, ErrArtifactAutoUpdateBlocked
	}
	var out PublishedArtifact
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		cur, err := scanPublishedArtifact(tx.QueryRow(ctx, `SELECT `+selectArtifactCols+` FROM published_artifacts
			WHERE issuer = $1 AND owner_subject = $2 AND artifact_id = $3 FOR UPDATE`,
			in.Issuer, in.OwnerSubject, in.ArtifactID))
		if err != nil {
			return err
		}
		if cur.Status != "active" || (cur.ExpiresAt != nil && !cur.ExpiresAt.After(now)) {
			return ErrArtifactAutoUpdateBlocked
		}
		if !cur.AutoUpdateEnabled {
			return ErrArtifactAutoUpdateBlocked
		}
		if cur.AutoUpdateManager == "" || cur.AutoUpdateConversation == "" ||
			!ArtifactAutoUpdateSourceKindMatches(cur.AutoUpdateSourceKind, sourceKind) ||
			cur.AutoUpdateManager != in.Manager ||
			cur.AutoUpdateMachine != in.Machine ||
			cur.AutoUpdateConversation != in.Conversation {
			return ErrArtifactAutoUpdateBlocked
		}
		if artifactNetworkRank(in.NetworkLevel) > artifactNetworkRank(cur.NetworkLevel) {
			return ErrArtifactAutoUpdateBlocked
		}
		if !cur.AllowDownloads && in.AllowDownloads {
			return ErrArtifactAutoUpdateBlocked
		}
		title := in.Title
		if title == "" {
			title = cur.Title
		}
		summary := in.Summary
		if summary == "" {
			summary = cur.Summary
		}
		machineName := in.MachineName
		if machineName == "" {
			machineName = cur.SourceMachineName
		}
		sessionTitle := in.SessionTitle
		if sessionTitle == "" {
			sessionTitle = cur.SourceSessionTitle
		}
		todoID := in.TodoID
		if todoID == "" {
			todoID = cur.SourceTodoID
		}
		todoTitle := in.TodoTitle
		if todoTitle == "" {
			todoTitle = cur.SourceTodoTitle
		}
		nextVer := cur.CurrentVersion + 1
		out, err = scanPublishedArtifact(tx.QueryRow(ctx, `UPDATE published_artifacts
			SET title = $2, summary = $3, current_version = $4, revision = revision + 1,
			    network_level = $5, allow_downloads = $6, entry_path = $7,
			    manifest_json = $8, content_sha256 = $9, total_bytes = $10, file_count = $11,
			    source_kind = $12, source_manager = $13, source_machine = $14, source_machine_name = $15,
			    source_session = $16, source_session_title = $17, source_todo_id = $18, source_todo_title = $19,
			    updated_at = $20
			WHERE artifact_id = $1
			RETURNING `+selectArtifactCols,
			cur.ArtifactID, title, summary, nextVer,
			in.NetworkLevel, in.AllowDownloads, in.EntryPath,
			in.ManifestJSON, in.ContentSHA256, in.TotalBytes, in.FileCount,
			sourceKind, in.Manager, in.Machine, machineName,
			in.Conversation, sessionTitle, todoID, todoTitle,
			now))
		if err != nil {
			return err
		}
		byKind := "assistant_auto"
		byActor := in.Manager
		if sourceKind == "agent_session" {
			byKind = "agent_auto"
			byActor = in.Machine + "/" + in.Conversation
		}
		if _, err := tx.Exec(ctx, `INSERT INTO published_artifact_versions(
			artifact_id, version, title, network_level, allow_downloads,
			entry_path, manifest_json, content_sha256, total_bytes, file_count,
			by_kind, by_actor, note, created_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)`,
			out.ArtifactID, out.CurrentVersion, out.Title, out.NetworkLevel, out.AllowDownloads,
			out.EntryPath, out.ManifestJSON, out.ContentSHA256, out.TotalBytes, out.FileCount,
			byKind, byActor, in.Note, now); err != nil {
			return err
		}
		return trimArtifactVersions(ctx, tx, out.ArtifactID, in.MaxVersions)
	})
	return out, err
}

func (d *DB) GetArtifactByTokenHash(ctx context.Context, tokenHash string) (PublishedArtifact, error) {
	return scanPublishedArtifact(d.pool.QueryRow(ctx, `SELECT `+selectArtifactCols+` FROM published_artifacts WHERE token_hash = $1`, tokenHash))
}

func (d *DB) GetArtifactForOwner(ctx context.Context, issuer, ownerSubject, artifactID string) (PublishedArtifact, error) {
	return scanPublishedArtifact(d.pool.QueryRow(ctx, `SELECT `+selectArtifactCols+` FROM published_artifacts WHERE issuer = $1 AND owner_subject = $2 AND artifact_id = $3`, issuer, ownerSubject, artifactID))
}

func (d *DB) ListArtifactsForOwner(ctx context.Context, issuer, ownerSubject string) ([]PublishedArtifact, error) {
	rows, err := d.pool.Query(ctx, `SELECT `+selectArtifactCols+` FROM published_artifacts
		WHERE issuer = $1 AND owner_subject = $2
		ORDER BY updated_at DESC`, issuer, ownerSubject)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PublishedArtifact
	for rows.Next() {
		a, err := scanPublishedArtifact(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (d *DB) ListArtifactVersionsForOwner(ctx context.Context, issuer, ownerSubject, artifactID string) ([]PublishedArtifactVersion, error) {
	if _, err := d.GetArtifactForOwner(ctx, issuer, ownerSubject, artifactID); err != nil {
		return nil, err
	}
	rows, err := d.pool.Query(ctx, `SELECT artifact_id, version, title, network_level, allow_downloads,
		entry_path, manifest_json, content_sha256, total_bytes, file_count,
		by_kind, by_actor, note, created_at
		FROM published_artifact_versions
		WHERE artifact_id = $1
		ORDER BY version DESC`, artifactID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PublishedArtifactVersion
	for rows.Next() {
		var v PublishedArtifactVersion
		if err := rows.Scan(&v.ArtifactID, &v.Version, &v.Title, &v.NetworkLevel, &v.AllowDownloads,
			&v.EntryPath, &v.ManifestJSON, &v.ContentSHA256, &v.TotalBytes, &v.FileCount,
			&v.ByKind, &v.ByActor, &v.Note, &v.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// RestoreArtifactVersionForOwner rolls an artifact back to an earlier retained version,
// writing a new monotonic version and turning auto_update_enabled off.
func (d *DB) RestoreArtifactVersionForOwner(ctx context.Context, issuer, ownerSubject, artifactID string, version int, expectedRev int64, byActor string, maxVersions int, now time.Time) (PublishedArtifact, error) {
	return d.RestoreArtifactVersionForOwnerCred(ctx, issuer, ownerSubject, artifactID, version, expectedRev, byActor, "", maxVersions, now)
}

func (d *DB) RestoreArtifactVersionForOwnerCred(ctx context.Context, issuer, ownerSubject, artifactID string, version int, expectedRev int64, byActor, credentialID string, maxVersions int, now time.Time) (PublishedArtifact, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var out PublishedArtifact
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if err := lockArtifactSingleUser(ctx, tx, issuer, ownerSubject); err != nil {
			return err
		}
		if err := lockArtifactHumanCredential(ctx, tx, issuer, ownerSubject, credentialID); err != nil {
			return err
		}
		cur, err := scanPublishedArtifact(tx.QueryRow(ctx, `SELECT `+selectArtifactCols+` FROM published_artifacts
			WHERE issuer = $1 AND owner_subject = $2 AND artifact_id = $3 FOR UPDATE`, issuer, ownerSubject, artifactID))
		if err != nil {
			return err
		}
		if cur.Revision != expectedRev {
			return ErrArtifactRevisionConflict
		}
		if cur.Status != "active" || (cur.ExpiresAt != nil && !cur.ExpiresAt.After(now)) {
			return ErrArtifactNotActive
		}
		var target PublishedArtifactVersion
		err = tx.QueryRow(ctx, `SELECT artifact_id, version, title, network_level, allow_downloads,
			entry_path, manifest_json, content_sha256, total_bytes, file_count,
			by_kind, by_actor, note, created_at
			FROM published_artifact_versions WHERE artifact_id = $1 AND version = $2`, artifactID, version).
			Scan(&target.ArtifactID, &target.Version, &target.Title, &target.NetworkLevel, &target.AllowDownloads,
				&target.EntryPath, &target.ManifestJSON, &target.ContentSHA256, &target.TotalBytes, &target.FileCount,
				&target.ByKind, &target.ByActor, &target.Note, &target.CreatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrArtifactNotFound
		}
		if err != nil {
			return err
		}
		nextVer := cur.CurrentVersion + 1
		out, err = scanPublishedArtifact(tx.QueryRow(ctx, `UPDATE published_artifacts
			SET title = $2, current_version = $3, revision = revision + 1,
			    network_level = $4, allow_downloads = $5, entry_path = $6,
			    manifest_json = $7, content_sha256 = $8, total_bytes = $9, file_count = $10,
			    auto_update_enabled = FALSE, updated_at = $11
			WHERE artifact_id = $1
			RETURNING `+selectArtifactCols,
			cur.ArtifactID, target.Title, nextVer,
			target.NetworkLevel, target.AllowDownloads, target.EntryPath,
			target.ManifestJSON, target.ContentSHA256, target.TotalBytes, target.FileCount, now))
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO published_artifact_versions(
			artifact_id, version, title, network_level, allow_downloads,
			entry_path, manifest_json, content_sha256, total_bytes, file_count,
			by_kind, by_actor, note, created_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,'restore',$11,$12,$13)`,
			out.ArtifactID, out.CurrentVersion, out.Title, out.NetworkLevel, out.AllowDownloads,
			out.EntryPath, out.ManifestJSON, out.ContentSHA256, out.TotalBytes, out.FileCount,
			byActor, "restored from v"+itoa(version), now); err != nil {
			return err
		}
		return trimArtifactVersions(ctx, tx, out.ArtifactID, maxVersions)
	})
	return out, err
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func (d *DB) UpdateArtifactForOwner(ctx context.Context, issuer, ownerSubject, artifactID string, patch ArtifactUpdatePatch) (PublishedArtifact, error) {
	now := patch.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var out PublishedArtifact
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if err := lockArtifactSingleUser(ctx, tx, issuer, ownerSubject); err != nil {
			return err
		}
		if err := lockArtifactHumanCredential(ctx, tx, issuer, ownerSubject, patch.ByCredentialID); err != nil {
			return err
		}
		cur, err := scanPublishedArtifact(tx.QueryRow(ctx, `SELECT `+selectArtifactCols+` FROM published_artifacts
			WHERE issuer = $1 AND owner_subject = $2 AND artifact_id = $3 FOR UPDATE`, issuer, ownerSubject, artifactID))
		if err != nil {
			return err
		}
		if cur.Revision != patch.ExpectedRevision {
			return ErrArtifactRevisionConflict
		}
		title := cur.Title
		if patch.Title != nil {
			title = *patch.Title
		}
		expiresAt := cur.ExpiresAt
		if patch.ExpiresAtSet {
			expiresAt = patch.ExpiresAt
		}
		autoUpdate := cur.AutoUpdateEnabled
		if patch.AutoUpdateEnabled != nil {
			if *patch.AutoUpdateEnabled && (cur.AutoUpdateManager == "" || cur.AutoUpdateConversation == "") {
				return ErrArtifactInvalidState
			}
			autoUpdate = *patch.AutoUpdateEnabled
		}
		netLevel := cur.NetworkLevel
		if patch.NetworkLevel != nil {
			netLevel = *patch.NetworkLevel
		}
		allowDL := cur.AllowDownloads
		if patch.AllowDownloads != nil {
			allowDL = *patch.AllowDownloads
		}
		muted := cur.ExpiryReminderMuted
		if patch.ExpiryReminderMuted != nil {
			muted = *patch.ExpiryReminderMuted
		}
		stateLocked := cur.OwnerStateLocked
		if patch.OwnerStateLocked != nil {
			stateLocked = *patch.OwnerStateLocked
		}
		guestAppend := cur.GuestAppendEnabled
		if patch.GuestAppendEnabled != nil {
			guestAppend = *patch.GuestAppendEnabled
		}
		out, err = scanPublishedArtifact(tx.QueryRow(ctx, `UPDATE published_artifacts
			SET title = $2, expires_at = $3, auto_update_enabled = $4,
			    network_level = $5, allow_downloads = $6, expiry_reminder_muted = $7,
			    owner_state_locked = $9, guest_append_enabled = $10,
			    revision = revision + 1, updated_at = $8
			WHERE artifact_id = $1
			RETURNING `+selectArtifactCols,
			cur.ArtifactID, title, expiresAt, autoUpdate, netLevel, allowDL, muted, now, stateLocked, guestAppend))
		return err
	})
	return out, err
}

func (d *DB) RevokeArtifactForOwner(ctx context.Context, issuer, ownerSubject, artifactID string, expectedRev int64, credentialID string, now time.Time) (PublishedArtifact, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var out PublishedArtifact
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if err := lockArtifactSingleUser(ctx, tx, issuer, ownerSubject); err != nil {
			return err
		}
		if err := lockArtifactHumanCredential(ctx, tx, issuer, ownerSubject, credentialID); err != nil {
			return err
		}
		cur, err := scanPublishedArtifact(tx.QueryRow(ctx, `SELECT `+selectArtifactCols+` FROM published_artifacts
			WHERE issuer = $1 AND owner_subject = $2 AND artifact_id = $3 FOR UPDATE`, issuer, ownerSubject, artifactID))
		if err != nil {
			return err
		}
		if cur.Revision != expectedRev {
			return ErrArtifactRevisionConflict
		}
		out, err = scanPublishedArtifact(tx.QueryRow(ctx, `UPDATE published_artifacts
			SET status = 'revoked', auto_update_enabled = FALSE,
			    revoked_at = $2, revoked_by_kind = 'owner', revoked_reason = '',
			    revision = revision + 1, updated_at = $2
			WHERE artifact_id = $1
			RETURNING `+selectArtifactCols, cur.ArtifactID, now))
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM published_artifact_previews WHERE target_kind = 'artifact' AND target_id = $1`, cur.ArtifactID)
		return err
	})
	return out, err
}

// ArtifactOriginConversation records the most recent published draft provenance for an artifact.
type ArtifactOriginConversation struct {
	SourceKind         string
	SourceManager      string
	SourceMachine      string
	SourceConversation string
}

// ListArtifactOriginConversationsForOwner returns the latest published draft source for each
// published artifact belonging to (issuer, ownerSubject).
func (d *DB) ListArtifactOriginConversationsForOwner(ctx context.Context, issuer, ownerSubject string) (map[string]ArtifactOriginConversation, error) {
	rows, err := d.pool.Query(ctx, `SELECT DISTINCT ON (published_artifact_id)
		published_artifact_id, source_kind, source_manager, source_machine, source_conversation
		FROM published_artifact_drafts
		WHERE issuer = $1 AND owner_subject = $2 AND status = 'published' AND published_artifact_id <> ''
		ORDER BY published_artifact_id, published_version DESC, updated_at DESC`, issuer, ownerSubject)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]ArtifactOriginConversation{}
	for rows.Next() {
		var artID string
		var origin ArtifactOriginConversation
		if err := rows.Scan(&artID, &origin.SourceKind, &origin.SourceManager, &origin.SourceMachine, &origin.SourceConversation); err != nil {
			return nil, err
		}
		out[artID] = origin
	}
	return out, rows.Err()
}

// GetArtifactOriginConversationForOwner returns the latest published draft source for one
// published artifact belonging to (issuer, ownerSubject).
func (d *DB) GetArtifactOriginConversationForOwner(ctx context.Context, issuer, ownerSubject, artifactID string) (ArtifactOriginConversation, bool, error) {
	var origin ArtifactOriginConversation
	err := d.pool.QueryRow(ctx, `SELECT source_kind, source_manager, source_machine, source_conversation
		FROM published_artifact_drafts
		WHERE issuer = $1 AND owner_subject = $2 AND published_artifact_id = $3 AND status = 'published'
		ORDER BY published_version DESC, updated_at DESC
		LIMIT 1`, issuer, ownerSubject, artifactID).
		Scan(&origin.SourceKind, &origin.SourceManager, &origin.SourceMachine, &origin.SourceConversation)
	if errors.Is(err, pgx.ErrNoRows) {
		return ArtifactOriginConversation{}, false, nil
	}
	if err != nil {
		return ArtifactOriginConversation{}, false, err
	}
	return origin, true, nil
}

// RevokeArtifactByAssistant takes down an active published page on behalf of an interactive
// assistant conversation, strictly scoped to (issuer, ownerSubject) and the exact originating
// (managerID, machineID, conversationID) that most recently published the artifact.
// Returns (artifact, revokedNow, err). If already revoked, returns (cur, false, nil) without
// overwriting an existing admin or owner revocation record.
func (d *DB) RevokeArtifactByAssistant(ctx context.Context, issuer, ownerSubject, managerID, machineID, conversationID, artifactID, reason string, now time.Time) (PublishedArtifact, bool, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "Unpublished by assistant from originating conversation"
	}
	reason = textfmt.CutBytes(reason, 500)
	var out PublishedArtifact
	var revokedNow bool
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if err := lockArtifactSingleUser(ctx, tx, issuer, ownerSubject); err != nil {
			return err
		}
		cur, err := scanPublishedArtifact(tx.QueryRow(ctx, `SELECT `+selectArtifactCols+` FROM published_artifacts
			WHERE issuer = $1 AND owner_subject = $2 AND artifact_id = $3 FOR UPDATE`, issuer, ownerSubject, artifactID))
		if err != nil {
			return err
		}

		var srcKind, srcMgr, srcMach, srcConv string
		err = tx.QueryRow(ctx, `SELECT source_kind, source_manager, source_machine, source_conversation
			FROM published_artifact_drafts
			WHERE issuer = $1 AND owner_subject = $2 AND published_artifact_id = $3 AND status = 'published'
			ORDER BY published_version DESC, updated_at DESC
			LIMIT 1`, issuer, ownerSubject, cur.ArtifactID).
			Scan(&srcKind, &srcMgr, &srcMach, &srcConv)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrArtifactOriginMismatch
		}
		if err != nil {
			return err
		}
		if srcKind != "assistant_tool" || srcMgr != managerID || srcConv == "" || srcConv != conversationID || (srcMach != "" && machineID != "" && srcMach != machineID) {
			return ErrArtifactOriginMismatch
		}

		if cur.Status == "revoked" {
			out = cur
			revokedNow = false
			return nil
		}

		out, err = scanPublishedArtifact(tx.QueryRow(ctx, `UPDATE published_artifacts
			SET status = 'revoked', auto_update_enabled = FALSE,
			    revoked_at = $2, revoked_by_kind = 'assistant', revoked_reason = $3,
			    revision = revision + 1, updated_at = $2
			WHERE artifact_id = $1
			RETURNING `+selectArtifactCols, cur.ArtifactID, now, reason))
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM published_artifact_previews WHERE target_kind = 'artifact' AND target_id = $1`, cur.ArtifactID); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO published_artifact_audit(issuer, artifact_id, action, administrator, reason, created_at)
			VALUES ($1, $2, 'assistant_revoke', $3, $4, $5)`, issuer, cur.ArtifactID, "manager:"+managerID, reason, now)
		if err != nil {
			return err
		}
		revokedNow = true
		return nil
	})
	return out, revokedNow, err
}

func (d *DB) RepublishArtifactForOwner(ctx context.Context, issuer, ownerSubject, artifactID string, expectedRev int64, tokenHash, tokenSealed string, expiresAt *time.Time, credentialID string, maxActivePerUser int, now time.Time) (PublishedArtifact, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var out PublishedArtifact
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if err := lockArtifactSingleUser(ctx, tx, issuer, ownerSubject); err != nil {
			return err
		}
		if err := lockArtifactHumanCredential(ctx, tx, issuer, ownerSubject, credentialID); err != nil {
			return err
		}
		cur, err := scanPublishedArtifact(tx.QueryRow(ctx, `SELECT `+selectArtifactCols+` FROM published_artifacts
			WHERE issuer = $1 AND owner_subject = $2 AND artifact_id = $3 FOR UPDATE`, issuer, ownerSubject, artifactID))
		if err != nil {
			return err
		}
		if cur.Revision != expectedRev {
			return ErrArtifactRevisionConflict
		}
		if maxActivePerUser > 0 && cur.Status != "active" {
			var activeCount int
			if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM published_artifacts
				WHERE issuer = $1 AND owner_subject = $2 AND status = 'active'
				  AND (expires_at IS NULL OR expires_at > $3)`, issuer, ownerSubject, now).Scan(&activeCount); err != nil {
				return err
			}
			if activeCount >= maxActivePerUser {
				return ErrArtifactQuotaExceeded
			}
		}
		out, err = scanPublishedArtifact(tx.QueryRow(ctx, `UPDATE published_artifacts
			SET status = 'active', token_hash = $2, token_sealed = $3,
			    expires_at = $4, revoked_at = NULL, revoked_by_kind = '', revoked_reason = '',
			    auto_update_enabled = FALSE, revision = revision + 1, updated_at = $5
			WHERE artifact_id = $1
			RETURNING `+selectArtifactCols, cur.ArtifactID, tokenHash, tokenSealed, expiresAt, now))
		return err
	})
	return out, err
}

func (d *DB) CreateArtifactPreview(ctx context.Context, p PublishedArtifactPreview) error {
	if p.CreatedAt.IsZero() {
		p.CreatedAt = time.Now().UTC()
	}
	_, err := d.pool.Exec(ctx, `INSERT INTO published_artifact_previews(
		token_hash, issuer, owner_subject, target_kind, target_id, target_revision, expires_at, created_at
	) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
		p.TokenHash, p.Issuer, p.OwnerSubject, p.TargetKind, p.TargetID, p.TargetRevision, p.ExpiresAt, p.CreatedAt)
	return err
}

func (d *DB) ResolveArtifactPreview(ctx context.Context, tokenHash string, now time.Time) (entryPath string, manifestJSON json.RawMessage, networkLevel string, allowDownloads bool, ok bool, err error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var p PublishedArtifactPreview
	err = d.pool.QueryRow(ctx, `SELECT token_hash, issuer, owner_subject, target_kind, target_id, target_revision, expires_at, created_at
		FROM published_artifact_previews WHERE token_hash = $1`, tokenHash).
		Scan(&p.TokenHash, &p.Issuer, &p.OwnerSubject, &p.TargetKind, &p.TargetID, &p.TargetRevision, &p.ExpiresAt, &p.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, "", false, false, nil
	}
	if err != nil {
		return "", nil, "", false, false, err
	}
	if !p.ExpiresAt.After(now) {
		return "", nil, "", false, false, nil
	}
	switch p.TargetKind {
	case "draft":
		draft, err := d.GetArtifactDraftForOwner(ctx, p.Issuer, p.OwnerSubject, p.TargetID)
		if err != nil || draft.Status != "pending" || !draft.ExpiresAt.After(now) || draft.Revision != p.TargetRevision {
			return "", nil, "", false, false, nil
		}
		return draft.EntryPath, draft.ManifestJSON, draft.NetworkLevel, draft.AllowDownloads, true, nil
	case "artifact":
		art, err := d.GetArtifactForOwner(ctx, p.Issuer, p.OwnerSubject, p.TargetID)
		if err != nil || art.Revision != p.TargetRevision {
			return "", nil, "", false, false, nil
		}
		return art.EntryPath, art.ManifestJSON, art.NetworkLevel, art.AllowDownloads, true, nil
	default:
		return "", nil, "", false, false, nil
	}
}

func (d *DB) FlushArtifactViewCounts(ctx context.Context, deltas []ArtifactViewDelta) error {
	if len(deltas) == 0 {
		return nil
	}
	// UPDATE ... FROM needs one source row per target. Merge repeated IDs
	// and give the planner stable input even when the caller iterates a map.
	merged := make(map[string]ArtifactViewDelta, len(deltas))
	for _, item := range deltas {
		if item.ArtifactID == "" || item.Count <= 0 {
			continue
		}
		m, ok := merged[item.ArtifactID]
		if !ok {
			merged[item.ArtifactID] = item
			continue
		}
		// The old per-row additions let PostgreSQL reject a bigint overflow.
		if m.Count > math.MaxInt64-item.Count {
			return errors.New("artifact view count overflow")
		}
		m.Count += item.Count
		if item.LastAt.After(m.LastAt) {
			m.LastAt = item.LastAt
		}
		merged[item.ArtifactID] = m
	}
	if len(merged) == 0 {
		return nil
	}
	ids := make([]string, 0, len(merged))
	for id := range merged {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	counts := make([]int64, len(ids))
	lastAts := make([]time.Time, len(ids))
	for i, id := range ids {
		counts[i], lastAts[i] = merged[id].Count, merged[id].LastAt
	}
	// Views.Flush retries the whole batch on error. Keep an explicit commit
	// boundary so a cancelled UPDATE cannot autocommit before that retry.
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE published_artifacts AS a
			SET view_count = a.view_count + v.count,
			    last_viewed_at = GREATEST(COALESCE(a.last_viewed_at, v.last_at), v.last_at)
			FROM unnest($1::text[], $2::bigint[], $3::timestamptz[]) AS v(artifact_id, count, last_at)
			WHERE a.artifact_id = v.artifact_id`, ids, counts, lastAts)
		return err
	})
}

func (d *DB) AdminListArtifacts(ctx context.Context, issuer string, limit int) ([]AdminArtifactRow, error) {
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	rows, err := d.pool.Query(ctx, `SELECT a.artifact_id, a.owner_subject, a.title, a.status,
		a.current_version, a.revision, a.network_level, a.allow_downloads,
		a.total_bytes, a.file_count, a.auto_update_enabled,
		a.view_count, a.last_viewed_at, a.expires_at,
		a.revoked_at, a.revoked_by_kind, a.revoked_reason, a.created_at, a.updated_at,
		COALESCE(`+artifactStateAllBytes+`, 0), COALESCE(m.mine_keys + m.public_read_keys + m.guest_append_keys, 0)
		FROM published_artifacts a
		LEFT JOIN published_artifact_state_meta m ON m.artifact_id = a.artifact_id
		WHERE a.issuer = $1
		ORDER BY a.updated_at DESC
		LIMIT $2`, issuer, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AdminArtifactRow
	for rows.Next() {
		var r AdminArtifactRow
		if err := rows.Scan(&r.ArtifactID, &r.OwnerSubject, &r.Title, &r.Status,
			&r.CurrentVersion, &r.Revision, &r.NetworkLevel, &r.AllowDownloads,
			&r.TotalBytes, &r.FileCount, &r.AutoUpdateEnabled,
			&r.ViewCount, &r.LastViewedAt, &r.ExpiresAt,
			&r.RevokedAt, &r.RevokedByKind, &r.RevokedReason, &r.CreatedAt, &r.UpdatedAt,
			&r.StateBytes, &r.StateKeys); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (d *DB) AdminRevokeArtifact(ctx context.Context, issuer, artifactID, administrator, reason string, now time.Time) error {
	_, err := d.AdminRevokeArtifactWithRevision(ctx, issuer, artifactID, administrator, reason, now)
	return err
}

func (d *DB) AdminRevokeArtifactWithRevision(ctx context.Context, issuer, artifactID, administrator, reason string, now time.Time) (int64, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var rev int64
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `UPDATE published_artifacts
			SET status = 'revoked', auto_update_enabled = FALSE,
			    revoked_at = $3, revoked_by_kind = 'admin', revoked_reason = $4,
			    revision = revision + 1, updated_at = $3
			WHERE issuer = $1 AND artifact_id = $2
			RETURNING revision`, issuer, artifactID, now, reason).Scan(&rev)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrArtifactNotFound
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM published_artifact_previews WHERE target_kind = 'artifact' AND target_id = $1`, artifactID); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO published_artifact_audit(issuer, artifact_id, action, administrator, reason, created_at)
			VALUES ($1, $2, 'admin_revoke', $3, $4, $5)`, issuer, artifactID, administrator, reason, now)
		return err
	})
	return rev, err
}

// permanentDeleteArtifactTx atomically removes an already-revoked artifact, all of its
// version manifests, its preview tokens, and any pending drafts targeting it (along with
// those drafts' preview tokens), leaving unreferenced blobs to SweepArtifactGarbage.
// Audit keeps only issuer, artifact_id, action, actor, optional admin reason, and created_at.
func permanentDeleteArtifactTx(ctx context.Context, tx pgx.Tx, issuer, ownerSubjectFilter, artifactID string, expectedRev int64, auditAction, auditActor, auditReason string, now time.Time) (ArtifactPermanentDeleteResult, error) {
	// Lock pending drafts targeting this artifact in deterministic order before locking
	// published_artifacts so lock acquisition order matches PublishArtifactDraft.
	if _, err := tx.Exec(ctx, `SELECT 1 FROM published_artifact_drafts
		WHERE issuer = $1 AND target_artifact_id = $2 AND status = 'pending'
		ORDER BY draft_id FOR UPDATE`, issuer, artifactID); err != nil {
		return ArtifactPermanentDeleteResult{}, err
	}

	var cur PublishedArtifact
	var err error
	if ownerSubjectFilter != "" {
		cur, err = scanPublishedArtifact(tx.QueryRow(ctx, `SELECT `+selectArtifactCols+` FROM published_artifacts
			WHERE issuer = $1 AND owner_subject = $2 AND artifact_id = $3 FOR UPDATE`,
			issuer, ownerSubjectFilter, artifactID))
	} else {
		cur, err = scanPublishedArtifact(tx.QueryRow(ctx, `SELECT `+selectArtifactCols+` FROM published_artifacts
			WHERE issuer = $1 AND artifact_id = $2 FOR UPDATE`,
			issuer, artifactID))
	}
	if err != nil {
		return ArtifactPermanentDeleteResult{}, err
	}
	if cur.Revision != expectedRev {
		return ArtifactPermanentDeleteResult{}, ErrArtifactRevisionConflict
	}
	if cur.Status != "revoked" {
		return ArtifactPermanentDeleteResult{}, ErrArtifactNotRevoked
	}

	draftRows, err := tx.Query(ctx, `UPDATE published_artifact_drafts
		SET status = 'withdrawn', revision = revision + 1, updated_at = $3
		WHERE issuer = $1 AND target_artifact_id = $2 AND status = 'pending'
		RETURNING `+selectDraftCols, issuer, cur.ArtifactID, now)
	if err != nil {
		return ArtifactPermanentDeleteResult{}, err
	}
	var revokedDrafts []PublishedArtifactDraft
	var revokedDraftIDs []string
	for draftRows.Next() {
		dr, err := scanPublishedDraft(draftRows)
		if err != nil {
			draftRows.Close()
			return ArtifactPermanentDeleteResult{}, err
		}
		revokedDrafts = append(revokedDrafts, dr)
		revokedDraftIDs = append(revokedDraftIDs, dr.DraftID)
	}
	if err := draftRows.Err(); err != nil {
		draftRows.Close()
		return ArtifactPermanentDeleteResult{}, err
	}
	draftRows.Close()

	if _, err := tx.Exec(ctx, `DELETE FROM published_artifact_previews
		WHERE target_kind = 'artifact' AND target_id = $1`, cur.ArtifactID); err != nil {
		return ArtifactPermanentDeleteResult{}, err
	}
	if len(revokedDraftIDs) > 0 {
		if _, err := tx.Exec(ctx, `DELETE FROM published_artifact_previews
			WHERE target_kind = 'draft' AND target_id = ANY($1)`, revokedDraftIDs); err != nil {
			return ArtifactPermanentDeleteResult{}, err
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM published_artifact_versions WHERE artifact_id = $1`, cur.ArtifactID); err != nil {
		return ArtifactPermanentDeleteResult{}, err
	}
	tag, err := tx.Exec(ctx, `DELETE FROM published_artifacts WHERE issuer = $1 AND artifact_id = $2`, issuer, cur.ArtifactID)
	if err != nil {
		return ArtifactPermanentDeleteResult{}, err
	}
	if tag.RowsAffected() == 0 {
		return ArtifactPermanentDeleteResult{}, ErrArtifactNotFound
	}
	var auditID int64
	if err := tx.QueryRow(ctx, `INSERT INTO published_artifact_audit(issuer, artifact_id, action, administrator, reason, created_at)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING id`, issuer, cur.ArtifactID, auditAction, auditActor, auditReason, now).Scan(&auditID); err != nil {
		return ArtifactPermanentDeleteResult{}, err
	}
	return ArtifactPermanentDeleteResult{
		ArtifactID:    cur.ArtifactID,
		OwnerSubject:  cur.OwnerSubject,
		Title:         cur.Title,
		AuditID:       auditID,
		RevokedDrafts: revokedDrafts,
	}, nil
}

// PermanentDeleteArtifactForOwner atomically deletes an already-revoked artifact owned
// by ownerSubject, verifying live interactive human device admission and expectedRev.
func (d *DB) PermanentDeleteArtifactForOwner(ctx context.Context, issuer, ownerSubject, artifactID string, expectedRev int64, credentialID string, now time.Time) (ArtifactPermanentDeleteResult, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	actor := "owner:" + ownerSubject
	if credentialID != "" {
		actor += "/" + credentialID
	}
	var out ArtifactPermanentDeleteResult
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if err := lockArtifactSingleUser(ctx, tx, issuer, ownerSubject); err != nil {
			return err
		}
		if err := lockArtifactHumanCredential(ctx, tx, issuer, ownerSubject, credentialID); err != nil {
			return err
		}
		var err error
		out, err = permanentDeleteArtifactTx(ctx, tx, issuer, ownerSubject, artifactID, expectedRev, "owner_permanent_delete", actor, "", now)
		return err
	})
	return out, err
}

// AdminPermanentDeleteArtifact atomically deletes an already-revoked artifact for a Hub
// administrator with optimistic concurrency and a mandatory audit reason.
func (d *DB) AdminPermanentDeleteArtifact(ctx context.Context, issuer, artifactID string, expectedRev int64, administrator, reason string, now time.Time) (ArtifactPermanentDeleteResult, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var out ArtifactPermanentDeleteResult
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		var err error
		out, err = permanentDeleteArtifactTx(ctx, tx, issuer, "", artifactID, expectedRev, "admin_permanent_delete", administrator, reason, now)
		return err
	})
	return out, err
}

// ArtifactOwnerActiveCredentials returns active credential IDs for an artifact's owner so
// admin permanent-delete notifications reach only that owner's devices. On registered hubs
// it uses OwnerSubjectActiveCredentials; on single-user hubs ("hub:<issuer>" with no
// owner_subjects) it returns active interactive human device credentials.
func (d *DB) ArtifactOwnerActiveCredentials(ctx context.Context, issuer, ownerSubject string) ([]string, error) {
	if issuer == "" || ownerSubject == "" {
		return []string{}, nil
	}
	if ownerSubject != artifactSingleUserPrefix+issuer {
		return d.OwnerSubjectActiveCredentials(ctx, issuer, ownerSubject)
	}
	var single bool
	if err := d.pool.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM owner_subjects WHERE issuer = $1)`, issuer).Scan(&single); err != nil {
		return nil, err
	}
	if !single {
		return []string{}, nil
	}
	rows, err := d.pool.Query(ctx, `SELECT id, role, kind, COALESCE(machine_id, '')
		FROM device_tokens
		WHERE revoked_at IS NULL AND (expires_at IS NULL OR expires_at > clock_timestamp())
		ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id, role, kind, machineID string
		if err := rows.Scan(&id, &role, &kind, &machineID); err != nil {
			return nil, err
		}
		if ArtifactHumanOwnerCredential(role, kind, machineID) {
			out = append(out, id)
		}
	}
	return out, rows.Err()
}

// ListArtifactAudit returns recent published_artifact_audit entries for an issuer
// (optionally filtered to one artifactID), ordered newest first.
func (d *DB) ListArtifactAudit(ctx context.Context, issuer, artifactID string, limit int) ([]ArtifactAuditEntry, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	var (
		rows pgx.Rows
		err  error
	)
	if artifactID != "" {
		rows, err = d.pool.Query(ctx, `SELECT id, issuer, artifact_id, action, administrator, reason, created_at
			FROM published_artifact_audit
			WHERE issuer = $1 AND artifact_id = $2
			ORDER BY id DESC
			LIMIT $3`, issuer, artifactID, limit)
	} else {
		rows, err = d.pool.Query(ctx, `SELECT id, issuer, artifact_id, action, administrator, reason, created_at
			FROM published_artifact_audit
			WHERE issuer = $1
			ORDER BY id DESC
			LIMIT $2`, issuer, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ArtifactAuditEntry
	for rows.Next() {
		var e ArtifactAuditEntry
		if err := rows.Scan(&e.ID, &e.Issuer, &e.ArtifactID, &e.Action, &e.Administrator, &e.Reason, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (d *DB) RecordArtifactAdminAudit(ctx context.Context, issuer, artifactID, action, administrator, reason string, now time.Time) error {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	_, err := d.pool.Exec(ctx, `INSERT INTO published_artifact_audit(issuer, artifact_id, action, administrator, reason, created_at)
		VALUES ($1, $2, $3, $4, $5, $6)`, issuer, artifactID, action, administrator, reason, now)
	return err
}

// SweepArtifactGarbage expires stale previews and drafts and deletes unreferenced blobs
// older than graceBefore, returning the deleted SHA-256 hashes for disk removal.
func (d *DB) SweepArtifactGarbage(ctx context.Context, now, graceBefore time.Time) ([]string, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var deleted []string
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM published_artifact_previews WHERE expires_at <= $1`, now); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE published_artifact_drafts SET status = 'expired', updated_at = $1
			WHERE status = 'pending' AND expires_at <= $1`, now); err != nil {
			return err
		}
		if err := sweepArtifactOwnerSessions(ctx, tx, now); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `DELETE FROM published_artifact_blobs b
			WHERE b.last_referenced_at < $1
			  AND NOT EXISTS (
				SELECT 1 FROM published_artifact_versions v,
				  jsonb_array_elements(v.manifest_json) AS elem
				WHERE elem->>'sha256' = b.sha256
			  )
			  AND NOT EXISTS (
				SELECT 1 FROM published_artifact_drafts d,
				  jsonb_array_elements(d.manifest_json) AS elem
				WHERE d.status = 'pending' AND d.expires_at > $2
				  AND elem->>'sha256' = b.sha256
			  )
			RETURNING b.sha256`, graceBefore, now)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var h string
			if err := rows.Scan(&h); err != nil {
				return err
			}
			deleted = append(deleted, h)
		}
		return rows.Err()
	})
	return deleted, err
}
