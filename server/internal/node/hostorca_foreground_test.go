//go:build !node_shard || node_host

package node

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
)

// The grace close (#10111) on Orca closes a terminal Persona opened for an Agent only once Orca proves its shell at
// rest; a long-running program in it (a dev server, an editor, a CLI Persona does not know), a job behind the shell,
// an answer Orca cannot verify and an Orca without terminal.inspectProcess keep it, however long (#17039).
func TestOrcaGraceCloseOnlyAnIdleShell(t *testing.T) {
	for _, tc := range []struct {
		name    string
		process map[string]any // nil: an Orca without terminal.inspectProcess
		closes  bool
	}{
		{"idle shell", orcarttest.ShellAtRest(orcaShellPID), true},
		{"dev server", orcarttest.Running("node", orcaShellPID), false},
		{"pi in front", orcarttest.Running("pi", orcaShellPID), false},
		{"job behind the shell", orcarttest.ShellWithJobs(orcaShellPID), false},
		{"unverifiable", orcarttest.Unverifiable("incarnation_mismatch"), false},
		{"older Orca", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, o, _, h := orcaPlainNode(t)
			if tc.process != nil {
				o.SetProcess("term_1", tc.process)
			}
			n.agentTerminalOpened(h, host.PaneRef{Kind: host.Orca, ID: "tab1:leaf1"}, sidA)
			o.SetScreen("term_1", "done.\n% ")
			got := rounds(t, n, time.Now(), 0, testGrace, 3*testGrace)
			closed := slices.Concat(got...)
			if tc.closes != (len(closed) == 1 && closed[0] == "orca:tab1:leaf1") || len(closed) > 1 {
				t.Fatalf("closed %q", got)
			}
			if closes := slices.ContainsFunc(o.Writes(), func(w orcarttest.Write) bool { return w.Close }); closes != tc.closes {
				t.Fatalf("terminal.close sent: %v (writes %v)", closes, o.Writes())
			}
			if inv := o.Invalid(); len(inv) != 0 {
				t.Errorf("params Orca would refuse: %v", inv)
			}
		})
	}
}

// The terminal list labels a terminal a finished Agent left on Orca with its session and names the program in front
// of each plain terminal; Close finished terminals lists it and closes it only after checking again that only a shell
// is in front, and a terminal the user opened is neither labelled nor listed.
func TestOrcaFinishedTerminalsByHand(t *testing.T) {
	withOrcaShell(t, "-zsh")
	n, _, o, _, _ := orcaNode(t)
	o.SetTerminals(orcaTerm("term_1", "tab1", "leaf1", ""), orcaTerm("term_2", "tab2", "leaf2", ""))
	o.SetWorktrees(orcarttest.Worktree("repo::"+orcaCwd, orcaCwd, "refs/heads/feature-x"))
	if err := n.refreshHosts(t.Context()); err != nil {
		t.Fatal(err)
	}
	h := n.hosts.Get(host.Orca).(*orcaHost)
	n.agentTerminalOpened(h, host.PaneRef{Kind: host.Orca, ID: "tab1:leaf1"}, sidA)
	o.SetProcess("term_1", orcarttest.Running("vi", orcaShellPID))
	o.SetProcess("term_2", orcarttest.Running("htop", orcaShellPID))

	res, err := n.listPanes(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	n.paneForegrounds(t.Context(), &res)
	items := map[string]proto.PaneItem{}
	for _, hp := range res.Hosts {
		for _, p := range hp.Panes {
			items[p.Pane] = p
		}
	}
	if p := items["orca:tab1:leaf1"]; p.AgentSession != sidA || p.Foreground != "vi" {
		t.Errorf("Agent's terminal: %+v", p)
	}
	if p := items["orca:tab2:leaf2"]; p.AgentSession != "" || p.Foreground != "htop" {
		t.Errorf("user's terminal: %+v", p)
	}

	// Something runs in it: listed as kept, not closed.
	out, err := n.closeFinished(t.Context(), "", false)
	if err != nil {
		t.Fatal(err)
	}
	if closed, kept := out["closed"].([]finishedTerminal), out["kept"].([]finishedTerminal); len(closed) != 0 || len(kept) != 1 ||
		kept[0].Pane != "orca:tab1:leaf1" || kept[0].SessionID != sidA {
		t.Fatalf("busy: %+v", out)
	}
	// Its shell at rest: closed, the user's terminal untouched.
	o.SetProcess("term_1", orcarttest.ShellAtRest(orcaShellPID))
	o.SetProcess("term_2", orcarttest.ShellAtRest(orcaShellPID))
	out, err = n.closeFinished(t.Context(), "", true)
	if err != nil {
		t.Fatal(err)
	}
	if closed := out["closed"].([]finishedTerminal); len(closed) != 1 || closed[0].Pane != "orca:tab1:leaf1" {
		t.Fatalf("preview: %+v", out)
	}
	if w := o.Writes(); len(w) != 0 {
		t.Fatalf("the preview closed %v", w)
	}
	if _, err := n.closeFinished(t.Context(), "", false); err != nil {
		t.Fatal(err)
	}
	if w := o.Writes(); len(w) != 1 || !w[0].Close || w[0].Handle != "term_1" {
		t.Fatalf("closed %v", w)
	}
}

// A Resume within the grace period runs in the shell the Agent left on Orca, as on herdr: no new terminal, the
// session's launcher with --resume typed into the kept shell after Orca read it again with only its shell in front.
// Something running there instead keeps it out: a new terminal opens and the kept one gets nothing.
func TestOrcaResumeInTheKeptShell(t *testing.T) {
	for _, busy := range []bool{false, true} {
		t.Run(map[bool]string{false: "at rest", true: "busy"}[busy], func(t *testing.T) {
			withOrcaShell(t, "-zsh")
			n, _, o, _, home := orcaNode(t)
			n.claudeStart, n.claudeReady = 200*time.Millisecond, 200*time.Millisecond // the fake terminal never runs claude
			projDir := mkdir(t, filepath.Join(home, "my-project"))
			sub := mkdir(t, filepath.Join(projDir, "svc"))
			o.SetWorktrees(orcarttest.Worktree("repo1::"+projDir, projDir, "refs/heads/main"))
			kept := orcarttest.Terminal("term_k", "tabK", "leafK", "repo1::"+projDir, projDir, "refs/heads/main", "zsh", "claude")
			o.SetTerminals(kept)
			const id = "0e000000-0000-4000-8000-000000000017"
			writeTranscript(t, home, sub, id, time.Now().Add(-time.Hour), `{"type":"custom-title","customTitle":"x"}`)
			if err := n.refreshHosts(t.Context()); err != nil {
				t.Fatal(err)
			}
			h := n.hosts.Get(host.Orca).(*orcaHost)
			n.agentTerminalOpened(h, host.PaneRef{Kind: host.Orca, ID: "tabK:leafK"}, id)
			if busy {
				o.SetProcess("term_k", orcarttest.Running("npm", orcaShellPID))
			} else {
				o.SetProcess("term_k", orcarttest.ShellAtRest(orcaShellPID))
			}
			starts := orcaTypedStarts(o)
			o.Reset()
			_, _ = request(t, n, "session.start", map[string]any{"session_id": id, "resume_session_id": id, "cwd": sub})
			waitFor(t, "the resume typed", func() bool { return strings.Contains(strings.Join(starts(), "\n"), "--resume "+id) })
			sends := o.Params("terminal.send")
			if busy {
				if c := o.Trace("terminal.create"); len(c) != 1 {
					t.Fatalf("busy kept shell: terminal.create %v", c)
				}
				for _, p := range sends {
					if p["terminal"] == "term_k" {
						t.Fatalf("typed into the busy kept shell: %v", p)
					}
				}
				return
			}
			if c := o.Trace("terminal.create"); len(c) != 0 {
				t.Fatalf("opened a new terminal: %v", c)
			}
			if len(sends) == 0 || sends[0]["terminal"] != "term_k" || sends[0]["expectedIncarnationId"] != "inc-term_k" {
				t.Fatalf("sends %v", sends)
			}
			if text, _ := sends[0]["text"].(string); !strings.HasPrefix(text, "cd -- "+shellQuote(sub)+" && ") {
				t.Errorf("not started in the session's folder: %q", text)
			}
			if inv := o.Invalid(); len(inv) != 0 {
				t.Errorf("params Orca would refuse: %v", inv)
			}
		})
	}
}
