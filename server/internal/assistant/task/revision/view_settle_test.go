package revision

import (
	"bytes"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// CommitSeenAt during a Settle window marks the cached fingerprints fresh for that exact moves counter
// so conditional 304 checks take the fast path while still invalidating on any subsequent MarkMachine.
func TestViewCommitSeenAtFreshDuringSettleAndInvalidatesOnNextMove(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	v, h := newTestView(now)
	book := &Book{}

	fp1 := [32]byte{0x22}
	fp2 := [32]byte{0x11}
	fp3 := [32]byte{0x33}
	listed1 := map[string]ListedClass{
		"a": NewListedClass(projection.ClassOf(assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseWorking}), fp1, time.Time{}),
		"b": NewListedClass(projection.ClassOf(assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseDone}), fp2, time.Time{}),
	}
	v.CommitSeen(h, book, v.Gen(), book.Writes(), listed1, nil, nil, false, false, false)

	// 1. Run transitions on machine "mac", arming Settle (v.machines non-empty, moves advances).
	v.MarkMachine(h, "mac")
	moves1 := v.Moves()

	// Before a fresh build commits at moves1, conditional 304 (moves=0) must report stale=true.
	if _, _, stale := v.TaskFingerprints(book, 0); !stale {
		t.Fatal("before fresh build commits at moves1, TaskFingerprints(0) must be stale")
	}

	// 2. Fresh whole-list build commits with seenMoves = moves1 while Settle is still pending.
	listed2 := map[string]ListedClass{
		"a": NewListedClass(projection.ClassOf(assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseNeedsYou}), fp3, time.Time{}),
		"b": NewListedClass(projection.ClassOf(assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseDone}), fp2, time.Time{}),
	}
	v.CommitSeenAt(h, book, v.Gen(), book.Writes(), moves1, listed2, nil, nil, false, false, false)

	// Conditional 304 check (moves=0) must now hit the fresh cached sorted fingerprints with stale=false.
	fps, _, stale := v.TaskFingerprints(book, 0)
	if stale {
		t.Fatal("after CommitSeenAt(moves1), TaskFingerprints(0) must not be stale during Settle")
	}
	if len(fps) != 2 || bytes.Compare(fps[0][:], fps[1][:]) >= 0 || fps[0] != fp2 || fps[1] != fp3 {
		t.Fatalf("unexpected sorted fingerprints = %x, want [%x, %x]", fps, fp2, fp3)
	}

	// 3. A second run transition advances moves -> conditional 304 (moves=0) must immediately become stale again.
	v.MarkMachine(h, "mac")
	moves2 := v.Moves()
	if moves2 == moves1 {
		t.Fatalf("second MarkMachine did not advance moves (%d)", moves2)
	}
	if _, _, stale := v.TaskFingerprints(book, 0); !stale {
		t.Fatal("after second MarkMachine advancing moves, TaskFingerprints(0) must be stale")
	}

	// 4. An out-of-order CommitSeenAt carrying the older moves1 must NOT mark moves2 as fresh.
	v.CommitSeenAt(h, book, v.Gen(), book.Writes(), moves1, listed1, nil, nil, false, false, false)
	if _, _, stale := v.TaskFingerprints(book, 0); !stale {
		t.Fatal("out-of-order CommitSeenAt(moves1) must not mark newer moves2 as fresh")
	}
}
