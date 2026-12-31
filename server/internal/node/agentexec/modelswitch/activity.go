package modelswitch

// TurnOver reports whether a Claude Code pane is at rest from the held state:
// a Claude agent whose status is done/idle and whose switch is not restarting.
func TurnOver(agentKind string, hasAgent bool, status string, restarting bool) bool {
	if !hasAgent || (agentKind != "" && agentKind != "claude") {
		return false
	}
	return (status == "done" || status == "idle") && !restarting
}
