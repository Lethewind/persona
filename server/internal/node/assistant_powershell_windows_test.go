//go:build windows && (!node_shard || node_assistant)

package node

import (
	"bufio"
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
)

// Exercise the main conversation's actual command constructor and shell resolver,
// not a separately assembled PowerShell command. The only CLI on PATH is this
// test executable, so neither Claude nor Git Bash participates in the round trip.
func TestMainAssistantPowerShellCommandRoundTrip(t *testing.T) {
	ps := powerShell7ForTest(t)
	program := powerShell7FakeProgram(t, "claude.exe")
	t.Setenv("PATH", filepath.Dir(program))
	t.Setenv("PERSONA_PWSH_TEST_HELPER", "1")
	t.Setenv("PERSONA_PWSH_TEST_MODE", "")
	shell, err := interactiveShell()
	if err != nil || !strings.EqualFold(shell, ps) {
		t.Fatalf("main assistant shell = %q, %v; want %q", shell, err, ps)
	}
	dir := filepath.Join(t.TempDir(), "working ' 中文 $[x]")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(t.TempDir(), "profile ' 中文 $[x]")
	want := []string{"", "two words", "中文", "quote'", `double"`, "`$&[];", `trailing\`}
	args := append([]string{"-test.run=^TestPowerShell7HelperProcess$", "--"}, want...)
	// The managed executable directory must be restored by the startup command.
	env := append(withoutEnv(os.Environ(), []string{"CLAUDE_CONFIG_DIR", "PATH", "PERSONA_ASSISTANT_BIN", "PERSONA_ASSISTANT", "PERSONA_LARK_CLI_GATE"}),
		"PATH="+t.TempDir(), "PERSONA_ASSISTANT_BIN="+filepath.Dir(program), "PERSONA_ASSISTANT=1",
		"CLAUDE_CONFIG_DIR="+profile, "DISABLE_AUTOUPDATER=1")
	n := windowsScriptNode(t, program)
	for _, itself := range []bool{false, true} {
		t.Run(map[bool]string{false: "launcher", true: "resume-itself"}[itself], func(t *testing.T) {
			cmd := n.assistantCLICommand(shell, "claude", dir, itself, args, env)
			if !strings.EqualFold(cmd.Path, ps) || slices.Contains(cmd.Args, "-ic") {
				t.Fatalf("unexpected main assistant process: %v", cmd.Args)
			}
			cmd.WaitDelay = 3 * time.Second
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			var stderr strings.Builder
			cmd.Stderr = &stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = cmd.Process.Kill() })
			reader := bufio.NewReader(stdout)
			line, err := reader.ReadString('\n')
			if err != nil || strings.TrimSpace(line) != assistantShellReady {
				t.Fatalf("shell readiness before stdin: %q, %v; stderr=%s", line, err, stderr.String())
			}
			input := "exact\r\n中文 ' $[]\n"
			if _, err := io.WriteString(stdin, input); err != nil {
				t.Fatal(err)
			}
			_ = stdin.Close()
			out, err := io.ReadAll(reader)
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Wait(); err != nil {
				t.Fatalf("%v: %s", err, stderr.String())
			}
			var got struct {
				Args                        []string
				Cwd, Stdin, Profile, Update string
			}
			if err := json.Unmarshal(out, &got); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			if !reflect.DeepEqual(got.Args, want) || !strings.EqualFold(got.Cwd, dir) || got.Stdin != input || got.Profile != profile || got.Update != "1" {
				t.Fatalf("main assistant round trip: %#v", got)
			}
			failed := n.assistantCLICommand(shell, "claude", dir, itself, []string{"-test.run=^TestPowerShell7HelperProcess$", "--", "exit"}, env)
			out, err = failed.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 23 || strings.TrimSpace(string(out)) != assistantShellReady {
				t.Fatalf("main assistant exit: %v, %s", err, out)
			}
		})
	}
}
