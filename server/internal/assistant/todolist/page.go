package todolist

import "encoding/json"

// EncodePage encodes at most limit rows beginning at start, stopping before budget except that
// one oversized row is returned whole. last is the source index of the final encoded row.
func EncodePage[T any](rows []T, limit, start, budget int, encode func(T) ([]byte, error)) (page []json.RawMessage, last int, hasMore, oversized bool) {
	last = -1
	page = make([]json.RawMessage, 0, min(limit, len(rows)-start))
	used := 0
	for i := start; i < len(rows); i++ {
		if len(page) == limit {
			break
		}
		raw, err := encode(rows[i])
		if err != nil {
			break
		}
		size := len(raw) + 1
		if len(page) > 0 && used+size > budget {
			break
		}
		page = append(page, json.RawMessage(raw))
		used += size
		if len(page) == 1 && size > budget {
			oversized = true
		}
	}
	if len(page) == 0 {
		return page, -1, false, false
	}
	last = start + len(page) - 1
	return page, last, last+1 < len(rows), oversized
}
