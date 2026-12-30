package meetingroom

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestAskBookConcurrentSettersAndLifecycle(t *testing.T) {
	b := newAskBook()
	base := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	var tick atomic.Int64

	const workers = 12
	const iters = 30
	ready := make(chan struct{})
	var wg sync.WaitGroup

	// Concurrent clock and dedup window mutators.
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			<-ready
			for i := 0; i < iters; i++ {
				offset := time.Duration(tick.Add(1)) * time.Second
				b.SetClock(func() time.Time { return base.Add(offset) })
				if (worker+i)%2 == 0 {
					b.SetDedupWindow(time.Minute)
				} else {
					b.SetDedupWindow(30 * time.Second)
				}
			}
		}(w)
	}

	// Concurrent ask lifecycle workers (start -> answerFor -> finishFor).
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			<-ready
			recID := fmt.Sprintf("rec-concurrent-%d", worker%3)
			for i := 0; i < iters; i++ {
				id := uuidFor(worker*1000 + i + 1)
				now := base.Add(time.Duration(tick.Add(1)) * time.Second)
				a, err := ParseAsk(AskRequest{
					ID:          id,
					RecordingID: recID,
					Question:    fmt.Sprintf("concurrent question %d %d", worker, i%4),
				})
				if err != nil {
					t.Errorf("ParseAsk: %v", err)
					return
				}
				got, ch, _, err := b.start(a, now)
				if err != nil {
					continue
				}
				if got != nil && ch != nil && got.ID == a.ID {
					b.answerFor(recID, a.ID, "answer", nil, now)
					b.finishFor(recID, a.ID, ch)
				}
			}
		}(w)
	}

	close(ready)
	wg.Wait()

	for r := 0; r < 3; r++ {
		recID := fmt.Sprintf("rec-concurrent-%d", r)
		if n := b.runningCount(recID); n != 0 {
			t.Fatalf("recording %s runningCount = %d, want 0 after wait", recID, n)
		}
	}
}

func TestQuestionDedupPrunesExpiredAndHandlesBackwardClock(t *testing.T) {
	t0 := time.Date(2026, 12, 30, 11, 0, 0, 0, time.UTC)
	window := time.Minute

	t.Run("blocked and note prune expired entries while retaining active ones", func(t *testing.T) {
		d := newQuestionDedup(window)
		for i := 0; i < 8; i++ {
			rec := fmt.Sprintf("rec-%d", i%3)
			d.note(askDedupKey(rec, fmt.Sprintf("old question %d", i)), uuidFor(i+1), t0)
		}
		activeKey := askDedupKey("rec-1", "active question")
		d.note(activeKey, uuidFor(100), t0.Add(30*time.Second))

		if !d.blocked(activeKey, t0.Add(45*time.Second)) {
			t.Fatal("active key inside cooldown should be blocked")
		}

		// Advancing to t0 + window expires the t0 entries, while activeKey (noted at t0+30s) stays active.
		tExpired := t0.Add(window)
		probedKey := askDedupKey("rec-0", "old question 0")
		if d.blocked(probedKey, tExpired) {
			t.Fatal("expired key should not be blocked")
		}
		d.mu.Lock()
		_, hasProbedLast := d.last[probedKey]
		_, hasProbedLatest := d.latest[probedKey]
		d.mu.Unlock()
		if hasProbedLast || hasProbedLatest {
			t.Fatalf("probed expired key was not pruned: last=%v latest=%v", hasProbedLast, hasProbedLatest)
		}

		freshKey := askDedupKey("rec-2", "fresh question")
		d.note(freshKey, uuidFor(200), tExpired)

		d.mu.Lock()
		lastLen := len(d.last)
		latestLen := len(d.latest)
		_, hasActive := d.last[activeKey]
		_, hasFresh := d.last[freshKey]
		d.mu.Unlock()

		if lastLen != 2 || latestLen != 2 || !hasActive || !hasFresh {
			t.Fatalf("unexpected retained dedup state after sweep: last=%d latest=%d hasActive=%v hasFresh=%v",
				lastLen, latestLen, hasActive, hasFresh)
		}
	})

	t.Run("backward clock does not panic or prune future-timestamped entry", func(t *testing.T) {
		d := newQuestionDedup(window)
		t1 := t0.Add(2 * time.Minute)
		key := askDedupKey("rec-clock", "clock question")
		d.note(key, uuidFor(300), t1)

		if d.blocked(key, t1.Add(-10*time.Second)) {
			t.Fatal("backward clock step must not block")
		}

		// Trigger sweep at a backward timestamp: entry at t1 must remain untouched.
		otherKey := askDedupKey("rec-clock", "earlier question")
		d.note(otherKey, uuidFor(301), t1.Add(-5*time.Second))

		d.mu.Lock()
		_, hasKey := d.last[key]
		_, hasKeyLatest := d.latest[key]
		d.mu.Unlock()
		if !hasKey || !hasKeyLatest {
			t.Fatal("backward clock sweep falsely deleted entry from later timestamp")
		}
		if !d.blocked(key, t1.Add(10*time.Second)) {
			t.Fatal("entry at t1 should still block at t1+10s")
		}
	})

	t.Run("non-positive window sweeps existing entries and retains none", func(t *testing.T) {
		d := newQuestionDedup(window)
		d.note(askDedupKey("rec-0", "q1"), uuidFor(400), t0)
		d.setWindow(0)
		d.note(askDedupKey("rec-0", "q2"), uuidFor(401), t0.Add(time.Second))

		d.mu.Lock()
		lastLen, latestLen := len(d.last), len(d.latest)
		d.mu.Unlock()
		if lastLen != 0 || latestLen != 0 {
			t.Fatalf("expected empty dedup maps when window<=0, got last=%d latest=%d", lastLen, latestLen)
		}
	})

	t.Run("askBook start prunes expired dedup entries across recordings", func(t *testing.T) {
		b := newAskBook()
		b.SetDedupWindow(window)
		for i := 0; i < 6; i++ {
			recID := fmt.Sprintf("rec-book-%d", i%3)
			a, err := ParseAsk(AskRequest{
				ID:          uuidFor(500 + i),
				RecordingID: recID,
				Question:    fmt.Sprintf("book question %d", i),
			})
			if err != nil {
				t.Fatal(err)
			}
			_, ch, created, err := b.start(a, t0)
			if err != nil || !created || ch == nil {
				t.Fatalf("start %d: created=%v ch=%v err=%v", i, created, ch, err)
			}
			b.answerFor(recID, a.ID, "done", nil, t0)
			b.finishFor(recID, a.ID, ch)
		}

		fresh, err := ParseAsk(AskRequest{
			ID:          uuidFor(600),
			RecordingID: "rec-book-0",
			Question:    "fresh book question",
		})
		if err != nil {
			t.Fatal(err)
		}
		_, ch, created, err := b.start(fresh, t0.Add(window))
		if err != nil || !created || ch == nil {
			t.Fatalf("start fresh: created=%v ch=%v err=%v", created, ch, err)
		}
		b.finishFor("rec-book-0", fresh.ID, ch)

		b.dedup.mu.Lock()
		lastLen := len(b.dedup.last)
		latestLen := len(b.dedup.latest)
		_, hasFresh := b.dedup.last[askDedupKey("rec-book-0", fresh.QuestionNorm)]
		b.dedup.mu.Unlock()
		if lastLen != 1 || latestLen != 1 || !hasFresh {
			t.Fatalf("askBook dedup maps not pruned: last=%d latest=%d hasFresh=%v", lastLen, latestLen, hasFresh)
		}
	})
}
