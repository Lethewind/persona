//go:build !node_shard || node_host

package node

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/hostproc"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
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

func TestHerdrPaneShellAtRest(t *testing.T) {
	const shell = 4100
	for _, tc := range []struct {
		name  string
		info  map[string]any
		procs map[int]proc
		want  bool
	}{
		{"shell alone, no shell pid", map[string]any{"foreground_processes": []any{
			map[string]any{"pid": 1, "name": "zsh", "argv0": "-zsh"}}}, nil, true},
		{"argv only (herdr 0.9.5+)", map[string]any{"foreground_processes": []any{
			map[string]any{"pid": 1, "name": "", "argv": []any{"bash"}}}}, nil, true},
		{"nothing in front", map[string]any{"foreground_processes": []any{}}, nil, false},
		{"editor in front", map[string]any{"foreground_processes": []any{
			map[string]any{"pid": 1, "name": "zsh", "argv0": "-zsh"}, map[string]any{"pid": 2, "name": "vim", "argv0": "vim"}}}, nil, false},
		{"shell running a command", map[string]any{"foreground_processes": []any{
			map[string]any{"pid": 1, "name": "bash", "argv0": "bash", "argv": []any{"bash", "-c", "make watch"}}}}, nil, false},
		{"shell running a script", map[string]any{"foreground_processes": []any{
			map[string]any{"pid": 1, "name": "bash", "argv0": "bash", "argv": []any{"bash", "build.sh"}}}}, nil, false},
		{"background job behind the shell", map[string]any{"shell_pid": shell, "foreground_processes": []any{
			map[string]any{"pid": shell, "name": "zsh", "argv0": "-zsh"}}},
			map[int]proc{shell: {ppid: 1, cmd: "zsh"}, shell + 1: {ppid: shell, cmd: "sleep"}}, false},
		{"stopped job behind the shell", map[string]any{"shell_pid": shell, "foreground_processes": []any{
			map[string]any{"pid": shell, "name": "zsh", "argv0": "-zsh"}}},
			map[int]proc{shell: {ppid: 1, cmd: "zsh"}, shell + 2: {ppid: shell, cmd: "vim"}}, false},
		{"only a prompt helper behind the shell", map[string]any{"shell_pid": shell, "foreground_processes": []any{
			map[string]any{"pid": shell, "name": "zsh", "argv0": "-zsh"}}},
			map[int]proc{shell: {ppid: 1, cmd: "zsh"}, shell + 3: {ppid: shell, cmd: "gitstatusd-linu"}}, true},
		{"grandchild of another process", map[string]any{"shell_pid": shell, "foreground_processes": []any{
			map[string]any{"pid": shell, "name": "zsh", "argv0": "-zsh"}}},
			map[int]proc{shell: {ppid: 1, cmd: "zsh"}, 9000: {ppid: 1, cmd: "node"}}, true},
		{"shell pid not on this machine", map[string]any{"shell_pid": shell, "foreground_processes": []any{
			map[string]any{"pid": shell, "name": "zsh", "argv0": "-zsh"}}},
			map[int]proc{1: {cmd: "init"}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			f.reply("pane.process_info", map[string]any{"process_info": tc.info})
			h := newTestHerdrHost(&herdr.Client{Socket: f.sock}, func(context.Context) (map[int]hostproc.Proc, error) {
				if tc.procs == nil {
					t.Error("read the process table without a shell pid")
				}
				return hostProcListerFrom(tc.procs)(context.Background())
			})
			got, err := h.PaneShellAtRest(t.Context(), host.ParsePane("w1:p1"))
			if err != nil || got != tc.want {
				t.Fatalf("PaneShellAtRest = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

// A process table that cannot be read is an error, never "at rest".
func TestHerdrPaneShellAtRestProcessTableError(t *testing.T) {
	f := newFakeHerdr(t)
	zshWithShellPID(f, 4100)
	h := newTestHerdrHost(&herdr.Client{Socket: f.sock}, func(context.Context) (map[int]hostproc.Proc, error) {
		return nil, errors.New("no process table")
	})
	if got, err := h.PaneShellAtRest(t.Context(), host.ParsePane("w1:p1")); err == nil || got {
		t.Fatalf("PaneShellAtRest = %v, %v; want an error", got, err)
	}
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
	for _, got := range rounds(t, n, t0, 0, testGrace, 3*testGrace) {
		if len(got) != 0 {
			t.Fatalf("closed a terminal with a background job: %q", got)
		}
	}
	closesNothing(t, f)
	delete(procs, shell+1)
	if got := rounds(t, n, t0, 4*testGrace, 5*testGrace-time.Second); len(got[0]) != 0 || len(got[1]) != 0 {
		t.Fatalf("closed before a fresh grace period: %q", got)
	}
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
	if got := rounds(t, n, t0, 0); len(got[0]) != 0 {
		t.Fatalf("closed at once: %q", got)
	}
	f.reply("pane.process_info", herdrFail{Code: "internal", Message: "engine busy"})
	if got := rounds(t, n, t0, testGrace/2, testGrace); len(got[0]) != 0 || len(got[1]) != 0 {
		t.Fatalf("closed without a clean read: %q", got)
	}
	closesNothing(t, f)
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
		n.panes = map[string]string{}
		n.herdrTabMarks = map[string]herdrTabMark{"w1:p1": {server: "1", id: sidA}}
		n.mu.Unlock()
		for _, got := range rounds(t, n, time.Now(), 0, testGrace, 3*testGrace) {
			if len(got) != 0 {
				t.Fatalf("closed a pane on a stale mark: %q", got)
			}
		}
		closesNothing(t, f)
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
	n.panes = map[string]string{}
	n.mu.Unlock()
	for _, got := range rounds(t, n, time.Now(), 0, testGrace, 3*testGrace) {
		if len(got) != 0 {
			t.Fatalf("closed the user's shell: %q", got)
		}
	}
	closesNothing(t, f)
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
	n.setTermStream(sidA, newTestStream(func() {}, nil))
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

// The same session moving to a new pane drops its binding to the old one.
func TestBindPaneDropsStaleBinding(t *testing.T) {
	n, _, _ := herdrNode(t)
	n.bindPane("w1:p1", sidA)
	n.bindPane("w1:p2", sidB)
	n.bindPane("w1:p3", sidA)
	n.mu.Lock()
	defer n.mu.Unlock()
	if _, ok := n.panes["w1:p1"]; ok || n.panes["w1:p3"] != sidA || n.panes["w1:p2"] != sidB {
		t.Fatalf("panes = %v", n.panes)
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
		n.mu.Lock()
		delete(n.layouts, host.Herdr) // the pane appeared after the last snapshot
		n.mu.Unlock()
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
func TestPutAgentStatePersonaTabOwnership(t *testing.T) {
	n, _, cwd := keptAgent(t)
	launch, ok := n.hosts.Get(host.Herdr).(host.Launcher)
	if !ok {
		t.Fatal("herdr is no launcher")
	}
	n.putAgentState(t.Context(), launch, sidB, sessionState{Launcher: "claude", Cwd: cwd, Pane: "w1:p7"})
	if st, _ := n.state.get(sidB); !st.PersonaTab {
		t.Fatal("a pane Persona opened is not recorded as Persona's")
	}
	adopted := withAdoptedPane(t.Context(), &host.Created{}, nil)
	n.putAgentState(adopted, launch, sidC, sessionState{Launcher: "claude", Cwd: cwd, Pane: "w1:p8"})
	if st, _ := n.state.get(sidC); st.PersonaTab {
		t.Fatal("an adopted pane is recorded as Persona's")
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
