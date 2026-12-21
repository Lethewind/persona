package node

import (
	"time"
)

// The refusal cadence constant and line renderer live in
// agentexec/codex/codexdaemon (RejectEvery / RejectLine, W10-1a2). This file
// keeps the registry mutex-owned entry points; the transition book is the
// codexdaemon.RejectLog held by codexRegistry.

// noteRejected records that a handshake to endpoint was refused with status at at, and returns the lines to log:
// the first refusal of an (endpoint, status) at once; then one line on the first refusal at least
// codexdaemon.RejectEvery after the previous line; on a status change, a flush of the old status's pending count
// (with its own last_at) and the new status's first line. Callers hold r.mu.
func (r *codexRegistry) noteRejected(endpoint string, status int, at time.Time) []string {
	return r.rejectLog.NoteRejected(endpoint, status, at)
}

// noteReached forgets endpoint's refusals: its handshake went through. Callers hold r.mu.
func (r *codexRegistry) noteReached(endpoint string) {
	r.rejectLog.NoteReached(endpoint)
}
