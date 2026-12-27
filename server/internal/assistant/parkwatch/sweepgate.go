package parkwatch

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// SweepGate lets one watch sweep run at a time without dropping a request that comes while one runs: the request is
// kept as a single flag and the running sweep goes round once more when it ends, so any number of requests during a
// sweep cost at most one more sweep. Nothing goes round again while the caller is stopping. The zero SweepGate is
// ready to use.
type SweepGate struct {
	run   sync.Mutex  // held while a sweep runs
	again atomic.Bool // a request came that no sweep has taken yet
}

// Request asks for a sweep. True: the caller now holds the gate and runs sweeps while Next says so. False: a sweep is
// running and will go round once more for this request.
func (g *SweepGate) Request() bool {
	g.Again(true)
	return g.run.TryLock()
}

// Again lets the holder queue another pass without clearing a concurrent request.
func (g *SweepGate) Again(more bool) {
	if more {
		g.again.Store(true)
	}
}

// Next is asked by the holder before each sweep: true takes the pending request (run one sweep, then ask again);
// false has let the gate go. A request that came just as the holder let go is taken here, not left for the next one.
func (g *SweepGate) Next(stopping func() bool) bool {
	for {
		if !stopping() && g.again.CompareAndSwap(true, false) {
			return true
		}
		g.run.Unlock()
		if stopping() || !g.again.Load() || !g.run.TryLock() {
			return false
		}
	}
}

// Run is the holder's loop after Request said true: each pass takes the pending request first and only then reads the
// clock, so a pass never runs at a time earlier than a request it took (a request is written, with its own time, before
// it is made; a later request finds the flag cleared and gets a pass of its own). asked, the time the first caller
// gave, is a floor: no pass runs at an earlier time (a test may give a time of its own).
// A full batch requests another pass with a fresh budget. Bound self-requests only, so a tick still gets its turn.
func (g *SweepGate) Run(ctx context.Context, stopping func() bool, asked time.Time, clock func() time.Time, pass func(context.Context, time.Time) bool) {
	const maxFullPasses = 8
	full := 0
	for g.Next(stopping) {
		at := clock()
		if asked.After(at) {
			at = asked
		}
		bounded, cancel := context.WithTimeout(ctx, 150*time.Second)
		more := pass(bounded, at)
		cancel()
		if !more {
			full = 0
			continue
		}
		full++
		g.Again(full < maxFullPasses)
	}
}

// Wait returns once no sweep runs (shutdown drains with it after stopping).
func (g *SweepGate) Wait() {
	g.run.Lock()
	g.run.Unlock()
}
