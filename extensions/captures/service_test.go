package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var (
	testScope       = Scope{Owner: "owner-a", Installation: "installation-a"}
	otherOwner      = Scope{Owner: "owner-b", Installation: "installation-a"}
	otherInstall    = Scope{Owner: "owner-a", Installation: "installation-b"}
	testCurrentTime = time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC)
)

func idSequence() func() (CaptureID, error) {
	var sequence atomic.Uint64
	return func() (CaptureID, error) {
		return CaptureID(fmt.Sprintf("cap_test%016x", sequence.Add(1))), nil
	}
}

func newTestService(t *testing.T, store RecordStore, options ...Option) *Service {
	t.Helper()
	base := []Option{
		WithClock(func() time.Time { return testCurrentTime }),
		WithCaptureIDs(idSequence()),
	}
	base = append(base, options...)
	service, err := NewService(testScope, store, base...)
	if err != nil {
		t.Fatal(err)
	}
	return service
}

func validCreate(op string, text string) CreateInput {
	return CreateInput{
		ClientOperationID: op,
		Source:            string(SourceWeb),
		Kind:              string(KindText),
		Text:              text,
	}
}

func TestCreateNeverAcknowledgesWithoutDurableStore(t *testing.T) {
	service := newTestService(t, nil)
	if service.Available() {
		t.Fatal("nil store must be unavailable")
	}
	receipt, err := service.Create(context.Background(), validCreate("operation-unavailable", "must not be acknowledged"))
	if !errors.Is(err, ErrStoreUnavailable) || receipt.ID != "" {
		t.Fatalf("nil store receipt=%+v err=%v", receipt, err)
	}

	store := newFixtureStore()
	store.insertErr = errFixtureUnavailable
	service = newTestService(t, store)
	receipt, err = service.Create(context.Background(), validCreate("operation-store-error", "must not be acknowledged"))
	if !errors.Is(err, errFixtureUnavailable) || receipt.ID != "" || store.count(testScope) != 0 {
		t.Fatalf("failed commit receipt=%+v err=%v count=%d", receipt, err, store.count(testScope))
	}
}

func TestOperationIDRetryReturnsTheOriginalCapture(t *testing.T) {
	store := newFixtureStore()
	service := newTestService(t, store)
	first, err := service.Create(context.Background(), validCreate("operation-retry-0001", "first secret text"))
	if err != nil || first.Duplicate || first.Status != StatusNew {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	second, err := service.Create(context.Background(), validCreate("operation-retry-0001", "different retry payload"))
	if err != nil {
		t.Fatal(err)
	}
	if !second.Duplicate || second.ID != first.ID || second.Status != first.Status {
		t.Fatalf("first=%+v second=%+v", first, second)
	}
	stored, ok := store.get(testScope, first.ID)
	if !ok || stored.Text != "first secret text" || store.count(testScope) != 1 {
		t.Fatalf("retry changed the committed row: %+v count=%d", stored, store.count(testScope))
	}
}

func TestConcurrentDuplicateSubmissionsCreateOneRow(t *testing.T) {
	store := newFixtureStore()
	service := newTestService(t, store)
	const submitters = 32
	start := make(chan struct{})
	results := make(chan Receipt, submitters)
	errs := make(chan error, submitters)
	var wait sync.WaitGroup
	for range submitters {
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			receipt, err := service.Create(context.Background(), validCreate("operation-concurrent-1", "same offline note"))
			if err != nil {
				errs <- err
				return
			}
			results <- receipt
		}()
	}
	close(start)
	wait.Wait()
	close(results)
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	var id CaptureID
	created := 0
	duplicates := 0
	for receipt := range results {
		if id == "" {
			id = receipt.ID
		}
		if receipt.ID != id {
			t.Fatalf("different ids for one operation: %q %q", id, receipt.ID)
		}
		if receipt.Duplicate {
			duplicates++
		} else {
			created++
		}
	}
	if created != 1 || duplicates != submitters-1 || store.count(testScope) != 1 {
		t.Fatalf("created=%d duplicates=%d rows=%d", created, duplicates, store.count(testScope))
	}
}

func TestLostCommitReplyCanBeRetried(t *testing.T) {
	store := newFixtureStore()
	store.afterCommitInsert = errors.New("reply lost after commit")
	service := newTestService(t, store)
	if _, err := service.Create(context.Background(), validCreate("operation-lost-reply", "durable but unacknowledged")); err == nil {
		t.Fatal("an unknown commit outcome must not be acknowledged as success")
	}
	if store.count(testScope) != 1 {
		t.Fatalf("committed row missing: %d", store.count(testScope))
	}
	rows, err := store.List(context.Background(), testScope, Filter{Limit: 10})
	if err != nil || len(rows) != 1 {
		t.Fatalf("list rows=%d err=%v", len(rows), err)
	}
	receipt, err := service.Create(context.Background(), validCreate("operation-lost-reply", "retry"))
	if err != nil {
		t.Fatal(err)
	}
	if !receipt.Duplicate || receipt.ID != rows[0].ID {
		t.Fatalf("retry=%+v original=%s", receipt, rows[0].ID)
	}
}

func TestScopeSeparatesOwnerAndInstallation(t *testing.T) {
	store := newFixtureStore()
	ids := idSequence()
	serviceA := newTestService(t, store, WithCaptureIDs(ids))
	serviceB, err := NewService(otherOwner, store, WithCaptureIDs(ids))
	if err != nil {
		t.Fatal(err)
	}
	serviceC, err := NewService(otherInstall, store, WithCaptureIDs(ids))
	if err != nil {
		t.Fatal(err)
	}
	input := validCreate("operation-shared-by-scope", "scoped note")
	a, err := serviceA.Create(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	b, err := serviceB.Create(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	c, err := serviceC.Create(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	if a.ID == b.ID || a.ID == c.ID || b.ID == c.ID {
		t.Fatalf("scopes shared a capture id: %s %s %s", a.ID, b.ID, c.ID)
	}
	if store.count(testScope) != 1 || store.count(otherOwner) != 1 || store.count(otherInstall) != 1 {
		t.Fatal("operation IDs leaked across scopes")
	}
	if _, err := serviceA.Active(context.Background()); err != nil {
		t.Fatal(err)
	}
	activeB, err := serviceB.Active(context.Background())
	if err != nil || activeB.Waiting != 1 {
		t.Fatalf("other owner sees %+v err=%v", activeB, err)
	}
	if _, err := NewService(Scope{Owner: "owner"}, store); err == nil {
		t.Fatal("missing installation scope accepted")
	}
}

type blockingClassifier struct {
	started   chan struct{}
	release   chan struct{}
	startOnce sync.Once
}

func (c *blockingClassifier) Classify(ctx context.Context, _ Capture) (Classification, error) {
	c.startOnce.Do(func() { close(c.started) })
	select {
	case <-c.release:
		return Classification{Tagged: true}, nil
	case <-ctx.Done():
		return Classification{}, ctx.Err()
	}
}

func TestAcknowledgementDoesNotWaitForClassification(t *testing.T) {
	store := newFixtureStore()
	classifier := &blockingClassifier{started: make(chan struct{}), release: make(chan struct{})}
	service := newTestService(t, store, WithClassifier(classifier))
	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan struct{})
	go func() {
		service.Run(ctx)
		close(runDone)
	}()

	createDone := make(chan error, 1)
	go func() {
		receipt, err := service.Create(context.Background(), validCreate("operation-async-0001", "classify later"))
		if err == nil && receipt.ID == "" {
			err = errors.New("empty receipt")
		}
		createDone <- err
	}()
	select {
	case err := <-createDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Create waited for the classifier")
	}
	select {
	case <-classifier.started:
	case <-time.After(2 * time.Second):
		t.Fatal("async worker did not start")
	}
	rows, _ := store.List(context.Background(), testScope, Filter{Limit: 1})
	if len(rows) != 1 || rows[0].Status != StatusNew {
		t.Fatalf("classification changed the durable receipt path: %+v", rows)
	}

	close(classifier.release)
	waitForStatus(t, store, rows[0].ID, StatusSorted)
	cancel()
	select {
	case <-runDone:
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not stop with its context")
	}
}

func TestClassificationFailureWaitsForRecoveryPoll(t *testing.T) {
	store := newFixtureStore()
	var calls atomic.Int32
	classifier := classifierFunc(func(_ context.Context, _ Capture) (Classification, error) {
		calls.Add(1)
		return Classification{}, errors.New("transient model failure")
	})
	service := newTestService(t, store, WithClassifier(classifier), WithPollInterval(time.Hour))
	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan struct{})
	go func() {
		service.Run(ctx)
		close(runDone)
	}()
	receipt, err := service.Create(context.Background(), validCreate("operation-retry-backoff", "try later"))
	if err != nil {
		t.Fatal(err)
	}
	waitForAttempts(t, store, receipt.ID, 1)
	time.Sleep(100 * time.Millisecond)
	if got := calls.Load(); got != 1 {
		t.Fatalf("classifier ran %d times without a recovery poll; failed row was retried in a tight loop", got)
	}
	row, _ := store.get(testScope, receipt.ID)
	if row.Status != StatusNew || row.Attempts != 1 {
		t.Fatalf("row=%+v, want one attempt and still new", row)
	}
	cancel()
	select {
	case <-runDone:
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not stop")
	}
}

func waitForAttempts(t *testing.T, store *fixtureStore, id CaptureID, attempts int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if row, ok := store.get(testScope, id); ok && row.Attempts >= attempts {
			return
		}
		time.Sleep(time.Millisecond)
	}
	row, _ := store.get(testScope, id)
	t.Fatalf("capture %s has %d attempts, want %d", id, row.Attempts, attempts)
}

func waitForStatus(t *testing.T, store *fixtureStore, id CaptureID, status Status) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if row, ok := store.get(testScope, id); ok && row.Status == status {
			return
		}
		time.Sleep(time.Millisecond)
	}
	row, _ := store.get(testScope, id)
	t.Fatalf("capture %s stayed %s, want %s", id, row.Status, status)
}

func TestDisableAndReopenPreservesRecordsAndIdempotency(t *testing.T) {
	store := newFixtureStore()
	classifier := classifierFunc(func(_ context.Context, _ Capture) (Classification, error) {
		return Classification{Tagged: true}, nil
	})
	service := newTestService(t, store, WithClassifier(classifier))
	receipt, err := service.Create(context.Background(), validCreate("operation-restart-0001", "persist across restart"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.ClassifyPending(context.Background(), 1); err != nil {
		t.Fatal(err)
	}

	reopened := newTestService(t, store, WithClassifier(classifier))
	active, err := reopened.Active(context.Background())
	if err != nil || active.Waiting != 1 || active.Sorted != 1 || active.Safe != 1 {
		t.Fatalf("reopened active=%+v err=%v", active, err)
	}
	retry, err := reopened.Create(context.Background(), validCreate("operation-restart-0001", "lost reply after restart"))
	if err != nil {
		t.Fatal(err)
	}
	if !retry.Duplicate || retry.ID != receipt.ID || retry.Status != StatusSorted {
		t.Fatalf("retry after reopen=%+v original id=%s", retry, receipt.ID)
	}
}

type classifierFunc func(context.Context, Capture) (Classification, error)

func (f classifierFunc) Classify(ctx context.Context, capture Capture) (Classification, error) {
	return f(ctx, capture)
}

func TestCreateValidationMatchesCurrentLimits(t *testing.T) {
	store := newFixtureStore()
	service := newTestService(t, store)
	tests := []struct {
		name   string
		mutate func(*CreateInput)
	}{
		{"operation too short", func(in *CreateInput) { in.ClientOperationID = "short" }},
		{"operation illegal", func(in *CreateInput) { in.ClientOperationID = "operation/with/slash" }},
		{"unknown source", func(in *CreateInput) { in.Source = "other-app" }},
		{"unknown kind", func(in *CreateInput) { in.Kind = "image" }},
		{"empty payload", func(in *CreateInput) { in.Text = "" }},
		{"url kind without url", func(in *CreateInput) { in.Kind = string(KindURL) }},
		{"non-http url", func(in *CreateInput) { in.URL = "ftp://example.com/note" }},
		{"malformed url", func(in *CreateInput) { in.URL = "https://" }},
		{"text too large", func(in *CreateInput) { in.Text = strings.Repeat("x", textMost+1) }},
		{"space hint control", func(in *CreateInput) { in.SpaceHint = "work\nprivate" }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			input := validCreate("operation-validation", "valid text")
			test.mutate(&input)
			if _, err := service.Create(context.Background(), input); !errors.Is(err, ErrInvalidCapture) {
				t.Fatalf("error=%v, want ErrInvalidCapture", err)
			}
		})
	}
	if store.count(testScope) != 0 {
		t.Fatalf("invalid requests were stored: %d", store.count(testScope))
	}

	input := validCreate("operation-valid-url", "look at this")
	input.URL = "https://example.com/article"
	if _, err := service.Create(context.Background(), input); err != nil {
		t.Fatalf("text plus valid url rejected: %v", err)
	}
}

func TestSpaceHintUsesTheOptionalTrackDirectory(t *testing.T) {
	store := newFixtureStore()
	targets := targetFunc(func(_ context.Context, slug string) (bool, error) { return slug == "work", nil })
	service := newTestService(t, store, WithCaptureTargets(targets))
	input := validCreate("operation-space-hint", "file this later")
	input.SpaceHint = "private-space"
	if _, err := service.Create(context.Background(), input); !errors.Is(err, ErrInvalidCapture) {
		t.Fatalf("unknown hint error=%v", err)
	}
	input.SpaceHint = "work"
	if _, err := service.Create(context.Background(), input); err != nil {
		t.Fatalf("accepted hint: %v", err)
	}
	if store.count(testScope) != 1 {
		t.Fatalf("rows=%d", store.count(testScope))
	}
}

type targetFunc func(context.Context, string) (bool, error)

func (f targetFunc) AcceptsCapture(ctx context.Context, slug string) (bool, error) {
	return f(ctx, slug)
}

func taggedClassification(categories ...string) Classification {
	result := Classification{Tagged: true, Title: "title"}
	for _, category := range categories {
		result.Categories = append(result.Categories, Category{Name: category})
	}
	return result
}

func seedRow(store *fixtureStore, scope Scope, id int, status Status, text string, classification Classification, updated time.Time) CaptureID {
	capture := Capture{
		ID:             CaptureID(fmt.Sprintf("cap_seed%04d", id)),
		Status:         status,
		Text:           text,
		URL:            "https://example.com/" + fmt.Sprintf("secret-url-%d", id),
		CreatedAt:      updated.Add(-time.Minute),
		UpdatedAt:      updated,
		Classification: classification,
	}
	store.put(scope, capture)
	return capture.ID
}

func TestActiveCountsAreConsistentAndSensitiveRowsStayHidden(t *testing.T) {
	store := newFixtureStore()
	now := testCurrentTime
	seedRow(store, testScope, 1, StatusNew, "secret-new-alpha", Classification{}, now)
	seedRow(store, testScope, 2, StatusNew, "secret-new-beta", Classification{}, now)
	seedRow(store, testScope, 3, StatusSorted, "secret-categorized-body", taggedClassification("Finance"), now)
	safe := taggedClassification()
	safe.Title = "Safe active title"
	seedRow(store, testScope, 4, StatusSorted, "safe body", safe, now)
	seedRow(store, testScope, 5, StatusFailed, "secret-failed-body", Classification{}, now)

	service := newTestService(t, store)
	active, err := service.Active(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if active.Waiting != 5 || active.New != 2 || active.Sorted != 2 || active.Failed != 1 {
		t.Fatalf("status counts inconsistent: %+v", active)
	}
	if active.Untagged != 3 || active.Categorized != 1 || active.Sensitive != 4 || active.Safe != 1 {
		t.Fatalf("privacy counts inconsistent: %+v", active)
	}
	if active.Waiting != active.New+active.Sorted+active.Failed || active.Sensitive+active.Safe != active.Waiting {
		t.Fatalf("counts do not sum: %+v", active)
	}
	if len(active.Entries) != 1 || active.Entries[0].Title != "Safe active title" {
		t.Fatalf("safe entries=%+v", active.Entries)
	}
	raw, err := json.Marshal(active)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"secret-new-alpha", "secret-new-beta", "secret-categorized-body", "secret-failed-body", "Finance", "secret-url-"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("active projection leaked %q: %s", secret, raw)
		}
	}
}

func TestBriefOnlyCountsUntaggedAndSensitiveFiledCaptures(t *testing.T) {
	store := newFixtureStore()
	now := testCurrentTime
	seedRow(store, testScope, 1, StatusNew, "secret-waiting", Classification{}, now)
	seedRow(store, testScope, 2, StatusFiled, "secret-untagged-filed", Classification{}, now)
	categorized := taggedClassification("Health")
	categorized.Title = "secret categorized title"
	categorized.Track = "private-track"
	seedRow(store, testScope, 3, StatusFiled, "secret-categorized-filed", categorized, now)
	for i := range 6 {
		classification := taggedClassification()
		classification.Title = fmt.Sprintf("Safe filed %d", i+1)
		classification.Track = "work"
		seedRow(store, testScope, 10+i, StatusFiled, "safe body", classification, now)
	}
	old := taggedClassification()
	old.Title = "secret-old-title"
	seedRow(store, testScope, 30, StatusFiled, "secret-old-body", old, now.Add(-2*time.Hour))

	service := newTestService(t, store)
	brief, err := service.Brief(context.Background(), now.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if brief.Waiting != 1 || brief.Sensitive != 2 || len(brief.Entries) != briefRowsMost || brief.More != 1 {
		t.Fatalf("brief=%+v", brief)
	}
	lines := strings.Join(BriefLines(brief, "en"), "\n")
	for _, secret := range []string{
		"secret-waiting", "secret-untagged-filed", "secret-categorized-filed", "secret categorized title",
		"private-track", "Health", "secret-old-title", "secret-old-body", "secret-url-",
	} {
		if strings.Contains(lines, secret) {
			t.Fatalf("brief leaked %q:\n%s", secret, lines)
		}
	}
	if !strings.Contains(lines, "Captures waiting to be sorted: 1") || !strings.Contains(lines, "Private captures: 2") ||
		!strings.Contains(lines, "Safe filed 6") || !strings.Contains(lines, "Additional filed captures: 1") {
		t.Fatalf("missing count or safe line:\n%s", lines)
	}
	if strings.Contains(lines, "Safe filed 1") {
		t.Fatalf("the sixth safe row should only add to the overflow count:\n%s", lines)
	}
	raw, _ := json.Marshal(brief)
	for _, secret := range []string{"secret-", "private-track", "Health"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("brief JSON leaked %q: %s", secret, raw)
		}
	}
}

func TestSensitivityRuleIncludesRemovedCategories(t *testing.T) {
	if !(Capture{}).Sensitive() {
		t.Fatal("untagged capture must be sensitive")
	}
	if (Capture{Classification: taggedClassification()}).Sensitive() {
		t.Fatal("tagged capture with no categories should be nameable")
	}
	removed := Classification{Tagged: true, Categories: []Category{{Name: "Finance", RemovedByUser: true}}}
	if (Capture{Classification: removed}).Sensitive() {
		t.Fatal("removed category must not make a capture sensitive")
	}
	live := Classification{Tagged: true, Categories: []Category{{Name: "Finance"}}}
	if !(Capture{Classification: live}).Sensitive() {
		t.Fatal("live category must make a capture sensitive")
	}
}

func TestCompleteBareURLBoundaries(t *testing.T) {
	tests := []struct {
		raw  string
		want string
		ok   bool
	}{
		{"example.com", "https://example.com", true},
		{"example.com/path?q=1", "https://example.com/path?q=1", true},
		{"example.com/?next=https://example.org", "https://example.com/?next=https://example.org", true},
		{"example.com:8080/path", "https://example.com:8080/path", true},
		{"https://example.com/a b", "", false},
		{"me@example.com", "", false},
		{"mailto:me@example.com", "", false},
		{"bad..example", "", false},
		{"ftp://example.com", "", false},
		{"notadomain", "", false},
	}
	for _, test := range tests {
		got, ok := completeBareURL(test.raw)
		if ok != test.ok || got != test.want {
			t.Errorf("completeBareURL(%q) = %q,%v; want %q,%v", test.raw, got, ok, test.want, test.ok)
		}
	}
}
