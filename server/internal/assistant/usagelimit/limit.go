// Package usagelimit is the subscription usage limit a conversation's turn hit, as the session itself records it
// (docs/assistant/agent-work.md "Usage limits", #1710): when the limit resets, whether the conversation is waiting
// it out, whether its CLI or the manager will take the work up again, and when to look at it next. Reading those
// fields needs nothing but the session, so the root package and the components that ask the same question read them
// here instead of each declaring a method for it (#24453).
//
// What fills the fields in is the root's decorateLimit, which classifies the error's words through the launchers'
// error classes and so cannot live in a library: it is still the schedule's Host method.
//
// It computes from the session it is handed, so it is a library: it does nothing of its own for an application layer
// to show (docs/server/architecture.md "Layers").
//
//persona:layer library
package usagelimit

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// ResumeGrace is how long past its reset a usage-limit wait still counts as one: the CLI resumes, or the manager
// continues, within it.
const ResumeGrace = 10 * time.Minute

// Reset is when the usage limit that ended sess's turn resets: sess (decorated) stopped on a subscription's usage
// limit whose reset is known.
func Reset(sess proto.Session) (time.Time, bool) {
	if sess.TurnErrorKind != proto.TurnErrorUsageLimit || sess.TurnErrorResetsAt == nil || sess.TurnError == "" {
		return time.Time{}, false
	}
	return *sess.TurnErrorResetsAt, true
}

// Waiting: sess stopped on a usage limit and waits it out — its reset is known and not long past: its task is not
// interrupted for the user to continue (a "Continue" before the reset is refused at once).
func Waiting(sess proto.Session, now time.Time) bool {
	reset, ok := Reset(sess)
	return ok && now.Before(reset.Add(ResumeGrace))
}

// RefusedWithoutWork reports whether sess is stopped on a usage-limit failure that did no work and will not resume by
// itself. A later such row is another refused turn, not the conversation going on: it cannot have repeated a failed
// run's side effects, so a delayed retry still waits for the recovery it was scheduled against.
func RefusedWithoutWork(sess proto.Session) bool {
	return sess.TurnErrorKind == proto.TurnErrorUsageLimit && sess.TurnError != "" &&
		!sess.TurnErrorAfterWork && !sess.TurnErrorResumes
}

// TakenUp: sess waits out its usage limit (Waiting) and something goes on with it after the reset: its CLI said it
// would (TurnErrorResumes), or the manager is to continue it or has asked the user (its work's wake or card); a CLI
// that said so goes on even when the reset is not known. Its turn is not told as finished or interrupted meanwhile
// (no push, no task receipt): it goes on. One nothing takes up (the switches off, a CLI that does not resume) is told
// as it ends, as a usage limit the user goes on from.
func TakenUp(sess proto.Session, now time.Time) bool {
	if sess.TurnError != "" && sess.TurnErrorKind == proto.TurnErrorUsageLimit && sess.TurnErrorResumes {
		reset, ok := Reset(sess)
		return !ok || now.Before(reset.Add(ResumeGrace)) // its CLI goes on, whenever the reset is
	}
	if !Waiting(sess, now) {
		return false
	}
	w := sess.Work
	return w != nil && !w.ResetsAt.IsZero() && (!w.WakeAt.IsZero() || w.InteractionID != "")
}

// LookAgain gives the CLI or manager ResumeGrace after the reset before checking for a receipt.
// With no known reset, anchor the five-hour window to the stopped turn so rechecks cannot extend it.
func LookAgain(sess proto.Session, now time.Time) time.Time {
	if reset, ok := Reset(sess); ok {
		return reset.Add(ResumeGrace)
	}
	anchor := sess.UpdatedAt
	if anchor.IsZero() {
		anchor = now
	}
	return anchor.Add(5*time.Hour + ResumeGrace)
}
