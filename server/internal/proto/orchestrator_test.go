package proto

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestIsOrchestratorModelID(t *testing.T) {
	for _, id := range []string{
		"gemini-pro-orchestrator",
		"gemini-pro-orchestrator-neon",
		"gemini-pro-orchestrator-argon",
		"gemini-orchestrator-carbon",
		"GEMINI-PRO-ORCHESTRATOR-NEON",
		"gemini-pro-orchestrator-neon[1m]",
		"gemini-orchestrator-carbon[1M]",
		"  gemini-pro-orchestrator[1m]  ",
	} {
		if !IsOrchestratorModelID(id) {
			t.Errorf("IsOrchestratorModelID(%q) = false, want true", id)
		}
	}
	for _, id := range []string{
		"",
		"[1m]",
		"gemini-4-neon-high",
		"gemini-4-neon-high[1m]",
		"gemini-4-hydrogen-medium",
		"claude-opus-5-5-high",
		"Orchestrator (Neon)",
	} {
		if IsOrchestratorModelID(id) {
			t.Errorf("IsOrchestratorModelID(%q) = true, want false", id)
		}
	}
}

func TestOrchestratorConfigValidationAndJSON(t *testing.T) {
	var zeroCfg *OrchestratorConfig
	if !zeroCfg.Empty() || zeroCfg.Validate() != nil || zeroCfg.Normalized() != nil {
		t.Fatal("nil OrchestratorConfig should be empty and valid")
	}

	valid := (&OrchestratorConfig{Planner: " gemini-4-neon-xhigh ", Executor: " gemini-4-hydrogen-high "}).Normalized()
	if valid == nil || valid.Planner != "gemini-4-neon-xhigh" || valid.Executor != "gemini-4-hydrogen-high" {
		t.Fatalf("unexpected normalized config: %+v", valid)
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("expected valid config, got %v", err)
	}
	if !valid.Equal(&OrchestratorConfig{Planner: "gemini-4-neon-xhigh", Executor: "gemini-4-hydrogen-high"}) {
		t.Fatal("expected normalized equality")
	}

	// Empty value omits orchestrator key via omitzero.
	type holder struct {
		Orchestrator OrchestratorConfig `json:"orchestrator,omitzero"`
	}
	b, err := json.Marshal(holder{Orchestrator: OrchestratorConfig{Planner: "   "}})
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "{}" {
		t.Fatalf("omitzero got %s, want {}", string(b))
	}

	for _, bad := range []OrchestratorConfig{
		{Planner: "Gemini 4 Neon (XHigh)"},
		{Planner: "gemini-pro-orchestrator-neon"},
		{Planner: "gemini-pro-orchestrator-neon[1m]"},
		{Executor: "gemini-pro-orchestrator"},
		{Executor: "gemini-orchestrator-carbon[1M]"},
		{Executor: "not valid"},
	} {
		if err := (&bad).Validate(); err == nil {
			t.Errorf("Validate(%+v) succeeded, want error", bad)
		} else if IsOrchestratorModelID(bad.Planner) || IsOrchestratorModelID(bad.Executor) {
			if !strings.Contains(err.Error(), "Orchestrator model") {
				t.Errorf("unexpected error for recursive model: %v", err)
			}
		}
	}
}
