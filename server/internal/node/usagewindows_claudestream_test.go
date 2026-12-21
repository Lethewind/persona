//go:build !node_shard || node_launcher

package node

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// claudeRateLimitLine is a rate_limit_event as Claude Code 2.1.330 printed it after a reply (stream-json, a
// subscription), with placeholder ids and the reset times moved to two hours and four days after now.
func claudeRateLimitLine(now time.Time, fiveHour, week float64) []byte {
	r5, r7 := now.Add(2*time.Hour).Unix(), now.Add(4*24*time.Hour).Unix()
	return fmt.Appendf(nil, `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","resetsAt":%d,`+
		`"rateLimitType":"five_hour","overageStatus":"rejected","isUsingOverage":false,"unifiedWindows":{`+
		`"five_hour":{"utilization":%v,"resetsAt":%d,"status":"allowed"},`+
		`"seven_day":{"utilization":%v,"resetsAt":%d,"status":"allowed"}}},`+
		`"uuid":"00000000-0000-4000-8000-000000000001","session_id":"00000000-0000-4000-8000-000000000002"}`,
		r5, fiveHour, r5, week, r7)
}

func TestClaudeStreamUsageKeepsTheNewestSamplePerLauncher(t *testing.T) {
	n := &Node{home: t.TempDir(), dir: t.TempDir()}
	now := time.Now().Truncate(time.Second)
	n.claudeStreamUsage("claude", "", claudeRateLimitLine(now, 0.12, 0.03), now)
	n.claudeStreamUsage("claude", "", claudeRateLimitLine(now, 0.10, 0.03), now.Add(-time.Minute)) // an older reading
	n.claudeStreamUsage("claude-work", "", claudeRateLimitLine(now, 0.50, 0.40), now)
	n.claudeStreamUsage("claude", "private", claudeRateLimitLine(now, 0.70, 0.60), now)

	used := func(launcher, configDir string) float64 {
		t.Helper()
		n.usageWin.mu.Lock()
		defer n.usageWin.mu.Unlock()
		a, ok := n.usageWin.accounts[claudeStreamUsageKey(launcher, configDir)]
		if !ok {
			t.Fatalf("no source for %q / %q", launcher, configDir)
		}
		return a.Windows[0].UsedPercent
	}
	if got := used("claude", ""); got != 12 {
		t.Errorf("claude: %v%%, want 12%% (an older reading does not replace a newer one)", got)
	}
	if got, other := used("claude-work", ""), used("claude", "private"); got != 50 || other != 70 {
		t.Errorf("other sources: %v%% and %v%%, want 50%% and 70%%", got, other)
	}
	if claudeStreamUsageKey("", "") != claudeStreamUsageKey("claude", "") {
		t.Error("a conversation without a launcher name is not the built-in claude's source")
	}
	if snap := n.usageSnapshot(); !snap.Enabled || len(snap.Accounts) != 3 {
		t.Fatalf("snapshot: %+v", snap)
	}

	later := now.Add(time.Minute)
	n.claudeStreamUsage("claude", "", claudeRateLimitLine(later, 0.14, 0.03), later)
	if got := used("claude", ""); got != 14 {
		t.Errorf("after a newer reply: %v%%, want 14%%", got)
	}
	// A poll finds nothing of its own here (no Codex, no status line file) and keeps the readings, as it keeps any
	// quiet source.
	n.refreshUsageWindows(t.Context())
	if got := used("claude", ""); got != 14 {
		t.Errorf("after a poll: %v%%, want 14%%", got)
	}
}

func TestClaudeStreamUsageHonoursTheOffSwitch(t *testing.T) {
	n := &Node{home: t.TempDir(), dir: t.TempDir()}
	now := time.Now().Truncate(time.Second)
	n.setUsageWindows(false)
	n.claudeStreamUsage("claude", "", claudeRateLimitLine(now, 0.12, 0.03), now)
	if snap := n.usageSnapshot(); snap.Enabled || len(snap.Accounts) != 0 {
		t.Fatalf("collection off: %+v", snap)
	}
	n.usageWin.mu.Lock()
	kept := n.usageWin.accounts
	n.usageWin.mu.Unlock()
	if kept != nil {
		t.Fatalf("collection off kept %+v", kept)
	}
	n.setUsageWindows(true)
	n.claudeStreamUsage("claude", "", claudeRateLimitLine(now, 0.12, 0.03), now)
	if snap := n.usageSnapshot(); !snap.Enabled || len(snap.Accounts) != 1 || snap.Accounts[0].Windows[0].UsedPercent != 12 {
		t.Fatalf("collection on: %+v", snap)
	}
}

// The conversation reader hands a rate_limit_event among the stream's other lines to the usage collector: a reply in a
// Claude assistant conversation updates the windows of its launcher and config directory choice (#12855).
func TestReadAssistantFeedsClaudeStreamUsage(t *testing.T) {
	n := assistantNode(t)
	n.dir = t.TempDir()
	now := time.Now().Truncate(time.Second)
	p := &assistantProc{id: "11111111-2222-3333-4444-555555555555", launcher: "claude-work", model: modelExecution{ConfigDir: "private"}}
	n.readAssistant(p, strings.NewReader(strings.Join([]string{
		`{"type":"stream_event","event":{"type":"message_start"}}`,
		string(claudeRateLimitLine(now, 0.42, 0.07)),
		`{"type":"result","subtype":"success"}`,
	}, "\n")+"\n"))
	n.usageWin.mu.Lock()
	a, ok := n.usageWin.accounts[claudeStreamUsageKey("claude-work", "private")]
	n.usageWin.mu.Unlock()
	if !ok || len(a.Windows) != 2 || a.Windows[0].UsedPercent != 42 || a.Windows[1].UsedPercent != 7 {
		t.Fatalf("the stream's rate_limit_event did not reach the usage windows: %+v %v", a, ok)
	}
	if snap := n.usageSnapshot(); !snap.Enabled || len(snap.Accounts) != 1 {
		t.Fatalf("snapshot: %+v", snap)
	}
}

func TestClaudeStreamUsagePopulatesLocalPlan(t *testing.T) {
	home := t.TempDir()
	nodeDir := t.TempDir()
	customDir := filepath.Join(home, ".claude-work")
	managedProfile := filepath.Join(nodeDir, "profiles", "claude-team")
	for _, d := range []string{customDir, managedProfile} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(home, ".claude.json"),
		[]byte(`{"oauthAccount":{"planDisplayName":"Ultra","organizationType":"claude_max","organizationRateLimitTier":"default_claude_max_20x"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(customDir, ".claude.json"),
		[]byte(`{"oauthAccount":{"organizationRateLimitTier":"default_claude_max_20x"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(managedProfile, ".claude.json"),
		[]byte(`{"oauthAccount":{"organizationType":"claude_team"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	n := &Node{home: home, dir: nodeDir}
	now := time.Now().Truncate(time.Second)

	n.claudeStreamUsage("claude", "default", claudeRateLimitLine(now, 0.22, 0.09), now)
	n.claudeStreamUsage("claude-work", customDir, claudeRateLimitLine(now, 0.35, 0.15), now)
	n.claudeStreamUsage("claude-team", "", claudeRateLimitLine(now, 0.50, 0.25), now)
	n.claudeStreamUsage("claude-missing", filepath.Join(home, "nonexistent"), claudeRateLimitLine(now, 0.10, 0.05), now)

	n.usageWin.mu.Lock()
	defer n.usageWin.mu.Unlock()
	check := func(launcher, cfg, wantPlan, wantName string) {
		t.Helper()
		a, ok := n.usageWin.accounts[claudeStreamUsageKey(launcher, cfg)]
		if !ok {
			t.Fatalf("missing account for (%q, %q)", launcher, cfg)
		}
		if a.Plan != wantPlan || a.Name != wantName {
			t.Errorf("(%q, %q): plan=%q name=%q, want plan=%q name=%q", launcher, cfg, a.Plan, a.Name, wantPlan, wantName)
		}
	}
	check("claude", "default", "ultra", "Claude Ultra")
	check("claude-work", customDir, "max 20x", "Claude Max 20x")
	check("claude-team", "", "team", "Claude Team")
	check("claude-missing", filepath.Join(home, "nonexistent"), "", "Claude")
}

func TestClaudeStreamUsageDoesNotLeakPlanAcrossDefaultAndPrivateProfiles(t *testing.T) {
	home := t.TempDir()
	nodeDir := t.TempDir()
	privateProfile := filepath.Join(nodeDir, "profiles", "claude")
	if err := os.MkdirAll(privateProfile, 0o700); err != nil {
		t.Fatal(err)
	}
	// Default ~/.claude.json says Ultra, while the private profile has no .claude.json yet.
	if err := os.WriteFile(filepath.Join(home, ".claude.json"),
		[]byte(`{"oauthAccount":{"planDisplayName":"Ultra"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	n := &Node{home: home, dir: nodeDir}
	now := time.Now().Truncate(time.Second)

	n.claudeStreamUsage("claude", "", claudeRateLimitLine(now, 0.20, 0.10), now)
	n.claudeStreamUsage("claude", "default", claudeRateLimitLine(now, 0.30, 0.15), now)

	n.usageWin.mu.Lock()
	privateAcct := n.usageWin.accounts[claudeStreamUsageKey("claude", "")]
	defaultAcct := n.usageWin.accounts[claudeStreamUsageKey("claude", "default")]
	n.usageWin.mu.Unlock()

	if privateAcct.Plan != "" || privateAcct.Name != "Claude" {
		t.Fatalf("empty configDir leaked default profile plan: %+v", privateAcct)
	}
	if defaultAcct.Plan != "ultra" || defaultAcct.Name != "Claude Ultra" {
		t.Fatalf("default configDir = %+v, want ultra", defaultAcct)
	}

	// Now give the private profile its own distinct plan ("pro"): each profile keeps its own tier.
	if err := os.WriteFile(filepath.Join(privateProfile, ".claude.json"),
		[]byte(`{"oauthAccount":{"organizationType":"claude_pro"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	later := now.Add(time.Minute)
	n.claudeStreamUsage("claude", "", claudeRateLimitLine(later, 0.25, 0.12), later)
	n.claudeStreamUsage("claude", "default", claudeRateLimitLine(later, 0.35, 0.18), later)

	n.usageWin.mu.Lock()
	privateAcct = n.usageWin.accounts[claudeStreamUsageKey("claude", "")]
	defaultAcct = n.usageWin.accounts[claudeStreamUsageKey("claude", "default")]
	n.usageWin.mu.Unlock()

	if privateAcct.Plan != "pro" || privateAcct.Name != "Claude Pro" {
		t.Fatalf("private profile = %+v, want pro", privateAcct)
	}
	if defaultAcct.Plan != "ultra" || defaultAcct.Name != "Claude Ultra" {
		t.Fatalf("default profile = %+v, want ultra", defaultAcct)
	}
}

func TestClaudeStreamAndCLIShareHashedAccountKey(t *testing.T) {
	home := t.TempDir()
	nodeDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, ".claude.json"),
		[]byte(`{"oauthAccount":{"accountUuid":"acct-uuid-1","organizationUuid":"org-uuid-1","emailAddress":"alice@example.com","planDisplayName":"Max"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	n := &Node{home: home, dir: nodeDir}
	now := time.Now().Truncate(time.Second)
	n.claudeStreamUsage("claude", "default", claudeRateLimitLine(now, 0.25, 0.12), now)

	n.usageWin.mu.Lock()
	streamAcct := n.usageWin.accounts[claudeStreamUsageKey("claude", "default")]
	n.usageWin.mu.Unlock()

	local := readClaudeLocalPlan(claudeGlobalConfigPath(home, ""))
	if streamAcct.AccountKey == "" || streamAcct.AccountKey != local.accountKey {
		t.Fatalf("stream AccountKey = %q, want %q", streamAcct.AccountKey, local.accountKey)
	}
	if streamAcct.SourceKey != claudeStreamUsageKey("claude", "default") {
		t.Fatalf("stream SourceKey = %q", streamAcct.SourceKey)
	}
	if strings.Contains(streamAcct.AccountKey, "acct-uuid-1") || strings.Contains(streamAcct.AccountKey, "alice") {
		t.Fatalf("stream AccountKey leaked raw metadata: %q", streamAcct.AccountKey)
	}
}
