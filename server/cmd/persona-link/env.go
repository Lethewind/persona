package main

import (
	"context"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
)

// env is what the commands that look after persona-link (install, status, logs, uninstall) need from this computer;
// tests fill it with their own.
type env struct {
	home, goos, user string
	uid              int
	stdin            io.Reader
	stdout, stderr   io.Writer
	terminal         bool // stdin is a terminal
	getenv           func(string) string
	exe              func() (string, error)
	lookPath         func(string) (string, error)
	exists           func(string) bool
	// command runs a program and returns its combined output; passthrough runs one on this terminal.
	command     func(name string, args ...string) (string, error)
	passthrough func(name string, args ...string) error
	// output runs a program and returns its stdout and stderr apart (the node's JSON commands).
	output func(name string, args ...string) (stdout, stderr string, err error)
	now    func() time.Time
	sleep  func(time.Duration)
	// wait is how long install waits for the link to come up (a setting).
	wait time.Duration
	// sshBin overrides the system ssh executable in tests; "" uses "ssh" from PATH.
	sshBin string
	// tray is the Windows tray's registry entries and process (tray.go).
	tray trayControl
	// smAppService optionally overrides launchctl detection of bundle-managed SMAppService agents in tests.
	smAppService func(label string) bool
}

func newEnv() *env {
	home, _ := os.UserHomeDir()
	e := &env{home: home, goos: runtime.GOOS, uid: os.Getuid(), stdin: os.Stdin, stdout: os.Stdout, stderr: os.Stderr,
		getenv: identity.Getenv, exe: os.Executable, lookPath: exec.LookPath, now: time.Now, sleep: time.Sleep,
		exists: func(p string) bool { _, err := os.Stat(p); return err == nil }, wait: 20 * time.Second, tray: systemTray()}
	if u, err := user.Current(); err == nil {
		e.user = u.Username
	}
	if fi, err := os.Stdin.Stat(); err == nil {
		e.terminal = fi.Mode()&os.ModeCharDevice != 0
	}
	e.command = func(name string, args ...string) (string, error) {
		cmd := exec.Command(name, args...)
		cmd.Env = e.commandEnv()
		out, err := cmd.CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	e.output = func(name string, args ...string) (string, string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Env = e.commandEnv()
		var stdout, stderr strings.Builder
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		return stdout.String(), stderr.String(), err
	}
	e.passthrough = func(name string, args ...string) error {
		cmd := exec.Command(name, args...)
		cmd.Env = e.commandEnv()
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		return cmd.Run()
	}
	return e
}

// commandEnv is this process's environment, plus where the systemd user instance is when a session did not say: over
// `su`, `sudo -u` or `docker exec` XDG_RUNTIME_DIR is unset and `systemctl --user` cannot find it.
func (e *env) commandEnv() []string {
	env := os.Environ()
	if e.getenv("XDG_RUNTIME_DIR") == "" {
		if dir := "/run/user/" + strconv.Itoa(e.uid); e.exists(dir) {
			env = append(env, "XDG_RUNTIME_DIR="+dir)
		}
	}
	return env
}

func (e *env) stdinIsTerminal() bool { return e.terminal }

func (e *env) personaDir() string { return identity.DataDir(e.home) }
func (e *env) configPath() string { return filepath.Join(e.personaDir(), "link.json") }
func (e *env) logPath() string    { return filepath.Join(e.personaDir(), "link.log") }
func (e *env) binPath() string {
	dir := filepath.Join(e.personaDir(), "bin")
	return existingPath(filepath.Join(dir, e.exeName("persona-link")), filepath.Join(dir, e.exeName(legacyLinkBinary)))
}

// interruptible is a context that ends on Ctrl-C (logs -f).
func (e *env) interruptible() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt)
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func (e *env) smAppServiceLoaded(label string) bool {
	if e.goos != "darwin" {
		return false
	}
	if e.smAppService != nil {
		return e.smAppService(label)
	}
	out, err := e.command("launchctl", "print", e.linkLaunchdDomain()+"/"+label)
	return err == nil && strings.Contains(out, "=")
}

func inAppBundle(path string) bool {
	if path == "" {
		return false
	}
	for dir := filepath.Dir(filepath.Clean(path)); ; {
		base := filepath.Base(dir)
		if len(base) > len(".app") && strings.HasSuffix(strings.ToLower(base), ".app") {
			return true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return false
		}
		dir = parent
	}
}

func symlinkExecutable(src, dst string) (changed bool, err error) {
	if target, err := os.Readlink(dst); err == nil {
		resolved := target
		if !filepath.IsAbs(resolved) {
			resolved = filepath.Join(filepath.Dir(dst), resolved)
		}
		if filepath.Clean(resolved) == filepath.Clean(src) {
			return false, nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return false, err
	}
	tmp := dst + ".tmp." + strconv.Itoa(os.Getpid())
	_ = os.Remove(tmp)
	if err := os.Symlink(src, tmp); err != nil {
		return false, err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return false, err
	}
	return true, nil
}

func placeExecutable(goos, src, dst string) (bool, error) {
	if goos == "darwin" && inAppBundle(src) {
		return symlinkExecutable(src, dst)
	}
	if err := copyExecutable(src, dst); err != nil {
		return false, err
	}
	return true, nil
}

// installBinary puts this persona-link at ~/.persona/bin/persona-link, where the service runs it from, unless it is
// that file already. When running from inside a macOS .app bundle, it maintains a thin symlink into the bundle instead
// of copying the Mach-O binary out. copied says whether it had to update the destination.
func (e *env) installBinary() (path string, copied bool, err error) {
	self, err := e.exe()
	if err != nil {
		return "", false, err
	}
	if resolved, err := filepath.EvalSymlinks(self); err == nil {
		self = resolved
	}
	dst := e.binPath()
	if a, err := os.Stat(self); err == nil {
		if b, err := os.Stat(dst); err == nil && os.SameFile(a, b) {
			return dst, false, nil
		}
	}
	if _, err := identity.PrepareHome(e.home); err != nil {
		return "", false, err
	}
	copied, err = placeExecutable(e.goos, self, dst)
	if err != nil {
		return "", false, err
	}
	return dst, copied, nil
}

// firstLine is the first line of a command's output, for a one-line reason.
func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return s
}
