package autopull

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type idleLedger struct {
	until    time.Time
	requests int
}

func (l *idleLedger) UsageSpans(_ context.Context, bounds []time.Time, _ db.UsageBy) ([]db.UsageSpan, error) {
	l.until = bounds[1]
	return []db.UsageSpan{{Requests: l.requests}}, nil
}

func TestIdleSweepDeliveryAndRadar(t *testing.T) {
	var book Book
	var ledger idleLedger
	now := time.Date(2030, 2, 3, 9, 0, 0, 0, time.UTC)
	step := func(mode string, want string) {
		t.Helper()
		r := book.BeginIdle(t.Context(), now, &ledger, func(context.Context) []proto.UsageAccount { return idleTestAccount(now, 1) }, t.Logf)
		if !ledger.until.Equal(now) {
			t.Fatal("ledger blind spot")
		}
		calls := 0
		if r.NearZero() && r.Fleet(map[string]assistantwire.Device{"a": {}}, nil, map[string]bool{"a": true}, map[string]bool{"a": true}) {
			r.Count(4, 2)
			if mode != "unreachable" {
				r.Offer(NewTodoPreview("low", "low", "low"), func() (bool, bool) { t.Fatal("lower priority delivery"); return false, false })
				r.Offer(NewTodoPreview("high", "high", "high"), func() (bool, bool) { calls++; return mode == "success", mode == "suppressed" })
			}
			r.SweepIdleCapacity(t.Context())
		}
		r.Finish()
		radar := NewStatusShell(true, false, true, false, true, "autonomous", "all", book.StatusSnapshot()).IdleCapacity
		if radar == nil || radar.Reason != want || !radar.EvaluatedAt.Equal(now) {
			t.Fatalf("want %s, radar=%+v", want, radar)
		}
		if want == "wake" || want == "cooldown" {
			if radar.LastWakeAt.IsZero() || radar.LastTargets != 1 || radar.Candidates != 4 || radar.Ready != 2 || radar.FreeMachines != 1 {
				t.Fatalf("radar=%+v", radar)
			}
		} else if !radar.LastWakeAt.IsZero() {
			t.Fatal("failed wake consumed cooldown")
		}
		if calls > 1 || (calls == 1) != (want == "wake" || want == "relay_failed" || want == "relay_suppressed") {
			t.Fatalf("calls=%d for %s", calls, want)
		}
		now = now.Add(IdleCheckInterval)
	}
	for range 5 {
		step("unreachable", "usage_window_warming")
	}
	ledger.requests = 1
	step("success", "recent_consumption")
	ledger.requests = 0
	step("unreachable", "no_recipient")
	step("success", "debounce")
	step("success", "debounce")
	step("suppressed", "relay_suppressed")
	step("failed", "relay_failed")
	step("success", "wake")
	step("success", "cooldown")
}

func TestIdleOnceIDRearms(t *testing.T) {
	at := time.Unix(0, 0)
	keys := []string{"task"}
	id := IdleOnceID("leader", keys, at)
	if id != IdleOnceID("leader", keys, at.Add(time.Minute)) || id == IdleOnceID("leader", keys, at.Add(IdleCooldown)) {
		t.Fatal("wrong cooldown bucket")
	}
}

func TestIdleSuppressionClearsQuietTurn(t *testing.T) {
	var b Book
	now := time.Now()
	b.SetNow(func() time.Time { return now })
	r := IdleSweep{book: &b}
	r.status.EvaluatedAt = now
	ok, suppressed := r.Relay("machine", "leader", true, func() (bool, bool, bool) {
		if !b.QuietTurnActive("machine", "leader") {
			t.Fatal("missing quiet mark")
		}
		return false, true, true
	})
	if ok || !suppressed || b.QuietTurnActive("machine", "leader") || !b.StatusSnapshot().LastWake("leader").IsZero() {
		t.Fatal("suppression leaked quiet mark or cooldown")
	}
}
