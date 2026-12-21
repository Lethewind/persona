package db

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestWorkflowBudgetReserveNestedInheritanceAndNarrowing(t *testing.T) {
	d, ctx := open(t), context.Background()
	wf := assistantwire.WorkflowID("todo:root-1")
	rootScope := WorkflowBudgetScope{
		WorkflowID: wf, LineageID: rpc.LineageID("lin-1"), RootTodoID: wireids.TodoID("root-1"),
		OriginConversation: wireids.ConversationID("conv-1"), ScopeKind: assistantwire.BudgetScopeTodoTree,
		Policy: assistantwire.WorkflowBudgetPolicy{
			Mode: assistantwire.BudgetModeEnforce, MaxTokens: 1000, MaxCostUSD: 10,
			DefaultDeadlineSeconds: 3600, MaxAttempts: 10, MaxDepth: 2, MaxChildren: 2,
		},
	}

	// Root dispatch at depth 0 succeeds.
	r0, err := d.ReserveWorkflowBudget(ctx, WorkflowBudgetReserveParams{Scope: rootScope, ReserveTokens: 200, AddAttempts: 1})
	if err != nil || !r0.Allowed || r0.Snapshot.ReservedTokens != 200 || r0.Snapshot.AttemptsUsed != 1 {
		t.Fatalf("root reserve: res=%+v err=%v", r0, err)
	}

	// Child at depth 1 spawns 1 child with tighter token ceiling (500): 200 + 250 = 450 <= 500 -> allowed.
	r1, err := d.ReserveWorkflowBudget(ctx, WorkflowBudgetReserveParams{
		Scope: rootScope, HasOverride: true, Override: assistantwire.WorkflowBudgetPolicy{MaxTokens: 500, MaxDepth: 99},
		ReserveTokens: 250, AddAttempts: 1, Depth: 1, AddChildren: 1,
	})
	if err != nil || !r1.Allowed || r1.Snapshot.ReservedTokens != 450 || r1.Snapshot.ChildrenSpawned != 1 {
		t.Fatalf("child 1 reserve: res=%+v err=%v", r1, err)
	}

	// Child tries to reserve 100 more under tighter 500 cap (450 + 100 > 500):
	// child-override-only breach rejects ONLY this child without pausing the shared parent workflow!
	rFail, err := d.ReserveWorkflowBudget(ctx, WorkflowBudgetReserveParams{
		Scope: rootScope, HasOverride: true, Override: assistantwire.WorkflowBudgetPolicy{MaxTokens: 500},
		ReserveTokens: 100, AddAttempts: 1, Depth: 1, AddChildren: 1,
	})
	if err != nil || rFail.Allowed || rFail.JustPaused || rFail.BreachedDimension != assistantwire.BudgetDimTokens || rFail.Reason == "" {
		t.Fatalf("tight child breach must reject child only: res=%+v err=%v", rFail, err)
	}
	if rFail.Snapshot.State != assistantwire.BudgetStateActive || rFail.Snapshot.ReservedTokens != 450 || rFail.Snapshot.AttemptsUsed != 2 || rFail.Snapshot.ChildrenSpawned != 1 {
		t.Fatalf("child-only reject must keep root active and counts unchanged: %+v", rFail.Snapshot)
	}
	// Parent/sibling without tighter override continues unaffected (450 + 150 = 600 <= root 1000).
	rSib, err := d.ReserveWorkflowBudget(ctx, WorkflowBudgetReserveParams{Scope: rootScope, ReserveTokens: 150, AddAttempts: 1})
	if err != nil || !rSib.Allowed || rSib.Snapshot.ReservedTokens != 600 || rSib.Snapshot.State != assistantwire.BudgetStateActive {
		t.Fatalf("sibling reserve after child-only reject: res=%+v err=%v", rSib, err)
	}

	// Grandchild trying to widen MaxDepth=99 hits root MaxDepth=2 -> pauses the shared workflow.
	rDepth, err := d.ReserveWorkflowBudget(ctx, WorkflowBudgetReserveParams{
		Scope: rootScope, HasOverride: true, Override: assistantwire.WorkflowBudgetPolicy{MaxDepth: 99, MaxTokens: 99999},
		AddAttempts: 1, Depth: 3, AddChildren: 1,
	})
	if err != nil || rDepth.Allowed || !rDepth.JustPaused || rDepth.BreachedDimension != assistantwire.BudgetDimDepth || rDepth.Snapshot.State != assistantwire.BudgetStatePaused {
		t.Fatalf("depth narrowing check: res=%+v err=%v", rDepth, err)
	}

	// Resume and spawn 2nd child at depth 2 -> allowed; 3rd child exceeds MaxChildren=2 -> paused on children.
	if _, ok, err := d.ResumeWorkflowBudget(ctx, wf, assistantwire.WorkflowBudgetResumeRequest{}); err != nil || !ok {
		t.Fatalf("resume 2: ok=%v err=%v", ok, err)
	}
	r2, err := d.ReserveWorkflowBudget(ctx, WorkflowBudgetReserveParams{Scope: rootScope, AddAttempts: 1, Depth: 2, AddChildren: 1})
	if err != nil || !r2.Allowed || r2.Snapshot.ChildrenSpawned != 2 || r2.Snapshot.MaxDepthSeen != 2 {
		t.Fatalf("child 2 reserve: res=%+v err=%v", r2, err)
	}
	r3, err := d.ReserveWorkflowBudget(ctx, WorkflowBudgetReserveParams{Scope: rootScope, AddAttempts: 1, Depth: 2, AddChildren: 1})
	if err != nil || r3.Allowed || r3.BreachedDimension != assistantwire.BudgetDimChildren || r3.Snapshot.ChildrenSpawned != 2 {
		t.Fatalf("child 3 overflow: res=%+v err=%v", r3, err)
	}
}

func TestWorkflowBudgetConcurrentReserve16GoroutinesNoOvershoot(t *testing.T) {
	d, ctx := open(t), context.Background()
	other := connectTestDB(t)
	wf := assistantwire.WorkflowID("lin:race-16")
	scope := WorkflowBudgetScope{
		WorkflowID: wf, ScopeKind: assistantwire.BudgetScopeLineage,
		Policy: assistantwire.WorkflowBudgetPolicy{
			Mode: assistantwire.BudgetModeEnforce, MaxTokens: 1000, MaxAttempts: 10,
		},
	}

	const goroutines = 16
	var allowed, rejected, justPaused atomic.Int32
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range goroutines {
		wg.Add(1)
		pool := d
		if i%2 == 1 {
			pool = other
		}
		go func(p *DB) {
			defer wg.Done()
			<-start
			res, err := p.ReserveWorkflowBudget(ctx, WorkflowBudgetReserveParams{
				Scope: scope, ReserveTokens: 100, AddAttempts: 1,
			})
			if err != nil {
				t.Errorf("ReserveWorkflowBudget: %v", err)
				return
			}
			if res.Allowed {
				allowed.Add(1)
			} else {
				rejected.Add(1)
				if res.JustPaused {
					justPaused.Add(1)
				}
			}
		}(pool)
	}
	close(start)
	wg.Wait()

	if allowed.Load() != 10 || rejected.Load() != 6 || justPaused.Load() != 1 {
		t.Fatalf("race counts: allowed=%d rejected=%d justPaused=%d, want 10/6/1",
			allowed.Load(), rejected.Load(), justPaused.Load())
	}
	snap, ok, err := d.LoadWorkflowBudget(ctx, wf)
	if err != nil || !ok {
		t.Fatalf("LoadWorkflowBudget: ok=%v err=%v", ok, err)
	}
	if snap.ReservedTokens != 1000 || snap.AttemptsUsed != 10 || snap.State != assistantwire.BudgetStatePaused {
		t.Fatalf("overshoot or bad state after 16-way race: %+v", snap)
	}
}

func TestWorkflowBudgetWatermarkDedupAndRestartNonReset(t *testing.T) {
	d, ctx := open(t), context.Background()
	wf := assistantwire.WorkflowID("todo:wm-1")
	scope := WorkflowBudgetScope{
		WorkflowID: wf, ScopeKind: assistantwire.BudgetScopeTodoTree,
		Policy: assistantwire.WorkflowBudgetPolicy{Mode: assistantwire.BudgetModeEnforce, MaxTokens: 5000},
	}
	m, s := wireids.MachineID("mac-1"), wireids.SessionID("sess-1")

	// Live node stream reports two incremental deltas (+500, +300 = 800).
	if r, err := d.ReconcileWorkflowSessionUsage(ctx, WorkflowUsageParams{Scope: scope, Source: "node_session", MachineID: m, SessionID: s, Incremental: true, InputTokens: 300, OutputTokens: 200, CostMicroUSD: 1000}); err != nil || r.AppliedTokens != 500 {
		t.Fatalf("node delta 1: res=%+v err=%v", r, err)
	}
	if r, err := d.ReconcileWorkflowSessionUsage(ctx, WorkflowUsageParams{Scope: scope, Source: "node_session", MachineID: m, SessionID: s, Incremental: true, InputTokens: 200, OutputTokens: 100, CostMicroUSD: 600}); err != nil || r.AppliedTokens != 300 || r.Snapshot.TotalTokens != 800 {
		t.Fatalf("node delta 2: res=%+v err=%v", r, err)
	}

	// Turn-end transcript reports cumulative 1000 -> only +200 net delta applied.
	if r, err := d.ReconcileWorkflowSessionUsage(ctx, WorkflowUsageParams{Scope: scope, Source: "transcript_session", MachineID: m, SessionID: s, InputTokens: 600, OutputTokens: 400, CostMicroUSD: 2000}); err != nil || r.AppliedTokens != 200 || r.Snapshot.TotalTokens != 1000 {
		t.Fatalf("transcript reconcile: res=%+v err=%v", r, err)
	}

	// Delayed node delta (+200 bringing node wm to 1000) -> 0 net delta (no double counting).
	if r, err := d.ReconcileWorkflowSessionUsage(ctx, WorkflowUsageParams{Scope: scope, Source: "node_session", MachineID: m, SessionID: s, Incremental: true, InputTokens: 100, OutputTokens: 100, CostMicroUSD: 400}); err != nil || r.AppliedTokens != 0 || r.Snapshot.TotalTokens != 1000 {
		t.Fatalf("delayed node delta must add 0: res=%+v err=%v", r, err)
	}

	// Simulate Manager restart with a fresh pool: transcript replay (1000) and crashed-node lower report (300) both add 0.
	restarted := connectTestDB(t)
	if r, err := restarted.ReconcileWorkflowSessionUsage(ctx, WorkflowUsageParams{Scope: scope, Source: "transcript_session", MachineID: m, SessionID: s, InputTokens: 600, OutputTokens: 400, CostMicroUSD: 2000}); err != nil || r.AppliedTokens != 0 || r.Snapshot.TotalTokens != 1000 {
		t.Fatalf("post-restart transcript replay must add 0: res=%+v err=%v", r, err)
	}
	if r, err := restarted.ReconcileWorkflowSessionUsage(ctx, WorkflowUsageParams{Scope: scope, Source: "node_session", MachineID: m, SessionID: s, InputTokens: 200, OutputTokens: 100, CostMicroUSD: 500}); err != nil || r.AppliedTokens != 0 || r.Snapshot.TotalTokens != 1000 {
		t.Fatalf("lower cumulative replay must add 0: res=%+v err=%v", r, err)
	}

	// Next turn after model switch adds +400 -> total becomes 1400; transcript matching 1400 adds 0.
	if r, err := restarted.ReconcileWorkflowSessionUsage(ctx, WorkflowUsageParams{Scope: scope, Source: "node_session", MachineID: m, SessionID: s, Incremental: true, InputTokens: 250, OutputTokens: 150, CostMicroUSD: 800}); err != nil || r.AppliedTokens != 400 || r.Snapshot.TotalTokens != 1400 {
		t.Fatalf("turn 2 node delta: res=%+v err=%v", r, err)
	}
	// Multi-turn incremental transcript_session when node_session is absent or rolls off:
	// Turn 1 (1000) + Turn 2 (600, smaller than Turn 1) -> accumulates to 1600, and matching node_session adds 0.
	m2, s2 := wireids.MachineID("mac-2"), wireids.SessionID("sess-2")
	if r, err := restarted.ReconcileWorkflowSessionUsage(ctx, WorkflowUsageParams{Scope: scope, Source: "transcript_session", MachineID: m2, SessionID: s2, Incremental: true, InputTokens: 700, OutputTokens: 300, CostMicroUSD: 1000}); err != nil || r.AppliedTokens != 1000 || r.Snapshot.TotalTokens != 2400 {
		t.Fatalf("transcript turn 1: res=%+v err=%v", r, err)
	}
	if r, err := restarted.ReconcileWorkflowSessionUsage(ctx, WorkflowUsageParams{Scope: scope, Source: "transcript_session", MachineID: m2, SessionID: s2, Incremental: true, InputTokens: 400, OutputTokens: 200, CostMicroUSD: 600}); err != nil || r.AppliedTokens != 600 || r.Snapshot.TotalTokens != 3000 {
		t.Fatalf("transcript turn 2 (smaller than turn 1) must still accumulate: res=%+v err=%v", r, err)
	}
	if r, err := restarted.ReconcileWorkflowSessionUsage(ctx, WorkflowUsageParams{Scope: scope, Source: "node_session", MachineID: m2, SessionID: s2, Incremental: false, InputTokens: 1100, OutputTokens: 500, CostMicroUSD: 1600}); err != nil || r.AppliedTokens != 0 || r.Snapshot.TotalTokens != 3000 {
		t.Fatalf("matching node_session rolling total must add 0: res=%+v err=%v", r, err)
	}
}

func TestWorkflowBudgetShadowEnforceResumeAndWriterLeaseFence(t *testing.T) {
	d, ctx := open(t), context.Background()

	// Shadow mode allows breaches across all dimensions without setting paused.
	past := time.Now().UTC().Add(-time.Minute)
	shScope := WorkflowBudgetScope{
		WorkflowID: "lin:shadow-all", ScopeKind: assistantwire.BudgetScopeLineage, DeadlineAt: past,
		Policy: assistantwire.WorkflowBudgetPolicy{Mode: assistantwire.BudgetModeShadow, MaxTokens: 10, MaxCostUSD: 0.01, MaxAttempts: 1, MaxDepth: 1, MaxChildren: 1},
	}
	rSh, err := d.ReserveWorkflowBudget(ctx, WorkflowBudgetReserveParams{Scope: shScope, ReserveTokens: 50, AddAttempts: 2, Depth: 3, AddChildren: 2})
	if err != nil || !rSh.Allowed || !rSh.ShadowBreached || rSh.Snapshot.State != assistantwire.BudgetStateActive || rSh.Snapshot.ShadowBreachCount != 1 {
		t.Fatalf("shadow breach: res=%+v err=%v", rSh, err)
	}

	// Enforce mode pauses on usage breach, Resume bumps limits while preserving cumulative counters.
	enfScope := WorkflowBudgetScope{
		WorkflowID: "lin:enf-resume", ScopeKind: assistantwire.BudgetScopeLineage,
		Policy: assistantwire.WorkflowBudgetPolicy{Mode: assistantwire.BudgetModeEnforce, MaxTokens: 500, MaxAttempts: 2},
	}
	if _, err := d.ReserveWorkflowBudget(ctx, WorkflowBudgetReserveParams{Scope: enfScope, ReserveTokens: 200, AddAttempts: 1}); err != nil {
		t.Fatalf("reserve: %v", err)
	}
	uRes, err := d.RecordWorkflowUsage(ctx, WorkflowUsageParams{Scope: enfScope, InputTokens: 400, OutputTokens: 200, CostMicroUSD: 500})
	if err != nil || !uRes.JustPaused || uRes.Snapshot.State != assistantwire.BudgetStatePaused || uRes.Snapshot.ReservedTokens != 0 || uRes.Snapshot.TotalTokens != 600 {
		t.Fatalf("usage pause: res=%+v err=%v", uRes, err)
	}
	// Resume uses GREATEST(max_tokens, total_tokens+reserved_tokens) + AddTokens (GREATEST(500,600)+500 = 1100).
	resumed, ok, err := d.ResumeWorkflowBudget(ctx, enfScope.WorkflowID, assistantwire.WorkflowBudgetResumeRequest{AddTokens: 500, AddAttempts: 3, AddDepth: 2, ExtendDeadlineSeconds: 600})
	if err != nil || !ok || resumed.State != assistantwire.BudgetStateActive || resumed.MaxTokens != 1100 || resumed.MaxAttempts != 5 || resumed.TotalTokens != 600 || resumed.AttemptsUsed != 1 {
		t.Fatalf("resume must bump limits with GREATEST and preserve cumulative usage: ok=%v snap=%+v err=%v", ok, resumed, err)
	}
	// Unknown workflow returns found=false, err=nil; completed workflow returns ErrWorkflowBudgetCompleted.
	if _, found, err := d.ResumeWorkflowBudget(ctx, "lin:does-not-exist", assistantwire.WorkflowBudgetResumeRequest{}); err != nil || found {
		t.Fatalf("unknown resume: found=%v err=%v, want false/nil", found, err)
	}
	compScope := WorkflowBudgetScope{
		WorkflowID: "lin:enf-completed", ScopeKind: assistantwire.BudgetScopeLineage,
		Policy: assistantwire.WorkflowBudgetPolicy{Mode: assistantwire.BudgetModeEnforce, MaxTokens: 500, MaxDepth: 2},
	}
	if _, err := d.ReserveWorkflowBudget(ctx, WorkflowBudgetReserveParams{Scope: compScope, AddAttempts: 1, Depth: 2}); err != nil {
		t.Fatalf("seed completed scope: %v", err)
	}
	// Bump depth cap via AddDepth before marking completed.
	if bDepth, ok, err := d.ResumeWorkflowBudget(ctx, compScope.WorkflowID, assistantwire.WorkflowBudgetResumeRequest{AddDepth: 2}); err != nil || !ok || bDepth.MaxDepth != 4 {
		t.Fatalf("resume AddDepth: ok=%v max_depth=%d err=%v, want 4", ok, bDepth.MaxDepth, err)
	}
	if _, err := d.pool.Exec(ctx, `UPDATE workflow_budgets SET state='completed' WHERE workflow_id=$1`, string(compScope.WorkflowID)); err != nil {
		t.Fatalf("mark completed: %v", err)
	}
	if _, found, err := d.ResumeWorkflowBudget(ctx, compScope.WorkflowID, assistantwire.WorkflowBudgetResumeRequest{AddTokens: 100}); !found || !errors.Is(err, ErrWorkflowBudgetCompleted) {
		t.Fatalf("completed resume: found=%v err=%v, want true/ErrWorkflowBudgetCompleted", found, err)
	}
	if rNext, err := d.ReserveWorkflowBudget(ctx, WorkflowBudgetReserveParams{Scope: enfScope, ReserveTokens: 200, AddAttempts: 1}); err != nil || !rNext.Allowed || rNext.Snapshot.AttemptsUsed != 2 {
		t.Fatalf("post-resume reserve: res=%+v err=%v", rNext, err)
	}
	listed, err := d.ListWorkflowBudgets(ctx, assistantwire.BudgetStateActive, 10)
	if err != nil || len(listed) < 2 {
		t.Fatalf("ListWorkflowBudgets(active): len=%d err=%v", len(listed), err)
	}

	// Writer lease fencing: losing the lease must reject budget and spendcap writes.
	l1, err := d.AcquireManagerWriterLease(ctx, "mgr-a", 10*time.Second)
	if err != nil || l1 == nil {
		t.Fatalf("acquire lease: %v", err)
	}
	d.SetWriterLease(l1)
	if _, err := d.TakeoverManagerWriterLease(ctx, "mgr-b", 10*time.Second); err != nil {
		t.Fatalf("takeover lease: %v", err)
	}
	if _, err := d.ReserveWorkflowBudget(ctx, WorkflowBudgetReserveParams{Scope: enfScope, AddAttempts: 1}); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("fenced reserve err = %v, want ErrWriterLeaseLost", err)
	}
	if err := d.UpsertSpendCapWindow(ctx, assistantwire.SpendingCapWindowUsage{
		Window: assistantwire.SpendingCapWindowDaily, PeriodStart: time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC),
		ResetsAt: time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC), Calls: 1,
	}); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("fenced spendcap upsert err = %v, want ErrWriterLeaseLost", err)
	}
}

func TestSpendCapWindowsRestartPersistenceAndReset(t *testing.T) {
	d, ctx := open(t), context.Background()
	start := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 1)
	notified := start.Add(2 * time.Hour)
	in := assistantwire.SpendingCapWindowUsage{
		Window: assistantwire.SpendingCapWindowDaily, PeriodStart: start, ResetsAt: end,
		Calls: 7, ModelCalls: 5, AgentRuns: 2, InputTokens: 1000, OutputTokens: 500, TotalTokens: 1500,
		EstimatedCostUSD: 12.3456, Breached: true, BreachMetric: assistantwire.SpendingCapMetricCostUSD,
		OwnerNotified: true, OwnerNotifiedAt: &notified,
	}
	if err := d.UpsertSpendCapWindow(ctx, in); err != nil {
		t.Fatalf("UpsertSpendCapWindow: %v", err)
	}

	restarted := connectTestDB(t)
	got, upd, ok, err := restarted.LoadSpendCapWindow(ctx, assistantwire.SpendingCapWindowDaily, start)
	if err != nil || !ok || upd.IsZero() {
		t.Fatalf("LoadSpendCapWindow: ok=%v upd=%v err=%v", ok, upd, err)
	}
	if got.Calls != 7 || got.TotalTokens != 1500 || got.EstimatedCostUSD != 12.3456 || !got.Breached || !got.OwnerNotified || got.OwnerNotifiedAt == nil || !got.OwnerNotifiedAt.Equal(notified) {
		t.Fatalf("persisted window mismatch: %+v", got)
	}

	// Explicit reset overwrites window back to zero across restarts.
	if err := restarted.UpsertSpendCapWindow(ctx, assistantwire.SpendingCapWindowUsage{Window: assistantwire.SpendingCapWindowDaily, PeriodStart: start, ResetsAt: end}); err != nil {
		t.Fatalf("reset upsert: %v", err)
	}
	got2, _, ok, err := d.LoadSpendCapWindow(ctx, assistantwire.SpendingCapWindowDaily, start)
	if err != nil || !ok || got2.Calls != 0 || got2.EstimatedCostUSD != 0 || got2.Breached {
		t.Fatalf("after reset: ok=%v got=%+v err=%v", ok, got2, err)
	}
}

func TestWorkflowBudgetDualSourceWatermarkNoSwallowedTokens(t *testing.T) {
	d, ctx := open(t), context.Background()
	wf := assistantwire.WorkflowID("todo:wm-split")
	scope := WorkflowBudgetScope{
		WorkflowID: wf, ScopeKind: assistantwire.BudgetScopeTodoTree,
		Policy: assistantwire.WorkflowBudgetPolicy{Mode: assistantwire.BudgetModeEnforce, MaxTokens: 5000},
	}
	m, s := wireids.MachineID("mac-1"), wireids.SessionID("sess-split")

	// Turn 1 node incremental (100, 50, 0, 0) -> 150.
	if r, err := d.ReconcileWorkflowSessionUsage(ctx, WorkflowUsageParams{Scope: scope, Source: "node_session", MachineID: m, SessionID: s, Incremental: true, InputTokens: 100, OutputTokens: 50}); err != nil || r.Snapshot.TotalTokens != 150 {
		t.Fatalf("turn 1 node: res=%+v err=%v", r, err)
	}
	// Turn 1 transcript adds cache_read=20 -> cumulative (100, 50, 20, 0) -> total 170 (+20).
	if r, err := d.ReconcileWorkflowSessionUsage(ctx, WorkflowUsageParams{Scope: scope, Source: "transcript_session", MachineID: m, SessionID: s, InputTokens: 100, OutputTokens: 50, CacheReadTokens: 20}); err != nil || r.AppliedTokens != 20 || r.Snapshot.TotalTokens != 170 {
		t.Fatalf("turn 1 transcript: res=%+v err=%v", r, err)
	}
	// Turn 2 node incremental (30, 10, 0, 0) -> MUST apply all 40 tokens to reach 210 (not 190!).
	if r, err := d.ReconcileWorkflowSessionUsage(ctx, WorkflowUsageParams{Scope: scope, Source: "node_session", MachineID: m, SessionID: s, Incremental: true, InputTokens: 30, OutputTokens: 10}); err != nil || r.AppliedTokens != 40 || r.Snapshot.TotalTokens != 210 {
		t.Fatalf("turn 2 node must not swallow tokens: res=%+v err=%v", r, err)
	}
	// Turn 2 transcript matching (130, 60, 20, 0) -> 0 net delta, total stays 210.
	if r, err := d.ReconcileWorkflowSessionUsage(ctx, WorkflowUsageParams{Scope: scope, Source: "transcript_session", MachineID: m, SessionID: s, InputTokens: 130, OutputTokens: 60, CacheReadTokens: 20}); err != nil || r.AppliedTokens != 0 || r.Snapshot.TotalTokens != 210 {
		t.Fatalf("turn 2 transcript dedup: res=%+v err=%v", r, err)
	}
}

func TestWorkflowBudgetZeroDeltaReleaseAndExplicitRelease(t *testing.T) {
	d, ctx := open(t), context.Background()
	wf := assistantwire.WorkflowID("todo:rel-1")
	scope := WorkflowBudgetScope{
		WorkflowID: wf, ScopeKind: assistantwire.BudgetScopeTodoTree,
		Policy: assistantwire.WorkflowBudgetPolicy{Mode: assistantwire.BudgetModeEnforce, MaxTokens: 1000},
	}
	m, s := wireids.MachineID("mac-1"), wireids.SessionID("sess-rel")

	if r, err := d.ReserveWorkflowBudget(ctx, WorkflowBudgetReserveParams{Scope: scope, ReserveTokens: 500, AddAttempts: 1}); err != nil || r.Snapshot.ReservedTokens != 500 {
		t.Fatalf("reserve: res=%+v err=%v", r, err)
	}
	if r, err := d.ReconcileWorkflowSessionUsage(ctx, WorkflowUsageParams{Scope: scope, Source: "node_session", MachineID: m, SessionID: s, Incremental: true, InputTokens: 200, OutputTokens: 100}); err != nil || r.Snapshot.ReservedTokens != 200 {
		t.Fatalf("node usage: res=%+v err=%v", r, err)
	}
	// Transcript replay produces 0 net usage delta, but carries ReleaseTokens=150 -> MUST release without skipping!
	if r, err := d.ReconcileWorkflowSessionUsage(ctx, WorkflowUsageParams{Scope: scope, Source: "transcript_session", MachineID: m, SessionID: s, InputTokens: 200, OutputTokens: 100, ReleaseTokens: 150}); err != nil || !r.Allowed || r.Snapshot.ReservedTokens != 50 {
		t.Fatalf("zero-delta watermark release: res=%+v err=%v", r, err)
	}
	// Explicit ReleaseWorkflowReservation clears remaining 50 tokens without triggering breaches.
	snap, ok, err := d.ReleaseWorkflowReservation(ctx, wf, 50)
	if err != nil || !ok || snap.ReservedTokens != 0 || snap.State != assistantwire.BudgetStateActive {
		t.Fatalf("ReleaseWorkflowReservation: ok=%v snap=%+v err=%v", ok, snap, err)
	}

	// Shadow workflow already over ceiling: pure release must NOT increment shadow_breach_count.
	shWF := assistantwire.WorkflowID("lin:rel-shadow")
	shScope := WorkflowBudgetScope{
		WorkflowID: shWF, ScopeKind: assistantwire.BudgetScopeLineage,
		Policy: assistantwire.WorkflowBudgetPolicy{Mode: assistantwire.BudgetModeShadow, MaxTokens: 100},
	}
	if r, err := d.ReserveWorkflowBudget(ctx, WorkflowBudgetReserveParams{Scope: shScope, ReserveTokens: 200}); err != nil || r.Snapshot.ShadowBreachCount != 1 {
		t.Fatalf("shadow reserve: res=%+v err=%v", r, err)
	}
	if r, err := d.RecordWorkflowUsage(ctx, WorkflowUsageParams{Scope: shScope, ReleaseTokens: 100}); err != nil || !r.Allowed || r.ShadowBreached || r.Snapshot.ReservedTokens != 100 || r.Snapshot.ShadowBreachCount != 1 {
		t.Fatalf("pure release must not bump shadow_breach_count: res=%+v err=%v", r, err)
	}
	// Zero-op RecordWorkflowUsage returns Allowed=true.
	if r, err := d.RecordWorkflowUsage(ctx, WorkflowUsageParams{Scope: shScope}); err != nil || !r.Allowed {
		t.Fatalf("zero-op usage: res=%+v err=%v", r, err)
	}
}

func TestWorkflowBudgetChildRelativeDeadlineUncappedAndCompletedResume(t *testing.T) {
	d, ctx := open(t), context.Background()
	wf := assistantwire.WorkflowID("todo:rel-dead")
	scope := WorkflowBudgetScope{
		WorkflowID: wf, ScopeKind: assistantwire.BudgetScopeTodoTree,
		Policy: assistantwire.WorkflowBudgetPolicy{Mode: assistantwire.BudgetModeEnforce, MaxTokens: 5000, DefaultDeadlineSeconds: 3600},
	}
	if _, err := d.ReserveWorkflowBudget(ctx, WorkflowBudgetReserveParams{Scope: scope, AddAttempts: 1}); err != nil {
		t.Fatalf("root reserve: %v", err)
	}
	// Backdate created_at by 2h while deadline_at remains 1h in the future.
	if _, err := d.pool.Exec(ctx, `UPDATE workflow_budgets SET created_at=created_at - interval '2 hours' WHERE workflow_id=$1`, string(wf)); err != nil {
		t.Fatalf("backdate created_at: %v", err)
	}
	// Child with DefaultDeadlineSeconds=60 must anchor to dbNow+60s (NOT created_at+60s which is expired!).
	rChild, err := d.ReserveWorkflowBudget(ctx, WorkflowBudgetReserveParams{
		Scope: scope, HasOverride: true, Override: assistantwire.WorkflowBudgetPolicy{DefaultDeadlineSeconds: 60}, AddAttempts: 1, Depth: 1,
	})
	if err != nil || !rChild.Allowed {
		t.Fatalf("child relative deadline should anchor to dbNow: res=%+v err=%v", rChild, err)
	}
	// Child with expired explicit OverrideDeadline rejects only the child, keeping root active.
	rExp, err := d.ReserveWorkflowBudget(ctx, WorkflowBudgetReserveParams{
		Scope: scope, HasOverride: true, OverrideDeadline: time.Now().UTC().Add(-time.Second), AddAttempts: 1, Depth: 1,
	})
	if err != nil || rExp.Allowed || rExp.JustPaused || rExp.BreachedDimension != assistantwire.BudgetDimDeadline || rExp.Snapshot.State != assistantwire.BudgetStateActive {
		t.Fatalf("expired child override must reject child only: res=%+v err=%v", rExp, err)
	}

	// Uncapped workflow (deadline_at IS NULL): Resume with ExtendDeadlineSeconds must NOT invent a deadline.
	uncapped := WorkflowBudgetScope{
		WorkflowID: "lin:uncapped", ScopeKind: assistantwire.BudgetScopeLineage,
		Policy: assistantwire.WorkflowBudgetPolicy{Mode: assistantwire.BudgetModeEnforce, MaxTokens: 100},
	}
	if _, err := d.ReserveWorkflowBudget(ctx, WorkflowBudgetReserveParams{Scope: uncapped, ReserveTokens: 150}); err != nil {
		t.Fatalf("uncapped pause: %v", err)
	}
	resumed, ok, err := d.ResumeWorkflowBudget(ctx, uncapped.WorkflowID, assistantwire.WorkflowBudgetResumeRequest{AddTokens: 200, ExtendDeadlineSeconds: 600})
	if err != nil || !ok || !resumed.DeadlineAt.IsZero() {
		t.Fatalf("resume must not invent deadline on uncapped workflow: ok=%v snap=%+v err=%v", ok, resumed, err)
	}

	// Completed workflow must NOT be resurrected by ResumeWorkflowBudget.
	if _, err := d.pool.Exec(ctx, `UPDATE workflow_budgets SET state='completed' WHERE workflow_id=$1`, string(uncapped.WorkflowID)); err != nil {
		t.Fatalf("mark completed: %v", err)
	}
	if snap, ok, err := d.ResumeWorkflowBudget(ctx, uncapped.WorkflowID, assistantwire.WorkflowBudgetResumeRequest{AddTokens: 100}); !ok || !errors.Is(err, ErrWorkflowBudgetCompleted) || snap.State != assistantwire.BudgetStateCompleted {
		t.Fatalf("completed workflow must return ErrWorkflowBudgetCompleted without resurrecting: ok=%v state=%q err=%v", ok, snap.State, err)
	}
}
