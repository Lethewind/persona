package overview

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

//go:embed merge.md
var mergePrompt string

//go:embed merge.schema.json
var mergeSchema []byte

// Bounds of the monthly pass (design 2.6): per facet one rescue synthesis, one merge call, and the counter-search
// again for every pattern through the gate.
const (
	rescueMinCount            = 4   // a quiet class looked at again when it was seen at least this often
	rescueDays                = 365 // ... with evidence in the year before
	eraDays                   = 90  // a project-bound pattern quiet this long is era-closed
	mergeMost                 = 60
	mergeMaxTok               = 4000
	driftRetire               = 2 // monthly passes in a row drifting before it is retired
	eraCloseBreakerMaxCount   = 5 // trip batch breaker when > 5 patterns would era-close at once
	eraCloseBreakerRatioDen   = 5 // trip batch breaker when a batch (>= 2) exceeds 20% (1/5) of active contracts
	eraCloseBreakerNotePrefix = "era_close_breaker:"
)

type eraCloseBreakerRecord struct {
	Month           string   `json:"month"`
	ActiveContracts int      `json:"active_contracts"`
	CandidateCount  int      `json:"candidate_count"`
	CandidateIDs    []string `json:"candidate_ids"`
}

type (
	mergePattern struct {
		ID        string `json:"id"`
		Text      string `json:"text"`
		Situation string `json:"situation,omitempty"`
		Choice    string `json:"choice,omitempty"`
		Exception string `json:"exception,omitempty"`
	}
	mergeInput struct {
		Facet    string         `json:"facet"`
		Lang     string         `json:"language"`
		Patterns []mergePattern `json:"patterns"`
	}
	mergeGroup struct {
		Keep   string   `json:"keep"`
		Merge  []string `json:"merge"`
		Text   string   `json:"text"`
		Reason string   `json:"reason"`
	}
	mergeOutput struct {
		Groups []mergeGroup `json:"groups"`
	}
)

// Monthly is L2 for the month (YYYY-MM) ending before end (YYYY-MM-DD, exclusive): the quiet but often-seen classes
// looked at again (the 40-active-day dormancy no longer decides alone whether a principle is used), overlapping
// patterns merged, every pattern through the gate put to its counter-examples again over the ninety days before end,
// and lifecycles settled: drifting two months running → retired; project-bound and quiet for ninety days → era-closed.
func (r *Runner) Monthly(ctx context.Context, st *store.State, s *State, month, end string) (*Run, error) {
	pv2Mode, pv2Err := r.resolveOverviewPrincipleV2()
	var pv2Scratch *State
	if pv2Mode == OverviewPrincipleV2Shadow {
		pv2Scratch = cloneOverviewForPrincipleV2Shadow(s)
	}
	var (
		run *Run
		err error
	)
	if r.applicabilityMergeMode() == ApplicabilityMergeOn {
		run, err = r.monthlyScoped(ctx, st, s, month, end)
	} else {
		run, err = r.monthlyLegacy(ctx, st, s, month, end)
	}
	if pv2Err != nil && run != nil {
		r.logf("enkeep-memory: overview: config error: %v", pv2Err)
		run.Notes = append(run.Notes, "overview_principle_v2: "+pv2Err.Error())
	}
	if err == nil && pv2Mode == OverviewPrincipleV2Shadow && pv2Scratch != nil {
		r.executeMonthlyPrincipleV2Shadow(ctx, st, s, pv2Scratch, month, end)
	}
	return run, err
}

func (r *Runner) monthlyLegacy(ctx context.Context, st *store.State, s *State, month, end string) (*Run, error) {
	run := &Run{Period: month, At: stamp(r.now()), Counts: map[string]int{}}
	now := stamp(r.now())
	r, startUsed := r.beginPeriodic(s, run, "")
	var touched []string
	// 1. Rescue: quiet classes seen often (principle facets).
	for _, f := range PrincipleFacets {
		cands := candidates(st, f, addDays(end, -rescueDays), "", func(e *entry.Entry) bool {
			return e.Status == entry.Dormant && e.Grain == entry.Class && e.Count >= rescueMinCount
		})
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
			n := 0
			for _, m := range g.Merge {
				x := local[m]
				if x == nil || x == keep || x.Lifecycle == Retired || x.KindOf() != keep.KindOf() {
					continue
				}
				if x.HardSource != HardSourceNone {
					log.Print(entry.FormatHardAuditLog(entry.HardAuditEvent{
						Layer:      "overview",
						ID:         x.ID,
						Op:         "merge_blocked",
						From:       x.Lifecycle,
						To:         Retired,
						HardBefore: x.Hard,
						HardAfter:  x.Hard,
						Reason:     "hard_source_protected",
						CoveredBy:  keep.ID,
					}))
					continue
				}
				keep.EvidenceIDs = union(keep.EvidenceIDs, x.EvidenceIDs...)
				keep.CounterIDs = union(keep.CounterIDs, x.CounterIDs...)
				keep.CoveredIDs = union(keep.CoveredIDs, x.CoveredIDs...)
				if keep.Exception == "" {
					keep.Exception = x.Exception
				}
				if len(keep.Poles) == 0 && len(x.Poles) > 0 {
					keep.Poles = x.Poles
				}
				if keep.Polarity == "" {
					keep.Polarity = x.Polarity
				}
				if keep.Dimension == "" {
					keep.Dimension = x.Dimension
				}
				mergeHardSource(keep, x)
				if x.Hard {
					keep.Hard = true
				}
				x.Lifecycle, x.Reason, x.UpdatedAt = Retired, "merged into "+keep.ID, now
				touched = union(touched, x.ID)
				n++
			}
			if n == 0 {
				continue
			}
			if keep.HardSource == HardSourceNone {
				if t := strings.TrimSpace(g.Text); t != "" {
					keep.Text = t
				}
			}
			keep.UpdatedAt = now
			recount(st, keep, "")
			touched = union(touched, keep.ID)
			run.Counts["merged"] += n
			if run.shadow != nil {
				run.shadow.avoided("monthly_merge", keep.ID)
			}
		}
	}
	// 3. Counter-search again for every pattern through the gate, then the month's lifecycle rules.
	var check []string
	for _, p := range s.Patterns {
		if p.Lifecycle == Retired {
			continue
		}
		recount(st, p, "")
		if p.Gate == "" {
			check = append(check, p.ID)
		} else if p.Used() && p.HardSource == HardSourceNone {
			p.Lifecycle, p.Reason = Candidate, "no longer through the gate: "+p.Gate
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
	for _, p := range s.Patterns {
		if p.Lifecycle == Retired {
			continue
		}
		if p.Lifecycle == Drifting {
			p.DriftMonths++
			if p.DriftMonths >= driftRetire && p.HardSource == HardSourceNone {
				p.Lifecycle, p.Reason = Retired, fmt.Sprintf("drifting %d months running", p.DriftMonths)
				if run.shadow != nil {
					run.shadow.avoided("drift_retire", p.ID)
				}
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
			beforeLC := p.Lifecycle
			p.Lifecycle, p.Reason = EraClosed, "its projects have been quiet for 90 days"
			log.Print(entry.FormatHardAuditLog(entry.HardAuditEvent{
				Layer:      "overview",
				ID:         p.ID,
				Op:         "era_close",
				From:       beforeLC,
				To:         EraClosed,
				HardBefore: p.Hard,
				HardAfter:  p.Hard,
				Reason:     "quiet_90d_project_bound",
			}))
			if run.shadow != nil {
				run.shadow.avoided("era_close", p.ID)
			}
		}
	}
	for _, p := range s.Patterns {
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

func countActiveContracts(s *State) int {
	if s == nil {
		return 0
	}
	n := 0
	for _, p := range s.Patterns {
		if p != nil && p.Used() && p.KindOf() == KindContract {
			n++
		}
	}
	return n
}

func collectEraCloseCandidates(st *store.State, s *State, since string) []*Pattern {
	if s == nil {
		return nil
	}
	var out []*Pattern
	for _, p := range s.Sorted(nil) {
		if p == nil || p.Lifecycle == Retired {
			continue
		}
		if p.Used() && !p.Rooted && p.HardSource == HardSourceNone && p.LastEvidence < since && projectBound(st, p) {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// shouldTripEraCloseBreaker reports whether an era_closed candidate batch exceeds
// the safety cap: more than 5 patterns, or a multi-pattern batch (>= 2) exceeding
// 20% of active contracts.
func shouldTripEraCloseBreaker(candCount, activeContracts int) bool {
	if candCount <= 0 {
		return false
	}
	if candCount > eraCloseBreakerMaxCount {
		return true
	}
	return candCount > 1 && activeContracts > 0 && candCount*eraCloseBreakerRatioDen > activeContracts
}

func recordEraCloseBreaker(s *State, run *Run, month string, activeContracts int, cands []*Pattern) {
	ids := make([]string, 0, len(cands))
	for _, p := range cands {
		ids = append(ids, p.ID)
	}
	sort.Strings(ids)
	rec := eraCloseBreakerRecord{
		Month:           month,
		ActiveContracts: activeContracts,
		CandidateCount:  len(ids),
		CandidateIDs:    ids,
	}
	raw, _ := json.Marshal(rec)
	if run != nil {
		if run.Counts == nil {
			run.Counts = map[string]int{}
		}
		run.Counts["era_close_breaker_tripped"] = 1
		run.Counts["era_close_breaker_pending"] = len(ids)
		run.Notes = append(run.Notes, eraCloseBreakerNotePrefix+string(raw))
		if s != nil {
			if s.Months == nil {
				s.Months = map[string]*Run{}
			}
			s.Months[month] = run
		}
	}
	log.Print(entry.FormatHardAuditLog(entry.HardAuditEvent{
		Layer:      "overview",
		ID:         "monthly:" + month,
		Op:         "era_close_breaker_tripped",
		From:       "used",
		To:         EraClosed,
		HardBefore: false,
		HardAfter:  false,
		Reason:     fmt.Sprintf("pending_%d_of_%d_active_contracts", len(ids), activeContracts),
	}))
}

// PendingEraCloseIDs returns sorted unique pattern IDs deferred by a tripped monthly
// era_closed batch breaker that remain eligible in s (in use, unrooted, and non-hard).
func PendingEraCloseIDs(s *State) []string {
	if s == nil || len(s.Months) == 0 {
		return nil
	}
	months := make([]string, 0, len(s.Months))
	for m := range s.Months {
		months = append(months, m)
	}
	sort.Strings(months)
	seen := map[string]bool{}
	var out []string
	for _, m := range months {
		run := s.Months[m]
		if run == nil {
			continue
		}
		for _, note := range run.Notes {
			if !strings.HasPrefix(note, eraCloseBreakerNotePrefix) {
				continue
			}
			var rec eraCloseBreakerRecord
			if err := json.Unmarshal([]byte(strings.TrimPrefix(note, eraCloseBreakerNotePrefix)), &rec); err != nil {
				continue
			}
			for _, id := range rec.CandidateIDs {
				id = strings.TrimSpace(id)
				if id == "" || seen[id] {
					continue
				}
				if p := s.Patterns[id]; p != nil && p.Used() && !p.Rooted && p.HardSource == HardSourceNone {
					seen[id] = true
					out = append(out, id)
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

// ResolvePendingEraCloseIDs removes resolved pattern IDs from all monthly
// era_close_breaker notes in s.Months, updating candidate_count and dropping
// notes whose remaining candidate list becomes empty.
func ResolvePendingEraCloseIDs(s *State, resolvedIDs []string) bool {
	if s == nil || len(s.Months) == 0 || len(resolvedIDs) == 0 {
		return false
	}
	drop := make(map[string]bool, len(resolvedIDs))
	for _, id := range resolvedIDs {
		if id = strings.TrimSpace(id); id != "" {
			drop[id] = true
		}
	}
	if len(drop) == 0 {
		return false
	}
	months := make([]string, 0, len(s.Months))
	for m := range s.Months {
		months = append(months, m)
	}
	sort.Strings(months)
	changed := false
	for _, m := range months {
		run := s.Months[m]
		if run == nil || len(run.Notes) == 0 {
			continue
		}
		nextNotes := make([]string, 0, len(run.Notes))
		noteChanged := false
		remainingPending := 0
		hadBreakerNote := false
		for _, note := range run.Notes {
			if !strings.HasPrefix(note, eraCloseBreakerNotePrefix) {
				nextNotes = append(nextNotes, note)
				continue
			}
			var rec eraCloseBreakerRecord
			if err := json.Unmarshal([]byte(strings.TrimPrefix(note, eraCloseBreakerNotePrefix)), &rec); err != nil {
				nextNotes = append(nextNotes, note)
				continue
			}
			hadBreakerNote = true
			kept := make([]string, 0, len(rec.CandidateIDs))
			removedHere := false
			for _, id := range rec.CandidateIDs {
				cid := strings.TrimSpace(id)
				if cid == "" {
					continue
				}
				if drop[cid] {
					removedHere = true
					continue
				}
				kept = append(kept, cid)
			}
			if len(kept) == 0 {
				noteChanged = true
				continue
			}
			remainingPending += len(kept)
			if removedHere || len(kept) != len(rec.CandidateIDs) || rec.CandidateCount != len(kept) {
				sort.Strings(kept)
				rec.CandidateIDs = kept
				rec.CandidateCount = len(kept)
				raw, _ := json.Marshal(rec)
				nextNotes = append(nextNotes, eraCloseBreakerNotePrefix+string(raw))
				noteChanged = true
			} else {
				nextNotes = append(nextNotes, note)
			}
		}
		if noteChanged {
			if len(nextNotes) == 0 {
				run.Notes = nil
			} else {
				run.Notes = nextNotes
			}
			if hadBreakerNote && run.Counts != nil {
				run.Counts["era_close_breaker_pending"] = remainingPending
			}
			changed = true
		}
	}
	return changed
}

// projectBound: every line the pattern rests on was said about a project (a principle the user holds anywhere is
// not); an entry's own scopes or the entry the line is under count.
func projectBound(st *store.State, p *Pattern) bool {
	n := 0
	for _, id := range liveIDs(st, p.EvidenceIDs) {
		e := st.Entries[id]
		for _, ev := range evidenceOf(st, e, "") {
			n++
			if x := st.Entries[ev.entry]; len(projects(e)) == 0 && (x == nil || len(projects(x)) == 0) {
				return false
			}
		}
	}
	return n > 0
}
