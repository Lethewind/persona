package overview

import (
	"log"
	"slices"
	"sort"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// RefreshOptions controls applicability_merge and claims_read handling during
// RefreshWithOptions.
type RefreshOptions struct {
	ApplicabilityMerge string
	ClaimsRead         string
	// StateDir receives the periodic sidecars (on) and the shadow snapshot
	// (shadow); empty writes nothing.
	StateDir string
	Logf     func(format string, args ...any)
}

// Refresh is L3: on a new snapshot of the curated state, every pattern is counted again from what is still there, with
// no model. A used pattern whose evidence the user marked wrong, deleted or had forgotten no longer passes the gate:
// it leaves the exits at once (a candidate, the lifecycle it had kept in Withdrawn), and comes back if the evidence
// does (restored). A pattern left with no evidence is retired. It says whether anything changed; a snapshot that
// changes nothing for the patterns writes nothing.
func Refresh(st *store.State, s *State, now time.Time) bool {
	return RefreshWithOptions(st, s, now, RefreshOptions{})
}

// RefreshWithOptions runs L3 refresh under the requested applicability_merge
// mode. Off runs the legacy refresh unchanged. Shadow runs it too and appends a
// snapshot of what the tightened gate would flag. On keeps the legacy refresh for
// used and withdrawn patterns (recount, withdraw, restore, retire on gone
// evidence) with categories and source space that may only narrow, and writes a
// suggestion when such a pattern passes the old gate but not the tightened one;
// candidates take the tightened gate and are not promoted. An on from the
// environment runs as shadow; on is reached only by passing the constant.
func RefreshWithOptions(st *store.State, s *State, now time.Time, opts RefreshOptions) bool {
	if st != nil && st.HasLazyEvidence() {
		defer st.AcquireEvidenceTransient()()
		prefetchPatternEvidence(st, s)
	}
	mode := resolveApplicabilityMerge(opts.ApplicabilityMerge)
	claimsMode := resolveClaimsRead(opts.ClaimsRead)
	if mode == ApplicabilityMergeOn {
		return refreshScoped(st, s, now, opts)
	}
	var startUsed map[string]bool
	var sx *overviewShadow
	if mode == ApplicabilityMergeShadow {
		startUsed, sx = usedSet(s), newOverviewShadow(s)
	} else if claimsMode != curate.ClaimsReadOff {
		startUsed = usedSet(s)
	}
	changed := false
	var dead []string
	for _, p := range s.Patterns {
		for _, id := range append(slices.Clone(p.EvidenceIDs), p.CounterIDs...) {
			if !usable(st, st.Entries[id]) && !slices.Contains(dead, id) {
				dead = append(dead, id)
			}
		}
	}
	sort.Strings(dead)
	for _, p := range s.Sorted(nil) {
		if p.Lifecycle == Retired {
			continue
		}
		before := *p
		before.EvidenceIDs = slices.Clone(p.EvidenceIDs)
		before.CounterIDs = slices.Clone(p.CounterIDs)
		recount(st, p, "")
		switch {
		case gone(st, p):
			if p.HardSource == HardSourceNone {
				p.Lifecycle, p.Reason, p.Withdrawn = Retired, "its evidence is gone", ""
			} else {
				log.Print(entry.FormatHardAuditLog(entry.HardAuditEvent{
					Layer:      "overview",
					ID:         p.ID,
					Op:         "hard_guard_blocked",
					From:       p.Lifecycle,
					To:         Retired,
					HardBefore: p.Hard,
					HardAfter:  p.Hard,
					Reason:     hardGoneAuditReason(st, p),
				}))
			}
		case p.HardSource != HardSourceNone && GoneByUser(st, p):
			log.Print(entry.FormatHardAuditLog(entry.HardAuditEvent{
				Layer:      "overview",
				ID:         p.ID,
				Op:         "hard_guard_blocked",
				From:       p.Lifecycle,
				To:         Retired,
				HardBefore: p.Hard,
				HardAfter:  p.Hard,
				Reason:     "evidence_user_deleted_needs_review",
			}))
		case p.Used() && p.Gate != "":
			if p.HardSource == HardSourceNone {
				p.Withdrawn, p.Lifecycle, p.Reason = p.Lifecycle, Candidate, "evidence withdrawn: "+p.Gate
			}
		case p.Withdrawn != "" && p.Gate == "" && p.Lifecycle == Candidate:
			p.Lifecycle, p.Withdrawn, p.Reason = p.Withdrawn, "", "evidence restored"
		}
		if !samePattern(&before, p) {
			p.UpdatedAt = stamp(now)
			changed = true
		}
	}
	if !slices.Equal(dead, s.Dead) {
		s.Dead = dead
		changed = true
	}
	if changed {
		s.Refreshed = stamp(now)
	}
	if sx != nil || claimsMode != curate.ClaimsReadOff {
		lookupCache := store.NewEntryLookupCache(st)
		defer lookupCache.Close()
		effClaims, claimsSrc := loadOverviewClaimsSourceWithLookup(st, opts.StateDir, claimsMode, opts.Logf, lookupCache.Func())
		if sx != nil || effClaims != curate.ClaimsReadOff {
			snap := shadowSnapshotWithClaims(st, s, startUsed, sx, "overview_refresh", "", stamp(now), "", mode, effClaims, claimsSrc)
			if err := writeOverviewShadow(opts.StateDir, snap, true); err != nil && opts.Logf != nil {
				opts.Logf("enkeep-memory: overview: shadow snapshot: %v", err)
			}
		}
	}
	return changed
}

// refreshScoped is the refresh under on. Used and withdrawn patterns keep the
// legacy maintenance (merges followed first, then gone, withdraw and restore on
// the old gate); the tightened gate only writes suggestions for them and never
// goes into their Gate. Candidates take the tightened gate, merges followed
// before gone; they are never promoted here (the weekly and monthly
// counter-example review does that) and get no suggestion.
func refreshScoped(st *store.State, s *State, now time.Time, opts RefreshOptions) bool {
	r := &Runner{StateDir: opts.StateDir, Logf: opts.Logf, ApplicabilityMerge: ApplicabilityMergeOn, ClaimsRead: opts.ClaimsRead}
	claimsMode := r.claimsReadMode()
	var lookupCache *store.EntryLookupCache
	if claimsMode != curate.ClaimsReadOff {
		lookupCache = store.NewEntryLookupCache(st)
		defer lookupCache.Close()
	}
	// Func is nil-safe, so the off path does not allocate a pass-scoped
	// cold-entry cache; loading stops before a claims source needs the lookup.
	claimsMode, claimsSrc := loadOverviewClaimsSourceWithLookup(st, opts.StateDir, claimsMode, opts.Logf, lookupCache.Func())
	var startUsed map[string]bool
	if claimsMode != curate.ClaimsReadOff {
		startUsed = usedSet(s)
	}
	day := stampDay(now)
	changed := false
	var dead []string
	for _, p := range s.Patterns {
		for _, id := range append(slices.Clone(p.EvidenceIDs), p.CounterIDs...) {
			if !usable(st, st.Entries[id]) && !slices.Contains(dead, id) {
				dead = append(dead, id)
			}
		}
	}
	sort.Strings(dead)
	for _, p := range s.Sorted(nil) {
		if p.Lifecycle == Retired {
			continue
		}
		before := *p
		before.EvidenceIDs = slices.Clone(p.EvidenceIDs)
		before.CounterIDs = slices.Clone(p.CounterIDs)
		if isStock(p) {
			widened := recountLegacyOn(st, p, "")
			switch {
			case gone(st, p):
				if p.HardSource == HardSourceNone {
					p.Lifecycle, p.Reason, p.Withdrawn = Retired, "its evidence is gone", ""
				} else {
					log.Print(entry.FormatHardAuditLog(entry.HardAuditEvent{
						Layer:      "overview",
						ID:         p.ID,
						Op:         "hard_guard_blocked",
						From:       p.Lifecycle,
						To:         Retired,
						HardBefore: p.Hard,
						HardAfter:  p.Hard,
						Reason:     hardGoneAuditReason(st, p),
					}))
				}
			case p.HardSource != HardSourceNone && GoneByUser(st, p):
				log.Print(entry.FormatHardAuditLog(entry.HardAuditEvent{
					Layer:      "overview",
					ID:         p.ID,
					Op:         "hard_guard_blocked",
					From:       p.Lifecycle,
					To:         Retired,
					HardBefore: p.Hard,
					HardAfter:  p.Hard,
					Reason:     "evidence_user_deleted_needs_review",
				}))
			case p.Used() && p.Gate != "":
				if p.HardSource == HardSourceNone {
					p.Withdrawn, p.Lifecycle, p.Reason = p.Lifecycle, Candidate, "evidence withdrawn: "+p.Gate
				}
			case p.Withdrawn != "" && p.Gate == "" && p.Lifecycle == Candidate:
				p.Lifecycle, p.Withdrawn, p.Reason = p.Withdrawn, "", "evidence restored"
			}
			if p.Lifecycle != Retired {
				sg, t, live := evaluateScopedGateWithClaims(st, p, "", claimsMode, claimsSrc)
				switch {
				case p.Used() && sg != "":
					r.emit(nil, "refresh", st, periodicEmit{Pass: "overview_refresh", Period: day, Day: day, TargetID: p.ID,
						EvidenceIDs: live, Summary: "used pattern does not pass the tightened universal gate",
						Action: gateSuggestion(sg), Scenes: patternScenesFromTally(t), Reason: "tightened universal gate: " + sg})
				case !p.Used() && sg == "" && !p.IsOpsRunbook():
					// Stock out of use by the legacy gate that the tightened gate
					// would let in: the re-judgement is a suggestion.
					r.emit(nil, "refresh", st, periodicEmit{Pass: "overview_refresh", Period: day, Day: day, TargetID: p.ID,
						EvidenceIDs: live, Summary: "withdrawn pattern passes the tightened universal gate",
						Action: SuggestionPromoteUniversal, Scenes: patternScenesFromTally(t), Reason: "tightened universal gate passed"})
				}
			}
			if widened && p.Lifecycle != Retired {
				r.emit(nil, "refresh", st, periodicEmit{Pass: "overview_refresh", Period: day, Day: day, TargetID: p.ID,
					EvidenceIDs: p.EvidenceIDs, Summary: "evidence would widen the categories or source space of a kept pattern",
					Action: SuggestionScopeWidenReview, Reason: "categories or source space kept; widening needs review"})
			}
		} else {
			// A candidate is only recounted and retired here: as in the legacy
			// refresh, promotion is left to the counter-example review of the
			// weekly and monthly passes.
			recountScopedWithClaims(st, p, "", claimsMode, claimsSrc)
			if gone(st, p) {
				if p.HardSource == HardSourceNone {
					p.Lifecycle, p.Reason = Retired, "its evidence is gone"
				} else {
					log.Print(entry.FormatHardAuditLog(entry.HardAuditEvent{
						Layer:      "overview",
						ID:         p.ID,
						Op:         "hard_guard_blocked",
						From:       p.Lifecycle,
						To:         Retired,
						HardBefore: p.Hard,
						HardAfter:  p.Hard,
						Reason:     hardGoneAuditReason(st, p),
					}))
				}
			} else if p.HardSource != HardSourceNone && GoneByUser(st, p) {
				log.Print(entry.FormatHardAuditLog(entry.HardAuditEvent{
					Layer:      "overview",
					ID:         p.ID,
					Op:         "hard_guard_blocked",
					From:       p.Lifecycle,
					To:         Retired,
					HardBefore: p.Hard,
					HardAfter:  p.Hard,
					Reason:     "evidence_user_deleted_needs_review",
				}))
			}
		}
		if !samePattern(&before, p) {
			p.UpdatedAt = stamp(now)
			changed = true
		}
	}
	if !slices.Equal(dead, s.Dead) {
		s.Dead = dead
		changed = true
	}
	if changed {
		s.Refreshed = stamp(now)
	}
	if claimsMode != curate.ClaimsReadOff {
		snap := shadowSnapshotWithClaims(st, s, startUsed, nil, "overview_refresh", "", stamp(now), "", ApplicabilityMergeOn, claimsMode, claimsSrc)
		if err := writeOverviewShadow(opts.StateDir, snap, true); err != nil && opts.Logf != nil {
			opts.Logf("enkeep-memory: overview: shadow snapshot: %v", err)
		}
	}
	return changed
}

// gone: every entry the pattern rested on is deleted or no longer there (a forgotten source); a mark of wrong is not
// gone, the user may take it back.
func gone(st *store.State, p *Pattern) bool {
	for _, id := range p.EvidenceIDs {
		if e := st.Entries[id]; e != nil && !e.Deleted && e.MergedInto == "" {
			return false
		}
	}
	return true
}

// entryUserRemoved reports whether e was explicitly marked wrong or deleted by the user:
//   - its latest user verdict has By == "user" && Mark == "wrong"; or
//   - e.Deleted is true and st.Tombstones records a matching user tombstone.
//
// Non-user deletions (e.g. Deleted without a user tombstone, missing entries, or model/assistant
// verdicts) return false so automatic cleanups are never misclassified as explicit user removal.
func entryUserRemoved(st *store.State, e *entry.Entry) bool {
	if st == nil || e == nil {
		return false
	}
	for i := len(e.Verdicts) - 1; i >= 0; i-- {
		if e.Verdicts[i].By == "user" {
			if e.Verdicts[i].Mark == "wrong" {
				return true
			}
			break
		}
	}
	if e.Deleted {
		key := norm.Q(e.Person + e.Text)
		return slices.ContainsFunc(st.Tombstones, func(t entry.Tombstone) bool {
			return t.Facet == e.Facet && t.Key == key
		})
	}
	return false
}

// GoneByUser reports whether every evidence entry backing p was explicitly marked wrong
// or deleted by the user (with a matching tombstone in st.Tombstones).
func GoneByUser(st *store.State, p *Pattern) bool {
	if st == nil || p == nil || len(p.EvidenceIDs) == 0 {
		return false
	}
	for _, id := range p.EvidenceIDs {
		if !entryUserRemoved(st, st.Entries[id]) {
			return false
		}
	}
	return true
}

func hardGoneAuditReason(st *store.State, p *Pattern) string {
	if GoneByUser(st, p) {
		return "evidence_user_deleted_needs_review"
	}
	return "evidence_gone_needs_review"
}

// samePattern compares what Refresh may change.
func samePattern(a, b *Pattern) bool {
	return a.Lifecycle == b.Lifecycle && a.Gate == b.Gate && a.ScenesCount == b.ScenesCount && a.SourcesCount == b.SourcesCount &&
		a.UniqueQuotes == b.UniqueQuotes && a.Kind == b.Kind && a.Dimension == b.Dimension && a.Polarity == b.Polarity &&
		a.Hard == b.Hard && a.HardSource == b.HardSource && a.ViolationCount == b.ViolationCount && a.Rooted == b.Rooted &&
		slices.Equal(a.EvidenceIDs, b.EvidenceIDs) && slices.Equal(a.CounterIDs, b.CounterIDs) &&
		slices.Equal(a.CoveredIDs, b.CoveredIDs) && slices.Equal(a.Categories, b.Categories) &&
		a.OriginSpace == b.OriginSpace && slices.Equal(a.ActiveWeeks, b.ActiveWeeks) && a.Withdrawn == b.Withdrawn &&
		slices.Equal(a.Subjects, b.Subjects) && a.LastEvidence == b.LastEvidence && a.Perspective == b.Perspective &&
		a.ContrastQuoteRef == b.ContrastQuoteRef && slices.Equal(a.SubSituations, b.SubSituations)
}
