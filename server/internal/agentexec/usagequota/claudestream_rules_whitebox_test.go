// Stream rate_limit_event parser tests migrated verbatim from
// internal/node/usagewindows_claudestream_test.go (#33387, W10-1b1). The Node stream delivery
// tests stay in the root; this file carries the two pure parser cases with a local line builder.

package usagequota

import (
	"fmt"
	"testing"
	"time"
)

// quotaRateLimitLine is a rate_limit_event as Claude Code 2.1.330 printed it after a reply
// (stream-json, a subscription), with placeholder ids and the reset times moved to two hours and
// four days after now.
func quotaRateLimitLine(now time.Time, fiveHour, week float64) []byte {
	r5, r7 := now.Add(2*time.Hour).Unix(), now.Add(4*24*time.Hour).Unix()
	return fmt.Appendf(nil, `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","resetsAt":%d,`+
		`"rateLimitType":"five_hour","overageStatus":"rejected","isUsingOverage":false,"unifiedWindows":{`+
		`"five_hour":{"utilization":%v,"resetsAt":%d,"status":"allowed"},`+
		`"seven_day":{"utilization":%v,"resetsAt":%d,"status":"allowed"}}},`+
		`"uuid":"00000000-0000-4000-8000-000000000001","session_id":"00000000-0000-4000-8000-000000000002"}`,
		r5, fiveHour, r5, week, r7)
}

func TestParseClaudeRateLimitEventReadsBothWindows(t *testing.T) {
	now := time.Date(2026, 11, 22, 4, 0, 0, 0, time.UTC)
	a, ok := ParseClaudeRateLimitEvent(quotaRateLimitLine(now, 0.12, 0.29), now)
	if !ok {
		t.Fatal("a rate_limit_event with unifiedWindows read as nothing")
	}
	if a.Provider != "claude" || a.Name != "Claude" || !a.SampledAt.Equal(now) || len(a.Windows) != 2 {
		t.Fatalf("account: %+v", a)
	}
	want := []struct {
		label   string
		minutes int
		used    float64
		resets  time.Time
	}{{"5h", 300, 12, now.Add(2 * time.Hour)}, {"7d", 10080, 29, now.Add(4 * 24 * time.Hour)}}
	for i, w := range want {
		got := a.Windows[i]
		// 0.29 * 100 is 28.999999999999996 in floating point: the reading is rounded, as a gateway's used_ratio is.
		if got.Label != w.label || got.WindowMinutes != w.minutes || got.UsedPercent != w.used ||
			got.ResetsAt == nil || !got.ResetsAt.Equal(w.resets) {
			t.Errorf("window %d: %+v, want %+v", i, got, w)
		}
	}
}

func TestParseClaudeRateLimitEventIgnoresWhatIsNotAWindow(t *testing.T) {
	now := time.Date(2026, 11, 22, 4, 0, 0, 0, time.UTC)
	future, past := now.Add(time.Hour).Unix(), now.Add(-time.Minute).Unix()
	for name, line := range map[string]string{
		"another event":                 `{"type":"result","subtype":"success"}`,
		"not JSON":                      `{"type":"rate_limit_event"`,
		"no unified windows (API key)":  `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","rateLimitType":"five_hour"}}`,
		"no utilization":                fmt.Sprintf(`{"type":"rate_limit_event","rate_limit_info":{"unifiedWindows":{"five_hour":{"resetsAt":%d}}}}`, future),
		"only a window it does not map": fmt.Sprintf(`{"type":"rate_limit_event","rate_limit_info":{"unifiedWindows":{"seven_day_opus":{"utilization":0.5,"resetsAt":%d}}}}`, future),
		"every window already reset":    fmt.Sprintf(`{"type":"rate_limit_event","rate_limit_info":{"unifiedWindows":{"five_hour":{"utilization":0.5,"resetsAt":%d}}}}`, past),
	} {
		if a, ok := ParseClaudeRateLimitEvent([]byte(line), now); ok {
			t.Errorf("%s: read as %+v", name, a)
		}
	}
	over := fmt.Sprintf(`{"type":"rate_limit_event","rate_limit_info":{"unifiedWindows":{"five_hour":{"utilization":1.4,"resetsAt":%d}}}}`, future)
	if a, ok := ParseClaudeRateLimitEvent([]byte(over), now); !ok || a.Windows[0].UsedPercent != 100 {
		t.Errorf("a window past its limit: %+v %v, want 100%%", a, ok)
	}
}
