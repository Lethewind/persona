package autopull

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestBuildDirectionRowAndPredictOutcome(t *testing.T) {
	now := time.Date(2026, 12, 4, 14, 0, 0, 0, time.UTC)

	// Expired backoff: QualityBackoffActive must be false while keeping Streak=2 and Reason.
	rowExpired := BuildDirectionRow(
		NewDirectionStatusInput("lead1", "Alpha", now).
			WithInventory(0, 1, 0, 0, 0, false).
			WithRepoAndQuality(1, QualityState{
				effectiveCooldown: 48 * time.Hour,
				backoffActive:     false,
				consecutiveBad:    2,
				reason:            "2 consecutive rejections",
			}).
			WithMode(true, true, true, true).
			WithHealth(true, false, true, true, true, "", false, nil),
	)
	if rowExpired.QualityBackoffActive || rowExpired.QualityBackoffStreak != 2 || rowExpired.ReplenishCooldownHours != 48 {
		t.Fatalf("expired backoff row mismatch: %+v", rowExpired)
	}
	if rowExpired.LastOutcome != assistantwire.SelfCheckAutopullNotYetSwept {
		t.Fatalf("expected not_yet_swept when expired backoff allows replenish, got %q", rowExpired.LastOutcome)
	}

	// Zero reachable devices predicts leader_offline before quota_limit/no_headroom.
	if got := PredictOutcome(DirectionStatusInput{
		anyReachable: false, quotaBlocked: true, anyHeadroom: false,
	}); got != assistantwire.SelfCheckAutopullLeaderOffline {
		t.Fatalf("0 reachable predicted %q, want leader_offline", got)
	}

	// Un-swept replenish invokes replenishCapOutcomeFn to report no_headroom/quota_limit.
	if got := PredictOutcome(DirectionStatusInput{
		effectiveCap: 1, boundRepoCount: 1, replenishActive: true, replenishStateLoaded: true,
		anyReachable: true, anyHeadroom: true, dirMachineOnline: true, dirSessionReadOK: true,
		replenishCapOutcomeFn: func() assistantwire.SelfCheckAutopullOutcome {
			return assistantwire.SelfCheckAutopullNoHeadroom
		},
	}); got != assistantwire.SelfCheckAutopullNoHeadroom {
		t.Fatalf("un-swept replenish cap predicted %q, want no_headroom", got)
	}

	// Unloaded replenish state must not falsely predict replenish not_yet_swept.
	if got := PredictOutcome(DirectionStatusInput{
		effectiveCap: 1, boundRepoCount: 1, replenishActive: true, replenishStateLoaded: false,
		anyReachable: true, anyHeadroom: true, dirMachineOnline: true, dirSessionReadOK: true,
	}); got != assistantwire.SelfCheckAutopullNoReadyTodos {
		t.Fatalf("unloaded replenish predicted %q, want no_ready_todos", got)
	}

	// Disabled mode always overrides outcome to disabled.
	rowOff := BuildDirectionRow(DirectionStatusInput{
		directionID: "lead1", activeMode: false, hasRecordedSweep: true,
		recordedSweep: dirSweep{outcome: assistantwire.SelfCheckAutopullWoken, at: now},
	})
	if rowOff.LastOutcome != assistantwire.SelfCheckAutopullDisabled {
		t.Fatalf("disabled mode outcome = %q, want disabled", rowOff.LastOutcome)
	}

	// outcomes mode: activeMode=true with replenishActive=false predicts ready-todo sweeps
	// normally, while falling through to no_ready_todos / all_rest_or_external instead of replenish.
	outcomesReady := BuildDirectionRow(
		NewDirectionStatusInput("lead1", "Alpha", now).
			WithInventory(0, 1, 1, 1, 0, false).
			WithRepoAndQuality(1, QualityState{effectiveCooldown: 24 * time.Hour}).
			WithMode(true, true, false, true).
			WithHealth(true, false, true, true, true, "", false, nil),
	)
	if outcomesReady.LastOutcome != assistantwire.SelfCheckAutopullNotYetSwept {
		t.Fatalf("outcomes ready outcome = %q, want not_yet_swept", outcomesReady.LastOutcome)
	}
	outcomesEmpty := BuildDirectionRow(
		NewDirectionStatusInput("lead1", "Alpha", now).
			WithInventory(0, 1, 0, 0, 0, false).
			WithRepoAndQuality(1, QualityState{effectiveCooldown: 24 * time.Hour}).
			WithMode(true, true, false, true).
			WithHealth(true, false, true, true, true, "", false, nil),
	)
	if outcomesEmpty.LastOutcome != assistantwire.SelfCheckAutopullNoReadyTodos {
		t.Fatalf("outcomes empty repo-bound outcome = %q, want no_ready_todos", outcomesEmpty.LastOutcome)
	}

	// Gate order parity with tick: headroom/offline/at_cap/cooldown/leaderStatus/pickErr precede quota_limit,
	// while quota_limit precedes readyCount > 0 (P2-4).
	baseIn := DirectionStatusInput{
		effectiveCap: 1, readyCount: 1, anyReachable: true, anyHeadroom: true,
		dirMachineOnline: true, dirSessionReadOK: true, quotaBlocked: true, until: now, cooldown: 30 * time.Minute,
	}
	if got := PredictOutcome(baseIn); got != assistantwire.SelfCheckAutopullQuotaLimit {
		t.Fatalf("quotaBlocked with readyCount=1 = %q, want quota_limit", got)
	}
	atCap := baseIn
	atCap.active = 1
	if got := PredictOutcome(atCap); got != assistantwire.SelfCheckAutopullAtCap {
		t.Fatalf("atCap + quotaBlocked = %q, want at_cap", got)
	}
	inCD := baseIn
	inCD.lastWakeAt = now.Add(-5 * time.Minute)
	if got := PredictOutcome(inCD); got != assistantwire.SelfCheckAutopullCooldown {
		t.Fatalf("cooldown + quotaBlocked = %q, want cooldown", got)
	}
	busy := baseIn
	busy.leaderStatus = assistantwire.SelfCheckAutopullLeaderBusy
	if got := PredictOutcome(busy); got != assistantwire.SelfCheckAutopullLeaderBusy {
		t.Fatalf("leaderBusy + quotaBlocked = %q, want leader_busy", got)
	}
	noHeadroom := baseIn
	noHeadroom.anyHeadroom = false
	if got := PredictOutcome(noHeadroom); got != assistantwire.SelfCheckAutopullNoHeadroom {
		t.Fatalf("noHeadroom + quotaBlocked = %q, want no_headroom", got)
	}

	// ResolveStatusQuotaDetail staleness and partial-limit rules (P1-6).
	future := now.Add(time.Hour)
	expired := now.Add(-time.Minute)
	snap := StatusSnapshot{lastQuotaLimitDetail: &assistantwire.SelfCheckAutopullQuotaLimitDetail{Launcher: "relay", Model: "m-old", ResetAt: future}}
	live := &assistantwire.SelfCheckAutopullQuotaLimitDetail{Launcher: "relay", Model: "m-live", ResetAt: future}
	// not_yet_swept with a wakeable direction suppresses partial-limit detail.
	if got := ResolveStatusQuotaDetail(true, assistantwire.SelfCheckAutopullNotYetSwept, now, snap, live, true, true, false); got != nil {
		t.Fatalf("not_yet_swept with wakeable dir should suppress detail, got %+v", got)
	}
	// not_yet_swept with no wakeable direction returns live detail.
	if got := ResolveStatusQuotaDetail(true, assistantwire.SelfCheckAutopullNotYetSwept, now, snap, live, true, false, false); got == nil || got.Model != "m-live" {
		t.Fatalf("not_yet_swept all blocked = %+v, want m-live", got)
	}
	// quota_limit recovered live (no live quota, no unknown dir) returns nil.
	if got := ResolveStatusQuotaDetail(true, assistantwire.SelfCheckAutopullQuotaLimit, now, snap, nil, false, false, false); got != nil {
		t.Fatalf("live-recovered quota_limit should return nil, got %+v", got)
	}
	// quota_limit with expired snap detail returns nil even when hasUnknownDir.
	expSnap := StatusSnapshot{lastQuotaLimitDetail: &assistantwire.SelfCheckAutopullQuotaLimitDetail{Launcher: "relay", Model: "m-exp", ResetAt: expired}}
	if got := ResolveStatusQuotaDetail(true, assistantwire.SelfCheckAutopullQuotaLimit, now, expSnap, nil, false, false, true); got != nil {
		t.Fatalf("expired snap detail should return nil, got %+v", got)
	}
	// quota_limit with non-expired snap detail preserved when hasUnknownDir and nothing wakeable.
	if got := ResolveStatusQuotaDetail(true, assistantwire.SelfCheckAutopullQuotaLimit, now, snap, nil, false, false, true); got == nil || got.Model != "m-old" {
		t.Fatalf("unknown dir quota_limit = %+v, want m-old", got)
	}
}
