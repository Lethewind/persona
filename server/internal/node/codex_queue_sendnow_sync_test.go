//go:build !node_shard || node_codex

package node

import (
	"github.com/nwverse/persona/server/internal/node/transcriptindex"

	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/codexapptest"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeCodexQueue is the native queue of a thread that works on "review-turn", as its app-server "one" serves it.
type fakeCodexQueue struct {
	*remoteFixture
	id string // the session
	codexapptest.RemoteQueue
}

func workingCodexQueue(t *testing.T, entries ...map[string]any) (*Node, *fakeCodexQueue) {
	t.Helper()
	n := remoteTestNode(t)
	home := t.TempDir()
	f, _ := connectRemoteFixture(t, n, home, "one", remoteRaw)
	q := &fakeCodexQueue{remoteFixture: f, id: n.registerCodex(home, remoteRaw, "")}
	q.SeedInputs(entries...)
	if err := n.send(t.Context(), q.id, "seed", nil, sendOpts{}); err != nil {
		t.Fatal(err)
	}
	changeThread(n.codices.remotes["one"], func(t *remoteThread) { t.status, t.turn = proto.StatusWorking, "review-turn" })
	f.mu.Lock()
	f.response = q.Answer
	f.mu.Unlock()
	return n, q
}

// staleRow leaves queued in the last session list, as a list from before the queue changed.
func (q *fakeCodexQueue) staleRow(n *Node, queued ...string) {
	n.codices.mu.Lock()
	defer n.codices.mu.Unlock()
	if n.codices.lastRows == nil {
		n.codices.lastRows = map[string]proto.Session{}
	}
	n.codices.lastRows[q.id] = proto.Session{SessionID: q.id, Queued: queued}
}

func TestCodexSendNowUnderAppServerRouteWithoutPaneAgent(t *testing.T) {
	entry := queuedEntryFixture("q1", "app-server only marker")
	entry["clientUserMessageId"] = "sent-now"
	n, f := workingCodexQueue(t, entry)
	id := f.id
	n.echoes.Expect(transcriptindex.EchoRecord{SessionID: id, ClientMsgID: "sent-now", SentAt: time.Now()})

	// Pure app-server session (no entry in the live rows) must still dispatch send_now directly to sendCodexQueuedNow.
	ctx := withSessionRoute(t.Context(), proto.SessionRouteRef{
		Kind: proto.SessionRouteAppServer, ID: "one",
	})
	if _, err := n.handleMethod(ctx, "session.queue.send_now", []byte(`{"session_id":"`+id+`","expected_queue_revision":"`+terminalRevision("q1")+`"}`)); err != nil {
		t.Fatalf("pure app-server send_now must succeed without a pane agent: %v", err)
	}
	if f.count("turn/steer") != 1 || f.count("thread/queue/delete") != 1 {
		t.Fatalf("want 1 steer and 1 delete, got steer=%d delete=%d", f.count("turn/steer"), f.count("thread/queue/delete"))
	}

	if rec, _ := n.echoes.Record(id, "sent-now"); rec.Consumed.IsZero() {
		t.Fatalf("Send now left no durable mark that the message ran: %+v", rec)
	}

	// A stale leased app_server route must surface route_unavailable rather than send_now_unsupported.
	staleCtx := withSessionRoute(t.Context(), proto.SessionRouteRef{
		Kind: proto.SessionRouteAppServer, ID: "gone",
	})
	_, err := n.handleMethod(staleCtx, "session.queue.send_now", []byte(`{"session_id":"`+id+`","expected_queue_revision":"`+terminalRevision("q1")+`"}`))
	if got := rpcCode(err); got != codeRouteUnavailable {
		t.Fatalf("stale app_server route: want %s, got %q (%v)", codeRouteUnavailable, got, err)
	}
}

func TestCodexSendNowSerializesConcurrentCallsWithInputTurn(t *testing.T) {
	n, f := workingCodexQueue(t, queuedEntryFixture("q1", "only once"))
	id := f.id

	steerEntered := make(chan struct{})
	releaseSteer := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseSteer) }) }
	t.Cleanup(release)
	var enterOnce sync.Once
	f.BeforeSteer = func() {
		enterOnce.Do(func() { close(steerEntered) })
		<-releaseSteer
	}

	err1 := make(chan error, 1)
	go func() {
		err1 <- n.sendCodexQueuedNow(context.WithValue(t.Context(), queueRevisionKey{}, terminalRevision("q1")), id)
	}()

	<-steerEntered

	err2 := make(chan error, 1)
	go func() {
		err2 <- n.sendCodexQueuedNow(context.WithValue(t.Context(), queueRevisionKey{}, terminalRevision("q1")), id)
	}()

	// Wait until the second caller is serialized behind the first caller's inputTurn.
	waitFor(t, "second sendCodexQueuedNow queued on inputTurn", func() bool {
		pending := n.execution().Input().Pending(id)
		return pending >= 2
	})

	if got := f.count("turn/steer"); got != 1 {
		t.Fatalf("concurrent sendCodexQueuedNow bypassed inputTurn serialization: steer=%d", got)
	}

	release()

	e1, e2 := <-err1, <-err2
	if e1 != nil {
		t.Fatalf("first sendCodexQueuedNow failed: %v", e1)
	}
	if rpcCode(e2) != "nothing_queued" {
		t.Fatalf("second concurrent sendCodexQueuedNow must see empty queue (nothing_queued), got %v", e2)
	}
	if steer, del := f.count("turn/steer"), f.count("thread/queue/delete"); steer != 1 || del != 1 {
		t.Fatalf("concurrent send_now must steer and delete once, got steer=%d delete=%d", steer, del)
	}
}

func TestCodexSendNowConsecutiveSendsIgnoreStaleLastCodexRow(t *testing.T) {
	n, f := workingCodexQueue(t, queuedEntryFixture("q1", "first follow-up"), queuedEntryFixture("q2", "second follow-up"))
	id := f.id

	// Stale sessions.list snapshot still holds both items across consecutive Send-now calls.
	f.staleRow(n, "first follow-up", "second follow-up")

	if err := n.sendCodexQueuedNow(context.WithValue(t.Context(), queueRevisionKey{}, terminalRevision("q1", "q2")), id); err != nil {
		t.Fatalf("first sendCodexQueuedNow failed: %v", err)
	}
	if err := n.sendCodexQueuedNow(context.WithValue(t.Context(), queueRevisionKey{}, terminalRevision("q2")), id); err != nil {
		t.Fatalf("second consecutive sendCodexQueuedNow must use fresh queue cache, not stale lastCodexRow: %v", err)
	}

	_, _, _, steers, _ := f.Snapshot()
	var gotSteered []string
	for _, steer := range steers {
		gotSteered = append(gotSteered, inputText(steer))
	}
	if !slices.Equal(gotSteered, []string{"first follow-up", "second follow-up"}) {
		t.Fatalf("steered = %v, want [first follow-up, second follow-up]", gotSteered)
	}
	if got := n.codices.remotes["one"].cachedTexts(id); len(got) != 0 {
		t.Fatalf("expected empty queue projection after both sends, got %v", got)
	}
}

func TestCodexQueueEditUpdatesProjectionCacheSynchronouslyAndUnblocksSendNow(t *testing.T) {
	n, f := workingCodexQueue(t, queuedEntryFixture("q1", "drop me"), queuedEntryFixture("q2", "send me next"))
	id := f.id

	n.codices.remotes["one"].queues.Remember(id, []string{"drop me", "send me next"}, time.Now())
	f.staleRow(n, "drop me", "send me next")

	refreshBlocked := make(chan struct{})
	releaseRefresh := make(chan struct{})
	var blockOnce sync.Once
	f.BeforeList = func() {
		if f.count("thread/queue/delete") > 0 {
			blockOnce.Do(func() {
				close(refreshBlocked)
				<-releaseRefresh
			})
		}
	}

	ctx := withSessionRoute(t.Context(), proto.SessionRouteRef{Kind: proto.SessionRouteAppServer, ID: "one"})
	if _, err := n.editCodexQueue(ctx, id, []int{1}, []string{"drop me", "send me next"}); err != nil {
		t.Fatalf("editCodexQueue delete index 0: %v", err)
	}

	// Even before the background refresh completes, the projected queue cache must drop the deleted item.
	if got := n.codices.remotes["one"].cachedTexts(id); !slices.Equal(got, []string{"send me next"}) {
		close(releaseRefresh)
		t.Fatalf("projected queue cache not updated synchronously after editCodexQueue: got %v, want [send me next]", got)
	}
	<-refreshBlocked
	close(releaseRefresh)
	waitFor(t, "async codex queue refresh done", func() bool {
		return n.codices.remotes["one"].queues.ActiveRefreshDone(id) == nil
	})

	// Immediate Send-now must send the remaining head ("send me next") even though lastCodexRow is stale.
	if err := n.sendCodexQueuedNow(context.WithValue(ctx, queueRevisionKey{}, terminalRevision("q2")), id); err != nil {
		t.Fatalf("sendCodexQueuedNow after editCodexQueue failed: %v", err)
	}
	if got := n.codices.remotes["one"].cachedTexts(id); len(got) != 0 {
		t.Fatalf("expected empty queue after sending remaining item, got %v", got)
	}

	// Deleting the sole queued item must synchronously clear the cache to a fresh empty state.
	f.SeedInputs(queuedEntryFixture("q3", "only item"))
	n.codices.remotes["one"].queues.Remember(id, []string{"only item"}, time.Now())
	if _, err := n.editCodexQueue(ctx, id, []int{}, []string{"only item"}); err != nil {
		t.Fatalf("editCodexQueue delete sole item: %v", err)
	}
	if got := n.codices.remotes["one"].cachedTexts(id); len(got) != 0 {
		t.Fatalf("expected empty queue cache after deleting sole item, got %v", got)
	}
	if cached, fresh := n.codices.remotes["one"].queues.Cached(id, time.Now(), codexQueueCacheTTL); !fresh || len(cached) != 0 {
		t.Fatalf("expected fresh empty cached queue, got cached=%v fresh=%v", cached, fresh)
	}
	waitFor(t, "final async codex queue refresh done", func() bool {
		return n.codices.remotes["one"].queues.ActiveRefreshDone(id) == nil
	})
}

func terminalRevision(ids ...string) string {
	return codexapptest.Revision(remoteRaw, ids...)
}
