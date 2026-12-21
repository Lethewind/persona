package proto

import "testing"

// legacySessionEngineAgent is the pre-convergence rule that lived in
// assistant/turnresume/engine.go. It stays here as the differential oracle:
// moving the rule to proto must not change a single row interpretation.
func legacySessionEngineAgent(row Session) string {
	if row.Agent == "" && row.SourceKind != SourceRuntime {
		return "claude"
	}
	return row.Agent
}

func TestSessionEngineAgentDifferential(t *testing.T) {
	rows := []Session{
		{}, // old non-runtime row written before agents were recorded
		{Agent: "claude"},
		{Agent: "codex"},
		{Agent: "agy", SourceKind: SourceRuntime, SourceInstanceID: "antigravity"},
		{SourceKind: SourceRuntime}, // runtime row with no agent: nothing guessed
		{SourceKind: SourceRuntime, Agent: "dsh"},
		{SourceKind: "native"}, // any non-runtime source still takes the old default
		{SourceKind: "native", Agent: "opencode"},
		{Launcher: "gw"}, // an explicit launcher does not manufacture an agent
		{Agent: "", Launcher: "codex"},
	}
	for _, row := range rows {
		got := SessionEngineAgent(row)
		if want := legacySessionEngineAgent(row); got != want {
			t.Errorf("SessionEngineAgent(%+v) = %q, legacy rule %q", row, got, want)
		}
	}
	if got := SessionEngineAgent(Session{}); got != "claude" {
		t.Fatalf("old empty row = %q, want claude", got)
	}
	if got := SessionEngineAgent(Session{SourceKind: SourceRuntime}); got != "" {
		t.Fatalf("runtime empty agent = %q, want empty", got)
	}
}

func TestAssistantExecutionIdentityIncludesAdapterAndRejectsUnknownKinds(t *testing.T) {
	native := AssistantExecutionIdentity("claude", "", "", "alias")
	runtime := AssistantExecutionIdentity("claude", SourceRuntime, "engine-one", "alias")
	other := AssistantExecutionIdentity("claude", SourceRuntime, "engine-two", "alias")
	if native == "" || runtime == "" || other == "" || native == runtime || runtime == other {
		t.Fatalf("collapsed execution identities: %q %q %q", native, runtime, other)
	}
	for _, identity := range []string{native, runtime, other} {
		if AssistantEngineKind(identity) != "claude" {
			t.Fatalf("kind lost: %s", identity)
		}
	}
	for _, identity := range []string{"future", "future|runtime:engine", "claude|runtime:", "claude|runtime:bad/id", "claude|unknown:engine", "claude|external:unregistered"} {
		if AssistantEngineKind(identity) != "" {
			t.Fatalf("unknown execution accepted: %s", identity)
		}
	}
	if got := AssistantExecutionIdentity("opencode", SourceRuntime, "opencode", "opencode"); got == "" {
		t.Fatal("supported runtime rejected")
	}
}
