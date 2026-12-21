package modelswitch

import "time"

// TookUpAgain reports whether a session a switch left at `left` has since been
// taken up: it is live again, or a newer pending switch was picked after left.
func TookUpAgain(live bool, pendingAt time.Time, hasPending bool, left time.Time) bool {
	if live {
		return true
	}
	return hasPending && pendingAt.After(left)
}

// TurnOver reports whether a Claude Code pane is at rest from the held state:
// a Claude agent whose status is done/idle and whose switch is not restarting.
func TurnOver(agentKind string, hasAgent bool, status string, restarting bool) bool {
	if !hasAgent || (agentKind != "" && agentKind != "claude") {
		return false
	}
	return (status == "done" || status == "idle") && !restarting
}
