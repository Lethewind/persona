package memguard

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"
	"time"
)

func TestComputeLimitMatrix(t *testing.T) {
	cases := []struct {
		name       string
		envMiB     int
		cfgMiB     int
		cgroupMiB  int64
		wantMiB    int64
		wantSource string
	}{
		{"env_override_wins", 512, 256, 384, 512, "env"},
		{"env_below_min_ignored_falls_to_cfg", 64, 256, 384, 256, "config"},
		{"cfg_override_wins_over_cgroup", 0, 200, 512, 200, "config"},
		{"small_cgroup_512_capped_at_320", 0, 0, 512, 320, "cgroup"},
		{"small_cgroup_384_takes_72pct", 0, 0, 384, 276, "cgroup"}, // int64(384*MiB*0.72)/MiB == 276
		{"small_cgroup_256_takes_72pct", 0, 0, 256, 184, "cgroup"},
		{"small_cgroup_768_capped_at_320", 0, 0, 768, 320, "cgroup"},
		{"large_shared_cgroup_4096_defaults_320", 0, 0, 4096, 320, "default"},
		{"non_linux_no_cgroup_defaults_320", 0, 0, 0, 320, "default"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotBytes, gotSource := ComputeLimit(tc.envMiB, tc.cfgMiB, tc.cgroupMiB*MiB)
			if gotSource != tc.wantSource {
				t.Fatalf("source=%q, want %q (bytes=%d)", gotSource, tc.wantSource, gotBytes)
			}
			if gotMiB := gotBytes / MiB; gotMiB != tc.wantMiB {
				t.Fatalf("limit=%d MiB, want %d MiB", gotMiB, tc.wantMiB)
			}
		})
	}
}

func TestParseCgroupLimit(t *testing.T) {
	if n := parseCgroupLimit("max\n"); n != 0 {
		t.Fatalf("max -> %d, want 0", n)
	}
	if n := parseCgroupLimit("9223372036854771712\n"); n != 0 {
		t.Fatalf("unlimited v1 sentinel -> %d, want 0", n)
	}
	if n := parseCgroupLimit("536870912\n"); n != 512*MiB {
		t.Fatalf("512MiB -> %d", n)
	}
	if n := parseCgroupLimit("not-a-number"); n != 0 {
		t.Fatalf("invalid -> %d, want 0", n)
	}
	// Values exceeding host physical memory are ignored as unlimited sentinels.
	if n := parseCgroupLimitWithHost("34359738368\n", 16*1024*MiB); n != 0 {
		t.Fatalf("exceeds host RAM (32GiB > 16GiB) -> %d, want 0", n)
	}
	if n := parseCgroupLimitWithHost("536870912\n", 16*1024*MiB); n != 512*MiB {
		t.Fatalf("within host RAM -> %d, want 512MiB", n)
	}
	if mem := parseProcMemTotal(strings.NewReader("MemTotal:       16777216 kB\nMemFree: 100 kB\n")); mem != 16*1024*MiB {
		t.Fatalf("parseProcMemTotal -> %d, want 16GiB", mem)
	}

	// Verify cgroup v2 precedence and v1 fallback with host-RAM sentinel filtering.
	dir := t.TempDir()
	v2 := filepath.Join(dir, "memory.max")
	v1 := filepath.Join(dir, "memory.limit_in_bytes")
	_ = os.WriteFile(v2, []byte("max\n"), 0o600)
	_ = os.WriteFile(v1, []byte("536870912\n"), 0o600)
	if got := readCgroupMemoryLimitFrom(v2, v1, 8*1024*MiB); got != 512*MiB {
		t.Fatalf("v2=max should fall back to v1=512MiB, got %d", got)
	}
	_ = os.WriteFile(v2, []byte("1073741824\n"), 0o600)
	if got := readCgroupMemoryLimitFrom(v2, v1, 8*1024*MiB); got != 1024*MiB {
		t.Fatalf("v2=1GiB should win over v1, got %d", got)
	}
	_ = os.WriteFile(v2, []byte("17179869184\n"), 0o600) // 16GiB > 8GiB host RAM
	_ = os.WriteFile(v1, []byte("17179869184\n"), 0o600)
	if got := readCgroupMemoryLimitFrom(v2, v1, 8*1024*MiB); got != 0 {
		t.Fatalf("both > host RAM should return 0, got %d", got)
	}
}

func TestReclaimCooldown(t *testing.T) {
	origNow := nowFn
	t.Cleanup(func() {
		mu.Lock()
		nowFn = origNow
		lastReclaim = time.Time{}
		mu.Unlock()
	})

	cur := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	mu.Lock()
	lastReclaim = time.Time{}
	nowFn = func() time.Time { return cur }
	mu.Unlock()

	if !Reclaim("startup") {
		t.Fatal("first Reclaim should execute")
	}
	cur = cur.Add(10 * time.Second)
	if Reclaim("daily") {
		t.Fatal("Reclaim inside 30s cooldown should be skipped")
	}
	cur = cur.Add(21 * time.Second)
	if !Reclaim("weekly") {
		t.Fatal("Reclaim after 30s cooldown should execute")
	}
}

func TestParseProcStatusAndHeartbeat(t *testing.T) {
	raw := `Name:	enkeep-memory
VmPeak:	  400000 kB
VmHWM:	  196608 kB
VmRSS:	  131072 kB
VmSwap:	    4096 kB
Threads:	8
`
	rss, hwm, swap := ParseProcStatus(strings.NewReader(raw))
	if rss != 128*MiB || hwm != 192*MiB || swap != 4*MiB {
		t.Fatalf("got rss=%d hwm=%d swap=%d", rss, hwm, swap)
	}
	hb := FormatHeartbeat("daily", "5/10", RuntimeSample{
		VmRSSBytes:     rss,
		VmHWMBytes:     hwm,
		VmSwapBytes:    swap,
		HeapAllocBytes: 64 * uint64(MiB),
		LimitBytes:     320 * MiB,
	}, 12_500_000, 3_200_000, 4)
	for _, want := range []string{
		"stage=daily", "progress=5/10", "rss_mib=128", "hwm_mib=192", "swap_mib=4",
		"heap_mib=64", "limit_mib=320", "state_mb=12.5", "events_mb=3.2", "archives=4",
	} {
		if !strings.Contains(hb, want) {
			t.Errorf("heartbeat missing %q: %s", want, hb)
		}
	}
}

func TestEvaluateHealthThresholds(t *testing.T) {
	origNow := nowFn
	t.Cleanup(func() {
		mu.Lock()
		nowFn = origNow
		rssHighSince = time.Time{}
		mu.Unlock()
	})
	cur := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	mu.Lock()
	rssHighSince = time.Time{}
	nowFn = func() time.Time { return cur }
	mu.Unlock()

	// Healthy baseline -> zero alerts.
	okHealth := EvaluateHealth(RuntimeSample{
		VmRSSBytes: 200 * MiB,
		LimitBytes: 320 * MiB,
		GOGC:       DefaultGOGC,
	}, 40*MiB, 8*MiB, 2, 4*MiB)
	if len(okHealth.Alerts) != 0 {
		t.Fatalf("healthy baseline got unexpected alerts: %+v", okHealth.Alerts)
	}

	// WARN tier: events > 32 MiB, state > 110 MiB, VmRSS > 85% of 320 MiB (280 MiB = 87.5%).
	warnHealth := EvaluateHealth(RuntimeSample{
		VmRSSBytes: 280 * MiB,
		LimitBytes: 320 * MiB,
		GOGC:       DefaultGOGC,
	}, 120*MiB, 40*MiB, 3, 12*MiB)
	if len(warnHealth.Alerts) != 3 {
		t.Fatalf("expected 3 WARN alerts, got %+v", warnHealth.Alerts)
	}
	for _, al := range warnHealth.Alerts {
		if al.Level != "WARN" {
			t.Errorf("expected WARN level, got %+v", al)
		}
	}

	// Sustained high RSS (> 2m) + ALERT tier for events (> 64 MiB) and state (> 150 MiB).
	cur = cur.Add(3 * time.Minute)
	alertHealth := EvaluateHealth(RuntimeSample{
		VmRSSBytes: 290 * MiB,
		LimitBytes: 320 * MiB,
		GOGC:       DefaultGOGC,
	}, 160*MiB, 70*MiB, 4, 20*MiB)
	if alertHealth.RSSHighSustained < 2*time.Minute {
		t.Fatalf("expected RSSHighSustained >= 2m, got %v", alertHealth.RSSHighSustained)
	}
	levels := map[string]string{}
	for _, al := range alertHealth.Alerts {
		levels[al.Metric] = al.Level
	}
	if levels["events"] != "ALERT" || levels["state"] != "ALERT" || levels["rss"] != "WARN" {
		t.Fatalf("unexpected alert levels: %+v (%+v)", levels, alertHealth.Alerts)
	}
}

func TestEnsureHeadroomForLiveHeap(t *testing.T) {
	// Pure formula checks: max(live * max(1.35, 1 + gogc/100), live + MinHeadroomBytes) + nonHeap, capped by floor(0.85 * cgroup).
	if lim, adj, capCG := ComputeHeadroomLimit(200*MiB, 0, 140*uint64(MiB), 10*uint64(MiB), 50); adj || capCG || lim != 200*MiB {
		t.Fatalf("live+nonHeap <= 80%% should be no-op: lim=%d adj=%v cap=%v", lim, adj, capCG)
	}
	// Non-heap pushes live+nonHeap over 80%: live=140, nonHeap=30 -> 170 > 160; target = max(140*1.5=210, 140+64=204) + 30 = 240 MiB.
	if lim, adj, capCG := ComputeHeadroomLimit(200*MiB, 0, 140*uint64(MiB), 30*uint64(MiB), 50); !adj || capCG || lim/MiB != 240 {
		t.Fatalf("nonHeap+GOGC=50 target expected 240 MiB: lim=%dMiB adj=%v cap=%v", lim/MiB, adj, capCG)
	}
	// GOGC=20 (< 35%) uses floor factor 1.35: live=220, nonHeap=20 -> max(297, 284) + 20 = 317 MiB.
	if lim, adj, capCG := ComputeHeadroomLimit(200*MiB, 0, 220*uint64(MiB), 20*uint64(MiB), 20); !adj || capCG || lim/MiB != 317 {
		t.Fatalf("GOGC=20 should use 1.35 factor (317 MiB): lim=%dMiB adj=%v cap=%v", lim/MiB, adj, capCG)
	}
	// Small live heap triggers MinHeadroomBytes (64 MiB): live=100, nonHeap=20, gogc=20 -> max(135, 164)+20 = 184 MiB.
	if lim, adj, capCG := ComputeHeadroomLimit(140*MiB, 0, 100*uint64(MiB), 20*uint64(MiB), 20); !adj || capCG || lim/MiB != 184 {
		t.Fatalf("small live heap should honor minHeadroom (184 MiB): lim=%dMiB adj=%v cap=%v", lim/MiB, adj, capCG)
	}
	// Tighter cgroup 300 MiB hard-caps at floor(0.85 * 300 MiB) = 255 MiB.
	if lim, adj, capCG := ComputeHeadroomLimit(200*MiB, 300*MiB, 220*uint64(MiB), 20*uint64(MiB), 50); !adj || !capCG || lim/MiB != 255 {
		t.Fatalf("tighter cgroup 300MiB should cap at 85%% (255 MiB): lim=%dMiB adj=%v cap=%v", lim/MiB, adj, capCG)
	}
	// Cgroup ceiling below softLimit never lowers softLimit.
	if lim, adj, capCG := ComputeHeadroomLimit(200*MiB, 220*MiB, 190*uint64(MiB), 10*uint64(MiB), 50); adj || !capCG || lim != 200*MiB {
		t.Fatalf("cgroup ceiling below softLimit should not lower softLimit: lim=%dMiB adj=%v cap=%v", lim/MiB, adj, capCG)
	}

	// Stateful EnsureHeadroomForLiveHeap + EnsureHeadroomThrottled checks.
	mu.Lock()
	origActive := active
	origBase := baseLimitBytes
	origBaseSrc := baseSource
	origLogf := activeLogf
	origNow := nowFn
	origSample := sampleHeapFn
	origLastEval := lastHeadroomEval
	mu.Unlock()
	origLimit := debug.SetMemoryLimit(-1)
	t.Cleanup(func() {
		debug.SetMemoryLimit(origLimit)
		mu.Lock()
		active = origActive
		baseLimitBytes = origBase
		baseSource = origBaseSrc
		activeLogf = origLogf
		nowFn = origNow
		sampleHeapFn = origSample
		lastHeadroomEval = origLastEval
		mu.Unlock()
	})

	cur := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	sampleLive := uint64(140 * MiB)
	sampleNonHeap := uint64(10 * MiB)
	sampleCalls := 0
	var logs []string
	mu.Lock()
	active = Status{LimitBytes: 200 * MiB, LimitMiB: 200, GOGC: DefaultGOGC, Source: "default", CgroupBytes: 0}
	baseLimitBytes = 200 * MiB
	baseSource = "default"
	lastHeadroomEval = time.Time{}
	nowFn = func() time.Time { return cur }
	sampleHeapFn = func() (uint64, uint64) {
		sampleCalls++
		return sampleLive, sampleNonHeap
	}
	activeLogf = func(format string, args ...any) {
		logs = append(logs, fmt.Sprintf(format, args...))
	}
	mu.Unlock()

	// Below 80% -> no adjustment, no WARN log.
	if lim, adj := EnsureHeadroomForLiveHeap(140 * uint64(MiB)); adj || lim != 200*MiB || len(logs) != 0 {
		t.Fatalf("below threshold unexpectedly adjusted: lim=%d adj=%v logs=%v", lim, adj, logs)
	}
	// Above 80% with GOGC=50 and nonHeap=10MiB -> 200*1.5 + 10 = 310 MiB and WARN logged.
	lim, adj := EnsureHeadroomForLiveHeap(200 * uint64(MiB))
	if !adj || lim/MiB != 310 {
		t.Fatalf("expected headroom raise to 310 MiB, got lim=%dMiB adj=%v", lim/MiB, adj)
	}
	if got := debug.SetMemoryLimit(-1); got != lim {
		t.Fatalf("runtime GOMEMLIMIT=%d, want %d", got, lim)
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "WARN memguard:") {
		t.Fatalf("expected structured WARN log, got %v", logs)
	}

	// Throttled check inside 2s cooldown must NOT re-sample or adjust even when live heap jumps.
	sampleLive = 300 * uint64(MiB)
	sampleNonHeap = 40 * uint64(MiB)
	beforeCalls := sampleCalls
	cur = cur.Add(1 * time.Second)
	if lim2, adj2 := EnsureHeadroomThrottled(); adj2 || lim2 != lim || sampleCalls != beforeCalls {
		t.Fatalf("inside 2s throttle unexpectedly evaluated: lim=%dMiB adj=%v calls=%d/%d", lim2/MiB, adj2, sampleCalls, beforeCalls)
	}
	// After >= 2s cooldown, EnsureHeadroomThrottled evaluates and raises to 300*1.5 + 40 = 490 MiB.
	cur = cur.Add(2 * time.Second)
	lim3, adj3 := EnsureHeadroomThrottled()
	if !adj3 || lim3/MiB != 490 || sampleCalls != beforeCalls+1 {
		t.Fatalf("after 2s throttle expected raise to 490 MiB: lim=%dMiB adj=%v calls=%d/%d", lim3/MiB, adj3, sampleCalls, beforeCalls+1)
	}
}

func TestStartupEstimateAndPostOpenConverge(t *testing.T) {
	// Pure startup estimate checks (3x file size, cgroup 0.85 hard cap).
	if lim, raised, capCG := ComputeStartupLimit(320*MiB, 0, 80*MiB); raised || capCG || lim != 320*MiB {
		t.Fatalf("80MiB*3=240MiB <= 320MiB should not raise: lim=%dMiB raised=%v cap=%v", lim/MiB, raised, capCG)
	}
	if lim, raised, capCG := ComputeStartupLimit(320*MiB, 0, 150*MiB); !raised || capCG || lim != 450*MiB {
		t.Fatalf("150MiB*3 should raise to 450MiB: lim=%dMiB raised=%v cap=%v", lim/MiB, raised, capCG)
	}
	if lim, raised, capCG := ComputeStartupLimit(320*MiB, 512*MiB, 200*MiB); !raised || !capCG || lim/MiB != 435 {
		t.Fatalf("512MiB cgroup should hard-cap startup estimate at floor(0.85*512)=435MiB: lim=%dMiB raised=%v cap=%v", lim/MiB, raised, capCG)
	}

	mu.Lock()
	origActive := active
	origBase := baseLimitBytes
	origBaseSrc := baseSource
	origBoost := startupBoostActive
	origLogf := activeLogf
	mu.Unlock()
	origLimit := debug.SetMemoryLimit(-1)
	t.Cleanup(func() {
		debug.SetMemoryLimit(origLimit)
		mu.Lock()
		active = origActive
		baseLimitBytes = origBase
		baseSource = origBaseSrc
		startupBoostActive = origBoost
		activeLogf = origLogf
		mu.Unlock()
	})

	mu.Lock()
	active = Status{LimitBytes: 320 * MiB, LimitMiB: 320, GOGC: DefaultGOGC, Source: "default", CgroupBytes: 0}
	baseLimitBytes = 320 * MiB
	baseSource = "default"
	startupBoostActive = false
	activeLogf = nil
	mu.Unlock()
	debug.SetMemoryLimit(320 * MiB)

	lim, raised := PrepareStartupLimit(200 * MiB)
	if !raised || lim != 600*MiB {
		t.Fatalf("PrepareStartupLimit(200MiB) = %dMiB, %v; want 600MiB, true", lim/MiB, raised)
	}
	if got := debug.SetMemoryLimit(-1); got != 600*MiB {
		t.Fatalf("runtime GOMEMLIMIT after PrepareStartupLimit = %dMiB, want 600MiB", got/MiB)
	}

	// ConvergeAfterStartup runs GC + FreeOSMemory and converges back to base 320 MiB when live heap is small.
	st := ConvergeAfterStartup()
	if st.LimitBytes != 320*MiB || st.Source != "default" {
		t.Fatalf("ConvergeAfterStartup did not converge back to base 320 MiB: %+v", st)
	}
	if got := debug.SetMemoryLimit(-1); got != 320*MiB {
		t.Fatalf("runtime GOMEMLIMIT after ConvergeAfterStartup = %dMiB, want 320MiB", got/MiB)
	}
}

func TestComputeOfflineLimitMiB(t *testing.T) {
	cases := []struct {
		name      string
		hostBytes int64
		wantMiB   int
	}{
		{"unavailable_host_ram_falls_back_to_1536", 0, OfflineMaxLimitMiB},
		{"negative_host_ram_falls_back_to_1536", -1, OfflineMaxLimitMiB},
		{"large_host_16gib_capped_at_1536", 16 * 1024 * MiB, OfflineMaxLimitMiB},
		{"host_4gib_capped_at_1536", 4 * 1024 * MiB, OfflineMaxLimitMiB},
		{"host_3gib_exact_1536", 3 * 1024 * MiB, OfflineMaxLimitMiB},
		{"host_2gib_half_1024", 2 * 1024 * MiB, 1024},
		{"host_1gib_half_512", 1024 * MiB, 512},
		{"host_512mib_half_256", 512 * MiB, 256},
		{"tiny_host_200mib_floored_at_min_128", 200 * MiB, MinLimitMiB},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ComputeOfflineLimitMiB(tc.hostBytes); got != tc.wantMiB {
				t.Fatalf("ComputeOfflineLimitMiB(%d) = %d, want %d", tc.hostBytes, got, tc.wantMiB)
			}
		})
	}
}

func TestOfflineConfigAndEnvPriority(t *testing.T) {
	mu.Lock()
	origActive := active
	origBase := baseLimitBytes
	origBaseSrc := baseSource
	origBoost := startupBoostActive
	origLogf := activeLogf
	origReadHost := readHostMemFn
	mu.Unlock()
	origLimit := debug.SetMemoryLimit(-1)
	origGOGC := debug.SetGCPercent(100)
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
		readHostMemFn = origReadHost
		mu.Unlock()
	})

	mu.Lock()
	readHostMemFn = func() int64 { return 2 * 1024 * MiB } // 50% -> 1024 MiB
	mu.Unlock()

	t.Setenv("GOGC", "")
	t.Setenv(EnvGOGC, "")
	t.Setenv("GOMEMLIMIT", "")
	cfg := OfflineConfig(nil)
	if cfg.LimitMiB != OfflineDefaultLimitMiB || cfg.GOGC != OfflineGOGC {
		t.Fatalf("OfflineConfig(2GiB host) = %+v, want LimitMiB=%d GOGC=%d", cfg, OfflineDefaultLimitMiB, OfflineGOGC)
	}

	// Unset env: offline config wins with source="config" and GOGC=50.
	t.Setenv(EnvMemoryLimitMiB, "")
	st := Apply(cfg)
	if st.LimitMiB != OfflineDefaultLimitMiB || st.Source != "config" || st.GOGC != OfflineGOGC {
		t.Fatalf("Apply(OfflineConfig) without env = %+v, want %dMiB config GOGC=%d", st, OfflineDefaultLimitMiB, OfflineGOGC)
	}

	// Explicit env override takes highest priority even when lower or higher than OfflineConfig.
	t.Setenv(EnvMemoryLimitMiB, "2048")
	stHigh := Apply(cfg)
	if stHigh.LimitMiB != 2048 || stHigh.Source != "env" {
		t.Fatalf("Apply(OfflineConfig) with env=2048 = %+v, want 2048MiB env", stHigh)
	}
	t.Setenv(EnvMemoryLimitMiB, "256")
	stLow := Apply(cfg)
	if stLow.LimitMiB != 256 || stLow.Source != "env" {
		t.Fatalf("Apply(OfflineConfig) with env=256 = %+v, want 256MiB env", stLow)
	}

	// Below-minimum env is ignored and falls back to OfflineConfig.
	t.Setenv(EnvMemoryLimitMiB, "64")
	stFallback := Apply(cfg)
	if stFallback.LimitMiB != OfflineDefaultLimitMiB || stFallback.Source != "config" {
		t.Fatalf("Apply(OfflineConfig) with env=64 = %+v, want %dMiB config", stFallback, OfflineDefaultLimitMiB)
	}

	// Serve/default config (LimitMiB=0, GOGC=0) retains 320 MiB default / GOGC=50 when no small cgroup or env.
	t.Setenv(EnvMemoryLimitMiB, "")
	gotBytes, gotSrc := ComputeLimit(0, 0, 4*1024*MiB)
	if gotBytes/MiB != DefaultLimitMiB || gotSrc != "default" {
		t.Fatalf("serve default ComputeLimit = %dMiB %q, want %dMiB default", gotBytes/MiB, gotSrc, DefaultLimitMiB)
	}
}
