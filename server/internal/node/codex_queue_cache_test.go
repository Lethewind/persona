//go:build !node_shard || node_codex

package node

import (
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCodexQueueRefreshCoalescesBurstAndRepollsOnce(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f, c := connectRemoteFixture(t, n, home, "one", remoteRaw)
	id := n.codexSessionIDFor(c.spec.Home, remoteRaw)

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
		if nCall == 2 && len(c.cachedTexts(id)) > 0 {
			staleVisibleDuringRepoll.Store(true)
		}
		return map[string]any{"data": []any{queuedEntryFixture("q2", "fresh-v2")}}, true
	}
	f.mu.Unlock()

	c.refreshTestQueue()
	<-started1
	done := c.queues.ActiveRefreshDone(id)
	if done == nil {
		t.Fatal("expected active refresh state while list RPC is in flight")
	}

	// Burst of refresh triggers while call #1 is in flight must coalesce into a single repoll.
	c.refreshTestQueue()
	c.refreshTestQueue()
	c.refreshTestQueue()

	close(release1)
	awaitCodexTaskSync(t, done)

	if staleVisibleDuringRepoll.Load() {
		t.Fatal("invalidated pre-repoll snapshot must not be committed before repoll finishes")
	}
	want := []string{"fresh-v2"}
	if got := c.cachedTexts(id); !reflect.DeepEqual(got, want) {
		t.Fatalf("queue projection = %v, want %v", got, want)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("expected 1 initial + 1 coalesced repoll list RPC, got %d", got)
	}
	if c.queues.ActiveRefreshDone(id) != nil {
		t.Fatal("refreshing entry must be cleared after completion")
	}
}

func TestCodexQueueRefreshCancelsWhenRemoteCloses(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f, c := connectRemoteFixture(t, n, home, "one", remoteRaw)
	id := n.codexSessionIDFor(c.spec.Home, remoteRaw)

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

	c.refreshTestQueue()
	<-started
	done := c.queues.ActiveRefreshDone(id)
	if done == nil {
		t.Fatal("no active refresh")
	}

	// Closing the remote cancels c.ctx; the refresh must exit immediately rather than waiting 8s.
	c.close()
	awaitCodexTaskSync(t, done)
	if c.queues.ActiveRefreshDone(id) != nil {
		t.Fatal("refreshing entry must be cleared after cancellation")
	}
}

// Two homes can hold a thread of the same id (a copied home): what waits in one is not shown, or sent, in the other.
func TestCodexQueueTextsStayWithTheirHome(t *testing.T) {
	n := remoteTestNode(t)
	row := func(id string) []string {
		s := proto.Session{SessionID: id, Agent: "codex", Capabilities: &proto.SessionCapabilities{}}
		n.codexPaneControls(&s, quickMeta{})
		return s.Queued
	}
	serve := func(name, text string) (*codexRemote, string) {
		home := t.TempDir()
		f, c := connectRemoteFixture(t, n, home, name, remoteRaw)
		f.mu.Lock()
		f.response = func(method string, _ map[string]any) (any, bool) {
			return map[string]any{"data": []any{queuedEntryFixture("q", text)}}, method == "thread/queue/list"
		}
		f.mu.Unlock()
		return c, n.registerCodex(home, remoteRaw, "")
	}
	first, firstID := serve("one", "waits in the first")
	second, secondID := serve("two", "waits in the second")

	first.message(agentexec.CodexMessage{Method: "thread/queue/changed", Params: agentexec.CodexPayload(`{"threadId":"` + remoteRaw + `"}`)})
	waitFor(t, "the first queue", func() bool { return len(row(firstID)) > 0 })
	if got := row(secondID); len(got) != 0 {
		t.Fatalf("the second home's session shows %q", got)
	}
	second.refreshTestQueue()
	waitFor(t, "the second queue", func() bool { return len(row(secondID)) > 0 })
	first.queues.Remember(firstID, row(firstID), time.Now().Add(-codexQueueCacheTTL-time.Second))
	second.queues.Append(secondID, "sent to the second", time.Now(), codexQueueCacheTTL)
	if got, want := row(firstID), []string{"waits in the first"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the first home's session shows %q, want %q", got, want)
	}
	if got, want := row(secondID), []string{"waits in the second", "sent to the second"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the second home's session shows %q, want %q", got, want)
	}
	waitFor(t, "first home renewal", func() bool { return len(first.cachedTexts(firstID)) == 1 })
	first.close()
	if got := first.cachedTexts(firstID); len(got) != 0 {
		t.Fatalf("disconnected queue = %v", got)
	}
}

func (c *codexRemote) refreshTestQueue() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.refreshQueueLocked(c.threads[remoteRaw])
}
func (c *codexRemote) cachedTexts(id string) []string {
	got, _ := c.queues.Cached(id, time.Now(), codexQueueCacheTTL)
	return got
}

func TestCodexQueueRetiresInventoryAndOldConnection(t *testing.T) {
	n, home := remoteTestNode(t), t.TempDir()
	f, old := connectRemoteFixture(t, n, home, "one", remoteRaw)
	id := n.registerCodex(home, remoteRaw, "")
	old.queues.Remember(id, []string{"old"}, time.Now())
	f.mu.Lock()
	f.threads = nil
	f.mu.Unlock()
	if err := old.refresh(); err != nil {
		t.Fatal(err)
	}
	old.message(agentexec.CodexMessage{Method: "thread/queue/changed", Params: agentexec.CodexPayload(`{"threadId":"` + remoteRaw + `"}`)})
	if len(old.cachedTexts(id)) != 0 || old.queues.ActiveRefreshDone(id) != nil || f.count("thread/queue/list") != 0 {
		t.Fatal("late notification revived a removed thread")
	}
	_, current := connectRemoteFixture(t, n, home, "two", remoteRaw)
	current.queues.Remember(id, []string{"new"}, time.Now())
	old.close()
	if got := current.cachedTexts(id); !reflect.DeepEqual(got, []string{"new"}) {
		t.Fatal(got)
	}
}

func TestCodexQueueFirstActiveProjection(t *testing.T) {
	n, q := workingCodexQueue(t, queuedEntryFixture("qa", "A"))
	c := n.codices.remotes["one"]
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	q.BeforeList = func() { <-release }
	row := func() proto.Session {
		s := proto.Session{SessionID: q.id, Agent: "codex", Capabilities: &proto.SessionCapabilities{}}
		n.codexPaneControls(&s, quickMeta{})
		return s
	}
	for range 3 {
		if s := row(); !s.Capabilities.QueueUnverified || len(s.Queued) != 0 {
			t.Fatalf("unread active queue: %v %+v", s.Queued, s.Capabilities)
		}
	}
	unblock()
	waitFor(t, "first queue read", func() bool { return c.queues.ActiveRefreshDone(q.id) == nil })
	if s := row(); s.Capabilities.QueueUnverified || s.Capabilities.QueueRevision == "" || !reflect.DeepEqual(s.Queued, []string{"A"}) || q.count("thread/queue/list") != 1 {
		t.Fatalf("active queue after verification: %v %+v", s.Queued, s.Capabilities)
	}
}

func TestCodexQueueIdleDiscovery(t *testing.T) {
	n, home := remoteTestNode(t), t.TempDir()
	f, c := connectRemoteFixture(t, n, home, "one", remoteRaw)
	id := n.registerCodex(home, remoteRaw, "")
	s := proto.Session{SessionID: id, Agent: "codex", Capabilities: &proto.SessionCapabilities{}}
	n.codexPaneControls(&s, quickMeta{})
	if s.Capabilities.QueueUnverified || c.queues.ActiveRefreshDone(id) != nil || f.count("thread/queue/list") != 0 {
		t.Fatal("discovering idle history triggered a queue read")
	}
}
