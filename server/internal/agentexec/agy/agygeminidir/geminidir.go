// Package agygeminidir gives a one-off agy (model.run's cold `agy -p` and warm `agy acp`) a folder of its own, and
// tells whether an agy takes that folder as a flag.
//
// An agy that takes the folder it keeps its files in (its ~/.gemini) as a flag gets it that way and keeps the user's
// HOME: the hidden top-level --gemini_dir for `agy -p`, and --gemini-dir on `agy acp`, which `agy acp --help` lists. A
// launcher wrapper and the login shell then resolve against the real HOME, and on macOS agy finds its keychain sign-in
// where it is. An agy whose acp help does not list the flag gets the folder as HOME/.gemini under a replaced HOME.
//
//persona:layer library
package agygeminidir

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
)

const (
	// TopFlag is the folder flag of agy's top level (`agy -p`); agy's help does not list it.
	TopFlag = "--gemini_dir"
	// ACPFlag is the folder flag of `agy acp`.
	ACPFlag = "--gemini-dir"

	// probeTimeout bounds one `agy acp --help`.
	probeTimeout = 10 * time.Second
	// shellTTL is how long a shell launcher's answer is kept: its agy can change behind the same command.
	shellTTL = time.Hour
)

var (
	listed = lazyre.New(`--gemini[-_]dir\b`)
	// undefined is agy's flag parser refusing the folder flag: an agy older than the cached answer.
	undefined = lazyre.New(`(?i)flags? provided but not defined:\s*-+gemini[-_]dir`)
)

// ErrRefused is a run's error when its agy refused the folder flag; the caller runs it again under a replaced HOME.
var ErrRefused = errors.New("agy does not take --gemini_dir")

// Isolation is where one run's agy keeps its files: a folder passed by flag, or HOME/.gemini under a replaced HOME.
// The zero Isolation is no folder.
type Isolation struct {
	geminiDir string
	home      string
}

// ByFlag reports whether agy gets the folder by flag and keeps the caller's HOME.
func (i Isolation) ByFlag() bool { return i.home == "" }

// Home is the replaced HOME, "" when agy gets its folder by flag.
func (i Isolation) Home() string { return i.home }

// GeminiDir is the folder (agy's ~/.gemini).
func (i Isolation) GeminiDir() string { return i.geminiDir }

// DataDir is agy's data directory inside the folder (antigravity-cli).
func (i Isolation) DataDir() string { return filepath.Join(i.geminiDir, "antigravity-cli") }

// TopArgs go before agy's own arguments on an `agy -p` style run.
func (i Isolation) TopArgs() []string {
	if !i.ByFlag() {
		return nil
	}
	return []string{TopFlag, i.geminiDir}
}

// ACPArgs go right after `acp`.
func (i Isolation) ACPArgs() []string {
	if !i.ByFlag() {
		return nil
	}
	return []string{ACPFlag, i.geminiDir}
}

// Prepare makes the run's folder inside dir: dir/agy-gemini passed by flag, or dir/agy-home/.gemini under a replaced
// HOME. Only the named sign-in files, installation_id and builtin are linked from the real data directory (copied
// where Windows cannot link), so agy writes its conversations, logs and presence there (deleted with dir) and never
// reads the user's ~/.gemini/config (global hooks, MCP servers, skills). No bin link and no last_check.timestamp: the
// caller turns the updater off with AGY_CLI_DISABLE_AUTO_UPDATE=true. Under a replaced HOME on macOS, the source
// HOME's Library/Keychains is linked so Security.framework still finds the login keychain.
func Prepare(dir, realData, sourceHome string, signIn []string, byFlag bool) (Isolation, error) {
	iso := Isolation{geminiDir: filepath.Join(dir, "agy-gemini")}
	if !byFlag {
		iso.home = filepath.Join(dir, "agy-home")
		iso.geminiDir = filepath.Join(iso.home, ".gemini")
	}
	data := iso.DataDir()
	if err := os.MkdirAll(data, 0o700); err != nil {
		return Isolation{}, err
	}
	if realData != "" {
		for _, entry := range append(append([]string{}, signIn...), "installation_id", "builtin") {
			src := filepath.Join(realData, entry)
			st, err := os.Stat(src)
			if err != nil {
				continue
			}
			if err := os.Symlink(src, filepath.Join(data, entry)); err != nil && runtime.GOOS == "windows" {
				_ = copyEntry(src, filepath.Join(data, entry), st)
			}
		}
	}
	if !byFlag && runtime.GOOS == "darwin" && sourceHome != "" {
		keychains := filepath.Join(sourceHome, "Library", "Keychains")
		if _, err := os.Stat(keychains); err == nil {
			if err := os.MkdirAll(filepath.Join(iso.home, "Library"), 0o700); err == nil {
				_ = os.Symlink(keychains, filepath.Join(iso.home, "Library", "Keychains"))
			}
		}
	}
	return iso, nil
}

// copyEntry is the read-only copy fallback where a symlink cannot be made. Symlinks inside a directory are skipped.
func copyEntry(src, dst string, st os.FileInfo) error {
	if !st.IsDir() {
		return copyFile(src, dst, 0o600)
	}
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		mode := fs.FileMode(0o600)
		if info, statErr := d.Info(); statErr == nil && info.Mode()&0o111 != 0 {
			mode = 0o700
		}
		return copyFile(path, target, mode)
	})
}

func copyFile(src, dst string, mode fs.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

// Target is the agy a run starts: a program, or a shell launcher command. The zero Target is none.
type Target struct {
	bin   string
	shell string
}

// Binary is an agy program started directly.
func Binary(bin string) Target { return Target{bin: bin} }

// Shell is an agy started by a launcher command in the login shell.
func Shell(command string) Target { return Target{shell: command} }

// Bin is the program, "" for a shell launcher.
func (t Target) Bin() string { return t.bin }

// Command is the shell launcher command, "" for a program.
func (t Target) Command() string { return t.shell }

func (t Target) key() (string, time.Duration) {
	if t.bin == "" {
		return "shell\x00" + t.shell, shellTTL
	}
	key := "bin\x00" + t.bin
	if st, err := os.Stat(t.bin); err == nil {
		key += "\x00" + strconv.FormatInt(st.ModTime().UnixNano(), 10) + "\x00" + strconv.FormatInt(st.Size(), 10)
	}
	return key, 0
}

type answer struct {
	takes bool
	at    time.Time
	ttl   time.Duration
}

var answers sync.Map // key string -> answer

// Probe runs `<agy> acp --help` for a target and gives what it printed; finished is false when it did not run to the
// end, so nothing is learned.
type Probe func(ctx context.Context, t Target) (help string, finished bool)

// Takes reports whether the target's agy takes the folder flag, asking it once per binary (path, mtime, size) or per
// shell launcher for an hour. A probe that did not finish answers no for this run and is asked again next time.
func Takes(ctx context.Context, t Target, probe Probe) bool {
	if t.bin == "" && t.shell == "" {
		return false
	}
	key, ttl := t.key()
	if v, ok := answers.Load(key); ok {
		a := v.(answer)
		if a.ttl == 0 || time.Since(a.at) < a.ttl {
			return a.takes
		}
	}
	help, finished := probe(ctx, t)
	if !finished {
		return false
	}
	takes := listed.MatchString(help)
	answers.Store(key, answer{takes: takes, at: time.Now(), ttl: ttl})
	return takes
}

// Forget drops the target's answer after its agy refused the flag (it was replaced by an older one).
func Forget(t Target) {
	key, _ := t.key()
	answers.Delete(key)
}

// ForgetAll drops every answer.
func ForgetAll() {
	answers.Range(func(k, _ any) bool {
		answers.Delete(k)
		return true
	})
}

// ProbeContext is the context a probe runs in: at most 10 seconds, and at most a quarter of the time ctx leaves, so a
// wrapper that hangs on `acp --help` cannot use up the run's own time.
func ProbeContext(ctx context.Context) (context.Context, context.CancelFunc) {
	limit := probeTimeout
	if deadline, ok := ctx.Deadline(); ok {
		limit = min(limit, time.Until(deadline)/4)
	}
	return context.WithTimeout(ctx, limit)
}

// Run runs a probe command made with ctx and gives its output. agy prints its help and exits 0; one that exits
// non-zero on --help still lists its flags. A command that ran out of time, could not start, or whose launcher could
// not run at all (126, 127) said nothing about agy.
func Run(ctx context.Context, cmd *exec.Cmd) (string, bool) {
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil || (err != nil && len(out) == 0) {
		return "", false
	}
	var exitErr *exec.ExitError
	if err != nil && (!errors.As(err, &exitErr) || exitErr.ExitCode() == 126 || exitErr.ExitCode() == 127) {
		return "", false
	}
	return string(out), true
}

// Refused reports agy's flag parser refusing --gemini_dir / --gemini-dir in what it printed.
func Refused(texts ...string) bool {
	for _, text := range texts {
		if undefined.MatchString(text) {
			return true
		}
	}
	return false
}
