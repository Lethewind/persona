//go:build !node_shard || node_assistant

package node

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestClaudeAssistantPathRespectsShellStartup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX interactive shell")
	}
	for _, shellName := range []string{"bash", "zsh"} {
		t.Run(shellName, func(t *testing.T) {
			shell, err := exec.LookPath(shellName)
			if err != nil {
				t.Skip(err)
			}
			home := t.TempDir()
			raw := filepath.Join(home, "raw")
			configured := filepath.Join(home, "configured ' bin", "lark-cli")
			for _, name := range []string{".bashrc", ".bash_profile", ".zshrc", ".zprofile"} {
				writeFile(t, filepath.Join(home, name), "export PATH="+shellQuote(raw)+":/usr/bin:/bin\n")
			}
			writeExecutable(t, configured, "#!/bin/sh\n")
			writeExecutable(t, filepath.Join(raw, "lark-cli"), "#!/bin/sh\n")
			writeExecutable(t, filepath.Join(raw, "claude"), "#!/bin/sh\ncommand -v ex\ncommand -v lark-cli\n")
			n := codexTestNode(t)
			n.home, n.dir = home, t.TempDir()
			writeFile(t, filepath.Join(home, ".claude", "skills", "example", "scripts", "ex.sh"), "echo gated")
			n.setPolicy(proto.AssistantLark{CLI: &proto.LarkCLI{Bin: configured}, Gates: olGate("example.com")}, time.Now())
			env, release := n.assistantLarkEnv(home, testThread)
			defer release()
			env = append(env, "HOME="+home, "ZDOTDIR="+home, "PERSONA_ASSISTANT=1")
			cmd := n.assistantCLICommand(shell, "claude", home, false, []string{"--permission-mode", proto.ModeBypass}, env)
			out, err := cmd.CombinedOutput()
			want := filepath.Join(n.assistantBin(home), "ex") + "\n" + filepath.Join(raw, "lark-cli") + "\n"
			if err != nil || !strings.HasSuffix(string(out), want) {
				t.Fatalf("shell commands = %q, want suffix %q, err=%v", out, want, err)
			}
		})
	}
}
