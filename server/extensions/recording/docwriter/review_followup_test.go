package docwriter_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	"github.com/nwverse/persona/server/extensions/recording/materialalgo"
)

func TestSpokenJoinMergesDistinctTextAndDedupesRetries(t *testing.T) {
	ctx := context.Background()
	st, svc := newMemService(t)
	seedLiveMeeting(t, st, ctx, svc, testDomain, map[string]any{
		"transcription": map[string]any{"mode": "hub", "state": "live"},
	})
	merge := func() *docwriter.MeetingTimeline {
		tl := &docwriter.MeetingTimeline{Speaking: []docwriter.SpokenSpan{{Start: 1, End: 2, Text: "Hello"}}}
		if err := svc.MergeTranscriptionTimeline(ctx, testDomain, tl); err != nil {
			t.Fatal(err)
		}
		return tl
	}
	merge()
	if err := svc.MergeTranscriptionTimeline(ctx, testDomain, &docwriter.MeetingTimeline{
		Speaking: []docwriter.SpokenSpan{{Start: 1.5, End: 3, Text: "world"}},
	}); err != nil {
		t.Fatal(err)
	}
	readSpans := func() []docwriter.SpokenSpan {
		lc, err := svc.ReadLiveContext(ctx, testDomain)
		if err != nil || lc.Transcription == nil || lc.Transcription.Timeline == nil {
			t.Fatalf("timeline read: %+v %v", lc, err)
		}
		return lc.Transcription.Timeline.Speaking
	}
	spans := readSpans()
	if len(spans) != 1 || spans[0].Start != 1 || spans[0].End != 3 || spans[0].Text != "Hello world" {
		t.Fatalf("merged spoken spans = %+v, want [1,3] Hello world", spans)
	}
	// Resending the whole timeline (a retried upload/start) counts once.
	if err := svc.MergeTranscriptionTimeline(ctx, testDomain, &docwriter.MeetingTimeline{
		Speaking: []docwriter.SpokenSpan{{Start: 1, End: 3, Text: "Hello world"}},
	}); err != nil {
		t.Fatal(err)
	}
	if got := readSpans(); len(got) != 1 || got[0].Text != "Hello world" {
		t.Fatalf("dedup failed: %+v", got)
	}
	// A further overlapping tail joins with one space.
	if err := svc.MergeTranscriptionTimeline(ctx, testDomain, &docwriter.MeetingTimeline{
		Speaking: []docwriter.SpokenSpan{{Start: 2.5, End: 4, Text: "tail"}},
	}); err != nil {
		t.Fatal(err)
	}
	if got := readSpans(); len(got) != 1 || got[0].End != 4 || got[0].Text != "Hello world tail" {
		t.Fatalf("joined tail = %+v", got)
	}
}

func TestTimelineMergeBoundsRolesAndSpans(t *testing.T) {
	ctx := context.Background()
	st, svc := newMemService(t)
	seedLiveMeeting(t, st, ctx, svc, testDomain, map[string]any{
		"transcription": map[string]any{"mode": "hub", "state": "live"},
	})
	roles := func(base int, n int) *docwriter.MeetingTimeline {
		tl := &docwriter.MeetingTimeline{}
		for i := 0; i < n; i++ {
			tl.Roles = append(tl.Roles, docwriter.TimelineRole{At: float64(base + i), Attendance: "listener"})
		}
		return tl
	}
	if err := svc.MergeTranscriptionTimeline(ctx, testDomain, roles(0, 80)); err != nil {
		t.Fatal(err)
	}
	if err := svc.MergeTranscriptionTimeline(ctx, testDomain, roles(80, 80)); err != nil {
		t.Fatal(err)
	}
	lc, err := svc.ReadLiveContext(ctx, testDomain)
	if err != nil {
		t.Fatal(err)
	}
	tl := lc.Transcription.Timeline
	if len(tl.Roles) != docwriter.MaxTimelineRoles || tl.Roles[len(tl.Roles)-1].At != 99 {
		t.Fatalf("roles = %d last=%v, want first 100 sorted", len(tl.Roles), tl.Roles[len(tl.Roles)-1].At)
	}
	// Spans accumulate across calls and are capped at the earliest 1000.
	spanBatch := func(base int, n int) *docwriter.MeetingTimeline {
		batch := &docwriter.MeetingTimeline{}
		for i := 0; i < n; i++ {
			at := float64(base+i) * 2
			batch.Speaking = append(batch.Speaking, docwriter.SpokenSpan{Start: at, End: at + 0.5, Text: "x"})
		}
		return batch
	}
	if err := svc.MergeTranscriptionTimeline(ctx, testDomain, spanBatch(0, 600)); err != nil {
		t.Fatal(err)
	}
	if err := svc.MergeTranscriptionTimeline(ctx, testDomain, spanBatch(600, 600)); err != nil {
		t.Fatal(err)
	}
	lc, err = svc.ReadLiveContext(ctx, testDomain)
	if err != nil {
		t.Fatal(err)
	}
	tl = lc.Transcription.Timeline
	if len(tl.Speaking) != docwriter.MaxTimelineSpans {
		t.Fatalf("spans = %d, want cap %d", len(tl.Speaking), docwriter.MaxTimelineSpans)
	}
	if got := tl.Speaking[len(tl.Speaking)-1].Start; got != 1998 {
		t.Fatalf("last kept span start = %v, want 1998", got)
	}
	// A single payload over the incoming limits is still refused whole.
	over := &docwriter.MeetingTimeline{}
	for i := 0; i < docwriter.MaxTimelineRoles+1; i++ {
		over.Roles = append(over.Roles, docwriter.TimelineRole{At: float64(i), Attendance: "listener"})
	}
	raw, _ := json.Marshal(over)
	if _, ok := docwriter.ParseTimeline(raw); ok {
		t.Fatal("ParseTimeline accepted 101 roles")
	}
}

func TestSpeakerImportIncludesDeviceSegmentsDeduplicated(t *testing.T) {
	ctx := context.Background()
	st, svc := newMemService(t)
	// Device transcript: one line inside hub coverage (must be dropped) and one
	// line filling the hub gap (must be kept).
	u := meetingUpload()
	u.Segments = []materialalgo.Segment{
		{Start: 0, End: 20, Text: "Ada opened the design review for speaker timelines."},
		{Start: 37, End: 72, Text: "Grace covered the device-only caption gap."},
	}
	if _, err := svc.PutRecording(ctx, docwriter.PutRecordingRequest{
		ID: docwriter.RecordID(hubSpeakerID), Upload: u, Duration: 120, Complete: true,
	}); err != nil {
		t.Fatal(err)
	}
	meeting := map[string]any{"transcription": map[string]any{"mode": "hub", "state": "live"}}
	raw, _ := json.MarshalIndent(meeting, "", "  ")
	if _, err := st.Commit(ctx, kdocCommitForTest(hubSpeakerID, raw)); err != nil {
		t.Fatal(err)
	}
	hub := map[string]any{
		"rev": 1, "pass": "final", "timing": "turn",
		"segments": []map[string]any{
			{"start": 0, "end": 35, "text": "Ada opened the design review for speaker timelines.", "source": "hub"},
			{"start": 73, "end": 110, "text": "Ada summarized the remaining integration tasks.", "source": "hub"},
		},
	}
	hubRaw, _ := json.MarshalIndent(hub, "", "  ")
	if _, _, err := st.AuxWrite(ctx, hubSpeakerID, "hub_segments.json", append(hubRaw, '\n'), "", true); err != nil {
		t.Fatal(err)
	}
	req := docwriter.SpeakerTurnsImportRequest{
		Run: "dual-source", Engine: "dual-engine", Source: "hub",
		Covered: [][2]float64{{0, 120}},
		Turns: []docwriter.RawSpeakerTurn{
			{Start: 0, End: 35, Cluster: "c1"},
			{Start: 37, End: 72, Cluster: "c2"},
			{Start: 73, End: 110, Cluster: "c1"},
		},
	}
	if changed, err := svc.ImportSpeakerTurns(ctx, hubSpeakerID, req); err != nil || !changed {
		t.Fatalf("import changed=%v err=%v", changed, err)
	}
	d, err := svc.SpeakerDetail(ctx, hubSpeakerID)
	if err != nil || d == nil {
		t.Fatalf("detail = %+v %v", d, err)
	}
	if len(d.People) != 2 || d.People[0].Lines != 2 || d.People[1].Lines != 1 {
		t.Fatalf("people lines = %+v, want s1=2 s2=1 (device gap included, covered device line dropped)", d.People)
	}
}

func kdocCommitForTest(id string, meetingJSON []byte) kbdoc.Commit {
	return kbdoc.Commit{
		DomainID:     did(id),
		BaseRevision: 1,
		Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocMeeting, Content: append(append([]byte(nil), meetingJSON...), '\n'), Revision: 0}},
	}
}

func TestTombstoneIsRecordingDeletedAcrossDocumentRoutes(t *testing.T) {
	ctx := context.Background()
	st, svc := newMemService(t)
	seedLiveMeeting(t, st, ctx, svc, testDomain, map[string]any{
		"transcription": map[string]any{"mode": "device"},
	})
	// Observe once, then tombstone the domain.
	if _, err := svc.ReadRecordingState(ctx, testDomain); err != nil {
		t.Fatal(err)
	}
	d, ok := st.domains[did(testDomain)]
	if !ok {
		t.Fatal("seeded domain missing")
	}
	d.tombstone = true
	if _, err := svc.LiveAppend(ctx, testDomain, 0, []docwriter.LiveSegment{{Start: 0, End: 1, Text: "x"}}); !errors.Is(err, docwriter.ErrRecordingDeleted) {
		t.Fatalf("tombstone LiveAppend = %v, want ErrRecordingDeleted", err)
	}
	if _, err := svc.ReadLiveContext(ctx, testDomain); !errors.Is(err, docwriter.ErrRecordingDeleted) {
		t.Fatalf("tombstone ReadLiveContext = %v, want ErrRecordingDeleted", err)
	}
	if _, err := svc.SetPrivate(ctx, testDomain, true); !errors.Is(err, docwriter.ErrRecordingDeleted) {
		t.Fatalf("tombstone SetPrivate = %v, want ErrRecordingDeleted", err)
	}
	// A recording this service saw before it was deleted keeps the explicit
	// tombstone classification. A cold service reaches the same result because
	// deletion no longer depends on process-local read history.
	seedHubSpeakerMeeting(t, st, ctx, svc, hubSpeakerID, standardSpeakerLines())
	if _, err := svc.SpeakerDetail(ctx, hubSpeakerID); err != nil {
		t.Fatal(err)
	}
	disappeared, ok := st.domains[did(hubSpeakerID)]
	if !ok {
		t.Fatal("second seeded domain missing")
	}
	disappeared.tombstone = true
	cold := docwriter.New(st)
	if _, err := cold.EditSpeakers(ctx, hubSpeakerID, docwriter.SpeakerEditRequest{
		Rev: 0, Ops: []docwriter.SpeakerEditOp{{Op: "clear"}},
	}, ""); !errors.Is(err, docwriter.ErrRecordingDeleted) {
		t.Fatalf("deleted EditSpeakers = %v, want ErrRecordingDeleted", err)
	}
	if _, err := cold.ImportSpeakerTurns(ctx, hubSpeakerID, standardImport("after-delete")); !errors.Is(err, docwriter.ErrRecordingDeleted) {
		t.Fatalf("deleted ImportSpeakerTurns = %v, want ErrRecordingDeleted", err)
	}
	if _, err := cold.ReadRecordingState(ctx, hubSpeakerID); !errors.Is(err, docwriter.ErrRecordingDeleted) {
		t.Fatalf("deleted ReadRecordingState = %v, want ErrRecordingDeleted", err)
	}
}
