//go:build !node_shard || node_t3codebridge

package node

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// t3codeStartedWaiting starts a waiting session on a node using the fake T3 Code, sends its first message, and has
// T3 Code list the thread it started (thr-new): the session's id once the list shows the thread under it.
func t3codeStartedWaiting(t *testing.T) (*fakeT3Code, *Node, string) {
	t.Helper()
	f := newFakeT3Code(t)
	n := startT3CodeTitles(t, f)

	raw, err := nodeCall(t, n, "session.start", map[string]any{"cwd": "/code/demo/src", "launcher": "claude"})
	if err != nil {
		t.Fatalf("a start with no first message: %v", err)
	}
	var started struct {
		Session proto.Session `json:"session"`
	}
	_ = json.Unmarshal(raw, &started)
	sid := started.Session.SessionID
	if !strings.HasPrefix(sid, t3codeWaitingPrefix) {
		t.Fatalf("waiting session = %+v", started.Session)
	}
	if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": sid, "text": "Hello T3", "client_msg_id": "first-1"}); err != nil {
		t.Fatalf("the first message: %v", err)
	}
	f.mu.Lock()
	f.threads = append(t3codeFakeThreads(), t3codeFakeStarted())
	f.mu.Unlock()
	t3codeListedUnder(t, n, sid, "the thread under the waiting session's id")
	return f, n, sid
}

// t3codeFakeStarted is the thread the fake T3 Code started with the first message.
func t3codeFakeStarted() map[string]any {
	return map[string]any{"threadId": "thr-new", "projectId": "proj-1", "title": "Hello T3",
		"status": "idle", "providerInstanceId": "claudeAgent", "model": "claude-sonnet", "runtimeMode": "full-access",
		"interactionMode": "default", "itemCount": 1, "updatedAt": "2026-11-20T11:00:00.000Z"}
}

// t3codeListedUnder waits until the node lists thr-new under sid, and not under its own id.
func t3codeListedUnder(t *testing.T, n *Node, sid, what string) {
	t.Helper()
	waitFor(t, what, func() bool {
		m := listed(t, n)
		return m[sid].Title == "Hello T3" && m["t3code-thr-new"].SessionID == ""
	})
}

// t3codeRefreshed waits for two more thread lists of the fake T3 Code: one refresh began after the call and ended.
func t3codeRefreshed(t *testing.T, f *fakeT3Code) {
	t.Helper()
	f.mu.Lock()
	calls := f.listCalls
	f.mu.Unlock()
	waitFor(t, "two more refreshes", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.listCalls >= calls+2 })
}

// t3codeKept is what the node's t3code-waiting.json holds.
func t3codeKept(t *testing.T, n *Node) t3codeWaitingFileBody {
	t.Helper()
	var body t3codeWaitingFileBody
	raw, err := os.ReadFile(filepath.Join(n.runtimeHost.dataDir, t3codeWaitingFile))
	if err != nil {
		t.Fatalf("reading %s: %v", t3codeWaitingFile, err)
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("%s = %s: %v", t3codeWaitingFile, raw, err)
	}
	return body
}

// A thread started from a waiting session stays under the waiting session's id when the bridge restarts (as it does
// when the node updates or T3 Code's server restarts): what points at that id, such as a task's linked Agent, still finds
// it. Once T3 Code no longer lists the thread, the file forgets it.
func TestT3CodeWaitingSessionKeepsItsIDAcrossABridgeRestart(t *testing.T) {
	f, n, sid := t3codeStartedWaiting(t)
	if body := t3codeKept(t, n); len(body.Sessions) != 1 || body.Sessions[0].SessionID != sid || body.Sessions[0].ThreadID != "thr-new" ||
		body.Sessions[0].ProjectID != "proj-1" {
		t.Fatalf("kept = %+v, want %s on thr-new in proj-1", body, sid)
	}

	// The bridge restarts: the new one lists the thread under the same id, and a message to that id goes to the thread.
	n.runtimeHost.setT3CodeBridge(false)
	n.runtimeHost.setT3CodeBridge(true)
	t3codeRefreshed(t, f)
	t3codeListedUnder(t, n, sid, "the thread under the waiting session's id after the restart")
	if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": sid, "text": "and the tests", "client_msg_id": "next-1"}); err != nil {
		t.Fatalf("a message after the restart: %v", err)
	}
	f.mu.Lock()
	if len(f.starts) != 1 || len(f.sends) != 1 || f.sends[0] != "thr-new and the tests" {
		t.Errorf("starts = %q, sends = %q; want one start and the message sent to thr-new", f.starts, f.sends)
	}
	// T3 Code no longer lists the thread (archived): the session goes, and the file forgets it.
	f.threads = t3codeFakeThreads()
	f.mu.Unlock()
	waitFor(t, "the archived thread's session gone", func() bool { return listed(t, n)[sid].SessionID == "" })
	waitFor(t, "the file forgetting it", func() bool { return len(t3codeKept(t, n).Sessions) == 0 })
}

// The bridge lists the newest t3codeListMost threads. A list cut short there leaves out older threads that are still in
// T3 Code: a waiting session whose thread is past the cap is kept, through a restart too, and its thread comes back under
// its id once it is listed again.
func TestT3CodeWaitingSessionOutlivesAThreadListCutShort(t *testing.T) {
	f, n, sid := t3codeStartedWaiting(t)
	newer := t3codeFakeThreads()
	for i := len(newer); i < t3codeListMost; i++ {
		newer = append(newer, map[string]any{"threadId": fmt.Sprintf("thr-n%03d", i), "projectId": "proj-1",
			"title": fmt.Sprintf("Newer %d", i), "status": "idle", "providerInstanceId": "claudeAgent", "model": "claude-sonnet",
			"runtimeMode": "full-access", "interactionMode": "default", "itemCount": 1, "updatedAt": "2026-11-21T10:00:00.000Z"})
	}
	f.mu.Lock()
	f.threads = append(slices.Clone(newer), t3codeFakeStarted()) // newest first: thr-new is the one past the cap
	f.mu.Unlock()
	waitFor(t, "the newer threads listed", func() bool { return listed(t, n)["t3code-thr-n299"].SessionID != "" })
	if m := listed(t, n); m[sid].SessionID != "" || m["t3code-thr-new"].SessionID != "" {
		t.Fatalf("past the cap, thr-new is listed as %q / %q", m[sid].SessionID, m["t3code-thr-new"].SessionID)
	}
	if body := t3codeKept(t, n); len(body.Sessions) != 1 || body.Sessions[0].SessionID != sid {
		t.Fatalf("past the cap, kept = %+v; want %s", body, sid)
	}
	// Messages to it still go to its thread.
	if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": sid, "text": "still there", "client_msg_id": "past-1"}); err != nil {
		t.Fatalf("a message past the cap: %v", err)
	}

	n.runtimeHost.setT3CodeBridge(false)
	n.runtimeHost.setT3CodeBridge(true)
	t3codeRefreshed(t, f)
	if body := t3codeKept(t, n); len(body.Sessions) != 1 || body.Sessions[0].SessionID != sid {
		t.Fatalf("restarted past the cap, kept = %+v; want %s", body, sid)
	}

	f.mu.Lock()
	f.threads = append([]map[string]any{t3codeFakeStarted()}, newer...) // newest again
	if len(f.sends) != 1 || f.sends[0] != "thr-new still there" {
		t.Errorf("sends = %q, want the message past the cap sent to thr-new", f.sends)
	}
	f.mu.Unlock()
	t3codeListedUnder(t, n, sid, "the thread back under the waiting session's id")
}

// What the file holds is taken only as a started waiting session of this bridge: a waiting session's id, a thread, and
// one session per thread. A file that cannot be read is left as it is, and nothing is written over it; one that does not
// parse keeps nothing. Neither is fatal, and no file is made while there is nothing to keep.
func TestT3CodeLoadWaitingTakesOnlyStartedWaitingSessions(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, t3codeWaitingFile)
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	read := func() string {
		t.Helper()
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	load := func() *t3codeBridge {
		b := newT3CodeBridge(nil, nil, t.Logf)
		b.SetWaitFileForTest(file)
		b.LoadWaitingForTest()
		return b
	}

	write(`{"sessions":[
		{"session_id":"t3code-new-11111111-1111-4111-8111-111111111111","thread_id":"thr-a","project_id":"proj-1","since":"2026-12-01T08:00:00Z"},
		{"session_id":"t3code-new-22222222-2222-4222-8222-222222222222","thread_id":"thr-a"},
		{"session_id":"t3code-thr-b","thread_id":"thr-b"},
		{"session_id":"t3code-new-33333333-3333-4333-8333-333333333333","thread_id":"  "},
		{"session_id":"t3code-new-bad id","thread_id":"thr-c"}
	]}`)
	b := load()
	const sid = "t3code-new-11111111-1111-4111-8111-111111111111"
	if len(b.WaitingForTest()) != 1 {
		t.Fatalf("waiting = %v, want only the first entry", b.WaitingForTest())
	}
	if w := b.WaitingForTest()[sid]; w == nil || w.ThreadForTest().ThreadID != "thr-a" || w.ThreadForTest().ProjectID != "proj-1" || !w.ListedForTest() {
		t.Fatalf("restored = %+v", w)
	}
	if opened := b.OpenedLockedForTest(); opened["thr-a"] != sid {
		t.Fatalf("opened = %v", opened)
	}
	if b.ThreadOfForTest()[sid] != "thr-a" { // before the first refresh, a message to it goes to its thread
		t.Fatalf("threadOf = %v", b.ThreadOfForTest())
	}
	// Nothing changed since the read: nothing is written back.
	before := read()
	b.KeepWaitingForTest()
	if after := read(); after != before {
		t.Fatalf("an unchanged set was rewritten: %s", after)
	}

	// A file that does not parse keeps nothing, and is replaced only at a change.
	for _, bad := range []string{`not json`, `{"sessions":"x"}`} {
		write(bad)
		b := load()
		if len(b.WaitingForTest()) != 0 {
			t.Fatalf("%q restored %v", bad, b.WaitingForTest())
		}
		if b.KeepWaitingForTest(); read() != bad {
			t.Fatalf("%q was rewritten with no change: %s", bad, read())
		}
	}

	// No file: none is made while there is nothing to keep.
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if b := load(); len(b.WaitingForTest()) != 0 {
		t.Fatalf("no file restored %v", b.WaitingForTest())
	} else if b.KeepWaitingForTest(); fileExists(file) {
		t.Fatal("a file was made with nothing to keep")
	}

	// A file that cannot be read (here a folder in its place) is left as it is: the bridge keeps nothing over it.
	if err := os.Mkdir(file, 0o700); err != nil {
		t.Fatal(err)
	}
	unread := load()
	unread.WaitingForTest()["t3code-new-44444444-4444-4444-8444-444444444444"] = newT3CodeWaitingForTest(t3codeThreadListed{ThreadID: "thr-d"})
	if unread.KeepWaitingForTest(); unread.WaitFileForTest() != "" || unread.KeptForTest() != "" {
		t.Fatalf("an unreadable file was written over: waitFile %q, kept %q", unread.WaitFileForTest(), unread.KeptForTest())
	}
	if st, err := os.Stat(file); err != nil || !st.IsDir() {
		t.Fatalf("the unreadable file was replaced: %v %v", st, err)
	}

	none := newT3CodeBridge(nil, nil, t.Logf) // no runtime socket, so no file at all
	none.LoadWaitingForTest()
	none.KeepWaitingForTest()
	if len(none.WaitingForTest()) != 0 {
		t.Fatal("a bridge with no file restored sessions")
	}
}
