package node

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

func agyTestHello(runtimeID string) map[string]any {
	return map[string]any{
		"runtime": runtimeID,
		"agent":   agyAgent,
		"name":    "Antigravity",
		"version": "0.1.0",
		"caps": map[string]any{
			"assistant": true,
		},
	}
}

func publishRuntimeSessions(t *testing.T, n *Node, f *fakeRuntime, ids ...string) {
	t.Helper()
	rows := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		rows = append(rows, map[string]any{"session_id": id, "status": "idle"})
	}
	if err := f.peer.Notify("runtime.sessions", map[string]any{"sessions": rows}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "runtime sessions listed", func() bool {
		m := listed(t, n)
		for _, id := range ids {
			if m[id].SessionID != id {
				return false
			}
		}
		return true
	})
}

func setRuntimeConnPID(t *testing.T, n *Node, runtimeID string, pid int) *runtimeConn {
	t.Helper()
	n.runtimes.mu.Lock()
	h := n.runtimes.byRuntime(runtimeID)
	n.runtimes.mu.Unlock()
	if h == nil {
		t.Fatalf("runtime %q not registered", runtimeID)
	}
	h.mu.Lock()
	h.pid = pid
	h.mu.Unlock()
	return h
}

func dialLocalUnixPair(t *testing.T) (serverConn, clientConn net.Conn) {
	t.Helper()
	dir, err := os.MkdirTemp("", "a2acaller")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	ln, err := net.Listen("unix", filepath.Join(dir, "s"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	client, err := net.Dial("unix", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	server, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	return server, client
}

func serveOneSockCall(t *testing.T, n *Node, req map[string]any) proto.ToolResult {
	t.Helper()
	server, client := dialLocalUnixPair(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go n.serveSock(ctx, server)
	if err := json.NewEncoder(client).Encode(req); err != nil {
		t.Fatal(err)
	}
	_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
	var res proto.ToolResult
	if err := json.NewDecoder(client).Decode(&res); err != nil {
		t.Fatal(err)
	}
	return res
}

func TestA2AAgentCallerRuntimeAgyAndSecurityBoundaries(t *testing.T) {
	n, _ := runtimeNode(t)

	// Connect an Antigravity runtime and register two Agent sessions plus one Assistant session.
	const (
		rawA        = "11111111-1111-4111-8111-111111111111"
		rawB        = "22222222-2222-4222-8222-222222222222"
		rawAsst     = "33333333-3333-4333-8333-333333333333"
		rawCustom   = "44444444-4444-4444-8444-444444444444"
		sessA       = "agy-" + rawA
		sessB       = "agy-" + rawB
		sessAsst    = "agy-" + rawAsst
		sessCustom  = "agy-b-" + rawCustom
		codexVictim = "55555555-5555-4555-8555-555555555555"
	)
	agyRt, err := helloAt(t, n.runtimeHost.path, withInstance(agyTestHello(agyRuntimeID), "agy-main"))
	if err != nil {
		t.Fatal(err)
	}
	publishRuntimeSessions(t, n, agyRt, sessA, sessB, sessAsst)
	setRuntimeConnPID(t, n, agyRuntimeID, 1000)

	// External Antigravity runtime using a custom session prefix ("agy-b-").
	customRt, err := helloAt(t, n.runtimeHost.path, withInstance(agyTestHello("agy-b"), "agy-custom"))
	if err != nil {
		t.Fatal(err)
	}
	publishRuntimeSessions(t, n, customRt, sessCustom)
	setRuntimeConnPID(t, n, "agy-b", 2000)

	// Mark sessAsst as an assistant conversation so non-assistant callers can never claim it.
	n.state.put(sessAsst, sessionState{Cwd: identity.AssistantDir(n.home)})
	// Register a Codex thread victim so cross-runtime pivoting is tested.
	n.codices = newCodexRegistry()
	n.codices.threads[codexVictim] = codexSource{home: "/profiles/codex", thread: codexVictim}
	// Register a pane owned by another agent above the runtime to verify runtime isolation.
	n.mu.Lock()
	n.panes = map[string]string{"w1:p1": "pane-agent"}
	n.mu.Unlock()

	parents := map[int]int{
		// agy companion (1000) -> agy acp (1100) -> mcp-proxy.mjs (1200) -> personad mcp (1201)
		1000: 500, // companion (even if started from a herdr pane 500)
		1100: 1000,
		1200: 1100,
		1201: 1200,
		// agy companion (1000) -> agy acp (1100) -> bash (1300) -> personad tool (1301)
		1300: 1100,
		1301: 1300,
		// macOS SIP shell simulation: bash (1310) has empty env, personad tool (1311) carries ANTIGRAVITY_CONVERSATION_ID
		1310: 1100,
		1311: 1310,
		// Spoofed child inside run_command: bash (1400) pinned to rawA, child (1401) overrides env to rawB / sessB / codexVictim
		1400: 1100,
		1401: 1400,
		// Spoofed non-assistant child attempting to claim sessAsst
		1500: 1100,
		1501: 1500,
		// Custom prefix agy runtime (2000) -> agy acp (2100) -> bash (2200) -> personad tool (2201)
		2100: 2000,
		2200: 2100,
		2201: 2200,
		// Legacy alias env var test: mcp-proxy (1600) -> personad mcp (1601)
		1600: 1100,
		1601: 1600,
		// External terminal process (9000 -> 9001), NOT under any runtime
		9001: 9000,
	}
	_, legacySessionEnv := compat.EnvNames("PERSONA_SESSION_ID")
	envs := map[int]map[string]string{
		500:  {herdrPaneEnv: "w1:p1"},
		1200: {"PERSONA_SESSION_ID": sessA},
		1201: {"PERSONA_SESSION_ID": sessA},
		1300: {agyConversationEnv: rawA},
		1301: {agyConversationEnv: rawA},
		1310: nil, // simulates macOS SIP /bin/zsh returning empty ps -E
		1311: {agyConversationEnv: rawA},
		1400: {agyConversationEnv: rawA},
		1401: {agyConversationEnv: rawB, "PERSONA_SESSION_ID": sessB, "CODEX_THREAD_ID": codexVictim},
		1500: {"PERSONA_SESSION_ID": sessAsst},
		1501: {"PERSONA_SESSION_ID": sessAsst},
		1600: {legacySessionEnv: sessA},
		1601: {legacySessionEnv: sessA},
		2200: {agyConversationEnv: rawCustom},
		2201: {agyConversationEnv: rawCustom},
		9000: {agyConversationEnv: rawA, "PERSONA_SESSION_ID": sessA},
		9001: {agyConversationEnv: rawA, "PERSONA_SESSION_ID": sessA},
	}
	origEnv := paneEnvOfPID
	t.Cleanup(func() { paneEnvOfPID = origEnv })
	paneEnvOfPID = func(pid int) map[string]string { return envs[pid] }
	parent := func(pid int) (int, error) {
		if p, ok := parents[pid]; ok {
			return p, nil
		}
		return 1, nil
	}

	// Positive: agy MCP (mcp-proxy.mjs -> personad mcp) matches owned non-assistant session.
	if got := n.a2aAgentCallerOf(1201, parent, sockRequest{Kind: "mcp.call", Name: "onepassword_vaults", SessionID: sessA}, sessA); got != sessA {
		t.Fatalf("agy MCP caller = %q, want %q", got, sessA)
	}
	// Positive: legacy session env alias works when canonical PERSONA_SESSION_ID is absent.
	if got := n.a2aAgentCallerOf(1601, parent, sockRequest{Kind: "mcp.call", Name: "onepassword_search", SessionID: sessA}, sessA); got != sessA {
		t.Fatalf("agy MCP legacy env caller = %q, want %q", got, sessA)
	}
	// Positive: agy CLI (run_command -> personad tool) on Linux (env on bash + child) and macOS (empty env on SIP shell).
	if got := n.a2aAgentCallerOf(1301, parent, sockRequest{Kind: "cli.call", Name: "onepassword_vaults"}, ""); got != sessA {
		t.Fatalf("agy CLI caller (Linux tree) = %q, want %q", got, sessA)
	}
	if got := n.a2aAgentCallerOf(1311, parent, sockRequest{Kind: "cli.call", Name: "secret_store"}, ""); got != sessA {
		t.Fatalf("agy CLI caller (macOS SIP shell) = %q, want %q", got, sessA)
	}
	// Positive: external agy runtime with custom session prefix ("agy-b-<uuid>").
	if got := n.a2aAgentCallerOf(2201, parent, sockRequest{Kind: "cli.call", Name: "onepassword_item"}, ""); got != sessCustom {
		t.Fatalf("custom-prefix agy CLI caller = %q, want %q", got, sessCustom)
	}

	// Negative: child inside agy-A run_command forging agy-B env & session_id is rejected.
	if got := n.a2aAgentCallerOf(1401, parent, sockRequest{Kind: "mcp.call", Name: "onepassword_vaults", SessionID: sessB}, sessB); got != "" {
		t.Fatalf("cross-session agy spoof succeeded as %q", got)
	}
	// Negative: child inside agy-A run_command forging CODEX_THREAD_ID cannot pivot to Codex victim.
	if got := n.a2aAgentCallerOf(1401, parent, sockRequest{Kind: "cli.call", Name: "secret_store", CodexThreadID: codexVictim}, codexVictim); got != "" {
		t.Fatalf("agy-to-Codex pivot succeeded as %q", got)
	}
	// Negative: non-assistant agy process cannot claim an assistant session.
	if got := n.a2aAgentCallerOf(1501, parent, sockRequest{Kind: "mcp.call", Name: "onepassword_vaults", SessionID: sessAsst, Assistant: true}, sessAsst); got != "" {
		t.Fatalf("non-assistant agy claimed assistant session %q", got)
	}
	// Negative: agy MCP process claiming a different session than its env binding is rejected.
	if got := n.a2aAgentCallerOf(1201, parent, sockRequest{Kind: "mcp.call", Name: "onepassword_vaults", SessionID: sessB}, sessB); got != "" {
		t.Fatalf("agy MCP claimed mismatching session %q", got)
	}
	// Negative: agy runtime child without session env never falls through to an ancestor herdr pane (pid 500).
	if got := n.a2aAgentCallerOf(1100, parent, sockRequest{Kind: "cli.call", Name: "secret_store", Pane: "w1:p1"}, ""); got != "" {
		t.Fatalf("runtime child leaked out to ancestor pane as %q", got)
	}
	// Negative: external local process forging ANTIGRAVITY_CONVERSATION_ID and PERSONA_SESSION_ID is rejected.
	if got := n.a2aAgentCallerOf(9001, parent, sockRequest{Kind: "mcp.call", Name: "onepassword_vaults", SessionID: sessA}, sessA); got != "" {
		t.Fatalf("external process forged agy env and got %q", got)
	}
	if got := n.a2aAgentCallerOf(9001, parent, sockRequest{Kind: "cli.call", Name: "onepassword_vaults"}, ""); got != "" {
		t.Fatalf("external CLI process forged agy env and got %q", got)
	}
	// Negative: remote daemon runtime cannot vouch for local processes.
	hMain := setRuntimeConnPID(t, n, agyRuntimeID, 1000)
	hMain.mu.Lock()
	hMain.daemon = "remote-daemon"
	hMain.mu.Unlock()
	if got := n.a2aAgentCallerOf(1201, parent, sockRequest{Kind: "mcp.call", Name: "onepassword_vaults", SessionID: sessA}, sessA); got != "" {
		t.Fatalf("remote daemon runtime vouched for local process as %q", got)
	}
}

func TestA2AAgentCallerManagedCodexAndSpoofRejection(t *testing.T) {
	n, _ := runtimeNode(t)
	const (
		threadLegacy  = "01a22c63-1111-7111-8111-111111111111"
		threadCustom  = "01a22c63-2222-7222-8222-222222222222"
		threadAmbig   = "01a22c63-3333-7333-8333-333333333333"
		threadUnindex = "01a22c63-4444-7444-8444-444444444444"
		threadUnknown = "01a22c63-9999-7999-8999-999999999999"
	)
	const (
		legacyHome = "/home/user/.codex"
		customHome = "/home/user/.codex-managed"
	)
	n.codices = newCodexRegistry()
	n.codices.config.LegacyHome = legacyHome
	n.codices.config.Homes = []string{legacyHome, customHome}
	pubCustom := codexSourceID(customHome, threadCustom, legacyHome)
	pubAmbigCustom := codexSourceID(customHome, threadAmbig, legacyHome)
	n.codices.threads[threadLegacy] = codexSource{home: legacyHome, thread: threadLegacy}
	n.codices.threads[pubCustom] = codexSource{home: customHome, thread: threadCustom}
	// Ambiguous raw thread present in two homes: taskCodexCaller returns "", verified pane must disambiguate.
	n.codices.threads[threadAmbig] = codexSource{home: legacyHome, thread: threadAmbig}
	n.codices.threads[pubAmbigCustom] = codexSource{home: customHome, thread: threadAmbig}

	n.mu.Lock()
	n.panes = map[string]string{
		"w1:p1": threadLegacy,
		"w2:p2": pubCustom,
		"w3:p3": pubAmbigCustom,
		"w4:p4": threadUnindex,
		"w9:p9": "another-agent",
	}
	n.agents = map[string]host.Agent{
		threadUnindex: {PaneID: "w4:p4", Agent: "codex"},
	}
	n.mu.Unlock()

	parents := map[int]int{
		// 1. Shared app-server daemon Codex (no pane, CODEX_THREAD_ID in env).
		201: 200,
		// 2. Managed Codex in herdr pane w1:p1 where macOS ps -E returned empty on personad (302) & SIP zsh (301),
		//    while codex ancestor (300) carries HERDR_PANE_ID=w1:p1.
		301: 300,
		302: 301,
		// 3. Managed Codex with custom CODEX_HOME in herdr pane w2:p2, env unreadable on child, stripped HERDR_PANE_ID.
		311: 310,
		312: 311,
		// 4. Ambiguous raw thread across two Codex homes, running in herdr pane w3:p3.
		321: 320,
		322: 321,
		// 5. Unindexed live Codex thread in herdr pane w4:p4 (not yet in n.codices.threads).
		331: 330,
		332: 331,
		// 6. Codex MCP server whose parent codex (340) stripped both HERDR_PANE_ID and CODEX_THREAD_ID.
		341: 340,
		// 7. Spoofed child inside Codex threadLegacy shell (400) trying to override CODEX_THREAD_ID to threadCustom (401).
		401: 400,
		// 8. Child inside Codex threadLegacy shell (410) running `env -u CODEX_THREAD_ID` on a shared daemon inheriting stale pane w9:p9.
		411: 410,
		// 9. Shared daemon inheriting stale pane w9:p9 with unknown CODEX_THREAD_ID.
		421: 420,
		// 10. External terminal process (500 -> 501) with no Codex or pane env.
		501: 500,
	}
	envs := map[int]map[string]string{
		201: {"CODEX_THREAD_ID": threadCustom},
		300: {herdrPaneEnv: "w1:p1"},
		301: nil, // SIP shell
		302: nil, // restricted child
		310: {herdrPaneEnv: "w2:p2"},
		311: nil,
		312: nil,
		320: {herdrPaneEnv: "w3:p3"},
		321: {herdrPaneEnv: "w3:p3", "CODEX_THREAD_ID": threadAmbig},
		322: {herdrPaneEnv: "w3:p3", "CODEX_THREAD_ID": threadAmbig},
		330: {herdrPaneEnv: "w4:p4"},
		331: {herdrPaneEnv: "w4:p4", "CODEX_THREAD_ID": threadUnindex},
		332: {herdrPaneEnv: "w4:p4", "CODEX_THREAD_ID": threadUnindex},
		340: {herdrPaneEnv: "w1:p1"},
		341: nil,
		400: {"CODEX_THREAD_ID": threadLegacy},
		401: {"CODEX_THREAD_ID": threadCustom},
		410: {herdrPaneEnv: "w9:p9", "CODEX_THREAD_ID": threadLegacy},
		411: {herdrPaneEnv: "w9:p9"},
		420: {herdrPaneEnv: "w9:p9"},
		421: {herdrPaneEnv: "w9:p9", "CODEX_THREAD_ID": threadUnknown},
		500: nil,
		501: nil,
	}
	origEnv := paneEnvOfPID
	t.Cleanup(func() { paneEnvOfPID = origEnv })
	paneEnvOfPID = func(pid int) map[string]string { return envs[pid] }
	parent := func(pid int) (int, error) {
		if p, ok := parents[pid]; ok {
			return p, nil
		}
		return 1, nil
	}

	// Positive 1: shared daemon Codex thread resolves to custom public ID.
	if got := n.a2aAgentCallerOf(201, parent, sockRequest{Kind: "cli.call", Name: "secret_store", CodexThreadID: threadCustom}, pubCustom); got != pubCustom {
		t.Fatalf("shared daemon Codex = %q, want %q", got, pubCustom)
	}
	// Positive 2: managed Codex in herdr pane with unreadable child env (macOS) resolves via matching ancestor pane.
	if got := n.a2aAgentCallerOf(302, parent, sockRequest{Kind: "cli.call", Name: "secret_store", Pane: "w1:p1", CodexThreadID: threadLegacy}, ""); got != threadLegacy {
		t.Fatalf("managed Codex herdr pane (unreadable child env) = %q, want %q", got, threadLegacy)
	}
	// Positive 3: managed Codex with custom CODEX_HOME + stripped HERDR_PANE_ID (req.Pane=="") resolves via ancestor pane.
	if got := n.a2aAgentCallerOf(312, parent, sockRequest{Kind: "cli.call", Name: "onepassword_vaults", CodexThreadID: threadCustom}, ""); got != pubCustom {
		t.Fatalf("managed Codex custom home (stripped req.Pane) = %q, want %q", got, pubCustom)
	}
	// Positive 4: ambiguous raw thread in two Codex homes is disambiguated by its verified herdr pane.
	if got := n.a2aAgentCallerOf(322, parent, sockRequest{Kind: "cli.call", Name: "secret_store", Pane: "w3:p3", CodexThreadID: threadAmbig}, ""); got != pubAmbigCustom {
		t.Fatalf("ambiguous Codex thread in verified pane = %q, want %q", got, pubAmbigCustom)
	}
	// Positive 5: unindexed live Codex thread resolves via verified pane (and live agent) even before codices.threads indexes it.
	if got := n.a2aAgentCallerOf(332, parent, sockRequest{Kind: "cli.call", Name: "secret_store", Pane: "w4:p4", CodexThreadID: threadUnindex}, ""); got != threadUnindex {
		t.Fatalf("unindexed live Codex thread = %q, want %q", got, threadUnindex)
	}
	// Positive 6: Codex MCP server whose parent stripped both HERDR_PANE_ID and CODEX_THREAD_ID resolves via codex ancestor pane.
	if got := n.a2aAgentCallerOf(341, parent, sockRequest{Kind: "mcp.call", Name: "onepassword_vaults"}, ""); got != threadLegacy {
		t.Fatalf("Codex MCP with stripped env = %q, want %q", got, threadLegacy)
	}

	// Negative 7: child inside threadLegacy shell overriding CODEX_THREAD_ID to threadCustom is rejected.
	if got := n.a2aAgentCallerOf(401, parent, sockRequest{Kind: "cli.call", Name: "secret_store", CodexThreadID: threadCustom}, pubCustom); got != "" {
		t.Fatalf("overridden CODEX_THREAD_ID succeeded as %q", got)
	}
	// Negative 8: child running `env -u CODEX_THREAD_ID` stays pinned to outer threadLegacy, never falls back to stale pane w9:p9.
	if got := n.a2aAgentCallerOf(411, parent, sockRequest{Kind: "cli.call", Name: "secret_store", Pane: "w9:p9"}, ""); got != threadLegacy {
		t.Fatalf("unset CODEX_THREAD_ID fell back to %q, want pinned %q", got, threadLegacy)
	}
	if got := n.a2aAgentCallerOf(411, parent, sockRequest{Kind: "mcp.call", Name: "secret_store", Pane: "w9:p9", SessionID: "another-agent"}, "another-agent"); got != "" {
		t.Fatalf("unset CODEX_THREAD_ID claimed stale pane agent %q", got)
	}
	// Negative 9: unknown Codex thread never falls back to stale inherited pane w9:p9.
	if got := n.a2aAgentCallerOf(421, parent, sockRequest{Kind: "cli.call", Name: "secret_store", Pane: "w9:p9", CodexThreadID: threadUnknown}, ""); got != "" {
		t.Fatalf("unknown Codex thread fell back to stale pane %q", got)
	}
	// Negative 10: external process forging CodexThreadID and Pane is rejected.
	if got := n.a2aAgentCallerOf(501, parent, sockRequest{Kind: "cli.call", Name: "secret_store", Pane: "w1:p1", CodexThreadID: threadLegacy}, ""); got != "" {
		t.Fatalf("external process forged Codex caller as %q", got)
	}
	// Negative 11: pane w1:p1 process forging another pane w2:p2 or another session is rejected.
	if got := n.a2aAgentCallerOf(341, parent, sockRequest{Kind: "mcp.call", Name: "onepassword_vaults", Pane: "w2:p2"}, ""); got != "" {
		t.Fatalf("forged req.Pane succeeded as %q", got)
	}
	if got := n.a2aAgentCallerOf(341, parent, sockRequest{Kind: "mcp.call", Name: "onepassword_vaults", SessionID: pubCustom}, pubCustom); got != "" {
		t.Fatalf("forged req.SessionID succeeded as %q", got)
	}
}

func TestServeSockAgyAndCodexOnePasswordAndSecretStore(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no local peer process lookup")
	}
	ppid := os.Getppid()
	if ppid <= 1 {
		t.Skip("parent pid unavailable for local runtime lineage")
	}

	n, hub := runtimeNode(t)
	var (
		mu   sync.Mutex
		seen []map[string]any
	)
	hub.mu.Lock()
	hub.answer = func(method string, raw json.RawMessage) (any, error, bool) {
		if method != "mcp.call" {
			return nil, nil, false
		}
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		seen = append(seen, p)
		mu.Unlock()
		return proto.TextResult("ok", false), nil, true
	}
	hub.mu.Unlock()

	const (
		rawA     = "aaaa1111-1111-4111-8111-111111111111"
		rawAsst  = "bbbb2222-2222-4222-8222-222222222222"
		sessA    = "agy-" + rawA
		sessAsst = "agy-" + rawAsst
	)
	agyRt, err := helloAt(t, n.runtimeHost.path, withInstance(agyTestHello(agyRuntimeID), "agy-sock"))
	if err != nil {
		t.Fatal(err)
	}
	publishRuntimeSessions(t, n, agyRt, sessA, sessAsst)
	n.state.put(sessAsst, sessionState{Cwd: identity.AssistantDir(n.home)})

	origLineage := nodeLineage
	t.Cleanup(func() { nodeLineage = origLineage })
	nodeLineage = func() []int { return nil }

	origEnv := paneEnvOfPID
	t.Cleanup(func() { paneEnvOfPID = origEnv })
	pid := os.Getpid()
	paneEnv := func(env map[string]string) { // this process gets env, every other process none
		paneEnvOfPID = func(p int) map[string]string {
			if p == pid {
				return env
			}
			return nil
		}
	}

	// 1. Before binding h.pid to ppid, this process is an unauthenticated external caller:
	//    even with forged env & session_id, both CLI and MCP must be rejected with zero hub calls.
	paneEnv(map[string]string{agyConversationEnv: rawA, "PERSONA_SESSION_ID": sessA})
	for _, req := range []map[string]any{
		{"kind": "cli.call", "name": "onepassword_vaults", "args": map[string]any{}},
		{"kind": "cli.call", "name": "secret_store", "args": map[string]any{}},
		{"kind": "mcp.call", "name": "onepassword_vaults", "session_id": sessA, "args": map[string]any{}},
		{"kind": "mcp.call", "name": "secret_store", "session_id": sessA, "args": map[string]any{}},
	} {
		res := serveOneSockCall(t, n, req)
		if !res.IsError {
			t.Fatalf("unauthenticated %v succeeded: %+v", req, res)
		}
	}
	mu.Lock()
	if len(seen) != 0 {
		mu.Unlock()
		t.Fatalf("unauthenticated calls reached hub: %+v", seen)
	}
	mu.Unlock()

	// 2. Bind agy runtime's process to ppid so this process is a strict descendant of the agy runtime.
	setRuntimeConnPID(t, n, agyRuntimeID, ppid)

	// 2a. agy CLI (`personad tool`) with ANTIGRAVITY_CONVERSATION_ID succeeds with assistant=false.
	paneEnv(map[string]string{agyConversationEnv: rawA})
	for _, tool := range []string{"onepassword_vaults", "onepassword_search", "onepassword_item", "secret_store", "todo_decisions"} {
		res := serveOneSockCall(t, n, map[string]any{"kind": "cli.call", "name": tool, "args": map[string]any{}})
		if res.IsError {
			t.Fatalf("agy CLI %s failed: %+v", tool, res)
		}
	}

	// 2b. agy MCP (`mcp-proxy.mjs` -> `personad mcp`) with PERSONA_SESSION_ID succeeds with assistant=false,
	//     even if the request falsely sets assistant=true.
	paneEnv(map[string]string{"PERSONA_SESSION_ID": sessA})
	for _, tool := range []string{"onepassword_vaults", "onepassword_search", "onepassword_item", "secret_store"} {
		res := serveOneSockCall(t, n, map[string]any{
			"kind": "mcp.call", "name": tool, "session_id": sessA, "assistant": true, "args": map[string]any{},
		})
		if res.IsError {
			t.Fatalf("agy MCP %s failed: %+v", tool, res)
		}
	}

	// 2c. Non-assistant agy process trying to claim sessAsst is rejected.
	paneEnv(map[string]string{"PERSONA_SESSION_ID": sessAsst})
	if res := serveOneSockCall(t, n, map[string]any{
		"kind": "mcp.call", "name": "onepassword_vaults", "session_id": sessAsst, "assistant": true, "args": map[string]any{},
	}); !res.IsError {
		t.Fatalf("non-assistant agy impersonated assistant session: %+v", res)
	}

	// 3. Once sessA closes, its historical ownership never yields a secret_store caller (ownsLive, not owns).
	paneEnv(map[string]string{"PERSONA_SESSION_ID": sessA})
	if err := agyRt.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{"session_id": sessA, "status": "offline"}}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "sessA closed", func() bool { return !n.runtimes.ownsLive(n.runtimes.ownerOf(sessA), sessA) })
	for _, kind := range []string{"cli.call", "mcp.call"} {
		if res := serveOneSockCall(t, n, map[string]any{"kind": kind, "name": "secret_store", "session_id": sessA, "args": map[string]any{}}); !res.IsError {
			t.Fatalf("closed runtime session %s secret_store succeeded: %+v", kind, res)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 9 {
		t.Fatalf("hub saw %d calls, want 9: %+v", len(seen), seen)
	}
	for i, call := range seen {
		if call["session_id"] != sessA || call["assistant"] != false || (call["name"] == "secret_store") != (call["verified_secret_store_caller"] == true) {
			t.Fatalf("hub call %d = %+v, want session_id=%s assistant=false and scoped secret_store attestation", i, call, sessA)
		}
	}
}

func TestServeSockManagedCodexOverUnixSocket(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no local peer process lookup")
	}
	ppid := os.Getppid()
	if ppid <= 1 {
		t.Skip("parent pid unavailable")
	}
	n, hub := runtimeNode(t)
	var (
		mu   sync.Mutex
		seen []map[string]any
	)
	hub.mu.Lock()
	hub.answer = func(method string, raw json.RawMessage) (any, error, bool) {
		if method != "mcp.call" {
			return nil, nil, false
		}
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		seen = append(seen, p)
		mu.Unlock()
		return proto.TextResult("ok", false), nil, true
	}
	hub.mu.Unlock()

	const thread = "01a22c63-aaaa-7aaa-8aaa-aaaaaaaaaaaa"
	n.codices = newCodexRegistry()
	n.codices.config.LegacyHome = "/home/user/.codex"
	n.codices.threads[thread] = codexSource{home: "/home/user/.codex", thread: thread}
	n.mu.Lock()
	n.panes = map[string]string{"w1:p1": thread}
	n.mu.Unlock()

	origEnv := paneEnvOfPID
	t.Cleanup(func() { paneEnvOfPID = origEnv })
	pid := os.Getpid()
	// Simulate macOS restricted child binary (pid env unreadable) under codex ancestor (ppid) in herdr pane w1:p1.
	paneEnvOfPID = func(p int) map[string]string {
		if p == ppid {
			return map[string]string{herdrPaneEnv: "w1:p1"}
		}
		return nil
	}

	for _, req := range []map[string]any{
		{"kind": "cli.call", "name": "secret_store", "pane": "w1:p1", "codex_thread_id": thread, "args": map[string]any{}},
		{"kind": "cli.call", "name": "onepassword_vaults", "codex_thread_id": thread, "args": map[string]any{}},
		{"kind": "mcp.call", "name": "secret_store", "codex_thread_id": thread, "args": map[string]any{}},
		{"kind": "mcp.call", "name": "onepassword_search", "args": map[string]any{}},
	} {
		res := serveOneSockCall(t, n, req)
		if res.IsError {
			t.Fatalf("managed Codex %v failed: %+v", req, res)
		}
	}
	// Verify peerPID error path still refuses cleanly.
	if id, asst := n.a2aCaller(context.Background(), nil, sockRequest{Name: "secret_store", CodexThreadID: thread}, ""); id != "" || asst {
		t.Fatalf("nil conn returned (%q, %v), want empty", id, asst)
	}
	// Verify errNoPeer parent failure does not crash or leak.
	if got := n.a2aAgentCallerOf(pid, func(int) (int, error) { return 0, errors.New("no parent") }, sockRequest{Name: "secret_store", CodexThreadID: thread}, ""); got != "" {
		t.Fatalf("parentless unverified Codex returned %q, want empty", got)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 4 {
		t.Fatalf("hub saw %d calls, want 4: %+v", len(seen), seen)
	}
	for i, call := range seen {
		if call["session_id"] != thread || call["assistant"] != false {
			t.Fatalf("hub call %d = %+v, want session_id=%s assistant=false", i, call, thread)
		}
	}
}

func TestA2AAgentCallerEmptyEnvPanePIDFallbackAndBoundaries(t *testing.T) {
	n, _ := runtimeNode(t)
	const (
		threadLegacy = "01a22c63-5555-7555-8555-555555555555"
		threadCustom = "01a22c63-6666-7666-8666-666666666666"
		threadByPID  = "01a22c63-7777-7777-8777-777777777777"
		threadHost   = "01a22c63-8888-7888-8888-888888888888"
		paneAgentID  = "sess-pane-agent"
		asstID       = "sess-asst"
		legacyHome   = "/home/user/.codex"
		customHome   = "/home/user/.codex-managed"
	)
	n.codices = newCodexRegistry()
	n.codices.config.LegacyHome = legacyHome
	n.codices.config.Homes = []string{legacyHome, customHome}
	pubCustom := codexSourceID(customHome, threadCustom, legacyHome)
	n.codices.threads[threadLegacy] = codexSource{home: legacyHome, thread: threadLegacy}
	n.codices.threads[pubCustom] = codexSource{home: customHome, thread: threadCustom}
	n.codices.threads[threadByPID] = codexSource{home: legacyHome, thread: threadByPID}
	n.codices.threads[threadHost] = codexSource{home: legacyHome, thread: threadHost}
	n.codices.byPanePID = map[string]int{"w3:p3": 3300}
	n.codices.byPanePIDStart = map[string]string{"w3:p3": "mark-3300"}

	h, _ := methodHerdr(t, func(method string, params map[string]any) any {
		pane, _ := params["pane_id"].(string)
		switch pane {
		case "w4:p4":
			return map[string]any{"process_info": map[string]any{"foreground_processes": []any{
				map[string]any{"pid": 3400, "name": "codex", "argv0": "codex"},
			}}}
		case "w5:p5":
			return map[string]any{"process_info": map[string]any{"foreground_processes": []any{
				map[string]any{"pid": 3500, "name": "agent", "argv0": "agent"},
			}}}
		default:
			return map[string]any{"process_info": map[string]any{"foreground_processes": []any{}}}
		}
	})
	n.hosts = herdrHosts(h)

	n.mu.Lock()
	n.panes = map[string]string{
		"w1:p1": threadLegacy,
		"w2:p2": pubCustom,
		"w3:p3": threadByPID,
		"w4:p4": threadHost,
		"w5:p5": paneAgentID,
		"w8:p8": asstID,
		"w9:p9": "another-agent",
	}
	n.agents = map[string]host.Agent{
		threadLegacy:    {PaneID: "w1:p1", Agent: "codex", ForegroundPID: 3100},
		"another-agent": {PaneID: "w9:p9", Agent: "claude", ForegroundPID: 3900},
		asstID:          {PaneID: "w8:p8", Agent: "codex", ForegroundPID: 3800},
	}
	n.codexPanePIDs = map[string]codexPanePID{
		"w2:p2": {pid: 3200, start: "mark-3200", checked: time.Now()},
	}
	n.processes.Register(asstID, "", &assistantProc{})
	n.mu.Unlock()

	origLineage := nodeLineage
	t.Cleanup(func() { nodeLineage = origLineage })
	nodeLineage = func() []int { return nil }

	origEnv := paneEnvOfPID
	t.Cleanup(func() { paneEnvOfPID = origEnv })
	// Simulate macOS where SIP shells and Hardened Runtime binaries yield empty env for every PID in line.
	paneEnvOfPID = func(int) map[string]string { return nil }

	marks := map[int]string{
		3200: "mark-3200",
		3300: "mark-3300",
	}
	origStart := procStartMarkOf
	t.Cleanup(func() { procStartMarkOf = origStart })
	procStartMarkOf = func(pid int) string { return marks[pid] }

	parents := map[int]int{
		3101: 3100, 3102: 3101, // w1:p1 (agents.ForegroundPID)
		3201: 3200, 3202: 3201, // w2:p2 (codexPanePIDs)
		3301: 3300, 3302: 3301, // w3:p3 (codices.byPanePID)
		3401: 3400, 3402: 3401, // w4:p4 (live host PaneProcesses)
		3501: 3500, 3502: 3501, // w5:p5 (non-Codex live host PaneProcesses)
		3801: 3800, // w8:p8 (assistant session)
		3901: 3900, // w9:p9 (unrelated pane)
		9001: 9000, // external process outside every pane
	}
	parent := func(pid int) (int, error) { return parents[pid], nil }

	// 1. Live ForegroundPID verifies Codex pane both with req.Pane and stripped req.Pane.
	if got := n.a2aAgentCallerOf(3102, parent, sockRequest{Kind: "cli.call", Name: "secret_store", Pane: "w1:p1", CodexThreadID: threadLegacy}, ""); got != threadLegacy {
		t.Fatalf("empty-env ForegroundPID with req.Pane = %q, want %q", got, threadLegacy)
	}
	if got := n.a2aAgentCallerOf(3102, parent, sockRequest{Kind: "cli.call", Name: "secret_store", CodexThreadID: threadLegacy}, ""); got != threadLegacy {
		t.Fatalf("empty-env ForegroundPID stripped req.Pane = %q, want %q", got, threadLegacy)
	}

	// 2. Start-mark-verified codexPanePIDs verifies custom-home Codex, and fails closed on PID reuse.
	if got := n.a2aAgentCallerOf(3202, parent, sockRequest{Kind: "cli.call", Name: "secret_store", Pane: "w2:p2", CodexThreadID: threadCustom}, ""); got != pubCustom {
		t.Fatalf("empty-env codexPanePIDs = %q, want %q", got, pubCustom)
	}
	marks[3200] = "reused-mark"
	if got := n.a2aAgentCallerOf(3202, parent, sockRequest{Kind: "cli.call", Name: "secret_store", Pane: "w2:p2", CodexThreadID: threadCustom}, ""); got != "" {
		t.Fatalf("reused PID in codexPanePIDs accepted as %q, want empty", got)
	}
	marks[3200] = "mark-3200"

	// 3. Start-mark-verified codices.byPanePID verifies Codex, and fails closed on PID reuse.
	if got := n.a2aAgentCallerOf(3302, parent, sockRequest{Kind: "cli.call", Name: "secret_store", CodexThreadID: threadByPID}, ""); got != threadByPID {
		t.Fatalf("empty-env codices.byPanePID = %q, want %q", got, threadByPID)
	}
	marks[3300] = "reused-mark"
	if got := n.a2aAgentCallerOf(3302, parent, sockRequest{Kind: "cli.call", Name: "secret_store", CodexThreadID: threadByPID}, ""); got != "" {
		t.Fatalf("reused PID in codices.byPanePID accepted as %q, want empty", got)
	}

	// 4. Live terminal host PaneProcesses verifies Codex and non-Codex panes when in-memory PIDs are absent.
	if got := n.a2aAgentCallerOf(3402, parent, sockRequest{Kind: "cli.call", Name: "secret_store", Pane: "w4:p4", CodexThreadID: threadHost}, ""); got != threadHost {
		t.Fatalf("empty-env host PaneProcesses Codex = %q, want %q", got, threadHost)
	}
	if got := n.a2aAgentCallerOf(3502, parent, sockRequest{Kind: "cli.call", Name: "secret_store", Pane: "w5:p5"}, ""); got != paneAgentID {
		t.Fatalf("empty-env host PaneProcesses Agent = %q, want %q", got, paneAgentID)
	}

	// 5. Negative security boundaries.
	if got := n.a2aAgentCallerOf(9001, parent, sockRequest{Kind: "cli.call", Name: "secret_store", Pane: "w1:p1", CodexThreadID: threadLegacy}, ""); got != "" {
		t.Fatalf("external caller spoofed ForegroundPID pane as %q", got)
	}
	if got := n.a2aAgentCallerOf(9001, parent, sockRequest{Kind: "cli.call", Name: "secret_store", Pane: "w4:p4", CodexThreadID: threadHost}, ""); got != "" {
		t.Fatalf("external caller spoofed host PaneProcesses pane as %q", got)
	}
	if got := n.a2aAgentCallerOf(3202, parent, sockRequest{Kind: "cli.call", Name: "secret_store", Pane: "w1:p1", CodexThreadID: threadLegacy}, ""); got != "" {
		t.Fatalf("sibling pane spoofed w1:p1 as %q", got)
	}
	if got := n.a2aAgentCallerOf(3901, parent, sockRequest{Kind: "cli.call", Name: "secret_store", Pane: "w9:p9", CodexThreadID: threadLegacy}, ""); got != "" {
		t.Fatalf("unrelated pane w9:p9 verified for Codex thread as %q", got)
	}
	if got := n.a2aAgentCallerOf(3801, parent, sockRequest{Kind: "cli.call", Name: "secret_store", Pane: "w8:p8", CodexThreadID: asstID}, ""); got != "" {
		t.Fatalf("assistant pane accepted by a2aAgentCallerOf as %q", got)
	}
}

func TestServeSockEmptyEnvCodexOverUnixSocket(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no local peer process lookup")
	}
	ppid := os.Getppid()
	if ppid <= 1 {
		t.Skip("parent pid unavailable")
	}
	n, hub := runtimeNode(t)
	var (
		mu   sync.Mutex
		seen []map[string]any
	)
	hub.mu.Lock()
	hub.answer = func(method string, raw json.RawMessage) (any, error, bool) {
		if method != "mcp.call" {
			return nil, nil, false
		}
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		seen = append(seen, p)
		mu.Unlock()
		return proto.TextResult("ok", false), nil, true
	}
	hub.mu.Unlock()

	const thread = "01a22c63-bbbb-7bbb-8bbb-bbbbbbbbbbbb"
	n.codices = newCodexRegistry()
	n.codices.config.LegacyHome = "/home/user/.codex"
	n.codices.threads[thread] = codexSource{home: "/home/user/.codex", thread: thread}
	h, _ := methodHerdr(t, func(method string, params map[string]any) any {
		if params["pane_id"] == "w1:p1" {
			return map[string]any{"process_info": map[string]any{"foreground_processes": []any{
				map[string]any{"pid": ppid, "name": "codex", "argv0": "codex"},
			}}}
		}
		return map[string]any{"process_info": map[string]any{"foreground_processes": []any{}}}
	})
	n.hosts = herdrHosts(h)
	n.mu.Lock()
	n.panes = map[string]string{"w1:p1": thread}
	n.mu.Unlock()

	origLineage := nodeLineage
	t.Cleanup(func() { nodeLineage = origLineage })
	nodeLineage = func() []int { return nil }

	origEnv := paneEnvOfPID
	t.Cleanup(func() { paneEnvOfPID = origEnv })
	// Every process in lineage returns empty env (macOS SIP shell + Hardened Runtime codex/personad).
	paneEnvOfPID = func(int) map[string]string { return nil }

	for _, req := range []map[string]any{
		{"kind": "cli.call", "name": "secret_store", "pane": "w1:p1", "codex_thread_id": thread, "args": map[string]any{}},
		{"kind": "cli.call", "name": "onepassword_vaults", "pane": "w1:p1", "codex_thread_id": thread, "args": map[string]any{}},
	} {
		res := serveOneSockCall(t, n, req)
		if res.IsError {
			t.Fatalf("empty-env Codex %v failed: %+v", req, res)
		}
	}
	// Unknown onepassword_* tool returns actionable tool list instead of assistant process-identity refusal.
	badTool := serveOneSockCall(t, n, map[string]any{
		"kind": "cli.call", "name": "onepassword_items", "pane": "w1:p1", "codex_thread_id": thread, "args": map[string]any{},
	})
	if !badTool.IsError || len(badTool.Content) == 0 || !strings.Contains(badTool.Content[0].Text, "onepassword_search") {
		t.Fatalf("unknown onepassword tool reply = %+v, want actionable tool guidance", badTool)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 2 {
		t.Fatalf("hub saw %d calls, want 2: %+v", len(seen), seen)
	}
	for i, call := range seen {
		if call["session_id"] != thread || call["assistant"] != false {
			t.Fatalf("hub call %d = %+v, want session_id=%s assistant=false", i, call, thread)
		}
	}
}
