package node

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	light "github.com/nwverse/persona/server/internal/agentexec/light"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/runtimepkg"
)

// The Kiro CLI companion runtime (integrations/kiro/README.md). When the machine has `kiro-cli` installed and no
// external Kiro companion is connected on runtime.sock, a production RuntimeHost writes out the embedded
// persona-kiro-runtime package and supervises `kiro/companion.mjs` itself, the way it runs opencode's
// (opencodebridge.go). The node hands the companion its runtime endpoint (the named pipe on Windows), so no
// --socket argument is needed by hand. An external companion takes over: the built-in one drains and yields, and
// comes back once the external one disconnects.

const (
	kiroPackage    = "persona-kiro-runtime"
	kiroRuntimeID  = "kiro"
	kiroYieldGrace = 5 * time.Second
)

var (
	kiroBridgeRestartMin = time.Second
	kiroBridgeRestartMax = time.Minute
	// kiroBridgeFailedMax caps the wait after a companion that exited without ever saying hello on runtime.sock: such
	// an exit repeats until something on the machine changes (the opencode case, #12848).
	kiroBridgeFailedMax  = time.Hour
	kiroBridgeProbeEvery = 30 * time.Second
	kiroBridgeSteady     = 5 * time.Minute
	kiroBridgeStopWait   = 3 * time.Second

	// The restart loop's clock, replaced in tests so they need not wait.
	kiroBridgeNow   = time.Now
	kiroBridgeAfter = time.After
)

var kiroInstanceSeq atomic.Uint64

type kiroBridge struct {
	// lifecycleMu serializes setKiroBridge start/stop transitions across unlocked waits (<-done); always acquired
	// before mu.
	lifecycleMu sync.Mutex
	mu          sync.Mutex
	cancel      context.CancelFunc
	done        chan struct{}
	instance    string
	hello       companionHello
	wakeCh      chan struct{}
	yieldGrace  time.Duration
	takeover    sync.Mutex
}

func (rh *RuntimeHost) builtinKiroInstance() string {
	rh.kiro().mu.Lock()
	defer rh.kiro().mu.Unlock()
	return rh.kiro().instance
}

// noteKiroHello records that the built-in companion's current instance reached runtime.sock, so its exit is not
// mistaken for one that never started up.
func (rh *RuntimeHost) noteKiroHello(instance string) {
	if instance == "" {
		return
	}
	rh.kiro().mu.Lock()
	if rh.kiro().instance == instance {
		rh.kiro().hello.receive()
	}
	rh.kiro().mu.Unlock()
}

func (rh *RuntimeHost) wakeKiroBridge() {
	rh.kiro().mu.Lock()
	wake := rh.kiro().wakeCh
	rh.kiro().mu.Unlock()
	select {
	case wake <- struct{}{}:
	default:
	}
}

func (rh *RuntimeHost) setKiroBridge(on bool) {
	b := rh.kiro()
	b.lifecycleMu.Lock()
	defer b.lifecycleMu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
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
	b.cancel, b.done, b.wakeCh = cancel, done, wakeCh
	go rh.kiroBridgeLoop(ctx, done, wakeCh)
}

// kiroBridgeDisabled: PERSONA_BUILTIN_KIRO=0 keeps the node from starting the companion on this machine.
func kiroBridgeDisabled() bool { return light.BridgeDisabled("PERSONA_BUILTIN_KIRO") }

// findKiroExecutable finds an installed `kiro-cli` without spawning a login shell. It is a var so tests can point it
// at a fixture; the search itself lives in agentexec/light/discovery.go.
var findKiroExecutable = func() string {
	return light.FindKiroExecutable(agentSystemDirs, userHome())
}

var kiroBridgeCommand = func(ctx context.Context, rh *RuntimeHost, kiroBin, instance string) (*exec.Cmd, error) {
	pkg, err := runtimepkg.Load(kiroPackage)
	if err != nil {
		return nil, err
	}
	if pkg == nil {
		return nil, errors.New("this personad carries no Kiro runtime package (built without go generate ./internal/runtimepkg)")
	}
	dir, err := writePackage(filepath.Join(rh.dataDir, "runtime-packages", kiroPackage), pkg)
	if err != nil {
		return nil, fmt.Errorf("write kiro runtime: %w", err)
	}
	js, err := findAgyJSRuntime(ctx)
	if err != nil {
		return nil, err
	}
	args := kiroBridgeArgs(dir, rh.dialPath(), kiroBin, instance)
	cmd := exec.Command(js.Path, args...)
	cmd.Env = withOpGuardEnv(js.env(append(os.Environ(), "PERSONA_RUNTIME_SOCKET="+rh.dialPath())), rh.dataDir)
	cmd.Dir = dir
	return cmd, nil
}

func kiroBridgeArgs(dir, socket, kiroBin, instance string) []string {
	args := []string{filepath.Join(dir, "kiro", "companion.mjs"),
		"--socket", socket, "--kiro-bin", kiroBin, "--parent-stdin"}
	if instance != "" {
		args = append(args, "--instance", instance)
	}
	// The companion attaches `<this program> mcp` to its chats for Persona's tools, and is told which program that is:
	// a Persona Link install calls it persona-node, which a lookup for personad does not find (#14582, #35857).
	if bin := ownProgram(); bin != "" {
		args = append(args, "--personad-bin", bin)
	}
	return args
}

func isKiroRuntimeHello(hello runtimeHello) bool { return hello.Runtime == kiroRuntimeID }

func (h *runtimeConn) isKiroRuntime() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.daemon == "" && isKiroRuntimeHello(h.hello)
}

func (rh *RuntimeHost) kiroConnected() bool {
	_, external := rh.kiroPeers("")
	return external
}

func (rh *RuntimeHost) kiroBridgeLoop(ctx context.Context, done chan struct{}, wake <-chan struct{}) {
	defer close(done)
	wait := kiroBridgeRestartMin
	loggedMissingJS := false
	idle := func() bool {
		select {
		case <-ctx.Done():
			return false
		case <-wake:
		case <-time.After(kiroBridgeProbeEvery):
		}
		return true
	}
	for ctx.Err() == nil {
		if kiroBridgeDisabled() {
			if !idle() {
				return
			}
			continue
		}
		kiroBin := findKiroExecutable()
		if kiroBin == "" || rh.kiroConnected() {
			if !idle() {
				return
			}
			continue
		}
		started := kiroBridgeNow()
		run, err := rh.runKiroBridge(ctx, kiroBin, wake)
		if ctx.Err() != nil {
			return
		}
		if run.yielded {
			wait = kiroBridgeRestartMin
			continue
		}
		ran := kiroBridgeNow().Sub(started)
		limit := kiroBridgeRestartMax
		if run.exit != "" && !run.connected {
			limit = kiroBridgeFailedMax
			rh.logger.Printf("kiro runtime: companion exited (%s) after %s without connecting to %s (again in %s)",
				run.exit, ran.Round(time.Millisecond), rh.path, wait)
		} else {
			if ran > kiroBridgeSteady {
				wait = kiroBridgeRestartMin
			}
			wait = min(wait, limit)
			if err != nil {
				if strings.Contains(err.Error(), "Node.js") {
					if !loggedMissingJS {
						loggedMissingJS = true
						rh.logger.Printf("kiro runtime: %v", err)
					}
				} else {
					rh.logger.Printf("kiro runtime: %v (again in %s)", err, wait)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-kiroBridgeAfter(wait):
		}
		wait = min(wait*2, limit)
	}
}

// kiroRun is how one run of the built-in companion ended.
type kiroRun struct {
	yielded   bool   // stopped for an external Kiro companion
	connected bool   // said hello on runtime.sock at some point
	exit      string // the process's exit status, set once it ran and exited by itself
}

func (rh *RuntimeHost) runKiroBridge(ctx context.Context, kiroBin string, wake <-chan struct{}) (kiroRun, error) {
	instance := fmt.Sprintf("builtin-kiro-%d-%d", os.Getpid(), kiroInstanceSeq.Add(1))
	rh.kiro().mu.Lock()
	rh.kiro().instance = instance
	rh.kiro().hello = companionHello{}
	rh.kiro().mu.Unlock()
	defer func() {
		rh.kiro().mu.Lock()
		if rh.kiro().instance == instance {
			rh.kiro().instance = ""
			rh.kiro().hello = companionHello{}
		}
		rh.kiro().mu.Unlock()
	}()
	connected := func() bool {
		rh.kiro().mu.Lock()
		defer rh.kiro().mu.Unlock()
		return rh.kiro().instance == instance && rh.kiro().hello.received
	}

	cmd, err := kiroBridgeCommand(ctx, rh, kiroBin, instance)
	if err != nil {
		return kiroRun{}, err
	}
	cmd.SysProcAttr = osproc.GroupAttr()
	out, err := cmd.StdoutPipe()
	if err != nil {
		return kiroRun{}, err
	}
	cmd.Stderr = cmd.Stdout
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return kiroRun{}, err
	}
	defer stdin.Close()
	if err := cmd.Start(); err != nil {
		return kiroRun{}, fmt.Errorf("start: %w", err)
	}
	rh.kiro().mu.Lock()
	stopHelloWait := rh.kiro().hello.watch(ctx, rh, nil)
	rh.kiro().mu.Unlock()
	defer stopHelloWait()
	rh.logger.Printf("kiro runtime: running (pid %d, kiro-cli %s)", cmd.Process.Pid, kiroBin)
	logged := make(chan struct{})
	go func() {
		defer close(logged)
		logLines(out, func(line string) { rh.logger.Printf("kiro runtime: %s", line) })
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
		case <-time.After(kiroBridgeStopWait):
			_ = osproc.StopGroup(cmd.Process.Pid, true)
			<-exited
		}
	}
	for {
		if builtin, external := rh.kiroPeers(instance); external {
			rh.logger.Printf("kiro runtime: yielding to external Kiro companion")
			stopChild()
			if builtin != nil {
				builtin.mu.Lock()
				drop := builtin.drop
				builtin.mu.Unlock()
				builtin.peer.Close(errors.New("kiro runtime yielded to external runtime"))
				if drop != nil {
					drop()
				}
			}
			return kiroRun{yielded: true, connected: connected()}, nil
		}
		select {
		case err := <-exited:
			status := "exited"
			if cmd.ProcessState != nil {
				status = cmd.ProcessState.String()
			} else if err != nil {
				status = err.Error()
			}
			return kiroRun{connected: connected(), exit: status}, err
		case <-wake:
		case <-ctx.Done():
			stopChild()
			return kiroRun{connected: connected()}, ctx.Err()
		}
	}
}

// kiroPeers is the built-in companion's connection (the newest with instance) and whether any other Kiro runtime is
// connected.
func (rh *RuntimeHost) kiroPeers(instance string) (builtin *runtimeConn, external bool) {
	if rh.reg == nil {
		return nil, false
	}
	rh.reg.mu.Lock()
	defer rh.reg.mu.Unlock()
	for _, conn := range rh.reg.conns {
		select {
		case <-conn.peer.Done():
			continue
		default:
		}
		conn.mu.Lock()
		ready, hello, isDaemon := conn.ready, conn.hello, conn.daemon != ""
		conn.mu.Unlock()
		if !ready || isDaemon || !isKiroRuntimeHello(hello) {
			continue
		}
		if instance != "" && hello.Instance == instance {
			if builtin == nil || conn.serial > builtin.serial {
				builtin = conn
			}
		} else {
			external = true
		}
	}
	return builtin, external
}
