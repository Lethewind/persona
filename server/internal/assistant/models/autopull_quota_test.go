package models

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/launcherlist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func quotaStrPtr(s string) *string { return &s }

func TestIsMultiModelQuotaLauncherMatrix(t *testing.T) {
	ctx := t.Context()
	s, _ := pickerServiceL2(t, nil)
	if err := s.host.Store().PutSetting(ctx, LaunchersManagedKey, []StoredLauncher{
		{ManagedLauncher: proto.ManagedLauncher{Name: "api-relay", Kind: "api", Agent: "claude"}},
		{ManagedLauncher: proto.ManagedLauncher{Name: "chan-relay", Channel: "ch-main", Agent: "claude"}},
		{ManagedLauncher: proto.ManagedLauncher{Name: "url-relay", BaseURL: "https://relay.example/v1", Agent: "claude"}},
		{ManagedLauncher: proto.ManagedLauncher{Name: "multi-catalog", Agent: "claude", Models: []proto.ProviderModel{{ID: "m1"}, {ID: "m2"}}}},
		{ManagedLauncher: proto.ManagedLauncher{Name: "plain-managed", Agent: "claude"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.host.Store().PutSetting(ctx, LaunchersZshrcKey, map[string][]proto.Launcher{
		"server": {
			{Name: "shell-gateway", Agent: "claude", BaseURL: "https://custom.example/v1"},
			{Name: "shell-native", Agent: "claude"},
			{Name: "shell-anthropic", Agent: "claude", BaseURL: "https://api.anthropic.com"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		launcher, agent string
		want            bool
	}{
		{"agy", "", true},
		{"agy@work", "", true},
		{"custom-agy", "agy", true},
		{"api-relay", "claude", true},
		{"chan-relay", "claude", true},
		{"url-relay", "claude", true},
		{"multi-catalog", "claude", true},
		{"shell-gateway", "claude", true},
		{"claude", "claude", false},
		{"codex", "codex", false},
		{"plain-managed", "claude", false},
		{"shell-native", "claude", false},
		{"shell-anthropic", "claude", false},
		{"", "", false},
	}
	for _, tc := range cases {
		if got := s.IsMultiModelQuotaLauncher(ctx, "server", tc.launcher, tc.agent); got != tc.want {
			t.Errorf("IsMultiModelQuotaLauncher(%q, %q) = %v, want %v", tc.launcher, tc.agent, got, tc.want)
		}
	}
}

func newManagedRelayFixture(t *testing.T) (*Component, *serviceHost, *fleetDevsT5) {
	t.Helper()
	ctx := t.Context()
	f := newFakeHub().withMachine()
	f.ownModels = true
	withRootHostL2(f)
	s := newTestService(t, f)
	if err := s.host.Store().PutSetting(ctx, LaunchersManagedKey, []StoredLauncher{
		{ManagedLauncher: proto.ManagedLauncher{
			Name:        "relay",
			Kind:        "api",
			Agent:       "claude",
			Channel:     "ch-relay",
			BaseURL:     "https://relay.example/v1",
			Model:       "provider/healthy-model",
			OpusModel:   "provider/deprecated-model",
			SonnetModel: "provider/healthy-model",
			Models:      []proto.ProviderModel{{ID: "provider/deprecated-model"}, {ID: "provider/healthy-model"}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	f.launcherList = append(f.launcherList,
		proto.Launcher{Name: "relay", Agent: "claude", Source: "persona", QuotaScope: ""},
		proto.Launcher{Name: "claude", Agent: "claude", Source: "zshrc", QuotaScope: "acct-a"},
	)
	d := newFleetDevsT5()
	d.add("server", "server")
	f.setDevsT5(d)
	return s, f, d
}

func TestMultiModelSyntheticFirstTurn429IsolatesSiblingModels(t *testing.T) {
	ctx := t.Context()
	const deprecated = "provider/deprecated-model"
	const healthy = "provider/healthy-model"
	now := time.Now().UTC().Truncate(time.Second)
	reset := now.Add(2 * time.Hour)

	for _, reported := range []string{"", "<synthetic>"} {
		t.Run("reported="+reported, func(t *testing.T) {
			s, _, d := newManagedRelayFixture(t)
			sess := proto.Session{
				SessionID:         "s-first-turn",
				Launcher:          "relay",
				Agent:             "claude",
				Model:             reported,
				RequestedModel:    quotaStrPtr(deprecated),
				UpdatedAt:         now,
				TurnErrorKind:     proto.TurnErrorUsageLimit,
				TurnError:         "API Error: Request rejected (429) · model quota exceeded on upstream route " + strings.Repeat("x", 200),
				TurnErrorResetsAt: &reset,
			}
			sess.SetQuotaScope("claude:scope-a")
			d.setSessions("server", []proto.Session{sess})

			if _, blocked := s.ModelQuotaUnavailable(ctx, "server", "relay", healthy); blocked {
				t.Fatalf("healthy sibling model must not be blocked by %q first-turn 429 on %s", reported, deprecated)
			}
			if _, blocked := s.ModelQuotaUnavailable(ctx, "server", "relay", deprecated); !blocked {
				t.Fatalf("deprecated model must be blocked via RequestedModel fallback")
			}
			if _, blocked := s.ModelQuotaUnavailable(ctx, "server", "relay", "deprecated-model[1m]"); !blocked {
				t.Fatalf("deprecated model suffix/1m spelling must be blocked")
			}
			if _, blocked := s.candidateHealth(ctx, "server", "relay", "claude:scope-a", healthy); blocked {
				t.Fatalf("candidateHealth blocked healthy sibling model")
			}
			if _, blocked := s.candidateHealth(ctx, "server", "relay", "claude:scope-a", deprecated); !blocked {
				t.Fatalf("candidateHealth did not block deprecated model")
			}

			// Verify RecordLauncherSessionLimit stores per-model entry and never wildcards healthy sibling.
			d.setSessions("server", nil)
			s.RecordLauncherSessionLimit(ctx, "server", sess)
			if _, shared := s.LauncherHealthSnapshot(ctx); len(shared) != 0 {
				t.Fatalf("LauncherHealthSnapshot leaked model-scoped limit as shared: %+v", shared)
			}
			_, all := s.QuotaLimitSnapshot(ctx)
			if len(all) != 1 || all[0].Model != deprecated {
				t.Fatalf("QuotaLimitSnapshot = %+v, want 1 entry for %s", all, deprecated)
			}
			if _, blocked := s.ModelQuotaUnavailable(ctx, "server", "relay", healthy); blocked {
				t.Fatalf("healthy sibling blocked after RecordLauncherSessionLimit")
			}
			if _, blocked := s.ModelQuotaUnavailable(ctx, "server", "relay", deprecated); !blocked {
				t.Fatalf("deprecated model lost after RecordLauncherSessionLimit")
			}
		})
	}

	// Unattributed 429 (neither Model nor RequestedModel) on multi-model launcher must never wildcard-block.
	t.Run("unattributed_never_wildcards_multi_model", func(t *testing.T) {
		s, _, _ := newManagedRelayFixture(t)
		sess := proto.Session{
			SessionID:         "s-unknown",
			Launcher:          "relay",
			Agent:             "claude",
			Model:             "<synthetic>",
			UpdatedAt:         now,
			TurnErrorKind:     proto.TurnErrorUsageLimit,
			TurnError:         "API Error: Request rejected (429) · model quota exceeded",
			TurnErrorResetsAt: &reset,
		}
		sess.SetQuotaScope("claude:scope-a")
		s.RecordLauncherSessionLimit(ctx, "server", sess)
		if _, all := s.QuotaLimitSnapshot(ctx); len(all) != 0 {
			t.Fatalf("unattributed multi-model 429 wrote wildcard quota limit: %+v", all)
		}
		if _, blocked := s.ModelQuotaUnavailable(ctx, "server", "relay", healthy); blocked {
			t.Fatalf("unattributed multi-model 429 blocked healthy model")
		}
	})
}

func TestLegacyWildcardQuotaLimitDoesNotBlockMultiModelSibling(t *testing.T) {
	ctx := t.Context()
	s, _, _ := newManagedRelayFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	legacy := HealthStore{QuotaLimits: []AccountQuotaLimit{
		{
			AccountQuotaKey: AccountQuotaKey{Machine: "server", Scope: "claude:abc", Model: ""},
			Launcher:        "relay",
			At:              now.Add(-time.Hour),
			Reset:           now.Add(10 * time.Hour),
			Error:           "API Error: Request rejected (429) · upstream model quota exhausted",
		},
	}}
	if err := s.host.Store().PutSetting(ctx, LaunchersHealthKey, legacy); err != nil {
		t.Fatal(err)
	}
	s.health.Mu.Lock()
	s.health.Loaded = false
	s.health.Mu.Unlock()

	if _, blocked := s.ModelQuotaUnavailable(ctx, "server", "relay", "provider/healthy-model"); blocked {
		t.Fatal("legacy wildcard non-native AccountQuotaLimit blocked healthy model on multi-model relay")
	}
	if _, blocked := s.candidateHealth(ctx, "server", "relay", "claude:abc", "provider/healthy-model"); blocked {
		t.Fatal("candidateHealth blocked healthy model on legacy wildcard non-native limit")
	}

	// Native account-wide limit text still blocks even when Model == "".
	legacy.QuotaLimits[0].Error = "You've hit your session limit · resets 5pm (UTC) " + strings.Repeat("z", 120)
	if err := s.host.Store().PutSetting(ctx, LaunchersHealthKey, legacy); err != nil {
		t.Fatal(err)
	}
	s.health.Mu.Lock()
	s.health.Loaded = false
	s.health.Mu.Unlock()
	if _, blocked := s.candidateHealth(ctx, "server", "relay", "claude:abc", "provider/healthy-model"); !blocked {
		t.Fatal("native account-wide limit must still block")
	}
}

func TestArchivedAndDeletedSessionsIgnoredForQuota(t *testing.T) {
	ctx := t.Context()
	s, _, d := newManagedRelayFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	reset := now.Add(2 * time.Hour)

	archived := proto.Session{
		SessionID: "s-arch", Launcher: "relay", Agent: "claude", Model: "provider/deprecated-model",
		Archived: true, UpdatedAt: now, TurnErrorKind: proto.TurnErrorUsageLimit,
		TurnError: "API Error: Request rejected (429) · quota", TurnErrorResetsAt: &reset,
	}
	archived.SetQuotaScope("claude:scope-a")
	deleted := proto.Session{
		SessionID: "s-del", Launcher: "relay", Agent: "claude", Model: "provider/healthy-model",
		UpdatedAt: now, TurnErrorKind: proto.TurnErrorUsageLimit,
		TurnError: "API Error: Request rejected (429) · quota", TurnErrorResetsAt: &reset,
	}
	deleted.SetDeleted(true)
	deleted.SetQuotaScope("claude:scope-a")
	d.setSessions("server", []proto.Session{archived, deleted})

	if accountQuotaEvidence(&archived, now) || accountQuotaEvidence(&deleted, now) {
		t.Fatal("accountQuotaEvidence must reject archived and deleted sessions")
	}
	if _, blocked := s.ModelQuotaUnavailable(ctx, "server", "relay", "provider/deprecated-model"); blocked {
		t.Fatal("archived session poisoned ModelQuotaUnavailable")
	}
	if _, blocked := s.ModelQuotaUnavailable(ctx, "server", "relay", "provider/healthy-model"); blocked {
		t.Fatal("deleted session poisoned ModelQuotaUnavailable")
	}
	s.RecordLauncherSessionLimit(ctx, "server", archived)
	s.RecordLauncherSessionLimit(ctx, "server", deleted)
	if _, all := s.QuotaLimitSnapshot(ctx); len(all) != 0 {
		t.Fatalf("archived/deleted sessions wrote quota limits: %+v", all)
	}
}

func TestQuotaCheckedSinceManagedEmptyScopeAndRecordHealthPruning(t *testing.T) {
	ctx := t.Context()
	s, _, _ := newManagedRelayFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	past := now.Add(-10 * time.Minute)

	managedOK := LauncherHealth{
		Machine: "server", Launcher: "relay", ChannelKind: proto.ChannelManaged,
		State: HealthOK, QuotaScope: "", CheckedAt: now, Model: "provider/deprecated-model",
	}
	if !QuotaCheckedSince(managedOK, "relay", "claude:abc", past) {
		t.Fatal("managed HealthOK with empty QuotaScope must recover scoped limit")
	}
	managedScopedOK := managedOK
	managedScopedOK.QuotaScope = "claude:abc"
	if !QuotaCheckedSince(managedScopedOK, "relay", "", past) {
		t.Fatal("managed HealthOK with non-empty QuotaScope must recover legacy unscoped limit")
	}
	if QuotaCheckedSince(managedScopedOK, "relay", "claude:other", past) {
		t.Fatal("different non-empty scopes must never match")
	}

	nativeOK := LauncherHealth{
		Machine: "server", Launcher: "claude", ChannelKind: proto.ChannelNative,
		State: HealthOK, QuotaScope: "", CheckedAt: now,
	}
	if QuotaCheckedSince(nativeOK, "claude", "acct-a", past) {
		t.Fatal("native HealthOK with empty QuotaScope must not recover scoped limit")
	}
	nativeOK.QuotaScope = "acct-b"
	if QuotaCheckedSince(nativeOK, "claude", "acct-a", past) {
		t.Fatal("native cross-account scope must not match")
	}

	// Seed a stale model-scoped limit, a legacy shared limit, an expired limit, and another model's limit.
	seed := HealthStore{QuotaLimits: []AccountQuotaLimit{
		{AccountQuotaKey: AccountQuotaKey{Machine: "server", Scope: "claude:abc", Model: "provider/deprecated-model"}, Launcher: "relay", At: past, Reset: now.Add(time.Hour), Error: "429"},
		{AccountQuotaKey: AccountQuotaKey{Machine: "server", Scope: "claude:abc", Model: ""}, Launcher: "relay", At: past, Reset: now.Add(time.Hour), Error: "429"},
		{AccountQuotaKey: AccountQuotaKey{Machine: "server", Scope: "claude:abc", Model: "provider/other-model"}, Launcher: "relay", At: past, Reset: now.Add(time.Hour), Error: "429"},
		{AccountQuotaKey: AccountQuotaKey{Machine: "server", Scope: "claude:abc", Model: "provider/expired"}, Launcher: "relay", At: past, Reset: past, Error: "429"},
	}}
	if err := s.host.Store().PutSetting(ctx, LaunchersHealthKey, seed); err != nil {
		t.Fatal(err)
	}
	s.health.Mu.Lock()
	s.health.Loaded = false
	s.health.Mu.Unlock()

	// Passing health check with empty QuotaScope for deprecated-model prunes deprecated, shared, and expired
	// in both memory and persisted store, while preserving other-model.
	s.RecordHealth(ctx, "server", "relay", HealthResult{
		Ok: true, Agent: "claude", Model: "deprecated-model[1m]", Scope: "", Source: HealthSourceCheck,
	})
	_, memLimits := s.QuotaLimitSnapshot(ctx)
	if len(memLimits) != 1 || memLimits[0].Model != "provider/other-model" {
		t.Fatalf("memory QuotaLimits after RecordHealth(OK) = %+v, want only provider/other-model", memLimits)
	}
	var persisted HealthStore
	if _, err := s.host.Store().Setting(ctx, LaunchersHealthKey, &persisted); err != nil {
		t.Fatal(err)
	}
	if len(persisted.QuotaLimits) != 1 || persisted.QuotaLimits[0].Model != "provider/other-model" {
		t.Fatalf("persisted QuotaLimits after RecordHealth(OK) = %+v, want only provider/other-model", persisted.QuotaLimits)
	}
}

func TestProbeLauncherHealthBackfillsQuotaScope(t *testing.T) {
	ctx := t.Context()
	s, f, _ := newManagedRelayFixture(t)
	f.answerNode(assistantwire.DeviceLaunchersCheck, func(_ string, _ json.RawMessage) (any, error) {
		return proto.LauncherCheck{OK: true, Agent: "claude", Model: "provider/healthy-model"}, nil
	})
	// Falls back to LaunchersHere ("acct-a" on claude) when present.
	res, ok := s.ProbeLauncherHealth(ctx, "server", "claude")
	if !ok || !res.Ok || res.Scope != "acct-a" {
		t.Fatalf("ProbeLauncherHealth(claude) = (%+v, %v), want Scope=acct-a", res, ok)
	}
	// Native launcher with empty LaunchersHere scope MUST NOT inherit stale observed.QuotaScope (P1-3).
	f.launcherList = []proto.Launcher{
		{Name: "claude", Agent: "claude", Source: "zshrc", QuotaScope: ""},
		{Name: "shell-dyn", Agent: "claude", Source: "zshrc", QuotaScope: ""},
		{Name: "relay", Agent: "claude", Source: "persona", QuotaScope: ""},
	}
	s.InvalidateLauncherListCache("server")
	reset := time.Now().UTC().Add(time.Hour)
	s.RecordHealth(ctx, "server", "claude", HealthResult{
		Agent: "claude", Scope: "acct-a", Kind: ErrKindUsageLimit,
		Err: "You've hit your session limit", ResetsAt: &reset, Source: HealthSourceSession,
	})
	if res, ok = s.ProbeLauncherHealth(ctx, "server", "claude"); !ok || !res.Ok || res.Scope != "" {
		t.Fatalf("native ProbeLauncherHealth leaked stale observed scope: (%+v, %v)", res, ok)
	}
	// Dynamic external shell wrapper MUST NOT inherit stale observed.QuotaScope (P1-3).
	s.RecordHealth(ctx, "server", "shell-dyn", HealthResult{
		Agent: "claude", Scope: "acct-a", Kind: ErrKindUsageLimit,
		Err: "You've hit your session limit", ResetsAt: &reset, Source: HealthSourceSession,
	})
	if res, ok = s.ProbeLauncherHealth(ctx, "server", "shell-dyn"); !ok || !res.Ok || res.Scope != "" {
		t.Fatalf("shell ProbeLauncherHealth leaked stale observed scope: (%+v, %v)", res, ok)
	}
	// Managed channel falls back to observed.QuotaScope when LaunchersHere reports empty scope.
	s.RecordHealth(ctx, "server", "relay", HealthResult{
		Agent: "claude", Scope: "claude:observed", Kind: ErrKindUsageLimit,
		Err: "usage limit", ResetsAt: &reset, Source: HealthSourceSession,
	})
	res, ok = s.ProbeLauncherHealth(ctx, "server", "relay")
	if !ok || !res.Ok || res.Scope != "claude:observed" {
		t.Fatalf("ProbeLauncherHealth(relay) = (%+v, %v), want Scope=claude:observed", res, ok)
	}
}

func TestMultiProtocolChannelPruneAndSnapshotExpansion(t *testing.T) {
	ctx := t.Context()
	f := newFakeHub().withMachine()
	f.ownModels = true
	withRootHostL2(f)
	s := newTestService(t, f)
	if err := s.host.Store().PutSetting(ctx, LaunchersManagedKey, []StoredLauncher{
		{ManagedLauncher: proto.ManagedLauncher{Name: "relay-claude", Agent: "claude", Channel: "ch-multi", BaseURL: "https://relay.example/v1"}},
		{ManagedLauncher: proto.ManagedLauncher{Name: "relay-codex", Agent: "codex", Channel: "ch-multi", BaseURL: "https://relay.example/v1"}},
	}); err != nil {
		t.Fatal(err)
	}
	t1 := time.Now().UTC().Add(-10 * time.Minute).Truncate(time.Second)
	t2 := time.Now().UTC().Truncate(time.Second)
	reset := t2.Add(2 * time.Hour)

	// Record initial OK on relay-claude with model-a (so Endpoints[0] is relay-claude OK),
	// then seed active QuotaLimits for both protocols.
	s.RecordHealth(ctx, "server", "relay-claude", HealthResult{Ok: true, Agent: "claude", Model: "model-a", Scope: "scope-claude", Source: HealthSourceCheck, At: t1.Add(-time.Minute)})
	s.health.Mu.Lock()
	s.health.QuotaLimits[AccountQuotaKey{Machine: "server", Scope: "scope-claude", Model: "model-a"}] = AccountQuotaLimit{
		AccountQuotaKey: AccountQuotaKey{Machine: "server", Scope: "scope-claude", Model: "model-a"},
		Launcher:        "relay-claude", At: t1, Reset: reset, Error: "429 claude",
	}
	s.health.QuotaLimits[AccountQuotaKey{Machine: "server", Scope: "scope-codex", Model: "gpt-5"}] = AccountQuotaLimit{
		AccountQuotaKey: AccountQuotaKey{Machine: "server", Scope: "scope-codex", Model: "gpt-5"},
		Launcher:        "relay-codex", At: t1, Reset: reset, Error: "429 codex",
	}
	s.health.Mu.Unlock()

	// Passing probe on relay-codex (gpt-5) at T2 must prune gpt-5 and MUST NOT wipe relay-claude's model-a.
	s.RecordHealth(ctx, "server", "relay-codex", HealthResult{Ok: true, Agent: "codex", Model: "gpt-5", Scope: "", Source: HealthSourceCheck, At: t2})
	recs, limits := s.QuotaLimitSnapshot(ctx)
	if len(limits) != 1 || limits[0].Launcher != "relay-claude" || limits[0].Model != "model-a" {
		t.Fatalf("cross-protocol prune mismatch: got limits=%+v, want only relay-claude/model-a", limits)
	}
	// QuotaLimitSnapshot must expand multi-protocol Endpoints into separate per-endpoint views.
	if len(recs) != 2 {
		t.Fatalf("expected 2 expanded endpoint health records, got %d: %+v", len(recs), recs)
	}
	seenLaunchers := map[string]bool{}
	for _, r := range recs {
		seenLaunchers[r.Launcher] = true
		if len(r.Endpoints) != 0 {
			t.Fatalf("expanded record still carries Endpoints: %+v", r)
		}
	}
	if !seenLaunchers["relay-claude"] || !seenLaunchers["relay-codex"] {
		t.Fatalf("expanded records missing endpoints: %+v", seenLaunchers)
	}

	t.Run("shared_channel_quota_scope_isolation", func(t *testing.T) {
		f2 := newFakeHub().withMachine()
		f2.ownModels = true
		f2.launcherList = []proto.Launcher{
			{Name: "relay-claude", Agent: "claude", Source: "persona", QuotaScope: ""},
			{Name: "relay-codex", Agent: "codex", Source: "persona", QuotaScope: ""},
		}
		withRootHostL2(f2)
		s2 := newTestService(t, f2)
		if err := s2.host.Store().PutSetting(ctx, LaunchersManagedKey, []StoredLauncher{
			{ManagedLauncher: proto.ManagedLauncher{Name: "relay-claude", Agent: "claude", Channel: "ch-multi", BaseURL: "https://relay.example/v1"}},
			{ManagedLauncher: proto.ManagedLauncher{Name: "relay-codex", Agent: "codex", Channel: "ch-multi", BaseURL: "https://relay.example/v1"}},
		}); err != nil {
			t.Fatal(err)
		}
		f2.answerNode(assistantwire.DeviceLaunchersCheck, func(_ string, _ json.RawMessage) (any, error) {
			return proto.LauncherCheck{OK: true, Agent: "codex", Model: "gpt-5", QuotaScope: ""}, nil
		})
		s2.RecordHealth(ctx, "server", "relay-claude", HealthResult{
			Agent: "claude", Model: "model-a", Scope: "claude:abc", Kind: ErrKindUsageLimit,
			Err: "429 claude", ResetsAt: &reset, Source: HealthSourceSession, At: t1,
		})
		s2.RecordHealth(ctx, "server", "relay-codex", HealthResult{
			Agent: "codex", Model: "gpt-5", Scope: "", Kind: ErrKindUsageLimit,
			Err: "429 codex", ResetsAt: &reset, Source: HealthSourceSession, At: t1,
		})
		s2.health.Mu.Lock()
		s2.HealthLoadLocked(ctx)
		s2.health.QuotaLimits[AccountQuotaKey{Machine: "server", Scope: "claude:abc", Model: "model-a"}] = AccountQuotaLimit{
			AccountQuotaKey: AccountQuotaKey{Machine: "server", Scope: "claude:abc", Model: "model-a"},
			Launcher:        "relay-claude", At: t1, Reset: reset, Error: "429 claude",
		}
		s2.health.QuotaLimits[AccountQuotaKey{Machine: "server", Scope: "codex:xyz", Model: "gpt-5"}] = AccountQuotaLimit{
			AccountQuotaKey: AccountQuotaKey{Machine: "server", Scope: "codex:xyz", Model: "gpt-5"},
			Launcher:        "relay-codex", At: t1, Reset: reset, Error: "429 codex",
		}
		s2.health.Mu.Unlock()

		// ProbeLauncherHealth must NOT backfill claude:abc onto relay-codex when len(Endpoints) > 1.
		res, ok := s2.ProbeLauncherHealth(ctx, "server", "relay-codex")
		if !ok || !res.Ok || res.Scope != "" {
			t.Fatalf("ProbeLauncherHealth(relay-codex) = (%+v, %v), want Ok=true Scope=\"\"", res, ok)
		}
		res.At = t2
		s2.RecordHealth(ctx, "server", "relay-codex", res)

		recs2, limits2 := s2.QuotaLimitSnapshot(ctx)
		if len(limits2) != 1 || limits2[0].Launcher != "relay-claude" || limits2[0].Scope != "claude:abc" {
			t.Fatalf("expected relay-codex gpt-5 pruned and relay-claude kept, got %+v", limits2)
		}
		var codexView LauncherHealth
		for _, r := range recs2 {
			if r.QuotaScope != "" {
				t.Fatalf("expanded multi-protocol endpoint kept channel QuotaScope: %+v", r)
			}
			if r.Launcher == "relay-codex" {
				codexView = r
			}
		}
		codexSess := proto.Session{
			SessionID: "sess-codex-429", Launcher: "relay-codex", Agent: "codex", Model: "gpt-5",
			UpdatedAt: t1, TurnErrorKind: proto.TurnErrorUsageLimit, TurnError: "429 codex", TurnErrorResetsAt: &reset,
		}
		codexSess.SetQuotaScope("codex:xyz")
		if !s2.QuotaRecoveredForSession(ctx, codexView, codexSess, true) {
			t.Fatalf("expected expanded relay-codex view to recover sess-codex-429: view=%+v", codexView)
		}

		// Unexpanded projected view (len(Endpoints) > 1, channel QuotaScope="claude:abc") must also recover codex:xyz.
		unexpanded, found := s2.LauncherHealth(ctx, "server", "relay-codex")
		if !found || len(unexpanded.Endpoints) <= 1 || unexpanded.QuotaScope != "claude:abc" {
			t.Fatalf("expected unexpanded multi-protocol view with QuotaScope=claude:abc, got (%+v, %v)", unexpanded, found)
		}
		codexKey := AccountQuotaKey{Machine: "server", Scope: "codex:xyz", Model: "gpt-5"}
		if !quotaRecoveredWith(unexpanded, codexKey, "relay-codex", t1, s2.recoveryOptForHealth(ctx, unexpanded, "relay-codex", "gpt-5")) {
			t.Fatalf("unexpanded multi-protocol HealthOK failed to recover codex:xyz: %+v", unexpanded)
		}
		// Legacy persisted managed record marked ChannelExternalShell still receives ChannelManaged recovery metadata.
		legacy := unexpanded
		legacy.ChannelKind = proto.ChannelExternalShell
		legacyOpt := s2.recoveryOptForHealth(ctx, legacy, "relay-codex", "gpt-5")
		if !legacyOpt.allowEmptyScope || !legacyOpt.channelAliases["relay-codex"] || !quotaRecoveredWith(legacy, codexKey, "relay-codex", t1, legacyOpt) {
			t.Fatalf("legacy managed record missed managed recovery opt: opt=%+v", legacyOpt)
		}
	})
}

func TestExternalShellCustomGatewayEmptyScopeRecovery(t *testing.T) {
	ctx := t.Context()
	f := newFakeHub().withMachine()
	f.ownModels = true
	withRootHostL2(f)
	s := newTestService(t, f)
	if err := s.host.Store().PutSetting(ctx, LaunchersZshrcKey, map[string][]proto.Launcher{
		"server": {
			{Name: "shell-gw", Agent: "claude", BaseURL: "https://custom-gw.example/v1"},
			{Name: "shell-plain", Agent: "claude"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	past := time.Now().UTC().Add(-5 * time.Minute)
	reset := time.Now().UTC().Add(time.Hour)
	seed := HealthStore{QuotaLimits: []AccountQuotaLimit{
		{AccountQuotaKey: AccountQuotaKey{Machine: "server", Scope: "claude:gw", Model: "model-x"}, Launcher: "shell-gw", At: past, Reset: reset, Error: "429"},
		{AccountQuotaKey: AccountQuotaKey{Machine: "server", Scope: "claude:plain", Model: "model-x"}, Launcher: "shell-plain", At: past, Reset: reset, Error: "429"},
	}}
	if err := s.host.Store().PutSetting(ctx, LaunchersHealthKey, seed); err != nil {
		t.Fatal(err)
	}
	s.health.Mu.Lock()
	s.health.Loaded = false
	s.health.Mu.Unlock()

	s.RecordHealth(ctx, "server", "shell-gw", HealthResult{Ok: true, Agent: "claude", Model: "model-x", Scope: "", Source: HealthSourceCheck})
	s.RecordHealth(ctx, "server", "shell-plain", HealthResult{Ok: true, Agent: "claude", Model: "model-x", Scope: "", Source: HealthSourceCheck})

	_, limits := s.QuotaLimitSnapshot(ctx)
	if len(limits) != 1 || limits[0].Launcher != "shell-plain" {
		t.Fatalf("expected custom-BaseURL shell-gw pruned and plain shell-plain kept, got %+v", limits)
	}
}

func TestSharedClaudeScopeDoesNotCrossPolluteAndEmptyModelWildcardIgnored(t *testing.T) {
	ctx := t.Context()
	s, f, d := newManagedRelayFixture(t)
	if err := s.host.Store().PutSetting(ctx, LaunchersManagedKey, []StoredLauncher{
		{ManagedLauncher: proto.ManagedLauncher{Name: "relay", Kind: "api", Agent: "claude", Channel: "ch-relay", BaseURL: "https://relay.example/v1", Model: "provider/healthy-model"}},
		{ManagedLauncher: proto.ManagedLauncher{Name: "relay-2", Kind: "api", Agent: "claude", Channel: "ch-relay-2", BaseURL: "https://relay2.example/v1", Model: "provider/healthy-model"}},
	}); err != nil {
		t.Fatal(err)
	}
	f.launcherList = []proto.Launcher{
		{Name: "relay", Agent: "claude", Source: "persona", QuotaScope: "claude:shared"},
		{Name: "relay-2", Agent: "claude", Source: "persona", QuotaScope: "claude:shared"},
		{Name: "claude", Agent: "claude", Source: "zshrc", QuotaScope: "claude:shared"},
	}
	s.InvalidateLauncherListCache("server")
	now := time.Now().UTC().Truncate(time.Second)
	reset := now.Add(time.Hour)

	// 1. Legacy non-native relay wildcard & model-scoped limit on shared scope must block neither
	// native claude, distinct relay-2, nor relay (even with model == "").
	seed := HealthStore{QuotaLimits: []AccountQuotaLimit{
		{AccountQuotaKey: AccountQuotaKey{Machine: "server", Scope: "claude:shared", Model: ""}, Launcher: "relay", At: now, Reset: reset, Error: "429 legacy"},
		{AccountQuotaKey: AccountQuotaKey{Machine: "server", Scope: "claude:shared", Model: "claude-opus-5"}, Launcher: "relay", At: now, Reset: reset, Error: "429 relay opus"},
	}}
	if err := s.host.Store().PutSetting(ctx, LaunchersHealthKey, seed); err != nil {
		t.Fatal(err)
	}
	s.health.Mu.Lock()
	s.health.Loaded = false
	s.health.Mu.Unlock()

	if _, bad := s.CandidateLauncherHealth(ctx, "server", "claude", "claude:shared"); bad {
		t.Fatal("legacy relay wildcard polluted native claude on shared scope")
	}
	if _, bad := s.CandidateLauncherHealth(ctx, "server", "relay", "claude:shared"); bad {
		t.Fatal("legacy relay wildcard blocked relay with model == \"\"")
	}
	if _, blocked := s.candidateHealth(ctx, "server", "claude", "claude:shared", "claude-opus-5"); blocked {
		t.Fatal("relay model-scoped 429 polluted native claude on shared scope")
	}
	if _, blocked := s.candidateHealth(ctx, "server", "relay-2", "claude:shared", "claude-opus-5"); blocked {
		t.Fatal("relay model-scoped 429 polluted distinct relay-2 on shared scope")
	}
	if _, blocked := s.ModelQuotaUnavailable(ctx, "server", "claude", "claude-opus-5"); blocked {
		t.Fatal("ModelQuotaUnavailable leaked relay 429 onto native claude")
	}
	if _, blocked := s.ModelQuotaUnavailable(ctx, "server", "relay-2", "claude-opus-5"); blocked {
		t.Fatal("ModelQuotaUnavailable leaked relay 429 onto distinct relay-2")
	}
	// Live relay 429 session on shared scope must also stay isolated from native claude and relay-2.
	relaySess := proto.Session{
		SessionID: "sess-shared", Launcher: "relay", Agent: "claude", Model: "claude-sonnet-5",
		UpdatedAt: now, TurnErrorKind: proto.TurnErrorUsageLimit,
		TurnError: "API Error: Request rejected (429)", TurnErrorResetsAt: &reset,
	}
	relaySess.SetQuotaScope("claude:shared")
	d.setSessions("server", []proto.Session{relaySess})
	if _, blocked := s.ModelQuotaUnavailable(ctx, "server", "claude", "claude-sonnet-5"); blocked {
		t.Fatal("relay 429 session on shared scope leaked onto native claude")
	}
	if _, blocked := s.ModelQuotaUnavailable(ctx, "server", "relay-2", "claude-sonnet-5"); blocked {
		t.Fatal("relay 429 session on shared scope leaked onto distinct relay-2")
	}
	d.setSessions("server", nil)

	// 2. Native claude session limit on shared scope must NOT block managed relay.
	seed.QuotaLimits = []AccountQuotaLimit{
		{AccountQuotaKey: AccountQuotaKey{Machine: "server", Scope: "claude:shared", Model: ""}, Launcher: "claude", At: now, Reset: reset, Error: "You've hit your session limit."},
	}
	if err := s.host.Store().PutSetting(ctx, LaunchersHealthKey, seed); err != nil {
		t.Fatal(err)
	}
	s.health.Mu.Lock()
	s.health.Loaded = false
	s.health.Mu.Unlock()

	if _, bad := s.CandidateLauncherHealth(ctx, "server", "relay", "claude:shared"); bad {
		t.Fatal("native claude session limit polluted managed relay on shared scope")
	}
	if _, bad := s.CandidateLauncherHealth(ctx, "server", "claude", "claude:shared"); !bad {
		t.Fatal("native claude session limit must still block native claude itself")
	}

	// 3. Failing LauncherHealth with empty model on relay must NOT mark relay unusable when model == "".
	s.RecordHealth(ctx, "server", "relay", HealthResult{Agent: "claude", Kind: ErrKindUsageLimit, Err: "429", ResetsAt: &reset, Source: HealthSourceSession})
	if _, bad := s.CandidateLauncherHealth(ctx, "server", "relay", ""); bad {
		t.Fatal("empty-model non-native LauncherHealth blocked relay when model == \"\"")
	}
}

func TestManagedChannelMultiAliasAndModelAliasRecoveryAndSessionRecovery(t *testing.T) {
	ctx := t.Context()
	f := newFakeHub().withMachine()
	f.ownModels = true
	withRootHostL2(f)
	s := newTestService(t, f)
	if err := s.host.Store().PutSetting(ctx, LaunchersManagedKey, []StoredLauncher{
		{ManagedLauncher: proto.ManagedLauncher{Name: "relay-a", Agent: "claude", Channel: "ch-alias", BaseURL: "https://relay.example/v1", OpusModel: "provider/model-a"}},
		{ManagedLauncher: proto.ManagedLauncher{Name: "relay-b", Agent: "claude", Channel: "ch-alias", BaseURL: "https://relay.example/v1"}},
		{ManagedLauncher: proto.ManagedLauncher{Name: "relay-codex", Agent: "codex", Channel: "ch-alias", BaseURL: "https://relay.example/v1"}},
	}); err != nil {
		t.Fatal(err)
	}
	t1 := time.Now().UTC().Add(-5 * time.Minute)
	t2 := time.Now().UTC()
	reset := t2.Add(time.Hour)
	s.health.Mu.Lock()
	s.HealthLoadLocked(ctx)
	s.health.QuotaLimits[AccountQuotaKey{Machine: "server", Scope: "claude:x", Model: "provider/model-a"}] = AccountQuotaLimit{
		AccountQuotaKey: AccountQuotaKey{Machine: "server", Scope: "claude:x", Model: "provider/model-a"},
		Launcher:        "relay-a", At: t1, Reset: reset, Error: "429",
	}
	s.health.Mu.Unlock()

	// relay-b probing OK with alias "opus" recovers and prunes relay-a's "provider/model-a" limit (P2-1).
	s.RecordHealth(ctx, "server", "relay-b", HealthResult{Ok: true, Agent: "claude", Model: "opus", Scope: "", Source: HealthSourceCheck, At: t2})
	if _, limits := s.QuotaLimitSnapshot(ctx); len(limits) != 0 {
		t.Fatalf("expected relay-b opus probe to prune relay-a provider/model-a, got %+v", limits)
	}

	// QuotaRecoveredForSession: newer HealthOK clears idle 429 session; AGY ModelSucceededAt clears AGY session (P1-2).
	sess := proto.Session{
		SessionID: "s1", Launcher: "relay-a", Agent: "claude", Model: "provider/model-a",
		UpdatedAt: t1, TurnErrorKind: proto.TurnErrorUsageLimit, TurnError: "429", TurnErrorResetsAt: &reset,
	}
	sess.SetQuotaScope("claude:x")
	recs, _ := s.QuotaLimitSnapshot(ctx)
	if len(recs) == 0 || !s.QuotaRecoveredForSession(ctx, recs[0], sess, true) {
		t.Fatalf("expected relay-b HealthOK to recover relay-a idle 429 session: recs=%+v", recs)
	}
	agySess := proto.Session{
		SessionID: "s-agy", Launcher: "agy", Agent: "agy", Model: "gemini-pro",
		UpdatedAt: t1, TurnErrorKind: proto.TurnErrorUsageLimit, TurnError: "quota", TurnErrorResetsAt: &reset,
	}
	agyHealth := LauncherHealth{
		Machine: "server", Launcher: "agy", Agent: "agy", State: HealthFailing, Kind: ErrKindUsageLimit,
		ModelSucceededAt: map[string]time.Time{"model:gemini-pro": t2},
	}
	if !s.QuotaRecoveredForSession(ctx, agyHealth, agySess, true) {
		t.Fatal("expected AGY ModelSucceededAt to recover older AGY 429 session")
	}
	// ResolveHealthChannel isolates protocols on the same managed channel.
	chA, _ := s.ResolveHealthChannel(ctx, "server", "relay-a")
	chB, _ := s.ResolveHealthChannel(ctx, "server", "relay-b")
	chCodex, _ := s.ResolveHealthChannel(ctx, "server", "relay-codex")
	if chA != chB || chA == chCodex {
		t.Fatalf("ResolveHealthChannel mismatch: a=%q b=%q codex=%q", chA, chB, chCodex)
	}

	// LauncherQuotaScope is strictly cache-only (0 launchers.list RPCs on cold cache, P2-5).
	f.launcherList = []proto.Launcher{{Name: "claude", Agent: "claude", QuotaScope: "from-rpc"}}
	before := countLauncherListRPCsL2(f, "server")
	if got := s.LauncherQuotaScope(ctx, "server", "claude"); got != "" {
		t.Fatalf("cold cache LauncherQuotaScope = %q, want empty without RPC", got)
	}
	if after := countLauncherListRPCsL2(f, "server"); after != before {
		t.Fatalf("LauncherQuotaScope triggered %d launchers.list RPC(s)", after-before)
	}
	raw, _ := json.Marshal(MachineLauncherListing{Launchers: []proto.LauncherEnvelope{{Name: "claude", Agent: "claude", QuotaScope: "from-cache"}}})
	s.models.LauncherLists.Seed(launcherlist.KeyOf("server", ""), raw, time.Now(), s.DeviceConnectedAt("server"))
	if got := s.LauncherQuotaScope(ctx, "server", "claude"); got != "from-cache" {
		t.Fatalf("warm cache LauncherQuotaScope = %q, want from-cache", got)
	}
	if after := countLauncherListRPCsL2(f, "server"); after != before {
		t.Fatalf("warm LauncherQuotaScope triggered %d launchers.list RPC(s)", after-before)
	}
}
