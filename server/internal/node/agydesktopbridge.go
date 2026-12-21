package node

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/runtimepkg"
)

// The Antigravity Desktop companion runtime (docs/integrations/runtimes.md "Antigravity Desktop (macOS)").
// On macOS, when Antigravity Desktop is running (a live private descriptor under ~/.gemini/antigravity/daemon/hub_<port>.json)
// and no external antigravity-desktop runtime is connected on runtime.sock, a production RuntimeHost writes out the embedded
// persona-antigravity-runtime package and supervises `antigravity/desktop.mjs` itself so Desktop conversations appear in
// Persona automatically without manual setup.

const (
	agyDesktopYieldGrace    = 5 * time.Second
	agyDesktopMissingToStop = 2 // consecutive missing probes before stopping the built-in companion
)

var (
	agyDesktopBridgePlatform   = runtime.GOOS
	agyDesktopBridgeRestartMin = time.Second
	agyDesktopBridgeRestartMax = time.Minute
	// agyDesktopBridgeFailedMax caps the wait after a companion that exited without ever saying hello on runtime.sock.
	agyDesktopBridgeFailedMax  = time.Hour
	agyDesktopBridgeProbeEvery = 15 * time.Second
	agyDesktopBridgeSteady     = 5 * time.Minute
	agyDesktopBridgeStopWait   = 3 * time.Second
	// agyDesktopBridgeStartSettle gives a reconnecting external LaunchAgent a brief window to connect on startup
	// before spawning the first built-in companion (avoiding spawn-then-yield EPIPE churn).
	agyDesktopBridgeStartSettle = 2 * time.Second

	// The restart loop's clock, replaced in tests so they need not wait.
	agyDesktopBridgeNow   = time.Now
	agyDesktopBridgeAfter = time.After
)

var agyDesktopInstanceSeq atomic.Uint64

type agyDesktopBridge struct {
	// lifecycleMu serializes setAgyDesktopBridge start/stop transitions across unlocked waits (<-done);
	// always acquired before mu.
	lifecycleMu sync.Mutex
	mu          sync.Mutex
	cancel      context.CancelFunc
	done        chan struct{}
	instance    string
	pid         int
	hello       companionHello
	wakeCh      chan struct{}
	yieldGrace  time.Duration
	takeover    sync.Mutex
}

// agyDesktopHub describes a live local Antigravity Desktop hub discovered from
// ~/.gemini/antigravity/daemon/hub_<port>.json (without retaining csrfToken).
type agyDesktopHub struct {
	Dir      string
	PID      int
	HTTPPort int
}

func (rh *RuntimeHost) builtinAgyDesktopInstance() string {
	rh.agyDesktop().mu.Lock()
	defer rh.agyDesktop().mu.Unlock()
	return rh.agyDesktop().instance
}

func (rh *RuntimeHost) builtinAgyDesktopPID() int {
	rh.agyDesktop().mu.Lock()
	defer rh.agyDesktop().mu.Unlock()
	return rh.agyDesktop().pid
}

// noteAgyDesktopHello records that the built-in desktop companion's current instance reached runtime.sock,
// so its exit is not mistaken for one that never started up.
func (rh *RuntimeHost) noteAgyDesktopHello(instance string) {
	rh.agyDesktop().mu.Lock()
	if rh.agyDesktop().instance == instance {
		rh.agyDesktop().hello.receive()
	}
	rh.agyDesktop().mu.Unlock()
}

func (rh *RuntimeHost) wakeAgyDesktopBridge() {
	rh.agyDesktop().mu.Lock()
	wake := rh.agyDesktop().wakeCh
	rh.agyDesktop().mu.Unlock()
	if wake == nil {
		return
	}
	select {
	case wake <- struct{}{}:
	default:
	}
}

func (rh *RuntimeHost) setAgyDesktopBridge(on bool) {
	b := rh.agyDesktop()
	b.lifecycleMu.Lock()
	defer b.lifecycleMu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	if on && agyDesktopBridgePlatform != "darwin" {
		return
	}
	if on == (b.cancel != nil) {
		return
	}
	if !on {
		b.cancel()
		b.cancel = nil
		b.wakeCh = nil
		done := b.done
		b.mu.Unlock()
		<-done
		b.mu.Lock()
		return
	}
	ctx, cancel := rh.bridgeContext()
	done := make(chan struct{})
	wakeCh := make(chan struct{}, 1)
	b.cancel, b.done = cancel, done
	b.wakeCh = wakeCh
	go rh.agyDesktopBridgeLoop(ctx, done, wakeCh)
}

func agyDesktopDataDirs() []string {
	return panebind.DesktopDataDirs(os.Getenv("ANTIGRAVITY_APP_DATA_DIR"), userHome())
}

// agyDesktopHubAlive verifies that the PID recorded in hub_<port>.json is a live process owned by the current user
// and that 127.0.0.1:<port> is accepting TCP connections. Swapped in unit tests when needed.
var agyDesktopHubAlive = func(pid, port int) bool {
	if !osproc.AliveMine(pid) {
		return false
	}
	c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 250*time.Millisecond)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

// findAgyDesktopHub reports whether Antigravity Desktop has a live local hub on macOS.
var findAgyDesktopHub = func() (agyDesktopHub, bool) {
	if agyDesktopBridgePlatform != "darwin" {
		return agyDesktopHub{}, false
	}
	for _, dir := range agyDesktopDataDirs() {
		if hub, ok := readLiveAgyDesktopHub(dir); ok {
			return hub, true
		}
	}
	return agyDesktopHub{}, false
}

func readAgyDesktopHubFile(path string, linfo os.FileInfo) ([]byte, bool) {
	return panebind.ReadHubFileBytes(path, linfo, os.SameFile, agyDesktopFileOwnedByCurrentUser)
}

// readLiveAgyDesktopHub reads <dir>/daemon/hub_<port>.json using the same ownership, permission, size, and filename
// invariants as the desktop companion, selecting the newest live descriptor, then the highest HTTP port for equal mtimes.
func readLiveAgyDesktopHub(dir string) (agyDesktopHub, bool) {
	h, ok := panebind.ReadLiveDesktopHub(dir, agyDesktopFileOwnedByCurrentUser, agyDesktopHubAlive)
	return agyDesktopHub{Dir: h.Dir, PID: h.PID, HTTPPort: h.HTTPPort}, ok
}

var agyDesktopBridgeCommand = func(ctx context.Context, rh *RuntimeHost, hub agyDesktopHub, instance string) (*exec.Cmd, error) {
	pkg, err := runtimepkg.Load(agyPackage)
	if err != nil {
		return nil, err
	}
	if pkg == nil {
		return nil, errors.New("this personad carries no Antigravity runtime package (built without go generate ./internal/runtimepkg)")
	}
	dir, err := writePackageWithReservation(filepath.Join(rh.dataDir, "runtime-packages", agyPackage+"-builtin"), pkg, true)
	if err != nil {
		return nil, fmt.Errorf("write Antigravity runtime: %w", err)
	}
	js, err := findAgyJSRuntime(ctx)
	if err != nil {
		return nil, err
	}
	args := []string{
		filepath.Join(dir, "antigravity", "desktop.mjs"),
		"--socket", rh.dialPath(),
		"--desktop-dir", hub.Dir,
		"--parent-stdin",
	}
	if instance != "" {
		args = append(args, "--instance", instance)
	}
	cmd := exec.Command(js.Path, args...)
	cmd.Env = withOpGuardEnv(js.env(setEnvVar(slices.Clone(os.Environ()), "PERSONA_RUNTIME_SOCKET", rh.dialPath())), rh.dataDir)
	cmd.Dir = dir
	return cmd, nil
}

// isAgyDesktopRuntimeHello reports whether hello is an Antigravity Desktop companion runtime.
func isAgyDesktopRuntimeHello(hello runtimeHello) bool {
	return hello.Runtime == agyDesktopRuntimeID || hello.Agent == agyDesktopRuntimeID
}

func (h *runtimeConn) isAgyDesktopRuntime() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.daemon == "" && isAgyDesktopRuntimeHello(h.hello)
}

func (rh *RuntimeHost) agyDesktopConnected() bool {
	_, external := rh.agyDesktopPeers("")
	return external || rh.reservedID(agyDesktopRuntimeID)
}

func (rh *RuntimeHost) agyDesktopStarting() bool {
	if rh == nil {
		return false
	}
	b := rh.agyDesktop()
	b.mu.Lock()
	inst, gotHello, active := b.instance, b.hello.received, b.cancel != nil
	b.mu.Unlock()
	if inst != "" && !gotHello {
		return true
	}
	if active && !rh.agyDesktopConnected() {
		_, ok := findAgyDesktopHub()
		return ok
	}
	return false
}

func (rh *RuntimeHost) waitAgyDesktopStartSettle(ctx context.Context, wake <-chan struct{}) bool {
	d := agyDesktopBridgeStartSettle
	if d <= 0 {
		return true
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	for !rh.agyDesktopConnected() {
		select {
		case <-ctx.Done():
			return false
		case <-wake:
		case <-timer.C:
			return !rh.agyDesktopConnected()
		}
	}
	return false
}

func (rh *RuntimeHost) agyDesktopBridgeLoop(ctx context.Context, done chan struct{}, wake <-chan struct{}) {
	defer close(done)
	wait := agyDesktopBridgeRestartMin
	loggedMissingJS := false
	settled := agyDesktopBridgeStartSettle <= 0
	for ctx.Err() == nil {
		hub, ok := findAgyDesktopHub()
		if !ok || rh.agyDesktopConnected() {
			wait = agyDesktopBridgeRestartMin
			settled = true
			select {
			case <-ctx.Done():
				return
			case <-wake:
			case <-time.After(agyDesktopBridgeProbeEvery):
			}
			continue
		}
		if !settled {
			settled = true
			if !rh.waitAgyDesktopStartSettle(ctx, wake) {
				continue
			}
			hub, ok = findAgyDesktopHub()
			if !ok || rh.agyDesktopConnected() {
				continue
			}
		}
		started := agyDesktopBridgeNow()
		run, err := rh.runAgyDesktopBridge(ctx, hub, wake)
		if ctx.Err() != nil {
			return
		}
		if run.connected {
			loggedMissingJS = false
		}
		if run.yielded || run.offline || run.restarted {
			wait = agyDesktopBridgeRestartMin
			continue
		}
		ran := agyDesktopBridgeNow().Sub(started)
		limit := agyDesktopBridgeRestartMax
		if run.exit != "" && !run.connected {
			limit = agyDesktopBridgeFailedMax
			rh.logger.Printf("antigravity-desktop runtime: companion exited (%s) after %s without connecting to %s (again in %s)",
				run.exit, ran.Round(time.Millisecond), rh.path, wait)
		} else {
			if ran > agyDesktopBridgeSteady {
				wait = agyDesktopBridgeRestartMin
			}
			wait = min(wait, limit)
			if err != nil {
				if strings.Contains(err.Error(), "Node.js") {
					if !loggedMissingJS {
						loggedMissingJS = true
						rh.logger.Printf("antigravity-desktop runtime: %v", err)
					}
				} else {
					rh.logger.Printf("antigravity-desktop runtime: %v (again in %s)", err, wait)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-agyDesktopBridgeAfter(wait):
		}
		wait = min(wait*2, limit)
	}
}

// agyDesktopRun describes how one run of the built-in Antigravity Desktop companion ended.
type agyDesktopRun struct {
	yielded   bool   // stopped for an external antigravity-desktop runtime
	offline   bool   // stopped because Antigravity Desktop exited
	restarted bool   // stopped so a fresh companion reconnects after Antigravity Desktop restarted
	connected bool   // said hello on runtime.sock at some point
	exit      string // the process's exit status, set once it ran and exited by itself
}

func evictRuntimeConn(conn *runtimeConn, reason string) {
	if conn == nil {
		return
	}
	conn.mu.Lock()
	drop := conn.drop
	conn.mu.Unlock()
	if conn.peer != nil {
		conn.peer.Close(errors.New(reason))
	}
	if drop != nil {
		drop()
	}
}

func (rh *RuntimeHost) runAgyDesktopBridge(ctx context.Context, hub agyDesktopHub, wake <-chan struct{}) (agyDesktopRun, error) {
	instance := fmt.Sprintf("builtin-agydesktop-%d-%d-%s", os.Getpid(), agyDesktopInstanceSeq.Add(1), randHex(8))
	rh.agyDesktop().mu.Lock()
	rh.agyDesktop().instance = instance
	rh.agyDesktop().pid = 0
	rh.agyDesktop().hello = companionHello{}
	rh.agyDesktop().mu.Unlock()
	defer func() {
		rh.agyDesktop().mu.Lock()
		if rh.agyDesktop().instance == instance {
			rh.agyDesktop().instance = ""
			rh.agyDesktop().pid = 0
			rh.agyDesktop().hello = companionHello{}
		}
		rh.agyDesktop().mu.Unlock()
	}()
	connected := func() bool {
		rh.agyDesktop().mu.Lock()
		defer rh.agyDesktop().mu.Unlock()
		return rh.agyDesktop().instance == instance && rh.agyDesktop().hello.received
	}

	cmd, err := agyDesktopBridgeCommand(ctx, rh, hub, instance)
	if err != nil {
		return agyDesktopRun{}, err
	}
	cmd.SysProcAttr = osproc.GroupAttr()
	out, err := cmd.StdoutPipe()
	if err != nil {
		return agyDesktopRun{}, err
	}
	cmd.Stderr = cmd.Stdout
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return agyDesktopRun{}, err
	}
	defer stdin.Close()
	if err := cmd.Start(); err != nil {
		return agyDesktopRun{}, fmt.Errorf("start: %w", err)
	}
	rh.agyDesktop().mu.Lock()
	if rh.agyDesktop().instance == instance {
		rh.agyDesktop().pid = cmd.Process.Pid
	}
	stopHelloWait := rh.agyDesktop().hello.watch(ctx, rh, nil)
	rh.agyDesktop().mu.Unlock()
	defer stopHelloWait()
	rh.logger.Printf("antigravity-desktop runtime: running (pid %d)", cmd.Process.Pid)
	logged := make(chan struct{})
	go func() {
		defer close(logged)
		logLines(out, func(line string) {
			rh.logger.Printf("antigravity-desktop runtime: %s", line)
		})
	}()
	exited := make(chan error, 1)
	go func() {
		<-logged
		err := cmd.Wait()
		stopHelloWait()
		exited <- err
	}()
	stopChild := func() {
		stopHelloWait()
		_ = osproc.StopGroup(cmd.Process.Pid, false)
		select {
		case <-exited:
		case <-time.After(agyDesktopBridgeStopWait):
			_ = osproc.StopGroup(cmd.Process.Pid, true)
			<-exited
		}
	}
	probe := time.NewTicker(agyDesktopBridgeProbeEvery)
	defer probe.Stop()
	missing := 0
	for {
		if builtin, external := rh.agyDesktopPeers(instance); external {
			rh.logger.Printf("antigravity-desktop runtime: yielding to external antigravity-desktop runtime")
			stopChild()
			evictRuntimeConn(builtin, "antigravity-desktop runtime yielded to external runtime")
			return agyDesktopRun{yielded: true, connected: connected()}, nil
		}
		select {
		case err := <-exited:
			builtin, _ := rh.agyDesktopPeers(instance)
			evictRuntimeConn(builtin, "antigravity-desktop runtime exited")
			status := "exited"
			if cmd.ProcessState != nil {
				status = cmd.ProcessState.String()
			} else if err != nil {
				status = err.Error()
			}
			return agyDesktopRun{connected: connected(), exit: status}, err
		case <-wake:
		case <-probe.C:
			cur, ok := findAgyDesktopHub()
			if !ok {
				missing++
				if missing >= agyDesktopMissingToStop {
					builtin, _ := rh.agyDesktopPeers(instance)
					rh.logger.Printf("antigravity-desktop runtime: Antigravity Desktop exited; stopping companion")
					stopChild()
					evictRuntimeConn(builtin, "Antigravity Desktop exited")
					return agyDesktopRun{offline: true, connected: connected()}, nil
				}
				continue
			}
			missing = 0
			if cur != hub {
				builtin, _ := rh.agyDesktopPeers(instance)
				if builtin != nil {
					builtin.peer.SuspendCalls()
					if builtin.peer.Pending() > 0 {
						builtin.peer.ResumeCalls()
						continue
					}
				}
				rh.logger.Printf("antigravity-desktop runtime: Antigravity Desktop restarted; restarting companion")
				stopChild()
				evictRuntimeConn(builtin, "Antigravity Desktop restarted")
				return agyDesktopRun{restarted: true, connected: connected()}, nil
			}
		case <-ctx.Done():
			builtin, _ := rh.agyDesktopPeers(instance)
			stopChild()
			evictRuntimeConn(builtin, "antigravity-desktop runtime stopped")
			return agyDesktopRun{connected: connected()}, ctx.Err()
		}
	}
}

func (rh *RuntimeHost) agyDesktopPeers(instance string) (builtin *runtimeConn, external bool) {
	if rh.reg == nil {
		return nil, false
	}
	rh.reg.mu.Lock()
	defer rh.reg.mu.Unlock()
	for _, conn := range rh.reg.conns {
		if conn.peer != nil {
			select {
			case <-conn.peer.Done():
				continue
			default:
			}
		}
		conn.mu.Lock()
		ready, hello, isDaemon := conn.ready, conn.hello, conn.daemon != ""
		conn.mu.Unlock()
		if !ready {
			continue
		}
		if isDaemon {
			if hello.Runtime == agyDesktopRuntimeID {
				external = true
			}
			continue
		}
		if !isAgyDesktopRuntimeHello(hello) {
			continue
		}
		if hello.Runtime == agyDesktopRuntimeID && instance != "" && hello.Instance == instance {
			if builtin == nil || conn.serial > builtin.serial {
				builtin = conn
			}
		} else {
			external = true
		}
	}
	return builtin, external
}
