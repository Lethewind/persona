package reworkescalation

// Execution phase signal vocabulary shared with the hub dispatch contract
// (dispatch-contract.md batches 3 and 6). The rework line owns the authoritative
// de-duplicated counts and stall evidence; the policy plugin is stateless and the
// hub owns the lease, hand-off and every execution. This package only decides and
// proposes.
const (
	SignalNone     = "none"
	SignalProgress = "progress"
	SignalExternal = "external"
	SignalDecision = "decision"
	SignalStalled  = "stalled"
	SignalQuality  = "quality"
)

// Proposal actions in the execution phase. They mirror the contract's closed set;
// the hub maps handoff to its action=handoff plus the whitelisted next route.
// ActionRetry is already the ladder cell constant in ladder.go.
const (
	ActionKeep    = "keep"
	ActionHandoff = "handoff"
)

// Reason codes are stable, machine-readable and never user prose.
const (
	ReasonQualityRetry        = "quality_first_failure_retry"
	ReasonQualityHandoff      = "quality_second_failure_handoff"
	ReasonQualityStay         = "quality_beyond_second_stay"
	ReasonQualityCountMissing = "quality_count_missing"
	ReasonStallNotConfirmed   = "stall_not_confirmed"
	ReasonStallHandoff        = "stall_confirmed_handoff"
	// ReasonStallObservationTrial: the 2026-12-16 one-week observation trial. Even a
	// confirmed stall is only marked and sampled; no correction, wait or model switch
	// is proposed until the seven-day review decides.
	ReasonStallObservationTrial = "stall_observation_trial"
	ReasonExternalIsolated      = "external_input_isolated"
	ReasonDecisionIsolated      = "decision_wait_isolated"
	ReasonProgress              = "progress_continue"
	ReasonNoAction              = "no_action"
	ReasonSameFailureConsumed   = "same_failure_consumed"
	ReasonReclassifiedToQuality = "stall_reclassified_to_quality"
	ReasonMissingIdentity       = "missing_trigger_or_failure_id"
)

// qualityRetryCount is the 1-based failure that keeps the same candidate: 1 retry.
// The second counted failure proposes the next candidate (handoff); later rounds stay.
const (
	qualityRetryCount   = 1
	qualityHandoffCount = 2
)
