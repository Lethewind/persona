package sessionreview

import (
	"context"
	"sync"
	"testing"
)

func TestReviewerKeysRevisionAndInvalidation(t *testing.T) {
	ctx := context.Background()
	c, h := newFake(t)

	// Store uninstalled returns stable revision 1 with no reviewers.
	h.noStore = true
	if rev, keys := c.ReviewerKeys(ctx); rev != 1 || len(keys) != 0 {
		t.Fatalf("no store: rev=%d keys=%+v, want 1/empty", rev, keys)
	}
	h.noStore = false

	// Initial empty load sets revision >= 2 and caches subsequent reads.
	rev1, keys1 := c.ReviewerKeys(ctx)
	if rev1 < 2 || len(keys1) != 0 {
		t.Fatalf("initial load: rev=%d keys=%+v", rev1, keys1)
	}
	if revAgain, _ := c.ReviewerKeys(ctx); revAgain != rev1 {
		t.Fatalf("cached rev changed: %d -> %d", rev1, revAgain)
	}

	// Mutating the review book advances revision and exposes the new reviewer immediately.
	if err := c.changeSessionReviews(ctx, func(doc *sessionReviewDocument) error {
		doc.Reviews = append(doc.Reviews, Review{
			ID: "rev_1", MachineID: "mac", SessionID: "s1", ReviewerID: "r1", State: Running,
		})
		return nil
	}); err != nil {
		t.Fatalf("changeSessionReviews: %v", err)
	}
	rev2, keys2 := c.ReviewerKeys(ctx)
	if rev2 <= rev1 || !keys2[[2]string{"mac", "r1"}] {
		t.Fatalf("after write: rev=%d (was %d) keys=%+v", rev2, rev1, keys2)
	}

	// Concurrent reads and writes remain race-free.
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				_, _ = c.ReviewerKeys(ctx)
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 20 {
			_ = c.changeSessionReviews(ctx, func(doc *sessionReviewDocument) error {
				doc.Reviews[0].State = Pending
				return nil
			})
		}
	}()
	wg.Wait()
}
