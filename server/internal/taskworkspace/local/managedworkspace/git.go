package managedworkspace

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/taskworkspace"
)

// GitOutput bounds command output retained in memory.
type GitOutput struct {
	buf      bytes.Buffer
	overflow bool
}

func (b *GitOutput) Write(p []byte) (int, error) {
	n := len(p)
	left := (1 << 20) - b.buf.Len()
	if n > left {
		b.overflow = true
		p = p[:max(0, left)]
	}
	_, _ = b.buf.Write(p)
	return n, nil
}
func (b *GitOutput) String() string { return b.buf.String() }

func (b *GitOutput) Overflowed() bool { return b.overflow }

// ReadGit runs a bounded inspection without optional locks or network access.
func ReadGit(ctx context.Context, dir string, args ...string) (string, error) {
	var out GitOutput
	err := runInspection(ctx, dir, &out, args...)
	if out.overflow {
		return "", errOutputLimit
	}
	return strings.TrimSpace(out.String()), err
}

var errOutputLimit = errors.New("output limit")

func runInspection(ctx context.Context, dir string, out io.Writer, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir, "--no-pager", "-c", "core.quotepath=off", "-c", "core.fsmonitor=false", "-c", "gc.auto=0"}, args...)...)
	cmd.Env = append(taskworkspace.GitEnv(os.Environ()), "GIT_OPTIONAL_LOCKS=0", "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=", "GIT_NO_REPLACE_OBJECTS=1", "GIT_GRAFT_FILE="+os.DevNull)
	cmd.WaitDelay = time.Second
	cmd.Stdout = out
	cmd.Stderr = io.Discard
	err := cmd.Run()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// Git -z records may span writes. Bound a single path record, never the
// listing, and drain stdout even after finding a blocker so Git can exit.
type gitRecords struct {
	check    func(string) string
	record   []byte
	problem  string
	overflow bool
}

func (g *gitRecords) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 && g.problem == "" && !g.overflow {
		part, rest, complete := bytes.Cut(p, []byte{0})
		if len(g.record)+len(part) > 1<<20 {
			g.overflow = true
			break
		}
		g.record = append(g.record, part...)
		if complete {
			g.problem = g.check(string(g.record))
			g.record = g.record[:0]
		}
		p = rest
	}
	return n, nil
}

func inspectionFailure(err error) (string, string) {
	switch {
	case errors.Is(err, errOutputLimit):
		return "inspection_failed", "output_limit"
	case errors.Is(err, context.DeadlineExceeded):
		return "inspection_failed", "timeout"
	case errors.Is(err, context.Canceled):
		return "inspection_failed", "cancelled"
	default:
		return "inspection_failed", "git_error"
	}
}

func inspectRecords(ctx context.Context, dir string, check func(string) string, args ...string) (string, string) {
	out := gitRecords{check: check}
	if err := runInspection(ctx, dir, &out, args...); err != nil {
		return inspectionFailure(err)
	}
	if out.overflow {
		return inspectionFailure(errOutputLimit)
	}
	if len(out.record) != 0 {
		return "inspection_failed", "incomplete_record"
	}
	return out.problem, ""
}
