package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/mcpserver"
	"github.com/nwverse/persona/server/internal/node/secgate/readonlyreport"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

func mustNoErr(t *testing.T, err error) {
	if err != nil {
		t.Fatal(err)
	}
}

// boundPanes is a pane book with just these bindings, pane → session.
func boundPanes(saved map[string]string) panes.PaneBook { return panes.SeededForTest(saved, nil, nil) }

// boundTo is the session the node has bound to pane, "" for none.
func boundTo(n *Node, pane string) string {
	return n.panes.View().Session(pane)
}

func bindReadonlyReport(t *testing.T, n *Node, pane, session string) string {
	n.mu.Lock()
	n.panes.Bind(n.paneGrants(), pane, session)
	n.mu.Unlock()
	tok, err := n.issueReadonlyReports()
	mustNoErr(t, err)
	n.panes.BindGrant(n.paneGrants(), tok, pane, session, 0)
	return tok
}

func TestReadOnlyCodexLauncherDiscovery(t *testing.T) {
	skipPOSIXOnWindows(t, "codex launchers from ~/.zshrc and PATH scripts")
	t.Run("zshrc", func(t *testing.T) {
		list := byName(listFrom(t, "alias codex-unsafe='codex --yolo'\nalias codex-safe='codex --model example'\n"))
		if !list["codex-unsafe"].ReadonlyUnsupported || list["codex-safe"].Agent != "codex" || list["codex-safe"].ReadonlyUnsupported {
			t.Fatalf("shell launchers: %+v", list)
		}
	})
	t.Run("path", func(t *testing.T) {
		dir := t.TempDir()
		bad := filepath.Join(dir, "codex-unsafe")
		writeScript(t, bad, "#!/bin/sh\nexec codex -c sandbox_mode=workspace-write \"$@\"\n", 0o755)
		writeScript(t, filepath.Join(dir, "codex-safe"), "#!/bin/sh\nexec codex --model example \"$@\"\n", 0o755)
		list, _, _ := pathLaunchers(dir, nil)
		byName := byName(list)
		if !byName["codex-unsafe"].ReadonlyUnsupported || byName["codex-safe"].Source != "path" || byName["codex-safe"].ReadonlyUnsupported {
			t.Fatalf("PATH launchers: %+v", list)
		}
		if !codexPathReadonlyUnsupported(bad) || codexPathReadonlyUnsupported(filepath.Join(dir, "codex-safe")) {
			t.Fatal("read-only start disagrees with PATH discovery")
		}
	})
	t.Run("persona", func(t *testing.T) {
		shellLaunchers(t)
		n, _, _ := startNode(t)
		n.setCatalog([]proto.ManagedLauncher{
			{Name: "managed-conflict", Agent: "codex", Args: []string{"--ask-for-approval=never"}, Withheld: true},
			{Name: "managed-safe", Agent: "codex", Args: []string{"--model", "example"}, Withheld: true},
		})
		res, err := request(t, n, "launchers.list", map[string]any{"cache_only": true})
		mustNoErr(t, err)
		for _, row := range res["launchers"].([]any) {
			l := row.(map[string]any)
			if l["name"] == "managed-conflict" && l["agent_type"] == "codex" && l["readonly_unsupported"] == true {
				return
			}
		}
		t.Fatalf("no managed conflict advertised: %+v", res)
	})
}

func TestReadOnlyCodexTerminalStart(t *testing.T) {
	for _, tc := range []struct {
		name, launcher, mode string
		argv                 []string
	}{
		{"plain", "codex", "plan", []string{"codex"}},
		{"alias", "code-alias", "plan", []string{"codex", "--model", "sample-model"}},
		{"writable", "code-alias", "acceptEdits", []string{"codex", "--full-auto", "-m", "sample-model"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withCodexLaunchers(t, map[string][]string{tc.launcher: tc.argv})
			n, _, _, _ := codexStartHerdr(t, 0)
			res, err := request(t, n, "session.start", map[string]any{
				"cwd": "~/proj", "launcher": tc.launcher, "permission_mode": tc.mode, "prompt": "Inspect the project",
			})
			mustNoErr(t, err)
			session := decodeSessions(t, []any{res["session"]})[0]
			if session.SessionID != startThread || session.Agent != "codex" {
				t.Fatalf("start did not produce the Codex session: %+v", session)
			}
			want := slices.Clone(tc.argv)
			if tc.mode == "plan" {
				want = append(want, codexCapabilitySpecFor(codexCapReadOnly).cliReadOnlyArgs()...)
				want = wantReadonlyReports(want, n.bin)
			}
			if !slices.Equal(ran, want) {
				t.Fatalf("started with %q, want %q", ran, want)
			}
			requireReadonlyReportGrant(t, n, ranReportToken, startThread, tc.mode)
			wantMode := ""
			if tc.mode == "plan" {
				wantMode = "plan"
			}
			if st, _ := n.state.get(startThread); st.AppMode != wantMode {
				t.Fatalf("saved mode = %q, want %q", st.AppMode, wantMode)
			}
		})
	}
}

func wantReadonlyReports(argv []string, binary string) []string {
	if !readonlyreport.SupportedPlatform(runtime.GOOS) || binary == "" {
		return argv
	}
	return append(argv, readonlyreport.Args(binary)...)
}

func requireReadonlyReportGrant(t *testing.T, n *Node, token, session, mode string) {
	t.Helper()
	if !readonlyreport.SupportedPlatform(runtime.GOOS) || n.bin == "" || !codexModeIsReadOnly(mode) {
		if token != "" {
			t.Fatal("a session without local read-only reporting received a grant")
		}
		return
	}
	grant, ok := n.readonlyReports.Make().Grant(token)
	if len(token) != 64 || !ok || grant.Session() != session || grant.Pane() == "" || grant.Ready() != nil {
		t.Fatal("the terminal start did not receive a bound reporting grant")
	}
}

func runReadonlyReportsMCP() int {
	if err := mcpserver.Serve(context.Background(), "test", os.Stdin, os.Stdout); err != nil {
		return 1
	}
	return 0
}

func TestReadonlyReportingWorkerMCP(t *testing.T) {
	if !readonlyreport.SupportedPlatform(runtime.GOOS) {
		t.Skip("Unix Codex reporting channel")
	}
	home, err := os.MkdirTemp("/tmp", "persona-reports-")
	mustNoErr(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("PERSONA_HOME", home)
	if _, err := ensureLaunchKey(nodeclient.LaunchKeyPath()); err != nil {
		t.Fatal(err)
	}
	socket := nodeclient.SocketPath()
	mustNoErr(t, os.MkdirAll(filepath.Dir(socket), 0o700))
	listener, err := net.Listen("unix", socket)
	mustNoErr(t, err)
	// The worker inherits a read-only PERSONA_HOME whose report-outbox cannot be created.
	readonlyHome, err := os.MkdirTemp("/tmp", "prro-")
	mustNoErr(t, err)
	t.Cleanup(func() { _ = os.Chmod(readonlyHome, 0o700); _ = os.RemoveAll(readonlyHome) })
	mustNoErr(t, os.Symlink(socket, filepath.Join(readonlyHome, "node.sock")))
	mustNoErr(t, os.Chmod(readonlyHome, 0o555))
	n, hub := runtimeNode(t)
	n.bin = os.Args[0]
	const workerSession = "50000000-0000-4000-8000-000000000001"
	seedLiveAgents(n, map[string]host.Agent{workerSession: {Agent: "codex", PaneID: "w1:p2"}})
	token := bindReadonlyReport(t, n, "w1:p2", workerSession)
	relayed := make(chan string, 4)
	hub.mu.Lock()
	hub.answer = func(method string, raw json.RawMessage) (any, error, bool) {
		switch method {
		case "mcp.tools":
			return assistantwire.MCPToolsReply{Tools: []proto.Tool{
				{Name: "a2a_report"}, {Name: "report_to_supervisor"}, {Name: "todo_decisions"},
				{Name: "todo_repositories_get"}, {Name: "a2a_read"}, {Name: "a2a_sessions"},
				{Name: "a2a_get"}, {Name: "expand_event"}, {Name: "task_plan"}, {Name: "a2a_send"},
			}}, nil, true
		case "mcp.call":
			var call struct {
				Name    string `json:"name"`
				Session string `json:"session_id"`
			}
			if err := json.Unmarshal(raw, &call); err != nil {
				return nil, err, true
			}
			relayed <- call.Session + "/" + call.Name
			return proto.TextResult("recorded", false), nil, true
		}
		return nil, nil, false
	}
	hub.mu.Unlock()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go n.serveSock(t.Context(), conn)
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "mcp")
	cmd.Env = append(withoutEnv(os.Environ(), []string{"HOME", "PERSONA_HOME"}), "HOME="+home, "PERSONA_HOME="+readonlyHome,
		nodeclient.ReadonlyReportTokenEnv+"="+token,
		"PERSONA_TOOL_SET="+assistantwire.ReadonlyReportsToolSet, "PERSONA_A2A_TOKEN=", "PERSONA_ASSISTANT=0",
		"PERSONA_SESSION_ID=forged", "PERSONA_MCP_EXCLUDE_A2A=0", nodeclient.HerdrPaneEnv+"=w9:p9",
		nodeclient.HerdrSessionEnv+"=", nodeclient.HerdrSocketEnv+"=")
	input, err := cmd.StdinPipe()
	mustNoErr(t, err)
	output, err := cmd.StdoutPipe()
	mustNoErr(t, err)
	mustNoErr(t, cmd.Start())
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	decoder := json.NewDecoder(output)
	request := func(line string) map[string]json.RawMessage {
		t.Helper()
		if _, err := fmt.Fprintln(input, line); err != nil {
			t.Fatal(err)
		}
		var reply map[string]json.RawMessage
		mustNoErr(t, decoder.Decode(&reply))
		return reply
	}
	list := request(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	var discovery struct{ Tools []struct{ Name string } }
	if json.Unmarshal(list["result"], &discovery) != nil || len(discovery.Tools) != len(assistantwire.ReadonlyReportToolNames) {
		t.Fatalf("worker MCP tools: %s", list["result"])
	}
	for _, tool := range []string{"a2a_report", "report_to_supervisor", "todo_decisions", "todo_repositories_get", "a2a_read", "a2a_sessions", "a2a_get", "expand_event"} {
		reply := request(fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":%q,"arguments":{}}}`, tool))
		var result proto.ToolResult
		if err := json.Unmarshal(reply["result"], &result); err != nil || result.IsError || len(relayed) != 1 {
			t.Fatalf("worker MCP %s: %s (%v)", tool, reply["result"], err)
		}
		if caller := <-relayed; caller != workerSession+"/"+tool {
			t.Fatalf("worker MCP caller: %s", caller)
		}
	}
	for _, blockedTool := range []string{"task_plan", "a2a_send"} {
		blocked := request(fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":%q,"arguments":{}}}`, blockedTool))
		if blocked["error"] == nil || len(relayed) != 0 {
			t.Fatalf("worker MCP write call %s: %v", blockedTool, blocked)
		}
	}
	if _, err := os.Stat(filepath.Join(readonlyHome, "report-outbox")); !os.IsNotExist(err) {
		t.Fatalf("worker needed a writable report outbox: %v", err)
	}
	relabelPane(n, "w1:p2", "50000000-0000-4000-8000-000000000002") // as a scan does: the sweep ends the grant
	seedLiveAgents(n, map[string]host.Agent{"50000000-0000-4000-8000-000000000002": {Agent: "codex", PaneID: "w1:p2"}})
	_, err = n.issueReadonlyReports()
	mustNoErr(t, err)
	if n.readonlyReports.Get().Has(token) {
		t.Fatal("a pane reused by another identified Codex session kept its old reporting grant")
	}
}

// sweepNode is a node with a grant for the session that an Orca pane's title names. row is that pane: its host names a
// thread that has no rollout, which only resolving the row looks for in the second Codex home. look runs at each look
// there.
func sweepNode(t *testing.T, look func(*Node)) (n *Node, row host.Agent, token, home string) {
	t.Helper()
	n = remoteTestNode(t)
	writeThread(t, n.home, remoteRaw, n.home, "hi")
	writeFile(t, filepath.Join(n.home, ".codex", "session_index.jsonl"), `{"id":"`+remoteRaw+`","thread_name":"Named"}`+"\n")
	root := t.TempDir()
	writeThread(t, root, remoteOther, n.home, "hi")
	home = canonicalCodexHome(filepath.Join(root, ".codex"), n.home)
	n.configureCodex(proto.CodexConfig{Homes: []string{home}})
	n.hosts = host.NewRegistry(newSetHost(host.Orca), newSetHost(host.Botmux))
	glob := rolloutGlob
	t.Cleanup(func() { rolloutGlob = glob })
	rolloutGlob = func(pattern string) ([]string, error) {
		if strings.HasPrefix(pattern, home) {
			look(n)
		}
		return glob(pattern)
	}
	row = host.Agent{Agent: "codex", PaneID: orcaPane, Cwd: n.home, AgentStatus: proto.StatusIdle, Title: "Named | repo",
		AgentSession: &host.AgentSession{Kind: "id", Value: "0a000000-0000-4000-8000-0000000000f1"}}
	return n, row, bindReadonlyReport(t, n, orcaPane, remoteRaw), home
}

// A sweep resolves its Codex rows, which looks for files, before it takes n.mu. It still ends the grant of a pane that
// runs another thread.
func TestReadonlySweepResolvesBeforeTheNodeLock(t *testing.T) {
	for name, sweep := range map[string]func(*Node, host.Agent){
		"scan":          func(n *Node, row host.Agent) { n.setAgents([]host.Agent{row}) },
		"hosts removed": func(n *Node, _ host.Agent) { n.detachHostViews([]string{host.Tern}) },
		"botmux off":    func(n *Node, _ host.Agent) { n.useBotmux(false, false) },
		"grant issued":  func(n *Node, _ host.Agent) { _, _ = n.issueReadonlyReports() },
	} {
		t.Run(name, func(t *testing.T) {
			looks, held, home := 0, 0, ""
			var row host.Agent
			n, row, token, home := sweepNode(t, func(n *Node) {
				n.panes.View() // does not return when the panes' lock is held
				if looks++; !n.mu.TryLock() {
					held++
					return
				}
				n.mu.Unlock()
				if looks == 1 { // found there, the thread is looked for again each time its row is resolved
					writeFile(t, strings.Replace(rolloutPath(home, remoteOther), remoteOther, row.SessionID(), 1), "")
				}
			})
			if name != "scan" {
				seedLiveAgents(n, map[string]host.Agent{remoteRaw: row})
			}
			sweep(n, row)
			if looks == 0 || held != 0 || n.readonlyReports.Get().Has(token) {
				t.Errorf("%d looks for the row's thread, %d of them under n.mu; granted still: %v", looks, held, n.readonlyReports.Get().Has(token))
			}
		})
	}
}

// A grant is issued after a sweep, and with n.mu free while the node's binary is opened: the pipe in its place holds that
// up until the test has n.mu.
func TestReadonlyGrantIsIssuedOutsideTheNodeLock(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only Linux opens the binary a grant is issued for")
	}
	n, _ := testNode(t)
	left := bindReadonlyReport(t, n, herdrPane, sidA)
	seedLiveAgents(n, map[string]host.Agent{sidB: {Agent: "codex", PaneID: "w1:p9"}})
	n.bin = filepath.Join(t.TempDir(), "personad")
	mustNoErr(t, exec.Command("mkfifo", n.bin).Run())
	issued := make(chan error, 1)
	go func() { defer close(issued); _, err := n.issueReadonlyReports(); issued <- err }()
	open := sync.OnceValue(func() *os.File { f, _ := os.OpenFile(n.bin, os.O_RDWR, 0); return f })
	t.Cleanup(func() {
		f := open()
		for range issued {
		}
		_ = f.Close()
	})
	waitFor(t, "the sweep before the grant", func() bool { return !n.readonlyReports.Get().Has(left) })
	waitFor(t, "n.mu while the binary is not open", n.mu.TryLock)
	open()
	err := errors.New("issuing still waits for n.mu")
	select {
	case err = <-issued:
	case <-time.After(10 * time.Second):
	}
	n.mu.Unlock()
	mustNoErr(t, err)
}

// Only issuing makes a node's registry: a node that swept and never issued does not call another process's token stale.
func TestReadonlySweepMakesNoRegistry(t *testing.T) {
	n, _ := testNode(t)
	req := sockRequest{Kind: "mcp.call", Name: "a2a_report", ReadonlyReportToken: strings.Repeat("ab", 32)}
	for _, want := range []string{"invalid read-only report grant", readonlyreport.StaleRestartMessage()} {
		n.setAgents(nil)
		if got := n.readonlyReportRPC(t.Context(), req); !reflect.DeepEqual(got, readonlyreport.FailureResult(req.Kind, want)) {
			t.Fatalf("answer %+v, want %q", got, want)
		}
		_, err := n.issueReadonlyReports()
		mustNoErr(t, err)
	}
}

// A waiting pane gets its thread while a scan resolves its rows. The scan lists the thread the pane is bound to now, a
// row it has not resolved, and leaves the grant that moved with the pane.
func TestReadonlyGrantOfAPaneBoundDuringAScanStays(t *testing.T) {
	w := panes.NewWait("c0de0000-0000-4000-8000-0000000000f2", herdrPane, "/w", time.Now(), false, "")
	thread := ""
	n, row, _, home := sweepNode(t, func(n *Node) {
		n.panes.Promote(n.paneGrants(), w, thread, time.Now())
	})
	thread = n.registerCodex(home, remoteOther, rolloutPath(home, remoteOther))
	token, err := n.issueReadonlyReports()
	mustNoErr(t, err)
	n.panes.AddWait(n.paneGrants(), w, token)
	n.setAgents([]host.Agent{row, {Agent: "codex", PaneID: herdrPane, Cwd: "/w", AgentStatus: proto.StatusIdle,
		AgentSession: &host.AgentSession{Kind: "id", Value: remoteOther}}})
	g, granted := n.readonlyReports.Get().Grant(token)
	if a, _ := n.agent(thread); a.PaneID != herdrPane || boundTo(n, herdrPane) != thread || !granted || g.Session() != thread {
		t.Fatalf("the scan lists %+v for %s, bound to %s; grant %+v, %v", a, thread, boundTo(n, herdrPane), g, granted)
	}
}

// The scan that misses a session ends its grant, and the session's return to the pane does not bring it back. A host
// that does not answer leaves the grants of its panes waiting; one that is no host any more does not.
func TestReadonlyGrantsFollowTheHostsThatAnswer(t *testing.T) {
	n, herdr, orca, _ := setNode(t)
	codex := func(pane, id string) host.Agent {
		return host.Agent{Agent: "codex", PaneID: pane, AgentStatus: proto.StatusIdle, AgentSession: &host.AgentSession{Kind: "id", Value: id}}
	}
	herdr.agents, orca.err = []host.Agent{codex(herdrPane, sidShared)}, errors.New("no answer")
	scan := func() { t.Helper(); mustNoErr(t, n.refreshHosts(t.Context())) }
	scan()
	left, waits := bindReadonlyReport(t, n, herdrPane, sidShared), bindReadonlyReport(t, n, orcaPane, sidOnly)
	if scan(); !n.readonlyReports.Get().Has(left) || !n.readonlyReports.Get().Has(waits) {
		t.Fatal("a scan ended the grant of a session still there, or of a host that did not answer")
	}
	herdr.agents = nil
	if scan(); n.readonlyReports.Get().Has(left) || !n.readonlyReports.Get().Has(waits) {
		t.Fatal("the session that left kept its grant, or the host that did not answer lost one")
	}
	herdr.agents = []host.Agent{codex(herdrPane, sidShared)}
	if scan(); n.readonlyReports.Get().Has(left) {
		t.Fatal("the grant came back with its session")
	}
	n.hosts.Set(append(n.hosts.All(), newSetHost(host.Botmux))...)
	seedHostAnswer(n, host.Botmux, 1, nil, nil)
	off := bindReadonlyReport(t, n, "botmux:"+sidA, sidA)
	if n.useBotmux(false, false); n.readonlyReports.Get().Has(off) || !n.readonlyReports.Get().Has(waits) {
		t.Fatal("botmux off kept the grant of its pane, or ended one of a host that did not answer")
	}
	kept := true // as the switch ends the terminals, before the scan for its new list, which sweeps too
	n.terms.Set(sidA, newTestStream(func() { kept = n.readonlyReports.Get().Has(waits) }, nil))
	mustNoErr(t, n.useEngineChoice(t.Context(), proto.EngineChoice{Hosts: []string{}}))
	if n.engLists.Wait(); kept {
		t.Fatal("a switch of every host kept a grant of the old ones")
	}
}

func TestReadOnlyCodexArgumentsRejectConflicts(t *testing.T) {
	n, _, _ := startNode(t)
	for _, args := range [][]string{
		{"--full-auto"}, {"--dangerously-bypass-approvals-and-sandbox"}, {"--yolo"}, {"--approve-for-me"},
		{"--sandbox", "workspace-write"}, {"--sandbox=workspace-write"},
		{"-s", "workspace-write"}, {"-sworkspace-write"}, {"-s=workspace-write"},
		{"--ask-for-approval", "never"}, {"--ask-for-approval=never"},
		{"-a", "never"}, {"-anever"}, {"-a=never"},
		{"-c", "sandbox_mode=workspace-write"}, {"--config=default_permissions=:workspace"},
		{"-c", "approval_policy=on-request"}, {"-c", "permissions.custom.network.enabled=false"},
	} {
		t.Run(args[0], func(t *testing.T) {
			argv := append([]string{"codex"}, args...)
			original := slices.Clone(argv)
			if _, err := n.codexReadonlyArgs("codex", argv, "plan"); err == nil {
				t.Fatalf("read-only start accepted conflicting arguments: %q", argv)
			} else if code, data := refusalOf(t, err); code != "readonly_unsupported" || data["delivered"] != deliveredNone {
				t.Fatalf("conflict: %v (%v)", err, data)
			}
			if !slices.Equal(argv, original) {
				t.Fatalf("validation changed launcher arguments: %q", argv)
			}
			for _, mode := range []string{"", "default", "acceptEdits", "bypassPermissions"} {
				got, err := n.codexReadonlyArgs("codex", argv, mode)
				if err != nil || !slices.Equal(got, original) {
					t.Fatalf("mode %q changed launcher arguments: %q (%v)", mode, got, err)
				}
			}
		})
	}
}

func TestReadOnlyTerminalStartRefusesUnsupportedLaunchers(t *testing.T) {
	withCodexLaunchers(t, map[string][]string{"code-alias": {"codex", "--full-auto"}})
	n, hh, oh := startNode(t)
	n.setManaged([]proto.ManagedLauncher{{Name: "managed-codex", Agent: "codex", Args: []string{"--full-auto"}}})
	for _, tc := range []struct{ launcher, agent string }{
		{"code-alias", ""}, {"managed-codex", ""}, {"wrapper", "codex"}, {traexAgent, ""},
	} {
		t.Run(tc.launcher, func(t *testing.T) {
			_, err := n.start(context.Background(), t.TempDir(), tc.launcher, "Inspect the project", "", "", "plan", "", "", "", tc.agent)
			if code, data := refusalOf(t, err); code != "readonly_unsupported" || data["delivered"] != deliveredNone {
				t.Fatalf("start: %v (%v)", err, data)
			}
		})
	}
	if hh.asked()+oh.asked() != 0 {
		t.Fatalf("a refused start reached an engine: herdr %d, Orca %d", hh.asked(), oh.asked())
	}
}

func TestReadOnlyCodexConflictOffersCompatibleLaunchers(t *testing.T) {
	withCodexLaunchers(t, map[string][]string{
		"codex": {"codex"}, "conflicting": {"codex", "--full-auto"},
		"other-conflict": {"codex", "-sworkspace-write"}, "review": {"codex", "--model", "sample-model"},
	})
	n, _, _ := startNode(t)
	_, err := n.codexReadonlyArgs("conflicting", []string{"codex", "--full-auto"}, "plan")
	if code, data := refusalOf(t, err); code != "readonly_unsupported" || data["launchers"] != "codex,review" {
		t.Fatalf("start refusal: %v (%v)", err, data)
	}
}

func TestReadOnlyCodexResume(t *testing.T) {
	for _, tc := range []struct {
		name, mode, savedMode string
		send                  bool
		argv                  []string
	}{
		{"history", "plan", "", false, []string{"codex", "-m", "sample-model"}},
		{"saved", "", "plan", false, []string{"codex", "-m", "sample-model"}},
		{"message", "", "plan", true, []string{"codex", "-m", "sample-model"}},
		{"writable", "", "", false, []string{"codex", "--full-auto", "-m", "sample-model"}},
		{"clear", "acceptEdits", "plan", false, []string{"codex", "--full-auto", "-m", "sample-model"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withCodexLaunchers(t, map[string][]string{"code-alias": tc.argv})
			n, host, cwd := codexHistoryNode(t)
			listSessions(t, n)
			if tc.savedMode != "" {
				n.state.put(startThread, sessionState{Launcher: "code-alias", Cwd: cwd, AppMode: tc.savedMode})
			}
			host.reset()
			got := resumeFile(host, cwd)
			if tc.send { // a stopped Codex takes no messages (#4754): only the user's Resume below brings it back
				_, err := request(t, n, "session.send", map[string]any{"session_id": startThread, "text": "Inspect the project"})
				if code, _ := refusalOf(t, err); code != agentStopped {
					t.Fatalf("a message to a stopped Codex: %v", err)
				}
				if got := host.trace("tab.create"); len(got) != 0 {
					t.Fatalf("opened a tab: %q", got)
				}
				return
			} else {
				res, err := request(t, n, "session.start", map[string]any{
					"resume_session_id": startThread, "launcher": "code-alias", "permission_mode": tc.mode, "prompt": "Inspect the project",
				})
				mustNoErr(t, err)
				if session, _ := res["session"].(map[string]any); session == nil || session["session_id"] != startThread || session["pane_id"] != "w1:p2" {
					t.Fatalf("resume did not return the terminal session: %v", res)
				}
			}
			if agent, ok := n.agent(startThread); !ok || agent.PaneID != "w1:p2" {
				t.Fatalf("resume did not start the terminal agent: %+v", agent)
			}
			want := slices.Clone(tc.argv)
			wantMode := ""
			if tc.mode == "plan" || tc.mode == "" && tc.savedMode == "plan" {
				want = append(want, codexCapabilitySpecFor(codexCapReadOnly).cliReadOnlyArgs()...)
				want = wantReadonlyReports(want, n.bin)
				wantMode = "plan"
			}
			want = append(want, "resume", startThread)
			file := got()
			if !slices.Equal(file.Argv, want) || file.Prompt != "Inspect the project" {
				t.Fatalf("resumed with %q and %q, want %q", file.Argv, file.Prompt, want)
			}
			requireReadonlyReportGrant(t, n, file.ReadonlyReportToken, startThread, wantMode)
			if st, _ := n.state.get(startThread); st.AppMode != wantMode {
				t.Fatalf("resumed mode = %q, want %q", st.AppMode, wantMode)
			}
		})
	}
}

func TestReadOnlyCodexResumeRefusesConflictingLauncherBeforeOpeningATab(t *testing.T) {
	withCodexLaunchers(t, map[string][]string{"code-alias": {"codex", "--full-auto"}})
	n, host, cwd := codexHistoryNode(t)
	listSessions(t, n)
	host.reset()
	_, err := n.start(context.Background(), cwd, "code-alias", "Inspect the project", startThread, "", "plan", "", "", "", "")
	if code, data := refusalOf(t, err); code != "readonly_unsupported" || data["delivered"] != deliveredNone {
		t.Fatalf("resume: %v (%v)", err, data)
	}
	if got := host.trace("workspace.list", "tab.create", "pane.send_input"); len(got) != 0 {
		t.Fatalf("refused resume reached the terminal: %v", got)
	}
}

func TestReadOnlyCodexLiveResumeCannotChangePermissions(t *testing.T) {
	ensureTestShellLaunchers(t)
	n, host, cwd := codexHistoryNode(t)
	listSessions(t, n)
	resumeFile(host, cwd)
	if _, err := request(t, n, "session.start", map[string]any{"resume_session_id": startThread}); err != nil {
		t.Fatal(err)
	}
	host.reset()
	for _, resume := range []func() error{
		func() error {
			_, err := n.start(context.Background(), cwd, "codex", "Inspect the project", startThread, "", "plan", "", "", "", "")
			return err
		},
		func() error {
			// The thread can become live after start's initial check, before the resume lock is acquired.
			_, err := n.resumeCodexSession(context.Background(), startThread, "codex", "Inspect the project", "plan")
			return err
		},
	} {
		if code, data := refusalOf(t, resume()); code != "readonly_unsupported" || data["delivered"] != deliveredNone {
			t.Fatalf("live resume: code %q, data %v", code, data)
		}
	}
	if got := host.trace("tab.create", "pane.send_input"); len(got) != 0 {
		t.Fatalf("live resume sent a new command: %v", got)
	}
}

func TestReadOnlyCodexLiveResumeWithoutLocalRollout(t *testing.T) {
	shellLaunchers(t)
	n, hh, oh := startNode(t)
	cwd := t.TempDir()
	seedLiveAgent(n, startThread, host.Agent{Agent: "codex", Cwd: cwd, PaneID: "w1:p1", AgentStatus: proto.StatusIdle})
	if path := n.codexPath(startThread); path != "" {
		t.Fatalf("fixture unexpectedly has a local rollout: %q", path)
	}
	_, err := n.start(context.Background(), cwd, "codex", "Inspect the project", startThread, "", "plan", "", "", "", "")
	if code, data := refusalOf(t, err); code != "readonly_unsupported" || data["delivered"] != deliveredNone {
		t.Fatalf("live resume: %v (%v)", err, data)
	}
	if hh.asked()+oh.asked() != 0 {
		t.Fatal("a refused live resume created a workspace")
	}
}

func TestReadOnlyCodexArgumentsKeepOptionValues(t *testing.T) {
	ensureTestShellLaunchers(t)
	n, _, _ := startNode(t)
	n.bin = "/test/persona-node"
	argv := []string{"codex", "--model", "-sample", "--config", "model_reasoning_effort=low"}
	want := append(slices.Clone(argv), codexCapabilitySpecFor(codexCapReadOnly).cliReadOnlyArgs()...)
	got, err := n.codexReadonlyArgs("codex", argv, "plan")
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("a model value was treated as a permission flag: %q (%v)", got, err)
	}
	if readonlyreport.SupportedPlatform(runtime.GOOS) && n.readonlyReportsReasonOn(runtime.GOOS, "codex", got, "plan", false) != "" {
		t.Fatal("local launcher did not get a reporting channel")
	}
	if readonlyreport.SupportedPlatform(runtime.GOOS) && n.readonlyReportsReasonOn(runtime.GOOS, "codex", argv, "", true) != "" {
		t.Fatal("enforced read-only launcher did not get a reporting channel")
	}
	n.setManaged([]proto.ManagedLauncher{{Name: "managed-codex", Agent: "codex", Args: []string{"--remote", "ws://127.0.0.1:4567"}}})
	wrapper := []string{n.bin, "launch", "managed-codex"}
	want = append(slices.Clone(wrapper), codexCapabilitySpecFor(codexCapReadOnly).cliReadOnlyArgs()...)
	got, err = n.codexReadonlyArgs("managed-codex", wrapper, "plan")
	if err != nil || !slices.Equal(got, want) || n.readonlyReportsReasonOn(runtime.GOOS, "managed-codex", got, "plan", false) == "" {
		t.Fatalf("remote launcher received local reporting configuration: %q (%v)", got, err)
	}
}

func TestReadOnlyRuntimeStartRefusesEveryProvider(t *testing.T) {
	n, _ := runtimeNode(t)
	mustNoErr(t, n.useEngine(context.Background(), proto.EnginePaseo))
	host := dialRuntime(t, n, paseoEngineHello())
	host.answer = func(method string, params json.RawMessage) (any, error) {
		return map[string]any{"session": map[string]any{"session_id": "paseo-readonly", "status": "idle", "cwd": "/w/app"}}, nil
	}
	for _, launcher := range []string{"paseo-claude", "paseo-codex", "claude", ""} {
		t.Run(launcher, func(t *testing.T) {
			_, err := nodeCall(t, n, "session.start", map[string]any{
				"cwd": "/w/app", "launcher": launcher, "permission_mode": "plan", "prompt": "Inspect the project",
			})
			if rpcCode(err) != "readonly_unsupported" {
				t.Fatalf("start: %v", err)
			}
		})
	}
	// Paseo's takeover path does not apply modes, even for a named Claude provider.
	if _, err := nodeCall(t, n, "session.start", map[string]any{
		"cwd": "/w/app", "launcher": "paseo-claude", "permission_mode": "plan", "resume_session_id": sdkSession,
	}); rpcCode(err) != "readonly_unsupported" {
		t.Fatalf("takeover: %v", err)
	}
	if got := host.got("session.start"); len(got) != 0 {
		t.Fatalf("refused starts reached the runtime: %v", got)
	}
	for _, tc := range []struct{ launcher, mode string }{
		{"paseo-claude", "default"}, {"paseo-codex", "acceptEdits"}, {"claude", ""},
	} {
		if _, err := nodeCall(t, n, "session.start", map[string]any{
			"cwd": "/w/app", "launcher": tc.launcher, "permission_mode": tc.mode, "prompt": "Inspect the project",
		}); err != nil {
			t.Fatalf("%s / %s: %v", tc.launcher, tc.mode, err)
		}
	}
	got := host.got("session.start")
	if len(got) != 3 {
		t.Fatalf("allowed starts: %v", got)
	}
	var start map[string]any
	if err := json.Unmarshal(got[0], &start); err != nil || start["permission_mode"] != "default" {
		t.Fatalf("Claude mode: %s (%v)", got[0], err)
	}
}

func TestReadOnlyRuntimeStartRefusesUnverifiedRuntimes(t *testing.T) {
	for _, agent := range []string{"dsh", "pi", "agy", "claude"} {
		t.Run(agent, func(t *testing.T) {
			n, _ := runtimeNode(t)
			hello := dshHello()
			hello["launchers"] = []map[string]any{{"name": "sample", "agent": agent}}
			host := dialRuntime(t, n, hello)
			_, err := nodeCall(t, n, "session.start", map[string]any{
				"cwd": "/w/app", "launcher": "sample", "permission_mode": "plan", "prompt": "Inspect the project",
			})
			if rpcCode(err) != "readonly_unsupported" || len(host.got("session.start")) != 0 {
				t.Fatalf("start: %v, requests %v", err, host.got("session.start"))
			}
		})
	}
}

// A runtime that promises read-only starts (caps.readonly, as the Paseo bridge does) gets them: the plan mode reaches
// it as is, for a new session and a takeover alike; whether it can honor them is its to refuse (#3238).
func TestReadOnlyRuntimeStartReachesReadonlyRuntime(t *testing.T) {
	n, _ := runtimeNode(t)
	mustNoErr(t, n.useEngine(context.Background(), proto.EnginePaseo))
	hello := paseoEngineHello()
	hello["caps"].(map[string]any)["readonly"] = true
	host := dialRuntime(t, n, hello)
	host.answer = func(method string, params json.RawMessage) (any, error) {
		return map[string]any{"session": map[string]any{"session_id": "paseo-readonly", "status": "idle", "cwd": "/w/app"}}, nil
	}
	for _, launcher := range []string{"paseo-claude", "claude", ""} {
		if _, err := nodeCall(t, n, "session.start", map[string]any{
			"cwd": "/w/app", "launcher": launcher, "permission_mode": "plan", "prompt": "Inspect the project",
		}); err != nil {
			t.Fatalf("%q: %v", launcher, err)
		}
	}
	got := host.got("session.start")
	if len(got) != 3 {
		t.Fatalf("starts: %v", got)
	}
	for _, raw := range got {
		var start map[string]any
		if err := json.Unmarshal(raw, &start); err != nil || start["permission_mode"] != "plan" {
			t.Fatalf("start lost the plan mode: %s (%v)", raw, err)
		}
	}
}

// A late Herdr restore reissue for a session that no longer owns its pane must
// not move the pane back or revoke the grant the newer session holds. With an
// empty pane (after a restart) the same atomic bind still grants the token.
func TestReissueGrantDoesNotStealPaneOrRevokeNewGrant(t *testing.T) {
	n, _, _ := startNode(t)
	pane := "w1:p1"

	// Session B owns the pane and holds its bound grant.
	tokB := bindReadonlyReport(t, n, pane, sidB)

	// A's restore token was issued (unbound) before the reissue arrives late.
	lateA, err := n.readonlyReports.Make().Issue(n.bin)
	if err != nil {
		t.Fatal(err)
	}

	if granted := n.reissueReadonlyGrant(lateA, pane, sidA, readonlyreport.ReissueGrace, time.Now); granted {
		t.Fatal("the late reissue bound despite the pane being held by another session")
	}
	if got := boundTo(n, pane); got != sidB {
		t.Fatalf("pane moved back to %q, want %s", got, sidB)
	}
	reg := n.readonlyReports.Get()
	gB, ok := reg.Grant(tokB)
	if !ok || gB.Session() != sidB || gB.Pane() != pane {
		t.Fatalf("new session's grant was revoked or rebound: %+v ok=%v", gB, ok)
	}
	gA, ok := reg.Grant(lateA)
	if !ok || gA.Session() != "" || gA.Pane() != "" {
		t.Fatalf("late token must stay unbound, got %+v ok=%v", gA, ok)
	}

	// An empty pane after a restart binds the session and grants normally.
	empty := "w1:p2"
	tokC, err := n.readonlyReports.Make().Issue(n.bin)
	if err != nil {
		t.Fatal(err)
	}
	if granted := n.reissueReadonlyGrant(tokC, empty, sidA, readonlyreport.ReissueGrace, time.Now); !granted {
		t.Fatal("reissue to an empty pane was refused")
	}
	if got := boundTo(n, empty); got != sidA {
		t.Fatalf("empty pane bound to %q, want %s", got, sidA)
	}
	gC, ok := reg.Grant(tokC)
	if !ok || gC.Session() != sidA || gC.Pane() != empty {
		t.Fatalf("restored grant not bound: %+v ok=%v", gC, ok)
	}
}
