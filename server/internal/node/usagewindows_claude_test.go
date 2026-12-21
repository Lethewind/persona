//go:build !node_shard || node_launcher

package node

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestClaudeCLIUsageRefreshProtocolFallbackThrottleAndCancel(t *testing.T) {
	useFakeClaudeUsageCLI(t)
	// Keep Codex CLI out of this test so only Claude is probed.
	prevCodex := codexUsageCLI
	codexUsageCLI = func() (string, error) { return "", os.ErrNotExist }
	t.Cleanup(func() { codexUsageCLI = prevCodex })

	home := t.TempDir()
	defaultDir := filepath.Join(home, ".claude")
	customDir := filepath.Join(home, ".claude-work")
	for _, d := range []string{defaultDir, customDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("PERSONA_TEST_CLAUDE_DEFAULT_DIR", defaultDir)

	n := &Node{home: home, dir: t.TempDir(), cdirs: newClaudeDirs()}
	n.cdirs.scan = func() map[int]procEnv { return nil }
	n.cdirs.known = []string{customDir}

	now := time.Now().UTC().Truncate(time.Second)
	prevNow := claudeUsageNow
	claudeUsageNow = func() time.Time { return now }
	t.Cleanup(func() { claudeUsageNow = prevNow })

	// Default dir answers via structured get_usage; custom dir rejects get_usage and falls back to -p /usage.
	writeClaudeUsageFixture(t, defaultDir, "control", fmt.Sprintf(`{
		"subscription_type":"pro",
		"rate_limits_available":true,
		"rate_limits":{
			"five_hour":{"utilization":44,"resets_at":%q},
			"seven_day":{"utilization":71,"resets_at":%q}
		}
	}`, now.Add(2*time.Hour).Format(time.RFC3339), now.Add(48*time.Hour).Format(time.RFC3339)))

	writeClaudeUsageFixture(t, customDir, "control", "unsupported")
	writeClaudeUsageFixture(t, customDir, "print", fmt.Sprintf(
		"You are currently using your subscription to power your Claude Code usage\n\nCurrent session: 19%% used · resets %s\n",
		now.Add(3*time.Hour).Format(time.RFC3339),
	))

	n.refreshUsageWindows(t.Context())
	snap := n.usageSnapshot()
	if len(snap.Accounts) != 2 {
		t.Fatalf("expected 2 Claude accounts, got %+v", snap.Accounts)
	}
	// Verify default dir ran with CLAUDE_CONFIG_DIR unset (macOS Keychain compatibility), custom dir with it set.
	if envSeen, err := os.ReadFile(filepath.Join(defaultDir, "fixture-config-dir-env")); err != nil || string(envSeen) != "<unset>" {
		t.Errorf("default dir CLAUDE_CONFIG_DIR = %q (err %v), want <unset>", string(envSeen), err)
	}
	if envSeen, err := os.ReadFile(filepath.Join(customDir, "fixture-config-dir-env")); err != nil || string(envSeen) != customDir {
		t.Errorf("custom dir CLAUDE_CONFIG_DIR = %q (err %v), want %q", string(envSeen), err, customDir)
	}

	var gotDefault, gotCustom bool
	for _, a := range snap.Accounts {
		if a.Name == "Claude Pro" && len(a.Windows) == 2 && a.Windows[0].UsedPercent == 44 {
			gotDefault = true
		}
		if a.Name == "Claude Pro" && len(a.Windows) == 1 && a.Windows[0].UsedPercent == 19 {
			gotCustom = true
		}
	}
	if !gotDefault || !gotCustom {
		t.Fatalf("unexpected accounts: %+v", snap.Accounts)
	}

	// Throttling: immediate second refresh (within min interval) and idle refresh (after min interval with no activity)
	// must not re-invoke the CLI.
	defaultCountBefore := readProbeCount(t, defaultDir)
	now = now.Add(2 * time.Minute)
	n.refreshUsageWindows(t.Context())
	if got := readProbeCount(t, defaultDir); got != defaultCountBefore {
		t.Fatalf("re-probed within min interval: %d -> %d", defaultCountBefore, got)
	}

	now = now.Add(10 * time.Minute)
	n.refreshUsageWindows(t.Context())
	if got := readProbeCount(t, defaultDir); got != defaultCountBefore {
		t.Fatalf("re-probed idle directory with no activity or reset: %d -> %d", defaultCountBefore, got)
	}

	// Activity (history.jsonl touched after last probe) triggers a re-probe after min interval.
	hist := filepath.Join(defaultDir, "history.jsonl")
	if err := os.WriteFile(hist, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(hist, now.Add(time.Second), now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	n.refreshUsageWindows(t.Context())
	if got := readProbeCount(t, defaultDir); got != defaultCountBefore+1 {
		t.Fatalf("expected re-probe after activity: %d -> %d", defaultCountBefore, got)
	}

	// Blocking probe must not block usageSnapshot, and setUsageWindows(false) cancels it.
	writeClaudeUsageFixture(t, defaultDir, "control", "block")
	if err := os.Chtimes(hist, now.Add(10*time.Minute), now.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	now = now.Add(11 * time.Minute)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		n.refreshUsageWindows(ctx)
	}()
	defer func() { cancel(); <-done }()
	waitFor(t, "claude usage probe start", func() bool {
		_, err := os.Stat(filepath.Join(defaultDir, "fixture-started"))
		return err == nil
	})
	respCh := make(chan proto.UsageSnapshot, 1)
	go func() { respCh <- n.usageSnapshot() }()
	select {
	case snap := <-respCh:
		if len(snap.Accounts) == 0 {
			t.Fatalf("expected cached accounts during probe, got %+v", snap)
		}
	case <-time.After(time.Second):
		t.Fatal("usageSnapshot blocked on in-flight Claude probe")
	}
	n.setUsageWindows(false)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("setUsageWindows(false) did not cancel in-flight Claude probe")
	}
	n.usageWin.mu.Lock()
	accountsAfter, probesAfter := n.usageWin.accounts, n.usageWin.claudeProbes
	n.usageWin.mu.Unlock()
	if accountsAfter != nil || probesAfter != nil {
		t.Fatalf("canceled refresh repopulated cache: accounts=%+v probes=%+v", accountsAfter, probesAfter)
	}
}

func TestClaudeCLIUsageKeepsDefaultEnvUnsetWithInheritedNonDefaultDir(t *testing.T) {
	useFakeClaudeUsageCLI(t)
	prevCodex := codexUsageCLI
	codexUsageCLI = func() (string, error) { return "", os.ErrNotExist }
	t.Cleanup(func() { codexUsageCLI = prevCodex })

	home := t.TempDir()
	defaultDir := filepath.Join(home, ".claude")
	inheritedDir := filepath.Join(home, ".claude-inherited")
	for _, d := range []string{defaultDir, inheritedDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", inheritedDir)
	t.Setenv("PERSONA_TEST_CLAUDE_DEFAULT_DIR", defaultDir)

	now := time.Now().UTC().Truncate(time.Second)
	writeClaudeUsageFixture(t, defaultDir, "control", fmt.Sprintf(`{
		"subscription_type":"pro",
		"rate_limits_available":true,
		"rate_limits":{"five_hour":{"utilization":20,"resets_at":%q}}
	}`, now.Add(2*time.Hour).Format(time.RFC3339)))
	writeClaudeUsageFixture(t, inheritedDir, "control", fmt.Sprintf(`{
		"subscription_type":"max",
		"rate_limits_available":true,
		"rate_limits":{"five_hour":{"utilization":60,"resets_at":%q}}
	}`, now.Add(3*time.Hour).Format(time.RFC3339)))

	n := &Node{home: home, dir: t.TempDir(), cdirs: newClaudeDirs()}
	n.cdirs.scan = func() map[int]procEnv { return nil }
	n.refreshUsageWindows(t.Context())

	if envSeen, err := os.ReadFile(filepath.Join(defaultDir, "fixture-config-dir-env")); err != nil || string(envSeen) != "<unset>" {
		t.Errorf("default dir CLAUDE_CONFIG_DIR = %q (err %v), want <unset> even when inherited dir points elsewhere", string(envSeen), err)
	}
	if envSeen, err := os.ReadFile(filepath.Join(inheritedDir, "fixture-config-dir-env")); err != nil || string(envSeen) != inheritedDir {
		t.Errorf("inherited dir CLAUDE_CONFIG_DIR = %q (err %v), want %q", string(envSeen), err, inheritedDir)
	}
	if snap := n.usageSnapshot(); len(snap.Accounts) != 2 {
		t.Fatalf("expected 2 Claude accounts, got %+v", snap.Accounts)
	}
}

func TestClaudeCLIUsageSkipsSpawnWhenSingleDirStatusLineIsFresh(t *testing.T) {
	useFakeClaudeUsageCLI(t)
	prevCodex := codexUsageCLI
	codexUsageCLI = func() (string, error) { return "", os.ErrNotExist }
	t.Cleanup(func() { codexUsageCLI = prevCodex })

	home := t.TempDir()
	defaultDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(defaultDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("PERSONA_TEST_CLAUDE_DEFAULT_DIR", defaultDir)

	nodeDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(nodeDir, "usage"), 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	drop := fmt.Sprintf(`{"rate_limits":{"five_hour":{"used_percentage":25,"resets_at":%d}}}`, now.Add(2*time.Hour).Unix())
	if err := os.WriteFile(filepath.Join(nodeDir, "usage", "claude.json"), []byte(drop), 0o600); err != nil {
		t.Fatal(err)
	}

	n := &Node{home: home, dir: nodeDir, cdirs: newClaudeDirs()}
	n.cdirs.scan = func() map[int]procEnv { return nil }
	n.refreshUsageWindows(t.Context())
	if got := readProbeCount(t, defaultDir); got != 0 {
		t.Fatalf("expected no CLI spawn when single-dir status line is fresh, got %d", got)
	}
	if snap := n.usageSnapshot(); len(snap.Accounts) != 1 || snap.Accounts[0].Windows[0].UsedPercent != 25 {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
}

func TestClaudeCLIUsageInitializeFailureDoesNotFallbackAndModelTurnDisablesPrint(t *testing.T) {
	useFakeClaudeUsageCLI(t)
	prevCodex := codexUsageCLI
	codexUsageCLI = func() (string, error) { return "", os.ErrNotExist }
	t.Cleanup(func() { codexUsageCLI = prevCodex })

	home := t.TempDir()
	defaultDir := filepath.Join(home, ".claude")
	fallbackDir := filepath.Join(home, ".claude-old")
	for _, d := range []string{defaultDir, fallbackDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("PERSONA_TEST_CLAUDE_DEFAULT_DIR", defaultDir)

	now := time.Now().UTC().Truncate(time.Second)
	prevNow := claudeUsageNow
	claudeUsageNow = func() time.Time { return now }
	t.Cleanup(func() { claudeUsageNow = prevNow })

	// defaultDir crashes during initialize: must NOT fall back to `-p /usage`.
	writeClaudeUsageFixture(t, defaultDir, "control", "init-crash")
	writeClaudeUsageFixture(t, defaultDir, "print", fmt.Sprintf("Current session: 15%% used · resets %s\n", now.Add(2*time.Hour).Format(time.RFC3339)))

	// fallbackDir rejects get_usage as unsupported, then `-p /usage` returns a billed model turn: must be rejected and
	// disable further `-p /usage` fallbacks for that directory.
	writeClaudeUsageFixture(t, fallbackDir, "control", "unsupported")
	writeClaudeUsageFixture(t, fallbackDir, "print", `[{"type":"assistant","message":{"role":"assistant","content":"hi"}},{"type":"result","subtype":"success","total_cost_usd":0.01,"duration_api_ms":700,"result":"Current session: 50% used"}]`)

	n := &Node{home: home, dir: t.TempDir(), cdirs: newClaudeDirs()}
	n.cdirs.scan = func() map[int]procEnv { return nil }
	n.cdirs.known = []string{fallbackDir}

	n.refreshUsageWindows(t.Context())
	if got := readProbeCount(t, defaultDir); got != 1 {
		t.Fatalf("initialize crash triggered fallback spawn: count=%d, want 1", got)
	}
	if got := readProbeCount(t, fallbackDir); got != 2 {
		t.Fatalf("expected 1 control + 1 print probe on first unsupported run, got %d", got)
	}
	if snap := n.usageSnapshot(); len(snap.Accounts) != 0 {
		t.Fatalf("expected no accounts from crashed/billed probes, got %+v", snap.Accounts)
	}

	// Next active probe on fallbackDir must skip `-p /usage` now that modelTurn disabled it.
	hist := filepath.Join(fallbackDir, "history.jsonl")
	if err := os.WriteFile(hist, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(hist, now.Add(time.Second), now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	// Past the idle backoff as well: a directory with no windows waits for it however active it is (#25907), and the
	// control step running again is what shows the print fallback stays off.
	now = now.Add(usagequota.ClaudeIdleBackoff + time.Minute)
	n.refreshUsageWindows(t.Context())
	if got := readProbeCount(t, fallbackDir); got != 3 {
		t.Fatalf("expected no second print fallback after modelTurn, got %d total spawns", got)
	}
}

func TestClaudeCLIUsageRetainsNewerCLISampleAfterStatusLineAges(t *testing.T) {
	useFakeClaudeUsageCLI(t)
	prevCodex := codexUsageCLI
	codexUsageCLI = func() (string, error) { return "", os.ErrNotExist }
	t.Cleanup(func() { codexUsageCLI = prevCodex })

	home := t.TempDir()
	defaultDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(defaultDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("PERSONA_TEST_CLAUDE_DEFAULT_DIR", defaultDir)

	nodeDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(nodeDir, "usage"), 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	prevNow := claudeUsageNow
	claudeUsageNow = func() time.Time { return now }
	t.Cleanup(func() { claudeUsageNow = prevNow })

	resetAt := now.Add(2 * time.Hour)
	writeClaudeUsageFixture(t, defaultDir, "control", fmt.Sprintf(`{
		"subscription_type":"pro",
		"rate_limits_available":true,
		"rate_limits":{"five_hour":{"utilization":45,"resets_at":%q}}
	}`, resetAt.Format(time.RFC3339)))

	n := &Node{home: home, dir: nodeDir, cdirs: newClaudeDirs()}
	n.cdirs.scan = func() map[int]procEnv { return nil }

	// First refresh collects the newer CLI sample (45% at now).
	n.refreshUsageWindows(t.Context())

	// A fresh status-line drop (31% at now-2m) arrives for the same account.
	statusPath := filepath.Join(nodeDir, "usage", "claude.json")
	drop := fmt.Sprintf(`{"rate_limits":{"five_hour":{"used_percentage":31,"resets_at":%d}}}`, resetAt.Unix())
	if err := os.WriteFile(statusPath, []byte(drop), 0o600); err != nil {
		t.Fatal(err)
	}
	statusTime := now.Add(-2 * time.Minute)
	if err := os.Chtimes(statusPath, statusTime, statusTime); err != nil {
		t.Fatal(err)
	}
	n.refreshUsageWindows(t.Context())

	// While status-line is fresh (2m old <= 15m), status-line wins.
	snap := n.usageSnapshot()
	if len(snap.Accounts) != 1 || snap.Accounts[0].Windows[0].UsedPercent != 31 {
		t.Fatalf("expected fresh status-line sample (31%%), got %+v", snap.Accounts)
	}

	// Once status-line ages past 15m without any new CLI probe, the preserved newer CLI sample (45%) takes over.
	now = now.Add(20 * time.Minute)
	snap = n.usageSnapshot()
	if len(snap.Accounts) != 1 || snap.Accounts[0].Name != "Claude Pro" || snap.Accounts[0].Windows[0].UsedPercent != 45 {
		t.Fatalf("expected preserved newer CLI sample (45%%) after status-line aged, got %+v", snap.Accounts)
	}
}

func TestClaudeCLIUsageFallsBackWhenGetUsageReturnsNoWindows(t *testing.T) {
	useFakeClaudeUsageCLI(t)
	prevCodex := codexUsageCLI
	codexUsageCLI = func() (string, error) { return "", os.ErrNotExist }
	t.Cleanup(func() { codexUsageCLI = prevCodex })

	home := t.TempDir()
	maxDir := filepath.Join(home, ".claude")
	apiDir := filepath.Join(home, ".claude-api")
	for _, d := range []string{maxDir, apiDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("PERSONA_TEST_CLAUDE_DEFAULT_DIR", maxDir)

	now := time.Now().UTC().Truncate(time.Second)
	prevNow := claudeUsageNow
	claudeUsageNow = func() time.Time { return now }
	t.Cleanup(func() { claudeUsageNow = prevNow })

	// Fresh process reports rate_limits_available: true with rate_limits: null; `-p /usage` returns limits[].
	writeClaudeUsageFixture(t, maxDir, "control", `{"subscription_type":"max","rate_limits_available":true,"rate_limits":null}`)
	writeClaudeUsageFixture(t, maxDir, "print", fmt.Sprintf(`[
		{"type":"system","subtype":"init"},
		{"type":"assistant","usage_report":{
			"session":{"total_cost_usd":0,"total_api_duration_ms":0},
			"rate_limits":{"limits":[
				{"kind":"session","percent":34,"resets_at":%q},
				{"kind":"weekly_all","percent":52,"resets_at":%q},
				{"kind":"weekly_scoped","percent":12,"resets_at":%q,"scope":{"model":{"display_name":"Sonnet"}}}
			]}
		}},
		{"type":"result","subtype":"success","is_error":false,"result":""}
	]`,
		now.Add(2*time.Hour).Format(time.RFC3339),
		now.Add(72*time.Hour).Format(time.RFC3339),
		now.Add(72*time.Hour).Format(time.RFC3339),
	))

	// Authoritative rate_limits_available: false must still NOT fall back to `-p /usage`.
	writeClaudeUsageFixture(t, apiDir, "control", `{"rate_limits_available":false,"rate_limits":null}`)
	writeClaudeUsageFixture(t, apiDir, "print", fmt.Sprintf("Current session: 99%% used · resets %s\n", now.Add(2*time.Hour).Format(time.RFC3339)))

	n := &Node{home: home, dir: t.TempDir(), cdirs: newClaudeDirs()}
	n.cdirs.scan = func() map[int]procEnv { return nil }
	n.cdirs.known = []string{apiDir}

	n.refreshUsageWindows(t.Context())
	if got := readProbeCount(t, maxDir); got != 2 {
		t.Fatalf("expected 1 control + 1 print probe for empty get_usage, got %d", got)
	}
	if got := readProbeCount(t, apiDir); got != 1 {
		t.Fatalf("rate_limits_available:false triggered print fallback: count=%d, want 1", got)
	}
	snap := n.usageSnapshot()
	if len(snap.Accounts) != 1 {
		t.Fatalf("expected 1 Claude account, got %+v", snap.Accounts)
	}
	acct := snap.Accounts[0]
	if acct.Name != "Claude Max" || acct.Plan != "max" || len(acct.Windows) != 3 {
		t.Fatalf("unexpected account: %+v", acct)
	}
	if acct.Windows[0].Label != "5h" || acct.Windows[0].UsedPercent != 34 ||
		acct.Windows[1].Label != "7d" || acct.Windows[1].Model != "" || acct.Windows[1].UsedPercent != 52 ||
		acct.Windows[2].Label != "7d" || acct.Windows[2].Model != "Sonnet" || acct.Windows[2].UsedPercent != 12 {
		t.Fatalf("unexpected windows: %+v", acct.Windows)
	}
}

func TestClaudeCLIUsageRunsThroughLoginShellWrapper(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX interactive shell rc files")
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	prevCmd := claudeUsageCommand
	claudeUsageCommand = defaultClaudeUsageCommand
	t.Cleanup(func() { claudeUsageCommand = prevCmd })
	prevCodex := codexUsageCLI
	codexUsageCLI = func() (string, error) { return "", os.ErrNotExist }
	t.Cleanup(func() { codexUsageCLI = prevCodex })

	home := t.TempDir()
	defaultDir := filepath.Join(home, ".claude")
	customDir := filepath.Join(home, ".claude-work")
	for _, d := range []string{defaultDir, customDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// Write both .zshrc and .bashrc so loginShellProgram() finds the shell function wrapper on zsh and bash hosts.
	rc := "echo 'rc-welcome-banner'\n" +
		"export CLAUDE_CONFIG_DIR=/should/be/overridden\n" +
		"claude() {\n" +
		"  PERSONA_TEST_CLAUDE_WRAPPER=1 " + shellQuote(binary) + " -- \"$@\"\n" +
		"}\n"
	for _, name := range []string{".zshrc", ".bashrc"} {
		if err := os.WriteFile(filepath.Join(home, name), []byte(rc), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("ZDOTDIR", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("PERSONA_TEST_CLAUDE_USAGE_CLI", "1")
	t.Setenv("PERSONA_TEST_REQUIRE_WRAPPER", "1")
	t.Setenv("PERSONA_TEST_CLAUDE_DEFAULT_DIR", defaultDir)

	now := time.Now().UTC().Truncate(time.Second)
	prevNow := claudeUsageNow
	claudeUsageNow = func() time.Time { return now }
	t.Cleanup(func() { claudeUsageNow = prevNow })

	// Default dir: wrapper-gated get_usage returns rate_limits: null, falling back to -p /usage through the wrapper.
	writeClaudeUsageFixture(t, defaultDir, "control", `{"subscription_type":"max","rate_limits_available":true,"rate_limits":null}`)
	writeClaudeUsageFixture(t, defaultDir, "print", fmt.Sprintf("[wrapper] ok\n[{\"type\":\"assistant\",\"usage_report\":{\"session\":{\"total_cost_usd\":0,\"total_api_duration_ms\":0},\"rate_limits\":{\"limits\":[{\"kind\":\"session\",\"percent\":41,\"resets_at\":%q}]}}},{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"result\":\"\"}]\n",
		now.Add(2*time.Hour).Format(time.RFC3339),
	))
	// Custom dir: direct get_usage through the same wrapper.
	writeClaudeUsageFixture(t, customDir, "control", fmt.Sprintf(`{"subscription_type":"pro","rate_limits_available":true,"rate_limits":{"five_hour":{"utilization":23,"resets_at":%q}}}`,
		now.Add(3*time.Hour).Format(time.RFC3339),
	))

	n := &Node{home: home, dir: t.TempDir(), cdirs: newClaudeDirs()}
	n.cdirs.scan = func() map[int]procEnv { return nil }
	n.cdirs.known = []string{customDir}

	n.refreshUsageWindows(t.Context())
	if envSeen, err := os.ReadFile(filepath.Join(defaultDir, "fixture-config-dir-env")); err != nil || string(envSeen) != "<unset>" {
		t.Errorf("default dir CLAUDE_CONFIG_DIR = %q (err %v), want <unset>", string(envSeen), err)
	}
	if envSeen, err := os.ReadFile(filepath.Join(customDir, "fixture-config-dir-env")); err != nil || string(envSeen) != customDir {
		t.Errorf("custom dir CLAUDE_CONFIG_DIR = %q (err %v), want %q", string(envSeen), err, customDir)
	}
	snap := n.usageSnapshot()
	if len(snap.Accounts) != 2 {
		t.Fatalf("expected 2 Claude accounts via login shell wrapper, got %+v", snap.Accounts)
	}
	var gotMax, gotPro bool
	for _, a := range snap.Accounts {
		if a.Name == "Claude Max" && a.Plan == "max" && len(a.Windows) == 1 && a.Windows[0].UsedPercent == 41 {
			gotMax = true
		}
		if a.Name == "Claude Pro" && a.Plan == "pro" && len(a.Windows) == 1 && a.Windows[0].UsedPercent == 23 {
			gotPro = true
		}
	}
	if !gotMax || !gotPro {
		t.Fatalf("unexpected accounts from login shell wrapper: %+v", snap.Accounts)
	}
}

// The probe's claude ends on the end of its input, as Claude Code does, so it removes its own sessions/<pid>.json:
// killed at once it left a file per probe in every config directory. And what it writes there is not activity: timed
// from its start, its own file made each directory look active at the next round, probed every five minutes for good
// (#19447). A claude of the user's still is.
func TestClaudeUsageProbeLeavesNoRegistrationAndIsNotItsOwnActivity(t *testing.T) {
	useFakeClaudeUsageCLI(t)
	prevCodex := codexUsageCLI
	codexUsageCLI = func() (string, error) { return "", os.ErrNotExist }
	t.Cleanup(func() { codexUsageCLI = prevCodex })

	home := t.TempDir()
	defaultDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(defaultDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("PERSONA_TEST_CLAUDE_DEFAULT_DIR", defaultDir)
	t.Setenv("PERSONA_TEST_CLAUDE_USAGE_REGISTER", "1")

	var ahead time.Duration // the clock runs, so the probe's writes fall between its start and its end
	prevNow := claudeUsageNow
	claudeUsageNow = func() time.Time { return time.Now().Add(ahead) }
	t.Cleanup(func() { claudeUsageNow = prevNow })
	writeClaudeUsageFixture(t, defaultDir, "control", fmt.Sprintf(`{"subscription_type":"max","rate_limits_available":true,
		"rate_limits":{"five_hour":{"utilization":12,"resets_at":%q}}}`, time.Now().Add(4*time.Hour).Format(time.RFC3339)))

	n := &Node{home: home, dir: t.TempDir(), cdirs: newClaudeDirs()}
	n.cdirs.scan = func() map[int]procEnv { return nil }
	n.refreshUsageWindows(t.Context())
	if got := readProbeCount(t, defaultDir); got != 1 {
		t.Fatalf("first round ran %d probes, want 1", got)
	}
	if snap := n.usageSnapshot(); len(snap.Accounts) != 1 {
		t.Fatalf("first round read %+v", snap.Accounts)
	}
	if left, _ := filepath.Glob(filepath.Join(defaultDir, "sessions", "*.json")); len(left) != 0 {
		t.Fatalf("the probe's claude left %v", left)
	}

	ahead += 10 * time.Minute
	n.refreshUsageWindows(t.Context())
	if got := readProbeCount(t, defaultDir); got != 1 {
		t.Fatalf("the probe's own files counted as activity: %d probes, want 1", got)
	}

	hist := filepath.Join(defaultDir, "history.jsonl") // the user's claude, after the last probe
	if err := os.WriteFile(hist, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// File times come from a coarse clock that may lag time.Now by a tick: a second later is surely after the probe.
	later := time.Now().Add(time.Second)
	if err := os.Chtimes(hist, later, later); err != nil {
		t.Fatal(err)
	}
	ahead += 10 * time.Minute
	n.refreshUsageWindows(t.Context())
	if got := readProbeCount(t, defaultDir); got != 2 {
		t.Fatalf("activity after the probe ran %d probes in all, want 2", got)
	}
}

// probeSettingsRecord is one claude invocation's --settings, as the fake CLI saw it.
type probeSettingsRecord struct {
	Path     string
	Mode     string
	Settings map[string]any
}

func readProbeSettings(t *testing.T, dir string) []probeSettingsRecord {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "fixture-settings"))
	if err != nil {
		t.Fatalf("no probe settings recorded in %s: %v", dir, err)
	}
	var out []probeSettingsRecord
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var rec struct {
			Path     string         `json:"path"`
			Mode     string         `json:"mode"`
			Settings map[string]any `json:"settings"`
		}
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("probe settings record %q: %v", line, err)
		}
		out = append(out, probeSettingsRecord{Path: rec.Path, Mode: rec.Mode, Settings: rec.Settings})
	}
	return out
}

// A config directory that keeps its routing in its own settings.json must be probed with it (#25907): without it the
// probe signed in on the default credential path, answered no windows, and that fallback disturbed a live session of
// the launcher using the same directory. Each directory gets its own file's sign-in keys, and none of the rest of it.
func TestClaudeUsageProbeCarriesEachConfigDirsSignInSettings(t *testing.T) {
	useFakeClaudeUsageCLI(t)
	// Keep Codex CLI out of this test so only Claude is probed.
	prevCodex := codexUsageCLI
	codexUsageCLI = func() (string, error) { return "", os.ErrNotExist }
	t.Cleanup(func() { codexUsageCLI = prevCodex })

	home := t.TempDir()
	defaultDir := filepath.Join(home, ".claude")
	customDir := filepath.Join(home, ".claude-work")
	for _, d := range []string{defaultDir, customDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("PERSONA_TEST_CLAUDE_DEFAULT_DIR", defaultDir)

	n := &Node{home: home, dir: t.TempDir(), cdirs: newClaudeDirs()}
	n.cdirs.scan = func() map[int]procEnv { return nil }
	n.cdirs.known = []string{customDir}

	reset := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
	for _, d := range []string{defaultDir, customDir} {
		writeClaudeUsageFixture(t, d, "control", fmt.Sprintf(`{
			"subscription_type":"pro",
			"rate_limits_available":true,
			"rate_limits":{"five_hour":{"utilization":44,"resets_at":%q}}
		}`, reset))
	}
	if err := os.WriteFile(filepath.Join(defaultDir, "settings.json"), []byte(`{
		"env":{"ANTHROPIC_BASE_URL":"http://default.example","HTTPS_PROXY":"http://proxy.example:8080"},
		"model":"claude-opus-5-5",
		"apiKeyHelper":"/usr/local/bin/key-helper",
		"hooks":{"PreToolUse":[{"hooks":[]}]},
		"statusLine":{"type":"command","command":"npx statusline"},
		"permissions":{"allow":["Bash(ls:*)"]},
		"outputStyle":"Explanatory",
		"enableAllProjectMcpServers":true
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(customDir, "settings.json"), []byte(`{
		"env":{"ANTHROPIC_BASE_URL":"http://work.example","ANTHROPIC_AUTH_TOKEN":"placeholder"},
		"model":"claude-opus-5-5",
		"enabledPlugins":{"someone@marketplace":true}
	}`), 0o600); err != nil {
		t.Fatal(err)
	}

	n.refreshUsageWindows(t.Context())

	for _, tc := range []struct {
		dir   string
		env   map[string]any
		extra map[string]any
	}{
		{
			dir:   defaultDir,
			env:   map[string]any{"ANTHROPIC_BASE_URL": "http://default.example", "HTTPS_PROXY": "http://proxy.example:8080"},
			extra: map[string]any{"apiKeyHelper": "/usr/local/bin/key-helper"},
		},
		{
			dir: customDir,
			env: map[string]any{"ANTHROPIC_BASE_URL": "http://work.example", "ANTHROPIC_AUTH_TOKEN": "placeholder"},
		},
	} {
		got := readProbeSettings(t, tc.dir)
		if len(got) != 1 {
			t.Fatalf("%s: %d probes recorded, want 1: %+v", tc.dir, len(got), got)
		}
		if got[0].Mode != "-rw-------" {
			t.Errorf("%s: settings file mode %q, want -rw------- (it can hold a launcher's token)", tc.dir, got[0].Mode)
		}
		if _, err := os.Stat(got[0].Path); !os.IsNotExist(err) {
			t.Errorf("%s: the settings file outlived the probe (%v), want it removed with the probe's temp dir", tc.dir, err)
		}
		s := got[0].Settings
		if s["disableAllHooks"] != true {
			t.Errorf("%s: disableAllHooks = %v, want true", tc.dir, s["disableAllHooks"])
		}
		if s["model"] != "claude-opus-5-5" {
			t.Errorf("%s: model = %v, want the directory's own", tc.dir, s["model"])
		}
		env, _ := s["env"].(map[string]any)
		for name, want := range tc.env {
			if env[name] != want {
				t.Errorf("%s: env %s = %v, want %q", tc.dir, name, env[name], want)
			}
		}
		for name, want := range tc.extra {
			if s[name] != want {
				t.Errorf("%s: %s = %v, want %v", tc.dir, name, s[name], want)
			}
		}
		for _, name := range []string{"hooks", "statusLine", "permissions", "outputStyle", "enableAllProjectMcpServers", "enabledPlugins"} {
			if _, ok := s[name]; ok {
				t.Errorf("%s: %s reached the probe's settings, want the file's non-sign-in keys out of a background poll", tc.dir, name)
			}
		}
	}
}

// A directory with no settings.json, or one Claude Code could not read, is probed exactly as before: hooks off alone.
func TestClaudeUsageProbeSettingsWithoutUsableDirFile(t *testing.T) {
	useFakeClaudeUsageCLI(t)
	prevCodex := codexUsageCLI
	codexUsageCLI = func() (string, error) { return "", os.ErrNotExist }
	t.Cleanup(func() { codexUsageCLI = prevCodex })

	home := t.TempDir()
	defaultDir := filepath.Join(home, ".claude")
	customDir := filepath.Join(home, ".claude-work")
	for _, d := range []string{defaultDir, customDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("PERSONA_TEST_CLAUDE_DEFAULT_DIR", defaultDir)

	n := &Node{home: home, dir: t.TempDir(), cdirs: newClaudeDirs()}
	n.cdirs.scan = func() map[int]procEnv { return nil }
	n.cdirs.known = []string{customDir}

	reset := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
	for _, d := range []string{defaultDir, customDir} {
		writeClaudeUsageFixture(t, d, "control", fmt.Sprintf(`{
			"subscription_type":"pro",
			"rate_limits_available":true,
			"rate_limits":{"five_hour":{"utilization":44,"resets_at":%q}}
		}`, reset))
	}
	// defaultDir: no settings.json at all. customDir: one Claude Code could not read.
	if err := os.WriteFile(filepath.Join(customDir, "settings.json"), []byte(`{"env":`), 0o600); err != nil {
		t.Fatal(err)
	}

	n.refreshUsageWindows(t.Context())

	for _, dir := range []string{defaultDir, customDir} {
		got := readProbeSettings(t, dir)
		if len(got) != 1 {
			t.Fatalf("%s: %d probes recorded, want 1: %+v", dir, len(got), got)
		}
		if len(got[0].Settings) != 1 || got[0].Settings["disableAllHooks"] != true {
			t.Errorf("%s: settings = %v, want hooks off alone", dir, got[0].Settings)
		}
	}
}

// A directory that answered no windows waits for the idle backoff however active it is: activity there cannot make a
// probe that cannot sign in succeed, and a round costs one process per directory (#25907).

func TestReadClaudeLocalPlanAndApply(t *testing.T) {
	home := t.TempDir()
	custom := filepath.Join(home, "custom-claude")
	if err := os.MkdirAll(custom, 0o700); err != nil {
		t.Fatal(err)
	}
	// Missing file returns empty without error.
	if got := readClaudeLocalPlan(claudeGlobalConfigPath(home, "")); got.plan != "" {
		t.Fatalf("missing file returned %+v", got)
	}
	// Directory in place of .claude.json returns empty without error.
	dirAsFile := filepath.Join(t.TempDir(), ".claude.json")
	if err := os.MkdirAll(dirAsFile, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := readClaudeLocalPlan(dirAsFile); got.plan != "" {
		t.Fatalf("directory path returned %+v", got)
	}

	defaultCfg := claudeGlobalConfigPath(home, "")
	if err := os.WriteFile(defaultCfg, []byte(`{"oauthAccount":{"planDisplayName":"Ultra","organizationType":"claude_max"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readClaudeLocalPlan(defaultCfg); got.plan != "ultra" || !got.fromDisplayName {
		t.Fatalf("default config plan = %+v, want ultra (display)", got)
	}
	// Updating the file invalidates the stat cache.
	if err := os.WriteFile(defaultCfg, []byte(`{"oauthAccount":{"organizationRateLimitTier":"default_claude_max_20x"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(defaultCfg, future, future)
	if got := readClaudeLocalPlan(defaultCfg); got.plan != "max 20x" || got.fromDisplayName {
		t.Fatalf("updated config plan = %+v, want max 20x", got)
	}

	// Custom CLAUDE_CONFIG_DIR reads <configDir>/.claude.json independently of ~/.claude.json.
	customCfg := claudeGlobalConfigPath(home, custom)
	if err := os.WriteFile(customCfg, []byte(`{"oauthAccount":{"organizationType":"claude_team"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readClaudeLocalPlan(customCfg); got.plan != "team" {
		t.Fatalf("custom config plan = %+v, want team", got)
	}

	// The pure applyClaudeLocalPlan plan/name matrix (empty fill, displayName
	// override, same-family refinement, unrelated-tier preservation and the
	// generic same-family downgrade guard) moved to
	// agentexec/usagequota/claude_plan_apply_rules_test.go as
	// TestApplyClaudeLocalPlanMatrix (W10-1b4, #33387); the filesystem and
	// stat-cache behavior below stays with this Node-hosted test.

	// Oversized file beyond claudeLocalPlanMaxBytes degrades cleanly to empty.
	prevMax := claudeLocalPlanMaxBytes
	claudeLocalPlanMaxBytes = 32
	t.Cleanup(func() { claudeLocalPlanMaxBytes = prevMax })
	oversized := filepath.Join(t.TempDir(), ".claude.json")
	if err := os.WriteFile(oversized, []byte(`{"oauthAccount":{"planDisplayName":"Ultra","padding":"1234567890"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readClaudeLocalPlan(oversized); got.plan != "" {
		t.Fatalf("oversized file returned %+v, want empty", got)
	}
	claudeLocalPlanMaxBytes = prevMax

	// Atomic rename replacement with identical size and timestamp still invalidates cache via os.SameFile.
	sameSizeDir := t.TempDir()
	sameSizePath := filepath.Join(sameSizeDir, ".claude.json")
	fixedTime := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	bodyA := `{"oauthAccount":{"planDisplayName":"Pro"}}`
	bodyB := `{"oauthAccount":{"planDisplayName":"Max"}}`
	if len(bodyA) != len(bodyB) {
		t.Fatalf("fixture bodies differ in size: %d vs %d", len(bodyA), len(bodyB))
	}
	if err := os.WriteFile(sameSizePath, []byte(bodyA), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(sameSizePath, fixedTime, fixedTime)
	if got := readClaudeLocalPlan(sameSizePath); got.plan != "pro" {
		t.Fatalf("initial same-size read = %+v, want pro", got)
	}
	tmpReplacement := filepath.Join(sameSizeDir, ".claude.json.tmp")
	if err := os.WriteFile(tmpReplacement, []byte(bodyB), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(tmpReplacement, fixedTime, fixedTime)
	if err := os.Rename(tmpReplacement, sameSizePath); err != nil {
		t.Fatal(err)
	}
	if got := readClaudeLocalPlan(sameSizePath); got.plan != "max" {
		t.Fatalf("post-rename same-size/same-mtime read = %+v, want max", got)
	}
}

func TestRestoreUsageWindowsSanitizesContaminatedClaudeDetails(t *testing.T) {
	now := time.Now().Truncate(time.Second).UTC()
	r5 := now.Add(2 * time.Hour)
	nodeDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(nodeDir, "usage"), 0o700); err != nil {
		t.Fatal(err)
	}
	// Legacy/contaminated persisted state: named seat carries stale heuristic top-level Plan/Name.
	legacy := map[string]proto.UsageNodeAccount{
		"claude:claude-a.json": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude Max 20x", Plan: "max 20x", SampledAt: now.Add(-time.Minute),
				Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 22, ResetsAt: &r5}},
			},
			Details: &proto.UsageAccountDetails{Email: "other@example.com"},
		},
	}
	raw, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nodeDir, "usage", "windows.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	n := &Node{dir: nodeDir}
	n.restoreUsageWindows(now)
	n.usageWin.mu.Lock()
	restored := n.usageWin.accounts["claude:claude-a.json"]
	dirty := n.usageWin.dirty
	n.usageWin.mu.Unlock()
	if !dirty {
		t.Fatalf("expected restoreUsageWindows to mark sanitized state dirty")
	}
	if restored.Plan != "" || restored.Name != "Claude" || restored.Details == nil || restored.Details.Email != "other@example.com" {
		t.Fatalf("restored named seat was not sanitized: %+v", restored)
	}

	// formatUsageSnapshot also sanitizes directly even if dedupeClaudeUsage returns early.
	snap := formatUsageSnapshot(maps.Clone(legacy), now)
	if len(snap.Accounts) != 1 || snap.Accounts[0].Plan != "" || snap.Accounts[0].Name != "Claude" ||
		snap.Accounts[0].Details == nil || snap.Accounts[0].Details.Email != "other@example.com" {
		t.Fatalf("formatUsageSnapshot did not sanitize contaminated named seat: %+v", snap.Accounts)
	}
}

func TestCollectUsageWindowsEnrichesUnambiguousClaudeStatusDrop(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	resets := now.Add(2 * time.Hour).Unix()
	dropBody := fmt.Sprintf(`{"rate_limits":{"five_hour":{"used_percentage":25,"resets_at":%d}}}`, resets)

	// Single unnamed status drop + single Claude config dir -> unambiguously enriched from ~/.claude.json.
	home := t.TempDir()
	nodeDir := t.TempDir()
	defaultDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(defaultDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(nodeDir, "usage"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"oauthAccount":{"planDisplayName":"Ultra"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nodeDir, "usage", "claude.json"), []byte(dropBody), 0o600); err != nil {
		t.Fatal(err)
	}
	n := &Node{home: home, dir: nodeDir}
	found := n.collectUsageWindowsWithClaudeDirs(now, nil, []string{defaultDir})
	got, ok := found["claude:claude.json"]
	if !ok || got.Plan != "ultra" || got.Name != "Claude Ultra" {
		t.Fatalf("single drop + single dir = %+v (ok=%v), want plan=ultra name=Claude Ultra", got, ok)
	}

	// Multiple Claude config dirs -> ambiguous, must NOT guess.
	workDir := filepath.Join(home, ".claude-work")
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		t.Fatal(err)
	}
	multiDirFound := n.collectUsageWindowsWithClaudeDirs(now, nil, []string{defaultDir, workDir})
	if a := multiDirFound["claude:claude.json"]; a.Plan != "" || a.Name != "Claude" {
		t.Fatalf("single drop + multiple dirs guessed plan: %+v", a)
	}

	// Multiple status-line drops -> ambiguous, must NOT guess.
	if err := os.WriteFile(filepath.Join(nodeDir, "usage", "claude-work.json"), []byte(dropBody), 0o600); err != nil {
		t.Fatal(err)
	}
	multiDropFound := n.collectUsageWindowsWithClaudeDirs(now, nil, []string{defaultDir})
	if multiDropFound["claude:claude.json"].Plan != "" || multiDropFound["claude:claude-work.json"].Plan != "" {
		t.Fatalf("multiple drops guessed plan: %+v", multiDropFound)
	}
}

func TestClaudeConfigPathForDirDistinguishesExplicitDefaultProfile(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	now := time.Now().Truncate(time.Second)
	resets := now.Add(2 * time.Hour).Unix()
	dropBody := fmt.Sprintf(`{"rate_limits":{"five_hour":{"used_percentage":25,"resets_at":%d}}}`, resets)

	setup := func(t *testing.T, writeRoot, writeExplicit bool) (*Node, string) {
		t.Helper()
		home := t.TempDir()
		nodeDir := t.TempDir()
		defaultDir := filepath.Join(home, ".claude")
		if err := os.MkdirAll(defaultDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(nodeDir, "usage"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(nodeDir, "usage", "claude.json"), []byte(dropBody), 0o600); err != nil {
			t.Fatal(err)
		}
		if writeRoot {
			if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"oauthAccount":{"planDisplayName":"Ultra"}}`), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if writeExplicit {
			if err := os.WriteFile(filepath.Join(defaultDir, ".claude.json"), []byte(`{"oauthAccount":{"planDisplayName":"Pro"}}`), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return &Node{home: home, dir: nodeDir}, defaultDir
	}

	// 1. Node env CLAUDE_CONFIG_DIR unset, but claude_start_dir explicitly selects ~/.claude:
	//    must read ~/.claude/.claude.json (Pro), NEVER ~/.claude.json (Ultra).
	nStart, defaultDir := setup(t, true, true)
	start := defaultDir
	nStart.claudeStartDir.Store(&start)
	foundStart := nStart.collectUsageWindowsWithClaudeDirs(now, nil, []string{defaultDir})
	if got := foundStart["claude:claude.json"]; got.Plan != "pro" || got.Name != "Claude Pro" {
		t.Fatalf("claude_start_dir=~/.claude got %+v, want plan=pro name=Claude Pro", got)
	}

	// 2. Both ~/.claude.json (Ultra) and ~/.claude/.claude.json (Pro) exist with no explicit plain-claude
	//    pinning (e.g. a launcher or shell ran CLAUDE_CONFIG_DIR=~/.claude): ambiguous, must NOT label Ultra.
	nDual, defaultDir2 := setup(t, true, true)
	foundDual := nDual.collectUsageWindowsWithClaudeDirs(now, nil, []string{defaultDir2})
	if got := foundDual["claude:claude.json"]; got.Plan != "" || got.Name != "Claude" {
		t.Fatalf("dual ~/.claude.json + ~/.claude/.claude.json guessed %+v, want empty plan", got)
	}

	// 3. Managed launcher explicitly sets CLAUDE_CONFIG_DIR=~/.claude while ~/.claude.json exists:
	//    ambiguous, must NOT label from ~/.claude.json.
	nLauncher, defaultDir3 := setup(t, true, false)
	nLauncher.managed.byID = map[string]proto.ManagedLauncher{
		"explicit-default": {Name: "explicit-default", Env: "CLAUDE_CONFIG_DIR=" + defaultDir3},
	}
	foundLauncher := nLauncher.collectUsageWindowsWithClaudeDirs(now, nil, []string{defaultDir3})
	if got := foundLauncher["claude:claude.json"]; got.Plan != "" || got.Name != "Claude" {
		t.Fatalf("managed launcher CLAUDE_CONFIG_DIR=~/.claude guessed %+v, want empty plan", got)
	}

	// 4. Only ~/.claude/.claude.json exists (without ~/.claude.json): unambiguously reads Pro.
	nOnlyExplicit, defaultDir4 := setup(t, false, true)
	foundOnlyExplicit := nOnlyExplicit.collectUsageWindowsWithClaudeDirs(now, nil, []string{defaultDir4})
	if got := foundOnlyExplicit["claude:claude.json"]; got.Plan != "pro" || got.Name != "Claude Pro" {
		t.Fatalf("only ~/.claude/.claude.json got %+v, want plan=pro name=Claude Pro", got)
	}
}

func TestCollectClaudeCLIUsageReadsLocalPlan(t *testing.T) {
	useFakeClaudeUsageCLI(t)
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	prevNow := claudeUsageNow
	claudeUsageNow = func() time.Time { return now }
	t.Cleanup(func() { claudeUsageNow = prevNow })

	home := t.TempDir()
	defaultDir := filepath.Join(home, ".claude")
	workDir := filepath.Join(home, ".claude-work")
	for _, d := range []string{defaultDir, workDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// Default ~/.claude uses ~/.claude.json (planDisplayName: "Ultra"); custom workDir uses workDir/.claude.json.
	if err := os.WriteFile(filepath.Join(home, ".claude.json"),
		[]byte(`{"oauthAccount":{"planDisplayName":"Ultra","organizationType":"claude_max","organizationRateLimitTier":"default_claude_max_20x"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, ".claude.json"),
		[]byte(`{"oauthAccount":{"organizationRateLimitTier":"default_claude_max_20x","organizationType":"claude_max"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// Both fixtures omit subscription_type (or return generic max) so local .claude.json supplies/refines the tier.
	writeClaudeUsageFixture(t, defaultDir, "control", `{"rate_limits_available":true,"subscription_type":"max","rate_limits":{"five_hour":{"utilization":22,"resets_at":"2026-11-21T16:00:00Z"}}}`)
	writeClaudeUsageFixture(t, workDir, "control", `{"rate_limits_available":true,"subscription_type":"max","rate_limits":{"five_hour":{"utilization":44,"resets_at":"2026-11-21T17:00:00Z"}}}`)
	t.Setenv("PERSONA_TEST_CLAUDE_DEFAULT_DIR", defaultDir)

	n := &Node{home: home, dir: t.TempDir()}
	found := map[string]proto.UsageNodeAccount{}
	n.collectClaudeCLIUsage(context.Background(), []string{defaultDir, workDir}, nil, found)

	defaultAcct, ok := found[claudeUsagePrefix+codexUsageKey(realPath(defaultDir))]
	if !ok || defaultAcct.Plan != "ultra" || defaultAcct.Name != "Claude Ultra" {
		t.Fatalf("default dir account = %+v (ok=%v), want plan=ultra name=Claude Ultra", defaultAcct, ok)
	}
	workAcct, ok := found[claudeUsagePrefix+codexUsageKey(realPath(workDir))]
	if !ok || workAcct.Plan != "max 20x" || workAcct.Name != "Claude Max 20x" {
		t.Fatalf("work dir account = %+v (ok=%v), want plan=max 20x name=Claude Max 20x", workAcct, ok)
	}
}

func useFakeClaudeUsageCLI(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake claude CLI launcher uses a POSIX shell")
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(t.TempDir(), "claude")
	script := "#!/bin/sh\nexec " + shellQuote(binary) + " -- \"$@\"\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	previous := claudeUsageCommand
	claudeUsageCommand = func(ctx context.Context, _ string, env []string, args []string, _ bool) (*exec.Cmd, error) {
		cmd := exec.CommandContext(ctx, cli, args...)
		cmd.Env = env
		return cmd, nil
	}
	t.Cleanup(func() { claudeUsageCommand = previous })
	t.Setenv("PERSONA_TEST_CLAUDE_USAGE_CLI", "1")
}

func writeClaudeUsageFixture(t *testing.T, dir, kind, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "fixture-"+kind), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readProbeCount(t *testing.T, dir string) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "fixture-count"))
	if err != nil {
		return 0
	}
	return len(strings.Split(strings.TrimSpace(string(b)), "\n"))
}
