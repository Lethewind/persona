package docwriter_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"testing"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	"github.com/nwverse/persona/server/extensions/recording/materialalgo"
)

const (
	photoUUID1 = "11111111-1111-4111-8111-111111111111"
	photoUUID2 = "22222222-2222-4222-8222-222222222222"
)

// tinyPNG returns a valid 2x2 PNG so artifact image validation/decode passes.
func tinyPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 255, G: 0, B: 0, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func photoInput(id string, digest string, data []byte) materialalgo.PhotoUpload {
	return materialalgo.PhotoUpload{
		ID:      materialalgo.PhotoID(id),
		At:      12.5,
		Mime:    materialalgo.MIMEPNG,
		Data:    data,
		Width:   3,
		Height:  4,
		Text:    "识别文字",
		Caption: "初始说明",
		Digest:  digest,
	}
}

func TestPhotoMultiRoundEquivalence(t *testing.T) {
	ctx := context.Background()
	st, svc := newMemService(t)
	seedMeeting(t, ctx, svc, testDomain)

	img := []byte("png-bytes-1")
	add, err := svc.AddPhoto(ctx, testDomain, photoInput(photoUUID1, "digest-1", img), false)
	if err != nil {
		t.Fatalf("AddPhoto: %v", err)
	}
	if add.N != 1 || !add.Created || !add.Changed || add.Revision != 1 {
		t.Fatalf("add outcome = %+v, want N1 created rev1", add)
	}

	book := bookOf[materialalgo.PhotoBook](t, st, testDomain, kbdoc.BookPhotos)
	if book.Next != 2 || book.Rev != 1 || len(book.Photos) != 1 {
		t.Fatalf("book after add = %+v", book)
	}
	p := book.Photos[0]
	if p.N != 1 || p.ID != materialalgo.PhotoID(photoUUID1) || p.Digest != "digest-1" ||
		p.Mime != materialalgo.MIMEPNG || p.Width != 3 || p.Height != 4 ||
		p.Text != "识别文字" || p.Caption != "初始说明" || p.Queued {
		t.Fatalf("stored photo mismatch: %+v", p)
	}
	if p.AddedAt.IsZero() {
		t.Fatal("AddedAt should be set")
	}
	// Asset is stored under the non-reserved dw- namespace with the bytes and hash.
	assetID := kbdoc.AssetID("dw-photo-" + photoUUID1)
	if got := st.assetData(did(testDomain), assetID); !bytes.Equal(got, img) {
		t.Fatalf("asset bytes mismatch: %q", got)
	}

	// Same id + same digest is an idempotent skip (no new revision).
	replay, err := svc.AddPhoto(ctx, testDomain, photoInput(photoUUID1, "digest-1", img), false)
	if err != nil {
		t.Fatal(err)
	}
	if replay.Created || replay.Changed || replay.Revision != 1 {
		t.Fatalf("replay = %+v, want unchanged rev1", replay)
	}

	// Same id + different digest is an op-id reuse conflict.
	if _, err := svc.AddPhoto(ctx, testDomain, photoInput(photoUUID1, "digest-2", img), false); !errors.Is(err, docwriter.ErrOpIDReused) {
		t.Fatalf("want ErrOpIDReused, got %v", err)
	}

	// Update caption/text/note.
	upd, err := svc.UpdatePhoto(ctx, testDomain, 1, docwriter.PhotoUpdate{Caption: "新说明", Text: "新文字", Note: "房间备注"})
	if err != nil {
		t.Fatal(err)
	}
	if !upd.Changed || upd.Revision != 2 {
		t.Fatalf("update = %+v, want changed rev2", upd)
	}
	book = bookOf[materialalgo.PhotoBook](t, st, testDomain, kbdoc.BookPhotos)
	if book.Photos[0].Caption != "新说明" || book.Photos[0].Text != "新文字" || book.Photos[0].Note != "房间备注" {
		t.Fatalf("update not persisted: %+v", book.Photos[0])
	}

	// No-op update.
	noop, err := svc.UpdatePhoto(ctx, testDomain, 1, docwriter.PhotoUpdate{Caption: "新说明", Text: "新文字", Note: "房间备注"})
	if err != nil || noop.Changed {
		t.Fatalf("noop update = %+v err=%v", noop, err)
	}

	// Add a second photo then delete the first.
	add2, err := svc.AddPhoto(ctx, testDomain, photoInput(photoUUID2, "digest-3", []byte("png-bytes-2")), true)
	if err != nil {
		t.Fatal(err)
	}
	if add2.N != 2 {
		t.Fatalf("second photo N = %d, want 2", add2.N)
	}
	del, err := svc.DeletePhoto(ctx, testDomain, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !del.Deleted || del.N != 1 || del.Revision != 4 {
		t.Fatalf("delete = %+v, want deleted rev4", del)
	}
	book = bookOf[materialalgo.PhotoBook](t, st, testDomain, kbdoc.BookPhotos)
	if len(book.Photos) != 1 || book.Photos[0].N != 2 {
		t.Fatalf("photos after delete = %+v", book.Photos)
	}
	if len(book.Deleted) != 1 || book.Deleted[0].N != 1 || book.Deleted[0].ID != materialalgo.PhotoID(photoUUID1) {
		t.Fatalf("deleted refs = %+v", book.Deleted)
	}
	// Next high-water never reuses 1 or 2.
	if book.Next != 3 {
		t.Fatalf("Next = %d, want 3", book.Next)
	}

	// Repeat delete is a no-op.
	again, err := svc.DeletePhoto(ctx, testDomain, 1)
	if err != nil || again.Deleted || again.Changed {
		t.Fatalf("repeat delete = %+v err=%v", again, err)
	}

	// Re-adding a deleted id is refused.
	if _, err := svc.AddPhoto(ctx, testDomain, photoInput(photoUUID1, "digest-1", img), false); !errors.Is(err, docwriter.ErrPhotoDeleted) {
		t.Fatalf("want ErrPhotoDeleted, got %v", err)
	}
}

func TestArtifactMultiRoundEquivalence(t *testing.T) {
	ctx := context.Background()
	st, svc := newMemService(t)
	seedMeeting(t, ctx, svc, testDomain)
	png := tinyPNG(t)

	add, err := svc.AddArtifact(ctx, testDomain, docwriter.ArtifactInput{
		ID:      "art-doc-1",
		Kind:    materialalgo.ArtifactDoc,
		Source:  materialalgo.ArtifactSourceChat,
		Title:   "需求文档",
		URL:     "https://example.com/doc",
		Content: "第一版内容",
		Sharer:  "张三",
	})
	if err != nil {
		t.Fatalf("AddArtifact: %v", err)
	}
	if add.N != 1 || !add.Created {
		t.Fatalf("add outcome = %+v", add)
	}
	book := bookOf[materialalgo.ArtifactBook](t, st, testDomain, kbdoc.BookArtifacts)
	if book.Next != 2 || book.Rev != 1 || len(book.Artifacts) != 1 {
		t.Fatalf("artifact book after add = %+v", book)
	}
	a := book.Artifacts[0]
	if a.N != 1 || a.Version != 1 || !a.RoomQueued || a.Title != "需求文档" || a.Content != "第一版内容" {
		t.Fatalf("stored artifact mismatch: %+v", a)
	}
	if a.LastRoomQueuedAt.IsZero() {
		t.Fatal("LastRoomQueuedAt should be set")
	}

	// Upsert same id with changed content -> version 2, material change.
	upd, err := svc.AddArtifact(ctx, testDomain, docwriter.ArtifactInput{
		ID:      "art-doc-1",
		Kind:    materialalgo.ArtifactDoc,
		Source:  materialalgo.ArtifactSourceChat,
		Title:   "需求文档",
		Content: "第二版内容",
	})
	if err != nil {
		t.Fatal(err)
	}
	if upd.N != 1 || upd.Created || !upd.Changed || !upd.Material {
		t.Fatalf("upsert outcome = %+v", upd)
	}
	book = bookOf[materialalgo.ArtifactBook](t, st, testDomain, kbdoc.BookArtifacts)
	if book.Artifacts[0].Version != 2 || book.Artifacts[0].Content != "第二版内容" {
		t.Fatalf("versioned artifact = %+v", book.Artifacts[0])
	}

	// Image artifact stores a validated image asset under dw-art-.
	imgAdd, err := svc.AddArtifact(ctx, testDomain, docwriter.ArtifactInput{
		ID:        "art-img-1",
		Kind:      materialalgo.ArtifactImage,
		Source:    materialalgo.ArtifactSourceMagicShare,
		ImageData: png,
		Mime:      materialalgo.MIMEPNG,
		Width:     2,
		Height:    2,
	})
	if err != nil {
		t.Fatalf("image artifact: %v", err)
	}
	if imgAdd.N != 2 || !imgAdd.Artifact.HasImage {
		t.Fatalf("image outcome = %+v", imgAdd)
	}
	assetID := kbdoc.AssetID("dw-art-" + artifactHashForTest("art-img-1"))
	if got := st.assetData(did(testDomain), assetID); len(got) == 0 {
		t.Fatal("artifact image asset missing")
	}
	// Metadata update that changes content bumps version; title-only does not.
	metaUpd, err := svc.UpdateArtifact(ctx, testDomain, 2, docwriter.ArtifactUpdate{Title: "图片标题"})
	if err != nil {
		t.Fatal(err)
	}
	if !metaUpd.Changed || metaUpd.Material {
		t.Fatalf("title update = %+v, want changed non-material", metaUpd)
	}
	contentUpd, err := svc.UpdateArtifact(ctx, testDomain, 1, docwriter.ArtifactUpdate{Content: "第三版"})
	if err != nil {
		t.Fatal(err)
	}
	if !contentUpd.Material {
		t.Fatal("content update must be material")
	}
	book = bookOf[materialalgo.ArtifactBook](t, st, testDomain, kbdoc.BookArtifacts)
	if book.Artifacts[0].Version != 3 {
		t.Fatalf("version after content update = %d, want 3", book.Artifacts[0].Version)
	}

	// Delete removes; a later update of the missing number is NotFound.
	if _, err := svc.DeleteArtifact(ctx, testDomain, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateArtifact(ctx, testDomain, 1, docwriter.ArtifactUpdate{Title: "x"}); !errors.Is(err, docwriter.ErrArtifactNotFound) {
		t.Fatalf("update deleted artifact want ErrArtifactNotFound, got %v", err)
	}
}

// TestMediaRejectNonMeetingAndBadInput verifies meeting-only gating and the
// strong validation sentinels.
func TestMediaRejectNonMeetingAndBadInput(t *testing.T) {
	ctx := context.Background()
	st, svc := newMemService(t)
	seedMeeting(t, ctx, svc, testDomain)

	// Bad photo id / mime / digest.
	bad := photoInput("not-a-uuid", "d", []byte("x"))
	if _, err := svc.AddPhoto(ctx, testDomain, bad, false); !errors.Is(err, materialalgo.ErrBadPhoto) {
		t.Fatalf("bad photo want ErrBadPhoto, got %v", err)
	}
	// Bad artifact kind.
	if _, err := svc.AddArtifact(ctx, testDomain, docwriter.ArtifactInput{ID: "x", Kind: "nope", Source: materialalgo.ArtifactSourceChat}); !errors.Is(err, materialalgo.ErrBadArtifact) {
		t.Fatalf("bad artifact want ErrBadArtifact, got %v", err)
	}
	// Unknown photo number.
	if _, err := svc.UpdatePhoto(ctx, testDomain, 99, docwriter.PhotoUpdate{Caption: "x"}); !errors.Is(err, docwriter.ErrPhotoNotFound) {
		t.Fatalf("update missing photo want ErrPhotoNotFound, got %v", err)
	}

	// A day record rejects media writes.
	dayID := "00000000-0000-4000-8000-000000000020"
	day := materialalgo.Upload{
		Revision: 1, StartedAt: dayStart(), Device: "phone", Kind: materialalgo.KindDay,
		Day: "2026-11-11", TZ: "Asia/Shanghai",
		Segments: []materialalgo.Segment{{Start: 0, End: 1, Text: "x"}},
	}
	if _, err := svc.PutRecording(ctx, docwriter.PutRecordingRequest{ID: docwriter.RecordID(dayID), Upload: day}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddPhoto(ctx, dayID, photoInput(photoUUID1, "d", []byte("x")), false); !errors.Is(err, docwriter.ErrNotMeeting) {
		t.Fatalf("day AddPhoto want ErrNotMeeting, got %v", err)
	}
	_ = st
}

// artifactHashForTest mirrors the writer's stable dw-art id suffix.
func artifactHashForTest(id string) string {
	return sha256Hex([]byte("artifact:" + id))[:40]
}

func TestPhotoBookJSONShape(t *testing.T) {
	ctx := context.Background()
	st, svc := newMemService(t)
	seedMeeting(t, ctx, svc, testDomain)
	if _, err := svc.AddPhoto(ctx, testDomain, photoInput(photoUUID1, "d", []byte("x")), false); err != nil {
		t.Fatal(err)
	}
	raw := st.bookBytes(did(testDomain), kbdoc.BookPhotos)
	var generic map[string]json.RawMessage
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"next", "rev", "photos"} {
		if _, ok := generic[key]; !ok {
			t.Errorf("photos.json missing %q", key)
		}
	}
}

func TestUpdatePhotoMissingRecordingAndOutcomeID(t *testing.T) {
	ctx := context.Background()
	_, svc := newMemService(t)

	missingID := "00000000-0000-4000-8000-000000000099"
	if _, err := svc.UpdatePhoto(ctx, missingID, 1, docwriter.PhotoUpdate{Caption: "updated"}); !errors.Is(err, docwriter.ErrNotFound) {
		t.Fatalf("UpdatePhoto on missing recording want ErrNotFound, got %v", err)
	}

	seedMeeting(t, ctx, svc, testDomain)
	if _, err := svc.AddPhoto(ctx, testDomain, photoInput(photoUUID1, "digest-id", []byte("png-bytes")), false); err != nil {
		t.Fatalf("AddPhoto: %v", err)
	}

	upd, err := svc.UpdatePhoto(ctx, testDomain, 1, docwriter.PhotoUpdate{Caption: "updated caption"})
	if err != nil {
		t.Fatalf("UpdatePhoto: %v", err)
	}
	if upd.ID != materialalgo.PhotoID(photoUUID1) {
		t.Fatalf("UpdatePhoto outcome ID = %q, want %q", upd.ID, photoUUID1)
	}

	noop, err := svc.UpdatePhoto(ctx, testDomain, 1, docwriter.PhotoUpdate{Caption: "updated caption"})
	if err != nil {
		t.Fatalf("noop UpdatePhoto: %v", err)
	}
	if noop.Changed || noop.ID != materialalgo.PhotoID(photoUUID1) {
		t.Fatalf("noop UpdatePhoto outcome = %+v, want Changed=false ID=%q", noop, photoUUID1)
	}
}
