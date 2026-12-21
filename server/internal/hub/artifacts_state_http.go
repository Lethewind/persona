package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/artifactrules"
)

// The owner's API for page sign-in and page data (#26565; docs/server/web-publishing.md "Owner API"). Like every
// owner artifact endpoint it admits only a live interactive owner device (admitArtifactHumanOwner), runs on the
// center, and is forwarded there from an entry hub (isArtifactAPIRoute).

func (h *Hub) artifactStateRoutes(api *http.ServeMux) {
	api.HandleFunc("POST /api/v1/artifacts/owner-session", h.mintArtifactOwnerSession)
	api.HandleFunc("POST /api/v1/artifacts/owner-sessions/revoke-all", h.revokeAllArtifactOwnerSessions)
	api.HandleFunc("GET /api/v1/artifacts/{id}/state", h.listArtifactStateForOwner)
	api.HandleFunc("DELETE /api/v1/artifacts/{id}/state", h.clearArtifactStateForOwner)
	api.HandleFunc("GET /api/v1/artifacts/{id}/state/item", h.getArtifactStateItemForOwner)
	api.HandleFunc("DELETE /api/v1/artifacts/{id}/state/item", h.deleteArtifactStateItemForOwner)
	api.HandleFunc("GET /api/v1/artifacts/{id}/state/export", h.exportArtifactStateForOwner)
}

type artifactOwnerSessionResponse struct {
	PublicURL      string    `json:"public_url"`
	ClaimURL       string    `json:"claim_url"`
	ClaimExpiresAt time.Time `json:"claim_expires_at"`
}

// mintArtifactOwnerSession signs a browser in as the owner of the owner's online page: {"artifact_id"} when the owner
// opens a page from Persona, {"return_to": "/s/<token>/…"} when a page's sign-in sent them here. It answers a
// one-time claim link on the publishing origin, valid for 60 seconds; opening it sets the owner cookie.
func (h *Hub) mintArtifactOwnerSession(w http.ResponseWriter, r *http.Request) {
	caller, s, ok := h.admitArtifactHumanOrWriteErr(w, r)
	if !ok {
		return
	}
	var in struct {
		ArtifactID string `json:"artifact_id"`
		ReturnTo   string `json:"return_to"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&in); err != nil || (in.ArtifactID == "") == (in.ReturnTo == "") {
		h.artifactErr(w, r, http.StatusBadRequest, "invalid_request", "artifacts.invalid_request")
		return
	}
	origin := h.artifactsOrigin()
	if origin == "" {
		h.artifactErr(w, r, http.StatusConflict, "disabled", "artifacts.disabled")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	now := time.Now().UTC()
	var token, returnTo string
	if in.ArtifactID != "" {
		art, err := s.GetArtifactForOwner(ctx, caller.Issuer, caller.OwnerSubject, in.ArtifactID)
		if errors.Is(err, db.ErrArtifactNotFound) {
			h.artifactErr(w, r, http.StatusNotFound, "not_found", "artifacts.not_found")
			return
		}
		if err != nil {
			h.artifactErr(w, r, http.StatusServiceUnavailable, "unavailable", "artifacts.unavailable")
			return
		}
		if !artifactrules.Online(art, now) {
			h.artifactErr(w, r, http.StatusConflict, "not_active", "artifacts.not_active")
			return
		}
		if token, err = h.openArtifactLinkToken(art.TokenSealed); err != nil {
			h.artifactErr(w, r, http.StatusConflict, "link_key_unavailable", "artifacts.link_key_unavailable")
			return
		}
		returnTo = "/s/" + token + "/"
	} else {
		rest, ok := strings.CutPrefix(in.ReturnTo, "/s/")
		token, _, _ = strings.Cut(rest, "/")
		if !ok || !artifactrules.WellFormedToken(token) || !strings.HasPrefix(rest, token+"/") {
			h.artifactErr(w, r, http.StatusNotFound, "not_found", "artifacts.not_found")
			return
		}
		art, err := s.GetArtifactByTokenHash(ctx, hashToken(token))
		if err != nil && !errors.Is(err, db.ErrArtifactNotFound) {
			h.artifactErr(w, r, http.StatusServiceUnavailable, "unavailable", "artifacts.unavailable")
			return
		}
		if err != nil || art.Issuer != caller.Issuer || art.OwnerSubject != caller.OwnerSubject || !artifactrules.Online(art, now) {
			h.artifactErr(w, r, http.StatusNotFound, "not_found", "artifacts.not_found")
			return
		}
		returnTo = artifactrules.ReturnTo(in.ReturnTo, token)
	}
	code, codeHash, err := newArtifactToken()
	if err != nil {
		h.artifactErr(w, r, http.StatusServiceUnavailable, "unavailable", "artifacts.unavailable")
		return
	}
	expires := now.Add(artifactOwnerClaimTTL)
	if err := s.CreateArtifactOwnerClaim(ctx, db.ArtifactOwnerClaim{
		SessionID:      "aos_" + randomHex(16),
		Issuer:         caller.Issuer,
		OwnerSubject:   caller.OwnerSubject,
		CredentialID:   caller.CredentialID,
		ClaimCodeHash:  codeHash,
		ClaimExpiresAt: expires,
		ReturnTo:       returnTo,
		CreatedAt:      now,
	}); err != nil {
		h.artifactErr(w, r, http.StatusServiceUnavailable, "unavailable", "artifacts.unavailable")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, artifactOwnerSessionResponse{
		PublicURL:      h.artifactPublicURL(token),
		ClaimURL:       origin + "/s/" + token + "/__persona/claim?c=" + url.QueryEscape(code),
		ClaimExpiresAt: expires,
	})
}

// revokeAllArtifactOwnerSessions signs every browser out of the owner's pages at once.
func (h *Hub) revokeAllArtifactOwnerSessions(w http.ResponseWriter, r *http.Request) {
	caller, s, ok := h.admitArtifactHumanOrWriteErr(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	n, err := s.RevokeAllArtifactOwnerSessions(ctx, caller.Issuer, caller.OwnerSubject, time.Now().UTC())
	if err != nil {
		h.artifactErr(w, r, http.StatusServiceUnavailable, "unavailable", "artifacts.unavailable")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, map[string]int64{"revoked": n})
}

func (h *Hub) writeArtifactOwnerStateErr(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, db.ErrArtifactNotFound):
		h.artifactErr(w, r, http.StatusNotFound, "not_found", "artifacts.not_found")
	case errors.Is(err, db.ErrArtifactStateConflict):
		h.artifactErr(w, r, http.StatusConflict, "revision_conflict", "artifacts.revision_conflict")
	case errors.Is(err, db.ErrArtifactStateInvalidKey), errors.Is(err, db.ErrArtifactStateInvalidScope):
		h.artifactErr(w, r, http.StatusBadRequest, "invalid_request", "artifacts.invalid_request")
	default:
		h.artifactErr(w, r, http.StatusServiceUnavailable, "unavailable", "artifacts.unavailable")
	}
}

// artifactStateScopeParam is a one-line forwarder to artifactrules.ParseStateScope.
func artifactStateScopeParam(q url.Values, allowAll bool) (string, bool) {
	return artifactrules.ParseStateScope(q, allowAll)
}

type artifactStateUsageDTO struct {
	MineBytes        int64 `json:"mine_bytes"`
	MineKeys         int   `json:"mine_keys"`
	PublicReadBytes  int64 `json:"public_read_bytes"`
	PublicReadKeys   int   `json:"public_read_keys"`
	GuestAppendBytes int64 `json:"guest_append_bytes"`
	GuestAppendKeys  int   `json:"guest_append_keys"`
}

func artifactStateUsageOf(u db.ArtifactStateUsage) artifactStateUsageDTO {
	return artifactStateUsageDTO{MineBytes: u.MineBytes, MineKeys: u.MineKeys, PublicReadBytes: u.PublicReadBytes,
		PublicReadKeys: u.PublicReadKeys, GuestAppendBytes: u.GuestAppendBytes, GuestAppendKeys: u.GuestAppendKeys}
}

type artifactStateLimitsDTO struct {
	MaxValueBytes int   `json:"max_value_bytes"`
	MaxPageBytes  int64 `json:"max_page_bytes"`
	MaxPageKeys   int   `json:"max_page_keys"`
	MaxOwnerBytes int64 `json:"max_owner_bytes"`
}

type artifactOwnerStateListResponse struct {
	artifactStateListDTO
	Usage      artifactStateUsageDTO  `json:"usage"`
	OwnerBytes int64                  `json:"owner_bytes"`
	Limits     artifactStateLimitsDTO `json:"limits"`
	Locked     bool                   `json:"locked"`
}

// listArtifactStateForOwner pages through one scope of a page's data for the owner's data panel, for pages online,
// expired or taken offline alike, with the page's usage, the owner's total and the limits.
func (h *Hub) listArtifactStateForOwner(w http.ResponseWriter, r *http.Request) {
	caller, s, ok := h.admitArtifactHumanOrWriteErr(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	if q.Get("scope") == "" {
		q.Set("scope", db.ArtifactStateMine)
	}
	scope, okScope := artifactStateScopeParam(q, false)
	opts, okList := artifactrules.ParseStateList(q)
	if !okScope || !okList {
		h.artifactErr(w, r, http.StatusBadRequest, "invalid_request", "artifacts.invalid_request")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	id := r.PathValue("id")
	art, err := s.GetArtifactForOwner(ctx, caller.Issuer, caller.OwnerSubject, id)
	if err != nil {
		h.writeArtifactOwnerStateErr(w, r, err)
		return
	}
	page, err := s.ListArtifactState(ctx, caller.Issuer, caller.OwnerSubject, id, scope, opts)
	if err != nil {
		h.writeArtifactOwnerStateErr(w, r, err)
		return
	}
	usage, err := s.ArtifactStateUsageFor(ctx, caller.Issuer, caller.OwnerSubject, id)
	if err != nil {
		h.writeArtifactOwnerStateErr(w, r, err)
		return
	}
	ownerBytes, _, err := s.ArtifactStateTotals(ctx, caller.Issuer, caller.OwnerSubject)
	if err != nil {
		h.writeArtifactOwnerStateErr(w, r, err)
		return
	}
	limits := h.artifactStateLimits()
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, artifactOwnerStateListResponse{
		artifactStateListDTO: artifactrules.StateListOf(page, true),
		Usage:                artifactStateUsageOf(usage),
		OwnerBytes:           ownerBytes,
		Limits:               artifactStateLimitsDTO{MaxValueBytes: limits.MaxValueBytes, MaxPageBytes: limits.MaxPageBytes, MaxPageKeys: limits.MaxPageKeys, MaxOwnerBytes: limits.MaxOwnerBytes},
		Locked:               art.OwnerStateLocked,
	})
}

func (h *Hub) getArtifactStateItemForOwner(w http.ResponseWriter, r *http.Request) {
	caller, s, ok := h.admitArtifactHumanOrWriteErr(w, r)
	if !ok {
		return
	}
	scope, okScope := artifactStateScopeParam(r.URL.Query(), false)
	key, okKey := artifactrules.StateKeyParam(r)
	if !okScope || !okKey {
		h.artifactErr(w, r, http.StatusBadRequest, "invalid_request", "artifacts.invalid_request")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	it, found, err := s.GetArtifactState(ctx, caller.Issuer, caller.OwnerSubject, r.PathValue("id"), scope, key)
	if err != nil {
		h.writeArtifactOwnerStateErr(w, r, err)
		return
	}
	if !found {
		h.artifactErr(w, r, http.StatusNotFound, "not_found", "artifacts.not_found")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, map[string]artifactStateItemDTO{"item": artifactrules.StateItemOf(it, true)})
}

// deleteArtifactStateItemForOwner deletes one key from the data panel; the read-only lock does not stop the owner.
func (h *Hub) deleteArtifactStateItemForOwner(w http.ResponseWriter, r *http.Request) {
	caller, s, ok := h.admitArtifactHumanOrWriteErr(w, r)
	if !ok {
		return
	}
	scope, okScope := artifactStateScopeParam(r.URL.Query(), false)
	key, okKey := artifactrules.StateKeyParam(r)
	ifMatch, okMatch := artifactrules.ParseIfMatch(r)
	if !okScope || !okKey || !okMatch {
		h.artifactErr(w, r, http.StatusBadRequest, "invalid_request", "artifacts.invalid_request")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	deleted, err := s.DeleteArtifactState(ctx, caller.Issuer, caller.OwnerSubject, r.PathValue("id"), db.ArtifactStateDelete{
		Scope: scope, Key: key, IfMatch: ifMatch, By: db.ArtifactStateByOwnerApp, Now: time.Now().UTC(),
	})
	if err != nil {
		h.writeArtifactOwnerStateErr(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, map[string]bool{"deleted": deleted})
}

// clearArtifactStateForOwner deletes a page's data in one scope (?scope=mine|public-read|guest-append) or all (?scope=all).
func (h *Hub) clearArtifactStateForOwner(w http.ResponseWriter, r *http.Request) {
	caller, s, ok := h.admitArtifactHumanOrWriteErr(w, r)
	if !ok {
		return
	}
	scope, okScope := artifactStateScopeParam(r.URL.Query(), true)
	if !okScope {
		h.artifactErr(w, r, http.StatusBadRequest, "invalid_request", "artifacts.invalid_request")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	n, err := s.ClearArtifactState(ctx, caller.Issuer, caller.OwnerSubject, r.PathValue("id"), scope, time.Now().UTC())
	if err != nil {
		h.writeArtifactOwnerStateErr(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, map[string]int{"deleted": n})
}

// artifactStateExportFormat names the export file's format.
const artifactStateExportFormat = "persona.artifact.state.v1"

type artifactStateExportEntry struct {
	Value     json.RawMessage `json:"value"`
	Rev       int64           `json:"rev"`
	UpdatedAt time.Time       `json:"updated_at"`
	UpdatedBy string          `json:"updated_by"`
}

type artifactStateExport struct {
	Format     string                                         `json:"format"`
	ArtifactID string                                         `json:"artifact_id"`
	Title      string                                         `json:"title"`
	Version    int                                            `json:"version"`
	ExportedAt time.Time                                      `json:"exported_at"`
	Scopes     map[string]map[string]artifactStateExportEntry `json:"scopes"`
}

// exportArtifactStateForOwner downloads a page's data as JSON (?scope=all|mine|public-read|guest-append): the page's title and
// version and the values by scope, never its link, cookies or tokens.
func (h *Hub) exportArtifactStateForOwner(w http.ResponseWriter, r *http.Request) {
	caller, s, ok := h.admitArtifactHumanOrWriteErr(w, r)
	if !ok {
		return
	}
	scope, okScope := artifactStateScopeParam(r.URL.Query(), true)
	if !okScope {
		h.artifactErr(w, r, http.StatusBadRequest, "invalid_request", "artifacts.invalid_request")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	id := r.PathValue("id")
	art, err := s.GetArtifactForOwner(ctx, caller.Issuer, caller.OwnerSubject, id)
	if err != nil {
		h.writeArtifactOwnerStateErr(w, r, err)
		return
	}
	items, err := s.ExportArtifactState(ctx, caller.Issuer, caller.OwnerSubject, id, scope)
	if err != nil {
		h.writeArtifactOwnerStateErr(w, r, err)
		return
	}
	out := artifactStateExport{
		Format: artifactStateExportFormat, ArtifactID: art.ArtifactID, Title: art.Title, Version: art.CurrentVersion,
		ExportedAt: time.Now().UTC(), Scopes: map[string]map[string]artifactStateExportEntry{},
	}
	for _, sc := range []string{db.ArtifactStateMine, db.ArtifactStatePublicRead, db.ArtifactStateGuestAppend} {
		if scope == "" || scope == sc {
			out.Scopes[sc] = map[string]artifactStateExportEntry{}
		}
	}
	for _, it := range items {
		out.Scopes[it.Scope][it.Key] = artifactStateExportEntry{Value: it.Value, Rev: it.Revision, UpdatedAt: it.UpdatedAt.UTC(), UpdatedBy: it.UpdatedBy}
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", `attachment; filename="page-data-`+art.ArtifactID+`.json"`)
	writeJSON(w, out)
}

// withArtifactStateUsage fills a page's stored-data totals into its DTO (zero when they cannot be read).
func (h *Hub) withArtifactStateUsage(ctx context.Context, s *db.DB, a db.PublishedArtifact, dto artifactDTO) artifactDTO {
	if u, err := s.ArtifactStateUsageFor(ctx, a.Issuer, a.OwnerSubject, a.ArtifactID); err == nil {
		dto.StateBytes, dto.StateKeyCount = u.TotalBytes(), u.TotalKeys()
	}
	return dto
}
