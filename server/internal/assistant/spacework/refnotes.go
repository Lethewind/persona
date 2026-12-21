package spacework

import (
	"context"
	"sync"
)

// RefNoteReader reads the persisted notes for exact (machine, session) pairs. The concrete store
// (the database) implements it; a nil reader means only the in-memory cache can answer.
type RefNoteReader interface {
	ConversationSpacesByRefs(ctx context.Context, refs [][2]string) (map[[2]string]string, error)
}

// RefNotes returns the exact (machine, session) notes for refs from the pair-keyed cache, then
// batch-loads the misses through reader and merges successful rows back into cache. A non-empty cached
// space is an authoritative hit: durable non-empty spaces are monotonic and can never regress to "".
// An empty cached value is not authoritative while a reader exists, because an older process may have
// written "" before the durable non-empty space survived a restart; such pairs are re-verified against
// the store. With a nil reader (pure in-memory mode) even "" is a real note. cache is lazily
// initialized under mu. A load error returns the authoritative cached hits and the error so the caller
// can log and fail closed upstream.
func RefNotes(ctx context.Context, refs [][2]string, cache *map[[2]string]string, mu *sync.Mutex, reader RefNoteReader) (map[[2]string]string, error) {
	out := map[[2]string]string{}
	mu.Lock()
	if *cache == nil {
		*cache = map[[2]string]string{}
	}
	miss := make([][2]string, 0)
	for _, k := range refs {
		sp, ok := (*cache)[k]
		if ok && (reader == nil || sp != "") {
			out[k] = sp
		} else {
			miss = append(miss, k)
		}
	}
	mu.Unlock()
	if reader == nil || len(miss) == 0 {
		return out, nil
	}
	got, err := reader.ConversationSpacesByRefs(ctx, miss)
	if err != nil {
		return out, err
	}
	mu.Lock()
	for k, sp := range got {
		// Keep the monotonic rule on write-back: a stale read of "" must never overwrite a
		// non-empty space a concurrent note already promoted into the cache, and the returned
		// value takes that non-empty priority.
		if cur, ok := (*cache)[k]; ok && cur != "" {
			sp = cur
		}
		out[k] = sp
		(*cache)[k] = sp
	}
	mu.Unlock()
	return out, nil
}
