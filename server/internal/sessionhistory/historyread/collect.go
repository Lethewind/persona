// Package historyread reads sessions.history pages from runtimes and machines and returns merged wire answers.
// Callers supply the RPC and apply their own visibility rules before rows enter the merge.
//
//persona:layer application
package historyread

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/sessionhistory"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
)

// Bound the work per source even when every row is filtered out.
const collectPages = 20

// CursorKey translates the validated cursor to the exclusive lower bound in the merge order.
func CursorKey(q historywire.Query) *sessionhistory.Key {
	if q.After == nil {
		return nil
	}
	k := sessionhistory.NewKey(q.After.T, q.After.K)
	return &k
}

// Page is one source response, including progress past rows omitted by the caller.
type Page[T any] struct {
	items    []sessionhistory.Item[T]
	reached  *sessionhistory.Key
	next     string
	complete bool
}

// NewPage starts a page with the source's own continuation and completeness.
func NewPage[T any](next string, complete bool) Page[T] {
	return Page[T]{next: next, complete: complete}
}

// Add includes a visible row.
func (p *Page[T]) Add(key sessionhistory.Key, row T) {
	p.items = append(p.items, sessionhistory.NewItem(key, row))
}

// Reach records how far the source read, including rows left out of the page.
func (p *Page[T]) Reach(key sessionhistory.Key) {
	if p.reached == nil || p.reached.Before(key) {
		p.reached = &key
	}
}

// Fetch asks a source for one page using its opaque cursor.
type Fetch[T any] func(ctx context.Context, q historywire.Query, cursor string) (Page[T], error)

// Collect reads a source until it has a page of items after the key (or the source has no more), paging with the
// source's own cursor. The window's end is brought down to the key's time, so a source is not paged from its newest
// row for every page of the merge. complete: every page read said so.
func Collect[T any](ctx context.Context, fetch Fetch[T], q historywire.Query) (sessionhistory.Part[T], bool, error) {
	if q.Limit <= 0 {
		var empty sessionhistory.Part[T]
		return empty, true, nil
	}
	after := CursorKey(q)
	sub := historywire.Query{Since: q.Since, Until: q.Until, Limit: min(historywire.MaxLimit, q.Limit+50)}
	if after != nil {
		if end := time.UnixMilli(after.Millis + 1); end.Before(sub.Until) {
			sub.Until = end
		}
	}
	var part sessionhistory.Part[T]
	var cursor string
	var seenCursors map[string]struct{}
	complete := true
	in := func(k sessionhistory.Key) bool {
		return k.Millis >= q.Since.UnixMilli() && k.Millis < sub.Until.UnixMilli() && (after == nil || after.Before(k))
	}
	reach := func(k sessionhistory.Key) {
		if part.Reached == nil || part.Reached.Before(k) {
			part.Reached = &k
		}
	}
	for i := 0; i < collectPages; i++ {
		page, err := fetch(ctx, sub, cursor)
		if err != nil {
			var empty sessionhistory.Part[T]
			return empty, false, err
		}
		complete = complete && page.complete
		for _, it := range page.items {
			if in(it.Key) {
				part.Items = append(part.Items, it)
				reach(it.Key)
			}
		}
		if page.reached != nil && in(*page.reached) {
			reach(*page.reached)
		}
		if page.next == "" {
			part.Items, part.Reached = sessionhistory.Sorted(part.Items), nil
			return part, complete, nil
		}
		if _, repeated := seenCursors[page.next]; repeated {
			part.Items, part.Reached = sessionhistory.Sorted(part.Items), nil
			return part, false, nil
		}
		if len(part.Items) >= q.Limit {
			break
		}
		if seenCursors == nil {
			seenCursors = make(map[string]struct{}, 4)
		}
		seenCursors[page.next] = struct{}{}
		cursor = page.next
	}
	part.Items, part.More = sessionhistory.Sorted(part.Items), true
	return part, complete, nil
}

// Answer attaches the sources' coverage and the continuation to one merged page.
func Answer(parts []sessionhistory.Part[historywire.Row], sources []historywire.SourceState, limit int) historywire.Answer {
	page, next := sessionhistory.Merge(parts, limit)
	ans := historywire.Answer{Rows: make([]historywire.Row, len(page)), Complete: true, Sources: sources}
	for i, it := range page {
		ans.Rows[i] = it.V
	}
	for _, s := range sources {
		ans.Complete = ans.Complete && s.Honored && s.Complete
	}
	if next != nil {
		ans.NextCursor = historywire.EncodeCursor(historywire.Cursor{T: next.Millis, K: next.Name})
	}
	return ans
}
