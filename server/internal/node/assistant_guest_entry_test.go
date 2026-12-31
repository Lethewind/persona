//go:build !node_shard || node_assistant

package node

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

// testLegacyGuestMeetingDir deliberately uses the former state-directory
// spelling so the wiring suites exercise both accepted state roots.
const testLegacyGuestMeetingDir = compat.StateDir + "/guest-meeting"

// startedArgs is the arguments line ("[a] [b]…") a fake claude of fakeClaudeHome wrote for the process with marker in
// its arguments; it waits for the process to write them as it starts.
func startedArgs(t *testing.T, marker string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		files, _ := filepath.Glob(filepath.Join(os.Getenv("HOME"), "args-*"))
		for _, f := range files {
			if raw, _ := os.ReadFile(f); strings.Contains(string(raw), marker) {
				return string(raw)
			}
		}
		<-time.After(20 * time.Millisecond)
	}
	t.Fatalf("no process started with %s", marker)
	return ""
}

func TestVisitorUnisolatedStartPathsMarkNewSession(t *testing.T) {
	checkMarked := func(t *testing.T, n *Node, id string, err error) {
		t.Helper()
		if err != nil || id == "" {
			t.Fatalf("fresh visitor start failed: id=%q err=%v", id, err)
		} else if st, ok := recordtest.Get(n.state, id); !ok || !st.Visitor {
			t.Fatalf("session %q missing visitor mark: ok=%v st=%+v", id, ok, st)
		}
	}
	t.Run("codex_terminal_requires_binding_and_prompt", func(t *testing.T) {
		n, _, _, _ := codexWaitHerdr(t)
		for _, p := range []map[string]any{{"session_id": newUUID()}, {"prompt": "visitor work"}} {
			p["cwd"], p["launcher"], p["visitor"] = "~/proj", "codex", true
			if _, err := request(t, n, "session.start", p); refusalCode(err) != "visitor_session_mismatch" {
				t.Fatalf("unbound visitor start: %v", err)
			}
		}
	})
	t.Run("codex_terminal_prompt", func(t *testing.T) {
		n, f, _, _ := codexStartHerdr(t, 200*time.Millisecond)
		res, err := request(t, n, "session.start", map[string]any{"cwd": "~/proj", "launcher": "codex", "session_id": newUUID(), "prompt": "visitor work", "visitor": true})
		if err != nil {
			t.Fatal(err)
		}
		id := decodeSessions(t, []any{res["session"]})[0].SessionID
		checkMarked(t, n, id, nil)
		// A command of its is told by the terminal it runs in, as another terminal's is not.
		f.reply("pane.process_info", map[string]any{"process_info": map[string]any{"foreground_processes": []any{map[string]any{"pid": 990002, "name": "codex"}}}})
		if got, unsure := n.visitorIn([]int{990003, 990002, 990001}, 0, 0); got != id || len(unsure) > 0 {
			t.Errorf("a command in the visitor's terminal is %q's (%q), want %q", got, unsure, id)
		}
		n.panes.SwitchHosts(seedGrants{n.paneGrants()}) // as right after the node started again
		if got, _ := n.visitorIn([]int{990003, 990002, 990001}, 0, 0); got != id {
			t.Errorf("before the terminals were listed, a command in the visitor's is %q's, want %q", got, id)
		}
		if got, unsure := n.visitorIn([]int{990005, 990004, 990001}, 0, 0); got != "" || len(unsure) > 0 {
			t.Errorf("a command in another terminal is %q's (%q)", got, unsure)
		}
	})
	t.Run("codex_app", func(t *testing.T) {
		n, _, _, _ := codexAppNode(t)
		s, err := startCodexApp(t, n, map[string]any{"cwd": t.TempDir(), "launcher": "codex-app", "prompt": "visitor work", "visitor": true})
		checkMarked(t, n, s.SessionID, err)
	})
	t.Run("claude_desktop", func(t *testing.T) {
		n, home := testNode(t)
		t.Setenv("CLAUDE_CONFIG_DIR", "")
		newFakeDesktopApp(t, home)
		fakeClaudeOnPath(t)
		shellLaunchers(t)
		s, err := startDesktop(t, n, map[string]any{"cwd": filepath.Join(t.TempDir(), "p"), "launcher": "claude-desktop", "visitor": true})
		checkMarked(t, n, s.SessionID, err)
	})
	t.Run("work_agent_pi", func(t *testing.T) {
		n, f, home := herdrNode(t)
		before := n.sessionsBefore(true)
		seedAgents(t, n, f, agyTestAgent(agyTestPane, home, ""))
		n.noteWorkAgent(context.Background(), n.hosts.Get(host.Herdr).(*herdrHost), agyTestPane, agyTestRow, home, "pi", "pi", "", "", "")
		checkMarked(t, n, agyTestRow, n.noteUnisolatedVisitorStart(before, true, &proto.Session{SessionID: agyTestRow, Agent: "pi", Cwd: home}, nil, "pi"))
		recordtest.Put(n.state, "owner-preexisting", recordtest.Row{Cwd: home, Launcher: "pi"})
		if err := n.noteUnisolatedVisitorStart(n.sessionsBefore(true), true, &proto.Session{SessionID: "owner-preexisting", Agent: "pi", Cwd: home}, nil, "pi"); refusalCode(err) != "visitor_session_mismatch" {
			t.Fatalf("existing owner session err = %v, want visitor_session_mismatch", err)
		} else if st, _ := recordtest.Get(n.state, "owner-preexisting"); st.Visitor {
			t.Fatal("existing owner session was marked Visitor=true")
		}
		withCodexWaits(t)
		w := seedManualWait(n, "w1:p9")
		if b := n.sessionsBefore(true); !b[w.ID()] || refusalCode(n.noteUnisolatedVisitorStart(b, true, &proto.Session{SessionID: w.ID(), Agent: "codex", Cwd: home}, nil, "codex")) != "visitor_session_mismatch" {
			t.Fatalf("manual waiting Codex row %s was not guarded by sessionsBefore", w.ID())
		}
	})
}
