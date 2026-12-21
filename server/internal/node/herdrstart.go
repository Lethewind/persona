package node

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/herdr"
	classicherdr "github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// Classic-Herdr start/probe/environment mechanics live in agentexec/termhost/herdr (launcher*.go, server_start.go); this file keeps Node orchestration, test seams and historical aliases/delegates.
// Node owns the host registry, start lock and self-started socket; the core owns probing, waiting, env/argv and the starter FSM.

type herdrRecycleFlight = herdr.RecycleFlight

type herdrStarter = herdr.Starter

// Timing vars stay package-level so tests can shorten them; the core reads the same defaults through the wait helper.
var (
	herdrReadyWait = herdr.ReadyWait
	herdrDialWait  = herdr.DialWait
	herdrStartWait = herdr.StartWait
)

// launchHerdr starts herdr's server detached (herdrstart_unix.go / the Windows stub); tests replace it.
var launchHerdr = launchHerdrServer
var findHerdr = herdrBinary
var dialHerdr = classicherdr.Dial

// Err identities are the core's sentinels so errors.Is keeps working.
var (
	errHerdrNotInstalled = herdr.ErrNotInstalled
	errHerdrBusy         = herdr.ErrBusy
)

// setHerdrAutostart is the hub's word (node.configure herdr_autostart).
func (n *Node) setHerdrAutostart(on bool) { n.hstart.SetAutostart(on) }

// herdrProbe distinguishes a live server, an absent listener and an inconclusive probe under load.
func herdrProbe(ctx context.Context, sock string) (running, known bool) {
	return herdr.Probe(ctx, sock, dialHerdr)
}

func isHerdrProbeInconclusive(parent, probe context.Context, err error) bool {
	return herdr.IsProbeInconclusive(parent, probe, err)
}

func herdrAlive(ctx context.Context, sock string) bool {
	running, _ := herdrProbe(ctx, sock)
	return running
}

// waitHerdr waits with the node-overridable readiness bound and dial seam.
func waitHerdr(ctx context.Context, sock string, exited <-chan error) error {
	return herdr.WaitForTimeout(ctx, sock, exited, herdrReadyWait, herdrAlive)
}

// herdrBinary resolves the herdr command: PATH hit, else the login shell's.
func herdrBinary(ctx context.Context, bin string) string {
	return herdr.Binary(ctx, bin, herdrBinaryDeps{})
}

var herdrServerKeep = herdr.ServerKeep

func personaHomeNames() []string { return herdr.PersonaHomeNames() }

func herdrServerEnv(environ []string, shell string, tools []string) []string {
	return herdr.ServerEnv(environ, shell, tools)
}

func withHerdrSession(env []string, session string) []string {
	return herdr.WithSession(env, session)
}

func herdrMissingDetail(err, startErr error) string {
	return herdr.MissingDetail(err, startErr)
}

func sessionNote(session string) string { return herdr.SessionNote(session) }

// ensureHerdr starts herdr when the engine is enabled, the default host has a client and autostart is on.
func (n *Node) ensureHerdr(ctx context.Context, why string) error {
	if !n.hostEnabled(proto.EngineHerdr) {
		return nil
	}
	h, ok := n.hosts.Get(host.Herdr).(*herdrHost)
	if !ok || h.Client() == nil || n.hstart.AutostartOff() {
		return nil
	}
	return n.startOrInstallHerdr(ctx, h, why, n.hinstall.Auto())
}

// startHerdrServer is herdr.server.start: the user pressed Start.
func (n *Node) startHerdrServer(ctx context.Context) (map[string]any, error) {
	if !n.hostEnabled(proto.EngineHerdr) {
		return nil, fmt.Errorf("这台电脑没有启用 herdr 引擎")
	}
	h, ok := n.hosts.Get(host.Herdr).(*herdrHost)
	if !ok || h.Client() == nil {
		return nil, fmt.Errorf("这台电脑没有 herdr")
	}
	if err := n.startOrInstallHerdr(ctx, h, "the user asked for it", true); err != nil {
		return nil, err
	}
	return map[string]any{"running": herdrAlive(ctx, h.Client().Socket)}, nil
}

// startHerdr runs the probe-then-lock-then-launch state machine in herdr.StartServer.
func (n *Node) startHerdr(ctx context.Context, h *herdrHost, why string) error {
	c := h.Client()
	return herdr.StartServer(resumeBuildDeps{n: n}, ctx, &n.hstart, c.Socket, c.Bin, c.Session, why)
}

// herdrAtStart starts herdr once the node serves, after a reboot, waiting for the hub's autostart word.
func (n *Node) herdrAtStart(ctx context.Context) {
	select {
	case <-n.hstart.SaidCh():
	case <-time.After(herdrStartWait):
	case <-ctx.Done():
		return
	}
	if err := n.ensureHerdr(ctx, "node started"); err != nil && !errors.Is(err, errHerdrNotInstalled) &&
		!errors.Is(err, errHerdrInstalling) {
		n.logf("herdr: not started at node start: %v", err)
	}
}

// StopUnusedHerdr stops the self-started server when nothing is open in it.
func (n *Node) StopUnusedHerdr(ctx context.Context) {
	n.hstart.Lock()
	defer n.hstart.Unlock()
	sock := n.hstart.StartedSocketLocked()
	if sock == "" {
		return
	}
	c := &classicherdr.Client{Bin: "herdr", Socket: sock}
	panes, err := c.PaneCount(ctx)
	switch {
	case err != nil:
		n.logf("herdr: the server this node started (%s) did not say what is open in it, left running: %v", sock, err)
		return
	case panes > 0:
		n.logf("herdr: the server this node started (%s) has %d panes, left running", sock, panes)
		return
	}
	if err := c.ServerStop(ctx); err != nil {
		n.logf("herdr: could not stop the unused server this node started (%s): %v", sock, err)
		return
	}
	n.hstart.SetStartedSocketLocked("")
	n.logf("herdr: stopped the server this node started (%s): nothing was open in it", sock)
}

// herdr host wiring for the extracted execution-domain cores in
// agentexec/termhost/herdr. The Herdr package must not import internal/node, so
// the node supplies its PATH/shell/quoting resolvers through package hooks and
// the small launcher Deps port. This file is the single adapter seam.

func init() {
	// Extra PATH tool directories (hub extra_path + version-manager shims).
	herdr.ToolDirsFn = herdrToolDirs
	// Quote a program for the clean login shell (osproc.ShellQuote).
	herdr.ShellQuoteFn = shellQuote
	// Windows PowerShell 7 verification before writing a restore script. The
	// indirection reads the node var at call time so tests that swap
	// powerShellStartShell are seen by the core (a direct value copy would not).
	herdr.PowerShellStartShell = func() (string, error) { return powerShellStartShell() }
}

// herdrBinaryDeps adapts the node's login-shell/path resolution to the binary
// resolver port. It needs no Node state: the helpers are package functions.
type herdrBinaryDeps struct{}

func (herdrBinaryDeps) LoginShellCommand(ctx context.Context, script string) *exec.Cmd {
	return loginShell(ctx, script)
}

func (herdrBinaryDeps) LocalCommandPath(command string) string {
	return localCommandPath(command)
}

var _ herdr.BinaryDeps = herdrBinaryDeps{}

// herdrLaunchDeps is the fuller launcher port bound to a Node for logging and
// tool directories.
type herdrLaunchDeps struct{ n *Node }

func (d herdrLaunchDeps) Logf(format string, args ...any) { d.n.logf(format, args...) }
func (d herdrLaunchDeps) ToolDirs(home string) []string   { return herdrToolDirs(home) }
func (d herdrLaunchDeps) LoginShellCommand(ctx context.Context, script string) *exec.Cmd {
	return loginShell(ctx, script)
}
func (d herdrLaunchDeps) LocalCommandPath(command string) string { return localCommandPath(command) }

var _ herdr.LaunchDeps = herdrLaunchDeps{}

// herdrWatchDeps adapts the Node registry/state to the Herdr subscription loop.
type herdrWatchDeps struct{ n *Node }

func (d herdrWatchDeps) Watcher() host.Watcher {
	w, _ := d.n.hosts.Get(host.Herdr).(host.Watcher)
	return w
}

func (d herdrWatchDeps) LivePanes() []string              { return d.n.livePanes() }
func (d herdrWatchDeps) PaneRef(pane string) host.PaneRef { return d.n.hosts.Ref(pane) }
func (d herdrWatchDeps) Logf(format string, args ...any) {
	d.n.logger.Printf(format, args...)
}

var _ herdr.HerdrWatchDeps = herdrWatchDeps{}
