package agysubagent

// ShouldMarkStopped reports whether a local Antigravity companion row's subagents must be marked
// stopped immediately: either the session status itself is stopped, or the local companion reports
// the session inactive in ACP and no outside/Desktop process holds its presence lock.
func ShouldMarkStopped(statusStopped, starting, desktop, localAgyCompanion, acpKnown, acpActive, lockFreeOrMissing bool) bool {
	if statusStopped {
		return true
	}
	if starting || desktop || !localAgyCompanion {
		return false
	}
	if !acpKnown || acpActive {
		return false
	}
	return lockFreeOrMissing
}
