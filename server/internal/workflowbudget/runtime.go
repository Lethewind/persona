package workflowbudget

import (
	"cmp"
	"context"
	"maps"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Host supplies the minimal Manager capabilities Runtime needs without depending on assistant root.
type Host interface {
	IsExempt(ctx context.Context, machine, session string) bool
	Canonical(machine string) string
	Lang(ctx context.Context) i18n.Lang
	MainConversation(ctx context.Context) string
	TodoLookup(id string) (partOf, origin string, hasAgents, ok bool)
	TaskOf(ctx context.Context, machine, session string) (todoID, origin string, ok bool)
	A2ALaunchParent(ctx context.Context, machine, session string) (id, srcMachine, srcSession string, ok bool)
	ModelPrice(model string) *proto.ModelPrice
	AppendFeedNoticeOnce(ctx context.Context, feedID, conversation, ref, text string)
	StartAsyncWrite(fn func(ctx context.Context))
}

// Runtime coordinates workflow budget reservation, usage attribution, pause notices,
// and hourly digest flushing over a Controller and Manager Host.
type Runtime struct {
	ctrl *Controller
	host Host
}

// NewRuntime binds ctrl to host.
func NewRuntime(ctrl *Controller, host Host) *Runtime {
	return &Runtime{ctrl: ctrl, host: host}
}

func (r *Runtime) lookup() func(string) (string, string, bool) {
	if r == nil || r.host == nil {
		return nil
	}
	return func(id string) (string, string, bool) {
		p, o, _, ok := r.host.TodoLookup(id)
		return p, o, ok
	}
}

func (r *Runtime) a2aRoot(ctx context.Context, machine, session string) (string, string, string) {
	if r == nil || r.host == nil {
		return "", "", ""
	}
	return WalkA2ARoot(machine, session, r.host.Canonical, func(m, sid string) (string, string, string, bool) {
		return r.host.A2ALaunchParent(ctx, m, sid)
	})
}

func (r *Runtime) resolveCallerRoot(ctx context.Context, machine, session string) (todoID, todoOrig, a2aID, a2aOrig string) {
	if r == nil || r.host == nil {
		return "", "", "", ""
	}
	m := r.host.Canonical(machine)
	if tid, orig, ok := r.host.TaskOf(ctx, m, session); ok {
		return tid, orig, "", ""
	}
	aid, rootSrcM, rootSrcS := r.a2aRoot(ctx, m, session)
	if aid != "" && rootSrcM != "" && rootSrcS != "" {
		if tid, orig, ok := r.host.TaskOf(ctx, rootSrcM, rootSrcS); ok {
			return tid, orig, "", ""
		}
	}
	return "", "", aid, rootSrcS
}

func (r *Runtime) emitPaused(ctx context.Context, conv, ref string, pe *PausedError) {
	if r == nil || r.host == nil || !pe.IsWorkflowPaused() {
		return
	}
	target := cmp.Or(conv, string(pe.Snapshot().DTO().OriginConversation))
	if target == "" {
		return
	}
	r.host.AppendFeedNoticeOnce(
		ctx,
		PauseNoticeFeedID(pe.WorkflowID(), pe.Snapshot().DTO().PausedAt),
		target,
		ref,
		PausedFeedNotice(r.host.Lang(ctx), pe.WorkflowID(), pe.Dimension()),
	)
}

func (r *Runtime) reserve(ctx context.Context, sc Scope, conv, ref string, addAtt, addChild int) (context.Context, error) {
	if r == nil || r.ctrl == nil || sc.WorkflowID() == "" {
		return ctx, nil
	}
	return ReserveAndNotify(ctx, r.ctrl, sc, conv, ref, addAtt, addChild, func(feedID, target, noticeRef string, pe *PausedError) {
		if r.host != nil {
			r.host.AppendFeedNoticeOnce(ctx, feedID, target, noticeRef, PausedFeedNotice(r.host.Lang(ctx), pe.WorkflowID(), pe.Dimension()))
		}
	})
}

// ReservePlanTask atomically reserves budget for a task_plan or task_spawn start.
func (r *Runtime) ReservePlanTask(ctx context.Context, todoID string, spawnedSubagent, retry, autoRetrying, childAlreadyCharged bool) (context.Context, error) {
	if r == nil || r.host == nil {
		return ctx, nil
	}
	_, _, hasAgents, _ := r.host.TodoLookup(todoID)
	already := childAlreadyCharged || (!spawnedSubagent && todoID != "" && r.ctrl.ChildCharged(todoID))
	sc, addChild := BuildPlanTaskScope(ctx, todoID, spawnedSubagent, retry, autoRetrying, hasAgents, already, r.lookup())
	nextCtx, err := r.reserve(ctx, sc, "", todoID, 1, addChild)
	if err == nil && addChild > 0 && !spawnedSubagent && todoID != "" {
		r.ctrl.MarkChildCharged(todoID)
	}
	return nextCtx, err
}

// ReserveDispatch atomically reserves budget for dispatch_start or a2a_send(launch).
func (r *Runtime) ReserveDispatch(ctx context.Context, machine, session, newTaskID string) error {
	if r == nil || r.host == nil {
		return nil
	}
	todoID, todoOrig, a2aID, a2aOrig := r.resolveCallerRoot(ctx, machine, session)
	sc, addChild := BuildDispatchScope(ctx, todoID, todoOrig, a2aID, cmp.Or(a2aOrig, session), newTaskID, r.lookup())
	_, err := r.reserve(ctx, sc, cmp.Or(todoOrig, a2aOrig), cmp.Or(todoID, newTaskID), 1, addChild)
	return err
}

// ReserveAgentStart atomically reserves budget for an agent_start tool call.
func (r *Runtime) ReserveAgentStart(ctx context.Context, machine, self, targetTodoID string) (context.Context, error) {
	if r == nil || r.host == nil {
		return ctx, nil
	}
	m := r.host.Canonical(machine)
	todoID, todoOrig, a2aID, _ := r.resolveCallerRoot(ctx, m, self)
	sc, conv, ref, addChild := BuildAgentStartScope(ctx, targetTodoID, todoID, todoOrig, a2aID, self, r.host.IsExempt(ctx, m, self), r.lookup())
	return r.reserve(ctx, sc, conv, ref, 1, addChild)
}

// RecordSessionUsage attributes live coding-agent node usage into the owning workflow ledger,
// strictly exempting Main Chat, Direction Leaders, Space Supervisors, and assistant conversations.
// All host DB lookups and ledger writes run asynchronously on the background pool.
func (r *Runtime) RecordSessionUsage(ctx context.Context, machine wireids.MachineID, session wireids.SessionID, byModel map[string]proto.UsageCounts, inc bool) {
	if r == nil || r.ctrl == nil || r.host == nil || r.ctrl.Mode() == ModeOff || len(byModel) == 0 {
		return
	}
	cloned := maps.Clone(byModel)
	r.host.StartAsyncWrite(func(wctx context.Context) {
		m, sid := r.host.Canonical(string(machine)), string(session)
		if r.host.IsExempt(wctx, m, sid) {
			return
		}
		var sc Scope
		todoID, todoOrig, a2aID, a2aOrig := r.resolveCallerRoot(wctx, m, sid)
		if todoID != "" {
			sc = BuildTodoScope(wctx, todoID, todoOrig, r.lookup(), 0)
		} else if a2aID != "" {
			sc = A2AScope(a2aID, wireids.ConversationID(a2aOrig), "", 0)
		} else {
			return
		}
		delta := SessionUsageDeltaByModel(cloned, r.host.ModelPrice)
		if delta.TotalTokens() == 0 {
			return
		}
		snap, err := r.ctrl.RecordSessionUsage(wctx, sc, wireids.MachineID(m), session, delta, inc)
		if err == nil && r.ctrl.Mode() == ModeEnforce && snap.State() == StatePaused {
			r.emitPaused(wctx, string(snap.DTO().OriginConversation), string(sc.RootTodoID()), &PausedError{
				workflow:  snap.WorkflowID(),
				dimension: snap.PausedDimension(),
				reason:    snap.DTO().PausedReason,
				snapshot:  snap,
			})
		}
	})
}

// ReconcileTranscript reconciles turn-end transcript token usage with monotonic cross-source watermarks.
func (r *Runtime) ReconcileTranscript(ctx context.Context, todoID, todoOrigin, machine, session string, items []proto.Item) {
	if r == nil || r.ctrl == nil || r.host == nil || len(items) == 0 {
		return
	}
	m := r.host.Canonical(machine)
	if r.host.IsExempt(ctx, m, session) {
		return
	}
	delta := SumTranscriptUsage(items, r.host.ModelPrice)
	if delta.TotalTokens() == 0 {
		return
	}
	sc := BuildTodoScope(ctx, todoID, todoOrigin, r.lookup(), 0)
	snap, err := r.ctrl.ReconcileTranscriptUsage(ctx, sc, wireids.MachineID(m), wireids.SessionID(session), delta)
	if err == nil && r.ctrl.Mode() == ModeEnforce && snap.State() == StatePaused {
		r.emitPaused(ctx, cmp.Or(todoOrigin, string(snap.DTO().OriginConversation)), todoID, &PausedError{
			workflow:  snap.WorkflowID(),
			dimension: snap.PausedDimension(),
			reason:    snap.DTO().PausedReason,
			snapshot:  snap,
		})
	}
}

// EmitPausedNotice writes the single deduplicated in-conversation feedNotice for pe.
func (r *Runtime) EmitPausedNotice(ctx context.Context, conv, ref string, pe *PausedError) {
	r.emitPaused(ctx, conv, ref, pe)
}

// IsPauseCleared reports whether todoID's workflow is no longer paused in enforce mode.
func (r *Runtime) IsPauseCleared(ctx context.Context, conv, todoID string) bool {
	if r == nil {
		return true
	}
	return IsPauseCleared(ctx, r.ctrl, BuildTodoScope(ctx, todoID, conv, r.lookup(), 0))
}

// TodoWorkflowID resolves the canonical workflow ID for todoID.
func (r *Runtime) TodoWorkflowID(ctx context.Context, conv, todoID string) assistantwire.WorkflowID {
	return BuildTodoScope(ctx, todoID, conv, r.lookup(), 0).WorkflowID()
}

// WithChildTodoScope returns ctx carrying the narrowed child workflow scope for a task_spawn subagent.
func (r *Runtime) WithChildTodoScope(ctx context.Context, todoID, origin string) context.Context {
	return WithScope(ctx, BuildTodoScope(ctx, todoID, origin, r.lookup(), 0).Child(Limits{}))
}

// FlushDigest emits at most one hourly coalesced digest feedNotice to the main conversation.
func (r *Runtime) FlushDigest(ctx context.Context, now time.Time) {
	if r == nil || r.ctrl == nil || r.host == nil {
		return
	}
	entries, ok := r.ctrl.Digest().FlushDue(ctx, now)
	if !ok || len(entries) == 0 {
		return
	}
	if main := r.host.MainConversation(ctx); main != "" {
		r.host.AppendFeedNoticeOnce(ctx, DigestFeedID(now), main, "", FormatDigestNotice(r.host.Lang(ctx), entries))
	}
}
