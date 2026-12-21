package loadadmit

import (
	"math"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

var snapshotNow = time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

func TestExternalFromSampleHeavyFreshness(t *testing.T) {
	cfg := assistantwire.ExternalSignalConfig{Enabled: true}
	sample := &proto.ExternalSignalSample{HeavyPresent: true, HeavyReservedBytes: 6 * GiB,
		HeavySampleUnix: snapshotNow.Unix()}
	if got := ExternalFromSample(sample, assistantwire.ExternalSignalConfig{}, snapshotNow); got.HeavyReservedBytes() != 0 {
		t.Fatalf("disabled config consumed node summary: %d", got.HeavyReservedBytes())
	}
	if got := ExternalFromSample(sample, cfg, snapshotNow); got.HeavyReservedBytes() != 6*GiB {
		t.Fatalf("fresh heavy reserve = %d, want 6GiB", got.HeavyReservedBytes())
	}

	sample.HeavySampleUnix = snapshotNow.Add(-181 * time.Second).Unix()
	if got := ExternalFromSample(sample, cfg, snapshotNow); got.HeavyReservedBytes() != 0 {
		t.Fatalf("stale heavy reserve = %d, want 0", got.HeavyReservedBytes())
	}
	cfg.HeavyJobsMaxAgeSeconds = 300
	if got := ExternalFromSample(sample, cfg, snapshotNow); got.HeavyReservedBytes() != 6*GiB {
		t.Fatalf("configured heavy max age rejected sample: %d", got.HeavyReservedBytes())
	}
	sample.HeavySampleUnix = snapshotNow.Add(2 * time.Minute).Unix()
	if got := ExternalFromSample(sample, cfg, snapshotNow); got.HeavyReservedBytes() != 0 {
		t.Fatalf("future heavy sample was accepted: %+v", got)
	}
	if got := ExternalFromSample(nil, cfg, snapshotNow); got.HeavyReservedBytes() != 0 || got.HostBlocked() {
		t.Fatalf("nil/old-node sample did not fail open: %+v", got)
	}
}

func TestExternalFromSampleHostFreezeRecoveryAndStale(t *testing.T) {
	cfg := assistantwire.ExternalSignalConfig{Enabled: true, HostMemoryMinAvailableBytes: 3 * GiB}
	sample := func(available int64, at time.Time) *proto.ExternalSignalSample {
		return &proto.ExternalSignalSample{HostPresent: true, HostAvailableBytes: available,
			HostSampleUnix: at.Unix()}
	}

	got := ExternalFromSample(sample(2*GiB, snapshotNow), cfg, snapshotNow)
	if !got.HostBlocked() || got.HostAvailableBytes() != 2*GiB || got.HostThresholdBytes() != 3*GiB {
		t.Fatalf("low host = %+v, want blocked", got)
	}
	if got = ExternalFromSample(sample(4*GiB, snapshotNow), cfg, snapshotNow); got.HostBlocked() {
		t.Fatalf("recovered host blocked: %+v", got)
	}
	if got = ExternalFromSample(sample(3*GiB, snapshotNow), cfg, snapshotNow); got.HostBlocked() {
		t.Fatalf("threshold equality blocked: %+v", got)
	}
	if got = ExternalFromSample(sample(GiB, snapshotNow.Add(-31*time.Second)), cfg, snapshotNow); got.HostBlocked() {
		t.Fatalf("stale host blocked: %+v", got)
	}
	cfg.HostMemoryMaxAgeSeconds = 60
	if got = ExternalFromSample(sample(GiB, snapshotNow.Add(-31*time.Second)), cfg, snapshotNow); !got.HostBlocked() {
		t.Fatalf("fresh within configured age did not freeze: %+v", got)
	}
	cfg.HostMemoryMinAvailableBytes = 0
	if got = ExternalFromSample(sample(GiB, snapshotNow), cfg, snapshotNow); got.HostBlocked() {
		t.Fatalf("zero threshold blocked: %+v", got)
	}
	if got = ExternalFromSample(&proto.ExternalSignalSample{HostSampleUnix: snapshotNow.Unix()}, cfg, snapshotNow); got.HostBlocked() {
		t.Fatalf("absent host presence blocked: %+v", got)
	}
}

func TestMemorySlotsDoesNotUnderflow(t *testing.T) {
	if got := MemorySlots(8*GiB, 16*GiB, math.MaxInt64, MemoryStandardBytes); got != 0 {
		t.Fatalf("available below floor + MaxInt64 reserved = %d, want 0", got)
	}
	if got := MemorySlots(-1, 2*GiB, math.MaxInt64, MemoryStandardBytes); got != 0 {
		t.Fatalf("negative available = %d, want 0", got)
	}
	if got := MemorySlots(18*GiB, 2*GiB, math.MaxInt64, MemoryStandardBytes); got != 0 {
		t.Fatalf("MaxInt64 reserved = %d, want 0", got)
	}
	if got := MemorySlots(20*GiB, 2*GiB, 8*GiB, MemoryStandardBytes); got != 4 {
		t.Fatalf("ordinary reserve = %d, want 4", got)
	}
}

func TestReservedMemoryClaimOverflowSaturates(t *testing.T) {
	claims := int(^uint(0) >> 1)
	if got := ReservedMemory(0, claims, GiB); got != math.MaxInt64 {
		t.Fatalf("overflowing claims = %d, want MaxInt64", got)
	}
}

func TestEvaluateAndPolicyUseExternalReading(t *testing.T) {
	in := baseInput(WorkloadStandard)
	in.available, in.totalMemory = 20*GiB, 20*GiB
	in.memoryFloor = 2 * GiB
	heavy := ExternalReading{heavyReserved: 8 * GiB}
	got := Evaluate(in.WithExternalReading(heavy))
	want := MemorySlots(20*GiB, 2*GiB, 8*GiB, MemoryStandardBytes)
	if got.Total() != want || got.ExternalReservedBytes() != 8*GiB {
		t.Fatalf("heavy slots = %+v, want %d", got, want)
	}

	low := ExternalReading{hostBlocked: true, hostAvailable: 2 * GiB, hostThreshold: 3 * GiB}
	if got = Evaluate(in.WithExternalReading(low)); got.Total() != 0 || !got.HostBlocked() || got.LimitedBy() != "host" {
		t.Fatalf("host freeze = %+v", got)
	}
	policy := NewMemoryPolicy(2*GiB, WorkloadStandard, nil, 0, 0, low)
	if v := policy.reserveViolation(20 * GiB); v == nil || v.Key() != HostMemoryKey {
		t.Fatalf("host violation = %v", v)
	}
	if !policy.ExternalReading().HostBlocked() {
		t.Fatal("memory policy did not retain the single external reading")
	}
	reused := ExternalReadingFromSnapshot(nil, assistantwire.ExternalSignalConfig{}, snapshotNow, low)
	if !reused.HostBlocked() {
		t.Fatal("resolved reading override was not reused")
	}
}

func TestNodeSnapshotToAdmissionConcurrent(t *testing.T) {
	sample := &proto.MetricSample{T: snapshotNow.Unix(), MemTotal: 20 * GiB, MemUsed: 18 * GiB,
		External: &proto.ExternalSignalSample{HeavyPresent: true, HeavyReservedBytes: 4 * GiB,
			HeavySampleUnix: snapshotNow.Unix(), HostPresent: true, HostAvailableBytes: 2 * GiB,
			HostSampleUnix: snapshotNow.Unix()}}
	facts, reason := AssembleResourceFacts("linux", 8, sample, nil, nil, "")
	if reason != "" {
		t.Fatalf("assemble facts: %s", reason)
	}
	cfg := assistantwire.ExternalSignalConfig{Enabled: true, HostMemoryMinAvailableBytes: 3 * GiB}
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				reading := ExternalFromSample(facts.External(), cfg, snapshotNow)
				policy := NewMemoryPolicy(2*GiB, WorkloadStandard, nil, 0, 0, reading)
				if v := policy.reserveViolation(facts.Available()); v == nil || v.Key() != HostMemoryKey {
					t.Errorf("concurrent host admission = %v", v)
					return
				}
				in := SlotInput(facts, WorkloadStandard, 2*GiB, 0, 80, nil).WithExternalReading(reading)
				if got := Evaluate(in); got.Total() != 0 || !got.HostBlocked() {
					t.Errorf("concurrent dynamic admission = %+v", got)
					return
				}
			}
		}()
	}
	wg.Wait()
}

// TestExternalFromFactsClockSkewSafe verifies [P2-2]: under +/-10m cross-machine wall-clock skew,
// heavy/host external signals are judged by same-domain node age + manager receive age rather than
// comparing node wall-clock directly against manager time.Now().
func TestExternalFromFactsClockSkewSafe(t *testing.T) {
	cfg := assistantwire.ExternalSignalConfig{
		Enabled:                     true,
		HostMemoryMinAvailableBytes: 3 * GiB,
	}
	for _, tc := range []struct {
		name string
		skew time.Duration
	}{
		{"node-10m-fast", 10 * time.Minute},
		{"node-10m-slow", -10 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mgrRecv := snapshotNow
			nodeNow := mgrRecv.Add(tc.skew)
			sample := &proto.MetricSample{
				T:          nodeNow.Unix(),
				ReceivedAt: mgrRecv,
				MemTotal:   20 * GiB,
				MemUsed:    10 * GiB,
				External: &proto.ExternalSignalSample{
					HeavyPresent:       true,
					HeavyReservedBytes: 5 * GiB,
					HeavySampleUnix:    nodeNow.Add(-5 * time.Second).Unix(),
					HostPresent:        true,
					HostAvailableBytes: 2 * GiB,
					HostSampleUnix:     nodeNow.Add(-5 * time.Second).Unix(),
				},
			}
			facts, reason := AssembleResourceFacts("linux", 8, sample, nil, nil, "")
			if reason != "" {
				t.Fatalf("AssembleResourceFacts: %s", reason)
			}
			// SampleT uses Manager ObservedAt() Unix seconds, not skewed node T.
			if facts.SampleT() != mgrRecv.Unix() {
				t.Fatalf("facts.SampleT() = %d, want manager receivedAt %d", facts.SampleT(), mgrRecv.Unix())
			}
			// 2s after receipt: total age = 5s node + 2s recv = 7s <= 30s -> fresh!
			got := ExternalFromFacts(facts, cfg, mgrRecv.Add(2*time.Second))
			if got.HeavyReservedBytes() != 5*GiB || !got.HostBlocked() {
				t.Fatalf("skewed fresh external signal rejected: %+v", got)
			}
			// 26s after receipt: total age = 5s + 26s = 31s > 30s -> host stale, heavy still fresh (<=180s).
			gotStaleHost := ExternalFromFacts(facts, cfg, mgrRecv.Add(26*time.Second))
			if gotStaleHost.HostBlocked() || gotStaleHost.HeavyReservedBytes() != 5*GiB {
				t.Fatalf("expected stale host / fresh heavy at 31s, got %+v", gotStaleHost)
			}
			// Node-domain future signal (>60s ahead of sample.T) is rejected.
			sample.External.HostSampleUnix = nodeNow.Add(2 * time.Minute).Unix()
			factsFuture, _ := AssembleResourceFacts("linux", 8, sample, nil, nil, "")
			if gotFut := ExternalFromFacts(factsFuture, cfg, mgrRecv.Add(time.Second)); gotFut.HostBlocked() {
				t.Fatalf("future node-domain host signal accepted: %+v", gotFut)
			}
		})
	}
}
