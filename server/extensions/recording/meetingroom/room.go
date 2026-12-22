package meetingroom

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/extensions/recording/livealgo"
)

// roomBinding is the extension-side projection of a meeting room conversation
// and its host bookkeeping. The authoritative guest/room mapping lives in
// sessionport; this record carries the lifecycle fields the room state machine
// and role/lean rules read.
type roomBinding struct {
	ID         string
	State      RoomState
	Problem    string
	Machine    string
	Session    string
	Attendance AttendanceRole
	Told       string
	ToldN      int
	Pending    bool
	StartingAt time.Time
	RetryAt    time.Time
	EndingAt   time.Time
	Started    bool
	Batching   int
	Lean       roomLean
}

// RoomBinding is the exported alias.
type RoomBinding = roomBinding

// roomLean is the lean-room bookkeeping projection (recordingwire.MeetingRoomLean).
type roomLean struct {
	ListsAt          time.Time
	ListsDue         bool
	Tokens           int32
	TokensStale      int32
	SpanAt           int
	CompactedAt      time.Time
	Compactions      int
	CompactStartedAt time.Time
	CompactFed       int
	CompactSeen      time.Time
	Attempts         int
	RetryAt          time.Time
	Never            bool
}

// RoomLean is the exported alias.
type RoomLean = roomLean

// RoomBindings is the in-memory room book the service maintains alongside the
// session port. The host persists the same fields in meeting.json; this store
// is the deterministic, injectable projection for library users and tests.
type roomBindings struct {
	mu   sync.RWMutex
	byID map[string]*roomBinding
}

func newRoomBindings() *roomBindings { return &roomBindings{byID: map[string]*roomBinding{}} }

// cloneBinding keeps callers from mutating a stored record after the lock is
// released. roomLean contains only value fields, so a shallow copy is complete.
func cloneBinding(r *roomBinding) *roomBinding {
	if r == nil {
		return nil
	}
	cp := *r
	return &cp
}

// Get returns a copy of the binding for id. Mutating it does not change the
// registry; use Update for read-modify-write transitions.
func (b *roomBindings) Get(id string) *roomBinding {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return cloneBinding(b.byID[id])
}

// Put stores a copy of r.
func (b *roomBindings) Put(r *roomBinding) {
	if r == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.byID[r.ID] = cloneBinding(r)
}

// Update applies fn to the stored binding under the write lock, creating it
// when absent, and returns a copy of the result.
func (b *roomBindings) Update(id string, fn func(*roomBinding)) *roomBinding {
	b.mu.Lock()
	defer b.mu.Unlock()
	r := b.byID[id]
	if r == nil {
		r = &roomBinding{ID: id}
		b.byID[id] = r
	}
	if fn != nil {
		fn(r)
	}
	return cloneBinding(r)
}

// BeginEnding atomically marks id as stopping. It reports whether an earlier
// call already marked it.
func (b *roomBindings) BeginEnding(id string, at time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	r := b.byID[id]
	if r == nil {
		r = &roomBinding{ID: id}
		b.byID[id] = r
	}
	if !r.EndingAt.IsZero() {
		return true
	}
	r.EndingAt = at
	return false
}

// ClearEnding removes a stop marker after the stop frame could not be sent.
func (b *roomBindings) ClearEnding(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if r := b.byID[id]; r != nil {
		r.EndingAt = time.Time{}
	}
}

// Delete removes a binding.
func (b *roomBindings) Delete(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.byID, id)
}

// DeleteSession removes any binding whose room conversation is session.
func (b *roomBindings) DeleteSession(session string) {
	if session == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for id, r := range b.byID {
		if r.Session == session {
			delete(b.byID, id)
		}
	}
}

// GetBySession returns a copy of the binding whose real room conversation is
// session.
func (b *roomBindings) GetBySession(session string) *roomBinding {
	if session == "" {
		return nil
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, r := range b.byID {
		if r.Session == session {
			return cloneBinding(r)
		}
	}
	return nil
}

// RoomOf asks the session book which recording owns machine's session.
func (s *Service) RoomOf(ctx context.Context, machine, session string) (string, bool, error) {
	if s.sessions == nil {
		return "", false, ErrPortMissing
	}
	return s.sessions.RoomOf(ctx, machine, session)
}

// GuestOf returns a session's guest tools and guest flag.
func (s *Service) GuestOf(ctx context.Context, machine, session string) ([]string, bool, error) {
	if s.sessions == nil {
		return nil, false, ErrPortMissing
	}
	return s.sessions.GuestOf(ctx, machine, session)
}

// IsRoom reports whether session is a room on any machine.
func (s *Service) IsRoom(session string) bool {
	if s.sessions == nil {
		return false
	}
	return s.sessions.IsRoom(session)
}

// BindRoom registers the room conversation for recording. roomSession is the
// real conversation id; when it is empty, or when the caller passes the
// recording id in both positions, the deterministic room session is used. An
// already stored session takes precedence over deriving a new one. The second
// id passed to the session book is the recording/domain id, never the room
// conversation id. The local projection is keyed by recording id and retains
// the real session id for cleanup.
func (s *Service) BindRoom(ctx context.Context, machine, roomSession, recording string, tools ...string) error {
	if s.sessions == nil {
		return ErrPortMissing
	}
	recordingID := recording
	if recordingID == "" {
		recordingID = roomSession
	}
	sessionID := roomSession
	if sessionID == "" || sessionID == recordingID {
		if r := s.rooms.bindings.Get(recordingID); r != nil && r.Session != "" && r.Session != recordingID {
			sessionID = r.Session
		} else {
			sessionID = roomSessionID(recordingID)
		}
	}
	domain := recording
	if domain == "" {
		domain = recordingID
	}
	if err := s.sessions.GuestSetRoom(ctx, machine, sessionID, domain, tools...); err != nil {
		return err
	}
	s.rooms.bindings.Update(recordingID, func(r *roomBinding) {
		r.Machine = machine
		r.Session = sessionID
		if len(tools) > 0 {
			r.State = RoomReady
		}
	})
	return nil
}

// roomSessionFor resolves the real guest/room conversation id for a recording
// key (or for a session id itself when that is what the caller passes).
func (s *Service) roomSessionFor(id string) string {
	if r := s.rooms.bindings.Get(id); r != nil && r.Session != "" {
		return r.Session
	}
	if r := s.rooms.bindings.GetBySession(id); r != nil {
		return id
	}
	if s.sessions != nil && s.sessions.IsRoom(id) {
		return id
	}
	return roomSessionID(id)
}

func (s *Service) forgetRoom(id, session string) {
	s.rooms.bindings.Delete(id)
	s.rooms.bindings.DeleteSession(session)
}

// DropRoom forgets a guest/room conversation in the session book and the local
// projection. It is idempotent. The session book receives the stored room
// conversation id, not the recording id.
func (s *Service) DropRoom(ctx context.Context, id string) error {
	session := s.roomSessionFor(id)
	if s.sessions != nil {
		if err := s.sessions.GuestDrop(ctx, session); err != nil {
			return err
		}
	}
	s.forgetRoom(id, session)
	return nil
}

// roomSessionID is the deterministic room conversation id (livealgo rule).
func roomSessionID(recordingID string) string {
	return livealgo.MeetingSessionID(recordingID, "room")
}

// SetAttendance updates the room role and returns a copy of the binding. The
// route accepts only participant/listener here; notes/off are set by other
// surfaces.
func (s *Service) SetAttendance(id string, role AttendanceRole) *roomBinding {
	return s.rooms.bindings.Update(id, func(r *roomBinding) { r.Attendance = role })
}

// RoomTold computes the marker the room should be told for its role, porting
// roomTold. For a participant with an open feed the reason is appended; when
// the feed is closed a previously told reason for the same role is retained so
// the role is not told back and forth.
func RoomTold(role AttendanceRole, told string, reason string, feedOpen bool) string {
	if role != RoleParticipant {
		return role
	}
	if !feedOpen {
		if base, r, ok := splitRoleTold(told); ok && base == role {
			return role + "/" + r
		}
		return role
	}
	if reason == "" {
		return role
	}
	return role + "/" + reason
}

// splitRoleTold splits "participant/reason".
func splitRoleTold(told string) (base, reason string, ok bool) {
	for i := 0; i < len(told); i++ {
		if told[i] == '/' {
			return told[:i], told[i+1:], true
		}
	}
	return "", "", false
}

// RoleMessageID builds the exact role message id:
// role-<id>-<toldN+1>-<told with slashes replaced by dashes>.
func RoleMessageID(id string, toldN int, told string) string {
	safe := replaceAll(told, "/", "-")
	return "role-" + id + "-" + itoa(toldN+1) + "-" + safe
}

func replaceAll(s, old, new string) string {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if i+len(old) <= len(s) && s[i:i+len(old)] == old {
			out = append(out, new...)
			i += len(old) - 1
			continue
		}
		out = append(out, s[i])
	}
	return string(out)
}

// RoomStartWithin is how long a starting room is retried before it is declared
// start_failed.
const RoomStartWithin = 2 * time.Minute

// RoomRetry is the unavailable/start-failed retry interval.
const RoomRetry = time.Minute

// NextRoomLook is the pure roomLook transition decision for the lifecycle
// state machine. It returns the next state and a suggested look delay. The
// caller performs IO/registration; this keeps the transitions testable.
type roomLookInput struct {
	State      RoomState
	Ended      bool
	Attending  bool
	StartingAt time.Time
	Now        time.Time
}

// RoomLookInput is the exported alias of the look-transition input.
type RoomLookInput = roomLookInput

type roomLookDecision struct {
	NextState RoomState
	Delay     time.Duration
	Start     bool
}

// RoomLookDecision is the exported alias of the look-transition result.
type RoomLookDecision = roomLookDecision

// DecideRoomLook ports the state transitions that need no IO:
//   - none/"" : start when attending and not ended;
//   - starting: after RoomStartWithin declare unavailable/start_failed;
//   - unavailable: retry after RetryAt (caller passes Now vs RetryAt);
//   - ready: feed (caller decides); ended -> ending;
//   - ended/deleted: no further look.
func DecideRoomLook(in roomLookInput, retryAt time.Time) roomLookDecision {
	switch in.State {
	case "", RoomNone:
		if in.Ended || !in.Attending {
			return roomLookDecision{NextState: in.State}
		}
		return roomLookDecision{NextState: RoomStarting, Start: true}
	case RoomStarting:
		if in.Ended {
			return roomLookDecision{NextState: RoomEnded}
		}
		if !in.StartingAt.IsZero() && in.Now.Sub(in.StartingAt) >= RoomStartWithin {
			return roomLookDecision{NextState: RoomUnavailable, Delay: RoomRetry}
		}
		return roomLookDecision{NextState: RoomStarting, Start: true}
	case RoomUnavailable:
		if in.Ended {
			return roomLookDecision{NextState: RoomEnded}
		}
		if !retryAt.IsZero() && in.Now.Before(retryAt) {
			return roomLookDecision{NextState: RoomUnavailable, Delay: retryAt.Sub(in.Now)}
		}
		return roomLookDecision{NextState: RoomStarting, Start: true}
	case RoomReady:
		if in.Ended {
			return roomLookDecision{NextState: RoomEnded}
		}
		return roomLookDecision{NextState: RoomReady}
	case RoomEnded, RoomDeleted:
		return roomLookDecision{NextState: in.State}
	default:
		return roomLookDecision{NextState: in.State}
	}
}
