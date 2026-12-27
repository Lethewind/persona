package assistant

import (
	"sync"
	"testing"
)

type roundStopProbe struct {
	W123RoundDeps
	W123RoundProc
	t            *testing.T
	mu           sync.Mutex
	awaited      bool
	awaitStopped bool
	forgotTasks  bool
	stops        int
}

func (p *roundStopProbe) LocalSessionProc(string) W123RoundProc { return p }
func (p *roundStopProbe) Lock()                                 { p.mu.Lock() }
func (p *roundStopProbe) SetAwaitStoppedLocked(v bool)          { p.awaitStopped = v }
func (p *roundStopProbe) ForgetTaskInventoryLocked()            { p.forgotTasks = true }

func (p *roundStopProbe) AwaitedLocked() bool {
	if p.mu.TryLock() {
		p.mu.Unlock()
		p.t.Fatal("checked for a waiting message without the process lock")
	}
	return p.awaited
}

func (p *roundStopProbe) Unlock() {
	// The waiting send can observe both changes as soon as the lock is released.
	defer p.mu.Unlock()
	if p.awaitStopped != p.awaited || p.forgotTasks != p.awaited {
		p.t.Fatalf("at unlock: awaited=%t, awaitStopped=%t, forgotTasks=%t", p.awaited, p.awaitStopped, p.forgotTasks)
	}
}

func (p *roundStopProbe) Stop() {
	// ExitSnapshot takes this same lock. Fail here instead of hanging the test.
	if !p.mu.TryLock() {
		p.t.Fatal("Stop called with the process lock held")
	}
	defer p.mu.Unlock()
	p.stops++
}

func TestRoundStopAwaitedReleasesProcessLockBeforeStop(t *testing.T) {
	p := &roundStopProbe{t: t}
	if W123RoundStopAwaited(p, "round") || p.stops != 0 {
		t.Fatal("stopped a round with no waiting message")
	}
	p.awaited = true
	if !W123RoundStopAwaited(p, "round") || p.stops != 1 {
		t.Fatalf("expected one stop for the awaited round, got %d", p.stops)
	}
}
