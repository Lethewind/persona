package history

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Synthetic /proc/self/status-shaped content. The lifetime VmHWM is far above
// the 240 MiB line (the failure mode this fixes: one heavy pass can pin the
// lifetime peak above the yield line for the whole process lifetime) while the
// live VmRSS has fallen back below it. All values are synthetic round numbers.
const syntheticProcStatus = `Name:	enkeep-memory
Umask:	0022
State:	S (sleeping)
Tgid:	12345
VmPeak:	  1500000 kB
VmSize:	  987654 kB
VmLck:	       0 kB
VmRSS:	  245760 kB
VmRSSAnon:	  200000 kB
VmRSSFile:	   40000 kB
VmHWM:	  409600 kB
VmHWMAnon:	  380000 kB
Threads:	16
`

func TestParseProcStatusFieldMiBReadsLiveRSSAndIgnoresHWM(t *testing.T) {
	// VmRSS 245760 kB == 240 MiB; VmHWM 409600 kB == 400 MiB. The guard's
	// default sampler must select the live field, never the lifetime peak.
	rss, ok := parseProcStatusFieldMiB(syntheticProcStatus, "VmRSS:")
	if !ok {
		t.Fatal("VmRSS field should parse")
	}
	if rss != 240 {
		t.Errorf("VmRSS MiB = %d, want 240", rss)
	}
	hwm, ok := parseProcStatusFieldMiB(syntheticProcStatus, "VmHWM:")
	if !ok || hwm != 400 {
		t.Errorf("VmHWM parse = (%d,%v), want (400,true)", hwm, ok)
	}
	// The colon-prefixed exact field must not match sibling fields.
	anon, ok := parseProcStatusFieldMiB(syntheticProcStatus, "VmRSSAnon:")
	if !ok || anon != 195 { // 200000 kB / 1024 = 195 MiB
		t.Errorf("VmRSSAnon parse = (%d,%v), want (195,true)", anon, ok)
	}
}

func TestParseProcStatusFieldMiBSiblingsAndMalformed(t *testing.T) {
	// A status that only carries VmRSSAnon must not satisfy the VmRSS prefix
	// because the requested prefix includes the colon.
	onlyAnon := "VmRSSAnon:\t 102400 kB\nVmHWM:\t 204800 kB\n"
	if v, ok := parseProcStatusFieldMiB(onlyAnon, "VmRSS:"); ok {
		t.Errorf("VmRSS: must not match VmRSSAnon line, got %d", v)
	}
	if v, ok := parseProcStatusFieldMiB(onlyAnon, "VmHWM:"); !ok || v != 200 {
		t.Errorf("VmHWM = (%d,%v), want (200,true)", v, ok)
	}

	bad := []string{
		"VmRSS:\n",           // no value
		"VmRSS:  abc kB\n",   // non-numeric
		"VmRSS:  0 kB\n",     // zero
		"VmRSS:  -1024 kB\n", // negative
		"Name: synthetic\n",  // field absent
		"",                   // empty content
	}
	for i, content := range bad {
		if v, ok := parseProcStatusFieldMiB(content, "VmRSS:"); ok {
			t.Errorf("case %d: malformed/absent VmRSS must not parse, got %d", i, v)
		}
	}
}

// recheckGuard builds a deterministic guard with a fake reclaim hook, a fixed
// clock and a fresh 30s cooldown gate. The sampler is driven by the test.
func recheckGuard(t *testing.T, threshold int64, now *time.Time, sample MemorySampler, reclaim MemoryReclaimer) *MemoryGuard {
	t.Helper()
	return &MemoryGuard{
		thresholdMiB: threshold,
		sample:       sample,
		reclaim:      reclaim,
		now:          func() time.Time { return *now },
		gate:         &memoryReclaimGate{cooldown: DefaultMemoryReclaimCooldown},
	}
}

func TestMemoryGuardReclaimThenRecoverDoesNotYield(t *testing.T) {
	cur := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	var sampleCalls, reclaimCalls int
	sample := func() int64 {
		sampleCalls++
		if sampleCalls == 1 {
			return 300 // over the 240 line before reclaim
		}
		return 200 // live RSS falls back after GC + FreeOSMemory
	}
	g := recheckGuard(t, DefaultMemoryYieldMiB, &cur, sample, func() { reclaimCalls++ })

	yield, miB := g.ShouldYield()
	if yield {
		t.Fatalf("post-reclaim RSS 200 <= 240 must not yield, got miB=%d", miB)
	}
	if miB != 200 {
		t.Errorf("reported MiB = %d, want post-reclaim sample 200", miB)
	}
	if reclaimCalls != 1 {
		t.Errorf("reclaim calls = %d, want exactly 1", reclaimCalls)
	}
	if sampleCalls != 2 {
		t.Errorf("sample calls = %d, want first sample + confirming re-sample = 2", sampleCalls)
	}
}

func TestMemoryGuardReclaimStillOverLineYields(t *testing.T) {
	cur := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	var sampleCalls, reclaimCalls int
	sample := func() int64 {
		sampleCalls++
		return 300 // stays over the line even after reclaim
	}
	g := recheckGuard(t, DefaultMemoryYieldMiB, &cur, sample, func() { reclaimCalls++ })

	yield, miB := g.ShouldYield()
	if !yield || miB != 300 {
		t.Fatalf("still-over RSS must yield, got yield=%v miB=%d", yield, miB)
	}
	if reclaimCalls != 1 {
		t.Errorf("reclaim calls = %d, want 1", reclaimCalls)
	}
	if sampleCalls != 2 {
		t.Errorf("sample calls = %d, want 2 (sample + re-sample)", sampleCalls)
	}
}

func TestMemoryGuardReclaimCooldownSkipsRepeat(t *testing.T) {
	cur := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	var sampleCalls, reclaimCalls int
	sample := func() int64 {
		sampleCalls++
		return 300
	}
	g := recheckGuard(t, DefaultMemoryYieldMiB, &cur, sample, func() { reclaimCalls++ })

	// First over-threshold reading: reclaim + re-sample.
	if yield, _ := g.ShouldYield(); !yield {
		t.Fatal("first call should yield while over threshold")
	}
	if reclaimCalls != 1 || sampleCalls != 2 {
		t.Fatalf("first round: reclaim=%d samples=%d, want 1/2", reclaimCalls, sampleCalls)
	}

	// 10s later, inside the 30s cooldown: no second reclaim; the single
	// first sample still judges pressure.
	cur = cur.Add(10 * time.Second)
	if yield, miB := g.ShouldYield(); !yield || miB != 300 {
		t.Fatalf("cooldown call should yield on the existing sample, yield=%v miB=%d", yield, miB)
	}
	if reclaimCalls != 1 {
		t.Errorf("reclaim calls inside cooldown = %d, want still 1", reclaimCalls)
	}
	if sampleCalls != 3 {
		t.Errorf("sample calls inside cooldown = %d, want 3 (no re-sample)", sampleCalls)
	}

	// 31s after the first reclaim (21s after the throttled call): cooldown
	// elapsed, so one more reclaim + confirming re-sample runs.
	cur = cur.Add(21 * time.Second)
	if yield, _ := g.ShouldYield(); !yield {
		t.Fatal("after cooldown expiry the over-line reading should still yield")
	}
	if reclaimCalls != 2 {
		t.Errorf("reclaim calls after cooldown = %d, want 2", reclaimCalls)
	}
	if sampleCalls != 5 {
		t.Errorf("sample calls after cooldown = %d, want 5", sampleCalls)
	}
}

func TestMemoryGuardNoReclaimWhenUnderThreshold(t *testing.T) {
	cur := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	var sampleCalls, reclaimCalls int
	g := recheckGuard(t, DefaultMemoryYieldMiB, &cur,
		func() int64 { sampleCalls++; return 100 },
		func() { reclaimCalls++ })

	yield, miB := g.ShouldYield()
	if yield || miB != 100 {
		t.Fatalf("RSS 100 must not yield, got yield=%v miB=%d", yield, miB)
	}
	if reclaimCalls != 0 || sampleCalls != 1 {
		t.Errorf("under-threshold path: reclaim=%d samples=%d, want 0/1", reclaimCalls, sampleCalls)
	}
}

// TestMemoryGuardReclaimGateConcurrent proves the cooldown gate serializes
// concurrent per-unit checks: with one fixed clock only one reclaim runs even
// when many workers observe the over-line sample at once.
func TestMemoryGuardReclaimGateConcurrent(t *testing.T) {
	cur := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	var reclaimCalls atomic.Int32
	g := recheckGuard(t, DefaultMemoryYieldMiB, &cur,
		func() int64 { return 300 },
		func() { reclaimCalls.Add(1) })

	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = g.ShouldYield()
		}()
	}
	wg.Wait()
	if got := reclaimCalls.Load(); got != 1 {
		t.Errorf("concurrent reclaim calls = %d, want exactly 1 (gate + fixed clock)", got)
	}
}

// TestNewMemoryGuardInjectedSamplerStaysPure verifies the constructor contract
// the task relies on: a caller-supplied sampler is deterministic and never
// wires the real GC/FreeOSMemory hook.
func TestNewMemoryGuardInjectedSamplerStaysPure(t *testing.T) {
	var calls atomic.Int32
	g := NewMemoryGuard(200, func() int64 {
		calls.Add(1)
		return 210
	})
	if g.Threshold() != 200 {
		t.Errorf("threshold = %d, want 200", g.Threshold())
	}
	if g.reclaim != nil {
		t.Fatal("injected sampler must not carry the real reclaim hook (tests stay deterministic)")
	}
	if g.gate != nil {
		t.Fatal("injected sampler path must not share the production reclaim gate")
	}
	yield, miB := g.ShouldYield()
	if !yield || miB != 210 {
		t.Fatalf("injected guard = (yield=%v, miB=%d), want (true,210)", yield, miB)
	}
	if calls.Load() != 1 {
		t.Errorf("injected path must sample exactly once, got %d", calls.Load())
	}

	// Non-positive threshold falls back to the locked default.
	g2 := NewMemoryGuard(0, func() int64 { return 10 })
	if g2.Threshold() != DefaultMemoryYieldMiB || DefaultMemoryYieldMiB != 240 {
		t.Errorf("default threshold = %d (const %d), want 240", g2.Threshold(), DefaultMemoryYieldMiB)
	}
}

// TestNewMemoryGuardDefaultWiresLiveSampler verifies the nil-sampler
// production path selects the live-RSS sampler and the real throttled reclaim.
func TestNewMemoryGuardDefaultWiresLiveSampler(t *testing.T) {
	g := NewMemoryGuard(0, nil)
	if g.Threshold() != DefaultMemoryYieldMiB {
		t.Errorf("default threshold = %d, want %d", g.Threshold(), DefaultMemoryYieldMiB)
	}
	if g.sample == nil {
		t.Fatal("nil sampler must resolve to DefaultCurrentMemoryMiB")
	}
	if g.reclaim == nil {
		t.Fatal("default guard must wire the GC + FreeOSMemory reclaim hook")
	}
	if g.gate != defaultMemoryReclaimGate {
		t.Fatal("default guard must share the process-wide cooldown gate")
	}
	if g.gate.cooldown != 30*time.Second {
		t.Errorf("gate cooldown = %v, want 30s", g.gate.cooldown)
	}
	if DefaultMemoryReclaimCooldown != 30*time.Second {
		t.Errorf("DefaultMemoryReclaimCooldown = %v, want 30s", DefaultMemoryReclaimCooldown)
	}
	// Smoke test of the real sampler: must return a non-negative MiB value on
	// every platform (Linux reads VmRSS; other platforms use HeapInuse+StackInuse).
	if v := DefaultCurrentMemoryMiB(); v < 0 {
		t.Errorf("DefaultCurrentMemoryMiB = %d, want >= 0", v)
	}
	if got := g.Sample(); got < 0 {
		t.Errorf("guard Sample = %d, want >= 0", got)
	}
}

func TestMemoryGuardNilReceiverAndSample(t *testing.T) {
	var g *MemoryGuard
	if yield, miB := g.ShouldYield(); yield || miB != 0 {
		t.Errorf("nil guard ShouldYield = (%v,%d), want (false,0)", yield, miB)
	}
	if g.Sample() != 0 || g.Threshold() != 0 {
		t.Errorf("nil guard Sample/Threshold = %d/%d, want 0/0", g.Sample(), g.Threshold())
	}
}
