package reworkescalation

import "testing"

// Parallel tool calls inside one assistant message are one round. Two identical
// Bash invocations emitted in the same message (the real 2026-12-16 Seed cases
// showed every earlier "repeat" candidate was such a parallel duplicate) must not
// count as a cross-round repeat.
func TestMarkStallsDedupesParallelCallsInOneRound(t *testing.T) {
	ev := []StallEvent{
		NewStallEvent(EventAction, "", "grep baseline", "two matches", false, "t1").WithRound("msg-1"),
		NewStallEvent(EventAction, "", "grep baseline", "two matches", false, "t2").WithRound("msg-1"), // parallel twin
	}
	if m := MarkStalls(ev); len(m) != 0 {
		t.Fatalf("parallel twins in one round must not mark: %+v", m)
	}
}

// The same action with the same result in two distinct rounds is a real
// same-action-same-result candidate even if each round also emits a twin.
func TestMarkStallsCountsDistinctRounds(t *testing.T) {
	ev := []StallEvent{
		NewStallEvent(EventAction, "", "grep baseline", "two matches", false, "t1").WithRound("msg-1"),
		NewStallEvent(EventAction, "", "grep baseline", "two matches", false, "t1b").WithRound("msg-1"),
		NewStallEvent(EventAction, "", "grep baseline", "two matches", false, "t2").WithRound("msg-2"),
	}
	m := MarkStalls(ev)
	if len(m) != 1 || m[0].Type() != MarkSameActionSameResult || m[0].Occurrences() != 2 {
		t.Fatalf("cross-round cluster = %+v, want one mark with 2 rounds", m)
	}
}

// Without a round id the marker keeps event-level counting for callers that feed a
// already de-duplicated event stream; the hub adapter is expected to supply round ids.
func TestMarkStallsEventLevelWhenNoRound(t *testing.T) {
	ev := []StallEvent{
		NewStallEvent(EventConclusion, "same conclusion", "", "", false, "e1"),
		NewStallEvent(EventConclusion, "same conclusion", "", "", false, "e2"),
	}
	if m := MarkStalls(ev); len(m) != 1 || m[0].Occurrences() != 2 {
		t.Fatalf("event-level marks = %+v", m)
	}
}

// Missing/empty results stay unknown and never produce a same-result mark, even
// across rounds with identical action fingerprints.
func TestMarkStallsMissingResultIsUnknown(t *testing.T) {
	ev := []StallEvent{
		NewStallEvent(EventAction, "", "deploy", "", false, "e1").WithRound("r1"),
		NewStallEvent(EventAction, "", "deploy", "", false, "e2").WithRound("r2"),
	}
	if m := MarkStalls(ev); len(m) != 0 {
		t.Fatalf("empty results must not mark: %+v", m)
	}
}
