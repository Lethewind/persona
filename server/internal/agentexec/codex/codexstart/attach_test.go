package codexstart

import (
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func TestWindowsRemoteLauncher(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows launcher names")
	}
	for _, exe := range []string{`C:\Programs\Codex.EXE`, `C:\npm\codex.cmd`, "codex.bat"} {
		const endpoint = "unix:///example.sock"
		args := terminalArgs(AttachArgs([]string{exe, "--no-alt-screen"}, endpoint, "thread"))
		want := []string{exe, noStartupUpdate, "--remote", endpoint, "--no-alt-screen", "resume", "thread"}
		ep, id := InventoryResume(args, func(v string) bool { return v == "thread" })
		if !slices.Equal(args, want) || !slices.Equal(terminalArgs(args), want) || ep != endpoint || id != "thread" {
			t.Fatalf("launcher and inventory disagree: %q", args)
		}
	}
}

func TestTerminalUpdateDefault(t *testing.T) {
	const endpoint = "unix:///example.sock"
	for _, argv := range [][]string{
		AttachArgs([]string{"codex"}, endpoint, "thread"),
		AttachArgs([]string{filepath.Join("bin", "codex"), "--no-alt-screen"}, endpoint, "thread"),
		{"codex", "resume", "--remote", endpoint, "thread"},
		{"codex", "resume", "--remote=" + endpoint, "thread"},
	} {
		got := terminalArgs(slices.Clone(argv))
		if got[1] != noStartupUpdate || !slices.Equal(got[2:], argv[1:]) || !slices.Equal(terminalArgs(got), got) {
			t.Fatalf("remote argv changed: %q", got)
		}
		if ep, id := AttachedThread(got[1:]); ep != endpoint || id != "thread" {
			t.Fatalf("update inventory lost %q: %q %q", got, ep, id)
		}
	}
	for _, argv := range [][]string{
		{"codex"}, {"codex", "resume", "thread"}, {"codex", "--", "--remote"},
		{"custom-launcher", "--remote", endpoint},
	} {
		if got := terminalArgs(slices.Clone(argv)); !slices.Equal(got, argv) {
			t.Fatalf("changed local route or custom launcher: %q", got)
		}
	}
	for _, argv := range [][]string{
		{"resume", "thread"},
		{noStartupUpdate, "resume", "-remote", endpoint, "thread"},
		{"resume", "--remote", endpoint, "thread", "a prompt"},
		{"resume", "--remote", endpoint, "--remote", "ws://other", "thread"},
		{"--remote", endpoint, "resume", "thread", "a prompt"},
		{"--remote", endpoint, "-c", "model=x", "resume", "thread"},
		{"--remote", endpoint, "--no-alt-screen", "--no-alt-screen", "resume", "thread"},
		{"--remote", endpoint, "resume"},
		{"--remote", endpoint, "thread"},
		{noStartupUpdate, noStartupUpdate, "--remote", endpoint, "resume", "thread"},
		{"--config=model=other", "--remote", endpoint, "resume", "thread"},
		{noStartupUpdate, "--remote", endpoint, "resume", "thread", "prompt"},
		{noStartupUpdate, "--remote", endpoint, "--no-alt-screen", "resume"},
	} {
		if ep, id := AttachedThread(argv); ep != "" || id != "" {
			t.Fatalf("ambiguous resume accepted: %q", argv)
		}
	}
}
