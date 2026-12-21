package docwriter_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/extensions/recording/docwriter"
)

// commitMetaRaw writes an arbitrary meta JSON as the next revision, used to
// seed historical states (e.g. trimmed_at) that no writer creates.
func commitMetaRaw(t *testing.T, st *memKBStore, id string, baseRev int64, raw []byte) {
	t.Helper()
	_, err := st.Commit(context.Background(), kbdoc.Commit{
		DomainID:     did(id),
		BaseRevision: baseRev,
		Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: raw}},
	})
	if err != nil {
		t.Fatalf("seed meta commit: %v", err)
	}
}

func TestRenameEquivalence(t *testing.T) {
	ctx := context.Background()
	st, svc := newMemService(t)
	seedMeeting(t, ctx, svc, testDomain)

	out, err := svc.Rename(ctx, docwriter.RenameRequest{ID: testDomain, Title: "  重命名后的会议  "})
	if err != nil {
		t.Fatal(err)
	}
	if !out.Changed || out.Revision != 2 {
		t.Fatalf("rename out = %+v, want changed rev2", out)
	}
	m := metaOf(t, st, testDomain)
	if m.Renamed != "重命名后的会议" {
		t.Errorf("renamed = %q (title should be trimmed)", m.Renamed)
	}
	if m.RenamedAt.IsZero() || !m.RenamedAt.Equal(fixedClock) {
		t.Errorf("renamed_at = %v, want fixed clock", m.RenamedAt)
	}
	if m.Name != "重命名后的会议" {
		t.Errorf("name = %q, want rename precedence", m.Name)
	}

	// Clearing the rename falls back to the upload title.
	if _, err := svc.Rename(ctx, docwriter.RenameRequest{ID: testDomain, Title: "   "}); err != nil {
		t.Fatal(err)
	}
	m = metaOf(t, st, testDomain)
	if m.Renamed != "" || !m.RenamedAt.IsZero() {
		t.Errorf("clear rename did not reset: %q %v", m.Renamed, m.RenamedAt)
	}
	if m.Name != "产品周会" {
		t.Errorf("name after clear = %q, want upload title", m.Name)
	}

	// Multiline and over-long titles are rejected with ErrBadTitle.
	if _, err := svc.Rename(ctx, docwriter.RenameRequest{ID: testDomain, Title: "a\nb"}); !errors.Is(err, docwriter.ErrBadTitle) {
		t.Fatalf("multiline want ErrBadTitle, got %v", err)
	}
	long := strings.Repeat("字", 201)
	if _, err := svc.Rename(ctx, docwriter.RenameRequest{ID: testDomain, Title: long}); !errors.Is(err, docwriter.ErrBadTitle) {
		t.Fatalf("long title want ErrBadTitle, got %v", err)
	}

	// Missing domain.
	if _, err := svc.Rename(ctx, docwriter.RenameRequest{ID: "00000000-0000-4000-8000-000000000099", Title: "x"}); !errors.Is(err, docwriter.ErrNotFound) {
		t.Fatalf("rename missing want ErrNotFound, got %v", err)
	}
}

func TestStopClosureEquivalence(t *testing.T) {
	ctx := context.Background()
	st, svc := newMemService(t)
	seedMeeting(t, ctx, svc, testDomain)

	stopAt := time.Date(2026, 12, 1, 11, 30, 0, 0, time.UTC)
	out, err := svc.Stop(ctx, docwriter.StopRequest{ID: testDomain, At: stopAt})
	if err != nil {
		t.Fatal(err)
	}
	if !out.Changed || !out.Complete || !out.Stopped || !out.MinutesDue {
		t.Fatalf("stop out = %+v", out)
	}
	m := metaOf(t, st, testDomain)
	if !m.Complete {
		t.Error("complete not set")
	}
	if m.StoppedAt.IsZero() || !m.StoppedAt.Equal(stopAt) {
		t.Errorf("stopped_at = %v, want %v", m.StoppedAt, stopAt)
	}
	// Fixture duration is 0, so end = start + 0.
	if m.EndedAt.IsZero() || !m.EndedAt.Equal(time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("ended_at = %v", m.EndedAt)
	}

	// Second stop is an idempotent no-op.
	calls := st.commitCalls
	again, err := svc.Stop(ctx, docwriter.StopRequest{ID: testDomain, At: stopAt.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if again.Changed {
		t.Fatal("already-closed stop must be Changed=false")
	}
	if st.commitCalls != calls {
		t.Fatalf("repeat stop committed: calls %d -> %d", calls, st.commitCalls)
	}
}

func TestStopGuards(t *testing.T) {
	ctx := context.Background()
	_, svc := newMemService(t)

	// Day recordings cannot be stopped through the meeting stop path.
	dayID := "00000000-0000-4000-8000-000000000030"
	loc := shanghai(t)
	day := dayUpload(loc)
	if _, err := svc.PutRecording(ctx, docwriter.PutRecordingRequest{ID: docwriter.RecordID(dayID), Upload: day}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Stop(ctx, docwriter.StopRequest{ID: docwriter.RecordID(dayID), At: fixedClock}); !errors.Is(err, docwriter.ErrNotMeeting) {
		t.Fatalf("day stop want ErrNotMeeting, got %v", err)
	}
}

func TestStopTrimmedRejected(t *testing.T) {
	ctx := context.Background()
	st, svc := newMemService(t)
	seedMeeting(t, ctx, svc, testDomain)

	// Seed a trimmed_at into the meta at revision 1.
	m := metaOf(t, st, testDomain)
	trimmed := fixedClock.Add(24 * time.Hour)
	m.TrimmedAt = trimmed
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, '\n')
	commitMetaRaw(t, st, testDomain, 1, raw)

	if _, err := svc.Stop(ctx, docwriter.StopRequest{ID: testDomain, At: fixedClock}); !errors.Is(err, docwriter.ErrTranscriptExpired) {
		t.Fatalf("trimmed stop want ErrTranscriptExpired, got %v", err)
	}
}
