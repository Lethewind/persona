package hub

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/artifactrules"
)

// The guest-append scope of page storage (#27556; docs/server/web-publishing.md "Guest entries"). It is off for every
// page until the owner turns it on, through web_publish (turning it on goes through the owner's confirmation card, like
// a public-read write) or by confirming that card. While it is on, anyone with the page's link adds entries
//
//	POST /s/<token>/__state/guest-append/append   body {"value":<JSON>,"prefix":"<optional key prefix>"}
//
// under keys the hub chooses (time-ordered, never reused), so nobody edits or deletes another entry; everyone lists and
// reads them; the owner deletes them. The center enforces every cap: a rate limit per client address per page, the
// entry's size, and the page's entry count and bytes. Entries are opaque JSON the hub never renders.

func init() {
	handleTypedBus(assistantwire.MethodArtifactsGuestAppendSet, "artifacts guest append set: ", (*Hub).busArtifactsGuestAppendSet)
}

// artifactGuestAppendLimits are the caps of the guest-append scope: its own per-entry, per-page entry and byte caps,
// plus the owner's and hub's totals on a published page, or the preview's caps on a preview's temporary data.
func (h *Hub) artifactGuestAppendLimits(preview bool) db.ArtifactStateLimits {
	out := db.ArtifactStateLimits{
		MaxValueBytes: artifactGuestAppendMaxValue,
		MaxPageBytes:  artifactGuestAppendMaxBytes,
		MaxPageKeys:   artifactGuestAppendMaxKeys,
	}
	if preview {
		pl := h.artifactPreviewStateLimits()
		out.MaxPageBytes = min(out.MaxPageBytes, pl.MaxPageBytes)
		out.MaxPageKeys = min(out.MaxPageKeys, pl.MaxPageKeys)
		return out
	}
	sl := h.artifactStateLimits()
	out.MaxOwnerBytes, out.MaxHubBytes = sl.MaxOwnerBytes, sl.MaxHubBytes
	return out
}

func artifactGuestAppendWireLimits() assistantwire.ArtifactGuestAppendLimits {
	return artifactrules.GuestAppendWireLimits()
}

// serveArtifactStateAppend adds one guest-append entry for anyone who reached the page (visitor, owner or previewer).
// The per-address-per-page rate limit is spent first, so a refused append costs as much as an accepted one.
func (h *Hub) serveArtifactStateAppend(ctx context.Context, w http.ResponseWriter, r *http.Request, s *db.DB, caller artifactrules.Caller, now time.Time) {
	page := caller.Art().ArtifactID
	if caller.Mode() == artifactrules.ModePreview {
		page = "preview:" + caller.PreviewHash()
	}
	if wait, ok := h.artifacts.state.Take(now, artifactrules.NewRateKey("append:"+shareSourceKey(r.RemoteAddr)+":"+page, artifactrules.RateGuestAppend)); !ok {
		h.artifactStateRateLimited(w, r, wait)
		return
	}
	if !caller.CanAppend() {
		code := "GUEST_APPEND_DISABLED"
		if caller.Art().OwnerStateLocked {
			code = "STATE_LOCKED"
		}
		h.artifactStateErr(w, r, http.StatusForbidden, code, nil)
		return
	}
	tooLarge := map[string]any{"max_value_bytes": artifactGuestAppendMaxValue}
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		h.artifactStateErr(w, r, http.StatusBadRequest, "INVALID_VALUE", nil)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, artifactGuestAppendMaxBody))
	if err != nil {
		var big *http.MaxBytesError
		if errors.As(err, &big) {
			h.artifactStateErr(w, r, http.StatusRequestEntityTooLarge, "VALUE_TOO_LARGE", tooLarge)
			return
		}
		h.artifactStateErr(w, r, http.StatusBadRequest, "INVALID_VALUE", nil)
		return
	}
	var in struct {
		Value  json.RawMessage `json:"value"`
		Prefix string          `json:"prefix"`
	}
	if err := json.Unmarshal(raw, &in); err != nil || in.Value == nil {
		h.artifactStateErr(w, r, http.StatusBadRequest, "INVALID_VALUE", nil)
		return
	}
	add := db.ArtifactStateAppend{Value: in.Value, By: db.ArtifactStateByOwnerPage, Now: now}
	if caller.Mode() == artifactrules.ModeVisitor {
		add.By = db.ArtifactStateByGuest
	}
	var it db.ArtifactStateItem
	for attempt := 0; attempt < 2; attempt++ { // a fresh key collides with nothing; one retry covers the impossible
		if add.Key, err = db.NewArtifactGuestAppendKey(in.Prefix, now); err != nil {
			break
		}
		if caller.Mode() == artifactrules.ModePreview {
			add.Limits = h.artifactGuestAppendLimits(true)
			it, err = s.AppendArtifactPreviewState(ctx, caller.PreviewHash(), add)
		} else {
			add.Limits = h.artifactGuestAppendLimits(false)
			it, err = s.AppendArtifactState(ctx, caller.Art().Issuer, caller.Art().OwnerSubject, caller.Art().ArtifactID, add)
		}
		if !errors.Is(err, db.ErrArtifactStateConflict) {
			break
		}
	}
	switch {
	case errors.Is(err, db.ErrArtifactStateValueTooLarge):
		h.artifactStateErr(w, r, http.StatusRequestEntityTooLarge, "VALUE_TOO_LARGE", tooLarge)
	case err != nil:
		h.writeArtifactStateErr(w, r, err, true)
	default:
		w.Header().Set("ETag", `"1"`)
		artifactrules.WriteStateJSON(w, r, http.StatusCreated, artifactrules.StateItemOf(it, false))
	}
}

// --- The assistant's switch (web_publish action guest_append) ----------------------------------------------------------

func (h *Hub) busArtifactsGuestAppendSet(ctx context.Context, c *busConn, p assistantwire.ArtifactGuestAppendSetParams) (assistantwire.ArtifactGuestAppendSetResult, error) {
	if err := h.requireArtifactManagerBus(c); err != nil {
		return assistantwire.ArtifactGuestAppendSetResult{}, err
	}
	if h.isMember() {
		var out assistantwire.ArtifactGuestAppendSetResult
		if err := h.forwardArtifactBusRPC(ctx, c, assistantwire.MethodArtifactsGuestAppendSet.Name, p, &out); err != nil {
			return assistantwire.ArtifactGuestAppendSetResult{}, err
		}
		return out, nil
	}
	return h.handleArtifactsGuestAppendSet(ctx, artifactBusCaller{managerID: c.managerID()}, p)
}

// handleArtifactsGuestAppendSet turns a page's guest-append scope off at once (it only narrows who can write), or
// stages turning it on behind the owner's confirmation card: it widens who can write, so no model may decide it.
func (h *Hub) handleArtifactsGuestAppendSet(ctx context.Context, caller artifactBusCaller, p assistantwire.ArtifactGuestAppendSetParams) (assistantwire.ArtifactGuestAppendSetResult, error) {
	s, issuer, ownerSubject, art, err := h.authorizeArtifactStateCaller(ctx, caller, p.ArtifactStateCaller, p.ArtifactID, true)
	if err != nil {
		return assistantwire.ArtifactGuestAppendSetResult{}, err
	}
	now := time.Now().UTC()
	out := assistantwire.ArtifactGuestAppendSetResult{
		Status:        assistantwire.ArtifactStateStatusApplied,
		ArtifactID:    assistantwire.ArtifactID(art.ArtifactID),
		Enabled:       p.Enabled,
		ArtifactTitle: art.Title,
		Limits:        artifactGuestAppendWireLimits(),
	}
	if !p.Enabled || art.GuestAppendEnabled {
		if art.GuestAppendEnabled != p.Enabled {
			if _, err := s.SetArtifactGuestAppend(ctx, issuer, ownerSubject, art.ArtifactID, false, now); err != nil {
				return assistantwire.ArtifactGuestAppendSetResult{}, mapArtifactStateDBError(err)
			}
		}
		return out, nil
	}
	op, err := h.stagePendingArtifactStateOp(&pendingArtifactStateOp{
		PendingID:     "st_" + randomHex(12),
		Issuer:        issuer,
		OwnerSubject:  ownerSubject,
		SourceKind:    artifactrules.DefaultSourceKind(p.SourceKind),
		SourceManager: caller.storedManagerID(),
		SourceMachine: strings.TrimSpace(string(p.MachineID)),
		SourceSession: strings.TrimSpace(string(p.ConversationID)),
		ArtifactID:    art.ArtifactID,
		ArtifactTitle: art.Title,
		Op:            assistantwire.ArtifactStateOpEnableGuestAppend,
		Scope:         db.ArtifactStateGuestAppend,
		CreatedAt:     now,
		ExpiresAt:     now.Add(artifactStateConfirmTTL),
	}, now)
	if err != nil {
		return assistantwire.ArtifactGuestAppendSetResult{}, err
	}
	out.Status = assistantwire.ArtifactStateStatusPendingConfirmation
	out.PendingID = assistantwire.ArtifactStatePendingID(op.PendingID)
	out.ExpiresAt = op.ExpiresAt
	return out, nil
}

// errArtifactGuestAppendWrite is the bus answer to an assistant write into the guest-append scope: only visitors
// and the owner's page add entries there, and nobody edits one. The pure error lives in artifactrules.
func errArtifactGuestAppendWrite() error {
	return artifactrules.GuestAppendWriteError()
}
