package agentwait

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestReplyWakeDeferredRejectsEmptyAnchor(t *testing.T) {
	window := NewReplyWakeWindow(NewReplyWakePolicy(ReplyWakeDeferred, 10*time.Minute))
	decision := window.Decide(time.Time{})
	if decision.Action() != ReplyWakeSuppressed || !window.Deadline().IsZero() {
		t.Fatalf("an empty batch anchored a deadline: decision=%+v deadline=%s", decision, window.Deadline())
	}
}

func TestReplyWakeSetPolicyPreservesDeadlineAndUsesNewIntervalNext(t *testing.T) {
	start := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	window := NewReplyWakeWindow(NewReplyWakePolicy(ReplyWakeDeferred, 15*time.Minute))
	held := window.Decide(start)
	window.SetPolicy(NewReplyWakePolicy(ReplyWakeDeferred, 20*time.Minute))
	if got := window.Decide(start.Add(time.Minute)); !got.NotBefore().Equal(held.NotBefore()) {
		t.Fatalf("a new policy moved the active deadline: before=%s after=%s", held.NotBefore(), got.NotBefore())
	}
	window.Reset()
	next := window.Decide(start.Add(30 * time.Minute))
	if want := start.Add(50 * time.Minute); !next.NotBefore().Equal(want) {
		t.Fatalf("next window used the old interval: got %s want %s", next.NotBefore(), want)
	}
}

func TestHandledBookEpochIsGlobalAndMonotonic(t *testing.T) {
	var book HandledBook
	first := book.NextEpoch()
	for i := 0; i < 5; i++ {
		if next := book.NextEpoch(); next <= first {
			t.Fatalf("epoch did not increase globally: previous=%d next=%d", first, next)
		} else {
			first = next
		}
	}
}

func TestReplySendIsOlderOrdersConcurrentSends(t *testing.T) {
	now := time.Now()
	if !ReplySendIsOlder(now, now.Add(time.Second)) || ReplySendIsOlder(now.Add(time.Second), now) || ReplySendIsOlder(now, now) {
		t.Fatal("send ordering accepted a stale replacement or rejected an equal/newer send")
	}
}

func TestReplyWakeHandoverKeepsLegacyPayloadAndAdditionalPolicies(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	immediate := NewReplyWakeHandoverBatch(map[string]ReplyWakeHandoverTarget{"m\x00a": {}}, now, 1, "wake-immediate", ReplyWakeImmediate, 0, time.Time{})
	deferred := NewReplyWakeHandoverBatch(map[string]ReplyWakeHandoverTarget{"m\x00b": {}}, now, 2, "wake-deferred", ReplyWakeDeferred, 15*time.Minute, now.Add(15*time.Minute))
	var combined ReplyWakeHandoverBatch
	combined = combined.WithPolicyBatch(deferred)
	combined = immediate.WithPolicyBatches(combined.PolicyBatches())
	if len(combined.Targets()) != 1 || len(combined.PolicyBatches()) != 1 || len(combined.AllBatches()) != 2 {
		t.Fatalf("legacy and additional batches were not preserved: %+v", combined)
	}
	raw, err := json.Marshal(combined)
	if err != nil {
		t.Fatal(err)
	}
	var restored ReplyWakeHandoverBatch
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	if got := restored.AllBatches(); len(got) != 2 || got[1].ReplyWake() != ReplyWakeDeferred || got[1].ReplyWakeInterval() != 15*time.Minute {
		t.Fatalf("handover lost an additional policy or its interval: %+v", got)
	}
	var deferredOnly ReplyWakeHandoverBatch
	deferredOnly = deferredOnly.WithPolicyBatch(deferred)
	if len(deferredOnly.Targets()) != 1 || len(deferredOnly.AllBatches()) != 1 {
		t.Fatalf("legacy mirror or exact deferred restore was lost: %+v", deferredOnly)
	}
}

func TestMergeReplyWakeTargetsKeepsAllAndNewest(t *testing.T) {
	start := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	older := NewReplyWakeTarget("m", "a", "Old A", "replied", start, start.Add(time.Second))
	newer := NewReplyWakeTarget("m", "a", "New A", "replied", start.Add(time.Minute), start.Add(2*time.Minute))
	other := NewReplyWakeTarget("m", "b", "B", "replied", start, start.Add(3*time.Second))
	merged := MergeReplyWakeTargets([]ReplyWakeTarget{older}, []ReplyWakeTarget{newer, other})
	if len(merged) != 2 {
		t.Fatalf("merged targets lost an unread session: %+v", merged)
	}
	for _, target := range merged {
		if target.SessionID() == "a" && target.Label() != "New A" {
			t.Fatalf("an older send replaced the newest target: %+v", merged)
		}
	}
}

func TestLogReplyWakeTracesEmitsEveryTrace(t *testing.T) {
	var logs []string
	logf := func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	LogReplyWakeTraces(logf, []string{"held: first", "delivered: second", "suppressed: third"})
	LogReplyWakeDecision(logf, "supervisor-1", "todo-1", ReplyWakeDecision{action: ReplyWakeDelivered, reason: "check"})
	joined := strings.Join(logs, "\n")
	for _, want := range []string{"held: first", "delivered: second", "suppressed: third", "supervisor=supervisor-1 todo=todo-1 delivered: check"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("trace %q missing from %q", want, joined)
		}
	}
}
