package capturelive

import (
	"net/http"
	"time"
)

// handleAskFromCaptions implements POST .../ask-from-captions. Without an
// injected handler it returns 501 capability_disabled, matching the Core
// bridge's optional capability gating (the client only exposes the method
// when WithCaptureAskFromCaptions was set).
func (s *Service) handleAskFromCaptions(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, codeInvalidRequest, "method not allowed")
		return
	}
	if s.captionAsk == nil {
		writeError(w, http.StatusNotImplemented, codeCapabilityDisabled, "ask-from-captions is not enabled")
		return
	}
	if s.rejectIfQuiescing(w) {
		return
	}
	var req askRequest
	if err := decodeJSON(w, r, &req, s.jsonLimit()); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, "bad request body")
		return
	}
	ask, err := s.captionAsk(r.Context(), id, req.AskID, req.At)
	if err != nil {
		writeWireError(w, err)
		return
	}
	// The handler supplies the already-tagged LiveAsk JSON document (the host
	// adapter marshals its Core recordingwire.LiveAsk); write it verbatim.
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if len(ask) == 0 {
		_, _ = w.Write([]byte(`{}`))
		return
	}
	_, _ = w.Write(ask)
}

// handleOwnerAsked implements POST .../owner-asked.
func (s *Service) handleOwnerAsked(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, codeInvalidRequest, "method not allowed")
		return
	}
	if s.ownerAsked == nil {
		writeError(w, http.StatusNotImplemented, codeCapabilityDisabled, "owner-asked is not enabled")
		return
	}
	if s.rejectIfQuiescing(w) {
		return
	}
	var req ownerAskedRequest
	if err := decodeJSON(w, r, &req, s.jsonLimit()); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, "bad request body")
		return
	}
	if req.At.IsZero() {
		req.At = time.Now().UTC()
	}
	if err := s.ownerAsked(r.Context(), id, req.At); err != nil {
		writeWireError(w, err)
		return
	}
	s.recMu.Lock()
	st := s.getLocked(id, true, time.Now().UTC())
	st.capture.OwnerAskedAt = req.At.UTC()
	st.updatedAt = time.Now().UTC()
	s.recMu.Unlock()
	writeJSON(w, http.StatusOK, okResponse{OK: true})
}
