package causaltrace

import (
	"cmp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

const (
	// DefaultBusCounterBuckets bounds unique (direction, category, protocol_name) buckets in memory.
	DefaultBusCounterBuckets = 256
	busCounterOverflowName   = "overflow"
)

type busCounterKey struct {
	dir  string
	cat  string
	name string
}

type busCounterBucket struct {
	frames   atomic.Int64
	bytes    atomic.Int64
	maxBytes atomic.Int64
}

// BusCounterEntry is one immutable point-in-time bus frame counter row.
type BusCounterEntry struct {
	dir      string
	cat      string
	name     string
	frames   int64
	bytes    int64
	maxBytes int64
}

func (e BusCounterEntry) Direction() string { return e.dir }
func (e BusCounterEntry) Category() string  { return e.cat }
func (e BusCounterEntry) Name() string      { return e.name }
func (e BusCounterEntry) Frames() int64     { return e.frames }
func (e BusCounterEntry) Bytes() int64      { return e.bytes }
func (e BusCounterEntry) MaxBytes() int64   { return e.maxBytes }

// BusCounterSummary is a deterministic snapshot of always-on in-memory bus frame counters.
type BusCounterSummary struct {
	totalFrames int64
	totalBytes  int64
	overflowed  int64
	buckets     []BusCounterEntry
}

func (s BusCounterSummary) TotalFrames() int64 { return s.totalFrames }
func (s BusCounterSummary) TotalBytes() int64  { return s.totalBytes }
func (s BusCounterSummary) Overflowed() int64  { return s.overflowed }
func (s BusCounterSummary) Buckets() []BusCounterEntry {
	return append([]BusCounterEntry(nil), s.buckets...)
}

// BusCounters tracks low-cardinality (direction, category, safe protocol name) bus frame counts
// and byte volumes natively in memory with lock-free atomic updates on steady-state and overflow buckets.
type BusCounters struct {
	mu         sync.RWMutex
	maxBuckets int
	buckets    map[busCounterKey]*busCounterBucket
	saturated  atomic.Bool
	overflowed atomic.Int64
}

// NewBusCounters constructs a bounded native bus counter table.
func NewBusCounters(maxBuckets int) *BusCounters {
	if maxBuckets <= 0 {
		maxBuckets = DefaultBusCounterBuckets
	}
	return &BusCounters{
		maxBuckets: maxBuckets,
		buckets:    make(map[busCounterKey]*busCounterBucket),
	}
}

// Record increments frame count, total bytes, and max frame size for one bus frame.
func (c *BusCounters) Record(inbound bool, category, safeName string, frameBytes int) {
	if c == nil {
		return
	}
	dir := "out"
	if inbound {
		dir = "in"
	}
	switch category {
	case "event", "method", "reply":
	default:
		category = "method"
	}
	name := cmp.Or(sanitizeString(strings.TrimSpace(safeName), 96), "unknown")
	n := int64(max(0, frameBytes))
	key := busCounterKey{dir: dir, cat: category, name: name}

	c.mu.RLock()
	b := c.buckets[key]
	if b == nil && c.saturated.Load() {
		b = c.buckets[busCounterKey{dir: dir, cat: category, name: busCounterOverflowName}]
		if b != nil {
			c.overflowed.Add(1)
		}
	}
	c.mu.RUnlock()
	if b == nil {
		b = c.getOrCreate(key)
	}
	b.frames.Add(1)
	b.bytes.Add(n)
	observeAtomicMax(&b.maxBytes, n)
}

func (c *BusCounters) getOrCreate(key busCounterKey) *busCounterBucket {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.buckets == nil {
		c.buckets = make(map[busCounterKey]*busCounterBucket)
	}
	limit := c.maxBuckets
	if limit <= 0 {
		limit = DefaultBusCounterBuckets
	}
	if b := c.buckets[key]; b != nil {
		return b
	}
	if len(c.buckets) >= limit {
		c.saturated.Store(true)
		c.overflowed.Add(1)
		overflowKey := busCounterKey{dir: key.dir, cat: key.cat, name: busCounterOverflowName}
		if b := c.buckets[overflowKey]; b != nil {
			return b
		}
		b := &busCounterBucket{}
		c.buckets[overflowKey] = b
		return b
	}
	b := &busCounterBucket{}
	c.buckets[key] = b
	if len(c.buckets) >= limit {
		c.saturated.Store(true)
	}
	return b
}

// Snapshot returns a deterministically sorted copy of all non-empty buckets and totals.
func (c *BusCounters) Snapshot() BusCounterSummary {
	if c == nil {
		return BusCounterSummary{}
	}
	c.mu.RLock()
	entries := make([]BusCounterEntry, 0, len(c.buckets))
	var totalFrames, totalBytes int64
	for k, b := range c.buckets {
		f := b.frames.Load()
		by := b.bytes.Load()
		mx := b.maxBytes.Load()
		if f == 0 {
			continue
		}
		totalFrames += f
		totalBytes += by
		entries = append(entries, BusCounterEntry{
			dir: k.dir, cat: k.cat, name: k.name,
			frames: f, bytes: by, maxBytes: mx,
		})
	}
	c.mu.RUnlock()

	slices.SortFunc(entries, func(a, b BusCounterEntry) int {
		return cmp.Or(
			strings.Compare(a.dir, b.dir),
			strings.Compare(a.cat, b.cat),
			strings.Compare(a.name, b.name),
		)
	})
	return BusCounterSummary{
		totalFrames: totalFrames,
		totalBytes:  totalBytes,
		overflowed:  c.overflowed.Load(),
		buckets:     entries,
	}
}

func observeAtomicMax(target *atomic.Int64, v int64) {
	for {
		cur := target.Load()
		if v <= cur {
			return
		}
		if target.CompareAndSwap(cur, v) {
			return
		}
	}
}
