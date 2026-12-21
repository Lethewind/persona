//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/writeboundary"
)

func TestMainWriteBoundaryClaudeHooks(t *testing.T) {
	n, fh, cwd, repo := newMainWriteBoundaryNode(t, proto.AssistantWriteEnforce)
	handle := func(tool, actualCwd string, input any) string {
		t.Helper()
		raw, _ := json.Marshal(hookInput{HookEventName: "PreToolUse", SessionID: testThread, Cwd: actualCwd, ToolName: tool, ToolUseID: "call_write",
			ToolInput: hookFixturePayload(input), PermissionMode: proto.ModeBypass})
		res, err := n.handleHook(context.Background(), sockRequest{Input: raw})
		if err != nil {
			t.Fatal(err)
		}
		raw, _ = json.Marshal(res)
		return string(raw)
	}
	if err := os.Symlink(repo, filepath.Join(cwd, "out")); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{
		"git clone ./repo ./copy", "git rebase origin/dev && git push -f", "sh -c 'git commit -m x'",
		"echo x > " + filepath.Join(repo, "a.cc"),
	} {
		out := handle("Bash", cwd, map[string]string{"command": command})
		if !strings.Contains(out, `"permissionDecision":"deny"`) ||
			!strings.Contains(out, "agent_send") || !strings.Contains(out, "task_plan") {
			t.Fatalf("%s: %s", command, out)
		}
	}
	for _, command := range []string{"git status", "git log -n 5", "git diff", "gh pr view"} {
		out := handle("Bash", repo, map[string]string{"command": command})
		if strings.Contains(out, `"permissionDecision":"deny"`) {
			t.Fatalf("%s: %s", command, out)
		}
	}
	read := handle("PowerShell", repo, map[string]string{"command": "git status"})
	write := handle("PowerShell", repo, map[string]string{"command": "git checkout main"})
	if read != `{"continue":true}` || !strings.Contains(write, `"permissionDecision":"deny"`) || !strings.Contains(write, "task_plan") {
		t.Fatalf("PowerShell boundary: read=%s write=%s", read, write)
	}
	for _, path := range []string{filepath.Join(repo, "a.cc"), "out/a.cc"} {
		out := handle("edit_file", cwd, map[string]string{"file_path": path})
		if !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "task_plan") {
			t.Fatalf("%s: %s", path, out)
		}
	}
	for _, path := range []string{filepath.Join(cwd, "notes.md"), "memory/notes.md"} {
		out := handle("Edit", cwd, map[string]string{"file_path": path})
		if !strings.Contains(out, `"permissionDecision":"allow"`) {
			t.Fatalf("%s: %s", path, out)
		}
	}
	if out := handle("mcp__larkx__larkx_send", cwd, map[string]string{"text": "hello"}); strings.Contains(out, "deny") {
		t.Fatalf("connector tool reached the local write boundary: %s", out)
	}
	if len(fh.interactions()) != 0 {
		t.Fatalf("enforce unexpectedly asked the owner: %v", fh.interactions())
	}
	n.mu.Lock()
	n.editPolicy(func(c *proto.AssistantLark) { c.WriteBoundary.Mode = proto.AssistantWriteOff })
	n.mu.Unlock()
	if out := handle("Bash", cwd, map[string]string{"command": "git clone ./repo ./copy"}); strings.Contains(out, "deny") {
		t.Fatalf("rollback changed the legacy response %s", out)
	}
	if out := handle("PowerShell", cwd, map[string]string{"command": "git checkout main"}); out != `{"continue":true}` {
		t.Fatalf("rollback changed the legacy PowerShell response: %s", out)
	}
	n.mu.Lock()
	n.editPolicy(func(c *proto.AssistantLark) { c.WriteBoundary.Mode = proto.AssistantWriteEnforce })
	n.mu.Unlock()
	st, _ := n.state.get(testThread)
	st.IsMain = false
	n.state.put(testThread, st)
	if out := handle("Edit", repo, map[string]string{"file_path": "code.go"}); out != "null" {
		t.Fatalf("ordinary Agent write was intercepted: %s", out)
	}
}

func TestMainWriteBoundaryClaudeLaunchProfile(t *testing.T) {
	n, _, cwd, _ := newMainWriteBoundaryNode(t, proto.AssistantWriteOff)
	n.dir = t.TempDir()
	n.bin = filepath.Join(n.dir, "persona-node")
	main := modelExecution{IsMain: true}
	if policy := n.assistantWriteLaunchPolicy(t.Context(), main); !policy.IsZero() {
		t.Fatal("off mode selected an active Claude launch policy")
	}
	legacy := hookSettingsForOS(runtime.GOOS, n.bin, n.dir, true)
	before, _ := json.Marshal(legacy)
	if strings.Contains(string(before), claudeWriteMatcher) {
		t.Fatal("the shared off-mode Claude settings install a new file hook")
	}
	base := filepath.Join(n.dir, "settings.json")
	if err := os.WriteFile(base, before, 0o600); err != nil {
		t.Fatal(err)
	}
	n.mu.Lock()
	n.editPolicy(func(c *proto.AssistantLark) { c.WriteBoundary.Mode = proto.AssistantWriteConfirm })
	n.mu.Unlock()
	profile := n.assistantWriteLaunchPolicy(t.Context(), main)
	if profile.IsZero() || !n.assistantWriteLaunchPolicy(t.Context(), modelExecution{}).IsZero() ||
		!n.assistantWriteLaunchPolicy(t.Context(), modelExecution{IsMain: true, Origin: originInbox}).IsZero() {
		t.Fatal("Claude boundary launch scope is incorrect")
	}
	path, err := n.claudeWriteBoundarySettings(cwd, base)
	if err != nil {
		t.Fatal(err)
	}
	var hookSettings struct {
		Hooks map[string][]struct{ Matcher string } `json:"hooks"`
	}
	changed, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(changed, &hookSettings); err != nil {
		t.Fatal(err)
	}
	if pre := hookSettings.Hooks["PreToolUse"]; len(pre) < 3 || pre[1].Matcher != "Bash" || pre[len(pre)-1].Matcher != claudeWriteMatcher {
		t.Fatalf("expected the legacy hooks and the opt-in file matcher, got %+v", pre)
	}
	unchanged, err := os.ReadFile(base)
	if err != nil || string(unchanged) != string(before) {
		t.Fatalf("shared settings changed: %v", err)
	}
	if _, err := n.claudeWriteBoundarySettings(cwd, `{"disableAllHooks":true}`); err == nil {
		t.Fatal("a profile that disables hooks cannot enforce the write boundary")
	}
	n.mu.Lock()
	n.editPolicy(func(c *proto.AssistantLark) { c.WriteBoundary.Mode = proto.AssistantWriteEnforce })
	n.mu.Unlock()
	if !profile.Equal(n.assistantWriteLaunchPolicy(t.Context(), main)) {
		t.Fatal("the confirm-to-enforce change unnecessarily recycles the Claude process")
	}
	n.mu.Lock()
	n.editPolicy(func(c *proto.AssistantLark) { c.WriteBoundary.OSSandbox = true })
	n.mu.Unlock()
	if profile.Equal(n.assistantWriteLaunchPolicy(t.Context(), main)) {
		t.Fatal("the OS sandbox change reused the previous Claude profile")
	}
}

func TestMainWriteBoundaryCodexApprovalAndConfirm(t *testing.T) {
	n, fh, cwd, repo := newMainWriteBoundaryNode(t, proto.AssistantWriteEnforce)
	p, c, f := newFakeCodex(t, n, cwd)
	p.id, c.threadID, c.turnID = testThread, testThread, "turn-1"
	result := f.request(1, "item/commandExecution/requestApproval", map[string]any{
		"threadId": testThread, "turnId": "turn-1", "itemId": "bash", "command": "git rebase origin/dev && git push -f", "cwd": repo,
	})
	if result["decision"] != "decline" {
		t.Fatalf("bypass accepted a write: %v", result)
	}
	waitFor(t, "guided refusal on Codex turn", func() bool {
		sent := f.sent("turn/steer")
		return len(sent) > 0 && strings.Contains(string(sent[0].Params), "task_plan")
	})
	c.mu.Lock()
	c.files["edit"] = []string{filepath.Join(cwd, "notes.md"), filepath.Join(repo, "a.cc")}
	c.mu.Unlock()
	result = f.request(2, "item/fileChange/requestApproval", map[string]any{
		"threadId": testThread, "turnId": "turn-1", "itemId": "edit",
	})
	if result["decision"] != "decline" {
		t.Fatalf("bypass ignored one of several edited files: %v", result)
	}
	n.mu.Lock()
	n.editPolicy(func(c *proto.AssistantLark) { c.WriteBoundary.Mode = proto.AssistantWriteConfirm })
	n.mu.Unlock()
	fh.mu.Lock()
	fh.answer = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: proto.Bool(true)} }
	fh.mu.Unlock()
	out := autoApproveCheck(t, n, repo, "git commit -m x")
	if out.decision != "allow" {
		t.Fatalf("one-time user confirmation did not reach the command: %v", out)
	}
	if cards := fh.interactions(); len(cards) != 1 || len(cards[0].AlwaysKeys) > 0 || !cards[0].WriteOperation {
		t.Fatalf("wrong confirmation card: %+v", cards)
	}
	invalid := n.fileBoundaryDecision(context.Background(), testThread, repo, "Edit", nil, []string{"a.cc"})
	if invalid.Action() != writeboundary.Confirm || !strings.Contains(invalid.Reason(), "task_plan") {
		t.Fatalf("rollback delegation tool or confirmation is wrong: %s", invalid.Reason())
	}
}

func TestMainWriteBoundaryAntigravityRuntime(t *testing.T) {
	n, hub := runtimeNode(t)
	n.dir = filepath.Join(n.home, ".persona")
	assistantHub(hub)
	companion, conn := dialBuiltinAgyForInbox(t, n, "builtin-write-boundary", nil)
	const thread = "agy-11111111-2222-4333-8444-555555555555"
	cwd := filepath.Join(n.dir, "assistant")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	n.state.put(thread, sessionState{
		Launcher: agyAgent, Cwd: cwd, AppMode: proto.ModeBypass, IsMain: true, RuntimeAssistant: true,
	})
	n.runtimes.setSessions(conn, []proto.Session{
		{SessionID: thread, Agent: agyAgent, Cwd: cwd, Status: proto.StatusWorking, PermissionMode: proto.ModeBypass},
	})
	n.mu.Lock()
	n.editPolicy(func(c *proto.AssistantLark) { c.WriteBoundary.Mode = proto.AssistantWriteEnforce })
	n.setPolicy(n.policyConfig(), time.Now())
	n.mu.Unlock()
	ask := func(tool string, args map[string]any) proto.Resolution {
		t.Helper()
		params := map[string]any{"interaction": map[string]any{
			"id": "ix_" + newUUID()[:16], "session_id": thread, "kind": "permission",
			"tool_name": tool, "tool_input": args, "tool_use_id": newUUID(), "cwd": cwd, "permission_mode": proto.ModeBypass,
		}}
		var res proto.Resolution
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if err := companion.peer.Call(ctx, "interaction.create", params, &res); err != nil {
			t.Fatal(err)
		}
		return res
	}
	refused := []proto.Resolution{
		ask("Write", map[string]any{"file_path": filepath.Join(repo, "code.go")}),
		ask("Bash", map[string]any{"command": "sh -c 'git commit -m x'"}),
		ask("Bash", map[string]any{"command": ""}),
	}
	for _, res := range refused {
		if res.Allow == nil || *res.Allow || res.Reason != assistantWriteBoundaryReason || !strings.Contains(res.Message, "task_plan") {
			t.Fatalf("runtime did not refuse before bypass: %+v", res)
		}
	}
	allowed := []proto.Resolution{
		ask("Write", map[string]any{"file_path": "notes.md"}),
		ask("Bash", map[string]any{"command": "git status"}),
	}
	for _, res := range allowed {
		if res.Allow == nil || !*res.Allow {
			t.Fatalf("runtime refused a safe operation: %+v", res)
		}
	}
	hub.mu.Lock()
	cardCount := len(hub.asked)
	hub.resolve = func(ix proto.Interaction) proto.Resolution {
		return proto.Resolution{Allow: proto.Bool(ix.ToolName == "Write")}
	}
	hub.mu.Unlock()
	if cardCount != 0 {
		t.Fatalf("enforce issued %d approval cards", cardCount)
	}
	n.mu.Lock()
	n.editPolicy(func(c *proto.AssistantLark) { c.WriteBoundary.Mode = proto.AssistantWriteConfirm })
	n.mu.Unlock()
	if res := ask("Write", map[string]any{"file_path": filepath.Join(repo, "confirmed.go")}); res.Allow == nil || !*res.Allow || res.Always {
		t.Fatalf("one-time file approval did not reach the runtime: %+v", res)
	}
	if res := ask("Bash", map[string]any{"command": "git commit -m test"}); res.Allow == nil || *res.Allow || res.Reason != assistantWriteBoundaryReason {
		t.Fatalf("one-time shell denial did not reach the runtime: %+v", res)
	}
	hub.mu.Lock()
	defer hub.mu.Unlock()
	if len(hub.asked) != 2 {
		t.Fatalf("want two one-time approval cards, got %d", len(hub.asked))
	}
	for _, card := range hub.asked {
		if card.SessionID != thread || card.Kind != proto.IxPermission || card.Summary == "" || !card.WriteOperation || len(card.AlwaysKeys) != 0 || card.AlwaysLabel != "" {
			t.Fatalf("unexpected approval card: %+v", card)
		}
	}
}

func TestMainWriteBoundaryAntigravityRefreshesQueuedProfiles(t *testing.T) {
	n, hub := runtimeNode(t)
	n.dir = filepath.Join(n.home, ".persona")
	fr, conn := dialBuiltinAgyForInbox(t, n, "builtin-write-refresh", map[string]any{"assistant_write_profiles": true})
	const mainID, ordinaryID = "agy-main-write-refresh", "agy-ordinary-write-refresh"
	cwd := filepath.Join(n.dir, "assistant")
	for _, id := range []string{mainID, ordinaryID} {
		n.state.put(id, sessionState{Launcher: agyAgent, Cwd: cwd, IsMain: id == mainID, RuntimeAssistant: true})
	}
	n.runtimes.setSessions(conn, []proto.Session{
		{SessionID: mainID, Agent: agyAgent, Cwd: cwd, Status: proto.StatusWorking},
		{SessionID: ordinaryID, Agent: agyAgent, Cwd: cwd, Status: proto.StatusWorking},
	})
	refresh := func(mode proto.AssistantWriteMode) {
		t.Helper()
		hub.mu.Lock()
		hub.answer = func(method string, _ json.RawMessage) (any, error, bool) {
			return proto.AssistantLark{WriteBoundary: proto.AssistantWriteBoundary{Mode: mode}}, nil, method == "assistant.lark"
		}
		hub.mu.Unlock()
		if _, err := n.invalidateAssistantLark(t.Context(), buswire.None{}); err != nil {
			t.Fatal(err)
		}
	}
	read := func(index int, active bool) float64 {
		t.Helper()
		waitFor(t, "trusted runtime write profile", func() bool { return len(fr.got("session.modes")) > index })
		var params map[string]any
		if err := json.Unmarshal(fr.got("session.modes")[index], &params); err != nil {
			t.Fatal(err)
		}
		generation, ok := params["assistant_write_generation"].(float64)
		if !ok || generation <= 0 || params["session_id"] != mainID || params["assistant_write_boundary"] != active || params["permission_mode"] != nil {
			t.Fatalf("unexpected proactive write profile: %v", params)
		}
		return generation
	}
	refresh(proto.AssistantWriteEnforce)
	enabled := read(0, true)
	refresh(proto.AssistantWriteOff)
	if disabled := read(1, false); disabled <= enabled {
		t.Fatalf("stale rollback generation %v <= %v", disabled, enabled)
	}
	if got := fr.got("session.modes"); len(got) != 2 {
		t.Fatalf("ordinary session received a write profile: %v", got)
	}
}
