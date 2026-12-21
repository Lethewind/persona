package node

import "testing"

// Engine-specific current-cwd precedence (ARK P2): Codex rollouts freeze the startup cwd while ForegroundCwd tracks
// the live shell, so Codex prefers the foreground cwd; Claude prefers the transcript's latest (post-cd) cwd.
func TestCurrentCwdChoicePrecedence(t *testing.T) {
	if got := currentCwdChoice("codex", "/fg", "/start"); got != "/fg" {
		t.Fatalf("codex choice = %q, want foreground /fg", got)
	}
	if got := currentCwdChoice("codex", "", "/start"); got != "/start" {
		t.Fatalf("codex without foreground = %q, want transcript /start", got)
	}
	if got := currentCwdChoice("claude", "/fg", "/latest"); got != "/latest" {
		t.Fatalf("claude choice = %q, want transcript /latest", got)
	}
	if got := currentCwdChoice("claude", "/fg", ""); got != "/fg" {
		t.Fatalf("claude without transcript = %q, want foreground /fg", got)
	}
	if got := currentCwdChoice("", "/fg", "/latest"); got != "/latest" {
		t.Fatalf("default choice = %q, want transcript /latest", got)
	}
}
