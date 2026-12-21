//go:build !node_shard || node_t3codebridge

package node

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// t3codeFakeQueued is a queued message in the fake T3 Code: its run and its text.
type t3codeFakeQueued struct{ run, text string }

// t3codeFakeActive reports whether a thread in status runs a turn (T3 Code's active run statuses).
func t3codeFakeActive(status string) bool {
	return slices.Contains([]string{"preparing", "starting", "running", "waiting"}, status)
}

// statusLocked is the listed status of thread tid ("" for one not listed). f.mu held.
func (f *fakeT3Code) statusLocked(tid string) string {
	threads := f.threads
	if threads == nil {
		threads = t3codeFakeThreads()
	}
	if i := slices.IndexFunc(threads, func(th map[string]any) bool { return th["threadId"] == tid }); i >= 0 {
		return fmt.Sprint(threads[i]["status"])
	}
	return ""
}

// queueTool answers t3_queue as T3 Code 0.1.11 does: list (texts cut at 1,000 characters), read (16,000) and cancel,
// which holds to the caller's mode ceiling and fails once the run is no longer queued.
func (f *fakeT3Code) queueTool(w http.ResponseWriter, id json.RawMessage, args map[string]any, fullAccess bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	tid, _ := args["threadId"].(string)
	run, _ := args["queuedRunId"].(string)
	entry := func(q t3codeFakeQueued, most int) map[string]any {
		r := []rune(q.text)
		return map[string]any{"queuedRunId": q.run, "text": string(r[:min(len(r), most)]), "truncated": len(r) > most}
	}
	queue := f.queue[tid]
	at := slices.IndexFunc(queue, func(q t3codeFakeQueued) bool { return q.run == run })
	switch args["action"] {
	case "list":
		items := []map[string]any{}
		for _, q := range queue {
			items = append(items, entry(q, 1000))
		}
		writeT3Tool(w, id, map[string]any{"items": items, "nextCursor": nil})
	case "read":
		if at < 0 {
			writeT3Failure(w, id, "invalid_request", "The queued message was not found.")
			return
		}
		writeT3Tool(w, id, entry(queue[at], 16000))
	case "cancel":
		threads := f.threads
		if threads == nil {
			threads = t3codeFakeThreads()
		}
		mode := ""
		if i := slices.IndexFunc(threads, func(th map[string]any) bool { return th["threadId"] == tid }); i >= 0 {
			mode = fmt.Sprint(threads[i]["runtimeMode"])
		}
		if !fullAccess && !t3codeWithinCeiling(mode) {
			writeT3Failure(w, id, "runtime_mode_escalation_denied", "Thread "+tid+" runs in "+mode+"/default, above this caller's approval-required/default limit.")
			return
		}
		if at < 0 {
			writeT3Failure(w, id, "orchestration_error", "The run is no longer queued.")
			return
		}
		if f.failCancelRun != "" && run == f.failCancelRun {
			writeT3Failure(w, id, "internal_error", "temporary backend error")
			return
		}
		f.queue[tid] = slices.Delete(slices.Clone(queue), at, at+1)
		f.queueOps = append(f.queueOps, fmt.Sprintf("cancel %s %s %s", map[bool]string{true: "full", false: "mcp"}[fullAccess], tid, run))
		writeT3Tool(w, id, map[string]any{"sequence": 1})
	default:
		writeT3Failure(w, id, "invalid_request", "Unsupported action.")
	}
}

// t3codeQueueTables are the tables of T3 Code 0.1.11's state database the bridge reads a queue's runs from (the columns
// it reads).
const t3codeQueueTables = `CREATE TABLE orchestration_v2_projection_runs (run_id TEXT PRIMARY KEY, thread_id TEXT NOT NULL,
  status TEXT NOT NULL, payload_json TEXT NOT NULL);
CREATE TABLE orchestration_v2_projection_messages (message_id TEXT PRIMARY KEY, thread_id TEXT NOT NULL, role TEXT NOT NULL,
  payload_json TEXT NOT NULL);`

// t3codeQueueDB writes the fake T3 Code's state database beside its runtime state (useFakeT3Code) and returns its path.
func t3codeQueueDB(t *testing.T) string {
	t.Helper()
	db := filepath.Join(os.Getenv("T3CODE_HOME"), "userdata", t3codeStateDB)
	sqliteWrite(t, db, t3codeQueueTables)
	return db
}

// t3codeQueuedRow adds a queued run of thread to db, held or not, whose message has the extra fields in message
// (attachments, context, a delegated task's result…).
func t3codeQueuedRow(t *testing.T, db, thread, run string, held bool, message map[string]any) {
	t.Helper()
	msg := "message:" + run
	runPayload, _ := json.Marshal(map[string]any{"id": run, "threadId": thread, "status": "queued", "userMessageId": msg, "queueHeld": held})
	m := map[string]any{"id": msg, "threadId": thread, "role": "user", "text": "synthetic", "createdBy": "agent", "creationSource": "server"}
	for k, v := range message {
		m[k] = v
	}
	msgPayload, _ := json.Marshal(m)
	sqliteWrite(t, db, fmt.Sprintf(`INSERT INTO orchestration_v2_projection_runs VALUES ('%s', '%s', 'queued', '%s');
INSERT INTO orchestration_v2_projection_messages VALUES ('%s', '%s', 'user', '%s');`, run, thread, runPayload, msg, thread, msgPayload))
}

// t3codeQueueThreads: thr-1 runs a turn, thr-3 was stopped, both at full access, above the bridge's ceiling; thr-4 was
// stopped at approval-required.
func t3codeQueueThreads() []map[string]any {
	return []map[string]any{
		{"threadId": "thr-1", "projectId": "proj-1", "title": "Tidy the build", "status": "running", "latestRunId": "run-1",
			"providerInstanceId": "claudeAgent", "model": "claude-sonnet", "runtimeMode": "full-access",
			"interactionMode": "default", "itemCount": 5, "updatedAt": "2026-11-20T10:00:00.000Z"},
		{"threadId": "thr-3", "projectId": "proj-1", "title": "Write the notes", "status": "interrupted", "latestRunId": "run-3",
			"providerInstanceId": "claudeAgent", "model": "claude-sonnet", "runtimeMode": "full-access",
			"interactionMode": "default", "itemCount": 4, "updatedAt": "2026-11-20T09:30:00.000Z"},
		{"threadId": "thr-4", "projectId": "proj-1", "title": "Check the links", "status": "interrupted", "latestRunId": "run-4",
			"providerInstanceId": "codex", "model": "gpt-5", "runtimeMode": "approval-required",
			"interactionMode": "default", "itemCount": 4, "updatedAt": "2026-11-20T09:00:00.000Z"},
	}
}

// startT3CodeQueue runs a node on the engine T3 Code with f, and waits for f's threads to be listed.
func startT3CodeQueue(t *testing.T, f *fakeT3Code) *Node {
	t.Helper()
	useFakeT3Code(t, f)
	n, _ := runtimeNode(t)
	if _, err := nodeCall(t, n, "engine.use", map[string]any{"engine": proto.EngineT3Code}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.runtimeHost.setT3CodeBridge(false) })
	waitFor(t, "T3 Code threads listed", func() bool {
		m := listed(t, n)
		return m["t3code-thr-1"].SessionID != "" && m["t3code-thr-3"].SessionID != "" && m["t3code-thr-4"].SessionID != ""
	})
	return n
}

func (f *fakeT3Code) ops() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.queueOps)
}

// A thread's queued messages in T3 Code are listed on its row, as the apps' queue strip shows them: a running thread's,
// and a stopped thread's held ones; a message of pictures only as "", a long one cut as T3 Code lists it. The rows take
// Send now. A queue that empties leaves the row.
func TestT3CodeQueueListedOnTheRow(t *testing.T) {
	long := strings.Repeat("word ", 240) // 1,200 characters: T3 Code lists the first 1,000
	f := newFakeT3Code(t)
	f.threads = t3codeQueueThreads()
	f.queue = map[string][]t3codeFakeQueued{
		"thr-1": {{"run-q1", "run the tests too"}, {"run-q2", "Ultrathink:\n" + t3codeAttachmentOnly}, {"run-q3", long}},
		"thr-3": {{"run-q4", "after the stop"}},
	}
	n := startT3CodeQueue(t, f)
	waitFor(t, "the queues on the rows", func() bool {
		m := listed(t, n)
		return len(m["t3code-thr-1"].Queued) == 3 && len(m["t3code-thr-3"].Queued) == 1
	})
	m := listed(t, n)
	if want := []string{"run the tests too", "", long[:1000] + "…"}; !slices.Equal(m["t3code-thr-1"].Queued, want) {
		t.Errorf("thr-1 queued = %q, want %q", m["t3code-thr-1"].Queued, want)
	}
	if want := []string{"after the stop"}; !slices.Equal(m["t3code-thr-3"].Queued, want) {
		t.Errorf("thr-3 queued = %q, want %q", m["t3code-thr-3"].Queued, want)
	}
	if len(m["t3code-thr-4"].Queued) != 0 {
		t.Errorf("thr-4 queued = %q, want none", m["t3code-thr-4"].Queued)
	}
	if c := m["t3code-thr-3"].Capabilities; c == nil || c.QueueSendNow == nil || !*c.QueueSendNow {
		t.Errorf("thr-3 capabilities = %+v, want queue_send_now", c)
	}

	f.mu.Lock()
	f.queue["thr-3"] = nil // sent from T3 Code
	f.mu.Unlock()
	waitFor(t, "the emptied queue gone from the row", func() bool { return len(listed(t, n)["t3code-thr-3"].Queued) == 0 })
}

// Send now on a thread running a turn whose queue is not held interrupts that turn without stop: T3 Code starts the
// queue's head as the next turn. Nothing is taken out of the queue or sent again.
func TestT3CodeSendNowWhileRunningInterruptsTheTurn(t *testing.T) {
	f := newFakeT3Code(t)
	f.threads = t3codeQueueThreads()
	f.queue = map[string][]t3codeFakeQueued{"thr-1": {{"run-q1", "run the tests too"}}}
	n := startT3CodeQueue(t, f)
	db := t3codeQueueDB(t)
	t3codeQueuedRow(t, db, "thr-1", "run-q1", false, nil)

	raw, err := nodeCall(t, n, "session.queue.send_now", map[string]any{"session_id": "t3code-thr-1"})
	if err != nil || !strings.Contains(string(raw), `"sent":true`) {
		t.Fatalf("send now = %s, %v", raw, err)
	}
	if want := []string{"interrupt thr-1 turn"}; !slices.Equal(f.ops(), want) {
		t.Errorf("T3 Code got %q, want %q", f.ops(), want)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(f.fullCalls, []string{"t3_thread_interrupt thr-1"}) { // above the bridge's ceiling: a full-access session
		t.Errorf("full-access calls = %q", f.fullCalls)
	}
}

// The same with no state database to read: a running turn is still interrupted without stop.
func TestT3CodeSendNowWhileRunningWithoutTheStateDatabase(t *testing.T) {
	f := newFakeT3Code(t)
	f.threads = t3codeQueueThreads()
	f.queue = map[string][]t3codeFakeQueued{"thr-1": {{"run-q1", "run the tests too"}}}
	n := startT3CodeQueue(t, f)
	if _, err := nodeCall(t, n, "session.queue.send_now", map[string]any{"session_id": "t3code-thr-1"}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"interrupt thr-1 turn"}; !slices.Equal(f.ops(), want) {
		t.Errorf("T3 Code got %q, want %q", f.ops(), want)
	}
}

// Stop keeps its meaning: t3_thread_interrupt with stop: true, T3 Code's thread.stop, which stops the thread's delegated
// tasks and holds its queue. Send now is what interrupts without it.
func TestT3CodeStopStillStopsTheThread(t *testing.T) {
	f := newFakeT3Code(t)
	f.threads = t3codeQueueThreads()
	n := startT3CodeQueue(t, f)
	if _, err := nodeCall(t, n, "session.interrupt", map[string]any{"session_id": "t3code-thr-1"}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"interrupt thr-1 stop"}; !slices.Equal(f.ops(), want) {
		t.Errorf("Stop sent %q, want %q", f.ops(), want)
	}
}

// Send now on a stopped thread whose queue Stop held takes every queued message out first, then sends each again in
// order (the first starts a turn; the rest queue behind it, not held as nothing held is left). A message T3 Code cut
// in its list is read whole first. Above the bridge's ceiling, one full-access session does every cancel.
func TestT3CodeSendNowMovesAHeldQueueInOrder(t *testing.T) {
	long := strings.Repeat("line ", 300)
	f := newFakeT3Code(t)
	f.threads = t3codeQueueThreads()
	f.queue = map[string][]t3codeFakeQueued{"thr-3": {{"run-q1", "first"}, {"run-q2", long}, {"run-q3", "third"}}}
	n := startT3CodeQueue(t, f)
	db := t3codeQueueDB(t)
	for _, run := range []string{"run-q1", "run-q2", "run-q3"} {
		t3codeQueuedRow(t, db, "thr-3", run, true, nil)
	}

	raw, err := nodeCall(t, n, "session.queue.send_now", map[string]any{"session_id": "t3code-thr-3"})
	if err != nil || !strings.Contains(string(raw), `"sent":true`) {
		t.Fatalf("send now = %s, %v", raw, err)
	}
	want := []string{"cancel full thr-3 run-q1", "cancel full thr-3 run-q2", "cancel full thr-3 run-q3",
		"send thr-3 first", "send thr-3 " + long, "send thr-3 third"}
	if !slices.Equal(f.ops(), want) {
		t.Errorf("T3 Code got\n%q\nwant\n%q", f.ops(), want)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.pairings) != 1 || !strings.HasPrefix(f.pairings[0], "Persona send-now ") || !slices.Contains(f.revoked, "sess-full-1") {
		t.Errorf("pairings = %q, revoked = %q: want one full-access session for the send, revoked", f.pairings, f.revoked)
	}
}

// A held queue at approval-required moves with the bridge's own session; one held behind a turn that runs since (a
// message sent after the Stop started it) is taken out, sent again behind that turn, and the turn is interrupted
// without stop so they go now.
func TestT3CodeSendNowMovesAHeldQueueBehindARunningTurn(t *testing.T) {
	f := newFakeT3Code(t)
	f.threads = t3codeQueueThreads()
	f.queue = map[string][]t3codeFakeQueued{
		"thr-1": {{"run-q1", "held since the stop"}, {"run-q2", "queued after it"}},
		"thr-4": {{"run-q3", "check the README too"}},
	}
	n := startT3CodeQueue(t, f)
	db := t3codeQueueDB(t)
	t3codeQueuedRow(t, db, "thr-1", "run-q1", true, nil)
	t3codeQueuedRow(t, db, "thr-1", "run-q2", true, nil)
	t3codeQueuedRow(t, db, "thr-4", "run-q3", true, nil)

	if _, err := nodeCall(t, n, "session.queue.send_now", map[string]any{"session_id": "t3code-thr-1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeCall(t, n, "session.queue.send_now", map[string]any{"session_id": "t3code-thr-4"}); err != nil {
		t.Fatal(err)
	}
	want := []string{"cancel full thr-1 run-q1", "cancel full thr-1 run-q2", "send thr-1 held since the stop",
		"send thr-1 queued after it", "interrupt thr-1 turn",
		"cancel mcp thr-4 run-q3", "send thr-4 check the README too"}
	if !slices.Equal(f.ops(), want) {
		t.Errorf("T3 Code got\n%q\nwant\n%q", f.ops(), want)
	}
}

// A held queue Persona cannot move whole is refused, nothing taken out or sent, with a line saying to send it from
// T3 Code: a message with pictures or files, with context references, of pictures only, one T3 Code queued itself
// (a delegated task's result); and a held queue the bridge cannot check (no state database). A thread with nothing
// queued is refused with nothing_queued.
func TestT3CodeSendNowRefusesWhatItCannotMove(t *testing.T) {
	cases := []struct {
		name, text string
		message    map[string]any
	}{
		{"pictures", "look at this", map[string]any{"attachments": []map[string]any{{"type": "image", "id": "img-1", "name": "a.png"}}}},
		{"context", "see [notes.md](t3-context://v1/file/ctx-1)", map[string]any{"context": map[string]any{"version": 1,
			"records": []map[string]any{{"contextId": "ctx-1", "kind": "file"}}}}},
		{"pictures only", t3codeAttachmentOnly, nil},
		{"a delegated task's result", "the task finished", map[string]any{"delegatedCompletion": map[string]any{"taskId": "task-1"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeT3Code(t)
			f.threads = t3codeQueueThreads()
			f.queue = map[string][]t3codeFakeQueued{"thr-3": {{"run-q1", "first"}, {"run-q2", c.text}}}
			n := startT3CodeQueue(t, f)
			db := t3codeQueueDB(t)
			t3codeQueuedRow(t, db, "thr-3", "run-q1", true, nil)
			t3codeQueuedRow(t, db, "thr-3", "run-q2", true, c.message)
			_, err := nodeCall(t, n, "session.queue.send_now", map[string]any{"session_id": "t3code-thr-3"})
			if code, data := refusalOf(t, err); code != "t3code_send_now_unmovable" || data["delivered"] != "none" {
				t.Errorf("refusal = %s %v, want t3code_send_now_unmovable, nothing delivered", code, data)
			}
			f.mu.Lock()
			left := len(f.queue["thr-3"])
			f.mu.Unlock()
			if len(f.ops()) != 0 || left != 2 {
				t.Errorf("T3 Code got %q, %d left queued: want nothing moved", f.ops(), left)
			}
		})
	}

	t.Run("no state database", func(t *testing.T) {
		f := newFakeT3Code(t)
		f.threads = t3codeQueueThreads()
		f.queue = map[string][]t3codeFakeQueued{"thr-3": {{"run-q1", "first"}}}
		n := startT3CodeQueue(t, f)
		_, err := nodeCall(t, n, "session.queue.send_now", map[string]any{"session_id": "t3code-thr-3"})
		if code, _ := refusalOf(t, err); code != "t3code_send_now_unchecked" || len(f.ops()) != 0 {
			t.Errorf("refusal = %s, T3 Code got %q: want t3code_send_now_unchecked, nothing moved", code, f.ops())
		}
	})

	t.Run("nothing queued", func(t *testing.T) {
		f := newFakeT3Code(t)
		f.threads = t3codeQueueThreads()
		n := startT3CodeQueue(t, f)
		_, err := nodeCall(t, n, "session.queue.send_now", map[string]any{"session_id": "t3code-thr-1"})
		if code, _ := refusalOf(t, err); code != "nothing_queued" || len(f.ops()) != 0 {
			t.Errorf("refusal = %s, T3 Code got %q: want nothing_queued, nothing done", code, f.ops())
		}
	})

	t.Run("too long for read", func(t *testing.T) {
		f := newFakeT3Code(t)
		f.threads = t3codeQueueThreads()
		tooLong := strings.Repeat("x", 16001)
		f.queue = map[string][]t3codeFakeQueued{"thr-3": {{"run-q1", tooLong}}}
		n := startT3CodeQueue(t, f)
		db := t3codeQueueDB(t)
		t3codeQueuedRow(t, db, "thr-3", "run-q1", true, nil)
		_, err := nodeCall(t, n, "session.queue.send_now", map[string]any{"session_id": "t3code-thr-3"})
		if code, _ := refusalOf(t, err); code != "t3code_send_now_unmovable" || len(f.ops()) != 0 {
			t.Errorf("refusal = %s, T3 Code got %q: want t3code_send_now_unmovable, nothing moved", code, f.ops())
		}
	})

	t.Run("context link past 1000 chars", func(t *testing.T) {
		f := newFakeT3Code(t)
		f.threads = t3codeQueueThreads()
		text := strings.Repeat("a", 1050) + " [doc](t3-context://v1/file/ctx-9)"
		f.queue = map[string][]t3codeFakeQueued{"thr-3": {{"run-q1", text}}}
		n := startT3CodeQueue(t, f)
		db := t3codeQueueDB(t)
		t3codeQueuedRow(t, db, "thr-3", "run-q1", true, nil)
		_, err := nodeCall(t, n, "session.queue.send_now", map[string]any{"session_id": "t3code-thr-3"})
		if code, _ := refusalOf(t, err); code != "t3code_send_now_unmovable" || len(f.ops()) != 0 {
			t.Errorf("refusal = %s, T3 Code got %q: want t3code_send_now_unmovable, nothing moved", code, f.ops())
		}
	})

	t.Run("access denied above ceiling", func(t *testing.T) {
		f := newFakeT3Code(t)
		f.threads = t3codeQueueThreads()
		f.noPairing = true
		f.queue = map[string][]t3codeFakeQueued{"thr-3": {{"run-q1", "first"}}}
		n := startT3CodeQueue(t, f)
		db := t3codeQueueDB(t)
		t3codeQueuedRow(t, db, "thr-3", "run-q1", true, nil)
		_, err := nodeCall(t, n, "session.queue.send_now", map[string]any{"session_id": "t3code-thr-3"})
		if code, _ := refusalOf(t, err); code != "t3code_send_now_access" || len(f.ops()) != 0 {
			t.Errorf("refusal = %s, T3 Code got %q: want t3code_send_now_access, nothing moved", code, f.ops())
		}
	})
}

// Partial failures during a held-queue cancel or re-send return send_now_in_doubt (delivered: "unknown") rather than
// reordering messages behind remaining held runs or claiming success.
func TestT3CodeSendNowPartialFailuresReturnInDoubt(t *testing.T) {
	t.Run("transient cancel failure stops before re-sending behind held tail", func(t *testing.T) {
		f := newFakeT3Code(t)
		f.threads = t3codeQueueThreads()
		f.queue = map[string][]t3codeFakeQueued{"thr-3": {{"run-q1", "first"}, {"run-q2", "second"}, {"run-q3", "third"}}}
		f.failCancelRun = "run-q2"
		n := startT3CodeQueue(t, f)
		db := t3codeQueueDB(t)
		for _, run := range []string{"run-q1", "run-q2", "run-q3"} {
			t3codeQueuedRow(t, db, "thr-3", run, true, nil)
		}
		_, err := nodeCall(t, n, "session.queue.send_now", map[string]any{"session_id": "t3code-thr-3"})
		if code, data := refusalOf(t, err); code != "send_now_in_doubt" || data["delivered"] != "unknown" {
			t.Errorf("err = %s %v, want send_now_in_doubt with delivered=unknown", code, data)
		}
		want := []string{"cancel full thr-3 run-q1"}
		if !slices.Equal(f.ops(), want) {
			t.Errorf("T3 Code got %q, want %q (must not re-send behind remaining held runs)", f.ops(), want)
		}
	})

	t.Run("re-send failure returns send_now_in_doubt", func(t *testing.T) {
		f := newFakeT3Code(t)
		f.threads = t3codeQueueThreads()
		f.queue = map[string][]t3codeFakeQueued{"thr-3": {{"run-q1", "first"}, {"run-q2", "second"}}}
		f.failSendSubstr = "second"
		n := startT3CodeQueue(t, f)
		db := t3codeQueueDB(t)
		t3codeQueuedRow(t, db, "thr-3", "run-q1", true, nil)
		t3codeQueuedRow(t, db, "thr-3", "run-q2", true, nil)
		_, err := nodeCall(t, n, "session.queue.send_now", map[string]any{"session_id": "t3code-thr-3"})
		if code, data := refusalOf(t, err); code != "send_now_in_doubt" || data["delivered"] != "unknown" {
			t.Errorf("err = %s %v, want send_now_in_doubt with delivered=unknown", code, data)
		}
	})

	t.Run("stale approval-required mode falls back to full-access on escalation denied", func(t *testing.T) {
		f := newFakeT3Code(t)
		f.threads = t3codeQueueThreads()
		f.queue = map[string][]t3codeFakeQueued{"thr-4": {{"run-q1", "first"}}}
		n := startT3CodeQueue(t, f)
		db := t3codeQueueDB(t)
		t3codeQueuedRow(t, db, "thr-4", "run-q1", true, nil)
		// Flip thr-4 to full-access on the server without waiting for the bridge's next refresh.
		f.mu.Lock()
		for _, th := range f.threads {
			if th["threadId"] == "thr-4" {
				th["runtimeMode"] = "full-access"
			}
		}
		f.mu.Unlock()
		raw, err := nodeCall(t, n, "session.queue.send_now", map[string]any{"session_id": "t3code-thr-4"})
		if err != nil || !strings.Contains(string(raw), `"sent":true`) {
			t.Fatalf("send now = %s, %v", raw, err)
		}
		want := []string{"cancel full thr-4 run-q1", "send thr-4 first"}
		if !slices.Equal(f.ops(), want) {
			t.Errorf("T3 Code got %q, want %q", f.ops(), want)
		}
	})
}
