package causaltrace

import (
	"cmp"
	"context"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// EnvTraceRingSize optionally tunes the per-process ring buffer size (clamped to [MinRingSize, MaxRingSize]).
	EnvTraceRingSize = "PERSONA_TRACE_RING_SIZE"

	DefaultRingSize = 4096
	MinRingSize     = 256
	MaxRingSize     = 32768

	DefaultQueryLimit  = 200
	DefaultRecentLimit = 50
	MaxQueryLimit      = 500
)

func ringSizeFromEnv() int {
	return clampRingSize(parseIntEnv(os.Getenv(EnvTraceRingSize), DefaultRingSize))
}

func clampRingSize(n int) int {
	if n <= 0 {
		return DefaultRingSize
	}
	if n < MinRingSize {
		return MinRingSize
	}
	if n > MaxRingSize {
		return MaxRingSize
	}
	return n
}

func parseIntEnv(raw string, def int) int {
	s := strings.TrimSpace(raw)
	if s == "" {
		return def
	}
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return def
	}
	return n
}

// Ring is a bounded, concurrency-safe circular buffer of causal spans for one process.
type Ring struct {
	mu      sync.RWMutex
	slots   []Span
	head    uint64
	count   int
	evicted uint64
}

// NewRing creates a fixed-capacity ring buffer. Capacity <= 0 uses DefaultRingSize.
// Explicit small positive capacities are allowed for unit tests when below MinRingSize;
// environment configuration uses ringSizeFromEnv which clamps to [MinRingSize, MaxRingSize].
func NewRing(capacity int) *Ring {
	if capacity <= 0 {
		capacity = DefaultRingSize
	}
	if capacity > MaxRingSize {
		capacity = MaxRingSize
	}
	return &Ring{slots: make([]Span, capacity)}
}

var (
	defaultOnce sync.Once
	defaultRing *Ring
)

// Default returns the process-global bounded trace ring buffer.
func Default() *Ring {
	defaultOnce.Do(func() {
		defaultRing = NewRing(ringSizeFromEnv())
	})
	return defaultRing
}

// Record writes one completed span into the ring buffer, overwriting the oldest slot when full.
func (r *Ring) Record(s Span) {
	if r == nil || len(r.slots) == 0 {
		return
	}
	r.mu.Lock()
	capN := uint64(len(r.slots))
	idx := r.head % capN
	r.slots[idx] = s
	r.head++
	if r.count < len(r.slots) {
		r.count++
	} else {
		r.evicted++
	}
	r.mu.Unlock()
}

// Query returns up to limit spans matching id (either exact trace_id or exact lineage_id),
// ordered chronologically by started_at (tie-broken by span_id). When id is empty, it returns
// up to limit newest spans and reports whether more spans existed in the ring beyond limit.
func (r *Ring) Query(id string, limit int) ([]Span, bool) {
	if r == nil {
		return nil, false
	}
	id = strings.TrimSpace(id)
	if id == "" {
		limit = clampQueryLimit(limit, DefaultRecentLimit)
		r.mu.RLock()
		out := r.recentLocked(limit)
		truncated := r.count > limit
		r.mu.RUnlock()
		return out, truncated
	}
	limit = clampQueryLimit(limit, DefaultQueryLimit)

	r.mu.RLock()
	var matches []Span
	r.forEachLocked(func(s Span) {
		if s.trace == id || s.lineage == id {
			matches = append(matches, s)
		}
	})
	r.mu.RUnlock()

	sortSpansChronological(matches)
	if len(matches) > limit {
		return matches[:limit:limit], true
	}
	return matches, false
}

// Recent returns up to limit of the most recently recorded spans, newest first.
func (r *Ring) Recent(limit int) []Span {
	if r == nil {
		return nil
	}
	limit = clampQueryLimit(limit, DefaultRecentLimit)
	r.mu.RLock()
	out := r.recentLocked(limit)
	r.mu.RUnlock()
	return out
}

func (r *Ring) recentLocked(limit int) []Span {
	n := min(r.count, limit)
	out := make([]Span, 0, n)
	capN := uint64(len(r.slots))
	for i := 0; i < n; i++ {
		idx := (r.head - 1 - uint64(i)) % capN
		out = append(out, r.slots[idx])
	}
	return out
}

// Stats returns the ring's capacity, current stored span count, and total evicted spans.
func (r *Ring) Stats() (capacity, count int, evicted uint64) {
	if r == nil {
		return 0, 0, 0
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.slots), r.count, r.evicted
}

// forEachLocked visits every currently retained span from oldest to newest. Caller holds r.mu.RLock.
func (r *Ring) forEachLocked(fn func(Span)) {
	if r.count == 0 || len(r.slots) == 0 {
		return
	}
	capN := uint64(len(r.slots))
	start := r.head - uint64(r.count)
	for i := uint64(0); i < uint64(r.count); i++ {
		fn(r.slots[(start+i)%capN])
	}
}

func clampQueryLimit(limit, def int) int {
	if limit <= 0 {
		return def
	}
	if limit > MaxQueryLimit {
		return MaxQueryLimit
	}
	return limit
}

func sortSpansChronological(spans []Span) {
	slices.SortFunc(spans, func(a, b Span) int {
		return cmp.Or(
			a.startedAt.Compare(b.startedAt),
			strings.Compare(a.trace, b.trace),
			strings.Compare(a.span, b.span),
			strings.Compare(a.proc.name, b.proc.name),
		)
	})
}

// StartSpan begins a bounded span under parentTP (or active context if empty), auto-generating a fresh
// trace and lineage if neither carries one. The returned end callback is idempotent and records the span
// into ring (or Default() when ring is nil).
func StartSpan(ctx context.Context, ring *Ring, proc Process, instance, component, method, parentTP, lineage string, tags ...Tag) (context.Context, func(err error, errCode string, extraTags ...Tag)) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ring == nil {
		ring = Default()
	}
	var traceID, parentSpanID string
	var flags byte = 1
	if tid, pid, fl, ok := ParseTraceparent(parentTP); ok {
		traceID, parentSpanID, flags = tid, pid, fl|1
	} else if cur, ok := FromContext(ctx); ok {
		traceID, parentSpanID, flags = cur.trace, cur.span, cur.flags|1
	} else {
		traceID = newTraceID()
	}

	lin := ""
	switch {
	case ValidLineageID(lineage):
		lin = lineage
	case ValidLineageID(LineageOf(ctx)):
		lin = LineageOf(ctx)
	default:
		lin = defaultLineageID(traceID)
	}

	spanID := newSpanID()
	tc := TraceContext{trace: traceID, span: spanID, parent: parentSpanID, lineage: lin, flags: flags}
	outCtx := WithContext(ctx, tc)
	started := time.Now().UTC()
	baseTags := append([]Tag(nil), tags...)
	var ended atomic.Bool

	return outCtx, func(err error, errCode string, extraTags ...Tag) {
		if !ended.CompareAndSwap(false, true) {
			return
		}
		allTags := baseTags
		if len(extraTags) > 0 {
			allTags = append(allTags, extraTags...)
		}
		dur := max(0, time.Since(started).Milliseconds())
		ring.Record(NewSpan(traceID, spanID, parentSpanID, lin, nil, proc, instance, component, method, started, dur, statusFromErr(err), errCode, allTags))
	}
}

// StartLinkedSpan begins a fresh bounded span with its own new trace_id and span_id, linked back to
// triggering spans via links while preserving the shared causal lineage_id. Use this for asynchronous
// hops and long-lived workflows so no single span stays open across minutes or hours.
func StartLinkedSpan(ctx context.Context, ring *Ring, proc Process, instance, component, method string, links []Link, lineage string, tags ...Tag) (context.Context, func(err error, errCode string, extraTags ...Tag)) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ring == nil {
		ring = Default()
	}
	traceID := newTraceID()
	spanID := newSpanID()
	lin := ""
	switch {
	case ValidLineageID(lineage):
		lin = lineage
	case ValidLineageID(LineageOf(ctx)):
		lin = LineageOf(ctx)
	default:
		lin = defaultLineageID(traceID)
	}
	cleanLinks := append([]Link(nil), links...)
	if len(cleanLinks) == 0 {
		if cur, ok := FromContext(ctx); ok {
			cleanLinks = append(cleanLinks, Link{trace: cur.trace, span: cur.span})
		}
	}
	tc := TraceContext{trace: traceID, span: spanID, lineage: lin, flags: 1}
	outCtx := WithContext(ctx, tc)
	started := time.Now().UTC()
	baseTags := append([]Tag(nil), tags...)
	var ended atomic.Bool

	return outCtx, func(err error, errCode string, extraTags ...Tag) {
		if !ended.CompareAndSwap(false, true) {
			return
		}
		allTags := baseTags
		if len(extraTags) > 0 {
			allTags = append(allTags, extraTags...)
		}
		dur := max(0, time.Since(started).Milliseconds())
		ring.Record(NewSpan(traceID, spanID, "", lin, cleanLinks, proc, instance, component, method, started, dur, statusFromErr(err), errCode, allTags))
	}
}
