// push_grading_effective.go is the hub-root seam for the pure push-grading evaluation and decision
// projection. The evaluator, legacy-reason adapter, notify_user level derivation, wire projection
// and composed decision live in internal/hub/pushburst/grading_effective.go. The root keeps the
// pushPolicy it builds at every delivery call and converts to pushburst.Policy at the seam; the
// historical lowercase symbols remain aliases/forwarders so the live and preview wiring is unchanged.
package hub

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
)

// Neutral outcomes keep their historical root spellings; the canonical string values live in pushburst.
const (
	pushGradingOutcomeHeld     = pushburst.OutcomeHeld
	pushGradingOutcomeSilenced = pushburst.OutcomeSilenced
	pushGradingOutcomeDeduped  = pushburst.OutcomeDeduped
)

type pushGradingOutcome = pushburst.GradingOutcome

// gradingPolicy projects the root pushPolicy onto the pure evaluator's policy shape.
func gradingPolicyOf(policy pushPolicy) pushburst.Policy {
	return pushburst.Policy{
		Kind:              policy.kind,
		Level:             policy.level,
		RelatedKey:        policy.relatedKey,
		Depth:             policy.depth,
		Track:             policy.track,
		MachineID:         policy.machineID,
		SessionID:         policy.sessionID,
		Manager:           policy.manager,
		Done:              policy.done,
		System:            policy.system,
		Asked:             policy.asked,
		DerivedLevel:      policy.derivedLevel,
		MainConv:          policy.mainConv,
		ScheduledBriefing: policy.scheduledBriefing,
		GateClass:         policy.gateClass,
	}
}

func legacyPushGradingReason(reason string) string {
	return pushburst.LegacyGradingReason(reason)
}

type pushGradingEvaluation = pushburst.GradingEvaluation

func applyPushGradingNotifyUserLevel(cfg pushGradingEffective, attnActive, isMain bool, explicitLevel, derivedLevel string, gateClass assistantwire.PushGateClass) string {
	return pushburst.ApplyNotifyUserLevel(cfg, attnActive, isMain, explicitLevel, derivedLevel, gateClass)
}

func wirePushGradingEffective(cfg pushGradingEffective) assistantwire.PushGradingEffective {
	return pushburst.WireGradingEffective(cfg)
}

func evaluatePushGradingDecision(
	now time.Time,
	cfg pushGradingEffective,
	baseCfg pushGradingEffective,
	attn assistantwire.Attention,
	lastAlert map[string]time.Time,
	policy pushPolicy,
) pushGradingEvaluation {
	return pushburst.EvaluateGradingDecision(now, cfg, baseCfg, attn, lastAlert, gradingPolicyOf(policy))
}
