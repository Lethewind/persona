package memguard

import (
	"math"
	"runtime/debug"
	"testing"
)

func TestComputeYieldThresholdMatrix(t *testing.T) {
	cases := []struct {
		name        string
		budget      YieldBudget
		wantStance  int64
		wantHistory int64
	}{
		{
			name:        "tight_384m_container_with_320m_soft_limit",
			budget:      YieldBudget{SoftLimitMiB: 320, CgroupLimitMiB: 384},
			wantStance:  336, // 48 MiB below 384 MiB hard wall; allows post-daily baseline near soft limit
			wantHistory: 312, // 72 MiB below 384 MiB hard wall for concurrent backfill bursts
		},
		{
			name:        "tight_384m_container_initial_cgroup_soft_limit",
			budget:      YieldBudget{SoftLimitMiB: 276, CgroupLimitMiB: 384},
			wantStance:  289,
			wantHistory: 269,
		},
		{
			name:        "tight_384m_container_after_headroom_boost",
			budget:      YieldBudget{SoftLimitMiB: 326, CgroupLimitMiB: 384},
			wantStance:  336, // capped by cgroup ceiling (384 - 48)
			wantHistory: 312, // capped by cgroup ceiling (384 - 72)
		},
		{
			name:        "tight_384m_container_zero_soft_resolves_from_cgroup",
			budget:      YieldBudget{SoftLimitMiB: 0, CgroupLimitMiB: 384},
			wantStance:  289, // ComputeLimit(0,0,384m)=276 -> floor(276*1.05)=289
			wantHistory: 269, // floor(276*0.975)=269
		},
		{
			name:        "tight_384m_container_overhigh_soft_capped_by_cgroup",
			budget:      YieldBudget{SoftLimitMiB: 360, CgroupLimitMiB: 384},
			wantStance:  336,
			wantHistory: 312,
		},
		{
			name:        "tight_384m_container_explicit_lower_honored",
			budget:      YieldBudget{SoftLimitMiB: 320, CgroupLimitMiB: 384, ExplicitMiB: 200},
			wantStance:  200,
			wantHistory: 200,
		},
		{
			name:        "tight_384m_container_explicit_overhigh_capped_by_cgroup",
			budget:      YieldBudget{SoftLimitMiB: 320, CgroupLimitMiB: 384, ExplicitMiB: 500},
			wantStance:  336,
			wantHistory: 312,
		},
		{
			name:        "small_256m_container_no_oom",
			budget:      YieldBudget{SoftLimitMiB: 184, CgroupLimitMiB: 256},
			wantStance:  193, // 63 MiB below 256 MiB
			wantHistory: 179, // 77 MiB below 256 MiB
		},
		{
			name:        "small_256m_container_headroom_capped_by_cgroup",
			budget:      YieldBudget{SoftLimitMiB: 217, CgroupLimitMiB: 256},
			wantStance:  208, // 256 - 48
			wantHistory: 184, // 256 - 72
		},
		{
			name:        "medium_512m_container_default_320m_soft",
			budget:      YieldBudget{SoftLimitMiB: 320, CgroupLimitMiB: 512},
			wantStance:  336,
			wantHistory: 312,
		},
		{
			name:        "medium_512m_container_420m_soft",
			budget:      YieldBudget{SoftLimitMiB: 420, CgroupLimitMiB: 512},
			wantStance:  441, // min(441, min(464, 450)) = 441
			wantHistory: 409, // min(409, min(440, 419)) = 409
		},
		{
			name:        "unlimited_host_default_320m",
			budget:      YieldBudget{SoftLimitMiB: 0, CgroupLimitMiB: 0},
			wantStance:  336,
			wantHistory: 312,
		},
		{
			name:        "unlimited_host_512m_soft",
			budget:      YieldBudget{SoftLimitMiB: 512, CgroupLimitMiB: 0},
			wantStance:  537,
			wantHistory: 499,
		},
		{
			name:        "unlimited_host_min_128m_soft",
			budget:      YieldBudget{SoftLimitMiB: 128, CgroupLimitMiB: 0},
			wantStance:  134,
			wantHistory: 128, // floor(128*0.975)=124 clamped up to YieldMinMiB=128
		},
		{
			name:        "unlimited_host_huge_soft_clamped_to_max",
			budget:      YieldBudget{SoftLimitMiB: 2048, CgroupLimitMiB: 0},
			wantStance:  YieldMaxMiB,
			wantHistory: YieldMaxMiB,
		},
		{
			name:        "unlimited_host_explicit_override",
			budget:      YieldBudget{SoftLimitMiB: 320, CgroupLimitMiB: 0, ExplicitMiB: 400},
			wantStance:  400,
			wantHistory: 400,
		},
		{
			name:        "offline_cli_380m_soft",
			budget:      YieldBudget{SoftLimitMiB: 380, CgroupLimitMiB: 0},
			wantStance:  399,
			wantHistory: 370,
		},
		{
			name:        "explicit_below_min_clamped_to_min",
			budget:      YieldBudget{SoftLimitMiB: 320, CgroupLimitMiB: 0, ExplicitMiB: 64},
			wantStance:  YieldMinMiB,
			wantHistory: YieldMinMiB,
		},
		{
			name:        "explicit_above_max_clamped_to_max",
			budget:      YieldBudget{SoftLimitMiB: 320, CgroupLimitMiB: 0, ExplicitMiB: 4096},
			wantStance:  YieldMaxMiB,
			wantHistory: YieldMaxMiB,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ComputeYieldThreshold(tc.budget, YieldProfileStance); got != tc.wantStance {
				t.Errorf("stance threshold = %d MiB, want %d MiB (budget=%+v)", got, tc.wantStance, tc.budget)
			}
			if got := ComputeYieldThreshold(tc.budget, YieldProfileHistory); got != tc.wantHistory {
				t.Errorf("history threshold = %d MiB, want %d MiB (budget=%+v)", got, tc.wantHistory, tc.budget)
			}
			if tc.budget.CgroupLimitMiB > 0 {
				if got := ComputeYieldThreshold(tc.budget, YieldProfileStance); got >= tc.budget.CgroupLimitMiB {
					t.Errorf("stance threshold %d must stay strictly below cgroup %d", got, tc.budget.CgroupLimitMiB)
				}
				if got := ComputeYieldThreshold(tc.budget, YieldProfileHistory); got >= tc.budget.CgroupLimitMiB {
					t.Errorf("history threshold %d must stay strictly below cgroup %d", got, tc.budget.CgroupLimitMiB)
				}
			}
		})
	}
}

func TestResolveYieldThresholdEnvAndGoMemLimit(t *testing.T) {
	// Save and restore global memguard state and Go runtime memory limit.
	mu.Lock()
	origActive := active
	origBase := baseLimitBytes
	origBaseSrc := baseSource
	active = Status{}
	baseLimitBytes = 0
	baseSource = ""
	mu.Unlock()
	origGoLim := debug.SetMemoryLimit(math.MaxInt64)
	t.Cleanup(func() {
		debug.SetMemoryLimit(origGoLim)
		mu.Lock()
		active = origActive
		baseLimitBytes = origBase
		baseSource = origBaseSrc
		mu.Unlock()
	})

	// 1) ENKEEP_MEMORY_LIMIT_MIB drives both profiles cleanly.
	t.Setenv(EnvMemoryLimitMiB, "320")
	t.Setenv(EnvStanceMemoryYieldMiB, "")
	if got := ResolveYieldThreshold(YieldProfileStance, 0); got != 336 {
		t.Fatalf("stance with ENKEEP_MEMORY_LIMIT_MIB=320: got %d, want 336", got)
	}
	if got := ResolveYieldThreshold(YieldProfileHistory, 0); got != 312 {
		t.Fatalf("history with ENKEEP_MEMORY_LIMIT_MIB=320: got %d, want 312", got)
	}

	// 2) ENKEEP_STANCE_MEMORY_YIELD_MIB overrides stance only; history stays adaptive.
	t.Setenv(EnvStanceMemoryYieldMiB, "280")
	if got := ResolveYieldThreshold(YieldProfileStance, 0); got != 280 {
		t.Fatalf("stance with ENKEEP_STANCE_MEMORY_YIELD_MIB=280: got %d, want 280", got)
	}
	if got := ResolveYieldThreshold(YieldProfileHistory, 0); got != 312 {
		t.Fatalf("history must ignore ENKEEP_STANCE_MEMORY_YIELD_MIB: got %d, want 312", got)
	}

	// 3) Out-of-range or malformed ENKEEP_STANCE_MEMORY_YIELD_MIB is ignored cleanly.
	for _, bad := range []string{"abc", "-10", "50", "2000"} {
		t.Setenv(EnvStanceMemoryYieldMiB, bad)
		if got := ResolveYieldThreshold(YieldProfileStance, 0); got != 336 {
			t.Fatalf("malformed/out-of-range ENKEEP_STANCE_MEMORY_YIELD_MIB=%q: got %d, want adaptive 336", bad, got)
		}
	}

	// 4) When ENKEEP_MEMORY_LIMIT_MIB is unset and Apply was not called, debug.SetMemoryLimit is observed.
	t.Setenv(EnvMemoryLimitMiB, "")
	t.Setenv(EnvStanceMemoryYieldMiB, "")
	debug.SetMemoryLimit(400 * MiB)
	if got := ResolveYieldThreshold(YieldProfileStance, 0); got != 420 {
		t.Fatalf("stance with debug.SetMemoryLimit(400MiB): got %d, want 420", got)
	}
	if got := ResolveYieldThreshold(YieldProfileHistory, 0); got != 390 {
		t.Fatalf("history with debug.SetMemoryLimit(400MiB): got %d, want 390", got)
	}

	// 5) When neither env nor GOMEMLIMIT is set, falls back cleanly to DefaultLimitMiB (320 -> 336 / 312).
	debug.SetMemoryLimit(math.MaxInt64)
	if got := ResolveYieldThreshold(YieldProfileStance, 0); got != 336 {
		t.Fatalf("stance fallback without limits: got %d, want 336", got)
	}
	if got := ResolveYieldThreshold(YieldProfileHistory, 0); got != 312 {
		t.Fatalf("history fallback without limits: got %d, want 312", got)
	}

	// 6) Explicit argument overrides adaptive and env for both profiles.
	t.Setenv(EnvStanceMemoryYieldMiB, "280")
	if got := ResolveYieldThreshold(YieldProfileStance, 250); got != 250 {
		t.Fatalf("stance explicit 250: got %d, want 250", got)
	}
	if got := ResolveYieldThreshold(YieldProfileHistory, 350); got != 350 {
		t.Fatalf("history explicit 350: got %d, want 350", got)
	}
}
