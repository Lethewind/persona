package codextakeover

import "testing"

// Moved verbatim from server/internal/node/codex_takeover_activate_unix_test.go
// (#33387, W10-1a3): ComposerQuitReady is the node-free rule behind the
// node codexQuitComposer shim. The table keeps every screen assertion.
func TestCodexTakeoverNeverQuitsAnUnknownViewOrDraft(t *testing.T) {
	for _, text := range []string{
		"",
		"ordinary shell $",
		"› Keep this unsent draft\n  ? for shortcuts",
		"Approval needed\n  Enter to confirm",
	} {
		if ComposerQuitReady(text) {
			t.Errorf("unsafe composer accepted: %q", text)
		}
	}
	if !ComposerQuitReady("› Ask Codex to do anything\n\n  gpt-6 low · /work/example\n  ? for shortcuts") {
		t.Fatal("empty Codex composer not recognized")
	}
	footer := "\n  GPT-6.1 Sol max · Context 99% left · 475K window\n  ← for agents · ? for shortcuts"
	if !ComposerQuitReady("› Ask Codex to do anything" + footer) {
		t.Fatal("context-status footer was mistaken for a draft")
	}
	if ComposerQuitReady("› Keep this draft" + footer) {
		t.Fatal("context-status footer erased a real draft")
	}
}
