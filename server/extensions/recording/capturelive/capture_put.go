package capturelive

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	"github.com/nwverse/persona/server/extensions/recording/materialalgo"
)

// handlePut implements PUT /capture/recordings/{id}. It mirrors the Core
// bridge's capturePutBody: the flat upload fields plus the internal extras
// travel in one JSON body. Persistence goes through DocWriter when injected;
// the live projection always updates so active/snapshot/feed work offline.
func (s *Service) handlePut(w http.ResponseWriter, r *http.Request, id string) {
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

	var req putRequest
	if err := decodeJSON(w, r, &req, s.putLimit()); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, "bad request body")
		return
	}

	// Persist and publish under one per-recording lock. A delayed older PUT
	// cannot publish over a newer accepted state, and a failed/stale commit
	// leaves the current projection untouched.
	unlock := s.lockRecording(id)
	defer unlock()

	now := time.Now().UTC()
	s.recMu.RLock()
	cur := s.recs[id]
	wasStopped := cur != nil && cur.stopped
	var priorEnded time.Time
	if cur != nil {
		priorEnded = cur.endedAt
	}
	s.recMu.RUnlock()

	if wasStopped {
		// A hub stop is terminal. Mirror the Core stoppedUpload rule before
		// persistence: a late recorder upload cannot mark the recording
		// incomplete or erase its end timestamp.
		req.Complete = true
		if req.EndedAt == nil && !priorEnded.IsZero() {
			endedAt := priorEnded
			req.EndedAt = &endedAt
		}
	}

	out, perr := s.persistPut(r.Context(), id, req)
	if perr != nil {
		writeWireError(w, perr)
		return
	}
	stale := out != nil && out.Status == docwriter.StatusStale

	s.recMu.Lock()
	st := s.getLocked(id, true, now)
	if stale {
		// The revision guard rejected the whole upload. Do not publish any of
		// its title/end/complete/live fields. The authoritative outcome can
		// still prove that the recording is stopped or complete, which must
		// remove it from the active projection.
		if out.Stopped {
			st.stopped = true
		}
		if out.Complete {
			st.complete = true
		}
		st.updatedAt = now
	} else {
		if req.Title != "" {
			st.title = req.Title
		}
		if !req.StartedAt.IsZero() {
			st.startedAt = req.StartedAt.UTC()
		}
		if wasStopped || (out != nil && out.Stopped) {
			st.stopped = true
			st.complete = true
			if req.EndedAt != nil {
				st.endedAt = req.EndedAt.UTC()
			} else if st.endedAt.IsZero() && !priorEnded.IsZero() {
				st.endedAt = priorEnded
			}
		} else {
			// Every non-stopped PUT is a whole-state upload: a nil ended_at
			// clears a previous end so a re-invited session becomes active.
			if req.EndedAt != nil {
				st.endedAt = req.EndedAt.UTC()
			} else {
				st.endedAt = time.Time{}
			}
			st.complete = req.Complete
		}
		if out != nil && out.Complete {
			st.complete = true
		}
		st.duration = req.Duration
		st.attendance = req.Attendance
		if req.Capture != nil {
			st.capture = *req.Capture
			if st.capture.Kind == "" {
				st.capture.Kind = string(KindLark)
			}
			st.owner = req.Capture.Owner
			st.cardMessageID = req.Capture.CardMessageID
			st.cardChatID = req.Capture.CardChatID
		}
		if req.Room != nil {
			st.attendance = req.Room.Attendance
			st.room = &roomViewWire{State: "ready"}
		}
		if len(req.Segments) > 0 {
			st.live = append(st.live, toLiveSegments(req.Segments)...)
			st.liveNext = len(st.live)
		}
		st.updatedAt = now
	}
	rec := *st
	s.recMu.Unlock()

	resp := putResponse{
		Status:        "stored",
		Attendance:    rec.attendance,
		Revision:      rec.revision(),
		Base:          0,
		Next:          req.Next,
		Name:          rec.title,
		NameSource:    "title",
		TitleDue:      false,
		Transcription: req.Transcription,
		Stopped:       rec.stopped,
	}
	if out != nil {
		resp.Status = string(out.Status)
		resp.Revision = out.Revision
		resp.Base = out.Base
		resp.Next = out.Next
		resp.Stopped = out.Stopped
		resp.Complete = out.Complete
		resp.TitleDue = out.TitleDue
	}
	if resp.Status == "" {
		resp.Status = "stored"
	}
	writeJSON(w, http.StatusOK, resp)
}

// persistPut maps the wire body onto the docwriter PutRecording request. The
// mapping is best-effort structural: the extension's materialalgo cleaning
// owns validation and normalization.
func (s *Service) persistPut(ctx context.Context, id string, req putRequest) (*docwriter.WriteOutcome, error) {
	if s.docs == nil {
		return nil, nil
	}
	up := materialalgo.Upload{
		Revision:  req.Revision,
		StartedAt: req.StartedAt,
		Device:    req.Device,
		Title:     req.Title,
		Language:  req.Language,
		Kind:      materialalgo.UploadKind(req.Kind),
		Next:      req.Next,
		DayFull:   req.DayFull,
	}
	for _, sg := range req.Segments {
		up.Segments = append(up.Segments, materialalgo.Segment{
			Start: sg.Start, End: sg.End, Text: sg.Text, N: sg.N, Echo: sg.Echo,
		})
	}
	if req.Capture != nil {
		up.Capture = &materialalgo.Capture{
			Participants:  req.Capture.Participants,
			Kind:          materialalgo.CaptureKind(req.Capture.Kind),
			MeetingID:     materialalgo.CaptureMeetingID(req.Capture.MeetingID),
			MeetingNo:     req.Capture.MeetingNo,
			BotOpenID:     materialalgo.CaptureBotID(req.Capture.BotOpenID),
			PageToken:     req.Capture.PageToken,
			CardMessageID: materialalgo.CaptureCardID(req.Capture.CardMessageID),
			CardChatID:    materialalgo.CaptureChatID(req.Capture.CardChatID),
			Owner:         materialalgo.CaptureOwnerID(req.Capture.Owner),
			JoinedAt:      req.Capture.JoinedAt,
			OwnerAskedAt:  req.Capture.OwnerAskedAt,
		}
	}
	if req.Attendance != "" {
		// Attendance is carried by the room/meta mapping in the host adapter;
		// the neutral Upload has no top-level attendance field.
		_ = req.Attendance
	}
	pReq := docwriter.PutRecordingRequest{
		ID:       docwriter.RecordID(id),
		Upload:   up,
		Complete: req.Complete,
		Duration: req.Duration,
	}
	if req.EndedAt != nil {
		pReq.EndedAt = *req.EndedAt
	}
	out, err := s.docs.PutRecording(ctx, pReq)
	if err != nil {
		return nil, mapDocError(err)
	}
	return out, nil
}

// mapDocError translates docwriter sentinels to wire classifications.
func mapDocError(err error) error {
	if err == nil {
		return nil
	}
	if we, ok := asWireError(err); ok {
		return we
	}
	switch {
	case errors.Is(err, docwriter.ErrNotFound):
		return newWireError(http.StatusNotFound, codeNotFound, "recording not found")
	case errors.Is(err, docwriter.ErrTranscriptExpired):
		return newWireError(http.StatusConflict, codeExpired, "transcript expired")
	case errors.Is(err, docwriter.ErrNotMeeting):
		return newWireError(http.StatusConflict, codeInvalidRequest, "recording is not a meeting")
	case errors.Is(err, docwriter.ErrInvalidRequest):
		return newWireError(http.StatusBadRequest, codeBadAudio, "invalid recording write")
	}
	return wrapWireError(http.StatusInternalServerError, codeUnavailable, "document write failed", err)
}

// writeWireError renders a classified error, falling back to the classifier.
func writeWireError(w http.ResponseWriter, err error) {
	we, ok := asWireError(err)
	if !ok {
		we = classify(err)
	}
	if we == nil {
		we = newWireError(http.StatusInternalServerError, codeUnavailable, "internal error")
	}
	writeError(w, we.Status(), we.Code(), we.Message())
}
