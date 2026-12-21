package usagequota

import (
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy/quota"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestParseAgyUsageQuotaMigrated is the exact white-box case moved from the
// node root's usagewindows_agy_test.go (#33387, W10-1b1). The wire parser
// core lives in agentexec/agy/quota; this pins the window mapping the node
// quota cluster relies on.
func TestParseAgyUsageQuota(t *testing.T) {
	now := time.Date(2026, 11, 20, 23, 0, 0, 0, time.UTC)
	fiveHourReset := now.Add(5 * time.Hour)
	weeklyReset := now.Add(7 * 24 * time.Hour)
	got := quota.ParseQuotaWindows([]byte(`{"response":{
		"buckets":[
			{"bucketId":"a-weekly","window":"604800s","remainingFraction":0.25,"resetTime":"2026-11-27T23:00:00Z"},
			{"bucketId":"a-5h","remainingFraction":1.2},
			{"bucketId":"b_weekly","remainingFraction":-0.2,"modelId":"Other"},
			{"window":"5h","remainingFraction":0.4,"modelId":"Expired","resetTime":"2026-11-20T23:00:00Z"},
			{"window":"5h","remainingFraction":0.4,"modelId":"Disabled","disabled":true},
			{"window":"5h","remainingAmount":12,"modelId":"Amount"},
			{"window":"monthly","remainingFraction":0.1},
			{"window":"5h","remainingFraction":0.5,"modelId":"Example Flash"}
		],
		"groups":[{"displayName":"Example Models","buckets":[
			{"window":"18000s","remainingFraction":0.75,"resetTime":"2026-11-21T04:00:00Z"},
			{"window":"5h","remainingFraction":0.25,"modelId":"Example Flash"},
			{"window":" Weekly ","remainingFraction":1,"resetTime":"1970-01-01T00:00:00Z"}
		]}]
	}}`), now)
	want := []proto.UsageWindow{
		{Label: "5h", WindowMinutes: 300, UsedPercent: 0},
		{Label: "5h", WindowMinutes: 300, UsedPercent: 50, Model: "Example Flash"},
		{Label: "5h", WindowMinutes: 300, UsedPercent: 25, ResetsAt: &fiveHourReset, Model: "Example Models"},
		{Label: "7d", WindowMinutes: 10080, UsedPercent: 75, ResetsAt: &weeklyReset},
		{Label: "7d", WindowMinutes: 10080, UsedPercent: 100, Model: "Other"},
		{Label: "7d", WindowMinutes: 10080, UsedPercent: 0, Model: "Example Models"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("quota windows = %+v, want %+v", got, want)
	}
	for _, payload := range []string{
		`{}`, `{"response":{}}`, `{"response":{"buckets":null}}`, `{"response":{"groups":{}}}`,
		`{"response":{"groups":[{"buckets":null}],"buckets":[{"window":"5h","remainingFraction":0.5}]}}`,
	} {
		if got := quota.ParseQuotaWindows([]byte(payload), now); len(got) != 0 {
			t.Errorf("payload %s produced windows %+v", payload, got)
		}
	}
}

func TestDedupeAgyUsagePreservesMergedLaunchers(t *testing.T) {
	now := time.Now().UTC()
	sourceA := proto.AgyLauncherUsageSource("agy-acct-a")
	sourceB := proto.AgyLauncherUsageSource("agy-acct-b")
	accounts := map[string]proto.UsageNodeAccount{
		"runtime:agy:acct-a": {
			UsageAccount: proto.UsageAccount{Provider: "antigravity", SampledAt: now},
			SourceKey:    "runtime:agy:acct-a",
			AccountKey:   "acct-a",
		},
		sourceA: {
			UsageAccount: proto.UsageAccount{Provider: "antigravity", SampledAt: now.Add(-time.Minute)},
			SourceKey:    sourceA,
			AccountKey:   "acct-a",
			Launchers:    []string{"agy-acct-a"},
		},
		sourceB: {
			UsageAccount: proto.UsageAccount{Provider: "antigravity", SampledAt: now},
			SourceKey:    sourceB,
			AccountKey:   "acct-b",
			Launchers:    []string{"agy-acct-b"},
		},
	}

	DedupeAgyUsage(accounts)
	if len(accounts) != 2 {
		t.Fatalf("expected 2 deduplicated accounts, got %+v", accounts)
	}
	if want := []string{"agy", "agy-acct-a"}; !reflect.DeepEqual(accounts["runtime:agy:acct-a"].Launchers, want) {
		t.Fatalf("runtime:agy:acct-a launchers = %v, want %v", accounts["runtime:agy:acct-a"].Launchers, want)
	}
	if want := []string{"agy-acct-b"}; !reflect.DeepEqual(accounts[sourceB].Launchers, want) {
		t.Fatalf("sourceB launchers = %v, want %v", accounts[sourceB].Launchers, want)
	}
}

func TestDedupeAgyUsageByEmail(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct {
		name, runtimeKey, launcherKey, launcherName string
		want                                        int
	}{
		{name: "keyed launcher", launcherKey: "agy-a", launcherName: "alice@example.com", want: 1},
		{name: "keyed runtime", runtimeKey: "agy-a", launcherName: "alice@example.com", want: 1},
		{name: "both keyless", launcherName: "alice@example.com", want: 1},
		{name: "different keys", runtimeKey: "agy-a", launcherKey: "agy-b", launcherName: "alice@example.com", want: 2},
		{name: "different emails", launcherKey: "agy-b", launcherName: "bob@example.com", want: 2},
		{name: "ambiguous email", runtimeKey: "agy-a", launcherKey: "agy-b", launcherName: "alice@example.com", want: 3},
		{name: "unnamed", launcherName: "Antigravity", want: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtimeName := " Alice@Example.COM "
			if tc.launcherName == "Antigravity" {
				runtimeName = tc.launcherName
			}
			accounts := map[string]proto.UsageNodeAccount{
				"runtime:agy":    {UsageAccount: proto.UsageAccount{Provider: "agy", Name: runtimeName, SampledAt: now}, AccountKey: tc.runtimeKey},
				"agy-launcher:a": {UsageAccount: proto.UsageAccount{Provider: "antigravity", Name: tc.launcherName, SampledAt: now.Add(-time.Minute)}, AccountKey: tc.launcherKey},
			}
			if tc.name == "ambiguous email" {
				accounts["agy-launcher:b"] = proto.UsageNodeAccount{
					UsageAccount: proto.UsageAccount{Provider: "agy", Name: "alice@example.com", SampledAt: now},
				}
			}
			DedupeAgyUsage(accounts)
			if len(accounts) != tc.want {
				t.Fatalf("expected %d accounts, got %+v", tc.want, accounts)
			}
			if tc.want == 1 {
				wantKey := tc.runtimeKey + tc.launcherKey
				if got := accounts["runtime:agy"]; !got.SampledAt.Equal(now) || got.AccountKey != wantKey {
					t.Fatalf("expected the latest reading with key %q, got %+v", wantKey, got)
				}
			}
		})
	}
}
