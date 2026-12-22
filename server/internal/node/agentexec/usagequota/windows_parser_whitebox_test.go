// White-box rule tests migrated verbatim from internal/node/usagewindows_test.go (#33387,
// W10-1b1): the Codex rollout tail parser, the Claude status-line parser and the pure merge /
// window-liveness decisions. The node keeps the file tailing driver; this file reproduces the
// same last-tail slicing inline and calls the pure cores.

package usagequota

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func quotaUsageFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "usagewindows", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// quotaLastCodexSample reproduces the node's lastCodexSample tail driver over already-loaded file
// bytes: keep the final CodexTailBytes, drop the cut first line when the tail does not start at a
// line boundary, then scan backward through the core.
func quotaLastCodexSample(t *testing.T, path string) (codexLimitSample, bool) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		return codexLimitSample{}, false
	}
	buf := data
	if len(buf) > CodexTailBytes {
		buf = buf[len(buf)-CodexTailBytes:]
		i := bytes.IndexByte(buf, '\n')
		if i < 0 {
			return codexLimitSample{}, false
		}
		buf = buf[i+1:]
	}
	return LastCodexSampleFromTail(buf)
}

func TestLastCodexSampleTakesTheNewestOfCodexsOwnLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	if err := os.WriteFile(path, quotaUsageFixture(t, "codex-rollout.jsonl"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, ok := quotaLastCodexSample(t, path)
	if !ok {
		t.Fatal("no sample")
	}
	// the 08:20 event is another limit ("premium") and the 08:30 one is the newest of Codex's own
	if want := time.Date(2026, 11, 4, 8, 30, 0, 0, time.UTC); !s.At.Equal(want) {
		t.Errorf("sampled at %v, want %v", s.At, want)
	}
	if s.Plan != "plus" || len(s.Windows) != 2 {
		t.Fatalf("plan %q windows %+v", s.Plan, s.Windows)
	}
	w := s.Windows[0]
	if w.Label != "5h" || w.WindowMinutes != 300 || w.UsedPercent != 42.5 || w.ResetsAt == nil || w.ResetsAt.Unix() != 1793780000 {
		t.Errorf("5h window = %+v", w)
	}
	if w := s.Windows[1]; w.Label != "7d" || w.UsedPercent != 61 {
		t.Errorf("7d window = %+v", w)
	}
}

func TestLastCodexSampleWeeklyOnlyAccount(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	if err := os.WriteFile(path, quotaUsageFixture(t, "codex-weekly-only.jsonl"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, ok := quotaLastCodexSample(t, path)
	if !ok || s.Plan != "pro" || len(s.Windows) != 1 || s.Windows[0].Label != "7d" || s.Windows[0].UsedPercent != 16 {
		t.Fatalf("got %+v %v", s, ok)
	}
}

func TestParseCodexRateLimitsIgnoresWhatIsNotAWindow(t *testing.T) {
	for name, line := range map[string]string{
		"no windows":    string(quotaUsageFixture(t, "codex-no-windows.jsonl")),
		"not token":     `{"timestamp":"2026-11-04T09:00:00.000Z","type":"event_msg","payload":{"type":"agent_message","rate_limits":{"limit_id":"codex","primary":{"used_percent":1,"window_minutes":300}}}}`,
		"no length":     `{"timestamp":"2026-11-04T09:00:00.000Z","type":"event_msg","payload":{"type":"token_count","rate_limits":{"limit_id":"codex","primary":{"used_percent":1}}}}`,
		"bad timestamp": `{"timestamp":"yesterday","type":"event_msg","payload":{"type":"token_count","rate_limits":{"limit_id":"codex","primary":{"used_percent":1,"window_minutes":300}}}}`,
		"not json":      `{"rate_limits": nope`,
	} {
		if s, ok := ParseCodexRateLimits([]byte(line)); ok {
			t.Errorf("%s: parsed %+v", name, s)
		}
	}
	// a limit without an id is Codex's own (older Codex versions)
	line := `{"timestamp":"2026-11-04T09:00:00.000Z","type":"event_msg","payload":{"type":"token_count","rate_limits":{"primary":{"used_percent":-3,"window_minutes":300,"resets_at":0}}}}`
	s, ok := ParseCodexRateLimits([]byte(line))
	if !ok || s.Windows[0].UsedPercent != 0 || s.Windows[0].ResetsAt != nil {
		t.Errorf("no id: %+v %v", s, ok)
	}
}

func TestParseCodexRateLimitsCapsOverusedAtAHundred(t *testing.T) {
	line := `{"timestamp":"2026-11-04T09:00:00.000Z","type":"event_msg","payload":{"type":"token_count","rate_limits":{"limit_id":"codex","primary":{"used_percent":130,"window_minutes":300}}}}`
	s, ok := ParseCodexRateLimits([]byte(line))
	if !ok || s.Windows[0].UsedPercent != 100 {
		t.Errorf("got %+v %v", s, ok)
	}
}

func TestLastCodexSampleReadsOnlyTheTailAndSkipsTheCutLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	old := `{"timestamp":"2026-11-03T08:00:00.000Z","type":"event_msg","payload":{"type":"token_count","rate_limits":{"limit_id":"codex","primary":{"used_percent":1,"window_minutes":300}}}}` + "\n"
	pad := `{"timestamp":"2026-11-04T08:00:00.000Z","type":"response_item","payload":{"text":"` + strings.Repeat("x", CodexTailBytes) + `"}}` + "\n"
	if err := os.WriteFile(path, []byte(old+pad), 0o600); err != nil {
		t.Fatal(err)
	}
	if s, ok := quotaLastCodexSample(t, path); ok {
		t.Errorf("found %+v beyond the tail", s)
	}
	// a sample after the long line is found though the line before the tail's start is cut
	newer := strings.Replace(old, "2026-11-03", "2026-11-04", 1)
	if err := os.WriteFile(path, []byte(old+pad+newer), 0o600); err != nil {
		t.Fatal(err)
	}
	if s, ok := quotaLastCodexSample(t, path); !ok || s.At.Day() != 4 {
		t.Errorf("got %+v %v", s, ok)
	}
}

func TestParseClaudeStatusLimits(t *testing.T) {
	now := time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC)
	mod := now.Add(-time.Minute)
	a, ok := ParseClaudeStatusLimits(quotaUsageFixture(t, "claude-statusline.json"), mod, now.Add(-100*24*time.Hour))
	if !ok || a.Provider != "claude" || a.Name != "Claude" || !a.SampledAt.Equal(mod) || len(a.Windows) != 2 {
		t.Fatalf("got %+v %v", a, ok)
	}
	if w := a.Windows[0]; w.Label != "5h" || w.UsedPercent != 23.5 || w.ResetsAt == nil || w.ResetsAt.Unix() != 1793780000 {
		t.Errorf("5h = %+v", w)
	}
	if w := a.Windows[1]; w.Label != "7d" || w.UsedPercent != 41 {
		t.Errorf("7d = %+v", w)
	}

	// only rate_limits, a string time and milliseconds; the gateway's spend_limit is not a window
	a, ok = ParseClaudeStatusLimits(quotaUsageFixture(t, "claude-rate-limits-only.json"), mod, now.Add(-100*24*time.Hour))
	if !ok || len(a.Windows) != 2 {
		t.Fatalf("got %+v %v", a, ok)
	}
	if got := a.Windows[0].ResetsAt; got == nil || !got.Equal(time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)) {
		t.Errorf("RFC 3339 resets_at = %v", got)
	}
	if got := a.Windows[1].ResetsAt; got == nil || got.Unix() != 1794300000 {
		t.Errorf("millisecond resets_at = %v", got)
	}

	for name, in := range map[string]string{
		"no field":   `{"model":{}}`,
		"no percent": `{"rate_limits":{"five_hour":{"resets_at":1793780000}}}`,
		"not json":   `statusline`,
		"empty":      `{"rate_limits":{}}`,
	} {
		if a, ok := ParseClaudeStatusLimits([]byte(in), mod, now); ok {
			t.Errorf("%s: parsed %+v", name, a)
		}
	}
}

func TestParseClaudeStatusLimitsCapsOverusedAtAHundred(t *testing.T) {
	now := time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC)
	in := `{"rate_limits":{"five_hour":{"used_percentage":130},"seven_day":{"used_percentage":100}}}`
	a, ok := ParseClaudeStatusLimits([]byte(in), now.Add(-time.Minute), now)
	if !ok || len(a.Windows) != 2 || a.Windows[0].UsedPercent != 100 || a.Windows[1].UsedPercent != 100 {
		t.Errorf("got %+v %v", a, ok)
	}
}

func TestWindowsThatAlreadyResetAreDropped(t *testing.T) {
	now := time.Unix(1794000000, 0)
	past, future := now.Add(-time.Minute), now.Add(time.Hour)
	got := LiveWindows([]proto.UsageWindow{
		{Label: "7d", WindowMinutes: 10080, UsedPercent: 50, ResetsAt: &future},
		{Label: "5h", WindowMinutes: 300, UsedPercent: 90, ResetsAt: &past},
		{Label: "1h", WindowMinutes: 60, UsedPercent: 5},
	}, now)
	if len(got) != 2 || got[0].Label != "1h" || got[1].Label != "7d" {
		t.Errorf("got %+v", got)
	}
}

func TestMergeUsageForgetsSamplesOlderThanThreeDays(t *testing.T) {
	now := time.Now()
	kept := map[string]proto.UsageNodeAccount{
		"fresh": {UsageAccount: proto.UsageAccount{Name: "a", SampledAt: now.Add(-time.Hour)}},
		"old":   {UsageAccount: proto.UsageAccount{Name: "b", SampledAt: now.Add(-MaxAge - time.Minute)}},
	}
	found := map[string]proto.UsageNodeAccount{"fresh": {UsageAccount: proto.UsageAccount{Name: "a2", SampledAt: now}}}
	got := MergeUsage(kept, found, now)
	if len(got) != 1 || got["fresh"].Name != "a2" {
		t.Errorf("got %+v", got)
	}
}

func TestMergeUsageKeepsLauncherIdentityUntilStatusSucceeds(t *testing.T) {
	now := time.Now().UTC()
	sourceA, sourceB := AgyUsagePrefix+"agy-a", AgyUsagePrefix+"agy-b"
	sample := func(source, name, plan, key string, at time.Time, used float64) proto.UsageNodeAccount {
		return proto.UsageNodeAccount{
			UsageAccount: proto.UsageAccount{
				Provider: "agy", Name: name, Plan: plan, SampledAt: at,
				Windows: []proto.UsageWindow{{WindowMinutes: 300, UsedPercent: used}},
			},
			SourceKey: source, AccountKey: key,
		}
	}
	aliceKey, bobKey := HashKey("agy:alice@example.com"), HashKey("agy:bob@example.com")
	kept := map[string]proto.UsageNodeAccount{
		sourceA: sample(sourceA, "alice@example.com", "Pro", aliceKey, now.Add(-time.Minute), 10),
	}
	found := map[string]proto.UsageNodeAccount{
		sourceA: sample(sourceA, "Antigravity", "", "", now, 30),
		sourceB: sample(sourceB, "Antigravity", "", "", now, 50),
	}
	refreshed := MergeUsage(kept, found, now)
	if got := refreshed[sourceA]; got.Name != "alice@example.com" || got.Plan != "Pro" || got.AccountKey != aliceKey ||
		!got.SampledAt.Equal(now) || len(got.Windows) != 1 || got.Windows[0].UsedPercent != 30 {
		t.Fatalf("expected previous identity with fresh windows, got %+v", got)
	}
	if got := refreshed[sourceB]; got.Name != "Antigravity" || got.Plan != "" || got.AccountKey != "" {
		t.Fatalf("identity leaked to a different launcher: %+v", got)
	}

	switchedAt := now.Add(time.Minute)
	switched := MergeUsage(refreshed, map[string]proto.UsageNodeAccount{
		sourceA: sample(sourceA, "bob@example.com", "", bobKey, switchedAt, 20),
	}, switchedAt)
	if got := switched[sourceA]; got.Name != "bob@example.com" || got.Plan != "" || got.AccountKey != bobKey ||
		!got.SampledAt.Equal(switchedAt) || len(got.Windows) != 1 || got.Windows[0].UsedPercent != 20 {
		t.Fatalf("expected switched identity and windows, got %+v", got)
	}
}

func TestParseCodexRateLimitsCreditsAvailability(t *testing.T) {
	mkLine := func(extra string) []byte {
		return []byte(`{"timestamp":"2026-11-04T09:00:00.000Z","type":"event_msg","payload":{"type":"token_count","rate_limits":{"limit_id":"codex","plan_type":"pro","primary":{"used_percent":100.0,"window_minutes":10080,"resets_at":1794300000}` + extra + `}}}`)
	}
	for _, tc := range []struct {
		name  string
		extra string
		want  bool
	}{
		{
			name:  "positive string balance and null spend_control_reached",
			extra: `,"credits":{"has_credits":true,"unlimited":false,"balance":"1234.5678"},"spend_control_reached":null`,
			want:  true,
		},
		{
			name:  "positive string balance and false spend_control_reached",
			extra: `,"credits":{"has_credits":true,"unlimited":false,"balance":"0.01"},"spend_control_reached":false`,
			want:  true,
		},
		{
			name:  "positive numeric balance",
			extra: `,"credits":{"has_credits":true,"unlimited":false,"balance":42.5}`,
			want:  true,
		},
		{
			name:  "unlimited credits with zero balance",
			extra: `,"credits":{"has_credits":true,"unlimited":true,"balance":"0"}`,
			want:  true,
		},
		{
			name:  "unlimited credits with null balance",
			extra: `,"credits":{"has_credits":true,"unlimited":true,"balance":null}`,
			want:  true,
		},
		{
			name:  "credits omitted",
			extra: ``,
			want:  false,
		},
		{
			name:  "credits null",
			extra: `,"credits":null`,
			want:  false,
		},
		{
			name:  "has_credits false even when unlimited and balance positive",
			extra: `,"credits":{"has_credits":false,"unlimited":true,"balance":"500.0"}`,
			want:  false,
		},
		{
			name:  "zero balance string",
			extra: `,"credits":{"has_credits":true,"unlimited":false,"balance":"0.00"}`,
			want:  false,
		},
		{
			name:  "negative balance string",
			extra: `,"credits":{"has_credits":true,"unlimited":false,"balance":"-1.5"}`,
			want:  false,
		},
		{
			name:  "empty balance string",
			extra: `,"credits":{"has_credits":true,"unlimited":false,"balance":""}`,
			want:  false,
		},
		{
			name:  "malformed balance string",
			extra: `,"credits":{"has_credits":true,"unlimited":false,"balance":"not-a-number"}`,
			want:  false,
		},
		{
			name:  "NaN balance string",
			extra: `,"credits":{"has_credits":true,"unlimited":false,"balance":"NaN"}`,
			want:  false,
		},
		{
			name:  "Inf balance string",
			extra: `,"credits":{"has_credits":true,"unlimited":false,"balance":"Inf"}`,
			want:  false,
		},
		{
			name:  "zero numeric balance",
			extra: `,"credits":{"has_credits":true,"unlimited":false,"balance":0}`,
			want:  false,
		},
		{
			name:  "spend_control_reached blocks positive balance",
			extra: `,"credits":{"has_credits":true,"unlimited":false,"balance":"1234.56"},"spend_control_reached":true`,
			want:  false,
		},
		{
			name:  "spend_control_reached blocks unlimited credits",
			extra: `,"credits":{"has_credits":true,"unlimited":true,"balance":null},"spend_control_reached":true`,
			want:  false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, ok := ParseCodexRateLimits(mkLine(tc.extra))
			if !ok {
				t.Fatalf("expected valid sample")
			}
			if len(s.Windows) != 1 || s.Windows[0].UsedPercent != 100 {
				t.Fatalf("expected true 100%% window preserved, got %+v", s.Windows)
			}
			if s.CreditsAvailable != tc.want {
				t.Fatalf("CreditsAvailable = %v, want %v", s.CreditsAvailable, tc.want)
			}
		})
	}
}

func TestParseCodexAppRateLimitsCreditsAndSpendControl(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	resets := now.Add(48 * time.Hour)
	for _, tc := range []struct {
		name string
		body string
		want bool
	}{
		{
			name: "100 percent window with positive credits and spendControlReached false",
			body: fmt.Sprintf(`{"accountId":"fixture-acct","ordinaryUsageAllowed":false,"rateLimitsByLimitId":{"codex":{"limitId":"codex","planType":"pro","primary":{"usedPercent":100,"windowDurationMins":10080,"resetsAt":%d},"credits":{"hasCredits":true,"unlimited":false,"balance":"1234.5678"},"spendControlReached":false,"rateLimitReachedType":"rate_limit_reached"}}}`, resets.Unix()),
			want: true,
		},
		{
			name: "spendControlReached true disables CreditsAvailable",
			body: fmt.Sprintf(`{"accountId":"fixture-acct","rateLimitsByLimitId":{"codex":{"limitId":"codex","planType":"pro","primary":{"usedPercent":100,"windowDurationMins":10080,"resetsAt":%d},"credits":{"hasCredits":true,"unlimited":false,"balance":"1234.5678"},"spendControlReached":true}}}`, resets.Unix()),
			want: false,
		},
		{
			name: "unlimited credits allowed when spendControlReached omitted",
			body: fmt.Sprintf(`{"accountId":"fixture-acct","rateLimits":{"limitId":"codex","planType":"pro","primary":{"usedPercent":100,"windowDurationMins":10080,"resetsAt":%d},"credits":{"hasCredits":true,"unlimited":true,"balance":null}}}`, resets.Unix()),
			want: true,
		},
		{
			name: "zero balance disables CreditsAvailable",
			body: fmt.Sprintf(`{"accountId":"fixture-acct","rateLimits":{"limitId":"codex","planType":"pro","primary":{"usedPercent":100,"windowDurationMins":10080,"resetsAt":%d},"credits":{"hasCredits":true,"unlimited":false,"balance":"0.00"},"spendControlReached":false}}`, resets.Unix()),
			want: false,
		},
		{
			name: "hasCredits false disables CreditsAvailable",
			body: fmt.Sprintf(`{"accountId":"fixture-acct","rateLimits":{"limitId":"codex","planType":"pro","primary":{"usedPercent":100,"windowDurationMins":10080,"resetsAt":%d},"credits":{"hasCredits":false,"unlimited":true,"balance":"99"}}}`, resets.Unix()),
			want: false,
		},
		{
			name: "credits omitted defaults to false",
			body: fmt.Sprintf(`{"accountId":"fixture-acct","rateLimits":{"limitId":"codex","planType":"pro","primary":{"usedPercent":100,"windowDurationMins":10080,"resetsAt":%d}}}`, resets.Unix()),
			want: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ParseCodexAppRateLimits(json.RawMessage(tc.body), "src-key", func(id string) string { return "label:" + id }, now)
			if !ok {
				t.Fatalf("expected valid parsed account")
			}
			if got.Provider != "codex" || got.Plan != "pro" || got.AccountKey != HashKey("fixture-acct") ||
				got.SourceKey != "src-key" || got.AccountLabel != "label:fixture-acct" {
				t.Fatalf("unexpected metadata: %+v", got)
			}
			if len(got.Windows) != 1 || got.Windows[0].UsedPercent != 100 {
				t.Fatalf("expected preserved 100%% window, got %+v", got.Windows)
			}
			if got.CreditsAvailable != tc.want {
				t.Fatalf("CreditsAvailable = %v, want %v", got.CreditsAvailable, tc.want)
			}
		})
	}
}
