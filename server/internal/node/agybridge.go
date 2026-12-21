package node

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/runtimepkg"
)

// The Antigravity (agy) companion runtime (docs/integrations/runtimes.md "Antigravity CLI"). When the machine has
// Antigravity CLI (`agy`) installed and no external `agy` runtime is connected on runtime.sock, a production RuntimeHost
// writes out the embedded persona-antigravity-runtime package and supervises `antigravity/companion.mjs` itself so the
// Persona assistant and Agents work out of the box without a manual launchd/systemd setup.

const (
	agyPackage    = "persona-antigravity-runtime"
	agyRuntimeID  = "agy"
	agyYieldGrace = 5 * time.Second
)

var (
	agyBridgeRestartMin = time.Second
	agyBridgeRestartMax = time.Minute
	agyBridgeProbeEvery = 30 * time.Second
	agyBridgeSteady     = 5 * time.Minute
	agyBridgeStopWait   = 3 * time.Second
	agyBridgeDrainMax   = 2 * time.Minute
)

var agyInstanceSeq atomic.Uint64

type agyBridge struct {
	// lifecycleMu serializes setAgyBridge start/stop transitions across unlocked waits (<-done,
	// expectAgyCompanion, companion stop); always acquired before mu.
	lifecycleMu sync.Mutex
	mu          sync.Mutex
	cancel      context.CancelFunc
	done        chan struct{}
	instance    string
	pid         int
	bin         string
	hello       companionHello
	wakeCh      chan struct{}
	yieldGrace  time.Duration
	takeover    sync.Mutex
	// expected is the runner of the companion the generation this node takes over lists (expectAgyCompanion), until
	// the bridge took it over or the take over ended without it; adopted hands the bridge that companion
	// (restoreAgyCompanion). Both only while the bridge runs.
	expected string
	adopted  chan *agyCompanion
	// lastErr is the bridge loop's latest startup/supervision failure (e.g. the embedded Antigravity runtime package
	// was not built with go generate). It is guarded by mu and surfaced on a bounded start refusal so the dispatching
	// task shows the real reason instead of hanging (#24107). Cleared once a companion is connected.
	lastErr string
}

// setLastError records the bridge's latest failure; a nil error clears it.
func (b *agyBridge) setLastError(err error) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if err != nil {
		b.lastErr = err.Error()
	} else {
		b.lastErr = ""
	}
}

// lastError returns the bridge's latest recorded failure reason.
func (b *agyBridge) lastError() string {
	if b == nil {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.lastErr
}

// agyChannelSpec carries per-session / per-probe channel routing and credentials to the Antigravity companion over
// the local runtime socket so each (channel_id, auth_mode, channel_rev) runs in its own isolated ACP process pool.
// Credentials stay in memory and are never placed in companion process env, arguments, files, or logs.
type agyChannelSpec = panebind.ChannelSpec

// agyChannelFor resolves the isolated channel pool spec for an Antigravity launcher on demand. Native `agy` (or a
// managed agy launcher without API-key provider settings) returns nil so the companion routes it to the native OAuth pool.
func (n *Node) agyChannelFor(ctx context.Context, launcher string) (*agyChannelSpec, error) {
	if n != nil && strings.HasPrefix(launcher, agyProfilePrefix) {
		id := strings.TrimPrefix(launcher, agyProfilePrefix)
		env, err := enabledAgyProfileEnv(n.home, id)
		if err != nil {
			return nil, err
		}
		identity, signedIn, err := readAgyProfileSignIn(n.home, id)
		if err != nil {
			return nil, err
		}
		if !signedIn {
			return nil, errors.New("agy-profile: sign in before starting a conversation")
		}
		return buildAgyChannelSpec(launcher, agyChannelEnvHash(env)+":"+agyProfileBinding(identity, signedIn), env), nil
	}
	if n == nil || launcher == "" || shellLauncherNames()[launcher] {
		return nil, nil
	}
	cat, ok := n.managedCatalog(launcher)
	if !ok || cat.AgentType() != agyAgent {
		return nil, nil
	}
	if err := n.ensureManaged(ctx, launcher); err != nil {
		return nil, err
	}
	l, ok := n.managedLauncher(launcher)
	if !ok || l.AgentType() != agyAgent {
		return nil, nil
	}
	rawEnv := managedEnv(l)
	if len(rawEnv) == 0 && l.APIKey == "" {
		return nil, nil
	}
	envMap := make(map[string]string, len(rawEnv)+1)
	for _, kv := range rawEnv {
		if k, v, ok := strings.Cut(kv, "="); ok && k != "" {
			envMap[k] = v
		}
	}
	return buildAgyChannelSpec(l.Name, l.Rev, envMap), nil
}

// agyChannelForRuntime keeps shell account settings on the local companion selected for Assistant.
func (n *Node) agyChannelForRuntime(ctx context.Context, h *runtimeConn, launcher string) (*agyChannelSpec, error) {
	if strings.HasPrefix(launcher, agyProfilePrefix) {
		if h != nil && !n.isBuiltinAgyRuntime(h) && !h.localAgyRuntime() {
			return nil, errors.New("agy-profile: a local Antigravity companion is required")
		}
		return n.agyChannelFor(ctx, launcher)
	}
	if env, ok := discoveredAgyWrapperEnv(launcher); ok {
		if h == nil || h != n.runtimes.discoveredAgyAssistant() {
			return nil, nil
		}
		return buildAgyChannelSpec(launcher, "", env), nil
	}
	return n.agyChannelFor(ctx, launcher)
}

func buildAgyChannelSpec(id, rev string, envMap map[string]string) *agyChannelSpec {
	return panebind.NewChannelSpec(id, rev, envMap)
}

func agyChannelEnvHash(env map[string]string) string { return panebind.ChannelEnvHash(env) }
func (rh *RuntimeHost) builtinAgyInstance() string {
	rh.agy().mu.Lock()
	defer rh.agy().mu.Unlock()
	return rh.agy().instance
}

func (rh *RuntimeHost) noteAgyHello(instance string) {
	rh.agy().mu.Lock()
	defer rh.agy().mu.Unlock()
	if rh.agy().instance == instance {
		rh.agy().hello.receive()
	}
}

func (rh *RuntimeHost) builtinAgyPID() int {
	rh.agy().mu.Lock()
	defer rh.agy().mu.Unlock()
	return rh.agy().pid
}

func (rh *RuntimeHost) builtinAgyExecutable() string {
	rh.agy().mu.Lock()
	bin := rh.agy().bin
	rh.agy().mu.Unlock()
	if bin != "" {
		return bin
	}
	return findAgyExecutable()
}

func (rh *RuntimeHost) wakeAgyBridge() {
	rh.agy().mu.Lock()
	wake := rh.agy().wakeCh
	rh.agy().mu.Unlock()
	select {
	case wake <- struct{}{}:
	default:
	}
}

// EnableAutoCompanions turns on automatic supervision of built-in companions (Antigravity `agy`, `opencode`, Kiro CLI, and
// Antigravity Desktop on macOS) once Listen runs. Production nodes (`personad node --attach` and `personad node --stdio`)
// enable this; unit test fixtures leave it off so the host machine's installed CLIs and desktop apps never join
// synthetic runtime tests.
func (rh *RuntimeHost) EnableAutoCompanions() {
	rh.autoCompanions = true
}

func (rh *RuntimeHost) setAgyBridge(on bool) {
	b := rh.agy()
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
		// A companion taken over after the bridge stopped looking: handed on at a hot exit, released otherwise.
		select {
		case c := <-b.adopted:
			if armed, _, _ := runnerHandoverArmed(); armed {
				c.supervise(rh.dataDir, rh.dialPath())
			} else {
				b.mu.Unlock()
				c.stop(rh.dataDir)
				b.mu.Lock()
			}
		default:
		}
		b.adopted, b.expected = nil, ""
		return
	}
	ctx, cancel := rh.bridgeContext()
	done := make(chan struct{})
	wakeCh := make(chan struct{}, 1)
	b.cancel, b.done = cancel, done
	b.wakeCh = wakeCh
	b.adopted = make(chan *agyCompanion, 1)
	b.mu.Unlock()
	rh.expectAgyCompanion()
	b.mu.Lock()
	go rh.agyBridgeLoop(ctx, done, wakeCh)
}

// findAgyExecutable finds an installed `agy` CLI binary without spawning a login shell.
var findAgyExecutable = func() string {
	bin := "agy"
	if runtime.GOOS == "windows" {
		bin = "agy.exe"
	}
	if p, err := exec.LookPath(bin); err == nil {
		return p
	}
	home := userHome()
	candidates := []string{filepath.Join(home, ".local", "bin", bin)}
	for _, dir := range agentSystemDirs {
		candidates = append(candidates, filepath.Join(dir, bin))
	}
	candidates = append(candidates, filepath.Join(home, ".volta", "bin", bin))
	nvmDirs, _ := filepath.Glob(filepath.Join(home, ".nvm", "versions", "node", "*", "bin", bin))
	sort.Sort(sort.Reverse(sort.StringSlice(nvmDirs)))
	candidates = append(candidates, nvmDirs...)
	for _, p := range candidates {
		if st, err := os.Stat(p); err == nil && !st.IsDir() && (st.Mode().Perm()&0o111 != 0 || runtime.GOOS == "windows") {
			return p
		}
	}
	return ""
}

func agyJSVersion(ctx context.Context, js jsRuntime) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, js.Path, "-e", "import('node:sqlite').then(()=>process.stdout.write(process.versions.node),()=>process.exit(1))")
	cmd.Env = js.env(os.Environ())
	out, err := cmd.Output()
	if err != nil {
		return "", errors.New("Node.js 22.5+ with node:sqlite required")
	}
	v := strings.TrimSpace(string(out))
	if v == "" {
		return "", errors.New("no version")
	}
	return v, nil
}

func findAgyJSRuntime(ctx context.Context) (jsRuntime, error) {
	var cands []jsRuntime
	if p := strings.TrimSpace(os.Getenv("PERSONA_NODEJS")); p != "" {
		cands = append(cands, jsRuntime{Path: p, Electron: !isNodeBinary(p), From: "PERSONA_NODEJS"})
	}
	if p, err := exec.LookPath("node"); err == nil {
		cands = append(cands, jsRuntime{Path: p, From: "PATH"})
	}
	for _, p := range commonNodePaths() {
		cands = append(cands, jsRuntime{Path: p, From: "installed"})
	}
	seen := map[string]bool{}
	var tried []string
	for _, c := range cands {
		if seen[c.Path] {
			continue
		}
		seen[c.Path] = true
		if st, err := os.Stat(c.Path); err != nil || st.IsDir() {
			continue
		}
		v, err := agyJSVersion(ctx, c)
		if err != nil {
			tried = append(tried, c.Path+": "+err.Error())
			continue
		}
		c.Version = v
		return c, nil
	}
	if len(tried) > 0 {
		return jsRuntime{}, fmt.Errorf("no usable Node.js (%s)", strings.Join(tried, "; "))
	}
	return jsRuntime{}, errors.New("no Node.js found (set PERSONA_NODEJS)")
}

var agyBridgeCommand = func(ctx context.Context, rh *RuntimeHost, agyBin, instance string) (*exec.Cmd, error) {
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
	args := []string{filepath.Join(dir, "antigravity", "companion.mjs"),
		"--socket", rh.dialPath(), "--agy-bin", agyBin, "--no-update", "--parent-stdin",
		"--native-proxy-file", filepath.Join(rh.dataDir, "agy-proxy"),
		"--companion-source", "builtin"}
	if instance != "" {
		args = append(args, "--instance", instance)
	}
	// The companion attaches `<this program> mcp` to its chats for Persona's tools, and is told which program that is:
	// a Persona Link install calls it persona-node, which a lookup for personad does not find (#14582).
	if bin := ownProgram(); bin != "" {
		args = append(args, "--personad-bin", bin)
	}
	cmd := exec.Command(js.Path, args...)
	cmd.Env = withOpGuardEnv(js.env(agyBridgeEnv(ctx, rh, os.Environ())), rh.dataDir)
	cmd.Dir = dir
	return cmd, nil
}

// agyBridgeEnv constructs the companion control-plane environment from base, applying only the runtime socket and
// OS/login-shell proxy settings. Channel credentials are never injected into the companion process environment; they
// are delivered per session/probe to isolated ACP pools over the local runtime socket.
func agyBridgeEnv(ctx context.Context, rh *RuntimeHost, base []string) []string {
	env := slices.Clone(base)
	if rh != nil {
		env = setEnvVar(env, "PERSONA_RUNTIME_SOCKET", rh.dialPath())
	}
	env = withSystemProxyEnv(ctx, env)
	return withShellProxyEnv(ctx, env)
}

func (rh *RuntimeHost) agyConnected() bool {
	if rh.reg == nil {
		return false
	}
	builtin, external := rh.agyPeers(rh.builtinAgyInstance())
	return builtin != nil || external
}

// replaceLeftAgy stops each built-in companion an earlier node process left running in its runner without handing it
// over (a node the hub starts over ssh never does: nodecmd), so the bridge supervises its own instead of yielding to
// one nobody supervises, or refusing an outdated one every 30 seconds for good (#35545). One still at work, or not
// back on runtime.sock within agyYieldGrace of began, is looked at again after the wait it returns (0: none left);
// nothing is started beside it meanwhile. A companion this process supervises, or whose node process runs, stays.
func (rh *RuntimeHost) replaceLeftAgy(ctx context.Context, began time.Time) (wait time.Duration) {
	for conv, rec := range readCompanionRecords(rh.dataDir, rh.logger.Printf) {
		state, err := decodeAgyCompanionState(rec.State)
		var pid int // the node process that launched it, from its instance (runAgyBridge)
		if _, err := fmt.Sscanf(state.Instance, "builtin-agy-%d-", &pid); err != nil {
			pid = 0
		}
		if _, ours := liveCompanions.Load(conv); ours || err != nil || pid <= 0 || pid == os.Getpid() || processAlive(pid, "") {
			continue
		}
		var again time.Duration
		if left, _ := rh.agyPeers(state.Instance); left != nil && left.agyBusy() {
			again = agyBridgeProbeEvery // at work: replaced once it is idle
		} else if left == nil {
			again = agyYieldGrace - time.Since(began) // not back yet: it may be in the middle of a turn
		}
		if again > 0 {
			if wait == 0 || again < wait {
				wait = again
			}
			continue
		}
		rctx, cancel := context.WithTimeout(ctx, reclaimRunnersWait)
		result, err := noderunner.Reclaim(rctx, rh.dataDir, conv)
		cancel()
		if err == nil {
			retireRunnerRecord(rh.dataDir, conv)
		}
		rh.logger.Printf("agy runtime: companion %s an earlier node process left: reclaim %s, err=%v", conv, result, err)
	}
	return wait
}

func (rh *RuntimeHost) agyBridgeLoop(ctx context.Context, done chan struct{}, wake <-chan struct{}) {
	defer close(done)
	wait, began := agyBridgeRestartMin, time.Now()
	loggedMissingJS := false
	for ctx.Err() == nil {
		if c, ok := rh.takeAdoptedAgy(ctx); ok {
			// The companion the node process before this one handed over: supervised as if launched here.
			yielded, err := rh.superviseAgyCompanion(ctx, c, wake)
			if ctx.Err() != nil {
				return
			}
			if err != nil && !yielded {
				rh.logger.Printf("agy runtime: the companion taken over ended: %v", err)
			}
			wait = agyBridgeRestartMin
			continue
		}
		if again := rh.replaceLeftAgy(ctx, began); again > 0 {
			select {
			case <-ctx.Done():
				return
			case <-wake:
			case <-time.After(again):
			}
			continue
		}
		agyBin := findAgyExecutable()
		if agyBin == "" || rh.agyConnected() {
			if rh.agyConnected() {
				rh.agy().setLastError(nil)
			}
			select {
			case <-ctx.Done():
				return
			case <-wake:
			case <-time.After(agyBridgeProbeEvery):
			}
			continue
		}
		started := time.Now()
		yielded, err := rh.runAgyBridge(ctx, agyBin, wake)
		if ctx.Err() != nil {
			return
		}
		if yielded {
			rh.agy().setLastError(nil)
			wait = agyBridgeRestartMin
			continue
		}
		if time.Since(started) > agyBridgeSteady {
			wait = agyBridgeRestartMin
		}
		if err != nil {
			rh.agy().setLastError(err)
			if strings.Contains(err.Error(), "Node.js") {
				if !loggedMissingJS {
					loggedMissingJS = true
					rh.logger.Printf("agy runtime: %v", err)
				}
			} else {
				rh.logger.Printf("agy runtime: %v (again in %s)", err, wait)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(wait*2, agyBridgeRestartMax)
	}
}

func (rh *RuntimeHost) runAgyBridge(ctx context.Context, agyBin string, wake <-chan struct{}) (bool, error) {
	instance := fmt.Sprintf("builtin-agy-%d-%d-%s", os.Getpid(), agyInstanceSeq.Add(1), randHex(8))
	rh.agy().mu.Lock()
	rh.agy().instance, rh.agy().pid, rh.agy().bin = instance, 0, agyBin
	rh.agy().hello = companionHello{}
	rh.agy().mu.Unlock()
	c, err := rh.launchAgyCompanion(ctx, agyBin, instance)
	if err != nil {
		rh.clearAgyCompanion(instance)
		return false, err
	}
	return rh.superviseAgyCompanion(ctx, c, wake)
}

// clearAgyCompanion forgets instance as the node's own companion once it is no longer supervised.
func (rh *RuntimeHost) clearAgyCompanion(instance string) {
	rh.agy().mu.Lock()
	defer rh.agy().mu.Unlock()
	if rh.agy().instance == instance {
		rh.agy().instance, rh.agy().pid, rh.agy().bin = "", 0, ""
		rh.agy().hello = companionHello{}
	}
}

// superviseAgyCompanion supervises the companion c, launched by this node or taken over from the node process before
// it, until it ends, is replaced, or the bridge stops. It never stops the companion for the node's sake: when the
// bridge stops because the node process ends and a hot exit handed the companion over, it keeps running in its runner
// for the next node process, and its agy turns go on. It is released (agyCompanion.stop) only to be replaced (an
// external agy runtime, a new agy, a new proxy, or a companion package this node no longer carries) or when the
// bridge stops without a successor.
func (rh *RuntimeHost) superviseAgyCompanion(ctx context.Context, c *agyCompanion, wake <-chan struct{}) (bool, error) {
	instance := c.instance
	dataDir := rh.dataDir
	rh.agy().mu.Lock()
	if rh.agy().instance != instance {
		rh.agy().hello = companionHello{}
	}
	rh.agy().instance, rh.agy().pid, rh.agy().bin, rh.agy().expected = instance, c.pid(), c.binPath(), ""
	stopHelloWait := rh.agy().hello.watch(ctx, rh, c.runner.done)
	rh.agy().mu.Unlock()
	defer rh.clearAgyCompanion(instance)
	defer stopHelloWait()
	c.supervise(dataDir, rh.dialPath())
	proxySig := agyProxySignature(ctx)
	bin := c.bin // the file the companion runs; a different one later restarts it once idle (agyChange)
	rh.logger.Printf("agy runtime: running (pid %d, agy %s)", c.pid(), bin.path)
	logged := make(chan struct{})
	go func() {
		defer close(logged)
		var wg sync.WaitGroup
		for _, out := range []io.Reader{c.runner.stdout, c.runner.stderr} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				logLines(out, func(line string) { rh.logger.Printf("agy runtime: %s", line) })
			}()
		}
		wg.Wait()
	}()
	exited := make(chan error, 1)
	go func() {
		<-c.runner.done
		stopHelloWait()
		if c.handedOff() {
			return // the next node process supervises it; nothing of it ends here
		}
		<-logged
		exited <- c.runner.wait()
	}()
	stopChild := func() {
		stopHelloWait()
		c.stop(dataDir)
	}
	probe := time.NewTicker(agyBridgeProbeEvery)
	defer probe.Stop()
	var change agyChange
	var proxyChange agyProxyChange
	// idleRestart restarts the companion once no turn is at work on it and no call waits on it: admissions are
	// suspended while it checks again, so no turn racing in is cut.
	idleRestart := func(builtin *runtimeConn) bool {
		if builtin == nil {
			return true
		}
		if builtin.agyBusy() {
			return false
		}
		builtin.peer.SuspendCalls()
		if builtin.agyBusy() {
			builtin.peer.ResumeCalls()
			return false
		}
		return true
	}
	for {
		if builtin, external := rh.agyPeers(instance); external {
			rh.logger.Printf("agy runtime: yielding to external agy runtime")
			stopChild()
			return true, nil
		} else if builtin != nil && builtin.quarantined() {
			rh.logger.Printf("agy runtime: liveness quarantined (pid %d); restarting companion", c.pid())
			stopChild()
			return false, errors.New("agy companion liveness quarantined")
		}
		select {
		case err := <-exited:
			liveCompanions.Delete(c.runner.conv)
			retireRunnerRecord(dataDir, c.runner.conv) // it ended here: nothing left for a next node to take over
			return false, err
		case <-wake:
		case <-probe.C:
			now := statAgy(findAgyExecutable())
			if change.see(bin, now) {
				builtin, _ := rh.agyPeers(instance)
				if builtin != nil && builtin.agyBusy() {
					if now.path != "" && builtin.supportsBinaryUpdate() {
						cutCtx, cutCancel := context.WithTimeout(ctx, 5*time.Second)
						err := builtin.peer.Call(cutCtx, "runtime.binary_update", map[string]any{"path": now.path}, nil)
						cutCancel()
						if err == nil {
							rh.logger.Printf("agy runtime: %s; switched companion live to new binary while active sessions finish", change.describe(bin))
							bin = now
							change = agyChange{}
							c.updateBin(now)
							rh.agy().mu.Lock()
							if rh.agy().instance == instance {
								rh.agy().bin = now.path
							}
							rh.agy().mu.Unlock()
							continue
						}
						rh.logger.Printf("agy runtime: live binary cutover failed (%v); restarting once idle", err)
					}
				}
				if !idleRestart(builtin) {
					if change.drainSince.IsZero() {
						change.drainSince = time.Now()
					}
					if agyBridgeDrainMax > 0 && time.Since(change.drainSince) >= agyBridgeDrainMax {
						rh.logger.Printf("agy runtime: %s; drain limit (%s) reached while sessions remain active; restarting", change.describe(bin), agyBridgeDrainMax)
						stopChild()
						return true, nil
					}
					change.logWait(rh.logger, bin)
					continue
				}
				rh.logger.Printf("agy runtime: %s; restarting", change.describe(bin))
				stopChild()
				return true, nil
			}
			if proxyChange.see(proxySig, agyProxySignature(ctx)) {
				builtin, _ := rh.agyPeers(instance)
				if !idleRestart(builtin) {
					continue
				}
				rh.logger.Printf("agy runtime: system proxy changed; restarting")
				stopChild()
				return true, nil
			}
			if hash := builtinAgyPackageHash(); c.pkgHash != "" && hash != "" && c.pkgHash != hash {
				// Taken over from an image that carried another companion package: it runs on until it is idle, and
				// is then replaced by this image's, without holding up the update that brought it (no drain).
				builtin, _ := rh.agyPeers(instance)
				if !idleRestart(builtin) {
					continue
				}
				rh.logger.Printf("agy runtime: companion package %.12s replaced by %.12s; restarting", c.pkgHash, hash)
				stopChild()
				return true, nil
			}
		case <-ctx.Done():
			if armed, _, _ := runnerHandoverArmed(); armed || c.handedOff() {
				// A hot exit: the keeper hands it to the next node process with the runners (handOffCompanions), and
				// it runs on in its runner meanwhile.
				rh.logger.Printf("agy runtime: left running for the next node process (pid %d)", c.pid())
			} else {
				stopChild()
			}
			return false, ctx.Err()
		}
	}
}

// agyProxySignature reads only the OS proxy environment, never channel credentials or login-shell settings.
var agyProxySignature = func(ctx context.Context) string {
	env := withSystemProxyEnv(ctx, nil)
	sort.Strings(env)
	return strings.Join(env, "\n")
}

// agyProxyChange confirms a changed signature on two consecutive probes, including removal of a proxy.
type agyProxyChange struct {
	seen    string
	pending bool
}

func (c *agyProxyChange) see(initial, now string) bool {
	if now == initial {
		*c = agyProxyChange{}
		return false
	}
	if !c.pending || c.seen != now {
		c.seen, c.pending = now, true
		return false
	}
	return true
}

// agyBinary is an agy executable as a companion started on it: its path and the file there then (nil: none could be
// read). The node resolves agy once per companion start, so one installed elsewhere later, or replaced in place by an
// update, is noticed only by comparing (#14533).
type agyBinary struct {
	path string
	info os.FileInfo
}

func statAgy(path string) agyBinary {
	b := agyBinary{path: path}
	if path != "" {
		if info, err := os.Stat(path); err == nil {
			b.info = info
		}
	}
	return b
}

// same: o is the same path to the same file, unchanged (os.SameFile, size and modification time).
func (b agyBinary) same(o agyBinary) bool {
	if b.path != o.path || (b.info == nil) != (o.info == nil) {
		return false
	}
	return b.info == nil || os.SameFile(b.info, o.info) && b.info.Size() == o.info.Size() && b.info.ModTime().Equal(o.info.ModTime())
}

// agyChange follows what the probes find in place of the companion's agy. A change counts once two probes in a row
// see the same one, so an installer caught between removing the old file and writing the new one restarts nothing.
type agyChange struct {
	seen       *agyBinary
	logged     bool
	drainSince time.Time
}

// see records what a probe found, now, against the companion's own bin; true once the same change was seen twice.
func (c *agyChange) see(bin, now agyBinary) bool {
	if now.same(bin) {
		c.seen, c.logged, c.drainSince = nil, false, time.Time{}
		return false
	}
	if c.seen == nil || !c.seen.same(now) {
		c.seen, c.logged, c.drainSince = &now, false, time.Time{}
		return false
	}
	return true
}

func (c *agyChange) describe(bin agyBinary) string {
	switch {
	case c.seen == nil:
		return "agy is unchanged"
	case c.seen.path == "":
		return fmt.Sprintf("agy at %s is gone", bin.path)
	case c.seen.path != bin.path:
		return fmt.Sprintf("agy moved from %s to %s", bin.path, c.seen.path)
	}
	return fmt.Sprintf("agy at %s was replaced", bin.path)
}

// logWait says once per change that the restart waits for the companion's work: an agy turn in flight, finite
// background work a session left running, or a call the node is waiting on, would be cut by it. The old file keeps
// running until then, with no deadline: a background command that never ends holds the restart until it is stopped.
func (c *agyChange) logWait(logger *log.Logger, bin agyBinary) {
	if !c.logged {
		c.logged = true
		logger.Printf("agy runtime: %s; restarting once no agy session is working or running background work", c.describe(bin))
	}
}

// builtinAgyPackageHash returns the hash of the node's built-in persona-antigravity-runtime package, or "" when none is loaded.
func builtinAgyPackageHash() string {
	pkg, err := runtimepkg.Load(agyPackage)
	if err != nil || pkg == nil {
		return ""
	}
	return pkg.Hash
}

// localAgyAccount reports whether an external agy companion that said hello is, for model.run, the node's own local
// agy sign-in (#28936). model.run runs the node's own agy CLI over the node's agy directory and nothing through the
// runtime, so it may answer for that runtime's launcher only when the launcher is that same account on this computer
// (#12120: a runtime on another account or backend never runs on the local sign-in). All of these hold: the runtime's
// own process connected on this node's socket (not a daemon's link, a pipe or a relay, whose peer is not the runtime)
// as the node's user; it is the default agy runtime, not a custom runtime id (another agy directory or wrapper,
// docs/integrations/runtimes.md "Antigravity CLI") nor a remote-agent instance; it runs this node's own companion
// package; and the agy directory it declares (data_dir) is the node's.
func (rh *RuntimeHost) localAgyAccount(h *runtimeConn, hello runtimeHello) bool {
	if hello.Runtime != agyRuntimeID || hello.Caps.RemoteAgent || !filepath.IsAbs(hello.DataDir) {
		return false
	}
	h.mu.Lock()
	local := h.daemon == "" && h.pid > 0 && h.sameUser
	h.mu.Unlock()
	if !local {
		return false
	}
	if hash := builtinAgyPackageHash(); hash == "" || hello.CompanionHash != hash {
		return false
	}
	home := userHome()
	if n := rh.current(); n != nil {
		if dir, _, _ := n.runtimePaths(); dir != "" {
			home = dir
		}
	}
	return sameDir(hello.DataDir, agyDataRootIn(home))
}

// A missing hash identifies a legacy external companion; only compare when a built-in package is available.
func (rh *RuntimeHost) outdatedExternalAgy(hello runtimeHello) bool {
	builtinHash := builtinAgyPackageHash()
	if !runtimeextras.IsOutdatedExternalAgy(hello.CompanionHash, builtinHash) {
		return false
	}
	rh.logger.Printf("agy runtime: preempting outdated external companion (hash %s) with builtin %s", hello.CompanionHash, builtinHash)
	return true
}

func (rh *RuntimeHost) agyPeers(instance string) (builtin *runtimeConn, external bool) {
	rh.reg.mu.Lock()
	defer rh.reg.mu.Unlock()
	for _, conn := range rh.reg.conns {
		select {
		case <-conn.peer.Done():
			continue
		default:
		}
		conn.mu.Lock()
		ready, hello := conn.ready, conn.hello
		conn.mu.Unlock()
		if ready && hello.Runtime == agyRuntimeID {
			if instance == "" || hello.Instance != instance {
				if !conn.isDaemon() && rh.outdatedExternalAgy(hello) {
					conn.mu.Lock()
					conn.ready = false
					drop := conn.drop
					conn.mu.Unlock()
					conn.peer.Close(errors.New("outdated external agy companion"))
					if drop != nil {
						drop()
					}
					continue
				}
				external = true
			} else if builtin == nil || conn.serial > builtin.serial {
				builtin = conn
			}
		}
	}
	return builtin, external
}

// waitAgyIdle waits until no call to the companion is pending and agyWorking is false, the companion's connection
// ends, or ctx does: the external-runtime handoff bounds it by its yield grace, so background work that runs longer is
// cut then, as a long turn is.
func (h *runtimeConn) waitAgyIdle(ctx context.Context) {
	if h.peer.WaitPending(ctx) != nil {
		return
	}
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for h.agyWorking() {
		select {
		case <-ctx.Done():
			return
		case <-h.peer.Done():
			return
		case <-tick.C:
		}
	}
}

// agyBusy: the companion has a session at work, or the node waits on a call to it (a start, a check), without waiting.
func (h *runtimeConn) agyBusy() bool {
	return h.peer.Pending() > 0 || h.agyWorking()
}

// agyWorking: one of the companion's sessions has a turn in flight, or its turn ended while finite background work it
// started still runs in the companion's `agy acp` (agyFiniteBackground, #17200): stopping the companion now would cut
// either one.
func (h *runtimeConn) agyWorking() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, session := range h.sessions {
		if session.Status == proto.StatusWorking || agyFiniteBackground(session) {
			return true
		}
	}
	return false
}

// agyFiniteBackground: s lists background work the companion identified and that ends by itself, which a companion
// restart would stop ("All your subagents and background tasks have been stopped due to server restart"): a Background
// task agyIdentifiedFiniteTask accepts, or a running entry in Subagents or Workflows. Only identified work counts, so a
// misread row can never hold an upgrade forever: integrations/antigravity/lib/background.js extractBackground calls a
// task shell both for a matched run_command (with its command line) and for any start notice it could not match to its
// tool call (none, or two calls claiming the step), and a description cannot tell an unmatched command from an
// unmatched schedule in either direction (its own fixtures include a one-shot timer described "Check status" and a
// cron schedule described "Timer: 60s"). Schedules (kind monitor: agy's `schedule`, cron or one-shot, which the row does
// not tell apart) are left out too, so a one-shot timer, like an unmatched task, is still stopped by a restart, as
// before #17200; closing that needs the companion to carry what it knows (its computed oneShot, whether a task was
// matched), the companion-side follow-up.
// The rows are the companion's runtime.sessions: Background lists only tasks running in a session its `agy acp` has
// loaded (a terminal's tasks come separately, in agyPaneBackground, and a restart does not stop them), and the
// hub-derived BackgroundWorking / BackgroundWaiting are not read, as they count a monitor too. Unlike
// agy.RowSafeIdle, which keeps idle compaction off every session with any background entry, this only decides
// whether a restart must wait. The list is not a full inventory: the companion lists only its recent sessions
// (rt.recent: up to 80 from the last 14 days, besides those with live work, assistants and ones the phone drove lately)
// and at most 50 running tasks per session, which this node caps at 50 too, so a command in an unlisted idle session or
// behind 50 schedules is missed. Closing that needs a drain signal the companion computes before those limits (#17200,
// the companion-side follow-up).
func agyFiniteBackground(s proto.Session) bool {
	return panebind.FiniteBackground(s)
}
