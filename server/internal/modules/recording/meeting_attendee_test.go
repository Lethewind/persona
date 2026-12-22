package recording

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// Which sessions never attend, which cannot take a batch now and which are busy, from the fields every client sees
// (docs/assistant/meeting-minutes.md "Feeding the attending session").
func TestAttendeeVerdict(t *testing.T) {
	ok := attendeeFacts{ours: true, online: true, found: true}
	chat := proto.Session{Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle}
	agent := proto.Session{Status: proto.StatusDone, State: proto.StateUnread, PermissionMode: "acceptEdits"}
	with := func(s proto.Session, fn func(*proto.Session)) proto.Session { fn(&s); return s }
	facts := func(fn func(*attendeeFacts)) attendeeFacts { f := ok; fn(&f); return f }
	for _, c := range []struct {
		name string
		sess proto.Session
		f    attendeeFacts
		want string
	}{
		{"an idle Persona chat", chat, ok, ""},
		{"a done Agent", agent, ok, ""},
		{"a stopped Persona chat is resumed", with(chat, func(s *proto.Session) { s.Status, s.State = proto.StatusOffline, proto.StateOffline }), ok, ""},
		{"an interrupted Persona chat is resumed", with(chat, func(s *proto.Session) { s.Status = proto.StatusInterrupted }), ok, ""},

		{"another manager's computer", agent, facts(func(f *attendeeFacts) { f.ours = false }), attendeeNotAllowed},
		{"the health space", with(chat, func(s *proto.Session) { s.Space = SpaceHealth }), ok, attendeeNotAllowed},
		{"a Lark agent conversation", with(chat, func(s *proto.Session) { s.Origin = OriginLarkAgent }), ok, attendeeNotAllowed},
		{"a channel's conversation", with(chat, func(s *proto.Session) { s.Origin = OriginChannel }), ok, attendeeNotAllowed},
		{"an extension's conversation", with(chat, func(s *proto.Session) { s.Origin = OriginExtension }), ok, attendeeNotAllowed},
		{"the inbox's AI twin", with(chat, func(s *proto.Session) { s.Origin = OriginInbox }), ok, attendeeNotAllowed},
		{"opened by an extension", with(chat, func(s *proto.Session) { s.OpenedBy = "ext-example" }), ok, attendeeNotAllowed},
		{"a guest conversation", chat, facts(func(f *attendeeFacts) { f.guest = true }), attendeeNotAllowed},
		{"a task's own conversation may attend", with(chat, func(s *proto.Session) { s.Origin = OriginTask }), ok, ""},
		{"a chat that never asks", with(chat, func(s *proto.Session) { s.PermissionMode = proto.ModeBypass }), ok, attendeeNotAllowed},
		{"an Agent that never asks", with(agent, func(s *proto.Session) { s.PermissionMode = proto.ModeBypass }), ok, attendeeNotAllowed},
		{"not allowed before busy", with(agent, func(s *proto.Session) { s.PermissionMode, s.Status = proto.ModeBypass, proto.StatusWorking }), ok, attendeeNotAllowed},

		{"its computer offline", agent, facts(func(f *attendeeFacts) { f.online = false }), attendeeUnavailable},
		{"gone", agent, facts(func(f *attendeeFacts) { f.found = false }), attendeeUnavailable},
		{"a closed Agent is not resumed", with(agent, func(s *proto.Session) { s.Status, s.State = proto.StatusOffline, proto.StateOffline }), ok, attendeeUnavailable},
		{"an interrupted Agent", with(agent, func(s *proto.Session) { s.Status = proto.StatusInterrupted }), ok, attendeeUnavailable},
		{"an Agent that takes no messages", with(agent, func(s *proto.Session) { s.SourceKind, s.Capabilities = "codex_app", &proto.SessionCapabilities{} }), ok, attendeeUnavailable},
		{"a subagent", with(agent, func(s *proto.Session) { s.IsSubagent = true }), ok, attendeeUnavailable},
		{"where a chat comes from cannot be told", chat, facts(func(f *attendeeFacts) { f.unknown = true }), attendeeUnavailable},

		{"working", with(agent, func(s *proto.Session) { s.Status, s.State = proto.StatusWorking, proto.StateWorking }), ok, attendeeBusy},
		{"starting", with(chat, func(s *proto.Session) { s.Starting = true }), ok, attendeeBusy},
		{"waiting on a card", with(agent, func(s *proto.Session) { s.PendingInteractions = 1 }), ok, attendeeBusy},
		{"blocked on a dialog", with(agent, func(s *proto.Session) { s.Status, s.State = proto.StatusBlocked, proto.StateNeedsYou }), ok, attendeeBusy},
		{"background work", with(agent, func(s *proto.Session) { s.State, s.BackgroundWorking = proto.StateWorking, true }), ok, attendeeBusy},
		{"waiting for a usage limit", with(agent, func(s *proto.Session) { s.TurnErrorResumes = true }), ok, attendeeBusy},
		{"status unknown", with(agent, func(s *proto.Session) { s.Status = proto.StatusUnknown }), ok, attendeeBusy},
		{"a turn just ended", agent, facts(func(f *attendeeFacts) { f.settling = true }), attendeeBusy},
		{"a batch's turn under way", chat, facts(func(f *attendeeFacts) { f.running = true }), attendeeBusy},
	} {
		if got := attendeeVerdict(c.sess, c.f); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestAttendeeCheckForRefusesUnverifiedOrForeignMeetingRoom(t *testing.T) {
	r := newRoomFixture(t)
	sid := r.roomUp(meetingRec, "listener")

	// Verified own room is allowed for its own recording.
	if _, got := r.s.attendeeCheckFor(context.Background(), recordingwire.SessionRef{MachineID: "server", SessionID: sid}, time.Now(), meetingRec); got != "" {
		t.Fatalf("own verified room verdict = %q, want empty", got)
	}

	// Another meeting's room whose guest entry is missing on this machine (e.g., dropped or stored under a
	// pre-canonical machine id) must still be refused when checking for meetingRec.
	foreignSID := "room-foreign-session"
	otherRec := "22222222-2222-4222-8222-222222222222"
	r.s.originSet(context.Background(), "server", foreignSID, OriginMeeting, otherRec, "")
	r.f.mu.Lock()
	r.f.sessions["server"] = append(r.f.sessions["server"], proto.Session{
		SessionID: foreignSID,
		Assistant: true,
		Status:    proto.StatusIdle,
		State:     proto.StateIdle,
		Origin:    OriginMeeting,
	})
	r.f.mu.Unlock()
	if _, got := r.s.attendeeCheckFor(context.Background(), recordingwire.SessionRef{MachineID: "server", SessionID: foreignSID}, time.Now(), meetingRec); got != attendeeNotAllowed {
		t.Fatalf("foreign room without guest entry verdict = %q, want %q", got, attendeeNotAllowed)
	}

	// Even when the session claims OriginMeeting for meetingRec, dropping its guest entry means guest restrictions
	// are not verified; attendeeCheckFor must fail closed instead of allowing it.
	if err := r.s.guestDrop(context.Background(), sid); err != nil {
		t.Fatal(err)
	}
	if _, got := r.s.attendeeCheckFor(context.Background(), recordingwire.SessionRef{MachineID: "server", SessionID: sid}, time.Now(), meetingRec); got != attendeeNotAllowed {
		t.Fatalf("unverified room after guestDrop verdict = %q, want %q", got, attendeeNotAllowed)
	}
}

type absorbedGuestRecord struct {
	machine string
	roomRec string
	tools   []string
}

// absorbedAttendeeHost wraps Host to model machine-id absorption with production meetingsessionapp
// semantics: GuestOf requires exact machine-id equality, while RoomOf uses SameMachine.
type absorbedAttendeeHost struct {
	Host
	absorbed map[string]string
	guests   map[string]absorbedGuestRecord
	roomErr  error
}

func (h *absorbedAttendeeHost) CanonicalMachine(machine string) string {
	if canon, ok := h.absorbed[machine]; ok {
		return canon
	}
	return h.Host.CanonicalMachine(machine)
}

func (h *absorbedAttendeeHost) SameMachine(a, b string) bool {
	return h.CanonicalMachine(a) == h.CanonicalMachine(b)
}

func (h *absorbedAttendeeHost) GuestOf(_ context.Context, machine, session string) ([]string, bool, error) {
	rec, ok := h.guests[session]
	if !ok || rec.machine != machine {
		return nil, false, nil
	}
	return append([]string(nil), rec.tools...), true, nil
}

func (h *absorbedAttendeeHost) RoomOf(_ context.Context, machine, session string) (string, bool, error) {
	if h.roomErr != nil {
		return "", false, h.roomErr
	}
	rec, ok := h.guests[session]
	if !ok || rec.roomRec == "" || !h.SameMachine(rec.machine, machine) {
		return "", false, nil
	}
	return rec.roomRec, true, nil
}

func TestAttendeeCheckReadAfterMachineAbsorption(t *testing.T) {
	const (
		oldMachine = "old-server"
		newMachine = "server"
		otherRec   = "22222222-2222-4222-8222-222222222222"
	)
	r := newRoomFixture(t)
	h := &absorbedAttendeeHost{
		Host:     r.s.h,
		absorbed: map[string]string{oldMachine: newMachine},
		guests: map[string]absorbedGuestRecord{
			"room-own":     {machine: oldMachine, roomRec: meetingRec, tools: []string{"meeting_lines"}},
			"room-foreign": {machine: oldMachine, roomRec: otherRec, tools: []string{"meeting_lines"}},
			"plain-guest":  {machine: oldMachine, tools: []string{"connector_tool"}},
		},
	}
	s := New(h, nil)
	s.originSet(context.Background(), oldMachine, "room-own", OriginMeeting, meetingRec, "")
	r.f.mu.Lock()
	r.f.sessions[newMachine] = append(r.f.sessions[newMachine],
		proto.Session{SessionID: "room-own", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle, Origin: OriginMeeting},
		proto.Session{SessionID: "room-foreign", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle},
		proto.Session{SessionID: "plain-guest", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle},
		proto.Session{SessionID: "ordinary-chat", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle},
	)
	r.f.mu.Unlock()

	ctx := context.Background()
	now := time.Now()

	t.Run("own_room_via_absorbed_machine_id", func(t *testing.T) {
		target, got := s.attendeeCheckFor(ctx, recordingwire.SessionRef{MachineID: oldMachine, SessionID: "room-own"}, now, meetingRec)
		if got != "" {
			t.Fatalf("own room after absorption verdict = %q, want empty", got)
		}
		if target.ref.MachineID != newMachine {
			t.Fatalf("target machine = %q, want canonical %q", target.ref.MachineID, newMachine)
		}
		compacting := &roomRead{
			found: true,
			row: proto.Session{
				SessionID:  "room-own",
				Assistant:  true,
				Status:     proto.StatusIdle,
				State:      proto.StateIdle,
				Origin:     OriginMeeting,
				Compaction: &proto.Compaction{State: proto.CompactionRunning},
			},
		}
		if _, got := s.attendeeCheckRead(ctx, recordingwire.SessionRef{MachineID: oldMachine, SessionID: "room-own"}, now, meetingRec, compacting); got != attendeeBusy {
			t.Fatalf("compacting own room verdict = %q, want %q", got, attendeeBusy)
		}
	})

	t.Run("own_room_via_canonical_machine_id", func(t *testing.T) {
		if _, got := s.attendeeCheckFor(ctx, recordingwire.SessionRef{MachineID: newMachine, SessionID: "room-own"}, now, meetingRec); got != "" {
			t.Fatalf("own room via canonical machine verdict = %q, want empty", got)
		}
	})

	t.Run("foreign_room_without_origin_entry", func(t *testing.T) {
		if _, got := s.attendeeCheckFor(ctx, recordingwire.SessionRef{MachineID: newMachine, SessionID: "room-foreign"}, now, meetingRec); got != attendeeNotAllowed {
			t.Fatalf("foreign room after absorption verdict = %q, want %q", got, attendeeNotAllowed)
		}
	})

	t.Run("plain_guest_via_absorbed_machine_id", func(t *testing.T) {
		if _, got := s.attendeeCheck(ctx, recordingwire.SessionRef{MachineID: oldMachine, SessionID: "plain-guest"}, now); got != attendeeNotAllowed {
			t.Fatalf("plain guest via absorbed machine verdict = %q, want %q", got, attendeeNotAllowed)
		}
	})

	t.Run("room_lookup_error_fails_closed", func(t *testing.T) {
		h.roomErr = errors.New("guest book unreadable")
		defer func() { h.roomErr = nil }()
		if _, got := s.attendeeCheckFor(ctx, recordingwire.SessionRef{MachineID: newMachine, SessionID: "ordinary-chat"}, now, meetingRec); got != attendeeUnavailable {
			t.Fatalf("roomOf error verdict = %q, want %q", got, attendeeUnavailable)
		}
	})
}
