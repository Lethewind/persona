package history

import (
	"context"
	"os"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// History lane memory and yield discipline: the history lane runs only as a
// low-priority background pass. Before the run and before every unit it samples
// the process's CURRENT resident memory; when the live RSS exceeds MemoryYieldMiB
// (default 240 MiB) it stops dispatching new units and yields back to the daily
// lane. A separate injected YieldFunc carries the seamless daily-run / pause
// signal so the two heavy lanes never overlap.
//
// The sampler reads VmRSS from /proc/self/status on Linux — the live resident
// set, which falls back after a heavy extraction pass — and NOT VmHWM, the
// lifetime peak that only rises and would stay above the yield line for the
// rest of the process lifetime after one large daily run. When the live sample
// is over the line, the default guard performs one throttled GC plus
// FreeOSMemory reclamation and re-samples once before declaring pressure.

// DefaultMemoryYieldMiB is the hard yield line for the history executor. The
// target nightly peak is ≤220 MiB; 240 MiB is the explicit active-yield
// threshold.
const DefaultMemoryYieldMiB int64 = 240

// DefaultMemoryReclaimCooldown throttles best-effort memory reclamation: a
// reclaim + confirming re-sample runs at most once per cooldown window while
// RSS stays over the yield line. The gate is shared across guard instances
// (the executor builds one guard per round), so the cooldown spans rounds.
const DefaultMemoryReclaimCooldown = 30 * time.Second

// MemorySampler returns the process current resident memory in whole MiB.
type MemorySampler func() int64

// MemoryReclaimer releases as much idle heap and returned OS pages as
// possible before the confirming re-sample. Production wires
// runtime.GC + debug.FreeOSMemory; tests inject a deterministic counter.
type MemoryReclaimer func()

// memoryReclaimGate serializes and throttles reclaim attempts. acquire stamps
// the gate when a reclaim may run at now; it returns false when the previous
// reclaim is still inside the cooldown. A successful acquire records now as
// the last reclaim time.
type memoryReclaimGate struct {
	mu       sync.Mutex
	last     time.Time
	cooldown time.Duration
}

func (g *memoryReclaimGate) acquire(now time.Time) bool {
	if g == nil {
		return true
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.cooldown > 0 && !g.last.IsZero() && now.Sub(g.last) < g.cooldown {
		return false
	}
	g.last = now
	return true
}

// defaultMemoryReclaimGate is the process-wide throttle for the real sampling
// path. It is shared by every guard built with a nil sampler.
var defaultMemoryReclaimGate = &memoryReclaimGate{cooldown: DefaultMemoryReclaimCooldown}

// defaultMemoryReclaim is the production reclaim hook: a full GC followed by
// returning freed pages to the kernel.
func defaultMemoryReclaim() {
	runtime.GC()
	debug.FreeOSMemory()
}

// MemoryGuard evaluates the yield threshold against an injectable sampler.
//
// The zero-value-ish construction path is NewMemoryGuard: a nil sampler selects
// the real live-RSS sampler together with the throttled GC recheck; a non-nil
// sampler is treated as a deterministic injected port and is judged on its
// single sample with no real GC (the optional reclaim hook stays nil unless a
// test or caller wires one explicitly).
type MemoryGuard struct {
	thresholdMiB int64
	sample       MemorySampler

	// reclaim is the optional best-effort release hook run after an
	// over-threshold sample and before the confirming re-sample. Nil means
	// the guard declares pressure from the single sample (the injected
	// deterministic path).
	reclaim MemoryReclaimer
	// now is the clock for the reclaim cooldown (defaults to time.Now).
	now func() time.Time
	// gate throttles reclaim attempts. Nil means every over-threshold check
	// may run the reclaim hook (hand-built test guards usually supply a gate).
	gate *memoryReclaimGate
}

// NewMemoryGuard builds a guard. A non-positive threshold falls back to the
// locked 240 MiB. A nil sampler uses DefaultCurrentMemoryMiB (live VmRSS on
// Linux) and wires the production throttled GC recheck; a non-nil sampler is
// used as-is and never triggers a real GC.
func NewMemoryGuard(thresholdMiB int64, sample MemorySampler) *MemoryGuard {
	if thresholdMiB <= 0 {
		thresholdMiB = DefaultMemoryYieldMiB
	}
	g := &MemoryGuard{
		thresholdMiB: thresholdMiB,
		now:          time.Now,
	}
	if sample == nil {
		g.sample = DefaultCurrentMemoryMiB
		g.reclaim = defaultMemoryReclaim
		g.gate = defaultMemoryReclaimGate
	} else {
		g.sample = sample
	}
	return g
}

// ShouldYield reports whether current memory is strictly above the threshold
// and returns the sampled MiB value for the report. On the real sampling path
// an over-threshold reading triggers at most one cooldown-throttled reclaim
// followed by one confirming re-sample; the returned value is the post-reclaim
// sample when a recheck ran.
func (g *MemoryGuard) ShouldYield() (bool, int64) {
	if g == nil {
		return false, 0
	}
	miB := g.sample()
	if miB <= g.thresholdMiB {
		return false, miB
	}
	if g.reclaim != nil {
		now := time.Now()
		if g.now != nil {
			now = g.now()
		}
		if g.gate == nil || g.gate.acquire(now) {
			g.reclaim()
			miB = g.sample()
		}
	}
	return miB > g.thresholdMiB, miB
}

// Sample returns the guard's underlying sampler value without any reclaim or
// threshold judgement; the executor uses it for per-unit peak recording.
func (g *MemoryGuard) Sample() int64 {
	if g == nil || g.sample == nil {
		return 0
	}
	return g.sample()
}

// Threshold returns the configured yield threshold in MiB.
func (g *MemoryGuard) Threshold() int64 {
	if g == nil {
		return 0
	}
	return g.thresholdMiB
}

// DefaultCurrentMemoryMiB samples the process's CURRENT resident memory in
// whole MiB: VmRSS from /proc/self/status on Linux (the CI gate and
// production Linux hosts), falling back to the live Go heap/stack in-use
// estimate (HeapInuse+StackInuse) on other platforms. It deliberately avoids
// MemStats.Sys (reserved/virtual address space that does not fall back) and
// the Linux VmHWM lifetime peak. Tests inject their own sampler regardless.
func DefaultCurrentMemoryMiB() int64 {
	if v, ok := procStatusFieldMiB("VmRSS:"); ok {
		return v
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return int64((ms.HeapInuse + ms.StackInuse) / (1 << 20))
}

// parseProcStatusFieldMiB parses one "Field:   <kB> kB" line from Linux
// /proc/self/status content and returns the value in whole MiB (kB/1024).
// The field argument is the exact line prefix including the colon (for
// example "VmRSS:"); the trailing colon keeps sibling fields such as
// "VmRSSAnon:" from matching. It returns (0, false) when the field is absent
// or its value is not a positive integer.
func parseProcStatusFieldMiB(content, field string) (int64, bool) {
	for _, line := range strings.Split(content, "\n") {
		if !strings.HasPrefix(line, field) {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return 0, false
		}
		kB, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil || kB <= 0 {
			return 0, false
		}
		return kB / 1024, true
	}
	return 0, false
}

// procStatusFieldMiB reads /proc/self/status and parses the named field.
func procStatusFieldMiB(field string) (int64, bool) {
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0, false
	}
	return parseProcStatusFieldMiB(string(b), field)
}

// YieldFunc is the injected cooperation signal. It returns yield=true with a
// short machine-readable reason when the history run must stop for the daily
// lane, a background pause, or another heavy task. The production adapter
// wires it to the curator's background-pause/run state; tests inject a fake.
type YieldFunc func(ctx context.Context) (yield bool, reason string)

// yieldState is the run-scoped stop flag shared by worker goroutines.
type yieldState struct {
	stop   atomic.Bool
	reason atomic.Value // string
}

func (y *yieldState) trigger(reason string) {
	y.reason.Store(reason)
	y.stop.Store(true)
}

func (y *yieldState) stopped() bool { return y.stop.Load() }

func (y *yieldState) reasonOr(fallback string) string {
	if v := y.reason.Load(); v != nil {
		if s, ok := v.(string); ok && s != "" {
			return s
		}
	}
	return fallback
}
