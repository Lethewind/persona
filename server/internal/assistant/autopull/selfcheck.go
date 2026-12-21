package autopull

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// DirectionStatusInput carries the pre-gathered read-only signals needed to build
// one SelfCheckAutopullDirection row and predict its outcome when un-swept.
type DirectionStatusInput struct {
	directionID           string
	name                  string
	active                int
	effectiveCap          int
	readyCount            int
	openCount             int
	restOrExternalCount   int
	hasPendingDecision    bool
	boundRepoCount        int
	quality               QualityState
	lastWakeAt            time.Time
	recordedSweep         dirSweep
	hasRecordedSweep      bool
	activeMode            bool
	replenishEnabled      bool
	replenishActive       bool
	replenishStateLoaded  bool
	cooldown              time.Duration
	until                 time.Time
	anyReachable          bool
	quotaBlocked          bool
	anyHeadroom           bool
	dirMachineOnline      bool
	dirSessionReadOK      bool
	leaderStatus          assistantwire.SelfCheckAutopullOutcome
	pickErr               bool
	replenishCapOutcomeFn func() assistantwire.SelfCheckAutopullOutcome
}

// NewDirectionStatusInput starts building a self-check projection input for one direction.
func NewDirectionStatusInput(directionID, name string, until time.Time) DirectionStatusInput {
	return DirectionStatusInput{directionID: directionID, name: name, until: until}
}

// WithInventory populates active/cap/to-do inventory counts and pending-decision state.
func (in DirectionStatusInput) WithInventory(active, effectiveCap, ready, open, restOrExternal int, hasPendingDecision bool) DirectionStatusInput {
	in.active = active
	in.effectiveCap = effectiveCap
	in.readyCount = ready
	in.openCount = open
	in.restOrExternalCount = restOrExternal
	in.hasPendingDecision = hasPendingDecision
	return in
}

// WithRepoAndQuality attaches repository binding count and computed replenishment quality state.
func (in DirectionStatusInput) WithRepoAndQuality(boundRepoCount int, quality QualityState) DirectionStatusInput {
	in.boundRepoCount = boundRepoCount
	in.quality = quality
	return in
}

// WithMode attaches the autopull/replenishment activation flags and durable-state readiness.
func (in DirectionStatusInput) WithMode(activeMode, replenishEnabled, replenishActive, replenishStateLoaded bool) DirectionStatusInput {
	in.activeMode = activeMode
	in.replenishEnabled = replenishEnabled
	in.replenishActive = replenishActive
	in.replenishStateLoaded = replenishStateLoaded
	return in
}

// WithSnapshot attaches wake/sweep history and cooldown from a StatusSnapshot.
func (in DirectionStatusInput) WithSnapshot(snap StatusSnapshot) DirectionStatusInput {
	in.lastWakeAt = snap.LastWake(in.directionID)
	in.cooldown = snap.Cooldown()
	if outcome, at, ok := snap.LastDirOutcome(in.directionID); ok {
		in.recordedSweep = dirSweep{outcome: outcome, at: at}
		in.hasRecordedSweep = true
	}
	return in
}

// WithHealth attaches fleet reachability, quota, headroom, leader status, and replenish capacity callback.
func (in DirectionStatusInput) WithHealth(anyReachable, quotaBlocked, anyHeadroom, dirMachineOnline, dirSessionReadOK bool, leaderStatus assistantwire.SelfCheckAutopullOutcome, pickErr bool, replenishCapFn func() assistantwire.SelfCheckAutopullOutcome) DirectionStatusInput {
	in.anyReachable = anyReachable
	in.quotaBlocked = quotaBlocked
	in.anyHeadroom = anyHeadroom
	in.dirMachineOnline = dirMachineOnline
	in.dirSessionReadOK = dirSessionReadOK
	in.leaderStatus = leaderStatus
	in.pickErr = pickErr
	in.replenishCapOutcomeFn = replenishCapFn
	return in
}

// BuildDirectionRow projects DirectionStatusInput onto the wire-level self-check row.
func BuildDirectionRow(in DirectionStatusInput) assistantwire.SelfCheckAutopullDirection {
	row, _ := BuildDirectionRowWithLive(in)
	return row
}

// BuildDirectionRowWithLive projects DirectionStatusInput onto the wire-level self-check row and
// also returns the live predicted outcome (independent of any recordedSweep on in).
func BuildDirectionRowWithLive(in DirectionStatusInput) (assistantwire.SelfCheckAutopullDirection, assistantwire.SelfCheckAutopullOutcome) {
	row := assistantwire.SelfCheckAutopullDirection{
		DirectionID:         wireids.ConversationID(in.directionID),
		Name:                in.name,
		Active:              in.active,
		Cap:                 in.effectiveCap,
		ReadyCount:          in.readyCount,
		OpenCount:           in.openCount,
		RestOrExternalCount: in.restOrExternalCount,
		HasBoundRepo:        in.boundRepoCount > 0,
		BoundRepoCount:      in.boundRepoCount,
		LastWakeAt:          in.lastWakeAt,
		LastReplenishWakeAt: in.quality.lastWakeAt,
	}
	if in.replenishEnabled || in.quality.inCooldown || in.quality.backoffActive || in.quality.consecutiveBad > 0 {
		row.ReplenishCooldownHours = int(in.quality.effectiveCooldown / time.Hour)
	}
	if in.quality.inCooldown || in.quality.backoffActive {
		row.ReplenishCooldownActive = true
		row.ReplenishCooldownUntil = in.quality.cooldownUntil
	}
	if in.quality.backoffActive {
		row.QualityBackoffActive = true
		row.QualityBackoffStreak = in.quality.consecutiveBad
		row.QualityBackoffReason = in.quality.reason
	} else if in.quality.consecutiveBad >= QualityBackoffMinStreak {
		row.QualityBackoffStreak = in.quality.consecutiveBad
		row.QualityBackoffReason = in.quality.reason
	}
	if in.hasRecordedSweep {
		row.LastSweepAt = in.recordedSweep.at
		row.LastOutcome = in.recordedSweep.outcome
	}
	if !in.activeMode {
		row.LastOutcome = assistantwire.SelfCheckAutopullDisabled
		return row, assistantwire.SelfCheckAutopullDisabled
	}
	live := PredictOutcome(in)
	if row.LastOutcome == "" {
		row.LastOutcome = live
	}
	return row, live
}

// PredictOutcome mirrors the exact tick gate order when evaluating live direction readiness.
func PredictOutcome(in DirectionStatusInput) assistantwire.SelfCheckAutopullOutcome {
	switch {
	case !in.anyReachable:
		return assistantwire.SelfCheckAutopullLeaderOffline
	case !in.anyHeadroom:
		return assistantwire.SelfCheckAutopullNoHeadroom
	case !in.dirMachineOnline || !in.dirSessionReadOK:
		return assistantwire.SelfCheckAutopullLeaderOffline
	case in.active >= in.effectiveCap:
		return assistantwire.SelfCheckAutopullAtCap
	case WithinRecentWindow(in.lastWakeAt, in.until, in.cooldown):
		return assistantwire.SelfCheckAutopullCooldown
	case in.leaderStatus != "":
		return in.leaderStatus
	case in.pickErr:
		return assistantwire.SelfCheckAutopullLeaderBusy
	case in.quotaBlocked:
		return assistantwire.SelfCheckAutopullQuotaLimit
	case in.readyCount > 0:
		return assistantwire.SelfCheckAutopullNotYetSwept
	case in.replenishActive && in.replenishStateLoaded && in.active == 0:
		switch {
		case in.hasPendingDecision:
			return assistantwire.SelfCheckAutopullPendingDecision
		case in.boundRepoCount == 0:
			return assistantwire.SelfCheckAutopullNoBoundRepo
		case in.quality.backoffActive:
			return assistantwire.SelfCheckAutopullQualityBackoff
		case in.quality.inCooldown:
			return assistantwire.SelfCheckAutopullCooldown
		default:
			if in.replenishCapOutcomeFn != nil {
				if capOutcome := in.replenishCapOutcomeFn(); capOutcome != "" {
					return capOutcome
				}
			}
			return assistantwire.SelfCheckAutopullNotYetSwept
		}
	case in.openCount > 0 && in.restOrExternalCount > 0:
		return assistantwire.SelfCheckAutopullAllRestOrExternal
	default:
		return assistantwire.SelfCheckAutopullNoReadyTodos
	}
}

// SortDirections sorts self-check direction rows deterministically by DirectionID.
func SortDirections(rows []assistantwire.SelfCheckAutopullDirection) {
	slices.SortFunc(rows, func(a, b assistantwire.SelfCheckAutopullDirection) int {
		return strings.Compare(string(a.DirectionID), string(b.DirectionID))
	})
}

// NewStatusShell initializes the read-only SelfCheckAutopullStatus header from mode flags and snap.
func NewStatusShell(enabled, replenishEnabled, activeMode, replenishActive, replenishStateLoaded bool, policy, supMode string, snap StatusSnapshot) *assistantwire.SelfCheckAutopullStatus {
	out := &assistantwire.SelfCheckAutopullStatus{
		Enabled:             enabled,
		ReplenishEnabled:    replenishEnabled,
		OrchestrationPolicy: policy,
		SupervisionMode:     supMode,
		Active:              activeMode,
		ReplenishActive:     replenishActive,
		Unknown:             !replenishStateLoaded,
		LastSweepAt:         snap.LastSweepAt(),
		Directions:          []assistantwire.SelfCheckAutopullDirection{},
	}
	if !snap.recovery.EvaluatedAt.IsZero() {
		out.StallRecovery = &snap.recovery
	}
	if !snap.idle.EvaluatedAt.IsZero() {
		out.IdleCapacity = &snap.idle
	}
	switch {
	case !activeMode:
		out.LastSweepOutcome = assistantwire.SelfCheckAutopullDisabled
	case snap.LastSweepOutcome() != "":
		out.LastSweepOutcome = snap.LastSweepOutcome()
	default:
		out.LastSweepOutcome = assistantwire.SelfCheckAutopullNotYetSwept
	}
	return out
}

// PolicyBlockedRow builds the self-check row for a direction whose leader is blocked by policy.
func PolicyBlockedRow(dirID, name string, capLimit int, activeMode bool, snap StatusSnapshot) assistantwire.SelfCheckAutopullDirection {
	row := assistantwire.SelfCheckAutopullDirection{
		DirectionID: wireids.ConversationID(dirID),
		Name:        name,
		Cap:         capLimit,
		LastWakeAt:  snap.LastWake(dirID),
		LastOutcome: assistantwire.SelfCheckAutopullPolicyBlocked,
	}
	if !activeMode {
		row.LastOutcome = assistantwire.SelfCheckAutopullDisabled
	}
	if _, recAt, hasRec := snap.LastDirOutcome(dirID); hasRec {
		row.LastSweepAt = recAt
	}
	return row
}

// ResolveStatusQuotaDetail selects the diagnostic quota-limit detail shown on SelfCheckAutopullStatus,
// dropping expired or live-recovered details and suppressing partial-limit detail when another direction
// is currently wakeable.
func ResolveStatusQuotaDetail(
	activeMode bool,
	outcome assistantwire.SelfCheckAutopullOutcome,
	until time.Time,
	snap StatusSnapshot,
	live *assistantwire.SelfCheckAutopullQuotaLimitDetail,
	hasLiveQuotaBlock, hasLiveWakeable, hasUnknownDir bool,
) *assistantwire.SelfCheckAutopullQuotaLimitDetail {
	if !activeMode {
		return nil
	}
	nonExpired := func(d *assistantwire.SelfCheckAutopullQuotaLimitDetail) *assistantwire.SelfCheckAutopullQuotaLimitDetail {
		if d == nil || (!d.ResetAt.IsZero() && !until.IsZero() && !d.ResetAt.After(until)) {
			return nil
		}
		return CloneQuotaDetail(d)
	}
	switch outcome {
	case assistantwire.SelfCheckAutopullNotYetSwept:
		if hasLiveQuotaBlock && !hasLiveWakeable {
			return nonExpired(live)
		}
		return nil
	case assistantwire.SelfCheckAutopullQuotaLimit:
		if hasLiveWakeable {
			return nil
		}
		if hasLiveQuotaBlock {
			if d := nonExpired(live); d != nil {
				return d
			}
		}
		if hasUnknownDir {
			return nonExpired(snap.LastQuotaLimitDetail())
		}
		return nil
	default:
		return nil
	}
}
