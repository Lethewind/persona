package curate

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memguard"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// Consolidation (design 5.0, 5.2): every new action entry is recalled against the existing entries of its facet and
// scope, the model judges whether it is one more occurrence of one of them, a counter-example, a newer state that
// replaces one, the start of a new class, or a one-off, and the program checks the answer, files it, counts and
// settles the statuses. The model judges meaning, never shared characters, so the assistant's hand-written memory in
// another language is matched all the same.

//go:embed consolidate.md
var consolidatePrompt string

//go:embed consolidate.schema.json
var consolidateSchema []byte

//go:embed abstract.md
var abstractPrompt string

//go:embed abstract.schema.json
var abstractSchema []byte

//go:embed review.md
var reviewPrompt string

//go:embed review.schema.json
var reviewSchema []byte

// ConsolidatePrompt is the version of the consolidation prompts, recorded with what they made.
const ConsolidatePrompt = "consolidate/2"

// Limits of the consolidation calls: inputs cut to a conservative window (5.0), no long context assumed.
const (
	recallTop              = 20    // entries of other types each new one is compared with, by likeness
	recallAll              = 60    // a facet with at most this many entries shows all of them; beyond, all of the same type
	consolidateBatchItems  = 12    // new entries per call
	consolidateBatchTokens = 10000 // the input of one call
	consolidateMaxTokens   = 16384
	sameClass              = 0.85 // bigram Jaccard of two class texts that the hard check takes for one
)

// facetMeaning tells the model what a facet is about (instructions are in English; texts are in the target language).
var facetMeaning = map[entry.Facet]string{
	entry.Interaction: "how the user wants the AI to work with them: asking, reporting, taking on tasks, when not to interrupt, tone and form",
	entry.Tools:       "how the AI works with machines, tools, runtimes, models and gateways: how to reach them, what fails and how it was got around",
	entry.Judgement:   "the user's default choices at a fork: what they choose, what they do not, and why",
	entry.Workflow:    "how the user handles a kind of task: their steps and ways, and why",
	entry.World:       "facts about the world around the user: who is responsible for what, what is blocked where, what a word means, relations",
	entry.People:      "one person the user deals with: facts, what the user said about them, how they work, commitments",
	entry.Persona:     "the user as a person: role, responsibilities, situation, current work, goals, what they value, preferences",
}

// CardFiler lets the people package (P9) place a card line (⑤′ action) by its own card dimensions: the class it
// belongs to, or a fresh class to start. ok false leaves it to the model's judgement like every other facet.
type CardFiler interface {
	CardClass(s *store.State, a *entry.Entry) (classID string, fresh *entry.Entry, ok bool)
}

// isPendingAction reports whether e is an unfiled, live action seen by day that is neither standalone nor a
// counter-example. Shared by both full-corpus pending() and the streaming Daily consolidation pass.
func isPendingAction(e *entry.Entry, day string) bool {
	if e == nil || e.Grain != entry.Action || !e.Live() || e.Parent != "" || e.First > day {
		return false
	}
	return !slices.ContainsFunc(e.Flags, func(f string) bool {
		_, counter := cutPrefix(f, flagCounterOf)
		return f == flagStandalone || counter
	})
}

// pending are the action entries not looked at yet, seen by day, by facet: not filed, not a counter-example, not a
// one-off already, live. World relations are classes already and are not pending.
func pending(s *store.State, day string) map[entry.Facet][]*entry.Entry {
	out := map[entry.Facet][]*entry.Entry{}
	for _, e := range s.Entries {
		if !isPendingAction(e, day) {
			continue
		}
		out[e.Facet] = append(out[e.Facet], e)
	}
	for f := range out {
		sort.Slice(out[f], func(i, j int) bool { // by type, so that a batch shares its candidates
			if ti, tj := norm.Q(out[f][i].Type), norm.Q(out[f][j].Type); ti != tj {
				return ti < tj
			}
			if out[f][i].First != out[f][j].First {
				return out[f][i].First < out[f][j].First
			}
			return out[f][i].ID < out[f][j].ID
		})
	}
	return out
}

// overlaps says whether two entries hold in a common place: a global scope overlaps every scope.
func overlaps(a, b []entry.Scope) bool {
	if len(a) == 0 || len(b) == 0 {
		return true
	}
	for _, x := range a {
		for _, y := range b {
			if x.Kind == entry.ScopeGlobal || y.Kind == entry.ScopeGlobal || x.Kind == y.Kind && norm.Q(x.Name) == norm.Q(y.Name) {
				return true
			}
		}
	}
	return false
}

// SimulateDailyReadOnlyPass exercises the read-only matching/grouping workload of a Daily consolidation pass
// (pending action scan + candidatePool lookups) without mutating s or calling any model (used by memprof -mode daily).
// When s has an unloaded on-disk cold tier, it streams cold entries in fixed batches without calling AcquireCold.
func SimulateDailyReadOnlyPass(s *store.State, day string) (pendingActions, candidateMatches int) {
	st := SimulateDailyReadOnlyPassDetailed(s, day)
	return st.PendingActions, st.CandidateMatches
}

// isCandidateFor reports whether existing entry e is in action a's candidatePool (single source of truth shared by
// candidatePool and the streaming Daily cold pass so fuzzy matching and filing semantics stay 100% identical).
func isCandidateFor(e, a *entry.Entry) bool {
	if e == nil || a == nil || e.ID == a.ID || e.Facet != a.Facet || e.MergedInto != "" || e.ValidTo != "" || e.Status == entry.Retired {
		return false
	}
	own := e.Origin != entry.Behavior && e.Origin != ""
	switch a.Facet {
	case entry.World:
		// facts about the same subject seen before it, and the subject's relations (a fact may end one)
		if e.First > a.First || (a.Subject != "" && e.Subject != a.Subject) || e.Grain == entry.Abstract ||
			(e.Grain == entry.Class && (e.Predicate == "" || a.Subject == "")) {
			return false
		}
	case entry.People:
		if e.Person != a.Person || (e.Grain != entry.Class && !own) {
			return false
		}
	default:
		if e.Grain != entry.Class && !own {
			return false
		}
	}
	if a.Facet != entry.World && a.Facet != entry.People && !overlaps(e.Scopes, a.Scopes) {
		return false
	}
	return true
}

// candidatePool is what an action may be filed under: entries of its facet and scope (for a person's card line, of
// the same person; for a fact, the facts about the same subject), the user's own and the hand-written ones included,
// and deleted ones (filing into one drops the action: the same content again).
func candidatePool(s *store.State, a *entry.Entry) []*entry.Entry {
	var out []*entry.Entry
	for _, e := range s.Entries {
		if !isCandidateFor(e, a) {
			continue
		}
		out = append(out, e)
	}
	return out
}

// recallScore computes the consolidation candidate ranking score for existing entry e against action a.
// Shared by full-corpus recall() and streamingRecallAcc so candidate selection is bit-for-bit identical.
func recallScore(a *entry.Entry, aBigrams norm.BigramSet, aObjQ string, e *entry.Entry) float64 {
	v := 3 * norm.JaccardSets(aBigrams, norm.NewBigramSet(e.Text+e.Situation+e.Choice))
	if a.Object != "" && aObjQ == norm.Q(e.Object) {
		v += 2
	}
	if e.Origin == entry.SelfReport {
		v += 1 // few, and often in another language: shown first among equals
	}
	return v + 0.5*math.Log1p(float64(e.Count))
}

// recall picks the existing entries an action is compared with. A facet with few entries shows all of them; beyond
// that, every entry of the action's type (or of the type of the class most like it), and the top recallTop of the
// others by type, object, likeness and count. The model judges sameness of situation: the score only decides what it
// is shown, and an entry worded quite differently is shown all the same when it is of the type.
func recall(s *store.State, a *entry.Entry, top int) []*entry.Entry {
	pool := candidatePool(s, a)
	if len(pool) > recallAll {
		aBigrams := norm.NewBigramSet(a.Text + a.Situation + a.Choice)
		aObjQ := ""
		if a.Object != "" {
			aObjQ = norm.Q(a.Object)
		}
		scored := make([]scoredCand, len(pool))
		for i, e := range pool {
			scored[i] = scoredCand{e: e, score: recallScore(a, aBigrams, aObjQ, e)}
		}
		sort.SliceStable(scored, func(i, j int) bool {
			return scoredCandBetter(scored[i], scored[j])
		})
		for i, sc := range scored {
			pool[i] = sc.e
		}
		types := map[string]bool{}
		if t := norm.Q(resolveType(s, a.Facet, a.Type)); t != "" {
			types[t] = true
		}
		if t := norm.Q(pool[0].Type); t != "" {
			types[t] = true // the type of the most alike
		}
		var same, rest []*entry.Entry
		for _, e := range pool {
			if types[norm.Q(resolveType(s, e.Facet, e.Type))] && len(same) < recallAll-top {
				same = append(same, e)
			} else if len(rest) < top {
				rest = append(rest, e)
			}
		}
		pool = append(same, rest...)
	}
	sort.Slice(pool, func(i, j int) bool { return pool[i].ID < pool[j].ID })
	return pool
}

// The input and answer of a consolidation call.
type (
	consItem struct {
		ID         string   `json:"id"`
		Type       string   `json:"type,omitempty"`
		Text       string   `json:"text"`
		Situation  string   `json:"situation,omitempty"`
		Choice     string   `json:"choice,omitempty"`
		Rejected   string   `json:"rejected,omitempty"`
		Why        string   `json:"why,omitempty"`
		Object     string   `json:"object,omitempty"`
		Pitfall    string   `json:"pitfall,omitempty"`
		Fix        string   `json:"fix,omitempty"`
		Part       string   `json:"part,omitempty"`
		Day        string   `json:"day"`
		Quotes     []string `json:"quotes,omitempty"`
		Candidates []string `json:"candidates"`
	}
	consEntry struct {
		ID          string `json:"id"`
		Grain       string `json:"grain"`
		Type        string `json:"type,omitempty"`
		Text        string `json:"text"`
		Situation   string `json:"situation,omitempty"`
		Choice      string `json:"choice,omitempty"`
		Object      string `json:"object,omitempty"`
		Count       int    `json:"count"`
		Handwritten bool   `json:"handwritten,omitempty"`
		Deleted     bool   `json:"deleted,omitempty"`
	}
	consInput struct {
		Facet   string      `json:"facet"`
		Meaning string      `json:"facet_meaning"`
		Lang    string      `json:"language"`
		Rule    string      `json:"rule"`
		Types   []string    `json:"types"`
		Items   []consItem  `json:"items"`
		Entries []consEntry `json:"entries"`
	}
	consNew struct {
		Key       string `json:"key"`
		Type      string `json:"type"`
		Text      string `json:"text"`
		Situation string `json:"situation,omitempty"`
		Choice    string `json:"choice,omitempty"`
		Rejected  string `json:"rejected,omitempty"`
		Why       string `json:"why,omitempty"`
		Exception string `json:"exception,omitempty"`
		Object    string `json:"object,omitempty"`
	}
	consDecision struct {
		Item   string   `json:"item"`
		Action string   `json:"action"`
		Entry  string   `json:"entry,omitempty"`
		Reason string   `json:"reason"`
		New    *consNew `json:"new,omitempty"`
	}
	consOutput struct {
		Decisions []consDecision `json:"decisions"`
	}
)

func quotesOf(s *store.State, e *entry.Entry, n int) []string {
	var out []string
	for _, ev := range s.EntryEvidence(e) {
		if q := strings.TrimSpace(s.QuoteOf(ev)); q != "" && len(out) < n {
			out = append(out, clip(q, 160))
		}
	}
	return out
}

// Consolidate files every pending action seen by day (design 5.0 steps 1–4) and settles the statuses. Without a
// model nothing is judged: the actions wait for the next run with one. Call it with the store's lock held.
//
// With Workers > 1 the facets are judged at once (0.2.0-beta.41): each facet's batches stay in order (a batch recalls
// what the one before it filed), and up to Workers facets have a call out at a time. Building a batch and applying
// its answer read and change the state, so they take turns under one lock; only the model calls overlap. The process
// limiter (model.Limiter) still caps the calls at 4 at once and 20 a minute, with the scheduled passes first.
func (c *Curator) Consolidate(ctx context.Context, m model.Model, day string, run *store.Run) error {
	return c.consolidateWithTouched(ctx, m, day, run, nil)
}

func (c *Curator) consolidateWithTouched(ctx context.Context, m model.Model, day string, run *store.Run, touched map[string]bool) error {
	return c.consolidateExec(ctx, m, day, run, touched, false, false)
}

// consolidateUnlocked runs Consolidate without holding c.St.Lock() across model calls: each batch takes a short
// lock to snapshot its inputs and a short lock to apply decisions, honoring pause_background at batch boundaries.
func (c *Curator) consolidateUnlocked(ctx context.Context, m model.Model, day string, run *store.Run, checkPause bool) error {
	return c.consolidateExec(ctx, m, day, run, nil, true, checkPause)
}

func (c *Curator) consolidateExec(ctx context.Context, m model.Model, day string, run *store.Run, touched map[string]bool, lockStore, checkPause bool) error {
	if c.St != nil && c.St.HasColdTier() && !c.St.ColdLoaded() {
		return c.consolidateStreamingExec(ctx, m, day, run, touched, lockStore, checkPause)
	}
	var consTouched map[string]bool
	if touched != nil {
		consTouched = make(map[string]bool, len(touched))
		for id := range touched {
			consTouched[id] = true
		}
	}
	type job struct {
		f  entry.Facet
		as []*entry.Entry
	}
	var jobs []job

	if lockStore {
		c.St.Lock()
	}
	s := c.St.S
	c.St.BeginEventBatch()
	c.noteActiveDays(day)
	c.seedTypes()
	for _, f := range entry.Facets {
		as := pending(s, day)[f]
		if len(as) == 0 {
			continue
		}
		if consTouched != nil {
			for _, a := range as {
				consTouched[a.ID] = true
			}
		}
		run.Counts["consolidate_pending"] += len(as)
		if f == entry.People && c.Cards != nil {
			as = c.fileCards(as, run)
		}
		if m != nil && len(as) > 0 {
			jobs = append(jobs, job{f, as})
		}
	}
	if err := c.St.EndEventBatch(); err != nil {
		c.logf("event log flush: %v", err)
	}
	if lockStore {
		c.St.Unlock()
	}

	j := &consJudge{c: c, m: m, day: day, run: run, lockStore: lockStore, checkPause: checkPause}
	jctx, cancel := context.WithCancel(ctx)
	defer cancel()
	workers := c.weeklyWorkers()
	if !lockStore {
		workers = max(1, c.Workers)
	}
	multipleFacets := len(jobs) >= 2
	parallel(jctx, workers, len(jobs), func(i int) {
		// Store entry IDs rather than raw pointers when unlocked so CoW replacements are always resolved fresh.
		ids := make([]string, len(jobs[i].as))
		for idx, a := range jobs[i].as {
			ids[idx] = a.ID
		}
		batchNo := 0
		for len(ids) > 0 && jctx.Err() == nil {
			if checkPause && c.BackgroundPaused() {
				j.setStop(ErrBackgroundPaused)
				cancel()
				return
			}
			if lockStore {
				memguard.EnsureHeadroomThrottled()
			}
			j.lockState()
			var live []*entry.Entry
			for _, id := range ids {
				if e := c.St.S.Entries[id]; e != nil && e.Live() && e.Parent == "" && !slices.Contains(e.Flags, flagStandalone) {
					live = append(live, e)
				}
			}
			if len(live) == 0 {
				j.unlockState()
				break
			}
			batch := c.consBatch(live)
			batchIDs := make([]string, len(batch))
			for idx, e := range batch {
				batchIDs[idx] = e.ID
			}
			rem := make([]string, len(live)-len(batch))
			for idx, e := range live[len(batch):] {
				rem[idx] = e.ID
			}
			j.unlockState()
			ids = rem
			cacheMore := multipleFacets || batchNo > 0 || len(rem) > 0
			if err := j.judgeIDs(jctx, jobs[i].f, batchIDs, cacheMore); err != nil {
				switch {
				case errors.Is(err, ErrBackgroundPaused):
					j.setStop(ErrBackgroundPaused)
					cancel()
				case errors.Is(err, model.ErrPaused), errors.Is(err, model.ErrUnavailable):
					j.setStop(err)
					cancel()
				case jctx.Err() != nil:
				default:
					j.lockState()
					run.Notes = append(run.Notes, fmt.Sprintf("整理（%s）：%v", jobs[i].f, err))
					run.Counts["consolidate_errors"]++
					j.unlockState()
				}
			}
			batchNo++
		}
	})
	stop := j.getStop()
	if errors.Is(stop, ErrBackgroundPaused) {
		return ErrBackgroundPaused
	}
	if errors.Is(stop, model.ErrPaused) {
		if lockStore {
			c.St.Lock()
		}
		run.Notes = append(run.Notes, "整理：模型等闸，新条目留到下次归档")
		if lockStore {
			c.St.Unlock()
		}
		return nil
	}
	if stop != nil {
		if lockStore {
			c.St.Lock()
		}
		run.Notes = append(run.Notes, "整理：模型不可用，新条目留到下次归档")
		if lockStore {
			c.St.Unlock()
		}
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if lockStore {
		c.St.Lock()
		defer c.St.Unlock()
	}
	c.St.BeginEventBatch()
	defer func() {
		if err := c.St.EndEventBatch(); err != nil {
			c.logf("event log flush: %v", err)
		}
	}()
	c.cleanRelations(run)
	c.learnTypes(run)
	// Guard against historical rerun/backfill status ping-pong: when day < latestActiveDay, settle only touched
	// entries (plus their parent classes/abstracts) at effectiveToday = maxDay(day, latestActiveDay).
	if latest := latestActiveDayOf(c.St.S); latest != "" && day < latest && consTouched != nil {
		c.settleSubset(day, run, expandTouchedWithAncestors(c.St.S, consTouched))
	} else {
		c.settleAll(day, run)
	}
	return nil
}

// fileCards lets the card filer place what it can; the rest is returned for the model.
func (c *Curator) fileCards(as []*entry.Entry, run *store.Run) []*entry.Entry {
	var rest []*entry.Entry
	for _, a := range as {
		id, fresh, ok := c.Cards.CardClass(c.St.S, a)
		switch {
		case !ok:
			rest = append(rest, a)
			continue
		case id == "" && fresh != nil:
			fresh.Facet, fresh.Grain, fresh.Person = entry.People, entry.Class, a.Person
			id = c.create(fresh, run.ID).ID
		}
		if id != "" && c.File(a.ID, id, run.ID) == nil {
			run.Counts["consolidate_card_filed"]++
		}
	}
	return rest
}

// consBatch takes the next actions that fit one call: the items and the union of their candidates within the budget.
func (c *Curator) consBatch(as []*entry.Entry) []*entry.Entry {
	size := 0
	shown := map[string]bool{}
	for i, a := range as {
		t := norm.Tokens(a.Text+a.Situation+a.Choice+a.Why) + 120
		var fresh []string
		for _, e := range recall(c.St.S, a, recallTop) {
			if !shown[e.ID] {
				fresh = append(fresh, e.ID)
				t += norm.Tokens(e.Shown()+e.Situation+e.Choice) + 30
			}
		}
		if i > 0 && (i >= consolidateBatchItems || size+t > consolidateBatchTokens) {
			return as[:i]
		}
		for _, id := range fresh {
			shown[id] = true
		}
		size += t
	}
	return as
}

// consJudge judges the batches of a consolidation, one facet per goroutine; lockState guards the state and the run.
type consJudge struct {
	c          *Curator
	m          model.Model
	day        string
	run        *store.Run
	lockStore  bool
	checkPause bool
	mu         sync.Mutex
	stopMu     sync.Mutex
	stop       error // the model paused or went away, or pause_background triggered: no more batches
}

func (j *consJudge) lockState() {
	if j.lockStore {
		j.c.St.Lock()
	} else {
		j.mu.Lock()
	}
}

func (j *consJudge) unlockState() {
	if j.lockStore {
		j.c.St.Unlock()
	} else {
		j.mu.Unlock()
	}
}

func (j *consJudge) setStop(err error) {
	j.stopMu.Lock()
	if j.stop == nil {
		j.stop = err
	}
	j.stopMu.Unlock()
}

func (j *consJudge) getStop() error {
	j.stopMu.Lock()
	defer j.stopMu.Unlock()
	return j.stop
}

// judgeIDs asks the model about a batch of one facet's actions and applies the checked answer. A batch the model
// declines is split; a single action it declines is left standing alone. The call is made without any state lock.
func (j *consJudge) judgeIDs(ctx context.Context, f entry.Facet, batchIDs []string, multiple bool) error {
	if j.checkPause && j.c.BackgroundPaused() {
		return ErrBackgroundPaused
	}
	c, run := j.c, j.run
	j.lockState()
	s := c.St.S
	var batch []*entry.Entry
	for _, id := range batchIDs {
		if a := s.Entries[id]; a != nil && a.Live() {
			batch = append(batch, a)
		}
	}
	if len(batch) == 0 {
		j.unlockState()
		return nil
	}
	in := consInput{Facet: string(f), Meaning: facetMeaning[f], Lang: c.language(), Types: c.typeNames(f), Rule: mergeRule[f], Entries: []consEntry{}}
	local := map[string]string{} // short id → entry id
	short := map[string]string{} // entry id → short id
	allowed := map[string][]string{}
	liveIDs := make([]string, len(batch))
	for i, a := range batch {
		liveIDs[i] = a.ID
		it := consItem{ID: fmt.Sprintf("a%d", i+1), Type: a.Type, Text: a.Text, Situation: a.Situation, Choice: a.Choice, Rejected: a.Rejected,
			Why: a.Why, Object: a.Object, Pitfall: a.Pitfall, Fix: a.Fix, Part: a.Part, Day: a.First, Quotes: quotesOf(s, a, 2), Candidates: []string{}}
		for _, e := range recall(s, a, recallTop) {
			id, ok := short[e.ID]
			if !ok {
				id = fmt.Sprintf("e%d", len(short)+1)
				short[e.ID], local[id] = id, e.ID
				in.Entries = append(in.Entries, consEntry{ID: id, Grain: string(e.Grain), Type: e.Type, Text: e.Shown(), Situation: e.Situation,
					Choice: e.Choice, Object: e.Object, Count: e.Count, Handwritten: e.Origin == entry.Handwritten, Deleted: e.Deleted})
			}
			it.Candidates = append(it.Candidates, id)
		}
		local[it.ID] = a.ID
		allowed[it.ID] = it.Candidates
		in.Items = append(in.Items, it)
	}
	body, _ := json.Marshal(in)
	j.unlockState()
	resp, err := j.m.Complete(ctx, model.Request{Step: "consolidate", Tier: model.Small, System: consolidatePrompt, User: string(body),
		MaxTokens: consolidateMaxTokens, Schema: consolidateSchema, CacheSystem: model.BatchCache("consolidate", multiple)})
	if cause, ok := model.SplitCauseOf(err); ok {
		j.lockState()
		if cause == model.SplitCauseRefused {
			run.Counts["consolidate_refused"]++
			run.Counts["consolidate_refused_skipped"] += len(liveIDs)
			c.St.BeginEventBatch()
			for _, id := range liveIDs {
				if a := c.St.S.Entries[id]; a != nil && a.Live() {
					c.standalone(a, cause, run)
				}
			}
			_ = c.St.EndEventBatch()
			c.logf("consolidate: refused batch of %d item(s), skipped without splitting", len(liveIDs))
			j.unlockState()
			return nil
		}
		run.Counts["consolidate_unreadable"]++
		if len(liveIDs) == 1 {
			run.Counts["consolidate_unreadable_pending"]++
			c.logf("consolidate %s: single item unreadable, left pending for next pass", liveIDs[0])
			j.unlockState()
			return nil
		}
		j.unlockState()
		half := len(liveIDs) / 2
		if err := j.judgeIDs(ctx, f, liveIDs[:half], multiple); err != nil {
			return err
		}
		return j.judgeIDs(ctx, f, liveIDs[half:], multiple)
	}
	if err != nil {
		return err
	}
	var out consOutput
	if err := json.Unmarshal([]byte(extractJSON(resp.Text)), &out); err != nil {
		j.lockState()
		run.Counts["consolidate_calls"]++
		j.unlockState()
		return fmt.Errorf("consolidation answer: %w", err)
	}
	j.lockState()
	defer j.unlockState()
	c.St.BeginEventBatch()
	defer func() { _ = c.St.EndEventBatch() }()
	run.Counts["consolidate_calls"]++
	liveBatch := make([]*entry.Entry, 0, len(liveIDs))
	for _, id := range liveIDs {
		if a := c.St.S.Entries[id]; a != nil {
			liveBatch = append(liveBatch, a)
		}
	}
	c.applyDecisions(f, liveBatch, out.Decisions, local, allowed, run)
	return nil
}

// parallel runs fn(0..n-1) on up to workers goroutines (in order on this one when workers ≤ 1), and waits; once ctx
// ends no more are started.
func parallel(ctx context.Context, workers, n int, fn func(i int)) {
	if workers <= 1 {
		for i := 0; i < n && ctx.Err() == nil; i++ {
			fn(i)
		}
		return
	}
	next := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < min(workers, n); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				fn(i)
			}
		}()
	}
	for i := 0; i < n && ctx.Err() == nil; i++ {
		next <- i
	}
	close(next)
	wg.Wait()
}

// extractJSON cuts the outermost JSON object out of an answer that may carry text around it.
func extractJSON(t string) string {
	i, j := strings.Index(t, "{"), strings.LastIndex(t, "}")
	if i < 0 || j < i {
		return t
	}
	return t[i : j+1]
}

// applyDecisions is the hard check and the filing (5.0 steps 2–3): every action is handled exactly once (the first
// answer for it counts, an action with none waits for the next run), an entry named must be one it was shown, a new
// class whose name or text is an existing class's is filed there instead, and a new class the user deleted before is
// not made again.
func (c *Curator) applyDecisions(f entry.Facet, batch []*entry.Entry, ds []consDecision, local map[string]string, allowed map[string][]string,
	run *store.Run) {
	s := c.St.S
	done := map[string]bool{}
	byKey := map[string]string{} // new class key → class id made in this batch
	for _, d := range ds {
		aid := local[d.Item]
		a := s.Entries[aid]
		if a == nil || done[d.Item] {
			run.Counts["consolidate_answer_dropped"]++
			continue
		}
		done[d.Item] = true
		target := ""
		if d.Entry != "" {
			if !slices.Contains(allowed[d.Item], d.Entry) {
				if d.Action == "file" || d.Action == "counter" || d.Action == "replaces" {
					run.Counts["consolidate_bad_target"]++
					d.Action = "none" // named something it was not shown: not trusted
				}
			} else {
				target = local[d.Entry]
			}
		}
		why := clip(strings.TrimSpace(d.Reason), 120)
		switch d.Action {
		case "file":
			c.fileInto(a, s.Entries[target], why, run)
		case "counter":
			t := s.Entries[target]
			if t == nil {
				c.standalone(a, "no target", run)
				break
			}
			if t.Grain == entry.Action { // facts that disagree: both kept, the knowledge base's conflict flow decides
				a = c.mutateEntryPtr(a)
				conflictFlag := "conflicts_with:" + t.ID
				a.Flags = appendFlag(a.Flags, conflictFlag)
				c.standaloneWithFlags(a, "conflict", run, []string{conflictFlag})
				run.Counts["consolidate_conflict"]++
				break
			}
			if err := c.Counter(a.ID, t.ID, run.ID); err == nil {
				run.Counts["consolidate_counter"]++
			}
		case "replaces":
			t := s.Entries[target]
			if t == nil {
				c.standalone(a, "no target", run)
				break
			}
			if err := c.Invalidate(t.ID, a.ID, a.First, run.ID); err != nil {
				run.Counts["consolidate_protected"]++
				c.standalone(a, "protected", run)
				break
			}
			run.Counts["consolidate_replaced"]++
			if f == entry.World || t.Grain == entry.Action {
				c.standalone(a, "replaces", run)
				break
			}
			nc := &consNew{Type: t.Type, Text: a.Text, Situation: a.Situation, Choice: a.Choice, Rejected: a.Rejected, Why: a.Why,
				Exception: a.Exception, Object: a.Object}
			c.newClass(a, nc, byKey, run)
		case "new":
			if f == entry.World || d.New == nil || strings.TrimSpace(d.New.Text) == "" {
				c.standalone(a, "fact", run)
				break
			}
			c.newClass(a, d.New, byKey, run)
		default:
			c.standalone(a, "one-off", run)
		}
	}
	for i := range batch {
		if !done[fmt.Sprintf("a%d", i+1)] {
			run.Counts["consolidate_unanswered"]++
		}
	}
}

// fileInto files an action under the target: into a deleted entry it is dropped (the user threw the same content
// away), into a fact it is merged (the same fact once more).
func (c *Curator) fileInto(a, t *entry.Entry, why string, run *store.Run) {
	switch {
	case t == nil:
		c.standalone(a, "no target", run)
	case t.Deleted:
		c.dropTombstoned(a, run)
	case markedWrong(t):
		c.afterWrong(a, t, run)
	case t.Grain == entry.Action:
		if err := c.Merge(a.ID, t.ID, "same fact: "+why, run.ID); err == nil {
			run.Counts["consolidate_same_fact"]++
		}
	default:
		if err := c.File(a.ID, t.ID, run.ID); err == nil {
			run.Counts["consolidate_filed"]++
			if t.Origin == entry.SelfReport {
				run.Counts["consolidate_self_report_counted"]++
			}
		}
	}
}

// flagOnceWrong marks an entry started beside one the user (or the assistant) marked wrong: "曾被标不对", with the
// wrong entry's id after the colon.
const flagOnceWrong = "once_wrong:"

// markedWrong: the entry's last verdict is wrong (entry.Live is false for it, but it is still a filing target).
func markedWrong(e *entry.Entry) bool {
	n := len(e.Verdicts)
	return n > 0 && e.Verdicts[n-1].Mark == ActWrong
}

// afterWrong files an action the model matched with an entry marked wrong: the wrong entry is a
// counter-example, so new evidence of the same meaning never adds up on it and never brings it back. The action
// starts an entry of its own instead, carrying flagOnceWrong, and has to earn its status from its own evidence; an
// entry of that kind already started beside the same wrong one takes it.
func (c *Curator) afterWrong(a, t *entry.Entry, run *store.Run) {
	run.Counts["consolidate_after_wrong"]++
	mark := flagOnceWrong + t.ID
	for _, id := range sortedKeys(c.St.S.Entries) {
		if e := c.St.S.Entries[id]; e.ID != a.ID && e.Live() && slices.Contains(e.Flags, mark) && e.Facet == a.Facet {
			if e.Grain == entry.Action {
				_ = c.Merge(a.ID, e.ID, "same as an entry started beside a wrong one", run.ID)
			} else {
				_ = c.File(a.ID, e.ID, run.ID)
			}
			return
		}
	}
	if t.Grain == entry.Action { // a fact: the action stands alone, marked
		a = c.mutateEntryPtr(a)
		a.Flags = appendFlag(a.Flags, mark)
		c.standaloneWithFlags(a, "beside an entry marked wrong", run, []string{mark})
		return
	}
	scopes, scopeDefaulted := accumulateScopesForMode(c.applicabilityMergeMode(), ScopeParty{Scopes: slices.Clone(a.Scopes), Defaulted: a.ScopeDefaulted, ExplicitGlobal: EntryHasExplicitGlobalInState(c.St.S, a)})
	k := c.create(&entry.Entry{Facet: a.Facet, Grain: entry.Class, Type: a.Type, Text: a.Text, Situation: a.Situation,
		Choice: a.Choice, Rejected: a.Rejected, Why: a.Why, Exception: a.Exception, Object: a.Object, Pitfall: a.Pitfall, Fix: a.Fix,
		Person: a.Person, Part: a.Part, Inferred: a.Inferred, ReportedOnly: a.ReportedOnly, Domain: a.Domain, Sensitive: a.Sensitive,
		Categories: slices.Clone(a.Categories), OriginSpace: a.OriginSpace,
		Scopes: scopes, ScopeDefaulted: scopeDefaulted,
		Impact: a.Impact, OriginVersion: ConsolidatePrompt, Flags: []string{mark}}, run.ID)
	if markedWrong(k) || k.Deleted { // the action says word for word what was marked wrong: it stands alone, marked
		a = c.mutateEntryPtr(a)
		a.Flags = appendFlag(a.Flags, mark)
		c.standaloneWithFlags(a, "the text of an entry marked wrong", run, []string{mark})
		return
	}
	if err := c.File(a.ID, k.ID, run.ID); err == nil {
		run.Counts["consolidate_filed"]++
	}
}

// newClass makes the class an action starts, after the hard check: a class of this batch with the same key, a
// deleted class's text, or an existing class with the same text or the same type and situation takes it instead.
func (c *Curator) newClass(a *entry.Entry, n *consNew, byKey map[string]string, run *store.Run) {
	s := c.St.S
	text := strings.TrimSpace(n.Text)
	if id := byKey[n.Key]; n.Key != "" && id != "" {
		c.fileInto(a, s.Entries[id], "same new class", run)
		return
	}
	person := ""
	if a.Facet == entry.People {
		person = a.Person
	}
	if tombstoned(s, a.Facet, text, person) {
		c.dropTombstoned(a, run)
		return
	}
	if same := c.sameClass(a, text, n); same != nil {
		if !slices.Contains(same.Flags, flagAutoMerged) {
			same = c.mutateEntryPtr(same)
			same.Flags = appendFlag(same.Flags, flagAutoMerged)
			c.commitPatch(entry.EvFile, same, "", "auto_merged", run.ID, &entry.EventPatch{
				FlagsAdd:    []string{flagAutoMerged},
				KeepUpdated: true,
			})
		}
		c.fileInto(a, same, "same class", run)
		run.Counts["consolidate_hard_merged"]++
		if n.Key != "" {
			byKey[n.Key] = same.ID
		}
		return
	}
	typ := strings.TrimSpace(n.Type)
	if typ == "" {
		typ = a.Type
	}
	scopes, scopeDefaulted := accumulateScopesForMode(c.applicabilityMergeMode(), ScopeParty{Scopes: slices.Clone(a.Scopes), Defaulted: a.ScopeDefaulted, ExplicitGlobal: EntryHasExplicitGlobalInState(s, a)})
	k := c.create(&entry.Entry{Facet: a.Facet, Grain: entry.Class, Type: typ, Text: text, Situation: strings.TrimSpace(n.Situation),
		Choice: strings.TrimSpace(n.Choice), Rejected: strings.TrimSpace(n.Rejected), Why: strings.TrimSpace(n.Why),
		Exception: strings.TrimSpace(n.Exception), Object: firstNonEmpty(strings.TrimSpace(n.Object), a.Object), Pitfall: a.Pitfall, Fix: a.Fix,
		Person: person, Part: a.Part, Inferred: a.Inferred, ReportedOnly: a.ReportedOnly, Domain: a.Domain, Sensitive: a.Sensitive,
		Categories: slices.Clone(a.Categories), OriginSpace: a.OriginSpace,
		Scopes: scopes, ScopeDefaulted: scopeDefaulted,
		Impact: a.Impact, OriginVersion: ConsolidatePrompt}, run.ID)
	c.noteType(a.Facet, typ)
	if n.Key != "" {
		byKey[n.Key] = k.ID
	}
	run.Counts["consolidate_new_class"]++
	c.fileInto(a, k, "new class", run)
}

// sameClass is the hard check's match: a live class of the facet (and person) with the same text, the same type and
// situation, or a text nearly the same, unless the user undid such a merge.
func (c *Curator) sameClass(a *entry.Entry, text string, n *consNew) *entry.Entry {
	var best *entry.Entry
	top := sameClass
	for _, id := range sortedKeys(c.St.S.Entries) {
		e := c.St.S.Entries[id]
		if e.Facet != a.Facet || e.Grain != entry.Class || !e.Live() || slices.Contains(e.Flags, flagNoAutoMerge) ||
			(a.Facet == entry.People && e.Person != a.Person) || !overlaps(e.Scopes, a.Scopes) {
			continue
		}
		if norm.Q(e.Text) == norm.Q(text) || n.Situation != "" && norm.Q(e.Type) == norm.Q(n.Type) && norm.Q(e.Situation) == norm.Q(n.Situation) &&
			norm.Q(e.Choice) == norm.Q(n.Choice) {
			return e
		}
		if j := norm.Jaccard(e.Text, text); j >= top {
			best, top = e, j
		}
	}
	return best
}

func firstNonEmpty(xs ...string) string {
	for _, x := range xs {
		if x != "" {
			return x
		}
	}
	return ""
}

// standalone marks an action looked at and left alone: a one-off, a fact of its own.
func (c *Curator) standalone(a *entry.Entry, why string, run *store.Run) {
	c.standaloneWithFlags(a, why, run, nil)
}

func (c *Curator) standaloneWithFlags(a *entry.Entry, why string, run *store.Run, extraFlags []string) {
	a = c.mutateEntryPtr(a)
	now := c.stamp()
	a.Flags = appendFlag(a.Flags, flagStandalone)
	a.Updated = now
	flags := append([]string{flagStandalone}, extraFlags...)
	c.commitPatchAt(entry.EvFile, a, "", "standalone: "+why, run.ID, now, &entry.EventPatch{
		FlagsAdd: flags,
	})
	run.Counts["consolidate_standalone"]++
}

// dropTombstoned: the action says what the user deleted before: it is deleted too.
func (c *Curator) dropTombstoned(a *entry.Entry, run *store.Run) {
	a = c.mutateEntryPtr(a)
	now := c.stamp()
	a.Deleted = true
	a.Flags = appendFlag(a.Flags, "tombstoned")
	a.Updated = now
	c.commitPatchAt(entry.EvFile, a, "", "tombstoned", run.ID, now, &entry.EventPatch{
		Deleted:  entry.BoolPtr(true),
		FlagsAdd: []string{"tombstoned"},
	})
	run.Counts["consolidate_tombstoned"]++
}

// noteActiveDays adds every day an entry was seen on up to day to the user's active days (4.4): the thresholds count
// these, not the calendar. The day itself is added by the daily pass only when the model read it (MarkActive, E4).
func (c *Curator) noteActiveDays(day string) {
	s := c.St.S
	add := func(d string) {
		if d == "" || len(d) != 10 {
			return
		}
		i := sort.SearchStrings(s.ActiveDays, d)
		if i < len(s.ActiveDays) && s.ActiveDays[i] == d {
			return
		}
		s.ActiveDays = slices.Insert(s.ActiveDays, i, d)
	}
	for _, e := range s.Entries {
		if e.Grain == entry.Action && e.First <= day {
			// Historical-era (era=history) evidence days never enter the global
			// active-day set, including on the non-streaming consolidation path.
			for _, o := range HistoryFreeOccurrencesInState(s, e) {
				if o.day <= day {
					add(o.day)
				}
			}
		}
	}
}

// MarkActive records that the model read day (the daily pass, when it had model output for the day).
func (c *Curator) MarkActive(day string) {
	s := c.St.S
	if !slices.Contains(s.ActiveDays, day) {
		s.ActiveDays = append(s.ActiveDays, day)
		sort.Strings(s.ActiveDays)
	}
}

// basis is the hash of what an entry says: a review holds while it is unchanged.
func basis(e *entry.Entry) string {
	return hash(e.Shown(), e.Situation, e.Choice, e.Default)[:10]
}

func latestActiveDayOf(s *store.State) string {
	if s == nil || len(s.ActiveDays) == 0 {
		return ""
	}
	best := s.ActiveDays[0]
	for _, d := range s.ActiveDays[1:] {
		if d > best {
			best = d
		}
	}
	return best
}

func maxDay(a, b string) string {
	if b > a {
		return b
	}
	return a
}

// expandTouchedWithAncestors includes the parent classes and abstracts of any touched entry IDs so a targeted
// historical settle updates both newly touched actions and their enclosing classes/abstracts.
func expandTouchedWithAncestors(s *store.State, touched map[string]bool) map[string]bool {
	if len(touched) == 0 {
		return touched
	}
	out := make(map[string]bool, len(touched))
	for id := range touched {
		out[id] = true
		cur := s.Entries[id]
		for depth := 0; cur != nil && cur.Parent != "" && depth < 3; depth++ {
			out[cur.Parent] = true
			cur = s.Entries[cur.Parent]
		}
	}
	for id, e := range s.Entries {
		if e == nil || e.Grain == entry.Action || out[id] {
			continue
		}
		if slices.ContainsFunc(e.Members, func(m string) bool { return out[m] }) ||
			slices.ContainsFunc(e.Counters, func(m string) bool { return out[m] }) {
			out[id] = true
		}
	}
	return out
}

// classNeedsRecount reports whether recount(s, e) would modify any derived field on a class/abstract entry.
// Computing this read-only avoids triggering CoW Entry clones for thousands of unchanged classes during settleAll.
func classNeedsRecount(s *store.State, e *entry.Entry, t Tally) bool {
	return classNeedsRecountWithMode(s, e, t, ApplicabilityMergeOff)
}

func classNeedsRecountWithMode(s *store.State, e *entry.Entry, t Tally, mode string) bool {
	return classNeedsRecountWithShadow(s, e, t, mode, nil)
}

func classNeedsRecountWithShadow(s *store.State, e *entry.Entry, t Tally, mode string, shadowCol *curateShadowSettleCollector) bool {
	var memberParties []ScopeParty
	var scopes []entry.Scope
	var defaulted bool
	computedScopes := false
	computeScopes := func() {
		if computedScopes {
			return
		}
		computedScopes = true
		memberParties = make([]ScopeParty, 0, len(e.Members))
		for _, id := range e.Members {
			if m := s.Entries[id]; m != nil {
				memberParties = append(memberParties, scopePartyOfInState(s, m))
			}
		}
		scopes, defaulted = accumulateScopesForMode(mode, scopePartyOfInState(s, e), memberParties...)
		if NormalizeApplicabilityMerge(mode) == ApplicabilityMergeShadow && shadowCol != nil {
			scopedScopes, _ := accumulateScopesScoped(scopePartyOfInState(s, e), memberParties...)
			shadowCol.recordClassScopeDiff(e.ID, scopes, scopedScopes)
		}
	}
	if NormalizeApplicabilityMerge(mode) == ApplicabilityMergeShadow && shadowCol != nil {
		computeScopes()
	}
	if e.Count != len(t.For) || e.Chances != len(t.For)+len(t.Against) {
		return true
	}
	var refs, days []string
	for _, o := range t.For {
		if !slices.Contains(refs, o.ref) {
			refs = append(refs, o.ref)
		}
		if !slices.Contains(days, o.day) {
			days = append(days, o.day)
		}
	}
	sort.Strings(days)
	if e.Sessions != len(refs) || !slices.Equal(e.ActiveDays, days) || !slices.Equal(e.Kinds, t.Kinds) {
		return true
	}
	if len(days) > 0 && (e.First != days[0] || e.Last != days[len(days)-1]) {
		return true
	}
	computeScopes()
	if !slices.Equal(e.Scopes, scopes) || e.ScopeDefaulted != defaulted {
		return true
	}
	if e.Facet == entry.World && e.Predicate != "" && e.SingleSource != (len(refs) < 2) {
		return true
	}
	return false
}

// settleAll recounts the classes and abstract entries and settles every live entry's status as of
// effectiveToday = maxDay(today, latestActiveDayOf(s)) so historical reruns never flip dormant entries back and forth.
func (c *Curator) settleAll(today string, run *store.Run) {
	c.settleSubset(today, run, nil)
}

const (
	claimsShadowExpiredWhy          = "all claim groups expired"
	claimsShadowNotStartedWhy       = "claim group start not yet reached"
	claimsShadowCatExpired          = "claims_expired"
	claimsShadowCatNotStarted       = "claims_not_yet_started"
	claimsShadowCatLegacySuperseded = "legacy_vt_superseded_by_claims"
	claimsShadowCatUnexplained      = "unexplained"
)

// classifyClaimsShadowDiff assigns a claims_read=shadow settlement difference
// to a closed set. The two claim reasons must match SettleWithClaimsSource.
func classifyClaimsShadowDiff(mode string, oldDec, newDec Decision) string {
	switch {
	case newDec.Status == entry.Retired && newDec.Why == claimsShadowExpiredWhy:
		return claimsShadowCatExpired
	case newDec.Status == entry.Candidate && newDec.Why == claimsShadowNotStartedWhy:
		return claimsShadowCatNotStarted
	case mode == ApplicabilityMergeOn && newDec.Status != oldDec.Status &&
		(oldDec.Status == entry.Retired || oldDec.Status == entry.Candidate):
		return claimsShadowCatLegacySuperseded
	default:
		return claimsShadowCatUnexplained
	}
}

// recordClaimsShadowDiff appends one strictly text-free difference line to
// run.Notes and the standard log. Entry text, quotes and Decision.Why values
// must never be included.
func recordClaimsShadowDiff(run *store.Run, id, mode string, oldDec, newDec Decision) {
	line := fmt.Sprintf("claims_read_settle_diff id=%s old=%s new=%s cat=%s",
		id, oldDec.Status, newDec.Status, classifyClaimsShadowDiff(mode, oldDec, newDec))
	if run != nil {
		run.Notes = append(run.Notes, line)
	}
	log.Print(line)
}

func (c *Curator) settleSubset(today string, run *store.Run, onlyIDs map[string]bool) {
	s := c.St.S
	effectiveToday := maxDay(today, latestActiveDayOf(s))
	mode := c.applicabilityMergeMode()
	claimsMode := c.Config().ClaimsReadMode()
	var claimsSrcOn *exitline.ClaimsSource
	if claimsMode != ClaimsReadOff && c.St != nil && strings.TrimSpace(c.St.Dir) != "" {
		loaded, issues, ok, lerr := store.LoadApplicabilityCorrectionsStrict(c.St.Dir)
		if !ok {
			cnt, stopped, reason := store.FormatApplicabilityLogIssues(issues, lerr)
			c.logf("consolidate: applicability-corrections.jsonl unreadable (issues=%d stopped=%t reason=%s); falling back to claims_read=off", cnt, stopped, reason)
			claimsMode = ClaimsReadOff
		} else {
			corrIdx := settle.NewApplicabilityCorrectionIndex(loaded)
			claimsSrcOn = BuildClaimsSource(s, ClaimsReadOn, loaded, corrIdx, true, nil, nil)
		}
	} else if claimsMode != ClaimsReadOff {
		claimsSrcOn = BuildClaimsSource(s, ClaimsReadOn, nil, nil, true, nil, nil)
	}
	var readCache *exitline.ClaimsReadCache
	if claimsSrcOn != nil {
		lookupCache := store.NewEntryLookupCache(s)
		defer lookupCache.Close()
		readCache = exitline.NewClaimsReadCache(0)
		defer readCache.Clear()
		claimsSrcOn.Lookup = lookupCache.Func()
		claimsSrcOn.LookupUncached = false
		claimsSrcOn.ReadCache = readCache
	}
	c.noteApplicabilityMergeCoercion(run)
	ids := sortedKeys(s.Entries)
	var shadowCol *curateShadowSettleCollector
	if mode == ApplicabilityMergeShadow {
		runID := ""
		if run != nil {
			runID = run.ID
		}
		shadowCol = newCurateShadowSettleCollector(runID)
	}
	for _, g := range []entry.Grain{entry.Action, entry.Class, entry.Abstract} {
		for _, id := range ids {
			if onlyIDs != nil && !onlyIDs[id] {
				continue
			}
			e := s.Entries[id]
			if e == nil || e.Grain != g || !e.Live() || e.Status == entry.Retired {
				continue
			}
			// When settle_v2=on, core-slot state/event/plan entries are
			// adjudicated by the pure settler in RunSettleV2 (after this
			// consolidation), so the legacy frequency/dormancy promotion in
			// thresholds.Settle must not also move their status. Rule/trait and
			// non-slot ordinary entries keep the path below; off/shadow preserve
			// the legacy behavior byte-for-byte.
			if SettleV2ManagesEntry(e, c.Config().SettleV2Mode()) {
				run.Counts["settle_v2_legacy_promote_skipped"]++
				continue
			}
			t := tally(s, e)
			recounted := false
			if g != entry.Action && classNeedsRecountWithShadow(s, e, t, mode, shadowCol) {
				e = c.mutateEntry(id)
				recountWithMode(s, e, mode)
				t = tally(s, e)
				recounted = true
				if readCache != nil {
					readCache.Clear()
				}
			}
			var d Decision
			var ask bool
			if claimsMode == ClaimsReadOn {
				d, ask = SettleWithClaimsSource(s, e, t, effectiveToday, mode, claimsSrcOn)
			} else {
				d, ask = SettleWithMode(s, e, t, effectiveToday, mode)
			}
			if claimsMode == ClaimsReadShadow && run != nil {
				claimsDec, _ := SettleWithClaimsSource(s, e, t, effectiveToday, mode, claimsSrcOn)
				if claimsDec.Status != d.Status {
					run.Counts["claims_read_settle_diff"]++
					recordClaimsShadowDiff(run, e.ID, mode, d, claimsDec)
				}
			}
			if mode == ApplicabilityMergeShadow && shadowCol != nil {
				scopedDec, _ := settleScoped(s, e, t, effectiveToday)
				shadowCol.recordThreshold(s, e, d, scopedDec)
			}
			if g == entry.Abstract && d.Status == entry.Stable && !abstractStable(s, e) {
				d = Decision{entry.Candidate, "fewer than two stable member classes"}
			}
			if mode != ApplicabilityMergeOn && d.Status == entry.Stable && slices.Contains(e.Flags, flagImpactNone+basis(e)) && !userTouched(e) {
				d = Decision{entry.Candidate, "no impact found by the weekly review"}
			}
			var patch *entry.EventPatch
			if ask {
				e = c.mutateEntry(id)
				e.Flags = appendFlag(e.Flags, flagAskedDormant)
				run.Counts["ask_dormant"]++
				patch = &entry.EventPatch{FlagsAdd: []string{flagAskedDormant}}
			}
			if recounted && (d.Status != e.Status || ask) {
				if patch == nil {
					patch = &entry.EventPatch{}
				}
				patch.Recount = true
			}
			if d.Status != e.Status {
				run.Counts["status_"+string(d.Status)]++
				c.setStatusWithPatch(e, d.Status, d.Why, run.ID, patch)
				if readCache != nil {
					readCache.Clear()
				}
			} else if patch != nil {
				patch.KeepUpdated = true
				c.commitPatch(entry.EvStatus, e, "", "ask_dormant", run.ID, patch)
				if readCache != nil {
					readCache.Clear()
				}
			}
		}
	}
	if mode == ApplicabilityMergeShadow {
		c.flushShadowRun(run, shadowCol)
	}
}

// abstractStable: an abstract entry is stable when at least two of its member classes are.
func abstractStable(s *store.State, e *entry.Entry) bool {
	n := 0
	for _, id := range e.Members {
		if m := s.Entries[id]; m != nil && m.Live() && m.Status == entry.Stable {
			n++
		}
	}
	return n >= 2 || e.Origin != entry.Behavior && (e.Origin != entry.Seed || e.Status == entry.Stable)
}
