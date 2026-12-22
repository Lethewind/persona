// Persona: layer application

package approvaldurable

import (
	"context"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// preparedState is the process-local continuation behind one permission card.
// Its fields are guarded by the fleet mutex except Op and Caller, which are
// immutable. The public interaction carries only CanClarify, never this operation.
//
// The exported Prepared alias keeps the application-layer record shape out of
// the domain-rules record ratchet: callers outside the package name the alias,
// while the concrete struct stays unexported.
type preparedState struct {
	Op           approvalops.Operation
	Durable      *approvalops.Durable // non-nil once persisted in prepared_approvals (#21461)
	Caller       context.Context
	Outcome      approvalops.Outcome
	Result       proto.Resolution
	Err          error
	Finished     bool
	ReportStatus string
	// FinalStatus is the terminal status the repeat-click replay reports when
	// the outcome status differs from the report classification (e.g. a stale
	// apply reports "stale" but its HTTP status stays "cancelled").
	FinalStatus string
	// TerminalErr is the neutral structured terminal receipt (HTTP 410 code /
	// reason / localized copy) replayed to concurrent second clicks. Nil for the
	// idempotent success and ordinary cancellations.
	TerminalErr *TerminalNotice

	Clarified  bool
	Waiting    bool // its decision window ended unanswered and it was kept for the owner (keepWaiting)
	OneShot    bool // origin conversation is offline/unlisted: stays non-clarifiable and never detaches
	OwnerSpoke bool // an owner message arrived before startPreparedTimer armed the initial wait
	Release    chan struct{}
	Attempt    *clarifyAttemptState
	Terminal   bool
	Deliveries map[string]clarifyDeliveryState

	DecisionTimer    *time.Timer
	PauseTimer       *time.Timer
	StaleTimer       *time.Timer
	DecisionGen      uint64    // bumped whenever decisionTimer is stopped or replaced
	DecisionDeadline time.Time // current effective decision deadline while not paused
	Remaining        time.Duration
	Paused           bool
	PauseStarted     time.Time
	PausedTotal      time.Duration

	// A turn covers only questions accepted before it starts. A question
	// accepted during that turn waits for the next one, as the node queues it.
	QuestionSeq uint64
	AcceptedSeq uint64
	TurnSeq     uint64
	AnsweredSeq uint64
	TurnActive  bool
	ChannelRuns map[string]bool
}

// Prepared is the exported name for the per-card clarification state.
type Prepared = preparedState

type clarifyAttemptState struct {
	Done        chan struct{}
	Err         error
	First       bool
	ClientMsgID string
	Text        string
	OriginKey   string
	Sending     bool
	TurnStarted bool
	TurnEnded   bool
}

// ClarifyAttempt is one in-flight owner question delivery.
type ClarifyAttempt = clarifyAttemptState

type clarifyDeliveryState struct {
	Text      string
	OriginKey string
}

// ClarifyDelivery is a deduplicated question delivery.
type ClarifyDelivery = clarifyDeliveryState

type clarificationOriginState struct {
	Channel   string
	ChatID    string
	MessageID string
}

// ClarificationOrigin is the verified card callback's return destination. It
// contains no form values; only the question text travels with the owner turn.
type ClarificationOrigin = clarificationOriginState

// ClarificationOriginKey joins the destination coordinates for dedupe.
func ClarificationOriginKey(origin *ClarificationOrigin) string {
	if origin == nil {
		return ""
	}
	return origin.Channel + "\x00" + origin.ChatID + "\x00" + origin.MessageID
}

// ValidateClarifyQuestion applies the shared clarification question bound.
func ValidateClarifyQuestion(text string) error {
	return cardpolicy.ValidateClarifyQuestion(text)
}

// DraftAgeNotice renders the drafted-age notice for a card created at createdAt.
func DraftAgeNotice(lang i18n.Lang, createdAt, now time.Time) string {
	return cardpolicy.DraftAgeNotice(lang, createdAt, now)
}

// ApplyStalenessNotice projects the drafted-age notice onto an interaction.
func ApplyStalenessNotice(ix proto.Interaction, lang i18n.Lang, now time.Time) proto.Interaction {
	return cardpolicy.ApplyStalenessNotice(ix, lang, now)
}

// StopTimersLocked cancels every decision/pause/stale timer. The caller holds
// the fleet mutex.
func (a *Prepared) StopTimersLocked() {
	if a == nil {
		return
	}
	if a.DecisionTimer != nil {
		a.DecisionTimer.Stop()
		a.DecisionTimer = nil
	}
	if a.PauseTimer != nil {
		a.PauseTimer.Stop()
		a.PauseTimer = nil
	}
	if a.StaleTimer != nil {
		a.StaleTimer.Stop()
		a.StaleTimer = nil
	}
}

// DetachedWaitElapsedLocked reports whether the retained waiting window has
// passed. Both new questions and decisions claim this window under the fleet
// mutex; a late timer cannot extend a released card's deadline.
func (a *Prepared) DetachedWaitElapsedLocked(persistent bool, now time.Time) bool {
	return a != nil && a.Waiting && !a.Paused && !persistent && !a.DecisionDeadline.IsZero() &&
		!a.DecisionDeadline.After(now)
}

// OneShotElapsedLocked reports whether a one-shot prepared card's deadline has
// elapsed. One-shot cards never detach or pause, so a delayed timer must not
// extend execution authority past the card's deadline. The caller holds the
// fleet mutex.
func (a *Prepared) OneShotElapsedLocked(ixExpiresAt time.Time, persistent bool, now time.Time) bool {
	if a == nil || !a.OneShot || persistent {
		return false
	}
	deadline := a.DecisionDeadline
	if deadline.IsZero() {
		deadline = ixExpiresAt
	}
	return !deadline.IsZero() && !deadline.After(now)
}

// PauseLocked preserves the remaining decision time and returns the cumulative
// pause-budget expiry the card should publish. Repeated questions while paused
// change neither the remaining time nor the budget. The caller holds the fleet
// mutex.
func (a *Prepared) PauseLocked(ixExpiresAt, now time.Time, budget time.Duration) (time.Time, bool) {
	if a.Paused || a.Terminal {
		return time.Time{}, false
	}
	if a.DecisionDeadline.IsZero() && !ixExpiresAt.IsZero() {
		a.DecisionDeadline = ixExpiresAt
	}
	a.Remaining = max(0, a.DecisionDeadline.Sub(now))
	if a.DecisionTimer != nil {
		a.DecisionTimer.Stop()
		a.DecisionTimer = nil
	}
	a.DecisionGen++
	a.Paused = true
	a.PauseStarted = now
	return now.Add(budget - a.PausedTotal).UTC(), true
}

// ArmPauseBudgetLocked schedules the cumulative pause-budget expiry. fire runs
// when the budget elapses; the caller supplies the terminal arbitration.
func (a *Prepared) ArmPauseBudgetLocked(budget time.Duration, fire func()) {
	left := budget - a.PausedTotal
	if a.Paused {
		left -= time.Since(a.PauseStarted)
	}
	if a.PauseTimer != nil {
		a.PauseTimer.Stop()
	}
	a.PauseTimer = time.AfterFunc(max(0, left), fire)
}

// ResumeLocked ends a pause after every accepted question's answer and channel
// run finished, re-arming the decision timer with the preserved remaining time.
// fire receives the fresh decision generation. The caller holds the fleet mutex
// and has already checked the fleet identity/claim guards.
func (a *Prepared) ResumeLocked(now time.Time, fire func(gen uint64)) (time.Time, bool) {
	if !a.Paused || a.Terminal || a.Attempt != nil || a.QuestionSeq != a.AcceptedSeq ||
		a.AcceptedSeq != a.AnsweredSeq || len(a.ChannelRuns) != 0 {
		return time.Time{}, false
	}
	a.PausedTotal += now.Sub(a.PauseStarted)
	a.Paused = false
	if a.PauseTimer != nil {
		a.PauseTimer.Stop()
		a.PauseTimer = nil
	}
	if a.DecisionTimer != nil {
		a.DecisionTimer.Stop()
	}
	a.DecisionGen++
	gen := a.DecisionGen
	a.DecisionDeadline = now.Add(a.Remaining).UTC()
	a.DecisionTimer = time.AfterFunc(a.Remaining, func() { fire(gen) })
	return a.DecisionDeadline, true
}

// ArmStaleTimerLocked schedules the silent drafted-age refresh at the next
// whole-hour mark after CreatedAt (starting at staleAfter). fire refreshes the
// live card. The caller holds the fleet mutex and has checked the claim guard.
func (a *Prepared) ArmStaleTimerLocked(createdAt time.Time, secret bool, staleAfter time.Duration, persistent bool, now time.Time, fire func()) {
	if a.StaleTimer != nil {
		a.StaleTimer.Stop()
		a.StaleTimer = nil
	}
	if a.Terminal || createdAt.IsZero() || secret || staleAfter <= 0 {
		return
	}
	age := now.Sub(createdAt)
	var fireAt time.Time
	if age < staleAfter {
		fireAt = createdAt.Add(staleAfter)
	} else {
		nextHours := int(age/time.Hour) + 1
		fireAt = createdAt.Add(time.Duration(nextHours) * time.Hour)
	}
	if !a.Paused && !persistent && !a.DecisionDeadline.IsZero() && !fireAt.Before(a.DecisionDeadline) {
		return
	}
	a.StaleTimer = time.AfterFunc(max(0, fireAt.Sub(now)), fire)
}
