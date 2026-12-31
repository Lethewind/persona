package codexhistory

import (
	"sync"
	"time"
)

// FailureRetry and FailureRetrySoon bound how long a failed App-history write
// is not retried while nothing changed, and when only the database stamp did.
const FailureRetry = 5 * time.Minute

// Failure is the last unsuccessful projection for one transcript path.
type Failure struct {
	updated  int64
	history  string
	segReady bool
	at       time.Time
}

// NewFailure records the chat update, database stamp and segment readiness.
func NewFailure(updated int64, history string, segReady bool, at time.Time) Failure {
	return Failure{updated: updated, history: history, segReady: segReady, at: at}
}

func (f Failure) Updated() int64  { return f.updated }
func (f Failure) History() string { return f.history }
func (f Failure) SegReady() bool  { return f.segReady }
func (f Failure) At() time.Time   { return f.at }

// FailureBook serializes the failed-write map. The list and watch paths may
// query it concurrently.
type FailureBook struct {
	mu     sync.Mutex
	byPath map[string]Failure
}

// AppHistoryFailures is the node's shared failed-projection ledger.
var AppHistoryFailures = newFailureBook()

// NewFailureBook starts an empty failure ledger.
func newFailureBook() *FailureBook { return &FailureBook{byPath: map[string]Failure{}} }

// Get returns the last failure for path.
func (b *FailureBook) Get(path string) (Failure, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	f, ok := b.byPath[path]
	return f, ok
}

// Put records the latest failure for path.
func (b *FailureBook) Put(path string, f Failure) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.byPath[path] = f
}

// RetryDue reports whether the failed projection may be attempted again for
// the same chat/database state. retrySoon is the caller's short backoff after a
// database-only change; FailureRetry bounds an unchanged database.
func (b *FailureBook) RetryDue(path string, updated int64, history string, segReady bool, now time.Time, retrySoon time.Duration) bool {
	f, failed := b.Get(path)
	return failed && f.Updated() == updated && f.SegReady() == segReady &&
		(now.Sub(f.At()) < retrySoon || f.History() == history && now.Sub(f.At()) < FailureRetry)
}

// Clear forgets path after a successful write.
func (b *FailureBook) Clear(path string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.byPath, path)
}
