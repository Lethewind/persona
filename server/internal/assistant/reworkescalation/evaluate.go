package reworkescalation

import "context"

// Observation is the authoritative, de-duplicated evidence for one execution-phase
// event. The hub fills every field from its own ledger and trusted detectors; the
// policy plugin is stateless and never sees this type. Fields are unexported on
// purpose: this library adds no exported record, and callers build the value through
// NewObservation/With* and read the verdict through Evaluation getters.
type Observation struct {
	todoID       string
	triggerID    string
	failureID    string
	signal       string
	qualityCount *int // nil = missing; a present 0 is a real zero, distinct from missing
	stallConfirm bool
	reclassified bool // this failure moved from the stall bucket to the quality bucket
	evidence     []string
	consumed     []string // failure ids whose action the hub already consumed
}

// NewObservation starts an empty observation.
func NewObservation() Observation { return Observation{} }

// WithTodo sets the task id (opaque, echoed only in evidence/identity checks).
func (o Observation) WithTodo(id string) Observation { o.todoID = id; return o }

// WithTrigger sets this event's stable trigger id.
func (o Observation) WithTrigger(id string) Observation { o.triggerID = id; return o }

// WithFailure sets the stable failure id shared across signals for one root cause.
func (o Observation) WithFailure(id string) Observation { o.failureID = id; return o }

// WithSignal sets the closed signal vocabulary (none/progress/external/decision/
// stalled/quality). Unknown values never escalate.
func (o Observation) WithSignal(s string) Observation { o.signal = s; return o }

// WithQualityFailures sets the de-duplicated quality-failure count for the current
// acceptance cycle, including this event.
func (o Observation) WithQualityFailures(n int) Observation {
	c := n
	o.qualityCount = &c
	return o
}

// WithQualityCountMissing records that no authoritative count exists. Missing is
// distinct from zero and must never be guessed into an escalation.
func (o Observation) WithQualityCountMissing() Observation {
	o.qualityCount = nil
	return o
}

// WithStallConfirmed records whether the stall was confirmed across supervision
// windows with healthy observation. An unconfirmed stall never escalates.
func (o Observation) WithStallConfirmed(v bool) Observation { o.stallConfirm = v; return o }

// WithReclassified marks that this same failure was first reported as stalled and is
// now proven to be a quality defect. The stall bucket is withdrawn atomically; the
// quality count is the single authority, so the failure is never counted twice.
func (o Observation) WithReclassified(v bool) Observation { o.reclassified = v; return o }

// WithEvidence attaches evidence references (work-event ids, signal keys).
func (o Observation) WithEvidence(refs ...string) Observation {
	o.evidence = append(slicesClone(o.evidence), refs...)
	return o
}

// WithConsumedFailures lists failure ids whose execution action the hub already
// consumed. A repeated event for one is a no-op proposal, never a second dispatch.
func (o Observation) WithConsumedFailures(ids ...string) Observation {
	o.consumed = append(slicesClone(o.consumed), ids...)
	return o
}

func slicesClone(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

// Evaluation is the deterministic proposal for one observation. It is a proposal
// only: the hub validates identity, locks, budgets, switches, lease and the safe
// point, then owns execution and the lease. Fields stay unexported.
type Evaluation struct {
	signal         string
	action         string
	reason         string
	triggerID      string
	failureID      string
	qualityCount   int
	qualityPresent bool
	stallConfirmed bool
	escalate       bool
	reclassified   bool
	consumed       bool
	evidence       []string
}

// Signal is the observed signal the verdict was built from.
func (e Evaluation) Signal() string { return e.signal }

// Action is keep/retry/handoff. The hub maps handoff to action=handoff plus the
// whitelisted next route; keep is serialized as action=keep.
func (e Evaluation) Action() string { return e.action }

// Reason is the stable machine-readable reason code.
func (e Evaluation) Reason() string { return e.reason }

// TriggerID echoes the event trigger id.
func (e Evaluation) TriggerID() string { return e.triggerID }

// FailureID echoes the cross-signal failure id.
func (e Evaluation) FailureID() string { return e.failureID }

// QualityFailures returns the authoritative count and whether it was present.
func (e Evaluation) QualityFailures() (int, bool) { return e.qualityCount, e.qualityPresent }

// StallConfirmed reports the confirmation bit used.
func (e Evaluation) StallConfirmed() bool { return e.stallConfirmed }

// Escalate reports whether the proposal asks the hub to move to the next candidate
// (handoff). Retry keeps the same candidate and is not an escalation.
func (e Evaluation) Escalate() bool { return e.escalate }

// Reclassified reports a stall-to-quality bucket move.
func (e Evaluation) Reclassified() bool { return e.reclassified }

// Consumed reports that the failure's action was already consumed.
func (e Evaluation) Consumed() bool { return e.consumed }

// Evidence returns the evidence references.
func (e Evaluation) Evidence() []string { return slicesClone(e.evidence) }

// Evaluate is the rework line's boundary (dispatch-contract table: Evaluate). It is
// a pure, stateless decision over one authoritative observation. It never executes,
// never mutates counts and never touches the lease; the hub accumulates nothing here.
// The context is reserved for the interface shape and future bounded reads; the rule
// itself needs no I/O.
func Evaluate(_ context.Context, o Observation) Evaluation {
	e := Evaluation{
		signal:         o.signal,
		action:         ActionKeep,
		triggerID:      o.triggerID,
		failureID:      o.failureID,
		stallConfirmed: o.stallConfirm,
		reclassified:   o.reclassified,
		evidence:       slicesClone(o.evidence),
	}
	if o.qualityCount != nil {
		e.qualityCount = *o.qualityCount
		e.qualityPresent = true
	}

	// A consumed failure is idempotent: replay must never propose a second action.
	if o.failureID != "" && containsString(o.consumed, o.failureID) {
		e.consumed = true
		e.reason = ReasonSameFailureConsumed
		return e
	}

	// Execution actions require stable identities; a missing id can never become a
	// handoff even when the signal looks severe.
	identityOK := o.triggerID != "" && o.failureID != ""

	switch o.signal {
	case SignalQuality:
		return evaluateQuality(o, e, identityOK)
	case SignalStalled:
		return evaluateStalled(o, e, identityOK)
	case SignalExternal:
		// External input is isolated from the quality/stall buckets: the wait line
		// owns condition waits, this line never escalates on it.
		e.reason = ReasonExternalIsolated
		return e
	case SignalDecision:
		// An owner decision gates the work; waiting freezes stall accounting.
		e.reason = ReasonDecisionIsolated
		return e
	case SignalProgress:
		e.reason = ReasonProgress
		return e
	case SignalNone, "":
		e.reason = ReasonNoAction
		return e
	default:
		// Unknown classification follows the original dispatch: never guess.
		e.reason = ReasonNoAction
		return e
	}
}

func evaluateQuality(o Observation, e Evaluation, identityOK bool) Evaluation {
	// Missing count and explicit zero are both non-escalating; they differ in the
	// reason so the hub can expose the evidence gap instead of treating it as pass.
	if o.qualityCount == nil {
		e.reason = ReasonQualityCountMissing
		return e
	}
	n := *o.qualityCount
	if n <= 0 {
		e.reason = ReasonQualityStay
		return e
	}
	if n == qualityRetryCount {
		// First counted quality failure: same candidate, verbatim feedback retry.
		e.action = ActionRetry
		e.reason = ReasonQualityRetry
		return e
	}
	if n == qualityHandoffCount {
		if !identityOK {
			e.reason = ReasonMissingIdentity
			return e
		}
		e.action = ActionHandoff
		e.escalate = true
		e.reason = ReasonQualityHandoff
		return e
	}
	// Beyond the second failure the ladder stays on the current candidate; the
	// existing total cap still turns a stuck task into the owner.
	e.reason = ReasonQualityStay
	return e
}

func evaluateStalled(o Observation, e Evaluation, identityOK bool) Evaluation {
	// Unconfirmed stall (evidence gap, single window, observation fault) never
	// auto-switches a model.
	if !o.stallConfirm {
		e.reason = ReasonStallNotConfirmed
		return e
	}
	// One-week observation trial (owner decision 2026-12-16): even a confirmed
	// stall is only marked for supervisor sampling. No hand-off proposal is emitted
	// until the seven-day review; identity is still validated for the mark record.
	if !identityOK {
		e.reason = ReasonMissingIdentity
		return e
	}
	e.reason = ReasonStallObservationTrial
	return e
}

func containsString(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}
