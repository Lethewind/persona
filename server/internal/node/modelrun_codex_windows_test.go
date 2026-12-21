//go:build !node_shard || node_runtime

package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/pelletier/go-toml/v2"
)

func TestModelRunCodexWindowsScript(t *testing.T) {
	isolateModelRunCodexEnv(t)
	ps := powerShell7ForTest(t)
	program := powerShell7FakeProgram(t, "codex.exe")
	record := filepath.Join(t.TempDir(), "record.json")
	t.Setenv("PERSONA_PWSH_TEST_HELPER", "1")
	t.Setenv("PERSONA_PWSH_TEST_MODE", "codex")
	t.Setenv("PERSONA_PWSH_TEST_RECORD", record)
	wrapper := filepath.Join(filepath.Dir(program), "modelrun_fixture.ps1")
	script := "Copy-Item -LiteralPath (Join-Path $env:CODEX_HOME 'config.toml') -Destination " + powerShellQuote(record+".toml") + "\n& " + powerShellQuote(program) + " @args\nexit $LASTEXITCODE\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(program))
	t.Setenv("USERPROFILE", filepath.Dir(program))
	t.Setenv("PERSONA_PWSH", ps)
	n := &Node{}
	dir := filepath.Join(t.TempDir(), "work space ' 中文")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	answer, err := n.RunCodexModel(t.Context(), proto.ModelRunParams{Launcher: "modelrun_fixture", Prompt: "prompt bytes 中文", System: "system bytes"}, dir, context.DeadlineExceeded)
	if err != nil || answer.Text != "ok" {
		t.Fatalf("%+v %v", answer, err)
	}
	raw, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Args               []string
		Cwd, Input, Source string
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Cwd != dir || got.Input != "prompt bytes 中文" || !strings.Contains(got.Source, `"role":"background"`) {
		t.Fatal(string(raw))
	}
	checkCodexExecArgs(t, got.Args)
	var cfg struct {
		Path string `toml:"model_instructions_file"`
	}
	config, err := os.ReadFile(record + ".toml")
	if err != nil {
		t.Fatal(err)
	}
	if err := toml.Unmarshal(config, &cfg); err != nil || cfg.Path != filepath.Join(dir, "system.md") {
		t.Fatalf("%v %v", cfg, err)
	}
}

func TestModelRunCodexWindowsLive(t *testing.T) {
	if os.Getenv("PERSONA_TEST_CODEX_LIVE") != "1" {
		t.Skip("requires an explicitly enabled local Codex login")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	n := &Node{bin: os.Getenv("PERSONA_TEST_SOURCE_BIN")}
	start := time.Now()
	answer, err := n.RunCodexModel(ctx, proto.ModelRunParams{Launcher: "codex", Prompt: "Reply ok.", System: "Reply briefly."}, t.TempDir(), context.DeadlineExceeded)
	t.Logf("elapsed=%s answer=%q error=%v", time.Since(start), answer.Text, err)
	if err != nil || answer.Text != "ok" {
		t.Fatalf("background turn: answer=%q error=%v", answer.Text, err)
	}
}
