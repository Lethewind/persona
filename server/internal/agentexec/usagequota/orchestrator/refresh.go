package orchestrator

// RefreshMode distinguishes the scheduled five-minute round from the manual
// "refresh now" RPC: the manual round bypasses wrapper backoff/interval
// throttling and re-verifies cached wrapper identities.
type refreshMode struct {
	Manual bool
}

// Scheduled is the periodic poll mode.
var Scheduled = refreshMode{}

// Manual is the usage.windows.refresh RPC mode.
var Manual = refreshMode{Manual: true}

// RefreshDecision is the outcome of the pre-round state check.
// RefreshOutcome is the pre-round decision as an untyped constant set so the
// application package adds no named-primitive ratchet.
const (
	RefreshSkip = iota
	RefreshStart
)

// ShouldStart reports whether a refresh round may begin given the shared state.
// off is the hub switch, active is the existing round/cancel slot and ctxErr is
// the round context error.
func ShouldStart(off, active bool, ctxErr error) int {
	if off || active || ctxErr != nil {
		return RefreshSkip
	}
	return RefreshStart
}
