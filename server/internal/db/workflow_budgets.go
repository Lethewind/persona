package db

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

const maxBudgetCostUSD = 1e9

// ErrWorkflowBudgetCompleted is returned when attempting to resume a completed workflow budget.
var ErrWorkflowBudgetCompleted = errors.New("workflow budget is completed")

type WorkflowBudgetScope struct {
	WorkflowID         assistantwire.WorkflowID
	LineageID          rpc.LineageID
	RootTodoID         wireids.TodoID
	OriginConversation wireids.ConversationID
	ScopeKind          assistantwire.BudgetScopeKind
	Policy             assistantwire.WorkflowBudgetPolicy
	DeadlineAt         time.Time
}

type WorkflowBudgetReserveParams struct {
	Scope                           WorkflowBudgetScope
	Override                        assistantwire.WorkflowBudgetPolicy
	OverrideDeadline                time.Time
	HasOverride                     bool
	ReserveTokens                   int64
	AddAttempts, Depth, AddChildren int
}

type WorkflowUsageParams struct {
	Scope                                                                                     WorkflowBudgetScope
	Source                                                                                    string
	MachineID                                                                                 wireids.MachineID
	SessionID                                                                                 wireids.SessionID
	Incremental                                                                               bool
	InputTokens, OutputTokens, CacheReadTokens, CacheWriteTokens, CostMicroUSD, ReleaseTokens int64
}

type WorkflowBudgetResult struct {
	Allowed, ShadowBreached, JustPaused bool
	AppliedTokens, AppliedCostMicroUSD  int64
	BreachedDimension                   assistantwire.BudgetDimension
	Reason                              string
	Snapshot                            assistantwire.WorkflowBudgetSnapshot
}

type scannedBudget struct {
	snap                assistantwire.WorkflowBudgetSnapshot
	maxMicro, costMicro int64
	dbNow               time.Time
}

const budgetCols = `workflow_id,lineage_id,root_todo_id,origin_conversation,scope_kind,state,paused_dimension,paused_reason,paused_at,pause_notice_sent,max_tokens,max_cost_microusd,deadline_at,max_attempts,max_depth,max_children,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens,total_tokens,reserved_tokens,cost_microusd,attempts_used,max_depth_seen,children_spawned,shadow_breach_count,shadow_last_dimension,shadow_last_at,revision,created_at,updated_at,clock_timestamp()`

func (d *DB) budgetTx(ctx context.Context, fn func(pgx.Tx) error) error {
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := d.checkWriterLeaseTx(ctx, tx, d.writerLease.Load()); err != nil {
			return err
		}
		return fn(tx)
	})
}

func usdMicro(usd float64) int64 {
	if math.IsNaN(usd) || math.IsInf(usd, 0) || usd <= 0 {
		return 0
	}
	return int64(math.Round(min(usd, maxBudgetCostUSD) * 1e6))
}

func nullUTC(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UTC()
}

func narrowPos(a, b int64) int64 {
	if a > 0 && b > 0 {
		return min(a, b)
	}
	return max(a, b, 0)
}

func clampLen(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes])
}

func scanBudget(row pgx.Row) (scannedBudget, error) {
	var b scannedBudget
	var pausedAt, deadAt, shadowAt sql.NullTime
	s := &b.snap
	if err := row.Scan(&s.WorkflowID, &s.LineageID, &s.RootTodoID, &s.OriginConversation, &s.ScopeKind, &s.State, &s.PausedDimension, &s.PausedReason, &pausedAt, &s.PauseNoticeSent, &s.MaxTokens, &b.maxMicro, &deadAt, &s.MaxAttempts, &s.MaxDepth, &s.MaxChildren, &s.InputTokens, &s.OutputTokens, &s.CacheReadTokens, &s.CacheWriteTokens, &s.TotalTokens, &s.ReservedTokens, &b.costMicro, &s.AttemptsUsed, &s.MaxDepthSeen, &s.ChildrenSpawned, &s.ShadowBreachCount, &s.ShadowLastDimension, &shadowAt, &s.Revision, &s.CreatedAt, &s.UpdatedAt, &b.dbNow); err != nil {
		return scannedBudget{}, err
	}
	s.MaxCostUSD, s.EstimatedCostUSD = float64(b.maxMicro)/1e6, float64(b.costMicro)/1e6
	if pausedAt.Valid {
		s.PausedAt = pausedAt.Time.UTC()
	}
	if deadAt.Valid {
		s.DeadlineAt = deadAt.Time.UTC()
	}
	if shadowAt.Valid {
		s.ShadowLastAt = shadowAt.Time.UTC()
	}
	s.CreatedAt, s.UpdatedAt, b.dbNow = s.CreatedAt.UTC(), s.UpdatedAt.UTC(), b.dbNow.UTC()
	return b, nil
}

func ensureBudgetForUpdateTx(ctx context.Context, tx pgx.Tx, sc WorkflowBudgetScope) (scannedBudget, error) {
	if sc.WorkflowID == "" {
		return scannedBudget{}, errors.New("workflow_id is required")
	}
	p := sc.Policy
	if _, err := tx.Exec(ctx, `INSERT INTO workflow_budgets (workflow_id,lineage_id,root_todo_id,origin_conversation,scope_kind,max_tokens,max_cost_microusd,deadline_at,max_attempts,max_depth,max_children) VALUES ($1,$2,$3,$4,$5,$6,$7,CASE WHEN $8::timestamptz IS NOT NULL THEN $8::timestamptz WHEN $9::bigint>0 THEN clock_timestamp()+($9::bigint*interval '1 second') ELSE NULL END,$10,$11,$12) ON CONFLICT (workflow_id) DO NOTHING`,
		clampLen(string(sc.WorkflowID), 128), clampLen(string(sc.LineageID), 128), clampLen(string(sc.RootTodoID), 128), clampLen(string(sc.OriginConversation), 128),
		string(cmp.Or(sc.ScopeKind, assistantwire.BudgetScopeLineage)), max(p.MaxTokens, 0), usdMicro(p.MaxCostUSD), nullUTC(sc.DeadlineAt),
		max(p.DefaultDeadlineSeconds, 0), max(p.MaxAttempts, 0), max(p.MaxDepth, 0), max(p.MaxChildren, 0)); err != nil {
		return scannedBudget{}, err
	}
	return scanBudget(tx.QueryRow(ctx, `SELECT `+budgetCols+` FROM workflow_budgets WHERE workflow_id=$1 FOR UPDATE`, clampLen(string(sc.WorkflowID), 128)))
}

func satAddInt64(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	if b < 0 && a < math.MinInt64-b {
		return math.MinInt64
	}
	return a + b
}

func satAddInt(a, b int) int {
	if b > 0 && a > math.MaxInt-b {
		return math.MaxInt
	}
	if b < 0 && a < math.MinInt-b {
		return math.MinInt
	}
	return a + b
}

func exceedsIntLimit(cur, add, limit int) bool {
	return cur > limit || (add > 0 && (cur >= limit || (cur >= 0 && add > limit-cur) || (cur < 0 && satAddInt(cur, add) > limit)))
}

func checkCeiling(dbNow, dead time.Time, maxTok, maxCost, usedTok, addTok, costMicro int64) (assistantwire.BudgetDimension, string) {
	switch {
	case !dead.IsZero() && !dbNow.Before(dead):
		return assistantwire.BudgetDimDeadline, fmt.Sprintf("deadline exceeded (%s)", dead.Format(time.RFC3339))
	case maxTok > 0 && ((addTok > 0 && (usedTok >= maxTok || (usedTok >= 0 && addTok > maxTok-usedTok) || (usedTok < 0 && satAddInt64(usedTok, addTok) > maxTok))) || (addTok == 0 && usedTok >= maxTok)):
		return assistantwire.BudgetDimTokens, fmt.Sprintf("tokens %d+%d exceeds max %d", usedTok, addTok, maxTok)
	case maxCost > 0 && costMicro >= maxCost:
		return assistantwire.BudgetDimCostUSD, fmt.Sprintf("cost $%.4f exceeds max $%.2f", float64(costMicro)/1e6, float64(maxCost)/1e6)
	}
	return assistantwire.BudgetDimNone, ""
}

func checkReserveLimits(b scannedBudget, dead time.Time, ov assistantwire.WorkflowBudgetPolicy, resTok int64, addAtt, depth, addChild int) (assistantwire.BudgetDimension, string) {
	s := b.snap
	maxAtt := int(narrowPos(int64(s.MaxAttempts), int64(ov.MaxAttempts)))
	maxDepth := int(narrowPos(int64(s.MaxDepth), int64(ov.MaxDepth)))
	maxChild := int(narrowPos(int64(s.MaxChildren), int64(ov.MaxChildren)))
	switch {
	case !dead.IsZero() && !b.dbNow.Before(dead):
		return checkCeiling(b.dbNow, dead, 0, 0, 0, 0, 0)
	case maxDepth > 0 && depth > maxDepth:
		return assistantwire.BudgetDimDepth, fmt.Sprintf("depth %d exceeds max %d", depth, maxDepth)
	case maxChild > 0 && exceedsIntLimit(s.ChildrenSpawned, addChild, maxChild):
		return assistantwire.BudgetDimChildren, fmt.Sprintf("children %d+%d exceeds max %d", s.ChildrenSpawned, addChild, maxChild)
	case maxAtt > 0 && exceedsIntLimit(s.AttemptsUsed, addAtt, maxAtt):
		return assistantwire.BudgetDimAttempts, fmt.Sprintf("attempts %d+%d exceeds max %d", s.AttemptsUsed, addAtt, maxAtt)
	default:
		return checkCeiling(b.dbNow, time.Time{}, narrowPos(s.MaxTokens, ov.MaxTokens), narrowPos(b.maxMicro, usdMicro(ov.MaxCostUSD)), satAddInt64(s.TotalTokens, s.ReservedTokens), resTok, b.costMicro)
	}
}

// ReserveWorkflowBudget atomically checks root and optional child-override ceilings under FOR UPDATE.
// Root breaches transition the shared row to paused in enforce mode; child-override-only breaches reject
// only the child request without pausing the shared parent workflow.
func (d *DB) ReserveWorkflowBudget(ctx context.Context, p WorkflowBudgetReserveParams) (WorkflowBudgetResult, error) {
	var out WorkflowBudgetResult
	mode := cmp.Or(p.Scope.Policy.Mode, assistantwire.BudgetModeShadow)
	resTok, addAtt, depth, addChild := max(p.ReserveTokens, 0), max(p.AddAttempts, 0), max(p.Depth, 0), max(p.AddChildren, 0)
	err := d.budgetTx(ctx, func(tx pgx.Tx) error {
		b, err := ensureBudgetForUpdateTx(ctx, tx, p.Scope)
		if err != nil {
			return err
		}
		if mode == assistantwire.BudgetModeEnforce && b.snap.State == assistantwire.BudgetStatePaused {
			out = WorkflowBudgetResult{BreachedDimension: b.snap.PausedDimension, Reason: b.snap.PausedReason, Snapshot: b.snap}
			return nil
		}
		var rootDim, ovDim assistantwire.BudgetDimension
		var rootReason, ovReason string
		if mode != assistantwire.BudgetModeOff {
			rootDim, rootReason = checkReserveLimits(b, b.snap.DeadlineAt, assistantwire.WorkflowBudgetPolicy{}, resTok, addAtt, depth, addChild)
			if rootDim == "" && p.HasOverride {
				dead := b.snap.DeadlineAt
				ovDead := p.OverrideDeadline
				if ovDead.IsZero() && p.Override.DefaultDeadlineSeconds > 0 {
					ovDead = b.dbNow.Add(time.Duration(p.Override.DefaultDeadlineSeconds) * time.Second)
				}
				if !ovDead.IsZero() && (dead.IsZero() || ovDead.Before(dead)) {
					dead = ovDead.UTC()
				}
				ovDim, ovReason = checkReserveLimits(b, dead, p.Override, resTok, addAtt, depth, addChild)
			}
		}
		// Child-only tighter override breach in enforce mode: reject this child without pausing parent/siblings.
		if rootDim == "" && ovDim != "" && mode == assistantwire.BudgetModeEnforce {
			out = WorkflowBudgetResult{Allowed: false, JustPaused: false, BreachedDimension: ovDim, Reason: ovReason, Snapshot: b.snap}
			return nil
		}
		dim, reason := cmp.Or(rootDim, ovDim), cmp.Or(rootReason, ovReason)
		pauseNow, shadowNow := rootDim != "" && mode == assistantwire.BudgetModeEnforce, dim != "" && mode == assistantwire.BudgetModeShadow
		if pauseNow {
			resTok, addAtt, depth, addChild = 0, 0, 0, 0
		}
		u, err := scanBudget(tx.QueryRow(ctx, `UPDATE workflow_budgets SET reserved_tokens=reserved_tokens+$2,attempts_used=attempts_used+$3,max_depth_seen=GREATEST(max_depth_seen,$4),children_spawned=children_spawned+$5,state=CASE WHEN $6 THEN 'paused' ELSE state END,paused_dimension=CASE WHEN $6 THEN $7 ELSE paused_dimension END,paused_reason=CASE WHEN $6 THEN $8 ELSE paused_reason END,paused_at=CASE WHEN $6 THEN COALESCE(paused_at,clock_timestamp()) ELSE paused_at END,shadow_breach_count=shadow_breach_count+CASE WHEN $9 THEN 1 ELSE 0 END,shadow_last_dimension=CASE WHEN $9 THEN $7 ELSE shadow_last_dimension END,shadow_last_at=CASE WHEN $9 THEN clock_timestamp() ELSE shadow_last_at END,revision=revision+1,updated_at=clock_timestamp() WHERE workflow_id=$1 RETURNING `+budgetCols,
			string(b.snap.WorkflowID), resTok, addAtt, depth, addChild, pauseNow, string(dim), reason, shadowNow))
		if err == nil {
			out = WorkflowBudgetResult{Allowed: !pauseNow, ShadowBreached: shadowNow, JustPaused: pauseNow, BreachedDimension: dim, Reason: reason, Snapshot: u.snap}
		}
		return err
	})
	return out, err
}

func postUsageDecision(b scannedBudget, mode assistantwire.BudgetMode, dTot, dCost int64) (assistantwire.BudgetDimension, string, bool, bool) {
	var dim assistantwire.BudgetDimension
	var reason string
	if mode != assistantwire.BudgetModeOff {
		dim, reason = checkCeiling(b.dbNow, b.snap.DeadlineAt, b.snap.MaxTokens, b.maxMicro, satAddInt64(b.snap.TotalTokens, dTot), 0, satAddInt64(b.costMicro, dCost))
	}
	pauseNow := dim != "" && mode == assistantwire.BudgetModeEnforce && b.snap.State == assistantwire.BudgetStateActive
	shadowNow := dim != "" && mode == assistantwire.BudgetModeShadow
	return dim, reason, pauseNow, shadowNow
}

func applyPostUsageTx(ctx context.Context, tx pgx.Tx, b scannedBudget, mode assistantwire.BudgetMode, dIn, dOut, dCR, dCW, dTot, dCost, rel int64) (WorkflowBudgetResult, error) {
	// Pure reservation release: decrement reserved_tokens without evaluating ceilings or bumping shadow breaches.
	if dTot == 0 && dCost == 0 && rel > 0 {
		u, err := scanBudget(tx.QueryRow(ctx, `UPDATE workflow_budgets SET reserved_tokens=GREATEST(0,reserved_tokens-$2),revision=revision+1,updated_at=clock_timestamp() WHERE workflow_id=$1 RETURNING `+budgetCols, string(b.snap.WorkflowID), rel))
		if err != nil {
			return WorkflowBudgetResult{}, err
		}
		return WorkflowBudgetResult{Allowed: true, Snapshot: u.snap}, nil
	}
	if rel <= 0 {
		rel = dTot
	}
	dim, reason, pauseNow, shadowNow := postUsageDecision(b, mode, dTot, dCost)
	u, err := scanBudget(tx.QueryRow(ctx, `UPDATE workflow_budgets SET input_tokens=input_tokens+$2,output_tokens=output_tokens+$3,cache_read_tokens=cache_read_tokens+$4,cache_write_tokens=cache_write_tokens+$5,total_tokens=total_tokens+$6,reserved_tokens=GREATEST(0,reserved_tokens-$7),cost_microusd=cost_microusd+$8,state=CASE WHEN $9 THEN 'paused' ELSE state END,paused_dimension=CASE WHEN $9 THEN $10 ELSE paused_dimension END,paused_reason=CASE WHEN $9 THEN $11 ELSE paused_reason END,paused_at=CASE WHEN $9 THEN COALESCE(paused_at,clock_timestamp()) ELSE paused_at END,shadow_breach_count=shadow_breach_count+CASE WHEN $12 THEN 1 ELSE 0 END,shadow_last_dimension=CASE WHEN $12 THEN $10 ELSE shadow_last_dimension END,shadow_last_at=CASE WHEN $12 THEN clock_timestamp() ELSE shadow_last_at END,revision=revision+1,updated_at=clock_timestamp() WHERE workflow_id=$1 RETURNING `+budgetCols,
		string(b.snap.WorkflowID), dIn, dOut, dCR, dCW, dTot, rel, dCost, pauseNow, string(dim), reason, shadowNow))
	if err != nil {
		return WorkflowBudgetResult{}, err
	}
	return WorkflowBudgetResult{Allowed: !pauseNow, AppliedTokens: dTot, AppliedCostMicroUSD: dCost, ShadowBreached: shadowNow, JustPaused: pauseNow, BreachedDimension: dim, Reason: reason, Snapshot: u.snap}, nil
}

func (d *DB) RecordWorkflowUsage(ctx context.Context, p WorkflowUsageParams) (WorkflowBudgetResult, error) {
	return d.recordOrReconcileUsage(ctx, p, false)
}

func (d *DB) ReconcileWorkflowSessionUsage(ctx context.Context, p WorkflowUsageParams) (WorkflowBudgetResult, error) {
	if (p.Source != "node_session" && p.Source != "transcript_session") || p.MachineID == "" || p.SessionID == "" {
		return WorkflowBudgetResult{}, errors.New("valid source, machine_id, and session_id are required")
	}
	return d.recordOrReconcileUsage(ctx, p, true)
}

func normalizeWorkflowUsage(p WorkflowUsageParams) (inT, outT, crT, cwT, tot, cost, rel int64) {
	inT, outT, crT, cwT = max(p.InputTokens, 0), max(p.OutputTokens, 0), max(p.CacheReadTokens, 0), max(p.CacheWriteTokens, 0)
	tot = satAddInt64(satAddInt64(inT, outT), satAddInt64(crT, cwT))
	cost, rel = max(p.CostMicroUSD, 0), max(p.ReleaseTokens, 0)
	return inT, outT, crT, cwT, tot, cost, rel
}

func computeWatermarkDeltas(inT, outT, crT, cwT, cost int64, incremental bool, mIn, mOut, mCR, mCW, mCost, sIn, sOut, sCR, sCW, sCost int64) (nIn, nOut, nCR, nCW, nTot, nCost, dIn, dOut, dCR, dCW, dTot, dCost int64) {
	nIn, nOut, nCR, nCW, nCost = max(sIn, inT), max(sOut, outT), max(sCR, crT), max(sCW, cwT), max(sCost, cost)
	if incremental {
		nIn = satAddInt64(sIn, inT)
		nOut = satAddInt64(sOut, outT)
		nCR = satAddInt64(sCR, crT)
		nCW = satAddInt64(sCW, cwT)
		nCost = satAddInt64(sCost, cost)
	}
	nTot = satAddInt64(satAddInt64(nIn, nOut), satAddInt64(nCR, nCW))
	dIn, dOut, dCR, dCW, dCost = max(nIn-mIn, 0), max(nOut-mOut, 0), max(nCR-mCR, 0), max(nCW-mCW, 0), max(nCost-mCost, 0)
	dTot = satAddInt64(satAddInt64(dIn, dOut), satAddInt64(dCR, dCW))
	return nIn, nOut, nCR, nCW, nTot, nCost, dIn, dOut, dCR, dCW, dTot, dCost
}

func (d *DB) recordOrReconcileUsage(ctx context.Context, p WorkflowUsageParams, watermarked bool) (WorkflowBudgetResult, error) {
	inT, outT, crT, cwT, tot, cost, rel := normalizeWorkflowUsage(p)
	if !watermarked && tot == 0 && cost == 0 && rel == 0 {
		return WorkflowBudgetResult{Allowed: true}, nil
	}
	var out WorkflowBudgetResult
	err := d.budgetTx(ctx, func(tx pgx.Tx) error {
		b, err := ensureBudgetForUpdateTx(ctx, tx, p.Scope)
		if err != nil {
			return err
		}
		dIn, dOut, dCR, dCW, dTot, dCost := inT, outT, crT, cwT, tot, cost
		if watermarked {
			var mIn, mOut, mCR, mCW, mCost, sIn, sOut, sCR, sCW, sCost int64
			if err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(input_tokens),0),COALESCE(MAX(output_tokens),0),COALESCE(MAX(cache_read_tokens),0),COALESCE(MAX(cache_write_tokens),0),COALESCE(MAX(cost_microusd),0),COALESCE(MAX(input_tokens) FILTER (WHERE source_kind=$4),0),COALESCE(MAX(output_tokens) FILTER (WHERE source_kind=$4),0),COALESCE(MAX(cache_read_tokens) FILTER (WHERE source_kind=$4),0),COALESCE(MAX(cache_write_tokens) FILTER (WHERE source_kind=$4),0),COALESCE(MAX(cost_microusd) FILTER (WHERE source_kind=$4),0) FROM workflow_budget_watermarks WHERE workflow_id=$1 AND machine_id=$2 AND session_id=$3`,
				string(b.snap.WorkflowID), string(p.MachineID), string(p.SessionID), p.Source).Scan(&mIn, &mOut, &mCR, &mCW, &mCost, &sIn, &sOut, &sCR, &sCW, &sCost); err != nil {
				return err
			}
			var nIn, nOut, nCR, nCW, nTot, nCost int64
			nIn, nOut, nCR, nCW, nTot, nCost, dIn, dOut, dCR, dCW, dTot, dCost = computeWatermarkDeltas(inT, outT, crT, cwT, cost, p.Incremental, mIn, mOut, mCR, mCW, mCost, sIn, sOut, sCR, sCW, sCost)
			if _, err := tx.Exec(ctx, `INSERT INTO workflow_budget_watermarks (workflow_id,source_kind,machine_id,session_id,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens,total_tokens,cost_microusd,updated_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,clock_timestamp()) ON CONFLICT (workflow_id,machine_id,session_id,source_kind) DO UPDATE SET input_tokens=EXCLUDED.input_tokens,output_tokens=EXCLUDED.output_tokens,cache_read_tokens=EXCLUDED.cache_read_tokens,cache_write_tokens=EXCLUDED.cache_write_tokens,total_tokens=EXCLUDED.total_tokens,cost_microusd=EXCLUDED.cost_microusd,updated_at=clock_timestamp()`,
				string(b.snap.WorkflowID), p.Source, string(p.MachineID), string(p.SessionID), nIn, nOut, nCR, nCW, nTot, nCost); err != nil {
				return err
			}
			if dTot == 0 && dCost == 0 && rel == 0 {
				out = WorkflowBudgetResult{Allowed: true, Snapshot: b.snap}
				return nil
			}
		}
		out, err = applyPostUsageTx(ctx, tx, b, cmp.Or(p.Scope.Policy.Mode, assistantwire.BudgetModeShadow), dIn, dOut, dCR, dCW, dTot, dCost, rel)
		return err
	})
	return out, err
}

// ReleaseWorkflowReservation decrements reserved_tokens for a failed/cancelled dispatch or turn-end excess without triggering breaches.
func (d *DB) ReleaseWorkflowReservation(ctx context.Context, workflowID assistantwire.WorkflowID, tokens int64) (assistantwire.WorkflowBudgetSnapshot, bool, error) {
	if workflowID == "" || tokens <= 0 {
		return assistantwire.WorkflowBudgetSnapshot{}, false, nil
	}
	var out assistantwire.WorkflowBudgetSnapshot
	var found bool
	err := d.budgetTx(ctx, func(tx pgx.Tx) error {
		u, err := scanBudget(tx.QueryRow(ctx, `UPDATE workflow_budgets SET reserved_tokens=GREATEST(0,reserved_tokens-$2),revision=revision+1,updated_at=clock_timestamp() WHERE workflow_id=$1 RETURNING `+budgetCols, clampLen(string(workflowID), 128), tokens))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err == nil {
			out, found = u.snap, true
		}
		return err
	})
	return out, found, err
}

func (d *DB) LoadWorkflowBudget(ctx context.Context, workflowID assistantwire.WorkflowID) (assistantwire.WorkflowBudgetSnapshot, bool, error) {
	b, err := scanBudget(d.pool.QueryRow(ctx, `SELECT `+budgetCols+` FROM workflow_budgets WHERE workflow_id=$1`, clampLen(string(workflowID), 128)))
	if errors.Is(err, pgx.ErrNoRows) {
		return assistantwire.WorkflowBudgetSnapshot{}, false, nil
	}
	return b.snap, err == nil, err
}

func (d *DB) ListWorkflowBudgets(ctx context.Context, stateFilter assistantwire.BudgetState, limit int) ([]assistantwire.WorkflowBudgetSnapshot, error) {
	q, args := `SELECT `+budgetCols+` FROM workflow_budgets ORDER BY updated_at DESC LIMIT $1`, []any{min(cmp.Or(max(limit, 0), 50), 500)}
	if stateFilter != "" {
		q, args = `SELECT `+budgetCols+` FROM workflow_budgets WHERE state=$1 ORDER BY updated_at DESC LIMIT $2`, []any{string(stateFilter), args[0]}
	}
	rows, err := d.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []assistantwire.WorkflowBudgetSnapshot
	for rows.Next() {
		b, err := scanBudget(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b.snap)
	}
	return out, rows.Err()
}

func (d *DB) ResumeWorkflowBudget(ctx context.Context, workflowID assistantwire.WorkflowID, req assistantwire.WorkflowBudgetResumeRequest) (assistantwire.WorkflowBudgetSnapshot, bool, error) {
	var out assistantwire.WorkflowBudgetSnapshot
	var found bool
	wf := clampLen(string(workflowID), 128)
	err := d.budgetTx(ctx, func(tx pgx.Tx) error {
		cur, err := scanBudget(tx.QueryRow(ctx, `SELECT `+budgetCols+` FROM workflow_budgets WHERE workflow_id=$1 FOR UPDATE`, wf))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if cur.snap.State == assistantwire.BudgetStateCompleted {
			out, found = cur.snap, true
			return ErrWorkflowBudgetCompleted
		}
		u, err := scanBudget(tx.QueryRow(ctx, `UPDATE workflow_budgets SET state='active',paused_dimension='',paused_reason='',paused_at=NULL,pause_notice_sent=false,max_tokens=CASE WHEN $2>0 AND max_tokens>0 THEN GREATEST(max_tokens,total_tokens+reserved_tokens)+$2 ELSE max_tokens END,max_cost_microusd=CASE WHEN $3>0 AND max_cost_microusd>0 THEN GREATEST(max_cost_microusd,cost_microusd)+$3 ELSE max_cost_microusd END,max_attempts=CASE WHEN $4>0 AND max_attempts>0 THEN GREATEST(max_attempts,attempts_used)+$4 ELSE max_attempts END,max_children=CASE WHEN $5>0 AND max_children>0 THEN GREATEST(max_children,children_spawned)+$5 ELSE max_children END,max_depth=CASE WHEN $6>0 AND max_depth>0 THEN GREATEST(max_depth,max_depth_seen)+$6 ELSE max_depth END,deadline_at=CASE WHEN $7>0 AND deadline_at IS NOT NULL THEN GREATEST(deadline_at,clock_timestamp())+($7*interval '1 second') ELSE deadline_at END,revision=revision+1,updated_at=clock_timestamp() WHERE workflow_id=$1 RETURNING `+budgetCols,
			wf, max(req.AddTokens, 0), usdMicro(req.AddCostUSD), max(req.AddAttempts, 0), max(req.AddChildren, 0), max(req.AddDepth, 0), max(req.ExtendDeadlineSeconds, 0)))
		if err == nil {
			out, found = u.snap, true
		}
		return err
	})
	return out, found, err
}

func (d *DB) LoadSpendCapWindow(ctx context.Context, window string, periodStart time.Time) (assistantwire.SpendingCapWindowUsage, time.Time, bool, error) {
	var u assistantwire.SpendingCapWindowUsage
	var costMicro int64
	var notifiedAt sql.NullTime
	var updatedAt time.Time
	err := d.pool.QueryRow(ctx, `SELECT window_kind,period_start,resets_at,calls,model_calls,agent_runs,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens,total_tokens,cost_microusd,breached,breach_metric,owner_notified,owner_notified_at,updated_at FROM spendcap_windows WHERE window_kind=$1 AND period_start=$2`,
		window, periodStart.UTC()).Scan(&u.Window, &u.PeriodStart, &u.ResetsAt, &u.Calls, &u.ModelCalls, &u.AgentRuns, &u.InputTokens, &u.OutputTokens, &u.CacheReadTokens, &u.CacheWriteTokens, &u.TotalTokens, &costMicro, &u.Breached, &u.BreachMetric, &u.OwnerNotified, &notifiedAt, &updatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return assistantwire.SpendingCapWindowUsage{}, time.Time{}, false, nil
	}
	if err != nil {
		return assistantwire.SpendingCapWindowUsage{}, time.Time{}, false, err
	}
	u.PeriodStart, u.ResetsAt, u.EstimatedCostUSD = u.PeriodStart.UTC(), u.ResetsAt.UTC(), float64(costMicro)/1e6
	if notifiedAt.Valid {
		ts := notifiedAt.Time.UTC()
		u.OwnerNotifiedAt = &ts
	}
	return u, updatedAt.UTC(), true, nil
}

// SpendCapWriter subscribes before reading the binding so a renewal racing a failed write
// cannot be missed. A notification is only a hint. The write still checks the epoch in Postgres.
func (d *DB) SpendCapWriter() (epoch, takeBackFrom int64, expires time.Time, renewed <-chan struct{}) {
	ch := d.writerRenewed.Load()
	for ch == nil {
		next := make(chan struct{})
		if d.writerRenewed.CompareAndSwap(nil, &next) {
			ch = &next
		} else {
			ch = d.writerRenewed.Load()
		}
	}
	l := d.writerLease.Load()
	if l == nil {
		return 0, 0, time.Time{}, *ch
	}
	if l.Probation {
		return l.Epoch, 0, time.Time{}, *ch
	}
	return l.Epoch, l.takeBackFrom, l.ExpiresAt, *ch
}

func (d *DB) UpsertSpendCapWindow(ctx context.Context, u assistantwire.SpendingCapWindowUsage) error {
	return d.UpsertSpendCapWindows(ctx, []assistantwire.SpendingCapWindowUsage{u}, 0)
}

// UpsertSpendCapWindowAtEpoch pins both windows to the original writer even if the
// store changes its binding while waiting for a connection.
func (d *DB) UpsertSpendCapWindowAtEpoch(ctx context.Context, u assistantwire.SpendingCapWindowUsage, epoch int64) error {
	if epoch <= 0 {
		return ErrWriterLeaseLost
	}
	return d.UpsertSpendCapWindows(ctx, []assistantwire.SpendingCapWindowUsage{u}, epoch)
}

// UpsertSpendCapWindows commits all dirty periods under one writer fence. An
// epoch of zero uses the current binding for stores without a pinned writer.
func (d *DB) UpsertSpendCapWindows(ctx context.Context, windows []assistantwire.SpendingCapWindowUsage, epoch int64) error {
	if len(windows) == 0 {
		return nil
	}
	ctx = Background(ctx)
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		lease := d.writerLease.Load()
		if epoch != 0 && (lease == nil || lease.Epoch != epoch) {
			return ErrWriterLeaseLost
		}
		if err := d.checkWriterLeaseTx(ctx, tx, lease); err != nil {
			return err
		}
		for _, u := range windows {
			var notifiedAt time.Time
			if u.OwnerNotifiedAt != nil {
				notifiedAt = u.OwnerNotifiedAt.UTC()
			}
			_, err := tx.Exec(ctx, `INSERT INTO spendcap_windows (window_kind,period_start,resets_at,calls,model_calls,agent_runs,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens,total_tokens,cost_microusd,breached,breach_metric,owner_notified,owner_notified_at,updated_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,clock_timestamp()) ON CONFLICT (window_kind,period_start) DO UPDATE SET resets_at=EXCLUDED.resets_at,calls=EXCLUDED.calls,model_calls=EXCLUDED.model_calls,agent_runs=EXCLUDED.agent_runs,input_tokens=EXCLUDED.input_tokens,output_tokens=EXCLUDED.output_tokens,cache_read_tokens=EXCLUDED.cache_read_tokens,cache_write_tokens=EXCLUDED.cache_write_tokens,total_tokens=EXCLUDED.total_tokens,cost_microusd=EXCLUDED.cost_microusd,breached=EXCLUDED.breached,breach_metric=EXCLUDED.breach_metric,owner_notified=EXCLUDED.owner_notified,owner_notified_at=EXCLUDED.owner_notified_at,updated_at=clock_timestamp()`,
				u.Window, u.PeriodStart.UTC(), u.ResetsAt.UTC(), max(u.Calls, 0), max(u.ModelCalls, 0), max(u.AgentRuns, 0), max(u.InputTokens, 0), max(u.OutputTokens, 0), max(u.CacheReadTokens, 0), max(u.CacheWriteTokens, 0), max(u.TotalTokens, 0), usdMicro(u.EstimatedCostUSD), u.Breached, u.BreachMetric, u.OwnerNotified, nullUTC(notifiedAt))
			if err != nil {
				return err
			}
		}
		return nil
	})
}
