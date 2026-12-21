// Package goalpause holds the rules of the node's Codex goal guard that need no node: which transition a goal sync
// may make, and the ledger that tells the guard's own pause from the owner's (#33849).
//
// Codex records a goal's status, not who set it: a rollout's thread_goal_updated line and thread/goal/get read the
// same for a pause the guard made and one the owner typed. The ledger is therefore the guard's own account of the
// goal, kept in the session state. It holds a pause (Guard), or it has let go of the goal (Released: it saw the goal
// active with no pause of its own, or confirmed its own resume). A pause found after a release was made by somebody
// else, which makes it the owner's manual pause. No ledger at all (Unknown) is no knowledge: the guard never looked,
// or its record was lost.
//
//persona:layer library
package goalpause

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// The ledger's states.
const (
	Unknown  = ""         // no record of this goal
	Guard    = "guard"    // the guard paused it and may resume it
	Released = "released" // the guard holds no pause on it: a pause found now is the owner's own
)

// LedgerOf reads the stored record: guardPause is a recorded pause of the guard's (its wait generation or the digest
// of the rollout update that proved it), released the recorded release. An older node's record has only the former.
func LedgerOf(guardPause, released bool) string {
	switch {
	case guardPause:
		return Guard
	case released:
		return Released
	}
	return Unknown
}

// Resumable reports whether this sync may resume a paused goal. An ordinary sync resumes only the guard's own pause
// (owned is the same fact from this process's memory). A live hub wake resumes every pause that is not recorded as
// the owner's: with no ledger nothing says the owner paused it, and leaving the guard's forgotten pause in place
// stalls the woken Agent.
func Resumable(ledger string, owned, live bool) bool {
	return owned || ledger == Guard || live && ledger != Released
}

// Transition is the whole transition rule. A pause never replaces a paused goal or a terminal, blocked or limited
// one; a resume needs resumable (Resumable).
func Transition(status string, waiting, resumable bool) (action string, ok bool) {
	if waiting {
		if status == proto.GoalActive {
			return "pause", true
		}
		return "", false
	}
	if resumable && status == proto.GoalPaused {
		return "resume", true
	}
	return "", false
}

// After is the goal's status once a sync that read status took action: paused and resumed are confirmed states, and
// anything else left the goal as it was read.
func After(action, status string) string {
	switch action {
	case assistantwire.GoalSyncPaused:
		return proto.GoalPaused
	case assistantwire.GoalSyncResumed:
		return proto.GoalActive
	}
	return status
}

// Next is the ledger after a sync that succeeded, and whether it changed. The guard's pause is its own; its confirmed
// resume, or an active goal it found without acting, releases the goal. Every other outcome keeps the ledger: a
// paused goal the guard may not resume, a missing goal, Codex's own terminal states.
func Next(ledger, action, status string) (string, bool) {
	switch {
	case action == assistantwire.GoalSyncPaused:
		return Guard, true
	case action == assistantwire.GoalSyncResumed, status == proto.GoalActive && ledger != Released:
		return Released, true
	}
	return ledger, false
}

// NormalizeStatus maps the app-server's camel-case statuses onto the protocol's.
func NormalizeStatus(status string) string {
	switch status {
	case "usageLimited":
		return proto.GoalUsageLimited
	case "budgetLimited":
		return proto.GoalBudgetLimited
	default:
		return status
	}
}

// TextCode matches the stable English error shapes emitted by Codex app-server and the host layers, in lower case.
// The thread id may sit between "thread" and "not found".
func TextCode(lower string) assistantwire.GoalSyncErrorCode {
	switch {
	case strings.Contains(lower, "terminal finished"):
		return assistantwire.GoalSyncErrorTerminalFinished
	case strings.Contains(lower, "no goal exists"):
		return assistantwire.GoalSyncErrorNoGoal
	case strings.Contains(lower, "not found") && strings.Contains(lower, "thread"):
		return assistantwire.GoalSyncErrorThreadMissing
	default:
		return ""
	}
}
