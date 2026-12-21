package autopull

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestRecoveryCardEvidence(t *testing.T) {
	now := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	yes, no := true, false
	for _, tc := range []struct {
		kind, status string
		result       proto.Resolution
		want         string
	}{
		{proto.IxQuestion, "resolved", proto.Resolution{Text: "private answer"}, "answered"},
		{proto.IxPermission, "resolved", proto.Resolution{Allow: &yes}, "approved"},
		{proto.IxPermission, "resolved", proto.Resolution{Allow: &no}, "declined"},
		{proto.IxPlan, "resolved", proto.Resolution{Approve: &yes}, "approved"},
		{proto.IxPlan, "resolved", proto.Resolution{Approve: &no}, "declined"},
		{proto.IxQuestion, "expired", proto.Resolution{}, "expired"},
		{proto.IxPermission, "cancelled", proto.Resolution{Dismiss: true, Reason: proto.DismissedWithdrawn}, "withdrawn"},
		{proto.IxPermission, "cancelled", proto.Resolution{Cancel: true}, ""},
		{proto.IxQuestion, "pending", proto.Resolution{Text: "sample"}, ""},
		{proto.IxQuestion, "resolved", proto.Resolution{AnsweredBy: proto.AnsweredByAssistant, Text: "sample"}, ""},
		{proto.IxQuestion, "failed", proto.Resolution{Text: "sample"}, ""},
		{proto.IxScreen, "expired", proto.Resolution{}, ""},
	} {
		b := new(Book)
		b.SetNow(func() time.Time { return now })
		ix := proto.Interaction{ID: "question", Kind: tc.kind, TodoID: "task", CreatedAt: now.Add(-time.Minute)}
		b.ObserveCard(ix, tc.status, tc.result)
		e := b.incidents["task"]
		if e.Cause != tc.want {
			t.Fatalf("%s %s got %q want %q", tc.kind, tc.status, e.Cause, tc.want)
		}
		if tc.want != "" {
			text, _ := (Recovery{"task", e}).message("lead", "round", now)
			if !strings.Contains(text, tc.want) || !strings.Contains(text, "question") || strings.Contains(text, "private") {
				t.Fatal(text)
			}
		}
	}
	var b Book
	b.ObserveDecision("task", "d", now, time.Time{}, time.Time{}, false)
	if len(b.incidents) != 0 {
		t.Fatal("pending decision recorded")
	}
	b.ObserveDecision("task", "d", now, now.Add(time.Hour), time.Time{}, true)
	if b.incidents["task"].Cause != "expired" {
		t.Fatal("missing default expiry")
	}
	b.ObserveDecision("task", "d2", now.Add(2*time.Hour), time.Time{}, now.Add(3*time.Hour), false)
	if b.incidents["task"].Cause != "withdrawn" {
		t.Fatal("missing withdrawal")
	}
}

func TestRecoveryDeliveryLifecycle(t *testing.T) {
	base := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	now := base
	b := new(Book)
	b.SetNow(func() time.Time { return now })
	st := newMemSettingStore()
	b.ObserveGuard("task", "lead", false)
	var keys []string
	progress := false
	inspect := func(r Recovery) (string, string) {
		if progress {
			return "", ""
		}
		return "lead", "round"
	}
	step := func(minutes int, mode, to, reason string) {
		t.Helper()
		now = base.Add(time.Duration(minutes) * time.Minute)
		calls := 0
		got := b.SweepRecovery(t.Context(), st, now, "main", inspect, func(r Recovery, target, text, key string) (bool, bool, bool) {
			calls++
			if target != to || !strings.Contains(text, "Task task") || !strings.Contains(text, "read-only to writable") {
				t.Fatalf("minute %d unexpected message %s %s", minutes, target, text)
			}
			keys = append(keys, key)
			return mode == "sent", mode == "suppressed", mode == "uncertain"
		})
		radar := NewStatusShell(false, false, false, false, true, "", "all", b.StatusSnapshot()).StallRecovery
		if (got == 1) != (mode == "sent") || (calls == 1) != (to != "") || radar == nil || radar.Reason != reason {
			t.Fatalf("minute %d wakes=%d calls=%d radar=%+v", minutes, got, calls, radar)
		}
		if minutes < 100 && (!radar.LastWakeAt.IsZero() || !b.incidents["task"].Woke.IsZero()) {
			t.Fatal("unconfirmed wake spent cooldown")
		}
	}
	step(29, "", "", "no_stall")
	st.setReadErr(recoveryKey, errors.New("unavailable"))
	step(30, "", "", "store_unavailable")
	st.setReadErr(recoveryKey, nil)
	step(30, "failed", "lead", "relay_failed")
	step(39, "", "", "backoff")
	step(40, "suppressed", "lead", "relay_suppressed")
	step(59, "", "", "backoff")
	step(60, "uncertain", "lead", "unconfirmed")
	step(99, "", "", "backoff")
	step(100, "sent", "lead", "wake")
	if keys[0] != keys[1] || keys[1] != keys[2] || keys[2] != keys[3] {
		t.Fatal("retry key changed in the same bucket")
	}
	b = new(Book)
	step(159, "", "", "grace")
	progress = true
	step(160, "", "", "held")
	progress = false
	step(161, "failed", "main", "relay_failed")
	step(171, "sent", "main", "escalated")
	if keys[4] == keys[3] || keys[4] != keys[5] {
		t.Fatal("escalation identity")
	}
	b = new(Book)
	step(400, "", "", "no_stall")
}

func TestRecoveryGenerationAndQuietGates(t *testing.T) {
	now := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	b := new(Book)
	b.SetNow(func() time.Time { return now })
	ix := proto.Interaction{ID: "card", TodoID: "task", Kind: proto.IxQuestion, CreatedAt: now.Add(-time.Minute)}
	b.ObserveCard(ix, "expired", proto.Resolution{})
	r := Recovery{"task", b.incidents["task"]}
	if !r.ExpiredOccurrence(ix.ID, ix.CreatedAt) || r.ExpiredOccurrence(ix.ID, now) || r.ExpiredOccurrence("other", ix.CreatedAt) {
		t.Fatal("wrong expiration generation")
	}
	_, key := r.message("lead", "one", now)
	_, round := r.message("lead", "two", now)
	_, bucket := r.message("lead", "one", now.Add(IdleCooldown))
	now = now.Add(time.Minute)
	b.ObserveCard(ix, "expired", proto.Resolution{})
	if b.incidents["task"] != r.incident {
		t.Fatal("duplicate callback reset age")
	}
	ix.CreatedAt = now
	b.ObserveCard(ix, "expired", proto.Resolution{})
	_, card := (Recovery{"task", b.incidents["task"]}).message("lead", "one", now)
	if key == round || key == bucket || key == card {
		t.Fatal("generation collision")
	}
	pending := NewPendingSnapshot()
	pending.AddInteraction(ix)
	if !pending.HasTodoCard("task", "") {
		t.Fatal("missed bound live card")
	}
	for _, state := range []string{"parked", "accepted", "cancelled", "user_check", "unknown"} {
		if r.ReviewAllows(state, r.At) {
			t.Fatal(state)
		}
	}
	for _, kind := range []assistantwire.WaitKind{assistantwire.WaitDate, assistantwire.WaitDependency, assistantwire.WaitExternal, assistantwire.WaitUser} {
		if !r.HoldsWait(assistantwire.TaskPhaseWaiting, &assistantwire.TaskWaitState{WaitingOn: kind}) {
			t.Fatal(kind)
		}
	}
	if !r.HoldsWait(assistantwire.TaskPhaseDone, nil) || r.HoldsWait(assistantwire.TaskPhaseWaiting, &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitUser, Target: assistantwire.TaskWaitTarget{Ref: "card"}}) {
		t.Fatal("terminal card wait identity")
	}
	for _, c := range []proto.Session{{Status: proto.StatusWorking}, {State: proto.StateWorking}, {Status: proto.StatusBlocked}, {Activity: "running"}, {ActivityAt: &now}, {UpdatedAt: now}, {BackgroundWorking: true}, {PendingInteractions: 1}, {AwaitsReply: true}, {Starting: true}} {
		if !RecoveryBusy(c, now) {
			t.Fatal("missed session activity")
		}
	}
	if RecoveryBusy(proto.Session{Status: proto.StatusIdle, UpdatedAt: now.Add(-time.Hour)}, now) {
		t.Fatal("quiet session suppressed")
	}
}

func TestRecoveryBudgetAndReplacement(t *testing.T) {
	now := time.Now().UTC()
	b := new(Book)
	b.SetNow(func() time.Time { return now })
	st := newMemSettingStore()
	for i := range MaxBookEntries + 5 {
		now = now.Add(time.Second)
		b.ObserveGuard(fmt.Sprint(i), "lead", true)
	}
	if len(b.incidents) != MaxBookEntries {
		t.Fatal("unbounded ledger")
	}
	now = now.Add(time.Hour)
	sent := 0
	inspect := func(Recovery) (string, string) { return "lead", "generation" }
	send := func(r Recovery, to, text, key string) (bool, bool, bool) {
		if !strings.Contains(text, "permission increase") {
			t.Fatal(text)
		}
		sent++
		return true, false, false
	}
	b.SweepRecovery(t.Context(), st, now, "main", inspect, send)
	b.SweepRecovery(t.Context(), st, now.Add(time.Minute), "main", inspect, send)
	if sent != 1 {
		t.Fatalf("wake budget %d", sent)
	}
	now = now.Add(RecoveryHorizon)
	b.SweepRecovery(t.Context(), st, now, "main", inspect, send)
	if len(b.incidents) != 0 {
		t.Fatal("stale observations retained")
	}
	b.ObserveGuard("task", "lead", false)
	now = now.Add(time.Hour)
	b.SweepRecovery(t.Context(), st, now, "main", func(r Recovery) (string, string) {
		b.ObserveGuard(r.Task(), "lead", true)
		return "lead", "generation"
	}, send)
	if sent != 1 {
		t.Fatal("stale observation sent after concurrent replacement")
	}
}

func TestRecoveryUncertainRetryCrossesBucket(t *testing.T) {
	st := newMemSettingStore()
	now := time.Date(2030, 1, 1, 13, 59, 0, 0, time.UTC)
	b := new(Book)
	b.ObserveDecision("sample", "review", now.Add(-2*time.Hour), now.Add(-time.Hour), time.Time{}, false)
	inspect := func(Recovery) (string, string) { return "lead", "round" }
	first := ""
	for attempt := range 6 {
		b.SweepRecovery(t.Context(), st, now, "main", inspect, func(r Recovery, to, text, key string) (bool, bool, bool) {
			if first == "" {
				first = key
			}
			if first != key {
				t.Fatal("unconfirmed send lost its idempotency key")
			}
			return false, false, true
		})
		e := b.incidents["sample"]
		if !e.Woke.IsZero() || e.Retry.Sub(now) != IdleCheckInterval<<min(attempt, 3) {
			t.Fatalf("attempt %d: %+v", attempt, e)
		}
		now = e.Retry
		b = new(Book)
	}
}

func TestRecoveryDecisionAndHoldBoundaries(t *testing.T) {
	now := time.Now().UTC()
	r := Recovery{id: "task", incident: incident{Decision: true, Created: now.Add(-time.Hour), At: now, Card: "round"}}
	if r.HeldByDecision(r.Created, now, false, false) || !r.HeldByDecision(r.Created, now, false, true) || !r.HeldByDecision(now, time.Time{}, false, false) {
		t.Fatal("decision delivery gates")
	}
	if !r.ReviewAllows("rework", now.Add(time.Second)) {
		t.Fatal("automatic decision settlement counted as progress")
	}
	r.Woke = now.Add(time.Hour)
	if r.ReviewAllows("rework", r.Woke.Add(time.Second)) {
		t.Fatal("post-wake state change ignored")
	}
	var b Book
	for _, ix := range []proto.Interaction{
		{Kind: proto.IxPermission, Private: true},
		{Kind: proto.IxQuestion, ToolName: "ask_user", ToolInput: []byte(`{"decision_scope":"internal"}`)},
		{Kind: proto.IxQuestion, MirrorOf: "original"},
	} {
		ix.TodoID, ix.ID, ix.CreatedAt = "task", "card", now
		b.ObserveCard(ix, "expired", proto.Resolution{})
	}
	if len(b.incidents) > 0 {
		t.Fatal("private or internal card leaked")
	}
}

func TestRecoveryInterleavedCards(t *testing.T) {
	now := time.Now().UTC()
	var b Book
	b.SetNow(func() time.Time { return now })
	first := proto.Interaction{ID: "question", Kind: proto.IxQuestion, TodoID: "task", CreatedAt: now.Add(-2 * time.Minute)}
	second := proto.Interaction{ID: "permission", Kind: proto.IxPermission, TodoID: "task", CreatedAt: now.Add(-time.Minute)}
	allow := true
	b.ObserveCard(second, "resolved", proto.Resolution{Allow: &allow})
	if b.incidents["task"].Card != second.ID {
		t.Fatal("first completion missing")
	}
	now = now.Add(time.Minute)
	answer := proto.Resolution{Answers: map[string]string{"Choice": "A"}}
	b.ObserveCard(first, "resolved", answer)
	got := b.incidents["task"]
	if got.Card != first.ID || !got.At.Equal(now) || got.Cause != proto.OutcomeAnswered {
		t.Fatalf("later answer lost: %+v", got)
	}
	now = now.Add(time.Minute)
	b.ObserveCard(first, "resolved", answer)
	if b.incidents["task"] != got {
		t.Fatal("duplicate answer restarted the quiet period")
	}
}

func TestRecoveryNoSeparateEscalation(t *testing.T) {
	for _, main := range []string{"", "lead"} {
		st := newMemSettingStore()
		now := time.Now().UTC()
		var b Book
		b.SetNow(func() time.Time { return now })
		b.ObserveGuard("task", "lead", false)
		checks := 0
		inspect := func(Recovery) (string, string) {
			checks++
			return "lead", "round"
		}
		send := func(Recovery, string, string, string) (bool, bool, bool) { return true, false, false }
		if b.SweepRecovery(t.Context(), st, now.Add(recoveryQuiet), main, inspect, send) != 1 {
			t.Fatal("missing initial wake")
		}
		for _, target := range []string{main, "other"} {
			var restarted Book
			restarted.SweepRecovery(t.Context(), st, now.Add(2*time.Hour), target, inspect, send)
			s := restarted.recovery
			if checks != 1 || s.Reason != "no_stall" || s.LastWakeAt.IsZero() || !s.LastEscalationAt.IsZero() {
				t.Fatalf("completed wake revisited: %+v", s)
			}
		}
	}
}
