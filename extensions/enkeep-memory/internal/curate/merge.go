package curate

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// The weekly merge of classes: classes are opened one action at a time, so
// one kind of situation ends up split over classes worded differently, or opened around one event. Once a week each
// facet's active (non-dormant) classes are grouped by type (people: by person), skipped when their deterministic
// content signature in State.MergeGroupSigs has not changed since the last merge, and put to the model concurrently
// in bounded waves with incremental checkpoint commits every 5 batches.

//go:embed merge.md
var mergePrompt string

//go:embed merge.schema.json
var mergeSchema []byte

// mergeRule is what may be one class in each facet. ③④ are kinds of situation with the user's default way in
// them; ① is one rule for the assistant at an occasion; ② one machine, tool or service and one way with it or one
// pitfall; ⑥ and ⑤′ one aspect of a person saying one thing.
var mergeRule = map[entry.Facet]string{
	entry.Judgement:   "one kind of situation (a recurring kind of fork) and the user's default choice in it; choices on different parts of one kind of situation that point the same way are one class",
	entry.Workflow:    "one kind of task or occasion and the user's default way of handling it; steps of one way of handling it are one class",
	entry.Interaction: "one occasion of working with the assistant and one rule for the assistant there; different rules stay apart even at the same occasion",
	entry.Tools:       "one machine, tool, runtime, model or service and one way to use it or one pitfall with its fix; different objects or different points stay apart",
	entry.Persona:     "one aspect of the user (role, a responsibility, where they are, their schedule, a goal, a value, a preference) saying the same thing; different aspects stay apart",
	entry.People:      "one aspect of the same person (role, a responsibility, how they work, a commitment) saying the same thing; different aspects stay apart",
}

const (
	mergeBatch       = 80 // classes per call
	mergeMaxTokens   = 12000
	mergeCommitEvery = 5 // commit state + checkpoint every 5 batches
)

type (
	mergeClass struct {
		ID        string `json:"id"`
		Type      string `json:"type,omitempty"`
		Situation string `json:"situation,omitempty"`
		Text      string `json:"text"`
		Count     int    `json:"count"`
		Person    string `json:"person,omitempty"`
	}
	mergeInput struct {
		Facet   string       `json:"facet"`
		Meaning string       `json:"facet_meaning"`
		Lang    string       `json:"language"`
		Rule    string       `json:"rule"`
		Classes []mergeClass `json:"classes"`
	}
	mergeKind struct {
		Situation   string   `json:"situation"`
		Text        string   `json:"text"`
		Classes     []string `json:"classes"`
		Conflicting []string `json:"conflicting,omitempty"`
		Reason      string   `json:"reason"`
	}
	mergeOutput struct {
		Kinds []mergeKind `json:"kinds"`
	}
)

// mergeEligible reports whether e participates in weekly mergeClasses: live, non-dormant class entry,
// not a world relation, and not opted out via flagNoAutoMerge.
func mergeEligible(e *entry.Entry) bool {
	return e != nil && e.Live() && e.Grain == entry.Class && e.Predicate == "" &&
		e.Status != entry.Dormant && !slices.Contains(e.Flags, flagNoAutoMerge)
}

// mergeGroupKey returns the deterministic "(facet, groupKey)" identifier persisted in State.MergeGroupSigs
// and WeeklyStageCursor.MergeDoneGroups (e.g. "tools:git", "people:person:p1").
func mergeGroupKey(s *store.State, f entry.Facet, e *entry.Entry) string {
	if f == entry.People {
		return string(f) + ":" + e.Person
	}
	return string(f) + ":" + norm.Q(resolveType(s, f, e.Type))
}

// refreshMergeGroupSigsLocked recomputes existing MergeGroupSigs entries for groups whose classes were
// updated only by metadata-level weekly stages (e.g. S05_review_impact setting flagImpactOK and Updated)
// so unchanged groups hit 0 model calls on the very next weekly run. Caller holds c.St.Lock().
func refreshMergeGroupSigsLocked(s *store.State, touched map[string]bool) {
	if s == nil || len(s.MergeGroupSigs) == 0 || len(touched) == 0 {
		return
	}
	affected := map[string]entry.Facet{}
	for id := range touched {
		e := s.Entries[id]
		if !mergeEligible(e) || e.Facet == entry.World {
			continue
		}
		gk := mergeGroupKey(s, e.Facet, e)
		if _, exists := s.MergeGroupSigs[gk]; exists {
			affected[gk] = e.Facet
		}
	}
	if len(affected) == 0 {
		return
	}
	byGroup := map[string][]*entry.Entry{}
	for _, e := range s.Entries {
		if !mergeEligible(e) || e.Facet == entry.World {
			continue
		}
		gk := mergeGroupKey(s, e.Facet, e)
		if _, want := affected[gk]; want {
			byGroup[gk] = append(byGroup[gk], e)
		}
	}
	for gk := range affected {
		s.MergeGroupSigs[gk] = mergeGroupSig(byGroup[gk])
	}
}

// mergeGroupSig computes the deterministic SHA-256 content signature of a merge group's active non-dormant classes:
// sha256(sorted(id + updated + text + situation + count)).
func mergeGroupSig(entries []*entry.Entry) string {
	rows := make([]string, 0, len(entries))
	for _, e := range entries {
		if !mergeEligible(e) {
			continue
		}
		rows = append(rows, fmt.Sprintf("%s\x1f%s\x1f%s\x1f%s\x1f%d",
			e.ID, e.Updated, e.Shown(), e.Situation, e.Count))
	}
	sort.Strings(rows)
	sum := sha256.Sum256([]byte(strings.Join(rows, "\n")))
	return hex.EncodeToString(sum[:])
}

// mergeBatches cuts a facet's live non-dormant classes into the batches the model sees: one batch when they fit;
// otherwise grouped by type (people: by person), whole groups packed into batches, a group larger than a batch cut in turn.
func mergeBatches(s *store.State, f entry.Facet) [][]*entry.Entry {
	var all []*entry.Entry
	for _, e := range EntriesOf(s, f, mergeEligible) {
		all = append(all, e)
	}
	if len(all) < 2 {
		return nil
	}
	key := func(e *entry.Entry) string {
		if f == entry.People {
			return e.Person
		}
		return norm.Q(resolveType(s, f, e.Type))
	}
	if f != entry.People && len(all) <= mergeBatch {
		return [][]*entry.Entry{all}
	}
	groups := map[string][]*entry.Entry{}
	for _, e := range all {
		groups[key(e)] = append(groups[key(e)], e)
	}
	var keys []string
	for k, g := range groups {
		if len(g) >= 2 || f != entry.People {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var out [][]*entry.Entry
	var cur []*entry.Entry
	for _, k := range keys {
		g := groups[k]
		for len(g) > mergeBatch {
			out = append(out, g[:mergeBatch])
			g = g[mergeBatch:]
		}
		if len(cur)+len(g) > mergeBatch {
			out = append(out, cur)
			cur = nil
		}
		cur = append(cur, g...)
	}
	if len(cur) >= 2 {
		out = append(out, cur)
	}
	return out
}

type mergeWorkBatch struct {
	facet     entry.Facet
	label     string
	groupKeys []string          // all (facet,group) keys present in this batch
	finalOf   []string          // (facet,group) keys whose last sub-batch is this batch
	localIDs  map[string]string // short id ("c1") -> entry ID
	reqBody   string
}

type mergePlan struct {
	batches       []mergeWorkBatch
	skippedGroups int
	groupEntryIDs map[string][]string // groupKey -> entry IDs in that group when planned
}

// buildMergePlan snapshots all changed non-dormant merge groups across all facets (except World), skipping
// groups already completed in cp or matching State.MergeGroupSigs, and pre-marshals request bodies so worker
// goroutines never touch State. Caller holds c.St.Lock().
func buildMergePlan(s *store.State, lang string, cp *WeeklyCheckpoint) mergePlan {
	plan := mergePlan{groupEntryIDs: map[string][]string{}}
	makeBatch := func(f entry.Facet, label string, gks, finalOf []string, es []*entry.Entry) mergeWorkBatch {
		in := mergeInput{Facet: string(f), Meaning: facetMeaning[f], Lang: lang, Rule: mergeRule[f]}
		localIDs := make(map[string]string, len(es))
		for i, e := range es {
			sid := fmt.Sprintf("c%d", i+1)
			localIDs[sid] = e.ID
			in.Classes = append(in.Classes, mergeClass{
				ID: sid, Type: e.Type, Situation: e.Situation, Text: e.Shown(), Count: e.Count, Person: e.Person,
			})
		}
		body, _ := json.Marshal(in)
		return mergeWorkBatch{
			facet:     f,
			label:     label,
			groupKeys: slices.Clone(gks),
			finalOf:   slices.Clone(finalOf),
			localIDs:  localIDs,
			reqBody:   string(body),
		}
	}

	for _, f := range entry.Facets {
		if f == entry.World {
			continue // ⑤'s classes are relations: merged by their ends, not by wording
		}
		all := EntriesOf(s, f, mergeEligible)
		if len(all) < 2 {
			continue
		}
		byGroup := map[string][]*entry.Entry{}
		for _, e := range all {
			gk := mergeGroupKey(s, f, e)
			byGroup[gk] = append(byGroup[gk], e)
		}
		gks := make([]string, 0, len(byGroup))
		for gk, g := range byGroup {
			if f == entry.People && len(g) < 2 {
				continue
			}
			gks = append(gks, gk)
		}
		sort.Strings(gks)

		type changedGroup struct {
			key     string
			entries []*entry.Entry
		}
		var changed []changedGroup
		for _, gk := range gks {
			g := byGroup[gk]
			ids := make([]string, len(g))
			for i, e := range g {
				ids[i] = e.ID
			}
			plan.groupEntryIDs[gk] = ids
			sig := mergeGroupSig(g)
			if (cp != nil && cp.HasMergeGroup(gk)) || (s.MergeGroupSigs != nil && s.MergeGroupSigs[gk] == sig) {
				plan.skippedGroups++
				continue
			}
			changed = append(changed, changedGroup{key: gk, entries: g})
		}
		if len(changed) == 0 {
			continue
		}

		if f == entry.People {
			// A person's card classes are never mixed with another person's.
			for _, cg := range changed {
				g := cg.entries
				part := 0
				for len(g) > 0 {
					n := min(len(g), mergeBatch)
					chunk := g[:n]
					g = g[n:]
					var finalOf []string
					if len(g) == 0 {
						finalOf = []string{cg.key}
					}
					label := cg.key
					if part > 0 || len(g) > 0 {
						label = fmt.Sprintf("%s#%d", cg.key, part)
					}
					if len(chunk) >= 2 {
						plan.batches = append(plan.batches, makeBatch(f, label, []string{cg.key}, finalOf, chunk))
					}
					part++
				}
			}
			continue
		}

		var curEntries []*entry.Entry
		var curKeys []string
		flushCur := func() {
			if len(curEntries) >= 2 {
				label := curKeys[0]
				if len(curKeys) > 1 {
					label = fmt.Sprintf("%s (+%d)", curKeys[0], len(curKeys)-1)
				}
				plan.batches = append(plan.batches, makeBatch(f, label, curKeys, curKeys, curEntries))
			}
			curEntries = nil
			curKeys = nil
		}
		for _, cg := range changed {
			g := cg.entries
			if len(g) > mergeBatch {
				flushCur()
				part := 0
				for len(g) > 0 {
					n := min(len(g), mergeBatch)
					chunk := g[:n]
					g = g[n:]
					var finalOf []string
					if len(g) == 0 {
						finalOf = []string{cg.key}
					}
					label := fmt.Sprintf("%s#%d", cg.key, part)
					if len(chunk) >= 2 {
						plan.batches = append(plan.batches, makeBatch(f, label, []string{cg.key}, finalOf, chunk))
					}
					part++
				}
				continue
			}
			if len(curEntries)+len(g) > mergeBatch {
				flushCur()
			}
			curEntries = append(curEntries, g...)
			curKeys = append(curKeys, cg.key)
		}
		flushCur()
	}
	return plan
}

// mergeClasses asks for the groups of classes that are one kind of situation and merges them (locked-store legacy wrapper).
func (c *Curator) mergeClasses(ctx context.Context, m model.Model, run *store.Run) error {
	return c.runMergeClasses(ctx, m, c.today(), run, nil, false)
}

// runMergeClasses executes S03_merge_classes with Dormant exclusion, MergeGroupSigs delta skipping,
// bounded <= 4-worker concurrency, deterministic short-lock CoW application, targeted settlement,
// every-5-batch checkpoint commits, and graceful pause_background checks.
func (c *Curator) runMergeClasses(ctx context.Context, m model.Model, today string, run *store.Run, w *weeklyRunner, lockStore bool) error {
	var cp *WeeklyCheckpoint
	if w != nil {
		cp = w.cp
	}
	if lockStore {
		c.St.Lock()
	}
	plan := buildMergePlan(c.St.S, c.language(), cp)
	if plan.skippedGroups > 0 {
		run.Counts["merge_groups_skipped"] += plan.skippedGroups
	}
	if lockStore {
		c.St.Unlock()
	}
	if len(plan.batches) == 0 {
		return nil
	}
	if w != nil {
		w.setProgress(StageS03MergeClasses, 0, len(plan.batches), "")
	}

	type batchResult struct {
		resp model.Response
		err  error
	}
	workers := c.weeklyWorkers()
	completed := 0
	groupIncomplete := map[string]bool{}
	for start := 0; start < len(plan.batches); start += mergeCommitEvery {
		if err := ctx.Err(); err != nil {
			return err
		}
		if w != nil && !w.dry && c.BackgroundPaused() {
			return ErrBackgroundPaused
		}
		end := min(start+mergeCommitEvery, len(plan.batches))
		wave := plan.batches[start:end]
		results := make([]batchResult, len(wave))

		// Lock-free parallel HTTP model calls (strictly <= 4 workers; zero c.St.S access).
		parallel(ctx, workers, len(wave), func(i int) {
			if ctx.Err() != nil {
				results[i].err = ctx.Err()
				return
			}
			resp, err := m.Complete(ctx, model.Request{
				Step:        "merge",
				Tier:        model.Medium,
				System:      mergePrompt,
				User:        wave[i].reqBody,
				MaxTokens:   mergeMaxTokens,
				Schema:      mergeSchema,
				CacheSystem: model.BatchCache("merge", len(plan.batches) >= 2),
			})
			results[i] = batchResult{resp: resp, err: err}
		})

		// Short-lock deterministic CoW writeback, targeted settlement, MergeGroupSigs update, and checkpoint commit.
		var waveErr error
		if lockStore {
			c.St.Lock()
		}
		c.St.BeginEventBatch()
		if c.St.S.MergeGroupSigs == nil {
			c.St.S.MergeGroupSigs = map[string]string{}
		}
		markIncomplete := func(gks []string) {
			for _, gk := range gks {
				groupIncomplete[gk] = true
				delete(c.St.S.MergeGroupSigs, gk)
			}
		}
		waveTouched := map[string]bool{}
		var sigKeysToUpdate []string
		for i, b := range wave {
			res := results[i]
			if cause, ok := model.SplitCauseOf(res.err); ok {
				if cause == model.SplitCauseRefused {
					run.Counts["merge_refused"]++
				}
				markIncomplete(b.groupKeys)
				if cp != nil {
					for _, gk := range b.finalOf {
						cp.AddMergeGroup(gk)
					}
				}
				completed++
				continue
			}
			if res.err != nil {
				markIncomplete(b.groupKeys)
				if waveErr == nil {
					waveErr = res.err
				}
				continue
			}
			run.Counts["merge_calls"]++
			var out mergeOutput
			if json.Unmarshal([]byte(extractJSON(res.resp.Text)), &out) != nil {
				markIncomplete(b.groupKeys)
				if cp != nil {
					for _, gk := range b.finalOf {
						cp.AddMergeGroup(gk)
					}
				}
				completed++
				continue
			}
			local := make(map[string]*entry.Entry, len(b.localIDs))
			for sid, eid := range b.localIDs {
				if live := c.St.S.Entries[eid]; live != nil {
					local[sid] = live
				}
			}
			touched := c.applyMerges(local, out.Kinds, today, run)
			for id := range touched {
				waveTouched[id] = true
			}
			sigKeysToUpdate = append(sigKeysToUpdate, b.finalOf...)
			if cp != nil {
				for _, gk := range b.finalOf {
					cp.AddMergeGroup(gk)
				}
			}
			completed++
		}
		// Settle only the classes touched by this wave BEFORE computing post-merge signatures so e.Updated
		// reflects settled status and subsequent unchanged runs hit MergeGroupSigs with 0 model calls.
		if len(waveTouched) > 0 {
			c.settleSubset(today, run, expandTouchedWithAncestors(c.St.S, waveTouched))
		} else if c.applicabilityMergeMode() == ApplicabilityMergeShadow {
			c.flushShadowRun(run, nil)
		}
		// Do not advance MergeGroupSigs for any group with a skipped or failed batch in this run.
		for _, gk := range sigKeysToUpdate {
			if groupIncomplete[gk] {
				continue
			}
			ids := plan.groupEntryIDs[gk]
			surviving := make([]*entry.Entry, 0, len(ids))
			for _, eid := range ids {
				if e := c.St.S.Entries[eid]; mergeEligible(e) {
					surviving = append(surviving, e)
				}
			}
			c.St.S.MergeGroupSigs[gk] = mergeGroupSig(surviving)
		}
		if err := c.St.EndEventBatch(); err != nil {
			c.logf("merge event flush: %v", err)
		}
		var commitErr error
		if w != nil {
			w.cp.Stage = StageS03MergeClasses
			commitErr = w.commitLocked(false)
		}
		if lockStore {
			c.St.Unlock()
		}
		if w != nil {
			lastLabel := wave[len(wave)-1].label
			w.setProgress(StageS03MergeClasses, completed, len(plan.batches), lastLabel)
		}
		if commitErr != nil {
			return weeklyCommitError{err: commitErr}
		}
		if w != nil && c.WeeklyHook != nil {
			if herr := c.WeeklyHook(StageS03MergeClasses, cp.Clone()); herr != nil {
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

// applyMerges checks and applies the model's kinds: ids it was shown, each class in one kind only, one person per
// kind, the user's own class kept rather than merged away. The agreeing classes of a kind are merged into the most
// seen (or the user's); the kept class takes the kind's situation and text unless the user wrote it; a kind of one
// class only widens that class's situation. Conflicting classes are left apart. Returns the set of entry IDs touched.
func (c *Curator) applyMerges(local map[string]*entry.Entry, kinds []mergeKind, today string, run *store.Run) map[string]bool {
	mode := c.applicabilityMergeMode()
	c.noteApplicabilityMergeCoercion(run)
	used := map[string]bool{}
	touched := map[string]bool{}
	shadowAvoided := 0
	for _, k := range kinds {
		var members []*entry.Entry
		for _, id := range k.Classes {
			if e := local[id]; e != nil && !used[id] && e.Live() {
				members = append(members, e)
				used[id] = true
			}
		}
		for _, id := range k.Conflicting {
			used[id] = true
		}
		if len(members) == 0 {
			continue
		}
		if len(members) > 1 && waysFacet(members[0].Facet) && listOfPoints(k.Text) {
			// The kind's sentence strings alternatives together ("A, or B, or C"): what the classes share is not one
			// default way, and the merged class would say nothing the assistant can act on. They stay apart. (A
			// machine's or a person's classes may list several points about the same object.)
			run.Counts["merges_refused_list"]++
			continue
		}
		keep := members[0]
		for _, e := range members {
			switch {
			case userTouched(e) && !userTouched(keep):
				keep = e
			case userTouched(e) == userTouched(keep) && (e.Count > keep.Count || e.Count == keep.Count && e.ID < keep.ID):
				keep = e
			}
		}
		if mode == ApplicabilityMergeOn {
			var memberIDs, relatedIDs []string
			for _, e := range members {
				memberIDs = append(memberIDs, e.ID)
				if e.ID != keep.ID && e.Person == keep.Person && !userTouched(e) {
					relatedIDs = append(relatedIDs, e.ID)
				}
			}
			sit := strings.TrimSpace(k.Situation)
			t := strings.TrimSpace(k.Text)
			textWouldChange := !userTouched(keep) && t != "" && t != keep.Text && !tombstoned(c.St.S, keep.Facet, t, keep.Person)
			sitWouldChange := !userTouched(keep) && sit != "" && sit != keep.Situation
			wouldChange := len(relatedIDs) > 0 || sitWouldChange || textWouldChange
			if !wouldChange {
				continue
			}
			cites := collectEntryCitations(c.St.S, members...)
			period := run.Period
			if period == "" {
				period = today
			}
			action := "merge_classes"
			if len(relatedIDs) == 0 {
				if textWouldChange && !sitWouldChange {
					action = "reword_class"
				} else {
					action = "widen_class_situation"
				}
			}
			evRec := PeriodicEvidenceRecord{
				ID:         periodicRecordID("pev", "curate_weekly", period, keep.ID, strings.Join(memberIDs, ",")),
				TargetID:   keep.ID,
				TargetKind: "entry",
				SourceTier: SourceTierPeriodic,
				Pass:       "curate_weekly",
				Period:     period,
				Day:        today,
				Action:     action,
				Summary:    "weekly class merge candidate",
				MemberIDs:  memberIDs,
			}
			var sugPtr *PeriodicSuggestionRecord
			if !allEntriesHistoryOnly(c.St.S, members...) {
				sugPtr = &PeriodicSuggestionRecord{
					ID:         periodicRecordID("psg", "curate_weekly", period, keep.ID, action, strings.Join(relatedIDs, ",")),
					TargetID:   keep.ID,
					TargetKind: "entry",
					SourceTier: SourceTierPeriodic,
					Pass:       "curate_weekly",
					Period:     period,
					Day:        today,
					Action:     action,
					RelatedIDs: relatedIDs,
					Reason:     clip(strings.TrimSpace(k.Reason), 120),
				}
			}
			evW, sugW := c.recordPeriodicSidecars(&evRec, sugPtr, cites, memberIDs)
			if evW {
				run.Counts["periodic_merge_evidence"]++
			}
			if sugW {
				run.Counts["periodic_merge_suggestions"]++
			}
			continue
		}
		why := "same kind of situation: " + clip(strings.TrimSpace(k.Reason), 100)
		merged := 0
		for _, e := range members {
			if e == keep || e.Person != keep.Person || userTouched(e) {
				continue
			}
			if err := c.Merge(e.ID, keep.ID, why, run.ID); err == nil {
				merged++
				touched[e.ID] = true
				touched[keep.ID] = true
			}
		}
		if merged > 0 {
			run.Counts["classes_merged"] += merged
			run.Counts["class_groups"]++
			if fresh := c.St.S.Entries[keep.ID]; fresh != nil {
				keep = fresh
			}
		}
		if userTouched(keep) {
			if merged > 0 {
				shadowAvoided++
			}
			continue
		}
		changed := false
		patch := &entry.EventPatch{}
		sit := strings.TrimSpace(k.Situation)
		t := strings.TrimSpace(k.Text)
		setSit := sit != "" && sit != keep.Situation
		setText := merged > 0 && t != "" && !tombstoned(c.St.S, keep.Facet, t, keep.Person)
		if setSit || setText {
			keep = c.mutateEntryPtr(keep)
			if setSit {
				keep.Situation, changed = sit, true
				patch.Situation = entry.StrPtr(sit)
			}
			if setText {
				keep.Text, changed = t, true
				patch.Text = entry.StrPtr(t)
			}
		}
		if changed {
			now := c.stamp()
			keep.Updated = now
			c.commitPatchAt(entry.EvMerge, keep, "", "kind of situation", run.ID, now, patch)
			run.Counts["classes_generalised"]++
			touched[keep.ID] = true
		}
		if merged > 0 || changed {
			shadowAvoided++
		}
	}
	if mode == ApplicabilityMergeShadow && shadowAvoided > 0 {
		c.recordWeeklyShadowMutationAvoided(run.ID, "merge_classes", shadowAvoided)
	}
	return touched
}

var orWord = regexp.MustCompile(`(?i)\bor\b`)

// listOfPoints: a sentence that joins two or more alternatives with "或" / "or" (three ways or more): a list of
// unrelated points rather than one default way.
func listOfPoints(text string) bool {
	return strings.Count(text, "或") >= 2 || len(orWord.FindAllString(text, -1)) >= 2
}

// waysFacet: a facet whose classes are a kind of situation and one way in it (①③④⑥), not points about an object.
func waysFacet(f entry.Facet) bool {
	return f == entry.Interaction || f == entry.Judgement || f == entry.Workflow || f == entry.Persona
}
