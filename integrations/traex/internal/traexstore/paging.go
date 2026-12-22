package traexstore

import (
	"sort"

	runtimesdk "github.com/nwverse/persona/integrations/runtime-sdk-go"
)

// PageParams is the complete session.items slicing contract. Every field is
// optional; the zero value pages the newest default window backwards.
type PageParams struct {
	// AfterSeq returns only items with seq > AfterSeq (forward catch-up). A
	// non-nil pointer distinguishes an explicit after_seq (including 0, which
	// pages from the oldest item) from an omitted cursor.
	AfterSeq *int64
	// BeforeSeq pages backwards and returns only items with seq < BeforeSeq.
	BeforeSeq int64
	// FromSeq + ThroughSeq select the inclusive [FromSeq, ThroughSeq] range.
	FromSeq    int64
	ThroughSeq int64
	// Turns asks for the window starting at the given number of user turns from
	// the end (1..10). Ignored when zero.
	Turns int
	// Limit caps the returned window. Its meaning follows the active mode.
	Limit int
}

// Page is one sliced item window with truthful boundary cursors. ToSeq is the
// seq of the last item actually returned (or the effective window bound when the
// window is empty), never the global end when the window was truncated.
type Page struct {
	Items     []runtimesdk.SessionItem
	ToSeq     int64
	FromSeq   int64
	HasMore   bool
	MoreAfter bool
	// More is the range-page truncation flag (the canonical session.items
	// from_seq/through_seq contract returns "more", not "has_more").
	More bool
}

// DefaultBackwardLimit is the newest-window size when neither limit nor turns
// is supplied, matching the canonical runtime SDK page() behaviour.
const DefaultBackwardLimit = 80

// MaxBackwardLimit caps an explicit backward limit.
const MaxBackwardLimit = 500

// MaxForwardLimit caps an after_seq catch-up window.
const MaxForwardLimit = 500

// RangeItemCap caps one from_seq/through_seq page.
const RangeItemCap = 1000

// MaxTurns is the largest turn count the page heuristic accepts.
const MaxTurns = 10

// PageItems slices an already-projected transcript with the same rules as
// ReadPage. It lets the driver page an in-memory live-only item log.
func PageItems(items []runtimesdk.SessionItem, p PageParams) Page {
	return pageItems(items, p)
}

// pageItems slices a fully projected, ascending-seq transcript. The projection
// is dense and monotonic (seq starts at 1), but the boundary comparisons are
// written against item seq values so a shared-seq group is never split.
func pageItems(all []runtimesdk.SessionItem, p PageParams) Page {
	n := tipSeq(all)

	// 1) Explicit inclusive range wins.
	if p.ThroughSeq > 0 {
		return pageRange(all, p.FromSeq, p.ThroughSeq, n)
	}

	// 2) Forward catch-up after an explicit cursor. A present after_seq:0 is a
	// valid request for the oldest page, not the backward default window.
	if p.AfterSeq != nil {
		return pageAfter(all, *p.AfterSeq, p.Limit, n)
	}

	// 3) Backwards paging from the tail or before a cursor.
	base := all
	if p.BeforeSeq > 0 {
		base = filterBefore(all, p.BeforeSeq)
	}
	return pageBackward(base, p.BeforeSeq, p.Turns, p.Limit, n)
}

func tipSeq(all []runtimesdk.SessionItem) int64 {
	var tip int64
	for _, it := range all {
		if it.Seq > tip {
			tip = it.Seq
		}
	}
	return tip
}

func pageRange(all []runtimesdk.SessionItem, from, through, n int64) Page {
	lo := from
	if lo <= 0 {
		lo = 1
	}
	// Select the inclusive span by scanning; never size a slice from
	// hi-lo+1, which is negative when a stale/rewritten cursor asks for a
	// span past the tip or inverted (from > through).
	hasMore := false
	rng := make([]runtimesdk.SessionItem, 0, len(all))
	for _, it := range all {
		if it.Seq < lo {
			hasMore = true
			continue
		}
		if it.Seq <= through {
			rng = append(rng, it)
		}
	}

	// Cap the page while keeping every item sharing one seq on the same page.
	end := len(rng)
	if end > RangeItemCap {
		end = RangeItemCap
	}
	for end < len(rng) && rng[end].Seq == rng[end-1].Seq {
		end++
	}
	more := end < len(rng)
	out := rng[:end]

	lastSeq := int64(0)
	if len(out) > 0 {
		lastSeq = out[len(out)-1].Seq
	}
	// Canonical span cursor (runtime-sdk/lib/items.js page()): a truncated
	// page ends at its last item; a complete/empty span anchors at
	// min(source tip, through). For an out-of-tip or inverted span this yields
	// an empty page whose from_seq == to_seq at that anchor, so a reader with a
	// stale cursor restarts at the current generation instead of panicking.
	to := lastSeq
	if !more {
		to = maxInt64(lastSeq, minInt64(n, through))
	}
	fromSpan := minInt64(maxInt64(0, from-1), to)
	return Page{
		Items:     out,
		ToSeq:     to,
		FromSeq:   fromSpan,
		More:      more,
		HasMore:   hasMore,
		MoreAfter: to < n,
	}
}

func pageAfter(all []runtimesdk.SessionItem, after int64, limit int, n int64) Page {
	cand := make([]runtimesdk.SessionItem, 0)
	for _, it := range all {
		if it.Seq > after {
			cand = append(cand, it)
		}
	}
	cap := limit
	if cap <= 0 {
		cap = MaxForwardLimit
	}
	if cap > MaxForwardLimit {
		cap = MaxForwardLimit
	}
	truncated := false
	if len(cand) > cap {
		// Keep a shared-seq group together at the cut.
		cut := cap
		for cut < len(cand) && cand[cut].Seq == cand[cut-1].Seq {
			cut++
		}
		truncated = cut < len(cand)
		cand = cand[:cut]
	}
	// A non-truncated catch-up reaches the global tip; a truncated page reports
	// its own last seq so the caller continues from the real window end.
	to := n
	if truncated || len(cand) > 0 {
		to = cand[len(cand)-1].Seq
	}
	if len(cand) == 0 {
		to = n
	}
	// Catch-up pages never page backwards; more_after means a newer tail still
	// exceeds the cap.
	return Page{Items: cand, ToSeq: to, HasMore: false, MoreAfter: truncated}
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func minInt64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

func pageBackward(base []runtimesdk.SessionItem, beforeSeq int64, turns, limit int, globalN int64) Page {
	m := len(base)
	start := 0

	switch {
	case turns > 0:
		want := turns
		if want > MaxTurns {
			want = MaxTurns
		}
		maxItems := limit
		if maxItems <= 0 {
			maxItems = MaxItems
		}
		if maxItems > MaxItems {
			maxItems = MaxItems
		}
		minStart := m - maxItems
		if minStart < 0 {
			minStart = 0
		}
		turnCount := 0
		lastUser := -1
		start = minStart
		for i := m - 1; i >= minStart; i-- {
			it := base[i]
			// A multi-part user turn (e.g. text + image at the same seq) counts
			// once, matching runtime-sdk/lib/items.js page().
			if isUserMessageItem(it) && i > 0 && isUserMessageItem(base[i-1]) && base[i-1].Seq == it.Seq {
				continue
			}
			// Anchor fallback records the newest ANY user text/image row, taken
			// before the isPagePrompt filter: a window that holds only automatic
			// supervision/wake/scheduled records (or whose real question lies
			// past the item cap) still reaches the fallback. Mirrors the
			// lastUser assignment in runtime-sdk/lib/items.js page().
			if isUserMessageItem(it) {
				if lastUser < 0 {
					lastUser = i
				}
			}
			if !isPagePrompt(it) {
				continue
			}
			turnCount++
			if turnCount == want {
				start = i
				break
			}
		}
		if turnCount == 0 && lastUser >= 0 {
			start = lastUser
		}
		for start > 0 && base[start].Seq == base[start-1].Seq {
			start--
		}
	default:
		cap := limit
		if cap <= 0 {
			cap = DefaultBackwardLimit
		}
		if cap > MaxBackwardLimit {
			cap = MaxBackwardLimit
		}
		start = m - cap
		if start < 0 {
			start = 0
		}
		for start > 0 && base[start].Seq == base[start-1].Seq {
			start--
		}
	}

	out := base[start:]
	to := globalN
	if beforeSeq > 0 {
		// A before-cursor page reports the actual last seq of the window rather
		// than the global end.
		to = 0
		if len(out) > 0 {
			to = out[len(out)-1].Seq
		}
	}

	hasMore := start > 0
	moreAfter := false
	if beforeSeq > 0 && len(out) > 0 {
		moreAfter = out[len(out)-1].Seq < globalN
	} else if beforeSeq > 0 {
		moreAfter = beforeSeq <= globalN
	}
	return Page{Items: out, ToSeq: to, HasMore: hasMore, MoreAfter: moreAfter}
}

func filterBefore(all []runtimesdk.SessionItem, before int64) []runtimesdk.SessionItem {
	out := make([]runtimesdk.SessionItem, 0, len(all))
	for _, it := range all {
		if it.Seq < before {
			out = append(out, it)
		}
	}
	return out
}

func isUserMessageItem(it runtimesdk.SessionItem) bool {
	return it.Role == "user" && (it.Kind == "text" || it.Kind == "image" || it.Kind == "")
}

// isPagePrompt reports whether an item starts a real user turn for the turns
// heuristic. A user text/image row counts unless it is a supervision, wake,
// injected, follow-up or scheduled system auto-record carrying one of the
// canonical Persona templates. The node pages before the hub attaches
// injected provenance, so the exact templates must be recognized here
// (integrations/runtime-sdk/lib/items.js isPagePrompt).
func isPagePrompt(it runtimesdk.SessionItem) bool {
	if it.Role != "user" {
		return false
	}
	switch it.Kind {
	case "text", "image", "":
	default:
		return false
	}
	// A client message id marks a message the client authored and reconciled;
	// user provenance takes precedence over an embedded auto template.
	if it.ClientMsgID != "" {
		return true
	}
	if it.Kind == "image" {
		return true
	}
	return !isAutomaticPromptText(it.Text)
}

// sortItemsBySeq is a defensive ordering helper; projections already arrive
// ascending. It exists for callers that merge live and disk windows.
func sortItemsBySeq(items []runtimesdk.SessionItem) {
	sort.SliceStable(items, func(i, j int) bool { return items[i].Seq < items[j].Seq })
}
