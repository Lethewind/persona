//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/writeboundary"
	"github.com/nwverse/persona/server/internal/writeboundary/ossandbox"
)

func setWriteBoundary(n *Node, m proto.AssistantWriteMode, sb bool, roots ...string) {
	n.editPolicy(func(c *proto.AssistantLark) {
		c.WriteBoundary = proto.AssistantWriteBoundary{Mode: m, OSSandbox: sb, WritableRoots: roots}
	})
}

func TestMainWriteBoundaryClaudeHooks(t *testing.T) {
	n, fh, cwd, repo := newMainWriteBoundaryNode(t, proto.AssistantWriteEnforce)
	handle := func(tool, actualCwd string, input any) string {
		t.Helper()
		raw, _ := json.Marshal(hookInput{HookEventName: "PreToolUse", SessionID: testThread, Cwd: actualCwd, ToolName: tool, ToolUseID: "call_write", ToolInput: hookFixturePayload(input), PermissionMode: proto.ModeBypass})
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
	for _, tc := range []struct{ tool, cmd string }{{"Bash", "echo x > " + filepath.Join(repo, "a.cc")}, {"PowerShell", "Set-Content -Path a.txt -Value x"}} {
		if out := handle(tc.tool, repo, map[string]string{"command": tc.cmd}); !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "task_plan") {
			t.Fatalf("unconfined %s: %s", tc.tool, out)
		}
	}
	defer ossandbox.SetSupportedForTest(func() bool { return true })()
	extraA, extraB := t.TempDir(), t.TempDir()
	setWriteBoundary(n, proto.AssistantWriteEnforce, true, extraA, extraB)
	n.mu.Lock()
	n.processes.Register(testThread, "", &assistantProc{id: testThread, agent: "claude", writeLaunchPolicy: proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce, OSSandbox: true, WritableRoots: []string{extraA, extraB}}, exited: make(chan struct{})})
	n.mu.Unlock()
	if out, ps := handle("Bash", repo, map[string]string{"command": "git clone ./repo ./copy"}), handle("PowerShell", repo, map[string]string{"command": "Get-Location"}); strings.Contains(out, `"permissionDecision":"deny"`) || ps != `{"continue":true}` {
		t.Fatalf("confined shell: %s / %s", out, ps)
	}
	setWriteBoundary(n, proto.AssistantWriteEnforce, true, extraA)
	outDeny, psDeny := handle("Bash", repo, map[string]string{"command": "git clone ./repo ./copy"}), handle("PowerShell", repo, map[string]string{"command": "Get-Location"})
	setWriteBoundary(n, proto.AssistantWriteConfirm, true, extraA)
	dConfirm := n.fileBoundaryDecision(context.Background(), testThread, repo, "Bash", []byte(`{"command":"git status"}`), nil)
	setWriteBoundary(n, proto.AssistantWriteEnforce, false)
	if !strings.Contains(outDeny, `"permissionDecision":"deny"`) || !strings.Contains(psDeny, `"permissionDecision":"deny"`) || dConfirm.Action() != writeboundary.Confirm {
		t.Fatalf("tightened roots did not fail closed for stale Claude sandbox: %s / %s / %+v", outDeny, psDeny, dConfirm)
	}
	for _, tc := range []struct{ tool, path, want, extra string }{
		{"edit_file", filepath.Join(repo, "a.cc"), `"permissionDecision":"deny"`, "task_plan"},
		{"edit_file", "out/a.cc", `"permissionDecision":"deny"`, "task_plan"},
		{"Edit", filepath.Join(cwd, "notes.md"), `"permissionDecision":"allow"`, ""},
		{"Edit", "memory/notes.md", `"permissionDecision":"allow"`, ""},
	} {
		if out := handle(tc.tool, cwd, map[string]string{"file_path": tc.path}); !strings.Contains(out, tc.want) || (tc.extra != "" && !strings.Contains(out, tc.extra)) {
			t.Fatalf("%s %s: %s", tc.tool, tc.path, out)
		}
	}
	if out := handle("mcp__larkx__larkx_send", cwd, map[string]string{"text": "hello"}); strings.Contains(out, "deny") || len(fh.interactions()) != 0 {
		t.Fatalf("connector tool or enforce card unexpected: %s %v", out, fh.interactions())
	}
	setWriteBoundary(n, proto.AssistantWriteOff, false)
	if out, ps := handle("Edit", repo, map[string]string{"file_path": filepath.Join(repo, "a.cc")}), handle("PowerShell", repo, map[string]string{"command": "Set-Content -Path a.txt -Value x"}); strings.Contains(out, "deny") || ps != `{"continue":true}` {
		t.Fatalf("rollback changed legacy response: %s / %s", out, ps)
	}
	setWriteBoundary(n, proto.AssistantWriteEnforce, false)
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
	before, _ := json.Marshal(hookSettingsForOS(runtime.GOOS, n.bin, n.dir, true))
	base := filepath.Join(n.dir, "settings.json")
	if !n.assistantWriteLaunchPolicy(t.Context(), main).IsZero() || strings.Contains(string(before), claudeWriteMatcher) || os.WriteFile(base, before, 0o600) != nil {
		t.Fatal("off-mode Claude launch setup failed")
	}
	setWriteBoundary(n, proto.AssistantWriteConfirm, false)
	profile := n.assistantWriteLaunchPolicy(t.Context(), main)
	path, err := n.claudeWriteBoundarySettings(cwd, base)
	if err != nil || profile.IsZero() || !n.assistantWriteLaunchPolicy(t.Context(), modelExecution{}).IsZero() || !n.assistantWriteLaunchPolicy(t.Context(), modelExecution{IsMain: true, Origin: originInbox}).IsZero() {
		t.Fatalf("Claude boundary launch scope or settings failed: %v", err)
	}
	var hookSettings struct {
		Hooks map[string][]struct{ Matcher string }
	}
	changed, err1 := os.ReadFile(path)
	unchanged, err2 := os.ReadFile(base)
	if err1 != nil || json.Unmarshal(changed, &hookSettings) != nil || err2 != nil || string(unchanged) != string(before) {
		t.Fatalf("settings read/diff failed: %v / %v", err1, err2)
	}
	if pre := hookSettings.Hooks["PreToolUse"]; len(pre) < 3 || pre[1].Matcher != "Bash" || pre[len(pre)-1].Matcher != claudeWriteMatcher {
		t.Fatalf("expected legacy hooks and file matcher, got %+v", pre)
	}
	if _, err := n.claudeWriteBoundarySettings(cwd, `{"disableAllHooks":true}`); err == nil {
		t.Fatal("a profile that disables hooks cannot enforce the write boundary")
	}
	setWriteBoundary(n, proto.AssistantWriteEnforce, false)
	same := profile.Equal(n.assistantWriteLaunchPolicy(t.Context(), main))
	setWriteBoundary(n, proto.AssistantWriteEnforce, true)
	if !same || profile.Equal(n.assistantWriteLaunchPolicy(t.Context(), main)) {
		t.Fatalf("Claude profile transition failed: confirm->enforce=%v osSandboxChanged", same)
	}
}
func TestMainWriteBoundaryCodexApprovalAndConfirm(t *testing.T) {
	n, _, cwd, repo := newMainWriteBoundaryNode(t, proto.AssistantWriteEnforce)
	p, c, f := newFakeCodex(t, n, cwd)
	p.id, c.threadID, c.turnID = testThread, testThread, "turn-1"
	c.mu.Lock()
	c.files["edit"] = []string{filepath.Join(cwd, "notes.md"), filepath.Join(repo, "a.cc")}
	c.mu.Unlock()
	if result := f.request(2, "item/fileChange/requestApproval", map[string]any{"threadId": testThread, "turnId": "turn-1", "itemId": "edit"}); result["decision"] != "decline" {
		t.Fatalf("bypass ignored one of several edited files: %v", result)
	}
	waitFor(t, "guided refusal on Codex turn", func() bool {
		sent := f.sent("turn/steer")
		return len(sent) > 0 && strings.Contains(string(sent[0].Params), "task_plan")
	})
	setWriteBoundary(n, proto.AssistantWriteConfirm, false)
	if invalid := n.fileBoundaryDecision(context.Background(), testThread, repo, "Edit", nil, []string{"a.cc"}); invalid.Action() != writeboundary.Confirm || !strings.Contains(invalid.Reason(), "task_plan") {
		t.Fatalf("rollback delegation tool or confirmation is wrong: %s", invalid.Reason())
	}
}

func TestMainWriteBoundaryAntigravityRuntime(t *testing.T) {
	n, hub := runtimeNode(t)
	n.dir = filepath.Join(n.home, ".persona")
	assistantHub(hub)
	companion, conn := dialBuiltinAgyForInbox(t, n, "builtin-write-boundary", map[string]any{"assistant_write_boundary": true, "assistant_write_profiles": true, "queue_send_now": true, "steer": true})
	const thread = "agy-11111111-2222-4333-8444-555555555555"
	cwd, repo := filepath.Join(n.dir, "assistant"), t.TempDir()
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	n.state.put(thread, sessionState{Launcher: agyAgent, Cwd: cwd, AppMode: proto.ModeBypass, IsMain: true, RuntimeAssistant: true})
	n.runtimes.setSessions(conn, []proto.Session{{SessionID: thread, Agent: agyAgent, Cwd: cwd, Status: proto.StatusWorking, PermissionMode: proto.ModeBypass}})
	n.editPolicy(func(c *proto.AssistantLark) { c.WriteBoundary.Mode = proto.AssistantWriteEnforce })
	n.setPolicy(n.policyConfig(), time.Now())
	ask := func(tool string, args map[string]any) proto.Resolution {
		t.Helper()
		var res proto.Resolution
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if err := companion.peer.Call(ctx, "interaction.create", map[string]any{"interaction": map[string]any{"id": "ix_" + newUUID()[:16], "session_id": thread, "kind": "permission", "tool_name": tool, "tool_input": args, "tool_use_id": newUUID(), "cwd": cwd, "permission_mode": proto.ModeBypass}}, &res); err != nil {
			t.Fatal(err)
		}
		return res
	}
	askBash := func() proto.Resolution { return ask("Bash", map[string]any{"command": "git status"}) }
	for _, res := range []proto.Resolution{ask("Write", map[string]any{"file_path": filepath.Join(repo, "code.go")}), ask("Bash", map[string]any{"command": "sh -c 'git commit -m x'"}), ask("run_command", map[string]any{"command": "echo x > out.txt"})} {
		if res.Allow == nil || *res.Allow || res.Reason != assistantWriteBoundaryReason || !strings.Contains(res.Message, "task_plan") {
			t.Fatalf("runtime did not refuse before bypass: %+v", res)
		}
	}
	if res := ask("Write", map[string]any{"file_path": "notes.md"}); res.Allow == nil || !*res.Allow {
		t.Fatalf("runtime refused safe write: %+v", res)
	}
	if runtime.GOOS != "windows" {
		n.bin = filepath.Join(n.dir, "persona-node")
		defer ossandbox.SetSupportedForTest(func() bool { return true })()
		extraA, extraB := t.TempDir(), t.TempDir()
		setWriteBoundary(n, proto.AssistantWriteEnforce, true, extraA, extraB)
		activeKey := func() string {
			cfg, _, _ := n.policy.Snapshot().Boundary()
			return writeboundary.ConfinementKey(n.home, !cfg.IsZero(), cfg.OSSandbox, n.writeBoundaryRoots(cfg, cwd))
		}
		confined := func() bool {
			k := n.writeBoundaryConfinementKey(t.Context(), thread, cwd)
			return k != "" && k == activeKey()
		}
		send := func(ctx context.Context, id, text string) error {
			_, err := n.assistantSendRuntime(context.WithValue(ctx, runtimeMainConversationKey{}, true), conn, id, cwd, agyAgent, text, nil, proto.ModeBypass, true, false, false, "", true, nil, 0)
			return err
		}
		notifyWorker := func(pid int, sandboxed bool, key string) {
			t.Helper()
			pids, sb, profs, want := map[string]int{}, map[string]bool{}, map[string]string{}, ""
			if pid > 0 {
				pids[thread] = pid
			}
			if sandboxed {
				sb[thread], profs[thread] = true, key
				if pid > 0 && n.policy.Snapshot().Config().WriteBoundary.OSSandbox {
					want = key
				}
			}
			_ = companion.peer.Notify("runtime.assistant_pids", map[string]any{"pids": pids, "write_sandboxed": sb, "write_profiles": profs})
			waitFor(t, "writeSandboxed sync", func() bool { return n.writeBoundaryConfinementKey(t.Context(), thread, cwd) == want })
		}
		if err := send(t.Context(), thread, ""); err != nil || confined() || askBash().Reason != assistantWriteBoundaryReason {
			t.Fatalf("no-input prepare confined worker: err=%v", err)
		}
		allowSend, inSend, releaseSend, done := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan error, 1)
		var modesFailed atomic.Int32
		var sendReply any
		setRuntimeAnswer(companion, func(m string, _ json.RawMessage) (any, error) {
			switch {
			case m == "session.modes":
				modesFailed.Add(1)
				return nil, errors.New("modes failed")
			case sendReply != nil && m == "session.send":
				return sendReply, nil
			case sendReply != nil:
				return map[string]any{"sent": true}, nil
			case m != "session.start" && m != "session.send":
				return map[string]any{"ok": true}, nil
			}
			select {
			case <-allowSend:
			default:
				return nil, errors.New("rpc failed")
			}
			select {
			case <-inSend:
				return map[string]any{"queued": true}, nil
			default:
				close(inSend)
				<-releaseSend
				return map[string]any{"ok": true}, nil
			}
		})
		cancelled, cancel := context.WithCancel(t.Context())
		cancel()
		for _, err := range []error{send(t.Context(), "", "hi"), send(cancelled, thread, "hi"), send(t.Context(), thread, "hi")} {
			if err == nil || confined() {
				t.Fatalf("failed start/send confined worker: err=%v", err)
			}
		}
		close(allowSend)
		go func() { done <- send(t.Context(), thread, "hi") }()
		<-inSend
		if confined() || send(t.Context(), thread, "hi") != nil || confined() {
			t.Fatal("in-flight or queued send confined worker before delivery")
		}
		close(releaseSend)
		if err, res := <-done, askBash(); err != nil || !confined() || res.Allow == nil || !*res.Allow {
			t.Fatalf("delivered sandboxed send did not confine worker: err=%v res=%+v", err, res)
		}
		wideKey := activeKey()
		setWriteBoundary(n, proto.AssistantWriteEnforce, true, extraA)
		n.refreshRuntimeWriteProfiles(n.policy.Snapshot().Config().WriteBoundary, 99)
		notifyWorker(4201, true, wideKey)
		if res := askBash(); modesFailed.Load() == 0 || confined() || res.Reason != assistantWriteBoundaryReason {
			t.Fatalf("stale wide profile bypassed tightened enforce policy after failed modes refresh: modes=%d res=%+v", modesFailed.Load(), res)
		}
		setWriteBoundary(n, proto.AssistantWriteConfirm, true, extraA)
		dConfirm := n.fileBoundaryDecision(t.Context(), thread, cwd, "Bash", []byte(`{"command":"git status"}`), nil)
		setWriteBoundary(n, proto.AssistantWriteEnforce, true, extraA)
		notifyWorker(4201, false, "")
		sendReply = map[string]any{"ok": true}
		errSteer := send(withRuntimeInterject(t.Context(), true), thread, "steer")
		sendReply = map[string]any{"queued": true}
		if errQ := send(t.Context(), thread, "queued"); dConfirm.Action() != writeboundary.Confirm || errSteer != nil || errQ != nil || confined() || askBash().Reason != assistantWriteBoundaryReason {
			t.Fatalf("confirm/steer/queued sandboxed send failed: %+v / %v / %v", dConfirm, errSteer, errQ)
		}
		tightKey := activeKey()
		notifyWorker(4202, true, tightKey)
		if res := askBash(); !confined() || res.Allow == nil || !*res.Allow {
			t.Fatalf("activated queued sandboxed worker refused Bash: %+v", res)
		}
		notifyWorker(0, false, "")
		_, errNow := nodeCall(t, n, "session.queue.send_now", map[string]any{"session_id": thread})
		preNow := confined()
		notifyWorker(4203, true, tightKey)
		if res := askBash(); errNow != nil || preNow || !confined() || res.Allow == nil || !*res.Allow {
			t.Fatalf("send_now sandboxed worker failed: err=%v pre=%v res=%+v", errNow, preNow, res)
		}
		setRuntimeAnswer(companion, nil)
		setWriteBoundary(n, proto.AssistantWriteEnforce, false)
		errOff := send(t.Context(), thread, "hi")
		notifyWorker(4203, true, tightKey)
		if res := askBash(); errOff != nil || confined() || res.Reason != assistantWriteBoundaryReason {
			t.Fatalf("unsandboxed send or stale report bypassed policy: err=%v res=%+v", errOff, res)
		}
	}
	hub.mu.Lock()
	cardCount := len(hub.asked)
	hub.resolve = func(ix proto.Interaction) proto.Resolution {
		return proto.Resolution{Allow: proto.Bool(ix.ToolName == "Write")}
	}
	hub.mu.Unlock()
	setWriteBoundary(n, proto.AssistantWriteConfirm, false)
	if res := ask("Write", map[string]any{"file_path": filepath.Join(repo, "confirmed.go")}); cardCount != 0 || res.Allow == nil || !*res.Allow || res.Always {
		t.Fatalf("enforce cards=%d or one-time approval failed: %+v", cardCount, res)
	}
	hub.mu.Lock()
	defer hub.mu.Unlock()
	if len(hub.asked) != 1 || hub.asked[0].SessionID != thread || hub.asked[0].Kind != proto.IxPermission || hub.asked[0].Summary == "" || !hub.asked[0].WriteOperation || len(hub.asked[0].AlwaysKeys) != 0 || hub.asked[0].AlwaysLabel != "" {
		t.Fatalf("unexpected approval card: %+v", hub.asked)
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
	n.runtimes.setSessions(conn, []proto.Session{{SessionID: mainID, Agent: agyAgent, Cwd: cwd, Status: proto.StatusWorking}, {SessionID: ordinaryID, Agent: agyAgent, Cwd: cwd, Status: proto.StatusWorking}})
	refresh := func(index int, mode proto.AssistantWriteMode, active bool) float64 {
		t.Helper()
		hub.mu.Lock()
		hub.answer = func(method string, _ json.RawMessage) (any, error, bool) {
			return proto.AssistantLark{WriteBoundary: proto.AssistantWriteBoundary{Mode: mode}}, nil, method == "assistant.lark"
		}
		hub.mu.Unlock()
		if _, err := n.invalidateAssistantLark(t.Context(), buswire.None{}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "trusted runtime write profile", func() bool { return len(fr.got("session.modes")) > index })
		var params map[string]any
		err := json.Unmarshal(fr.got("session.modes")[index], &params)
		generation, ok := params["assistant_write_generation"].(float64)
		if err != nil || !ok || generation <= 0 || params["session_id"] != mainID || params["assistant_write_boundary"] != active || params["permission_mode"] != nil {
			t.Fatalf("unexpected proactive write profile: err=%v params=%v", err, params)
		}
		return generation
	}
	enabled := refresh(0, proto.AssistantWriteEnforce, true)
	if disabled := refresh(1, proto.AssistantWriteOff, false); disabled <= enabled || len(fr.got("session.modes")) != 2 {
		t.Fatalf("stale rollback generation %v <= %v or unexpected modes %v", disabled, enabled, fr.got("session.modes"))
	}
}
