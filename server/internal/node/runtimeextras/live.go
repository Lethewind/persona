package runtimeextras

// liveObservation is one accepted, deduplicated runtime usage report's input to
// the node's five-second live-rate window. It carries only the dimensions the
// LiveRate ring buckets; the request count is always one because Record admitted
// a single report. It stays internal: DrainLive hands the fields to the meter
// through a primitive callback.
type liveObservation struct {
	atNanos  int64
	session  string
	model    string
	launcher string
	output   int64
}

// appendLiveLocked stores one observation, dropping the oldest when the buffer
// is full so a drain that has stopped cannot grow memory without bound. The
// caller holds u.mu.
func (u *UsageReports) appendLiveLocked(o liveObservation) {
	if len(u.live) >= runtimeLiveMax {
		copy(u.live, u.live[1:])
		u.live = u.live[:runtimeLiveMax-1]
	}
	u.live = append(u.live, o)
}

// DrainLive atomically takes the buffered observations since the last drain
// and delivers them to emit. The buffer is swapped under the reports lock and
// emit runs only after it is released, so the meter's live-rate lock is never
// taken while this package's lock is held.
func (u *UsageReports) DrainLive(emit func(atNanos int64, model, launcher, session string, output int64)) {
	u.mu.Lock()
	live := u.live
	u.live = nil
	u.mu.Unlock()
	for _, o := range live {
		emit(o.atNanos, o.model, o.launcher, o.session, o.output)
	}
}
