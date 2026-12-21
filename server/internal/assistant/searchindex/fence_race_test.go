package searchindex

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// blockingPutStore blocks inside PutSearchPage, which applyPageChunks calls while holding the deletion fence, so a
// test can hold a cross-session batch write's read fence open deterministically.
type blockingPutStore struct {
	*memIndexStore
	entered chan string
	release chan struct{}
}

func (s *blockingPutStore) PutSearchPage(ctx context.Context, machine, session, history string, afterSeq int, prefixHash string, items []db.SearchItemRow) error {
	s.entered <- session
	select {
	case <-s.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	return s.memIndexStore.PutSearchPage(ctx, machine, session, history, afterSeq, prefixHash, items)
}

// TestCrossSessionBatchWritesFenceOutDeletion pins the red line behind the global barrier: two batch writes to
// DIFFERENT conversations hold the read side concurrently, and a deletion's exclusive lock cannot interleave until
// both leave. Per-conversation locking could not provide this; the fence is one global RWMutex.
func TestCrossSessionBatchWritesFenceOutDeletion(t *testing.T) {
	c, h, _, _ := indexRig(t, "alpha", "beta")
	st := &blockingPutStore{memIndexStore: newMemIndexStore(), entered: make(chan string, 2), release: make(chan struct{})}
	// Initialize the in-memory prefix/cursor maps the chunk write updates.
	c.SetIndexCursor("server", "alpha", IndexCursorAt("h", 0))
	c.SetIndexCursor("server", "beta", IndexCursorAt("h", 0))

	page := func(id string) searchPage {
		return searchPage{Items: []proto.Item{{ID: id + "-1", Seq: 1}}, MoreAfter: false}
	}
	done := make(chan error, 2)
	go func() {
		_, _, err := c.applyPageChunks(context.Background(), st, proto.Session{MachineID: "server", SessionID: "alpha"},
			searchCursor{history: "h"}, page("alpha"), false, false)
		done <- err
	}()
	go func() {
		_, _, err := c.applyPageChunks(context.Background(), st, proto.Session{MachineID: "server", SessionID: "beta"},
			searchCursor{history: "h"}, page("beta"), false, false)
		done <- err
	}()

	for want := 2; want > 0; want-- {
		select {
		case <-st.entered: // both cross-session writes are inside the fenced DB write
		case <-time.After(10 * time.Second):
			t.Fatal("batch write did not reach its fenced page write")
		}
	}
	// The exclusive (deletion) side is unavailable while either read fence is held.
	if h.fence.TryLock() {
		h.fence.Unlock()
		close(st.release)
		t.Fatal("a deletion acquired the exclusive fence while cross-session batch writes were in flight")
	}
	// Readers never block each other: the second session already entered above, proving concurrency.
	close(st.release)
	for i := 0; i < 2; i++ {
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("batch chunk write: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("batch write did not finish after release")
		}
	}
	if !h.fence.TryLock() {
		t.Fatal("the fence stayed held after both batch writes returned")
	}
	h.fence.Unlock()
}

// blockingAvailHost blocks ConversationAvailable, which the rebuild reload calls while holding the deletion fence.
type blockingAvailHost struct {
	*testHost
	entered chan struct{}
	release chan struct{}
}

func (h *blockingAvailHost) ConversationAvailable(ctx context.Context, machine, id string) error {
	h.entered <- struct{}{}
	select {
	case <-h.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	return nil
}

// TestRebuildFenceOutDeletion holds the online-rebuild reset's fence open and proves a deletion cannot take the
// exclusive side until the rebuild's fenced reload section finishes.
func TestRebuildFenceOutDeletion(t *testing.T) {
	st := newMemIndexStore()
	st.RequestResetAt(time.Now())
	st.stageCur[searchKey{machine: "server", session: "rebuilt"}] = db.SearchCursorRow{
		MachineID: "server", SessionID: "rebuilt", History: "h",
	}
	h := &blockingAvailHost{testHost: newTestHost(t, proto.Session{MachineID: "server", SessionID: "rebuilt", Assistant: true}),
		entered: make(chan struct{}, 1), release: make(chan struct{})}
	c := New(h)

	done := make(chan bool, 1)
	go func() { done <- c.searchLoadIncremental(context.Background(), st, st, 1, false) }()
	select {
	case <-h.entered: // rebuild is inside the fenced availability reload
	case <-time.After(10 * time.Second):
		t.Fatal("rebuild did not reach its fenced reload")
	}
	if h.fence.TryLock() {
		h.fence.Unlock()
		close(h.release)
		t.Fatal("a deletion acquired the exclusive fence while the rebuild reload was in flight")
	}
	close(h.release)
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("searchLoadIncremental returned false")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("rebuild did not finish after release")
	}
	if !h.fence.TryLock() {
		t.Fatal("the fence stayed held after rebuild finished")
	}
	h.fence.Unlock()
}
