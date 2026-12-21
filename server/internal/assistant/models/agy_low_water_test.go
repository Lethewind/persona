package models

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A healthy account that is ahead of its pace and a nearly used-up one both have no pace headroom (H = 0). Before the
// low-water tier the nearly used-up one won on fewer active sessions or a higher priority.
func TestAgyScheduleDemotesLowWaterAccounts(t *testing.T) {
	zero := candidateHeadroom{Known: true}
	some := candidateHeadroom{Known: true, H: 0.05}
	accounts := []agyAccountRank{
		{launcher: "agy@nearly-out", headroom: zero, low: true, used: 97},
		{launcher: "agy@low", headroom: zero, low: true, used: 92},
		{launcher: "agy@unknown"},
		{launcher: "agy@ahead-of-pace", headroom: zero, used: 60, active: 2, priority: 3},
		{launcher: "agy@some", headroom: some, active: 4, priority: 4},
	}
	slices.SortFunc(accounts, compareAgyAccounts)
	var names []string
	for _, account := range accounts {
		names = append(names, account.launcher)
	}
	if want := []string{"agy@some", "agy@ahead-of-pace", "agy@unknown", "agy@low", "agy@nearly-out"}; !slices.Equal(names, want) {
		t.Fatalf("dispatch order: %v, want %v", names, want)
	}
}

func TestAgyLowWaterReadsTheModelGroupsCurrentWindows(t *testing.T) {
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	account := proto.UsageAccount{ID: "agy-1", Provider: "antigravity", SampledAt: now, Windows: []proto.UsageWindow{
		paceAt(now, "5h", 300, 4*time.Hour, 93, "Gemini models"),
		paceAt(now, "7d", 10080, 24*time.Hour, 40, "Gemini models"),
		paceAt(now, "5h", 300, time.Hour, 20, "Claude and GPT models"),
		paceAt(now, "7d", 10080, 24*time.Hour, 91, "Claude and GPT models"),
	}}
	for _, test := range []struct {
		name     string
		accounts []proto.UsageAccount
		model    string
		used     float64
		low      bool
	}{
		{"gemini runs low on its 5-hour window", []proto.UsageAccount{account}, "gemini-3-pro", 93, true},
		{"claude runs low on its group's weekly window", []proto.UsageAccount{account}, "claude-sonnet-4-6", 91, true},
		{"at the line", []proto.UsageAccount{{Provider: "antigravity", SampledAt: now, Windows: []proto.UsageWindow{
			paceAt(now, "5h", 300, time.Hour, 90, "")}}}, "", 90, true},
		{"just above the line", []proto.UsageAccount{{Provider: "antigravity", SampledAt: now, Windows: []proto.UsageWindow{
			paceAt(now, "5h", 300, time.Hour, 89.9, "")}}}, "", 89.9, false},
		{"a stale reading says nothing", []proto.UsageAccount{{Provider: "antigravity", Stale: true, Windows: []proto.UsageWindow{
			paceAt(now, "5h", 300, time.Hour, 99, "")}}}, "", 0, false},
		{"a window past its reset says nothing", []proto.UsageAccount{{Provider: "antigravity", SampledAt: now, Windows: []proto.UsageWindow{
			paceAt(now, "5h", 300, 6*time.Hour, 99, "")}}}, "", 0, false},
		{"another provider says nothing", []proto.UsageAccount{{Provider: "codex", SampledAt: now, Windows: []proto.UsageWindow{
			paceAt(now, "5h", 300, time.Hour, 99, "")}}}, "", 0, false},
		{"low only when every account is", []proto.UsageAccount{
			{Provider: "antigravity", SampledAt: now, Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 95, "")}},
			{Provider: "antigravity", SampledAt: now, Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 30, "")}},
		}, "", 30, false},
	} {
		used, low := agyLowWater(test.accounts, test.model, now)
		if used != test.used || low != test.low {
			t.Errorf("%s: used %v low %t, want %v %t", test.name, used, low, test.used, test.low)
		}
	}
}

// The usage-limit fallback of a cross-account pool moves to an account with quota left before one that runs low, keeps
// a low account eligible when it is all there is, and leaves an explicit pool's saved order alone.
func TestAgyPoolFallbackAvoidsLowWaterAccounts(t *testing.T) {
	component, host := launcherHealthHub(t)
	devices := newFleetDevsT5()
	node := devices.add("l4", "l4")
	host.setDevsT5(devices)
	profiles := assistantwire.AgyProfiles{}
	for _, id := range []proto.AgyProfileID{"work", "spare", "home"} {
		profiles.Profiles = append(profiles.Profiles, assistantwire.AgyProfileView{
			ID: id, Launcher: "agy@" + string(id), Enabled: proto.BoolTrue, SignedIn: proto.BoolTrue,
		})
	}
	node.call = func(method string, _ json.RawMessage) (any, error) {
		if method != assistantwire.AgyProfilesListRPC {
			return nil, context.DeadlineExceeded
		}
		return profiles, nil
	}
	now := time.Now()
	reading := func(id string, used float64) proto.UsageAccount {
		// An hour into the window: 20% is on pace, so every reading here has no pace headroom.
		return proto.UsageAccount{ID: id, Provider: "antigravity", Local: true, Origin: "l4/source/agy-profile:" + id,
			SampledAt: now, Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, used, "")}}
	}
	current := ConversationExecution{Machine: "l4", Launcher: "agy@work"}
	configured := []string{"agy@spare", "agy@home", "claude"}
	for _, test := range []struct {
		name        string
		mode        assistantwire.AgyPoolMode
		spare, home float64
		want        []string
	}{
		{"pooled skips the low account first", assistantwire.AgyPoolPooled, 95, 60, []string{"agy@home", "agy@spare", "claude"}},
		{"auto fallback skips the low account first", assistantwire.AgyPoolAutoFallback, 95, 60, []string{"agy@home", "agy@spare", "claude"}},
		{"all low: most left first, none dropped", assistantwire.AgyPoolPooled, 97, 93, []string{"agy@home", "agy@spare", "claude"}},
		{"explicit keeps the saved order", assistantwire.AgyPoolExplicit, 95, 60, configured},
	} {
		profiles.PoolMode = test.mode
		devices.mu.Lock()
		devices.accounts = []proto.UsageAccount{reading("spare", test.spare), reading("home", test.home)}
		devices.mu.Unlock()
		got := component.LimitFallbackOrder(t.Context(), current, configured, true, false, 8, nil)
		if !slices.Equal(got, test.want) {
			t.Errorf("%s: order %v, want %v", test.name, got, test.want)
		}
	}
}
