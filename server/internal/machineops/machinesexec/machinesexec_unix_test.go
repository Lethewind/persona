//go:build !windows

package machinesexec_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/machineops/machinesexec"
)

func TestMachinesExecArgvAndCommand(t *testing.T) {
	// 1. argv runs directly without shell expansion: "$HOME" must stay literal.
	raw, _ := json.Marshal(wire.MachinesExecParams{
		MachineID: "local",
		Argv:      []string{"/bin/echo", "$HOME", "hello"},
	})
	res, err := machinesexec.Run(context.Background(), raw, "", "")
	if err != nil {
		t.Fatalf("argv machinesExec: %v", err)
	}
	if res.ExitCode != 0 || strings.TrimSpace(res.Output) != "$HOME hello" || res.Truncated || res.TimedOut || res.Cancelled {
		t.Fatalf("unexpected argv result: %+v", res)
	}

	// 2. command executes through /bin/sh -c and merges stdout + stderr.
	raw, _ = json.Marshal(wire.MachinesExecParams{
		MachineID: "local",
		Command:   `echo out-line; echo err-line >&2; exit 7`,
	})
	res, err = machinesexec.Run(context.Background(), raw, "", "")
	if err != nil {
		t.Fatalf("command machinesExec: %v", err)
	}
	if res.ExitCode != 7 || !strings.Contains(res.Output, "out-line") || !strings.Contains(res.Output, "err-line") {
		t.Fatalf("unexpected command result: %+v", res)
	}
}

func TestMachinesExecTruncationAndProcessTreeKill(t *testing.T) {
	// Output truncation at max_output_bytes.
	raw, _ := json.Marshal(wire.MachinesExecParams{
		MachineID:      "local",
		Command:        `head -c 4096 /dev/zero | tr '\0' 'A'`,
		MaxOutputBytes: 128,
	})
	res, err := machinesexec.Run(context.Background(), raw, "", "")
	if err != nil {
		t.Fatalf("truncation machinesExec: %v", err)
	}
	if res.ExitCode != 0 || !res.Truncated || len(res.Output) != 128 || res.Output != strings.Repeat("A", 128) {
		t.Fatalf("unexpected truncation result: exit=%d truncated=%v len=%d", res.ExitCode, res.Truncated, len(res.Output))
	}

	// Timeout kills the entire process group, including backgrounded child processes (no orphans).
	pidFile := t.TempDir() + "/child.pid"
	raw, _ = json.Marshal(wire.MachinesExecParams{
		MachineID: "local",
		Command:   `sleep 30 & echo $! > "` + pidFile + `"; wait`,
		TimeoutMs: 350,
	})
	start := time.Now()
	res, err = machinesexec.Run(context.Background(), raw, "", "")
	if err != nil {
		t.Fatalf("timeout machinesExec: %v", err)
	}
	if !res.TimedOut {
		t.Fatalf("expected timed_out=true, got %+v", res)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("timeout took too long (%v); child likely orphaned", elapsed)
	}
	pidBytes, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("read child pid file: %v", err)
	}
	childPID, err := strconv.Atoi(strings.TrimSpace(string(pidBytes)))
	if err != nil || childPID <= 0 {
		t.Fatalf("bad child pid %q: %v", string(pidBytes), err)
	}
	// The kernel reaps the killed process group shortly after the call returns.
	for deadline := time.Now().Add(2 * time.Second); !errors.Is(syscall.Kill(childPID, 0), syscall.ESRCH); {
		if time.Now().After(deadline) {
			t.Fatalf("child pid %d survived the process group kill", childPID)
		}
		runtime.Gosched()
	}
}
