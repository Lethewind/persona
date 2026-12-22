package people

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// Synthetic fixtures only: never uses real names, chats, or internal data.

func TestCardIndexMatchesBuildCard(t *testing.T) {
	in := Input{
		Today: "2026-11-30",
		Switches: map[string]entry.SwitchSetting{
			entry.K14People:   {Value: "on"},
			entry.K15Inferred: {Value: "on"},
		},
		Contacts: map[string]*entry.Contact{
			"person:synth-1": {
				Person:       "person:synth-1",
				Name:         "Synth Alpha",
				Aliases:      []string{"AlphaAlias", "synth-1-nick"},
				PortraitTier: entry.PortraitTierFocus,
				Ties:         map[string]int{"dm": 8, "group": 4},
				First:        "2026-10-01",
				Last:         "2026-11-29",
				Score:        90,
			},
			"person:synth-1b": {
				Person: "person:synth-1b",
				Name:   "AlphaAlias",
				Ties:   map[string]int{"mail": 3},
				First:  "2026-10-10",
				Last:   "2026-11-28",
				Score:  20,
			},
			"person:synth-2": {
				Person:       "person:synth-2",
				Name:         "Synth Beta",
				PortraitTier: entry.PortraitTierStandard,
				Ties:         map[string]int{"group": 5},
				First:        "2026-11-01",
				Last:         "2026-11-25",
				Score:        30,
			},
			"person:synth-3": {
				Person: "person:synth-3",
				Name:   "Synth Gamma",
				Ties:   map[string]int{"group": 2},
				First:  "2026-11-02",
				Last:   "2026-11-20",
				Score:  10,
			},
		},
		Merges: []entry.PersonMerge{
			{ID: "pm-1", Name: "Synth Beta Canonical", Persons: []string{"person:synth-2", "person:synth-3"}},
		},
		Entries: map[string]*entry.Entry{
			"e-world": {
				ID: "e-world", Facet: entry.World, Text: "Unrelated project note", Status: entry.Stable, Count: 2, Last: "2026-11-29",
			},
			"e-p1-fact": {
				ID: "e-p1-fact", Facet: entry.People, Person: "person:synth-1", Part: entry.PartFact, Type: "role",
				Grain: entry.Class, Text: "Leads release coordination for project-alpha", Status: entry.Stable, Count: 4, Last: "2026-11-29",
				Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/g1", Day: "2026-11-29", Who: "person:synth-1", Quote: "I own the release train"}},
			},
			"e-p1-alias": {
				ID: "e-p1-alias", Facet: entry.People, Person: "synth-1-nick", Part: entry.PartInferred, Type: "decision_style", Inferred: true,
				Grain: entry.Class, Text: "Grafts apple saplings in spring with twine wraps", Status: entry.Stable, Count: 3, Last: "2026-11-28",
				Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/g2", Day: "2026-11-28", Who: "person:synth-2", Reported: true, ReportedBy: "Synth Beta", Quote: "Alpha always grafts with two twine wraps"}},
			},
			"e-p1-summary": {
				ID: "e-p1-summary", Facet: entry.People, Person: "person:synth-1", Part: PartPortraitSummary,
				Grain: entry.Class, Text: "Synth Alpha tends the orchard rows and grafts apple saplings each spring.", Status: entry.Stable, Count: 3, Last: "2026-11-29",
			},
			"e-p1-advice": {
				ID: "e-p1-advice", Facet: entry.People, Person: "person:synth-1", Part: PartAdvice, Inferred: true,
				Grain: entry.Class, Text: "Bring spare twine and a grafting knife to the orchard visit.", Status: entry.Stable, Count: 2, Last: "2026-11-29",
			},
			"e-p1-commit": {
				ID: "e-p1-commit", Facet: entry.World, Part: entry.PartCommitment,
				Text: "Share benchmark summary", Status: entry.Stable, Count: 1, Last: "2026-11-29",
				Commitment: &entry.Commitment{From: "person:synth-1b", To: entry.WhoSelf, What: "Share benchmark summary", Due: "2026-12-02"},
				Evidence:   []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/dm1", Day: "2026-11-29", Who: "person:synth-1b", Quote: "Will send by Tuesday"}},
			},
			"e-p2-commit": {
				ID: "e-p2-commit", Facet: entry.World, Part: entry.PartCommitment,
				Text: "Review architecture doc", Status: entry.Stable, Count: 1, Last: "2026-11-27",
				Commitment: &entry.Commitment{From: entry.WhoSelf, To: "person:synth-3", What: "Review architecture doc", Due: "2026-12-03"},
				Evidence:   []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/dm2", Day: "2026-11-27", Who: entry.WhoSelf, Quote: "I will review it"}},
			},
		},
	}

	idx := NewCardIndex(in)
	for _, who := range []string{"person:synth-1", "person:synth-1b", "person:synth-2", "person:synth-3"} {
		want := BuildCard(in, who)
		got := idx.BuildCard(who)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("CardIndex.BuildCard(%s) mismatch:\ngot:  %+v\nwant: %+v", who, got, want)
		}
		if dn := idx.DisplayName(who); dn != want.Name {
			t.Fatalf("DisplayName(%s) = %q, want %q", who, dn, want.Name)
		}
	}
}

func TestCardIndexScaleExportAndList(t *testing.T) {
	const (
		numContacts = 300
		numEntries  = 30000
	)
	contacts := make(map[string]*entry.Contact, numContacts)
	for i := 0; i < numContacts; i++ {
		who := fmt.Sprintf("person:synth-%04d", i)
		tier := entry.PortraitTierStandard
		if i < DefaultFocusLimit {
			tier = entry.PortraitTierFocus
		}
		ct := &entry.Contact{
			Person:       who,
			Name:         fmt.Sprintf("Synth User %04d", i),
			PortraitTier: tier,
			Ties:         map[string]int{"dm": max(1, 50-i/6), "group": 3},
			First:        "2026-09-01",
			Last:         "2026-11-29",
			Score:        1000 - i*2,
		}
		if i < 5 {
			ct.Aliases = []string{fmt.Sprintf("alias-u%d", i)}
		}
		contacts[who] = ct
	}

	entries := make(map[string]*entry.Entry, numEntries)
	for i := 0; i < numEntries; i++ {
		id := fmt.Sprintf("e-%06d", i)
		if i%5 == 0 {
			pIdx := (i / 5) % numContacts
			who := fmt.Sprintf("person:synth-%04d", pIdx)
			entries[id] = &entry.Entry{
				ID: id, Facet: entry.People, Person: who, Part: entry.PartFact, Type: "role",
				Grain: entry.Class, Text: fmt.Sprintf("Owns synthetic component %d", i%37),
				Status: entry.Stable, Count: 2, Last: "2026-11-29",
				Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/g", Day: "2026-11-29", Who: who, Quote: "quote"}},
			}
		} else {
			entries[id] = &entry.Entry{
				ID: id, Facet: entry.World, Text: fmt.Sprintf("Synthetic world entry %d", i),
				Status: entry.Stable, Count: 1, Last: "2026-11-29",
			}
		}
	}

	in := Input{
		Entries:  entries,
		Contacts: contacts,
		Today:    "2026-11-30",
		Switches: map[string]entry.SwitchSetting{
			entry.K14People:   {Value: "on"},
			entry.K15Inferred: {Value: "on"},
		},
	}

	t0 := time.Now()
	idx := NewCardIndex(in)
	indexDur := time.Since(t0)

	t1 := time.Now()
	exported := ExportPersonPortraitsWithIndex(idx, DefaultFocusLimit, "zh-Hans")
	exportDur := time.Since(t1)

	if len(exported) != DefaultFocusLimit {
		t.Fatalf("exported %d focus portraits, want %d", len(exported), DefaultFocusLimit)
	}
	t.Logf("CardIndex scale (30k entries x 300 contacts): index=%v, export_25=%v", indexDur, exportDur)
	if indexDur+exportDur > 5*time.Second {
		t.Fatalf("indexed build+export too slow: index=%v export=%v", indexDur, exportDur)
	}
}
