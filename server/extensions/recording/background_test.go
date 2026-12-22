package recordingext

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type fakeBackgroundWriters struct {
	minutesStarted chan struct{}
	minutesGate    chan struct{}
	roundDone      chan struct{}

	mu      sync.Mutex
	maxima  map[string]int
	minutes int
}

func newFakeBackgroundWriters() *fakeBackgroundWriters {
	return &fakeBackgroundWriters{
		minutesStarted: make(chan struct{}, 8),
		minutesGate:    make(chan struct{}, 8),
		roundDone:      make(chan struct{}, 8),
		maxima:         make(map[string]int),
	}
}

func (f *fakeBackgroundWriters) lane(name string, max int) {
	f.mu.Lock()
	f.maxima[name] = max
	f.mu.Unlock()
}

func (f *fakeBackgroundWriters) WriteMinutes(ctx context.Context, max int) (int, error) {
	f.lane("minutes", max)
	f.mu.Lock()
	f.minutes++
	f.mu.Unlock()
	f.minutesStarted <- struct{}{}
	select {
	case <-f.minutesGate:
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	return 0, nil
}

func (f *fakeBackgroundWriters) TitleRecordings(_ context.Context, max int) (int, error) {
	f.lane("titles", max)
	return 0, nil
}

func (f *fakeBackgroundWriters) WriteDayRecaps(_ context.Context, max int) (int, error) {
	f.lane("write_recaps", max)
	return 0, nil
}

func (f *fakeBackgroundWriters) PushDayRecaps(_ context.Context, max int) (int, error) {
	f.lane("push_recaps", max)
	f.roundDone <- struct{}{}
	return 0, nil
}

func (f *fakeBackgroundWriters) batchLimits() map[string]int {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string]int, len(f.maxima))
	for name, max := range f.maxima {
		out[name] = max
	}
	return out
}

func waitBackgroundSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func TestBackgroundCoalescesChangesAndUsesBatchLimits(t *testing.T) {
	writers := newFakeBackgroundWriters()
	runner := newBackgroundRunner(writers, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runner.start(ctx)

	waitBackgroundSignal(t, writers.minutesStarted, "initial scan")
	for i := 0; i < 100; i++ {
		runner.wakeUp()
	}
	writers.minutesGate <- struct{}{}
	waitBackgroundSignal(t, writers.roundDone, "initial round completion")

	waitBackgroundSignal(t, writers.minutesStarted, "coalesced second scan")
	if queued := len(runner.wake); queued != 0 {
		t.Fatalf("queued wakeups = %d, want 0 after one coalesced rescan", queued)
	}
	writers.minutesGate <- struct{}{}
	waitBackgroundSignal(t, writers.roundDone, "second round completion")

	want := map[string]int{"minutes": 2, "titles": 2, "write_recaps": 1, "push_recaps": 1}
	got := writers.batchLimits()
	for lane, limit := range want {
		if got[lane] != limit {
			t.Errorf("%s batch limit = %d, want %d", lane, got[lane], limit)
		}
	}
}

func TestBackgroundDrainCancelAndResume(t *testing.T) {
	writers := newFakeBackgroundWriters()
	runner := newBackgroundRunner(writers, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runner.start(ctx)
	waitBackgroundSignal(t, writers.minutesStarted, "initial scan")

	canceled, cancelDrain := context.WithCancel(context.Background())
	cancelDrain()
	if err := runner.drain(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("drain with canceled context = %v, want context.Canceled", err)
	}
	paused, active := runner.status()
	if !paused || active != 1 {
		t.Fatalf("status after canceled drain = paused %v active %d, want true/1", paused, active)
	}

	writers.minutesGate <- struct{}{}
	waitBackgroundSignal(t, writers.roundDone, "blocked round completion")
	drained := make(chan error, 1)
	go func() { drained <- runner.drain(context.Background()) }()
	select {
	case err := <-drained:
		if err != nil {
			t.Fatalf("drain: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("drain did not finish after the active round returned")
	}
	paused, active = runner.status()
	if !paused || active != 0 {
		t.Fatalf("status after drain = paused %v active %d, want true/0", paused, active)
	}

	runner.resume()
	waitBackgroundSignal(t, writers.minutesStarted, "resumed scan")
	paused, active = runner.status()
	if paused || active != 1 {
		t.Fatalf("status after resume = paused %v active %d, want false/1", paused, active)
	}
	writers.minutesGate <- struct{}{}
	waitBackgroundSignal(t, writers.roundDone, "resumed round completion")
}
