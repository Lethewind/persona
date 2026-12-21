package mcpserver

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/toolfold"
)

func TestSOTAConnectionConfiguredBudgets(t *testing.T) {
	// Unconfigured: the shipped defaults are unchanged.
	state := &sotaConnection{}
	state.initializeBudget("claude-code", 0)
	if b := state.clientBudget(); b.BudgetBytes != 40_000 || b.Client != assistantwire.CapabilityBudgetClaudeCode {
		t.Fatalf("default claude-code budget = %+v", b)
	}
	state.initializeBudget("codex", 0)
	if b := state.clientBudget(); b.BudgetBytes != toolfold.SOTADiscoveryBudget(0) {
		t.Fatalf("default undeclared budget = %+v", b)
	}
	// Saved startup budget caps the startup declaration; the manager's limits ride on the snapshot.
	state.initializeBudget("claude-code", 0)
	state.setBudgets(&assistantwire.SOTAToolBudgets{StartupBytes: 12_000})
	if startup, discovery := state.limits(); startup != 12_000 || discovery != 0 {
		t.Fatalf("limits = %d, %d", startup, discovery)
	}
	if b := state.clientBudget(); b.BudgetBytes != 40_000 {
		t.Fatalf("saved startup must not change the client discovery default: %+v", b)
	}
	// A saved discovery budget caps a client declaration and supplies the Claude Code default.
	state.setBudgets(&assistantwire.SOTAToolBudgets{StartupBytes: 12_000, DiscoveryBytes: 30_000})
	if b := state.clientBudget(); b.BudgetBytes != 30_000 {
		t.Fatalf("saved discovery for claude-code = %+v, want 30000", b)
	}
	state.initializeBudget("antigravity-client", 26_000)
	if b := state.clientBudget(); b.BudgetBytes != 26_000 {
		t.Fatalf("antigravity below the discovery budget = %+v", b)
	}
	state.initializeBudget("fixture", 100_000)
	if b := state.clientBudget(); b.BudgetBytes != 30_000 {
		t.Fatalf("discovery budget must cap a larger declaration: %+v", b)
	}
	// Clearing the saved budgets restores today's behavior.
	state.setBudgets(nil)
	state.initializeBudget("claude-code", 0)
	if startup, discovery := state.limits(); state.clientBudget().BudgetBytes != 40_000 || startup != 0 || discovery != 0 {
		t.Fatalf("cleared budgets: %+v %d %d", state.clientBudget(), startup, discovery)
	}
}

func TestSOTACatalogHonorsConfiguredBudgets(t *testing.T) {
	state := &sotaConnection{}
	state.setBudgets(&assistantwire.SOTAToolBudgets{StartupBytes: 2_000, DiscoveryBytes: 60_000})
	state.initializeBudget("claude-code", 60_000)
	ctx := context.WithValue(t.Context(), sotaConnectionKey{}, state)
	meta := sotaMetaTools("en")
	var metaBytes int
	for _, tool := range meta {
		metaBytes += definitionSize(tool)
	}
	if metaBytes >= 2_000 {
		t.Skip("meta tools do not fit the fixture budget")
	}
	tools := make([]map[string]any, 0, len(meta)+2)
	tools = append(tools, meta...)
	tools = append(tools,
		map[string]any{"name": "ask_user", "description": "ask", "inputSchema": json.RawMessage(`{"type":"object"}`)},
		map[string]any{"name": "task_plan", "description": "plan", "inputSchema": json.RawMessage(`{"type":"object"}`)},
	)
	snap := sotaCatalog(ctx, toolSnapshot{ToolLanguage: "en"}, toolfold.SceneMain, tools, nil)
	if snap.SOTA == nil || len(snap.Tools) == 0 {
		t.Fatal("catalog not built")
	}
	var used int
	for _, tool := range snap.Tools {
		used += definitionSize(tool)
	}
	if used > 2_000 {
		t.Fatalf("advertised %d bytes over the configured 2000 startup budget", used)
	}
}
