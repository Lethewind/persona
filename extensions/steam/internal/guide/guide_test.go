package guide

import (
	"encoding/json"
	"strings"
	"testing"
)

func sample() Guide {
	return Guide{
		AppID: 7, GameName: "Expedition", Revision: 1,
		Content: Content{
			Stages: []Stage{{"camp", "Camp"}, {"ridge", "Ridge"}, {"secret", "Secret route"}},
			Chapters: []Chapter{
				{ID: "start", Stage: "camp", Title: "Arrival", Body: "Light a fire", EntryIDs: []string{"heat", "secret_boss"}},
				{ID: "end", Stage: "secret", Title: "Secret finale", Body: "Secret ending"},
			},
			Entries: []Entry{
				{ID: "heat", Stage: "camp", Kind: Mechanic, Title: "Warmth", Aliases: []string{"Fire"}, RelatedIDs: []string{"kit", "axe", "secret_boss", "secret_build"}, SourceRefs: []string{"notes", "secret_source"}, Revision: 1},
				{ID: "axe", Stage: "ridge", Kind: Item, Title: "Axe", Summary: "Chop wood", Revision: 1},
				{ID: "secret_boss", Stage: "secret", Kind: Boss, Title: "Secret boss", Body: "Final form", Revision: 1},
			},
			Builds: []Build{
				{ID: "kit", Stage: "camp", Name: "Kit", Idea: "Travel light", EntryIDs: []string{"heat", "secret_boss"}},
				{ID: "secret_build", Stage: "secret", Name: "Secret kit", Idea: "Fly"},
			},
			Tables: []ReferenceTable{{ID: "gear", Title: "Gear", Stage: "camp", Columns: []string{"Name"}, Rows: []ReferenceRow{
				{ID: "first", Cells: []string{"Torch"}}, {ID: "second", EntryRef: "secret_boss", Cells: []string{"Secret drop"}},
			}}},
			Sources: []Source{{ID: "notes", Title: "Notes", URL: "https://example.org/1"}, {ID: "secret_source", Stage: "secret", Title: "Secret source", URL: "https://example.org/2"}},
			Drills:  []Drill{{ID: "fire", Stage: "camp", Title: "Fire", Prompt: "Fuel?", Choices: []string{"Wood", "Water"}}},
		},
		ReaderState:   ReaderState{CurrentStage: "camp", SpoilerPolicy: CurrentStageOnly, LastChapterID: "end", FavoriteIDs: []string{"secret_boss"}, Pinned: true},
		PersonalNotes: []PersonalNote{{ID: "diary", Body: "Private", EntryID: "heat"}},
		DrillStats:    map[string]DrillProgress{"fire": {Attempts: 2, Correct: 1}},
	}
}

func TestProjectFiltersBeforeSerialization(t *testing.T) {
	book := sample()
	if err := book.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		policy  SpoilerPolicy
		entries int
	}{{CurrentStageOnly, 1}, {AllowNextStage, 2}, {Unrestricted, 3}} {
		book.ReaderState.SpoilerPolicy = tc.policy
		view := book.Project()
		raw, err := json.Marshal(view)
		if err != nil || len(view.Entries) != tc.entries || strings.Contains(string(raw), "Private") {
			t.Fatalf("%s: %s, %v", tc.policy, raw, err)
		}
		if tc.policy != Unrestricted && (strings.Contains(strings.ToLower(string(raw)), "secret") || len(view.Tables[0].Rows) != 1 || view.LastChapterID != "") {
			t.Fatalf("leaked locked content: %s", raw)
		}
		if tc.policy == Unrestricted && (len(view.Tables[0].Rows) != 2 || view.LastChapterID != "end" || len(view.Entries[0].RelatedIDs) != 4) {
			t.Fatal("earlier projections damaged original data")
		}
	}
	book.ReaderState.CurrentStage = "ridge"
	book.ReaderState.SpoilerPolicy = CurrentStageOnly
	if len(book.Project().Entries) != 2 {
		t.Fatal("previous stage was lost")
	}
	book.ReaderState.CurrentStage = "missing"
	if len(book.Project().Entries) != 0 {
		t.Fatal("invalid progress unlocked content")
	}
}

func TestValidateRejectsInvalidContent(t *testing.T) {
	for name, change := range map[string]func(*Guide){
		"stage":      func(book *Guide) { book.Chapters[0].Stage = "unknown" },
		"policy":     func(book *Guide) { book.ReaderState.SpoilerPolicy = "all" },
		"entry":      func(book *Guide) { book.Entries[0].Kind = "unknown" },
		"duplicate":  func(book *Guide) { book.Builds[0].ID = "heat" },
		"relation":   func(book *Guide) { book.Entries[0].RelatedIDs = []string{"missing"} },
		"source":     func(book *Guide) { book.Sources[0].URL = "javascript:alert()" },
		"source ref": func(book *Guide) { book.Entries[0].SourceRefs = []string{"missing"} },
		"row id":     func(book *Guide) { book.Tables[0].Rows[1].ID = "first" },
		"row width":  func(book *Guide) { book.Tables[0].Rows[1].Cells = nil },
		"entry ref":  func(book *Guide) { book.Tables[0].Rows[1].EntryRef = "missing" },
		"note":       func(book *Guide) { book.PersonalNotes[0].ChapterID = "start" },
		"capacity":   func(book *Guide) { book.Entries[0].Body = strings.Repeat("a", MaxBytes+1) },
	} {
		t.Run(name, func(t *testing.T) {
			book := sample()
			change(&book)
			if err := book.Validate(); err == nil {
				t.Fatal("accepted invalid guide")
			}
		})
	}
}

func TestAggregateCapacityIncludesAllItems(t *testing.T) {
	book := sample()
	for index := range 10 {
		book.Entries = append(book.Entries, Entry{ID: "large_" + string(rune('a'+index)), Stage: "camp", Title: "Large", Kind: General, Body: strings.Repeat("x", 48<<10), Revision: 1})
	}
	if err := book.Validate(); err != nil {
		t.Fatal(err)
	}
	book.Entries[0].Body = strings.Repeat("y", 48<<10)
	if err := book.Validate(); err == nil {
		t.Fatal("accepted an oversized aggregate of individually valid entries")
	}
}
