// Pure Claude quota-rule tests migrated verbatim from internal/node/usagewindows_claude_test.go
// (#33387, W10-1b1): get_usage / print / reset-time parsing, local plan parsing, probe debounce,
// and the dedupe / plan-carry reconciliation. The process, file-cache and Node-contract tests
// stay in the node root.

package usagequota

import (
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestParseClaudeGetUsage(t *testing.T) {
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	acct, avail, ok := ParseClaudeGetUsage(quotaUsageFixture(t, "claude-get-usage.json"), "", now)
	if !ok || !avail {
		t.Fatalf("got ok=%v avail=%v", ok, avail)
	}
	if acct.Provider != "claude" || acct.Name != "Claude Pro" || acct.Plan != "pro" {
		t.Errorf("account header = %+v", acct)
	}
	if len(acct.Windows) != 3 {
		t.Fatalf("expected 5h, 7d, 7d Sonnet; got %+v", acct.Windows)
	}
	if w := acct.Windows[0]; w.Label != "5h" || w.WindowMinutes != 300 || w.UsedPercent != 42 || w.Model != "" || w.ResetsAt == nil {
		t.Errorf("5h = %+v", w)
	}
	if w := acct.Windows[1]; w.Label != "7d" || w.WindowMinutes != 10080 || w.UsedPercent != 67.5 || w.Model != "" {
		t.Errorf("7d = %+v", w)
	}
	if w := acct.Windows[2]; w.Label != "7d" || w.Model != "Sonnet" || w.UsedPercent != 15 {
		t.Errorf("7d Sonnet = %+v", w)
	}

	// Enterprise seat: five_hour/seven_day are null, windows come from limits[].
	ent, avail, ok := ParseClaudeGetUsage(quotaUsageFixture(t, "claude-get-usage-enterprise.json"), "", now)
	if !ok || !avail || ent.Name != "Claude Enterprise" || len(ent.Windows) != 2 {
		t.Fatalf("enterprise = %+v avail=%v ok=%v", ent, avail, ok)
	}
	if ent.Windows[0].Label != "5h" || ent.Windows[0].UsedPercent != 28 {
		t.Errorf("enterprise 5h = %+v", ent.Windows[0])
	}
	if ent.Windows[1].Label != "7d" || ent.Windows[1].Model != "Opus" || ent.Windows[1].UsedPercent != 11 {
		t.Errorf("enterprise 7d Opus = %+v", ent.Windows[1])
	}

	// Unavailable (API key / signed out): authoritative false, ok true so caller does not fall back.
	_, avail, ok = ParseClaudeGetUsage([]byte(`{"rate_limits_available":false,"rate_limits":null}`), "Claude Pro", now)
	if !ok || avail {
		t.Errorf("unavailable: got ok=%v avail=%v, want ok=true avail=false", ok, avail)
	}

	// Fallback subscriptionType from initialize when get_usage omits it, plus percent clamping.
	acct, avail, ok = ParseClaudeGetUsage([]byte(`{"rate_limits_available":true,"rate_limits":{"five_hour":{"utilization":125,"resets_at":"2026-11-21T15:00:00Z"}}}`), "Claude Max", now)
	if !ok || !avail || acct.Name != "Claude Max" || acct.Plan != "max" || len(acct.Windows) != 1 || acct.Windows[0].UsedPercent != 100 {
		t.Errorf("fallback plan/clamp = %+v avail=%v ok=%v", acct, avail, ok)
	}

	// Available with null rate_limits (observed on fresh Linux processes): preserves subscription plan with no windows
	// so the caller can fall back to `-p /usage`.
	acct, avail, ok = ParseClaudeGetUsage([]byte(`{"subscription_type":"max","rate_limits_available":true,"rate_limits":null}`), "", now)
	if !ok || !avail || acct.Name != "Claude Max" || acct.Plan != "max" || len(acct.Windows) != 0 {
		t.Errorf("available empty limits: got acct=%+v avail=%v ok=%v", acct, avail, ok)
	}

	// Malformed payload is rejected with ok=false.
	if _, _, ok := ParseClaudeGetUsage([]byte(`{"unexpected":true}`), "", now); ok {
		t.Error("malformed payload unexpectedly parsed")
	}
}

func TestParseClaudePrintUsage(t *testing.T) {
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)

	// Verbose JSON prefers structured usage_report.rate_limits (session, weekly_all, weekly_scoped).
	acct, ok, modelTurn := ParseClaudePrintUsage(quotaUsageFixture(t, "claude-print-usage-verbose.json"), now)
	if !ok || modelTurn || acct.Provider != "claude" || len(acct.Windows) != 3 {
		t.Fatalf("verbose json = %+v ok=%v modelTurn=%v", acct, ok, modelTurn)
	}
	if acct.Windows[0].Label != "5h" || acct.Windows[0].UsedPercent != 55 || acct.Windows[0].ResetsAt == nil || acct.Windows[0].ResetsAt.Hour() != 16 {
		t.Errorf("5h = %+v", acct.Windows[0])
	}
	if acct.Windows[1].Label != "7d" || acct.Windows[1].Model != "" || acct.Windows[1].UsedPercent != 72 {
		t.Errorf("7d = %+v", acct.Windows[1])
	}
	if acct.Windows[2].Label != "7d" || acct.Windows[2].Model != "Sonnet" || acct.Windows[2].UsedPercent != 18 {
		t.Errorf("7d Sonnet = %+v", acct.Windows[2])
	}

	// Login-shell rc banners, wrapper log lines, and trailing `exit` are stripped before JSON decoding.
	wrapped := "rc-banner-no-newline\n" + ClaudeBeginMarker + "\n[wrapper] auth ready\n" +
		string(quotaUsageFixture(t, "claude-print-usage-verbose.json")) + "\n[wrapper] done\n" +
		ClaudeEndMarker + "\nexit\n"
	acct, ok, modelTurn = ParseClaudePrintUsage([]byte(wrapped), now)
	if !ok || modelTurn || len(acct.Windows) != 3 || acct.Windows[2].Model != "Sonnet" {
		t.Fatalf("wrapped verbose json = %+v ok=%v modelTurn=%v", acct, ok, modelTurn)
	}

	// Plain text fallback (including "Last 7d · 403 requests" which must not trigger 403 denial).
	acct, ok, modelTurn = ParseClaudePrintUsage(quotaUsageFixture(t, "claude-print-usage.txt"), now)
	if !ok || modelTurn || len(acct.Windows) != 3 {
		t.Fatalf("plain text = %+v ok=%v modelTurn=%v", acct, ok, modelTurn)
	}
	if w := acct.Windows[0]; w.Label != "5h" || w.UsedPercent != 78 || w.ResetsAt == nil || !w.ResetsAt.Equal(time.Date(2026, 11, 21, 18, 30, 0, 0, time.UTC)) {
		t.Errorf("5h text = %+v", w)
	}
	if w := acct.Windows[1]; w.Label != "7d" || w.Model != "" || w.UsedPercent != 87 || w.ResetsAt == nil || !w.ResetsAt.Equal(time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC)) {
		t.Errorf("7d text = %+v", w)
	}
	if w := acct.Windows[2]; w.Label != "7d" || w.Model != "Sonnet" || w.UsedPercent != 14 {
		t.Errorf("7d Sonnet text = %+v", w)
	}

	// Single JSON result object with is_error=true or auth error text is rejected.
	if _, ok, _ := ParseClaudePrintUsage([]byte(`{"type":"result","is_error":true,"result":"Current session: 10% used"}`), now); ok {
		t.Error("is_error result parsed")
	}
	if _, ok := ParseClaudeUsageText("Error: HTTP 401 Unauthorized\nCurrent session: 10% used", now); ok {
		t.Error("auth error text parsed")
	}

	// Output containing an assistant model turn or nonzero API cost/duration is rejected and flagged as modelTurn,
	// even when preceded by wrapper banner lines.
	if _, ok, mt := ParseClaudePrintUsage([]byte("[wrapper] ok\n"+`[{"type":"assistant","message":{"role":"assistant","content":"hi"}},{"type":"result","subtype":"success","result":"Current session: 10% used"}]`), now); ok || !mt {
		t.Errorf("assistant model turn: got ok=%v modelTurn=%v, want false, true", ok, mt)
	}
	if _, ok, mt := ParseClaudePrintUsage([]byte(`{"type":"result","subtype":"success","total_cost_usd":0.01,"duration_api_ms":800,"result":"Current session: 10% used"}`), now); ok || !mt {
		t.Errorf("billed result: got ok=%v modelTurn=%v, want false, true", ok, mt)
	}
}

func TestParseClaudeResetTime(t *testing.T) {
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)

	got, ok := ParseClaudeResetTime("Nov 21 at 6:30pm (UTC)", now, 5*time.Hour)
	want := time.Date(2026, 11, 21, 18, 30, 0, 0, time.UTC)
	if !ok || !got.Equal(want) {
		t.Errorf("UTC date: got %v (%v), want %v", got, ok, want)
	}

	// Named IANA timezone conversion (America/New_York is UTC-5 in November).
	got, ok = ParseClaudeResetTime("Nov 21 at 1:30pm (America/New_York)", now, 5*time.Hour)
	if !ok || !got.UTC().Equal(want) {
		t.Errorf("New_York date: got %v (%v), want %v", got.UTC(), ok, want)
	}

	// Comma separator and time-only format.
	got, ok = ParseClaudeResetTime("Nov 23, 9am (UTC)", now, 7*24*time.Hour)
	wantWeek := time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC)
	if !ok || !got.Equal(wantWeek) {
		t.Errorf("comma date: got %v (%v), want %v", got, ok, wantWeek)
	}

	got, ok = ParseClaudeResetTime("3:30pm (UTC)", now, 5*time.Hour)
	wantToday := time.Date(2026, 11, 21, 15, 30, 0, 0, time.UTC)
	if !ok || !got.Equal(wantToday) {
		t.Errorf("time-only: got %v (%v), want %v", got, ok, wantToday)
	}

	// Year rollover: Dec 30 reading a Jan 2 weekly reset lands in the next year.
	dec := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	got, ok = ParseClaudeResetTime("Jan 2 at 9am (UTC)", dec, 7*24*time.Hour)
	wantJan := time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC)
	if !ok || !got.Equal(wantJan) {
		t.Errorf("year rollover: got %v (%v), want %v", got, ok, wantJan)
	}
}

func TestDedupeClaudeUsagePrefersFreshStatusLine(t *testing.T) {
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	r1 := now.Add(3 * time.Hour)
	r1Jitter := r1.Add(time.Second) // 1s apart from status line
	rOther := now.Add(4 * time.Hour)

	// Fresh status line beats CLI sample for the same account; distinct account stays.
	accounts := map[string]proto.UsageNodeAccount{
		"claude:claude.json": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude", SampledAt: now.Add(-2 * time.Minute),
				Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 31, ResetsAt: &r1}},
			},
		},
		ClaudeUsagePrefix + "same": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude Pro", SampledAt: now,
				Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 32, ResetsAt: &r1Jitter}},
			},
		},
		ClaudeUsagePrefix + "other": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude Max", SampledAt: now,
				Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 10, ResetsAt: &rOther}},
			},
		},
	}
	DedupeClaudeUsage(accounts, now)
	if _, ok := accounts["claude:claude.json"]; !ok {
		t.Error("fresh status-line sample was dropped")
	}
	if _, ok := accounts[ClaudeUsagePrefix+"same"]; ok {
		t.Error("duplicate CLI sample was not suppressed by fresh status-line sample")
	}
	if _, ok := accounts[ClaudeUsagePrefix+"other"]; !ok {
		t.Error("distinct Claude account was dropped")
	}

	// Stale status line yields to a fresher CLI sample.
	staleAccounts := map[string]proto.UsageNodeAccount{
		"claude:claude.json": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude", SampledAt: now.Add(-2 * time.Hour),
				Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 31, ResetsAt: &r1}},
			},
		},
		ClaudeUsagePrefix + "same": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude Pro", SampledAt: now,
				Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 45, ResetsAt: &r1Jitter}},
			},
		},
	}
	DedupeClaudeUsage(staleAccounts, now)
	if _, ok := staleAccounts["claude:claude.json"]; ok {
		t.Error("stale status-line sample was not replaced by newer CLI sample")
	}
	if _, ok := staleAccounts[ClaudeUsagePrefix+"same"]; !ok {
		t.Error("newer CLI sample was dropped")
	}
}

func TestDedupeClaudeUsageReconcilesStreamAndCLI(t *testing.T) {
	now := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	r5 := now.Add(3 * time.Hour)
	r5Jitter := r5.Add(time.Second) // 1s apart between rate_limit_event and CLI probe
	r7 := now.Add(5 * 24 * time.Hour)
	rExpired := now.Add(-time.Minute)
	rOther := now.Add(4 * time.Hour)

	// Newer stream sample wins on overlapping plan windows while preserving CLI plan metadata and live per-model
	// windows, without duplicating the account or leaking expired extra windows.
	streamKey := ClaudeStreamUsageKey("claude", "")
	accounts := map[string]proto.UsageNodeAccount{
		streamKey: {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude", SampledAt: now,
				Windows: []proto.UsageWindow{
					{Label: "5h", WindowMinutes: 300, UsedPercent: 40, ResetsAt: &r5},
					{Label: "7d", WindowMinutes: 10080, UsedPercent: 25, ResetsAt: &r7},
				},
			},
		},
		ClaudeUsagePrefix + "same": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude Max", Plan: "max", SampledAt: now.Add(-5 * time.Minute),
				Windows: []proto.UsageWindow{
					{Label: "5h", WindowMinutes: 300, UsedPercent: 32, ResetsAt: &r5Jitter},
					{Label: "7d", WindowMinutes: 10080, UsedPercent: 20, ResetsAt: &r7},
					{Label: "7d", WindowMinutes: 10080, UsedPercent: 12, Model: "Sonnet", ResetsAt: &r7},
					{Label: "7d", WindowMinutes: 10080, UsedPercent: 9, Model: "Opus", ResetsAt: &rExpired},
				},
			},
		},
		ClaudeUsagePrefix + "other": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude Pro", Plan: "pro", SampledAt: now.Add(-2 * time.Minute),
				Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 10, ResetsAt: &rOther}},
			},
		},
	}
	DedupeClaudeUsage(accounts, now)
	if len(accounts) != 2 {
		t.Fatalf("expected 2 accounts after reconciling stream+CLI, got %d: %+v", len(accounts), accounts)
	}
	if _, ok := accounts[ClaudeUsagePrefix+"same"]; ok {
		t.Error("duplicate CLI entry was not folded into newer stream entry")
	}
	merged, ok := accounts[streamKey]
	if !ok {
		t.Fatal("newer stream entry was dropped")
	}
	if merged.Name != "Claude Max" || merged.Plan != "max" || !merged.SampledAt.Equal(now) {
		t.Errorf("merged header = %+v, want Claude Max / max at %v", merged.UsageAccount, now)
	}
	if len(merged.Windows) != 3 {
		t.Fatalf("expected 5h, 7d, 7d Sonnet (expired Opus dropped); got %+v", merged.Windows)
	}
	if merged.Windows[0].UsedPercent != 40 || merged.Windows[1].UsedPercent != 25 || merged.Windows[2].Model != "Sonnet" || merged.Windows[2].UsedPercent != 12 {
		t.Errorf("merged windows = %+v", merged.Windows)
	}
	if _, ok := accounts[ClaudeUsagePrefix+"other"]; !ok {
		t.Error("distinct Claude CLI account was dropped")
	}

	// Newer CLI sample replaces older stream sample for the same account while keeping one entry.
	cliNewer := map[string]proto.UsageNodeAccount{
		streamKey: {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude", SampledAt: now.Add(-20 * time.Minute),
				Windows: []proto.UsageWindow{
					{Label: "5h", WindowMinutes: 300, UsedPercent: 15, ResetsAt: &r5},
				},
			},
		},
		ClaudeUsagePrefix + "same": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude Max", Plan: "max", SampledAt: now,
				Windows: []proto.UsageWindow{
					{Label: "5h", WindowMinutes: 300, UsedPercent: 48, ResetsAt: &r5Jitter},
					{Label: "7d", WindowMinutes: 10080, UsedPercent: 30, ResetsAt: &r7},
				},
			},
		},
	}
	DedupeClaudeUsage(cliNewer, now)
	if len(cliNewer) != 1 {
		t.Fatalf("expected 1 account when CLI is newer than stream, got %d: %+v", len(cliNewer), cliNewer)
	}
	got, ok := cliNewer[ClaudeUsagePrefix+"same"]
	if !ok || got.Windows[0].UsedPercent != 48 || got.Plan != "max" {
		t.Errorf("newer CLI entry = %+v (ok=%v)", got, ok)
	}
}

// A directory that answered no windows waits for the idle backoff however active it is: activity there cannot make a
// probe that cannot sign in succeed, and a round costs one process per directory (#25907).
func TestShouldProbeClaudeDirActiveWithoutWindowsWaitsForBackoff(t *testing.T) {
	now := time.Now().UTC()
	// active, no windows, well inside the idle backoff: not probed.
	if ShouldProbeClaudeDir(now, now.Add(-10*time.Minute), false, time.Time{}, true, true, false) {
		t.Error("an active directory with no windows was probed at the minimum interval")
	}
	// active, no windows, past the idle backoff: probed.
	if !ShouldProbeClaudeDir(now, now.Add(-ClaudeIdleBackoff-time.Minute), false, time.Time{}, true, true, false) {
		t.Error("an active directory with no windows was never probed again")
	}
	// active with windows, past the minimum interval: probed, as before.
	if !ShouldProbeClaudeDir(now, now.Add(-10*time.Minute), true, time.Time{}, true, true, false) {
		t.Error("an active directory with windows was not re-read at the minimum interval")
	}
	// idle with windows: not probed (it was already: no activity, no reset).
	if ShouldProbeClaudeDir(now, now.Add(-10*time.Minute), true, time.Time{}, true, false, false) {
		t.Error("an idle directory with windows was probed with no activity and no reset")
	}
	// inside the minimum interval: never probed, active or not.
	if ShouldProbeClaudeDir(now, now.Add(-time.Minute), true, time.Time{}, true, true, false) {
		t.Error("a directory was probed inside the minimum interval")
	}
	// a fresh status-line reading of the only directory: not probed.
	if ShouldProbeClaudeDir(now, time.Time{}, false, time.Time{}, false, false, true) {
		t.Error("a directory covered by a fresh status line was probed")
	}
}

func TestParseClaudeLocalPlan(t *testing.T) {
	cases := []struct {
		name            string
		body            string
		wantPlan        string
		wantDisplayName bool
		wantAccountName string
	}{
		{
			name:            "planDisplayName wins over org tier and type",
			body:            `{"oauthAccount":{"emailAddress":"user@example.com","planDisplayName":"Ultra","organizationType":"claude_max","organizationRateLimitTier":"default_claude_max_20x","seatTier":null,"userRateLimitTier":null}}`,
			wantPlan:        "ultra",
			wantDisplayName: true,
			wantAccountName: "Claude Ultra",
		},
		{
			name:            "generic family planDisplayName preserves same-family multiplier tier",
			body:            `{"oauthAccount":{"planDisplayName":"Claude Max","userRateLimitTier":"default_claude_max_20x"}}`,
			wantPlan:        "max 20x",
			wantDisplayName: true,
			wantAccountName: "Claude Max 20x",
		},
		{
			name:            "planDisplayName strips leading Claude prefix",
			body:            `{"oauthAccount":{"planDisplayName":"Claude Max 20x"}}`,
			wantPlan:        "max 20x",
			wantDisplayName: true,
			wantAccountName: "Claude Max 20x",
		},
		{
			name:            "userRateLimitTier precedes organizationRateLimitTier",
			body:            `{"oauthAccount":{"userRateLimitTier":"default_claude_ultra","organizationRateLimitTier":"default_claude_max_20x","organizationType":"claude_max"}}`,
			wantPlan:        "ultra",
			wantAccountName: "Claude Ultra",
		},
		{
			name:            "organizationRateLimitTier fallback extracts max 20x",
			body:            `{"oauthAccount":{"organizationRateLimitTier":"default_claude_max_20x","organizationType":"claude_max"}}`,
			wantPlan:        "max 20x",
			wantAccountName: "Claude Max 20x",
		},
		{
			name:            "generic default_claude_ai skips to organizationType",
			body:            `{"oauthAccount":{"organizationRateLimitTier":"default_claude_ai","organizationType":"claude_pro"}}`,
			wantPlan:        "pro",
			wantAccountName: "Claude Pro",
		},
		{
			name:            "seatTier fallback when org fields are generic",
			body:            `{"oauthAccount":{"organizationRateLimitTier":"default_claude_ai","organizationType":"claude_ai","seatTier":"seat_tier_claude_enterprise"}}`,
			wantPlan:        "enterprise",
			wantAccountName: "Claude Enterprise",
		},
		{
			name:            "generic claude_ai only degrades to empty",
			body:            `{"oauthAccount":{"organizationRateLimitTier":"default_claude_ai","organizationType":"claude_ai"}}`,
			wantPlan:        "",
			wantAccountName: "Claude",
		},
		{
			name:            "control characters and overlong strings are rejected",
			body:            `{"oauthAccount":{"planDisplayName":"Ultra\nInjected","organizationType":"` + strings.Repeat("a", 80) + `"}}`,
			wantPlan:        "",
			wantAccountName: "Claude",
		},
		{
			name:            "null oauthAccount or malformed JSON degrades cleanly",
			body:            `{"oauthAccount":null}`,
			wantPlan:        "",
			wantAccountName: "Claude",
		},
		{
			name:            "invalid JSON degrades cleanly",
			body:            `{"oauthAccount":`,
			wantPlan:        "",
			wantAccountName: "Claude",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseClaudeLocalPlan([]byte(tc.body))
			if got.Plan != tc.wantPlan || got.FromDisplayName != tc.wantDisplayName {
				t.Fatalf("parseClaudeLocalPlan = %+v, want plan=%q fromDisplayName=%v", got, tc.wantPlan, tc.wantDisplayName)
			}
			if gotName := ClaudeAccountName(got.Plan); gotName != tc.wantAccountName {
				t.Errorf("claudeAccountName(%q) = %q, want %q", got.Plan, gotName, tc.wantAccountName)
			}
		})
	}
}

func TestParseClaudeLocalAccountKey(t *testing.T) {
	acctA := ParseClaudeLocalPlan([]byte(`{"oauthAccount":{"accountUuid":"acct-uuid-1","organizationUuid":"org-uuid-1","emailAddress":"alice@example.com","planDisplayName":"Max"}}`))
	acctAUpper := ParseClaudeLocalPlan([]byte(`{"oauthAccount":{"accountUuid":" ACCT-UUID-1 ","organizationUuid":"ORG-UUID-1"}}`))
	acctB := ParseClaudeLocalPlan([]byte(`{"oauthAccount":{"accountUuid":"acct-uuid-2","organizationUuid":"org-uuid-1","planDisplayName":"Max"}}`))
	acctAOtherOrg := ParseClaudeLocalPlan([]byte(`{"oauthAccount":{"accountUuid":"acct-uuid-1","organizationUuid":"org-uuid-2"}}`))
	noUUID := ParseClaudeLocalPlan([]byte(`{"oauthAccount":{"emailAddress":"alice@example.com","planDisplayName":"Max"}}`))
	badUUID := ParseClaudeLocalPlan([]byte(`{"oauthAccount":{"accountUuid":"bad uuid\nwith space"}}`))

	if acctA.AccountKey == "" || len(acctA.AccountKey) != 64 {
		t.Fatalf("expected 64-hex SHA-256 accountKey, got %q", acctA.AccountKey)
	}
	if strings.Contains(acctA.AccountKey, "acct-uuid-1") || strings.Contains(acctA.AccountKey, "alice") {
		t.Fatalf("accountKey leaked raw identifier: %q", acctA.AccountKey)
	}
	if acctA.AccountKey != acctAUpper.AccountKey {
		t.Fatalf("expected case/whitespace-normalized accountKey match: %q vs %q", acctA.AccountKey, acctAUpper.AccountKey)
	}
	if acctA.AccountKey == acctB.AccountKey || acctA.AccountKey == acctAOtherOrg.AccountKey {
		t.Fatalf("distinct accounts collided: A=%q B=%q otherOrg=%q", acctA.AccountKey, acctB.AccountKey, acctAOtherOrg.AccountKey)
	}
	if noUUID.AccountKey != "" || badUUID.AccountKey != "" {
		t.Fatalf("expected empty accountKey for missing/invalid UUID, got noUUID=%q badUUID=%q", noUUID.AccountKey, badUUID.AccountKey)
	}
}

func TestDedupeClaudeUsageRespectsAccountKeys(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	r5 := now.Add(2 * time.Hour)
	r5AfterReset := r5.Add(5 * time.Hour)

	// Two distinct AccountKeys with identical reset seconds must NOT merge.
	distinct := map[string]proto.UsageNodeAccount{
		ClaudeStreamUsageKey("claude", "a"): {
			AccountKey: "key-a", SourceKey: ClaudeStreamUsageKey("claude", "a"),
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude Max", SampledAt: now,
				Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 30, ResetsAt: &r5}},
			},
		},
		ClaudeUsagePrefix + "b": {
			AccountKey: "key-b", SourceKey: ClaudeUsagePrefix + "b",
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude Pro", SampledAt: now.Add(-time.Minute),
				Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 10, ResetsAt: &r5}},
			},
		},
	}
	DedupeClaudeUsage(distinct, now)
	if len(distinct) != 2 {
		t.Fatalf("distinct AccountKeys wrongly merged: %+v", distinct)
	}

	// Matching AccountKeys merge even when the newer reading rolled over to a new reset window.
	sameKey := map[string]proto.UsageNodeAccount{
		ClaudeStreamUsageKey("claude", "a"): {
			AccountKey: "key-a", SourceKey: ClaudeStreamUsageKey("claude", "a"),
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude", SampledAt: now,
				Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 4, ResetsAt: &r5AfterReset}},
			},
		},
		ClaudeUsagePrefix + "a": {
			AccountKey: "key-a", SourceKey: ClaudeUsagePrefix + "a",
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude Max", Plan: "max", SampledAt: now.Add(-10 * time.Minute),
				Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 92, ResetsAt: &r5}},
			},
		},
	}
	DedupeClaudeUsage(sameKey, now)
	if len(sameKey) != 1 {
		t.Fatalf("matching AccountKeys did not merge across rollover: %+v", sameKey)
	}
	for _, got := range sameKey {
		if got.AccountKey != "key-a" || got.Plan != "max" || got.Windows[0].UsedPercent != 4 {
			t.Fatalf("unexpected merged account: %+v", got)
		}
	}
}

func TestDedupeClaudeUsagePreservesPlanOnWinningStatusLine(t *testing.T) {
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	r5 := now.Add(3 * time.Hour)
	r5Jitter := r5.Add(time.Second)

	// Fresh status-line drop beating enriched CLI reading inherits its plan and formatted name.
	fresh := map[string]proto.UsageNodeAccount{
		"claude:claude.json": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude", SampledAt: now.Add(-2 * time.Minute),
				Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 31, ResetsAt: &r5}},
			},
		},
		ClaudeUsagePrefix + "same": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude Max 20x", Plan: "max 20x", SampledAt: now,
				Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 32, ResetsAt: &r5Jitter}},
			},
		},
	}
	DedupeClaudeUsage(fresh, now)
	if got, ok := fresh["claude:claude.json"]; !ok || len(fresh) != 1 || got.Plan != "max 20x" || got.Name != "Claude Max 20x" {
		t.Fatalf("fresh status drop lost CLI plan: %+v", fresh)
	}

	// Non-fresh status drop that is still newer than CLI also inherits its plan.
	newer := map[string]proto.UsageNodeAccount{
		"claude:claude.json": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude", SampledAt: now.Add(-20 * time.Minute),
				Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 40, ResetsAt: &r5}},
			},
		},
		ClaudeUsagePrefix + "same": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude Ultra", Plan: "ultra", SampledAt: now.Add(-25 * time.Minute),
				Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 35, ResetsAt: &r5Jitter}},
			},
		},
	}
	DedupeClaudeUsage(newer, now)
	if got, ok := newer["claude:claude.json"]; !ok || len(newer) != 1 || got.Plan != "ultra" || got.Name != "Claude Ultra" {
		t.Fatalf("newer status drop lost CLI plan: %+v", newer)
	}

	// Ambiguous case: two status drops match the same CLI reset -> do not guess which drop receives the plan.
	ambiguous := map[string]proto.UsageNodeAccount{
		"claude:claude-a.json": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude", SampledAt: now.Add(-time.Minute),
				Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 10, ResetsAt: &r5}},
			},
		},
		"claude:claude-b.json": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude", SampledAt: now.Add(-time.Minute),
				Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 20, ResetsAt: &r5}},
			},
		},
		ClaudeUsagePrefix + "same": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude Ultra", Plan: "ultra", SampledAt: now,
				Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 15, ResetsAt: &r5Jitter}},
			},
		},
	}
	DedupeClaudeUsage(ambiguous, now)
	if ambiguous["claude:claude-a.json"].Plan != "" || ambiguous["claude:claude-b.json"].Plan != "" {
		t.Fatalf("ambiguous status drops unexpectedly received CLI plan: %+v", ambiguous)
	}
	// Ambiguous case 2: two CLI readings match the same unnamed status drop -> must NOT guess which plan applies.
	ambiguousCLI := map[string]proto.UsageNodeAccount{
		"claude:claude.json": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude", SampledAt: now.Add(-time.Minute),
				Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 10, ResetsAt: &r5}},
			},
		},
		ClaudeUsagePrefix + "a": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude Max 20x", Plan: "max 20x", SampledAt: now,
				Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 15, ResetsAt: &r5Jitter}},
			},
		},
		ClaudeUsagePrefix + "b": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude Pro", Plan: "pro", SampledAt: now,
				Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 20, ResetsAt: &r5Jitter}},
			},
		},
	}
	DedupeClaudeUsage(ambiguousCLI, now)
	if ambiguousCLI["claude:claude.json"].Plan != "" {
		t.Fatalf("unnamed status drop matching two CLIs guessed a plan: %+v", ambiguousCLI)
	}
}

func TestMergeUsagePersistsCarriedClaudePlanAcrossRefreshesAndCLIExpiry(t *testing.T) {
	t0 := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	r5 := t0.Add(3 * time.Hour)
	r5Jitter := r5.Add(time.Second)
	r7 := t0.Add(5 * 24 * time.Hour)

	// Round 1: unnamed status drop + 1-to-1 matching enriched CLI reading -> tier persisted into stored state.
	kept := MergeUsage(nil, map[string]proto.UsageNodeAccount{
		"claude:claude.json": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude", SampledAt: t0,
				Windows: []proto.UsageWindow{
					{Label: "5h", WindowMinutes: 300, UsedPercent: 25, ResetsAt: &r5},
					{Label: "7d", WindowMinutes: 10080, UsedPercent: 10, ResetsAt: &r7},
				},
			},
		},
		ClaudeUsagePrefix + "a": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude Max 20x", Plan: "max 20x", SampledAt: t0,
				Windows: []proto.UsageWindow{
					{Label: "5h", WindowMinutes: 300, UsedPercent: 25, ResetsAt: &r5Jitter},
					{Label: "7d", WindowMinutes: 10080, UsedPercent: 10, ResetsAt: &r7},
				},
			},
		},
	}, t0)
	if got := kept["claude:claude.json"]; got.Plan != "max 20x" || got.Name != "Claude Max 20x" {
		t.Fatalf("round 1 stored status drop lost CLI plan: %+v", got)
	}

	// Keep the status drop refreshed at +2d and +4d (same live 7d window across 5h rollovers) while the CLI reading
	// expires past MaxAge (>3d). Stored state and snapshot keep "max 20x".
	t2 := t0.Add(2 * 24 * time.Hour)
	r5At2 := t2.Add(4 * time.Hour)
	kept = MergeUsage(kept, map[string]proto.UsageNodeAccount{
		"claude:claude.json": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude", SampledAt: t2,
				Windows: []proto.UsageWindow{
					{Label: "5h", WindowMinutes: 300, UsedPercent: 30, ResetsAt: &r5At2},
					{Label: "7d", WindowMinutes: 10080, UsedPercent: 15, ResetsAt: &r7},
				},
			},
		},
	}, t2)
	t4 := t0.Add(4 * 24 * time.Hour)
	r5At4 := t4.Add(4 * time.Hour)
	kept = MergeUsage(kept, map[string]proto.UsageNodeAccount{
		"claude:claude.json": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude", SampledAt: t4,
				Windows: []proto.UsageWindow{
					{Label: "5h", WindowMinutes: 300, UsedPercent: 45, ResetsAt: &r5At4},
					{Label: "7d", WindowMinutes: 10080, UsedPercent: 20, ResetsAt: &r7},
				},
			},
		},
	}, t4)
	if _, hasCLI := kept[ClaudeUsagePrefix+"a"]; hasCLI {
		t.Fatalf("expired CLI reading was not dropped at +4d: %+v", kept)
	}
	if got := kept["claude:claude.json"]; got.Plan != "max 20x" || got.Name != "Claude Max 20x" {
		t.Fatalf("post-expiry status drop lost carried plan: %+v", got)
	}
	snap := FormatSnapshot(maps.Clone(kept), t4, t4)
	if len(snap.Accounts) != 1 || snap.Accounts[0].Plan != "max 20x" || snap.Accounts[0].Name != "Claude Max 20x" {
		t.Fatalf("post-expiry snapshot = %+v, want Claude Max 20x", snap.Accounts)
	}

	// Adversarial regression: named persona_account drops NEVER inherit heuristic plans from unnamed CLI readings
	// on shared reset seconds—even across email switches, fresh re-probes in found, and 3-day sleep/expiry.
	t1 := t0.Add(time.Hour)
	t1b := t1.Add(5 * time.Minute) // within ClaudeStatusFresh so the fresh named drop wins over the CLI reading
	namedState := MergeUsage(nil, map[string]proto.UsageNodeAccount{
		"claude:claude-a.json": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude", SampledAt: t0,
				Windows: []proto.UsageWindow{
					{Label: "5h", WindowMinutes: 300, UsedPercent: 25, ResetsAt: &r5},
					{Label: "7d", WindowMinutes: 10080, UsedPercent: 10, ResetsAt: &r7},
				},
			},
			Details: &proto.UsageAccountDetails{Email: "a@example.com"},
		},
		ClaudeUsagePrefix + "a": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude Max 20x", Plan: "max 20x", SampledAt: t0,
				Windows: []proto.UsageWindow{
					{Label: "5h", WindowMinutes: 300, UsedPercent: 25, ResetsAt: &r5},
					{Label: "7d", WindowMinutes: 10080, UsedPercent: 10, ResetsAt: &r7},
				},
			},
		},
	}, t0)
	if got := namedState["claude:claude-a.json"]; got.Plan != "" || got.Name != "Claude" {
		t.Fatalf("named drop inherited unnamed CLI plan: %+v", got)
	}
	// Switch to other@example.com AND freshly re-probe the old CLI in found with identical reset seconds.
	switchedWithFreshCLI := MergeUsage(namedState, map[string]proto.UsageNodeAccount{
		"claude:claude-a.json": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude", SampledAt: t1,
				Windows: []proto.UsageWindow{
					{Label: "5h", WindowMinutes: 300, UsedPercent: 12, ResetsAt: &r5},
					{Label: "7d", WindowMinutes: 10080, UsedPercent: 5, ResetsAt: &r7},
				},
			},
			Details: &proto.UsageAccountDetails{Email: "other@example.com"},
		},
		ClaudeUsagePrefix + "a": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude Max 20x", Plan: "max 20x", SampledAt: t1b,
				Windows: []proto.UsageWindow{
					{Label: "5h", WindowMinutes: 300, UsedPercent: 26, ResetsAt: &r5},
					{Label: "7d", WindowMinutes: 10080, UsedPercent: 11, ResetsAt: &r7},
				},
			},
		},
	}, t1b)
	if got := switchedWithFreshCLI["claude:claude-a.json"]; got.Plan != "" || got.Name != "Claude" {
		t.Fatalf("switched email with freshly re-probed CLI leaked plan: %+v", got)
	}
	if snap := FormatSnapshot(maps.Clone(switchedWithFreshCLI), t1b, t1b); len(snap.Accounts) != 1 || snap.Accounts[0].Plan != "" || snap.Accounts[0].Name != "Claude" {
		t.Fatalf("snapshot after switch with fresh CLI leaked plan: %+v", snap.Accounts)
	}

	// Plan upgrade: a strictly newer 1-to-1 CLI reading updates a previously carried tier on an unnamed status drop.
	tUp := t0.Add(2 * time.Hour)
	upgraded := MergeUsage(
		MergeUsage(nil, map[string]proto.UsageNodeAccount{
			"claude:claude.json": {
				UsageAccount: proto.UsageAccount{
					Provider: "claude", Name: "Claude", SampledAt: t0,
					Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 25, ResetsAt: &r5}},
				},
			},
			ClaudeUsagePrefix + "a": {
				UsageAccount: proto.UsageAccount{
					Provider: "claude", Name: "Claude Max", Plan: "max", SampledAt: t0,
					Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 25, ResetsAt: &r5}},
				},
			},
		}, t0),
		map[string]proto.UsageNodeAccount{
			"claude:claude.json": {
				UsageAccount: proto.UsageAccount{
					Provider: "claude", Name: "Claude", SampledAt: tUp,
					Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 30, ResetsAt: &r5}},
				},
			},
			ClaudeUsagePrefix + "a": {
				UsageAccount: proto.UsageAccount{
					Provider: "claude", Name: "Claude Ultra", Plan: "ultra", SampledAt: tUp.Add(time.Second),
					Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 30, ResetsAt: &r5}},
				},
			},
		},
		tUp.Add(time.Second),
	)
	if got := upgraded["claude:claude.json"]; got.Plan != "ultra" || got.Name != "Claude Ultra" {
		t.Fatalf("plan upgrade was not reflected on unnamed status drop: %+v", got)
	}
}

func TestDedupeClaudeUsageOutlivedNamedDropClearsUnnamedHeuristicPlan(t *testing.T) {
	now := time.Date(2026, 11, 21, 14, 0, 0, 0, time.UTC)
	r5 := now.Add(3 * time.Hour)
	r7 := now.Add(5 * 24 * time.Hour)
	staleAt := now.Add(-ClaudeStatusFresh - 5*time.Minute)
	cliAt := now.Add(-2 * time.Minute)

	// 1. Stale named drop (> ClaudeStatusFresh) replaced by a newer unnamed CLI reading via outlived:
	//    Details.Email stays, but the CLI's heuristic local-config Plan/Name must NOT leak onto the named seat.
	outlived := map[string]proto.UsageNodeAccount{
		"claude:claude-a.json": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude", SampledAt: staleAt,
				Windows: []proto.UsageWindow{
					{Label: "5h", WindowMinutes: 300, UsedPercent: 12, ResetsAt: &r5},
					{Label: "7d", WindowMinutes: 10080, UsedPercent: 5, ResetsAt: &r7},
				},
			},
			Details: &proto.UsageAccountDetails{Email: "other@example.com"},
		},
		ClaudeUsagePrefix + "a": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude Max 20x", Plan: "max 20x", SampledAt: cliAt,
				Windows: []proto.UsageWindow{
					{Label: "5h", WindowMinutes: 300, UsedPercent: 26, ResetsAt: &r5},
					{Label: "7d", WindowMinutes: 10080, UsedPercent: 11, ResetsAt: &r7},
				},
			},
		},
	}
	DedupeClaudeUsage(outlived, now)
	got, ok := outlived[ClaudeUsagePrefix+"a"]
	if len(outlived) != 1 || !ok || got.Details == nil || got.Details.Email != "other@example.com" {
		t.Fatalf("outlived named drop did not transfer Details: %+v", outlived)
	}
	if got.Plan != "" || got.Name != "Claude" {
		t.Fatalf("outlived named drop inherited unnamed CLI plan: %+v", got)
	}

	// 2. Same stale named drop + newer CLI + even newer unnamed stream reading with heuristic Plan:
	//    mergeClaudeUsageAccount must keep Details.Email while clearing heuristic Plan/Name.
	withNewerStream := map[string]proto.UsageNodeAccount{
		"claude:claude-a.json": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude", SampledAt: staleAt,
				Windows: []proto.UsageWindow{
					{Label: "5h", WindowMinutes: 300, UsedPercent: 12, ResetsAt: &r5},
					{Label: "7d", WindowMinutes: 10080, UsedPercent: 5, ResetsAt: &r7},
				},
			},
			Details: &proto.UsageAccountDetails{Email: "other@example.com"},
		},
		ClaudeUsagePrefix + "a": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude Max 20x", Plan: "max 20x", SampledAt: cliAt,
				Windows: []proto.UsageWindow{
					{Label: "5h", WindowMinutes: 300, UsedPercent: 26, ResetsAt: &r5},
					{Label: "7d", WindowMinutes: 10080, UsedPercent: 11, ResetsAt: &r7},
				},
			},
		},
		"claude-stream:default": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude Max 20x", Plan: "max 20x", SampledAt: now.Add(-time.Minute),
				Windows: []proto.UsageWindow{
					{Label: "5h", WindowMinutes: 300, UsedPercent: 30, ResetsAt: &r5},
				},
			},
		},
	}
	DedupeClaudeUsage(withNewerStream, now)
	sGot, sOK := withNewerStream["claude-stream:default"]
	if len(withNewerStream) != 1 || !sOK || sGot.Details == nil || sGot.Details.Email != "other@example.com" {
		t.Fatalf("outlived + newer stream lost Details: %+v", withNewerStream)
	}
	if sGot.Plan != "" || sGot.Name != "Claude" {
		t.Fatalf("outlived + newer stream leaked heuristic plan: %+v", sGot)
	}

	// 3. Same stale named drop + newer CLI + older unnamed stream reading with heuristic Plan:
	withOlderStream := map[string]proto.UsageNodeAccount{
		"claude:claude-a.json": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude", SampledAt: staleAt,
				Windows: []proto.UsageWindow{
					{Label: "5h", WindowMinutes: 300, UsedPercent: 12, ResetsAt: &r5},
				},
			},
			Details: &proto.UsageAccountDetails{Email: "other@example.com", Plan: "pro"},
		},
		ClaudeUsagePrefix + "a": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude Max 20x", Plan: "max 20x", SampledAt: now.Add(-time.Minute),
				Windows: []proto.UsageWindow{
					{Label: "5h", WindowMinutes: 300, UsedPercent: 26, ResetsAt: &r5},
				},
			},
		},
		"claude-stream:default": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude Max 20x", Plan: "max 20x", SampledAt: cliAt,
				Windows: []proto.UsageWindow{
					{Label: "5h", WindowMinutes: 300, UsedPercent: 24, ResetsAt: &r5},
				},
			},
		},
	}
	DedupeClaudeUsage(withOlderStream, now)
	cGot, cOK := withOlderStream[ClaudeUsagePrefix+"a"]
	if len(withOlderStream) != 1 || !cOK || cGot.Details == nil || cGot.Details.Email != "other@example.com" || cGot.Details.Plan != "pro" {
		t.Fatalf("outlived + older stream lost Details: %+v", withOlderStream)
	}
	if cGot.Plan != "" || cGot.Name != "Claude" {
		t.Fatalf("outlived + older stream leaked heuristic plan: %+v", cGot)
	}

	// 4. Plan-only persona_account drop (no email) older than ClaudeStatusFresh + newer matching CLI:
	//    the plan-only drop must NOT be deleted and keeps its own row with Details.Plan == "pro".
	planOnly := map[string]proto.UsageNodeAccount{
		"claude:claude-a.json": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude", SampledAt: staleAt,
				Windows: []proto.UsageWindow{
					{Label: "5h", WindowMinutes: 300, UsedPercent: 12, ResetsAt: &r5},
				},
			},
			Details: &proto.UsageAccountDetails{Plan: "pro"},
		},
		ClaudeUsagePrefix + "a": {
			UsageAccount: proto.UsageAccount{
				Provider: "claude", Name: "Claude Max 20x", Plan: "max 20x", SampledAt: cliAt,
				Windows: []proto.UsageWindow{
					{Label: "5h", WindowMinutes: 300, UsedPercent: 26, ResetsAt: &r5},
				},
			},
		},
	}
	DedupeClaudeUsage(planOnly, now)
	pGot, pOK := planOnly["claude:claude-a.json"]
	if !pOK || pGot.Details == nil || pGot.Details.Email != "" || pGot.Details.Plan != "pro" {
		t.Fatalf("stale plan-only persona_account drop lost its row/plan: %+v", planOnly)
	}
	if pGot.Plan != "" || pGot.Name != "Claude" {
		t.Fatalf("stale plan-only drop inherited CLI plan: %+v", pGot)
	}
}
