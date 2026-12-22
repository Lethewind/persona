package meetingroom

import (
	"context"
	"errors"
	"testing"
)

func TestAttendeeVerdictRefusesEveryNeverAttendOrigin(t *testing.T) {
	base := func() AttendeeFacts {
		return AttendeeFacts{Ours: true, Online: true, Found: true, IsAssistant: true}
	}
	cases := []struct {
		name   string
		mutate func(*AttendeeFacts)
	}{
		{"health space", func(f *AttendeeFacts) { f.Space = "health" }},
		{"explicit health marker", func(f *AttendeeFacts) { f.HealthSpace = true }},
		{"lark agent", func(f *AttendeeFacts) { f.Origin = "lark_agent" }},
		{"channel", func(f *AttendeeFacts) { f.Origin = "channel" }},
		{"extension", func(f *AttendeeFacts) { f.Origin = "extension" }},
		{"inbox", func(f *AttendeeFacts) { f.Origin = "inbox" }},
		{"opened by another conversation", func(f *AttendeeFacts) { f.OpenedBy = "ext-example" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := base()
			f.Unknown = true // refusal precedes the unknown-origin unavailable verdict
			tc.mutate(&f)
			if got := AttendeeVerdict(f); got != VerdictNotAllowed {
				t.Fatalf("verdict = %q, want %q", got, VerdictNotAllowed)
			}
		})
	}

	allowed := base()
	allowed.Origin = "task"
	if got := AttendeeVerdict(allowed); got != "" {
		t.Fatalf("ordinary task conversation verdict = %q, want allowed", got)
	}
}

func TestCheckAttendeeRoomOwnershipAndFailClosed(t *testing.T) {
	const (
		recordingA = "recording-a"
		recordingB = "recording-b"
	)
	target := attendeeTarget{Machine: "m", Session: "room-session"}
	base := AttendeeFacts{Ours: true, Online: true, Found: true, IsAssistant: true}

	newService := func() (*Service, *fakeSessions) {
		sessions := newFakeSessions()
		sessions.rooms["m\x00room-session"] = recordingA
		return New(WithSessions(sessions)), sessions
	}

	t.Run("own room is exempt", func(t *testing.T) {
		s, _ := newService()
		got, err := s.CheckAttendee(context.Background(), target, base, recordingA)
		if err != nil || got != "" {
			t.Fatalf("own room verdict=%q err=%v, want allowed", got, err)
		}
	})

	t.Run("recording id carried by facts", func(t *testing.T) {
		s, _ := newService()
		f := base
		f.RecordingID = recordingA
		got, err := s.CheckAttendee(context.Background(), target, f)
		if err != nil || got != "" {
			t.Fatalf("own room verdict=%q err=%v, want allowed", got, err)
		}
	})

	t.Run("another meeting's room is refused", func(t *testing.T) {
		s, _ := newService()
		got, err := s.CheckAttendee(context.Background(), target, base, recordingB)
		if err != nil || got != VerdictNotAllowed {
			t.Fatalf("foreign room verdict=%q err=%v, want %q", got, err, VerdictNotAllowed)
		}
	})

	t.Run("room without recording context is refused", func(t *testing.T) {
		s, _ := newService()
		got, err := s.CheckAttendee(context.Background(), target, base)
		if err != nil || got != VerdictNotAllowed {
			t.Fatalf("unscoped room verdict=%q err=%v, want %q", got, err, VerdictNotAllowed)
		}
	})

	t.Run("room lookup error is unavailable", func(t *testing.T) {
		s, sessions := newService()
		sessions.roomErr = errors.New("room book unreadable")
		got, err := s.CheckAttendee(context.Background(), target, base, recordingA)
		if err != nil || got != VerdictUnavailable {
			t.Fatalf("room error verdict=%q err=%v, want %q", got, err, VerdictUnavailable)
		}
	})

	t.Run("guest lookup error is unavailable even for own room", func(t *testing.T) {
		s, sessions := newService()
		sessions.guestErr = errors.New("guest book unreadable")
		got, err := s.CheckAttendee(context.Background(), target, base, recordingA)
		if err != nil || got != VerdictUnavailable {
			t.Fatalf("guest error verdict=%q err=%v, want %q", got, err, VerdictUnavailable)
		}
	})

	t.Run("guest without a room is refused", func(t *testing.T) {
		s, sessions := newService()
		delete(sessions.rooms, "m\x00room-session")
		sessions.guests["m\x00room-session"] = []string{"read"}
		got, err := s.CheckAttendee(context.Background(), target, base, recordingA)
		if err != nil || got != VerdictNotAllowed {
			t.Fatalf("guest verdict=%q err=%v, want %q", got, err, VerdictNotAllowed)
		}
	})
}
