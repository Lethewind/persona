package meetingroom

import (
	"context"
	"testing"
	"time"
)

func clockNow() time.Time { return time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC) }

const second = time.Second

func TestSendRoomRoleFirstTell(t *testing.T) {
	agents := &fakeAgents{}
	sessions := newFakeSessions()
	s := New(WithAgents(agents), WithSessions(sessions))
	r := roomBinding{ID: "rec", Attendance: RoleParticipant, Machine: "m", Session: "room-s"}
	out, busy, err := s.SendRoomRole(context.Background(), "rec", "My Meeting", r, true, SpeakReasonVoiceOutdated)
	if err != nil || busy {
		t.Fatalf("out=%+v busy=%v err=%v", out, busy, err)
	}
	if !out.Sent || out.Told != "participant/voice_outdated" || out.ToldN != 1 {
		t.Fatalf("role send = %+v", out)
	}
	if out.MsgID != "role-rec-1-participant-voice_outdated" {
		t.Fatalf("msgid = %s", out.MsgID)
	}
	_, sends, _, _ := agents.calls()
	if len(sends) != 1 {
		t.Fatalf("sends = %d", len(sends))
	}
	if sends[0].req.MessageSource != "meeting" || sends[0].req.SourceTitle != "My Meeting" {
		t.Fatalf("source = %+v", sends[0].req)
	}
}

func TestSendRoomRoleUnchangedNoop(t *testing.T) {
	agents := &fakeAgents{}
	s := New(WithAgents(agents))
	r := roomBinding{ID: "rec", Attendance: RoleListener, Told: RoleListener}
	out, busy, err := s.SendRoomRole(context.Background(), "rec", "T", r, true, "")
	if err != nil || busy || out.Sent {
		t.Fatalf("expected noop: %+v busy=%v err=%v", out, busy, err)
	}
	_, sends, _, _ := agents.calls()
	if len(sends) != 0 {
		t.Fatal("no send for unchanged role")
	}
}

func TestSendRoomRoleOffNoop(t *testing.T) {
	s := New(WithAgents(&fakeAgents{}))
	out, _, err := s.SendRoomRole(context.Background(), "r", "T", roomBinding{ID: "r", Attendance: RoleOff}, false, "")
	if err != nil || out.Sent {
		t.Fatalf("off role must not send: %+v", out)
	}
}

func TestSendRoomRoleSlotBusy(t *testing.T) {
	s := New(WithAgents(&fakeAgents{}))
	rel, _, ok := s.rooms.Take("rec")
	if !ok {
		t.Fatal("take slot")
	}
	defer rel()
	r := roomBinding{ID: "rec", Attendance: RoleParticipant, Machine: "m", Session: "s"}
	_, busy, err := s.SendRoomRole(context.Background(), "rec", "T", r, true, "")
	if err != nil || !busy {
		t.Fatalf("expected busy, got busy=%v err=%v", busy, err)
	}
}

func TestCaptionAskIDGolden(t *testing.T) {
	// Deterministic UUID shape and stability.
	id1 := CaptionAskID("rec", "key-1")
	id2 := CaptionAskID("rec", "key-1")
	if id1 != id2 || len(id1) != 36 || id1[14] != '4' {
		t.Fatalf("caption id = %q", id1)
	}
	if CaptionAskID("rec", "key-2") == id1 {
		t.Fatal("different key must differ")
	}
}

func TestAddCaptionAskReusesDedup(t *testing.T) {
	s := New()
	now := clockNow()
	a1, new1, err := s.AddCaptionAsk("rec", "k1", 12.5, now)
	if err != nil || !new1 {
		t.Fatalf("first caption ask a=%v new=%v err=%v", a1, new1, err)
	}
	// Same deterministic id replays the stored ask (no new runner).
	a2, new2, err := s.AddCaptionAsk("rec", "k1", 12.5, now.Add(second))
	if err != nil || new2 || a2 != a1 {
		t.Fatalf("replay a=%v new=%v err=%v", a2, new2, err)
	}
}
