package kb

// PR-C2a Commit 2: commit-group atomicity, durable idempotent replay and the
// revision-consistent ReadSnapshot. Every concurrency test uses goroutines and
// channels only; there is no time.Sleep anywhere in this file.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
)

const c2aAt = "2026-12-21T10:00:00Z"

func c2aTime() time.Time {
	t, err := time.Parse(time.RFC3339, c2aAt)
	if err != nil {
		panic(err)
	}
	return t
}

// c2aSeed creates a revision-1 domain with an old summary so rollback has a
// before-image to restore.
func c2aSeed(t *testing.T, e *Engine) {
	t.Helper()
	kbdocSeed(t, e, recID, c2aTime(), "first line")
	if err := os.WriteFile(e.Store.Path(KindRecording, recID, "summary.md"), []byte("# Old summary\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func c2aSummary(t *testing.T, e *Engine) string {
	t.Helper()
	raw, err := os.ReadFile(e.Store.Path(KindRecording, recID, "summary.md"))
	if err != nil {
		t.Fatalf("read summary: %v", err)
	}
	return string(raw)
}

func c2aJournalExists(t *testing.T, e *Engine) bool {
	t.Helper()
	_, err := os.Stat(e.Store.Path(KindRecording, recID, kbdocCommitJournalFile))
	return err == nil
}

// A write failure after the core revision was bumped rolls the whole group
// back: meta/segments/transcript return to revision 1 and the auxiliary part
// returns to its before-image. The next CAS commit at base 1 still succeeds,
// proving the failed commit did not advance the revision.
func TestKBDocCommitGroupPartialWriteRollback(t *testing.T) {
	e := kbdocTestEngine(t)
	c2aSeed(t, e)
	k := e.KBDoc()
	ctx := context.Background()

	e.Store.recordingWrite = func(path string, data []byte) error {
		if strings.HasSuffix(path, "summary.md") {
			return errors.New("injected summary write failure")
		}
		return writeRecordingFile(path, data)
	}
	_, err := k.CommitDomain(ctx, kbdoc.Commit{
		DomainID:     kbdoc.DomainID(recID),
		BaseRevision: 1,
		Docs: []kbdoc.DocPart{
			{Kind: kbdoc.DocSegments, Content: kbdocSegmentsJSON("revised line after failure")},
			{Kind: kbdoc.DocSummary, Content: []byte("# New summary\n")},
		},
	})
	if err == nil {
		t.Fatal("expected injected write failure")
	}
	e.Store.recordingWrite = nil

	r, ok := e.Store.Recording(recID)
	if !ok {
		t.Fatal("domain missing after rollback")
	}
	if r.Revision != 1 {
		t.Fatalf("revision after rollback = %d, want 1", r.Revision)
	}
	if got := c2aSummary(t, e); got != "# Old summary\n" {
		t.Fatalf("summary after rollback = %q, want old bytes", got)
	}
	if c2aJournalExists(t, e) {
		t.Fatal("commit journal left behind after in-process rollback")
	}
	if _, err := os.Stat(e.Store.Path(KindRecording, recID, kbdocIdempotencyFile)); !os.IsNotExist(err) {
		t.Fatalf("idempotency file should be absent after rollback, stat err=%v", err)
	}

	// The retried commit at the unchanged base succeeds and reaches revision 2.
	receipt, err := k.CommitDomain(ctx, kbdoc.Commit{
		DomainID:     kbdoc.DomainID(recID),
		BaseRevision: 1,
		Docs: []kbdoc.DocPart{
			{Kind: kbdoc.DocSegments, Content: kbdocSegmentsJSON("revised line after recovery")},
			{Kind: kbdoc.DocSummary, Content: []byte("# Recovered summary\n")},
		},
	})
	if err != nil {
		t.Fatalf("retry after rollback: %v", err)
	}
	if receipt.Revision != 2 {
		t.Fatalf("retry revision = %d, want 2", receipt.Revision)
	}
}

// A failure after a DeleteDocs removal (here the durable idempotency record
// write) restores the deleted file from the journal before-image.
func TestKBDocCommitGroupDeleteRollback(t *testing.T) {
	e := kbdocTestEngine(t)
	c2aSeed(t, e)
	k := e.KBDoc()
	ctx := context.Background()

	e.Store.recordingWrite = func(path string, data []byte) error {
		if strings.HasSuffix(path, kbdocIdempotencyFile) {
			return errors.New("injected idempotency write failure")
		}
		return writeRecordingFile(path, data)
	}
	_, err := k.CommitDomain(ctx, kbdoc.Commit{
		DomainID:       kbdoc.DomainID(recID),
		BaseRevision:   1,
		IdempotencyKey: "delete-rollback-key",
		DeleteDocs:     []kbdoc.DocKind{kbdoc.DocSummary},
	})
	if err == nil {
		t.Fatal("expected injected idempotency failure")
	}
	e.Store.recordingWrite = nil

	if got := c2aSummary(t, e); got != "# Old summary\n" {
		t.Fatalf("deleted summary not restored: %q", got)
	}
	if c2aJournalExists(t, e) {
		t.Fatal("journal left after rollback")
	}

	// The failed attempt left no idempotency record; the same-key retry runs
	// the deletion and succeeds.
	receipt, err := k.CommitDomain(ctx, kbdoc.Commit{
		DomainID:       kbdoc.DomainID(recID),
		BaseRevision:   1,
		IdempotencyKey: "delete-rollback-key",
		DeleteDocs:     []kbdoc.DocKind{kbdoc.DocSummary},
	})
	if err != nil {
		t.Fatalf("same-key retry after rolled-back failure: %v", err)
	}
	if receipt.Unchanged {
		t.Fatal("successful deletion must report changed")
	}
	if _, err := os.Stat(e.Store.Path(KindRecording, recID, "summary.md")); !os.IsNotExist(err) {
		t.Fatal("summary should be deleted after successful retry")
	}
}

// A crashed process leaves the group journal on disk; reopening the Store
// recovers the before-image before any reader can see the partial group.
func TestKBDocCommitGroupCrashRecoveryOnReopen(t *testing.T) {
	e := kbdocTestEngine(t)
	c2aSeed(t, e)
	st := e.Store

	group, err := beginKBDocCommitGroup(st, recID, []string{"summary.md", "minutes.json"})
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a crash mid-group: summary replaced, then the process dies
	// before the journal is removed.
	if err := writeRecordingFile(st.path(KindRecording, recID, "summary.md"), []byte("# Partial new summary\n")); err != nil {
		t.Fatal(err)
	}
	if err := writeRecordingFile(st.path(KindRecording, recID, "minutes.json"), []byte(`{"title":"partial"}`)); err != nil {
		t.Fatal(err)
	}
	if group.undo.ID != recID || len(group.undo.Files) == 0 {
		t.Fatal("journal snapshot malformed")
	}

	reopened, err := NewStore(st.Dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if got := func() string {
		raw, err := os.ReadFile(reopened.Path(KindRecording, recID, "summary.md"))
		if err != nil {
			return ""
		}
		return string(raw)
	}(); got != "# Old summary\n" {
		t.Fatalf("recovery summary = %q, want before-image", got)
	}
	if _, err := os.Stat(reopened.Path(KindRecording, recID, "minutes.json")); !os.IsNotExist(err) {
		t.Fatal("minutes.json created by the partial group must be removed by recovery")
	}
	if _, err := os.Stat(reopened.Path(KindRecording, recID, kbdocCommitJournalFile)); !os.IsNotExist(err) {
		t.Fatal("recovery must remove the journal")
	}
	r, ok := reopened.Recording(recID)
	if !ok || r.Revision != 1 {
		t.Fatalf("recovered record ok=%v revision=%d, want rev 1", ok, r.Revision)
	}
}

// The same key plus the identical request returns the original receipt even
// after later commits advanced the base revision; a different payload under
// the same key is a conflict.
func TestKBDocIdempotencyReplayAndConflict(t *testing.T) {
	e := kbdocTestEngine(t)
	c2aSeed(t, e)
	k := e.KBDoc()
	ctx := context.Background()

	create := kbdoc.Commit{
		DomainID:       kbdoc.DomainID(recID),
		BaseRevision:   1,
		IdempotencyKey: "idem-1",
		Docs:           []kbdoc.DocPart{{Kind: kbdoc.DocSummary, Content: []byte("# Idem summary\n")}},
	}
	first, err := k.CommitDomain(ctx, create)
	if err != nil {
		t.Fatalf("first idempotent commit: %v", err)
	}
	if first.Revision != 1 {
		t.Fatalf("summary-only commit should stay at core rev 1, got %d", first.Revision)
	}

	// A different commit advances the core revision to 2.
	if _, err := k.CommitDomain(ctx, kbdoc.Commit{
		DomainID:     kbdoc.DomainID(recID),
		BaseRevision: 1,
		Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocSegments, Content: kbdocSegmentsJSON("advanced")}},
	}); err != nil {
		t.Fatal(err)
	}

	// The lost-response retry carries the original base (1), which is now stale;
	// replay must win over the CAS and return the stored receipt.
	replay, err := k.CommitDomain(ctx, create)
	if err != nil {
		t.Fatalf("identical replay must succeed, got %v", err)
	}
	if replay.DomainID != first.DomainID || replay.Revision != first.Revision ||
		replay.Created != first.Created || replay.Unchanged != first.Unchanged ||
		!replay.CommittedAt.Equal(first.CommittedAt) || len(replay.Assets) != len(first.Assets) {
		t.Fatalf("replay receipt = %+v, want original %+v", replay, first)
	}

	// Same key, different payload: conflict, never a second write.
	different := create
	different.Docs = []kbdoc.DocPart{{Kind: kbdoc.DocSummary, Content: []byte("# Different\n")}}
	if _, err := k.CommitDomain(ctx, different); kbdoc.ErrorCodeOf(err) != kbdoc.CodeConflict {
		t.Fatalf("same key different payload: want CodeConflict, got %v", err)
	}
	if got := c2aSummary(t, e); got != "# Idem summary\n" {
		t.Fatalf("conflicting payload must not write, summary=%q", got)
	}
}

// A replay survives process restart: the durable log is read from the reopened
// Store and the stale-base retry returns the original receipt.
func TestKBDocIdempotencyReplayAcrossReopen(t *testing.T) {
	e := kbdocTestEngine(t)
	c2aSeed(t, e)
	ctx := context.Background()
	commit := kbdoc.Commit{
		DomainID:       kbdoc.DomainID(recID),
		BaseRevision:   1,
		IdempotencyKey: "idem-restart",
		Docs:           []kbdoc.DocPart{{Kind: kbdoc.DocSegments, Content: kbdocSegmentsJSON("across restart")}},
	}
	first, err := e.KBDoc().CommitDomain(ctx, commit)
	if err != nil {
		t.Fatal(err)
	}
	if first.Revision != 2 {
		t.Fatalf("first revision = %d, want 2", first.Revision)
	}

	reopened, err := NewStore(e.Store.Dir)
	if err != nil {
		t.Fatal(err)
	}
	k2 := (&Engine{Store: reopened, Logf: func(string, ...any) {}}).KBDoc()
	replay, err := k2.CommitDomain(ctx, commit)
	if err != nil {
		t.Fatalf("replay after reopen: %v", err)
	}
	if replay.Revision != first.Revision || replay.DomainID != first.DomainID || replay.Created != first.Created {
		t.Fatalf("reopened replay = %+v, want %+v", replay, first)
	}
	if !replay.CommittedAt.Equal(first.CommittedAt) {
		t.Fatalf("replay time = %v, want original %v", replay.CommittedAt, first.CommittedAt)
	}
}

// Concurrent commits against one base serialize on recMu: exactly one wins
// the CAS and the rest receive CodeConflict; the final revision is exactly one
// step above the base.
func TestKBDocConcurrentCASCommits(t *testing.T) {
	e := kbdocTestEngine(t)
	c2aSeed(t, e)
	k := e.KBDoc()
	ctx := context.Background()

	const n = 16
	var (
		wg       sync.WaitGroup
		start    = make(chan struct{})
		mu       sync.Mutex
		okCount  int
		conflict int
		other    int
	)
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func(i int) {
			defer wg.Done()
			<-start
			_, err := k.CommitDomain(ctx, kbdoc.Commit{
				DomainID:     kbdoc.DomainID(recID),
				BaseRevision: 1,
				Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocSegments, Content: kbdocSegmentsJSON(fmt.Sprintf("line %d", i))}},
			})
			mu.Lock()
			defer mu.Unlock()
			switch kbdoc.ErrorCodeOf(err) {
			case "":
				okCount++
			case kbdoc.CodeConflict:
				conflict++
			default:
				other++
				t.Errorf("unexpected commit error: %v", err)
			}
		}(i)
	}
	close(start)
	wg.Wait()

	if okCount != 1 || conflict != n-1 || other != 0 {
		t.Fatalf("CAS outcomes ok=%d conflict=%d other=%d, want 1/%d/0", okCount, conflict, other, n-1)
	}
	r, _ := e.Store.Recording(recID)
	if r.Revision != 2 {
		t.Fatalf("final revision = %d, want 2", r.Revision)
	}
}

// DeleteRecording and CommitDomain are serialized by recMu. Whichever wins,
// the final state is the tombstoned, removed domain and a later commit cannot
// resurrect it.
func TestKBDocConcurrentDeleteVsCommitNoResurrect(t *testing.T) {
	for iteration := 0; iteration < 12; iteration++ {
		e := kbdocTestEngine(t)
		c2aSeed(t, e)
		k := e.KBDoc()
		ctx := context.Background()
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, _ = e.DeleteRecording(recID, c2aTime().Add(time.Duration(iteration)*time.Second))
		}()
		go func() {
			defer wg.Done()
			<-start
			_, _ = k.CommitDomain(ctx, kbdoc.Commit{
				DomainID:     kbdoc.DomainID(recID),
				BaseRevision: 1,
				Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocSummary, Content: []byte(fmt.Sprintf("# race %d\n", iteration))}},
			})
		}()
		close(start)
		wg.Wait()

		if _, ok := e.Store.Recording(recID); ok {
			t.Fatalf("iteration %d: domain survived the delete/commit race", iteration)
		}
		if _, err := os.Stat(e.Store.Path(KindRecording, recID)); !os.IsNotExist(err) {
			t.Fatalf("iteration %d: domain directory resurrected, stat=%v", iteration, err)
		}
		_, err := k.CommitDomain(ctx, kbdoc.Commit{
			DomainID:     kbdoc.DomainID(recID),
			BaseRevision: 1,
			Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocSummary, Content: []byte("# ghost\n")}},
		})
		if kbdoc.ErrorCodeOf(err) != kbdoc.CodeNotFound {
			t.Fatalf("iteration %d: post-delete commit code = %v, want NotFound (err=%v)", iteration, kbdoc.ErrorCodeOf(err), err)
		}
		if _, err := os.Stat(e.Store.Path(KindRecording, recID)); !os.IsNotExist(err) {
			t.Fatalf("iteration %d: commit after tombstone recreated the directory", iteration)
		}
	}
}

// A writer bumps the core revision and writes a matching summary marker in the
// same group; concurrent snapshots must never pair a new revision with an old
// summary marker (or vice versa).
func TestKBDocReadSnapshotMarkerConsistency(t *testing.T) {
	e := kbdocTestEngine(t)
	// Seed only the core record (revision 1) with no summary: every summary a
	// reader can observe is then a marker written by a numbered commit, so the
	// marker/revision pairing is a strict torn-read oracle.
	kbdocSeed(t, e, recID, c2aTime(), "first line")
	k := e.KBDoc()
	ctx := context.Background()

	const commits = 24
	stop := make(chan struct{})
	var readers sync.WaitGroup
	for i := 0; i < 4; i++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				snap, err := k.ReadSnapshot(ctx, kbdoc.DomainID(recID), kbdoc.DocSummary)
				if err != nil {
					t.Errorf("snapshot: %v", err)
					return
				}
				for _, p := range snap.Parts {
					if p.Kind != kbdoc.DocSummary {
						continue
					}
					want := fmt.Sprintf("marker-rev-%d", snap.Revision)
					if !strings.Contains(string(p.Content), want) {
						t.Errorf("torn snapshot: revision %d paired with summary %q", snap.Revision, string(p.Content))
						return
					}
				}
				// Also exercise the selective book reader under the same writers.
				if _, err := k.ReadBook(ctx, kbdoc.DomainID(recID), kbdoc.BookPhotos); err != nil && kbdoc.ErrorCodeOf(err) != kbdoc.CodeNotFound {
					t.Errorf("ReadBook: %v", err)
					return
				}
			}
		}()
	}

	for n := 1; n <= commits; n++ {
		rev := int64(n + 1) // seed revision 1, commit n lands at n+1
		_, err := k.CommitDomain(ctx, kbdoc.Commit{
			DomainID:     kbdoc.DomainID(recID),
			BaseRevision: rev - 1,
			Docs: []kbdoc.DocPart{
				{Kind: kbdoc.DocSegments, Content: kbdocSegmentsJSON(fmt.Sprintf("segment %d", n))},
				{Kind: kbdoc.DocSummary, Content: []byte(fmt.Sprintf("# marker-rev-%d\n", rev))},
			},
		})
		if err != nil {
			t.Fatalf("marker commit %d: %v", n, err)
		}
	}
	close(stop)
	readers.Wait()
}

// DeleteDocs validation and the successful strongly-typed deletion path.
func TestKBDocDeleteDocsValidationAndApply(t *testing.T) {
	e := kbdocTestEngine(t)
	c2aSeed(t, e)
	k := e.KBDoc()
	ctx := context.Background()

	for _, kind := range []kbdoc.DocKind{kbdoc.DocMeta, kbdoc.DocSegments, kbdoc.DocMeeting} {
		_, err := k.CommitDomain(ctx, kbdoc.Commit{
			DomainID:     kbdoc.DomainID(recID),
			BaseRevision: 1,
			DeleteDocs:   []kbdoc.DocKind{kind},
		})
		if kbdoc.ErrorCodeOf(err) != kbdoc.CodeInvalidParams {
			t.Fatalf("delete %s: want InvalidParams, got %v", kind, err)
		}
	}
	_, err := k.CommitDomain(ctx, kbdoc.Commit{
		DomainID:     kbdoc.DomainID(recID),
		BaseRevision: 1,
		Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocSummary, Content: []byte("# both\n")}},
		DeleteDocs:   []kbdoc.DocKind{kbdoc.DocSummary},
	})
	if kbdoc.ErrorCodeOf(err) != kbdoc.CodeConflict {
		t.Fatalf("write+delete same kind: want Conflict, got %v", err)
	}
	if got := c2aSummary(t, e); got != "# Old summary\n" {
		t.Fatalf("preflight rejection must leave disk untouched, got %q", got)
	}

	receipt, err := k.CommitDomain(ctx, kbdoc.Commit{
		DomainID:     kbdoc.DomainID(recID),
		BaseRevision: 1,
		DeleteDocs:   []kbdoc.DocKind{kbdoc.DocSummary},
	})
	if err != nil {
		t.Fatalf("delete summary: %v", err)
	}
	if receipt.Unchanged {
		t.Fatal("deleting an existing part must mark the commit changed")
	}
	if _, err := os.Stat(e.Store.Path(KindRecording, recID, "summary.md")); !os.IsNotExist(err) {
		t.Fatal("summary.md still present after DeleteDocs")
	}
	// Deleting an absent part is idempotent and succeeds.
	if _, err := k.CommitDomain(ctx, kbdoc.Commit{
		DomainID:     kbdoc.DomainID(recID),
		BaseRevision: 1,
		DeleteDocs:   []kbdoc.DocKind{kbdoc.DocSummary},
	}); err != nil {
		t.Fatalf("idempotent absent delete: %v", err)
	}
}

// Legacy meeting.json (no revs map, unknown future key) is still returned as a
// book and a part by the new consistent snapshot path.
func TestKBDocReadSnapshotLegacyMeetingJSON(t *testing.T) {
	e := kbdocTestEngine(t)
	c2aSeed(t, e)
	if err := os.WriteFile(e.Store.Path(KindRecording, recID, meetingFile), []byte(legacyMeetingJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	snap, err := e.KBDoc().ReadSnapshot(context.Background(), kbdoc.DomainID(recID), kbdoc.DocMeeting)
	if err != nil {
		t.Fatalf("snapshot legacy meeting: %v", err)
	}
	if len(snap.Parts) != 1 || snap.Parts[0].Kind != kbdoc.DocMeeting {
		t.Fatalf("meeting part missing: %+v", snap.Parts)
	}
	if !strings.Contains(string(snap.Parts[0].Content), "legacy_future_only") {
		t.Fatal("raw legacy meeting bytes must be returned verbatim")
	}
	var meetingBook *kbdoc.BookPatch
	for i := range snap.Books {
		if snap.Books[i].Book == kbdoc.BookMeeting {
			meetingBook = &snap.Books[i]
		}
	}
	if meetingBook == nil {
		t.Fatalf("meeting book missing from books: %+v", snap.Books)
	}
	if string(meetingBook.Data) != legacyMeetingJSON {
		t.Fatal("meeting book data must be the raw legacy bytes")
	}
}

// A retention-trimmed recording keeps minutes while its transcript is gone;
// ReadSnapshot must still anchor the domain at its revision and return minutes.
func TestKBDocReadSnapshotTrimmedTranscriptWithMinutes(t *testing.T) {
	on, off, _, now := moduleOffFixture(t)
	later := now.AddDate(0, 0, DefaultRecordingDays+1)
	if n := off.PruneRecordings(later); n < 1 {
		t.Fatalf("PruneRecordings removed %d, want >= 1", n)
	}
	r, ok := off.Store.Recording(recID)
	if !ok || !r.Trimmed() {
		t.Fatalf("fixture recording present=%v trimmed=%v", ok, ok && r.Trimmed())
	}
	if _, err := os.Stat(off.Store.Path(KindRecording, recID, "transcript.md")); !os.IsNotExist(err) {
		t.Fatalf("transcript should be trimmed away: %v", err)
	}
	_ = on

	snap, err := off.KBDoc().ReadSnapshot(context.Background(), kbdoc.DomainID(recID), kbdoc.DocMinutes, kbdoc.DocTranscript)
	if err != nil {
		t.Fatalf("trimmed snapshot: %v", err)
	}
	if snap.Revision != r.Revision {
		t.Fatalf("snapshot revision %d != meta revision %d", snap.Revision, r.Revision)
	}
	var hasMinutes, hasTranscript bool
	for _, p := range snap.Parts {
		switch p.Kind {
		case kbdoc.DocMinutes:
			hasMinutes = len(p.Content) > 0
		case kbdoc.DocTranscript:
			hasTranscript = true
		}
	}
	if !hasMinutes {
		t.Fatal("trimmed recording must still expose minutes")
	}
	if hasTranscript {
		t.Fatal("trimmed transcript.md must be omitted from the snapshot")
	}
}
