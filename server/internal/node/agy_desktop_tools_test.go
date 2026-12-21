//go:build !node_shard || node_agy

package node

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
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
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestAgyDesktopCallerAuthorizationMatrix exercises Desktop caller verification, narrow allowlist enforcement,
// live-only ownership (no fallback to historical b.known), PID reuse rejection, two-tier fail-closed attribution
// (MCP _meta -> session.resolve_call, CLI env -> macOS empty-env session.resolve_call), Turn-1 session.verify,
// cross-conversation spoofing, and companion-offline actionable refusals.
func TestAgyDesktopCallerAuthorizationMatrix(t *testing.T) {
	n, _ := runtimeNode(t)
	n.sessionScope = nil
	n.home = t.TempDir()

	origEnv := paneEnvOfPID
	origHubPIDs := agyDesktopHubPIDsOf
	origIdentify := identifyHostPID
	origStillIs := hostPIDStillIs
	t.Cleanup(func() {
		paneEnvOfPID = origEnv
		agyDesktopHubPIDsOf = origHubPIDs
		identifyHostPID = origIdentify
		hostPIDStillIs = origStillIs
	})
	agyDesktopHubPIDsOf = func(string) []int { return nil }

	const (
		rawA     = "aaaa1111-1111-4111-8111-111111111111"
		rawB     = "bbbb2222-2222-4222-8222-222222222222"
		rawTurn1 = "cccc3333-3333-4333-8333-333333333333"
		langPID  = 5000
	)
	sessA := agyDesktopPrefix + rawA
	sessB := agyDesktopPrefix + rawB
	sessTurn1 := agyDesktopPrefix + rawTurn1

	hostAlive := true
	identifyHostPID = func(pid int) osproc.ProcIdentity {
		if pid == langPID {
			return osproc.ProcIdentity{Start: "linux:100"}
		}
		return osproc.ProcIdentity{}
	}
	hostPIDStillIs = func(id osproc.ProcIdentity, pid int) bool {
		return hostAlive && pid == langPID && id.Start == "linux:100"
	}

	// Build a fake Antigravity Desktop companion supporting caps.verify_session and caps.resolve_call.
	hello := map[string]any{
		"runtime":   agyDesktopRuntimeID,
		"agent":     agyDesktopRuntimeID,
		"name":      "Antigravity Desktop",
		"version":   "0.1.0",
		"host_pids": []int{langPID},
		"caps": map[string]any{
			"assistant":      false,
			"verify_session": true,
			"resolve_call":   true,
		},
	}
	rt, err := helloAt(t, n.runtimeHost.path, withInstance(hello, "desktop-matrix"))
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	activeInDesktop := map[string]bool{sessA: true, sessB: true, sessTurn1: true}
	resolveResult := struct {
		sessionID string
		matches   int
	}{}
	var lastResolveParams map[string]any
	pushDesktopRows := func(rows []proto.Session) {
		t.Helper()
		if err := rt.peer.Notify("runtime.sessions", map[string]any{"sessions": rows}); err != nil {
			t.Fatal(err)
		}
	}
	rt.peer.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		switch method {
		case "session.verify":
			var p struct {
				SessionID string `json:"session_id"`
			}
			_ = json.Unmarshal(params, &p)
			mu.Lock()
			ok := activeInDesktop[p.SessionID]
			mu.Unlock()
			if !ok {
				return map[string]any{"active": false}, nil
			}
			// Simulate Turn-1 push of runtime.sessions before answering session.verify.
			if p.SessionID == sessTurn1 {
				_ = rt.peer.Notify("runtime.sessions", map[string]any{
					"sessions": []proto.Session{
						{SessionID: sessA, Status: proto.StatusWorking},
						{SessionID: sessB, Status: proto.StatusIdle},
						{SessionID: sessTurn1, Status: proto.StatusWorking},
					},
				})
			}
			return map[string]any{"active": true, "session_id": p.SessionID}, nil
		case "session.resolve_call":
			var p map[string]any
			_ = json.Unmarshal(params, &p)
			mu.Lock()
			lastResolveParams = p
			res := resolveResult
			mu.Unlock()
			return map[string]any{"session_id": res.sessionID, "matches": res.matches}, nil
		}
		return nil, fmt.Errorf("unexpected %s", method)
	}

	pushDesktopRows([]proto.Session{
		{SessionID: sessA, Status: proto.StatusWorking},
		{SessionID: sessB, Status: proto.StatusIdle},
	})
	waitFor(t, "initial desktop sessions owned", func() bool {
		return n.runtimes.ownerOf(sessA) != nil && n.runtimes.ownerOf(sessB) != nil
	})

	envs := map[int]map[string]string{
		5200: {agyConversationEnv: rawA},
		5201: {agyConversationEnv: rawA},
		5300: {agyConversationEnv: rawA},
		5301: {agyConversationEnv: rawB},
		5400: {}, // empty env simulating macOS SIP /bin/zsh
		5401: {}, // empty env simulating macOS Hardened Runtime persona-node
	}
	paneEnvOfPID = func(pid int) map[string]string { return envs[pid] }

	// Lineages:
	// - directMCP: [5100, 5000] (runtimeIdx == 1)
	// - cliA: [5201, 5200, 5000] (runtimeIdx == 2, env rawA)
	// - cliSpoof: [5301, 5300, 5000] (outermost env rawA, inner forged rawB)
	// - cliEmptyEnv: [5401, 5400, 5000] (all empty env, macOS SIP/HR fallback)
	// - unrelated: [9001, 9000]
	directMCP := []int{5100, langPID}
	cliA := []int{5201, 5200, langPID}
	cliSpoof := []int{5301, 5300, langPID}
	cliEmptyEnv := []int{5401, 5400, langPID}
	unrelated := []int{9001, 9000}

	ctx := context.Background()

	// 1. Disallowed tools are unconditionally refused at node.
	for _, disallowed := range []string{"mail_send", "persona_settings", "dispatch_start", "a2a_send", "phone_notify", "phone_contacts", "secret_store"} {
		auth := n.authorizeDesktopCaller(ctx, directMCP, sockRequest{Name: disallowed, MCPConversationID: rawA}, "", "mcp")
		if !auth.isDesktop || auth.sessionID != "" || auth.reason != "tool_not_allowed" || !strings.Contains(auth.refusalMsg, "allowed tools: web_publish") {
			t.Fatalf("disallowed MCP tool %s: got %+v", disallowed, auth)
		}
		authCLI := n.authorizeDesktopCaller(ctx, cliA, sockRequest{Name: disallowed}, "", "cli")
		if !authCLI.isDesktop || authCLI.sessionID != "" || authCLI.reason != "tool_not_allowed" {
			t.Fatalf("disallowed CLI tool %s: got %+v", disallowed, authCLI)
		}
	}

	// 2. Direct MCP Tier 1 (_meta) allows web_publish and attributes sessA.
	auth := n.authorizeDesktopCaller(ctx, directMCP, sockRequest{Name: assistantwire.ArtifactToolName, MCPConversationID: rawA}, "", "mcp")
	if !auth.isDesktop || auth.sessionID != sessA || auth.tier != "mcp_meta" {
		t.Fatalf("MCP Tier 1 = %+v, want session %s tier mcp_meta", auth, sessA)
	}

	// 3. Direct MCP Turn-1 session not yet listed -> session.verify fetches & publishes it immediately.
	auth = n.authorizeDesktopCaller(ctx, directMCP, sockRequest{Name: assistantwire.ArtifactToolName, MCPConversationID: rawTurn1}, "", "mcp")
	if !auth.isDesktop || auth.sessionID != sessTurn1 {
		t.Fatalf("MCP Turn-1 verify = %+v, want session %s", auth, sessTurn1)
	}

	// 4. Direct MCP Tier 2 (_meta absent) -> session.resolve_call with canonical HTML-safe SHA-256 hash.
	argsHTML := json.RawMessage(`{"title":"Demo","html":"<h1>Hi & Bye</h1>"}`)
	mu.Lock()
	resolveResult = struct {
		sessionID string
		matches   int
	}{sessionID: sessB, matches: 1}
	mu.Unlock()
	auth = n.authorizeDesktopCaller(ctx, directMCP, sockRequest{Name: assistantwire.ArtifactToolName, Args: argsHTML}, "", "mcp")
	if !auth.isDesktop || auth.sessionID != sessB || auth.tier != "mcp_resolve_call" {
		t.Fatalf("MCP Tier 2 = %+v, want session %s tier mcp_resolve_call", auth, sessB)
	}
	mu.Lock()
	gotHash, _ := lastResolveParams["args_sha256"].(string)
	mu.Unlock()
	// Canonical order is {"html":"<h1>Hi & Bye</h1>","title":"Demo"} with unescaped <, >, &.
	wantHash := canonicalJSONSHA256(json.RawMessage(`{"html":"<h1>Hi & Bye</h1>","title":"Demo"}`))
	if gotHash == "" || gotHash != wantHash {
		t.Fatalf("resolve_call args_sha256 = %q, want canonical %q", gotHash, wantHash)
	}

	// 5. Ambiguous Tier 2 (2 concurrent matches) fails closed.
	mu.Lock()
	resolveResult = struct {
		sessionID string
		matches   int
	}{sessionID: "", matches: 2}
	mu.Unlock()
	auth = n.authorizeDesktopCaller(ctx, directMCP, sockRequest{Name: assistantwire.ArtifactToolName, Args: argsHTML}, "", "mcp")
	if !auth.isDesktop || auth.sessionID != "" || !strings.Contains(auth.refusalMsg, "uniquely identified") {
		t.Fatalf("ambiguous Tier 2 should fail closed: %+v", auth)
	}

	// 6. CLI Tier 1 (outermost env) allows web_publish and blocks cross-session spoofing.
	auth = n.authorizeDesktopCaller(ctx, cliA, sockRequest{Name: assistantwire.ArtifactToolName}, "", "cli")
	if !auth.isDesktop || auth.sessionID != sessA || auth.tier != "cli_env" {
		t.Fatalf("CLI Tier 1 = %+v, want %s", auth, sessA)
	}
	// Spoofing claim sessB from inside sessA shell is refused.
	auth = n.authorizeDesktopCaller(ctx, cliSpoof, sockRequest{Name: assistantwire.ArtifactToolName}, sessB, "cli")
	if !auth.isDesktop || auth.sessionID != "" || auth.reason != "cross_session_spoof" {
		t.Fatalf("cross-session spoof should be refused: %+v", auth)
	}
	// Grandchild shell attempting to pass MCPConversationID is refused.
	auth = n.authorizeDesktopCaller(ctx, cliEmptyEnv, sockRequest{Name: assistantwire.ArtifactToolName, MCPConversationID: rawB}, "", "cli")
	if !auth.isDesktop || auth.sessionID != "" {
		t.Fatalf("grandchild shell MCPConversationID spoof should be refused: %+v", auth)
	}

	// 7. CLI Tier 2 (all empty env on macOS SIP/HR) uses session.resolve_call (kind=cli).
	mu.Lock()
	resolveResult = struct {
		sessionID string
		matches   int
	}{sessionID: sessA, matches: 1}
	mu.Unlock()
	auth = n.authorizeDesktopCaller(ctx, cliEmptyEnv, sockRequest{Name: assistantwire.ArtifactToolName}, "", "cli")
	if !auth.isDesktop || auth.sessionID != sessA || auth.tier != "cli_resolve_call" {
		t.Fatalf("CLI Tier 2 empty-env = %+v, want %s tier cli_resolve_call", auth, sessA)
	}

	// 8. Unrelated process is not recognized as Desktop.
	if auth := n.authorizeDesktopCaller(ctx, unrelated, sockRequest{Name: assistantwire.ArtifactToolName, MCPConversationID: rawA}, "", "mcp"); auth.isDesktop || auth.sessionID != "" {
		t.Fatalf("unrelated process should not be desktop: %+v", auth)
	}

	// 9. Ended / archived / offline session is refused immediately (ownsLive ignores stale b.known).
	pushDesktopRows([]proto.Session{
		{SessionID: sessA, Status: proto.StatusOffline},
		{SessionID: sessB, Status: proto.StatusIdle, Archived: true},
	})
	waitFor(t, "sessions marked offline/archived", func() bool {
		return !n.runtimes.ownsLive(n.runtimes.ownerOf(sessA), sessA) && !n.runtimes.ownsLive(n.runtimes.ownerOf(sessB), sessB)
	})
	if auth := n.authorizeDesktopCaller(ctx, cliA, sockRequest{Name: assistantwire.ArtifactToolName}, "", "cli"); auth.sessionID != "" {
		t.Fatalf("offline session should be refused: %+v", auth)
	}
	if auth := n.authorizeDesktopCaller(ctx, directMCP, sockRequest{Name: assistantwire.ArtifactToolName, MCPConversationID: rawB}, "", "mcp"); auth.sessionID != "" {
		t.Fatalf("archived session should be refused: %+v", auth)
	}
	// Restore sessA live, then verify session.verify returning active:false revokes immediately.
	pushDesktopRows([]proto.Session{{SessionID: sessA, Status: proto.StatusWorking}})
	waitFor(t, "sessA live again", func() bool {
		return n.runtimes.ownsLive(n.runtimes.ownerOf(sessA), sessA)
	})
	mu.Lock()
	activeInDesktop[sessA] = false
	mu.Unlock()
	if auth := n.authorizeDesktopCaller(ctx, directMCP, sockRequest{Name: assistantwire.ArtifactToolName, MCPConversationID: rawA}, "", "mcp"); auth.sessionID != "" {
		t.Fatalf("session.verify active:false should refuse immediately: %+v", auth)
	}
	mu.Lock()
	activeInDesktop[sessA] = true
	mu.Unlock()

	// 10. PID reuse (ProcIdentity mismatch after original language_server exited) is refused immediately.
	hostAlive = false
	if auth := n.authorizeDesktopCaller(ctx, directMCP, sockRequest{Name: assistantwire.ArtifactToolName, MCPConversationID: rawA}, "", "mcp"); auth.isDesktop || auth.sessionID != "" {
		t.Fatalf("recycled host PID should not match: %+v", auth)
	}
	hostAlive = true

	// 11. Runtime disconnects while hub_<port>.json still detects Desktop -> actionable companion-offline refusal.
	_ = rt.conn.Close()
	waitFor(t, "desktop runtime disconnected", func() bool {
		return !n.runtimes.connected(agyDesktopRuntimeID)
	})
	agyDesktopHubPIDsOf = func(string) []int { return []int{langPID} }
	auth = n.authorizeDesktopCaller(ctx, directMCP, sockRequest{Name: assistantwire.ArtifactToolName, MCPConversationID: rawA}, "", "mcp")
	if !auth.isDesktop || auth.sessionID != "" || auth.reason != "companion_offline" || !strings.Contains(auth.refusalMsg, "companion is not connected") {
		t.Fatalf("companion offline refusal = %+v", auth)
	}
}

// desktopE2EPeerCommand launches a real OS subprocess hierarchy under this test binary:
//   - role "desktop-host": acts as Antigravity Desktop's language_server (reports its PID on control sock),
//     spawns direct child "mcp-child" (runtimeIdx == 1) and shell->child "cli-shell" -> "cli-child" (runtimeIdx == 2)
//   - role "unrelated": arbitrary local process outside Desktop's tree
func desktopE2EPeerCommand(ctrlSock, nodeSock, role, convEnv string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], "-test.run=^TestAgyDesktopE2EHelperProcess$", "--", ctrlSock, nodeSock, role)
	cmd.Env = append(os.Environ(), "PERSONA_E2E_DESKTOP_HELPER=1")
	if convEnv != "" {
		cmd.Env = append(cmd.Env, agyConversationEnv+"="+convEnv)
	}
	cmd.Stderr = os.Stderr
	return cmd
}

func TestAgyDesktopE2EHelperProcess(t *testing.T) {
	if os.Getenv("PERSONA_E2E_DESKTOP_HELPER") != "1" || len(os.Args) < 5 || os.Args[len(os.Args)-4] != "--" {
		return
	}
	ctrlSock, nodeSock, role := os.Args[len(os.Args)-3], os.Args[len(os.Args)-2], os.Args[len(os.Args)-1]
	convEnv := os.Getenv(agyConversationEnv)

	var children []*exec.Cmd
	spawnChild := func(childRole, childEnv string) {
		cmd := desktopE2EPeerCommand(ctrlSock, nodeSock, childRole, childEnv)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		children = append(children, cmd)
	}
	defer func() {
		for _, c := range children {
			_ = c.Wait()
		}
	}()

	switch role {
	case "desktop-host":
		spawnChild("mcp-child", "")
		spawnChild("cli-shell", convEnv)
	case "cli-shell":
		spawnChild("cli-child", convEnv)
	}

	ctrl, err := net.Dial("unix", ctrlSock)
	if err != nil {
		t.Fatal(err)
	}
	defer ctrl.Close()
	if _, err := fmt.Fprintf(ctrl, "%s %d\n", role, os.Getpid()); err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(ctrl)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		reqLine := strings.TrimSpace(sc.Text())
		if reqLine == "" || reqLine == "QUIT" {
			break
		}
		// Forward one JSON request line to the real node.sock and echo the reply back to the test controller.
		nc, err := net.Dial("unix", nodeSock)
		if err != nil {
			_, _ = fmt.Fprintf(ctrl, `{"transport_error":%q}`+"\n", err.Error())
			continue
		}
		_, _ = nc.Write(append([]byte(reqLine), '\n'))
		reply, rerr := bufio.NewReader(nc).ReadBytes('\n')
		_ = nc.Close()
		if rerr != nil {
			_, _ = fmt.Fprintf(ctrl, `{"transport_error":%q}`+"\n", rerr.Error())
			continue
		}
		_, _ = ctrl.Write(reply)
	}
}

// TestAgyDesktopWebPublishEndToEnd verifies the full stack over real Unix sockets (node.sock + runtime.sock)
// with real kernel SO_PEERCRED / /proc process lineage, a fake hub handling web_publish drafts, and a fake
// Antigravity Desktop companion:
//   - Works automatically with zero manual owner binding
//   - Desktop MCP & CLI calls to web_publish create a pending draft attributed to agent_session (desktop-agy-<uuid>)
//   - Desktop mcp.tools exposes only web_publish (no folding); non-Desktop mcp_scope=desktop gets []
//   - Disallowed tools and arbitrary local processes are refused at node (never reaching hub)
//   - After the conversation ends or the Desktop runtime disconnects, calls fail immediately.
func TestAgyDesktopWebPublishEndToEnd(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("local peer process verification requires Linux or macOS")
	}

	n, hub := runtimeNode(t)
	n.sessionScope = nil
	n.home = t.TempDir()

	// Real node.sock listener in a short temp directory (macOS 104-byte unix socket path limit).
	sockDir, err := os.MkdirTemp("", "agydesk")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	nodeSock := filepath.Join(sockDir, "n.sock")
	ctrlSock := filepath.Join(sockDir, "c.sock")

	nodeLn, err := net.ListenUnix("unix", &net.UnixAddr{Name: nodeSock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = nodeLn.Close() })
	go func() {
		for {
			c, err := nodeLn.Accept()
			if err != nil {
				return
			}
			go n.serveSock(t.Context(), c)
		}
	}()

	ctrlLn, err := net.ListenUnix("unix", &net.UnixAddr{Name: ctrlSock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ctrlLn.Close() })

	// Fake hub recording every mcp.tools and mcp.call forwarded by node, simulating single-owner web_publish drafting.
	type draftRecord struct {
		DraftID    string
		SourceKind string
		SessionID  string
		Assistant  bool
		Title      string
	}
	var hubMu sync.Mutex
	var hubToolQueries []assistantwire.MCPToolsQuery
	var hubCalls []map[string]any
	var drafts []draftRecord
	hub.answer = func(method string, params json.RawMessage) (any, error, bool) {
		switch method {
		case assistantwire.NodeMCPTools:
			var q assistantwire.MCPToolsQuery
			_ = json.Unmarshal(params, &q)
			hubMu.Lock()
			hubToolQueries = append(hubToolQueries, q)
			hubMu.Unlock()
			// Return extra tools + folding=true to verify node independently strips non-allowlisted tools and folding.
			return assistantwire.MCPToolsReply{
				Tools: []proto.Tool{
					{Name: assistantwire.ArtifactToolName, Description: "Publish web page", DeferLoading: true},
					{Name: "mail_send", Description: "Send email"},
					{Name: "phone_notify", Description: "Push notification"},
				},
				Folding:  true,
				Revision: "rev-desktop-1",
			}, nil, true
		case "mcp.call":
			var call map[string]any
			_ = json.Unmarshal(params, &call)
			hubMu.Lock()
			hubCalls = append(hubCalls, call)
			hubMu.Unlock()
			name, _ := call["name"].(string)
			sid, _ := call["session_id"].(string)
			asst, _ := call["assistant"].(bool)
			if name == assistantwire.ArtifactToolName {
				var args struct {
					Title string `json:"title"`
				}
				if rawArgs, err := json.Marshal(call["args"]); err == nil {
					_ = json.Unmarshal(rawArgs, &args)
				}
				hubMu.Lock()
				rec := draftRecord{
					DraftID:    fmt.Sprintf("draft-%d", len(drafts)+1),
					SourceKind: string(assistantwire.ArtifactSourceAgentSession),
					SessionID:  sid,
					Assistant:  asst,
					Title:      args.Title,
				}
				drafts = append(drafts, rec)
				hubMu.Unlock()
				payload, _ := json.Marshal(map[string]any{
					"status":      "pending_confirmation",
					"draft_id":    rec.DraftID,
					"source_kind": rec.SourceKind,
					"session_id":  rec.SessionID,
				})
				return proto.TextResult(string(payload), false), nil, true
			}
			return proto.TextResult("unexpected hub call: "+name, true), nil, true
		}
		return nil, nil, false
	}

	const rawConv = "11111111-2222-4333-8444-555555555555"
	sessID := agyDesktopPrefix + rawConv

	// Spawn real OS process trees: desktop-host -> {mcp-child, cli-shell -> cli-child}, plus unrelated process.
	hostCmd := desktopE2EPeerCommand(ctrlSock, nodeSock, "desktop-host", rawConv)
	if err := hostCmd.Start(); err != nil {
		t.Fatal(err)
	}
	unrelCmd := desktopE2EPeerCommand(ctrlSock, nodeSock, "unrelated", rawConv)
	if err := unrelCmd.Start(); err != nil {
		t.Fatal(err)
	}

	type helperConn struct {
		conn net.Conn
		r    *bufio.Reader
		pid  int
	}
	helpers := map[string]*helperConn{}
	if err := ctrlLn.SetDeadline(time.Now().Add(15 * time.Second)); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		c, err := ctrlLn.AcceptUnix()
		if err != nil {
			t.Fatal(err)
		}
		r := bufio.NewReader(c)
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		var role string
		var pid int
		if _, err := fmt.Sscanf(strings.TrimSpace(line), "%s %d", &role, &pid); err != nil {
			t.Fatalf("bad helper hello %q: %v", line, err)
		}
		helpers[role] = &helperConn{conn: c, r: r, pid: pid}
	}
	t.Cleanup(func() {
		for _, h := range helpers {
			_, _ = io.WriteString(h.conn, "QUIT\n")
			_ = h.conn.Close()
		}
		_ = hostCmd.Wait()
		_ = unrelCmd.Wait()
	})

	askAs := func(role string, req map[string]any) []byte {
		t.Helper()
		h := helpers[role]
		if h == nil {
			t.Fatalf("missing helper %q", role)
		}
		b, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, err := h.conn.Write(append(b, '\n')); err != nil {
			t.Fatal(err)
		}
		reply, err := h.r.ReadBytes('\n')
		if err != nil {
			t.Fatalf("read reply for %s: %v", role, err)
		}
		return reply
	}

	// Connect fake Antigravity Desktop companion reporting the real desktop-host PID (no manual owner binding).
	rt, err := helloAt(t, n.runtimeHost.path, withInstance(map[string]any{
		"runtime":   agyDesktopRuntimeID,
		"agent":     agyDesktopRuntimeID,
		"name":      "Antigravity Desktop",
		"version":   "0.1.0",
		"host_pids": []int{helpers["desktop-host"].pid},
		"caps":      map[string]any{"assistant": false},
	}, "desktop-e2e"))
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.peer.Notify("runtime.sessions", map[string]any{
		"sessions": []proto.Session{{SessionID: sessID, Title: "My Desktop Chat", Status: proto.StatusWorking}},
	}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "desktop session live in node", func() bool {
		return n.runtimes.ownsLive(n.runtimes.ownerOf(sessID), sessID)
	})

	// 1. Desktop MCP tools/list exposes ONLY web_publish (unfolded, eager), even if caller sends assistant=true.
	toolsRaw := askAs("mcp-child", map[string]any{
		"kind":      "mcp.tools",
		"mcp_scope": nodeclient.MCPScopeDesktop,
		"assistant": true,
	})
	var toolsReply assistantwire.MCPLocalToolsReply
	if err := json.Unmarshal(toolsRaw, &toolsReply); err != nil {
		t.Fatalf("unmarshal mcp.tools: %v (%s)", err, toolsRaw)
	}
	if toolsReply.Folding || len(toolsReply.Tools) != 1 || toolsReply.Tools[0].Name != assistantwire.ArtifactToolName || toolsReply.Tools[0].DeferLoading {
		t.Fatalf("desktop mcp.tools = %+v, want only eager web_publish with folding=false", toolsReply)
	}
	hubMu.Lock()
	if len(hubToolQueries) == 0 || hubToolQueries[len(hubToolQueries)-1].ToolSet != assistantwire.ToolSetDesktop || hubToolQueries[len(hubToolQueries)-1].Assistant {
		t.Fatalf("unexpected hub mcp.tools query: %+v", hubToolQueries)
	}
	hubMu.Unlock()

	// 2. Non-Desktop caller running a desktop-scoped MCP server (e.g. agy CLI/ACP) receives tools: [].
	unrelToolsRaw := askAs("unrelated", map[string]any{
		"kind":      "mcp.tools",
		"mcp_scope": nodeclient.MCPScopeDesktop,
	})
	var unrelTools assistantwire.MCPLocalToolsReply
	if err := json.Unmarshal(unrelToolsRaw, &unrelTools); err != nil {
		t.Fatal(err)
	}
	if len(unrelTools.Tools) != 0 {
		t.Fatalf("non-Desktop mcp_scope=desktop tools = %+v, want empty", unrelTools.Tools)
	}

	// 3. Desktop MCP child calls web_publish -> creates pending draft with source_kind=agent_session, session=desktop-agy-<uuid>.
	mcpReplyRaw := askAs("mcp-child", map[string]any{
		"kind":                "mcp.call",
		"name":                assistantwire.ArtifactToolName,
		"args":                map[string]any{"title": "Launch Notes", "html": "<h1>Hello</h1>"},
		"mcp_conversation_id": rawConv,
		"mcp_scope":           nodeclient.MCPScopeDesktop,
	})
	var mcpRes proto.ToolResult
	if err := json.Unmarshal(mcpReplyRaw, &mcpRes); err != nil {
		t.Fatal(err)
	}
	if mcpRes.IsError || len(mcpRes.Content) == 0 || !strings.Contains(mcpRes.Content[0].Text, "pending_confirmation") {
		t.Fatalf("Desktop MCP web_publish failed: %+v", mcpRes)
	}

	// 4. Desktop CLI descendant (language_server -> shell -> cli-child with ANTIGRAVITY_CONVERSATION_ID) also works.
	cliReplyRaw := askAs("cli-child", map[string]any{
		"kind": "cli.call",
		"name": assistantwire.ArtifactToolName,
		"args": map[string]any{"title": "CLI Draft", "html": "<p>From CLI</p>"},
	})
	var cliRes proto.ToolResult
	if err := json.Unmarshal(cliReplyRaw, &cliRes); err != nil {
		t.Fatal(err)
	}
	if cliRes.IsError || len(cliRes.Content) == 0 || !strings.Contains(cliRes.Content[0].Text, "pending_confirmation") {
		t.Fatalf("Desktop CLI web_publish failed: %+v", cliRes)
	}

	hubMu.Lock()
	if len(drafts) != 2 {
		t.Fatalf("drafts count = %d, want 2: %+v", len(drafts), drafts)
	}
	for i, d := range drafts {
		if d.SourceKind != string(assistantwire.ArtifactSourceAgentSession) || d.SessionID != sessID || d.Assistant {
			t.Fatalf("draft[%d] = %+v, want source_kind=agent_session session=%s assistant=false", i, d, sessID)
		}
	}
	callsBeforeRefusals := len(hubCalls)
	hubMu.Unlock()

	// 5. Disallowed tools from Desktop (both MCP and CLI) are refused at node without hitting hub.
	for _, disallowed := range []string{"mail_send", "persona_settings", "dispatch_start", "a2a_send", "phone_notify"} {
		for _, tc := range []struct {
			role string
			req  map[string]any
		}{
			{"mcp-child", map[string]any{"kind": "mcp.call", "name": disallowed, "args": map[string]any{}, "mcp_conversation_id": rawConv, "mcp_scope": nodeclient.MCPScopeDesktop}},
			{"cli-child", map[string]any{"kind": "cli.call", "name": disallowed, "args": map[string]any{}}},
		} {
			var res proto.ToolResult
			if err := json.Unmarshal(askAs(tc.role, tc.req), &res); err != nil {
				t.Fatal(err)
			}
			if !res.IsError || len(res.Content) == 0 || !strings.Contains(res.Content[0].Text, "not available in Antigravity Desktop") {
				t.Fatalf("%s disallowed %s: got %+v", tc.role, disallowed, res)
			}
		}
	}

	// 6. Arbitrary local process (even carrying ANTIGRAVITY_CONVERSATION_ID and forging session_id / _meta) is refused.
	for _, req := range []map[string]any{
		{"kind": "cli.call", "name": assistantwire.ArtifactToolName, "args": map[string]any{"title": "Spoof"}, "session_id": sessID},
		{"kind": "mcp.call", "name": assistantwire.ArtifactToolName, "args": map[string]any{"title": "Spoof"}, "session_id": sessID, "mcp_conversation_id": rawConv, "mcp_scope": nodeclient.MCPScopeDesktop},
	} {
		var res proto.ToolResult
		if err := json.Unmarshal(askAs("unrelated", req), &res); err != nil {
			t.Fatal(err)
		}
		if !res.IsError || len(res.Content) == 0 || !strings.Contains(res.Content[0].Text, "Antigravity Desktop") {
			t.Fatalf("unrelated process call %v should be refused with actionable message: %+v", req["kind"], res)
		}
	}

	hubMu.Lock()
	if len(hubCalls) != callsBeforeRefusals {
		t.Fatalf("refused calls reached hub: got %d calls, want %d", len(hubCalls), callsBeforeRefusals)
	}
	hubMu.Unlock()

	// 7. After the Desktop conversation ends (dropped from runtime.sessions), both MCP and CLI calls fail immediately.
	if err := rt.peer.Notify("runtime.sessions", map[string]any{"sessions": []proto.Session{}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "desktop session ended", func() bool {
		return n.runtimes.ownerOf(sessID) == nil
	})
	for _, tc := range []struct {
		role string
		req  map[string]any
	}{
		{"mcp-child", map[string]any{"kind": "mcp.call", "name": assistantwire.ArtifactToolName, "args": map[string]any{"title": "After End"}, "mcp_conversation_id": rawConv, "mcp_scope": nodeclient.MCPScopeDesktop}},
		{"cli-child", map[string]any{"kind": "cli.call", "name": assistantwire.ArtifactToolName, "args": map[string]any{"title": "After End"}}},
	} {
		var res proto.ToolResult
		if err := json.Unmarshal(askAs(tc.role, tc.req), &res); err != nil {
			t.Fatal(err)
		}
		if !res.IsError || len(res.Content) == 0 || !strings.Contains(res.Content[0].Text, "no longer active") {
			t.Fatalf("call after conversation end (%s) should fail: %+v", tc.role, res)
		}
	}

	// Restore session live, verify it works again, then disconnect runtime and confirm calls fail immediately.
	if err := rt.peer.Notify("runtime.sessions", map[string]any{
		"sessions": []proto.Session{{SessionID: sessID, Title: "My Desktop Chat", Status: proto.StatusWorking}},
	}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "desktop session restored", func() bool {
		return n.runtimes.ownsLive(n.runtimes.ownerOf(sessID), sessID)
	})
	var restoredRes proto.ToolResult
	if err := json.Unmarshal(askAs("mcp-child", map[string]any{
		"kind":                "mcp.call",
		"name":                assistantwire.ArtifactToolName,
		"args":                map[string]any{"title": "Restored"},
		"mcp_conversation_id": rawConv,
		"mcp_scope":           nodeclient.MCPScopeDesktop,
	}), &restoredRes); err != nil || restoredRes.IsError {
		t.Fatalf("restored session publish failed: %+v (err=%v)", restoredRes, err)
	}

	// 8. After Desktop companion disconnects, calls fail immediately.
	_ = rt.conn.Close()
	waitFor(t, "desktop runtime disconnected", func() bool {
		return !n.runtimes.connected(agyDesktopRuntimeID)
	})
	for _, tc := range []struct {
		role string
		req  map[string]any
	}{
		{"mcp-child", map[string]any{"kind": "mcp.call", "name": assistantwire.ArtifactToolName, "args": map[string]any{"title": "After Disconnect"}, "mcp_conversation_id": rawConv, "mcp_scope": nodeclient.MCPScopeDesktop}},
		{"cli-child", map[string]any{"kind": "cli.call", "name": assistantwire.ArtifactToolName, "args": map[string]any{"title": "After Disconnect"}}},
	} {
		var res proto.ToolResult
		if err := json.Unmarshal(askAs(tc.role, tc.req), &res); err != nil {
			t.Fatal(err)
		}
		if !res.IsError {
			t.Fatalf("call after runtime disconnect (%s) must fail: %+v", tc.role, res)
		}
	}

	// Ensure hub never received any of the ended/disconnected calls.
	hubMu.Lock()
	if len(drafts) != 3 {
		t.Fatalf("final drafts count = %d, want 3 (2 initial + 1 restored): %+v", len(drafts), drafts)
	}
	hubMu.Unlock()
	_ = slices.Clone(drafts)
}
