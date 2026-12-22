package history

import (
	"context"
	"sync"
	"time"
)

// Default history lane rate limits:
// at most 2 concurrent model requests and at most 8 model requests per minute.
// These are the lane's conservative DEFAULTS (curate.DefaultHistoryLane); the
// configuration hard caps for the lane's own private limiter/gate are widened to
// concurrency 8 / RPM 60 (curate.HistoryConcurrencyCap/HistoryRPMCap) so the
// validated staged ramp 2/8 -> 3/12 -> 4/20 can be applied by configuration only.
const (
	DefaultExecConcurrency = 2
	DefaultExecRPM         = 8
	rpmWindow              = time.Minute
)

// ClockFunc is an injectable clock for deterministic limiter tests.
type ClockFunc func() time.Time

// SleepFunc waits d or returns ctx.Err when the context is cancelled. Tests
// inject a fake sleep that advances a manual clock.
type SleepFunc func(ctx context.Context, d time.Duration) error

func realSleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// slidingRPM is a deterministic sliding-window requests-per-minute limiter.
// It is safe for concurrent use. The admit hook (test-only) is invoked while
// the mutex is held immediately after a token is appended, with the new
// in-window count.
type slidingRPM struct {
	mu     sync.Mutex
	limit  int
	window time.Duration
	now    ClockFunc
	calls  []time.Time
	admit  func(inWindow int)
}

func newSlidingRPM(limit int, now ClockFunc) *slidingRPM {
	return newSlidingRPMWindow(limit, now, rpmWindow, nil)
}

func newSlidingRPMWindow(limit int, now ClockFunc, window time.Duration, admit func(int)) *slidingRPM {
	if limit <= 0 {
		limit = DefaultExecRPM
	}
	if now == nil {
		now = time.Now
	}
	if window <= 0 {
		window = rpmWindow
	}
	return &slidingRPM{limit: limit, window: window, now: now, admit: admit}
}

// wait blocks (via sleep) until a token is available, then records the call.
// The availability check and the append happen in ONE critical section, so
// concurrent waiters can never both pass the limit check and overshoot the
// RPM cap (TOCTOU fix). The sleep function is injected so tests never wait
// real minutes.
func (r *slidingRPM) wait(ctx context.Context, sleep SleepFunc) error {
	if sleep == nil {
		sleep = realSleep
	}
	for {
		r.mu.Lock()
		now := r.now()
		cutoff := now.Add(-r.window)
		kept := r.calls[:0]
		for _, t := range r.calls {
			if t.After(cutoff) {
				kept = append(kept, t)
			}
		}
		r.calls = kept
		if len(r.calls) < r.limit {
			r.calls = append(r.calls, now)
			if r.admit != nil {
				r.admit(len(r.calls))
			}
			r.mu.Unlock()
			return nil
		}
		// The oldest recorded call ages out at oldest + window.
		wait := r.calls[0].Add(r.window).Sub(now)
		if wait < 0 {
			wait = 0
		}
		r.mu.Unlock()

		if err := sleep(ctx, wait); err != nil {
			return err
		}
	}
}

// ModelGate enforces BOTH lane limits around every model request:
//   - a buffered semaphore caps in-flight calls at MaxConcurrency (default 2);
//   - a sliding one-minute window caps calls at MaxRPM (default 8).
//
// Acquire takes the concurrency slot FIRST and then the RPM token. If the RPM
// wait fails (e.g. context cancellation), the concurrency slot is released so
// a cancelled attempt leaks neither a semaphore slot nor an RPM quota.
// Acquire returns a release function the caller defers. The gate performs no
// I/O itself; the clock and sleep are injectable for deterministic tests.
type ModelGate struct {
	sem   chan struct{}
	rpm   *slidingRPM
	now   ClockFunc
	sleep SleepFunc
}

// NewModelGate builds a gate. Non-positive limits fall back to the locked
// defaults.
func NewModelGate(maxConcurrency, maxRPM int, now ClockFunc, sleep SleepFunc) *ModelGate {
	if maxConcurrency <= 0 {
		maxConcurrency = DefaultExecConcurrency
	}
	if now == nil {
		now = time.Now
	}
	return &ModelGate{
		sem:   make(chan struct{}, maxConcurrency),
		rpm:   newSlidingRPM(maxRPM, now),
		now:   now,
		sleep: sleep,
	}
}

// Concurrency returns the configured in-flight cap.
func (g *ModelGate) Concurrency() int { return cap(g.sem) }

// Acquire waits for a concurrency slot and then an RPM token. On success the
// returned release must be called when the model call finishes.
func (g *ModelGate) Acquire(ctx context.Context) (func(), error) {
	select {
	case g.sem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err := g.rpm.wait(ctx, g.sleep); err != nil {
		<-g.sem
		return nil, err
	}
	return func() { <-g.sem }, nil
}

// activeCalls is a test/observability helper reporting the current semaphore
// occupancy (best-effort, non-blocking).
func (g *ModelGate) activeCalls() int { return len(g.sem) }
