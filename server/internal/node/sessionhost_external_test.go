//go:build !node_shard || node_session

package node

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/sessionhost"
)

func TestRunnerRuntimeOfCoversExternalAdapters(t *testing.T) {
	for name, want := range map[string]bool{
		runnerRuntimeClaude:               true,
		externalRuntime("acme"):           true,
		externalRuntimePrefix:             false,
		agyCompanionRuntime:               false, // a companion is restored by companionRestorers, not as a conversation
		"codex-not-registered-for-runner": false,
	} {
		rt := runnerRuntimeOf(name)
		if (rt != nil) != want {
			t.Errorf("runnerRuntimeOf(%q) = %v, want handed over %v", name, rt, want)
		}
		if _, external := rt.(externalRunner); external != (want && name != runnerRuntimeClaude) {
			t.Errorf("runnerRuntimeOf(%q) = %T", name, rt)
		}
	}
}

func TestAgyCompanionStateRoundTripsAndRefusesOthers(t *testing.T) {
	blob, err := agyCompanionState{Instance: "agy-node-1", Socket: "/run/runtime.sock", AgyBin: "/opt/agy", PackageHash: "abc"}.encode()
	if err != nil {
		t.Fatal(err)
	}
	got, err := decodeAgyCompanionState(blob)
	if err != nil {
		t.Fatal(err)
	}
	if got.Schema != agyCompanionStateSchema || got.Instance != "agy-node-1" || got.Socket != "/run/runtime.sock" ||
		got.AgyBin != "/opt/agy" || got.PackageHash != "abc" {
		t.Fatalf("decoded %+v", got)
	}
	for name, blob := range map[string]string{
		"not json":       "{",
		"another schema": `{"schema":"persona.agy-companion/v0","instance":"agy-node-1"}`,
		"no instance":    `{"schema":"` + agyCompanionStateSchema + `"}`,
	} {
		if _, err := decodeAgyCompanionState([]byte(blob)); err == nil {
			t.Errorf("%s: decoded", name)
		}
	}
}

func TestExternalAdapterStateRoundTripsAndRefusesOthers(t *testing.T) {
	record, err := json.Marshal(runnerRecord{Conv: "c1", Launcher: proto.ExternalLauncherName("acme", "fast")})
	if err != nil {
		t.Fatal(err)
	}
	target := externalAdapterTarget{protocol: proto.ExternalAdapterProtocol, adapter: "acme", target: "fast", revision: "r7"}
	blob, err := encodeExternalAdapterState(target, record)
	if err != nil {
		t.Fatal(err)
	}
	got, inner, err := decodeExternalAdapterState(blob)
	if err != nil {
		t.Fatal(err)
	}
	if got != target || string(inner) != string(record) {
		t.Fatalf("decoded %+v %s", got, inner)
	}
	var wire map[string]any
	if err := json.Unmarshal(blob, &wire); err != nil {
		t.Fatal(err)
	}
	if wire["schema"] != externalAdapterStateSchema || wire["adapter_id"] != "acme" || wire["target_id"] != "fast" ||
		wire["revision"] != "r7" || wire["protocol"] != float64(proto.ExternalAdapterProtocol) {
		t.Fatalf("wire %v", wire)
	}

	other, _ := json.Marshal(runnerRecord{Conv: "c1", Launcher: proto.ExternalLauncherName("acme", "slow")})
	edit := func(f func(*externalAdapterState)) []byte {
		s := externalAdapterState{Schema: externalAdapterStateSchema, Protocol: proto.ExternalAdapterProtocol,
			Adapter: "acme", Target: "fast", Revision: "r7", Record: record}
		f(&s)
		b, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	for name, blob := range map[string][]byte{
		"not json":         []byte("{"),
		"another schema":   edit(func(s *externalAdapterState) { s.Schema = "persona.external-adapter/v0" }),
		"another protocol": edit(func(s *externalAdapterState) { s.Protocol = proto.ExternalAdapterProtocol + 1 }),
		"no adapter":       edit(func(s *externalAdapterState) { s.Adapter = "" }),
		"no target":        edit(func(s *externalAdapterState) { s.Target = "" }),
		"another launcher": edit(func(s *externalAdapterState) { s.Record = other }),
		"no record":        edit(func(s *externalAdapterState) { s.Record = json.RawMessage(`"x"`) }),
	} {
		if _, _, err := decodeExternalAdapterState(blob); err == nil {
			t.Errorf("%s: decoded", name)
		}
	}
}

// An external adapter conversation is handed over only with the target it was started on, and restored only by the
// runtime of the same adapter.
func TestExternalRunnerRefusesWithoutItsTarget(t *testing.T) {
	if _, err := (externalRunner{}).handOff(t.TempDir(), &assistantProc{id: "external-no-target"}, 0, nil); err == nil {
		t.Fatal("handed over without a recorded target")
	}
	record, _ := json.Marshal(runnerRecord{Conv: "c1", Launcher: proto.ExternalLauncherName("acme", "fast")})
	blob, err := encodeExternalAdapterState(externalAdapterTarget{protocol: proto.ExternalAdapterProtocol, adapter: "acme",
		target: "fast"}, record)
	if err != nil {
		t.Fatal(err)
	}
	entry := sessionhost.Hosted{Conv: "c1", Runtime: externalRuntime("other"), AdapterBlob: blob}
	if _, err := (externalRunner{}).restore(t.Context(), &Node{}, entry, nil); err == nil {
		t.Fatal("restored under another adapter's runtime")
	}
}

func TestStartExternalHostedRefusesAnUnknownAdapter(t *testing.T) {
	n := &Node{}
	err := n.startExternalHosted(t.Context(), &runnerProcess{}, "c1", proto.ExternalLauncherName("acme", "fast"),
		exec.Command("/bin/true"))
	var wire *rpc.Error
	if !errors.As(err, &wire) || wire.Code != "adapter_unavailable" {
		t.Fatalf("startExternalHosted = %v, want adapter_unavailable", err)
	}
}

// Until the conversation is live, a cancelled startup kills what it launched; a launch after the cancellation never
// runs; once detached, the end of the RPC that started it kills nothing.
func TestExternalStartupLaunchKillsOnlyUntilDetached(t *testing.T) {
	n := &Node{}
	ctx, done := n.beginExternalStartup(t.Context(), "c1")
	startup := externalStartupOf(ctx)
	var started, killed int
	if err := startup.launch(func() error { started++; return nil }, func() { killed++ }); err != nil {
		t.Fatal(err)
	}
	if !n.externalStarts.has("c1") {
		t.Fatal("the startup is not pending")
	}
	n.cancelExternalStartups("c1")
	waitFor(t, "the cancelled startup killed its adapter", func() bool {
		startup.mu.Lock()
		defer startup.mu.Unlock()
		return startup.kill == nil
	})
	if started != 1 || killed != 1 {
		t.Fatalf("started %d killed %d", started, killed)
	}
	if err := startup.launch(func() error { started++; return nil }, func() { killed++ }); err == nil || started != 1 {
		t.Fatalf("launch after the cancellation = %v, started %d", err, started)
	}
	done()
	if n.externalStarts.has("c1") {
		t.Fatal("the startup is still pending")
	}

	ctx, done = n.beginExternalStartup(t.Context(), "c2")
	startup = externalStartupOf(ctx)
	killed = 0
	if err := startup.launch(func() error { return nil }, func() { killed++ }); err != nil {
		t.Fatal(err)
	}
	if err := finishExternalStartup(ctx); err != nil {
		t.Fatal(err)
	}
	done()
	if killed != 0 {
		t.Fatal("a detached adapter was killed with its startup")
	}

	ctx, done = n.beginExternalStartup(t.Context(), "c3")
	startup = externalStartupOf(ctx)
	failed := errors.New("no such adapter command")
	if err := startup.launch(func() error { return failed }, func() { killed++ }); !errors.Is(err, failed) {
		t.Fatalf("launch = %v", err)
	}
	done()
	if killed != 0 {
		t.Fatal("killed an adapter that never started")
	}
}

// The companion runs in a runner of its own: at a hot exit it is handed over with its instance and runtime.sock
// registration, and keeps running after its bridge stops; the next node process's bridge takes it over under the same
// instance instead of launching another one, and releases it when it stops without a successor.
func TestAgyCompanionOutlivesTheNodeProcessAndIsTakenOver(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script fixture")
	}
	dir := t.TempDir()
	marks := filepath.Join(dir, "marks")
	data := agyCompanionTestDir(t)
	oldFind, oldCmd, oldProbe := findAgyExecutable, agyBridgeCommand, agyBridgeProbeEvery
	t.Cleanup(func() { findAgyExecutable, agyBridgeCommand, agyBridgeProbeEvery = oldFind, oldCmd, oldProbe })
	agyBridgeProbeEvery = 10 * time.Millisecond
	findAgyExecutable = func() string { return "/opt/agent/bin/agy" }
	agyBridgeCommand = func(context.Context, *RuntimeHost, string, string) (*exec.Cmd, error) {
		return markedUntilTerm(marks, "start"), nil
	}

	host := NewRuntimeHost("test", data, filepath.Join(dir, "runtime.sock"))
	host.setAgyBridge(true)
	stopped := false
	defer func() {
		if !stopped {
			host.setAgyBridge(false)
		}
	}()
	waitFor(t, "the companion started", func() bool { return slices.Equal(starts(marks), []string{"start"}) })
	instance := host.builtinAgyInstance()
	var conv string
	waitFor(t, "the companion supervised", func() bool {
		host.agy().mu.Lock()
		pid := host.agy().pid
		host.agy().mu.Unlock()
		liveCompanions.Range(func(k, v any) bool {
			if c := v.(*hostedCompanion); c.runner.runtime == agyCompanionRuntime && c.runner.childPID == pid && pid > 0 {
				conv = k.(string)
				return false
			}
			return true
		})
		return conv != ""
	})

	// The hot exit: the companion is handed over with the runners.
	listed, err := noderunner.List(t.Context(), data)
	if err != nil {
		t.Fatal(err)
	}
	onDisk := map[sessionhost.ConvID]sessionhost.Hosted{}
	for _, h := range listed {
		onDisk[h.Conv] = h
	}
	entries, release := handOffCompanions()(onDisk)
	if len(release) != 0 || len(entries) != 1 {
		t.Fatalf("handed over %v, released %v", entries, release)
	}
	e := entries[0]
	if string(e.Conv) != conv || !e.Companion || e.Runtime != agyCompanionRuntime || e.ChildPID < 2 {
		t.Fatalf("companion entry %+v", e)
	}
	state, err := decodeAgyCompanionState(e.AdapterBlob)
	if err != nil {
		t.Fatal(err)
	}
	if state.Instance != instance || state.Socket != host.dialPath() || state.AgyBin != "/opt/agent/bin/agy" {
		t.Fatalf("companion state %+v", state)
	}
	host.setAgyBridge(false)
	stopped = true
	if health, err := noderunner.Probe(t.Context(), data, conv); err != nil || !health.Alive {
		t.Fatalf("the companion after its bridge stopped: %+v %v", health, err)
	}
	if got := starts(marks); !slices.Equal(got, []string{"start"}) {
		t.Fatalf("the companion was stopped at the hot exit: %v", got)
	}

	// The next node process takes over the generation that lists it.
	runnerHandover.Lock()
	savedPending, savedAdopting := runnerHandover.pending, runnerHandover.adopting
	runnerHandover.pending = &runnerPending{snap: sessionhost.Snapshot{Companions: entries}}
	runnerHandover.adopting = true
	runnerHandover.Unlock()
	t.Cleanup(func() {
		runnerHandover.Lock()
		runnerHandover.pending, runnerHandover.adopting = savedPending, savedAdopting
		runnerHandover.Unlock()
	})
	next := NewRuntimeHost("test", data, filepath.Join(dir, "runtime.sock"))
	next.autoCompanions = true
	wake := make(chan struct{}, 1)
	next.ctx, next.socketCheck = t.Context(), wake
	next.setAgyBridge(true)
	defer next.setAgyBridge(false)
	next.agy().mu.Lock()
	expected, expectedInstance, expectedPID := next.agy().expected, next.agy().instance, next.agy().pid
	next.agy().mu.Unlock()
	if expected != conv || expectedInstance != instance || expectedPID != e.ChildPID {
		t.Fatalf("expected companion %q %q %d", expected, expectedInstance, expectedPID)
	}
	time.Sleep(10 * agyBridgeProbeEvery) // sleep-ok: proves no launch happens while the generation is being taken over
	if got := starts(marks); !slices.Equal(got, []string{"start"}) {
		t.Fatalf("the bridge launched a companion while the generation was being taken over: %v", got)
	}

	client, meta, err := noderunner.Attach(t.Context(), data, conv, e.OutSeq)
	if err != nil {
		t.Fatal(err)
	}
	n := &Node{runtimeHost: next}
	if err := restoreAgyCompanion(t.Context(), n, e, &runnerHostStream{client: client, meta: meta}); err != nil {
		t.Fatal(err)
	}
	runnerHandover.Lock()
	runnerHandover.adopting = false
	runnerHandover.Unlock()
	waitFor(t, "the bridge supervises the companion taken over", func() bool {
		_, ok := liveCompanions.Load(conv)
		return ok
	})
	next.agy().mu.Lock()
	gotInstance, gotPID, gotExpected := next.agy().instance, next.agy().pid, next.agy().expected
	next.agy().mu.Unlock()
	if gotInstance != instance || gotPID != e.ChildPID || gotExpected != "" {
		t.Fatalf("supervising %q pid %d expected %q", gotInstance, gotPID, gotExpected)
	}
	select {
	case <-wake:
	case <-time.After(companionHelloGrace + 2*time.Second):
		t.Fatal("the adopted companion did not request a socket check while waiting for hello")
	}
	if got := starts(marks); !slices.Equal(got, []string{"start"}) {
		t.Fatalf("the take over restarted the companion: %v", got)
	}

	// Without a successor, its bridge stopping releases it.
	next.setAgyBridge(false)
	waitFor(t, "the companion released", func() bool { return slices.Equal(starts(marks), []string{"start", "stopped"}) })
	if _, ok := liveCompanions.Load(conv); ok {
		t.Fatal("a released companion is still listed for the next hot exit")
	}
}

// A take over that finds no bridge to give the companion to fails, and the caller releases it.
func TestRestoreAgyCompanionWithoutABridgeFails(t *testing.T) {
	blob, err := agyCompanionState{Instance: "agy-node-1"}.encode()
	if err != nil {
		t.Fatal(err)
	}
	e := sessionhost.Hosted{Conv: "agyc-00000000", Runtime: agyCompanionRuntime, Companion: true, AdapterBlob: blob}
	if err := restoreAgyCompanion(t.Context(), &Node{}, e, nil); err == nil {
		t.Fatal("restored without a runtime host")
	}
	host := testRuntimeHost(t, "test", filepath.Join(t.TempDir(), "runtime.sock"))
	host.autoCompanions = true
	if err := restoreAgyCompanion(t.Context(), &Node{runtimeHost: host}, e, nil); err == nil {
		t.Fatal("restored without a running bridge")
	}
	e.AdapterBlob = []byte(`{"schema":"persona.agy-companion/v1"}`)
	if err := restoreAgyCompanion(t.Context(), &Node{runtimeHost: host}, e, nil); err == nil {
		t.Fatal("restored a companion state naming no instance")
	}
}
