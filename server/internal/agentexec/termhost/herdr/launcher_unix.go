//go:build !windows

package herdr

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	herdrapi "github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/osproc"
)

// Unit is the transient systemd unit for the default server.
const Unit = "persona-herdr-server"

// ServiceUnit is the persistent systemd user service for the default server.
const ServiceUnit = "persona-herdr.service"

// SystemdProbeWait bounds a single `systemctl --user show` probe.
var SystemdProbeWait = 5 * time.Second

// OOMPolicyVersion is the first systemd whose units take OOMPolicy=.
const OOMPolicyVersion = 243

// PaneShell is the login shell Herdr inherited from the node. A var for tests.
var PaneShell = sync.OnceValue(UserShell)

// RestoreShells are the shells that read a resume_argv after Herdr restarts.
// A var for tests.
var RestoreShells = func(string) []string { return []string{PaneShell()} }

// LaunchServer starts `herdr server` detached in the clean login shell.
func LaunchServer(ctx context.Context, bin, sock string) (<-chan error, error) {
	return LaunchServerWith(ctx, bin, sock, DefaultLauncherOps())
}

// LaunchServerWith is LaunchServer with injected OS/systemd operations.
func LaunchServerWith(ctx context.Context, bin, sock string, ops LauncherOps) (<-chan error, error) {
	session := herdrapi.Session()
	if session == "" && os.Getenv("HERDR_SOCKET_PATH") == "" {
		if handled, err := TryStartSystemdService(ctx, ServiceUnit, ops); handled {
			return nil, err
		}
	}
	shell := UserShell()
	env := WithSession(ServerEnv(os.Environ(), shell, ToolDirs(HomeDir())), session)
	argv := ServerArgv(shell, bin, env, QuoteShell)
	sd, viaSystemd := SystemdRunWith(ops)
	if viaSystemd {
		unit := []string{sd, "--user", "--quiet", "--collect", "--unit=" + UnitOf(session)}
		if ops.systemdVersion != nil && ops.systemdVersion() >= OOMPolicyVersion {
			// One pane's OOM kill must not stop the server and every Agent in it.
			unit = append(unit, "-p", "OOMPolicy=continue")
		}
		argv = append(unit, argv...)
	}
	logDir, err := localpath.PrivateCacheDir("herdr")
	if err != nil {
		return nil, fmt.Errorf("herdr server log: %w", err)
	}
	log := filepath.Join(logDir, UnitOf(session)+".log")
	return ops.startProcess(argv, env, HomeDir(), log, viaSystemd)
}

// StartProcess spawns the detached server and tails its log on exit.
func StartProcess(argv, env []string, dir, logPath string, viaSystemd bool) (<-chan error, error) {
	out, err := OpenLog(logPath)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(argv[0], argv[1:]...) // not CommandContext: outlives the request
	cmd.Env = env
	cmd.Dir = dir
	cmd.Stdout, cmd.Stderr = out, out
	cmd.SysProcAttr = osproc.DetachedAttr()
	if err := cmd.Start(); err != nil {
		out.Close()
		return nil, fmt.Errorf("start herdr server: %w", err)
	}
	exited := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		out.Close()
		if err != nil {
			if tail := LogTail(logPath, 600); tail != "" {
				err = fmt.Errorf("%w: %s", err, tail)
			}
		}
		if err != nil || !viaSystemd { // systemd-run nil only means the unit started
			exited <- err
		}
	}()
	return exited, nil
}

// OpenLog opens the server log emptied, refusing symlinks/non-regular files.
func OpenLog(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, fmt.Errorf("herdr server log: %w", err)
	}
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() || !osproc.OwnedByMe(st) {
		f.Close()
		return nil, fmt.Errorf("herdr server log: %s is not a regular file of this user", path)
	}
	err = syscall.SetNonblock(int(f.Fd()), false)
	if err == nil {
		err = f.Truncate(0)
	}
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("herdr server log: %w", err)
	}
	return f, nil
}

// DefaultLauncherOps returns the production operation set.
func DefaultLauncherOps() LauncherOps {
	return LauncherOps{
		hasSystemdUser: SystemdUserManagerAvailable,
		lookPath:       exec.LookPath,
		runSystemctl: func(ctx context.Context, bin string, args ...string) ([]byte, error) {
			return exec.CommandContext(ctx, bin, args...).CombinedOutput()
		},
		startProcess:   StartProcess,
		systemdVersion: sync.OnceValue(SystemdVersionOf),
	}
}

// SystemdVersionOf is the user manager's systemd version from `systemctl
// --version`, bounded; 0 when unknown.
func SystemdVersionOf() int {
	bin, err := exec.LookPath("systemctl")
	if err != nil {
		return 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "--version").Output()
	if err != nil {
		return 0
	}
	return ParseSystemdVersion(string(out))
}

// ParseSystemdVersion reads the version from `systemctl --version`
// ("systemd 255 (255.4-1ubuntu8)"); 0 when unknown.
func ParseSystemdVersion(out string) int {
	line, _, _ := strings.Cut(out, "\n")
	f := strings.Fields(line)
	if len(f) < 2 || f[0] != "systemd" {
		return 0
	}
	v, err := strconv.Atoi(f[1])
	if err != nil {
		return 0
	}
	return v
}

// SystemdUnitState is the parsed `systemctl show` subset.
type SystemdUnitState struct {
	loadState     string
	unitFileState string
	activeState   string
}

// ParseSystemdUnitState parses the key=value show output.
func ParseSystemdUnitState(show string) (SystemdUnitState, bool) {
	var s SystemdUnitState
	var seen bool
	for _, line := range strings.Split(show, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		switch k {
		case "LoadState":
			s.loadState = v
			seen = true
		case "UnitFileState":
			s.unitFileState = v
			seen = true
		case "ActiveState":
			s.activeState = v
			seen = true
		}
	}
	return s, seen
}

// ActiveOrStarting reports an active/activating unit.
func (s SystemdUnitState) ActiveOrStarting() bool {
	switch s.activeState {
	case "active", "activating", "reloading", "refreshing":
		return true
	}
	return false
}

// Managed reports a unit the persistent service owns.
func (s SystemdUnitState) Managed() bool {
	if s.loadState != "loaded" {
		return false
	}
	if s.ActiveOrStarting() {
		return true
	}
	switch s.unitFileState {
	case "enabled", "enabled-runtime", "static", "alias", "indirect", "generated":
		return true
	}
	return false
}

// TryStartSystemdService delegates to the persistent unit when managed.
func TryStartSystemdService(ctx context.Context, unit string, ops LauncherOps) (bool, error) {
	if !ops.hasSystemdUser() {
		return false, nil
	}
	systemctlBin, err := ops.lookPath("systemctl")
	if err != nil {
		return false, nil
	}
	probeCtx, cancel := context.WithTimeout(ctx, SystemdProbeWait)
	defer cancel()
	out, err := ops.runSystemctl(probeCtx, systemctlBin, "--user", "show", "-p", "LoadState", "-p", "UnitFileState", "-p", "ActiveState", "--", unit)
	if err != nil {
		if ctx.Err() != nil {
			return true, ctx.Err()
		}
		return false, nil
	}
	state, ok := ParseSystemdUnitState(string(out))
	if !ok || !state.Managed() {
		return false, nil
	}
	if state.ActiveOrStarting() {
		return true, nil
	}
	startCtx, startCancel := context.WithTimeout(ctx, ReadyWait)
	defer startCancel()
	startOut, err := ops.runSystemctl(startCtx, systemctlBin, "--user", "start", unit)
	if err != nil {
		if detail := strings.Join(strings.Fields(string(startOut)), " "); detail != "" {
			return true, fmt.Errorf("start systemd unit %s: %w: %s", unit, err, detail)
		}
		return true, fmt.Errorf("start systemd unit %s: %w", unit, err)
	}
	return true, nil
}

// UnitOf is the unit/log name for a session ("" default).
func UnitOf(session string) string {
	if session == "" {
		return Unit
	}
	return Unit + "-" + strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, session)
}

// SystemdUserManagerAvailable reports a reachable Linux user manager.
func SystemdUserManagerAvailable() bool {
	if runtime.GOOS != "linux" {
		return false
	}
	rt := os.Getenv("XDG_RUNTIME_DIR")
	if rt == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(rt, "systemd", "private"))
	return err == nil
}

// SystemdRun resolves systemd-run via the default ops.
func SystemdRun() (string, bool) { return SystemdRunWith(DefaultLauncherOps()) }

// SystemdRunWith resolves systemd-run with ops.
func SystemdRunWith(ops LauncherOps) (string, bool) {
	if !ops.hasSystemdUser() {
		return "", false
	}
	p, err := ops.lookPath("systemd-run")
	return p, err == nil
}

// UserShell is the login shell: $SHELL, the account shell, then zsh/sh.
func UserShell() string {
	if s := os.Getenv("SHELL"); strings.HasPrefix(s, "/") {
		return s
	}
	if s := AccountShell(); s != "" {
		return s
	}
	for _, s := range []string{"/bin/zsh", "/bin/bash"} {
		if _, err := os.Stat(s); err == nil {
			return s
		}
	}
	return "/bin/sh"
}

// AccountShell reads the account login shell from dscl or /etc/passwd.
func AccountShell() string {
	user := os.Getenv("USER")
	if runtime.GOOS == "darwin" && user != "" {
		out, err := exec.Command("/usr/bin/dscl", ".", "-read", "/Users/"+user, "UserShell").Output()
		if err == nil {
			if f := strings.Fields(string(out)); len(f) == 2 && strings.HasPrefix(f[1], "/") {
				return f[1]
			}
		}
		return ""
	}
	b, err := os.ReadFile("/etc/passwd")
	if err != nil {
		return ""
	}
	uid := fmt.Sprint(os.Getuid())
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Split(l, ":"); len(f) >= 7 && f[2] == uid && strings.HasPrefix(f[6], "/") {
			return f[6]
		}
	}
	return ""
}

// HomeDir returns the user home directory.
func HomeDir() string {
	h, _ := os.UserHomeDir()
	return h
}

// LogTail is the last n bytes of a file, one line.
func LogTail(path string, n int) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	if len(b) > n {
		b = b[len(b)-n:]
	}
	return strings.Join(strings.Fields(string(b)), " ")
}

// LockDir flock-locks a config directory for one start.
func LockDir(dir string) (func(), error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}
