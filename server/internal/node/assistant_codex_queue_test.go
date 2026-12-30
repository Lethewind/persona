//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/codexapptest"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func newAssistantCodexQueueProc(t *testing.T, texts ...string) (*Node, *nodeassistant.Process, *nodeassistant.CodexConn, *fakeAppServer, *codexapptest.Queue) {
	t.Helper()
	return newAssistantCodexQueueProcIn(t, "", texts...)
}

// newAssistantCodexQueueProcIn has turn running, "" none.
func newAssistantCodexQueueProcIn(t *testing.T, turn string, texts ...string) (*Node, *nodeassistant.Process, *nodeassistant.CodexConn, *fakeAppServer, *codexapptest.Queue) {
	t.Helper()
	n := codexTestNode(t)
	p, c, f := newFakeCodexOn(t, n, t.TempDir(), agentexec.CodexLink{Thread: testThread, Turn: turn}, func(s *procNow) { s.ID = testThread })
	n.processes.Register(testThread, "", p)
	n.state.put(testThread, sessionState{Launcher: "codex", Cwd: p.StartedWith().Cwd, OriginKnown: true})
	q := codexapptest.NewQueue(texts...)
	f.onCall = q.Handler(testThread)
	return n, p, c, f, q
}

func codexAssistantRow(t *testing.T, n *Node) proto.Session {
	t.Helper()
	for _, s := range n.assistantSessionsIn(nil) {
		if s.SessionID == testThread {
			return s
		}
	}
	t.Fatal("codex assistant session missing from list")
	return proto.Session{}
}

func TestAssistantCodexQueuePreservesConversationControls(t *testing.T) {
	n, p, _, _, _ := newAssistantCodexQueueProc(t)
	for _, status := range []string{proto.StatusDone, proto.StatusWorking, proto.StatusDone} {
		if p.ReleaseTurn(); status == proto.StatusWorking {
			p.HoldTurn()
		}
		row := codexAssistantRow(t, n)
		if row.Status != status {
			t.Fatalf("status = %q, want %q", row.Status, status)
		}
		c := row.Capabilities
		if c == nil || !c.Read || !c.Send || !c.Interrupt || !c.Approve || c.Terminal {
			t.Errorf("%s: lost headless conversation controls: %+v", status, c)
		}
		if c == nil || c.QueueEdit == nil || !*c.QueueEdit || c.QueueSendNow == nil || !*c.QueueSendNow {
			t.Errorf("%s: missing queue controls: %+v", status, c)
		}
	}
}

// Enqueueing through deliver with an explicit queue projects the user's words (context block stripped)
// and advertises edit/send-now capabilities immediately (#40262).
func TestAssistantCodexQueueProjectionAfterEnqueue(t *testing.T) {
	n, _, c, _, q := newAssistantCodexQueueProcIn(t, "turn-1")
	ctx := sessionassistant.WithInterject(context.Background(), false)
	if err := n.deliverCodex(ctx, c, "<persona-context>\nsnapshot words\n</persona-context>", "please do the thing", nil); err != nil {
		t.Fatal(err)
	}
	if reqs := q.Steers; len(reqs) != 0 {
		t.Fatalf("explicit queue must not steer: %d", len(reqs))
	}
	row := codexAssistantRow(t, n)
	if got := row.Queued; len(got) != 1 || got[0] != "please do the thing" {
		t.Fatalf("Queued = %#v, want only the user words", got)
	}
	if row.Capabilities == nil || row.Capabilities.QueueEdit == nil || !*row.Capabilities.QueueEdit ||
		row.Capabilities.QueueSendNow == nil || !*row.Capabilities.QueueSendNow {
		t.Fatalf("queue capabilities not advertised: %+v", row.Capabilities)
	}
}

// Send now while a turn runs steers the unique matching entry with its full text and deletes it;
// the projection cache is refreshed to empty.
func TestAssistantCodexSendNowSteersAndClears(t *testing.T) {
	n, _, _, _, q := newAssistantCodexQueueProcIn(t, "turn-1", "first follow-up")

	if err := n.assistantSendNow(assistantQueueClick(t, n), testThread); err != nil {
		t.Fatal(err)
	}
	q.CheckSteer(t, testThread)
	row := codexAssistantRow(t, n)
	if len(row.Queued) != 0 {
		t.Fatalf("queue still projected after send-now: %#v", row.Queued)
	}
}

// An empty wire queue is a refusal, never a steer.
func TestAssistantCodexSendNowEmptyRefusal(t *testing.T) {
	n, _, _, _, _ := newAssistantCodexQueueProcIn(t, "turn-1")
	// The default script holds zero entries already; list returns [].
	if err := n.assistantSendNow(assistantQueueClick(t, n), testThread); refusalCode(err) != "nothing_queued" {
		t.Fatalf("empty send-now = %v, want nothing_queued", err)
	}
}

// On a paused/interrupted thread with no live turn, send-now starts the stored submission by id.
func TestAssistantCodexSendNowStartsPausedQueue(t *testing.T) {
	n, p, c, _, q := newAssistantCodexQueueProc(t, "waiting after interrupt")

	if err := n.assistantSendNow(assistantQueueClick(t, n), testThread); err != nil {
		t.Fatal(err)
	}
	_, _, _, _, starts := q.Snapshot()
	if len(starts) != 1 || starts[0]["queuedSubmissionId"] != "qa" {
		t.Fatalf("starts = %+v, want qa", starts)
	}
	if !nowOf(p).Busy {
		t.Fatal("paused start must mark the proc busy")
	}
	if turn := c.Turn(); turn != "turn-2" {
		t.Fatalf("conn turnID = %q, want turn-2", turn)
	}
}

func TestAssistantCodexSendNowSteersMixedInputs(t *testing.T) {
	n, _, _, _, q := newAssistantCodexQueueProcIn(t, "turn-1")
	q.CheckMixedSteer(t, func() error { return n.assistantSendNow(assistantQueueClick(t, n), testThread) })
}

func TestAssistantCodexSendNowConsecutiveMixedInputs(t *testing.T) {
	n, _, _, _, q := newAssistantCodexQueueProcIn(t, "turn-1")
	q.CheckConsecutiveSteers(t, func() error { return n.assistantSendNow(assistantQueueClick(t, n), testThread) }, refusalCode)
}

func TestAssistantCodexSendNowUnsupportedInputKeepsQueue(t *testing.T) {
	n, _, _, _, q := newAssistantCodexQueueProcIn(t, "turn-1")
	q.CheckUnsupportedInput(t, func() error { return n.assistantSendNow(assistantQueueClick(t, n), testThread) }, refusalCode)
}

// A refused steer must not delete the entry; a failed delete reports doubt and
// leaves the entry for the owner to reconcile.
func TestAssistantCodexSendNowFailuresPreserveQueue(t *testing.T) {
	t.Run("steer refused", func(t *testing.T) {
		n, _, _, _, q := newAssistantCodexQueueProcIn(t, "turn-1", "caption")
		q.SteerFail = "turn has no active turn"

		if err := n.assistantSendNow(assistantQueueClick(t, n), testThread); err == nil {
			t.Fatal("steer failure must be returned")
		}
		entries, deleted, _, steers, _ := q.Snapshot()
		if len(steers) != 1 || len(deleted) != 0 || len(entries) != 1 || entries[0]["id"] != "qa" {
			t.Fatalf("steer failure mutated queue: entries=%#v deleted=%v steers=%v", entries, deleted, steers)
		}
	})

	t.Run("delete uncertain then retry only removes", func(t *testing.T) {
		n, _, c, _, q := newAssistantCodexQueueProcIn(t, "turn-1")
		q.SeedInputs(map[string]any{
			"id":                  "qa",
			"clientUserMessageId": "client-qa",
			"input": []map[string]any{
				{"type": "text", "text": "caption"},
				{"type": "localImage", "path": "/synthetic/shot.png"},
			},
		})
		q.DeleteFail = "connection closed"

		err := n.assistantSendNow(assistantQueueClick(t, n), testThread)
		if refusalCode(err) != "send_now_in_doubt" {
			t.Fatalf("delete failure = %v, want send_now_in_doubt", err)
		}
		var doubt struct {
			Delivered string `json:"delivered"`
		}
		if rpcErr, ok := err.(*rpc.Error); !ok || json.Unmarshal(rpcErr.Data, &doubt) != nil || doubt.Delivered != "unknown" {
			t.Fatalf("in-doubt envelope must carry delivered=unknown, got %v", err)
		}
		entries, deleted, _, steers, _ := q.Snapshot()
		if len(steers) != 1 || len(deleted) != 0 || len(entries) != 1 || entries[0]["id"] != "qa" {
			t.Fatalf("uncertain delete must preserve entry: entries=%#v deleted=%v steers=%v", entries, deleted, steers)
		}
		submission, message, steerUnknown := c.DoubtedSend(testThread)
		if steerUnknown || submission != "qa" || message != "client-qa" {
			t.Fatalf("in-doubt identity not retained: %v %q %q", steerUnknown, submission, message)
		}

		// A failed queue read on retry must keep delivery unknown, not report none.
		q.ListFail = "connection reset"
		err = n.assistantSendNow(assistantQueueClick(t, n), testThread)
		if refusalCode(err) != "send_now_in_doubt" {
			t.Fatalf("list failure with doubt = %v, want send_now_in_doubt", err)
		}
		if rpcErr, ok := err.(*rpc.Error); !ok || json.Unmarshal(rpcErr.Data, &doubt) != nil || doubt.Delivered != "unknown" {
			t.Fatalf("list failure must preserve delivered=unknown, got %v", err)
		}
		entries, deleted, _, steers, _ = q.Snapshot()
		if len(steers) != 1 || len(deleted) != 0 || len(entries) != 1 {
			t.Fatalf("list failure mutated queue: entries=%#v deleted=%v steers=%v", entries, deleted, steers)
		}
		q.ListFail = ""

		// Connection restored: retry must not steer the same message again; it
		// only completes the deletion and clears the doubt.
		q.DeleteFail = ""
		if err := n.assistantSendNow(assistantQueueClick(t, n), testThread); err != nil {
			t.Fatalf("retry after restored delete: %v", err)
		}
		entries, deleted, _, steers, _ = q.Snapshot()
		if len(steers) != 1 {
			t.Fatalf("retry steered again: %d steers", len(steers))
		}
		if !reflect.DeepEqual(deleted, []string{"qa"}) || len(entries) != 0 {
			t.Fatalf("retry should delete qa once: deleted=%v entries=%#v", deleted, entries)
		}
		if submission, _, _ = c.DoubtedSend(testThread); submission != "" {
			t.Fatal("doubt not cleared after confirmed removal")
		}
	})

	t.Run("delete landed but reply lost", func(t *testing.T) {
		n, _, _, _, q := newAssistantCodexQueueProcIn(t, "turn-1", "caption")
		q.DeleteMutateFail = true

		if err := n.assistantSendNow(assistantQueueClick(t, n), testThread); refusalCode(err) != "send_now_in_doubt" {
			t.Fatalf("lost delete reply = %v, want send_now_in_doubt", err)
		}
		entries, _, _, steers, _ := q.Snapshot()
		if len(steers) != 1 || len(entries) != 0 {
			t.Fatalf("delete handler should have removed the row: entries=%#v steers=%v", entries, steers)
		}

		// Retry lists first, finds the row gone, and must not steer or delete again.
		q.DeleteMutateFail = false
		if err := n.assistantSendNow(assistantQueueClick(t, n), testThread); err != nil {
			t.Fatalf("retry after landed delete: %v", err)
		}
		entries, deleted, _, steers, _ := q.Snapshot()
		if len(steers) != 1 || len(deleted) != 0 || len(entries) != 0 {
			t.Fatalf("retry must only verify: steers=%v deleted=%v entries=%#v", steers, deleted, entries)
		}
	})
}

func TestAssistantCodexSendNowAmbiguousMatchPreservesQueue(t *testing.T) {
	n, _, _, _, q := newAssistantCodexQueueProcIn(t, "turn-1")
	q.CheckAmbiguousInput(t, func() error { return n.assistantSendNow(t.Context(), testThread) }, refusalCode)
}

func TestAssistantCodexSendNowStartsMixedPausedQueue(t *testing.T) {
	n, _, _, _, q := newAssistantCodexQueueProc(t)
	q.CheckMixedStart(t, func() error { return n.assistantSendNow(assistantQueueClick(t, n), testThread) })
}

// Edit keeps the same answer contract as Claude: the pre-edit queue with display texts, and only
// the omitted entry is deleted.
func TestAssistantCodexEditQueueDelete(t *testing.T) {
	n, _, _, _, q := newAssistantCodexQueueProc(t, "a", "b", "c")
	answer, err := n.assistantEditQueue(context.Background(), testThread, []int{0, 2}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(answer.Queue) != 3 || answer.Queue[1] != "b" {
		t.Fatalf("answer queue = %#v", answer.Queue)
	}
	_, deleted, added, _, _ := q.Snapshot()
	if len(deleted) != 1 || deleted[0] != "qb" {
		t.Fatalf("deleted = %v, want only qb", deleted)
	}
	if len(added) != 0 {
		t.Fatalf("delete-only edit must not re-add: %d", len(added))
	}
}

// Reorder deletes the moved suffix and re-adds the kept entries in order with fresh client ids
// and the original inputs.
func TestAssistantCodexEditQueueReorder(t *testing.T) {
	n, _, _, _, q := newAssistantCodexQueueProc(t, "a", "b", "c")
	answer, err := n.assistantEditQueue(context.Background(), testThread, []int{1, 0}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(answer.Queue) != 3 {
		t.Fatalf("answer queue = %#v", answer.Queue)
	}
	_, deleted, added, _, _ := q.Snapshot()
	if len(deleted) != 3 {
		t.Fatalf("reorder must delete the whole suffix (all three): %v", deleted)
	}
	if len(added) != 2 {
		t.Fatalf("re-added = %d, want 2", len(added))
	}
	for i, want := range []string{"b", "a"} {
		input, _ := added[i]["input"].([]any)
		first, _ := input[0].(map[string]any)
		if first["text"] != want {
			t.Fatalf("re-added[%d] text = %v, want %s", i, first["text"], want)
		}
		if added[i]["clientUserMessageId"] == "" || added[i]["clientUserMessageId"] == "client-q"+string(rune('a'+i)) {
			t.Fatalf("re-added[%d] must carry a fresh client id: %+v", i, added[i])
		}
	}
}

func TestAssistantCodexEditQueueRejectsBadIndexes(t *testing.T) {
	n, _, _, _, _ := newAssistantCodexQueueProc(t, "a", "b", "c")
	if _, err := n.assistantEditQueue(context.Background(), testThread, []int{5}, nil); refusalCode(err) != "queue_changed" {
		t.Fatalf("out-of-range = %v, want queue_changed", err)
	}
	if _, err := n.assistantEditQueue(context.Background(), testThread, []int{0, 0}, nil); refusalCode(err) != "queue_changed" {
		t.Fatalf("duplicate index = %v, want queue_changed", err)
	}
	if _, err := n.assistantEditQueue(context.Background(), testThread, nil, nil); err != nil {
		t.Fatalf("keep nothing deletes all without refusal: %v", err)
	}
}

// thread/queue/changed refreshes the projected cache from the wire.
func TestAssistantCodexQueueChangedNotificationRefreshes(t *testing.T) {
	n, _, c, _, q := newAssistantCodexQueueProc(t)
	q.SeedInputs(map[string]any{"id": "qz", "input": []map[string]any{{"type": "text", "text": "arrived out of band"}}})
	n.codexNotified(c, "thread/queue/changed", json.RawMessage(`{"threadId":"`+testThread+`"}`))
	waitFor(t, "queue cache refresh", func() bool {
		texts := codexAssistantRow(t, n).Queued
		return len(texts) == 1 && texts[0] == "arrived out of band"
	})
	row := codexAssistantRow(t, n)
	if len(row.Queued) != 1 || row.Queued[0] != "arrived out of band" {
		t.Fatalf("projected queue after notification = %#v", row.Queued)
	}
}

// Concurrent send-now/edit/list access must be race-free and serialized by the per-session write lock.
func TestAssistantCodexQueueConcurrentAccess(t *testing.T) {
	n, _, _, _, _ := newAssistantCodexQueueProcIn(t, "turn-1", "a", "b", "c")
	click := assistantQueueClick(t, n)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(3)
		go func() { defer wg.Done(); _ = n.assistantSessionsIn(nil) }()
		go func() { defer wg.Done(); _ = n.assistantSendNow(click, testThread) }()
		go func() {
			defer wg.Done()
			_, _ = n.assistantEditQueue(context.Background(), testThread, []int{0}, nil)
		}()
	}
	wg.Wait()
}

// Exercise the session projection, JSON request and locked edit together.
func TestAssistantCodexQueueRevisionRoundTrip(t *testing.T) {
	n, _, c, _, q := newAssistantCodexQueueProc(t, "same")
	c.RememberQueue(t.Context(), testThread)
	old := codexAssistantRow(t, n)
	edit := func(row proto.Session) error {
		raw, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		var shown struct {
			Capabilities struct {
				Revision string `json:"queue_revision"`
			} `json:"capabilities"`
		}
		if err := json.Unmarshal(raw, &shown); err != nil || shown.Capabilities.Revision == "" {
			t.Fatalf("missing revision: %v", err)
		}
		_, err = request(t, n, "session.queue.edit", map[string]any{"session_id": testThread, "keep": []int{}, "expected_queue": row.Queued, "expected_queue_revision": shown.Capabilities.Revision})
		return err
	}
	q.SeedInputs(map[string]any{"id": "replacement", "input": []map[string]any{{"type": "text", "text": "same"}}})
	if err := edit(old); refusalCode(err) != "queue_changed" {
		t.Fatalf("stale request: %v", err)
	}
	waitFor(t, "replacement revision", func() bool {
		return codexAssistantRow(t, n).Capabilities.QueueRevision != old.Capabilities.QueueRevision
	})
	fresh := codexAssistantRow(t, n)
	if listKey([]proto.Session{old}) == listKey([]proto.Session{fresh}) {
		t.Fatal("replacement not published")
	}
	if err := edit(fresh); err != nil {
		t.Fatal(err)
	}
	entries, deleted, _, _, _ := q.Snapshot()
	if len(entries) != 0 || !reflect.DeepEqual(deleted, []string{"replacement"}) {
		t.Fatalf("entries=%v deleted=%v", entries, deleted)
	}
}

func TestAssistantCodexReconcileDoesNotReportNextSent(t *testing.T) {
	n, _, c, _, q := newAssistantCodexQueueProcIn(t, "turn", "A", "B")
	q.DeleteMutateFail = true
	body, _ := json.Marshal(map[string]any{"session_id": testThread, "expected_queue_revision": displayedRevision(assistantQueueClick(t, n))})
	if _, err := n.handleMethod(t.Context(), "session.queue.send_now", body); refusalCode(err) != "send_now_in_doubt" {
		t.Fatal(err)
	}
	c.RememberQueue(t.Context(), testThread)
	if got := codexAssistantRow(t, n).Queued; !reflect.DeepEqual(got, []string{"B"}) {
		t.Fatal(got)
	}
	reply, err := n.handleMethod(t.Context(), "session.queue.send_now", body)
	left, _, _, steers, _ := q.Snapshot()
	if reply != nil || refusalCode(err) != "queue_reconciled" || len(steers) != 1 || len(left) != 1 || left[0]["id"] != "qb" {
		t.Fatalf("reply=%v err=%v left=%v steers=%v", reply, err, left, steers)
	}
}

func assistantQueueClick(t *testing.T, n *Node) context.Context {
	c := n.processes.Session(testThread).Codex()
	c.RememberQueue(t.Context(), testThread)
	return context.WithValue(t.Context(), queueRevisionKey{}, codexAssistantRow(t, n).Capabilities.QueueRevision)
}

func TestAssistantCodexSendNowRejectsReplacedHead(t *testing.T) {
	for _, turn := range []string{"turn", ""} {
		for _, failed := range []bool{false, true} {
			n, _, c, _, q := newAssistantCodexQueueProcIn(t, turn, "same")
			revision := displayedRevision(assistantQueueClick(t, n))
			c.RememberQueueSnapshot([]string{"same"}, revision, time.Now().Add(-codexQueueCacheTTL))
			q.SeedInputs(map[string]any{"id": "replacement", "input": []map[string]any{{"type": "text", "text": "same"}}})
			if failed {
				q.ListFail = "unavailable"
			}
			codexAssistantRow(t, n)
			waitFor(t, "read finished", func() bool { return c.QueueRefreshDone() == nil })
			if got := codexAssistantRow(t, n); got.Capabilities.QueueUnverified != failed || got.Capabilities.QueueRevision == revision {
				t.Fatal(got.Capabilities)
			}
			q.ListFail = ""
			body, _ := json.Marshal(map[string]any{"session_id": testThread, "expected_queue_revision": revision})
			_, err := n.handleMethod(t.Context(), "session.queue.send_now", body)
			left, deleted, _, steers, starts := q.Snapshot()
			if revision == "" || refusalCode(err) != "send_now_unrecognized" || len(steers)+len(deleted)+len(starts) != 0 || len(left) != 1 {
				t.Fatalf("err=%v left=%v steers=%v starts=%v", err, left, steers, starts)
			}
		}
	}
}

func TestAssistantCodexQueuedReceiptReplay(t *testing.T) {
	n, _, _, _, q := newAssistantCodexQueueProcIn(t, "turn-1")
	withFakeHub(t, n)
	params := map[string]any{
		"session_id": testThread, "text": "follow up", "steer": false,
		"client_msg_id": "queue-retry", "origin_known": true,
	}
	for attempt := 1; attempt <= 2; attempt++ {
		reply, err := request(t, n, "session.send", params)
		if err != nil || reply["ok"] != true || reply["queued"] != true {
			t.Fatalf("send %d: reply=%v err=%v", attempt, reply, err)
		}
	}
	if _, _, added, steers, _ := q.Snapshot(); len(added) != 1 || len(steers) != 0 {
		t.Fatalf("add=%d steer=%d", len(added), len(steers))
	}
}

func TestAssistantCodexQueueLongTurn(t *testing.T) {
	n, _, c, _, q := newAssistantCodexQueueProcIn(t, "turn-1", "still waiting")
	c.RememberQueue(t.Context(), testThread)
	row := codexAssistantRow(t, n)
	revision := row.Capabilities.QueueRevision
	for range 3 {
		c.RememberQueueSnapshot(row.Queued, revision, time.Now().Add(-codexQueueCacheTTL-time.Second))
		got := codexAssistantRow(t, n)
		if !reflect.DeepEqual(got.Queued, []string{"still waiting"}) || revision == "" || got.Capabilities.QueueRevision != revision ||
			got.Capabilities.QueueSendNow == nil || !*got.Capabilities.QueueSendNow {
			t.Fatalf("lost queue or controls during refresh: %v %+v", got.Queued, got.Capabilities)
		}
		waitFor(t, "renewed projection", func() bool { return c.QueueRefreshDone() == nil })
	}
	if err := n.assistantSendNow(context.WithValue(t.Context(), queueRevisionKey{}, revision), testThread); err != nil {
		t.Fatal(err)
	}
	if _, deleted, _, steers, _ := q.Snapshot(); len(deleted) != 1 || len(steers) != 1 || len(codexAssistantRow(t, n).Queued) != 0 {
		t.Fatalf("delete=%v steers=%v", deleted, steers)
	}
}

func holdQueueList(t *testing.T, f *fakeAppServer) func() {
	t.Helper()
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	f.beforeAnswer(func(m agentexec.CodexMessage) {
		if m.Method == "thread/queue/list" {
			<-release
		}
	})
	return unblock
}

func TestAssistantCodexQueueAppendAfterFailedRenewal(t *testing.T) {
	n, _, c, f, q := newAssistantCodexQueueProcIn(t, "turn-1", "A")
	c.RememberQueue(t.Context(), testThread)
	known := codexAssistantRow(t, n)
	c.RememberQueueSnapshot(known.Queued, known.Capabilities.QueueRevision, time.Now().Add(-codexQueueCacheTTL))
	q.ListFail = "unavailable"
	codexAssistantRow(t, n)
	waitFor(t, "failed renewal", func() bool { return c.QueueRefreshDone() == nil })
	if row := codexAssistantRow(t, n); !row.Capabilities.QueueUnverified || len(row.Queued) != 0 {
		t.Fatal("failed read looked like a drain")
	}

	q.ListFail = ""
	release := holdQueueList(t, f)
	if err := n.deliverCodex(sessionassistant.WithInterject(t.Context(), false), c, "", "B", nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "post-add list", func() bool { return len(f.sent("thread/queue/list")) == 3 })
	row := codexAssistantRow(t, n)
	if !row.Capabilities.QueueUnverified || row.Capabilities.QueueRevision != "" || !reflect.DeepEqual(row.Queued, []string{"B"}) {
		t.Fatalf("optimistic add claimed a complete queue: %v %+v", row.Queued, row.Capabilities)
	}
	release()
	waitFor(t, "verified queue", func() bool { return c.QueueRefreshDone() == nil })
	got := codexAssistantRow(t, n)
	if got.Capabilities.QueueUnverified || got.Capabilities.QueueRevision == "" || !reflect.DeepEqual(got.Queued, []string{"A", "B"}) {
		t.Fatalf("after list: %v %+v", got.Queued, got.Capabilities)
	}
}

func TestAssistantCodexQueueSilentHandoff(t *testing.T) {
	for _, tc := range []struct {
		name  string
		texts []string
	}{
		{"queued", []string{"A"}},
		{"empty", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A runner hands over the thread and turn, with no queue event.
			n, _, c, f, _ := newAssistantCodexQueueProcIn(t, "turn-1", tc.texts...)
			release := holdQueueList(t, f)
			for range 3 {
				row := codexAssistantRow(t, n)
				if !row.Capabilities.QueueUnverified || len(row.Queued) > 0 || row.Capabilities.QueueRevision != "" {
					t.Fatalf("unread thread reported a verified queue: %v %+v", row.Queued, row.Capabilities)
				}
			}
			waitFor(t, "first list", func() bool { return len(f.sent("thread/queue/list")) == 1 })
			release()
			waitFor(t, "first snapshot", func() bool { return c.QueueRefreshDone() == nil })
			row := codexAssistantRow(t, n)
			if row.Capabilities.QueueUnverified || !slices.Equal(row.Queued, tc.texts) || len(f.sent("thread/queue/list")) != 1 || c.QueueRefreshDone() != nil {
				t.Fatalf("after list: %v %+v", row.Queued, row.Capabilities)
			}
		})
	}
}

func TestAssistantCodexQueueOpen(t *testing.T) {
	for method, id := range map[string]string{"thread/start": "", "thread/resume": testThread} {
		t.Run(method, func(t *testing.T) {
			n := codexTestNode(t)
			cwd := t.TempDir()
			p, c, f := newFakeCodex(t, n, cwd)
			f.results[method] = map[string]any{"thread": map[string]any{"id": testThread}}
			resume := id != ""
			if err := n.openAssistantCodex(t.Context(), c, id, cwd, resume); err != nil {
				t.Fatal(err)
			}
			n.processes.Register(p.ID(), "", p)
			release := holdQueueList(t, f)
			row := codexAssistantRow(t, n)
			if row.Capabilities.QueueUnverified != resume || (c.QueueRefreshDone() != nil) != resume {
				t.Fatalf("initial projection: %+v", row.Capabilities)
			}
			release()
			waitFor(t, "confirmed empty", func() bool { return c.QueueRefreshDone() == nil })
			if got := codexAssistantRow(t, n); got.Capabilities.QueueUnverified || len(got.Queued) != 0 || c.QueueRefreshDone() != nil {
				t.Fatal("empty thread kept requesting verification")
			}
		})
	}
}
