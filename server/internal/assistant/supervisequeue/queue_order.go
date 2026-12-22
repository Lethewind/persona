package supervisequeue

import (
	"cmp"
	"slices"
)

// InsertQueued returns a newly allocated queue slice with msg inserted according to its ascending
// priority tier (lower goes first), preserving FIFO order within each tier and across all normal-tier
// items. When pinHead is true and queue is non-empty, queue[0] remains pinned at index 0 so an
// in-flight draining head is never displaced. The input queue slice is never mutated in place.
func InsertQueued[M any](queue []M, msg M, pinHead bool, tierOf func(M) int) []M {
	out := make([]M, len(queue)+1)
	copy(out, queue)
	out[len(queue)] = msg
	orderQueued(out, pinHead, tierOf)
	return out
}

// OrderQueued applies the same stable priority ordering after an existing entry was coalesced.
func OrderQueued[M any](queue []M, pinHead bool, tierOf func(M) int) []M {
	out := slices.Clone(queue)
	orderQueued(out, pinHead, tierOf)
	return out
}

func orderQueued[M any](queue []M, pinHead bool, tierOf func(M) int) {
	start := 0
	if pinHead && len(queue) > 0 {
		start = 1
	}
	if len(queue) > start+1 && tierOf != nil {
		slices.SortStableFunc(queue[start:], func(a, b M) int {
			return cmp.Compare(tierOf(a), tierOf(b))
		})
	}
}

// MergeQueueMapDelta rebuilds only the queues changed by the local writer.
func MergeQueueMapDelta[M any](base, target, fresh map[string][]M, clone func([]M) []M, equal func([]M, []M) bool, merge func(string, []M, []M, []M) []M) map[string][]M {
	out := make(map[string][]M, len(fresh))
	for k, v := range fresh {
		out[k] = clone(v)
	}
	apply := func(k string, before, after []M) {
		if q := merge(k, before, after, out[k]); len(q) != 0 {
			out[k] = q
		} else {
			delete(out, k)
		}
	}
	for k, before := range base {
		if after := target[k]; !equal(before, after) {
			apply(k, before, after)
		}
	}
	for k, after := range target {
		if _, existed := base[k]; !existed {
			apply(k, nil, after)
		}
	}
	return out
}

// MergeQueueSlice replays per-message additions, updates, and removals from (base -> target) onto fresh,
// preserving priority tier ordering (lower tier first), FIFO order within each tier, and any pinned
// in-flight head at index 0. pinTargetHead reserves target[0] for an active drain whose attempt fields
// have not been persisted yet.
func MergeQueueSlice[M any](
	base, target, fresh []M,
	keyOf func(M) string,
	equal func(a, b M) bool,
	sameContent func(a, b M) bool,
	isHeadPinned func(M) bool,
	pinTargetHead bool,
	tierOf func(M) int,
	prioritized bool,
) []M {
	if !prioritized {
		isHeadPinned, tierOf = nil, nil // quiet carry order is not drain order
	}
	baseIdx := make(map[string]M, len(base))
	for _, m := range base {
		baseIdx[keyOf(m)] = m
	}
	targetIdx := make(map[string]M, len(target))
	for _, m := range target {
		targetIdx[keyOf(m)] = m
	}
	out := make([]M, 0, len(fresh)+len(target))
	seen := make(map[string]bool, len(fresh)+len(target))
	for _, fm := range fresh {
		k := keyOf(fm)
		bm, hadBase := baseIdx[k]
		tm, hasTarget := targetIdx[k]
		if hadBase && !hasTarget && sameContent(bm, fm) {
			continue // remove only the content generation our mutation selected
		}
		seen[k] = true
		if hadBase && hasTarget && !equal(bm, tm) && equal(bm, fm) {
			// A newer write under this ID owns its content and attempt state.
			out = append(out, tm)
		} else {
			out = append(out, fm)
		}
	}
	for _, tm := range target {
		k := keyOf(tm)
		if _, hadBase := baseIdx[k]; !hadBase && !seen[k] {
			out = append(out, tm)
			seen[k] = true
		}
	}
	if len(out) <= 1 {
		return out
	}
	targetHeadAtFront := false
	if pinTargetHead && len(target) > 0 {
		headKey := keyOf(target[0])
		for i := range out {
			if keyOf(out[i]) == headKey {
				if i > 0 {
					head := out[i]
					copy(out[1:i+1], out[:i])
					out[0] = head
				}
				targetHeadAtFront = true
				break
			}
		}
	}
	if !targetHeadAtFront && isHeadPinned != nil && len(target) > 0 && isHeadPinned(target[0]) && !isHeadPinned(out[0]) {
		headKey := keyOf(target[0])
		for i := 1; i < len(out); i++ {
			if keyOf(out[i]) == headKey {
				head := out[i]
				copy(out[1:i+1], out[:i])
				out[0] = head
				break
			}
		}
	}
	start := 0
	if targetHeadAtFront || isHeadPinned != nil && isHeadPinned(out[0]) {
		start = 1
	}
	if len(out) > start+1 && tierOf != nil {
		slices.SortStableFunc(out[start:], func(a, b M) int {
			return cmp.Compare(tierOf(a), tierOf(b))
		})
	}
	return out
}
