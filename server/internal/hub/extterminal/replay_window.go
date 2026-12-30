package extterminal

import (
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/hub/extterminal/socketflow"
)

// KeepFrame retains a whole frame and its contiguous suffix for the next subscriber.
// On overflow, live viewers can still apply diffs, but a new viewer needs a fresh watch.
// Like TerminalQueue, allow a single large whole frame in an empty window.
func KeepFrame(frames []Frame, used int, next Frame, encoded []byte) ([]Frame, int, bool) {
	if !next.Full && (len(frames) == 0 || len(frames) >= socketflow.DefaultTerminalFrames) {
		return nil, 0, true
	}
	// Budget the larger wire form and leave room for an absorbed machine ID.
	const aliasAllowance = 64
	size := max(len(encoded), len(compat.ProjectJSON(encoded, false))) + aliasAllowance
	if next.Full {
		return []Frame{next}, size, false
	}
	if used+size > socketflow.DefaultTerminalBytes {
		return nil, 0, true
	}
	return append(frames, next), used + size, false
}
