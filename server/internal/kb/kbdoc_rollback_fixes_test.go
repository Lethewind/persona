package kb

// PR-C2a.1 regression tests for the four ma-review findings on PR #36480:
//
//  1. a failed CommitDomain rollback must not erase a concurrent independent
//     UpdateBook/PutAsset write (narrow group file set + recMu serialization);
//  2. a rollback that cannot restore every file keeps .kbdoc-commit-undo.json;
//  3. deleting DocRecap removes recap.json AND recap.md (never summary.md),
//     and the pair is restored together on rollback;
//  4. a delete-only commit that actually removed a file triggers SearchIndexPurge.
//
// The concurrency tests synchronize with goroutines and channels only and never
// block on a wall-clock delay.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// --- Finding 1: narrow snapshot set -----------------------------------------

func TestKBDocCommitTouchedFilesIsNarrow(t *testing.T) {
	summaryOnly := kbdoc.Commit{
		DomainID:     kbdoc.DomainID(recID),
		BaseRevision: 1,
		Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocSummary, Content: []byte("# s\n")}},
	}
	got := kbdocCommitTouchedFiles(summaryOnly, false)
	want := map[string]bool{"summary.md": true}
	if len(got) != len(want) {
		t.Fatalf("summary-only touched set = %v, want only summary.md", got)
	}
	for _, name := range got {
		if !want[name] {
			t.Fatalf("summary-only commit must not snapshot %q", name)
		}
	}

	// A core change snapshots the whole core triple.
	core := kbdocCommitTouchedFiles(kbdoc.Commit{
		Docs: []kbdoc.DocPart{{Kind: kbdoc.DocSegments, Content: kbdocSegmentsJSON("x")}},
	}, true)
	coreSet := map[string]bool{}
	for _, n := range core {
		coreSet[n] = true
	}
	for _, name := range []string{"meta.json", "segments.json", "transcript.md"} {
		if !coreSet[name] {
			t.Fatalf("coreChanged set %v missing %s", core, name)
		}
	}

	// A full commit lists exactly its declared pairs, books, manifest and log.
	full := kbdoc.Commit{
		DomainID:       kbdoc.DomainID(recID),
		BaseRevision:   1,
		IdempotencyKey: "k",
		Docs: []kbdoc.DocPart{
			{Kind: kbdoc.DocMinutes, Content: []byte(`{}`)},
			{Kind: kbdoc.DocRecap, Content: []byte(`{}`)},
		},
		DeleteDocs: []kbdoc.DocKind{kbdoc.DocSummary, kbdoc.DocRecap},
		ReplaceBooks: []kbdoc.BookPatch{
			{Book: kbdoc.BookPhotos, Revision: 0, Data: []byte(`{}`)},
			{Book: kbdoc.BookArtifacts, Revision: 0, Data: []byte(`{}`)},
		},
		Assets: []kbdoc.AssetPut{{ID: "a1", Kind: kbdoc.AssetFile, MIME: "application/octet-stream", Data: []byte("x")}},
	}
	set := map[string]bool{}
	for _, n := range kbdocCommitTouchedFiles(full, false) {
		set[n] = true
	}
	for _, name := range []string{
		"minutes.json", "minutes.md", "recap.json", "recap.md", "summary.md",
		photosFile, photosText, artifactsFile, artifactsText,
		kbdocAssetManifestName, kbdocIdempotencyFile,
	} {
		if !set[name] {
			t.Fatalf("full commit set missing %q: %v", name, set)
		}
	}
	// Meeting is not touched by this commit and must stay out of the snapshot.
	if set[meetingFile] {
		t.Fatalf("meeting.json must not be snapshotted by a non-meeting commit: %v", set)
	}
}

// A deterministic ordering check for Finding 1's narrow set: a group that only
// journals summary.md must not restore a photos book an independent writer
// replaced after the snapshot. The old unconditional full-set snapshot would
// roll photos back to its before-image and erase that write.
func TestKBDocNarrowGroupRollbackDoesNotClobberPostSnapshotWriter(t *testing.T) {
	e := kbdocTestEngine(t)
	c2aSeed(t, e)
	k := e.KBDoc()
	ctx := context.Background()

	empty0, _ := json.Marshal(photoBook{Next: 100, Rev: 0, Photos: []storedPhoto{}})
	if _, err := k.UpdateBook(ctx, kbdoc.DomainID(recID), kbdoc.BookPatch{
		Book: kbdoc.BookPhotos, Revision: 0, Data: empty0,
	}); err != nil {
		t.Fatal(err)
	}

	// The failing commit declares only summary.md.
	g, err := beginKBDocCommitGroup(e.Store, recID, []string{"summary.md"})
	if err != nil {
		t.Fatal(err)
	}

	// An independent photos writer lands AFTER the snapshot, exactly the window
	// the P1 finding describes.
	next1, _ := json.Marshal(photoBook{Next: 200, Rev: 1, Photos: []storedPhoto{}})
	if _, err := k.UpdateBook(ctx, kbdoc.DomainID(recID), kbdoc.BookPatch{
		Book: kbdoc.BookPhotos, Revision: 1, Data: next1,
	}); err != nil {
		t.Fatal(err)
	}

	if err := g.rollback(); err != nil {
		t.Fatalf("rollback: %v", err)
	}

	photoPatch, err := k.ReadBook(ctx, kbdoc.DomainID(recID), kbdoc.BookPhotos)
	if err != nil {
		t.Fatal(err)
	}
	var photos photoBook
	if err := json.Unmarshal(photoPatch.Data, &photos); err != nil {
		t.Fatal(err)
	}
	if photos.Next != 200 {
		t.Fatalf("post-snapshot photos write clobbered by rollback: Next=%d, want 200", photos.Next)
	}
	if got := c2aSummary(t, e); got != "# Old summary\n" {
		t.Fatalf("declared summary must still roll back, got %q", got)
	}
	if c2aJournalExists(t, e) {
		t.Fatal("clean rollback must remove the journal")
	}
}

// A failed CommitDomain rolling back must not erase writes that independent
// UpdateBook/PutAsset calls landed. recMu serializes the writers with the
// commit's snapshot/rollback; the narrow group set is the second guarantee.
// Repeated iterations and -race exercise both the invariant and lock hygiene.
func TestKBDocConcurrentRollbackPreservesIndependentWriters(t *testing.T) {
	for iteration := 0; iteration < 16; iteration++ {
		e := kbdocTestEngine(t)
		c2aSeed(t, e)
		k := e.KBDoc()
		ctx := context.Background()

		// The commit fails only when the idempotency record is written, after
		// the summary has landed; this drives the full rollback path.
		e.Store.recordingWrite = func(path string, data []byte) error {
			if strings.HasSuffix(path, kbdocIdempotencyFile) {
				return errors.New("injected idempotency failure")
			}
			return writeRecordingFile(path, data)
		}

		photoMarker := 1000 + iteration
		artMarker := 2000 + iteration
		assetID := kbdoc.AssetID(fmt.Sprintf("race-asset-%d", iteration))
		assetBytes := []byte(fmt.Sprintf("race-asset-bytes-%d", iteration))

		start := make(chan struct{})
		var wg sync.WaitGroup
		var (
			commitErr   error
			photoErr    error
			artifactErr error
			assetErr    error
			errMu       sync.Mutex
		)
		record := func(dst *error, err error) {
			errMu.Lock()
			*dst = err
			errMu.Unlock()
		}

		wg.Add(4)
		go func() {
			defer wg.Done()
			<-start
			_, err := k.CommitDomain(ctx, kbdoc.Commit{
				DomainID:       kbdoc.DomainID(recID),
				BaseRevision:   1,
				IdempotencyKey: fmt.Sprintf("race-commit-%d", iteration),
				Docs:           []kbdoc.DocPart{{Kind: kbdoc.DocSummary, Content: []byte("# raced summary\n")}},
			})
			record(&commitErr, err)
		}()
		go func() {
			defer wg.Done()
			<-start
			data, _ := json.Marshal(photoBook{Next: photoMarker, Rev: 0, Photos: []storedPhoto{}})
			_, err := k.UpdateBook(ctx, kbdoc.DomainID(recID), kbdoc.BookPatch{
				Book: kbdoc.BookPhotos, Revision: 0, Data: data,
			})
			record(&photoErr, err)
		}()
		go func() {
			defer wg.Done()
			<-start
			data, _ := json.Marshal(artifactBook{Next: artMarker, Rev: 0, Artifacts: []storedArtifact{}})
			_, err := k.UpdateBook(ctx, kbdoc.DomainID(recID), kbdoc.BookPatch{
				Book: kbdoc.BookArtifacts, Revision: 0, Data: data,
			})
			record(&artifactErr, err)
		}()
		go func() {
			defer wg.Done()
			<-start
			_, err := k.PutAsset(ctx, kbdoc.DomainID(recID), kbdoc.AssetPut{
				ID: assetID, Kind: kbdoc.AssetFile, MIME: "application/octet-stream", Data: assetBytes,
			})
			record(&assetErr, err)
		}()
		close(start)
		wg.Wait()
		e.Store.recordingWrite = nil

		if commitErr == nil {
			t.Fatalf("iteration %d: expected the injected commit failure", iteration)
		}
		if photoErr != nil {
			t.Fatalf("iteration %d: independent photos UpdateBook failed: %v", iteration, photoErr)
		}
		if artifactErr != nil {
			t.Fatalf("iteration %d: independent artifacts UpdateBook failed: %v", iteration, artifactErr)
		}
		if assetErr != nil {
			t.Fatalf("iteration %d: independent PutAsset failed: %v", iteration, assetErr)
		}

		// The failed commit rolled its own summary back.
		if got := c2aSummary(t, e); got != "# Old summary\n" {
			t.Fatalf("iteration %d: commit summary not rolled back: %q", iteration, got)
		}
		if c2aJournalExists(t, e) {
			t.Fatalf("iteration %d: journal should be removed after a clean rollback", iteration)
		}

		// Every independent successful write must survive the rollback.
		photoPatch, err := k.ReadBook(ctx, kbdoc.DomainID(recID), kbdoc.BookPhotos)
		if err != nil {
			t.Fatalf("iteration %d: read photos after race: %v", iteration, err)
		}
		var photos photoBook
		if err := json.Unmarshal(photoPatch.Data, &photos); err != nil {
			t.Fatal(err)
		}
		if photos.Next != photoMarker {
			t.Fatalf("iteration %d: photos Next=%d, want independent marker %d (write was clobbered)", iteration, photos.Next, photoMarker)
		}

		artPatch, err := k.ReadBook(ctx, kbdoc.DomainID(recID), kbdoc.BookArtifacts)
		if err != nil {
			t.Fatalf("iteration %d: read artifacts after race: %v", iteration, err)
		}
		var artifacts artifactBook
		if err := json.Unmarshal(artPatch.Data, &artifacts); err != nil {
			t.Fatal(err)
		}
		if artifacts.Next != artMarker {
			t.Fatalf("iteration %d: artifacts Next=%d, want marker %d (write was clobbered)", iteration, artifacts.Next, artMarker)
		}

		chunk, err := k.GetAsset(ctx, kbdoc.DomainID(recID), assetID, 0, 1<<20)
		if err != nil {
			t.Fatalf("iteration %d: independent asset missing after rollback: %v", iteration, err)
		}
		if string(chunk.Data) != string(assetBytes) {
			t.Fatalf("iteration %d: asset bytes = %q, want %q", iteration, chunk.Data, assetBytes)
		}
	}
}

// --- Finding 2: keep the journal when rollback restore fails ----------------

func TestKBDocRollbackRestoreFailureKeepsJournalAndRecovers(t *testing.T) {
	e := kbdocTestEngine(t)
	c2aSeed(t, e)
	st := e.Store
	k := e.KBDoc()
	ctx := context.Background()

	// The summary write lands, then the idempotency write fails, triggering
	// rollback. The rollback restore itself fails for every file, so the
	// journal must survive.
	e.Store.recordingWrite = func(path string, data []byte) error {
		if strings.HasSuffix(path, kbdocIdempotencyFile) {
			return errors.New("injected idempotency failure")
		}
		return writeRecordingFile(path, data)
	}
	e.Store.kbdocRollbackWrite = func(string, []byte) error {
		return errors.New("injected rollback restore failure")
	}

	_, err := k.CommitDomain(ctx, kbdoc.Commit{
		DomainID:       kbdoc.DomainID(recID),
		BaseRevision:   1,
		IdempotencyKey: "rollback-fault-key",
		Docs:           []kbdoc.DocPart{{Kind: kbdoc.DocSummary, Content: []byte("# New summary\n")}},
	})
	if err == nil {
		t.Fatal("expected the injected commit failure")
	}
	if !c2aJournalExists(t, e) {
		t.Fatal("rollback restore failure must retain .kbdoc-commit-undo.json")
	}
	// The forward summary write is still on disk because the restore failed.
	if got := c2aSummary(t, e); got != "# New summary\n" {
		t.Fatalf("summary should remain partially applied, got %q", got)
	}

	// Clear the fault and reopen the Store: recovery must restore the before
	// image and remove the journal.
	e.Store.recordingWrite = nil
	e.Store.kbdocRollbackWrite = nil
	reopened, err := NewStore(st.Dir)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	if got := func() string {
		raw, rerr := os.ReadFile(reopened.Path(KindRecording, recID, "summary.md"))
		if rerr != nil {
			return ""
		}
		return string(raw)
	}(); got != "# Old summary\n" {
		t.Fatalf("recovery summary = %q, want before-image", got)
	}
	if _, err := os.Stat(reopened.Path(KindRecording, recID, kbdocCommitJournalFile)); !os.IsNotExist(err) {
		t.Fatal("recovery must remove the retained journal")
	}

	// A fresh use case over the recovered store accepts a normal commit.
	k2 := (&Engine{Store: reopened, Logf: func(string, ...any) {}}).KBDoc()
	if _, err := k2.CommitDomain(ctx, kbdoc.Commit{
		DomainID:     kbdoc.DomainID(recID),
		BaseRevision: 1,
		Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocSummary, Content: []byte("# Recovered again\n")}},
	}); err != nil {
		t.Fatalf("commit after journal recovery: %v", err)
	}
}

// --- Finding 3: DocRecap deletes recap.md too ------------------------------

func TestKBDocDeleteRecapRemovesMarkdownButKeepsSummary(t *testing.T) {
	e := kbdocTestEngine(t)
	c2aSeed(t, e)
	st := e.Store
	if err := os.WriteFile(st.Path(KindRecording, recID, "recap.json"), []byte(`{"summary":"day recap"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(st.Path(KindRecording, recID, "recap.md"), []byte("# Day recap\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	files, ok := kbdocDeleteFiles(kbdoc.DocRecap)
	if !ok || len(files) != 2 || files[0] != "recap.json" || files[1] != "recap.md" {
		t.Fatalf("kbdocDeleteFiles(DocRecap) = %v, %v; want [recap.json recap.md]", files, ok)
	}

	k := e.KBDoc()
	if _, err := k.CommitDomain(context.Background(), kbdoc.Commit{
		DomainID:     kbdoc.DomainID(recID),
		BaseRevision: 1,
		DeleteDocs:   []kbdoc.DocKind{kbdoc.DocRecap},
	}); err != nil {
		t.Fatalf("delete recap: %v", err)
	}
	for _, name := range []string{"recap.json", "recap.md"} {
		if _, err := os.Stat(st.Path(KindRecording, recID, name)); !os.IsNotExist(err) {
			t.Fatalf("%s must be removed after DocRecap delete, stat=%v", name, err)
		}
	}
	if got := c2aSummary(t, e); got != "# Old summary\n" {
		t.Fatalf("summary.md must not be touched by DocRecap delete, got %q", got)
	}
}

// A later failure after the recap pair is deleted restores both files.
func TestKBDocRecapDeleteRollbackRestoresJSONAndMarkdown(t *testing.T) {
	e := kbdocTestEngine(t)
	c2aSeed(t, e)
	st := e.Store
	jsonBytes := []byte(`{"summary":"recap before"}` + "\n")
	mdBytes := []byte("# Recap before\n")
	if err := os.WriteFile(st.Path(KindRecording, recID, "recap.json"), jsonBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(st.Path(KindRecording, recID, "recap.md"), mdBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	e.Store.recordingWrite = func(path string, data []byte) error {
		if strings.HasSuffix(path, kbdocIdempotencyFile) {
			return errors.New("injected idempotency failure")
		}
		return writeRecordingFile(path, data)
	}
	_, err := e.KBDoc().CommitDomain(context.Background(), kbdoc.Commit{
		DomainID:       kbdoc.DomainID(recID),
		BaseRevision:   1,
		IdempotencyKey: "recap-delete-rb",
		DeleteDocs:     []kbdoc.DocKind{kbdoc.DocRecap},
	})
	if err == nil {
		t.Fatal("expected injected failure")
	}
	e.Store.recordingWrite = nil

	for name, want := range map[string][]byte{"recap.json": jsonBytes, "recap.md": mdBytes} {
		got, rerr := os.ReadFile(st.Path(KindRecording, recID, name))
		if rerr != nil {
			t.Fatalf("%s must be restored by rollback: %v", name, rerr)
		}
		if string(got) != string(want) {
			t.Fatalf("%s restored = %q, want %q", name, got, want)
		}
	}
	if c2aJournalExists(t, e) {
		t.Fatal("successful rollback must remove the journal")
	}
}

// --- Finding 4: delete-only commits purge the search index ------------------

func TestKBDocDeleteOnlyCommitPurgesSearch(t *testing.T) {
	cases := []struct {
		kind  kbdoc.DocKind
		files []string
	}{
		{kbdoc.DocSummary, []string{"summary.md"}},
		{kbdoc.DocMinutes, []string{"minutes.json", "minutes.md"}},
		{kbdoc.DocRecap, []string{"recap.json", "recap.md"}},
	}
	for _, tc := range cases {
		t.Run(string(tc.kind), func(t *testing.T) {
			e := kbdocTestEngine(t)
			c2aSeed(t, e)
			st := e.Store
			for _, name := range tc.files {
				if err := os.WriteFile(st.Path(KindRecording, recID, name), []byte("content for "+name+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			st.search.purge.Store(false)

			if _, err := e.KBDoc().CommitDomain(context.Background(), kbdoc.Commit{
				DomainID:     kbdoc.DomainID(recID),
				BaseRevision: 1,
				DeleteDocs:   []kbdoc.DocKind{tc.kind},
			}); err != nil {
				t.Fatalf("delete %s: %v", tc.kind, err)
			}
			if !st.search.purge.Load() {
				t.Fatalf("delete-only %s commit must request SearchIndexPurge", tc.kind)
			}
		})
	}

	// Deleting an already-absent file removes nothing and must not purge.
	e := kbdocTestEngine(t)
	c2aSeed(t, e)
	st := e.Store
	st.search.purge.Store(false)
	if _, err := e.KBDoc().CommitDomain(context.Background(), kbdoc.Commit{
		DomainID:     kbdoc.DomainID(recID),
		BaseRevision: 1,
		DeleteDocs:   []kbdoc.DocKind{kbdoc.DocSummary},
	}); err != nil {
		t.Fatal(err)
	}
	if !st.search.purge.Load() {
		t.Fatal("first summary delete should purge")
	}
	st.search.purge.Store(false)
	if _, err := e.KBDoc().CommitDomain(context.Background(), kbdoc.Commit{
		DomainID:     kbdoc.DomainID(recID),
		BaseRevision: 1,
		DeleteDocs:   []kbdoc.DocKind{kbdoc.DocSummary},
	}); err != nil {
		t.Fatalf("idempotent absent delete: %v", err)
	}
	if st.search.purge.Load() {
		t.Fatal("a delete that removed no file must not request a purge")
	}
}
