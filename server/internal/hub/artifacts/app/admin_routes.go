package artifactapp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/db"
)

// maxAdminReasonRunes is how many characters an administrator's reason for a pause, takedown or deletion may have
// (docs/server/web-publishing.md).
const maxAdminReasonRunes = 500

// AdminDeps binds the administrator artifact routes to the Hub's admin session, settings and notification adapters.
// AdminSession returns the signed-in administrator session and has already written the error response when ok is
// false. LoadPause and StorePause are no-ops returning nil when the hub has no settings database.
type AdminDeps = adminDeps

type adminDeps struct {
	MemberRefuses func(w http.ResponseWriter) bool
	AdminSession  func(w http.ResponseWriter, r *http.Request) (*db.AdminSession, bool)
	Err           func(w http.ResponseWriter, r *http.Request, status int, code, key string)
	// ReasonRequired writes the localized "a reason is required" error with code reason_required.
	ReasonRequired func(w http.ResponseWriter, r *http.Request)
	// DeleteReasonRequired writes the permanent-delete reason error with code reason_required.
	DeleteReasonRequired func(w http.ResponseWriter, r *http.Request)

	ArtifactStore func() (*db.DB, bool)
	HubID         func() string
	LoadPause     func(ctx context.Context, dst *pauseSetting) error
	StorePause    func(ctx context.Context, value pauseSetting) error
	Paused        func() bool
	SetPaused     func(paused bool)
	// OwnerLabels maps owner subjects to their display labels; it is empty when owner auth is unavailable or the hub
	// has no id.
	OwnerLabels func(ctx context.Context) map[string]string

	Origin           func() string
	Config           func() (mode, defaultNetwork string)
	Limits           func() Limits
	WriteMutationErr func(w http.ResponseWriter, r *http.Request, err error)
	ClearViews       func(artifactID string)
	DraftSettled     func(draft db.PublishedArtifactDraft, status, artifactID string, version int, autoUpdate bool, url string, expiresAt *time.Time)
	// NotifyDeleted performs the Hub-root push and websocket fan-out and reports the notified credential count.
	NotifyDeleted func(ctx context.Context, store *db.DB, ownerSubject, artifactID, title, reason string) int
}

// PauseSetting is the global publishing pause record persisted in the hub settings table. The Hub root aliases it
// for pause loading.
type PauseSetting = pauseSetting

type pauseSetting struct {
	Paused    bool      `json:"paused"`
	Reason    string    `json:"reason,omitempty"`
	UpdatedAt time.Time `json:"updated_at,omitempty"`
	By        string    `json:"by,omitempty"`
}

// adminArtifactDTO intentionally omits url, token, token_hash, and token_sealed:
// Hub administrators can manage availability without ever seeing published links.
type adminArtifactDTO struct {
	ArtifactID        string     `json:"artifact_id"`
	OwnerSubject      string     `json:"owner_subject"`
	OwnerLabel        string     `json:"owner_label,omitempty"`
	Title             string     `json:"title"`
	Status            string     `json:"status"`
	Expired           bool       `json:"expired"`
	CurrentVersion    int        `json:"current_version"`
	Revision          int64      `json:"revision"`
	NetworkLevel      string     `json:"network_level"`
	AllowDownloads    bool       `json:"allow_downloads"`
	TotalBytes        int64      `json:"total_bytes"`
	FileCount         int        `json:"file_count"`
	AutoUpdateEnabled bool       `json:"auto_update_enabled"`
	ViewCount         int64      `json:"view_count"`
	LastViewedAt      *time.Time `json:"last_viewed_at,omitempty"`
	ExpiresAt         *time.Time `json:"expires_at,omitempty"`
	RevokedAt         *time.Time `json:"revoked_at,omitempty"`
	RevokedByKind     string     `json:"revoked_by_kind,omitempty"`
	RevokedReason     string     `json:"revoked_reason,omitempty"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
	// The page's stored data in total (#26565); administrators never see its keys or values.
	StateBytes    int64 `json:"state_bytes"`
	StateKeyCount int   `json:"state_key_count"`
}

type adminArtifactsListResponse struct {
	Enabled        bool               `json:"enabled"`
	PublicOrigin   string             `json:"public_origin"`
	Mode           string             `json:"mode"`
	DefaultNetwork string             `json:"default_network"`
	Paused         bool               `json:"paused"`
	PauseReason    string             `json:"pause_reason"`
	PauseUpdatedAt *time.Time         `json:"pause_updated_at"`
	StorageBytes   int64              `json:"storage_bytes"`
	BlobCount      int64              `json:"blob_count"`
	StateBytes     int64              `json:"state_bytes"`
	StateKeyCount  int64              `json:"state_key_count"`
	Limits         Limits             `json:"limits"`
	Artifacts      []adminArtifactDTO `json:"artifacts"`
}

type adminArtifactsPauseResponse struct {
	Paused         bool      `json:"paused"`
	PauseReason    string    `json:"pause_reason"`
	PauseUpdatedAt time.Time `json:"pause_updated_at"`
}

type adminArtifactRevokeResponse struct {
	ArtifactID string `json:"artifact_id"`
	Status     string `json:"status"`
	Revision   int64  `json:"revision"`
	Reason     string `json:"reason"`
}

type adminArtifactPermanentDeleteResponse struct {
	ArtifactID          string `json:"artifact_id"`
	Deleted             bool   `json:"deleted"`
	Reason              string `json:"reason"`
	AuditID             string `json:"audit_id"`
	NotifiedCredentials int    `json:"notified_credentials"`
}

type adminRoutes struct {
	d AdminDeps
}

// RegisterAdminRoutes mounts the signed-in administrator artifact routes on the admin mux. The mux itself already
// enforces admin scope, password session, CSRF, member-hub refusal and JSON route-error fallback; the handlers keep
// their own member/session checks because the root's white-box tests call them directly.
func RegisterAdminRoutes(mux *http.ServeMux, d AdminDeps) {
	h := &adminRoutes{d: d}
	mux.HandleFunc("GET /api/v1/admin/artifacts", h.listArtifacts)
	mux.HandleFunc("PUT /api/v1/admin/artifacts/pause", h.setArtifactsPause)
	mux.HandleFunc("POST /api/v1/admin/artifacts/{id}/revoke", h.revokeArtifact)
	mux.HandleFunc("POST /api/v1/admin/artifacts/{id}/permanent-delete", h.permanentDeleteArtifact)
}

// AdminListArtifacts serves GET /api/v1/admin/artifacts with the supplied Hub adapters. The root keeps a thin
// forwarder for its white-box test that calls the handler without a mux.
func AdminListArtifacts(w http.ResponseWriter, r *http.Request, d AdminDeps) {
	(&adminRoutes{d: d}).listArtifacts(w, r)
}

// AdminPermanentDeleteArtifact serves POST /api/v1/admin/artifacts/{id}/permanent-delete. The root keeps a thin
// forwarder for its white-box test that calls the handler without a mux.
func AdminPermanentDeleteArtifact(w http.ResponseWriter, r *http.Request, d AdminDeps) {
	(&adminRoutes{d: d}).permanentDeleteArtifact(w, r)
}

func (h *adminRoutes) listArtifacts(w http.ResponseWriter, r *http.Request) {
	if h.d.MemberRefuses(w) {
		return
	}
	if _, ok := h.d.AdminSession(w, r); !ok {
		return
	}
	s, ok := h.d.ArtifactStore()
	if !ok {
		h.d.Err(w, r, http.StatusServiceUnavailable, "unavailable", "artifacts.unavailable")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	rows, err := s.AdminListArtifacts(ctx, h.d.HubID(), 500)
	if err != nil {
		h.d.Err(w, r, http.StatusInternalServerError, "unavailable", "artifacts.unavailable")
		return
	}
	storageBytes, blobCount, _ := s.ArtifactBlobStorageStats(ctx)
	stateBytes, stateKeys, _ := s.ArtifactStateHubTotals(ctx)

	labelBySub := h.d.OwnerLabels(ctx)

	var pauseState pauseSetting
	_ = h.d.LoadPause(ctx, &pauseState)
	pauseState.Paused = h.d.Paused()

	now := time.Now().UTC()
	out := make([]adminArtifactDTO, 0, len(rows))
	for _, row := range rows {
		expired := row.Status == "active" && row.ExpiresAt != nil && !row.ExpiresAt.After(now)
		out = append(out, adminArtifactDTO{
			ArtifactID:        row.ArtifactID,
			OwnerSubject:      row.OwnerSubject,
			OwnerLabel:        labelBySub[row.OwnerSubject],
			Title:             row.Title,
			Status:            row.Status,
			Expired:           expired,
			CurrentVersion:    row.CurrentVersion,
			Revision:          row.Revision,
			NetworkLevel:      row.NetworkLevel,
			AllowDownloads:    row.AllowDownloads,
			TotalBytes:        row.TotalBytes,
			FileCount:         row.FileCount,
			AutoUpdateEnabled: row.AutoUpdateEnabled,
			ViewCount:         row.ViewCount,
			LastViewedAt:      row.LastViewedAt,
			ExpiresAt:         row.ExpiresAt,
			RevokedAt:         row.RevokedAt,
			RevokedByKind:     row.RevokedByKind,
			RevokedReason:     row.RevokedReason,
			CreatedAt:         row.CreatedAt,
			UpdatedAt:         row.UpdatedAt,
			StateBytes:        row.StateBytes,
			StateKeyCount:     row.StateKeys,
		})
	}

	origin := h.d.Origin()
	mode, defNet := h.d.Config()
	var pauseUpdatedAt *time.Time
	if !pauseState.UpdatedAt.IsZero() {
		t := pauseState.UpdatedAt
		pauseUpdatedAt = &t
	}
	apierr.WriteJSON(w, adminArtifactsListResponse{
		Enabled:        origin != "",
		PublicOrigin:   origin,
		Mode:           mode,
		DefaultNetwork: defNet,
		Paused:         pauseState.Paused,
		PauseReason:    pauseState.Reason,
		PauseUpdatedAt: pauseUpdatedAt,
		StorageBytes:   storageBytes,
		BlobCount:      blobCount,
		StateBytes:     stateBytes,
		StateKeyCount:  stateKeys,
		Limits:         h.d.Limits(),
		Artifacts:      out,
	})
}

func (h *adminRoutes) setArtifactsPause(w http.ResponseWriter, r *http.Request) {
	if h.d.MemberRefuses(w) {
		return
	}
	sess, ok := h.d.AdminSession(w, r)
	if !ok {
		return
	}
	var in struct {
		Paused bool   `json:"paused"`
		Reason string `json:"reason"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&in); err != nil {
		h.d.Err(w, r, http.StatusBadRequest, "invalid_request", "artifacts.invalid_request")
		return
	}
	reason := strings.TrimSpace(in.Reason)
	if utf8.RuneCountInString(reason) > maxAdminReasonRunes {
		h.d.Err(w, r, http.StatusBadRequest, "invalid_request", "artifacts.invalid_request")
		return
	}
	now := time.Now().UTC()
	st := pauseSetting{
		Paused:    in.Paused,
		Reason:    reason,
		UpdatedAt: now,
		By:        sess.IDHash,
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if err := h.d.StorePause(ctx, st); err != nil {
		h.d.Err(w, r, http.StatusInternalServerError, "unavailable", "artifacts.unavailable")
		return
	}
	h.d.SetPaused(in.Paused)
	if s, ok := h.d.ArtifactStore(); ok {
		action := "global_resume"
		if in.Paused {
			action = "global_pause"
		}
		_ = s.RecordArtifactAdminAudit(ctx, h.d.HubID(), "", action, sess.IDHash, reason, now)
	}
	apierr.WriteJSON(w, adminArtifactsPauseResponse{
		Paused:         in.Paused,
		PauseReason:    reason,
		PauseUpdatedAt: now,
	})
}

func (h *adminRoutes) revokeArtifact(w http.ResponseWriter, r *http.Request) {
	if h.d.MemberRefuses(w) {
		return
	}
	sess, ok := h.d.AdminSession(w, r)
	if !ok {
		return
	}
	var in struct {
		Reason string `json:"reason"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&in); err != nil {
		h.d.Err(w, r, http.StatusBadRequest, "invalid_request", "artifacts.invalid_request")
		return
	}
	reason := strings.TrimSpace(in.Reason)
	if reason == "" || utf8.RuneCountInString(reason) > maxAdminReasonRunes {
		h.d.ReasonRequired(w, r)
		return
	}
	s, ok := h.d.ArtifactStore()
	if !ok {
		h.d.Err(w, r, http.StatusServiceUnavailable, "unavailable", "artifacts.unavailable")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	artID := r.PathValue("id")
	rev, err := s.AdminRevokeArtifactWithRevision(ctx, h.d.HubID(), artID, sess.IDHash, reason, time.Now().UTC())
	if errors.Is(err, db.ErrArtifactNotFound) {
		h.d.Err(w, r, http.StatusNotFound, "not_found", "artifacts.not_found")
		return
	}
	if err != nil {
		h.d.Err(w, r, http.StatusInternalServerError, "unavailable", "artifacts.unavailable")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	apierr.WriteJSON(w, adminArtifactRevokeResponse{
		ArtifactID: artID,
		Status:     "revoked",
		Revision:   rev,
		Reason:     reason,
	})
}

func (h *adminRoutes) permanentDeleteArtifact(w http.ResponseWriter, r *http.Request) {
	if h.d.MemberRefuses(w) {
		return
	}
	sess, ok := h.d.AdminSession(w, r)
	if !ok {
		return
	}
	var in struct {
		ExpectedRevision int64  `json:"expected_revision"`
		Reason           string `json:"reason"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&in); err != nil || in.ExpectedRevision <= 0 {
		h.d.Err(w, r, http.StatusBadRequest, "invalid_request", "artifacts.invalid_request")
		return
	}
	reason := strings.TrimSpace(in.Reason)
	if reason == "" || utf8.RuneCountInString(reason) > maxAdminReasonRunes {
		h.d.DeleteReasonRequired(w, r)
		return
	}
	s, ok := h.d.ArtifactStore()
	if !ok {
		h.d.Err(w, r, http.StatusServiceUnavailable, "unavailable", "artifacts.unavailable")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	artID := r.PathValue("id")
	res, err := s.AdminPermanentDeleteArtifact(ctx, h.d.HubID(), artID, in.ExpectedRevision, sess.IDHash, reason, time.Now().UTC())
	if err != nil {
		h.d.WriteMutationErr(w, r, err)
		return
	}
	h.d.ClearViews(res.ArtifactID)
	for _, draft := range res.RevokedDrafts {
		h.d.DraftSettled(draft, "withdrawn", "", 0, false, "", nil)
	}
	notified := h.d.NotifyDeleted(ctx, s, res.OwnerSubject, res.ArtifactID, res.Title, reason)
	w.Header().Set("Cache-Control", "no-store")
	apierr.WriteJSON(w, adminArtifactPermanentDeleteResponse{
		ArtifactID:          res.ArtifactID,
		Deleted:             true,
		Reason:              reason,
		AuditID:             strconv.FormatInt(res.AuditID, 10),
		NotifiedCredentials: notified,
	})
}
