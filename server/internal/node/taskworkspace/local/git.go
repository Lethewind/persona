package local

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// GitTimeout bounds each git command the panels run.
const GitTimeout = 15 * time.Second

func Git(ctx context.Context, dir string, args ...string) (string, error) {
	return GitTimed(ctx, dir, GitTimeout, args...)
}

// GitCmd is a git command in dir that never prompts and never takes a lock (the status panels poll it).
func GitCmd(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir, "-c", "core.quotepath=off", "--no-pager"}, args...)...)
	cmd.Env = append(cmd.Environ(), "GIT_OPTIONAL_LOCKS=0", "LC_ALL=C",
		"GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=/usr/bin/false", "SSH_ASKPASS=/usr/bin/false", "GCM_INTERACTIVE=never")
	// Canceled, git is asked to stop: on SIGTERM it removes its lock files, which a kill leaves in the user's repository
	// (a stale packed-refs.lock fails every later ref update there). WaitDelay still kills one that does not exit.
	cmd.Cancel = func() error { return stopGit(cmd.Process) }
	cmd.WaitDelay = time.Second
	return cmd
}

func stopGit(p *os.Process) error {
	if runtime.GOOS == "windows" {
		return p.Kill()
	}
	return p.Signal(syscall.SIGTERM)
}

func GitTimed(ctx context.Context, dir string, timeout time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := GitCmd(ctx, dir, args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	// ErrWaitDelay: git itself succeeded, and a child its hook left still held the output.
	if err := cmd.Run(); err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		return out.String(), GitFailed(ctx, args, errb.String(), err)
	}
	return out.String(), nil
}

// GitFailed is the error for a git command that failed: timed out or canceled, or what git said on stderr.
func GitFailed(ctx context.Context, args []string, stderr string, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("git timed out or was canceled: %w", ctx.Err())
	}
	msg := strings.TrimSpace(stderr)
	if msg == "" {
		msg = err.Error()
	}
	return fmt.Errorf("git %s: %s", GitSubcommand(args), msg)
}

// GitSubcommand is the command args run (after git's own options), for errors.
func GitSubcommand(args []string) string {
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "-c" || a == "-C":
			i++ // and its value
		case !strings.HasPrefix(a, "-"):
			return a
		}
	}
	return ""
}
