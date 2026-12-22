package docwriter_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	"github.com/nwverse/persona/server/extensions/recording/materialalgo"
)

const photoUUID3 = "33333333-3333-4333-8333-333333333333"

// encodeTestBook renders a book with the same canonical indentation the writer
// uses for production books.
func encodeTestBook(v any) ([]byte, error) {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

// countingAssetStore wraps the mem store and counts PutAsset calls so the
// compatibility fixes can prove a rejected operation never writes an asset.
type countingAssetStore struct {
	*memKBStore
	putAssetCalls int
}

func (s *countingAssetStore) PutAsset(ctx context.Context, id kbdoc.DomainID, a kbdoc.AssetPut) (kbdoc.AssetRef, error) {
	s.putAssetCalls++
	return s.memKBStore.PutAsset(ctx, id, a)
}

// TestC3bFixRenamedClearedWhenPhoneTitleChanges covers P2 fix 1 (#8877): a web
// rename that the phone's newer title supersedes must stop masking the name.
func TestC3bFixRenamedClearedWhenPhoneTitleChanges(t *testing.T) {
	ctx := context.Background()
	st, svc := newMemService(t)
	seedMeeting(t, ctx, svc, testDomain)

	if _, err := svc.Rename(ctx, docwriter.RenameRequest{ID: testDomain, Title: "网页起的名字"}); err != nil {
		t.Fatal(err)
	}
	m := metaOf(t, st, testDomain)
	if m.Renamed != "网页起的名字" {
		t.Fatalf("seed rename missing: %+v", m)
	}

	// The phone upload carries a different title: the stale web rename clears.
	u := meetingUpload()
	u.Revision = 2
	u.Title = "手机改的新标题"
	if _, err := svc.PutRecording(ctx, docwriter.PutRecordingRequest{ID: testDomain, Upload: u}); err != nil {
		t.Fatal(err)
	}
	m = metaOf(t, st, testDomain)
	if m.Renamed != "" || !m.RenamedAt.IsZero() {
		t.Fatalf("stale Renamed not cleared: %q %v", m.Renamed, m.RenamedAt)
	}
	if m.Title != "手机改的新标题" || m.Name != "手机改的新标题" {
		t.Fatalf("phone title not effective: title=%q name=%q", m.Title, m.Name)
	}

	// A repeated upload carrying the same stored title keeps a web rename.
	if _, err := svc.Rename(ctx, docwriter.RenameRequest{ID: testDomain, Title: "又一个网页名"}); err != nil {
		t.Fatal(err)
	}
	u2 := meetingUpload()
	u2.Revision = 3
	u2.Title = "手机改的新标题" // equal to the stored title
	if _, err := svc.PutRecording(ctx, docwriter.PutRecordingRequest{ID: testDomain, Upload: u2}); err != nil {
		t.Fatal(err)
	}
	m = metaOf(t, st, testDomain)
	if m.Renamed != "又一个网页名" {
		t.Fatalf("equal-title upload must keep Renamed, got %q", m.Renamed)
	}
}

// TestC3bFixDayFullUploadReturnsError covers P2 fix 2: an over-limit day upload
// is DayFullError (day_full) with the held Next, never a stored oversized day.
func TestC3bFixDayFullUploadReturnsError(t *testing.T) {
	ctx := context.Background()
	st, svc := newMemService(t, docwriter.WithZone(shanghai(t)))
	seedDayCanonical(t, ctx, svc) // holds Next=4

	big := dayUpload(shanghai(t))
	big.Revision = 10
	// More positions than the upload cap: CleanUpload marks DayFull.
	big.Segments = make([]materialalgo.Segment, materialalgo.MaxUploadSegments+1)
	for i := range big.Segments {
		big.Segments[i] = materialalgo.Segment{Start: float64(i), End: float64(i + 1), Text: "句"}
	}
	before := st.revision(did(dayID))
	_, err := svc.PutRecording(ctx, docwriter.PutRecordingRequest{ID: dayID, Upload: big})
	var full docwriter.DayFullError
	if !errors.As(err, &full) {
		t.Fatalf("want DayFullError, got %T: %v", err, err)
	}
	if full.Next != 4 {
		t.Fatalf("DayFull Next = %d, want held 4", full.Next)
	}
	if !errors.Is(err, docwriter.ErrDayFull) {
		t.Fatalf("DayFullError must wrap ErrDayFull: %v", err)
	}
	if st.revision(did(dayID)) != before {
		t.Fatal("a rejected DayFull upload must not advance the record revision")
	}
	if got := metaOf(t, st, dayID).Next; got != 4 {
		t.Fatalf("stored Next = %d, want unchanged 4", got)
	}

	// A brand-new over-limit day reports Next=0 (no held positions).
	newID := "00000000-0000-4000-8000-000000000031"
	fresh := dayUpload(shanghai(t))
	fresh.Segments = make([]materialalgo.Segment, materialalgo.MaxUploadSegments+1)
	for i := range fresh.Segments {
		fresh.Segments[i] = materialalgo.Segment{Start: float64(i), End: float64(i + 1), Text: "句"}
	}
	_, err = svc.PutRecording(ctx, docwriter.PutRecordingRequest{ID: docwriter.RecordID(newID), Upload: fresh})
	if !errors.As(err, &full) || full.Next != 0 {
		t.Fatalf("new DayFull = %+v err=%v, want Next 0", full, err)
	}
	if st.revision(did(newID)) != 0 {
		t.Fatal("rejected create must not leave a domain")
	}
}

// TestC3bFixKindSwitchRejected covers P2 fix 3: day <-> non-day switches are
// refused with ErrKindChanged in both directions.
func TestC3bFixKindSwitchRejected(t *testing.T) {
	ctx := context.Background()

	// Meeting -> day.
	st, svc := newMemService(t)
	seedMeeting(t, ctx, svc, testDomain)
	day := dayUpload(shanghai(t))
	day.Revision = 2
	_, err := svc.PutRecording(ctx, docwriter.PutRecordingRequest{ID: testDomain, Upload: day})
	if !errors.Is(err, docwriter.ErrKindChanged) {
		t.Fatalf("meeting->day want ErrKindChanged, got %v", err)
	}
	if m := metaOf(t, st, testDomain); m.Kind != docwriter.KindMeeting {
		t.Fatalf("kind changed despite rejection: %q", m.Kind)
	}

	// Day -> meeting.
	st2, svc2 := newMemService(t, docwriter.WithZone(shanghai(t)))
	seedDayCanonical(t, ctx, svc2)
	meeting := meetingUpload()
	meeting.Revision = 5
	_, err = svc2.PutRecording(ctx, docwriter.PutRecordingRequest{ID: dayID, Upload: meeting})
	if !errors.Is(err, docwriter.ErrKindChanged) {
		t.Fatalf("day->meeting want ErrKindChanged, got %v", err)
	}
	if m := metaOf(t, st2, dayID); m.Kind != docwriter.KindDay {
		t.Fatalf("kind changed despite rejection: %q", m.Kind)
	}
}

// TestC3bFixPhotoValidationBeforeAssetWrite covers P2 fix 4: an id reuse with a
// different digest must be refused before the deterministic asset id is
// overwritten, so the stored Digest and asset bytes stay consistent.
func TestC3bFixPhotoValidationBeforeAssetWrite(t *testing.T) {
	ctx := context.Background()
	base := NewMemStore()
	st := &countingAssetStore{memKBStore: base}
	svc := newTestService(t, st)
	seedMeeting(t, ctx, svc, testDomain)

	orig := []byte("original-photo-bytes")
	if _, err := svc.AddPhoto(ctx, testDomain, photoInput(photoUUID1, "digest-1", orig), false); err != nil {
		t.Fatal(err)
	}
	assetID := kbdoc.AssetID("dw-photo-" + photoUUID1)
	if got := st.assetData(did(testDomain), assetID); string(got) != string(orig) {
		t.Fatalf("seed asset = %q", got)
	}
	calls := st.putAssetCalls

	// Same id, different digest and different bytes: reject without writing.
	_, err := svc.AddPhoto(ctx, testDomain, photoInput(photoUUID1, "digest-2", []byte("evil-overwrite")), false)
	if !errors.Is(err, docwriter.ErrOpIDReused) {
		t.Fatalf("want ErrOpIDReused, got %v", err)
	}
	if st.putAssetCalls != calls {
		t.Fatalf("PutAsset called %d extra times on rejection", st.putAssetCalls-calls)
	}
	if got := st.assetData(did(testDomain), assetID); string(got) != string(orig) {
		t.Fatalf("asset bytes overwritten: %q", got)
	}

	// A deleted id is refused before the asset store too.
	if _, err := svc.AddPhoto(ctx, testDomain, photoInput(photoUUID2, "d2", []byte("b2")), false); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DeletePhoto(ctx, testDomain, 2); err != nil {
		t.Fatal(err)
	}
	calls = st.putAssetCalls
	_, err = svc.AddPhoto(ctx, testDomain, photoInput(photoUUID2, "d2", []byte("b2-again")), false)
	if !errors.Is(err, docwriter.ErrPhotoDeleted) {
		t.Fatalf("want ErrPhotoDeleted, got %v", err)
	}
	if st.putAssetCalls != calls {
		t.Fatalf("deleted-id rejection wrote an asset (%d calls)", st.putAssetCalls-calls)
	}
}

// TestC3bFixPhotoFullBeforeAssetWrite proves the cap check happens before any
// asset bytes are written.
func TestC3bFixPhotoFullBeforeAssetWrite(t *testing.T) {
	ctx := context.Background()
	base := NewMemStore()
	st := &countingAssetStore{memKBStore: base}
	svc := newTestService(t, st)
	seedMeeting(t, ctx, svc, testDomain)

	photos := make([]materialalgo.StoredPhoto, materialalgo.MaxPhotos)
	for i := range photos {
		photos[i] = materialalgo.StoredPhoto{N: i + 1, ID: materialalgo.PhotoID(fmt.Sprintf("%08x-0000-4000-8000-%012d", i+1, i+1)), Digest: "d"}
	}
	raw, err := encodeTestBook(materialalgo.PhotoBook{Next: materialalgo.MaxPhotos + 1, Rev: 1, Photos: photos})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdateBook(ctx, did(testDomain), kbdoc.BookPatch{Book: kbdoc.BookPhotos, Revision: 0, Data: raw}); err != nil {
		t.Fatal(err)
	}

	_, err = svc.AddPhoto(ctx, testDomain, photoInput(photoUUID3, "d3", []byte("x")), false)
	if !errors.Is(err, docwriter.ErrPhotosFull) {
		t.Fatalf("want ErrPhotosFull, got %v", err)
	}
	if st.putAssetCalls != 0 {
		t.Fatalf("full book must not write assets, calls=%d", st.putAssetCalls)
	}
}

// TestC3bFixArtifactFullAndImageOrder covers P2 fix 4 for artifacts: a full book
// rejects before the image asset write, and an upsert that already has an image
// does not rewrite the deterministic asset.
func TestC3bFixArtifactFullAndImageOrder(t *testing.T) {
	ctx := context.Background()
	base := NewMemStore()
	st := &countingAssetStore{memKBStore: base}
	svc := newTestService(t, st)
	seedMeeting(t, ctx, svc, testDomain)
	png := tinyPNG(t)

	// Full artifact book seeded directly.
	arts := make([]materialalgo.StoredArtifact, materialalgo.MaxArtifacts)
	for i := range arts {
		arts[i] = materialalgo.StoredArtifact{N: i + 1, ID: materialalgo.ArtifactID(fmt.Sprintf("art-%d", i))}
	}
	raw, err := encodeTestBook(materialalgo.ArtifactBook{Next: materialalgo.MaxArtifacts + 1, Rev: 1, Artifacts: arts})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdateBook(ctx, did(testDomain), kbdoc.BookPatch{Book: kbdoc.BookArtifacts, Revision: 0, Data: raw}); err != nil {
		t.Fatal(err)
	}
	_, err = svc.AddArtifact(ctx, testDomain, docwriter.ArtifactInput{
		ID: "art-new", Kind: materialalgo.ArtifactImage, Source: materialalgo.ArtifactSourceChat,
		ImageData: png, Mime: materialalgo.MIMEPNG, Width: 2, Height: 2,
	})
	if !errors.Is(err, docwriter.ErrArtifactsFull) {
		t.Fatalf("want ErrArtifactsFull, got %v", err)
	}
	if st.putAssetCalls != 0 {
		t.Fatalf("full artifact book must not write assets, calls=%d", st.putAssetCalls)
	}

	// An image artifact already carrying an image: a repeated upsert with new
	// bytes must not call PutAsset (legacy keeps the first image).
	st2 := &countingAssetStore{memKBStore: NewMemStore()}
	svc2 := newTestService(t, st2)
	seedMeeting(t, ctx, svc2, testDomain)
	imgInput := docwriter.ArtifactInput{
		ID: "art-img", Kind: materialalgo.ArtifactImage, Source: materialalgo.ArtifactSourceMagicShare,
		ImageData: png, Mime: materialalgo.MIMEPNG, Width: 2, Height: 2,
	}
	if _, err := svc2.AddArtifact(ctx, testDomain, imgInput); err != nil {
		t.Fatal(err)
	}
	calls := st2.putAssetCalls
	imgInput.Content = "now with text"
	if _, err := svc2.AddArtifact(ctx, testDomain, imgInput); err != nil {
		t.Fatal(err)
	}
	if st2.putAssetCalls != calls {
		t.Fatalf("upsert of an artifact that already has an image must not rewrite the asset: +%d calls", st2.putAssetCalls-calls)
	}
}

// TestC3bFixAppendDayTitleClip covers P3 fix 5: AppendDay title follows legacy
// oneLine (whitespace fold + 200-rune clip with ellipsis).
func TestC3bFixAppendDayTitleClip(t *testing.T) {
	ctx := context.Background()
	st, svc := newMemService(t, docwriter.WithZone(shanghai(t)))
	seedDayCanonical(t, ctx, svc)

	long := "  第一行\t第二行\n" + strings.Repeat("字", 250)
	from := 4
	title := long
	if _, err := svc.AppendDay(ctx, docwriter.AppendDayRequest{
		ID:    dayID,
		Title: &title,
		Append: materialalgo.Append{
			Base: 1, Revision: 2, From: &from,
			Segments: []materialalgo.Segment{{Start: 90, End: 95, Text: "新句"}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	m := metaOf(t, st, dayID)
	if got := len([]rune(m.Title)); got != 201 {
		t.Fatalf("title runes = %d, want 201 (200 + ellipsis)", got)
	}
	if !strings.HasPrefix(m.Title, "第一行 第二行") || !strings.HasSuffix(m.Title, "…") {
		t.Fatalf("clipped title shape wrong: head=%q tail=%q", m.Title[:12], m.Title[len(m.Title)-12:])
	}
	// The newline is folded into a separator too: the head is
	// "第一行 第二行 字…" (8 non-字 runes), so 192 repeated runes fit before
	// the 200-rune clip and the ellipsis.
	if strings.Count(m.Title, "字") != 192 {
		t.Fatalf("clipped rune content unexpected: %d 字", strings.Count(m.Title, "字"))
	}
}
