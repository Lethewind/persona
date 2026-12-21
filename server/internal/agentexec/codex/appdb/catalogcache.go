package appdb

import (
	"context"
	"path/filepath"
	"sync"
	"time"
)

// CatalogLoader reads one home's merged desktop project/assignment snapshot.
// The node package binds it to ReadDesktopSnapshot with its sqlite3 program
// resolver; tests inject a resolver or a scripted loader.
type CatalogLoader func(ctx context.Context, home string) (Snapshot, error)

// CatalogStamp names every source the catalog depends on (global-state SQLite
// and JSON, the state database and its WAL, and the sqlite3 program itself).
// A changed stamp forces a refresh; an unchanged stamp inside the error TTL
// still retries a failed read.
type CatalogStamp func(home string) string

// Catalog is the per-home refresh cache for the desktop project catalog.
// Nothing writes to any source. A failed refresh preserves the last complete
// snapshot and its stamp; the revision only advances after a successful read.
//
// The map mutex only looks up a home; the per-home mutex serializes refreshes
// of that home while readers may inspect the last snapshot without holding it.
type Catalog struct {
	ttl    time.Duration
	now    func() time.Time
	load   CatalogLoader
	stamp  CatalogStamp
	mu     sync.Mutex
	byHome map[string]*catalogEntry
}

type catalogEntry struct {
	mu       sync.Mutex
	at       time.Time
	stamp    string
	snapshot Snapshot
	err      error
}

// NewCatalog builds a per-home catalog cache. now defaults to time.Now when
// nil; ttl is the refresh window for an unchanged source and the retry window
// for a failed read.
func NewCatalog(ttl time.Duration, now func() time.Time, load CatalogLoader, stamp CatalogStamp) *Catalog {
	if now == nil {
		now = time.Now
	}
	return &Catalog{ttl: ttl, now: now, load: load, stamp: stamp, byHome: map[string]*catalogEntry{}}
}

// Get returns the cached snapshot when the sources are unchanged and the read
// is fresh; otherwise it reloads. A non-absolute home has no catalog.
func (c *Catalog) Get(ctx context.Context, home string) (Snapshot, error) {
	if !filepath.IsAbs(home) {
		return Snapshot{}, nil
	}
	e := c.entry(home)
	e.mu.Lock()
	defer e.mu.Unlock()

	now := c.now()
	sourceStamp := c.stamp(home)
	if sourceStamp == e.stamp && (e.err == nil || now.Sub(e.at) < c.ttl) {
		return e.snapshot, e.err
	}
	e.at, e.stamp = now, sourceStamp
	snapshot, err := c.load(ctx, home)
	e.err = err
	if err == nil {
		snapshot.SetStamp(sourceStamp)
		snapshot.SetRevision(e.snapshot.Revision() + 1)
		e.snapshot = snapshot
	}
	return e.snapshot, e.err
}

// Expire forces the next Get to reconsider the refresh window. It does not
// clear the source stamp, so an unchanged healthy catalog stays cached until
// its sources actually change, matching the historical node behavior.
func (c *Catalog) Expire(home string) {
	e := c.entry(home)
	e.mu.Lock()
	e.at = time.Time{}
	e.mu.Unlock()
}

// At reports when the entry last started a refresh (the zero value before the
// first one). It is a white-box seam for TTL tests.
func (c *Catalog) At(home string) time.Time {
	e := c.entry(home)
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.at
}

// Revision reports the last stored snapshot revision.
func (c *Catalog) Revision(home string) uint64 {
	e := c.entry(home)
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.snapshot.Revision()
}

// Snapshot returns the last stored snapshot without refreshing.
func (c *Catalog) Snapshot(home string) Snapshot {
	e := c.entry(home)
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.snapshot
}

func (c *Catalog) entry(home string) *catalogEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.byHome[home]
	if e == nil {
		e = &catalogEntry{}
		c.byHome[home] = e
	}
	return e
}
