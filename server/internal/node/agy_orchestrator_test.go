//go:build !node_shard || node_agy

package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func agyOrchestratorFixtureCatalog() []proto.AgentModel {
	return []proto.AgentModel{
		{ID: "gemini-4-neon-high", Name: "Gemini 4 Neon (High)", Efforts: []string{"high", "xhigh"}, DefaultEffort: "high"},
		{ID: "gemini-4-neon-xhigh", Name: "Gemini 4 Neon (XHigh)", Efforts: []string{"high", "xhigh"}, DefaultEffort: "xhigh"},
		{ID: "gemini-4-hydrogen-medium", Name: "Gemini 4 Hydrogen (Medium)", Efforts: []string{"medium", "high"}, DefaultEffort: "medium"},
		{ID: "gemini-4-hydrogen-high", Name: "Gemini 4 Hydrogen (High)", Efforts: []string{"medium", "high"}, DefaultEffort: "high"},
		{
			ID:   "gemini-pro-orchestrator-neon",
			Name: "Orchestrator (Neon)",
			Orchestrator: &proto.OrchestratorSpec{
				DefaultPlanner:  "gemini-4-neon-high",
				DefaultExecutor: "gemini-4-hydrogen-high",
			},
		},
	}
}

func TestAgyOwnerSendPreservesOrchestratorChoice(t *testing.T) {
	for _, assistant := range []bool{true, false} {
		name := "agent"
		if assistant {
			name = "assistant"
		}
		t.Run(name, func(t *testing.T) {
			n, hub := runtimeNode(t)
			assistantHub(hub)
			hello := agyCompanionHello()
			hello["caps"].(map[string]any)["model"] = true
			companion := dialRuntime(t, n, hello)
			const sid = "agy-11111111-2222-4333-8444-555555555555"
			n.state.put(sid, sessionState{Cwd: n.home, Launcher: agyAgent, RuntimeAssistant: assistant})
			if err := companion.peer.Notify("runtime.sessions", map[string]any{"sessions": []proto.Session{{
				SessionID: sid, Cwd: n.home, Status: proto.StatusIdle, Model: "gemini-pro-orchestrator-neon",
			}}}); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "Antigravity session listed", func() bool { _, ok := listed(t, n)[sid]; return ok })

			roles := &proto.OrchestratorConfig{Planner: "gemini-4-neon-xhigh", Executor: "gemini-4-hydrogen-medium"}
			if _, err := nodeCall(t, n, "session.send", map[string]any{
				"session_id": sid, "text": "Continue", "model": "gemini-4-neon-high", "orchestrator": roles,
			}); rpcCode(err) != "orchestrator_requires_orchestrator_model" {
				t.Fatalf("incompatible model error = %v", err)
			}
			choices := []struct {
				model string
				roles *proto.OrchestratorConfig
			}{
				{model: "gemini-pro-orchestrator-neon"},
				{model: "gemini-pro-orchestrator-neon", roles: roles},
				{roles: roles}, // Use the session's existing base model.
			}
			for _, choice := range choices {
				params := map[string]any{"session_id": sid, "text": "Continue"}
				if choice.model != "" {
					params["model"] = choice.model
				}
				if choice.roles != nil {
					params["orchestrator"] = choice.roles
				}
				if _, err := nodeCall(t, n, "session.send", params); err != nil {
					t.Fatal(err)
				}
			}
			sends := companion.got("session.send")
			if len(sends) != len(choices) {
				t.Fatalf("companion sends = %d, want %d", len(sends), len(choices))
			}
			for i, choice := range choices {
				var sent struct {
					Orchestrator *proto.OrchestratorConfig `json:"orchestrator"`
				}
				if err := json.Unmarshal(sends[i], &sent); err != nil {
					t.Fatal(err)
				}
				if !sent.Orchestrator.Equal(choice.roles) {
					t.Errorf("companion send %d roles = %+v, want %+v", i+1, sent.Orchestrator, choice.roles)
				}
			}
		})
	}
}

func TestAgyLauncherOrchestratorCheckUsesOwningRuntime(t *testing.T) {
	n, _ := runtimeNode(t)
	companion := dialRuntime(t, n, agyCompanionHello())
	const sid = "agy-11111111-2222-4333-8444-555555555551"
	if err := companion.peer.Notify("runtime.sessions", map[string]any{
		"sessions": []proto.Session{{SessionID: sid, Status: proto.StatusIdle}},
	}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "Antigravity session listed", func() bool { _, ok := listed(t, n)[sid]; return ok })

	const method = "launchers.orchestrator.check"
	companion.mu.Lock()
	companion.answer = func(m string, _ json.RawMessage) (any, error) {
		return map[string]bool{"orchestrator_checked": m == method}, nil
	}
	companion.mu.Unlock()
	for _, session := range []string{sid + "-other", sid} {
		raw, err := nodeCall(t, n, "launchers.model.check", map[string]any{
			"name": agyAgent, "purpose": "assistant", "session_id": session,
			"orchestrator": map[string]string{"executor": "gemini-helium-high"},
		})
		var result struct {
			Checked bool `json:"orchestrator_checked"`
		}
		if err != nil || json.Unmarshal(raw, &result) != nil || result.Checked != (session == sid) {
			t.Fatalf("owner check %q: %s, %v", session, raw, err)
		}
	}
	if got := len(companion.got(method)); got != 1 {
		t.Fatalf("got %d checks, want only the owning session", got)
	}
}

func TestAgyCatalogOrchestratorSpecAndLocalDefault(t *testing.T) {
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	models := agyOrchestratorFixtureCatalog()
	n, home := testNode(t)
	writeFile(t, filepath.Join(home, ".gemini", "antigravity-cli", "settings.json"), `{
  "model": "Orchestrator (Neon)",
  "orchestrator": {
    "planner": "Gemini 4 Neon (XHigh)",
    "executor": "Gemini 4 Hydrogen (Medium)"
  }
}`)
	def := n.localCLIDefault(agyAgent, "agy", models)
	if def == nil || def.Model != "gemini-pro-orchestrator-neon" || def.ModelName != "Orchestrator (Neon)" ||
		def.Effort != "" || def.Orchestrator == nil ||
		def.Orchestrator.Planner != "gemini-4-neon-xhigh" ||
		def.Orchestrator.Executor != "gemini-4-hydrogen-medium" {
		t.Fatalf("unexpected localCLIDefault: %+v", def)
	}
}

func TestAgySettingsOrchestratorOptionsValidationAndCleanup(t *testing.T) {
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	n, _ := runtimeNode(t)
	hello := paseoEngineHello()
	hello["runtime"], hello["agent"], hello["launcher"] = agyAgent, agyAgent, agyAgent
	hello["launchers"] = []map[string]any{{
		"name":  agyAgent,
		"agent": agyAgent,
		"models": []map[string]any{
			{"id": "gemini-4-neon-xhigh", "name": "Gemini 4 Neon (XHigh)"},
			{"id": "gemini-4-hydrogen-medium", "name": "Gemini 4 Hydrogen (Medium)"},
			{
				"id":   "gemini-pro-orchestrator-neon",
				"name": "Orchestrator (Neon)",
				"orchestrator": map[string]any{
					"default_planner":  "gemini-4-neon-xhigh",
					"default_executor": "gemini-4-hydrogen-medium",
				},
			},
		},
	}}
	_ = dialRuntime(t, n, hello)

	settings, err := n.getAgySettings()
	if err != nil {
		t.Fatalf("getAgySettings: %v", err)
	}
	byKey := map[string]ClaudeSetting{}
	for _, s := range settings {
		byKey[s.Key] = s
	}
	for _, key := range []string{"orchestrator.planner", "orchestrator.executor"} {
		st, ok := byKey[key]
		if !ok || st.Type != "enum" {
			t.Fatalf("setting %s = %+v, want enum", key, st)
		}
		if !slices.Contains(st.Options, "Gemini 4 Neon (XHigh)") || !slices.Contains(st.Options, "Gemini 4 Hydrogen (Medium)") {
			t.Fatalf("setting %s missing role options: %v", key, st.Options)
		}
		if slices.Contains(st.Options, "Orchestrator (Neon)") || slices.Contains(st.Options, "gemini-pro-orchestrator-neon") {
			t.Fatalf("setting %s must exclude recursive orchestrator option: %v", key, st.Options)
		}
	}

	// Rejects recursive orchestrator selection by ID and by Display Name.
	if err := n.setAgySetting("orchestrator.planner", "gemini-pro-orchestrator-neon"); err == nil {
		t.Fatal("expected setAgySetting to reject recursive orchestrator ID")
	}
	if err := n.setAgySetting("orchestrator.executor", "Orchestrator (Neon)"); err == nil {
		t.Fatal("expected setAgySetting to reject recursive orchestrator display name")
	}

	// Accepts model ID and stores canonical Display Name in settings.json.
	if err := n.setAgySetting("orchestrator.planner", "gemini-4-neon-xhigh"); err != nil {
		t.Fatalf("setAgySetting planner: %v", err)
	}
	if err := n.setAgySetting("orchestrator.executor", "Gemini 4 Hydrogen (Medium)"); err != nil {
		t.Fatalf("setAgySetting executor: %v", err)
	}
	raw, err := os.ReadFile(n.agyConfigPath())
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}
	orchMap, _ := parsed["orchestrator"].(map[string]any)
	if orchMap["planner"] != "Gemini 4 Neon (XHigh)" || orchMap["executor"] != "Gemini 4 Hydrogen (Medium)" {
		t.Fatalf("unexpected settings.json orchestrator section: %#v", parsed)
	}

	// Clearing both roles removes empty orchestrator object.
	if err := n.setAgySetting("orchestrator.planner", ""); err != nil {
		t.Fatalf("clear planner: %v", err)
	}
	if err := n.setAgySetting("orchestrator.executor", nil); err != nil {
		t.Fatalf("clear executor: %v", err)
	}
	rawCleared, err := os.ReadFile(n.agyConfigPath())
	if err != nil {
		t.Fatal(err)
	}
	var cleared map[string]any
	if err := json.Unmarshal(rawCleared, &cleared); err != nil {
		t.Fatal(err)
	}
	if _, exists := cleared["orchestrator"]; exists {
		t.Fatalf("expected empty orchestrator object to be removed: %#v", cleared)
	}
}

func TestAgyWorkAgentCommandAndEffortModel(t *testing.T) {
	if got := agyEffortModel("gemini-4-neon-high", "xhigh"); got != "gemini-4-neon-xhigh" {
		t.Fatalf("agyEffortModel regular = %q, want gemini-4-neon-xhigh", got)
	}
	if got := agyEffortModel("gemini-pro-orchestrator-neon", "xhigh"); got != "gemini-pro-orchestrator-neon" {
		t.Fatalf("agyEffortModel orchestrator = %q, want gemini-pro-orchestrator-neon", got)
	}

	catalog := agyOrchestratorFixtureCatalog()
	settingsJSON := agyLaunchSettingsJSON("gemini", &proto.OrchestratorConfig{
		Planner:  "gemini-4-neon-xhigh",
		Executor: "gemini-4-hydrogen-medium",
	}, catalog)
	if settingsJSON == "" {
		t.Fatal("expected non-empty settingsJSON")
	}
	cmd := workAgentCommandWithSettings("agy", agyAgent, "gemini-pro-orchestrator-neon", "xhigh", "auto", settingsJSON)
	if strings.Contains(cmd, "--effort") || strings.Contains(cmd, "gemini-pro-orchestrator-neon-xhigh") {
		t.Fatalf("unexpected effort flag or suffix in command: %s", cmd)
	}
	if !strings.Contains(cmd, "--settings ") {
		t.Fatalf("expected --settings in command: %s", cmd)
	}
	if !strings.Contains(cmd, "Gemini 4 Neon (XHigh)") || !strings.Contains(cmd, "Gemini 4 Hydrogen (Medium)") || !strings.Contains(cmd, "modelProvider") {
		t.Fatalf("expected resolved role display names & modelProvider in settings payload: %s", cmd)
	}
}

func TestAgyPaneModesAndSessionModesFailClosed(t *testing.T) {
	n, _ := testNode(t)
	pane := host.Agent{Agent: agyAgent, PaneID: "w1:p1"}

	err := n.agyPaneModesCall(context.Background(), "s1", pane, json.RawMessage(`{"orchestrator":{"planner":"gemini-4-neon-xhigh"}}`))
	var rpcErr *rpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != "orchestrator_override_unsupported" {
		t.Fatalf("expected orchestrator_override_unsupported refusal, got %v", err)
	}

	errRec := n.agyPaneModesCall(context.Background(), "s1", pane, json.RawMessage(`{"orchestrator":{"planner":"gemini-pro-orchestrator-neon"}}`))
	rpcErr = nil
	if !errors.As(errRec, &rpcErr) || rpcErr.Code != "invalid_orchestrator_model" {
		t.Fatalf("expected invalid_orchestrator_model refusal, got %v", errRec)
	}

	// External / non-agy session.modes refuses orchestrator overrides before dispatching.
	_, callErr := nodeCall(t, n, "session.modes", map[string]any{
		"session_id":   "non-existent-session",
		"orchestrator": map[string]any{"planner": "gemini-4-neon-xhigh"},
	})
	rpcErr = nil
	if !errors.As(callErr, &rpcErr) || rpcErr.Code != "orchestrator_override_unsupported" {
		t.Fatalf("expected session.modes orchestrator_override_unsupported, got %v", callErr)
	}
}

func TestAgyModelRunOrchestratorSettingsAndValidation(t *testing.T) {
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	n, _ := testNode(t)

	// Warm ACP pool must bypass whenever Orchestrator overrides are present.
	if _, handled, err := n.modelRunAgyWarm(context.Background(), proto.ModelRunParams{
		Launcher:     "agy",
		Model:        "gemini-pro-orchestrator-neon",
		Orchestrator: &proto.OrchestratorConfig{Planner: "gemini-4-neon-xhigh"},
	}, false, errors.New("timeout")); handled || err != nil {
		t.Fatalf("expected modelRunAgyWarm bypass, got handled=%v err=%v", handled, err)
	}

	rawSettings, err := n.agyModelRunSettings("gemini", &proto.OrchestratorConfig{
		Planner:  "gemini-4-neon-xhigh",
		Executor: "gemini-4-hydrogen-medium",
	}, agyOrchestratorFixtureCatalog())
	if err != nil {
		t.Fatalf("agyModelRunSettings: %v", err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(rawSettings, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg["agentMode"] != "" || cfg["toolPermission"] != "strict" || cfg["modelProvider"] != "gemini" {
		t.Fatalf("unexpected sandbox/provider settings: %#v", cfg)
	}
	orchCfg, _ := cfg["orchestrator"].(map[string]any)
	if orchCfg["planner"] != "Gemini 4 Neon (XHigh)" || orchCfg["executor"] != "Gemini 4 Hydrogen (Medium)" {
		t.Fatalf("unexpected orchestrator settings: %#v", cfg)
	}

	// Non-agy launcher fails closed.
	if _, err := n.modelRun(context.Background(), json.RawMessage(`{"launcher":"claude","model":"sonnet","orchestrator":{"planner":"gemini-4-neon-xhigh"}}`)); err == nil || !strings.Contains(err.Error(), "Antigravity") {
		t.Fatalf("expected non-agy modelRun orchestrator rejection, got %v", err)
	}
	// Non-orchestrator model on agy fails closed. model.run first needs a launcher agy that runs on this machine, so the
	// check runs on a node with the package's fake agy instead of depending on a real Antigravity CLI being installed.
	n = setupFakeAgyWarm(t, nil).node
	if _, err := n.modelRun(context.Background(), json.RawMessage(`{"launcher":"agy","model":"gemini-4-neon-high","orchestrator":{"planner":"gemini-4-neon-xhigh"}}`)); err == nil || !strings.Contains(err.Error(), "Orchestrator") {
		t.Fatalf("expected non-orchestrator modelRun rejection, got %v", err)
	}
}

func TestAgySessionStartRejectsResumeAndNonAgyOrchestrator(t *testing.T) {
	n, _ := testNode(t)
	cwd := t.TempDir()

	_, resumeErr := nodeCall(t, n, "session.start", map[string]any{
		"cwd":               cwd,
		"launcher":          "agy",
		"resume_session_id": "agy-existing-session",
		"orchestrator":      map[string]any{"planner": "gemini-4-neon-xhigh"},
	})
	var rpcErr *rpc.Error
	if !errors.As(resumeErr, &rpcErr) || rpcErr.Code != "orchestrator_override_unsupported" {
		t.Fatalf("expected orchestrator_override_unsupported on resume session.start, got %v", resumeErr)
	}

	_, nonAgyErr := nodeCall(t, n, "session.start", map[string]any{
		"cwd":          cwd,
		"launcher":     "claude",
		"prompt":       "hello",
		"orchestrator": map[string]any{"planner": "gemini-4-neon-xhigh"},
	})
	if nonAgyErr == nil || !strings.Contains(nonAgyErr.Error(), "Antigravity") {
		t.Fatalf("expected non-agy session.start rejection, got %v", nonAgyErr)
	}
}
