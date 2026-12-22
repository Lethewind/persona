package models

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestFleetChangedTurnRecordsShared429Cooldown(t *testing.T) {
	ctx := t.Context()
	comp := New(channelPaceTestHost{pools: map[string]GatewayQuotaPool{
		"claude-gw": {Source: "shared", Provider: "claude"},
	}})
	var cfg assistantwire.TriageConfig
	now := time.Date(2026, 12, 15, 13, 0, 0, 0, time.UTC)
	row := proto.Session{
		SessionID: "worker", Launcher: "claude-gw", Model: "claude-sonnet",
		Status: proto.StatusDone, LastText: "Finished", UpdatedAt: now,
	}
	comp.ObserveFleetSessionTurn(ctx, "box", row, SessionTurnOutcome{}, cfg, now)

	failed := row
	failed.UpdatedAt = now.Add(time.Second)
	failed.TurnError = "HTTP 429 Retry-After: 45"
	failed.TurnErrorCode = proto.TurnErrorRateLimited
	comp.ObserveFleetSessionTurn(ctx, "box", failed, SessionTurnOutcomeOf(&row), cfg, failed.UpdatedAt)
	wantKey := assistantwire.ChannelPaceKey{Channel: "pool:shared:claude", Model: row.Model}
	cooling := comp.ChannelPaceSnapshot(failed.UpdatedAt)
	if len(cooling) != 1 || cooling[0].Key != wantKey || cooling[0].State != assistantwire.ChannelPaceCooling ||
		cooling[0].CoolingUntil.Before(failed.UpdatedAt.Add(45*time.Second)) {
		t.Fatalf("changed 429 turn did not arm the shared cooldown: %+v", cooling)
	}

	clean := row
	clean.UpdatedAt = failed.UpdatedAt.Add(time.Second)
	comp.ObserveFleetSessionTurn(ctx, "box", clean, SessionTurnOutcomeOf(&failed), cfg, clean.UpdatedAt)
	ramp := comp.ChannelPaceSnapshot(clean.UpdatedAt)
	if len(ramp) != 1 || ramp[0].State != assistantwire.ChannelPacePacing || ramp[0].RampRemaining == 0 {
		t.Fatalf("clean turn did not start ramp-up: %+v", ramp)
	}
	replayAt := clean.UpdatedAt.Add(time.Second)
	comp.ObserveFleetSessionTurn(ctx, "box", clean, SessionTurnOutcomeOf(&clean), cfg, replayAt)
	if after := comp.ChannelPaceSnapshot(replayAt); len(after) != 1 || after[0].RampRemaining != ramp[0].RampRemaining {
		t.Fatalf("replaying a clean turn advanced ramp-up: before %+v, after %+v", ramp, after)
	}
}

func TestChannelPaceKeyPrecedenceAndSharedMultiWorkerRecovery(t *testing.T) {
	ctx := context.Background()
	comp := &Component{}
	now := time.Date(2026, 12, 15, 13, 0, 0, 0, time.UTC)
	comp.ratePace.SetClock(func() time.Time { return now })
	comp.ratePace.SetRand(func(int64) int64 { return 0 })

	// Two workers on different machines sharing the same Agy account scope resolve to the same shared channel key.
	k1 := comp.ChannelPaceKey(ctx, "box-a", "agy@acct-shared", "", "Claude-Sonnet")
	k2 := comp.ChannelPaceKey(ctx, "box-b", "agy@acct-shared", "", "claude-sonnet")
	if k1 != k2 || k1.Channel != "scope:agy-profile:acct-shared" || k1.Model != "claude-sonnet" {
		t.Fatalf("shared scope keys mismatch: k1=%+v k2=%+v", k1, k2)
	}

	// Fallback when no pool/channel/endpoint/scope exists scopes by machine/launcher.
	kFallback := comp.ChannelPaceKey(ctx, "box-a", "claude", "", "claude-sonnet")
	if kFallback.Channel != "launcher:box-a/claude" || kFallback.Model != "claude-sonnet" {
		t.Fatalf("fallback key = %+v", kFallback)
	}

	// Two distinct workers sharing the same scope hit transient 429 -> arms shared cooldown without poisoning 503 capacity cooldown.
	s1 := proto.Session{
		SessionID:     "w1",
		Launcher:      "agy@acct-shared",
		Model:         "claude-sonnet",
		Status:        proto.StatusDone,
		UpdatedAt:     now,
		TurnError:     "API Error: 429 Too Many Requests",
		TurnErrorCode: proto.TurnErrorRateLimited,
	}
	s2 := proto.Session{
		SessionID:     "w2",
		Launcher:      "agy@acct-shared",
		Model:         "claude-sonnet",
		Status:        proto.StatusDone,
		UpdatedAt:     now.Add(time.Second),
		TurnError:     "API Error: 429 Too Many Requests",
		TurnErrorCode: proto.TurnErrorRateLimited,
	}
	cfg := assistantwire.TriageConfig{}

	comp.ObserveSessionTurn(ctx, "box-a", s1, s1.TurnError, cfg, now)
	if comp.AllowChannelFailover(ctx, "box-a", s1.Launcher, s1.QuotaScope(), s1.Model, false, false, cfg, now) {
		t.Fatal("isolated 429 must not allow failover")
	}

	now = now.Add(time.Second)
	comp.ObserveSessionTurn(ctx, "box-b", s2, s2.TurnError, cfg, now)
	if _, capCooling := comp.ModelCapacityCooldown(ctx, "box-a", s1.Launcher, s1.QuotaScope(), s1.Model, now); capCooling {
		t.Fatal("429 burst must not pollute HTTP 503 capacity cooldown")
	}

	// While cooling, both workers are deferred by AcquireWorkerWake.
	d1 := comp.AcquireWorkerWake(ctx, "box-a", s1, true, cfg, now)
	d2 := comp.AcquireWorkerWake(ctx, "box-b", s2, true, cfg, now)
	if d1.Action != assistantwire.ChannelPaceDefer || d2.Action != assistantwire.ChannelPaceDefer {
		t.Fatalf("expected both workers deferred during cooldown: d1=%+v d2=%+v", d1, d2)
	}

	// Advance fake clock to cooldown expiry: exactly one worker gets the half-open probe.
	now = d1.RetryAt
	p1 := comp.AcquireWorkerWake(ctx, "box-a", s1, true, cfg, now)
	p2 := comp.AcquireWorkerWake(ctx, "box-b", s2, true, cfg, now)
	if p1.Action != assistantwire.ChannelPaceProbe || p2.Action != assistantwire.ChannelPaceDefer {
		t.Fatalf("half-open probe invariant broken: p1=%+v p2=%+v", p1, p2)
	}

	// Probe completes cleanly -> transitions into ramp-up and then normal.
	now = now.Add(2 * time.Second)
	clean := proto.Session{
		SessionID: "w1",
		Launcher:  "agy@acct-shared",
		Model:     "claude-sonnet",
		Status:    proto.StatusDone,
		UpdatedAt: now,
		LastText:  "Completed cleanly.",
	}
	comp.ObserveSessionTurn(ctx, "box-a", clean, "", cfg, now)
	snap := comp.ChannelPaceSnapshot(now)
	if len(snap) != 1 || snap[0].State != assistantwire.ChannelPacePacing || snap[0].RampRemaining != 2 {
		t.Fatalf("expected pacing ramp-up after clean probe: %+v", snap)
	}
}

func TestStartRetryWaitHonorsShared429Cooldown(t *testing.T) {
	ctx := context.Background()
	comp := &Component{}
	now := time.Date(2026, 12, 15, 13, 0, 0, 0, time.UTC)
	comp.ratePace.SetClock(func() time.Time { return now })
	comp.ratePace.SetRand(func(int64) int64 { return 0 })
	cfg := assistantwire.TriageConfig{}

	// Long Retry-After on worker 1 arms a 45s shared channel cooldown.
	wait1 := comp.StartRetryWait(ctx, "box-a", "claude-gw", "claude-sonnet", "todo-1", "HTTP 429 Retry-After: 45", 15*time.Second, 5*time.Minute, cfg, now)
	if wait1 < 45*time.Second {
		t.Fatalf("first start retry wait = %v, want >= 45s", wait1)
	}

	// Peer task start hitting 429 without a Retry-After header inherits the shared 45s cooldown floor.
	now = now.Add(time.Second)
	wait2 := comp.StartRetryWait(ctx, "box-a", "claude-gw", "claude-sonnet", "todo-2", "HTTP 429 Too Many Requests", 15*time.Second, 5*time.Minute, cfg, now)
	if wait2 < 44*time.Second {
		t.Fatalf("peer start retry wait = %v, want >= 44s shared cooldown floor", wait2)
	}
}

type channelPaceTestHost struct {
	Host
	pools map[string]GatewayQuotaPool
}

// PhysicalDeviceLayer is absent from this lightweight test host.
func (channelPaceTestHost) PhysicalDeviceLayer() DeviceLayer { return nil }

func (h channelPaceTestHost) GatewayPool(_ context.Context, launcher string) (GatewayQuotaPool, bool) {
	p, ok := h.pools[launcher]
	return p, ok
}

func TestSharedGatewayPoolAcrossMachinesAndTransientWakeDelay(t *testing.T) {
	ctx := context.Background()
	host := channelPaceTestHost{
		pools: map[string]GatewayQuotaPool{
			"claude-east-1": {Source: "relay-east", Provider: "claude"},
			"claude-east-2": {Source: "relay-east", Provider: "claude"},
		},
	}
	comp := New(host)
	now := time.Date(2026, 12, 15, 13, 0, 0, 0, time.UTC)
	comp.ratePace.SetClock(func() time.Time { return now })
	comp.ratePace.SetRand(func(int64) int64 { return 0 })

	k1 := comp.ChannelPaceKey(ctx, "box-1", "claude-east-1", "", "claude-sonnet")
	k2 := comp.ChannelPaceKey(ctx, "box-2", "claude-east-2", "", "claude-sonnet")
	if k1 != k2 || k1.Channel != "pool:relay-east:claude" {
		t.Fatalf("shared gateway pool keys mismatch: k1=%+v k2=%+v", k1, k2)
	}

	cfg := assistantwire.TriageConfig{
		RetryBaseSeconds: 5, // short base (20s ceiling on 429) so shared 90s Retry-After clearly dominates
	}
	s1 := proto.Session{
		SessionID:     "w1",
		Launcher:      "claude-east-1",
		Model:         "claude-sonnet",
		Status:        proto.StatusDone,
		UpdatedAt:     now,
		TurnError:     "API Error: 429 Too Many Requests (Retry-After: 90)",
		TurnErrorCode: proto.TurnErrorRateLimited,
	}
	d1 := comp.TransientWakeDelay(ctx, "box-1", s1, 0, cfg, false, now)
	if d1 < 90*time.Second {
		t.Fatalf("worker 1 delay = %v, want >= 90s", d1)
	}

	// Peer worker on another machine/launcher sharing the same pool hits a plain 429 without Retry-After:
	// TransientWakeDelay must inherit the shared pool's active cooldown floor (~89s).
	now = now.Add(time.Second)
	s2 := proto.Session{
		SessionID:     "w2",
		Launcher:      "claude-east-2",
		Model:         "claude-sonnet",
		Status:        proto.StatusDone,
		UpdatedAt:     now,
		TurnError:     "API Error: 429 Too Many Requests",
		TurnErrorCode: proto.TurnErrorRateLimited,
	}
	d2 := comp.TransientWakeDelay(ctx, "box-2", s2, 0, cfg, false, now)
	if d2 < 89*time.Second {
		t.Fatalf("peer worker on shared pool delay = %v, want >= 89s shared cooldown", d2)
	}

	// Probe acquisition and release when local delivery fails.
	now = now.Add(95 * time.Second)
	p1 := comp.AcquireWorkerWake(ctx, "box-1", s1, true, cfg, now)
	if p1.Action != assistantwire.ChannelPaceProbe || p1.ProbeToken == 0 {
		t.Fatalf("expected half-open probe: %+v", p1)
	}
	comp.ReleaseChannelProbe(ctx, "box-1", s1, p1.ProbeToken)
	p2 := comp.AcquireWorkerWake(ctx, "box-2", s2, true, cfg, now)
	if p2.Action != assistantwire.ChannelPaceProbe || p2.ProbeToken <= p1.ProbeToken {
		t.Fatalf("expected peer to acquire probe immediately after release: %+v", p2)
	}
}
