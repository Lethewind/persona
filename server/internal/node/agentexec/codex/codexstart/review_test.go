package codexstart_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
)

func TestReviewNeedsTheSameCompleteDialogAndShortcut(t *testing.T) {
	const full = "  Hooks need review\n  13 hooks are new or changed.\n  Hooks can run outside the sandbox after you trust them.\n\n\n" +
		"› 1. Review hooks\n  2. Trust all and continue\n  3. Continue without trusting (hooks won't run)\n\n  enter confirm · esc skip\n"
	stop := errors.New("paused")
	var r *codexstart.Review
	if err := codexstart.PauseReview(full, stop); !errors.As(err, &r) || !errors.Is(err, stop) || r.Count() != "13" {
		t.Fatalf("pause: %v", err)
	}
	if !r.Matches(strings.Replace(full, "trust them.", "trust\n  them.", 1)) {
		t.Fatal("wrapped prompt lost")
	}
	for _, changed := range []string{
		"enter confirm · esc skip",
		strings.Replace(full, "13 hooks", "8 hooks", 1),
		strings.Replace(full, "Review hooks", "Review files", 1),
		strings.Replace(full, "Trust all and continue", "Go back", 1),
		strings.Replace(full, "hooks won't run", "hooks will run", 1),
		strings.Replace(full, "esc skip", "esc back", 1),
		strings.Replace(full, "Hooks need review", "Discuss Hooks need review", 1),
		full + "\n› Ask Codex to do anything\n\n  ? for shortcuts\n",
	} {
		if r.Matches(changed) {
			t.Errorf("accepted stale screen: %s", changed)
		}
	}
}
