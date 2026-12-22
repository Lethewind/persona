package spacework

import (
	"context"
	"sync"
)

// NoteReader reads persisted conversation spaces by session ID. A nil reader means only the
// in-memory cache can answer. Unlike RefNotes, an empty cached value is already authoritative.
type NoteReader interface {
	ConversationSpaces(context.Context, []string) (map[string]string, error)
}

// Notes returns cached spaces and batch-loads misses. Successful reads are merged without letting
// an older empty result replace a non-empty space learned concurrently. A read error returns the
// cached hits and the error so privacy-sensitive callers can fail closed.
func Notes(ctx context.Context, ids []string, cache *map[string]string, mu *sync.Mutex, reader NoteReader) (map[string]string, error) {
	out := make(map[string]string, len(ids))
	var miss []string
	mu.Lock()
	for _, id := range ids {
		if space, ok := (*cache)[id]; ok {
			out[id] = space
		} else {
			miss = append(miss, id)
		}
	}
	mu.Unlock()
	if reader == nil || len(miss) == 0 {
		return out, nil
	}
	got, err := reader.ConversationSpaces(ctx, miss)
	if err != nil {
		return out, err
	}
	mu.Lock()
	for id, space := range got {
		if *cache == nil {
			*cache = map[string]string{}
		}
		if was, ok := (*cache)[id]; !ok || was == "" {
			(*cache)[id] = space
		}
		out[id] = (*cache)[id]
	}
	mu.Unlock()
	return out, nil
}
