package fleetinventory

// TaskPrivacyIDs returns a task's origin and conversation ids followed by each agent's session id in order,
// preserving duplicates and empty ids.
func TaskPrivacyIDs[T any](origin, conversation string, agents []T, sessionID func(T) string) []string {
	out := make([]string, 0, len(agents)+2)
	out = append(out, origin, conversation)
	for _, agent := range agents {
		out = append(out, sessionID(agent))
	}
	return out
}
