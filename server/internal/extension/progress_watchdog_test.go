package extension

import (
	"context"
	"errors"
	"io"
	"testing"
	"testing/synctest"
	"time"
)

type watchdogTest struct {
	ctx    context.Context
	writer io.Writer
	stop   func() bool
	count  *int64
}

func testWatchdogs(t *testing.T, check func(*testing.T, watchdogTest)) {
	t.Helper()
	t.Run("watchDownload", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, pw, stop := watchDownload(t.Context(), io.Discard, 1024)
			defer stop()
			check(t, watchdogTest{ctx, pw, stop, &pw.n})
		})
	})
	t.Run("watchTool", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, tw, stop := watchTool(t.Context(), "tool", io.Discard)
			defer stop()
			check(t, watchdogTest{ctx, tw, stop, &tw.n})
		})
	})
}

func TestProgressWatchdogStallCancelsContext(t *testing.T) {
	testWatchdogs(t, func(t *testing.T, w watchdogTest) {
		time.Sleep(StallAfter / 2) // sleep-ok: advance the virtual clock before progress
		if _, err := w.writer.Write([]byte("head")); err != nil {
			t.Fatal(err)
		}
		time.Sleep(StallAfter * 3 / 4) // sleep-ok: cross the original deadline in virtual time
		synctest.Wait()
		if w.ctx.Err() != nil {
			t.Fatal("a positive write did not extend the deadline")
		}
		select {
		case <-w.ctx.Done():
		case <-time.After(StallAfter):
			t.Fatal("watchdog did not cancel after a stall")
		}
		if !errors.Is(w.ctx.Err(), context.Canceled) || !w.stop() {
			t.Fatalf("expected a stall cancellation, got %v", w.ctx.Err())
		}
	})
}

func TestProgressWatchdogPostStopWriteDoesNotRearmTimer(t *testing.T) {
	testWatchdogs(t, func(t *testing.T, w watchdogTest) {
		if w.stop() {
			t.Fatal("watchdog reported a stall before its deadline")
		}
		if n, err := w.writer.Write([]byte("late")); n != 4 || err != nil {
			t.Fatalf("late write returned (%d, %v)", n, err)
		}
		time.Sleep(2 * StallAfter) // sleep-ok: advance the virtual clock past any rearmed timer
		synctest.Wait()
		if w.stop() {
			t.Fatal("post-stop write triggered a late stall")
		}
		if *w.count != 0 {
			t.Fatalf("late write changed the final count to %d", *w.count)
		}
	})
}

func TestProgressWatchdogZeroByteWriteDoesNotResetTimer(t *testing.T) {
	testWatchdogs(t, func(t *testing.T, w watchdogTest) {
		time.Sleep(StallAfter * 3 / 4) // sleep-ok: place an empty write before the virtual deadline
		if n, err := w.writer.Write(nil); n != 0 || err != nil {
			t.Fatalf("empty write returned (%d, %v)", n, err)
		}
		time.Sleep(StallAfter / 2) // sleep-ok: cross only the original virtual deadline
		synctest.Wait()
		if !errors.Is(w.ctx.Err(), context.Canceled) || !w.stop() {
			t.Fatalf("zero-byte write postponed cancellation (err=%v)", w.ctx.Err())
		}
	})
}

func TestProgressWatchdogConcurrentWriteAndStopRace(t *testing.T) {
	testWatchdogs(t, func(t *testing.T, w watchdogTest) {
		started := make(chan struct{})
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = w.writer.Write([]byte("head"))
			close(started)
			for range 40 {
				_, _ = w.writer.Write([]byte("chunk"))
			}
		}()
		<-started
		stalled := w.stop()
		// The caller reads the final count immediately after stop returns.
		final := *w.count
		<-done
		if stalled || !errors.Is(w.ctx.Err(), context.Canceled) {
			t.Fatalf("stop returned stalled=%v, context error=%v", stalled, w.ctx.Err())
		}
		if final != *w.count {
			t.Fatalf("count changed after stop from %d to %d", final, *w.count)
		}
	})
}
