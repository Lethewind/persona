package writers

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestLatestLines(t *testing.T) {
	line := func(c string, n int) LiveSegment { return LiveSegment{Text: strings.Repeat(c, n)} }
	segs := []LiveSegment{line("a", 5000), line("b", 5000), {}, line("c", 5000), line("d", 5000)}
	got := latestLines(segs, materialLiveRunes)
	if len(got) != 3 || got[0].Text != strings.Repeat("b", 2000) || got[1].Text != segs[3].Text || got[2].Text != segs[4].Text {
		t.Fatalf("got %d lines, first %d runes", len(got), len([]rune(got[0].Text)))
	}
	if got := latestLines([]LiveSegment{line("中", 3), {}}, 2); len(got) != 1 || got[0].Text != "中中" {
		t.Fatalf("runes: %+v", got)
	}
	if got := latestLines(nil, materialLiveRunes); len(got) != 0 {
		t.Fatalf("none: %+v", got)
	}
}

// The answering model's material has the latest photos' words within its bound (that it has the listed photos'
// words and never a deleted photo's is the recording module's test of the same name).
func TestMeetingMaterialLatestPhotos(t *testing.T) {
	long := []PhotoText{{N: 1, Text: "old"}, {N: 2, Caption: "ab", Text: "cdefgh"}, {N: 3, Text: "xyz"}}
	if got := latestPhotos(long, 7); len(got) != 2 || got[0] != (PhotoText{N: 2, Caption: "ab", Text: "cd"}) || got[1].N != 3 {
		t.Fatalf("latest %+v", got)
	}
	// The bound holds for captions and notes too: the older photo is cut to what is left, caption first.
	full := []PhotoText{{N: 1, Caption: strings.Repeat("c", MaxPhotoCaption), Text: "t", Note: strings.Repeat("n", MaxPhotoNote)},
		{N: 2, Text: strings.Repeat("x", materialPhotoRunes-1)}}
	got := latestPhotos(full, materialPhotoRunes)
	words := 0
	for _, p := range got {
		words += utf8.RuneCountInString(p.Caption + p.Text + p.Note)
	}
	if words != materialPhotoRunes || len(got) != 2 || got[0] != (PhotoText{N: 1, Caption: "c"}) {
		t.Fatalf("%d runes: %+v", words, got[0])
	}
	if got := latestPhotos([]PhotoText{{N: 1, Caption: "ab", Text: "cd", Note: "ef"}}, 5); got[0] != (PhotoText{N: 1, Caption: "ab", Text: "cd", Note: "e"}) {
		t.Fatalf("cut %+v", got)
	}
}

func TestEarlierMeetingKeepsOnlyDecisionText(t *testing.T) {
	m := &Minutes{Decisions: []MinutesPoint{{Text: "Ship", At: 42, Who: "Ada"}}}
	got := materialMinutes(m)
	if len(got.Decisions) != 1 || got.Decisions[0] != (MinutesPoint{Text: "Ship"}) {
		t.Fatalf("earlier meeting decisions: %+v", got.Decisions)
	}
}
