package devices

import (
	"context"
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/usageattrib"
	"github.com/nwverse/persona/server/internal/usageattribwire"
)

// taskEventKinds are the durable event kinds the outcome rates read. Only
// events that carry a real todo correlation are included: handoff_taken /
// handoff_dropped are message-delivery latency events whose detail has no todo
// (handoffstats.Detail writes only kind/handed_at), so they are not task
// quality hand-offs and are excluded. This package only reads, never emits.
var taskEventKinds = []string{
	"task_reviewed", "rework_escalated", "todo_reopened",
}

func normalizeBucketStep(step int16) int64 {
	if step <= 0 {
		return db.UsageMinuteStep
	}
	return int64(step)
}

// alignUnixStep floors t to a step-second boundary relative to Unix epoch,
// matching Postgres date_bin(make_interval(secs => step), ts, timestamptz 'epoch').
func alignUnixStep(t time.Time, step int64) int64 {
	sec := t.Unix()
	rem := sec % step
	if rem < 0 {
		rem += step
	}
	return sec - rem
}

// loadDeduplicatedRecords reads the usage universe (buckets + conserved session
// shards) and deduplicates it without loading todo bindings or running
// attribution. Shared by loadAttribution and buildCoverageGaps.
func (d *Devices) loadDeduplicatedRecords(ctx context.Context, q usageTaskQuery, from, to time.Time) (
	[]usageattrib.Record, usageattrib.DedupStats, error) {

	st := d.opts.Store.(usageTaskStore)
	rows, err := st.UsageBucketsRange(ctx, from, to, q.Machines, q.Models, q.Agents, nil)
	if err != nil {
		return nil, usageattrib.DedupStats{}, err
	}
	shards, err := st.UsageSessionShardsRange(ctx, from, to, q.Machines)
	if err != nil {
		// A manager without the shard table (old migration) still reconciles
		// from aggregated buckets; session attribution is simply unavailable.
		shards = nil
	}
	var dirMap usageDirMap
	if q.ProjectKey != "" {
		dirMap, err = d.dirMap(ctx)
		if err != nil {
			return nil, usageattrib.DedupStats{}, err
		}
	}
	// Index 1-minute session shards per distinct parent bucket step actually
	// present in rows (typically 60s for recent data and 600s/3600s after
	// RollupUsage), aligning shard timestamps with the same epoch floor as
	// Postgres date_bin so rolled-up buckets still match their minute shards.
	type parentKey struct {
		machine  string
		tsSec    int64
		tsNsec   int32
		model    string
		launcher string
		agent    string
		dir      string
	}
	stepRowCounts := make(map[int64]int, 2)
	for _, r := range rows {
		stepRowCounts[normalizeBucketStep(r.Step)]++
	}
	shardsByStep := make(map[int64]map[parentKey][]db.UsageSessionShardRow, len(stepRowCounts))
	if len(shards) > 0 {
		for step, rowCount := range stepRowCounts {
			m := make(map[parentKey][]db.UsageSessionShardRow, rowCount)
			for _, sh := range shards {
				var tsSec int64
				var tsNsec int32
				if step == db.UsageMinuteStep {
					tsSec = sh.Ts.Unix()
					tsNsec = int32(sh.Ts.Nanosecond())
				} else {
					tsSec = alignUnixStep(sh.Ts, step)
				}
				k := parentKey{sh.MachineID, tsSec, tsNsec, sh.Model, sh.Launcher, sh.Agent, sh.Dir}
				m[k] = append(m[k], sh)
			}
			shardsByStep[step] = m
		}
	}
	capHint := len(rows)
	if len(shards) > capHint {
		capHint = len(shards)
	}
	records := make([]usageattrib.Record, 0, capHint)
	for _, r := range rows {
		if q.ProjectKey != "" {
			key, _, _ := dirMap.projectOf(r.MachineID, r.Dir)
			if key != q.ProjectKey {
				continue
			}
		}
		step := normalizeBucketStep(r.Step)
		var tsSec int64
		var tsNsec int32
		if step == db.UsageMinuteStep {
			tsSec = r.Ts.Unix()
			tsNsec = int32(r.Ts.Nanosecond())
		} else {
			tsSec = alignUnixStep(r.Ts, step)
		}
		k := parentKey{r.MachineID, tsSec, tsNsec, r.Model, r.Launcher, r.Agent, r.Dir}
		parentShards := shardsByStep[step][k]
		if recs, ok := shardRecordsForBucket(r, parentShards); ok {
			records = append(records, recs...)
			continue
		}
		// No trustworthy session split: keep the aggregated bucket, which the
		// core leaves unattributed without session identity.
		records = append(records, bucketToRecord(r))
	}
	records, dedup := usageattrib.Deduplicate(records)
	return records, dedup, nil
}

// loadAttribution reads the usage universe and the todo↔session binding
// intervals from the existing stores. It returns the deduplicated records,
// the binding intervals, the raw attribution results, the reconciliation and
// the cross-source deduplication stats.
func (d *Devices) loadAttribution(ctx context.Context, q usageTaskQuery, from, to time.Time) (
	[]usageattrib.Record, []usageattrib.Binding, []usageattrib.Result, usageattrib.Reconciliation, usageattrib.DedupStats, error) {

	records, dedup, err := d.loadDeduplicatedRecords(ctx, q, from, to)
	if err != nil {
		return nil, nil, nil, usageattrib.Reconciliation{}, dedup, err
	}
	st := d.opts.Store.(usageTaskStore)
	agents, err := st.ListAllTodoAgents(ctx)
	if err != nil {
		return nil, nil, nil, usageattrib.Reconciliation{}, dedup, err
	}
	bindings := bindingsFromAgents(agents, from, to)

	results := usageattrib.Attribute(records, bindings)
	recon := usageattrib.Reconcile(results)
	return records, bindings, results, recon, dedup, nil
}

// bucketToRecord maps one machine_usage row to an attribution record. The
// stored rows are aggregated buckets (no session/request identity), so the
// association is machine-time unless the row carries one (it never does today).
// The model is the Agent-reported id, the same key the usage page shows.
func bucketToRecord(r db.UsageBucketRow) usageattrib.Record {
	rec := usageattrib.Record{
		Source:      "usage_bucket",
		DedupKey:    "", // aggregated rows are already unique at their PK; never collapse across steps
		MachineID:   usageattribwire.MachineID(r.MachineID),
		Start:       r.Ts,
		Model:       r.Model,
		Agent:       r.Agent,
		Dir:         r.Dir,
		Association: usageattrib.AssocMachineTime,
		Tokens: usageattrib.Tokens{
			In: r.Input, CacheWrite: r.CacheWrite, CacheRead: r.CacheRead, Out: r.Output, Requests: r.Requests,
		},
	}
	// The bucket's Model is only the Agent-reported model the minute bucket was
	// recorded against. It is NOT same-request served evidence: an aggregated
	// bucket has no request identity and a gateway may rewrite the model, so
	// served_model/effort must stay null (contract batch 11). The reported name
	// is retained on Record.Model for honest model-dimension grouping.
	rec.Evidence = usageattrib.EvidenceNone
	return rec
}

// shardRecordsForBucket converts a parent bucket's session shards into core
// records. It returns ok=false unless the shards conserve every parent count
// (four token kinds + requests): a partial or malformed split must not become
// attribution. Empty session shards are the node's unsplit remainder; they are
// emitted without a session identity so the core leaves them unattributed, but
// still counted once in reconciliation.
func shardRecordsForBucket(parent db.UsageBucketRow, shards []db.UsageSessionShardRow) ([]usageattrib.Record, bool) {
	if len(shards) == 0 {
		return nil, false
	}
	var sum db.UsageSessionShardRow
	for _, s := range shards {
		sum.Input += s.Input
		sum.CacheWrite += s.CacheWrite
		sum.CacheRead += s.CacheRead
		sum.Output += s.Output
		sum.Requests += s.Requests
	}
	if sum.Input != parent.Input || sum.CacheWrite != parent.CacheWrite ||
		sum.CacheRead != parent.CacheRead || sum.Output != parent.Output ||
		sum.Requests != parent.Requests {
		return nil, false
	}
	recs := make([]usageattrib.Record, 0, len(shards))
	for _, s := range shards {
		rec := usageattrib.Record{
			Source:      "usage_session_shard",
			MachineID:   usageattribwire.MachineID(s.MachineID),
			SessionID:   usageattribwire.SessionID(s.SessionID),
			Start:       s.Ts,
			WholeMinute: true,
			Model:       s.Model,
			Agent:       s.Agent,
			Dir:         s.Dir,
			Association: usageattrib.AssocSession,
			Tokens: usageattrib.Tokens{
				In: s.Input, CacheWrite: s.CacheWrite, CacheRead: s.CacheRead,
				Out: s.Output, Requests: s.Requests,
			},
		}
		if s.SessionID == "" {
			// No correlation: never deterministically attributed.
			rec.Association = usageattrib.AssocMachineTime
		}
		// A minute shard still lacks a request identity: its Model is the
		// Agent-reported bucket name, not proven served_model. Keep it on
		// Record.Model for grouping but leave ServedModel null and evidence none.
		rec.Evidence = usageattrib.EvidenceNone
		recs = append(recs, rec)
	}
	return recs, true
}

// bindingsFromAgents turns todo_agents rows into half-open binding intervals,
// clipping them to the query window. A row with no release/dismiss time is
// open-ended. Same (todo, machine, session) rows are ordered by linked_at and
// numbered as attempts in link order.
func bindingsFromAgents(rows []db.TodoAgentRow, from, to time.Time) []usageattrib.Binding {
	type key struct{ todo, machine, session string }
	ordinal := map[key]int{}
	// Order links deterministically before numbering.
	sorted := make([]db.TodoAgentRow, len(rows))
	copy(sorted, rows)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].LinkedAt.Equal(sorted[j].LinkedAt) {
			return sorted[i].TodoID < sorted[j].TodoID
		}
		return sorted[i].LinkedAt.Before(sorted[j].LinkedAt)
	})
	out := make([]usageattrib.Binding, 0, len(sorted))
	for _, a := range sorted {
		k := key{a.TodoID, a.MachineID, a.SessionID}
		ordinal[k]++
		start := a.LinkedAt
		end := time.Time{}
		if a.ReleasedAt != nil {
			end = *a.ReleasedAt
		}
		if a.DismissedAt != nil && (end.IsZero() || a.DismissedAt.Before(end)) {
			end = *a.DismissedAt
		}
		// Clip to the window: a binding entirely outside is dropped.
		if !end.IsZero() && !end.After(from) {
			continue
		}
		if start.After(to) {
			continue
		}
		cs := start
		if cs.Before(from) {
			cs = from
		}
		ce := end
		if ce.IsZero() || ce.After(to) {
			ce = to
		}
		out = append(out, usageattrib.Binding{
			TodoID: usageattribwire.TodoID(a.TodoID), AttemptOrdinal: ordinal[k], MachineID: usageattribwire.MachineID(a.MachineID), SessionID: usageattribwire.SessionID(a.SessionID),
			Start: cs, End: ce,
		})
	}
	return out
}

// tokToWire converts the core token counters to the wire shape (same JSON names).
func tokToWire(t usageattrib.Tokens) devicewire.UsageTokens {
	return devicewire.UsageTokens{
		Input: t.In, CacheWrite: t.CacheWrite, CacheRead: t.CacheRead, Output: t.Out, Requests: t.Requests,
	}
}

// latestRecordTime returns the newest bucket start in the universe; zero when
// there are no records. The answer's cutoff is this observed fact time, not
// the wall clock, so repeated reads over an unchanged window compare equal.
func latestRecordTime(records []usageattrib.Record) time.Time {
	var latest time.Time
	for _, r := range records {
		if r.Start.After(latest) {
			latest = r.Start
		}
	}
	return latest
}
