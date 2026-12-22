package traytell

import (
	"encoding/json"
	"sync"
)

const (
	maxRowOwners = 4
	maxRowBytes  = 16 << 20
)

type encodedRows struct {
	used  uint64
	gen   uint64
	valid bool
	raw   []byte
}

var rowsCache = struct {
	sync.Mutex
	tick   uint64
	owners map[any]*encodedRows
}{owners: map[any]*encodedRows{}}

// CachedRows lazily encodes one manager's list for one to-do generation. The generation is the
// invalidation token: a to-do push advances it before a new tray round can consume the rows.
// The returned bytes are read-only and owned by the cache.
func CachedRows(owner any, gen uint64, value any) func() []byte {
	return func() []byte {
		rowsCache.Lock()
		entry := rowsCache.owners[owner]
		if entry != nil && entry.valid && entry.gen == gen {
			raw := entry.raw
			rowsCache.Unlock()
			return raw
		}
		rowsCache.Unlock()
		raw, _ := json.Marshal(value)
		if len(raw) > maxRowBytes {
			return raw
		}
		rowsCache.Lock()
		defer rowsCache.Unlock()
		rowsCache.tick++
		entry = rowsCache.owners[owner]
		if entry == nil {
			if len(rowsCache.owners) >= maxRowOwners {
				var oldest any
				var used uint64 = ^uint64(0)
				for candidate, item := range rowsCache.owners {
					if item.used < used {
						oldest, used = candidate, item.used
					}
				}
				delete(rowsCache.owners, oldest)
			}
			entry = &encodedRows{}
			rowsCache.owners[owner] = entry
		}
		entry.used = rowsCache.tick
		if entry.valid && entry.gen == gen {
			return entry.raw
		}
		entry.gen, entry.raw, entry.valid = gen, raw, true
		return raw
	}
}
