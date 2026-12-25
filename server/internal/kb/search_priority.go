package kb

import (
	"context"
	"sync/atomic"
	"time"
)

// Foreground searches share the same disks and CPU as the index. At most two scans run at once; further callers wait
// with their own context instead of adding more parallel stat/read workers. Active callers include queued ones, so
// the index yields as soon as a search arrives, before it holds any index lock.
const (
	foregroundSearchSlots = 2
	// ForegroundSearchBudget is the assistant's own ceiling for one interactive KB query, below the MCP read-only
	// caller's 60 s deadline. It leaves time to return the matches gathered so far instead of losing the whole call.
	ForegroundSearchBudget = 30 * time.Second
	searchWaitLogAfter     = 2 * time.Second
	searchSlowLogAfter     = 5 * time.Second
)

type searchGate struct {
	slots  chan struct{}
	active atomic.Int64
	last   atomic.Int64 // UnixNano of the latest search arrival
}

func (e *Engine) searchGateState() *searchGate {
	if g := e.Store.searchGate.Load(); g != nil {
		return g
	}
	g := &searchGate{slots: make(chan struct{}, foregroundSearchSlots)}
	if e.Store.searchGate.CompareAndSwap(nil, g) {
		return g
	}
	return e.Store.searchGate.Load()
}

type backgroundSearchKey struct{}
type searchSlotKey struct{}

type searchSlotLease struct {
	gate *searchGate
	held atomic.Bool
}

func searchSlotFromContext(ctx context.Context) *searchSlotLease {
	if ctx == nil {
		return nil
	}
	v, _ := ctx.Value(searchSlotKey{}).(*searchSlotLease)
	return v
}

// parkSearchSlot releases the caller's foreground scan slot while waiting on an
// in-flight hybrid view build, then reacquires a slot before resuming work.
// Keeping g.active incremented ensures background lanes continue to yield.
func parkSearchSlot(ctx context.Context, purged, first, second <-chan struct{}) bool {
	lease := searchSlotFromContext(ctx)
	if lease != nil && lease.held.CompareAndSwap(true, false) {
		<-lease.gate.slots
	}
	select {
	case <-purged:
		return false
	case <-ctx.Done():
		return false
	case <-first:
	case <-second:
	}
	if lease == nil {
		return true
	}
	select {
	case lease.gate.slots <- struct{}{}:
		lease.held.Store(true)
		if ctx.Err() != nil {
			if lease.held.CompareAndSwap(true, false) {
				<-lease.gate.slots
			}
			return false
		}
		return true
	case <-purged:
		return false
	case <-ctx.Done():
		return false
	}
}

// WithBackgroundSearch marks ctx as a non-interactive search (such as an extension RPC read). It still shares the
// concurrent scan-slot cap so background searches cannot stampede disk I/O, but it does not stamp foreground search
// activity (SearchActive / LastSearchAt) or suppress background KB lanes.
func WithBackgroundSearch(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, backgroundSearchKey{}, true)
}

func isBackgroundSearch(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(backgroundSearchKey{}).(bool)
	return v
}

// beginSearch reserves one scan slot. Foreground callers also stamp SearchActive and LastSearchAt so background
// lanes yield; callers carrying WithBackgroundSearch skip foreground activity marking. The returned release is
// idempotent. A caller whose context ends while queued stops before reading any file.
func (e *Engine) beginSearch(ctx context.Context) (func(), error) {
	_, release, err := e.beginSearchContext(ctx)
	return release, err
}

func (e *Engine) beginSearchContext(ctx context.Context) (context.Context, func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	g := e.searchGateState()
	bg := isBackgroundSearch(ctx)
	stats := searchStatsFromContext(ctx)
	start := time.Now()
	if !bg {
		g.last.Store(start.UnixNano())
		g.active.Add(1)
	}
	lease := &searchSlotLease{gate: g}
	release := func() {
		if lease.held.CompareAndSwap(true, false) {
			<-g.slots
		}
		if !bg {
			g.active.Add(-1)
		}
	}
	if err := ctx.Err(); err != nil {
		stats.waitSlotDone(start)
		if !bg {
			g.active.Add(-1)
		}
		return ctx, func() {}, err
	}
	select {
	case g.slots <- struct{}{}:
		lease.held.Store(true)
	case <-ctx.Done():
		stats.waitSlotDone(start)
		if !bg {
			g.active.Add(-1)
		}
		return ctx, func() {}, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		stats.waitSlotDone(start)
		release()
		return ctx, func() {}, err
	}
	stats.waitSlotDone(start)
	if waited := time.Since(start); waited >= searchWaitLogAfter {
		e.logf("search: waited %s for a foreground scan slot (active %d)", waited.Round(time.Millisecond), g.active.Load())
	}
	var once atomic.Bool
	return context.WithValue(ctx, searchSlotKey{}, lease), func() {
		if once.CompareAndSwap(false, true) {
			release()
		}
	}, nil
}

// SearchActive reports whether a foreground search is running or waiting for a slot.
func (e *Engine) SearchActive() bool {
	g := e.Store.searchGate.Load()
	return g != nil && g.active.Load() > 0
}

// LastSearchAt is when the latest foreground search arrived; zero before the first one. The assistant's background
// gate treats a recent search as foreground activity even after the scan itself finished.
func (e *Engine) LastSearchAt() time.Time {
	g := e.Store.searchGate.Load()
	if g == nil {
		return time.Time{}
	}
	n := g.last.Load()
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(0, n)
}

// SetBackgroundWait installs the assistant's cooperative pressure gate for index updates. It is set once when a
// writable engine is opened, before the lane loop uses it; nil restores standalone behavior.
func (e *Engine) SetBackgroundWait(wait func(context.Context) error) { e.backgroundWait = wait }

// yieldBackground is called by an index update only where it holds no search-index lock.
func (e *Engine) yieldBackground(ctx context.Context) error {
	if e.backgroundWait == nil {
		return nil
	}
	return e.backgroundWait(ctx)
}

func (e *Engine) logSlowSearch(stats *searchRunStats, hits, matched int, reason, cause string) {
	if stats == nil {
		return
	}
	threshold := e.searchSlowAfter
	if threshold == 0 {
		threshold = searchSlowLogAfter
	}
	if time.Since(stats.started) < threshold {
		return
	}
	// Counts, durations and closed enums only: never the query, a path or a document's text.
	e.logf("%s", stats.slowLine(hits, matched, reason, cause))
}

// logSearchPhase names a slow phase without the query, a file path or an identity. It lets an operator tell a
// blocked directory walk, recording snapshot or index-state read from ordinary file scanning.
func (e *Engine) logSearchPhase(phase string, took time.Duration) {
	if took < searchWaitLogAfter {
		return
	}
	e.logf("search: %s took %s", phase, took.Round(time.Millisecond))
}
