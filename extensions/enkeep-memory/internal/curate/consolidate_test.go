package curate

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stub"
)

// All texts here are placeholders (user-a, project-x): the tests check the plumbing and the gates; whether two texts
// mean the same is the model's call, played by funcModel.

// act is a placeholder action entry with one quoted line.
func act(f entry.Facet, text, ref, day, quote string) *entry.Entry {
	return &entry.Entry{Facet: f, Grain: entry.Action, Text: text, Domain: entry.Work, Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: ref, Day: day, N: 1, Who: entry.WhoSelf, Role: "user", Quote: quote}}}
}

// funcModel answers each request with what answer returns for its step and decoded input.
type funcModel struct {
	answer func(step string, in map[string]any) any
	mu     sync.Mutex // consolidation asks from several workers at once
	reqs   []model.Request
}

func (m *funcModel) Complete(_ context.Context, r model.Request) (model.Response, error) {
	m.mu.Lock()
	m.reqs = append(m.reqs, r)
	m.mu.Unlock()
	var in map[string]any
	_ = json.Unmarshal([]byte(r.User), &in)
	b, _ := json.Marshal(m.answer(r.Step, in))
	return model.Response{Text: string(b)}, nil
}

// items lists a consolidation input's items with their candidates' texts, for a funcModel to decide on.
func items(in map[string]any) (out []map[string]any, text map[string]string) {
	text = map[string]string{}
	for _, e := range in["entries"].([]any) {
		m := e.(map[string]any)
		text[m["id"].(string)] = m["text"].(string)
	}
	for _, it := range in["items"].([]any) {
		out = append(out, it.(map[string]any))
	}
	return out, text
}

func newRunT() *store.Run { return &store.Run{ID: "t", Counts: map[string]int{}} }

func lockedCurator(t *testing.T) *Curator {
	t.Helper()
	c, _ := newCurator(t, &stub.Model{}, "review")
	c.St.Lock()
	t.Cleanup(c.St.Unlock)
	return c
}

// Synonyms are merged by the model's judgement, across languages: an English class and a Chinese action that mean
// the same are one; two new actions of one kind in a batch start one class; a new class named like an existing one
// is filed there by the hard check.
func TestSynonymsMerged(t *testing.T) {
	c := lockedCurator(t)
	ctx := context.Background()
	en := c.create(&entry.Entry{Facet: entry.Interaction, Grain: entry.Class, Text: "project-x: water the roots first, leaves after"}, "t")
	zh := c.Observe(act(entry.Interaction, "project-x：浇花先浇根部再浇叶面", "chats/persona-a", "2026-11-02", "quote-a"), "t")
	n1 := c.Observe(act(entry.Workflow, "user-a checks the diff before merging (1)", "chats/c1", "2026-11-02", "quote-b"), "t")
	n2 := c.Observe(act(entry.Workflow, "user-a checks the diff before merging (2)", "chats/c2", "2026-11-03", "quote-c"), "t")
	c.create(&entry.Entry{Facet: entry.Judgement, Grain: entry.Class, Text: "class-y existing"}, "t")
	n3 := c.Observe(act(entry.Judgement, "action-y", "chats/c3", "2026-11-03", "quote-d"), "t")
	m := &funcModel{answer: func(step string, in map[string]any) any {
		its, text := items(in)
		var ds []map[string]any
		for _, it := range its {
			id := it["id"].(string)
			switch in["facet"] {
			case "interaction": // the model reads the Chinese item as the English class
				for _, cand := range it["candidates"].([]any) {
					if strings.Contains(text[cand.(string)], "roots first") {
						ds = append(ds, map[string]any{"item": id, "action": "file", "entry": cand, "reason": "same"})
					}
				}
			case "workflow":
				ds = append(ds, map[string]any{"item": id, "action": "new", "reason": "kind", "new": map[string]any{"key": "k1", "type": "review", "text": "user-a checks the diff before merging"}})
			case "judgement": // a "new" class whose text is an existing class's
				ds = append(ds, map[string]any{"item": id, "action": "new", "reason": "kind", "new": map[string]any{"key": "k", "type": "t", "text": "class-y existing"}})
			}
		}
		return map[string]any{"decisions": ds}
	}}
	run := newRunT()
	if err := c.Consolidate(ctx, m, "2026-11-03", run); err != nil {
		t.Fatal(err)
	}
	s := c.St.S
	if s.Entries[zh].Parent != en.ID || en.Count != 1 || !slices.Contains(en.Members, zh) {
		t.Fatalf("cross-language synonym not filed: parent %q members %v count %d", s.Entries[zh].Parent, en.Members, en.Count)
	}
	p1, p2 := s.Entries[n1].Parent, s.Entries[n2].Parent
	if p1 == "" || p1 != p2 || s.Entries[p1].Count != 2 || len(s.Entries[p1].ActiveDays) != 2 || s.Entries[p1].Sessions != 2 {
		t.Fatalf("one new class for both: %q %q %+v", p1, p2, s.Entries[p1])
	}
	if s.Entries[n3].Parent != EntryID(entry.Judgement, entry.Class, "class-y existing", "") || run.Counts["consolidate_hard_merged"] != 1 {
		t.Fatalf("hard check: %q %v", s.Entries[n3].Parent, run.Counts)
	}
	// every action handled exactly once: nothing is pending
	if len(pending(s, "2026-11-03")[entry.Workflow]) != 0 || len(pending(s, "2026-11-03")[entry.Interaction]) != 0 {
		t.Error("an action is still pending")
	}
	// undo: the merge into the existing class is undone, the action stands alone and is not filed again
	if err := c.Unfile(n3, "t"); err != nil || s.Entries[n3].Parent != "" || !slices.Contains(s.Entries[n3].Flags, flagStandalone) {
		t.Fatalf("unfile: %v %+v", err, s.Entries[n3])
	}
}

// One sighting counts once per entry, session and day; the scopes of a class are the union of its members'.
func TestCountsOncePerSessionAndDay(t *testing.T) {
	c := lockedCurator(t)
	a := act(entry.Workflow, "action-z", "chats/c1", "2026-11-02", "q1")
	a.Scopes = []entry.Scope{{Kind: entry.ScopeProject, Name: "project-x"}}
	id := c.Observe(a, "t")
	again := act(entry.Workflow, "action-z", "chats/c1", "2026-11-02", "q2")
	again.Evidence[0].N = 2
	again.Scopes = []entry.Scope{{Kind: entry.ScopeProject, Name: "project-y"}}
	c.Observe(again, "t")
	third := act(entry.Workflow, "action-z", "chats/c2", "2026-11-02", "q3")
	third.Scopes = again.Scopes
	c.Observe(third, "t")
	e := c.St.S.Entries[id]
	if e.Count != 2 || e.Sessions != 2 || len(e.ActiveDays) != 1 || len(e.Scopes) != 2 {
		t.Fatalf("counts: count %d sessions %d days %v scopes %v", e.Count, e.Sessions, e.ActiveDays, e.Scopes)
	}
}

// A counter-example is kept apart: not a member, it adds a chance and not an occurrence, and enough of them lately
// make the class shifting.
func TestCounterKeptApart(t *testing.T) {
	c := lockedCurator(t)
	k := c.create(&entry.Entry{Facet: entry.Judgement, Grain: entry.Class, Text: "class-c"}, "t")
	for i, d := range []string{"2026-11-01", "2026-11-02", "2026-11-03"} {
		id := c.Observe(act(entry.Judgement, "pos-"+d, "chats/c"+d, d, "q"), "t")
		if err := c.File(id, k.ID, "t"); err != nil {
			t.Fatal(err, i)
		}
	}
	neg := c.Observe(act(entry.Judgement, "neg", "chats/n", "2026-11-04", "q"), "t")
	m := &funcModel{answer: func(step string, in map[string]any) any {
		its, _ := items(in)
		return map[string]any{"decisions": []any{map[string]any{"item": its[0]["id"], "action": "counter", "entry": its[0]["candidates"].([]any)[0], "reason": "other way"}}}
	}}
	if err := c.Consolidate(context.Background(), m, "2026-11-04", newRunT()); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(k.Members, neg) || !slices.Contains(k.Counters, neg) || k.Count != 3 || k.Chances != 4 {
		t.Fatalf("counter: members %v counters %v count %d chances %d", k.Members, k.Counters, k.Count, k.Chances)
	}
	if k.Status != entry.Shifting {
		t.Errorf("1 of 4 recent chances against: status %s", k.Status)
	}
}

// The user's own entries survive a weekly pass: their text, pin and status; the review does not demote them and
// the consolidation never merges them away.
func TestUserEditedSurvivesWeekly(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "review")
	c.St.Lock()
	k := c.create(&entry.Entry{Facet: entry.Workflow, Grain: entry.Class, Type: "review", Text: "class-u", Impact: entry.Impact{Moment: "task_start", Action: "x"}}, "t")
	for _, d := range []string{"2026-11-03", "2026-11-04", "2026-11-05"} {
		id := c.Observe(act(entry.Workflow, "u-"+d, "chats/u"+d, d, "q"), "t")
		_ = c.File(id, k.ID, "t")
	}
	if err := c.UserAct(k.ID, ActEdit, "user-a's own words for class-u"); err != nil {
		t.Fatal(err)
	}
	_ = c.UserAct(k.ID, ActPin, "")
	other := c.create(&entry.Entry{Facet: entry.Workflow, Grain: entry.Class, Type: "review", Text: "class-u copy"}, "t")
	if err := c.Merge(k.ID, other.ID, "test", "t"); err == nil {
		t.Fatal("the user's entry was merged away")
	}
	c.St.Unlock()
	c.Model = &funcModel{answer: func(step string, in map[string]any) any {
		switch step {
		case "review": // the review says it changes nothing: the user's entry is not even asked
			var as []any
			for _, it := range in["items"].([]any) {
				as = append(as, map[string]any{"id": it.(map[string]any)["id"], "moment": "none", "reason": "none", "holds_for_anyone": true})
			}
			return map[string]any{"answers": as}
		case "abstract":
			return map[string]any{"abstracts": []any{}}
		}
		return map[string]any{"decisions": []any{}}
	}}
	if _, err := c.RunWeekly(context.Background(), "2026-W45", false); err != nil {
		t.Fatal(err)
	}
	e := c.St.S.Entries[k.ID]
	if e.User == nil || e.User.Text != "user-a's own words for class-u" || e.Text != "class-u" || !e.Pinned || e.Status != entry.Stable || !e.Live() {
		t.Fatalf("after weekly: %+v", e)
	}
}

// A deleted entry's content is dropped when it comes again: the same text at once, and the same meaning when the
// model files a new action into the deleted class.
func TestTombstoneDrops(t *testing.T) {
	c := lockedCurator(t)
	id := c.Observe(act(entry.Persona, "persona-x", "chats/a", "2026-11-01", "q"), "t")
	if err := c.UserAct(id, ActDelete, ""); err != nil {
		t.Fatal(err)
	}
	if got := c.Observe(act(entry.Persona, "persona-x", "chats/b", "2026-11-02", "q"), "t"); got != "" {
		t.Fatalf("the same content made again: %s", got)
	}
	k := c.create(&entry.Entry{Facet: entry.Persona, Grain: entry.Class, Text: "class-d"}, "t")
	if err := c.UserAct(k.ID, ActDelete, ""); err != nil {
		t.Fatal(err)
	}
	a := c.Observe(act(entry.Persona, "persona-y says class-d again", "chats/c", "2026-11-03", "q"), "t")
	m := &funcModel{answer: func(step string, in map[string]any) any {
		its, text := items(in)
		for _, cand := range its[0]["candidates"].([]any) {
			if text[cand.(string)] == "class-d" {
				return map[string]any{"decisions": []any{map[string]any{"item": its[0]["id"], "action": "file", "entry": cand, "reason": "same"}}}
			}
		}
		return map[string]any{"decisions": []any{}}
	}}
	run := newRunT()
	if err := c.Consolidate(context.Background(), m, "2026-11-03", run); err != nil {
		t.Fatal(err)
	}
	if !c.St.S.Entries[a].Deleted || run.Counts["consolidate_tombstoned"] != 1 || slices.Contains(k.Members, a) {
		t.Fatalf("tombstoned meaning kept: %+v %v", c.St.S.Entries[a], run.Counts)
	}
}

// Replaying events.jsonl over nothing gives the same entries, after every kind of change.
func TestReplayEvents(t *testing.T) {
	c := lockedCurator(t)
	s := c.St.S
	k := c.create(&entry.Entry{Facet: entry.Judgement, Grain: entry.Class, Text: "class-r"}, "t")
	k2 := c.create(&entry.Entry{Facet: entry.Judgement, Grain: entry.Class, Text: "class-r2"}, "t")
	a := c.Observe(act(entry.Judgement, "r-a", "chats/a", "2026-11-01", "q"), "t")
	b := c.Observe(act(entry.Judgement, "r-b", "chats/b", "2026-11-02", "q"), "t")
	n := c.Observe(act(entry.Judgement, "r-n", "chats/n", "2026-11-03", "q"), "t")
	c.Observe(act(entry.Judgement, "r-a", "chats/a2", "2026-11-04", "q"), "t")
	_ = c.File(a, k.ID, "t")
	_ = c.File(b, k2.ID, "t")
	_ = c.Counter(n, k.ID, "t")
	_ = c.Merge(k2.ID, k.ID, "same", "t")
	_ = c.Unmerge(k2.ID, "t")
	w := c.Observe(&entry.Entry{Facet: entry.World, Grain: entry.Class, Text: "user-a reports_to user-b", Subject: "person:a", Predicate: "reports_to",
		Target: "person:b", Evidence: []entry.Evidence{{Ref: "chats/w", Day: "2026-11-01", Quote: "q"}}}, "t")
	w2 := c.Observe(act(entry.World, "user-a now reports to user-c", "chats/w2", "2026-11-05", "q"), "t")
	_ = c.Invalidate(w, w2, "2026-11-05", "t")
	_ = c.UserAct(a, ActEdit, "user text")
	_ = c.UserAct(b, ActPin, "")
	_ = c.UserAct(n, ActWrong, "note")
	c.settleAll("2026-11-05", newRunT())
	evs, err := c.St.Events()
	if err != nil {
		t.Fatal(err)
	}
	got, err := ReplayEntries(evs)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, s.Entries) {
		for id, e := range s.Entries {
			if !reflect.DeepEqual(got[id], e) {
				x, _ := json.Marshal(got[id])
				y, _ := json.Marshal(e)
				t.Errorf("%s replayed:\n%s\nwant:\n%s", id, x, y)
			}
		}
	}
	if s.Entries[w].ValidTo != "2026-11-05" || s.Entries[w].ValidFrom != "2026-11-01" || s.Entries[w].Live() {
		t.Errorf("relation not invalidated with its times: %+v", s.Entries[w])
	}
}

// The abstract gate: all three conditions or nothing; it does not relax with little data.
func TestAbstractGate(t *testing.T) {
	c := lockedCurator(t)
	s := c.St.S
	var members []string
	types := []string{"type-a", "type-b", "type-a"}
	for i, d := range []string{"2026-11-01", "2026-11-02", "2026-11-03"} {
		k := c.create(&entry.Entry{Facet: entry.Judgement, Grain: entry.Class, Type: types[i], Text: "class-g" + d}, "t")
		id := c.Observe(act(entry.Judgement, "g-"+d, "chats/g"+d, d, "quote"), "t")
		_ = c.File(id, k.ID, "t")
		members = append(members, k.ID)
	}
	sits := map[string][]string{"situation-a": {members[0], members[2]}, "situation-b": {members[1]}}
	good := func() *entry.Entry {
		return &entry.Entry{Facet: entry.Judgement, Grain: entry.Abstract, Text: "user-a does z", Default: "a capable stranger does y",
			Members: slices.Clone(members), Situations: []string{"situation-a", "situation-b"}}
	}
	if g := AbstractGate(s, good(), sits, false); g != "" {
		t.Fatalf("all three hold, blocked: %s", g)
	}
	noDefault := good()
	noDefault.Default = ""
	if g := AbstractGate(s, noDefault, sits, false); g != gateNoDefault {
		t.Errorf("no default: %q", g)
	}
	if g := AbstractGate(s, good(), sits, true); g != gateGeneric {
		t.Errorf("holds for anyone: %q", g)
	}
	two := good()
	two.Members = members[:2]
	if g := AbstractGate(s, two, sits, false); g != gateMembers {
		t.Errorf("two members: %q", g)
	}
	oneSit := good()
	oneSit.Situations = []string{"situation-a"}
	if g := AbstractGate(s, oneSit, map[string][]string{"situation-a": members}, false); g != gateSituations {
		t.Errorf("one situation: %q", g)
	}
	sameType := good()
	for _, id := range members {
		s.Entries[id].Type = "type-a"
	}
	if g := AbstractGate(s, sameType, sits, false); g != gateSituations {
		t.Errorf("one kind among the members: %q", g)
	}
	s.Entries[members[1]].Type = "type-b"
	for _, id := range members { // all members on one active day
		for _, mid := range s.Entries[id].Members {
			s.Entries[mid].Evidence[0].Day = "2026-11-01"
		}
	}
	if g := AbstractGate(s, good(), sits, false); g != gateDays {
		t.Errorf("one active day: %q", g)
	}
}

// Through the weekly lift: a proposal the fixed question says holds for anyone is not lifted, one that passes is
// kept with its members.
func TestLiftAbstracts(t *testing.T) {
	c := lockedCurator(t)
	var ids []string
	types := []string{"type-a", "type-b", "type-c"}
	for i, d := range []string{"2026-11-01", "2026-11-02", "2026-11-03"} {
		k := c.create(&entry.Entry{Facet: entry.Workflow, Grain: entry.Class, Type: types[i], Text: "class-l" + d}, "t")
		id := c.Observe(act(entry.Workflow, "l-"+d, "chats/l"+d, d, "quote"), "t")
		_ = c.File(id, k.ID, "t")
		ids = append(ids, k.ID)
	}
	m := &funcModel{answer: func(step string, in map[string]any) any {
		if step == "abstract" {
			sit := []any{map[string]any{"name": "situation-a", "members": []any{"c1", "c2"}}, map[string]any{"name": "situation-b", "members": []any{"c3"}}}
			return map[string]any{"abstracts": []any{
				map[string]any{"text": "generic-text", "default": "stranger-default", "situations": sit, "reason": "r"},
				map[string]any{"text": "specific-text", "default": "stranger-default", "situations": sit, "reason": "r"},
			}}
		}
		var as []any
		for _, it := range in["items"].([]any) {
			x := it.(map[string]any)
			as = append(as, map[string]any{"id": x["id"], "holds_for_anyone": x["text"] == "generic-text", "reason": "r"})
		}
		return map[string]any{"answers": as}
	}}
	run := newRunT()
	if err := c.liftAbstracts(context.Background(), m, run); err != nil {
		t.Fatal(err)
	}
	if run.Counts["abstract_blocked:"+gateGeneric] != 1 || run.Counts["abstract_new"] != 1 {
		t.Fatalf("counts %v", run.Counts)
	}
	a := c.St.S.Entries[EntryID(entry.Workflow, entry.Abstract, "specific-text", "")]
	if a == nil || len(a.Members) != 3 || a.Default != "stranger-default" || len(a.Situations) != 2 {
		t.Fatalf("abstract: %+v", a)
	}
}

// Bots and bare courtesy are not relations; a relation with content is.
func TestRelationProblems(t *testing.T) {
	rel := func(text, s, p, o, quote, who, role string) *entry.Entry {
		return &entry.Entry{Facet: entry.World, Grain: entry.Class, Text: text, Subject: s, Predicate: p, Target: o,
			Evidence: []entry.Evidence{{Ref: "chats/r", Day: "2026-11-01", Quote: quote, Who: who, Role: role, Speaker: strings.SplitN(text, " ", 2)[0]}}}
	}
	cases := []struct {
		e    *entry.Entry
		want string
	}{
		{rel("发布通知机器人 owns project-x", "person:bot1", "owns", "project:x", "project-x 已发布", "person:bot1", "other"), "bot"},
		{rel("user-b owns project-x", "person:b", "owns", "project:x", "project-x 的发布", "person:b", "bot"), "bot"},
		{rel("user-b mentors user-a", "person:b", "mentors", "person:a", "好的师父", "person:a", "other"), "courtesy"},
		{rel("user-b mentors user-a", "person:b", "mentors", "person:a", "thanks boss!", "person:a", "other"), "courtesy"},
		{rel("user-b owns tool-x", "person:b", "owns", "tool-x", "我来负责 tool-x", "person:b", "other"), ""},
		{rel("user-b mentors user-a", "person:b", "mentors", "person:a", "师父，这片果树的修枝图谱我按你说的改成三层分枝了", "person:a", "other"), ""},
	}
	for _, x := range cases {
		if got := RelationProblem(x.e); got != x.want {
			t.Errorf("%s / %q: %q, want %q", x.e.Text, x.e.Evidence[0].Quote, got, x.want)
		}
	}
	c := lockedCurator(t)
	id := c.Observe(cases[2].e, "t")
	c.cleanRelations(newRunT())
	if e := c.St.S.Entries[id]; e.Live() || !slices.Contains(e.Flags, flagRelationOff+"courtesy") {
		t.Errorf("courtesy relation kept: %+v", e)
	}
}

// The migration moves judgements, patterns, traits and rules into entries once; a second run changes nothing.
func TestMigrateIdempotent(t *testing.T) {
	c := lockedCurator(t)
	s := c.St.S
	ev := []store.Evidence{{Chat: "chats/persona-a", Day: "2026-11-01", N: 1, Speaker: "我", Role: "user", Quote: "quote-m"}}
	s.Judgements["j-1"] = &store.Judgement{ID: "j-1", Claim: "judgement-1", Trigger: "fork-1", Choice: "choice-1", Dimension: "决策", Evidence: ev, Chat: "chats/persona-a", Day: "2026-11-01", Pattern: "p-1"}
	s.Judgements["j-2"] = &store.Judgement{ID: "j-2", Claim: "judgement-2", Dimension: "沟通", Evidence: ev, Chat: "chats/persona-a", Day: "2026-11-02"}
	s.Patterns["p-1"] = &store.Pattern{ID: "p-1", Name: "pattern-1", Dimension: "决策", Definition: "pattern-1 definition", Members: []string{"j-1"}, Status: "habitual", Pinned: true}
	s.Traits["t-1"] = &store.Trait{ID: "t-1", Name: "trait-1", Definition: "trait-1 definition", Patterns: []string{"p-1"}, Status: "stable"}
	s.Rules["r-1"] = &store.Rule{ID: "r-1", Text: "rule-1 text", Scope: "global", Status: "active", Evidence: ev, Edited: true, FirstSeen: "2026-11-01", LastSeen: "2026-11-01"}
	s.Rules["r-2"] = &store.Rule{ID: "r-2", Text: "rule-2 text", Scope: "global", Status: "candidate", Evidence: ev, Deleted: true}
	rep, err := c.Migrate()
	if err != nil {
		t.Fatal(err)
	}
	if rep.Entries != 6 || rep.New != 6 || rep.Backup == "" {
		t.Fatalf("first: %+v", rep)
	}
	before, _ := json.Marshal(s.Entries)
	rep2, err := c.Migrate()
	if err != nil {
		t.Fatal(err)
	}
	after, _ := json.Marshal(s.Entries)
	if rep2.New != 0 || rep2.Backup != "" || string(before) != string(after) {
		t.Fatalf("second run changed something: %+v", rep2)
	}
	ids := legacyIDs(s)
	p := s.Entries[ids["p-1"]]
	if p.Grain != entry.Class || !p.Pinned || p.Status != entry.Stable || s.Entries[ids["j-1"]].Parent != p.ID {
		t.Errorf("pattern: %+v", p)
	}
	if s.Entries[ids["j-2"]].Facet != entry.Workflow || s.Entries[ids["r-1"]].User == nil || !s.Entries[ids["r-2"]].Deleted ||
		!tombstoned(s, entry.Interaction, "rule-2 text", "") || !slices.Contains(s.Entries[ids["t-1"]].Flags, "legacy_trait") {
		t.Error("judgement facet, the user's edit, deletion or the trait mark lost")
	}
	if msg, err := c.ownLocked("p-1", "unpin"); err != nil || s.Entries[ids["p-1"]].Pinned {
		t.Errorf("own on a legacy id: %q %v", msg, err)
	}
}

// ownLocked calls Own from a test that holds the lock.
func (c *Curator) ownLocked(id, action string) (string, error) {
	c.St.Unlock()
	defer c.St.Lock()
	return c.Own(id, action, "")
}

// The open type tables: the starter pack follows the first-run answer, a proposed type joins at its second use, and
// the user may rename or merge.
func TestTypes(t *testing.T) {
	c := lockedCurator(t)
	s := c.St.S
	s.Onboarding = &entry.Onboarding{Use: entry.Work}
	c.seedTypes()
	if !slices.Contains(c.typeNames(entry.Judgement), "技术选型") || slices.Contains(c.typeNames(entry.Judgement), "花钱") {
		t.Fatalf("work pack: %v", c.typeNames(entry.Judgement))
	}
	c.noteType(entry.Workflow, "type-new")
	if slices.Contains(c.typeNames(entry.Workflow), "type-new") {
		t.Fatal("joined at first use")
	}
	c.noteType(entry.Workflow, "type-new")
	if !slices.Contains(c.typeNames(entry.Workflow), "type-new") {
		t.Fatal("not joined at second use")
	}
	k := c.create(&entry.Entry{Facet: entry.Workflow, Grain: entry.Class, Type: "type-new", Text: "class-t"}, "t")
	if err := c.RenameType(entry.Workflow, "type-new", "type-renamed"); err != nil || k.Type != "type-renamed" {
		t.Fatalf("rename: %v %s", err, k.Type)
	}
	if err := c.MergeTypes(entry.Workflow, "调研", "type-renamed"); err != nil || k.Type != "调研" || slices.Contains(c.typeNames(entry.Workflow), "type-renamed") {
		t.Fatalf("merge: %v %s %v", err, k.Type, c.typeNames(entry.Workflow))
	}
}

// The weekly merge: classes the model groups as one kind of situation are merged into one, members, counts and active
// days together, the kept class takes the group's situation; a class of another person, the user's own class, and an
// id it was not shown are not merged away; Unmerge undoes it.
func TestMergeClasses(t *testing.T) {
	c := lockedCurator(t)
	s := c.St.S
	var ks []*entry.Entry
	for i, d := range []string{"2026-11-01", "2026-11-02", "2026-11-03"} {
		k := c.create(&entry.Entry{Facet: entry.Judgement, Grain: entry.Class, Type: "type-x", Situation: "event-" + d, Text: "class-m" + d}, "t")
		id := c.Observe(act(entry.Judgement, "m-"+d, "chats/m"+d, d, "q"), "t")
		_ = c.File(id, k.ID, "t")
		ks = append(ks, k)
		_ = i
	}
	other := c.create(&entry.Entry{Facet: entry.Judgement, Grain: entry.Class, Type: "type-y", Text: "class-other"}, "t")
	_ = c.UserAct(ks[2].ID, ActEdit, "the user's own words")
	m := &funcModel{answer: func(step string, in map[string]any) any {
		ids := map[string]string{}
		for _, x := range in["classes"].([]any) {
			cl := x.(map[string]any)
			ids[cl["text"].(string)] = cl["id"].(string)
		}
		return map[string]any{"kinds": []any{map[string]any{"classes": []any{ids["class-m2026-11-01"], ids["class-m2026-11-02"],
			ids["the user's own words"], "c99"}, "situation": "situation-type-x", "text": "kind-text", "reason": "same"},
			map[string]any{"classes": []any{ids["class-other"]}, "situation": "situation-type-y", "text": "t", "reason": "alone"}}}
	}}
	run := newRunT()
	if err := c.mergeClasses(context.Background(), m, run); err != nil {
		t.Fatal(err)
	}
	// the user's class is kept, the other two merged into it
	keep := ks[2]
	if run.Counts["classes_merged"] != 2 || ks[0].MergedInto != keep.ID || ks[1].MergedInto != keep.ID || keep.MergedInto != "" {
		t.Fatalf("merged: %v %q %q", run.Counts, ks[0].MergedInto, ks[1].MergedInto)
	}
	if keep.Count != 3 || len(keep.ActiveDays) != 3 || len(keep.Members) != 3 || keep.Situation != "event-2026-11-03" || keep.User == nil {
		t.Fatalf("kept: count %d days %v members %v situation %q", keep.Count, keep.ActiveDays, keep.Members, keep.Situation)
	}
	if !other.Live() || other.MergedInto != "" || other.Situation != "situation-type-y" || other.Text != "class-other" {
		t.Errorf("a class alone in its kind: %+v", other)
	}
	if err := c.Unmerge(ks[0].ID, "t"); err != nil || ks[0].MergedInto != "" || len(keep.Members) != 2 || s.Entries[ks[0].Members[0]].Parent != ks[0].ID {
		t.Fatalf("unmerge: %v %+v", err, keep.Members)
	}
}

// An entry marked wrong is a counter-example: new evidence of the same meaning does not add up on it
// and does not bring it back; it starts an entry of its own, marked "once wrong", and the next one joins that entry.
func TestWrongIsACounterExample(t *testing.T) {
	c := lockedCurator(t)
	k := c.create(&entry.Entry{Facet: entry.Interaction, Grain: entry.Class, Text: "class-w: report every step"}, "t")
	if _, err := c.MarkWrongBy(k.ID, "assistant", "not the user's rule"); err != nil {
		t.Fatal(err)
	}
	a1 := c.Observe(act(entry.Interaction, "action-w1", "chats/w1", "2026-11-05", "quote-w1"), "t")
	a2 := c.Observe(act(entry.Interaction, "action-w2", "chats/w2", "2026-11-06", "quote-w2"), "t")
	m := &funcModel{answer: func(step string, in map[string]any) any {
		its, _ := items(in)
		var ds []any
		for _, it := range its {
			ds = append(ds, map[string]any{"item": it["id"], "action": "file", "entry": it["candidates"].([]any)[0], "reason": "same"})
		}
		return map[string]any{"decisions": ds}
	}}
	if err := c.Consolidate(context.Background(), m, "2026-11-06", newRunT()); err != nil {
		t.Fatal(err)
	}
	s := c.St.S
	if len(k.Members) != 0 || k.Live() {
		t.Fatalf("the wrong entry took evidence or came back: members %v live %v", k.Members, k.Live())
	}
	p1, p2 := s.Entries[s.Entries[a1].Parent], s.Entries[s.Entries[a2].Parent]
	if p1 == nil || p1 != p2 || !slices.Contains(p1.Flags, flagOnceWrong+k.ID) {
		t.Fatalf("not one entry beside the wrong one: %+v %+v", p1, p2)
	}
}

// gateModel holds every call until want calls are out at once (or a second passes), then answers each item "new".
type gateModel struct {
	mu        sync.Mutex
	out, most int
	want      int
	all       chan struct{}
}

func (m *gateModel) Complete(ctx context.Context, r model.Request) (model.Response, error) {
	m.mu.Lock()
	m.out++
	m.most = max(m.most, m.out)
	if m.out == m.want {
		close(m.all)
	}
	m.mu.Unlock()
	select {
	case <-m.all:
	case <-time.After(time.Second):
	}
	m.mu.Lock()
	m.out--
	m.mu.Unlock()
	var in map[string]any
	_ = json.Unmarshal([]byte(r.User), &in)
	its, _ := items(in)
	var ds []map[string]any
	for i, it := range its {
		ds = append(ds, map[string]any{"item": it["id"], "action": "new", "reason": "kind",
			"new": map[string]any{"key": fmt.Sprint(i), "type": "t", "text": fmt.Sprint(in["facet"], " class ", i)}})
	}
	b, _ := json.Marshal(map[string]any{"decisions": ds})
	return model.Response{Text: string(b)}, nil
}

// With Workers > 1 the facets are judged at once (0.2.0-beta.41): three facets' calls are out together, and every
// action is still filed exactly once.
func TestConsolidateFacetsAtOnce(t *testing.T) {
	c := lockedCurator(t)
	c.Workers = 4
	ids := []string{
		c.Observe(act(entry.Interaction, "action-a", "chats/c1", "2026-11-03", "quote-a"), "t"),
		c.Observe(act(entry.Workflow, "action-b", "chats/c2", "2026-11-03", "quote-b"), "t"),
		c.Observe(act(entry.Judgement, "action-c", "chats/c3", "2026-11-03", "quote-c"), "t"),
	}
	m := &gateModel{want: 3, all: make(chan struct{})}
	run := newRunT()
	if err := c.Consolidate(context.Background(), m, "2026-11-03", run); err != nil {
		t.Fatal(err)
	}
	if m.most != 3 || run.Counts["consolidate_calls"] != 3 {
		t.Fatalf("calls at once %d, calls %v", m.most, run.Counts)
	}
	for _, id := range ids {
		if c.St.S.Entries[id].Parent == "" {
			t.Errorf("%s not filed", id)
		}
	}
}

func TestConsolidateRecallPrecomputedScoreDeterminismAndAlloc(t *testing.T) {
	st := &store.State{
		Entries: map[string]*entry.Entry{},
		Types:   map[entry.Facet][]entry.TypeDef{},
	}
	// Seed 400 synthetic classes (> recallAll) including score ties, same-object matches, and SelfReport ties.
	for i := 0; i < 400; i++ {
		id := fmt.Sprintf("cls-%04d", i)
		origin := entry.Behavior
		if i%17 == 0 {
			origin = entry.SelfReport
		}
		obj := fmt.Sprintf("service-%d", i%20)
		typ := fmt.Sprintf("type-%d", i%8)
		st.Entries[id] = &entry.Entry{
			ID:        id,
			Facet:     entry.Workflow,
			Grain:     entry.Class,
			Type:      typ,
			Origin:    origin,
			Status:    entry.Stable,
			Object:    obj,
			Text:      fmt.Sprintf("run rollout check batch %d with verification gate", i%15),
			Situation: fmt.Sprintf("before releasing service %d", i%10),
			Choice:    "validate dry-run first",
			Count:     (i % 7) + 1,
		}
	}
	action := &entry.Entry{
		ID:        "act-target",
		Facet:     entry.Workflow,
		Grain:     entry.Action,
		Type:      "type-2",
		Object:    "service-4",
		Text:      "run rollout check batch 4 with verification gate",
		Situation: "before releasing service 4",
		Choice:    "validate dry-run first",
	}

	// Reference implementation matching original inline comparator semantics.
	refRecall := func(s *store.State, a *entry.Entry, top int) []*entry.Entry {
		pool := candidatePool(s, a)
		if len(pool) > recallAll {
			score := func(e *entry.Entry) float64 {
				v := 3 * norm.Jaccard(a.Text+a.Situation+a.Choice, e.Text+e.Situation+e.Choice)
				if a.Object != "" && norm.Q(a.Object) == norm.Q(e.Object) {
					v += 2
				}
				if e.Origin == entry.SelfReport {
					v += 1
				}
				return v + 0.5*math.Log1p(float64(e.Count))
			}
			sort.SliceStable(pool, func(i, j int) bool {
				si, sj := score(pool[i]), score(pool[j])
				if si != sj {
					return si > sj
				}
				return pool[i].ID < pool[j].ID
			})
			types := map[string]bool{}
			if t := norm.Q(resolveType(s, a.Facet, a.Type)); t != "" {
				types[t] = true
			}
			if t := norm.Q(pool[0].Type); t != "" {
				types[t] = true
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

	want := refRecall(st, action, recallTop)
	got1 := recall(st, action, recallTop)
	got2 := recall(st, action, recallTop)
	if len(got1) != len(want) || len(got2) != len(want) {
		t.Fatalf("recall len mismatch: got1=%d got2=%d want=%d", len(got1), len(got2), len(want))
	}
	for i := range want {
		if got1[i].ID != want[i].ID || got2[i].ID != want[i].ID {
			t.Fatalf("recall[%d] mismatch: got1=%s got2=%s want=%s", i, got1[i].ID, got2[i].ID, want[i].ID)
		}
	}

	// Allocation regression guard: precomputed score table must allocate far less than comparator re-scoring.
	runtime.GC()
	var b1, a1 runtime.MemStats
	runtime.ReadMemStats(&b1)
	_ = recall(st, action, recallTop)
	runtime.ReadMemStats(&a1)
	gotAllocs := a1.Mallocs - b1.Mallocs

	runtime.GC()
	var b2, a2 runtime.MemStats
	runtime.ReadMemStats(&b2)
	_ = refRecall(st, action, recallTop)
	runtime.ReadMemStats(&a2)
	refAllocs := a2.Mallocs - b2.Mallocs

	t.Logf("consolidate recall (pool=400): optimized mallocs=%d vs comparator-rescore mallocs=%d", gotAllocs, refAllocs)
	if gotAllocs*4 > refAllocs {
		t.Fatalf("expected precomputed recall mallocs (%d) to be < 25%% of comparator-rescore (%d)", gotAllocs, refAllocs)
	}
}

func TestClassifyClaimsShadowDiffClosedSet(t *testing.T) {
	tests := []struct {
		name   string
		mode   string
		oldDec Decision
		newDec Decision
		want   string
	}{
		{
			name:   "claims expired",
			mode:   ApplicabilityMergeOff,
			oldDec: Decision{Status: entry.Stable},
			newDec: Decision{Status: entry.Retired, Why: "all claim groups expired"},
			want:   "claims_expired",
		},
		{
			name:   "claims not yet started",
			mode:   ApplicabilityMergeOff,
			oldDec: Decision{Status: entry.Stable},
			newDec: Decision{Status: entry.Candidate, Why: "claim group start not yet reached"},
			want:   "claims_not_yet_started",
		},
		{
			name:   "legacy valid time superseded by claims",
			mode:   ApplicabilityMergeOn,
			oldDec: Decision{Status: entry.Retired, Why: "expired"},
			newDec: Decision{Status: entry.Stable},
			want:   "legacy_vt_superseded_by_claims",
		},
		{
			name:   "unexpected difference",
			mode:   ApplicabilityMergeOff,
			oldDec: Decision{Status: entry.Stable},
			newDec: Decision{Status: entry.Retired, Why: "unexpected"},
			want:   "unexplained",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyClaimsShadowDiff(tc.mode, tc.oldDec, tc.newDec); got != tc.want {
				t.Fatalf("classifyClaimsShadowDiff() = %q, want %q", got, tc.want)
			}
		})
	}
}

func captureClaimsShadowDiffLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(previous) })
	return &buf
}

func TestRecordClaimsShadowDiffOmitsTextAndWhy(t *testing.T) {
	const (
		id     = "synth-shadow-zero-body"
		oldWhy = "SYNTHETIC-OLD-FREE-WHY"
		newWhy = "SYNTHETIC-NEW-FREE-WHY"
	)
	logs := captureClaimsShadowDiffLog(t)
	run := &store.Run{Counts: map[string]int{}}
	oldDec := Decision{Status: entry.Stable, Why: oldWhy}
	newDec := Decision{Status: entry.Retired, Why: newWhy}
	recordClaimsShadowDiff(run, id, ApplicabilityMergeOn, oldDec, newDec)

	want := fmt.Sprintf("claims_read_settle_diff id=%s old=%s new=%s cat=unexplained",
		id, entry.Stable, entry.Retired)
	if len(run.Notes) != 1 || run.Notes[0] != want {
		t.Fatalf("run.Notes = %#v, want exactly %q", run.Notes, want)
	}
	if !strings.Contains(logs.String(), want) {
		t.Fatalf("standard log does not contain %q: %q", want, logs.String())
	}
	joinedNotes := strings.Join(run.Notes, "\n")
	for _, leaked := range []string{oldWhy, newWhy} {
		if strings.Contains(joinedNotes, leaked) || strings.Contains(logs.String(), leaked) {
			t.Fatalf("difference output leaked Decision.Why %q: notes=%q log=%q", leaked, joinedNotes, logs.String())
		}
	}

	// A nil run must not panic; the text-free log line is still safe to emit.
	recordClaimsShadowDiff(nil, id, ApplicabilityMergeOn, oldDec, newDec)
	if len(run.Notes) != 1 {
		t.Fatalf("nil-run recording mutated the existing run: %#v", run.Notes)
	}
}

func newClaimsShadowDiffExpiringEntry(t *testing.T, id, text string) *entry.Entry {
	t.Helper()
	ev := []entry.Evidence{{
		Source: "S1", Ref: "chats/synth-shadow-1", Day: "2026-12-01",
		Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
	}}
	specs := []struct {
		key  entry.ClaimKey
		unit string
		day  string
		rows []entry.ClaimCoord
	}{{
		key:  entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-10"}},
		unit: "chats/synth-shadow-1", day: "2026-12-01",
		rows: []entry.ClaimCoord{{S: "S1", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
	}}
	e := synthClaimsEntry(t, id, text, ev, specs)
	e.Origin = entry.SelfReport
	e.Status = entry.Stable
	e.Vt = nil
	return e
}

func assertClaimsShadowDiffRecorded(t *testing.T, run *store.Run, logs, id, text string, oldDec, newDec Decision, category string) {
	t.Helper()
	if got := run.Counts["claims_read_settle_diff"]; got != 1 {
		t.Fatalf("claims_read_settle_diff count = %d, want 1 (counts=%+v)", got, run.Counts)
	}
	want := fmt.Sprintf("claims_read_settle_diff id=%s old=%s new=%s cat=%s",
		id, oldDec.Status, newDec.Status, category)
	if !slices.Contains(run.Notes, want) {
		t.Fatalf("run.Notes missing %q: %#v", want, run.Notes)
	}
	if !strings.Contains(logs, want) {
		t.Fatalf("standard log missing %q: %q", want, logs)
	}
	joinedNotes := strings.Join(run.Notes, "\n")
	for _, leaked := range []string{text, oldDec.Why, newDec.Why} {
		if leaked == "" {
			continue
		}
		if strings.Contains(joinedNotes, leaked) {
			t.Fatalf("run.Notes leaked entry text or Decision.Why %q: %#v", leaked, run.Notes)
		}
		if strings.Contains(logs, leaked) {
			t.Fatalf("standard log leaked entry text or Decision.Why %q: %q", leaked, logs)
		}
	}
}

func TestSettleSubsetRecordsClaimsShadowDiffWithoutPayload(t *testing.T) {
	t.Setenv(ClaimsReadEnv, "")
	t.Setenv(ApplicabilityMergeEnv, "")
	const (
		today = "2026-12-15"
		id    = "synth-shadow-consolidate"
		text  = "SYNTHETIC-CLAIMS-SHADOW-TEXT-CONSOLIDATE"
	)
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	e := newClaimsShadowDiffExpiringEntry(t, id, text)
	st.S.Entries[id] = e
	st.S.ActiveDays = []string{"2026-12-01", today}

	cfg := Defaults()
	cfg.ClaimsRead = ClaimsReadShadow
	cfg.ApplicabilityMerge = ApplicabilityMergeOff
	c := &Curator{St: st, Cfg: cfg}
	oldDec, _ := SettleWithMode(st.S, e, tally(st.S, e), today, ApplicabilityMergeOff)
	if oldDec.Status != entry.Stable {
		t.Fatalf("legacy fixture status = %q, want stable", oldDec.Status)
	}
	newDec := Decision{Status: entry.Retired, Why: "all claim groups expired"}
	run := &store.Run{ID: "run-shadow-consolidate", Counts: map[string]int{}}
	logs := captureClaimsShadowDiffLog(t)

	c.settleSubset(today, run, map[string]bool{id: true})

	assertClaimsShadowDiffRecorded(t, run, logs.String(), id, text, oldDec, newDec, "claims_expired")
}
