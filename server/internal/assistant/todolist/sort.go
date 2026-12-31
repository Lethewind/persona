package todolist

import (
	"cmp"
	"slices"
	"strings"
	"time"
)

// SortByCreatedDesc orders list newest-first with ties broken by ID, using an index sort and
// in-place cycle permutation so large row structs are moved at most O(N) times instead of O(N log N).
func SortByCreatedDesc[T any](list []T, key func(*T) (time.Time, string)) {
	if len(list) <= 1 {
		return
	}
	sorted := true
	prevAt, prevID := key(&list[0])
	for i := 1; i < len(list); i++ {
		at, id := key(&list[i])
		if cmp.Or(at.Compare(prevAt), strings.Compare(prevID, id)) > 0 {
			sorted = false
			break
		}
		prevAt, prevID = at, id
	}
	if sorted {
		return
	}
	type sortKey struct {
		createdAt time.Time
		id        string
		idx       int
	}
	keys := make([]sortKey, len(list))
	for i := range list {
		at, id := key(&list[i])
		keys[i] = sortKey{createdAt: at, id: id, idx: i}
	}
	slices.SortFunc(keys, func(a, b sortKey) int {
		return cmp.Or(b.createdAt.Compare(a.createdAt), strings.Compare(a.id, b.id))
	})
	for i := range keys {
		if keys[i].idx == i || keys[i].idx < 0 {
			continue
		}
		tmp := list[i]
		cur := i
		for {
			next := keys[cur].idx
			keys[cur].idx = -1
			if next == i {
				list[cur] = tmp
				break
			}
			list[cur] = list[next]
			cur = next
		}
	}
}
