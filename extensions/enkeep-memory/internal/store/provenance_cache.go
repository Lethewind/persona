package store

import (
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// CurrentProvenanceCacheVersion is the independent provenance-cache version
// stored on State.ProvenanceCacheVersion (never mutates State.Version). When a
// state has ProvenanceCacheVersion < CurrentProvenanceCacheVersion,
// EnsureProvenanceCache clears and recomputes Entry.ObservedUserWeeks,
// Entry.ObservedSceneTypes, and MemberSummary once, then stamps
// ProvenanceCacheVersion so subsequent calls are strict zero-write no-ops.
const CurrentProvenanceCacheVersion = 1

// ProvenanceCacheReport summarizes one store provenance-cache recompute pass.
type ProvenanceCacheReport struct {
	Skipped            bool                   `json:"skipped,omitempty"`
	VersionFrom        int                    `json:"version_from"`
	VersionTo          int                    `json:"version_to"`
	EntriesScanned     int                    `json:"entries_scanned"`
	EntriesUpdated     int                    `json:"entries_updated"`
	WeeksRemoved       int                    `json:"weeks_removed"`
	ScenesRemoved      int                    `json:"scenes_removed"`
	SummariesRebuilt   int                    `json:"summaries_rebuilt"`
	SummariesScrubbed  int                    `json:"summaries_scrubbed"`
	OwnerQuotesDefault entry.OwnerQuoteCounts `json:"owner_quotes_default"`
	OwnerQuotesStrict  entry.OwnerQuoteCounts `json:"owner_quotes_strict"`
}

// EnsureProvenanceCache clears and recomputes Entry.ObservedUserWeeks,
// Entry.ObservedSceneTypes, and hot/cold MemberSummary when st.ProvenanceCacheVersion
// is behind CurrentProvenanceCacheVersion. It is strictly idempotent (zero work
// and zero mutations once stamped) and never modifies st.Version.
func EnsureProvenanceCache(st *State) ProvenanceCacheReport {
	return ensureProvenanceCache(st, false)
}

// RecomputeProvenanceCache forces a full clear-and-recompute of store
// provenance caches regardless of st.ProvenanceCacheVersion (for example right
// after a SeenSessions backfill mutates session classifications).
func RecomputeProvenanceCache(st *State) ProvenanceCacheReport {
	return ensureProvenanceCache(st, true)
}

// EnsureProvenanceCacheLocked is the CoW-safe Store method for online passes
// (call with the store lock held). It runs the one-shot clear-and-recompute
// through MutateEntry so published snapshots are never mutated in place.
func (s *Store) EnsureProvenanceCacheLocked() ProvenanceCacheReport {
	if s == nil || s.S == nil {
		return ProvenanceCacheReport{Skipped: true}
	}
	if s.S.ProvenanceCacheVersion >= CurrentProvenanceCacheVersion {
		return ProvenanceCacheReport{
			Skipped:     true,
			VersionFrom: s.S.ProvenanceCacheVersion,
			VersionTo:   s.S.ProvenanceCacheVersion,
		}
	}
	return ensureProvenanceCacheWithMutator(s.S, false, func(id string) *entry.Entry {
		return s.MutateEntry(id)
	})
}

func ensureProvenanceCache(st *State, force bool) ProvenanceCacheReport {
	return ensureProvenanceCacheWithMutator(st, force, nil)
}

func ensureProvenanceCacheWithMutator(st *State, force bool, mutate func(id string) *entry.Entry) ProvenanceCacheReport {
	var rep ProvenanceCacheReport
	if st == nil {
		rep.Skipped = true
		return rep
	}
	rep.VersionFrom = st.ProvenanceCacheVersion
	rep.VersionTo = st.ProvenanceCacheVersion
	if !force && st.ProvenanceCacheVersion >= CurrentProvenanceCacheVersion {
		rep.Skipped = true
		return rep
	}

	hints := st.QuoteHintLookup()
	ids := make([]string, 0, len(st.Entries))
	for id := range st.Entries {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	// Pass 1: clear and recompute ObservedUserWeeks and ObservedSceneTypes on every entry.
	hasSummary := false
	for _, id := range ids {
		e := st.Entries[id]
		if e == nil {
			continue
		}
		if st.HasMemberSummary(e) {
			hasSummary = true
		}
		rep.EntriesScanned++
		curWeeks, curScenes := st.EntryObservedProvenance(e)
		oldWeeks := slices.Clone(curWeeks)
		oldScenes := slices.Clone(curScenes)

		probe := &entry.Entry{}
		entry.AccumulateObservedProvenance(probe, st.EntryEvidence(e), hints)

		if !slices.Equal(oldWeeks, probe.ObservedUserWeeks) || !slices.Equal(oldScenes, probe.ObservedSceneTypes) {
			target := e
			if mutate != nil {
				target = mutate(id)
			}
			target.ObservedUserWeeks = probe.ObservedUserWeeks
			target.ObservedSceneTypes = probe.ObservedSceneTypes
			rep.EntriesUpdated++
			rep.WeeksRemoved += countRemovedStrings(oldWeeks, probe.ObservedUserWeeks)
			rep.ScenesRemoved += countRemovedStrings(oldScenes, probe.ObservedSceneTypes)
		}
	}

	// Pass 2: rebuild (when cold lookup is available or all members resolve) or
	// scrub MemberSummary so hot/cold summaries stay aligned with the unified predicate.
	if hasSummary {
		hot := make(map[string]bool, len(st.Entries))
		for id := range st.Entries {
			hot[id] = true
		}
		var lookupCache *EntryLookupCache
		if st.coldStore != nil {
			lookupCache = newSummaryEntryLookupCache(st)
			defer lookupCache.Close()
		}
		lookup := func(id string) *entry.Entry {
			if lookupCache != nil {
				return lookupCache.Lookup(id)
			}
			return st.Entries[id]
		}
		var allMerges []entry.PersonMerge
		mergesLoaded := false
		getAllMerges := func() []entry.PersonMerge {
			if !mergesLoaded {
				allMerges = mergePersonGroups(st.PersonMerges, graphPersonMerges(st))
				mergesLoaded = true
			}
			return allMerges
		}

		for _, id := range ids {
			e := st.Entries[id]
			if e == nil || !st.HasMemberSummary(e) {
				continue
			}
			if st.coldStore != nil || allSummaryMembersResolvable(lookup, e) {
				ms := buildEntryMemberSummaryWith(st, hot, e, getAllMerges, lookup)
				target := e
				if mutate != nil {
					target = mutate(id)
				}
				if ms != nil && !ms.IsEmpty() {
					internMemberSummary(ms)
					target.MemberSummary = ms
				} else {
					target.MemberSummary = nil
				}
				rep.SummariesRebuilt++
			} else {
				// Check/scrub against a target entry (CoW-safe when mutate != nil).
				target := e
				if mutate != nil {
					target = mutate(id)
				}
				if scrubMemberSummaryAutomated(st, target.MemberSummary) {
					rep.SummariesScrubbed++
				}
			}
		}
	}

	if st.ProvenanceCacheVersion < CurrentProvenanceCacheVersion {
		st.ProvenanceCacheVersion = CurrentProvenanceCacheVersion
	}
	rep.VersionTo = st.ProvenanceCacheVersion
	rep.OwnerQuotesDefault, rep.OwnerQuotesStrict = countStateOwnerQuotes(st, hints)
	return rep
}

func countRemovedStrings(before, after []string) int {
	if len(before) == 0 {
		return 0
	}
	keep := make(map[string]bool, len(after))
	for _, s := range after {
		keep[s] = true
	}
	removed := 0
	for _, s := range before {
		if !keep[s] {
			removed++
		}
	}
	return removed
}

func allSummaryMembersResolvable(lookup func(string) *entry.Entry, root *entry.Entry) bool {
	if root == nil {
		return false
	}
	for _, mid := range root.Members {
		if mid != "" && lookup(mid) == nil {
			return false
		}
	}
	for _, cid := range root.Counters {
		if cid != "" && lookup(cid) == nil {
			return false
		}
	}
	return true
}

func isAutomatedSummaryRef(st *State, ref string) bool {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return false
	}
	hint := st.QuoteHint(ref)
	ev := entry.Evidence{Ref: ref}
	if strings.HasPrefix(ref, "agents/") {
		ev.Source = entry.SrcAgent
	}
	return entry.IsAutomatedOwnerQuote(ev, hint, entry.ProfileDefault)
}

// scrubMemberSummaryAutomated removes polluted automated/dispatched refs from a
// detached MemberSummary when the cold store is not attached for a full rebuild
// (full recomputation of Ledger.Hydrate requires an attached coldStore).
func scrubMemberSummaryAutomated(st *State, ms *entry.MemberSummary) bool {
	if st == nil || ms == nil {
		return false
	}
	changed := false
	if ms.Ledger != nil && len(ms.Ledger.Leaves) > 0 {
		kept := make([]entry.MemberLeafEvent, 0, len(ms.Ledger.Leaves))
		for _, lf := range ms.Ledger.Leaves {
			if isAutomatedSummaryRef(st, lf.Ref) {
				changed = true
				continue
			}
			kept = append(kept, lf)
		}
		if len(kept) != len(ms.Ledger.Leaves) {
			ms.Ledger.Leaves = kept
		}
	}
	if ms.Overview != nil {
		if len(ms.Overview.Sources) > 0 {
			kept := make([]entry.MemberOverviewSource, 0, len(ms.Overview.Sources))
			for _, src := range ms.Overview.Sources {
				if isAutomatedSummaryRef(st, src.Ref) {
					changed = true
					continue
				}
				kept = append(kept, src)
			}
			if len(kept) != len(ms.Overview.Sources) {
				ms.Overview.Sources = kept
			}
		}
		if len(ms.Overview.CorrRefs) > 0 {
			kept := make([]string, 0, len(ms.Overview.CorrRefs))
			for _, rk := range ms.Overview.CorrRefs {
				ref := rk
				if at := strings.LastIndexByte(rk, '@'); at >= 0 {
					ref = rk[:at]
				}
				if isAutomatedSummaryRef(st, ref) {
					changed = true
					continue
				}
				kept = append(kept, rk)
			}
			if len(kept) != len(ms.Overview.CorrRefs) {
				ms.Overview.CorrRefs = kept
			}
		}
	}
	if len(ms.PortraitQuotes) > 0 {
		kept := make([]entry.MemberPortraitQuote, 0, len(ms.PortraitQuotes))
		for _, q := range ms.PortraitQuotes {
			if isAutomatedSummaryRef(st, q.Ref) {
				changed = true
				continue
			}
			kept = append(kept, q)
		}
		if len(kept) != len(ms.PortraitQuotes) {
			ms.PortraitQuotes = kept
		}
	}
	if ms.People != nil && len(ms.People.TailQuotes) > 0 {
		kept := make([]entry.Evidence, 0, len(ms.People.TailQuotes))
		for _, ev := range ms.People.TailQuotes {
			if entry.IsAutomatedOwnerQuote(ev, st.QuoteHint(ev.Ref), entry.ProfileDefault) {
				changed = true
				continue
			}
			kept = append(kept, ev)
		}
		if len(kept) != len(ms.People.TailQuotes) {
			ms.People.TailQuotes = kept
		}
	}
	return changed
}
