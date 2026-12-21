package assistant

import (
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestTUIArgsDropPrintFlagsAndCarryTheStartModes(t *testing.T) {
	print := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		"--include-partial-messages", "--append-system-prompt", "be kind", "--settings", "{}", "--session-id", "s1"}
	full := WithStartModes(print, "acceptEdits", "high")
	got := TUIArgs(full)
	want := []string{"--append-system-prompt", "be kind", "--settings", "{}", "--session-id", "s1",
		"--permission-mode", "acceptEdits", "--effort", "high"}
	if !slices.Equal(got, want) {
		t.Fatalf("tui args %q", got)
	}
	if !slices.Contains(full, "-p") || !slices.Contains(full, "--effort") {
		t.Fatalf("the print-mode fallback lost its flags or modes: %q", full)
	}
	if got := WithStartModes([]string{"--permission-mode", "bypassPermissions"}, "bypassPermissions", "auto"); len(got) != 2 {
		t.Fatalf("a mode already given or auto effort was added again: %q", got)
	}
}

func TestTUIScriptQuotesEveryArgument(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the pane script is run by /bin/sh")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	args := []string{"printf", `%s|`, "it's", `$HOME`, "a b", "`id`", "", "line\nbreak"}
	out, err := exec.Command(sh, "-c", TUIScript(args, "", false)).Output()
	if err != nil {
		t.Fatal(err)
	}
	if want := "it's|$HOME|a b|`id`||line\nbreak|"; string(out) != want {
		t.Fatalf("got %q, want %q", out, want)
	}
}

func TestTUIScriptPWDLines(t *testing.T) {
	script := TUIScript([]string{"claude"}, "/tmp/a b", true)
	if !strings.Contains(script, "export PWD='/tmp/a b'\n") {
		t.Fatalf("PWD line missing/incorrect:\n%s", script)
	}
	if !strings.HasSuffix(script, "exec 'claude'\n") {
		t.Fatalf("exec line missing:\n%s", script)
	}
	without := TUIScript([]string{"claude"}, "", false)
	if !strings.Contains(without, "unset PWD\n") {
		t.Fatalf("PWD should be unset:\n%s", without)
	}
}
