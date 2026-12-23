package rolepipeline

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/answerlang"
	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Clone copies a pipeline document through its JSON form, so concurrent readers and writers never share slices.
func Clone(p *assistantwire.RolePipeline) *assistantwire.RolePipeline {
	if p == nil {
		return nil
	}
	b, _ := json.Marshal(p)
	var out assistantwire.RolePipeline
	if json.Unmarshal(b, &out) != nil {
		return nil
	}
	return &out
}

// SummaryOf projects the durable document into the compact form a to-do carries.
func SummaryOf(p *assistantwire.RolePipeline) *assistantwire.RolePipelineSummary {
	if p == nil {
		return nil
	}
	// A sent-back stage and its finding are an active rework signal, not history: once the rework passes and the
	// pipeline waits in pending review, the compact rail must show every stage done and no failing review.
	reworkActive := p.State == assistantwire.RolePipelineStateRework || p.State == assistantwire.RolePipelineStateNeedsUser
	sentBack := map[int]bool{}
	var reworkFinding string
	if reworkActive {
		if n := len(p.Reworks); n > 0 {
			last := p.Reworks[n-1]
			sentBack[last.FromStage] = true
			if len(last.Findings) > 0 {
				reworkFinding = last.Findings[0]
			}
		}
	}
	live := p.State == assistantwire.RolePipelineRunning || p.State == assistantwire.RolePipelineStateRework || p.State == assistantwire.RolePipelineReady
	showCurrent := live || p.State == assistantwire.RolePipelineNeedsUser
	stages := make([]assistantwire.RolePipelineSummaryStage, len(p.Stages))
	for i, st := range p.Stages {
		done := false
		switch {
		case i < p.Current:
			done = stageEverAccepted(p, i)
		case i == p.Current:
			done = stageAccepted(p, i)
		}
		seats := make([]assistantwire.RolePipelineSummarySeat, 0, len(st.VerifySeats))
		for _, seat := range st.VerifySeats {
			state := seat.State
			if state == "" || !state.Valid() {
				state = assistantwire.RolePipelineSeatStatePending
			}
			// Only an active parallel verification group can own running seats; a closed, paused, ready or superseded
			// group must never keep showing a seat as running.
			if state == assistantwire.RolePipelineSeatStateRunning && !ParallelStageActive(p, i) {
				state = assistantwire.RolePipelineSeatStatePending
			}
			seats = append(seats, assistantwire.RolePipelineSummarySeat{Role: seat.Role, State: state})
		}
		runtime := st.Runtime
		if st.PersonalAgent != nil {
			runtime = "personal_agent"
		}
		stages[i] = assistantwire.RolePipelineSummaryStage{ID: st.ID, Kind: st.Kind, Role: st.Role, Runtime: runtime,
			Done: done, Current: showCurrent && i == p.Current, SentBack: sentBack[i], VerifySeats: seats}
	}
	lastHead := ""
	for i := len(p.StageHeads) - 1; i >= 0; i-- {
		if p.StageHeads[i] != "" {
			lastHead = p.StageHeads[i]
			break
		}
	}
	lastArtifact := ""
	for i := len(p.Attempts) - 1; i >= 0; i-- {
		a := &p.Attempts[i]
		if lastHead == "" {
			lastHead = a.Head
		}
		if lastArtifact == "" {
			lastArtifact = a.ArtifactRef
		}
	}
	lastFinding := reworkFinding
	if n := len(p.Attempts); n > 0 && p.State == assistantwire.RolePipelineNeedsUser {
		if last := p.Attempts[n-1]; last.Kind == assistantwire.RoleReceiptBlocked && last.StageIndex == p.Current && last.Summary != "" {
			lastFinding = textfmt.ClipRunes(textfmt.OneLine(last.Summary), 200)
		}
	}
	var lastSwap *assistantwire.RolePipelineSummarySwap
	if len(p.HotSwaps) > 0 {
		h := p.HotSwaps[len(p.HotSwaps)-1]
		lastSwap = &assistantwire.RolePipelineSummarySwap{FromRole: h.FromRole, ToRole: h.ToRole}
	}
	sum := &assistantwire.RolePipelineSummary{State: p.State, EffectiveState: BaseEffectiveState(p), Revision: int(p.Revision), Current: p.Current, Total: len(p.Stages),
		ReworkRounds: p.ReworkRounds, MaxReworkRounds: p.MaxReworkRounds, Stages: stages,
		LastHead: lastHead, LastArtifact: lastArtifact, LastFinding: lastFinding, LastSwap: lastSwap,
		UpdatedAt: p.UpdatedAt}
	NormalizeSummarySeats(sum)
	return sum
}

// NormalizeSummarySeats clears residual running seat states on a projected summary unless the effective pipeline is
// actively running a parallel group at the current stage, and removes current/sent-back stage markers for effective
// states that neither run, need attention nor stopped with a bound session. Older managers may send raw markers.
func NormalizeSummarySeats(sum *assistantwire.RolePipelineSummary) {
	if sum == nil {
		return
	}
	switch sum.EffectiveState {
	case assistantwire.RolePipelineEffectiveStateReady, assistantwire.RolePipelineEffectiveStateRunning,
		assistantwire.RolePipelineEffectiveStateRework, assistantwire.RolePipelineEffectiveStateNeedsUser,
		assistantwire.RolePipelineEffectiveStateBlocked, assistantwire.RolePipelineEffectiveStateReceiptMissing,
		assistantwire.RolePipelineEffectiveStateInterrupted, assistantwire.RolePipelineEffectiveStateUsageLimit,
		assistantwire.RolePipelineEffectiveStateFailed:
	default:
		for i := range sum.Stages {
			sum.Stages[i].Current = false
			sum.Stages[i].SentBack = false
		}
	}
	active := sum.EffectiveState == assistantwire.RolePipelineEffectiveStateRunning ||
		sum.EffectiveState == assistantwire.RolePipelineEffectiveStateRework
	for i := range sum.Stages {
		live := active && i == sum.Current && len(sum.Stages[i].VerifySeats) > 1
		for j := range sum.Stages[i].VerifySeats {
			if sum.Stages[i].VerifySeats[j].State == assistantwire.RolePipelineSeatStateRunning && !live {
				sum.Stages[i].VerifySeats[j].State = assistantwire.RolePipelineSeatStatePending
			}
		}
	}
}

// FinalPassed reports whether the pipeline's final stage has a genuine passing receipt in the current round. A request
// for changes also has an accepted receipt, and an operator acceptance of a needs_user/blocked pipeline closes it
// unpassed: neither makes FinalPassed true. Closing a pipeline whose final stage already passed keeps that fact.
func FinalPassed(p *assistantwire.RolePipeline) bool {
	if p == nil || len(p.Stages) == 0 {
		return false
	}
	last := len(p.Stages) - 1
	if p.Current != last {
		return false
	}
	return stageAccepted(p, last)
}

// HasVerdictStage reports a pipeline whose own review/verify stage owns acceptance.
func HasVerdictStage(p *assistantwire.RolePipeline) bool {
	if p == nil || p.State == assistantwire.RolePipelineCancelled {
		return false
	}
	for _, st := range p.Stages {
		if st.Contract.Verdict || st.Kind == assistantwire.RoleStageReview || st.Kind == assistantwire.RoleStageVerify {
			return true
		}
	}
	return false
}

// StageBoundToAgent says the current stage's prompt was delivered as the first prompt of this exact session.
func StageBoundToAgent(p *assistantwire.RolePipeline, machine assistantwire.RolePipelineMachineID, session assistantwire.RolePipelineSessionID) bool {
	if p == nil || p.Current < 0 || p.Current >= len(p.Stages) {
		return false
	}
	ss, ok := StageSessionFor(p, p.Current)
	if !ok || ss.MachineID != machine || ss.SessionID != session {
		return false
	}
	if n := len(p.Reworks); n > 0 && ss.At.Before(p.Reworks[n-1].At) {
		return false
	}
	for i := len(p.HotSwaps) - 1; i >= 0; i-- {
		swap := p.HotSwaps[i]
		if swap.StageIndex == p.Current {
			return swap.HandoffSent || ss.At.After(swap.At)
		}
	}
	return true
}

// NeedsHandoff keeps verdicts independent of the session producing the work.
func NeedsHandoff(p *assistantwire.RolePipeline, prev assistantwire.RolePipelineStageSession, launch StageLaunch) bool {
	stage := p.Stages[p.Current]
	return StageNeedsNewAgent(prev, launch) || (p.Current > 0 && stage.Contract.Verdict && prev.StageIndex != p.Current)
}

// StageSessionFor returns the Agent metadata a stage started on.
func StageSessionFor(p *assistantwire.RolePipeline, index int) (assistantwire.RolePipelineStageSession, bool) {
	for i := len(p.StageSessions) - 1; i >= 0; i-- {
		if p.StageSessions[i].StageIndex == index {
			return p.StageSessions[i], true
		}
	}
	return assistantwire.RolePipelineStageSession{}, false
}

// IsReleasedReadonlyStageCandidate reports whether a released link belongs to a read-only
// pipeline stage that no longer owns the active turn and should not wake on owner-answer resume.
func IsReleasedReadonlyStageCandidate(p *assistantwire.RolePipeline, machine, session string) bool {
	if p == nil {
		return false
	}
	for i := len(p.StageSessions) - 1; i >= 0; i-- {
		ss := p.StageSessions[i]
		if string(ss.MachineID) != machine || string(ss.SessionID) != session {
			continue
		}
		ro := ss.ReadOnly || (ss.StageIndex >= 0 && ss.StageIndex < len(p.Stages) && p.Stages[ss.StageIndex].ReadOnly)
		if !ro {
			return false
		}
		return p.State == assistantwire.RolePipelineNeedsUser || p.State == assistantwire.RolePipelinePendingReview || p.State == assistantwire.RolePipelineCompleted || ss.StageIndex != p.Current
	}
	return false
}

// LiveStageSession is the newest recorded stage session for the Agent currently linked to the to-do, or a synthetic
// one from the link itself when that session predates stage-session recording.
func LiveStageSession(p *assistantwire.RolePipeline, machine assistantwire.RolePipelineMachineID, session assistantwire.RolePipelineSessionID, agent, cwd string) assistantwire.RolePipelineStageSession {
	if p != nil {
		for i := len(p.StageSessions) - 1; i >= 0; i-- {
			ss := p.StageSessions[i]
			if ss.MachineID == machine && ss.SessionID == session {
				if cwd != "" && ss.Cwd != cwd {
					ss.Cwd, ss.Worktree = cwd, false
				}
				return ss
			}
		}
	}
	return assistantwire.RolePipelineStageSession{MachineID: machine, SessionID: session, Agent: agent, Cwd: cwd}
}

// WriterFor returns only the latest writer of this checkout. An older assignment
// cannot authorize work on a replacement machine or in a different directory.
func WriterFor(p *assistantwire.RolePipeline, ref assistantwire.RolePipelineStageSession) (assistantwire.RolePipelineStageSession, bool) {
	for i := len(p.StageSessions) - 1; i >= 0; i-- {
		ss := p.StageSessions[i]
		if !ss.ReadOnly && ss.SessionID != "" {
			return ss, ss.MachineID == ref.MachineID && ss.Cwd != "" && ss.Cwd == ref.Cwd
		}
	}
	return assistantwire.RolePipelineStageSession{}, false
}

// PriorStageSession follows delivery order. Returning to an earlier stage
// must not rewind the workspace to a checkout superseded by a newer writer.
func PriorStageSession(p *assistantwire.RolePipeline) (assistantwire.RolePipelineStageSession, bool) {
	if p != nil {
		for i := len(p.StageSessions) - 1; i >= 0; i-- {
			ss := p.StageSessions[i]
			if ss.SessionID != "" {
				return ss, true
			}
		}
	}
	return assistantwire.RolePipelineStageSession{}, false
}

// HandoffEvidence is the compact handoff for a role switch: the stage's last accepted result, and the findings
// still open from a rework.
func HandoffEvidence(p *assistantwire.RolePipeline, idx int) (string, []string) {
	var summary string
	for i := len(p.Attempts) - 1; i >= 0; i-- {
		a := p.Attempts[i]
		if a.StageIndex == idx && a.Accepted {
			summary = a.Summary
			break
		}
	}
	var findings []string
	if len(p.Reworks) > 0 {
		findings = p.Reworks[len(p.Reworks)-1].Findings
	}
	return summary, findings
}

// StageLaunch is the concrete launch a stage's @role resolves to: the live model role's real launcher, runtime,
// channel, model and effort, under the stage's read-only and worktree ceilings.
type stageLaunch struct {
	Launcher, Runtime, Channel, Model, Effort, Speed string
	Orchestrator                                     proto.OrchestratorConfig
	ReadOnly, Worktree                               bool
}

// StageLaunch is the concrete launch shape (an alias keeps the package's exported-record count at zero).
type StageLaunch = stageLaunch

// StageNeedsNewAgent compares the resolved launch with the session that ran the previous stage. A read-only review
// keeps the writable worktree it must inspect; a writable stage needs an isolated worktree when the previous session
// only read. Another launcher, runtime, model, effort or channel is always incompatible.
func StageNeedsNewAgent(prev assistantwire.RolePipelineStageSession, launch StageLaunch) bool {
	if prev.SessionID == "" {
		return false
	}
	if launch.Runtime != "" && prev.Agent != "" && !strings.EqualFold(launch.Runtime, prev.Agent) {
		return true
	}
	if launch.Launcher != "" && prev.Launcher != "" && launch.Launcher != prev.Launcher {
		return true
	}
	for _, pair := range [][2]string{{launch.Model, prev.Model}, {launch.Effort, prev.Effort}, {launch.Channel, prev.Channel}} {
		if pair[0] != "" && pair[1] != "" && pair[0] != pair[1] {
			return true
		}
	}
	if launch.ReadOnly != prev.ReadOnly {
		return true
	}
	return launch.Worktree && !prev.Worktree
}

// StartRequest turns a planned task's spec into the pipeline creation request. False keeps the ordinary
// single-agent start (no spec, or enabled false).
func StartRequest(spec *assistantwire.RolePipelinePlanSpec, roles []assistantwire.CollaborationRole, readonly bool) (assistantwire.RolePipelineStartRequest, bool) {
	if spec == nil || !spec.Enabled {
		return assistantwire.RolePipelineStartRequest{}, false
	}
	stages := spec.Stages
	if len(stages) == 0 {
		stages = DefaultStages(roles)
	}
	// A read-only task cannot acquire write access when its first worker hands off.
	if readonly {
		stages = slices.Clone(stages)
		for i := range stages {
			stages[i].ReadOnly = true
		}
	}
	return assistantwire.RolePipelineStartRequest{Stages: stages, MaxReworkRounds: spec.MaxReworkRounds}, true
}

// BlocksReview reports whether a running pipeline has not passed its final contract yet, and why. An agent that
// stops in the middle of a stage is not a finished task, and must not wake the supervisor for task_review.
func BlocksReview(p *assistantwire.RolePipeline) (bool, string) {
	if p == nil || FinalPassed(p) {
		return false, ""
	}
	if p.State != assistantwire.RolePipelineRunning && p.State != assistantwire.RolePipelineStateRework && p.State != assistantwire.RolePipelineReady {
		return false, ""
	}
	stage := "the current stage"
	if p.Current >= 0 && p.Current < len(p.Stages) {
		stage = fmt.Sprintf("stage %d (%s)", p.Current+1, p.Stages[p.Current].Role)
	}
	return true, "Collaboration pipeline: " + stage + " has not passed its contract yet; it is not ready for task_review."
}

// BindStageSession records the Agent a stage was started on. A second bind for the same stage/session is a no-op.
// It reports whether the document changed.
func BindStageSession(p *assistantwire.RolePipeline, session assistantwire.RolePipelineStageSession, now time.Time) bool {
	if p == nil || session.SessionID == "" || session.StageIndex < 0 || session.StageIndex >= len(p.Stages) {
		return false
	}
	if session.StageIndex == p.Current && StageBoundToAgent(p, session.MachineID, session.SessionID) {
		return false
	}
	session.Model, session.At = cmpOr(session.Model, p.Stages[session.StageIndex].Model), now
	p.StageSessions = append(p.StageSessions, session)
	return true
}

// SyncTaskReview makes task_review authoritative over a pipeline: an acceptance settles a pending result or closes an
// active pipeline honestly, a cancellation cancels it, a parking/external wait or task closure/takeover settles an
// active pipeline out of its active states, and a supervisor rework reopens the previous producing stage with that
// note. An active review/verify stage is rerouted to its earlier writable producing stage instead of sending the
// rework to the read-only reviewer. It reports whether the document changed and whether the reopened stage should be
// dispatched.
func SyncTaskReview(p *assistantwire.RolePipeline, verdict, note string, now time.Time) (changed, dispatch bool) {
	res := SyncTaskReviewDetailed(p, verdict, note, now)
	return res.Changed, res.Dispatch
}

// SyncTaskReviewDetailed is SyncTaskReview with the flags the manager needs to avoid also sending a rework to the
// read-only reviewing session.
func SyncTaskReviewDetailed(p *assistantwire.RolePipeline, verdict, note string, now time.Time) TaskReviewSync {
	return SyncTaskReviewWithChecks(p, verdict, note, nil, now)
}

// SyncTaskReviewWithChecks applies task_review's verdict while preserving the full structured review checks and
// handoff evidence on a rework. It is pure: on a refusal (read-only stage without a writable producer, exhausted
// rework budget or a pending handoff) the document is unchanged and the caller must refuse before recording a ledger.
func SyncTaskReviewWithChecks(p *assistantwire.RolePipeline, verdict, note string, checks []assistantwire.ReviewCheck, now time.Time) TaskReviewSync {
	return SyncTaskReviewWithRequest(p, verdict, note, checks, "", now)
}

// SyncTaskReviewWithRequest is SyncTaskReviewWithChecks with an idempotency key for the caller's operation. When the
// latest recorded rework already carries the same key, the request is treated as applied without adding a round.
func SyncTaskReviewWithRequest(p *assistantwire.RolePipeline, verdict, note string, checks []assistantwire.ReviewCheck, requestKey string, now time.Time) TaskReviewSync {
	if p == nil || p.State == assistantwire.RolePipelineCancelled {
		return TaskReviewSync{}
	}
	if verdict == "rework" && requestKey != "" {
		for i := len(p.Reworks) - 1; i >= 0; i-- {
			if p.Reworks[i].RequestKey == requestKey {
				return TaskReviewSync{Rerouted: true, Dispatch: p.State == assistantwire.RolePipelineStateRework && p.Delivery == nil}
			}
		}
	}
	switch verdict {
	case "accepted":
		if p.State == assistantwire.RolePipelinePendingReview && FinalPassed(p) {
			p.PersonalTurn = nil
			p.State = assistantwire.RolePipelineCompleted
			p.UpdatedAt = now
			return TaskReviewSync{Changed: true}
		}
		if p.State == assistantwire.RolePipelinePendingReview || p.State == assistantwire.RolePipelineNeedsUser {
			// Accepted without a genuine final pass: close honestly rather than inventing Completed/FinalPassed.
			CloseForTask(p, assistantwire.RolePipelineClosedTaskAccepted, now)
			return TaskReviewSync{Changed: true}
		}
		if CloseForTask(p, assistantwire.RolePipelineClosedTaskAccepted, now) {
			return TaskReviewSync{Changed: true}
		}
		return TaskReviewSync{}
	case "cancelled":
		p.PersonalTurn = nil
		p.State = assistantwire.RolePipelineCancelled
		p.ClosedReason, p.ClosedAt = assistantwire.RolePipelineClosedTaskCancelled, now
		p.UpdatedAt = now
		return TaskReviewSync{Changed: true}
	case TaskReviewParked:
		// Parking is a temporary task-side external wait; preserve the pipeline document, stages and receipts.
		return TaskReviewSync{}
	case TaskReviewClosed:
		if CloseForTask(p, assistantwire.RolePipelineClosedTaskClosed, now) {
			return TaskReviewSync{Changed: true}
		}
		return TaskReviewSync{}
	case TaskReviewTakenOver:
		if CloseForTask(p, assistantwire.RolePipelineClosedTaskTakenOver, now) {
			return TaskReviewSync{Changed: true}
		}
		return TaskReviewSync{}
	case "rework":
		if p.Delivery != nil {
			return TaskReviewSync{}
		}
		switch p.State {
		case assistantwire.RolePipelinePendingReview, assistantwire.RolePipelineNeedsUser, assistantwire.RolePipelineCompleted:
			from := p.Current
			target := PreviousProducingStage(p, from)
			if target < 0 || target >= len(p.Stages) || p.Stages[target].ReadOnly || p.Stages[target].Contract.Verdict {
				return TaskReviewSync{ReadOnlyBlocked: true}
			}
			if p.ReworkRounds >= p.MaxReworkRounds {
				return TaskReviewSync{BudgetExhausted: true}
			}
			reopenTaskRework(p, target, note, checks, requestKey, now)
			return TaskReviewSync{Changed: true, Dispatch: true, Rerouted: true}
		case assistantwire.RolePipelineRunning, assistantwire.RolePipelineStateRework:
			target, ok := activeReworkTarget(p)
			if !ok {
				if activeReadOnlyStage(p) {
					return TaskReviewSync{ReadOnlyBlocked: true}
				}
				return TaskReviewSync{}
			}
			if p.ReworkRounds >= p.MaxReworkRounds {
				return TaskReviewSync{BudgetExhausted: true}
			}
			reopenTaskRework(p, target, note, checks, requestKey, now)
			return TaskReviewSync{Changed: true, Dispatch: true, Rerouted: true}
		default:
			return TaskReviewSync{}
		}
	default:
		return TaskReviewSync{}
	}
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// StageMessage renders the compact handoff an advancing stage receives on an existing or newly started Agent.
func StageMessage(p *assistantwire.RolePipeline, stageIndex int, locale, title, notes string) string {
	language := answerlang.Of(locale)
	stage := p.Stages[stageIndex]
	var rework *assistantwire.RolePipelineRework
	if len(p.Reworks) > 0 && p.Reworks[len(p.Reworks)-1].Round == p.ReworkRounds && p.ReworkRounds > 0 {
		rework = &p.Reworks[len(p.Reworks)-1]
	}
	prompt := prompts.RoleStagePrompt{
		Language: language, Index: stageIndex + 1, Total: len(p.Stages), Role: string(stage.Role), Kind: string(stage.Kind),
		Prompt: stage.Prompt, Commit: stage.Contract.Commit, Artifact: stage.Contract.Artifact, Verdict: stage.Contract.Verdict,
	}
	if rework != nil {
		prompt.Rework, prompt.Round, prompt.Findings, prompt.Head = true, rework.Round, formatReworkFindings(rework.Findings), rework.Head
	}
	prompt.Title, prompt.Notes = title, clipStageNotes(notes)
	prompt.ReadOnly = stage.ReadOnly
	if stage.PersonalAgent != nil && p.PersonalTurn != nil {
		prompt.Turn = string(p.PersonalTurn.ID)
	}
	if prompt.Verdict || prompt.Turn != "" {
		prompt.Head = LastProducedHead(p)
	}
	if n := len(p.Attempts); n > 0 {
		last := p.Attempts[n-1]
		if last.Accepted {
			prompt.Previous = clipWithMarker(last.Summary, 2000, "\n...[truncated; inspect artifact_ref or git log]")
			prompt.Reference = textfmt.ClipRunes(last.ArtifactRef, 500)
		}
	}
	rendered := prompts.RenderRoleStage(prompt)
	if n := len(p.HotSwaps); n > 0 {
		swap := p.HotSwaps[n-1]
		if !swap.HandoffSent && swap.StageIndex == stageIndex && swap.ToRole == stage.Role {
			summary, findings := HandoffEvidence(p, stageIndex)
			return prompts.RenderRoleHotSwap(prompts.RoleHotSwapPrompt{Language: language, Index: stageIndex + 1, Total: len(p.Stages), FromRole: string(swap.FromRole), ToRole: string(swap.ToRole), Summary: summary, Findings: strings.Join(findings, "; "), Reason: swap.Reason, Prompt: rendered})
		}
	}
	return rendered
}

const (
	stageNotesMaxRunes       = 12000
	stageNotesHeadRunes      = 7500
	stageNotesTailRunes      = 4000
	manualReworkNoteMaxRunes = 2000
	reworkFallbackSummaryMax = 1000
)

func clipWithMarker(s string, maxRunes int, marker string) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + marker
}

func clipStageNotes(notes string) string {
	r := []rune(notes)
	if len(r) <= stageNotesMaxRunes {
		return notes
	}
	head := strings.TrimSpace(string(r[:stageNotesHeadRunes]))
	tail := strings.TrimSpace(string(r[len(r)-stageNotesTailRunes:]))
	omitted := len(r) - stageNotesHeadRunes - stageNotesTailRunes
	return fmt.Sprintf("%s\n\n...[notes truncated (%d runes omitted); call todo_get for the full task description before changing code]...\n\n%s", head, omitted, tail)
}

func collectManualReworkFindings(p *assistantwire.RolePipeline, fromStage int, note string) []string {
	var findings []string
	seen := make(map[string]struct{})
	add := func(s string) {
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			return
		}
		if _, exists := seen[trimmed]; exists {
			return
		}
		seen[trimmed] = struct{}{}
		findings = append(findings, trimmed)
	}
	if trimmed := strings.TrimSpace(note); trimmed != "" {
		add(clipWithMarker(trimmed, manualReworkNoteMaxRunes, " ...[note truncated]"))
	}
	if p == nil {
		return findings
	}
	if fromStage >= 0 && fromStage < len(p.Stages) && len(p.Stages[fromStage].VerifySeats) > 0 {
		if merged, _ := MergeVerifyRework(p.Stages[fromStage].VerifySeats); len(merged) > 0 {
			for _, f := range merged {
				add(f)
			}
			return findings
		}
	}
	round := -1
	var roundAttempts []assistantwire.RolePipelineAttempt
	for i := len(p.Attempts) - 1; i >= 0; i-- {
		att := p.Attempts[i]
		if att.StageIndex != fromStage {
			continue
		}
		if round < 0 {
			round = att.Round
		} else if att.Round != round {
			break
		}
		roundAttempts = append(roundAttempts, att)
	}
	slices.Reverse(roundAttempts)
	hasNonPass := false
	for _, att := range roundAttempts {
		if att.Verdict != assistantwire.RoleVerdictPass {
			hasNonPass = true
			break
		}
	}
	for _, att := range roundAttempts {
		for _, f := range att.Findings {
			add(f)
		}
		if len(att.Findings) == 0 && att.Summary != "" && (!hasNonPass || att.Verdict != assistantwire.RoleVerdictPass) {
			add(clipWithMarker(att.Summary, reworkFallbackSummaryMax, " ...[summary truncated]"))
		}
	}
	return findings
}

func formatReworkFindings(findings []string) string {
	var clean []string
	for _, f := range findings {
		if t := strings.TrimSpace(f); t != "" {
			clean = append(clean, t)
		}
	}
	switch len(clean) {
	case 0:
		return ""
	case 1:
		return clean[0]
	default:
		var b strings.Builder
		for i, f := range clean {
			if i > 0 {
				b.WriteByte('\n')
			}
			fmt.Fprintf(&b, "%d. %s", i+1, f)
		}
		return b.String()
	}
}

// VerifySeatMessage renders one parallel verification seat's English single-source prompt, naming its @role and the
// exact locked commit SHA.
func VerifySeatMessage(p *assistantwire.RolePipeline, stageIndex int, kind string, role assistantwire.CollaborationRoleSlug, head, locale string) string {
	return prompts.RenderRoleVerifySeat(prompts.RoleVerifySeatPrompt{Language: answerlang.Of(locale), Index: stageIndex + 1, Total: len(p.Stages),
		Role: string(role), Kind: kind, Head: head, Prompt: p.Stages[stageIndex].Prompt})
}

// ReportOutcome says what a report receipt did, so reportToSupervisor does not mistake an intermediate stage's
// receipt for the whole task finishing.
type reportOutcome struct {
	Note           string
	Handled        bool
	Refused        bool
	FollowUpFailed bool
	WaitReview     bool
	NeedsUser      bool
	Intermediate   bool
}

// ReportOutcome is the receipt outcome shape (an alias keeps the package's exported-record count at zero).
type ReportOutcome = reportOutcome

// OutcomeFor turns an applied receipt's decision into the outcome report_to_supervisor returns. A parallel seat's
// partial receipt is intermediate, never a task completion.
func OutcomeFor(decision assistantwire.RolePipelineDecision, seatRole assistantwire.CollaborationRoleSlug) ReportOutcome {
	out := ReportOutcome{Handled: true}
	switch {
	case decision.WaitReview:
		out.WaitReview = true
		out.Note = "Collaboration pipeline: the final stage passed. The task is now in pending review; the supervisor reviews it with task_review."
	case decision.State == assistantwire.RolePipelineNeedsUser:
		out.NeedsUser = true
		out.Note = "Collaboration pipeline: it now needs the user (" + decision.Reason + ")."
	case decision.Waiting:
		out.Intermediate = true
		out.Note = fmt.Sprintf("Collaboration pipeline: verification seat %s's receipt was recorded; waiting for the other seats.", seatRole)
	case decision.Rework:
		out.Intermediate = true
		out.Note = fmt.Sprintf("Collaboration pipeline: rework round %d sent back to stage %d with the review's findings.", decision.ReworkRound, decision.NextStage+1)
	case decision.Accepted:
		out.Intermediate = true
		out.Note = fmt.Sprintf("Collaboration pipeline: stage accepted; stage %d is next.", decision.NextStage+1)
	default:
		out.Note = "Collaboration pipeline: recorded."
	}
	return out
}

// MergeLaunch folds the live /model-roles tier a stage's role resolved to into its launch, under the stage's
// read-only and worktree ceilings.
func MergeLaunch(stage assistantwire.RolePipelineStage, tier assistantwire.ModelTier) StageLaunch {
	out := StageLaunch{Launcher: stage.Launcher, Runtime: stage.Runtime, Model: stage.Model, ReadOnly: stage.ReadOnly, Worktree: stage.Worktree}
	out.Launcher, out.Runtime = cmpOr(tier.Launcher, out.Launcher), cmpOr(tier.Runtime, out.Runtime)
	out.Channel, out.Model = cmpOr(tier.Channel, out.Channel), cmpOr(tier.Model, out.Model)
	out.Effort, out.Speed = cmpOr(tier.Effort, out.Effort), tier.Speed
	out.Orchestrator = tier.Orchestrator
	out.ReadOnly = out.ReadOnly || tier.Readonly
	if out.ReadOnly || stage.Kind == assistantwire.RoleStageReview || stage.Kind == assistantwire.RoleStageVerify {
		out.Worktree = false
	}
	return out
}

// Reporter verifies a worker before its stage receipt is applied. Legacy documents
// without session bindings still rely on task membership at the reporting tool.
func Reporter(p *assistantwire.RolePipeline, machine, session string) (assistantwire.CollaborationRoleSlug, error) {
	if p.Delivery != nil {
		return "", ErrConflict
	}
	mid, sid := assistantwire.RolePipelineMachineID(machine), assistantwire.RolePipelineSessionID(session)
	if stage := &p.Stages[p.Current]; len(stage.ParallelRoles) > 0 {
		role, ok := SeatForSession(stage, mid, sid)
		if !ok {
			return "", fmt.Errorf("collaboration pipeline: only a verification seat's session may report during a parallel verification stage")
		}
		return role, nil
	}
	if len(p.StageSessions) > 0 && !StageBoundToAgent(p, mid, sid) {
		return "", fmt.Errorf("only the current stage worker may report")
	}
	return "", nil
}

// Independent seats may commit concurrently within one review round. A
// single-worker verdict is valid only for the assignment just checked.
func ReportRevision(p *assistantwire.RolePipeline, in assistantwire.RolePipelineReceipt) int64 {
	if in.SeatRole != "" {
		return 0
	}
	return p.Revision
}

// WriterMode excludes inferred launcher defaults and read-only sessions
// whose native mode can still be bypassPermissions.
func WriterMode(r assistantwire.ResolvedLaunchWire) string {
	mode := r.EffectiveLegacyMode()
	if _, ok := dispatchcap.PermissionModeRank(mode); !ok || mode == proto.ModePlan || !dispatchcap.Covers(r.Capability, dispatchcap.ModeRequiredCeiling(mode)) {
		return ""
	}
	return mode
}

// HandoffDraft follows a confirmed choice or the writer of the current checkout.
// A review shares the directory, never the writer's authority.
func HandoffDraft(p *assistantwire.RolePipeline, stage assistantwire.RolePipelineStage, prev assistantwire.RolePipelineStageSession, confirmed, planCap string, lookup func(machine, session string) (assistantwire.ResolvedLaunchWire, bool), observedMode ...func(machine, session string) string) (assistantwire.LaunchDraftInput, assistantwire.RolePipelineStageSession, bool) {
	launchFor := func(ss assistantwire.RolePipelineStageSession) assistantwire.ResolvedLaunchWire {
		r, ok := lookup(string(ss.MachineID), string(ss.SessionID))
		if !ok || r.Todo != string(p.TodoID) || string(r.Machine) != string(ss.MachineID) || ss.Cwd == "" || r.Workdir != ss.Cwd {
			return assistantwire.ResolvedLaunchWire{}
		}
		return r
	}
	d := WorkerDraft(p, stage, string(prev.MachineID), prev.Cwd)
	prior := launchFor(prev)
	if prior.Runtime != "" {
		prev.ReadOnly = prev.ReadOnly || prior.Capability == "readonly"
		prev.Launcher, prev.Model, prev.Channel, prev.Effort = prior.LegacyLauncher, prior.EffectiveModel(), prior.Channel, prior.Effort
	}
	if stage.ReadOnly {
		return d, prev, true
	}
	mode := confirmed
	if mode == "" {
		if !prev.ReadOnly {
			mode = WriterMode(prior)
		} else if ss, ok := WriterFor(p, prev); ok {
			writerLaunch := launchFor(ss)
			mode = WriterMode(writerLaunch)
			// Only inherit full/bypassPermissions on rework when provenance proves the
			// prior writer actually ran with bypass (explicit/configured mode, even on a
			// reused workspace, or live session observation when capability was launcher_default).
			if mode == "" {
				if r, ok := lookup(string(ss.MachineID), string(ss.SessionID)); ok &&
					!ss.ReadOnly && r.Todo == string(p.TodoID) && string(r.Machine) == string(ss.MachineID) &&
					r.Capability == "full" {
					liveBypass := len(observedMode) > 0 && observedMode[0] != nil && observedMode[0](string(ss.MachineID), string(ss.SessionID)) == proto.ModeBypass
					if r.EffectiveLegacyMode() == proto.ModeBypass || liveBypass {
						mode, planCap = proto.ModeBypass, "full"
					}
				}
			}
		}
	}
	if mode != "" {
		if planCap == "" {
			planCap = dispatchcap.ModeRequiredCeiling(mode)
		}
		d.Capability, d.LegacyPermissionMode = planCap, mode
		if stage.Worktree && (confirmed != "" || !prev.ReadOnly && prev.At.IsZero() && len(p.StageSessions) > 0) {
			prev.Worktree = true
		}
	}
	if mode == proto.ModePlan {
		return d, prev, !prev.ReadOnly && prior.Capability == planCap && prior.EffectiveLegacyMode() == mode
	}
	return d, prev, mode == "" || WriterMode(prior) == mode
}

// WorkerDraft carries only explicit swap dimensions. Ordinary starts use the live role.
func WorkerDraft(p *assistantwire.RolePipeline, stage assistantwire.RolePipelineStage, machine, cwd string) assistantwire.LaunchDraftInput {
	d := assistantwire.LaunchDraftInput{Machine: machine, Workdir: cwd, Preset: string(stage.Role), Todo: string(p.TodoID), ReadonlyWork: stage.ReadOnly}
	// An unconfirmed writer without a prior task grant stays workspace-bound.
	d.Capability = "workspace"
	if stage.ReadOnly {
		d.Capability, d.LegacyPermissionMode = "readonly", "plan"
	}
	for i := len(p.HotSwaps) - 1; i >= 0; i-- {
		swap := p.HotSwaps[i]
		if swap.StageIndex == p.Current && swap.ToRole == stage.Role {
			if !swap.HandoffSent {
				d.Runtime, d.Model, d.Launcher = swap.Runtime, swap.Model, swap.Launcher
			}
			break
		}
	}
	return d
}

// ResolvedStage compares and records the actual selection that reaches the node.
func ResolvedStage(stage assistantwire.RolePipelineStage, r assistantwire.ResolvedLaunchWire) StageLaunch {
	runtime := r.Runtime
	if runtime == "unknown" {
		runtime = ""
	}
	return StageLaunch{Launcher: r.LegacyLauncher, Runtime: runtime, Model: r.EffectiveModel(), Channel: r.Channel, Effort: r.Effort, Speed: r.Speed, ReadOnly: r.Capability == "readonly", Worktree: stage.Worktree}
}

// PreviewDirect checks the entire plan before agent_start creates a terminal.
func PreviewDirect(a *assistantwire.AgentStartInput, roles []assistantwire.CollaborationRole, maxRework int, now time.Time) (*assistantwire.RolePipelineStartRequest, *assistantwire.RolePipeline, error) {
	in, ok := StartRequest(a.RolePipeline, roles, dispatchcap.ReadonlyIntent(false, a.PermissionMode, a.Capability))
	if !ok {
		return nil, nil, nil
	}
	preview, err := Normalize("agent-start", a.Prompt, in, maxRework, now, roles)
	if err != nil {
		return nil, nil, fmt.Errorf("the role pipeline is not valid; no agent was started: %w", err)
	}
	first := preview.Stages[0]
	if first.PersonalAgent != nil {
		return nil, nil, fmt.Errorf("use a task plan or the task pipeline to start with a personal Agent; no terminal was started")
	}
	if first.Worktree && a.Worktree.Branch == "" {
		return nil, nil, fmt.Errorf("use a task plan or specify a worktree branch for this stage")
	}
	a.Tier = strings.TrimPrefix(string(first.Role), "@")
	if first.ReadOnly {
		a.Capability, a.PermissionMode = "readonly", "plan"
	}
	return &in, preview, nil
}
