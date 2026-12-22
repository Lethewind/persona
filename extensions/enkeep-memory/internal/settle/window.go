package settle

import (
	"sort"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// primaryLine returns the evidence row with the largest line number N (the
// latest line in the unit's day); ties keep the last row. It is the coordinate
// used for window grouping and ordering.
func primaryLine(rec Record) (entry.Evidence, bool) {
	if len(rec.Evs) == 0 {
		return entry.Evidence{}, false
	}
	best := rec.Evs[0]
	for _, ev := range rec.Evs[1:] {
		if ev.N >= best.N {
			best = ev
		}
	}
	return best, true
}

// windowKey identifies one "same unit, same day, same speaker, same slot"
// recast chain inside an extraction window. Day is part of the key: one
// long-lived chat unit (same Ref) spans many days, and normal cross-day
// evolution must not be folded as an in-window recast.
type windowKey struct {
	slot string
	ref  string
	day  string
	who  string
}

// collapseWindowRecasts implements deterministic in-window final-word
// normalization: when the same speaker recasts the same slot inside one
// unit on the same day (same evidence Ref and Day), only the record anchored
// on the latest line number survives; earlier recast records are folded away
// without becoming disputes. Records without evidence rows are always kept.
// Output preserves input order among the kept winners, which keeps settlement
// deterministic.
//
// The extraction prompt is still expected to emit only the final wording; this
// is the deterministic backstop the plan requires at the settlement boundary.
func collapseWindowRecasts(recs []Record) []Record {
	winner := make(map[windowKey]int)
	for i, rec := range recs {
		ev, ok := primaryLine(rec)
		if !ok {
			continue
		}
		k := windowKey{slot: CanonicalSlotKey(rec.Slot), ref: ev.Ref, day: ev.Day, who: ev.Who}
		cur, exists := winner[k]
		if !exists {
			winner[k] = i
			continue
		}
		curEv, _ := primaryLine(recs[cur])
		if ev.N > curEv.N || (ev.N == curEv.N && i > cur) {
			winner[k] = i
		}
	}
	keep := make(map[int]bool, len(winner))
	for _, idx := range winner {
		keep[idx] = true
	}
	out := make([]Record, 0, len(recs))
	for i, rec := range recs {
		if len(rec.Evs) == 0 || keep[i] {
			out = append(out, rec)
		}
	}
	return out
}

// coordKey is the evidence-coordinate tombstone key (ref, day, n).
type coordKey struct {
	ref string
	day string
	n   int
}

func coordOf(ev entry.Evidence) coordKey {
	return coordKey{ref: ev.Ref, day: ev.Day, n: ev.N}
}

// sortedCoords returns the distinct evidence coordinates of a group in a
// deterministic order (source/ref/day/n), deduplicated.
func sortedCoords(rows []rowClaim) []EvidenceCoord {
	seen := make(map[EvidenceCoord]bool)
	coords := make([]EvidenceCoord, 0, len(rows))
	for _, rc := range rows {
		c := EvidenceCoord{Source: rc.ev.Source, Ref: rc.ev.Ref, Day: rc.ev.Day, N: rc.ev.N}
		if !seen[c] {
			seen[c] = true
			coords = append(coords, c)
		}
	}
	sort.Slice(coords, func(i, j int) bool {
		if coords[i].Ref != coords[j].Ref {
			return coords[i].Ref < coords[j].Ref
		}
		if coords[i].Day != coords[j].Day {
			return coords[i].Day < coords[j].Day
		}
		if coords[i].N != coords[j].N {
			return coords[i].N < coords[j].N
		}
		return coords[i].Source < coords[j].Source
	})
	return coords
}
