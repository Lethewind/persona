package db

import (
	"context"
	"maps"
	"math"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/usagemeter"
)

// Each machine's file writes share the 60-second primary key. Keep a
// transaction-local view so consecutive reports in a batch see each other.
type usageIdentity struct {
	minute                      int64
	model, launcher, agent, dir string
}

func usageKeyOf(b proto.UsageBucket) usageIdentity {
	return usageIdentity{b.Minute, b.Model, b.Launcher, b.Agent, b.Dir}
}

type usageCredit struct {
	total devicewire.UsageTokens
	parts []devicewire.UsageAllocation
}

type usageSnapshot map[usageIdentity]usageCredit

func usageSnapshots(ctx context.Context, tx pgx.Tx, writes []UsageWrite) (map[string]usageSnapshot, error) {
	type window struct{ from, to int64 }
	windows := map[string]window{}
	for _, w := range writes {
		if w.Add || len(w.Buckets) == 0 && w.ReplaceFrom.IsZero() {
			continue
		}
		r, ok := windows[w.Machine]
		if !ok {
			r = window{math.MaxInt64, math.MinInt64}
		}
		for _, b := range w.Buckets {
			r.from, r.to = min(r.from, b.Minute), max(r.to, b.Minute)
		}
		if !w.ReplaceFrom.IsZero() {
			r.from, r.to = min(r.from, w.ReplaceFrom.Unix()), math.MaxInt64
		}
		windows[w.Machine] = r
	}
	if len(windows) == 0 {
		return nil, nil
	}
	// FOR UPDATE cannot lock a missing minute. Serialize file replacements
	// per machine before reading, including concurrent first reports. Take
	// locks in the same order across batches. Runtime additions stay atomic
	// in their own disjoint agent keys and need no snapshot.
	prior := make(map[string]usageSnapshot, len(windows))
	batch := &pgx.Batch{}
	for _, machine := range slices.Sorted(maps.Keys(windows)) {
		r := windows[machine]
		batch.Queue(`SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "usage:"+machine)
		batch.Queue(`SELECT extract(epoch FROM ts)::bigint, model, launcher, agent, dir,
			input, cache_write, cache_read, output, requests, directions
			FROM machine_usage WHERE machine_id = $1 AND step = 60 AND ts >= to_timestamp($2)
			AND ($3::bigint IS NULL OR ts <= to_timestamp($3)) AND agent = ANY($4) FOR UPDATE`,
			machine, r.from, usageWindowEnd(r.to), append(usagemeter.FileAgents(), "")).Query(func(rows pgx.Rows) error {
			entries := usageSnapshot{}
			for rows.Next() {
				var k usageIdentity
				var c usageCredit
				t := &c.total
				if err := rows.Scan(&k.minute, &k.model, &k.launcher, &k.agent, &k.dir,
					&t.Input, &t.CacheWrite, &t.CacheRead, &t.Output, &t.Requests, &c.parts); err != nil {
					return err
				}
				entries[k] = c
			}
			prior[machine] = entries
			return rows.Err()
		})
	}
	return prior, tx.SendBatch(ctx, batch).Close()
}

func usageWindowEnd(to int64) *int64 {
	if to == math.MaxInt64 {
		return nil
	}
	return &to
}

// A full report still removes stale keys. A change of launcher, model,
// agent or directory can move counts between keys in the same minute.
// Without keeping session identities we cannot identify which ones moved.
func (prior usageSnapshot) removeMissing(b *pgx.Batch, w UsageWrite) map[int64]bool {
	if w.ReplaceFrom.IsZero() {
		return nil
	}
	present := make(map[usageIdentity]bool, len(w.Buckets))
	for _, x := range w.Buckets {
		present[usageKeyOf(x)] = true
	}
	moved := make(map[int64]bool)
	for k := range prior {
		if k.minute < w.ReplaceFrom.Unix() || present[k] {
			continue
		}
		b.Queue(`DELETE FROM machine_usage WHERE machine_id = $1 AND ts = to_timestamp($2) AND step = 60
			AND model = $3 AND launcher = $4 AND agent = $5 AND dir = $6`, w.Machine, k.minute, k.model, k.launcher, k.agent, k.dir)
		// The session shards are the same minute key's decomposition; remove
		// them with the stale parent so a full replay never keeps ghosts.
		b.Queue(`DELETE FROM usage_session_shards WHERE machine_id = $1 AND ts = to_timestamp($2)
			AND model = $3 AND launcher = $4 AND agent = $5 AND dir = $6`,
			w.Machine, k.minute, k.model, k.launcher, k.agent, k.dir)
		delete(prior, k)
		moved[k.minute] = true
	}
	return moved
}

// reconcile keeps credited vectors, never a percentage. A whole-minute
// replay can fill a gap or credit growth only when one session accounts
// for the entire report. Ambiguous corrections must stay ambiguous even
// on the next identical full scan.
func (old usageCredit) reconcile(total devicewire.UsageTokens, incoming []devicewire.UsageAllocation, moved bool) []devicewire.UsageAllocation {
	unknown := func(t devicewire.UsageTokens) devicewire.UsageAllocation {
		return devicewire.UsageAllocation{
			UsageOwner:  devicewire.UsageOwner{DirectionID: devicewire.UsageUnassigned, Role: devicewire.UsageUnknown},
			UsageTokens: t, Locked: true,
		}
	}
	delta := total
	grew := delta.Take(old.total)
	if grew && len(incoming) == 0 && !moved {
		return old.parts // an older node has no new evidence, including for the unsplit delta
	}
	left := total
	var keep []devicewire.UsageAllocation
	var locked devicewire.UsageAllocation
	for _, p := range old.parts {
		if p.DirectionID == devicewire.UsageUnassigned {
			if p.Locked {
				locked = p
			}
			continue
		}
		if !left.Take(p.UsageTokens) {
			// The corrected counters cannot hold the original claims. There
			// is no evidence for choosing a losing owner or scaling a vector.
			return []devicewire.UsageAllocation{unknown(total)}
		}
		keep = append(keep, p)
	}
	if grew && locked.Locked && left.Take(locked.UsageTokens) {
		keep = append(keep, locked)
	}
	if left == (devicewire.UsageTokens{}) {
		if grew {
			return old.parts
		}
		return keep
	}
	next := unknown(left)
	if grew && !moved && len(incoming) == 1 && !incoming[0].Mixed && incoming[0].UsageTokens == total {
		next = incoming[0]
		next.UsageTokens = left
	}
	for i, p := range keep {
		if p.UsageOwner == next.UsageOwner {
			t := &keep[i].UsageTokens
			t.Input += left.Input
			t.CacheWrite += left.CacheWrite
			t.CacheRead += left.CacheRead
			t.Output += left.Output
			t.Requests += left.Requests
			keep[i].Locked = p.Locked || next.Locked
			return keep
		}
	}
	return append(keep, next)
}
