package appdb

import (
	"sync"
	"time"
)

// Refresh is how often the App state database is reconsidered. A database is
// read again only when it or the sidebar's ids changed.
const Refresh = 5 * time.Second

// Thread is one App/paginated history row the node lists. It aliases the
// library's unexported decoded row so the existing field shape and zero value
// stay identical without adding an exported record to the domain ratchet.
type Thread = ThreadRow

// RowCache owns the per-home AppDB snapshot state. Its mutex only protects
// maps; database reads happen outside it.
type RowCache[E any] struct {
	mu        sync.Mutex
	byHome    map[string]*rowCacheEntry[E]
	nextEpoch uint64
}

type rowCacheEntry[E any] struct {
	at                 time.Time
	stamp              string
	realHome           string
	byID               map[string]Thread
	archived           map[string]bool
	gen                uint64
	sqliteMissingUntil time.Time
	epoch              uint64
	extra              E
}

// StateRows and PagedRows are the process-wide App state and paginated-history
// snapshots. Their maps and generations belong to appdb; the node only binds
// reads to its sqlite3 program.
var (
	StateRows = newRowCache[any]()
	PagedRows = newRowCache[struct{}]()
)

// Reset forgets every home. It is used when a test or a full reconfiguration
// must force a fresh read; ordinary invalidation is per home.
func (c *RowCache[E]) Reset() {
	c.mu.Lock()
	c.byHome = map[string]*rowCacheEntry[E]{}
	c.mu.Unlock()
}

// NewRowCache starts an empty cache.
func newRowCache[E any]() *RowCache[E] { return &RowCache[E]{byHome: map[string]*rowCacheEntry[E]{}} }

// Cursor identifies the exact entry generation a registration observed.
// Epoch changes when a home's entry is invalidated and recreated, so a new
// entry starting at generation zero cannot compare equal to an old cursor.
type Cursor struct {
	epoch uint64
	gen   uint64
}

func (c *RowCache[E]) entry(home string) *rowCacheEntry[E] {
	if c.byHome == nil {
		c.byHome = map[string]*rowCacheEntry[E]{}
	}
	e := c.byHome[home]
	if e == nil {
		c.nextEpoch++
		e = &rowCacheEntry[E]{epoch: c.nextEpoch}
		c.byHome[home] = e
	}
	return e
}

// BeginResult is one cache lookup outcome.
type BeginResult struct {
	rows    map[string]Thread
	cursor  Cursor
	stamp   string
	fresh   bool
	backoff bool
}

func (r BeginResult) Rows() map[string]Thread { return r.rows }
func (r BeginResult) Cursor() Cursor          { return r.cursor }
func (r BeginResult) Stamp() string           { return r.stamp }
func (r BeginResult) Fresh() bool             { return r.fresh }
func (r BeginResult) Backoff() bool           { return r.backoff }

// Begin returns the last rows/generation and whether the caller may reuse them.
// An expired call stamps at=now so concurrent callers keep the last answer
// while one performs I/O. Paged reads check the absent-sqlite backoff first;
// ordinary state reads do not use that backoff.
func (c *RowCache[E]) Begin(home string, now time.Time, force, honorBackoff bool) BeginResult {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entry(home)
	if honorBackoff && now.Before(e.sqliteMissingUntil) {
		return BeginResult{rows: e.byID, cursor: Cursor{epoch: e.epoch, gen: e.gen}, stamp: e.stamp, backoff: true}
	}
	if !force && now.Sub(e.at) < Refresh {
		return BeginResult{rows: e.byID, cursor: Cursor{epoch: e.epoch, gen: e.gen}, stamp: e.stamp, fresh: true}
	}
	e.at = now
	return BeginResult{rows: e.byID, cursor: Cursor{epoch: e.epoch, gen: e.gen}, stamp: e.stamp}
}

// Cursor returns the current entry identity and generation.
func (c *RowCache[E]) Cursor(home string) Cursor {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entry(home)
	return Cursor{epoch: e.epoch, gen: e.gen}
}

// Extra returns the caller-owned auxiliary value (for example the verified
// question-archive index) associated with home's AppDB entry.
func (c *RowCache[E]) Extra(home string) E {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.byHome[home]; e != nil {
		return e.extra
	}
	var zero E
	return zero
}

// SetExtra updates the auxiliary value without changing rows or generation.
func (c *RowCache[E]) SetExtra(home string, extra E) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entry(home).extra = extra
}

// Snapshot returns the currently published rows without starting a read.
func (c *RowCache[E]) Snapshot(home string) map[string]Thread {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.byHome[home]; e != nil {
		return e.byID
	}
	return nil
}

// Generation returns the cursor's registration generation.
func (c Cursor) Generation() uint64 { return c.gen }

// ReuseIfStamp returns the current rows when the database/sidebar stamp still
// matches after the caller's path globbing. Paged reads historically rechecked
// the stamp under the cache lock because finding the history DB can be slow.
func (c *RowCache[E]) ReuseIfStamp(home, stamp string) (map[string]Thread, Cursor, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entry(home)
	if e.stamp != stamp {
		return nil, Cursor{}, false
	}
	return e.byID, Cursor{epoch: e.epoch, gen: e.gen}, true
}

// FinishIfCurrent publishes only if the home entry was not invalidated and
// recreated while the caller read SQLite. A detached read must not overwrite
// the replacement entry's state.
func (c *RowCache[E]) FinishIfCurrent(home string, expected Cursor, stamp, realHome string, archived map[string]bool, threads map[string]Thread, extra E) (Cursor, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entry(home)
	if e.epoch != expected.epoch {
		return Cursor{}, false
	}
	e.gen++
	e.realHome, e.byID, e.archived, e.stamp = realHome, threads, archived, stamp
	e.sqliteMissingUntil = time.Time{}
	e.extra = extra
	return Cursor{epoch: e.epoch, gen: e.gen}, true
}

// Finish publishes a changed database snapshot and advances its generation.
func (c *RowCache[E]) Finish(home, stamp, realHome string, archived map[string]bool, threads map[string]Thread, extra E) Cursor {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entry(home)
	e.gen++
	e.realHome, e.byID, e.archived, e.stamp = realHome, threads, archived, stamp
	e.sqliteMissingUntil = time.Time{}
	e.extra = extra
	return Cursor{epoch: e.epoch, gen: e.gen}
}

// Archived returns the cached archived-id set for one home.
func (c *RowCache[E]) Archived(home string) map[string]bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.byHome[home]; e != nil {
		return e.archived
	}
	return nil
}

// CachedArchived resolves aliases on a miss and merges every cache entry whose
// real home matches, using the same rule as the archived-id lookup.
func (c *RowCache[E]) CachedArchived(home string, real func() string) map[string]bool {
	if home == "" {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	lookup := func(e *rowCacheEntry[E]) ArchivedEntry {
		return NewArchivedEntry(e.realHome, e.archived)
	}
	if e := c.byHome[home]; e != nil {
		return lookup(e).archived
	}
	if len(c.byHome) == 0 {
		return nil
	}
	entries := make([]ArchivedEntry, 0, len(c.byHome))
	for _, e := range c.byHome {
		if e != nil {
			entries = append(entries, lookup(e))
		}
	}
	return MergeArchivedForRealHome(real(), entries)
}

// SetSQLiteMissing records the absent-CLI backoff for home.
func (c *RowCache[E]) SetSQLiteMissing(home string, until time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entry(home).sqliteMissingUntil = until
}

// Invalidate forgets one home's rows and stamps.
func (c *RowCache[E]) Invalidate(home string) {
	c.mu.Lock()
	delete(c.byHome, home)
	c.mu.Unlock()
}
