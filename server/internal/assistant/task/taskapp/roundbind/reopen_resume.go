package roundbind

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Actions returned by DecideRecoveredTurn when recoverUnjudgedResumed matches the latest closed
// transcript turn to the turn ledger entry.
const (
	// StoppedResumedWait keeps resumed_at and records only in-memory dedup (markResumedLooked)
	// because a judgment retry or deferred action is still pending on the ledger.
	StoppedResumedWait = iota
	// StoppedResumedKeepRecovered keeps resumed_at and records durable dedup (markResumedRecovered)
	// across restarts because the latest closed turn was interrupted with no later done report.
	StoppedResumedKeepRecovered
	// StoppedResumedClear clears stale resumed_at and records durable dedup.
	StoppedResumedClear
	// StoppedResumedResume records durable dedup and resumes judging an unjudged closed turn.
	StoppedResumedResume
	// StoppedResumedRejudge discards a stale judgment, records durable dedup, and re-judges.
	StoppedResumedRejudge
	// StoppedResumedAutoFinish records durable dedup and judges a post-turn done report.
	StoppedResumedAutoFinish
)

// Outcomes returned by ClassifyUnconfirmedEnd when a task with an unconfirmed idle-compaction
// list edge is re-checked against its session transcript.
const (
	// UnconfirmedIdleCompaction means the agent is idle with no open turn and no new closed turn.
	UnconfirmedIdleCompaction = iota
	// UnconfirmedStillOpen means the transcript shows an open turn or is awaiting an answer.
	UnconfirmedStillOpen
	// UnconfirmedRealTurn means a new closed turn finished after the compaction tail and must be judged.
	UnconfirmedRealTurn
)

// idleCompactionMaxSkew bounds the transcript-tail fallback for older nodes that do not emit an
// explicit proto.Compaction flag so an older compaction notice can never match a later real prompt.
const (
	idleCompactionBackWindow    = 30 * time.Second
	idleCompactionForwardWindow = 5 * time.Second
)

// EffectiveReopenedWork returns the effective work timestamp for a reopened task when an in-memory
// working start is missing or predates reopenedAt, using a post-reopen report_to_supervisor(done)
// or resumed_at marker as evidence that work ran after reopening.
func EffectiveReopenedWork(reopenedAt *time.Time, work time.Time, worked bool, resumedAt *time.Time, reportKind string, reportAt time.Time) (time.Time, bool) {
	if reopenedAt == nil || (worked && work.After(*reopenedAt)) {
		return work, worked
	}
	if reportKind == "done" && reportAt.After(*reopenedAt) {
		return reportAt, true
	}
	if resumedAt != nil && resumedAt.After(*reopenedAt) {
		return *resumedAt, true
	}
	return work, worked
}

// IsStandaloneCompactionRow reports whether a session list row represents standalone compaction
// maintenance (actively running, or a trailing working poll immediately after completion before
// the terminal spinner clears) that must not emit a new work edge.
func IsStandaloneCompactionRow(c *proto.Compaction, status string, updatedAt time.Time) bool {
	if c.Running() {
		return true
	}
	return c != nil && c.State == proto.CompactionDone && c.FinishedAt != nil &&
		status == proto.StatusWorking && !updatedAt.After(*c.FinishedAt)
}

// HasActiveWorkingRow reports whether any active task session row is currently running or blocked
// on a pending interaction (excluding explicit standalone compaction maintenance rows). Used to
// refuse task_review(accepted) while an agent is actively working or waiting on a permission
// prompt even if resumed_at has not been set yet.
func HasActiveWorkingRow(sessions []proto.Session) bool {
	for _, c := range sessions {
		if c.Status == proto.StatusBlocked || c.State == proto.StateNeedsYou || c.PendingInteractions > 0 || c.Starting ||
			c.Work != nil && c.Work.Phase == proto.WorkBlocked && c.Work.InteractionID != "" {
			return true
		}
		if (c.Status == proto.StatusWorking || c.State == proto.StateWorking) &&
			!IsStandaloneCompactionRow(c.Compaction, c.Status, c.UpdatedAt) {
			return true
		}
	}
	return false
}

// IsIdleCompactionListEdge reports whether a session-list working edge on an idle supervised task
// corresponds solely to a recent trailing compaction notice after an already-closed turn, returning
// that closed turn key when matched. Both the compaction notice timestamp and the session row
// timestamp must be non-zero and within the bounded skew window so an older compaction never
// suppresses a later real prompt.
func IsIdleCompactionListEdge(items []proto.Item, at time.Time, hasTurn bool, turnKey string) (string, bool) {
	key, noticeAt, ok := transcript.CompactionTailNoticeAt(items)
	if !ok || noticeAt.IsZero() || at.IsZero() {
		return "", false
	}
	if hasTurn && turnKey != "" && turnKey != key {
		return "", false
	}
	if noticeAt.Before(at.Add(-idleCompactionBackWindow)) || noticeAt.After(at.Add(idleCompactionForwardWindow)) {
		return "", false
	}
	return key, true
}

// ClassifyUnconfirmedEnd determines whether a transcript read after an unconfirmed idle-compaction
// list edge proves an in-flight turn (UnconfirmedStillOpen), genuine idle compaction with a
// positive trailing compaction notice after the already-settled closed turn
// (UnconfirmedIdleCompaction), or a newly completed / unconfirmable turn (UnconfirmedRealTurn)
// that must fall back to normal settlement and judging.
func ClassifyUnconfirmedEnd(suppressedKey, endKey string, closed, awaitingAnswer, matchesLedger bool, items []proto.Item) int {
	if awaitingAnswer || transcript.HasOpenTurn(items) {
		return UnconfirmedStillOpen
	}
	if !closed {
		return UnconfirmedRealTurn
	}
	isNew := !matchesLedger
	if suppressedKey != "" && endKey != "" {
		isNew = endKey != suppressedKey
	}
	if isNew {
		return UnconfirmedRealTurn
	}
	if key, _, ok := transcript.CompactionTailNoticeAt(items); !ok || (endKey != "" && key != endKey) {
		return UnconfirmedRealTurn
	}
	return UnconfirmedIdleCompaction
}

// ConfirmUnconfirmedIdle verifies whether every active agent of a task with a persisted
// unconfirmed compaction edge is now genuinely idle with no open turn or new closed turn.
// Unreachable, active, or blocked agents fail closed (returning false without mutating the mark).
// When a listed confirmed-stopped agent has an unreadable transcript or an open turn, promoteStart
// turns the marker into a real start (resumed_at) so settlement and read-only history fallback
// take over. Newly closed turns invoke onNewTurn and fail closed. When active agents are missing
// from sessions, inspectUnlisted inspects every unlisted agent: transient read failures or
// open/interrupted/blocked transcripts refuse, newly closed turns trigger judge, and when every
// unlisted agent is already judged (or explicitly not_found) clearUnconfirmed clears the marker.
func ConfirmUnconfirmedIdle(
	suppressedKey string,
	reached bool,
	activeCount int,
	sessions []proto.Session,
	sessionBlocked func(proto.Session) bool,
	readTurn func(proto.Session) (endKey string, closed, awaitingAnswer, matchesLedger, lateAbort, read, notFound bool, items []proto.Item),
	onNewTurn func(proto.Session),
	inspectUnlisted func() (refuse bool, judge func()),
	promoteStart func(),
	clearUnconfirmed func(),
) bool {
	if !reached {
		return false
	}
	if activeCount <= 0 {
		clearUnconfirmed()
		return true
	}
	if HasActiveWorkingRow(sessions) {
		return false
	}
	for _, c := range sessions {
		if sessionBlocked != nil && sessionBlocked(c) {
			return false
		}
		endKey, closed, awaitingAnswer, matchesLedger, _, read, _, items := readTurn(c)
		if !read {
			if promoteStart != nil && c.Status == proto.StatusOffline && (c.Capabilities == nil || !c.Capabilities.Send) {
				promoteStart()
			}
			return false
		}
		switch ClassifyUnconfirmedEnd(suppressedKey, endKey, closed, awaitingAnswer, matchesLedger, items) {
		case UnconfirmedStillOpen:
			if promoteStart != nil {
				promoteStart()
			}
			return false
		case UnconfirmedRealTurn:
			if onNewTurn != nil {
				onNewTurn(c)
			}
			return false
		}
	}
	if len(sessions) < activeCount {
		if inspectUnlisted == nil {
			return false
		}
		refuse, judge := inspectUnlisted()
		if refuse {
			return false
		}
		if judge != nil {
			judge()
			return false
		}
		clearUnconfirmed()
		return true
	}
	clearUnconfirmed()
	return true
}

// ConfirmUnconfirmedIdleTracked is ConfirmUnconfirmedIdle where newly finished turns (both listed
// and unlisted) are settled via GoUnderTrackedGate so shutdown waits for them and Stop cancels
// their context.
func ConfirmUnconfirmedIdleTracked(
	suppressedKey string,
	reached bool,
	activeCount int,
	settling bool,
	recover *RecoverGate,
	judging *Judging,
	ctx context.Context,
	sessions []proto.Session,
	sessionBlocked func(proto.Session) bool,
	readTurn func(proto.Session) (endKey string, closed, awaitingAnswer, matchesLedger, lateAbort, read, notFound bool, items []proto.Item),
	settleNewTurn func(context.Context, proto.Session),
	inspectUnlisted func() (refuse bool, judge func(context.Context)),
	promoteStart func(),
	clearUnconfirmed func(),
) bool {
	return ConfirmUnconfirmedIdle(suppressedKey, reached, activeCount, sessions, sessionBlocked, readTurn, func(c proto.Session) {
		GoUnderTrackedGate(settling, recover, judging, ctx, "", func(gctx context.Context) { settleNewTurn(gctx, c) })
	}, func() (bool, func()) {
		if inspectUnlisted == nil {
			return false, nil
		}
		refuse, judge := inspectUnlisted()
		if refuse || judge == nil {
			return refuse, nil
		}
		return false, func() {
			GoUnderTrackedGate(settling, recover, judging, ctx, "", judge)
		}
	}, promoteStart, clearUnconfirmed)
}

// PromoteUnconfirmedStart runs fn under completionMu when allowReconcile is true and the service
// is not stopping.
func PromoteUnconfirmedStart(allowReconcile, stopped bool, mu sync.Locker, fn func()) {
	if allowReconcile && !stopped {
		RunLocked(mu, fn)
	}
}

// LastSendAfterReview returns the latest delivered-send timestamp from a supervision FollowedUpAt
// (counted only when strictly after the latest review timestamp so task_review writes are excluded)
// and any additional in-flight or unsettled send timestamps.
func LastSendAfterReview(followedUpAt *time.Time, lastReviewAt time.Time, extra ...time.Time) time.Time {
	var latest time.Time
	if followedUpAt != nil && (lastReviewAt.IsZero() || followedUpAt.After(lastReviewAt)) {
		latest = *followedUpAt
	}
	for _, ts := range extra {
		if ts.After(latest) {
			latest = ts
		}
	}
	return latest
}

// CheckCoversResumed reports whether a persisted TodoCheck already judged the round marked by
// resumedAt (both check.at and check.work_since are at or after resumedAt at microsecond storage
// precision). Verdict "done" always covers the round; verdict "not_done" also covers it when the
// caller confirms a stale pre-merge check whose delivery PRs subsequently merged (deliveryMerged),
// so an archived/stopped round cannot stay refused forever.
func CheckCoversResumed(resumedAt *time.Time, checkVerdict string, checkAt, checkWorkSince time.Time, deliveryMerged bool) bool {
	if resumedAt == nil || (checkVerdict != "done" && !(checkVerdict == "not_done" && deliveryMerged)) || checkAt.IsZero() || checkWorkSince.IsZero() {
		return false
	}
	mark := resumedAt.UTC().Truncate(time.Microsecond)
	return !checkAt.UTC().Truncate(time.Microsecond).Before(mark) &&
		!checkWorkSince.UTC().Truncate(time.Microsecond).Before(mark)
}

// CheckCoversAt is CheckCoversResumed returning (true, checkAt) when covered and (false, zero)
// otherwise.
func CheckCoversAt(resumedAt *time.Time, hasCheck bool, checkVerdict string, checkAt, checkWorkSince time.Time, deliveryMerged bool) (bool, time.Time) {
	if hasCheck && CheckCoversResumed(resumedAt, checkVerdict, checkAt, checkWorkSince, deliveryMerged) {
		return true, checkAt
	}
	return false, time.Time{}
}

func unresolvedSend(resumedAt, lastSendAt, turnEndedAt time.Time) bool {
	return !lastSendAt.IsZero() && lastSendAt.After(resumedAt) && !turnEndedAt.After(lastSendAt)
}

// CanReconcileStoppedResumed reports whether task_review(accepted) may reconcile a stopped task's
// resumed_at marker instead of refusing immediately. A delivered send after resumedAt keeps
// refusal active until a subsequent turn ends after that send. An observed start
// without a done report or check needs confirmed absence before transcript recovery.
func CanReconcileStoppedResumed(resumedAt *time.Time, turnStartHeard bool, progressKind string, progressAt, lastSendAt, turnEndedAt time.Time, checkCoversResumed, confirmedUnlisted bool) bool {
	if resumedAt == nil {
		return false
	}
	if unresolvedSend(*resumedAt, lastSendAt, turnEndedAt) {
		return false
	}
	if checkCoversResumed || progressKind == "done" && !progressAt.Before(*resumedAt) {
		return true
	}
	return !turnStartHeard || confirmedUnlisted
}

// ShouldFinishOpenForAccept reports whether recoverUnjudgedResumedIn (in forAccept mode) may clear
// a stale resumed_at marker when no native closed turn end is found. It returns false whenever the
// transcript has an open turn or is awaiting an answer, keeping accept refused over in-flight work.
func ShouldFinishOpenForAccept(forAccept, awaitingAnswer bool, items []proto.Item) bool {
	return forAccept && !awaitingAnswer && !transcript.HasOpenTurn(items)
}

// ShouldRejudgeTurn reports whether an existing turn ledger judgment is stale for the current
// resumed/reopened round and must be judged fresh instead of skipped or replayed.
func ShouldRejudgeTurn(judgedAt time.Time, judgedSkip string, runCurrent bool, progressKind string, progressAt time.Time) bool {
	if judgedSkip != "" || !runCurrent {
		return true
	}
	return progressKind == "done" && progressAt.After(judgedAt)
}

// DecideRecoveredTurn chooses the reconciliation action when recoverUnjudgedResumed finds that the
// agent's latest closed turn matches the ledger entry. Interrupted turns without a later done
// report return StoppedResumedKeepRecovered (durable dedup, keeping resumed_at set); deferred
// actions and judge-failure backoffs return StoppedResumedWait (in-memory dedup).
func DecideRecoveredTurn(turnDone, turnInterrupted, deferred, hasJudgeFailures, hasJudged bool, judgedAt time.Time, judgedSkip string, runCurrent bool, turnAt time.Time, progKind string, progAt time.Time, skipEmpty bool) int {
	if !turnDone {
		if progKind == "done" && progAt.After(turnAt) && skipEmpty {
			return StoppedResumedAutoFinish
		}
		if turnInterrupted {
			return StoppedResumedKeepRecovered
		}
		return StoppedResumedClear
	}
	if deferred || hasJudgeFailures {
		return StoppedResumedWait
	}
	if !hasJudged {
		return StoppedResumedResume
	}
	if ShouldRejudgeTurn(judgedAt, judgedSkip, runCurrent, progKind, progAt) && skipEmpty {
		return StoppedResumedRejudge
	}
	return StoppedResumedClear
}

// BriefCompletionRound computes the round id and start timestamp for recording a brief completion
// event. The first completion for baseRound keeps baseRound so calibration matches it; a subsequent
// report_to_supervisor(done) on a newly resumed round (resumedAt strictly after the previous
// completion, or an unconfirmed suppressed round whose report arrived after the previous completion)
// gets a distinct resumed round id so brief.log and completion_reported_at update.
func BriefCompletionRound(baseRound string, baseStart time.Time, prevCompletionAt *time.Time, source string, resumedAt *time.Time, unconfirmedNow ...time.Time) (roundID string, start time.Time, skip bool) {
	if prevCompletionAt == nil {
		return baseRound, baseStart, false
	}
	if source == "report_to_supervisor" {
		if resumedAt != nil && resumedAt.After(*prevCompletionAt) {
			r := resumedAt.UTC()
			return baseRound + "@resumed:" + r.Format(time.RFC3339Nano), r, false
		}
		if len(unconfirmedNow) > 0 && !unconfirmedNow[0].IsZero() && unconfirmedNow[0].After(*prevCompletionAt) {
			r := unconfirmedNow[0].UTC()
			return baseRound + "@resumed:" + r.Format(time.RFC3339Nano), r, false
		}
	}
	return "", time.Time{}, true
}

// BriefCompletionRoundLazy is BriefCompletionRound with a lazy unconfirmed-start check so callers
// only query the turn ledger when a report_to_supervisor(done) arrives with prevCompletionAt != nil
// and resumedAt == nil.
func BriefCompletionRoundLazy(baseRound string, baseStart time.Time, prevCompletionAt *time.Time, source string, resumedAt *time.Time, isUnconfirmed func() bool, now time.Time) (string, time.Time, bool) {
	if prevCompletionAt != nil && source == "report_to_supervisor" && resumedAt == nil && isUnconfirmed != nil && isUnconfirmed() {
		return BriefCompletionRound(baseRound, baseStart, prevCompletionAt, source, nil, now)
	}
	return BriefCompletionRound(baseRound, baseStart, prevCompletionAt, source, resumedAt)
}

// ApplyDeferredRealStart lands a real FromList start after off-queue transcript verification,
// skipping stale/already-heard starts and preserving any settle timer or done report recorded after
// deferAt.
func ApplyDeferredRealStart(deferAt time.Time, skipStart, hasNewerTimer bool, progKind string, progAt time.Time, cancelTimer, clearDone, startWork func()) {
	if skipStart {
		return
	}
	if !hasNewerTimer && cancelTimer != nil {
		cancelTimer()
	}
	if (progKind != "done" || progAt.Before(deferAt)) && clearDone != nil {
		clearDone()
	}
	startWork()
}

// ResumedPrecheckOutcome classifies the initial ledger state in recoverUnjudgedResumed.
const (
	ResumedPrecheckProceed = iota
	ResumedPrecheckSkip
	ResumedPrecheckClearAlreadyJudged
)

// HasActiveWorkingAndDetail combines HasActiveWorkingRow with UnconfirmedAcceptWaitDetail so
// callers can check active working/blocked rows and capture the suppressed refusal detail in one
// pass.
func HasActiveWorkingAndDetail(sessions []proto.Session) (bool, string) {
	return HasActiveWorkingRow(sessions), UnconfirmedAcceptWaitDetail(sessions)
}

// UnconfirmedAcceptWaitDetail builds an accurate wait detail when task_review(accepted) is refused
// solely for a persisted unconfirmed start (resumed_at == nil). It names active or blocked agents
// (including needs_you) directly without claiming "all agents have stopped", and reports an
// unconfirmed start / unreachable node when no agent row looks active.
func UnconfirmedAcceptWaitDetail(sessions []proto.Session) string {
	var parts []string
	for _, c := range sessions {
		label := c.MachineID + " / " + c.Title
		if c.Title == "" {
			label = c.MachineID + " / " + c.SessionID
		}
		switch {
		case c.Status == proto.StatusBlocked || c.State == proto.StateNeedsYou || c.PendingInteractions > 0 ||
			c.Work != nil && c.Work.Phase == proto.WorkBlocked && c.Work.InteractionID != "":
			parts = append(parts, label+" (needs_you)")
		case c.Starting:
			parts = append(parts, label+" (starting)")
		case (c.Status == proto.StatusWorking || c.State == proto.StateWorking) && !IsStandaloneCompactionRow(c.Compaction, c.Status, c.UpdatedAt):
			parts = append(parts, label+" (working)")
		}
	}
	if len(parts) > 0 {
		return "its start is not confirmed yet; agent active or blocked: " + strings.Join(parts, ", ")
	}
	return "its start is not confirmed yet (node not answering or transcript check pending); wait for confirmation or re-dispatch work"
}

// ClassifyResumedPrecheck decides whether recoverUnjudgedResumed should proceed, skip, or clear a
// resumed_at marker already covered by a judged turnDone ledger entry. hasResumed covers both an
// explicit supervision.resumed_at mark and a restarted first round's ledger start (RoundResumed).
func ClassifyResumedPrecheck(loaded, hasResumed, forAccept, recovered, settling, known, hasFailures, hasDeferred, turnDone, hasJudged bool, judgedAt, resumedAt time.Time) int {
	if !loaded || !hasResumed || (!forAccept && recovered) || settling {
		return ResumedPrecheckSkip
	}
	if known && (hasFailures || hasDeferred) {
		return ResumedPrecheckSkip
	}
	if known && turnDone && hasJudged && !judgedAt.Before(resumedAt) {
		return ResumedPrecheckClearAlreadyJudged
	}
	return ResumedPrecheckProceed
}

// AccessStringFlag reads or updates *m[id] under a caller-held lock once loaded is true, calling
// save only when the map changed.
func AccessStringFlag(loaded, write bool, m *map[string]string, id, key string, on bool, save func()) (string, bool) {
	if !loaded {
		return "", false
	}
	if !write {
		k, ok := (*m)[id]
		return k, ok
	}
	if SetStringFlag(m, id, key, on) {
		save()
	}
	return key, on
}

// SameTurnAnchor reports whether two turn-ledger snapshots describe the same turn identity.
func SameTurnAnchor(aKnown, bKnown bool, aKey, bKey, aState, bState string, aAt, bAt time.Time) bool {
	return aKnown == bKnown && aKey == bKey && aState == bState && aAt.Equal(bAt)
}

// PromptSentAfterSettled reports whether progressAt (a prompt send or active progress recorded on
// the session) is strictly after every settled timestamp of the task (turn end, turn judgment,
// latest review/park, latest progress report).
func PromptSentAfterSettled(progressAt time.Time, settled ...time.Time) bool {
	if progressAt.IsZero() {
		return false
	}
	var latest time.Time
	for _, ts := range settled {
		if ts.After(latest) {
			latest = ts
		}
	}
	return progressAt.After(latest)
}

// CandidateSkip decides whether a watchTurn candidate should be skipped based on deferred-action
// hold, in-memory looked dedup, settled-ledger dedup, and retry backoff.
func CandidateSkip(deferredActive, ignoreLooked, lookedMatch, sameSettledRecord, retryWaits, retryStale, retryActive bool) (skip, recordLooked, pruneRetry bool) {
	if deferredActive {
		return true, false, false
	}
	skip = !ignoreLooked && lookedMatch
	if !skip && !ignoreLooked && sameSettledRecord {
		skip, recordLooked = true, true
	}
	if retryWaits && retryStale {
		pruneRetry = true
	} else if retryWaits && retryActive {
		skip = true
	}
	return skip, recordLooked, pruneRetry
}

// GoUnderTrackedGate runs fn in a goroutine admitted by both recover and judging, using a context
// detached from baseCtx's cancellation so it outlasts the caller while still cancelled immediately
// by judging.Stop and awaited by both judging.Wait and recover.Wait.
func GoUnderTrackedGate(busy bool, recover *RecoverGate, judging *Judging, baseCtx context.Context, todo string, fn func(context.Context)) {
	if busy || !recover.Enter() {
		return
	}
	ctx, leave, ok := judging.Track(context.WithoutCancel(baseCtx), todo)
	if !ok {
		recover.Done()
		return
	}
	go func() {
		defer func() {
			leave()
			recover.Done()
		}()
		fn(ctx)
	}()
}

// DeferUnconfirmedListStart checks whether a FromList working edge on an idle supervised task
// might be an older-node idle compaction and defers it without touching the node on the fleet
// queue. It skips deferral when a prompt/progress was recorded after the task settled (intentional
// trade-off: lastProgressAt also advances on observed progress, so active tasks take the normal
// start path) or when neither a judged ledger turn nor a review/done state exists (an unreviewed
// task after a cut-off turn falls through to the normal path with no extra judgment). Otherwise it
// persists the unconfirmed marker synchronously, then runs an off-queue transcript read under
// recover and judging.Track("", so shutdown waits for it and Stop cancels its context without
// marking the task's turn as settling). Stopped services write nothing and leave the marker. If a
// real-start read finds the task still marked while only the ledger anchor moved (e.g. a previous
// round's settlement landed mid-read), it rechecks once against the current anchor rather than
// dropping the start.
func DeferUnconfirmedListStart(
	fromList, hasSup bool,
	heard func() bool,
	turnInfo func() (known, sameSession, settledTurn, promptAfterSettled bool, key, state string, turnAt time.Time),
	shouldCheck bool,
	at, deferAt time.Time,
	markUnconfirmed func(string),
	recover *RecoverGate,
	judging *Judging,
	baseCtx context.Context,
	readItems func(context.Context) ([]proto.Item, bool),
	runLocked func(func()),
	readCurrent func(context.Context) (stillMarked, known, sameSession bool, key, state string, turnAt time.Time),
	onConfirmed func(ctx context.Context, tailKey string),
	realStartState func() (skipStart, hasNewerTimer bool, progKind string, progAt time.Time),
	cancelTimer func(),
	clearDone, startWork func(context.Context),
) bool {
	if !fromList || !hasSup || heard() {
		return false
	}
	aKnown, aSame, settledTurn, promptAfterSettled, aKey, aState, aAt := turnInfo()
	if promptAfterSettled || !ShouldCheckIdleCompactionListEdge(aKnown, aKey != "", settledTurn, shouldCheck, false) {
		return false
	}
	seedKey := ""
	if aKnown && settledTurn && aSame && aKey != "" {
		seedKey = aKey
	}
	markUnconfirmed(seedKey)
	GoUnderTrackedGate(false, recover, judging, baseCtx, "", func(pctx context.Context) {
		for attempt := 0; attempt < 2; attempt++ {
			items, read := readItems(pctx)
			if !read || judging.Stopped() {
				return
			}
			tailKey, match := IsIdleCompactionListEdge(items, at, aKnown && aSame, aKey)
			recheck := false
			runLocked(func() {
				if judging.Stopped() {
					return
				}
				stillMarked, cKnown, cSame, cKey, cState, cAt := readCurrent(pctx)
				if !stillMarked {
					return
				}
				if !SameTurnAnchor(cKnown, aKnown, cKey, aKey, cState, aState, cAt, aAt) {
					if !match && attempt == 0 {
						aKnown, aSame, aKey, aState, aAt, recheck = cKnown, cSame, cKey, cState, cAt, true
					}
					return
				}
				if match {
					if onConfirmed != nil {
						onConfirmed(pctx, tailKey)
					}
					return
				}
				skipStart, hasNewerTimer, progKind, progAt := realStartState()
				ApplyDeferredRealStart(deferAt, skipStart, hasNewerTimer, progKind, progAt, cancelTimer,
					func() {
						if clearDone != nil {
							clearDone(pctx)
						}
					},
					func() { startWork(pctx) })
			})
			if !recheck {
				return
			}
		}
	})
	return true
}

// ShouldCheckIdleCompactionListEdge reports whether a FromList working edge for a task without a
// heard turn start should inspect the transcript tail for an idle compaction notice.
func ShouldCheckIdleCompactionListEdge(known, hasKey, notBefore, shouldMarkResumed, isDonePhase bool) bool {
	return (known && hasKey && notBefore) || shouldMarkResumed || isDonePhase
}

// SetStringFlag sets or removes key in *m, lazily initializing the map when setting, and reports
// whether *m changed.
func SetStringFlag(m *map[string]string, key, val string, on bool) bool {
	if !on {
		if _, ok := (*m)[key]; !ok {
			return false
		}
		delete(*m, key)
		return true
	}
	if *m == nil {
		*m = map[string]string{}
	}
	if prev, ok := (*m)[key]; ok && prev == val {
		return false
	}
	(*m)[key] = val
	return true
}

// TryEnterRecovering claims per-todo single-flight recovery ownership in *m when not busy and
// enter() succeeds.
func TryEnterRecovering(m *map[string]bool, id string, busy bool, enter func() bool) bool {
	if (*m)[id] || busy || !enter() {
		return false
	}
	if *m == nil {
		*m = map[string]bool{}
	}
	(*m)[id] = true
	return true
}

// Outcomes returned by SettleUnconfirmedEnd when settleTurnReporting resolves an unconfirmed
// compaction start edge. Refused and Later match assistant.turnSettle order (refused=0, later=1).
const (
	UnconfirmedSettleRefused = iota
	UnconfirmedSettleLater
	UnconfirmedMissedStart
)

// SettleUnconfirmedEnd decides how settleTurnReporting handles a Working->Idle edge for a task
// with an unconfirmed compaction start mark, returning the outcome along with the transcript read.
// When the round has already ended and the transcript is unreadable, it falls back to
// UnconfirmedMissedStart when the node explicitly answered not_found or the stopped row carries
// finished-turn evidence (StatusDone or non-empty LastText); transient read failures on an empty
// idle row defer (UnconfirmedSettleLater) so genuine idle compaction is not spuriously judged.
func SettleUnconfirmedEnd(uKey string, settling, hasRowEvidence bool, readTurn func() (endKey string, closed, awaitingAnswer, matchesLedger, lateAbort, read, notFound bool, items []proto.Item), clearUnconfirmed func()) (int, []proto.Item, bool) {
	if settling {
		return UnconfirmedSettleLater, nil, false
	}
	endKey, closed, awaitingAnswer, matchesLedger, lateAbort, read, notFound, items := readTurn()
	if !read {
		if notFound || hasRowEvidence {
			return UnconfirmedMissedStart, nil, false
		}
		return UnconfirmedSettleLater, nil, false
	}
	switch ClassifyUnconfirmedEnd(uKey, endKey, closed, awaitingAnswer, matchesLedger, items) {
	case UnconfirmedStillOpen:
		return UnconfirmedSettleLater, items, true
	case UnconfirmedIdleCompaction:
		clearUnconfirmed()
		return UnconfirmedSettleLater, items, true
	default:
		if lateAbort {
			clearUnconfirmed()
			return UnconfirmedSettleRefused, items, true
		}
		return UnconfirmedMissedStart, items, true
	}
}

// HandleRecoveredSettleTaken decides the follow-up action after settleTurn returned
// RecoveredSettleTaken during resumed-round recovery.
func HandleRecoveredSettleTaken(sameResumed, matchesDoneUnjudged, forAccept bool, resume, finishAccept func()) {
	if !sameResumed {
		return
	}
	if matchesDoneUnjudged {
		resume()
	} else if forAccept {
		finishAccept()
	}
}

// RunLocked runs fn while holding mu.
func RunLocked(mu sync.Locker, fn func()) {
	mu.Lock()
	defer mu.Unlock()
	fn()
}

// GoUnderGate runs fn in a goroutine guarded by enter/done when not busy and enter succeeds.
func GoUnderGate(busy bool, enter func() bool, done, fn func()) {
	if busy || !enter() {
		return
	}
	go func() {
		defer done()
		fn()
	}()
}

// RunRecovering runs fn under per-todo single-flight recovery ownership when not already
// recovering or busy and enter() succeeds.
func RunRecovering(mu sync.Locker, m *map[string]bool, id string, busy func() bool, enter func() bool, done func(), fn func()) {
	entered := false
	RunLocked(mu, func() { entered = TryEnterRecovering(m, id, busy(), enter) })
	if !entered {
		return
	}
	defer func() { RunLocked(mu, func() { delete(*m, id) }); done() }()
	fn()
}

// SaveMapEntry locks mu and inserts k -> v into *m, initializing *m lazily when nil.
func SaveMapEntry[K comparable, V any](mu sync.Locker, m *map[K]V, k K, v V) {
	RunLocked(mu, func() { SetMapEntry(m, k, v) })
}

// SetMapEntry inserts k -> v into *m, initializing *m lazily when nil.
func SetMapEntry[K comparable, V any](m *map[K]V, k K, v V) {
	if *m == nil {
		*m = map[K]V{}
	}
	(*m)[k] = v
}

// WatchNeedsResumedOrUnconfirmed reports whether watchTurn should schedule a recovery pass for a
// task that either has a persisted unconfirmed compaction start or an unrecovered resumed_at round.
func WatchNeedsResumedOrUnconfirmed(allFresh, hasLast, settling, hasUnconf, hasResumed, recovered, retryHold, lookedSame, hasFailures, hasDeferred bool) bool {
	if !allFresh || !hasLast || settling || retryHold {
		return false
	}
	if hasUnconf {
		return true
	}
	return hasResumed && !recovered && !lookedSame && !hasFailures && !hasDeferred
}

// SaveTimeFlag locks mu, checks loaded, sets key to at when changed, and invokes save.
func SaveTimeFlag(mu sync.Locker, m *map[string]time.Time, key string, at time.Time, loaded func() bool, save func()) {
	RunLocked(mu, func() {
		if loaded() && SetTimeFlag(m, key, at) {
			save()
		}
	})
}

// SetTimeFlag sets key in *m to at if not already equal, lazily initializing the map, and reports
// whether *m changed.
func SetTimeFlag(m *map[string]time.Time, key string, at time.Time) bool {
	if (*m)[key].Equal(at) {
		return false
	}
	if *m == nil {
		*m = map[string]time.Time{}
	}
	(*m)[key] = at
	return true
}

// AcceptWriteRefusal rechecks the marker read under completionMu. A list-only
// start can appear after precheck without changing resumed_at or a stop proof.
func AcceptWriteRefusal(id string, open, pending bool, at *time.Time, stillStopped func() bool,
	ledgerRefusal func() error) error {
	if !open {
		return nil
	}
	if pending {
		return taskapp.ResumedWorkErrorWithDetail(id, UnconfirmedAcceptWaitDetail(nil))
	}
	if at == nil || stillStopped != nil && stillStopped() {
		return nil
	}
	return ledgerRefusal()
}

// CheckStaleAcceptWithFallback runs the active-work and unconfirmed-start guards first, checks
// whether session evidence already proves no new work ran in the resumed round (avoiding redundant
// reconciliation or re-judging of pre-resumed turns), then falls back to stopped-round
// reconciliation and read-only offline history acceptance (reviewFallback). When allowReconcile is
// true and reviewFallback permits accept, reconcileReadOnly runs first so any readable unjudged
// closed turn on read-only history is judged before falling back to reviewFallback.
func CheckStaleAcceptWithFallback(
	hasResumed, suppressedWork, allowReconcile bool,
	activeWorking, confirmIdle, stillSuppressedOnly func() bool,
	workingErr, refusal func() error,
	noNewWork func() func() bool,
	reconcile, reconcileReadOnly func(),
	reviewFallback func() (func() bool, bool),
) (func() bool, error) {
	if !hasResumed && !suppressedWork {
		return nil, nil
	}
	if activeWorking() {
		return nil, workingErr()
	}
	if suppressedWork && !confirmIdle() {
		return nil, workingErr()
	}
	if !hasResumed {
		return nil, nil
	}
	if err := refusal(); err == nil {
		return nil, nil
	}
	if noNewWork != nil {
		if stillStopped := noNewWork(); stillStopped != nil {
			return stillStopped, nil
		}
	}
	if allowReconcile && reconcile != nil {
		reconcile()
	}
	err := refusal()
	if err == nil {
		return nil, nil
	}
	if stillSuppressedOnly() {
		return nil, err
	}
	stillStopped, blocked := reviewFallback()
	if blocked {
		return nil, err
	}
	if allowReconcile && reconcileReadOnly != nil {
		reconcileReadOnly()
		if refusal() == nil {
			return nil, nil
		}
		if stillStopped, blocked = reviewFallback(); blocked {
			return nil, err
		}
	}
	return stillStopped, nil
}

// ResumedReviewStillCurrent reports whether a resumed-round review snapshot still holds at the write boundary.
// A concurrent ledger interruption or unconfirmed start invalidates the snapshot regardless of strict mode.
func ResumedReviewStillCurrent(
	found, hasSup bool, curResumed *time.Time, at time.Time,
	sameActive, sameArchive, startInFlight, settling, workCurrent, interrupted, strict, done, cancelled, heard, timer, unconf, autoRunning bool,
	followedUpAt *time.Time, lastRev time.Time, extraSends []time.Time,
) bool {
	if !found || !hasSup || curResumed == nil || !curResumed.Equal(at) ||
		!sameActive || !sameArchive || startInFlight || settling || !workCurrent || interrupted || unconf {
		return false
	}
	return !strict || !done && !cancelled && !heard && !timer && !autoRunning &&
		!LastSendAfterReview(followedUpAt, lastRev, extraSends...).After(at)
}

// LinkedSessionID returns the active linked session ID matching c (including aliases), else c.SessionID.
func LinkedSessionID(c proto.Session, count int, at func(int) (machine, sid string, active bool)) string {
	for i := range count {
		if m, sid, active := at(i); active && m == c.MachineID && proto.SessionNamesID(c, sid) {
			return sid
		}
	}
	return c.SessionID
}

// isLegacyScheduledCheckReview matches pre-#40016 scheduled progress-check reviews (empty By,
// Verdict=="needs_user", WhyOwner=="priority", and a multi-line Note ending in "\nrun_<id>").
func isLegacyScheduledCheckReview(verdict, whyOwner, note string) bool {
	i := strings.LastIndexByte(note, '\n')
	if verdict != "needs_user" || whyOwner != "priority" || i <= 0 {
		return false
	}
	tail := note[i+1:]
	if !strings.HasPrefix(tail, "run_") || len(tail) <= len("run_") {
		return false
	}
	for j := len("run_"); j < len(tail); j++ {
		if c := tail[j]; !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// IsSupervisorReviewBoundary reports whether a review is an explicit supervisor/owner review
// rather than an automatic (#40016 ReviewOpensRound), agent-registered, or handoff entry.
func IsSupervisorReviewBoundary(by, verdict, whyOwner, waitingOn, outwardPrev, note, recordedBy string, automatic, agentWait, handoff bool) bool {
	return ReviewOpensRound(verdict, by, note, outwardPrev, automatic) &&
		by == "" && !agentWait && !handoff && waitingOn != "todo_handoff" &&
		!strings.HasPrefix(recordedBy, "agent:") && !isLegacyScheduledCheckReview(verdict, whyOwner, note)
}

// PriorRoundBoundary returns the latest timestamp strictly before resumedAt among roundClosedAt and reviews.
func PriorRoundBoundary(resumedAt, roundClosedAt time.Time, reviewCount int, reviewAt func(int) time.Time) time.Time {
	var bound time.Time
	consider := func(at time.Time) {
		if !at.IsZero() && at.Before(resumedAt) && at.After(bound) {
			bound = at
		}
	}
	consider(roundClosedAt)
	for i := range reviewCount {
		consider(reviewAt(i))
	}
	return bound
}

// UnjudgedResumedLedger reports whether the turn ledger holds an unjudged or pending turn belonging
// to the resumed round or recorded after priorBoundary.
func UnjudgedResumedLedger(resumedAt, priorBoundary time.Time, known, turnDone, judged bool, turnWork, turnAt time.Time, judgeFailures int, hasDeferred bool) bool {
	if !known || !turnDone {
		return false
	}
	if !turnWork.Before(resumedAt) || !turnAt.Before(resumedAt) {
		return !judged || judgeFailures > 0 || hasDeferred
	}
	return (!judged || hasDeferred) && (priorBoundary.IsZero() || turnAt.After(priorBoundary))
}

func hasNonCompactionItemAtOrAfter(items []proto.Item, bound time.Time) bool {
	if bound.IsZero() {
		return false
	}
	for _, it := range items {
		if meta, _ := transcript.IsCompactionMetaItem(it); !meta && !it.TS.IsZero() && !it.TS.Before(bound) {
			return true
		}
	}
	return false
}

// ResumedTurnHasNoNewWork reports whether a stopped session's readable transcript positively proves
// no new work ran since resumedAt via a covering check or an exact ledger turn match (cleanly
// judged or recorded by the hub at/before an explicit supervisor review). A differing round start
// (roundStart.Counts) refuses; an equal round start alone never authorizes acceptance.
func ResumedTurnHasNoNewWork(
	resumedAt time.Time, reopenedAt *time.Time, priorBoundary time.Time, checkCovers bool, checkAt time.Time,
	writesNativeEnd, hasNativeEnd, closed bool, endKey string, endAt time.Time, awaitingAnswer, interrupted bool, items []proto.Item,
	ledgerMatchesSession, ledgerBefore, ledgerDone, ledgerHasDeferred bool, ledgerKey string, ledgerAt time.Time,
	ledgerJudgedClean bool, ledgerJudgedAt time.Time, ledgerSameUnnamed bool, roundStart RoundStart,
) bool {
	if resumedAt.IsZero() || len(items) == 0 || !closed || endKey == "" || awaitingAnswer || interrupted {
		return false
	}
	keyMatches := ledgerMatchesSession && !ledgerBefore && ledgerDone && (ledgerKey != "" && ledgerKey == endKey || ledgerSameUnnamed)
	matchedClean := keyMatches && ledgerJudgedClean && (reopenedAt == nil || !ledgerJudgedAt.Before(*reopenedAt))
	matchedBeforeReview := keyMatches && !ledgerHasDeferred && !priorBoundary.IsZero() && !ledgerAt.IsZero() && !ledgerAt.After(priorBoundary) && (reopenedAt == nil || !ledgerAt.Before(*reopenedAt))
	if writesNativeEnd && !hasNativeEnd && !matchedClean && !matchedBeforeReview || hasNativeEnd && transcript.HasOpenTurn(items) {
		return false
	}
	if checkCovers && !checkAt.IsZero() && (endAt.IsZero() || !endAt.After(checkAt)) && !hasNonCompactionItemAtOrAfter(items, checkAt.Add(time.Nanosecond)) {
		return true
	}
	if !endAt.IsZero() && !endAt.Before(resumedAt) || hasNonCompactionItemAtOrAfter(items, resumedAt) ||
		ledgerMatchesSession && !ledgerBefore && ledgerKey != "" && ledgerKey != endKey || roundStart.Counts() {
		return false
	}
	return matchedClean || matchedBeforeReview
}

// RecoveredPeersBlockClear reports whether any listed peer other than target prevents multi-agent
// accept recovery from clearing resumed_at on target's matched prior turn or covering check.
func RecoveredPeersBlockClear(
	agents []proto.Session, target proto.Session, resumedAt time.Time, checkCovers bool, checkAt time.Time, roundLink RoundLink,
	readPeer func(proto.Session) (items []proto.Item, read bool, endKey string, endAt time.Time, closed, awaitingAnswer, interrupted bool),
) bool {
	for _, peer := range agents {
		if peer.MachineID == target.MachineID && peer.SessionID == target.SessionID {
			continue
		}
		pItems, pRead, pKey, pAt, pClosed, pAwaiting, pInterrupted := readPeer(peer)
		if !pRead || pAwaiting || transcript.HasOpenTurn(pItems) {
			return true
		}
		if roundLink != nil {
			if _, rs := roundLink(peer, pKey); rs.Counts() {
				return true
			}
		}
		if len(pItems) == 0 {
			continue
		}
		if !pClosed || pInterrupted && pAt.IsZero() ||
			!pAt.IsZero() && !pAt.Before(resumedAt) && !(checkCovers && !pAt.After(checkAt)) ||
			hasNonCompactionItemAtOrAfter(pItems, resumedAt) && !(checkCovers && !hasNonCompactionItemAtOrAfter(pItems, checkAt.Add(time.Nanosecond))) {
			return true
		}
	}
	return false
}

// ReviewNoNewWork proves every active link of a resumed supervised task stopped with no new work
// since resumedAt, gates on roundRefuses (taskapp.ResumedRoundStop, reusing active transcript
// reads), and returns the write-boundary recheck closure.
func ReviewNoNewWork(
	ctx context.Context, resumedAt time.Time, reopenedAt *time.Time, roundClosedAt time.Time,
	reviewCount int, reviewInfo func(int) (at time.Time, supervisorBoundary, isRework bool),
	followedUpAt *time.Time, lastRev time.Time, extraSends []time.Time, checkCovers bool, checkAt time.Time,
	taskBlocked, known, ledgerBefore, ledgerDone, ledgerJudgedClean bool,
	ledgerMachine, ledgerSession, ledgerKey string, ledgerWork, ledgerAt, ledgerJudgedAt time.Time,
	ledgerFailures int, ledgerHasDeferred bool, activeCount int,
	link func(int) (machine, sid string, linkedAt time.Time),
	list func(context.Context, string) ([]proto.Session, map[string]bool, bool, error),
	lookup func(string, string) (proto.Session, bool, error),
	fresh func(string) bool, epoch func(string) (uint64, time.Time), queued func(string) int,
	blocked, recheckBlocked func(proto.Session) bool, settledIn func([]proto.Session, proto.Session) bool,
	readTurn func(proto.Session) (items []proto.Item, read bool, endKey string, endAt time.Time, closed, awaitingAnswer, interrupted, sameUnnamed bool),
	readFallback func(context.Context, string, string) ([]proto.Item, bool),
	roundRefuses func(read func(context.Context, string, string) ([]proto.Item, bool)) bool,
	roundLink RoundLink, recheckTask func() bool,
) (func() bool, bool) {
	if activeCount == 0 || resumedAt.IsZero() {
		return nil, true
	}
	var latestRework, anchorEndAt, anchorUpdatedAt time.Time
	priorBound := PriorRoundBoundary(resumedAt, roundClosedAt, reviewCount, func(i int) time.Time {
		at, supBound, isRework := reviewInfo(i)
		if isRework && !at.IsZero() && at.Before(resumedAt) && at.After(latestRework) {
			latestRework = at
		}
		if !supBound {
			return time.Time{}
		}
		return at
	})
	type deferredPeer struct {
		row      proto.Session
		inactive bool
		endAt    time.Time
	}
	var hasCleanDirect, hasAnchor bool
	var pendingPeers []deferredPeer
	cachedItems := map[[2]string][]proto.Item{}
	guardBlocked := taskBlocked || LastSendAfterReview(followedUpAt, lastRev, extraSends...).After(resumedAt) ||
		UnjudgedResumedLedger(resumedAt, priorBound, known, ledgerDone, ledgerJudgedClean, ledgerWork, ledgerAt, ledgerFailures, ledgerHasDeferred)
	check := taskapp.ReviewResumedNoNewWork(ctx, activeCount, resumedAt, guardBlocked, func() bool {
		if roundRefuses == nil {
			return false
		}
		return roundRefuses(func(rctx context.Context, m, sid string) ([]proto.Item, bool) {
			if items, ok := cachedItems[[2]string{m, sid}]; ok {
				return items, true
			}
			return readFallback(rctx, m, sid)
		})
	}, link, list, lookup, fresh, epoch, queued, blocked, recheckBlocked, settledIn, func(c proto.Session) bool {
		items, read, endKey, endAt, closed, awaiting, interrupted, sameUnnamed := readTurn(c)
		if !read {
			return false
		}
		cachedItems[[2]string{c.MachineID, c.SessionID}] = items
		for _, alias := range c.Aliases() {
			cachedItems[[2]string{c.MachineID, alias}] = items
		}
		if awaiting || transcript.HasOpenTurn(items) {
			return false
		}
		nativeKey, _ := transcript.LastTurnEnd(items)
		_, rs := roundLink(c, endKey)
		if rs.Counts() {
			return false
		}
		matchesSess := known && ledgerMachine == c.MachineID && proto.SessionNamesID(c, ledgerSession)
		if ResumedTurnHasNoNewWork(resumedAt, reopenedAt, priorBound, checkCovers, checkAt,
			taskapp.WritesNativeTurnEnd(c), nativeKey != "", closed, endKey, endAt, awaiting, interrupted, items,
			matchesSess, ledgerBefore, ledgerDone, ledgerHasDeferred, ledgerKey, ledgerAt, ledgerJudgedClean, ledgerJudgedAt, sameUnnamed, rs) {
			hasCleanDirect = true
			anchorAt := ledgerAt
			if ledgerJudgedClean && !ledgerJudgedAt.IsZero() {
				anchorAt = ledgerJudgedAt
			}
			if checkCovers || matchesSess && !ledgerBefore && ledgerDone && (ledgerKey != "" && ledgerKey == endKey || sameUnnamed) && (latestRework.IsZero() || !anchorAt.Before(latestRework)) {
				hasAnchor = true
				if endAt.After(anchorEndAt) {
					anchorEndAt = endAt
				}
				if c.UpdatedAt.After(anchorUpdatedAt) {
					anchorUpdatedAt = c.UpdatedAt
				}
			}
			return true
		}
		if activeCount <= 1 || matchesSess {
			return false
		}
		if len(items) == 0 {
			pendingPeers = append(pendingPeers, deferredPeer{row: c, inactive: true})
			return true
		}
		if hasNonCompactionItemAtOrAfter(items, resumedAt) && !(checkCovers && !hasNonCompactionItemAtOrAfter(items, checkAt.Add(time.Nanosecond))) ||
			!closed || endAt.IsZero() || !endAt.Before(resumedAt) {
			return false
		}
		pendingPeers = append(pendingPeers, deferredPeer{row: c, endAt: endAt})
		return true
	})
	if check == nil || len(pendingPeers) > 0 && !hasCleanDirect {
		return nil, true
	}
	for _, p := range pendingPeers {
		if !p.inactive && (!hasAnchor || anchorEndAt.IsZero() || p.endAt.After(anchorEndAt) || !p.row.UpdatedAt.IsZero() && !anchorUpdatedAt.IsZero() && p.row.UpdatedAt.After(anchorUpdatedAt)) {
			return nil, true
		}
	}
	current := func() bool { return recheckTask() && check() }
	if !current() {
		return nil, true
	}
	return current, false
}

// PickUnlistedResumed runs InspectUnlistedResumed with checkCovers=false and invokes the chosen
// callback (if any) to bind the background judgment function.
func PickUnlistedResumed(
	count int, stopped func() bool,
	inspect func(i int) (read, notFound, closed bool, endAt time.Time, awaitingAnswer, interrupted bool, items []proto.Item, match, turnDone, judged, blocked bool, judgeFn func()),
	chosen *func(context.Context),
) (bool, func(context.Context)) {
	refuse, pick := InspectUnlistedResumed(count, false, time.Time{}, false, stopped, inspect)
	if !refuse && pick != nil {
		pick()
	}
	return refuse, *chosen
}

// JudgeUnlisted records an unmatched closed turn when needed, resumes judgment, and clears an
// unconfirmed_start marker when clearUnconf is requested and judgment landed.
func JudgeUnlisted(match, clearUnconf bool, take, resume func(), judgedNow func() bool, clear func()) {
	if !match {
		take()
	}
	resume()
	if clearUnconf && judgedNow() {
		clear()
	}
}

// FinishStoppedResumed attempts one completion judgment for a post-resume done report when
// eligible (unless a persisted done check already covers resumedAt), then clears stale resumed_at
// if no judgment is settling, failed, or deferred and the work timestamp is still current.
func FinishStoppedResumed(resumedAt time.Time, progKind string, progAt time.Time, skipEmpty, checkCoversResumed bool, settling, stillSameResumed, canClear func() bool, autoFinish, clearResumed func()) {
	if !checkCoversResumed && progKind == "done" && !progAt.Before(resumedAt) && skipEmpty && !settling() {
		autoFinish()
		if !stillSameResumed() {
			return
		}
	}
	if !settling() && canClear() {
		clearResumed()
	}
}

// ApplyRecoveredTurnAction dispatches the DecideRecoveredTurn outcome to its host callbacks.
func ApplyRecoveredTurnAction(action int, markLooked, markRecovered, clearResumed, autoFinish, discardJudgment, resume func()) {
	switch action {
	case StoppedResumedWait:
		markLooked()
	case StoppedResumedKeepRecovered:
		markRecovered()
	case StoppedResumedClear:
		clearResumed()
		markRecovered()
	case StoppedResumedAutoFinish:
		markRecovered()
		autoFinish()
	case StoppedResumedRejudge:
		discardJudgment()
		markRecovered()
		resume()
	case StoppedResumedResume:
		markRecovered()
		resume()
	}
}

// HandleMatchedRecoveredTurn combines DecideRecoveredTurn and ApplyRecoveredTurnAction for a
// ledger-matched closed turn during resumed-round recovery.
func HandleMatchedRecoveredTurn(turnDone, turnInterrupted, deferred, hasJudgeFailures, hasJudged bool, judgedAt time.Time, judgedSkip string, runCurrent bool, turnAt time.Time, progKind string, progAt time.Time, skipEmpty bool, markLooked, markRecovered, clearResumed, autoFinish, discardJudgment, resume func()) {
	act := DecideRecoveredTurn(turnDone, turnInterrupted, deferred, hasJudgeFailures, hasJudged, judgedAt, judgedSkip, runCurrent, turnAt, progKind, progAt, skipEmpty)
	ApplyRecoveredTurnAction(act, markLooked, markRecovered, clearResumed, autoFinish, discardJudgment, resume)
}

// ResumeOrSupersede retires an unjudged ledger turn when a newer review or wait already superseded it;
// otherwise it resumes judgment for that turn.
func ResumeOrSupersede(predates bool, markSeen func() bool, markLooked, resume func()) {
	if predates {
		if markSeen() {
			markLooked()
		}
		return
	}
	resume()
}

// SameReviewTimes reports whether two supervision review histories have the same timestamps in order.
func SameReviewTimes[T any](a, b []T, at func(T) time.Time) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !at(a[i]).Equal(at(b[i])) {
			return false
		}
	}
	return true
}

// RecoveredSettleOutcome describes the result of settleTurn during resumed-round recovery, matching
// assistant.turnSettle order (refused=0, later=1, held=2, taken=3).
const (
	RecoveredSettleRefused = iota
	RecoveredSettleLater
	RecoveredSettleHeld
	RecoveredSettleTaken
)

// DispatchRecoveredTurn orchestrates the transcript-based recovery branches for an unjudged
// resumed round once all agents are settled and the target transcript has been read.
func DispatchRecoveredTurn(
	forAccept, closed, awaitingAnswer, interruptedItems, provenStopped, matchesLedger, ledgerInterrupted, needsNativeEmit, checkCovered bool,
	items []proto.Item,
	finishOpenAccept, markLooked, markRecovered, emitNative, settleInterrupted, decideMatched func(),
	settleTurn func() int,
	clearResumed, recordRetry, afterSettleTaken func(),
) {
	if forAccept && checkCovered && !awaitingAnswer && !transcript.HasOpenTurn(items) {
		clearResumed()
		markRecovered()
		return
	}
	if !closed || awaitingAnswer {
		if ShouldFinishOpenForAccept(forAccept, awaitingAnswer, items) {
			finishOpenAccept()
		} else {
			markLooked()
		}
		return
	}
	if interruptedItems {
		if matchesLedger && ledgerInterrupted {
			if needsNativeEmit {
				emitNative()
			}
			markRecovered()
			return
		}
		if !provenStopped {
			settleInterrupted()
			markRecovered()
			return
		}
		markLooked()
		return
	}
	if matchesLedger {
		if ledgerInterrupted && needsNativeEmit {
			emitNative()
		}
		decideMatched()
		return
	}
	switch settleTurn() {
	case RecoveredSettleRefused:
		// A stopped turn refused by settleTurn (already handled or not eligible) cannot advance further;
		// clear resumed_at so task_review(accepted) is not refused forever.
		clearResumed()
		markRecovered()
	case RecoveredSettleLater:
		recordRetry()
	case RecoveredSettleHeld:
		markLooked()
	default:
		markRecovered()
		afterSettleTaken()
	}
}

// InterruptedSinceResumed reports whether a turnInterrupted ledger entry blocks accept reconciliation
// (interrupted at or after resumedAt-1s with no later done report).
func InterruptedSinceResumed(known, interrupted bool, turnAt, resumedAt time.Time, progKind string, progAt time.Time) bool {
	return known && interrupted && !turnAt.Before(resumedAt.Add(-time.Second)) && !(progKind == "done" && progAt.After(turnAt))
}

// ReconcileStoppedResumed evaluates all stop/send/interrupt guards for task_review(accepted) and
// runs finish when no active unsuperseded agents remain or recover when stopped agents exist.
// Probe presence only after local interrupt, activity and send guards pass.
func ReconcileStoppedResumed(resumedAt time.Time, progKind string, progAt time.Time, known, turnDone, turnInterrupted bool, turnAt time.Time, heard, settling, timer, queued, startOnWay, checkCoversResumed bool, checkAt time.Time, followedUpAt *time.Time, lastRev time.Time, extraSends []time.Time, reachAgents func() (hasActive, reached, unlisted bool), finish, recover func()) {
	if InterruptedSinceResumed(known, turnInterrupted, turnAt, resumedAt, progKind, progAt) || settling || timer || queued || startOnWay {
		return
	}
	var turnEndedAt time.Time
	if known && turnDone {
		turnEndedAt = turnAt
	}
	if checkCoversResumed && checkAt.After(turnEndedAt) {
		turnEndedAt = checkAt
	}
	lastSend := LastSendAfterReview(followedUpAt, lastRev, extraSends...)
	if unresolvedSend(resumedAt, lastSend, turnEndedAt) {
		return
	}
	hasActive, reached, unlisted := reachAgents()
	if !reached || !CanReconcileStoppedResumed(&resumedAt, heard, progKind, progAt, lastSend, turnEndedAt, checkCoversResumed, unlisted) {
		return
	}
	if !hasActive {
		finish()
		return
	}
	recover()
}

// OpenRowCached reports whether a cached open-row observation is still fresh under the
// weak/strong TTL, and whether an expired cache entry should be pruned.
func OpenRowCached(ok, sameLook, weak bool, at, now time.Time, weakTTL, strongTTL time.Duration) (cached, expired bool) {
	if !ok || !sameLook {
		return false, false
	}
	ttl := strongTTL
	if weak {
		ttl = weakTTL
	}
	if at.IsZero() || now.Before(at.Add(ttl)) {
		return true, false
	}
	return false, true
}

// InspectUnlistedResumed inspects unlisted active agents on reachable nodes:
//   - An unreadable transcript does not block when a persisted check already covers the round
//     (checkCovers) or when the node explicitly answered not_found; for an uncovered round,
//     transient read failures (timeout/disconnect/other errors) return refuse=true for retry.
//   - Any readable transcript with an unanswered prompt, open turn, interrupted turn, or
//     failed/deferred/non-done ledger entry returns refuse=true (neither finish nor judge).
//   - Any readable transcript with a closed unjudged turn not covered by checkAt returns the
//     newest such agent's judge callback.
func InspectUnlistedResumed(
	count int,
	checkCovers bool,
	checkAt time.Time,
	workCurrent bool,
	stopped func() bool,
	inspect func(i int) (read, notFound, closed bool, endAt time.Time, awaitingAnswer, interrupted bool, items []proto.Item, matchesLedger, ledgerDone, ledgerJudged, ledgerBlocked bool, judge func()),
) (bool, func()) {
	var judgeFn func()
	var judgeEnd time.Time
	for i := 0; i < count; i++ {
		if stopped != nil && stopped() {
			return true, nil
		}
		read, notFound, closed, endAt, awaitingAnswer, interrupted, items, matchesLedger, ledgerDone, ledgerJudged, ledgerBlocked, fn := inspect(i)
		if stopped != nil && stopped() {
			return true, nil
		}
		if !read {
			if !checkCovers && !notFound {
				return true, nil
			}
			continue
		}
		if awaitingAnswer || transcript.HasOpenTurn(items) {
			return true, nil
		}
		if !closed {
			continue
		}
		if checkCovers && !endAt.After(checkAt) && workCurrent {
			continue
		}
		if interrupted {
			return true, nil
		}
		if matchesLedger {
			if !ledgerDone || ledgerBlocked {
				return true, nil
			}
			if ledgerJudged {
				continue
			}
		}
		if judgeFn == nil || endAt.After(judgeEnd) {
			judgeFn, judgeEnd = fn, endAt
		}
	}
	if stopped != nil && stopped() {
		return true, nil
	}
	return false, judgeFn
}

// ReconcileUnlistedResumed decides how task_review(accepted) reconciles a stopped resumed task
// whose active agents are all unlisted on reachable nodes.
func ReconcileUnlistedResumed(
	count int,
	checkCovers bool,
	checkAt time.Time,
	workCurrent bool,
	stopped func() bool,
	inspect func(i int) (read, notFound, closed bool, endAt time.Time, awaitingAnswer, interrupted bool, items []proto.Item, matchesLedger, ledgerDone, ledgerJudged, ledgerBlocked bool, judge func()),
	finish func(),
) {
	ReconcileResumedWithUnlisted(false, count, checkCovers, checkAt, workCurrent, stopped, inspect, nil, nil, finish)
}

// ReconcileResumedWithUnlisted coordinates accept-time reconciliation when one or more active
// unsuperseded agents are unlisted on reachable nodes:
//   - If any unlisted agent refuses (open/awaiting/interrupted/blocked or uncovered transient read error), stops immediately.
//   - If no listed agents exist, runs the unlisted judge callback or finish.
//   - If listed agents exist and an unlisted agent needs judgment, runs that judge callback only
//     after listedSettled confirms every listed agent is stopped, settled, and not open.
//   - If listed agents exist and every unlisted agent is cleared (covered/not_found, empty, covered, or
//     already judged), runs recoverListed so listed agents reconcile without waiting on checked
//     unlisted agents.
func ReconcileResumedWithUnlisted(
	hasListed bool,
	unlistedCount int,
	checkCovers bool,
	checkAt time.Time,
	workCurrent bool,
	stopped func() bool,
	inspect func(i int) (read, notFound, closed bool, endAt time.Time, awaitingAnswer, interrupted bool, items []proto.Item, matchesLedger, ledgerDone, ledgerJudged, ledgerBlocked bool, judge func()),
	listedSettled func() bool,
	recoverListed func(),
	finish func(),
) {
	refuse, judgeFn := InspectUnlistedResumed(unlistedCount, checkCovers, checkAt, workCurrent, stopped, inspect)
	if refuse || stopped != nil && stopped() {
		return
	}
	if !hasListed {
		if judgeFn != nil {
			judgeFn()
		} else if finish != nil {
			finish()
		}
		return
	}
	if judgeFn != nil {
		if listedSettled == nil || listedSettled() {
			judgeFn()
		}
		return
	}
	if recoverListed != nil {
		recoverListed()
	}
}

// UnlistedPeerSettled reports whether an unlisted active peer agent on a reachable node is safe
// to restore as settled during pending-turn judgment. An unreadable transcript or a readable
// non-open clean/empty transcript is settled; an open turn, unanswered prompt, or uncovered
// interrupted turn keeps settlement blocked.
func UnlistedPeerSettled(read, closed, awaitingAnswer, interrupted, checkCovers bool, endAt, checkAt time.Time, items []proto.Item) bool {
	if !read {
		return true
	}
	if awaitingAnswer || transcript.HasOpenTurn(items) {
		return false
	}
	return !(closed && interrupted && (!checkCovers || endAt.After(checkAt)))
}

// UnlistedRow constructs the synthetic archived read-capable session descriptor used when reading
// transcripts of active-but-unlisted sessions on a reachable node.
func UnlistedRow(machine, sid, agent string) proto.Session {
	return proto.Session{
		MachineID: machine, SessionID: sid, Agent: agent,
		Status: proto.StatusDone, Archived: true,
		Capabilities: &proto.SessionCapabilities{Read: true},
	}
}

// UnlistedIndices returns the indices in [0, activeCount) whose (machine, sid) pair is not present
// in listed (matching canonical session IDs and aliases via proto.SessionNamesID).
func UnlistedIndices(activeCount int, activeAt func(int) (string, string), listed []proto.Session) []int {
	out := make([]int, 0, activeCount)
	for i := range activeCount {
		m, sid := activeAt(i)
		if !slices.ContainsFunc(listed, func(c proto.Session) bool { return c.MachineID == m && proto.SessionNamesID(c, sid) }) {
			out = append(out, i)
		}
	}
	return out
}

// MarkAllGone clones gone and marks count additional (machine, sid) keys as excluded.
func MarkAllGone(gone map[[2]string]bool, count int, keyAt func(int) [2]string) map[[2]string]bool {
	out := maps.Clone(gone)
	if out == nil {
		out = map[[2]string]bool{}
	}
	for i := range count {
		out[keyAt(i)] = true
	}
	return out
}

// AllListedSessionsSettled reports whether every listed session passes fresh/settled checks and has
// no open turn or unanswered prompt in its readable transcript.
func AllListedSessionsSettled(sessions []proto.Session, rowSettled func(proto.Session) bool, readItems func(proto.Session) ([]proto.Item, bool), awaitingAnswer func([]proto.Item) bool) bool {
	for _, c := range sessions {
		if !rowSettled(c) {
			return false
		}
		if items, read := readItems(c); read && (awaitingAnswer(items) || transcript.HasOpenTurn(items)) {
			return false
		}
	}
	return true
}

// RestoreUnlistedPending appends verified unlisted active agents to cur when a task has an
// unjudged pending turnDone entry on the ledger: the ledger-turn agent itself requires fresh
// closed transcript proof matching the ledger turn, while unlisted peers on reachable nodes are
// restored when UnlistedPeerSettled holds.
func RestoreUnlistedPending(
	cur []proto.Session,
	activeCount int,
	activeAt func(int) (machine, sid, agent string, linkedAt time.Time, queued bool),
	ledgerMachine, ledgerSession string,
	ledgerAt, ledgerSeen time.Time,
	ledgerRev int64,
	checkCovers bool,
	checkAt time.Time,
	readItems func(machine, sid string) ([]proto.Item, bool),
	inspectLedger func(proto.Session, []proto.Item) bool,
	inspectPeer func(proto.Session, []proto.Item) (closed bool, endAt time.Time, awaitingAnswer, interrupted bool),
) []proto.Session {
	for _, i := range UnlistedIndices(activeCount, func(i int) (string, string) {
		m, sid, _, _, _ := activeAt(i)
		return m, sid
	}, cur) {
		m, sid, agent, linkedAt, queued := activeAt(i)
		if linkedAt.After(ledgerAt) || queued {
			continue
		}
		items, read := readItems(m, sid)
		if m == ledgerMachine && sid == ledgerSession {
			c := proto.Session{MachineID: m, SessionID: sid, Agent: agent, Rev: ledgerRev, UpdatedAt: ledgerSeen, Status: proto.StatusDone}
			if read && inspectLedger(c, items) {
				cur = append(cur, c)
			}
			continue
		}
		c := proto.Session{MachineID: m, SessionID: sid, Agent: agent, Status: proto.StatusDone}
		closed, endAt, awaiting, interrupted := false, time.Time{}, false, false
		if read {
			closed, endAt, awaiting, interrupted = inspectPeer(c, items)
		}
		if UnlistedPeerSettled(read, closed, awaiting, interrupted, checkCovers, endAt, checkAt, items) {
			cur = append(cur, c)
		}
	}
	return cur
}
