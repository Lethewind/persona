//go:build !windows

package osproc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// However a one-shot command returns, its group is empty and its output and error are what exec.Cmd gives (#42682).
func TestOneShotLeavesItsGroupEmpty(t *testing.T) {
	type result struct {
		out []byte
		err error
	}
	type runner interface {
		Run() error
		Output() ([]byte, error)
		CombinedOutput() ([]byte, error)
	}
	calls := map[string]func(runner) result{
		"Run":            func(r runner) result { return result{err: r.Run()} },
		"Output":         func(r runner) result { out, err := r.Output(); return result{out, err} },
		"CombinedOutput": func(r runner) result { out, err := r.CombinedOutput(); return result{out, err} },
	}
	for _, tc := range []struct {
		name, script string
		timeout      bool
		held         bool // the worker keeps the output open
	}{
		{name: "success", script: "sleep 300 >/dev/null 2>&1 & echo out; echo err >&2; echo $! >&3"},
		{name: "failure", script: "sleep 300 >/dev/null 2>&1 & echo out; echo err >&2; echo $! >&3; exit 7"},
		{name: "timeout", script: "sleep 300 >/dev/null 2>&1 & echo out; echo err >&2; echo $! >&3; exec sleep 300", timeout: true},
		{name: "worker holds the output", script: "sleep 300 & echo out; echo err >&2; echo $! >&3", held: true},
	} {
		for method, call := range calls {
			t.Run(tc.name+"/"+method, func(t *testing.T) {
				if tc.held { // waits out WaitDelay twice; the others race init to a killed worker, so they run alone
					t.Parallel()
				}
				// start runs the script once; its worker's pid comes on descriptor 3 once the output is written.
				start := func(ready func(*exec.Cmd) runner) (result, *exec.Cmd, int) {
					t.Helper()
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					r, w, err := os.Pipe()
					if err != nil {
						t.Fatal(err)
					}
					defer r.Close()
					cmd := exec.CommandContext(ctx, "/bin/sh", "-c", tc.script)
					cmd.ExtraFiles = []*os.File{w}
					run := ready(cmd)
					pid := make(chan int, 1)
					go func() {
						var worker int
						_, _ = fmt.Fscan(r, &worker)
						if tc.timeout {
							cancel() // the caller's time ran out while the command was running
						}
						pid <- worker
					}()
					got := call(run)
					_ = w.Close()
					return got, cmd, <-pid
				}
				plain, plainCmd, left := start(func(cmd *exec.Cmd) runner { KillGroupOnCancel(cmd); return cmd })
				defer func() { _ = StopGroup(plainCmd.Process.Pid, true) }()
				if !tc.timeout && !Alive(left) {
					t.Fatal("the plain command left no worker: the script shows nothing")
				}
				got, cmd, worker := start(func(cmd *exec.Cmd) runner { return NewOneShot(cmd) })
				if err := syscall.Kill(-cmd.Process.Pid, 0); !errors.Is(err, syscall.ESRCH) || worker <= 0 || Alive(worker) {
					_ = StopGroup(cmd.Process.Pid, true)
					t.Errorf("kill(-group, 0) = %v, worker %d alive %v; want an empty group", err, worker, Alive(worker))
				}
				if !bytes.Equal(got.out, plain.out) || fmt.Sprint(got.err) != fmt.Sprint(plain.err) || cmd.ProcessState.ExitCode() != plainCmd.ProcessState.ExitCode() {
					t.Errorf("one-shot = %q, %v, exit %d; exec.Cmd = %q, %v, exit %d", got.out, got.err, cmd.ProcessState.ExitCode(),
						plain.out, plain.err, plainCmd.ProcessState.ExitCode())
				}
				if tc.held && method != "Run" && !errors.Is(got.err, exec.ErrWaitDelay) {
					t.Errorf("error %v, want ErrWaitDelay passed through", got.err)
				}
			})
		}
	}
}

// A command that never started has no group to signal, and its error comes back as it is.
func TestOneShotThatDoesNotStart(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), filepath.Join(t.TempDir(), "missing"))
	if _, err := NewOneShot(cmd).Output(); !errors.Is(err, os.ErrNotExist) || cmd.Process != nil {
		t.Fatalf("error %v, process %v; want not-exist and none", err, cmd.Process)
	}
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	cmd = exec.CommandContext(ctx, "/bin/sh", "-c", "exit 0")
	if err := NewOneShot(cmd).Run(); !errors.Is(err, context.DeadlineExceeded) || cmd.Process != nil {
		t.Fatalf("error %v, process %v; want the deadline's and none", err, cmd.Process)
	}
}
