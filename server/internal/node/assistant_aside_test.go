//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// An assistant side chat of an idle Claude conversation is a copy of it under the manager's id, with the side's
// origin and link and none of the conversation's roles; the conversation's transcript is not touched.
func TestAssistantAsideForksIdle(t *testing.T) {
	n, dir, id := forkFixture(t)
	parentPath := filepath.Join(dir, id+".jsonl")
	before, _ := os.ReadFile(parentPath)
	n.state.put(id, sessionState{Cwd: "/work", Launcher: "claude", Model: "opus", AppMode: proto.ModeDefault, AppModeExplicit: true, AppEffort: "high", IsMain: true, FollowsSetting: true,
		SupervisionInstructions: "supervise everything", Origin: "", OriginKnown: true})
	sideID := "22222222-3333-4444-8555-666666666666"
	newID, midTurn, err := n.forkWith(context.Background(), id, "", forkOptions{newID: sideID, title: "Who is blocked?", asideOf: id})
	if err != nil {
		t.Fatal(err)
	}
	if newID != sideID || midTurn {
		t.Fatalf("side %s, mid-turn %v", newID, midTurn)
	}
	if after, _ := os.ReadFile(parentPath); string(after) != string(before) {
		t.Fatal("the conversation's transcript changed")
	}
	if got := readUUIDs(t, filepath.Join(dir, sideID+".jsonl"), sideID); !slices.Contains(got, "a4") {
		t.Fatalf("the side's copy %v: want the whole conversation", got)
	}
	st, _ := n.state.get(sideID)
	if st.Origin != originAside || !st.OriginKnown || st.SideOf != id || st.Cwd != "/work" || st.Model != "opus" || st.AppMode != proto.ModeDefault || !st.AppModeExplicit || st.AppEffort != "high" {
		t.Fatalf("the side's record %+v", st)
	}
	if st.IsMain || st.FollowsSetting || st.SupervisionInstructions != "" {
		t.Fatalf("the side took the conversation's roles: %+v", st)
	}
}

// A side chat opened while the conversation answers copies the turns already finished, bounded by the transcript's
// size when the copy began: a turn still being written (its prompt, a half-written line) is left out, the conversation's
// transcript is not touched, and the copy says it ends mid-turn. A Branch of the same conversation is still refused.
func TestAssistantAsideForksMidTurn(t *testing.T) {
	n, dir, id := forkFixture(t)
	parentPath := filepath.Join(dir, id+".jsonl")
	f, err := os.OpenFile(parentPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"type":"assistant","uuid":"a5","sessionId":"` + id + `","message":{"role":"assistant","content":[{"type":"tool_use","id":"t9","na`)
	_ = f.Close()
	before, _ := os.ReadFile(parentPath)
	n.state.put(id, sessionState{Cwd: "/work", Launcher: "claude"})
	n.processes.Register(id, "", &assistantProc{id: id, agent: "claude", busy: true, exited: make(chan struct{})})
	if _, err := n.fork(context.Background(), id, ""); err == nil {
		t.Fatal("a Branch of a running turn was made")
	}
	sideID := "33333333-3333-4444-8555-666666666666"
	newID, midTurn, err := n.forkWith(context.Background(), id, "", forkOptions{newID: sideID, asideOf: id})
	if err != nil {
		t.Fatal(err)
	}
	if !midTurn || newID != sideID {
		t.Fatalf("side %s mid-turn %v", newID, midTurn)
	}
	got := readUUIDs(t, filepath.Join(dir, sideID+".jsonl"), sideID)
	if slices.Contains(got, "u2") || slices.Contains(got, "a4") || slices.Contains(got, "a5") || !slices.Contains(got, "a3") {
		t.Fatalf("the side's copy %v: want the finished first turn only", got)
	}
	if after, _ := os.ReadFile(parentPath); string(after) != string(before) {
		t.Fatal("the conversation's transcript changed")
	}
}

// Who can have an assistant side chat, by the node's own record.
func TestAssistantAsideRefusal(t *testing.T) {
	n, _ := testNode(t)
	n.state.put("inbox", sessionState{Origin: originInbox, OriginKnown: true})
	n.state.put("side", sessionState{Origin: originAside, OriginKnown: true})
	for _, c := range []struct {
		s     proto.Session
		agent string
	}{
		{proto.Session{SessionID: "c1", Assistant: true}, "claude"},
		{proto.Session{SessionID: "c2", Assistant: true, Agent: "codex"}, "codex"},
		{proto.Session{SessionID: "c3", Assistant: true, Agent: agyAgent}, ""},
		{proto.Session{SessionID: "c4", Assistant: true, SourceKind: proto.SourceRuntime}, ""},
		{proto.Session{SessionID: "c5", Assistant: true, Agent: traexAgent}, ""},
		{proto.Session{SessionID: "c6", Assistant: true, Archived: true}, ""},
		{proto.Session{SessionID: "agent-1"}, ""},
		{proto.Session{SessionID: "inbox", Assistant: true}, ""},
		{proto.Session{SessionID: "side", Assistant: true}, ""},
	} {
		agent, reason := n.asideRefusal(c.s)
		if agent != c.agent || (reason == "") != (c.agent != "") {
			t.Errorf("%s: agent %q reason %q, want agent %q", c.s.SessionID, agent, reason, c.agent)
		}
	}
	if _, err := n.assistantAsideLinkRPC(context.Background(), assistantAsideLinkParams{SessionID: "inbox", SideOf: "c1"}); err == nil {
		t.Fatal("a conversation that is no side chat was linked as one")
	}
	if _, err := n.assistantAsideLinkRPC(context.Background(), assistantAsideLinkParams{SessionID: "side", SideOf: "c1"}); err != nil {
		t.Fatal(err)
	}
	if st, _ := n.state.get("side"); st.SideOf != "c1" {
		t.Fatalf("link %+v", st)
	}
}

// An Antigravity runtime conversation can have an assistant side chat when its runtime declares the assistant
// capability: the side starts on that engine with a record, not a copy. Another engine's runtime, and an Antigravity
// runtime without the capability, keep the unsupported response.
func TestAssistantAsideAgyRuntime(t *testing.T) {
	n, _ := runtimeNode(t)
	agy := dialRuntime(t, n, map[string]any{"runtime": "agy", "agent": "agy", "launcher": "agy", "caps": map[string]any{"assistant": true, "start": true}})
	const id = "agy-11111111-2222-4333-8444-555555555555"
	n.state.put(id, sessionState{Cwd: "/work", Launcher: "agy", RuntimeAssistant: true})
	_ = agy.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{
		"session_id": id, "assistant": true, "source_kind": "runtime", "agent": "agy", "launcher": "agy", "status": "idle", "cwd": "/work"}}})
	waitFor(t, "the Antigravity row listed", func() bool {
		_, ok := n.sideParent(context.Background(), id)
		return ok
	})
	parent := proto.Session{SessionID: id, Assistant: true, SourceKind: proto.SourceRuntime, Agent: agyAgent, Launcher: "agy"}
	if agent, reason := n.asideRefusal(parent); agent != agyAgent || reason != "" {
		t.Fatalf("agy runtime aside: agent %q reason %q", agent, reason)
	}
	made, err := n.assistantAsideRPC(context.Background(), assistantAsideParams{SessionID: id, NewSessionID: "unused", Title: "q"})
	if err != nil {
		t.Fatal(err)
	}
	if made.Agent != agyAgent || made.Launcher != "agy" || made.Cwd != "/work" || made.Parent != id || made.SessionID != "" {
		t.Fatalf("agy record %+v", made)
	}
	plain := proto.Session{SessionID: "agy-11111111-2222-4333-8444-666666666666", Assistant: true, SourceKind: proto.SourceRuntime, Agent: agyAgent}
	if _, reason := n.asideRefusal(plain); reason == "" {
		t.Fatal("an unlisted Antigravity runtime row was accepted")
	}
	noCaps := dialRuntime(t, n, map[string]any{"runtime": "agy2", "agent": "agy", "launcher": "agy2", "caps": map[string]any{"start": true}})
	_ = noCaps
	waitFor(t, "the second runtime ready", func() bool { return n.runtimes.launcherRuntime("agy2") != nil })
	if _, reason := n.asideRefusal(proto.Session{SessionID: "agy-11111111-2222-4333-8444-777777777777", Assistant: true,
		SourceKind: proto.SourceRuntime, Agent: agyAgent, Launcher: "agy2"}); reason == "" {
		t.Fatal("an Antigravity runtime without caps.assistant was accepted")
	}
	pi := dialRuntime(t, n, map[string]any{"runtime": "pi", "agent": "pi", "launcher": "pi", "caps": map[string]any{"assistant": true, "start": true}})
	_ = pi
	waitFor(t, "the pi runtime ready", func() bool { return n.runtimes.launcherRuntime("pi") != nil })
	if _, reason := n.asideRefusal(proto.Session{SessionID: "pi-11111111-2222-4333-8444-888888888888", Assistant: true,
		SourceKind: proto.SourceRuntime, Agent: "pi", Launcher: "pi"}); reason == "" {
		t.Fatal("another engine's runtime was accepted")
	}
}

// Side chats have the same built-ins and configured MCP servers as ordinary assistant conversations.
func TestAssistantAsideClaudeTools(t *testing.T) {
	n, _ := testNode(t)
	n.state.put("side", sessionState{Origin: originAside, OriginKnown: true})
	side := n.claudeAssistantMCPAndToolsFor("side", t.TempDir(), false, "")
	ordinary := n.claudeAssistantMCPAndToolsFor("ordinary", t.TempDir(), false, "")
	if argAfter(side, "--tools") != argAfter(ordinary, "--tools") || slices.Contains(side, "--strict-mcp-config") {
		t.Fatalf("side flags %q ordinary flags %q", side, ordinary)
	}
	for _, tool := range []string{"Write", "Edit", "Agent", "SendMessage"} {
		if !slices.Contains(strings.Split(argAfter(side, "--tools"), ","), tool) {
			t.Errorf("missing %s", tool)
		}
	}
	var mcp struct {
		Servers map[string]struct {
			Env map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(argAfter(side, "--mcp-config")), &mcp); err != nil {
		t.Fatal(err)
	}
	for _, server := range mcp.Servers {
		if server.Env["PERSONA_TOOL_SET"] != "" {
			t.Fatal("side still narrows tools")
		}
	}
	if assistantOriginToolPolicy(originAside) != assistantOriginToolPolicy("") {
		t.Fatal("side uses another execution policy")
	}
}

func TestAssistantAsidePreservesModeEffortLauncherAndCwd(t *testing.T) {
	t.Run("antigravity preserves listed mode, model effort, and custom launcher", func(t *testing.T) {
		n, _ := runtimeNode(t)
		agy := dialRuntime(t, n, map[string]any{"runtime": "agy", "agent": "agy", "launcher": "agy", "caps": map[string]any{"assistant": true, "start": true}})
		const id = "agy-11111111-2222-4333-8444-555555555501"
		n.state.put(id, sessionState{
			Cwd:              "/work/agy",
			Launcher:         "agy_custom",
			Model:            "claude-opus-4-6",
			ModelEffort:      "high",
			RuntimeAssistant: true,
		})
		_ = agy.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{
			"session_id":      id,
			"assistant":       true,
			"source_kind":     "runtime",
			"agent":           "agy",
			"status":          "idle",
			"permission_mode": proto.ModePlan,
		}}})
		waitFor(t, "antigravity row listed", func() bool {
			_, ok := n.sideParent(context.Background(), id)
			return ok
		})
		made, err := n.assistantAsideRPC(context.Background(), assistantAsideParams{SessionID: id, NewSessionID: "unused", Title: "q"})
		if err != nil {
			t.Fatal(err)
		}
		if made.PermissionMode != proto.ModePlan {
			t.Errorf("PermissionMode = %q, want %q", made.PermissionMode, proto.ModePlan)
		}
		if made.Effort != "high" {
			t.Errorf("Effort = %q, want high", made.Effort)
		}
		if made.Launcher != "agy_custom" {
			t.Errorf("Launcher = %q, want agy_custom", made.Launcher)
		}
		if made.Cwd != "/work/agy" {
			t.Errorf("Cwd = %q, want /work/agy", made.Cwd)
		}
	})

	t.Run("antigravity preserves noted live effort when runtime row omits it", func(t *testing.T) {
		n, _ := runtimeNode(t)
		agy := dialRuntime(t, n, map[string]any{"runtime": "agy", "agent": "agy", "launcher": "agy", "caps": map[string]any{"assistant": true, "start": true}})
		const id = "agy-11111111-2222-4333-8444-555555555502"
		n.state.put(id, sessionState{Cwd: "/work/agy2", Launcher: "agy", RuntimeAssistant: true})
		n.noteModes(id, "acceptEdits", "medium")
		_ = agy.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{
			"session_id":      id,
			"assistant":       true,
			"source_kind":     "runtime",
			"agent":           "agy",
			"status":          "idle",
			"cwd":             "/work/agy2",
			"permission_mode": proto.ModeDefault,
		}}})
		waitFor(t, "antigravity row listed", func() bool {
			_, ok := n.sideParent(context.Background(), id)
			return ok
		})
		made, err := n.assistantAsideRPC(context.Background(), assistantAsideParams{SessionID: id, NewSessionID: "unused", Title: "q"})
		if err != nil {
			t.Fatal(err)
		}
		if made.PermissionMode != "acceptEdits" {
			t.Errorf("PermissionMode = %q, want acceptEdits", made.PermissionMode)
		}
		if made.Effort != "medium" {
			t.Errorf("Effort = %q, want medium", made.Effort)
		}
	})

	t.Run("codex preserves listed mode, state effort, launcher, and cwd", func(t *testing.T) {
		n, _ := runtimeNode(t)
		const id = "44444444-3333-4444-8555-666666666601"
		rolloutDir := filepath.Join(n.home, ".codex", "sessions", "2026", "12", "09")
		if err := os.MkdirAll(rolloutDir, 0o700); err != nil {
			t.Fatal(err)
		}
		rollout := filepath.Join(rolloutDir, "rollout-2026-12-09T00-00-00-"+id+".jsonl")
		if err := os.WriteFile(rollout, []byte(
			`{"timestamp":"2026-12-09T00:00:00Z","type":"session_meta","payload":{"id":"`+id+`","cwd":"/work/codex"}}`+"\n"+
				`{"timestamp":"2026-12-09T00:00:01Z","type":"turn_context","payload":{"cwd":"/work/codex","model":"gpt-5.4","approval_policy":"untrusted","sandbox_policy":{"type":"read-only"}}}`+"\n",
		), 0o600); err != nil {
			t.Fatal(err)
		}
		n.mu.Lock()
		n.paths[id] = rollout
		n.mu.Unlock()
		n.state.put(id, sessionState{
			Cwd:         "/work/codex",
			Launcher:    "codex_custom",
			Model:       "gpt-5.4",
			ModelEffort: "xhigh",
		})
		n.processes.Register(id, "", &assistantProc{id: id, agent: "codex", exited: make(chan struct{})})
		made, err := n.assistantAsideRPC(context.Background(), assistantAsideParams{SessionID: id, NewSessionID: "unused", Title: "q"})
		if err != nil {
			t.Fatal(err)
		}
		if made.PermissionMode != proto.ModePlan {
			t.Errorf("PermissionMode = %q, want %q", made.PermissionMode, proto.ModePlan)
		}
		if made.Effort != "xhigh" {
			t.Errorf("Effort = %q, want xhigh", made.Effort)
		}
		if made.Launcher != "codex_custom" {
			t.Errorf("Launcher = %q, want codex_custom", made.Launcher)
		}
		if made.Cwd != "/work/codex" {
			t.Errorf("Cwd = %q, want /work/codex", made.Cwd)
		}
	})

	t.Run("claude record fallback preserves mode, effort, launcher, and cwd", func(t *testing.T) {
		n, _ := testNode(t)
		const id = "55555555-3333-4444-8555-666666666602"
		n.state.put(id, sessionState{
			Cwd:         "/work/claude",
			Launcher:    "claude_custom",
			Model:       "opus",
			AppMode:     proto.ModeDefault,
			ModelEffort: "high",
		})
		// No transcript on disk: forkWith returns fork_unsupported and assistantAsideRPC falls back to a record.
		n.processes.Register(id, "", &assistantProc{id: id, agent: "claude", busy: true, exited: make(chan struct{})})
		made, err := n.assistantAsideRPC(context.Background(), assistantAsideParams{SessionID: id, NewSessionID: "66666666-3333-4444-8555-666666666602", Title: "q"})
		if err != nil {
			t.Fatal(err)
		}
		if made.SessionID != "" {
			t.Fatalf("expected record fallback, got forked session %q", made.SessionID)
		}
		if made.PermissionMode != proto.ModeDefault {
			t.Errorf("PermissionMode = %q, want %q", made.PermissionMode, proto.ModeDefault)
		}
		if made.Effort != "high" {
			t.Errorf("Effort = %q, want high", made.Effort)
		}
		if made.Launcher != "claude_custom" {
			t.Errorf("Launcher = %q, want claude_custom", made.Launcher)
		}
		if made.Cwd != "/work/claude" {
			t.Errorf("Cwd = %q, want /work/claude", made.Cwd)
		}
	})

	t.Run("antigravity prefers live model and filters stale model effort and invalid mode/effort", func(t *testing.T) {
		n, _ := runtimeNode(t)
		agy := dialRuntime(t, n, map[string]any{"runtime": "agy", "agent": "agy", "launcher": "agy", "caps": map[string]any{"assistant": true, "start": true}})
		const id = "agy-11111111-2222-4333-8444-555555555503"
		n.state.put(id, sessionState{
			Cwd:              "/work/agy3",
			Launcher:         "agy",
			Model:            "claude-opus-4-6",
			ModelEffort:      "high",
			RuntimeAssistant: true,
		})
		n.mu.Lock()
		n.modes[id] = sessionModes{Effort: "max", agyEffortModel: "claude-opus-4-6"}
		n.mu.Unlock()
		_ = agy.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{
			"session_id":      id,
			"assistant":       true,
			"source_kind":     "runtime",
			"agent":           "agy",
			"status":          "idle",
			"model":           "gemini-4-neon-low",
			"effort":          effortAuto, // invalid for agy
			"permission_mode": "unknownRuntimeMode",
		}}})
		waitFor(t, "antigravity row listed", func() bool {
			_, ok := n.sideParent(context.Background(), id)
			return ok
		})
		made, err := n.assistantAsideRPC(context.Background(), assistantAsideParams{SessionID: id, NewSessionID: "unused", Title: "q"})
		if err != nil {
			t.Fatal(err)
		}
		if made.Model != "gemini-4-neon-low" {
			t.Errorf("Model = %q, want live runtime model gemini-4-neon-low", made.Model)
		}
		if made.Effort != "" {
			t.Errorf("Effort = %q, want empty (invalid auto + stale model effort filtered)", made.Effort)
		}
		if made.PermissionMode != "" {
			t.Errorf("PermissionMode = %q, want empty (invalid runtime mode filtered)", made.PermissionMode)
		}
	})

	t.Run("antigravity live orchestrator model clears stale state effort", func(t *testing.T) {
		n, _ := runtimeNode(t)
		agy := dialRuntime(t, n, map[string]any{"runtime": "agy", "agent": "agy", "launcher": "agy", "caps": map[string]any{"assistant": true, "start": true}})
		const id = "agy-11111111-2222-4333-8444-555555555504"
		n.state.put(id, sessionState{
			Cwd:              "/work/agy4",
			Launcher:         "agy",
			Model:            "claude-opus-4-6",
			ModelEffort:      "high",
			RuntimeAssistant: true,
		})
		_ = agy.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{
			"session_id":  id,
			"assistant":   true,
			"source_kind": "runtime",
			"agent":       "agy",
			"status":      "idle",
			"model":       "gemini-pro-orchestrator-neon",
			"effort":      "high",
		}}})
		waitFor(t, "antigravity orchestrator row listed", func() bool {
			_, ok := n.sideParent(context.Background(), id)
			return ok
		})
		made, err := n.assistantAsideRPC(context.Background(), assistantAsideParams{SessionID: id, NewSessionID: "unused", Title: "q"})
		if err != nil {
			t.Fatal(err)
		}
		if made.Model != "gemini-pro-orchestrator-neon" {
			t.Errorf("Model = %q, want gemini-pro-orchestrator-neon", made.Model)
		}
		if made.Effort != "" {
			t.Errorf("Effort = %q, want empty for orchestrator model", made.Effort)
		}
	})

	t.Run("claude record fallback skips engine-invalid noted effort and falls back to valid state effort", func(t *testing.T) {
		n, _ := runtimeNode(t)
		const id = "55555555-3333-4444-8555-666666666603"
		n.state.put(id, sessionState{
			Cwd:         "/work/claude3",
			Launcher:    "claude",
			Model:       "opus",
			AppMode:     proto.ModePlan,
			ModelEffort: "high",
		})
		n.mu.Lock()
		n.modes[id] = sessionModes{Effort: "ultra"} // Codex-only, invalid on Claude
		n.mu.Unlock()
		n.processes.Register(id, "", &assistantProc{id: id, agent: "claude", busy: true, exited: make(chan struct{})})
		made, err := n.assistantAsideRPC(context.Background(), assistantAsideParams{SessionID: id, NewSessionID: "66666666-3333-4444-8555-666666666603", Title: "q"})
		if err != nil {
			t.Fatal(err)
		}
		if made.Effort != "high" {
			t.Errorf("Effort = %q, want valid fallback high (invalid ultra skipped)", made.Effort)
		}
	})

	t.Run("antigravity preserves conversation-level AppEffort on model switch and skips invalid AppEffort", func(t *testing.T) {
		n, _ := runtimeNode(t)
		agy := dialRuntime(t, n, map[string]any{"runtime": "agy", "agent": "agy", "launcher": "agy", "caps": map[string]any{"assistant": true, "start": true}})
		const idSwitched = "agy-11111111-2222-4333-8444-555555555505"
		const idInvalidApp = "agy-11111111-2222-4333-8444-555555555506"
		n.state.put(idSwitched, sessionState{
			Cwd:              "/work/agy5",
			Launcher:         "agy",
			Model:            "claude-opus-4-6",
			AppEffort:        "medium",
			ModelEffort:      "high",
			RuntimeAssistant: true,
		})
		n.state.put(idInvalidApp, sessionState{
			Cwd:              "/work/agy6",
			Launcher:         "agy",
			Model:            "gemini-4-neon-low",
			AppEffort:        "ultra", // invalid for agy
			ModelEffort:      "high",
			RuntimeAssistant: true,
		})
		_ = agy.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
			{
				"session_id":  idSwitched,
				"assistant":   true,
				"source_kind": "runtime",
				"agent":       "agy",
				"status":      "idle",
				"model":       "gemini-4-neon-low",
			},
			{
				"session_id":  idInvalidApp,
				"assistant":   true,
				"source_kind": "runtime",
				"agent":       "agy",
				"status":      "idle",
				"model":       "gemini-4-neon-low",
			},
		}})
		waitFor(t, "antigravity rows listed", func() bool {
			_, ok1 := n.sideParent(context.Background(), idSwitched)
			_, ok2 := n.sideParent(context.Background(), idInvalidApp)
			return ok1 && ok2
		})

		madeSwitched, err := n.assistantAsideRPC(context.Background(), assistantAsideParams{SessionID: idSwitched, NewSessionID: "unused", Title: "q"})
		if err != nil {
			t.Fatal(err)
		}
		if madeSwitched.Model != "gemini-4-neon-low" {
			t.Errorf("Model = %q, want gemini-4-neon-low", madeSwitched.Model)
		}
		if madeSwitched.Effort != "medium" {
			t.Errorf("Effort = %q, want preserved conversation-level AppEffort medium", madeSwitched.Effort)
		}

		madeFallback, err := n.assistantAsideRPC(context.Background(), assistantAsideParams{SessionID: idInvalidApp, NewSessionID: "unused", Title: "q"})
		if err != nil {
			t.Fatal(err)
		}
		if madeFallback.Effort != "high" {
			t.Errorf("Effort = %q, want valid ModelEffort fallback high when AppEffort is engine-invalid", madeFallback.Effort)
		}
	})
}
