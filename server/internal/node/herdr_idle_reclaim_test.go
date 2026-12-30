//go:build !node_shard || node_host

package node

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/proto"
)

// Regression tests for the idle herdr terminal reclaim gaps left after #18179: a background job behind the shell, a
// transient engine error, a lost persona_tab mark, a session that moved panes, a hub reconnect and a symlinked
// working directory. Everything runs against the fake herdr socket and an injected process table.

// withProcs makes the node's herdr host read procs instead of the machine's own process table.
func withProcs(t *testing.T, n *Node, procs map[int]proc) {
	t.Helper()
	hh, ok := n.hosts.Get(host.Herdr).(*herdrHost)
	if !ok {
		t.Fatal("no herdr host")
	}
	hh.SetProcLister(hostProcListerFrom(procs))
}

// A finished Agent's terminal with a job still running behind its shell (a dev server started with &, a stopped
// editor) is never reclaimed, however long it sits; once the job ends, it is after a fresh grace period.
func TestFinishedTerminalKeepsBackgroundJob(t *testing.T) {
	n, f, cwd := keptAgent(t)
	const shell = 4200
	f.reply("session.snapshot", snapshot(nil, nil, nil, []any{shellPane("w1:p1", "w1:t1", "w1", cwd, sidA)}))
	f.setScreen("w1:p1", "% ")
	zshWithShellPID(f, shell)
	procs := map[int]proc{shell: {ppid: 1, cmd: "zsh"}, shell + 1: {ppid: shell, cmd: "node"}}
	withProcs(t, n, procs)
	t0 := time.Now()
	staysOpen(t, n, f, t0, 0, testGrace, 3*testGrace)
	delete(procs, shell+1)
	staysOpen(t, n, f, t0, 4*testGrace, 5*testGrace-time.Second)
	if got := rounds(t, n, t0, 5*testGrace); !slices.Equal(got[0], []string{"w1:p1"}) {
		t.Fatalf("after the job ended and the grace period closed %q", got[0])
	}
}

// One failed engine read in the middle of the grace period neither closes the terminal nor restarts its clock.
func TestFinishedTerminalTransientErrorKeepsClock(t *testing.T) {
	n, f, cwd := keptAgent(t)
	f.reply("session.snapshot", snapshot(nil, nil, nil, []any{shellPane("w1:p1", "w1:t1", "w1", cwd, sidA)}))
	f.setScreen("w1:p1", "done.\n% ")
	t0 := time.Now()
	staysOpen(t, n, f, t0, 0)
	f.reply("pane.process_info", herdrFail{Code: "internal", Message: "engine busy"})
	staysOpen(t, n, f, t0, testGrace/2, testGrace)
	zshInFront(f)
	if got := rounds(t, n, t0, testGrace+time.Second); !slices.Equal(got[0], []string{"w1:p1"}) {
		t.Fatalf("the failed reads restarted the grace period: closed %q", got[0])
	}
}

// A pane whose persona_tab report failed when Persona opened it is still reclaimed through the node's own mark for
// that herdr server; a mark from an earlier herdr server (a restart can reuse pane ids) is dropped, never trusted.
func TestFinishedTerminalHerdrTabMarkFallback(t *testing.T) {
	t.Run("same server", func(t *testing.T) {
		n, f, cwd := keptAgent(t)
		f.reply("session.snapshot", snapshot(nil, nil, nil, []any{shellPane("w1:p1", "w1:t1", "w1", cwd, "")}))
		f.reply("pane.report_metadata", herdrFail{Code: "internal", Message: "not now"})
		f.setScreen("w1:p1", "% ")
		hh := n.hosts.Get(host.Herdr).(*herdrHost)
		n.mu.Lock()
		n.herdrTabMarks = map[string]herdrTabMark{"w1:p1": {server: hh.Client().ServerID(), id: sidA}}
		n.mu.Unlock()
		if got := rounds(t, n, time.Now(), 0, testGrace); !slices.Equal(got[1], []string{"w1:p1"}) {
			t.Fatalf("closed %q", got)
		}
		n.mu.Lock()
		_, left := n.herdrTabMarks["w1:p1"]
		n.mu.Unlock()
		if left {
			t.Error("the mark outlived the pane it was for")
		}
	})
	t.Run("earlier server", func(t *testing.T) {
		n, f, cwd := keptAgent(t)
		f.reply("session.snapshot", snapshot(nil, nil, nil, []any{shellPane("w1:p1", "w1:t1", "w1", cwd, "")}))
		f.setScreen("w1:p1", "% ")
		n.mu.Lock()
		n.panes = boundPanes(nil)
		n.herdrTabMarks = map[string]herdrTabMark{"w1:p1": {server: "1", id: sidA}}
		n.mu.Unlock()
		staysOpen(t, n, f, time.Now(), 0, testGrace, 3*testGrace)
		n.mu.Lock()
		_, left := n.herdrTabMarks["w1:p1"]
		n.mu.Unlock()
		if left {
			t.Error("kept a mark from an earlier herdr server")
		}
	})
}

// A user's own shell with no persona_tab mark and no node mark is never closed (no false ownership).
func TestFinishedTerminalUnmarkedShellStays(t *testing.T) {
	n, f, cwd := keptAgent(t)
	f.reply("session.snapshot", snapshot(nil, nil, nil, []any{shellPane("w1:p1", "w1:t1", "w1", cwd, "")}))
	f.setScreen("w1:p1", "% ")
	n.mu.Lock()
	n.panes = boundPanes(nil)
	n.mu.Unlock()
	staysOpen(t, n, f, time.Now(), 0, testGrace, 3*testGrace)
}

// When a session moved on to another pane, its old shell is reclaimed even while a client watches the session (in its
// new pane); the pane it runs in now is never touched.
func TestFinishedTerminalSessionMovedPanes(t *testing.T) {
	n, f, cwd := keptAgent(t)
	f.reply("session.snapshot", snapshot(nil, nil,
		[]any{claudeAgent(sidA, proto.StatusIdle, "w1:p2", "w1:t2", "w1", cwd, "")},
		[]any{shellPane("w1:p1", "w1:t1", "w1", cwd, sidA), claudePane(sidA, "w1:p2", "w1:t2", "w1", cwd)}))
	f.setScreen("w1:p1", "% ")
	listSessions(t, n)
	n.terms.Set(sidA, newTestStream(func() {}, nil))
	got := rounds(t, n, time.Now(), 0, testGrace)
	if !slices.Equal(got[1], []string{"w1:p1"}) {
		t.Fatalf("closed %q", got)
	}
	for _, c := range f.trace("pane.close", "tab.close") {
		if c == call("pane.close", map[string]any{"pane_id": "w1:p2"}) || c == call("tab.close", map[string]any{"tab_id": "w1:t2"}) {
			t.Fatalf("closed the pane the session runs in: %v", c)
		}
	}
}

// The same session moving to a new pane drops its binding to the old one, and a grant ends with the binding it was for.
func TestBindPaneDropsStaleBinding(t *testing.T) {
	n, _, _ := herdrNode(t)
	first, second := bindReadonlyReport(t, n, "w1:p1", sidA), bindReadonlyReport(t, n, "w1:p2", sidB)
	n.bindPaneSeen("w1:p1", sidA, time.Now)
	n.bindPaneSeen("w1:p2", sidB, time.Now)
	if reg := n.readonlyReports.Make(); !reg.Has(first) || !reg.Has(second) {
		t.Fatal("a repeated hook ended the grant of an unchanged binding")
	}
	n.bindPaneSeen("w1:p3", sidA, time.Now)
	if n.panes.View().Session("w1:p1") != "" || n.panes.View().Session("w1:p3") != sidA || n.panes.View().Session("w1:p2") != sidB || n.readonlyReports.Make().Has(first) || !n.readonlyReports.Make().Has(second) {
		t.Fatalf("panes = %v", maps.Collect(n.panes.View().All()))
	}
	if n.bindPaneSeen("w1:p2", sidC, time.Now); n.readonlyReports.Make().Has(second) {
		t.Fatal("the pane's next session left the previous one's grant")
	}
}

// A hub reconnect hands the grace clocks and marks to the next connection's Node: a reconnect never restarts a
// terminal's grace period, and what the new Node already knows wins.
func TestFinishedTerminalsSurviveReconnect(t *testing.T) {
	old, _ := testNode(t)
	since := time.Now().Add(-time.Hour)
	blocked := time.Now().Add(-40 * time.Minute)
	old.finishedSince = map[string]finishedClock{"w1:p1": {since: since, screen: [32]byte{1}}}
	old.blockedAt = map[string]time.Time{"w1:p2": blocked}
	old.agentTerms = map[string]string{"orca:t1": sidA}
	old.agentRoots = map[string]bool{"w1:p4": true}
	old.herdrTabMarks = map[string]herdrTabMark{"w1:p5": {server: "7", id: sidB}}
	carry := &finishedCarry{}
	old.handOverFinishedTerminals(carry)

	next, _ := testNode(t)
	next.finishedSince = map[string]finishedClock{"w1:p9": {since: time.Now()}}
	next.agentTerms = map[string]string{"orca:t1": sidB}
	next.adoptFinishedTerminals(carry)
	if c := next.finishedSince["w1:p1"]; !c.since.Equal(since) || c.screen != [32]byte{1} || time.Since(c.since) < 30*time.Minute {
		t.Fatalf("grace clock reset or not carried: %+v", next.finishedSince)
	}
	if got := next.blockedAt["w1:p2"]; !got.Equal(blocked) {
		t.Fatalf("blockedAt clock reset on reconnect: %v want %v", got, blocked)
	}
	if _, ok := next.finishedSince["w1:p9"]; !ok {
		t.Fatal("dropped the new Node's own clock")
	}
	if next.agentTerms["orca:t1"] != sidB {
		t.Fatalf("the carried record overrode the new Node's: %v", next.agentTerms)
	}
	if !next.agentRoots["w1:p4"] || next.herdrTabMarks["w1:p5"] != (herdrTabMark{server: "7", id: sidB}) {
		t.Fatalf("roots %v marks %v", next.agentRoots, next.herdrTabMarks)
	}
	// Handed over once: a second Node gets nothing more.
	third, _ := testNode(t)
	third.adoptFinishedTerminals(carry)
	if len(third.finishedSince) != 0 || len(third.herdrTabMarks) != 0 {
		t.Fatalf("carried twice: %v %v", third.finishedSince, third.herdrTabMarks)
	}
	third.adoptFinishedTerminals(nil)
	third.handOverFinishedTerminals(nil)
}

// Explicit Close after the Agent exited closes a pane whose directory is a symlinked spelling of the session's,
// but never a shell with a job behind it.
func TestExplicitCloseAfterExitSymlinkAndBackgroundJob(t *testing.T) {
	t.Run("symlinked cwd", func(t *testing.T) {
		n, f, cwd := keptAgent(t)
		link := filepath.Join(filepath.Dir(cwd), "proj-link")
		if err := os.Symlink(cwd, link); err != nil {
			t.Fatal(err)
		}
		n.state.put(sidA, sessionState{Launcher: "claude", Cwd: link, Pane: "w1:p1"})
		if _, err := request(t, n, "session.close", map[string]any{"session_id": sidA}); err != nil {
			t.Fatal(err)
		}
		if calls := f.trace("pane.close", "tab.close"); len(calls) != 1 {
			t.Fatalf("closed %v", calls)
		}
	})
	t.Run("different directory", func(t *testing.T) {
		n, f, cwd := keptAgent(t)
		other := mkdir(t, filepath.Join(filepath.Dir(cwd), "other"))
		n.state.put(sidA, sessionState{Launcher: "claude", Cwd: other, Pane: "w1:p1"})
		_, _ = request(t, n, "session.close", map[string]any{"session_id": sidA})
		closesNothing(t, f)
	})
	t.Run("background job", func(t *testing.T) {
		n, f, cwd := keptAgent(t)
		const shell = 4300
		zshWithShellPID(f, shell)
		withProcs(t, n, map[int]proc{shell: {ppid: 1, cmd: "zsh"}, shell + 1: {ppid: shell, cmd: "python3"}})
		n.state.put(sidA, sessionState{Launcher: "claude", Cwd: cwd, Pane: "w1:p1"})
		if _, err := request(t, n, "session.close", map[string]any{"session_id": sidA}); err == nil {
			t.Fatal("Close of a shell with a background job succeeded")
		}
		closesNothing(t, f)
	})
}

// Archive and close of an Agent that already quit closes the shell it left and says so (retire after_exit), even
// when the node's last snapshot no longer listed that pane; a job behind the shell keeps it.
func TestRetireAfterExitReportsClosed(t *testing.T) {
	t.Run("closes", func(t *testing.T) {
		n, f, cwd := keptAgent(t)
		n.state.put(sidA, sessionState{Launcher: "claude", Cwd: cwd, Pane: "w1:p1"})
		n.panes.AcceptLayout(n.panes.View().Epoch(), host.Herdr, 0, panes.NewLayout(nil, nil, nil, nil, time.Time{})) // the pane appeared after the last snapshot
		res, err := request(t, n, "session.retire", map[string]any{"session_id": sidA, "close_terminal": true, "after_exit": true})
		if err != nil || res["closed"] != true {
			t.Fatalf("retire = %v, %v", res, err)
		}
		if calls := f.trace("pane.close", "tab.close"); len(calls) != 1 {
			t.Fatalf("closed %v", calls)
		}
	})
	t.Run("keeps a busy shell", func(t *testing.T) {
		n, f, cwd := keptAgent(t)
		const shell = 4400
		zshWithShellPID(f, shell)
		withProcs(t, n, map[int]proc{shell: {ppid: 1, cmd: "zsh"}, shell + 1: {ppid: shell, cmd: "tail"}})
		n.state.put(sidA, sessionState{Launcher: "claude", Cwd: cwd, Pane: "w1:p1"})
		res, _ := request(t, n, "session.retire", map[string]any{"session_id": sidA, "close_terminal": true, "after_exit": true})
		if res["closed"] == true {
			t.Fatalf("retire closed a busy shell: %v", res)
		}
		closesNothing(t, f)
	})
}

// Persona-opened herdr panes are recorded as Persona's (a herdr restart may drop the persona_tab token); a pane
// adopted with Run Agent Here is not, so it is never taken for one later.
func TestStartRecordsPersonaTabOwnership(t *testing.T) {
	n, _, cwd := keptAgent(t)
	launch, ok := n.hosts.Get(host.Herdr).(host.Launcher)
	if !ok {
		t.Fatal("herdr is no launcher")
	}
	n.state.startOtherAgent(t.Context(), sidB, n.resolveAlias, startPlaceOf(t.Context(), launch, "w1:p7", sidB), "claude", cwd, "", "", false)
	if st, _ := n.state.get(sidB); !st.PersonaTab {
		t.Fatal("a pane Persona opened is not recorded as Persona's")
	}
	adopted := withAdoptedPane(t.Context(), &host.Created{}, nil)
	n.state.startOtherAgent(adopted, sidC, n.resolveAlias, startPlaceOf(adopted, launch, "w1:p8", sidC), "claude", cwd, "", "", false)
	if st, _ := n.state.get(sidC); st.PersonaTab {
		t.Fatal("an adopted pane is recorded as Persona's")
	}
}

// A start in a pane the user gave turns out to run a session known before: that one keeps its tab's mark and its task's
// workspace, which a look at the placeholder's record would not find.
func TestAStartKeepsThePlaceOfTheSessionItRuns(t *testing.T) {
	n, _, cwd := keptAgent(t)
	const pane, fallback = "w1:p8", "omp-w1-p8"
	n.state.put(sidC, sessionState{Launcher: "omp", Cwd: cwd, Pane: pane, PersonaTab: true, TaskID: "task", WorkspaceID: "w1", WorkspaceLabel: "Task"})
	seedAlias(n, fallback, sidC, pane)
	ctx, space := withTaskSpace(withAdoptedPane(t.Context(), &host.Created{}, nil), "task", "", "Other")
	space.adopted = true
	place := startPlaceOf(ctx, n.hosts.Get(host.Herdr).(host.Launcher), pane, fallback)
	id := n.state.startOtherAgent(ctx, fallback, n.resolveAlias, place, "omp", cwd, "", "", false)
	if st, _ := n.state.get(sidC); id != sidC || !st.PersonaTab || st.WorkspaceID != "w1" || st.WorkspaceLabel != "Task" {
		t.Fatalf("%s: tab marked %v, workspace %q %q", id, st.PersonaTab, st.WorkspaceID, st.WorkspaceLabel)
	}
}

// The resting-state classifier: a pane gone or finished is busy (its clock dropped), an engine error is unknown.
func TestFinishedAtRestStates(t *testing.T) {
	n, f, cwd := keptAgent(t)
	f.reply("session.snapshot", snapshot(nil, nil, nil, []any{shellPane("w1:p1", "w1:t1", "w1", cwd, sidA)}))
	f.setScreen("w1:p1", "% ")
	if err := n.refreshHosts(t.Context()); err != nil {
		t.Fatal(err)
	}
	cs := n.finishedPanes(time.Time{}, "w1:p1", nil)
	if len(cs) != 1 {
		t.Fatalf("finished panes %v", cs)
	}
	if _, st := n.finishedAtRest(t.Context(), cs[0]); st != restAtRest {
		t.Fatalf("at rest = %v", st)
	}
	f.reply("pane.process_info", herdrFail{Code: "pane_not_found", Message: "pane not found"})
	if _, st := n.finishedAtRest(t.Context(), cs[0]); st != restBusy {
		t.Fatalf("gone pane = %v", st)
	}
	f.reply("pane.process_info", herdrFail{Code: "internal", Message: "boom"})
	if _, st := n.finishedAtRest(t.Context(), cs[0]); st != restUnknown {
		t.Fatalf("engine error = %v", st)
	}
	zshInFront(f)
	f.handle("pane.read", func(map[string]any) any { return herdrFail{Code: "internal", Message: "boom"} })
	if _, st := n.finishedAtRest(t.Context(), cs[0]); st != restUnknown {
		t.Fatalf("unreadable screen = %v", st)
	}
}
