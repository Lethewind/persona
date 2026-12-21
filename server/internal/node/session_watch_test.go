//go:build !node_shard || node_session

package node

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionexec"
	"github.com/nwverse/persona/server/internal/transcript"
)

const watchedSession = "aaaaaaaa-0000-0000-0000-000000000003"

// A chat's live view of a Claude session: after the hub's session.watch is answered, a new message, the work it starts
// and the reply are all pushed, the message first. Every node shipped with #2645 and without #3219 answered the watch
// and then pushed nothing, so a second message and what it started showed up only after a reload.
func TestSessionWatchOutlivesTheWatchRequest(t *testing.T) {
	n, home := testNode(t)
	tp := filepath.Join(home, ".claude", "projects", "-src-app", watchedSession+".jsonl")
	if err := os.MkdirAll(filepath.Dir(tp), 0o700); err != nil {
		t.Fatal(err)
	}
	appendLines(t, tp,
		`{"type":"user","uuid":"u1","timestamp":"2026-11-06T03:00:00Z","message":{"role":"user","content":"first"}}`,
		`{"type":"assistant","uuid":"a1","timestamp":"2026-11-06T03:00:02Z","message":{"role":"assistant","content":[{"type":"text","text":"first reply"}]}}`,
		`{"type":"system","subtype":"turn_duration","uuid":"d1","timestamp":"2026-11-06T03:00:03Z","durationMs":3000}`)
	n.paths[watchedSession] = tp
	call, hub := servedNode(t, n)
	if err := call("session.watch", map[string]any{"session_id": watchedSession, "since_seq": 0}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.unwatch(watchedSession) })

	appendLines(t, tp,
		`{"type":"user","uuid":"u2","timestamp":"2026-11-06T03:01:00Z","message":{"role":"user","content":"second"}}`,
		`{"type":"assistant","uuid":"a2","timestamp":"2026-11-06T03:01:01Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_2","name":"Bash","input":{"command":"date"}}]}}`,
		`{"type":"user","uuid":"r2","timestamp":"2026-11-06T03:01:02Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_2","content":"Fri"}]}}`,
		`{"type":"assistant","uuid":"a3","timestamp":"2026-11-06T03:01:03Z","message":{"role":"assistant","content":[{"type":"text","text":"second reply"}]}}`)
	waitFor(t, "the second exchange to be pushed after the reply to session.watch", func() bool { return hasText(hub, "second reply") })

	seqOf := func(match func(proto.Item) bool) int {
		for _, it := range hub.got() {
			if match(it) {
				return it.Seq
			}
		}
		return -1
	}
	msg := seqOf(func(it proto.Item) bool { return it.Role == "user" && it.Kind == proto.KindText && it.Text == "second" })
	tool := seqOf(func(it proto.Item) bool { return it.Kind == proto.KindToolUse && it.ToolUseID == "toolu_2" })
	reply := seqOf(func(it proto.Item) bool { return it.Text == "second reply" })
	if msg < 0 || tool < 0 {
		t.Fatalf("pushed without the second message (%d) or its tool call (%d)", msg, tool)
	}
	if !(msg < tool && tool < reply) {
		t.Fatalf("the second message must come before its work: message %d, tool %d, reply %d", msg, tool, reply)
	}
}

// TestPushItemsFencesStaleGeneration drives the real push path: a current
// generation commits the resident cursor; after a replacement the old binding
// is stale, so its late push is rejected before any wire write and cannot move
// the shared cursor.
func TestPushItemsFencesStaleGeneration(t *testing.T) {
	n, hub := runtimeNode(t)
	dir := n.execution()
	old := dir.Connect(context.Background())
	n.logical = old
	const sid = "s-fence-gen"
	count := func() int { hub.mu.Lock(); defer hub.mu.Unlock(); return len(hub.items) }

	n.commitOutputCursor(sid, 10)
	if got := dir.Output().Items(sid).Value(); got != 10 {
		t.Fatalf("current cursor = %d, want 10", got)
	}
	dir.Connect(context.Background()) // replacement supersedes old
	if old.Current() {
		t.Fatal("old binding still current after replacement")
	}
	before := count()
	if err := n.pushItems(sid, nil, transcript.Span{From: 9, To: 11}); err != sessionexec.ErrStaleGeneration {
		t.Fatalf("stale push error = %v, want ErrStaleGeneration", err)
	}
	if count() != before {
		t.Fatal("stale push wrote a session.items batch")
	}
	n.commitOutputCursor(sid, 99) // stale commit must not move the cursor
	if got := dir.Output().Items(sid).Value(); got != 10 {
		t.Fatalf("cursor after stale commit = %d, want 10", got)
	}
}

// TestCatchUpStopsOnStaleGeneration: the first fenced page stops catchUp at once instead of paging the backlog.
func TestCatchUpStopsOnStaleGeneration(t *testing.T) {
	n, hub := runtimeNode(t)
	var logs bytes.Buffer
	n.logger = log.New(&logs, "", 0)
	dir := n.execution()
	n.logical = dir.Connect(context.Background()) // gen 1
	dir.Connect(context.Background())             // gen 2 replaces it

	sid := "s-catchup-fence"
	path := filepath.Join(t.TempDir(), sid+".jsonl")
	lines := make([]string, 501) // two 500-item pages
	for i := range lines {
		lines[i] = fmt.Sprintf(`{"type":"user","uuid":"u%05d","timestamp":"2026-12-18T00:00:00Z","message":{"role":"user","content":"m%d"}}`, i, i)
	}
	appendLines(t, path, lines...)
	f := transcript.NewFile(path)
	if _, err := f.Refresh(); err != nil {
		t.Fatal(err)
	}

	mu := n.pushLock(sid)
	mu.Lock()
	_, err := n.catchUp(sid, f, 0)
	mu.Unlock()
	if err != sessionexec.ErrStaleGeneration {
		t.Fatalf("catchUp error = %v, want ErrStaleGeneration", err)
	}
	if got := bytes.Count(logs.Bytes(), []byte("session output push fenced")); got != 1 {
		t.Fatalf("fence rejections = %d, want 1", got)
	}
	if len(hub.items) != 0 {
		t.Fatalf("stale catchUp wrote %d batches, want 0", len(hub.items))
	}
}

// TestRefreshForPageScopesTryLockByGeneration: a stale-generation holder does not take the same-owner TryLock fast path.
func TestRefreshForPageScopesTryLockByGeneration(t *testing.T) {
	n, _ := runtimeNode(t)
	dir := n.execution()
	stale := dir.Connect(context.Background())    // gen 1
	n.logical = dir.Connect(context.Background()) // gen 2 is current

	sid := "s-page-owner"
	path := filepath.Join(t.TempDir(), sid+".jsonl")
	appendLines(t, path, `{"type":"user","uuid":"u0","timestamp":"2026-12-18T00:00:00Z","message":{"role":"user","content":"before"}}`)
	f := transcript.NewFile(path)
	if _, err := f.Refresh(); err != nil {
		t.Fatal(err)
	}
	before := f.LastSeq()

	holder := dir.Output().LockFor(sid, stale.Generation())
	holder.Lock() // the replaced generation is mid-catch-up
	appendLines(t, path, `{"type":"user","uuid":"u1","timestamp":"2026-12-18T00:00:01Z","message":{"role":"user","content":"after"}}`)
	done := make(chan any, 1)
	go func() { done <- n.refreshForPage(sid, f) }()
	requireFullItemBlocked(t, done) // must not take the owner-less warm fast path
	holder.Unlock()
	select {
	case res := <-done:
		if err, ok := res.(error); ok && err != nil {
			t.Fatalf("refreshForPage: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("refreshForPage deadlocked behind the stale holder")
	}
	if f.LastSeq() <= before {
		t.Fatalf("page stayed stale: LastSeq=%d, want > %d", f.LastSeq(), before)
	}
}
