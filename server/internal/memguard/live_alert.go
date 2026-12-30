package memguard

import (
	"fmt"
	"math"
	"math/bits"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultLiveHeapAlertPercent   = 80
	maxLiveHeapAlertPercent       = 99
	defaultLiveHeapRecoverGap     = 10
	defaultLiveHeapAlertSamples   = 3
	maxLiveHeapAlertSamples       = 60
	defaultLiveHeapRecoverSamples = 2
	defaultLiveHeapAlertCooldown  = 15 * time.Minute
)

// liveHeapPolicy configures sustained live-heap vs GOMEMLIMIT self-reporting.
// alertPercent <= 0 disables alerting.
type liveHeapPolicy struct {
	alertPercent   int
	recoverPercent int
	alertSamples   int
	recoverSamples int
	cooldown       time.Duration
}

func (p liveHeapPolicy) enabled() bool {
	return p.alertPercent > 0
}

func deriveRecoverPercent(alertPercent int) int {
	switch {
	case alertPercent <= 0:
		return 0
	case alertPercent > defaultLiveHeapRecoverGap:
		return alertPercent - defaultLiveHeapRecoverGap
	case alertPercent > 1:
		return alertPercent - 1
	default:
		return 1
	}
}

func defaultLiveHeapPolicy() liveHeapPolicy {
	return liveHeapPolicy{
		alertPercent:   defaultLiveHeapAlertPercent,
		recoverPercent: deriveRecoverPercent(defaultLiveHeapAlertPercent),
		alertSamples:   defaultLiveHeapAlertSamples,
		recoverSamples: defaultLiveHeapRecoverSamples,
		cooldown:       defaultLiveHeapAlertCooldown,
	}
}

func normalizeLiveHeapPolicy(p liveHeapPolicy) liveHeapPolicy {
	if p.alertPercent <= 0 {
		return liveHeapPolicy{}
	}
	if p.alertPercent > maxLiveHeapAlertPercent {
		p.alertPercent = maxLiveHeapAlertPercent
	}
	if p.recoverPercent <= 0 || p.recoverPercent > p.alertPercent {
		p.recoverPercent = deriveRecoverPercent(p.alertPercent)
	}
	if p.alertSamples < 1 {
		p.alertSamples = 1
	}
	if p.recoverSamples < 1 {
		p.recoverSamples = 1
	}
	if p.cooldown < 0 {
		p.cooldown = 0
	}
	return p
}

// liveHeapPolicyFromEnv parses optional environment overrides for live-heap soft-limit alerting and returns the policy
// together with a short description for the startup log line.
func liveHeapPolicyFromEnv(lookupEnv func(string) (string, bool), logf func(string, ...any)) (liveHeapPolicy, string) {
	policy := defaultLiveHeapPolicy()
	if pct, ok := envNumber(lookupEnv, EnvLiveHeapAlertPercent, maxLiveHeapAlertPercent, logf); ok {
		if pct == 0 {
			return liveHeapPolicy{}, "off (" + EnvLiveHeapAlertPercent + "=0 turns it off)"
		}
		policy.alertPercent = int(pct)
		policy.recoverPercent = deriveRecoverPercent(policy.alertPercent)
	}
	if raw, ok := lookupEnv(EnvLiveHeapAlertSamples); ok && strings.TrimSpace(raw) != "" {
		v, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
		if err != nil || v < 1 || v > maxLiveHeapAlertSamples {
			logf("memguard: ignoring %s=%q (want an integer from 1 to %d)", EnvLiveHeapAlertSamples, raw, maxLiveHeapAlertSamples)
		} else {
			policy.alertSamples = int(v)
		}
	}
	policy = normalizeLiveHeapPolicy(policy)
	return policy, fmt.Sprintf("at >=%d%% (recover <%d%%, %d samples, %s cooldown)",
		policy.alertPercent, policy.recoverPercent, policy.alertSamples, policy.cooldown)
}

// readSoftLimit returns the Go runtime's currently effective soft memory limit without changing it.
func readSoftLimit() int64 {
	return debug.SetMemoryLimit(-1)
}

// observedLiveHeap returns the live heap bytes to compare against the soft limit: post-GC live heap
// (/gc/heap/live:bytes) when available, falling back to allocated heap objects (/memory/classes/heap/objects:bytes)
// before the first completed GC cycle.
func observedLiveHeap(u usage) uint64 {
	if u.live > 0 {
		return u.live
	}
	return u.heapAlloc
}

// atOrAbovePercent reports whether value/limit >= pct/100 using overflow-safe 128-bit unsigned arithmetic.
func atOrAbovePercent(value, limit uint64, pct int) bool {
	if limit == 0 || pct <= 0 {
		return false
	}
	hi1, lo1 := bits.Mul64(value, 100)
	hi2, lo2 := bits.Mul64(limit, uint64(pct))
	return hi1 > hi2 || (hi1 == hi2 && lo1 >= lo2)
}

// liveHeapMonitor tracks consecutive live-heap readings against the active GOMEMLIMIT soft limit and emits
// cooldown-throttled structured operational warnings and hysteresis recovery logs. Safe for concurrent use.
type liveHeapMonitor struct {
	role   string
	policy liveHeapPolicy
	logf   func(string, ...any)

	mu         sync.Mutex
	hasPrev    bool
	prevTime   time.Time
	prevUsage  usage
	highStreak int
	lowStreak  int
	alerting   bool
	lastAlert  time.Time
}

func newLiveHeapMonitor(role string, policy liveHeapPolicy, logf func(string, ...any)) *liveHeapMonitor {
	role = strings.TrimSpace(role)
	if role == "" {
		role = "process"
	}
	return &liveHeapMonitor{
		role:   role,
		policy: normalizeLiveHeapPolicy(policy),
		logf:   logf,
	}
}

func (m *liveHeapMonitor) resetLocked() {
	m.highStreak = 0
	m.lowStreak = 0
	m.alerting = false
	m.lastAlert = time.Time{}
}

func (m *liveHeapMonitor) isAlerting() bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.alerting
}

// observe evaluates one memory sample against softLimit (bytes from debug.SetMemoryLimit(-1)). When no soft limit is
// configured (softLimit <= 0 or math.MaxInt64), it skips safely without alerting. snapshotStem is the newest local
// memguard snapshot stem (never a directory path), or empty when none has been written.
func (m *liveHeapMonitor) observe(now time.Time, softLimit int64, u usage, snapshotStem string) {
	if m == nil {
		return
	}
	var line string

	m.mu.Lock()
	allocRateMiBS, gcCyclesPerMin, gcCPUPct := m.ratesLocked(now, u)
	m.prevTime = now
	m.prevUsage = u
	m.hasPrev = true

	if !m.policy.enabled() || softLimit <= 0 || softLimit == math.MaxInt64 {
		m.resetLocked()
		m.mu.Unlock()
		return
	}

	live := observedLiveHeap(u)
	limit := uint64(softLimit)
	ratioPct := float64(live) * 100 / float64(limit)

	switch {
	case atOrAbovePercent(live, limit, m.policy.alertPercent):
		m.highStreak++
		m.lowStreak = 0
		if m.highStreak >= m.policy.alertSamples {
			if !m.alerting || now.Before(m.lastAlert) || now.Sub(m.lastAlert) >= m.policy.cooldown {
				m.alerting = true
				m.lastAlert = now
				line = formatLiveHeapAlert(m.role, live, limit, ratioPct, m.policy.alertPercent, m.highStreak,
					u, allocRateMiBS, gcCyclesPerMin, gcCPUPct, snapshotStem)
			}
		}
	case !atOrAbovePercent(live, limit, m.policy.recoverPercent):
		m.highStreak = 0
		if m.alerting {
			m.lowStreak++
			if m.lowStreak >= m.policy.recoverSamples {
				belowCount := m.lowStreak
				m.alerting = false
				m.lastAlert = time.Time{}
				m.lowStreak = 0
				line = formatLiveHeapRecovery(m.role, live, limit, ratioPct, m.policy.recoverPercent, belowCount,
					u, gcCPUPct)
			}
		} else {
			m.lowStreak = 0
		}
	default:
		// Inside the hysteresis band [recoverPercent, alertPercent): clear partial streaks without flipping state.
		m.highStreak = 0
		m.lowStreak = 0
	}
	m.mu.Unlock()

	if line != "" && m.logf != nil {
		m.logf("%s", line)
	}
}

func (m *liveHeapMonitor) ratesLocked(now time.Time, u usage) (allocRateMiBS, gcCyclesPerMin, gcCPUPct float64) {
	if m.hasPrev && now.After(m.prevTime) {
		dt := now.Sub(m.prevTime)
		if u.totalAlloc >= m.prevUsage.totalAlloc {
			allocRateMiBS = float64(u.totalAlloc-m.prevUsage.totalAlloc) / float64(mib) / dt.Seconds()
		}
		if u.numGC >= m.prevUsage.numGC {
			gcCyclesPerMin = float64(u.numGC-m.prevUsage.numGC) / dt.Minutes()
		}
		dGC := u.gcCPUSeconds - m.prevUsage.gcCPUSeconds
		dTotal := u.totalCPUSeconds - m.prevUsage.totalCPUSeconds
		if dGC >= 0 && dTotal > 0 {
			gcCPUPct = clampPercent(dGC / dTotal * 100)
			return allocRateMiBS, gcCyclesPerMin, gcCPUPct
		}
	}
	if u.gcCPUSeconds >= 0 && u.totalCPUSeconds > 0 {
		gcCPUPct = clampPercent(u.gcCPUSeconds / u.totalCPUSeconds * 100)
	}
	return allocRateMiBS, gcCyclesPerMin, gcCPUPct
}

func clampPercent(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

func formatLiveHeapAlert(role string, live, limit uint64, ratioPct float64, thresholdPct, consecutive int,
	u usage, allocRateMiBS, gcCyclesPerMin, gcCPUPct float64, snapshotStem string) string {
	heapAlloc := u.heapAlloc
	if heapAlloc == 0 {
		heapAlloc = live
	}
	base := fmt.Sprintf(
		"memguard: WARN live_heap_soft_limit_high role=%s live_heap_bytes=%d live_heap_mib=%d heap_alloc_bytes=%d heap_alloc_mib=%d in_use_bytes=%d in_use_mib=%d soft_limit_bytes=%d soft_limit_mib=%d ratio_pct=%.1f threshold_pct=%d consecutive=%d next_gc_bytes=%d next_gc_mib=%d alloc_rate_mib_s=%.2f gc_cycles_per_min=%.2f gc_cpu_pct=%.2f num_gc=%d goroutines=%d",
		role,
		live, live/mib,
		heapAlloc, heapAlloc/mib,
		u.inUse, u.inUse/mib,
		limit, limit/mib,
		ratioPct, thresholdPct, consecutive,
		u.nextGC, u.nextGC/mib,
		allocRateMiBS, gcCyclesPerMin, gcCPUPct,
		u.numGC, u.goroutines,
	)
	if snapshotStem != "" {
		heapFile := snapshotStem + heapSuffix
		return fmt.Sprintf(`%s snapshot=%s inspect="go tool pprof -top -sample_index=inuse_space %s"`, base, heapFile, heapFile)
	}
	return base + " snapshot=none"
}

func formatLiveHeapRecovery(role string, live, limit uint64, ratioPct float64, recoverPct, belowCount int,
	u usage, gcCPUPct float64) string {
	heapAlloc := u.heapAlloc
	if heapAlloc == 0 {
		heapAlloc = live
	}
	return fmt.Sprintf(
		"memguard: INFO live_heap_soft_limit_recovered role=%s live_heap_bytes=%d live_heap_mib=%d heap_alloc_bytes=%d heap_alloc_mib=%d soft_limit_bytes=%d soft_limit_mib=%d ratio_pct=%.1f recover_pct=%d consecutive_below=%d next_gc_bytes=%d next_gc_mib=%d gc_cpu_pct=%.2f goroutines=%d",
		role,
		live, live/mib,
		heapAlloc, heapAlloc/mib,
		limit, limit/mib,
		ratioPct, recoverPct, belowCount,
		u.nextGC, u.nextGC/mib,
		gcCPUPct, u.goroutines,
	)
}
