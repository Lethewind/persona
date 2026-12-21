package node

import (
	"errors"
	"os/exec"
	"runtime"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hooks"
	"github.com/nwverse/persona/server/internal/proto"
)

// A claude reaches Allow All from its terminal only when one of these flags started it (#1379).

// The arguments come from the system's own record of the process (kern.procargs2, /proc/<pid>/cmdline).
func TestClaudeCanBypassReadsTheProcess(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("process arguments are read on Linux and macOS")
	}
	start := func(args ...string) int {
		cmd := exec.Command("/bin/sh", append([]string{"-c", "sleep 30"}, args...)...) // the rest are $0, $1…: in its argv
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		// Start can return between fork and exec, when the kernel still has no argv for the child.
		waitFor(t, "the child's process arguments", func() bool {
			_, err := updateProcessArgv(cmd.Process.Pid)
			return err == nil
		})
		return cmd.Process.Pid
	}
	if pid := start("claude", "--dangerously-skip-permissions"); !claudeCanBypass(pid) {
		t.Errorf("a process started with --dangerously-skip-permissions (pid %d) cannot bypass", pid)
	}
	if pid := start("claude", "--resume", "s"); claudeCanBypass(pid) {
		t.Errorf("a process started without the flag (pid %d) can bypass", pid)
	}
	if claudeCanBypass(0) {
		t.Error("pid 0 can bypass")
	}
}

// The hooks name the claude they run under; its arguments are read once per process, never on every hook, and the
// session list says whether Allow All can be chosen while it runs.
func TestHookTurnsReadBypassOncePerProcess(t *testing.T) {
	run := withProcesses(t)
	run(100, true)
	run(200, true)
	run(300, true)
	reads := map[int]int{}
	argv := map[int][]string{100: {"claude", "--dangerously-skip-permissions"}, 200: {"claude", "--resume", "s"}}
	old := processArgv
	processArgv = func(pid int) ([]string, error) {
		reads[pid]++
		if a, ok := argv[pid]; ok {
			return a, nil
		}
		return nil, errors.New("no such process")
	}
	t.Cleanup(func() { processArgv = old })

	now := time.Now()
	var nilTurns *hooks.Turns
	if nilTurns.CanBypass("s") {
		t.Fatal("a node without hook state says a session can bypass")
	}
	h := newHookTurns()
	if h.CanBypass("s") {
		t.Fatal("no hook yet: unknown is false")
	}
	h.Agent("s", 100, "linux:7", now)
	h.Prompt("s", now)
	h.Agent("s", 100, "linux:7", now.Add(time.Second)) // every hook names it again
	if !h.CanBypass("s") || reads[100] != 1 {
		t.Fatalf("started with the flag: canBypass %v after %d reads, want true after 1", h.CanBypass("s"), reads[100])
	}
	h.Agent("s", 200, "linux:9", now) // resumed in a claude without it
	if h.CanBypass("s") || reads[200] != 1 {
		t.Fatalf("resumed without the flag: canBypass %v after %d reads", h.CanBypass("s"), reads[200])
	}
	h.Agent("s", 300, "", now) // a claude whose arguments cannot be read
	if h.CanBypass("s") {
		t.Fatal("unreadable arguments count as the flag")
	}

	n := assistantNode(t)
	n.hooks = newHookTurns()
	n.hooks.Agent("a", 100, "linux:7", now)
	n.hooks.Agent("b", 200, "linux:9", now)
	for id, want := range map[string]bool{"a": true, "b": false, "c": false} {
		s := proto.Session{SessionID: id, Cwd: "/work/app"}
		n.decorate(&s)
		if s.BypassAvailable != want {
			t.Errorf("session %s listed with bypass_available %v, want %v", id, s.BypassAvailable, want)
		}
	}
}
