package donealert

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestTurnsAndStopSigsHandoverRoundTrip(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	src := NewTurns()
	src.Working("m1/s1", now.Add(-10*time.Minute))
	src.SawBackground("m1/s1", now.Add(-9*time.Minute))
	gen := src.Ended("m1/s1", now.Add(-2*time.Minute), true)
	src.Working("m1/stale", now.Add(-48*time.Hour))

	raw, err := src.HandoverSnapshot(now)
	if err != nil {
		t.Fatalf("Turns.HandoverSnapshot: %v", err)
	}
	dst := NewTurns()
	if err := dst.HandoverRestore(raw, now); err != nil {
		t.Fatalf("Turns.HandoverRestore: %v", err)
	}
	if !dst.StartOf("m1/s1").Equal(now.Add(-10 * time.Minute)) {
		t.Fatalf("StartOf(m1/s1) = %v", dst.StartOf("m1/s1"))
	}
	if endedAt, ok := dst.EndedAt("m1/s1"); !ok || !endedAt.Equal(now.Add(-2*time.Minute)) {
		t.Fatalf("EndedAt(m1/s1) = (%v, %v)", endedAt, ok)
	}
	if !dst.StartOf("m1/stale").IsZero() {
		t.Fatalf("expected stale turn pruned, got %v", dst.StartOf("m1/stale"))
	}
	if _, ok := dst.Drop("m1/s1", gen); !ok {
		t.Fatalf("expected restored gen %d to match Drop", gen)
	}

	var sigs StopSigs
	sigs.NoteHook("m1", "s1", "Stop", "sig-abc")
	if sigs.StopDuplicate("m1", "s1") {
		t.Fatal("first StopDuplicate should not be duplicate")
	}
	sigs.NoteHook("m1", "s2", "Stop", "sig-unpushed")
	sigsRaw, err := sigs.HandoverSnapshot()
	if err != nil {
		t.Fatalf("StopSigs.HandoverSnapshot: %v", err)
	}
	var restored StopSigs
	if err := restored.HandoverRestore(sigsRaw); err != nil {
		t.Fatalf("StopSigs.HandoverRestore: %v", err)
	}
	if !restored.StopDuplicate("m1", "s1") {
		t.Fatal("expected restored pushed signature to deduplicate repeat stop")
	}
	if restored.FinishedDuplicate("m1", proto.Session{SessionID: "s2"}) {
		t.Fatal("first push for s2 should succeed")
	}
	if !restored.FinishedDuplicate("m1", proto.Session{SessionID: "s2"}) {
		t.Fatal("second push for s2 should deduplicate")
	}
}
