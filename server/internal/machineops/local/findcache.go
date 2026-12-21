package local

// FindCache is the bounded, single-flight result cache for fs.find listings.
// The node owns path resolution and the filescan scanner; this cache only
// stores shared in-flight/completed results and evicts the oldest entries.

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// FindCacheMax is how many directories' lists are kept.
const FindCacheMax = 16

// FindDefaultTTL is how long a directory's list is reused by default.
var FindDefaultTTL = 10 * time.Second

// FindCache is the construction alias for findCache.
type FindCache = findCache

// FindEntry is the construction alias for findEntry.
type FindEntry = findEntry

type findEntry struct {
	Done chan struct{}
	At   time.Time
	Res  any
	Err  error
}

// FindCache keys listings by "real-path\x00limit".
type findCache struct {
	mu  sync.Mutex
	m   map[string]*FindEntry
	TTL time.Duration
}

// NewFindCache constructs an empty cache with the default TTL.
func NewFindCache() *FindCache {
	return &findCache{m: map[string]*findEntry{}, TTL: FindDefaultTTL}
}

// Reset drops every entry.
func (c *findCache) Reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.m = map[string]*findEntry{}
}

// Key builds the cache key for a resolved directory and limit.
func FindKey(real string, limit int) string { return fmt.Sprintf("%s\x00%d", real, limit) }

// Get returns an existing live entry or a fresh entry the caller owns the fetch
// for. A zero TTL always treats a completed entry as expired.
func (c *findCache) Get(key string, now time.Time) (e *FindEntry, owner bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]*findEntry{}
	}
	ttl := c.TTL
	old := c.m[key]
	if old != nil && old.Res != nil && now.Sub(old.At) > ttl {
		delete(c.m, key)
		old = nil
	}
	if old != nil {
		return old, false
	}
	e = &findEntry{Done: make(chan struct{})}
	c.m[key] = e
	c.evictLocked(key)
	return e, true
}

// Finish stores a completed result and closes the entry. A failure removes the
// entry so it is not cached.
func (c *findCache) Finish(key string, e *FindEntry, res any, err error, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e.Res, e.Err, e.At = res, err, now
	if err != nil && c.m[key] == e {
		delete(c.m, key)
	}
	close(e.Done)
}

// Wait blocks until the entry completes or ctx is done.
func (e *findEntry) Wait(ctx context.Context) error {
	select {
	case <-e.Done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// evictLocked drops the oldest completed lists beyond FindCacheMax; keep is the
// entry just added. Caller holds mu.
func (c *findCache) evictLocked(keep string) {
	for len(c.m) > FindCacheMax {
		oldest, oldestAt := "", time.Time{}
		for k, e := range c.m {
			if k == keep || e.Res == nil {
				continue
			}
			if oldest == "" || e.At.Before(oldestAt) {
				oldest, oldestAt = k, e.At
			}
		}
		if oldest == "" {
			return
		}
		delete(c.m, oldest)
	}
}
