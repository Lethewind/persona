package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// After a supervisor escalates a pending interaction via ask_escalate:
// 1. escalatedUserSessions records the session so superviseWatch suppresses duplicate sigNeedsYou nudges.
// 2. The escalated ID and content fingerprint persist across manager restarts, preventing restoreRoute or
//    recreated terminal/question dialogs from re-locking the card under a supervisor.
// 3. Resolving the escalated interaction clears its persisted ID and fingerprint.
func TestEscalatedAsksPersistAcrossRestartAndSuppressNeedsYou(t *testing.T) {
	st := newFleetMem()
	e := newRouteEnv(t, st, true)
	setSettings(t, e.s, func(v *Settings) { v.Leaders = nil })

	supQ := askQuestion("ix_escalated_persist", "worker-1")
	supDone := e.raise(supQ)
	waitFor(t, "supervised question marked delegating", func() bool { return e.lastShown(supQ.ID).Delegating })

	args, err := json.Marshal(map[string]any{
		"todo_id":   e.todo.ID,
		"reason":    "Need owner decision on target branch",
		"recommend": "Use main",
		"why_owner": whyOnlyOwnerKnow,
		"p0":        true,
	})
	if err != nil {
		t.Fatal(err)
	}
	msg, err := e.s.toolAskEscalate(context.Background(), "conv1", args)
	if err != nil {
		t.Fatalf("ask_escalate failed: %v", err)
	}
	if !strings.Contains(msg, "1 card(s)") {
		t.Fatalf("unexpected ask_escalate message: %q", msg)
	}
	waitFor(t, "escalated question pushed to owner", func() bool { return e.pushesOf(supQ.ID) == 1 })
	if e.lastShown(supQ.ID).Delegating {
		t.Fatal("escalated question should no longer be marked delegating")
	}

	// 1. escalatedUserSessions tracks (mac, worker-1) so superviseWatch does not emit duplicate sigNeedsYou.
	escSessions := e.s.escalatedUserSessions()
	if !escSessions[[2]string{"mac", "worker-1"}] {
		t.Fatalf("escalatedUserSessions missing worker-1: %+v", escSessions)
	}

	// 2. Simulate manager restart: both the original interaction ID and a recreated dialog with a new ID
	//    (same content fingerprint) remain recognized as escalated and are not re-locked.
	restarted := New(Options{Hub: e.f, Store: func() Store { return st }, Logf: testLogf(t)})
	withSettings(t, e.f, restarted)
	setSettings(t, restarted, func(v *Settings) { v.Main = "conv1" })

	if !restarted.wasEscalated(context.Background(), supQ) {
		t.Fatal("escalated interaction ID was not recognized after restart")
	}
	if restarted.restoreRoute(context.Background(), supQ) {
		t.Fatal("restoreRoute re-locked escalated interaction ID after restart")
	}

	recreated := supQ
	recreated.ID = "ix_escalated_persist_recreated"
	if !restarted.wasEscalated(context.Background(), recreated) {
		t.Fatal("recreated escalated question was not recognized via fingerprint across restart")
	}
	if restarted.restoreRoute(context.Background(), recreated) {
		t.Fatal("restoreRoute re-locked a recreated escalated card after restart")
	}
	if restarted.routeAsk(recreated) {
		t.Fatal("routeAsk re-locked a recreated escalated card after restart")
	}

	// 3. Resolving the original card clears its persisted ID and fingerprint.
	res := proto.Resolution{Answers: map[string]string{supQ.Questions[0].Question: "main"}}
	if err := e.s.resolve(supQ.ID, res); err != nil {
		t.Fatal(err)
	}
	answerOf(t, supDone)
	e.s.escalatedResolved(context.Background(), supQ, res, "resolved")
	if e.s.wasEscalated(context.Background(), supQ) {
		t.Fatal("resolved card ID was not cleared")
	}
	if e.s.wasEscalated(context.Background(), recreated) {
		t.Fatal("resolved card fingerprint was not cleared")
	}

	restartedAfterResolve := New(Options{Hub: e.f, Store: func() Store { return st }, Logf: testLogf(t)})
	withSettings(t, e.f, restartedAfterResolve)
	setSettings(t, restartedAfterResolve, func(v *Settings) { v.Main = "conv1" })
	if restartedAfterResolve.wasEscalated(context.Background(), recreated) {
		t.Fatal("cleared fingerprint still persisted across restart")
	}
}
