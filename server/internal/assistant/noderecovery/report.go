// Package noderecovery holds what the node recovery sweep (assistant/node_recovery.go, #14781) tells the supervisor
// about one task once its computer is back (#30254). A wake whose delivery is in doubt is reported as queued, never as
// failed or sent again; when every Agent the sweep could not resume is one the computer's reboot cut off, the report
// says they can be resumed instead of calling them closed. An Agent whose freeze found its turn over and only its
// background work running is still at work and not reported at all (StillAtWork). It takes plain inputs: the
// assistant root package gathers the tasks and sessions, and sends the freezes, the wakes and the signals.
//
//persona:layer library
package noderecovery

import (
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// Report is one task's account of a sweep, kept as the sweep goes through the task's Agents.
type Report struct {
	rebooted    bool
	unresumable []string // each Agent the sweep could not resume: its step and why
	queued      []string
	cut         bool // every Agent the sweep could not resume is one the reboot cut off
	missing     bool // one of those is not listed again yet
}

// NewReport starts a task's report; rebooted says whether the computer came back from a reboot.
func NewReport(rebooted bool) *Report { return &Report{rebooted: rebooted, cut: rebooted} }

// Queued notes a wake the node may have taken but did not confirm (send_now_in_doubt: Claude Code shows it queued
// behind its current turn). It is not a failure, and a second wake would run twice.
func (r *Report) Queued(step string) {
	r.queued = append(r.queued, fmt.Sprintf("%s (wake queued behind the current turn; delivery not confirmed — do not send it again)", step))
}

// QueuedNotes are the notes of the wakes Queued, in order.
func (r *Report) QueuedNotes() []string { return r.queued }

// WakeFailed notes an Agent at step whose wake the node refused with err: the sweep could not resume it, and a failed
// wake is never one the reboot cut off.
func (r *Report) WakeFailed(step string, err error) {
	r.note(false, true)
	r.unresumable = append(r.unresumable, fmt.Sprintf("%s (auto-wake failed: %v)", step, err))
}

// NotWoken notes an Agent at step the sweep did not wake, why being why it cannot resume. freezeErr is its failed
// freeze, or nil: a failed freeze rules the wake out by itself, and such an Agent is not taken as one the reboot cut
// off. listed says whether its computer lists it again, as s (CutOff).
func (r *Report) NotWoken(step, why string, freezeErr error, listed bool, s proto.Session) {
	if freezeErr != nil {
		r.note(false, listed)
		why = fmt.Sprintf("freeze failed before resume (%v); %s", freezeErr, why)
	} else {
		r.note(CutOff(r.rebooted, listed, s), listed)
	}
	r.unresumable = append(r.unresumable, fmt.Sprintf("%s (%s)", step, why))
}

// NeedsSignal reports whether the sweep could not resume one of the task's Agents (WakeFailed, NotWoken): only then
// does the task need a signal; queued wakes alone do not.
func (r *Report) NeedsSignal() bool { return len(r.unresumable) > 0 }

// note keeps an Agent the sweep could not resume: cutOff when the reboot cut it off (CutOff), listed when its computer
// lists it again.
func (r *Report) note(cutOff, listed bool) {
	if !cutOff {
		r.cut = false
	} else if !listed {
		r.missing = true
	}
}

// Detail is the signal's detail: header, then the step of each Agent the sweep could not resume with why and each wake
// queued, and the reboot's sentence when every Agent it could not resume was cut off by the reboot; and whether that is
// so: those are not "closed, no wake", since a restart's stop lets the supervisor resume them.
func (r *Report) Detail(header string) (string, bool) {
	detail := fmt.Sprintf("%s; affected step: %s", header, strings.Join(slices.Concat(r.unresumable, r.queued), "; "))
	if !r.cut {
		return detail, false
	}
	detail += "; these Agents were interrupted by the reboot, not closed by the user or for being idle; " +
		"they can be resumed with agent_send resume: true"
	if r.missing {
		detail += " (a missing one only once its computer lists it again)"
	}
	return detail, true
}

// CutOff reports whether an Agent is one the computer's reboot cut off: after a reboot, listed as interrupted
// (node/interrupted.go) and not stopped by the user, so the supervisor may resume it (proto.StopCause.
// SupervisorMayResume), or not listed again yet.
func CutOff(rebooted, listed bool, s proto.Session) bool {
	if !rebooted {
		return false
	}
	if !listed {
		return true
	}
	cause := proto.StopUnknown
	if s.Capabilities != nil {
		cause = s.Capabilities.StopCause
	}
	return s.Status == proto.StatusInterrupted && cause.SupervisorMayResume()
}
