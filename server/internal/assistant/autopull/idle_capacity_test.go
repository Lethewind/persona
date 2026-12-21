package autopull

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func idleTestAccount(at time.Time, used float64) []proto.UsageAccount {
	reset := time.Date(2030, 2, 3, 16, 0, 0, 0, time.UTC)
	return []proto.UsageAccount{{
		ID: "account-a", Provider: "demo", SampledAt: at,
		Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: used, ResetsAt: &reset}},
	}}
}

func TestIdleUsageRequiresAFullFreshWindowAndZeroLedger(t *testing.T) {
	t0 := time.Date(2030, 2, 3, 8, 0, 0, 0, time.UTC)
	var b Book
	for i := 0; i < 5; i++ {
		now := t0.Add(time.Duration(i) * 10 * time.Minute)
		near, reason := b.ObserveIdleUsage(now, idleTestAccount(now, 10), true, 0, 0)
		if near {
			t.Fatalf("sample %d proved idleness too early: %s", i, reason)
		}
		if i < 4 && reason != "usage_window_warming" {
			t.Fatalf("sample %d reason = %q", i, reason)
		}
	}
	now := t0.Add(50 * time.Minute)
	near, reason := b.ObserveIdleUsage(now, idleTestAccount(now, 10), true, 0, 0)
	if !near || reason != "near_zero" {
		t.Fatalf("settled zero window: near=%v reason=%q", near, reason)
	}
}

func TestIdleUsageAnyRecentConsumptionBlocks(t *testing.T) {
	t0 := time.Date(2030, 2, 3, 9, 0, 0, 0, time.UTC)
	var b Book
	for i := 0; i <= 5; i++ {
		now := t0.Add(time.Duration(i) * 10 * time.Minute)
		used := 10.0
		if i == 5 {
			used = 12
		}
		near, reason := b.ObserveIdleUsage(now, idleTestAccount(now, used), true, 0, 0)
		if i == 5 && (near || reason != "quota_consumption") {
			t.Fatalf("quota growth: near=%v reason=%q", near, reason)
		}
	}

	var ledger Book
	for i := 0; i <= 5; i++ {
		now := t0.Add(time.Duration(i) * 10 * time.Minute)
		near, reason := ledger.ObserveIdleUsage(now, idleTestAccount(now, 10), true, 3, 0)
		if near || reason != "recent_consumption" {
			t.Fatalf("request activity at %d: near=%v reason=%q", i, near, reason)
		}
	}
}

func TestIdleUsageFailsClosedOnStaleOrChangedSources(t *testing.T) {
	t0 := time.Date(2030, 2, 3, 10, 0, 0, 0, time.UTC)
	var b Book
	for i := 0; i <= 5; i++ {
		now := t0.Add(time.Duration(i) * 10 * time.Minute)
		b.ObserveIdleUsage(now, idleTestAccount(now, 10), true, 0, 0)
	}
	stale := idleTestAccount(t0.Add(50*time.Minute), 10)
	stale[0].Stale = true
	near, reason := b.ObserveIdleUsage(t0.Add(60*time.Minute), stale, true, 0, 0)
	if near || reason != "quota_stale_or_incomplete" || len(b.idleQuota) != 0 {
		t.Fatalf("stale account did not reset evidence: near=%v reason=%q samples=%d", near, reason, len(b.idleQuota))
	}

	for i := 0; i <= 5; i++ {
		now := t0.Add(time.Duration(i) * 10 * time.Minute)
		b.ObserveIdleUsage(now, idleTestAccount(now, 10), true, 0, 0)
	}
	changed := idleTestAccount(t0.Add(60*time.Minute), 10)
	changed[0].Windows[0].WindowMinutes = 300
	changed[0].Windows = append(changed[0].Windows, proto.UsageWindow{Label: "7d", WindowMinutes: 10080, UsedPercent: 2})
	near, reason = b.ObserveIdleUsage(t0.Add(60*time.Minute), changed, true, 0, 0)
	if near || reason != "quota_window_changed" {
		t.Fatalf("changed window set: near=%v reason=%q", near, reason)
	}

	var ledger Book
	near, reason = ledger.ObserveIdleUsage(t0, idleTestAccount(t0, 10), false, 0, 0)
	if near || reason != "usage_ledger_unavailable" {
		t.Fatalf("failed ledger read: near=%v reason=%q", near, reason)
	}
}

func TestIdleGateDebounceCooldownAndPreconditions(t *testing.T) {
	t0 := time.Date(2030, 2, 3, 12, 0, 0, 0, time.UTC)
	var b Book
	if fire, why := b.IdleGate(t0, 2, true, false); fire || why != "consumption_not_idle" {
		t.Fatalf("inactive consumption: %v %q", fire, why)
	}
	if fire, _ := b.IdleGate(t0, 0, true, true); fire {
		t.Fatal("fired without ready work")
	}
	if fire, _ := b.IdleGate(t0, 1, false, true); fire {
		t.Fatal("fired without a slot")
	}
	if fire, why := b.IdleGate(t0, 1, true, true); fire || why != "debounce" {
		t.Fatalf("first observation: %v %q", fire, why)
	}
	if fire, _ := b.IdleGate(t0.Add(10*time.Minute), 1, true, true); fire {
		t.Fatal("fired before debounce elapsed")
	}
	if fire, why := b.IdleGate(t0.Add(16*time.Minute), 1, true, true); !fire || why != "wake" {
		t.Fatalf("eligible observation: %v %q", fire, why)
	}
	b.RecordIdleWake(t0.Add(16 * time.Minute))
	if fire, why := b.IdleGate(t0.Add(20*time.Minute), 1, true, true); fire || why != "cooldown" {
		t.Fatalf("cooldown: %v %q", fire, why)
	}
	if fire, _ := b.IdleGate(t0.Add(2*time.Hour+17*time.Minute), 1, true, true); fire {
		t.Fatal("expected a new debounce window after cooldown")
	}
	if fire, _ := b.IdleGate(t0.Add(2*time.Hour+34*time.Minute), 1, true, true); !fire {
		t.Fatal("second eligible episode did not fire")
	}
}

func TestIdleDueThrottlesAndOnceIDIsStable(t *testing.T) {
	t0 := time.Date(2030, 2, 3, 13, 0, 0, 0, time.UTC)
	var b Book
	if !b.IdleDue(t0) || b.IdleDue(t0.Add(time.Minute)) || !b.IdleDue(t0.Add(11*time.Minute)) {
		t.Fatal("unexpected idle throttle result")
	}
	a := IdleOnceID("conversation-a", []string{"task-b", "task-a"}, t0)
	bb := IdleOnceID("conversation-a", []string{"task-a", "task-b"}, t0)
	c := IdleOnceID("conversation-b", []string{"task-a", "task-b"}, t0)
	if a != bb || a == c || !strings.HasPrefix(a, "idle-capacity:") {
		t.Fatalf("unexpected once ids %q %q %q", a, bb, c)
	}
	text := FormatIdleWakeText([]TodoPreview{NewTodoPreview("task-a", "Synthetic ready task", "high")}, 1)
	if !strings.Contains(text, "1 ready task") || !strings.Contains(text, "Synthetic ready task") ||
		strings.Contains(text, "account-a") || strings.Contains(text, "group announcement") && !strings.Contains(text, "Do not send a group announcement") {
		t.Fatalf("unexpected wake text: %s", text)
	}
}

func TestIdleFixedPhaseJitterKeepsWindowAndDebounce(t *testing.T) {
	var b Book
	base := time.Date(2030, 2, 3, 8, 0, 0, 0, time.UTC)
	// At tick six the oldest sample is just over an hour old and the
	// next is just under fifty minutes old. Neither delay is a missed tick.
	delays := []time.Duration{0, 40 * time.Millisecond, 0, 0, 0, 0, 10 * time.Millisecond, 0}
	for i, delay := range delays {
		now := base.Add(time.Duration(i)*IdleCheckInterval + delay)
		if !b.IdleDue(now) || b.IdleDue(now.Add(time.Second)) {
			t.Fatalf("tick %d lost or duplicated", i)
		}
		near, reason := b.ObserveIdleUsage(now, idleTestAccount(now, 1), true, 0, 0)
		if near != (i >= 5) {
			t.Fatalf("tick %d: %s", i, reason)
		}
		fire, why := b.IdleGate(now, 1, true, near)
		if fire != (i == 7) {
			t.Fatalf("tick %d: %s", i, why)
		}
	}
}
