package models

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTierDispatchMatchesAccountInsteadOfLauncherName(t *testing.T) {
	s, f := pickerServiceL2(t, map[string]ModelTier{"dev": {Candidates: []TierCandidate{
		{Launcher: "first-account"}, {Launcher: "second-account"},
	}}})
	f.launcherList = append(f.launcherList,
		proto.Launcher{Name: "first-account", Agent: "codex", QuotaScope: "account-a"},
		proto.Launcher{Name: "second-account", Agent: "codex", QuotaScope: "account-b"})
	d := newFleetDevsT5()
	d.add("server", "server")
	f.setDevsT5(d)
	ctx := context.Background()
	now := time.Now().UTC()
	limit := func(id, launcher, account string, reset time.Time) proto.Session {
		row := proto.Session{SessionID: id, Launcher: launcher, UpdatedAt: now.Add(-time.Minute),
			TurnError: "You've hit your usage limit.", TurnErrorKind: proto.TurnErrorUsageLimit, TurnErrorResetsAt: &reset}
		row.SetQuotaScope(account)
		return row
	}

	// A renamed alias still has the first account's limit. The same launcher name's older account
	// and an expired observation for the active second account cannot stop its dispatch.
	first := limit("first", "old-first-alias", "account-a", now.Add(3*time.Hour))
	stale := limit("stale", "second-account", "retired-account", now.Add(8*time.Hour))
	expired := limit("expired", "second-account", "account-b", now.Add(-time.Second))
	d.setSessions("server", []proto.Session{first, stale, expired})
	pick, err := s.PickTierCandidate(ctx, "dev", TierFacts{Machine: "server", TaskDispatch: true})
	if err != nil || pick.Tier.Launcher != "second-account" || pick.Checks[0].Available || !pick.Checks[1].Available {
		t.Fatalf("pick with one account exhausted: %+v, %v", pick, err)
	}
	d.setSessions("server", nil)
	pick, err = s.PickTierCandidate(ctx, "dev", TierFacts{Machine: "server", TaskDispatch: true})
	if err != nil || pick.Tier.Launcher != "second-account" {
		t.Fatalf("closing the exhausted session released its account: %+v, %v", pick, err)
	}
	d.setSessions("server", []proto.Session{limit("second", "second-account", "account-b", now.Add(time.Hour))})
	pick, err = s.PickTierCandidate(ctx, "dev", TierFacts{Machine: "server", TaskDispatch: true})
	if err != nil || !pick.QuotaBlocked {
		t.Fatalf("all accounts exhausted: %+v, %v", pick, err)
	}
	if text, _ := pick.QuotaExplanation(i18n.En, now); !strings.Contains(text, "1 hr") || strings.Contains(text, "3 hr") {
		t.Fatalf("wrong earliest recovery: %q", text)
	}
}

func TestTierQuotaDoesNotReuseAProbeFromAnotherAccount(t *testing.T) {
	ctx := context.Background()
	s, _ := pickerServiceL2(t, map[string]ModelTier{})
	reset := time.Now().Add(time.Hour)
	s.RecordHealth(ctx, "server", "same-launcher", HealthResult{
		Source: HealthSourceCheck, Scope: "account-a", Kind: ErrKindUsageLimit, Err: "usage limit reached", ResetsAt: &reset,
	})
	if _, limited := s.CandidateLauncherHealth(ctx, "server", "same-launcher", "account-a"); !limited {
		t.Fatal("the account with the failing check is still eligible")
	}
	if _, limited := s.CandidateLauncherHealth(ctx, "server", "same-launcher", "account-b"); limited {
		t.Fatal("the same launcher's other account inherited a failing check")
	}
}

func TestScopedCandidateIsNotExcludedByProviderWideHeadroom(t *testing.T) {
	s, _ := pickerServiceL2(t, map[string]ModelTier{})
	ctx := context.Background()
	now := time.Now()
	s.RecordHealth(ctx, "server", "codex", HealthResult{Ok: true, Agent: "codex", Source: HealthSourceCheck})
	accounts := []proto.UsageAccount{{Provider: "codex", SampledAt: now, Windows: []proto.UsageWindow{
		paceAt(now, "5h", 300, time.Hour, 100, ""),
	}}}
	candidate := TierCandidate{Launcher: "codex"}
	unscoped := s.DispatchHeadroom(ctx, candidate, "", accounts, "server", now, CandidatePolicyOrdered)
	if !unscoped.Known || unscoped.H != 0 {
		t.Fatalf("fixture did not report exhausted provider headroom: %+v", unscoped)
	}
	if scoped := s.DispatchHeadroom(ctx, candidate, "account-b", accounts, "server", now, CandidatePolicyOrdered); scoped.Known {
		t.Fatalf("provider aggregate was applied to a known account: %+v", scoped)
	}
}

func TestDispatchHeadroomSelectsLocalProfile(t *testing.T) {
	s, _ := pickerServiceL2(t, nil)
	ctx := context.Background()
	now := time.Now()
	s.RecordHealth(ctx, "server", "work", HealthResult{Ok: true, Agent: "codex", Source: HealthSourceCheck})
	accounts := []proto.UsageAccount{
		{Local: true, Origin: "server/source/first", Provider: "codex", Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 100, "")}},
		{Local: true, Origin: "server/source/second", Provider: "codex", Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 5, "")}},
	}
	for _, tc := range []struct {
		scope   string
		known   bool
		percent float64
	}{
		{"codex:first", true, 0}, {"codex:second", true, 80}, {"codex:other", false, 0}, {"", false, 0},
	} {
		h := s.DispatchHeadroom(ctx, TierCandidate{Launcher: "work"}, tc.scope, accounts, "server", now, CandidatePolicyOrdered)
		if h.Known != tc.known || h.Percent != tc.percent {
			t.Errorf("scope %q: got %+v, want known=%v percent=%g", tc.scope, h, tc.known, tc.percent)
		}
	}
}

func TestGatewayQuotaTierDispatch(t *testing.T) {
	for _, scope := range []string{"account-a", ""} {
		t.Run("scope="+scope, func(t *testing.T) {
			ctx := t.Context()
			f := newFakeHub().withMachine()
			f.ownModels = true
			withRootHostL2(f)
			s := newTestService(t, f)
			putTierProfilesL3(t, s, "economy", map[string]ModelTier{"dev": {Candidates: []TierCandidate{
				{Launcher: "gateway", Model: "opus"}, {Launcher: "gateway", Model: "sonnet"},
			}}}, nil)
			f.launcherList = append(f.launcherList, proto.Launcher{Name: "gateway", Agent: "claude", QuotaScope: scope})
			d := newFleetDevsT5()
			d.add("server", "server")
			f.setDevsT5(d)
			now := time.Now().UTC()
			reset := now.Add(time.Hour).Truncate(time.Minute)
			row := proto.Session{SessionID: "limited", Launcher: "gateway", Agent: "claude", Model: "opus", UpdatedAt: now,
				TurnError: "API Error: Request rejected (429) · upstream account quota usage limit has been reached; an account becomes available again at " + reset.Format("2006-01-02 15:04") + " UTC (in 60m)", TurnErrorKind: proto.TurnErrorUsageLimit, TurnErrorResetsAt: &reset}
			row.SetQuotaScope(scope)
			check := func(stage string) {
				pick, err := s.PickTierCandidate(ctx, "dev", TierFacts{Machine: "server", TaskDispatch: true})
				if err != nil || pick.QuotaBlocked || pick.Tier.Model != "sonnet" || len(pick.Checks) != 2 || pick.Checks[0].Available || !pick.Checks[0].QuotaReset.Equal(reset) || !pick.Checks[1].Available {
					t.Errorf("%s: want opus blocked until %v and sonnet dispatched, got model=%s blocked=%v checks=%+v", stage, reset, pick.Tier.Model, pick.QuotaBlocked, pick.Checks)
				}
			}
			d.setSessions("server", []proto.Session{row})
			check("cached session")
			d.setSessions("server", nil)
			reload := func() {
				s.health.Mu.Lock()
				s.health.Loaded = false
				s.health.Mu.Unlock()
			}
			reload()
			check("reload")
			s.RecordLauncherSessionLimit(ctx, "server", row)
			reload()
			check("record and reload")
			if _, blocked := s.ModelQuotaUnavailable(ctx, "server", "gateway", "opus"); !blocked {
				t.Error("explicit start lost the limited model")
			}
			if _, blocked := s.ModelQuotaUnavailable(ctx, "server", "gateway", "sonnet"); blocked {
				t.Error("explicit start blocked the other model")
			}
			if _, limits := s.LauncherHealthSnapshot(ctx); len(limits) != 0 {
				t.Error("model limit reported as account-wide")
			}
			s.RecordHealth(ctx, "server", "gateway", HealthResult{Ok: true, Agent: "claude", Model: "sonnet", Scope: scope, Source: HealthSourceCheck})
			check("other model succeeded")
			s.RecordHealth(ctx, "server", "gateway", HealthResult{NotLoggedIn: true, Agent: "claude", Scope: scope, Source: HealthSourceCheck, Err: "not logged in"})
			s.RecordLauncherSessionLimit(ctx, "server", row)
			if h, bad := s.CandidateLauncherHealth(ctx, "server", "gateway", scope); !bad || h.Kind != ErrKindAuth {
				t.Errorf("sign-in fault masked: %+v", h)
			}
			s.RecordHealth(ctx, "server", "gateway", HealthResult{Ok: true, Agent: "claude", Model: "sonnet", Scope: scope, Source: HealthSourceCheck})
			shared := row
			shared.UpdatedAt = time.Now()
			shared.TurnError = "You've hit your session limit."
			earlier := now.Add(30 * time.Minute)
			shared.TurnErrorResetsAt = &earlier
			s.RecordLauncherSessionLimit(ctx, "server", shared)
			s.RecordLauncherSessionLimit(ctx, "server", row)
			reload()
			if got := s.TaskQuotaCheck(ctx, "server", "gateway", "sonnet"); got.Available || !got.QuotaReset.Equal(earlier) {
				t.Errorf("shared quota lost: %+v", got)
			}
		})
	}
}

func TestGatewayQuotaBeforeDispatch(t *testing.T) {
	ctx := t.Context()
	const limited = "claude-haiku-5-5"
	const other = "claude-opus-5-5"
	s, f := pickerServiceL2(t, map[string]ModelTier{"dev": {Candidates: []TierCandidate{
		{Launcher: "gateway", Model: limited}, {Launcher: "gateway", Model: other},
	}}})
	f.launcherList = append(f.launcherList, proto.Launcher{Name: "gateway", Agent: "claude", QuotaScope: "account-a"})
	d := newFleetDevsT5()
	d.add("server", "server")
	f.setDevsT5(d)
	now := time.Now().UTC()
	reset := now.Add(time.Hour).Truncate(time.Minute)
	row := proto.Session{SessionID: "limited", Launcher: "gateway", Agent: "claude", Model: limited, UpdatedAt: now,
		TurnError: "API Error: Request rejected (429) · upstream account quota usage limit has been reached; an account becomes available again at " + reset.Format("15:04") + " UTC (in 60m)", TurnErrorKind: proto.TurnErrorUsageLimit, TurnErrorResetsAt: &reset}
	row.SetQuotaScope("account-a")
	d.setSessions("server", []proto.Session{row})
	if _, blocked := s.ModelQuotaUnavailable(ctx, "server", "gateway", limited); !blocked {
		t.Error("explicit start ignored the cached session before tier dispatch")
	}
	if _, blocked := s.ModelQuotaUnavailable(ctx, "server", "gateway", other); blocked {
		t.Error("explicit start blocked the configured alternative")
	}
	pick, err := s.PickTierCandidate(ctx, "dev", TierFacts{Machine: "server", TaskDispatch: true})
	if err != nil || pick.QuotaBlocked || pick.Tier.Model != other || len(pick.Checks) != 2 || pick.Checks[0].Available || !pick.Checks[0].QuotaReset.Equal(reset) || !pick.Checks[1].Available {
		t.Fatalf("preset disagrees with explicit starts: %+v, %v", pick, err)
	}
	s.RecordLauncherSessionLimit(ctx, "server", row)
	for _, model := range []string{limited, other, ""} {
		if _, blocked := s.FallbackRestoreBlocked(ctx, "server", "gateway", model); blocked != (model == limited) {
			t.Errorf("restore %q blocked=%v", model, blocked)
		}
	}
	if _, blocked := s.candidateHealth(ctx, "server", "alias", "account-a", limited); !blocked {
		t.Error("alias lost the model limit")
	}
	if _, blocked := s.candidateHealth(ctx, "server", "gateway", "account-b", limited); blocked {
		t.Error("another account inherited the model limit")
	}
}

func TestGatewayQuotaUnknownAndExpired(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC()
	for _, scope := range []string{"account-a", ""} {
		s, f := pickerServiceL2(t, map[string]ModelTier{})
		f.launcherList = append(f.launcherList, proto.Launcher{Name: "gateway", Agent: "claude", QuotaScope: scope})
		reset := now.Add(-time.Minute)
		row := proto.Session{SessionID: "limited", Launcher: "gateway", Agent: "claude", Model: "opus", UpdatedAt: now.Add(-time.Hour),
			TurnError: "Request rejected (429) · upstream account quota usage limit has been reached; an account becomes available again at " + reset.Format("15:04") + " UTC (in 1h)", TurnErrorKind: proto.TurnErrorUsageLimit, TurnErrorResetsAt: &reset}
		row.SetQuotaScope(scope)
		s.RecordLauncherSessionLimit(ctx, "server", row)
		if _, blocked := s.candidateHealth(ctx, "server", "gateway", scope, "opus"); blocked {
			t.Errorf("expired limit held scope %q", scope)
		}
		if _, blocked := s.ModelQuotaUnavailable(ctx, "server", "gateway", "opus"); blocked {
			t.Errorf("explicit start kept expired limit for %q", scope)
		}
		reset = now.Add(time.Hour)
		row.Model = " "
		row.TurnError = "Request rejected (429) · upstream account quota usage limit has been reached; an account becomes available again at " + reset.Format("15:04") + " UTC (in 1h)"
		s.RecordLauncherSessionLimit(ctx, "server", row)
		if _, blocked := s.candidateHealth(ctx, "server", "gateway", scope, "sonnet"); !blocked {
			t.Errorf("unattributed limit lost for scope %q", scope)
		}
		if _, blocked := s.ModelQuotaUnavailable(ctx, "server", "gateway", "sonnet"); !blocked {
			t.Errorf("explicit start lost unattributed limit for %q", scope)
		}
	}
}

func TestGatewayQuotaLegacyStore(t *testing.T) {
	ctx := t.Context()
	s, f := pickerServiceL2(t, map[string]ModelTier{})
	f.launcherList = append(f.launcherList, proto.Launcher{Name: "gateway", Agent: "claude", QuotaScope: "account-a"}, proto.Launcher{Name: "expired", Agent: "claude", QuotaScope: "account-b"})
	now := time.Now()
	legacy := HealthStore{QuotaLimits: []AccountQuotaLimit{
		{AccountQuotaKey: AccountQuotaKey{Machine: "server", Scope: "account-a"}, Launcher: "gateway", At: now, Reset: now.Add(time.Hour), Error: "You've hit your session limit."},
		{AccountQuotaKey: AccountQuotaKey{Machine: "server", Scope: "account-b"}, Launcher: "gateway", At: now.Add(-time.Hour), Reset: now.Add(-time.Minute), Error: "You've hit your session limit."},
	}}
	if err := s.host.Store().PutSetting(ctx, LaunchersHealthKey, legacy); err != nil {
		t.Fatal(err)
	}
	s.health.Mu.Lock()
	s.health.Loaded = false
	s.health.Mu.Unlock()
	for _, model := range []string{"opus", "sonnet"} {
		if _, blocked := s.ModelQuotaUnavailable(ctx, "server", "gateway", model); !blocked {
			t.Errorf("explicit start lost legacy limit for %s", model)
		}
		if _, blocked := s.ModelQuotaUnavailable(ctx, "server", "expired", model); blocked {
			t.Errorf("explicit start kept expired legacy limit for %s", model)
		}
		if _, blocked := s.candidateHealth(ctx, "server", "gateway", "account-a", model); !blocked {
			t.Errorf("legacy shared limit lost for %s", model)
		}
		if _, blocked := s.candidateHealth(ctx, "server", "gateway", "account-b", model); blocked {
			t.Errorf("expired legacy limit held %s", model)
		}
	}
}

func TestTaskQuotaBlockAndSingleCandidateTierAllowCodexWithCredits(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC()
	weekReset := now.Add(48 * time.Hour)

	setup := func(creditsAvailable bool) *Component {
		s, f := pickerServiceL2(t, map[string]ModelTier{
			"dev": {Candidates: []TierCandidate{{Launcher: "codex"}}},
		})
		f.launcherList = append(f.launcherList, proto.Launcher{Name: "codex", Agent: "codex", QuotaScope: "codex:home-a"})
		d := newFleetDevsT5()
		d.add("server", "server")
		d.accounts = []proto.UsageAccount{{
			ID:               "codex-local",
			Provider:         "codex",
			Name:             "Codex Pro",
			Plan:             "pro",
			Local:            true,
			Origin:           "server/source/home-a",
			CreditsAvailable: creditsAvailable,
			SampledAt:        now,
			Windows:          []proto.UsageWindow{{Label: "7d", WindowMinutes: 10080, UsedPercent: 100, ResetsAt: &weekReset}},
		}}
		f.setDevsT5(d)
		return s
	}

	sWithCredits := setup(true)
	if block := sWithCredits.TaskQuotaBlock(ctx, "server", "codex", ""); block != nil {
		t.Fatalf("TaskQuotaBlock blocked Codex despite CreditsAvailable=true: %+v", block)
	}
	pick, err := sWithCredits.PickTierCandidate(ctx, "dev", TierFacts{Machine: "server", TaskDispatch: true})
	if err != nil || pick.QuotaBlocked || pick.QuotaNote != "" {
		t.Fatalf("PickTierCandidate blocked Codex despite CreditsAvailable=true: pick=%+v err=%v", pick, err)
	}

	sNoCredits := setup(false)
	block := sNoCredits.TaskQuotaBlock(ctx, "server", "codex", "")
	if block == nil || !block.QuotaBlocked || block.QuotaNote == "" {
		t.Fatalf("TaskQuotaBlock must still block 100%% Codex without credits: %+v", block)
	}
	pickBlocked, err := sNoCredits.PickTierCandidate(ctx, "dev", TierFacts{Machine: "server", TaskDispatch: true})
	if err != nil || !pickBlocked.QuotaBlocked || pickBlocked.QuotaNote == "" {
		t.Fatalf("PickTierCandidate must still block 100%% Codex without credits: pick=%+v err=%v", pickBlocked, err)
	}
}
