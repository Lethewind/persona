package usageledger

import (
	"sort"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Live-rate window timing (#36157): five-second buckets, a 30-minute bounded
// ring and a 60-second trailing RPM span.
const (
	liveBucketSeconds = int64(proto.LiveRateBucketSeconds)
	liveRetention     = time.Duration(proto.LiveRateRetentionSeconds) * time.Second
	liveFresh         = time.Duration(proto.LiveRateStateFreshSeconds) * time.Second
	liveRPMSpan       = int64(proto.LiveRateRPMSpanSeconds)
)

// liveUnknownLauncher is the wire name for a launcher the record does not name,
// matching the machines usage filter's "-" convention.
const liveUnknownLauncher = "-"

// liveScopeKey is a bucket's model+launcher joint dimension.
type liveScopeKey struct {
	model    string
	launcher string
}

// liveBucket is one aligned five-second bucket. Its counters are the bucket's
// whole current values; a frame therefore replaces the hub's copy by Start.
type liveBucket struct {
	start    int64
	out      int64
	req      int
	sessions map[string]struct{}
	scopes   map[liveScopeKey]proto.LiveRateScope
}

// LiveRate is the bounded in-memory five-second sliding window. It is fed from
// the Meter's already deduplicated AddTo stream, so a fork copy or a More chunk
// is counted exactly as the minute ledger counts it. The ring is a pure memory
// state machine: no files, no tables, no scans of its own.
type LiveRate struct {
	mu sync.Mutex
	// now is the clock; tests replace it to pin alignment and expiry.
	now func() time.Time

	buckets map[int64]*liveBucket
	// dirty names buckets whose value changed since the last Drain.
	dirty map[int64]struct{}
	// sentFull says the first full ring has been sent.
	sentFull bool
	// lastActiveStart is the newest bucket start that received a record.
	lastActiveStart int64
}

// NewLiveRate returns an empty ring using the wall clock.
func NewLiveRate() *LiveRate {
	return &LiveRate{now: time.Now, buckets: map[int64]*liveBucket{}, dirty: map[int64]struct{}{}}
}

// newLiveRateAt returns a ring with an injected clock (tests).
func newLiveRateAt(now func() time.Time) *LiveRate {
	l := NewLiveRate()
	l.now = now
	return l
}

// alignStart floors Unix seconds to a five-second boundary.
func alignStart(sec int64) int64 { return sec - sec%liveBucketSeconds }

func (l *LiveRate) bucket(start int64) *liveBucket {
	b := l.buckets[start]
	if b == nil {
		b = &liveBucket{start: start, sessions: map[string]struct{}{}, scopes: map[liveScopeKey]proto.LiveRateScope{}}
		l.buckets[start] = b
	}
	return b
}

// Observe adds one deduplicated stream event. whenNanos is the record's
// Unix-nanosecond time; model is the Meter's normalized name ("unknown" when
// absent); launcher is "" when unknown; request is true for a counted request
// (the non-More, non-fork record). out is this event's output-token delta.
func (l *LiveRate) Observe(whenNanos int64, model, launcher, session string, out int64, request bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	nowSec := l.now().Unix()
	start := alignStart(whenNanos / int64(time.Second))
	if start < alignStart(nowSec-proto.LiveRateRetentionSeconds) {
		return // older than the retained ring: never stored
	}
	if launcher == "" {
		launcher = liveUnknownLauncher
	}
	if model == "" {
		model = "unknown"
	}
	b := l.bucket(start)
	b.out += out
	if request {
		b.req++
	}
	if session != "" {
		b.sessions[session] = struct{}{}
	}
	key := liveScopeKey{model: model, launcher: launcher}
	s := b.scopes[key]
	s.Model, s.Launcher = model, launcher
	s.Out += out
	if request {
		s.Req++
	}
	b.scopes[key] = s
	l.dirty[start] = struct{}{}
	if start > l.lastActiveStart {
		l.lastActiveStart = start
	}
}

// pruneLocked drops buckets older than the retention horizon and their dirty marks.
func (l *LiveRate) pruneLocked(nowSec int64) {
	cutoff := alignStart(nowSec - proto.LiveRateRetentionSeconds)
	for start := range l.buckets {
		if start < cutoff {
			delete(l.buckets, start)
			delete(l.dirty, start)
		}
	}
}

// protoBucket renders one bucket as its wire shape, copying the joint scopes in
// a stable order so frames and golden output are deterministic.
func protoBucket(b *liveBucket) proto.LiveRateBucket {
	out := proto.LiveRateBucket{Start: b.start, Out: b.out, Req: b.req, Sessions: len(b.sessions)}
	if len(b.scopes) > 0 {
		out.Scopes = make([]proto.LiveRateScope, 0, len(b.scopes))
		for _, s := range b.scopes {
			out.Scopes = append(out.Scopes, s)
		}
		sort.Slice(out.Scopes, func(i, j int) bool {
			if out.Scopes[i].Model != out.Scopes[j].Model {
				return out.Scopes[i].Model < out.Scopes[j].Model
			}
			return out.Scopes[i].Launcher < out.Scopes[j].Launcher
		})
	}
	return out
}

// Drain returns the frame to emit now. The first non-empty drain is a full ring
// (a reconnect/resync); later drains carry only changed buckets. It returns nil
// when nothing changed, so an idle node stays silent.
func (l *LiveRate) Drain(now time.Time) *proto.LiveRateFrame {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pruneLocked(now.Unix())
	if !l.sentFull {
		if len(l.buckets) == 0 {
			return nil
		}
		starts := make([]int64, 0, len(l.buckets))
		for s := range l.buckets {
			starts = append(starts, s)
		}
		sort.Slice(starts, func(i, j int) bool { return starts[i] < starts[j] })
		buckets := make([]proto.LiveRateBucket, 0, len(starts))
		for _, s := range starts {
			buckets = append(buckets, protoBucket(l.buckets[s]))
		}
		l.dirty = map[int64]struct{}{}
		l.sentFull = true
		return &proto.LiveRateFrame{At: now.Unix(), Full: true, Buckets: buckets}
	}
	if len(l.dirty) == 0 {
		return nil
	}
	starts := make([]int64, 0, len(l.dirty))
	for s := range l.dirty {
		if _, ok := l.buckets[s]; ok {
			starts = append(starts, s)
		}
	}
	sort.Slice(starts, func(i, j int) bool { return starts[i] < starts[j] })
	buckets := make([]proto.LiveRateBucket, 0, len(starts))
	for _, s := range starts {
		buckets = append(buckets, protoBucket(l.buckets[s]))
	}
	l.dirty = map[int64]struct{}{}
	return &proto.LiveRateFrame{At: now.Unix(), Buckets: buckets}
}

// LiveWindow normalizes a requested window seconds value into the allowed grid.
// A non-positive value becomes the default; an out-of-range or off-grid value is
// reported as invalid so the HTTP layer can answer 400.
func LiveWindow(seconds int) (int, bool) {
	if seconds == 0 {
		return proto.LiveRateWindowDefaultSeconds, true
	}
	if seconds < proto.LiveRateWindowMinSeconds || seconds > proto.LiveRateWindowMaxSeconds {
		return 0, false
	}
	if seconds%proto.LiveRateBucketSeconds != 0 {
		return 0, false
	}
	return seconds, true
}

// grid is one aligned query grid: N complete buckets ending at curStart (the
// start of the bucket containing now, excluded from the complete series).
type grid struct {
	n              int
	startedAt      int64
	endedAt        int64
	latestStart    int64
	rpmBucketCount int
}

func buildGrid(nowSec, windowSeconds int64) grid {
	cur := alignStart(nowSec)
	n := int(windowSeconds / liveBucketSeconds)
	latest := cur - liveBucketSeconds // last complete bucket
	started := latest - int64(n-1)*liveBucketSeconds
	rpmBuckets := int(liveRPMSpan / liveBucketSeconds)
	if rpmBuckets > n {
		rpmBuckets = n
	}
	return grid{n: n, startedAt: started, endedAt: cur, latestStart: latest, rpmBucketCount: rpmBuckets}
}

// Snapshot computes the node's clean single-machine report for a window. The
// returned report carries the fleet-shaped scalar/series/breakdown fields but no
// Machines list (the hub fills the fleet breakdown).
func (l *LiveRate) Snapshot(now time.Time, windowSeconds int) proto.LiveRateReport {
	l.mu.Lock()
	defer l.mu.Unlock()
	window, _ := LiveWindow(windowSeconds)
	nowSec := now.Unix()
	g := buildGrid(nowSec, int64(window))
	byStart := make(map[int64]*liveBucket, len(l.buckets))
	for s, b := range l.buckets {
		byStart[s] = b
	}

	points := make([]float64, g.n)
	rpmPoints := make([]float64, g.n)
	sessions := make([]int, g.n)
	var windowOut int64
	var windowReq int
	var recentReq int
	var latestOut int64
	var latestSessions int
	for i := 0; i < g.n; i++ {
		start := g.startedAt + int64(i)*liveBucketSeconds
		b := byStart[start]
		if b == nil {
			continue
		}
		points[i] = float64(b.out) / float64(liveBucketSeconds)
		rpmPoints[i] = float64(b.req) / float64(liveBucketSeconds) * 60
		sessions[i] = len(b.sessions)
		windowOut += b.out
		windowReq += b.req
		if start >= g.latestStart-int64(g.rpmBucketCount-1)*liveBucketSeconds {
			recentReq += b.req
		}
		if start == g.latestStart {
			latestOut = b.out
			latestSessions = len(b.sessions)
		}
	}

	state := proto.LiveRateStateIdle
	if nowSec-l.lastActiveStart <= proto.LiveRateStateFreshSeconds {
		state = proto.LiveRateStateLive
	}

	rep := proto.LiveRateReport{
		WindowSeconds:   window,
		BucketSeconds:   proto.LiveRateBucketSeconds,
		SeriesStartedAt: g.startedAt,
		SeriesEndedAt:   g.endedAt,
		GeneratedAt:     nowSec,
		State:           state,
		Basis:           proto.LiveRateBasisOutput,
		LatestTPS:       float64(latestOut) / float64(liveBucketSeconds),
		AvgTPS:          float64(windowOut) / float64(window),
		TPM:             float64(windowOut) * 60 / float64(window),
		LatestRPM:       float64(recentReq), // the trailing 60s span is exactly one minute
		AvgRPM:          float64(windowReq) * 60 / float64(window),
		ActiveSessions:  latestSessions,
		Points:          points,
		RPMPoints:       rpmPoints,
		Sessions:        sessions,
		Models:          l.breakdownLocked(byStart, g, window, true),
		Launchers:       l.breakdownLocked(byStart, g, window, false),
	}
	return rep
}

// breakdownLocked sums a model or launcher marginal over the grid from the joint
// scopes and returns deterministic rows.
func (l *LiveRate) breakdownLocked(byStart map[int64]*liveBucket, g grid, window int, models bool) []proto.LiveRateBreakdown {
	type acc struct {
		out int64
		req int
	}
	rows := map[string]*acc{}
	for i := 0; i < g.n; i++ {
		start := g.startedAt + int64(i)*liveBucketSeconds
		b := byStart[start]
		if b == nil {
			continue
		}
		for _, s := range b.scopes {
			name := s.Launcher
			if models {
				name = s.Model
			}
			a := rows[name]
			if a == nil {
				a = &acc{}
				rows[name] = a
			}
			a.out += s.Out
			a.req += s.Req
		}
	}
	out := make([]proto.LiveRateBreakdown, 0, len(rows))
	for name, a := range rows {
		out = append(out, proto.LiveRateBreakdown{Name: name, Output: a.out, Requests: a.req,
			TPS: float64(a.out) / float64(window), RPM: float64(a.req) * 60 / float64(window)})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Output != out[j].Output {
			return out[i].Output > out[j].Output
		}
		return out[i].Name < out[j].Name
	})
	return out
}
