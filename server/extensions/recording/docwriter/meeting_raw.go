package docwriter

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/extensions/recording/kbport"
)

// rawMeeting is one atomic read of a recording's meta.json and meeting.json.
// The raw map edits only the owned keys and carries every unrelated field
// (handoffs, capture, future fields) forward untouched.
type rawMeeting struct {
	meta     *Meta
	hasMeta  bool
	baseRev  int64
	meeting  map[string]json.RawMessage
	hasMeet  bool
	meetRev  int64 // meeting scalar CAS token (sum of revs)
	readOnly bool
}

func (s *Service) readRecord(ctx context.Context, did kbdoc.DomainID) (*rawMeeting, error) {
	snap, err := s.store.ReadSnapshot(ctx, did, kbdoc.DocMeta, kbdoc.DocMeeting)
	if err != nil {
		if IsRecordingDeleted(err) {
			return nil, ErrRecordingDeleted
		}
		if isNotFound(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	rec := &rawMeeting{baseRev: snap.Revision, meeting: map[string]json.RawMessage{}}
	m := &Meta{ID: RecordID(did)}
	for _, p := range snap.Parts {
		switch p.Kind {
		case kbdoc.DocMeta:
			if len(p.Content) > 0 {
				if err := json.Unmarshal(p.Content, m); err != nil {
					return nil, validationError(nil, "meta document is not valid JSON: %v", err)
				}
			}
			m.ID = RecordID(did)
			rec.meta, rec.hasMeta = m, true
		case kbdoc.DocMeeting:
			rec.hasMeet = true
			rec.meetRev = p.Revision
			if len(p.Content) > 0 {
				if err := json.Unmarshal(p.Content, &rec.meeting); err != nil {
					return nil, validationError(nil, "meeting document is not valid JSON: %v", err)
				}
				if rec.meeting == nil {
					rec.meeting = map[string]json.RawMessage{}
				}
			}
		}
	}
	if rec.meta == nil {
		rec.meta = m
	}
	return rec, nil
}

func (r *rawMeeting) encodeMeeting() ([]byte, error) {
	raw, err := json.MarshalIndent(r.meeting, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

// rawObject returns key as a JSON object map, creating one when absent.
func rawObject(top map[string]json.RawMessage, key string) (map[string]json.RawMessage, bool, error) {
	raw, ok := top[key]
	if !ok || len(raw) == 0 || string(raw) == "null" {
		return map[string]json.RawMessage{}, false, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, true, validationError(nil, "meeting %s block is not valid JSON: %v", key, err)
	}
	if obj == nil {
		obj = map[string]json.RawMessage{}
	}
	return obj, true, nil
}

func putRaw(obj map[string]json.RawMessage, key string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	obj[key] = raw
	return nil
}

func deleteRaw(obj map[string]json.RawMessage, key string) {
	delete(obj, key)
}

// roomInfo is the persisted meeting room block fields the writers and views use.
// RoomInfo is the exported alias of the persisted room block.
type RoomInfo = roomInfo

// FollowupInfo is the exported alias of the persisted follow-up block.
type FollowupInfo = followupInfo

// TranscriptionInfo is the exported alias of the persisted transcription block.
type TranscriptionInfo = transcriptionInfo

type roomInfo struct {
	Attendance string `json:"attendance,omitempty"`
	State      string `json:"state"`
	Problem    string `json:"problem,omitempty"`
	MachineID  string `json:"machine_id,omitempty"`
	SessionID  string `json:"session_id,omitempty"`
	Started    bool   `json:"started,omitempty"`
}

type followupInfo struct {
	MachineID string `json:"machine_id,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	Pending   bool   `json:"pending,omitempty"`
	OpID      string `json:"op_id,omitempty"`
}

type timelineRoleInfo struct {
	At         float64 `json:"at"`
	Attendance string  `json:"attendance"`
}

type spokenSpanInfo struct {
	Start float64 `json:"start"`
	End   float64 `json:"end"`
	Text  string  `json:"text,omitempty"`
}

type timelineInfo struct {
	Roles    []timelineRoleInfo `json:"roles,omitempty"`
	Speaking []spokenSpanInfo   `json:"speaking,omitempty"`
}

type transcriptionInfo struct {
	Mode             string        `json:"mode"`
	State            string        `json:"state,omitempty"`
	Problem          string        `json:"problem,omitempty"`
	Fallback         bool          `json:"fallback,omitempty"`
	Timeline         *timelineInfo `json:"timeline,omitempty"`
	End              float64       `json:"end,omitempty"`
	CompleteAt       time.Time     `json:"complete_at,omitzero"`
	FinalFrom        time.Time     `json:"final_from,omitzero"`
	FinalAt          time.Time     `json:"final_at,omitzero"`
	FinalTries       int           `json:"final_tries,omitempty"`
	FinalUnreachable int           `json:"final_unreachable,omitempty"`
	FinalDone        float64       `json:"final_done,omitempty"`
	Gaps             [][2]float64  `json:"gaps,omitempty"`
	AudioGoneAt      time.Time     `json:"audio_gone_at,omitzero"`
	UsageSeconds     float64       `json:"usage_seconds,omitempty"`
}

func (t *transcriptionInfo) hub() bool { return t != nil && t.Mode == "hub" }

func (t *transcriptionInfo) done() bool {
	return t != nil && (t.State == "final" || t.State == "failed")
}

func (t *transcriptionInfo) audioClosed() bool {
	return t != nil && (!t.FinalFrom.IsZero() || t.done() || !t.AudioGoneAt.IsZero())
}

func (r *rawMeeting) room() (*roomInfo, error) {
	raw, ok := r.meeting["room"]
	if !ok || len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var out roomInfo
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, validationError(nil, "meeting room block is not valid JSON: %v", err)
	}
	return &out, nil
}

func (r *rawMeeting) private() (*bool, error) {
	raw, ok := r.meeting["private"]
	if !ok || len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var v bool
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, validationError(nil, "meeting private mark is not valid JSON: %v", err)
	}
	return &v, nil
}

func (r *rawMeeting) followup() (*followupInfo, error) {
	raw, ok := r.meeting["followup"]
	if !ok || len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var f followupInfo
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, validationError(nil, "meeting followup is not valid JSON: %v", err)
	}
	return &f, nil
}

func (r *rawMeeting) transcription() (*transcriptionInfo, error) {
	raw, ok := r.meeting["transcription"]
	if !ok || len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var t transcriptionInfo
	if err := json.Unmarshal(raw, &t); err != nil {
		return nil, validationError(nil, "meeting transcription is not valid JSON: %v", err)
	}
	return &t, nil
}

func (r *rawMeeting) revs() map[string]int64 {
	out := map[string]int64{}
	raw, ok := r.meeting["revs"]
	if !ok || len(raw) == 0 {
		return out
	}
	_ = json.Unmarshal(raw, &out)
	return out
}

func (r *rawMeeting) roomMeeting() bool {
	_, ok := r.meeting["room"]
	return ok && len(r.meeting["room"]) > 0 && string(r.meeting["room"]) != "null"
}

// attendanceRole mirrors recordingwire.Recording.AttendanceRole: a room
// meeting's role is its room's; a trimmed recording is attended no more.
func (r *rawMeeting) attendanceRole() string {
	role := ""
	if r.meta != nil {
		role = r.meta.Attendance
	}
	if r.hasRoom() {
		if rm, err := r.room(); err == nil && rm != nil {
			role = rm.Attendance
		}
	}
	if role == "" || !r.meta.TrimmedAt.IsZero() {
		return "off"
	}
	return role
}

func (r *rawMeeting) hasRoom() bool {
	raw, ok := r.meeting["room"]
	return ok && len(raw) > 0 && string(raw) != "null"
}

func (r *rawMeeting) attending() bool { return r.attendanceRole() != "off" }

func (r *rawMeeting) hubTranscribed() bool {
	t, err := r.transcription()
	return err == nil && t.hub()
}

// isMeeting mirrors RecordingIsMeeting: uploaded as meeting or minutes asked.
func (r *rawMeeting) isMeeting() bool {
	return r.meta != nil && (r.meta.Kind == KindMeeting || r.meta.MinutesAsked)
}

func (r *rawMeeting) stopped() bool { return r.meta != nil && r.meta.Stopped() }

// speakerSupported mirrors recordingwire.SpeakerTimelineSupported.
func (r *rawMeeting) speakerSupported() bool {
	return r.meta != nil && (r.meta.Kind == KindDay || (r.isMeeting() && r.hubTranscribed()))
}

const (
	partRoom          = "room"
	partPrivate       = "private"
	partFollowup      = "followup"
	partTranscription = "transcription"
	partSpeakers      = "speakers"
)

func bumpMeetingRevs(top map[string]json.RawMessage, parts ...string) error {
	if len(parts) == 0 {
		return nil
	}
	revs, _, err := rawObject(top, "revs")
	if err != nil {
		return err
	}
	for _, p := range parts {
		var cur int64
		if raw, ok := revs[p]; ok {
			_ = json.Unmarshal(raw, &cur)
		}
		if err := putRaw(revs, p, cur+1); err != nil {
			return err
		}
	}
	return putRaw(top, "revs", revs)
}

// finite returns v as a finite number when it is not NaN or an infinity.
func finiteFloat(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

// hub_segments.json's timing vocabulary (recordingwire.TranscriptTiming).
const (
	timingExact  = "exact"
	timingTurn   = "turn"
	timingSpread = "spread"
)

func timingValid(t string) bool {
	return t == timingExact || t == timingTurn || t == timingSpread
}

func effectiveTiming(t string) string {
	if timingValid(t) {
		return t
	}
	return timingSpread
}

// minAudioSample is the sample index helper shared by document and audio
// projections: round seconds at 16 kHz, clamping past the one-day cap.
const audioRate = 16000
const maxAudioSeconds = 24 * 3600

func checkedAudioSample(at float64) (int64, bool) {
	if !finiteFloat(at) || at < 0 {
		return -1, false
	}
	if at >= float64(maxAudioSeconds+1) {
		return int64(maxAudioSeconds)*audioRate + 1, true
	}
	return int64(math.Round(at * audioRate)), true
}

// TimelineRole is the exported alias of one persisted role change.
type TimelineRole = timelineRoleInfo

// SpokenSpan is the exported alias of one persisted speaking span.
type SpokenSpan = spokenSpanInfo

// IsRecordingDeleted reports whether err carries the typed deletion sentinel or
// the host's explicit recording_deleted bridge classification. It deliberately
// does not infer deletion from an ordinary not-found code, error text or process
// history: a cold candidate must reach the same conclusion as a warm one.
func IsRecordingDeleted(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrRecordingDeleted) {
		return true
	}
	if ae := kbport.AsError(err); ae != nil && ae.Deleted() {
		return true
	}
	return false
}
