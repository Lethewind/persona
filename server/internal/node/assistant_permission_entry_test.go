//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestAssistantAlwaysRechecksHub(t *testing.T) {
	n := codexTestNode(t)
	fh := withFakeHub(t, n)
	const session = "55555555-5555-4555-8555-555555555555"
	n.processes.Register(session, "", testProc(agentexec.ProcessStart{ID: session, Agent: "claude"}))
	allowed := true
	fh.answer = func(proto.Interaction) proto.Resolution {
		return proto.Resolution{Allow: &allowed, Always: allowed}
	}
	for i, command := range []string{"ls /tmp", "cat /tmp/settings.json"} {
		fh.mu.Lock()
		allowed = i == 0
		fh.mu.Unlock()
		raw, _ := json.Marshal(hookInput{HookEventName: "PermissionRequest", SessionID: session,
			ToolName: "Bash", ToolUseID: hookwire.ToolUseID(command), ToolInput: hookwire.Payload(`{"command":"` + command + `"}`)})
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		out, err := n.handleHook(ctx, sockRequest{Input: raw, Attempt: "a1"})
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(out)
		want := `"behavior":"allow"`
		if i == 1 {
			want = `"behavior":"deny"`
		}
		if !strings.Contains(string(b), want) || strings.Contains(string(b), "updatedPermissions") {
			t.Fatalf("call %d: %s", i, b)
		}
		cards := fh.interactions()
		if len(cards) != i+1 || !slices.Equal(cards[i].AlwaysKeys, []string{"tool:Bash"}) {
			t.Fatalf("call %d did not consult hub with the existing Bash key: %+v", i, cards)
		}
	}
}

func TestAssistantLarkAlwaysRechecksHub(t *testing.T) {
	n := codexTestNode(t)
	fh := withFakeHub(t, n)
	const session = "66666666-6666-4666-8666-666666666666"
	n.processes.Register(session, "", testProc(agentexec.ProcessStart{ID: session}))
	n.setPolicy(olCfg(), time.Now().Add(time.Hour))
	// A grant cached before the upgrade must not bypass the hub either.
	n.gateAlways.Remember(session, "POST /conversations/*/messages")
	allow := true
	fh.answer = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: &allow, Always: true} }
	ix := proto.Interaction{SessionID: session, ExpiresAt: time.Now().Add(time.Minute)}
	for i, want := range []string{"allow", "deny"} {
		fh.mu.Lock()
		allow = i == 0
		fh.mu.Unlock()
		d, _, err := n.larkCheck(context.Background(), session, t.TempDir(), `ex POST /conversations/7123/messages '{"text":"hello"}'`, ix)
		if err != nil || d != want || len(fh.interactions()) != i+1 {
			t.Fatalf("call %d: decision %q, err %v, cards %d", i, d, err, len(fh.interactions()))
		}
	}
}

func TestAssistantCodexAlwaysStaysAtHub(t *testing.T) {
	n := codexTestNode(t)
	fh := withFakeHub(t, n)
	_, _, f := newFakeCodexOn(t, n, t.TempDir(), agentexec.CodexLink{Thread: testThread, Turn: "turn-1"}, func(s *procNow) { s.ID = testThread })
	fh.answer = func(proto.Interaction) proto.Resolution {
		allow := true
		return proto.Resolution{Allow: &allow, Always: true}
	}
	for i, method := range []string{"item/commandExecution/requestApproval", "item/fileChange/requestApproval", "item/permissions/requestApproval"} {
		res := f.request(i, method, map[string]any{"threadId": testThread, "turnId": "turn-1", "itemId": "item",
			"command": "cat /tmp/settings.json", "grantRoot": "/tmp", "permissions": map[string]any{"network": true}})
		if method == "item/permissions/requestApproval" {
			if res["scope"] != "turn" {
				t.Fatalf("persistent permission scope: %v", res)
			}
		} else if res["decision"] != "accept" {
			t.Fatalf("%s: persistent decision %v", method, res)
		}
	}
}

func TestResetAssistantPermissionsRuntimeNeedsRestart(t *testing.T) {
	n, hub := runtimeNode(t)
	assistantHub(hub)
	host := dialRuntime(t, n, assistantRuntimeHello())
	sid := startedAssistant(t, n, host)
	raw, err := nodeCall(t, n, "assistant.permissions.reset", map[string]any{"session_id": sid})
	if err != nil || !strings.Contains(string(raw), `"restart_required":true`) {
		t.Fatalf("runtime reset must disclose the limitation: %s %v", raw, err)
	}
	if len(host.got("session.close")) != 0 || len(host.got("session.interrupt")) != 0 {
		t.Fatal("runtime interrupted or destroyed instead of reporting the unsupported reset")
	}
}

func TestResetAssistantPermissionsRejectsTerminal(t *testing.T) {
	n := codexTestNode(t)
	if _, err := nodeCall(t, n, "assistant.permissions.reset", map[string]any{"session_id": "88888888-8888-4888-8888-888888888888"}); err == nil {
		t.Fatal("reset accepted a conversation the node does not own")
	}
}

func TestInboxBashOmitsAlwaysKeys(t *testing.T) {
	t.Run("live inbox session omits tool:Bash always_keys", func(t *testing.T) {
		n := codexTestNode(t)
		fh := withFakeHub(t, n)
		const session = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
		cwd := filepath.Join(t.TempDir(), ".persona", "assistant")
		n.processes.Register(session, "", testProc(agentexec.ProcessStart{ID: session, Agent: "claude", Origin: originInbox, Cwd: cwd}))
		yes := true
		fh.answer = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: &yes, Always: true} }

		raw, _ := json.Marshal(hookInput{HookEventName: "PermissionRequest", SessionID: session, Cwd: cwd,
			ToolName: "Bash", ToolUseID: "bash-1", ToolInput: hookwire.Payload(`{"command":"ls /tmp"}`)})
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := n.handleHook(ctx, sockRequest{Input: raw, Attempt: "a1"}); err != nil {
			t.Fatal(err)
		}
		cards := fh.interactions()
		if len(cards) != 1 || len(cards[0].AlwaysKeys) != 0 {
			t.Fatalf("inbox Bash card emitted AlwaysKeys=%q, want none", cards[0].AlwaysKeys)
		}
	})

	t.Run("persisted inbox session omits tool:Bash always_keys after restart", func(t *testing.T) {
		n := codexTestNode(t)
		fh := withFakeHub(t, n)
		const session = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
		cwd := filepath.Join(t.TempDir(), ".persona", "assistant")
		recordtest.Put(n.state, session, recordtest.Row{Launcher: "claude", Cwd: cwd, Origin: originInbox, OriginKnown: true})
		yes := true
		fh.answer = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: &yes} }

		raw, _ := json.Marshal(hookInput{HookEventName: "PermissionRequest", SessionID: session, Cwd: cwd,
			ToolName: "Bash", ToolUseID: "bash-2", ToolInput: hookwire.Payload(`{"command":"grep foo /tmp/a"}`)})
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := n.handleHook(ctx, sockRequest{Input: raw, Attempt: "a2"}); err != nil {
			t.Fatal(err)
		}
		cards := fh.interactions()
		if len(cards) != 1 || len(cards[0].AlwaysKeys) != 0 {
			t.Fatalf("persisted inbox Bash card emitted AlwaysKeys=%q, want none", cards[0].AlwaysKeys)
		}
	})

	t.Run("inbox Edit retains directory-scoped always_keys", func(t *testing.T) {
		n := codexTestNode(t)
		fh := withFakeHub(t, n)
		const session = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
		cwd := filepath.Join(t.TempDir(), ".persona", "assistant")
		targetDir := filepath.Join(t.TempDir(), "notes")
		targetFile := filepath.Join(targetDir, "draft.md")
		n.processes.Register(session, "", testProc(agentexec.ProcessStart{ID: session, Agent: "claude", Origin: originInbox, Cwd: cwd}))
		yes := true
		fh.answer = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: &yes} }

		input, _ := json.Marshal(map[string]string{"file_path": targetFile})
		raw, _ := json.Marshal(hookInput{HookEventName: "PermissionRequest", SessionID: session, Cwd: cwd,
			ToolName: "Edit", ToolUseID: "edit-1", ToolInput: input})
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := n.handleHook(ctx, sockRequest{Input: raw, Attempt: "a3"}); err != nil {
			t.Fatal(err)
		}
		cards := fh.interactions()
		want := []string{"tool:Edit(" + hooks.FileRuleScope("Edit", input) + ")"}
		if len(cards) != 1 || !slices.Equal(cards[0].AlwaysKeys, want) {
			t.Fatalf("inbox Edit card AlwaysKeys=%q, want %q", cards[0].AlwaysKeys, want)
		}
	})

	t.Run("ordinary assistant Bash retains tool:Bash always_keys", func(t *testing.T) {
		n := codexTestNode(t)
		fh := withFakeHub(t, n)
		const session = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
		cwd := filepath.Join(t.TempDir(), ".persona", "assistant")
		n.processes.Register(session, "", testProc(agentexec.ProcessStart{ID: session, Agent: "claude", Cwd: cwd}))
		yes := true
		fh.answer = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: &yes} }

		raw, _ := json.Marshal(hookInput{HookEventName: "PermissionRequest", SessionID: session, Cwd: cwd,
			ToolName: "Bash", ToolUseID: "bash-3", ToolInput: hookwire.Payload(`{"command":"ls /tmp"}`)})
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := n.handleHook(ctx, sockRequest{Input: raw, Attempt: "a4"}); err != nil {
			t.Fatal(err)
		}
		cards := fh.interactions()
		if len(cards) != 1 || !slices.Equal(cards[0].AlwaysKeys, []string{"tool:Bash"}) {
			t.Fatalf("ordinary Bash card AlwaysKeys=%q, want [tool:Bash]", cards[0].AlwaysKeys)
		}
	})

	t.Run("inbox Codex Bash retains exact-command scope", func(t *testing.T) {
		n := codexTestNode(t)
		fh := withFakeHub(t, n)
		_, _, f := newFakeCodexOn(t, n, t.TempDir(), agentexec.CodexLink{Thread: testThread, Turn: "turn-1"}, func(v *procNow) { v.ID = testThread; v.Origin = originInbox })
		yes := true
		fh.answer = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: &yes} }
		_ = f.request(1, "item/commandExecution/requestApproval", map[string]any{"threadId": testThread, "turnId": "turn-1", "itemId": "item-1", "command": "ls /tmp"})
		cards := fh.interactions()
		if len(cards) != 1 || !slices.Equal(cards[0].AlwaysKeys, []string{"codex-command:ls /tmp"}) {
			t.Fatalf("inbox Codex Bash card AlwaysKeys=%q, want [codex-command:ls /tmp]", cards[0].AlwaysKeys)
		}
	})

	t.Run("interaction.create carries origin=inbox hint for first-turn window", func(t *testing.T) {
		n := codexTestNode(t)
		const session = "88888888-8888-4888-8888-888888888885"
		n.processes.Register(session, "", testProc(agentexec.ProcessStart{ID: session, Agent: "claude", Origin: originInbox}))

		n2hR, n2hW := io.Pipe()
		h2nR, h2nW := io.Pipe()
		t.Cleanup(func() { _ = n2hR.Close(); _ = n2hW.Close(); _ = h2nR.Close(); _ = h2nW.Close() })
		peer := rpc.New("n", n2hW)
		n.peer = peer
		hub := rpc.New("h", h2nW)
		var gotOrigin string
		hub.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
			if method == "interaction.create" {
				var p struct {
					Origin string `json:"origin"`
				}
				_ = json.Unmarshal(params, &p)
				gotOrigin = p.Origin
				yes := true
				return proto.Resolution{Allow: &yes}, nil
			}
			return map[string]any{}, nil
		}
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		go func() { _ = peer.Serve(ctx, h2nR) }()
		go func() { _ = hub.Serve(ctx, n2hR) }()

		raw, _ := json.Marshal(hookInput{HookEventName: "PermissionRequest", SessionID: session,
			ToolName: "Bash", ToolUseID: "u-origin", ToolInput: hookwire.Payload(`{"command":"ls /tmp"}`)})
		callCtx, callCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer callCancel()
		if _, err := n.handleHook(callCtx, sockRequest{Input: raw, Attempt: "a1"}); err != nil {
			t.Fatal(err)
		}
		if gotOrigin != originInbox {
			t.Fatalf("interaction.create origin=%q, want %q", gotOrigin, originInbox)
		}
	})
}
