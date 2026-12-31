//go:build windows

package node

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	termherdr "github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/proto"
)

// Unit fakes must never reload the user's running Herdr service.
func init() { windowsClassicReload = func(context.Context, *herdr.Client) error { return nil } }

func init() {
	if os.Getenv("PERSONA_PWSH_TEST_HELPER") != "1" {
		return
	}
	if os.Getenv("PERSONA_PWSH_TEST_MODE") == "codex" {
		cwd, _ := os.Getwd()
		input, _ := io.ReadAll(os.Stdin)
		record, _ := json.Marshal(map[string]any{"args": os.Args[1:], "cwd": cwd, "input": string(input), "source": os.Getenv(modelSourceEnv)})
		if err := os.WriteFile(os.Getenv("PERSONA_PWSH_TEST_RECORD"), record, 0o600); err != nil {
			exitNodeTest(2)
		}
		_, _ = os.Stdout.WriteString(`{"type":"item.completed","item":{"type":"agent_message","text":"ok"}}` + "\n" + `{"type":"turn.completed","usage":{"input_tokens":3,"output_tokens":1}}` + "\n")
		exitNodeTest(0)
	}
	if mode := os.Getenv("PERSONA_PWSH_TEST_MODE"); mode == "agy" || mode == "agy-exit" {
		cwd, _ := os.Getwd()
		input, _ := io.ReadAll(os.Stdin)
		record, _ := json.Marshal(map[string]any{"args": os.Args[1:], "cwd": cwd, "input": string(input), "home": os.Getenv("HOME"), "profile": os.Getenv("USERPROFILE")})
		if err := os.WriteFile(os.Getenv("PERSONA_PWSH_TEST_RECORD"), record, 0o600); err != nil {
			exitNodeTest(2)
		}
		if mode == "agy-exit" {
			_, _ = os.Stderr.WriteString("controlled builtin failure\n")
			exitNodeTest(23)
		}
		_, _ = os.Stdout.WriteString(`{"event":"init","conversation_id":"test","init":{"model":"test-model"}}` + "\n" + `{"event":"result","result":{"status":"SUCCESS","response":"agy-ok","num_turns":1,"usage":{"input_tokens":3,"output_tokens":1}}}` + "\n")
		exitNodeTest(0)
	}
	if os.Getenv("PERSONA_PWSH_TEST_MODE") == "claude" {
		cwd, _ := os.Getwd()
		input, _ := io.ReadAll(os.Stdin)
		record, _ := json.Marshal(map[string]any{"args": os.Args[1:], "cwd": cwd, "stdin": string(input)})
		if err := os.WriteFile(os.Getenv("PERSONA_PWSH_TEST_RECORD"), record, 0o600); err != nil {
			exitNodeTest(2)
		}
		_, _ = os.Stdout.WriteString(`{"type":"result","subtype":"success","result":"ok","is_error":false,"model":"test-model"}` + "\n")
		exitNodeTest(0)
	}
	for i, arg := range os.Args {
		if arg != "--" {
			continue
		}
		args := os.Args[i+1:]
		if len(args) > 0 && args[0] == "exit" {
			exitNodeTest(23)
		}
		if len(args) > 0 && args[0] == "sleep" {
			// Runs until its stdin closes: the test holds that pipe open, so only the cancellation ends it.
			_, _ = io.Copy(io.Discard, os.Stdin)
			exitNodeTest(0)
		}
		input, _ := io.ReadAll(os.Stdin)
		cwd, _ := os.Getwd()
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"args": args, "cwd": cwd, "stdin": string(input), "home": os.Getenv("PERSONA_HOME"), "agent": os.Getenv("PERSONA_AGENT"), "update": os.Getenv("DISABLE_AUTOUPDATER"), "profile": os.Getenv("CLAUDE_CONFIG_DIR"), "provider": os.Getenv("PERSONA_TEST_PROVIDER_KEY")})
		exitNodeTest(0)
	}
	exitNodeTest(2)
}

func powerShell7FakeProgram(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Link(self, path); err != nil {
		data, err := os.ReadFile(self)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func TestPowerShell7ScriptTargets(t *testing.T) {
	ps := powerShell7ForTest(t)
	command := powerShell7HelperCommand(t)
	for _, ext := range []string{".ps1", ".cmd"} {
		t.Run(ext, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "wrapper space"+ext)
			body := command + " @args\nexit $LASTEXITCODE\n"
			if ext == ".cmd" {
				self, _ := os.Executable()
				body = "@echo off\r\n\"" + self + "\" -test.run=^TestPowerShell7HelperProcess$ -- %*\r\nexit /b %errorlevel%\r\n"
			}
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			want := []string{"one", "a b", "single'quote", "--append-system-prompt-file", `C:\Users\First Last\prompt.txt`}
			cmd := shellCLICommand(t.Context(), ps, "& "+powerShellQuote(path), want)
			cmd.Stdin = strings.NewReader("exact\r\n中文\n")
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			var got struct {
				Args  []string
				Stdin string
			}
			if err := json.Unmarshal(out, &got); err != nil {
				t.Fatalf("%v %s", err, out)
			}
			if !reflect.DeepEqual(got.Args, want) || got.Stdin != "exact\r\n中文\n" {
				t.Fatalf("%#v", got)
			}
			cmd = shellCLICommand(t.Context(), ps, "& "+powerShellQuote(path), []string{"exit"})
			var ee *exec.ExitError
			if err := cmd.Run(); !errors.As(err, &ee) || ee.ExitCode() != 23 {
				t.Fatalf("exit: %v", err)
			}
			if ext == ".ps1" {
				outer, _, err := writeStartScriptContent(t.TempDir(), "& "+powerShellQuote(path)+" 'exit'", "", windowsPowerShellPane)
				if err != nil {
					t.Fatal(err)
				}
				out, err := exec.Command(ps, "-NoLogo", "-NoProfile", "-Command", powerShellStartLine(ps, outer, "")+"; [Console]::Out.WriteLine('parent-alive')").CombinedOutput()
				if err != nil || !strings.Contains(string(out), ":23") || !strings.Contains(string(out), "parent-alive") {
					t.Fatalf("parent shell: %v %s", err, out)
				}
			}
		})
	}
}

func TestWindowsHerdrRestorePowerShellUsesNativeScript(t *testing.T) {
	ps := powerShell7ForTest(t)
	command := powerShell7HelperCommand(t)
	dir := t.TempDir()
	want := []string{"restore ' 中文 $[]", ""}
	argv, ok := termherdr.PowerShellResumeArgvIn(dir, command+localShellArgs(want))
	if !ok || !herdrTakes(argv) || len(argv) != 2 || !strings.HasSuffix(argv[1], ".ps1") {
		t.Fatal(argv)
	}
	for range 2 {
		cmd := exec.Command(ps, "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", herdrTypes(argv))
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%v %s", err, out)
		}
		var got struct{ Args []string }
		if err := json.Unmarshal(out, &got); err != nil || !reflect.DeepEqual(got.Args, want) {
			t.Fatalf("%v %s", err, out)
		}
	}
	withWindowsRestore(t, "bash.exe")
	n, _ := testNode(t)
	if _, ok := n.claudeResumeArgv(claudeLaunch{Launcher: "claude"}, startID); ok {
		t.Fatal("Windows Bash restore was registered")
	}
}

func TestPowerShell7ModelRunClaudePreservesPromptAndIsolation(t *testing.T) {
	powerShell7ForTest(t)
	program := powerShell7FakeProgram(t, "claude.exe")
	t.Setenv("PATH", filepath.Dir(program))
	t.Setenv("PERSONA_PWSH_TEST_HELPER", "1")
	t.Setenv("PERSONA_PWSH_TEST_MODE", "claude")
	record := filepath.Join(t.TempDir(), "record.json")
	t.Setenv("PERSONA_PWSH_TEST_RECORD", record)
	n, _ := testNode(t)
	n.dir = t.TempDir()
	dir := t.TempDir()
	t.Setenv("TMP", dir) // where the run makes its own directory
	answer, err := invokeModel(t.Context(), n, "claude", proto.ModelRunParams{Launcher: "claude", Prompt: "exact\r\n中文 ' $[]", System: "system 中文", Model: "model ' $[]"})
	if err != nil || answer.Text != "ok" {
		t.Fatalf("%+v %v", answer, err)
	}
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Args       []string
		Cwd, Stdin string
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(got.Cwd) != dir || got.Stdin != "exact\r\n中文 ' $[]" {
		t.Fatalf("%s", data)
	}
	for _, flag := range []string{"--strict-mcp-config", "--no-session-persistence", "--system-prompt-file", "--settings"} {
		if !slices.Contains(got.Args, flag) {
			t.Errorf("missing %s: %v", flag, got.Args)
		}
	}
	if i := slices.Index(got.Args, "--tools"); i < 0 || i+1 >= len(got.Args) || got.Args[i+1] != "" {
		t.Fatalf("tools not empty: %v", got.Args)
	}
	if i := slices.Index(got.Args, "--model"); i < 0 || got.Args[i+1] != "model ' $[]" {
		t.Fatalf("model argument changed: %v", got.Args)
	}
	settings := readSettings(t, settingsArg(got.Args))
	if settings["disableAllHooks"] != true || settings["env"].(map[string]any)[claude.PowerShellToolEnv] != "1" {
		t.Fatal("the actual child argv did not receive the model-run and PowerShell policies together")
	}
}

func powerShell7ForTest(t *testing.T) string {
	t.Helper()
	ps, err := windowsPowerShell()
	if err != nil {
		t.Skip(err)
	}
	t.Setenv("PERSONA_PWSH", ps)
	return ps
}

func powerShell7HelperCommand(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_PWSH_TEST_HELPER", "1")
	return "& " + powerShellQuote(exe) + " '-test.run=^TestPowerShell7HelperProcess$' '--'"
}

func TestPowerShell7NativeArgumentsCwdAndStdin(t *testing.T) {
	ps := powerShell7ForTest(t)
	command := powerShell7HelperCommand(t)
	dir := filepath.Join(t.TempDir(), "space ' 中文 $ [x]")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	want := []string{"", "a b", "中文", "quote'", `double"`, "`$&[];", `trailing\`, "line\nnext"}
	cmd := shellCLICommand(t.Context(), ps, command, want)
	cmd.Dir, cmd.Stdin = dir, strings.NewReader("exact\r\n中文\n")
	// No Bash or other CLI on PATH participates in this native round trip.
	cmd.Env = append(withoutEnv(os.Environ(), []string{"PATH"}), "PATH=")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	var got struct {
		Args       []string
		Cwd, Stdin string
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if !reflect.DeepEqual(got.Args, want) || !strings.EqualFold(got.Cwd, dir) || got.Stdin != "exact\r\n中文\n" {
		t.Fatalf("round trip: %#v", got)
	}
}

func TestPowerShell7ProcessExitAndMissingCommand(t *testing.T) {
	ps := powerShell7ForTest(t)
	command := powerShell7HelperCommand(t)
	cmd := shellCLICommand(t.Context(), ps, command, []string{"exit"})
	err := cmd.Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 23 {
		t.Fatalf("exit=%v", err)
	}
	cmd = shellCLICommand(t.Context(), ps, "& 'persona-no-such-command'", nil)
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "persona-no-such-command") {
		t.Fatalf("missing command: %v %s", err, out)
	}
}

func TestPowerShell7CancellationOwnsItsProcessTree(t *testing.T) {
	ps := powerShell7ForTest(t)
	command := powerShell7HelperCommand(t)
	// The helper runs until its stdin closes; the test keeps the write end open until it ends.
	stdin, hold, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hold.Close(); _ = stdin.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	cmd := shellCLICommand(ctx, ps, command, []string{"sleep"})
	cmd.Stdin = stdin
	killGroupOnCancel(cmd)
	start := time.Now()
	err = cmd.Run()
	if err == nil || ctx.Err() == nil || time.Since(start) > 8*time.Second {
		t.Fatalf("cancel: %v, context=%v, elapsed=%v", err, ctx.Err(), time.Since(start))
	}
}

func TestPowerShell7StartFileIsShortSelfRemovingAndRestoresEnvironment(t *testing.T) {
	ps := powerShell7ForTest(t)
	command := powerShell7HelperCommand(t)
	t.Setenv("PERSONA_HOME", "original")
	t.Setenv("DISABLE_AUTOUPDATER", "1")
	n := &Node{dir: filepath.Join(t.TempDir(), "node ' 中文 [x]")}
	want := strings.Repeat("long $'`&[] 中文\n", 200)
	command = n.agentStartCommand(command+localShellArgs([]string{want}), powerShellQuote, windowsPowerShellPane)
	path, content, err := writeStartScriptContent(n.dir, command, "", windowsPowerShellPane)
	if err != nil {
		t.Fatal(err)
	}
	line := powerShellStartLine(ps, path, "test-anchor")
	if len(line) > 512 || !strings.HasSuffix(path, ".ps1") || strings.Contains(line, " -ic ") || strings.Contains(string(content), "command rm") {
		t.Fatalf("line=%s file=%s", line, path)
	}
	cmd := exec.Command(ps, "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", line+"; [Console]::Out.WriteLine('restored:'+ $env:PERSONA_HOME)")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	var got struct {
		Args                []string
		Home, Agent, Update string
	}
	first, _, _ := strings.Cut(string(out), "\n")
	if err := json.Unmarshal([]byte(first), &got); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if len(got.Args) != 1 || got.Args[0] != want || got.Home != n.dir || got.Agent != "1" || got.Update != "1" || !strings.Contains(string(out), "restored:original") {
		t.Fatalf("script: %#v %s", got, out)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("file still present: %v", err)
	}
}

func TestPowerShell7ExplicitBadConfigurationDoesNotFallBack(t *testing.T) {
	for _, configured := range []string{filepath.Join(t.TempDir(), "pwsh.exe"), "powershell.exe"} {
		t.Setenv("PERSONA_PWSH", configured)
		if path, err := windowsPowerShell(); err == nil || path != "" {
			t.Fatalf("bad config %q: %q %v", configured, path, err)
		}
		if err := loginShell(t.Context(), "'unused'").Run(); err == nil {
			t.Fatal("bad config ran a shell")
		}
	}
}

func TestPowerShell7ClassicGuardBeforePaneCreation(t *testing.T) {
	ps := powerShell7ForTest(t)
	config := filepath.Join(t.TempDir(), "config.toml")
	t.Setenv("HERDR_CONFIG_PATH", config)
	old := windowsClassicReload
	defer func() { windowsClassicReload = old }()
	for _, tc := range []struct {
		shell       string
		reloadError error
		reloads     int
		wantError   bool
	}{
		{"bash.exe", nil, 0, true}, {"powershell.exe", nil, 0, true}, {"", nil, 0, true},
		{ps, errors.New("partial config"), 1, true}, {ps, nil, 1, false},
	} {
		raw, _ := json.Marshal(tc.shell)
		if err := os.WriteFile(config, []byte("[terminal]\ndefault_shell = "+string(raw)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		calls := 0
		windowsClassicReload = func(context.Context, *herdr.Client) error { calls++; return tc.reloadError }
		err := windowsClassicTerminalGuard(t.Context(), &herdr.Client{})
		if (err != nil) != tc.wantError || calls != tc.reloads {
			t.Errorf("%+v: error=%v reloads=%d", tc, err, calls)
		}
	}
	// The terminal executable itself is validated even if the process override
	// names a different, working PowerShell installation.
	bad := filepath.Join(t.TempDir(), "pwsh.exe")
	raw, _ := json.Marshal(bad)
	if err := os.WriteFile(config, []byte("[terminal]\ndefault_shell = "+string(raw)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	windowsClassicReload = func(context.Context, *herdr.Client) error {
		t.Error("reload called for unavailable terminal shell")
		return nil
	}
	if err := windowsClassicTerminalGuard(t.Context(), &herdr.Client{}); err == nil {
		t.Fatal("validated a different executable")
	}
	raw, _ = json.Marshal(ps)
	if err := os.WriteFile(config, []byte("[terminal]\ndefault_shell = "+string(raw)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	blocked := errors.New("fixture reload refusal")
	windowsClassicReload = func(context.Context, *herdr.Client) error { return blocked }
	h := newTestHerdrHost(&herdr.Client{Bin: filepath.Join(t.TempDir(), "missing-herdr.exe"), Socket: filepath.Join(t.TempDir(), "missing.sock")}, nil)
	for name, create := range map[string]func() error{
		"ordinary": func() error { _, err := h.CreateSpaceEnv(t.Context(), t.TempDir(), "work", nil); return err },
		"home":     func() error { _, err := h.CreateHomeSpace(t.Context(), t.TempDir()); return err },
	} {
		t.Run(name, func(t *testing.T) {
			if err := create(); !errors.Is(err, blocked) {
				t.Fatalf("workspace creation bypassed terminal validation: %v", err)
			}
		})
	}
}

func TestPowerShell7ClaudeExactHomeDirectory(t *testing.T) {
	home := filepath.Join(t.TempDir(), "Home")
	assistant := filepath.Join(home, ".persona", "assistant")
	for _, tc := range []struct{ goos, agent, cwd, want string }{
		{"windows", "claude", home, assistant},
		{"windows", "claude", strings.ToUpper(home) + `\`, assistant},
		{"windows", "claude", filepath.Join(home, "project"), filepath.Join(home, "project")},
		{"windows", "claude", home + "-other", home + "-other"},
		{"windows", "codex", home, home},
		{"windows", "agy", home, home},
		{"linux", "claude", home, home},
	} {
		if got := claudeHomeStartDirectory(tc.goos, tc.agent, tc.cwd, home, assistant); got != tc.want {
			t.Errorf("%+v: %s", tc, got)
		}
	}
	// A custom Claude provider is classified by the CLI it runs, independently
	// of its model or account name.
	n := &Node{}
	if kind := n.startAgentType("custom-profile", "claude"); claudeHomeStartDirectory("windows", kind, home, home, assistant) != assistant {
		t.Fatalf("custom Claude profile kind=%q", kind)
	}
}

func TestPowerShell7ClaudeRelativeHomeDirectory(t *testing.T) {
	home := t.TempDir()
	assistant := filepath.Join(home, ".persona", "assistant")
	t.Chdir(home)
	for _, cwd := range []string{".", filepath.Join("..", filepath.Base(home)), home + `\`} {
		if got := claudeHomeStartDirectory("windows", "claude", cwd, home, assistant); got != assistant {
			t.Errorf("%q -> %q", cwd, got)
		}
	}
	if got := claudeHomeStartDirectory("windows", "codex", ".", home, assistant); got != "." {
		t.Fatal(got)
	}
}

func TestPowerShell7PinnedProfileAndPrivateEnvironment(t *testing.T) {
	ps := powerShell7ForTest(t)
	helper := powerShell7HelperCommand(t)
	global := `C:\global profile`
	n := &Node{}
	n.claudeStartDir.Store(&global)
	for _, pinned := range []string{`C:\pinned ' 中文`, ""} {
		command := "function claude { " + helper + " @args }; " + n.profiles().LauncherCommand("claude", pinned, powerShellQuote) + " '--flag' 'value'"
		cmd := shellCLICommand(t.Context(), ps, command, nil)
		cmd.Env = append(cmd.Environ(), powerShellManagedEnvironment([]string{"PERSONA_TEST_PROVIDER_KEY=private-test-value"}))
		if strings.Contains(strings.Join(cmd.Args, " "), "private-test-value") {
			t.Fatal("provider value leaked into arguments")
		}
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%v %s", err, out)
		}
		var got struct{ Profile, Provider string }
		if err := json.Unmarshal(out, &got); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		if got.Profile != pinned || got.Provider != "private-test-value" {
			t.Fatalf("%+v", got)
		}
	}
}

func TestPowerShell7PanePolicyAndExitEvidence(t *testing.T) {
	for _, shell := range []string{"bash.exe", "cmd.exe", "powershell.exe", "unknown.exe"} {
		if err := windowsPaneShellError(windowsPaneShellDecision(true, shell, nil, "")...); err == nil {
			t.Errorf("accepted %s", shell)
		}
	}
	if err := windowsPaneShellError(windowsPaneShellDecision(true, "pwsh.exe", nil, "")...); err != nil {
		t.Fatal(err)
	}
	p := &startProbe{startFile: `C:\node\agent-start-one.ps1`, launcher: "custom"}
	if err, _ := p.verdict("__PERSONA_START_EXIT__:agent-start-one.ps1:23", func() bool { return true }); err == nil {
		t.Fatal("exited CLI still waits for readiness")
	}
	if err, _ := p.verdict("__PERSONA_START_EXIT__:agent-start-other.ps1:23", func() bool { return true }); err != nil {
		t.Fatal("old evidence ended current start")
	}
}

func TestPowerShell7BuiltinAgyModelRunUsesAbsoluteExecutable(t *testing.T) {
	powerShell7ForTest(t)
	program := powerShell7FakeProgram(t, "agy ' 中文.exe")
	t.Setenv("PERSONA_PWSH_TEST_HELPER", "1")
	t.Setenv("PERSONA_PWSH_TEST_MODE", "agy")
	record := filepath.Join(t.TempDir(), "record.json")
	t.Setenv("PERSONA_PWSH_TEST_RECORD", record)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", t.TempDir())
	n, _ := testNode(t)
	n.runtimeHost = &RuntimeHost{}
	n.runtimeHost.agy().bin = program
	params := proto.ModelRunParams{Launcher: "builtin-agy-test", Model: "model ' $[]", Effort: "high", Prompt: "exact 中文\r\n' $[]", System: "isolated system"}
	answer, err := n.adapters.agy.Invoke(t.Context(), agentexec.ModelInvokeRequest{Params: params, VerifiedRuntime: true, Timeout: context.DeadlineExceeded})
	if err != nil || answer.Text != "agy-ok" {
		t.Fatalf("%+v %v", answer, err)
	}
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Args                      []string
		Cwd, Input, Home, Profile string
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	for flag, value := range map[string]string{"--model": params.Model, "--effort": params.Effort, "--input-format": "stream-json", "--output-format": "stream-json", "--agent": modelpool.AgyModelRunAgentName} {
		i := slices.Index(got.Args, flag)
		if i < 0 || i+1 >= len(got.Args) || got.Args[i+1] != value {
			t.Errorf("%s=%q: %v", flag, value, got.Args)
		}
	}
	var input struct{ Message struct{ Content string } }
	if err := json.Unmarshal([]byte(got.Input), &input); err != nil || input.Message.Content != params.Prompt {
		t.Fatalf("stdin=%q %v", got.Input, err)
	}
	if got.Home != got.Profile || !strings.HasPrefix(got.Home, got.Cwd) || !strings.HasSuffix(got.Home, "agy-home") {
		t.Fatalf("isolation: %+v", got)
	}
	t.Setenv("PERSONA_PWSH_TEST_MODE", "agy-exit")
	if _, err := n.adapters.agy.Invoke(t.Context(), agentexec.ModelInvokeRequest{Params: params, VerifiedRuntime: true, Timeout: context.DeadlineExceeded}); err == nil || !strings.Contains(err.Error(), "controlled builtin failure") {
		t.Fatalf("nonzero native exit: %v", err)
	}
}

func herdrTypes(argv []string) string {
	words := make([]string, len(argv))
	for i, a := range argv {
		if a != "" && strings.IndexFunc(a, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_-./:@%+=", r))
		}) < 0 {
			words[i] = a
		} else {
			words[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		}
	}
	return strings.Join(words, " ")
}

func herdrTakes(argv []string) bool {
	size := 0
	for _, a := range argv {
		if strings.Contains(a, "'") || strings.IndexFunc(a, unicode.IsControl) >= 0 {
			return false
		}
		size += len(a)
	}
	return len(argv) > 0 && len(argv) <= 64 && size <= termherdr.MaxResumeArgv && argv[0] != "" && argv[0][0] != '-' &&
		strings.IndexFunc(argv[0], func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.')
		}) < 0
}
