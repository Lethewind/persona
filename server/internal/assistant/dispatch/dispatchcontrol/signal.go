package dispatchcontrol

// ReviewSignal is satisfied by reworkescalation.Evaluation. Counts and
// classification stay with the review owner, including replay detection.
type ReviewSignal interface {
	Signal() string
	Action() string
	TriggerID() string
	FailureID() string
	QualityFailures() (int, bool)
	StallConfirmed() bool
	Consumed() bool
	Escalate() bool
}

func ExecutionSnapshot(base Snapshot, current string, review ReviewSignal) (Snapshot, error) {
	if review == nil || review.Consumed() || review.TriggerID() == "" || base.Todo == "" || base.Attempt == "" || base.Revision == "" || base.Requirements == "" {
		return Snapshot{}, ErrRejected
	}
	base.Phase = "execution"
	base.Current = current
	base.Signal = review.Signal()
	base.Trigger, base.Failure = review.TriggerID(), review.FailureID()
	base.Failures = nil
	base.Confirmed = false
	switch base.Signal {
	case "quality":
		if base.Failure == "" {
			return Snapshot{}, ErrRejected
		}
		if n, ok := review.QualityFailures(); ok {
			if n < 0 {
				return Snapshot{}, ErrRejected
			}
			base.Failures = &n
			base.Locked = base.Locked || !(n == 1 && review.Action() == "retry" || n == 2 && review.Action() == "handoff" && review.Escalate())
		} else {
			base.Locked = true
		}
	case "stalled":
		base.Confirmed = review.StallConfirmed()
		base.Locked = true
	case "progress", "none":
		base.Locked = true
	case "external", "decision":
	default:
		return Snapshot{}, ErrRejected
	}
	return WithActionKey(base), nil
}
