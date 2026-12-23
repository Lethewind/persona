package rolepipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// ManagerHost is the manager side of stage dispatch, review synchronization and hot swapping. The root package
// implements these narrow operations with its Service; the stage routing logic stays in this component.
type ManagerHost interface {
	On(ctx context.Context) bool
	Load(ctx context.Context, todoID string) (*assistantwire.RolePipeline, error)
	LoadReadOnly(ctx context.Context, todoID string) (*assistantwire.RolePipeline, error)
	Save(ctx context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error)
	Logf(format string, args ...any)
	Title(todoID string) string
	Notes(todoID string) string
	Lang(ctx context.Context) string
	Agent(todoID string) (machine, session, agent, cwd string, ok bool)
	Confirmed(ctx context.Context, todoID string, stage assistantwire.RolePipelineStage) (worker any, mode, planCap string, err error)
	NonGit(ctx context.Context, todoID string, worker any) bool
	ResolveLaunch(ctx context.Context, todoID string, d assistantwire.LaunchDraftInput, worker any) (assistantwire.ResolvedLaunchWire, any, error)
	ResolvedLaunchFor(machine, session string) (assistantwire.ResolvedLaunchWire, bool)
	ObservedMode(machine, session string) string
	CheckWorkerMode(machine, session, mode, planCap string) error
	ApplyReceipt(ctx context.Context, todoID string, in assistantwire.RolePipelineReceipt, expected int64, now time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error)
	NewWorktree(ctx context.Context, todoID string, stageIndex int, machine, cwd string) (string, error)
	StartWorker(ctx context.Context, todoID string, resolved assistantwire.ResolvedLaunchWire, pick, worker any, prompt, title string, key proto.StartIdempotencyKey) (proto.Session, error)
	Delivery(todoID string) DeliveryHost
	Dispatch(ctx context.Context, todoID string, p *assistantwire.RolePipeline) error
	Unknown(err error) bool
	CollaborationRoles(ctx context.Context) []assistantwire.CollaborationRole
	MaxReworkRounds(ctx context.Context) int
	Connector() Connector
	BeginPersonal(ctx context.Context, todoID string, p *assistantwire.RolePipeline) (*assistantwire.RolePipeline, error)
	ParallelDispatch(ctx context.Context, todoID string, stageIndex int)
	ResumePlan(ctx context.Context, todoID string, p *assistantwire.RolePipeline)
	MarkReviewState(ctx context.Context, todoID string, p *assistantwire.RolePipeline, now time.Time) error
}

// DispatchPlan is the concrete route and launch for one stage, computed without claiming or sending anything.
type DispatchPlan = dispatchPlan

type dispatchPlan struct {
	StageIndex int
	Prev       assistantwire.RolePipelineStageSession
	Target     assistantwire.RolePipelineStageSession
	Previous   assistantwire.RolePipelineSessionID
	Launch     StageLaunch
	Resolved   assistantwire.ResolvedLaunchWire
	Pick       any
	Confirmed  any
	Existing   bool
	Delivery   *assistantwire.RoleStageDelivery
}

// ReviewCommit is the pure review transition plus the handoff intent to commit with it.
type ReviewCommit = reviewCommit

type reviewCommit struct {
	Plan     ReviewPlan
	Dispatch *DispatchPlan
	Write    *db.TodoRolePipelineWrite
}

// PlanTaskReview computes the pure pipeline transition and, when it dispatches a rework, the handoff intent committed
// with that same document revision.
func PlanReviewOperation(ctx context.Context, h ManagerHost, todoID, verdict, note string, checks []assistantwire.ReviewCheck, requestKey string, now time.Time, withDispatch bool) (*ReviewCommit, error) {
	p, err := h.LoadReadOnly(ctx, todoID)
	if err != nil {
		return nil, fmt.Errorf("read the collaboration pipeline: %w", err)
	}
	plan := PlanTaskReview(p, verdict, note, checks, requestKey, now)
	if err := plan.RefusalError(); err != nil {
		return nil, err
	}
	commit := &ReviewCommit{Plan: plan}
	if plan.Next == nil {
		return commit, nil
	}
	if plan.Sync.Dispatch && withDispatch && !PersonalStage(plan.Next) {
		dp, err := PlanStageDispatch(ctx, h, todoID, plan.Next, plan.Next.Current, now)
		if err != nil {
			return nil, fmt.Errorf("prepare the collaboration pipeline stage route: %w; nothing was recorded", err)
		}
		if dp != nil {
			if err := PrepareDelivery(plan.Next, dp.Target, dp.Previous, now); err != nil {
				return nil, err
			}
			dp.Delivery = plan.Next.Delivery
			commit.Dispatch = dp
		}
	}
	if err := MarshalReviewWrite(commit, plan.Next, plan.Expected, now); err != nil {
		return nil, err
	}
	return commit, nil
}

// MarshalReviewWrite encodes the planned pipeline document for a transactional write.
func MarshalReviewWrite(commit *ReviewCommit, next *assistantwire.RolePipeline, expected int64, now time.Time) error {
	data, err := json.Marshal(next)
	if err != nil {
		return err
	}
	commit.Write = &db.TodoRolePipelineWrite{Pipeline: data, ExpectedRevision: expected, At: now}
	return nil
}

// CheckPreflightRework validates a supervisor rework against an existing pipeline before any review ledger or feed
// write. It is strictly read-only: no cache write, seat settlement or timer is started.
func CheckPreflightRework(ctx context.Context, h ManagerHost, todoID, note string, checks []assistantwire.ReviewCheck, now time.Time) error {
	if !h.On(ctx) {
		return nil
	}
	p, err := h.LoadReadOnly(ctx, todoID)
	if err != nil {
		return fmt.Errorf("read the collaboration pipeline: %w", err)
	}
	plan := PlanTaskReview(p, "rework", note, checks, "", now)
	return plan.RefusalError()
}

// PreflightUserCheckFeedback validates owner feedback on a user_check task against the collaboration pipeline before
// the task is reopened, a decision is recorded or a message is relayed. rerouted is true when the feedback must go
// back through the pipeline's writable producing stage instead of the task's current Agent session.
func PreflightUserCheckFeedback(ctx context.Context, h ManagerHost, todoID, note string, now time.Time) (bool, error) {
	return PreflightUserCheckFeedbackRequest(ctx, h, todoID, note, "", now)
}

// PreflightUserCheckFeedbackRequest is PreflightUserCheckFeedback with an operation key for same-round recovery.
func PreflightUserCheckFeedbackRequest(ctx context.Context, h ManagerHost, todoID, note, requestKey string, now time.Time) (bool, error) {
	if !h.On(ctx) {
		return false, nil
	}
	p, err := h.LoadReadOnly(ctx, todoID)
	if err != nil {
		return false, fmt.Errorf("read the collaboration pipeline: %w", err)
	}
	plan := PlanTaskReview(p, "rework", note, nil, requestKey, now)
	if err := plan.RefusalError(); err != nil {
		return false, err
	}
	return plan.Sync.Rerouted, nil
}

// SyncTaskReview applies task_review to the pipeline with evidence and an optional operation key. A rework persists
// its handoff claim with the rework state in one compare-and-set save; a conflict is retried from a fresh document,
// and a changed or persistently conflicting pipeline returns an error instead of an ordinary send.
func SyncTaskReviewRequest(ctx context.Context, h ManagerHost, todoID, verdict, note string, checks []assistantwire.ReviewCheck, requestKey string, now time.Time) (TaskReviewSync, error) {
	if !h.On(ctx) {
		return TaskReviewSync{}, nil
	}
	var res TaskReviewSync
	lockedReroute := false
	for attempt := 0; attempt < 4; attempt++ {
		commit, err := PlanReviewOperation(ctx, h, todoID, verdict, note, checks, requestKey, now, true)
		if err != nil {
			return res, err
		}
		if verdict == "rework" && lockedReroute && !commit.Plan.Sync.Rerouted {
			return res, errors.New("the collaboration pipeline changed before the rework could be applied; retry review")
		}
		if commit.Plan.Sync.Rerouted {
			lockedReroute = true
		}
		res = commit.Plan.Sync
		if commit.Write == nil {
			if res.Dispatch {
				if err := h.Dispatch(ctx, todoID, commit.Plan.Previous); err != nil {
					return res, err
				}
			}
			return res, nil
		}
		saved, saveErr := h.Save(ctx, Clone(commit.Plan.Next), commit.Plan.Expected, now)
		if saveErr == nil {
			if err := FinishReviewCommit(ctx, h, todoID, commit, saved); err != nil {
				return res, err
			}
			return res, nil
		}
		if !errors.Is(saveErr, ErrConflict) {
			return res, fmt.Errorf("save the collaboration pipeline: %w", saveErr)
		}
	}
	return res, errors.New("the collaboration pipeline kept changing concurrently; the rework was not routed")
}

// FinishReviewCommit releases superseded seats, updates cache after a transactional commit and runs the prepared
// handoff or send. A routing failure is returned so callers never report an unrouted rework as success.
func FinishReviewCommit(ctx context.Context, h ManagerHost, todoID string, commit *ReviewCommit, saved *assistantwire.RolePipeline) error {
	ctx = context.WithoutCancel(ctx)
	d := h.Delivery(todoID)
	if commit.Write != nil && saved != nil {
		if p := commit.Plan.Previous; p != nil && p.State != assistantwire.RolePipelineCancelled && commit.Plan.Sync.Rerouted && p.Current >= 0 && p.Current < len(p.Stages) {
			ReleaseSeats(ctx, d, p.Stages[p.Current].VerifySeats)
		}
		if saved.State == assistantwire.RolePipelineCancelled && saved.Current >= 0 && saved.Current < len(saved.Stages) {
			ReleaseSeats(ctx, d, saved.Stages[saved.Current].VerifySeats)
		}
	}
	if commit.Dispatch != nil && saved != nil {
		return RunStageDispatch(ctx, h, todoID, saved, commit.Dispatch)
	}
	if commit.Plan.Sync.Dispatch && saved != nil {
		return h.Dispatch(ctx, todoID, saved)
	}
	return nil
}

// PlanStageDispatch resolves the concrete target and launch for one stage without claiming or sending anything.
func PlanStageDispatch(ctx context.Context, h ManagerHost, todoID string, p *assistantwire.RolePipeline, stageIndex int, now time.Time) (*DispatchPlan, error) {
	if p == nil || stageIndex < 0 || stageIndex >= len(p.Stages) {
		return nil, nil
	}
	machine, session, agent, cwd, active := h.Agent(todoID)
	var prev assistantwire.RolePipelineStageSession
	if active {
		prev = LiveStageSession(p, assistantwire.RolePipelineMachineID(machine), assistantwire.RolePipelineSessionID(session), agent, cwd)
	} else {
		var found bool
		prev, found = PriorStageSession(p)
		if !found {
			return nil, nil
		}
	}
	stage := p.Stages[stageIndex]
	var worker any
	mode, planCap := "", ""
	if !stage.ReadOnly {
		var err error
		worker, mode, planCap, err = h.Confirmed(ctx, todoID, stage)
		if err != nil {
			return nil, err
		}
	}
	d, prev, compatible := HandoffDraft(p, stage, prev, mode, planCap, func(machine, session string) (assistantwire.ResolvedLaunchWire, bool) {
		return h.ResolvedLaunchFor(machine, session)
	}, h.ObservedMode)
	cwd = d.Workdir
	resolved, pick, err := h.ResolveLaunch(ctx, todoID, d, worker)
	if err != nil {
		return nil, err
	}
	launch := ResolvedStage(stage, resolved)
	if active && compatible && worker != nil {
		if err := h.CheckWorkerMode(d.Machine, string(prev.SessionID), mode, planCap); err != nil {
			return nil, err
		}
	}
	// A writable stage running in a non-Git workspace cannot get a new worktree. Keep its worker in the task
	// workspace, and reuse an already compatible producer session there instead of failing a pointless handoff.
	if stage.Worktree && !stage.ReadOnly {
		if h.NonGit(ctx, todoID, worker) {
			launch.Worktree = false
		} else if active && compatible && NeedsHandoff(p, prev, launch) {
			withoutWorktree := launch
			withoutWorktree.Worktree = false
			candidate := prev
			candidate.Worktree = false
			if !NeedsHandoff(p, candidate, withoutWorktree) && !prev.ReadOnly && candidate.StageIndex == stageIndex {
				launch = withoutWorktree
				prev = candidate
			}
		}
	}
	existing := active && compatible && !NeedsHandoff(p, prev, launch)
	target := assistantwire.RolePipelineStageSession{StageIndex: stageIndex, MachineID: prev.MachineID, Cwd: cwd, Agent: launch.Runtime, Launcher: launch.Launcher, Model: launch.Model, Effort: launch.Effort, Channel: launch.Channel, ReadOnly: launch.ReadOnly, Worktree: launch.Worktree}
	previous := prev.SessionID
	if !active {
		previous = ""
	}
	if existing {
		target.SessionID = prev.SessionID
		previous = ""
	}
	return &DispatchPlan{StageIndex: stageIndex, Prev: prev, Target: target, Previous: previous, Launch: launch,
		Resolved: resolved, Pick: pick, Confirmed: worker, Existing: existing}, nil
}

// BlockStage records a bounded blocked receipt when a stage cannot be dispatched at all.
func BlockStage(ctx context.Context, h ManagerHost, todoID string, p *assistantwire.RolePipeline, stageIndex int, err error) error {
	h.Logf("task %s: stage %d handoff: %v", todoID, stageIndex+1, err)
	_, _, saveErr := h.ApplyReceipt(ctx, todoID, assistantwire.RolePipelineReceipt{StageIndex: stageIndex, Kind: assistantwire.RoleReceiptBlocked, Summary: textfmt.Clip(textfmt.OneLine(err.Error()), 300)}, p.Revision, time.Now())
	return saveErr
}

// RunStageDispatch executes a dispatch plan against a document already carrying its delivery claim.
func RunStageDispatch(ctx context.Context, h ManagerHost, todoID string, p *assistantwire.RolePipeline, plan *DispatchPlan) error {
	if plan == nil {
		return nil
	}
	if p.Delivery == nil {
		return errors.New("the collaboration pipeline stage route was not claimed")
	}
	if plan.Existing {
		if err := SendClaimedStage(ctx, h.Delivery(todoID), p.Delivery, StageMessageFor(h, ctx, todoID, p, plan.StageIndex), h.Unknown); err != nil {
			return fmt.Errorf("send the collaboration pipeline stage message: %w", err)
		}
		return nil
	}
	StartWorkerAsync(ctx, h, todoID, p, plan)
	return nil
}

// StartWorkerAsync starts a fresh worker for an already-persisted handoff claim.
func StartWorkerAsync(ctx context.Context, h ManagerHost, todoID string, p *assistantwire.RolePipeline, plan *DispatchPlan) {
	ctx = context.WithoutCancel(ctx)
	cur := Clone(p)
	op := cur.Delivery
	stageIndex := plan.StageIndex
	prev, resolved, pick, confirmed := plan.Prev, plan.Resolved, plan.Pick, plan.Confirmed
	cwd := op.Target.Cwd
	go func() {
		if plan.Launch.Worktree {
			var prepErr error
			cwd, prepErr = PrepareWorkspace(ctx, h.Delivery(todoID), cur, prev, func() (string, error) {
				return h.NewWorktree(ctx, todoID, stageIndex, string(prev.MachineID), cwd)
			})
			if prepErr != nil {
				h.Logf("task %s: stage %d prepare handoff workspace: %v", todoID, stageIndex+1, prepErr)
				if finishErr := FinishDelivery(ctx, h.Delivery(todoID), op, "", "", prepErr, time.Now()); finishErr != nil && !errors.Is(finishErr, ErrConflict) {
					h.Logf("task %s: stage %d record handoff workspace failure: %v", todoID, stageIndex+1, finishErr)
					if latest, loadErr := h.Load(ctx, todoID); loadErr != nil {
						h.Logf("task %s: stage %d reload after workspace failure: %v", todoID, stageIndex+1, loadErr)
					} else if latest != nil {
						if blockErr := BlockStage(ctx, h, todoID, latest, stageIndex, prepErr); blockErr != nil {
							h.Logf("task %s: stage %d blocked receipt: %v", todoID, stageIndex+1, blockErr)
						}
					}
				}
				return
			}
		}
		resolved.Workdir = cwd
		if !StillClaimed(ctx, h.Delivery(todoID), op) {
			return
		}
		c, err := h.StartWorker(ctx, todoID, resolved, pick, confirmed, StageMessageFor(h, ctx, todoID, p, stageIndex), h.Title(todoID), op.Key)
		if h.Unknown(err) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || err == nil && c.SessionID == "" {
			return
		}
		if err := FinishDelivery(ctx, h.Delivery(todoID), op, assistantwire.RolePipelineSessionID(c.SessionID), c.Agent, err, time.Now()); err != nil {
			h.Logf("task %s: record handoff: %v", todoID, err)
		}
	}()
}

// HandoffStage starts a fresh Agent for a stage the live session cannot satisfy.
func HandoffStage(ctx context.Context, h ManagerHost, todoID string, p *assistantwire.RolePipeline, stageIndex int) error {
	latest := p
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			var err error
			latest, err = h.Load(ctx, todoID)
			if err != nil {
				return fmt.Errorf("reload the collaboration pipeline for handoff: %w", err)
			}
			if !sameStageRound(p, latest) || !delivering(latest) || latest.Current != stageIndex || PersonalStage(latest) || len(latest.Stages[stageIndex].ParallelRoles) > 0 {
				return ErrConflict
			}
			if latest.Delivery != nil {
				return nil
			}
			machine, session, _, _, active := h.Agent(todoID)
			if active && StageBoundToAgent(latest, assistantwire.RolePipelineMachineID(machine), assistantwire.RolePipelineSessionID(session)) {
				return nil
			}
		}
		now := time.Now()
		plan, err := PlanStageDispatch(ctx, h, todoID, latest, stageIndex, now)
		if err != nil {
			if saveErr := BlockStage(ctx, h, todoID, latest, stageIndex, err); saveErr != nil {
				h.Logf("task %s: stage %d blocked receipt: %v", todoID, stageIndex+1, saveErr)
			}
			return err
		}
		if plan == nil {
			return nil
		}
		claimed, err := ClaimDelivery(ctx, h.Delivery(todoID), latest, plan.Target, plan.Previous, now)
		if errors.Is(err, ErrConflict) {
			continue
		}
		if err != nil {
			return fmt.Errorf("claim the collaboration pipeline stage handoff: %w", err)
		}
		return RunStageDispatch(ctx, h, todoID, claimed, plan)
	}
	return fmt.Errorf("claim the collaboration pipeline stage handoff: %w", ErrConflict)
}

// SendStageMessage sends the current stage's handoff to an existing target session.
func SendStageMessage(ctx context.Context, h ManagerHost, todoID string, p *assistantwire.RolePipeline, stageIndex int, target assistantwire.RolePipelineStageSession) error {
	target.StageIndex, target.ReadOnly = stageIndex, p.Stages[stageIndex].ReadOnly
	if err := SendStage(ctx, h.Delivery(todoID), p, target, StageMessageFor(h, ctx, todoID, p, stageIndex), h.Unknown); err != nil {
		return fmt.Errorf("send the collaboration pipeline stage message: %w", err)
	}
	return nil
}

// StageMessageFor is the compact handoff an advancing stage receives on an existing or newly started Agent.
func StageMessageFor(h ManagerHost, ctx context.Context, todoID string, p *assistantwire.RolePipeline, stageIndex int) string {
	return StageMessage(p, stageIndex, h.Lang(ctx), h.Title(todoID), h.Notes(todoID))
}

// HotSwap changes the current stage's role in place, keeping its workspace and permission ceiling.
func HotSwap(ctx context.Context, host RouteHost, todoID string, in assistantwire.RolePipelineHotSwapRequest, now time.Time) (*assistantwire.RolePipeline, error) {
	in.Role = assistantwire.CollaborationRoleSlug(strings.ToLower(strings.TrimSpace(string(in.Role))))
	if !ValidRoleSlug(string(in.Role)) {
		return nil, fmt.Errorf("%w: role must be @name", ErrInvalid)
	}
	p, err := host.Load(ctx, todoID)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, ErrNotFound
	}
	idx, from, changed, err := PrepareHotSwap(p, in, host.CollaborationRoles(ctx))
	if err != nil {
		return nil, err
	}
	if !changed {
		return p, nil
	}
	stage := &p.Stages[idx]
	if stage.PersonalAgent != nil {
		if err := HotSwapPersonal(p, idx, from, in, now); err != nil {
			return nil, err
		}
		return host.Save(ctx, p, p.Revision, now)
	}
	machine := host.CurrentMachine(todoID)
	role, _ := Find(host.CollaborationRoles(ctx), string(in.Role))
	stage.Launcher, stage.Runtime, stage.Model = cmpOr(in.Launcher, role.Launcher), cmpOr(in.Runtime, role.Runtime), cmpOr(in.Model, role.Model)
	swap := assistantwire.RolePipelineHotSwap{StageIndex: idx, FromRole: from, ToRole: in.Role, Runtime: in.Runtime, Launcher: in.Launcher, Model: in.Model, Reason: textfmt.Clip(strings.TrimSpace(in.Reason), 300), At: now}
	p.HotSwaps = append(p.HotSwaps, swap)
	if len(p.HotSwaps) > 20 {
		p.HotSwaps = p.HotSwaps[len(p.HotSwaps)-20:]
	}
	saved, err := host.Save(ctx, p, p.Revision, now)
	if err == nil && idx == p.Current && machine != "" {
		if err := host.Dispatch(ctx, todoID, saved); err != nil {
			return saved, err
		}
	}
	return saved, err
}

// CreateDocument validates, stores and dispatches a new pipeline document.
func CreateDocument(ctx context.Context, h ManagerHost, todoID, title string, in assistantwire.RolePipelineStartRequest, now time.Time) (*assistantwire.RolePipeline, error) {
	p, err := CreateDocumentOnly(ctx, h, todoID, title, in, now)
	if err != nil {
		return nil, err
	}
	if err := h.Dispatch(ctx, todoID, p); err != nil {
		return p, err
	}
	return p, nil
}

// CreateDocumentOnly writes the durable pipeline without sending its first prompt.
func CreateDocumentOnly(ctx context.Context, h ManagerHost, todoID, title string, in assistantwire.RolePipelineStartRequest, now time.Time) (*assistantwire.RolePipeline, error) {
	prev, err := h.Load(ctx, todoID)
	if err != nil {
		return nil, err
	}
	if prev != nil && prev.State != assistantwire.RolePipelineCancelled && (prev.Delivery != nil || len(prev.Attempts) > 0 || prev.PersonalTurn != nil) {
		return nil, fmt.Errorf("%w: it already has receipts; cancel it first", ErrConflict)
	}
	p, err := Normalize(todoID, cmpOr(in.Title, title), in, h.MaxReworkRounds(ctx), now, h.CollaborationRoles(ctx))
	if err != nil {
		return nil, err
	}
	for i, stage := range p.Stages {
		if stage.PersonalAgent != nil {
			target, err := Resolve(ctx, h.Connector(), stage.PersonalAgent)
			if err != nil {
				return nil, err
			}
			p.Stages[i].PersonalAgent = target
		}
	}
	expected := int64(0)
	if prev != nil {
		expected = prev.Revision
	}
	p.Revision = expected
	return h.Save(ctx, p, expected, now)
}

// BlocksReviewOperation reports whether a running pipeline has not passed its final contract.
func BlocksReviewOperation(ctx context.Context, h ManagerHost, todoID string) (bool, string) {
	if !h.On(ctx) {
		return false, ""
	}
	p, err := h.Load(ctx, todoID)
	if err != nil {
		h.Logf("task %s: check pipeline before review: %v", todoID, err)
		return true, "Collaboration pipeline: review is on hold because its state could not be read."
	}
	return BlocksReview(p)
}

// BindSessionOperation records the session that ran a stage on the stored document.
func BindSessionOperation(ctx context.Context, h ManagerHost, todoID string, session assistantwire.RolePipelineStageSession, now time.Time) {
	if session.SessionID == "" {
		return
	}
	p, err := h.Load(ctx, todoID)
	if err != nil || p == nil || !BindStageSession(p, session, now) {
		return
	}
	if _, err := h.Save(ctx, p, p.Revision, now); err != nil {
		h.Logf("task %s: bind stage %d session: %v", todoID, session.StageIndex+1, err)
	}
}

// DispatchStage sends the current stage's prompt to the to-do's working agent. No agent yet is not an error: the
// document is durable and the app shows the stage waiting. The agent reports back through report_to_supervisor.
func DispatchStage(ctx context.Context, h ManagerHost, todoID string, p *assistantwire.RolePipeline) error {
	if p == nil || p.Delivery != nil || !h.On(ctx) || (p.State != assistantwire.RolePipelineRunning && p.State != assistantwire.RolePipelineStateRework) ||
		p.Current < 0 || p.Current >= len(p.Stages) {
		return nil
	}
	if len(p.Stages[p.Current].ParallelRoles) > 0 {
		h.ParallelDispatch(ctx, todoID, p.Current)
		return nil
	}
	if PersonalStage(p) {
		if _, err := h.BeginPersonal(ctx, todoID, p); err != nil {
			h.Logf("task %s: dispatch personal stage: %v", todoID, err)
			return err
		}
		return nil
	}
	machine, session, _, _, ok := h.Agent(todoID)
	if !ok {
		if _, has := PriorStageSession(p); has {
			// Claim the durable handoff before dispatch returns, so a committed reroute is recoverable after a lost
			// reply or restart; the slow worker start stays asynchronous.
			return HandoffStage(context.WithoutCancel(ctx), h, todoID, p, p.Current)
		}
		h.ResumePlan(ctx, todoID, p)
		return nil
	}
	if StageBoundToAgent(p, assistantwire.RolePipelineMachineID(machine), assistantwire.RolePipelineSessionID(session)) {
		return nil
	}
	return HandoffStage(context.WithoutCancel(ctx), h, todoID, p, p.Current)
}

// ApplyPipelineReceipt applies one stage receipt with compare-and-set retries and releases superseded seats.
func ApplyPipelineReceipt(ctx context.Context, h ManagerHost, todoID string, in assistantwire.RolePipelineReceipt, expected int64, now time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
	saved, decision, err := ApplyReceipt(
		func() (*assistantwire.RolePipeline, error) {
			// A personal stage finishes only through its live turn (rolepipeline.FinishTurn).
			p, err := h.Load(ctx, todoID)
			if err != nil || p == nil {
				return p, err
			}
			return p, CheckTurn(p, "")
		},
		func(p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
			return h.Save(ctx, p, expected, now)
		}, in, expected, now)
	if err != nil {
		return saved, decision, err
	}
	ReleaseResolvedSeats(ctx, h.Delivery(todoID), saved, in.StageIndex, decision)
	return saved, decision, nil
}

// ProducerStage records the active producer before parallel seats release it, so rework follows this checkout.
func ProducerStage(ctx context.Context, h ManagerHost, todoID string, p *assistantwire.RolePipeline) (assistantwire.RolePipelineStageSession, bool) {
	machine, session, agent, cwd, linked := h.Agent(todoID)
	if !linked {
		return assistantwire.RolePipelineStageSession{}, false
	}
	ref := LiveStageSession(p, assistantwire.RolePipelineMachineID(machine), assistantwire.RolePipelineSessionID(session), agent, cwd)
	ref.StageIndex = PreviousProducingStage(p, p.Current)
	ref.ReadOnly, ref.Worktree = p.Stages[ref.StageIndex].ReadOnly, p.Stages[ref.StageIndex].Worktree
	if ref.MachineID != "" && ref.Cwd != "" {
		BindSessionOperation(ctx, h, todoID, ref, time.Now())
	}
	return ref, true
}

// StartSeatWorker starts one parallel verification seat on the locked upstream commit.
func StartSeatWorker(ctx context.Context, h ManagerHost, todoID string, p *assistantwire.RolePipeline, stage assistantwire.RolePipelineStage, ref assistantwire.RolePipelineStageSession, head string) (proto.Session, error) {
	prompt := VerifySeatMessage(p, p.Current, string(stage.Kind), stage.Role, head, h.Lang(ctx))
	resolved, pick, err := h.ResolveLaunch(ctx, todoID, WorkerDraft(p, stage, string(ref.MachineID), ref.Cwd), nil)
	if err != nil {
		return proto.Session{}, err
	}
	c, err := h.StartWorker(ctx, todoID, resolved, pick, nil, prompt, h.Title(todoID)+" · "+string(stage.Role), "")
	c.Agent = cmpOr(c.Agent, resolved.Runtime)
	return c, err
}

// AdvanceStage follows a committed receipt without replaying it on a dispatch or review failure.
func AdvanceStage(ctx context.Context, h ManagerHost, todoID string, saved *assistantwire.RolePipeline, decision assistantwire.RolePipelineDecision, now time.Time) error {
	if decision.WaitReview {
		return h.MarkReviewState(ctx, todoID, saved, now)
	}
	if decision.Rework || decision.Accepted && !decision.Waiting && decision.State == assistantwire.RolePipelineRunning {
		return h.Dispatch(ctx, todoID, saved)
	}
	return nil
}
