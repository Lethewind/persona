package db

import (
	"math"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestWorkflowBudgetCheckCeilingOverflow(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name      string
		maxTok    int64
		maxCost   int64
		usedTok   int64
		addTok    int64
		costMicro int64
		wantDim   assistantwire.BudgetDimension
	}{
		{
			name:    "used plus add overflows int64 past small max",
			maxTok:  1000,
			usedTok: 500,
			addTok:  math.MaxInt64 - 100,
			wantDim: assistantwire.BudgetDimTokens,
		},
		{
			name:    "maxTok MaxInt64 with usedTok MaxInt64 and addTok 1",
			maxTok:  math.MaxInt64,
			usedTok: math.MaxInt64,
			addTok:  1,
			wantDim: assistantwire.BudgetDimTokens,
		},
		{
			name:    "maxTok MaxInt64 with usedTok MaxInt64 and addTok 0",
			maxTok:  math.MaxInt64,
			usedTok: math.MaxInt64,
			addTok:  0,
			wantDim: assistantwire.BudgetDimTokens,
		},
		{
			name:    "maxTok MaxInt64 exact boundary with addTok > 0 allowed",
			maxTok:  math.MaxInt64,
			usedTok: math.MaxInt64 - 5,
			addTok:  5,
			wantDim: assistantwire.BudgetDimNone,
		},
		{
			name:    "maxTok MaxInt64 exceeding by 1 with addTok > 0 triggers",
			maxTok:  math.MaxInt64,
			usedTok: math.MaxInt64 - 5,
			addTok:  6,
			wantDim: assistantwire.BudgetDimTokens,
		},
		{
			name:    "negative usedTok plus MaxInt64 exceeds maxTok",
			maxTok:  1000,
			usedTok: -5,
			addTok:  math.MaxInt64,
			wantDim: assistantwire.BudgetDimTokens,
		},
		{
			name:      "cost reaches maxCost at MaxInt64",
			maxTok:    0,
			maxCost:   math.MaxInt64,
			costMicro: math.MaxInt64,
			wantDim:   assistantwire.BudgetDimCostUSD,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotDim, _ := checkCeiling(now, time.Time{}, tc.maxTok, tc.maxCost, tc.usedTok, tc.addTok, tc.costMicro)
			if gotDim != tc.wantDim {
				t.Fatalf("checkCeiling(maxTok=%d, used=%d, add=%d, maxCost=%d, cost=%d) = %q, want %q",
					tc.maxTok, tc.usedTok, tc.addTok, tc.maxCost, tc.costMicro, gotDim, tc.wantDim)
			}
		})
	}
}

func TestWorkflowBudgetCheckReserveLimitsOverflow(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name     string
		budget   scannedBudget
		ov       assistantwire.WorkflowBudgetPolicy
		resTok   int64
		addAtt   int
		depth    int
		addChild int
		wantDim  assistantwire.BudgetDimension
	}{
		{
			name: "TotalTokens plus ReservedTokens overflows int64 with small max",
			budget: scannedBudget{
				dbNow: now,
				snap: assistantwire.WorkflowBudgetSnapshot{
					MaxTokens:      1000,
					TotalTokens:    500,
					ReservedTokens: math.MaxInt64 - 100,
				},
			},
			resTok:  10,
			wantDim: assistantwire.BudgetDimTokens,
		},
		{
			name: "TotalTokens MaxInt64 plus ReservedTokens > 0 with MaxTokens MaxInt64 and resTok 0",
			budget: scannedBudget{
				dbNow: now,
				snap: assistantwire.WorkflowBudgetSnapshot{
					MaxTokens:      math.MaxInt64,
					TotalTokens:    math.MaxInt64,
					ReservedTokens: 10,
				},
			},
			resTok:  0,
			wantDim: assistantwire.BudgetDimTokens,
		},
		{
			name: "TotalTokens plus ReservedTokens saturates to MaxInt64 with MaxTokens MaxInt64 and resTok 1",
			budget: scannedBudget{
				dbNow: now,
				snap: assistantwire.WorkflowBudgetSnapshot{
					MaxTokens:      math.MaxInt64,
					TotalTokens:    math.MaxInt64 - 5,
					ReservedTokens: 10,
				},
			},
			resTok:  1,
			wantDim: assistantwire.BudgetDimTokens,
		},
		{
			name: "ChildrenSpawned plus addChild overflows int",
			budget: scannedBudget{
				dbNow: now,
				snap: assistantwire.WorkflowBudgetSnapshot{
					MaxChildren:     10,
					ChildrenSpawned: 5,
				},
			},
			addChild: math.MaxInt - 2,
			wantDim:  assistantwire.BudgetDimChildren,
		},
		{
			name: "ChildrenSpawned MaxInt with MaxChildren MaxInt and addChild 1",
			budget: scannedBudget{
				dbNow: now,
				snap: assistantwire.WorkflowBudgetSnapshot{
					MaxChildren:     math.MaxInt,
					ChildrenSpawned: math.MaxInt,
				},
			},
			addChild: 1,
			wantDim:  assistantwire.BudgetDimChildren,
		},
		{
			name: "ChildrenSpawned exact MaxInt boundary allowed",
			budget: scannedBudget{
				dbNow: now,
				snap: assistantwire.WorkflowBudgetSnapshot{
					MaxChildren:     math.MaxInt,
					ChildrenSpawned: math.MaxInt - 5,
				},
			},
			addChild: 5,
			wantDim:  assistantwire.BudgetDimNone,
		},
		{
			name: "AttemptsUsed plus addAtt overflows int",
			budget: scannedBudget{
				dbNow: now,
				snap: assistantwire.WorkflowBudgetSnapshot{
					MaxAttempts:  10,
					AttemptsUsed: 5,
				},
			},
			addAtt:  math.MaxInt - 2,
			wantDim: assistantwire.BudgetDimAttempts,
		},
		{
			name: "AttemptsUsed MaxInt with MaxAttempts MaxInt and addAtt 1",
			budget: scannedBudget{
				dbNow: now,
				snap: assistantwire.WorkflowBudgetSnapshot{
					MaxAttempts:  math.MaxInt,
					AttemptsUsed: math.MaxInt,
				},
			},
			addAtt:  1,
			wantDim: assistantwire.BudgetDimAttempts,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotDim, _ := checkReserveLimits(tc.budget, time.Time{}, tc.ov, tc.resTok, tc.addAtt, tc.depth, tc.addChild)
			if gotDim != tc.wantDim {
				t.Fatalf("checkReserveLimits = %q, want %q", gotDim, tc.wantDim)
			}
		})
	}
}

func TestWorkflowBudgetApplyPostUsageSaturation(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

	b := scannedBudget{
		dbNow: now,
		snap: assistantwire.WorkflowBudgetSnapshot{
			State:       assistantwire.BudgetStateActive,
			MaxTokens:   1000,
			TotalTokens: 500,
		},
		maxMicro:  5_000_000,
		costMicro: 1_000_000,
	}

	// Token sum TotalTokens + dTot overflows int64 -> must saturate and pause in enforce mode.
	dim, _, pauseNow, shadowNow := postUsageDecision(b, assistantwire.BudgetModeEnforce, math.MaxInt64-100, 0)
	if dim != assistantwire.BudgetDimTokens || !pauseNow || shadowNow {
		t.Fatalf("enforce token overflow: dim=%q pauseNow=%v shadowNow=%v", dim, pauseNow, shadowNow)
	}

	// Shadow mode must mark shadowNow without pausing.
	dim, _, pauseNow, shadowNow = postUsageDecision(b, assistantwire.BudgetModeShadow, math.MaxInt64-100, 0)
	if dim != assistantwire.BudgetDimTokens || pauseNow || !shadowNow {
		t.Fatalf("shadow token overflow: dim=%q pauseNow=%v shadowNow=%v", dim, pauseNow, shadowNow)
	}

	// MaxTokens == math.MaxInt64, TotalTokens == math.MaxInt64, dTot == 1 -> saturates to MaxInt64 >= MaxInt64.
	bMaxTok := scannedBudget{
		dbNow: now,
		snap: assistantwire.WorkflowBudgetSnapshot{
			State:       assistantwire.BudgetStateActive,
			MaxTokens:   math.MaxInt64,
			TotalTokens: math.MaxInt64,
		},
	}
	dim, _, pauseNow, _ = postUsageDecision(bMaxTok, assistantwire.BudgetModeEnforce, 1, 0)
	if dim != assistantwire.BudgetDimTokens || !pauseNow {
		t.Fatalf("MaxInt64 token ceiling: dim=%q pauseNow=%v", dim, pauseNow)
	}

	// Cost sum costMicro + dCost overflows int64 -> must saturate and trigger BudgetDimCostUSD.
	dim, _, pauseNow, _ = postUsageDecision(b, assistantwire.BudgetModeEnforce, 0, math.MaxInt64-100)
	if dim != assistantwire.BudgetDimCostUSD || !pauseNow {
		t.Fatalf("enforce cost overflow: dim=%q pauseNow=%v", dim, pauseNow)
	}
}

func TestWorkflowBudgetRecordUsageHelperOverflow(t *testing.T) {
	// Verify signed-safe saturation helpers across positive and negative bounds.
	if got := satAddInt64(math.MaxInt64-3, 10); got != math.MaxInt64 {
		t.Fatalf("satAddInt64 positive overflow = %d, want %d", got, int64(math.MaxInt64))
	}
	if got := satAddInt64(math.MinInt64+3, -10); got != math.MinInt64 {
		t.Fatalf("satAddInt64 negative overflow = %d, want %d", got, int64(math.MinInt64))
	}
	if got := satAddInt64(math.MinInt64, math.MaxInt64); got != -1 {
		t.Fatalf("satAddInt64(MinInt64, MaxInt64) = %d, want -1", got)
	}
	if got := satAddInt(math.MaxInt-3, 10); got != math.MaxInt {
		t.Fatalf("satAddInt positive overflow = %d, want %d", got, math.MaxInt)
	}
	if got := satAddInt(math.MinInt+3, -10); got != math.MinInt {
		t.Fatalf("satAddInt negative overflow = %d, want %d", got, math.MinInt)
	}

	// normalizeWorkflowUsage must not wrap 0 mod 2^64 back to 0.
	_, _, _, _, tot, cost, _ := normalizeWorkflowUsage(WorkflowUsageParams{
		InputTokens:     math.MaxInt64,
		OutputTokens:    math.MaxInt64,
		CacheReadTokens: 2,
		CostMicroUSD:    500,
	})
	if tot != math.MaxInt64 || cost != 500 {
		t.Fatalf("normalizeWorkflowUsage(0 mod 2^64) = (tot=%d, cost=%d), want (%d, 500)", tot, cost, int64(math.MaxInt64))
	}

	// computeWatermarkDeltas incremental mode must saturate both per-component and total sums.
	nIn, nOut, nCR, nCW, nTot, nCost, dIn, dOut, dCR, dCW, dTot, dCost := computeWatermarkDeltas(
		100, 200, 300, 400, 500, true,
		10, 20, 30, 40, 50,
		math.MaxInt64-50, math.MaxInt64-50, 10, 20, math.MaxInt64-100,
	)
	if nIn != math.MaxInt64 || nOut != math.MaxInt64 || nCR != 310 || nCW != 420 || nTot != math.MaxInt64 || nCost != math.MaxInt64 {
		t.Fatalf("incremental watermark n-values wrapped: nIn=%d nOut=%d nCR=%d nCW=%d nTot=%d nCost=%d",
			nIn, nOut, nCR, nCW, nTot, nCost)
	}
	if dIn != math.MaxInt64-10 || dOut != math.MaxInt64-20 || dCR != 280 || dCW != 380 || dTot != math.MaxInt64 || dCost != math.MaxInt64-50 {
		t.Fatalf("incremental watermark deltas wrapped: dIn=%d dOut=%d dCR=%d dCW=%d dTot=%d dCost=%d",
			dIn, dOut, dCR, dCW, dTot, dCost)
	}

	// Non-incremental mode with components summing to 0 mod 2^64 must saturate nTot and dTot.
	_, _, _, _, nTot2, _, _, _, _, _, dTot2, _ := computeWatermarkDeltas(
		math.MaxInt64, math.MaxInt64, 2, 0, 0, false,
		0, 0, 0, 0, 0,
		0, 0, 0, 0, 0,
	)
	if nTot2 != math.MaxInt64 || dTot2 != math.MaxInt64 {
		t.Fatalf("non-incremental watermark 0-mod-2^64: nTot=%d dTot=%d, want %d", nTot2, dTot2, int64(math.MaxInt64))
	}
}
