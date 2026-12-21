//go:build !node_shard || node_agy

package node

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

// agyRemoteHello is what the Antigravity companion says when it runs as a remote-agent instance
// (integrations/antigravity/companion.mjs --remote-agent): its own runtime id and launcher, agent agy,
// caps.remote_agent and none of the local-only capabilities (assistant_environment, inbox_policy, guest_isolation).
func agyRemoteHello() map[string]any {
	return map[string]any{
		"runtime": "agy-remote", "name": "Antigravity Remote", "agent": "agy", "launcher": "agy-remote",
		"caps": map[string]any{
			"start": true, "send": true, "interrupt": true, "assistant": true, "remote_agent": true,
			"keep_always": true, "readonly": true, "supervision_policy": true,
		},
	}
}

func helloFeatures(t *testing.T, f *fakeRuntime) []string {
	t.Helper()
	raw, _ := f.helloR["features"].([]any)
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// The remote-agent Antigravity instance is a plain external runtime the node puts in the remote posture: it is never
// taken for the built-in agy companion, gets no local environment, command gate or Inbox, and every session it starts
// is latched remote (memory tools, confirmed writes, no always-allow keys).
func TestAgyRemoteRuntimeIsExternalAndLatchesRemote(t *testing.T) {
	n, hub := runtimeNode(t)
	t.Cleanup(func() { n.gates().close() })
	assistantHub(hub)
	host := dialRuntime(t, n, agyRemoteHello())

	features := helloFeatures(t, host)
	for _, want := range []string{"remote_agent", "memory_tools", "assistant_pids", "runtime_pools"} {
		if !slices.Contains(features, want) {
			t.Fatalf("hello features %v lack %q", features, want)
		}
	}
	for _, never := range []string{"assistant_command_gate", "inbox_policy"} {
		if slices.Contains(features, never) {
			t.Fatalf("hello features %v carry %q for a remote agent", features, never)
		}
	}

	const sid = "agyr-conv-1"
	cwd := identity.AssistantDir(n.home)
	host.answer = func(method string, _ json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": map[string]any{"session_id": sid, "cwd": cwd, "status": "idle"}}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	if _, err := nodeCall(t, n, "assistant.send", map[string]any{"launcher": "agy-remote", "cwd": cwd, "text": "hello remote"}); err != nil {
		t.Fatal(err)
	}
	sends := host.got("session.send")
	if len(sends) != 1 || !strings.Contains(string(sends[0]), "memory_read") {
		t.Fatalf("expected the first turn to point the model at memory_read, got %s", sends)
	}
	var sent struct {
		Env map[string]string `json:"env"`
	}
	if err := json.Unmarshal(sends[0], &sent); err != nil {
		t.Fatal(err)
	}
	if len(sent.Env) != 0 {
		t.Fatalf("a remote agent got a local environment: %v", sent.Env)
	}

	st, ok := n.state.get(sid)
	if !ok || !st.RemoteAgent {
		t.Fatalf("session state %+v (ok=%v): want the RemoteAgent latch", st, ok)
	}
	if !n.isRemoteRuntimeSession(sid) {
		t.Fatal("isRemoteRuntimeSession = false for a session of the remote-agent instance")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	h, err := n.runtimeFor(ctx, "session.send", sid)
	if err != nil {
		t.Fatal(err)
	}
	if !h.remoteAgent() || h.assistantEnvironment() || n.isBuiltinAgyRuntime(h) || n.runtimeSupportsInbox(h) {
		t.Fatalf("remoteAgent=%v assistantEnvironment=%v builtinAgy=%v inbox=%v; want true/false/false/false",
			h.remoteAgent(), h.assistantEnvironment(), n.isBuiltinAgyRuntime(h), n.runtimeSupportsInbox(h))
	}

	allow := true
	hub.mu.Lock()
	hub.resolve = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: &allow, Always: true} }
	hub.mu.Unlock()
	var res proto.Resolution
	if err := host.peer.Call(ctx, "interaction.create", map[string]any{"interaction": map[string]any{
		"kind": "permission", "session_id": sid, "tool_name": "WebSearch", "tool_use_id": "agyr-1",
		"always_label": "Always allow WebSearch", "tool_input": map[string]any{"query": "hi"},
	}}, &res); err != nil {
		t.Fatal(err)
	}
	hub.mu.Lock()
	card := hub.asked[len(hub.asked)-1]
	hub.mu.Unlock()
	if len(card.AlwaysKeys) != 0 {
		t.Fatalf("remote agent session got AlwaysKeys=%q, want none", card.AlwaysKeys)
	}
}

// A second, local Antigravity instance (no caps.remote_agent) keeps the local posture next to a remote one: the
// remote latch belongs to the connection that declared it, never to the agent kind.
func TestAgyLocalInstanceNextToRemoteStaysLocal(t *testing.T) {
	n, hub := runtimeNode(t)
	t.Cleanup(func() { n.gates().close() })
	assistantHub(hub)
	dialRuntime(t, n, agyRemoteHello())
	local := dialRuntime(t, n, map[string]any{
		"runtime": "agy-wrap", "name": "Antigravity Wrapped", "agent": "agy", "launcher": "agy-wrap",
		"caps": map[string]any{"start": true, "send": true, "interrupt": true, "assistant": true, "assistant_environment": true},
	})
	features := helloFeatures(t, local)
	if slices.Contains(features, "assistant_command_gate") == false {
		t.Fatalf("local instance features %v lack assistant_command_gate", features)
	}

	const sid = "agywrap-conv-1"
	cwd := identity.AssistantDir(n.home)
	local.answer = func(method string, _ json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": map[string]any{"session_id": sid, "cwd": cwd, "status": "idle"}}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	if _, err := nodeCall(t, n, "assistant.send", map[string]any{"launcher": "agy-wrap", "cwd": cwd, "text": "hello local"}); err != nil {
		t.Fatal(err)
	}
	if st, ok := n.state.get(sid); !ok || st.RemoteAgent {
		t.Fatalf("local session state %+v (ok=%v): must not carry the RemoteAgent latch", st, ok)
	}
	if n.isRemoteRuntimeSession(sid) {
		t.Fatal("a local instance's session was taken for a remote one")
	}
	if sends := local.got("session.send"); len(sends) != 1 || strings.Contains(string(sends[0]), "memory_write") {
		t.Fatalf("local session was pointed at the remote memory tools: %s", sends)
	}
}
