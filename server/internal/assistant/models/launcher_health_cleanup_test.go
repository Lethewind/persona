package models

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type healthCleanupHostStub struct{ Host }

// PhysicalDeviceLayer is absent from this lightweight test host.
func (healthCleanupHostStub) PhysicalDeviceLayer() DeviceLayer { return nil }

type healthCleanupHost struct {
	healthCleanupHostStub
	*platformtest.FakeBase
	mux        *http.ServeMux
	standalone bool
	inMemo     bool
}

func newHealthCleanupHost(t *testing.T) *healthCleanupHost {
	t.Helper()
	return &healthCleanupHost{
		FakeBase: platformtest.NewBase(t),
		mux:      http.NewServeMux(),
	}
}

func (h *healthCleanupHost) Handle(pattern string, fn http.HandlerFunc) {
	h.mux.HandleFunc(pattern, fn)
}
func (h *healthCleanupHost) HistoryTimeout() time.Duration                                { return 5 * time.Second }
func (h *healthCleanupHost) Standalone() bool                                             { return h.standalone }
func (h *healthCleanupHost) InRequestDeviceMemo(context.Context) bool                     { return h.inMemo }
func (h *healthCleanupHost) WithoutRequestDeviceMemo(ctx context.Context) context.Context { return ctx }
func (h *healthCleanupHost) LauncherNow(context.Context) string                           { return "" }
func (h *healthCleanupHost) Canonical(machine string) string                              { return machine }
func (h *healthCleanupHost) SameMachine(a, b string) bool                                 { return a == b }
func (h *healthCleanupHost) DeviceLayer() DeviceLayer                                     { return nil }
func (h *healthCleanupHost) PhysicalDeviceLayer() DeviceLayer                             { return nil }
func (h *healthCleanupHost) NodeSessionsWhere(string, func(*proto.Session) bool) ([]proto.Session, int) {
	return nil, 0
}

func (h *healthCleanupHost) setInventory(devices []assistantwire.Device, complete bool, others ...string) {
	h.SetDevices(devices...)
	h.HandleCalls(func(_ context.Context, target, method string, _ any) (any, error) {
		if target == assistantwire.DeviceAll && method == assistantwire.DeviceDevicesList {
			return map[string]any{
				"devices":  devices,
				"complete": complete,
				"others":   others,
			}, nil
		}
		return nil, assistantwire.ErrNoDevice
	})
}

func getHealthRecordsHTTP(t *testing.T, mux *http.ServeMux, path string) []LauncherHealth {
	t.Helper()
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", path, w.Code, w.Body.String())
	}
	var resp executionHealthResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	return resp.Records
}

func TestAuthenticationRequiredNormalizesNativeAgyAndKeepsManagedAuthFailing(t *testing.T) {
	h := newHealthCleanupHost(t)
	h.standalone = true
	c := New(h)
	ctx := t.Context()

	if err := h.MemStore().PutSetting(ctx, LaunchersManagedKey, []StoredLauncher{{
		ManagedLauncher: proto.ManagedLauncher{Name: "gw", BaseURL: "https://gw.example", Model: "claude-opus-5-5"},
		Share:           "all",
	}}); err != nil {
		t.Fatal(err)
	}

	for _, msg := range []string{
		"Authentication required",
		"authentication required",
		"agy: Authentication required. Please visit the URL to log in:",
		"authentication_required",
		"⚠ Verification Required",
	} {
		rec := c.RecordHealth(ctx, "worker", "agy", HealthResult{
			Agent:  "agy",
			Err:    msg,
			Source: HealthSourceCheck,
		})
		if rec.Channel != "native:agy" || rec.ChannelKind != proto.ChannelNative {
			t.Fatalf("%q: channel=%q kind=%q, want native:agy native", msg, rec.Channel, rec.ChannelKind)
		}
		if rec.State != HealthNotLoggedIn || rec.Kind != ErrKindNotLoggedIn || rec.Fails != 0 || rec.Repairs != 0 || rec.BlockedReason != "" {
			t.Fatalf("%q: want neutral not_logged_in, got %+v", msg, rec)
		}
		// Words alone: listed and dispatched until a sign-in check confirms them (#24277).
		if rec.Failing() || rec.RepairNow() || rec.UnusableForDispatch() || !rec.SignedOutAt.IsZero() {
			t.Fatalf("%q: failing=%v repairNow=%v unusable=%v", msg, rec.Failing(), rec.RepairNow(), rec.UnusableForDispatch())
		}
	}

	// Managed channels receiving "Authentication required" remain red auth failures.
	gw := c.RecordHealth(ctx, "worker", "gw", HealthResult{
		Agent:  "claude",
		Err:    "Authentication required",
		Source: HealthSourceCheck,
	})
	if gw.Channel != "gw" || gw.ChannelKind != proto.ChannelManaged {
		t.Fatalf("gw: channel=%q kind=%q, want gw managed", gw.Channel, gw.ChannelKind)
	}
	if gw.State != HealthFailing || gw.Kind != ErrKindAuth || gw.Fails != 1 || !gw.Failing() {
		t.Fatalf("gw: want failing(auth), got %+v", gw)
	}
}

func TestHealthLoadLockedNormalizesLegacyAuthenticationRequiredRecords(t *testing.T) {
	h := newHealthCleanupHost(t)
	h.standalone = true
	ctx := t.Context()
	now := time.Now().UTC()

	seed := HealthStore{
		Records: []LauncherHealth{
			{
				Machine:   "box-1",
				Launcher:  "agy",
				Channel:   "native:agy",
				Agent:     "agy",
				State:     HealthFailing,
				Kind:      ErrKindOther,
				Error:     "Authentication required",
				CheckedAt: now,
				Source:    HealthSourceCheck,
				Fails:     3,
			},
			{
				Machine:       "box-2",
				Launcher:      "agy",
				Agent:         "agy",
				State:         HealthBlocked,
				Kind:          ErrKindOther,
				Error:         "\x1b[31magy: Authentication required. Please visit the URL to log in:\x1b[0m",
				CheckedAt:     now,
				Source:        HealthSourceCheck,
				Fails:         2,
				Repairs:       1,
				BlockedReason: "no repair agent",
			},
			{
				Machine:       "box-1",
				Launcher:      "claude",
				Channel:       "native:claude",
				ChannelKind:   proto.ChannelNative,
				Agent:         "claude",
				State:         HealthBlocked,
				Kind:          ErrKindNotInTerminal,
				Error:         "bash: claude: command not found",
				CheckedAt:     now,
				Source:        HealthSourceStart,
				Fails:         1,
				BlockedReason: terminalBlockedReason,
			},
			{
				Machine:     "box-1",
				Launcher:    "gw",
				Channel:     "gw",
				ChannelKind: proto.ChannelManaged,
				Agent:       "claude",
				State:       HealthFailing,
				Kind:        ErrKindOther,
				Error:       "Authentication required",
				CheckedAt:   now,
				Source:      HealthSourceCheck,
				Fails:       2,
			},
		},
	}
	if err := h.MemStore().PutSetting(ctx, LaunchersHealthKey, seed); err != nil {
		t.Fatal(err)
	}
	putsBefore := h.MemStore().Puts()

	c1 := New(h)
	for _, machine := range []string{"box-1", "box-2"} {
		r, ok := c1.LauncherHealth(ctx, machine, "agy")
		if !ok || r.State != HealthNotLoggedIn || r.Kind != ErrKindNotLoggedIn || r.Fails != 0 || r.Repairs != 0 || r.BlockedReason != "" {
			t.Fatalf("first load %s/agy = %+v (ok=%v), want neutral not_logged_in", machine, r, ok)
		}
		if r.Channel != "native:agy" || r.ChannelKind != proto.ChannelNative {
			t.Fatalf("first load %s/agy: channel=%q kind=%q", machine, r.Channel, r.ChannelKind)
		}
	}
	if claude, ok := c1.LauncherHealth(ctx, "box-1", "claude"); !ok || claude.State != HealthBlocked || claude.Kind != ErrKindNotInTerminal {
		t.Fatalf("not_in_terminal must not be normalized to not_logged_in: %+v (ok=%v)", claude, ok)
	}
	if gw, ok := c1.LauncherHealth(ctx, "box-1", "gw"); !ok || gw.State != HealthFailing || gw.Kind != ErrKindOther {
		t.Fatalf("managed channel must not be normalized to not_logged_in: %+v (ok=%v)", gw, ok)
	}
	putsAfterFirst := h.MemStore().Puts()
	if putsAfterFirst <= putsBefore {
		t.Fatalf("expected startup normalization to persist migrated health store (puts %d -> %d)", putsBefore, putsAfterFirst)
	}

	// Second load from persisted store must be idempotent without extra writes.
	c2 := New(h)
	for _, machine := range []string{"box-1", "box-2"} {
		r, ok := c2.LauncherHealth(ctx, machine, "agy")
		if !ok || r.State != HealthNotLoggedIn || r.Kind != ErrKindNotLoggedIn || r.Fails != 0 {
			t.Fatalf("second load %s/agy = %+v (ok=%v)", machine, r, ok)
		}
	}
	if got := h.MemStore().Puts(); got != putsAfterFirst {
		t.Fatalf("second load wrote store again (%d -> %d)", putsAfterFirst, got)
	}
}

func TestHealthRecordsPrunesRemovedMachinesAndKeepsPairedOffline(t *testing.T) {
	h := newHealthCleanupHost(t)
	ctx := t.Context()
	now := time.Now().UTC()

	seed := HealthStore{
		Records: []LauncherHealth{
			{Machine: "online-mac", Launcher: "claude", Channel: "native:claude", ChannelKind: proto.ChannelNative, State: HealthOK, CheckedAt: now, Source: HealthSourceCheck},
			{Machine: "offline-win", Launcher: "codex", Channel: "native:codex", ChannelKind: proto.ChannelNative, State: HealthNotLoggedIn, Kind: ErrKindNotLoggedIn, CheckedAt: now.Add(-24 * time.Hour), Source: HealthSourceCheck},
			{Machine: "pending-box", Launcher: "claude", Channel: "native:claude", ChannelKind: proto.ChannelNative, State: HealthOK, CheckedAt: now, Source: HealthSourceCheck},
			{Machine: "removed-runner", Launcher: "claude", Channel: "native:claude", ChannelKind: proto.ChannelNative, State: HealthFailing, Kind: ErrKindOther, Error: "broken", CheckedAt: now, Source: HealthSourceCheck, Fails: 2},
		},
		Repairs: []machineRepair{
			{Machine: "removed-runner", Launchers: []string{"claude"}, StartedAt: now},
			{Machine: "offline-win", Launchers: []string{"codex"}, StartedAt: now},
		},
		QuotaLimits: []AccountQuotaLimit{
			{AccountQuotaKey: AccountQuotaKey{Machine: "removed-runner", Scope: "s1"}, Reset: now.Add(time.Hour)},
			{AccountQuotaKey: AccountQuotaKey{Machine: "offline-win", Scope: "s2"}, Reset: now.Add(time.Hour)},
		},
		Counted: []countedStart{
			{Machine: "removed-runner", Session: "sess-1", At: now},
			{Machine: "offline-win", Session: "sess-2", At: now},
		},
	}
	if err := h.MemStore().PutSetting(ctx, LaunchersHealthKey, seed); err != nil {
		t.Fatal(err)
	}

	c := New(h)
	c.discoveredAllowAll = true
	c.LauncherHealthRoutes()

	// Incomplete inventory must fail-safe: nothing pruned or hidden.
	h.setInventory([]assistantwire.Device{{ID: "online-mac", Online: true, Reachable: true}}, false)
	if recs := getHealthRecordsHTTP(t, h.mux, "/api/v1/execution/health"); len(recs) != 4 {
		t.Fatalf("incomplete inventory pruned records: got %d (%+v), want 4", len(recs), recs)
	}

	// Complete inventory with online-mac (online), offline-win (paired offline), pending-box (others):
	// removed-runner is pruned from store and omitted; offline-win stays; pending-box stays in store but omitted from API.
	h.setInventory([]assistantwire.Device{
		{ID: "online-mac", Name: "Mac", Online: true, Reachable: true},
		{ID: "offline-win", Name: "Win", Online: false, Reachable: false},
	}, true, "pending-box")

	for _, endpoint := range []string{"/api/v1/execution/health", "/api/v1/launchers/health"} {
		recs := getHealthRecordsHTTP(t, h.mux, endpoint)
		if len(recs) != 2 {
			t.Fatalf("%s: got %d records (%+v), want 2", endpoint, len(recs), recs)
		}
		gotMachines := map[string]bool{}
		for _, r := range recs {
			gotMachines[r.Machine] = true
		}
		if !gotMachines["online-mac"] || !gotMachines["offline-win"] || gotMachines["removed-runner"] || gotMachines["pending-box"] {
			t.Fatalf("%s: unexpected machines %+v", endpoint, gotMachines)
		}
	}

	var saved HealthStore
	if ok, err := h.MemStore().Setting(ctx, LaunchersHealthKey, &saved); !ok || err != nil {
		t.Fatalf("read saved health store: ok=%v err=%v", ok, err)
	}
	for _, r := range saved.Records {
		if r.Machine == "removed-runner" {
			t.Fatalf("removed-runner record was not pruned from persisted store: %+v", saved.Records)
		}
	}
	foundPending := false
	for _, r := range saved.Records {
		if r.Machine == "pending-box" {
			foundPending = true
		}
	}
	if !foundPending {
		t.Fatalf("others machine pending-box should not be deleted from persisted store: %+v", saved.Records)
	}
	if len(saved.Repairs) != 1 || saved.Repairs[0].Machine != "offline-win" {
		t.Fatalf("repairs after prune = %+v, want only offline-win", saved.Repairs)
	}
	if len(saved.QuotaLimits) != 1 || saved.QuotaLimits[0].Machine != "offline-win" {
		t.Fatalf("quota limits after prune = %+v, want only offline-win", saved.QuotaLimits)
	}
	if len(saved.Counted) != 1 || saved.Counted[0].Machine != "offline-win" {
		t.Fatalf("counted starts after prune = %+v, want only offline-win", saved.Counted)
	}

	// HealthRound also prunes newly removed machines in the background.
	h.setInventory([]assistantwire.Device{
		{ID: "online-mac", Name: "Mac", Online: true, Reachable: true},
	}, true, "pending-box")
	c.HealthRound(ctx, true)
	var afterRound HealthStore
	if ok, err := h.MemStore().Setting(ctx, LaunchersHealthKey, &afterRound); !ok || err != nil {
		t.Fatalf("read store after HealthRound: ok=%v err=%v", ok, err)
	}
	for _, r := range afterRound.Records {
		if r.Machine == "offline-win" {
			t.Fatalf("HealthRound did not prune removed machine offline-win: %+v", afterRound.Records)
		}
	}
}

func TestHealthRecordsFiltersStaleFailuresButKeepsValidLimitsAndNeutralStates(t *testing.T) {
	h := newHealthCleanupHost(t)
	ctx := t.Context()
	now := time.Now().UTC()
	staleAt := now.Add(-HealthStale - 30*time.Minute)
	freshAt := now.Add(-15 * time.Minute)
	futureReset := now.Add(24 * time.Hour)
	pastReset := now.Add(-30 * time.Minute)

	seed := HealthStore{
		Records: []LauncherHealth{
			// Active recent managed failure -> kept.
			{Machine: "box", Launcher: "gw-fresh", Channel: "gw-fresh", ChannelKind: proto.ChannelManaged, State: HealthFailing, Kind: ErrKindAuth, Error: "401 invalid key", CheckedAt: freshAt, Source: HealthSourceCheck, Fails: 1},
			// Stale failing/blocked/repairing beyond HealthStale -> omitted from read views.
			{Machine: "box", Launcher: "shell-stale", Channel: "shell:shell-stale", ChannelKind: proto.ChannelExternalShell, State: HealthFailing, Kind: ErrKindTimeout, Error: "timed out", CheckedAt: staleAt, Source: HealthSourceCheck, Fails: 1},
			{Machine: "box", Launcher: "claude", Channel: "native:claude", ChannelKind: proto.ChannelNative, State: HealthBlocked, Kind: ErrKindNotInTerminal, Error: "bash: claude: command not found", CheckedAt: now.Add(-48 * time.Hour), Source: HealthSourceStart, Fails: 1},
			{Machine: "box", Launcher: "gw-repair", Channel: "gw-repair", ChannelKind: proto.ChannelManaged, State: HealthRepairing, Kind: ErrKindModelRoute, Error: "bad route", CheckedAt: staleAt, Source: HealthSourceCheck, Fails: 2},
			// Old ok & not_logged_in -> kept.
			{Machine: "box", Launcher: "codex", Channel: "native:codex", ChannelKind: proto.ChannelNative, State: HealthOK, CheckedAt: now.Add(-72 * time.Hour), Source: HealthSourceCheck},
			{Machine: "box", Launcher: "pi", Channel: "native:pi", ChannelKind: proto.ChannelNative, State: HealthNotLoggedIn, Kind: ErrKindNotLoggedIn, CheckedAt: now.Add(-72 * time.Hour), Source: HealthSourceCheck},
			// Active usage limit with future ResetsAt even though CheckedAt > HealthStale -> kept.
			{Machine: "box", Launcher: "limit-active", Channel: "shell:limit-active", ChannelKind: proto.ChannelExternalShell, State: HealthFailing, Kind: ErrKindUsageLimit, Error: "usage limit reached", CheckedAt: staleAt, ResetsAt: &futureReset, Source: HealthSourceSession, Fails: 1},
			// Active usage limit held by a per-family future reset -> kept.
			{Machine: "box", Launcher: "limit-family", Channel: "shell:limit-family", ChannelKind: proto.ChannelExternalShell, State: HealthFailing, Kind: ErrKindUsageLimit, Error: "opus limit", CheckedAt: staleAt, LimitModels: []string{"opus", "sonnet"}, LimitResets: map[string]time.Time{"opus": futureReset}, Source: HealthSourceSession, Fails: 1},
			// Expired usage limit whose ResetsAt passed -> omitted from read views, kept in store for recovery probe.
			{Machine: "box", Launcher: "limit-expired", Channel: "shell:limit-expired", ChannelKind: proto.ChannelExternalShell, State: HealthFailing, Kind: ErrKindUsageLimit, Error: "usage limit reached", CheckedAt: staleAt, ResetsAt: &pastReset, Source: HealthSourceSession, Fails: 1},
			// Active AGY quota limit even though CheckedAt > HealthStale -> kept.
			{Machine: "box", Launcher: "agy", Channel: "native:agy", ChannelKind: proto.ChannelNative, Agent: "agy", State: HealthFailing, Kind: ErrKindUsageLimit, Error: "RESOURCE_EXHAUSTED", CheckedAt: staleAt, LimitModels: []string{"model:gemini-pro"}, Source: HealthSourceSession, Fails: 1},
			// Multi-protocol managed channel with one fresh ok endpoint and one stale failing endpoint -> projects as ok.
			{
				Machine: "box", Launcher: "relay-mp-codex", Channel: "relay-mp", ChannelKind: proto.ChannelManaged, State: HealthFailing, Kind: ErrKindTimeout, Error: "timed out", CheckedAt: freshAt, Source: HealthSourceCheck,
				Endpoints: []assistantwire.EndpointHealth{
					{Protocol: proto.ProtocolAnthropicMessages, Runtime: "claude", Launcher: "relay-mp", State: assistantwire.LauncherHealthOK, CheckedAt: freshAt},
					{Protocol: proto.ProtocolOpenAIResponses, Runtime: "codex", Launcher: "relay-mp-codex", State: assistantwire.LauncherHealthFailing, Kind: assistantwire.LauncherErrorTimeout, Error: "timed out", CheckedAt: staleAt},
				},
			},
		},
	}
	if err := h.MemStore().PutSetting(ctx, LaunchersHealthKey, seed); err != nil {
		t.Fatal(err)
	}
	h.setInventory([]assistantwire.Device{{ID: "box", Name: "Box", Online: true, Reachable: true}}, true)

	c := New(h)
	c.discoveredAllowAll = true
	c.LauncherHealthRoutes()

	recs := getHealthRecordsHTTP(t, h.mux, "/api/v1/execution/health")
	byChannel := map[string]LauncherHealth{}
	for _, r := range recs {
		byChannel[r.Channel] = r
	}

	for _, want := range []string{"gw-fresh", "native:codex", "native:pi", "shell:limit-active", "shell:limit-family", "native:agy", "relay-mp"} {
		if _, ok := byChannel[want]; !ok {
			t.Errorf("expected channel %q in /api/v1/execution/health, got %+v", want, recs)
		}
	}
	for _, drop := range []string{"shell:shell-stale", "native:claude", "gw-repair", "shell:limit-expired"} {
		if r, ok := byChannel[drop]; ok {
			t.Errorf("stale channel %q should be omitted, got %+v", drop, r)
		}
	}
	if mp := byChannel["relay-mp"]; mp.State != HealthOK || len(mp.Endpoints) != 1 || mp.Endpoints[0].Protocol != proto.ProtocolAnthropicMessages {
		t.Fatalf("multi-protocol channel with stale failing endpoint = %+v, want ok with only fresh endpoint", mp)
	}
	// Expired usage limit stays in internal book so recovery probes can confirm recovery.
	if _, ok := c.LauncherHealth(ctx, "box", "limit-expired"); !ok {
		t.Fatal("expired usage limit was unexpectedly deleted from internal health book")
	}
}

func TestHealthRecordsFiltersUnexposedNativeChannelResidualsOnOnlineMachines(t *testing.T) {
	h := newHealthCleanupHost(t)
	ctx := t.Context()
	now := time.Now().UTC()

	// Seed launcher snapshots: win-node has only codex+agy (no claude); linux-node has claude via ClaudeVersion;
	// offline-node is offline with blank ClaudeVersion (hub restarted before reconnect).
	if err := h.MemStore().PutSetting(ctx, LaunchersZshrcKey, map[string][]proto.Launcher{
		"win-node":     {{Name: "codex", Source: "zshrc", Agent: "codex"}, {Name: "agy", Source: "antigravity", Agent: "agy"}},
		"linux-node":   {{Name: "codex", Source: "zshrc", Agent: "codex"}},
		"offline-node": {{Name: "codex", Source: "zshrc", Agent: "codex"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.MemStore().PutSetting(ctx, launchersMetaKey, map[string]launcherMeta{
		"win-node":     {SyncedAt: now.Add(-time.Minute)},
		"linux-node":   {SyncedAt: now.Add(-time.Minute)},
		"offline-node": {SyncedAt: now.Add(-time.Minute)},
	}); err != nil {
		t.Fatal(err)
	}

	seed := HealthStore{
		Records: []LauncherHealth{
			// Windows node does NOT have claude installed, yet carries a fresh not_in_terminal residual -> filtered out!
			{Machine: "win-node", Launcher: "claude", Channel: "native:claude", ChannelKind: proto.ChannelNative, State: HealthBlocked, Kind: ErrKindNotInTerminal, Error: "bash: claude: command not found", CheckedAt: now.Add(-5 * time.Minute), Source: HealthSourceStart, Fails: 1},
			// Windows node DOES expose codex and agy -> kept.
			{Machine: "win-node", Launcher: "codex", Channel: "native:codex", ChannelKind: proto.ChannelNative, State: HealthNotLoggedIn, Kind: ErrKindNotLoggedIn, CheckedAt: now.Add(-5 * time.Minute), Source: HealthSourceCheck},
			{Machine: "win-node", Launcher: "agy", Channel: "native:agy", ChannelKind: proto.ChannelNative, State: HealthOK, CheckedAt: now.Add(-5 * time.Minute), Source: HealthSourceCheck},
			// Online Linux node reports ClaudeVersion -> genuine not_in_terminal is kept!
			{Machine: "linux-node", Launcher: "claude", Channel: "native:claude", ChannelKind: proto.ChannelNative, State: HealthBlocked, Kind: ErrKindNotInTerminal, Error: "bash: claude: command not found", CheckedAt: now.Add(-5 * time.Minute), Source: HealthSourceStart, Fails: 1},
			// Offline node has blank ClaudeVersion -> must NOT be dropped!
			{Machine: "offline-node", Launcher: "claude", Channel: "native:claude", ChannelKind: proto.ChannelNative, State: HealthNotLoggedIn, Kind: ErrKindNotLoggedIn, CheckedAt: now.Add(-5 * time.Minute), Source: HealthSourceCheck},
		},
	}
	if err := h.MemStore().PutSetting(ctx, LaunchersHealthKey, seed); err != nil {
		t.Fatal(err)
	}

	h.setInventory([]assistantwire.Device{
		{ID: "win-node", Name: "Windows", Online: true, Reachable: true, ClaudeVersion: ""},
		{ID: "linux-node", Name: "Linux", Online: true, Reachable: true, ClaudeVersion: "2.1.50"},
		{ID: "offline-node", Name: "Offline", Online: false, Reachable: false, ClaudeVersion: ""},
	}, true)

	c := New(h)
	c.discoveredAllowAll = true
	recs := c.HealthRecords(ctx, "", "")
	got := map[string]bool{}
	for _, r := range recs {
		got[r.Machine+"/"+r.Channel] = true
	}
	if got["win-node/native:claude"] {
		t.Fatalf("expected unexposed win-node/native:claude residual to be filtered out, got %+v", got)
	}
	for _, want := range []string{"win-node/native:codex", "win-node/native:agy", "linux-node/native:claude", "offline-node/native:claude"} {
		if !got[want] {
			t.Errorf("expected %s to stay visible, got %+v", want, got)
		}
	}
}

func TestMultiProtocolRecordHealthEmptyEndpointsAndUsageLimitIsolation(t *testing.T) {
	setup := func(t *testing.T, seed *HealthStore) *Component {
		t.Helper()
		h := newHealthCleanupHost(t)
		h.standalone = true
		ctx := t.Context()
		if err := h.MemStore().PutSetting(ctx, LaunchersManagedKey, []StoredLauncher{
			{
				ManagedLauncher: proto.ManagedLauncher{
					Name:    "relay-claude",
					Agent:   "claude",
					Channel: "relay-mp",
					BaseURL: "https://gw.example",
				},
				Share: "all",
			},
			{
				ManagedLauncher: proto.ManagedLauncher{
					Name:    "relay-codex",
					Agent:   "codex",
					Channel: "relay-mp",
					BaseURL: "https://gw.example/v1",
				},
				Share: "all",
			},
		}); err != nil {
			t.Fatal(err)
		}
		if seed != nil {
			if err := h.MemStore().PutSetting(ctx, LaunchersHealthKey, *seed); err != nil {
				t.Fatal(err)
			}
		}
		return New(h)
	}

	t.Run("empty Endpoints legacy record accepts matching Observed probe and rejects stale Observed", func(t *testing.T) {
		ctx := t.Context()
		now := time.Now().UTC().Truncate(time.Second)
		c := setup(t, &HealthStore{
			Records: []LauncherHealth{{
				Machine:     "box",
				Launcher:    "relay-claude",
				Channel:     "relay-mp",
				ChannelKind: proto.ChannelManaged,
				Agent:       "claude",
				State:       HealthFailing,
				Kind:        ErrKindTimeout,
				Error:       "timeout",
				CheckedAt:   now.Add(-5 * time.Minute),
				Source:      HealthSourceCheck,
			}},
		})

		observed, ok := c.LauncherHealth(ctx, "box", "relay-claude")
		if !ok || observed.State != HealthFailing {
			t.Fatalf("seeded LauncherHealth = (%+v, %v), want failing", observed, ok)
		}

		// A genuinely stale Observed (mismatched CheckedAt) must still be rejected.
		staleObs := observed
		staleObs.CheckedAt = observed.CheckedAt.Add(-time.Minute)
		rejected := c.RecordHealth(ctx, "box", "relay-claude", HealthResult{
			Ok:       true,
			Agent:    "claude",
			Source:   HealthSourceCheck,
			Observed: &staleObs,
		})
		if rejected.State != HealthFailing {
			t.Fatalf("stale Observed should be rejected, got %+v", rejected)
		}

		// A matching Observed from LauncherHealth must be accepted and populate Endpoints.
		got := c.RecordHealth(ctx, "box", "relay-claude", HealthResult{
			Ok:       true,
			Agent:    "claude",
			Source:   HealthSourceCheck,
			Observed: &observed,
		})
		if got.State != HealthOK || len(got.Endpoints) != 1 || got.Endpoints[0].State != assistantwire.LauncherHealthOK {
			t.Fatalf("RecordHealth with matching Observed = %+v, want HealthOK with 1 ok endpoint", got)
		}
		after, ok := c.LauncherHealth(ctx, "box", "relay-claude")
		if !ok || after.State != HealthOK {
			t.Fatalf("LauncherHealth after recovery = (%+v, %v), want ok", after, ok)
		}
	})

	t.Run("sibling OK preserves active generic usage-limit ResetsAt on limited endpoint", func(t *testing.T) {
		ctx := t.Context()
		c := setup(t, nil)
		reset := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)

		c.RecordHealth(ctx, "box", "relay-claude", HealthResult{
			Agent:    "claude",
			Kind:     ErrKindUsageLimit,
			Err:      "usage limit reached",
			ResetsAt: &reset,
			Source:   HealthSourceSession,
		})
		c.RecordHealth(ctx, "box", "relay-codex", HealthResult{
			Ok:     true,
			Agent:  "codex",
			Model:  "gpt-5.4",
			Source: HealthSourceCheck,
		})

		codexView, ok := c.LauncherHealth(ctx, "box", "relay-codex")
		if !ok || codexView.State != HealthOK || codexView.ResetsAt != nil {
			t.Fatalf("relay-codex view = (%+v, %v), want ok with nil ResetsAt", codexView, ok)
		}
		claudeView, ok := c.LauncherHealth(ctx, "box", "relay-claude")
		if !ok || claudeView.State != HealthFailing || claudeView.Kind != ErrKindUsageLimit {
			t.Fatalf("relay-claude view = (%+v, %v), want failing(usage_limit)", claudeView, ok)
		}
		if claudeView.ResetsAt == nil || !claudeView.ResetsAt.Equal(reset) {
			t.Fatalf("relay-claude ResetsAt = %v, want %v", claudeView.ResetsAt, reset)
		}
	})

	t.Run("sibling non-usage-limit failure is recorded while another endpoint is usage-limited", func(t *testing.T) {
		ctx := t.Context()
		c := setup(t, nil)
		reset := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)

		c.RecordHealth(ctx, "box", "relay-claude", HealthResult{
			Agent:    "claude",
			Kind:     ErrKindUsageLimit,
			Err:      "usage limit reached",
			ResetsAt: &reset,
			Source:   HealthSourceSession,
		})
		c.RecordHealth(ctx, "box", "relay-codex", HealthResult{
			Agent:  "codex",
			Kind:   ErrKindAuth,
			Err:    "401 invalid api key",
			Source: HealthSourceCheck,
		})

		codexView, ok := c.LauncherHealth(ctx, "box", "relay-codex")
		if !ok || codexView.State != HealthFailing || codexView.Kind != ErrKindAuth {
			t.Fatalf("relay-codex view = (%+v, %v), want failing(auth)", codexView, ok)
		}
		claudeView, ok := c.LauncherHealth(ctx, "box", "relay-claude")
		if !ok || claudeView.State != HealthFailing || claudeView.Kind != ErrKindUsageLimit || claudeView.ResetsAt == nil || !claudeView.ResetsAt.Equal(reset) {
			t.Fatalf("relay-claude view = (%+v, %v), want failing(usage_limit) with reset %v", claudeView, ok, reset)
		}
	})

	t.Run("sibling recovery is recorded while another endpoint has model-scoped usage limit", func(t *testing.T) {
		ctx := t.Context()
		c := setup(t, nil)
		reset := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)

		c.RecordHealth(ctx, "box", "relay-claude", HealthResult{
			Agent:    "claude",
			Kind:     ErrKindUsageLimit,
			Err:      "Opus limit reached",
			ResetsAt: &reset,
			Source:   HealthSourceSession,
		})
		c.RecordHealth(ctx, "box", "relay-codex", HealthResult{
			Agent:  "codex",
			Kind:   ErrKindTimeout,
			Err:    "request timed out",
			Source: HealthSourceCheck,
		})
		c.RecordHealth(ctx, "box", "relay-codex", HealthResult{
			Ok:     true,
			Agent:  "codex",
			Model:  "gpt-5.4",
			Source: HealthSourceCheck,
		})

		codexView, ok := c.LauncherHealth(ctx, "box", "relay-codex")
		if !ok || codexView.State != HealthOK {
			t.Fatalf("relay-codex view after recovery = (%+v, %v), want ok", codexView, ok)
		}
		claudeView, ok := c.LauncherHealth(ctx, "box", "relay-claude")
		if !ok || claudeView.State != HealthFailing || claudeView.Kind != ErrKindUsageLimit || len(claudeView.LimitFamilies()) != 1 || claudeView.LimitFamilies()[0] != "opus" {
			t.Fatalf("relay-claude view = (%+v, %v), want failing(usage_limit) with [opus]", claudeView, ok)
		}
	})

	t.Run("expired multi-protocol endpoint usage limit does not drop subsequent non-usage-limit failures", func(t *testing.T) {
		ctx := t.Context()
		now := time.Now().UTC().Truncate(time.Second)
		expired := now.Add(-time.Minute)
		c := setup(t, &HealthStore{
			Records: []LauncherHealth{{
				Machine:     "box",
				Launcher:    "relay-claude",
				Channel:     "relay-mp",
				ChannelKind: proto.ChannelManaged,
				Agent:       "claude",
				State:       HealthFailing,
				Kind:        ErrKindUsageLimit,
				Error:       "usage limit reached",
				ResetsAt:    &expired,
				CheckedAt:   now.Add(-5 * time.Minute),
				Source:      HealthSourceSession,
				Endpoints: []assistantwire.EndpointHealth{{
					Protocol:  proto.ProtocolAnthropicMessages,
					Runtime:   "claude",
					Launcher:  "relay-claude",
					State:     assistantwire.LauncherHealthFailing,
					Kind:      assistantwire.LauncherErrorKind(ErrKindUsageLimit),
					Error:     "usage limit reached",
					CheckedAt: now.Add(-5 * time.Minute),
				}},
			}},
		})

		c.RecordHealth(ctx, "box", "relay-claude", HealthResult{
			Agent:  "claude",
			Kind:   ErrKindAuth,
			Err:    "401 invalid api key",
			Source: HealthSourceCheck,
		})
		claudeView, ok := c.LauncherHealth(ctx, "box", "relay-claude")
		if !ok || claudeView.State != HealthFailing || claudeView.Kind != ErrKindAuth {
			t.Fatalf("relay-claude after expired limit + auth failure = (%+v, %v), want failing(auth)", claudeView, ok)
		}
	})

	seedExpiredClaudeLimit := func(t *testing.T, now time.Time) *Component {
		t.Helper()
		expired := now.Add(-time.Minute)
		return setup(t, &HealthStore{
			Records: []LauncherHealth{{
				Machine:     "box",
				Launcher:    "relay-claude",
				Channel:     "relay-mp",
				ChannelKind: proto.ChannelManaged,
				Agent:       "claude",
				State:       HealthFailing,
				Kind:        ErrKindUsageLimit,
				Error:       "usage limit reached",
				ResetsAt:    &expired,
				CheckedAt:   now.Add(-5 * time.Minute),
				Source:      HealthSourceSession,
				Endpoints: []assistantwire.EndpointHealth{{
					Protocol:  proto.ProtocolAnthropicMessages,
					Runtime:   "claude",
					Launcher:  "relay-claude",
					State:     assistantwire.LauncherHealthFailing,
					Kind:      assistantwire.LauncherErrorKind(ErrKindUsageLimit),
					Error:     "usage limit reached",
					CheckedAt: now.Add(-5 * time.Minute),
				}},
			}},
		})
	}

	t.Run("sibling OK prunes expired usage-limit endpoint instead of falling back to HealthStale", func(t *testing.T) {
		ctx := t.Context()
		now := time.Now().UTC().Truncate(time.Second)
		c := seedExpiredClaudeLimit(t, now)

		got := c.RecordHealth(ctx, "box", "relay-codex", HealthResult{
			Ok:     true,
			Agent:  "codex",
			Model:  "gpt-5.4",
			Source: HealthSourceCheck,
		})
		if got.State != HealthOK || len(got.Endpoints) != 1 || got.Endpoints[0].Protocol != proto.ProtocolOpenAIResponses {
			t.Fatalf("record after sibling OK = %+v, want ok with only openai_responses endpoint", got)
		}
		if claudeView, unusable := c.LauncherUnusable(ctx, "box", "relay-claude"); unusable {
			t.Fatalf("expired relay-claude became unusable after sibling OK: %+v", claudeView)
		}
		if codexView, ok := c.LauncherHealth(ctx, "box", "relay-codex"); !ok || codexView.State != HealthOK {
			t.Fatalf("relay-codex view = (%+v, %v), want ok", codexView, ok)
		}
	})

	t.Run("sibling non-usage-limit failure prunes expired usage-limit endpoint", func(t *testing.T) {
		ctx := t.Context()
		now := time.Now().UTC().Truncate(time.Second)
		c := seedExpiredClaudeLimit(t, now)

		got := c.RecordHealth(ctx, "box", "relay-codex", HealthResult{
			Agent:  "codex",
			Kind:   ErrKindAuth,
			Err:    "401 invalid api key",
			Source: HealthSourceCheck,
		})
		if got.State != HealthFailing || got.Kind != ErrKindAuth || len(got.Endpoints) != 1 || got.Endpoints[0].Protocol != proto.ProtocolOpenAIResponses {
			t.Fatalf("record after sibling auth failure = %+v, want failing(auth) with only openai_responses endpoint", got)
		}
		if claudeView, unusable := c.LauncherUnusable(ctx, "box", "relay-claude"); unusable {
			t.Fatalf("expired relay-claude became unusable after sibling auth failure: %+v", claudeView)
		}
		if _, unusable := c.LauncherUnusable(ctx, "box", "relay-codex"); !unusable {
			t.Fatal("relay-codex should be unusable after auth failure")
		}
	})

	t.Run("sibling new usage-limit failure does not resurrect expired usage-limit endpoint", func(t *testing.T) {
		ctx := t.Context()
		now := time.Now().UTC().Truncate(time.Second)
		futureReset := now.Add(2 * time.Hour)
		c := seedExpiredClaudeLimit(t, now)

		got := c.RecordHealth(ctx, "box", "relay-codex", HealthResult{
			Agent:    "codex",
			Kind:     ErrKindUsageLimit,
			Err:      "usage limit reached",
			ResetsAt: &futureReset,
			Source:   HealthSourceSession,
		})
		if len(got.Endpoints) != 1 || got.Endpoints[0].Protocol != proto.ProtocolOpenAIResponses {
			t.Fatalf("record endpoints after sibling usage limit = %+v, want only openai_responses endpoint", got.Endpoints)
		}
		if claudeView, unusable := c.LauncherUnusable(ctx, "box", "relay-claude"); unusable {
			t.Fatalf("expired relay-claude was resurrected by sibling usage limit: %+v", claudeView)
		}
		codexView, ok := c.LauncherHealth(ctx, "box", "relay-codex")
		if !ok || !codexView.Unusable() || codexView.ResetsAt == nil || !codexView.ResetsAt.Equal(futureReset) {
			t.Fatalf("relay-codex view = (%+v, %v), want unusable usage_limit resetting at %v", codexView, ok, futureReset)
		}
	})
}

func TestMultiProtocolHealthStateAndRepairIsolation(t *testing.T) {
	setup := func(t *testing.T) (*healthCleanupHost, *Component) {
		t.Helper()
		h := newHealthCleanupHost(t)
		h.standalone = true
		ctx := t.Context()
		if err := h.MemStore().PutSetting(ctx, LaunchersManagedKey, []StoredLauncher{
			{
				ManagedLauncher: proto.ManagedLauncher{
					Name:    "relay-claude",
					Agent:   "claude",
					Channel: "relay-mp",
					BaseURL: "https://gw.example",
				},
				Share: "all",
			},
			{
				ManagedLauncher: proto.ManagedLauncher{
					Name:    "relay-codex",
					Agent:   "codex",
					Channel: "relay-mp",
					BaseURL: "https://gw.example/v1",
				},
				Share: "all",
			},
		}); err != nil {
			t.Fatal(err)
		}
		return h, New(h)
	}

	t.Run("subsequent failure preserves blocked and repairing states and isolates BlockedReason", func(t *testing.T) {
		ctx := t.Context()
		_, c := setup(t)
		futureReset := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)

		c.RecordHealth(ctx, "box", "relay-claude", HealthResult{
			Agent:  "claude",
			Kind:   ErrKindAuth,
			Err:    "401 bad claude key",
			Source: HealthSourceCheck,
		})
		c.SetHealthState(ctx, "box", "relay-claude", HealthBlocked, "manual fix needed", nil)
		c.RecordHealth(ctx, "box", "relay-codex", HealthResult{
			Ok:     true,
			Agent:  "codex",
			Source: HealthSourceCheck,
		})

		// Another auth failure on blocked relay-claude must preserve HealthBlocked and BlockedReason.
		c.RecordHealth(ctx, "box", "relay-claude", HealthResult{
			Agent:  "claude",
			Kind:   ErrKindAuth,
			Err:    "401 still bad claude key",
			Source: HealthSourceCheck,
		})
		claudeView, ok := c.LauncherHealth(ctx, "box", "relay-claude")
		if !ok || claudeView.State != HealthBlocked || claudeView.BlockedReason != "manual fix needed" {
			t.Fatalf("relay-claude after repeat failure = (%+v, %v), want blocked with preserved BlockedReason", claudeView, ok)
		}

		// Repairing relay-codex must stay repairing on repeat failure and not inherit relay-claude's BlockedReason.
		c.RecordHealth(ctx, "box", "relay-codex", HealthResult{
			Agent:  "codex",
			Kind:   ErrKindAuth,
			Err:    "401 bad codex key",
			Source: HealthSourceCheck,
		})
		c.SetHealthState(ctx, "box", "relay-codex", HealthRepairing, "", nil)
		c.RecordHealth(ctx, "box", "relay-codex", HealthResult{
			Agent:  "codex",
			Kind:   ErrKindAuth,
			Err:    "401 still bad codex key",
			Source: HealthSourceCheck,
		})
		codexView, ok := c.LauncherHealth(ctx, "box", "relay-codex")
		if !ok || codexView.State != HealthRepairing || codexView.BlockedReason != "" {
			t.Fatalf("relay-codex after repeat failure while repairing = (%+v, %v), want repairing with empty BlockedReason", codexView, ok)
		}

		// A usage limit on sibling relay-codex must not clear relay-claude's BlockedReason.
		c.RecordHealth(ctx, "box", "relay-codex", HealthResult{
			Agent:    "codex",
			Kind:     ErrKindUsageLimit,
			Err:      "usage limit reached",
			ResetsAt: &futureReset,
			Source:   HealthSourceSession,
		})
		claudeView, ok = c.LauncherHealth(ctx, "box", "relay-claude")
		if !ok || claudeView.State != HealthBlocked || claudeView.BlockedReason != "manual fix needed" {
			t.Fatalf("relay-claude after sibling usage limit = (%+v, %v), want blocked with preserved BlockedReason", claudeView, ok)
		}

		// Once blocked relay-claude recovers while relay-codex is still failing, aggregate BlockedReason must clear.
		agg := c.RecordHealth(ctx, "box", "relay-claude", HealthResult{
			Ok:     true,
			Agent:  "claude",
			Source: HealthSourceCheck,
		})
		if agg.State != HealthFailing || agg.BlockedReason != "" {
			t.Fatalf("aggregate after blocked endpoint recovered = %+v, want failing with cleared BlockedReason", agg)
		}
	})

	t.Run("not_in_terminal on one endpoint does not drop sibling checks", func(t *testing.T) {
		ctx := t.Context()
		_, c := setup(t)

		c.RecordHealth(ctx, "box", "relay-claude", HealthResult{
			Agent:  "claude",
			Kind:   ErrKindNotInTerminal,
			Err:    "command not found in terminal",
			Source: HealthSourceStart,
		})

		// Non-start check for sibling relay-codex must be recorded.
		c.RecordHealth(ctx, "box", "relay-codex", HealthResult{
			Ok:     true,
			Agent:  "codex",
			Source: HealthSourceCheck,
		})
		codexView, ok := c.LauncherHealth(ctx, "box", "relay-codex")
		if !ok || codexView.State != HealthOK {
			t.Fatalf("relay-codex after sibling not_in_terminal = (%+v, %v), want ok", codexView, ok)
		}

		// Non-start check for relay-claude itself must still be ignored.
		c.RecordHealth(ctx, "box", "relay-claude", HealthResult{
			Ok:     true,
			Agent:  "claude",
			Source: HealthSourceCheck,
		})
		claudeView, ok := c.LauncherHealth(ctx, "box", "relay-claude")
		if !ok || claudeView.State != HealthBlocked || claudeView.Kind != ErrKindNotInTerminal {
			t.Fatalf("relay-claude after non-start check = (%+v, %v), want blocked(not_in_terminal)", claudeView, ok)
		}

		// A successful start for relay-claude clears it.
		c.RecordHealth(ctx, "box", "relay-claude", HealthResult{
			Ok:     true,
			Agent:  "claude",
			Source: HealthSourceStart,
		})
		claudeView, ok = c.LauncherHealth(ctx, "box", "relay-claude")
		if !ok || claudeView.State != HealthOK {
			t.Fatalf("relay-claude after successful start = (%+v, %v), want ok", claudeView, ok)
		}
	})

	t.Run("SetHealthState isolates endpoint guards and ignores absent endpoint", func(t *testing.T) {
		ctx := t.Context()
		_, c := setup(t)
		futureReset := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)

		// Only relay-claude exists on the channel: SetHealthState for absent relay-codex must be a no-op.
		c.RecordHealth(ctx, "box", "relay-claude", HealthResult{
			Agent:  "claude",
			Kind:   ErrKindAuth,
			Err:    "401 bad claude key",
			Source: HealthSourceCheck,
		})
		c.SetHealthState(ctx, "box", "relay-codex", HealthBlocked, "absent", nil)
		claudeView, ok := c.LauncherHealth(ctx, "box", "relay-claude")
		if !ok || claudeView.State != HealthFailing || claudeView.BlockedReason != "" {
			t.Fatalf("relay-claude mutated by absent sibling SetHealthState = (%+v, %v), want failing with empty BlockedReason", claudeView, ok)
		}

		// Usage-limited relay-claude (aggregate Kind == usage_limit) must not prevent repairing/blocking failing relay-codex.
		c.RecordHealth(ctx, "box", "relay-claude", HealthResult{
			Agent:    "claude",
			Kind:     ErrKindUsageLimit,
			Err:      "usage limit reached",
			ResetsAt: &futureReset,
			Source:   HealthSourceSession,
		})
		c.RecordHealth(ctx, "box", "relay-codex", HealthResult{
			Agent:  "codex",
			Kind:   ErrKindAuth,
			Err:    "401 bad codex key",
			Source: HealthSourceCheck,
		})
		c.SetHealthState(ctx, "box", "relay-codex", HealthRepairing, "", nil)
		codexView, ok := c.LauncherHealth(ctx, "box", "relay-codex")
		if !ok || codexView.State != HealthRepairing {
			t.Fatalf("relay-codex after SetHealthState(repairing) alongside usage-limited sibling = (%+v, %v), want repairing", codexView, ok)
		}
		c.SetHealthState(ctx, "box", "relay-codex", HealthBlocked, "bad codex key", nil)
		codexView, ok = c.LauncherHealth(ctx, "box", "relay-codex")
		if !ok || codexView.State != HealthBlocked || codexView.BlockedReason != "bad codex key" {
			t.Fatalf("relay-codex after SetHealthState(blocked) = (%+v, %v), want blocked(bad codex key)", codexView, ok)
		}

		// Once relay-claude recovers to OK while relay-codex stays blocked, a late SetHealthState for relay-claude must be a no-op.
		c.RecordHealth(ctx, "box", "relay-claude", HealthResult{
			Ok:     true,
			Agent:  "claude",
			Source: HealthSourceCheck,
		})
		c.SetHealthState(ctx, "box", "relay-claude", HealthBlocked, "stale block", nil)
		claudeView, ok = c.LauncherHealth(ctx, "box", "relay-claude")
		if !ok || claudeView.State != HealthOK {
			t.Fatalf("healthy relay-claude overwritten by late SetHealthState = (%+v, %v), want ok", claudeView, ok)
		}
		codexView, ok = c.LauncherHealth(ctx, "box", "relay-codex")
		if !ok || codexView.State != HealthBlocked || codexView.BlockedReason != "bad codex key" {
			t.Fatalf("relay-codex BlockedReason clobbered by ignored sibling SetHealthState = (%+v, %v), want bad codex key", codexView, ok)
		}
	})

	t.Run("RepairMachine repairs failing sibling masked by usage-limited or blocked endpoint", func(t *testing.T) {
		ctx := t.Context()
		h, c := setup(t)
		dev := assistantwire.Device{ID: "box", Name: "box", Reachable: true}
		h.SetDevices(dev)
		futureReset := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)

		// relay-claude is usage-limited (aggregate Kind == usage_limit, so aggregate RepairNow() is false);
		// relay-codex is failing with ErrKindAuth and must be picked up by RepairMachine.
		c.RecordHealth(ctx, "box", "relay-claude", HealthResult{
			Agent:    "claude",
			Kind:     ErrKindUsageLimit,
			Err:      "usage limit reached",
			ResetsAt: &futureReset,
			Source:   HealthSourceSession,
		})
		c.RecordHealth(ctx, "box", "relay-codex", HealthResult{
			Agent:  "codex",
			Kind:   ErrKindAuth,
			Err:    "401 bad codex key",
			Source: HealthSourceCheck,
		})

		c.RepairMachine(ctx, dev, HealthConfig{}, []string{"relay-claude", "relay-codex"})

		codexView, ok := c.LauncherHealth(ctx, "box", "relay-codex")
		if !ok || codexView.State != HealthBlocked {
			t.Fatalf("relay-codex after RepairMachine = (%+v, %v), want blocked (selected for repair)", codexView, ok)
		}
		claudeView, ok := c.LauncherHealth(ctx, "box", "relay-claude")
		if !ok || claudeView.State != HealthFailing || claudeView.Kind != ErrKindUsageLimit {
			t.Fatalf("relay-claude after RepairMachine = (%+v, %v), want unchanged failing(usage_limit)", claudeView, ok)
		}
	})

	t.Run("FollowRepairs marks recovered endpoint OK and uses target endpoint error when blocking", func(t *testing.T) {
		ctx := t.Context()
		h, c := setup(t)
		dev := assistantwire.Device{ID: "box", Name: "box", Reachable: true}
		h.SetDevices(dev)

		c.RecordHealth(ctx, "box", "relay-claude", HealthResult{
			Agent:  "claude",
			Kind:   ErrKindAuth,
			Err:    "401 bad claude key",
			Source: HealthSourceCheck,
		})
		c.RecordHealth(ctx, "box", "relay-codex", HealthResult{
			Agent:  "codex",
			Kind:   ErrKindAuth,
			Err:    "401 bad codex key",
			Source: HealthSourceCheck,
		})
		c.SetHealthState(ctx, "box", "relay-claude", HealthRepairing, "", nil)
		c.SetHealthState(ctx, "box", "relay-codex", HealthRepairing, "", nil)

		c.health.Mu.Lock()
		c.health.Repairs["box"] = &machineRepair{
			Machine:      "box",
			Launchers:    []string{"relay-claude", "relay-codex"},
			AgentMachine: "box",
			SessionID:    "repair-sess",
			StartedAt:    time.Now().UTC().Add(-10 * time.Minute),
		}
		c.health.Mu.Unlock()

		h.HandleCalls(func(_ context.Context, target, method string, params any) (any, error) {
			if target == "box" && method == assistantwire.DeviceLaunchersCheck {
				name, _ := params.(map[string]any)["name"].(string)
				if name == "relay-claude" {
					return proto.LauncherCheck{OK: true, Agent: "claude"}, nil
				}
				return proto.LauncherCheck{OK: false, Agent: "codex", Error: "401 codex still broken"}, nil
			}
			return nil, assistantwire.ErrNoDevice
		})

		c.FollowRepairs(ctx, HealthConfig{})

		claudeView, ok := c.LauncherHealth(ctx, "box", "relay-claude")
		if !ok || claudeView.State != HealthOK {
			t.Fatalf("recovered relay-claude after FollowRepairs = (%+v, %v), want ok", claudeView, ok)
		}
		if claudeView.Repair == nil || !claudeView.Repair.OK {
			t.Fatalf("recovered relay-claude Repair = %+v, want OK=true", claudeView.Repair)
		}
		codexView, ok := c.LauncherHealth(ctx, "box", "relay-codex")
		if !ok || codexView.State != HealthBlocked {
			t.Fatalf("unrepaired relay-codex after FollowRepairs = (%+v, %v), want blocked", codexView, ok)
		}
		if codexView.Error != "401 codex still broken" || codexView.BlockedReason != "still failing after the repair agent: 401 codex still broken" {
			t.Fatalf("relay-codex blocked view = %+v, want codex error in BlockedReason", codexView)
		}

		// When relay-claude is also failing (taking aggregate Error), blocking relay-codex must still record relay-codex's error.
		c.RecordHealth(ctx, "box", "relay-claude", HealthResult{
			Agent:  "claude",
			Kind:   ErrKindAuth,
			Err:    "401 claude broken",
			Source: HealthSourceCheck,
		})
		c.RecordHealth(ctx, "box", "relay-codex", HealthResult{
			Ok:     true,
			Agent:  "codex",
			Source: HealthSourceCheck,
		})
		c.RecordHealth(ctx, "box", "relay-codex", HealthResult{
			Agent:  "codex",
			Kind:   ErrKindAuth,
			Err:    "401 codex initial error",
			Source: HealthSourceCheck,
		})
		c.SetHealthState(ctx, "box", "relay-codex", HealthRepairing, "", nil)
		c.health.Mu.Lock()
		c.health.Repairs["box"] = &machineRepair{
			Machine:      "box",
			Launchers:    []string{"relay-codex"},
			AgentMachine: "box",
			SessionID:    "repair-sess-2",
			StartedAt:    time.Now().UTC().Add(-10 * time.Minute),
		}
		c.health.Mu.Unlock()

		c.FollowRepairs(ctx, HealthConfig{})
		codexView, ok = c.LauncherHealth(ctx, "box", "relay-codex")
		if !ok || codexView.State != HealthBlocked || codexView.BlockedReason != "still failing after the repair agent: 401 codex still broken" {
			t.Fatalf("relay-codex blocked alongside failing relay-claude = (%+v, %v), want codex error in BlockedReason", codexView, ok)
		}
	})
}

func TestCheckMachinePrunesRemovedMultiProtocolEndpoints(t *testing.T) {
	setup := func(t *testing.T, listed []proto.Launcher) (*healthCleanupHost, *Component, assistantwire.Device) {
		t.Helper()
		h := newHealthCleanupHost(t)
		h.standalone = true
		ctx := t.Context()
		dev := assistantwire.Device{ID: "box", Name: "box", Reachable: true}
		h.SetDevices(dev)
		if err := h.MemStore().PutSetting(ctx, LaunchersManagedKey, []StoredLauncher{
			{
				ManagedLauncher: proto.ManagedLauncher{
					Name:    "relay-claude",
					Agent:   "claude",
					Channel: "relay-mp",
					BaseURL: "https://gw.example",
				},
				Share: "all",
			},
			{
				ManagedLauncher: proto.ManagedLauncher{
					Name:    "relay-codex",
					Agent:   "codex",
					Channel: "relay-mp",
					BaseURL: "https://gw.example/v1",
				},
				Share: "all",
			},
		}); err != nil {
			t.Fatal(err)
		}
		h.HandleCalls(func(_ context.Context, target, method string, _ any) (any, error) {
			if target == "box" && method == assistantwire.DeviceLaunchersList {
				return map[string]any{"launchers": listed}, nil
			}
			return nil, assistantwire.ErrNoDevice
		})
		return h, New(h), dev
	}

	t.Run("prunes removed blocked endpoint and re-aggregates surviving healthy sibling", func(t *testing.T) {
		ctx := t.Context()
		_, c, dev := setup(t, []proto.Launcher{
			{Name: "codex", Agent: "codex", Source: "path"},
			{Name: "relay-codex", Agent: "codex", Source: "persona"},
		})

		c.RecordHealth(ctx, "box", "relay-claude", HealthResult{
			Agent:  "claude",
			Kind:   ErrKindAuth,
			Err:    "401 bad claude key",
			Source: HealthSourceCheck,
		})
		c.SetHealthState(ctx, "box", "relay-claude", HealthBlocked, "bad claude key", nil)
		c.RecordHealth(ctx, "box", "relay-codex", HealthResult{
			Ok:     true,
			Agent:  "codex",
			Source: HealthSourceCheck,
		})

		// Remove relay-claude from managed launchers (leaving only relay-codex on relay-mp).
		if err := c.PutSetting(ctx, LaunchersManagedKey, []StoredLauncher{{
			ManagedLauncher: proto.ManagedLauncher{
				Name:    "relay-codex",
				Agent:   "codex",
				Channel: "relay-mp",
				BaseURL: "https://gw.example/v1",
			},
			Share: "all",
		}}); err != nil {
			t.Fatal(err)
		}

		c.CheckMachine(ctx, dev, HealthConfig{on: true, Interval: time.Hour}, false, "")

		key := ChannelHealthKey("box", "relay-mp")
		c.health.Mu.Lock()
		recPtr := c.health.Recs[key]
		var got LauncherHealth
		if recPtr != nil {
			got = *recPtr
		}
		c.health.Mu.Unlock()
		if recPtr == nil {
			t.Fatalf("channel record %q unexpectedly deleted", key)
		}
		if got.State != HealthOK || got.BlockedReason != "" || got.Launcher != "relay-codex" || len(got.Endpoints) != 1 || got.Endpoints[0].Launcher != "relay-codex" {
			t.Fatalf("channel record after pruning removed blocked endpoint = %+v, want ok with only relay-codex endpoint", got)
		}
		if claudeView, ok := c.LauncherHealth(ctx, "box", "relay-claude"); ok {
			t.Fatalf("removed relay-claude still projected: %+v", claudeView)
		}
	})

	t.Run("pruning removed usage-limited endpoint clears orphaned limit metadata, transient misses, and RecheckAt", func(t *testing.T) {
		ctx := t.Context()
		_, c, dev := setup(t, []proto.Launcher{
			{Name: "codex", Agent: "codex", Source: "path"},
			{Name: "relay-codex", Agent: "codex", Source: "persona"},
		})
		futureReset := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)

		c.RecordHealth(ctx, "box", "relay-claude", HealthResult{
			Agent:    "claude",
			Kind:     ErrKindUsageLimit,
			Err:      "You've hit your Opus limit",
			ResetsAt: &futureReset,
			Source:   HealthSourceSession,
		})
		c.RecordHealth(ctx, "box", "relay-codex", HealthResult{
			Agent:  "codex",
			Kind:   ErrKindAuth,
			Err:    "401 bad codex key",
			Source: HealthSourceCheck,
		})
		key := ChannelHealthKey("box", "relay-mp")
		c.health.Mu.Lock()
		beforeRev := c.health.Recs[key].Rev
		c.health.Recs[key].TransientMisses = map[string]transientHealthMiss{
			"relay-claude": {Count: 2, At: time.Now().UTC()},
			"relay-codex":  {Count: 1, At: time.Now().UTC()},
		}
		c.health.RecheckAt[HealthKey("box", "relay-claude")] = time.Now().UTC()
		c.health.RecheckAt[HealthKey("box", "relay-codex")] = time.Now().UTC()
		c.health.Mu.Unlock()

		// Remove relay-claude from managed launchers (leaving only relay-codex on relay-mp).
		if err := c.PutSetting(ctx, LaunchersManagedKey, []StoredLauncher{{
			ManagedLauncher: proto.ManagedLauncher{
				Name:    "relay-codex",
				Agent:   "codex",
				Channel: "relay-mp",
				BaseURL: "https://gw.example/v1",
			},
			Share: "all",
		}}); err != nil {
			t.Fatal(err)
		}

		c.CheckMachine(ctx, dev, HealthConfig{on: true, Interval: time.Hour}, false, "")

		c.health.Mu.Lock()
		recPtr := c.health.Recs[key]
		var got LauncherHealth
		if recPtr != nil {
			got = *recPtr
		}
		_, hasRemovedRecheck := c.health.RecheckAt[HealthKey("box", "relay-claude")]
		_, hasKeptRecheck := c.health.RecheckAt[HealthKey("box", "relay-codex")]
		c.health.Mu.Unlock()
		if recPtr == nil {
			t.Fatalf("channel record %q unexpectedly deleted", key)
		}
		if got.State != HealthFailing || got.Kind != ErrKindAuth || got.Launcher != "relay-codex" || len(got.Endpoints) != 1 {
			t.Fatalf("record after pruning usage-limited endpoint = %+v, want failing(auth) with only relay-codex", got)
		}
		if got.ResetsAt != nil || len(got.LimitModels) != 0 || len(got.LimitResets) != 0 {
			t.Fatalf("orphaned usage-limit metadata survived prune: resets=%v models=%v resetsMap=%v", got.ResetsAt, got.LimitModels, got.LimitResets)
		}
		if got.Rev <= beforeRev {
			t.Fatalf("Rev did not advance on endpoint prune: got %d, before %d", got.Rev, beforeRev)
		}
		if _, exists := got.TransientMisses["relay-claude"]; exists {
			t.Fatalf("TransientMisses still holds removed relay-claude: %+v", got.TransientMisses)
		}
		if _, exists := got.TransientMisses["relay-codex"]; !exists {
			t.Fatalf("TransientMisses lost surviving relay-codex: %+v", got.TransientMisses)
		}
		if hasRemovedRecheck || !hasKeptRecheck {
			t.Fatalf("RecheckAt mismatch after partial prune: removed=%v kept=%v", hasRemovedRecheck, hasKeptRecheck)
		}
	})

	t.Run("removing all endpoints deletes record and every endpoint RecheckAt", func(t *testing.T) {
		ctx := t.Context()
		_, c, dev := setup(t, []proto.Launcher{
			{Name: "codex", Agent: "codex", Source: "path"},
		})

		c.RecordHealth(ctx, "box", "relay-claude", HealthResult{Ok: true, Agent: "claude", Source: HealthSourceCheck})
		c.RecordHealth(ctx, "box", "relay-codex", HealthResult{Ok: true, Agent: "codex", Source: HealthSourceCheck})
		c.health.Mu.Lock()
		c.health.RecheckAt[HealthKey("box", "relay-claude")] = time.Now().UTC()
		c.health.RecheckAt[HealthKey("box", "relay-codex")] = time.Now().UTC()
		c.health.Mu.Unlock()

		if err := c.PutSetting(ctx, LaunchersManagedKey, []StoredLauncher{}); err != nil {
			t.Fatal(err)
		}

		c.CheckMachine(ctx, dev, HealthConfig{on: true, Interval: time.Hour}, false, "")

		c.health.Mu.Lock()
		_, hasRec := c.health.Recs[ChannelHealthKey("box", "relay-mp")]
		_, hasClaude := c.health.RecheckAt[HealthKey("box", "relay-claude")]
		_, hasCodex := c.health.RecheckAt[HealthKey("box", "relay-codex")]
		c.health.Mu.Unlock()
		if hasRec {
			t.Fatal("channel record should have been deleted when all endpoints were removed")
		}
		if hasClaude || hasCodex {
			t.Fatalf("RecheckAt leaked after removing all endpoints: claude=%v codex=%v", hasClaude, hasCodex)
		}
	})
}
