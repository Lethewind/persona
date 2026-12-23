package rolepipeline

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/livesnapshot"
	"github.com/nwverse/persona/server/internal/assistant/usagelimit"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// TaskFacts is the task-side half of the unified pipeline projection: what the to-do's lifecycle and wait state say
// right now. The manager fills it from the Todo and the pipeline rules fuse it with the stored document and the live
// bound stage session.
type taskFacts struct {
	Done        bool
	Cancelled   bool
	StartFailed bool
	Waiting     bool
	TakenOver   bool
	// DecisionOpen says a real user decision card/ask is open for the task. It shares the source of the task's
	// "Needs you" state: an open ask or a supervisor review in needs_user on an open task.
	DecisionOpen bool
	// Reworking says the task's supervision ledger is in its rework state.
	Reworking bool
	// SessionActive says a session bound to the pipeline's current stage is actively working now.
	SessionActive bool
}

type TaskFacts = taskFacts

// ObservesLive reports whether a live session can refine the pipeline's effective state: only an active stage that
// is not waiting on a handoff claim has a bound worker whose turn can stop without a receipt.
func ObservesLive(p *assistantwire.RolePipeline) bool {
	return p != nil && p.Delivery == nil &&
		(p.State == assistantwire.RolePipelineRunning || p.State == assistantwire.RolePipelineStateRework)
}

// ObserveSessions classifies the bound current-stage session(s) against the pipeline's active state. It returns the
// empty effective state when the session is working/waiting normally or when its state does not tell (unknown or no
// bound session), leaving the stored running/rework state untouched. It never treats silence or a normal stop as a
// passed stage: a session that ended without an error and without delivering a receipt is receipt_missing.
func ObserveSessions(p *assistantwire.RolePipeline, sessions []proto.Session, now time.Time) assistantwire.RolePipelineEffectiveState {
	if p == nil || !ObservesLive(p) || p.Current < 0 || p.Current >= len(p.Stages) {
		return ""
	}
	matched := matchedStageSessions(p, sessions)
	if len(matched) == 0 {
		return ""
	}
	var limited, interrupted, active, stopped bool
	for _, c := range matched {
		switch {
		case usagelimit.Waiting(c, now):
			limited = true
		case c.TurnError != "":
			interrupted = true
		case sessionActive(c):
			active = true
		case c.State == proto.StateUnread || c.State == proto.StateIdle || c.State == proto.StateOffline:
			stopped = true
		}
	}
	switch {
	case limited:
		return assistantwire.RolePipelineEffectiveStateUsageLimit
	case interrupted:
		return assistantwire.RolePipelineEffectiveStateInterrupted
	case active:
		return ""
	case stopped:
		return assistantwire.RolePipelineEffectiveStateReceiptMissing
	default:
		return ""
	}
}

func matchedStageSessions(p *assistantwire.RolePipeline, sessions []proto.Session) []proto.Session {
	if p == nil || p.Current < 0 || p.Current >= len(p.Stages) {
		return nil
	}
	refs := map[[2]string]bool{}
	st := p.Stages[p.Current]
	for _, seat := range st.VerifySeats {
		if seat.SessionID != "" {
			refs[[2]string{string(seat.MachineID), string(seat.SessionID)}] = true
		}
	}
	if ss, ok := StageSessionFor(p, p.Current); ok && ss.SessionID != "" {
		refs[[2]string{string(ss.MachineID), string(ss.SessionID)}] = true
	}
	matched := make([]proto.Session, 0, len(sessions))
	for _, c := range sessions {
		if len(refs) == 0 || refs[[2]string{c.MachineID, c.SessionID}] {
			matched = append(matched, c)
		}
	}
	return matched
}

// HasActiveSession reports whether any session bound to the current stage is actively working now, even when the
// stored document is in needs_user and ObserveSessions therefore does not classify it.
func HasActiveSession(p *assistantwire.RolePipeline, sessions []proto.Session, now time.Time) bool {
	for _, c := range matchedStageSessions(p, sessions) {
		if sessionActive(c) && !usagelimit.Waiting(c, now) && c.TurnError == "" {
			return true
		}
	}
	return false
}

func sessionActive(c proto.Session) bool {
	return c.State == proto.StateWorking || c.State == proto.StateNeedsYou || c.PendingInteractions > 0 || livesnapshot.AgentWaits(c)
}

// EffectiveState fuses the stored pipeline state with task facts and an observed bound-session state. A completed
// pipeline stays completed; a task's acceptance, cancellation, closure or takeover of an active pipeline reads as
// closed; an external wait (including a parked task) reads as task_waiting without closing the pipeline, so the stages
// and receipts remain recoverable when the wait ends; a failed start or abnormal bound-session stop keeps its own
// honest state. Closing never marks an unreceived stage done.
func EffectiveState(p *assistantwire.RolePipeline, facts TaskFacts, observed assistantwire.RolePipelineEffectiveState) assistantwire.RolePipelineEffectiveState {
	if p == nil {
		return ""
	}
	if p.State == assistantwire.RolePipelineCompleted {
		if FinalPassed(p) {
			return assistantwire.RolePipelineEffectiveStateCompleted
		}
		// Older builds could store completed without a genuine final passing receipt. Keep the honest closed
		// projection instead of painting an unpassed pipeline green.
		return assistantwire.RolePipelineEffectiveStateClosed
	}
	if p.State == assistantwire.RolePipelineCancelled {
		if p.ClosedReason != "" {
			return assistantwire.RolePipelineEffectiveStateClosed
		}
		return assistantwire.RolePipelineEffectiveStateCancelled
	}
	switch {
	case facts.StartFailed:
		return assistantwire.RolePipelineEffectiveStateFailed
	case facts.Done || facts.Cancelled || facts.TakenOver:
		return assistantwire.RolePipelineEffectiveStateClosed
	case facts.Waiting:
		return assistantwire.RolePipelineEffectiveStateTaskWaiting
	case p.State == assistantwire.RolePipelineNeedsUser:
		if facts.DecisionOpen {
			return assistantwire.RolePipelineEffectiveStateNeedsUser
		}
		if facts.SessionActive {
			if facts.Reworking {
				return assistantwire.RolePipelineEffectiveStateRework
			}
			return assistantwire.RolePipelineEffectiveStateRunning
		}
		return assistantwire.RolePipelineEffectiveStateBlocked
	case ObservesLive(p) && observed != "":
		if observed == assistantwire.RolePipelineEffectiveStateNeedsUser && !facts.DecisionOpen {
			return assistantwire.RolePipelineEffectiveStateBlocked
		}
		return observed
	default:
		state := assistantwire.RolePipelineEffectiveState(p.State)
		if state == assistantwire.RolePipelineEffectiveStateNeedsUser && !facts.DecisionOpen {
			return assistantwire.RolePipelineEffectiveStateBlocked
		}
		return state
	}
}

// BaseEffectiveState is EffectiveState with no task facts or live session observation, used by SummaryOf; the manager
// overlays task facts and bound-session observations through EffectiveState in its hydration pass.
func BaseEffectiveState(p *assistantwire.RolePipeline) assistantwire.RolePipelineEffectiveState {
	return EffectiveState(p, TaskFacts{}, "")
}

// OpenDecision reports whether an undecided owner action still awaits the user. Dismissed or deferred rounds
// and ordinary user_check verification prompts are excluded so needs_user matches the authoritative Needs-you surface.
func OpenDecision(done, hidden, supNeedsUser, supUserCheck bool, ask *assistantwire.TodoDecisionAsk) bool {
	if done || hidden {
		return false
	}
	if supNeedsUser {
		return true
	}
	if ask == nil {
		return false
	}
	if supUserCheck {
		return ask.Outcome == "decide" || ask.Outcome == "cannot"
	}
	return true
}

// SummaryWithFacts projects the stored pipeline document together with task facts and live bound sessions.
func SummaryWithFacts(p *assistantwire.RolePipeline, agents []proto.Session, now time.Time, facts TaskFacts) *assistantwire.RolePipelineSummary {
	sum := SummaryOf(p)
	if sum == nil {
		return nil
	}
	facts.SessionActive = HasActiveSession(p, agents, now)
	sum.EffectiveState = EffectiveState(p, facts, ObserveSessions(p, agents, now))
	NormalizeSummarySeats(sum)
	return sum
}

// CloneSummary returns an independent copy of a projected pipeline summary so row and task views can reconcile
// against their own placements without aliasing.
func CloneSummary(sum *assistantwire.RolePipelineSummary) *assistantwire.RolePipelineSummary {
	if sum == nil {
		return nil
	}
	out := *sum
	if sum.LastSwap != nil {
		swap := *sum.LastSwap
		out.LastSwap = &swap
	}
	if len(sum.Stages) > 0 {
		out.Stages = make([]assistantwire.RolePipelineSummaryStage, len(sum.Stages))
		for i, st := range sum.Stages {
			out.Stages[i] = st
			if len(st.VerifySeats) > 0 {
				out.Stages[i].VerifySeats = slices.Clone(st.VerifySeats)
			}
		}
	}
	return &out
}

// ReconciledSummary returns a copy of sum reconciled against view and wait without mutating sum.
func ReconciledSummary(sum *assistantwire.RolePipelineSummary, view assistantwire.TodoSummary, wait *assistantwire.TodoWait) *assistantwire.RolePipelineSummary {
	out := CloneSummary(sum)
	ReconcileProjectedSummary(out, view, wait)
	return out
}

// ReconcileProjectedSummary aligns a hydrated pipeline summary with the task's final To-dos view and wait projection
// so PR gates, prerequisite blockers, or view-level waiting states do not stay masked as needs_user or blocked.
func ReconcileProjectedSummary(sum *assistantwire.RolePipelineSummary, view assistantwire.TodoSummary, wait *assistantwire.TodoWait) {
	if sum == nil {
		return
	}
	switch sum.EffectiveState {
	case assistantwire.RolePipelineEffectiveStateCompleted,
		assistantwire.RolePipelineEffectiveStateClosed,
		assistantwire.RolePipelineEffectiveStateCancelled,
		assistantwire.RolePipelineEffectiveStateFailed,
		assistantwire.RolePipelineEffectiveStateUsageLimit:
		return
	}
	if view.Reason == assistantwire.TodoReasonUsageLimit {
		return
	}
	if view.Section == assistantwire.TodoListSectionWaiting || (wait != nil && view.Section != assistantwire.TodoListSectionNeedsYou) {
		sum.EffectiveState = assistantwire.RolePipelineEffectiveStateTaskWaiting
		NormalizeSummarySeats(sum)
	}
}

// CloseForTask settles an active pipeline out of its active states for reason, preserving every attempt and accepted
// receipt as recorded. A completed or already cancelled pipeline is unchanged.
func CloseForTask(p *assistantwire.RolePipeline, reason string, now time.Time) bool {
	if p == nil || p.State == assistantwire.RolePipelineCompleted || p.State == assistantwire.RolePipelineCancelled {
		return false
	}
	p.PersonalTurn = nil
	p.State = assistantwire.RolePipelineCancelled
	p.ClosedReason = reason
	p.ClosedAt = now
	p.UpdatedAt = now
	return true
}

// TaskReviewSync reports what task_review did to the pipeline.
type taskReviewSync struct {
	Changed  bool
	Dispatch bool
	// Rerouted is true when a rework was routed through the pipeline's writable producing stage; the caller must not
	// also send the rework text to the reviewing session (which may be read-only).
	Rerouted bool
	// ReadOnlyBlocked is true when a read-only review/verify stage received a rework but no earlier writable
	// producing stage exists; the caller must refuse instead of sending the rework to the read-only session.
	ReadOnlyBlocked bool
	// BudgetExhausted is true when the pipeline's MaxReworkRounds no longer allows another rework; the caller must
	// refuse with an explicit error instead of sending the work to a read-only or depleted stage.
	BudgetExhausted bool
}

type TaskReviewSync = taskReviewSync

const (
	// TaskReviewParked is task_review(verdict="parked"): parking is a temporary external wait on the task, never a
	// pipeline closure, so the pipeline document and its stages remain recoverable.
	TaskReviewParked = "parked"
	// TaskReviewClosed is an owner/API closure of the task; TaskReviewTakenOver is a new agent taking it over.
	TaskReviewClosed    = "closed"
	TaskReviewTakenOver = "taken_over"
)

// attemptPassed reports whether a is a genuine accepted done receipt for stage index in round. A verdict stage must
// have passed; a changes verdict or a blocked receipt is never a pass.
func attemptPassed(p *assistantwire.RolePipeline, index int, a assistantwire.RolePipelineAttempt, currentOnly bool) bool {
	if !attemptPassedReceipt(p, index, a) {
		return false
	}
	if currentOnly && !(a.Round == p.ReworkRounds+1 || a.Round == 0 && p.ReworkRounds == 0) {
		return false
	}
	return true
}

func attemptPassedReceipt(p *assistantwire.RolePipeline, index int, a assistantwire.RolePipelineAttempt) bool {
	if p == nil || a.StageIndex != index || a.Kind != assistantwire.RoleReceiptDone || !a.Accepted {
		return false
	}
	if index >= 0 && index < len(p.Stages) {
		st := p.Stages[index]
		if st.Contract.Verdict || st.Kind == assistantwire.RoleStageReview || st.Kind == assistantwire.RoleStageVerify {
			if a.Verdict != assistantwire.RoleVerdictPass {
				return false
			}
		}
	}
	return true
}

// parallelStagePassed reports whether every parallel verification seat genuinely passed the current produced head,
// with an accepted pass receipt in the current round for each seat.
func parallelStagePassed(p *assistantwire.RolePipeline, index int) bool {
	want, ok := parallelLockedHead(p, index)
	if !ok || want != LastProducedHead(p) {
		return false
	}
	return parallelSeatsPassed(p, index, want, p.ReworkRounds+1, true)
}

// parallelStageEverPassed reports whether the historical parallel group genuinely passed the head it locked, in one
// common round. A later rework of another stage must not erase a group that really passed, and a group reset by its
// own rework is no longer passed.
func parallelStageEverPassed(p *assistantwire.RolePipeline, index int) bool {
	want, ok := parallelLockedHead(p, index)
	if !ok {
		return false
	}
	return parallelSeatsPassed(p, index, want, 0, false)
}

func parallelLockedHead(p *assistantwire.RolePipeline, index int) (string, bool) {
	if p == nil || index < 0 || index >= len(p.Stages) {
		return "", false
	}
	seats := p.Stages[index].VerifySeats
	if len(seats) == 0 {
		return "", false
	}
	want := seats[0].Head
	if want == "" {
		return "", false
	}
	for _, seat := range seats {
		if seat.State != assistantwire.RolePipelineSeatStatePassed || seat.Head != want {
			return "", false
		}
	}
	return want, true
}

func parallelSeatsPassed(p *assistantwire.RolePipeline, index int, head string, round int, currentOnly bool) bool {
	if p == nil || index < 0 || index >= len(p.Stages) || head == "" {
		return false
	}
	seats := p.Stages[index].VerifySeats
	if len(seats) == 0 {
		return false
	}
	// Group by receipt round: every seat must have an accepted pass receipt for the same locked head in one common
	// round. A pass from one seat in round 1 and another in round 2 is never a group pass.
	byRound := map[int]map[string]bool{}
	for _, a := range p.Attempts {
		if a.Head != head || a.Verdict != assistantwire.RoleVerdictPass || !attemptPassedReceipt(p, index, a) {
			continue
		}
		if currentOnly && !(a.Round == round || a.Round == 0 && p.ReworkRounds == 0) {
			continue
		}
		roles := byRound[a.Round]
		if roles == nil {
			roles = map[string]bool{}
			byRound[a.Round] = roles
		}
		roles[strings.ToLower(string(a.Role))] = true
	}
	for _, roles := range byRound {
		complete := true
		for _, seat := range seats {
			if !roles[strings.ToLower(string(seat.Role))] {
				complete = false
				break
			}
		}
		if complete {
			return true
		}
	}
	return false
}

// stageAccepted reports whether stage index has a genuine passing done receipt in the current round. A blocked
// receipt, a changes verdict, an earlier round's pass or a parallel group whose seats did not all pass never makes
// the current stage done.
func stageAccepted(p *assistantwire.RolePipeline, index int) bool {
	if p == nil || index < 0 || index >= len(p.Stages) {
		return false
	}
	if len(p.Stages[index].VerifySeats) > 0 {
		return parallelStagePassed(p, index)
	}
	for i := len(p.Attempts) - 1; i >= 0; i-- {
		a := p.Attempts[i]
		if a.StageIndex == index && attemptPassed(p, index, a, true) {
			return true
		}
	}
	return false
}

// stageEverAccepted reports whether stage index genuinely passed in some round; an earlier completed stage stays
// done while a later stage is reworked, but a changes/blocked receipt or a partially passed parallel group never did.
func stageEverAccepted(p *assistantwire.RolePipeline, index int) bool {
	if p == nil || index < 0 || index >= len(p.Stages) {
		return false
	}
	if len(p.Stages[index].VerifySeats) > 0 {
		return parallelStageEverPassed(p, index)
	}
	for i := len(p.Attempts) - 1; i >= 0; i-- {
		a := p.Attempts[i]
		if a.StageIndex == index && attemptPassed(p, index, a, false) {
			return true
		}
	}
	return false
}

// ReadOnlyStageActive reports whether the pipeline's current stage is read-only and cannot receive a normal rework.
func ReadOnlyStageActive(p *assistantwire.RolePipeline) bool {
	return activeReadOnlyStage(p)
}

// activeReworkTarget is the writable producing stage an active review/verify stage returns to when task_review
// reworks it. It returns false for a writable stage (whose normal rework goes through the task's working agent) or
// when no earlier writable stage exists.
func activeReadOnlyStage(p *assistantwire.RolePipeline) bool {
	if p == nil || p.Current < 0 || p.Current >= len(p.Stages) {
		return false
	}
	st := p.Stages[p.Current]
	return st.Kind == assistantwire.RoleStageReview || st.Kind == assistantwire.RoleStageVerify || st.Contract.Verdict
}

func activeReworkTarget(p *assistantwire.RolePipeline) (int, bool) {
	if !activeReadOnlyStage(p) {
		return -1, false
	}
	for i := p.Current - 1; i >= 0; i-- {
		earlier := p.Stages[i]
		if !earlier.ReadOnly && !earlier.Contract.Verdict {
			return i, true
		}
	}
	return -1, false
}

func reopenTaskRework(p *assistantwire.RolePipeline, target int, note string, checks []assistantwire.ReviewCheck, requestKey string, now time.Time) {
	from := p.Current
	p.ReworkRounds++
	fullNote := strings.TrimSpace(note)
	var findings []string
	if fullNote != "" {
		findings = append(findings, fullNote)
	}
	for _, finding := range collectManualReworkFindings(p, from, "") {
		if !slices.Contains(findings, finding) {
			findings = append(findings, finding)
		}
	}
	for _, c := range checks {
		if c.Met {
			continue
		}
		line := strings.TrimSpace(c.Criterion)
		if ev := strings.TrimSpace(c.Evidence); ev != "" {
			if line != "" {
				line += ": "
			}
			line += ev
		}
		if line != "" && !slices.Contains(findings, line) {
			findings = append(findings, line)
		}
	}
	evidence := make([]assistantwire.ReviewCheck, len(checks))
	copy(evidence, checks)
	p.Reworks = append(p.Reworks, assistantwire.RolePipelineRework{FromStage: from, ToStage: target, Round: p.ReworkRounds,
		Findings: findings, Checks: evidence, Head: LastProducedHead(p), ArtifactRef: lastAcceptedArtifact(p), Summary: fullNote, RequestKey: requestKey, At: now})
	// A new round invalidates the prior parallel verification group; its old sessions are released by the manager.
	if from >= 0 && from < len(p.Stages) && len(p.Stages[from].ParallelRoles) > 0 {
		p.Stages[from].VerifySeats = InitialSeats(p.Stages[from].ParallelRoles)
	}
	p.Current, p.State = target, assistantwire.RolePipelineStateRework
	p.PersonalTurn = nil
	p.UpdatedAt = now
}

func lastAcceptedArtifact(p *assistantwire.RolePipeline) string {
	if p == nil {
		return ""
	}
	for i := len(p.Attempts) - 1; i >= 0; i-- {
		a := p.Attempts[i]
		if a.Accepted && a.ArtifactRef != "" {
			return a.ArtifactRef
		}
	}
	return ""
}
