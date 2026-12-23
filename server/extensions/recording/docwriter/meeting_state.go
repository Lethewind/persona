package docwriter

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// MeetingFollowup is the follow-up conversation state persisted in
// meeting.json. The JSON shape mirrors the legacy meeting record.
type meetingFollowup struct {
	MachineID string `json:"machine_id,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	Pending   bool   `json:"pending,omitempty"`
	OpID      string `json:"op_id,omitempty"`
}

// MeetingFollowup is the exported alias.
type MeetingFollowup = meetingFollowup

// TerminalState is the authoritative completion state of one recording's
// meta document. The minutes and title fields are the persisted orchestration
// markers, read-only so callers can distinguish a first hub end from a
// repeated stop after a process restart.
type terminalState struct {
	Revision int64
	Complete bool
	EndedAt  time.Time
	Stopped  bool

	MinutesState   MinutesState
	MinutesAsked   bool
	MinutesRev     int64
	MinutesVersion int
	MinutesAsks    int

	Title       string
	Renamed     string
	AITitle     string
	AITitleFrom string
	LiveTitles  int
	LiveTitleAt time.Time
}

// TerminalState is the exported alias.
type TerminalState = terminalState

// LiveProjectionStore is the optional storage capability for the complete
// positional live log (live.json). kbport.Store intentionally stays unchanged;
// a C5c client may implement this interface on the same concrete store to
// provide the controlled live-log operation.
type LiveProjectionStore interface {
	SaveLiveProjection(ctx context.Context, id kbdoc.DomainID, segs []Segment) error
}

// ErrLiveLogUnavailable reports that the configured store has no live-log
// capability. Callers should fail closed rather than pretending an in-memory
// projection was durable.
var ErrLiveLogUnavailable = errors.New("live log store is not configured")

var errMeetingStateNoop = errors.New("meeting state update produced no change")

// RecordingTerminal reads the authoritative completion fields from meta.json.
func (s *Service) RecordingTerminal(ctx context.Context, id string) (*TerminalState, error) {
	did, err := domainID(id)
	if err != nil {
		return nil, err
	}
	m, rev, exists, err := s.loadMeta(ctx, did)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, ErrNotFound
	}
	return &TerminalState{
		Revision: rev,
		Complete: m.Complete,
		EndedAt:  m.EndedAt,
		Stopped:  m.Stopped(),

		MinutesState:   m.MinutesState,
		MinutesAsked:   m.MinutesAsked,
		MinutesRev:     m.MinutesRev,
		MinutesVersion: m.MinutesVersion,
		MinutesAsks:    m.MinutesAsks,

		Title:       m.Title,
		Renamed:     m.Renamed,
		AITitle:     m.AITitle,
		AITitleFrom: m.AITitleFrom,
		LiveTitles:  m.LiveTitles,
		LiveTitleAt: m.LiveTitleAt,
	}, nil
}

// ReadMeetingFollowup returns the persisted follow-up state. A recording
// without meeting.json has no follow-up yet and yields (nil, nil).
func (s *Service) ReadMeetingFollowup(ctx context.Context, id string) (*MeetingFollowup, error) {
	did, err := domainID(id)
	if err != nil {
		return nil, err
	}
	part, err := s.store.ReadPart(ctx, did, kbdoc.DocMeeting)
	if err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	var top map[string]json.RawMessage
	if len(part.Content) == 0 {
		return nil, nil
	}
	if err := json.Unmarshal(part.Content, &top); err != nil {
		return nil, validationError(nil, "meeting document is not valid JSON: %v", err)
	}
	raw, ok := top["followup"]
	if !ok || len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var f MeetingFollowup
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, validationError(nil, "meeting followup is not valid JSON: %v", err)
	}
	return &f, nil
}

// WriteMeetingFollowup persists the follow-up state before a session creation
// is attempted, and persists its settled/adopted/cleared result afterwards.
// A nil f removes the field.
func (s *Service) WriteMeetingFollowup(ctx context.Context, id string, f *MeetingFollowup) (*WriteOutcome, error) {
	did, err := domainID(id)
	if err != nil {
		return nil, err
	}
	var encoded []byte
	if f != nil {
		cp := *f
		cp.MachineID = strings.TrimSpace(cp.MachineID)
		cp.SessionID = strings.TrimSpace(cp.SessionID)
		cp.OpID = strings.TrimSpace(cp.OpID)
		encoded, err = json.Marshal(cp)
		if err != nil {
			return nil, err
		}
	}
	out := &WriteOutcome{DomainID: did, Status: StatusStored}
	build := func(attempt int) (kbdoc.Commit, error) {
		_, baseRev, exists, err := s.loadMeta(ctx, did)
		if err != nil {
			return kbdoc.Commit{}, err
		}
		if !exists {
			return kbdoc.Commit{}, ErrNotFound
		}
		out.Revision = baseRev

		raw, tok, err := s.readMeetingForPatch(ctx, did)
		if err != nil {
			return kbdoc.Commit{}, err
		}
		top, err := meetingTop(raw)
		if err != nil {
			return kbdoc.Commit{}, err
		}
		cur, err := followupFromTop(top)
		if err != nil {
			return kbdoc.Commit{}, err
		}
		if equalFollowup(cur, f) {
			return kbdoc.Commit{}, errMeetingStateNoop
		}
		if f == nil {
			delete(top, "followup")
		} else {
			top["followup"] = encoded
		}
		if err := bumpMeetingRevs(top, partFollowup); err != nil {
			return kbdoc.Commit{}, err
		}
		next, err := json.Marshal(top)
		if err != nil {
			return kbdoc.Commit{}, err
		}
		return kbdoc.Commit{
			DomainID:     did,
			BaseRevision: baseRev,
			Docs: []kbdoc.DocPart{{
				Kind:     kbdoc.DocMeeting,
				Content:  next,
				Revision: tok,
			}},
		}, nil
	}
	return s.commitMeetingPatch(ctx, out, build)
}

// SetAttendance persists room.attendance in meeting.json and bumps the room
// revision, mirroring the legacy room attendance write.
func (s *Service) SetAttendance(ctx context.Context, id, attendance string) error {
	did, err := domainID(id)
	if err != nil {
		return err
	}
	attendance = strings.ToLower(strings.TrimSpace(attendance))
	if attendance != "participant" && attendance != "listener" {
		return validationError(nil, "attendance must be participant or listener")
	}
	_, _, err = s.commitMeeting(ctx, did, "", func(rec *rawMeeting) (kbdoc.Commit, bool, error) {
		if !rec.hasMeta {
			return kbdoc.Commit{}, false, ErrNotFound
		}
		rawRoom, ok := rec.meeting["room"]
		obj := map[string]json.RawMessage{}
		if ok && len(rawRoom) > 0 && string(rawRoom) != "null" {
			if err := json.Unmarshal(rawRoom, &obj); err != nil {
				return kbdoc.Commit{}, false, validationError(nil, "meeting room block is not valid JSON: %v", err)
			}
		}
		if obj == nil {
			obj = map[string]json.RawMessage{}
		}
		if !setJSONString(obj, "attendance", attendance) {
			return kbdoc.Commit{}, false, nil
		}
		encoded, err := json.Marshal(obj)
		if err != nil {
			return kbdoc.Commit{}, false, err
		}
		rec.meeting["room"] = encoded
		if err := bumpMeetingRevs(rec.meeting, partRoom); err != nil {
			return kbdoc.Commit{}, false, err
		}
		return rec.meetingCommit(did), true, nil
	})
	return err
}

// MarkRoomStartFailed conditionally demotes the same ready room that produced an owner-actionable turn error. A
// different/replaced room, a stopped recording and an already unavailable/ended/deleted room are left untouched.
func (s *Service) MarkRoomStartFailed(ctx context.Context, id, machine, session string, retryAt time.Time) (bool, error) {
	did, err := domainID(id)
	if err != nil {
		return false, err
	}
	machine, session = strings.TrimSpace(machine), strings.TrimSpace(session)
	if machine == "" || session == "" {
		return false, nil
	}
	if retryAt.IsZero() {
		retryAt = s.clock().Add(time.Minute)
	}
	retryAt = retryAt.UTC()
	_, written, err := s.commitMeeting(ctx, did, "", func(rec *rawMeeting) (kbdoc.Commit, bool, error) {
		if !rec.hasMeta || rec.stopped() {
			return kbdoc.Commit{}, false, nil
		}
		rawRoom, ok := rec.meeting["room"]
		if !ok || len(rawRoom) == 0 || string(rawRoom) == "null" {
			return kbdoc.Commit{}, false, nil
		}
		room := map[string]json.RawMessage{}
		if err := json.Unmarshal(rawRoom, &room); err != nil {
			return kbdoc.Commit{}, false, validationError(nil, "meeting room block is not valid JSON: %v", err)
		}
		var state, roomMachine, roomSession string
		_ = json.Unmarshal(room["state"], &state)
		_ = json.Unmarshal(room["machine_id"], &roomMachine)
		_ = json.Unmarshal(room["session_id"], &roomSession)
		if state != "ready" || roomMachine != machine || roomSession != session {
			return kbdoc.Commit{}, false, nil
		}
		room["state"], _ = json.Marshal("unavailable")
		room["problem"], _ = json.Marshal("start_failed")
		room["retry_at"], _ = json.Marshal(retryAt.UTC())
		encoded, err := json.Marshal(room)
		if err != nil {
			return kbdoc.Commit{}, false, err
		}
		rec.meeting["room"] = encoded
		if err := bumpMeetingRevs(rec.meeting, partRoom); err != nil {
			return kbdoc.Commit{}, false, err
		}
		return rec.meetingCommit(did), true, nil
	})
	return written, err
}

// UpdateCapturePageToken persists capture.page_token. An empty token clears
// it, matching the legacy writer.
func (s *Service) UpdateCapturePageToken(ctx context.Context, id, pageToken string) error {
	pageToken = strings.TrimSpace(pageToken)
	_, err := s.patchMeetingObject(ctx, id, "capture", func(obj map[string]json.RawMessage) (bool, error) {
		return setJSONString(obj, "page_token", pageToken), nil
	})
	return err
}

// UpdateCaptureCard persists non-empty capture card coordinates. Empty values
// leave the stored coordinate untouched.
func (s *Service) UpdateCaptureCard(ctx context.Context, id, messageID, chatID string) error {
	messageID = strings.TrimSpace(messageID)
	chatID = strings.TrimSpace(chatID)
	_, err := s.patchMeetingObject(ctx, id, "capture", func(obj map[string]json.RawMessage) (bool, error) {
		changed := false
		if messageID != "" {
			changed = setJSONString(obj, "card_message_id", messageID) || changed
		}
		if chatID != "" {
			changed = setJSONString(obj, "card_chat_id", chatID) || changed
		}
		return changed, nil
	})
	return err
}

// MarkCaptureOwnerAsked persists the first owner-asked timestamp.
func (s *Service) MarkCaptureOwnerAsked(ctx context.Context, id string, at time.Time) error {
	if at.IsZero() {
		return validationError(nil, "owner-asked time is required")
	}
	at = at.UTC()
	_, err := s.patchMeetingObject(ctx, id, "capture", func(obj map[string]json.RawMessage) (bool, error) {
		var cur time.Time
		if raw, ok := obj["owner_asked_at"]; ok && len(raw) > 0 && string(raw) != "null" {
			if err := json.Unmarshal(raw, &cur); err != nil {
				return false, validationError(nil, "capture.owner_asked_at is not valid JSON: %v", err)
			}
		}
		if !cur.IsZero() {
			return false, nil
		}
		raw, err := json.Marshal(at)
		if err != nil {
			return false, err
		}
		obj["owner_asked_at"] = raw
		return true, nil
	})
	return err
}

// SaveLiveProjection durably replaces the complete positional live log through
// the optional LiveProjectionStore. It never reports an in-memory projection
// as committed when the host lacks the capability.
func (s *Service) SaveLiveProjection(ctx context.Context, id string, segs []Segment) error {
	did, err := domainID(id)
	if err != nil {
		return err
	}
	store, ok := s.store.(LiveProjectionStore)
	if !ok {
		return ErrLiveLogUnavailable
	}
	return store.SaveLiveProjection(ctx, did, segs)
}

func (s *Service) patchMeetingObject(ctx context.Context, id, field string, mutate func(map[string]json.RawMessage) (bool, error)) (*WriteOutcome, error) {
	did, err := domainID(id)
	if err != nil {
		return nil, err
	}
	out := &WriteOutcome{DomainID: did, Status: StatusStored}
	build := func(attempt int) (kbdoc.Commit, error) {
		_, baseRev, exists, err := s.loadMeta(ctx, did)
		if err != nil {
			return kbdoc.Commit{}, err
		}
		if !exists {
			return kbdoc.Commit{}, ErrNotFound
		}
		out.Revision = baseRev
		raw, tok, err := s.readMeetingForPatch(ctx, did)
		if err != nil {
			return kbdoc.Commit{}, err
		}
		top, err := meetingTop(raw)
		if err != nil {
			return kbdoc.Commit{}, err
		}
		var obj map[string]json.RawMessage
		if rawObj, ok := top[field]; ok && len(rawObj) > 0 && string(rawObj) != "null" {
			if err := json.Unmarshal(rawObj, &obj); err != nil {
				return kbdoc.Commit{}, validationError(nil, "meeting %s block is not valid JSON: %v", field, err)
			}
		}
		if obj == nil {
			obj = map[string]json.RawMessage{}
		}
		changed, err := mutate(obj)
		if err != nil {
			return kbdoc.Commit{}, err
		}
		if !changed {
			return kbdoc.Commit{}, errMeetingStateNoop
		}
		encoded, err := json.Marshal(obj)
		if err != nil {
			return kbdoc.Commit{}, err
		}
		top[field] = encoded
		next, err := json.Marshal(top)
		if err != nil {
			return kbdoc.Commit{}, err
		}
		return kbdoc.Commit{
			DomainID:     did,
			BaseRevision: baseRev,
			Docs: []kbdoc.DocPart{{
				Kind:     kbdoc.DocMeeting,
				Content:  next,
				Revision: tok,
			}},
		}, nil
	}
	return s.commitMeetingPatch(ctx, out, build)
}

func (s *Service) readMeetingForPatch(ctx context.Context, did kbdoc.DomainID) ([]byte, int64, error) {
	part, err := s.store.ReadPart(ctx, did, kbdoc.DocMeeting)
	if err != nil {
		if isNotFound(err) {
			return nil, 0, nil
		}
		return nil, 0, err
	}
	return part.Content, part.Revision, nil
}

func (s *Service) commitMeetingPatch(ctx context.Context, out *WriteOutcome, build commitPlan) (*WriteOutcome, error) {
	receipt, _, err := s.commitWithRetry(ctx, "", build)
	if err != nil {
		if errors.Is(err, errMeetingStateNoop) {
			out.Changed = false
			return out, nil
		}
		return nil, err
	}
	out.Revision = receipt.Revision
	out.Changed = true
	return out, nil
}

func meetingTop(raw []byte) (map[string]json.RawMessage, error) {
	top := map[string]json.RawMessage{}
	if len(raw) == 0 {
		return top, nil
	}
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, validationError(nil, "meeting document is not valid JSON: %v", err)
	}
	if top == nil {
		top = map[string]json.RawMessage{}
	}
	return top, nil
}

func followupFromTop(top map[string]json.RawMessage) (*MeetingFollowup, error) {
	raw, ok := top["followup"]
	if !ok || len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var f MeetingFollowup
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, validationError(nil, "meeting followup is not valid JSON: %v", err)
	}
	return &f, nil
}

func equalFollowup(a, b *MeetingFollowup) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.MachineID == b.MachineID && a.SessionID == b.SessionID &&
		a.Pending == b.Pending && a.OpID == b.OpID
}

func setJSONString(obj map[string]json.RawMessage, key, value string) bool {
	if raw, ok := obj[key]; ok {
		var cur string
		if len(raw) > 0 && string(raw) != "null" && json.Unmarshal(raw, &cur) == nil && cur == value {
			return false
		}
	}
	encoded, _ := json.Marshal(value)
	obj[key] = encoded
	return true
}
