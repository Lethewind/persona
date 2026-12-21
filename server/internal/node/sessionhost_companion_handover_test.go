//go:build !windows && (!node_shard || node_session)

package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/resident"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/sessionhost"
	"github.com/nwverse/persona/server/internal/sessionhost/handover"
)

// hostedAgyCompanion is an Antigravity companion a test's first node process launched in a runner and supervises.
type hostedAgyCompanion struct {
	data     string // the data directory holding its runner
	socket   string // the runtime socket path both node processes use
	marks    string // the companion writes "start" when it starts and "stopped" when it is stopped
	host     *RuntimeHost
	conv     string
	instance string
	childPID int
}

// startHostedAgyCompanion launches the built-in companion (a shell loop standing for companion.mjs) through the
// bridge of a first node process, and waits until that process supervises it.
func startHostedAgyCompanion(t *testing.T) *hostedAgyCompanion {
	t.Helper()
	dir := t.TempDir()
	co := &hostedAgyCompanion{data: agyCompanionTestDir(t), socket: filepath.Join(dir, "runtime.sock"), marks: filepath.Join(dir, "marks")}
	oldFind, oldCmd, oldProbe := findAgyExecutable, agyBridgeCommand, agyBridgeProbeEvery
	t.Cleanup(func() { findAgyExecutable, agyBridgeCommand, agyBridgeProbeEvery = oldFind, oldCmd, oldProbe })
	agyBridgeProbeEvery = 10 * time.Millisecond
	findAgyExecutable = func() string { return "/opt/agent/bin/agy" }
	agyBridgeCommand = func(context.Context, *RuntimeHost, string, string) (*exec.Cmd, error) {
		return markedUntilTerm(co.marks, "start"), nil
	}
	co.host = NewRuntimeHost("test", co.data, co.socket)
	co.host.setAgyBridge(true)
	t.Cleanup(func() { co.host.setAgyBridge(false) })
	waitFor(t, "the companion started", func() bool { return slices.Equal(starts(co.marks), []string{"start"}) })
	waitFor(t, "the companion supervised", func() bool {
		co.host.agy().mu.Lock()
		pid := co.host.agy().pid
		co.host.agy().mu.Unlock()
		liveCompanions.Range(func(k, v any) bool {
			if c := v.(*hostedCompanion); c.runner.runtime == agyCompanionRuntime && c.runner.childPID == pid && pid > 0 {
				co.conv, co.childPID = k.(string), pid
				return false
			}
			return true
		})
		return co.conv != ""
	})
	co.instance = co.host.builtinAgyInstance()
	return co
}

// adoptingGeneration makes snap the generation this process's next node takes over, as AdoptOrReclaimRunners leaves it.
func adoptingGeneration(snap sessionhost.Snapshot) {
	runnerHandover.Lock()
	runnerHandover.pending = &runnerPending{snap: snap}
	runnerHandover.adopting = true
	runnerHandover.Unlock()
}

// takenOverBy checks that next supervises the companion co launched, as the same process under the same instance.
func (co *hostedAgyCompanion) takenOverBy(t *testing.T, next *RuntimeHost) {
	t.Helper()
	runnerHandover.Lock()
	runnerHandover.adopting = false
	runnerHandover.Unlock()
	waitFor(t, "the next bridge supervises the companion", func() bool {
		v, ok := liveCompanions.Load(co.conv)
		return ok && !v.(*hostedCompanion).runner.handedOff.Load()
	})
	next.agy().mu.Lock()
	instance, pid, expected := next.agy().instance, next.agy().pid, next.agy().expected
	next.agy().mu.Unlock()
	if instance != co.instance || pid != co.childPID || expected != "" {
		t.Fatalf("supervising %q pid %d (expected %q), want %q pid %d", instance, pid, expected, co.instance, co.childPID)
	}
	if got := starts(co.marks); !slices.Equal(got, []string{"start"}) {
		t.Fatalf("the companion was restarted: %v", got)
	}
	health, err := noderunner.Probe(t.Context(), co.data, co.conv)
	if err != nil || !health.Alive || health.ChildPID != co.childPID {
		t.Fatalf("the companion after the take over: %+v %v", health, err)
	}
}

// stubPaneHost is a pty host holding one terminal Agent session, standing for herdr beside the stdio host.
type stubPaneHost struct {
	mu       sync.Mutex
	attached int
}

var paneStubPID = os.Getpid()

func (h *stubPaneHost) entry() sessionhost.Hosted {
	return sessionhost.Hosted{Conv: "pane-session-1", Runtime: "terminal:claude", HostImpl: sessionhost.ImplHerdr,
		HostPID: paneStubPID, HostStart: "host-start", ChildPID: paneStubPID, ChildStart: "child-start", Phase: sessionhost.PhaseRunning}
}

func (h *stubPaneHost) Kind() sessionhost.Kind { return sessionhost.KindPTY }
func (h *stubPaneHost) Launch(context.Context, sessionhost.LaunchSpec) (sessionhost.Ref, error) {
	return sessionhost.Ref{}, errors.New("not launched here")
}
func (h *stubPaneHost) List(context.Context) ([]sessionhost.Hosted, error) {
	return []sessionhost.Hosted{h.entry()}, nil
}
func (h *stubPaneHost) Attach(_ context.Context, ref sessionhost.Ref, _ sessionhost.Cursor) (sessionhost.Stream, error) {
	if ref != h.entry().Ref() {
		return nil, fmt.Errorf("no pane %s", ref.Conv)
	}
	h.mu.Lock()
	h.attached++
	h.mu.Unlock()
	return stubPaneStream{}, nil
}
func (h *stubPaneHost) Detach(sessionhost.Ref) (sessionhost.Cursor, error) {
	return sessionhost.Cursor{}, nil
}
func (h *stubPaneHost) Probe(_ context.Context, ref sessionhost.Ref) (sessionhost.Health, error) {
	if ref != h.entry().Ref() {
		return sessionhost.Health{}, nil
	}
	e := h.entry()
	return sessionhost.Health{Alive: true, ChildPID: e.ChildPID, ChildStart: e.ChildStart}, nil
}
func (h *stubPaneHost) Release(context.Context, sessionhost.Ref, string) error { return nil }

type stubPaneStream struct{}

func (stubPaneStream) Next(ctx context.Context) (sessionhost.Frame, error) {
	<-ctx.Done()
	return sessionhost.Frame{}, ctx.Err()
}
func (stubPaneStream) Write(context.Context, sessionhost.Input) error { return nil }
func (stubPaneStream) Close() error                                   { return nil }

// The stdio host reports a runner's role from the runtime its runner recorded, the same fact a hot exit's snapshot
// lists it under: a companion runner is a companion entry, any other runner a session.
func TestRunnerSessionHostListsCompanionsByTheirRuntime(t *testing.T) {
	data := agyCompanionTestDir(t)
	host := runnerSessionHost{dataDir: data}
	loop := []string{"/bin/sh", "-c", "while :; do sleep 0.05; done"}
	for conv, runtime := range map[string]string{"agyc-0000aaaa": agyCompanionRuntime, "conv-session-1": runnerRuntimeClaude} {
		if _, err := host.Launch(t.Context(), sessionhost.LaunchSpec{Conv: sessionhost.ConvID(conv), Runtime: runtime, Argv: loop}); err != nil {
			t.Fatal(err)
		}
	}
	listed, err := host.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got := map[sessionhost.ConvID]bool{}
	for _, h := range listed {
		got[h.Conv] = h.Companion
	}
	if len(got) != 2 || !got["agyc-0000aaaa"] || got["conv-session-1"] {
		t.Fatalf("listed roles %v, want only agyc-0000aaaa as a companion", got)
	}
	if !companionRuntime(agyCompanionRuntime) || companionRuntime(runnerRuntimeClaude) || companionRuntime("") {
		t.Fatal("companionRuntime names the wrong runtimes")
	}
}

// A hot handover of a node holding the Antigravity companion beside another session (a terminal Agent here) goes
// through the whole state machine: the exit's snapshot lists the companion under companions, and the
// node that takes the generation back verifies it against what the hosts hold now with nothing unexpected and nothing
// missing, the same digest before and after, commits it, and supervises the same companion process under the same
// instance. Before the stdio host reported the role, the companion was found "held by the stdio host but not in the
// snapshot", the take back rolled back and the companion was released and launched again.
func TestAgyCompanionHotHandoverVerifiesBesideAnotherSession(t *testing.T) {
	resetRunnerHandover(t)
	co := startHostedAgyCompanion(t)
	pane := &stubPaneHost{}
	store := handover.NewStore(runnerHandoverStoreDir(co.data))

	// The hot exit: Freeze, Snapshot (the companion let go at its cursor), then the spawn stage, where the process is
	// replaced.
	exitHost := runnerExit(co.data)
	hooks := &runnerHooks{spawned: make(chan struct{})}
	exit, err := handover.New(store, []sessionhost.Host{exitHost, pane}, hooks, hooks, handover.WithInstance("v1"))
	if err != nil {
		t.Fatal(err)
	}
	runCtx, cancelRun := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_, attached, _ := exit.Run(runCtx, "")
		for _, a := range attached {
			_ = a.Stream.Close()
		}
	}()
	select {
	case <-hooks.spawned:
	case <-ended:
		t.Fatal("the hot exit ended before its spawn stage")
	}
	co.host.setAgyBridge(false) // the old process's bridge goes with it; the companion runs on in its runner
	hooks.replaced.Store(true)  // the process is replaced: its state machine touches nothing any more
	cancelRun()
	<-ended

	snap, err := store.Current()
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Companions) != 1 || string(snap.Companions[0].Conv) != co.conv || !snap.Companions[0].Companion ||
		len(snap.Entries) != 1 || snap.Entries[0].Conv != pane.entry().Conv {
		t.Fatalf("generation %d lists sessions %+v and companions %+v", snap.Generation, snap.Entries, snap.Companions)
	}
	if health, err := noderunner.Probe(t.Context(), co.data, co.conv); err != nil || !health.Alive {
		t.Fatalf("the companion after the hot exit: %+v %v", health, err)
	}

	// The next node process is a deployment restart of the same image: TakeBack.
	adoptingGeneration(snap)
	next := NewRuntimeHost("test", co.data, co.socket)
	next.autoCompanions = true
	next.setAgyBridge(true)
	t.Cleanup(func() { next.setAgyBridge(false) })
	host := runnerSessionHost{dataDir: co.data}
	backHooks := &runnerHooks{}
	back, err := handover.New(store, []sessionhost.Host{host, pane}, backHooks, backHooks, handover.WithInstance("v1"))
	if err != nil {
		t.Fatal(err)
	}
	report, attached, err := back.TakeBack(t.Context(), snap.Generation)
	if err != nil {
		t.Fatalf("take back: %v (report %+v)", err, report)
	}
	if report.Before != 2 || report.Reattached != 2 || report.Finished != 0 || len(report.Missing) != 0 || len(report.Unexpected) != 0 {
		t.Fatalf("report %+v", report)
	}
	if report.DigestBefore != snap.Digest || report.DigestAfter != snap.Digest {
		t.Fatalf("digests before %s after %s, the snapshot's %s", report.DigestBefore, report.DigestAfter, snap.Digest)
	}
	if committed, err := store.Committed(); err != nil || committed != snap.Generation {
		t.Fatalf("committed %d %v, want %d", committed, err, snap.Generation)
	}
	n := &Node{runtimeHost: next, dir: co.data}
	for _, a := range attached {
		if !a.Entry.Companion {
			_ = a.Stream.Close() // the pane: verified, and its host keeps it
			continue
		}
		if !n.restoreRunner(t.Context(), host, a.Entry, a.Stream) {
			t.Fatal("the companion was not taken over")
		}
	}
	co.takenOverBy(t, next)
}

// A node killed outright (SIGKILL) writes no generation, and the companion runs on in its runner meanwhile. The
// restarted node finds the companion's record, keeps its runner instead of reclaiming it, and takes the same process
// over under the same instance through the state machine; when it later releases the companion its record goes too.
func TestAgyCompanionSurvivesANodeKilledOutright(t *testing.T) {
	resetRunnerHandover(t)
	co := startHostedAgyCompanion(t)
	savedNode := handoverHerdr.Load()
	t.Cleanup(func() { handoverHerdr.Store(savedNode) })

	// Its record is written when it is supervised, and kept current with the conversations' records.
	path := companionRecordPath(co.data, co.conv)
	var rec companionRecord
	waitFor(t, "the companion's record", func() bool {
		recordCompanionsOnce()
		b, err := os.ReadFile(path)
		return err == nil && json.Unmarshal(b, &rec) == nil
	})
	state, err := decodeAgyCompanionState(rec.State)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Conv != co.conv || rec.Runtime != agyCompanionRuntime || rec.RunnerPID < 2 || rec.RunnerStart == "" ||
		state.Instance != co.instance || state.Socket != co.socket {
		t.Fatalf("companion record %+v, state %+v", rec, state)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("companion record mode: %v %v", info, err)
	}

	// SIGKILL: the control connection just goes; nothing is stopped, handed over or written.
	v, _ := liveCompanions.Load(co.conv)
	r := v.(*hostedCompanion).runner
	r.handedOff.Store(true)
	_ = r.client.Close()
	<-r.done
	r.streams.Halt()
	co.host.setAgyBridge(false)
	runnerRecords.Clear()
	if health, err := noderunner.Probe(t.Context(), co.data, co.conv); err != nil || !health.Alive {
		t.Fatalf("the companion after its node was killed: %+v %v", health, err)
	}

	// The restarted node: the startup sweep keeps the companion's runner for the first Node to take over.
	var mu sync.Mutex
	var logs []string
	logf := func(format string, args ...any) {
		mu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		mu.Unlock()
	}
	adoptOrReclaimRunnersIn(t.Context(), co.data, "v1", logf)
	joined := strings.Join(logs, "\n")
	if strings.Contains(joined, "reclaimed at startup") || !strings.Contains(joined, "1 conversation(s) to take over") {
		t.Fatalf("startup: %s", joined)
	}
	runnerHandover.Lock()
	pending, adopting := runnerHandover.pending, runnerHandover.adopting
	runnerHandover.Unlock()
	if pending == nil || !adopting || len(pending.snap.Entries) != 0 || len(pending.snap.Companions) != 1 ||
		string(pending.snap.Companions[0].Conv) != co.conv || pending.snap.Companions[0].ChildPID != co.childPID {
		t.Fatalf("pending %+v adopting %v", pending, adopting)
	}

	next := NewRuntimeHost("test", co.data, co.socket)
	next.autoCompanions = true
	next.setAgyBridge(true)
	t.Cleanup(func() { next.setAgyBridge(false) })
	time.Sleep(10 * agyBridgeProbeEvery) // sleep-ok: proves no second companion is launched while it is being taken over
	if got := starts(co.marks); !slices.Equal(got, []string{"start"}) {
		t.Fatalf("the bridge launched a companion while the generation was being taken over: %v", got)
	}
	n := &Node{runtimeHost: next, dir: co.data, Version: "v1"}
	n.installRunnerAdoptions()
	runnerHandover.Lock()
	report := runnerHandover.report
	runnerHandover.Unlock()
	if report == nil || report.Outcome != sessionhost.OutcomeRolledBack || report.FailedStage != "" || report.Before != 1 ||
		report.Reattached != 1 || len(report.Missing) != 0 || len(report.Unexpected) != 0 || report.DigestBefore != report.DigestAfter {
		t.Fatalf("take over report %+v", report)
	}
	co.takenOverBy(t, next)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the node that took it over keeps its record: %v", err)
	}

	// Released without a successor: the companion stops and its record goes.
	next.setAgyBridge(false)
	waitFor(t, "the companion released", func() bool { return slices.Equal(starts(co.marks), []string{"start", "stopped"}) })
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a released companion's record is still there: %v", err)
	}
}

// A companion record that names no live runner, another runtime or another name is dropped at startup, and its runner
// name is reclaimed as before.
func TestCompanionRecordsWithoutTheirRunnerAreDropped(t *testing.T) {
	resetRunnerHandover(t)
	data := agyCompanionTestDir(t)
	write := func(name string, rec companionRecord) {
		b, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		if err := resident.WritePrivateFile(companionRecordPath(data, name), b); err != nil {
			t.Fatal(err)
		}
	}
	state, _ := agyCompanionState{Instance: "builtin-agy-1"}.encode()
	write("agyc-dead0001", companionRecord{Conv: "agyc-dead0001", Runtime: agyCompanionRuntime, RunnerPID: 999999, RunnerStart: "x", State: state})
	write("agyc-dead0002", companionRecord{Conv: "agyc-other", Runtime: agyCompanionRuntime, State: state})
	write("agyc-dead0003", companionRecord{Conv: "agyc-dead0003", Runtime: runnerRuntimeClaude, State: state})
	var logs []string
	adoptOrReclaimRunnersIn(t.Context(), data, "v1", func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) })
	runnerHandover.Lock()
	pending := runnerHandover.pending
	runnerHandover.Unlock()
	if pending != nil {
		t.Fatalf("a generation was made of dead records: %+v", pending.snap)
	}
	if entries, _ := os.ReadDir(companionRecordDir(data)); len(entries) != 0 {
		t.Fatalf("records left: %v (%s)", entries, strings.Join(logs, "; "))
	}
}
