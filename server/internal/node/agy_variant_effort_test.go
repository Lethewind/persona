package node

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgyRuntimeModelEffortResolution(t *testing.T) {
	n, hub := runtimeNode(t)
	assistantHub(hub)
	hello := assistantRuntimeHello()
	hello["runtime"], hello["agent"], hello["launcher"] = "agy", "agy", "agy"
	hello["caps"] = map[string]any{"start": true, "send": true, "interrupt": true, "assistant": true, "modes": true, "model": true}
	hello["launchers"] = []map[string]any{{
		"name":  "agy",
		"agent": "agy",
		"models": []map[string]any{
			{"id": "gemini-test-neon-low", "name": "Gemini Test Neon (Low)", "efforts": []string{"low", "medium", "high", "xhigh"}, "default_effort": "low"},
			{"id": "gemini-test-neon-medium", "name": "Gemini Test Neon (Medium)", "efforts": []string{"low", "medium", "high", "xhigh"}, "default_effort": "medium"},
			{"id": "gemini-test-neon-high", "name": "Gemini Test Neon (High)", "efforts": []string{"low", "medium", "high", "xhigh"}, "default_effort": "high"},
			{"id": "gemini-test-neon-xhigh", "name": "Gemini Test Neon (Extra High)", "efforts": []string{"low", "medium", "high", "xhigh"}, "default_effort": "xhigh"},
			{"id": "solo-max", "name": "Solo Max"},
			{"id": "gemini-pro-orchestrator-neon", "name": "Orchestrator Neon"},
		},
	}}
	host := dialRuntime(t, n, hello)
	const sid = "agy-11111111-2222-4333-8444-555555555599"
	host.answer = func(method string, params json.RawMessage) (any, error) {
		switch method {
		case "session.start":
			var p map[string]any
			_ = json.Unmarshal(params, &p)
			return map[string]any{"session": map[string]any{
				"session_id": sid, "agent": agyAgent, "launcher": agyAgent,
				"cwd": n.home, "status": proto.StatusIdle, "model": p["model"],
			}}, nil
		case "session.modes":
			return map[string]any{"permission_mode": "default"}, nil
		default:
			return map[string]any{"ok": true}, nil
		}
	}

	// Unit cases on agyRuntimeModelEffort with catalog loaded.
	if m, e := n.agyRuntimeModelEffort("agy", "gemini-test-neon-medium", "xhigh"); m != "gemini-test-neon-xhigh" || e != "" {
		t.Fatalf("catalog suffixed = (%q, %q), want (gemini-test-neon-xhigh, '')", m, e)
	}
	if m, e := n.agyRuntimeModelEffort("agy", "gemini-test-neon", "xhigh"); m != "gemini-test-neon-xhigh" || e != "" {
		t.Fatalf("catalog unsuffixed base = (%q, %q), want (gemini-test-neon-xhigh, '')", m, e)
	}
	if m, e := n.agyRuntimeModelEffort("agy", "solo-max", "xhigh"); m != "solo-max" || e != "xhigh" {
		t.Fatalf("solo model must stay unchanged: got (%q, %q)", m, e)
	}
	if m, e := n.agyRuntimeModelEffort("agy", "gemini-test-neon-medium", "max"); m != "gemini-test-neon-medium" || e != "max" {
		t.Fatalf("unlisted sibling effort must not invent nonexistent ID: got (%q, %q)", m, e)
	}
	if m, e := n.agyRuntimeModelEffort("agy", "gemini-pro-orchestrator-neon", "xhigh"); m != "gemini-pro-orchestrator-neon" || e != "xhigh" {
		t.Fatalf("orchestrator must stay unchanged: got (%q, %q)", m, e)
	}
	if got := agyEffortModel("gemini-test-neon-medium", "auto"); got != "gemini-test-neon-medium" {
		t.Fatalf("agyEffortModel(..., auto) = %q, want unchanged", got)
	}

	// Assistant runtime start + send normalizes misaligned model+effort before calling companion.
	if _, err := nodeCall(t, n, "assistant.send", map[string]any{
		"cwd":      n.home,
		"launcher": "agy",
		"model":    "gemini-test-neon-medium",
		"effort":   "xhigh",
		"text":     "hello",
	}); err != nil {
		t.Fatalf("assistant.send: %v", err)
	}
	starts := host.got("session.start")
	if len(starts) != 1 {
		t.Fatalf("session.start count = %d, want 1", len(starts))
	}
	var startParams map[string]any
	_ = json.Unmarshal(starts[0], &startParams)
	if startParams["model"] != "gemini-test-neon-xhigh" {
		t.Fatalf("start model = %v, want gemini-test-neon-xhigh", startParams["model"])
	}
	if _, hasEffort := startParams["effort"]; hasEffort {
		t.Fatalf("start effort = %v, want omitted", startParams["effort"])
	}
	sends := host.got("session.send")
	if len(sends) != 1 {
		t.Fatalf("session.send count = %d, want 1", len(sends))
	}
	var sendParams map[string]any
	_ = json.Unmarshal(sends[0], &sendParams)
	if sendParams["model"] != "gemini-test-neon-xhigh" {
		t.Fatalf("send model = %v, want gemini-test-neon-xhigh", sendParams["model"])
	}
	if _, hasEffort := sendParams["effort"]; hasEffort {
		t.Fatalf("send effort = %v, want omitted", sendParams["effort"])
	}

	// session.modes on a non-assistant agy runtime session also folds model+effort into the concrete sibling variant.
	const extSID = "agy-11111111-2222-4333-8444-555555555598"
	_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{
		"session_id": extSID, "agent": agyAgent, "launcher": agyAgent, "cwd": n.home, "status": proto.StatusIdle,
		"capabilities": map[string]any{"model": true, "modes": true},
	}}})
	waitFor(t, "agy session listed", func() bool {
		_, ok := listed(t, n)[extSID]
		return ok
	})
	if _, err := nodeCall(t, n, "session.modes", map[string]any{
		"session_id": extSID,
		"model":      "gemini-test-neon-medium",
		"effort":     "xhigh",
	}); err != nil {
		t.Fatalf("session.modes: %v", err)
	}
	modes := host.got("session.modes")
	if len(modes) != 1 {
		t.Fatalf("session.modes count = %d, want 1", len(modes))
	}
	var modeParams map[string]any
	_ = json.Unmarshal(modes[0], &modeParams)
	if modeParams["model"] != "gemini-test-neon-xhigh" || modeParams["effort"] != "" {
		t.Fatalf("session.modes params = %+v, want model=gemini-test-neon-xhigh effort=''", modeParams)
	}

	// Non-assistant runtimeStartOn folds model+effort too (independent of whether agy CLI exists on host PATH).
	h := n.runtimeOf("agy")
	if h == nil {
		t.Fatal("missing agy runtime connection")
	}
	if _, _, err := n.runtimeStartOn(context.Background(), h, runtimeStartParams{
		Cwd:      n.home,
		Launcher: "agy",
		Model:    "gemini-test-neon-medium",
		Effort:   "high",
		Prompt:   "run",
	}); err != nil {
		t.Fatalf("runtimeStartOn: %v", err)
	}
	starts = host.got("session.start")
	if len(starts) != 2 {
		t.Fatalf("session.start count = %d, want 2", len(starts))
	}
	var start2 map[string]any
	_ = json.Unmarshal(starts[1], &start2)
	if start2["model"] != "gemini-test-neon-high" {
		t.Fatalf("runtimeStart model = %v, want gemini-test-neon-high", start2["model"])
	}
	if _, hasEffort := start2["effort"]; hasEffort {
		t.Fatalf("runtimeStart effort = %v, want omitted", start2["effort"])
	}
}
