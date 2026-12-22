package kb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// When CommitDomain fails and rollback restore also fails, .kbdoc-commit-undo.json
// remains on disk as the durability voucher. Every reader (ReadSnapshot, ReadPart,
// ReadBook, GetAsset, Store.Recording, recordingSearchView) must overlay that journal
// and return the pre-commit state instead of rejected partial bytes.
func TestKBDocFailedRollbackJournalOverlaysReaders(t *testing.T) {
	e := kbdocTestEngine(t)
	c2aSeed(t, e)
	st := e.Store
	k := e.KBDoc()
	ctx := context.Background()
	id := kbdoc.DomainID(recID)

	oldPhotos, _ := json.Marshal(photoBook{Next: 100, Rev: 0, Photos: []storedPhoto{}})
	if _, err := k.UpdateBook(ctx, id, kbdoc.BookPatch{
		Book: kbdoc.BookPhotos, Revision: 0, Data: oldPhotos,
	}); err != nil {
		t.Fatalf("seed photos: %v", err)
	}
	if _, err := k.PutAsset(ctx, id, kbdoc.AssetPut{
		ID: "asset-old", Kind: kbdoc.AssetFile, MIME: "application/octet-stream", Data: []byte("old-bytes"),
	}); err != nil {
		t.Fatalf("seed asset: %v", err)
	}

	st.recordingWrite = func(path string, data []byte) error {
		if strings.HasSuffix(path, kbdocIdempotencyFile) {
			return errors.New("injected idempotency failure")
		}
		return writeRecordingFile(path, data)
	}
	st.kbdocRollbackWrite = func(string, []byte) error {
		return errors.New("injected rollback restore failure")
	}

	newPhotos, _ := json.Marshal(photoBook{Next: 200, Rev: 1, Photos: []storedPhoto{}})
	_, err := k.CommitDomain(ctx, kbdoc.Commit{
		DomainID:       id,
		BaseRevision:   1,
		IdempotencyKey: "failed-rb-overlay",
		Docs: []kbdoc.DocPart{
			{Kind: kbdoc.DocSegments, Content: kbdocSegmentsJSON("rejected rev2 line")},
			{Kind: kbdoc.DocSummary, Content: []byte("# Rejected summary\n")},
		},
		ReplaceBooks: []kbdoc.BookPatch{
			{Book: kbdoc.BookPhotos, Revision: 1, Data: newPhotos},
		},
		Assets: []kbdoc.AssetPut{
			{ID: "asset-new", Kind: kbdoc.AssetFile, MIME: "application/octet-stream", Data: []byte("rejected-bytes")},
		},
	})
	st.recordingWrite = nil
	st.kbdocRollbackWrite = nil
	if err == nil {
		t.Fatal("expected injected commit failure")
	}
	if !c2aJournalExists(t, e) {
		t.Fatal("expected .kbdoc-commit-undo.json to stay on disk after failed rollback")
	}

	// ReadSnapshot must serve the pre-commit state across meta, parts, books, and assets.
	snap, err := k.ReadSnapshot(ctx, id, kbdoc.DocSegments, kbdoc.DocSummary)
	if err != nil {
		t.Fatalf("ReadSnapshot: %v", err)
	}
	if snap.Revision != 1 {
		t.Fatalf("ReadSnapshot revision = %d, want 1", snap.Revision)
	}
	for _, p := range snap.Parts {
		switch p.Kind {
		case kbdoc.DocSummary:
			if string(p.Content) != "# Old summary\n" {
				t.Fatalf("ReadSnapshot summary = %q, want before-image", p.Content)
			}
		case kbdoc.DocSegments:
			if strings.Contains(string(p.Content), "rejected rev2 line") {
				t.Fatalf("ReadSnapshot segments leaked rejected commit: %s", p.Content)
			}
		}
	}
	for _, b := range snap.Books {
		if b.Book == kbdoc.BookPhotos {
			var pb photoBook
			if err := json.Unmarshal(b.Data, &pb); err != nil {
				t.Fatal(err)
			}
			if pb.Next != 100 || b.Revision != 1 {
				t.Fatalf("ReadSnapshot photos = Next:%d Rev:%d, want Next:100 Rev:1", pb.Next, b.Revision)
			}
		}
	}
	for _, a := range snap.Assets {
		if a.ID == "asset-new" {
			t.Fatalf("ReadSnapshot assets leaked rejected asset %q", a.ID)
		}
	}

	// ReadPart must serve the before-image and rev 1.
	summaryPart, err := k.ReadPart(ctx, id, kbdoc.DocSummary)
	if err != nil {
		t.Fatalf("ReadPart(summary): %v", err)
	}
	if summaryPart.Revision != 1 || string(summaryPart.Content) != "# Old summary\n" {
		t.Fatalf("ReadPart(summary) = rev %d %q, want rev 1 before-image", summaryPart.Revision, summaryPart.Content)
	}

	// ReadBook must serve the before-image photos book.
	photoPatch, err := k.ReadBook(ctx, id, kbdoc.BookPhotos)
	if err != nil {
		t.Fatalf("ReadBook(photos): %v", err)
	}
	var pb photoBook
	if err := json.Unmarshal(photoPatch.Data, &pb); err != nil {
		t.Fatal(err)
	}
	if pb.Next != 100 || photoPatch.Revision != 1 {
		t.Fatalf("ReadBook(photos) = Next:%d Rev:%d, want Next:100 Rev:1", pb.Next, photoPatch.Revision)
	}

	// GetAsset must reject the uncommitted asset and still serve the pre-existing asset.
	if _, err := k.GetAsset(ctx, id, "asset-new", 0, 1024); kbdoc.ErrorCodeOf(err) != kbdoc.CodeNotFound {
		t.Fatalf("GetAsset(asset-new) = %v, want CodeNotFound", err)
	}
	if chunk, err := k.GetAsset(ctx, id, "asset-old", 0, 1024); err != nil || string(chunk.Data) != "old-bytes" {
		t.Fatalf("GetAsset(asset-old) = %q, %v; want old-bytes", chunk.Data, err)
	}

	// Store.Recording and recordingSearchView must also overlay the retained journal.
	rec, ok := st.Recording(recID)
	if !ok || rec.Revision != 1 {
		t.Fatalf("Store.Recording = ok:%v rev:%v, want rev 1", ok, rec)
	}
	view := st.recordingSearchView()[recID]
	if strings.Contains(string(view["transcript.md"]), "rejected rev2 line") {
		t.Fatalf("recordingSearchView leaked rejected transcript: %s", view["transcript.md"])
	}
}

// Concurrent non-recMu readers (ReadPart, Store.Recording, recordingSearchView)
// must not observe partial uncommitted writes while CommitDomain is in flight
// across multiple recFilesMu acquisitions.
func TestKBDocInFlightCommitDoesNotLeakUncommittedWrites(t *testing.T) {
	e := kbdocTestEngine(t)
	c2aSeed(t, e)
	st := e.Store
	k := e.KBDoc()
	ctx := context.Background()
	id := kbdoc.DomainID(recID)

	st.recordingWrite = func(path string, data []byte) error {
		if strings.HasSuffix(path, kbdocIdempotencyFile) {
			return errors.New("abort commit before journal finish")
		}
		return writeRecordingFile(path, data)
	}
	defer func() { st.recordingWrite = nil }()

	stop := make(chan struct{})
	errCh := make(chan error, 8)
	var wg sync.WaitGroup

	wg.Add(2)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			summaryPart, err := k.ReadPart(ctx, id, kbdoc.DocSummary)
			if err != nil {
				errCh <- fmt.Errorf("ReadPart(summary) while in flight: %w", err)
				return
			}
			if summaryPart.Revision != 1 || string(summaryPart.Content) != "# Old summary\n" {
				errCh <- fmt.Errorf("ReadPart(summary) leaked uncommitted commit: rev=%d content=%q", summaryPart.Revision, summaryPart.Content)
				return
			}
			rec, ok := st.Recording(recID)
			if !ok || rec.Revision != 1 {
				errCh <- fmt.Errorf("Store.Recording leaked uncommitted commit: ok=%v rev=%v", ok, rec)
				return
			}
			view := st.recordingSearchView()[recID]
			if strings.Contains(string(view["transcript.md"]), "uncommitted rev2 line") {
				errCh <- fmt.Errorf("recordingSearchView leaked uncommitted transcript: %s", view["transcript.md"])
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			_, err := k.CommitDomain(ctx, kbdoc.Commit{
				DomainID:       id,
				BaseRevision:   1,
				IdempotencyKey: fmt.Sprintf("in-flight-isolation-%d", i),
				Docs: []kbdoc.DocPart{
					{Kind: kbdoc.DocSegments, Content: kbdocSegmentsJSON("uncommitted rev2 line")},
					{Kind: kbdoc.DocSummary, Content: []byte("# Uncommitted summary\n")},
				},
			})
			if err == nil {
				errCh <- errors.New("expected injected abort error")
				break
			}
		}
		close(stop)
	}()

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

// When .recording-undo.json is retained on disk, it only journals the core triple
// (meta.json, segments.json, transcript.md). Reading untouched auxiliary parts
// (such as summary.md) must still return the file on disk rather than CodeNotFound.
func TestRecordingUndoOverlayPreservesUntouchedAuxiliaryParts(t *testing.T) {
	e := kbdocTestEngine(t)
	c2aSeed(t, e)
	st := e.Store
	k := e.KBDoc()
	ctx := context.Background()
	id := kbdoc.DomainID(recID)

	before, err := st.recordingDiskSnapshot(recID)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	undoRaw, err := json.Marshal(recordingUndo{Version: 1, ID: recID, Files: before})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(st.Path(KindRecording, recID, recordingJournal), undoRaw, 0o600); err != nil {
		t.Fatal(err)
	}

	part, err := k.ReadPart(ctx, id, kbdoc.DocSummary)
	if err != nil {
		t.Fatalf("ReadPart(summary) with .recording-undo.json present: %v", err)
	}
	if string(part.Content) != "# Old summary\n" {
		t.Fatalf("ReadPart(summary) = %q, want # Old summary", part.Content)
	}

	snap, err := k.ReadSnapshot(ctx, id, kbdoc.DocSegments, kbdoc.DocSummary)
	if err != nil {
		t.Fatalf("ReadSnapshot with .recording-undo.json present: %v", err)
	}
	foundSummary := false
	for _, p := range snap.Parts {
		if p.Kind == kbdoc.DocSummary && string(p.Content) == "# Old summary\n" {
			foundSummary = true
		}
	}
	if !foundSummary {
		t.Fatalf("ReadSnapshot dropped untouched summary.md while .recording-undo.json was present: %+v", snap.Parts)
	}
}

// ReadPart must read meta.json and the requested part under a single recFilesMu
// read lock so Revision and Content always come from the same committed revision.
func TestKBDocReadPartAtomicRevisionAndContent(t *testing.T) {
	e := kbdocTestEngine(t)
	c2aSeed(t, e)
	st := e.Store
	k := e.KBDoc()
	ctx := context.Background()
	id := kbdoc.DomainID(recID)

	// Deterministic split-lock check: if ReadPart enters recordingReadWait a second
	// time between reading meta.json and reading segments.json, advance the domain
	// to revision 2 right in that gap. A single-lock ReadPart enters once and never
	// returns a torn (Rev 1, rev2-text) pair.
	var calls atomic.Int32
	st.recordingReadWait = func() {
		if calls.Add(1) == 2 {
			st.recordingReadWait = nil
			if _, err := k.CommitDomain(ctx, kbdoc.Commit{
				DomainID:     id,
				BaseRevision: 1,
				Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocSegments, Content: kbdocSegmentsJSON("rev2-marker")}},
			}); err != nil {
				t.Errorf("concurrent CommitDomain in split-lock window: %v", err)
			}
		}
	}
	part, err := k.ReadPart(ctx, id, kbdoc.DocSegments)
	st.recordingReadWait = nil
	if err != nil {
		t.Fatalf("ReadPart(segments): %v", err)
	}
	hasRev2 := strings.Contains(string(part.Content), "rev2-marker")
	if (part.Revision == 1 && hasRev2) || (part.Revision == 2 && !hasRev2) {
		t.Fatalf("ReadPart returned torn pair: Revision=%d Content=%s", part.Revision, part.Content)
	}

	// Concurrent stress test under -race: every ReadPart(DocSegments) must pair
	// Revision N exclusively with content marker "rev-N".
	e2 := kbdocTestEngine(t)
	kbdocSeed(t, e2, recID, c2aTime(), "rev-1")
	k2 := e2.KBDoc()

	const updates = 25
	var wg sync.WaitGroup
	stop := make(chan struct{})
	errCh := make(chan error, 8)

	wg.Add(2)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			p, rerr := k2.ReadPart(ctx, id, kbdoc.DocSegments)
			if rerr != nil {
				errCh <- fmt.Errorf("ReadPart: %w", rerr)
				return
			}
			want := fmt.Sprintf("rev-%d", p.Revision)
			if !strings.Contains(string(p.Content), want) {
				errCh <- fmt.Errorf("torn ReadPart: Revision=%d missing %q in %s", p.Revision, want, p.Content)
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for rev := int64(1); rev <= updates; rev++ {
			marker := fmt.Sprintf("rev-%d", rev+1)
			if _, cerr := k2.CommitDomain(ctx, kbdoc.Commit{
				DomainID:     id,
				BaseRevision: rev,
				Docs: []kbdoc.DocPart{
					{Kind: kbdoc.DocSegments, Content: kbdocSegmentsJSON(marker)},
					{Kind: kbdoc.DocSummary, Content: []byte("# " + marker + "\n")},
				},
			}); cerr != nil {
				errCh <- fmt.Errorf("CommitDomain rev %d: %w", rev, cerr)
				return
			}
		}
		close(stop)
	}()

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}
