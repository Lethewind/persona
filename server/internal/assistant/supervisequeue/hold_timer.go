package supervisequeue

import (
	"sync"
	"time"
)

// HoldTimers indexes pending drains by conversation under the relay lock.
// A fired timer leaves the index before its session lookup begins.
type HoldTimers map[string]*HoldTimer

// HoldCallbacks accounts for both pending timers and drains in progress.
type HoldCallbacks struct {
	closed bool
	active sync.WaitGroup
}

type HoldTimer struct {
	timer *time.Timer
	owner *HoldCallbacks
}

// Stop releases the callback's slot only if it prevented the callback.
func (t *HoldTimer) Stop() bool {
	if !t.timer.Stop() {
		return false
	}
	t.owner.active.Done()
	return true
}

func (m HoldTimers) StopLocked(id string) {
	if t := m[id]; t != nil {
		t.Stop()
		delete(m, id)
	}
}

// ScheduleLocked replaces a pending timer. A running drain retains its
// slot until it returns and cannot remove a replacement from the index.
func (c *HoldCallbacks) ScheduleLocked(mu *sync.Mutex, m HoldTimers, id string, wait time.Duration, drain func()) {
	if c.closed {
		return
	}
	m.StopLocked(id)
	t := &HoldTimer{owner: c}
	c.active.Add(1)
	t.timer = time.AfterFunc(wait, func() {
		defer c.active.Done()
		mu.Lock()
		current := !c.closed && m[id] == t
		if m[id] == t {
			delete(m, id)
		}
		mu.Unlock()
		if !current {
			return
		}
		drain()
	})
	m[id] = t
}

// Close blocks rearming under the same lock as Add, then waits without
// holding the lock that a drain needs to finish.
func (c *HoldCallbacks) Close(mu *sync.Mutex, timers *HoldTimers) {
	mu.Lock()
	c.closed = true
	m := *timers
	for id := range m {
		m.StopLocked(id)
	}
	mu.Unlock()
	c.active.Wait()
}
