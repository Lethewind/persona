package devices

import (
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Live-rate fleet aggregation (#36157): each node pushes compact five-second
// bucket frames over the existing link; the manager keeps the latest ring per
// machine in memory and serves GET /api/v1/machines/live-rate. No tables and no
// background goroutine: buckets age out lazily on ingest and query.

// liveRateMachine is one machine's retained bucket ring and last frame time.
type liveRateMachine struct {
	buckets   map[int64]proto.LiveRateBucket
	lastSeen  time.Time
	supported bool
}

type liveRateBook struct {
	mu       sync.Mutex
	machines map[string]*liveRateMachine
}

func newLiveRateBook() liveRateBook {
	return liveRateBook{machines: map[string]*liveRateMachine{}}
}

// apply upserts a node frame. A full frame replaces the machine's ring; a delta
// replaces the buckets it names (each carries the bucket's whole value).
func (b *liveRateBook) apply(machine string, frame proto.LiveRateFrame, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.machines == nil {
		b.machines = map[string]*liveRateMachine{}
	}
	m := b.machines[machine]
	if m == nil {
		m = &liveRateMachine{buckets: map[int64]proto.LiveRateBucket{}}
		b.machines[machine] = m
	}
	m.supported = true
	m.lastSeen = now
	if frame.Full {
		m.buckets = make(map[int64]proto.LiveRateBucket, len(frame.Buckets))
	}
	for _, bucket := range frame.Buckets {
		m.buckets[bucket.Start] = bucket
	}
	cutoff := alignLiveStart(now.Unix() - proto.LiveRateRetentionSeconds)
	for start := range m.buckets {
		if start < cutoff {
			delete(m.buckets, start)
		}
	}
}

func (b *liveRateBook) forget(machine string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.machines, machine)
}

// snapshot copies every machine's buckets under the lock so aggregation runs
// without holding the book lock.
func (b *liveRateBook) snapshot() map[string]liveRateMachine {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make(map[string]liveRateMachine, len(b.machines))
	for id, m := range b.machines {
		buckets := make(map[int64]proto.LiveRateBucket, len(m.buckets))
		for k, v := range m.buckets {
			buckets[k] = v
		}
		out[id] = liveRateMachine{buckets: buckets, lastSeen: m.lastSeen, supported: m.supported}
	}
	return out
}

// liveRateFilter selects one machine and optional model/launcher dimensions.
type liveRateFilter struct {
	machine  string
	model    string
	launcher string
}

// liveMachineView is the connection/config facts the report needs per machine.
type liveMachineView struct {
	ID     string
	Name   string
	Online bool
}

type liveGrid struct {
	n              int
	startedAt      int64
	endedAt        int64
	latestStart    int64
	rpmBucketCount int
}

func alignLiveStart(sec int64) int64 {
	step := int64(proto.LiveRateBucketSeconds)
	return sec - sec%step
}

func liveGridFor(nowSec, windowSeconds int64) liveGrid {
	cur := alignLiveStart(nowSec)
	step := int64(proto.LiveRateBucketSeconds)
	n := int(windowSeconds / step)
	latest := cur - step // last complete bucket
	started := latest - int64(n-1)*step
	rpmBuckets := int(proto.LiveRateRPMSpanSeconds / proto.LiveRateBucketSeconds)
	if rpmBuckets > n {
		rpmBuckets = n
	}
	return liveGrid{n: n, startedAt: started, endedAt: cur, latestStart: latest, rpmBucketCount: rpmBuckets}
}

func validLiveWindow(seconds int) bool {
	return seconds >= proto.LiveRateWindowMinSeconds && seconds <= proto.LiveRateWindowMaxSeconds &&
		seconds%proto.LiveRateBucketSeconds == 0
}

// parseLiveWindow accepts "180s", "3m", "600s", "10m", "1800s", "30m" and any
// bare integer second count. Empty means the default 180s.
func parseLiveWindow(raw string) (int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return proto.LiveRateWindowDefaultSeconds, nil
	}
	var seconds int
	var err error
	switch {
	case strings.HasSuffix(raw, "s"):
		seconds, err = strconv.Atoi(strings.TrimSuffix(raw, "s"))
	case strings.HasSuffix(raw, "m"):
		var minutes int
		minutes, err = strconv.Atoi(strings.TrimSuffix(raw, "m"))
		seconds = minutes * 60
	default:
		seconds, err = strconv.Atoi(raw)
	}
	if err != nil || !validLiveWindow(seconds) {
		return 0, errors.New("window is 180s..1800s in 5s steps (e.g. 180s, 3m, 600s, 10m, 1800s, 30m)")
	}
	return seconds, nil
}

// scopeMatches reports whether a joint scope belongs to the dimension filter.
func scopeMatches(s proto.LiveRateScope, f liveRateFilter) bool {
	if f.model != "" && s.Model != f.model {
		return false
	}
	if f.launcher != "" && s.Launcher != f.launcher {
		return false
	}
	return true
}

// contribution returns a bucket's output/requests under the filter. With no
// dimension filter it uses the bucket totals; otherwise it sums matching scopes.
func contribution(b proto.LiveRateBucket, f liveRateFilter) (out int64, req int) {
	if f.model == "" && f.launcher == "" {
		return b.Out, b.Req
	}
	for _, s := range b.Scopes {
		if scopeMatches(s, f) {
			out += s.Out
			req += s.Req
		}
	}
	return out, req
}

// liveSeries computes the aligned series and scalar totals for one machine's
// buckets over the grid. The session set is a bucket-level presence count (the
// wire attributes sessions per bucket, not per model/launcher scope), so it is
// unaffected by a dimension filter; the machine filter still selects machines.
func liveSeries(buckets map[int64]proto.LiveRateBucket, g liveGrid, f liveRateFilter) (
	points []float64, rpmPoints []float64, sessions []int,
	windowOut int64, windowReq int, recentReq int, latestOut int64, latestSessions int) {
	points = make([]float64, g.n)
	rpmPoints = make([]float64, g.n)
	sessions = make([]int, g.n)
	step := int64(proto.LiveRateBucketSeconds)
	rpmStart := g.latestStart - int64(g.rpmBucketCount-1)*step
	for i := 0; i < g.n; i++ {
		start := g.startedAt + int64(i)*step
		b, ok := buckets[start]
		if !ok {
			continue
		}
		out, req := contribution(b, f)
		points[i] = float64(out) / float64(step)
		rpmPoints[i] = float64(req) / float64(step) * 60
		sessions[i] = b.Sessions
		windowOut += out
		windowReq += req
		if start >= rpmStart {
			recentReq += req
		}
		if start == g.latestStart {
			latestOut, latestSessions = out, b.Sessions
		}
	}
	return
}

// machineState reports live when the newest bucket with activity is within the
// freshness window of now.
func machineState(buckets map[int64]proto.LiveRateBucket, nowSec int64) proto.LiveRateState {
	latest := int64(-1)
	for start, b := range buckets {
		if (b.Out > 0 || b.Req > 0) && start > latest {
			latest = start
		}
	}
	if latest >= 0 && nowSec-latest <= proto.LiveRateStateFreshSeconds {
		return proto.LiveRateStateLive
	}
	return proto.LiveRateStateIdle
}

func breakdownRows(scopes []proto.LiveRateScope, window int, byModel bool) []proto.LiveRateBreakdown {
	type acc struct {
		out int64
		req int
	}
	rows := map[string]*acc{}
	for _, s := range scopes {
		name := s.Launcher
		if byModel {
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

// buildLiveRateReport aggregates the selected machines into the fleet report.
func buildLiveRateReport(views []liveMachineView, snap map[string]liveRateMachine, f liveRateFilter,
	window int, now time.Time) proto.LiveRateReport {
	nowSec := now.Unix()
	g := liveGridFor(nowSec, int64(window))
	step := int64(proto.LiveRateBucketSeconds)

	fleetPoints := make([]float64, g.n)
	fleetRPM := make([]float64, g.n)
	fleetSessions := make([]int, g.n)
	var fleetOut int64
	var fleetReq int
	var fleetRecentReq int
	var fleetLatestOut int64
	var fleetLatestSessions int
	var anyLive bool

	machines := make([]proto.LiveRateMachine, 0, len(views))
	// Scope accumulation for the model/launcher facets over the window.
	var windowScopes []proto.LiveRateScope

	for _, v := range views {
		sm := snap[v.ID]
		buckets := sm.buckets
		series, rpm, sess, out, req, recent, latestOut, latestSess := liveSeries(buckets, g, f)
		for i := range fleetPoints {
			fleetPoints[i] += series[i]
			fleetRPM[i] += rpm[i]
			fleetSessions[i] += sess[i]
		}
		fleetOut += out
		fleetReq += req
		fleetRecentReq += recent
		fleetLatestOut += latestOut
		fleetLatestSessions += latestSess
		state := proto.LiveRateStateIdle
		if sm.supported {
			state = machineState(buckets, nowSec)
		}
		if state == proto.LiveRateStateLive {
			anyLive = true
		}
		var lastSeenAt int64
		if !sm.lastSeen.IsZero() {
			lastSeenAt = sm.lastSeen.Unix()
		}
		machines = append(machines, proto.LiveRateMachine{
			MachineID:      wireids.MachineID(v.ID),
			Name:           v.Name,
			Online:         v.Online,
			Supported:      sm.supported,
			State:          state,
			LatestTPS:      float64(latestOut) / float64(step),
			AvgTPS:         float64(out) / float64(window),
			TPM:            float64(out) * 60 / float64(window),
			LatestRPM:      float64(recent),
			AvgRPM:         float64(req) * 60 / float64(window),
			ActiveSessions: latestSess,
			Output:         out,
			Requests:       req,
			LastSeenAt:     lastSeenAt,
		})
		// Facets use the same dimension filter so every number in the report
		// describes the selected slice.
		for start, b := range buckets {
			if start < g.startedAt || start > g.latestStart {
				continue
			}
			for _, s := range b.Scopes {
				if scopeMatches(s, f) {
					windowScopes = append(windowScopes, s)
				}
			}
		}
	}

	sort.Slice(machines, func(i, j int) bool { return machines[i].MachineID < machines[j].MachineID })

	state := proto.LiveRateStateIdle
	if anyLive {
		state = proto.LiveRateStateLive
	}
	report := proto.LiveRateReport{
		WindowSeconds:   window,
		BucketSeconds:   proto.LiveRateBucketSeconds,
		SeriesStartedAt: g.startedAt,
		SeriesEndedAt:   g.endedAt,
		GeneratedAt:     nowSec,
		State:           state,
		Basis:           proto.LiveRateBasisOutput,
		LatestTPS:       float64(fleetLatestOut) / float64(step),
		AvgTPS:          float64(fleetOut) / float64(window),
		TPM:             float64(fleetOut) * 60 / float64(window),
		LatestRPM:       float64(fleetRecentReq),
		AvgRPM:          float64(fleetReq) * 60 / float64(window),
		ActiveSessions:  fleetLatestSessions,
		Points:          fleetPoints,
		RPMPoints:       fleetRPM,
		Sessions:        fleetSessions,
		Machines:        machines,
		Models:          breakdownRows(windowScopes, window, true),
		Launchers:       breakdownRows(windowScopes, window, false),
	}
	return report
}

// onLiveRate ingests a node's live_rate notification.
func (d *Devices) onLiveRate(machine string, params json.RawMessage, now time.Time) {
	var frame proto.LiveRateFrame
	if json.Unmarshal(params, &frame) != nil {
		return
	}
	d.liveRate.apply(machine, frame, now)
}

// liveRateRoutes is GET /api/v1/machines/live-rate.
func (d *Devices) liveRateRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/machines/live-rate", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		window, err := parseLiveWindow(q.Get("window"))
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		f := liveRateFilter{model: q.Get("model"), launcher: q.Get("launcher")}
		if q.Has("machine") {
			// Resolve aliases and UID absorption to the physical owner: frames
			// are keyed by the owner's id (Devices.Notify resolves the same way).
			m := d.machineByID(q.Get("machine"))
			if m == nil {
				writeErr(w, http.StatusNotFound, errors.New("no such machine"))
				return
			}
			f.machine = m.cfg.ID
		}
		views := d.liveRateViews(f.machine)
		snap := d.liveRate.snapshot()
		report := buildLiveRateReport(views, snap, f, window, time.Now())
		writeJSON(w, report)
	})
}

// liveRateViews lists the canonical fleet machines in report order, optionally
// just one. machinesNow (not cfgMachines) drops UID-absorbed duplicate entries
// and includes derived physical machines, matching the other machine routes.
func (d *Devices) liveRateViews(only string) []liveMachineView {
	machines := d.machinesNow()
	views := make([]liveMachineView, 0, len(machines))
	for _, m := range machines {
		if only != "" && m.cfg.ID != only {
			continue
		}
		views = append(views, liveMachineView{ID: m.cfg.ID, Name: m.cfg.Name, Online: m.isOnline()})
	}
	return views
}
