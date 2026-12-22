//go:build !node_shard || node_codex

package node

import (
	"reflect"
	"sync/atomic"
	"testing"
	"time"
)

func activeCodexQueueRefreshDone(n *Node, threadID string) <-chan struct{} {
	return n.codexQueues.ActiveRefreshDone(threadID)
}

func waitCodexQueueRefreshDone(t *testing.T, done <-chan struct{}) {
	t.Helper()
	if done == nil {
		return
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for codex queue refresh goroutine to exit")
	}
}

func TestCodexQueueAppendDropsExpiredEntries(t *testing.T) {
	n := remoteTestNode(t)
	n.codexQueues.Remember("thread-expired", []string{"stale-expired"}, time.Now().Add(-codexQueueCacheTTL-time.Second))

	n.appendCodexQueueText("thread-expired", "fresh-new")
	want := []string{"fresh-new"}
	if got := n.codexQueuedTexts("thread-expired"); !reflect.DeepEqual(got, want) {
		t.Fatalf("appendCodexQueueText resurrected expired entries: got %v, want %v", got, want)
	}
}

func TestCodexQueueRefreshCoalescesBurstAndRepollsOnce(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f, c := connectRemoteFixture(t, n, home, "one", remoteRaw)

	started1 := make(chan struct{})
	release1 := make(chan struct{})
	var calls atomic.Int32
	var staleVisibleDuringRepoll atomic.Bool

	f.mu.Lock()
	f.response = func(method string, _ map[string]any) (any, bool) {
		if method != "thread/queue/list" {
			return nil, false
		}
		nCall := calls.Add(1)
		if nCall == 1 {
			close(started1)
			<-release1
			return map[string]any{"data": []any{queuedEntryFixture("q1", "stale-v1")}}, true
		}
		if nCall == 2 && len(n.codexQueuedTexts(remoteRaw)) > 0 {
			staleVisibleDuringRepoll.Store(true)
		}
		return map[string]any{"data": []any{queuedEntryFixture("q2", "fresh-v2")}}, true
	}
	f.mu.Unlock()

	n.refreshCodexQueueFromWire(c, remoteRaw)
	<-started1
	done := activeCodexQueueRefreshDone(n, remoteRaw)
	if done == nil {
		t.Fatal("expected active refresh state while list RPC is in flight")
	}

	// Burst of refresh triggers while call #1 is in flight must coalesce into a single repoll.
	n.refreshCodexQueueFromWire(c, remoteRaw)
	n.refreshCodexQueueFromWire(c, remoteRaw)
	n.refreshCodexQueueFromWire(c, remoteRaw)

	close(release1)
	waitCodexQueueRefreshDone(t, done)

	if staleVisibleDuringRepoll.Load() {
		t.Fatal("invalidated pre-repoll snapshot must not be committed before repoll finishes")
	}
	want := []string{"fresh-v2"}
	if got := n.codexQueuedTexts(remoteRaw); !reflect.DeepEqual(got, want) {
		t.Fatalf("queue projection = %v, want %v", got, want)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("expected 1 initial + 1 coalesced repoll list RPC, got %d", got)
	}
	if activeCodexQueueRefreshDone(n, remoteRaw) != nil {
		t.Fatal("refreshing entry must be cleared after completion")
	}
}

func TestCodexQueueRefreshDoesNotOverwriteNewerLocalWrite(t *testing.T) {
	t.Run("rememberCodexQueueTexts", func(t *testing.T) {
		n := remoteTestNode(t)
		home := t.TempDir()
		f, c := connectRemoteFixture(t, n, home, "one", remoteRaw)

		started := make(chan struct{})
		release := make(chan struct{})
		f.mu.Lock()
		f.response = func(method string, _ map[string]any) (any, bool) {
			if method != "thread/queue/list" {
				return nil, false
			}
			close(started)
			<-release
			return map[string]any{"data": []any{queuedEntryFixture("q1", "stale-from-wire")}}, true
		}
		f.mu.Unlock()

		n.refreshCodexQueueFromWire(c, remoteRaw)
		<-started
		done := activeCodexQueueRefreshDone(n, remoteRaw)

		// Synchronous clear (as in sendCodexQueuedNow) must not be overwritten by the older refresh.
		n.rememberCodexQueueTexts(remoteRaw, nil)
		close(release)
		waitCodexQueueRefreshDone(t, done)

		if got := n.codexQueuedTexts(remoteRaw); len(got) != 0 {
			t.Fatalf("stale wire refresh resurrected cleared queue: got %v, want empty", got)
		}
	})

	t.Run("appendCodexQueueText", func(t *testing.T) {
		n := remoteTestNode(t)
		home := t.TempDir()
		f, c := connectRemoteFixture(t, n, home, "one", remoteRaw)

		started := make(chan struct{})
		release := make(chan struct{})
		f.mu.Lock()
		f.response = func(method string, _ map[string]any) (any, bool) {
			if method != "thread/queue/list" {
				return nil, false
			}
			close(started)
			<-release
			return map[string]any{"data": []any{}}, true
		}
		f.mu.Unlock()

		n.refreshCodexQueueFromWire(c, remoteRaw)
		<-started
		done := activeCodexQueueRefreshDone(n, remoteRaw)

		// Newly appended follow-up must not be wiped by an older empty snapshot.
		n.appendCodexQueueText(remoteRaw, "just-queued")
		close(release)
		waitCodexQueueRefreshDone(t, done)

		want := []string{"just-queued"}
		if got := n.codexQueuedTexts(remoteRaw); !reflect.DeepEqual(got, want) {
			t.Fatalf("stale wire refresh overwrote appended item: got %v, want %v", got, want)
		}
	})
}

func TestCodexQueueRefreshRepollsAfterErrorWhenInvalidated(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f, c := connectRemoteFixture(t, n, home, "one", remoteRaw)

	started1 := make(chan struct{})
	release1 := make(chan struct{})
	var calls atomic.Int32

	f.mu.Lock()
	f.response = func(method string, _ map[string]any) (any, bool) {
		if method != "thread/queue/list" {
			return nil, false
		}
		if calls.Add(1) == 1 {
			close(started1)
			<-release1
			return &codexError{Code: -32000, Message: "transient failure"}, true
		}
		return map[string]any{"data": []any{queuedEntryFixture("q2", "recovered")}}, true
	}
	f.mu.Unlock()

	n.refreshCodexQueueFromWire(c, remoteRaw)
	<-started1
	done := activeCodexQueueRefreshDone(n, remoteRaw)

	n.refreshCodexQueueFromWire(c, remoteRaw)
	close(release1)
	waitCodexQueueRefreshDone(t, done)

	want := []string{"recovered"}
	if got := n.codexQueuedTexts(remoteRaw); !reflect.DeepEqual(got, want) {
		t.Fatalf("repoll after transient error failed: got %v, want %v", got, want)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("expected 2 list RPCs (failed + repoll), got %d", got)
	}
}

func TestCodexQueueRefreshCancelsWhenRemoteCloses(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f, c := connectRemoteFixture(t, n, home, "one", remoteRaw)

	started := make(chan struct{})
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })

	f.mu.Lock()
	f.response = func(method string, _ map[string]any) (any, bool) {
		if method != "thread/queue/list" {
			return nil, false
		}
		close(started)
		<-release
		return map[string]any{"data": []any{}}, true
	}
	f.mu.Unlock()

	n.refreshCodexQueueFromWire(c, remoteRaw)
	<-started
	done := activeCodexQueueRefreshDone(n, remoteRaw)

	// Closing the remote cancels c.ctx; the refresh must exit immediately rather than waiting 8s.
	c.close()
	waitCodexQueueRefreshDone(t, done)
	if activeCodexQueueRefreshDone(n, remoteRaw) != nil {
		t.Fatal("refreshing entry must be cleared after cancellation")
	}
}
