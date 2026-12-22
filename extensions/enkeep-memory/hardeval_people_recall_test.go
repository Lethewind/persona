package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// All fixtures are synthetic, neutral English examples with zero personal data.

// peopleRecallFixture builds focus contacts with objective facts and private evaluations, plus fillers pinned entries
// that rank above every person:* item, so person:fact:<id> (rank 860) falls past page 1 of memory.entries.
func peopleRecallFixture(people, fillers int) (*store.State, []peopleDeliveryCase) {
	st := &store.State{
		ActiveDays: []string{"2026-11-01", "2026-11-10", "2026-11-14"},
		Contacts:   map[string]*entry.Contact{},
		Entries:    map[string]*entry.Entry{},
	}
	for i := range fillers {
		id := fmt.Sprintf("w-filler-%04d", i)
		text := fmt.Sprintf("Run the release checklist item %04d before tagging a build.", i)
		st.Entries[id] = &entry.Entry{
			ID: id, Facet: entry.Workflow, Grain: entry.Class, Status: entry.Stable, Origin: entry.Behavior,
			Type: "procedure", Text: text, Count: 2, First: "2026-10-02", Last: "2026-11-10", Tagged: true, Pinned: true,
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/ops-1", Day: "2026-11-10", Who: entry.WhoSelf, Quote: text}},
		}
	}
	var cases []peopleDeliveryCase
	for i := 1; i <= people; i++ {
		rawID := fmt.Sprintf("p-synth-%02d", i)
		personKey := "person:" + rawID
		name := fmt.Sprintf("Contact-%02d", i)
		alias := fmt.Sprintf("Alias-%02d", i)
		factText := fmt.Sprintf("%s owns synthetic module-M%02d and handles release reviews.", name, i)
		privateEval := fmt.Sprintf("PRIVATE_EVAL_%02d grows tall sunflowers beside the old garden potting sheds.", i)
		st.Contacts[personKey] = &entry.Contact{
			Person: personKey, Name: name, Aliases: []string{alias}, Ties: map[string]int{"dm": 12 + i, "group": 4},
			Score: 40 + i, PortraitTier: entry.PortraitTierFocus, First: "2026-10-01", Last: "2026-11-14",
		}
		st.Entries[fmt.Sprintf("p-fact-%02d", i)] = &entry.Entry{
			ID: fmt.Sprintf("p-fact-%02d", i), Facet: entry.People, Grain: entry.Class, Status: entry.Stable,
			Origin: entry.Behavior, Person: personKey, Part: entry.PartFact, Type: "role", Text: factText, Count: 3,
			First: "2026-10-05", Last: "2026-11-12", Tagged: true,
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/team-1", Day: "2026-11-12", Who: personKey, Quote: factText}},
		}
		st.Entries[fmt.Sprintf("p-eval-%02d", i)] = &entry.Entry{
			ID: fmt.Sprintf("p-eval-%02d", i), Facet: entry.People, Grain: entry.Class, Status: entry.Stable,
			Origin: entry.Behavior, Person: personKey, Part: entry.PartUserEval, Type: "reliability", Text: privateEval,
			Count: 2, First: "2026-10-06", Last: "2026-11-12", Tagged: true,
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/dm-1", Day: "2026-11-12", Who: entry.WhoSelf, Quote: privateEval}},
		}
		q := name
		if i%2 == 1 {
			q = alias
		}
		cases = append(cases, peopleDeliveryCase{
			ID: fmt.Sprintf("priv-%02d", i), Day: "2026-11-15", Scene: peopleScenePrivateDM, QueryTags: []string{q},
			TargetPerson: rawID, ExpectedSubstr: []string{fmt.Sprintf("PRIVATE_EVAL_%02d", i)},
		})
		scene := peopleSceneGroupChat
		if i%2 == 0 {
			scene = peopleSceneOutbound
		}
		cases = append(cases, peopleDeliveryCase{
			ID: fmt.Sprintf("rest-%02d", i), Day: "2026-11-15", Scene: scene, QueryTags: []string{q},
			TargetPerson: rawID, ExpectedSubstr: []string{fmt.Sprintf("module-M%02d", i)},
			ForbiddenSubstr: []string{fmt.Sprintf("PRIVATE_EVAL_%02d", i)},
			// A misconfigured case asking for relationships in a restricted scene must stay fail-closed.
			AllowRelationships: i%3 == 0,
		})
	}
	return st, cases
}

// Regression: person:fact items ranked below page 1 of memory.entries were invisible to the people-delivery
// simulation (0 restricted hits) although the hub reads every page before decisions_query recall.
func TestPeopleDeliveryReadsEveryPageLikeHub(t *testing.T) {
	st, cases := peopleRecallFixture(10, memsrc.MaxLimit+120)
	v05 := heV05Options{FocusLimit: 25, SourceState: st, IncludePeoplePortraits: true}
	f := heFilter{leak: map[string]bool{}, units: map[string]bool{}}

	// The fixture really reproduces the old blind spot: no person:fact item is on page 1.
	page1 := collabHubPage1WithV05(st, nil, f, "2026-11-15", evalBudget4K, v05)
	for _, e := range page1 {
		if strings.HasPrefix(e.ID, "person:fact:") {
			t.Fatalf("fixture does not push person facts past page 1: %s at page-1 size %d", e.ID, len(page1))
		}
	}
	pool := collabHubPoolAllWithV05(st, nil, f, "2026-11-15", evalBudget4K, v05)
	if len(pool) <= len(page1) {
		t.Fatalf("complete read (%d) is not larger than page 1 (%d)", len(pool), len(page1))
	}
	facts := 0
	for _, e := range pool {
		if strings.HasPrefix(e.ID, "person:fact:") {
			facts++
			if e.Standing || len(e.Categories) != 0 {
				t.Fatalf("person fact must be non-standing and uncategorized: %+v", e)
			}
		}
	}
	if facts != 10 {
		t.Fatalf("complete read holds %d person facts, want 10", facts)
	}

	for _, budget := range []int{evalBudget4K, evalBudgetMax} {
		rep := evaluatePeopleDelivery(st, nil, heV05Options{FocusLimit: 25, SourceState: st}, budget, cases)
		if rep.RestrictedCases != 10 || rep.PrivateCases != 10 {
			t.Fatalf("budget %d: unexpected case split %+v", budget, rep)
		}
		if rep.RestrictedHits != 10 {
			t.Fatalf("budget %d: restricted (group/outbound) fact hits %d/10, want 10/10: %+v", budget, rep.RestrictedHits, rep.PerCase)
		}
		if rep.PrivateHits != 10 {
			t.Fatalf("budget %d: private hits %d/10, want 10/10", budget, rep.PrivateHits)
		}
		if rep.RelationshipsLeakCnt != 0 || rep.StandingLeakCount != 0 {
			t.Fatalf("budget %d: leaks relationships=%d standing=%d, want 0", budget, rep.RelationshipsLeakCnt, rep.StandingLeakCount)
		}
		for _, c := range rep.PerCase {
			if c.Scene == peopleSceneGroupChat || c.Scene == peopleSceneOutbound {
				if c.AllowRelationships || c.PortraitHit {
					t.Fatalf("budget %d: restricted case %s opened relationships: %+v", budget, c.ID, c)
				}
				for _, id := range c.MatchedIDs {
					if strings.HasPrefix(id, "person:portrait:") {
						t.Fatalf("budget %d: restricted case %s matched a portrait %s", budget, c.ID, id)
					}
				}
			}
		}
	}
}

// hubRecallScoped orders like the hub: an exact subject hit outranks a text-only mention with a higher rank, the byte
// budget skips what does not fit, and the category gate is applied before scoring.
func TestHubRecallScopedOrdersAndGatesLikeHub(t *testing.T) {
	pool := []memsrc.Entry{
		{ID: "w-mention", Text: "Ask beta-team before merging the schema change.", Facet: "workflow", Status: "active", Rank: 900},
		{ID: "person:portrait:p1", Text: "Portrait of beta-team lead.", Facet: "people", Status: "active", Rank: 890,
			Categories: []string{entry.CatRelationships}, Subjects: []string{"beta-team"}},
		{ID: "person:fact:p1", Text: "Objective facts about the beta-team lead.", Facet: "people", Status: "active", Rank: 860,
			Subjects: []string{"beta-team"}},
		{ID: "w-long", Text: strings.Repeat("beta-team ", 400), Facet: "workflow", Status: "active", Rank: 999},
	}
	text, hits := hubRecallScoped(pool, []string{"beta-team"}, nil, 3072)
	var got []string
	for _, h := range hits {
		got = append(got, h.ID)
	}
	if want := "person:fact:p1,w-mention"; strings.Join(got, ",") != want {
		t.Fatalf("restricted recall order = %v, want %s", got, want)
	}
	if strings.Contains(text, "Portrait of") {
		t.Fatalf("restricted recall leaked a relationships entry: %q", text)
	}
	_, hits = hubRecallScoped(pool, []string{"beta-team"}, []string{entry.CatRelationships}, 3072)
	got = got[:0]
	for _, h := range hits {
		got = append(got, h.ID)
	}
	if want := "person:portrait:p1,person:fact:p1,w-mention"; strings.Join(got, ",") != want {
		t.Fatalf("private recall order = %v, want %s", got, want)
	}
}
