package codexhome

import (
	"context"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// SyncState is the last-attempt book state a goal sync reads and updates.
// Fields are unexported; the node maps its own book record through the
// constructor and copies the accessors back under its lock.
type SyncState struct {
	attempted    string
	attemptWait  bool
	pauseOwned   bool
	lastFailure  string
	lastCode     assistantwire.GoalSyncErrorCode
	failureSent  bool
	reconciledAt time.Time
}

// NewSyncState builds a sync state snapshot.
func NewSyncState(attempted string, attemptWait, pauseOwned bool, lastFailure string, lastCode assistantwire.GoalSyncErrorCode, failureSent bool, reconciledAt time.Time) SyncState {
	return SyncState{
		attempted: attempted, attemptWait: attemptWait, pauseOwned: pauseOwned,
		lastFailure: lastFailure, lastCode: lastCode, failureSent: failureSent, reconciledAt: reconciledAt,
	}
}

// Attempted is the last generation tried.
func (s SyncState) Attempted() string { return s.attempted }

// AttemptWait is the direction the last attempt used.
func (s SyncState) AttemptWait() bool { return s.attemptWait }

// PauseOwned reports whether the guard owns the pause.
func (s SyncState) PauseOwned() bool { return s.pauseOwned }

// LastFailure is the recorded failure text.
func (s SyncState) LastFailure() string { return s.lastFailure }

// LastCode is the recorded failure code.
func (s SyncState) LastCode() assistantwire.GoalSyncErrorCode { return s.lastCode }

// FailureSent reports whether a failure was already sent.
func (s SyncState) FailureSent() bool { return s.failureSent }

// ReconciledAt is when the last attempt was recorded.
func (s SyncState) ReconciledAt() time.Time { return s.reconciledAt }

// SyncRunPorts are the node capabilities the goal-sync orchestration needs.
// The book lock, durable state, RPC/terminal delivery and goalpause ledger stay
// in node; the node binds the goalpause functions and its guard/released codes.
type SyncRunPorts struct {
	logf func(format string, args ...any)

	getState      func(id string) SyncState
	updateState   func(id string, change func(*SyncState))
	ownership     func(id string) (hasProof bool, released bool)
	ledgerOf      func(hasProof, released bool) string
	saveOwnership func(id string, released bool, generation, digest string)

	guardCode    string
	releasedCode string

	resumable  func(ledger string, owned, live bool) bool
	nextLedger func(ledger, action, status string) (next string, changed bool)

	sync      func(ctx context.Context, id string, waiting, resumable bool) (action, status string, err error)
	wakeCheck func(ctx context.Context, id string) error
	errorCode func(err error) assistantwire.GoalSyncErrorCode

	path          func(id string) string
	rolloutDigest func(path string) string

	timeout time.Duration
}

// NewSyncRunPorts builds the goal-sync orchestration ports.
func NewSyncRunPorts(
	logf func(format string, args ...any),
	getState func(id string) SyncState,
	updateState func(id string, change func(*SyncState)),
	ownership func(id string) (hasProof bool, released bool),
	ledgerOf func(hasProof, released bool) string,
	saveOwnership func(id string, released bool, generation, digest string),
	guardCode, releasedCode string,
	resumable func(ledger string, owned, live bool) bool,
	nextLedger func(ledger, action, status string) (next string, changed bool),
	sync func(ctx context.Context, id string, waiting, resumable bool) (action, status string, err error),
	wakeCheck func(ctx context.Context, id string) error,
	errorCode func(err error) assistantwire.GoalSyncErrorCode,
	path func(id string) string,
	rolloutDigest func(path string) string,
	timeout time.Duration,
) SyncRunPorts {
	return SyncRunPorts{
		logf: logf, getState: getState, updateState: updateState, ownership: ownership,
		ledgerOf: ledgerOf, saveOwnership: saveOwnership, guardCode: guardCode, releasedCode: releasedCode,
		resumable: resumable, nextLedger: nextLedger, sync: sync, wakeCheck: wakeCheck,
		errorCode: errorCode, path: path, rolloutDigest: rolloutDigest, timeout: timeout,
	}
}

func (p SyncRunPorts) log(format string, args ...any) {
	if p.logf != nil {
		p.logf(format, args...)
	}
}

// RunGoalSync executes one node GoalSync RPC: the idempotent replay check, the
// transition attempt, the ledger/state update and the wire reply. The session
// id emptiness is the caller's responsibility; the per-call timeout is applied
// here. The book and durable ownership are mutated through ports.
func RunGoalSync(ctx context.Context, id string, params assistantwire.GoalSyncParams, p SyncRunPorts) assistantwire.GoalSyncReply {
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()

	state := p.getState(id)
	hasProof, released := p.ownership(id)
	ledger := p.ledgerOf(hasProof, released)
	generation := params.Generation
	if generation == "" {
		// An older manager or a reconnect asks for a state comparison, not a retry of a known failure.
		generation = fmt.Sprintf("reconcile:%t:%d", params.Waiting, time.Now().UnixMilli())
	}
	if !params.Reconcile && !params.Retry && !params.Live && state.Attempted() == generation && state.AttemptWait() == params.Waiting {
		return SyncReply(NewGoalSyncSnapshot(state.LastFailure(), state.LastCode(), state.PauseOwned()))
	}

	action, status, syncErr := p.sync(ctx, id, params.Waiting, p.resumable(ledger, state.PauseOwned(), params.Live))
	err := syncErr
	if err == nil && params.WakeCheck && !params.Waiting {
		err = p.wakeCheck(ctx, id)
	}
	var next string
	var changed bool
	if syncErr == nil {
		next, changed = p.nextLedger(ledger, action, status)
	}
	now := time.Now()
	p.updateState(id, func(s *SyncState) {
		s.attempted, s.attemptWait = generation, params.Waiting
		s.reconciledAt = now
		if syncErr == nil && changed {
			s.pauseOwned = next == p.guardCode
		}
		if err != nil {
			s.lastFailure = err.Error()
			s.lastCode = p.errorCode(err)
			return
		}
		s.lastFailure = ""
		s.lastCode = ""
		s.failureSent = false
	})
	if syncErr == nil && changed {
		released := next == p.releasedCode
		recordGeneration, digest := "", ""
		if next == p.guardCode {
			recordGeneration = generation
			if d := p.rolloutDigest(p.path(id)); d != "" {
				digest = d
			}
		}
		p.saveOwnership(id, released, recordGeneration, digest)
	}
	if err != nil {
		code := p.errorCode(err)
		p.log("session %s: Codex goal sync (%s) failed once for generation %s: %v", id, Direction(params.Waiting), generation, err)
		return assistantwire.GoalSyncReply{
			Action: assistantwire.GoalSyncFailed,
			Error:  assistantwire.GoalSyncError(err.Error()),
			Code:   code,
			Goal:   assistantwire.ParseGoalSyncStatus(status),
		}
	}
	if action == assistantwire.GoalSyncPaused || action == assistantwire.GoalSyncResumed {
		p.log("session %s: Codex goal %sd for task wait generation %s (live wake=%v)", id, action, generation, params.Live)
	}
	return assistantwire.GoalSyncReply{Action: action, Goal: assistantwire.ParseGoalSyncStatus(status)}
}
