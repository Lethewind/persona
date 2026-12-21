//go:build !node_shard || node_host

package node

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
)

// stubOrcaPaneEnv makes paneEnvOfPID name pane (an Orca pane key, without the "orca:" prefix) for pid and nothing
// for every other process. The test process often inherits a real engine pane variable; these tests choose.
func stubOrcaPaneEnv(t *testing.T, pid int, pane string) {
	t.Helper()
	old := paneEnvOfPID
	paneEnvOfPID = func(got int) map[string]string {
		if got == pid && pane != "" {
			return map[string]string{orcaPaneEnv: pane}
		}
		return nil
	}
	t.Cleanup(func() { paneEnvOfPID = old })
}

func missProcessRead(n *Node, pane string) {
	n.mu.Lock()
	n.panePIDs[pane] = panePID{pid: 0, checked: time.Now()}
	n.mu.Unlock()
}

func orcaWaiting(t *testing.T, pid int) (*Node, *orcarttest.Fake, *fakeProcs, string) {
	t.Helper()
	n, _, o, procs, home := orcaNode(t)
	writeTranscript(t, home, orcaCwd, sidA, time.Now().Add(-time.Hour), `{"type":"custom-title","customTitle":"fork"}`)
	writeClaudePID(t, home, pid, sidA)
	o.SetTerminals(orcaTerm("term_1", "tab1", "leaf1", "claude"))
	o.SetWorktrees(orcarttest.Worktree("repo::"+orcaCwd, orcaCwd, "refs/heads/feature-x",
		orcarttest.Agent("tab1:leaf1", "claude", "waiting")))
	procs.set("tab1:leaf1", orcaProc{pid: pid, agent: "claude"})
	return n, o, procs, home
}

// A forked session, and one a /resume in the terminal switched to, stays the pane's session when the process
// read misses. A stale hook binding and a newer parent transcript must not take the pane back.
func TestOrcaForkAndResumeStayOnTheProcessSession(t *testing.T) {
	const pane = "orca:tab1:leaf1"
	pid := os.Getpid()
	n, _, _, home := orcaWaiting(t, pid)
	stubOrcaPaneEnv(t, pid, "tab1:leaf1")
	writeTranscript(t, home, orcaCwd, sidB, time.Now(), `{"type":"custom-title","customTitle":"parent"}`)
	n.mu.Lock()
	n.panes[pane] = sidB // the start/hook binding still names the parent
	n.mu.Unlock()

	listed := byID(listSessions(t, n))
	if listed[sidA].PaneID != pane {
		t.Fatalf("fork not listed in the pane: %+v", listed[sidA])
	}
	if listed[sidB].PaneID == pane {
		t.Fatal("the parent took the pane from the process")
	}

	missProcessRead(n, pane)
	if got := byID(listSessions(t, n))[sidA]; got.PaneID != pane {
		t.Fatalf("empty process read gave the pane back to the parent: %+v", got)
	}

	writeClaudePID(t, home, pid, sidC) // /resume in the terminal: the same process, the other session
	n.mu.Lock()
	delete(n.panePIDs, pane)
	n.mu.Unlock()
	if got := byID(listSessions(t, n))[sidC]; got.PaneID != pane {
		t.Fatalf("resume did not take the pane: %+v", got)
	}
	missProcessRead(n, pane)
	listed = byID(listSessions(t, n))
	if listed[sidC].PaneID != pane || listed[sidA].PaneID == pane || listed[sidB].PaneID == pane {
		t.Fatalf("empty read after resume bounced: fork %q parent %q resumed %q",
			listed[sidA].PaneID, listed[sidB].PaneID, listed[sidC].PaneID)
	}
}

// A message to the session in that pane is typed there, including after the live list lost the row, and is not
// refused open_elsewhere or resumed into a new terminal.
func TestOrcaSendTypesIntoTheDrivenPane(t *testing.T) {
	withSubmitGrace(t, 50*time.Millisecond)
	const pane = "orca:tab1:leaf1"
	pid := os.Getpid()
	n, o, _, home := orcaWaiting(t, pid)
	stubOrcaPaneEnv(t, pid, "tab1:leaf1")
	writeTranscript(t, home, orcaCwd, sidB, time.Now(), `{"type":"custom-title","customTitle":"parent"}`)
	if byID(listSessions(t, n))[sidA].PaneID != pane {
		t.Fatal("not listed")
	}
	o.Reset()
	o.SetScreen("term_1", orcaClaudeScreen(orcaManualFooter))

	// The list no longer has the session, and a refresh cannot learn it from the process table. The process file
	// and the pane variable still name this terminal.
	n.mu.Lock()
	n.agents = map[string]host.Agent{}
	n.hostAgents = nil
	n.processSessions = nil
	n.panes[pane] = sidB
	n.panePIDs[pane] = panePID{pid: 0, checked: time.Now()}
	n.mu.Unlock()

	if _, err := request(t, n, "session.send", map[string]any{"session_id": sidA, "text": "the card answer"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond) // sleep-ok: past submitGrace, as TestOrcaSendChecksForADialogThenPrompts does
	pasted := false
	for _, line := range o.Trace("terminal.send") {
		if strings.Contains(line, "the card answer") {
			pasted = true
		}
	}
	if !pasted {
		t.Fatalf("not typed into the pane: %v", o.Trace())
	}
	if c := o.Trace("terminal.create"); len(c) != 0 {
		t.Fatalf("resumed into a new terminal: %v", c)
	}
}

// While Orca's socket is gone, a claude that still names the pane stays listed, blocked, and a send is not refused
// open_elsewhere and does not open another terminal. A cli with no pane variable is still refused.
func TestOrcaKeepsDrivenPaneWhileSocketIsDown(t *testing.T) {
	const pane = "orca:tab1:leaf1"
	pid := os.Getpid()
	n, o, _, _ := orcaWaiting(t, pid)
	stubOrcaPaneEnv(t, pid, "tab1:leaf1")
	listed := byID(listSessions(t, n))
	if listed[sidA].PaneID != pane || listed[sidA].Status != proto.StatusBlocked {
		t.Fatalf("before the blip: %+v", listed[sidA])
	}
	o.Stop()
	time.Sleep(time.Second) // sleep-ok: past orcaHost's one-second failed terminal.list cache
	listed = byID(listSessions(t, n))
	if listed[sidA].PaneID != pane || listed[sidA].Status != proto.StatusBlocked {
		t.Fatalf("socket down dropped the driven pane: %+v", listed[sidA])
	}
	_, err := request(t, n, "session.send", map[string]any{"session_id": sidA, "text": "hello"})
	if code, _ := refusalOf(t, err); code == openElsewhere {
		t.Fatalf("refused open_elsewhere while the pane is driven: %v", err)
	}
	if c := o.Trace("terminal.create"); len(c) != 0 {
		t.Fatalf("resumed into a new terminal: %v", c)
	}
}

// A claude in a terminal Persona does not drive (no engine pane variable) is still open_elsewhere, and nothing is
// started. The desktop app is covered by TestSendRefusedWhileOpenElsewhere.
func TestOrcaSendRefusedForExternalCli(t *testing.T) {
	pid := os.Getpid()
	n, _, o, _, home := orcaNode(t)
	stubOrcaPaneEnv(t, pid, "")
	writeTranscript(t, home, orcaCwd, sidA, time.Now(), `{"type":"custom-title","customTitle":"x"}`)
	writeClaudeSession(t, home, pid, sidA, "cli")
	_, err := request(t, n, "session.send", map[string]any{"session_id": sidA, "text": "hello"})
	if !isRefusal(err, openElsewhere) || !strings.Contains(err.Error(), "电脑上的一个终端") {
		t.Fatalf("external cli: %v", err)
	}
	if c := o.Trace("terminal.create", "terminal.send"); len(c) != 0 {
		t.Fatalf("typed or resumed: %v", c)
	}
}
