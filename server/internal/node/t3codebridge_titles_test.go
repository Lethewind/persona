//go:build !node_shard || node_t3codebridge

package node

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// t3codeTaskPrompt is a message as a to-do's New Agent sends it: the to-do as a context block, then what to do.
const t3codeTaskPrompt = "<persona-context kind=\"context\" title=\"To-do · Login retries\" url=\"\">\nRetries fail after a timeout.\n" +
	"</persona-context>\n\nFix the login retry\nand add a test"

// A thread is launched under what its first message says, never under a context block's opening tag (#26856).
func TestT3CodeLaunchTitleLeavesContextBlocksOut(t *testing.T) {
	long := strings.Repeat("word ", 30)
	for _, c := range []struct{ text, want string }{
		{t3codeTaskPrompt, "Fix the login retry"},
		{"<persona-context kind=\"context\" title=\"To-do · Login retries\" url=\"\">\nRetries fail.\n</persona-context>", "To-do · Login retries"},
		{"hello\nworld", "hello"},
		{"  \n", "Pictures"},
		{"", "Pictures"},
		{long, strings.TrimSpace(string([]rune(long)[:79])) + "…"},
	} {
		if got := t3codeLaunchTitle(c.text); got != c.want {
			t.Errorf("t3codeLaunchTitle(%q) = %q, want %q", c.text, got, c.want)
		}
	}
}

// startT3CodeTitles runs a node on f with T3 Code as its engine, its threads listed.
func startT3CodeTitles(t *testing.T, f *fakeT3Code) *Node {
	t.Helper()
	useFakeT3Code(t, f)
	n, _ := runtimeNode(t)
	useT3CodeEngine(t, n)
	waitFor(t, "T3 Code threads listed", func() bool { return listed(t, n)["t3code-thr-1"].SessionID != "" })
	return n
}

// useT3CodeEngine makes T3 Code n's engine, its bridge stopped when the test ends.
func useT3CodeEngine(t *testing.T, n *Node) {
	t.Helper()
	if _, err := nodeCall(t, n, "engine.use", map[string]any{"engine": proto.EngineT3Code}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.runtimeHost.setT3CodeBridge(false) })
}

// startT3CodeThread starts a thread from Persona and answers its session.
func startT3CodeThread(t *testing.T, n *Node, start map[string]any) proto.Session {
	t.Helper()
	raw, err := nodeCall(t, n, "session.start", start)
	if err != nil {
		t.Fatalf("start %v: %v", start, err)
	}
	var started struct {
		Session proto.Session `json:"session"`
	}
	_ = json.Unmarshal(raw, &started)
	return started.Session
}

// A T3 Code that names threads at launch is asked to at launch, however the thread is launched: the command line
// (no mode picked) and t3_thread_launch (a mode picked). The thread starts under the words of its message.
func TestT3CodeStartAsksT3CodeToNameTheThread(t *testing.T) {
	f := newFakeT3Code(t)
	n := startT3CodeTitles(t, f)

	s := startT3CodeThread(t, n, map[string]any{"cwd": "/code/demo", "prompt": t3codeTaskPrompt})
	if s.Title != "Fix the login retry" {
		t.Errorf("started session's title = %q, want the message's words", s.Title)
	}
	startT3CodeThread(t, n, map[string]any{"cwd": "/code/demo", "prompt": "Plan the release", "permission_mode": proto.ModeDefault})
	// A message that opens with a list: its title starts with "-", one argument with its flag.
	startT3CodeThread(t, n, map[string]any{"cwd": "/code/demo", "prompt": "- check the logs\n- fix the retry"})

	f.mu.Lock()
	defer f.mu.Unlock()
	if want := []string{"cli Fix the login retry generate", "mcp Plan the release generate", "cli - check the logs generate"}; !slices.Equal(f.titles, want) {
		t.Errorf("launch titles = %q, want %q", f.titles, want)
	}
	if len(f.updates) != 0 {
		t.Errorf("t3_thread_update calls = %q: T3 Code names these threads itself", f.updates)
	}
}

// A T3 Code whose launch cannot name the thread (0.1.11) is asked to with regenerate_title once the thread is launched:
// with a full-access session for a thread in T3 Code's default mode, with the bridge's own for one at approval-required.
// The title it gives reaches Persona with the thread list.
func TestT3CodeOlderServerNamesTheThreadOnceLaunched(t *testing.T) {
	f := newFakeT3Code(t)
	f.namesNot = true
	n := startT3CodeTitles(t, f)

	s := startT3CodeThread(t, n, map[string]any{"cwd": "/code/demo", "prompt": t3codeTaskPrompt})
	if s.Title != "Fix the login retry" {
		t.Errorf("started session's title = %q, want the message's words", s.Title)
	}
	waitFor(t, "the generated title in Persona", func() bool { return listed(t, n)[s.SessionID].Title == "Generated title" })

	f.mu.Lock()
	f.startID = "thr-planned"
	f.mu.Unlock()
	startT3CodeThread(t, n, map[string]any{"cwd": "/code/demo", "prompt": "Plan the release", "permission_mode": proto.ModeDefault})
	waitFor(t, "the second thread named, the full-access session revoked", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.updates) == 2 && len(f.full) == 0 && len(f.revoked) > 0
	})

	f.mu.Lock()
	defer f.mu.Unlock()
	if want := []string{"cli Fix the login retry", "mcp Plan the release"}; !slices.Equal(f.titles, want) {
		t.Errorf("launch titles = %q, want %q: no generateTitle for this T3 Code", f.titles, want)
	}
	want := []string{"full thr-new regenerate_title", "mcp " + t3codeFakeLaunched + " regenerate_title"}
	if !slices.Equal(f.updates, want) {
		t.Errorf("t3_thread_update calls = %q, want %q", f.updates, want)
	}
	if len(f.pairings) != 1 || !strings.HasPrefix(f.pairings[0], "Persona title ") || len(f.full) != 0 {
		t.Errorf("pairings = %q, full-access sessions left = %d: want one sign-in, for the full-access thread, revoked after",
			f.pairings, len(f.full))
	}
}

// Rename in Persona renames the thread in T3 Code, through the bridge's own session where T3 Code takes it from that
// session and a full-access one signed in for it above. A rename made in T3 Code reaches Persona with the thread list.
func TestT3CodeRenameGoesBothWays(t *testing.T) {
	f := newFakeT3Code(t)
	n := startT3CodeTitles(t, f)
	if c := listed(t, n)["t3code-thr-1"].Capabilities; c == nil || c.Rename == nil || !*c.Rename {
		t.Fatalf("thr-1's capabilities = %+v, want Rename offered", c)
	}

	if _, err := nodeCall(t, n, "session.rename", map[string]any{"session_id": "t3code-thr-1", "title": "  Tidy   the CI  "}); err != nil {
		t.Fatalf("renaming the full-access thread: %v", err)
	}
	if _, err := nodeCall(t, n, "session.rename", map[string]any{"session_id": "t3code-thr-2", "title": "Plan the docs"}); err != nil {
		t.Fatalf("renaming the approval-required thread: %v", err)
	}
	waitFor(t, "both new titles in Persona", func() bool {
		l := listed(t, n)
		return l["t3code-thr-1"].Title == "Tidy the CI" && l["t3code-thr-2"].Title == "Plan the docs"
	})
	f.mu.Lock()
	if want := []string{"full thr-1 rename Tidy the CI", "mcp thr-2 rename Plan the docs"}; !slices.Equal(f.updates, want) {
		t.Errorf("t3_thread_update calls = %q, want %q", f.updates, want)
	}
	if len(f.pairings) != 1 || !strings.HasPrefix(f.pairings[0], "Persona rename ") || len(f.full) != 0 {
		t.Errorf("pairings = %q, full-access sessions left = %d: want one sign-in, revoked after", f.pairings, len(f.full))
	}
	// Renamed in T3 Code.
	f.threads[1]["title"], f.threads[1]["updatedAt"] = "Docs plan, renamed in T3 Code", "2026-11-20T13:00:00.000Z"
	f.mu.Unlock()
	waitFor(t, "T3 Code's rename in Persona", func() bool { return listed(t, n)["t3code-thr-2"].Title == "Docs plan, renamed in T3 Code" })
}

// A rename T3 Code would take only at full access, when the full-access sign-in fails, is refused with a line saying
// to rename the thread in T3 Code, and nothing changes.
func TestT3CodeRenameRefusedWithoutFullAccess(t *testing.T) {
	f := newFakeT3Code(t)
	f.noPairing = true
	n := startT3CodeTitles(t, f)

	_, err := nodeCall(t, n, "session.rename", map[string]any{"session_id": "t3code-thr-1", "title": "Tidy the CI"})
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != "unsupported" || !strings.Contains(re.Message, "T3 Code") {
		t.Fatalf("renaming without full access: %v, want an unsupported refusal naming T3 Code", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.updates) != 0 {
		t.Errorf("t3_thread_update calls = %q, want none", f.updates)
	}
}
