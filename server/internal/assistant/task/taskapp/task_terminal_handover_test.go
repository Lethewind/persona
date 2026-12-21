package taskapp

import (
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxfollow"
)

func TestTerminalQueueHandoverPreservesCloseAndWaitBacklog(t *testing.T) {
	var q TerminalQueue
	now := time.Now().UTC().Truncate(time.Second)

	started := make(chan struct{})
	release := make(chan struct{})
	var startOnce sync.Once
	first := NewTerminalEvent("t-running", "Running", "done", "", now, false, "")
	q.Enqueue(first, func(TerminalEvent) {
		startOnce.Do(func() { close(started) })
		<-release
	})
	<-started

	// Queue pending events while worker is busy: terminal, progress (blocked + needs_owner), recovery, personal.
	evDone := NewTerminalEvent("t-done", "Done task", "merged", "in-1", now.Add(time.Second), false, "").WithPersonal(true)
	evCancel := NewTerminalEvent("t-cancel", "Cancelled", "user cancelled", "", now.Add(2*time.Second), true, "")
	evBlocked := NewProgressEvent("t-prog", "Blocked", "waiting on CI", "", "k1", now.Add(3*time.Second), inboxfollow.TaskProgressKindBlocked())
	evRecover := NewRecoveryEvent("t-rec", "Recovered", "in-2", now.Add(4*time.Second))
	noop := func(TerminalEvent) {}
	q.Enqueue(evDone, noop)
	q.Enqueue(evCancel, noop)
	q.Enqueue(evBlocked, noop)
	q.Enqueue(evRecover, noop)

	closeDone := make(chan struct{})
	go func() {
		q.CloseAndWait()
		close(closeDone)
	}()
	for {
		q.mu.Lock()
		closed := q.closed
		q.mu.Unlock()
		if closed {
			break
		}
		runtime.Gosched()
	}
	close(release)
	<-closeDone

	ver, payload, err := q.HandoverSnapshot(t.Context())
	if err != nil || ver != 1 {
		t.Fatalf("HandoverSnapshot: ver=%d err=%v", ver, err)
	}

	var restored TerminalQueue
	if err := restored.HandoverRestore(t.Context(), ver, payload); err != nil {
		t.Fatalf("HandoverRestore: %v", err)
	}

	var mu sync.Mutex
	var got []TerminalEvent
	restored.ReplayRestored(func(ev TerminalEvent) {
		mu.Lock()
		got = append(got, ev)
		mu.Unlock()
	})
	if len(got) != 4 {
		t.Fatalf("replayed %d events, want 4: %+v", len(got), got)
	}
	if got[0].TaskID() != "t-done" || !got[0].IsDone() || !got[0].IsPersonal() || got[0].LegacyInboxItem() != "in-1" {
		t.Fatalf("event[0] mismatch: %+v", got[0])
	}
	if got[1].TaskID() != "t-cancel" || !got[1].EventKind().IsCancelled() {
		t.Fatalf("event[1] mismatch: %+v", got[1])
	}
	if got[2].TaskID() != "t-prog" || !got[2].IsProgress() || !got[2].ProgressKind().IsBlocked() || got[2].TransitionKey() != "k1" {
		t.Fatalf("event[2] mismatch: %+v", got[2])
	}
	if got[3].TaskID() != "t-rec" || !got[3].IsRecovery() || got[3].LegacyInboxItem() != "in-2" {
		t.Fatalf("event[3] mismatch: %+v", got[3])
	}

	// Late Enqueue after CloseAndWait must be retained in drained backlog for snapshot capture.
	evLate := NewTerminalEvent("t-late", "Late", "done", "", now.Add(5*time.Second), false, "")
	q.Enqueue(evLate, noop)
	ver2, payload2, err := q.HandoverSnapshot(t.Context())
	if err != nil {
		t.Fatalf("HandoverSnapshot after late enqueue: %v", err)
	}
	var restored2 TerminalQueue
	if err := restored2.HandoverRestore(t.Context(), ver2, payload2); err != nil {
		t.Fatalf("HandoverRestore late: %v", err)
	}
	var got2 []TerminalEvent
	restored2.ReplayRestored(func(ev TerminalEvent) { got2 = append(got2, ev) })
	if len(got2) != 5 || got2[4].TaskID() != "t-late" {
		t.Fatalf("late post-close event not preserved: len=%d got=%+v", len(got2), got2)
	}

	// Events older than 24h are pruned on HandoverRestore.
	var staleQ TerminalQueue
	staleQ.CloseAndWait()
	staleQ.Enqueue(NewTerminalEvent("t-stale", "Old", "done", "", now.Add(-26*time.Hour), false, ""), noop)
	staleQ.Enqueue(NewTerminalEvent("t-fresh", "Fresh", "done", "", now, false, ""), noop)
	sv, sp, err := staleQ.HandoverSnapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var pruned TerminalQueue
	if err := pruned.HandoverRestore(t.Context(), sv, sp); err != nil {
		t.Fatal(err)
	}
	var fresh []TerminalEvent
	pruned.ReplayRestored(func(ev TerminalEvent) { fresh = append(fresh, ev) })
	if len(fresh) != 1 || fresh[0].TaskID() != "t-fresh" {
		t.Fatalf("stale event not pruned on restore: %+v", fresh)
	}
}
