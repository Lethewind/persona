//go:build !node_shard || node_host

package node

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestHerdrRestoreOutsideWindowsIgnoresDefaultShell(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the restore shell on Windows is herdr's default_shell")
	}
	withPaneShell(t, "/bin/zsh")
	withPowerShellTestBash(t)
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[terminal]\ndefault_shell = \"pwsh\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HERDR_CONFIG_PATH", path)
	n, home := testNode(t)
	n.dir = filepath.Join(home, ".persona")
	argv, ok := n.claudeResumeArgv(claudeLaunch{Launcher: "claude"}, startID)
	want := inAgentEnv(n.dir, "HERDR_AGENT=claude claude --resume "+startID+" --mcp-config "+filepath.Join(n.dir, "mcp.json")+
		" --allowedTools "+ownToolsRule, dquote)
	if !ok || !reflect.DeepEqual(argv, []string{"eval", want}) {
		t.Fatalf("resume_argv = %q, %v, want eval %q", argv, ok, want)
	}
}

func TestWindowsHerdrRestorePowerShellCursor(t *testing.T) {
	withWindowsRestore(t, "pwsh.exe")
	n := &Node{dir: t.TempDir(), home: t.TempDir()}
	argv, ok := n.agentResumeArgv(agentLaunch{Agent: cursorAgent, Model: "gpt 5"}, startID)
	if !ok || len(argv) != 2 || argv[0] != "." {
		t.Fatalf("resume_argv = %q, %v", argv, ok)
	}
	script, err := os.ReadFile(argv[1])
	if err != nil {
		t.Fatalf("read resume script: %v", err)
	}
	if !strings.Contains(string(script), "cursor-agent --model 'gpt 5' --trust") {
		t.Fatalf("resume script = %q, want cursor-agent --model 'gpt 5' --trust", string(script))
	}
}
