package reworkescalation

import "testing"

func TestPromiseLedgerRepeatsWithoutDelivery(t *testing.T) {
	l := NewPromiseLedger()
	l.Observe("明天补上单测", "e1", false)
	l.Observe("明天补上单测", "e2", false)
	marks := l.Mark()
	if len(marks) != 1 || marks[0].Type() != MarkRepeatedPromiseUnfulfilled || marks[0].Occurrences() != 2 {
		t.Fatalf("marks=%+v", marks)
	}
	// Delivery evidence clears the cluster.
	l.ClearDelivery("明天补上单测")
	if m := l.Mark(); len(m) != 0 {
		t.Fatalf("delivered promise must not mark: %+v", m)
	}
}

// The real 2026-12-16 Seed cases showed repeated "before starting, one last check"
// sentences, but each round carried a NEW investigation object and new command
// fingerprints (main: 39 distinct command fingerprints / 51 uses in 19 active
// minutes; ext: 23/34 in 15 minutes). The marker must treat these as effective
// work candidates, not repeated promises or conclusions.
func TestRepeatedCheckingWithNewEvidenceIsNotMarked(t *testing.T) {
	// Distinct conclusions/findings -> no repeated-conclusion cluster.
	conclusions := []StallEvent{
		NewStallEvent(EventConclusion, "调查已基本到位，再找 TUI 案例并确认只读接口", "", "", false, "c1"),
		NewStallEvent(EventConclusion, "调查基本充分，再确认评审检查项结构", "", "", false, "c2"),
		NewStallEvent(EventConclusion, "实验证实动态帧使 calls=0，先验证进展反例", "", "", false, "c3"),
		NewStallEvent(EventConclusion, "核心断点已证实，继续核查 domain 守卫基线", "", "", false, "c4"),
	}
	if m := MarkStalls(conclusions); len(m) != 0 {
		t.Fatalf("distinct evolving conclusions marked: %+v", m)
	}
	// Different commands/results -> not same-action-same-result.
	actions := []StallEvent{
		NewStallEvent(EventAction, "", "grep activity bridge", "found hardcoded false arg", false, "a1"),
		NewStallEvent(EventAction, "", "sed supervise_progress.go", "read Check eligibility", false, "a2"),
		NewStallEvent(EventAction, "", "go test -run TestNoProgress", "existing test passes", false, "a3"),
	}
	if m := MarkStalls(actions); len(m) != 0 {
		t.Fatalf("distinct investigation actions marked: %+v", m)
	}
}
