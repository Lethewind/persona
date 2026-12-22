package main

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func TestNodeStatusRefusesInvalidArgs(t *testing.T) {
	f := newFakeEnv(t)
	compatSeed(t, f.nodeUnitPath(), nodeUnitFile(f.personadBin(), f.nodeLog()))
	compatSeed(t, f.personadBin(), "daemon")
	for _, args := range [][]string{
		{"status", "--bogus"},
		{"status", "extra"},
		{"status", "--json", "--bogus"},
	} {
		f.out.Reset()
		f.calls = nil
		err := nodeCmd(f.env, args)
		if !errors.Is(err, errUsage) {
			t.Fatalf("%q: got err %v, want errUsage", args, err)
		}
		if f.out.Len() != 0 || len(f.calls) != 0 {
			t.Fatalf("%q: unexpected output %q or calls %q", args, f.out.String(), f.calls)
		}
	}
	if err := nodeCmd(f.env, []string{"status", "--json"}); err != nil {
		t.Fatalf("status --json: %v", err)
	}
}

func TestNodeInstallRetriesBootstrapAndRollsBackOnFailure(t *testing.T) {
	t.Run("macos_retries_transient_bootstrap_after_bootout", func(t *testing.T) {
		f := newFakeEnv(t)
		f.goos = "darwin"
		f.uid = 501
		compatSeed(t, f.personadBin(), "daemon")
		bootstraps := 0
		f.onCommand = func(call string) (string, error) {
			if strings.HasPrefix(call, "launchctl bootstrap ") {
				bootstraps++
				if bootstraps < 3 {
					return "Bootstrap failed: 5: Input/output error", errors.New("exit 5")
				}
			}
			return "", nil
		}
		if err := nodeInstall(f.env, ""); err != nil {
			t.Fatalf("nodeInstall failed on transient launchctl bootstrap error: %v", err)
		}
		if bootstraps != 3 {
			t.Fatalf("launchctl bootstrap attempts = %d, want 3", bootstraps)
		}
		if !fileExists(f.nodePlistPath()) {
			t.Fatalf("expected plist at %s after successful install", f.nodePlistPath())
		}
	})

	t.Run("macos_removes_plist_on_persistent_bootstrap_failure_so_retry_registers", func(t *testing.T) {
		f := newFakeEnv(t)
		f.goos = "darwin"
		f.uid = 501
		compatSeed(t, f.personadBin(), "daemon")
		failBootstrap := true
		bootstraps := 0
		f.onCommand = func(call string) (string, error) {
			if strings.HasPrefix(call, "launchctl bootstrap ") {
				bootstraps++
				if failBootstrap {
					return "Bootstrap failed: 5: Input/output error", errors.New("exit 5")
				}
			}
			return "", nil
		}
		if err := nodeInstall(f.env, ""); err == nil {
			t.Fatal("expected nodeInstall to fail when launchctl bootstrap persistently fails")
		}
		if _, err := os.Stat(f.nodePlistPath()); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("failed nodeInstall left unloaded plist at %s (stat err = %v)", f.nodePlistPath(), err)
		}
		failBootstrap = false
		beforeRetry := bootstraps
		if err := nodeInstall(f.env, ""); err != nil {
			t.Fatalf("retry nodeInstall failed: %v", err)
		}
		if bootstraps == beforeRetry {
			t.Fatal("retry nodeInstall skipped launchctl bootstrap")
		}
		if !fileExists(f.nodePlistPath()) {
			t.Fatalf("expected plist at %s after retry", f.nodePlistPath())
		}
	})

	t.Run("linux_removes_unit_on_systemctl_failure_so_retry_enables", func(t *testing.T) {
		f := newFakeEnv(t)
		compatSeed(t, f.personadBin(), "daemon")
		failEnable := true
		enables := 0
		f.onCommand = func(call string) (string, error) {
			if strings.Contains(call, "enable --now") {
				enables++
				if failEnable {
					return "Failed to enable unit", errors.New("exit 1")
				}
			}
			return "", nil
		}
		if err := nodeInstall(f.env, ""); err == nil {
			t.Fatal("expected nodeInstall to fail when systemctl enable --now fails")
		}
		if _, err := os.Stat(f.nodeUnitPath()); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("failed nodeInstall left unregistered unit at %s (stat err = %v)", f.nodeUnitPath(), err)
		}
		failEnable = false
		if err := nodeInstall(f.env, ""); err != nil {
			t.Fatalf("retry nodeInstall failed: %v", err)
		}
		if enables != 2 {
			t.Fatalf("systemctl enable --now attempts = %d, want 2", enables)
		}
		if !fileExists(f.nodeUnitPath()) {
			t.Fatalf("expected unit at %s after retry", f.nodeUnitPath())
		}
	})

	t.Run("linux_disables_unit_before_removing_when_enable_now_fails", func(t *testing.T) {
		f := newFakeEnv(t)
		compatSeed(t, f.personadBin(), "daemon")
		disableCalled := false
		unitPresentAtDisable := false
		f.onCommand = func(call string) (string, error) {
			if strings.Contains(call, "enable --now") {
				return "Job for personad-node.service failed.", errors.New("exit 1")
			}
			if call == "systemctl --user disable --now "+nodeUnitName {
				disableCalled = true
				unitPresentAtDisable = fileExists(f.nodeUnitPath())
			}
			return "", nil
		}
		if err := nodeInstall(f.env, ""); err == nil {
			t.Fatal("expected nodeInstall to fail when systemctl enable --now fails")
		}
		if !disableCalled {
			t.Fatalf("expected rollback to run systemctl --user disable --now %s; calls = %q", nodeUnitName, f.calls)
		}
		if !unitPresentAtDisable {
			t.Fatal("rollback removed unit file before running systemctl disable --now")
		}
		wantOrder := []string{
			"systemctl --user daemon-reload",
			"systemctl --user enable --now " + nodeUnitName,
			"systemctl --user disable --now " + nodeUnitName,
			"systemctl --user daemon-reload",
		}
		got := strings.Join(f.calls, "\n")
		want := strings.Join(wantOrder, "\n")
		if !strings.HasSuffix(got, want) {
			t.Fatalf("unexpected rollback call order:\ngot:\n%s\nwant suffix:\n%s", got, want)
		}
		if _, err := os.Stat(f.nodeUnitPath()); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("failed nodeInstall left unit at %s (stat err = %v)", f.nodeUnitPath(), err)
		}
	})

	t.Run("linux_does_not_disable_when_initial_daemon_reload_fails", func(t *testing.T) {
		f := newFakeEnv(t)
		compatSeed(t, f.personadBin(), "daemon")
		reloads := 0
		f.onCommand = func(call string) (string, error) {
			if call == "systemctl --user daemon-reload" {
				reloads++
				if reloads == 1 {
					return "Failed to reload daemon", errors.New("exit 1")
				}
			}
			return "", nil
		}
		if err := nodeInstall(f.env, ""); err == nil {
			t.Fatal("expected nodeInstall to fail when daemon-reload fails")
		}
		for _, call := range f.calls {
			if strings.Contains(call, "disable") {
				t.Fatalf("unexpected disable call when enable never ran: %q", f.calls)
			}
		}
		if _, err := os.Stat(f.nodeUnitPath()); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("failed nodeInstall left unit at %s (stat err = %v)", f.nodeUnitPath(), err)
		}
	})
}
