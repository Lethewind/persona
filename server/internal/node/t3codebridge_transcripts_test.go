//go:build !node_shard || node_t3codebridge

package node

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/t3code"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/nodeclient"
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
	db := filepath.Join(dir, t3code.StateDB)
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
			"providerInstanceId": "custom", "model": "gpt-5", "runtimeMode": "full-access",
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
	t3codeProviderThread(t, db, "thr-1", "claudeAgent", "custom", sdkSession, 3, 3)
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

const (
	t3codeCallerClaude = "dddddddd-0000-4000-8000-0000000000c3" // the Claude session the thread runs
	t3codeCallerThread = "t3code-new-0b5c9a51-6f1e-4f0a-9d7c-3c1e2a4b5d6f"
)

func writeT3ServerState(t *testing.T, home string, pid int) {
	t.Helper()
	st, _ := json.Marshal(map[string]any{"version": 1, "pid": pid, "port": 1, "origin": "http://127.0.0.1:1"})
	if os.MkdirAll(filepath.Join(home, "userdata"), 0o755) != nil || os.WriteFile(filepath.Join(home, "userdata", "server-runtime.json"), st, 0o600) != nil {
		t.Fatal("writing the T3 server state")
	}
}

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
	server = func(pid int) { writeT3ServerState(t, home, pid) }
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
	go n.runtimeHost.serveConn(context.Background(), hostEnd, "")
	bridge := runtimeOn(t, bridgeEnd, map[string]any{"runtime": t3code.RuntimeID, "name": "T3 Code", "agent": "codex", "version": "test",
		"caps": map[string]any{"send": true, "start": true}})
	_ = bridge.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{
		"session_id": t3codeCallerThread, "transcript": t3codeCallerClaude, "agent": "claude", "cwd": "/w/app", "status": "idle"}}})
	waitFor(t, "the thread's row names its transcript", func() bool { return n.runtimes.TranscriptOf(t3codeCallerThread) == t3codeCallerClaude })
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

// A finished thread read in T3 Code since its latest run ended (thr-2) is listed idle, not done (node/agentexec/t3code/status); one
// settled there (thr-3) asks nothing, so its last words do not make it Awaiting your reply (#32482). thr-1 has neither.
func TestT3CodeThreadReadOrSettledInT3Code(t *testing.T) {
	f := newFakeT3Code(t)
	for _, id := range []string{"thr-1", "thr-2", "thr-3"} {
		f.threads = append(f.threads, map[string]any{"threadId": id, "projectId": "proj-1", "title": id, "settled": id == "thr-3",
			"status": "completed", "latestRunId": "run:" + id, "itemCount": 4, "updatedAt": "2026-12-04T10:00:00.000Z"})
	}
	useFakeT3Code(t, f)
	sqliteWrite(t, filepath.Join(os.Getenv("T3CODE_HOME"), "userdata", t3code.StateDB), `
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

func TestT3CodeCodexThreadCallsAndSecurityInvariants(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no peer process here")
	}
	const codexThread, otherThread, t3Thread = "019ae000-0000-7000-8000-0000000000d1", "019ae000-0000-7000-8000-0000000000d2", "t3code-thr-codex"
	n, hub := runtimeNode(t)
	home := t.TempDir()
	t.Setenv("T3CODE_HOME", home)
	t.Setenv("PERSONA_HOME", t.TempDir())
	if _, err := ensureLaunchKey(nodeclient.LaunchKeyPath()); err != nil {
		t.Fatal(err)
	}
	writeT3ServerState(t, home, os.Getppid())
	n.codices = newCodexRegistry()
	n.codices.threads[codexThread], n.codices.threads[otherThread] = codexSource{thread: codexThread, home: "/codex"}, codexSource{thread: otherThread, home: "/codex"}
	hostEnd, bridgeEnd := net.Pipe()
	go n.runtimeHost.serveConn(context.Background(), hostEnd, "")
	bridge := runtimeOn(t, bridgeEnd, map[string]any{"runtime": t3code.RuntimeID, "name": "T3 Code", "agent": "codex", "version": "test", "caps": map[string]any{"send": true, "start": true}})
	_ = bridge.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{"session_id": t3Thread, "codex_thread": codexThread, "agent": "codex", "cwd": "/w/app", "status": "working"}}})
	waitFor(t, "T3 Codex thread claimed", func() bool { row, _ := n.t3codeCodexRowOf(codexThread); return row == t3Thread })
	ask, refused := mcpRelayChecked(t, n, hub)
	self := os.Getpid()
	curEnv := map[int]map[string]string{self: {"CODEX_THREAD_ID": codexThread}}
	curArgv := map[int][]string{self: {"/usr/local/bin/codex", "app-server", "-c", "thread_unload_delay_secs=0"}}
	curExe := map[int]string{os.Getppid(): "/bin/t3", self: "/usr/local/bin/codex"}
	swap(t, &paneEnvOfPID, func(pid int) map[string]string { return curEnv[pid] })
	swap(t, &processArgv, func(pid int) ([]string, error) { return curArgv[pid], nil })
	swap(t, &processExecutable, func(pid int) string { return curExe[pid] })

	// 1. Real Unix socket: callerTools, verified/A2A/secret/artifact/resource tools, report.submit, mcp.tools, mcp.call.
	cliReq := func(name, thread string) map[string]any {
		return map[string]any{"kind": "cli.call", "name": name, "codex_thread_id": thread, "args": map[string]any{}}
	}
	for _, name := range []string{"todo_decisions", "task_spawn", "task_plan", "task_review", "report_to_supervisor",
		"a2a_report", "a2a_get", "a2a_send", "secret_store", "onepassword_vaults", "web_publish", "resource_status"} {
		if got := ask(cliReq(name, codexThread)); got["session_id"] != t3Thread || got["assistant"] != false {
			t.Fatalf("cli.call %s = %v, want %s", name, got, t3Thread)
		}
	}
	for _, req := range []map[string]any{
		{"kind": nodeclient.ReportSubmit, "name": "report_to_supervisor", "codex_thread_id": codexThread, "args": map[string]any{"kind": "done", "text": "ok"}},
		{"kind": "mcp.tools", "codex_thread_id": codexThread},
		{"kind": "mcp.call", "name": "todo_decisions", "codex_thread_id": codexThread, "args": map[string]any{}},
		{"kind": "mcp.call", "name": "a2a_get", "codex_thread_id": codexThread, "args": map[string]any{}},
	} {
		if got := ask(req); got["session_id"] != t3Thread || (req["kind"] != "mcp.tools" && got["assistant"] != false) {
			t.Fatalf("%v = %v, want %s", req["kind"], got, t3Thread)
		}
	}

	// 2. forwardBoundReport replay: live, exited with todo, and moved row refused.
	assertBound := func(label, todo string, wantErr bool) {
		t.Helper()
		r := nodeclient.Request{Kind: nodeclient.BoundReport, Name: "report_to_supervisor", SessionID: t3Thread, CodexThreadID: codexThread,
			Args: nodeclient.BoundReportArgs(json.RawMessage(`{"kind":"done","text":"replay"}`), "op-1", todo, time.Now())}
		tag, err := n.reportTag(r)
		if err != nil {
			t.Fatal(err)
		}
		r.Input, _ = json.Marshal(tag)
		if b, err := n.forwardBoundReport(t.Context(), r); err != nil || strings.Contains(string(b), `"is_error":true`) != wantErr {
			t.Fatalf("forwardBoundReport %s = %s %v, wantErr=%v", label, b, err, wantErr)
		}
	}
	assertBound("live", "", false)
	recordtest.Put(n.state, t3Thread, recordtest.Row{TodoCreationID: "todo-1"})
	h := n.runtimes.owner[t3Thread]
	h.setCodexThreads(map[string]string{})
	assertBound("exited with todo", "todo-1", false)
	setExtraRow := func(extra string, threads map[string]string) {
		n.runtimes.mu.Lock()
		delete(n.runtimes.owner, "t3code-other")
		delete(n.runtimes.owner, "t3code-dup")
		if extra != "" {
			n.runtimes.owner[extra] = h
		}
		n.runtimes.mu.Unlock()
		h.setCodexThreads(threads)
	}
	setExtraRow("t3code-other", map[string]string{"t3code-other": codexThread})
	assertBound("moved row", "", true)
	setExtraRow("", map[string]string{t3Thread: codexThread})

	// 2b. Live cli.call report_to_supervisor upgrades into a node-signed BoundReport only on transient hub errors
	// (single queued record surviving shell exit with the same report_id; permanent refusals dead-letter once);
	// unsigned offline cli.call replays require live CODEX_THREAD_ID.
	var replayed []map[string]any
	hubMode := "ok"
	hub.mu.Lock()
	prevAnswer := hub.answer
	hub.answer = func(method string, params json.RawMessage) (any, error, bool) {
		if method != "mcp.call" {
			return prevAnswer(method, params)
		}
		switch hubMode {
		case "offline":
			return nil, fmt.Errorf("hub offline"), true
		case "refuse":
			return proto.TextResult("bad report", true), nil, true
		}
		var p map[string]any
		_ = json.Unmarshal(params, &p)
		replayed = append(replayed, p)
		return proto.TextResult("ok", false), nil, true
	}
	hub.mu.Unlock()
	queueReport := func(thread string) nodeclient.Request {
		var saved nodeclient.Request
		req := nodeclient.Request{Kind: "cli.call", Name: "report_to_supervisor", CodexThreadID: thread, Args: json.RawMessage(`{"kind":"done","text":"queued"}`)}
		if _, err := nodeclient.DurableReportCall(t.Context(), req, func(_ context.Context, raw any) ([]byte, error) {
			saved = raw.(nodeclient.Request)
			return nil, nodeclient.ErrNoNode
		}); err != nil {
			t.Fatal(err)
		}
		return saved
	}
	assertReplayRefused := func(label string, req nodeclient.Request) {
		t.Helper()
		if _, err := n.replayWorkerReport(t.Context(), req); err == nil || len(replayed) != 0 {
			t.Fatalf("%s replay succeeded: err=%v replayed=%v", label, err, replayed)
		}
	}
	dialRefused := func(_ context.Context, raw any) ([]byte, error) {
		var m map[string]any
		b, _ := json.Marshal(raw)
		_ = json.Unmarshal(b, &m)
		return []byte(refused(m)), nil
	}
	assertDirCount := func(label, dir string, want int) {
		t.Helper()
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != want {
			t.Fatalf("%s count=%d err=%v, want %d", label, len(entries), err, want)
		}
	}
	assertReplayOnce := func(label, wantSession, wantArgSubstr string) {
		t.Helper()
		if err := nodeclient.ReplayReports(t.Context(), n.replayWorkerReport); err != nil || len(replayed) != 1 || replayed[0]["session_id"] != wantSession || replayed[0]["assistant"] != false || (wantArgSubstr != "" && !strings.Contains(fmt.Sprint(replayed[0]["args"]), wantArgSubstr)) {
			t.Fatalf("%s: replayed=%v err=%v", label, replayed, err)
		}
	}
	opID := "11111111-1111-4111-8111-111111111111"
	hubMode = "offline"
	if line, err := nodeclient.DurableReportCall(t.Context(), nodeclient.Request{Kind: "cli.call", Name: "report_to_supervisor", CodexThreadID: codexThread, OpID: opID, Args: json.RawMessage(`{"kind":"done","text":"hub-blip"}`)}, dialRefused); err != nil || strings.Contains(string(line), `"is_error":true`) || !strings.Contains(string(line), "local delivery queue") {
		t.Fatalf("live T3 DurableReportCall during hub outage = %s %v", line, err)
	}
	assertDirCount("signed BoundReport after hub outage", nodeclient.ReportQueuePath(), 1)
	hubMode, curEnv = "ok", map[int]map[string]string{} // short-lived shell exited; only live codex app-server + t3 server remain
	assertReplayOnce("upgraded bound T3 replay", t3Thread, opID)
	assertDirCount("upgraded bound T3 leftover", nodeclient.ReportQueuePath(), 0)
	hubMode, curEnv = "refuse", map[int]map[string]string{self: {"CODEX_THREAD_ID": codexThread}}
	if line, err := nodeclient.DurableReportCall(t.Context(), nodeclient.Request{Kind: "cli.call", Name: "report_to_supervisor", CodexThreadID: codexThread, Args: json.RawMessage(`{"kind":"done","text":"bad"}`)}, dialRefused); err != nil || !strings.Contains(string(line), `"is_error":true`) {
		t.Fatalf("permanent hub refusal = %s %v", line, err)
	}
	assertDirCount("permanent hub refusal dead-letter", filepath.Join(nodeclient.ReportQueuePath(), "dead-letter"), 1)
	hubMode, replayed, curEnv = "ok", nil, map[int]map[string]string{}
	queued := queueReport(codexThread)
	assertReplayRefused("exited-shell unsigned T3", queued)
	curEnv = map[int]map[string]string{self: {"CODEX_THREAD_ID": otherThread}}
	assertReplayRefused("env mismatch", queued)
	curEnv = map[int]map[string]string{self: {"CODEX_THREAD_ID": codexThread}}
	setExtraRow("t3code-dup", map[string]string{t3Thread: codexThread, "t3code-dup": codexThread})
	assertReplayRefused("ambiguous T3", queued)
	setExtraRow("", map[string]string{t3Thread: codexThread})
	recordtest.Put(n.state, t3Thread, recordtest.Row{RuntimeAssistant: true, Cwd: identity.AssistantDir(n.home)})
	assertReplayRefused("assistant T3 row", queued)
	n.state.AbandonStart(t3Thread)
	n.processes.Register("asst", "", testProc(agentexec.ProcessStart{ID: "asst", Cmd: &exec.Cmd{Process: &os.Process{Pid: self}}, PIDStart: procStartMark(self)}))
	assertReplayRefused("assistant lineage", queued)
	n.processes.Forget("asst", "", n.processes.Session("asst"))
	assertReplayOnce("live-env queued T3 replay", t3Thread, "")
	replayed = nil
	_ = queueReport(codexThread)
	writeT3ServerState(t, home, self) // non-T3 terminal Codex report still replays to its raw Codex session
	assertReplayOnce("non-T3 queued replay", codexThread, "")
	writeT3ServerState(t, home, os.Getppid())
	hub.mu.Lock()
	hub.answer = prevAnswer
	hub.mu.Unlock()

	// 3. Socket rejections under T3 Codex lineage: mismatched req, ambiguous rows, assistant row.
	assertRefused := func(label string, req map[string]any) {
		t.Helper()
		if line := refused(req); !strings.Contains(line, `"is_error":true`) {
			t.Fatalf("%s succeeded: %s", label, line)
		}
	}
	assertRefused("mismatched cli.call", cliReq("todo_decisions", otherThread))
	assertRefused("mismatched report.submit", map[string]any{"kind": nodeclient.ReportSubmit, "name": "report_to_supervisor", "codex_thread_id": otherThread, "args": map[string]any{"kind": "done", "text": "x"}})
	setExtraRow("t3code-dup", map[string]string{t3Thread: codexThread, "t3code-dup": codexThread})
	assertRefused("ambiguous todo_decisions", cliReq("todo_decisions", codexThread))
	assertRefused("ambiguous a2a_get", cliReq("a2a_get", codexThread))
	setExtraRow("", map[string]string{t3Thread: codexThread})
	recordtest.Put(n.state, t3Thread, recordtest.Row{RuntimeAssistant: true, Cwd: identity.AssistantDir(n.home)})
	assertRefused("assistant T3 row", cliReq("a2a_get", codexThread))
	n.state.AbandonStart(t3Thread)

	// 4. Lineage matrix: Linux __process-launcher, child env override, daemon/superseded bridge, non-Codex T3 children, external process.
	srv := os.Getpid()
	const launcher, proc, shell, cli = 101, 102, 103, 104
	writeT3ServerState(t, home, srv)
	parents := map[int]int{cli: shell, shell: proc, proc: launcher, launcher: srv}
	parent := func(pid int) (int, error) { return cmp.Or(parents[pid], 1), nil }
	curEnv = map[int]map[string]string{shell: {"CODEX_THREAD_ID": codexThread}, cli: {"CODEX_THREAD_ID": codexThread}}
	curArgv = map[int][]string{launcher: {"t3", "__process-launcher"}, proc: {"/usr/local/bin/codex", "app-server"}}
	curExe = map[int]string{srv: "/bin/t3", launcher: "/bin/t3", proc: "/usr/local/bin/codex"}
	assertCaller := func(label, thread, claimed, want string) {
		t.Helper()
		if got := n.a2aAgentCallerOf(cli, parent, sockRequest{Name: "a2a_get", CodexThreadID: thread, SessionID: claimed}, claimed); got != want {
			t.Fatalf("%s = %q, want %q", label, got, want)
		}
	}
	assertCaller("linux launcher", codexThread, "", t3Thread)
	curEnv[cli] = map[string]string{"CODEX_THREAD_ID": otherThread}
	assertCaller("child env override", otherThread, "", "")
	curEnv[cli] = map[string]string{"CODEX_THREAD_ID": codexThread}
	for _, cfg := range []struct {
		name, daemon string
		superseded   bool
	}{{"remote daemon", "remote", false}, {"superseded", "", true}} {
		h.mu.Lock()
		h.daemon, h.superseded = cfg.daemon, cfg.superseded
		h.mu.Unlock()
		assertCaller(cfg.name+" T3 bridge", codexThread, "", "")
	}
	h.mu.Lock()
	h.daemon, h.superseded = "", false
	h.mu.Unlock()
	for name, mutate := range map[string]func(){
		"t3 claude child":   func() { curArgv[proc], curExe[proc] = []string{"/usr/local/bin/claude"}, "/usr/local/bin/claude" },
		"t3 terminal child": func() { curArgv[proc], curExe[proc] = []string{"/bin/zsh", "-l"}, "/bin/zsh" },
		"spoofed launcher":  func() { curExe[launcher] = "/tmp/fake/t3" },
		"external process":  func() { parents[proc] = 999 },
	} {
		parents[proc], curArgv[proc], curExe[proc], curExe[launcher] = launcher, []string{"/usr/local/bin/codex", "app-server"}, "/usr/local/bin/codex", "/bin/t3"
		mutate()
		if got := n.a2aAgentCallerOf(cli, parent, sockRequest{Name: "a2a_get", CodexThreadID: codexThread}, ""); got == t3Thread {
			t.Fatalf("%s resolved to %s", name, t3Thread)
		}
		assertCaller(name+" claimed "+t3Thread, codexThread, t3Thread, "")
	}
}
