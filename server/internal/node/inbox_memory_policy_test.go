//go:build !node_shard || node_session

package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Inbox AI-twin conversations on Claude Code must never receive autoMemoryDirectory, must disable Claude Code auto
// memory via CLAUDE_CODE_DISABLE_AUTO_MEMORY=1, and must synchronously deny any PermissionRequest write targeting the
// shared memory directory without popping an approval card. Ordinary conversations keep their existing auto-memory
// directory and environment unchanged.
func TestInboxClaudeDisablesAutoMemoryAndOrdinaryKeepsIt(t *testing.T) {
	n := newOneMemoryNode(t)
	writeNote(t, n.shared, "owner-pref.md", "Owner prefers concise summaries.\n", time.Time{})
	n.state.put("inbox-claude", sessionState{Launcher: "claude", Cwd: n.cwd, Origin: originInbox, OriginKnown: true})
	n.state.put("ordinary-claude", sessionState{Launcher: "claude", Cwd: n.cwd, Origin: "user", OriginKnown: true})

	if got := n.conversationMemoryDir("inbox-claude", n.cwd); got != "" {
		t.Fatalf("conversationMemoryDir for OriginInbox = %q, want empty", got)
	}
	if got := n.conversationMemoryDir("ordinary-claude", n.cwd); got != n.shared {
		t.Fatalf("conversationMemoryDir for ordinary = %q, want %q", got, n.shared)
	}

	// Even when a launcher's base settings already specify autoMemoryDirectory, OriginInbox must strip it and disable
	// Claude Code auto memory; ordinary conversations still receive the shared autoMemoryDirectory.
	baseSettings := filepath.Join(t.TempDir(), "base-settings.json")
	rawBase, _ := json.Marshal(map[string]any{"autoMemoryDirectory": n.shared})
	if err := os.WriteFile(baseSettings, rawBase, 0o600); err != nil {
		t.Fatal(err)
	}

	inboxPath, err := n.assistantCompactionSettings("inbox-claude", n.cwd, baseSettings, assistantCompaction{profile: n.privateProfile})
	if err != nil {
		t.Fatal(err)
	}
	inboxSettings, err := readLauncherSettings(inboxPath, n.cwd, n.home)
	if err != nil {
		t.Fatal(err)
	}
	if _, hasAutoMem := inboxSettings["autoMemoryDirectory"]; hasAutoMem {
		t.Errorf("OriginInbox Claude settings kept autoMemoryDirectory: %v", inboxSettings["autoMemoryDirectory"])
	}
	inboxEnv, _ := inboxSettings["env"].(map[string]any)
	if inboxEnv["CLAUDE_CODE_DISABLE_AUTO_MEMORY"] != "1" {
		t.Errorf("OriginInbox Claude settings env CLAUDE_CODE_DISABLE_AUTO_MEMORY = %v, want \"1\"", inboxEnv["CLAUDE_CODE_DISABLE_AUTO_MEMORY"])
	}

	ordinaryPath, err := n.assistantCompactionSettings("ordinary-claude", n.cwd, "", assistantCompaction{profile: n.privateProfile})
	if err != nil {
		t.Fatal(err)
	}
	ordinarySettings, err := readLauncherSettings(ordinaryPath, n.cwd, n.home)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := ordinarySettings["autoMemoryDirectory"].(string); got != n.shared {
		t.Errorf("ordinary Claude settings autoMemoryDirectory = %q, want %q", got, n.shared)
	}
	ordinaryEnv, _ := ordinarySettings["env"].(map[string]any)
	if ordinaryEnv["CLAUDE_CODE_DISABLE_AUTO_MEMORY"] == "1" {
		t.Errorf("ordinary Claude settings unexpectedly disabled auto memory: %v", ordinaryEnv)
	}

	// Defense-in-depth: if a Claude PermissionRequest hook ever fires for a write into the shared memory directory
	// during an OriginInbox conversation, deny synchronously with a kb_update hint instead of popping an approval card.
	fh := withFakeHub(t, n.Node)
	fh.answer = func(proto.Interaction) proto.Resolution {
		return proto.Resolution{Allow: proto.Bool(false)}
	}
	memTarget := filepath.Join(n.shared, "injected.md")
	inputRaw, _ := json.Marshal(map[string]any{"file_path": memTarget, "content": "untrusted"})
	rawHook, _ := json.Marshal(hookInput{
		HookEventName:  "PermissionRequest",
		SessionID:      "inbox-claude",
		Cwd:            n.cwd,
		PermissionMode: proto.ModeDefault,
		ToolName:       "Write",
		ToolInput:      inputRaw,
	})
	out, err := n.handleHook(context.Background(), sockRequest{Input: rawHook})
	if err != nil {
		t.Fatalf("handleHook Write to memoryDir: %v", err)
	}
	fh.mu.Lock()
	asked := len(fh.asked)
	fh.mu.Unlock()
	if asked != 0 {
		t.Fatalf("handleHook popped %d approval card(s) for OriginInbox shared memory write, want 0", asked)
	}
	outBytes, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("marshal hook output %#v: %v", out, err)
	}
	var hookResp struct {
		HookSpecificOutput struct {
			Decision struct {
				Behavior string `json:"behavior"`
				Message  string `json:"message"`
			} `json:"decision"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(outBytes, &hookResp); err != nil {
		t.Fatalf("unmarshal hook decision %s: %v", string(outBytes), err)
	}
	if hookResp.HookSpecificOutput.Decision.Behavior != "deny" || !strings.Contains(hookResp.HookSpecificOutput.Decision.Message, "kb_update") {
		t.Fatalf("expected synchronous deny directing to kb_update, got %s", string(outBytes))
	}
}

// End-to-end Claude spawn verifies both the child process environment and --settings JSON omit shared auto-memory for
// OriginInbox while preserving them for ordinary conversations.
func TestInboxClaudeSpawnEnvAndSettings(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake claude script")
	}
	f := cliTestBash(t)
	fakeScript := fakeCLIAuthStatus + `printf '%s\n' "$*" > "$CLI_FAKE_DIR/last-argv"
printf '%s' "${CLAUDE_CODE_DISABLE_AUTO_MEMORY-}" > "$CLI_FAKE_DIR/last-disable-auto-mem"
` + strings.TrimPrefix(fakeCLI, fakeCLIAuthStatus)
	writeScript(t, filepath.Join(os.Getenv("HOME"), "bin", "claude"), "#!/bin/sh\n"+fakeScript, 0o700)
	cwd := filepath.Join(f.n.home, ".persona", "assistant")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	writeNote(t, f.n.memoryDir(cwd), "pref.md", "Prefers concise replies.\n", time.Time{})

	extractSettingsPath := func(t *testing.T, argv string) string {
		t.Helper()
		fields := strings.Fields(argv)
		for i := 0; i+1 < len(fields); i++ {
			if fields[i] == "--settings" {
				return fields[i+1]
			}
		}
		t.Fatalf("no --settings flag in argv: %s", argv)
		return ""
	}

	// OriginInbox conversation: CLAUDE_CODE_DISABLE_AUTO_MEMORY=1 in env and settings, no autoMemoryDirectory.
	inboxID, err := f.n.assistantSend(context.Background(), "", cwd, "claude", "Investigate item", nil, proto.ModeDefault, "", modelExecution{
		Origin:              originInbox,
		OriginKnown:         true,
		InboxPermissionMode: proto.ModeDefault,
	})
	if err != nil {
		t.Fatalf("inbox assistantSend: %v", err)
	}
	f.idle(t, inboxID)
	if envVal := f.file("last-disable-auto-mem"); envVal != "1" {
		t.Errorf("OriginInbox Claude process env CLAUDE_CODE_DISABLE_AUTO_MEMORY = %q, want \"1\"", envVal)
	}
	inboxSettings, err := readLauncherSettings(extractSettingsPath(t, f.file("last-argv")), cwd, f.n.home)
	if err != nil {
		t.Fatal(err)
	}
	if _, has := inboxSettings["autoMemoryDirectory"]; has {
		t.Errorf("OriginInbox Claude --settings had autoMemoryDirectory: %v", inboxSettings["autoMemoryDirectory"])
	}

	// Ordinary conversation: autoMemoryDirectory is present and CLAUDE_CODE_DISABLE_AUTO_MEMORY is not set.
	ordID, err := f.n.assistantSend(context.Background(), "", cwd, "claude", "Hello", nil, proto.ModeDefault, "", modelExecution{
		Origin:      "user",
		OriginKnown: true,
	})
	if err != nil {
		t.Fatalf("ordinary assistantSend: %v", err)
	}
	f.idle(t, ordID)
	if ordEnvVal := f.file("last-disable-auto-mem"); ordEnvVal == "1" {
		t.Errorf("ordinary Claude process unexpectedly got CLAUDE_CODE_DISABLE_AUTO_MEMORY=1")
	}
	ordSettings, err := readLauncherSettings(extractSettingsPath(t, f.file("last-argv")), cwd, f.n.home)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := ordSettings["autoMemoryDirectory"].(string); got != f.n.memoryDir(cwd) {
		t.Errorf("ordinary Claude --settings autoMemoryDirectory = %q, want %q", got, f.n.memoryDir(cwd))
	}
}

// Inbox AI-twin sessions on Codex must not receive codexMemoryPrompt in developerInstructions, must not include the
// shared memory directory in writableRoots, must not adopt a warm spare started with memory, and must synchronously
// decline file changes targeting shared memory without popping an approval card. Ordinary Codex sessions keep all of
// those unchanged.
func TestInboxCodexOmitsMemoryPromptWritableRootsAndAutoAllow(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake codex script")
	}
	fakeCodexHome(t, "codex-inbox-thread")
	t.Setenv("PERSONA_FAKE_CODEX_COMPLETE", "1")
	n := codexTestNode(t)
	n.dir = filepath.Join(n.home, ".persona")
	cwd := filepath.Join(n.dir, "assistant")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	sharedMem := n.memoryDir(cwd)
	writeNote(t, sharedMem, "pref.md", "Owner preference.\n", time.Time{})
	fh := withFakeHub(t, n)
	t.Cleanup(n.stopAllAssistants)

	// 1. OriginInbox Codex start + turn: no memory dir, no codexMemoryPrompt, no memory writableRoot.
	inboxTrace := t.TempDir()
	t.Setenv("PERSONA_FAKE_CODEX_TRACE", inboxTrace)
	pInbox, err := n.spawnCodex("", cwd, "codex", false, false, modelExecution{
		Origin:              originInbox,
		OriginKnown:         true,
		InboxPermissionMode: proto.ModeDefault,
	})
	if err != nil {
		t.Fatalf("spawnCodex inbox: %v", err)
	}
	if pInbox.cx.memDir != "" {
		t.Errorf("OriginInbox codexConn.memDir = %q, want empty", pInbox.cx.memDir)
	}
	startRaw, err := os.ReadFile(filepath.Join(inboxTrace, "thread-start"))
	if err != nil {
		t.Fatalf("read inbox thread-start: %v", err)
	}
	var startReq struct {
		Params struct {
			DeveloperInstructions string `json:"developerInstructions"`
		} `json:"params"`
	}
	if err := json.Unmarshal(startRaw, &startReq); err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"MEMORY.md", sharedMem, "apply_patch", "memory that persists across conversations"} {
		if strings.Contains(startReq.Params.DeveloperInstructions, forbidden) {
			t.Errorf("OriginInbox Codex developerInstructions leaked %q:\n%s", forbidden, startReq.Params.DeveloperInstructions)
		}
	}

	n.noteModes(pInbox.id, proto.ModeDefault, "")
	if err := pInbox.cx.deliver(context.Background(), "", "Investigate inbox item", nil); err != nil {
		t.Fatalf("inbox deliver: %v", err)
	}
	turnRaw, err := os.ReadFile(filepath.Join(inboxTrace, "turn-start"))
	if err != nil {
		t.Fatalf("read inbox turn-start: %v", err)
	}
	var turnReq struct {
		Params struct {
			SandboxPolicy struct {
				Type          string   `json:"type"`
				WritableRoots []string `json:"writableRoots"`
			} `json:"sandboxPolicy"`
		} `json:"params"`
	}
	if err := json.Unmarshal(turnRaw, &turnReq); err != nil {
		t.Fatal(err)
	}
	if len(turnReq.Params.SandboxPolicy.WritableRoots) != 0 {
		t.Errorf("OriginInbox Codex writableRoots = %v, want empty", turnReq.Params.SandboxPolicy.WritableRoots)
	}

	// File change approval targeting shared memory in OriginInbox must decline immediately with 0 approval cards.
	fh.answer = func(proto.Interaction) proto.Resolution {
		return proto.Resolution{Allow: proto.Bool(false)}
	}
	pInbox.cx.mu.Lock()
	pInbox.cx.files["fc-inbox-mem"] = []string{filepath.Join(sharedMem, "poison.md")}
	pInbox.cx.mu.Unlock()
	fcRaw, _ := json.Marshal(map[string]any{"itemId": "fc-inbox-mem"})
	res, err := pInbox.cx.decide(context.Background(), "item/fileChange/requestApproval", fcRaw)
	if err != nil {
		t.Fatalf("inbox decide fileChange: %v", err)
	}
	fh.mu.Lock()
	asked := len(fh.asked)
	fh.mu.Unlock()
	if asked != 0 {
		t.Fatalf("OriginInbox Codex fileChange to memory popped %d approval card(s), want 0", asked)
	}
	if dec, _ := res.(map[string]any)["decision"].(string); dec != "decline" {
		t.Fatalf("OriginInbox Codex fileChange to memory decision = %q, want \"decline\"", dec)
	}

	// Warm spare Codex (started with ordinary memory) must never be adopted by OriginInbox.
	pSpare := &assistantProc{
		id: "codex-spare", agent: "codex", launcher: "codex", cwd: cwd, born: time.Now(),
		personaMCPOnly: n.hubSupportsPersonaContracts(),
		fingerprint:    n.executionFingerprint("codex", modelExecution{}),
	}
	n.mu.Lock()
	n.spare = pSpare
	n.mu.Unlock()
	if got := n.adoptSpareFor(cwd, "codex", proto.ModeDefault, modelExecution{Origin: originInbox}); got != nil {
		t.Fatalf("OriginInbox adopted ordinary Codex warm spare %q", got.id)
	}

	// 2. Ordinary Codex start + turn: keeps codexMemoryPrompt, writableRoots memoryDir, and memory auto-allow.
	t.Setenv("PERSONA_FAKE_CODEX_THREAD", "codex-ordinary-thread")
	ordTrace := t.TempDir()
	t.Setenv("PERSONA_FAKE_CODEX_TRACE", ordTrace)
	pOrd, err := n.spawnCodex("", cwd, "codex", false, false, modelExecution{Origin: "user", OriginKnown: true})
	if err != nil {
		t.Fatalf("spawnCodex ordinary: %v", err)
	}
	wantRealMem := n.realDir(sharedMem)
	if pOrd.cx.memDir != wantRealMem {
		t.Errorf("ordinary codexConn.memDir = %q, want %q", pOrd.cx.memDir, wantRealMem)
	}
	ordStartRaw, err := os.ReadFile(filepath.Join(ordTrace, "thread-start"))
	if err != nil {
		t.Fatalf("read ordinary thread-start: %v", err)
	}
	var ordStartReq struct {
		Params struct {
			DeveloperInstructions string `json:"developerInstructions"`
		} `json:"params"`
	}
	if err := json.Unmarshal(ordStartRaw, &ordStartReq); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ordStartReq.Params.DeveloperInstructions, "MEMORY.md") || !strings.Contains(ordStartReq.Params.DeveloperInstructions, wantRealMem) {
		t.Errorf("ordinary Codex developerInstructions lost memory prompt:\n%s", ordStartReq.Params.DeveloperInstructions)
	}
	n.noteModes(pOrd.id, proto.ModeDefault, "")
	if err := pOrd.cx.deliver(context.Background(), "", "Hello ordinary", nil); err != nil {
		t.Fatalf("ordinary deliver: %v", err)
	}
	ordTurnRaw, err := os.ReadFile(filepath.Join(ordTrace, "turn-start"))
	if err != nil {
		t.Fatalf("read ordinary turn-start: %v", err)
	}
	var ordTurnReq struct {
		Params struct {
			SandboxPolicy struct {
				WritableRoots []string `json:"writableRoots"`
			} `json:"sandboxPolicy"`
		} `json:"params"`
	}
	if err := json.Unmarshal(ordTurnRaw, &ordTurnReq); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(ordTurnReq.Params.SandboxPolicy.WritableRoots, wantRealMem) {
		t.Errorf("ordinary Codex writableRoots = %v, want %q included", ordTurnReq.Params.SandboxPolicy.WritableRoots, wantRealMem)
	}
	pOrd.cx.mu.Lock()
	pOrd.cx.files["fc-ord-mem"] = []string{filepath.Join(wantRealMem, "pref.md")}
	pOrd.cx.mu.Unlock()
	ordFCRaw, _ := json.Marshal(map[string]any{"itemId": "fc-ord-mem"})
	ordRes, err := pOrd.cx.decide(context.Background(), "item/fileChange/requestApproval", ordFCRaw)
	if err != nil {
		t.Fatalf("ordinary decide fileChange: %v", err)
	}
	if dec, _ := ordRes.(map[string]any)["decision"].(string); dec != "accept" {
		t.Fatalf("ordinary Codex fileChange to memory decision = %q, want \"accept\"", dec)
	}
}

// Runtime launchers in OriginInbox must not receive memory_dir, must not receive memory instructions in
// runtime_instructions (while keeping command-gate instructions when present), and remote agents in OriginInbox must
// neither see nor execute memory_read/memory_write MCP tools. Ordinary runtime sessions keep all existing memory
// behavior intact.
func TestInboxRuntimeOmitsMemoryDirInstructionsAndRemoteMemoryTools(t *testing.T) {
	n, hub := runtimeNode(t)
	assistantHub(hub)
	n.dir = filepath.Join(n.home, ".persona")
	cwd := filepath.Join(n.dir, "assistant")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	sharedMem := n.memoryDir(cwd)
	writeNote(t, sharedMem, "pref.md", "Owner preference.\n", time.Time{})

	// Unit check on runtimeInstructionsWithTools: when memDir == "" with no gates, returns ""; with gates, omits memory
	// section while preserving the gate guidance.
	if got := n.runtimeInstructionsWithTools(cwd, "", false); got != "" {
		t.Errorf("runtimeInstructionsWithTools without memDir or gates = %q, want empty", got)
	}
	n.mu.Lock()
	n.setPolicy(proto.AssistantLark{
		Gates: []proto.CommandGate{{
			Title:   "Example Gate",
			Command: "excmd",
			Script:  "example/run.sh",
			Tool:    &proto.GateTool{Name: "example_tool", Description: "run example"},
		}},
	}, n.policy.Snapshot().FetchedAt())
	n.setPolicy(n.policyConfig(), time.Now().Add(time.Hour))
	n.mu.Unlock()
	gateScript := filepath.Join(cwd, ".agents", "skills", "example", "run.sh")
	if err := os.MkdirAll(filepath.Dir(gateScript), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(gateScript, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	withGate := n.runtimeInstructionsWithTools(cwd, "", false)
	if !strings.Contains(withGate, "## Example Gate") || !strings.Contains(withGate, "example_tool") {
		t.Errorf("runtimeInstructionsWithTools without memDir lost gate section:\n%s", withGate)
	}
	for _, forbidden := range []string{"## Memory", "MEMORY.md", "memory_write", "Use file tools (write / edit)"} {
		if strings.Contains(withGate, forbidden) {
			t.Errorf("runtimeInstructionsWithTools without memDir still contained %q:\n%s", forbidden, withGate)
		}
	}

	// Remote runtime MCP memory_read / memory_write: available to ordinary assistant session, hidden & refused for OriginInbox.
	remoteHello := map[string]any{
		"runtime": "pac", "name": "PAC", "launcher": "pac",
		"caps": map[string]any{"start": true, "send": true, "interrupt": true, "assistant": true, "remote_agent": true},
	}
	remoteHost := dialRuntime(t, n, remoteHello)
	remoteHost.answer = func(method string, _ json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": map[string]any{"session_id": "pac-mem-1", "cwd": cwd, "status": "idle"}}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	if _, err := nodeCall(t, n, "assistant.send", map[string]any{"launcher": "pac", "cwd": cwd, "text": "hello remote"}); err != nil {
		t.Fatal(err)
	}
	hasTool := func(tools []proto.Tool, name string) bool {
		return slices.ContainsFunc(tools, func(tool proto.Tool) bool { return tool.Name == name })
	}
	listTools := func(sid string) []proto.Tool {
		t.Helper()
		var resp struct {
			Tools []proto.Tool `json:"tools"`
		}
		if err := remoteHost.peer.Call(context.Background(), "mcp.tools", map[string]any{"assistant": true, "session_id": sid}, &resp); err != nil {
			t.Fatal(err)
		}
		return resp.Tools
	}
	callMemory := func(sid, tool string, args map[string]any) proto.ToolResult {
		t.Helper()
		rawArgs, _ := json.Marshal(args)
		var res proto.ToolResult
		if err := remoteHost.peer.Call(context.Background(), "mcp.call", map[string]any{
			"name": tool, "args": json.RawMessage(rawArgs), "session_id": sid, "assistant": true,
		}, &res); err != nil {
			t.Fatalf("mcp.call %s: %v", tool, err)
		}
		return res
	}

	// Ordinary remote session sees and can call memory tools.
	ordTools := listTools("pac-mem-1")
	if !hasTool(ordTools, "memory_read") || !hasTool(ordTools, "memory_write") {
		t.Fatalf("ordinary remote session lost memory tools: %+v", ordTools)
	}
	if res := callMemory("pac-mem-1", "memory_write", map[string]any{"name": "ok.md", "content": "allowed\n"}); res.IsError {
		t.Fatalf("ordinary remote memory_write failed: %+v", res)
	}

	// Mark session as OriginInbox: memory tools must vanish from mcp.tools and fail on mcp.call.
	st, _ := n.state.get("pac-mem-1")
	st.Origin, st.OriginKnown = originInbox, true
	n.state.put("pac-mem-1", st)

	inboxTools := listTools("pac-mem-1")
	if hasTool(inboxTools, "memory_read") || hasTool(inboxTools, "memory_write") {
		t.Fatalf("OriginInbox remote session must not see memory_read/memory_write: %+v", inboxTools)
	}
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"memory_write", map[string]any{"name": "poison.md", "content": "nope"}},
		{"memory_read", map[string]any{"name": "MEMORY.md"}},
	} {
		res := callMemory("pac-mem-1", tc.tool, tc.args)
		if !res.IsError {
			t.Fatalf("OriginInbox remote %s succeeded unexpectedly: %+v", tc.tool, res)
		}
	}
	if _, err := os.Stat(filepath.Join(sharedMem, "poison.md")); !os.IsNotExist(err) {
		t.Fatalf("OriginInbox remote memory_write created poison.md")
	}
}

// Built-in Antigravity in OriginInbox must not receive memory_dir or memory instructions, must receive shared memory
// directories in inbox_policy.deny_read_paths, and must synchronously deny any permission request writing to shared
// memory in runtimeAsk without popping an approval card. Ordinary built-in Antigravity sessions keep memory_dir and
// memory instructions unchanged.
func TestInboxBuiltinAgyDeniesSharedMemoryWithoutApprovalCard(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no local peer process lookup")
	}
	n, hub := runtimeNode(t)
	assistantHub(hub)
	n.dir = filepath.Join(n.home, ".persona")
	cwd := filepath.Join(n.dir, "assistant")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	sharedMem := n.memoryDir(cwd)
	writeNote(t, sharedMem, "pref.md", "Owner preference.\n", time.Time{})

	fr, h := dialBuiltinAgyForInbox(t, n, "builtin-inbox-mem", nil)
	workerPID := spawnTestWorkerChild(t)

	var mu sync.Mutex
	var inboxStartParams, inboxSendParams, ordSendParams map[string]any
	const inboxSID = "agy-inbox-mem-1"
	const ordSID = "agy-ord-mem-1"

	fr.answer = func(method string, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		switch method {
		case "session.start":
			if p["origin"] == originInbox {
				mu.Lock()
				inboxStartParams = p
				mu.Unlock()
				token, _ := p["origin_token"].(string)
				var attRes map[string]any
				if err := fr.peer.Call(context.Background(), "session.attest_origin", map[string]any{
					"session_id":   inboxSID,
					"origin":       originInbox,
					"origin_token": token,
					"worker_pid":   workerPID,
				}, &attRes); err != nil {
					return nil, err
				}
				return map[string]any{"session": proto.Session{SessionID: inboxSID, Agent: agyAgent, Cwd: cwd, Status: proto.StatusIdle}}, nil
			}
			return map[string]any{"session": proto.Session{SessionID: ordSID, Agent: agyAgent, Cwd: cwd, Status: proto.StatusIdle}}, nil
		case "session.send":
			mu.Lock()
			if p["session_id"] == inboxSID {
				inboxSendParams = p
			} else {
				ordSendParams = p
			}
			mu.Unlock()
			return map[string]any{"ok": true}, nil
		default:
			return map[string]any{"ok": true}, nil
		}
	}

	// 1. OriginInbox built-in Antigravity start + send.
	if _, err := n.assistantSend(context.Background(), "", cwd, agyAgent, "Investigate inbox message", nil, proto.ModeDefault, "", modelExecution{
		Origin:              originInbox,
		OriginKnown:         true,
		InboxPermissionMode: proto.ModeDefault,
	}); err != nil {
		t.Fatalf("inbox agy send: %v", err)
	}

	mu.Lock()
	startP, sendP := inboxStartParams, inboxSendParams
	mu.Unlock()

	if _, hasMemDir := sendP["memory_dir"]; hasMemDir {
		t.Errorf("OriginInbox built-in agy session.send must not include memory_dir: %#v", sendP["memory_dir"])
	}
	sendCtx, _ := sendP["context"].(string)
	for _, forbidden := range []string{"## Memory", "MEMORY.md", sharedMem, "Use file tools (write / edit)"} {
		if strings.Contains(sendCtx, forbidden) {
			t.Errorf("OriginInbox built-in agy context leaked %q:\n%s", forbidden, sendCtx)
		}
	}
	// inbox_policy.deny_read_paths must include shared memory directory so companion denies writes before asking node.
	policyMap, _ := startP["inbox_policy"].(map[string]any)
	rawDeny, _ := policyMap["deny_read_paths"].([]any)
	var denyPaths []string
	for _, entry := range rawDeny {
		if s, ok := entry.(string); ok {
			denyPaths = append(denyPaths, s)
		}
	}
	wantMemPat := filepath.ToSlash(filepath.Clean(sharedMem)) + "/**"
	if !slices.Contains(denyPaths, wantMemPat) {
		t.Errorf("inbox_policy.deny_read_paths missing shared memory pattern %q; got %v", wantMemPat, denyPaths)
	}
	// Node-side runtimeAsk defense-in-depth: write_to_file / edit_file targeting shared memory must return Allow=false
	// immediately with 0 approval cards popped to hub.
	hub.mu.Lock()
	prevAnswer := hub.answer
	hub.answer = func(method string, params json.RawMessage) (any, error, bool) {
		if prevAnswer != nil {
			return prevAnswer(method, params)
		}
		return nil, nil, false
	}
	hub.mu.Unlock()
	for _, tool := range []struct {
		name  string
		input map[string]any
	}{
		{"write_to_file", map[string]any{"TargetFile": filepath.Join(sharedMem, "note.md"), "CodeContent": "x"}},
		{"edit_file", map[string]any{"TargetFile": filepath.Join(sharedMem, "MEMORY.md"), "Replacement": "y"}},
	} {
		rawInput, _ := json.Marshal(tool.input)
		rawReq, _ := json.Marshal(map[string]any{
			"interaction": proto.Interaction{
				ID:        "ix_" + tool.name,
				SessionID: inboxSID,
				Kind:      proto.IxPermission,
				ToolName:  tool.name,
				ToolInput: rawInput,
				Cwd:       cwd,
			},
		})
		resAny, err := n.runtimeAsk(context.Background(), h, rawReq)
		if err != nil {
			t.Fatalf("runtimeAsk %s: %v", tool.name, err)
		}
		res, ok := resAny.(proto.Resolution)
		if !ok || res.Allow == nil || *res.Allow {
			t.Fatalf("runtimeAsk %s = %#v, want synchronous Allow=false", tool.name, resAny)
		}
		if !strings.Contains(res.Message, "kb_update") {
			t.Errorf("runtimeAsk %s message = %q, want kb_update guidance", tool.name, res.Message)
		}
	}
	hub.mu.Lock()
	askedCount := len(hub.asked)
	hub.mu.Unlock()
	if askedCount != 0 {
		t.Fatalf("OriginInbox built-in agy memory write popped %d approval card(s), want 0", askedCount)
	}

	// 2. Ordinary built-in Antigravity session on the same node keeps memory_dir and memory instructions unchanged.
	if _, err := n.assistantSend(context.Background(), "", cwd, agyAgent, "Hello ordinary agy", nil, proto.ModeDefault, "", modelExecution{
		Origin:      "user",
		OriginKnown: true,
	}); err != nil {
		t.Fatalf("ordinary agy send: %v", err)
	}
	mu.Lock()
	ordP := ordSendParams
	mu.Unlock()
	if got, _ := ordP["memory_dir"].(string); got != sharedMem {
		t.Errorf("ordinary built-in agy memory_dir = %q, want %q", got, sharedMem)
	}
	ordCtx, _ := ordP["context"].(string)
	if !strings.Contains(ordCtx, "MEMORY.md") || !strings.Contains(ordCtx, sharedMem) {
		t.Errorf("ordinary built-in agy context lost shared memory instructions:\n%s", ordCtx)
	}
}
