package toolfold

import (
	"slices"
	"testing"
)

func TestMainSurfaceRequiredPinsAndFoldedDefaults(t *testing.T) {
	candidates := []SOTACandidate{
		NewSOTACandidate("ask_user", 300, "folded", false),
		NewSOTACandidate("notify_user", 350, "", false),
		NewSOTACandidate("task_dispatch", 400, "folded", false),
		NewSOTACandidate("agent_send", 300, "", false),
		NewSOTACandidate("task_plan", 500, "pinned", false),
		NewSOTACandidate("wide_tool", 1000, "pinned", false),
		NewSOTACandidate("secret_run", 50, "pinned", true),
	}
	plan := SelectMainSurface(candidates, 1500, 100, nil)
	for _, tc := range []struct {
		name, reason string
		eager        bool
	}{
		{"ask_user", SOTAReasonRequired, true},
		{"notify_user", SOTAReasonRequired, true},
		{"task_dispatch", SOTAReasonFolded, false},
		{"agent_send", SOTAReasonBudget, false},
		{"task_plan", SOTAReasonPinned, true},
		{"wide_tool", SOTAReasonBudget, false},
		{"secret_run", SOTAReasonLocked, false},
	} {
		if eager, reason := plan.Eager(tc.name), plan.Reason(tc.name); eager != tc.eager || reason != tc.reason {
			t.Errorf("%s = %v/%s, want %v/%s", tc.name, eager, reason, tc.eager, tc.reason)
		}
	}
	if !plan.HasMeta() || plan.UsedBytes() != 1250 || plan.PinnableBytes() != 250 {
		t.Fatalf("startup byte accounting = %d + %d available", plan.UsedBytes(), plan.PinnableBytes())
	}
	tiny := SelectMainSurface(candidates, 50, 100, nil)
	if tiny.HasMeta() || tiny.Eager("ask_user") || tiny.UsedBytes() != 0 {
		t.Fatal("published an incomplete list under the meta budget")
	}
}

func TestMainSurfaceDiscoveryRetainsKernelAndAcceptedPins(t *testing.T) {
	candidates := []SOTACandidate{
		NewSOTACandidate("ask_user", 5800, "", false),
		NewSOTACandidate("notify_user", 4000, "", false),
		NewSOTACandidate("task_dispatch", 4000, "", false),
		NewSOTACandidate("task_plan", 6000, "pinned", false),
		NewSOTACandidate("secret_run", 9000, "", true),
	}
	startup := SelectMainSurface(candidates, 26_000, 200, nil)
	if !startup.Eager("task_dispatch") || startup.UsedBytes() != MainSOTABudget {
		t.Fatalf("startup lost its optional default, bytes %d", startup.UsedBytes())
	}
	expanded := SelectMainSurface(candidates, 26_000, 200, []string{"unknown", "secret_run", "secret_run"})
	if !slices.Equal(expanded.PromotedNames(), []string{"secret_run"}) || expanded.UsedBytes() != 25_000 || expanded.Eager("task_dispatch") {
		t.Fatalf("unexpected discovery result: promoted=%v bytes=%d", expanded.PromotedNames(), expanded.UsedBytes())
	}
	for _, name := range []string{"ask_user", "notify_user", "task_plan"} {
		if !expanded.Eager(name) {
			t.Errorf("promotion displaced %s", name)
		}
	}
}

func TestLeaderSurfaceKeepsRequiredSupervisionToolsThroughDiscovery(t *testing.T) {
	candidates := []SOTACandidate{
		NewSOTACandidate(DispatchTool, 400, "folded", false),
		NewSOTACandidate("leader_progress", 500, "", false),
		NewSOTACandidate("task_get", 200, "", false),
		NewSOTACandidate("todo_get", 250, "folded", false),
		NewSOTACandidate("todo_list", 500, "folded", false),
		NewSOTACandidate("list_followups", 900, "", false),
		NewSOTACandidate("conversations_list", 400, "", false),
		NewSOTACandidate("task_plan", 500, "", false),
	}
	main := SelectMainSurface(candidates, 3000, 100, nil)
	startup := SelectSurface(SceneLeader, candidates, 3000, 100, nil)
	if !main.Eager("conversations_list") || main.Eager("leader_progress") ||
		startup.Eager("conversations_list") || !startup.Eager("list_followups") || startup.Eager("task_plan") {
		t.Fatal("startup did not use the scene-specific cores")
	}
	expanded := SelectSurface(SceneLeader, candidates, 3000, 100, []string{"task_plan"})
	if !slices.Equal(expanded.PromotedNames(), []string{"task_plan"}) || !expanded.Eager("list_followups") {
		t.Fatalf("unexpected leader expansion: promoted=%v, list_followups=%v", expanded.PromotedNames(), expanded.Eager("list_followups"))
	}
	for _, name := range []string{DispatchTool, "leader_progress", "task_get"} {
		if !startup.Eager(name) || !expanded.Eager(name) || expanded.Reason(name) != SOTAReasonRequired {
			t.Errorf("leader startup or discovery lost required %s", name)
		}
	}
	for _, name := range []string{"todo_get", "todo_list"} {
		if expanded.Reason(name) == SOTAReasonRequired {
			t.Errorf("legacy alias %s is still required on the compact surface", name)
		}
	}
	if ordinary := SelectSurface(SceneOrdinary, candidates, 3000, 100, nil); ordinary.HasMeta() || ordinary.UsedBytes() != 0 {
		t.Fatal("advertised the compact surface outside its supported scenes")
	}
}

func TestSOTAAdapterInheritsStrongerSensitivity(t *testing.T) {
	for _, name := range []string{DispatchTool, "task_plan"} {
		declared := func(tool string) Sensitivity {
			if tool == name {
				return SensitivityHigh
			}
			return SensitivityNormal
		}
		if got := SOTASensitivityOf(DispatchTool, declared); got != SensitivityHigh {
			t.Errorf("high declaration on %s did not lock task_dispatch", name)
		}
	}
}
