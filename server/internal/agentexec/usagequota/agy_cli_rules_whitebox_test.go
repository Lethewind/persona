// `agy usage --json` CLI parser rule migrated from
// internal/node/usagewindows_agy_cli_test.go (#33387, W10-1b1). The wire core lives in
// internal/agentexec/agy/quota; the node shim maps its tri-state status onto the root
// agyUsageCLIResult sentinels, which this test mirrors with the quota status constants. The
// process/state-machine tests stay in the node root.

package usagequota

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy/quota"
	"github.com/nwverse/persona/server/internal/proto"
)

// quotaAgyUsageCLISample is what agy 1.5.24 printed for `agy usage --json` on 2026-12-04.
const quotaAgyUsageCLISample = `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[` +
	`{"name":"Gemini Models","buckets":[` +
	`{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.19386,"reset_time":"2026-12-08T06:04:48Z"},` +
	`{"id":"gemini-5h","window":"5h","remaining_fraction":0.77356,"reset_time":"2026-12-04T09:04:48Z"}]},` +
	`{"name":"Claude and GPT models","buckets":[` +
	`{"id":"3p-weekly","window":"weekly","remaining_fraction":1,"reset_time":"1970-01-01T00:00:00Z"},` +
	`{"id":"3p-5h","window":"5h","remaining_fraction":1,"reset_time":"1970-01-01T00:00:00Z"}]}]}}}`

func quotaAgyWindowSummary(windows []proto.UsageWindow) []string {
	var out []string
	for _, w := range windows {
		reset := "open"
		if w.ResetsAt != nil {
			reset = w.ResetsAt.Format(time.RFC3339)
		}
		out = append(out, w.Label+"|"+w.Model+"|"+strconv.FormatFloat(w.UsedPercent, 'f', 3, 64)+"|"+reset)
	}
	return out
}

func TestParseAgyUsageCLI(t *testing.T) {
	now := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
	windows, result := quota.ParseCLIUsage([]byte(quotaAgyUsageCLISample), nil, true, now)
	if result != quota.CLIStatusRead {
		t.Fatalf("result = %v", result)
	}
	got := strings.Join(quotaAgyWindowSummary(windows), "\n")
	for _, want := range []string{
		"5h|Gemini Models|22.644|2026-12-04T09:04:48Z",
		"7d|Gemini Models|80.614|2026-12-08T06:04:48Z",
		// An epoch-zero reset_time is an open window, not an elapsed one.
		"5h|Claude and GPT models|0.000|open",
		"7d|Claude and GPT models|0.000|open",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if len(windows) != 4 {
		t.Errorf("got %d windows:\n%s", len(windows), got)
	}

	cases := []struct {
		name   string
		stdout string
		stderr string
		exited bool
		want   int
		lines  []string
	}{
		{name: "shell startup output before the JSON line", stdout: "welcome to zsh\n" + quotaAgyUsageCLISample + "\n", exited: true,
			want: quota.CLIStatusRead, lines: []string{"5h|Gemini Models|22.644|2026-12-04T09:04:48Z", "5h|Claude and GPT models|0.000|open",
				"7d|Gemini Models|80.614|2026-12-08T06:04:48Z", "7d|Claude and GPT models|0.000|open"}},
		{name: "top-level buckets, camelCase spellings, skipped buckets", exited: true, want: quota.CLIStatusRead,
			stdout: `{"status":"SUCCESS","command":{"name":"usage","data":{"buckets":[` +
				`{"id":"a-5h","remaining_fraction":0.5},` +
				`{"bucketId":"b","window":"weekly","remainingFraction":0.25,"resetTime":"2026-12-09T00:00:00Z","modelId":"m"},` +
				`{"id":"c-5h","window":"5h","remaining_fraction":0.5,"disabled":true},` +
				`{"id":"d-5h","window":"5h"},` +
				`{"id":"e-5h","window":"5h","remaining_fraction":0.5,"reset_time":"2026-12-04T07:00:00Z"},` +
				`{"id":"credits","remaining_fraction":0.5}]}}}`,
			lines: []string{"5h||50.000|open", "7d|m|75.000|2026-12-09T00:00:00Z"}},
		{name: "empty groups read as no windows", stdout: `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[]}}}`,
			exited: true, want: quota.CLIStatusRead},
		{name: "empty bucket list", stdout: `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"G","buckets":[]}]}}}`,
			exited: true, want: quota.CLIStatusRead},
		{name: "non-array buckets", stdout: `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"G","buckets":null}]}}}`,
			exited: true, want: quota.CLIStatusFailed},
		{name: "invalid JSON from a successful exit", stdout: `{"status":"SUCCESS","command":`, exited: true, want: quota.CLIStatusFailed},
		{name: "another command's answer", stdout: `{"status":"SUCCESS","command":{"name":"version","data":{}}}`, exited: true,
			want: quota.CLIStatusFailed},
		{name: "an error status", stdout: `{"status":"ERROR","command":{"name":"usage","data":{"groups":[]}}}`, exited: true,
			want: quota.CLIStatusFailed},
		{name: "a usage answer with a failed exit", stdout: `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[]}}}`,
			exited: false, want: quota.CLIStatusFailed},
		{name: "agy 1.5.20", stderr: `error: unexpected argument "usage" found` + "\n", exited: false, want: quota.CLIStatusUnsupported},
		{name: "unknown command printed with a zero exit", stdout: "Error: unknown command \"usage\" for \"agy\"\n", exited: true,
			want: quota.CLIStatusUnsupported},
		{name: "failed exit without a usage answer", stdout: "not json", exited: false, want: quota.CLIStatusUnsupported},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			windows, result := quota.ParseCLIUsage([]byte(tc.stdout), []byte(tc.stderr), tc.exited, now)
			if result != tc.want {
				t.Fatalf("result = %v, want %v", result, tc.want)
			}
			if got := quotaAgyWindowSummary(windows); strings.Join(got, ",") != strings.Join(tc.lines, ",") {
				t.Errorf("windows = %q, want %q", got, tc.lines)
			}
		})
	}
}
