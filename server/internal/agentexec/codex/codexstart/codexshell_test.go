package codexstart

import (
	"runtime"
	"strings"
	"testing"
)

func TestCodexShellRestoresAssistantBinAfterStartupFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script")
	}
	script := CodexShell("codex", "app-server")
	if !strings.Contains(script, `if [[ -n "${PERSONA_ASSISTANT_BIN:-}" ]]; then`) ||
		!strings.Contains(script, `export PATH="$PERSONA_ASSISTANT_BIN${PATH:+:$PATH}"`) {
		t.Fatalf("Codex shell does not restore the assistant bin:\n%s", script)
	}
}

func TestPowerShellAssistantRestoresPathBeforeModelRouting(t *testing.T) {
	if !strings.Contains(PowerShellAssistantPathPrelude, `$env:PATH = "$env:PERSONA_ASSISTANT_BIN;$env:PATH"`) ||
		!strings.HasPrefix(PowerShellCodexPrelude, PowerShellAssistantPathPrelude) ||
		strings.Contains(PowerShellAssistantPathPrelude, "function codex") {
		t.Fatal("custom and managed launchers must restore PATH independently of model routing")
	}
}
