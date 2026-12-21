//go:build !node_shard || node_assistant

package node

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCodexShellZsh(t *testing.T) {
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("zsh is not installed")
	}
	for _, tt := range []struct {
		name, rc, launcher string
		flags              []string
		mark               string
	}{
		{name: "plain", launcher: "codex"},
		{name: "command", launcher: "command codex -m test-model", flags: []string{"-m", "test-model"}},
		{name: "codex alias", rc: "alias codex='command codex --no-alt-screen'\n", launcher: "codex", flags: []string{"--no-alt-screen"}},
		{name: "launcher alias", rc: "alias cx='command codex -m test-model'\n", launcher: "cx", flags: []string{"-m", "test-model"}},
		{name: "launcher function", rc: "cx() { export LAUNCH_MARK=from-function; command codex -m 'model with spaces'; }\n", launcher: "cx", flags: []string{"-m", "model with spaces"}, mark: "from-function"},
		{name: "codex function", rc: "codex() { export LAUNCH_MARK=from-codex-function; command codex -m 'model with spaces'; }\n", launcher: "codex", flags: []string{"-m", "model with spaces"}, mark: "from-codex-function"},
		{name: "codex function inline environment", rc: "codex() { LAUNCH_MARK=inline-proxy command codex -m 'model with spaces' \"$@\"; }\n", launcher: "codex", flags: []string{"-m", "model with spaces"}, mark: "inline-proxy"},
		{name: "function with codex alias", rc: "alias codex='command codex --no-alt-screen'\ncx() { export LAUNCH_MARK=from-function; command codex -m test-model; }\n", launcher: "cx", flags: []string{"-m", "test-model"}, mark: "from-function"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			bin := filepath.Join(home, "bin")
			if err := os.Mkdir(bin, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(home, ".zshrc"), []byte(tt.rc), 0o600); err != nil {
				t.Fatal(err)
			}
			// Print NUL-delimited values so spaces and empty arguments remain observable.
			fake := "#!/bin/sh\nprintf '%s\\0' \"${LAUNCH_MARK-}\" \"$@\"\n"
			if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(fake), 0o700); err != nil {
				t.Fatal(err)
			}
			// Only a guard against a hang: on macOS the first run of the fresh fake codex waits for the system's checks,
			// up to 10 s while go test ./... links its test binaries (#2307).
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			args := []string{"-c", "model_provider=\"test provider\"", ""}
			cmd := exec.CommandContext(ctx, zsh, append([]string{"-ic", codexShell(tt.launcher), "persona"}, args...)...)
			cmd.Env = []string{"HOME=" + home, "ZDOTDIR=" + home, "PATH=" + bin + ":/usr/bin:/bin"}
			out, err := cmd.Output()
			if err != nil {
				if exit, ok := err.(*exec.ExitError); ok {
					t.Fatalf("launcher failed: %v: %s", err, exit.Stderr)
				}
				t.Fatal(err)
			}
			want := append([]string{tt.mark}, tt.flags...)
			want = append(want, "app-server")
			want = append(want, args...)
			got := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("arguments = %q, want %q", got, want)
			}
		})
	}
}

func TestCodexShellBashFallback(t *testing.T) {
	skipPOSIXOnWindows(t, "the codex launcher in a bash login shell")
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not installed")
	}
	home := t.TempDir()
	bin := filepath.Join(home, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	fake := "#!/bin/sh\nprintf '%s\\0' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(fake), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, launcher string
		flags          []string
	}{
		{name: "plain", launcher: "codex"},
		{name: "command", launcher: "command codex -m 'model with spaces'", flags: []string{"-m", "model with spaces"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			args := []string{"-c", "model_provider=\"test provider\"", ""}
			cmd := exec.CommandContext(ctx, bash, append([]string{"--noprofile", "--norc", "-c", codexShell(tt.launcher), "persona"}, args...)...)
			cmd.Env = []string{"HOME=" + home, "PATH=" + bin + ":/usr/bin:/bin"}
			// Include stderr so a zsh-only syntax diagnostic cannot pass with a successful exit.
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("launcher failed: %v: %s", err, out)
			}
			want := append(append([]string{}, tt.flags...), "app-server")
			want = append(want, args...)
			got := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("arguments = %q, want %q", got, want)
			}
		})
	}
}

func TestCodexAssistantCommandResolvedExecutable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX launcher scripts")
	}
	shell, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not installed")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PERSONA_MODEL_SOURCE_HOSTS", "")
	dir := filepath.Join(home, "CLI tools")
	t.Setenv("PERSONA_ASSISTANT_BIN", dir)
	writeFile(t, filepath.Join(home, ".bashrc"), "export PATH=/usr/bin:/bin\n")
	args := []string{"-c", `mcp_servers.persona.command="path with spaces"`, "--disable", "memories"}
	for _, name := range []string{"codex", "custom-codex"} {
		t.Run(name, func(t *testing.T) {
			exe := writeExecutable(t, filepath.Join(dir, name), "#!/bin/sh\n[ \"${PATH%%:*}\" = \"$PERSONA_ASSISTANT_BIN\" ] || exit 1\nprintf '%s\\0' persona-args \"$@\"\n")
			withCodexLaunchers(t, map[string][]string{name: {exe}})
			cmd := (&Node{}).codexAssistantCommand(shell, name, args)
			out, err := cmd.Output()
			if err != nil {
				t.Fatal(err)
			}
			_, printed, _ := strings.Cut(string(out), "persona-args\x00") // the shell's rc files may print first (Ubuntu's sudo hint); the node's readers skip that too
			got := strings.Split(strings.TrimSuffix(printed, "\x00"), "\x00")
			if want := append([]string{"app-server"}, args...); !reflect.DeepEqual(got, want) {
				t.Fatalf("executable received %q, want %q", got, want)
			}
		})
	}
}

// Managed Codex must start app-server, retaining the gateway arguments,
// rather than execing the interactive command behind personad launch.
func TestManagedCodexAssistantCommandUsesAppServer(t *testing.T) {
	f := cliTest(t)
	n := f.n
	n.managed.mu.Lock()
	n.managed.byID = map[string]proto.ManagedLauncher{"provider": {
		Name: "provider", Agent: "codex", BaseURL: "https://models.example/v1", APIKey: "fake-key", Model: "sample-model",
		Args: []string{"-c", "features.apps=false"},
	}}
	n.managed.mu.Unlock()
	assistantArgs := n.codexAssistantArgs("proc-test", false)
	cmd := n.codexAssistantCommand("/bin/bash", "provider", assistantArgs)
	args := strings.Join(cmd.Args, " ")
	if !strings.Contains(args, "PERSONA_ASSISTANT_BIN") || strings.Contains(args, " launch ") || !strings.Contains(args, "app-server") || strings.Contains(args, "mcp_servers.persona") || !strings.Contains(args, "model_providers") {
		t.Fatalf("wrong assistant process: %v", cmd.Args)
	}
	if strings.Count(args, "features.apps=") != 1 || !strings.Contains(args, "features.apps=false") {
		t.Fatal("managed launcher's explicit Apps opt-out must be the only Apps override")
	}
	if strings.Contains(args, "fake-key") {
		t.Fatal("secret leaked into process arguments")
	}
}
