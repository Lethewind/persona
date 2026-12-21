package transcriptindex

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/transcript/diskindex"
)

func diskindexMetaForTest(tb testing.TB, ino uint64, size int64, at time.Time) diskindex.Meta {
	tb.Helper()
	return diskindex.NewMeta(ino, size, at, at.Add(time.Second), 42, []byte{1})
}

func TestFlightGroupInvalidateCancelPreventsStalePublish(t *testing.T) {
	var fg FlightGroup[string, string]
	// Positive control: normal non-invalidated flight returns its value.
	if v, err := fg.Do(t.Context(), "ok", 5*time.Second, nil, func(_ context.Context) (string, error) {
		return "fresh-data", nil
	}); err != nil || v != "fresh-data" {
		t.Fatalf("normal flight = (%q, %v), want (\"fresh-data\", nil)", v, err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	type result struct {
		val string
		err error
	}
	resCh := make(chan result, 1)
	go func() {
		v, err := fg.Do(t.Context(), "k1", 5*time.Second, nil, func(_ context.Context) (string, error) {
			close(started)
			<-release
			// Even if the worker finishes with a nil error after cancellation, invalidated flights must never publish stale data.
			return "stale-data", nil
		})
		resCh <- result{v, err}
	}()
	<-started
	fg.InvalidateCancel(func(k string) bool { return k == "k1" })
	close(release)
	got := <-resCh
	if !errors.Is(got.err, context.Canceled) || got.val != "" {
		t.Fatalf("invalidated flight returned (%q, %v), want (\"\", context.Canceled)", got.val, got.err)
	}
}

func TestFlightGroupInvalidateThenInvalidateCancelCancelsDetachedWorker(t *testing.T) {
	var fg FlightGroup[string, string]
	started := make(chan struct{})
	workerCanceled := make(chan struct{})
	release := make(chan struct{})
	type result struct {
		val string
		err error
	}
	resCh := make(chan result, 1)
	go func() {
		v, err := fg.Do(t.Context(), "connA:sess1", 5*time.Second, nil, func(fctx context.Context) (string, error) {
			close(started)
			<-fctx.Done()
			close(workerCanceled)
			<-release
			return "", errors.New("stale pre-rotation error")
		})
		resCh <- result{v, err}
	}()
	<-started
	// Soft session invalidation detaches the key from future coalescing without cancelling the worker.
	fg.Invalidate(func(k string) bool { return k == "connA:sess1" })
	// Subsequent hard connection invalidation MUST still reach and cancel the detached worker.
	fg.InvalidateCancel(func(k string) bool { return k == "connA:sess1" })
	select {
	case <-workerCanceled:
	case <-time.After(3 * time.Second):
		t.Fatal("InvalidateCancel did not cancel worker previously detached by soft Invalidate")
	}
	close(release)
	got := <-resCh
	if !errors.Is(got.err, context.Canceled) || got.val != "" {
		t.Fatalf("detached invalidated flight returned (%q, %v), want (\"\", context.Canceled)", got.val, got.err)
	}
}
