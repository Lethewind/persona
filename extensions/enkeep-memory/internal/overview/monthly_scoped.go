package overview

import (
	"context"
	"fmt"
	"slices"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// isStock reports whether p is part of the existing stock the legacy rules keep
// maintaining under on: anything past candidate (in use, drifting, era-closed)
// or withdrawn by a refresh. Retired patterns are not visited at all.
func isStock(p *Pattern) bool {
	return (p.Lifecycle != Candidate && p.Lifecycle != Retired) || p.Withdrawn != ""
}

// monthlyScoped is Monthly under on. Its steps and order are the legacy ones;
// the differences: rescued principles go through synthesizeScoped; alike
// patterns are not merged, the merge is a suggestion; the stock is recounted on
// the old gate with categories and source space that may only narrow (one
// leaving use records its lifecycle in Withdrawn), while candidates take the
// tightened gate; the counter settlement is settleScoped (candidates that pass
// are promoted);
// drift is counted as before but retiring is a suggestion, and so is closing
// the era of a quiet project-bound pattern.
func (r *Runner) monthlyScoped(ctx context.Context, st *store.State, s *State, month, end string) (*Run, error) {
	run := &Run{Period: month, At: stamp(r.now()), Counts: map[string]int{}}
	now := stamp(r.now())
	r, startUsed := r.beginPeriodic(s, run, "")
	day := dayOfStamp(now)
	var touched []string
	// 1. Rescue: quiet classes seen often (principle facets).
	for _, f := range PrincipleFacets {
		cands := candidates(st, f, addDays(end, -rescueDays), "", func(e *entry.Entry) bool {
			return e.Status == entry.Dormant && e.Grain == entry.Class && e.Count >= rescueMinCount
		})
		cands = groupCandidates(st, cands, "")
		run.Counts["rescue_items_"+string(f)] = len(cands)
		if len(cands) < 3 {
			continue
		}
		ids, err := r.synthesize(ctx, st, s, run, f, cands[:min(len(cands), synthItems)], "", now)
		if err != nil {
			return run, err
		}
		touched = union(touched, ids...)
		run.Counts["rescued"] += len(ids)
	}
	// 2. Merge alike patterns, facet by facet (within the same L1 kind).
	for _, f := range Facets {
		ps := s.Sorted(func(p *Pattern) bool { return p.Facet == string(f) && p.Lifecycle != Retired })
		if len(ps) < 2 {
			continue
		}
		ps = ps[:min(len(ps), mergeMost)]
		in := mergeInput{Facet: string(f), Lang: r.lang()}
		local := map[string]*Pattern{}
		for i, p := range ps {
			id := fmt.Sprintf("p%d", i+1)
			local[id] = p
			in.Patterns = append(in.Patterns, mergePattern{ID: id, Text: clip(p.Text, 200), Situation: clip(p.Situation, 80),
				Choice: clip(p.Choice, 80), Exception: clip(p.Exception, 80)})
		}
		var out mergeOutput
		err := r.call(ctx, run, "merge", model.Medium, mergePrompt, mergeSchema, in, mergeMaxTok, &out)
		if cause, ok := model.SplitCauseOf(err); ok {
			if cause == model.SplitCauseRefused {
				run.Counts["merge_refused"]++
			} else {
				run.Counts["merge_unreadable"]++
			}
			continue
		}
		if err != nil {
			return run, err
		}
		for _, g := range out.Groups {
			keep := local[g.Keep]
			if keep == nil || keep.Lifecycle == Retired {
				continue
			}
			// Patterns in use are not merged under on: the merge is a suggestion.
			var related, evIDs []string
			evIDs = union(evIDs, keep.EvidenceIDs...)
			for _, m := range g.Merge {
				x := local[m]
				if x == nil || x == keep || x.Lifecycle == Retired || x.KindOf() != keep.KindOf() {
					continue
				}
				related = union(related, x.ID)
				evIDs = union(evIDs, x.EvidenceIDs...)
			}
			if len(related) == 0 {
				continue
			}
			r.emit(run, "monthly", st, periodicEmit{Pass: "overview_monthly", Period: month, Day: day, TargetID: keep.ID,
				EvidenceIDs: evIDs, Summary: "monthly pattern merge candidate", Action: "monthly_merge",
				RelatedIDs: related, Reason: g.Reason})
		}
	}
	// 3. Counter-search again for every pattern through the gate, then the month's lifecycle rules.
	var check []string
	for _, p := range s.Sorted(nil) {
		if p.Lifecycle == Retired {
			continue
		}
		if isStock(p) {
			if recountLegacyOn(st, p, "") {
				r.emit(run, "monthly", st, periodicEmit{Pass: "overview_monthly", Period: month, Day: day, TargetID: p.ID,
					EvidenceIDs: p.EvidenceIDs, Summary: "evidence would widen the categories or source space of a kept pattern",
					Action: SuggestionScopeWidenReview, Reason: "categories or source space kept; widening needs review"})
			}
		} else {
			r.recountScopedFor(st, p, "")
		}
		if p.Gate == "" {
			check = append(check, p.ID)
		} else if p.Used() && p.HardSource == HardSourceNone {
			// Stock leaving use keeps its lifecycle in Withdrawn, as the refresh
			// does, so it stays stock and the legacy gate can restore it.
			p.Withdrawn, p.Lifecycle, p.Reason = p.Lifecycle, Candidate, "no longer through the gate: "+p.Gate
			touched = union(touched, p.ID)
		}
	}
	slices.Sort(check)
	before := map[string]string{}
	for _, p := range s.Patterns {
		before[p.ID] = p.Lifecycle
	}
	if err := r.counterSearch(ctx, st, s, run, check, end, "", now); err != nil {
		return run, err
	}
	// 4. Global Reconciliation Pass at month end.
	if recIDs, err := r.Reconcile(ctx, st, s, run, "", now); err != nil {
		return run, err
	} else {
		touched = union(touched, recIDs...)
	}
	since := addDays(end, -eraDays)
	for _, p := range s.Sorted(nil) {
		if p.Lifecycle == Retired {
			continue
		}
		if p.Lifecycle == Drifting {
			p.DriftMonths++
			if p.DriftMonths >= driftRetire {
				// The drift count is kept as before; retiring is a suggestion.
				r.emit(run, "monthly", st, periodicEmit{Pass: "overview_monthly", Period: month, Day: day, TargetID: p.ID,
					EvidenceIDs: union(slices.Clone(p.EvidenceIDs), p.CounterIDs...), Summary: "pattern drifting across consecutive months",
					Action: "drift_review", RelatedIDs: p.CounterIDs, Reason: fmt.Sprintf("drifting %d months running", p.DriftMonths)})
			}
		} else {
			p.DriftMonths = 0
		}
	}
	activeContracts := countActiveContracts(s)
	eraCands := collectEraCloseCandidates(st, s, since)
	if shouldTripEraCloseBreaker(len(eraCands), activeContracts) {
		recordEraCloseBreaker(s, run, month, activeContracts, eraCands)
	} else {
		for _, p := range eraCands {
			r.emit(run, "monthly", st, periodicEmit{Pass: "overview_monthly", Period: month, Day: day, TargetID: p.ID,
				EvidenceIDs: p.EvidenceIDs, Summary: "project-bound pattern quiet for 90 days", Action: "era_quiet_review",
				Reason: "its projects have been quiet for 90 days; the last evidence may be stale, since new members only go to suggestions"})
		}
	}
	for _, p := range s.Sorted(nil) {
		if p.Lifecycle == Retired && before[p.ID] == Retired {
			continue
		}
		if before[p.ID] != p.Lifecycle {
			touched = union(touched, p.ID)
		}
	}
	r.endPeriodic(st, s, run, startUsed, "overview_monthly", "", now)
	for _, id := range touched {
		if p := s.Patterns[id]; p != nil {
			run.Counts["lifecycle_"+p.Lifecycle]++
		}
	}
	run.Changed = touched
	return run, nil
}
