package reworkescalation

import "testing"

// Desensitized replay shape distilled from the two real 2026-12-16 Seed sessions
// under the corrected round-based accounting. The earlier analysis mistook parallel
// twin tool calls inside one assistant message for cross-round repeats. In the real
// suspect windows every duplicate skeleton was a same-message parallel pair and every
// cross-round revisit of a target file used different business parameters/results, so
// the strict marker produced zero hits. These fixtures preserve that structure.

// seedReplayMain reproduces main: same-round parallel twins plus cross-round reads of
// the same target with different keywords/ranges (effective investigation).
func seedReplayMain() []StallEvent {
	return []StallEvent{
		NewStallEvent(EventConclusion, "调查已基本到位，再找案例并确认只读接口", "", "", false, "c1").WithRound("m1"),
		// Parallel twins in one round (two identical Bash calls in the same message).
		NewStallEvent(EventAction, "", "grep activity bridge", "hardcoded false argument", false, "a1").WithRound("m2"),
		NewStallEvent(EventAction, "", "grep activity bridge", "hardcoded false argument", false, "a1t").WithRound("m2"),
		// Cross-round same target, different business parameter and result.
		NewStallEvent(EventAction, "", "sed domain_test.go range 1", "count rule A", false, "a2").WithRound("m3"),
		NewStallEvent(EventAction, "", "sed domain_test.go range 2", "count rule B", false, "a3").WithRound("m4"),
		NewStallEvent(EventConclusion, "实验证实动态帧使计数为零，先验证进展反例", "", "", false, "c2").WithRound("m5"),
		NewStallEvent(EventAction, "", "grep domain baseline", "two matching lines", false, "a4").WithRound("m6"),
		NewStallEvent(EventAction, "", "go test targeted case", "pass", false, "a5").WithRound("m7"),
		NewStallEvent(EventConclusion, "核心断点已证实，继续核查守卫基线", "", "", false, "c3").WithRound("m8"),
	}
}

// seedReplayExtension reproduces ext: ten parallel pairs, no cross-round identical
// action/result cluster.
func seedReplayExtension() []StallEvent {
	return []StallEvent{
		NewStallEvent(EventAction, "", "grep manifest schema", "author schema fields", false, "b1").WithRound("e1"),
		NewStallEvent(EventAction, "", "grep manifest schema", "author schema fields", false, "b1t").WithRound("e1"),
		NewStallEvent(EventAction, "", "read tool handler", "single JSON text", false, "b2").WithRound("e2"),
		NewStallEvent(EventConclusion, "接口裁决明确，动手前再核实门禁", "", "", false, "d1").WithRound("e3"),
		NewStallEvent(EventAction, "", "ls assets", "icon files present", false, "b3").WithRound("e4"),
		NewStallEvent(EventAction, "", "ls assets", "icon files present", false, "b3t").WithRound("e4"),
		// Same target later with a different parameter.
		NewStallEvent(EventAction, "", "cat rpc.go handler", "Handler/Method symbols", false, "b4").WithRound("e5"),
	}
}

// The corrected real-session replay must yield zero automatic marks: parallel twins
// collapse to one round and cross-round revisits changed parameters/results.
func TestSeedReplayRealStructureHasZeroMarks(t *testing.T) {
	for name, events := range map[string][]StallEvent{"main": seedReplayMain(), "ext": seedReplayExtension()} {
		marks := MarkStalls(events)
		if len(marks) != 0 {
			t.Fatalf("%s: corrected round-based replay must not mark, got %+v", name, marks)
		}
	}
}

// A genuine tight loop across distinct rounds (same action, identical non-empty
// result, no new evidence) is exactly the candidate the observation marker reports.
func TestSeedReplayTightLoopAcrossRoundsMarks(t *testing.T) {
	events := []StallEvent{
		NewStallEvent(EventAction, "", "status poll", "still running", false, "1").WithRound("r1"),
		NewStallEvent(EventAction, "", "status poll", "still running", false, "2").WithRound("r2"),
		NewStallEvent(EventAction, "", "status poll", "still running", false, "3").WithRound("r3"),
	}
	marks := MarkStalls(events)
	if len(marks) != 1 || marks[0].Type() != MarkSameActionSameResult || marks[0].Occurrences() != 3 {
		t.Fatalf("tight loop marks=%+v", marks)
	}
}

// Same target across rounds but changed business parameters/results is effective
// investigation and must not mark even though the file is revisited.
func TestSeedReplaySameTargetDifferentParametersNotMarked(t *testing.T) {
	events := []StallEvent{
		NewStallEvent(EventAction, "", "grep baseline keyword A", "line A", false, "1").WithRound("r1"),
		NewStallEvent(EventAction, "", "grep baseline keyword B", "line B", false, "2").WithRound("r2"),
		NewStallEvent(EventAction, "", "sed baseline range 10-20", "different block", false, "3").WithRound("r3"),
	}
	if m := MarkStalls(events); len(m) != 0 {
		t.Fatalf("changed probes must not mark: %+v", m)
	}
}
