//go:build !windows

package osproc

import (
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// Alive counts another user's process (init), AliveMine does not: a pid this user wrote down that init now has is a
// reused one (#2141). Both see this process, neither a pid that does not exist.
func TestAliveMineIsThisUsersProcesses(t *testing.T) {
	if !AliveMine(os.Getpid()) || !Alive(os.Getpid()) {
		t.Fatal("this process is not alive")
	}
	if AliveMine(0) || AliveMine(-1) {
		t.Fatal("pid 0 / -1 (the process group, every process) counted")
	}
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if AliveMine(cmd.Process.Pid) {
		t.Fatalf("a reaped child %d counted", cmd.Process.Pid)
	}
	if os.Geteuid() == 0 {
		t.Skip("root may signal every process: no other user's process to tell apart")
	}
	if !Alive(1) {
		t.Skip("init is not visible here (a PID namespace without it)")
	}
	if AliveMine(1) {
		t.Fatal("init (another user's process) counted as this user's")
	}
}

func TestStopGroupTakesTheChildren(t *testing.T) {
	cmd := exec.Command("sh", "-c", "sleep 30 & echo $!; wait")
	cmd.SysProcAttr = GroupAttr()
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var child int
	if _, err := fmt.Fscan(out, &child); err != nil {
		t.Fatal(err)
	}
	if !Alive(child) {
		t.Fatal("child not running")
	}
	if err := StopGroup(cmd.Process.Pid, true); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	deadline := time.Now().Add(2 * time.Second)
	for Alive(child) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if Alive(child) {
		t.Fatal("StopGroup left the shell's child running")
	}
}

// SessionGroupAttr puts the child in a session (and so a process group) of its own, with no controlling terminal,
// and StopGroup still ends it (#3265).
// A child a node starts itself and the conversation a runner hosts both lead a session and group of their own.
func TestSessionGroupAttrHasItsOwnSession(t *testing.T) {
	for name, attr := range map[string]func() *syscall.SysProcAttr{"SessionGroupAttr": SessionGroupAttr, "HostedChildAttr": HostedChildAttr} {
		t.Run(name, func(t *testing.T) {
			cmd := exec.Command("sleep", "30")
			cmd.SysProcAttr = attr()
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			pid := cmd.Process.Pid
			// golang.org/x/sys/unix: Linux's syscall package has no Getsid.
			if sid, err := unix.Getsid(pid); err != nil || sid != pid {
				t.Fatalf("session %d (%v), want the child's own %d", sid, err, pid)
			}
			if pgid, err := syscall.Getpgid(pid); err != nil || pgid != pid {
				t.Fatalf("process group %d (%v), want the child's own %d", pgid, err, pid)
			}
			if err := StopGroup(pid, true); err != nil {
				t.Fatal(err)
			}
			if err := cmd.Wait(); err == nil {
				t.Fatal("StopGroup did not end it")
			}
		})
	}
}

// A group that keeps forking can keep a child through one SIGKILL to the group on macOS (one forked while it is
// delivered); SweepGroup leaves it empty (#5942).
func TestSweepGroupLeavesNothing(t *testing.T) {
	for round := 0; round < 10; round++ {
		cmd := exec.Command("/bin/sh", "-c", `while :; do sleep 30 & sleep 0.01; done`)
		cmd.SysProcAttr = GroupAttr()
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		go func() { _ = cmd.Wait() }()
		pid := cmd.Process.Pid
		time.Sleep(50 * time.Millisecond)
		_ = StopGroup(pid, true)
		if !SweepGroup(pid, 2*time.Second) {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			t.Fatalf("round %d: the group still has processes after the sweep", round)
		}
		if err := syscall.Kill(-pid, 0); err != syscall.ESRCH {
			t.Fatalf("round %d: kill(-group, 0) = %v, want ESRCH", round, err)
		}
	}
}

func TestGroupSignalsRejectPIDOne(t *testing.T) {
	// Intercept every group signal, even if a guard regresses.
	original := groupKill
	t.Cleanup(func() { groupKill = original })
	calls := 0
	groupKill = func(int, syscall.Signal) error {
		calls++
		return syscall.ESRCH
	}

	for _, force := range []bool{false, true} {
		if err := StopGroup(1, force); err != syscall.EINVAL {
			t.Errorf("StopGroup(1, %v) = %v, want EINVAL", force, err)
		}
		if err := StopSession(1, force); err != syscall.EINVAL {
			t.Errorf("StopSession(1, %v) = %v, want EINVAL", force, err)
		}
	}
	if !SweepGroup(1, 20*time.Millisecond) {
		t.Error("SweepGroup(1, 20ms) = false, want true")
	}
	if calls != 0 {
		t.Errorf("group signal calls = %d, want 0", calls)
	}
	if !validGroupPID(2) || !validGroupPID(math.MaxInt32) {
		t.Error("valid group ID boundary rejected")
	}
}

func TestInvalidPIDGuardsHelper(t *testing.T) {
	if os.Getenv("OSPROC_INVALID_PID_HELPER") == "" {
		t.Skip("helper process only")
	}
	check := []int{0}
	if math.MaxInt > math.MaxInt32 {
		shift32 := int64(1) << 32
		check = append(check, int(shift32))
	}
	for _, pid := range check {
		if err := StopGroup(pid, true); !errors.Is(err, syscall.EINVAL) {
			t.Fatalf("StopGroup(%d, true) = %v, want EINVAL", pid, err)
		}
		if err := StopSession(pid, true); !errors.Is(err, syscall.EINVAL) {
			t.Fatalf("StopSession(%d, true) = %v, want EINVAL", pid, err)
		}
		if err := Kill(pid); !errors.Is(err, syscall.EINVAL) {
			t.Fatalf("Kill(%d) = %v, want EINVAL", pid, err)
		}
		if !SweepGroup(pid, 20*time.Millisecond) {
			t.Fatalf("SweepGroup(%d, 20ms) = false, want true", pid)
		}
	}
}

func TestInvalidPIDGuards(t *testing.T) {
	// Probe invalid selectors with signal zero. Never send a real signal to
	// a broadcast selector, even if a future change removes a guard.
	invalid := []int{0, -1, math.MinInt32, math.MinInt}
	if math.MaxInt > math.MaxInt32 {
		wrap := int64(1) << 32
		invalid = append(invalid, math.MaxInt, int(wrap), int(-wrap), int(wrap-1), int(-wrap-1))
	}
	for _, pid := range invalid {
		if Alive(pid) {
			t.Errorf("Alive(%d) = true, want false", pid)
		}
		if AliveMine(pid) {
			t.Errorf("AliveMine(%d) = true, want false", pid)
		}
	}
	if t.Failed() {
		return
	}

	// Preserve negative-pgid liveness polling (used by node/secretrun.go).
	groupCmd := exec.Command("sleep", "30")
	groupCmd.SysProcAttr = GroupAttr()
	if err := groupCmd.Start(); err != nil {
		t.Fatal(err)
	}
	group := groupCmd.Process.Pid
	groupReaped := make(chan struct{})
	go func() {
		_ = groupCmd.Wait()
		close(groupReaped)
	}()
	t.Cleanup(func() {
		_ = StopGroup(group, true)
		<-groupReaped
	})
	if !Alive(-group) {
		t.Fatalf("Alive(-%d) = false for live process group, want true", group)
	}
	if err := StopGroup(group, true); err != nil {
		t.Fatalf("StopGroup(%d, true) = %v", group, err)
	}
	if !SweepGroup(group, 2*time.Second) {
		t.Fatalf("SweepGroup(%d, 2s) = false", group)
	}
	<-groupReaped
	if Alive(-group) {
		t.Fatalf("Alive(-%d) = true after group termination and wait, want false", group)
	}

	// Isolated helper in its own process group ensures pid==0 guards do not signal self group.
	helper := exec.Command(os.Args[0], "-test.run=^TestInvalidPIDGuardsHelper$")
	helper.SysProcAttr = GroupAttr()
	helper.Env = append(os.Environ(), "OSPROC_INVALID_PID_HELPER=1")
	if out, err := helper.CombinedOutput(); err != nil {
		t.Fatalf("helper failed: %v\n%s", err, out)
	}

	// Negative-PID targeting protection: StopGroup(-p, true) and Kill(-p) must not signal p.
	decoy := exec.Command("sleep", "30")
	decoy.SysProcAttr = SessionGroupAttr()
	if err := decoy.Start(); err != nil {
		t.Fatal(err)
	}
	p := decoy.Process.Pid
	t.Cleanup(func() {
		_ = Kill(p)
		_ = decoy.Wait()
	})
	// If truncated, each selector below can only address our own test
	// process or its private group. Use both signs and both signal modes.
	selectors := []int{-p}
	if math.MaxInt > math.MaxInt32 {
		wrap := int64(1) << 32
		selectors = append(selectors, int(wrap)+p, int(wrap)-p, -int(wrap)+p, -int(wrap)-p)
	}
	for _, pid := range selectors {
		for _, force := range []bool{false, true} {
			if err := StopGroup(pid, force); !errors.Is(err, syscall.EINVAL) {
				t.Fatalf("StopGroup(%d, %v) = %v, want EINVAL", pid, force, err)
			}
			if err := StopSession(pid, force); !errors.Is(err, syscall.EINVAL) {
				t.Fatalf("StopSession(%d, %v) = %v, want EINVAL", pid, force, err)
			}
		}
		if err := Kill(pid); !errors.Is(err, syscall.EINVAL) {
			t.Fatalf("Kill(%d) = %v, want EINVAL", pid, err)
		}
		if !SweepGroup(pid, 0) || AliveMine(pid) || !Alive(p) {
			t.Fatalf("invalid selector %d affected the live group %d", pid, p)
		}
	}
}
