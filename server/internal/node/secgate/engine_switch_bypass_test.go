package secgate

import "testing"

func TestEngineSwitchModePreservesBypassForClaude(t *testing.T) {
	for _, to := range []string{"claude", "codex", "agy"} {
		if got := EngineSwitchMode(to, "bypassPermissions", false); got != "bypassPermissions" {
			t.Fatalf("EngineSwitchMode(%s, bypassPermissions, false) = %q, want bypassPermissions", to, got)
		}
	}

	// Redline: enforced read-only sessions must always clamp to each engine's read-only/prompting
	// mode and never escalate to bypassPermissions regardless of the incoming mode.
	for _, mode := range []string{"", "default", "plan", "acceptEdits", "auto", "bypassPermissions"} {
		for _, to := range []string{"claude", "codex"} {
			if got := EngineSwitchMode(to, mode, true); got != "plan" {
				t.Fatalf("EngineSwitchMode(%s, %q, true) = %q, want plan", to, mode, got)
			}
		}
		if got := EngineSwitchMode("agy", mode, true); got != "default" {
			t.Fatalf("EngineSwitchMode(agy, %q, true) = %q, want default", mode, got)
		}
	}
}
