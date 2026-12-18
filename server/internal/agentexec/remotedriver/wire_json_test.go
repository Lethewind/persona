package remotedriver

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// topLevelKeys marshals v and returns the sorted set of top-level JSON keys.
func topLevelKeys(t *testing.T, v any) []string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal %T: %v", v, err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal %s: %v", raw, err)
	}
	return slices.Sorted(maps.Keys(m))
}

func assertKeys(t *testing.T, name string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s top-level keys = %v, want %v", name, got, want)
	}
}

// TestStartWireJSONShape pins session.start to the flat payload the node builds
// in internal/node/runtimes_start.go (params map: cwd/prompt always, then the
// conditional launcher/model/... keys, images) and the SDK StartRequest tags.
// The historical nested {plan:{...},start:{...}} shape is forbidden.
func TestStartWireJSONShape(t *testing.T) {
	// Minimal request: exactly cwd and prompt, no null/empty optional keys.
	assertKeys(t, "start minimal", topLevelKeys(t, startWire{CWD: "/w", Prompt: "hi"}),
		"cwd", "prompt")

	full := startWire{
		CWD:            "/w",
		Prompt:         "hi",
		Launcher:       "traex",
		Model:          "m1",
		PermissionMode: "default",
		Effort:         "high",
		WorkspaceID:    "ws-1",
		Resume:         "sess-old",
		SessionID:      "sess-new",
		AgentType:      "codex",
		ClientMsgID:    "cm-1",
		Images:         []proto.Image{{}},
	}
	assertKeys(t, "start full", topLevelKeys(t, full),
		"agent_type", "client_msg_id", "cwd", "effort", "images", "launcher",
		"model", "permission_mode", "prompt", "resume", "session_id", "workspace_id")

	// The JSON must stay flat: no "plan" or "start" envelope.
	raw, _ := json.Marshal(startWire{CWD: "/w", Prompt: "hi"})
	if containsKey(raw, "plan") || containsKey(raw, "start") {
		t.Fatalf("start wire must not nest plan/start envelopes: %s", raw)
	}
}

func containsKey(raw []byte, key string) bool {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return false
	}
	_, ok := m[key]
	return ok
}

// TestSendWireJSONShape pins session.send to runtimes_calls.go's
// {"session_id","text", images?, client_msg_id?} map and SDK SendRequest.
func TestSendWireJSONShape(t *testing.T) {
	assertKeys(t, "send minimal", topLevelKeys(t, sendWire{SessionID: "s", Text: "hi"}),
		"session_id", "text")

	full := sendWire{SessionID: "s", Text: "hi", ClientMsgID: "cm", Images: []proto.Image{{}}}
	assertKeys(t, "send full", topLevelKeys(t, full),
		"client_msg_id", "images", "session_id", "text")
}

// TestSessionIDWireJSONShape pins interrupt/close/checkpoint to {session_id}.
func TestSessionIDWireJSONShape(t *testing.T) {
	assertKeys(t, "session id", topLevelKeys(t, sessionIDWire{SessionID: "s"}), "session_id")
}

// TestInvokeWireJSONShape pins driver.invoke to the flat
// runtime-sdk-go DriverInvokeRequest tags (protocol.go).
func TestInvokeWireJSONShape(t *testing.T) {
	assertKeys(t, "invoke minimal", topLevelKeys(t, invokeWire{Prompt: "hi"}), "prompt")

	full := invokeWire{Model: "m", Prompt: "hi", System: "sys", Effort: "high", MaxTokens: 128, TimeoutMS: 5000}
	assertKeys(t, "invoke full", topLevelKeys(t, full),
		"effort", "max_tokens", "model", "prompt", "system", "timeout_ms")

	raw, _ := json.Marshal(invokeWire{Prompt: "hi"})
	if containsKey(raw, "plan") || containsKey(raw, "params") {
		t.Fatalf("invoke wire must be flat, no plan/params envelope: %s", raw)
	}
}

// TestResultWireJSONShapes pin the reply envelopes the Driver decodes.
func TestResultWireJSONShapes(t *testing.T) {
	assertKeys(t, "sessionStart result minimal", topLevelKeys(t, sessionStartResultWire{Session: proto.Session{}}),
		"session")
	assertKeys(t, "sessionStart result full", topLevelKeys(t, sessionStartResultWire{
		Session: proto.Session{},
		Instead: &proto.StartInstead{},
	}), "instead", "session")

	assertKeys(t, "send result", topLevelKeys(t, sendResultWire{OK: boolPtr(true), Queued: true, ContextReset: true}),
		"context_reset", "ok", "queued")

	assertKeys(t, "invoke result", topLevelKeys(t, invokeResultWire{OK: false, Model: "m", Text: "t", Error: "e", Code: "c"}),
		"code", "error", "model", "ok", "text")
}
