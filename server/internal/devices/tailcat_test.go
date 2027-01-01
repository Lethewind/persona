package devices

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/devices/devicestest"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/testkit"
)

// connect makes one connection through the machine's own hub.json entry and serves it until it ends (tests drive a
// machine this way, without the run loop).
func (m *Machine) connect(ctx context.Context) error {
	c, err := m.establish(ctx, cfgPath(m))
	if err != nil {
		return err
	}
	err = m.serve(ctx, c)
	c.close()
	m.detach(err, false)
	return err
}

// waitVia waits until a call reaches the node the given way, and returns the machine's snapshot then.
func waitVia(t *testing.T, m *Machine, via string) {
	t.Helper()
	waitMachine(t, m, 20*time.Second, func(s proto.Machine) bool {
		if !s.Online || s.Transport != via {
			return false
		}
		var out struct {
			PID int `json:"pid"`
		}
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		if err := m.call(ctx, "ping", map[string]any{}, &out); err != nil {
			return false
		}
		return via == "tailcat" && out.PID == -1 || via == "ssh" && out.PID > 0
	})
}

// tailcatMachine is a machine reachable both ways, with its timings shortened.
func tailcatMachine(h *Devices, retry, probe, check time.Duration) *Machine {
	m := newMachine(h, MachineConfig{ID: "box", Name: "Box", Kind: "ssh", SSHHost: "box", TailcatAddr: "tc-test"})
	h.opts.OnConnected = func(string) { h.changed() }
	m.timings = tailcatTimings{directRetry: retry, directProbeEvery: probe, checkEvery: check}
	return m
}

// ssh first; when it fails, tailcat right away; and the next reconnects go to tailcat first for a while instead
// of waiting on ssh again.
func TestFallsBackToTailcatWhenSSHFails(t *testing.T) {
	h := newTestDevices(t)
	m := tailcatMachine(h, time.Hour, time.Hour, time.Hour)
	var sshTries, dials atomic.Int32
	m.nodeCmd = func(ctx context.Context) *exec.Cmd { sshTries.Add(1); return devicestest.SSHDown(ctx) }
	m.dialTailcat = devicestest.TailcatNode(&dials)
	m.probeDirect = func(context.Context) error { return errors.New("still down") }
	runMachine(t, m)
	waitVia(t, m, "tailcat")
	if sshTries.Load() != 1 {
		t.Fatalf("ssh tried %d times before tailcat, want 1", sshTries.Load())
	}
	if got := m.transports(); strings.Join(got, ",") != "tailcat,ssh" {
		t.Fatalf("after ssh failed: transports %v, want tailcat first", got)
	}

	m.reconnect()
	waitVia(t, m, "tailcat")
	if dials.Load() < 2 {
		t.Fatalf("reconnect did not dial tailcat again (%d dials)", dials.Load())
	}
	if sshTries.Load() != 1 {
		t.Fatalf("reconnect waited on ssh again (%d tries) though it failed just now", sshTries.Load())
	}
}

// On tailcat the hub keeps checking ssh, and goes back to it once it works.
func TestGoesBackToSSHWhenItWorksAgain(t *testing.T) {
	h := newTestDevices(t)
	m := tailcatMachine(h, time.Hour, 200*time.Millisecond, time.Hour)
	var fixed atomic.Bool
	m.nodeCmd = func(ctx context.Context) *exec.Cmd {
		if fixed.Load() {
			return devicestest.SSHUp(ctx)
		}
		return devicestest.SSHDown(ctx)
	}
	var dials atomic.Int32
	m.dialTailcat = devicestest.TailcatNode(&dials)
	m.probeDirect = func(context.Context) error {
		if fixed.Load() {
			return nil
		}
		return errors.New("down")
	}
	runMachine(t, m)
	waitVia(t, m, "tailcat")
	fixed.Store(true)
	waitVia(t, m, "ssh")
	if got := m.transports(); strings.Join(got, ",") != "ssh,tailcat" {
		t.Fatalf("back on ssh: transports %v, want ssh first", got)
	}
}

// Not while a question waits on the phone: switching reconnects, which would cancel it.
func TestStaysOnTailcatWhileAnInteractionWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newTestDevices(t)
		m := tailcatMachine(h, time.Hour, 100*time.Millisecond, time.Hour)
		var probes atomic.Int32
		m.nodeCmd = func(ctx context.Context) *exec.Cmd { return devicestest.SSHDown(ctx) }
		var dials atomic.Int32
		m.dialTailcat = devicestest.TailcatNode(&dials)
		m.probeDirect = func(context.Context) error { probes.Add(1); return nil }
		m.directFailed = time.Now() // ssh failed a moment ago: tailcat goes first, and no ssh process starts in the bubble
		m.pending = 1               // a question it asked waits on the phone (interaction.create, through the hub)
		runMachine(t, m)
		waitVia(t, m, "tailcat")
		time.Sleep(600 * time.Millisecond)
		if probes.Load() != 0 {
			t.Fatalf("probed ssh %d times with a question waiting", probes.Load())
		}
		if s := m.snapshot(); s.Transport != "tailcat" {
			t.Fatalf("switched to %q with a question waiting", s.Transport)
		}
	})
}

// A machine without a tailcat address is ssh only, as before; kind tailcat never tries ssh.
func TestTransports(t *testing.T) {
	h := newTestDevices(t)
	for _, c := range []struct {
		cfg  MachineConfig
		want string
	}{
		{MachineConfig{ID: "a", Kind: "local"}, "local"},
		{MachineConfig{ID: "a", Kind: "ssh", SSHHost: "a"}, "ssh"},
		{MachineConfig{ID: "a", Kind: "ssh", SSHHost: "a", TailcatAddr: "tc"}, "ssh,tailcat"},
		{MachineConfig{ID: "a", Kind: "tailcat", TailcatAddr: "tc"}, "tailcat"},
	} {
		if got := strings.Join(newMachine(h, c.cfg).transports(), ","); got != c.want {
			t.Errorf("%+v: %s, want %s", c.cfg, got, c.want)
		}
	}
}

// Both ways failing: the machine's error says why for each.
func TestBothWaysFailing(t *testing.T) {
	h := newTestDevices(t)
	m := tailcatMachine(h, time.Hour, time.Hour, time.Hour)
	m.nodeCmd = devicestest.SSHDown
	m.dialTailcat = func(context.Context) (net.Conn, error) { return nil, errors.New("no answer") }
	err := m.connect(context.Background())
	if err == nil || !strings.Contains(err.Error(), "ssh：ssh: connect to host box") || !strings.Contains(err.Error(), "tailcat：no answer") {
		t.Fatalf("error %v, want both reasons", err)
	}
	if s := m.snapshot(); s.Online || s.Transport != "" {
		t.Fatalf("online=%v transport=%q after both failed", s.Online, s.Transport)
	}
}

// ssh's last line is the error even when the stderr reader is behind as the process ends (a loaded machine): closing
// the process lets the reader finish before Wait closes the pipe, so the line written after the first is not lost (#5254).
func TestBothWaysFailingKeepsSSHsLastLineWhenTheReaderIsBehind(t *testing.T) {
	h := New(Options{Hub: &fakeHost{}, Store: newMemStore(), Logf: func(string, ...any) { time.Sleep(300 * time.Millisecond) }})
	m := tailcatMachine(h, time.Hour, time.Hour, time.Hour)
	m.nodeCmd = func(ctx context.Context) *exec.Cmd {
		return exec.CommandContext(ctx, "sh", "-c",
			"echo 'Warning: Permanently added box' >&2; sleep 0.1; echo 'ssh: connect to host box port 22: Operation timed out' >&2; exit 255")
	}
	m.dialTailcat = func(context.Context) (net.Conn, error) { return nil, errors.New("no answer") }
	err := m.connect(context.Background())
	if err == nil || !strings.Contains(err.Error(), "ssh：ssh: connect to host box") {
		t.Fatalf("error %v, want ssh's last line", err)
	}
}

// A tailcat connection that stops answering is ended after two missed pings, and the machine reconnects.
func TestDeadTailcatConnectionIsNoticed(t *testing.T) {
	h := newTestDevices(t)
	m := tailcatMachine(h, time.Hour, time.Hour, 100*time.Millisecond)
	m.cfg.Kind = "tailcat"
	var dials atomic.Int32
	m.dialTailcat = func(ctx context.Context) (net.Conn, error) { dials.Add(1); return devicestest.SilentNode(ctx) }
	runMachine(t, m)
	deadline := time.Now().Add(15 * time.Second)
	for dials.Load() < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("the silent connection was kept (%d dials, error %q)", dials.Load(), m.snapshot().Error)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// ssh logs in but the node does not answer over it: going back to ssh fails right away each time, so the hub
// waits twice as long before trying again instead of dropping the connection every few minutes.
func TestGoingBackToSSHBacksOffWhenItFailsAgain(t *testing.T) {
	testkit.Slow(t, "waits out doubling path back-offs in real time")
	h := newTestDevices(t)
	m := tailcatMachine(h, time.Hour, 150*time.Millisecond, time.Hour)
	var sshTries, dials atomic.Int32
	m.nodeCmd = func(ctx context.Context) *exec.Cmd { sshTries.Add(1); return devicestest.SSHDown(ctx) }
	m.dialTailcat = devicestest.TailcatNode(&dials)
	m.probeDirect = func(context.Context) error { return nil } // `ssh host true` works
	runMachine(t, m)
	deadline := time.Now().Add(20 * time.Second)
	for {
		m.mu.Lock()
		flaps := m.flaps
		m.mu.Unlock()
		if flaps >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("flaps %d after %d ssh tries", flaps, sshTries.Load())
		}
		time.Sleep(50 * time.Millisecond)
	}
	if got, want := m.probeEvery(), 150*time.Millisecond<<2; got < want {
		t.Fatalf("probe every %s after two failed switches, want at least %s", got, want)
	}
	waitVia(t, m, "tailcat")
}

// A node that stops reading after node.info: the hub's next write (the ping) blocks for good, as on a dead
// connection with a full send buffer. The watcher must not wait on it: the connection still ends.
func TestStuckWriteStillEndsTheConnection(t *testing.T) {
	h := newTestDevices(t)
	m := tailcatMachine(h, time.Hour, time.Hour, 100*time.Millisecond)
	m.cfg.Kind = "tailcat"
	var dials atomic.Int32
	m.dialTailcat = func(context.Context) (net.Conn, error) {
		dials.Add(1)
		hubSide, nodeSide := net.Pipe()
		go func() {
			// answer node.info, then never read again (net.Pipe has no buffer: every hub write blocks)
			var req struct {
				ID string `json:"id"`
			}
			if err := json.NewDecoder(nodeSide).Decode(&req); err == nil {
				_, _ = nodeSide.Write([]byte(`{"id":"` + req.ID + `","result":{}}` + "\n"))
			}
		}()
		return hubSide, nil
	}
	runMachine(t, m)
	deadline := time.Now().Add(15 * time.Second)
	for dials.Load() < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("a connection stuck on a write was kept (%d dials)", dials.Load())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// A connection busy sending (a big page over a slow relay) is alive even if a ping's answer is stuck behind it.
//
// The connection's idle time runs on the test's clock: it moves half a check between two requests from the node, so
// at every check the connection moved bytes less than a check ago however late the machine runs the watcher. Without
// those requests the clock would reach a whole check after two steps and the watcher would ping.
func TestBusyConnectionIsKept(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newTestDevices(t)
		const check = 100 * time.Millisecond
		m := tailcatMachine(h, time.Hour, time.Hour, check)
		m.cfg.Kind = "tailcat"
		var clock atomic.Int64 // unix nanoseconds, moved only below
		clock.Store(time.Now().UnixNano())
		m.timings.now = func() time.Time { return time.Unix(0, clock.Load()) }
		serve, stop := context.WithCancel(context.Background())
		t.Cleanup(stop) // the calls the node never answers end with the test
		var dials, pings atomic.Int32
		nodes := make(chan *rpc.Peer, 1)
		m.dialTailcat = func(ctx context.Context) (net.Conn, error) {
			dials.Add(1)
			hubSide, nodeSide := net.Pipe()
			p := rpc.New("n", nodeSide)
			p.OnRequest = func(ctx context.Context, method string, _ json.RawMessage) (any, error) {
				if method == "node.info" {
					return map[string]any{}, nil
				}
				if method == "ping" {
					pings.Add(1)
				}
				<-ctx.Done() // never answers a ping
				return nil, ctx.Err()
			}
			go func() { _ = p.Serve(serve, nodeSide); nodeSide.Close() }()
			select {
			case nodes <- p:
			default:
			}
			return hubSide, nil
		}
		runMachine(t, m)
		var node *rpc.Peer
		select {
		case node = <-nodes:
		case <-time.After(10 * time.Second):
			t.Fatal("never dialed")
		}
		eventually(t, 10*time.Second, "online over tailcat", func() bool { return m.snapshot().Online })

		// Busy: the node keeps asking the hub, as a long transfer keeps moving bytes. The answer coming back means the
		// hub read the request, so the connection noted it at the clock's time before the clock moves again.
		for i := 0; i < 15; i++ {
			clock.Add(int64(check / 2))
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			err := node.Call(ctx, "state.load", map[string]any{}, nil)
			cancel()
			if err != nil {
				t.Fatalf("request %d from the node: %v", i, err)
			}
			time.Sleep(check / 2) // real time, so the watcher's checks run meanwhile
		}
		if n := pings.Load(); n != 0 {
			t.Fatalf("a busy connection was pinged %d times", n)
		}
		if n := dials.Load(); n != 1 {
			t.Fatalf("a busy connection was dropped (%d dials)", n)
		}
		if !m.snapshot().Online {
			t.Fatal("offline while the node was sending")
		}
	})
}

// Model one cached registration per server lifetime. A stale dial gets no
// reply until its deadline, even if the replacement is already serving.
func TestTailcatRegistrationAfterLoss(t *testing.T) {
	for _, loss := range []string{"restart", "missed heartbeats", "resumable silence", "unannounced disconnect"} {
		t.Run(loss, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d := newTestDevices(t)
				m := newMachine(d, MachineConfig{ID: "probe", Kind: "tailcat", TailcatAddr: "tc-test"})
				m.timings.checkEvery = 21 * time.Second // longer than the ping deadline
				// A resumable peer's stale-frame monitor fires before the second ping.
				n := &residentNode{noResume: loss == "missed heartbeats"}
				d.jitterFn = func(time.Duration) time.Duration { return 0 }
				connected, resumed := make(chan struct{}, 2), make(chan struct{}, 2)
				d.opts.OnConnected = func(string) { connected <- struct{}{} }
				d.opts.OnResumed = func(string) { resumed <- struct{}{} }
				cache := &devicestest.Registration{}
				m.resetTailcat = cache.Reset
				m.dialTailcat = func(ctx context.Context) (net.Conn, error) { return cache.Dial(ctx, n.dial) }
				d.addEntry(m)
				t.Cleanup(func() {
					n.mu.Lock()
					peer := n.peer
					n.mu.Unlock()
					if peer != nil {
						peer.Close(net.ErrClosed)
					}
				})
				runMachine(t, m)
				<-connected
				synctest.Wait()
				start := time.Now()
				ready, limit := resumed, 5*time.Second
				switch loss {
				case "restart":
					ready, limit = connected, 5*time.Second
					watch := newNodeDeployWatch("", "")
					defer m.setDeployWatch(watch)()
					n.mu.Lock()
					peer := n.peer
					n.mu.Unlock()
					if err := peer.Notify(nodeproto.EventRestarting, nil); err != nil {
						t.Fatal(err)
					}
					<-watch.handover
					peer.Close(net.ErrClosed)
					n.cut()
				case "missed heartbeats":
					ready, limit = connected, 2*m.timings.checkEvery+21*time.Second
					n.mu.Lock()
					old := n.conn
					n.mu.Unlock()
					defer old.Close() // a fresh peer does not retire the old node's silent reader
					n.die()
					cache.Delay.Enable()
				case "resumable silence":
					limit = 2 * m.timings.checkEvery
					n.die()
				case "unannounced disconnect":
					n.cut()
				}
				select {
				case <-ready:
				case <-time.After(limit):
					t.Fatal("no recovery on first dial")
				}
				if err := m.call(t.Context(), "ping", nil, nil); err != nil {
					t.Fatal(err)
				}
				attempts, fresh := n.counts()
				if n.noResume && cache.Delay.Count() < 2 {
					t.Fatal("expected two delayed probe writes")
				}
				if attempts != 2 || cache.Resets() != 1 || (fresh == 2) != (ready == connected) || time.Since(start) >= limit {
					t.Fatalf("recovery took %s, transports=%d fresh=%d resets=%d", time.Since(start), attempts, fresh, cache.Resets())
				}
			})
		})
	}
}

func TestTailcatDialBudgets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newTestDevices(t)
		m := newMachine(d, MachineConfig{ID: "probe", Kind: "tailcat", TailcatAddr: "tc-test"})
		m.dialTailcat = func(ctx context.Context) (net.Conn, error) { <-ctx.Done(); return nil, ctx.Err() }
		resets := 0
		m.resetTailcat = func() { resets++ }
		start := time.Now()
		_, err := m.openPipe(t.Context(), cfgPath(m), "tailcat")
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 15*time.Second || resets != 1 {
			t.Fatalf("initial dial %s, resets=%d: %v", time.Since(start), resets, err)
		}
		start = time.Now()
		err = m.tryResume(&nodeConn{ctx: t.Context()}, cfgPath(m), "tailcat", nil)
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 10*time.Second || resets != 2 {
			t.Fatalf("resume dial %s, resets=%d: %v", time.Since(start), resets, err)
		}
	})
}

func TestTailcatSwitchRetainsOnlySharedTunnel(t *testing.T) {
	d := newTestDevices(t)
	m := newMachine(d, MachineConfig{ID: "old", Kind: "tailcat", TailcatAddr: "tc-shared"})
	other := newMachine(d, MachineConfig{ID: "new", Kind: "tailcat", TailcatAddr: "tc-shared"})
	next := &nodeConn{path: cfgPath(other), via: "tailcat"}
	resets := 0
	m.resetTailcat = func() { resets++ }
	m.retireTailcat(next)
	if resets != 0 {
		t.Fatal("closed the prepared route's shared client")
	}
	next.via = "ssh"
	m.retireTailcat(next)
	next.via, other.cfg.TailcatAddr = "tailcat", "tc-other"
	m.retireTailcat(next)
	m.retireTailcat(nil)
	if resets != 3 {
		t.Fatalf("retired %d clients, want 3", resets)
	}
}
