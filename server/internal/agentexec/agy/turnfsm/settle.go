package turnfsm

import "strings"

// SettleReason is the closed set of foreground-settle rejection codes. The
// values match the production selectForegroundCompletion / evaluateForegroundSettle
// reason strings in integrations/antigravity/src/turn-lifecycle.ts and
// src/turn-machine.ts so the Go decision and the TypeScript predicate speak the
// same vocabulary (the edge checker and TestSettleGate_MatchesProductionPredicate
// pin the correspondence).
type SettleReason struct{ v string }

// String returns the stable reason code.
func (r SettleReason) String() string { return r.v }

var (
	SettleAllowed           = SettleReason{v: ""}
	SettleUnsettledOrNoBase = SettleReason{v: "unsettled_or_no_base"}
	SettleNotDue            = SettleReason{v: "not_due"}
	SettleNoCompletedReply  = SettleReason{v: "no_completed_reply"}
	SettleForegroundWork    = SettleReason{v: "foreground_work_active"}
	SettleStepUnaligned     = SettleReason{v: "step_unaligned"}
	// SettleReplyUnaligned is the cycle-gate spelling of the same alignment
	// miss: evaluateForegroundSettle rejects with reply_unaligned
	// (turn-machine.ts), while the selector keeps step_unaligned.
	SettleReplyUnaligned   = SettleReason{v: "reply_unaligned"}
	SettleStreamMismatch   = SettleReason{v: "stream_mismatch"}
	SettleNoBGOrNativeIdle = SettleReason{v: "no_bg_or_native_idle"}
	SettleCancelled        = SettleReason{v: "cancelled"}
	SettleFailed           = SettleReason{v: "failed"}
	SettlePendingDetach    = SettleReason{v: "pending_detach"}
	SettleCompaction       = SettleReason{v: "compaction"}
	SettleAlreadySettled   = SettleReason{v: "already_settled"}
)

// SettleLatch is the normalized subset of the TypeScript SettleLatch /
// TurnActivity that carries the cross-cycle settle guard.
type SettleLatch struct {
	// hasSettledIndex is true while the sticky bgSettledIndex latch is present.
	hasSettledIndex bool
	// settledIndex is the latch step when hasSettledIndex.
	settledIndex int
	// hasLatestEnded is set when the latest prompt reply ended.
	hasLatestEnded bool
	latestEndedAt  int64
	// foregroundAt is the logical-clock anchor for the quiet/grace window.
	foregroundAt int64
	// streamingText is the current streamed foreground text.
	streamingText string
	cancelled     bool
	failed        bool
	pendingDetach bool
	compaction    bool
}

// NewSettleLatch builds the settle latch.
func NewSettleLatch(hasSettledIndex bool, settledIndex int, hasLatestEnded bool, latestEndedAt, foregroundAt int64, streamingText string, cancelled, failed, pendingDetach, compaction bool) SettleLatch {
	return SettleLatch{
		hasSettledIndex: hasSettledIndex, settledIndex: settledIndex,
		hasLatestEnded: hasLatestEnded, latestEndedAt: latestEndedAt,
		foregroundAt: foregroundAt, streamingText: streamingText,
		cancelled: cancelled, failed: failed, pendingDetach: pendingDetach, compaction: compaction,
	}
}

// HasSettledIndex reports the sticky latch presence.
func (l SettleLatch) HasSettledIndex() bool { return l.hasSettledIndex }

// SettledIndex is the latched step.
func (l SettleLatch) SettledIndex() int { return l.settledIndex }

// ForegroundAt is the quiet-window anchor.
func (l SettleLatch) ForegroundAt() int64 { return l.foregroundAt }

// StreamingText is the current stream text.
func (l SettleLatch) StreamingText() string { return l.streamingText }

// Cancelled reports the cancel guard.
func (l SettleLatch) Cancelled() bool { return l.cancelled }

// CanSettle mirrors canSettle in turn-lifecycle.ts:152 and canSettleCycle in
// turn-machine.ts:90. The sticky latch and every terminal/guard flag block.
func CanSettle(l SettleLatch) bool {
	return !l.hasSettledIndex && !l.failed && !l.cancelled && !l.pendingDetach && !l.compaction
}

// ForegroundWork is the normalized active-work evidence (thoughts + tools).
type ForegroundWork struct {
	activeThought    bool
	pendingThought   bool
	runningToolCalls int
}

// NewForegroundWork builds active-work evidence.
func NewForegroundWork(activeThought, pendingThought bool, runningToolCalls int) ForegroundWork {
	return ForegroundWork{activeThought: activeThought, pendingThought: pendingThought, runningToolCalls: runningToolCalls}
}

// Active reports whether foreground work is still running.
func (w ForegroundWork) Active() bool {
	return w.activeThought || w.pendingThought || w.runningToolCalls > 0
}

// SettleEvidence is the transcript/timing evidence for one settle decision.
// Times are logical milliseconds supplied by the caller; the kernel reads no
// clock.
type SettleEvidence struct {
	now        int64
	quietMs    int64
	graceMs    int64
	forceAfter int64 // zero means no hard force deadline

	work ForegroundWork

	// hasBase is false when turn.exportedBaseMax is undefined.
	hasBase bool
	// hasCompletedReply is the last relevant step being a completed reply.
	hasCompletedReply bool
	// lastCreatedMs is the parsed created_at of the last relevant step.
	lastCreatedMs int64
	// stepAligned is the alignedStep result (step > baseMax, branch and
	// explicit input count match). Computed by AlignedStep or supplied.
	stepAligned bool
	// streamMatchesReply is the stream/reply agreement.
	streamMatchesReply bool
	// freshBackgroundTask is a background task started within the window.
	freshBackgroundTask bool
	// nativeIdle is the native prompt reporting idle for the candidate step.
	nativeIdle bool
}

// NewSettleEvidence builds the settle evidence.
func NewSettleEvidence(now, quietMs, graceMs, forceAfter int64, work ForegroundWork, hasBase, hasCompletedReply bool, lastCreatedMs int64, stepAligned, streamMatchesReply, freshBackgroundTask, nativeIdle bool) SettleEvidence {
	return SettleEvidence{
		now: now, quietMs: quietMs, graceMs: graceMs, forceAfter: forceAfter, work: work,
		hasBase: hasBase, hasCompletedReply: hasCompletedReply, lastCreatedMs: lastCreatedMs,
		stepAligned: stepAligned, streamMatchesReply: streamMatchesReply,
		freshBackgroundTask: freshBackgroundTask, nativeIdle: nativeIdle,
	}
}

// SettleDecision is the strongly typed gate result.
type SettleDecision struct {
	allowed bool
	reason  SettleReason
}

// Allowed reports whether the settle may proceed.
func (d SettleDecision) Allowed() bool { return d.allowed }

// Reason is the rejection code (SettleAllowed on success).
func (d SettleDecision) Reason() SettleReason { return d.reason }

// AlignedStep mirrors alignedStep (turn-lifecycle.ts:172): the candidate step
// must be an integer strictly past the cursor floor and the export must share
// the branch and explicit-input count.
func AlignedStep(lastStepIndex int, lastIsInteger bool, baseMax, inputCount, exportedInputs int, branch, exportedBranch string) bool {
	return lastIsInteger && lastStepIndex > baseMax && exportedBranch == branch && exportedInputs == inputCount
}

// SelectCompletion mirrors selectForegroundCompletion's decision order and
// reject codes (turn-lifecycle.ts:184-249). It is a pure decision: the caller
// supplies the transcript view and clock.
func SelectCompletion(l SettleLatch, e SettleEvidence) SettleDecision {
	// Hard selection gate: no base cursor or an un-settleable turn is the
	// exact #35511 stale-marker rejection (unsettled_or_no_base).
	if !e.hasBase || !CanSettle(l) {
		return SettleDecision{reason: SettleUnsettledOrNoBase}
	}

	silence := e.now - l.foregroundAt
	latestEnded := l.hasLatestEnded
	// Match turn-lifecycle.ts:201, which trims before testing the stream: a
	// whitespace-only stream is not a fast-path stream.
	stream := strings.TrimSpace(l.streamingText)
	fastDue := stream != "" && silence >= e.graceMs
	quietDue := e.forceAfter != 0 || (e.quietMs > 0 && silence >= e.quietMs)
	if !latestEnded && !fastDue && !quietDue {
		return SettleDecision{reason: SettleNotDue}
	}

	if !e.hasCompletedReply {
		return SettleDecision{reason: SettleNoCompletedReply}
	}

	if e.work.Active() && !(e.forceAfter != 0 && e.lastCreatedMs > e.forceAfter) {
		return SettleDecision{reason: SettleForegroundWork}
	}

	if !e.stepAligned {
		return SettleDecision{reason: SettleStepUnaligned}
	}

	// The quiet / latest-ended paths already waited long enough; the grace
	// fast path additionally needs stream agreement and a live background
	// task or native idle.
	if !quietDue && !latestEnded {
		if !e.streamMatchesReply {
			return SettleDecision{reason: SettleStreamMismatch}
		}
		if !e.freshBackgroundTask && !e.nativeIdle {
			return SettleDecision{reason: SettleNoBGOrNativeIdle}
		}
	}

	return SettleDecision{allowed: true}
}

// EvaluateCycle mirrors evaluateForegroundSettle (turn-machine.ts:231) for the
// cycle-level gate, including the finer guard reasons. It is the predicate
// used by the property harness; SelectCompletion is the selection authority.
func EvaluateCycle(l SettleLatch, e SettleEvidence) SettleDecision {
	if l.cancelled {
		return SettleDecision{reason: SettleCancelled}
	}
	if l.failed {
		return SettleDecision{reason: SettleFailed}
	}
	if l.pendingDetach {
		return SettleDecision{reason: SettlePendingDetach}
	}
	if l.compaction {
		return SettleDecision{reason: SettleCompaction}
	}
	if l.hasSettledIndex {
		return SettleDecision{reason: SettleAlreadySettled}
	}

	silence := e.now - l.foregroundAt
	quietDue := e.quietMs > 0 && silence >= e.quietMs
	// Match turn-machine.ts:242: the grace predicate trims the stream before
	// testing it, so whitespace-only text does not open the fast path.
	graceDue := e.graceMs > 0 && silence >= e.graceMs && strings.TrimSpace(l.streamingText) != ""
	latestEnded := l.hasLatestEnded
	forced := e.forceAfter != 0
	if !latestEnded && !quietDue && !graceDue && !forced {
		return SettleDecision{reason: SettleNotDue}
	}
	if e.work.Active() {
		return SettleDecision{reason: SettleForegroundWork}
	}
	if !e.hasCompletedReply {
		return SettleDecision{reason: SettleNoCompletedReply}
	}
	if !e.stepAligned {
		// The cycle gate speaks the turn-machine.ts reply_alignment code; the
		// selector above keeps step_unaligned for the transcript-step cursor.
		return SettleDecision{reason: SettleReplyUnaligned}
	}
	if !quietDue && !latestEnded && !forced {
		if !e.streamMatchesReply {
			return SettleDecision{reason: SettleStreamMismatch}
		}
		if !e.freshBackgroundTask && !e.nativeIdle {
			return SettleDecision{reason: SettleNoBGOrNativeIdle}
		}
	}
	return SettleDecision{allowed: true}
}
