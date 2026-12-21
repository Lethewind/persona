package loadadmit

import (
	"math"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// DefaultHeavyJobsMaxAge bounds how long the Hub may reuse a node-reported heavy-task summary.
	DefaultHeavyJobsMaxAge = 180 * time.Second
	// DefaultHostMemoryMaxAge bounds host/parent memory freshness; stale samples never freeze admission.
	DefaultHostMemoryMaxAge = 30 * time.Second

	externalSignalFutureSkew = 60 * time.Second
	externalSignalMaxAge     = 24 * time.Hour
)

// ExternalReading is the Hub-side policy applied to one node-reported snapshot. It contains no file I/O and no shared
// state: one admission decision builds it from the already-read MetricSample and passes it to every resource line.
type ExternalReading struct {
	heavyReserved int64
	hostBlocked   bool
	hostAvailable int64
	hostThreshold int64
}

// HeavyReservedBytes is the un-realized heavy-task ramp-up memory to add to the ordinary reservation.
func (r ExternalReading) HeavyReservedBytes() int64 { return max(r.heavyReserved, 0) }

// HostBlocked reports whether a fresh host sample is below the configured threshold.
func (r ExternalReading) HostBlocked() bool { return r.hostBlocked }

// HostAvailableBytes is the host available-memory value used for the refusal message.
func (r ExternalReading) HostAvailableBytes() int64 { return r.hostAvailable }

// HostThresholdBytes is the configured host freeze threshold.
func (r ExternalReading) HostThresholdBytes() int64 { return r.hostThreshold }

// ExternalFromSample applies the Hub's per-machine freshness and threshold policy to a node summary. Nil and older
// node samples, absent signals, invalid timestamps and stale documents all return a non-blocking zero reading.
func ExternalFromSample(sample *proto.ExternalSignalSample, cfg assistantwire.ExternalSignalConfig, now time.Time) ExternalReading {
	return externalFromSampleWithClock(sample, 0, time.Time{}, cfg, now)
}

// ExternalFromFacts evaluates external signal freshness using the same-domain node age
// (nodeSampleT - signalUnix) plus the manager's local receive age (now - receivedAt),
// avoiding false rejection under cross-machine wall-clock skew.
func ExternalFromFacts(facts ResourceFacts, cfg assistantwire.ExternalSignalConfig, now time.Time) ExternalReading {
	return externalFromSampleWithClock(facts.external, facts.nodeSampleT, facts.receivedAt, cfg, now)
}

func externalFromSampleWithClock(sample *proto.ExternalSignalSample, nodeSampleT int64, receivedAt time.Time,
	cfg assistantwire.ExternalSignalConfig, now time.Time) ExternalReading {
	if now.IsZero() {
		now = time.Now()
	}
	r := ExternalReading{hostThreshold: max(cfg.HostMemoryMinAvailableBytes, 0)}
	if !cfg.Enabled || sample == nil {
		return r
	}
	if sample.HeavyPresent && externalSampleFreshWithClock(sample.HeavySampleUnix, nodeSampleT, receivedAt, now,
		externalDuration(cfg.HeavyJobsMaxAgeSeconds, DefaultHeavyJobsMaxAge)) {
		r.heavyReserved = max(sample.HeavyReservedBytes, 0)
	}
	if !sample.HostPresent || sample.HostAvailableBytes < 0 {
		return r
	}
	r.hostAvailable = sample.HostAvailableBytes
	if r.hostThreshold <= 0 || !externalSampleFreshWithClock(sample.HostSampleUnix, nodeSampleT, receivedAt, now,
		externalDuration(cfg.HostMemoryMaxAgeSeconds, DefaultHostMemoryMaxAge)) {
		return r
	}
	r.hostBlocked = sample.HostAvailableBytes < r.hostThreshold
	return r
}

// ExternalReadingFromSnapshot uses the caller's already-resolved reading when supplied; otherwise it derives one
// from the same metric facts. The admission decision passes the first value to both hard and dynamic lines.
func ExternalReadingFromSnapshot(sample *proto.ExternalSignalSample, cfg assistantwire.ExternalSignalConfig,
	now time.Time, resolved ...ExternalReading) ExternalReading {
	if len(resolved) > 0 {
		return resolved[0]
	}
	return ExternalFromSample(sample, cfg, now)
}

// ExternalReadingFromFacts uses the caller's already-resolved reading when supplied; otherwise it derives one
// from facts using clock-skew-safe freshness.
func ExternalReadingFromFacts(facts ResourceFacts, cfg assistantwire.ExternalSignalConfig,
	now time.Time, resolved ...ExternalReading) ExternalReading {
	if len(resolved) > 0 {
		return resolved[0]
	}
	return ExternalFromFacts(facts, cfg, now)
}

func externalSampleFreshWithClock(unix, nodeSampleT int64, receivedAt, now time.Time, maxAge time.Duration) bool {
	if unix <= 0 {
		return false
	}
	if nodeSampleT <= 0 || receivedAt.IsZero() {
		return externalSampleFresh(unix, now, maxAge)
	}
	nodeDelta := time.Duration(nodeSampleT-unix) * time.Second
	if nodeDelta < -externalSignalFutureSkew {
		return false
	}
	nodeAge := max(nodeDelta, 0)
	recvAge := max(now.Sub(receivedAt), 0)
	return nodeAge+recvAge <= maxAge
}

func externalSampleFresh(unix int64, now time.Time, maxAge time.Duration) bool {
	if unix <= 0 {
		return false
	}
	sampled := time.Unix(unix, 0)
	if sampled.After(now.Add(externalSignalFutureSkew)) {
		return false
	}
	return now.Sub(sampled) <= maxAge
}

func externalDuration(seconds int, fallback time.Duration) time.Duration {
	if seconds <= 0 {
		return fallback
	}
	if seconds > int(externalSignalMaxAge/time.Second) {
		seconds = int(externalSignalMaxAge / time.Second)
	}
	return time.Duration(seconds) * time.Second
}

func saturatingAdd(a, b int64) int64 {
	if b <= 0 {
		return max(a, 0)
	}
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}
