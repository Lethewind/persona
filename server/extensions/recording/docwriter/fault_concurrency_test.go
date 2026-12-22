package docwriter_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/extensions/recording/docwriter"
)

// conflictOnlyStore wraps a mem store and makes every Commit fail with a base
// CAS conflict without applying anything.
type conflictOnlyStore struct {
	*memKBStore
}

func (s *conflictOnlyStore) Commit(ctx context.Context, c kbdoc.Commit) (kbdoc.CommitReceipt, error) {
	return kbdoc.CommitReceipt{}, &kbdoc.Error{Code: kbdoc.CodeConflict, Field: "base_revision", Message: "always stale"}
}

// raceCommitStore sabotages the first armed Commits with a real concurrent
// revision advance: it applies a competing meta bump at the current revision,
// then returns a base conflict. The service must re-read and re-plan.
type raceCommitStore struct {
	*memKBStore
	mu    sync.Mutex
	armed int
}

func (s *raceCommitStore) Commit(ctx context.Context, c kbdoc.Commit) (kbdoc.CommitReceipt, error) {
	s.mu.Lock()
	armed := s.armed
	if armed > 0 {
		s.armed--
	}
	s.mu.Unlock()
	if armed == 0 {
		return s.memKBStore.Commit(ctx, c)
	}
	snap, err := s.ReadSnapshot(ctx, c.DomainID, kbdoc.DocMeta)
	if err != nil {
		return kbdoc.CommitReceipt{}, err
	}
	var metaRaw []byte
	for _, p := range snap.Parts {
		if p.Kind == kbdoc.DocMeta {
			metaRaw = p.Content
		}
	}
	// A competing committer advances the record revision by one.
	if _, err := s.memKBStore.Commit(ctx, kbdoc.Commit{
		DomainID:     c.DomainID,
		BaseRevision: snap.Revision,
		Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: metaRaw}},
	}); err != nil {
		return kbdoc.CommitReceipt{}, err
	}
	return kbdoc.CommitReceipt{}, &kbdoc.Error{Code: kbdoc.CodeConflict, Field: "base_revision", Message: "concurrent write won"}
}

func TestCASConflictRetrySuccessAfterRealRace(t *testing.T) {
	ctx := context.Background()
	st := NewMemStore()
	race := &raceCommitStore{memKBStore: st}
	svc := newTestService(t, race)

	seedMeeting(t, ctx, svc, testDomain) // rev 1
	race.mu.Lock()
	race.armed = 1
	race.mu.Unlock()

	// The next write loses one real race, then re-plans and wins.
	out, err := svc.Rename(ctx, docwriter.RenameRequest{ID: testDomain, Title: "竞争后改名"})
	if err != nil {
		t.Fatalf("Rename after race: %v", err)
	}
	if !out.Changed {
		t.Fatal("rename should succeed after retry")
	}
	m := metaOf(t, st, testDomain)
	if m.Renamed != "竞争后改名" {
		t.Fatalf("final rename = %q, want re-planned value", m.Renamed)
	}
	// Seed rev1 + race bump rev2 + winning rename rev3.
	if st.revision(did(testDomain)) != 3 {
		t.Fatalf("record revision = %d, want 3", st.revision(did(testDomain)))
	}
}

// unavailableThenRaceStore fails the first Commit before apply with
// CodeUnavailable, then simulates a concurrent writer advancing the revision
// on the second Commit so attempt 3 must re-plan a fresh commit.
type unavailableThenRaceStore struct {
	*memKBStore
	mu   sync.Mutex
	step int
}

func (s *unavailableThenRaceStore) Commit(ctx context.Context, c kbdoc.Commit) (kbdoc.CommitReceipt, error) {
	s.mu.Lock()
	step := s.step
	s.step++
	s.mu.Unlock()
	switch step {
	case 0:
		return kbdoc.CommitReceipt{}, &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "connection reset"}
	case 1:
		snap, err := s.ReadSnapshot(ctx, c.DomainID, kbdoc.DocMeta)
		if err != nil {
			return kbdoc.CommitReceipt{}, err
		}
		var metaRaw []byte
		for _, p := range snap.Parts {
			if p.Kind == kbdoc.DocMeta {
				metaRaw = p.Content
			}
		}
		if _, err := s.memKBStore.Commit(ctx, kbdoc.Commit{
			DomainID:     c.DomainID,
			BaseRevision: snap.Revision,
			Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: metaRaw}},
		}); err != nil {
			return kbdoc.CommitReceipt{}, err
		}
		return kbdoc.CommitReceipt{}, &kbdoc.Error{Code: kbdoc.CodeConflict, Field: "base_revision", Message: "concurrent write won"}
	default:
		return s.memKBStore.Commit(ctx, c)
	}
}

func TestCommitUnavailableThenCASConflictNotReplayed(t *testing.T) {
	ctx := context.Background()
	st := NewMemStore()
	seedSvc := newTestService(t, st)
	seedMeeting(t, ctx, seedSvc, testDomain) // rev 1

	svc := newTestService(t, &unavailableThenRaceStore{memKBStore: st})
	out, err := svc.Rename(ctx, docwriter.RenameRequest{
		ID:             testDomain,
		Title:          "Renamed after transient outage and race",
		IdempotencyKey: "key-unavail-then-cas",
	})
	if err != nil {
		t.Fatalf("Rename after unavailable + CAS race: %v", err)
	}
	if !out.Changed {
		t.Fatal("rename should succeed after re-plan")
	}
	if out.Replayed {
		t.Fatal("fresh commit after CAS re-plan must not report Replayed=true")
	}
	if st.revision(did(testDomain)) != 3 {
		t.Fatalf("record revision = %d, want 3", st.revision(did(testDomain)))
	}
	if got := metaOf(t, st, testDomain).Renamed; got != "Renamed after transient outage and race" {
		t.Fatalf("final rename = %q, want updated title", got)
	}
}

func TestCASConflictRetryExhausted(t *testing.T) {
	ctx := context.Background()
	st := NewMemStore()
	svc := newTestService(t, &conflictOnlyStore{memKBStore: st}, docwriter.WithCASAttempts(2))

	_, err := svc.PutRecording(ctx, docwriter.PutRecordingRequest{ID: testDomain, Upload: meetingUpload()})
	if !errors.Is(err, docwriter.ErrConflictExhausted) {
		t.Fatalf("want ErrConflictExhausted, got %v", err)
	}
	if st.revision(did(testDomain)) != 0 {
		t.Fatal("exhausted commits must not create the domain")
	}
}

func TestIdempotencyLostResponseReplay(t *testing.T) {
	ctx := context.Background()
	st, svc := newMemService(t)
	st.commitLoseResponse = true

	out, err := svc.PutRecording(ctx, docwriter.PutRecordingRequest{
		ID:             testDomain,
		Upload:         meetingUpload(),
		IdempotencyKey: "key-lost-response-1",
	})
	if err != nil {
		t.Fatalf("lost-response replay should succeed: %v", err)
	}
	if !out.Replayed {
		t.Fatal("outcome should report the replay")
	}
	if st.commitCalls != 2 {
		t.Fatalf("commitCalls = %d, want original + replay", st.commitCalls)
	}
	if st.revision(did(testDomain)) != 1 {
		t.Fatalf("replayed commit must not advance twice; rev=%d", st.revision(did(testDomain)))
	}
	if metaOf(t, st, testDomain).Title != "产品周会" {
		t.Fatal("committed meta missing")
	}
}

func TestIdempotencySameKeyDifferentDigest(t *testing.T) {
	ctx := context.Background()
	st, svc := newMemService(t)

	req1 := docwriter.PutRecordingRequest{ID: testDomain, Upload: meetingUpload(), IdempotencyKey: "dup-key"}
	if _, err := svc.PutRecording(ctx, req1); err != nil {
		t.Fatal(err)
	}
	u2 := meetingUpload()
	u2.Title = "另一个标题"
	req2 := docwriter.PutRecordingRequest{ID: testDomain, Upload: u2, IdempotencyKey: "dup-key"}
	_, err := svc.PutRecording(ctx, req2)
	if !errors.Is(err, docwriter.ErrIdempotencyConflict) {
		t.Fatalf("want ErrIdempotencyConflict, got %v", err)
	}
	// The conflicting second request must not overwrite the first.
	if metaOf(t, st, testDomain).Title != "产品周会" {
		t.Fatal("idempotency conflict must not change stored meta")
	}
}

func TestCommitPreApplyFailureLeavesNoState(t *testing.T) {
	ctx := context.Background()
	st, svc := newMemService(t)
	st.commitFailBeforeApply = &kbdoc.Error{Code: kbdoc.CodeInvalidParams, Field: "docs", Message: "boom"}

	_, err := svc.PutRecording(ctx, docwriter.PutRecordingRequest{ID: testDomain, Upload: meetingUpload()})
	if err == nil {
		t.Fatal("want propagated failure")
	}
	if st.revision(did(testDomain)) != 0 || len(st.metaBytes(did(testDomain))) != 0 {
		t.Fatal("pre-apply failure must leave no domain/meta")
	}

	// A transient unavailable failure before apply is retried and recovers.
	st2, svc2 := newMemService(t)
	st2.commitFailBeforeApply = &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "connection reset"}
	out, err := svc2.PutRecording(ctx, docwriter.PutRecordingRequest{ID: testDomain, Upload: meetingUpload()})
	if err != nil {
		t.Fatalf("transient pre-apply failure should recover: %v", err)
	}
	if !out.Changed || st2.revision(did(testDomain)) != 1 {
		t.Fatalf("recovered write = %+v rev=%d", out, st2.revision(did(testDomain)))
	}
}

func TestPutAssetFailureLeavesNoPhotoBook(t *testing.T) {
	ctx := context.Background()
	st, svc := newMemService(t)
	seedMeeting(t, ctx, svc, testDomain)

	st.putAssetFail = &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "asset store down"}
	_, err := svc.AddPhoto(ctx, testDomain, photoInput(photoUUID1, "d", []byte("x")), false)
	if err == nil {
		t.Fatal("want PutAsset failure")
	}
	if raw := st.bookBytes(did(testDomain), kbdoc.BookPhotos); len(raw) != 0 {
		t.Fatalf("failed PutAsset must not create a photo book: %s", raw)
	}

	// The one-shot fault is consumed; a retry of the whole operation succeeds.
	out, err := svc.AddPhoto(ctx, testDomain, photoInput(photoUUID1, "d", []byte("x")), false)
	if err != nil {
		t.Fatalf("retry AddPhoto: %v", err)
	}
	if out.N != 1 {
		t.Fatalf("retry N = %d, want 1", out.N)
	}
}

func TestUpdateBookTransientFailureAtomic(t *testing.T) {
	ctx := context.Background()
	st, svc := newMemService(t)
	seedMeeting(t, ctx, svc, testDomain)

	st.updateBookFail = &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "book store down"}
	if _, err := svc.AddPhoto(ctx, testDomain, photoInput(photoUUID1, "d", []byte("x")), false); err == nil {
		t.Fatal("want UpdateBook failure")
	}
	// No book entry committed; the book is absent.
	book := st.bookBytes(did(testDomain), kbdoc.BookPhotos)
	if len(book) != 0 {
		t.Fatalf("failed book update must leave no book: %s", book)
	}
}

// TestConcurrentPhotoAdds exercises the book CAS loop under real contention
// with -race. A generous attempt budget lets every distinct photo win.
func TestConcurrentPhotoAdds(t *testing.T) {
	ctx := context.Background()
	st := NewMemStore()
	svc := newTestService(t, st, docwriter.WithCASAttempts(200))
	seedMeeting(t, ctx, svc, testDomain)

	const n = 24
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := fmt.Sprintf("%08x-0000-4000-8000-%012d", i+1, i+1)
			_, err := svc.AddPhoto(ctx, testDomain, photoInput(id, fmt.Sprintf("d-%d", i), []byte(fmt.Sprintf("img-%d", i))), false)
			if err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent AddPhoto: %v", err)
	}

	book := bookOf[photoBookAlias](t, st, testDomain, kbdoc.BookPhotos)
	if len(book.Photos) != n {
		t.Fatalf("photos = %d, want %d", len(book.Photos), n)
	}
	seen := map[int]bool{}
	for _, p := range book.Photos {
		if seen[p.N] {
			t.Fatalf("duplicate photo number %d", p.N)
		}
		seen[p.N] = true
	}
	if len(seen) != n {
		t.Fatalf("unique Ns = %d, want %d", len(seen), n)
	}
}

// photoBookAlias is the minimal shape for the concurrency assertion.
type photoBookAlias struct {
	Next   int `json:"next"`
	Photos []struct {
		N int `json:"n"`
	} `json:"photos"`
}

// TestConcurrentDistinctDomains exercises the shared store mutex across
// independent creates.
func TestConcurrentDistinctDomains(t *testing.T) {
	ctx := context.Background()
	st, svc := newMemService(t)
	const n = 16
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1)
			u := meetingUpload()
			u.Title = fmt.Sprintf("会议 %d", i)
			_, err := svc.PutRecording(ctx, docwriter.PutRecordingRequest{ID: docwriter.RecordID(id), Upload: u})
			if err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1)
		if st.revision(did(id)) != 1 {
			t.Fatalf("domain %d rev = %d, want 1", i, st.revision(did(id)))
		}
	}
}
