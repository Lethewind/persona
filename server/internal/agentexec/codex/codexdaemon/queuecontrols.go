package codexdaemon

// OwnerQueueControls decides the two queue action affordances for a thread
// under its connected app-server owner (ownerQueueControls). Edit and Delete
// withdraw a queued submission for a top-level thread (#25130); Send now is
// enabled only when idle after an interrupted turn, where Codex pauses
// auto-drain until thread/queue/start resumes it (#34268).
//
// hasWire says the owner connection has a live wire; topLevel is t.parent=="".
// Returns (edit, sendNow).
func OwnerQueueControls(hasWire, topLevel, interrupted, turnEmpty, working, blocked bool) (edit, sendNow bool) {
	open := hasWire && topLevel
	sendNow = open && interrupted && turnEmpty && !working && !blocked
	return open, sendNow
}
