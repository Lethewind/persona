package meetingbook

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/recordinghost"
	"github.com/nwverse/persona/server/internal/rpc"
)

type c5dRoomFake struct {
	C5c2Assistant
	row     proto.Session
	lastSeq int
	sendErr error
	sends   int
	origins map[string]recordinghost.Origin
}

func (f *c5dRoomFake) MainSession(context.Context) (string, string) { return "m1", "main" }
func (f *c5dRoomFake) SameMachine(a, b string) bool                 { return a == b }
func (f *c5dRoomFake) ConversationOrigins() (map[string]recordinghost.Origin, bool) {
	return f.origins, true
}
func (f *c5dRoomFake) SendParams(_ context.Context, p assistantwire.SendParams) (map[string]any, error) {
	return p.Params, nil
}
func (f *c5dRoomFake) SendOnce(context.Context, string, map[string]any) error {
	f.sends++
	return f.sendErr
}
func (f *c5dRoomFake) UserSpoke(context.Context, assistantwire.SessionRef) {}
func (f *c5dRoomFake) AttendeeRow(context.Context, string, string) (proto.Session, bool, error) {
	return f.row, true, nil
}
func (f *c5dRoomFake) LastSeq(context.Context, string, string) int { return f.lastSeq }

type c5dTranscript struct {
	mu    sync.RWMutex
	items []proto.Item
}

func (s *c5dTranscript) ItemsAfter(_ context.Context, after int) ([]proto.Item, bool, int, string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []proto.Item
	to := after
	for _, item := range s.items {
		if item.Seq <= after {
			continue
		}
		out = append(out, item)
		to = item.Seq
	}
	return out, false, to, "", nil
}

func (s *c5dTranscript) Full(context.Context, string) (proto.Item, error) {
	return proto.Item{}, errors.New("no full item")
}

func (s *c5dTranscript) set(items ...proto.Item) {
	s.mu.Lock()
	s.items = slices.Clone(items)
	s.mu.Unlock()
}

type c5dRoomHarness struct {
	t          *testing.T
	backend    *c5c2Backend
	fake       *c5dRoomFake
	transcript *c5dTranscript
	ctx        context.Context
}

func newC5dRoomHarness(t *testing.T, items ...proto.Item) *c5dRoomHarness {
	t.Helper()
	transcript := &c5dTranscript{items: slices.Clone(items)}
	fake := &c5dRoomFake{
		row:     proto.Session{UpdatedAt: time.Now().Add(time.Second)},
		lastSeq: 10,
		origins: map[string]recordinghost.Origin{
			"room-1": {Origin: c5c2OriginMeeting, Ref: "rec-1", Machine: "m1"},
		},
	}
	deps := C5c2Deps{
		ReadTurn: func(ctx context.Context, run *channel.Run) (channel.Reading, error) {
			return channel.ReadTurn(ctx, transcript, run)
		},
		RoomOf: func(_ context.Context, _, session string) (string, bool, error) {
			switch session {
			case "room-1", "room-2":
				return "rec-1", true, nil
			default:
				return "", false, nil
			}
		},
		GuestOf: func(_ context.Context, _, session string) ([]string, bool, error) {
			if session == "room-1" || session == "room-2" {
				return []string{"meeting_earlier"}, true, nil
			}
			return nil, false, nil
		},
	}
	assistant := NewC5c2Assistant(fake, deps)
	backend := &c5c2Backend{ports: (&Ports{}).WithC5c2Assistant(assistant)}
	return &c5dRoomHarness{t: t, backend: backend, fake: fake, transcript: transcript,
		ctx: WithRoomTurnRun(context.Background(), "run-1")}
}

func c5dTurn(start int, msgID, answer string) []proto.Item {
	return []proto.Item{
		{Seq: start, Role: "user", Kind: proto.KindText, Text: "question", ClientMsgID: msgID},
		{Seq: start + 1, Role: "assistant", Kind: proto.KindText, Text: answer},
		{Seq: start + 2, Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{DurationMS: 1}},
	}
}

func (h *c5dRoomHarness) send(recording, session, msgID string) BoundSendResult {
	h.t.Helper()
	out, err := h.backend.SendBound(h.ctx, SendBoundRequest{
		DomainRef: DomainRef{RecordingID: recording},
		Target:    SessionRef{MachineID: "m1", SessionID: session},
		Mode:      BoundModeRoom, ClientMessageID: msgID, Text: "question",
	})
	if err != nil {
		h.t.Fatalf("SendBound: %v", err)
	}
	return out
}

func (h *c5dRoomHarness) read(recording, session, msgID string) (RoomTurnResult, error) {
	return h.backend.ReadRoomTurn(h.ctx, RoomTurnRequest{
		DomainRef: DomainRef{RecordingID: recording},
		Target:    SessionRef{MachineID: "m1", SessionID: session}, ClientMessageID: msgID,
	})
}

func TestRecordingC5dRoomTurnExactMessage(t *testing.T) {
	items := c5dTurn(11, "ask-1", "first answer")
	items = append(items, c5dTurn(14, "ask-2", "second answer")...)
	h := newC5dRoomHarness(t, items...)
	if out := h.send("rec-1", "room-1", "ask-1"); out.State != BoundDeliverySent {
		t.Fatalf("send state = %q", out.State)
	}
	got, err := h.read("rec-1", "room-1", "ask-1")
	if err != nil || got.Text != "first answer" {
		t.Fatalf("first exact turn = %+v, %v", got, err)
	}
	if _, err := h.read("rec-1", "room-1", "missing"); !errors.Is(err, ErrRoomTurnEvidence) {
		t.Fatalf("wrong message id error = %v, want evidence failure", err)
	}
	if _, err := h.read("rec-1", "other-room", "ask-1"); !errors.Is(err, ErrBoundTargetForbidden) {
		t.Fatalf("wrong room error = %v, want forbidden", err)
	}
	if _, err := h.read("rec-2", "room-1", "ask-1"); !errors.Is(err, ErrBoundTargetForbidden) {
		t.Fatalf("wrong recording error = %v, want forbidden", err)
	}
	oldRun := WithRoomTurnRun(context.Background(), "run-old")
	_, err = h.backend.ReadRoomTurn(oldRun, RoomTurnRequest{
		DomainRef: DomainRef{RecordingID: "rec-1"}, Target: SessionRef{MachineID: "m1", SessionID: "room-1"},
		ClientMessageID: "ask-1",
	})
	if !errors.Is(err, ErrRoomTurnEvidence) {
		t.Fatalf("old bridge generation error = %v, want evidence failure", err)
	}
}

func TestRecordingC5dRoomTurnPendingAndUnownedTail(t *testing.T) {
	t.Run("pending until exact turn settles", func(t *testing.T) {
		h := newC5dRoomHarness(t)
		h.transcript.set(c5dTurn(11, "ask-1", "")[:1]...)
		h.fake.row = proto.Session{Status: proto.StatusWorking, Starting: true}
		h.send("rec-1", "room-1", "ask-1")
		if _, err := h.read("rec-1", "room-1", "ask-1"); !errors.Is(err, ErrRoomTurnPending) {
			t.Fatalf("unfinished turn error = %v, want pending", err)
		}
		h.transcript.set(c5dTurn(11, "ask-1", "answer")...)
		h.fake.row = proto.Session{UpdatedAt: time.Now().Add(time.Second)}
		got, err := h.read("rec-1", "room-1", "ask-1")
		if err != nil || got.Text != "answer" {
			t.Fatalf("settled turn = %+v, %v", got, err)
		}
	})
	t.Run("later transcript cannot substitute for missing message", func(t *testing.T) {
		items := c5dTurn(11, "other-message", "not this answer")
		h := newC5dRoomHarness(t, items...)
		h.send("rec-1", "room-1", "ask-1")
		_, err := h.read("rec-1", "room-1", "ask-1")
		if !errors.Is(err, ErrRoomTurnEvidence) {
			t.Fatalf("unowned tail error = %v, want evidence failure", err)
		}
	})
}

func TestRecordingC5dRoomTurnOwnerActionable(t *testing.T) {
	tests := []struct {
		name      string
		row       proto.Session
		wantError bool
		action    bool
	}{
		{name: "previous error ignored", row: proto.Session{
			UpdatedAt: time.Now().Add(-time.Hour), TurnError: "old failure",
		}},
		{name: "transient stays non-actionable", row: proto.Session{
			UpdatedAt: time.Now().Add(time.Second), TurnError: "temporary upstream failure", TurnErrorKind: proto.TurnErrorTransient,
		}, wantError: true},
		{name: "sign in is actionable", row: proto.Session{
			UpdatedAt: time.Now().Add(time.Second), TurnError: "Please sign in",
			TurnErrorCode: proto.TurnErrorNotLoggedIn, TurnErrorKind: proto.TurnErrorUser,
		}, wantError: true, action: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newC5dRoomHarness(t, c5dTurn(11, "ask-1", "current answer")...)
			h.fake.row = tc.row
			h.send("rec-1", "room-1", "ask-1")
			got, err := h.read("rec-1", "room-1", "ask-1")
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantError {
				if got.TurnError == "" || got.OwnerActionable != tc.action {
					t.Fatalf("error classification = %+v", got)
				}
			} else if got.TurnError != "" || got.Text != "current answer" || got.OwnerActionable {
				t.Fatalf("previous error leaked into result = %+v", got)
			}
		})
	}
}

func TestRecordingC5dRoomTurnSourcesScopedAndRepeatable(t *testing.T) {
	h := newC5dRoomHarness(t, c5dTurn(11, "ask-1", "first")...)
	h.send("rec-1", "room-1", "ask-1")
	req := RoomTurnRequest{DomainRef: DomainRef{RecordingID: "rec-1"},
		Target: SessionRef{MachineID: "m1", SessionID: "room-1"}, ClientMessageID: "ask-1"}
	h.backend.ports.NoteVisibleRoomTurnSources(h.ctx, req, []RoomTurnSource{
		{Kind: "recording", ID: "r1", Name: "Recording 1"},
		{Kind: "project", ID: "p1", Name: "Project 1"},
		{Kind: "recording", ID: "r1", Name: "duplicate"},
		{Kind: "recording", ID: "r2", Name: "Recording 2"},
		{Kind: "project", ID: "p2", Name: "Project 2"},
		{Kind: "recording", ID: "r3", Name: "Recording 3"},
		{Kind: "project", ID: "p3", Name: "Project 3"},
		{Kind: "recording", ID: "r4", Name: "Over cap"},
		{Kind: "other", ID: "not-allowed"},
	})
	other := req
	other.Target.SessionID = "room-2"
	other.ClientMessageID = "ask-2"
	h.backend.ports.NoteVisibleRoomTurnSources(h.ctx, other, []RoomTurnSource{{Kind: "recording", ID: "other-room"}})
	first, err := h.read("rec-1", "room-1", "ask-1")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"r1", "p1", "r2", "p2", "r3", "p3"}
	if len(first.Sources) != len(want) {
		t.Fatalf("sources = %+v, want %v", first.Sources, want)
	}
	for i, id := range want {
		if first.Sources[i].ID != id {
			t.Fatalf("source %d = %q, want %q", i, first.Sources[i].ID, id)
		}
	}
	h.fake.row = proto.Session{UpdatedAt: time.Now().Add(time.Minute), TurnError: "a later turn failed", TurnErrorKind: proto.TurnErrorUser}
	again, err := h.read("rec-1", "room-1", "ask-1")
	if err != nil || !slices.Equal(first.Sources, again.Sources) || again.Text != first.Text || again.TurnError != "" {
		t.Fatalf("repeat read = %+v, %v; first %+v", again, err, first)
	}
}

func TestRecordingC5dRoomTurnUnknownSendNeverRepeats(t *testing.T) {
	t.Run("unknown", func(t *testing.T) {
		h := newC5dRoomHarness(t)
		h.fake.sendErr = errors.New("connection lost after write")
		out := h.send("rec-1", "room-1", "ask-1")
		if out.State != BoundDeliveryUnknown || h.fake.sends != 1 {
			t.Fatalf("first send = %+v, sends %d", out, h.fake.sends)
		}
		out, err := h.backend.SendBound(h.ctx, SendBoundRequest{
			DomainRef: DomainRef{RecordingID: "rec-1"}, Target: SessionRef{MachineID: "m1", SessionID: "room-1"},
			Mode: BoundModeRoom, ClientMessageID: "ask-1", Text: "question",
		})
		if err != nil || out.State != BoundDeliveryUnknown || h.fake.sends != 1 {
			t.Fatalf("retry = %+v, %v, sends %d", out, err, h.fake.sends)
		}
	})
	t.Run("definitely not sent may retry", func(t *testing.T) {
		h := newC5dRoomHarness(t)
		h.fake.sendErr = rpc.ErrNotSent
		out := h.send("rec-1", "room-1", "ask-1")
		if out.State != BoundDeliveryNotSent {
			t.Fatalf("first send = %+v", out)
		}
		h.fake.sendErr = nil
		out = h.send("rec-1", "room-1", "ask-1")
		if out.State != BoundDeliverySent || h.fake.sends != 2 {
			t.Fatalf("retry = %+v, sends %d", out, h.fake.sends)
		}
	})
}
