//go:build !node_shard || node_host

package node

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/herdr"
)

func TestFakeHerdrStartFileCommand(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "node's ‘work’ directory")
	const directPath = "/tmp/start.json"
	const direct = "personad codex-start " + directPath
	codexFile := filepath.Join(dir, "launch arguments.json")
	command := "& " + powerShellQuote(filepath.Join(dir, "personad.exe")) + " codex-start " + powerShellQuote(codexFile)
	const prelude = "$env:PERSONA_AGENT = '1'\n"
	path, _, err := writeStartScriptContent(dir, command, prelude, windowsPowerShellPane)
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := writeStartScriptContent(dir, "& 'claude.exe' --model sonnet", "", windowsPowerShellPane)
	if err != nil {
		t.Fatal(err)
	}
	ordinary := filepath.Join(dir, startScriptPrefix+"ordinary.ps1")
	if err := os.WriteFile(ordinary, []byte("Write-Output 'hello'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newFakeHerdr(t)
	client := &herdr.Client{Socket: f.sock}
	line := powerShellStartLine("", path, "session's ‘anchor’")
	noAnchor := powerShellStartLine("", path, "")
	otherLine := powerShellStartLine("", other, startID)
	ordinaryLine := powerShellStartLine("", ordinary, startID)
	missingLine := powerShellStartLine("", filepath.Join(dir, startScriptPrefix+"missing.ps1"), startID)
	withArgs := noAnchor + " 'argument'"
	for _, tc := range []struct {
		name, input, command, typed, codexPath string
	}{
		{"direct POSIX input", direct, direct, "", directPath},
		{"PowerShell handoff", line, prelude + command, line, codexFile},
		{"PowerShell handoff without anchor", noAnchor, prelude + command, noAnchor, codexFile},
		{"PowerShell start of another agent", otherLine, "& 'claude.exe' --model sonnet", otherLine, ""},
		{"ordinary PowerShell file", ordinaryLine, ordinaryLine, "", ""},
		{"missing PowerShell file", missingLine, missingLine, "", ""},
		{"PowerShell command with arguments", withArgs, withArgs, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.reset()
			if err := client.PaneRun(t.Context(), "w1:p2", tc.input); err != nil {
				t.Fatal(err)
			}
			calls := f.calls()
			if len(calls) != 1 || calls[0].Method != "pane.send_input" {
				t.Fatalf("calls = %v, want one pane.send_input", calls)
			}
			text := str(calls[0].Params["text"])
			if text != tc.command {
				t.Errorf("command = %q, want %q", text, tc.command)
			}
			if got := calls[0].Typed; got != tc.typed {
				t.Errorf("typed = %q, want %q", got, tc.typed)
			}
			if got := codexStartFilePath(text); got != tc.codexPath {
				t.Errorf("Codex start file = %q, want %q", got, tc.codexPath)
			}
		})
	}
}
