package devices

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func fp(v float64) *float64     { return &v }
func tp(t time.Time) *time.Time { return &t }

func gwWindow(kind string, used *float64, resets time.Time) proto.GatewayWindow {
	return proto.GatewayWindow{Kind: kind, Scope: "account", UsedRatio: used, ResetsAt: tp(resets)}
}

func gwAccount(provider, status string, schedulable bool, cooldown *time.Time, stale bool, wins ...proto.GatewayWindow) proto.GatewayAccount {
	return proto.GatewayAccount{Provider: provider, Status: status, Schedulable: schedulable, CooldownUntil: cooldown, Windows: wins, Stale: stale}
}

func localAccount(provider, name string, stale bool, wins ...proto.UsageWindow) proto.UsageAccount {
	return proto.UsageAccount{Provider: provider, Name: name, Local: true, Stale: stale, SampledAt: time.Now(), Windows: wins}
}

func poolAccount(provider, name string, stale bool, wins ...proto.UsageWindow) proto.UsageAccount {
	a := localAccount(provider, name, stale, wins...)
	a.Sources = []string{"Relay"}
	return a
}

func TestCachedUsageReadsKeepOneSnapshotWithoutPolling(t *testing.T) {
	d := newTestDevices(t)
	now := time.Now()
	cooldown := now.Add(time.Hour)
	d.usageGW.setConfig(UsageConfig{Sources: []UsageSourceConfig{{ID: "pool", Name: "Pool", Type: "relay"}}})
	d.usageGW.mu.Lock()
	d.usageGW.state["pool"] = &gatewayState{okAt: now, inventory: []proto.GatewayAccount{
		gwAccount("claude", "cooldown", false, &cooldown, false),
	}}
	d.usageGW.mu.Unlock()
	asked := usageMac(t, d, "seat", proto.UsageSnapshot{
		Enabled: true,
		Accounts: []proto.UsageNodeAccount{{UsageAccount: localAccount("codex", "Seat", false,
			uw("5h", 300, 100, now.Add(time.Hour)))}},
	}, nil)
	checkCacheMiss := func(name string) {
		t.Helper()
		ctx := WithCachedUsage(t.Context())
		if got := d.UsageAccounts(ctx); len(got) != 0 {
			t.Errorf("%s cache returned usage accounts: %+v", name, got)
		}
		snap := d.CapacitySnapshot(ctx)
		if len(snap.Providers) != 1 {
			t.Fatalf("%s cache should leave only the gateway's capacity: %+v", name, snap.Providers)
		}
		if p, ok := snap.Provider("claude"); !ok || !p.Saturated() || p.EarliestRecovery == nil || !p.EarliestRecovery.Equal(cooldown) {
			t.Errorf("%s cache lost the exhausted gateway's capacity: %+v", name, p)
		}
	}
	checkCacheMiss("cold")
	if got := asked(); len(got) != 0 {
		t.Fatalf("cold cache called the node: %v", got)
	}
	if got := d.UsageAccounts(t.Context()); len(got) != 1 {
		t.Fatalf("ordinary usage read did not populate the cache: %+v", got)
	}
	cached := WithCachedUsage(t.Context())
	if got := d.UsageAccounts(cached); len(got) != 1 || got[0].Provider != "codex" {
		t.Fatalf("warm cache: %+v", got)
	}
	// Simulate invalidation after the request captured its snapshot.
	d.usageWin.mu.Lock()
	d.usageWin.at = now.Add(-usageHubFresh)
	d.usageWin.mu.Unlock()
	checkCacheMiss("expired")
	if p, ok := d.CapacitySnapshot(cached).Provider("codex"); !ok || !p.Saturated() {
		t.Fatalf("capacity fallback did not use the request's original snapshot: %+v", p)
	}
	if got := asked(); !slices.Equal(got, []string{"usage.windows"}) {
		t.Fatalf("node calls: %v, want only the ordinary usage read", got)
	}
}

func TestRegisteredFileUsageIsVisibleWithoutInfluencingScheduler(t *testing.T) {
	d := newTestDevices(t)
	reset := time.Now().UTC().Add(time.Hour)
	launcher := proto.UsageNodeAccount{UsageAccount: localAccount("codex", "Launcher", false, uw("5h", 300, 100, reset)),
		AccountKey: "verified-account"}
	makeRegistration := func(provider, name, digestChar string) proto.UsageNodeAccount {
		account := localAccount(provider, name, false, uw("5h", 300, 10, reset))
		account.ReadingSource = proto.UsageReadingLocalFile
		return proto.UsageNodeAccount{UsageAccount: account, SourceKey: proto.LocalFileUsageSourcePrefix + strings.Repeat(digestChar, 64)}
	}
	asked := usageMac(t, d, "computer", proto.UsageSnapshot{Enabled: true, Accounts: []proto.UsageNodeAccount{
		launcher, makeRegistration("codex", "Local quota", "a"), makeRegistration("example", "Example quota", "b"),
	}}, nil)
	if accounts := d.UsageAccounts(t.Context()); len(accounts) != 1 || accounts[0].Name != "Launcher" {
		t.Fatalf("scheduler quota should contain only the launcher account: %+v", accounts)
	}
	ctx := WithCachedUsage(t.Context())
	if accounts := d.UsageAccounts(ctx); len(accounts) != 1 || accounts[0].CodexAccountKey != launcher.AccountKey {
		t.Fatalf("cached scheduler quota should preserve the keyed launcher: %+v", accounts)
	}
	capacity := d.CapacitySnapshot(ctx)
	if slot, ok := capacity.Provider("codex"); !ok || len(capacity.Providers) != 1 || slot.Accounts != 1 || !slot.Saturated() {
		t.Fatalf("display-only accounts should neither add capacity nor mask an exhausted launcher: %+v", capacity)
	}

	mux := http.NewServeMux()
	d.usageWindowRoutes(mux)
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/usage/windows", nil))
	var public struct{ Accounts []proto.UsageAccount }
	if err := json.Unmarshal(recorder.Body.Bytes(), &public); err != nil || recorder.Code != http.StatusOK || len(public.Accounts) != 3 {
		t.Fatalf("public usage should still include both registered file accounts: status %d, accounts %+v, error %v",
			recorder.Code, public.Accounts, err)
	}
	if calls := asked(); !slices.Equal(calls, []string{"usage.windows"}) {
		t.Fatalf("scheduler and public reads should use one shared poll, got %v", calls)
	}
}

// The panel and the assistant's live snapshot show an Antigravity allowance read on a computer and by an external source
// as one row (DisplayUsageAccounts); scheduling keeps reading both rows, and the shared cache keeps both (#44062).
func TestDisplayUsageAccountsLeavesSchedulingUnfolded(t *testing.T) {
	d := newTestDevices(t)
	now := time.Now().UTC().Truncate(time.Second)
	build := func() []proto.UsageAccount {
		window := func(model string, used float64) []proto.UsageWindow {
			w := uw("7d", 10080, used, now.Add(100*time.Hour))
			w.Model = model
			return []proto.UsageWindow{w}
		}
		return []proto.UsageAccount{
			{ID: "native", Provider: "antigravity", Name: "Antigravity", Local: true, Machines: []string{"devbox"},
				SampledAt: now, Windows: window("Gemini Models", 40)},
			{ID: "external", Provider: "antigravity", Name: "Antigravity · Gemini", Pass: true, Sources: []string{"External"},
				SampledAt: now.Add(-time.Minute), Windows: window("", 30)},
		}
	}
	d.usageWin.mu.Lock()
	d.usageWin.merged, d.usageWin.at = build(), now
	d.usageWin.mu.Unlock()
	capacity := d.CapacitySnapshot(t.Context()).Providers

	recorder := httptest.NewRecorder()
	d.Handler(http.NotFoundHandler()).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/usage/windows", nil))
	var panel struct{ Accounts []proto.UsageAccount }
	if err := json.Unmarshal(recorder.Body.Bytes(), &panel); err != nil {
		t.Fatal(err)
	}
	for name, shown := range map[string][]proto.UsageAccount{
		"panel": panel.Accounts, "snapshot": DisplayUsageAccounts(d.UsageAccounts(t.Context()), now),
	} {
		if len(shown) != 1 || shown[0].ID != "external" || !slices.Equal(shown[0].Machines, []string{"devbox"}) ||
			len(shown[0].Windows) != 1 || shown[0].Windows[0].UsedPercent != 40 {
			t.Errorf("%s: want one folded row with the newer reading: %+v", name, shown)
		}
	}

	if got := d.UsageAccounts(t.Context()); !reflect.DeepEqual(got, build()) {
		t.Errorf("scheduling should still read both rows as they were: %+v", got)
	}
	if got := d.CapacitySnapshot(t.Context()).Providers; !reflect.DeepEqual(got, capacity) {
		t.Errorf("capacity changed after the rows were shown: %+v, want %+v", got, capacity)
	}
	d.usageWin.mu.Lock()
	defer d.usageWin.mu.Unlock()
	if !reflect.DeepEqual(d.usageWin.merged, build()) {
		t.Errorf("the shared cache was changed: %+v", d.usageWin.merged)
	}
}

// The builder counts gateway accounts from the inventory with their schedulable/cooldown/disabled state, takes the
// cooldown end as the recovery time, and leaves a healthy account out of the recovery.
func TestBuildCapacityFromGatewayInventory(t *testing.T) {
	now := time.Now()
	coolUntil := now.Add(20 * time.Minute)
	reset := now.Add(time.Hour)
	inv := proto.GatewayAccounts{Accounts: []proto.GatewayAccount{
		gwAccount("codex", "active", true, nil, false),
		gwAccount("codex", "cooldown", true, tp(coolUntil), false),
		gwAccount("codex", "disabled", false, nil, false),
		gwAccount("codex", "exhausted", false, nil, false, gwWindow("five_hour", fp(1), reset)),
	}}
	got := buildCapacitySnapshot(inv, nil, now)
	if len(got.Providers) != 1 {
		t.Fatalf("want one provider: %+v", got.Providers)
	}
	p := got.Providers[0]
	if p.Provider != "codex" || p.Accounts != 4 || p.Available != 1 || p.Stale {
		t.Fatalf("codex entry: %+v", p)
	}
	if p.EarliestRecovery == nil || !p.EarliestRecovery.Equal(coolUntil) {
		t.Fatalf("recovery wants the cooldown end %s, got %v", coolUntil, p.EarliestRecovery)
	}
	if p.Saturated() {
		t.Fatalf("one account is available: not saturated")
	}
}

// Every account unavailable with fresh data saturates the provider; the nearest window reset is the recovery, and
// Saturated flips back to false once that data is stale.
func TestBuildCapacitySaturationAndStaleness(t *testing.T) {
	now := time.Now()
	soon, later := now.Add(30*time.Minute), now.Add(2*time.Hour)
	inv := proto.GatewayAccounts{Accounts: []proto.GatewayAccount{
		gwAccount("claude", "exhausted", false, nil, false, gwWindow("five_hour", fp(1), later)),
		gwAccount("claude", "cooldown", true, tp(soon), false),
	}}
	fresh := buildCapacitySnapshot(inv, nil, now)
	p := fresh.Providers[0]
	if !p.Saturated() || p.Available != 0 {
		t.Fatalf("fresh: want saturated: %+v", p)
	}
	if p.EarliestRecovery == nil || !p.EarliestRecovery.Equal(soon) {
		t.Fatalf("want the soonest recovery %s, got %v", soon, p.EarliestRecovery)
	}
	for i := range inv.Accounts {
		inv.Accounts[i].Stale = true
	}
	stale := buildCapacitySnapshot(inv, nil, now)
	if !stale.Providers[0].Stale || stale.Providers[0].Saturated() {
		t.Fatalf("stale data must not saturate: %+v", stale.Providers[0])
	}
}

func TestBuildCapacityRecoveryUsesOnlyFreshAccounts(t *testing.T) {
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	soon, later := now.Add(5*time.Minute), now.Add(time.Hour)
	inv := proto.GatewayAccounts{Accounts: []proto.GatewayAccount{
		gwAccount("codex", "cooldown", true, tp(soon), true),
		gwAccount("codex", "exhausted", false, nil, false, gwWindow("five_hour", fp(1), later)),
		gwAccount("claude", "exhausted", false, nil, false),
	}}
	usage := []proto.UsageAccount{{
		Provider: "claude", Local: true, Stale: true, SampledAt: now.Add(-time.Hour),
		Windows: []proto.UsageWindow{uw("5h", 300, 100, soon)},
	}}
	snap := buildCapacitySnapshot(inv, usage, now)
	codex, _ := snap.Provider("codex")
	claude, _ := snap.Provider("claude")
	for _, p := range []proto.ProviderCapacity{codex, claude} {
		if p.Accounts != 2 || p.Available != 0 || p.Stale || !p.Saturated() {
			t.Fatalf("want two unavailable accounts with fresh evidence, got %+v", p)
		}
	}
	if codex.EarliestRecovery == nil || !codex.EarliestRecovery.Equal(later) {
		t.Errorf("recovery = %v, want fresh reset %s", codex.EarliestRecovery, later)
	}
	if claude.EarliestRecovery != nil {
		t.Errorf("recovery = %v, want nil without a fresh reset", claude.EarliestRecovery)
	}

	inv.Accounts = append(inv.Accounts, gwAccount("codex", "active", true, nil, true))
	withRoom, _ := buildCapacitySnapshot(inv, usage, now).Provider("codex")
	if withRoom.Accounts != 3 || withRoom.Available != 1 || withRoom.Stale || withRoom.Saturated() {
		t.Errorf("a stale schedulable account should still count toward availability: %+v", withRoom)
	}
}

// Local windows fill in providers no gateway reported; a gateway-sourced sidebar account is not counted twice, and a
// per-model exhaustion does not take the account down while its plan window still has room.
func TestBuildCapacityFromLocalWindows(t *testing.T) {
	now := time.Now()
	reset := now.Add(90 * time.Minute)
	usage := []proto.UsageAccount{
		// gateway-sourced: the inventory already counts it
		poolAccount("codex", "pool seat", false, uw("5h", 300, 12, now.Add(2*time.Hour))),
		// local account, plan window exhausted: unavailable until its reset
		localAccount("codex", "local codex", false, uw("5h", 300, 100, reset)),
		// local claude: only a per-model window is full, the plan is fine
		localAccount("claude", "local claude", false,
			uw("5h", 300, 40, now.Add(3*time.Hour)),
			proto.UsageWindow{WindowMinutes: 300, UsedPercent: 100, Model: "fable", ResetsAt: tp(now.Add(time.Hour))}),
	}
	inv := proto.GatewayAccounts{Accounts: []proto.GatewayAccount{
		gwAccount("codex", "active", true, nil, false),
	}}
	got := buildCapacitySnapshot(inv, usage, now)
	byID := map[string]proto.ProviderCapacity{}
	for _, p := range got.Providers {
		byID[p.Provider] = p
	}
	codex := byID["codex"] // one inventory account + one local account, the pool sidebar one skipped
	if codex.Accounts != 2 || codex.Available != 1 {
		t.Fatalf("codex: %+v", codex)
	}
	if codex.EarliestRecovery == nil || !codex.EarliestRecovery.Equal(reset) {
		t.Fatalf("codex recovery: %v", codex.EarliestRecovery)
	}
	claude := byID["claude"]
	if claude.Accounts != 1 || claude.Available != 1 || claude.EarliestRecovery != nil {
		t.Fatalf("claude stays available on its plan window: %+v", claude)
	}
}

// No data means an empty, non-nil provider list (unknown, not saturated), and providers come back sorted.
func TestBuildCapacityEmptyAndSorted(t *testing.T) {
	got := buildCapacitySnapshot(proto.GatewayAccounts{}, nil, time.Now())
	if got.Providers == nil || len(got.Providers) != 0 || got.CheckedAt.IsZero() {
		t.Fatalf("empty snapshot: %+v", got)
	}
	inv := proto.GatewayAccounts{Accounts: []proto.GatewayAccount{
		gwAccount("kiro", "active", true, nil, false),
		gwAccount("claude", "active", true, nil, false),
		gwAccount("antigravity", "active", true, nil, false),
	}}
	got = buildCapacitySnapshot(inv, nil, time.Now())
	want := []string{"antigravity", "claude", "kiro"}
	for i, p := range got.Providers {
		if p.Provider != want[i] {
			t.Fatalf("order: %+v, want %v", got.Providers, want)
		}
	}
}

// A prepaid balance is money, not rate-limit capacity: a genuine zero, a rejected key and a failed first read must
// never count as available accounts, which would quiet a saturated provider (#11825).
func TestBuildCapacityIgnoresBalanceRows(t *testing.T) {
	now := time.Now()
	zero := proto.UsageAccount{Provider: "deepseek", Name: "DeepSeek", Ref: "balance:deepseek", Local: true, SampledAt: now,
		Balance: &proto.UsageBalance{Amount: "0.00", Currency: "CNY"}}
	failedKey := proto.UsageAccount{Provider: "deepseek", Name: "DeepSeek 2", Ref: "balance:deepseek-2", Local: true, SampledAt: now, Problem: "failed"}
	firstRead := proto.UsageAccount{Provider: "deepseek", Name: "DeepSeek 3", Ref: "balance:deepseek-3", Local: true, SampledAt: now, Problem: "unreachable"}
	inv := proto.GatewayAccounts{Accounts: []proto.GatewayAccount{
		gwAccount("deepseek", "exhausted", false, nil, false, gwWindow("five_hour", fp(1), now.Add(time.Hour))),
	}}
	got := buildCapacitySnapshot(inv, []proto.UsageAccount{zero, failedKey, firstRead}, now)
	if len(got.Providers) != 1 {
		t.Fatalf("providers: %+v", got.Providers)
	}
	p := got.Providers[0]
	if p.Provider != "deepseek" || p.Accounts != 1 || p.Available != 0 || !p.Saturated() {
		t.Fatalf("balance rows must not count as capacity: %+v", p)
	}
	// Without a gateway inventory they add no provider at all.
	if bare := buildCapacitySnapshot(proto.GatewayAccounts{}, []proto.UsageAccount{zero, failedKey, firstRead}, now); len(bare.Providers) != 0 {
		t.Fatalf("a balance-only provider is not scheduler capacity: %+v", bare.Providers)
	}
}

// A disabled gateway account is switched off on purpose and never becomes schedulable on its own, so neither its
// cached summary windows nor any cooldown timestamp may affect ProviderCapacity.EarliestRecovery (#29033).
func TestBuildCapacityDisabledAccountsDoNotContributeRecovery(t *testing.T) {
	now := time.Now().UTC()
	disabledCool := now.Add(5 * time.Minute)
	disabledReset := now.Add(10 * time.Minute)
	exhaustedReset := now.Add(4 * time.Hour)

	inv := proto.GatewayAccounts{Accounts: []proto.GatewayAccount{
		gwAccount("codex", "exhausted", false, nil, false, gwWindow("five_hour", fp(1), exhaustedReset)),
		gwAccount("codex", "disabled", false, nil, true, gwWindow("five_hour", fp(0.5), disabledReset)),
		gwAccount("codex", " Disabled ", true, tp(disabledCool), false, gwWindow("five_hour", fp(0.2), disabledReset)),
		gwAccount("claude", "disabled", false, tp(disabledCool), false, gwWindow("five_hour", fp(1), disabledReset)),
		gwAccount("claude", "DISABLED", true, nil, false, gwWindow("five_hour", fp(0.8), disabledReset)),
	}}
	got := buildCapacitySnapshot(inv, nil, now)
	byID := map[string]proto.ProviderCapacity{}
	for _, p := range got.Providers {
		byID[p.Provider] = p
	}

	codex := byID["codex"]
	if codex.Accounts != 3 || codex.Available != 0 || !codex.Saturated() {
		t.Fatalf("codex: %+v", codex)
	}
	if codex.EarliestRecovery == nil || !codex.EarliestRecovery.Equal(exhaustedReset) {
		t.Fatalf("codex EarliestRecovery = %v, want exhausted reset %s (disabled accounts must not leak recovery)", codex.EarliestRecovery, exhaustedReset)
	}

	claude := byID["claude"]
	if claude.Accounts != 2 || claude.Available != 0 || !claude.Saturated() {
		t.Fatalf("claude: %+v", claude)
	}
	if claude.EarliestRecovery != nil {
		t.Fatalf("disabled-only provider EarliestRecovery = %v, want nil", claude.EarliestRecovery)
	}
}

func TestBuildCapacityTreatsExhaustedWindowWithCreditsAsAvailable(t *testing.T) {
	now := time.Now().UTC()
	weekReset := now.Add(48 * time.Hour)

	withCredits := localAccount("codex", "Codex Pro", false, uw("7d", 10080, 100, weekReset))
	withCredits.CreditsAvailable = true
	got := buildCapacitySnapshot(proto.GatewayAccounts{}, []proto.UsageAccount{withCredits}, now)
	p, ok := got.Provider("codex")
	if !ok || p.Accounts != 1 || p.Available != 1 || p.Saturated() || p.EarliestRecovery != nil {
		t.Fatalf("account with available credits should not be saturated: %+v", p)
	}

	withoutCredits := localAccount("codex", "Codex Pro", false, uw("7d", 10080, 100, weekReset))
	gotBlocked := buildCapacitySnapshot(proto.GatewayAccounts{}, []proto.UsageAccount{withoutCredits}, now)
	p2, ok := gotBlocked.Provider("codex")
	if !ok || p2.Accounts != 1 || p2.Available != 0 || !p2.Saturated() || p2.EarliestRecovery == nil || !p2.EarliestRecovery.Equal(weekReset) {
		t.Fatalf("account without credits must remain saturated until reset: %+v", p2)
	}
}
