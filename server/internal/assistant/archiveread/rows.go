package archiveread

import (
	"reflect"
	"slices"
	"sync"

	"github.com/nwverse/persona/server/internal/proto"
)

const maxSnapshots = 8

type snapshotRows struct {
	used uint64
	rows map[string]proto.Session
	keys []string
	tail []proto.Session
}

var rowCache = struct {
	sync.Mutex
	tick      uint64
	snapshots map[any]*snapshotRows
}{snapshots: map[any]*snapshotRows{}}

// AppendArchiveRows appends the immutable archive snapshot's retained rows to listed. snapshot is
// a stable comparable identity replaced whenever records change. Row projections are reused only
// within that identity; the returned top-level slice and its row values belong to the caller.
func AppendArchiveRows[T any](listed []proto.Session, snapshot any, records map[string]T, keys []string, makeRow func(T) proto.Session) []proto.Session {
	if len(keys) == 0 {
		return listed
	}
	out := slices.Grow(listed, len(keys))
	if v := reflect.ValueOf(snapshot); !v.IsValid() || v.Kind() == reflect.Pointer && v.IsNil() {
		// no stable identity (a nil pointer would be shared by unrelated record sets): never cached
		for _, key := range keys {
			out = append(out, makeRow(records[key]))
		}
		return out
	}
	rowCache.Lock()
	defer rowCache.Unlock()
	rowCache.tick++
	entry := rowCache.snapshots[snapshot]
	if entry == nil {
		if len(rowCache.snapshots) >= maxSnapshots {
			var oldest any
			var used uint64 = ^uint64(0)
			for candidate, item := range rowCache.snapshots {
				if item.used < used {
					oldest, used = candidate, item.used
				}
			}
			delete(rowCache.snapshots, oldest)
		}
		entry = &snapshotRows{rows: map[string]proto.Session{}}
		rowCache.snapshots[snapshot] = entry
	}
	entry.used = rowCache.tick
	if entry.tail != nil && slices.Equal(entry.keys, keys) {
		return append(out, entry.tail...)
	}
	start := len(out)
	for _, key := range keys {
		row, ok := entry.rows[key]
		if !ok {
			row = makeRow(records[key])
			entry.rows[key] = row
		}
		out = append(out, row)
	}
	entry.keys, entry.tail = slices.Clone(keys), slices.Clone(out[start:])
	return out
}
