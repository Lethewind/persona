package overview

// The weekly and monthly passes under applicability_merge "on" (and the shadow
// bookkeeping around them). Off never reaches this file: every caller branches
// at its start and runs the legacy code unchanged.

import (
	"context"
	_ "embed"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// synthScopedPrompt is the principle synthesis prompt used under on: a project
// or place that is the condition of a principle stays in it, and a principle
// seen in one project is not forced to read as holding everywhere.
//
//go:embed synth_scoped.md
var synthScopedPrompt string

// passOf names the periodic pass a run belongs to.
func passOf(run *Run) string {
	if strings.Contains(run.Period, "-W") {
		return "overview_weekly"
	}
	return "overview_monthly"
}

// beginPeriodic prepares a weekly or monthly run for the switch: a backtest
// (cutoff set) writes no sidecar and no shadow file, and shadow gets its
// collector. It returns the runner to use and which patterns were used at the
// start (nil under off).
func (r *Runner) beginPeriodic(s *State, run *Run, cutoff string) (*Runner, map[string]bool) {
	mode := r.applicabilityMergeMode()
	claimsMode := r.claimsReadMode()
	if mode == ApplicabilityMergeOff && claimsMode == curate.ClaimsReadOff {
		return r, nil
	}
	rr := *r
	rr.passClaimsOK = false
	rr.passClaimsSt = nil
	rr.passClaimsSrc = nil
	if cutoff != "" && rr.StateDir != "" {
		rr.StateDir = ""
	}
	r = &rr
	if mode == ApplicabilityMergeShadow {
		run.shadow = newOverviewShadow(s)
	}
	return r, usedSet(s)
}

// endPeriodic closes a weekly or monthly run for the switch. Under on, a
// pattern used at the start and still used that does not pass the tightened
// gate gets a suggestion (its state stays as the legacy rules left it). Under
// applicability_merge=shadow or claims_read!=off (shadow or on), the run's
// shadow snapshot is appended with count/ID-only telemetry.
func (r *Runner) endPeriodic(st *store.State, s *State, run *Run, startUsed map[string]bool, pass, cutoff, now string) {
	mode := r.applicabilityMergeMode()
	claimsMode, claimsSrc, cleanupClaims := r.passClaimsSource(st)
	defer cleanupClaims()
	if mode == ApplicabilityMergeOn {
		day := dayOfStamp(now)
		for _, p := range s.Sorted(nil) {
			if !startUsed[p.ID] || !p.Used() {
				continue
			}
			if sg, t, live := evaluateScopedGateWithClaims(st, p, cutoff, claimsMode, claimsSrc); sg != "" {
				r.emit(run, "gate", st, periodicEmit{Pass: pass, Period: run.Period, Day: day, TargetID: p.ID,
					EvidenceIDs: live, Summary: "used pattern does not pass the tightened universal gate",
					Action: gateSuggestion(sg), Scenes: patternScenesFromTally(t), Reason: "tightened universal gate: " + sg})
			}
		}
	}
	if (mode == ApplicabilityMergeShadow && run.shadow != nil) || claimsMode != curate.ClaimsReadOff {
		snap := shadowSnapshotWithClaims(st, s, startUsed, run.shadow, pass, run.Period, run.At, cutoff, mode, claimsMode, claimsSrc)
		if err := writeOverviewShadow(r.StateDir, snap, false); err != nil {
			r.logf("enkeep-memory: overview: shadow snapshot: %v", err)
		}
	}
}

// synthesizeScoped is synthesize under on: the scoped prompt, and the
// tightened gate for what it makes. A proposal for a stock pattern becomes a
// suggestion; a new principle, an existing candidate (which takes the new
// members) or a retired one seen again is a candidate with its gate counted by
// recountScoped, promoted after its counter-example review when it passes.
// Members bring their live same-text siblings.
func (r *Runner) synthesizeScoped(ctx context.Context, st *store.State, s *State, run *Run, f entry.Facet, cands []candidate, cutoff, now string) ([]string, error) {
	var touched []string
	batches := clusterCandidates(cands)
	for _, batch := range batches {
		total := 0
		for _, cl := range batch {
			total += len(cl.items)
		}
		if total < synthClusterMin {
			continue
		}
		in := synthInput{Facet: string(f), Meaning: facetMeaning[f], Lang: r.lang()}
		local := map[string]string{}
		idx := 0
		for _, cl := range batch {
			for _, c := range cl.items {
				idx++
				id := fmt.Sprintf("i%d", idx)
				local[id] = c.e.ID
				var dim, hint, princ string
				if c.e.Leverage != nil {
					dim, hint, princ = c.e.Leverage.Dimension, st.EntryLeverageHint(c.e), clip(c.e.Leverage.Principle, 100)
				}
				in.Items = append(in.Items, synthItem{
					ID: id, Cluster: cl.label, Text: clip(c.e.Shown(), 160), Situation: clip(c.e.Situation, 80),
					Choice: clip(c.e.Choice, 80), Rejected: clip(c.e.Rejected, 60),
					Dimension: dim, Hint: hint, Principle: princ,
					Quotes:   itemQuotes(st, c.e, cutoff, 2),
					Projects: c.t.projects, Sources: c.t.groups,
					Weeks: len(c.t.weeks), Evidence: len(c.t.sources), People: len(c.t.people),
				})
			}
		}
		existing := s.Sorted(func(p *Pattern) bool { return p.Facet == string(f) && p.Lifecycle != Retired })
		for i, p := range existing {
			if i >= synthExisting {
				break
			}
			id := fmt.Sprintf("p%d", i+1)
			local[id] = p.ID
			in.Existing = append(in.Existing, synthExistingPattern{ID: id, Text: clip(p.Text, 200), Situation: clip(p.Situation, 80),
				Choice: clip(p.Choice, 80), Exception: clip(p.Exception, 80)})
		}
		var out synthOutput
		err := r.call(ctx, run, "synth", model.Medium, synthScopedPrompt, synthSchema, in, synthMaxTokens, &out, len(batches) >= 2)
		if cause, ok := model.SplitCauseOf(err); ok {
			if cause == model.SplitCauseRefused {
				run.Counts["synth_refused"]++
				run.Notes = append(run.Notes, fmt.Sprintf("%s: the model declined a batch", f))
			} else {
				run.Counts["synth_unreadable"]++
				run.Notes = append(run.Notes, fmt.Sprintf("%s: the model reply was unreadable", f))
			}
			continue
		}
		if err != nil {
			return touched, err
		}
		run.Counts["proposed"] += len(out.Patterns)
		pass, day := passOf(run), dayOfStamp(now)
		for _, prop := range out.Patterns {
			var members []string
			for _, m := range prop.Members {
				if id, ok := local[m]; ok && strings.HasPrefix(m, "i") {
					members = union(members, id)
				}
			}
			text := strings.TrimSpace(prop.Text)
			if text == "" || len(members) == 0 {
				run.Counts["proposal_dropped"]++
				continue
			}
			if norm.HasScriptContamination(text, r.lang()) {
				run.Counts["script_contaminated"]++
				run.Counts["proposal_dropped"]++
				continue
			}
			var p *Pattern
			if ext, ok := local[prop.Extends]; ok && strings.HasPrefix(prop.Extends, "p") {
				p = s.Patterns[ext]
			}
			id := patternID(string(f), prop.Situation, prop.Choice, text)
			if p == nil {
				p = s.Patterns[id]
			}
			members = expandSameText(st, members)
			if p != nil && isStock(p) && p.Lifecycle != EraClosed {
				// A pattern in use (or withdrawn) is not extended: its new members go
				// to a suggestion, and its evidence, text and conditions stay.
				r.emit(run, "synth", st, periodicEmit{Pass: pass, Period: run.Period, Day: day, TargetID: p.ID,
					EvidenceIDs: union(slices.Clone(p.EvidenceIDs), members...), Summary: "periodic principle extension candidate",
					Action: "extend_principle", RelatedIDs: members, Reason: prop.Reason, SuggestBasis: members})
				continue
			}
			if p == nil {
				p = &Pattern{ID: id, Facet: string(f), Kind: KindPrinciple, Lifecycle: Candidate, Created: now}
				s.Patterns[id] = p
				run.Counts["new"]++
			}
			// A candidate takes the new members directly (it is in no exit); a
			// retired or era-closed pattern seen again is back as a candidate.
			p.Lifecycle, p.Withdrawn = Candidate, ""
			if p.Kind == "" {
				p.Kind = KindPrinciple
			}
			if p.HardSource == HardSourceNone {
				p.Text = text
			}
			p.Situation, p.Choice = strings.TrimSpace(prop.Situation), strings.TrimSpace(prop.Choice)
			p.Rejected, p.DefaultContrast = strings.TrimSpace(prop.Rejected), strings.TrimSpace(prop.DefaultContrast)
			p.HoldsForAnyone = prop.HoldsForAnyone
			if d := strings.TrimSpace(prop.Dimension); slices.Contains(entry.Dimensions, d) {
				p.Dimension = d
			}
			if x := strings.TrimSpace(prop.Exception); x != "" {
				p.Exception = x
			}
			p.EvidenceIDs = union(p.EvidenceIDs, members...)
			for _, mid := range members {
				if e := st.Entries[mid]; isUserOwned(e) {
					p.CoveredIDs = union(p.CoveredIDs, mid)
				}
			}
			sort.Strings(p.CoveredIDs)
			p.Reason = strings.TrimSpace(prop.Reason)
			p.UpdatedAt = now
			if p.HardSource == HardSourceNone && !patternIsGuardrailExempt(st, p) && patternIsOpsRunbook(p) {
				p.Kind = KindOpsRunbook
				p.Hard = false
				run.Counts["principle_diverted_ops"]++
			}
			r.recountScopedFor(st, p, cutoff)
			touched = union(touched, p.ID)
		}
	}
	return touched, nil
}

// settleScoped is the counter-search outcome under on. A stock pattern (see
// isStock) keeps the legacy settlement of its counts and lifecycle (counters
// recorded, drift and withdrawal on the old gate); an exception, an overturn and
// both poles only become suggestions, and its categories and source space may
// only narrow. Any other pattern (a new or older candidate) is settled by
// settleCandidateScoped: promoted when it passes the tightened gate and its
// counter-example review.
func (r *Runner) settleScoped(st *store.State, run *Run, byID map[string]*Pattern, local map[string]map[string]string,
	verdicts map[string]counterVerdict, end, cutoff, now string) {
	pass, day := passOf(run), dayOfStamp(now)
	claimsMode, claimsSrc, cleanupClaims := r.passClaimsSource(st)
	defer cleanupClaims()
	pids := make([]string, 0, len(byID))
	for pid := range byID {
		pids = append(pids, pid)
	}
	sort.Strings(pids)
	for _, pid := range pids {
		p := byID[pid]
		v, answered := verdicts[pid]
		var counters []string
		for _, c := range v.Counters {
			if id, ok := local[pid][c]; ok {
				counters = union(counters, id)
			}
		}
		exception := strings.TrimSpace(v.Exception)
		if isStock(p) {
			prevCats, prevOrigin := slices.Clone(p.Categories), p.OriginSpace
			withEntryBasedExemption(p, func() {
				settle(st, p, counters, "", false, v.Reason, end, cutoff, answered || len(local[pid]) == 0)
			})
			widened := narrowOnly(st, p, prevCats, prevOrigin)
			p.UpdatedAt = now
			switch {
			case v.Overturned:
				r.emit(run, "counter", st, periodicEmit{Pass: pass, Period: run.Period, Day: day, TargetID: p.ID,
					EvidenceIDs: union(slices.Clone(counters), p.EvidenceIDs...), Summary: "counter-example review flagged a possible overturn",
					Action: "overturn_review", RelatedIDs: counters, Reason: v.Reason, SuggestBasis: counters})
			case exception != "" && exception != p.Exception:
				r.emit(run, "counter", st, periodicEmit{Pass: pass, Period: run.Period, Day: day, TargetID: p.ID,
					EvidenceIDs: union(slices.Clone(counters), p.EvidenceIDs...), Summary: "counter-example review suggested an exception",
					Action: "add_exception", RelatedIDs: counters, Reason: exception, SuggestBasis: counters})
			}
			if widened {
				r.emit(run, "counter", st, periodicEmit{Pass: pass, Period: run.Period, Day: day, TargetID: p.ID,
					EvidenceIDs: p.EvidenceIDs, Summary: "evidence would widen the categories or source space of a kept pattern",
					Action: SuggestionScopeWidenReview, Reason: "categories or source space kept; widening needs review"})
			}
			continue
		}
		settleCandidateScopedWithClaims(st, p, counters, exception, v.Overturned, v.Reason, end, cutoff, answered || len(local[pid]) == 0, claimsMode, claimsSrc)
		p.UpdatedAt = now
		if v.Overturned {
			r.emit(run, "counter", st, periodicEmit{Pass: pass, Period: run.Period, Day: day, TargetID: p.ID,
				EvidenceIDs: union(slices.Clone(counters), p.EvidenceIDs...), Summary: "counter-example review overturned a candidate",
				RelatedIDs: counters, Reason: v.Reason})
		}
	}
}

// reasonOverturned starts the reason of a candidate its counter-example review
// overturned; a refresh does not promote such a candidate.
const reasonOverturned = "overturned by counter-examples"

// settleCandidateScopedWithClaims is the candidate settle under on: the
// tightened gate (recountScopedWithClaims) and entry-based guardrail exemption.
func settleCandidateScopedWithClaims(st *store.State, p *Pattern, counters []string, exception string, overturned bool, reason, end, cutoff string, checked bool, claimsMode string, claimsSrc *exitline.ClaimsSource) {
	p.CounterIDs = counters
	recountScopedWithClaims(st, p, cutoff, claimsMode, claimsSrc)
	if p.Gate != "" {
		p.Lifecycle = Candidate
		return
	}
	if !checked {
		p.Lifecycle, p.Reason = Candidate, "counter-search not answered"
		return
	}
	if reason != "" {
		p.Reason = strings.TrimSpace(reason)
	}
	if overturned {
		p.Lifecycle, p.Reason = Candidate, strings.TrimSpace(reasonOverturned+": "+p.Reason)
		return
	}
	p.CounterRatio = 0
	if n := len(counters); n > 0 {
		p.CounterRatio = float64(n) / float64(n+p.SourcesCount)
	}
	recent := 0
	since := addDays(end, -recentDays)
	for _, id := range counters {
		if e := st.Entries[id]; e != nil && e.Last >= since {
			recent++
		}
	}
	if x := strings.TrimSpace(exception); x != "" {
		p.Exception = x
	}
	var exempt bool
	withEntryBasedExemption(p, func() { exempt = patternIsGuardrailExempt(st, p) })
	switch {
	case !exempt && p.CounterRatio >= driftRatio && recent*2 >= len(counters):
		p.Lifecycle = Drifting
	case p.Exception != "" || len(p.Poles) >= 2:
		p.Lifecycle = Scoped
	default:
		p.Lifecycle = Core
	}
}

// promoteScoped puts a candidate that is not stock, passes the tightened gate
// and was not overturned into use (scoped with an exception or two poles, core
// otherwise). It reports whether it did.
func promoteScoped(p *Pattern) bool {
	if p == nil || isStock(p) || p.Lifecycle != Candidate || p.Gate != "" || strings.HasPrefix(p.Reason, reasonOverturned) {
		return false
	}
	if p.Exception != "" || len(p.Poles) >= 2 {
		p.Lifecycle = Scoped
	} else {
		p.Lifecycle = Core
	}
	return true
}

// shadowCounterSettle records, for shadow, which stock patterns the legacy
// counter settlement changed in a way on would only have suggested (candidates
// are settled under on too, by the tightened gate).
func shadowCounterSettle(x *overviewShadow, byID map[string]*Pattern, before map[string]Pattern, verdicts map[string]counterVerdict) {
	for pid, p := range byID {
		b := before[pid]
		if isStock(&b) && (verdicts[pid].Overturned || p.Exception != b.Exception || len(p.Poles) != len(b.Poles)) {
			x.avoided("counter_settle", p.ID)
		}
	}
}

// evaluateScopedGateWithClaims computes gateScopedWithClaims read-only, after
// following merges, without mutating p.
func evaluateScopedGateWithClaims(st *store.State, p *Pattern, cutoff, claimsMode string, claimsSrc *exitline.ClaimsSource) (string, tally, []string) {
	if p == nil {
		return GateEmpty, tally{}, nil
	}
	ids := followMerges(st, p.EvidenceIDs)
	live := scopedLive(st, p, ids)
	t := countScoped(st, live, cutoff)
	return gateScopedWithClaims(st, p, live, t, claimsMode, claimsSrc), t, live
}

func (r *Runner) recountScopedFor(st *store.State, p *Pattern, cutoff string) {
	claimsMode, claimsSrc, cleanupClaims := r.passClaimsSource(st)
	defer cleanupClaims()
	recountScopedWithClaims(st, p, cutoff, claimsMode, claimsSrc)
}

// scopedLive are the live evidence ids the tightened gate looks at: the ones the
// overview may use, plus live user-owned, guardrail-exempt and confirmed-seed
// entries for contracts, profile core and runbooks (as the legacy recount does).
func scopedLive(st *store.State, p *Pattern, ids []string) []string {
	live := liveIDs(st, ids)
	if p.IsProfileCore() || p.IsOpsRunbook() || p.IsContract() {
		for _, id := range ids {
			if e := st.Entries[id]; e != nil && e.Live() && (isUserOwned(e) || entry.IsGuardrailExempt(e) || isConfirmedSeed(e)) && !slices.Contains(live, id) {
				live = append(live, id)
			}
		}
	}
	return live
}

// recountScopedWithClaims tallies a new pattern's evidence under on: the legacy
// counts, the tightened gate, entry-based guardrail exemption (never the
// model-given RuleType).
func recountScopedWithClaims(st *store.State, p *Pattern, cutoff, claimsMode string, claimsSrc *exitline.ClaimsSource) {
	p.EvidenceIDs = followMerges(st, p.EvidenceIDs)
	p.CounterIDs = followMerges(st, p.CounterIDs)
	sort.Strings(p.EvidenceIDs)
	sort.Strings(p.CounterIDs)
	live := scopedLive(st, p, p.EvidenceIDs)
	var guardrailExempt bool
	withEntryBasedExemption(p, func() { guardrailExempt = patternIsGuardrailExempt(st, p) })
	switch {
	case p.IsProfileCore(), p.IsOpsRunbook():
		if p.HardSource == HardSourceNone {
			p.Hard = false
		}
	case p.IsContract():
		if p.HardSource == HardSourceNone && !guardrailExempt && patternIsOpsRunbook(p) {
			p.Kind = KindOpsRunbook
			p.Hard = false
		} else {
			computedHard, viols := contractHard(st, live, cutoff)
			p.Hard = computedHard || p.HardSource != HardSourceNone
			p.ViolationCount = viols
		}
	default:
		if evDim := inferDimension(st, live); evDim != "" {
			p.Dimension = evDim
		}
	}
	applyScopedWithClaims(st, p, live, count(st, live, cutoff), countScoped(st, live, cutoff), claimsMode, claimsSrc)
	if p.HardSource != HardSourceNone {
		p.Hard = true
		p.Gate = ""
		p.Rooted = true
	}
	p.Categories, p.OriginSpace = tags(st, p, append(live, liveIDs(st, p.CounterIDs)...))
	if guardrailExempt {
		p.Categories = nil
		p.OriginSpace = ""
	}
	p.Subjects = subjects(st, live)
}
