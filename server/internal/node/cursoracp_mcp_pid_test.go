//go:build !node_shard || node_cursoracp

package node

import (
	"context"
	"encoding/json"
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

	"github.com/nwverse/persona/server/internal/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func findCursorACPTraceEntries(t *testing.T, tracePath, event string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, m := range readCursorACPTrace(t, tracePath) {
		if ev, _ := m["event"].(string); ev == event {
			out = append(out, m)
		}
	}
	return out
}

func assertPersonaMCPServerEntry(t *testing.T, entry map[string]any, wantBin, wantHome, wantSessionID string) {
	t.Helper()
	servers, ok := entry["mcpServers"].([]any)
	if !ok || len(servers) == 0 {
		t.Fatalf("mcpServers missing or empty in %s trace: %#v", entry["event"], entry["mcpServers"])
	}
	var persona map[string]any
	for _, raw := range servers {
		m, _ := raw.(map[string]any)
		if m["name"] == "persona" {
			persona = m
			break
		}
	}
	if persona == nil {
		t.Fatalf("mcpServers missing 'persona' entry: %#v", servers)
	}
	if got, _ := persona["command"].(string); got != wantBin {
		t.Fatalf("persona mcpServers.command = %q, want %q", got, wantBin)
	}
	argsRaw, _ := persona["args"].([]any)
	if len(argsRaw) != 1 || argsRaw[0] != "mcp" {
		t.Fatalf("persona mcpServers.args = %#v, want [\"mcp\"]", argsRaw)
	}
	envMap := map[string]string{}
	if envList, ok := persona["env"].([]any); ok {
		for _, item := range envList {
			em, _ := item.(map[string]any)
			k, _ := em["name"].(string)
			v, _ := em["value"].(string)
			if k != "" {
				envMap[k] = v
			}
		}
	}
	if envMap["PERSONA_HOME"] != wantHome {
		t.Fatalf("persona mcpServers env PERSONA_HOME = %q, want %q (all=%#v)", envMap["PERSONA_HOME"], wantHome, envMap)
	}
	if wantSessionID != "" && envMap["PERSONA_SESSION_ID"] != wantSessionID {
		t.Fatalf("persona mcpServers env PERSONA_SESSION_ID = %q, want %q (all=%#v)", envMap["PERSONA_SESSION_ID"], wantSessionID, envMap)
	}
}

// TestCursorACPInjectsPersonaMCPServersAndPublishesSessionPIDs verifies that:
//  1. Both session/new and session/load inject the Persona stdio MCP server (not []).
//  2. Live per-session cursor-agent acp worker PIDs are published via runtime.session_pids
//     and bound 1:1 to their session for runtimeAgentCaller / cli.call / mcp.call attribution.
//  3. Descendants cannot spoof another session, and closed workers lose attribution immediately.
func TestCursorACPInjectsPersonaMCPServersAndPublishesSessionPIDs(t *testing.T) {
	home := t.TempDir()
	cursorHome := filepath.Join(home, ".cursor")
	t.Setenv("PERSONA_CURSOR_HOME", cursorHome)
	if err := os.MkdirAll(cursorHome, 0o755); err != nil {
		t.Fatal(err)
	}
	workDir := filepath.Join(t.TempDir(), "proj")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	traceFile := filepath.Join(t.TempDir(), "trace.jsonl")
	useFakeCursorACP(t, cursorHome, "normal", "aaaaaaaa-1111-4222-8333-444444444444", traceFile)

	n, _, _, _ := setupCursorACPTestNode(t, home, nil)
	n.bin = "/usr/local/bin/personad-test"

	// 1. Start a new Cursor ACP session.
	rawRes, err := nodeCall(t, n, "session.start", map[string]any{
		"cwd":      workDir,
		"launcher": "cursor",
		"prompt":   "hello mcp",
	})
	if err != nil {
		t.Fatalf("session.start: %v", err)
	}
	var started struct {
		Session struct {
			SessionID string `json:"session_id"`
		} `json:"session"`
	}
	_ = json.Unmarshal(rawRes, &started)
	sid := started.Session.SessionID
	if !strings.HasPrefix(sid, "cursor-cli-") {
		t.Fatalf("unexpected sid %q (raw=%s)", sid, string(rawRes))
	}

	// session/new must have received Persona MCP server config and PERSONA_HOME env.
	waitCursorACPTrace(t, traceFile, "session/new", 1)
	newEntries := findCursorACPTraceEntries(t, traceFile, "session/new")
	assertPersonaMCPServerEntry(t, newEntries[0], n.bin, n.dir, "")
	if got, _ := newEntries[0]["persona_home"].(string); got != n.dir {
		t.Fatalf("cursor-agent acp child PERSONA_HOME = %q, want %q", got, n.dir)
	}
	workerPID1 := int(newEntries[0]["pid"].(float64))
	if workerPID1 <= 1 {
		t.Fatalf("invalid workerPID1 %d", workerPID1)
	}

	// 2. Wait for runtime.session_pids to register workerPID1 -> sid.
	pollCursorACPCondition(t, 3*time.Second, 25*time.Millisecond, func() bool {
		got, inRT := n.runtimeAgentCaller([]int{999991, workerPID1, os.Getpid()}, sockRequest{
			Kind: "cli.call",
			Name: "report_to_supervisor",
		}, "")
		return inRT && got == sid
	})

	// Spoofing another session ID from a descendant of workerPID1 must be refused.
	if spoofed, inRT := n.runtimeAgentCaller([]int{999991, workerPID1, os.Getpid()}, sockRequest{
		Kind:      "cli.call",
		Name:      "report_to_supervisor",
		SessionID: "cursor-acp-other-session",
	}, "cursor-acp-other-session"); !inRT || spoofed != "" {
		t.Fatalf("spoofed session claim returned (%q, %v), want (\"\", true)", spoofed, inRT)
	}

	// An unrelated process outside the worker's tree must not be attributed.
	if unrelated, inRT := n.runtimeAgentCaller([]int{999992, 1}, sockRequest{
		Kind: "cli.call",
		Name: "report_to_supervisor",
	}, ""); inRT || unrelated != "" {
		t.Fatalf("unrelated process returned (%q, %v), want (\"\", false)", unrelated, inRT)
	}

	// 3. Close the session (kills workerPID1), then verify workerPID1 is evicted from session_pids.
	if _, err := nodeCall(t, n, "session.close", map[string]any{"session_id": sid}); err != nil {
		t.Fatalf("session.close: %v", err)
	}
	pollCursorACPCondition(t, 3*time.Second, 25*time.Millisecond, func() bool {
		_, inRT := n.runtimeAgentCaller([]int{999991, workerPID1, os.Getpid()}, sockRequest{
			Kind: "cli.call",
			Name: "report_to_supervisor",
		}, "")
		return !inRT
	})
	if got, inRT := n.runtimeAgentCaller([]int{999991, workerPID1, os.Getpid()}, sockRequest{
		Kind: "cli.call",
		Name: "report_to_supervisor",
	}, ""); inRT || got != "" {
		t.Fatalf("closed workerPID1 still attributed: (%q, %v)", got, inRT)
	}

	// 4. Send a follow-up message to trigger session/load; verify mcpServers + PERSONA_SESSION_ID + new worker PID.
	if _, err := nodeCall(t, n, "session.send", map[string]any{
		"session_id": sid,
		"text":       "resume after close",
	}); err != nil {
		t.Fatalf("session.send: %v", err)
	}
	waitCursorACPTrace(t, traceFile, "session/load", 1)
	loadEntries := findCursorACPTraceEntries(t, traceFile, "session/load")
	assertPersonaMCPServerEntry(t, loadEntries[0], n.bin, n.dir, sid)
	if got, _ := loadEntries[0]["persona_session_id"].(string); got != sid {
		t.Fatalf("cursor-agent acp resumed child PERSONA_SESSION_ID = %q, want %q", got, sid)
	}
	workerPID2 := int(loadEntries[0]["pid"].(float64))
	if workerPID2 <= 1 || workerPID2 == workerPID1 {
		t.Fatalf("unexpected workerPID2=%d (workerPID1=%d)", workerPID2, workerPID1)
	}

	pollCursorACPCondition(t, 3*time.Second, 25*time.Millisecond, func() bool {
		got, inRT := n.runtimeAgentCaller([]int{999993, workerPID2, os.Getpid()}, sockRequest{
			Kind: "mcp.call",
			Name: "todo_decisions",
		}, "")
		return inRT && got == sid
	})
}

// TestCursorACPRealLiveMCPAndToolAttribution exercises a real cursor-agent acp subprocess
// with a real compiled personad binary to verify:
//  1. cursor-agent acp accepts our ACP mcpServers payload and spawns `personad mcp` which reaches node.sock (`mcp.tools`).
//  2. Running `personad tool report_to_supervisor ...` from Cursor ACP's shell (or MCP call) passes
//     OS process-tree attribution (clicall.go / runtime.session_pids) with session_id == sid, assistant == false.
//
// Run with:
//
//	GOTOOLCHAIN=auto PERSONA_REAL_CURSOR_ACP=1 go test -v -run TestCursorACPRealLiveMCPAndToolAttribution ./internal/node
func TestCursorACPRealLiveMCPAndToolAttribution(t *testing.T) {
	if os.Getenv("PERSONA_REAL_CURSOR_ACP") != "1" {
		t.Skip("set PERSONA_REAL_CURSOR_ACP=1 to run live test against real cursor-agent acp")
	}
	if _, err := exec.LookPath("cursor-agent"); err != nil {
		t.Skipf("cursor-agent not installed: %v", err)
	}

	realHome := userHome()
	t.Setenv("PERSONA_CURSOR_HOME", filepath.Join(realHome, ".cursor"))
	storeDir := filepath.Join(realHome, ".cursor", "chats")
	before := map[string]struct{}{}
	if dirs, err := os.ReadDir(storeDir); err == nil {
		for _, ws := range dirs {
			if !ws.IsDir() {
				continue
			}
			if sub, err := os.ReadDir(filepath.Join(storeDir, ws.Name())); err == nil {
				for _, s := range sub {
					before[filepath.Join(ws.Name(), s.Name())] = struct{}{}
				}
			}
		}
	}
	t.Cleanup(func() {
		dirs, err := os.ReadDir(storeDir)
		if err != nil {
			return
		}
		for _, ws := range dirs {
			if !ws.IsDir() {
				continue
			}
			wsPath := filepath.Join(storeDir, ws.Name())
			sub, err := os.ReadDir(wsPath)
			if err != nil {
				continue
			}
			for _, s := range sub {
				key := filepath.Join(ws.Name(), s.Name())
				if _, existed := before[key]; !existed {
					_ = os.RemoveAll(filepath.Join(wsPath, s.Name()))
				}
			}
		}
	})

	// Build a real personad binary into t.TempDir() so cursor-agent acp can launch
	// both `personad mcp` and `personad tool ...` against this test node's unix socket.
	personadBin := filepath.Join(t.TempDir(), "personad")
	buildCmd := exec.Command("go", "build", "-o", personadBin, "./cmd/personad")
	buildCmd.Dir = filepath.Join("..", "..")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build personad: %v\n%s", err, string(out))
	}

	workDir := t.TempDir()

	// Set up test node with a live unix socket (n.serveSock) and a fake hub RPC peer
	// that records mcp.tools and mcp.call requests.
	n, _ := testNode(t)
	n.home = t.TempDir()
	n.bin = personadBin
	sockPath := filepath.Join(n.dir, "node.sock")
	runtimeSock := filepath.Join(n.dir, "runtime.sock")
	n.logger = log.New(io.Discard, "", 0)
	n.setCursorHistory(false)
	n.setCursorACP(true)

	type recordedCall struct {
		Method    string
		Name      string
		SessionID string
		Assistant bool
		Args      map[string]any
	}
	var callsMu sync.Mutex
	var mcpToolsCount int
	var mcpCalls []recordedCall

	nodeEnd, hubEnd := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())

	hubPeer := rpc.New("h", hubEnd)
	hubPeer.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		switch method {
		case "mcp.tools":
			callsMu.Lock()
			mcpToolsCount++
			callsMu.Unlock()
			return map[string]any{
				"tools": []proto.Tool{
					{
						Name:        "report_to_supervisor",
						Description: "Report progress to the Persona supervisor.",
						InputSchema: json.RawMessage(`{"type":"object","properties":{"summary":{"type":"string"}},"required":["summary"]}`),
					},
					{
						Name:        "todo_decisions",
						Description: "Read decisions on the current todo.",
						InputSchema: json.RawMessage(`{"type":"object","properties":{}}`),
					},
				},
			}, nil
		case "mcp.call":
			var p struct {
				Name      string         `json:"name"`
				SessionID string         `json:"session_id"`
				Assistant bool           `json:"assistant"`
				Args      map[string]any `json:"args"`
			}
			_ = json.Unmarshal(params, &p)
			callsMu.Lock()
			mcpCalls = append(mcpCalls, recordedCall{
				Method:    method,
				Name:      p.Name,
				SessionID: p.SessionID,
				Assistant: p.Assistant,
				Args:      p.Args,
			})
			callsMu.Unlock()
			return proto.TextResult("LIVE_ATTRIBUTION_VERIFIED_9876", false), nil
		case "interaction.create":
			yes := true
			return proto.Resolution{Allow: &yes}, nil
		default:
			return map[string]any{"ok": true}, nil
		}
	}
	go func() { _ = hubPeer.Serve(ctx, hubEnd) }()

	nodePeer := rpc.New("n", nodeEnd)
	nodePeer.OnRequest = n.handle
	go func() { _ = nodePeer.Serve(ctx, nodeEnd) }()
	n.peer = nodePeer

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		cancel()
		t.Fatalf("listen node.sock: %v", err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go n.serveSock(ctx, c)
		}
	}()

	rh, err := listenNodeTestRuntime(ctx, n, runtimeSock)
	if err != nil {
		cancel()
		_ = ln.Close()
		t.Fatalf("listenNodeTestRuntime: %v", err)
	}
	n.runtimes = rh.reg
	n.runtimeHost = rh
	rh.setCursorACPBridge(true)

	t.Cleanup(func() {
		rh.stopBridges()
		cancel()
		_ = ln.Close()
		_ = nodeEnd.Close()
		_ = hubEnd.Close()
		rh.waitDone()
	})

	pollCursorACPCondition(t, 5*time.Second, 15*time.Millisecond, func() bool {
		return n.runtimes.connected(cursor.ECursorACPRuntimeID)
	})

	liveCall := func(method string, params any) (json.RawMessage, error) {
		raw, err := json.Marshal(params)
		if err != nil {
			return nil, err
		}
		callCtx, callCancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer callCancel()
		res, err := n.handle(callCtx, method, raw)
		if err != nil {
			return nil, err
		}
		return json.Marshal(res)
	}

	// Start a real cursor-agent acp session in bypassPermissions mode so shell/MCP tools execute cleanly.
	prompt := "Run this exact shell command and print its stdout verbatim: " +
		personadBin + ` tool report_to_supervisor '{"summary":"live-test-ping"}'`
	rawRes, err := liveCall("session.start", map[string]any{
		"cwd":             workDir,
		"launcher":        "cursor",
		"prompt":          prompt,
		"permission_mode": "bypassPermissions",
	})
	if err != nil {
		t.Fatalf("real cursor-agent acp session.start failed: %v", err)
	}
	var started struct {
		Session struct {
			SessionID string `json:"session_id"`
		} `json:"session"`
	}
	_ = json.Unmarshal(rawRes, &started)
	sid := started.Session.SessionID
	if sid == "" {
		t.Fatalf("empty session_id from session.start: %s", string(rawRes))
	}
	if uuid, ok := cursor.ECursorACPUUIDFromID(sid); ok {
		t.Cleanup(func() {
			_, _ = liveCall("session.close", map[string]any{"session_id": sid})
			_ = os.RemoveAll(filepath.Join(cursor.ECursorACPSessionsRoot(realHome), uuid))
		})
	} else {
		defer func() { _, _ = liveCall("session.close", map[string]any{"session_id": sid}) }()
	}
	t.Logf("started real cursor-agent acp session: %s", sid)

	// Wait until our fake hub receives report_to_supervisor with session_id == sid.
	var matchedCall *recordedCall
	pollCursorACPCondition(t, 90*time.Second, 500*time.Millisecond, func() bool {
		callsMu.Lock()
		defer callsMu.Unlock()
		for i := range mcpCalls {
			if mcpCalls[i].Name == "report_to_supervisor" {
				c := mcpCalls[i]
				matchedCall = &c
				break
			}
		}
		return matchedCall != nil && mcpToolsCount > 0
	})

	callsMu.Lock()
	toolsSeen := mcpToolsCount
	allCalls := append([]recordedCall(nil), mcpCalls...)
	callsMu.Unlock()
	t.Logf("real cursor-agent acp observed mcp.tools=%d mcp.calls=%+v", toolsSeen, allCalls)

	if toolsSeen == 0 {
		t.Fatalf("real cursor-agent acp never connected to injected Persona MCP server (mcp.tools count = 0)")
	}
	if matchedCall == nil {
		t.Fatalf("real cursor-agent acp never successfully completed report_to_supervisor call (calls=%+v)", allCalls)
	}
	if matchedCall.SessionID != sid {
		t.Fatalf("report_to_supervisor attributed to session_id=%q, want %q", matchedCall.SessionID, sid)
	}
	if matchedCall.Assistant {
		t.Fatalf("report_to_supervisor attributed with assistant=true, want false")
	}
}
