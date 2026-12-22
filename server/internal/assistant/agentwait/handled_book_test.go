package agentwait

import (
	"testing"
	"time"
)

func TestHandledBookMarkRetractedAndHandoverRestoreKeepNewerTimestamp(t *testing.T) {
	t0 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	ttl := 30 * time.Minute

	// Old snapshot recorded retraction at t0.
	var oldBook HandledBook
	oldBook.MarkRetracted("sup-1", "wake-1", t0)
	snap, err := oldBook.HandoverSnapshot(t0.Add(5*time.Minute), ttl, 64)
	if err != nil {
		t.Fatalf("HandoverSnapshot: %v", err)
	}

	// Live book recorded a newer retraction for the same key at t0+25m.
	var live HandledBook
	live.MarkRetracted("sup-1", "wake-1", t0.Add(25*time.Minute))

	// Direct out-of-order MarkRetracted with an older timestamp must not regress the timestamp.
	live.MarkRetracted("sup-1", "wake-1", t0)
	// Restore old snapshot at t0+35m (past t0+ttl, within t0+25m+ttl): live retraction must survive Prune.
	if err := live.HandoverRestore(snap, t0.Add(35*time.Minute), ttl); err != nil {
		t.Fatalf("HandoverRestore: %v", err)
	}
	if !live.IsRetracted("sup-1", "wake-1") {
		t.Fatal("HandoverRestore with older retraction snapshot overwrote newer live timestamp and pruned active retraction")
	}
}

func TestHandledBookRetargetTodoPreservesSelfAndZeroTimestamp(t *testing.T) {
	var b HandledBook
	b.RecordTodoHandled("sup-1", "todo-1", time.Time{})
	if !b.IsTodoHandled("sup-1", "todo-1", time.Time{}) {
		t.Fatal("expected zero-timestamp todo handled entry to be recorded")
	}

	// Retargeting a todo onto the same supervisor must be a no-op and must not delete the entry.
	b.RetargetTodo("sup-1", "sup-1", "todo-1")
	if !b.IsTodoHandled("sup-1", "todo-1", time.Time{}) {
		t.Fatal("RetargetTodo with identical oldSup and newSup dropped zero-timestamp entry")
	}

	// Retargeting a zero-timestamp entry to a new supervisor with no prior entry must move it.
	b.RetargetTodo("sup-1", "sup-2", "todo-1")
	if !b.IsTodoHandled("sup-2", "todo-1", time.Time{}) {
		t.Fatal("RetargetTodo to new supervisor dropped zero-timestamp entry")
	}
	if b.IsTodoHandled("sup-1", "todo-1", time.Time{}) {
		t.Fatal("RetargetTodo left old supervisor entry behind")
	}
}
