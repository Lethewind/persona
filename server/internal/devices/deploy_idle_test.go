package devices

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// An automatic update of a node that cannot hand over (a non-resident `personad node --stdio` over ssh) waits until
// nothing on the machine is at work: the upload and the reconnect that restarts the node would otherwise cut its
// Agents off mid-turn (#23086). A manual Redeploy still goes at once.

var busyRows = []proto.Session{{SessionID: "s1", State: proto.StateWorking, Status: proto.StatusWorking}}

// busyStdioMachine connects an ssh machine whose non-resident node runs another build than the hub's and has an Agent
// at work. The manager asks a busy node again after a millisecond, so the wait shows in the node's sessions.list calls.
func busyStdioMachine(t *testing.T, ctx context.Context, auto bool) (*Devices, *Machine, *buildNode, string) {
	t.Helper()
	return stdioMachineWith(t, ctx, auto, busyRows)
}

// stdioMachineWith is busyStdioMachine with rows as the node's sessions; prep runs before the machine connects.
func stdioMachineWith(t *testing.T, ctx context.Context, auto bool, rows []proto.Session, prep ...func(*Devices, *Machine)) (*Devices, *Machine, *buildNode, string) {
	return stdioMachineWithList(t, ctx, auto, rows, false, prep...)
}

// stdioNullListMachine connects an ssh node whose empty inventory is encoded as "sessions":null, as nodes through
// v0.24 do, without the empty-array conversion the current node uses.
func stdioNullListMachine(t *testing.T, ctx context.Context, auto bool) (*Devices, *Machine, *buildNode, string) {
	return stdioMachineWithList(t, ctx, auto, nil, true)
}

func stdioMachineWithList(t *testing.T, ctx context.Context, auto bool, rows []proto.Session, nullList bool, prep ...func(*Devices, *Machine)) (*Devices, *Machine, *buildNode, string) {
	t.Helper()
	hubNodeBinary(t, "linux", "amd64", "hub-build") // builds the binary with the go tool, before fakeSSH replaces PATH
	calls := fakeSSH(t)
	d := newTestDevices(t)
	d.mu.Lock()
	d.cfg.HubVersion = "hub-build"
	d.cfg.AutoUpdateNodes = auto
	d.ctx = ctx // the manager's context: the deployment runs under it
	d.mu.Unlock()
	n := &buildNode{
		info:         proto.NodeInfo{Hostname: "box", OS: "linux", Arch: "amd64", Version: "old-build"},
		rows:         rows,
		nullSessions: nullList,
	}
	m := newMachine(d, MachineConfig{ID: "box", Name: "box", Kind: "ssh", SSHHost: "box.invalid"})
	m.deployRetry = time.Millisecond
	m.dialNode = n.dial
	for _, f := range prep {
		f(d, m)
	}
	d.addEntry(m)
	runCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); m.run(runCtx) }()
	t.Cleanup(func() { cancel(); <-done })
	eventually(t, 5*time.Second, "box connected", func() bool { return m.reachable() && n.seen("sessions.list") > 0 })
	m.mu.Lock()
	linked := m.rpcDeploymentLocked()
	m.mu.Unlock()
	if linked {
		t.Fatal("the fixture must exercise the non-RPC ssh deploy")
	}
	return d, m, n, calls
}

func deployState(m *Machine) (deploying bool, phase string, handoff bool, deployErr string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.deploying, m.deployPhase, m.updateHandoff, m.deployErr
}

func (n *buildNode) setRows(rows []proto.Session) {
	n.mu.Lock()
	n.rows = rows
	n.mu.Unlock()
}

// waitAskedAgain waits until the node has been asked whether it is idle three more times, or something was sent over
// ssh: the machine is then either held by the gate or already being restarted.
func waitAskedAgain(t *testing.T, n *buildNode, calls string) {
	t.Helper()
	base := n.seen("sessions.list")
	eventually(t, 5*time.Second, "the busy node asked again or the build sent", func() bool {
		return len(sshCalls(t, calls)) > 0 || n.seen("sessions.list") >= base+3
	})
}

func deployRecord(t *testing.T, d *Devices, m *Machine) (nodeDeployRecord, bool) {
	t.Helper()
	var record nodeDeployRecord
	found, err := d.opts.Store.(*memStore).Setting(context.Background(), m.deployRecordKey(), &record)
	if err != nil {
		t.Fatal(err)
	}
	return record, found
}

func TestAutoUpdateOfBusyStdioNodeWaitsForIdle(t *testing.T) {
	d, m, n, calls := busyStdioMachine(t, context.Background(), true)
	eventually(t, 5*time.Second, "the automatic update started", func() bool {
		deploying, _, _, _ := deployState(m)
		return deploying || len(sshCalls(t, calls)) > 0
	})
	waitAskedAgain(t, n, calls)
	if got := len(sshCalls(t, calls)); got != 0 {
		t.Fatalf("the build was sent while an Agent worked (%d ssh calls)", got)
	}
	deploying, phase, handoff, _ := deployState(m)
	if !deploying || phase != "waiting_idle" {
		t.Fatalf("busy machine: deploying=%v phase=%q, want waiting_idle", deploying, phase)
	}
	if handoff {
		t.Fatal("waiting for idle paused new headless turns")
	}
	if _, found := deployRecord(t, d, m); found {
		t.Fatal("an update still waiting recorded an outcome")
	}

	// The fleet update does not wait on a machine whose work goes on.
	fleet := make(chan struct{})
	go func() { defer close(fleet); d.updateNodes(context.Background()) }()
	select {
	case <-fleet:
	case <-time.After(10 * time.Second):
		t.Fatal("updateNodes held on a machine waiting for idle")
	}

	// Idle now: the build goes, and its outcome is kept (this fake ssh refuses, so it is a failure).
	n.setRows(nil)
	eventually(t, 5*time.Second, "the build sent once idle", func() bool { return len(sshCalls(t, calls)) > 0 })
	eventually(t, 5*time.Second, "the outcome kept", func() bool {
		record, found := deployRecord(t, d, m)
		return found && record.Target == "hub-build"
	})
	if record, _ := deployRecord(t, d, m); record.State != "failed" {
		t.Fatalf("record after an install the fake ssh refused: %+v", record)
	}
	if got := len(sshCalls(t, calls)); got != 1 {
		t.Fatalf("ssh called %d times, want 1", got)
	}
}

// A node that lists no sessions but encodes the empty inventory as "sessions":null (every node through v0.24 does,
// including v0.10.1) is idle: the explicit null is a complete empty list, not a list the node did not give. Before the
// fix the hub read it as incomplete and waited for idle forever, so the automatic update never reached transfer.
func TestAutoUpdateOfNodeWithNullSessionListGoesIdle(t *testing.T) {
	d, m, _, calls := stdioNullListMachine(t, context.Background(), true)
	eventually(t, 5*time.Second, "the automatic update started", func() bool {
		deploying, _, _, _ := deployState(m)
		return deploying || len(sshCalls(t, calls)) > 0
	})

	// The explicit null is a complete list, so the restart would cut no work and the wait is over at once.
	eventually(t, 5*time.Second, "the null list is read as a complete empty inventory", func() bool {
		holders, err := m.stdioRestartHolders(context.Background())
		return err == nil && !holders.busy()
	})
	if !d.CurrentConnectionListComplete("box") {
		t.Fatal("a complete null list must mark the current connection's inventory complete")
	}

	// The update reaches the transfer (fake ssh then refuses it), instead of staying in waiting_idle forever.
	eventually(t, 5*time.Second, "the build transfer starts for a null empty list", func() bool {
		return len(sshCalls(t, calls)) > 0
	})
	eventually(t, 5*time.Second, "the outcome kept", func() bool {
		record, found := deployRecord(t, d, m)
		return found && record.Target == "hub-build"
	})
	if record, _ := deployRecord(t, d, m); record.State != "failed" {
		t.Fatalf("record after an install the fake ssh refused: %+v", record)
	}
}

// A manual Redeploy is not held: the owner chose to restart the node now.
func TestManualRedeployOfBusyStdioNodeGoesAtOnce(t *testing.T) {
	d, _, n, calls := busyStdioMachine(t, context.Background(), false)
	before := n.seen("sessions.list")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := d.Redeploy(ctx, "box"); err == nil {
		t.Fatal("the fake ssh refuses every install, Redeploy reported success")
	}
	if got := len(sshCalls(t, calls)); got != 1 {
		t.Fatalf("Redeploy of a busy machine called ssh %d times, want 1", got)
	}
	if got := n.seen("sessions.list"); got > before+1 {
		t.Fatalf("Redeploy waited for idle: sessions.list asked %d times", got-before)
	}
}

// A manual Redeploy that joins an automatic update waiting for idle makes it go at once.
func TestManualRedeployPromotesAutoUpdateWaitingForIdle(t *testing.T) {
	d, m, n, calls := busyStdioMachine(t, context.Background(), true)
	eventually(t, 5*time.Second, "the automatic update started", func() bool {
		deploying, _, _, _ := deployState(m)
		return deploying || len(sshCalls(t, calls)) > 0
	})
	waitAskedAgain(t, n, calls)
	if got := len(sshCalls(t, calls)); got != 0 {
		t.Fatalf("the build was sent while an Agent worked (%d ssh calls)", got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := d.Redeploy(ctx, "box"); err == nil {
		t.Fatal("the fake ssh refuses every install, Redeploy reported success")
	}
	if got := len(sshCalls(t, calls)); got != 1 {
		t.Fatalf("ssh called %d times, want 1", got)
	}
	if deploying, _, _, deployErr := deployState(m); deploying || deployErr == "" {
		t.Fatalf("after Redeploy: deploying=%v err=%q", deploying, deployErr)
	}
}

// A wait the hub gives up (here it shuts down) ends the run and records nothing, so the next connection or fleet
// update sends the same build again.
func TestAutoUpdateWaitingForIdleEndsOnShutdownWithoutRecord(t *testing.T) {
	ctx, shutdown := context.WithCancel(context.Background())
	defer shutdown()
	d, m, n, calls := busyStdioMachine(t, ctx, true)
	eventually(t, 5*time.Second, "the automatic update started", func() bool {
		deploying, _, _, _ := deployState(m)
		return deploying || len(sshCalls(t, calls)) > 0
	})
	waitAskedAgain(t, n, calls)
	shutdown()
	eventually(t, 5*time.Second, "the run ended", func() bool {
		deploying, _, _, _ := deployState(m)
		return !deploying
	})
	if got := len(sshCalls(t, calls)); got != 0 {
		t.Fatalf("the build was sent while an Agent worked (%d ssh calls)", got)
	}
	if record, found := deployRecord(t, d, m); found {
		t.Fatalf("a deferred update recorded %+v", record)
	}
	if _, _, _, deployErr := deployState(m); deployErr != "" {
		t.Fatalf("a deferred update shows an error: %q", deployErr)
	}
}

// Agents in a terminal host (herdr, the Herdr App, Orca) run in that app's process and go on through the node's
// restart: however busy they are, they do not hold an automatic update of a node that does not report update_busy, as
// no build since #23899 does (#24458).
func TestAutoUpdateGoesPastAgentsInTerminalHosts(t *testing.T) {
	terminals := []proto.Session{
		{SessionID: "p1", Host: proto.EngineHerdr, PaneID: "w1:p1", State: proto.StateWorking, Status: proto.StatusWorking,
			Background: []proto.BackgroundTask{{ID: "b1", Kind: proto.BackgroundTaskKindShell}}},
		{SessionID: "p2", Host: proto.EngineHerdrCore, State: proto.StateNeedsYou, PendingInteractions: 1,
			Subagents: []proto.Subagent{{ID: "a1", Running: true}}},
		{SessionID: "p3", Host: proto.EngineOrca, Status: proto.StatusWorking},
	}
	d, m, _, calls := stdioMachineWith(t, context.Background(), true, terminals)
	eventually(t, 5*time.Second, "the build sent while Agents in terminal hosts worked", func() bool { return len(sshCalls(t, calls)) > 0 })
	eventually(t, 5*time.Second, "the outcome kept", func() bool {
		record, found := deployRecord(t, d, m)
		return found && record.Target == "hub-build"
	})
}

func TestRestartCutsOnlyWhatTheNodeHolds(t *testing.T) {
	for _, c := range []struct {
		name string
		s    proto.Session
		cuts bool
	}{
		{"headless conversation at work", proto.Session{State: proto.StateWorking}, true},
		{"headless conversation waiting on its background", proto.Session{Background: []proto.BackgroundTask{{ID: "b1"}}}, true},
		{"headless conversation asking on the phone", proto.Session{PendingInteractions: 1}, true},
		{"headless conversation, idle", proto.Session{State: proto.StateIdle}, false},
		{"Agent in a host the node does not name", proto.Session{Host: "botmux", Status: proto.StatusWorking}, true},
		{"Agent in herdr at work", proto.Session{Host: proto.EngineHerdr, State: proto.StateWorking, Status: proto.StatusWorking}, false},
		{"Agent in the Herdr App asking on the phone", proto.Session{Host: proto.EngineHerdrCore, State: proto.StateNeedsYou, PendingInteractions: 1}, false},
		{"Agent in Orca with running subagents", proto.Session{Host: proto.EngineOrca, Subagents: []proto.Subagent{{ID: "a1", Running: true}}}, false},
		{"Agent in herdr still starting", proto.Session{Host: proto.EngineHerdr, Starting: true}, true},
	} {
		if got := restartCutsWork(c.s); got != c.cuts {
			t.Errorf("%s: restartCutsWork = %v, want %v", c.name, got, c.cuts)
		}
	}
}

// Sessions whose process the node did not start and does not parent go on through its restart as herdr's do: a Claude
// Code the node finds running in a terminal of the user's (a tmux pane, screen, a plain one) or in Claude's desktop app,
// and the Agents a runtime engine's own daemon runs (Paseo, Cindy, T3 Code), which the node only bridges to (#24458).
// What the node itself runs or cannot say it does not run still holds the update.
func TestRestartCutsNothingTheNodeDoesNotRun(t *testing.T) {
	for _, c := range []struct {
		name string
		s    proto.Session
		cuts bool
	}{
		{"Claude in a tmux pane of the user's, at work", proto.Session{SourceKind: proto.SourceClaudeTerminal, Host: "tmux", PaneID: "tmux:%11",
			State: proto.StateWorking, Status: proto.StatusWorking}, false},
		{"Claude in a terminal of the user's, waiting on the computer", proto.Session{SourceKind: proto.SourceClaudeTerminal,
			State: proto.StateNeedsYou, Status: proto.StatusBlocked}, false},
		{"Claude in a terminal of the user's, with background work", proto.Session{SourceKind: proto.SourceClaudeTerminal,
			Background: []proto.BackgroundTask{{ID: "b1"}}}, false},
		{"Claude's desktop app at work", proto.Session{SourceKind: proto.SourceClaudeDesktop, Status: proto.StatusWorking}, false},
		{"Paseo's Agent at work", proto.Session{SourceKind: proto.SourceRuntime, Host: proto.EnginePaseo, Status: proto.StatusWorking}, false},
		{"Cindy's Agent asking on the phone", proto.Session{SourceKind: proto.SourceRuntime, Host: proto.EngineCindy, PendingInteractions: 1}, false},
		{"T3 Code's thread at work", proto.Session{SourceKind: proto.SourceRuntime, Host: proto.EngineT3Code, State: proto.StateWorking}, false},
		{"a runtime's session in no engine (the node may run it)", proto.Session{SourceKind: proto.SourceRuntime, Status: proto.StatusWorking}, true},
		{"Claude's own background session at work", proto.Session{SourceKind: proto.SourceClaudeBg, Status: proto.StatusWorking}, true},
		{"Claude in a terminal of the user's, still starting", proto.Session{SourceKind: proto.SourceClaudeTerminal, Starting: true}, true},
		{"Paseo's Agent still starting", proto.Session{Host: proto.EnginePaseo, Starting: true}, true},
	} {
		if got := restartCutsWork(c.s); got != c.cuts {
			t.Errorf("%s: restartCutsWork = %v, want %v", c.name, got, c.cuts)
		}
	}
}

// A computer whose only work is Claude in the user's tmux and terminals and a Paseo Agent gets the build at once.
func TestAutoUpdateGoesPastSessionsTheNodeDoesNotRun(t *testing.T) {
	outside := []proto.Session{
		{SessionID: "t1", SourceKind: proto.SourceClaudeTerminal, Host: "tmux", PaneID: "tmux:%11", State: proto.StateWorking, Status: proto.StatusWorking},
		{SessionID: "t2", SourceKind: proto.SourceClaudeTerminal, State: proto.StateNeedsYou, Status: proto.StatusBlocked},
		{SessionID: "r1", SourceKind: proto.SourceRuntime, Host: proto.EnginePaseo, State: proto.StateWorking, Status: proto.StatusWorking},
	}
	d, m, _, calls := stdioMachineWith(t, context.Background(), true, outside)
	eventually(t, 5*time.Second, "the build sent while sessions the node does not run worked", func() bool { return len(sshCalls(t, calls)) > 0 })
	eventually(t, 5*time.Second, "the outcome kept", func() bool {
		record, found := deployRecord(t, d, m)
		return found && record.Target == "hub-build"
	})
}

// idleLogMachine is stdioMachineWith whose manager log is kept, with every as the most often the wait says its holders
// changed.
func idleLogMachine(t *testing.T, ctx context.Context, rows []proto.Session, every time.Duration) (*Devices, *Machine, *buildNode, string, *benchLog) {
	t.Helper()
	logs := &benchLog{}
	d, m, n, calls := stdioMachineWith(t, ctx, true, rows, func(d *Devices, m *Machine) {
		d.logf = func(f string, a ...any) { logs.add(fmt.Sprintf(f, a...)) }
		m.deployIdleLogEvery = every
	})
	return d, m, n, calls, logs
}

// waitLines are the lines of the wait for idle.
func waitLines(logs *benchLog) []string {
	var out []string
	for _, l := range logs.since(0) {
		if strings.Contains(l, "idle") {
			out = append(out, l)
		}
	}
	return out
}

// The wait for idle says in the hub's log what holds it: once when it starts, again when that changes (here at once:
// no rate limit), never on every look, and how long it waited and on whom when it ends. A session is named by its id's
// first characters, its agent, where it runs and why it holds the update; never its title or what it says.
func TestWaitForIdleIsLogged(t *testing.T) {
	builtVersionedProgram(t, "personad", "linux", "amd64", "hub-build") // built out here: no go tool in the bubble
	synctest.Test(t, func(t *testing.T) {
		ctx, shutdown := context.WithCancel(context.Background())
		defer shutdown()
		headless := proto.Session{SessionID: "0123456789abcdef", Agent: "claude", Title: "private title", LastText: "private text",
			Cwd: "/home/someone/private", State: proto.StateWorking, Status: proto.StatusWorking}
		_, m, n, calls, logs := idleLogMachine(t, ctx, []proto.Session{headless}, 0)
		eventually(t, 5*time.Second, "the wait logged", func() bool { return len(waitLines(logs)) > 0 })
		waitAskedAgain(t, n, calls)
		lines := waitLines(logs)
		if len(lines) != 1 || !strings.Contains(lines[0], "[box] update to build hub-build waits for idle") ||
			!strings.Contains(lines[0], "1 session") || !strings.Contains(lines[0], "01234567 (claude, node, working)") {
			t.Fatalf("the wait's first lines: %q", lines)
		}

		asking := proto.Session{SessionID: "fedcba9876543210", Agent: "codex", SourceKind: "codex_app_server", State: proto.StateNeedsYou, PendingInteractions: 1}
		n.setRows([]proto.Session{headless, asking})
		eventually(t, 5*time.Second, "the change logged", func() bool { return len(waitLines(logs)) > 1 })
		waitAskedAgain(t, n, calls)
		lines = waitLines(logs)
		if len(lines) != 2 || !strings.Contains(lines[1], "still waits for idle") || !strings.Contains(lines[1], "2 sessions") ||
			!strings.Contains(lines[1], "fedcba98 (codex, codex_app_server, needs you)") {
			t.Fatalf("after the holders changed: %q", lines)
		}

		synctest.Wait() // the wait is between two looks: a look the stop cuts short would be what held it last
		shutdown()
		eventually(t, 5*time.Second, "the run ended", func() bool {
			deploying, _, _, _ := deployState(m)
			return !deploying
		})
		lines = waitLines(logs)
		if len(lines) != 3 || !strings.Contains(lines[2], "stopped waiting for idle after ") || !strings.Contains(lines[2], "context canceled") ||
			!strings.Contains(lines[2], "01234567 (claude, node, working)") || !strings.Contains(lines[2], "fedcba98") {
			t.Fatalf("after the hub stopped: %q", lines)
		}
		for _, l := range logs.since(0) {
			for _, private := range []string{"private", "0123456789abcdef"} {
				if strings.Contains(l, private) {
					t.Fatalf("the log names %q: %s", private, l)
				}
			}
		}
	})
}

// What holds the wait changes as often as it likes: the log says so at most once every deployIdleLogEvery. The line
// that the machine is idle and the update goes on is written whenever it is.
func TestWaitForIdleLogIsRateLimited(t *testing.T) {
	one := []proto.Session{{SessionID: "aaaa1111", State: proto.StateWorking, Status: proto.StatusWorking}}
	two := []proto.Session{{SessionID: "bbbb2222", Starting: true}}
	_, _, n, calls, logs := idleLogMachine(t, context.Background(), one, time.Hour)
	eventually(t, 5*time.Second, "the wait logged", func() bool { return len(waitLines(logs)) > 0 })
	for range 3 {
		n.setRows(two)
		waitAskedAgain(t, n, calls)
		n.setRows(one)
		waitAskedAgain(t, n, calls)
	}
	if lines := waitLines(logs); len(lines) != 1 {
		t.Fatalf("holders that changed within the hour logged %d lines: %q", len(lines), lines)
	}
	n.setRows(nil)
	eventually(t, 5*time.Second, "the build sent once idle", func() bool { return len(sshCalls(t, calls)) > 0 })
	lines := waitLines(logs)
	if len(lines) != 2 || !strings.Contains(lines[1], "goes on: idle after waiting ") || !strings.Contains(lines[1], "aaaa1111 (claude, node, working)") {
		t.Fatalf("once idle: %q", lines)
	}
}

// The log says each kind of holder in its own words: the sessions a restart would cut by name, the rest counted.
func TestUpdateHoldersAreDescribedByKind(t *testing.T) {
	if got := (updateHolders{own: true}).describe(); !strings.Contains(got.text, "update_busy") {
		t.Fatalf("a node that judges itself: %q", got.text)
	}
	many := make([]proto.Session, 12)
	for i := range many {
		many[i] = proto.Session{SessionID: fmt.Sprintf("s%02d-session", i), Status: proto.StatusWorking}
	}
	got := updateHolders{cuts: many}.describe()
	if !strings.HasPrefix(got.text, "the restart would cut 12 sessions") || !strings.Contains(got.text, "and 4 more") || strings.Contains(got.text, "s11-sess") {
		t.Fatalf("12 sessions: %q", got.text)
	}
	other := slices.Clone(many)
	other[11].SessionID = "s99-session" // sorts last too: not named either
	if again := (updateHolders{cuts: other}).describe(); again.text != got.text || again.key == got.key {
		t.Fatalf("a holder beyond those named: text %q, same key %v", again.text, again.key == got.key)
	}
	all := updateHolders{cuts: many[:1], interrupted: 2, unknown: 1, unread: true}.describe()
	const want = "the restart would cut 1 session: s00-sess (claude, node, working); 2 interrupted sessions show no proof that they ended; " +
		"1 session is in a state this hub cannot read; its session list was incomplete or out of date"
	if all.text != want {
		t.Fatalf("every kind:\n got %q\nwant %q", all.text, want)
	}
	if (updateHolders{}).busy() {
		t.Fatal("nothing holds the update, yet it is busy")
	}
}

// stoppedRow is a session as the node lists it once its terminal pane and process are gone (node/interrupted.go,
// node/stopped.go): interrupted, no state, no pane, read-only with the terminal to open.
func stoppedRow(id string) proto.Session {
	return proto.Session{SessionID: id, Agent: "claude", Status: proto.StatusInterrupted, UpdatedAt: time.Now().Add(-72 * time.Hour),
		ReadOnlyReason: "stopped", Capabilities: &proto.SessionCapabilities{Read: true, Terminal: true}}
}

// #39198: a stopped terminal Agent's row held the automatic update for as long as the node listed it.
func TestAutoUpdateGoesPastStoppedTerminalAgents(t *testing.T) {
	restart, hosted := stoppedRow("a2"), stoppedRow("a3")
	restart.Capabilities.StopCause = proto.StopRestart
	hosted.Host = proto.EngineHerdr
	d, m, _, calls := stdioMachineWith(t, context.Background(), true, []proto.Session{stoppedRow("a1"), restart, hosted})
	eventually(t, 5*time.Second, "the build sent past stopped terminal Agents", func() bool { return len(sshCalls(t, calls)) > 0 })
	eventually(t, 5*time.Second, "the outcome kept", func() bool {
		record, found := deployRecord(t, d, m)
		return found && record.Target == "hub-build"
	})
}

// #47641: a restart-interrupted assistant row attested with RestartGone does not hold
// stdioRestartHolders (while an unattested legacy assistant row still does), and in-flight
// putsAgentUp calls still hold the restart.
func TestStdioRestartHoldersRestartGoneAssistant(t *testing.T) {
	legacyAsst := proto.Session{SessionID: "0123456789abcdef", Agent: "claude", Status: proto.StatusInterrupted, Assistant: true}
	t.Run("legacy assistant row holds restart", func(t *testing.T) {
		_, mOld, _, _ := stdioMachineWith(t, t.Context(), false, []proto.Session{legacyAsst})
		if holders, err := mOld.stdioRestartHolders(t.Context()); err != nil || !holders.busy() || holders.interrupted != 1 {
			t.Fatalf("legacy assistant interrupted row: holders=%+v err=%v, want interrupted=1", holders, err)
		}
	})

	t.Run("restart_gone assistant row is idle unless putsAgentUp is in flight", func(t *testing.T) {
		settledAsst := legacyAsst
		settledAsst.SetRestartGone(true)
		answer := make(chan struct{})
		_, mNew, nNew, _ := stdioMachineWith(t, t.Context(), false, []proto.Session{settledAsst})
		if holders, err := mNew.stdioRestartHolders(t.Context()); err != nil || holders.busy() {
			t.Fatalf("RestartGone assistant row should be idle: holders=%+v err=%v", holders, err)
		}
		// In-flight putsAgentUp still blocks the restart even when the listed row has RestartGone.
		nNew.mu.Lock()
		nNew.onStart = func() { <-answer }
		nNew.mu.Unlock()
		done := make(chan error, 1)
		go func() {
			done <- mNew.call(t.Context(), "session.start", map[string]any{"resume_session_id": settledAsst.SessionID}, nil)
		}()
		eventually(t, 5*time.Second, "session.start reached node", func() bool { return nNew.seen("session.start") > 0 })
		if holders, err := mNew.stdioRestartHolders(t.Context()); err != nil || !holders.busy() || holders.starts == 0 {
			t.Fatalf("in-flight start on RestartGone row must hold restart: holders=%+v err=%v", holders, err)
		}
		close(answer)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

// Whatever leaves a doubt still counts as busy: only the row above is let past, and only while nothing else is on it.
func TestAutoUpdateWaitsWhileAnInterruptedRowIsInDoubt(t *testing.T) {
	const doubt = "1 interrupted session shows no proof that it ended"
	with := func(change func(*proto.Session)) []proto.Session {
		s := stoppedRow("0123456789abcdef")
		change(&s)
		return []proto.Session{s}
	}
	for _, tc := range []struct {
		name string
		rows []proto.Session
		says string
	}{
		{"the node could not mark it stopped", with(func(s *proto.Session) { s.Capabilities, s.ReadOnlyReason = nil, "" }), doubt},
		{"it still takes messages", with(func(s *proto.Session) { s.Capabilities.Send = true }), doubt},
		{"it can still be interrupted", with(func(s *proto.Session) { s.Capabilities.Interrupt = true }), doubt},
		{"no terminal to open", with(func(s *proto.Session) { s.Capabilities.Terminal = false }), doubt},
		{"a pane still shows it", with(func(s *proto.Session) { s.PaneID = "w1:p1" }), doubt},
		{"a runtime's row", with(func(s *proto.Session) { s.SourceKind = proto.SourceRuntime }), doubt},
		{"a host the hub does not know", with(func(s *proto.Session) { s.Host = "future-host" }), doubt},
		{"the assistant's own conversation", with(func(s *proto.Session) { s.Assistant = true }), doubt},
		{"its state is explicitly unknown", with(func(s *proto.Session) { s.State = proto.StateUnknown }), doubt},
		{"starting again", with(func(s *proto.Session) { s.Starting = true }), doubt},
		{"a message waits in its queue", with(func(s *proto.Session) { s.Queued = []string{"next"} }), doubt},
		{"a background command", with(func(s *proto.Session) { s.Background = []proto.BackgroundTask{{ID: "b1"}} }), doubt},
		{"a running subagent", with(func(s *proto.Session) { s.Subagents = []proto.Subagent{{Running: true}} }), doubt},
		{"compacting", with(func(s *proto.Session) { s.Compaction = &proto.Compaction{State: proto.CompactionRunning} }), doubt},
		{"a question on the phone", with(func(s *proto.Session) { s.PendingInteractions = 1 }), doubt},
		{"the same session runs again", append(with(func(*proto.Session) {}), proto.Session{SessionID: "0123456789abcdef", Agent: "claude",
			Status: proto.StatusWorking, State: proto.StateWorking}), "the restart would cut 1 session: 01234567 (claude, node, working)"},
		{"a status from a newer node", []proto.Session{{SessionID: "s1", Status: "future"}}, "1 session is in a state this hub cannot read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, shutdown := context.WithCancel(context.Background())
			defer shutdown()
			_, _, n, calls, logs := idleLogMachine(t, ctx, tc.rows, 0)
			eventually(t, 5*time.Second, "the wait logged", func() bool { return len(waitLines(logs)) > 0 })
			waitAskedAgain(t, n, calls)
			if got := len(sshCalls(t, calls)); got != 0 {
				t.Fatalf("the build was sent (%d ssh calls)", got)
			}
			line := waitLines(logs)[0]
			if !strings.HasSuffix(line, "waits for idle: "+tc.says) {
				t.Fatalf("the wait says %q, want it to end with %q", line, tc.says)
			}
			if tc.says == doubt && strings.Contains(line, "01234567") {
				t.Fatalf("a session in doubt is named: %q", line)
			}
		})
	}
}

// A call that brings a session back holds the update until the node answers it: the session's row still reads as
// stopped, and the reconnect would cut the call before its message is typed.
func TestStoppedRowBeingResumedHoldsTheRestart(t *testing.T) {
	const says = "1 session is being started or resumed"
	for _, method := range []string{"session.start", "session.a2a.wake", "session.fork", "panes.agent", codexTakeover.commitMethod, proto.ClaudeTakeoverCommit} {
		t.Run(method, func(t *testing.T) {
			answer := make(chan struct{})
			_, m, n, _ := stdioMachineWith(t, t.Context(), false, []proto.Session{stoppedRow("0123456789abcdef")})
			n.mu.Lock()
			n.onStart = func() { <-answer }
			n.mu.Unlock()
			done := make(chan error, 1)
			go func() { done <- m.call(t.Context(), method, map[string]any{"session_id": "0123456789abcdef"}, nil) }()
			eventually(t, 5*time.Second, "the call at the node", func() bool { return n.seen(method) > 0 })
			if holders, err := m.stdioRestartHolders(t.Context()); err != nil || !holders.busy() || holders.describe().text != says {
				t.Errorf("before the answer: %+v %v", holders, err)
			}
			// Out when the look begins, answered while the node makes its list.
			n.setOnList(func(context.Context) ([]proto.Session, error) {
				n.setOnList(nil)
				close(answer)
				return []proto.Session{stoppedRow("0123456789abcdef")}, <-done
			})
			if holders, err := m.stdioRestartHolders(t.Context()); err != nil || holders.describe().text != says {
				t.Errorf("answered during the look: %+v %v", holders, err)
			}
			if holders, err := m.stdioRestartHolders(t.Context()); err != nil || holders.busy() {
				t.Errorf("after the answer: %+v %v", holders, err)
			}
			// Begun and answered while the node makes its list.
			n.setOnList(func(context.Context) ([]proto.Session, error) {
				n.setOnList(nil)
				return []proto.Session{stoppedRow("0123456789abcdef")}, m.call(t.Context(), method, map[string]any{}, nil)
			})
			if holders, err := m.stdioRestartHolders(t.Context()); err != nil || holders.describe().text != says {
				t.Errorf("answered during the list: %+v %v", holders, err)
			}
		})
	}
}

// The update itself waits for it, and goes once the node has answered.
func TestAutoUpdateGoesOnceAResumeIsAnswered(t *testing.T) {
	ctx, shutdown := context.WithCancel(context.Background())
	defer shutdown()
	answer := make(chan struct{})
	_, m, n, calls := stdioMachineWith(t, ctx, true, busyRows)
	n.mu.Lock()
	n.onStart = func() { <-answer }
	n.mu.Unlock()
	done := make(chan error, 1)
	go func() {
		done <- m.call(ctx, "session.start", map[string]any{"resume_session_id": "0123456789abcdef"}, nil)
	}()
	eventually(t, 5*time.Second, "the Resume at the node", func() bool { return n.seen("session.start") > 0 })
	n.mu.Lock()
	n.rows = []proto.Session{stoppedRow("0123456789abcdef")}
	n.mu.Unlock()
	waitAskedAgain(t, n, calls)
	if got := len(sshCalls(t, calls)); got != 0 {
		t.Fatalf("the build was sent during the Resume (%d ssh calls)", got)
	}
	close(answer)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "the build sent once the Resume was answered", func() bool { return len(sshCalls(t, calls)) > 0 })
}

// A wait whose holders stay the same is logged again now and then: it has no time limit.
func TestLongWaitForIdleIsLoggedAgain(t *testing.T) {
	var lines []string
	d := newTestDevices(t)
	d.logf = func(f string, a ...any) { lines = append(lines, fmt.Sprintf(f, a...)) }
	m := newMachine(d, MachineConfig{ID: "box", Name: "box", Kind: "ssh", SSHHost: "box.invalid"})
	wait, held, start := idleWaitLog{m: m, target: "hub-build"}, updateHolders{interrupted: 2}, time.Now()
	for _, after := range []time.Duration{0, time.Minute, 59 * time.Minute, time.Hour, 61 * time.Minute, 2 * time.Hour} {
		wait.busy(held, start.Add(after))
	}
	if len(lines) != 3 || !strings.Contains(lines[1], "still waits for idle (1h0m0s so far): 2 interrupted sessions show") || !strings.Contains(lines[2], "2h0m0s") {
		t.Fatalf("lines over two hours: %q", lines)
	}
}

func (n *buildNode) setOnList(fn func(context.Context) ([]proto.Session, error)) {
	n.mu.Lock()
	n.onList = fn
	n.mu.Unlock()
}

// A transient sessions.list timeout while waiting for idle must not abort the automatic update as permanently
// deferred while the node stays online: it retries with backoff, keeps the fleet unblocked, and installs once idle.
func TestAutoUpdateWaitingForIdleRetriesTransientIdleCheckTimeout(t *testing.T) {
	ctx, shutdown := context.WithCancel(context.Background())
	defer shutdown()
	logs := &benchLog{}
	d, m, n, calls := stdioMachineWith(t, ctx, true, busyRows, func(d *Devices, m *Machine) {
		d.logf = func(f string, a ...any) { logs.add(fmt.Sprintf(f, a...)) }
		m.deployRetry = 2 * time.Millisecond
		m.deployIdleCheckTimeout = 25 * time.Millisecond
		m.deployIdleLogEvery = 0
	})
	eventually(t, 5*time.Second, "the automatic update entered waiting_idle", func() bool {
		deploying, phase, _, _ := deployState(m)
		return deploying && phase == "waiting_idle"
	})
	waitAskedAgain(t, n, calls)

	// Inject two consecutive slow sessions.list calls that exceed deployIdleCheckTimeout while keeping the node online.
	var timedOut atomic.Int32
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	n.setOnList(func(reqCtx context.Context) ([]proto.Session, error) {
		if timedOut.Add(1) <= 2 {
			select {
			case <-release:
			case <-reqCtx.Done():
			}
			return busyRows, nil
		}
		return busyRows, nil
	})
	eventually(t, 5*time.Second, "two slow idle checks attempted and retried", func() bool {
		return timedOut.Load() >= 3
	})
	deploying, phase, _, deployErr := deployState(m)
	if !deploying || phase != "waiting_idle" || deployErr != "" {
		t.Fatalf("after transient idle-check timeouts: deploying=%v phase=%q err=%q, want waiting_idle", deploying, phase, deployErr)
	}
	if got := len(sshCalls(t, calls)); got != 0 {
		t.Fatalf("timed-out idle check triggered deploy (%d ssh calls)", got)
	}
	if record, found := deployRecord(t, d, m); found {
		t.Fatalf("waiting update recorded an outcome after timeout: %+v", record)
	}
	// Fleet updates must not block while this node is retrying idle checks.
	fleet := make(chan struct{})
	go func() { defer close(fleet); d.updateNodes(context.Background()) }()
	select {
	case <-fleet:
	case <-time.After(5 * time.Second):
		t.Fatal("updateNodes blocked while machine retried timed-out idle checks")
	}

	// Once the node becomes idle, the same automatic update proceeds without reconnect or Redeploy.
	n.setOnList(func(context.Context) ([]proto.Session, error) { return nil, nil })
	eventually(t, 5*time.Second, "the build sent after recovery to idle", func() bool { return len(sshCalls(t, calls)) > 0 })
	eventually(t, 5*time.Second, "the outcome kept", func() bool {
		record, found := deployRecord(t, d, m)
		return found && record.Target == "hub-build"
	})
	var sawTimeoutLog bool
	for _, l := range waitLines(logs) {
		if strings.Contains(l, "timed out") {
			sawTimeoutLog = true
		}
		if strings.Contains(l, "stopped waiting for idle") {
			t.Fatalf("transient timeout unexpectedly stopped the idle wait: %s", l)
		}
	}
	if !sawTimeoutLog {
		t.Fatalf("expected timeout retry to be logged; wait lines: %q", waitLines(logs))
	}
}

// Even if the very first idle check times out before any busy response, the wait releases its fleet hold and
// recovers automatically once the node answers idle.
func TestAutoUpdateFirstIdleCheckTimeoutReleasesFleetAndRecovers(t *testing.T) {
	ctx, shutdown := context.WithCancel(context.Background())
	defer shutdown()
	logs := &benchLog{}
	d, m, n, calls := stdioMachineWith(t, ctx, false, nil, func(d *Devices, m *Machine) {
		d.logf = func(f string, a ...any) { logs.add(fmt.Sprintf(f, a...)) }
		m.deployRetry = 2 * time.Millisecond
		m.deployIdleCheckTimeout = 25 * time.Millisecond
		m.deployIdleLogEvery = 0
	})
	var probes atomic.Int32
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	n.setOnList(func(reqCtx context.Context) ([]proto.Session, error) {
		if probes.Add(1) == 1 {
			select {
			case <-release:
			case <-reqCtx.Done():
			}
			return nil, nil
		}
		return busyRows, nil
	})
	d.mu.Lock()
	d.cfg.AutoUpdateNodes = true
	d.mu.Unlock()
	if err := m.startAutoDeploy(); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "retried after first probe timed out", func() bool {
		return probes.Load() >= 2
	})
	deploying, phase, _, deployErr := deployState(m)
	if !deploying || phase != "waiting_idle" || deployErr != "" {
		t.Fatalf("after first-probe timeout: deploying=%v phase=%q err=%q", deploying, phase, deployErr)
	}
	if _, holds := m.fleetHold(time.Now()); holds {
		t.Fatal("machine still holds fleet queue after first-probe timeout")
	}
	n.setOnList(func(context.Context) ([]proto.Session, error) { return nil, nil })
	eventually(t, 5*time.Second, "the build sent once idle", func() bool { return len(sshCalls(t, calls)) > 0 })
}

// While retrying idle-check timeouts, manual Redeploy still promotes immediately, shutdown ends cleanly without a
// record, and non-timeout RPC errors still defer immediately without spinning.
func TestAutoUpdateWaitingForIdleTimeoutExitConditions(t *testing.T) {
	t.Run("redeploy promotes immediately", func(t *testing.T) {
		ctx, shutdown := context.WithCancel(context.Background())
		defer shutdown()
		d, m, n, calls := stdioMachineWith(t, ctx, false, busyRows, func(_ *Devices, m *Machine) {
			m.deployRetry = time.Second
			m.deployIdleCheckTimeout = 5 * time.Second
		})
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		inProbe := make(chan struct{}, 1)
		n.setOnList(func(reqCtx context.Context) ([]proto.Session, error) {
			select {
			case inProbe <- struct{}{}:
			default:
			}
			select {
			case <-release:
			case <-reqCtx.Done():
			}
			return busyRows, nil
		})
		d.mu.Lock()
		d.cfg.AutoUpdateNodes = true
		d.mu.Unlock()
		if err := m.startAutoDeploy(); err != nil {
			t.Fatal(err)
		}
		select {
		case <-inProbe:
		case <-time.After(5 * time.Second):
			t.Fatal("idle check never started")
		}
		redeployCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := d.Redeploy(redeployCtx, "box"); err == nil {
			t.Fatal("fake ssh refuses every install, Redeploy reported success")
		}
		if got := len(sshCalls(t, calls)); got != 1 {
			t.Fatalf("Redeploy called ssh %d times, want 1", got)
		}
	})

	t.Run("non-timeout RPC error defers immediately", func(t *testing.T) {
		ctx, shutdown := context.WithCancel(context.Background())
		defer shutdown()
		d, m, n, calls := stdioMachineWith(t, ctx, false, busyRows, func(_ *Devices, m *Machine) {
			m.deployRetry = 2 * time.Millisecond
			m.deployIdleCheckTimeout = 25 * time.Millisecond
		})
		n.setOnList(func(context.Context) ([]proto.Session, error) {
			return nil, errors.New("sessions.list refused")
		})
		d.mu.Lock()
		d.cfg.AutoUpdateNodes = true
		d.mu.Unlock()
		if err := m.startAutoDeploy(); err != nil {
			t.Fatal(err)
		}
		eventually(t, 5*time.Second, "non-timeout error ended wait as deferred", func() bool {
			deploying, _, _, _ := deployState(m)
			return !deploying
		})
		if got := len(sshCalls(t, calls)); got != 0 {
			t.Fatalf("non-timeout error triggered deploy (%d ssh calls)", got)
		}
		if record, found := deployRecord(t, d, m); found {
			t.Fatalf("deferred wait recorded outcome: %+v", record)
		}
		if _, _, _, deployErr := deployState(m); deployErr != "" {
			t.Fatalf("deferred wait set deployErr: %q", deployErr)
		}
	})

	t.Run("shutdown ends cleanly while retrying timeouts", func(t *testing.T) {
		ctx, shutdown := context.WithCancel(context.Background())
		defer shutdown()
		d, m, n, calls := stdioMachineWith(t, ctx, false, busyRows, func(_ *Devices, m *Machine) {
			m.deployRetry = 2 * time.Millisecond
			m.deployIdleCheckTimeout = 25 * time.Millisecond
		})
		var probes atomic.Int32
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		n.setOnList(func(reqCtx context.Context) ([]proto.Session, error) {
			probes.Add(1)
			select {
			case <-release:
			case <-reqCtx.Done():
			}
			return busyRows, nil
		})
		d.mu.Lock()
		d.cfg.AutoUpdateNodes = true
		d.mu.Unlock()
		if err := m.startAutoDeploy(); err != nil {
			t.Fatal(err)
		}
		eventually(t, 5*time.Second, "retried at least once after timeout", func() bool {
			return probes.Load() >= 2
		})
		shutdown()
		eventually(t, 5*time.Second, "shutdown ended wait", func() bool {
			deploying, _, _, _ := deployState(m)
			return !deploying
		})
		if got := len(sshCalls(t, calls)); got != 0 {
			t.Fatalf("shutdown triggered deploy (%d ssh calls)", got)
		}
		if record, found := deployRecord(t, d, m); found {
			t.Fatalf("shutdown recorded outcome: %+v", record)
		}
	})
}
