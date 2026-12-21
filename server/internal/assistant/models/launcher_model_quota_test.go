package models

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAGYQuotaIsModelScopedAndSuccessCorrectsItsOwnModel(t *testing.T) {
	s, _ := launcherHealthHub(t)
	ctx := context.Background()
	reset := time.Now().Add(48 * time.Hour)
	failed := HealthResult{Agent: "agy", Model: "gemini-4-carbon", Err: "Individual quota reached. Resets in 48h.", Kind: ErrKindUsageLimit, ResetsAt: &reset, Source: HealthSourceSession}
	s.RecordHealth(ctx, "l4", "agy", failed)
	if _, bad := s.LauncherUnusable(ctx, "l4", "agy"); bad {
		t.Fatal("one model disabled all AGY")
	}
	h := healthState(s, "l4", "agy")
	if _, bad := h.AgyModelQuota("gemini-4-carbon"); !bad {
		t.Fatal("exhausted model not blocked")
	}
	if _, bad := h.AgyModelQuota("gemini-4-neon-high"); bad {
		t.Fatal("healthy model blocked")
	}
	view, _ := s.LauncherModelQuotaView(ctx, "l4", "agy", proto.LauncherModels{Models: []proto.AgentModel{{ID: "gemini-4-carbon"}, {ID: "gemini-4-neon-high"}}})
	if len(view) != 1 || view["gemini-4-carbon"] == nil || !view["gemini-4-carbon"].Equal(reset) {
		t.Fatalf("wrong model projection: %+v", view)
	}
	beforeOtherSuccess := h.CheckedAt
	s.RecordHealth(ctx, "l4", "agy", HealthResult{Ok: true, Agent: "agy", Model: "gemini-4-neon-high", Source: HealthSourceCheck})
	h = healthState(s, "l4", "agy")
	if !h.CheckedAt.Equal(beforeOtherSuccess) {
		t.Fatal("another model success postponed recovery of the exhausted model")
	}
	if _, bad := h.AgyModelQuota("gemini-4-carbon"); !bad {
		t.Fatal("another model success erased exhausted tier")
	}
	s.RecordHealth(ctx, "l4", "agy", HealthResult{Ok: true, Agent: "agy", Model: "gemini-4-carbon", Source: HealthSourceCheck})
	if h = healthState(s, "l4", "agy"); h.State != HealthOK || len(h.LimitModels) != 0 {
		t.Fatalf("own success did not recover: %+v", h)
	}
}

func TestAGYUnknownModelAndEstimatedResetNeverDisableOtherModels(t *testing.T) {
	s, _ := launcherHealthHub(t)
	ctx := context.Background()
	reset := time.Now().Add(time.Hour)
	s.RecordHealth(ctx, "l4", "agy", HealthResult{Kind: ErrKindUsageLimit, Err: "usage limit reached", ResetsAt: &reset})
	if _, bad := s.LauncherUnusable(ctx, "l4", "agy"); bad {
		t.Fatal("unknown model disabled launcher")
	}
	h := healthState(s, "l4", "agy")
	if _, bad := h.AgyModelQuota("gemini-4-neon-high"); bad {
		t.Fatal("unknown evidence guessed a model")
	}
	h.LimitModels = []string{"model:gemini-4-carbon"}
	past := time.Now().Add(-time.Minute)
	h.ResetsAt = &past
	h.LimitResets = map[string]time.Time{"model:gemini-4-carbon": past}
	if _, bad := h.AgyModelQuota("gemini-4-carbon"); !bad {
		t.Fatal("an estimated reset incorrectly proved recovery")
	}
}

func TestAGYSessionQuotaKeepsModelAndDoesNotPoisonAccount(t *testing.T) {
	s, _ := launcherHealthHub(t)
	reset := time.Now().Add(time.Hour)
	sess := proto.Session{Launcher: "agy", Agent: "agy", Model: "gemini-4-carbon", UpdatedAt: time.Now(), TurnErrorKind: proto.TurnErrorUsageLimit, TurnError: "Individual quota reached. Resets in 1h.", TurnErrorResetsAt: &reset}
	s.RecordLauncherSessionLimit(context.Background(), "l4", sess)
	h := healthState(s, "l4", "agy")
	if _, bad := h.AgyModelQuota(sess.Model); !bad {
		t.Fatal("session lost failed model")
	}
	if _, bad := s.LauncherUnusable(context.Background(), "l4", "agy"); bad {
		t.Fatal("session disabled launcher")
	}
}

func TestAgyProfileQuotaSurvivesMixedScopeProbeAndReplay(t *testing.T) {
	component, _ := launcherHealthHub(t)
	ctx := t.Context()
	const launcher, scope = "agy@work", "agy-profile:work"
	legacy := proto.RuntimeQuotaScope("agy", "agy")
	now := time.Now().UTC()
	reset := now.Add(time.Hour)
	limited := proto.Session{Agent: "agy", Launcher: launcher, Model: "carbon", UpdatedAt: now.Add(-time.Minute),
		TurnErrorKind: proto.TurnErrorUsageLimit, TurnError: "Individual quota reached.", TurnErrorResetsAt: &reset}
	limited.SetQuotaScope(legacy)
	component.RecordLauncherSessionLimit(ctx, "l4", limited)
	limited.Model = "neon"
	limited.SetQuotaScope(scope)
	component.RecordLauncherSessionLimit(ctx, "l4", limited)
	component.RecordHealth(ctx, "l4", launcher, HealthResult{Agent: "agy", Model: "carbon", Scope: scope, Ok: true, Source: HealthSourceCheck})
	component.health.Mu.Lock()
	component.health.Loaded = false
	component.health.Mu.Unlock()
	limited.SetQuotaScope(legacy)
	component.RecordLauncherSessionLimit(ctx, "l4", limited)
	limited.Model = "carbon"
	component.RecordLauncherSessionLimit(ctx, "l4", limited)
	health := healthState(component, "l4", launcher)
	if _, blocked := health.AgyModelQuota("carbon"); blocked {
		t.Fatal("probe did not recover carbon")
	}
	if _, blocked := health.AgyModelQuota("neon"); !blocked || health.QuotaScope != scope || len(health.ModelCooldowns) != 1 {
		t.Fatalf("lost independent cooldown: %+v", health)
	}
	for _, model := range []string{"carbon", "neon"} {
		component.RecordModelCapacityCooldown(ctx, "l4", launcher, legacy, model, model, "no capacity", now)
	}
	component.ClearModelCapacityCooldown(ctx, "l4", launcher, scope, "carbon", now)
	if _, cooling := component.ModelCapacityCooldown(ctx, "l4", launcher, scope, "neon", now); !cooling {
		t.Fatal("probe cleared another model's capacity cooldown")
	}
	if _, cooling := component.ModelCapacityCooldown(ctx, "l4", launcher, legacy, "carbon", now); cooling {
		t.Fatal("probe did not clear the legacy capacity cooldown")
	}
}

func TestAgyProfileReplayUsesEachModelsLastSuccess(t *testing.T) {
	component, _ := launcherHealthHub(t)
	ctx := t.Context()
	const launcher = "agy@work"
	now := time.Now().UTC()
	limited := proto.Session{Agent: "agy", Launcher: launcher, Model: "carbon", UpdatedAt: now.Add(-4 * time.Minute),
		TurnErrorKind: proto.TurnErrorUsageLimit, TurnError: "Individual quota reached."}
	component.RecordLauncherSessionLimit(ctx, "l4", limited)
	component.RecordHealth(ctx, "l4", launcher, HealthResult{Agent: "agy", Model: "CARBON", Ok: true,
		Source: HealthSourceCheck, At: now.Add(-3 * time.Minute)})
	sibling := limited
	sibling.Model, sibling.UpdatedAt = "neon", now.Add(-time.Minute)
	component.RecordLauncherSessionLimit(ctx, "l4", sibling)
	component.health.Mu.Lock()
	component.health.Loaded = false
	component.health.Mu.Unlock()
	component.RecordLauncherSessionLimit(ctx, "l4", limited)
	if _, blocked := healthState(component, "l4", launcher).AgyModelQuota(limited.Model); blocked {
		t.Fatal("pre-recovery replay revived the cleared limit")
	}
	limited.UpdatedAt = now.Add(-2 * time.Minute)
	component.RecordLauncherSessionLimit(ctx, "l4", limited)
	health := healthState(component, "l4", launcher)
	for _, session := range []proto.Session{limited, sibling} {
		if _, blocked := health.AgyModelQuota(session.Model); !blocked ||
			!health.ModelCooldowns["model:"+session.Model].CheckedAt.Equal(session.UpdatedAt) {
			t.Errorf("lost %s quota from %v: %+v", session.Model, session.UpdatedAt, health)
		}
	}
}

func TestAgyProfileCatalogReadsPendingSessionQuota(t *testing.T) {
	s, fixture := launcherHealthHub(t)
	devices := newFleetDevsT5()
	devices.add("l4", "l4")
	fixture.setDevsT5(devices)
	failed := proto.Session{
		SessionID: "limited", Launcher: "agy@work", Model: "gemini-4-carbon", UpdatedAt: time.Now(),
		TurnErrorKind: proto.TurnErrorUsageLimit, TurnError: "Individual quota reached. Resets in 1h.",
	}
	failed.SetQuotaScope(proto.AgyProfileUsageSource("work"))
	devices.setSessions("l4", []proto.Session{failed})
	catalog := proto.LauncherModels{Agent: "agy", Models: []proto.AgentModel{{ID: failed.Model}, {ID: "gemini-4-neon-high"}}}
	work, _ := s.LauncherModelQuotaView(t.Context(), "l4", "agy@work", catalog)
	if _, blocked := work[failed.Model]; len(work) != 1 || !blocked {
		t.Fatalf("work model limits = %v, want only %s", work, failed.Model)
	}
	if alt, _ := s.LauncherModelQuotaView(t.Context(), "l4", "agy@alt", catalog); len(alt) != 0 {
		t.Fatalf("work session affected alt model limits: %v", alt)
	}
}

func TestAGYModelQuotaAdmissionAndSettledReply(t *testing.T) {
	s, f := launcherHealthHub(t)
	f.launcherList = append(f.launcherList, agyRuntimeLauncher)
	ctx := context.Background()
	reset := time.Now().Add(time.Hour)
	s.RecordHealth(ctx, "l4", "agy", HealthResult{Agent: "agy", Model: "gemini-4-carbon", Kind: ErrKindUsageLimit, Err: "usage limit reached", ResetsAt: &reset, Source: HealthSourceSession})
	avail := s.AvailabilityOn("l4")
	if got := avail.CheckQuota(ctx, "agy", "gemini-4-carbon"); got.Available || !got.Reset.IsZero() {
		t.Fatal("exhausted model admitted or estimate leaked into dispatch decisions")
	}
	if got := avail.CheckQuota(ctx, "agy", "gemini-4-neon-high"); !got.Available {
		t.Fatalf("healthy model refused: %+v", got)
	}
	d := newFleetDevsT5()
	d.add("l4", "l4")
	f.setDevsT5(d)
	d.setSessions("l4", []proto.Session{{SessionID: "reply", Launcher: "agy", Agent: "agy", Model: "gemini-4-carbon", Status: proto.StatusIdle, LastText: "Ready", UpdatedAt: time.Now().Add(time.Second)}})
	s.LauncherLimitTurnSettled(ctx, "l4", "reply")
	if h := healthState(s, "l4", "agy"); h.State != HealthOK {
		t.Fatalf("successful settled reply did not recover: %+v", h)
	}
}

func TestAGYQuotaProbeRequestsTheFailedModel(t *testing.T) {
	s, f := launcherHealthHub(t)
	reset := time.Now().Add(time.Hour)
	s.RecordHealth(t.Context(), "l4", "agy", HealthResult{Agent: "agy", Model: "gemini-4-carbon", Kind: ErrKindUsageLimit, Err: "usage limit reached", ResetsAt: &reset, Source: HealthSourceSession})
	f.answerNode(assistantwire.DeviceLaunchersCheck, func(_ string, raw json.RawMessage) (any, error) {
		var p struct {
			Model string `json:"model"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatal(err)
		}
		if p.Model != "gemini-4-carbon" {
			t.Fatalf("probe requested %q instead of the exhausted model", p.Model)
		}
		return proto.LauncherCheck{OK: true, Agent: "agy", Model: p.Model}, nil
	})
	result, ok := s.ProbeLauncherHealth(t.Context(), "l4", "agy")
	if !ok || !result.Ok {
		t.Fatal("probe failed")
	}
	s.RecordHealth(t.Context(), "l4", "agy", result)
	if h := healthState(s, "l4", "agy"); h.State != HealthOK {
		t.Fatalf("probe did not recover its model: %+v", h)
	}
}

func TestAGYSettledDoneReplyRecoversAndScopeMismatchPreservesOtherExhaustedModels(t *testing.T) {
	s, f := launcherHealthHub(t)
	ctx := context.Background()
	d := newFleetDevsT5()
	d.add("l4", "l4")
	f.setDevsT5(d)

	scope := proto.RuntimeQuotaScope("agy", "agy")
	reset := time.Now().Add(time.Hour)
	s.RecordHealth(ctx, "l4", "agy", HealthResult{
		Agent:    "agy",
		Model:    "gemini-4-carbon",
		Kind:     ErrKindUsageLimit,
		Err:      "Individual quota reached. Resets in 1h.",
		ResetsAt: &reset,
		Scope:    scope,
		Source:   HealthSourceSession,
	})

	// 1. An unrelated healthy AGY reply (empty QuotaScope, matching runtimes_events.go on non-limited sessions)
	// must NOT wipe gemini-4-carbon's exhaustion.
	d.setSessions("l4", []proto.Session{{
		SessionID: "other-healthy",
		Launcher:  "agy",
		Agent:     "agy",
		Model:     "gemini-4-neon-high",
		Status:    proto.StatusDone,
		LastText:  "Done on neon",
		UpdatedAt: time.Now().Add(time.Second),
	}})
	s.LauncherLimitTurnSettled(ctx, "l4", "other-healthy")
	if h := healthState(s, "l4", "agy"); h.State != HealthFailing {
		t.Fatalf("unrelated settled AGY reply cleared exhausted model: %+v", h)
	} else if _, blocked := h.AgyModelQuota("gemini-4-carbon"); !blocked {
		t.Fatalf("unrelated settled AGY reply erased gemini-4-carbon quota: %+v", h)
	}

	// Same via direct RecordHealth with empty scope (e.g., terminal probe/session on unrelated healthy model).
	s.RecordHealth(ctx, "l4", "agy", HealthResult{
		Ok:     true,
		Agent:  "agy",
		Model:  "gemini-4-neon-high",
		Scope:  "",
		Source: HealthSourceSession,
	})
	if h := healthState(s, "l4", "agy"); h.State != HealthFailing {
		t.Fatalf("empty-scope unrelated AGY success cleared exhausted model: %+v", h)
	} else if _, blocked := h.AgyModelQuota("gemini-4-carbon"); !blocked {
		t.Fatalf("empty-scope unrelated AGY success erased gemini-4-carbon quota: %+v", h)
	}

	// 2. A terminal AGY quota failure (empty Scope) on a second model must fold into the existing scoped record
	// rather than overwriting gemini-4-carbon or losing QuotaScope.
	s.RecordHealth(ctx, "l4", "agy", HealthResult{
		Agent:    "agy",
		Model:    "gemini-4-neon-high",
		Kind:     ErrKindUsageLimit,
		Err:      "Individual quota reached. Resets in 1h.",
		ResetsAt: &reset,
		Scope:    "",
		Source:   HealthSourceSession,
	})
	h := healthState(s, "l4", "agy")
	if _, blocked := h.AgyModelQuota("gemini-4-carbon"); !blocked {
		t.Fatalf("terminal empty-scope quota error overwrote gemini-4-carbon: %+v", h)
	}
	if _, blocked := h.AgyModelQuota("gemini-4-neon-high"); !blocked {
		t.Fatalf("terminal empty-scope quota error did not add gemini-4-neon-high: %+v", h)
	}
	if h.QuotaScope != scope {
		t.Fatalf("QuotaScope = %q, want preserved %q", h.QuotaScope, scope)
	}

	// 3. Real AGY completed turns emit StatusDone (not only StatusIdle) with empty QuotaScope; settling on each
	// exhausted model must clear that model (and only that model) until all are recovered.
	d.setSessions("l4", []proto.Session{{
		SessionID: "carbon-done",
		Launcher:  "agy",
		Agent:     "agy",
		Model:     "gemini-4-carbon",
		Status:    proto.StatusDone,
		LastText:  "Carbon reply complete",
		UpdatedAt: time.Now().Add(2 * time.Second),
	}})
	s.LauncherLimitTurnSettled(ctx, "l4", "carbon-done")
	h = healthState(s, "l4", "agy")
	if _, blocked := h.AgyModelQuota("gemini-4-carbon"); blocked {
		t.Fatalf("StatusDone reply on gemini-4-carbon did not clear its exhaustion: %+v", h)
	}
	if _, blocked := h.AgyModelQuota("gemini-4-neon-high"); !blocked {
		t.Fatalf("StatusDone reply on gemini-4-carbon cleared unrelated gemini-4-neon-high: %+v", h)
	}

	d.setSessions("l4", []proto.Session{{
		SessionID: "neon-done",
		Launcher:  "agy",
		Agent:     "agy",
		Model:     "gemini-4-neon-high",
		Status:    proto.StatusDone,
		LastText:  "Neon reply complete",
		UpdatedAt: time.Now().Add(3 * time.Second),
	}})
	s.LauncherLimitTurnSettled(ctx, "l4", "neon-done")
	if h = healthState(s, "l4", "agy"); h.State != HealthOK || len(h.LimitModels) != 0 {
		t.Fatalf("StatusDone reply on last exhausted model did not recover launcher: %+v", h)
	}
}

// #36260: native agy's model quota belongs to the account that used it up. When the launcher list advertises another
// account (another OAuth sign-in, or a Gemini API key instead of OAuth), the model is offered again, and the old turn
// that met the limit does not bring the block back; an unchanged account keeps it.
func TestAGYModelQuotaDroppedWhenNativeAccountChanges(t *testing.T) {
	oauth := proto.RuntimeAccountQuotaScope("agy", "agy", "oauth-account-a")
	for _, tc := range []struct{ name, next string }{
		{"another OAuth account", proto.RuntimeAccountQuotaScope("agy", "agy", "oauth-account-b")},
		{"Gemini API key", proto.RuntimeQuotaScope("agy", "agy")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := launcherHealthHub(t)
			ctx := context.Background()
			d := newFleetDevsT5()
			d.add("l4", "l4")
			f.setDevsT5(d)
			list := func(scope string) {
				t.Helper()
				f.launcherList = []proto.Launcher{{Name: "agy", Agent: "agy", Source: "agy", QuotaScope: scope}}
				s.InvalidateLauncherListCache("l4")
				if _, err := s.MachineLaunchers(ctx, "l4"); err != nil {
					t.Fatal(err)
				}
			}
			models := proto.LauncherModels{Agent: "agy", Models: []proto.AgentModel{{ID: "gemini-4-carbon"}, {ID: "gemini-4-neon-high"}}}
			blocked := func() bool {
				t.Helper()
				view, _ := s.LauncherModelQuotaView(ctx, "l4", "agy", models)
				_, admission := s.ModelQuotaUnavailable(ctx, "l4", "agy", "gemini-4-carbon")
				if (view["gemini-4-carbon"] != nil) != admission {
					t.Fatalf("view %v and admission %v disagree", view, admission)
				}
				return admission
			}

			reset := time.Now().Add(48 * time.Hour)
			old := proto.Session{SessionID: "old-turn", Launcher: "agy", Agent: "agy", Model: "gemini-4-carbon", Status: proto.StatusIdle,
				UpdatedAt: time.Now().Add(-time.Minute), TurnErrorKind: proto.TurnErrorUsageLimit,
				TurnError: "Individual quota reached. Resets in 48h.", TurnErrorResetsAt: &reset}
			old.SetQuotaScope(oauth)
			d.setSessions("l4", []proto.Session{old})
			list(oauth)
			s.RecordLauncherSessionLimit(ctx, "l4", old)
			if !blocked() {
				t.Fatal("the failed model is not blocked under its own account")
			}
			list(oauth) // the same account listed again: no change
			if !blocked() {
				t.Fatalf("an unchanged account dropped the block: %+v", healthState(s, "l4", "agy"))
			}

			list(tc.next)
			if blocked() {
				t.Fatalf("the previous account's block holds after the switch: %+v", healthState(s, "l4", "agy"))
			}
			if h := healthState(s, "l4", "agy"); h.State != HealthOK || len(h.LimitModels) != 0 || h.QuotaScope != tc.next {
				t.Fatalf("record after the switch: %+v", h)
			}
			// The old turn, read again with either label (the node relabels a republished session with the
			// scope in force), does not restore it.
			relabelled := old
			relabelled.SetQuotaScope(tc.next)
			for _, sess := range []proto.Session{old, relabelled} {
				d.setSessions("l4", []proto.Session{sess})
				s.RecordLauncherSessionLimit(ctx, "l4", sess)
				if blocked() {
					t.Fatalf("the old turn (scope %q) restored the block: %+v", sess.QuotaScope(), healthState(s, "l4", "agy"))
				}
			}

			// The new account meeting the limit itself is blocked again.
			fresh := relabelled
			fresh.SessionID, fresh.UpdatedAt = "new-turn", time.Now().Add(time.Second)
			d.setSessions("l4", []proto.Session{fresh})
			s.RecordLauncherSessionLimit(ctx, "l4", fresh)
			if !blocked() {
				t.Fatalf("the new account's own limit is not blocked: %+v", healthState(s, "l4", "agy"))
			}
		})
	}
}

// agyAccountFixture is a hub with one computer whose native agy launcher the tests sign in to other accounts: list
// lists it with scope (a fresh launchers.list), turn is an agy turn that met the quota of model at, labelled scope,
// and blocked reports whether model is out of the picker and of admission (which must agree).
type agyAccountFixture struct {
	t *testing.T
	s *Component
	d *fleetDevsT5
}

func newAGYAccountFixture(t *testing.T) agyAccountFixture {
	s, f := launcherHealthHub(t)
	d := newFleetDevsT5()
	d.add("l4", "l4")
	f.setDevsT5(d)
	return agyAccountFixture{t: t, s: s, d: d}
}

func (x agyAccountFixture) list(scope string) {
	x.t.Helper()
	x.s.host.(*serviceHost).launcherList = []proto.Launcher{{Name: "agy", Agent: "agy", Source: "agy", QuotaScope: scope}}
	x.s.InvalidateLauncherListCache("l4")
	if _, err := x.s.MachineLaunchers(context.Background(), "l4"); err != nil {
		x.t.Fatal(err)
	}
}

func (x agyAccountFixture) turn(id, model, scope string, at time.Time) proto.Session {
	reset := time.Now().Add(48 * time.Hour)
	sess := proto.Session{SessionID: id, Launcher: "agy", Agent: "agy", Model: model, Status: proto.StatusIdle, UpdatedAt: at,
		TurnErrorKind: proto.TurnErrorUsageLimit, TurnError: "Individual quota reached. Resets in 48h.", TurnErrorResetsAt: &reset}
	sess.SetQuotaScope(scope)
	return sess
}

// read records sess as the hub does when it reconciles the computer's sessions.
func (x agyAccountFixture) read(sess proto.Session) {
	x.d.setSessions("l4", []proto.Session{sess})
	x.s.RecordLauncherSessionLimit(context.Background(), "l4", sess)
}

func (x agyAccountFixture) blocked(model string) bool {
	x.t.Helper()
	ctx := context.Background()
	view, _ := x.s.LauncherModelQuotaView(ctx, "l4", "agy", proto.LauncherModels{Agent: "agy", Models: []proto.AgentModel{{ID: model}}})
	_, admission := x.s.ModelQuotaUnavailable(ctx, "l4", "agy", model)
	if (view[model] != nil) != admission {
		x.t.Fatalf("view %v and admission %v disagree on %s", view, admission, model)
	}
	return admission
}

// #36260 review: the node relabels a republished old turn with the account in force, and the hub may read it before
// it next lists the launcher. The record then carries the new scope, but the account it last knew is still the old
// one, so the listing still drops the old account's block.
func TestAGYAccountSwitchSeenAfterRelabelledOldTurn(t *testing.T) {
	a := proto.RuntimeAccountQuotaScope("agy", "agy", "oauth-account-a")
	b := proto.RuntimeAccountQuotaScope("agy", "agy", "oauth-account-b")
	for _, listedBefore := range []bool{true, false} {
		t.Run(map[bool]string{true: "listed before", false: "never listed"}[listedBefore], func(t *testing.T) {
			x := newAGYAccountFixture(t)
			if listedBefore {
				x.list(a)
			}
			old := x.turn("old-turn", "gemini-4-carbon", a, time.Now().Add(-time.Minute))
			x.read(old)
			if !x.blocked("gemini-4-carbon") {
				t.Fatal("the failed model is not blocked under its own account")
			}
			relabelled := old
			relabelled.SetQuotaScope(b)
			x.read(relabelled) // before the next listing
			x.list(b)
			if x.blocked("gemini-4-carbon") {
				t.Fatalf("the previous account's block holds after the switch: %+v", healthState(x.s, "l4", "agy"))
			}
			x.read(relabelled)
			if x.blocked("gemini-4-carbon") {
				t.Fatalf("the relabelled old turn restored the block: %+v", healthState(x.s, "l4", "agy"))
			}
		})
	}
}

// #36260 review: an account switch keeps each model's success time, so an old failed turn of a model that had
// already recovered stays superseded under the new account.
func TestAGYAccountSwitchKeepsRecoveredModelSuccess(t *testing.T) {
	a := proto.RuntimeAccountQuotaScope("agy", "agy", "oauth-account-a")
	b := proto.RuntimeAccountQuotaScope("agy", "agy", "oauth-account-b")
	x := newAGYAccountFixture(t)
	ctx := context.Background()
	x.list(a)
	neon := x.turn("neon-turn", "gemini-4-neon-high", a, time.Now().Add(-2*time.Minute))
	x.read(neon)
	recovered := time.Now().Add(-time.Minute).UTC()
	x.s.RecordHealth(ctx, "l4", "agy", HealthResult{Ok: true, Agent: "agy", Model: "gemini-4-neon-high", Scope: a, Source: HealthSourceCheck, At: recovered})
	x.read(x.turn("carbon-turn", "gemini-4-carbon", a, time.Now().Add(-30*time.Second)))
	if x.blocked("gemini-4-neon-high") || !x.blocked("gemini-4-carbon") {
		t.Fatalf("before the switch: %+v", healthState(x.s, "l4", "agy"))
	}
	x.list(b)
	if got := healthState(x.s, "l4", "agy").ModelSucceededAt["model:gemini-4-neon-high"]; !got.Equal(recovered) {
		t.Fatalf("the switch lost the recovered model's success time: %v, want %v", got, recovered)
	}
	relabelled := neon
	relabelled.SetQuotaScope(b)
	x.read(relabelled)
	if x.blocked("gemini-4-neon-high") {
		t.Fatalf("the recovered model's old failed turn blocks it under the new account: %+v", healthState(x.s, "l4", "agy"))
	}
}

// #36260 review: a healthy record follows each account change too, so switching back (A → B → A) does not hand
// autopull the first account's old turns as live limits (QuotaRecoveredForSession, read by FleetQuota).
func TestAGYAccountSwitchBackKeepsOldTurnsRecovered(t *testing.T) {
	a := proto.RuntimeAccountQuotaScope("agy", "agy", "oauth-account-a")
	b := proto.RuntimeAccountQuotaScope("agy", "agy", "oauth-account-b")
	x := newAGYAccountFixture(t)
	ctx := context.Background()
	x.list(a)
	old := x.turn("old-turn", "gemini-4-carbon", a, time.Now().Add(-time.Minute))
	x.read(old)
	x.list(b)
	if x.blocked("gemini-4-carbon") {
		t.Fatal("the switch to B kept A's block")
	}
	x.list(a) // the record is healthy now
	h := healthState(x.s, "l4", "agy")
	if h.QuotaScope != a {
		t.Fatalf("the healthy record did not follow the switch back: scope %q, want %q", h.QuotaScope, a)
	}
	if !x.s.QuotaRecoveredForSession(ctx, h, old, false) {
		t.Fatalf("A's old turn is a live limit again after switching back: %+v", h)
	}
	x.read(old)
	if x.blocked("gemini-4-carbon") {
		t.Fatalf("A's old turn restored the block after switching back: %+v", healthState(x.s, "l4", "agy"))
	}
}

// later returns a time after every time read before the call, whatever the clock's resolution.
func (x agyAccountFixture) later() time.Time {
	for was := time.Now(); ; {
		if now := time.Now(); now.After(was) {
			return now
		}
	}
}

// storedBeforeAccountFields puts the health records back as a hub from before #36298 stored them, with no account
// of their own, and has the hub load them again.
func (x agyAccountFixture) storedBeforeAccountFields() {
	x.t.Helper()
	ctx := context.Background()
	var stored map[string]any
	if found, err := x.s.host.Store().Setting(ctx, LaunchersHealthKey, &stored); err != nil || !found {
		x.t.Fatalf("stored health: found %v, %v", found, err)
	}
	records, _ := stored["records"].([]any)
	if len(records) == 0 {
		x.t.Fatal("no stored health record")
	}
	for _, r := range records {
		rec := r.(map[string]any)
		delete(rec, "account_scope")
		delete(rec, "account_since")
		delete(rec, "account_seen_at")
	}
	if err := x.s.host.Store().PutSetting(ctx, LaunchersHealthKey, stored); err != nil {
		x.t.Fatal(err)
	}
	x.s.health.Mu.Lock()
	x.s.health.Loaded = false
	x.s.health.Mu.Unlock()
}

// #36260 review: the hub sees a switch only when it next lists the launcher, which is later than the switch. A limit
// the new account met in between is its own: the listing keeps it, and reading the turn again still counts it.
func TestAGYAccountSwitchKeepsNewAccountsOwnLimit(t *testing.T) {
	a := proto.RuntimeAccountQuotaScope("agy", "agy", "oauth-account-a")
	b := proto.RuntimeAccountQuotaScope("agy", "agy", "oauth-account-b")
	for _, listedBefore := range []bool{true, false} {
		t.Run(map[bool]string{true: "listed before", false: "never listed"}[listedBefore], func(t *testing.T) {
			x := newAGYAccountFixture(t)
			ctx := context.Background()
			if listedBefore {
				x.list(a)
			}
			old := x.turn("old-turn", "gemini-4-carbon", a, time.Now().Add(-time.Minute))
			x.read(old)
			if !x.blocked("gemini-4-carbon") {
				t.Fatal("the failed model is not blocked under its own account")
			}
			// The sign-in changes to B, and B uses up another model before the hub lists the launcher again.
			own := x.turn("own-turn", "gemini-4-neon-high", b, x.later())
			x.read(own)
			if !x.blocked("gemini-4-neon-high") {
				t.Fatal("the new account's own limit is not blocked before the listing")
			}
			x.list(b)
			h := healthState(x.s, "l4", "agy")
			if _, blocked := h.AgyModelQuota("gemini-4-neon-high"); !blocked {
				t.Fatalf("the listing dropped the new account's own limit: %+v", h)
			}
			if x.s.QuotaRecoveredForSession(ctx, h, own, false) {
				t.Fatalf("the new account's own turn counts as recovered: %+v", h)
			}
			x.read(own)
			if !x.blocked("gemini-4-neon-high") {
				t.Fatalf("the new account's own limit is ignored after the listing: %+v", healthState(x.s, "l4", "agy"))
			}
			relabelled := old
			relabelled.SetQuotaScope(b)
			x.read(relabelled)
			if x.blocked("gemini-4-carbon") {
				t.Fatalf("the previous account's turn blocks the new one: %+v", healthState(x.s, "l4", "agy"))
			}
			x.read(own)
			if !x.blocked("gemini-4-neon-high") || x.blocked("gemini-4-carbon") {
				t.Fatalf("after both turns were read again: %+v", healthState(x.s, "l4", "agy"))
			}
		})
	}
}

// #36260 review: a check that began before an account switch observed the previous account. Its quota failure,
// arriving after the listing that saw the switch, is not the new account's, whether the record was healthy at the
// switch or holds a limit the new account met itself.
func TestAGYAccountSwitchOutdatesCheckInFlight(t *testing.T) {
	a := proto.RuntimeAccountQuotaScope("agy", "agy", "oauth-account-a")
	b := proto.RuntimeAccountQuotaScope("agy", "agy", "oauth-account-b")
	ctx := context.Background()
	inFlight := func(x agyAccountFixture) HealthResult {
		x.s.RecordHealth(ctx, "l4", "agy", HealthResult{Ok: true, Agent: "agy", Model: "gemini-4-neon-high", Scope: a, Source: HealthSourceCheck})
		x.list(a)
		observed := healthState(x.s, "l4", "agy") // what ProbeLauncherHealth reads before it asks the computer
		if observed.State != HealthOK || observed.Rev == 0 {
			t.Fatalf("record before the check: %+v", observed)
		}
		return HealthResult{Err: "Individual quota reached. Resets in 48h.", Agent: "agy", Model: "gemini-4-carbon", Kind: ErrKindUsageLimit, Source: HealthSourceCheck, Observed: &observed}
	}
	for _, scope := range []string{a, ""} {
		t.Run(map[bool]string{true: "healthy record", false: "healthy record, check without a scope"}[scope != ""], func(t *testing.T) {
			x := newAGYAccountFixture(t)
			failed := inFlight(x)
			failed.Scope = scope
			x.list(b)
			x.s.RecordHealth(ctx, "l4", "agy", failed)
			if x.blocked("gemini-4-carbon") {
				t.Fatalf("the previous account's check blocks the new account: %+v", healthState(x.s, "l4", "agy"))
			}
			x.list(b)
			if h := healthState(x.s, "l4", "agy"); h.State != HealthOK || x.blocked("gemini-4-carbon") {
				t.Fatalf("after the next listing: %+v", h)
			}
		})
	}
	t.Run("new account limited", func(t *testing.T) {
		x := newAGYAccountFixture(t)
		failed := inFlight(x)
		own := x.turn("own-turn", "gemini-4-neon-high", b, x.later())
		x.read(own)
		x.list(b)
		x.s.RecordHealth(ctx, "l4", "agy", failed)
		if x.blocked("gemini-4-carbon") {
			t.Fatalf("the previous account's check joined the new account's limit: %+v", healthState(x.s, "l4", "agy"))
		}
		if !x.blocked("gemini-4-neon-high") {
			t.Fatalf("the new account's own limit is gone: %+v", healthState(x.s, "l4", "agy"))
		}
	})
}

// #36260 review: a record stored before it kept an account of its own knows its account only as its quota scope. An
// old turn relabelled with the new account, read before the first listing after the upgrade, does not replace it,
// so that listing still sees the switch.
func TestAGYAccountSwitchSeenOnRecordStoredBeforeAccountScope(t *testing.T) {
	a := proto.RuntimeAccountQuotaScope("agy", "agy", "oauth-account-a")
	b := proto.RuntimeAccountQuotaScope("agy", "agy", "oauth-account-b")
	x := newAGYAccountFixture(t)
	old := x.turn("old-turn", "gemini-4-carbon", a, time.Now().Add(-time.Minute))
	x.read(old)
	x.storedBeforeAccountFields()
	if h := healthState(x.s, "l4", "agy"); h.QuotaScope != a || h.AccountScope != "" || !h.AccountSince.IsZero() {
		t.Fatalf("stored record: %+v", h)
	}
	if !x.blocked("gemini-4-carbon") {
		t.Fatal("the stored block is not in force under its own account")
	}
	relabelled := old
	relabelled.SetQuotaScope(b)
	x.read(relabelled) // before the first listing after the upgrade
	x.list(b)
	if x.blocked("gemini-4-carbon") {
		t.Fatalf("the previous account's block holds after the switch: %+v", healthState(x.s, "l4", "agy"))
	}
	x.read(relabelled)
	if x.blocked("gemini-4-carbon") {
		t.Fatalf("the relabelled old turn restored the block: %+v", healthState(x.s, "l4", "agy"))
	}
}
