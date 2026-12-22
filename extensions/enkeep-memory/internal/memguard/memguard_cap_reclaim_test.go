package memguard

import (
	"fmt"
	"runtime/debug"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestComputeHardCapPrecedenceAndSources(t *testing.T) {
	cases := []struct {
		name         string
		extEnv       int64
		containerEnv int64
		cgroup       int64
		ceilingMiB   int
		wantMiB      int64
		wantSource   string
	}{
		{
			name:       "no_env_no_cgroup_uses_fallback_768m",
			wantMiB:    FallbackCeilingMiB,
			wantSource: CapSourceFallbackCeiling,
		},
		{
			name:       "explicit_ceiling_override_without_env_or_cgroup",
			ceilingMiB: 600,
			wantMiB:    600,
			wantSource: CapSourceFallbackCeiling,
		},
		{
			name:         "shared_container_2_5gib_scales_30pct_to_768m",
			containerEnv: 2560 * MiB,
			wantMiB:      768,
			wantSource:   CapSourceContainerShare,
		},
		{
			name:         "shared_container_2gib_scales_30pct_to_614m",
			containerEnv: 2048 * MiB,
			wantMiB:      614, // floor(2048 * 0.30)
			wantSource:   CapSourceContainerShare,
		},
		{
			name:         "shared_container_10gib_capped_by_fallback_768m",
			containerEnv: 10 * 1024 * MiB,
			wantMiB:      768,
			wantSource:   CapSourceFallbackCeiling,
		},
		{
			name:         "shared_container_4gib_with_ceiling_512m_override",
			containerEnv: 4 * 1024 * MiB,
			ceilingMiB:   512,
			wantMiB:      512,
			wantSource:   CapSourceFallbackCeiling,
		},
		{
			name:       "large_cgroup_2_5gib_treated_as_shared_container_never_exclusive",
			cgroup:     2560 * MiB,
			wantMiB:    768,
			wantSource: CapSourceContainerShare,
		},
		{
			name:       "medium_1gib_cgroup_no_inversion_capped_at_768m_fallback",
			cgroup:     1024 * MiB,
			wantMiB:    768,
			wantSource: CapSourceFallbackCeiling,
		},
		{
			name:         "explicit_shared_1gib_container_floors_at_default_320m",
			containerEnv: 1024 * MiB,
			wantMiB:      DefaultLimitMiB,
			wantSource:   CapSourceContainerShare,
		},
		{
			name:       "small_dedicated_cgroup_512m_uses_85pct",
			cgroup:     512 * MiB,
			wantMiB:    435, // floor(512 * 0.85)
			wantSource: CapSourceCgroup,
		},
		{
			name:         "ext_env_512m_beats_shared_container_2_5gib",
			extEnv:       512 * MiB,
			containerEnv: 2560 * MiB,
			wantMiB:      435,
			wantSource:   CapSourceExtEnv,
		},
		{
			name:         "min_wins_when_shared_container_tighter_than_ext_env",
			extEnv:       1024 * MiB, // 85% = 870 MiB
			containerEnv: 2048 * MiB, // 30% = 614 MiB
			wantMiB:      614,
			wantSource:   CapSourceContainerShare,
		},
		{
			name:       "explicit_ceiling_beats_ext_env_when_smaller",
			extEnv:     1024 * MiB, // 85% = 870 MiB
			ceilingMiB: 500,
			wantMiB:    500,
			wantSource: CapSourceFallbackCeiling,
		},
		{
			name:       "huge_ceiling_override_rejected_no_int64_overflow",
			ceilingMiB: 1 << 50,
			wantMiB:    FallbackCeilingMiB,
			wantSource: CapSourceFallbackCeiling,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotBytes, gotSource := ComputeHardCap(tc.extEnv, tc.containerEnv, tc.cgroup, tc.ceilingMiB)
			if gotBytes/MiB != tc.wantMiB || gotSource != tc.wantSource {
				t.Fatalf("ComputeHardCap(%d, %d, %d, %d) = (%dMiB, %q), want (%dMiB, %q)",
					tc.extEnv/MiB, tc.containerEnv/MiB, tc.cgroup/MiB, tc.ceilingMiB,
					gotBytes/MiB, gotSource, tc.wantMiB, tc.wantSource)
			}
		})
	}
}

func saveMemguardGlobals(t *testing.T) {
	t.Helper()
	mu.Lock()
	origActive := active
	origBase := baseLimitBytes
	origBaseSrc := baseSource
	origBoost := startupBoostActive
	origLogf := activeLogf
	origNow := nowFn
	origSample := sampleHeapFn
	origVerifyGC := headroomVerifyGCFn
	origReclaimGC := reclaimGCFn
	origReadCG := readCgroupLimitFn
	origLastReclaim := lastReclaim
	origLastEval := lastHeadroomEval
	origLastGC := lastHeadroomGC
	mu.Unlock()
	origLimit := debug.SetMemoryLimit(-1)
	origGOGC := debug.SetGCPercent(-1)
	debug.SetGCPercent(origGOGC)

	t.Cleanup(func() {
		debug.SetMemoryLimit(origLimit)
		debug.SetGCPercent(origGOGC)
		mu.Lock()
		active = origActive
		baseLimitBytes = origBase
		baseSource = origBaseSrc
		startupBoostActive = origBoost
		activeLogf = origLogf
		nowFn = origNow
		sampleHeapFn = origSample
		headroomVerifyGCFn = origVerifyGC
		reclaimGCFn = origReclaimGC
		readCgroupLimitFn = origReadCG
		lastReclaim = origLastReclaim
		lastHeadroomEval = origLastEval
		lastHeadroomGC = origLastGC
		mu.Unlock()
	})
}

func TestApplyAndLogsIncludeCapSource(t *testing.T) {
	saveMemguardGlobals(t)
	mu.Lock()
	readCgroupLimitFn = func() int64 { return 0 }
	mu.Unlock()

	t.Run("fallback_ceiling_caps_unbounded_headroom", func(t *testing.T) {
		t.Setenv(EnvMemoryLimitMiB, "")
		t.Setenv(EnvExtensionMemoryLimitBytes, "")
		t.Setenv(EnvContainerMemoryLimitBytes, "")
		t.Setenv(EnvMemoryCeilingMiB, "")

		var logs []string
		st := Apply(Config{
			Logf: func(format string, args ...any) {
				logs = append(logs, fmt.Sprintf(format, args...))
			},
		})
		if st.HardCapBytes != FallbackCeilingMiB*MiB || st.CapSource != CapSourceFallbackCeiling {
			t.Fatalf("unexpected fallback hard cap: %+v", st)
		}
		if len(logs) == 0 || !strings.Contains(logs[0], "cap_source=fallback_ceiling") {
			t.Fatalf("Apply log missing cap_source=fallback_ceiling: %v", logs)
		}

		// Huge live heap cannot raise GOMEMLIMIT past 768 MiB fallback ceiling.
		mu.Lock()
		sampleHeapFn = func() (uint64, uint64) { return 700 * uint64(MiB), 60 * uint64(MiB) }
		mu.Unlock()
		lim, adj := EnsureHeadroomForLiveHeap(0)
		if !adj || lim != FallbackCeilingMiB*MiB {
			t.Fatalf("headroom should cap at 768 MiB, got lim=%dMiB adj=%v", lim/MiB, adj)
		}
		if len(logs) < 2 || !strings.Contains(logs[len(logs)-1], "cap_source=fallback_ceiling") {
			t.Fatalf("headroom log missing cap_source=fallback_ceiling: %v", logs)
		}
	})

	t.Run("container_share_from_2_5gib_env", func(t *testing.T) {
		t.Setenv(EnvMemoryLimitMiB, "")
		t.Setenv(EnvExtensionMemoryLimitBytes, "")
		t.Setenv(EnvContainerMemoryLimitBytes, fmt.Sprintf("%d", 2560*MiB))
		t.Setenv(EnvMemoryCeilingMiB, "")

		var logs []string
		st := Apply(Config{
			Logf: func(format string, args ...any) {
				logs = append(logs, fmt.Sprintf(format, args...))
			},
		})
		if st.HardCapBytes != 768*MiB || st.CapSource != CapSourceContainerShare {
			t.Fatalf("unexpected container_share hard cap: %+v", st)
		}
		if len(logs) == 0 || !strings.Contains(logs[0], "cap_source=container_share") {
			t.Fatalf("Apply log missing cap_source=container_share: %v", logs)
		}
	})

	t.Run("ext_env_exclusive_quota_512m", func(t *testing.T) {
		t.Setenv(EnvMemoryLimitMiB, "")
		t.Setenv(EnvExtensionMemoryLimitBytes, fmt.Sprintf("%d", 512*MiB))
		t.Setenv(EnvContainerMemoryLimitBytes, fmt.Sprintf("%d", 2560*MiB))
		t.Setenv(EnvMemoryCeilingMiB, "")

		var logs []string
		st := Apply(Config{
			Logf: func(format string, args ...any) {
				logs = append(logs, fmt.Sprintf(format, args...))
			},
		})
		if st.HardCapBytes/MiB != 435 || st.CapSource != CapSourceExtEnv {
			t.Fatalf("unexpected ext_env hard cap: %+v", st)
		}
		if len(logs) == 0 || !strings.Contains(logs[0], "cap_source=ext_env") {
			t.Fatalf("Apply log missing cap_source=ext_env: %v", logs)
		}
	})
}

func TestReclaimDownConvergeWith20PercentHysteresis(t *testing.T) {
	saveMemguardGlobals(t)

	cur := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	postGCLive := uint64(350 * MiB)
	postGCNonHeap := uint64(10 * MiB)
	var logs []string

	mu.Lock()
	active = Status{
		LimitBytes:   640 * MiB,
		LimitMiB:     640,
		GOGC:         DefaultGOGC, // factor = 1.5
		Source:       "default+headroom",
		HardCapBytes: FallbackCeilingMiB * MiB,
		CapSource:    CapSourceFallbackCeiling,
	}
	baseLimitBytes = 320 * MiB
	baseSource = "default"
	lastReclaim = time.Time{}
	lastHeadroomEval = time.Time{}
	lastHeadroomGC = time.Time{}
	nowFn = func() time.Time { return cur }
	reclaimGCFn = func() (uint64, uint64) { return postGCLive, postGCNonHeap }
	activeLogf = func(format string, args ...any) {
		logs = append(logs, fmt.Sprintf(format, args...))
	}
	mu.Unlock()
	debug.SetMemoryLimit(640 * MiB)

	// 1. Inside 20% hysteresis band: desired = 350*1.5 + 10 = 535 MiB >= 640*0.80 (512 MiB) -> no down-converge.
	if !Reclaim("phase-hysteresis-hold") {
		t.Fatal("expected Reclaim to execute")
	}
	if st := Current(); st.LimitBytes != 640*MiB {
		t.Fatalf("inside 20%% hysteresis band should hold 640 MiB, got %d MiB", st.LimitBytes/MiB)
	}

	// 2. Drops past 20% hysteresis: live=240, nonHeap=20 -> desired = 240*1.5 + 20 = 380 MiB < 512 MiB.
	// Should down-converge smoothly to 380 MiB (> base 320 MiB) and keep "+headroom".
	cur = cur.Add(ReclaimCooldown + time.Second)
	postGCLive = 240 * uint64(MiB)
	postGCNonHeap = 20 * uint64(MiB)
	if !Reclaim("phase-step-down") {
		t.Fatal("expected second Reclaim to execute")
	}
	if st := Current(); st.LimitBytes != 380*MiB || st.Source != "default+headroom" {
		t.Fatalf("expected smooth down-converge to 380 MiB (default+headroom), got %+v", st)
	}
	if got := debug.SetMemoryLimit(-1); got != 380*MiB {
		t.Fatalf("runtime GOMEMLIMIT = %d MiB, want 380 MiB", got/MiB)
	}
	if len(logs) == 0 || !strings.Contains(logs[len(logs)-1], "reclaim down-converge") || !strings.Contains(logs[len(logs)-1], "cap_source=fallback_ceiling") {
		t.Fatalf("expected down-converge log with cap_source, got %v", logs)
	}

	// 3. Drops below base limit: live=100, nonHeap=10 -> desired = max(150,164)+10 = 174 MiB < 380*0.80 (304 MiB).
	// Should floor cleanly at baseLimitBytes (320 MiB) and restore Source="default".
	cur = cur.Add(ReclaimCooldown + time.Second)
	postGCLive = 100 * uint64(MiB)
	postGCNonHeap = 10 * uint64(MiB)
	if !Reclaim("phase-back-to-base") {
		t.Fatal("expected third Reclaim to execute")
	}
	if st := Current(); st.LimitBytes != 320*MiB || st.Source != "default" {
		t.Fatalf("expected down-converge to base 320 MiB (default), got %+v", st)
	}
	if got := debug.SetMemoryLimit(-1); got != 320*MiB {
		t.Fatalf("runtime GOMEMLIMIT = %d MiB, want 320 MiB", got/MiB)
	}
}

func TestEnsureHeadroomThrottledVerifiesWithGCBeforeRaising(t *testing.T) {
	saveMemguardGlobals(t)

	cur := time.Date(2026, 12, 21, 11, 0, 0, 0, time.UTC)
	sampleLive := uint64(300 * MiB)
	sampleNonHeap := uint64(20 * MiB)
	postGCLive := uint64(120 * MiB)
	postGCNonHeap := uint64(20 * MiB)
	verifyCalls := 0

	mu.Lock()
	active = Status{
		LimitBytes:   320 * MiB,
		LimitMiB:     320,
		GOGC:         DefaultGOGC,
		Source:       "default",
		HardCapBytes: FallbackCeilingMiB * MiB,
		CapSource:    CapSourceFallbackCeiling,
	}
	baseLimitBytes = 320 * MiB
	baseSource = "default"
	lastHeadroomEval = time.Time{}
	lastHeadroomGC = time.Time{}
	nowFn = func() time.Time { return cur }
	sampleHeapFn = func() (uint64, uint64) { return sampleLive, sampleNonHeap }
	headroomVerifyGCFn = func() (uint64, uint64) {
		verifyCalls++
		return postGCLive, postGCNonHeap
	}
	activeLogf = nil
	mu.Unlock()
	debug.SetMemoryLimit(320 * MiB)

	// 1. Transient garbage: pre-GC sample is 300+20 > 80% of 320, but post-GC drops to 120+20 -> NO raise.
	lim, adj := EnsureHeadroomThrottled()
	if adj || lim != 320*MiB || verifyCalls != 1 {
		t.Fatalf("transient garbage should not raise GOMEMLIMIT after GC verification: lim=%dMiB adj=%v verifyCalls=%d", lim/MiB, adj, verifyCalls)
	}

	// 2. Inside HeadroomGCCooldown (15s), after HeadroomEvalCooldown (2s): must not re-run GC; raises directly.
	cur = cur.Add(HeadroomEvalCooldown + time.Second)
	lim2, adj2 := EnsureHeadroomThrottled()
	if !adj2 || lim2/MiB != 470 || verifyCalls != 1 {
		t.Fatalf("within GC cooldown expected direct raise to 470 MiB without second GC: lim=%dMiB adj=%v verifyCalls=%d", lim2/MiB, adj2, verifyCalls)
	}

	// 3. After HeadroomGCCooldown expires, genuine high live heap triggers second verification GC and caps at 768 MiB.
	cur = cur.Add(HeadroomGCCooldown + time.Second)
	sampleLive = 650 * uint64(MiB)
	sampleNonHeap = 40 * uint64(MiB)
	postGCLive = 600 * uint64(MiB)
	postGCNonHeap = 40 * uint64(MiB)
	lim3, adj3 := EnsureHeadroomThrottled()
	if !adj3 || lim3 != FallbackCeilingMiB*MiB || verifyCalls != 2 {
		t.Fatalf("after GC cooldown expected second verify GC and hard cap at 768 MiB: lim=%dMiB adj=%v verifyCalls=%d", lim3/MiB, adj3, verifyCalls)
	}
}

func TestResolveRuntimeBudgetConsumesHardCapAndSharedContainerShare(t *testing.T) {
	saveMemguardGlobals(t)
	mu.Lock()
	readCgroupLimitFn = func() int64 { return 0 }
	active = Status{}
	baseLimitBytes = 0
	baseSource = ""
	mu.Unlock()

	t.Run("shared_container_2_5gib_never_treated_as_exclusive", func(t *testing.T) {
		t.Setenv(EnvMemoryLimitMiB, "")
		t.Setenv(EnvExtensionMemoryLimitBytes, "")
		t.Setenv(EnvContainerMemoryLimitBytes, fmt.Sprintf("%d", 2560*MiB))
		t.Setenv(EnvMemoryCeilingMiB, "")

		b := ResolveRuntimeBudget()
		if b.CgroupLimitMiB != 768 {
			t.Fatalf("shared 2.5 GiB container CgroupLimitMiB = %d, want 768", b.CgroupLimitMiB)
		}
		if got := ResolveYieldThreshold(YieldProfileStance, 900); got != 675 {
			t.Fatalf("stance yield cap under 2.5 GiB shared container = %d, want 675", got)
		}
		if got := ResolveYieldThreshold(YieldProfileHistory, 900); got != 629 {
			t.Fatalf("history yield cap under 2.5 GiB shared container = %d, want 629", got)
		}
	})

	t.Run("ext_env_512m_controls_yield_wall", func(t *testing.T) {
		t.Setenv(EnvMemoryLimitMiB, "")
		t.Setenv(EnvExtensionMemoryLimitBytes, fmt.Sprintf("%d", 512*MiB))
		t.Setenv(EnvContainerMemoryLimitBytes, fmt.Sprintf("%d", 2560*MiB))
		t.Setenv(EnvMemoryCeilingMiB, "")

		b := ResolveRuntimeBudget()
		if b.CgroupLimitMiB != 512 {
			t.Fatalf("ext_env 512 MiB CgroupLimitMiB = %d, want 512", b.CgroupLimitMiB)
		}
		if got := ResolveYieldThreshold(YieldProfileStance, 600); got != 450 {
			t.Fatalf("stance yield cap under 512 MiB ext_env = %d, want 450", got)
		}
		if got := ResolveYieldThreshold(YieldProfileHistory, 600); got != 419 {
			t.Fatalf("history yield cap under 512 MiB ext_env = %d, want 419", got)
		}
	})

	t.Run("apply_active_exposes_fallback_ceiling_768m_to_yield", func(t *testing.T) {
		t.Setenv(EnvMemoryLimitMiB, "")
		t.Setenv(EnvExtensionMemoryLimitBytes, "")
		t.Setenv(EnvContainerMemoryLimitBytes, "")
		t.Setenv(EnvMemoryCeilingMiB, "")

		Apply(Config{})
		b := ResolveRuntimeBudget()
		if b.CgroupLimitMiB != FallbackCeilingMiB {
			t.Fatalf("Apply fallback CgroupLimitMiB = %d, want %d", b.CgroupLimitMiB, FallbackCeilingMiB)
		}
	})
}

func TestMemguardConcurrentRace(t *testing.T) {
	saveMemguardGlobals(t)
	mu.Lock()
	readCgroupLimitFn = func() int64 { return 0 }
	sampleHeapFn = func() (uint64, uint64) { return 200 * uint64(MiB), 20 * uint64(MiB) }
	headroomVerifyGCFn = func() (uint64, uint64) { return 180 * uint64(MiB), 20 * uint64(MiB) }
	reclaimGCFn = func() (uint64, uint64) { return 150 * uint64(MiB), 20 * uint64(MiB) }
	mu.Unlock()
	Apply(Config{})

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := range 25 {
				switch (id + j) % 4 {
				case 0:
					EnsureHeadroomThrottled()
				case 1:
					Reclaim("race")
				case 2:
					_ = Current()
				default:
					_ = ResolveRuntimeBudget()
				}
			}
		}(i)
	}
	wg.Wait()
}

// TestHardCapGuardrailsOverflowMinBytesAnd1GiBContainer verifies input validation and container sizing:
//  1. Oversized ENKEEP_MEMORY_CEILING_MIB cannot overflow int64 or bypass the 768 MiB ceiling.
//  2. Tiny byte values (< MinLimitMiB*MiB, e.g. MiB mistyped as bytes) are ignored safely.
//  3. A 1 GiB cgroup container (without platform env) does not invert HardCap < DefaultLimitMiB
//     or drop yield thresholds below DefaultLimitMiB.
func TestHardCapGuardrailsOverflowMinBytesAnd1GiBContainer(t *testing.T) {
	saveMemguardGlobals(t)
	mu.Lock()
	readCgroupLimitFn = func() int64 { return 0 }
	mu.Unlock()

	t.Run("huge_ceiling_env_ignored_no_overflow", func(t *testing.T) {
		t.Setenv(EnvMemoryLimitMiB, "")
		t.Setenv(EnvExtensionMemoryLimitBytes, "")
		t.Setenv(EnvContainerMemoryLimitBytes, "")
		t.Setenv(EnvMemoryCeilingMiB, "9223372036854775807")

		st := Apply(Config{})
		if st.HardCapBytes != FallbackCeilingMiB*MiB || st.CapSource != CapSourceFallbackCeiling {
			t.Fatalf("huge ceiling env should fall back to 768 MiB, got %+v", st)
		}
	})

	t.Run("tiny_byte_envs_ignored_safely", func(t *testing.T) {
		t.Setenv(EnvMemoryLimitMiB, "")
		t.Setenv(EnvExtensionMemoryLimitBytes, "768")
		t.Setenv(EnvContainerMemoryLimitBytes, "2560")
		t.Setenv(EnvMemoryCeilingMiB, "")

		st := Apply(Config{})
		if st.ExtLimitBytes != 0 || st.ContainerLimitBytes != 0 {
			t.Fatalf("tiny byte env values should be ignored, got ext=%d container=%d", st.ExtLimitBytes, st.ContainerLimitBytes)
		}
		if st.HardCapBytes != FallbackCeilingMiB*MiB || st.CapSource != CapSourceFallbackCeiling {
			t.Fatalf("expected 768 MiB fallback when tiny byte envs ignored, got %+v", st)
		}
		if b := ResolveRuntimeBudget(); b.CgroupLimitMiB != FallbackCeilingMiB {
			t.Fatalf("ResolveRuntimeBudget().CgroupLimitMiB = %d, want %d", b.CgroupLimitMiB, FallbackCeilingMiB)
		}
	})

	t.Run("1gib_cgroup_container_no_cliff_or_yield_inversion", func(t *testing.T) {
		t.Setenv(EnvMemoryLimitMiB, "")
		t.Setenv(EnvExtensionMemoryLimitBytes, "")
		t.Setenv(EnvContainerMemoryLimitBytes, "")
		t.Setenv(EnvMemoryCeilingMiB, "")
		mu.Lock()
		readCgroupLimitFn = func() int64 { return 1024 * MiB }
		mu.Unlock()

		st := Apply(Config{})
		if st.LimitMiB != DefaultLimitMiB {
			t.Fatalf("1 GiB cgroup soft limit = %d MiB, want %d MiB", st.LimitMiB, DefaultLimitMiB)
		}
		if st.HardCapBytes != FallbackCeilingMiB*MiB || st.HardCapBytes < st.LimitBytes {
			t.Fatalf("1 GiB cgroup HardCap inverted or wrong: %+v", st)
		}
		b := ResolveRuntimeBudget()
		if b.CgroupLimitMiB != FallbackCeilingMiB {
			t.Fatalf("1 GiB cgroup yield wall = %d MiB, want %d MiB", b.CgroupLimitMiB, FallbackCeilingMiB)
		}
		if got := ResolveYieldThreshold(YieldProfileStance, 0); got != 336 {
			t.Fatalf("1 GiB cgroup stance yield = %d MiB, want 336 MiB", got)
		}
		if got := ResolveYieldThreshold(YieldProfileHistory, 0); got != 312 {
			t.Fatalf("1 GiB cgroup history yield = %d MiB, want 312 MiB", got)
		}
	})
}
