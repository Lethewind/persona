package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
)

func TestRuleBackfillCommandDefaultsToPreview(t *testing.T) {
	dir := t.TempDir()
	var out bytes.Buffer
	if err := runRuleBackfillCommand([]string{"-state", dir, "-json"}, &out); err != nil {
		t.Fatalf("runRuleBackfillCommand: %v", err)
	}
	var rep struct {
		Mode string `json:"mode"`
	}
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("JSON output is invalid: %v\n%s", err, out.String())
	}
	if rep.Mode != "dry-run" {
		t.Fatalf("mode = %q, want dry-run without -apply", rep.Mode)
	}
	if _, err := os.Stat(filepath.Join(dir, "state.json")); !os.IsNotExist(err) {
		t.Fatalf("preview created state.json: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "backfill-rule-meta-cache.json")); !os.IsNotExist(err) {
		t.Fatalf("preview created cache: %v", err)
	}
}

func TestRuleBackfillCommandRequiresState(t *testing.T) {
	var out bytes.Buffer
	if err := runRuleBackfillCommand(nil, &out); err == nil || !strings.Contains(err.Error(), "-state is required") {
		t.Fatalf("err = %v, want -state required", err)
	}
}

func TestRuleBackfillCommandOutputHasNoRuleContent(t *testing.T) {
	dir := t.TempDir()
	const (
		ruleID = "lr-synthetic-cli"
		text   = "Synthetic private-looking rule wording that must not be printed"
	)
	ls := ledger.NewState()
	ls.Rules[ruleID] = &ledger.LedgerRule{
		ID: ruleID, Kind: ledger.KindRule, Scope: "global", Text: text,
		Status: ledger.StatusProposed, CompactText: "short",
	}
	if err := ledger.SaveState(dir, ls); err != nil {
		t.Fatalf("SaveState: %v", err)
	}
	var out bytes.Buffer
	if err := runRuleBackfillCommand([]string{"-state", dir, "-dry-run"}, &out); err != nil {
		t.Fatalf("runRuleBackfillCommand: %v", err)
	}
	if strings.Contains(out.String(), text) || strings.Contains(out.String(), ruleID) {
		t.Fatalf("CLI output leaked rule content or ID: %s", out.String())
	}
	if !strings.Contains(out.String(), "selected=1") {
		t.Fatalf("output lacks count summary: %s", out.String())
	}
}

func writeFakeModelScript(t *testing.T, dir, name, response string) string {
	t.Helper()
	if os.PathSeparator == '\\' {
		t.Skip("shell-script fake model requires a Unix-like environment")
	}
	path := filepath.Join(dir, name)
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$ARGV_FILE\"\nprintf '%s' '" + response + "'\n"
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatalf("write fake model: %v", err)
	}
	return path
}

func argvAfterFlag(t *testing.T, path, flag string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read argv: %v", err)
	}
	lines := strings.Split(string(raw), "\n")
	for i, line := range lines {
		if line == flag && i+1 < len(lines) {
			return lines[i+1]
		}
	}
	t.Fatalf("flag %s missing from argv:\n%s", flag, raw)
	return ""
}

func writeCLIReadyRule(t *testing.T, dir string) {
	t.Helper()
	ls := ledger.NewState()
	ls.Rules["lr-cli-effort"] = &ledger.LedgerRule{
		ID: "lr-cli-effort", Kind: ledger.KindRule, Scope: "global",
		Text: "Check the synthetic CLI gate before closing", CompactText: "short",
		Status: ledger.StatusProposed,
	}
	if err := ledger.SaveState(dir, ls); err != nil {
		t.Fatalf("SaveState: %v", err)
	}
}

func TestRuleBackfillClaudeEffortMappingActualArgv(t *testing.T) {
	bin := t.TempDir()
	argv := filepath.Join(bin, "argv.txt")
	t.Setenv("ARGV_FILE", argv)
	script := writeFakeModelScript(t, bin, "claude", `{"is_error":false,"result":"{\"items\":[]}"}`)
	stateDir := t.TempDir()
	writeCLIReadyRule(t, stateDir)

	var out bytes.Buffer
	err := runRuleBackfillCommand([]string{
		"-state", stateDir, "-dry-run", "-model-cmd", script,
		"-model", "synthetic-model", "-effort", "minimal",
	}, &out)
	if err != nil {
		t.Fatalf("runRuleBackfillCommand: %v", err)
	}
	if got := argvAfterFlag(t, argv, "--effort"); got != "low" {
		t.Fatalf("claude --effort = %q, want low", got)
	}
}

func TestRuleBackfillPiThinkingAndCacheActualArgv(t *testing.T) {
	bin := t.TempDir()
	argv := filepath.Join(bin, "argv.txt")
	t.Setenv("ARGV_FILE", argv)
	writeFakeModelScript(t, bin, "pi", `{"items":[]}`)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	stateDir := t.TempDir()
	writeCLIReadyRule(t, stateDir)

	var out bytes.Buffer
	err := runRuleBackfillCommand([]string{
		"-state", stateDir, "-apply", "-pi", "-model", "synthetic-model",
		"-effort", "minimal",
	}, &out)
	if err != nil {
		t.Fatalf("runRuleBackfillCommand: %v", err)
	}
	if got := argvAfterFlag(t, argv, "--thinking"); got != "minimal" {
		t.Fatalf("pi --thinking = %q, want minimal", got)
	}
	cacheFiles, err := filepath.Glob(filepath.Join(stateDir, "model-cache", "*.json"))
	if err != nil || len(cacheFiles) == 0 {
		t.Fatalf("pi answer cache not written: files=%v err=%v", cacheFiles, err)
	}
}

func TestRuleBackfillCLIEffortCustomCommandUnchanged(t *testing.T) {
	if got := ruleBackfillCLIEffort("custom-model-runner", "minimal"); got != "minimal" {
		t.Fatalf("custom command effort = %q, want minimal", got)
	}
	if got := ruleBackfillCLIEffort("claude", "minimal"); got != "low" {
		t.Fatalf("claude effort = %q, want low", got)
	}
}
