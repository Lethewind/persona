//go:build !windows

package devices

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A node the hub starts over ssh (`personad node --stdio`, no update RPC) that does not come back after an install gets
// its previous build back (deploy_rollback.go, #24458); its automatic update looks again before the restart, and the
// fleet update holds only for a node that said it is busy (deploy.go waitAutoDeployIdle, #23086).

// stdioNode is such a node: the program the hub starts is remote_bin under home (an ssh stub runs the hub's commands
// there, relaySSH), so it reports the build the deploy installed, and it says whether a restart would cut work
// (sessions.list update_busy) as a current node does. down: it does not start (the dial fails).
type stdioNode struct {
	bin  string
	busy atomic.Bool
	down atomic.Bool
	// busyOnceInstalled: busy while remote_bin is the hub's build (work started during the transfer).
	busyOnceInstalled atomic.Bool
	looks             atomic.Int64 // sessions.list calls: the hub asking whether it is busy
	failedDials       atomic.Int64 // connections tried while down
	mu                sync.Mutex
	dial              int
}

// lookedAgain waits until the hub has asked the node n more times whether it is busy.
func (n *stdioNode) lookedAgain(t *testing.T, more int64) {
	t.Helper()
	want := n.looks.Load() + more
	eventually(t, 10*time.Second, "the hub looking again", func() bool { return n.looks.Load() >= want })
}

func (n *stdioNode) dials() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.dial
}

func (n *stdioNode) version() string {
	out, err := exec.Command(n.bin, "version").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func (n *stdioNode) dialNode(context.Context) (net.Conn, error) {
	if n.down.Load() {
		n.failedDials.Add(1)
		return nil, errors.New("the node did not start")
	}
	n.mu.Lock()
	n.dial++
	id := n.dial
	n.mu.Unlock()
	info := proto.NodeInfo{Hostname: "box", OS: runtime.GOOS, Arch: runtime.GOARCH, Version: n.version(),
		Protocol: nodeproto.Version, ProtocolMin: nodeproto.MinVersion, Capabilities: nodeproto.Announced}
	info.Instance = &proto.NodeInstance{ID: proto.NodeInstanceID("instance-" + string(rune('a'+id))), PID: 100 + id, StartedAt: time.Now()}
	managerSide, nodeSide := net.Pipe()
	p := rpc.New("n", nodeSide)
	p.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		switch method {
		case "node.info":
			return info, nil
		case "sessions.list":
			n.looks.Add(1)
			busy := n.busy.Load() || n.busyOnceInstalled.Load() && n.version() == "hub-build"
			return map[string]any{"sessions": []proto.Session{}, "update_busy": busy}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	go func() { _ = p.Serve(context.Background(), nodeSide); nodeSide.Close() }()
	return managerSide, nil
}

// sshRig is a hub of version hub-build with automatic updates as asked and its personad build for this platform, and
// computers reached over ssh (box, and any more named), each with remote_bin (~/.persona/bin/personad under its own
// home) on old-build. The ssh stub runs the hub's command with HOME at the home of the host it is given.
type sshRig struct {
	d     *Devices
	m     *Machine // box
	n     *stdioNode
	calls string
	nodes map[string]*stdioNode
	ms    map[string]*Machine
}

func newSSHRig(t *testing.T, auto, busy bool, more ...string) *sshRig {
	t.Helper()
	isolateNodeBinaries(t)
	if deployPoll > 20*time.Millisecond { // a test that set its own timers keeps them
		withDeployTimers(t, 30*time.Second, 20*time.Millisecond, deployTransferIdle, deployTailcatSettle)
	}
	plat := runtime.GOOS + "-" + runtime.GOARCH
	copyFile(t, builtVersionedProgram(t, "personad", runtime.GOOS, runtime.GOARCH, "hub-build"), filepath.Join(nodeBinaryDir(), "personad-"+plat))
	r := &sshRig{nodes: map[string]*stdioNode{}, ms: map[string]*Machine{}}
	r.d = newTestDevices(t)
	r.d.mu.Lock()
	r.d.cfg.HubVersion, r.d.cfg.AutoUpdateNodes = "hub-build", auto
	r.d.mu.Unlock()
	stubs := t.TempDir()
	r.calls = filepath.Join(stubs, "calls")
	cases := ""
	for _, id := range append([]string{"box"}, more...) {
		home := t.TempDir()
		n := &stdioNode{bin: filepath.Join(home, ".persona", "bin", "personad")}
		copyFile(t, builtVersionedProgram(t, "personad", runtime.GOOS, runtime.GOARCH, "old-build"), n.bin)
		r.nodes[id] = n
		cases += id + ".invalid) h=" + shellQuote(home) + ";; "
	}
	// sshArgs ends with "--", the host and the command.
	stub := "#!/bin/sh\nfor a; do host=$last; last=$a; done\nprintf '%s\\n' \"$last\" >> " + shellQuote(r.calls) + "\n" +
		"case \"$host\" in " + cases + "*) exit 255;; esac\nHOME=$h exec /bin/sh -c \"$last\"\n"
	if err := os.WriteFile(filepath.Join(stubs, "ssh"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", stubs+string(os.PathListSeparator)+os.Getenv("PATH"))
	r.nodes["box"].busy.Store(busy)
	for _, id := range append([]string{"box"}, more...) {
		m := newMachine(r.d, MachineConfig{ID: id, Name: id, Kind: "ssh", SSHHost: id + ".invalid"})
		m.deployRetry, m.reconnectGrace = 20*time.Millisecond, 0
		m.dialNode = r.nodes[id].dialNode
		r.d.addEntry(m)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); m.run(ctx) }()
		t.Cleanup(func() { cancel(); <-done })
		r.ms[id] = m
	}
	for id, m := range r.ms {
		eventually(t, 5*time.Second, id+" connected", m.reachable)
	}
	r.m, r.n = r.ms["box"], r.nodes["box"]
	return r
}

// installs is how many deploy scripts (gzip on stdin) ran over ssh.
func (r *sshRig) installs() int {
	b, _ := os.ReadFile(r.calls)
	return strings.Count(string(b), "gzip -dc")
}

func (r *sshRig) record(t *testing.T) (nodeDeployRecord, bool) {
	t.Helper()
	return r.recordOf(t, r.m)
}

func (r *sshRig) recordOf(t *testing.T, m *Machine) (nodeDeployRecord, bool) {
	t.Helper()
	var record nodeDeployRecord
	found, err := r.d.opts.Store.(*memStore).Setting(context.Background(), m.deployRecordKey(), &record)
	if err != nil {
		t.Fatal(err)
	}
	return record, found
}

func (r *sshRig) installed(t *testing.T) string {
	t.Helper()
	return r.n.version()
}

func TestSSHUpdateRequestedReconnectHasNoBackoff(t *testing.T) {
	oldRetry := pathRetry
	pathRetry = time.Second
	t.Cleanup(func() { pathRetry = oldRetry })
	r := newSSHRig(t, false, false)
	if err := r.d.Redeploy(context.Background(), "box"); err != nil {
		t.Fatal(err)
	}
	if r.installed(t) != "hub-build" || !r.m.reachable() {
		t.Fatal("updated node did not reconnect on the target build")
	}
	p := r.m.activePath()
	r.d.fleet.mu.Lock()
	h := *r.d.fleet.healthLocked(p.key)
	r.d.fleet.mu.Unlock()
	if h.fails != 0 || !h.failUntil.IsZero() || h.err != "" {
		t.Fatalf("SSH update penalized its requested reconnect: %+v", h)
	}
	if chosen, wait := r.d.choosePath(r.m); chosen == nil || chosen.key != p.key || wait != 0 {
		t.Fatalf("updated path is not immediately eligible: path=%v wait=%s", chosen, wait)
	}
}

// Work that starts during the transfer holds the restart: the update looks again after the install and reconnects
// only once the node is idle.
func TestAutomaticSSHUpdateLooksAgainBeforeRestarting(t *testing.T) {
	r := newSSHRig(t, false, false)
	r.n.busyOnceInstalled.Store(true)
	dials := r.n.dials()
	r.d.mu.Lock()
	r.d.cfg.AutoUpdateNodes = true
	r.d.mu.Unlock()
	if err := r.m.startAutoDeploy(); err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, "installed", func() bool { return r.installed(t) == "hub-build" })
	waitMachine(t, r.m, 5*time.Second, func(s proto.Machine) bool { return s.Deploying && s.DeployPhase == "waiting_idle" })
	r.n.lookedAgain(t, 5)
	if got := r.n.dials(); got != dials {
		t.Fatalf("the busy node was restarted: %d connections, want %d", got, dials)
	}
	r.n.busyOnceInstalled.Store(false)
	waitMachine(t, r.m, 30*time.Second, func(s proto.Machine) bool { return !s.Deploying })
	if e := r.m.snapshot().DeployError; e != "" {
		t.Fatalf("the update failed: %s", e)
	}
	if record, found := r.record(t); !found || record.State != "succeeded" {
		t.Fatalf("kept outcome: %+v found=%v", record, found)
	}
}

// A node that does not come back after the install gets the build it had back from .prev, and the outcome says so.
func TestNodeThatDoesNotComeBackGetsItsPreviousBuildBack(t *testing.T) {
	withDeployTimers(t, 500*time.Millisecond, 20*time.Millisecond, 2*time.Minute, deployTailcatSettle)
	r := newSSHRig(t, false, false)
	r.n.down.Store(true) // the new build never connects
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	err := r.d.Redeploy(ctx, "box")
	if err == nil {
		t.Fatal("Redeploy of a node that did not come back: no error")
	}
	if v := r.installed(t); v != "old-build" {
		t.Fatalf("remote_bin after the rollback: %q, want old-build", v)
	}
	if _, statErr := os.Stat(r.n.bin + ".prev"); !os.IsNotExist(statErr) {
		t.Fatalf(".prev after it was put back: %v", statErr)
	}
	if e := r.m.snapshot().DeployError; !strings.Contains(e, "换回之前的版本") && !strings.Contains(e, "previous version was put back") {
		t.Fatalf("the outcome does not say the previous build was put back: %q", e)
	}
	if record, found := r.record(t); !found || record.State != "failed" {
		t.Fatalf("kept outcome: %+v found=%v", record, found)
	}
}

// The rollback leaves a file another deploy replaced since, and one with no .prev.
func TestRollbackScriptPutsBackOnlyWhatThisDeployInstalled(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "personad")
	run := func() (string, int) {
		out, err := exec.Command("/bin/sh", "-c", rollbackScript(bin, "hub-build")).CombinedOutput()
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return string(out), exit.ExitCode()
		}
		if err != nil {
			t.Fatal(err)
		}
		return string(out), 0
	}
	ver := func(path string) string {
		out, _ := exec.Command(path, "version").Output()
		return strings.TrimSpace(string(out))
	}
	copyFile(t, builtVersionedProgram(t, "personad", runtime.GOOS, runtime.GOARCH, "hub-build"), bin)
	if _, code := run(); code != rollbackExitNoPrev {
		t.Fatalf("no .prev: exit %d, want %d", code, rollbackExitNoPrev)
	}
	copyFile(t, builtVersionedProgram(t, "personad", runtime.GOOS, runtime.GOARCH, "old-build"), bin+".prev")
	copyFile(t, builtVersionedProgram(t, "personad", runtime.GOOS, runtime.GOARCH, "other-build"), bin)
	if _, code := run(); code != rollbackExitReplaced || ver(bin) != "other-build" {
		t.Fatalf("replaced by another deploy: exit %d, installed %q", code, ver(bin))
	}
	copyFile(t, builtVersionedProgram(t, "personad", runtime.GOOS, runtime.GOARCH, "hub-build"), bin)
	out, code := run()
	if code != 0 || ver(bin) != "old-build" || strings.TrimSpace(out) != "old-build" {
		t.Fatalf("rollback: exit %d, said %q, installed %q", code, out, ver(bin))
	}
}

// The fleet update does not hold the other computers while one waits for its node to be idle.
func TestFleetUpdateGoesOnPastAComputerWaitingForIdle(t *testing.T) {
	r := newSSHRig(t, false, true, "box2") // box first in the fleet's order, busy; box2 idle
	r.d.mu.Lock()
	r.d.cfg.AutoUpdateNodes = true
	r.d.mu.Unlock()
	go r.d.updateNodes(t.Context())
	waitMachine(t, r.m, 5*time.Second, func(s proto.Machine) bool { return s.Deploying && s.DeployPhase == "waiting_idle" })
	eventually(t, 20*time.Second, "box2 updated while box waits", func() bool {
		record, found := r.recordOf(t, r.ms["box2"])
		return found && record.State == "succeeded" && r.nodes["box2"].version() == "hub-build"
	})
	if s := r.m.snapshot(); !s.Deploying || s.DeployPhase != "waiting_idle" {
		t.Fatalf("box stopped waiting: %+v", s)
	}
	if v := r.n.version(); v != "old-build" {
		t.Fatalf("busy box installed: %q", v)
	}
}

// Idle computers still go one by one: the second is not sent its build while the first, installed, has not come back.
func TestFleetUpdateStillGoesOneByOne(t *testing.T) {
	r := newSSHRig(t, false, false, "box2")
	r.n.down.Store(true) // box's next connection fails until let through
	// The fleet loop alone: each machine's connect handler runs updateOnConnect on a goroutine of its own, which could
	// read the switch below as on and send box2 its build beside the loop (#28256). A record of the build tried already
	// makes it pass, whenever it runs; the loop deploys regardless of the record.
	for _, m := range r.ms {
		if err := r.d.opts.Store.(*memStore).PutSetting(t.Context(), m.deployRecordKey(), nodeDeployRecord{Target: "hub-build", State: "failed", At: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	r.d.mu.Lock()
	r.d.cfg.AutoUpdateNodes = true
	r.d.mu.Unlock()
	go r.d.updateNodes(t.Context())
	eventually(t, 10*time.Second, "box installed and not back", func() bool { return r.n.failedDials.Load() > 0 })
	if v := r.nodes["box2"].version(); v != "old-build" {
		t.Fatalf("box2 sent its build while box was still restarting: %q", v)
	}
	r.n.down.Store(false)
	eventually(t, 30*time.Second, "both updated in turn", func() bool {
		a, okA := r.recordOf(t, r.m)
		b, okB := r.recordOf(t, r.ms["box2"])
		return okA && okB && a.State == "succeeded" && b.State == "succeeded"
	})
}
