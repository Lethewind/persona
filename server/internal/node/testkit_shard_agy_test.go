package node

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy/agygeminidir"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/runtimepkg"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

// Universal agy helpers for every node compile shard. Mechanically split from the former
// monolithic testkit_node_shard_test.go (Refs #33387); helpers only, no Test/Benchmark/Fuzz/Example.

func dialAgyPeer(t *testing.T, ctx context.Context, host *RuntimeHost) (*rpc.Peer, net.Conn) {
	t.Helper()
	server, client := net.Pipe()
	t.Cleanup(func() { _ = client.Close() })
	go host.serve(ctx, server)
	peer := rpc.New("test", client)
	go peer.Serve(ctx, client)
	return peer, client
}

// writeAgy puts a new file at path the way an installer replaces one: written beside it, then renamed over it.
func writeAgy(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	tmp := path + ".new"
	if err := os.WriteFile(tmp, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
}

func startAgyHello(t *testing.T, ctx context.Context, host *RuntimeHost, instance string, metadata ...map[string]any) (net.Conn, <-chan error) {
	t.Helper()
	server, client := net.Pipe()
	t.Cleanup(func() { _ = client.Close() })
	go host.serve(ctx, server)
	peer := rpc.New("test", client)
	go peer.Serve(ctx, client)
	hello := make(chan error, 1)
	params := map[string]any{"runtime": "agy", "instance": instance}
	if pkg, _ := runtimepkg.Load(agyPackage); pkg != nil {
		params["companion_hash"] = pkg.Hash
	}
	for _, fields := range metadata {
		for key, value := range fields {
			params[key] = value
		}
	}
	go func() {
		hello <- peer.Call(ctx, "runtime.hello", params, nil)
	}()
	return client, hello
}

// agyScaleNode writes conversations transcripts of steps each, all last written an hour ago.
func agyScaleNode(tb testing.TB, conversations, steps int) (*Node, []string) {
	tb.Helper()
	n := &Node{home: tb.TempDir()}
	root := n.agyDataRoot()
	old := time.Now().Add(-time.Hour)
	ids := make([]string, conversations)
	raw := agyScaleTranscript(steps, "A")
	for i := range ids {
		ids[i] = agyScaleID(i)
		file := filepath.Join(root, "brain", ids[i], agyTranscriptPath)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			tb.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(raw), 0o600); err != nil {
			tb.Fatal(err)
		}
		if err := os.Chtimes(file, old, old); err != nil {
			tb.Fatal(err)
		}
	}
	return n, ids
}

// screenFixtureText is a permission prompt drawn under conversation rows.
func screenFixtureText(string) string {
	return "────────────────────────────────────────────────\n Bash command\n\n   git push origin main\n   Push the release commit\n\n" +
		" Do you want to proceed?\n ❯ 1. Yes\n   2. Yes, and don't ask again for git push commands in /code/app\n   3. No, and tell Claude what to do differently (esc)"
}

const (
	listPicker = "\n Effort\n\n   low\n ❯ medium\n   high\n\n Enter to set as default · s for this session only · Esc to cancel\n"
	slider     = "\n Effort  low ──●──── max\n\n ←/→ to adjust · Enter to confirm · Esc to cancel\n"

	slider330Body = "\n  Effort\n\n  Faster                             Smarter\n" +
		"  ────────────────────▲─────────────────────\n  low     medium     high     xhigh      max\n\n"
	slider330Save  = slider330Body + "  ←/→ to adjust · s to use this session only · Enter to save · Esc to cancel\n"
	slider330Enter = slider330Body + "  ←/→ to adjust · Enter to use this session only · Esc to cancel\n"
)

func setModes(t *testing.T, n *Node, id, mode, effort string) error {
	t.Helper()
	_, err := request(t, n, "session.modes", map[string]any{"session_id": id, "permission_mode": mode, "effort": effort})
	return err
}

// cycleModes makes shift+tab on pane walk default → acceptEdits → plan → auto → default (no bypass in the cycle).
func cycleModes(t *testing.T, f *fakeHerdr, pane, from string) {
	screens := footerScreens(t)
	order := []string{"default", "acceptEdits", "plan", "auto"}
	var mu sync.Mutex
	at := 0
	for i, m := range order {
		if m == from {
			at = i
		}
	}
	f.setScreen(pane, screens[order[at]])
	f.after(func(c herdrCall) {
		if !isKeys("shift+tab")(c) || str(c.Params["pane_id"]) != pane {
			return
		}
		mu.Lock()
		at = (at + 1) % len(order)
		s := screens[order[at]]
		mu.Unlock()
		f.setScreen(pane, s)
	})
}

func agyTestItems(t *testing.T, n *Node, id string, params map[string]any) ([]proto.Item, map[string]any) {
	t.Helper()
	page := agyTestCall(t, n, "session.items", id, params).(map[string]any)
	return page["items"].([]proto.Item), page
}

func agyTestCall(t *testing.T, n *Node, method, id string, params map[string]any) any {
	t.Helper()
	if params == nil {
		params = map[string]any{}
	}
	params["session_id"] = id
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	out, err := n.handle(i18n.With(context.Background(), i18n.En), method, raw)
	if err != nil {
		t.Fatalf("%s: %v", method, err)
	}
	return out
}

func agyTestAppend(t *testing.T, file, contents string) {
	t.Helper()
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(contents); err != nil {
		t.Fatal(err)
	}
}

func agyTestWrite(t *testing.T, file, contents string) {
	t.Helper()
	if err := os.WriteFile(file, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

func agyTestFile(t *testing.T, root, id, contents string) string {
	t.Helper()
	file := filepath.Join(root, "brain", id, agyTranscriptPath)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	agyTestWrite(t, file, contents)
	return file
}

func agyTestAgent(pane, cwd, id string) map[string]any {
	a := agentOf(agyAgent, "", proto.StatusIdle, pane, "w1:t1", "w1", cwd, "agy")
	if id != "" {
		a["agent_session"] = map[string]any{"kind": "id", "value": id, "source": "herdr:antigravity_cli", "agent": agyAgent}
	}
	return a
}

const (
	agyTestID      = "11111111-2222-4333-8444-555555555555"
	agyOtherTestID = "22222222-3333-4444-8555-666666666666"
	agyTestPane    = "w1:p1"
	agyTestRow     = "agy-w1-p1"
)

// sameAgyIdleThresholds holds assistant conversations to the task Agents' default thresholds, so a test of the
// compaction mechanics can run an assistant and a task session through them together. By default the assistant's are
// looser (TestAgyIdleAutoCompactAssistantFollowsAssistantSettings).
func sameAgyIdleThresholds(n *Node) {
	n.setAgyIdleCompaction(assistantwire.AgyIdleCompaction{
		Enabled: true, IdleMinutes: 10, ContextTokens: 200_000, AssistantIdleMinutes: 10, AssistantContextTokens: 200_000,
	})
}

// agyIdleReadyNow is agyIdleReady with the thresholds the node holds row's session to.
func agyIdleReadyNow(n *Node, h *runtimeConn, row proto.Session, now time.Time) (time.Duration, bool) {
	limits := n.agyIdleLimits(n.agyIdleCompactionPolicy(), row.SessionID, false)
	match := n.agyIdleReady(h, row, limits, now, true)
	return match.idleFor, match.threshold != 0
}

func pushAgyRow(t *testing.T, n *Node, host *fakeRuntime, rows ...proto.Session) {
	t.Helper()
	if err := host.peer.Notify("runtime.sessions", map[string]any{"sessions": rows}); err != nil {
		t.Fatal(err)
	}
	for _, want := range rows {
		waitFor(t, "agy row updated", func() bool {
			got, _, ok := n.runtimes.rowOf(want.SessionID)
			return ok && got.Status == want.Status && got.Rev == want.Rev &&
				got.ContextTokens == want.ContextTokens && got.TurnError == want.TurnError
		})
	}
}

func setAgyIdleClock(n *Node, start time.Time) *testAgyClock {
	c := &testAgyClock{now: start}
	n.agyIdleMu.Lock()
	n.agyIdleClock = c.get
	n.agyIdleMu.Unlock()
	return c
}

func withAgyPresenceHooks(t *testing.T, probe func(string) agyLockState, clock func() time.Time) {
	t.Helper()
	oldProbe, oldNow := agyPresenceLockProbe, agyPresenceNow
	if probe != nil {
		agyPresenceLockProbe = probe
	}
	if clock != nil {
		agyPresenceNow = clock
	}
	t.Cleanup(func() {
		agyPresenceLockProbe = oldProbe
		agyPresenceNow = oldNow
	})
}

func writeAgyProfileFixture(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func dialAgyCompanionForStoppedTest(t *testing.T, n *Node, convRow string, updatedAt time.Time) *fakeRuntime {
	t.Helper()
	hello := assistantRuntimeHello()
	hello["runtime"], hello["agent"], hello["launcher"] = agyAgent, agyAgent, agyAgent
	caps := hello["caps"].(map[string]any)
	caps["queue_send_now"] = true
	host := dialRuntime(t, n, hello)
	if err := host.peer.Notify("runtime.sessions", map[string]any{
		"sessions": []map[string]any{{
			"session_id": convRow,
			"cwd":        n.home,
			"status":     proto.StatusDone,
			"title":      "Stopped conversation",
			"updated_at": updatedAt.UTC().Format(time.RFC3339Nano),
			"capabilities": map[string]any{
				"read":             true,
				"send":             true,
				"a2a_wake_on_send": true,
			},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "agy companion session listed", func() bool {
		return n.runtimes.ownerOf(convRow) != nil
	})
	return host
}

func builtinAgyRemoteRow() proto.Launcher {
	return proto.Launcher{Name: agyRemoteCLILauncher, Agent: agyAgent, Source: "zshrc", DisplayName: agyRemoteCLIDisplayName, RemoteAgent: true}
}

// agyNoticeScreen is agy's input box under its start notice, which swallows typed input until Esc (#11437).
const agyNoticeScreen = " Antigravity CLI\n\n ┃ Auto is now the default agent mode\n ┃ Press Shift+Tab to switch agent modes, or change Agent Mode in /config.\n" +
	" ┃ esc to dismiss\n────────\n> Auto mode: edits & safe commands auto-approved (shift+tab to cycle)\n────────\n? for shortcuts\n"

// withAgyTrustWait shortens how long a start watches for agy's trust dialog.
func withAgyTrustWait(t *testing.T, wait time.Duration) {
	t.Helper()
	oldWait, oldInit, oldPoll := agyTrustWait, agyInitWait, agyTrustPoll
	agyTrustWait, agyInitWait, agyTrustPoll = wait, wait, 10*time.Millisecond
	t.Cleanup(func() { agyTrustWait, agyInitWait, agyTrustPoll = oldWait, oldInit, oldPoll })
}

// agyTrustScreen is agy's folder-trust dialog as the Antigravity CLI draws it in a folder it has not trusted (#11424).
const agyTrustScreen = "Accessing workspace:\n\n/work/example-project\n\nDo you trust the contents of this project?\n\n" +
	"Antigravity CLI requires permission to read, edit, and execute files here.\n\n> Yes, I trust this folder\n  No, exit\n\n" +
	"  ↑/↓ Navigate · enter Confirm\n                                                   auto · Example model · medium\n"

func agyCompanionHello() map[string]any {
	return map[string]any{
		"runtime":  agyAgent,
		"name":     "Antigravity",
		"agent":    agyAgent,
		"launcher": agyAgent,
		"caps": map[string]any{
			"start":     true,
			"send":      true,
			"interrupt": true,
			"modes":     true,
			"readonly":  true,
			"assistant": true,
		},
		"launchers": []map[string]any{
			{"name": agyAgent, "agent": agyAgent, "models": []proto.AgentModel{{ID: "companion-model"}}},
		},
	}
}

func (c *testAgyClock) set(at time.Time) {
	c.mu.Lock()
	c.now = at
	c.mu.Unlock()
}

func (c *testAgyClock) get() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

type testAgyClock struct {
	mu  sync.Mutex
	now time.Time
}

// agyScaleTranscript is a plausible native export: planner turns with usage and tool calls, tool output, and
// system messages, steps of them.
func agyScaleTranscript(steps int, marker string) string {
	var b strings.Builder
	body := strings.Repeat("The quick brown fox jumps over the lazy dog. ", 40)
	for i := 0; i < steps; i++ {
		switch i % 3 {
		case 0:
			fmt.Fprintf(&b, `{"step_index":%d,"type":"PLANNER_RESPONSE","created_at":"2026-06-01T10:00:%02dZ","model":"gemini-3-pro","input_tokens":%d,"output_tokens":%d,"cache_read_tokens":100,"content":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"ls -la"}}]}`+"\n",
				i, i%60, 1000+i, 10+i, marker+body)
		case 1:
			fmt.Fprintf(&b, `{"step_index":%d,"type":"GENERIC","created_at":"2026-06-01T10:00:%02dZ","content":%q}`+"\n", i, i%60, body)
		default:
			fmt.Fprintf(&b, `{"step_index":%d,"type":"SYSTEM_MESSAGE","created_at":"2026-06-01T10:00:%02dZ","content":%q}`+"\n", i, i%60, body+body)
		}
	}
	return b.String()
}

func agyScaleID(i int) string { return fmt.Sprintf("%08x-0000-4000-8000-%012x", i, i) }

func setupFakeAgyWarm(t *testing.T, extraEnv map[string]string) *fakeAgyWarmFixture {
	t.Helper()
	sh := loginShellProgram()
	if sh == "" {
		t.Skip("no supported login shell")
	}
	if _, err := exec.LookPath(sh); err != nil {
		t.Skipf("login shell %q unavailable: %v", sh, err)
	}
	testBin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tracePath := filepath.Join(t.TempDir(), "trace.ndjson")
	var envLines strings.Builder
	envLines.WriteString("export PERSONA_FAKE_ACP_HELPER=1\n")
	envLines.WriteString("export FAKE_ACP_TRACE=" + shellQuote(tracePath) + "\n")
	for k, v := range extraEnv {
		envLines.WriteString("export " + k + "=" + shellQuote(v) + "\n")
	}
	// Unique name keeps the AST fake-writer routing scoped to this one binding; a
	// generic name like "script" collides with dozens of unrelated locals in testkit.
	agyWarmScript := "#!/bin/sh\n" + envLines.String() + `exec ` + shellQuote(testBin) + ` -test.run=^TestAgyWarmFakeACPHelper$ -- "$@"` + "\n"
	home := t.TempDir()
	binDir := filepath.Join(home, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	exe := fakeexe.Write(t, filepath.Join(binDir, "agy"), agyWarmScript) // agy.exe on Windows (#32726)
	rcLine := "export PATH=" + scriptPath(binDir) + ":$PATH\n"
	for _, rc := range []string{".zshrc", ".bashrc", ".bash_profile"} {
		if err := os.WriteFile(filepath.Join(home, rc), []byte(rcLine), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	clearPersonaHome(t)
	t.Setenv("SHELL", sh)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	agygeminidir.ForgetAll() // fixtures reuse launcher names
	t.Cleanup(agygeminidir.ForgetAll)
	withShellLaunchers(t)
	launcherCache.Lock()
	launcherCache.list = []proto.Launcher{{Name: "agy", Source: "zshrc", Agent: "agy"}}
	launcherCache.Unlock()
	probeCache.Lock()
	oldAt, oldGot := probeCache.at, probeCache.got
	probeCache.at = map[string]time.Time{"agy": time.Now()}
	probeCache.got = map[string]proto.LauncherDetail{"agy": {Agent: "agy"}}
	probeCache.Unlock()
	t.Cleanup(func() {
		probeCache.Lock()
		probeCache.at, probeCache.got = oldAt, oldGot
		probeCache.Unlock()
	})
	realAgy := filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(realAgy, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realAgy, "antigravity-oauth-token"), []byte("tok-v1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realAgy, "settings.json"), []byte(`{"modelProvider":"oauth"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	n := &Node{home: home, dir: filepath.Join(home, ".persona"), logger: log.New(io.Discard, "", 0)}
	t.Cleanup(n.closeAgyModelRunPool)
	return &fakeAgyWarmFixture{
		home:      home,
		realAgy:   realAgy,
		tracePath: tracePath,
		node:      n,
		exePath:   exe,
	}
}

type fakeAgyWarmFixture struct {
	home      string
	realAgy   string
	tracePath string
	node      *Node
	exePath   string
}

// workerPIDs is the PID of each process key's worker, by launcher key.
func (p *agyModelRunPool) workerPIDs() map[string]int {
	out := map[string]int{}
	for launcherKey, w := range p.WorkersByLauncher() {
		if aw := agyWarmWorkerFromMP(w); aw != nil {
			out[launcherKey] = aw.PID()
		}
	}
	return out
}

func mustAgyWarmRun(t *testing.T, n *Node, p proto.ModelRunParams) proto.ModelRunAnswer {
	t.Helper()
	got, err := runModelWithNode(t, n, p)
	a, ok := got.(proto.ModelRunAnswer)
	if err != nil || !ok {
		t.Fatalf("model.run %s: %#v %v", p.Launcher, got, err)
	}
	if !strings.HasPrefix(a.Text, "warm(") {
		t.Fatalf("model.run %s went cold: %q", p.Launcher, a.Text)
	}
	return a
}

const agySwitchConv = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeee0001"

// agyAgentRow builds a fake herdr snapshot entry for a terminal agy pane, optionally reporting a native conversation UUID.
func agyAgentRow(status, pane, tab, ws, cwd, conv string) map[string]any {
	row := agentOf(agyAgent, "", status, pane, tab, ws, cwd, agyAgent)
	if conv != "" {
		row["agent_session"] = map[string]any{
			"source": "herdr:antigravity_cli",
			"agent":  agyAgent,
			"kind":   "id",
			"value":  conv,
		}
	}
	return row
}

// withAgyLauncher registers agy in the shell launcher cache alongside any extra launchers.
func withAgyLauncher(t *testing.T) {
	t.Helper()
	launcherCache.Lock()
	oldAt, oldList := launcherCache.at, launcherCache.list
	launcherCache.at = time.Now()
	launcherCache.list = append(append([]proto.Launcher(nil), oldList...), proto.Launcher{Name: agyAgent, Agent: agyAgent})
	launcherCache.Unlock()
	t.Cleanup(func() {
		launcherCache.Lock()
		launcherCache.at, launcherCache.list = oldAt, oldList
		launcherCache.Unlock()
	})
}

// agyComesUp plays Antigravity CLI in pane w1:p1 when HERDR_AGENT=agy is typed into the shell.
func agyComesUp(t *testing.T, f *fakeHerdr, cwd, conv string, up bool) func() []string {
	t.Helper()
	var cmds []string
	f.after(func(c herdrCall) {
		if c.Method != "pane.send_input" || str(c.Params["pane_id"]) != "w1:p1" {
			return
		}
		typed := str(c.Params["text"])
		if !strings.Contains(typed, "HERDR_AGENT=agy") {
			return
		}
		cmds = append(cmds, typed)
		if !up {
			return
		}
		f.setScreens("w1:p1", "? for shortcuts\n", "? for shortcuts\n")
		f.reply("session.snapshot", snapshot(nil, nil, []any{agyAgentRow(proto.StatusIdle, "w1:p1", "w1:t1", "w1", cwd, conv)}, nil))
	})
	return func() []string { return append([]string(nil), cmds...) }
}

func clearAgyNode(t *testing.T) (*Node, *fakeHerdr, string, string) {
	t.Helper()
	n, f, _, cwd, _ := switchNode(t, proto.StatusIdle, nil)
	withAgyLauncher(t)
	id := otherSession(host.Agent{Agent: agyAgent, PaneID: clearPaneID})
	n.state.put(id, sessionState{Pane: clearPaneID, Launcher: agyAgent, Cwd: cwd, Model: "gemini-4-neon-high", ModelEffort: "high", AppMode: proto.ModePlan})
	f.reply("session.snapshot", snapshot(nil, nil, []any{agyAgentRow(proto.StatusIdle, clearPaneID, "w1:t1", "w1", cwd, agySwitchConv)}, nil))
	f.setScreens(clearPaneID, "? for shortcuts\n", "? for shortcuts\n")
	listSessions(t, n)
	f.reset()
	quitsOn(f, clearPaneID, id, nil, shellPane(clearPaneID, "w1:t1", "w1", cwd, id))
	return n, f, cwd, id
}

const clearPaneID = "w1:p1"

func checkClearRollback(t *testing.T, n *Node, f *fakeHerdr, id string) {
	t.Helper()
	_, err := request(t, n, nodeproto.MethodSessionClear, map[string]any{"session_id": id})
	if refusalCode(err) != proto.CodeClearFailed {
		t.Fatalf("clear = %v, want successful rollback\n%s", err, strings.Join(drove(f), "\n"))
	}
	listSessions(t, n)
	if a, ok := n.agent(id); !ok || a.PaneID != clearPaneID {
		t.Fatalf("original Agent was not restored: %+v", a)
	}
	closesNothing(t, f)
}

func cacheAgyUsageLaunchers(t *testing.T, launchers []proto.Launcher, scripts map[string]string, at time.Time) {
	t.Helper()
	launcherCache.Lock()
	oldList, oldAt, oldScripts := launcherCache.list, launcherCache.at, launcherCache.scripts
	launcherCache.list, launcherCache.at, launcherCache.scripts = launchers, at, scripts
	launcherCache.Unlock()
	t.Cleanup(func() {
		launcherCache.Lock()
		launcherCache.list, launcherCache.at, launcherCache.scripts = oldList, oldAt, oldScripts
		launcherCache.Unlock()
	})
}

// agyCompanionTestDir is a short data directory for the companions of one test, whose runners it reclaims at the end.
func agyCompanionTestDir(t *testing.T) string {
	t.Helper()
	dir := shortTempDir(t)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if listed, err := noderunner.List(ctx, dir); err == nil {
			for _, h := range listed {
				_, _ = noderunner.Reclaim(ctx, dir, string(h.Conv))
			}
		}
	})
	return dir
}
