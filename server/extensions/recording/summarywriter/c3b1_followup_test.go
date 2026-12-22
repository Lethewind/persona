package summarywriter_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	matwire "github.com/nwverse/persona/server/extensions/recording/materialalgo/wire"
	sw "github.com/nwverse/persona/server/extensions/recording/summarywriter"
)

// seedDayParts starts from the shared day fixture and replaces its metadata
// and segments with typed values, so coverage cases do not add untyped JSON.
func seedDayParts(t *testing.T, st *fakeStore, id string, coverage *matwire.RecordingCoverage, segs []matwire.RecordingSegment) {
	t.Helper()
	ctx := context.Background()
	seedDay(t, st, id, nil, false)
	var m sw.Meta
	if err := json.Unmarshal(st.partBytes(kbdoc.DomainID(id), kbdoc.DocMeta), &m); err != nil {
		t.Fatalf("decode seeded meta: %v", err)
	}
	m.Coverage = coverage
	m.Segments = len(segs)
	m.Chars = 200
	metaRaw, err := json.MarshalIndent(&m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	segRaw, err := json.MarshalIndent(segs, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	rev := st.revision(kbdoc.DomainID(id))
	m.Revision = rev + 1
	metaRaw, _ = json.MarshalIndent(&m, "", "  ")
	if _, err := st.Commit(ctx, kbdoc.Commit{
		DomainID:     kbdoc.DomainID(id),
		BaseRevision: rev,
		Docs: []kbdoc.DocPart{
			{Kind: kbdoc.DocMeta, Content: append(metaRaw, '\n')},
			{Kind: kbdoc.DocSegments, Content: append(segRaw, '\n')},
		},
	}); err != nil {
		t.Fatalf("seed day parts: %v", err)
	}
}

func storedDayMeta(t *testing.T, st *fakeStore, id string) sw.Meta {
	t.Helper()
	var m sw.Meta
	if err := json.Unmarshal(st.partBytes(kbdoc.DomainID(id), kbdoc.DocMeta), &m); err != nil {
		t.Fatalf("decode stored meta: %v", err)
	}
	return m
}

func TestAskDayRecapPersistsCoverageTargetTo(t *testing.T) {
	seg := matwire.RecordingSegment{N: 1, Start: 0, End: 60, Text: "covered text"}
	cases := []struct {
		name     string
		coverage *matwire.RecordingCoverage
		wantTo   float64
	}{
		{name: "stored coverage", coverage: &matwire.RecordingCoverage{To: 125.5}, wantTo: 125.5},
		{name: "duration fallback", wantTo: 3600},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			st := newFakeStore()
			model := newFakeModel()
			model.setError(sw.PurposeCompress, errors.New("inject model failure"))
			svc := newTestService(t, st, model, nil)
			seedDayParts(t, st, dayRecID, tc.coverage, []matwire.RecordingSegment{seg})

			if _, err := svc.AskDayRecap(ctx, dayRecID, false); err == nil {
				t.Fatal("AskDayRecap succeeded with an injected model failure")
			}
			m := storedDayMeta(t, st, dayRecID)
			if m.RecapDue == nil {
				t.Fatal("recap_due was cleared after a failed run")
			}
			if m.RecapDue.To != tc.wantTo {
				t.Fatalf("recap_due.to = %v, want %v", m.RecapDue.To, tc.wantTo)
			}
		})
	}
}

const coveredDayNote = `{
  "summary": "covered beta",
  "entries": [{"from_line":1,"to_line":3,"kind":"meeting","title":"covered",
    "points":[{"text":"covered beta","line":2}]}],
  "actions": []
}`

const coveredDayMerge = `{
  "summary": "covered beta",
  "timeline": [{"from_line":1,"to_line":3,"kind":"meeting","title":"covered","meeting":0,
    "points":[{"text":"covered beta","line":2}]}],
  "actions": []
}`

func TestDayRecapReadsOnlyThroughCoverageTo(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	model := newFakeModel()
	model.setResponse(sw.PurposeCompress, coveredDayNote)
	model.setResponse(sw.PurposeCompress, coveredDayMerge)
	svc := newTestService(t, st, model, nil)
	segs := []matwire.RecordingSegment{
		{N: 1, Start: 0, End: 60, Text: "covered alpha"},
		{N: 2, Start: 60, End: 120, Text: "covered beta"},
		{N: 3, Start: 120, End: 180, Text: "boundary gamma"},
		{N: 4, Start: 180, End: 240, Text: "UNCOVERED delta"},
		{N: 5, Start: 300, End: 360, Text: "UNCOVERED epsilon"},
	}
	seedDayParts(t, st, dayRecID, &matwire.RecordingCoverage{To: 125}, segs)

	if _, err := svc.AskDayRecap(ctx, dayRecID, false); err != nil {
		t.Fatalf("AskDayRecap: %v", err)
	}
	calls := model.Calls()
	if len(calls) == 0 || !strings.Contains(calls[0].User, "covered beta") {
		t.Fatalf("first model call did not read covered text: %+v", calls)
	}
	if strings.Contains(calls[0].User, "UNCOVERED") {
		t.Fatalf("model read transcript past coverage.to:\n%s", calls[0].User)
	}

	var doc struct {
		Covers struct {
			To float64 `json:"to"`
		} `json:"covers"`
	}
	if err := json.Unmarshal(st.partBytes(kbdoc.DomainID(dayRecID), kbdoc.DocRecap), &doc); err != nil {
		t.Fatalf("decode recap: %v", err)
	}
	if doc.Covers.To != 125 {
		t.Fatalf("covers.to = %v, want 125", doc.Covers.To)
	}
}

func TestMinutesArtifactTotalBudgetBlanksLaterContent(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	model := newFakeModel()
	model.setResponse(sw.PurposeMeetingMinutes, validMinutesAnswer)
	svc := newTestService(t, st, model, nil)
	seedMeeting(t, st, testRecID, nil)

	const marker = "ჟ"
	arts := make([]matwire.StoredArtifact, 3)
	for i := range arts {
		arts[i] = matwire.StoredArtifact{
			N: i + 1, Kind: matwire.ArtifactDoc, At: float64(5 + i*10),
			Title:   "material-" + string(rune('1'+i)),
			Content: strings.Repeat(marker, 3000),
		}
	}
	raw, err := json.Marshal(matwire.ArtifactBook{Next: 4, Artifacts: arts})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdateBook(ctx, kbdoc.DomainID(testRecID), kbdoc.BookPatch{Book: kbdoc.BookArtifacts, Data: raw}); err != nil {
		t.Fatalf("seed artifacts: %v", err)
	}

	if _, err := svc.WriteMinutes(ctx, 5); err != nil {
		t.Fatalf("WriteMinutes: %v", err)
	}
	var prompt strings.Builder
	for _, call := range model.Calls() {
		if call.Purpose == sw.PurposeMeetingMinutes {
			prompt.WriteString(call.User)
		}
	}
	if got := strings.Count(prompt.String(), marker); got != 6000 {
		t.Fatalf("artifact content runes in prompt = %d, want 6000", got)
	}
	if !strings.Contains(prompt.String(), "material-3") {
		t.Fatal("budget-exhausted artifact lost its citable metadata line")
	}

	var doc struct {
		MaterialsTruncated bool `json:"materials_truncated"`
	}
	if err := json.Unmarshal(st.partBytes(kbdoc.DomainID(testRecID), kbdoc.DocMinutes), &doc); err != nil {
		t.Fatalf("decode minutes: %v", err)
	}
	if !doc.MaterialsTruncated {
		t.Fatal("materials_truncated = false, want true")
	}
}
