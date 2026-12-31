//go:build windows

package node

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"github.com/nwverse/persona/server/internal/node/nodekit"
)

// A claude on PATH that is an npm shim (claude.cmd / claude.ps1) still probes as agent claude: the stubs are defined
// before the lookup, so the function wins over the application, as in the zsh/bash probe.
func TestPowerShellProbeStubsShadowAgentOnPath(t *testing.T) {
	ps := powerShell7ForTest(t)
	bin := t.TempDir()
	for _, name := range []string{"claude.cmd", "codex.cmd"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("@echo off\r\necho real %~n0 ran\r\nexit /b 9\r\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, name := range []string{"claude", "codex"} {
		out, err := exec.Command(ps, "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", mprobe.Script(name, "--version")).Output()
		if err != nil {
			t.Fatalf("%s: %v %s", name, err, out)
		}
		p, ok := mprobe.ParseProbe(string(out))
		if !ok || p.Agent != name || p.File != "" || len(p.Args) != 1 || p.Args[0] != "--version" {
			t.Fatalf("%s: probe = %+v, found %v; want agent %s with its argument and no file\n%s", name, p, ok, name, out)
		}
	}
}

// An unset variable read through PowerShell is empty, not "\r" (WriteLine ends the line with CRLF).
func TestPowerShellEnvironmentReadUnsetIsEmpty(t *testing.T) {
	ps := powerShell7ForTest(t)
	const marker = "__PERSONA_LEGACY_PROFILE__"
	t.Setenv("PERSONA_TEST_UNSET_VARIABLE", "")
	os.Unsetenv("PERSONA_TEST_UNSET_VARIABLE")
	out, err := exec.Command(ps, "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", localEnvironmentRead("PERSONA_TEST_UNSET_VARIABLE", marker)).Output()
	if err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if got, found := nodekit.MarkedLine(string(out), marker); !found || got != "" {
		t.Fatalf("value = %q (found %v), want empty; raw %q", got, found, out)
	}
	t.Setenv("PERSONA_TEST_SET_VARIABLE", `C:\Users\example\.claude`)
	out, err = exec.Command(ps, "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", localEnvironmentRead("PERSONA_TEST_SET_VARIABLE", marker)).Output()
	if err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if got, _ := nodekit.MarkedLine(string(out), marker); got != `C:\Users\example\.claude` {
		t.Fatalf("value = %q, want the path without a CR", got)
	}
}
