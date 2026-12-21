package gitops

import (
	"sync"
	"time"
)

const (
	gitPlaceTTL   = 10 * time.Second
	gitPlaceLimit = 1024
	// A filesystem open can wait indefinitely for a mount or a privacy prompt.
	// Optional labels must neither hold up inventory nor accumulate readers.
	gitPlaceReaders      = 4
	gitPlaceStallAfter   = 200 * time.Millisecond
	gitPlaceStalledLimit = 16
)

type gitPlaceEntry struct {
	place   gitPlace
	at      time.Time
	pending chan struct{}
}

type gitPlaceCache struct {
	mu         sync.Mutex
	entries    map[string]*gitPlaceEntry
	active     int
	stalled    int
	stallAfter time.Duration // 0 uses gitPlaceStallAfter
	read       func(string) gitPlace
}

var gitPlaces = newGitPlaceCache(physicalGitPlace)

// PhysicalDirs is a directory's physical path (realPath), kept in a gitPlace's root, through the same cache: a host
// names its project's root on every list, and resolving a path can wait on a mount as reading a .git can.
var physicalDirs = newGitPlaceCache(func(dir string) gitPlace { return gitPlace{root: realPath(dir)} })

// GitPlaces and PhysicalDirs are the package's bounded place caches, exposed to the node boundary.
var (
	GitPlaces    = gitPlaces
	PhysicalDirs = physicalDirs
)

// Lookup is the exported form of lookup.
func (c *gitPlaceCache) Lookup(cwd string) Place { return c.lookup(cwd) }

// Peek is the exported form of peek.
func (c *gitPlaceCache) Peek(cwd string) Place { return c.peek(cwd) }

func newGitPlaceCache(read func(string) gitPlace) *gitPlaceCache {
	return &gitPlaceCache{entries: make(map[string]*gitPlaceEntry), read: read}
}

// peek returns the last completed labels for cwd, however old, and never starts a read (#29180).
func (c *gitPlaceCache) peek(cwd string) gitPlace {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.entries[cwd]; e != nil {
		return e.place
	}
	return gitPlace{}
}

// lookup returns the last completed labels immediately. A cold or stale lookup
// refreshes in the background; session discovery and busy state never depend on
// a successful metadata read. Pending entries are never evicted or duplicated.
func (c *gitPlaceCache) lookup(cwd string) gitPlace {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entries[cwd]
	if e != nil && (e.pending != nil || time.Since(e.at) < gitPlaceTTL) {
		return e.place
	}
	if c.active >= gitPlaceReaders {
		if e != nil {
			return e.place
		}
		return gitPlace{}
	}
	if e == nil {
		if len(c.entries) >= gitPlaceLimit {
			var oldest string
			var at time.Time
			for key, entry := range c.entries {
				if entry.pending == nil && (at.IsZero() || entry.at.Before(at)) {
					oldest, at = key, entry.at
				}
			}
			if oldest != "" {
				delete(c.entries, oldest)
			}
		}
		e = &gitPlaceEntry{}
		c.entries[cwd] = e
	}
	e.pending = make(chan struct{})
	c.active++
	stallAfter := c.stallAfter
	if stallAfter <= 0 {
		stallAfter = gitPlaceStallAfter
	}
	go func() {
		var p gitPlace
		var done, stalled bool
		timer := time.AfterFunc(stallAfter, func() {
			c.mu.Lock()
			if !done && !stalled && c.stalled < gitPlaceStalledLimit {
				stalled = true
				c.active--
				c.stalled++
			}
			c.mu.Unlock()
		})
		defer func() {
			timer.Stop()
			c.mu.Lock()
			done = true
			e.place, e.at = p, time.Now()
			close(e.pending)
			e.pending = nil
			if stalled {
				c.stalled--
			} else {
				c.active--
			}
			c.mu.Unlock()
		}()
		p = c.read(cwd)
	}()
	return e.place
}
