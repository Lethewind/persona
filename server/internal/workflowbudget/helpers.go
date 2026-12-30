package workflowbudget

import (
	"cmp"
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/spendcap"
	"github.com/nwverse/persona/server/internal/wireids"
)

const maxTodoTreeWalk = 16

// TodoScope creates a todo-tree workflow scope at depth.
func TodoScope(rootTodoID wireids.TodoID, originConv wireids.ConversationID, lineage rpc.LineageID, depth int) Scope {
	if rootTodoID == "" {
		return Scope{}
	}
	sc := NewScope(assistantwire.WorkflowID("todo:"+string(rootTodoID)), ScopeTodoTree, lineage, rootTodoID, originConv)
	sc.depth = max(depth, 0)
	return sc
}

// A2AScope creates an A2A-tree workflow scope at depth.
func A2AScope(rootA2AID string, originConv wireids.ConversationID, lineage rpc.LineageID, depth int) Scope {
	rootA2AID = strings.TrimSpace(rootA2AID)
	if rootA2AID == "" {
		return Scope{}
	}
	sc := NewScope(assistantwire.WorkflowID("a2a:"+rootA2AID), ScopeA2ATree, lineage, "", originConv)
	sc.depth = max(depth, 0)
	return sc
}

// ResolveTodoRoot walks PartOf edges upward (cycle-guarded) to find the root to-do,
// its origin conversation, and the nesting depth of startID.
func ResolveTodoRoot(startID string, lookup func(id string) (partOf, origin string, ok bool)) (rootID, origin string, depth int) {
	cur := strings.TrimSpace(startID)
	if cur == "" {
		return "", "", 0
	}
	rootID = cur
	if lookup == nil {
		return rootID, "", 0
	}
	seen := map[string]struct{}{cur: {}}
	for range maxTodoTreeWalk {
		partOf, orig, ok := lookup(cur)
		if !ok {
			break
		}
		if origin == "" && orig != "" {
			origin = orig
		}
		parent := strings.TrimSpace(partOf)
		if parent == "" || parent == cur {
			if orig != "" {
				origin = orig
			}
			break
		}
		if _, cycle := seen[parent]; cycle {
			break
		}
		seen[parent] = struct{}{}
		cur, rootID = parent, parent
		depth++
		if orig != "" {
			origin = orig
		}
	}
	if _, orig, ok := lookup(rootID); ok && orig != "" {
		origin = orig
	}
	return rootID, origin, depth
}

// BuildTodoScope derives or inherits the workflow scope for todoID, preserving any narrower
// limits carried on ctx and attaching any incoming W3-1 rpc.CallerLineage.
func BuildTodoScope(ctx context.Context, todoID, fallbackConv string, lookup func(id string) (partOf, origin string, ok bool), extraDepth int) Scope {
	rootID, origin, depth := ResolveTodoRoot(todoID, lookup)
	origin = cmp.Or(origin, strings.TrimSpace(fallbackConv))
	existing, hasExisting := ExplicitScopeFromContext(ctx)
	lin := rpc.CallerLineage(ctx)
	if hasExisting && lin == "" {
		lin = existing.LineageID()
	}
	if rootID == "" {
		if hasExisting {
			if existing.originConv == "" && origin != "" {
				existing.originConv = wireids.ConversationID(origin)
			}
			return existing
		}
		return Scope{}
	}
	wantWF := assistantwire.WorkflowID("todo:" + rootID)
	targetDepth := depth + max(extraDepth, 0)
	if hasExisting {
		if existing.WorkflowID() == wantWF {
			sc := existing
			if sc.originConv == "" && origin != "" {
				sc.originConv = wireids.ConversationID(origin)
			}
			if sc.lineage == "" && lin != "" {
				sc.lineage = lin
			}
			if targetDepth > sc.depth {
				sc.depth = targetDepth
			}
			return sc
		}
		if existing.ScopeKind() == ScopeTodoTree || existing.ScopeKind() == ScopeA2ATree {
			sc := existing.Child(Limits{})
			if sc.originConv == "" && origin != "" {
				sc.originConv = wireids.ConversationID(origin)
			}
			if sc.lineage == "" && lin != "" {
				sc.lineage = lin
			}
			if targetDepth > sc.depth {
				sc.depth = targetDepth
			}
			return sc
		}
	}
	sc := TodoScope(wireids.TodoID(rootID), wireids.ConversationID(origin), lin, targetDepth)
	if hasExisting {
		if !existing.rootLimits.isZero() {
			sc.rootLimits = sc.rootLimits.Narrow(existing.rootLimits)
		}
		if existing.hasOverride {
			sc.overrideLimits = sc.overrideLimits.Narrow(existing.overrideLimits)
			sc.hasOverride = true
		}
	}
	return sc
}

// BuildDispatchScope resolves the workflow scope and child increment for dispatch_start,
// a2a_send(launch), or agent_start.
func BuildDispatchScope(ctx context.Context, callerTodoID, callerTodoOrigin, callerA2AID, originConv, newTaskID string, lookup func(id string) (partOf, origin string, ok bool)) (Scope, int) {
	if strings.TrimSpace(callerTodoID) != "" {
		sc := BuildTodoScope(ctx, callerTodoID, cmp.Or(callerTodoOrigin, originConv), lookup, 1)
		return sc, 1
	}
	if rootA2A := strings.TrimSpace(callerA2AID); rootA2A != "" {
		if existing, ok := ExplicitScopeFromContext(ctx); ok && existing.WorkflowID() == assistantwire.WorkflowID("a2a:"+rootA2A) {
			return existing.Child(Limits{}), 1
		}
		return A2AScope(rootA2A, wireids.ConversationID(originConv), rpc.CallerLineage(ctx), 1), 1
	}
	if existing, ok := ExplicitScopeFromContext(ctx); ok && existing.ScopeKind() != ScopeLineage {
		return existing.Child(Limits{}), 1
	}
	lin := rpc.CallerLineage(ctx)
	if id := strings.TrimSpace(newTaskID); id != "" {
		return A2AScope(id, wireids.ConversationID(originConv), lin, 0), 0
	}
	if rpc.ValidLineageID(lin) {
		return NewScope(WorkflowIDForLineage(lin), ScopeLineage, lin, "", wireids.ConversationID(originConv)), 0
	}
	return Scope{}, 0
}

type transcriptUsageKey struct {
	id    string
	model string
}

// SumTranscriptUsage aggregates deduplicated token usage and estimated USD cost across transcript items.
func SumTranscriptUsage(items []proto.Item, pricer func(string) *proto.ModelPrice) UsageDelta {
	var inT, outT, crT, cwT int64
	var costUSD float64
	var seen map[transcriptUsageKey]struct{}
	addList := func(list []proto.TokenUsage) {
		for _, u := range list {
			if u.ID != "" {
				if seen == nil {
					seen = map[transcriptUsageKey]struct{}{}
				}
				k := transcriptUsageKey{id: u.ID, model: u.Model}
				if _, dup := seen[k]; dup {
					continue
				}
				seen[k] = struct{}{}
			}
			in, out, cr, cw := max(u.Input, 0), max(u.Output, 0), max(u.CacheRead, 0), max(u.CacheWrite, 0)
			if in == 0 && out == 0 && cr == 0 && cw == 0 {
				continue
			}
			inT = satAddInt64(inT, in)
			outT = satAddInt64(outT, out)
			crT = satAddInt64(crT, cr)
			cwT = satAddInt64(cwT, cw)
			if pricer != nil && u.Model != "" {
				costUSD += spendcap.EstimateCostUSD(pricer(u.Model), in, out, cr, cw, max(u.CacheWrite1h, 0))
			}
		}
	}
	for i := range items {
		addList(items[i].Usage)
		if items[i].Fold != nil {
			addList(items[i].Fold.Usage)
		}
	}
	return NewUsageDelta(inT, outT, crT, cwT, costUSD, 0)
}

// DimensionLabel returns the localized display name for dim.
func DimensionLabel(lang i18n.Lang, dim Dimension) string {
	switch dim {
	case DimTokens:
		return i18n.T(lang, "workflow-budget.dim_tokens")
	case DimCostUSD:
		return i18n.T(lang, "workflow-budget.dim_cost_usd")
	case DimDeadline:
		return i18n.T(lang, "workflow-budget.dim_deadline")
	case DimAttempts:
		return i18n.T(lang, "workflow-budget.dim_attempts")
	case DimDepth:
		return i18n.T(lang, "workflow-budget.dim_depth")
	case DimChildren:
		return i18n.T(lang, "workflow-budget.dim_children")
	case DimGlobalDailySpend:
		return i18n.T(lang, "workflow-budget.dim_global_daily_spend")
	default:
		return i18n.T(lang, "workflow-budget.dim_limit")
	}
}

// PausedFeedNotice renders the single trilingual in-conversation feedNotice line for a paused workflow.
func PausedFeedNotice(lang i18n.Lang, wf assistantwire.WorkflowID, dim Dimension) string {
	return i18n.T(lang, "workflow-budget.paused_feed_notice", i18n.Args{
		"dimension":   DimensionLabel(lang, dim),
		"workflow_id": i18n.Verbatim(string(wf)),
	})
}

// PausedQueueReason renders the localized queue wait reason shown while a task is silently paused.
func PausedQueueReason(lang i18n.Lang, dim Dimension) string {
	return i18n.T(lang, "workflow-budget.paused_queue_reason", i18n.Args{
		"dimension": DimensionLabel(lang, dim),
	})
}

// PauseNoticeFeedID builds a deterministic feed item ID so one pause episode writes at most one feedNotice.
func PauseNoticeFeedID(wf assistantwire.WorkflowID, pausedAt time.Time) string {
	if pausedAt.IsZero() {
		return "workflow_budget_paused:" + string(wf)
	}
	return "workflow_budget_paused:" + string(wf) + ":" + strconv.FormatInt(pausedAt.UTC().Unix(), 10)
}

// FormatDigestNotice formats an hourly coalesced digest line in lang.
func FormatDigestNotice(lang i18n.Lang, entries []DigestEntry) string {
	parts := make([]string, 0, min(len(entries), 5))
	for i, e := range entries {
		if i >= 5 {
			parts = append(parts, fmt.Sprintf("+%d", len(entries)-5))
			break
		}
		parts = append(parts, string(e.WorkflowID())+" ("+DimensionLabel(lang, e.Dimension())+")")
	}
	return i18n.T(lang, "workflow-budget.digest_notice", i18n.Args{
		"count":   len(entries),
		"summary": i18n.Verbatim(strings.Join(parts, ", ")),
	})
}

// DigestFeedID builds a deterministic hourly feed ID for a flushed digest batch.
func DigestFeedID(now time.Time) string {
	return "workflow_budget_digest:" + now.UTC().Truncate(time.Hour).Format("2006010215")
}

// WalkA2ARoot walks up to 4 A2A launch hops to resolve the root A2A task ID and chain origin (machine, session).
func WalkA2ARoot(machine, session string, canon func(string) string, lookup func(m, s string) (id, srcM, srcS string, ok bool)) (rootID, rootSrcM, rootSrcS string) {
	if machine == "" || session == "" || lookup == nil {
		return "", "", ""
	}
	norm := func(v string) string {
		if canon != nil {
			return canon(v)
		}
		return v
	}
	m, sid := norm(machine), session
	for range 4 {
		id, srcM, srcS, ok := lookup(m, sid)
		if !ok || id == "" {
			break
		}
		rootID, rootSrcM, rootSrcS = id, norm(srcM), srcS
		if srcM == "" || srcS == "" || (norm(srcM) == m && srcS == sid) {
			break
		}
		m, sid = norm(srcM), srcS
	}
	return rootID, rootSrcM, rootSrcS
}

// BuildPlanTaskScope derives the workflow scope and child increment for a task_plan or task_spawn start.
func BuildPlanTaskScope(ctx context.Context, todoID string, spawnedSubagent, retry, autoRetrying, hasLinkedAgents, childAlreadyCharged bool, lookup func(string) (string, string, bool)) (Scope, int) {
	extra, addChild := 0, 0
	if spawnedSubagent {
		extra = 1
		if !childAlreadyCharged {
			addChild = 1
		}
	}
	sc := BuildTodoScope(ctx, todoID, "", lookup, extra)
	if !spawnedSubagent && sc.Depth() > 0 && !retry && !autoRetrying && !hasLinkedAgents && !childAlreadyCharged {
		addChild = 1
	}
	return sc, addChild
}

// BuildAgentStartScope resolves the workflow scope, notice conversation, notice ref, and child count for agent_start.
// Caller workflow membership (callerTodoID / callerA2AID) always takes precedence over targetTodoID so a bounded
// worker cannot escape its parent workflow budget by targeting another to-do.
func BuildAgentStartScope(ctx context.Context, targetTodoID, callerTodoID, callerTodoOrigin, callerA2AID, self string, callerExempt bool, lookup func(string) (string, string, bool)) (Scope, string, string, int) {
	if callerTodoID != "" {
		orig := cmp.Or(callerTodoOrigin, self)
		return BuildTodoScope(ctx, callerTodoID, orig, lookup, 1), orig, callerTodoID, 1
	}
	if callerA2AID != "" {
		sc, addChild := BuildDispatchScope(ctx, "", "", callerA2AID, self, "", lookup)
		return sc, self, callerA2AID, addChild
	}
	if targetTodoID != "" {
		return BuildTodoScope(ctx, targetTodoID, self, lookup, 0), self, targetTodoID, 0
	}
	if !callerExempt {
		if sc, ok := ExplicitScopeFromContext(ctx); ok {
			return sc.Child(Limits{}), self, "", 1
		}
		if lin := rpc.CallerLineage(ctx); rpc.ValidLineageID(lin) {
			return NewScope(WorkflowIDForLineage(lin), ScopeLineage, lin, "", wireids.ConversationID(self)), self, "", 0
		}
	}
	return Scope{}, "", "", 0
}

// ReserveAndNotify attaches sc to ctx, reserves budget via c, and invokes onPaused when enforce mode pauses the workflow.
func ReserveAndNotify(ctx context.Context, c *Controller, sc Scope, conv, ref string, addAtt, addChild int, onPaused func(feedID, targetConv, ref string, pe *PausedError)) (context.Context, error) {
	if sc.WorkflowID() == "" {
		return ctx, nil
	}
	ctx = WithScope(ctx, sc)
	if _, err := c.Reserve(ctx, NewReservation(sc, 0, addAtt, addChild)); err != nil {
		if pe, ok := AsPaused(err); ok && pe.IsWorkflowPaused() && onPaused != nil {
			if target := cmp.Or(conv, string(pe.Snapshot().DTO().OriginConversation)); target != "" {
				onPaused(PauseNoticeFeedID(pe.WorkflowID(), pe.Snapshot().DTO().PausedAt), target, ref, pe)
			}
		}
		return ctx, err
	}
	return ctx, nil
}

// SessionUsageDelta builds a priced UsageDelta from raw per-session token counts for a single model.
func SessionUsageDelta(inTok, outTok, crTok, cwTok int64, model string, pricer func(string) *proto.ModelPrice) UsageDelta {
	return SessionUsageDeltaByModel(map[string]proto.UsageCounts{
		model: {Input: inTok, Output: outTok, CacheRead: crTok, CacheWrite: cwTok},
	}, pricer)
}

// SessionUsageDeltaByModel sums per-model token counts and prices each model independently.
func SessionUsageDeltaByModel(byModel map[string]proto.UsageCounts, pricer func(string) *proto.ModelPrice) UsageDelta {
	var inT, outT, crT, cwT int64
	var cost float64
	for model, c := range byModel {
		in, out, cr, cw := max(c.Input, 0), max(c.Output, 0), max(c.CacheRead, 0), max(c.CacheWrite, 0)
		if in == 0 && out == 0 && cr == 0 && cw == 0 {
			continue
		}
		inT = satAddInt64(inT, in)
		outT = satAddInt64(outT, out)
		crT = satAddInt64(crT, cr)
		cwT = satAddInt64(cwT, cw)
		if pricer != nil && model != "" {
			cost += spendcap.EstimateCostUSD(pricer(model), in, out, cr, cw, 0)
		}
	}
	return NewUsageDelta(inT, outT, crT, cwT, cost, 0)
}

// IsPauseCleared reports whether a workflow-budget-paused task is free to resume.
func IsPauseCleared(ctx context.Context, c *Controller, sc Scope) bool {
	if c == nil || c.Mode() != ModeEnforce || sc.WorkflowID() == "" {
		return true
	}
	snap, ok, err := c.Load(ctx, sc.WorkflowID())
	return err == nil && (!ok || snap.State() != StatePaused)
}
