package capturelive

import (
	"net/http"
	"time"

	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	"github.com/nwverse/persona/server/extensions/recording/materialalgo"
)

// handleSnapshot implements GET .../snapshot with the exact captureSnapshotWire
// field set and JSON tags the Core client decodes.
func (s *Service) handleSnapshot(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, codeInvalidRequest, "method not allowed")
		return
	}
	s.recMu.RLock()
	st := s.recs[id]
	if st == nil {
		s.recMu.RUnlock()
		writeError(w, http.StatusNotFound, codeNotFound, "no capture")
		return
	}
	snap := snapshotWire{
		Title:             st.title,
		StartedAt:         st.startedAt,
		EndedAt:           st.endedAt,
		Duration:          st.duration,
		Complete:          st.complete,
		Stopped:           st.stopped,
		HubTranscribed:    st.hubTranscribed,
		TranscriptionDone: st.transcriptionDone,
		MinutesState:      st.minutesState,
		Attendees:         st.attendees,
		Topics:            st.topics,
		TopicsRev:         st.topicsRev,
		Highlights:        st.highlights,
		HighlightsRev:     st.highRev,
		LiveLinesCount:    len(st.live),
		Artifacts:         st.artifacts,
		ArtifactsRev:      st.artifactsRev,
		CardMessageID:     st.cardMessageID,
		CardChatID:        st.cardChatID,
		Owner:             st.owner,
		Room:              st.room,
		Minutes:           st.minutes,
	}
	if snap.Attendees == nil {
		snap.Attendees = []string{}
	}
	if snap.Topics == nil {
		snap.Topics = []topicWire{}
	}
	if snap.Highlights == nil {
		snap.Highlights = []highlightWire{}
	}
	if snap.Artifacts == nil {
		snap.Artifacts = []artifactWire{}
	}
	s.recMu.RUnlock()
	writeJSON(w, http.StatusOK, snap)
}

// handleArtifacts implements PUT and GET .../artifacts.
func (s *Service) handleArtifacts(w http.ResponseWriter, r *http.Request, id string) {
	switch r.Method {
	case http.MethodPut:
		s.upsertArtifact(w, r, id)
	case http.MethodGet:
		s.listArtifacts(w, r, id)
	default:
		writeError(w, http.StatusMethodNotAllowed, codeInvalidRequest, "method not allowed")
	}
}

func (s *Service) upsertArtifact(w http.ResponseWriter, r *http.Request, id string) {
	if s.rejectIfQuiescing(w) {
		return
	}
	var req artifactUpsertRequest
	if err := decodeJSON(w, r, &req, s.jsonLimit()); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, "bad request body")
		return
	}
	now := time.Now().UTC()

	// Persist through DocWriter when available; its AddArtifact requires an
	// existing meeting and owns numbering/revision.
	var out *docwriter.ArtifactOutcome
	if s.docs != nil {
		in := materialalgo.ArtifactUpsert{
			ID:               materialalgo.ArtifactID(req.ID),
			Kind:             materialalgo.ArtifactKind(req.Kind),
			Source:           materialalgo.ArtifactSource(req.Source),
			At:               req.At,
			SharedAt:         req.SharedAt,
			EndedAt:          req.EndedAt,
			Sharer:           req.Sharer,
			ShareID:          materialalgo.ArtifactShareID(req.ShareID),
			MessageID:        materialalgo.ArtifactMessageID(req.MessageID),
			ResourceKey:      materialalgo.ArtifactResourceKey(req.ResourceKey),
			Title:            req.Title,
			URL:              req.URL,
			Content:          req.Content,
			Caption:          req.Caption,
			Note:             req.Note,
			UnreadableReason: req.UnreadableReason,
			ImageData:        req.ImageData,
			Mime:             materialalgo.MIME(req.Mime),
			Width:            req.Width,
			Height:           req.Height,
			UsedOwnerToken:   req.UsedOwnerToken,
			OwnerShared:      req.OwnerShared,
		}
		var err error
		out, err = s.docs.AddArtifact(r.Context(), id, in)
		if err != nil {
			writeWireError(w, mapDocError(err))
			return
		}
	}

	s.recMu.Lock()
	st := s.getLocked(id, true, now)
	aw := artifactWireFromRequest(req, st)
	if out != nil {
		aw = artifactWireFromStored(out.Artifact)
	}
	// Replace by id/share/url or append; the doc writer is authoritative when
	// present, and the projection keeps the last wire shape for snapshot.
	idx := s.findArtifactLocked(st, aw)
	if idx >= 0 {
		aw.N = st.artifacts[idx].N
		st.artifacts[idx] = aw
	} else {
		if aw.N == 0 {
			aw.N = len(st.artifacts) + 1
		}
		st.artifacts = append(st.artifacts, aw)
	}
	st.artifactsRev++
	st.updatedAt = now
	material := out == nil || out.Material
	s.recMu.Unlock()

	writeJSON(w, http.StatusOK, artifactUpsertResponse{Artifact: aw, Material: material})
}

func (s *Service) listArtifacts(w http.ResponseWriter, r *http.Request, id string) {
	s.recMu.RLock()
	st := s.recs[id]
	var arts []artifactWire
	if st != nil {
		arts = append([]artifactWire(nil), st.artifacts...)
	}
	s.recMu.RUnlock()
	if arts == nil {
		arts = []artifactWire{}
	}
	writeJSON(w, http.StatusOK, artifactsResponse{Artifacts: arts})
}

func (s *Service) findArtifactLocked(st *recordingState, aw artifactWire) int {
	for i, cur := range st.artifacts {
		if aw.ID != "" && cur.ID == aw.ID {
			return i
		}
		if aw.ShareID != "" && cur.ShareID == aw.ShareID {
			return i
		}
		if aw.URL != "" && cur.URL == aw.URL {
			return i
		}
	}
	return -1
}

func artifactWireFromRequest(req artifactUpsertRequest, st *recordingState) artifactWire {
	return artifactWire{
		ID:               req.ID,
		Kind:             req.Kind,
		Source:           req.Source,
		At:               req.At,
		SharedAt:         req.SharedAt,
		EndedAt:          req.EndedAt,
		Sharer:           req.Sharer,
		ShareID:          req.ShareID,
		MessageID:        req.MessageID,
		ResourceKey:      req.ResourceKey,
		Title:            req.Title,
		URL:              req.URL,
		Content:          req.Content,
		Caption:          req.Caption,
		Note:             req.Note,
		UnreadableReason: req.UnreadableReason,
		HasImage:         len(req.ImageData) > 0,
		Mime:             req.Mime,
		Width:            req.Width,
		Height:           req.Height,
		AddedAt:          time.Now().UTC(),
		OwnerShared:      req.OwnerShared,
	}
}

func artifactWireFromStored(a materialalgo.Artifact) artifactWire {
	return artifactWire{
		N:                a.N,
		ID:               string(a.ID),
		Kind:             string(a.Kind),
		Source:           string(a.Source),
		At:               a.At,
		SharedAt:         a.SharedAt,
		EndedAt:          a.EndedAt,
		Sharer:           a.Sharer,
		ShareID:          string(a.ShareID),
		Title:            a.Title,
		URL:              a.URL,
		Content:          a.Content,
		Caption:          a.Caption,
		Note:             a.Note,
		UnreadableReason: a.UnreadableReason,
		HasImage:         a.HasImage,
		Mime:             string(a.Mime),
		Width:            a.Width,
		Height:           a.Height,
		Cited:            a.Cited,
		AddedAt:          a.AddedAt,
		OwnerShared:      a.OwnerShared,
	}
}
