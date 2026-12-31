package node

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/assistant/tui"
	"github.com/nwverse/persona/server/internal/node/codexapptest"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// Universal codex helpers for every node compile shard. Mechanically split from the former
// monolithic testkit_node_shard_test.go (Refs #33387); helpers only, no Test/Benchmark/Fuzz/Example.

// ageTraexStatus makes every remembered a compatible CLI status older than its 2 s cache.
func ageTraexStatus() {
	traexCache.Lock()
	for p, s := range traexCache.status {
		s.at = s.at.Add(-time.Minute)
		traexCache.status[p] = s
	}
	traexCache.Unlock()
}

// seedTraexPane stands for HERDR_PANE_ID in a live process's environment (read with ps / /proc otherwise).
func seedTraexPane(pid int, pane string) {
	traexCache.Lock()
	traexCache.panes[pid] = pane
	traexCache.Unlock()
}

// writeTraexOwner writes the thread-writer lock naming the pid that writes thread.
func writeTraexOwner(t *testing.T, home, thread string, pid int) {
	t.Helper()
	dir := filepath.Join(home, ".trae", "cli", "thread-writer-locks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]any{"pid": pid})
	if err := os.WriteFile(filepath.Join(dir, thread+".owner.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func sourceCodexFixture(t *testing.T, config string) (string, string, []string) {
	t.Helper()
	home, cwd := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(home, ".codex", "config.toml"), config)
	if err := os.Mkdir(filepath.Join(cwd, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	env := modelswitch.ModelSourceEnvironment(modelhttp.Source{Role: "task_agent", Todo: "todo_123"}, "/example/personad")
	return home, cwd, env
}

const sourceCodexProvider = `model_provider = "custom"
[model_providers.custom]
name = "Example"
base_url = "https://gw.example.com/v1"
wire_api = "responses"
http_headers = { "Authorization" = "example-credential", "X-Team" = "blue", "x-persona-todo" = "todo_old" }
env_http_headers = { "X-Extra" = "EXAMPLE_EXTRA", "x-persona-routine" = "OLD_ROUTINE" }
`

// codexRollouts gives n a Codex home with a rollout per thread (its session_meta line only), registered as the node's
// own scan would; meta is what each thread's session_meta says beyond its id. It returns the home.
func codexRollouts(t *testing.T, n *Node, threads map[string]map[string]any) string {
	t.Helper()
	n.codices = newCodexRegistry()
	n.codices.scan = func() []codexProcess { return nil }
	n.dir = filepath.Join(n.home, ".persona")
	n.configureCodex(proto.CodexConfig{})
	home := canonicalCodexHome(t.TempDir(), n.home)
	for id, meta := range threads {
		payload := map[string]any{"id": id, "originator": "codex_cli_rs", "cwd": "/w/app"}
		for k, v := range meta {
			payload[k] = v
		}
		raw, err := json.Marshal(map[string]any{"type": "session_meta", "payload": payload})
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(home, id+".jsonl")
		if err := os.WriteFile(path, append(raw, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
		n.registerCodex(home, id, path)
	}
	return home
}

func serveFakeCodexAppServer(t *testing.T, openThread func() *nodekit.CodexError) {
	codexapptest.Serve(t, openThread, func(path, thread, cwd string) {
		writeOfflineAssistantHeaderAt(t, path, thread, cwd, nil)
	}, func(home, id string) (string, string) {
		path := rolloutPath(home, id)
		return path, rolloutThreadID(home, path)
	})
}

func isolateModelRunCodexEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{"CODEX_HOME", "OPENAI_API_KEY", "CODEX_API_KEY", "OPENAI_BASE_URL"} {
		t.Setenv(key, "")
	}
}

func offlineCodexProcessTest(t *testing.T, raw string) (*Node, string) {
	t.Helper()
	n, trace, _ := offlineCodexWithHub(t, raw)
	return n, trace
}

func offlineCodexWithHub(t *testing.T, raw string) (*Node, string, *fakeHub) {
	t.Helper()
	fakeCodexHome(t, raw)
	trace := t.TempDir()
	t.Setenv("PERSONA_FAKE_CODEX_TRACE", trace)
	t.Setenv("PERSONA_FAKE_CODEX_COMPLETE", "1")
	t.Setenv("PERSONA_FAKE_CODEX_LOOKUP_HOME", "1")
	n := codexTestNode(t)
	n.dir = filepath.Join(n.home, ".persona")
	n.codices = newCodexRegistry()
	n.codices.scan = func() []codexProcess { return nil }
	n.codices.checked = func() ([]codexProcess, bool) { return nil, true }
	fixtureCodexIndex(n.codices)
	hub := withFakeHub(t, n)
	if _, err := request(t, n, "node.configure", map[string]any{"machine_id": "box", "manager_id": "assistant"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.stopAllAssistants)
	return n, trace, hub
}

func requireNoOfflineCodexFrames(t *testing.T, trace string) {
	t.Helper()
	entries, err := os.ReadDir(trace)
	if err != nil || len(entries) != 0 {
		t.Fatalf("unexpected native traffic: %v (%v)", entries, err)
	}
}

func requireOfflineCodexFrame(t *testing.T, trace, method string, want map[string]string) {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(trace, method))
	if err != nil {
		t.Fatal(err)
	}
	var frame struct{ Params map[string]json.RawMessage }
	if err := json.Unmarshal(body, &frame); err != nil {
		t.Fatal(err)
	}
	for key, value := range want {
		var got string
		if err := json.Unmarshal(frame.Params[key], &got); err != nil || got != value {
			t.Fatalf("%s %s = %q (%v), want %q", method, key, got, err, value)
		}
	}
}

func installCodexTaskFixture(t *testing.T, n *Node, started ...func(*procNow)) (*nodeassistant.Process, *nodeassistant.CodexConn, *fakeAppServer, map[string]recordtest.Row) {
	t.Helper()
	return installCodexTaskFixtureOn(t, n, agentexec.CodexLink{Thread: testThread}, started...)
}

// installCodexTaskFixtureOn is installCodexTaskFixture with a connection that begins from link.
func installCodexTaskFixtureOn(t *testing.T, n *Node, link agentexec.CodexLink, started ...func(*procNow)) (*nodeassistant.Process, *nodeassistant.CodexConn, *fakeAppServer, map[string]recordtest.Row) {
	t.Helper()
	cwd := identity.AssistantDir(n.home)
	p, conn, server := newFakeCodexOn(t, n, cwd, link, append([]func(*procNow){func(v *procNow) {
		v.ID, v.Tasks, v.TasksObserved = testThread, []string{"watch CI"}, true
	}}, started...)...)
	n.processes.Register(p.ID(), "", p)
	hub := map[string]recordtest.Row{}
	tasksHub(t, n, hub)
	recordtest.Put(n.state, p.ID(), recordtest.Row{Cwd: cwd, Launcher: p.StartedWith().Launcher, Tasks: []string{"watch CI"}})
	return p, conn, server, hub
}

func codexTaskProcess(n *Node, id string) *nodeassistant.Process {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.processes.Session(id)
}

// frameSink is a process's input whose lines a case may take over (redirectFrames).
type frameSink struct {
	io.WriteCloser
	mu    sync.Mutex
	taken func(frame []byte) error
}

func (s *frameSink) Write(b []byte) (int, error) {
	s.mu.Lock()
	taken := s.taken
	s.mu.Unlock()
	if taken == nil {
		return s.WriteCloser.Write(b)
	}
	if err := taken(b); err != nil {
		return 0, err
	}
	return len(b), nil
}

// redirectFrames hands every line p is written from now on to taken, instead of its app-server.
func redirectFrames(p *nodeassistant.Process, taken func(frame []byte) error) {
	s := nowOf(p).Stdin.(*frameSink)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.taken = taken
}

// pendingAsk has Codex wait for an answer that does not come until end.
func pendingAsk(c *nodeassistant.CodexConn, id string) (end func()) {
	ended := make(chan struct{})
	c.Serve(context.Background(), func() {}, agentexec.CodexMessage{ID: agentexec.CodexRequestID(json.RawMessage(strconv.Quote(id)))}, nil, func(context.Context, string, json.RawMessage) (any, error) {
		<-ended
		return map[string]any{}, nil
	})
	return sync.OnceFunc(func() { close(ended) })
}

// editing has Codex say that item changes paths.
func editing(n *Node, c *nodeassistant.CodexConn, item string, paths ...string) {
	changes := make([]map[string]string, len(paths))
	for i, path := range paths {
		changes[i] = map[string]string{"path": path}
	}
	params, _ := json.Marshal(map[string]any{"item": map[string]any{"type": "fileChange", "id": item, "changes": changes}})
	n.codexNotified(c, "item/started", params)
}

func captureCodexTaskRequests(p *nodeassistant.Process) <-chan agentexec.CodexMessage {
	requests := make(chan agentexec.CodexMessage, 8)
	redirectFrames(p, func(frame []byte) error {
		var message agentexec.CodexMessage
		if err := json.Unmarshal(frame, &message); err != nil {
			return err
		}
		requests <- message
		return nil
	})
	return requests
}

func nextCodexTaskRequest(t *testing.T, requests <-chan agentexec.CodexMessage, method string) agentexec.CodexMessage {
	t.Helper()
	select {
	case m := <-requests:
		if m.Method != method {
			t.Fatalf("request method = %q, want %q", m.Method, method)
		}
		return m
	case <-time.After(3 * time.Second):
		t.Fatalf("no %s request", method)
		return agentexec.CodexMessage{}
	}
}

func awaitCodexTaskSync(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Codex task sync did not finish")
	}
}

func assertCodexTaskInventory(t *testing.T, n *Node, p *nodeassistant.Process, hub map[string]recordtest.Row, want []string, observed bool, revision uint64) {
	t.Helper()
	_, run, _ := p.Stands()
	_, got, _ := p.ObservedTasks()
	state, _ := recordtest.Get(n.state, p.ID())
	if run.TasksObserved != observed || got != revision || !slices.Equal(run.Tasks, want) ||
		!slices.Equal(state.Tasks, want) || !slices.Equal(hub[p.ID()].Tasks, want) {
		t.Fatalf("observed=%t (want %t) revision=%d (want %d), memory=%v state=%v hub=%v (want %v)",
			run.TasksObserved, observed, got, revision, run.Tasks, state.Tasks, hub[p.ID()].Tasks, want)
	}
}

type taskInventoryWaitContext struct {
	context.Context
	entered chan struct{}
	once    sync.Once
}

func (c *taskInventoryWaitContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.entered) })
	return c.Context.Done()
}

func resetTUICooldown(t *testing.T) {
	t.Helper()
	tui.Cooldown().Hold("", time.Time{})
	t.Cleanup(func() { tui.Cooldown().Hold("", time.Time{}) })
}

func clearCodexNode(t *testing.T) (*Node, *fakeHerdr, string, string) {
	t.Helper()
	withCodexWaits(t)
	withShortCodexWaits(t, time.Second, time.Second)
	withCodexLaunchers(t, map[string][]string{"codex": {"codex"}})
	n, f, home, cwd, _ := codexSwitchNode(t)
	if runtime.GOOS == "windows" {
		f.reply("pane.process_info", foreground([2]string{"pwsh.exe", "pwsh.exe"}))
	}
	withShellLaunchers(t, "codex")
	recordtest.Edit(n.state, sidB, func(st *recordtest.Row) bool {
		st.Pane, st.Model, st.ModelEffort, st.AppMode = clearPaneID, "gpt-6", "high", proto.ModeBypass
		return true
	})
	f.setScreens(clearPaneID, cxReady, cxReady)
	quitsOn(f, clearPaneID, sidB, nil, shellPane(clearPaneID, "w1:t1", "w1", cwd, sidB))
	return n, f, home, cwd
}

func setupTaskCodexCLI(t *testing.T, n *Node) string {
	t.Helper()
	t.Setenv("HOME", n.home)
	t.Setenv("USERPROFILE", n.home)
	t.Setenv("ZDOTDIR", n.home)
	t.Setenv("SHELL", "/bin/bash")
	t.Setenv("CODEX_HOME", n.codexHome())
	t.Setenv("CODEX_CONFIG_DIR", "")
	if runtime.GOOS == "windows" {
		bin := filepath.Join(n.home, "native-bin")
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		return writeExecutable(t, filepath.Join(bin, "codex.exe"), "MZ")
	}
	return codexOnPath(t, n.home)
}

// withShortCodexWaits shortens how long a Codex start waits for its thread and how long a switch looks for a late one.
func withShortCodexWaits(t *testing.T, start, late time.Duration) {
	t.Helper()
	oldStart, oldLate := codexStartWait, lateCodexWait
	codexStartWait, lateCodexWait = start, late
	t.Cleanup(func() { codexStartWait, lateCodexWait = oldStart, oldLate })
}

// codexSwitchNode is switchNode after a switch to Codex: Claude Code session sidA (its transcript in ~/proj, its
// record on plain claude) is the conversation's earlier stretch, until an hour ago, and Codex thread sidB runs in pane
// w1:p1 now, Persona's on plain codex, its record naming sidA's stretch. The pane's screen is blank.
func codexSwitchNode(t *testing.T) (n *Node, f *fakeHerdr, home, cwd string, until time.Time) {
	t.Helper()
	n, f, home, cwd, _ = switchNode(t, proto.StatusIdle, longTurn)
	until = time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	recordtest.Put(n.state, sidB, recordtest.Row{Launcher: "codex", Cwd: cwd, StartedAt: until,
		EngineHistory: []proto.EngineLeg{{SessionID: sidA, Agent: "claude", Until: until}}})
	// the Codex stretch's own words: what a switch back hands over (engineHandoff reads them)
	writeRollout(t, home, sidB, cwd, until, until.Add(time.Minute),
		`{"timestamp":"`+until.Add(10*time.Second).Format(time.RFC3339)+`","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"u1","content":[{"type":"text","text":"make it faster"}]}}}`,
		`{"timestamp":"`+until.Add(20*time.Second).Format(time.RFC3339)+`","type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","id":"m1","content":[{"type":"text","text":"Cached the lookup."}]}}}`)
	f.reply("session.snapshot", snapshot(nil, nil, []any{agentOf("codex", sidB, proto.StatusIdle, "w1:p1", "w1:t1", "w1", cwd, "")}, nil))
	f.setScreens("w1:p1", "", "")
	listSessions(t, n)
	f.reset()
	return n, f, home, cwd, until
}

// codexComesUp plays Codex in pane: once codex-start is typed there, it keeps what the file held (the words, message
// and directory), and, when up, the thread shows: a new one (switchedThread, its rollout beginning with the file's
// message) or the one resumed, listed in the pane from then on.
func codexComesUp(t *testing.T, f *fakeHerdr, home, pane string, up bool) func() []codexStartFile {
	t.Helper()
	var mu sync.Mutex
	var files []codexStartFile
	f.after(func(c herdrCall) {
		if c.Method != "pane.send_input" || str(c.Params["pane_id"]) != pane {
			return
		}
		path := codexStartFilePath(str(c.Params["text"]))
		if path == "" {
			return
		}
		var file codexStartFile
		if b, err := os.ReadFile(path); err != nil || json.Unmarshal(b, &file) != nil {
			return
		}
		mu.Lock()
		files = append(files, file)
		mu.Unlock()
		if !up {
			return
		}
		thread := switchedThread
		if i := strings.Index(strings.Join(file.Argv, " "), " resume "); i >= 0 {
			thread = file.Argv[len(file.Argv)-1]
		} else {
			writeThread(t, home, thread, file.Dir, file.Prompt)
		}
		f.reply("session.snapshot", snapshot(nil, nil, []any{agentOf("codex", thread, proto.StatusIdle, pane, "w1:t1", "w1", file.Dir, "")}, nil))
	})
	return func() []codexStartFile {
		mu.Lock()
		defer mu.Unlock()
		return append([]codexStartFile(nil), files...)
	}
}

// effortPane is daemonPane on a node that keeps the phone's choices (as New's does).
func effortPane(t *testing.T) (*Node, *remoteFixture, *codexRemote) {
	t.Helper()
	n, f, c, _ := daemonPane(t)
	resetSettingsBook(n)
	return n, f, c
}

func writeCodexTestRollout(t *testing.T, home, thread, cwd, originator string, source any, at time.Time, extra ...string) string {
	t.Helper()
	dir := filepath.Join(home, "sessions", at.UTC().Format("2006"), at.UTC().Format("01"), at.UTC().Format("02"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	payload := map[string]any{"id": thread, "cwd": cwd}
	if originator != "" {
		payload["originator"] = originator
	}
	if source != nil {
		payload["source"] = source
	}
	meta, _ := json.Marshal(map[string]any{"timestamp": at.UTC().Format(time.RFC3339Nano), "type": "session_meta", "payload": payload})
	lines := append([]string{string(meta)}, extra...)
	path := filepath.Join(dir, "rollout-2026-11-23T10-00-00-"+thread+".jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
	return path
}

func rewindTurn(id string, texts ...string) codexRewindTurn {
	items := []json.RawMessage{}
	for _, text := range texts {
		items = append(items, json.RawMessage(userItem("u-"+id, text)[1]))
	}
	b, _ := json.Marshal(map[string]any{"id": id, "status": "completed", "items": items})
	var turn codexRewindTurn
	_ = json.Unmarshal(b, &turn)
	return turn
}

func listenCodexControlSocket(t *testing.T, socket string) *net.UnixListener {
	t.Helper()
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	if err := os.Chmod(socket, 0o600); err != nil {
		t.Fatal(err)
	}
	return listener
}

const cxUpdate0169 = "  Update available · 0.169.0 → 0.170.0\n\n› 1. Update now\n  2. Skip\n  3. Skip until next version\n\n  enter continue · esc skip\n"

// writeRollout writes a made-up Codex rollout that started on day (its directory) in cwd, last written at written.
func writeRollout(t testing.TB, home, id, cwd string, day, written time.Time, events ...string) {
	t.Helper()
	dir := filepath.Join(home, ".codex", "sessions", day.Format("2006"), day.Format("01"), day.Format("02"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	lines := []string{`{"timestamp":"2026-01-01T00:00:00Z","type":"session_meta","payload":{"id":"` + id + `","cwd":"` + cwd + `"}}`}
	lines = append(lines, events...)
	p := filepath.Join(dir, "rollout-"+day.Format("2006-01-02T15-04-05")+"-"+id+".jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, written, written); err != nil {
		t.Fatal(err)
	}
}

func event(typ string) string {
	return `{"timestamp":"2026-01-01T00:00:01Z","type":"event_msg","payload":{"type":"` + typ + `"}}`
}

// resumeFile answers the tab the resume opens: it records what codex-start was given and lists the Codex in its pane.
func resumeFile(f *fakeHerdr, cwd string) func() codexStartFile {
	f.reply("workspace.list", map[string]any{"workspaces": []any{map[string]any{"workspace_id": "w1", "label": "proj"}}})
	f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
	f.reply("tab.create", map[string]any{"tab": map[string]any{"tab_id": "w1:t2"}, "root_pane": map[string]any{"pane_id": "w1:p2"}})
	// A resumed terminal has a composer. Tests for an update, trust dialog, or
	// startup failure can still replace this screen on their own fake host.
	f.setScreen("w1:p2", cxReady)
	var mu sync.Mutex
	var file codexStartFile
	f.after(func(c herdrCall) {
		if c.Method != "pane.send_input" {
			return
		}
		if path := codexStartFilePath(str(c.Params["text"])); path != "" {
			b, _ := os.ReadFile(path)
			mu.Lock()
			_ = json.Unmarshal(b, &file)
			mu.Unlock()
			f.reply("session.snapshot", snapshot(nil, nil, []any{agentOf("codex", "", proto.StatusWorking, "w1:p2", "w1:t2", "w1", cwd, "")}, nil))
		}
	})
	return func() codexStartFile { mu.Lock(); defer mu.Unlock(); return file }
}

func stalledCodexNode(t *testing.T) (*Node, *fakeHerdr) {
	t.Helper()
	withCodexLaunchers(t, map[string][]string{"codex": {"codex"}})
	n, f, home := herdrNode(t)
	cwd := mkdir(t, filepath.Join(home, "proj"))
	f.reply("workspace.list", map[string]any{"workspaces": []any{map[string]any{"workspace_id": "w1", "label": "proj"}}})
	f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
	f.reply("tab.create", map[string]any{"tab": map[string]any{"tab_id": "w1:t2"}, "root_pane": map[string]any{"pane_id": "w1:p2"}})
	f.reply("agent.get", map[string]any{"agent": agentOf("codex", "", proto.StatusBlocked, "w1:p2", "w1:t2", "w1", cwd, "")})
	f.setScreen("w1:p2", "Codex is waiting for setup\n")
	old := codexStartWait
	codexStartWait = 0
	t.Cleanup(func() { codexStartWait = old })
	return n, f
}

// Screens of Codex 0.153.4 in a fresh herdr tab (2026-11-12), the directory replaced.
const (
	cxUpdateOffer = "\n  ✨ Update available! 0.153.4 -> 0.167.1\n\n  Release notes: https://github.com/openai/codex/releases/latest\n\n" +
		"› 1. Update now (runs `sh -c 'curl -fsSL https://chatgpt.com/codex/install.sh | CODEX_NON_INTERACTIVE=1 sh'`)\n" +
		"  2. Skip\n  3. Skip until next version\n\n  Press enter to continue\n"
	cxTrust0153 = "  Welcome to Codex, OpenAI's command-line coding agent\n\n> You are in /tmp/proj\n\n" +
		"  Do you trust the contents of this directory? Working with untrusted contents comes with higher risk of prompt injection. Trusting the directory allows\n" +
		"  project-local config, hooks, and exec policies to load.\n\n› 1. Yes, continue\n  2. No, quit\n\n  Press enter to continue\n"
	cxLoading = "╭──────────────────────────────────────╮\n│ >_ OpenAI Codex (v0.153.4)           │\n│                                      │\n" +
		"│ model:     loading   /model to change │\n│ directory: /tmp/proj                 │\n╰──────────────────────────────────────╯\n\n\n" +
		"› Ask Codex to do anything\n\n  ? for shortcuts\n"
	cxMCP = "│ model:     gpt-6 xhigh   /model to change │\n│ directory: /tmp/proj                     │\n" +
		"╰──────────────────────────────────────────╯\n\n• Starting MCP servers (1/3): codex_apps (0s • esc to interrupt)\n\n" +
		"› Ask Codex to do anything\n\n  gpt-6 xhigh · /tmp/proj\n"
	cxReady = "│ model:     gpt-6 xhigh   /model to change │\n│ directory: /tmp/proj                     │\n" +
		"╰──────────────────────────────────────────╯\n\n› Ask Codex to do anything\n\n  gpt-6 xhigh · /tmp/proj\n"
)

// codexWaitHerdr is codexStartHerdr whose new tab shows Codex's update offer once the launcher runs, then (after Escape)
// its box with the model loading, then ready a few reads later. The pane lists as a Codex herdr says works (it starts
// its MCP servers), with no session id.
func codexWaitHerdr(t *testing.T) (*Node, *fakeHerdr, string, *[]string) {
	t.Helper()
	withCodexWaits(t)
	withCodexLaunchers(t, map[string][]string{"codex": {"codex"}})
	n, f, cwd, cmds := codexStartHerdr(t, time.Hour)
	var mu sync.Mutex
	reads := -1
	f.setScreen("w1:p2", "")
	f.after(func(c herdrCall) {
		if str(c.Params["pane_id"]) != "w1:p2" {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch {
		case c.Method == "pane.send_input" && strings.Contains(str(c.Params["text"]), "codex-start"):
			f.setScreen("w1:p2", cxUpdateOffer)
		case c.Method == "pane.send_keys" && slices.Equal(keysOf(c), []string{"escape"}):
			f.setScreen("w1:p2", cxLoading)
			reads = 0
		case c.Method == "pane.read" && reads >= 0:
			if reads++; reads == 3 {
				f.setScreen("w1:p2", cxReady)
			}
		}
	})
	return n, f, cwd, cmds
}

func withCodexWaits(t *testing.T) {
	t.Helper()
	oldTick, oldBox, oldFirst, oldGone, oldStartPoll, oldPause := codexWaitTick, codexBoxWait, codexFirstWait, codexWaitGone, codexStartPoll, codexDialogPause
	codexWaitTick, codexBoxWait, codexFirstWait, codexWaitGone = time.Hour, 5*time.Second, 5*time.Second, 2
	codexStartPoll, codexDialogPause = 20*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() {
		codexWaitTick, codexBoxWait, codexFirstWait, codexWaitGone = oldTick, oldBox, oldFirst, oldGone
		codexStartPoll, codexDialogPause = oldStartPoll, oldPause
	})
}

func startWaiting(t *testing.T, n *Node) proto.Session {
	t.Helper()
	res, err := request(t, n, "session.start", map[string]any{"cwd": "~/proj", "launcher": "codex"})
	if err != nil {
		t.Fatal(err)
	}
	return decodeSessions(t, []any{res["session"]})[0]
}

// writeWaitRollout writes a thread's rollout as Codex does once it has its first message.
func writeWaitRollout(t *testing.T, home, cwd, thread string, at time.Time, first string) string {
	t.Helper()
	dir := mkdir(t, filepath.Join(home, ".codex", "sessions", at.Format("2006"), at.Format("01"), at.Format("02")))
	resolved, _ := filepath.EvalSymlinks(cwd)
	ts := at.UTC().Format(time.RFC3339Nano)
	meta, _ := json.Marshal(map[string]any{"timestamp": ts, "type": "session_meta", "payload": map[string]any{"id": thread, "cwd": resolved}})
	user, _ := json.Marshal(map[string]any{"timestamp": ts, "type": "event_msg", "payload": map[string]any{"type": "item_completed",
		"item": map[string]any{"type": "UserMessage", "id": "u1", "content": []any{map[string]any{"type": "text", "text": first}}}}})
	path := filepath.Join(dir, "rollout-"+at.Format("2006-01-02T15-04-05")+"-"+thread+".jsonl")
	if err := os.WriteFile(path, []byte(string(meta)+"\n"+string(user)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	clearRolloutCache(filepath.Join(home, ".codex"))
	return path
}

func clearRolloutCache(home string) {
	rolloutCaches.Lock()
	for h, c := range rolloutCaches.byHome {
		if h == home || strings.HasPrefix(h, home) || strings.HasPrefix(home, h) {
			c.lock("test-expire-waiting-rollouts")
			c.at = time.Time{}
			c.unlock()
		}
	}
	rolloutCaches.Unlock()
}

const (
	cxID   = "01a19756-bcef-7f23-91dd-a562c8d078e4"
	cxPane = "w1:p1"

	cxMeta          = `{"timestamp":"2026-11-01T13:40:00.000Z","type":"session_meta","payload":{"id":"` + cxID + `","cwd":"/private/tmp/project","cli_version":"0.163.0"}}`
	cxAsyncCallLine = `{"timestamp":"2026-11-01T13:40:29.600Z","type":"response_item","payload":{"type":"function_call","name":"request_user_input_async","arguments":"{\"questions\":[{\"title\":\"Which color should the banner be?\",\"options\":[\"Red\",\"Green\",\"Blue\"]}]}","call_id":"call_a1"}}`
	// the async item Codex writes once it accepted the call: it carries the questions (cxAsyncCall is both lines)
	cxAsyncItemLine = `{"timestamp":"2026-11-01T13:40:29.650Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","id":"call_a1","content":[{"type":"Text","text":"Which color should the banner be?\n- Red\n- Green\n- Blue"}],"phase":"final_answer","delivery":"async","questions":[{"title":"Which color should the banner be?","options":["Red","Green","Blue"]}]}}}`
	cxAsyncCall     = cxAsyncCallLine + "\n" + cxAsyncItemLine
	cxAsyncOut      = `{"timestamp":"2026-11-01T13:40:29.700Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_a1","output":"{\"accepted\":true}"}}`
	cxSyncCall      = `{"timestamp":"2026-11-01T13:49:35.000Z","type":"response_item","payload":{"type":"function_call","name":"request_user_input","arguments":"{\"questions\":[{\"header\":\"Color\",\"id\":\"color\",\"question\":\"Which color should the banner be?\",\"options\":[{\"label\":\"Red\",\"description\":\"warm\"},{\"label\":\"Blue\",\"description\":\"calm\"}]},{\"header\":\"Size\",\"id\":\"size\",\"question\":\"How tall should it be?\",\"options\":[{\"label\":\"Small\",\"description\":\"one line\"},{\"label\":\"Large\",\"description\":\"two lines\"}]}]}","call_id":"call_s1"}}`
	cxSyncOut       = `{"timestamp":"2026-11-01T13:49:55.788Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_s1","output":"{\"answers\":{}}"}}`

	cxEmpty = "• Done.\n\n› Ask Codex to do anything\n\n  gpt-6 low · /private/tmp/project\n"

	cxTimestamplessAsk = `{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","id":"call_without_timestamp","content":[],"phase":"final_answer","delivery":"async","questions":[{"title":"Which color?","options":["Red","Green"]}]}}}`
)

func cxBox(text string) string {
	return "• Done.\n\n› " + text + "\n\n  gpt-6 low · /private/tmp/project\n"
}

// codexNode is a node on a fake herdr with one live Codex session whose rollout holds lines.
func codexNode(t *testing.T, status string, lines ...string) (*Node, *fakeHerdr, string) {
	t.Helper()
	oldStep, oldPoll, oldConfirm := codexStep, codexPoll, codexConfirm
	codexStep, codexPoll, codexConfirm = 5*time.Millisecond, 10*time.Millisecond, time.Second
	t.Cleanup(func() { codexStep, codexPoll, codexConfirm = oldStep, oldPoll, oldConfirm })
	n, f, home := herdrNode(t)
	day := time.Now()
	dir := filepath.Join(home, ".codex", "sessions", day.Format("2006"), day.Format("01"), day.Format("02"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-2026-11-01T21-40-06-"+cxID+".jsonl")
	if err := os.WriteFile(path, []byte(cxToday(strings.Join(append([]string{cxMeta}, lines...), "\n"))+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	seedLiveAgent(n, cxID, host.Agent{Agent: "codex", PaneID: cxPane, AgentStatus: status, Cwd: "/private/tmp/project"})
	return n, f, path
}

func appendLine(t *testing.T, path, line string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(line + "\n"); err != nil {
		t.Fatal(err)
	}
}

func refusalCode(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

func unpaste(s string) string { return strings.TrimSuffix(strings.TrimPrefix(s, pasteStart), pasteEnd) }

const continuationSegment = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"

func continuationFixture(t *testing.T, path, thread, parent string) []byte {
	t.Helper()
	payload := map[string]any{"id": thread, "cwd": "/project"}
	if parent != "" {
		payload["session_id"], payload["parent_thread_id"] = parent, parent
		payload["source"] = map[string]any{"subagent": map[string]string{"other": "guardian"}}
	}
	header, err := json.Marshal(map[string]any{"type": "session_meta", "payload": payload})
	if err != nil {
		t.Fatal(err)
	}
	body := append(header, '\n')
	body = append(body, []byte(`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"u-current","content":[{"type":"text","text":"current segment"}]}}}`+"\n")...)
	if err := os.WriteFile(path, body, 0600); err != nil {
		t.Fatal(err)
	}
	return body
}

func inputText(p map[string]any) string {
	in, _ := p["input"].([]any)
	if len(in) == 0 {
		return ""
	}
	m, _ := in[0].(map[string]any)
	s, _ := m["text"].(string)
	return s
}

const codexHooksReviewScreen = "  Hooks need review\n  8 hooks are new or changed.\n  Hooks can run outside the sandbox after you trust them.\n\n› 1. Review hooks\n  2. Trust all and continue\n  3. Continue without trusting (hooks won't run)\n\n  enter confirm · esc skip\n"

// blockCodexGlobsFor holds the given filesystem hooks for home inside a synctest bubble.
func blockCodexGlobsFor(t *testing.T, n *Node, home string, globs ...*func(string) ([]string, error)) (<-chan struct{}, func()) {
	t.Helper()
	entered := make(chan struct{})
	release := make(chan struct{})
	var activeGlobs atomic.Int32
	markEntered := sync.OnceFunc(func() { close(entered) })
	closeRelease := sync.OnceFunc(func() { close(release) })
	unblock := func() {
		closeRelease()
		waitFor(t, "blocked Codex globs returned", func() bool { return activeGlobs.Load() == 0 })
		// The worker returns its slot after publishing the result.
		synctest.Wait()
	}
	prefix := filepath.Clean(home) + string(filepath.Separator)
	for _, glob := range globs {
		old := *glob
		*glob = func(pattern string) ([]string, error) {
			activeGlobs.Add(1)
			defer activeGlobs.Add(-1)
			if strings.HasPrefix(filepath.Clean(pattern), prefix) {
				markEntered()
				<-release
			}
			return old(pattern)
		}
		t.Cleanup(func() {
			unblock()
			*glob = old
		})
	}
	return entered, unblock
}

// cxToday moves the fixtures' timestamps (2026-11-01 13:40 on) to an hour ago, keeping their order: async questions
// older than codexask.AskMaxAge are dropped, and with the fixed day every test that lists one failed from 2026-11-02
// 01:40 UTC on.
func cxToday(lines string) string {
	shift := time.Since(time.Date(2026, 11, 1, 13, 40, 0, 0, time.UTC)) - time.Hour
	return cxStamp.ReplaceAllStringFunc(lines, func(m string) string {
		at, err := time.Parse(time.RFC3339Nano, m[len(`"timestamp":"`):len(m)-1])
		if err != nil {
			return m
		}
		return `"timestamp":"` + at.Add(shift).UTC().Format("2006-01-02T15:04:05.000Z") + `"`
	})
}

// catalogEntry is a Codex model entry with every field Codex requires (codexmodel.CatalogFields), and a few it reads.
func catalogEntry(slug, visibility string, levels ...string) map[string]any {
	ls := []map[string]any{}
	for _, l := range levels {
		ls = append(ls, map[string]any{"effort": l, "description": l})
	}
	return map[string]any{"slug": slug, "display_name": slug, "description": "From example-gateway", "visibility": visibility,
		"supported_reasoning_levels": ls, "shell_type": "shell_command", "supported_in_api": true, "priority": 1,
		"support_verbosity": false, "truncation_policy": map[string]any{"mode": "tokens", "limit": 10000},
		"experimental_supported_tools": []string{}, "context_window": 1000000}
}

func catalogJSON(entries ...map[string]any) string {
	b, _ := json.Marshal(map[string]any{"models": entries})
	return string(b)
}

func connectFixtureEndpoint(t *testing.T, n *Node, home, id, endpoint string) *codexRemote {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	spec := proto.CodexServer{ID: id, Home: canonicalCodexHome(home, n.home), Endpoint: endpoint}
	n.ensureCodexRemote(ctx, spec)
	waitFor(t, "remote connected", func() bool {
		n.codices.mu.Lock()
		c := n.codices.remotes[id]
		n.codices.mu.Unlock()
		if c == nil {
			return false
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.ready
	})
	n.codices.mu.Lock()
	c := n.codices.remotes[id]
	n.codices.mu.Unlock()
	t.Cleanup(func() { cancel(); c.close(); c.refreshWG.Wait() })
	return c
}
