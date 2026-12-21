//go:build !node_shard || node_t3codebridge

package node

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// t3codeProviderThreadsTable is the table of T3 Code 0.1.11's state database the bridge reads.
const t3codeProviderThreadsTable = `CREATE TABLE orchestration_v2_projection_provider_threads (
  provider_thread_id TEXT PRIMARY KEY, thread_id TEXT, owner_node_id TEXT, provider TEXT NOT NULL,
  provider_session_id TEXT, status TEXT NOT NULL, first_run_ordinal INTEGER, last_run_ordinal INTEGER,
  updated_at TEXT NOT NULL, payload_json TEXT NOT NULL, driver TEXT, provider_instance_id TEXT);`

// t3codeStateDBIn writes an empty T3 Code state database in dir and returns its path.
func t3codeStateDBIn(t *testing.T, dir string) string {
	t.Helper()
	db := filepath.Join(dir, t3codeStateDB)
	sqliteWrite(t, db, t3codeProviderThreadsTable)
	return db
}

// t3codeProviderThread adds a provider thread of app thread thread to db: run by driver (instance), running native
// session native ("" while T3 Code does not know it yet), over runs first to last.
func t3codeProviderThread(t *testing.T, db, thread, driver, instance, native string, first, last int) {
	t.Helper()
	ref := map[string]any{"driver": driver, "nativeId": nil, "strength": nil}
	if native != "" {
		ref["nativeId"], ref["strength"] = native, "strong"
	}
	payload, _ := json.Marshal(map[string]any{"driver": driver, "providerInstanceId": instance, "appThreadId": thread,
		"nativeThreadRef": ref, "status": "idle", "firstRunOrdinal": first, "lastRunOrdinal": last})
	id := fmt.Sprintf("provider-thread:%s:%s:%d", driver, thread, first)
	sqliteWrite(t, db, fmt.Sprintf(`INSERT INTO orchestration_v2_projection_provider_threads
  (provider_thread_id, thread_id, provider, status, first_run_ordinal, last_run_ordinal, updated_at, payload_json, driver, provider_instance_id)
  VALUES ('%s', '%s', '%s', 'idle', %d, %d, '2026-12-04T10:00:00.000Z', '%s', '%s', '%s');`,
		id, thread, driver, first, last, payload, driver, instance))
}

// t3codeTranscript writes the Claude transcript T3 Code's Claude Code writes for a thread in /code/demo (entrypoint
// t3-code): a prompt and answer, padded past the size under which a transcript is not listed as not running.
func t3codeTranscript(t *testing.T, n *Node, id, answer string) {
	t.Helper()
	t.Cleanup(freshOffline)
	line := func(kind, uuid, msg string) string {
		return `{"type":"` + kind + `","uuid":"` + uuid + `","sessionId":"` + id + `","entrypoint":"t3-code","cwd":"/code/demo",` +
			`"timestamp":"2026-12-04T10:00:00Z","message":` + msg + `}`
	}
	writeTranscript(t, n.home, "/code/demo", id, time.Now().Add(-time.Minute),
		line("user", "u1", `{"role":"user","content":"Tidy the build please"}`),
		line("assistant", "a1", `{"role":"assistant","model":"claude-opus-5-5","content":[{"type":"text","text":"`+answer+`"}]}`),
		strings.Repeat(" ", 4096))
}

// A T3 thread on Claude is listed once: its Claude transcript is not listed again beside it as a session not running,
// nor is the transcript of the Claude session it ran before T3 Code replaced its provider thread (#26214): the row names
// both (aliases), so the manager shows no archive record under either. Its content is read from its transcript, and a
// message or a Resume addressed to the transcript (a page opened on it before, the assistant's record of it) goes to the
// thread instead of being refused. A Claude session no thread runs is still not T3 Code's to continue: refused, nothing
// sent.
func TestT3CodeClaudeThreadIsListedOnceAndTakesWhatIsSentToItsTranscript(t *testing.T) {
	const (
		earlier = "dddddddd-0000-4000-8000-0000000000e1" // the thread's Claude session before its latest one
		outside = "dddddddd-0000-4000-8000-0000000000e2" // a Claude session run in a terminal, no thread's
		answer  = "The build is tidy, from the transcript."
	)
	sqlite3WithJSON(t)
	f := newFakeT3Code(t)
	f.threads = []map[string]any{
		{"threadId": "thr-1", "projectId": "proj-1", "title": "Tidy the build", "status": "completed",
			"providerInstanceId": "claudeAgent", "model": "claude-opus-5-5", "runtimeMode": "full-access",
			"interactionMode": "default", "latestRunId": "run:thread:thr-1:ordinal:3", "itemCount": 5,
			"updatedAt": "2026-12-04T10:00:00.000Z"},
		{"threadId": "thr-2", "projectId": "proj-2", "title": "Docs", "status": "completed",
			"providerInstanceId": "codex", "model": "gpt-5", "runtimeMode": "approval-required",
			"interactionMode": "default", "latestRunId": "run:thread:thr-2:ordinal:1", "itemCount": 2,
			"updatedAt": "2026-12-04T09:00:00.000Z"},
	}
	useFakeT3Code(t, f)
	db := t3codeStateDBIn(t, filepath.Join(os.Getenv("T3CODE_HOME"), "userdata"))
	t3codeProviderThread(t, db, "thr-1", "claudeAgent", "claudeAgent", earlier, 1, 2)
	t3codeProviderThread(t, db, "thr-1", "claudeAgent", "claudeAgent", sdkSession, 3, 3)
	t3codeProviderThread(t, db, "thr-2", "codex", "codex", "019ae000-0000-7000-8000-000000000001", 1, 1)
	n, _ := runtimeNode(t)
	t3codeTranscript(t, n, sdkSession, answer)
	t3codeTranscript(t, n, earlier, "An answer of the run T3 Code rolled back.")
	t3codeTranscript(t, n, outside, "Run in a terminal.")
	useT3CodeEngine(t, n)

	waitFor(t, "thr-1 listed with its transcript", func() bool { return listed(t, n)["t3code-thr-1"].LastText == answer })
	freshOffline()
	got := listed(t, n)
	if s := got["t3code-thr-1"]; s.Title != "Tidy the build" || s.Host != proto.EngineT3Code || s.Agent != "claude" {
		t.Fatalf("thr-1 = %+v", s)
	}
	if _, twice := got[sdkSession]; twice {
		t.Fatal("the thread's Claude transcript is listed beside it as a session not running")
	}
	if _, twice := got[earlier]; twice {
		t.Fatal("the thread's earlier Claude session is listed beside it as a session not running")
	}
	thread := got["t3code-thr-1"]
	if a := thread.Aliases(); !slices.Equal(a, []string{sdkSession, earlier}) {
		t.Fatalf("thr-1's aliases = %q, want its transcript, then its earlier session", a)
	}
	if _, ok := got[outside]; !ok {
		t.Fatalf("a Claude session no thread runs is not listed: %v", got)
	}
	if _, ok := got["t3code-thr-2"]; !ok {
		t.Fatal("the Codex thread is not listed")
	}
	raw, err := nodeCall(t, n, "session.items", map[string]any{"session_id": "t3code-thr-1", "limit": 20})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), answer) {
		t.Fatalf("thr-1's content is not its transcript's: %s", raw)
	}

	if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": sdkSession, "text": "carry on", "client_msg_id": "m-1"}); err != nil {
		t.Fatalf("a message to the thread's transcript: %v", err)
	}
	raw, err = nodeCall(t, n, "session.start", map[string]any{"resume_session_id": sdkSession})
	if err != nil {
		t.Fatalf("a Resume of the thread's transcript: %v", err)
	}
	var res struct {
		Session proto.Session `json:"session"`
	}
	_ = json.Unmarshal(raw, &res)
	if res.Session.SessionID != "t3code-thr-1" {
		t.Fatalf("a Resume of the thread's transcript answered %s", raw)
	}
	_, err = nodeCall(t, n, "session.send", map[string]any{"session_id": outside, "text": "and you", "client_msg_id": "m-2"})
	if rpcCode(err) != notRunning {
		t.Fatalf("a message to a Claude session no thread runs: %v, want %s", err, notRunning)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sends) != 1 || f.sends[0] != "thr-1 carry on" || len(f.starts) != 0 {
		t.Fatalf("sends = %q starts = %q", f.sends, f.starts)
	}
}

// A T3 thread on Codex is listed once: the Codex thread it runs, whose rollout the node finds on this machine, is not
// listed again beside it as Codex history (read-only, not running): the row names it (codex_thread). The Codex thread's
// own sub-Agents hang off the T3 thread's row, its content stays T3 Code's, and a message to the thread still goes to
// the thread. A Codex thread no T3 thread runs is still listed as history, and so is one of a thread on Claude.
func TestT3CodeCodexThreadIsListedOnce(t *testing.T) {
	const (
		codexThread = "019ae000-0000-7000-8000-0000000000c1" // the Codex thread thr-2 runs
		codexSub    = "019ae000-0000-7000-8000-0000000000c2" // a sub-Agent it spawned
		earlier     = "019ae000-0000-7000-8000-0000000000c3" // the Codex thread thr-1 ran before it moved to Claude
		outside     = "019ae000-0000-7000-8000-0000000000c4" // a Codex thread run in a terminal, no thread's
	)
	sqlite3WithJSON(t)
	f := newFakeT3Code(t)
	f.threads = []map[string]any{
		{"threadId": "thr-1", "projectId": "proj-1", "title": "Tidy the build", "status": "completed",
			"providerInstanceId": "claudeAgent", "model": "claude-opus-5-5", "runtimeMode": "full-access",
			"interactionMode": "default", "latestRunId": "run:thread:thr-1:ordinal:2", "itemCount": 5,
			"updatedAt": "2026-12-04T10:00:00.000Z"},
		{"threadId": "thr-2", "projectId": "proj-2", "title": "Docs", "status": "completed",
			"providerInstanceId": "codex", "model": "gpt-5", "runtimeMode": "approval-required",
			"interactionMode": "default", "latestRunId": "run:thread:thr-2:ordinal:1", "itemCount": 2,
			"updatedAt": "2026-12-04T09:00:00.000Z"},
	}
	useFakeT3Code(t, f)
	db := t3codeStateDBIn(t, filepath.Join(os.Getenv("T3CODE_HOME"), "userdata"))
	t3codeProviderThread(t, db, "thr-1", "codex", "codex", earlier, 1, 1)
	t3codeProviderThread(t, db, "thr-1", "claudeAgent", "claudeAgent", sdkSession, 2, 2)
	t3codeProviderThread(t, db, "thr-2", "codex", "codex", codexThread, 1, 1)
	n, _ := runtimeNode(t)
	t3code := map[string]any{"originator": "T3 Code", "source": "vscode", "cwd": "/code/docs"}
	codexRollouts(t, n, map[string]map[string]any{
		codexThread: t3code,
		codexSub:    spawnedBy(codexThread, codexThread),
		earlier:     t3code,
		outside:     {"originator": "codex-tui", "cwd": "/w/else"},
	})
	t3codeTranscript(t, n, sdkSession, "The build is tidy.")
	useT3CodeEngine(t, n)

	// The Codex rows of the list by their thread.
	threads := func(got map[string]proto.Session) map[string]proto.Session {
		out := map[string]proto.Session{}
		for _, s := range got {
			if s.SourceThreadID != "" {
				out[s.SourceThreadID] = s
			}
		}
		return out
	}
	waitFor(t, "thr-2 listed and its sub-Agent under it", func() bool {
		return threads(listed(t, n))[codexSub].ParentSessionID == "t3code-thr-2"
	})
	got := listed(t, n)
	codex := threads(got)
	if s := got["t3code-thr-2"]; s.Title != "Docs" || s.Host != proto.EngineT3Code || s.Agent != "codex" || s.SourceKind != proto.SourceRuntime {
		t.Fatalf("thr-2 = %+v", s)
	}
	if s, twice := codex[codexThread]; twice {
		t.Fatalf("the thread's Codex thread is listed beside it: %s %s %s", s.SessionID, s.SourceKind, s.Status)
	}
	if s := codex[codexSub]; !s.IsSubagent || s.RootSessionID != "t3code-thr-2" {
		t.Errorf("the Codex thread's sub-Agent: parent %q root %q", s.ParentSessionID, s.RootSessionID)
	}
	for _, id := range []string{earlier, outside} {
		if s := codex[id]; s.SourceKind != "codex_history" {
			t.Errorf("Codex thread %s no T3 thread runs now is not listed as history: %+v", id, s)
		}
	}

	raw, err := nodeCall(t, n, "session.items", map[string]any{"session_id": "t3code-thr-2", "limit": 20})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "t3code:thr-2") {
		t.Fatalf("thr-2's content is not T3 Code's: %s", raw)
	}
	if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": "t3code-thr-2", "text": "carry on", "client_msg_id": "m-1"}); err != nil {
		t.Fatalf("a message to the thread: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sends) != 1 || f.sends[0] != "thr-2 carry on" || len(f.starts) != 0 {
		t.Fatalf("sends = %q starts = %q", f.sends, f.starts)
	}
}

// The bridge reads which Claude session each thread runs from T3 Code's state database: the latest provider thread of
// each, when it is Claude's (a Claude instance of any name) and knows its session, and the sessions of its earlier Claude
// provider threads, newest first (#26214); when it is Codex's and names a Codex thread, that thread. It reads the database again only when a thread's latest run or status
// changes; one it cannot read names none, said once in the log.
func TestT3CodeClaudeSessionsFromTheStateDatabase(t *testing.T) {
	const a, b, d, e, s = "aaaaaaaa-0000-4000-8000-000000000001", "bbbbbbbb-0000-4000-8000-000000000002",
		"dddddddd-0000-4000-8000-000000000004", "eeeeeeee-0000-4000-8000-000000000005", "ffffffff-0000-4000-8000-000000000006"
	sqlite3WithJSON(t)
	dir := t.TempDir()
	db := t3codeStateDBIn(t, dir)
	t3codeProviderThread(t, db, "thr-1", "claudeAgent", "claudeAgent", a, 1, 2)
	t3codeProviderThread(t, db, "thr-2", "codex", "codex", "019ae000-0000-7000-8000-000000000002", 1, 1)
	t3codeProviderThread(t, db, "thr-3", "claudeAgent", "claudeAgent", s, 1, 1) // then moved to Codex: none
	t3codeProviderThread(t, db, "thr-3", "codex", "codex", "019ae000-0000-7000-8000-000000000003", 2, 4)
	t3codeProviderThread(t, db, "thr-4", "claudeAgent", "claudeAgent", "", 1, 1) // its first run: no session yet
	t3codeProviderThread(t, db, "thr-5", "claudeAgent", "work", e, 1, 1)         // a Claude instance of the user's own
	t3codeProviderThread(t, db, "thr-6", "claudeAgent", "claudeAgent", "not a session id", 1, 1)
	t3codeProviderThread(t, db, "thr-8", "codex", "work-codex", "019ae000-0000-7000-8000-000000000008", 1, 1) // a Codex instance of the user's own
	t3codeProviderThread(t, db, "thr-9", "codex", "codex", "", 1, 1)                                          // its first run: no thread yet
	t3codeProviderThread(t, db, "thr-10", "codex", "codex", "not a thread id", 1, 1)
	// thr-7 ran three Claude sessions (its first run rolled back, later a Codex run between them, one of them twice):
	// the latest is its conversation, the others earlier, newest first, each once.
	const x, y, z = "0a000000-0000-4000-8000-00000000000a", "0b000000-0000-4000-8000-00000000000b", "0c000000-0000-4000-8000-00000000000c"
	t3codeProviderThread(t, db, "thr-7", "claudeAgent", "claudeAgent", x, 1, 1)
	t3codeProviderThread(t, db, "thr-7", "claudeAgent", "claudeAgent", y, 2, 3)
	t3codeProviderThread(t, db, "thr-7", "codex", "codex", "019ae000-0000-7000-8000-000000000007", 4, 4)
	t3codeProviderThread(t, db, "thr-7", "claudeAgent", "claudeAgent", x, 5, 5)
	t3codeProviderThread(t, db, "thr-7", "claudeAgent", "claudeAgent", z, 6, 8)
	t3codeProviderThread(t, db, "thr-7", "claudeAgent", "claudeAgent", "", 0, 0) // never ran: no session

	var logs []string
	br := newT3CodeBridgeForTest(db, func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) })
	threads := []t3codeThreadListed{
		{ThreadID: "thr-1", ProviderInstanceID: "claudeAgent", LatestRunID: "r2", Status: "completed"},
		{ThreadID: "thr-2", ProviderInstanceID: "codex", LatestRunID: "r1", Status: "completed"},
		{ThreadID: "thr-3", ProviderInstanceID: "codex", LatestRunID: "r4", Status: "completed"},
		{ThreadID: "thr-4", ProviderInstanceID: "claudeAgent", LatestRunID: "r1", Status: "starting"},
		{ThreadID: "thr-5", ProviderInstanceID: "work", LatestRunID: "r1", Status: "completed"},
		{ThreadID: "thr-6", ProviderInstanceID: "claudeAgent", LatestRunID: "r1", Status: "completed"},
		{ThreadID: "thr-7", ProviderInstanceID: "claudeAgent", LatestRunID: "r8", Status: "completed"},
		{ThreadID: "thr-8", ProviderInstanceID: "work-codex", LatestRunID: "r1", Status: "completed"},
		{ThreadID: "thr-9", ProviderInstanceID: "codex", LatestRunID: "r1", Status: "starting"},
		{ThreadID: "thr-10", ProviderInstanceID: "codex", LatestRunID: "r1", Status: "completed"},
	}
	ctx := context.Background()
	want := func(step string, got map[string]t3codeClaude, w map[string]t3codeClaude) {
		t.Helper()
		if !reflect.DeepEqual(got, w) {
			t.Fatalf("%s: %+v, want %+v", step, got, w)
		}
	}
	thr7 := newT3CodeClaude(z, []string{x, y}, "")
	// The Codex threads: thr-2's, thr-3's latest (it moved from Claude), thr-8's.
	codex := map[string]t3codeClaude{"thr-2": newT3CodeClaude("", nil, "019ae000-0000-7000-8000-000000000002"),
		"thr-3": newT3CodeClaude("", nil, "019ae000-0000-7000-8000-000000000003"), "thr-8": newT3CodeClaude("", nil, "019ae000-0000-7000-8000-000000000008")}
	with := func(m map[string]t3codeClaude) map[string]t3codeClaude {
		maps.Copy(m, codex)
		return m
	}
	want("first read", br.ClaudeSessionsForTest(ctx, threads), with(map[string]t3codeClaude{"thr-1": newT3CodeClaude(a, nil, ""), "thr-5": newT3CodeClaude(e, nil, ""), "thr-7": thr7}))

	// A new run of thr-1 on a new Claude session, and thr-4's session known: not read again while the list is the same…
	t3codeProviderThread(t, db, "thr-1", "claudeAgent", "claudeAgent", b, 3, 3)
	sqliteWrite(t, db, `UPDATE orchestration_v2_projection_provider_threads SET payload_json =
  json_set(payload_json, '$.nativeThreadRef.nativeId', '`+d+`') WHERE thread_id = 'thr-4';`)
	want("the same list", br.ClaudeSessionsForTest(ctx, threads), with(map[string]t3codeClaude{"thr-1": newT3CodeClaude(a, nil, ""), "thr-5": newT3CodeClaude(e, nil, ""), "thr-7": thr7}))
	// …and read again once it says so: thr-1's latest run (its earlier session now named), thr-4's status.
	threads[0].LatestRunID, threads[0].Status = "r3", "running"
	threads[3].Status = "running"
	want("a new run", br.ClaudeSessionsForTest(ctx, threads), with(map[string]t3codeClaude{"thr-1": newT3CodeClaude(b, []string{a}, ""),
		"thr-4": newT3CodeClaude(d, nil, ""), "thr-5": newT3CodeClaude(e, nil, ""), "thr-7": thr7}))

	// No thread listed: nothing read, none named.
	if got := br.ClaudeSessionsForTest(ctx, nil); got != nil {
		t.Fatalf("no thread: %v", got)
	}

	// A database it cannot read (gone, another schema): none named, and said once until a read works again.
	gone := newT3CodeBridgeForTest(filepath.Join(dir, "missing", t3codeStateDB), br.LogfForTest())
	if got := gone.ClaudeSessionsForTest(ctx, threads); got != nil {
		t.Fatalf("no database: %v", got)
	}
	threads[0].Status = "completed"
	if got := gone.ClaudeSessionsForTest(ctx, threads); got != nil || len(logs) != 1 {
		t.Fatalf("no database, again: %v, logs %q", got, logs)
	}
	other := filepath.Join(t.TempDir(), t3codeStateDB)
	sqliteWrite(t, other, `CREATE TABLE something_else (a TEXT);`)
	if got := newT3CodeBridgeForTest(other, br.LogfForTest()).ClaudeSessionsForTest(ctx, threads); got != nil || len(logs) != 2 {
		t.Fatalf("another schema: %v, logs %q", got, logs)
	}
	if got := newT3CodeBridgeForTest("", br.LogfForTest()).ClaudeSessionsForTest(ctx, threads); got != nil {
		t.Fatalf("no database known: %v", got)
	}
}

const (
	t3codeCallerClaude = "dddddddd-0000-4000-8000-0000000000c3" // the Claude session the thread runs
	t3codeCallerThread = "t3code-new-0b5c9a51-6f1e-4f0a-9d7c-3c1e2a4b5d6f"
)

// t3codeCallerNode is a node whose machine runs a T3 Code thread on Claude, in mode, listed by the T3 Code bridge with
// that Claude session as its transcript; the thread's claude is this test process, so a command line that dials the
// node from here is one the claude ran. server sets the pid T3 Code's server state names (this process's parent: the
// claude is the server's child).
func t3codeCallerNode(t *testing.T, mode string) (n *Node, ask func(map[string]any) map[string]any, refused func(map[string]any) string, server func(int)) {
	t.Helper()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no peer process here")
	}
	n, hub := runtimeNode(t)
	noPaneEnv(t)
	t.Cleanup(freshOffline) // the offline scan is the package's: the next test must not list this transcript
	home := t.TempDir()
	t.Setenv("T3CODE_HOME", home)
	server = func(pid int) {
		st, _ := json.Marshal(map[string]any{"version": 1, "pid": pid, "port": 1, "origin": "http://127.0.0.1:1"})
		if os.MkdirAll(filepath.Join(home, "userdata"), 0o755) != nil || os.WriteFile(filepath.Join(home, "userdata", "server-runtime.json"), st, 0o600) != nil {
			t.Fatal("writing the T3 server state")
		}
	}
	server(os.Getppid())
	writeTranscript(t, n.home, "/w/app", t3codeCallerClaude, time.Now(),
		`{"type":"user","uuid":"u1","timestamp":"2026-12-13T05:48:28Z","cwd":"/w/app","entrypoint":"t3-code","sessionId":"`+
			t3codeCallerClaude+`","permissionMode":"`+mode+`","message":{"role":"user","content":"count the open items"}}`,
		strings.Repeat(" ", 4096))
	fields := map[string]any{"sessionId": t3codeCallerClaude, "cwd": "/w/app", "kind": "interactive", "entrypoint": "t3-code"}
	if mark := sourceGeneration(os.Getpid()); mark != "" {
		fields["procStart"] = strings.TrimPrefix(strings.TrimPrefix(mark, "linux:"), "windows:")
	}
	writeClaudeProc(t, n.home, os.Getpid(), fields)
	hostEnd, bridgeEnd := net.Pipe() // in-process, as the bridge connects
	go n.runtimeHost.serveConn(context.Background(), hostEnd, "", "")
	bridge := runtimeOn(t, bridgeEnd, map[string]any{"runtime": t3codeRuntimeID, "name": "T3 Code", "agent": "codex", "version": "test",
		"caps": map[string]any{"send": true, "start": true}})
	_ = bridge.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{
		"session_id": t3codeCallerThread, "transcript": t3codeCallerClaude, "agent": "claude", "cwd": "/w/app", "status": "idle"}}})
	waitFor(t, "the thread's row names its transcript", func() bool { return n.runtimes.transcriptOf(t3codeCallerThread) == t3codeCallerClaude })
	ask, refused = mcpRelayChecked(t, n, hub)
	return n, ask, refused, server
}

// A command line under a T3 Code thread's claude calls as the thread, found by the node (the claude in the caller's
// lineage, a child of the T3 server, and the row naming its session): its A2A tools (a2a_report found no task while
// they went as the Claude session) and its to-do's Agent tools (todo_decisions was refused as from no Agent).
func TestT3CodeThreadCallsAsTheThread(t *testing.T) {
	_, ask, _, _ := t3codeCallerNode(t, "bypassPermissions")
	for _, name := range []string{"a2a_report", "a2a_get", "todo_decisions", "report_to_supervisor"} {
		if got := ask(map[string]any{"kind": "cli.call", "name": name, "args": map[string]any{}}); got["session_id"] != t3codeCallerThread || got["assistant"] != false {
			t.Errorf("%s went as %v (assistant %v), want the thread", name, got["session_id"], got["assistant"])
		}
	}
	for _, claimed := range []string{t3codeCallerThread, t3codeCallerClaude} { // its conversation, named either way
		if got := ask(map[string]any{"kind": "cli.call", "name": "a2a_get", "args": map[string]any{}, "session_id": claimed}); got["session_id"] != t3codeCallerThread {
			t.Errorf("claiming %s: went as %v", claimed, got["session_id"])
		}
	}
}

// What the thread sends carries its permission, attested for the thread and read from the Claude session it runs.
func TestT3CodeThreadSendCarriesItsSourcePermission(t *testing.T) {
	if sourceGeneration(os.Getpid()) == "" {
		t.Skip("kernel process generation unavailable")
	}
	for mode, class := range map[string]string{"bypassPermissions": peerModeBypass, "default": peerModePrompting} {
		_, ask, _, _ := t3codeCallerNode(t, mode)
		got := ask(map[string]any{"kind": "cli.call", "name": "a2a_send", "args": map[string]any{"text": "hi"}})
		raw, _ := json.Marshal(got["source_permission"])
		var p struct{ Session, Class string }
		if _ = json.Unmarshal(raw, &p); got["session_id"] != t3codeCallerThread || p.Session != t3codeCallerThread || p.Class != class {
			t.Errorf("%s: a2a_send went as %v with %s, want the thread's, class %s", mode, got["session_id"], raw, class)
		}
	}
}

// The node does not stretch the thread's identity: another session the caller names is refused; a claude that is not
// the T3 server's child (one in a terminal resuming the thread's session) has no Agent tools and its A2A calls go as
// its Claude session, as before; with two rows naming the session neither is it.
func TestT3CodeThreadIdentityStaysTheNodes(t *testing.T) {
	n, ask, refused, server := t3codeCallerNode(t, "bypassPermissions")
	a2aAs := func(claim string) map[string]any {
		return map[string]any{"kind": "cli.call", "name": "a2a_get", "args": map[string]any{}, "session_id": claim}
	}
	todo := map[string]any{"kind": "cli.call", "name": "todo_decisions", "args": map[string]any{}}
	if line := refused(a2aAs("t3code-another-thread")); !strings.Contains(line, `"is_error":true`) {
		t.Errorf("a claim of another session: %s", line)
	}
	server(os.Getpid())
	if line := refused(todo); !strings.Contains(line, `"is_error":true`) {
		t.Errorf("todo_decisions from a claude not the server's: %s", line)
	}
	if got := ask(a2aAs("")); got["session_id"] != t3codeCallerClaude {
		t.Errorf("a2a_get from a claude not the server's went as %v", got["session_id"])
	}
	server(os.Getppid())
	n.runtimes.mu.Lock()
	h := n.runtimes.owner[t3codeCallerThread]
	n.runtimes.owner["t3code-copy"] = h
	h.mu.Lock()
	h.transcripts["t3code-copy"] = t3codeCallerClaude
	h.mu.Unlock()
	n.runtimes.mu.Unlock()
	if line := refused(todo); !strings.Contains(line, `"is_error":true`) {
		t.Errorf("todo_decisions with two rows naming the session: %s", line)
	}
}

// A finished thread read in T3 Code since its latest run ended (thr-2) is listed idle, not done (node/t3codestatus); one
// settled there (thr-3) asks nothing, so its last words do not make it Awaiting your reply (#32482). thr-1 has neither.
func TestT3CodeThreadReadOrSettledInT3Code(t *testing.T) {
	f := newFakeT3Code(t)
	for _, id := range []string{"thr-1", "thr-2", "thr-3"} {
		f.threads = append(f.threads, map[string]any{"threadId": id, "projectId": "proj-1", "title": id, "settled": id == "thr-3",
			"status": "completed", "latestRunId": "run:" + id, "itemCount": 4, "updatedAt": "2026-12-04T10:00:00.000Z"})
	}
	useFakeT3Code(t, f)
	sqliteWrite(t, filepath.Join(os.Getenv("T3CODE_HOME"), "userdata", t3codeStateDB), `
CREATE TABLE orchestration_v2_projection_threads (thread_id TEXT PRIMARY KEY, deleted_at TEXT, payload_json TEXT NOT NULL);
CREATE TABLE orchestration_v2_projection_runs (run_id TEXT PRIMARY KEY, thread_id TEXT NOT NULL, completed_at TEXT);
INSERT INTO orchestration_v2_projection_threads (thread_id, payload_json) VALUES
  ('thr-1', '{"lastVisitedAt":"2026-12-04T09:00:00.000Z"}'), ('thr-2', '{"lastVisitedAt":"2026-12-04T10:05:00.000Z"}');
INSERT INTO orchestration_v2_projection_runs VALUES ('run:thr-1', 'thr-1', '2026-12-04T10:00:00.000Z'),
  ('run:thr-2', 'thr-2', '2026-12-04T10:00:00.000Z');`)
	n, _ := runtimeNode(t)
	useT3CodeEngine(t, n)
	waitFor(t, "thr-1 listed done and left to be read, thr-2 idle and thr-3 asking nothing", func() bool {
		r := listed(t, n)
		return r["t3code-thr-1"].Status == proto.StatusDone && !r["t3code-thr-1"].AsksRead &&
			r["t3code-thr-2"].Status == proto.StatusIdle && r["t3code-thr-3"].AsksRead
	})
}
