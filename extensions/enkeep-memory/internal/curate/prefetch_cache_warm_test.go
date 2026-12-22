package curate

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
)

// warmGateModel can block selected calls so tests can observe whether later jobs are released.
type warmGateModel struct {
	firstStarted  chan struct{}
	secondStarted chan struct{}
	thirdStarted  chan struct{}
	releaseFirst  chan struct{}
	releaseSecond chan struct{}
	failFirst     bool
	supportCache  bool
	blockFirst    bool
	blockSecond   bool
	calls         atomic.Int32

	mu       sync.Mutex
	requests []model.Request
}

func (m *warmGateModel) CacheSystemSupported() bool { return m.supportCache }

func (m *warmGateModel) Complete(ctx context.Context, r model.Request) (model.Response, error) {
	n := m.calls.Add(1)
	m.mu.Lock()
	m.requests = append(m.requests, r)
	m.mu.Unlock()
	switch n {
	case 1:
		close(m.firstStarted)
		if m.blockFirst {
			select {
			case <-m.releaseFirst:
				if m.failFirst {
					return model.Response{}, errors.New("synthetic first-call failure")
				}
			case <-ctx.Done():
				return model.Response{}, ctx.Err()
			}
		}
	case 2:
		close(m.secondStarted)
		if m.blockSecond {
			select {
			case <-m.releaseSecond:
			case <-ctx.Done():
				return model.Response{}, ctx.Err()
			}
		}
	case 3:
		close(m.thirdStarted)
	}
	return model.Response{Text: `{}`, InTokens: 12, OutTokens: 3, CacheReadTokens: 7, CacheWriteTokens: 2}, nil
}

func newWarmGateModel(failFirst bool) *warmGateModel {
	return &warmGateModel{
		firstStarted:  make(chan struct{}),
		secondStarted: make(chan struct{}),
		thirdStarted:  make(chan struct{}),
		releaseFirst:  make(chan struct{}),
		releaseSecond: make(chan struct{}),
		failFirst:     failFirst,
		supportCache:  true,
		blockFirst:    true,
	}
}

func newTestPrefetchWindow(t *testing.T, ctx context.Context, c *Curator, day string, admitted []triage.Decision, byRef map[string]*Unit) *prefetchWindow {
	t.Helper()
	metered := &model.Metered{Model: c.Model, Usage: c.St, Day: day}
	b := c.builder(day, []string{"Synthetic Owner"})
	k := &known{people: map[string]string{}, projects: map[string]string{}, byName: map[string][]string{}}
	return c.newPrefetchWindow(ctx, day, metered, admitted, byRef, b, []string{"Synthetic Owner"}, k, nil, nil, nil, prefetchOpts{})
}

func admitAllUnits(units []Unit) ([]triage.Decision, map[string]*Unit) {
	admitted := make([]triage.Decision, 0, len(units))
	byRef := make(map[string]*Unit, len(units))
	for i := range units {
		u := &units[i]
		byRef[u.Ref] = u
		shown := make(map[int]bool, len(u.Lines))
		for _, l := range u.Lines {
			shown[l.N] = true
		}
		admitted = append(admitted, triage.Decision{Chat: u.Ref, Action: triage.Include, Tier: triage.TierOwn, Shown: shown})
	}
	return admitted, byRef
}

func waitSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func prefetchFixture(t *testing.T, ctx context.Context, prefix string, n int, transport model.Model) (*Curator, []triage.Decision, map[string]*Unit) {
	t.Helper()
	const day = "2026-12-13"
	kb := buildSynthOrchardKB(t, day, prefix, n)
	c := newSynthPrefetchCurator(t, kb, transport, 4)
	units, _, err := c.unitsWithStats(ctx, day)
	if err != nil {
		t.Fatal(err)
	}
	admitted, byRef := admitAllUnits(units)
	return c, admitted, byRef
}

func TestPrefetchWarmFirstRestoresConcurrencyAfterFirstCall(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	const day = "2026-12-13"
	transport := newWarmGateModel(false)
	transport.blockSecond = true
	c, admitted, byRef := prefetchFixture(t, ctx, "warm-order", 3, transport)
	pw := newTestPrefetchWindow(t, ctx, c, day, admitted, byRef)
	defer pw.Close()

	waitSignal(t, transport.firstStarted, "first call")
	select {
	case <-transport.secondStarted:
		t.Fatal("second call started before the first finished")
	case <-time.After(40 * time.Millisecond):
	}
	close(transport.releaseFirst)
	waitSignal(t, transport.secondStarted, "second call")

	// Once the warm-up is over, later jobs must be handed out while the second call is still running.
	waitSignal(t, transport.thirdStarted, "third call before second finishes")
	close(transport.releaseSecond)
	pw.Close()

	transport.mu.Lock()
	defer transport.mu.Unlock()
	if len(transport.requests) != 3 {
		t.Fatalf("calls = %d, want 3", len(transport.requests))
	}
	for _, r := range transport.requests {
		if !r.CacheSystem {
			t.Fatal("multi-unit daily request did not opt into the system cache")
		}
	}
	foundCacheUsage := false
	for _, u := range c.St.S.Usage {
		if u != nil && u.Step == "daily" && u.CacheRead > 0 && u.CacheWrite > 0 {
			foundCacheUsage = true
		}
	}
	if !foundCacheUsage {
		t.Fatalf("prefetch usage did not retain cache tokens: %#v", c.St.S.Usage)
	}
}

func TestPrefetchWithoutCacheCapabilityDoesNotDelaySecondCall(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	const day = "2026-12-13"
	transport := newWarmGateModel(false)
	transport.supportCache = false
	c, admitted, byRef := prefetchFixture(t, ctx, "warm-old-hub", 2, transport)
	pw := newTestPrefetchWindow(t, ctx, c, day, admitted, byRef)
	defer pw.Close()

	if pw.warmFirst {
		t.Fatal("warm-up must be off when the hub lacks the cache capability")
	}
	waitSignal(t, transport.firstStarted, "blocked first call")
	// The first call is still blocked; a second call starting now proves there is no warm-up wait.
	waitSignal(t, transport.secondStarted, "second call without waiting for first")
	close(transport.releaseFirst)
	pw.Close()
}

func TestPrefetchWarmFirstReleasesAfterFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	const day = "2026-12-13"
	transport := newWarmGateModel(true)
	c, admitted, byRef := prefetchFixture(t, ctx, "warm-failure", 2, transport)
	pw := newTestPrefetchWindow(t, ctx, c, day, admitted, byRef)
	defer pw.Close()

	waitSignal(t, transport.firstStarted, "failing first call")
	close(transport.releaseFirst)
	waitSignal(t, transport.secondStarted, "second call after first failure")
	pw.Close()
}

func TestPrefetchWarmFirstCancellationDoesNotDeadlock(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	const day = "2026-12-13"
	transport := newWarmGateModel(false)
	c, admitted, byRef := prefetchFixture(t, ctx, "warm-cancel", 2, transport)
	pw := newTestPrefetchWindow(t, ctx, c, day, admitted, byRef)

	waitSignal(t, transport.firstStarted, "first call")
	cancel()
	done := make(chan struct{})
	go func() {
		pw.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("prefetch Close deadlocked after cancellation")
	}
}

func TestPrefetchWarmFirstSingleAndEmptyPass(t *testing.T) {
	for _, n := range []int{0, 1} {
		t.Run(map[int]string{0: "empty", 1: "single"}[n], func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			const day = "2026-12-13"
			transport := newWarmGateModel(false)
			transport.blockFirst = false
			var admitted []triage.Decision
			byRef := map[string]*Unit{}
			c := newSynthPrefetchCurator(t, buildSynthOrchardKB(t, day, "warm-small", max(1, n)), transport, 4)
			if n == 1 {
				units, _, err := c.unitsWithStats(ctx, day)
				if err != nil {
					t.Fatal(err)
				}
				admitted, byRef = admitAllUnits(units)
			}
			pw := newTestPrefetchWindow(t, ctx, c, day, admitted, byRef)
			if n == 1 {
				waitSignal(t, transport.firstStarted, "single call")
			}
			closed := make(chan struct{})
			go func() {
				pw.Close()
				close(closed)
			}()
			select {
			case <-closed:
			case <-time.After(5 * time.Second):
				t.Fatal("Close did not finish")
			}
			if n == 1 {
				transport.mu.Lock()
				defer transport.mu.Unlock()
				if len(transport.requests) != 1 || transport.requests[0].CacheSystem {
					t.Fatalf("single-unit request = %#v, want one call with cache off", transport.requests)
				}
			}
		})
	}
}
