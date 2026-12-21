package runtimeextras

import (
	"container/list"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	runtimeUsageRetention  = 30 * time.Minute
	runtimeUsageMaxIDs     = 65536
	runtimeUsageMaxPending = 4096
	// runtimeLiveMax bounds accepted-but-not-yet-drained live observations.
	// The node meter drains on its five-second tick, so this only absorbs a
	// burst when the drainer has not run; the oldest events are dropped first.
	runtimeLiveMax = 4096
)

// UsageReports holds a per-request delta, without a replayable local transcript.
// Pending buckets share the file meter's clock and request IDs are scoped to a
// runtime connection.
type UsageReports struct {
	mu      sync.Mutex
	seen    map[runtimeUsageRequest]struct{}
	order   list.List
	pending map[usageKey]proto.UsageReportBucket
	// live buffers one lightweight LiveRate observation per accepted report.
	// It is appended only after the request-id duplicate check passes, so a
	// retried request reaches the five-second window at most once.
	live []liveObservation
}
type runtimeUsageRequest struct {
	serial           int
	session, request string
}
type runtimeUsageSeen struct {
	key runtimeUsageRequest
	at  time.Time
}

type usageKey struct {
	minute                      int64
	model, launcher, agent, dir string
}

// Record admits one validated request. Count its session only after the
// runtime connection's request ID has passed the duplicate check. at is the
// report's own event timestamp (p.TS), used to place its live observation in
// the same five-second bucket a file-metered record would use; now is the
// receipt clock that bounds request-ID retention.
func (u *UsageReports) Record(serial int, session, request string, now, at time.Time, p proto.UsageBucket) {
	u.mu.Lock()
	defer u.mu.Unlock()
	bucketKey := usageKey{p.Minute, p.Model, p.Launcher, p.Agent, p.Dir}
	if _, exists := u.pending[bucketKey]; !exists && len(u.pending) >= runtimeUsageMaxPending {
		return
	}
	if request != "" {
		cutoff := now.Add(-runtimeUsageRetention)
		for first := u.order.Front(); first != nil && !first.Value.(runtimeUsageSeen).at.After(cutoff); first = u.order.Front() {
			delete(u.seen, u.order.Remove(first).(runtimeUsageSeen).key)
		}
		key := runtimeUsageRequest{serial, session, request}
		if _, ok := u.seen[key]; ok {
			return
		}
		if len(u.seen) == runtimeUsageMaxIDs {
			delete(u.seen, u.order.Remove(u.order.Front()).(runtimeUsageSeen).key)
		}
		if u.seen == nil {
			u.seen = map[runtimeUsageRequest]struct{}{}
		}
		u.seen[key] = struct{}{}
		u.order.PushBack(runtimeUsageSeen{key, now})
	}
	if u.pending == nil {
		u.pending = map[usageKey]proto.UsageReportBucket{}
	}
	b := u.pending[bucketKey]
	b.Minute, b.Model, b.Launcher, b.Agent, b.Dir = bucketKey.minute, bucketKey.model, bucketKey.launcher, bucketKey.agent, bucketKey.dir
	b.Add(session, true, proto.UsageCounts{Input: p.Input, Output: p.Output, CacheRead: p.CacheRead, CacheWrite: p.CacheWrite, Requests: p.Requests})
	u.pending[bucketKey] = b
	u.appendLiveLocked(liveObservation{
		atNanos:  at.UnixNano(),
		session:  session,
		model:    p.Model,
		launcher: p.Launcher,
		output:   p.Output,
	})
}

// Flush checks negotiation at send time. A rejected send keeps all the
// pending counts, including session partitions, for the next connection.
func (u *UsageReports) Flush(sessions bool, notify func([]proto.UsageReportBucket) error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.pending) == 0 {
		return
	}
	buckets := slices.Collect(maps.Values(u.pending))
	if !sessions {
		for i := range buckets {
			buckets[i].Sessions = nil
		}
	}
	if notify(buckets) == nil {
		clear(u.pending)
	}
}
