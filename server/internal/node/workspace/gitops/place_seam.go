package gitops

import "time"

// This file is the narrow injection/observation seam the node root's white-box integration tests use across the
// package boundary. The cache stays the single implementation; node tests swap the same global caches and read the
// same counters the production paths use. It exposes no exported record (PlaceCache is an alias) and no exported
// struct with fields, so it adds no app-exported-record.

// PlaceCache is the exported alias of the bounded place cache.
type PlaceCache = gitPlaceCache

// NewPlaceCache builds a cache with a custom reader (the node tests use a counting or blocking reader).
func NewPlaceCache(read func(string) Place) *PlaceCache {
	return newGitPlaceCache(read)
}

// Pending returns the channel an in-flight read for cwd completes on, or nil when none is pending.
func (c *PlaceCache) Pending(cwd string) <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.entries[cwd]; e != nil {
		return e.pending
	}
	return nil
}

// Counts reports the active readers, stalled readers, pending entries and cached entries.
func (c *PlaceCache) Counts() (active, stalled, pending, entries int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	active, stalled = c.active, c.stalled
	for _, e := range c.entries {
		if e.pending != nil {
			pending++
		}
	}
	return active, stalled, pending, len(c.entries)
}

// Seed inserts a completed entry with an explicit age, as the node's cached-label tests seed stale rows.
func (c *PlaceCache) Seed(cwd string, p Place, at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[cwd] = &gitPlaceEntry{place: p, at: at}
}

// SwapGitPlacesForTest replaces the global Git-place cache and returns the restore function.
func SwapGitPlacesForTest(c *PlaceCache) func() {
	old := gitPlaces
	gitPlaces = c
	return func() { gitPlaces = old }
}

// SwapPhysicalDirsForTest replaces the global physical-dir cache and returns the restore function.
func SwapPhysicalDirsForTest(c *PlaceCache) func() {
	old := physicalDirs
	physicalDirs = c
	return func() { physicalDirs = old }
}
