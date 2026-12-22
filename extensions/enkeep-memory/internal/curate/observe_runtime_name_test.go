package curate

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
)

// TestRuntimeNameCoversConnectedRuntimes locks the runtime scope classifier to every runtime Persona can
// launch or read (the cross-runtime coverage audit A4): each canonical runtime id and its known variants
// must classify as a runtime scope, while ordinary project/space names must not.
func TestRuntimeNameCoversConnectedRuntimes(t *testing.T) {
	// Every id from the runtime coverage matrix, in raw forms the hub/observations may carry.
	// runtimeName receives norm.Q'd scope text in production (scopesOf canonicalizes first), so the table
	// is canonicalized the same way.
	runtimes := []string{
		"claude", "Claude Code", "claudecode",
		"codex",
		"agy", "antigravity", "antigravity-desktop", "Antigravity CLI",
		"dsh", "dsh-files",
		"pi", "pi-files", "pi-web",
		"trae", "traex", "TRAE CLI",
		"omp",
		"opencode", "OpenCode",
		"grok", "grok-chat",
		"hermes",
		"paseo",
		"cursor", "cursor-cli", "Cursor CLI",
		"managed-agents", "Managed Agents",
		"gemini", "amp",
		"persona", "assistant", "助手",
	}
	for _, rt := range runtimes {
		if !runtimeName(norm.Q(rt)) {
			t.Errorf("runtimeName(norm.Q(%q)) = false, want true (runtime scope)", rt)
		}
	}

	nonRuntimes := []string{
		"",
		"projects/enkeep-memory",
		"project-x",
		"finance",
		"health",
		"home",
		"billing-cycle",
		"weekly-review",
		"deploy-runbook",
	}
	for _, scope := range nonRuntimes {
		if runtimeName(norm.Q(scope)) {
			t.Errorf("runtimeName(norm.Q(%q)) = true, want false (a project/space scope)", scope)
		}
	}
}

// TestScopesOfRuntimeScopeRouting verifies the end-to-end routing for a non-tools facet: a recognized
// runtime scope becomes ScopeRuntime (so runtime-specific rules are not filed under ScopeProject), and an
// unknown project scope stays a project scope. (The tools facet routes a scope to ScopeObject by design.)
func TestScopesOfRuntimeScopeRouting(t *testing.T) {
	got := scopesOf(entry.Judgement, "dsh", "", &known{})
	if len(got) != 1 || got[0].Kind != entry.ScopeRuntime || got[0].Name != "dsh" {
		t.Fatalf("dsh scope = %+v, want one runtime scope named dsh", got)
	}
	got = scopesOf(entry.Judgement, "cursor-cli", "", &known{})
	if len(got) != 1 || got[0].Kind != entry.ScopeRuntime || got[0].Name != "cursor-cli" {
		t.Fatalf("cursor-cli scope = %+v, want runtime scope", got)
	}
	got = scopesOf(entry.Workflow, "antigravity-desktop", "", &known{})
	if len(got) != 1 || got[0].Kind != entry.ScopeRuntime || got[0].Name != "antigravity-desktop" {
		t.Fatalf("antigravity-desktop scope = %+v, want runtime scope", got)
	}
	got = scopesOf(entry.Judgement, "projects/enkeep-memory", "", &known{})
	if len(got) != 1 || got[0].Kind != entry.ScopeProject || got[0].Name != "projects/enkeep-memory" {
		t.Fatalf("project scope = %+v, want project scope", got)
	}
}
