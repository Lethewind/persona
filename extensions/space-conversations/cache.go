package main

import (
	"context"
	"sync"
	"time"
)

const (
	// cacheMaxEntries caps per-space cache maps so long-lived extension processes stay bounded.
	cacheMaxEntries = 64
)

var (
	// launchersCacheTTL bounds how long healthy launcher discovery results are reused across space switches.
	launchersCacheTTL = 60 * time.Second
	// spaceMDCacheTTL bounds how long SPACE.md summaries are reused across space switches.
	spaceMDCacheTTL = 45 * time.Second
	// siblingCountCacheTTL bounds how long sibling space conversation counts are reused for tab badges.
	siblingCountCacheTTL = 20 * time.Second
	// bgWarmWait caps detached background warm fetches when a slow call exceeds its foreground budget.
	bgWarmWait = 8 * time.Second
)

type cachedLaunchers struct {
	value   TrackLaunchers
	expires time.Time
}

type cachedSpaceMD struct {
	content string
	expires time.Time
}

type cachedCount struct {
	total   int
	expires time.Time
}

type flight[T any] struct {
	done chan struct{}
	val  T
	err  error
}

// pageCache keeps short-lived, read-only caches with in-flight deduplication so switching spaces never
// blocks waiting on slow TrackLaunchers, SPACE.md node RPCs, or sibling space count lookups.
// All methods are safe on a zero value and safe for concurrent use.
type pageCache struct {
	mu sync.Mutex

	launchers       *cachedLaunchers
	launchersFlight *flight[TrackLaunchers]

	spaceMD        map[string]cachedSpaceMD
	spaceMDFlights map[string]*flight[string]

	counts map[string]cachedCount
}

func (c *pageCache) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.launchers = nil
	c.launchersFlight = nil
	c.spaceMD = nil
	c.spaceMDFlights = nil
	c.counts = nil
}

func (c *pageCache) setSpaceMD(slug, content string, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.setSpaceMDLocked(slug, content, now)
}

func (c *pageCache) setSpaceMDLocked(slug, content string, now time.Time) {
	if c.spaceMD == nil {
		c.spaceMD = make(map[string]cachedSpaceMD)
	}
	if _, exists := c.spaceMD[slug]; !exists && len(c.spaceMD) >= cacheMaxEntries {
		evictExpiredOrOneSpaceMD(c.spaceMD, now)
	}
	c.spaceMD[slug] = cachedSpaceMD{content: content, expires: now.Add(spaceMDCacheTTL)}
}

func (c *pageCache) invalidateSpaceMD(slug string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.spaceMD, slug)
	delete(c.spaceMDFlights, slug)
}

func (c *pageCache) getCount(slug string, now time.Time) (int, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.counts[slug]
	if !ok || now.After(entry.expires) {
		return 0, false
	}
	return entry.total, true
}

func (c *pageCache) setCount(slug string, total int, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.counts == nil {
		c.counts = make(map[string]cachedCount)
	}
	if _, exists := c.counts[slug]; !exists && len(c.counts) >= cacheMaxEntries {
		evictExpiredOrOneCount(c.counts, now)
	}
	c.counts[slug] = cachedCount{total: total, expires: now.Add(siblingCountCacheTTL)}
}

func (c *pageCache) invalidateCount(slug string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.counts, slug)
}

func evictExpiredOrOneSpaceMD(m map[string]cachedSpaceMD, now time.Time) {
	for k, v := range m {
		if now.After(v.expires) {
			delete(m, k)
		}
	}
	if len(m) >= cacheMaxEntries {
		for k := range m {
			delete(m, k)
			return
		}
	}
}

func evictExpiredOrOneCount(m map[string]cachedCount, now time.Time) {
	for k, v := range m {
		if now.After(v.expires) {
			delete(m, k)
		}
	}
	if len(m) >= cacheMaxEntries {
		for k := range m {
			delete(m, k)
			return
		}
	}
}

// fetchLaunchersBounded reads TrackLaunchers from cache when fresh, otherwise waits at most launchersWait
// in the foreground while allowing a single bounded background warm to populate the cache for subsequent switches.
func (c *pageCache) fetchLaunchersBounded(ctx context.Context, client *Client) TrackLaunchers {
	now := clock()
	c.mu.Lock()
	if c.launchers != nil && !now.After(c.launchers.expires) {
		val := c.launchers.value
		c.mu.Unlock()
		return val
	}
	if ctx.Err() != nil {
		c.mu.Unlock()
		return TrackLaunchers{}
	}
	wait := launchersWait
	bgWait := max(bgWarmWait, wait)
	f := c.launchersFlight
	if f == nil {
		f = &flight[TrackLaunchers]{done: make(chan struct{})}
		c.launchersFlight = f
		go func(fl *flight[TrackLaunchers]) {
			bgCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), bgWait)
			defer cancel()
			val, err := client.TrackLaunchers(bgCtx)
			fl.val, fl.err = val, err
			c.mu.Lock()
			if c.launchersFlight == fl {
				c.launchersFlight = nil
				if err == nil {
					c.launchers = &cachedLaunchers{value: val, expires: clock().Add(launchersCacheTTL)}
				}
			}
			c.mu.Unlock()
			close(fl.done)
		}(f)
	}
	c.mu.Unlock()

	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-f.done:
		if f.err == nil {
			return f.val
		}
		return TrackLaunchers{}
	case <-timer.C:
		return TrackLaunchers{}
	case <-ctx.Done():
		return TrackLaunchers{}
	}
}

// fetchSpaceMDBounded reads SPACE.md from cache when fresh, otherwise waits at most wait in the foreground
// while allowing a single bounded background warm to populate the cache if the node responds slowly.
func (c *pageCache) fetchSpaceMDBounded(ctx context.Context, client *Client, slug string, wait time.Duration) (string, error) {
	now := clock()
	c.mu.Lock()
	if entry, ok := c.spaceMD[slug]; ok && !now.After(entry.expires) {
		c.mu.Unlock()
		return entry.content, nil
	}
	if ctx.Err() != nil {
		c.mu.Unlock()
		return "", ctx.Err()
	}
	bgWait := max(bgWarmWait, wait)
	if c.spaceMDFlights == nil {
		c.spaceMDFlights = make(map[string]*flight[string])
	}
	f := c.spaceMDFlights[slug]
	if f == nil {
		if len(c.spaceMDFlights) >= cacheMaxEntries {
			c.mu.Unlock()
			return "", context.DeadlineExceeded
		}
		f = &flight[string]{done: make(chan struct{})}
		c.spaceMDFlights[slug] = f
		go func(fl *flight[string]) {
			bgCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), bgWait)
			defer cancel()
			md, err := client.SpaceMD(bgCtx, slug)
			fl.val, fl.err = md.Content, err
			c.mu.Lock()
			if c.spaceMDFlights[slug] == fl {
				delete(c.spaceMDFlights, slug)
				if err == nil {
					c.setSpaceMDLocked(slug, md.Content, clock())
				}
			}
			c.mu.Unlock()
			close(fl.done)
		}(f)
	}
	c.mu.Unlock()

	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-f.done:
		return f.val, f.err
	case <-timer.C:
		return "", context.DeadlineExceeded
	case <-ctx.Done():
		return "", ctx.Err()
	}
}
