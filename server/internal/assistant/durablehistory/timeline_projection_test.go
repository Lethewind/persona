package durablehistory

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/timelinewire"
)

func TestFinalizePageTimelineNegotiationAndReadScopes(t *testing.T) {
	items := []proto.Item{
		bgSourceUser(10, "patrol", proto.SourcePatrol),
		bgText(11, "patrol answer"),
		bgClose(12),
	}
	raw := Page{Items: items}
	legacy := FinalizePage(raw, Params{})
	if len(legacy.TimelineEntries) != 0 || len(legacy.Items) != len(items) {
		t.Fatalf("legacy page changed: entries=%+v items=%d", legacy.TimelineEntries, len(legacy.Items))
	}

	metaOnly := FinalizePage(raw, Params{TimelineMeta: true})
	if len(metaOnly.TimelineEntries) != 1 || len(metaOnly.Items) != len(items) {
		t.Fatalf("metadata-only page: entries=%+v items=%d", metaOnly.TimelineEntries, len(metaOnly.Items))
	}
	entry := metaOnly.TimelineEntries[0]
	if entry.ClassID != timelinewire.TimelineEntryClassPatrolFollowup ||
		entry.Eligibility != timelinewire.TimelineEligibilityMovable || entry.Anchor.Seq != 10 || entry.Anchor.ThroughSeq != 12 {
		t.Fatalf("entry = %+v", entry)
	}

	wrongClass := FinalizePage(raw, Params{FoldClasses: "supervision"})
	if countDHBackgroundFolds(wrongClass.Items) != 0 || len(wrongClass.TimelineEntries) != 1 {
		t.Fatalf("unselected class: folds=%d entries=%+v", countDHBackgroundFolds(wrongClass.Items), wrongClass.TimelineEntries)
	}
	selected := FinalizePage(raw, Params{FoldClasses: "patrol_followup"})
	if countDHBackgroundFolds(selected.Items) != 1 || len(selected.TimelineEntries) != 1 {
		t.Fatalf("selected page: folds=%d entries=%+v", countDHBackgroundFolds(selected.Items), selected.TimelineEntries)
	}
	if selected.TimelineEntries[0].Anchor.ThroughSeq != 12 {
		t.Fatalf("metadata was recomputed after folding: %+v", selected.TimelineEntries[0])
	}

	after := 9
	afterPage := FinalizePage(raw, Params{FoldClasses: "patrol_followup", After: &after})
	if countDHBackgroundFolds(afterPage.Items) != 0 || len(afterPage.Items) != len(items) || len(afterPage.TimelineEntries) != 0 {
		t.Fatalf("after_seq tail was published as a complete round: folds=%d items=%d entries=%+v",
			countDHBackgroundFolds(afterPage.Items), len(afterPage.Items), afterPage.TimelineEntries)
	}

	from, through := 10, 12
	rangePage := FinalizePage(raw, Params{FoldClasses: "patrol_followup", From: &from, Through: &through})
	if countDHBackgroundFolds(rangePage.Items) != 0 || len(rangePage.Items) != len(items) || len(rangePage.TimelineEntries) != 0 {
		t.Fatalf("bounded range tail was published as a complete round: folds=%d items=%d entries=%+v",
			countDHBackgroundFolds(rangePage.Items), len(rangePage.Items), rangePage.TimelineEntries)
	}
	strictPage := FinalizePage(raw, Params{FoldClasses: "patrol_followup", Strict: true})
	if countDHBackgroundFolds(strictPage.Items) != 0 || len(strictPage.Items) != len(items) || len(strictPage.TimelineEntries) != 1 {
		t.Fatalf("strict semantics changed: folds=%d items=%d entries=%+v",
			countDHBackgroundFolds(strictPage.Items), len(strictPage.Items), strictPage.TimelineEntries)
	}
}

func TestFinalizePageTimelinePageBoundariesWithholdIncompleteRounds(t *testing.T) {
	round := []proto.Item{
		bgSourceUser(10, "patrol", proto.SourcePatrol),
		bgText(11, "patrol answer"),
		bgClose(12),
	}
	before, after, through := 11, 10, 12
	tests := []struct {
		name string
		page Page
		p    Params
		want int
	}{
		{name: "latest complete", page: Page{Items: round}, p: Params{TimelineMeta: true, FoldClasses: "patrol_followup"}, want: 1},
		{name: "more after", page: Page{Items: round, MoreAfter: true}, p: Params{TimelineMeta: true}, want: 0},
		{name: "before bounds newer tail", page: Page{Items: round}, p: Params{TimelineMeta: true, Before: &before}, want: 0},
		{name: "through bounds range", page: Page{Items: round}, p: Params{TimelineMeta: true, Through: &through}, want: 0},
		{name: "after starts mid-round", page: Page{Items: round[1:]}, p: Params{TimelineMeta: true, After: &after}, want: 0},
		{name: "before starts mid-round", page: Page{Items: round[1:]}, p: Params{TimelineMeta: true, Before: &before}, want: 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			page := FinalizePage(tc.page, tc.p)
			if len(page.TimelineEntries) != tc.want {
				t.Fatalf("entries = %+v, want %d", page.TimelineEntries, tc.want)
			}
			if tc.p.FoldClasses != "" && tc.name != "latest complete" && countDHBackgroundFolds(page.Items) != 0 {
				t.Fatalf("incomplete round was selected-folded: %+v", page.Items)
			}
			if tc.name == "latest complete" && countDHBackgroundFolds(page.Items) != 1 {
				t.Fatalf("complete latest round was not selected-folded: %+v", page.Items)
			}
		})
	}
}
