package agentwait

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestReplyWakeDefaultImmediateCompatibility(t *testing.T) {
	for _, raw := range []json.RawMessage{nil, json.RawMessage(`null`)} {
		policy, err := ParseReplyWake(raw)
		if err != nil {
			t.Fatal(err)
		}
		window := NewReplyWakeWindow(policy)
		decision := window.Decide(time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC))
		if decision.Action() != ReplyWakeDelivered || !decision.NotBefore().IsZero() {
			t.Fatalf("omitted reply_wake changed immediate delivery: %+v", decision)
		}
		if !strings.Contains(decision.Reason(), "immediate") {
			t.Fatalf("immediate decision has no checkable reason: %+v", decision)
		}
	}
}

func TestReplyWakeAdmissionCoversBatchBoundaries(t *testing.T) {
	immediate := NewReplyWakeWindow(NewReplyWakePolicy(ReplyWakeImmediate))
	if immediate.Admit("", 3, 2, true, false) {
		t.Fatal("an immediate multi-target batch fired before every target settled")
	}
	if !immediate.Admit("", 3, 3, true, false) || immediate.Admit("wake-1", 3, 3, false, false) {
		t.Fatal("immediate admission did not preserve one aggregated wake")
	}
	deferred := NewReplyWakeWindow(NewReplyWakePolicy(ReplyWakeDeferred, 10*time.Minute))
	if deferred.Admit("", 2, 1, true, false) || !deferred.Admit("", 2, 2, true, false) {
		t.Fatal("the initial deferred batch did not aggregate its targets")
	}
	deferred.Decide(time.Now())
	if !deferred.Admit("wake-1", 3, 2, true, false) {
		t.Fatal("a pending deferred window let a new unsettled send block settled replies")
	}
	if deferred.Admit("wake-1", 3, 2, false, false) {
		t.Fatal("the same settled replies were admitted twice")
	}
	none := NewReplyWakeWindow(NewReplyWakePolicy(ReplyWakeNone))
	if none.Admit("", 1, 1, true, false) {
		t.Fatal("none policy admitted a reply-only wake")
	}
}

func TestReplyWakeUrgentOutcomesBypassPolicy(t *testing.T) {
	immediate := NewReplyWakeWindow(NewReplyWakePolicy(ReplyWakeImmediate))
	if immediate.Admit("", 2, 1, true, true) {
		t.Fatal("immediate policy stopped aggregating its existing multi-target batch")
	}
	for _, mode := range []ReplyWakeMode{ReplyWakeDeferred, ReplyWakeNone} {
		window := NewReplyWakeWindow(NewReplyWakePolicy(mode, 10*time.Minute))
		if !window.Admit("", 2, 1, true, true) {
			t.Fatalf("mode %q held an urgent outcome behind an unsettled target", mode)
		}
		decision := window.Decide(time.Now(), true)
		if decision.Action() != ReplyWakeDelivered || !decision.NotBefore().IsZero() {
			t.Fatalf("mode %q delayed an urgent outcome: %+v", mode, decision)
		}
	}
}

func TestReplyWakeDeferredTimelineKeepsFirstDeadline(t *testing.T) {
	start := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	policy, err := ParseReplyWake(json.RawMessage(`{"mode":"deferred","interval_seconds":600}`))
	if err != nil {
		t.Fatal(err)
	}
	immediate := NewReplyWakeWindow(NewReplyWakePolicy(ReplyWakeImmediate))
	if got := immediate.Decide(start); got.Action() != ReplyWakeDelivered {
		t.Fatalf("initial immediate wake = %+v", got)
	}
	window := NewReplyWakeWindow(policy)
	first := window.Decide(start.Add(4*time.Minute + 18*time.Second))
	wantDue := start.Add(14*time.Minute + 18*time.Second)
	if first.Action() != ReplyWakeHeld || !first.NotBefore().Equal(wantDue) {
		t.Fatalf("first deferred reply = %+v, want held until %s", first, wantDue)
	}
	for _, at := range []time.Time{
		start.Add(8*time.Minute + 52*time.Second),
		start.Add(9*time.Minute + 8*time.Second),
		wantDue.Add(-time.Nanosecond),
	} {
		got := window.Decide(at)
		if got.Action() != ReplyWakeHeld || !got.NotBefore().Equal(wantDue) {
			t.Fatalf("reply at %s moved the fixed deadline: %+v", at, got)
		}
	}
	if got := window.Decide(wantDue); got.Action() != ReplyWakeDelivered || !got.NotBefore().Equal(wantDue) {
		t.Fatalf("deadline did not release exactly one pending window: %+v", got)
	}
	window.Reset()
	if !window.Deadline().IsZero() {
		t.Fatalf("delivered window kept its old deadline: %s", window.Deadline())
	}
	later := window.Decide(wantDue.Add(time.Minute))
	if later.Action() != ReplyWakeHeld || !later.NotBefore().Equal(wantDue.Add(11*time.Minute)) {
		t.Fatalf("a new reply did not start a fresh window: %+v", later)
	}
}

func TestReplyWakeHandoverKeepsDeadline(t *testing.T) {
	start := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	policy := NewReplyWakePolicy(ReplyWakeDeferred, 10*time.Minute)
	window := NewReplyWakeWindow(policy)
	held := window.Decide(start)
	restored := RestoreReplyWakeWindow(window.Policy(), window.Deadline())
	if got := restored.Decide(start.Add(time.Minute)); !got.NotBefore().Equal(held.NotBefore()) || got.Action() != ReplyWakeHeld {
		t.Fatalf("handover moved the deferred deadline: before=%+v restored=%+v", held, got)
	}
	if restored.Policy().Mode() != ReplyWakeDeferred || restored.Policy().Interval() != 10*time.Minute {
		t.Fatalf("handover lost the policy: %+v", restored.Policy())
	}
}

func TestReplyWakeWindowsAreIndependent(t *testing.T) {
	start := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	policy := NewReplyWakePolicy(ReplyWakeDeferred, 10*time.Minute)
	firstTodo := NewReplyWakeWindow(policy)
	otherTodo := NewReplyWakeWindow(policy)
	otherSupervisor := NewReplyWakeWindow(policy)
	first := firstTodo.Decide(start)
	if got := otherTodo.Decide(start.Add(time.Minute)); !got.NotBefore().Equal(first.NotBefore().Add(time.Minute)) {
		t.Fatalf("another to-do shared the first deadline: first=%+v other=%+v", first, got)
	}
	if got := otherSupervisor.Decide(start.Add(2 * time.Minute)); !got.NotBefore().Equal(first.NotBefore().Add(2 * time.Minute)) {
		t.Fatalf("another supervisor shared the first deadline: first=%+v other=%+v", first, got)
	}
}

func TestReplyWakeNoneSuppressesOnlyTheWake(t *testing.T) {
	policy, err := ParseReplyWake(json.RawMessage(`{"mode":"none"}`))
	if err != nil {
		t.Fatal(err)
	}
	window := NewReplyWakeWindow(policy)
	decision := window.Decide(time.Now())
	if decision.Action() != ReplyWakeSuppressed || !decision.NotBefore().IsZero() {
		t.Fatalf("none policy scheduled a wake: %+v", decision)
	}
	if !strings.Contains(decision.Reason(), "agent_read") {
		t.Fatalf("suppression reason does not preserve read-back: %+v", decision)
	}
}

func TestReplyWakeDecisionTraceNamesEachOutcome(t *testing.T) {
	start := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name   string
		policy ReplyWakePolicy
		at     time.Time
		want   ReplyWakeAction
		reason string
	}{
		{"delivered", NewReplyWakePolicy(ReplyWakeImmediate), start, ReplyWakeDelivered, "immediate"},
		{"held", NewReplyWakePolicy(ReplyWakeDeferred, 10*time.Minute), start, ReplyWakeHeld, "first completed batch"},
		{"suppressed", NewReplyWakePolicy(ReplyWakeNone), start, ReplyWakeSuppressed, "agent_read"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			window := NewReplyWakeWindow(tc.policy)
			got := window.Decide(tc.at)
			if got.Action() != tc.want || !strings.Contains(got.Reason(), tc.reason) {
				t.Fatalf("decision = %+v, want action %q and reason containing %q", got, tc.want, tc.reason)
			}
			trace := got.Trace("supervisor-1", "todo-1")
			if !strings.Contains(trace, tc.want.String()) || !strings.Contains(trace, tc.reason) || !strings.Contains(trace, "todo-1") {
				t.Fatalf("runtime trace = %q, want action, reason and to-do", trace)
			}
		})
	}
}

func TestReplyWakeArgumentValidation(t *testing.T) {
	valid := []struct {
		raw      string
		mode     ReplyWakeMode
		interval time.Duration
	}{
		{`{"mode":"immediate"}`, ReplyWakeImmediate, 0},
		{`{"mode":"deferred"}`, ReplyWakeDeferred, 10 * time.Minute},
		{`{"mode":"deferred","interval_seconds":1}`, ReplyWakeDeferred, time.Second},
		{`{"mode":"none"}`, ReplyWakeNone, 0},
	}
	for _, tc := range valid {
		got, err := ParseReplyWake(json.RawMessage(tc.raw))
		if err != nil || got.Mode() != tc.mode || got.Interval() != tc.interval {
			t.Errorf("ParseReplyWake(%s) = %+v, %v; want mode %q and interval %s", tc.raw, got, err, tc.mode, tc.interval)
		}
	}
	for _, raw := range []string{
		`{}`, `{"mode":"later"}`, `{"mode":"none","interval_seconds":10}`,
		`{"mode":"deferred","interval_seconds":0}`, `{"mode":"deferred","interval_seconds":21601}`,
		`{"mode":"deferred","interval_seconds":9223372036854775807}`,
		`{"mode":"deferred","unknown":true}`, `[]`,
	} {
		if _, err := ParseReplyWake(json.RawMessage(raw)); err == nil {
			t.Errorf("ParseReplyWake(%s) accepted invalid input", raw)
		}
	}
}

func TestMigrateLegacyReplyWakeIDsDeterministicAcrossIterations(t *testing.T) {
	type record struct{ id, key, policy string }
	for i := 0; i < 50; i++ {
		pending := map[string]record{
			"todo|agent_send_replies@conv:deferred": {id: "todo|agent_send_replies@conv", key: "deferred", policy: "deferred"},
			"todo|agent_send_replies@conv:none":     {id: "todo|agent_send_replies@conv", key: "none", policy: "none"},
		}
		MigrateLegacyReplyWakeIDs(pending, func(g record) (string, string, string) { return g.id, g.key, g.policy }, func(legacy, canonical record) record {
			return record{id: canonical.id, key: canonical.key + "+" + legacy.key, policy: legacy.policy}
		})
		if got := pending["todo|agent_send_replies@conv"].key; got != "deferred+none" {
			t.Fatalf("iteration %d produced a nondeterministic result %q", i, got)
		}
	}
}
