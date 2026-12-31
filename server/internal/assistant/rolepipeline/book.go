package rolepipeline

import (
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// parallelStart identifies one parallel verification round's dispatch slot, so concurrent dispatches for different
// documents or rounds do not suppress each other.
type parallelStart struct {
	TodoID     string
	CreatedAt  time.Time
	Stage      int
	Round      int
	Generation int
}

const (
	rolePipelineAbsentLimit = 8192
	rolePipelineColdLimit   = 2048
)

// Book is the manager's in-memory collaboration pipeline cache and parallel-dispatch start fence.
type Book struct {
	mu       sync.Mutex
	writeGen uint64
	// byTodo and coldByTodo hold only documents returned by Clone; copyCached depends on it.
	byTodo map[string]*assistantwire.RolePipeline
	// coldByTodo caches immutable pipelines loaded for non-resident (cold) to-dos; bounded to avoid
	// unbounded growth over large archives.
	coldByTodo map[string]*assistantwire.RolePipeline
	// absent records to-do IDs observed to have no persisted pipeline row so repeated list projections
	// avoid querying thousands of cold IDs on every build. Cleared/invalidated on local writes.
	absent   map[string]struct{}
	starting map[parallelStart]bool
	// polling holds the pipeline/run keys whose periodic reconciliation is in flight, across ticks.
	polling map[string]struct{}
}

// Cached returns an independent copy of the cached pipeline document, or nil.
func (b *Book) Cached(todoID string) *assistantwire.RolePipeline {
	b.mu.Lock()
	defer b.mu.Unlock()
	if p := b.byTodo[todoID]; p != nil {
		return copyCached(p)
	}
	return nil
}

// SetCached replaces the cached document with an independent copy when it is newer than the cached one, preserving
// monotonic revisions so a lagging reader cannot roll the cache back.
func (b *Book) SetCached(todoID string, p *assistantwire.RolePipeline) {
	b.mu.Lock()
	if b.byTodo == nil {
		b.byTodo = map[string]*assistantwire.RolePipeline{}
	}
	b.writeGen++
	delete(b.absent, todoID)
	delete(b.coldByTodo, todoID)
	cur := b.byTodo[todoID]
	if cur == nil || p.CreatedAt.After(cur.CreatedAt) || p.CreatedAt.Equal(cur.CreatedAt) && p.Revision > cur.Revision {
		b.byTodo[todoID] = Clone(p)
	}
	b.mu.Unlock()
}

// PutCachedIfAbsent stores an independent copy only when no document is cached for todoID.
func (b *Book) PutCachedIfAbsent(todoID string, p *assistantwire.RolePipeline) {
	b.mu.Lock()
	if b.byTodo == nil {
		b.byTodo = map[string]*assistantwire.RolePipeline{}
	}
	b.writeGen++
	delete(b.absent, todoID)
	delete(b.coldByTodo, todoID)
	if b.byTodo[todoID] == nil {
		b.byTodo[todoID] = Clone(p)
	}
	b.mu.Unlock()
}

// DropCached forgets the cached document.
func (b *Book) DropCached(todoID string) {
	b.mu.Lock()
	b.writeGen++
	delete(b.byTodo, todoID)
	delete(b.coldByTodo, todoID)
	delete(b.absent, todoID)
	b.mu.Unlock()
}

// SaveCached applies the storeless compare-and-set branch and caches the saved copy.
func (b *Book) SaveCached(p *assistantwire.RolePipeline, expected int64) (*assistantwire.RolePipeline, error) {
	b.mu.Lock()
	if b.byTodo == nil {
		b.byTodo = map[string]*assistantwire.RolePipeline{}
	}
	cur := b.byTodo[string(p.TodoID)]
	saved, err := CleanupCached(cur, p, expected)
	if err == nil {
		b.writeGen++
		delete(b.absent, string(p.TodoID))
		delete(b.coldByTodo, string(p.TodoID))
		b.byTodo[string(p.TodoID)] = Clone(p)
	}
	b.mu.Unlock()
	return saved, err
}

// tryStart claims one parallel-dispatch start slot for key.
func (b *Book) tryStart(key parallelStart) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.starting == nil {
		b.starting = map[parallelStart]bool{}
	}
	if b.starting[key] {
		return false
	}
	b.starting[key] = true
	return true
}

// endStart releases the parallel-dispatch slot for key.
func (b *Book) endStart(key parallelStart) {
	b.mu.Lock()
	delete(b.starting, key)
	b.mu.Unlock()
}

// CachedMany returns independent copies of the cached documents for ids and the ids that are not cached.
func (b *Book) CachedMany(ids []string) (map[string]*assistantwire.RolePipeline, []string) {
	loaded, missing, _ := b.CachedManyWithGen(ids)
	return loaded, missing
}

// CachedManyWithGen returns independent copies of cached resident and cold pipeline documents,
// the subset of ids that still require a store read (excluding ids known to be absent), and
// a generation token for guarding subsequent MarkAbsent / SetColdCached calls.
func (b *Book) CachedManyWithGen(ids []string) (map[string]*assistantwire.RolePipeline, []string, uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	loaded := make(map[string]*assistantwire.RolePipeline)
	seen := make(map[string]struct{}, len(ids))
	var missing []string
	for _, id := range ids {
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		if p := b.byTodo[id]; p != nil {
			loaded[id] = copyCached(p)
		} else if p := b.coldByTodo[id]; p != nil {
			loaded[id] = copyCached(p)
		} else if _, knownAbsent := b.absent[id]; !knownAbsent {
			missing = append(missing, id)
		}
	}
	return loaded, missing, b.writeGen
}

// MarkAbsent records ids observed to have no persisted pipeline row if no write happened since gen.
func (b *Book) MarkAbsent(gen uint64, ids []string) {
	if len(ids) == 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.writeGen != gen {
		return
	}
	if b.absent == nil {
		b.absent = make(map[string]struct{}, min(len(ids), rolePipelineAbsentLimit))
	} else if len(b.absent)+len(ids) > rolePipelineAbsentLimit {
		clear(b.absent)
	}
	for _, id := range ids {
		if b.byTodo[id] == nil && b.coldByTodo[id] == nil {
			if len(b.absent) >= rolePipelineAbsentLimit {
				break
			}
			b.absent[id] = struct{}{}
		}
	}
}

// SetColdCached stores an independent copy of a non-resident pipeline document if no write happened since gen.
func (b *Book) SetColdCached(gen uint64, todoID string, p *assistantwire.RolePipeline) {
	if p == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.writeGen != gen || b.byTodo[todoID] != nil {
		return
	}
	delete(b.absent, todoID)
	if b.coldByTodo == nil {
		b.coldByTodo = map[string]*assistantwire.RolePipeline{}
	} else if _, exists := b.coldByTodo[todoID]; !exists && len(b.coldByTodo) >= rolePipelineColdLimit {
		clear(b.coldByTodo)
	}
	b.coldByTodo[todoID] = Clone(p)
}

// MergeFetched records missing IDs absent from fresh, caches resident or cold entries in Book, and merges
// resolved documents into loaded.
func (b *Book) MergeFetched(gen uint64, missing []string, fresh, loaded map[string]*assistantwire.RolePipeline,
	storeResident func(id string, p *assistantwire.RolePipeline) bool, after func(id string, p *assistantwire.RolePipeline) *assistantwire.RolePipeline) {
	var absent []string
	for _, id := range missing {
		if fresh[id] == nil {
			absent = append(absent, id)
		}
	}
	if len(absent) > 0 {
		b.MarkAbsent(gen, absent)
	}
	for id, p := range fresh {
		if !storeResident(id, p) {
			b.SetColdCached(gen, id, p)
		}
		if cur := after(id, p); cur != nil {
			loaded[id] = cur
		} else {
			loaded[id] = p
		}
	}
}

// StartingFor reports whether a parallel-dispatch start for todoID is currently in flight.
func (b *Book) StartingFor(todoID string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for key, on := range b.starting {
		if on && key.TodoID == todoID {
			return true
		}
	}
	return false
}

// Outstanding snapshots unresolved deliveries and active missing-receipt watchers while the cache lock is held.
func (b *Book) Outstanding() map[string]*assistantwire.RolePipeline {
	b.mu.Lock()
	defer b.mu.Unlock()
	return outstanding(b.byTodo, copyCached)
}

// PersonalTurnIDs lists cached pipelines with a live personal Agent turn.
func (b *Book) PersonalTurnIDs() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var ids []string
	for id, p := range b.byTodo {
		if p.PersonalTurn != nil && p.PersonalTurn.ID != "" {
			ids = append(ids, id)
		}
	}
	return ids
}
