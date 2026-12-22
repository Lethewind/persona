package reviewshares

import (
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/publicshare"
)

type reviewCommentCreateResponse struct {
	Comment db.ReviewComment `json:"comment"`
}

type reviewCommentUpdateResponse struct {
	Comment db.ReviewComment      `json:"comment"`
	Event   db.ReviewCommentEvent `json:"event"`
}

type createOwnerReviewCommentRequest struct {
	ParentID   *string `json:"parent_id"`
	SectionKey string  `json:"section_key"`
	Body       string  `json:"body"`
	AuthorName string  `json:"author_name"`
	Visibility string  `json:"visibility"`
}

func (owner Owner) Comment(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	snap, _, existingComments, err := owner.store.ReviewSnapshotByID(r.Context(), id)
	if errors.Is(err, db.ErrReviewNotFound) {
		apierr.WriteCode(w, http.StatusNotFound, "not_found", errors.New("review snapshot not found"))
		return
	}
	if err != nil {
		apierr.WriteCode(w, http.StatusInternalServerError, "internal", errors.New("failed to load review snapshot"))
		return
	}
	if snap.RevokedAt != nil {
		apierr.WriteCode(w, http.StatusGone, "revoked", errors.New("review snapshot has been revoked"))
		return
	}
	var req createOwnerReviewCommentRequest
	if err := decodeJSONBody(w, r, &req, 16<<10); err != nil {
		apierr.WriteCode(w, http.StatusBadRequest, "invalid_request", err)
		return
	}
	body := strings.TrimSpace(req.Body)
	if body == "" || utf8.RuneCountInString(body) > publicshare.MaxCommentLen || !utf8.ValidString(body) {
		apierr.WriteCode(w, http.StatusBadRequest, "invalid_comment", errors.New("comment must be 1..4000 characters"))
		return
	}
	visibility := strings.TrimSpace(req.Visibility)
	if visibility == "" {
		visibility = "public"
	}
	if visibility != "public" && visibility != "internal" {
		apierr.WriteCode(w, http.StatusBadRequest, "invalid_visibility", errors.New("visibility must be public or internal"))
		return
	}
	authorName := strings.TrimSpace(req.AuthorName)
	if authorName == "" {
		authorName = "Author"
	} else {
		validName, err := publicshare.ValidateDisplayName(authorName)
		if err != nil {
			apierr.WriteCode(w, http.StatusBadRequest, "invalid_display_name", err)
			return
		}
		authorName = validName
	}

	sectionKey := strings.TrimSpace(req.SectionKey)
	sectionLabel := ""
	var parentID *string
	if req.ParentID != nil && strings.TrimSpace(*req.ParentID) != "" {
		pid := strings.TrimSpace(*req.ParentID)
		var parent *db.ReviewComment
		for i := range existingComments {
			if existingComments[i].ID == pid {
				parent = &existingComments[i]
				break
			}
		}
		if parent == nil {
			apierr.WriteCode(w, http.StatusBadRequest, "invalid_parent", errors.New("parent comment not found"))
			return
		}
		parentID = &pid
		if sectionKey == "" {
			sectionKey = parent.SectionKey
		} else if !publicshare.ValidSectionKey(sectionKey) {
			apierr.WriteCode(w, http.StatusBadRequest, "invalid_section", errors.New("invalid section anchor"))
			return
		}
		sectionLabel = owner.host.SectionLabel(snap.Markdown, parent.SectionKey, parent.SectionLabel, parent.QuoteText)
	} else {
		if !publicshare.ValidSectionKey(sectionKey) {
			apierr.WriteCode(w, http.StatusBadRequest, "invalid_section", errors.New("invalid section anchor"))
			return
		}
		sectionLabel = owner.host.SectionLabel(snap.Markdown, sectionKey, "", "")
	}

	cid, err := publicshare.NewID()
	if err != nil {
		apierr.WriteCode(w, http.StatusInternalServerError, "internal", errors.New("failed to allocate comment id"))
		return
	}
	evID := ""
	if parentID != nil {
		evID, _ = publicshare.NewID()
	}
	created, err := owner.store.CreateReviewComment(r.Context(), db.ReviewComment{
		ID:           cid,
		SnapshotID:   snap.ID,
		ParentID:     parentID,
		SectionKey:   sectionKey,
		SectionLabel: sectionLabel,
		AuthorName:   authorName,
		AuthorRole:   "owner",
		Visibility:   visibility,
		Body:         body,
		EventID:      evID,
	})
	if errors.Is(err, db.ErrReviewCommentParent) {
		apierr.WriteCode(w, http.StatusBadRequest, "invalid_parent", errors.New("parent comment not found"))
		return
	}
	if err != nil {
		apierr.WriteCode(w, http.StatusInternalServerError, "internal", errors.New("failed to save owner comment"))
		return
	}
	w.WriteHeader(http.StatusCreated)
	apierr.WriteJSON(w, reviewCommentCreateResponse{Comment: created})
}

type patchReviewCommentResolutionRequest struct {
	ResolutionStatus     *string `json:"resolution_status"`
	ResolutionNote       *string `json:"resolution_note"`
	ResolvedBy           string  `json:"resolved_by"`
	ResolvedInSnapshotID *string `json:"resolved_in_snapshot_id"`
	HandoffSessionID     *string `json:"handoff_session_id"`
	ActorName            string  `json:"actor_name"`
}

func (owner Owner) Resolve(w http.ResponseWriter, r *http.Request) {
	snapshotID := r.PathValue("id")
	commentID := r.PathValue("comment_id")
	var req patchReviewCommentResolutionRequest
	if err := decodeJSONBody(w, r, &req, 16<<10); err != nil {
		apierr.WriteCode(w, http.StatusBadRequest, "invalid_request", err)
		return
	}
	var upd db.ReviewCommentResolutionUpdate
	if req.ResolutionStatus != nil {
		st := strings.TrimSpace(*req.ResolutionStatus)
		switch st {
		case "open", "in_progress", "resolved", "wontfix":
		default:
			apierr.WriteCode(w, http.StatusBadRequest, "invalid_status", errors.New("resolution_status must be open, in_progress, resolved, or wontfix"))
			return
		}
		upd.ResolutionStatus = &st
	}
	if req.ResolutionNote != nil {
		note := strings.TrimSpace(*req.ResolutionNote)
		if !utf8.ValidString(note) || utf8.RuneCountInString(note) > publicshare.MaxCommentLen {
			apierr.WriteCode(w, http.StatusBadRequest, "invalid_note", errors.New("resolution_note must be valid UTF-8 up to 4000 characters"))
			return
		}
		upd.ResolutionNote = &note
	}
	if req.ResolvedInSnapshotID != nil {
		ref := strings.TrimSpace(*req.ResolvedInSnapshotID)
		if ref != "" {
			if _, _, _, err := owner.store.ReviewSnapshotByID(r.Context(), ref); errors.Is(err, db.ErrReviewNotFound) {
				apierr.WriteCode(w, http.StatusBadRequest, "invalid_ref_snapshot", errors.New("resolved_in_snapshot_id not found"))
				return
			} else if err != nil {
				apierr.WriteCode(w, http.StatusInternalServerError, "internal", errors.New("failed to verify resolved_in_snapshot_id"))
				return
			}
		}
		upd.ResolvedInSnapshotID = &ref
	}
	if req.HandoffSessionID != nil {
		sid := strings.TrimSpace(*req.HandoffSessionID)
		upd.HandoffSessionID = &sid
	}
	if upd.ResolutionStatus == nil && upd.ResolutionNote == nil && upd.ResolvedInSnapshotID == nil && upd.HandoffSessionID == nil {
		apierr.WriteCode(w, http.StatusBadRequest, "invalid_request", errors.New("at least one resolution field is required"))
		return
	}
	actorName := strings.TrimSpace(req.ActorName)
	if actorName == "" {
		actorName = strings.TrimSpace(req.ResolvedBy)
	}
	if actorName == "" {
		actorName = "Author"
	}
	evID, err := publicshare.NewID()
	if err != nil {
		apierr.WriteCode(w, http.StatusInternalServerError, "internal", errors.New("failed to allocate event id"))
		return
	}
	upd.EventID = evID
	upd.ActorRole = "owner"
	upd.ActorName = actorName
	upd.ResolvedBy = actorName
	upd.Now = time.Now().UTC()

	comment, ev, err := owner.store.UpdateReviewCommentResolution(r.Context(), snapshotID, commentID, upd)
	if errors.Is(err, db.ErrReviewCommentNotFound) {
		apierr.WriteCode(w, http.StatusNotFound, "not_found", errors.New("review comment not found"))
		return
	}
	if err != nil {
		apierr.WriteCode(w, http.StatusInternalServerError, "internal", errors.New("failed to update comment resolution"))
		return
	}
	apierr.WriteJSON(w, reviewCommentUpdateResponse{
		Comment: *comment,
		Event:   *ev,
	})
}
