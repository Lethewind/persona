// Task-plan projections are cached by a process-wide write generation.
// Successful writes invalidate every owner, so a later read can never reuse the previous generation.
package traytell

import (
	"context"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxOwners = 8
	maxPlans  = 8192
	// maxAge bounds how long an entry can outlive a plan write made by another process or path that
	// did not call Invalidate. Writes in this process still invalidate at once.
	maxAge = 2 * time.Minute
)

var (
	generation atomic.Uint64
	now        = time.Now
)

// Invalidate advances the plan generation after a successful plan write or store replacement.
func Invalidate() { generation.Add(1) }

type ownerEntry struct {
	used    uint64
	rev     uint64
	born    time.Time
	plans   map[string]any
	history historyEntry
}

type historyEntry struct {
	valid  bool
	limit  int
	since  time.Time
	values any
}

var cache = struct {
	sync.Mutex
	tick   uint64
	owners map[any]*ownerEntry
}{owners: map[any]*ownerEntry{}}

// owner must be a stable comparable identity, normally the manager pointer.
func ownerLocked(owner any, rev uint64) *ownerEntry {
	cache.tick++
	entry := cache.owners[owner]
	if entry == nil {
		if len(cache.owners) >= maxOwners {
			var oldest any
			var used uint64 = ^uint64(0)
			for candidate, item := range cache.owners {
				if item.used < used {
					oldest, used = candidate, item.used
				}
			}
			delete(cache.owners, oldest)
		}
		entry = &ownerEntry{}
		cache.owners[owner] = entry
	}
	entry.used = cache.tick
	if at := now(); entry.rev != rev || at.Sub(entry.born) > maxAge || at.Before(entry.born) {
		entry.rev, entry.born, entry.plans, entry.history = rev, at, nil, historyEntry{}
	}
	return entry
}

// Map answers every requested id, including nil for an absent plan. The loader reads only ids not
// already cached. Returned values are read-only; the result map itself is owned by the caller.
func Map[T any](ctx context.Context, owner any, ids []string, loader func(context.Context, []string) (map[string]*T, error)) (map[string]*T, error) {
	if len(ids) == 0 {
		return map[string]*T{}, nil
	}
	unique := make([]string, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			unique = append(unique, id)
		}
	}
	for attempt := 0; attempt < 3; attempt++ {
		out := make(map[string]*T, len(unique))
		rev := generation.Load()
		cache.Lock()
		entry := ownerLocked(owner, rev)
		missing := make([]string, 0)
		for _, id := range unique {
			if cached, ok := entry.plans[id]; ok {
				if value, ok := cached.(*T); ok {
					out[id] = value
					continue
				}
			}
			missing = append(missing, id)
		}
		cache.Unlock()
		if len(missing) == 0 {
			return out, nil
		}
		loaded, err := loader(ctx, missing)
		if err != nil {
			return nil, err
		}
		cache.Lock()
		if generation.Load() != rev {
			cache.Unlock()
			continue // never mix cached hits from one generation with a load from another
		}
		entry = ownerLocked(owner, rev)
		if len(entry.plans)+len(missing) > maxPlans {
			entry.plans = nil
		}
		if entry.plans == nil {
			entry.plans = map[string]any{}
		}
		for _, id := range missing {
			value := loaded[id]
			entry.plans[id], out[id] = value, value
		}
		cache.Unlock()
		return out, nil
	}
	return loader(ctx, unique) // repeated writes: a complete uncached read is still never a mixed answer
}

// History returns plans whose selected activity timestamp is at or after since, oldest first, capped to the newest
// limit rows.
// A cache entry made at an earlier cutoff remains useful as time advances: expired rows are removed
// without another store read. A later cutoff never satisfies a request for an earlier one.
func History[T any](ctx context.Context, owner any, since time.Time, limit int,
	loader func(context.Context, time.Time) ([]*T, error), created func(*T) time.Time, id func(*T) string,
) ([]*T, error) {
	since = since.Round(0)
	rev := generation.Load()
	cache.Lock()
	entry := ownerLocked(owner, rev)
	if entry.history.valid && entry.history.limit == limit && !entry.history.since.After(since) {
		if values, ok := entry.history.values.([]*T); ok {
			out := historyWindow(values, since, limit, created)
			cache.Unlock()
			return out, nil
		}
	}
	cache.Unlock()
	loaded, err := loader(ctx, since)
	if err != nil {
		return nil, err
	}
	loaded = slices.Clone(loaded)
	sort.Slice(loaded, func(i, j int) bool {
		a, b := created(loaded[i]).Round(0), created(loaded[j]).Round(0)
		if !a.Equal(b) {
			return a.Before(b)
		}
		return id(loaded[i]) < id(loaded[j])
	})
	loaded = historyWindow(loaded, since, limit, created)
	cache.Lock()
	if generation.Load() == rev {
		entry = ownerLocked(owner, rev)
		if !entry.history.valid || entry.history.limit != limit || entry.history.since.After(since) {
			entry.history = historyEntry{valid: true, limit: limit, since: since, values: loaded}
		}
	}
	cache.Unlock()
	return slices.Clone(loaded), nil
}

func historyWindow[T any](values []*T, since time.Time, limit int, created func(*T) time.Time) []*T {
	start := sort.Search(len(values), func(i int) bool { return !created(values[i]).Round(0).Before(since) })
	if limit > 0 && len(values)-start > limit {
		start = len(values) - limit
	}
	return slices.Clone(values[start:])
}
