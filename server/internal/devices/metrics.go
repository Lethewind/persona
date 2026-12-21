package devices

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"math"
	"net/http"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/usagemeter"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Machine monitoring (docs/server/machines.md) is the manager's: every node sends a sample every 10 s (sysmon); the manager
// keeps the latest in memory for the live values and every sample in Postgres for the charts: raw for the latest
// hour, then one row a minute, nothing older than a day. What each machine is (node.info's system) is kept too, for
// when it is offline, and goes into its devices.state. The token usage the nodes meter (node/usage.go) is summed up
// here as well, for the Dynamic Island and GET /api/v1/usage. The hub relays the routes (devicewire.MetricsRoutes).

const (
	metricsRawFor   = time.Hour
	metricsKeep     = 24*time.Hour + 10*time.Minute // a 24-hour chart starts full
	metricsTidyEach = time.Minute
	// metricsFresh: a latest sample older than this is not "now" any more (the node stopped sending).
	metricsFresh = 3 * proto.MetricEvery

	// metricsQueue: samples waiting for Postgres (minutes of a few machines); more are dropped, with a log line.
	metricsQueue = 1024
	// metricsGather: how long the writer waits after a tick's first sample for the other machines' samples of that
	// tick (the nodes sample on the tick's boundary, node/metrics.go), to store them in one transaction.
	metricsGather = 2 * time.Second
	// metricsStopWrite: how long the samples that came before the manager stopped may take to be stored.
	metricsStopWrite = 2 * time.Second

	// clockSkewWindow is the rolling sample count for median per-node clock skew estimation.
	clockSkewWindow = 5
	// clockSkewWarnThreshold triggers a node.doctor warning when |skew| exceeds 5 seconds.
	clockSkewWarnThreshold = 5 * time.Second
	// resumeBacklogWindow / resumeBacklogSkewGrace reject stale buffered samples replayed right after resume.
	resumeBacklogWindow    = 5 * time.Second
	resumeBacklogSkewGrace = 5 * time.Second
)

type metricsStore interface {
	PutMachineSystem(ctx context.Context, machine string, s proto.System) error
	MachineSystems(ctx context.Context) (map[string]proto.System, error)
	InsertMetric(ctx context.Context, machine string, s proto.MetricSample) error
	RollupMetrics(ctx context.Context, before time.Time) (int64, error)
	PruneMetrics(ctx context.Context, before time.Time) (int64, error)
	MetricSeries(ctx context.Context, machines []string, from, to time.Time, step int) (map[string][]proto.MetricPoint, error)
}

// metricsBatchStore stores several machines' samples in one transaction (db.InsertMetrics): one commit, so one WAL
// flush, a tick instead of one a machine. A store without it gets one InsertMetric a sample.
type metricsBatchStore interface {
	InsertMetrics(ctx context.Context, samples []db.MachineSample) (rejected []error, err error)
}

type metricEntry struct {
	sample     proto.MetricSample
	hasSample  bool
	receivedAt time.Time
	mgrEpoch   uint64
	nodeEpoch  uint64
	lastSeq    uint64
	skewRing   [clockSkewWindow]time.Duration
	skewCount  int
	skewIdx    int
	resuming   bool
	resumedAt  time.Time
	backstepT  int64
	backstepAt time.Time
}

func (e *metricEntry) medianSkew() (time.Duration, bool) {
	if e == nil || e.skewCount == 0 {
		return 0, false
	}
	var vals [clockSkewWindow]time.Duration
	n := e.skewCount
	copy(vals[:n], e.skewRing[:n])
	slices.Sort(vals[:n])
	if n%2 == 0 {
		return (vals[n/2-1] + vals[n/2]) / 2, true
	}
	return vals[n/2], true
}

type metricsBook struct {
	mu          sync.Mutex
	nowFn       func() time.Time
	entries     map[string]*metricEntry
	activeEpoch map[string]uint64
	systems     map[string]proto.System
}

func (b *metricsBook) clockNow() time.Time {
	if b.nowFn != nil {
		return b.nowFn()
	}
	return time.Now()
}

func (b *metricsBook) activeEpochOf(machine string) uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.activeEpoch[machine]
}

// raiseEpochFloor records a process-lifetime monotonic epoch floor for machine without
// disturbing its live entry or clock-skew window until the next connection calls onConnect.
func (b *metricsBook) raiseEpochFloor(machine string, epoch uint64) {
	if machine == "" || epoch == 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.activeEpoch == nil {
		b.activeEpoch = map[string]uint64{}
	}
	if epoch > b.activeEpoch[machine] {
		b.activeEpoch[machine] = epoch
	}
}

func (b *metricsBook) onConnect(machine string, mgrEpoch uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.activeEpoch == nil {
		b.activeEpoch = map[string]uint64{}
	}
	active := b.activeEpoch[machine]
	if mgrEpoch > 0 && mgrEpoch < active {
		return
	}
	advanced := mgrEpoch > active
	if advanced {
		b.activeEpoch[machine] = mgrEpoch
	}
	if e := b.entries[machine]; e != nil {
		e.resuming, e.resumedAt = false, time.Time{}
		e.backstepT, e.backstepAt = 0, time.Time{}
		if advanced {
			e.skewCount, e.skewIdx = 0, 0
		}
	}
}

func (b *metricsBook) onLost(machine string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.entries == nil {
		b.entries = map[string]*metricEntry{}
	}
	e := b.entries[machine]
	if e == nil {
		e = &metricEntry{}
		b.entries[machine] = e
	}
	e.resuming = true
	e.resumedAt = time.Time{}
}

func (b *metricsBook) onResumed(machine string, resumedAt time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if resumedAt.IsZero() {
		resumedAt = b.clockNow()
	}
	if b.entries == nil {
		b.entries = map[string]*metricEntry{}
	}
	e := b.entries[machine]
	if e == nil {
		e = &metricEntry{}
		b.entries[machine] = e
	}
	e.resuming = false
	e.resumedAt = resumedAt
}

func (b *metricsBook) clockSkew(machine string) (time.Duration, int, bool) {
	return b.clockSkewAt(machine, b.clockNow())
}

func (b *metricsBook) clockSkewAt(machine string, at time.Time) (time.Duration, int, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.entries[machine]
	if e == nil || !e.hasSample || e.skewCount == 0 {
		return 0, 0, false
	}
	if active := b.activeEpoch[machine]; active > 0 && e.mgrEpoch < active {
		return 0, 0, false
	}
	if at.Sub(e.receivedAt) > metricsFresh {
		return 0, 0, false
	}
	skew, ok := e.medianSkew()
	return skew, e.skewCount, ok
}

func (b *metricsBook) system(machine string) *proto.System {
	b.mu.Lock()
	defer b.mu.Unlock()
	if s, ok := b.systems[machine]; ok {
		return &s
	}
	return nil
}

func (b *metricsBook) setSystem(machine string, s proto.System) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.systems == nil {
		b.systems = map[string]proto.System{}
	}
	b.systems[machine] = s
}

// now is a machine's latest sample if it belongs to the active connection epoch and arrived recently
// according to the manager's local monotonic clock.
func (b *metricsBook) now(machine string, at time.Time) *proto.MetricSample {
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.entries[machine]
	if !ok || !e.hasSample {
		return nil
	}
	if active := b.activeEpoch[machine]; active > 0 && e.mgrEpoch < active {
		return nil
	}
	if at.Sub(e.receivedAt) > metricsFresh {
		return nil
	}
	s := e.sample
	return &s
}

func (b *metricsBook) record(machine string, mgrEpoch, nodeEpoch, seq uint64, sample proto.MetricSample) (proto.MetricSample, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	receivedAt := b.clockNow()
	if active := b.activeEpoch[machine]; mgrEpoch > 0 && mgrEpoch < active {
		return proto.MetricSample{}, false
	}
	if b.entries == nil {
		b.entries = map[string]*metricEntry{}
	}
	e := b.entries[machine]
	if e == nil {
		e = &metricEntry{}
		b.entries[machine] = e
	}
	sameMgrConn := e.hasSample && e.mgrEpoch == mgrEpoch
	inResumeBacklog := false
	if sameMgrConn {
		if e.resuming {
			inResumeBacklog = true
		} else if !e.resumedAt.IsZero() {
			if receivedAt.Sub(e.resumedAt) <= resumeBacklogWindow {
				inResumeBacklog = true
			} else {
				e.resumedAt = time.Time{}
			}
		}
		if nodeEpoch > 0 && e.nodeEpoch > 0 && nodeEpoch < e.nodeEpoch {
			return proto.MetricSample{}, false
		}
		if seq > 0 && nodeEpoch == e.nodeEpoch && seq <= e.lastSeq {
			return proto.MetricSample{}, false
		}
		if seq == 0 && sample.T < e.sample.T {
			if inResumeBacklog {
				return proto.MetricSample{}, false
			}
			confirmed := receivedAt.Sub(e.receivedAt) > metricsFresh ||
				(e.backstepT > 0 && sample.T > e.backstepT && receivedAt.Sub(e.backstepAt) >= proto.MetricEvery/2)
			if !confirmed {
				if e.backstepT == 0 || sample.T <= e.backstepT {
					e.backstepT, e.backstepAt = sample.T, receivedAt
				}
				return proto.MetricSample{}, false
			}
			e.skewCount, e.skewIdx = 0, 0
			e.backstepT, e.backstepAt = 0, time.Time{}
		} else if seq == 0 {
			e.backstepT, e.backstepAt = 0, time.Time{}
		}
		if inResumeBacklog && e.skewCount >= 2 {
			if medianSkew, hasSkew := e.medianSkew(); hasSkew {
				implied := time.Unix(sample.T, 0).Add(-medianSkew)
				if receivedAt.Sub(implied) > resumeBacklogSkewGrace {
					return proto.MetricSample{}, false
				}
			}
		}
	} else {
		e.resuming, e.resumedAt = false, time.Time{}
		e.backstepT, e.backstepAt = 0, time.Time{}
	}
	sample.ReceivedAt = receivedAt
	skew := time.Unix(sample.T, 0).Sub(receivedAt)
	e.skewRing[e.skewIdx] = skew
	e.skewIdx = (e.skewIdx + 1) % clockSkewWindow
	if e.skewCount < clockSkewWindow {
		e.skewCount++
	}
	e.sample = sample
	e.hasSample = true
	e.receivedAt = receivedAt
	e.mgrEpoch = mgrEpoch
	if nodeEpoch > 0 || !sameMgrConn {
		e.nodeEpoch = nodeEpoch
	}
	if seq > 0 || !sameMgrConn {
		e.lastSeq = seq
	}
	return sample, true
}

// MachineResources returns the retained machine snapshot and latest sample, including stale samples so callers can report their age.
// A nil result means the machine is no longer managed here. It does not query the node or the metrics history.
// An entry absorbed by another one (the same computer) answers with that machine's snapshot and sample: samples are
// kept under the id of the machine whose connection sent them.
func (d *Devices) MachineResources(id string) (*proto.Machine, *proto.MetricSample, *bool) {
	m := d.machineByID(id)
	if m == nil {
		return nil, nil, nil
	}
	id = m.cfg.ID
	machine := m.snapshot()
	m.mu.Lock()
	info, online := m.info, m.online
	m.mu.Unlock()
	var outdated *bool
	if online {
		target, pinned := d.hubVersion(), false
		if m.cfg.Kind != "local" {
			target, pinned = d.nodeTargetInfo(info)
		}
		if machine.NodeIncompatible == "node_protocol_old" {
			v := true
			outdated = &v
		} else if machine.NodeIncompatible == "" && !pinned && target != "" && target != "dev" && target == info.Version {
			v := false
			outdated = &v
		}
	}
	d.metrics.mu.Lock()
	entry, ok := d.metrics.entries[id]
	var sample proto.MetricSample
	if ok && entry.hasSample {
		sample = entry.sample
	} else {
		ok = false
	}
	d.metrics.mu.Unlock()
	if !ok {
		return &machine, nil, outdated
	}
	return &machine, &sample, outdated
}

// forget drops a machine's latest sample (it is no longer one of the machines) while retaining
// activeEpoch as a process-lifetime monotonic floor so a removed-and-readded machine or handover
// cannot reuse an older connection epoch and race with late frames from the stopping instance.
// What it is (systems) stays: it is kept in Postgres as well and is only shown for a machine the apps list.
func (b *metricsBook) forget(machine string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.entries, machine)
}

// forgetMachine drops what is kept in memory of a machine that went away (no longer in hub.json, or a member's
// computer no longer reachable), so the island does not list it for another day. Kept if another machine still
// answers to the id (a hub.json entry became a member's computer, or the other way round).
func (d *Devices) forgetMachine(id string) {
	if d.machineByID(id) != nil {
		return
	}
	d.usage.forget(id)
	d.liveRate.forget(id)
	d.metrics.forget(id)
}

func (d *Devices) metricsStore() metricsStore {
	if s, ok := d.opts.Store.(metricsStore); ok {
		return s
	}
	return nil
}

// onSystem keeps what a node said it is (node.info) for when it is offline.
func (d *Devices) onSystem(machine string, s *proto.System) {
	if s == nil {
		return
	}
	d.metrics.setSystem(machine, *s)
	if st := d.metricsStore(); st != nil {
		ctx, cancel := context.WithTimeout(db.Background(context.Background()), 10*time.Second)
		defer cancel()
		if err := st.PutMachineSystem(ctx, machine, *s); err != nil {
			d.logf("[%s] save system: %v", machine, err)
		}
	}
}

// onMetrics takes a node's "metrics" notification without an explicit connection epoch.
func (d *Devices) onMetrics(machine string, params json.RawMessage) {
	d.onMetricsForEpoch(machine, 0, params)
}

// onMetricsForEpoch takes a node's "metrics" notification tagged with the manager connection epoch.
func (d *Devices) onMetricsForEpoch(machine string, mgrEpoch uint64, params json.RawMessage) {
	var p struct {
		Sample    proto.MetricSample `json:"sample"`
		Seq       uint64             `json:"seq,omitempty"`
		ConnEpoch uint64             `json:"conn_epoch,omitempty"`
	}
	if json.Unmarshal(params, &p) != nil || p.Sample.T == 0 {
		return
	}
	accepted, ok := d.metrics.record(machine, mgrEpoch, p.ConnEpoch, p.Seq, p.Sample)
	if !ok {
		return
	}
	if d.metricsStore() == nil {
		return
	}
	s := db.MachineSample{Machine: machine, Sample: accepted}
	// Per-core and per-GPU readings are available in the latest sample only.
	s.Sample.Cores = nil
	s.Sample.GPUs = nil
	select {
	case d.metricWrites <- s: // written by writeMetrics, not on the node's read loop
	default: // Postgres is far behind
		d.logf("[%s] metrics: a sample not saved, the queue is full", machine)
	}
}

// writeMetrics stores the queued samples, a tick's samples of all machines in one transaction (the nodes sample on
// the tick's boundary, node/metrics.go): after a tick's first sample it waits until every machine that sent one
// lately (metricsFresh) has sent this tick's, at most d.metricsWait; with none lately (the first sample, or all were
// quiet) it waits that long for whichever come. A store without InsertMetrics gets one InsertMetric each. When ctx
// ends it stores what has come, then returns.
func (d *Devices) writeMetrics(ctx context.Context, st metricsStore) {
	seen := map[string]time.Time{} // when each machine's last sample came
	for {
		var first db.MachineSample
		select {
		case <-ctx.Done():
			d.saveMetricsAtStop(st, nil)
			return
		case first = <-d.metricWrites:
		}
		now := time.Now()
		waiting := map[string]bool{} // the machines that sent lately and not yet in this batch
		for m, at := range seen {
			if now.Sub(at) > metricsFresh {
				delete(seen, m) // offline, or no longer one of the machines
			} else {
				waiting[m] = true
			}
		}
		unknown := len(waiting) == 0
		batch := []db.MachineSample{first}
		seen[first.Machine] = now
		delete(waiting, first.Machine)
		gather := time.NewTimer(d.metricsWait)
	collect:
		for unknown || len(waiting) > 0 {
			select {
			case s := <-d.metricWrites:
				batch = append(batch, s)
				seen[s.Machine] = time.Now()
				delete(waiting, s.Machine)
			case <-gather.C:
				break collect
			case <-ctx.Done():
				gather.Stop()
				d.saveMetricsAtStop(st, batch)
				return
			}
		}
		gather.Stop()
		unsaved := d.saveMetrics(ctx, st, batch)
		if ctx.Err() != nil {
			d.saveMetricsAtStop(st, unsaved)
			return
		}
	}
}

// saveMetricsAtStop stores batch and whatever else is queued, within metricsStopWrite (the manager is stopping).
func (d *Devices) saveMetricsAtStop(st metricsStore, batch []db.MachineSample) {
	for drained := false; !drained; {
		select {
		case s := <-d.metricWrites:
			batch = append(batch, s)
		default:
			drained = true
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), metricsStopWrite)
	defer cancel()
	for _, s := range d.saveMetrics(ctx, st, batch) {
		d.logf("[%s] save metrics: %v", s.Machine, ctx.Err())
	}
}

// saveMetrics stores samples, in one transaction when the store can; a sample Postgres rejects is logged and costs
// only itself. On shutdown it returns the unsaved samples for the bounded drain.
func (d *Devices) saveMetrics(ctx context.Context, st metricsStore, samples []db.MachineSample) []db.MachineSample {
	if len(samples) == 0 {
		return nil
	}
	budget, cancel := context.WithTimeout(ctx, db.BackgroundWriteTimeout)
	defer cancel()
	bs, ok := st.(metricsBatchStore)
	if !ok {
		for i, s := range samples {
			err := db.RetryBackgroundWrite(budget, func(attempt context.Context) error {
				return st.InsertMetric(attempt, s.Machine, s.Sample)
			})
			if err != nil {
				if ctx.Err() != nil {
					return samples[i:]
				}
				d.logf("[%s] save metrics: %v", s.Machine, err)
			}
		}
		return nil
	}
	var rejected []error
	err := db.RetryBackgroundWrite(budget, func(attempt context.Context) error {
		var err error
		rejected, err = bs.InsertMetrics(attempt, samples)
		return err
	})
	if err != nil && ctx.Err() != nil {
		return samples
	}
	for i, s := range samples {
		if e := err; e != nil || rejected != nil && rejected[i] != nil {
			if e == nil {
				e = rejected[i]
			}
			d.logf("[%s] save metrics: %v", s.Machine, e)
		}
	}
	return nil
}

// metricsLoop loads the machines' systems, then each minute rolls up the raw rows past the hour and drops what is
// older than a day.
func (d *Devices) metricsLoop(ctx context.Context) {
	st := d.metricsStore()
	if st == nil {
		return
	}
	if systems, err := st.MachineSystems(ctx); err == nil {
		for id, s := range systems {
			if d.metrics.system(id) == nil { // a node that connected meanwhile is newer
				d.metrics.setSystem(id, s)
			}
		}
		d.changed()
	}
	t := time.NewTicker(metricsTidyEach)
	defer t.Stop()
	for {
		now := time.Now()
		if _, err := st.RollupMetrics(ctx, now.Add(-metricsRawFor)); err != nil && ctx.Err() == nil {
			d.logf("metrics rollup: %v", err)
		}
		if _, err := st.PruneMetrics(ctx, now.Add(-metricsKeep)); err != nil && ctx.Err() == nil {
			d.logf("metrics prune: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// metricsRanges: what a chart can show, and its step (about 360 points each). The 1-hour chart is raw.
var metricsRanges = map[string]struct {
	span time.Duration
	step int
}{
	"1h":  {time.Hour, db.RawMetricStep},
	"6h":  {6 * time.Hour, 60},
	"24h": {24 * time.Hour, 240},
}

// withGaps puts a break where a machine sent nothing for more than three steps (offline, the hub restarting): a
// line drawn across it would claim values nobody measured. Short holes (a missed sample) are bridged. A break also
// ends the series when the latest point is that old (the machine is offline now).
func withGaps(points []proto.MetricPoint, step int, end time.Time) []proto.MetricPoint {
	limit := int64(3 * step)
	out := make([]proto.MetricPoint, 0, len(points)+2)
	for i, p := range points {
		if i > 0 && p.T-points[i-1].T > limit {
			out = append(out, proto.MetricPoint{T: points[i-1].T + int64(step), Gap: true})
		}
		out = append(out, roundPoint(p))
	}
	if n := len(points); n > 0 && end.Unix()-points[n-1].T > limit+int64(step) {
		out = append(out, proto.MetricPoint{T: points[n-1].T + int64(step), Gap: true})
	}
	return out
}

func roundPoint(p proto.MetricPoint) proto.MetricPoint {
	r := func(v *float64, digits float64) *float64 {
		if v == nil {
			return nil
		}
		x := math.Round(*v*digits) / digits
		return &x
	}
	p.CPU, p.Load = r(p.CPU, 10), r(p.Load, 100)
	p.Mem, p.Swap, p.Rx, p.Tx, p.Disk = r(p.Mem, 1), r(p.Swap, 1), r(p.Rx, 1), r(p.Tx, 1), r(p.Disk, 1)
	p.BatteryPercent, p.TempC = r(p.BatteryPercent, 10), r(p.TempC, 10)
	return p
}

// MachineMetrics is a machine's page of history (GET /api/v1/machines/{id}/metrics) or its dashboard card.
type MachineMetrics struct {
	MachineID string              `json:"machine_id"`
	Online    bool                `json:"online"`
	System    *proto.System       `json:"system,omitempty"`
	Latest    *proto.MetricSample `json:"latest,omitempty"` // nil when the node has not sent anything lately
	Points    []proto.MetricPoint `json:"points"`
	// Usage: its tokens, on the dashboard only (usage.go); nil there when its node never reported usage.
	Usage *UsageCard `json:"usage,omitempty"`
	// ClockSkewSeconds is the median observed (node_clock - manager_clock) offset in seconds; nil when unknown.
	ClockSkewSeconds *float64 `json:"clock_skew_seconds,omitempty"`
}

func (d *Devices) machineMetrics(ctx context.Context, ids []string, span time.Duration, step int, now time.Time) ([]MachineMetrics, error) {
	series := map[string][]proto.MetricPoint{}
	if st := d.metricsStore(); st != nil {
		// From a step boundary, so the first step is not a partial average.
		from := now.Add(-span).Truncate(time.Duration(step) * time.Second)
		var err error
		if series, err = st.MetricSeries(ctx, ids, from, now.Add(time.Minute), step); err != nil {
			return nil, err
		}
	}
	out := make([]MachineMetrics, 0, len(ids))
	for _, id := range ids {
		m := d.machineByID(id)
		if m == nil {
			continue
		}
		id = m.cfg.ID
		var skewSec *float64
		if skew, _, ok := d.metrics.clockSkewAt(id, now); ok {
			v := math.Round(skew.Seconds()*10) / 10
			if v == 0 {
				v = 0
			}
			skewSec = &v
		}
		out = append(out, MachineMetrics{MachineID: id, Online: m.snapshot().Online, System: d.metrics.system(id),
			Latest: d.metrics.now(id, now), Points: withGaps(series[id], step, now), ClockSkewSeconds: skewSec})
	}
	return out, nil
}

// metricsRoutes are the monitoring's routes (devicewire.MetricsRoutes) on mux.
func (d *Devices) metricsRoutes(mux *http.ServeMux) {
	// The dashboard: every machine's latest sample and its last hour by minute (the sparklines).
	mux.HandleFunc("GET /api/v1/metrics", func(w http.ResponseWriter, r *http.Request) {
		machines := d.machinesNow()
		ids := make([]string, 0, len(machines))
		for _, m := range machines {
			ids = append(ids, m.cfg.ID)
		}
		now := time.Now()
		list, err := d.machineMetrics(r.Context(), ids, time.Hour, 60, now)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		loc := d.location()
		for i := range list {
			list[i].Usage = d.usage.card(list[i].MachineID, now, loc)
		}
		writeJSON(w, map[string]any{"machines": list, "step": 60})
	})
	mux.HandleFunc("GET /api/v1/machines/{id}/metrics", func(w http.ResponseWriter, r *http.Request) {
		m := d.machineByID(r.PathValue("id"))
		if m == nil {
			writeErr(w, http.StatusNotFound, errors.New("no such machine"))
			return
		}
		id := m.cfg.ID
		name := r.URL.Query().Get("range")
		if name == "" {
			name = "1h"
		}
		rg, ok := metricsRanges[name]
		if !ok {
			writeErr(w, http.StatusBadRequest, errors.New("range is 1h, 6h or 24h"))
			return
		}
		list, err := d.machineMetrics(r.Context(), []string{id}, rg.span, rg.step, time.Now())
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		if len(list) == 0 { // removed or unpaired while the history was read
			writeErr(w, http.StatusNotFound, errors.New("no such machine"))
			return
		}
		writeJSON(w, map[string]any{"metrics": list[0], "range": name, "step": rg.step})
	})
	mux.HandleFunc("GET /api/v1/usage", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"usage": d.Usage()})
	})
}

// ---- token usage ----

// Token usage across the machines, for the Dynamic Island (docs/apple/live-activity.md): every node meters its
// transcripts per minute and model (node/usage.go) and reports changed minutes; the manager keeps the last day of
// them, in memory only (a new node connection resends its whole window), and sums them up.

type usageKey struct {
	minute   int64
	model    string
	launcher string
	agent    string
	dir      string
}

// keyOf is a bucket's key in a machine's buckets.
func keyOf(b proto.UsageBucket) usageKey {
	return usageKey{b.Minute, b.Model, b.Launcher, b.Agent, b.Dir}
}

type machineUsage struct {
	buckets        map[usageKey]proto.UsageBucket
	sessionBuckets map[usageKey]map[string]proto.UsageCounts
	// dirs: what the node resolved its directories to (usage_projects.go), the latest of each.
	dirs map[string]proto.UsageDir
	load float64
	cpus int
	at   time.Time // last report
	// launchers: the node names the launcher of its buckets (an older one does not, usage.go's LaunchersKnown).
	launchers bool
}

type usageBook struct {
	mu       sync.Mutex
	machines map[string]*machineUsage
}

// apply takes a node's "usage" notification.
func (u *usageBook) apply(machine string, params json.RawMessage, now time.Time) bool {
	ok, _ := u.applyWithDeltas(machine, params, now)
	return ok
}

// applyWithDeltas takes a node's "usage" notification and returns the newly
// observed positive token deltas without double-counting replayed snapshots.
func (u *usageBook) applyWithDeltas(machine string, params json.RawMessage, now time.Time) (bool, []proto.UsageBucket) {
	ok, deltas, _ := u.applyWithSessionDeltas(machine, params, now)
	return ok, deltas
}

type sessionUsage struct {
	machine     wireids.MachineID
	sessionID   wireids.SessionID
	agent       string
	byModel     map[string]proto.UsageCounts
	incremental bool
}

// applyWithSessionDeltas takes a node's "usage" notification and returns both
// bucket-level deltas (for global spendcap) and per-session usage reports
// (rolling window totals for file-metered agents; additive deltas for runtime-metered agents).
func (u *usageBook) applyWithSessionDeltas(machine string, params json.RawMessage, now time.Time) (bool, []proto.UsageBucket, []sessionUsage) {
	var p struct {
		Buckets   []proto.UsageReportBucket `json:"buckets"`
		Full      bool                      `json:"full"`
		Add       bool                      `json:"add"`
		Load      float64                   `json:"load"`
		CPUs      int                       `json:"cpus"`
		Launchers bool                      `json:"launchers"`
		Dirs      []proto.UsageDir          `json:"dirs"`
	}
	if json.Unmarshal(params, &p) != nil || p.Full && p.Add {
		return false, nil, nil
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.machines == nil {
		u.machines = map[string]*machineUsage{}
	}
	m := u.machines[machine]
	if m == nil {
		m = &machineUsage{buckets: map[usageKey]proto.UsageBucket{}}
		u.machines[machine] = m
	}
	var prev map[usageKey]proto.UsageBucket
	if !p.Add && len(p.Buckets) > 0 && len(m.buckets) > 0 {
		prev = make(map[usageKey]proto.UsageBucket, len(m.buckets))
		maps.Copy(prev, m.buckets)
	}
	if p.Full {
		for k := range m.buckets {
			if k.agent == "" || usagemeter.FileMetered(k.agent) {
				delete(m.buckets, k)
				delete(m.sessionBuckets, k)
			}
		}
	}
	// Node batches were admitted against their processing minute. Retain the
	// incoming delta even if this manager crossed a minute while it was in flight.
	cutoff := now.Add(-usageNodeWindow).Truncate(time.Minute).Unix()
	if p.Add {
		cutoff -= int64(time.Minute / time.Second)
	}
	for k := range m.buckets {
		if k.minute < cutoff {
			delete(m.buckets, k)
			delete(m.sessionBuckets, k)
		}
	}
	for _, x := range usableDirs(p.Dirs) {
		if m.dirs == nil {
			m.dirs = map[string]proto.UsageDir{}
		}
		if old, ok := m.dirs[x.Dir]; !ok || replacesResolution(old, x) {
			m.dirs[x.Dir] = x
		}
	}
	var touched map[string]string
	var deltas []proto.UsageBucket
	var sessionUsages []sessionUsage
	for _, rb := range p.Buckets {
		b := rb.UsageBucket
		k := keyOf(b)
		if b.Minute < cutoff && !p.Add {
			continue
		}
		if p.Add {
			if b.Input > 0 || b.Output > 0 || b.CacheRead > 0 || b.CacheWrite > 0 {
				deltas = append(deltas, b)
			}
			for sid, c := range rb.Sessions {
				if sid == "" || (c.Input <= 0 && c.Output <= 0 && c.CacheRead <= 0 && c.CacheWrite <= 0) {
					continue
				}
				sessionUsages = append(sessionUsages, sessionUsage{
					machine:   wireids.MachineID(machine),
					sessionID: wireids.SessionID(sid),
					agent:     b.Agent,
					byModel: map[string]proto.UsageCounts{
						b.Model: {
							Input:      max(c.Input, 0),
							Output:     max(c.Output, 0),
							CacheRead:  max(c.CacheRead, 0),
							CacheWrite: max(c.CacheWrite, 0),
						},
					},
					incremental: true,
				})
			}
			old := m.buckets[k]
			b.Input += old.Input
			b.Output += old.Output
			b.CacheRead += old.CacheRead
			b.CacheWrite += old.CacheWrite
			b.Requests += old.Requests
		} else {
			old := prev[k]
			delta := proto.UsageBucket{
				Minute:     b.Minute,
				Model:      b.Model,
				Launcher:   b.Launcher,
				Agent:      b.Agent,
				Dir:        b.Dir,
				Input:      max(b.Input-old.Input, 0),
				Output:     max(b.Output-old.Output, 0),
				CacheRead:  max(b.CacheRead-old.CacheRead, 0),
				CacheWrite: max(b.CacheWrite-old.CacheWrite, 0),
				Requests:   max(b.Requests-old.Requests, 0),
			}
			if delta.Input > 0 || delta.Output > 0 || delta.CacheRead > 0 || delta.CacheWrite > 0 {
				deltas = append(deltas, delta)
			}
			if len(rb.Sessions) > 0 {
				if m.sessionBuckets == nil {
					m.sessionBuckets = map[usageKey]map[string]proto.UsageCounts{}
				}
				prevSess := m.sessionBuckets[k]
				for sid, c := range rb.Sessions {
					if sid == "" {
						continue
					}
					if p.Full || prevSess == nil || prevSess[sid] != c {
						if touched == nil {
							touched = map[string]string{}
						}
						touched[sid] = b.Agent
					}
				}
				m.sessionBuckets[k] = maps.Clone(rb.Sessions)
			} else if m.sessionBuckets != nil {
				delete(m.sessionBuckets, k)
			}
		}
		m.buckets[k] = b
	}
	if !p.Add {
		m.load, m.cpus, m.at, m.launchers = p.Load, p.CPUs, now, p.Launchers
		if len(touched) > 0 {
			sums := make(map[string]map[string]proto.UsageCounts, len(touched))
			for bk, sessMap := range m.sessionBuckets {
				for sid := range touched {
					if c, ok := sessMap[sid]; ok {
						in, out, cr, cw := max(c.Input, 0), max(c.Output, 0), max(c.CacheRead, 0), max(c.CacheWrite, 0)
						if in+out+cr+cw == 0 {
							continue
						}
						perModel := sums[sid]
						if perModel == nil {
							perModel = map[string]proto.UsageCounts{}
							sums[sid] = perModel
						}
						cur := perModel[bk.model]
						cur.Input += in
						cur.Output += out
						cur.CacheRead += cr
						cur.CacheWrite += cw
						perModel[bk.model] = cur
					}
				}
			}
			for sid, agent := range touched {
				perModel := sums[sid]
				if len(perModel) == 0 {
					continue
				}
				sessionUsages = append(sessionUsages, sessionUsage{
					machine:   wireids.MachineID(machine),
					sessionID: wireids.SessionID(sid),
					agent:     agent,
					byModel:   perModel,
				})
			}
		}
	}
	if len(sessionUsages) > 1 {
		sort.Slice(sessionUsages, func(i, j int) bool {
			return sessionUsages[i].sessionID < sessionUsages[j].sessionID
		})
	}
	return true, deltas, sessionUsages
}

// forget drops a machine's usage: it is no longer one of the machines.
func (u *usageBook) forget(machine string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	delete(u.machines, machine)
}

// UsageSummary is what the island and the app show.
type UsageSummary = assistantwire.UsageSummary

// MachineUsage is one machine's share and load.
type MachineUsage = assistantwire.MachineUsage

// tpmSpan: TPM is averaged from the start of the minute two minutes ago until now (2–3 minutes), so it neither
// drops to 0 between replies nor lags much behind.
const tpmSpan = 2

func (u *usageBook) summary(now time.Time, loc *time.Location) UsageSummary {
	y, mo, d := now.In(loc).Date()
	today := time.Date(y, mo, d, 0, 0, 0, 0, loc).Unix()
	from := now.Unix()/60*60 - tpmSpan*60
	elapsed := float64(now.Unix()-from) / 60
	out := UsageSummary{Machines: []MachineUsage{}, Hourly: make([]int64, 24)}
	u.mu.Lock()
	defer u.mu.Unlock()
	for id, m := range u.machines {
		mu := MachineUsage{ID: assistantwire.MachineUsageID(id)}
		if now.Sub(m.at) < 2*time.Minute && m.cpus > 0 {
			mu.Load = m.load / float64(m.cpus)
		}
		var recent int64
		for k, b := range m.buckets {
			if k.minute >= from {
				recent += b.Output
			}
			if k.minute < today {
				continue
			}
			tokens := b.Input + b.CacheWrite + b.CacheRead + b.Output
			mu.Tokens += tokens
			out.Tokens += tokens
			// the hour on the clock in the user's zone, so a day with a clock change still has its hours
			if h := time.Unix(k.minute, 0).In(loc).Hour(); h >= 0 && h < len(out.Hourly) {
				out.Hourly[h] += tokens
			}
			out.Output += b.Output
			out.Requests += b.Requests
			out.Input += b.Input
			out.CacheWrite += b.CacheWrite
			out.CacheRead += b.CacheRead
		}
		mu.TPM = int64(float64(recent) / elapsed)
		out.TPM += mu.TPM
		out.Machines = append(out.Machines, mu)
	}
	sort.Slice(out.Machines, func(i, j int) bool { return out.Machines[i].ID < out.Machines[j].ID })
	return out
}

// Usage is the token usage summed up now, "today" in the user's zone (Options.Location).
func (d *Devices) Usage() UsageSummary {
	return d.usage.summary(time.Now(), d.location())
}

// location is the user's time zone (Options.Location), for "today".
func (d *Devices) location() *time.Location {
	if d.opts.Location != nil {
		if l := d.opts.Location(); l != nil {
			return l
		}
	}
	return time.Local
}
