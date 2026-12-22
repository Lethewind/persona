package curate

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/convsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/people"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	srcs "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/sources"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/speaker"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
	"github.com/nwverse/persona/sdk/go/wire"
)

// People cards (design 5.7, ⑤′; P9). The daily pass keeps every observation about a person as an action entry; the
// generic consolidation leaves them to the card pass (PeopleCards, the CardFiler). Once a week the card pass takes
// the people on the intersection list in order, most dealings first, and folds each one's new actions into the
// card's class lines, part by part (facts, working together, the user's own evaluation, inferred), with a tip on how
// to communicate with them for the inbox exit, and an overall way they and the user get along when the abstract gate
// lets it through. The user's own lines are never reworded, deleted lines are never written again, merged person
// entries share one card (kept in the plugin only, undoable). What is ready goes to the person page in the knowledge
// base through the proposal flow.

//go:embed cards.md
var cardsPrompt string

//go:embed cards.schema.json
var cardsSchema []byte

// CardsPrompt is the version of the card prompt, recorded with what it made.
const CardsPrompt = "cards/2"

// Limits of the card pass.
const (
	cardActions              = 40 // a person's actions per call: the best evidenced and newest first; the rest wait
	cardCallsPerRun          = 60 // people per weekly pass: in the Focus Roster's order; the rest the next week
	cardMaxTokens            = 12000
	cardCommitEvery          = 10 // commit state + checkpoint every 10 people during S10_weekly_people
	rhythmCommitEvery        = 7  // commit rhythm cursor + deltas every 7 days during S10_weekly_people
	cardPortraitSummaryMinEl = 3  // minimum live entries/lines on a Focus contact before generating PortraitSummary
	rhythmCursor             = "people/rhythm"
)

func init() {
	ProposalKinds["person_fact"] = struct {
		Risk  string
		Title string
		KB    bool
	}{"medium", "记进人物页（事实）", true}
	ProposalKinds["person_card"] = struct {
		Risk  string
		Title string
		KB    bool
	}{"medium", "人物画像写进人物页", true}
}

// PeopleCards is the card filer of the consolidation: it keeps every card line for the card pass, which folds a
// person's lines together rather than one at a time.
type PeopleCards struct{}

// CardClass holds the action for the card pass.
func (PeopleCards) CardClass(*store.State, *entry.Entry) (string, *entry.Entry, bool) {
	return "", nil, true
}

type (
	cardPerson struct {
		Ties      map[string]int `json:"ties,omitempty"`
		First     string         `json:"first,omitempty"`
		Last      string         `json:"last,omitempty"`
		Focus     bool           `json:"focus,omitempty"`
		LiveCount int            `json:"live_count,omitempty"`
	}
	cardLineIn struct {
		ID         string `json:"id"`
		Part       string `json:"part"`
		Dim        string `json:"dim"`
		Text       string `json:"text"`
		Evidence   int    `json:"evidence"`
		UserEdited bool   `json:"user_edited,omitempty"`
	}
	cardItem struct {
		ID         string   `json:"id"`
		Part       string   `json:"part"`
		Dim        string   `json:"dim,omitempty"`
		Text       string   `json:"text"`
		Day        string   `json:"day"`
		By         string   `json:"by"`
		Reported   bool     `json:"reported,omitempty"`
		ReportedBy string   `json:"reported_by,omitempty"`
		Quotes     []string `json:"quotes,omitempty"`
	}
	cardInput struct {
		Language        string              `json:"language"`
		Person          cardPerson          `json:"person"`
		InferredAllowed bool                `json:"inferred_allowed"`
		Dims            map[string][]string `json:"dims"`
		Lines           []cardLineIn        `json:"lines"`
		Deleted         []string            `json:"deleted"`
		Items           []cardItem          `json:"items"`
	}
	cardLineOut struct {
		Line          string   `json:"line"`
		Key           string   `json:"key"`
		Part          string   `json:"part"`
		Dim           string   `json:"dim"`
		Text          string   `json:"text"`
		Items         []string `json:"items"`
		ConflictsWith string   `json:"conflicts_with"`
		Ends          string   `json:"ends"`
	}
	cardSituation struct {
		Name  string   `json:"name"`
		Lines []string `json:"lines"`
	}
	cardOverall struct {
		Text       string          `json:"text"`
		Default    string          `json:"default"`
		Lines      []string        `json:"lines"`
		Situations []cardSituation `json:"situations"`
	}
	cardOutput struct {
		Lines           []cardLineOut `json:"lines"`
		Skip            []string      `json:"skip"`
		Advice          string        `json:"advice"`
		PortraitSummary string        `json:"portrait_summary,omitempty"`
		Overall         *cardOverall  `json:"overall"`
	}
)

// cardItems are a group's actions waiting for the card pass: live, not filed, not left alone, not promises (those are
// the ledger), shown under the switches; the best evidenced and newest first.
func cardItems(s *store.State, persons []string) []*entry.Entry {
	var out []*entry.Entry
	for _, e := range s.Entries {
		if e.Facet != entry.People || e.Grain != entry.Action || !slices.Contains(persons, e.Person) || !e.Live() || e.Parent != "" ||
			e.Commitment != nil || e.Part == entry.PartCommitment || e.Part == people.PartAdvice || e.Part == people.PartPortraitSummary || !people.Shows(e, s.Switches) {
			continue
		}
		if slices.ContainsFunc(e.Flags, func(f string) bool { _, counter := cutPrefix(f, flagCounterOf); return f == flagStandalone || counter }) {
			continue
		}
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		if out[i].Last != out[j].Last {
			return out[i].Last > out[j].Last
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// cardLines are a group's live card lines (class and abstract, not the tip or portrait summary, not promises).
func cardLines(s *store.State, persons []string) []*entry.Entry {
	var out []*entry.Entry
	for _, e := range s.Entries {
		if e.Facet == entry.People && e.Grain != entry.Action && slices.Contains(persons, e.Person) && e.Live() &&
			e.Part != people.PartAdvice && e.Part != people.PartPortraitSummary && e.Commitment == nil && people.Shows(e, s.Switches) {
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// cardDeleted are the texts the user deleted from a group's card: never written again.
func cardDeleted(s *store.State, persons []string) []string {
	var out []string
	for _, t := range s.Tombstones {
		if t.Facet != entry.People {
			continue
		}
		for _, p := range persons {
			if t.Key == tombKey(p, t.Text) && !slices.Contains(out, t.Text) {
				out = append(out, t.Text)
			}
		}
	}
	sort.Strings(out)
	return out
}

// cardTombstoned: the user deleted this judgement (or one worded nearly the same) from the card before.
func cardTombstoned(s *store.State, persons []string, text string) bool {
	for _, d := range cardDeleted(s, persons) {
		if norm.Q(d) == norm.Q(text) || norm.Jaccard(d, text) >= 0.6 {
			return true
		}
	}
	return false
}

// RunCards is the card pass: the people on the Focus Roster (Top N + manually added, excluding excluded/removed)
// in order, each with new actions, folded into their card. Without a model nothing is folded: the actions stay on
// the card as they are, marked not folded yet. Call it with the store's lock held.
func (c *Curator) RunCards(ctx context.Context, m model.Model, today string, run *store.Run) {
	s := c.St.S
	if m == nil {
		return
	}
	calls := 0
	seen := map[string]bool{}
	roster := people.FocusRoster(s.Contacts, c.Config().FocusLimit(), today)
	activeGroups := 0
	counted := map[string]bool{}
	for _, ct := range roster {
		key := people.Key(s.PersonMerges, ct.Person)
		if counted[key] {
			continue
		}
		counted[key] = true
		persons, _ := people.Group(s.PersonMerges, ct.Person)
		if len(cardItems(s, persons)) > 0 {
			activeGroups++
		}
	}
	cacheCards := activeGroups >= 2
	for _, ct := range roster {
		key := people.Key(s.PersonMerges, ct.Person)
		if seen[key] {
			continue
		}
		seen[key] = true
		persons, _ := people.Group(s.PersonMerges, ct.Person)
		items := cardItems(s, persons)
		if len(items) == 0 {
			continue
		}
		if calls >= cardCallsPerRun {
			run.Counts["cards_waiting"]++
			continue
		}
		if err := ctx.Err(); err != nil {
			return
		}
		calls++
		if len(items) > cardActions {
			run.Counts["cards_actions_waiting"] += len(items) - cardActions
			items = items[:cardActions]
		}
		err := c.cardCall(ctx, m, key, persons, items, today, run, cacheCards)
		switch {
		case err != nil && (errors.Is(err, context.Canceled) || ctx.Err() != nil):
			return
		case errors.Is(err, model.ErrUnavailable):
			run.Notes = append(run.Notes, "画像卡：模型不可用，留到下次整理")
			return
		case err != nil:
			run.Notes = append(run.Notes, fmt.Sprintf("画像卡（%s）：%v", key, err))
			run.Counts["cards_errors"]++
		default:
			run.Counts["cards_people"]++
			if ctx.Err() != nil {
				return
			}
		}
	}
}

// buildCardRequestLocked snapshots a person's card inputs under c.St.Lock().
func (c *Curator) buildCardRequestLocked(key string, persons []string, items []*entry.Entry, today string) (body string, lineIDs, itemIDs map[string]string) {
	s := c.St.S
	inferred := entry.On(s.Switches, entry.K15Inferred)
	in := cardInput{Language: c.language(), InferredAllowed: inferred, Lines: []cardLineIn{}, Items: []cardItem{},
		Dims:    map[string][]string{"fact": people.FactDims, "collaboration": people.CollabDims, "inferred": people.InferredDims},
		Deleted: cardDeleted(s, persons)}
	if in.Deleted == nil {
		in.Deleted = []string{}
	}
	// Internal card curation pass reads the full unfiltered state (not an exit).
	card := people.BuildCard(c.cardInput(today), key)
	existingLines := cardLines(s, persons)
	if ct := card.Contact; ct != nil {
		in.Person = cardPerson{
			Ties:      ct.Ties,
			First:     ct.First,
			Last:      ct.Last,
			Focus:     entry.IsFocusContact(ct) || ct.PortraitTier == "" || ct.PortraitTier == entry.PortraitTierFocus,
			LiveCount: len(existingLines) + len(items),
		}
	} else {
		in.Person = cardPerson{Focus: true, LiveCount: len(existingLines) + len(items)}
	}
	lineIDs = map[string]string{}
	for i, e := range existingLines {
		id := fmt.Sprintf("L%d", i+1)
		lineIDs[id] = e.ID
		part := e.Part
		if part == "" {
			part = entry.PartFact
		}
		in.Lines = append(in.Lines, cardLineIn{ID: id, Part: part, Dim: e.Type, Text: e.Shown(), Evidence: e.Count, UserEdited: e.User != nil})
	}
	itemIDs = map[string]string{}
	for i, a := range items {
		id := fmt.Sprintf("a%d", i+1)
		itemIDs[id] = a.ID
		by := "other"
		reported := a.ReportedOnly
		var reporters []string
		for _, ev := range s.EntryEvidence(a) {
			switch {
			case slices.Contains(persons, ev.Who):
				by = "them"
			case ev.Who == entry.WhoSelf && by == "other":
				by = "user"
			}
			if people.IsReportedEvidence(ev, persons) {
				reported = true
				sp := c.evidenceSpeakerName(ev)
				if sp != "" && !slices.Contains(reporters, sp) {
					reporters = append(reporters, sp)
				}
			}
		}
		part := a.Part
		if part == "" {
			part = entry.PartFact
		}
		in.Items = append(in.Items, cardItem{ID: id, Part: part, Dim: a.Type, Text: a.Text, Day: a.First, By: by,
			Reported: reported, ReportedBy: strings.Join(reporters, "、"), Quotes: quotesOf(s, a, 2)})
	}
	raw, _ := json.Marshal(in)
	return string(raw), lineIDs, itemIDs
}

// cardCall folds one group's actions into its card with one call (halves on unreadable output; skips refusals without retrying).
func (c *Curator) cardCall(ctx context.Context, m model.Model, key string, persons []string, items []*entry.Entry, today string, run *store.Run, cacheSystem ...bool) error {
	body, lineIDs, itemIDs := c.buildCardRequestLocked(key, persons, items, today)
	resp, err := m.Complete(ctx, model.Request{Step: "cards", Tier: model.Small, System: cardsPrompt, User: body,
		MaxTokens: cardMaxTokens, Schema: cardsSchema, CacheSystem: model.BatchCache("cards", len(cacheSystem) > 0 && cacheSystem[0])})
	if cause, ok := model.SplitCauseOf(err); ok {
		if cause == model.SplitCauseRefused {
			run.Counts["cards_refused"]++
			run.Counts["cards_refused_skipped"] += len(items)
			for _, it := range items {
				if it != nil && it.Live() {
					c.standalone(it, cause, run)
				}
			}
			c.logf("cards %s: refused batch of %d item(s), skipped without splitting", key, len(items))
			return nil
		}
		run.Counts["cards_unreadable"]++
		if len(items) == 1 {
			run.Counts["cards_unreadable_pending"]++
			c.logf("cards %s %s: single item unreadable, left pending for next pass", key, items[0].ID)
			return nil
		}
		half := len(items) / 2
		if err := c.cardCall(ctx, m, key, persons, items[:half], today, run, cacheSystem...); err != nil {
			return err
		}
		return c.cardCall(ctx, m, key, persons, items[half:], today, run, cacheSystem...)
	}
	if err != nil {
		return err
	}
	run.Counts["cards_calls"]++
	var out cardOutput
	if err := json.Unmarshal([]byte(extractJSON(resp.Text)), &out); err != nil {
		return fmt.Errorf("card answer: %w", err)
	}
	c.applyCard(key, persons, out, lineIDs, itemIDs, today, run)
	return nil
}

// cardCallUnlocked runs cardCall without holding c.St.Lock() across m.Complete.
func (c *Curator) cardCallUnlocked(ctx context.Context, m model.Model, key string, persons []string, itemIDs []string, today string, run *store.Run, cacheSystem ...bool) error {
	c.St.Lock()
	var live []*entry.Entry
	liveIDs := make([]string, 0, len(itemIDs))
	for _, id := range itemIDs {
		if e := c.St.S.Entries[id]; e != nil && e.Live() && e.Parent == "" {
			live = append(live, e)
			liveIDs = append(liveIDs, id)
		}
	}
	if len(live) == 0 {
		c.St.Unlock()
		return nil
	}
	body, lineMap, itemMap := c.buildCardRequestLocked(key, persons, live, today)
	c.St.Unlock()

	resp, err := m.Complete(ctx, model.Request{Step: "cards", Tier: model.Small, System: cardsPrompt, User: body,
		MaxTokens: cardMaxTokens, Schema: cardsSchema, CacheSystem: model.BatchCache("cards", len(cacheSystem) > 0 && cacheSystem[0])})
	if cause, ok := model.SplitCauseOf(err); ok {
		c.St.Lock()
		if cause == model.SplitCauseRefused {
			run.Counts["cards_refused"]++
			run.Counts["cards_refused_skipped"] += len(liveIDs)
			c.St.BeginEventBatch()
			for _, id := range liveIDs {
				if e := c.St.S.Entries[id]; e != nil && e.Live() {
					c.standalone(e, cause, run)
				}
			}
			_ = c.St.EndEventBatch()
			c.logf("cards %s: refused batch of %d item(s), skipped without splitting", key, len(liveIDs))
			c.St.Unlock()
			return nil
		}
		run.Counts["cards_unreadable"]++
		if len(liveIDs) == 1 {
			run.Counts["cards_unreadable_pending"]++
			c.logf("cards %s %s: single item unreadable, left pending for next pass", key, liveIDs[0])
			c.St.Unlock()
			return nil
		}
		c.St.Unlock()
		half := len(liveIDs) / 2
		if err := c.cardCallUnlocked(ctx, m, key, persons, liveIDs[:half], today, run, cacheSystem...); err != nil {
			return err
		}
		return c.cardCallUnlocked(ctx, m, key, persons, liveIDs[half:], today, run, cacheSystem...)
	}
	if err != nil {
		return err
	}
	var out cardOutput
	if err := json.Unmarshal([]byte(extractJSON(resp.Text)), &out); err != nil {
		c.St.Lock()
		run.Counts["cards_calls"]++
		c.St.Unlock()
		return fmt.Errorf("card answer: %w", err)
	}
	c.St.Lock()
	defer c.St.Unlock()
	c.St.BeginEventBatch()
	defer func() { _ = c.St.EndEventBatch() }()
	run.Counts["cards_calls"]++
	c.applyCard(key, persons, out, lineMap, itemMap, today, run)
	return nil
}

// faultInColdFocusPersonLocked selectively faults in only the live People entries of one Focus contact
// from the cold tier (via the v2 person_index) when the cold tier is unloaded, so S10 card folding sees
// the exact same person items/lines as a full-pool pass without ever calling AcquireCold or hydrating
// unrelated entries. Call with c.St.Lock() held.
func (c *Curator) faultInColdFocusPersonLocked(loader *store.ColdPersonLoader, persons []string) {
	if c == nil || c.St == nil || c.St.S == nil || loader == nil || !c.St.HasColdTier() || c.St.ColdLoaded() {
		return
	}
	s := c.St.S
	for _, e := range loader.ForPerson(persons, nil) {
		if e == nil || e.ID == "" || s.Entries[e.ID] != nil {
			continue
		}
		if e.Facet != entry.People || !slices.Contains(persons, e.Person) || !e.Live() || !people.Shows(e, s.Switches) {
			continue
		}
		need := false
		switch {
		case e.Grain == entry.Action:
			if e.Parent == "" && e.Commitment == nil && e.Part != entry.PartCommitment &&
				e.Part != people.PartAdvice && e.Part != people.PartPortraitSummary &&
				!slices.ContainsFunc(e.Flags, func(f string) bool { _, counter := cutPrefix(f, flagCounterOf); return f == flagStandalone || counter }) {
				need = true
			}
		default:
			// Existing live card lines, advice, portrait summary, or overall abstract entries for this person.
			if e.Commitment == nil {
				need = true
			}
		}
		if need {
			_, _ = c.St.FaultIn(e.ID)
		}
	}
}

// runCardsUnlocked executes the weekly Focus Roster card pass without holding c.St.Lock() during m.Complete,
// persisting checkpoint progress every cardCommitEvery people and honoring pause_background between people.
func (c *Curator) runCardsUnlocked(ctx context.Context, m model.Model, today string, run *store.Run, w *weeklyRunner) error {
	if m == nil {
		return nil
	}
	var cp *WeeklyCheckpoint
	if w != nil {
		cp = w.cp
	}
	type cardGroup struct {
		key     string
		persons []string
	}
	c.St.Lock()
	s := c.St.S
	var coldLoader *store.ColdPersonLoader
	if c.St.HasColdTier() && !c.St.ColdLoaded() {
		coldLoader = s.NewColdPersonLoader()
	}
	seen := map[string]bool{}
	var groups []cardGroup
	for _, ct := range people.FocusRoster(s.Contacts, c.Config().FocusLimit(), today) {
		key := people.Key(s.PersonMerges, ct.Person)
		if seen[key] {
			continue
		}
		seen[key] = true
		if cp != nil && cp.HasPeoplePerson(key) {
			continue
		}
		persons, _ := people.Group(s.PersonMerges, ct.Person)
		c.faultInColdFocusPersonLocked(coldLoader, persons)
		if len(cardItems(s, persons)) == 0 {
			if cp != nil {
				cp.AddPeoplePerson(key)
			}
			continue
		}
		groups = append(groups, cardGroup{key: key, persons: persons})
	}
	if coldLoader != nil {
		coldLoader.Close()
	}
	c.St.Unlock()
	cacheCards := len(groups) >= 2

	calls := 0
	sinceCommit := 0
	for idx, g := range groups {
		if err := ctx.Err(); err != nil {
			return err
		}
		if w != nil && !w.dry && c.BackgroundPaused() {
			return ErrBackgroundPaused
		}
		c.St.Lock()
		if c.St.HasColdTier() && !c.St.ColdLoaded() {
			// Guard against an earlier commitLocked -> Save() auto re-tier evicting remaining
			// Focus contacts' cold-eligible entries mid-loop.
			if l := c.St.S.NewColdPersonLoader(); l != nil {
				c.faultInColdFocusPersonLocked(l, g.persons)
				l.Close()
			}
		}
		items := cardItems(c.St.S, g.persons)
		if len(items) == 0 {
			if cp != nil {
				cp.AddPeoplePerson(g.key)
			}
			c.St.Unlock()
			continue
		}
		if calls >= cardCallsPerRun {
			run.Counts["cards_waiting"]++
			c.St.Unlock()
			continue
		}
		calls++
		if len(items) > cardActions {
			run.Counts["cards_actions_waiting"] += len(items) - cardActions
			items = items[:cardActions]
		}
		ids := make([]string, len(items))
		for i, it := range items {
			ids[i] = it.ID
		}
		c.St.Unlock()

		err := c.cardCallUnlocked(ctx, m, g.key, g.persons, ids, today, run, cacheCards)
		if err != nil && (errors.Is(err, context.Canceled) || ctx.Err() != nil) {
			if cerr := ctx.Err(); cerr != nil {
				return cerr
			}
			return err
		}

		c.St.Lock()
		stopUnavailable := false
		switch {
		case errors.Is(err, model.ErrUnavailable):
			run.Notes = append(run.Notes, "画像卡：模型不可用，留到下次整理")
			stopUnavailable = true
		case err != nil:
			run.Notes = append(run.Notes, fmt.Sprintf("画像卡（%s）：%v", g.key, err))
			run.Counts["cards_errors"]++
		default:
			run.Counts["cards_people"]++
			if cp != nil {
				cp.AddPeoplePerson(g.key)
			}
			sinceCommit++
		}
		if cerr := ctx.Err(); cerr != nil {
			c.St.Unlock()
			return cerr
		}
		var commitErr error
		if w != nil && sinceCommit >= cardCommitEvery {
			w.cp.Stage = StageS10WeeklyPeople
			commitErr = w.commitLocked(false)
			sinceCommit = 0
		}
		c.St.Unlock()
		if w != nil {
			w.setProgress(StageS10WeeklyPeople, idx+1, len(groups), g.key)
		}
		if commitErr != nil {
			return weeklyCommitError{err: commitErr}
		}
		if stopUnavailable {
			return nil
		}
	}
	return nil
}

func (c *Curator) evidenceSpeakerName(ev entry.Evidence) string {
	if s := people.CanonicalName(ev.ReportedBy); s != "" {
		return s
	}
	if s := people.CanonicalName(ev.Speaker); s != "" {
		return s
	}
	if ev.Who != "" && ev.Who != entry.WhoSelf {
		if ct := c.St.S.Contacts[ev.Who]; ct != nil {
			if s := people.CanonicalName(ct.Name); s != "" {
				return s
			}
		}
		if s := people.CanonicalName(c.personName(speaker.PersonID(ev.Who))); s != "" {
			return s
		}
		return people.CanonicalName(ev.Who)
	}
	return ""
}

// cardPart is the part a line may have given its items: never stronger than what it rests on. A fact rests only on
// facts; the user's evaluation needs one of the user's own evaluations among its items; anything else is inferred.
func cardPart(want string, members []*entry.Entry) string {
	has := func(p string) bool {
		return slices.ContainsFunc(members, func(m *entry.Entry) bool { return m.Part == p })
	}
	all := func(p string) bool {
		return !slices.ContainsFunc(members, func(m *entry.Entry) bool { return m.Part != p && !(p == entry.PartFact && m.Part == "") })
	}
	switch want {
	case entry.PartUserEval:
		if has(entry.PartUserEval) {
			return entry.PartUserEval
		}
	case entry.PartFact:
		if all(entry.PartFact) {
			return entry.PartFact
		}
	}
	return entry.PartInferred
}

// applyCard is the hard check and the filing of one card answer: every item handled at most once, lines only those
// shown, parts no stronger than their items, the user's lines kept as written, deleted lines not made again.
func (c *Curator) applyCard(key string, persons []string, out cardOutput, lineIDs, itemIDs map[string]string, today string, run *store.Run) {
	s := c.St.S
	inferred := entry.On(s.Switches, entry.K15Inferred)
	used := map[string]bool{}
	keys := map[string]string{}
	for _, ol := range out.Lines {
		var members []*entry.Entry
		for _, it := range ol.Items {
			if id := itemIDs[it]; id != "" && !used[it] && s.Entries[id] != nil {
				used[it] = true
				members = append(members, s.Entries[id])
			}
		}
		text := strings.TrimSpace(ol.Text)
		if text != "" && norm.HasScriptContamination(text, c.language()) {
			run.Counts["cards_script_contaminated"]++
			text = ""
		}
		var line *entry.Entry
		if id := lineIDs[ol.Line]; id != "" {
			line = s.Entries[id]
		}
		part := cardPart(ol.Part, members)
		if line != nil && len(members) > 0 && cardPart(line.Part, members) != line.Part && line.Part != entry.PartInferred {
			line = nil // items of a weaker kind than the line: a line of their own
		}
		if line == nil && len(members) == 0 {
			continue
		}
		if line == nil && part == entry.PartInferred && !inferred {
			for _, m := range members {
				used[keyOf(itemIDs, m.ID)] = false
			}
			continue
		}
		if line == nil {
			if text == "" {
				continue
			}
			if cardTombstoned(s, persons, text) {
				for _, m := range members {
					c.standalone(m, "card: deleted by the user", run)
				}
				run.Counts["cards_tombstoned"]++
				continue
			}
			dim := strings.TrimSpace(ol.Dim)
			line = c.create(&entry.Entry{Facet: entry.People, Grain: entry.Class, Person: key, Part: part, Type: dim, Text: text,
				Inferred: part == entry.PartInferred, Origin: entry.Behavior, OriginVersion: CardsPrompt,
				Impact: entry.Impact{Moment: "kb_lookup", Action: "answer about this person from their card", Object: key},
				Flags:  []string{people.FlagCard, flagNoAutoMerge}}, run.ID)
			run.Counts["cards_lines_new"]++
		} else if text != "" && text != line.Text && !userTouched(line) && !line.Deleted && !cardTombstoned(s, persons, text) {
			line = c.mutateEntryPtr(line)
			now := c.stamp()
			line.Text, line.Updated = text, now
			patch := &entry.EventPatch{Text: entry.StrPtr(text)}
			if d := strings.TrimSpace(ol.Dim); d != "" && line.Type == "" {
				line.Type = d
				patch.Type = entry.StrPtr(d)
			}
			c.commitPatchAt(entry.EvFile, line, "", "card reworded", run.ID, now, patch)
			run.Counts["cards_lines_reworded"]++
		}
		if ol.Key != "" {
			keys[ol.Key] = line.ID
		}
		for _, m := range members {
			if c.File(m.ID, line.ID, run.ID) == nil {
				run.Counts["cards_filed"]++
			}
		}
		line = s.Entries[line.ID]
		if line == nil || line.Deleted {
			continue // filed into a line the user deleted: dropped with it
		}
		line = c.cardDerive(line)
		if other := s.Entries[lineIDs[ol.ConflictsWith]]; other != nil && other.ID != line.ID {
			line = c.mutateEntryPtr(line)
			other = c.mutateEntryPtr(other)
			line.Flags = appendFlag(line.Flags, people.FlagConflict+other.ID)
			other.Flags = appendFlag(other.Flags, people.FlagConflict+line.ID)
			c.commitPatch(entry.EvFile, line, other.ID, "card conflict", run.ID, &entry.EventPatch{
				FlagsAdd:    []string{people.FlagConflict + other.ID},
				KeepUpdated: true,
			})
			c.commitPatch(entry.EvFile, other, line.ID, "card conflict", run.ID, &entry.EventPatch{
				FlagsAdd:    []string{people.FlagConflict + line.ID},
				KeepUpdated: true,
			})
			run.Counts["cards_conflicts"]++
		}
		if other := s.Entries[lineIDs[ol.Ends]]; other != nil && other.ID != line.ID && line.Part == entry.PartFact && other.Part == entry.PartFact {
			if c.Invalidate(other.ID, line.ID, today, run.ID) == nil {
				run.Counts["cards_facts_ended"]++
			}
		}
	}
	for _, it := range out.Skip {
		if id := itemIDs[it]; id != "" && !used[it] && s.Entries[id] != nil {
			used[it] = true
			c.standalone(s.Entries[id], "card: too thin", run)
			run.Counts["cards_skipped"]++
		}
	}
	if inferred {
		advice := strings.TrimSpace(out.Advice)
		if advice != "" && norm.HasScriptContamination(advice, c.language()) {
			run.Counts["cards_script_contaminated"]++
			advice = ""
		}
		c.cardAdvice(key, persons, advice, run)
		ps := strings.TrimSpace(out.PortraitSummary)
		if ps != "" && norm.HasScriptContamination(ps, c.language()) {
			run.Counts["cards_script_contaminated"]++
			ps = ""
		}
		if ps == "" {
			// Deterministic fallback for Focus contacts with >=3 live lines so portrait_summary stays populated.
			// Internal card curation pass reads the full unfiltered state (exits filter at read/writeback).
			rebuilt := people.BuildCard(c.cardInput(today), key)
			ps = people.BuildPortraitSummary(rebuilt, c.language())
		}
		if ps != "" {
			c.cardPortraitSummary(key, persons, ps, run)
		}
		if out.Overall != nil {
			if norm.HasScriptContamination(strings.TrimSpace(out.Overall.Text), c.language()) {
				run.Counts["cards_script_contaminated"]++
			} else {
				c.cardOverall(key, persons, *out.Overall, lineIDs, keys, run)
			}
		}
	}
}

func keyOf(m map[string]string, v string) string {
	for k, x := range m {
		if x == v {
			return k
		}
	}
	return ""
}

// cardDerive sets what a line takes from its members: resting only on others' words, a sensitive category, the
// domain, and when it holds from.
func (c *Curator) cardDerive(line *entry.Entry) *entry.Entry {
	s := c.St.S
	var ms []*entry.Entry
	for _, id := range line.Members {
		if m := entryOrCold(s, id); m != nil && !m.Deleted {
			ms = append(ms, m)
		}
	}
	if len(ms) == 0 {
		return line
	}
	line = c.mutateEntryPtr(line)
	persons, _ := people.Group(s.PersonMerges, line.Person)
	allRep := true
	for _, m := range ms {
		if !m.ReportedOnly {
			mEv := s.EntryEvidence(m)
			if len(mEv) == 0 || slices.ContainsFunc(mEv, func(ev entry.Evidence) bool { return !people.IsReportedEvidence(ev, persons) }) {
				allRep = false
				break
			}
		}
	}
	line.ReportedOnly = allRep
	line.Domain = entry.Life
	memberParties := make([]ScopeParty, 0, len(ms))
	for _, m := range ms {
		memberParties = append(memberParties, scopePartyOfInState(c.St.S, m))
		line.MergeCategories(m)
		if m.Domain != entry.Life {
			line.Domain = entry.Work
		}
	}
	// cardDerive accumulates onto line's pre-merge scopes, so line itself is
	// the first party and scopes + marker are computed together.
	line.Scopes, line.ScopeDefaulted = accumulateScopesForMode(c.applicabilityMergeMode(), scopePartyOfInState(c.St.S, line), memberParties...)
	if line.ValidFrom == "" {
		line.ValidFrom = line.First
	}
	return line
}

// neverForCard are the card's evaluation and inferred lines and the user's words they rest on: a tip that repeats
// one of them is not a tip. When the cold tier is unloaded, also scans cold entries for persons (including
// non-live/retired/hidden PartUserEval and PartInferred rows) without faulting them into the hot pool.
func neverForCard(s *store.State, persons []string) []string {
	var out []string
	seen := map[string]bool{}
	collect := func(e *entry.Entry) {
		if e == nil || e.Facet != entry.People || !slices.Contains(persons, e.Person) || (e.Part != entry.PartUserEval && e.Part != entry.PartInferred) {
			return
		}
		if e.ID != "" {
			if seen[e.ID] {
				return
			}
			seen[e.ID] = true
		}
		out = append(out, e.Text, e.Shown())
		if e.Part == entry.PartUserEval {
			for _, ev := range s.EntryEvidence(e) {
				if ev.Who == entry.WhoSelf {
					if q := s.QuoteOf(ev); q != "" {
						out = append(out, q)
					}
				}
			}
		}
		for _, id := range e.Members {
			if m := entryOrCold(s, id); m != nil && e.Part == entry.PartUserEval {
				for _, ev := range s.EntryEvidence(m) {
					if ev.Who == entry.WhoSelf {
						if q := s.QuoteOf(ev); q != "" {
							out = append(out, q)
						}
					}
				}
			}
		}
	}
	for _, e := range s.Entries {
		collect(e)
	}
	if s.HasColdStore() {
		for _, e := range s.ColdEntriesForPerson(persons, nil) {
			collect(e)
		}
	}
	return out
}

// QuotesCard says whether a text repeats a card's evaluation or inferred line, or the user's words about the person:
// the same check the inbox exit makes on drafts (never_quote), made before a tip is kept.
func QuotesCard(text string, never []string) bool {
	t := norm.Q(text)
	if t == "" {
		return false
	}
	for _, n := range never {
		q := norm.Q(n)
		if len([]rune(q)) < 6 {
			continue
		}
		if strings.Contains(t, q) || strings.Contains(q, t) {
			return true
		}
	}
	return false
}

// cardAdvice keeps a card's tip: one per card, reworded as the cards change, never the user's own wording replaced,
// never one that repeats an evaluation or inferred line.
func (c *Curator) cardAdvice(key string, persons []string, text string, run *store.Run) {
	s := c.St.S
	if text == "" {
		return
	}
	if QuotesCard(text, neverForCard(s, persons)) {
		run.Counts["cards_advice_quotes"]++
		return
	}
	if cardTombstoned(s, persons, text) {
		return
	}
	var lines []string
	for _, e := range cardLines(s, persons) {
		if !e.IsSensitive() {
			lines = append(lines, e.ID)
		}
	}
	for _, e := range s.Entries {
		if e.Facet == entry.People && e.Part == people.PartAdvice && e.Person == key && !e.Deleted && e.MergedInto == "" && e.Status != entry.Retired {
			if userTouched(e) || e.Text == text {
				return
			}
			e = c.mutateEntryPtr(e)
			now := c.stamp()
			e.Text, e.Members, e.Updated = text, lines, now
			recountWithMode(s, e, c.applicabilityMergeMode())
			p := &entry.EventPatch{Text: entry.StrPtr(text), Recount: true}
			if len(lines) == 0 {
				p.MembersClear = true
			} else {
				p.MembersSet = slices.Clone(lines)
			}
			c.commitPatchAt(entry.EvFile, e, "", "card advice", run.ID, now, p)
			run.Counts["cards_advice_updated"]++
			return
		}
	}
	c.create(&entry.Entry{Facet: entry.People, Grain: entry.Class, Person: key, Part: people.PartAdvice, Type: "communication", Text: text,
		Inferred: true, Members: lines, Origin: entry.Behavior, OriginVersion: CardsPrompt, Domain: entry.Work,
		Impact: entry.Impact{Moment: "reply_person", Action: "adjust tone and focus when triaging or drafting a reply to this person", Object: key},
		Flags:  []string{people.FlagCard, flagNoAutoMerge}}, run.ID)
	run.Counts["cards_advice_new"]++
}

// cardPortraitSummary keeps a card's 2–4 sentence comprehensive portrait summary (marked "仅供参考" / "for reference only"):
// one per card, updated in place as lines evolve, never overwriting user edits, never repeating tombstoned text.
func (c *Curator) cardPortraitSummary(key string, persons []string, text string, run *store.Run) {
	s := c.St.S
	text = people.EnsureReferenceOnly(text, c.language())
	if text == "" || cardTombstoned(s, persons, text) {
		return
	}
	var lines []string
	for _, e := range cardLines(s, persons) {
		if !e.IsSensitive() {
			lines = append(lines, e.ID)
		}
	}
	for _, e := range s.Entries {
		if e.Facet == entry.People && e.Part == people.PartPortraitSummary && e.Person == key && !e.Deleted && e.MergedInto == "" && e.Status != entry.Retired {
			if userTouched(e) || e.Text == text {
				return
			}
			e = c.mutateEntryPtr(e)
			now := c.stamp()
			e.Text, e.Members, e.Updated = text, lines, now
			recountWithMode(s, e, c.applicabilityMergeMode())
			p := &entry.EventPatch{Text: entry.StrPtr(text), Recount: true}
			if len(lines) == 0 {
				p.MembersClear = true
			} else {
				p.MembersSet = slices.Clone(lines)
			}
			c.commitPatchAt(entry.EvFile, e, "", "card portrait summary", run.ID, now, p)
			run.Counts["cards_portrait_summary_updated"]++
			return
		}
	}
	e := c.create(&entry.Entry{
		Facet: entry.People, Grain: entry.Abstract, Person: key, Part: people.PartPortraitSummary,
		Type: "portrait_summary", Text: text, Inferred: true, Members: lines,
		Origin: entry.Behavior, OriginVersion: CardsPrompt, Domain: entry.Work,
		Impact: entry.Impact{Moment: "kb_lookup", Action: "summarize this person's portrait for private lookup", Object: key},
		Flags:  []string{people.FlagCard, flagNoAutoMerge},
	}, run.ID)
	recountWithMode(s, e, c.applicabilityMergeMode())
	run.Counts["cards_portrait_summary_new"]++
}

// cardOverall keeps the overall way the person and the user get along when it passes the abstract gate (5.3).
func (c *Curator) cardOverall(key string, persons []string, o cardOverall, lineIDs, keys map[string]string, run *store.Run) {
	s := c.St.S
	ref := func(x string) string {
		if id := lineIDs[x]; id != "" {
			return id
		}
		return keys[x]
	}
	a := &entry.Entry{Facet: entry.People, Grain: entry.Abstract, Person: key, Part: entry.PartInferred, Type: "overall",
		Text: strings.TrimSpace(o.Text), Default: strings.TrimSpace(o.Default), Inferred: true, Origin: entry.Behavior,
		OriginVersion: CardsPrompt, Impact: entry.Impact{Moment: "kb_lookup", Action: "answer about this person from their card", Object: key},
		Flags: []string{people.FlagCard, flagNoAutoMerge}}
	for _, l := range o.Lines {
		if id := ref(l); id != "" && !slices.Contains(a.Members, id) {
			a.Members = append(a.Members, id)
		}
	}
	sit := map[string][]string{}
	for _, x := range o.Situations {
		name := strings.TrimSpace(x.Name)
		if name == "" {
			continue
		}
		for _, l := range x.Lines {
			if id := ref(l); id != "" {
				sit[name] = append(sit[name], id)
			}
		}
		a.Situations = append(a.Situations, name)
	}
	if a.Text == "" || cardTombstoned(s, persons, a.Text) {
		return
	}
	if why := AbstractGate(s, a, sit, false); why != "" {
		run.Counts["cards_overall_blocked_"+why]++
		return
	}
	for _, e := range s.Entries {
		if e.Facet == entry.People && e.Grain == entry.Abstract && e.Person == key && e.Live() && e.Type == "overall" {
			if userTouched(e) {
				return
			}
			e = c.mutateEntryPtr(e)
			now := c.stamp()
			e.Text, e.Default, e.Members, e.Situations, e.Updated = a.Text, a.Default, a.Members, a.Situations, now
			recountWithMode(s, e, c.applicabilityMergeMode())
			p := &entry.EventPatch{
				Text:          entry.StrPtr(a.Text),
				Default:       entry.StrPtr(a.Default),
				SituationsSet: slices.Clone(a.Situations),
				Recount:       true,
			}
			if len(a.Members) == 0 {
				p.MembersClear = true
			} else {
				p.MembersSet = slices.Clone(a.Members)
			}
			c.commitPatchAt(entry.EvFile, e, "", "card overall", run.ID, now, p)
			run.Counts["cards_overall_updated"]++
			return
		}
	}
	c.create(a, run.ID)
	run.Counts["cards_overall_new"]++
}

// ---- what the page and the exits read --------------------------------------------------------------------------

// cardInput is what assembling a card reads from the state; the commitment ledger is CommitmentsDue's.
func (c *Curator) cardInput(today string) people.Input {
	s := c.St.S
	due, overdue := CommitmentsDue(s, today)
	in := people.Input{Entries: s.Entries, Contacts: s.Contacts, Merges: s.PersonMerges, Switches: s.Switches, Rhythm: s.Rhythm,
		Today: today, Names: func(p string) string { return c.personName(speaker.PersonID(p)) },
		QuoteOf: s.QuoteOf, EvidenceOf: s.EntryEvidence, MemberSummaryOf: s.MemberSummaryOf, QuoteHint: s.QuoteHintLookup(), ColdForPerson: s.ColdEntriesForPerson, ColdEntryByID: s.ColdEntryByID,
		Due: map[string]bool{}, Overdue: map[string]bool{}}
	if s.Graph == nil {
		if gh := s.GraphHotIndex(); gh != nil {
			in.GraphMerges = gh.PersonMerges
		}
	}
	for _, e := range due {
		in.Due[e.ID] = true
	}
	for _, e := range overdue {
		in.Overdue[e.ID] = true
	}
	return in
}

// cardInputWithClaims attaches the shared claims/synthesis filter source to
// cardInput when claims_read=on, routing KB person-page writeback and outward
// card/tip accessors through people.BuildCard's unified exitline.CheckSynthesisSources
// gate. Under off and shadow it performs zero disk reads and returns (in, true).
// On a corrupt or unreadable correction log under claims_read=on, it returns
// (in, false) without applying a partial prefix so read-only accessors fall back
// fail-closed to off while persistent KB writeback skips proposing unfiltered pages.
func (c *Curator) cardInputWithClaims(today string, audit *people.ClaimsFilterAudit) (people.Input, bool, func()) {
	in := c.cardInput(today)
	if c.Config().ClaimsReadMode() != ClaimsReadOn {
		return in, true, func() {}
	}
	s := c.St.S
	var loaded []settle.ApplicabilityLogEvent
	var corrIdx *settle.ApplicabilityCorrectionIndex
	if strings.TrimSpace(c.St.Dir) != "" {
		evs, issues, ok, lerr := store.LoadApplicabilityCorrectionsStrict(c.St.Dir)
		if !ok {
			cnt, stopped, reason := store.FormatApplicabilityLogIssues(issues, lerr)
			c.logf("people cards: applicability-corrections.jsonl unreadable (issues=%d stopped=%t reason=%s); falling back to claims_read=off", cnt, stopped, reason)
			return in, false, func() {}
		}
		loaded = evs
		corrIdx = settle.NewApplicabilityCorrectionIndex(evs)
	}
	src := BuildClaimsSource(s, ClaimsReadOn, loaded, corrIdx, true, nil, nil)
	var releaseLC func()
	if s != nil && s.HasColdStore() {
		var lc *store.EntryLookupCache
		lc, releaseLC = store.AcquireScopedEntryLookupCache(s)
		src.Lookup = lc.Func()
		src.LookupUncached = false
		in.ColdEntryByID = lc.Func()
	}
	rc := exitline.NewClaimsReadCache(0)
	src.ReadCache = rc
	in.ClaimsSource = src
	in.ClaimsBase = settle.ClaimsContext{
		KnownProjects:    src.KnownProjects,
		KnownProjectSet:  src.KnownProjectSet,
		MainSpaceNames:   src.MainSpaceNames,
		MainSpaceNameSet: src.MainSpaceNameSet,
	}
	in.ClaimsAudit = audit
	cleanup := func() {
		rc.Clear()
		if releaseLC != nil {
			releaseLC()
		}
	}
	return in, true, cleanup
}

// SetPersonFocus promotes a contact into the Focus Roster (focus=true) or explicitly excludes it (focus=false).
// Call it with the store's lock held.
func (c *Curator) SetPersonFocus(person, name string, focus bool) error {
	if speaker.PersonID(person) == "" {
		return fmt.Errorf("not a person: %s", person)
	}
	contacts := c.St.MutateContacts()
	if focus {
		people.SetFocus(contacts, person, name, c.today())
	} else {
		people.ExcludeFocus(contacts, person, name, c.today())
	}
	tier := entry.PortraitTierExcluded
	if focus {
		tier = entry.PortraitTierFocus
	}
	data, _ := json.Marshal(map[string]string{"person": person, "portrait_tier": tier})
	c.event(entry.Event{V: entry.EventVersionV2, At: c.stamp(), Kind: entry.EvUser, Entry: person, Detail: "person_focus", Patch: json.RawMessage(data)})
	return nil
}

// BindPersonAlias binds an alias (nickname, English name, pinyin, short name) to a contact.
// Call it with the store's lock held.
func (c *Curator) BindPersonAlias(person, alias string) error {
	if speaker.PersonID(person) == "" {
		return fmt.Errorf("not a person: %s", person)
	}
	if c.St.S.Contacts[person] == nil {
		return fmt.Errorf("unknown contact: %s", person)
	}
	contacts := c.St.MutateContacts()
	if !people.AddAlias(contacts, person, alias) {
		return nil
	}
	data, _ := json.Marshal(map[string]string{"person": person, "alias": people.CanonicalName(alias)})
	c.event(entry.Event{V: entry.EventVersionV2, At: c.stamp(), Kind: entry.EvUser, Entry: person, Detail: "person_alias", Patch: json.RawMessage(data)})
	return nil
}

// RemovePersonAlias removes an alias from a contact. Call it with the store's lock held.
func (c *Curator) RemovePersonAlias(person, alias string) error {
	if speaker.PersonID(person) == "" {
		return fmt.Errorf("not a person: %s", person)
	}
	if c.St.S.Contacts[person] == nil {
		return fmt.Errorf("unknown contact: %s", person)
	}
	contacts := c.St.MutateContacts()
	if !people.RemoveAlias(contacts, person, alias) {
		return nil
	}
	data, _ := json.Marshal(map[string]string{"person": person, "alias": people.CanonicalName(alias)})
	c.event(entry.Event{V: entry.EventVersionV2, At: c.stamp(), Kind: entry.EvUser, Entry: person, Detail: "person_alias_remove", Patch: json.RawMessage(data)})
	return nil
}

// SyncPeopleProfiles refreshes Focus Roster tiers, generates person_card proposals for Focus contacts
// (excluding LocalOnly), applies Tier 1 auto-writeback when enabled and not tripped, persists state, and publishes.
// Call without holding the store lock.
func (c *Curator) SyncPeopleProfiles(ctx context.Context, today, runID string) (proposed, applied int, err error) {
	c.CheckProfileCapability(ctx)
	c.lockRun()
	defer c.runMu.Unlock()
	c.St.Lock()
	defer c.St.Unlock()
	releaseLedgers, lerr := c.holdLedgers(store.LedgerDomainProposals, store.LedgerDomainApplied, store.LedgerDomainGraph)
	if lerr != nil {
		return 0, 0, lerr
	}
	defer releaseLedgers()
	if strings.TrimSpace(today) == "" {
		today = c.today()
	}
	if strings.TrimSpace(runID) == "" {
		runID = fmt.Sprintf("people-sync-%s-%d", today, c.now().Unix())
	}
	people.RefreshFocusTiers(c.St.MutateContacts(), c.Config().FocusLimit(), today)
	run := &store.Run{ID: runID, Kind: "people_sync", Period: today, Started: c.stamp(), Counts: map[string]int{}}
	c.proposePeople(ctx, today, run)
	proposed = run.Counts["proposal_person_card"]
	applied = c.autoApply(ctx, runID, true)
	err = c.St.Save()
	c.Publish()
	return proposed, applied, err
}

// CreateLocalPerson creates a plugin-local Focus contact (LocalOnly=true) for someone not yet in the KB.
// Call it with the store's lock held.
func (c *Curator) CreateLocalPerson(name string, aliases []string) (string, error) {
	ct := people.CreateLocalContact(c.St.MutateContacts(), "", name, aliases, c.today())
	if ct == nil {
		return "", errors.New("person name is required")
	}
	data, _ := json.Marshal(map[string]any{"person": ct.Person, "name": ct.Name, "aliases": ct.Aliases})
	c.event(entry.Event{V: entry.EventVersionV2, At: c.stamp(), Kind: entry.EvUser, Entry: ct.Person, Detail: "person_create_local", Patch: json.RawMessage(data)})
	return ct.Person, nil
}

// PersonCards lists the cards in the intersection list's order, merged groups once. Call it with the store's lock
// held.
func (c *Curator) PersonCards(today string) []people.Summary {
	in, _, cleanup := c.cardInputWithClaims(today, nil)
	defer cleanup()
	return people.List(in)
}

// PersonCard is one person's card (the merged group's when they are in one): the five parts, the counts and the
// tip for the inbox, kept apart from the evaluation and inferred lines. Call it with the store's lock held.
func (c *Curator) PersonCard(person, today string) *people.Card {
	in, _, cleanup := c.cardInputWithClaims(today, nil)
	defer cleanup()
	return people.BuildCard(in, person)
}

// PersonTip is the tip on how to communicate with a person, for the inbox exit (E): no evaluation, no quote, empty
// with K14 or K15 off. Call it with the store's lock held.
func (c *Curator) PersonTip(person string) string {
	s := c.St.S
	if !entry.On(s.Switches, entry.K14People) || !entry.On(s.Switches, entry.K15Inferred) {
		return ""
	}
	in, _, cleanup := c.cardInputWithClaims(c.today(), nil)
	defer cleanup()
	return people.BuildCard(in, person).Advice
}

// SetContact is the user adding a person to the intersection list or taking one off (people.Added, people.Removed,
// "" back to the counts). Call it with the store's lock held.
func (c *Curator) SetContact(person, name, choice string) error {
	if speaker.PersonID(person) == "" {
		return fmt.Errorf("not a person: %s", person)
	}
	if choice != people.Added && choice != people.Removed && choice != "" {
		return fmt.Errorf("unknown choice %q", choice)
	}
	people.Set(c.St.MutateContacts(), person, name, choice, c.today())
	data, _ := json.Marshal(map[string]string{"person": person, "choice": choice})
	c.event(entry.Event{V: entry.EventVersionV2, At: c.stamp(), Kind: entry.EvUser, Entry: person, Detail: "contact", Patch: json.RawMessage(data)})
	return nil
}

// MergePeople is the user saying several person entries are one person: kept in the plugin only (the hub's people
// are not touched), the card then covers all of them. Undo with SplitPeople. Call it with the store's lock held.
func (c *Curator) MergePeople(persons []string, name string) (string, error) {
	s := c.St.S
	var ps []string
	for _, p := range persons {
		if speaker.PersonID(p) == "" {
			return "", fmt.Errorf("not a person: %s", p)
		}
		if !slices.Contains(ps, p) {
			ps = append(ps, p)
		}
	}
	if len(ps) < 2 {
		return "", errors.New("a merge takes two person entries or more")
	}
	for _, m := range s.PersonMerges {
		for _, p := range ps {
			if slices.Contains(m.Persons, p) {
				return "", fmt.Errorf("%s is merged already (%s): split that first", p, m.ID)
			}
		}
	}
	id := "M-" + hash(append([]string{c.stamp()}, ps...)...)[:8]
	s.PersonMerges = append(s.PersonMerges, entry.PersonMerge{ID: id, Persons: ps, Name: strings.TrimSpace(name), At: c.stamp()})
	data, _ := json.Marshal(ps)
	c.event(entry.Event{V: entry.EventVersionV2, At: c.stamp(), Kind: entry.EvUser, Entry: id, Detail: "person_merge", Patch: json.RawMessage(data)})
	return id, nil
}

// SplitPeople undoes a merge: each person entry has its own card again. Card lines keep what was their own; actions of
// the other entries filed into them go back to wait for their own card, and lines merged away come back. Call it with
// the store's lock held.
func (c *Curator) SplitPeople(id string) error {
	s := c.St.S
	i := slices.IndexFunc(s.PersonMerges, func(m entry.PersonMerge) bool { return m.ID == id })
	if i < 0 {
		return fmt.Errorf("no merge %s", id)
	}
	m := s.PersonMerges[i]
	s.PersonMerges = slices.Delete(s.PersonMerges, i, i+1)
	for _, eid := range sortedKeys(s.Entries) {
		e := s.Entries[eid]
		if e.Facet != entry.People || e.Grain == entry.Action || !slices.Contains(m.Persons, e.Person) {
			continue
		}
		moved := 0
		for _, mid := range slices.Clone(e.Members) {
			if a := s.Entries[mid]; a != nil && a.Grain == entry.Action && a.Person != e.Person && a.Parent == e.ID {
				c.detach(a, "")
				moved++
			}
		}
		e = s.Entries[eid]
		if moved > 0 && len(e.Members) == 0 && !userTouched(e) && e.Part != people.PartAdvice {
			c.setStatus(e, entry.Retired, "person split", "")
		}
	}
	for _, eid := range sortedKeys(s.Entries) {
		e := s.Entries[eid]
		if e.Facet == entry.People && e.MergedInto != "" && slices.Contains(m.Persons, e.Person) {
			if into := s.Entries[e.MergedInto]; into != nil && into.Person != e.Person {
				_ = c.Unmerge(e.ID, "")
			}
		}
	}
	data, _ := json.Marshal(m.Persons)
	c.event(entry.Event{V: entry.EventVersionV2, At: c.stamp(), Kind: entry.EvUser, Entry: id, Detail: "person_split", Patch: json.RawMessage(data)})
	return nil
}

// ---- rhythm and catching up ------------------------------------------------------------------------------------

// observeRhythm counts the direct chats' rhythm of the days since it last did, up to today (the first time, the
// contactsWarmup days before), reading the days' units again: no model.
func (c *Curator) observeRhythm(ctx context.Context, today string) {
	s := c.St.S
	cur := s.Cursors[rhythmCursor]
	start := addDays(today, -contactsWarmup)
	if cur != "" {
		start = addDays(cur, 1)
	}
	for d := start; d <= today; d = addDays(d, 1) {
		us, err := c.unitsReadOnly(ctx, d)
		if err != nil {
			c.logf("rhythm %s: %v", d, err)
			continue
		}
		people.ObserveRhythm(s.Rhythm, d, c.contactUnits(us))
		s.Cursors[rhythmCursor] = d
	}
}

// commitRhythmLocked persists accumulated rhythm cursor and metrics without publishing a full
// snapshot. Inside RunWeekly (w != nil) it reuses w.commitLocked(false) (which is a no-op on
// dry runs and writes both state.json and weekly-checkpoint.json); standalone callers (w == nil)
// write state.json directly via c.St.Save() when backed by a directory.
// Caller MUST hold c.St.Lock().
func (c *Curator) commitRhythmLocked(w *weeklyRunner) error {
	if w != nil {
		w.cp.Stage = StageS10WeeklyPeople
		if err := w.commitLocked(false); err != nil {
			return weeklyCommitError{err: err}
		}
		return nil
	}
	if c.St == nil || c.St.Dir == "" {
		return nil
	}
	return c.St.Save()
}

// observeRhythmUnlocked counts direct chats' rhythm day by day without holding c.St.Lock() across KB RPCs.
// It queries KB "chats" once for [start, today] via RecentForKinds (skipping assistant conversations and
// all non-chat sources), caches chat metadata across days so every chat is fetched at most once, skips
// non-DM chats before Day/ownerLast/attribute/verifyRelays, and persists cursor/rhythm progress periodically
// and at safe exit points.
func (c *Curator) observeRhythmUnlocked(ctx context.Context, today string, w *weeklyRunner) error {
	if c.Src == nil {
		return nil
	}
	checkPause := w != nil && !w.dry
	c.St.Lock()
	cur := c.St.S.Cursors[rhythmCursor]
	c.St.Unlock()
	start := addDays(today, -contactsWarmup)
	if cur != "" {
		start = addDays(cur, 1)
	}
	if start > today {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if checkPause && c.BackgroundPaused() {
		return ErrBackgroundPaused
	}
	startTime, err := time.ParseInLocation("2006-01-02", start, c.loc())
	if err != nil {
		return err
	}
	candidates, err := c.recentKBChats(ctx, startTime)
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		if errors.Is(err, context.Canceled) {
			return err
		}
		c.logf("rhythm %s..%s: %v", start, today, err)
		return nil
	}

	metaCache := make(map[string]cachedChatMeta, len(candidates))
	sinceCommit := 0
	flushStandalone := func() {
		// Inside RunWeekly (w != nil), weekly.go persists state + checkpoint via saveOnCancel /
		// pauseAtBoundary on cancel or pause; avoid double-saving on shutdown. Standalone callers
		// (w == nil) flush dirty rhythm progress directly before returning.
		if w != nil || sinceCommit == 0 {
			return
		}
		c.St.Lock()
		ferr := c.commitRhythmLocked(nil)
		c.St.Unlock()
		if ferr != nil {
			c.logf("rhythm save on exit: %v", ferr)
		}
		sinceCommit = 0
	}

	for d := start; d <= today; d = addDays(d, 1) {
		if err := ctx.Err(); err != nil {
			flushStandalone()
			return err
		}
		if checkPause && c.BackgroundPaused() {
			return ErrBackgroundPaused
		}
		us, err := c.dmChatUnitsForDay(ctx, d, candidates, metaCache)
		if err != nil {
			if cerr := ctx.Err(); cerr != nil {
				flushStandalone()
				return cerr
			}
			if errors.Is(err, context.Canceled) {
				flushStandalone()
				return err
			}
			c.logf("rhythm %s: %v", d, err)
			continue
		}
		if err := ctx.Err(); err != nil {
			flushStandalone()
			return err
		}
		cus := c.contactUnits(us)
		c.St.Lock()
		if c.St.S.Rhythm == nil {
			c.St.S.Rhythm = map[string]*people.Rhythm{}
		}
		if c.St.S.Cursors == nil {
			c.St.S.Cursors = map[string]string{}
		}
		people.ObserveRhythm(c.St.S.Rhythm, d, cus)
		c.St.S.Cursors[rhythmCursor] = d
		sinceCommit++
		var commitErr error
		if sinceCommit >= rhythmCommitEvery {
			commitErr = c.commitRhythmLocked(w)
			sinceCommit = 0
		}
		c.St.Unlock()
		if commitErr != nil {
			return commitErr
		}
	}
	if sinceCommit > 0 {
		c.St.Lock()
		commitErr := c.commitRhythmLocked(w)
		c.St.Unlock()
		if commitErr != nil {
			return commitErr
		}
	}
	return nil
}

// weeklyPeopleUnlocked runs S10_weekly_people (rhythm catch-up, Focus Roster card pass, person page proposals)
// without holding c.St.Lock() during KB RPCs or model calls.
func (c *Curator) weeklyPeopleUnlocked(ctx context.Context, m model.Model, days []string, k *known, run *store.Run, w *weeklyRunner) error {
	today := days[len(days)-1]
	if err := c.observeRhythmUnlocked(ctx, today, w); err != nil {
		return err
	}
	if err := c.runCardsUnlocked(ctx, m, today, run, w); err != nil {
		return err
	}
	c.St.Lock()
	c.proposePeopleWithKnown(today, k, nil, run)
	run.Notes = append(run.Notes, c.peopleNotes(today, run)...)
	c.St.Unlock()
	return nil
}

// PeopleCatchUp counts the intersection list and the direct chats' rhythm for days already curated without them (a
// state from before the list, a replay): no model. Call it with the store's lock held.
func (c *Curator) PeopleCatchUp(ctx context.Context, from, to string) error {
	for d := from; d <= to; d = addDays(d, 1) {
		us, err := c.unitsReadOnly(ctx, d)
		if err != nil {
			return err
		}
		c.observeContacts(ctx, d, us)
	}
	c.observeRhythm(ctx, to)
	return nil
}

// weeklyPeople is the people part of the weekly pass: the rhythm brought up to date, the card pass, and the person
// pages proposed.
func (c *Curator) weeklyPeople(ctx context.Context, m model.Model, days []string, run *store.Run) {
	today := days[len(days)-1]
	c.observeRhythm(ctx, today)
	c.RunCards(ctx, m, today, run)
	c.proposePeople(ctx, today, run)
	run.Notes = append(run.Notes, c.peopleNotes(today, run)...)
}

// peopleNotes are the weekly report's lines on people: the promises either way due soon or possibly overdue (never
// closed by the curator), what the card pass did, and how the cards are used.
func (c *Curator) peopleNotes(today string, run *store.Run) []string {
	s := c.St.S
	var out []string
	due, overdue := CommitmentsDue(s, today)
	line := func(e *entry.Entry, mark string) string {
		cm := e.Commitment
		who, head := cm.To, "用户答应"
		if cm.To == entry.WhoSelf {
			who, head = cm.From, "对方答应用户"
		}
		name := c.personName(speaker.PersonID(who))
		if name == "" {
			name = who
		}
		return fmt.Sprintf("承诺（%s）：%s%s：%s（到期 %s）", mark, name, head, clip(cm.What, 60), cm.Due)
	}
	for _, e := range due {
		if !e.IsSensitive() {
			out = append(out, line(e, "快到期"))
		}
	}
	for _, e := range overdue {
		if !e.IsSensitive() {
			out = append(out, line(e, "可能逾期，没有完成的证据，不自动关"))
		}
	}
	if n := run.Counts["cards_people"]; n > 0 || run.Counts["proposal_person_card"] > 0 {
		wait := "等 hub 放行后才写"
		if c.ProfilesReleased() {
			wait = "按提议流程写"
		}
		out = append(out, fmt.Sprintf("画像卡：本周整理 %d 人，新行 %d、改写 %d、冲突并排 %d；人物页提议：事实 %d 条，整张卡 %d 份（分四部分写成人物画像，%s；没有出处没写 %d 条，超出上限没写 %d 条）",
			n, run.Counts["cards_lines_new"], run.Counts["cards_lines_reworded"], run.Counts["cards_conflicts"],
			run.Counts["proposal_person_fact"], run.Counts["proposal_person_card"], wait, run.Counts["profile_no_source"], run.Counts["profile_dropped"]))
		if entry.On(s.Switches, entry.K14People) && entry.On(s.Switches, entry.K15Inferred) {
			out = append(out, "画像卡的用法：起草回复时只用每人一条「沟通上要注意什么」来调语气和重点，评价和推断的原句不会写进草稿；但语气本身可能让对方有所察觉，不想这样用可以在开关页关掉 K15 或 K14")
		}
	}
	for _, w := range c.ProfileWarnings() {
		out = append(out, "人物画像没送到："+w)
	}
	return out
}

// ---- the person page (exit C) ------------------------------------------------------------------------------------

// proposePeople proposes writing Focus Roster cards (non-LocalOnly) to their KB person pages as this extension's
// sectioned person profile (facts, the user's own words, inferences, and commitments kept apart, every item with
// where it comes from and explicit [转述 · 来自 <SpeakerName>] for third-party reports; profiles.go).
// Per-fact person_fact pin spam is retired because facts are already carried in person_card.Facts.
// K14 off writes nothing; K15 off leaves inferences out; K22 controls sensitive categories.
func (c *Curator) proposePeople(ctx context.Context, today string, run *store.Run) {
	c.proposePeopleWithKnown(today, nil, func() *known { return c.knownEntities(ctx) }, run)
}

// proposePeopleWithKnown proposes writing Focus Roster cards using pre-fetched known entities (zero RPCs when k != nil).
func (c *Curator) proposePeopleWithKnown(today string, k *known, loadKnown func() *known, run *store.Run) {
	s := c.St.S
	c.ReleaseProfiles()
	if !entry.On(s.Switches, entry.K14People) {
		return
	}
	seen := map[string]bool{}
	var claimsAudit people.ClaimsFilterAudit
	in, claimsOK, cleanupClaims := c.cardInputWithClaims(today, &claimsAudit)
	defer cleanupClaims()
	if !claimsOK {
		run.Counts["people_writeback_skipped_log_unreadable"]++
		c.logf("propose people skipped: applicability-corrections.jsonl unreadable under claims_read=on (skipped=%d)", run.Counts["people_writeback_skipped_log_unreadable"])
		return
	}
	if loader := s.NewColdPersonLoader(); loader != nil {
		defer loader.Close()
		in.ColdForPerson = loader.ForPerson
	}
	idx := people.NewCardIndex(in)
	inferred := entry.On(s.Switches, entry.K15Inferred)
	for _, ct := range people.FocusRoster(s.Contacts, c.Config().FocusLimit(), today) {
		key := idx.Key(ct.Person)
		if seen[key] {
			continue
		}
		seen[key] = true
		card := idx.BuildCard(key)
		if card.LocalOnly {
			continue // plugin-local contacts have no KB person page to write back to
		}
		asOf := cardAsOf(card)
		if asOf == "" && !slices.ContainsFunc(card.Persons, func(p string) bool { return c.profileWritten("people/" + speaker.PersonID(p)) }) {
			continue // nothing folded yet, and nothing written to take down
		}
		prof, st := c.cardProfile(card, inferred)
		run.Counts["profile_no_source"] += st.NoSource
		run.Counts["profile_dropped"] += st.Dropped
		if k == nil && loadKnown != nil {
			k = loadKnown()
		}
		if k == nil {
			continue
		}
		var ids []string
		for _, sec := range people.Sections {
			for _, l := range card.Parts[sec] {
				if !l.Pending {
					ids = append(ids, l.ID)
				}
			}
		}
		if card.PortraitSummaryID != "" {
			ids = append(ids, card.PortraitSummaryID)
		}
		for _, p := range card.Persons {
			pid := speaker.PersonID(p)
			if k.people[pid] == "" {
				continue
			}
			target := "people/" + pid
			if prof.Empty() && !c.profileWritten(target) {
				continue // nothing to write and nothing written before to take down
			}
			if c.profileSame(target, &prof) {
				continue // the person page has this one already
			}
			detail := fmt.Sprintf("写进「%s」的人物画像（只替换本插件自己那份）：事实 %d、用户原话 %d、推断 %d、承诺 %d；每条带出处，推断带依据；%d 字节",
				target, len(prof.Facts), len(prof.Views), len(prof.Inferences), len(prof.Commitments), kbsrc.ProfileBytes(&prof))
			if st.Dropped > 0 || st.NoSource > 0 {
				detail += fmt.Sprintf("；超出 hub 上限没写 %d 条，没有出处没写 %d 条", st.Dropped, st.NoSource)
			}
			if prof.Empty() {
				detail = fmt.Sprintf("「%s」的卡上已没有能写的内容：从人物页撤下本插件的画像", target)
			}
			needs := ""
			if !c.ProfilesReleased() {
				needs = ProfileNeeds
			}
			pp := prof
			ch := Change{Update: &wire.KBUpdateParams{Kind: "people", ID: pid}, Profile: &pp}
			pr := c.propose("person_card", "人物画像写进人物页", detail, target, ch, ids, nil, needs)
			if pr.Created == c.today() {
				run.Counts["proposal_person_card"]++
				for _, old := range c.St.MutateProposals() {
					if old.ID != pr.ID && old.Kind == "person_card" && old.Target == target && (old.Status == "pending" || old.Status == "blocked" || old.Status == "later") {
						old.Status, old.Decided = "expired", c.today() // a newer card replaces it
					}
				}
			}
		}
	}
	if claimsAudit.Total > 0 {
		run.Counts["people_claims_filtered"] += claimsAudit.Total
		c.logf("propose people claims_read filtered=%d reasons=%v ids=%v", claimsAudit.Total, claimsAudit.ByReason, claimsAudit.ExcludedIDs)
	}
}

// profileWritten says whether a person page has a profile of this extension now (a write not undone, and not a
// removal).
func (c *Curator) profileWritten(target string) bool {
	return c.lastProfile(target) != nil
}

// profileSame says whether the person page has this very profile from this extension now.
func (c *Curator) profileSame(target string, p *kbsrc.PersonProfile) bool {
	last := c.lastProfile(target)
	if last == nil {
		return p.Empty()
	}
	a, _ := json.Marshal(last)
	b, _ := json.Marshal(p)
	return string(a) == string(b)
}

// lastProfile is the profile the last person_card write not undone left on a person page (nil: none).
func (c *Curator) lastProfile(target string) *kbsrc.PersonProfile {
	s := c.St.S
	for i := len(s.Applied) - 1; i >= 0; i-- {
		a := s.Applied[i]
		if a.Kind != "person_card" || a.Entity != target {
			continue
		}
		if a.Undone != "" {
			return nil
		}
		var p kbsrc.PersonProfile
		if json.Unmarshal(a.After, &p) != nil || p.Empty() {
			return nil
		}
		return &p
	}
	return nil
}

// ProfileStats is what building a card's profile left out.
type ProfileStats = kbsrc.FitStats

// cardProfile is a card as the hub's person profile:
//
//   - facts: the fact lines and the non-inferred lines of working together, in the user's version when they edited
//     one; a fact only others said, or one another line disagrees with, says so in its text;
//   - views: the user's own words about the person, quoted as said (a line the user wrote or edited is their words
//     as they are), from where they said them;
//   - inferences (K15 on): the inferred lines and the inferred lines of working together, each with its basis: how
//     many occurrences, whether that is little, whether only others said it, whether another line disagrees;
//   - commitments: the promises either way, owes by direction, due and done; a promise not between the user and
//     them is a fact about them, labelled so.
//
// Every item names where it comes from (profileSource); one with no source the hub can follow is left out. Lines not
// folded yet are left out. Over the hub's bounds the inferences with least evidence go first, then commitments
// (done first), then facts, the user's words last (kbsrc.FitProfile).
func (c *Curator) cardProfile(card *people.Card, inferred bool) (kbsrc.PersonProfile, ProfileStats) {
	s := c.St.S
	zh := !strings.HasPrefix(c.language(), "en") && !strings.HasPrefix(c.language(), "ja")
	say := func(z, e string) string {
		if zh {
			return z
		}
		return e
	}
	const (
		tierInferred = iota * 1_000_000
		tierDone
		tierOpen
		tierFact
		tierView
	)
	var cands []kbsrc.ProfileCandidate
	var noSource int
	add := func(cd kbsrc.ProfileCandidate, sources []string) {
		if len(sources) == 0 {
			noSource++
			return
		}
		if cd.Part == kbsrc.PartCommitments {
			cd.Commitment.Sources = sources
		} else {
			cd.Item.Sources = sources
		}
		cands = append(cands, cd)
	}
	reportedSpeaker := func(l people.Line) string {
		if l.Reported == 0 && !l.ReportedOnly && len(l.ReportedBy) == 0 {
			return ""
		}
		if len(l.ReportedBy) > 0 {
			return strings.Join(l.ReportedBy, "、")
		}
		return "他人"
	}
	fact := func(l people.Line) {
		text := l.Text
		var marks []string
		if l.ReportedOnly {
			marks = append(marks, say("只来自别人转述", "only from what others said"))
		}
		repBy := reportedSpeaker(l)
		if repBy != "" {
			marks = append(marks, people.FormatReportedTag(l.ReportedBy))
		}
		if len(l.Conflicts) > 0 {
			marks = append(marks, say("与另一条说法冲突", "another line disagrees"))
		}
		if len(marks) > 0 {
			text += say("（"+strings.Join(marks, "；")+"）", " ("+strings.Join(marks, "; ")+")")
		}
		keep := tierFact + l.Evidence
		if l.ReportedOnly {
			keep = tierFact
		}
		add(kbsrc.ProfileCandidate{Part: kbsrc.PartFacts, Item: kbsrc.ProfileItem{Text: text}, ReportedBy: repBy, Keep: keep}, lineSources(s, l.ID))
	}
	guess := func(l people.Line) {
		var b []string
		if l.Few {
			b = append(b, fmt.Sprintf(say("证据少（%d 条）", "little evidence (%d)"), l.Evidence))
		} else {
			b = append(b, fmt.Sprintf(say("证据 %d 条", "%d occurrences"), l.Evidence))
		}
		if l.Lines > 0 {
			b = append(b, fmt.Sprintf(say("原话 %d 行，其中别人转述 %d 行", "%d lines said, %d of them by others"), l.Lines, l.Reported))
		}
		if l.ReportedOnly {
			b = append(b, say("只来自转述", "only from what others said"))
		}
		repBy := reportedSpeaker(l)
		if repBy != "" {
			b = append(b, people.FormatReportedTag(l.ReportedBy))
		}
		if len(l.Conflicts) > 0 {
			b = append(b, say("与另一条说法冲突", "another line disagrees"))
		}
		if l.Dim != "" {
			b = append(b, say("方面：", "aspect: ")+l.Dim)
		}
		if l.UserEdited {
			b = append(b, say("用户改过措辞", "worded by the user"))
		}
		keep := tierInferred + l.Evidence*10
		if !l.ReportedOnly {
			keep += 5
		}
		add(kbsrc.ProfileCandidate{Part: kbsrc.PartInferences, Item: kbsrc.ProfileItem{Text: l.Text, Basis: strings.Join(b, say("；", "; "))}, ReportedBy: repBy, Keep: keep},
			lineSources(s, l.ID))
	}
	for _, l := range card.Parts[people.SecFacts] {
		if !l.Pending {
			fact(l)
		}
	}
	for _, l := range card.Parts[people.SecCollab] {
		switch {
		case l.Pending:
		case !l.Inferred:
			fact(l)
		case inferred:
			guess(l)
		}
	}
	for _, l := range card.Parts[people.SecUserEval] {
		if l.Pending {
			continue
		}
		if l.UserEdited {
			// The user wrote or edited this line: it is their own word as it stands.
			add(kbsrc.ProfileCandidate{Part: kbsrc.PartViews, Item: kbsrc.ProfileItem{Text: l.Text}, Keep: tierView + l.Evidence + 1}, []string{kbsrc.SourceUser})
			continue
		}
		views := 0
		seen := map[string]bool{}
		for _, ev := range lineEvidence(s, l.ID) {
			if views >= 3 {
				break
			}
			q := strings.TrimSpace(s.QuoteOf(ev))
			if !userSaid(ev) || q == "" || seen[norm.Q(q)] {
				continue
			}
			seen[norm.Q(q)] = true
			views++
			var src []string
			if x := profileSource(ev); x != "" {
				src = []string{x}
			}
			add(kbsrc.ProfileCandidate{Part: kbsrc.PartViews, Item: kbsrc.ProfileItem{Text: q}, Keep: tierView + l.Evidence}, src)
		}
		if views == 0 {
			noSource++ // an evaluation with none of the user's words behind it: not written as theirs
		}
	}
	if inferred {
		if card.PortraitSummaryID != "" && strings.TrimSpace(card.PortraitSummary) != "" {
			srcs := lineSources(s, card.PortraitSummaryID)
			if len(srcs) > 0 {
				add(kbsrc.ProfileCandidate{
					Part: kbsrc.PartInferences,
					Item: kbsrc.ProfileItem{
						Text:  people.EnsureReferenceOnly(card.PortraitSummary, c.language()),
						Basis: say("综合画像摘要（仅供参考）", "Portrait summary (for reference only)"),
					},
					Keep: tierInferred + 500_000,
				}, srcs)
			}
		}
		for _, l := range card.Parts[people.SecInferred] {
			if !l.Pending {
				guess(l)
			}
		}
	}
	for _, l := range card.Parts[people.SecCommitments] {
		cm := l.Commitment
		if cm == nil {
			continue
		}
		repBy := reportedSpeaker(l)
		owes := ""
		switch l.Direction {
		case "user_owes":
			owes = kbsrc.OwesUser
		case "they_owe":
			owes = kbsrc.OwesThem
		}
		if owes == "" {
			// Not between the user and them (a promise to someone else, or a side not resolved): the hub's commitments
			// are the user's and theirs only, so it is a fact about them, labelled.
			mark := say("（对方和别人之间的承诺，不是和用户）", " (a promise between them and someone else, not the user)")
			if cm.From == "" || cm.To == "" {
				mark = say("（承诺，没认出另一方是谁）", " (a promise; the other side is not known)")
			}
			add(kbsrc.ProfileCandidate{Part: kbsrc.PartFacts, Item: kbsrc.ProfileItem{Text: cm.What + mark}, ReportedBy: repBy, Keep: tierFact}, lineSources(s, l.ID))
			continue
		}
		keep := tierOpen + l.Evidence
		if cm.Done != "" {
			keep = tierDone + l.Evidence
		}
		add(kbsrc.ProfileCandidate{Part: kbsrc.PartCommitments, ReportedBy: repBy, Keep: keep,
			Commitment: kbsrc.ProfileCommitment{Text: cm.What, Owes: owes, Due: cm.Due, Done: cm.Done != ""}}, lineSources(s, l.ID))
	}
	prof, st := kbsrc.FitProfile(cands)
	st.NoSource += noSource
	return prof, st
}

// userSaid says whether an evidence line is the user's own word.
func userSaid(ev entry.Evidence) bool {
	return ev.Who == entry.WhoSelf || ev.Role == voice.RoleUser
}

// lineEvidence is what a card line rests on: its own evidence and its members', a level at a time, the newest day
// first.
func lineEvidence(s *store.State, id string) []entry.Evidence {
	var out []entry.Evidence
	seen := map[string]bool{}
	level := []string{id}
	for len(level) > 0 {
		var next []string
		for _, x := range level {
			e := s.Entries[x]
			if e == nil || seen[x] || (x != id && e.Deleted) {
				continue
			}
			seen[x] = true
			out = append(out, s.EntryEvidence(e)...)
			next = append(next, e.Members...)
		}
		level = next
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Day > out[j].Day })
	return out
}

// lineSources are the sources of a card line: where its evidence was said, the newest first, distinct, at most
// kbsrc.ProfileSourcesMost.
func lineSources(s *store.State, id string) []string {
	var out []string
	for _, ev := range lineEvidence(s, id) {
		x := profileSource(ev)
		if x == "" || slices.Contains(out, x) {
			continue
		}
		out = append(out, x)
		if len(out) == kbsrc.ProfileSourcesMost {
			break
		}
	}
	return out
}

// profileSource is where an evidence line was said, as the hub takes a profile item's source ("" when none):
//
//   - a knowledge-base chat's day: chats/<id>/messages/<day>.md;
//   - a recording, a document, a meeting, an event of the knowledge base: <kind>/<id>;
//   - a URL as it is;
//   - the user's own words in the assistant's conversations, agent sessions, cards, to-dos and "about me": "user"
//     (none of those is a knowledge-base path); anything else said there is no source.
func profileSource(ev entry.Evidence) string {
	ref := strings.TrimSpace(ev.Ref)
	if strings.HasPrefix(ref, "http://") || strings.HasPrefix(ref, "https://") {
		return ref
	}
	kind, id, ok := strings.Cut(ref, "/")
	if !ok || id == "" {
		return ""
	}
	switch kind {
	case "chats":
		if strings.HasPrefix(id, convsrc.Prefix) {
			break // the assistant's conversations: not in the knowledge base
		}
		if _, err := time.Parse("2006-01-02", ev.Day); err != nil {
			return ""
		}
		return "chats/" + id + "/messages/" + ev.Day + ".md"
	case "recordings", "docs", "meetings", "events":
		return kind + "/" + id
	}
	if userSaid(ev) && (kind == "chats" || srcs.DayKind(kind)) && kind != srcs.KindMemory {
		return kbsrc.SourceUser
	}
	return ""
}

// cardAsOf is the last day a card's folded lines rest on ("" when nothing is folded yet): the page says "as of" it,
// so the same card proposed again is the same proposal.
func cardAsOf(card *people.Card) string {
	last := ""
	for _, sec := range people.Sections {
		for _, l := range card.Parts[sec] {
			if !l.Pending && l.Last > last {
				last = l.Last
			}
		}
	}
	return last
}

// RunPeople runs the people part of the weekly pass on its own, as of a day: the intersection list and the rhythm
// caught up from the days given (no model), the card pass, and the person pages proposed. For a state curated before
// the cards (a replay); the scheduled passes do the same within the daily and weekly runs.
func (c *Curator) RunPeople(ctx context.Context, from, to string, dry bool) (*store.Run, error) {
	if !dry {
		c.lockRun()
		defer c.runMu.Unlock()
	}
	c.St.Lock()
	defer c.St.Unlock()
	releaseCold, cerr := c.holdCold()
	if cerr != nil {
		return nil, cerr
	}
	defer releaseCold()
	releaseLedgers, lerr := c.holdLedgers(store.LedgerDomainProposals, store.LedgerDomainApplied, store.LedgerDomainGraph, store.LedgerDomainTelemetry)
	if lerr != nil {
		return nil, lerr
	}
	defer releaseLedgers()
	run := &store.Run{ID: fmt.Sprintf("people-%s-%d", to, c.now().Unix()), Kind: "people", Period: to,
		Started: c.stamp(), DryRun: dry, Counts: map[string]int{}}
	if err := c.PeopleCatchUp(ctx, from, to); err != nil {
		return nil, err
	}
	var m model.Model
	var metered *model.Metered
	if c.Model != nil {
		metered = &model.Metered{Model: c.Model, Usage: c.St, Day: to}
		m = metered
	}
	c.RunCards(ctx, m, to, run)
	c.proposePeople(ctx, to, run)
	if metered != nil {
		run.Counts["model_calls"] = metered.Calls
	}
	run.Finished = c.stamp()
	c.St.S.Runs = append(c.St.S.Runs, run)
	if dry {
		return run, nil
	}
	return run, c.St.Save()
}
