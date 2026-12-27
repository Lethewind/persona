package usagelimit

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestLookAgain(t *testing.T) {
	ended := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	sess := proto.Session{UpdatedAt: ended, TurnErrorKind: proto.TurnErrorUsageLimit, TurnError: "limit", TurnErrorResumes: true}
	window := 5*time.Hour + 10*time.Minute
	deadline := ended.Add(window)
	for _, now := range []time.Time{ended, deadline.Add(-time.Nanosecond), deadline, deadline.Add(time.Hour)} {
		if got := LookAgain(sess, now); !got.Equal(deadline) {
			t.Errorf("recheck at %v: got %v, want %v", now, got, deadline)
		}
		if !TakenUp(sess, now) {
			t.Errorf("CLI lost the turn at %v", now)
		}
	}

	reset := ended.Add(24 * time.Hour)
	sess.TurnErrorResetsAt = &reset
	if got := LookAgain(sess, deadline); !got.Equal(reset.Add(ResumeGrace)) {
		t.Errorf("known reset: got %v, want %v", got, reset.Add(ResumeGrace))
	}
	sess.TurnErrorResetsAt, sess.UpdatedAt = nil, time.Time{}
	if got := LookAgain(sess, deadline); !got.Equal(deadline.Add(window)) {
		t.Errorf("missing timestamp: got %v, want %v", got, deadline.Add(window))
	}
}

func TestWaiting(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	reset := now.Add(time.Hour)
	for _, tc := range []struct {
		name string
		sess proto.Session
		want bool
	}{
		{name: "reset ahead", sess: proto.Session{TurnError: "limit", TurnErrorKind: proto.TurnErrorUsageLimit, TurnErrorResetsAt: &reset}, want: true},
		{name: "inside resume grace", sess: proto.Session{TurnError: "limit", TurnErrorKind: proto.TurnErrorUsageLimit,
			TurnErrorResetsAt: func() *time.Time { at := now.Add(-ResumeGrace + time.Minute); return &at }()}, want: true},
		{name: "past resume grace", sess: proto.Session{TurnError: "limit", TurnErrorKind: proto.TurnErrorUsageLimit,
			TurnErrorResetsAt: func() *time.Time { at := now.Add(-ResumeGrace - time.Minute); return &at }()}},
		{name: "no reset", sess: proto.Session{TurnError: "limit", TurnErrorKind: proto.TurnErrorUsageLimit}},
		{name: "other error", sess: proto.Session{TurnError: "busy", TurnErrorKind: proto.TurnErrorTransient, TurnErrorResetsAt: &reset}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Waiting(tc.sess, now); got != tc.want {
				t.Fatalf("Waiting(%+v, %v) = %v, want %v", tc.sess, now, got, tc.want)
			}
		})
	}
}

func TestRefusedWithoutWork(t *testing.T) {
	for _, tc := range []struct {
		name string
		sess proto.Session
		want bool
	}{
		{name: "immediate quota refusal", sess: proto.Session{TurnError: "limit", TurnErrorKind: proto.TurnErrorUsageLimit}, want: true},
		{name: "did work first", sess: proto.Session{TurnError: "limit", TurnErrorKind: proto.TurnErrorUsageLimit, TurnErrorAfterWork: true}},
		{name: "runtime resumes", sess: proto.Session{TurnError: "limit", TurnErrorKind: proto.TurnErrorUsageLimit, TurnErrorResumes: true}},
		{name: "other failure", sess: proto.Session{TurnError: "busy", TurnErrorKind: proto.TurnErrorTransient}},
		{name: "no error evidence", sess: proto.Session{TurnErrorKind: proto.TurnErrorUsageLimit}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := RefusedWithoutWork(tc.sess); got != tc.want {
				t.Fatalf("RefusedWithoutWork(%+v) = %v, want %v", tc.sess, got, tc.want)
			}
		})
	}
}
