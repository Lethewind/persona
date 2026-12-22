package main

import (
	"sync"
	"time"
)

// leaseTable is an in-process per-serial exclusion lock. It prevents two
// agent calls in this hub process from driving the same phone concurrently.
// Cross-extension exclusion with persona-phone is deliberately soft (see plan):
// the SKILL instructs choosing one backend per task.
type leaseTable struct {
	mu    sync.Mutex
	holds map[string]lease
}

type lease struct {
	owner    string
	acquired time.Time
	expires  time.Time
}

func newLeaseTable() *leaseTable {
	return &leaseTable{holds: map[string]lease{}}
}

const leaseTTL = 90 * time.Second

// acquire tries to take the serial lease. A live lease held by another owner
// returns false; expired leases are stolen.
func (l *leaseTable) acquire(serial, owner string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if cur, ok := l.holds[serial]; ok && cur.expires.After(now) && cur.owner != owner {
		return false
	}
	l.holds[serial] = lease{owner: owner, acquired: now, expires: now.Add(leaseTTL)}
	return true
}

// renew extends the lease if owned.
func (l *leaseTable) renew(serial, owner string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if cur, ok := l.holds[serial]; ok && cur.owner == owner {
		cur.expires = time.Now().Add(leaseTTL)
		l.holds[serial] = cur
	}
}

func (l *leaseTable) release(serial, owner string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if cur, ok := l.holds[serial]; ok && cur.owner == owner {
		delete(l.holds, serial)
	}
}
