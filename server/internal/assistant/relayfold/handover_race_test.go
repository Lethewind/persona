package relayfold

import (
	"context"
	"sync"
	"testing"
	"time"
)

// memSettings is a concurrency-safe standalone settings store for the book tests.
type memSettings struct {
	mu sync.Mutex
	m  map[string]any
}

func newMemSettings() *memSettings { return &memSettings{m: map[string]any{}} }

func (s *memSettings) Setting(_ context.Context, key string, out any) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[key]
	if !ok {
		return false, nil
	}
	// The books always read map[string]Handover or map[string]QuoteRecord[int] in these tests.
	switch dst := out.(type) {
	case *map[string]Handover:
		src := v.(map[string]Handover)
		*dst = cloneMap(src)
	case *map[string]QuoteRecord[int]:
		src := v.(map[string]QuoteRecord[int])
		*dst = cloneQuoteMap(src)
	}
	return true, nil
}

func (s *memSettings) PutSetting(_ context.Context, key string, v any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch src := v.(type) {
	case map[string]Handover:
		s.m[key] = cloneMap(src)
	case map[string]QuoteRecord[int]:
		s.m[key] = cloneQuoteMap(src)
	}
	return nil
}

func cloneMap(src map[string]Handover) map[string]Handover {
	out := make(map[string]Handover, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

func cloneQuoteMap(src map[string]QuoteRecord[int]) map[string]QuoteRecord[int] {
	out := make(map[string]QuoteRecord[int], len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

func newTestHandoverBook(st *memSettings) *HandoverBook {
	b := &HandoverBook{}
	b.Bind(func() HandoverStore { return st }, nil)
	return b
}

func TestHandoverTransitionsAreIdempotentAndClaimsExpireOnResend(t *testing.T) {
	st := newMemSettings()
	b := newTestHandoverBook(st)
	id, forget := b.For("main", "lead", "Lead", "main", "m1")
	defer forget()

	if b.Set(id, HandoverAnswered, "", nil) {
		t.Fatal("answered before delivered must be refused")
	}
	if !b.Set(id, HandoverQueued, "", nil) {
		t.Fatal("pending -> queued")
	}
	if b.Set(id, HandoverQueued, "", nil) {
		t.Fatal("queued -> queued must not move again")
	}
	if !b.Set(id, HandoverDelivered, "", nil) {
		t.Fatal("queued -> delivered")
	}
	if b.Set(id, HandoverQueued, "", nil) {
		t.Fatal("delivered -> queued must be refused")
	}
	if !b.Set(id, HandoverAnswered, "", nil) {
		t.Fatal("delivered -> answered")
	}
	if b.Set(id, HandoverNotDelivered, HandoverGone, nil) {
		t.Fatal("answered -> not_delivered must be refused")
	}

	now := time.Now().UTC()
	e := Handover{ResentAt: now}
	if ClaimHolds(e, now.Add(-time.Nanosecond)) {
		t.Fatal("an answer from before the resend must not claim the hand-over")
	}
	if !ClaimHolds(e, now) {
		t.Fatal("an answer at the resend time still claims it")
	}
}

func TestHandoverBookConcurrentReadersAndChanges(t *testing.T) {
	st := newMemSettings()
	b := newTestHandoverBook(st)
	id, done := b.For("main", "lead", "Lead", "main", "m1")
	defer done()
	if !b.Set(id, HandoverQueued, "", nil) {
		t.Fatal("queue")
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				b.Entry(id)
				b.Kept(id)
				b.HandedWords("lead", "main", "m1")
				b.ToAnswer("main", "lead", func(string, string) (map[string][]time.Time, map[string]bool) {
					return nil, nil
				})
			}
		}()
	}
	wg.Wait()
}

func TestQuoteBookConcurrentKeepAndVerified(t *testing.T) {
	st := newMemSettings()
	b := &QuoteBook[int]{}
	b.Bind(func() HandoverStore { return st }, nil)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 30; j++ {
				b.Keep(context.Background(), "main", "m1", i)
				b.Verified(context.Background(), "main", "m1", nil)
				b.Supersede(context.Background(), func(v int) bool { return v == -1 })
			}
		}(i)
	}
	wg.Wait()
	if _, ok := b.Verified(context.Background(), "main", "m1", nil); !ok {
		t.Fatal("the kept quote disappeared")
	}
}

func TestHandoverToAnswerStaleReleaseDoesNotClearNewerClaim(t *testing.T) {
	st := newMemSettings()
	b := newTestHandoverBook(st)
	id, forget := b.For("main", "lead", "Lead", "main", "m1")
	defer forget()
	if !b.Set(id, HandoverQueued, "", nil) {
		t.Fatal("queue")
	}
	inDoubt := func(string, string) (map[string][]time.Time, map[string]bool) {
		return nil, map[string]bool{id: true}
	}

	got1, release1 := b.ToAnswer("lead", "main", inDoubt)
	if got1 != id {
		t.Fatalf("first ToAnswer = %q, want %q", got1, id)
	}

	// Simulate an earlier in-flight reply that predates a retry/resend.
	b.Mu.Lock()
	b.Replying[id] = time.Now().UTC().Add(-time.Second)
	b.Mu.Unlock()
	b.Retried(id)

	got2, release2 := b.ToAnswer("lead", "main", inDoubt)
	if got2 != id {
		t.Fatalf("second ToAnswer after Retried = %q, want %q", got2, id)
	}

	// The stale reply finishes and releases; it must not drop the newer reply's active claim.
	release1()

	if got3, release3 := b.ToAnswer("lead", "main", inDoubt); got3 != "" {
		release3()
		t.Fatalf("third ToAnswer double-claimed %q while second reply was still active", got3)
	}

	// Once the newer reply finishes, the hand-over is claimable again.
	release2()
	got4, release4 := b.ToAnswer("lead", "main", inDoubt)
	if got4 != id {
		t.Fatalf("ToAnswer after second release = %q, want %q", got4, id)
	}
	release4()
}

func TestHandoverHasOpenDoesNotClaim(t *testing.T) {
	b := newTestHandoverBook(newMemSettings())
	id, forget := b.For("main", "lead", "Lead", "main", "m1")
	defer forget()
	if !b.Set(id, HandoverDelivered, "", nil) {
		t.Fatal("deliver")
	}
	if b.HasOpen("main", "lead", nil) || b.HasOpen("other", "main", nil) || b.HasOpen("lead", "other", nil) {
		t.Fatal("only a reply to the original sender can answer")
	}
	for range 2 {
		if !b.HasOpen("lead", "main", nil) || b.Replying != nil || b.replyClaim != nil || b.replySeq != 0 {
			t.Fatal("checking a hand-over must leave claim state untouched")
		}
	}
	got, release := b.ToAnswer("lead", "main", nil)
	if got != id || b.HasOpen("lead", "main", nil) {
		t.Fatal("an in-flight answer must exclude the hand-over")
	}
	release()
	if !b.HasOpen("lead", "main", nil) {
		t.Fatal("release must reopen an unanswered hand-over")
	}
}

func TestHandoverConcurrentChecksAndClaims(t *testing.T) {
	b := newTestHandoverBook(newMemSettings())
	id, forget := b.For("main", "lead", "Lead", "main", "m1")
	defer forget()
	if !b.Set(id, HandoverDelivered, "", nil) {
		t.Fatal("deliver")
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 50 {
				if !b.HasOpen("lead", "main", nil) {
					continue
				}
				got, release := b.ToAnswer("lead", "main", nil)
				// A competing reply can win between the check and claim.
				if got != "" && (got != id || b.HasOpen("lead", "main", nil)) {
					t.Errorf("unexpected or non-exclusive claim %q", got)
				}
				release()
			}
		})
	}
	wg.Wait()
	if len(b.Replying) != 0 || len(b.replyClaim) != 0 || b.replySeq == 0 || !b.HasOpen("lead", "main", nil) {
		t.Fatalf("expected an open hand-over after %d claims, got %v, %v", b.replySeq, b.Replying, b.replyClaim)
	}
}
