package models

import (
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func seedStaleAgyModelQuota(t *testing.T, s *Component, machine, launcher, model string, fails int, checkedAt, resetAt time.Time) {
	t.Helper()
	ctx := t.Context()
	s.RecordHealth(ctx, machine, launcher, HealthResult{
		Agent:    "agy",
		Model:    model,
		Kind:     ErrKindUsageLimit,
		Err:      "Individual quota reached.",
		ResetsAt: &resetAt,
		Source:   HealthSourceSession,
		At:       checkedAt,
	})
	editHealth(s, machine, launcher, func(h *LauncherHealth) {
		key := "model:" + model
		h.CheckedAt = checkedAt
		h.Fails = fails
		if h.ModelCooldowns == nil {
			h.ModelCooldowns = map[string]modelQuotaCooldown{}
		}
		h.ModelCooldowns[key] = modelQuotaCooldown{Failures: fails, CheckedAt: checkedAt}
	})
}

func TestModelQuotaUnavailableNowIsolationAndRecoveryRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ctx := t.Context()
		s, f := launcherHealthHub(t)
		machines := rapid.Permutation([]string{"l4", "box"}).Draw(rt, "machines")
		launchers := rapid.Permutation([]string{"agy", "agy@work"}).Draw(rt, "launchers")
		machine, launcher := machines[0], launchers[0]
		names := rapid.Permutation([]string{"carbon", "neon"}).Draw(rt, "models")
		ids := []string{names[0], "gemini-4-" + names[0], "fast"}
		evidence := rapid.SampledFrom(ids).Draw(rt, "evidence")
		request := rapid.SampledFrom(ids).Draw(rt, "request")
		stale := rapid.Bool().Draw(rt, "pastEstimate")
		pass := rapid.Bool().Draw(rt, "probePasses")
		s.CacheLauncherModelRows(ctx, machine, launcher, []proto.AgentModel{
			{ID: ids[0], Resolved: ids[1], Aliases: ids[2:]}, {ID: names[1]},
		})
		at := time.Now().UTC()
		var wantProbes int32
		if stale {
			at = at.Add(-3 * time.Hour)
			wantProbes = 1
		}
		seedStaleAgyModelQuota(t, s, machine, launcher, evidence, 1, at, at.Add(time.Hour))
		var probes atomic.Int32
		f.answerNode(assistantwire.DeviceLaunchersCheck, func(_ string, _ json.RawMessage) (any, error) {
			probes.Add(1)
			if !pass {
				return proto.LauncherCheck{Agent: "agy", Error: "context deadline exceeded"}, nil
			}
			return proto.LauncherCheck{OK: true, Agent: "agy", Model: ids[1]}, nil
		})
		for _, other := range []struct{ machine, launcher, model string }{
			{machine, launcher, names[1]}, {machines[1], launcher, evidence}, {machine, launchers[1], evidence},
		} {
			if _, blocked := s.ModelQuotaUnavailableNow(ctx, other.machine, other.launcher, other.model); blocked || probes.Load() != 0 {
				rt.Fatalf("quota leaked to %v: blocked=%v probes=%d", other, blocked, probes.Load())
			}
		}
		for _, id := range ids {
			if _, blocked := s.ModelQuotaUnavailable(ctx, machine, launcher, id); !blocked {
				rt.Fatalf("missing evidence for %q under %q", id, evidence)
			}
		}
		wantBlocked := !stale || !pass
		_, blocked := s.ModelQuotaUnavailableNow(ctx, machine, launcher, request)
		if blocked != wantBlocked || probes.Load() != wantProbes {
			rt.Fatalf("blocked=%v probes=%d, stale=%v pass=%v", blocked, probes.Load(), stale, pass)
		}
		for _, id := range ids {
			if _, blocked := s.ModelQuotaUnavailable(ctx, machine, launcher, id); blocked != wantBlocked {
				rt.Fatalf("inconsistent recovery for %q: blocked=%v", id, blocked)
			}
		}
	})
}

func TestModelQuotaUnavailableNowRechecksStaleAgyLimitAndClearsOnPass(t *testing.T) {
	s, f := launcherHealthHub(t)
	ctx := t.Context()
	t0 := time.Now().UTC().Add(-72 * time.Hour)
	reset := t0.Add(40 * time.Hour)
	seedStaleAgyModelQuota(t, s, "l4", "agy", "gemini-4-carbon", 2, t0, reset)

	// Estimated reset alone never clears the cached record.
	if _, blocked := s.ModelQuotaUnavailable(ctx, "l4", "agy", "gemini-4-carbon"); !blocked {
		t.Fatal("expected cached ModelQuotaUnavailable to remain blocked after past estimate")
	}

	var probes atomic.Int32
	var gotModel string
	var mu sync.Mutex
	f.answerNode(assistantwire.DeviceLaunchersCheck, func(_ string, raw json.RawMessage) (any, error) {
		var p struct {
			Name  string `json:"name"`
			Model string `json:"model"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatal(err)
		}
		probes.Add(1)
		mu.Lock()
		gotModel = p.Model
		mu.Unlock()
		return proto.LauncherCheck{OK: true, Agent: "agy", Model: p.Model}, nil
	})

	h, blocked := s.ModelQuotaUnavailableNow(ctx, "l4", "agy", "gemini-4-carbon")
	if blocked {
		t.Fatalf("ModelQuotaUnavailableNow stayed blocked after passing probe: %+v", h)
	}
	if probes.Load() != 1 {
		t.Fatalf("probes = %d, want 1", probes.Load())
	}
	mu.Lock()
	probed := gotModel
	mu.Unlock()
	if probed != "gemini-4-carbon" {
		t.Fatalf("probed model = %q, want gemini-4-carbon", probed)
	}
	if cur := healthState(s, "l4", "agy"); cur.State != HealthOK || len(cur.LimitModels) != 0 {
		t.Fatalf("health record did not recover to ok: %+v", cur)
	}
	if _, stillBlocked := s.ModelQuotaUnavailable(ctx, "l4", "agy", "gemini-4-carbon"); stillBlocked {
		t.Fatal("cached ModelQuotaUnavailable still blocked after recovery")
	}
}

func TestModelQuotaUnavailableNowSkipsFreshLimitAndThrottlesTransientRepeats(t *testing.T) {
	s, f := launcherHealthHub(t)
	ctx := t.Context()
	now := time.Now().UTC()
	reset := now.Add(2 * time.Hour)

	var probes atomic.Int32
	f.answerNode(assistantwire.DeviceLaunchersCheck, func(_ string, _ json.RawMessage) (any, error) {
		probes.Add(1)
		return proto.LauncherCheck{OK: false, Agent: "agy", Error: "context deadline exceeded"}, nil
	})

	// Fresh evidence (< HealthRecheckThrottle) must not trigger a probe.
	s.RecordHealth(ctx, "l4", "agy", HealthResult{
		Agent:    "agy",
		Model:    "gemini-4-carbon",
		Kind:     ErrKindUsageLimit,
		Err:      "Individual quota reached.",
		ResetsAt: &reset,
		Source:   HealthSourceSession,
	})
	if _, blocked := s.ModelQuotaUnavailableNow(ctx, "l4", "agy", "gemini-4-carbon"); !blocked {
		t.Fatal("fresh limit should stay blocked")
	}
	if probes.Load() != 0 {
		t.Fatalf("fresh limit triggered %d probes, want 0", probes.Load())
	}

	// Age evidence past HealthRecheckThrottle; transient probe error keeps the block and throttles repeats.
	oldAt := now.Add(-2 * time.Hour)
	editHealth(s, "l4", "agy", func(h *LauncherHealth) {
		h.CheckedAt = oldAt
		c := h.ModelCooldowns["model:gemini-4-carbon"]
		c.CheckedAt = oldAt
		h.ModelCooldowns["model:gemini-4-carbon"] = c
	})
	if _, blocked := s.ModelQuotaUnavailableNow(ctx, "l4", "agy", "gemini-4-carbon"); !blocked {
		t.Fatal("transient probe error cleared quota block")
	}
	if probes.Load() != 1 {
		t.Fatalf("first aged check probes = %d, want 1", probes.Load())
	}
	// Cached quota record must remain intact after a transient non-quota error.
	if h := healthState(s, "l4", "agy"); !h.AgyQuota() || !h.ModelCooldowns["model:gemini-4-carbon"].CheckedAt.Equal(oldAt) {
		t.Fatalf("transient probe mutated quota record: %+v", h)
	}
	// Immediate second call must be throttled by HealthRecheckThrottle.
	if _, blocked := s.ModelQuotaUnavailableNow(ctx, "l4", "agy", "gemini-4-carbon"); !blocked {
		t.Fatal("throttled check cleared quota block")
	}
	if probes.Load() != 1 {
		t.Fatalf("throttled repeat triggered extra probe: %d, want 1", probes.Load())
	}
}

func TestModelQuotaUnavailableNowRenewedQuotaAdvancesCooldownAndUnidentifiedKeepsBlock(t *testing.T) {
	t.Run("renewed usage_limit advances cooldown", func(t *testing.T) {
		s, f := launcherHealthHub(t)
		ctx := t.Context()
		oldAt := time.Now().UTC().Add(-2 * time.Hour)
		seedStaleAgyModelQuota(t, s, "l4", "agy", "gemini-4-carbon", 1, oldAt, oldAt.Add(time.Hour))

		var probes atomic.Int32
		f.answerNode(assistantwire.DeviceLaunchersCheck, func(_ string, raw json.RawMessage) (any, error) {
			var p struct {
				Model string `json:"model"`
			}
			_ = json.Unmarshal(raw, &p)
			probes.Add(1)
			return proto.LauncherCheck{
				OK:    false,
				Agent: "agy",
				Model: p.Model,
				Error: "Individual quota reached. Resets in 3h.",
			}, nil
		})

		if _, blocked := s.ModelQuotaUnavailableNow(ctx, "l4", "agy", "gemini-4-carbon"); !blocked {
			t.Fatal("renewed usage_limit should keep model blocked")
		}
		if probes.Load() != 1 {
			t.Fatalf("probes = %d, want 1", probes.Load())
		}
		h := healthState(s, "l4", "agy")
		cd := h.ModelCooldowns["model:gemini-4-carbon"]
		if cd.Failures != 2 || !cd.CheckedAt.After(oldAt) {
			t.Fatalf("cooldown did not advance: %+v (oldAt=%v)", cd, oldAt)
		}
		// Follow-up inside throttle/fresh window does not re-probe.
		if _, blocked := s.ModelQuotaUnavailableNow(ctx, "l4", "agy", "gemini-4-carbon"); !blocked {
			t.Fatal("follow-up after renewed quota should stay blocked")
		}
		if probes.Load() != 1 {
			t.Fatalf("follow-up probes = %d, want 1", probes.Load())
		}
	})

	t.Run("passing probe without matching model keeps block", func(t *testing.T) {
		for _, answerModel := range []string{"", "gemini-4-neon-high"} {
			s, f := launcherHealthHub(t)
			ctx := t.Context()
			oldAt := time.Now().UTC().Add(-2 * time.Hour)
			seedStaleAgyModelQuota(t, s, "l4", "agy", "gemini-4-carbon", 1, oldAt, oldAt.Add(time.Hour))
			f.answerNode(assistantwire.DeviceLaunchersCheck, func(_ string, _ json.RawMessage) (any, error) {
				return proto.LauncherCheck{OK: true, Agent: "agy", Model: answerModel}, nil
			})
			if _, blocked := s.ModelQuotaUnavailableNow(ctx, "l4", "agy", "gemini-4-carbon"); !blocked {
				t.Fatalf("answer model %q cleared gemini-4-carbon quota", answerModel)
			}
		}
	})
}

func TestModelQuotaUnavailableNowConcurrentSingleFlightAndPerModelIsolation(t *testing.T) {
	s, f := launcherHealthHub(t)
	ctx := t.Context()
	now := time.Now().UTC()
	oldAt := now.Add(-2 * time.Hour)
	reset := now.Add(2 * time.Hour)

	// Model A is stale (2h old); Model B just failed now (fresh).
	seedStaleAgyModelQuota(t, s, "l4", "agy", "gemini-4-carbon", 2, oldAt, oldAt.Add(time.Hour))
	s.RecordHealth(ctx, "l4", "agy", HealthResult{
		Agent:    "agy",
		Model:    "gemini-4-neon-high",
		Kind:     ErrKindUsageLimit,
		Err:      "Individual quota reached.",
		ResetsAt: &reset,
		Source:   HealthSourceSession,
	})

	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	var probes atomic.Int32
	f.answerNode(assistantwire.DeviceLaunchersCheck, func(_ string, raw json.RawMessage) (any, error) {
		var p struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(raw, &p)
		probes.Add(1)
		once.Do(func() { close(entered) })
		<-release
		return proto.LauncherCheck{OK: true, Agent: "agy", Model: p.Model}, nil
	})

	// Fresh failure on neon-high must NOT block on-demand probe of stale carbon,
	// and concurrent callers for carbon must coalesce into a single probe.
	const callers = 4
	results := make(chan bool, callers)
	var wg sync.WaitGroup
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, blocked := s.ModelQuotaUnavailableNow(ctx, "l4", "agy", "gemini-4-carbon")
			results <- blocked
		}()
	}

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("single-flight probe did not start")
	}

	// While carbon probe is in flight, fresh neon-high still returns blocked without probing.
	if _, blocked := s.ModelQuotaUnavailableNow(ctx, "l4", "agy", "gemini-4-neon-high"); !blocked {
		t.Fatal("fresh neon-high should remain blocked")
	}

	close(release)
	wg.Wait()
	close(results)

	for blocked := range results {
		if blocked {
			t.Fatal("concurrent caller still saw gemini-4-carbon blocked after passing single-flight probe")
		}
	}
	if probes.Load() != 1 {
		t.Fatalf("concurrent callers ran %d probes, want 1", probes.Load())
	}
	// Passing probe on carbon must leave neon-high blocked.
	if _, blocked := s.ModelQuotaUnavailable(ctx, "l4", "agy", "gemini-4-neon-high"); !blocked {
		t.Fatal("clearing gemini-4-carbon also cleared unrelated gemini-4-neon-high")
	}
}

func TestModelQuotaUnavailableNowMainChatAndCatalogAliasClearing(t *testing.T) {
	s, f := launcherHealthHub(t)
	ctx := t.Context()
	f.launcherList = append(f.launcherList, agyRuntimeLauncher)
	s.CacheLauncherModelRows(ctx, "l4", "agy", []proto.AgentModel{
		{ID: "high", Resolved: "gemini-4-neon-high", Aliases: []string{"neon-high"}},
		{ID: "low", Resolved: "gemini-4-neon-low"},
	})

	oldAt := time.Now().UTC().Add(-3 * time.Hour)
	// Limit recorded under catalog alias "high", while node answers with resolved "gemini-4-neon-high".
	seedStaleAgyModelQuota(t, s, "l4", "agy", "high", 2, oldAt, oldAt.Add(time.Hour))

	var probes atomic.Int32
	f.answerNode(assistantwire.DeviceLaunchersCheck, func(_ string, _ json.RawMessage) (any, error) {
		probes.Add(1)
		return proto.LauncherCheck{OK: true, Agent: "agy", Model: "gemini-4-neon-high"}, nil
	})

	params := map[string]any{"launcher": "agy", "model": "neon-high"}
	if _, err := s.FinishMainChatModel(ctx, "l4", "chat", params, true); err != nil {
		t.Fatalf("FinishMainChatModel refused recovered aliased AGY model: %v", err)
	}
	if probes.Load() != 1 {
		t.Fatalf("main-chat probes = %d, want 1", probes.Load())
	}
	h := healthState(s, "l4", "agy")
	if h.State != HealthOK || len(h.LimitModels) != 0 {
		t.Fatalf("aliased AGY model limit did not clear: %+v", h)
	}
	if h.ModelSucceededAt["model:high"].IsZero() || h.ModelSucceededAt["model:gemini-4-neon-high"].IsZero() {
		t.Fatalf("expected ModelSucceededAt for both alias and resolved ID: %+v", h.ModelSucceededAt)
	}

	// Replaying an older failed session under the alias must not re-block after recovery.
	pastReset := oldAt.Add(time.Hour)
	s.RecordLauncherSessionLimit(ctx, "l4", proto.Session{
		Launcher:          "agy",
		Agent:             "agy",
		Model:             "high",
		UpdatedAt:         oldAt,
		TurnErrorKind:     proto.TurnErrorUsageLimit,
		TurnError:         "Individual quota reached.",
		TurnErrorResetsAt: &pastReset,
	})
	if _, blocked := s.ModelQuotaUnavailable(ctx, "l4", "agy", "neon-high"); blocked {
		t.Fatal("stale aliased session re-poisoned recovered AGY model")
	}
}

func TestExecDeclFoldDispatchHealthSkipsAgyPerModelQuota(t *testing.T) {
	now := time.Now().UTC()
	var d ExecDecl
	d.foldDispatchHealth(LauncherHealth{
		Machine:     "alpha",
		Agent:       "agy",
		Launcher:    "agy",
		ChannelKind: proto.ChannelNative,
		Channel:     proto.NativeChannel("agy"),
		State:       HealthFailing,
		Kind:        ErrKindUsageLimit,
		LimitModels: []string{"model:gemini-4-carbon"},
		CheckedAt:   now.Add(-72 * time.Hour),
	}, now)
	if len(d.unhealthyPairs) != 0 {
		t.Fatalf("AgyQuota folded into launcher-wide unhealthyPairs: %+v", d.unhealthyPairs)
	}

	// Non-quota AGY failures must still fold into unhealthyPairs.
	d.foldDispatchHealth(LauncherHealth{
		Machine:     "alpha",
		Agent:       "agy",
		Launcher:    "agy",
		ChannelKind: proto.ChannelNative,
		Channel:     proto.NativeChannel("agy"),
		State:       HealthFailing,
		Kind:        ErrKindTimeout,
		CheckedAt:   now.Add(-time.Minute),
	}, now)
	if len(d.unhealthyPairs["alpha"]) != 1 {
		t.Fatalf("non-quota AGY failure missing from unhealthyPairs: %+v", d.unhealthyPairs)
	}

	// End-to-end ResolveLaunch: an active AGY quota limit on one model must not block another healthy model.
	c, _ := newRoleLaunchComponent(t, proto.Launcher{Name: "agy", Agent: "agy", Source: "agy", Assistant: true, BuiltinCompanion: true})
	ctx := t.Context()
	c.CacheLauncherModelRows(ctx, "box", "agy", []proto.AgentModel{
		{ID: "gemini-4-carbon"},
		{ID: "gemini-4-neon-high"},
	})
	reset := now.Add(4 * time.Hour)
	c.RecordHealth(ctx, "box", "agy", HealthResult{
		Agent:    "agy",
		Model:    "gemini-4-carbon",
		Kind:     ErrKindUsageLimit,
		Err:      "Individual quota reached.",
		ResetsAt: &reset,
		Source:   HealthSourceSession,
	})
	wire, _, err := c.ResolveLaunch(ctx, LaunchResolveReq{
		Draft:      assistantwire.LaunchDraftInput{Machine: "box", Launcher: "agy", Model: "gemini-4-neon-high"},
		DraftFn:    launchadapt.DraftFromAgentStart,
		EntryPoint: "agent_start",
		Caller:     assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
	})
	if err != nil {
		t.Fatalf("ResolveLaunch blocked healthy AGY model due to another model's quota: %v", err)
	}
	if wire.Runtime != "agy" || wire.EffectiveModel() != "gemini-4-neon-high" {
		t.Fatalf("unexpected resolved launch: %+v", wire)
	}
}

func TestRecordHealthPartialAliasRecoveryAndSettledTurn(t *testing.T) {
	s, f := launcherHealthHub(t)
	ctx := t.Context()
	d := newFleetDevsT5()
	d.add("l4", "l4")
	f.setDevsT5(d)

	s.CacheLauncherModelRows(ctx, "l4", "agy", []proto.AgentModel{
		{ID: "high", Resolved: "gemini-4-neon-high", Aliases: []string{"neon-high"}},
		{ID: "carbon", Resolved: "gemini-4-carbon"},
	})
	oldAt := time.Now().UTC().Add(-2 * time.Hour)
	reset := oldAt.Add(time.Hour)
	seedStaleAgyModelQuota(t, s, "l4", "agy", "high", 1, oldAt, reset)
	s.RecordHealth(ctx, "l4", "agy", HealthResult{
		Agent:    "agy",
		Model:    "carbon",
		Kind:     ErrKindUsageLimit,
		Err:      "Individual quota reached.",
		ResetsAt: &reset,
		Source:   HealthSourceSession,
		At:       oldAt,
	})

	// A settled idle turn on the resolved ID clears only the aliased model, leaving carbon blocked.
	d.setSessions("l4", []proto.Session{{
		SessionID: "s1",
		Launcher:  "agy",
		Agent:     "agy",
		Model:     "gemini-4-neon-high",
		Status:    proto.StatusIdle,
		LastText:  "Done",
		UpdatedAt: time.Now().UTC(),
	}})
	s.LauncherLimitTurnSettled(ctx, "l4", "s1")

	if _, blocked := s.ModelQuotaUnavailable(ctx, "l4", "agy", "high"); blocked {
		t.Fatal("settled turn on resolved ID did not clear aliased high limit")
	}
	if _, blocked := s.ModelQuotaUnavailable(ctx, "l4", "agy", "carbon"); !blocked {
		t.Fatal("clearing aliased high limit also cleared unrelated carbon limit")
	}
}
