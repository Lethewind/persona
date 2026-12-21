package agy_test

// Migrated from server/internal/node/agyqueue_test.go (#33387, W10-1c2).
// These are the pure queue preview-match and marked-preview dedup rules owned
// by agentexec/agy (queue.go). Assertions are preserved verbatim; only root
// aliases resolve to agy.PreviewMatchesText/agy.CombineQueued and the tracked
// item slice becomes the []string the domain API takes. The screen-line parser
// nodekit.ParseAgyQueuedLines stays in the node plane (the execution-domain
// guard forbids agentexec importing internal/node), so the one deterministic
// preview fixture its single screen line yields is inlined below with the source
// line noted. Node/runtime/poll lifecycle suites stay in the node root package.

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/agy"
)

func TestAgyQueueDeduplicatesMarkedPreview(t *testing.T) {
	const prompt = "Check the screenshot carefully"
	// nodekit.ParseAgyQueuedLines("▸ Check the screenshot... (alt+m to send immediately)")
	// yields exactly this one preview.
	previews := []string{"Check the screenshot..."}
	for _, tc := range []struct {
		name string
		text string
	}{
		{"without attachment", prompt},
		{"with attachment", "<attached_images>\n/tmp/a.png\n</attached_images>\n" + prompt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := agy.CombineQueued([]string{tc.text}, previews); !slices.Equal(got, []string{tc.text}) {
				t.Fatalf("combineAgyQueued() = %q, want [%q]", got, tc.text)
			}
		})
	}
}

func TestAgyPreviewMatchesText(t *testing.T) {
	if !agy.PreviewMatchesText("Also run the linter...", "Also run the linter and report back") {
		t.Fatal("expected ellipsis preview to match full prompt")
	}
	if !agy.PreviewMatchesText("Check this screenshot…", "<attached_images>\n/tmp/a.png\n</attached_images>\nCheck this screenshot carefully") {
		t.Fatal("expected preview to match prompt with attached_images block")
	}
	if agy.PreviewMatchesText("Unrelated follow-up...", "Also run the linter") {
		t.Fatal("unexpected match for unrelated text")
	}
}
