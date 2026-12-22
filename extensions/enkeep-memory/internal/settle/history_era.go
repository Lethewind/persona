package settle

import (
	"sort"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// History-era evidence isolation at settlement time. The history executor
// stamps every evidence row of the entries it produces with entry.EraHistory
// ("history"). Settlement of those
// records follows the SAME pure fuse/channel/time rules as the live lane, but
// the era gate additionally enforces:
//
//   - history evidence never changes the present value of a volatile core slot:
//     an existing live current stays exactly as adjudicated from non-history
//     records, and an empty volatile slot is NOT filled from history; the
//     history interval is retained in Decision.Historical;
//   - a stable slot whose present is empty MAY be filled by a channel-qualified
//     history group; the winner is promoted into Decision.Current with
//     CurrentValue.Era=entry.EraHistory and its Vt block carries the historical
//     date mark (the observation day stays on Evidence.Day);
//   - a stable slot already owned by live evidence keeps that present; the
//     history group is retained in Decision.Historical as a past interval;
//   - history-vs-history adjudication (fuse, disputes, closures, drops) runs
//     through the identical adjudicateSingle/adjudicateMulti path so re-settling
//     archived answers after a rule change stays zero-model and deterministic.
//
// The active-day and rule/trait frequency-promotion halves of history-era
// isolation live in the
// curate threshold/streaming predicates (internal/curate/thresholds.go and
// streaming_daily.go); the settler only owns slot adjudication here.

// recordHistoryEra reports whether a record is entirely history-era. The history
// executor stamps every evidence row of its records; a record with no evidence
// or any non-history row is treated as live so the gate never isolates a mixed
// or unstamped batch by accident.
func recordHistoryEra(rec Record) bool {
	if len(rec.Evs) == 0 {
		return false
	}
	for _, ev := range rec.Evs {
		if ev.Era != entry.EraHistory {
			return false
		}
	}
	return true
}

// partitionHistoryRecords splits the filtered candidate records into the live
// lane and the history lane, preserving input order in each partition.
func partitionHistoryRecords(recs []Record) (live, history []Record) {
	live = make([]Record, 0, len(recs))
	history = make([]Record, 0)
	for _, rec := range recs {
		if recordHistoryEra(rec) {
			history = append(history, rec)
		} else {
			live = append(live, rec)
		}
	}
	return live, history
}

// historicalFromCurrent projects an adjudicated history current view into the
// retained Historical bucket.
func historicalFromCurrent(cv CurrentValue) HistoricalValue {
	return HistoricalValue{
		Slot:      cv.Slot,
		Value:     cv.Value,
		RecordID:  cv.RecordID,
		Kind:      cv.Kind,
		Vt:        cloneValidTime(cv.Vt),
		Qual:      cv.Qual,
		Channel:   cv.Channel,
		Confirmed: cv.Confirmed,
		Era:       entry.EraHistory,
		Sources:   append([]EvidenceCoord(nil), cv.Sources...),
	}
}

// adjudicateHistoryEra runs the pure adjudication over history-era records and
// merges the result into d under the era promotion policy. It is called after
// the live-lane adjudication has already populated d.Current for this slot.
func adjudicateHistoryEra(d *Decision, slot string, spec SlotSpec, recs []Record, asOf string, aliases map[string]string) {
	if len(recs) == 0 {
		return
	}
	asOfTP := TimePoint(asOf)

	// Time-slice history records with the same Valid primitive as the live lane;
	// records whose interval is outside the AsOf window contribute no weight.
	liveRecs := make([]Record, 0, len(recs))
	for _, rec := range recs {
		if Valid(rec.Vt, asOfTP) {
			liveRecs = append(liveRecs, rec)
		}
	}
	groups := groupRecords(liveRecs, aliases)

	hd := Decision{
		Current:    []CurrentValue{},
		Closed:     []ClosedInterval{},
		Disputed:   []DisputedValue{},
		Dropped:    []DroppedRecord{},
		Historical: []HistoricalValue{},
	}
	if spec.IsSingle() {
		adjudicateSingle(slot, groups, &hd)
	} else {
		adjudicateMulti(slot, groups, &hd)
	}

	// History-vs-history closures, disputes and drops are real settlement
	// outcomes the executor applies to pilot entries; merge them unchanged.
	d.Closed = append(d.Closed, hd.Closed...)
	d.Disputed = append(d.Disputed, hd.Disputed...)
	d.Dropped = append(d.Dropped, hd.Dropped...)

	// Era promotion gate: the live adjudication already owns d.Current for this
	// slot when the daily lane has a present value. A stable slot with no live
	// current may receive the channel-qualified history fill (stamped with the
	// era and its historical Vt date); every other history current view is
	// retained as a Historical interval.
	stableEmptyFill := spec.Stability == StabilityStable && len(d.Current) == 0
	for _, cv := range hd.Current {
		cv.Era = entry.EraHistory
		if stableEmptyFill {
			d.Current = append(d.Current, cv)
		} else {
			d.Historical = append(d.Historical, historicalFromCurrent(cv))
		}
	}
}

// sortHistorical deterministically orders the Historical bucket so repeated
// settlement and replay produce byte-identical decisions.
func sortHistorical(h []HistoricalValue) {
	sort.Slice(h, func(i, j int) bool {
		if h[i].Slot != h[j].Slot {
			return h[i].Slot < h[j].Slot
		}
		if h[i].Value != h[j].Value {
			return h[i].Value < h[j].Value
		}
		return h[i].RecordID < h[j].RecordID
	})
}
