package toolfold

import "testing"

func TestSOTABudgetConfiguredLimits(t *testing.T) {
	if got := SOTABudget(26_000); got != MainSOTABudget {
		t.Fatalf("unconfigured startup = %d, want %d", got, MainSOTABudget)
	}
	if got := SOTABudget(0); got != MainSOTABudget {
		t.Fatalf("unconfigured undeclared startup = %d, want %d", got, MainSOTABudget)
	}
	if got := SOTABudget(26_000, 30_000); got != 26_000 {
		t.Fatalf("configured startup below the declaration = %d, want 26000", got)
	}
	if got := SOTABudget(26_000, 10_000); got != 10_000 {
		t.Fatalf("configured startup cap = %d, want 10000", got)
	}
	if got := SOTABudget(0, 30_000); got != 30_000 {
		t.Fatalf("configured undeclared startup = %d, want 30000", got)
	}
	if got := SOTABudget(0, 0); got != MainSOTABudget {
		t.Fatalf("zero configuration must keep the default: %d", got)
	}

	if got := SOTADiscoveryBudget(60_000); got != 60_000 {
		t.Fatalf("unconfigured discovery = %d, want 60000", got)
	}
	if got := SOTADiscoveryBudget(0); got != MainSOTABudget {
		t.Fatalf("unconfigured undeclared discovery = %d, want %d", got, MainSOTABudget)
	}
	if got := SOTADiscoveryBudget(60_000, 40_000); got != 40_000 {
		t.Fatalf("configured discovery cap = %d, want 40000", got)
	}
	if got := SOTADiscoveryBudget(26_000, 40_000); got != 26_000 {
		t.Fatalf("configured discovery below declaration = %d, want 26000", got)
	}
	if got := SOTADiscoveryBudget(0, 60_000); got != 60_000 {
		t.Fatalf("configured undeclared discovery = %d, want the configured 60000", got)
	}

	meta := 100
	var candidates []SOTACandidate
	for _, name := range SOTACore() {
		candidates = append(candidates, NewSOTACandidate(name, 500, "", false))
	}
	plan := SelectSurfaceLimits(SceneMain, candidates, 26_000, meta, nil, 4_000, 60_000)
	if plan.BudgetBytes() != 4_000 {
		t.Fatalf("select with configured startup = %d, want 4000", plan.BudgetBytes())
	}
	defaultPlan := SelectSurface(SceneMain, candidates, 26_000, meta, nil)
	if defaultPlan.BudgetBytes() != MainSOTABudget {
		t.Fatalf("select without limits = %d, want %d", defaultPlan.BudgetBytes(), MainSOTABudget)
	}
}
