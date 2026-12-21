//go:build !node_shard || node_agy

package node

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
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

func TestAgyPaneModelEffortParity(t *testing.T) {
	t.Run("agyPaneStartModel and agentResumeArgv", func(t *testing.T) {
		withAgyCatalog(t, nil)
		n, _, home := herdrNode(t)
		catalog, _ := fakeAgyModels(t, home)
		writeFile(t, catalog, strings.Join([]string{
			"example-medium\tExample (Medium)",
			"example-high\tExample (High)",
			"example-xhigh\tExample (XHigh)",
			"solo-max\tSolo Max",
			"plain-model\tPlain Model",
		}, "\n")+"\n")
		ctx := withStartHost(t.Context(), proto.EngineHerdr)

		// Lone suffixed catalog model must stay unchanged instead of failing on nonexistent "solo-high".
		if got, err := n.agyPaneStartModel(ctx, agyAgent, "solo-max", "high"); err != nil || got != "solo-max" {
			t.Fatalf("lone suffixed model: got (%q, %v), want (solo-max, nil)", got, err)
		}
		// [1m] window suffix matches catalog variant without [1m] and preserves the window suffix.
		if got, err := n.agyPaneStartModel(ctx, agyAgent, "example-medium[1m]", "high"); err != nil || got != "example-high[1m]" {
			t.Fatalf("1m window variant: got (%q, %v), want (example-high[1m], nil)", got, err)
		}
		// Unsuffixed base model folds into advertised sibling variant.
		if got, err := n.agyPaneStartModel(ctx, agyAgent, "example", "high"); err != nil || got != "example-high" {
			t.Fatalf("unsuffixed base model: got (%q, %v), want (example-high, nil)", got, err)
		}
		// Unsuffixed base model rejects effort absent from its advertised variant group.
		if _, err := n.agyPaneStartModel(ctx, agyAgent, "example", "max"); err == nil || !strings.Contains(err.Error(), `does not offer effort "max"`) {
			t.Fatalf("unsuffixed base model unsupported effort: err = %v, want unavailable error", err)
		}
		// Case-insensitive match returns canonical catalog casing.
		if got, err := n.agyPaneStartModel(ctx, agyAgent, "Example-Medium", "HIGH"); err != nil || got != "example-high" {
			t.Fatalf("case-insensitive variant: got (%q, %v), want (example-high, nil)", got, err)
		}
		// Plain unsuffixed model with no variant group stays unchanged.
		if got, err := n.agyPaneStartModel(ctx, agyAgent, "plain-model", "high"); err != nil || got != "plain-model" {
			t.Fatalf("plain unsuffixed model: got (%q, %v), want (plain-model, nil)", got, err)
		}
		// Unknown suffixed model not present in catalog still fails closed.
		if _, err := n.agyPaneStartModel(ctx, agyAgent, "missing-medium", "high"); err == nil || !strings.Contains(err.Error(), `does not offer effort "high"`) {
			t.Fatalf("unknown suffixed model: err = %v, want unavailable error", err)
		}

		// agentResumeArgv respects cached catalog variant groups: keeps solo-max and folds unsuffixed example.
		const convID = "11111111-2222-4333-8444-555555555511"
		argvSolo, ok := n.agentResumeArgv(agentLaunch{Agent: agyAgent, Launcher: agyAgent, Model: "solo-max", Effort: "high", AgyConversation: convID}, convID)
		if !ok || !strings.Contains(argvSolo[1], "--model solo-max --effort high") {
			t.Fatalf("resume lone suffixed model rewrote ID: %q", argvSolo)
		}
		argvBase, ok := n.agentResumeArgv(agentLaunch{Agent: agyAgent, Launcher: agyAgent, Model: "example", Effort: "high", AgyConversation: convID}, convID)
		if !ok || !strings.Contains(argvBase[1], "--model example-high --effort high") {
			t.Fatalf("resume unsuffixed base model did not fold variant: %q", argvBase)
		}
	})

	t.Run("setAgyPaneModes preserves lone suffixed model ID on effort switch", func(t *testing.T) {
		t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
		withFastModelLook(t)
		n, f, home := herdrNode(t)
		seedAgents(t, n, f, agyTestAgent(agyTestPane, home, agyTestID))
		agyTestFile(t, n.agyDataRoot(), agyTestID, "{\"type\":\"USER_INPUT\",\"content\":\"hi\"}\n")
		n.noteWorkAgent(context.Background(), n.hosts.Get(host.Herdr).(*herdrHost), agyTestPane, agyTestRow, home, agyAgent, agyAgent, "solo-max", "high", agyStartMode(""))

		n.runtimes = newRuntimeRegistry()
		h := n.runtimes.add(nil)
		h.mu.Lock()
		h.hello = runtimeHello{
			Runtime: agyRuntimeID,
			Agent:   agyAgent,
			Launchers: []runtimeLauncher{{
				Name:  agyAgent,
				Agent: agyAgent,
				Models: []proto.AgentModel{
					{ID: "solo-max", Name: "Solo Max", Efforts: []string{"low", "high"}, DefaultEffort: "high"},
				},
			}},
		}
		h.hello.Caps.Start = true
		h.ready = true
		h.mu.Unlock()
		n.runtimes.setSessions(h, normalizeRuntimeSessions(h, []proto.Session{{
			SessionID: agyAgent + "-" + agyTestID, Cwd: home, Model: "solo-max", Status: proto.StatusIdle,
		}}))

		screenText := agySwitchIdleScreen
		f.setScreens(agyTestPane, screenText, screenText)
		f.after(func(c herdrCall) {
			if c.Method == "agent.prompt" && c.Params["text"] == "/effort low" {
				screenText = "> /effort\n  ⎿  Effort set to low\n" + screenText
				f.setScreens(agyTestPane, screenText, screenText)
			}
		})

		if _, err := request(t, n, "session.modes", map[string]any{"session_id": agyTestRow, "effort": "low"}); err != nil {
			t.Fatalf("effort-only switch on solo-max: %v", err)
		}
		row := byID(listSessions(t, n))[agyTestRow]
		if row.Model != "solo-max" || row.Effort != "low" {
			t.Fatalf("after effort switch on solo-max: model=%q effort=%q, want solo-max / low", row.Model, row.Effort)
		}
	})
}
