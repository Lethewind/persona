package capturelive

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/extensions/recording/docwriter"
)

// stopDocWriter is the existing durable close operation on *docwriter.Service.
type stopDocWriter interface {
	Stop(ctx context.Context, req docwriter.StopRequest) (*docwriter.WriteOutcome, error)
}

// The remaining narrow command operations are implemented by
// *docwriter.Service. Keeping them as optional assertions lets lightweight
// projection-only deployments omit document persistence, while a configured
// DocWriter that lacks an operation fails closed instead of silently keeping
// the state in memory.
type attendanceDocWriter interface {
	SetAttendance(ctx context.Context, id string, attendance string) error
}

type pageTokenDocWriter interface {
	UpdateCapturePageToken(ctx context.Context, id, pageToken string) error
}

type cardDocWriter interface {
	UpdateCaptureCard(ctx context.Context, id, messageID, chatID string) error
}

type liveProjectionDocWriter interface {
	SaveLiveProjection(ctx context.Context, id string, segs []docwriter.Segment) error
}

func commandNotConfigured(w http.ResponseWriter, operation string) {
	writeError(w, http.StatusNotImplemented, codeCapabilityDisabled, operation+" persistence is not configured")
}

// handleStop implements POST /capture/recordings/{id}/stop.
func (s *Service) handleStop(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, codeInvalidRequest, "method not allowed")
		return
	}
	if s.rejectIfQuiescing(w) {
		return
	}
	release, err := s.admit(KindLark, id)
	if err != nil {
		writeWireError(w, err)
		return
	}
	defer release()

	unlock := s.lockRecording(id)
	defer unlock()
	now := time.Now().UTC()

	s.recMu.RLock()
	st := s.recs[id]
	existed := st != nil
	already := st != nil && (st.stopped || st.complete)
	s.recMu.RUnlock()

	var out *docwriter.WriteOutcome
	if s.docs != nil {
		sw, ok := s.docs.(stopDocWriter)
		if !ok {
			writeError(w, http.StatusNotImplemented, codeCapabilityDisabled, "durable stop is not configured")
			return
		}
		out, err = sw.Stop(r.Context(), docwriter.StopRequest{ID: docwriter.RecordID(id), At: now})
		if err != nil {
			// A failed stop changes no projection and is reported as an error;
			// the caller can retry the idempotent operation.
			writeWireError(w, mapDocError(err))
			return
		}
		if out != nil && !out.Changed && (out.Complete || out.Stopped) {
			already = true
		}
	} else if !existed {
		// The Core client falls back to registered wait stoppers on not_found;
		// this server has no wait registry, so 404 is the authoritative answer.
		writeError(w, http.StatusNotFound, codeNotFound, "no recording")
		return
	}

	s.recMu.Lock()
	st = s.getLocked(id, true, now)
	st.stopped = true
	st.complete = true
	if out != nil {
		if out.Stopped {
			st.stopped = true
		}
		if out.Complete {
			st.complete = true
		}
	}
	if st.endedAt.IsZero() {
		st.endedAt = now
	}
	st.updatedAt = now
	s.recMu.Unlock()

	state := "ended"
	if !already && s.hasActiveFeed(id) {
		// A live feed still finishing may end itself; the projection reports
		// stopping only when a feed is attached. The Core End path waits for
		// the final lines, so the common answer is ended.
		state = "stopping"
	}
	writeJSON(w, http.StatusOK, stopResponse{State: state})
}

// handleAttendance implements PUT .../attendance.
func (s *Service) handleAttendance(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodPut {
		writeError(w, http.StatusMethodNotAllowed, codeInvalidRequest, "method not allowed")
		return
	}
	if s.rejectIfQuiescing(w) {
		return
	}
	release, err := s.admit(KindLark, id)
	if err != nil {
		writeWireError(w, err)
		return
	}
	defer release()

	var req attendanceRequest
	if err := decodeJSON(w, r, &req, s.jsonLimit()); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, "bad request body")
		return
	}

	unlock := s.lockRecording(id)
	defer unlock()
	if s.docs != nil {
		dw, ok := s.docs.(attendanceDocWriter)
		if !ok {
			commandNotConfigured(w, "attendance")
			return
		}
		if err := dw.SetAttendance(r.Context(), id, req.Attendance); err != nil {
			writeWireError(w, mapDocError(err))
			return
		}
	}

	now := time.Now().UTC()
	s.recMu.Lock()
	st := s.getLocked(id, true, now)
	st.attendance = req.Attendance
	st.updatedAt = now
	s.recMu.Unlock()
	writeJSON(w, http.StatusOK, okResponse{OK: true})
}

// handlePageToken implements PUT .../page-token.
func (s *Service) handlePageToken(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodPut {
		writeError(w, http.StatusMethodNotAllowed, codeInvalidRequest, "method not allowed")
		return
	}
	if s.rejectIfQuiescing(w) {
		return
	}
	release, err := s.admit(KindLark, id)
	if err != nil {
		writeWireError(w, err)
		return
	}
	defer release()

	var req pageTokenRequest
	if err := decodeJSON(w, r, &req, s.jsonLimit()); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, "bad request body")
		return
	}

	unlock := s.lockRecording(id)
	defer unlock()
	if s.docs != nil {
		dw, ok := s.docs.(pageTokenDocWriter)
		if !ok {
			commandNotConfigured(w, "page-token")
			return
		}
		if err := dw.UpdateCapturePageToken(r.Context(), id, req.PageToken); err != nil {
			writeWireError(w, mapDocError(err))
			return
		}
	}

	now := time.Now().UTC()
	s.recMu.Lock()
	st := s.getLocked(id, true, now)
	st.capture.PageToken = req.PageToken
	st.updatedAt = now
	s.recMu.Unlock()
	writeJSON(w, http.StatusOK, okResponse{OK: true})
}

// handleCard implements PUT .../card.
func (s *Service) handleCard(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodPut {
		writeError(w, http.StatusMethodNotAllowed, codeInvalidRequest, "method not allowed")
		return
	}
	if s.rejectIfQuiescing(w) {
		return
	}
	release, err := s.admit(KindLark, id)
	if err != nil {
		writeWireError(w, err)
		return
	}
	defer release()

	var req cardRequest
	if err := decodeJSON(w, r, &req, s.jsonLimit()); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, "bad request body")
		return
	}

	unlock := s.lockRecording(id)
	defer unlock()
	messageID := strings.TrimSpace(req.MessageID)
	chatID := strings.TrimSpace(req.ChatID)
	if s.docs != nil {
		dw, ok := s.docs.(cardDocWriter)
		if !ok {
			commandNotConfigured(w, "card")
			return
		}
		if err := dw.UpdateCaptureCard(r.Context(), id, messageID, chatID); err != nil {
			writeWireError(w, mapDocError(err))
			return
		}
	}

	now := time.Now().UTC()
	s.recMu.Lock()
	st := s.getLocked(id, true, now)
	// Empty coordinates are left untouched by UpdateCaptureCard; publish the
	// same effective values so snapshot/active cannot diverge from disk.
	if messageID != "" {
		st.cardMessageID = messageID
		st.capture.CardMessageID = messageID
	}
	if chatID != "" {
		st.cardChatID = chatID
		st.capture.CardChatID = chatID
	}
	st.updatedAt = now
	s.recMu.Unlock()
	writeJSON(w, http.StatusOK, okResponse{OK: true})
}

// handleLive implements POST .../live (append live segments).
func (s *Service) handleLive(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, codeInvalidRequest, "method not allowed")
		return
	}
	if s.rejectIfQuiescing(w) {
		return
	}
	release, err := s.admit(KindLark, id)
	if err != nil {
		writeWireError(w, err)
		return
	}
	defer release()

	var req appendLiveRequest
	if err := decodeJSON(w, r, &req, s.jsonLimit()); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, "bad request body")
		return
	}
	if req.From < 0 {
		writeError(w, http.StatusBadRequest, codeBadAudio, "from must be non-negative")
		return
	}

	unlock := s.lockRecording(id)
	defer unlock()

	// Build the complete positional log first, persist it, and only then
	// publish it to readers. A failed live-log write leaves the old projection.
	s.recMu.RLock()
	var current []liveSegment
	if st := s.recs[id]; st != nil {
		current = append([]liveSegment(nil), st.live...)
	}
	s.recMu.RUnlock()
	next := applyLiveAppend(current, req.From, req.Segs)
	if err := s.saveLiveProjection(r.Context(), id, next); err != nil {
		writeWireError(w, err)
		return
	}

	now := time.Now().UTC()
	s.recMu.Lock()
	st := s.getLocked(id, true, now)
	st.live = next
	st.liveNext = len(next)
	st.updatedAt = now
	s.recMu.Unlock()
	writeJSON(w, http.StatusOK, appendLiveResponse{Next: len(next)})
}

// applyLiveAppend mirrors the Core positional live-log append: a gap before
// from is filled with empty placeholders, existing positions are replaced and
// trailing segments extend the log.
func applyLiveAppend(current []liveSegment, from int, segs []liveSegment) []liveSegment {
	next := append([]liveSegment(nil), current...)
	for len(next) < from {
		next = append(next, liveSegment{})
	}
	if from == len(next) {
		next = append(next, segs...)
		return next
	}
	for i, sg := range segs {
		pos := from + i
		if pos < len(next) {
			next[pos] = sg
		} else {
			next = append(next, sg)
		}
	}
	return next
}

// saveLiveProjection persists the whole live log when a document writer is
// configured. Pure projection mode (no writer) remains supported for tests and
// standalone snapshots.
func (s *Service) saveLiveProjection(ctx context.Context, id string, lines []liveSegment) error {
	if s.docs == nil {
		return nil
	}
	dw, ok := s.docs.(liveProjectionDocWriter)
	if !ok {
		return newWireError(http.StatusNotImplemented, codeCapabilityDisabled, "live persistence is not configured")
	}
	segs := make([]docwriter.Segment, len(lines))
	for i, sg := range lines {
		segs[i] = docwriter.Segment{
			Start: sg.Start, End: sg.End, Text: sg.Text, Source: sg.Source, N: i + 1,
		}
	}
	if err := dw.SaveLiveProjection(ctx, id, segs); err != nil {
		return mapDocError(err)
	}
	return nil
}

// persistLiveProjectionAtEnd serializes a final live-log snapshot with other
// recording mutations.
func (s *Service) persistLiveProjectionAtEnd(ctx context.Context, id string) error {
	unlock := s.lockRecording(id)
	defer unlock()
	return s.persistLiveProjection(ctx, id)
}

// persistLiveProjection saves the current projection at a phone/feed end.
// Callers that mutate the live log hold the per-recording id lock.
func (s *Service) persistLiveProjection(ctx context.Context, id string) error {
	s.recMu.RLock()
	var lines []liveSegment
	if st := s.recs[id]; st != nil {
		lines = append([]liveSegment(nil), st.live...)
	}
	s.recMu.RUnlock()
	return s.saveLiveProjection(ctx, id, lines)
}
