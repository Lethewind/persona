package reconcile_test

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/keptwatch"
	"github.com/nwverse/persona/server/internal/assistant/reconcile"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
)

type testWakeItem struct {
	onceID     string
	tool       string
	from       string
	outcome    string
	wakeReason string
	text       string
	at         time.Time
	queuedAt   time.Time
	depth      int
	urgent     bool
	decisionAt time.Time
	coalesced  int
	tried      bool
	doubted    bool
	queued     bool
	withdrawn  bool
	owner      bool
	private    bool
	hasQuote   bool
	card       string
	cont       bool
	todoDeliv  string
	hasSignals bool
	trackedSig bool
	ownClock   bool
}

func (w testWakeItem) meta() reconcile.WakeMeta {
	return reconcile.NewWakeMeta(w.tool, w.from, w.outcome, w.wakeReason, w.hasSignals, w.trackedSig,
		w.tried, w.doubted, w.queued, w.withdrawn, w.owner, w.private, w.hasQuote, false, false, w.card != "", w.cont, w.todoDeliv != "", false, false).
		OnOwnClock(w.ownClock)
}

func TestWakeKeyCanonicalAndExclusions(t *testing.T) {
	allowed := []struct {
		name string
		item testWakeItem
		want string
	}{
		{"explicit_reason", testWakeItem{tool: "supervise", from: "a", wakeReason: "deadlock_check"}, "wake:deadlock_check"},
		{"supervisor_migration_scoped", testWakeItem{tool: "task_end", from: "supervisors", wakeReason: "supervisor_migration:alpha"}, "wake:supervisor_migration:alpha"},
		{"supervise_structured", testWakeItem{tool: "supervise", from: "supervise", hasSignals: true}, "supervise:signals"},
		{"relay_queue_timeout", testWakeItem{tool: relaypriority.RelayAlertTool, from: "conv2"}, relaypriority.RelayAlertTool + ":conv2"},
		{"relay_alert_alias", testWakeItem{tool: "relay_alert", from: "conv2"}, "relay_alert:conv2"},
		{"task_end", testWakeItem{tool: "task_end", from: "todo_1"}, "task_end:todo_1"},
		{"task_ended_alias", testWakeItem{tool: "task_ended", from: "todo_1"}, "task_ended:todo_1"},
		{"spawn_notice", testWakeItem{tool: "spawn_notice", from: "child1"}, "spawn_notice:child1"},
		{"push_delivery_failed", testWakeItem{tool: "push_delivery_failed", from: "push1"}, "push_delivery_failed:push1"},
		{"compact_audit", testWakeItem{tool: "compact_audit", from: "compact_audit"}, "compact_audit:compact_audit"},
		{"promise_check", testWakeItem{tool: "promise_check", from: "promise_check"}, "promise_check:promise_check"},
		{"deployment_failure", testWakeItem{tool: "deployment_failure", from: "deploy"}, "deployment_failure:deploy"},
		{"keptwatch", testWakeItem{tool: keptwatch.Tool, from: "conv2"}, keptwatch.Tool + ":conv2"},
		{"cardless_notice_done", testWakeItem{tool: "task_notice", from: "todo_1", outcome: "done"}, "notice:todo_1:done"},
	}
	for _, tc := range allowed {
		t.Run("allow_"+tc.name, func(t *testing.T) {
			key, ok := reconcile.WakeKey(tc.item.meta())
			if !ok || key != tc.want {
				t.Fatalf("WakeKey = (%q, %v), want (%q, true)", key, ok, tc.want)
			}
			if !reconcile.IsSafeAutoRecoverWake(tc.item.meta()) {
				t.Fatalf("IsSafeAutoRecoverWake = false, want true")
			}
		})
	}

	excluded := []struct {
		name string
		item testWakeItem
	}{
		{"supervise_plain_without_signals_or_reason", testWakeItem{tool: "supervise", from: "supervise"}},
		{"conversation_send", testWakeItem{tool: "conversation_send", from: "c2"}},
		{"ask_answer", testWakeItem{tool: "ask_answer", from: "t1"}},
		{"tried", testWakeItem{tool: "supervise", from: "s", hasSignals: true, tried: true}},
		{"doubted", testWakeItem{tool: "supervise", from: "s", hasSignals: true, doubted: true}},
		{"delivery_queued", testWakeItem{tool: "supervise", from: "s", hasSignals: true, queued: true}},
		{"withdrawn", testWakeItem{tool: "supervise", from: "s", hasSignals: true, withdrawn: true}},
		{"owner", testWakeItem{tool: "task_notice", from: "t1", outcome: "done", owner: true}},
		{"private", testWakeItem{tool: "task_notice", from: "t1", outcome: "done", private: true}},
		{"quote", testWakeItem{tool: "supervise", from: "s", hasSignals: true, hasQuote: true}},
		{"card", testWakeItem{tool: "task_notice", from: "t1", outcome: "needs", card: "ix1"}},
		{"continuation", testWakeItem{tool: "task_notice", from: "t1", cont: true}},
		{"todo_delivery_id", testWakeItem{tool: "supervise", from: "s", hasSignals: true, todoDeliv: "td1"}},
		{"tracked_supervise_signal", testWakeItem{tool: "supervise", from: "s", hasSignals: true, trackedSig: true}},
		{"notice_with_signals", testWakeItem{tool: "task_notice", from: "t1", outcome: "done", hasSignals: true}},
		{"notice_empty_state", testWakeItem{tool: "task_notice", from: "conv2", outcome: ""}},
	}
	for _, tc := range excluded {
		t.Run("exclude_"+tc.name, func(t *testing.T) {
			if key, ok := reconcile.WakeKey(tc.item.meta()); ok {
				t.Fatalf("WakeKey unexpectedly allowed %s: key=%q", tc.name, key)
			}
		})
	}

	// Non-quiet / private / needs task_notice entries MUST fail closed in IsSafeAutoRecoverWake too.
	unsafeRecover := []struct {
		name string
		item testWakeItem
	}{
		{"private_wake", testWakeItem{tool: "promise_check", from: "p", private: true}},
		{"notice_empty_outcome", testWakeItem{tool: "task_notice", from: "ext", outcome: ""}},
		{"notice_with_signals", testWakeItem{tool: "task_notice", from: "t1", outcome: "done", hasSignals: true}},
		{"notice_needs_user", testWakeItem{tool: "task_notice", from: "t1", outcome: "needs"}},
	}
	for _, tc := range unsafeRecover {
		t.Run("unsafe_recover_"+tc.name, func(t *testing.T) {
			if reconcile.IsSafeAutoRecoverWake(tc.item.meta()) {
				t.Fatalf("IsSafeAutoRecoverWake unexpectedly allowed %s", tc.name)
			}
		})
	}
}

func TestCoalesceWakeIndexSkipsDrainingHeadAndPreservesTiming(t *testing.T) {
	t0 := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	queue := []testWakeItem{
		{tool: "promise_check", from: "promise_check", text: "first", at: t0, queuedAt: t0, depth: 1},
		{tool: "promise_check", from: "promise_check", text: "second", at: t0.Add(time.Minute), queuedAt: t0.Add(time.Minute), depth: 2},
	}
	incoming := testWakeItem{tool: "promise_check", from: "promise_check", text: "third", at: t0.Add(2 * time.Minute), queuedAt: t0.Add(2 * time.Minute), depth: 3, urgent: true}

	idx, key, ok := reconcile.CoalesceWakeIndex(queue, incoming, true, testWakeItem.meta)
	if !ok || idx != 1 || key != "promise_check:promise_check" {
		t.Fatalf("draining CoalesceWakeIndex = (%d, %q, %v), want (1, promise_check:promise_check, true)", idx, key, ok)
	}
	idxIdle, _, okIdle := reconcile.CoalesceWakeIndex(queue[:1], incoming, false, testWakeItem.meta)
	if !okIdle || idxIdle != 0 {
		t.Fatalf("idle CoalesceWakeIndex = (%d, %v), want (0, true)", idxIdle, okIdle)
	}

	qAt, depth, urgent, decAt, at := reconcile.CoalescedTiming(
		t0, t0.Add(2*time.Minute),
		t0, t0.Add(2*time.Minute),
		time.Time{}, time.Time{}, t0.Add(2*time.Minute),
		1, 3,
		false, true,
	)
	if !qAt.Equal(t0) || depth != 1 || !urgent || !decAt.Equal(t0.Add(2*time.Minute)) || !at.Equal(t0.Add(2*time.Minute)) {
		t.Fatalf("CoalescedTiming = (%v, %d, %v, %v, %v)", qAt, depth, urgent, decAt, at)
	}
}

func TestAdmitWakeIntoQueueSkipsTriedAndAvoidsOnceIDCollision(t *testing.T) {
	t0 := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	tried := testWakeItem{onceID: "k0", tool: "promise_check", from: "promise_check", text: "wake", at: t0, tried: true}
	inc := testWakeItem{tool: "promise_check", from: "promise_check", text: "wake", at: t0}
	out := reconcile.AdmitWakeIntoQueue([]testWakeItem{tried}, inc, false, testWakeItem.meta,
		func(cur, add testWakeItem) testWakeItem { t.Fatal("must not coalesce into tried item"); return cur },
		func(q []testWakeItem, add testWakeItem) testWakeItem { add.onceID = "k1"; return add })
	if len(out) != 2 || out[0].onceID != "k0" || !out[0].tried || out[1].onceID != "k1" {
		t.Fatalf("AdmitWakeIntoQueue = %+v", out)
	}
}

// An entry timed from its own QueuedAt (a supervision decision) neither joins an earlier digest, whose QueuedAt the
// merge would keep, nor takes a later one in, and it stays a pure wake the patrol may recover.
func TestAdmitWakeIntoQueueKeepsOwnClockEntriesApart(t *testing.T) {
	t0 := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	digest := testWakeItem{tool: "supervise", from: "supervise", text: "digest", at: t0, queuedAt: t0, depth: 1, hasSignals: true}
	decision := testWakeItem{tool: "supervise", from: "supervise", text: "decision", at: t0.Add(31 * time.Minute), queuedAt: t0.Add(31 * time.Minute), depth: 2, hasSignals: true, ownClock: true}
	if key, ok := reconcile.WakeKey(decision.meta()); ok {
		t.Fatalf("WakeKey = %q for an entry on its own clock, want none", key)
	}
	if !reconcile.IsSafeAutoRecoverWake(decision.meta()) {
		t.Fatal("an entry on its own clock became unsafe to recover")
	}
	for _, tc := range []struct {
		name          string
		head, arrives testWakeItem
	}{{"joins_no_earlier_digest", digest, decision}, {"takes_no_later_digest_in", decision, digest}} {
		out := reconcile.AdmitWakeIntoQueue([]testWakeItem{tc.head}, tc.arrives, false, testWakeItem.meta,
			func(cur, add testWakeItem) testWakeItem {
				t.Fatalf("%s: coalesced %q into %q", tc.name, add.text, cur.text)
				return cur
			},
			func(_ []testWakeItem, add testWakeItem) testWakeItem { return add })
		if len(out) != 2 || out[0] != tc.head || out[1] != tc.arrives {
			t.Fatalf("%s: AdmitWakeIntoQueue = %+v", tc.name, out)
		}
	}
}

func TestMergeRelayQueueSlicePinnedOnceIDNeverDuplicatesOnCASRetry(t *testing.T) {
	t0 := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	keyOf := func(m testWakeItem) string {
		if m.onceID != "" {
			return m.onceID
		}
		return m.tool + "|" + m.from + "|" + m.text + "|" + m.at.UTC().Format(time.RFC3339Nano)
	}
	eqItem := func(a, b testWakeItem) bool { return a == b }
	eqSlice := func(a, b []testWakeItem) bool { return slices.Equal(a, b) }

	orig := testWakeItem{tool: "promise_check", from: "promise_check", text: "wake-1", at: t0, queuedAt: t0, depth: 1}
	sibling := testWakeItem{tool: "conversation_send", from: "conv2", text: "peer note", at: t0.Add(time.Second), queuedAt: t0.Add(time.Second), depth: 2}

	base := []testWakeItem{orig}
	fresh := []testWakeItem{orig, sibling}
	coalesced := orig
	coalesced.onceID = keyOf(orig)
	coalesced.text = "wake-2"
	coalesced.at = t0.Add(2 * time.Minute)
	coalesced.coalesced = 1
	target := []testWakeItem{coalesced}

	merged := reconcile.MergeRelayQueueSlice(base, target, fresh, slices.Clone[[]testWakeItem], keyOf, eqSlice, eqItem, eqItem)
	if len(merged) != 2 {
		t.Fatalf("CAS merge duplicated coalesced wake: len=%d merged=%+v", len(merged), merged)
	}
	if merged[0].onceID != keyOf(orig) || merged[0].text != "wake-2" || merged[0].coalesced != 1 || merged[1].text != "peer note" {
		t.Fatalf("unexpected CAS merged queue: %+v", merged)
	}
}
