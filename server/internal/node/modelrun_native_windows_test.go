//go:build !node_shard || node_runtime

package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/pelletier/go-toml/v2"
	"golang.org/x/sys/windows"
)

func TestModelRunCodexWindowsNative(t *testing.T) {
	isolateModelRunCodexEnv(t)
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	self, _ := os.Executable()
	program := filepath.Join(bin, "codex.exe")
	if err := os.Link(self, program); err != nil {
		data, err := os.ReadFile(self)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(program, data, 0700); err != nil {
			t.Fatal(err)
		}
	}
	// No shell is discoverable here; a bad rc file must never be read by the stock native route.
	t.Setenv("PATH", bin)
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv("LOCALAPPDATA", root)
	t.Setenv("ProgramFiles", root)
	t.Setenv("ProgramW6432", root)
	t.Setenv("SHELL", filepath.Join(root, "missing-shell.exe"))
	t.Setenv("CLAUDE_CODE_GIT_BASH_PATH", filepath.Join(root, "missing-bash.exe"))
	if gitBash() != "" {
		t.Fatal("native fixture must have no discoverable Git Bash")
	}
	if err := os.WriteFile(filepath.Join(root, ".bashrc"), []byte("exit 91\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_TEST_MODEL_NATIVE", "ok")
	recordFile := filepath.Join(root, "seen.json")
	t.Setenv("PERSONA_TEST_MODEL_RECORD", recordFile)
	t.Setenv(modelSourceEnv, `{"role":"main"}`)
	t.Setenv(modelhttp.SourceHostsEnv, "*.example.com")
	withCodexLaunchers(t, map[string][]string{"codex": {"codex"}})
	dir := filepath.Join(root, "work space ' \u4e2d\u6587 & $()")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	n := &Node{}
	params := proto.ModelRunParams{Launcher: "codex", Prompt: "prompt bytes\r\n\u4e2d\u6587", System: "system bytes\n\u4e2d\u6587"}
	answer, err := n.RunCodexModel(t.Context(), params, dir, context.DeadlineExceeded)
	if err != nil || answer.Text != "ok" || answer.Usage.OutputTokens != 1 {
		t.Fatalf("answer=%+v err=%v", answer, err)
	}
	data, err := os.ReadFile(recordFile)
	if err != nil {
		t.Fatal(err)
	}
	var record struct {
		Args                       []string
		Cwd, Input, Source, Config string
	}
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	if record.Cwd != dir || record.Input != params.Prompt || record.Source != `{"role":"background"}` {
		t.Fatalf("record=%+v", record)
	}
	checkCodexExecArgs(t, record.Args)
	for _, flag := range []string{"exec", "--ephemeral", "--ignore-rules", "--json", "shell_tool", "multi_agent"} {
		if !slices.Contains(record.Args, flag) {
			t.Errorf("missing isolation argument %s", flag)
		}
	}
	var cfg struct {
		Path string `toml:"model_instructions_file"`
	}
	if err := toml.Unmarshal([]byte(record.Config), &cfg); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(cfg.Path)
	if err != nil || string(data) != params.System {
		t.Fatalf("system=%q err=%v", data, err)
	}
	for _, tc := range []struct{ mode, want string }{{"quiet", "exit status 17"}, {"error", "native CLI refused the request"}} {
		t.Setenv("PERSONA_TEST_MODEL_NATIVE", tc.mode)
		_, err := n.RunCodexModel(t.Context(), params, dir, context.DeadlineExceeded)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("mode=%s err=%v", tc.mode, err)
		}
	}
	t.Setenv("PERSONA_TEST_MODEL_NATIVE", "wait")
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	_, err = n.RunCodexModel(ctx, params, dir, context.DeadlineExceeded)
	if err != context.DeadlineExceeded {
		t.Fatalf("cancel=%v", err)
	}
}

func TestModelRunCodexWindowsManagedCommand(t *testing.T) {
	program := powerShell7FakeProgram(t, "codex.exe")
	t.Setenv("PATH", filepath.Dir(program))
	n := &Node{bin: filepath.Join(t.TempDir(), "personad.exe")}
	n.setManaged([]proto.ManagedLauncher{{Name: "managed", Agent: "codex"}})
	input, err := os.CreateTemp(t.TempDir(), "input")
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	cmd, err := n.modelRunCodexCommand(t.Context(), "managed", []string{"exec", "--json", "-"}, t.TempDir(), input)
	if err != nil {
		t.Fatal(err)
	}
	if cmd.Path != program || !slices.Equal(cmd.Args[1:], []string{"exec", "--json", "-"}) || cmd.Stdin != input || envValue(cmd.Env, modelSourceEnv) != `{"role":"background"}` {
		t.Fatalf("managed command lost native launch semantics: %v", cmd.Args)
	}
	killGroupOnCancel(cmd)
	want := uint32(windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW)
	if cmd.SysProcAttr.CreationFlags&want != want || cmd.SysProcAttr.CmdLine != "" || cmd.Cancel == nil {
		t.Fatal("native background command lost hidden-console or cancellation setup")
	}
}

func TestWindowsBackgroundShellKeepsQuotedPaths(t *testing.T) {
	t.Setenv("PERSONA_PWSH", powerShell7ForTest(t))
	want := `model_instructions_file="C:\work space\system's.md"`
	cmd := loginShell(t.Context(), "[Console]::Write("+localShellQuote(want)+")")
	killGroupOnCancel(cmd)
	out, err := cmd.Output()
	if err != nil || string(out) != want {
		t.Fatalf("background shell output=%q err=%v", out, err)
	}
}

func TestModelRunCodexWindowsAliasDiskFallback(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PATH", filepath.Join(root, "empty"))
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv("LOCALAPPDATA", root)
	program := filepath.Join(root, "Programs", "OpenAI", "Codex", "bin", "codex.exe")
	if err := os.MkdirAll(filepath.Dir(program), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(program, []byte("fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, alias := range []string{"codex.exe", "CODEX"} {
		t.Run(alias, func(t *testing.T) {
			withCodexLaunchers(t, map[string][]string{"alias": {alias}})
			cmd, handled, err := (&Node{}).nativeModelRunCodexCommand(t.Context(), "alias", []string{"exec", "-"}, root, nil)
			if err != nil || !handled || cmd == nil || cmd.Path != program {
				t.Fatalf("alias=%q handled=%v command=%v err=%v", alias, handled, cmd, err)
			}
		})
	}
}

func TestModelRunCodexWindowsManagedEmptyBin(t *testing.T) {
	n := &Node{}
	program := powerShell7FakeProgram(t, "codex.exe")
	t.Setenv("PATH", filepath.Dir(program))
	n.setManaged([]proto.ManagedLauncher{{Name: "managed", Agent: "codex", Model: "fixture"}})
	cmd, err := n.modelRunCodexCommand(t.Context(), "managed", []string{"exec", "-"}, t.TempDir(), nil)
	if err != nil || cmd == nil || cmd.Path != program || !slices.Equal(cmd.Args[1:], []string{"-m", "fixture", "exec", "-"}) {
		t.Fatalf("command=%v err=%v", cmd, err)
	}
}

func TestAgentExecutableWindowsNativeLocations(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PATH", root)
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv("LOCALAPPDATA", root)
	for _, tc := range []struct{ name, path string }{
		{"claude", filepath.Join(root, ".local", "bin", "claude.exe")},
		{"codex", filepath.Join(root, "Programs", "OpenAI", "Codex", "bin", "codex.exe")},
	} {
		if err := os.MkdirAll(filepath.Dir(tc.path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(tc.path, []byte("fixture"), 0700); err != nil {
			t.Fatal(err)
		}
		if got := agentExecutableOnDisk(tc.name); got != tc.path {
			t.Fatalf("%s path=%q want=%q", tc.name, got, tc.path)
		}
	}
}

func TestModelRunCodexWindowsSourceAndShim(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	shim := filepath.Join(bin, "codex.cmd")
	if err := os.WriteFile(shim, []byte("@exit /b 99\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("LOCALAPPDATA", root)
	withCodexLaunchers(t, map[string][]string{"codex": {shim}})
	input, err := os.CreateTemp(root, "input")
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	if _, err := (&Node{}).modelRunCodexCommand(t.Context(), "codex", []string{"exec", "-"}, root, input); err == nil || !strings.Contains(err.Error(), "batch file") {
		t.Fatalf("arbitrary batch shim=%v", err)
	}
	// The npm native shim resolver has its own layout tests; this boundary must reject an unknown batch file.
	withCodexLaunchers(t, map[string][]string{"codex": {filepath.Join(bin, "codex.exe")}})
	if err := os.WriteFile(filepath.Join(bin, "codex.exe"), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(modelhttp.SourceHostsEnv, "*.example.com")
	args := []string{"exec", "-c", "model_provider=custom", "-c", `model_providers.custom={name="fixture",base_url="https://gw.example.com/v1",wire_api="responses"}`, "-"}
	cmd, err := (&Node{}).modelRunCodexCommand(t.Context(), "codex", args, root, input)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(cmd.Args, " "), "env_http_headers=") || !slices.ContainsFunc(cmd.Env, func(s string) bool {
		return strings.HasPrefix(s, "PERSONA_SOURCE_HEADER_") && strings.HasSuffix(s, "=background")
	}) {
		t.Fatal("native execution lost source attribution")
	}
}
