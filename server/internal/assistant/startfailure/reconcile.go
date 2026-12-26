package startfailure

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const reconcileClockSkew = 5 * time.Second

// DedicatedWorkspaceDir resolves the directory a task's isolated workspace
// actually lives in for late-session reconciliation. When a resolved workspace
// record exists, only its allocated path is ever returned (never the source
// checkout cwd), and an unallocated preview returns ("", false).
func DedicatedWorkspaceDir(cwd string, hasResolved bool, resolvedPath string, prepared, newOrScratch, createdOrReused bool) (string, bool) {
	if hasResolved {
		p := strings.TrimSpace(resolvedPath)
		if p == "" || (!prepared && !createdOrReused) {
			return "", false
		}
		return p, true
	}
	if prepared || newOrScratch || createdOrReused {
		if p := strings.TrimSpace(cwd); p != "" {
			return p, true
		}
	}
	return "", false
}

// PreLaunchWorkspaceFailure reports whether a workspace error stage occurred
// before session.start was ever sent to the node, so heuristic directory
// reconciliation must not adopt unrelated sessions.
func PreLaunchWorkspaceFailure(stage string) bool {
	switch strings.TrimSpace(stage) {
	case "admission", "prepare", "plan", "capability", "source", "acquire", "manager", "validation", "cleanup", "cancel", "release":
		return true
	default:
		return false
	}
}

// LaunchCouldHaveStarted reports whether a start lifecycle reached session.start
// dispatch and could plausibly have created an unlinked late session on the node.
func LaunchCouldHaveStarted(startOpID, handoffID string, startAttemptAt time.Time, hasPreStartSnapshot bool, workspaceErrStage string) bool {
	if PreLaunchWorkspaceFailure(workspaceErrStage) {
		return false
	}
	return strings.TrimSpace(startOpID) != "" ||
		strings.TrimSpace(handoffID) != "" ||
		!startAttemptAt.IsZero() ||
		hasPreStartSnapshot
}

// SessionOwnedByAnyTodo reports whether sess or any of its aliases is already
// associated with any to-do (open, closed, cancelled, released, or dismissed).
func SessionOwnedByAnyTodo(knownTodos map[string]bool, sess proto.Session) bool {
	if sess.SessionID != "" && knownTodos[sess.SessionID] {
		return true
	}
	for _, al := range sess.Aliases() {
		if al != "" && knownTodos[al] {
			return true
		}
	}
	return false
}

// SessionBelongsToOtherTodo reports whether sess cannot be adopted for todoID
// because it is already linked to any to-do (including closed ones) or carries
// another to-do's creation_id.
func SessionBelongsToOtherTodo(sess proto.Session, todoID string, knownTodos map[string]bool) bool {
	if SessionOwnedByAnyTodo(knownTodos, sess) {
		return true
	}
	cid := strings.TrimSpace(sess.CreationID())
	return cid != "" && cid != strings.TrimSpace(todoID)
}

// FreshSince reports whether updatedAt is recent enough to belong to an attempt
// starting at or after since. When since is known, a zero updatedAt fails closed.
func FreshSince(updatedAt, since time.Time) bool {
	if since.IsZero() {
		return true
	}
	if updatedAt.IsZero() {
		return false
	}
	return !updatedAt.Before(since.Add(-reconcileClockSkew))
}

// FreshForDedicatedReconcile reports whether c is fresh enough to adopt in a
// dedicated task workspace during manual retry reconciliation. A non-zero
// UpdatedAt must satisfy FreshSince; a zero UpdatedAt is accepted only while
// the session is actively running (working/blocked/starting), never when idle
// or finished.
func FreshForDedicatedReconcile(c proto.Session, since time.Time) bool {
	if !c.UpdatedAt.IsZero() {
		return FreshSince(c.UpdatedAt, since)
	}
	if since.IsZero() {
		return true
	}
	return c.Status == proto.StatusWorking || c.Status == proto.StatusBlocked || c.Starting
}

// WorkspaceProblemStalledReason reports whether a workspace problem reason names a node-stalled start
// that cannot heal by blind automatic retry.
func WorkspaceProblemStalledReason(reason string) bool {
	r := strings.TrimSpace(reason)
	return strings.HasPrefix(r, proto.CodeAgentStartStalled+":") ||
		strings.HasPrefix(r, proto.CodeShellWaiting+":") ||
		strings.HasPrefix(r, proto.CodeStartLineRejected+":")
}

// AutoRetrySummary formats how a failed start's automatic retries read in its supervisor's wake: "" when none ran.
func AutoRetrySummary(count int, reasons []string) string {
	if count == 0 {
		return ""
	}
	return fmt.Sprintf("the hub retried the start automatically %d time(s) first (reasons: %s)", count, strings.Join(reasons, " | "))
}

// AutoRetryClearsRecordedAttempt reports whether an automatic retry must drop the saved start attempt: only a
// definite failure the node recorded under its key is cleared so the next retry mints a fresh key. An uncertain
// outcome keeps its key so the retry replays it and the node can never start a second Agent.
func AutoRetryClearsRecordedAttempt(hasAttempt, recorded, unknown bool) bool {
	return hasAttempt && recorded && !unknown
}

// RecordedStartFailure reports whether err is a node RPC reply carrying idempotency_recorded=true.
func RecordedStartFailure(err error) bool {
	var re *rpc.Error
	var data struct {
		Recorded bool `json:"idempotency_recorded"`
	}
	return errors.As(err, &re) && json.Unmarshal(re.Data, &data) == nil && data.Recorded
}

// AttemptUnconfirmed reports whether err leaves a keyed start's outcome unconfirmed, so its saved
// idempotency key must stay bound for replay or reconciliation instead of being cleared.
func AttemptUnconfirmed(err error, resultUnknown bool, delivered string) bool {
	if resultUnknown || delivered == "unknown" || delivered == "yes" {
		return true
	}
	if errors.Is(err, apierr.ErrOffline) || errors.Is(err, apierr.ErrReconnecting) {
		return true
	}
	var re *rpc.Error
	if !errors.As(err, &re) {
		return false
	}
	switch re.Code {
	case devicewire.CodeNodeClosed, proto.CodeStartOutcomeUnknown, proto.CodeStartIdempotencyExpired,
		proto.CodeNodeOutdated, proto.CodeAgyStartTimeout, "delivery_unknown",
		assistantwire.CodeAssistantInDoubt, assistantwire.CodeChannelSendInDoubt, "identity_conflict":
		return true
	case devicewire.CodeDeadline:
		return delivered != "none"
	default:
		return false
	}
}

// ReconnectStartMatch classifies a start error for reconnect queueing without calling service dependencies.
func ReconnectStartMatch(err error, hasAttempt, offline, startWaitEnded bool) (immediate, needQueueCap, needMachineDown bool) {
	if offline || errors.Is(err, apierr.ErrOffline) || errors.Is(err, apierr.ErrReconnecting) {
		return false, true, false
	}
	if errors.Is(err, rpc.ErrClosed) {
		if hasAttempt {
			return true, false, false
		}
		return false, errors.Is(err, rpc.ErrNotSent), false
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		switch re.Code {
		case devicewire.CodeMachineOffline, devicewire.CodeNodeReconnecting, nodeproto.CodeRestarting:
			return false, true, false
		case devicewire.CodeNodeClosed:
			return hasAttempt, false, false
		case devicewire.CodeDeadline, "":
			if re.Message == rpc.ErrClosed.Error() {
				return hasAttempt, false, false
			}
		default:
			return false, false, false
		}
	}
	if hasAttempt && (errors.Is(err, context.DeadlineExceeded) ||
		re != nil && re.Code == devicewire.CodeDeadline ||
		startWaitEnded && !errors.Is(err, context.Canceled)) {
		return false, false, true
	}
	return false, false, false
}

// SameStartSettlement reports whether a persisted plan task still matches the task, run, and attempt key
// owned by a start goroutine before recording failure state.
func SameStartSettlement(ptTodo, tTodo string, ptRun, tRun *assistantwire.TodoRun, ptKey, tKey string) bool {
	if ptTodo != tTodo {
		return false
	}
	if ptRun != nil && (tRun == nil || *ptRun != *tRun) {
		return false
	}
	if tKey != "" {
		return ptKey == tKey
	}
	return ptKey == ""
}

// LegacyAttemptLauncher recovers a verifiable launcher recorded on a persisted task before falling back to
// receipt-only reconciliation when none can be confirmed.
func LegacyAttemptLauncher(attemptLauncher, taskLauncher, dispatchLauncher, resolvedLegacy, resolvedRuntime string) string {
	for _, candidate := range []string{attemptLauncher, taskLauncher, dispatchLauncher, resolvedLegacy, resolvedRuntime} {
		if strings.TrimSpace(candidate) != "" {
			return candidate
		}
	}
	return ""
}

func AttemptKeyExpired(hasAttempt bool, key proto.StartIdempotencyKey, now time.Time) bool {
	if !hasAttempt {
		return false
	}
	issued, err := key.IssuedAt()
	return err == nil && !now.Before(issued.Add(proto.StartIdempotencyKeep))
}

func ReconnectWaitExpiry(hasAttempt bool, key proto.StartIdempotencyKey, now time.Time) (time.Time, bool) {
	if !hasAttempt {
		return now.Add(proto.StartIdempotencyKeep), true
	}
	issued, err := key.IssuedAt()
	if err != nil || !now.Before(issued.Add(proto.StartIdempotencyKeep)) {
		return time.Time{}, false
	}
	return issued.Add(proto.StartIdempotencyKeep), true
}

func TodoWaitsForStart(origin, startError string, done, cancelled, putOff, hasActive bool, reopenedAt *time.Time, since time.Time) bool {
	return !since.IsZero() && origin != "" && !done && !cancelled && !putOff && startError == "" &&
		!hasActive && (reopenedAt == nil || !reopenedAt.After(since))
}

func ReconnectStartTarget(taskMachine string, hasAttempt bool, attemptMachine string, queued bool, queueMachine string) string {
	if hasAttempt {
		return attemptMachine
	}
	if queued && queueMachine != "" {
		return queueMachine
	}
	return taskMachine
}

func ExpiredStartStatus(st proto.StartStatus) (retrySafe bool, sessionID string, known bool) {
	if st.State == proto.StartStatusUnknown && st.SessionID == "" && st.RetrySafe {
		return true, "", true
	}
	if st.State == proto.StartStatusStarted && st.SessionID != "" {
		return false, st.SessionID.String(), true
	}
	return false, "", false
}

func StartStatusOutcome(st proto.StartStatus) (sessionID string, started, pending bool) {
	if st.State == proto.StartStatusPending {
		return "", false, true
	}
	if id := strings.TrimSpace(st.SessionID.String()); st.State == proto.StartStatusStarted && id != "" {
		return id, true, false
	}
	return "", false, false
}

func AttemptMatchesBinding(attemptMachine, wantMachine, attemptLauncher, wantLauncher string) bool {
	return attemptMachine == wantMachine && (attemptLauncher == "" || wantLauncher == "" || attemptLauncher == wantLauncher)
}

func WorkspaceMatchDir(cwd, wsDir string, dedicated bool) string {
	if dedicated {
		return strings.TrimSpace(wsDir)
	}
	return strings.TrimSpace(cwd)
}

func AppendAutoRetryReason(reasons []string, reason string, kept int) []string {
	reasons = append(reasons, reason)
	if len(reasons) > kept {
		reasons = reasons[len(reasons)-kept:]
	}
	return reasons
}

func LastAutoRetryReason(reasons []string) string {
	if len(reasons) == 0 {
		return ""
	}
	return reasons[len(reasons)-1]
}

var (
	// ErrAttemptSuperseded indicates another attempt replaced the plan's start attempt key.
	ErrAttemptSuperseded = errors.New("start attempt superseded")
	// ErrStillPending indicates the node confirmed the original start op is still running.
	ErrStillPending = errors.New("agent start is still pending")
)

type stillPendingError struct{ err error }

func (e stillPendingError) Error() string        { return e.err.Error() }
func (e stillPendingError) Unwrap() error        { return e.err }
func (e stillPendingError) Is(target error) bool { return target == ErrStillPending }

func WrapStillPending(err error) error { return stillPendingError{err: err} }

func AutoRetryable(err error, excluded, refusedOrStalled, i18nNonOffline, transientOrOffline bool, wsCode, wsReason string) bool {
	if err == nil || excluded || refusedOrStalled || i18nNonOffline {
		return false
	}
	if wsCode != "" && (wsCode != "operation_unknown" || strings.TrimSpace(wsReason) == "" || WorkspaceProblemStalledReason(wsReason)) {
		return false
	}
	var re *rpc.Error
	if errors.As(err, &re) && re.Code != "" && re.Code != proto.CodeTerminalNotReady {
		return false
	}
	return transientOrOffline || ReadsPassing(err.Error())
}

func LiveWorkspaceSession(c proto.Session, stopped bool) bool {
	return !c.Assistant && !c.Archived && c.StartError == "" &&
		c.Status != proto.StatusOffline && c.Status != proto.StatusInterrupted && !stopped
}

func MatchCreationSession(list []proto.Session, todoID string, linked map[string]bool) (string, bool) {
	for _, c := range list {
		if c.CreationID() == todoID && !SessionOwnedByAnyTodo(linked, c) {
			return c.SessionID, true
		}
	}
	return "", false
}

func FilterLateWorkspaceSessions(list []proto.Session, todoID string, linked, preStart map[string]bool, startAttemptAt time.Time, dedicated bool, launcher, wantAgent string, keep func(proto.Session) bool) []proto.Session {
	var matches []proto.Session
	for _, c := range list {
		if !keep(c) || SessionBelongsToOtherTodo(c, todoID, linked) {
			continue
		}
		if MatchLateWorkspaceSession(c, preStart, startAttemptAt, dedicated, launcher, wantAgent) {
			matches = append(matches, c)
		}
	}
	return matches
}

// MatchLateWorkspaceSession reports whether a live, directory-matched session c qualifies as a late session
// created by a start attempt whose result was unknown.
func MatchLateWorkspaceSession(c proto.Session, preStart map[string]bool, startAttemptAt time.Time, dedicated bool, launcher, wantAgent string) bool {
	if preStart != nil && preStart[c.SessionID] {
		return false
	}
	if dedicated {
		if c.SourceKind != proto.SourceRuntime && !c.StartedByPersona {
			return false
		}
		return (preStart != nil && c.UpdatedAt.IsZero()) || FreshSince(c.UpdatedAt, startAttemptAt)
	}
	if preStart == nil || !c.StartedByPersona || !FreshSince(c.UpdatedAt, startAttemptAt) {
		return false
	}
	return launcher == "" || c.Launcher == launcher || (wantAgent != "" && c.Agent == wantAgent)
}

func PickNewestSession(matches []proto.Session) (proto.Session, bool) {
	if len(matches) == 0 {
		return proto.Session{}, false
	}
	best := matches[0]
	for _, c := range matches[1:] {
		if c.UpdatedAt.After(best.UpdatedAt) {
			best = c
		}
	}
	return best, true
}

// LaunchDispatched reports whether a launch crossed the send boundary without a confirmed NotSent return.
func LaunchDispatched(sent bool, err error) bool { return sent && !errors.Is(err, rpc.ErrNotSent) }

// RunAutoRetry drives automatic start retries, keeping unconfirmed starts from
// duplicating launches and counting only actual dispatched retries.
func RunAutoRetry(
	ctx context.Context, mid, sid string, err error, cancels *[]context.CancelFunc,
	backoff []time.Duration,
	autoRetryable func(error) bool,
	wait func(ctx context.Context, err error, base, capWait time.Duration) bool,
	stillWanted func() bool,
	hasAttempt func() bool,
	definiteFailure func(error) bool,
	unconfirmed func(error) bool,
	clearAttempt func(context.Context) error,
	reconcileAttempt func(context.Context, error) (string, string, error),
	legacyCheck func(context.Context, error) (mid, sid string, found, wait bool),
	newAttemptCtx func() (context.Context, context.CancelFunc),
	start func(context.Context) (mid, sid string, sent bool, err error),
	noteRetry func(context.Context, int, error),
) (context.Context, string, string, error, int) {
	dispatched, waits := 0, 0
	for err != nil && dispatched < len(backoff) && waits < len(backoff) && autoRetryable(err) {
		if !wait(ctx, err, backoff[max(dispatched, waits)], max(backoff[len(backoff)-1], 5*time.Minute)) || !stillWanted() {
			break
		}
		rctx, rcancel := newAttemptCtx()
		*cancels = append(*cancels, rcancel)
		if hasAttempt() && definiteFailure(err) {
			if cerr := clearAttempt(rctx); cerr != nil {
				if errors.Is(cerr, ErrAttemptSuperseded) {
					return rctx, "", "", ErrAttemptSuperseded, dispatched
				}
				break
			}
		} else if hasAttempt() && unconfirmed(err) {
			if rm, rsid, rerr := reconcileAttempt(rctx, err); rerr == nil {
				return rctx, rm, rsid, nil, dispatched
			} else if errors.Is(rerr, ErrAttemptSuperseded) {
				return rctx, "", "", ErrAttemptSuperseded, dispatched
			} else if errors.Is(rerr, ErrStillPending) {
				waits++
				continue
			}
		} else if !hasAttempt() {
			if m, session, found, shouldWait := legacyCheck(rctx, err); found {
				return rctx, m, session, nil, dispatched
			} else if shouldWait {
				waits++
				continue
			}
		}
		prevErr := err
		var sent bool
		ctx = rctx
		mid, sid, sent, err = start(rctx)
		if LaunchDispatched(sent, err) {
			dispatched++
			noteRetry(rctx, dispatched, prevErr)
		} else if err != nil {
			waits++
		}
	}
	return ctx, mid, sid, err, dispatched
}

// ReconcileKeyedAttempt checks whether a keyed start attempt was superseded,
// already started, or is still pending on the node.
func ReconcileKeyedAttempt(ctx context.Context, fallbackErr error, superseded func() bool, query func() (proto.StartStatus, error), check func(proto.StartStatus) (sid string, found, pending bool), adopt func(sid string) (string, string, error)) (string, string, error) {
	if superseded() {
		return "", "", ErrAttemptSuperseded
	}
	if st, err := query(); err == nil {
		if sid, found, pending := check(st); found {
			if superseded() {
				return "", "", ErrAttemptSuperseded
			}
			return adopt(sid)
		} else if pending {
			if superseded() {
				return "", "", ErrAttemptSuperseded
			}
			return "", "", WrapStillPending(fallbackErr)
		}
	}
	return "", "", fallbackErr
}

// ReconcileUnkeyedStart checks start.status, creation_id, and late workspace sessions
// for a start attempt without a persisted idempotency key.
func ReconcileUnkeyedStart(todoID string, opID string, queryOp func(string) (proto.StartStatus, bool), checkStatus func(proto.StartStatus) (string, bool, bool), listSessions func() ([]proto.Session, map[string]bool, bool), filterLate func([]proto.Session, map[string]bool) []proto.Session) (sid string, found, pending, listed bool) {
	if opID != "" {
		if st, ok := queryOp(opID); ok {
			if id, ok, pend := checkStatus(st); ok || pend {
				return id, ok, pend, true
			}
		}
	}
	list, linked, ok := listSessions()
	if !ok {
		return "", false, false, false
	}
	if id, ok := MatchCreationSession(list, todoID, linked); ok {
		return id, true, false, true
	}
	if best, ok := PickNewestSession(filterLate(list, linked)); ok {
		return best.SessionID, true, false, true
	}
	return "", false, false, true
}

// CheckStartStatus resolves a node start.status reply against known to-do sessions.
func CheckStartStatus(todoID string, st proto.StartStatus, known func() (map[string]bool, bool), lookup func(id string) proto.Session) (sid string, found, pending bool) {
	id, started, pending := StartStatusOutcome(st)
	if started {
		if linked, ok := known(); ok {
			sess := lookup(id)
			sess.SessionID = id
			if !SessionBelongsToOtherTodo(sess, todoID, linked) {
				return id, true, false
			}
		}
	}
	return "", false, pending
}

// ExpiredStartOutcome decides whether an expired keyed start is safe to retry,
// still running (returning the live session), or unknown.
func ExpiredStartOutcome(ready bool, unknownErr error, query func() (proto.StartStatus, error), presence func(sid string) (proto.Session, bool, bool, bool, error)) (proto.Session, error) {
	if !ready {
		return proto.Session{}, unknownErr
	}
	status, err := query()
	retrySafe, sid, known := ExpiredStartStatus(status)
	if err != nil || !known {
		return proto.Session{}, unknownErr
	}
	if retrySafe {
		return proto.Session{}, nil
	}
	row, stopped, listed, confirmedMissing, err := presence(sid)
	if err != nil {
		return proto.Session{}, unknownErr
	}
	if listed && !stopped {
		return row, nil
	}
	if listed || confirmedMissing {
		return proto.Session{}, nil
	}
	return proto.Session{}, unknownErr
}

func SelectRetryBackoff(override, fallback []time.Duration) []time.Duration {
	if override != nil {
		return override
	}
	return fallback
}

// ReconnectSweepAction classifies what a sweep should do for a reconnect-queued task.
func ReconnectSweepAction(claimed, waits, expired bool, reachable func() bool) string {
	switch {
	case claimed:
		return ""
	case !waits:
		return "clear"
	case expired:
		return "fail"
	case reachable():
		return "dispatch"
	default:
		return ""
	}
}

// ClearAttemptCheck returns the error to propagate after attempting to clear a recorded start attempt.
func ClearAttemptCheck(changed bool, err error) error {
	if err != nil {
		return err
	}
	if !changed {
		return errors.New("recorded start attempt could not be cleared")
	}
	return nil
}

// CanFindLateWorkspaceSessions reports whether late directory-based session matching may run.
func CanFindLateWorkspaceSessions(workspaceErrStage string, hasPreStart bool, startAttemptAt time.Time, cwd, wsDir string, dedicated bool) (string, bool) {
	matchDir := WorkspaceMatchDir(cwd, wsDir, dedicated)
	if PreLaunchWorkspaceFailure(workspaceErrStage) || (!hasPreStart && startAttemptAt.IsZero()) || matchDir == "" {
		return "", false
	}
	return matchDir, true
}

// ParkReconnect validates wait eligibility and expiry before persisting a reconnect queue entry.
func ParkReconnect(waits, hasAttempt bool, key proto.StartIdempotencyKey, now time.Time, replace func(expires time.Time) bool, notify func()) bool {
	if !waits {
		return false
	}
	expires, ok := ReconnectWaitExpiry(hasAttempt, key, now)
	if !ok || !replace(expires) {
		return false
	}
	notify()
	return true
}

// RetryReconnect decides whether a manual retry can dispatch a reconnect-queued task immediately.
func RetryReconnect(hasMachine, reachable, claimed, beforeExpiry bool, offlineErr, notRetryableErr error, dispatch func() bool) (bool, error) {
	if !hasMachine {
		return false, notRetryableErr
	}
	if !reachable {
		return false, offlineErr
	}
	return !claimed && beforeExpiry && dispatch(), nil
}

// CheckReconnectTodo normalizes todo-run queueing errors during a reconnect replay.
func CheckReconnectTodo(waits bool, queueRun func() error, errNotFound, errRunChanged, errStateConflict, errCompleted error) error {
	if !waits {
		return errCompleted
	}
	err := queueRun()
	if errors.Is(err, errNotFound) || errors.Is(err, errRunChanged) || errors.Is(err, errStateConflict) {
		return errCompleted
	}
	return err
}

// EnsureAttempt validates an existing attempt binding or runs persist to save a new attempt.
func EnsureAttempt(hasExisting, existingMatches bool, persist func() (bool, error)) error {
	if hasExisting {
		if !existingMatches {
			return errors.New("the Agent start is already bound to another computer or launcher")
		}
		return nil
	}
	saved, err := persist()
	if err != nil {
		return err
	}
	if !saved {
		return errors.New("the planned Agent start changed before dispatch")
	}
	return nil
}

// RunLegacyAutoRetryCheck checks whether an unkeyed start already created a session or must wait.
func RunLegacyAutoRetryCheck(couldHaveStarted, unconfirmed, hasOpID bool, startedMeanwhile func() (string, string, bool, bool, bool), adopt func(string, string) (string, string, error)) (string, string, bool, bool) {
	if !couldHaveStarted || (!unconfirmed && !hasOpID) {
		return "", "", false, false
	}
	if m, session, found, pending, listed := startedMeanwhile(); found {
		am, as, aerr := adopt(m, session)
		return am, as, aerr == nil, false
	} else {
		return "", "", false, pending || !listed
	}
}

// ShouldReconcileUnconfirmed reports whether an error leaves a keyed attempt needing final receipt reconciliation.
func ShouldReconcileUnconfirmed(err error, hasAttempt, unconfirmed, wanted bool) bool {
	return err != nil && !errors.Is(err, ErrStillPending) && !errors.Is(err, ErrAttemptSuperseded) &&
		hasAttempt && unconfirmed && wanted
}

// TrackLaunchDispatch runs one launch attempt with a fresh delivery marker, propagates confirmed dispatch to prev,
// and reports whether the launch was actually dispatched.
func TrackLaunchDispatch(prev *atomic.Bool, run func(sent *atomic.Bool) (string, string, error)) (string, string, bool, error) {
	var sent atomic.Bool
	mid, sid, err := run(&sent)
	dispatched := LaunchDispatched(sent.Load(), err)
	if dispatched && prev != nil {
		prev.Store(true)
	}
	return mid, sid, dispatched, err
}

// NormalizeSupersededFailure turns an atomic store supersession error into (true, nil).
func NormalizeSupersededFailure(superseded bool, err, errSuperseded error) (bool, error) {
	if errors.Is(err, errSuperseded) {
		return true, nil
	}
	return superseded, err
}

// RetryCandidate prefers a confirmed creation ID in either kind of workspace.
// Only a verified dedicated directory can match a session without a creation ID.
// A launcher override cannot silently switch away from an existing session.
func RetryCandidate(list []proto.Session, linked map[string]bool, todoID, machine, launcher string, hasAttempt bool,
	dir string, since time.Time, live, inDir func(proto.Session) bool, unknown error) (proto.Session, bool, error) {
	for _, c := range list {
		if !live(c) || c.CreationID() != todoID {
			continue
		}
		if SessionOwnedByAnyTodo(linked, c) {
			if hasAttempt {
				return proto.Session{}, false, unknown
			}
			continue
		}
		if launcher != "" {
			return proto.Session{}, false, fmt.Errorf("a previous start already created session %s on %s; inspect or stop it before starting on %s", c.SessionID, machine, launcher)
		}
		return c, true, nil
	}
	if dir == "" {
		return proto.Session{}, false, nil
	}
	var matches []proto.Session
	for _, c := range list {
		if !live(c) || SessionBelongsToOtherTodo(c, todoID, linked) || !inDir(c) || !FreshForDedicatedReconcile(c, since) {
			continue
		}
		if c.SourceKind == proto.SourceRuntime || c.StartedByPersona {
			matches = append(matches, c)
		}
	}
	if len(matches) == 0 {
		return proto.Session{}, false, nil
	}
	if len(matches) == 1 && launcher == "" {
		return matches[0], true, nil
	}
	ids := make([]string, 0, len(matches))
	for _, c := range matches {
		ids = append(ids, c.SessionID)
	}
	return proto.Session{}, false, fmt.Errorf("workspace %s on %s already has live session(s) (%s); inspect or stop them instead of launching another concurrent Agent", dir, machine, strings.Join(ids, ", "))
}
