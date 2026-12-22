//go:build !windows

package node

import (
	"bufio"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

// --- W10-1e3 assistant cluster shared helpers (Refs #33387) ---
// Moved from assistant*/guest* shard-tagged test files so every shard compiles them.

// connectionEndProcs starts, as a node without a resident keeper runs them, a conversation that ignores SIGTERM, one
// that ends on it, and a warm spare.
func connectionEndProcs(t *testing.T, n *Node) (stubborn, polite, spare *assistantProc) {
	t.Helper()
	k := newAssistantKeeper() // keptShell's bookkeeping only: n has no keeper
	stubborn = keptShell(t, k, "11111111-2222-3333-4444-000000000031", `trap '' TERM; echo ready; exec sleep 60`)
	polite = keptShell(t, k, "11111111-2222-3333-4444-000000000032", `echo ready; exec cat`)
	spare = keptShell(t, k, "11111111-2222-3333-4444-000000000033", `echo ready; exec cat`)
	n.mu.Lock()
	n.processes.Register(stubborn.id, "", stubborn)
	n.processes.Register(polite.id, "", polite)
	n.spare = spare
	n.mu.Unlock()
	return stubborn, polite, spare
}

// allExited fails unless every process in procs has exited.
func allExited(t *testing.T, what string, procs ...*assistantProc) {
	t.Helper()
	for _, p := range procs {
		select {
		case <-p.exited:
		default:
			t.Errorf("%s: %s still running", what, p.id)
		}
	}
}

func resultText(r proto.ToolResult) string {
	if len(r.Content) == 0 {
		return ""
	}
	return r.Content[0].Text
}

// killPidFileAtCleanup kills the pid the script writes to pidFile when the test ends, even one that failed before
// reading it.
func killPidFileAtCleanup(t *testing.T, pidFile string) {
	t.Cleanup(func() {
		if b, err := os.ReadFile(pidFile); err == nil {
			if pid, _ := strconv.Atoi(strings.TrimSpace(string(b))); pid > 0 {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
}

// keptShell starts script under /bin/sh as a kept conversation's process, leading its own process group as
// spawnClaude's does, and returns once the script has printed its first line (whatever it set up is in place).
func keptShell(t *testing.T, k *assistantKeeper, id, script string) *assistantProc {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.SysProcAttr = osproc.GroupAttr()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := bufio.NewReader(stdout).ReadString('\n'); err != nil {
		_ = osproc.StopGroup(cmd.Process.Pid, true)
		_ = cmd.Wait()
		t.Fatalf("%s did not start: %v", id, err)
	}
	p := &assistantProc{id: id, agent: "claude", cmd: cmd, stdin: stdin, exited: make(chan struct{}), born: time.Now()}
	go func() { _ = cmd.Wait(); close(p.exited) }()
	t.Cleanup(func() {
		if p.alive() {
			_ = osproc.StopGroup(cmd.Process.Pid, true)
		}
		select {
		case <-p.exited:
		case <-time.After(10 * time.Second):
			t.Errorf("%s still running after SIGKILL", id)
		}
	})
	k.registerSession(p)
	return p
}

// shortenKeeperStop sets stopAll's waits for one test.
func shortenKeeperStop(t *testing.T, grace, kill time.Duration) {
	oldGrace, oldKill := keeperStopGrace, keeperKillWait
	keeperStopGrace, keeperKillWait = grace, kill
	t.Cleanup(func() { keeperStopGrace, keeperKillWait = oldGrace, oldKill })
}

// --- W10-1e5 codex cluster shared helpers (Refs #33387) ---
// Moved, not copied, from codex* shard-tagged test files so every shard compiles them.

// listenFakeCodexBus serves a fake App bus where the App on macOS does: a socket in the home's ipc directory.
func listenFakeCodexBus(t *testing.T) (home string, l net.Listener) {
	t.Helper()
	// A short path: a unix socket path over ~104 bytes (macOS's t.TempDir()) cannot be bound.
	root, err := os.MkdirTemp("/tmp", codexhome.TempFixturePrefix("cxbus"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	home = filepath.Join(root, ".codex")
	os.MkdirAll(filepath.Join(home, "ipc"), 0o700)
	l, err = net.Listen("unix", codexDesktopSocket(home))
	if err != nil {
		t.Fatal(err)
	}
	return home, l
}

// noFakeCodexBus: no bus is served where the test looks (each test home has its own socket path).
func noFakeCodexBus(t *testing.T) {
	t.Helper()
	old := codexDesktopQueueCLI
	codexDesktopQueueCLI = func(string) string { return "" }
	t.Cleanup(func() { codexDesktopQueueCLI = old })
}
