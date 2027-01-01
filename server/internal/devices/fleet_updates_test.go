//go:build !windows

package devices

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// The automatic node updates take turns in one queue (fleet_updates.go, #28256): a computer that comes back on an old
// build while another is updating waits for it, whichever path started either.

// gateInstalls puts an ssh in front of the rig's that holds each install while the returned gate file is there, and
// writes "start" and "end" around each install to the returned log; removing the gate lets them go.
func gateInstalls(t *testing.T, r *sshRig) (log, gate string) {
	t.Helper()
	dir := t.TempDir()
	log, gate = filepath.Join(dir, "installs"), filepath.Join(dir, "gate")
	if err := os.WriteFile(gate, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	stub := shellQuote(filepath.Join(filepath.Dir(r.calls), "ssh"))
	script := "#!/bin/sh\ncase \"$*\" in *'gzip -dc'*) ;; *) exec " + stub + " \"$@\";; esac\n" +
		"echo start >> " + shellQuote(log) + "\nwhile [ -e " + shellQuote(gate) + " ]; do sleep 0.02; done\n" +
		stub + " \"$@\"\nrc=$?\necho end >> " + shellQuote(log) + "\nexit $rc\n"
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log, gate
}

func installLog(t *testing.T, log string) string {
	t.Helper()
	b, err := os.ReadFile(log)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return strings.Join(strings.Fields(string(b)), " ")
}

func fleetQueued(d *Devices, m *Machine) bool {
	d.fleetUpdates.mu.Lock()
	defer d.fleetUpdates.mu.Unlock()
	return d.fleetUpdates.queued[m]
}

// Two computers that come back on the old build together, as after a hub restart, are updated one by one: the second
// is not sent its build while the first's install has not ended, and goes once the first is back.
func TestComputersBackOnAnOldBuildTogetherAreUpdatedOneByOne(t *testing.T) {
	r := newSSHRig(t, false, false, "box2")
	installs, gate := gateInstalls(t, r)
	r.d.mu.Lock()
	r.d.cfg.AutoUpdateNodes = true
	r.d.mu.Unlock()
	for _, m := range r.ms { // both connections end at once: each reconnect offers the hub's build (updateOnConnect)
		m.reconnect()
	}
	eventually(t, 10*time.Second, "an install started", func() bool { return installLog(t, installs) != "" })
	first, second := r.ms["box"], r.ms["box2"]
	if !first.snapshot().Deploying {
		first, second = second, first
	}
	eventually(t, 10*time.Second, second.cfg.ID+" waiting for its turn, or updating", func() bool {
		return fleetQueued(r.d, second) || second.snapshot().Deploying
	})
	if s := second.snapshot(); s.Deploying {
		t.Fatalf("%s updating beside %s (phase %s)", second.cfg.ID, first.cfg.ID, s.DeployPhase)
	}
	if got := installLog(t, installs); got != "start" {
		t.Fatalf("installs while the first is held: %q, want one start", got)
	}
	if v := r.nodes[second.cfg.ID].version(); v != "old-build" {
		t.Fatalf("%s sent its build while %s was installing: %q", second.cfg.ID, first.cfg.ID, v)
	}
	if err := os.Remove(gate); err != nil {
		t.Fatal(err)
	}
	eventually(t, 30*time.Second, "both updated in turn", func() bool {
		a, okA := r.recordOf(t, r.ms["box"])
		b, okB := r.recordOf(t, r.ms["box2"])
		return okA && okB && a.State == "succeeded" && b.State == "succeeded"
	})
	if got := installLog(t, installs); got != "start end start end" {
		t.Fatalf("installs overlapped: %q", got)
	}
	for id, n := range r.nodes {
		if v := n.version(); v != "hub-build" {
			t.Fatalf("%s runs %q", id, v)
		}
	}
}

// A computer whose update waited for its busy node lets the others go on meanwhile (#23086); idle again, it waits for
// the one updating then rather than install beside it.
func TestComputerIdleAgainWaitsForTheOneUpdating(t *testing.T) {
	r := newSSHRig(t, false, true, "box2") // box first in the fleet's order, busy; box2 idle
	installs, gate := gateInstalls(t, r)
	// Only the fleet update starts them: the connect path, whenever the connections' own look at the machines runs,
	// finds the build tried already (the fleet update sends it regardless), so box is queued again only once idle.
	for _, m := range r.ms {
		seedDeployRecord(t, r.d, m, nodeDeployRecord{Target: "hub-build", State: "failed", At: time.Now().UTC()})
	}
	r.d.mu.Lock()
	r.d.cfg.AutoUpdateNodes = true
	r.d.mu.Unlock()
	go r.d.updateNodes(t.Context())
	eventually(t, 10*time.Second, "box2 installing while box waits for idle", func() bool { return installLog(t, installs) == "start" })
	if s := r.m.snapshot(); !s.Deploying || s.DeployPhase != "waiting_idle" {
		t.Fatalf("box stopped waiting: %+v", s.DeployPhase)
	}
	r.n.busy.Store(false)
	eventually(t, 10*time.Second, "box, idle, waiting for its turn or installing", func() bool {
		return fleetQueued(r.d, r.m) || installLog(t, installs) != "start"
	})
	if got := installLog(t, installs); got != "start" {
		t.Fatalf("installs while box2 is held: %q, want one start", got)
	}
	if v := r.n.version(); v != "old-build" {
		t.Fatalf("box installed beside box2: %q", v)
	}
	if err := os.Remove(gate); err != nil {
		t.Fatal(err)
	}
	eventually(t, 30*time.Second, "both updated in turn", func() bool {
		a, okA := r.recordOf(t, r.m)
		b, okB := r.recordOf(t, r.ms["box2"])
		return okA && okB && a.State == "succeeded" && b.State == "succeeded"
	})
	if got := installLog(t, installs); got != "start end start end" {
		t.Fatalf("installs overlapped: %q", got)
	}
}

// An update the hub queued for a computer that was offline waits for its turn too when the computer comes back while
// another one is updating (nodeUpdateConnected), and goes once that one is done.
func TestQueuedUpdateOnReconnectWaitsForTheOneUpdating(t *testing.T) {
	isolateNodeBinaries(t)
	h, m, n, _ := linkedDeployFixture(t, kindLink)
	full := filepath.Join(nodeBinaryDir(), "personad-linux-amd64")
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	copyFile(t, builtVersionedProgram(t, nodeproto.ProgramPersonad, "linux", "amd64", "new-build"), full)
	expected, err := os.ReadFile(full)
	if err != nil {
		t.Fatal(err)
	}
	n.mu.Lock()
	n.expected = expected
	n.mu.Unlock()
	h.opts.Store = newMemStore()
	if err := m.saveDeployRecord(context.Background(), nodeDeployRecord{Target: h.hubVersion(), State: "queued"}); err != nil {
		t.Fatal(err)
	}
	other := newMachine(h, MachineConfig{ID: "other", Kind: "ssh", SSHHost: "other.invalid"})
	h.addEntry(other)
	other.mu.Lock()
	other.beginDeployLocked("transferring") // another computer's update, still installing
	other.mu.Unlock()

	m.mu.Lock()
	peer, info := m.peer, m.info
	m.mu.Unlock()
	back := make(chan struct{})
	go func() { defer close(back); m.nodeUpdateConnected(context.Background(), peer, info) }()
	eventually(t, 10*time.Second, "the queued update waiting for its turn", func() bool { return fleetQueued(h, m) })
	if s := m.snapshot(); s.Deploying {
		t.Fatalf("resumed beside another computer's update: %+v", s)
	}
	n.mu.Lock()
	begun := n.begin
	n.mu.Unlock()
	if begun != 0 {
		t.Fatalf("node.update.begin %d times while the other computer updated", begun)
	}

	other.mu.Lock()
	other.endDeployLocked(nil)
	other.mu.Unlock()
	eventually(t, 10*time.Second, "the queued update sent once the other was done", func() bool {
		n.mu.Lock()
		defer n.mu.Unlock()
		return n.begin == 1
	})
	waitMachine(t, m, 10*time.Second, func(s proto.Machine) bool { return !s.Deploying })
	<-back
	if record, found := readDeployRecord(t, h, m); !found || record.State != "succeeded" {
		t.Fatalf("record %+v found=%v, error %q", record, found, m.snapshot().DeployError)
	}
}

// An update that runs past the turn cap no longer holds the others: one that hangs does not keep every other computer
// on the old build. The next does not go before the cap either.
func TestFleetQueueGoesOnPastAnUpdateThatRunsTooLong(t *testing.T) {
	d := newTestDevices(t)
	d.cfg.AutoUpdateNodes = true
	const turnCap = 300 * time.Millisecond
	d.fleetUpdates.turnCap = turnCap
	hung := newMachine(d, MachineConfig{ID: "hung", Kind: "ssh", SSHHost: "hung.invalid"})
	next := newMachine(d, MachineConfig{ID: "next", Kind: "ssh", SSHHost: "next.invalid"})
	d.addEntry(hung)
	d.addEntry(next)
	hung.mu.Lock()
	hung.beginDeployLocked("transferring")
	hung.mu.Unlock()
	t.Cleanup(func() {
		hung.mu.Lock()
		hung.endDeployLocked(nil)
		hung.mu.Unlock()
	})
	queued := time.Now()
	started := make(chan time.Time, 1)
	go d.queueFleetUpdate(next, func(context.Context) { started <- time.Now() })
	select {
	case at := <-started:
		if waited := at.Sub(queued); waited < turnCap {
			t.Fatalf("went after %s, before the cap %s", waited, turnCap)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("still waits for the update past the cap")
	}
	if !hung.snapshot().Deploying {
		t.Fatal("the hung update was stopped: the queue only stops waiting for it")
	}
}
