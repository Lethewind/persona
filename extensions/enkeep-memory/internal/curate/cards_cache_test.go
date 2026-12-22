package curate

import (
	"context"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/people"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stub"
)

func TestCardsCacheUsesNonemptyGroups(t *testing.T) {
	for _, tc := range []struct {
		name         string
		activePeople int
		wantCache    bool
		wantCalls    int
	}{
		{name: "multiple focus people but one has actions", activePeople: 1, wantCache: false, wantCalls: 1},
		{name: "two focus people with actions", activePeople: 2, wantCache: true, wantCalls: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := cardCurator(t)
			c.St.S.Contacts[pB] = &entry.Contact{Person: pB, Name: "person-c", Manual: people.Added, Ties: map[string]int{people.TieDM: 3}, Score: 9, First: "2026-11-01", Last: "2026-11-05"}
			c.St.S.Contacts[pA].Manual = people.Added
			cardAct(c, pA, entry.PartFact, "responsibility", "fact-a", "chats/g-a", "2026-11-02", pA, false)
			if tc.activePeople == 2 {
				cardAct(c, pB, entry.PartFact, "responsibility", "fact-b", "chats/g-b", "2026-11-02", pB, false)
			}
			m := cardsAnswer(func(map[string]any) any {
				return map[string]any{"lines": []any{}, "skip": []any{}, "advice": ""}
			})
			c.RunCards(context.Background(), m, "2026-11-08", newRunT())
			if len(m.reqs) != tc.wantCalls {
				t.Fatalf("cards calls = %d, want %d", len(m.reqs), tc.wantCalls)
			}
			for _, r := range m.reqs {
				if r.CacheSystem != tc.wantCache {
					t.Fatalf("CacheSystem = %v, want %v for %d nonempty groups", r.CacheSystem, tc.wantCache, tc.activePeople)
				}
			}
		})
	}
}

func TestCardsUnlockedCacheUsesNonemptyGroups(t *testing.T) {
	for _, activePeople := range []int{1, 2} {
		t.Run(map[int]string{1: "one_active", 2: "two_active"}[activePeople], func(t *testing.T) {
			c, _ := newCurator(t, &stub.Model{}, "review")
			c.Cards = PeopleCards{}
			c.St.Lock()
			c.St.S.Contacts[pA] = &entry.Contact{Person: pA, Name: "person-b", Manual: people.Added, Ties: map[string]int{people.TieDM: 3}, Score: 9, First: "2026-11-01", Last: "2026-11-05"}
			c.St.S.Contacts[pB] = &entry.Contact{Person: pB, Name: "person-c", Manual: people.Added, Ties: map[string]int{people.TieDM: 3}, Score: 9, First: "2026-11-01", Last: "2026-11-05"}
			cardAct(c, pA, entry.PartFact, "responsibility", "fact-a", "chats/g-a", "2026-11-02", pA, false)
			if activePeople == 2 {
				cardAct(c, pB, entry.PartFact, "responsibility", "fact-b", "chats/g-b", "2026-11-02", pB, false)
			}
			c.St.Unlock()

			m := cardsAnswer(func(map[string]any) any {
				return map[string]any{"lines": []any{}, "skip": []any{}, "advice": ""}
			})
			if err := c.runCardsUnlocked(context.Background(), m, "2026-11-08", newRunT(), nil); err != nil {
				t.Fatal(err)
			}
			wantCache := activePeople == 2
			if len(m.reqs) != activePeople {
				t.Fatalf("cards calls = %d, want %d", len(m.reqs), activePeople)
			}
			for _, r := range m.reqs {
				if r.CacheSystem != wantCache {
					t.Fatalf("CacheSystem = %v, want %v", r.CacheSystem, wantCache)
				}
			}
		})
	}
}
