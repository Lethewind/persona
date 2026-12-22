package curate

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
)

// The weekly consolidation of the upper layers: the abstract gate (5.3), the impact review (5.0) and the clean-up
// of relations (5.4).

// Limits of the weekly calls.
const (
	abstractClasses   = 80 // classes shown to one abstract call, most seen first
	abstractMaxTokens = 12000
	reviewBatch       = 15
	reviewMaxTokens   = 4000
	reviewCommitEvery = 10 // commit state + checkpoint every 10 review batches
	minAbstractClass  = 3  // member classes an abstract entry rests on
	minSituations     = 2  // kinds of situation it governs
	minAbstractDays   = 2  // active days its members span
)

// Gate failures of a proposed abstract entry: why it stays at the class grain.
const (
	gateNoDefault  = "no_default"       // no capable stranger's default, or the same as the text
	gateGeneric    = "holds_for_anyone" // the fixed question: "replace the user with any capable person: does it still hold?"
	gateMembers    = "members"          // fewer than three live member classes of the facet
	gateSituations = "situations"       // fewer than two kinds of situation among them, or named
	gateDays       = "active_days"      // members on fewer than two active days
	gateQuotes     = "quotes"           // a member without a quoted line
)

type (
	absClass struct {
		ID        string `json:"id"`
		Type      string `json:"type,omitempty"`
		Text      string `json:"text"`
		Situation string `json:"situation,omitempty"`
		Choice    string `json:"choice,omitempty"`
		Count     int    `json:"count"`
		Days      int    `json:"active_days"`
	}
	absExisting struct {
		ID      string   `json:"id"`
		Text    string   `json:"text"`
		Default string   `json:"default"`
		Members []string `json:"members"`
	}
	absInput struct {
		Facet     string        `json:"facet"`
		Meaning   string        `json:"facet_meaning"`
		Lang      string        `json:"language"`
		Classes   []absClass    `json:"classes"`
		Abstracts []absExisting `json:"abstracts"`
	}
	absSituation struct {
		Name    string   `json:"name"`
		Members []string `json:"members"`
	}
	absProposal struct {
		Extends    string         `json:"extends,omitempty"`
		Text       string         `json:"text"`
		Default    string         `json:"default"`
		Situations []absSituation `json:"situations"`
		Exception  string         `json:"exception,omitempty"`
		Reason     string         `json:"reason"`
	}
	absOutput struct {
		Abstracts []absProposal `json:"abstracts"`
	}
	reviewItem struct {
		ID      string `json:"id"`
		Facet   string `json:"facet"`
		Text    string `json:"text"`
		Default string `json:"default,omitempty"`
	}
	reviewInput struct {
		Lang     string       `json:"language"`
		Question string       `json:"question"`
		Items    []reviewItem `json:"items"`
	}
	reviewAnswer struct {
		ID     string `json:"id"`
		Anyone *bool  `json:"holds_for_anyone,omitempty"`
		Moment string `json:"moment,omitempty"`
		Action string `json:"action,omitempty"`
		Object string `json:"object,omitempty"`
		Reason string `json:"reason"`
	}
	reviewOutput struct {
		Answers []reviewAnswer `json:"answers"`
	}
)

// AbstractGate checks a proposed abstract entry against the three conditions of 5.3, which never relax with little
// data: a capable stranger's default that differs from the user's way (and the fixed question answered "no"), at
// least three member classes from at least two kinds of situation and two active days, each with quoted lines, and at
// least two named situations each linked to a member. It returns "" when all hold, else the first that fails.
func AbstractGate(s *store.State, a *entry.Entry, situations map[string][]string, holdsForAnyone bool) string {
	if strings.TrimSpace(a.Default) == "" || norm.Q(a.Default) == norm.Q(a.Text) {
		return gateNoDefault
	}
	if holdsForAnyone {
		return gateGeneric
	}
	var members []*entry.Entry
	for _, id := range a.Members {
		if m := entryOrCold(s, id); m != nil && m.Live() && m.Facet == a.Facet && m.Grain == entry.Class {
			members = append(members, m)
		}
	}
	if len(members) < minAbstractClass {
		return gateMembers
	}
	kinds := map[string]bool{}
	var days []string
	for _, m := range members {
		k := norm.Q(m.Type)
		if k == "" {
			k = norm.Q(m.Situation)
		}
		kinds[k] = true
		t := tally(s, m)
		for _, d := range t.Days {
			if !slices.Contains(days, d) {
				days = append(days, d)
			}
		}
		if !hasQuote(s, m) {
			return gateQuotes
		}
	}
	named := 0
	for name, ids := range situations {
		if strings.TrimSpace(name) != "" && slices.ContainsFunc(ids, func(id string) bool { return slices.Contains(a.Members, id) }) {
			named++
		}
	}
	if len(kinds) < minSituations || named < minSituations || len(a.Situations) < minSituations {
		return gateSituations
	}
	if len(days) < minAbstractDays {
		return gateDays
	}
	return ""
}

// hasQuote: a class rests on at least one quoted line (its own or a member's).
func hasQuote(s *store.State, e *entry.Entry) bool {
	if s.EntryEvidenceHasQuote(e) {
		return true
	}
	for _, id := range e.Members {
		if m := entryOrCold(s, id); m != nil && s.EntryEvidenceHasQuote(m) {
			return true
		}
	}
	return false
}

// liftAbstracts asks, facet by facet, for the tendencies behind the classes, puts every proposal to the fixed
// question, and keeps what passes the gate as an abstract entry; what fails stays at the class grain, counted by
// reason in the run (locked-store legacy wrapper).
func (c *Curator) liftAbstracts(ctx context.Context, m model.Model, run *store.Run) error {
	return c.runLiftAbstracts(ctx, m, c.today(), run, nil, false)
}

// runLiftAbstracts executes S04_lift_abstracts without holding c.St.Lock() during model calls (when lockStore is true),
// settling only the touched abstract entries and their members at the end of each facet.
func (c *Curator) runLiftAbstracts(ctx context.Context, m model.Model, today string, run *store.Run, w *weeklyRunner, lockStore bool) error {
	// Count facets that will actually make an abstract call so a single-facet pass keeps the breakpoint off.
	eligibleFacets := 0
	if lockStore {
		c.St.Lock()
	}
	for _, f := range entry.Facets {
		if f == entry.People {
			continue
		}
		n := 0
		for range EntriesOf(c.St.S, f, func(e *entry.Entry) bool {
			return e.Grain == entry.Class && e.Status != entry.Shifting
		}) {
			n++
			if n >= minAbstractClass {
				break
			}
		}
		if n >= minAbstractClass {
			eligibleFacets++
		}
	}
	if lockStore {
		c.St.Unlock()
	}
	cacheAbstract := model.BatchCache("abstract", eligibleFacets >= 2)
	for _, f := range entry.Facets {
		if f == entry.People {
			// A tendency over several people's classes would be about nobody: each person's overall way of dealing with
			// the user is lifted per person by the cards (curate/cards.go).
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if w != nil && !w.dry && c.BackgroundPaused() {
			return ErrBackgroundPaused
		}

		if lockStore {
			c.St.Lock()
		}
		s := c.St.S
		var classes []*entry.Entry
		for _, e := range EntriesOf(s, f, func(e *entry.Entry) bool { return e.Grain == entry.Class && e.Status != entry.Shifting }) {
			if len(classes) < abstractClasses {
				classes = append(classes, e)
			}
		}
		if len(classes) < minAbstractClass {
			if lockStore {
				c.St.Unlock()
			}
			continue
		}
		in := absInput{Facet: string(f), Meaning: facetMeaning[f], Lang: c.language()}
		local, short := map[string]string{}, map[string]string{}
		for i, e := range classes {
			id := fmt.Sprintf("c%d", i+1)
			local[id], short[e.ID] = e.ID, id
			in.Classes = append(in.Classes, absClass{ID: id, Type: e.Type, Text: e.Shown(), Situation: e.Situation, Choice: e.Choice,
				Count: e.Count, Days: len(e.ActiveDays)})
		}
		for i, e := range EntriesOf(s, f, func(e *entry.Entry) bool { return e.Grain == entry.Abstract }) {
			id := fmt.Sprintf("x%d", i+1)
			local[id] = e.ID
			x := absExisting{ID: id, Text: e.Shown(), Default: e.Default}
			for _, mid := range e.Members {
				if sid, ok := short[mid]; ok {
					x.Members = append(x.Members, sid)
				}
			}
			in.Abstracts = append(in.Abstracts, x)
		}
		body, _ := json.Marshal(in)
		if lockStore {
			c.St.Unlock()
		}

		resp, err := m.Complete(ctx, model.Request{Step: "abstract", Tier: model.Medium, System: abstractPrompt, User: string(body),
			MaxTokens: abstractMaxTokens, Schema: abstractSchema, CacheSystem: cacheAbstract})
		if cause, ok := model.SplitCauseOf(err); ok {
			if cause == model.SplitCauseRefused {
				if lockStore {
					c.St.Lock()
				}
				run.Counts["abstract_refused"]++
				if lockStore {
					c.St.Unlock()
				}
			}
			continue
		}
		if err != nil {
			return err
		}

		var out absOutput
		if err := json.Unmarshal([]byte(extractJSON(resp.Text)), &out); err != nil {
			if lockStore {
				c.St.Lock()
			}
			run.Counts["abstract_calls"]++
			run.Notes = append(run.Notes, fmt.Sprintf("抽象（%s）：答案读不了", f))
			if lockStore {
				c.St.Unlock()
			}
			continue
		}
		mode := c.applicabilityMergeMode()
		var props []*entry.Entry
		sits := map[*entry.Entry]map[string][]string{}
		extendIDs := map[*entry.Entry]string{}
		for _, p := range out.Abstracts {
			imp := entry.Impact{Moment: "every_turn"}
			if mode == ApplicabilityMergeOn {
				imp = entry.Impact{}
			}
			a := &entry.Entry{Facet: f, Grain: entry.Abstract, Text: strings.TrimSpace(p.Text), Default: strings.TrimSpace(p.Default),
				Exception: strings.TrimSpace(p.Exception), Domain: entry.Work, Impact: imp, OriginVersion: ConsolidatePrompt}
			sm := map[string][]string{}
			for _, st := range p.Situations {
				name := strings.TrimSpace(st.Name)
				for _, sid := range st.Members {
					if id, ok := local[sid]; ok && strings.HasPrefix(sid, "c") {
						sm[name] = append(sm[name], id)
						if !slices.Contains(a.Members, id) {
							a.Members = append(a.Members, id)
						}
					}
				}
				if name != "" && len(sm[name]) > 0 {
					a.Situations = append(a.Situations, name)
				}
			}
			if p.Extends != "" {
				if eid := local[p.Extends]; eid != "" {
					extendIDs[a] = eid
				}
			}
			props = append(props, a)
			sits[a] = sm
		}
		if len(props) == 0 {
			if lockStore {
				c.St.Lock()
			}
			run.Counts["abstract_calls"]++
			if lockStore {
				c.St.Unlock()
			}
			continue
		}
		anyone, revCalls, revRefused, err := c.askAnyonePure(ctx, m, props)
		if err != nil {
			return err
		}

		if lockStore {
			c.St.Lock()
		}
		s = c.St.S
		c.St.BeginEventBatch()
		run.Counts["abstract_calls"]++
		run.Counts["review_calls"] += revCalls
		run.Counts["review_refused"] += revRefused
		touched := map[string]bool{}
		for i, a := range props {
			run.Counts["abstract_proposed"]++
			if g := AbstractGate(s, a, sits[a], anyone[i]); g != "" {
				run.Counts["abstract_blocked"]++
				run.Counts["abstract_blocked:"+g]++
				run.Notes = append(run.Notes, fmt.Sprintf("抽象门槛拦下（%s，%s）：%s", f, g, clip(a.Text, 60)))
				continue
			}
			if tombstoned(s, f, a.Text, "") {
				run.Counts["abstract_tombstoned"]++
				continue
			}
			var into *entry.Entry
			if eid := extendIDs[a]; eid != "" {
				if x := s.Entries[eid]; x != nil && x.Grain == entry.Abstract {
					into = x
				}
			}
			kept := c.keepAbstract(a, into, today, run)
			if kept != nil {
				touched[kept.ID] = true
				for _, mid := range kept.Members {
					touched[mid] = true
				}
			}
		}
		if len(touched) > 0 {
			c.settleSubset(today, run, expandTouchedWithAncestors(s, touched))
		} else if c.applicabilityMergeMode() == ApplicabilityMergeShadow {
			c.flushShadowRun(run, nil)
		}
		_ = c.St.EndEventBatch()
		if lockStore {
			c.St.Unlock()
		}
	}
	return nil
}

// keepAbstract records a proposal that passed the gate: a new abstract entry, or more members for the one it extends.
func (c *Curator) keepAbstract(a, into *entry.Entry, today string, run *store.Run) *entry.Entry {
	s := c.St.S
	mode := c.applicabilityMergeMode()
	if mode == ApplicabilityMergeOn {
		memberEntries := make([]*entry.Entry, 0, len(a.Members))
		for _, id := range a.Members {
			if m := s.Entries[id]; m != nil {
				memberEntries = append(memberEntries, m)
			}
		}
		targetID := EntryID(a.Facet, entry.Abstract, a.Text, "")
		action := "lift_abstract"
		summary := "weekly abstract lift candidate"
		if into != nil && !userTouched(into) {
			targetID = into.ID
			action = "extend_abstract"
			summary = "weekly abstract extension candidate"
		}
		period := run.Period
		if period == "" {
			period = today
		}
		cites := collectEntryCitations(s, memberEntries...)
		evRec := PeriodicEvidenceRecord{
			ID:         periodicRecordID("pev", "curate_weekly", period, targetID, action),
			TargetID:   targetID,
			TargetKind: "entry",
			SourceTier: SourceTierPeriodic,
			Pass:       "curate_weekly",
			Period:     period,
			Day:        today,
			Action:     action,
			Summary:    summary,
			MemberIDs:  slices.Clone(a.Members),
		}
		var sugPtr *PeriodicSuggestionRecord
		if !allEntriesHistoryOnly(s, memberEntries...) {
			sugPtr = &PeriodicSuggestionRecord{
				ID:         periodicRecordID("psg", "curate_weekly", period, targetID, action),
				TargetID:   targetID,
				TargetKind: "entry",
				SourceTier: SourceTierPeriodic,
				Pass:       "curate_weekly",
				Period:     period,
				Day:        today,
				Action:     action,
				RelatedIDs: slices.Clone(a.Members),
			}
		}
		evW, sugW := c.recordPeriodicSidecars(&evRec, sugPtr, cites, a.Members)
		if evW {
			run.Counts["periodic_abstract_evidence"]++
		}
		if sugW {
			run.Counts["periodic_abstract_suggestions"]++
		}
		return nil
	}
	if into != nil && !userTouched(into) {
		into = c.mutateEntryPtr(into)
		patch := &entry.EventPatch{Recount: true}
		for _, id := range a.Members {
			if !slices.Contains(into.Members, id) {
				into.Members = append(into.Members, id)
				patch.MembersAdd = append(patch.MembersAdd, id)
				into.InvalidateColdClaimsSummary()
			}
		}
		for _, sit := range a.Situations {
			if !slices.Contains(into.Situations, sit) {
				into.Situations = append(into.Situations, sit)
				patch.SituationsAdd = append(patch.SituationsAdd, sit)
			}
		}
		recountWithMode(s, into, mode)
		now := c.stamp()
		into.Updated = now
		c.commitPatchAt(entry.EvFile, into, "", "abstract extended", run.ID, now, patch)
		run.Counts["abstract_extended"]++
		if mode == ApplicabilityMergeShadow {
			c.recordWeeklyShadowMutationAvoided(run.ID, "extend_abstract", 1)
		}
		a = into
	} else {
		memberParties := make([]ScopeParty, 0, len(a.Members))
		for _, id := range a.Members {
			if m := s.Entries[id]; m != nil {
				memberParties = append(memberParties, scopePartyOfInState(s, m))
			}
		}
		// An abstract entry builds scopes from scratch over its members, so both
		// scopes and the transition marker are accumulated together from that
		// exact member batch.
		a.Scopes, a.ScopeDefaulted = accumulateScopesForMode(mode, ScopeParty{}, memberParties...)
		a = c.create(a, run.ID)
		run.Counts["abstract_new"]++
		if mode == ApplicabilityMergeShadow {
			c.recordWeeklyShadowMutationAvoided(run.ID, "lift_abstract", 1)
		}
	}
	for _, id := range a.Members {
		if m := s.Entries[id]; m != nil && m.Parent == "" {
			m = c.mutateEntry(id)
			m.Parent = a.ID
			c.commitPatch(entry.EvFile, m, a.ID, "member of abstract", run.ID, &entry.EventPatch{
				Parent:      entry.StrPtr(a.ID),
				KeepUpdated: true,
			})
		}
	}
	return a
}

// askAnyonePure puts the fixed question of the abstract gate to each proposal without mutating State or Run.
func (c *Curator) askAnyonePure(ctx context.Context, m model.Model, props []*entry.Entry) (out []bool, calls, refused int, err error) {
	out = make([]bool, len(props))
	for i := range out {
		out[i] = true
	}
	multipleBatches := (len(props)+reviewBatch-1)/reviewBatch >= 2
	for start := 0; start < len(props); start += reviewBatch {
		end := min(start+reviewBatch, len(props))
		in := reviewInput{Lang: c.language(), Question: "anyone"}
		for i := start; i < end; i++ {
			in.Items = append(in.Items, reviewItem{ID: fmt.Sprintf("q%d", i+1), Facet: string(props[i].Facet), Text: props[i].Text, Default: props[i].Default})
		}
		body, _ := json.Marshal(in)
		ans, dc, dr, rerr := c.reviewPure(ctx, m, string(body), multipleBatches)
		calls += dc
		refused += dr
		if rerr != nil {
			return nil, calls, refused, rerr
		}
		for i := start; i < end; i++ {
			if a, ok := ans[fmt.Sprintf("q%d", i+1)]; ok && a.Anyone != nil {
				out[i] = *a.Anyone
			}
		}
	}
	return out, calls, refused, nil
}

func (c *Curator) reviewPure(ctx context.Context, m model.Model, reqBody string, multiple ...bool) (got map[string]reviewAnswer, calls, refused int, err error) {
	cache := len(multiple) > 0 && multiple[0]
	resp, err := m.Complete(ctx, model.Request{Step: "review", Tier: model.Medium, System: reviewPrompt, User: reqBody,
		MaxTokens: reviewMaxTokens, Schema: reviewSchema, CacheSystem: model.BatchCache("review", cache)})
	if cause, ok := model.SplitCauseOf(err); ok {
		if cause == model.SplitCauseRefused {
			return map[string]reviewAnswer{}, 0, 1, nil
		}
		return map[string]reviewAnswer{}, 0, 0, nil
	}
	if err != nil {
		return nil, 0, 0, err
	}
	var out reviewOutput
	if err := json.Unmarshal([]byte(extractJSON(resp.Text)), &out); err != nil {
		return map[string]reviewAnswer{}, 1, 0, nil
	}
	got = map[string]reviewAnswer{}
	for _, a := range out.Answers {
		if _, dup := got[a.ID]; !dup {
			got[a.ID] = a
		}
	}
	return got, 1, 0, nil
}

// exitFacets are the facets whose class and abstract entries go into exits A and B: ⑤ and ⑤′ go to the
// knowledge base and the inbox instead.
var exitFacets = []entry.Facet{entry.Interaction, entry.Tools, entry.Judgement, entry.Workflow, entry.Persona}

// inExitAB says whether an entry is (or would be) in exit A or B: written there already, or live, stable, of a
// class or abstract grain in a facet those exits carry.
func inExitAB(e *entry.Entry) bool {
	if e.Grain == entry.Action || !e.Live() || !slices.Contains(exitFacets, e.Facet) || e.IsSensitive() || e.OriginSpace != "" {
		return false
	}
	return e.Export != nil || e.Status == entry.Stable
}

type reviewBatchWork struct {
	entryIDs []string
	reqBody  string
}

// reviewImpact puts the fixed question of 5.0 to the class and abstract entries in exits A and B (locked-store wrapper).
func (c *Curator) reviewImpact(ctx context.Context, m model.Model, run *store.Run) error {
	return c.runReviewImpact(ctx, m, c.today(), run, nil, false)
}

// runReviewImpact executes S05_review_impact concurrently (<= 4 workers), committing CoW writebacks,
// targeted settlement, state.json, and weekly-checkpoint.json every 10 batches with graceful pause checks.
func (c *Curator) runReviewImpact(ctx context.Context, m model.Model, today string, run *store.Run, w *weeklyRunner, lockStore bool) error {
	var cp *WeeklyCheckpoint
	if w != nil {
		cp = w.cp
	}
	if lockStore {
		c.St.Lock()
	}
	s := c.St.S
	var todo []*entry.Entry
	for _, id := range sortedKeys(s.Entries) {
		e := s.Entries[id]
		if e == nil {
			continue
		}
		b := basis(e)
		if !inExitAB(e) || userTouched(e) || e.Origin != entry.Behavior ||
			slices.Contains(e.Flags, flagImpactOK+b) || slices.Contains(e.Flags, flagImpactNone+b) ||
			(cp != nil && cp.HasReviewID(id)) {
			continue
		}
		todo = append(todo, e)
	}
	var batches []reviewBatchWork
	for start := 0; start < len(todo); start += reviewBatch {
		end := min(start+reviewBatch, len(todo))
		in := reviewInput{Lang: c.language(), Question: "impact"}
		ids := make([]string, 0, end-start)
		for i := start; i < end; i++ {
			ids = append(ids, todo[i].ID)
			in.Items = append(in.Items, reviewItem{
				ID:      fmt.Sprintf("r%d", i-start+1),
				Facet:   string(todo[i].Facet),
				Text:    todo[i].Shown(),
				Default: todo[i].Default,
			})
		}
		body, _ := json.Marshal(in)
		batches = append(batches, reviewBatchWork{entryIDs: ids, reqBody: string(body)})
	}
	if lockStore {
		c.St.Unlock()
	}
	if len(batches) == 0 {
		return nil
	}
	if w != nil {
		w.setProgress(StageS05ReviewImpact, 0, len(batches), "")
	}

	type reviewWaveResult struct {
		ans     map[string]reviewAnswer
		calls   int
		refused int
		err     error
	}
	workers := c.weeklyWorkers()
	completed := 0
	for start := 0; start < len(batches); start += reviewCommitEvery {
		if err := ctx.Err(); err != nil {
			return err
		}
		if w != nil && !w.dry && c.BackgroundPaused() {
			return ErrBackgroundPaused
		}
		end := min(start+reviewCommitEvery, len(batches))
		wave := batches[start:end]
		results := make([]reviewWaveResult, len(wave))

		// Lock-free parallel HTTP model calls (<= 4 workers).
		parallel(ctx, workers, len(wave), func(i int) {
			if ctx.Err() != nil {
				results[i].err = ctx.Err()
				return
			}
			ans, calls, refused, err := c.reviewPure(ctx, m, wave[i].reqBody, len(batches) >= 2)
			results[i] = reviewWaveResult{ans: ans, calls: calls, refused: refused, err: err}
		})

		// Short-lock deterministic CoW writeback, targeted settlement, and checkpoint commit every 10 batches.
		var waveErr error
		if lockStore {
			c.St.Lock()
		}
		c.St.BeginEventBatch()
		waveTouched := map[string]bool{}
		for i, bw := range wave {
			res := results[i]
			run.Counts["review_calls"] += res.calls
			run.Counts["review_refused"] += res.refused
			if res.err != nil {
				if waveErr == nil {
					waveErr = res.err
				}
				continue
			}
			for j, eid := range bw.entryIDs {
				e := c.St.S.Entries[eid]
				if e == nil || !e.Live() || userTouched(e) {
					if cp != nil {
						cp.AddReviewID(eid)
					}
					continue
				}
				a, ok := res.ans[fmt.Sprintf("r%d", j+1)]
				if !ok {
					if cp != nil {
						cp.AddReviewID(eid)
					}
					continue
				}
				b := basis(e)
				run.Counts["impact_reviewed"]++
				mode := c.applicabilityMergeMode()
				if mode == ApplicabilityMergeOn {
					cites := collectEntryCitations(c.St.S, e)
					period := run.Period
					if period == "" {
						period = today
					}
					action := "review_impact_update"
					summary := "weekly impact review observation"
					if a.Moment == "" || a.Moment == "none" || strings.TrimSpace(a.Action) == "" {
						action = "review_impact_demote"
						summary = "weekly impact review flagged no concrete action"
						run.Counts["impact_none"]++
					}
					evRec := PeriodicEvidenceRecord{
						ID:         periodicRecordID("pev", "curate_weekly", period, e.ID, action),
						TargetID:   e.ID,
						TargetKind: "entry",
						SourceTier: SourceTierPeriodic,
						Pass:       "curate_weekly",
						Period:     period,
						Day:        today,
						Action:     action,
						Summary:    summary,
					}
					var sugPtr *PeriodicSuggestionRecord
					if !allEntriesHistoryOnly(c.St.S, e) {
						sugPtr = &PeriodicSuggestionRecord{
							ID:         periodicRecordID("psg", "curate_weekly", period, e.ID, action),
							TargetID:   e.ID,
							TargetKind: "entry",
							SourceTier: SourceTierPeriodic,
							Pass:       "curate_weekly",
							Period:     period,
							Day:        today,
							Action:     action,
							Reason:     clip(strings.TrimSpace(a.Reason), 120),
						}
					}
					evW, sugW := c.recordPeriodicSidecars(&evRec, sugPtr, cites, []string{e.ID})
					if evW {
						run.Counts["periodic_impact_evidence"]++
					}
					if sugW {
						run.Counts["periodic_impact_suggestions"]++
					}
					if cp != nil {
						cp.AddReviewID(eid)
					}
					continue
				}
				if mode == ApplicabilityMergeShadow {
					c.recordWeeklyShadowMutationAvoided(run.ID, "review_impact", 1)
				}
				waveTouched[eid] = true
				if a.Moment == "" || a.Moment == "none" || strings.TrimSpace(a.Action) == "" {
					e = c.mutateEntry(eid)
					var dropped []string
					for _, f := range e.Flags {
						if _, ok := cutPrefix(f, flagImpactNone); ok {
							dropped = append(dropped, f)
						}
					}
					e.Flags = dropPrefixed(e.Flags, flagImpactNone)
					e.Flags = appendFlag(e.Flags, flagImpactNone+b)
					patch := &entry.EventPatch{FlagsDel: dropped, FlagsAdd: []string{flagImpactNone + b}}
					if e.Status != entry.Candidate {
						c.setStatusWithPatch(e, entry.Candidate, "impact review: "+clip(a.Reason, 100), run.ID, patch)
					} else {
						now := c.stamp()
						e.Updated = now
						c.commitPatchAt(entry.EvStatus, e, "", "impact review: "+clip(a.Reason, 100), run.ID, now, patch)
					}
					run.Counts["impact_none"]++
				} else {
					e = c.mutateEntry(eid)
					var dropped []string
					for _, f := range e.Flags {
						if _, ok := cutPrefix(f, flagImpactOK); ok {
							dropped = append(dropped, f)
						}
					}
					e.Flags = dropPrefixed(e.Flags, flagImpactOK)
					e.Flags = appendFlag(e.Flags, flagImpactOK+b)
					patch := &entry.EventPatch{FlagsDel: dropped, FlagsAdd: []string{flagImpactOK + b}}
					if e.Impact.Moment == "" || e.Impact.Action == "" {
						imp := entry.Impact{Moment: a.Moment, Action: strings.TrimSpace(a.Action), Object: strings.TrimSpace(a.Object)}
						e.Impact = imp
						patch.Impact = &imp
					}
					now := c.stamp()
					e.Updated = now
					c.commitPatchAt(entry.EvStatus, e, "", "impact review: "+a.Moment, run.ID, now, patch)
				}
				if cp != nil {
					cp.AddReviewID(eid)
				}
			}
			completed++
		}
		if len(waveTouched) > 0 {
			c.settleSubset(today, run, expandTouchedWithAncestors(c.St.S, waveTouched))
			refreshMergeGroupSigsLocked(c.St.S, waveTouched)
		} else if c.applicabilityMergeMode() == ApplicabilityMergeShadow {
			c.flushShadowRun(run, nil)
		}
		if err := c.St.EndEventBatch(); err != nil {
			c.logf("review event flush: %v", err)
		}
		var commitErr error
		if w != nil {
			w.cp.Stage = StageS05ReviewImpact
			commitErr = w.commitLocked(false)
		}
		if lockStore {
			c.St.Unlock()
		}
		if w != nil {
			w.setProgress(StageS05ReviewImpact, completed, len(batches), "")
		}
		if commitErr != nil {
			return weeklyCommitError{err: commitErr}
		}
		if w != nil && c.WeeklyHook != nil {
			if herr := c.WeeklyHook(StageS05ReviewImpact, cp.Clone()); herr != nil {
				return weeklyHookError{err: herr}
			}
		}
		if waveErr != nil {
			return waveErr
		}
		if w != nil && !w.dry && c.BackgroundPaused() {
			return ErrBackgroundPaused
		}
	}
	return nil
}

func dropPrefixed(fs []string, p string) []string {
	return slices.DeleteFunc(fs, func(f string) bool { _, ok := cutPrefix(f, p); return ok })
}

// address are forms of address and titles: a line that is only one of these with an agreement or a greeting says
// nothing about a relation ("好的师父", "thanks boss").
var address = regexp.MustCompile(`(?i)师父|师傅|老师|老板|领导|大佬|大哥|大姐|哥哥|姐姐|哥|姐|兄弟|总|亲|宝|同学|boss|sir|madam|bro|dude|mate|teacher|master|guys?`)

// greeting are words that open or close a line and carry nothing.
var greeting = regexp.MustCompile(`(?i)你好|您好|早上好|晚上好|早|晚安|辛苦了|辛苦|麻烦了|谢谢你|谢谢您|谢啦|拜拜|hi|hello|hey|thank you|morning|bye`)

// CourtesyOnly says whether a quote is only a form of address with agreement, thanks or a greeting: no relation rests
// on it (a polite "好的师父" is not mentoring).
func CourtesyOnly(quote string, names ...string) bool {
	q := norm.Q(quote)
	for _, n := range names {
		if n = norm.Q(n); n != "" {
			q = strings.ReplaceAll(q, n, "")
		}
	}
	q = address.ReplaceAllString(q, "")
	q = greeting.ReplaceAllString(q, "")
	return voice.Agreement(q)
}

// relationNames are the two ends of a relation as written in its text ("A predicate B").
func relationNames(e *entry.Entry) (string, string) {
	if e.Predicate == "" {
		return "", ""
	}
	a, b, ok := strings.Cut(e.Text, " "+e.Predicate+" ")
	if !ok {
		return "", ""
	}
	return strings.TrimSpace(a), strings.TrimSpace(b)
}

// RelationProblem says why a ⑤ relation is not one, or "": an end that is a program (a notification bot as "owner"
// of something), or nothing but courtesy behind it (a polite form of address taken for mentoring). An end that does
// not resolve to a person or project of the knowledge base is not a problem of the relation: it stays (it is still
// understanding of the user's world), marked by unresolvedEnd so it is not written back to the knowledge base.
func RelationProblem(e *entry.Entry) string {
	return RelationProblemWith(nil, e)
}

// RelationProblemWith is like RelationProblem, resolving externalized Evidence quotes via s when provided.
func RelationProblemWith(s *store.State, e *entry.Entry) string {
	if e.Facet != entry.World || e.Predicate == "" {
		return ""
	}
	sn, tn := relationNames(e)
	for _, n := range []string{sn, tn} {
		if n != "" && voice.Automated(n) {
			return "bot"
		}
	}
	evs := s.EntryEvidence(e)
	for _, ev := range evs {
		if ev.Role == voice.RoleBot && ev.Who != "" && (ev.Who == e.Subject || ev.Who == e.Target) {
			return "bot"
		}
	}
	if len(evs) > 0 && !slices.ContainsFunc(evs, func(ev entry.Evidence) bool { return !CourtesyOnly(s.QuoteOf(ev), sn, tn, ev.Speaker) }) {
		return "courtesy"
	}
	return ""
}

// unresolvedEnd says whether an end of a relation is not a person or project of the knowledge base (a name as
// written, a link, a session): the relation is kept and shown, not written back (5.4).
func unresolvedEnd(e *entry.Entry) bool {
	entity := func(x string) bool { return strings.HasPrefix(x, "person:") || strings.HasPrefix(x, "project:") }
	return e.Facet == entry.World && e.Predicate != "" && (!entity(e.Subject) || !entity(e.Target))
}

// flagUnresolved marks a relation whose end is not a knowledge-base entity.
const flagUnresolved = "unresolved_end"

// cleanRelations retires the relations that are not ones (RelationProblem): kept with the reason, never deleted; a
// relation with an unresolved end is marked, not retired.
func (c *Curator) cleanRelations(run *store.Run) {
	s := c.St.S
	for _, id := range sortedKeys(s.Entries) {
		e := s.Entries[id]
		if !e.Live() || e.Pinned || e.User != nil {
			continue
		}
		if unresolvedEnd(e) && !slices.Contains(e.Flags, flagUnresolved) {
			e = c.mutateEntry(id)
			e.Flags = appendFlag(e.Flags, flagUnresolved)
			c.commitPatch(entry.EvObserve, e, "", flagUnresolved, run.ID, &entry.EventPatch{
				FlagsAdd:    []string{flagUnresolved},
				KeepUpdated: true,
			})
			run.Counts["relation_unresolved"]++
		}
		if why := RelationProblemWith(s, e); why != "" {
			e = c.mutateEntry(id)
			flag := flagRelationOff + why
			e.Flags = appendFlag(e.Flags, flag)
			c.setStatusWithPatch(e, entry.Retired, "not a relation: "+why, run.ID, &entry.EventPatch{
				FlagsAdd: []string{flag},
			})
			run.Counts["relation_retired:"+why]++
		}
	}
}
