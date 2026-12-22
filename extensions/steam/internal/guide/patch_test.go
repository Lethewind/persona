package guide

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/workspace"
)

func TestIncrementalPatchIsAtomic(t *testing.T) {
	book := sample()
	before, _ := json.Marshal(book)
	chapter, entry, build := book.Chapters[0], book.Entries[0], book.Builds[0]
	chapter.Body, entry.Summary, build.Alternatives = "Rest", "Stay warm", []string{"Coat"}
	entry.Revision = 500
	patch := Patch{Chapters: []Chapter{chapter}, Entries: []Entry{entry}, Builds: []Build{build}, Rows: []RowPatch{
		{TableID: "gear", Row: ReferenceRow{ID: "first", Cells: []string{"Lamp"}}},
		{TableID: "gear", Row: ReferenceRow{ID: "extra", Cells: []string{"Oil"}}},
	}}
	now := time.Unix(200, 0).UTC()
	next, err := book.Apply(1, patch, now)
	if err != nil || next.Revision != 2 || next.Chapters[0].Body != "Rest" || next.Entries[0].Revision != 2 || next.Entries[1].Revision != 1 ||
		next.Builds[0].Alternatives[0] != "Coat" || len(next.Tables[0].Rows) != 3 || next.Tables[0].Rows[0].Cells[0] != "Lamp" || next.Tables[0].Rows[1].ID != "second" {
		t.Fatalf("patch: %+v, %v", next, err)
	}
	var conflict *workspace.ErrRevisionConflict
	if _, err := next.Apply(1, patch, now); !errors.As(err, &conflict) || conflict.Current != 2 {
		t.Fatalf("stale edit: %v", err)
	}
	patch.Rows[1].Row.EntryRef = "missing"
	if _, err := book.Apply(1, patch, now); err == nil {
		t.Fatal("accepted invalid last row")
	}
	after, _ := json.Marshal(book)
	if !slices.Equal(before, after) {
		t.Fatal("modified input during successful or failed patch")
	}
}

func TestRemovalAndRebuildPreservePlayerAssets(t *testing.T) {
	book := sample()
	book.PersonalNotes = append(book.PersonalNotes, PersonalNote{ID: "memo", ChapterID: "start", Body: "Mine"}, PersonalNote{ID: "loose", Body: "Standalone"})
	patch := Patch{DeleteChapterIDs: []string{"start"}, DeleteEntryIDs: []string{"heat"}}
	next, err := book.Apply(1, patch, time.Now())
	if err != nil || len(next.Builds[0].EntryIDs) != 1 {
		t.Fatalf("delete: %v", err)
	}
	content := next.Content
	if _, err := book.Rebuild(1, content, false, time.Now()); err == nil {
		t.Fatal("unconfirmed rebuild accepted")
	}
	rebuilt, err := book.Rebuild(1, content, true, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, result := range []Guide{next, rebuilt} {
		if !reflect.DeepEqual(result.ReaderState, book.ReaderState) || !reflect.DeepEqual(result.DrillStats, book.DrillStats) ||
			len(result.PersonalNotes) != 3 || !result.PersonalNotes[0].Detached || !result.PersonalNotes[1].Detached || result.PersonalNotes[2].Detached ||
			result.PersonalNotes[0].EntryID != "" || result.PersonalNotes[1].ChapterID != "" || result.PersonalNotes[1].Body != "Mine" {
			t.Fatalf("player assets changed: %+v", result)
		}
	}
	if book.PersonalNotes[0].Detached || book.PersonalNotes[1].Detached {
		t.Fatal("original notes detached in place")
	}
}

func TestPatchCoverageIsExplicitAndScoped(t *testing.T) {
	book := sample()
	news := News{PatchID: PatchID{"100", 10}, Title: "FIRE and axe update", URL: "https://example.org/1"}
	tracked, err := book.Track(1, news, time.Unix(20, 0))
	if err != nil || !slices.Equal(tracked.PatchReviews[0].CandidateIDs, []string{"heat", "axe"}) || !tracked.UpdatedAt.IsZero() {
		t.Fatalf("analysis: %+v, %v", tracked, err)
	}
	chapter := tracked.Chapters[0]
	chapter.Body = "Unrelated"
	next, err := tracked.Apply(2, Patch{Chapters: []Chapter{chapter}}, time.Unix(30, 0))
	if err != nil || next.PatchReviews[0].Complete() || len(next.PatchReviews[0].ReviewedIDs) != 0 {
		t.Fatalf("content edit cleared news: %+v %v", next, err)
	}
	check := Patch{Review: &Review{PatchID: news.PatchID, EntryIDs: []string{"heat"}}}
	partial, err := next.Apply(3, check, time.Unix(40, 0))
	if err != nil || partial.PatchReviews[0].Complete() || !partial.UpdatedAt.Equal(next.UpdatedAt) || !slices.Equal(partial.PatchReviews[0].ReviewedIDs, []string{"heat"}) {
		t.Fatalf("partial: %+v, %v", partial, err)
	}
	check.Review.EntryIDs = []string{"secret_boss"}
	if _, err := partial.Apply(4, check, time.Now()); err == nil {
		t.Fatal("credited a non-candidate")
	}
	check.Review.EntryIDs = []string{"axe"}
	check.Entries = []Entry{partial.Entries[1]}
	check.Entries[0].VerifiedVersion = "2.1"
	complete, err := partial.Apply(4, check, time.Now())
	if err != nil || !complete.PatchReviews[0].Complete() || complete.Entries[1].VerifiedVersion != "2.1" {
		t.Fatalf("targeted correction: %v", err)
	}
	other := News{PatchID: PatchID{"100", 11}, Title: "Announcement"}
	newer, err := complete.Track(5, other, time.Now())
	if err != nil || len(newer.PatchReviews) != 2 || newer.PatchReviews[1].Complete() {
		t.Fatalf("unmatched update lost or marked reviewed: %v", err)
	}
}

func TestSearchAndRelatedAreBoundedByProjection(t *testing.T) {
	book := sample()
	view := book.Project()
	if page := view.Search(Query{Keyword: "FIRE", Kind: Mechanic}); page.Total != 1 || page.Items[0].ID != "heat" {
		t.Fatalf("alias: %+v", page)
	}
	if page := view.Search(Query{Keyword: "final"}); page.Total != 0 {
		t.Fatalf("leaked locked match: %+v", page)
	}
	if related := view.Related("heat", 100); len(related) != 1 || related[0].ID != "kit" {
		t.Fatalf("leaked relation: %+v", related)
	}
	book.ReaderState.SpoilerPolicy = Unrestricted
	view = book.Project()
	page := view.Search(Query{Limit: 1, Offset: 1})
	if page.Total != 3 || len(page.Items) != 1 || page.Items[0].ID != "axe" || len(view.Related("heat", 2)) != 2 {
		t.Fatalf("pagination: %+v", page)
	}
	if page := view.Search(Query{Offset: int(^uint(0) >> 1)}); len(page.Items) != 0 || page.Total != 3 {
		t.Fatalf("out-of-range page: %+v", page)
	}
}

func TestPlayerEditDoesNotChangeContentVersionOrCoverage(t *testing.T) {
	book, err := sample().Track(1, News{PatchID: PatchID{"123", 20}, Title: "Update", URL: "https://example.org/1"}, time.Now())
	if err != nil || !slices.Equal(book.PatchReviews[0].CandidateIDs, []string{"heat"}) {
		t.Fatalf("source-based matching: %v", err)
	}
	reader := book.ReaderState
	reader.Pinned, reader.LastChapterID = false, "start"
	next, err := book.EditPlayer(PlayerEdit{Reader: &reader, Note: &PersonalNote{ID: "diary", Body: "My note"}})
	if err != nil || next.Revision != book.Revision || next.UpdatedAt != book.UpdatedAt || next.PersonalNotes[0].Body != "My note" ||
		next.ReaderState.Pinned || !reflect.DeepEqual(next.PatchReviews, book.PatchReviews) {
		t.Fatalf("player edit: %v", err)
	}
	reader.LastChapterID = "end"
	if _, err := next.EditPlayer(PlayerEdit{Reader: &reader}); !errors.Is(err, workspace.ErrNotFound) {
		t.Fatalf("locked resume target: %v", err)
	}
}

func TestGuideRowRemovalAndDrillHistory(t *testing.T) {
	book := sample()
	drill := book.Drills[0]
	drill.Explanation = "Wood burns"
	patch := Patch{Rows: []RowPatch{{TableID: "gear", Row: ReferenceRow{ID: "first"}, Delete: true}}, Drills: []Drill{drill}}
	next, err := book.Apply(1, patch, time.Now())
	if err != nil || next.DrillStats["fire"].Correct != 1 || len(next.Tables[0].Rows) != 1 || next.Tables[0].Rows[0].ID != "second" {
		t.Fatalf("row deletion or explanation edit: %v", err)
	}
	drill.Choices = []string{"Water", "Wood"}
	drill.AnswerIndex = 1
	next, err = next.Apply(2, Patch{Drills: []Drill{drill}}, time.Now())
	if err != nil || len(next.DrillStats) != 0 || book.DrillStats["fire"].Correct != 1 {
		t.Fatalf("credited old answers to a new question or modified original: %v", err)
	}
}
