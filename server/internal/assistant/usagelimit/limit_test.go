package usagelimit

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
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

func TestLookAgainProperties(t *testing.T) {
	const window = 5*time.Hour + ResumeGrace
	origin := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	rapid.Check(t, func(t *rapid.T) {
		anchor1 := origin.Add(time.Duration(rapid.Int64Range(0, int64(365*24*time.Hour)).Draw(t, "anchor1Offset")))
		var gap time.Duration
		if rapid.Bool().Draw(t, "beforeDeadline") {
			gap = time.Duration(rapid.Int64Range(1, int64(window-time.Nanosecond)).Draw(t, "gapBefore"))
		} else {
			gap = time.Duration(rapid.Int64Range(int64(window), int64(24*time.Hour)).Draw(t, "gapAfter"))
		}
		anchor2 := anchor1.Add(gap)
		now1 := anchor1.Add(time.Duration(rapid.Int64Range(-int64(2*time.Hour), int64(24*time.Hour)).Draw(t, "checkOffset1")))
		now2 := anchor2.Add(time.Duration(rapid.Int64Range(-int64(2*time.Hour), int64(24*time.Hour)).Draw(t, "checkOffset2")))
		knownReset := anchor1.Add(time.Duration(rapid.Int64Range(-int64(2*time.Hour), int64(48*time.Hour)).Draw(t, "resetOffset")))
		resumes := rapid.Bool().Draw(t, "resumes")
		turnErr := rapid.SampledFrom([]string{"Usage limit reached", "limit"}).Draw(t, "turnErr")

		sess1 := proto.Session{UpdatedAt: anchor1, TurnErrorKind: proto.TurnErrorUsageLimit, TurnError: turnErr, TurnErrorResumes: resumes}
		sess2 := sess1
		sess2.UpdatedAt = anchor2

		// Unknown reset deadline depends only on its own round's non-zero UpdatedAt anchor, independent of check time.
		d1AtNow1, d1AtNow2 := LookAgain(sess1, now1), LookAgain(sess1, now2)
		wantD1 := anchor1.Add(window)
		if !d1AtNow1.Equal(wantD1) || !d1AtNow2.Equal(wantD1) {
			t.Fatalf("round 1 deadline = (%v, %v), want %v", d1AtNow1, d1AtNow2, wantD1)
		}
		d2AtNow1, d2AtNow2 := LookAgain(sess2, now1), LookAgain(sess2, now2)
		wantD2 := anchor2.Add(window)
		if !d2AtNow1.Equal(wantD2) || !d2AtNow2.Equal(wantD2) {
			t.Fatalf("round 2 deadline = (%v, %v), want %v", d2AtNow1, d2AtNow2, wantD2)
		}
		if d2AtNow1.Sub(d1AtNow1) != gap {
			t.Fatalf("deadline shift = %v, want gap %v", d2AtNow1.Sub(d1AtNow1), gap)
		}
		if TakenUp(sess1, now1) != resumes || TakenUp(sess2, now2) != resumes {
			t.Fatalf("TakenUp mismatch for unknown reset with resumes=%v", resumes)
		}

		// Zero UpdatedAt falls back to the check time now.
		sessZero := sess1
		sessZero.UpdatedAt = time.Time{}
		if got := LookAgain(sessZero, now1); !got.Equal(now1.Add(window)) {
			t.Fatalf("zero UpdatedAt at now1: got %v, want %v", got, now1.Add(window))
		}
		if got := LookAgain(sessZero, now2); !got.Equal(now2.Add(window)) {
			t.Fatalf("zero UpdatedAt at now2: got %v, want %v", got, now2.Add(window))
		}

		// A known reset takes priority over both non-zero and zero UpdatedAt anchors.
		wantKnown := knownReset.Add(ResumeGrace)
		for _, baseSess := range []proto.Session{sess1, sess2, sessZero} {
			known := baseSess
			known.TurnErrorResetsAt = &knownReset
			if got := LookAgain(known, now1); !got.Equal(wantKnown) {
				t.Fatalf("known reset at now1 (updatedAt=%v): got %v, want %v", baseSess.UpdatedAt, got, wantKnown)
			}
			if got := LookAgain(known, now2); !got.Equal(wantKnown) {
				t.Fatalf("known reset at now2 (updatedAt=%v): got %v, want %v", baseSess.UpdatedAt, got, wantKnown)
			}
		}
	})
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
