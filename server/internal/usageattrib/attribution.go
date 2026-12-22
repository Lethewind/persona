package usageattrib

import (
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/usageattribwire"
)

// Deduplicate collapses the source universe to one fact per stable identity.
//
// Rules (contract §2 / §7 case 6):
//   - An explicit MirrorOf record is dropped when its canonical key is present;
//     mirrors never add tokens (Magpie verification only).
//   - Otherwise records sharing the same non-empty DedupKey are one fact. The
//     observation with the largest non-zero totals wins (same semantics as the
//     linked-session reconciliation in #31483), with the richest evidence
//     breaking ties. This keeps fork/batch order independent.
//   - Records without a DedupKey are never collapsed: the caller guarantees a
//     stable key or passes distinct facts.
func Deduplicate(records []Record) ([]Record, DedupStats) {
	stats := DedupStats{Input: len(records), RemovedBySource: map[string]int{}}
	if len(records) == 0 {
		return nil, stats
	}

	// Fast path: when no record carries MirrorOf or DedupKey (all stored
	// usage_bucket and usage_session_shard rows), nothing can collapse and we
	// avoid allocating two large hash maps.
	needsDedup := false
	for i := range records {
		if records[i].MirrorOf != "" || records[i].DedupKey != "" {
			needsDedup = true
			break
		}
	}
	if !needsDedup {
		kept := make([]Record, len(records))
		copy(kept, records)
		return kept, stats
	}

	byKey := make(map[string]int, len(records))
	kept := make([]Record, 0, len(records))

	drop := func(r Record) {
		stats.Removed++
		stats.RemovedBySource[r.Source]++
	}

	// First pass: index canonical keys that have a non-mirror observation.
	canonical := make(map[string]bool)
	for _, r := range records {
		if r.MirrorOf != "" {
			canonical[r.MirrorOf] = true
		} else if r.DedupKey != "" {
			canonical[r.DedupKey] = true
		}
	}

	for _, r := range records {
		if r.MirrorOf != "" {
			// A mirror is removed only if its canonical fact is present; an
			// orphan mirror still counts as a source fact (it is the only
			// evidence) but is flagged by the caller through its source.
			if canonical[r.MirrorOf] {
				drop(r)
				continue
			}
			// Orphan mirror: treat its own key as canonical identity.
			key := r.DedupKey
			if key == "" {
				key = "mirror:" + r.Source + ":" + string(r.RequestID)
			}
			merge(key, r, &kept, byKey)
			continue
		}
		if r.DedupKey == "" {
			kept = append(kept, r)
			continue
		}
		merge(r.DedupKey, r, &kept, byKey)
	}

	stats.Removed = stats.Input - len(kept)
	return kept, stats
}

// merge folds r into the slot for key, keeping the strongest observation.
func merge(key string, r Record, kept *[]Record, index map[string]int) {
	if i, ok := index[key]; ok {
		cur := (*kept)[i]
		if stronger(r, cur) {
			(*kept)[i] = r
		}
		return
	}
	index[key] = len(*kept)
	*kept = append(*kept, r)
}

// stronger reports whether candidate r should replace current c. Largest
// observed totals win; evidence richness and non-empty identities break ties.
func stronger(r, c Record) bool {
	rt, ct := r.Tokens.Total(), c.Tokens.Total()
	if rt != ct {
		return rt > ct
	}
	if r.Tokens.Requests != c.Tokens.Requests {
		return r.Tokens.Requests > c.Tokens.Requests
	}
	return evidenceRank(r.Evidence) > evidenceRank(c.Evidence)
}

func evidenceRank(e Evidence) int {
	switch e {
	case EvidenceHeader:
		return 3
	case EvidenceUsageEvent:
		return 2
	case EvidenceNone:
		return 1
	default:
		return 0
	}
}

// Attribute assigns every deduplicated record to at most one todo.
//
// Matching: a record can bind only when machine and session are known and the
// start instant lies in a binding interval for that (machine, session). When
// several distinct todos match it is multi_binding and the record is never
// split. Summary-only records are unattributed regardless of interval overlap.
// A session/time match without request-level association evidence is
// missing_evidence (the interval proves the task window, not this request).
// bindingIndex narrows the candidate bindings for a record without an O(R*B)
// scan. Session shards look up by (machine,session); machine-time fallbacks use
// a per-machine sweep-line interval index that answers 0 / 1 / >=2 distinct
// todo membership in O(log B) time with zero per-record heap allocations.
type sessionKey struct {
	machine usageattribwire.MachineID
	session usageattribwire.SessionID
}

type intervalSeg struct {
	start      time.Time
	matched    bool
	candidates []usageattribwire.TodoID // immutable slice of len 0, 1, or 2 (sorted distinct)
}

type intervalIndex struct {
	built bool
	segs  []intervalSeg
}

type machineIndex struct {
	raw      []Binding
	contains intervalIndex
}

type bindingIndex struct {
	bySession map[sessionKey][]Binding
	byMachine map[usageattribwire.MachineID]*machineIndex
}

func newBindingIndex(bindings []Binding) bindingIndex {
	idx := bindingIndex{
		bySession: make(map[sessionKey][]Binding, len(bindings)),
		byMachine: make(map[usageattribwire.MachineID]*machineIndex),
	}
	for _, b := range bindings {
		m := idx.byMachine[b.MachineID]
		if m == nil {
			m = &machineIndex{}
			idx.byMachine[b.MachineID] = m
		}
		m.raw = append(m.raw, b)
		if b.SessionID != "" {
			k := sessionKey{machine: b.MachineID, session: b.SessionID}
			idx.bySession[k] = append(idx.bySession[k], b)
		}
	}
	return idx
}

func (idx *bindingIndex) sessionBindings(machine usageattribwire.MachineID, session usageattribwire.SessionID) []Binding {
	return idx.bySession[sessionKey{machine: machine, session: session}]
}

func (idx *bindingIndex) machineContains(machine usageattribwire.MachineID, t time.Time) (bool, []usageattribwire.TodoID) {
	m := idx.byMachine[machine]
	if m == nil {
		return false, nil
	}
	if !m.contains.built {
		m.contains = buildIntervalIndex(m.raw)
	}
	return m.contains.lookup(t)
}

type sweepEvent struct {
	at    time.Time
	delta int8 // +1 start, -1 end
	todo  usageattribwire.TodoID
}

// buildIntervalIndex compresses a machine's bindings into disjoint elementary
// time segments recording whether any binding covers the segment and up to two
// distinct sorted TodoIDs (sufficient to distinguish no_binding from
// missing_evidence with candidate coverage on sessionless buckets).
func buildIntervalIndex(bindings []Binding) intervalIndex {
	events := make([]sweepEvent, 0, len(bindings)*2)
	for _, b := range bindings {
		start := b.Start.Round(0)
		if !b.End.IsZero() {
			end := b.End.Round(0)
			if !start.Before(end) {
				continue
			}
			events = append(events,
				sweepEvent{at: start, delta: 1, todo: b.TodoID},
				sweepEvent{at: end, delta: -1, todo: b.TodoID},
			)
		} else {
			events = append(events, sweepEvent{at: start, delta: 1, todo: b.TodoID})
		}
	}
	if len(events) == 0 {
		return intervalIndex{built: true}
	}
	sort.Slice(events, func(i, j int) bool {
		if !events[i].at.Equal(events[j].at) {
			return events[i].at.Before(events[j].at)
		}
		if events[i].delta != events[j].delta {
			return events[i].delta < events[j].delta
		}
		return events[i].todo < events[j].todo
	})

	activeTotal := 0
	activeCounts := make(map[usageattribwire.TodoID]int)
	activePos := make(map[usageattribwire.TodoID]int)
	activeList := make([]usageattribwire.TodoID, 0, 16)
	segs := make([]intervalSeg, 0, 16)

	for i := 0; i < len(events); {
		curAt := events[i].at
		for ; i < len(events) && events[i].at.Equal(curAt); i++ {
			ev := events[i]
			if ev.delta > 0 {
				activeTotal++
				if ev.todo != "" {
					if activeCounts[ev.todo] == 0 {
						activePos[ev.todo] = len(activeList)
						activeList = append(activeList, ev.todo)
					}
					activeCounts[ev.todo]++
				}
			} else {
				activeTotal--
				if ev.todo != "" {
					activeCounts[ev.todo]--
					if activeCounts[ev.todo] == 0 {
						pos := activePos[ev.todo]
						last := activeList[len(activeList)-1]
						activeList[pos] = last
						activePos[last] = pos
						activeList = activeList[:len(activeList)-1]
						delete(activePos, ev.todo)
					}
				}
			}
		}

		matched := activeTotal > 0
		var nCands int
		var c0, c1 usageattribwire.TodoID
		switch {
		case len(activeList) == 1:
			nCands = 1
			c0 = activeList[0]
		case len(activeList) >= 2:
			nCands = 2
			c0, c1 = activeList[0], activeList[1]
			if c1 < c0 {
				c0, c1 = c1, c0
			}
		}

		if len(segs) == 0 {
			if !matched {
				continue
			}
		} else {
			prev := segs[len(segs)-1]
			if prev.matched == matched && sameTwoCands(prev.candidates, c0, c1, nCands) {
				continue
			}
		}

		var cands []usageattribwire.TodoID
		if nCands == 1 {
			cands = []usageattribwire.TodoID{c0}
		} else if nCands == 2 {
			cands = []usageattribwire.TodoID{c0, c1}
		}
		segs = append(segs, intervalSeg{start: curAt, matched: matched, candidates: cands})
	}
	return intervalIndex{built: true, segs: segs}
}

func sameTwoCands(prev []usageattribwire.TodoID, c0, c1 usageattribwire.TodoID, n int) bool {
	if len(prev) != n {
		return false
	}
	if n == 0 {
		return true
	}
	if prev[0] != c0 {
		return false
	}
	return n == 1 || prev[1] == c1
}

func (ix *intervalIndex) lookup(t time.Time) (bool, []usageattribwire.TodoID) {
	if len(ix.segs) == 0 {
		return false, nil
	}
	tw := t.Round(0)
	pos := sort.Search(len(ix.segs), func(i int) bool {
		return ix.segs[i].start.After(tw)
	})
	if pos == 0 {
		return false, nil
	}
	seg := ix.segs[pos-1]
	return seg.matched, seg.candidates
}

func Attribute(records []Record, bindings []Binding) []Result {
	idx := newBindingIndex(bindings)
	out := make([]Result, len(records))
	for i := range records {
		out[i] = attributeOne(records[i], &idx)
	}
	return out
}

func attributeOne(r Record, idx *bindingIndex) Result {
	res := Result{Record: r}

	if r.SummaryOnly {
		res.Reason = ReasonSummaryOnly
		return res
	}

	if r.MachineID == "" {
		res.Reason = ReasonNoBinding
		return res
	}

	// Explicit source verdict: the record is known to sit in a task window but
	// its correlation receipt is absent (native AGY). Never attribute, even if a
	// unique machine/time interval exists.
	if r.MissingEvidence {
		res.Reason = ReasonMissingEvidence
		return res
	}

	// Level 1: session + interval match when a session identity exists. Minute
	// shards additionally require the binding to cover the whole minute
	// [Start, Start+60s) (batch 11), so a link that begins/ends mid-minute does
	// not claim the whole shard.
	if r.SessionID != "" {
		sessionBindings := idx.sessionBindings(r.MachineID, r.SessionID)
		var matched bool
		var firstMatch Binding
		var firstTodo, secondTodo usageattribwire.TodoID
		for _, b := range sessionBindings {
			if r.WholeMinute {
				if !b.CoversMinute(r.Start) {
					continue
				}
			} else if !b.Contains(r.Start) {
				continue
			}
			if !matched {
				matched = true
				firstMatch = b
			}
			if b.TodoID != "" {
				if firstTodo == "" {
					firstTodo = b.TodoID
				} else if b.TodoID != firstTodo {
					secondTodo = b.TodoID
					break
				}
			}
		}
		if matched {
			if secondTodo != "" {
				a, b := firstTodo, secondTodo
				if b < a {
					a, b = b, a
				}
				res.Reason = ReasonMultiBinding
				res.Candidates = []usageattribwire.TodoID{a, b}
				return res
			}
			res.Reason = ReasonAttributed
			res.TodoID = firstMatch.TodoID
			res.Attempt = firstMatch.AttemptOrdinal
			res.MatchLevel = MatchSession
			if r.RequestID != "" {
				res.MatchLevel = MatchRequest
			}
			return res
		}
		// A session shard whose minute is not wholly covered must NEVER consult
		// other sessions on the same machine. Check only whether THIS
		// (machine, session)'s bindings partially overlap [Start, Start+60s):
		//   - 0 overlapping bindings (main chat, supervisor, unbound session) -> no_binding
		//   - 1 overlapping todo (mid-minute bind/release) -> missing_evidence
		//   - >=2 distinct overlapping todos on this session -> multi_binding
		if r.WholeMinute {
			var overlapMatched bool
			var ovFirst, ovSecond usageattribwire.TodoID
			for _, b := range sessionBindings {
				if !overlapsMinute(b, r.Start) {
					continue
				}
				overlapMatched = true
				if b.TodoID != "" {
					if ovFirst == "" {
						ovFirst = b.TodoID
					} else if b.TodoID != ovFirst {
						ovSecond = b.TodoID
						break
					}
				}
			}
			if !overlapMatched {
				res.Reason = ReasonNoBinding
				return res
			}
			if ovSecond != "" {
				a, b := ovFirst, ovSecond
				if b < a {
					a, b = b, a
				}
				res.Reason = ReasonMultiBinding
				res.Candidates = []usageattribwire.TodoID{a, b}
				return res
			}
			res.Reason = ReasonMissingEvidence
			if ovFirst != "" {
				res.Candidates = []usageattribwire.TodoID{ovFirst}
			}
			return res
		}
		// Known session at a point instant with no binding on this session:
		// unbound session, never attribute or mislabel via other sessions.
		res.Reason = ReasonNoBinding
		return res
	}

	// No session identity: an aggregated machine/time bucket (the stored
	// machine_usage rows carry no session column) can never be deterministically
	// attributed to one task — even when one or more tasks ran on the machine,
	// the record itself lacks session correlation evidence rather than proving a
	// single session was bound to multiple tasks:
	//   - no machine/time binding at all -> no_binding
	//   - >=1 candidate on machine/time  -> missing_evidence (keep candidates
	//     and MatchMachineTime for coverage reporting; never multi_binding)
	m, cands := idx.machineContains(r.MachineID, r.Start)
	if !m {
		res.Reason = ReasonNoBinding
		return res
	}
	res.Reason = ReasonMissingEvidence
	res.Candidates = cands
	res.MatchLevel = MatchMachineTime
	return res
}

// overlapsMinute reports whether half-open binding [b.Start, b.End) intersects
// half-open minute [minute, minute+60s). Empty/inverted bindings never overlap.
func overlapsMinute(b Binding, minute time.Time) bool {
	if !b.End.IsZero() && !b.Start.Before(b.End) {
		return false
	}
	minuteEnd := minute.Add(time.Minute)
	if !b.Start.Before(minuteEnd) {
		return false
	}
	if !b.End.IsZero() && !b.End.After(minute) {
		return false
	}
	return true
}

// Reconcile builds the partition from attribution results. Every result is
// counted exactly once: attributed records in Attributed, the rest in the
// reason buckets. The source total is the sum of all deduplicated records.
func Reconcile(results []Result) Reconciliation {
	var src, attr Tokens
	reasonOrder := []Reason{ReasonNoBinding, ReasonMultiBinding, ReasonSummaryOnly, ReasonMissingEvidence}
	reasons := map[Reason]*ReasonPartition{}
	for _, rsn := range reasonOrder {
		reasons[rsn] = &ReasonPartition{Reason: rsn}
	}

	for _, res := range results {
		src.Add(res.Record.Tokens)
		if res.Reason == ReasonAttributed {
			attr.Add(res.Record.Tokens)
			continue
		}
		p := reasons[res.Reason]
		if p == nil {
			// Defensive: an unknown reason must not silently vanish.
			p = &ReasonPartition{Reason: res.Reason}
			reasons[res.Reason] = p
			reasonOrder = append(reasonOrder, res.Reason)
		}
		p.Requests++
		p.Tokens.Add(res.Record.Tokens)
	}

	unattr := Tokens{}
	var parts []ReasonPartition
	for _, rsn := range reasonOrder {
		p := reasons[rsn]
		if p == nil {
			continue
		}
		unattr.Add(p.Tokens)
		parts = append(parts, *p)
	}

	types := []struct {
		name string
		get  func(Tokens) int64
	}{
		{"in", func(t Tokens) int64 { return t.In }},
		{"cache_read", func(t Tokens) int64 { return t.CacheRead }},
		{"cache_write", func(t Tokens) int64 { return t.CacheWrite }},
		{"out", func(t Tokens) int64 { return t.Out }},
	}
	out := Reconciliation{Reasons: parts}
	ok := true
	for _, ty := range types {
		st, at, ut := ty.get(src), ty.get(attr), ty.get(unattr)
		diff := st - at - ut
		if diff != 0 {
			ok = false
		}
		out.ByType = append(out.ByType, TypePartition{
			TokenType: ty.name, SourceTotal: st, Attributed: at, Unattributed: ut, Diff: diff,
		})
	}
	out.Reconciled = ok
	return out
}
