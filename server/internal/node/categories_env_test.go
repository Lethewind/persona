package node

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
)

func envCategories(env []string) (string, bool) {
	for i := len(env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(env[i], categoriesEnv+"="); ok {
			return v, true
		}
	}
	return "", false
}

func prepareCategoriesDir(t *testing.T, n *Node, dir string, cats any) string {
	t.Helper()
	p := map[string]any{"dir": dir, "claude_md": "# Example"}
	if cats != nil {
		p["categories"] = cats
	}
	params, _ := json.Marshal(p)
	out, err := n.handle(t.Context(), "assistant.prepare", params)
	if err != nil {
		t.Fatal(err)
	}
	return out.(map[string]any)["cwd"].(string)
}

// The refusal of a message for stricter categories says why in the node log (the send_timing trace stops at
// lifecycle_locked): whether the categories are only not known yet or grew, and what keeps the process working.
func TestCategoriesRefusalWords(t *testing.T) {
	n := &Node{}
	p := testProc(agentexec.ProcessStart{ID: "qa-conv", Cwd: "/qa/assistant", Categories: "health", CategoriesKnown: true})
	n.setSessionCategories("qa-conv", nil, true)
	if got := n.categoriesChangeWord(p, ""); !strings.HasPrefix(got, "are not known yet ") || !strings.Contains(got, "kind=unknown") {
		t.Errorf("unknown categories: %q", got)
	}
	grown := []string{"emotion"}
	n.setSessionCategories("qa-conv", &grown, false)
	if got := n.categoriesChangeWord(p, ""); !strings.HasPrefix(got, "grew ") || !strings.Contains(got, "added=[emotion]") {
		t.Errorf("grown categories: %q", got)
	}
	if got := p.WorkWord(); got != "nothing now" {
		t.Errorf("idle process: %q", got)
	}
	p = startedLike(p, func(v *procNow) { v.Tasks, v.Stdin = []string{"qa: a background agent"}, &stdinBuf{} })
	if got := p.WorkWord(); got != "1 background task(s)" {
		t.Errorf("background agent only: %q", got)
	}
	p.HoldTurn()
	p.CompactionAsked("", time.Now())
	holdsInput(t, p, true, agentexec.ProcessInput{})
	if got := p.WorkWord(); got != "a turn, 1 background task(s), a compaction, a held message" {
		t.Errorf("everything at once: %q", got)
	}
}
