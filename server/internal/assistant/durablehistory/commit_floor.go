package durablehistory

import "github.com/nwverse/persona/server/internal/proto"

// committedPersistPrefix bounds a source page to the contiguous prefix the runtime has durably exported.
//
// committed is the page's committed_to_seq watermark. A nil watermark means the runtime does not distinguish
// live projections from durable lines: the whole page is trusted exactly as before. When the watermark is present,
// items above it are a live projection whose exported replacement may carry different ids and renumber the tail,
// so they are excluded from Postgres coverage, tail_seq, the navigation projection and search advancement. The
// caller still returns the full page to the reader for immediate display.
//
// It returns the items that may be persisted (a prefix of whole sequence groups), their highest sequence through,
// and whether the page's proven end is itself committed (so a tail write may advance tail_seq).
func committedPersistPrefix(items []proto.Item, committed *int, pageEnd int) (kept []proto.Item, through int, fullyCommitted bool) {
	if committed == nil {
		return items, pageEnd, true
	}
	keep := make([]proto.Item, 0, len(items))
	top := 0
	for _, it := range items {
		if it.Seq <= *committed {
			keep = append(keep, it)
			if it.Seq > top {
				top = it.Seq
			}
		}
	}
	fully := *committed >= pageEnd
	if fully && pageEnd > top {
		top = pageEnd
	}
	return keep, top, fully
}

// maxCommittedWatermark returns the highest non-nil watermark observed across ordered source pages. The watermark
// is monotonic within one catch-up, so the latest proof is the strongest safe bound; merging the item sets and
// filtering once by it yields the committed contiguous extension.
func maxCommittedWatermark(pages ...Page) *int {
	var best *int
	for _, p := range pages {
		if p.CommittedToSeq == nil {
			continue
		}
		if best == nil || *p.CommittedToSeq > *best {
			v := *p.CommittedToSeq
			best = &v
		}
	}
	return best
}
