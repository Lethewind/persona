// Shared classic-Herdr server start/probe/environment core, extracted from
// internal/node/herdrstart.go. The platform-specific detached launch and
// systemd integration live in launcher_unix.go / launcher_windows.go. The node
// supplies shell/path resolution and logging through LaunchDeps; the probe,
// wait, quoting and environment rules here are unchanged.

package herdr

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	herdrapi "github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// ReadyWait is how long a started server has to answer on its socket.
var ReadyWait = 20 * time.Second

// DialWait bounds one probe of the Herdr socket.
var DialWait = time.Second

// StartWait is how long the node waits at start for the hub's autostart word.
var StartWait = 10 * time.Second

// BusyProbeTimeout is the inconclusive-probe bound used by callers.
var BusyProbeTimeout = 15 * time.Second

// ToolDirsFn supplies the hub-configured extra PATH tool directories. The node
// wires its extraPath-aware resolver; a nil hook yields no extra dirs.
var ToolDirsFn func(home string) []string

// ShellQuoteFn quotes a program for the login shell. The node wires
// osproc.ShellQuote; the fallback is a POSIX single-quote escape.
var ShellQuoteFn func(string) string

// ToolDirs returns the configured tool directories (nil-safe).
func ToolDirs(home string) []string {
	if ToolDirsFn != nil {
		return ToolDirsFn(home)
	}
	return nil
}

// QuoteShell quotes s for the server login shell (nil-safe default).
func QuoteShell(s string) string {
	if ShellQuoteFn != nil {
		return ShellQuoteFn(s)
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// ErrNotInstalled means no herdr command is on PATH or the login shell.
var ErrNotInstalled = errors.New("herdr is not installed (no herdr command in PATH or the login shell)")

// ErrBusy means the probe timed out or was inconclusive under load.
var ErrBusy = errors.New("herdr did not answer within its probe timeout (busy or overloaded)")

// BinaryDeps are the node-owned capabilities Binary needs to resolve herdr
// through the login shell when PATH lookup misses.
type BinaryDeps interface {
	// LoginShellCommand builds the login-shell probe command for Binary.
	LoginShellCommand(ctx context.Context, script string) *exec.Cmd
	// LocalCommandPath returns the shell snippet that resolves a command path.
	LocalCommandPath(command string) string
}

// LaunchDeps are the node-owned capabilities the launcher core needs. It embeds
// BinaryDeps and adds logging/path resolution for the higher-level Manager.
type LaunchDeps interface {
	BinaryDeps
	Logf(format string, args ...any)
	// ToolDirs returns the extra PATH tool directories for the server env.
	ToolDirs(home string) []string
}

// LauncherOps abstracts the OS/systemd commands so tests exercise branches. It
// is platform-neutral; the Unix production constructor lives in launcher_unix.go
// and the Windows launch stub ignores it. Every field is unexported so the type
// carries no exported record surface; internal tests in this package inject it.
type LauncherOps struct {
	hasSystemdUser func() bool
	lookPath       func(file string) (string, error)
	runSystemctl   func(ctx context.Context, bin string, args ...string) ([]byte, error)
	startProcess   func(argv, env []string, dir, logPath string, viaSystemd bool) (<-chan error, error)
	// systemdVersion is the user manager's version (0 unknown; nil not asked).
	systemdVersion func() int
}

// terminalEscapeRE strips OSC/CSI escape sequences from login-shell output.
var terminalEscapeRE = lazyre.New(`\x1b\][^\x07\x1b]*(\x07|\x1b\\)|\x1b\[[0-9;?]*[A-Za-z]`)

// Probe distinguishes a live server (running,known=true), a definitively absent
// listener (false,true) and an inconclusive probe under load (false,false).
func Probe(ctx context.Context, sock string, dial func(context.Context, string) (net.Conn, error)) (running, known bool) {
	if sock == "" {
		return false, true
	}
	if ctx.Err() != nil {
		return false, false
	}
	if dial == nil {
		dial = herdrapi.Dial
	}
	pctx, cancel := context.WithTimeout(ctx, DialWait)
	defer cancel()
	c, err := dial(pctx, sock) // a named pipe on Windows
	if err == nil {
		_ = c.Close()
		return true, true
	}
	if IsProbeInconclusive(ctx, pctx, err) {
		return false, false
	}
	return false, true
}

// IsProbeInconclusive reports whether err may be a timeout under load.
func IsProbeInconclusive(parent, probe context.Context, err error) bool {
	if parent.Err() != nil || probe.Err() != nil {
		return true
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	return errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EWOULDBLOCK)
}

// Alive reports whether something answers on sock.
func Alive(ctx context.Context, sock string) bool {
	running, _ := Probe(ctx, sock, nil)
	return running
}

// WaitFor waits until sock answers, the server exits, or ReadyWait passes.
func WaitFor(ctx context.Context, sock string, exited <-chan error) error {
	return WaitForTimeout(ctx, sock, exited, ReadyWait, func(c context.Context, s string) bool {
		running, _ := Probe(c, s, nil)
		return running
	})
}

// WaitForProbe is WaitFor with a caller-supplied liveness probe so the node can
// keep its replaceable dial seam.
func WaitForProbe(ctx context.Context, sock string, exited <-chan error, alive func(context.Context, string) bool) error {
	return WaitForTimeout(ctx, sock, exited, ReadyWait, alive)
}

// WaitForTimeout is WaitForProbe with an explicit readiness bound.
func WaitForTimeout(ctx context.Context, sock string, exited <-chan error, timeout time.Duration, alive func(context.Context, string) bool) error {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		if alive(ctx, sock) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return fmt.Errorf("herdr did not answer on %s within %s", sock, timeout)
		case err := <-exited:
			if alive(ctx, sock) { // a launcher that returns once the server is up (systemd-run)
				return nil
			}
			if err == nil {
				err = errors.New("exited")
			}
			return fmt.Errorf("herdr server stopped right after starting: %w", err)
		case <-tick.C:
		}
	}
}

// Binary resolves the herdr command: an absolute PATH hit, else the login
// shell's last printed absolute path.
func Binary(ctx context.Context, bin string, d BinaryDeps) string {
	if bin == "" {
		bin = "herdr"
	}
	if p, err := exec.LookPath(bin); err == nil {
		if abs, err := filepath.Abs(p); err == nil {
			return abs
		}
		return p
	}
	if d == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, BusyProbeTimeout)
	defer cancel()
	out, err := d.LoginShellCommand(ctx, d.LocalCommandPath(bin)).Output()
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	for i := len(lines) - 1; i >= 0; i-- { // the last line: rc files may print before it
		if l := strings.TrimSpace(terminalEscapeRE.ReplaceAllString(lines[i], "")); strings.HasPrefix(l, "/") {
			return l
		}
	}
	return ""
}

// ServerKeep are the environment variables the clean server environment keeps.
var ServerKeep = append([]string{"HOME", "USER", "LOGNAME", "TMPDIR", "LANG", "LC_ALL", "LC_CTYPE",
	"XDG_CONFIG_HOME", "XDG_RUNTIME_DIR", "XDG_DATA_HOME", "XDG_STATE_HOME", "HERDR_SOCKET_PATH", "HERDR_SESSION",
	"HERDR_CONFIG_PATH"},
	PersonaHomeNames()...)

// PersonaHomeNames are the names the data-dir reader uses.
func PersonaHomeNames() []string {
	current, legacy := compat.EnvNames("PERSONA_HOME")
	return []string{current, legacy}
}

// WithDirsAfter returns path with missing dirs appended.
func WithDirsAfter(path string, dirs []string) string {
	list := filepath.SplitList(path)
	for _, d := range dirs {
		clean := filepath.Clean(d)
		exists := false
		for _, p := range list {
			if p != "" && filepath.Clean(p) == clean {
				exists = true
				break
			}
		}
		if !exists {
			list = append(list, d)
		}
	}
	return strings.Join(list, string(os.PathListSeparator))
}

// ServerEnv builds the clean environment the login shell starts with.
func ServerEnv(environ []string, shell string, tools []string) []string {
	keep := map[string]bool{}
	for _, k := range ServerKeep {
		keep[k] = true
	}
	var out []string
	for _, kv := range environ {
		k, _, ok := strings.Cut(kv, "=")
		if ok && keep[k] {
			out = append(out, kv)
		}
	}
	return append(out, "SHELL="+shell, "TERM=xterm-256color", "PATH="+WithDirsAfter("/usr/bin:/bin:/usr/sbin:/sbin", tools))
}

// WithSession names the herdr session in the environment unless already set.
func WithSession(env []string, session string) []string {
	if session == "" {
		return env
	}
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if k, v, _ := strings.Cut(kv, "="); (k == "HERDR_SESSION" || k == "HERDR_SOCKET_PATH") && v != "" {
			return env
		} else if k == "HERDR_SESSION" || k == "HERDR_SOCKET_PATH" { // set but empty: as unset
			continue
		}
		out = append(out, kv)
	}
	return append(out, "HERDR_SESSION="+session)
}

// ServerArgv runs the server in a clean login shell.
func ServerArgv(shell, bin string, env []string, shellQuote func(string) string) []string {
	argv := append([]string{"/usr/bin/env", "-i"}, env...)
	q := shellQuote
	if q == nil {
		q = func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	}
	return append(argv, shell, "-l", "-c", "exec "+q(bin)+" server")
}

// SessionNote describes the non-default session in a log line.
func SessionNote(session string) string {
	if session == "" {
		return ""
	}
	return " (session " + session + ", the one of this data directory)"
}

// MissingDetail builds engine_missing detail.
func MissingDetail(err, startErr error) string {
	d := "herdr is not running on this machine: " + err.Error()
	if startErr != nil {
		d += "; starting it: " + startErr.Error()
	}
	return d
}

// RecycleFlight tracks one in-flight classic-herdr recycle. All fields are
// unexported; use NewRecycleFlight and the Done/Err/SetErr accessors.
type RecycleFlight struct {
	done chan struct{}
	err  error
}

// NewRecycleFlight returns a flight whose Done channel is open.
func NewRecycleFlight() *RecycleFlight { return &RecycleFlight{done: make(chan struct{})} }

// Done is closed when the recycle finishes.
func (f *RecycleFlight) Done() <-chan struct{} { return f.done }

// Err returns the recycle result (nil while in flight).
func (f *RecycleFlight) Err() error { return f.err }

// SetErr records the recycle result.
func (f *RecycleFlight) SetErr(err error) { f.err = err }

// Finish closes Done so waiters proceed. It is called once by the owner.
func (f *RecycleFlight) Finish() { close(f.done) }

// Starter is the node process's state for starting classic herdr: one start at
// a time, the autostart switch, the self-started socket and recycle bookkeeping.
// All fields are unexported; use NewStarter and the accessors/methods.
type Starter struct {
	mu   sync.Mutex
	off  atomic.Bool // hub said herdr_autostart false
	said chan struct{}
	once sync.Once
	init sync.Once
	// started is the socket of a server this process started.
	started string
	// lastRecycle and recycle are guarded by mu.
	lastRecycle time.Time
	recycle     *RecycleFlight
}

// NewStarter returns a ready Starter.
func NewStarter() *Starter { return &Starter{} }

// SaidCh is closed once the autostart word is known (or the wait elapses).
func (s *Starter) SaidCh() chan struct{} {
	s.init.Do(func() { s.said = make(chan struct{}) })
	return s.said
}

// SetAutostart applies the hub's herdr_autostart word and releases the start wait.
func (s *Starter) SetAutostart(on bool) {
	s.off.Store(!on)
	ch := s.SaidCh()
	s.once.Do(func() { close(ch) })
}

// AutostartOff reports whether the owner disabled node-driven starts.
func (s *Starter) AutostartOff() bool { return s.off.Load() }

// StartedSocket returns the socket this process started ("" when none).
func (s *Starter) StartedSocket() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.started
}

// StartedSocketLocked is StartedSocket for a caller already holding Lock.
func (s *Starter) StartedSocketLocked() string { return s.started }

// SetStartedSocket records the self-started socket.
func (s *Starter) SetStartedSocket(sock string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.started = sock
}

// SetStartedSocketLocked records the socket for a caller already holding Lock.
func (s *Starter) SetStartedSocketLocked(sock string) { s.started = sock }

// ClearStartedSocket forgets the self-started socket after stopping it.
func (s *Starter) ClearStartedSocket() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.started = ""
}

// Lock serializes start/recycle state.
func (s *Starter) Lock() { s.mu.Lock() }

// Unlock releases it.
func (s *Starter) Unlock() { s.mu.Unlock() }

// Recycle returns the in-flight recycle (caller holds Lock).
func (s *Starter) Recycle() *RecycleFlight { return s.recycle }

// SetRecycle sets the in-flight recycle (caller holds Lock).
func (s *Starter) SetRecycle(f *RecycleFlight) { s.recycle = f }

// LastRecycle returns the last successful recycle time (caller holds Lock).
func (s *Starter) LastRecycle() time.Time { return s.lastRecycle }

// MarkRecycle records a successful recycle (caller holds Lock).
func (s *Starter) MarkRecycle(t time.Time) { s.lastRecycle = t }
