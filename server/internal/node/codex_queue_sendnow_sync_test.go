//go:build !node_shard || node_codex

package node

import (
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func waitNodeCond(t *testing.T, label string, cond func() bool) {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(2 * time.Millisecond)
	defer tick.Stop()
	for !cond() {
		select {
		case <-deadline.C:
			t.Fatalf("timed out waiting for %s", label)
		case <-tick.C:
		}
	}
}

func TestCodexSendNowUnderAppServerRouteWithoutPaneAgent(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f, _ := connectRemoteFixture(t, n, home, "one", remoteRaw)
	id := n.registerCodex(home, remoteRaw, "")
	if err := n.send(t.Context(), id, "seed", nil, sendOpts{}); err != nil {
		t.Fatal(err)
	}
	c := n.codices.remotes["one"]
	c.mu.Lock()
	th := c.threads[remoteRaw]
	th.status, th.turn = proto.StatusWorking, "review-turn"
	c.threads[remoteRaw] = th
	c.mu.Unlock()

	deleted := false
	f.mu.Lock()
	f.response = func(method string, _ map[string]any) (any, bool) {
		switch method {
		case "thread/queue/list":
			data := []any{}
			if !deleted {
				data = append(data, queuedEntryFixture("q1", "app-server only marker"))
			}
			return map[string]any{"data": data}, true
		case "thread/queue/delete":
			deleted = true
			return map[string]any{"deleted": true}, true
		case "turn/steer":
			return map[string]any{"turnId": "review-turn"}, true
		}
		return nil, false
	}
	f.mu.Unlock()

	// Pure app-server session (no entry in n.agents) must still dispatch send_now directly to sendCodexQueuedNow.
	ctx := withSessionRoute(t.Context(), proto.SessionRouteRef{
		Kind: proto.SessionRouteAppServer, ID: "one",
	})
	if _, err := n.handleMethod(ctx, "session.queue.send_now", []byte(`{"session_id":"`+id+`"}`)); err != nil {
		t.Fatalf("pure app-server send_now must succeed without a pane agent: %v", err)
	}
	if f.count("turn/steer") != 1 || f.count("thread/queue/delete") != 1 {
		t.Fatalf("want 1 steer and 1 delete, got steer=%d delete=%d", f.count("turn/steer"), f.count("thread/queue/delete"))
	}

	// A stale leased app_server route must surface route_unavailable rather than send_now_unsupported.
	staleCtx := withSessionRoute(t.Context(), proto.SessionRouteRef{
		Kind: proto.SessionRouteAppServer, ID: "gone",
	})
	_, err := n.handleMethod(staleCtx, "session.queue.send_now", []byte(`{"session_id":"`+id+`"}`))
	if got := rpcCode(err); got != codeRouteUnavailable {
		t.Fatalf("stale app_server route: want %s, got %q (%v)", codeRouteUnavailable, got, err)
	}
}

func TestCodexSendNowSerializesConcurrentCallsWithInputTurn(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f, _ := connectRemoteFixture(t, n, home, "one", remoteRaw)
	id := n.registerCodex(home, remoteRaw, "")
	if err := n.send(t.Context(), id, "seed", nil, sendOpts{}); err != nil {
		t.Fatal(err)
	}
	c := n.codices.remotes["one"]
	c.mu.Lock()
	th := c.threads[remoteRaw]
	th.status, th.turn = proto.StatusWorking, "review-turn"
	c.threads[remoteRaw] = th
	c.mu.Unlock()

	var qMu sync.Mutex
	deleted := false
	steerEntered := make(chan struct{})
	releaseSteer := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseSteer) }) }
	t.Cleanup(release)
	var enterOnce sync.Once

	f.mu.Lock()
	f.response = func(method string, _ map[string]any) (any, bool) {
		switch method {
		case "thread/queue/list":
			qMu.Lock()
			del := deleted
			qMu.Unlock()
			data := []any{}
			if !del {
				data = append(data, queuedEntryFixture("q1", "only once"))
			}
			return map[string]any{"data": data}, true
		case "turn/steer":
			enterOnce.Do(func() { close(steerEntered) })
			<-releaseSteer
			return map[string]any{"turnId": "review-turn"}, true
		case "thread/queue/delete":
			qMu.Lock()
			deleted = true
			qMu.Unlock()
			return map[string]any{"deleted": true}, true
		}
		return nil, false
	}
	f.mu.Unlock()

	err1 := make(chan error, 1)
	go func() { err1 <- n.sendCodexQueuedNow(t.Context(), id) }()

	<-steerEntered

	err2 := make(chan error, 1)
	go func() { err2 <- n.sendCodexQueuedNow(t.Context(), id) }()

	// Wait until the second caller is serialized behind the first caller's inputTurn.
	waitNodeCond(t, "second sendCodexQueuedNow queued on inputTurn", func() bool {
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
	n := remoteTestNode(t)
	home := t.TempDir()
	f, _ := connectRemoteFixture(t, n, home, "one", remoteRaw)
	id := n.registerCodex(home, remoteRaw, "")
	if err := n.send(t.Context(), id, "seed", nil, sendOpts{}); err != nil {
		t.Fatal(err)
	}
	c := n.codices.remotes["one"]
	c.mu.Lock()
	th := c.threads[remoteRaw]
	th.status, th.turn = proto.StatusWorking, "review-turn"
	c.threads[remoteRaw] = th
	c.mu.Unlock()

	// Stale sessions.list snapshot still holds both items across consecutive Send-now calls.
	n.codices.mu.Lock()
	if n.codices.lastRows == nil {
		n.codices.lastRows = map[string]proto.Session{}
	}
	n.codices.lastRows[id] = proto.Session{
		SessionID: id,
		Queued:    []string{"first follow-up", "second follow-up"},
	}
	n.codices.mu.Unlock()

	var qMu sync.Mutex
	queue := []map[string]any{
		queuedEntryFixture("q1", "first follow-up"),
		queuedEntryFixture("q2", "second follow-up"),
	}
	var steered []string

	f.mu.Lock()
	f.response = func(method string, p map[string]any) (any, bool) {
		switch method {
		case "thread/queue/list":
			qMu.Lock()
			data := make([]any, len(queue))
			for i, item := range queue {
				data[i] = item
			}
			qMu.Unlock()
			return map[string]any{"data": data}, true
		case "turn/steer":
			if inputs, ok := p["input"].([]any); ok && len(inputs) > 0 {
				if m, ok := inputs[0].(map[string]any); ok {
					if tx, ok := m["text"].(string); ok {
						qMu.Lock()
						steered = append(steered, tx)
						qMu.Unlock()
					}
				}
			}
			return map[string]any{"turnId": "review-turn"}, true
		case "thread/queue/delete":
			delID, _ := p["queuedSubmissionId"].(string)
			qMu.Lock()
			kept := queue[:0]
			for _, item := range queue {
				if item["id"] != delID {
					kept = append(kept, item)
				}
			}
			queue = kept
			qMu.Unlock()
			return map[string]any{"deleted": true}, true
		}
		return nil, false
	}
	f.mu.Unlock()

	if err := n.sendCodexQueuedNow(t.Context(), id); err != nil {
		t.Fatalf("first sendCodexQueuedNow failed: %v", err)
	}
	if err := n.sendCodexQueuedNow(t.Context(), id); err != nil {
		t.Fatalf("second consecutive sendCodexQueuedNow must use fresh queue cache, not stale lastCodexRow: %v", err)
	}

	qMu.Lock()
	gotSteered := slices.Clone(steered)
	qMu.Unlock()
	if !slices.Equal(gotSteered, []string{"first follow-up", "second follow-up"}) {
		t.Fatalf("steered = %v, want [first follow-up, second follow-up]", gotSteered)
	}
	if got := n.codexQueuedTexts(remoteRaw); len(got) != 0 {
		t.Fatalf("expected empty queue projection after both sends, got %v", got)
	}
}

func TestCodexQueueEditUpdatesProjectionCacheSynchronouslyAndUnblocksSendNow(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f, _ := connectRemoteFixture(t, n, home, "one", remoteRaw)
	id := n.registerCodex(home, remoteRaw, "")
	if err := n.send(t.Context(), id, "seed", nil, sendOpts{}); err != nil {
		t.Fatal(err)
	}
	c := n.codices.remotes["one"]
	c.mu.Lock()
	th := c.threads[remoteRaw]
	th.status, th.turn = proto.StatusWorking, "review-turn"
	c.threads[remoteRaw] = th
	c.mu.Unlock()

	n.rememberCodexQueueTexts(remoteRaw, []string{"drop me", "send me next"})
	n.codices.mu.Lock()
	if n.codices.lastRows == nil {
		n.codices.lastRows = map[string]proto.Session{}
	}
	n.codices.lastRows[id] = proto.Session{
		SessionID: id,
		Queued:    []string{"drop me", "send me next"},
	}
	n.codices.mu.Unlock()

	var qMu sync.Mutex
	queue := []map[string]any{
		queuedEntryFixture("q1", "drop me"),
		queuedEntryFixture("q2", "send me next"),
	}
	deletedOnce := false
	refreshBlocked := make(chan struct{})
	releaseRefresh := make(chan struct{})
	var blockOnce sync.Once

	f.mu.Lock()
	f.response = func(method string, p map[string]any) (any, bool) {
		switch method {
		case "thread/queue/list":
			qMu.Lock()
			wasDeleted := deletedOnce
			qMu.Unlock()
			if wasDeleted {
				blockOnce.Do(func() {
					close(refreshBlocked)
					<-releaseRefresh
				})
			}
			qMu.Lock()
			data := make([]any, len(queue))
			for i, item := range queue {
				data[i] = item
			}
			qMu.Unlock()
			return map[string]any{"data": data}, true
		case "thread/queue/delete":
			delID, _ := p["queuedSubmissionId"].(string)
			qMu.Lock()
			deletedOnce = true
			kept := queue[:0]
			for _, item := range queue {
				if item["id"] != delID {
					kept = append(kept, item)
				}
			}
			queue = kept
			qMu.Unlock()
			return map[string]any{"deleted": true}, true
		case "turn/steer":
			return map[string]any{"turnId": "review-turn"}, true
		}
		return nil, false
	}
	f.mu.Unlock()

	ctx := withSessionRoute(t.Context(), proto.SessionRouteRef{Kind: proto.SessionRouteAppServer, ID: "one"})
	if _, err := n.editCodexQueue(ctx, id, []int{1}, []string{"drop me", "send me next"}); err != nil {
		t.Fatalf("editCodexQueue delete index 0: %v", err)
	}

	// Even before the background refresh completes, the projected queue cache must drop the deleted item.
	if got := n.codexQueuedTexts(remoteRaw); !slices.Equal(got, []string{"send me next"}) {
		close(releaseRefresh)
		t.Fatalf("projected queue cache not updated synchronously after editCodexQueue: got %v, want [send me next]", got)
	}
	<-refreshBlocked
	close(releaseRefresh)
	waitNodeCond(t, "async codex queue refresh done", func() bool {
		return n.codexQueues.ActiveRefreshDone(remoteRaw) == nil
	})

	// Immediate Send-now must send the remaining head ("send me next") even though lastCodexRow is stale.
	if err := n.sendCodexQueuedNow(ctx, id); err != nil {
		t.Fatalf("sendCodexQueuedNow after editCodexQueue failed: %v", err)
	}
	if got := n.codexQueuedTexts(remoteRaw); len(got) != 0 {
		t.Fatalf("expected empty queue after sending remaining item, got %v", got)
	}

	// Deleting the sole queued item must synchronously clear the cache to a fresh empty state.
	qMu.Lock()
	queue = []map[string]any{queuedEntryFixture("q3", "only item")}
	deletedOnce = false
	qMu.Unlock()
	n.rememberCodexQueueTexts(remoteRaw, []string{"only item"})
	if _, err := n.editCodexQueue(ctx, id, []int{}, []string{"only item"}); err != nil {
		t.Fatalf("editCodexQueue delete sole item: %v", err)
	}
	if got := n.codexQueuedTexts(remoteRaw); len(got) != 0 {
		t.Fatalf("expected empty queue cache after deleting sole item, got %v", got)
	}
	if cached, fresh := n.codexCachedQueue(remoteRaw); !fresh || len(cached) != 0 {
		t.Fatalf("expected fresh empty cached queue, got cached=%v fresh=%v", cached, fresh)
	}
	waitNodeCond(t, "final async codex queue refresh done", func() bool {
		return n.codexQueues.ActiveRefreshDone(remoteRaw) == nil
	})
}
