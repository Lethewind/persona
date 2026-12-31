// MetaCache owns transcript quick metadata, pruned-directory timestamps and incremental background scans.
//
//persona:layer library
package transcriptindex

import (
	"maps"
	"sync"
	"time"
)

// MetaCache is the node process's mutable transcript metadata cache. Its zero value is ready to use.
type MetaCache[M any, S comparable] struct {
	metas    MetaBook[M]
	goneDirs GoneDirBook
	scans    ScanBook[S]
}

// ClearMetaAndScans removes quick metas and background scans, leaving pruned-directory times intact.
func (c *MetaCache[M, S]) ClearMetaAndScans() {
	c.metas.Clear()
	c.scans.Clear()
}

// Metas returns the quick-meta book.
func (c *MetaCache[M, S]) Metas() *MetaBook[M] { return &c.metas }

// GoneDirs returns the directories of transcripts that were pruned.
func (c *MetaCache[M, S]) GoneDirs() *GoneDirBook { return &c.goneDirs }

// Scans returns the incremental background-task scan book.
func (c *MetaCache[M, S]) Scans() *ScanBook[S] { return &c.scans }

// MetaBook caches one quick meta value per transcript path.
type MetaBook[M any] struct {
	mu    sync.Mutex
	metas map[string]M
}

// Replace installs a complete meta set, copying the map.
func (b *MetaBook[M]) Replace(metas map[string]M) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.metas = maps.Clone(metas)
}

// Get returns a cached meta and whether it exists.
func (b *MetaBook[M]) Get(path string) (M, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	m, ok := b.metas[path]
	return m, ok
}

// Put stores a meta value.
func (b *MetaBook[M]) Put(path string, meta M) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.metas == nil {
		b.metas = map[string]M{}
	}
	b.metas[path] = meta
}

// Value returns a cached meta or its zero value when absent.
func (b *MetaBook[M]) Value(path string) M {
	m, _ := b.Get(path)
	return m
}

// Delete removes a meta.
func (b *MetaBook[M]) Delete(path string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.metas, path)
}

// Len returns the number of cached metas.
func (b *MetaBook[M]) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.metas)
}

// Clear removes all metas.
func (b *MetaBook[M]) Clear() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.metas = map[string]M{}
}

// Snapshot returns a copy of the meta map.
func (b *MetaBook[M]) Snapshot() map[string]M {
	b.mu.Lock()
	defer b.mu.Unlock()
	return maps.Clone(b.metas)
}

// MergeMissing copies src entries absent from the book, optionally rewriting each adopted value via prepare.
// Existing entries win.
func (b *MetaBook[M]) MergeMissing(src map[string]M, prepare func(M) M) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.metas == nil {
		b.metas = map[string]M{}
	}
	for path, meta := range src {
		if _, ok := b.metas[path]; !ok {
			if prepare != nil {
				meta = prepare(meta)
			}
			b.metas[path] = meta
		}
	}
}

// Drain removes and returns a copy of all metas.
func (b *MetaBook[M]) Drain() map[string]M {
	b.mu.Lock()
	defer b.mu.Unlock()
	metas := maps.Clone(b.metas)
	b.metas = map[string]M{}
	return metas
}

// Carry holds a resident node's quick metas and background scans between two connections' Nodes.
type Carry[M any, S comparable] struct {
	mu    sync.Mutex
	metas map[string]M
	scans map[string]S
}

// HandOver drains metas and scans from cache and stores them for the next connection's Node.
func (c *Carry[M, S]) HandOver(cache *MetaCache[M, S]) {
	if c == nil || cache == nil {
		return
	}
	metas := cache.Metas().Drain()
	scans := cache.Scans().Drain()
	c.mu.Lock()
	c.metas, c.scans = metas, scans
	c.mu.Unlock()
}

// Take removes and returns the carried metas and scans so each carried scan belongs to at most one Node.
func (c *Carry[M, S]) Take() (map[string]M, map[string]S) {
	if c == nil {
		return nil, nil
	}
	c.mu.Lock()
	metas, scans := c.metas, c.scans
	c.metas, c.scans = nil, nil
	c.mu.Unlock()
	return metas, scans
}

// Adopt drains carried metas and scans, runs prepareScan (if non-nil) without holding cache's locks, then calls
// apply under which the caller may take its own lock before calling MergeMissing on cache's books.
func (c *Carry[M, S]) Adopt(prepareScan func(S), apply func(metas map[string]M, scans map[string]S)) {
	if c == nil || apply == nil {
		return
	}
	metas, scans := c.Take()
	if len(metas) == 0 && len(scans) == 0 {
		return
	}
	if prepareScan != nil {
		for _, sc := range scans {
			prepareScan(sc)
		}
	}
	apply(metas, scans)
}

// GoneDirBook remembers the newest pruned transcript mtime for each working directory.
type GoneDirBook struct {
	mu   sync.Mutex
	dirs map[string]time.Time
}

// Put records a directory time, keeping the newest value.
func (b *GoneDirBook) Put(dir string, at time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.dirs == nil {
		b.dirs = map[string]time.Time{}
	}
	if at.After(b.dirs[dir]) {
		b.dirs[dir] = at
	}
}

// Snapshot returns a copy of the directory-time map.
func (b *GoneDirBook) Snapshot() map[string]time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	return maps.Clone(b.dirs)
}

// ScanBook caches incremental background-task scans.
type ScanBook[S comparable] struct {
	mu    sync.Mutex
	scans map[string]S
}

// Replace installs a complete scan set, copying the map.
func (b *ScanBook[S]) Replace(scans map[string]S) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.scans = maps.Clone(scans)
}

// Get returns a scan and whether it exists.
func (b *ScanBook[S]) Get(path string) (S, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	sc, ok := b.scans[path]
	return sc, ok
}

// Value returns a scan or its zero value when absent.
func (b *ScanBook[S]) Value(path string) S {
	scan, _ := b.Get(path)
	return scan
}

// Put stores a scan.
func (b *ScanBook[S]) Put(path string, scan S) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.scans == nil {
		b.scans = map[string]S{}
	}
	b.scans[path] = scan
}

// Delete removes a scan.
func (b *ScanBook[S]) Delete(path string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.scans, path)
}

// DeleteIf removes scan only when path currently holds it.
func (b *ScanBook[S]) DeleteIf(path string, scan S) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if current, ok := b.scans[path]; ok && current == scan {
		delete(b.scans, path)
		return true
	}
	return false
}

// Len returns the number of cached scans.
func (b *ScanBook[S]) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.scans)
}

// Clear removes all scans.
func (b *ScanBook[S]) Clear() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.scans = map[string]S{}
}

// Snapshot returns a copy of the scan map.
func (b *ScanBook[S]) Snapshot() map[string]S {
	b.mu.Lock()
	defer b.mu.Unlock()
	return maps.Clone(b.scans)
}

// MergeMissing copies src entries absent from the book. Existing entries win.
func (b *ScanBook[S]) MergeMissing(src map[string]S) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.scans == nil {
		b.scans = map[string]S{}
	}
	for path, scan := range src {
		if _, ok := b.scans[path]; !ok {
			b.scans[path] = scan
		}
	}
}

// Drain removes and returns a copy of all scans.
func (b *ScanBook[S]) Drain() map[string]S {
	b.mu.Lock()
	defer b.mu.Unlock()
	scans := maps.Clone(b.scans)
	b.scans = map[string]S{}
	return scans
}
