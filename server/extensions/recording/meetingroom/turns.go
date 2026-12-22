package meetingroom

import (
	"context"
	"time"
)

// Turn stages mirror the Core meetingsession turn record: a mark is sent
// (awaiting start), seen started, then ended. The authoritative book lives in
// sessionport; this tracker is the extension-side typed facade plus the
// pure transition rules the room/feed orchestration uses.
type turnStage = string

const (
	turnSent    turnStage = "sent"
	turnStarted turnStage = "started"
	turnEnded   turnStage = "ended"
)

// TurnMark is one meeting batch turn as the extension observes it.
type turnMark struct {
	Machine string
	Session string
	Domain  string
	Persona bool
	SentAt  time.Time
	Started bool
	EndedAt time.Time
}

// TurnMark is the exported alias.
type TurnMark = turnMark

// TurnTracker drives the SessionTurn* port vocabulary with the exact
// sent/unsent/stopped/running transitions the feed and attendee paths use.
type TurnTracker struct {
	sessions Sessions
	now      func() time.Time
}

// NewTurnTracker builds a tracker over the session port.
func NewTurnTracker(s Sessions) *TurnTracker {
	return &TurnTracker{sessions: s, now: time.Now}
}

// SetClock injects the clock.
func (t *TurnTracker) SetClock(now func() time.Time) { t.now = now }

// Sent marks a batch about to start and returns the mark time. A book read
// failure fails the send.
func (t *TurnTracker) Sent(ctx context.Context, machine, session, domain string, persona bool) (time.Time, error) {
	return t.sessions.SessionTurnSent(ctx, machine, session, domain, persona)
}

// Unsent takes back a mark whose send was refused and the turn never started.
func (t *TurnTracker) Unsent(machine, session string, at time.Time) {
	t.sessions.SessionTurnUnsent(machine, session, at)
}

// Stopped applies a stopped session row and reports whether it ended a turn.
func (t *TurnTracker) Stopped(machine, session string, stoppedAt time.Time, status string, restarted bool) bool {
	return t.sessions.SessionTurnStopped(machine, session, stoppedAt, status, restarted)
}

// Running reports whether a meeting turn may be open; a read error asks for
// conservative refusal by the caller.
func (t *TurnTracker) Running(ctx context.Context, machine, session string) (bool, error) {
	return t.sessions.SessionTurnRunning(ctx, machine, session)
}

// AgentRunning reports whether an open non-Persona Agent turn runs on machine.
func (t *TurnTracker) AgentRunning(ctx context.Context, machine string) (bool, error) {
	return t.sessions.SessionTurnAgentRunning(ctx, machine)
}

// StopStatusAccepted reports whether a node status string is one the Core stop
// reconciliation accepts (done/idle/interrupted/offline).
func StopStatusAccepted(status string) bool {
	switch status {
	case TurnStatusDone, TurnStatusIdle, TurnStatusInterrupted, TurnStatusOffline:
		return true
	}
	return false
}

// StopEndsTurn is the pure rule behind meetingsession.Turn.StopEnds: an
// accepted stop ends an open, already-started mark when the observation is a
// restart or the stopped row's update time is strictly after the batch send
// (SentAfter: sentAt.Before(updatedAt)). A mark never seen starting does not
// end here.
func StopEndsTurn(mark SentMark, status string, stoppedAt time.Time, restarted bool) bool {
	if !StopStatusAccepted(status) || !mark.Started || mark.Ended {
		return false
	}
	if restarted {
		return true
	}
	return !stoppedAt.IsZero() && mark.SentAt.Before(stoppedAt)
}

// sentMark is the minimal mark snapshot the stop rule reads.
type sentMark struct {
	SentAt  time.Time
	Started bool
	Ended   bool
}

// SentMark is the exported alias.
type SentMark = sentMark
