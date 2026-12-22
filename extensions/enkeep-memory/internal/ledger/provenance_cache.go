package ledger

import (
	"slices"
	"sort"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// CurrentProvenanceCacheVersion is the independent ledger provenance-cache
// version stored on ledger.State.ProvenanceCacheVersion (never mutates State.Version).
const CurrentProvenanceCacheVersion = 1

// ProvenanceCacheReport summarizes one ledger provenance-cache recompute pass.
type ProvenanceCacheReport struct {
	Skipped               bool `json:"skipped,omitempty"`
	VersionFrom           int  `json:"version_from"`
	VersionTo             int  `json:"version_to"`
	RulesScanned          int  `json:"rules_scanned"`
	RulesUpdated          int  `json:"rules_updated"`
	HydratedWeeksRemoved  int  `json:"hydrated_weeks_removed"`
	HydratedScenesRemoved int  `json:"hydrated_scenes_removed"`
	PromotionBasesUpdated int  `json:"promotion_bases_updated"`
}

// EnsureProvenanceCache clears and recomputes HydratedWeeks, HydratedSceneTypes,
// and PromotionBasis provenance fields across all rules in ls when
// ls.ProvenanceCacheVersion is behind CurrentProvenanceCacheVersion. It is
// strictly idempotent (zero work once stamped) and never mutates ls.Version.
func EnsureProvenanceCache(ls *State, st *store.State) ProvenanceCacheReport {
	return ensureProvenanceCache(ls, st, false)
}

// RecomputeProvenanceCache forces a full clear-and-recompute of ledger
// provenance caches regardless of ls.ProvenanceCacheVersion (used after a
// SeenSessions backfill changes session classifications).
func RecomputeProvenanceCache(ls *State, st *store.State) ProvenanceCacheReport {
	return ensureProvenanceCache(ls, st, true)
}

func ensureProvenanceCache(ls *State, st *store.State, force bool) ProvenanceCacheReport {
	var rep ProvenanceCacheReport
	if ls == nil {
		rep.Skipped = true
		return rep
	}
	rep.VersionFrom = ls.ProvenanceCacheVersion
	rep.VersionTo = ls.ProvenanceCacheVersion
	if !force && ls.ProvenanceCacheVersion >= CurrentProvenanceCacheVersion {
		rep.Skipped = true
		return rep
	}

	ids := make([]string, 0, len(ls.Rules))
	for id := range ls.Rules {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	var backingIdx *backingEntryIndex
	var idxBatch *exportBatchCtx
	if st != nil {
		idxBatch = newIndexOnlyBatchCtx(ls, st, "", DefaultPolicy())
		backingIdx = idxBatch.backingIdx
	}

	for _, id := range ids {
		r := ls.Rules[id]
		if r == nil {
			continue
		}
		rep.RulesScanned++
		oldWeeks := slices.Clone(r.HydratedWeeks)
		oldScenes := slices.Clone(r.HydratedSceneTypes)
		var oldPB *PromotionBasis
		if r.PromotionBasis != nil {
			cp := *r.PromotionBasis
			cp.SceneTypes = slices.Clone(r.PromotionBasis.SceneTypes)
			cp.QuoteIDs = slices.Clone(r.PromotionBasis.QuoteIDs)
			oldPB = &cp
		}

		// Clear stale/polluted caches before re-hydrating from st so polluted
		// automated weeks or scene types can never survive via union merge.
		r.HydratedWeeks = nil
		r.HydratedSceneTypes = nil
		r.PromotionBasis = nil

		if st != nil {
			hydrateRuleWithIndex(r, st, backingIdx)
		}

		pbChanged := false
		if oldPB != nil {
			rebuilt := &PromotionBasis{Method: oldPB.Method}
			if st != nil && len(backingEntriesForRuleWithIndex(r, st, backingIdx)) > 0 {
				if len(r.BoundClasses) > 0 {
					v07 := CollectRuleProvenanceV07(r, st)
					rebuilt.ISOWeeks = len(v07.UserWeeks)
					rebuilt.SceneTypes = slices.Clone(v07.SceneTypes)
					rebuilt.QuoteIDs = slices.Clone(v07.QuoteIDs)
				} else {
					prov := collectRuleProvenanceWith(r, st, idxBatch)
					rebuilt.ISOWeeks = len(prov.UserWeeks)
					rebuilt.SceneTypes = slices.Clone(prov.SceneTypes)
					rebuilt.QuoteIDs = slices.Clone(prov.QuoteIDs)
				}
			} else {
				rebuilt.ISOWeeks = len(r.HydratedWeeks)
				rebuilt.SceneTypes = slices.Clone(r.HydratedSceneTypes)
				rebuilt.QuoteIDs = slices.Clone(oldPB.QuoteIDs)
			}
			r.PromotionBasis = rebuilt
			if oldPB.ISOWeeks != rebuilt.ISOWeeks ||
				!slices.Equal(oldPB.SceneTypes, rebuilt.SceneTypes) ||
				!slices.Equal(oldPB.QuoteIDs, rebuilt.QuoteIDs) {
				pbChanged = true
				rep.PromotionBasesUpdated++
			}
		}

		if !slices.Equal(oldWeeks, r.HydratedWeeks) || !slices.Equal(oldScenes, r.HydratedSceneTypes) || pbChanged {
			rep.RulesUpdated++
			rep.HydratedWeeksRemoved += countRemoved(oldWeeks, r.HydratedWeeks)
			rep.HydratedScenesRemoved += countRemoved(oldScenes, r.HydratedSceneTypes)
		}
	}

	if ls.ProvenanceCacheVersion < CurrentProvenanceCacheVersion {
		ls.ProvenanceCacheVersion = CurrentProvenanceCacheVersion
	}
	rep.VersionTo = ls.ProvenanceCacheVersion
	return rep
}

func countRemoved(before, after []string) int {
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
