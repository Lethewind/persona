//go:build !node_shard || node_assistant

package node

import (
	"context"
	"strings"
	"testing"
)

// A send that starts an existing conversation's process says why in the node log, and the send's preflight marks the
// steps it ran, so a slow send names its step and a cold start its cause.
func TestAssistantSendLogsWhyItStartsTheProcess(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	f := cliTest(t)
	ctx := context.Background()
	cwd := prepareCategoriesDir(t, f.n, ".persona/assistant", []string{})
	id, err := f.n.assistantSend(ctx, "", cwd, "claude", "turn 1", nil, "", "", cliExec())
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	if strings.Contains(f.log.String(), "starts its process") {
		t.Fatalf("a new conversation's first start was logged as a restart:\n%s", f.log.String())
	}
	for _, phase := range []string{"agent_resolved", "profile_selected", "files_selected", "auth_checked", "preflight_done"} {
		if !strings.Contains(f.log.String(), "phase="+phase+" ") {
			t.Errorf("a new conversation's send did not mark %s", phase)
		}
	}

	cats := []string{"finance"}
	f.n.setSessionCategories(id, &cats, false)
	if _, err := f.n.assistantSend(ctx, id, cwd, "claude", "turn 2", nil, "", "", cliExec()); err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	if want := "assistant " + short(id) + ": starts its process (categories)"; !strings.Contains(f.log.String(), want) {
		t.Fatalf("stricter categories: want %q in the log:\n%s", want, f.log.String())
	}

	f.n.stopAssistantProcessAndForgetTasks(id)
	if _, err := f.n.assistantSend(ctx, id, cwd, "claude", "turn 3", nil, "", "", cliExec()); err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	if want := "assistant " + short(id) + ": starts its process (none running)"; !strings.Contains(f.log.String(), want) {
		t.Fatalf("no live process: want %q in the log:\n%s", want, f.log.String())
	}

	before := strings.Count(f.log.String(), "starts its process")
	if _, err := f.n.assistantSend(ctx, id, cwd, "claude", "turn 4", nil, "", "", cliExec()); err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	if after := strings.Count(f.log.String(), "starts its process"); after != before {
		t.Fatal("a send into the live process was logged as a start")
	}
}
