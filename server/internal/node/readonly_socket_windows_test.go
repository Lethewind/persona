//go:build windows

package node

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"golang.org/x/sys/windows"
)

func readonlySocketTestDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "prs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestReadonlyCodexSocketRejectsBroadSIDs(t *testing.T) {
	for _, sid := range []string{"S-1-1-0", "S-1-5-32-545", "S-1-5-21-1-2-3", "S-1-5-21-1-2-3-4294967296", ""} {
		home := t.TempDir()
		body, _ := json.Marshal(map[string]string{"readonly": sid})
		if err := os.WriteFile(filepath.Join(home, "cap_sid"), body, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := readonlyCodexSID(home); err == nil {
			t.Fatalf("accepted broad or malformed capability %q", sid)
		}
	}
	if _, err := readonlyCodexSID(t.TempDir()); !os.IsNotExist(err) {
		t.Fatalf("missing capability did not remain distinguishable: %v", err)
	}
}

func TestReadonlyCodexSocketOnlyChangesSocketObject(t *testing.T) {
	dir := readonlySocketTestDir(t)
	path := filepath.Join(dir, "tools.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	sid, _ := windows.StringToSid("S-1-5-21-100-200-300-400")
	group, _ := windows.CreateWellKnownSid(windows.WinBuiltinUsersSid)
	dacl := func(path string) string {
		t.Helper()
		sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		return sd.String()
	}
	beforeParent := dacl(dir)
	regular := filepath.Join(dir, "project.txt")
	if err := os.WriteFile(regular, []byte("unchanged"), 0o600); err != nil {
		t.Fatal(err)
	}
	beforeFile := dacl(regular)
	for _, target := range []string{dir, regular} {
		if err := grantReadonlySocketData(target, sid, group); err == nil {
			t.Fatalf("granted socket permissions to %s", target)
		}
	}
	if err := grantReadonlySocketData(path, sid, group); err != nil {
		t.Fatal(err)
	}
	if dacl(dir) != beforeParent || dacl(regular) != beforeFile {
		t.Fatal("socket grant changed a directory or project file ACL")
	}
}

func TestReadonlyToolSocketRejectsOtherProtocolsAndUnknownAgents(t *testing.T) {
	n := codexTestNode(t)
	for _, request := range []string{
		`{"kind":"ping"}`, `{"kind":"launcher.env"}`, `{"kind":"net.dial"}`, `{"kind":"mcp.call","name":"todo_decisions"}`,
		`{"kind":"cli.call","name":"agent_start"}`, `{"kind":"cli.call","name":"todo_decisions","codex_thread_id":"unknown"}`,
		`{"kind":"report.submit","name":"task_spawn"}`, `{"kind":"report.submit","name":"report_to_supervisor","session_id":"forged"}`,
		`{"kind":"report.submit","name":"report_to_supervisor","assistant":true}`, `GET / HTTP/1.1`,
	} {
		t.Run(request, func(t *testing.T) {
			server, client := net.Pipe()
			defer client.Close()
			_ = client.SetDeadline(time.Now().Add(5 * time.Second))
			go n.serveReadonlyTool(t.Context(), server)
			if _, err := client.Write([]byte(request + "\n")); err != nil {
				t.Fatal(err)
			}
			var result proto.ToolResult
			if err := json.NewDecoder(client).Decode(&result); err != nil || !result.IsError {
				t.Fatalf("request escaped the narrow endpoint: %+v (%v)", result, err)
			}
		})
	}
}

func TestReadonlyToolSocketKeepsAgentScope(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())
	if _, err := ensureLaunchKey(nodeclient.LaunchKeyPath()); err != nil {
		t.Fatal(err)
	}
	n := codexTestNode(t)
	hub := withFakeHub(t, n)
	thread, public := "10000000-0000-0000-0000-000000000001", "c0de-10000000000000000000000000000001"
	n.codices = newCodexRegistry()
	n.codices.threads[public] = codexSource{thread: thread, home: t.TempDir()}
	n.codices.byPanePID, n.codices.byPanePIDStart = map[string]int{"w:p1": os.Getpid()}, map[string]string{"w:p1": procStartMarkOf(os.Getpid())}
	n.panes = map[string]string{"w:p1": public}
	ln, err := net.Listen("unix", filepath.Join(readonlySocketTestDir(t), "test.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	reqs := []sockRequest{{Kind: nodeclient.ReportSubmit, Name: "report_to_supervisor", Args: json.RawMessage(`{"kind":"done","text":"Read-only submit"}`), CodexThreadID: thread, OpID: "44444444-4444-4444-8444-444444444444"}}
	for _, name := range []string{"report_to_supervisor", "task_spawn", "todo_decisions", "todo_decision_add"} {
		reqs = append(reqs, sockRequest{Kind: "cli.call", Name: name, Args: json.RawMessage(`{}`), CodexThreadID: thread, SessionID: "forged", Assistant: true})
	}
	for _, req := range reqs {
		go func() {
			if c, e := ln.Accept(); e == nil {
				n.serveReadonlyTool(context.Background(), c)
			}
		}()
		client, err := net.Dial("unix", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		_ = client.SetDeadline(time.Now().Add(5 * time.Second))
		var result proto.ToolResult
		if err := json.NewEncoder(client).Encode(req); err != nil {
			t.Fatal(err)
		} else if err := json.NewDecoder(bufio.NewReader(client)).Decode(&result); err != nil || result.IsError {
			t.Fatalf("%s/%s failed: %+v (%v)", req.Kind, req.Name, result, err)
		}
		client.Close()
	}
	hub.mu.Lock()
	defer hub.mu.Unlock()
	if len(hub.mcp) != len(reqs) {
		t.Fatalf("hub received %d calls", len(hub.mcp))
	}
	for _, call := range hub.mcp {
		if call["session_id"] != public || call["assistant"] != false {
			t.Fatalf("wrong scope: %+v", call)
		}
	}
}

func TestReadonlyToolProcessBindingRejectsSpoofedAndReusedIdentity(t *testing.T) {
	n := codexTestNode(t)
	n.codices = newCodexRegistry()
	threadA, threadB := "10000000-0000-0000-0000-000000000001", "20000000-0000-0000-0000-000000000002"
	publicA, publicB := "c0de-10000000000000000000000000000001", "c0de-20000000000000000000000000000002"
	n.codices.threads[publicA], n.codices.threads[publicB] = codexSource{thread: threadA}, codexSource{thread: threadB}
	n.codices.byPanePID, n.codices.byPanePIDStart = map[string]int{"w:p1": os.Getpid()}, map[string]string{"w:p1": procStartMarkOf(os.Getpid())}
	n.panes = map[string]string{"w:p1": publicA, "w:p2": publicB}
	if got := n.readonlyAgentCaller(os.Getpid(), sockRequest{CodexThreadID: threadA}); got != publicA {
		t.Fatalf("own session denied: %q", got)
	}
	for _, req := range []sockRequest{{CodexThreadID: threadB}, {Pane: "w:p2"}, {CodexThreadID: threadB, Pane: "w:p2"}} {
		if got := n.readonlyAgentCaller(os.Getpid(), req); got != "" {
			t.Fatalf("spoofed identity admitted: %q", got)
		}
	}
	n.codices.byPanePIDStart["w:p1"] = "reused"
	if got := n.readonlyAgentCaller(os.Getpid(), sockRequest{CodexThreadID: threadA}); got != "" {
		t.Fatalf("reused PID admitted: %q", got)
	}
	n.codices.byPanePIDStart["w:p1"] = ""
	if got := n.readonlyAgentCaller(os.Getpid(), sockRequest{CodexThreadID: threadA}); got != "" {
		t.Fatalf("missing PID start admitted: %q", got)
	}
	if _, err := peerRestrictedSIDs(os.Getpid()); err != nil {
		t.Fatalf("query real token: %v", err)
	}
}

func TestWindowsReadonlyRemoteRejectedBeforeTerminal(t *testing.T) {
	n := codexTestNode(t)
	_, err := n.startCodex(t.Context(), nil, t.TempDir(), "codex", []string{"codex", "--remote", "unix://remote"}, modelExecution{}, "task", "", "", "plan")
	if err == nil || !strings.Contains(err.Error(), "--remote") {
		t.Fatalf("explicit remote did not fail before terminal creation: %v", err)
	}
}

func TestReadonlySocketNormalTokenKeepsGeneralProtocol(t *testing.T) {
	n := codexTestNode(t)
	ln, err := net.Listen("unix", filepath.Join(readonlySocketTestDir(t), "normal.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	done := make(chan bool, 1)
	go func() {
		c, e := ln.Accept()
		if e != nil {
			return
		}
		defer c.Close()
		done <- n.restrictReadonlySocket(t.Context(), c)
	}()
	c, err := net.Dial("unix", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	select {
	case restricted := <-done:
		if restricted {
			t.Fatal("ordinary process lost the general protocol")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("peer token query stalled")
	}
}

func TestReadonlySocketUnknownRestrictedTokenCannotUseGeneralProtocol(t *testing.T) {
	n := codexTestNode(t)
	old := readonlyPeerRestrictedSIDs
	t.Cleanup(func() { readonlyPeerRestrictedSIDs = old })
	readonlyPeerRestrictedSIDs = func(int) ([]string, error) { return []string{"S-1-5-21-9-8-7-6"}, nil }
	ln, err := net.Listen("unix", filepath.Join(readonlySocketTestDir(t), "unknown.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	done := make(chan bool, 1)
	go func() {
		c, e := ln.Accept()
		if e != nil {
			return
		}
		defer c.Close()
		done <- n.restrictReadonlySocket(t.Context(), c)
	}()
	c, err := net.Dial("unix", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := c.Write([]byte("{\"kind\":\"ping\"}\n")); err != nil {
		t.Fatal(err)
	}
	var result proto.ToolResult
	if err := json.NewDecoder(c).Decode(&result); err != nil || !result.IsError {
		t.Fatalf("unknown restricted token got general protocol: %+v %v", result, err)
	}
	if restricted := <-done; !restricted {
		t.Fatal("unknown restricted SID fell through")
	}
}

func TestReadonlyToolAuthenticatesRealWindowsDescendant(t *testing.T) {
	n := codexTestNode(t)
	thread := "10000000-0000-0000-0000-000000000001"
	public := "c0de-10000000000000000000000000000001"
	n.codices = newCodexRegistry()
	n.codices.threads[public] = codexSource{thread: thread}
	n.codices.byPanePID = map[string]int{"w:p1": os.Getpid()}
	n.codices.byPanePIDStart = map[string]string{"w:p1": procStartMarkOf(os.Getpid())}
	n.panes = map[string]string{"w:p1": public}
	cmd := exec.CommandContext(t.Context(), filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe"), "-NoProfile", "-Command", "Start-Sleep -Seconds 20")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	if got := n.readonlyAgentCaller(cmd.Process.Pid, sockRequest{CodexThreadID: thread}); got != public {
		t.Fatalf("real Windows child lost verified parent: got %q lineage %v", got, readonlyProcessLineage(cmd.Process.Pid))
	}
}

func TestWindowsReadonlyClearKeepsFreshLazyThreadBinding(t *testing.T) {
	n, f, home, cwd := clearCodexNode(t)
	n.codices = newCodexRegistry()
	n.codices.config.LegacyHome = filepath.Join(home, ".codex")
	n.codices.config.Homes = []string{filepath.Join(home, ".codex")}
	n.codices.scan = func() []codexProcess { return nil }
	n.codices.checked = func() ([]codexProcess, bool) { return nil, true }
	n.state.update(sidB, func(st *sessionState) bool { st.AppMode = proto.ModePlan; return true })
	var mu sync.Mutex
	seen := map[string]bool{}
	var files []codexStartFile
	// Windows sends an escaped PowerShell command. Read the production start
	// file when it is submitted instead of applying a POSIX-only command regex.
	f.after(func(c herdrCall) {
		if c.Method != "pane.send_input" || str(c.Params["pane_id"]) != clearPaneID {
			return
		}
		paths, _ := filepath.Glob(filepath.Join(n.dir, "codex-start-*", "start.json"))
		for _, path := range paths {
			mu.Lock()
			if seen[path] {
				mu.Unlock()
				continue
			}
			body, err := os.ReadFile(path)
			var start codexStartFile
			if err != nil || json.Unmarshal(body, &start) != nil {
				mu.Unlock()
				continue
			}
			seen[path] = true
			files = append(files, start)
			mu.Unlock()
			f.reply("session.snapshot", snapshot(nil, nil, []any{agentOf("codex", "", proto.StatusIdle, clearPaneID, "w1:t1", "w1", cwd, "")}, nil))
		}
	})
	reply, err := request(t, n, nodeproto.MethodSessionClear, map[string]any{"session_id": sidB, "title": "My agent"})
	if err != nil {
		t.Fatal(err)
	}
	id, _ := reply["session_id"].(string)
	if reply["ok"] != true || reply["previous_session_id"] != sidB || !isCodexWaitID(id) || id == sidB {
		t.Fatalf("clear did not create a fresh waiting identity: %+v", reply)
	}
	w := n.codexWaitByID(id)
	if w == nil || w.pane != clearPaneID || w.excluded != sidB {
		t.Fatalf("clear lost its previous-thread exclusion: %+v", w)
	}
	if n.attachCodexWait(t.Context(), w, sidB, "stale report") {
		t.Fatal("read-only clear accepted the previous thread")
	}
	rows := listSessions(t, n)
	var waiting []proto.Session
	for _, row := range rows {
		if row.PaneID == clearPaneID {
			waiting = append(waiting, row)
		}
	}
	if len(waiting) != 1 || waiting[0].SessionID != id || waiting[0].Cwd != cwd || !waiting[0].AwaitingFirstMessage || waiting[0].Capabilities == nil || !waiting[0].Capabilities.Send || !waiting[0].Capabilities.Terminal {
		t.Fatalf("fresh waiting row is not visible to the client: %+v", waiting)
	}
	mu.Lock()
	starts := append([]codexStartFile(nil), files...)
	mu.Unlock()
	if len(starts) != 1 || codexOnRemote(starts[0].Argv) {
		t.Fatalf("read-only clear did not submit one local start: %+v; commands=%v", starts, f.trace("pane.send_input"))
	}
	var profileBits uint8
	for i := 1; i+1 < len(starts[0].Argv); i++ {
		if starts[0].Argv[i] == "-c" {
			profileBits |= codexReadOnlyNetworkConfigBit(starts[0].Argv[i+1])
			i++
		}
	}
	reason := codexSandboxModeReason(starts[0].Argv, []string{"CODEX_HOME=" + filepath.Join(home, ".codex")}, home)
	if profileBits != codexReadOnlyNetworkConfigAllBits || reason == nil || reason.Args["mode"] != "read-only" {
		t.Fatalf("clear lost its read-only profile: %q (%+v)", starts[0].Argv, reason)
	}
	writeThread(t, home, switchedThread, cwd, "")
	f.reply("session.snapshot", snapshot(nil, nil, []any{agentOf("codex", switchedThread, proto.StatusIdle, clearPaneID, "w1:t1", "w1", cwd, "")}, nil))
	_ = listSessions(t, n)
	n.lookForCodexThreadsOnce(t.Context(), []*codexWait{w}, true)
	if got := n.codexAttachedThread(id); got != switchedThread {
		t.Fatalf("discovery did not replace the waiting identity: %q", got)
	}
	var current []proto.Session
	for _, row := range listSessions(t, n) {
		if row.PaneID == clearPaneID {
			current = append(current, row)
		}
	}
	if len(current) != 1 || current[0].SessionID != switchedThread || current[0].AwaitingFirstMessage {
		t.Fatalf("native thread did not replace the waiting row: %+v", current)
	}
	st, _ := n.state.get(switchedThread)
	if st.AppMode != proto.ModePlan || st.Model != "gpt-6" || st.ModelEffort != "high" || st.InheritedTitle != "My agent" || st.Pane != clearPaneID {
		t.Fatalf("clear lost permissions or metadata: %+v", st)
	}
	if old, _ := n.state.get(sidB); old.Pane != "" {
		t.Fatalf("previous thread retained the pane: %+v", old)
	}
	closesNothing(t, f)
}
