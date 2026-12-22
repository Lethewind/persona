package docwriter_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	"github.com/nwverse/persona/server/extensions/recording/meetingroom"
	"github.com/nwverse/persona/server/extensions/recording/summarywriter"
)

type countingMinutes struct{ calls int }

func (c *countingMinutes) AskMinutesSilent(context.Context, string, bool) (*summarywriter.MinutesResult, error) {
	c.calls++
	return &summarywriter.MinutesResult{}, nil
}

type countingTitles struct{ calls int }

func (c *countingTitles) TitleRecordings(context.Context, int) (int, error) {
	c.calls++
	return 1, nil
}

// commitStoredMeta simulates the persisted result of a successful minutes
// generation without pulling a model into this focused test.
func commitStoredMeta(t *testing.T, ctx context.Context, st *memKBStore, id string, mutate func(*docwriter.Meta)) {
	t.Helper()
	snap, err := st.ReadSnapshot(ctx, did(id), kbdoc.DocMeta)
	if err != nil {
		t.Fatalf("ReadSnapshot: %v", err)
	}
	var raw []byte
	for _, part := range snap.Parts {
		if part.Kind == kbdoc.DocMeta {
			raw = part.Content
		}
	}
	if len(raw) == 0 {
		t.Fatal("stored meta.json is empty")
	}
	meta := mustDecode[docwriter.Meta](t, raw)
	mutate(&meta)
	next, err := json.MarshalIndent(&meta, "", "  ")
	if err != nil {
		t.Fatalf("encode meta: %v", err)
	}
	next = append(next, '\n')
	if _, err := st.Commit(ctx, kbdoc.Commit{
		DomainID:     did(id),
		BaseRevision: snap.Revision,
		Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: next}},
	}); err != nil {
		t.Fatalf("commit minutes state: %v", err)
	}
}

func TestRepeatedStopAfterRestartDoesNotRegeneratePersistedMinutes(t *testing.T) {
	ctx := context.Background()
	st, writer := newMemService(t)
	id := testDomain
	upload := meetingUpload()
	upload.Title = ""
	if _, err := writer.PutRecording(ctx, docwriter.PutRecordingRequest{
		ID: docwriter.RecordID(id), Upload: upload,
	}); err != nil {
		t.Fatalf("PutRecording: %v", err)
	}

	firstMinutes := &countingMinutes{}
	firstTitles := &countingTitles{}
	first := meetingroom.New(
		meetingroom.WithDocs(writer),
		meetingroom.WithSummaries(firstMinutes),
		meetingroom.WithTitles(firstTitles),
	)
	out, err := first.EndMeeting(ctx, id, meetingroom.StopOptions{TriggerMinutes: true, TriggerTitles: true})
	if err != nil {
		t.Fatalf("first EndMeeting: %v", err)
	}
	if !out.Changed || firstMinutes.calls != 1 || firstTitles.calls != 1 {
		t.Fatalf("first end = %+v minutes=%d titles=%d, want changed with one trigger each",
			out, firstMinutes.calls, firstTitles.calls)
	}

	commitStoredMeta(t, ctx, st, id, func(m *docwriter.Meta) {
		m.MinutesState = "ready"
		m.MinutesVersion = 1
		m.MinutesRev = m.Revision
		m.AITitle = "周会纪要标题"
		m.AITitleFrom = "minutes"
	})

	// A new Service has empty in-memory end side effects, as after a restart.
	restartedWriter := newTestService(t, st)
	restartedMinutes := &countingMinutes{}
	restartedTitles := &countingTitles{}
	restarted := meetingroom.New(
		meetingroom.WithDocs(restartedWriter),
		meetingroom.WithSummaries(restartedMinutes),
		meetingroom.WithTitles(restartedTitles),
	)
	out, err = restarted.StopMeeting(ctx, id, meetingroom.StopOptions{TriggerMinutes: true, TriggerTitles: true})
	if err != nil {
		t.Fatalf("restarted StopMeeting: %v", err)
	}
	if out.State != meetingroom.StopEnded || out.Changed {
		t.Fatalf("restarted stop = %+v, want ended and unchanged", out)
	}
	if restartedMinutes.calls != 0 {
		t.Fatalf("AskMinutesSilent calls after restart = %d, want 0", restartedMinutes.calls)
	}
	if restartedTitles.calls != 0 {
		t.Fatalf("TitleRecordings calls after restart = %d, want 0", restartedTitles.calls)
	}
}

func TestRecorderCompletedBeforeFirstStopStillTriggersMinutesOnce(t *testing.T) {
	ctx := context.Background()
	_, writer := newMemService(t)
	id := testDomain
	upload := meetingUpload()
	upload.Title = ""
	if _, err := writer.PutRecording(ctx, docwriter.PutRecordingRequest{
		ID:       docwriter.RecordID(id),
		Upload:   upload,
		Complete: true,
		EndedAt:  fixedClock.Add(15 * time.Minute),
		Duration: 900,
	}); err != nil {
		t.Fatalf("PutRecording complete: %v", err)
	}

	minutes := &countingMinutes{}
	titles := &countingTitles{}
	svc := meetingroom.New(
		meetingroom.WithDocs(writer),
		meetingroom.WithSummaries(minutes),
		meetingroom.WithTitles(titles),
	)
	opts := meetingroom.StopOptions{TriggerMinutes: true, TriggerTitles: true}
	out, err := svc.StopMeeting(ctx, id, opts)
	if err != nil {
		t.Fatalf("StopMeeting: %v", err)
	}
	if out.State != meetingroom.StopEnded || out.Changed {
		t.Fatalf("completion-race stop = %+v, want ended and unchanged", out)
	}
	if minutes.calls != 1 {
		t.Fatalf("AskMinutesSilent calls = %d, want 1", minutes.calls)
	}
	if titles.calls != 0 {
		t.Fatalf("TitleRecordings calls for a complete recording = %d, want 0", titles.calls)
	}

	if _, err := svc.StopMeeting(ctx, id, opts); err != nil {
		t.Fatalf("repeated StopMeeting: %v", err)
	}
	if minutes.calls != 1 || titles.calls != 0 {
		t.Fatalf("triggers repeated in one service: minutes=%d titles=%d, want 1 and 0",
			minutes.calls, titles.calls)
	}
}
