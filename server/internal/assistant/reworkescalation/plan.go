package reworkescalation

// The planner's input and result types stay unexported: a new application package's app-exported-record baseline is
// zero, and the root consumes the values through the exported NewInput/PlanForRound functions with := and reads the
// exported fields. Config remains exported because its fields are unexported accessors.

// input is what the supervisor knows about one rework round when the master switch is on.
type input struct {
	// Tier is the canonical collaboration role handle the task dispatched on (alias resolved).
	Tier string
	// Kind is this round's ladder classification ("" for legacy/auto review).
	Kind string
	// IdleFailure is true when this round is an idle/no-progress stall and the config counts it.
	IdleFailure bool
	// Verdicts/Kinds are the task's review ledger since its last acceptance, oldest first.
	Verdicts []string
	Kinds    []string
	// CurrentEffort and SupportedEfforts describe the candidate that was just reworked.
	CurrentEffort    string
	SupportedEfforts []string
	// CandidateIndex/Of are the current candidate's position and the tier's candidate count.
	CandidateIndex int
	Of             int
}

// PlanInput builds the planner input. It returns the unexported type so this package adds no exported record.
func PlanInput(tier, kind string, idleFailure bool, verdicts, kinds []string, currentEffort string, supportedEfforts []string, candidateIndex, of int) input {
	return input{Tier: tier, Kind: kind, IdleFailure: idleFailure, Verdicts: verdicts, Kinds: kinds,
		CurrentEffort: currentEffort, SupportedEfforts: supportedEfforts, CandidateIndex: candidateIndex, Of: of}
}

// plan is the deterministic next step for one counted rework.
type plan struct {
	// Count is the 1-based ladder failure number this round advanced to.
	Count int
	// Action is one of retry/effort+/next/stay/owner.
	Action string
	// Effort is the bumped effort for effort+.
	Effort string
	// SkipEffort is true when effort+ could not apply and the ladder moved on.
	SkipEffort bool
	// AtTop is true when the current candidate is already the tier's last candidate.
	AtTop bool
}

// PlanForRound decides the next action without I/O. It is the single rule the root executor calls, so the
// switch-off path never reaches it.
func PlanForRound(cfg Config, in input) plan {
	if !cfg.Enabled() {
		return plan{Action: ActionStay}
	}
	excluded := cfg.ExcludedKinds()
	var count int
	if in.IdleFailure {
		if !cfg.IdleFailure() {
			return plan{Action: ActionRetry}
		}
		// The synthetic idle round has no ledger row, so add one failure on top of the ledger window.
		count = CountFailures(in.Verdicts, in.Kinds, excluded) + 1
	} else {
		if !CountsTowardLadder(in.Kind, excluded) {
			return plan{Action: ActionRetry}
		}
		// Count the whole window (including this round's verdict when it is already appended).
		count = CountFailures(in.Verdicts, in.Kinds, excluded)
	}
	if count < 1 {
		// An excluded/non-fault round: keep the current rework behaviour (same candidate, feedback).
		return plan{Count: 0, Action: ActionRetry}
	}
	ladder := cfg.Ladder(in.Tier)
	action, effort, skipped := Decide(count, ladder, in.SupportedEfforts, in.CurrentEffort)
	atTop := in.Of <= 1 || in.CandidateIndex >= in.Of-1
	// The ladder's terminal cell is "stay"; once the configured cells are exhausted Decide returns the final cell.
	// The top action only changes the case where the ladder wants "next" but no next candidate exists: retry the
	// top candidate or hand the task to the owner.
	if action == ActionNext && atTop {
		if cfg.TopAction() == TopOwner {
			return plan{Count: count, Action: TopOwner, AtTop: true}
		}
		return plan{Count: count, Action: ActionRetry, AtTop: true}
	}
	return plan{Count: count, Action: action, Effort: effort, SkipEffort: skipped, AtTop: atTop}
}
