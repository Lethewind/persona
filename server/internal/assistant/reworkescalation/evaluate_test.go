package reworkescalation

import (
	"context"
	"testing"
)

func baseQuality(n int) Observation {
	return NewObservation().
		WithTodo("t1").WithTrigger("trig-1").WithFailure("fail-1").
		WithSignal(SignalQuality).WithQualityFailures(n)
}

// Contract batch 3: quality_failures is the de-duplicated count for the current
// acceptance cycle including this event. Missing and zero differ; neither may guess
// an escalation. 1 -> retry, 2 -> handoff, later -> stay.
func TestEvaluateQualityCountLadder(t *testing.T) {
	cases := []struct {
		name       string
		obs        Observation
		wantAct    string
		wantEsc    bool
		wantReason string
	}{
		{"missing count never guesses", NewObservation().WithSignal(SignalQuality).WithTrigger("t").WithFailure("f"),
			ActionKeep, false, ReasonQualityCountMissing},
		{"explicit zero stays", baseQuality(0), ActionKeep, false, ReasonQualityStay},
		{"one retries same candidate", baseQuality(1), ActionRetry, false, ReasonQualityRetry},
		{"two proposes handoff", baseQuality(2), ActionHandoff, true, ReasonQualityHandoff},
		{"three stays", baseQuality(3), ActionKeep, false, ReasonQualityStay},
		{"ten stays", baseQuality(10), ActionKeep, false, ReasonQualityStay},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := Evaluate(context.Background(), tc.obs)
			if e.Action() != tc.wantAct || e.Escalate() != tc.wantEsc || e.Reason() != tc.wantReason {
				t.Fatalf("got action=%s esc=%v reason=%s; want %s/%v/%s",
					e.Action(), e.Escalate(), e.Reason(), tc.wantAct, tc.wantEsc, tc.wantReason)
			}
		})
	}
}

// A handoff proposal needs both stable ids; a missing identity must not execute.
func TestEvaluateQualityHandoffRequiresIdentity(t *testing.T) {
	noTrigger := baseQuality(2).WithTrigger("")
	if e := Evaluate(context.Background(), noTrigger); e.Action() != ActionKeep || e.Reason() != ReasonMissingIdentity {
		t.Fatalf("missing trigger = %s/%s, want keep/missing identity", e.Action(), e.Reason())
	}
	noFailure := baseQuality(2).WithFailure("")
	if e := Evaluate(context.Background(), noFailure); e.Action() != ActionKeep || e.Reason() != ReasonMissingIdentity {
		t.Fatalf("missing failure = %s/%s, want keep/missing identity", e.Action(), e.Reason())
	}
}

// The same failure whose action the hub already consumed replays as a no-op: one
// failure must never produce a second dispatch.
func TestEvaluateConsumedFailureIsIdempotent(t *testing.T) {
	obs := baseQuality(2).WithConsumedFailures("fail-1")
	e := Evaluate(context.Background(), obs)
	if !e.Consumed() || e.Action() != ActionKeep || e.Reason() != ReasonSameFailureConsumed {
		t.Fatalf("consumed replay = consumed=%v action=%s reason=%s", e.Consumed(), e.Action(), e.Reason())
	}
}

// Stall is observation-only during the one-week trial: even a confirmed stall with
// full identity proposes keep, never a handoff. An unconfirmed stall is kept too.
func TestEvaluateStallObservationTrialDoesNotSwitch(t *testing.T) {
	confirmed := NewObservation().WithSignal(SignalStalled).
		WithTrigger("trig-s").WithFailure("fail-s").WithStallConfirmed(true)
	e := Evaluate(context.Background(), confirmed)
	if e.Action() != ActionKeep || e.Escalate() || e.Reason() != ReasonStallObservationTrial {
		t.Fatalf("confirmed stall = %s esc=%v %s; trial must only mark", e.Action(), e.Escalate(), e.Reason())
	}
	unconfirmed := NewObservation().WithSignal(SignalStalled).
		WithTrigger("trig-s2").WithFailure("fail-s2").WithStallConfirmed(false)
	e2 := Evaluate(context.Background(), unconfirmed)
	if e2.Action() != ActionKeep || e2.Reason() != ReasonStallNotConfirmed {
		t.Fatalf("unconfirmed stall = %s/%s", e2.Action(), e2.Reason())
	}
}

// External input and owner decisions are isolated buckets: they wait/ask elsewhere
// and never advance the quality ladder or switch models.
func TestEvaluateIsolatedSignalsNeverEscalate(t *testing.T) {
	for _, sig := range []string{SignalExternal, SignalDecision, SignalProgress, SignalNone, "mystery"} {
		e := Evaluate(context.Background(), NewObservation().WithSignal(sig).WithTrigger("t").WithFailure("f"))
		if e.Escalate() || e.Action() != ActionKeep {
			t.Fatalf("signal %s escalated/action=%s: %s", sig, e.Action(), e.Reason())
		}
	}
}

// A stall later proven to be the same root cause as a quality defect is reclassified
// atomically: the quality count is the sole authority, so the event still yields at
// most one quality action and carries the reclassified trace.
func TestEvaluateReclassifiedStallUsesQualityCountOnce(t *testing.T) {
	obs := baseQuality(2).WithReclassified(true)
	e := Evaluate(context.Background(), obs)
	if !e.Reclassified() || e.Action() != ActionHandoff || e.Reason() != ReasonQualityHandoff {
		t.Fatalf("reclassified = reclass=%v %s/%s", e.Reclassified(), e.Action(), e.Reason())
	}
}
