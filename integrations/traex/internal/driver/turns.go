package driver

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/integrations/traex/internal/apprun"
)

// turnTracker correlates turn/completed notifications with interrupt calls so
// session.interrupt can resolve settled:true only after the turn really ends.
//
// A completion can race the StartTurn response that hands the driver the turn
// id: the app-server may emit turn/completed before the driver registers the
// id. complete therefore creates and closes the signal for an unknown id, and
// register reuses an already-finished signal. Turns are scoped to a monotonic
// app-server generation so an exiting subprocess settles only its own turns
// (and any late registrations for that dead generation) without disturbing a
// replacement subprocess. Closed signals are pruned after a grace period so a
// long-lived driver does not retain one channel per turn.
type turnTracker struct {
	mu         sync.Mutex
	signals    map[string]*turnSignal
	nextGen    uint64
	closedGens map[uint64]struct{}
	threadGen  map[string]uint64
	activeApp  *apprun.Server
	activeGen  uint64
}

type turnSignal struct {
	gen      uint64
	done     chan struct{}
	once     sync.Once
	closedAt time.Time
}

func newTurnTracker() *turnTracker {
	return &turnTracker{
		signals:    map[string]*turnSignal{},
		closedGens: map[uint64]struct{}{},
		threadGen:  map[string]uint64{},
	}
}

func newTurnSignal(gen uint64) *turnSignal {
	return &turnSignal{gen: gen, done: make(chan struct{})}
}

// installApp allocates a fresh generation for app and records it as active.
func (t *turnTracker) installApp(app *apprun.Server) uint64 {
	if t == nil || app == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.nextGen++
	t.activeApp = app
	t.activeGen = t.nextGen
	return t.activeGen
}

// activeGeneration returns the generation assigned to app if it is currently
// installed, or 0 otherwise.
func (t *turnTracker) activeGeneration(app *apprun.Server) uint64 {
	if t == nil || app == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.activeApp == app {
		return t.activeGen
	}
	return 0
}

// markThreadLoaded records that threadID has been created or resumed in
// app-server generation gen so subsequent sends on the same subprocess can
// skip thread/resume while a replacement subprocess re-attaches it.
func (t *turnTracker) markThreadLoaded(gen uint64, threadID string) {
	if t == nil || gen == 0 || threadID == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, dead := t.closedGens[gen]; dead {
		return
	}
	if t.threadGen == nil {
		t.threadGen = map[string]uint64{}
	}
	t.threadGen[threadID] = gen
}

// isThreadLoaded reports whether threadID is currently loaded in live
// app-server generation gen.
func (t *turnTracker) isThreadLoaded(gen uint64, threadID string) bool {
	if t == nil || gen == 0 || threadID == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, dead := t.closedGens[gen]; dead {
		return false
	}
	return t.threadGen[threadID] == gen
}

// forgetThread removes threadID from the loaded-thread set (e.g. on close).
func (t *turnTracker) forgetThread(threadID string) {
	if t == nil || threadID == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.threadGen, threadID)
}

// register creates the completion signal for a turn scoped to the currently
// active app-server generation (or generation 0 when no app is installed).
func (t *turnTracker) register(turnID string) {
	if t == nil || turnID == "" {
		return
	}
	t.mu.Lock()
	gen := t.activeGen
	t.mu.Unlock()
	t.registerGen(gen, turnID)
}

// registerGen creates the completion signal for a turn belonging to app-server
// generation gen. If gen has already exited, the turn is settled immediately so
// a late registration after a crash flush cannot wedge quiet() at false.
func (t *turnTracker) registerGen(gen uint64, turnID string) {
	if t == nil || turnID == "" {
		return
	}
	now := time.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	if gen != 0 {
		if _, dead := t.closedGens[gen]; dead {
			if sig, ok := t.signals[turnID]; ok && sig.gen == gen {
				sig.close(now)
				delete(t.signals, turnID)
			}
			t.pruneLocked(now)
			return
		}
	}
	sig, ok := t.signals[turnID]
	if !ok || (gen != 0 && sig.gen != 0 && sig.gen != gen) {
		t.signals[turnID] = newTurnSignal(gen)
	} else if gen != 0 && sig.gen == 0 {
		sig.gen = gen
	}
	t.pruneLocked(now)
}

// complete signals a turn's completion, creating the signal if the
// notification arrived before registration. Duplicate completions are safe.
func (t *turnTracker) complete(turnID string) {
	if t == nil || turnID == "" {
		return
	}
	now := time.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	sig, ok := t.signals[turnID]
	if !ok {
		sig = newTurnSignal(0)
		t.signals[turnID] = sig
	}
	sig.close(now)
}

// closeGeneration marks app-server generation gen as exited and settles every
// turn belonging to gen without disturbing turns from any replacement
// generation. Subsequent registerGen calls for gen settle immediately.
func (t *turnTracker) closeGeneration(gen uint64) {
	if t == nil || gen == 0 {
		return
	}
	now := time.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closedGens[gen] = struct{}{}
	for id, sig := range t.signals {
		if sig.gen == gen {
			sig.close(now)
			delete(t.signals, id)
		}
	}
	for tid, g := range t.threadGen {
		if g == gen {
			delete(t.threadGen, tid)
		}
	}
}

// completeAll closes every currently registered turn signal. Used on full
// driver shutdown so no waiter or quiet() check can remain blocked.
func (t *turnTracker) completeAll() {
	if t == nil {
		return
	}
	now := time.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.activeGen != 0 {
		t.closedGens[t.activeGen] = struct{}{}
	}
	for id, sig := range t.signals {
		sig.close(now)
		delete(t.signals, id)
	}
	clear(t.threadGen)
}

func (s *turnSignal) close(now time.Time) {
	s.once.Do(func() {
		s.closedAt = now
		close(s.done)
	})
}

// wait blocks until the turn completes, the context ends, or the timeout
// elapses. It reports whether the turn completed. A turn with no signal is
// treated as already settled (nothing is running).
func (t *turnTracker) wait(ctx context.Context, turnID string) bool {
	if t == nil || turnID == "" {
		return true
	}
	t.mu.Lock()
	sig, ok := t.signals[turnID]
	t.mu.Unlock()
	if !ok {
		return true
	}
	select {
	case <-sig.done:
		return true
	case <-ctx.Done():
		return false
	}
}

// pruneLocked removes signals closed longer than the grace period. It must be
// called with mu held.
func (t *turnTracker) pruneLocked(now time.Time) {
	const grace = 5 * time.Minute
	for id, sig := range t.signals {
		select {
		case <-sig.done:
			if now.Sub(sig.closedAt) > grace {
				delete(t.signals, id)
			}
		default:
		}
	}
}

func (t *turnTracker) quiet() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, s := range t.signals {
		select {
		case <-s.done:
		default:
			return false
		}
	}
	return true
}
