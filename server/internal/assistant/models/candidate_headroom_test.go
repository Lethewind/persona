package models

import (
	"math"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models/headroom"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestUsageWindowMinutes(t *testing.T) {
	for _, c := range []struct {
		w    proto.UsageWindow
		want int
	}{
		{proto.UsageWindow{Label: "5h"}, 300},
		{proto.UsageWindow{Label: "7d", WindowMinutes: 1}, 10080},
		{proto.UsageWindow{Label: "45m"}, 45},
		{proto.UsageWindow{Label: "weekly", WindowMinutes: 10080}, 10080},
		{proto.UsageWindow{}, 0},
	} {
		if got := usageWindowMinutes(c.w); got != c.want {
			t.Errorf("%+v: %d, want %d", c.w, got, c.want)
		}
	}
	sShort, rShort := headroom.PaceParams(300)
	sLong, rLong := headroom.PaceParams(10080)
	s60, r60 := headroom.PaceParams(60)
	if sShort != s60 || rShort != r60 || sShort == sLong || rShort == rLong {
		t.Fatal("pace parameters by window length")
	}
}

func TestOrderedHeadroomAtReserve(t *testing.T) {
	now := time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC)
	reset := now.Add(time.Hour)
	for _, tc := range []struct {
		label string
		limit float64
	}{{"5h", 85}, {"7d", 90}} {
		for _, used := range []float64{math.Nextafter(tc.limit, 0), tc.limit, math.Nextafter(tc.limit, 100)} {
			w := proto.UsageWindow{Label: tc.label, UsedPercent: used, ResetsAt: &reset}
			pp, recovers, ok := windowHeadroomFor(w, now, CandidatePolicyOrdered)
			wantRecovery := reset
			if used < tc.limit {
				wantRecovery = now
			}
			if !ok || pp != tc.limit-used || !recovers.Equal(wantRecovery) {
				t.Errorf("%s at %g%%: got %g points, recovery %v, known %v, want %g points, recovery %v, known true",
					tc.label, used, pp, recovers, ok, tc.limit-used, wantRecovery)
			}
		}
	}
}

func TestAntigravityWindowBuckets(t *testing.T) {
	now := time.Now()
	reset := now.Add(time.Hour)
	account := proto.UsageAccount{Provider: "antigravity", Windows: []proto.UsageWindow{
		{WindowMinutes: 300, UsedPercent: 100, ResetsAt: &reset, Model: "Third party"},
		{WindowMinutes: 300, Model: "Gemini models"},
	}}
	for _, tc := range []struct {
		model        string
		known, ready bool
	}{
		{"claude-opus", true, false}, {"gpt-5", true, false}, {"gemini-pro", true, true}, {"", false, false},
	} {
		h := headroomOfFor([]proto.UsageAccount{account}, "agy", tc.model, now, CandidatePolicyOrdered)
		if h.Known != tc.known || (h.H > 0) != tc.ready {
			t.Errorf("model %q: got %+v, want known=%v ready=%v", tc.model, h, tc.known, tc.ready)
		}
	}
}

func TestExhaustionRecoveryAcrossWindowsAndAccounts(t *testing.T) {
	now := time.Now()
	after := func(d time.Duration) *time.Time { at := now.Add(d); return &at }
	account := func(id string, windows ...proto.UsageWindow) proto.UsageAccount {
		return proto.UsageAccount{ID: id, Provider: "codex", Windows: windows}
	}
	first := account("first", proto.UsageWindow{WindowMinutes: 300, UsedPercent: 100, ResetsAt: after(time.Hour)},
		proto.UsageWindow{WindowMinutes: 10080, UsedPercent: 100, ResetsAt: after(24 * time.Hour)})
	second := account("second", proto.UsageWindow{WindowMinutes: 300, UsedPercent: 100, ResetsAt: after(2 * time.Hour)},
		proto.UsageWindow{WindowMinutes: 10080, UsedPercent: 99, ResetsAt: after(48 * time.Hour)})
	for _, policy := range []string{CandidatePolicyPace, CandidatePolicyOrdered} {
		h := headroomOfFor([]proto.UsageAccount{first, second}, "codex", "", now, policy)
		if !h.exhaustedUntil.Equal(*after(2 * time.Hour)) {
			t.Fatalf("%s: hard recovery = %v, want the first account that regains quota", policy, h)
		}
		for _, unknown := range []proto.UsageAccount{
			{ID: "stale", Provider: "codex", StaleAt: &now, Windows: second.Windows},
			account("unknown", proto.UsageWindow{WindowMinutes: 300, UsedPercent: 100}),
			account("healthy", proto.UsageWindow{WindowMinutes: 300}),
		} {
			h := headroomOfFor([]proto.UsageAccount{first, unknown}, "codex", "", now, policy)
			if !h.exhaustedUntil.IsZero() {
				t.Errorf("%s: %s pooled sibling was blocked: %+v", policy, unknown.ID, h)
			}
		}
	}
}

func TestReportedUsageAbove100IsExhausted(t *testing.T) {
	now := time.Now()
	reset := now.Add(time.Hour)
	account := proto.UsageAccount{Provider: "codex", Windows: []proto.UsageWindow{
		{WindowMinutes: 300, UsedPercent: 100.1, ResetsAt: &reset},
	}}
	h := headroomOfFor([]proto.UsageAccount{account}, "codex", "", now, CandidatePolicyPace)
	if !h.exhaustedUntil.Equal(reset) {
		t.Fatalf("over-limit window recovers at %v, want %v", h.exhaustedUntil, reset)
	}
}

func TestLocalQuotaSources(t *testing.T) {
	for _, tc := range []struct {
		provider string
		launcher proto.Launcher
		want     string
	}{
		{"claude", proto.Launcher{Name: "renamed", QuotaScope: "claude:profile"}, "claude-cli:profile"},
		{"codex", proto.Launcher{Name: "work", QuotaScope: "codex:home"}, "home"},
		{"antigravity", proto.Launcher{Name: "agy", QuotaScope: proto.RuntimeQuotaScope("agy", "agy")}, "runtime:agy"},
		{"antigravity", proto.Launcher{Name: "agy", QuotaScope: proto.RuntimeAccountQuotaScope("agy", "agy", "file:acct-a")}, "runtime:agy"},
		{"antigravity", proto.Launcher{Name: "agy", Source: "agy", Assistant: true, QuotaScope: proto.RuntimeAccountQuotaScope("agy", "agy", "file:acct-a")}, "runtime:agy"},
		{"antigravity", proto.Launcher{Name: "work"}, proto.AgyLauncherUsageSource("work")},
		{"antigravity", proto.Launcher{Name: "work", Source: "companion", Assistant: true, QuotaScope: proto.RuntimeQuotaScope("companion", "work")}, "runtime:companion"},
		{"antigravity", proto.Launcher{Name: "work", Source: "companion", Assistant: true, QuotaScope: proto.RuntimeAccountQuotaScope("companion", "work", "file:acct-a")}, "runtime:companion"},
		{"antigravity", proto.Launcher{Name: "work", Source: "companion", QuotaScope: proto.RuntimeQuotaScope("companion", "work")}, ""},
		{"antigravity", proto.Launcher{Name: "agy", QuotaScope: "unrelated"}, ""},
	} {
		if got := localQuotaSource(tc.provider, tc.launcher); got != tc.want {
			t.Errorf("%s %s: got %q, want %q", tc.provider, tc.launcher.Name, got, tc.want)
		}
	}
}

func TestPoolExhaustionRequiresAllInventorySeats(t *testing.T) {
	pool := GatewayQuotaPool{Source: "pool", Provider: "codex"}
	accounts := []proto.UsageAccount{{Provider: "codex", Ref: "pool:a"}}
	inventory := proto.GatewayAccounts{Sources: []proto.GatewaySource{{ID: "pool", Complete: true}},
		Accounts: []proto.GatewayAccount{{Source: "pool", AccountID: "a", Provider: "codex"}}}
	if !poolWindowsCoverInventory(accounts, inventory, pool) {
		t.Fatal("all seats are covered")
	}
	inventory.Accounts = append(inventory.Accounts, proto.GatewayAccount{Source: "pool", AccountID: "b", Provider: "codex", Schedulable: true})
	if poolWindowsCoverInventory(accounts, inventory, pool) {
		t.Fatal("a schedulable seat has no window")
	}
}

func TestHeadroomPartnerIsolation(t *testing.T) {
	now := time.Now()
	for _, scope := range []string{"partner", "partner models"} {
		for _, exhaustPartner := range []bool{true, false} {
			partner, gemini := 100., 0.
			if !exhaustPartner {
				partner, gemini = gemini, partner
			}
			accounts := []proto.UsageAccount{{Provider: "antigravity", Windows: []proto.UsageWindow{
				paceAt(now, "5h", 300, time.Hour, partner, scope), paceAt(now, "5h", 300, time.Hour, gemini, "gemini"),
			}}}
			for model, empty := range map[string]bool{"claude-opus-5-5": exhaustPartner, "gpt-5": exhaustPartner, "gemini-4-neon": !exhaustPartner} {
				for _, policy := range []string{CandidatePolicyOrdered, CandidatePolicyPace} {
					h := headroomOfFor(accounts, "agy", model, now, policy)
					if !h.Known || (h.H == 0) != empty {
						t.Errorf("%s %s %s empty=%v: %+v", scope, model, policy, empty, h)
					}
				}
			}
		}
	}
}

func TestExhaustedWindowWithCreditsAvailableDoesNotSetExhaustedUntil(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	weekReset := now.Add(48 * time.Hour)
	withCredits := proto.UsageAccount{
		ID: "codex-credits", Provider: "codex", CreditsAvailable: true, SampledAt: now,
		Windows: []proto.UsageWindow{{Label: "7d", WindowMinutes: 10080, UsedPercent: 100, ResetsAt: &weekReset}},
	}
	withoutCredits := proto.UsageAccount{
		ID: "codex-plain", Provider: "codex", CreditsAvailable: false, SampledAt: now,
		Windows: []proto.UsageWindow{{Label: "7d", WindowMinutes: 10080, UsedPercent: 100, ResetsAt: &weekReset}},
	}
	for _, policy := range []string{CandidatePolicyPace, CandidatePolicyOrdered} {
		h := headroomOfFor([]proto.UsageAccount{withCredits}, "codex", "", now, policy)
		if !h.Known || h.H != 0 || !h.exhaustedUntil.IsZero() {
			t.Fatalf("%s with credits: got %+v, want Known=true H=0 exhaustedUntil=zero", policy, h)
		}
		if !h.limit.ok || h.limit.used != 100 {
			t.Fatalf("%s with credits: expected preserved 100%% window limit, got %+v", policy, h.limit)
		}
		hMixed := headroomOfFor([]proto.UsageAccount{withoutCredits, withCredits}, "codex", "", now, policy)
		if !hMixed.exhaustedUntil.IsZero() {
			t.Fatalf("%s mixed pool with one credit-backed account must not hard-exhaust: %+v", policy, hMixed)
		}
		hBlocked := headroomOfFor([]proto.UsageAccount{withoutCredits}, "codex", "", now, policy)
		if !hBlocked.exhaustedUntil.Equal(weekReset) {
			t.Fatalf("%s without credits: exhaustedUntil = %v, want %v", policy, hBlocked.exhaustedUntil, weekReset)
		}
	}
}
