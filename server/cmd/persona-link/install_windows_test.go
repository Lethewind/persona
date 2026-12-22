package main

import (
	"bytes"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/osproc"
)

// Stopping the scheduled task need not release every image: a session host can outlive the supervisor.
func TestInstallTaskOverRunningPrograms(t *testing.T) {
	f, registered := newWindowsEnv(t)
	*registered = true
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	running := make(map[string]int)
	for _, dst := range []string{f.binPath(), f.nodeBin(), f.serviceExePath()} {
		if err := copyExecutable(self, dst); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(dst, "-test.run=^TestSupervisorHelper$")
		cmd.Env = append(os.Environ(), "SUPERVISE_TEST_ROLE=sleep")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		running[dst] = cmd.Process.Pid
	}

	// Use the fake release's console image for both the link and the node.
	from, err := f.exe()
	if err != nil {
		t.Fatal(err)
	}
	if err := installTask(f.env, true, false, from, nil); err != nil {
		t.Fatal(err)
	}
	if xml, err := readUTF16(f.taskFile()); err != nil || !strings.Contains(xml, "<Arguments>supervise</Arguments>") {
		t.Fatalf("expected a task with the node enabled: %v\n%s", err, f.out)
	}
	for dst, pid := range running {
		if !osproc.Alive(pid) {
			t.Errorf("old process for %s exited", dst)
		}
		want := peSubsystemConsole
		if dst == f.serviceExePath() {
			want = peSubsystemGUI
		}
		if got, err := os.ReadFile(dst); err != nil || !bytes.Equal(got, fakePE(uint16(want))) {
			t.Errorf("wrong image at %s, err=%v", dst, err)
		}
	}
}
