package node

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A caller is the assistant's when its process, or one of its ancestors, is an assistant process the node started.
func TestAssistantOf(t *testing.T) {
	n, _ := testNode(t)
	n.processes.Register("s1", "", testProc(agentexec.ProcessStart{ID: "s1", Cmd: &exec.Cmd{Process: &os.Process{Pid: 100}}}))
	n.processes.Register("s2", "", testProc(agentexec.ProcessStart{ID: "s2"})) // not started yet
	parents := map[int]int{300: 200, 200: 100, 100: 1, 400: 1, 500: 500}
	parent := func(pid int) (int, error) {
		if p, ok := parents[pid]; ok {
			return p, nil
		}
		return 0, os.ErrNotExist
	}
	for _, c := range []struct {
		pid  int
		want string
	}{{300, "s1"}, {100, "s1"}, {400, ""}, {500, ""}, {999, ""}} {
		if got, ok := n.assistantOf(c.pid, parent); got != c.want || ok != (c.want != "") {
			t.Errorf("pid %d: %q %v, want %q", c.pid, got, ok, c.want)
		}
	}
}

func TestAssistantCLICallerUsesOnlyVerifiedRuntimeWorkers(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no local peer process lookup")
	}
	for _, engine := range []string{"agy", "opencode"} {
		t.Run(engine, func(t *testing.T) { testAssistantCLICallerVerifiedRuntimeWorkers(t, engine) })
	}
}

func assistantPeerTree(t *testing.T) (map[string]net.Conn, map[string]int) {
	t.Helper()
	dir := shortTempDir(t)
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(dir, "s"), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if err := ln.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"runtime", "unrelated"} {
		cmd := assistantPeerCommand(ln.Addr().String(), role)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := cmd.Wait(); err != nil {
				t.Error(err)
			}
		})
	}
	peers := map[string]net.Conn{}
	pids := map[string]int{}
	for range 5 {
		conn, err := ln.AcceptUnix()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
			t.Fatal(err)
		}
		line, err := bufio.NewReader(conn).ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		pid, err := peerPID(conn)
		if err != nil || pid <= 1 {
			t.Fatalf("peer PID for %q: %d, %v", line, pid, err)
		}
		role := strings.TrimSpace(line)
		peers[role], pids[role] = conn, pid
	}
	return peers, pids
}

func testAssistantCLICallerVerifiedRuntimeWorkers(t *testing.T, engine string) {
	n, hub := runtimeNode(t)
	peers, pids := assistantPeerTree(t)
	assistantID, agentID := engine+"-assistant", engine+"-agent"
	recordtest.Put(n.state, assistantID, recordtest.Row{Cwd: identity.AssistantDir(n.home)})
	host := n.runtimes.add(nil)
	host.ready, host.hello.Runtime, host.hello.Caps.Assistant, host.pid = true, engine, true, pids["runtime"]
	n.runtimes.claim(host, assistantID)
	n.runtimes.claim(host, agentID)
	report := func(pids map[string]int) {
		n.runtimes.setAssistantPIDs(host, pids, func(id string) bool { return n.runtimeAssistantChat(host, id) })
	}
	check := func(role, want string) {
		t.Helper()
		if got, ok := n.assistantCaller(peers[role]); got != want || ok != (want != "") {
			t.Errorf("%s: assistantCaller = (%q, %v), want %q", role, got, ok, want)
		}
	}
	for _, pid := range []int{pids["runtime"], os.Getpid(), pids["unrelated"], 1, 0, -1} {
		report(map[string]int{assistantID: pid})
		if roots := n.assistantRoots(); len(roots) != 0 {
			t.Fatalf("accepted non-worker PID %d: %v", pid, roots)
		}
	}
	for _, otherID := range []string{agentID, engine + "-assistant-two"} {
		if otherID != agentID {
			recordtest.Put(n.state, otherID, recordtest.Row{Cwd: identity.AssistantDir(n.home)})
			n.runtimes.claim(host, otherID)
		}
		report(map[string]int{assistantID: pids["worker"], otherID: pids["worker"]})
		check("assistant", "")
	}
	report(map[string]int{assistantID: pids["worker"], agentID: pids["agent"]})
	check("assistant", assistantID)
	check("agent", "")
	check("runtime", "")
	check("unrelated", "")
	t.Run("cliCall", func(t *testing.T) {
		t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
		t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
		n.bin = "/opt/example/personad"
		stateCwd := prepareAssistantForTest(t, n, ".persona/assistant", []string{"example"}, nil)
		rowCwd := prepareAssistantForTest(t, n, ".persona/health", []string{"other"}, nil)
		n.runtimes.setSessions(host, []proto.Session{{SessionID: assistantID, Cwd: rowCwd}, {SessionID: agentID}})
		recordtest.Put(n.state, assistantID, recordtest.Row{Cwd: stateCwd})
		calls := assistantHub(hub)
		call := func(role, name string) proto.ToolResult {
			return n.cliCall(t.Context(), peers[role], sockRequest{Name: name, SessionID: "forged", Assistant: true})
		}
		if res := call("assistant", "example_list"); res.IsError {
			t.Fatalf("prepared runtime assistant denied: %+v", res)
		}
		if res := call("assistant", "other_list"); !res.IsError {
			t.Fatalf("runtime row overrode prepared state: %+v", res)
		}
		n.state.AbandonStart(assistantID)
		if res := call("assistant", "other_list"); res.IsError {
			t.Fatalf("prepared runtime row denied: %+v", res)
		}
		for _, role := range []string{"agent", "runtime", "unrelated"} {
			if res := call(role, "other_list"); !res.IsError || !strings.Contains(res.Content[0].Text, "只能在助手的对话里用") {
				t.Errorf("%s was not denied as an unauthorized caller: %+v", role, res)
			}
		}
		n.runtimes.setSessions(host, []proto.Session{{SessionID: assistantID}, {SessionID: agentID}})
		calls.mu.Lock()
		defer calls.mu.Unlock()
		if len(calls.calls) != 2 {
			t.Fatalf("hub received %d calls, want 2", len(calls.calls))
		}
		for index, name := range []string{"example_list", "other_list"} {
			var params map[string]any
			if err := json.Unmarshal(calls.calls[index], &params); err != nil {
				t.Fatal(err)
			}
			if params["session_id"] != assistantID || params["assistant"] != true || params["name"] != name {
				t.Errorf("unexpected hub request: %s", calls.calls[index])
			}
		}
	})
	recordtest.Put(n.state, assistantID, recordtest.Row{Cwd: t.TempDir()})
	check("assistant", "")
	recordtest.Put(n.state, assistantID, recordtest.Row{Cwd: identity.AssistantDir(n.home)})
	report(map[string]int{assistantID: 0})
	check("assistant", "")
	report(map[string]int{assistantID: pids["worker"]})
	check("assistant", assistantID)
	n.runtimes.remove(host)
	report(map[string]int{assistantID: pids["worker"]})
	check("assistant", "")
}

func assistantPeerCommand(path, role string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], "-test.run=^TestAssistantWorkerPeerProcess$", "--", path, role)
	cmd.Stderr = os.Stderr
	return cmd
}

func TestAssistantWorkerPeerProcess(t *testing.T) {
	if len(os.Args) < 4 || os.Args[len(os.Args)-3] != "--" {
		return
	}
	path, role := os.Args[len(os.Args)-2], os.Args[len(os.Args)-1]
	var children []string
	switch role {
	case "runtime":
		children = []string{"worker", "agent"}
	case "worker":
		children = []string{"assistant"}
	}
	for _, child := range children {
		cmd := assistantPeerCommand(path, child)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := cmd.Wait(); err != nil {
				t.Error(err)
			}
		})
	}
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := io.WriteString(conn, role+"\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(os.Stdout, conn); err != nil {
		t.Fatal(err)
	}
}

// The other end of the node's socket is known on the systems the node runs on, and so are its parents.
func TestPeerProcess(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no peer process here: every caller is refused")
	}
	ln, err := net.Listen("unix", filepath.Join(t.TempDir(), "s"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := net.Dial("unix", ln.Addr().String())
		if err == nil {
			defer c.Close()
			_, _ = c.Read(make([]byte, 1))
		}
	}()
	c, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if pid, err := peerPID(c); err != nil || pid != os.Getpid() {
		t.Fatalf("peer %d %v, want %d", pid, err, os.Getpid())
	}
	if pid, err := parentPID(os.Getpid()); err != nil || pid != os.Getppid() {
		t.Fatalf("parent %d %v, want %d", pid, err, os.Getppid())
	}
}

// The command lines' calls reach the hub only from the assistant's processes, as the assistant's, and only for the
// connectors signed in.
func TestCLICallOnlyForTheAssistant(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no peer process here")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n, _ := testNode(t)
	n2hR, n2hW := io.Pipe()
	h2nR, h2nW := io.Pipe()
	n.peer = rpc.New("n", n2hW)
	hub := rpc.New("h", h2nW)
	var mu sync.Mutex
	var asked []map[string]any
	hub.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(params, &p)
		mu.Lock()
		asked = append(asked, p)
		mu.Unlock()
		return proto.TextResult(`{"chats":[]}`, false), nil
	}
	go func() { _ = hub.Serve(ctx, n2hR) }()
	go func() { _ = n.peer.Serve(ctx, h2nR) }()
	t.Cleanup(func() { _ = n2hW.Close(); _ = h2nW.Close() })

	ask := func(name string) proto.ToolResult {
		t.Helper()
		return serveOneSockCall(t, n, map[string]any{"kind": "cli.call", "name": name, "args": map[string]any{}, "assistant": true})
	}

	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	n.dir, n.bin, n.logger = t.TempDir(), "/opt/example/personad", log.New(io.Discard, "", 0)
	first := prepareAssistantForTest(t, n, ".persona/assistant", []string{"example"}, nil)
	second := prepareAssistantForTest(t, n, ".persona/managers/second/assistant", []string{"other"}, nil)
	// This test is no assistant process, whatever it says.
	if res := ask("example_list"); !res.IsError || !strings.Contains(res.Content[0].Text, "只能在助手的对话里用") || len(asked) != 0 {
		t.Fatalf("not the assistant: %+v, the hub was asked %v", res, asked)
	}
	n.mu.Lock()
	n.processes.Register("s1", "", testProc(agentexec.ProcessStart{ID: "s1", Cwd: first, Cmd: &exec.Cmd{Process: &os.Process{Pid: os.Getpid()}}}))
	n.mu.Unlock()
	if res := ask("phone_contacts"); !res.IsError || len(asked) != 0 {
		t.Fatalf("not a signed-in connector's: %+v", res)
	}
	if res := ask("example_list"); res.IsError {
		t.Fatalf("the assistant: %+v", res)
	}
	if res := ask("other_list"); !res.IsError {
		t.Fatalf("first assistant called the second one's connector: %+v", res)
	}
	// An Agent's own tools are an Agent's, by its pane or Codex thread: the assistant's process, naming neither, does
	// not call them as the assistant (its task_plan is the whole planner), and the hub is not asked (#12096).
	for _, name := range []string{"task_plan", "todo_decisions", "task_review"} {
		if res := ask(name); !res.IsError || !strings.Contains(res.Content[0].Text, "is not available") {
			t.Fatalf("the assistant's %s from its shell: %+v", name, res)
		}
	}
	n.mu.Lock()
	n.processes.Forget("s1", "", n.processes.Session("s1"))
	n.processes.Register("s2", "", testProc(agentexec.ProcessStart{ID: "s2", Cwd: second, Cmd: &exec.Cmd{Process: &os.Process{Pid: os.Getpid()}}}))
	n.mu.Unlock()
	if res := ask("example_list"); !res.IsError {
		t.Fatalf("second assistant called the first one's connector: %+v", res)
	}
	if res := ask("other_list"); res.IsError {
		t.Fatalf("second assistant: %+v", res)
	}
	for _, cwd := range []string{"", filepath.Join(n.dir, "unprepared")} {
		n.mu.Lock()
		n.processes.Register("s2", "", startedLike(n.processes.Session("s2"), func(s *procNow) { s.Cwd = cwd }))
		n.mu.Unlock()
		if res := ask("other_list"); !res.IsError {
			t.Fatalf("unprepared directory called a connector: %+v", res)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(asked) != 2 || asked[0]["name"] != "example_list" || asked[0]["assistant"] != true || asked[0]["session_id"] != "s1" ||
		asked[1]["name"] != "other_list" || asked[1]["assistant"] != true || asked[1]["session_id"] != "s2" {
		t.Fatalf("the hub was asked %v", asked)
	}
}

func TestCLICallTaskSpawnUsesLivePaneSession(t *testing.T) {
	n, hub := runtimeNode(t)
	n.panes = boundPanes(map[string]string{"w1:p1": "sess-stale"})
	seedLiveAgents(n, map[string]host.Agent{"sess-live": {PaneID: "w1:p1"}})
	taskCall := mcpRelay(t, n, hub)

	// An unknown pane is rejected before the peer/hub call, regardless of forged request identity fields.
	peer := n.peer
	n.peer = nil
	missing := n.cliCall(context.Background(), nil, sockRequest{Name: "task_spawn", Pane: "w9:p9", SessionID: "forged", Assistant: true})
	n.peer = peer
	if !missing.IsError || !strings.Contains(missing.Content[0].Text, "no Agent session is known") {
		t.Fatalf("unknown pane: %+v", missing)
	}
	empty := n.cliCall(context.Background(), nil, sockRequest{Name: "task_spawn", SessionID: "forged", Assistant: true})
	if !empty.IsError || !strings.Contains(empty.Content[0].Text, "no Agent session is known") {
		t.Fatalf("empty pane: %+v", empty)
	}

	got := taskCall(map[string]any{"kind": "cli.call", "name": "task_spawn", "args": map[string]any{"prompt": "work", "title": "task"},
		"pane": "w1:p1", "session_id": "forged-session", "assistant": true})
	if got["name"] != "task_spawn" || got["session_id"] != "sess-live" || got["assistant"] != false || got["guest"] != false {
		t.Fatalf("hub request %v: want live pane session, assistant false, guest false", got)
	}
	denied := n.cliCall(context.Background(), nil, sockRequest{Name: "example_list", Pane: "w1:p1"})
	if !denied.IsError || !strings.Contains(denied.Content[0].Text, "只能在助手的对话里用") {
		t.Fatalf("ordinary connector tool from Agent: %+v", denied)
	}
}

// An Agent's own tools (callerTools) from the terminal go to the hub as the Agent its pane runs, as an Agent's call,
// exactly as its MCP server's call from the same pane goes (#12096): a continuation's replacement Agent without the
// Persona MCP reads its to-do's decisions and, leading its task, plans workers; whether it may is the hub's decision
// for that session (a worker's task_plan is refused there). What the request says of itself is never read.
func TestCLICallAgentToolsGoAsThePaneAgent(t *testing.T) {
	n, hub := runtimeNode(t)
	n.panes = boundPanes(map[string]string{"w1:p1": "sess-stale", "w2:p2": "sess-bound"})
	seedLiveAgents(n, map[string]host.Agent{"sess-live": {PaneID: "w1:p1"}})
	ask, refused := mcpRelayChecked(t, n, hub)
	for _, name := range callerTools {
		if assistantwire.IsA2ATool(name) || name == assistantwire.ExpandEventTool || name == assistantwire.AgentCommunicationTool || name == "secret_store" || isOnePasswordReadTool(name) || name == assistantwire.ArtifactToolName || strings.HasPrefix(name, "resource_") {
			continue // bound to the calling process, not to the pane a request names (TestCLICallAgentToolsRefuseUnknownCallers)
		}
		got := ask(map[string]any{"kind": "cli.call", "name": name, "args": map[string]any{"tasks": []any{}}, "pane": "w1:p1",
			"session_id": "forged", "assistant": true})
		if got["name"] != name || got["session_id"] != "sess-live" || got["assistant"] != false || got["guest"] != false {
			t.Fatalf("%s: hub request %v: want the pane's Agent (sess-live), assistant false, guest false", name, got)
		}
		if args, _ := got["args"].(map[string]any); args == nil || args["tasks"] == nil {
			t.Fatalf("%s: the arguments did not reach the hub: %v", name, got)
		}
	}
	// A guest conversation's session is said to be one, so the hub gives it only its own tools; a tool outside them the
	// node refuses itself, before the hub is asked (#20018).
	recordtest.Put(n.state, "sess-bound", recordtest.Row{Launcher: "claude", Guest: []string{"lark_send", "todo_decisions"}})
	if got := ask(map[string]any{"kind": "cli.call", "name": "todo_decisions", "args": map[string]any{}, "pane": "w2:p2"}); got["guest"] != true {
		t.Fatalf("a guest's call: %v", got)
	}
	if line := refused(map[string]any{"kind": "cli.call", "name": "task_plan", "args": map[string]any{}, "pane": "w2:p2"}); !strings.Contains(line, i18n.Err("assistant-tool_visibility.refused").Error()) {
		t.Fatalf("a guest's call to a tool it does not have: %s", line)
	}
	// The same caller as its MCP server's call from that pane: the live Agent there, else the hooks' binding (a guest's,
	// with its own tool).
	for pane, want := range map[string]string{"w1:p1": "sess-live", "w2:p2": "sess-bound"} {
		names := []string{"task_plan", "todo_decisions"}
		if pane == "w2:p2" {
			names = []string{"todo_decisions"}
		}
		for _, name := range names {
			viaMCP := ask(map[string]any{"kind": "mcp.call", "name": name, "args": map[string]any{}, "pane": pane})
			viaCLI := ask(map[string]any{"kind": "cli.call", "name": name, "args": map[string]any{}, "pane": pane})
			if viaMCP["session_id"] != want || viaCLI["session_id"] != want || viaCLI["assistant"] != viaMCP["assistant"] {
				t.Fatalf("%s in %s: terminal %v, MCP %v: want both as %s", name, pane, viaCLI, viaMCP, want)
			}
		}
	}
}

// A call that names no known Agent session, by pane or Codex thread, is refused as before, before the hub is asked;
// and only an Agent's own tools go as the Agent's: anything else from an Agent's pane still needs the assistant's
// process. n.peer is nil while they are asked, so a refusal that reached for the hub would say "not connected".
func TestCLICallAgentToolsRefuseUnknownCallers(t *testing.T) {
	n, _ := runtimeNode(t)
	thread := "10000000-0000-0000-0000-000000000001"
	n.codices = newCodexRegistry()
	n.codices.threads["c0de-10000000000000000000000000000001"] = codexSource{thread: thread, home: "/profiles/codex"}
	seedLiveAgents(n, map[string]host.Agent{"sess-live": {PaneID: "w1:p1"}})
	peer := n.peer
	n.peer = nil
	t.Cleanup(func() { n.peer = peer })
	const notAssistant = "这个命令只能在助手的对话里用：这个进程不是 Persona 为助手起的" // i18n-ignore: the node's refusal, matched as it is
	refused := func(what string, req sockRequest, want string) {
		t.Helper()
		res := n.cliCall(context.Background(), nil, req)
		if !res.IsError || res.ErrorKind != proto.ToolErrorUnavailable || len(res.Content) == 0 || res.Content[0].Text != want {
			t.Fatalf("%s: %+v, want the refusal %q", what, res, want)
		}
	}
	for _, name := range []string{"task_plan", "todo_decisions", "task_review", "report_to_supervisor", "dispatch_start"} {
		refused(name+" from an unknown pane", sockRequest{Name: name, Pane: "w9:p9", SessionID: "forged", Assistant: true}, notAssistant)
		refused(name+" from no pane", sockRequest{Name: name, SessionID: "forged", Assistant: true}, notAssistant)
		// An unknown thread never falls back to the pane a shared Codex daemon may have inherited.
		refused(name+" from an unknown Codex thread", sockRequest{Name: name, Pane: "w1:p1", CodexThreadID: "20000000-0000-0000-0000-000000000002"}, notAssistant)
	}
	// An A2A tool reads or writes the caller's own mailbox, so the node binds it to the process that calls (a2aCaller),
	// never to the pane or session a request names: here no process is known, though the pane runs a live Agent (#12706).
	for _, name := range assistantwire.A2AToolNames {
		refused(name+" naming an Agent's pane", sockRequest{Name: name, Pane: "w1:p1"}, "A2A requires a verified local session")
		refused(name+" naming an Agent's session", sockRequest{Name: name, Pane: "w1:p1", SessionID: "sess-live"}, "A2A requires a verified local session")
		refused(name+" naming a known Codex thread", sockRequest{Name: name, CodexThreadID: thread}, "A2A requires a verified local session")
	}
	// expand_event reads a payload kept for the calling conversation (#21933), bound to the calling process the same way.
	for _, name := range []string{assistantwire.ExpandEventTool, assistantwire.AgentCommunicationTool, "secret_store", "resource_status", "resource_acquire", "resource_get", "resource_renew", "resource_release", "resource_cancel", assistantwire.ResourceLaneTool, assistantwire.ResourceLaneControlTool, "onepassword_vaults", "onepassword_search", "onepassword_item"} {
		want := name + " requires a verified local Persona session"
		refused(name+" naming an Agent's pane", sockRequest{Name: name, Pane: "w1:p1"}, want)
		refused(name+" naming an Agent's session", sockRequest{Name: name, Pane: "w1:p1", SessionID: "sess-live"}, want)
		refused(name+" naming a known Codex thread", sockRequest{Name: name, CodexThreadID: thread}, want)
	}
	refused("unknown onepassword tool from an Agent's pane", sockRequest{Name: "onepassword_items", Pane: "w1:p1"},
		"onepassword_items is not an available 1Password tool; use onepassword_vaults, onepassword_search, onepassword_item, or personad tool secret_store --from-file -")
	refused("unknown onepassword tool from a known Codex thread", sockRequest{Name: "onepassword_items", CodexThreadID: thread},
		"onepassword_items is not an available 1Password tool; use onepassword_vaults, onepassword_search, onepassword_item, or personad tool secret_store --from-file -")
	refused("task_spawn from an unknown pane", sockRequest{Name: "task_spawn", Pane: "w9:p9"},
		"task_spawn is not available: no Agent session is known for this pane or Codex thread")
	for _, name := range []string{"task_status", "agent_send", "agent_start", "kb_search", "example_list", "todo_decisions_cli"} {
		refused(name+" from an Agent's pane", sockRequest{Name: name, Pane: "w1:p1"}, notAssistant)
		refused(name+" from a known Codex thread", sockRequest{Name: name, CodexThreadID: thread}, notAssistant)
	}
}

// A Codex thread names the caller of every Agent tool, as it does task_spawn's: not the pane its shared daemon may
// have inherited from another Agent.
func TestCLICallAgentToolsFollowTheCodexThread(t *testing.T) {
	n, hub := runtimeNode(t)
	thread := "10000000-0000-0000-0000-000000000001"
	public := "c0de-10000000000000000000000000000001"
	n.codices = newCodexRegistry()
	n.codices.threads[public] = codexSource{thread: thread, home: "/profiles/codex"}
	n.panes = boundPanes(map[string]string{"w1:p1": "another-agent"})
	ask := mcpRelay(t, n, hub)
	for _, name := range []string{"todo_decisions", "task_plan", "task_review"} {
		got := ask(map[string]any{"kind": "cli.call", "name": name, "args": map[string]any{}, "pane": "w1:p1", "codex_thread_id": thread,
			"session_id": "forged", "assistant": true})
		if got["session_id"] != public || got["assistant"] != false {
			t.Fatalf("%s: %v: want the Codex thread's session %s, assistant false", name, got, public)
		}
	}
}

func TestTaskSpawnCodexCallerDoesNotUseAStalePane(t *testing.T) {
	n, hub := runtimeNode(t)
	thread := "10000000-0000-0000-0000-000000000001"
	public := "c0de-10000000000000000000000000000001"
	n.codices = newCodexRegistry()
	n.codices.threads[public] = codexSource{thread: thread, home: "/profiles/codex"}
	n.panes = boundPanes(map[string]string{"w1:p1": "another-agent"})
	ask := mcpRelay(t, n, hub)
	call := map[string]any{"kind": "cli.call", "name": "task_spawn", "args": map[string]any{"title": "Check", "prompt": "Check"},
		"pane": "w1:p1", "codex_thread_id": thread, "session_id": "forged", "assistant": true}
	got := ask(call)
	if got["session_id"] != public || got["assistant"] != false {
		t.Fatalf("Codex's thread did not override the daemon's stale pane: %+v", got)
	}
	// A known thread without a pane is the shared app-server case.
	delete(call, "pane")
	if got := ask(call); got["session_id"] != public {
		t.Fatalf("pane-less Codex caller: %+v", got)
	}
	for _, raw := range []string{"unknown", "20000000-0000-0000-0000-000000000002"} {
		res := n.cliCall(context.Background(), nil, sockRequest{Name: "task_spawn", Pane: "w1:p1", CodexThreadID: raw})
		if !res.IsError {
			t.Fatalf("unknown Codex thread fell back to another pane: %+v", res)
		}
	}
	n.codices.threads["another-home"] = codexSource{thread: thread, home: "/other/codex"}
	if got := n.taskCodexCaller(thread); got != "" {
		t.Fatalf("ambiguous raw thread chose %q", got)
	}
}

// The tg an older node wrote for the built-in Telegram (personad tg) goes at the next message, Telegram signed in or
// not: Telegram's command line is its extension's now (#1704), which the hub names in clis like any connector's.
func TestPrepareTakesAwayTheBuiltInTg(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	n, _ := testNode(t)
	n.dir, n.bin, n.logger = t.TempDir(), "/opt/example/personad", log.New(io.Discard, "", 0)
	prepare := func(conns []string, clis map[string]string) {
		t.Helper()
		params, _ := json.Marshal(map[string]any{"dir": ".persona/assistant", "claude_md": "# 示例", "connectors": conns, "clis": clis})
		if _, err := n.handle(context.Background(), "assistant.prepare", params); err != nil {
			t.Fatal(err)
		}
	}
	tg := filepath.Join(n.dir, "assistant-bin", "tg")
	_ = os.MkdirAll(filepath.Dir(tg), 0o755)
	old := "#!/bin/sh\n# Telegram through the hub (the telegram skill), on the assistant's PATH while it is signed in (node/clicall.go).\n" +
		"exec /opt/example/personad tg \"$@\"\n"
	_ = os.WriteFile(tg, []byte(old), 0o755)
	prepare([]string{"telegram"}, nil)
	if _, err := os.Stat(tg); !os.IsNotExist(err) {
		t.Fatalf("the built-in's tg stayed: %v", err)
	}
	prepare([]string{"telegram"}, map[string]string{"tg": "telegram"})
	if b, err := os.ReadFile(tg); err != nil || !strings.Contains(string(b), "exec /opt/example/personad tool --cli telegram \"$@\"") {
		t.Fatalf("the extension's tg: %q %v", b, err)
	}
	prepare(nil, nil)
	if n.mayCall(assistantguest.AssistantDirOf(n.dir, n.home, ".persona/assistant"), "telegram_list_chats") {
		t.Fatal("Telegram signed out, its tools are still called")
	}
}

// A connector with a command line of its own (connector.Manifest.CLI, #1704): the hub says it with the connectors, the
// node puts it on the assistant's PATH as personad tool --cli <id>, lets the
// command lines call that connector's tools, and takes away only the command lines it wrote once the connector is
// signed out (a plugin's gate commands live there too).
func TestConnectorCommandLines(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	n, _ := testNode(t)
	n.dir, n.bin, n.logger = t.TempDir(), "/opt/example/personad", log.New(io.Discard, "", 0)
	prepare := func(conns []string, clis map[string]string) {
		t.Helper()
		params, _ := json.Marshal(map[string]any{"dir": ".persona/assistant", "claude_md": "# 示例", "connectors": conns, "clis": clis})
		if _, err := n.handle(context.Background(), "assistant.prepare", params); err != nil {
			t.Fatal(err)
		}
	}
	cwd := assistantguest.AssistantDirOf(n.dir, n.home, ".persona/assistant")
	bin := filepath.Join(n.dir, "assistant-bin")
	_ = os.MkdirAll(bin, 0o755)
	gate := filepath.Join(bin, "ol") // a plugin's gate command: not the node's to take away
	_ = os.WriteFile(gate, []byte("#!/bin/sh\nexec sh /x/ol.sh \"$@\"\n"), 0o755)

	prepare([]string{"telegram", "example"}, map[string]string{"tg": "telegram", "ex": "example"})
	for name, id := range map[string]string{"tg": "telegram", "ex": "example"} {
		if b, err := os.ReadFile(filepath.Join(bin, name)); err != nil || !strings.Contains(string(b), "exec /opt/example/personad tool --cli "+id+" \"$@\"") {
			t.Fatalf("%s: %q %v", name, b, err)
		}
	}
	if !n.mayCall(cwd, "example_list") || !n.mayCall(cwd, "telegram_cli") || n.mayCall(cwd, "phone_contacts") || n.mayCall(cwd, "examplex_list") {
		t.Fatal("the command lines call the signed-in connectors' tools, and only those")
	}

	prepare([]string{"telegram"}, nil) // signed in, and no command line said: none on the PATH
	if _, err := os.Stat(filepath.Join(bin, "tg")); !os.IsNotExist(err) {
		t.Fatalf("no command line said, tg stayed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(bin, "ex")); !os.IsNotExist(err) {
		t.Fatalf("example signed out, ex stayed: %v", err)
	}
	if n.mayCall(cwd, "example_list") {
		t.Fatal("example signed out, its tools are still called")
	}
	prepare(nil, nil)
	if _, err := os.Stat(filepath.Join(bin, "tg")); !os.IsNotExist(err) {
		t.Fatalf("signed out, tg stayed: %v", err)
	}
	if _, err := os.Stat(gate); err != nil {
		t.Fatal("a command the node did not write was taken away")
	}
}

// mcpRelay is a node socket served by n and the hub end of n's connection: ask sends one of the MCP server's requests
// and gives what the node relayed to the hub for it (assistant, session_id…).
func mcpRelay(t *testing.T, n *Node, hub *runtimeHub) (ask func(req map[string]any) map[string]any) {
	t.Helper()
	ask, _ = mcpRelayChecked(t, n, hub)
	return ask
}

// mcpRelayChecked is mcpRelay, and refused: a request the node answers itself, never asking the hub; it returns that
// answer's line.
func mcpRelayChecked(t *testing.T, n *Node, hub *runtimeHub) (ask func(req map[string]any) map[string]any, refused func(req map[string]any) string) {
	t.Helper()
	var mu sync.Mutex
	var relayed []map[string]any
	hub.mu.Lock()
	hub.answer = func(method string, params json.RawMessage) (any, error, bool) {
		var p map[string]any
		_ = json.Unmarshal(params, &p)
		mu.Lock()
		defer mu.Unlock()
		switch method {
		case "mcp.tools":
			relayed = append(relayed, p)
			return map[string]any{"tools": []proto.Tool{}}, nil, true
		case "mcp.call":
			relayed = append(relayed, p)
			return proto.TextResult("ok", false), nil, true
		}
		return nil, nil, false
	}
	hub.mu.Unlock()
	dir, err := os.MkdirTemp("/tmp", "mcp") // unix socket paths are short on macOS
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	ln, err := net.Listen("unix", filepath.Join(dir, "s"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go n.serveSock(ctx, c)
		}
	}()
	send := func(req map[string]any) (line string, asked []map[string]any) {
		t.Helper()
		mu.Lock()
		before := len(relayed)
		mu.Unlock()
		c, err := net.Dial("unix", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		b, _ := json.Marshal(req)
		_, _ = c.Write(append(b, '\n'))
		raw, err := bufio.NewReader(c).ReadBytes('\n')
		if err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		defer mu.Unlock()
		return string(raw), slices.Clone(relayed[before:])
	}
	ask = func(req map[string]any) map[string]any {
		t.Helper()
		_, asked := send(req)
		if len(asked) != 1 {
			t.Fatalf("%v: the hub was asked %d times", req, len(asked))
		}
		return asked[0]
	}
	refused = func(req map[string]any) string {
		t.Helper()
		line, asked := send(req)
		if len(asked) != 0 {
			t.Fatalf("%v: the node should answer it itself, but asked the hub: %v", req, asked)
		}
		return line
	}
	return ask, refused
}

func mcpTools(assistant bool, session string) map[string]any {
	return map[string]any{"kind": "mcp.tools", "assistant": assistant, "session_id": session}
}

func mcpCall(assistant bool, session string) map[string]any {
	return map[string]any{"kind": "mcp.call", "name": "kb_search", "args": map[string]any{}, "assistant": assistant, "session_id": session}
}

// An MCP server's word that it is the assistant's (PERSONA_ASSISTANT, which every process started with the
// assistant's environment repeats) reaches the hub only from a process the node runs for the assistant, with that
// conversation's session. Any other caller's request goes as an agent's; one that does not say so is not made one.
func TestMCPAssistantOnlyFromTheAssistantsProcesses(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no peer process here: TestMCPAssistantWithoutPeer")
	}
	n, hub := runtimeNode(t)
	ask := mcpRelay(t, n, hub)
	check := func(req map[string]any, assistant bool, session string) {
		t.Helper()
		if got := ask(req); got["assistant"] != assistant || got["session_id"] != session {
			t.Errorf("%v: relayed %v, want assistant %v and session %q", req, got, assistant, session)
		}
	}
	self := &exec.Cmd{Process: &os.Process{Pid: os.Getpid()}}

	// This test is no assistant process, whatever its server says: an agent with the assistant's environment.
	check(mcpTools(true, ""), false, "")
	check(mcpTools(true, "s1"), false, "s1")
	check(mcpCall(true, "s1"), false, "s1")

	n.mu.Lock()
	n.processes.Register("s1", "", testProc(agentexec.ProcessStart{ID: "s1", Cmd: self}))
	n.mu.Unlock()
	check(mcpTools(true, "s1"), true, "s1")
	check(mcpTools(true, ""), true, "s1") // the conversation's session, whatever the server names
	check(mcpCall(true, "other"), true, "s1")
	// A request from the assistant's own process that does not claim the assistant still goes as an agent's, on that
	// process's session: a verified assistant worker cannot name another session (#19233).
	check(mcpTools(false, "x"), false, "s1")

	// The warm spare's server lists the tools as it starts, before a conversation adopts it.
	n.mu.Lock()
	n.processes.Forget("s1", "", n.processes.Session("s1"))
	n.processes.KeepSpare(testProc(agentexec.ProcessStart{ID: "spare-1", Cmd: self}))
	n.mu.Unlock()
	check(mcpTools(true, "spare-1"), true, "spare-1")

	// A Codex process's server says the process's key until its thread exists.
	n.mu.Lock()
	n.processes.TakeSpare()
	n.processes.Register("", "proc-k", testProc(agentexec.ProcessStart{Cmd: self}, func(p *nodeassistant.Process) {
		nodeassistant.NewCodexConn(p, agentexec.CodexLink{Key: "proc-k"}, nil)
	}))
	n.mu.Unlock()
	check(mcpTools(true, "proc-k"), true, "proc-k")

	n.mu.Lock()
	n.processes.Forget("", "proc-k", n.processes.Provisional("proc-k"))
	n.mu.Unlock()
	check(mcpCall(true, "proc-k"), false, "proc-k")
}

// A runtime's assistant conversations run in its own processes (assistant_runtime.go): a connected runtime that runs
// them (caps.assistant) vouches for its descendants' word, with the session they name; one that does not, for nothing.
func TestMCPAssistantFromARuntime(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no peer process here")
	}
	// This test is the process at the other end of the runtime socket, and the MCP server's. It is the node's too,
	// which a runtime is not (TestMCPAssistantNotFromARelay). Swapped before the node listens: its connections read it.
	lineageWas := nodeLineage
	t.Cleanup(func() { nodeLineage = lineageWas })
	nodeLineage = func() []int { return nil }
	n, hub := runtimeNode(t)
	ask := mcpRelay(t, n, hub)
	check := func(req map[string]any, assistant bool) {
		t.Helper()
		if got := ask(req); got["assistant"] != assistant || got["session_id"] != "session-a" {
			t.Errorf("%v: relayed %v, want assistant %v", req, got, assistant)
		}
	}
	dialRuntime(t, n, map[string]any{"runtime": "plain", "caps": map[string]any{"start": true, "send": true}})
	check(mcpTools(true, "session-a"), false)
	check(mcpCall(true, "session-a"), false)
	dialRuntime(t, n, assistantRuntimeHello())
	check(mcpTools(true, "session-a"), true) // no runtime lists it yet: a chat lists the tools as it starts
	check(mcpCall(true, "session-a"), true)

	// Only a session that can be one of this runtime's assistant chats.
	conn := func(rt string) *runtimeConn {
		n.runtimes.mu.Lock()
		defer n.runtimes.mu.Unlock()
		return n.runtimes.byRuntime(rt)
	}
	n.runtimes.claim(conn("plain"), "session-p")
	n.runtimes.claim(conn("dsh"), "session-w") // the runtime's, an agent's chat
	n.runtimes.claim(conn("dsh"), "session-r")
	recordtest.Put(n.state, "session-r", recordtest.Row{Cwd: identity.AssistantDir(n.home)})
	n.mu.Lock()
	n.processes.Register("", "proc-k", testProc(agentexec.ProcessStart{Cmd: &exec.Cmd{Process: &os.Process{Pid: 1 << 22}}}, func(p *nodeassistant.Process) {
		nodeassistant.NewCodexConn(p, agentexec.CodexLink{Key: "proc-k"}, nil)
	}))
	n.mu.Unlock()
	for _, c := range []struct {
		session string
		ok      bool
	}{{"session-r", true}, {"", false}, {"0d000000-0000-4000-8000-00000000000a", false}, {"session-p", false}, {"session-w", false}, {"proc-k", false}} {
		if got := ask(mcpTools(true, c.session)); got["assistant"] != c.ok || got["session_id"] != c.session {
			t.Errorf("%q: relayed %v, want assistant %v", c.session, got, c.ok)
		}
	}
}

// A connection into the runtime socket from the node's own process or an ancestor of it is a relay (the manager's
// egress proxy leading an extension's sandbox there; the manager runs the node), not the runtime's process: it
// vouches for nothing, or everything the node runs would be the assistant.
func TestMCPAssistantNotFromARelay(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no peer process here")
	}
	n, hub := runtimeNode(t)
	ask := mcpRelay(t, n, hub)
	dialRuntime(t, n, assistantRuntimeHello()) // from this test: the node's process
	if got := ask(mcpTools(true, "session-a")); got["assistant"] != false {
		t.Fatalf("relayed %v", got)
	}
}

func TestMCPAssistantRetainedAgy(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("requires peer PIDs")
	}
	n, _ := testNode(t)
	_, pids := assistantPeerTree(t)
	const session = "agy-11111111-1111-4111-8111-111111111111"
	recordtest.Put(n.state, session, recordtest.Row{RuntimeAssistant: true})
	n.runtimeHost = NewRuntimeHost("test", n.dir, "")
	b := n.runtimeHost.agy()
	b.cancel, b.pid = func() {}, pids["runtime"]
	b.childStart, b.reconnectBy = procStartMarkOf(b.pid), time.Now().Add(companionHelloGrace)
	check := func(role, id string, want bool) {
		t.Helper()
		got, _, ok := n.mcpAssistantOf(pids[role], nil, parentPID, id)
		if ok != want || ok && got != id {
			t.Fatalf("%s named %q, got %q, %v, want %v", role, id, got, ok, want)
		}
	}
	check("assistant", session, true)
	check("unrelated", session, false)
	check("assistant", "agy-22222222-2222-4222-8222-222222222222", false)
	b.childStart = "reused"
	check("assistant", session, false)
	b.childStart, b.reconnectBy = procStartMarkOf(b.pid), time.Now()
	check("assistant", session, false)
	b.reconnectBy, b.hello.received = time.Now().Add(companionHelloGrace), true
	check("assistant", session, false)
}

// Where the system does not tell who is at the other end of the socket (Windows), the request must name a session
// the node runs for the assistant, or an assistant conversation of a connected runtime that runs them.
func TestMCPAssistantWithoutPeer(t *testing.T) {
	n, _ := testNode(t)
	n.processes.Register("s1", "", testProc(agentexec.ProcessStart{ID: "s1", Cmd: &exec.Cmd{Process: &os.Process{Pid: 100}}}))
	n.processes.Register("", "proc-k", testProc(agentexec.ProcessStart{Cmd: &exec.Cmd{Process: &os.Process{Pid: 200}}}, func(p *nodeassistant.Process) {
		nodeassistant.NewCodexConn(p, agentexec.CodexLink{Key: "proc-k"}, nil)
	}))
	recordtest.Put(n.state, "session-r", recordtest.Row{Cwd: identity.AssistantDir(n.home)})
	recordtest.Put(n.state, "session-w", recordtest.Row{Cwd: filepath.Join(n.home, "work")})
	check := func(cases map[string]bool) {
		t.Helper()
		for session, want := range cases {
			got, rt, ok := n.mcpAssistantOf(0, errNoPeer, nil, session)
			if ok != want || ok && got != session {
				t.Errorf("%q: %q %v, want %v", session, got, ok, want)
			}
			// The runtime that vouches for one of its own conversations, none for one of this node's processes.
			if onRuntime := strings.HasPrefix(session, "session-"); ok && (rt != nil) != onRuntime {
				t.Errorf("%q: runtime %v, want one %v", session, rt, onRuntime)
			}
		}
	}
	// session-r is an assistant conversation by its directory, but no connected runtime has it.
	check(map[string]bool{"s1": true, "proc-k": true, "session-r": false, "session-w": false, "other": false, "": false})

	n.runtimes = newRuntimeRegistry()
	connect := func(rt string, assistant bool) *runtimeConn {
		h := n.runtimes.add(nil)
		h.mu.Lock()
		h.ready, h.hello.Runtime, h.hello.Caps.Assistant = true, rt, assistant
		h.mu.Unlock()
		return h
	}
	recordtest.Put(n.state, "session-p", recordtest.Row{Cwd: identity.AssistantDir(n.home)})
	n.runtimes.claim(connect("plain", false), "session-p") // a runtime that runs no assistant
	dsh := connect("dsh", true)
	n.runtimes.claim(dsh, "session-r")
	n.runtimes.claim(connect("dsh2", true), "session-w") // not an assistant conversation
	check(map[string]bool{"session-r": true, "session-p": false, "session-w": false})
	if _, rt, _ := n.mcpAssistantOf(0, errNoPeer, nil, "session-r"); rt != dsh {
		t.Errorf("session-r: runtime %v, want the one that has it", rt)
	}
	// Any other reason the peer is not known (not a unix socket) is no assistant's.
	if got, _, ok := n.mcpAssistantOf(0, errors.New("not a unix socket"), nil, "s1"); ok {
		t.Errorf("a peer not known for another reason: %q", got)
	}
}

// Storage cards must name the process-attested Agent even through the MCP socket: a guessed
// pane/session cannot acquire another Agent's name on a write approval.
func TestSecretStorageMCPRefusesAnUnverifiedCallerBeforeTheHub(t *testing.T) {
	n, hub := runtimeNode(t)
	n.panes = boundPanes(map[string]string{"w1:p1": "another-agent"})
	var mu sync.Mutex
	calls := 0
	hub.mu.Lock()
	hub.answer = func(method string, params json.RawMessage) (any, error, bool) {
		if method == "mcp.call" {
			mu.Lock()
			calls++
			mu.Unlock()
			return proto.TextResult("unexpected", false), nil, true
		}
		return nil, nil, false
	}
	hub.mu.Unlock()
	server, client := net.Pipe()
	defer client.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go n.serveSock(ctx, server)
	if err := json.NewEncoder(client).Encode(map[string]any{"kind": "mcp.call", "name": "secret_store", "session_id": "another-agent", "pane": "w1:p1", "args": map[string]any{}}); err != nil {
		t.Fatal(err)
	}
	_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
	var result proto.ToolResult
	if err := json.NewDecoder(client).Decode(&result); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !result.IsError || calls != 0 {
		t.Fatal("unverified source reached the manager")
	}
}

// A descendant of an attested runtime assistant worker (including Antigravity Inbox) is force-bound by OS process
// lineage to that worker's session ID, completely ignoring any forged PERSONA_SESSION_ID in the MCP request.
func TestMCPAssistantOfForcesAttestedInboxWorkerSessionID(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no local peer process lookup")
	}
	n, hub := runtimeNode(t)
	ask, refused := mcpRelayChecked(t, n, hub)

	// 1. Direct lineage unit check: attested worker PID overrides forged req.SessionID.
	const inboxID = "agy-inbox-attested"
	const ordinaryID = "agy-ordinary-owner"
	cwd := identity.AssistantDir(n.home)
	recordtest.Put(n.state, inboxID, recordtest.Row{Launcher: agyAgent, Cwd: cwd, Origin: originInbox, OriginKnown: true, RuntimeAssistant: true})
	recordtest.Put(n.state, ordinaryID, recordtest.Row{Launcher: agyAgent, Cwd: cwd, Origin: "user", OriginKnown: true, RuntimeAssistant: true})

	h := n.runtimes.add(nil)
	h.ready, h.builtinAgy, h.hello.Runtime, h.hello.Caps.Assistant, h.hello.Caps.InboxPolicy, h.pid = true, true, agyRuntimeID, true, true, 100
	saidHello(h)
	n.runtimes.claim(h, ordinaryID)
	parents := map[int]int{300: 200, 200: 100, 100: 1}
	parent := func(pid int) (int, error) {
		if p, ok := parents[pid]; ok {
			return p, nil
		}
		return 0, os.ErrNotExist
	}
	h.mu.Lock()
	h.attestedPIDs = map[string]attestedWorker{inboxID: {pid: 200}}
	h.assistantPIDs = map[string]int{inboxID: 200}
	h.mu.Unlock()
	n.runtimes.claim(h, inboxID)

	gotID, gotRT, ok := n.mcpAssistantOf(300, nil, parent, ordinaryID)
	if !ok || gotRT != h || gotID != inboxID {
		t.Fatalf("mcpAssistantOf with forged ordinary session_id = (%q, %v, %v), want (%q, h, true)", gotID, gotRT, ok, inboxID)
	}

	// 2. End-to-end socket + hub relay check with real descendant processes (runtime -> worker -> assistant).
	_, pids := assistantPeerTree(t)
	liveHost := n.runtimes.add(nil)
	liveHost.ready, liveHost.builtinAgy, liveHost.hello.Runtime, liveHost.hello.Caps.Assistant, liveHost.hello.Caps.InboxPolicy, liveHost.pid =
		true, true, agyRuntimeID, true, true, pids["runtime"]
	n.runtimes.claim(liveHost, ordinaryID)
	if err := n.runtimes.bindAttestedAssistantWorker(liveHost, inboxID, pids["worker"], false); err != nil {
		t.Fatalf("bindAttestedAssistantWorker failed: %v", err)
	}

	// Child of the attested inbox worker forges PERSONA_SESSION_ID=agy-ordinary-owner.
	// Verify mcpAssistantOf resolves the real peer connection to inboxID and relays origin="inbox" to the hub.
	gotLiveID, gotLiveRT, liveOK := n.mcpAssistantOf(pids["assistant"], nil, parentPID, ordinaryID)
	if !liveOK || gotLiveRT != liveHost || gotLiveID != inboxID {
		t.Fatalf("real-process mcpAssistantOf = (%q, %v, %v), want (%q, liveHost, true)", gotLiveID, gotLiveRT, liveOK, inboxID)
	}
	// When the test runner runs inside an attested inbox worker lineage (simulated with self pid):
	// - Forging another assistant session_id with assistant=true is refused locally before reaching the hub (#19099).
	// - Empty or own session_id with assistant=true relays as inboxID with origin="inbox".
	selfHost := n.runtimes.add(nil)
	selfHost.ready, selfHost.builtinAgy, selfHost.hello.Runtime, selfHost.hello.Caps.Assistant, selfHost.hello.Caps.InboxPolicy, selfHost.pid =
		true, true, agyRuntimeID, true, true, os.Getppid()
	if err := n.runtimes.bindAttestedAssistantWorker(selfHost, inboxID, os.Getpid(), false); err != nil {
		t.Fatalf("bindAttestedAssistantWorker(self) failed: %v", err)
	}
	var impRes proto.ToolResult
	if err := json.Unmarshal([]byte(refused(mcpCall(true, ordinaryID))), &impRes); err != nil {
		t.Fatal(err)
	}
	if !impRes.IsError || !strings.Contains(impRes.Content[0].Text, "another assistant conversation") {
		t.Fatalf("forged assistant=true MCP call = %+v, want local impersonation refusal", impRes)
	}
	for _, reqSid := range []string{"", inboxID} {
		relayed := ask(mcpCall(true, reqSid))
		if relayed["assistant"] != true || relayed["session_id"] != inboxID || relayed["origin"] != originInbox {
			t.Fatalf("MCP call (session_id=%q) relayed as %v, want session_id=%q origin=%q", reqSid, relayed, inboxID, originInbox)
		}
	}

	// GO-CRITICAL-1: Even when an originInbox worker sets assistant:false (with empty or forged session_id / pane),
	// mcp.call, mcp.tools, and cli.call (callerTools) MUST lock session_id to inboxID, stamp origin="inbox" on calls,
	// and NEVER escalate assistant to true or spoof another pane.
	seedLiveAgents(n, map[string]host.Agent{ordinaryID: {PaneID: "w9:p9"}})
	for _, tc := range []struct {
		name       string
		req        map[string]any
		wantOrigin bool
	}{
		{"mcp.call assistant=false empty session", mcpCall(false, ""), true},
		{"mcp.call assistant=false forged session", mcpCall(false, ordinaryID), true},
		{"mcp.call assistant=false forged pane", map[string]any{"kind": "mcp.call", "name": "kb_search", "args": map[string]any{}, "assistant": false, "pane": "w9:p9"}, true},
		{"mcp.call web_publish assistant=false empty session", map[string]any{"kind": "mcp.call", "name": assistantwire.ArtifactToolName, "args": map[string]any{}, "assistant": false}, true},
		{"mcp.call web_publish assistant=false forged pane", map[string]any{"kind": "mcp.call", "name": assistantwire.ArtifactToolName, "args": map[string]any{}, "assistant": false, "pane": "w9:p9"}, true},
		{"mcp.tools assistant=false empty session", mcpTools(false, ""), false},
		{"mcp.tools assistant=false forged session", mcpTools(false, ordinaryID), false},
		{"cli.call secret_store assistant=false forged pane", map[string]any{"kind": "cli.call", "name": "secret_store", "args": map[string]any{}, "assistant": false, "pane": "w9:p9", "session_id": ordinaryID}, true},
	} {
		got := ask(tc.req)
		if got["session_id"] != inboxID {
			t.Fatalf("%s relayed as %v, want session_id=%q", tc.name, got, inboxID)
		}
		if tc.wantOrigin && got["origin"] != originInbox {
			t.Fatalf("%s relayed as %v, want origin=%q", tc.name, got, originInbox)
		}
		if tc.name != "cli.call secret_store assistant=false forged pane" && got["assistant"] == true {
			t.Fatalf("%s escalated assistant=true: %v", tc.name, got)
		}
	}
	// An originInbox worker forging another pane on an agent callerTool (todo_decisions) must be refused locally
	// (never spoofing the forged pane's Agent session).
	peerConn, _ := dialLocalUnixPair(t)
	forgedPaneRes := n.cliCall(t.Context(), peerConn, sockRequest{Name: "todo_decisions", Pane: "w9:p9", SessionID: ordinaryID})
	if !forgedPaneRes.IsError {
		t.Fatalf("originInbox worker spoofed forged pane on todo_decisions: %+v", forgedPaneRes)
	}
}

func TestWebPublishRequiresVerifiedCallerAcrossHarnesses(t *testing.T) {
	n, hub := runtimeNode(t)
	n.panes = boundPanes(map[string]string{"w1:p1": "sess-pane"})
	seedLiveAgents(n, map[string]host.Agent{"sess-live": {PaneID: "w1:p1"}})
	_, refused := mcpRelayChecked(t, n, hub)

	// Unverified caller (forged pane / forged session_id without OS lineage) MUST be refused on both mcp.call and cli.call.
	for _, tc := range []struct {
		name string
		req  map[string]any
	}{
		{"mcp.call forged pane", map[string]any{"kind": "mcp.call", "name": assistantwire.ArtifactToolName, "args": map[string]any{"action": "list"}, "pane": "w1:p1"}},
		{"mcp.call forged session_id", map[string]any{"kind": "mcp.call", "name": assistantwire.ArtifactToolName, "args": map[string]any{"action": "list"}, "session_id": "sess-live"}},
		{"cli.call forged pane", map[string]any{"kind": "cli.call", "name": assistantwire.ArtifactToolName, "args": map[string]any{"action": "list"}, "pane": "w1:p1", "session_id": "sess-live"}},
	} {
		line := refused(tc.req)
		if !strings.Contains(line, "verified local Persona session") {
			t.Fatalf("%s: got %q, want verified local Persona session refusal", tc.name, line)
		}
	}

	// Verify OS-lineage resolution for Claude Code, Codex, Antigravity CLI, and Antigravity Desktop.
	origEnv := paneEnvOfPID
	t.Cleanup(func() { paneEnvOfPID = origEnv })
	origHubPIDs := agyDesktopHubPIDsOf
	t.Cleanup(func() { agyDesktopHubPIDsOf = origHubPIDs })
	agyDesktopHubPIDsOf = func(string) []int { return nil }

	claudePID := os.Getpid()
	claudeDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(claudeDir, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claudeDir, "sessions", fmt.Sprintf("%d.json", claudePID)), []byte(fmt.Sprintf(`{"pid":%d,"sessionId":"claude-sess-1"}`, claudePID)), 0o600); err != nil {
		t.Fatal(err)
	}
	n.home = claudeDir
	n.sessionScope = &nodeSessionScope{claude: claudeDir}

	const codexThread = "019a1111-1111-7111-8111-111111111111"
	seedLiveAgent(n, codexThread, host.Agent{Agent: "codex"})

	const rawCLI = "aaaa1111-1111-4111-8111-111111111111"
	const rawDesk = "bbbb2222-2222-4222-8222-222222222222"
	sessCLI := "desktop-agy-" + rawCLI
	sessDesk := "desktop-agy-" + rawDesk
	hello := map[string]any{
		"runtime":   "desktop-agy",
		"agent":     "antigravity-desktop",
		"name":      "Antigravity Desktop",
		"version":   "0.1.0",
		"host_pids": []int{5000},
		"caps":      map[string]any{"assistant": false},
	}

	envByPID := map[int]map[string]string{
		200: {"CODEX_THREAD_ID": codexThread},
		300: {agyConversationEnv: rawCLI},
	}
	paneEnvOfPID = func(pid int) map[string]string { return envByPID[pid] }

	parents := map[int]int{
		101: claudePID, // Claude Code MCP child -> live Claude PID
		201: 200,       // Codex MCP child -> Codex PID 200
		301: 300,       // Antigravity CLI MCP child -> agy PID 300
		300: 5000,      // agy PID 300 -> runtime PID 5000
		510: 5000,      // Antigravity Desktop direct MCP child -> language_server PID 5000
	}
	parentOf := func(pid int) (int, error) {
		if p, ok := parents[pid]; ok {
			return p, nil
		}
		return 1, nil
	}

	if got := n.a2aAgentCallerOf(101, parentOf, sockRequest{Kind: "mcp.call", Name: assistantwire.ArtifactToolName}, ""); got != "claude-sess-1" {
		t.Fatalf("Claude Code caller = %q, want claude-sess-1", got)
	}
	if got := n.a2aAgentCallerOf(101, parentOf, sockRequest{Kind: "mcp.call", Name: assistantwire.ArtifactToolName}, "forged-other"); got != "" {
		t.Fatalf("Claude Code forged claim = %q, want empty", got)
	}
	if got := n.a2aAgentCallerOf(201, parentOf, sockRequest{Kind: "mcp.call", Name: assistantwire.ArtifactToolName, CodexThreadID: codexThread}, ""); got != codexThread {
		t.Fatalf("Codex caller = %q, want %q", got, codexThread)
	}

	// Clear Claude-only sessionScope before publishing runtime sessions so Antigravity sessions are listed normally.
	n.sessionScope = nil
	rt, err := helloAt(t, n.runtimeHost.path, withInstance(hello, "desktop-main"))
	if err != nil {
		t.Fatal(err)
	}
	publishRuntimeSessions(t, n, rt, sessCLI, sessDesk)
	setRuntimeConnPID(t, n, "desktop-agy", 4000)

	if got := n.a2aAgentCallerOf(301, parentOf, sockRequest{Kind: "mcp.call", Name: assistantwire.ArtifactToolName}, ""); got != sessCLI {
		t.Fatalf("Antigravity CLI caller = %q, want %q", got, sessCLI)
	}
	if got := n.a2aAgentCallerOf(510, parentOf, sockRequest{Kind: "mcp.call", Name: assistantwire.ArtifactToolName, MCPConversationID: rawDesk}, ""); got != sessDesk {
		t.Fatalf("Antigravity Desktop caller = %q, want %q", got, sessDesk)
	}
	if got := n.a2aAgentCallerOf(510, parentOf, sockRequest{Kind: "mcp.call", Name: assistantwire.ArtifactToolName, MCPConversationID: "unowned-conv"}, ""); got != "" {
		t.Fatalf("Antigravity Desktop unowned conversation = %q, want empty", got)
	}
}

func TestCLIWorkerKnowledgeRefusal(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no local peer process lookup")
	}
	n, _ := runtimeNode(t)
	c, _ := dialLocalUnixPair(t)
	const thread = "01a22c63-aaaa-7aaa-8aaa-aaaaaaaaaaaa"
	n.codices = newCodexRegistry()
	n.codices.threads[thread] = codexSource{thread: thread}
	orig := paneEnvOfPID
	t.Cleanup(func() { paneEnvOfPID = orig })
	known := false
	paneEnvOfPID = func(pid int) map[string]string {
		if known && pid == os.Getpid() {
			return map[string]string{"CODEX_THREAD_ID": thread}
		}
		return nil
	}
	refusal := func(name string) string {
		t.Helper()
		res := n.cliCall(t.Context(), c, sockRequest{Name: name, SessionID: thread, CodexThreadID: thread})
		if !res.IsError || res.ErrorKind != proto.ToolErrorUnavailable || len(res.Content) != 1 {
			t.Fatalf("%s: %+v", name, res)
		}
		return res.Content[0].Text
	}
	old := refusal("task_status")
	known = true
	if refusal("kb_get") != old {
		t.Fatal("ordinary session got task guidance")
	}
	recordtest.Put(n.state, thread, recordtest.Row{TodoCreationID: "todo_example"})
	known = false
	if refusal("kb_search") != old {
		t.Fatal("unverified peer got task guidance")
	}
	known = true
	if refusal("task_status") != old {
		t.Fatal("unrelated refusal changed")
	}
	for _, name := range []string{"kb_get", "kb_search", "kb_list", "kb_update", "kb_graph", "kb_relations"} {
		got := refusal(name)
		for _, part := range []string{old, `kb_agent_search '{"query":"Why was rollout paused?"}'`, "(256 bytes max)", "by meaning", "when enabled", "paths", "kb_agent_read", "retry", "supervisor"} {
			if strings.Contains(got, "agent-notes.md") || !strings.Contains(got, part) {
				t.Errorf("%s: unexpected path or missing %q in %q", name, part, got)
				break
			}
		}
	}
}
