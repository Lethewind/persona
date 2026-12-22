package reworkescalation

import (
	"context"
	"strconv"
	"testing"
)

// Replay of the 2026-12-15/16 Seed quality E2E (todo_056a770cb80189b5): alpha and
// beta are two distinct in-scope quality defects; gamma=white is an added
// requirement (external input). The de-duplicated cycle count must reach 2 only at
// the second defect, and the external addition must not advance it.
func TestReplayAlphaBetaGammaQualityCycle(t *testing.T) {
	// Alpha: first counted quality failure -> retry on the same Seed candidate.
	alpha := Evaluate(context.Background(), NewObservation().
		WithTodo("todo_test").WithTrigger("review-alpha").WithFailure("defect-alpha").
		WithSignal(SignalQuality).WithQualityFailures(1).WithEvidence("task_reviewed:alpha"))
	if alpha.Action() != ActionRetry || alpha.Escalate() {
		t.Fatalf("alpha = %s/%s, want retry without escalation", alpha.Action(), alpha.Reason())
	}
	// Gamma: new requirement, isolated from the quality bucket; no count change.
	gamma := Evaluate(context.Background(), NewObservation().
		WithTodo("todo_test").WithTrigger("review-gamma").WithFailure("req-gamma").
		WithSignal(SignalExternal).WithEvidence("task_reviewed:gamma=white"))
	if gamma.Action() != ActionKeep || gamma.Reason() != ReasonExternalIsolated {
		t.Fatalf("gamma = %s/%s, want isolated keep", gamma.Action(), gamma.Reason())
	}
	// Beta: second distinct quality failure (alpha's failure id differs) -> handoff.
	beta := Evaluate(context.Background(), NewObservation().
		WithTodo("todo_test").WithTrigger("review-beta").WithFailure("defect-beta").
		WithSignal(SignalQuality).WithQualityFailures(2).WithEvidence("task_reviewed:beta"))
	if beta.Action() != ActionHandoff || !beta.Escalate() {
		t.Fatalf("beta = %s/%s, want handoff", beta.Action(), beta.Reason())
	}
	// Replaying the same beta trigger/failure after the hub consumed it is a no-op.
	replay := Evaluate(context.Background(), NewObservation().
		WithTodo("todo_test").WithTrigger("review-beta").WithFailure("defect-beta").
		WithSignal(SignalQuality).WithQualityFailures(2).WithConsumedFailures("defect-beta"))
	if replay.Action() != ActionKeep || !replay.Consumed() {
		t.Fatalf("beta replay = %s consumed=%v, want idempotent keep", replay.Action(), replay.Consumed())
	}
}

// Replay of the TUI false-negative found on 2026-12-16: animated spinner frames
// with changing counters used to produce zero counted calls, so no_progress never
// fired. The semantic marker now clusters them as a repeated-conclusion/action
// suspect during the observation trial, while still proposing no model switch.
func TestReplayTUIDynamicFramesMarkedButNotSwitched(t *testing.T) {
	frames := make([]StallEvent, 0, 24)
	for i := 0; i < 24; i++ {
		frames = append(frames, NewStallEvent(EventAction, "",
			"⠋ waiting for build "+strconv.Itoa(i)+"s", "still running, no output", false, "frame-"+strconv.Itoa(i)))
	}
	marks := MarkStalls(frames)
	if len(marks) != 1 || marks[0].Type() != MarkSameActionSameResult {
		t.Fatalf("TUI frames marks = %+v, want one same-action-same-result cluster", marks)
	}
	// Trial policy: the mark is observable but Evaluate never escalates on stall.
	e := Evaluate(context.Background(), NewObservation().
		WithTrigger("spin-stretch-1").WithFailure("tui-build-loop").
		WithSignal(SignalStalled).WithStallConfirmed(true).
		WithEvidence("mark:same_action_same_result"))
	if e.Action() != ActionKeep || e.Escalate() || e.Reason() != ReasonStallObservationTrial {
		t.Fatalf("TUI stall evaluation = %s esc=%v %s; observation trial must keep", e.Action(), e.Escalate(), e.Reason())
	}
}

// Research/diagnosis counterexample from the 2026-12-16 investigation: reading
// different files, excluding root causes and reaching a new conclusion is effective
// work even when the agent is busy for a long stretch. The marker must not fire.
func TestReplayDiagnoseResearchCounterexample(t *testing.T) {
	events := []StallEvent{
		NewStallEvent(EventAction, "", "rg bridge.go", "found the hardcoded false argument", false, "r1"),
		NewStallEvent(EventAction, "", "sed -n supervise_progress.go", "read SpinWatch.Check eligibility", false, "r2"),
		NewStallEvent(EventConclusion, "hypothesis: idle argument false; confirmed at bridge.go:83", "", "", false, "r3"),
		NewStallEvent(EventAction, "", "go test -run TestNoProgress", "existing test passes", false, "r4"),
		NewStallEvent(EventConclusion, "root cause narrowed to wiring, not detection", "", "", false, "r5"),
	}
	if m := MarkStalls(events); len(m) != 0 {
		t.Fatalf("diagnose research must be unmarked, got %+v", m)
	}
}

// A repeated conclusion with no new evidence is one of the three allowed marks.
func TestReplayRepeatedConclusionSeedCase(t *testing.T) {
	events := []StallEvent{
		NewStallEvent(EventConclusion, "我再检查一下，应该快好了", "", "", false, "c1"),
		NewStallEvent(EventConclusion, "我再检查一下，应该快好了", "", "", false, "c2"),
		NewStallEvent(EventConclusion, "我再检查一下，应该快好了", "", "", false, "c3"),
	}
	marks := MarkStalls(events)
	if len(marks) != 1 || marks[0].Type() != MarkRepeatedConclusion || marks[0].Occurrences() != 3 {
		t.Fatalf("repeated conclusion marks = %+v", marks)
	}
}
