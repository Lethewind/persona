//go:build !node_shard || node_assistant

package node

import (
	"io"
	"log"

	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func windowsScriptNode(t *testing.T, bin string, managed ...string) *Node {
	t.Helper()
	old := shellScriptGOOS
	shellScriptGOOS = "windows"
	t.Cleanup(func() { shellScriptGOOS = old })
	n := &Node{bin: bin, home: t.TempDir(), dir: t.TempDir(), logger: log.New(io.Discard, "", 0)}
	n.managed.byID = map[string]proto.ManagedLauncher{}
	for _, name := range managed {
		n.managed.byID[name] = proto.ManagedLauncher{Name: name}
	}
	return n
}

func slashed(path string) string { return strings.ReplaceAll(path, `\`, "/") }

func TestAssistantCLICommandWindowsPathsUseForwardSlashes(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows native process boundary")
	}
	for _, profile := range []string{`C:\Users\Example User\profile`, `C:\Users\O'Example\profile`} {
		n := windowsScriptNode(t, `C:\Program Files\Persona\personad.exe`, "work")
		cmd := n.assistantCLICommand("pwsh.exe", "work", n.dir, false, []string{"-p", "arg' $[]"}, []string{"CLAUDE_CONFIG_DIR=" + profile})
		script := strings.Join(cmd.Args, " ")
		for _, part := range []string{"& " + powerShellQuote(n.bin), powerShellQuote(profile), powerShellQuote("arg' $[]")} {
			if !strings.Contains(script, part) {
				t.Errorf("missing %s: %s", part, script)
			}
		}
		if strings.Contains(script, `"$@"`) {
			t.Fatal(script)
		}
	}
}

func TestCodexAssistantPowerShellPath(t *testing.T) {
	line := powerShellCodexCommand("custom app-server", nil, false)
	if !strings.Contains(line, "$env:PERSONA_ASSISTANT_BIN") || !strings.HasSuffix(line, "custom app-server") || strings.Contains(line, "function codex") {
		t.Fatal(line)
	}
}

func TestCodexAssistantCommandWindowsPathsUseForwardSlashes(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows native process boundary")
	}
	n := windowsScriptNode(t, `C:\Program Files\Persona\personad.exe`, "box")
	cmd := n.codexAssistantCommand("pwsh.exe", "box", []string{"--listen", "stdio://", "a' $[]"})
	script := strings.Join(cmd.Args, " ")
	custom := n.codexAssistantCommand("pwsh.exe", "custom", nil)
	if !strings.Contains(strings.Join(custom.Args, " "), "$env:PERSONA_ASSISTANT_BIN") {
		t.Fatal("custom launcher lost the assistant PATH")
	}
	if !strings.Contains(script, "& "+powerShellQuote(n.bin)+" launch 'box' app-server") || !strings.Contains(script, powerShellQuote("a' $[]")) || strings.Contains(script, `"$@"`) {
		t.Fatal(script)
	}
}

func TestAgentModelsCommandWindowsPathsUseForwardSlashes(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows native process boundary")
	}
	n := windowsScriptNode(t, `C:\Program Files\Persona\personad.exe`, "box")
	cmd, err := n.agentModelsCommand(t.Context(), "box", "codex", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(cmd.Args, []string{n.bin, "launch", "box", "app-server"}) {
		t.Fatal(cmd.Args)
	}
	start := `C:\Users\O'Example\profile`
	n.claudeStartDir.Store(&start)
	cmd, err = n.agentModelsCommand(t.Context(), "claude", "claude", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(cmd.Args, " "), powerShellQuote(start)) {
		t.Fatal(cmd.Args)
	}
}

func TestScriptPathsUnchangedOffWindows(t *testing.T) {
	old := shellScriptGOOS
	shellScriptGOOS = "linux"
	defer func() { shellScriptGOOS = old }()
	for _, value := range []string{`/home/a\b/O'profile`, `/opt/a\b/personad`} {
		if got := scriptPath(value); got != shellQuote(value) {
			t.Errorf("%s", got)
		}
	}
}

func TestScriptPathWindowsQuoting(t *testing.T) {
	old := shellScriptGOOS
	shellScriptGOOS = "windows"
	defer func() { shellScriptGOOS = old }()
	for _, value := range []string{`C:\Persona\personad.exe`, `C:\Program Files\Persona`, `C:\Users\O'Example\profile`, `C:\Users\O'Ex$am"p!e`} {
		if got := scriptPath(value); got != powerShellQuote(value) {
			t.Errorf("%q: %s", value, got)
		}
	}
}

func TestLauncherInDirScriptWindowsPaths(t *testing.T) {
	const bin = `C:\Program Files\Persona\personad.exe`
	const dir = `C:\Users\O'Example\auth`
	settings := dir + `\settings.json`
	n := windowsScriptNode(t, bin, "work")
	script := n.launcherInDirScript("work", dir, scriptSettingsFlag(settings)+" auth status --json")
	if runtime.GOOS == "windows" {
		for _, part := range []string{"Set-Location -LiteralPath " + powerShellQuote(dir), "& " + powerShellQuote(bin) + " launch 'work'", "--settings " + powerShellQuote(settings)} {
			if !strings.Contains(script, part) {
				t.Errorf("missing %s: %s", part, script)
			}
		}
		return
	}
	if !strings.Contains(script, " </dev/null") {
		t.Fatal(script)
	}
}

func TestScannedConfigDirsWindowsAreOneDirectory(t *testing.T) {
	old := claudeScanGOOS
	claudeScanGOOS = "windows"
	t.Cleanup(func() { claudeScanGOOS = old })
	const native = `C:\Users\Example User\.persona\profiles\claude`
	n := &Node{home: t.TempDir(), paths: map[string]string{}, cdirs: newClaudeDirs()}
	scanned := map[int]procEnv{1: {ConfigDir: native}, 2: {ConfigDir: slashed(native)}}
	if runtime.GOOS == "windows" {
		scanned[3] = procEnv{ConfigDir: slashed(native) + "/"}
	}
	n.cdirs.scan = func() map[int]procEnv { return scanned }
	n.refreshClaudeDirs()
	if !slices.Equal(n.cdirs.found, []string{native}) {
		t.Fatalf("found %q, want only %q", n.cdirs.found, native)
	}
	if got := scannedConfigDir("darwin", "/Users/a/b/"); got != "/Users/a/b/" {
		t.Fatalf("off Windows the directory changed: %q", got)
	}
}
