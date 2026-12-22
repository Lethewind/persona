// Package memguard enforces process-level Go 1.25 soft memory guardrails (GOMEMLIMIT + GOGC),
// coarse-grained OS memory reclamation with cooldown throttling, and lightweight RSS/heap sampling.
package memguard

import (
	"bufio"
	"fmt"
	"io"
	"math"
	"os"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	MiB int64 = 1 << 20

	// DefaultLimitMiB is the default soft memory limit for shared containers (> 768 MiB) or non-Linux hosts.
	DefaultLimitMiB = 320
	// MinLimitMiB is the minimum accepted explicit memory limit override.
	MinLimitMiB = 128
	// SmallContainerThresholdMiB distinguishes dedicated single-extension cgroups (e.g. 512 MiB) from shared containers.
	SmallContainerThresholdMiB = 768
	// SmallContainerShare is the fraction of a small dedicated cgroup granted to GOMEMLIMIT.
	SmallContainerShare = 0.72
	// DefaultGOGC converges steady-state heap overhead from 2.0x to 1.5x without thrashing GC.
	DefaultGOGC = 50
	// OfflineMaxLimitMiB caps the default soft memory limit for offline batch CLI subcommands.
	OfflineMaxLimitMiB = 1536
	// OfflineHostRAMShare is the maximum fraction of host RAM granted to offline batch CLI subcommands.
	OfflineHostRAMShare = 0.50
	// OfflineGOGC is the offline batch CLI's GC target: a full evaluation over a large state peaks well under its soft
	// limit at 50 (v0.7 PR-5); GOGC or ENKEEP_GOGC in the environment overrides it.
	OfflineGOGC = 50
	// OfflineDefaultLimitMiB is the offline batch CLI's default soft memory limit (below the host share); the
	// headroom check still raises it when the live heap needs more. GOMEMLIMIT or ENKEEP_MEMORY_LIMIT_MIB overrides it.
	OfflineDefaultLimitMiB = 380
	// EnvGOGC overrides the GC target of the offline tier (the standard GOGC is honored as well).
	EnvGOGC = "ENKEEP_GOGC"
	// ReclaimCooldown prevents excessive runtime.GC + debug.FreeOSMemory bursts.
	ReclaimCooldown = 30 * time.Second
	// PostBuildScavengeDelay coalesces back-to-back cold pool builds and active
	// pagination bursts into a single async GC + FreeOSMemory pass once traffic
	// stays quiet for 1.5s, keeping hot continuation pages free of STW pauses
	// while still reclaiming freed spans shortly after the last page completes.
	PostBuildScavengeDelay = 1500 * time.Millisecond
	// PostBuildScavengeMaxDefer caps total deferral of a pending post-build
	// scavenge so continuous overlapping requests or polling cannot starve OS
	// memory reclamation indefinitely.
	PostBuildScavengeMaxDefer = 10 * time.Second
	// PostBuildScavengeCooldown throttles async post-build OS memory scavenging
	// so rapid snapshot churn never thrashes CPU or GC.
	PostBuildScavengeCooldown = 15 * time.Second
	// HeadroomEvalCooldown throttles continuous live-heap headroom checks on batch/stage paths.
	HeadroomEvalCooldown = 2 * time.Second
	// EnvMemoryLimitMiB overrides the soft memory limit when set to an integer >= MinLimitMiB.
	EnvMemoryLimitMiB = "ENKEEP_MEMORY_LIMIT_MIB"
	// EnvExtensionMemoryLimitBytes is the platform-injected exclusive memory quota for this
	// single extension process in bytes.
	EnvExtensionMemoryLimitBytes = "PERSONA_EXTENSION_MEMORY_LIMIT_BYTES"
	// EnvContainerMemoryLimitBytes is the platform-injected shared container memory limit in bytes;
	// never treated as exclusive to a single extension.
	EnvContainerMemoryLimitBytes = "PERSONA_CONTAINER_MEMORY_LIMIT_BYTES"
	// EnvMemoryCeilingMiB optionally overrides FallbackCeilingMiB (in whole MiB, >= MinLimitMiB).
	EnvMemoryCeilingMiB = "ENKEEP_MEMORY_CEILING_MIB"
	// FallbackCeilingMiB is the default hard GOMEMLIMIT ceiling when neither an exclusive quota
	// nor a dedicated cgroup limit is available.
	FallbackCeilingMiB = 768
	// SharedContainerThresholdMiB distinguishes mid-size single-extension cgroups (e.g. 1 GiB)
	// from large multi-extension shared containers when PERSONA_CONTAINER_MEMORY_LIMIT_BYTES is unset.
	SharedContainerThresholdMiB = 1536
	// SharedContainerShare is the maximum fraction of a shared container memory limit granted to
	// a single extension's hard ceiling (e.g. 2.5 GiB * 0.30 = 768 MiB).
	SharedContainerShare = 0.30
	// maxCeilingMiB bounds ENKEEP_MEMORY_CEILING_MIB so ceilingMiB * MiB cannot overflow int64.
	maxCeilingMiB = int((1 << 50) / MiB)
	// CapSourceExtEnv, CapSourceContainerShare, CapSourceCgroup, and CapSourceFallbackCeiling
	// identify which bound determined the active hard GOMEMLIMIT ceiling.
	CapSourceExtEnv          = "ext_env"
	CapSourceContainerShare  = "container_share"
	CapSourceCgroup          = "cgroup"
	CapSourceFallbackCeiling = "fallback_ceiling"
	// LiveHeapTriggerRatio triggers headroom expansion when live heap + non-heap exceeds 80% of active softLimit.
	LiveHeapTriggerRatio = 0.80
	// ReclaimDownHysteresisRatio requires post-GC desired limit to drop below 80% of active.LimitBytes
	// before Reclaim down-converges GOMEMLIMIT (20% hysteresis band prevents oscillation).
	ReclaimDownHysteresisRatio = 0.80
	// HeadroomGCCooldown throttles verification runtime.GC() cycles in EnsureHeadroomThrottled before
	// raising GOMEMLIMIT so transient garbage is not permanently latched into the soft limit.
	HeadroomGCCooldown = 15 * time.Second
	// LiveHeapTargetFactor is the minimum multiplier above post-GC live heap (max(1.35, 1+GOGC/100)).
	LiveHeapTargetFactor = 1.35
	// MinHeadroomBytes guarantees at least 64 MiB of free heap headroom above post-GC live heap.
	MinHeadroomBytes int64 = 64 * MiB
	// CgroupHardCapRatio caps headroom and startup expansion at floor(85% * exclusiveQuota) to prevent OOMKill.
	CgroupHardCapRatio = 0.85
	// StartupStateMultiplier estimates temporary GOMEMLIMIT headroom during state.json startup decoding.
	StartupStateMultiplier = 3
)

// Config configures process memory guardrails.
type Config struct {
	LimitMiB int // optional explicit limit from extension config; 0 = auto
	GOGC     int // optional GOGC override; <= 0 defaults to DefaultGOGC (50)
	Logf     func(format string, args ...any)
}

// Status describes the currently active guardrail settings.
type Status struct {
	LimitBytes          int64  `json:"limit_bytes"`
	LimitMiB            int    `json:"limit_mib"`
	GOGC                int    `json:"gogc"`
	Source              string `json:"source"`
	CgroupBytes         int64  `json:"cgroup_bytes,omitempty"`
	ExtLimitBytes       int64  `json:"ext_limit_bytes,omitempty"`
	ContainerLimitBytes int64  `json:"container_limit_bytes,omitempty"`
	HardCapBytes        int64  `json:"hard_cap_bytes,omitempty"`
	CapSource           string `json:"cap_source,omitempty"`
}

// RuntimeSample captures a point-in-time process memory snapshot (Linux /proc/self/status + runtime.MemStats).
type RuntimeSample struct {
	VmRSSBytes       int64  `json:"vm_rss_bytes,omitempty"`
	VmHWMBytes       int64  `json:"vm_hwm_bytes,omitempty"`
	VmSwapBytes      int64  `json:"vm_swap_bytes,omitempty"`
	HeapAllocBytes   uint64 `json:"heap_alloc_bytes"`
	HeapInuseBytes   uint64 `json:"heap_inuse_bytes"`
	HeapIdleBytes    uint64 `json:"heap_idle_bytes"`
	HeapReleasedByte uint64 `json:"heap_released_bytes"`
	SysBytes         uint64 `json:"sys_bytes"`
	NumGC            uint32 `json:"num_gc"`
	LimitBytes       int64  `json:"limit_bytes"`
	GOGC             int    `json:"gogc"`
	Source           string `json:"source,omitempty"`
}

var (
	mu                 sync.Mutex
	active             Status
	baseLimitBytes     int64
	baseSource         string
	startupBoostActive bool
	activeLogf         func(format string, args ...any)
	lastReclaim        time.Time
	lastHeadroomEval   time.Time
	lastHeadroomGC     time.Time
	nowFn              = time.Now
	sampleHeapFn       = defaultSampleHeapAndNonHeap
	headroomVerifyGCFn func() (uint64, uint64)
	reclaimGCFn        = defaultReclaimAndSample
	readHostMemFn      = readHostMemoryBytes
	readCgroupLimitFn  = ReadCgroupMemoryLimit

	postBuildMu            sync.Mutex
	postBuildTimer         *time.Timer
	postBuildPending       bool
	postBuildPendingSince  time.Time
	postBuildDeadlineArmed bool
	postBuildPhase         string
	postBuildBusy          int
	postBuildLastRun       time.Time
	postBuildActive        int
	postBuildIdle          chan struct{}
	postBuildGen           uint64
	postBuildDelay         = PostBuildScavengeDelay
	postBuildMaxDefer      = PostBuildScavengeMaxDefer
	postBuildCooldown      = PostBuildScavengeCooldown
	postBuildFreeFn        = defaultPostBuildScavenge
)

// ComputeLimit resolves the soft memory limit bytes and its provenance label from env, config, and cgroup bytes.
func ComputeLimit(envMiB, cfgMiB int, cgroupBytes int64) (limitBytes int64, source string) {
	if envMiB >= MinLimitMiB {
		return int64(envMiB) * MiB, "env"
	}
	if cfgMiB >= MinLimitMiB {
		return int64(cfgMiB) * MiB, "config"
	}
	if cgroupBytes > 0 && cgroupBytes <= int64(SmallContainerThresholdMiB)*MiB {
		share := int64(float64(cgroupBytes) * SmallContainerShare)
		capBytes := int64(DefaultLimitMiB) * MiB
		if share > capBytes {
			share = capBytes
		}
		minBytes := int64(MinLimitMiB) * MiB
		if share < minBytes && cgroupBytes >= minBytes {
			share = minBytes
		}
		if share > 0 {
			return share, "cgroup"
		}
	}
	return int64(DefaultLimitMiB) * MiB, "default"
}

// ComputeOfflineLimitMiB returns min(OfflineMaxLimitMiB, floor(50% * hostMemBytes / MiB))
// floored at MinLimitMiB when host RAM is known, or OfflineMaxLimitMiB when host RAM is unavailable.
func ComputeOfflineLimitMiB(hostMemBytes int64) int {
	if hostMemBytes <= 0 {
		return OfflineMaxLimitMiB
	}
	halfMiB := int(math.Floor(float64(hostMemBytes)*OfflineHostRAMShare) / float64(MiB))
	if halfMiB < MinLimitMiB {
		return MinLimitMiB
	}
	if halfMiB > OfflineMaxLimitMiB {
		return OfflineMaxLimitMiB
	}
	return halfMiB
}

// OfflineConfig returns the memory guardrail Config for offline batch CLI subcommands: LimitMiB = min(380,
// 50% hostRAM, 1536) unless GOMEMLIMIT names another, GOGC = 50 unless ENKEEP_GOGC or GOGC names another.
// ENKEEP_MEMORY_LIMIT_MIB still holds highest precedence in Apply.
func OfflineConfig(logf func(format string, args ...any)) Config {
	mu.Lock()
	readHost := readHostMemFn
	mu.Unlock()
	var hostBytes int64
	if readHost != nil {
		hostBytes = readHost()
	}
	limit := min(OfflineDefaultLimitMiB, ComputeOfflineLimitMiB(hostBytes))
	if b, ok := parseGoMemLimit(os.Getenv("GOMEMLIMIT")); ok && b/MiB >= MinLimitMiB {
		limit = int(b / MiB)
	}
	gogc := OfflineGOGC
	for _, name := range []string{EnvGOGC, "GOGC"} {
		if n, err := strconv.Atoi(strings.TrimSpace(os.Getenv(name))); err == nil && n > 0 {
			gogc = n
			break
		}
	}
	return Config{
		LimitMiB: limit,
		GOGC:     gogc,
		Logf:     logf,
	}
}

// parseGoMemLimit reads a GOMEMLIMIT value (bytes, or with a B/KiB/MiB/GiB/TiB suffix); "off" and junk are not.
func parseGoMemLimit(raw string) (int64, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "off" {
		return 0, false
	}
	mult := int64(1)
	for _, u := range []struct {
		suffix string
		mult   int64
	}{{"TiB", 1 << 40}, {"GiB", 1 << 30}, {"MiB", 1 << 20}, {"KiB", 1 << 10}, {"B", 1}} {
		if strings.HasSuffix(raw, u.suffix) {
			raw, mult = strings.TrimSuffix(raw, u.suffix), u.mult
			break
		}
	}
	n, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n * mult, true
}

// ReadCgroupMemoryLimit detects the Linux cgroup v2 or v1 memory limit in bytes (0 if unavailable, "max", or exceeding physical RAM).
func ReadCgroupMemoryLimit() int64 {
	return readCgroupMemoryLimitFrom(
		"/sys/fs/cgroup/memory.max",
		"/sys/fs/cgroup/memory/memory.limit_in_bytes",
		readHostMemFn(),
	)
}

func readCgroupMemoryLimitFrom(v2Path, v1Path string, hostMemBytes int64) int64 {
	// cgroup v2: /sys/fs/cgroup/memory.max
	if raw, err := os.ReadFile(v2Path); err == nil {
		if n := parseCgroupLimitWithHost(string(raw), hostMemBytes); n > 0 {
			return n
		}
	}
	// cgroup v1: /sys/fs/cgroup/memory/memory.limit_in_bytes
	if raw, err := os.ReadFile(v1Path); err == nil {
		if n := parseCgroupLimitWithHost(string(raw), hostMemBytes); n > 0 {
			return n
		}
	}
	return 0
}

func parseCgroupLimit(raw string) int64 {
	return parseCgroupLimitWithHost(raw, 0)
}

func parseCgroupLimitWithHost(raw string, hostMemBytes int64) int64 {
	s := strings.TrimSpace(raw)
	if s == "" || s == "max" {
		return 0
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	// Kernel reports ~2^63-4096 (or > 1 PiB) or values exceeding physical RAM for unlimited cgroup hierarchies.
	if n >= 1<<50 {
		return 0
	}
	if hostMemBytes > 0 && n > hostMemBytes {
		return 0
	}
	return n
}

func parseProcMemTotal(r io.Reader) int64 {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "MemTotal:") {
			return parseProcKB(line[len("MemTotal:"):])
		}
	}
	return 0
}

func readHostMemoryBytes() int64 {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0
	}
	defer f.Close()
	return parseProcMemTotal(f)
}

func defaultSampleHeapAndNonHeap() (liveBytes, nonHeapBytes uint64) {
	samples := [...]metrics.Sample{
		{Name: "/gc/heap/live:bytes"},
		{Name: "/memory/classes/heap/objects:bytes"},
		{Name: "/memory/classes/heap/unused:bytes"},
		{Name: "/memory/classes/heap/free:bytes"},
		{Name: "/memory/classes/heap/released:bytes"},
		{Name: "/memory/classes/total:bytes"},
	}
	metrics.Read(samples[:])
	ok := true
	for i := range samples {
		if samples[i].Value.Kind() != metrics.KindUint64 {
			ok = false
			break
		}
	}
	if ok {
		gcLive := samples[0].Value.Uint64()
		heapObj := samples[1].Value.Uint64()
		heapUnused := samples[2].Value.Uint64()
		heapFree := samples[3].Value.Uint64()
		heapReleased := samples[4].Value.Uint64()
		totalSys := samples[5].Value.Uint64()
		live := gcLive
		if live == 0 {
			live = heapObj
		}
		heapSys := heapObj + heapUnused + heapFree + heapReleased
		if totalSys > heapSys {
			nonHeapBytes = totalSys - heapSys
		}
		return live, nonHeapBytes
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	if ms.Sys > ms.HeapSys {
		nonHeapBytes = ms.Sys - ms.HeapSys
	}
	return ms.HeapAlloc, nonHeapBytes
}

func cgroupHardCap(cgroupBytes int64) int64 {
	if cgroupBytes <= 0 {
		return 0
	}
	return int64(math.Floor(float64(cgroupBytes) * CgroupHardCapRatio))
}

func readEnvMiB() int {
	raw := strings.TrimSpace(os.Getenv(EnvMemoryLimitMiB))
	if raw == "" {
		return 0
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0
	}
	return n
}

func readEnvCeilingMiB() int {
	raw := strings.TrimSpace(os.Getenv(EnvMemoryCeilingMiB))
	if raw == "" {
		return 0
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < MinLimitMiB || n > maxCeilingMiB {
		return 0
	}
	return n
}

func readPositiveBytesEnv(name string) int64 {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return 0
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	minBytes := int64(MinLimitMiB) * MiB
	if err != nil || n < minBytes || n >= 1<<50 {
		return 0
	}
	return n
}

func readExtEnvBytes() int64 {
	return readPositiveBytesEnv(EnvExtensionMemoryLimitBytes)
}

func readContainerEnvBytes() int64 {
	return readPositiveBytesEnv(EnvContainerMemoryLimitBytes)
}

func minPositiveInt64(a, b int64) int64 {
	switch {
	case a <= 0:
		return b
	case b <= 0:
		return a
	case a < b:
		return a
	default:
		return b
	}
}

func validCeilingOverrideMiB(ceilingOverrideMiB int) bool {
	return ceilingOverrideMiB >= MinLimitMiB && ceilingOverrideMiB <= maxCeilingMiB
}

func fallbackCeilingBytes(ceilingOverrideMiB int) int64 {
	if validCeilingOverrideMiB(ceilingOverrideMiB) {
		return int64(ceilingOverrideMiB) * MiB
	}
	return int64(FallbackCeilingMiB) * MiB
}

func sharedContainerShareBytes(sharedContainerBytes int64) int64 {
	if sharedContainerBytes <= 0 {
		return 0
	}
	share := int64(math.Floor(float64(sharedContainerBytes) * SharedContainerShare))
	// Never scale a >768 MiB container below DefaultLimitMiB (320 MiB), preventing
	// HardCap < softLimit inversions on 1 GiB shared containers.
	minFloor := int64(MinLimitMiB) * MiB
	if sharedContainerBytes > int64(SmallContainerThresholdMiB)*MiB {
		minFloor = int64(DefaultLimitMiB) * MiB
	}
	if share < minFloor && sharedContainerBytes >= minFloor {
		share = minFloor
	}
	return share
}

// ComputeHardCap resolves the effective hard GOMEMLIMIT ceiling and its cap_source label
// ("ext_env", "container_share", "cgroup", or "fallback_ceiling") from:
//   - extEnvBytes (PERSONA_EXTENSION_MEMORY_LIMIT_BYTES): exclusive single-extension quota (85% cap);
//   - dedicated cgroup (<= SharedContainerThresholdMiB): cgroup quota (85% cap);
//   - containerEnvBytes (PERSONA_CONTAINER_MEMORY_LIMIT_BYTES) or large shared container cgroup
//     (> SharedContainerThresholdMiB): never treated as exclusive; scaled by floor(container * 0.30)
//     (floored at DefaultLimitMiB for >768 MiB containers);
//   - fallbackCeiling (FallbackCeilingMiB = 768 MiB, overridable via ENKEEP_MEMORY_CEILING_MIB).
//
// When multiple bounds apply, the minimum non-zero bound wins (ties prefer container_share /
// ext_env / cgroup over fallback_ceiling so an exact 2.5 GiB * 0.30 = 768 MiB attributes to
// container_share while a stricter ENKEEP_MEMORY_CEILING_MIB attributes to fallback_ceiling).
func ComputeHardCap(extEnvBytes, containerEnvBytes, cgroupBytes int64, ceilingOverrideMiB int) (hardCapBytes int64, capSource string) {
	fbBytes := fallbackCeilingBytes(ceilingOverrideMiB)
	sharedThresh := int64(SharedContainerThresholdMiB) * MiB

	type candidate struct {
		bytes  int64
		source string
	}
	var cands []candidate

	if extEnvBytes > 0 {
		if capBytes := cgroupHardCap(extEnvBytes); capBytes > 0 {
			cands = append(cands, candidate{bytes: capBytes, source: CapSourceExtEnv})
		}
	}
	if cgroupBytes > 0 && cgroupBytes <= sharedThresh {
		if capBytes := cgroupHardCap(cgroupBytes); capBytes > 0 {
			cands = append(cands, candidate{bytes: capBytes, source: CapSourceCgroup})
		}
	}
	var sharedBytes int64
	if containerEnvBytes > 0 {
		sharedBytes = containerEnvBytes
	}
	if cgroupBytes > sharedThresh {
		sharedBytes = minPositiveInt64(sharedBytes, cgroupBytes)
	}
	if sharedBytes > 0 {
		if shareBytes := sharedContainerShareBytes(sharedBytes); shareBytes > 0 {
			cands = append(cands, candidate{bytes: shareBytes, source: CapSourceContainerShare})
		}
	}
	// Apply fallbackCeiling whenever explicitly overridden, whenever no exclusive ext_env is set,
	// or when no other bound exists.
	if validCeilingOverrideMiB(ceilingOverrideMiB) || extEnvBytes <= 0 || len(cands) == 0 {
		cands = append(cands, candidate{bytes: fbBytes, source: CapSourceFallbackCeiling})
	}

	best := cands[0]
	for _, c := range cands[1:] {
		if c.bytes < best.bytes {
			best = c
		}
	}
	return best.bytes, best.source
}

func activeHardCap(st Status) (int64, string) {
	if st.HardCapBytes > 0 {
		src := st.CapSource
		if src == "" {
			src = CapSourceFallbackCeiling
		}
		return st.HardCapBytes, src
	}
	return ComputeHardCap(st.ExtLimitBytes, st.ContainerLimitBytes, st.CgroupBytes, readEnvCeilingMiB())
}

func readMemStatsHeapAndNonHeap() (liveBytes, nonHeapBytes uint64) {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	if ms.Sys > ms.HeapSys {
		nonHeapBytes = ms.Sys - ms.HeapSys
	}
	return ms.HeapAlloc, nonHeapBytes
}

func defaultReclaimAndSample() (liveBytes, nonHeapBytes uint64) {
	runtime.GC()
	debug.FreeOSMemory()
	return readMemStatsHeapAndNonHeap()
}

// Apply computes and installs debug.SetMemoryLimit and debug.SetGCPercent for this process.
func Apply(cfg Config) Status {
	mu.Lock()
	readCG := readCgroupLimitFn
	mu.Unlock()
	var cg int64
	if readCG != nil {
		cg = readCG()
	}
	extEnv := readExtEnvBytes()
	containerEnv := readContainerEnvBytes()
	ceilingMiB := readEnvCeilingMiB()
	hardCapBytes, capSource := ComputeHardCap(extEnv, containerEnv, cg, ceilingMiB)

	smallThresh := int64(SmallContainerThresholdMiB) * MiB
	var smallQuota int64
	fromExtQuota := false
	if cg > 0 && cg <= smallThresh {
		smallQuota = cg
	}
	if extEnv > 0 && extEnv <= smallThresh && (smallQuota == 0 || extEnv < smallQuota) {
		smallQuota = extEnv
		fromExtQuota = true
	}

	limitBytes, source := ComputeLimit(readEnvMiB(), cfg.LimitMiB, smallQuota)
	if source == "cgroup" && fromExtQuota {
		source = CapSourceExtEnv
	}
	gogc := cfg.GOGC
	if gogc <= 0 {
		gogc = DefaultGOGC
	}
	debug.SetMemoryLimit(limitBytes)
	debug.SetGCPercent(gogc)

	st := Status{
		LimitBytes:          limitBytes,
		LimitMiB:            int(limitBytes / MiB),
		GOGC:                gogc,
		Source:              source,
		CgroupBytes:         cg,
		ExtLimitBytes:       extEnv,
		ContainerLimitBytes: containerEnv,
		HardCapBytes:        hardCapBytes,
		CapSource:           capSource,
	}
	mu.Lock()
	active = st
	baseLimitBytes = limitBytes
	baseSource = source
	startupBoostActive = false
	lastHeadroomEval = time.Time{}
	lastHeadroomGC = time.Time{}
	activeLogf = cfg.Logf
	mu.Unlock()

	if cfg.Logf != nil {
		cfg.Logf("memguard: GOMEMLIMIT=%dMiB GOGC=%d source=%s hard_cap=%dMiB cap_source=%s",
			st.LimitMiB, st.GOGC, st.Source, st.HardCapBytes/MiB, st.CapSource)
	}
	return st
}

func computeDesiredHeadroomBytes(liveBytes, nonHeapBytes uint64, gogc int) int64 {
	if liveBytes == 0 {
		return 0
	}
	factor := LiveHeapTargetFactor
	if gogc > 0 {
		if gcFactor := 1.0 + float64(gogc)/100.0; gcFactor > factor {
			factor = gcFactor
		}
	}
	byFactor := uint64(math.Ceil(float64(liveBytes) * factor))
	byMin := liveBytes + uint64(MinHeadroomBytes)
	targetHeap := max(byFactor, byMin)
	if math.MaxUint64-targetHeap < nonHeapBytes {
		return math.MaxInt64
	}
	desiredU := targetHeap + nonHeapBytes
	if desiredU > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(desiredU)
}

// ComputeHeadroomLimitWithCap computes whether softLimit must be raised for liveBytes + nonHeapBytes to
// avoid GC thrashing, hard-capped at hardCapBytes when hardCapBytes > 0 (never lowered below softLimit).
func ComputeHeadroomLimitWithCap(softLimit, hardCapBytes int64, liveBytes, nonHeapBytes uint64, gogc int) (newLimit int64, adjusted bool, capped bool) {
	if softLimit <= 0 || liveBytes == 0 {
		return softLimit, false, false
	}
	totalUsed := liveBytes
	if math.MaxUint64-totalUsed < nonHeapBytes {
		totalUsed = math.MaxUint64
	} else {
		totalUsed += nonHeapBytes
	}
	threshold := uint64(float64(softLimit) * LiveHeapTriggerRatio)
	if totalUsed <= threshold {
		return softLimit, false, false
	}
	desired := computeDesiredHeadroomBytes(liveBytes, nonHeapBytes, gogc)
	if desired <= softLimit {
		return softLimit, false, false
	}
	if hardCapBytes > 0 {
		if desired > hardCapBytes {
			capped = true
			if hardCapBytes > softLimit {
				desired = hardCapBytes
			} else {
				return softLimit, false, true
			}
		}
	}
	if desired <= softLimit {
		return softLimit, false, capped
	}
	return desired, true, capped
}

// ComputeHeadroomLimit computes whether softLimit must be raised for liveBytes + nonHeapBytes to avoid GC thrashing.
// When liveBytes + nonHeapBytes > softLimit * 0.80:
//   - factor = max(1.35, 1 + gogc/100)
//   - desired = max(liveBytes * factor, liveBytes + MinHeadroomBytes) + nonHeapBytes
//   - if cgroupBytes > 0, desired is hard-capped at floor(cgroupBytes * 0.85) (never lowered below softLimit).
func ComputeHeadroomLimit(softLimit, cgroupBytes int64, liveBytes, nonHeapBytes uint64, gogc int) (newLimit int64, adjusted bool, cappedByCgroup bool) {
	return ComputeHeadroomLimitWithCap(softLimit, cgroupHardCap(cgroupBytes), liveBytes, nonHeapBytes, gogc)
}

// ComputeStartupLimitWithCap estimates a temporary startup GOMEMLIMIT before decoding state.json:
// max(currentLimit, stateFileBytes * StartupStateMultiplier), hard-capped at hardCapBytes when > 0.
func ComputeStartupLimitWithCap(currentLimit, hardCapBytes, stateFileBytes int64) (newLimit int64, raised bool, capped bool) {
	if currentLimit <= 0 || stateFileBytes <= 0 {
		return currentLimit, false, false
	}
	var est int64
	if stateFileBytes > math.MaxInt64/StartupStateMultiplier {
		est = math.MaxInt64
	} else {
		est = stateFileBytes * StartupStateMultiplier
	}
	if est <= currentLimit {
		return currentLimit, false, false
	}
	if hardCapBytes > 0 {
		if est > hardCapBytes {
			capped = true
			if hardCapBytes > currentLimit {
				est = hardCapBytes
			} else {
				return currentLimit, false, true
			}
		}
	}
	if est <= currentLimit {
		return currentLimit, false, capped
	}
	return est, true, capped
}

// ComputeStartupLimit estimates a temporary startup GOMEMLIMIT before decoding state.json:
// max(currentLimit, stateFileBytes * StartupStateMultiplier), hard-capped at floor(0.85 * cgroupBytes).
func ComputeStartupLimit(currentLimit, cgroupBytes, stateFileBytes int64) (newLimit int64, raised bool, cappedByCgroup bool) {
	return ComputeStartupLimitWithCap(currentLimit, cgroupHardCap(cgroupBytes), stateFileBytes)
}

// PrepareStartupLimit temporarily raises GOMEMLIMIT before store.Open based on state.json size (capped at
// the active hard ceiling) to reduce GC thrashing during startup JSON decoding. Pair with ConvergeAfterStartup
// right after store.Open finishes.
func PrepareStartupLimit(stateFileBytes int64) (newLimit int64, raised bool) {
	mu.Lock()
	st := active
	lf := activeLogf
	mu.Unlock()

	if st.LimitBytes <= 0 || stateFileBytes <= 0 {
		return st.LimitBytes, false
	}
	hardCap, capSrc := activeHardCap(st)
	nextLimit, ok, capped := ComputeStartupLimitWithCap(st.LimitBytes, hardCap, stateFileBytes)
	if !ok {
		return st.LimitBytes, false
	}
	mu.Lock()
	if nextLimit > active.LimitBytes {
		debug.SetMemoryLimit(nextLimit)
		active.LimitBytes = nextLimit
		active.LimitMiB = int(nextLimit / MiB)
		startupBoostActive = true
	} else {
		nextLimit = active.LimitBytes
	}
	mu.Unlock()
	if lf != nil {
		lf("memguard: startup estimate state_mb=%.1f raised GOMEMLIMIT=%dMiB hard_cap=%dMiB cap_source=%s cgroup_cap=%v",
			float64(stateFileBytes)/float64(MiB), nextLimit/MiB, hardCap/MiB, capSrc, capped)
	}
	return nextLimit, true
}

// ConvergeAfterStartup runs an immediate GC + FreeOSMemory right after store.Open finishes and re-converges
// GOMEMLIMIT from any temporary startup boost down to max(baseLimit, actual live-heap headroom) within the hard cap.
func ConvergeAfterStartup() Status {
	mu.Lock()
	st := active
	base := baseLimitBytes
	baseSrc := baseSource
	boosted := startupBoostActive
	lf := activeLogf
	mu.Unlock()

	if st.LimitBytes <= 0 {
		return st
	}

	runtime.GC()
	debug.FreeOSMemory()
	live, nonHeap := readMemStatsHeapAndNonHeap()

	if base <= 0 {
		base = st.LimitBytes
	}
	if baseSrc == "" {
		baseSrc = strings.TrimSuffix(st.Source, "+headroom")
		if baseSrc == "" {
			baseSrc = "default"
		}
	}

	hardCap, capSrc := activeHardCap(st)
	target, adjusted, capped := ComputeHeadroomLimitWithCap(base, hardCap, live, nonHeap, st.GOGC)
	if !adjusted {
		target = base
	}
	src := baseSrc
	if adjusted {
		src = baseSrc + "+headroom"
	}

	mu.Lock()
	now := nowFn()
	debug.SetMemoryLimit(target)
	active.LimitBytes = target
	active.LimitMiB = int(target / MiB)
	active.Source = src
	startupBoostActive = false
	lastReclaim = now
	lastHeadroomEval = now
	lastHeadroomGC = now
	out := active
	mu.Unlock()

	if lf != nil && (boosted || adjusted || target != st.LimitBytes) {
		lf("memguard: post-open converge live_heap=%dMiB non_heap=%dMiB GOMEMLIMIT=%dMiB source=%s hard_cap=%dMiB cap_source=%s cgroup_cap=%v",
			live/uint64(MiB), nonHeap/uint64(MiB), out.LimitMiB, out.Source, hardCap/MiB, capSrc, capped)
	}
	return out
}

// EnsureHeadroomForLiveHeap checks live heap + non-heap overhead against the active GOMEMLIMIT and smoothly raises
// GOMEMLIMIT using max(live*max(1.35, 1+gogc/100), live+MinHeadroomBytes) + nonHeap (hard-capped by active hardCap)
// whenever usage exceeds 80% of softLimit. If liveBytes == 0, live heap and non-heap overhead are sampled automatically.
func EnsureHeadroomForLiveHeap(liveBytes uint64) (newLimit int64, adjusted bool) {
	mu.Lock()
	sfn := sampleHeapFn
	mu.Unlock()
	sampledLive, nonHeap := sfn()
	if liveBytes == 0 {
		liveBytes = sampledLive
	}
	return ensureHeadroom(liveBytes, nonHeap)
}

// EnsureHeadroomThrottled evaluates live-heap headroom at most once every HeadroomEvalCooldown (2s) so callers on
// batch/stage boundaries (e.g. weekly commitLocked and stage entries) never thrash runtime sampling on hot paths.
// Before latching a higher GOMEMLIMIT, it performs a cooldown-guarded runtime.GC() verification pass so transient
// uncollected garbage is not permanently baked into the soft limit.
func EnsureHeadroomThrottled() (newLimit int64, adjusted bool) {
	mu.Lock()
	if active.LimitBytes <= 0 {
		mu.Unlock()
		return 0, false
	}
	now := nowFn()
	if !lastHeadroomEval.IsZero() && now.Sub(lastHeadroomEval) < HeadroomEvalCooldown {
		lim := active.LimitBytes
		mu.Unlock()
		return lim, false
	}
	lastHeadroomEval = now
	st := active
	sfn := sampleHeapFn
	vfn := headroomVerifyGCFn
	isDefaultSampler := fmt.Sprintf("%p", sfn) == fmt.Sprintf("%p", defaultSampleHeapAndNonHeap)
	mu.Unlock()

	live, nonHeap := sfn()
	hardCap, _ := activeHardCap(st)
	if _, wouldRaise, wouldCap := ComputeHeadroomLimitWithCap(st.LimitBytes, hardCap, live, nonHeap, st.GOGC); wouldRaise || wouldCap {
		if vfn != nil || isDefaultSampler {
			shouldGC := false
			mu.Lock()
			gcNow := nowFn()
			if lastHeadroomGC.IsZero() || gcNow.Sub(lastHeadroomGC) >= HeadroomGCCooldown {
				lastHeadroomGC = gcNow
				shouldGC = true
			}
			mu.Unlock()
			if shouldGC {
				if vfn != nil {
					live, nonHeap = vfn()
				} else {
					runtime.GC()
					live, nonHeap = readMemStatsHeapAndNonHeap()
				}
			}
		}
	}
	return ensureHeadroom(live, nonHeap)
}

func ensureHeadroom(liveBytes, nonHeapBytes uint64) (newLimit int64, adjusted bool) {
	mu.Lock()
	st := active
	lf := activeLogf
	mu.Unlock()

	if st.LimitBytes <= 0 {
		return 0, false
	}
	hardCap, capSrc := activeHardCap(st)
	nextLimit, ok, capped := ComputeHeadroomLimitWithCap(st.LimitBytes, hardCap, liveBytes, nonHeapBytes, st.GOGC)
	if !ok {
		if capped && lf != nil {
			lf("WARN memguard: live_heap=%dMiB non_heap=%dMiB exceeded 80%% of soft_limit=%dMiB but is capped at hard_cap=%dMiB cap_source=%s",
				liveBytes/uint64(MiB), nonHeapBytes/uint64(MiB), st.LimitBytes/MiB, hardCap/MiB, capSrc)
		}
		return st.LimitBytes, false
	}
	src := st.Source
	if src == "" {
		src = "headroom"
	} else if !strings.HasSuffix(src, "+headroom") {
		src += "+headroom"
	}
	mu.Lock()
	if nextLimit > active.LimitBytes {
		debug.SetMemoryLimit(nextLimit)
		active.LimitBytes = nextLimit
		active.LimitMiB = int(nextLimit / MiB)
		active.Source = src
	} else {
		nextLimit = active.LimitBytes
	}
	lastHeadroomEval = nowFn()
	mu.Unlock()

	if lf != nil {
		lf("WARN memguard: live_heap=%dMiB non_heap=%dMiB exceeded 80%% of soft_limit=%dMiB; raised GOMEMLIMIT=%dMiB hard_cap=%dMiB cap_source=%s cgroup_cap=%v",
			liveBytes/uint64(MiB), nonHeapBytes/uint64(MiB), st.LimitBytes/MiB, nextLimit/MiB, hardCap/MiB, capSrc, capped)
	}
	return nextLimit, true
}

// ComputeReclaimDownLimit evaluates whether an elevated softLimit (> baseLimit) should down-converge
// after Reclaim's GC + FreeOSMemory cycle. To avoid oscillation, it requires post-GC desired limit
// to fall strictly below floor(softLimit * ReclaimDownHysteresisRatio) (20% hysteresis band), then
// lowers smoothly to max(baseLimit, desired).
func ComputeReclaimDownLimit(softLimit, baseLimit, hardCapBytes int64, liveBytes, nonHeapBytes uint64, gogc int) (newLimit int64, lowered bool) {
	if softLimit <= 0 || baseLimit <= 0 || softLimit <= baseLimit {
		return softLimit, false
	}
	desired := computeDesiredHeadroomBytes(liveBytes, nonHeapBytes, gogc)
	if hardCapBytes > 0 && desired > hardCapBytes {
		desired = hardCapBytes
	}
	hysteresis := int64(math.Floor(float64(softLimit) * ReclaimDownHysteresisRatio))
	if desired >= hysteresis {
		return softLimit, false
	}
	target := max(baseLimit, desired)
	if target >= softLimit {
		return softLimit, false
	}
	return target, true
}

func reconcileAfterReclaim(phase string, liveBytes, nonHeapBytes uint64) {
	mu.Lock()
	st := active
	base := baseLimitBytes
	baseSrc := baseSource
	lf := activeLogf
	mu.Unlock()

	if st.LimitBytes <= 0 {
		return
	}
	hardCap, capSrc := activeHardCap(st)
	if _, wouldRaise, wouldCap := ComputeHeadroomLimitWithCap(st.LimitBytes, hardCap, liveBytes, nonHeapBytes, st.GOGC); wouldRaise || wouldCap {
		ensureHeadroom(liveBytes, nonHeapBytes)
		return
	}
	target, lowered := ComputeReclaimDownLimit(st.LimitBytes, base, hardCap, liveBytes, nonHeapBytes, st.GOGC)
	if !lowered {
		return
	}
	if baseSrc == "" {
		baseSrc = strings.TrimSuffix(st.Source, "+headroom")
		if baseSrc == "" {
			baseSrc = "default"
		}
	}
	newSrc := baseSrc
	if target > base {
		newSrc = baseSrc + "+headroom"
	}
	applied := false
	mu.Lock()
	// Guard against concurrent headroom raises that happened after our snapshot.
	if active.LimitBytes == st.LimitBytes && target < active.LimitBytes {
		debug.SetMemoryLimit(target)
		active.LimitBytes = target
		active.LimitMiB = int(target / MiB)
		active.Source = newSrc
		lastHeadroomEval = nowFn()
		applied = true
	}
	mu.Unlock()
	if applied && lf != nil {
		lf("memguard: reclaim down-converge phase=%s live_heap=%dMiB non_heap=%dMiB GOMEMLIMIT=%dMiB->%dMiB source=%s hard_cap=%dMiB cap_source=%s",
			phase, liveBytes/uint64(MiB), nonHeapBytes/uint64(MiB), st.LimitBytes/MiB, target/MiB, newSrc, hardCap/MiB, capSrc)
	}
}

// Current returns the last applied Status.
func Current() Status {
	mu.Lock()
	defer mu.Unlock()
	return active
}

// Reclaim triggers a coarse-grained GC + FreeOSMemory cycle at major phase boundaries,
// subject to a 30-second cooldown so frequent calls never thrash CPU, ensures GOMEMLIMIT
// retains safe headroom above post-GC live heap + non-heap overhead, and smoothly down-converges
// an elevated GOMEMLIMIT toward baseLimitBytes once post-GC demand drops by >20%.
// Returns true when executed.
func Reclaim(phase string) bool {
	mu.Lock()
	now := nowFn()
	if !lastReclaim.IsZero() && now.Sub(lastReclaim) < ReclaimCooldown {
		mu.Unlock()
		return false
	}
	lastReclaim = now
	lastHeadroomGC = now
	rfn := reclaimGCFn
	mu.Unlock()

	if rfn == nil {
		rfn = defaultReclaimAndSample
	}
	live, nonHeap := rfn()
	reconcileAfterReclaim(phase, live, nonHeap)
	return true
}

func defaultPostBuildScavenge(_ string) {
	runtime.GC()
	debug.FreeOSMemory()
}

func armPostBuildTimerLocked(wallNow time.Time) {
	if !postBuildPending {
		return
	}
	delay := postBuildDelay
	if delay < 0 {
		delay = 0
	}
	force := false
	if postBuildBusy > 0 {
		if postBuildMaxDefer <= 0 {
			postBuildGen++
			postBuildDeadlineArmed = false
			if postBuildTimer != nil {
				postBuildTimer.Stop()
				postBuildTimer = nil
			}
			return
		}
		if postBuildDeadlineArmed && postBuildTimer != nil {
			return
		}
		rem := postBuildMaxDefer - wallNow.Sub(postBuildPendingSince)
		if rem < 0 {
			rem = 0
		}
		delay = rem
		force = true
	} else if postBuildMaxDefer > 0 && !postBuildPendingSince.IsZero() {
		rem := postBuildMaxDefer - wallNow.Sub(postBuildPendingSince)
		if rem <= 0 {
			delay = 0
			force = true
		} else if rem < delay {
			delay = rem
			force = true
		}
	}
	postBuildGen++
	gen := postBuildGen
	phase := postBuildPhase
	postBuildDeadlineArmed = force
	if postBuildTimer != nil {
		postBuildTimer.Stop()
	}
	postBuildTimer = time.AfterFunc(delay, func() {
		runPostBuildScavenge(gen, phase, force)
	})
}

// BeginPostBuildActivity marks an active hot pagination/read request in flight,
// pausing any pending post-build scavenge quiet countdown until every in-flight
// request completes (up to PostBuildScavengeMaxDefer so continuous overlapping
// requests cannot starve reclamation), then arming a fresh quiet-window timer
// on exit. Callers must invoke the returned function (idempotent; safe with defer).
func BeginPostBuildActivity() func() {
	wallNow := time.Now()
	postBuildMu.Lock()
	postBuildBusy++
	if postBuildPending {
		armPostBuildTimerLocked(wallNow)
	}
	postBuildMu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			releaseNow := time.Now()
			postBuildMu.Lock()
			if postBuildBusy > 0 {
				postBuildBusy--
			}
			if postBuildBusy == 0 && postBuildPending {
				armPostBuildTimerLocked(releaseNow)
			}
			postBuildMu.Unlock()
		})
	}
}

// SchedulePostBuildScavenge queues a trailing-edge debounced, cooldown-throttled,
// non-blocking async GC + debug.FreeOSMemory pass after a cold pool build releases
// transient heap spans, returning freed pages to the OS without stalling hot RPCs.
// Back-to-back calls or pagination activity within PostBuildScavengeDelay reset
// the quiet timer up to PostBuildScavengeMaxDefer so scavenging runs once the
// burst settles without starving under continuous traffic. Returns true when a
// new pending scavenge was queued, or false when debounced into an already-pending
// scavenge or throttled by PostBuildScavengeCooldown.
func SchedulePostBuildScavenge(phase string) bool {
	mu.Lock()
	now := nowFn()
	mu.Unlock()
	wallNow := time.Now()

	postBuildMu.Lock()
	if !postBuildLastRun.IsZero() && now.Sub(postBuildLastRun) < postBuildCooldown {
		postBuildMu.Unlock()
		return false
	}
	alreadyPending := postBuildPending
	postBuildPending = true
	postBuildPhase = phase
	if !alreadyPending || postBuildPendingSince.IsZero() {
		postBuildPendingSince = wallNow
		postBuildDeadlineArmed = false
	}
	armPostBuildTimerLocked(wallNow)
	postBuildMu.Unlock()
	return !alreadyPending
}

func runPostBuildScavenge(gen uint64, phase string, force bool) {
	mu.Lock()
	now := nowFn()
	mu.Unlock()
	wallNow := time.Now()

	postBuildMu.Lock()
	if postBuildGen != gen || !postBuildPending {
		postBuildMu.Unlock()
		return
	}
	if postBuildBusy > 0 && !force {
		// An active read started concurrently with quiet-timer delivery; switch
		// to the max-defer deadline so the pending pass neither collides early
		// nor starves if traffic stays busy.
		postBuildTimer = nil
		postBuildDeadlineArmed = false
		armPostBuildTimerLocked(wallNow)
		postBuildMu.Unlock()
		return
	}
	postBuildTimer = nil
	postBuildPending = false
	postBuildPendingSince = time.Time{}
	postBuildDeadlineArmed = false
	postBuildPhase = ""
	if !postBuildLastRun.IsZero() && now.Sub(postBuildLastRun) < postBuildCooldown {
		postBuildMu.Unlock()
		return
	}
	postBuildLastRun = now
	fn := postBuildFreeFn
	postBuildActive++
	if postBuildIdle == nil {
		postBuildIdle = make(chan struct{})
	}
	postBuildMu.Unlock()

	defer func() {
		postBuildMu.Lock()
		postBuildActive--
		if postBuildActive == 0 && postBuildIdle != nil {
			close(postBuildIdle)
			postBuildIdle = nil
		}
		postBuildMu.Unlock()
	}()
	if fn != nil {
		fn(phase)
	}
}

// StopPostBuildScavenge cancels any pending post-build scavenge timer and waits
// for any currently executing scavenge pass to finish. Safe to call concurrently
// with SchedulePostBuildScavenge and repeatedly during shutdown or test cleanup.
func StopPostBuildScavenge() {
	postBuildMu.Lock()
	postBuildGen++
	postBuildPending = false
	postBuildPendingSince = time.Time{}
	postBuildDeadlineArmed = false
	postBuildPhase = ""
	if postBuildTimer != nil {
		postBuildTimer.Stop()
		postBuildTimer = nil
	}
	idle := postBuildIdle
	postBuildMu.Unlock()
	if idle != nil {
		<-idle
	}
}

// ResetPostBuildScavengeForTest stops any pending or active post-build scavenge
// pass and clears cooldown state so tests stay isolated from prior runs.
func ResetPostBuildScavengeForTest() {
	StopPostBuildScavenge()
	postBuildMu.Lock()
	postBuildLastRun = time.Time{}
	postBuildMu.Unlock()
}

// SetPostBuildScavengeForTest temporarily overrides post-build scavenge delay,
// cooldown, and callback for deterministic cross-package tests without waiting
// for the production quiet delay. Always defer the returned restore closure.
func SetPostBuildScavengeForTest(delay, cooldown time.Duration, fn func(string)) func() {
	StopPostBuildScavenge()
	postBuildMu.Lock()
	origDelay := postBuildDelay
	origCooldown := postBuildCooldown
	origFree := postBuildFreeFn
	postBuildDelay = delay
	postBuildCooldown = cooldown
	postBuildLastRun = time.Time{}
	if fn != nil {
		postBuildFreeFn = fn
	}
	postBuildMu.Unlock()
	return func() {
		StopPostBuildScavenge()
		postBuildMu.Lock()
		postBuildDelay = origDelay
		postBuildCooldown = origCooldown
		postBuildFreeFn = origFree
		postBuildLastRun = time.Time{}
		postBuildMu.Unlock()
	}
}

// SetPostBuildScavengeMaxDeferForTest temporarily overrides the maximum
// deferral cap for pending post-build scavenges in tests. Always defer the
// returned restore closure.
func SetPostBuildScavengeMaxDeferForTest(maxDefer time.Duration) func() {
	StopPostBuildScavenge()
	postBuildMu.Lock()
	origMaxDefer := postBuildMaxDefer
	postBuildMaxDefer = maxDefer
	postBuildMu.Unlock()
	return func() {
		StopPostBuildScavenge()
		postBuildMu.Lock()
		postBuildMaxDefer = origMaxDefer
		postBuildMu.Unlock()
	}
}

// ParseProcStatus extracts VmRSS, VmHWM, and VmSwap (in bytes) from Linux /proc/self/status text.
func ParseProcStatus(r io.Reader) (rss, hwm, swap int64) {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "VmRSS:"):
			rss = parseProcKB(line[len("VmRSS:"):])
		case strings.HasPrefix(line, "VmHWM:"):
			hwm = parseProcKB(line[len("VmHWM:"):])
		case strings.HasPrefix(line, "VmSwap:"):
			swap = parseProcKB(line[len("VmSwap:"):])
		}
	}
	return rss, hwm, swap
}

func parseProcKB(val string) int64 {
	fields := strings.Fields(val)
	if len(fields) == 0 {
		return 0
	}
	n, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	if len(fields) >= 2 && strings.EqualFold(fields[1], "kB") {
		return n * 1024
	}
	return n
}

// Sample reads current Linux /proc/self/status (when available) and runtime.MemStats.
func Sample() RuntimeSample {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	st := Current()
	out := RuntimeSample{
		HeapAllocBytes:   ms.HeapAlloc,
		HeapInuseBytes:   ms.HeapInuse,
		HeapIdleBytes:    ms.HeapIdle,
		HeapReleasedByte: ms.HeapReleased,
		SysBytes:         ms.Sys,
		NumGC:            ms.NumGC,
		LimitBytes:       st.LimitBytes,
		GOGC:             st.GOGC,
		Source:           st.Source,
	}
	if f, err := os.Open("/proc/self/status"); err == nil {
		out.VmRSSBytes, out.VmHWMBytes, out.VmSwapBytes = ParseProcStatus(f)
		_ = f.Close()
	}
	return out
}

// FormatHeartbeat renders the structured health/telemetry heartbeat line for logs.
func FormatHeartbeat(stage, progress string, s RuntimeSample, stateBytes, eventsBytes int64, archives int) string {
	return fmt.Sprintf("stage=%s progress=%s rss_mib=%d hwm_mib=%d swap_mib=%d heap_mib=%d limit_mib=%d state_mb=%.1f events_mb=%.1f archives=%d",
		stage, progress,
		s.VmRSSBytes/MiB, s.VmHWMBytes/MiB, s.VmSwapBytes/MiB,
		int64(s.HeapAllocBytes)/MiB, s.LimitBytes/MiB,
		float64(stateBytes)/1e6, float64(eventsBytes)/1e6, archives)
}
