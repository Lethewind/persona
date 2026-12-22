package recordingext

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	recwire "github.com/nwverse/persona/server/extensions/recording/materialalgo/wire"
)

const maxRecordingJSON = 16 << 20

type recordingAPI struct {
	app *runtimeApp
	mux *http.ServeMux
}

func newRecordingAPI(app *runtimeApp) http.Handler {
	api := &recordingAPI{app: app, mux: http.NewServeMux()}
	api.routes()
	return api.mux
}

func (a *recordingAPI) routes() {
	const root = recordingAPIPrefix
	a.mux.HandleFunc("PUT "+root+"/{id}", a.handlePut)
	a.mux.HandleFunc("DELETE "+root+"/{id}", capabilityUnavailable("recording_delete"))
	a.mux.HandleFunc("GET "+root, capabilityUnavailable("recording_list_projection"))
	a.mux.HandleFunc("GET "+root+"/{$}", capabilityUnavailable("recording_list_projection"))
	a.mux.HandleFunc("POST "+root+"/{id}/minutes", capabilityUnavailable("minutes_arm"))
	a.mux.HandleFunc("POST "+root+"/{id}/minutes/todos", capabilityUnavailable("task_creation"))
	a.mux.HandleFunc("PUT "+root+"/{id}/title", a.handleRename)
	a.mux.HandleFunc("POST "+root+"/{id}/segments", a.handleAppend)
	a.mux.HandleFunc("POST "+root+"/{id}/live", capabilityUnavailable("live_projection"))
	a.mux.HandleFunc("GET "+root+"/{id}/live", capabilityUnavailable("live_projection"))
	a.mux.HandleFunc("POST "+root+"/{id}/ask", capabilityUnavailable("meeting_answer"))
	a.mux.HandleFunc("PUT "+root+"/{id}/private", capabilityUnavailable("private_meeting_state"))
	a.mux.HandleFunc("POST "+root+"/{id}/just-me", capabilityUnavailable("agent_conversation"))
	a.mux.HandleFunc("POST "+root+"/{id}/followup", capabilityUnavailable("followup_recovery"))
	a.mux.HandleFunc("POST "+root+"/{id}/handoff", capabilityUnavailable("agent_handoff"))
	a.mux.HandleFunc("POST "+root+"/{id}/photos", a.handlePhotoAdd)
	a.mux.HandleFunc("DELETE "+root+"/{id}/photos/{n}", a.handlePhotoDelete)
	a.mux.HandleFunc("POST "+root+"/{id}/speakers", capabilityUnavailable("speaker_operations"))
	a.mux.HandleFunc("PUT "+root+"/{id}/speakers/turns", capabilityUnavailable("speaker_turn_import"))
	a.mux.HandleFunc("POST "+root+"/{id}/stop", a.handleStop)
	a.mux.HandleFunc("POST "+root+"/{id}/keep", capabilityUnavailable("meeting_guard"))
	a.mux.HandleFunc("PUT "+root+"/{id}/attendance", a.handleAttendance)
	a.registerAudioRoutes()
}

// capabilityUnavailable is the fail-closed response for legacy orchestration
// whose host authority is not part of the C5 extension grant. It never reports
// a fabricated side effect.
func capabilityUnavailable(capability string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		writeAPIError(w, http.StatusServiceUnavailable, "recording_host_capability_unavailable",
			fmt.Sprintf("%s is not exposed to the recording extension", capability))
	}
}

type recordingUploadWire struct {
	Revision         int64                        `json:"revision"`
	StartedAt        time.Time                    `json:"started_at"`
	EndedAt          *time.Time                   `json:"ended_at,omitempty"`
	Duration         float64                      `json:"duration"`
	Language         string                       `json:"language"`
	Device           string                       `json:"device"`
	Title            string                       `json:"title"`
	Bookmarks        []recwire.TranscriptBookmark `json:"bookmarks"`
	Segments         []recwire.Segment            `json:"segments"`
	Spoken           []recwire.SpokenSpan         `json:"spoken,omitempty"`
	Complete         bool                         `json:"complete"`
	Kind             docwriter.Kind               `json:"kind"`
	Calendar         *recwire.Calendar            `json:"calendar,omitempty"`
	Attendance       string                       `json:"attendance,omitempty"`
	AttendingSession *docwriter.SessionRef        `json:"attending_session,omitempty"`
	Private          *bool                        `json:"private,omitempty"`
	Day              string                       `json:"day,omitempty"`
	TZ               string                       `json:"tz,omitempty"`
	Part             int                          `json:"part,omitempty"`
	Coverage         *recwire.Coverage            `json:"coverage,omitempty"`
	Space            string                       `json:"space,omitempty"`
}

type putRecordingResponse struct {
	ID                string `json:"id"`
	Revision          int64  `json:"revision"`
	Status            string `json:"status"`
	Attendance        string `json:"attendance,omitempty"`
	Stop              bool   `json:"stop,omitempty"`
	Base              int64  `json:"base,omitempty"`
	Next              int    `json:"next,omitempty"`
	AttendanceProblem string `json:"attendance_problem,omitempty"`
}

func (a *recordingAPI) handlePut(w http.ResponseWriter, r *http.Request) {
	var in recordingUploadWire
	if !decodeRecordingJSON(w, r, &in, maxRecordingJSON) {
		return
	}
	if strings.TrimSpace(in.Space) != "" || in.AttendingSession != nil || in.Private != nil {
		capabilityUnavailable("upload_meeting_binding_or_space").ServeHTTP(w, r)
		return
	}
	var endedAt time.Time
	if in.EndedAt != nil {
		endedAt = *in.EndedAt
	}
	out, err := a.app.docs.PutRecording(r.Context(), docwriter.PutRecordingRequest{
		ID:       docwriter.RecordID(r.PathValue("id")),
		Duration: in.Duration,
		EndedAt:  endedAt,
		Complete: in.Complete,
		Upload: recwire.Upload{
			Revision: in.Revision, StartedAt: in.StartedAt, Device: in.Device,
			Kind: recwire.UploadKind(in.Kind), Segments: in.Segments,
			Bookmarks: in.Bookmarks, Spoken: in.Spoken, Title: in.Title,
			Language: in.Language, Calendar: in.Calendar, Day: in.Day, TZ: in.TZ,
			Part: in.Part, Coverage: in.Coverage,
		},
		IdempotencyKey: r.Header.Get("Idempotency-Key"),
	})
	if err != nil {
		writeRecordingError(w, err)
		return
	}
	response := putRecordingResponse{
		ID: r.PathValue("id"), Revision: out.Revision, Status: string(out.Status),
		Stop: out.Stopped, Base: out.Base, Next: out.Next,
	}
	if in.Attendance != "" && in.Kind == docwriter.KindMeeting {
		if err := a.app.docs.SetAttendance(r.Context(), r.PathValue("id"), in.Attendance); err != nil {
			response.AttendanceProblem = "attendance_unavailable"
		} else {
			response.Attendance = strings.ToLower(strings.TrimSpace(in.Attendance))
		}
	}
	writeJSON(w, http.StatusOK, response)
}

type renameRequest struct {
	Title string `json:"title"`
}

func (a *recordingAPI) handleRename(w http.ResponseWriter, r *http.Request) {
	var in renameRequest
	if !decodeRecordingJSON(w, r, &in, 64<<10) {
		return
	}
	out, err := a.app.docs.Rename(r.Context(), docwriter.RenameRequest{
		ID: docwriter.RecordID(r.PathValue("id")), Title: in.Title,
		IdempotencyKey: r.Header.Get("Idempotency-Key"),
	})
	if err != nil {
		writeRecordingError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		ID       string `json:"id"`
		Revision int64  `json:"revision"`
	}{ID: r.PathValue("id"), Revision: out.Revision})
}

type appendRecordingRequest struct {
	Base      int64                         `json:"base"`
	Revision  int64                         `json:"revision"`
	From      *int                          `json:"from"`
	Segments  []recwire.Segment             `json:"segments"`
	Duration  *float64                      `json:"duration,omitempty"`
	EndedAt   *time.Time                    `json:"ended_at,omitempty"`
	Title     *string                       `json:"title,omitempty"`
	Bookmarks *[]recwire.TranscriptBookmark `json:"bookmarks,omitempty"`
	Coverage  *recwire.Coverage             `json:"coverage,omitempty"`
	Complete  *bool                         `json:"complete,omitempty"`
}

func (a *recordingAPI) handleAppend(w http.ResponseWriter, r *http.Request) {
	var in appendRecordingRequest
	if !decodeRecordingJSON(w, r, &in, maxRecordingJSON) {
		return
	}
	var endedAt time.Time
	if in.EndedAt != nil {
		endedAt = *in.EndedAt
	}
	complete := false
	if in.Complete != nil {
		complete = *in.Complete
	}
	out, err := a.app.docs.AppendDay(r.Context(), docwriter.AppendDayRequest{
		ID: docwriter.RecordID(r.PathValue("id")), EndedAt: endedAt,
		Title: in.Title, Complete: complete,
		Append: recwire.Append{
			Base: in.Base, Revision: in.Revision, From: in.From, Segments: in.Segments,
			Duration: in.Duration, Bookmarks: in.Bookmarks, Coverage: in.Coverage,
		},
		IdempotencyKey: r.Header.Get("Idempotency-Key"),
	})
	if err != nil {
		writeRecordingError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		ID       string `json:"id"`
		Revision int64  `json:"revision"`
		Next     int    `json:"next"`
		Status   string `json:"status"`
	}{ID: r.PathValue("id"), Revision: out.Revision, Next: out.Next, Status: string(out.Status)})
}

type attendanceRequest struct {
	Attendance string `json:"attendance"`
}

func (a *recordingAPI) handleAttendance(w http.ResponseWriter, r *http.Request) {
	var in attendanceRequest
	if !decodeRecordingJSON(w, r, &in, 1<<10) {
		return
	}
	attendance := strings.ToLower(strings.TrimSpace(in.Attendance))
	if attendance != "participant" && attendance != "listener" {
		writeAPIError(w, http.StatusBadRequest, "bad_attendance", "attendance must be participant or listener")
		return
	}
	if err := a.app.docs.SetAttendance(r.Context(), r.PathValue("id"), attendance); err != nil {
		writeRecordingError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Attendance string `json:"attendance"`
		CanSpeak   bool   `json:"can_speak"`
	}{Attendance: attendance, CanSpeak: false})
}

type photoUploadRequest struct {
	ID      string  `json:"id"`
	At      float64 `json:"at"`
	Mime    string  `json:"mime"`
	Data    []byte  `json:"data"`
	Width   int     `json:"width"`
	Height  int     `json:"height"`
	Digest  string  `json:"digest"`
	Text    string  `json:"text"`
	Caption string  `json:"caption"`
}

func (a *recordingAPI) handlePhotoAdd(w http.ResponseWriter, r *http.Request) {
	var in photoUploadRequest
	if !decodeRecordingJSON(w, r, &in, 2<<20) {
		return
	}
	out, err := a.app.docs.AddPhoto(r.Context(), r.PathValue("id"), docwriter.PhotoInput{
		ID: recwire.PhotoID(in.ID), At: in.At, Mime: recwire.MIME(in.Mime),
		Data: in.Data, Width: in.Width, Height: in.Height, Digest: in.Digest,
		Text: in.Text, Caption: in.Caption,
	}, false)
	if err != nil {
		writeRecordingError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Photo recwire.Photo `json:"photo"`
	}{Photo: out.Photo})
}

func (a *recordingAPI) handlePhotoDelete(w http.ResponseWriter, r *http.Request) {
	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil || n < 1 {
		writeAPIError(w, http.StatusBadRequest, "bad_photo_number", "photo number must be a positive integer")
		return
	}
	out, err := a.app.docs.DeletePhoto(r.Context(), r.PathValue("id"), n)
	if err != nil {
		writeRecordingError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Deleted bool `json:"deleted"`
	}{Deleted: out.Deleted})
}

func decodeRecordingJSON(w http.ResponseWriter, r *http.Request, dst any, limit int64) bool {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	decoder := json.NewDecoder(r.Body)
	if err := decoder.Decode(dst); err != nil {
		writeAPIError(w, http.StatusBadRequest, "bad_json", "request body must be valid JSON within the size limit")
		return false
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		writeAPIError(w, http.StatusBadRequest, "bad_json", "request body must contain exactly one JSON value")
		return false
	}
	return true
}

type recordingAPIError struct {
	Error   string `json:"error"`
	Message string `json:"message"`
	Field   string `json:"field,omitempty"`
	Base    int64  `json:"base,omitempty"`
	Next    int    `json:"next,omitempty"`
}

func writeAPIError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, recordingAPIError{Error: code, Message: message})
}

func writeRecordingError(w http.ResponseWriter, err error) {
	var baseChanged docwriter.BaseChangedError
	var gap docwriter.SegmentsGapError
	var full docwriter.DayFullError
	switch {
	case errors.As(err, &baseChanged):
		writeJSON(w, http.StatusConflict, recordingAPIError{
			Error: "base_changed", Message: err.Error(), Base: baseChanged.Base, Next: baseChanged.Next,
		})
	case errors.As(err, &gap):
		writeJSON(w, http.StatusConflict, recordingAPIError{
			Error: "segments_gap", Message: err.Error(), Next: gap.Next,
		})
	case errors.As(err, &full):
		writeJSON(w, http.StatusRequestEntityTooLarge, recordingAPIError{
			Error: "day_full", Message: err.Error(), Next: full.Next,
		})
	case errors.Is(err, docwriter.ErrNotFound), kbdoc.ErrorCodeOf(err) == kbdoc.CodeNotFound:
		writeAPIError(w, http.StatusNotFound, "recording_not_found", "recording was not found")
	case errors.Is(err, docwriter.ErrTranscriptExpired):
		writeAPIError(w, http.StatusConflict, "transcript_expired", "recording transcript has expired")
	case errors.Is(err, docwriter.ErrNotMeeting):
		writeAPIError(w, http.StatusConflict, "not_meeting", "this recording is not a meeting")
	case errors.Is(err, docwriter.ErrPhotoDeleted):
		writeAPIError(w, http.StatusGone, "photo_deleted", "this photo was deleted")
	case errors.Is(err, docwriter.ErrOpIDReused), errors.Is(err, docwriter.ErrIdempotencyConflict):
		writeAPIError(w, http.StatusConflict, "op_id_reused", "operation id was reused with different content")
	case errors.Is(err, docwriter.ErrPhotosFull):
		writeAPIError(w, http.StatusRequestEntityTooLarge, "photos_full", "this meeting has reached its photo limit")
	case errors.Is(err, docwriter.ErrKindChanged), errors.Is(err, docwriter.ErrNotDay):
		writeAPIError(w, http.StatusConflict, "kind_changed", "recording kind does not allow this operation")
	case errors.Is(err, docwriter.ErrBadTitle), errors.Is(err, docwriter.ErrInvalidRequest),
		kbdoc.ErrorCodeOf(err) == kbdoc.CodeInvalidParams:
		writeAPIError(w, http.StatusBadRequest, "bad_recording_request", "recording request was rejected")
	case kbdoc.ErrorCodeOf(err) == kbdoc.CodeConflict, errors.Is(err, docwriter.ErrConflictExhausted):
		var typed *kbdoc.Error
		field := ""
		if errors.As(err, &typed) {
			field = typed.Field
		}
		writeJSON(w, http.StatusConflict, recordingAPIError{
			Error: "recording_conflict", Message: "recording revision or idempotency key conflict", Field: field,
		})
	case kbdoc.ErrorCodeOf(err) == kbdoc.CodeUnavailable:
		writeAPIError(w, http.StatusServiceUnavailable, "kb_unavailable", "knowledge base is read-only or unavailable")
	default:
		writeAPIError(w, http.StatusInternalServerError, "recording_write_failed", "recording operation failed")
	}
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeJSONValue(w http.ResponseWriter, value any) error {
	return json.NewEncoder(w).Encode(value)
}
