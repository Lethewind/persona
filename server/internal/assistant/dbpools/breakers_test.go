package dbpools

import (
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardburst"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/breakerreg"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/spendcap"
)

type fakeExtBreakers struct{ snaps []breakerreg.Snapshot }

func (f fakeExtBreakers) ExtensionBreakers(time.Time) []breakerreg.Snapshot { return f.snaps }

func TestManagerBreakerProbeAndZeroDBIO(t *testing.T) {
	t0 := time.Now().UTC()

	// Cold models.Component (HealthLoaded() == false): probe must NOT touch DB (panics if Store() called).
	coldModels := models.New(nil)
	if coldModels.HealthLoaded() {
		t.Fatal("expected cold models HealthLoaded=false")
	}

	cards := cardburst.NewWith(5*time.Minute, 3*time.Minute, 2, 3, func() time.Time { return t0 })
	for i := range 3 {
		cards.Observe("task:t1", proto.Interaction{ID: string(rune('a' + i)), SessionID: "s1", Kind: proto.IxPermission, ToolName: "Read", Summary: "read /tmp/x"})
	}

	var brakes inboxautoagent.HardBrakeQueue
	brakes.Suppress("m1", "s1", t0, 5*time.Minute)

	ext := fakeExtBreakers{snaps: []breakerreg.Snapshot{
		breakerreg.NewSnapshot("extension.host_restart", "ext.demo", breakerreg.StatePaused, t0, "oom_breaker_paused"),
	}}
	supProbe := func(time.Time) []breakerreg.Snapshot {
		return []breakerreg.Snapshot{
			breakerreg.NewSnapshot("assistant.supervise_breaker", "auth", breakerreg.StateOpen, time.Time{}, "assistant_denied"),
		}
	}

	SetWorkflowBudgetProbe(func(time.Time) []breakerreg.Snapshot {
		return []breakerreg.Snapshot{breakerreg.NewSnapshot("workflow.budget", "todo:t1", breakerreg.StatePaused, t0, "tokens")}
	})
	t.Cleanup(func() { SetWorkflowBudgetProbe(nil) })

	SetStopLossProbe(func(time.Time) []breakerreg.Snapshot {
		return []breakerreg.Snapshot{breakerreg.NewSnapshot("stoploss.directives", "machine:m1", breakerreg.StateOpen, t0, "incident")}
	})
	t.Cleanup(func() { SetStopLossProbe(nil) })

	taintProbe := func(time.Time) []breakerreg.Snapshot {
		return []breakerreg.Snapshot{breakerreg.NewSnapshot(proto.BreakerTaintExecPolicy, "m1/s-tainted", breakerreg.StateDegraded, t0, "git_push")}
	}

	softFailProbe := func(time.Time) []breakerreg.Snapshot {
		return []breakerreg.Snapshot{breakerreg.NewSnapshot("softfail.progress", "m1/s1", breakerreg.StateDegraded, t0, "tool_loop:4_consecutive")}
	}

	lim := spendcap.New(spendcap.WithClock(func() time.Time { return t0 }), spendcap.WithSafetyDailyCap(assistantwire.BudgetModeShadow, 1.0))
	lim.Configure(spendcap.WithPricer(func(string) *proto.ModelPrice { return &proto.ModelPrice{Input: 10.0} }))
	lim.RecordAgentUsage(t.Context(), "m1", "m", "codex", 200_000, 0, 0, 0, 0) // $2.00 -> shadow degraded
	spendcap.SwapDefaultForTest(t, lim)

	probe := ManagerBreakerProbe(t.Context(), coldModels, cards, ext, brakes.BreakerSnapshots, supProbe, softFailProbe, taintProbe)
	// Even when Postgres ping fails, HealthDeep still emits all in-memory breaker snapshots.
	rep := HealthDeep(t.Context(), healthDeepStore{ping: errors.New("pg down")}, ext, probe)
	if rep.DBReachable || rep.OK {
		t.Fatalf("expected unreachable DB report, got %+v", rep)
	}
	byName := map[string]assistantwire.BreakerSnapshot{}
	for _, b := range rep.Breakers {
		byName[b.Name] = b
	}
	wantNames := []string{
		"ai.upstream_gate",
		"models.purpose_circuit",
		"models.terminal_cooldown",
		"models.channel_pace",
		"models.launcher_health",
		"models.canary",
		"assistant.card_burst",
		"assistant.inbox_hardbrake",
		"assistant.supervise_breaker",
		"extension.host_restart",
		"spendcap.global_daily",
		"workflow.budget",
		"stoploss.directives",
		"softfail.progress",
		proto.BreakerTaintExecPolicy,
	}
	for _, name := range wantNames {
		if _, ok := byName[name]; !ok {
			t.Fatalf("missing breaker %q in %+v", name, rep.Breakers)
		}
	}
	if byName["models.launcher_health"].State != assistantwire.BreakerClosed {
		t.Fatalf("cold launcher_health=%+v, want closed summary", byName["models.launcher_health"])
	}
	if byName["models.canary"].State != assistantwire.BreakerClosed {
		t.Fatalf("cold models.canary=%+v, want closed summary", byName["models.canary"])
	}
	if byName["softfail.progress"].State != assistantwire.BreakerDegraded {
		t.Fatalf("softfail.progress=%+v, want degraded", byName["softfail.progress"])
	}
	if byName["assistant.card_burst"].State != assistantwire.BreakerOpen {
		t.Fatalf("card_burst=%+v, want open", byName["assistant.card_burst"])
	}
	if byName["assistant.inbox_hardbrake"].State != assistantwire.BreakerPaused {
		t.Fatalf("inbox_hardbrake=%+v, want paused", byName["assistant.inbox_hardbrake"])
	}
	if byName["extension.host_restart"].State != assistantwire.BreakerPaused {
		t.Fatalf("host_restart=%+v, want paused", byName["extension.host_restart"])
	}
	if byName["assistant.supervise_breaker"].State != assistantwire.BreakerOpen {
		t.Fatalf("supervise_breaker=%+v, want open", byName["assistant.supervise_breaker"])
	}
	if byName["spendcap.global_daily"].State != assistantwire.BreakerDegraded {
		t.Fatalf("spendcap.global_daily=%+v, want degraded", byName["spendcap.global_daily"])
	}
	if byName["workflow.budget"].State != assistantwire.BreakerPaused {
		t.Fatalf("workflow.budget=%+v, want paused", byName["workflow.budget"])
	}
	if byName["stoploss.directives"].State != assistantwire.BreakerOpen {
		t.Fatalf("stoploss.directives=%+v, want open", byName["stoploss.directives"])
	}
	if byName[proto.BreakerTaintExecPolicy].State != assistantwire.BreakerDegraded {
		t.Fatalf("taint.execpolicy=%+v, want degraded", byName[proto.BreakerTaintExecPolicy])
	}
}

func TestBreakerSanitizationAndExpiredCooldownTransitions(t *testing.T) {
	if got := sanitizeChannelScope("endpoint:https://user:secret@relay.example/v1?key=tok#frag"); got != "endpoint:relay.example/v1" {
		t.Fatalf("sanitizeChannelScope(url) = %q", got)
	}
	if got := sanitizeChannelScope("endpoint:bad://u:secret@relay.example/v1?key=tok#frag"); got != "endpoint:relay.example/v1" {
		t.Fatalf("sanitizeChannelScope(malformed) = %q", got)
	}

	// Verify expired open purpose circuit & cooling channel pace report half_open instead of stale open.
	t0 := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	pSnaps := projectPurposeHealthSnapshots([]assistantwire.PurposeModelHealth{
		{Purpose: "triage", Provider: "p1", Model: "m1", State: assistantwire.PurposeCircuitOpen, OpenedAt: t0, OpenUntil: t0.Add(5 * time.Minute), LastFailureKind: assistantwire.PurposeFailureTimeout},
		{Purpose: "tag", Provider: "p2", Model: "m2", State: assistantwire.PurposeCircuitOpen, OpenedAt: t0, OpenUntil: t0.Add(time.Minute)},
	}, t0.Add(2*time.Minute))
	if len(pSnaps) != 2 || pSnaps[0].State() != breakerreg.StateOpen || pSnaps[1].State() != breakerreg.StateHalfOpen || pSnaps[1].Reason() != "probe_due" {
		t.Fatalf("purpose expired transition snaps=%+v", pSnaps)
	}

	cSnaps := projectChannelPaceSnapshots([]assistantwire.ChannelPaceStatus{
		{Key: assistantwire.ChannelPaceKey{Channel: "endpoint:https://u:pw@gw.example/v1?secret=1", Model: "m1"}, State: assistantwire.ChannelPaceCooling, CooldownLevel: 2, Last429At: t0, CoolingUntil: t0.Add(5 * time.Minute)},
		{Key: assistantwire.ChannelPaceKey{Channel: "ch2", Model: "m2"}, State: assistantwire.ChannelPaceCooling, CooldownLevel: 1, Last429At: t0, CoolingUntil: t0.Add(time.Minute)},
	}, t0.Add(2*time.Minute))
	if len(cSnaps) != 2 || cSnaps[0].State() != breakerreg.StateOpen || cSnaps[0].Scope() != "endpoint:gw.example/v1:m1" ||
		cSnaps[1].State() != breakerreg.StateHalfOpen || cSnaps[1].Reason() != "429_probe_due" {
		t.Fatalf("channel pace expired/sanitized snaps=%+v", cSnaps)
	}
}
