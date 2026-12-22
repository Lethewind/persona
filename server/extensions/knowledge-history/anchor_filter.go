package kbhistory

import (
	"cmp"
	"slices"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

// AnchorSpan is how many messages an anchor import keeps on each side of an anchor.
const AnchorSpan = 50

// anchorFilter picks what an anchor import keeps from a conversation read backwards (newest to oldest), for sources
// that cannot search for the anchors: each anchor (a message Anchor says is one: the owner's own, one that mentions
// the owner) with the Span messages newer than it and the Span older. Windows that overlap or touch merge by
// themselves; what falls between them is counted, never kept, and marked by one omission line (history.OmissionLine) in
// each gap, including the gap before the newest window. Nothing is marked after the oldest window until Flush, and
// a conversation without any anchor gets no line at all (no chat is made out of nothing).
//
// MentionAnchor, when set, is a second anchor class (messages that mention the owner) with MentionSpan context on
// each side, independent of the owner's Anchor/Span class. The two classes' windows share the scan and merge; a
// message kept inside a window is reported to NearMine or NearMention with the class of the window that kept it,
// so the writer can hand the selection the matching NearMine/NearMention fact. When MentionAnchor is nil, mentions
// are handled by Keep alone (the mentioned message with no window), as before.
//
// Keep, when set, picks messages kept on their own, without a window (one that only mentions the owner when no
// mention context is configured): one that falls in a gap splits it, each part with its own omission line. Kept,
// when set, is told of each (it is in no window: not near any anchor).
//
// It holds at most the largest configured span messages, and its state (State) is plain data to keep between pages,
// so an import resumes mid-window after a restart.
type anchorFilter struct {
	Anchor        func(history.SourceMessage) bool
	MentionAnchor func(history.SourceMessage) bool
	Keep          func(history.SourceMessage) bool
	Kept          func(history.SourceMessage)
	// NearMine/NearMention, when set, are called for every message the filter keeps inside an anchor window of the
	// corresponding class (the anchor itself and its context messages). A message inside both classes' windows is
	// reported to both.
	NearMine    func(history.SourceMessage)
	NearMention func(history.SourceMessage)
	Span        int // 0: AnchorSpan; negative: none (an anchor is kept alone)
	MentionSpan int // the mention class's span; 0 with MentionAnchor set behaves as AnchorSpan (callers pass a positive span)
	st          history.AnchorFilterState
}

// newAnchorFilter is a filter that picks anchors with anchor, resuming from st (nil: a new import).
func newAnchorFilter(anchor func(history.SourceMessage) bool, span int, st *history.AnchorFilterState) *anchorFilter {
	f := &anchorFilter{Anchor: anchor, Span: span}
	if st != nil {
		f.st = *st
		f.st.Ring = slices.Clone(st.Ring)
	}
	return f
}

// span is the owner-anchor class's context width on each side (negative Span: the anchor alone).
func (f *anchorFilter) span() int {
	if f.Span < 0 {
		return 0
	}
	return cmp.Or(f.Span, AnchorSpan)
}

// mentionSpanWidth is the mention-anchor class's context width on each side.
func (f *anchorFilter) mentionSpanWidth() int {
	if f.MentionSpan < 0 {
		return 0
	}
	return cmp.Or(f.MentionSpan, AnchorSpan)
}

// ringCap is how many buffered newer messages the ring may hold: the largest active window width, so a later anchor
// of either class finds its full newer side.
func (f *anchorFilter) ringCap() int {
	cap := 0
	if f.Anchor != nil {
		cap = f.span()
	}
	if f.MentionAnchor != nil {
		cap = max(cap, f.mentionSpanWidth())
	}
	return cap
}

// near reports a window-kept message to the class's near callback, when one is set.
func (f *anchorFilter) near(m history.SourceMessage, mine bool) {
	if mine {
		if f.NearMine != nil {
			f.NearMine(m)
		}
		return
	}
	if f.NearMention != nil {
		f.NearMention(m)
	}
}

// State is the filter's state to keep between pages (with the buffered messages' identity hints left out).
func (f *anchorFilter) State() history.AnchorFilterState { return f.st.Clean() }

// Push takes the next page read backwards: pages come newest first, but each page's messages oldest first (as
// sources return a page). It returns what to write: the kept messages and the omission lines of the gaps that
// closed, oldest first (WriteHistory takes them in any order, but within a minute this order is the one written).
func (f *anchorFilter) Push(page []history.SourceMessage) []history.SourceMessage {
	var out []history.SourceMessage // newest first while it is built
	mineWidth, mentionWidth := f.span(), f.mentionSpanWidth()
	for i := len(page) - 1; i >= 0; i-- {
		m := page[i]
		f.st.Read++
		isMineAnchor := f.Anchor != nil && f.Anchor(m)
		isMentionAnchor := f.MentionAnchor != nil && f.MentionAnchor(m)
		if isMineAnchor || isMentionAnchor {
			// The current anchor message is itself the next older-side message of any still-active prior window:
			// consume one counter step for it first. If it opens that same class, the self-tag below fires the near
			// callback (so do not tag it here); otherwise it belongs to the prior class's window and gets that
			// class's near tag. Without this tick an interleaved anchor would skip a count and the counter would
			// spill one message past the span at the far edge.
			if f.st.Older > 0 {
				if !isMineAnchor {
					f.near(m, true)
				}
				f.st.Older--
			}
			if f.st.OlderMention > 0 {
				if !isMentionAnchor {
					f.near(m, false)
				}
				f.st.OlderMention--
			}
			// The ring holds the messages newer than this anchor, newest first, capped at the largest configured
			// span. Only the closest context width of the class(es) hitting this anchor belongs to its window; any
			// earlier buffered message is outside them and goes through drop (omitted, or kept on its own by Keep)
			// before closing the gap so all omitted messages preceding this window fold into one omission line.
			hadGap := f.st.Omitted > 0
			droppedBefore := f.st.Dropped
			ringWidth := 0
			if isMineAnchor {
				ringWidth = max(ringWidth, mineWidth)
			}
			if isMentionAnchor {
				ringWidth = max(ringWidth, mentionWidth)
			}
			ring := f.st.Ring
			if keep := min(len(ring), ringWidth); len(ring)-keep > 0 {
				for _, x := range ring[:len(ring)-keep] {
					out = f.drop(out, x)
				}
				ring = ring[len(ring)-keep:]
			}
			// A new window unless this one touches the last: nothing was left out since it (still within an older
			// span, or every message since stayed kept).
			if f.st.Windows == 0 || hadGap || f.st.Dropped > droppedBefore {
				f.st.Windows++
			}
			out = f.closeGap(out, true)
			// ring is the closest kept entries, newest-first; distance d from the anchor is 1 for the tail.
			for idx, x := range ring {
				dist := len(ring) - idx
				if isMineAnchor && dist <= mineWidth {
					f.near(x, true)
				}
				if isMentionAnchor && dist <= mentionWidth {
					f.near(x, false)
				}
				out = append(out, x)
			}
			if isMineAnchor {
				f.near(m, true)
				// Extend the mine older-side count without touching the mention counter: overlapping windows of the
				// two classes must never truncate each other.
				f.st.Older = max(f.st.Older, mineWidth)
			}
			if isMentionAnchor {
				f.near(m, false)
				f.st.OlderMention = max(f.st.OlderMention, mentionWidth)
			}
			out = append(out, m)
			f.st.Ring = nil
			continue
		}
		if f.st.Older > 0 || f.st.OlderMention > 0 {
			// Each class consumes its own remaining older-side count; a message in both ranges is reported to both
			// near callbacks and emitted once.
			if f.st.Older > 0 {
				f.near(m, true)
				f.st.Older--
			}
			if f.st.OlderMention > 0 {
				f.near(m, false)
				f.st.OlderMention--
			}
			out = append(out, m)
			continue
		}
		f.st.Ring = append(f.st.Ring, m)
		if len(f.st.Ring) > f.ringCap() {
			out = f.drop(out, f.st.Ring[0])
			f.st.Ring = slices.Delete(f.st.Ring, 0, 1)
		}
	}
	slices.Reverse(out)
	return out
}

// drop lets go of a message no window took: left out, or kept on its own (Keep), which ends the gap before it.
func (f *anchorFilter) drop(out []history.SourceMessage, m history.SourceMessage) []history.SourceMessage {
	if f.Keep == nil || !f.Keep(m) {
		f.omit(m)
		return out
	}
	f.st.Kept++
	if f.Kept != nil {
		f.Kept(m)
	}
	return append(f.closeGap(out, true), m)
}

// Flush ends the conversation (its start, or the text retention, was reached): what is still buffered is left out,
// and the gap after the oldest window gets its omission line.
func (f *anchorFilter) Flush() []history.SourceMessage {
	var out []history.SourceMessage // newest first while it is built
	for _, m := range f.st.Ring {
		out = f.drop(out, m)
	}
	f.st.Ring = nil
	f.st.Older = 0
	f.st.OlderMention = 0
	out = f.closeGap(out, f.st.Windows > 0 || f.st.Kept > 0)
	slices.Reverse(out)
	return out
}

func (f *anchorFilter) omit(m history.SourceMessage) {
	f.st.Omitted++
	f.st.Dropped++
	f.st.OmittedAt = m.At // read newest to oldest: the last one left out is the oldest
}

// closeGap ends the current gap, appending its omission line when mark says a window borders it (Flush of a
// conversation without anchors writes nothing).
func (f *anchorFilter) closeGap(out []history.SourceMessage, mark bool) []history.SourceMessage {
	if f.st.Omitted > 0 && mark {
		// The oldest message left out stamps the line: it sorts after the older window (same batch, written in order)
		// and before the newer one, which shares its minute only when the whole gap does.
		out = append(out, history.OmissionLine(f.st.OmittedAt, f.st.Omitted))
	}
	f.st.Omitted, f.st.OmittedAt = 0, time.Time{}
	return out
}
