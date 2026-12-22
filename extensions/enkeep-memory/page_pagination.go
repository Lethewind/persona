package main

// page_pagination.go holds the shared offset/window math and the in-place pager
// controls used by long lists. Paging never opens a pushed page: the next/prev
// actions return a new view for the same state slot, so a long browsing session
// does not consume the host's navigation stack (Apple caps it at eight levels).

import (
	"fmt"
	"strconv"

	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	// reviewPageSize is the review queue's page size, unchanged from PR 1.
	reviewPageSize = 100
	// reviewBatchPageSize is the batch picker's page size. It stays at or below
	// the host's legacy multichoice toggle limit (multiTogglesMost = 20 in
	// server/internal/extension/ui_v6.go), so UI v1/v2 render one toggle per item
	// instead of falling back to a comma-separated text field.
	reviewBatchPageSize = 20
)

// pagerWindow is the clamped slice window for a list of total items.
type pagerWindow struct {
	Offset int // zero-based offset of the first item on this page
	Limit  int // items on this page (at most size)
	Total  int
	From   int // one-based first item number
	To     int // one-based last item number
	Pages  int // total page count (at least 1 when Total > 0)
	Page   int // one-based current page
}

// newPager clamps an external offset to the last valid page instead of wrapping
// to the first page: after deciding the last item on a page the list shrinks and
// the user should land on the last remaining page, not on page one.
func newPager(offset, total, size int) pagerWindow {
	if size <= 0 {
		size = reviewPageSize
	}
	if total <= 0 {
		return pagerWindow{Offset: 0, Limit: 0, Total: 0, Pages: 0, Page: 1}
	}
	pages := (total + size - 1) / size
	if offset < 0 {
		offset = 0
	}
	if offset >= total {
		offset = (pages - 1) * size
	}
	limit := total - offset
	if limit > size {
		limit = size
	}
	return pagerWindow{
		Offset: offset,
		Limit:  limit,
		Total:  total,
		From:   offset + 1,
		To:     offset + limit,
		Pages:  pages,
		Page:   offset/size + 1,
	}
}

// parseOffset reads a state offset. A missing or malformed value is the first page.
func parseOffset(sub string) int {
	n, err := strconv.Atoi(sub)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// nextOffset returns the offset for the direction action, clamped by newPager.
func pageOffsetAfter(sub string, total, size int, forward bool) int {
	w := newPager(parseOffset(sub), total, size)
	if forward {
		if w.Offset+size < total {
			return w.Offset + size
		}
		return w.Offset
	}
	if w.Offset == 0 {
		return 0
	}
	return max(0, w.Offset-size)
}

// pagerSection renders the position line plus prev/next actions. Both actions are
// plain ui.action ids (no Push), so the view is replaced in place.
func pagerSection(t tr, scope string, w pagerWindow) wire.Section {
	items := []wire.Component{
		secondary(t.f("第 %d–%d 条，共 %d 条", "%d–%d of %d", w.From, w.To, w.Total)),
	}
	if w.Offset > 0 {
		items = append(items, button(t.s("上一页", "Previous page"), scope+":prev", ""))
	}
	if w.To < w.Total {
		items = append(items, button(t.s("下一页", "Next page"), scope+":next", ""))
	}
	return wire.Section{Items: items}
}

// pagerAction returns true when act is one of the in-place pager actions.
func isPagerAction(act, scope string) bool {
	return act == scope+":prev" || act == scope+":next"
}

// pagerDirection reports whether a pager action moves forward.
func pagerDirection(act, scope string) bool { return act == scope+":next" }

// pagerStateText is the stable offset carried in page.Sub for a pager.
func pagerOffset(w pagerWindow) string { return fmt.Sprint(w.Offset) }
