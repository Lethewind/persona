// Package claudemodelpick holds the rules, needing no node, for when a model switch Claude Code confirmed in a
// Persona-started terminal becomes the session's own pick (#34074).
//
// The node stores a Claude session's model (its start's, or a pick made in the app while the session is stopped) and
// reports it as requested_model, which the apps' model pill names first; a resume starts the session with it. A
// `/model <id>` that Claude Code confirmed ("Set model to …", transcript.Meta.ClaudeModelSet) is the same kind of
// choice, typed into the terminal or by the app's own live switch, and is stored the same way. Only a switch the
// running claude process made counts: one from an earlier run must not undo a pick made in the app after that run
// stopped, which the current run was started with. A newer pick from the app that the transcript has not recorded yet
// stands.
//
//persona:layer library
package claudemodelpick

import "time"

// Needed reports whether model, confirmed at at, is still to be stored as the session's pick: stored and fingerprint
// are what the node holds (sessionState.Model, ModelFingerprint), pending and pendingAt the app's pick it noted in
// memory and when ("": none). It is not needed when it is the pick already, or when a different, newer pick from the
// app is waiting for its record.
func Needed(model string, at time.Time, stored, fingerprint, pending string, pendingAt time.Time) bool {
	if stored == model && fingerprint == "" && (pending == "" || pending == model) {
		return false
	}
	return pending == "" || pending == model || !pendingAt.After(at)
}

// Current reports whether a switch confirmed at at was made by the process that started at started (zero: unknown,
// which never counts).
func Current(at, started time.Time) bool {
	return !at.IsZero() && !started.IsZero() && !at.Before(started)
}
