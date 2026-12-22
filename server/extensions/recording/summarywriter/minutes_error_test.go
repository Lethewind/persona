package summarywriter_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	sw "github.com/nwverse/persona/server/extensions/recording/summarywriter"
)

type failSnapshotStore struct {
	*fakeStore
	failID kbdoc.DomainID
	err    error
}

func (s *failSnapshotStore) ReadSnapshot(ctx context.Context, id kbdoc.DomainID, parts ...kbdoc.DocKind) (kbdoc.Snapshot, error) {
	if id == s.failID {
		return kbdoc.Snapshot{}, s.err
	}
	return s.fakeStore.ReadSnapshot(ctx, id, parts...)
}

type minutesHookModel struct {
	fn func(ctx context.Context, purpose, system, user string, maxTokens int) ([]byte, error)
}

func (m minutesHookModel) CompleteJSON(ctx context.Context, purpose, system, user string, maxTokens int) ([]byte, error) {
	return m.fn(ctx, purpose, system, user, maxTokens)
}

func TestWriteMinutesReturnsZeroOnScanLoadMetaError(t *testing.T) {
	ctx := context.Background()
	base := newFakeStore()
	const (
		id1 = "00000000-0000-4000-8000-000000000041"
		id2 = "00000000-0000-4000-8000-000000000042"
	)
	seedMeeting(t, base, id1, nil)
	seedMeeting(t, base, id2, nil)

	wantErr := errors.New("store read failure")
	st := &failSnapshotStore{fakeStore: base, failID: kbdoc.DomainID(id2), err: wantErr}
	model := newFakeModel()
	model.defaultForPurpose[sw.PurposeMeetingMinutes] = validMinutesAnswer
	svc := sw.New(st, model, sw.WithClock(func() time.Time { return fixedNow }))

	n, err := svc.WriteMinutes(ctx, 5)
	if !errors.Is(err, wantErr) {
		t.Fatalf("WriteMinutes err = %v, want %v", err, wantErr)
	}
	if n != 0 {
		t.Fatalf("WriteMinutes written count on scan error = %d, want 0", n)
	}
	if got := len(model.Calls()); got != 0 {
		t.Fatalf("model calls = %d, want 0", got)
	}
}

func TestAskMinutesReportsCommittedRevisionAfterConcurrentMetaBump(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	const id = "00000000-0000-4000-8000-000000000043"
	seedMeeting(t, st, id, nil)

	model := minutesHookModel{fn: func(ctx context.Context, purpose, system, user string, maxTokens int) ([]byte, error) {
		did := kbdoc.DomainID(id)
		snap, err := st.ReadSnapshot(ctx, did)
		if err != nil {
			t.Fatalf("read snapshot: %v", err)
		}
		meta := st.meta(did)
		meta["revision"] = float64(5)
		raw, err := json.MarshalIndent(meta, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Commit(ctx, kbdoc.Commit{
			DomainID:     did,
			BaseRevision: snap.Revision,
			Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: append(raw, '\n')}},
		}); err != nil {
			t.Fatalf("bump business revision: %v", err)
		}
		return []byte(validMinutesAnswer), nil
	}}

	note := &fakeNotifier{}
	svc := sw.New(st, model,
		sw.WithClock(func() time.Time { return fixedNow }),
		sw.WithNotifier(sw.Notifier{OnMinutesWritten: note.onMinutesWritten}),
	)

	res, err := svc.AskMinutes(ctx, id)
	if err != nil {
		t.Fatalf("AskMinutes: %v", err)
	}
	if res.Revision != 5 {
		t.Fatalf("MinutesResult.Revision = %d, want committed revision 5", res.Revision)
	}
	if len(note.minutesWritten) != 1 {
		t.Fatalf("OnMinutesWritten calls = %d, want 1", len(note.minutesWritten))
	}
	if note.minutesWritten[0].Revision != 5 {
		t.Fatalf("MinutesWrittenEvent.Revision = %d, want committed revision 5", note.minutesWritten[0].Revision)
	}
}
