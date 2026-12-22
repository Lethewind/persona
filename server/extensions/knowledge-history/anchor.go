package kbhistory

import (
	"context"
	"errors"
	"io/fs"
	"math"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/sdk/go/textfmt"
)

// A personal read (only what the mentions and mine rules keep) from a source that can search (history_anchors), whose
// positions are consecutive numbers:
//
//  1. The owner's messages (sent and mentioned) are gathered for the whole account, one calendar year at a time from
//     this year back as far as a personal read goes (the source's back_days, else the personal rules' days), into
//     history/anchors-<source>.json, then grouped by chat. A chat the plan does not list (often one the account left)
//     is added to it, by its anchors; the selection judges it as a group.
//  2. In each chat, the window around every anchor is read: the mine rule's context on each side of the owner's own
//     messages, the message alone for one that only mentions the owner. Around the anchor first, then before or after
//     what was read until the window is covered. Windows that overlap or touch merge, and what was read already is
//     never asked for again. A message read that is the owner's or mentions the owner becomes an anchor too (a
//     search can miss one). Once every window is read, each gap between two windows gets one omission line with the
//     number of positions it leaves out, and so does the gap below the oldest window; above the newest none is
//     written, since the newer messages may be the live archive's.
//  3. A year the search found nothing in is taken as not covered by it (an index may not reach that far back): there,
//     anchor chats are read backwards through the anchor filter instead, that year only, and only the years since the
//     conversation began (one page around position 0 says when, unless the windows reached it).
//
// A chat that cannot be read any more (unreadable, not found) can keep only hits a fresh scoped search still returns. A chat whose positions are not numbers is read backwards through the filter, as from a source that
// cannot search.

// maxAnchorCursorBytes is the hub's own guard before sending an opaque search cursor. A connector or its source may
// reject a much smaller cursor than the transport allows, so an oversized next cursor is never persisted and paged
// further: its window is split and the children start from their first page.
const (
	maxAnchorCursorBytes  = 512 * 1024
	softAnchorCursorBytes = maxAnchorCursorBytes / 2
	anchorDenseSplitSpan  = 10 * 24 * time.Hour
)

// An anchor window wider than a day can be split again. A day or less is the floor: a rejection there makes the
// period partial and the year falls back to reading the chats backwards, as a refused year did before periods.
const minAnchorSplitWindow = 24 * time.Hour

// A legacy window wider than this is split by calendar month first; smaller ones are bisected.
const anchorMonthlySplitSpan = 45 * 24 * time.Hour

// historyAnchorPeriod is one searched part of a year. The periods of a year cover [Since, Until] without overlap and
// are newest first. Their cursors belong to that exact window and must never be reused for another window.
type historyAnchorPeriod struct {
	Since      time.Time `json:"since"`
	Until      time.Time `json:"until"`
	Cursor     string    `json:"cursor,omitempty"`
	Done       bool      `json:"done,omitempty"`
	Hits       int       `json:"hits"`
	Partial    bool      `json:"partial,omitempty"`
	CursorPeak int       `json:"cursor_peak,omitempty"`
	Pages      int       `json:"pages,omitempty"`
	MinSeenAt  time.Time `json:"min_seen_at,omitempty,omitzero"`
	MaxSeenAt  time.Time `json:"max_seen_at,omitempty,omitzero"`
	Descending bool      `json:"descending,omitempty"` // certified continuously from the first page
}

type historyAnchorYear struct {
	Year   int       `json:"year"`
	Since  time.Time `json:"since"`
	Until  time.Time `json:"until"`
	Cursor string    `json:"cursor,omitempty"`
	Done   bool      `json:"done,omitempty"`
	Hits   int       `json:"hits"`
	// Partial: the search of this year ended before its last page (a page refused, or More with no cursor to go
	// on), so its hits are not all of the owner's messages that year: the year is not covered either.
	Partial bool `json:"partial,omitempty"`
	// A rejected window can be replaced even with a tiny cursor. Remember
	// actual splits separately so preventive splits do not cascade forever.
	Split bool `json:"split,omitempty"`
	// Periods splits the year's search windows. Year, Since, Until, Done, Hits and Partial stay the year-level
	// aggregate and the fallback unit; PositionState.Fallback is unchanged. An old file has no periods.
	Periods []historyAnchorPeriod `json:"periods,omitempty"`
}

// historyAnchorKey identifies a hit within one source. A position is the message's identity in its chat; a search
// can return the same message once as mine and once as a mention, which merges into one record with both flags.
type historyAnchorKey struct {
	chat     string
	position string
}

// historyLocalAnchorSeed tracks the progress of the fast local-only anchor seed (history.anchors with fill="local").
// It is independent of the remote calendar-year/period anchor search and never marks cache.Done.
type historyLocalAnchorSeed struct {
	Cursor string `json:"cursor,omitempty"`
	Done   bool   `json:"done,omitempty"`
}

// historyAnchorsCache is anchors-<source>.json. The file starts with one full snapshot line (Format 1), followed by
// one delta line per save; the runtime fields below are never persisted.
type historyAnchorsCache struct {
	Format    int                     `json:"format,omitempty"`
	Source    string                  `json:"source"`
	Years     []historyAnchorYear     `json:"years"`
	Anchors   []history.HistoryAnchor `json:"anchors,omitempty"`
	Done      bool                    `json:"done,omitempty"`
	LocalSeed *historyLocalAnchorSeed `json:"local_seed,omitempty"`
	// Since is how far back the years go; a selection that goes further back adds the years before it.
	Since     time.Time `json:"since,omitzero"`
	UpdatedAt time.Time `json:"updated_at"`

	anchorIndex map[historyAnchorKey]int
	// savedYears is the year state already present in the file. Comparing the small year/period slice at each save
	// avoids writing the whole anchor store again.
	savedYears map[int]historyAnchorYear
	// pendingAnchors are the merges received since the last successful save, coalesced by chat and position.
	pendingAnchors     []history.HistoryAnchor
	pendingAnchorIndex map[historyAnchorKey]int
	deltaBytes         int64
	// compactAfter overrides historyAnchorCompactAfter in tests.
	compactAfter int64
	needsCompact bool
	// Write accounting for the scaling test and operational diagnostics.
	writeBytes     int64
	appendBytes    int64
	fullBytes      int64
	maxAppendBytes int64
	fullWrites     int

	// Bounded in-memory LRU cache state (anchor_lru.go). When backingPath is set and the store
	// exceeds maxEntries or maxBytes, Anchors/anchorIndex are released and hot chats stay in lru
	// while evicted chats reload by their indexed byte spans on demand from backingPath.
	backingPath      string
	maxEntries       int
	maxBytes         int64
	lru              *anchorChatLRU
	activeOversized  *anchorChatBucket
	diskSpans        map[string][]anchorDiskSpan
	diskIndexValid   bool
	diskIndexSize    int64
	diskIndexModTime time.Time
	chatSources      map[string]string
	chatOrder        []string
	evicted          bool
	reloadCount      int64
	fullScanReloads  int64
	lastReadErr      error
}

// since is how far back the gathered years go.
func (c *historyAnchorsCache) since() time.Time {
	if !c.Since.IsZero() || len(c.Years) == 0 {
		return c.Since
	}
	return c.Years[len(c.Years)-1].Since
}

// covers says whether the cache finished gathering anchors back to cut.
func (c *historyAnchorsCache) covers(cut time.Time) bool {
	return c.Done && len(c.Years) > 0 && !cut.Before(c.since())
}

// reach makes the years go back to cut: the years missing are added, and one that was cut short is gathered again
// from the start (its anchors found twice count once).
func (c *historyAnchorsCache) reach(now, cut time.Time, zone *time.Location) {
	if len(c.Years) > 0 && !cut.Before(c.since()) {
		return
	}
	for _, y := range historyYears(now, cut, zone) {
		i := slices.IndexFunc(c.Years, func(x historyAnchorYear) bool { return x.Year == y.Year })
		switch {
		case i < 0:
			c.Years = append(c.Years, y)
			c.Done = false
		case y.Since.Before(c.Years[i].Since):
			c.Years[i].Since, c.Years[i].Cursor, c.Years[i].Done = y.Since, "", false
			c.Years[i].Hits, c.Years[i].Partial = 0, false
			// The old cursors belong to the narrower window. The year is searched again from its new start in
			// fresh monthly periods; anchors already in cache are merged by key rather than appended twice.
			c.Years[i].Periods = historyAnchorMonths(y.Since, c.Years[i].Until, zone)
			c.Done = false
		}
	}
	sort.SliceStable(c.Years, func(i, j int) bool { return c.Years[i].Year > c.Years[j].Year })
	c.Since = cut.UTC()
}

func historyAnchorsPath(data, source string) string {
	return filepath.Join(Dir(data), "anchors-"+textfmt.SafeID(source)+".json")
}

func loadHistoryAnchors(data, source string) (*historyAnchorsCache, error) {
	c, err := readHistoryAnchors(historyAnchorsPath(data, source), source)
	if err != nil {
		return nil, err
	}
	c.savedYears = cloneHistoryAnchorYears(c.Years)
	c.pendingAnchors = nil
	c.pendingAnchorIndex = make(map[historyAnchorKey]int)
	return c, nil
}

func sanitizeHistoryAnchor(a *history.HistoryAnchor) {
	if a.Message == nil || len(a.Message.SenderHandles) == 0 {
		return
	}
	m := *a.Message // identity hints are kept in memory only
	m.SenderHandles = nil
	a.Message = &m
}

func mergeHistoryAnchor(dst *history.HistoryAnchor, src history.HistoryAnchor) bool {
	before := *dst
	dst.Mine = dst.Mine || src.Mine
	dst.Mention = dst.Mention || src.Mention
	if dst.At.IsZero() && !src.At.IsZero() {
		dst.At = src.At
	}
	if dst.Source == "" {
		dst.Source = src.Source
	}
	if dst.Message == nil && src.Message != nil {
		sanitizeHistoryAnchor(&src)
		dst.Message = src.Message
	}
	return *dst != before
}

// dedupeAnchors merges repeated keys in place, keeping the first record's order.
func (c *historyAnchorsCache) dedupeAnchors() {
	c.anchorIndex = make(map[historyAnchorKey]int, len(c.Anchors))
	out := make([]history.HistoryAnchor, 0, len(c.Anchors))
	for _, a := range c.Anchors {
		if a.Chat == "" || a.Position == "" {
			out = append(out, a) // not usable as a search anchor; leave untouched rather than deleting user data
			continue
		}
		c.recordChat(a.Chat, a.Source)
		k := historyAnchorKey{chat: a.Chat, position: a.Position}
		if i, ok := c.anchorIndex[k]; ok {
			mergeHistoryAnchor(&out[i], a)
			continue
		}
		c.anchorIndex[k] = len(out)
		out = append(out, a)
	}
	c.Anchors = out
	if c.lru != nil {
		c.lru = newAnchorChatLRU()
		for _, a := range c.Anchors {
			if a.Chat != "" && a.Position != "" {
				c.lru.merge(a)
			}
		}
	}
}

// Only new keys raise hit counts. Queue the merged value once per changed
// key so overlapping pages with identical results add no anchor payload.
func (c *historyAnchorsCache) addAnchor(a history.HistoryAnchor) (added, upgraded bool) {
	if a.Chat == "" || a.Position == "" {
		return false, false
	}
	if c.evicted {
		_, knownChat := c.chatSources[a.Chat]
		c.recordChat(a.Chat, a.Source)
		if c.lru == nil {
			c.lru = newAnchorChatLRU()
		}
		if b := c.lru.get(a.Chat); b != nil {
			var merged history.HistoryAnchor
			merged, added, upgraded = c.lru.merge(a)
			if added || upgraded {
				c.queuePendingAnchor(merged)
			}
			return added, upgraded
		}
		if c.activeOversized != nil && c.activeOversized.chat == a.Chat {
			merged, add, up, _ := c.activeOversized.mergeAnchor(a)
			if add || up {
				c.queuePendingAnchor(merged)
			}
			return add, up
		}
		if !knownChat {
			var merged history.HistoryAnchor
			merged, added, upgraded = c.lru.merge(a)
			if added || upgraded {
				c.queuePendingAnchor(merged)
			}
			return added, upgraded
		}
		// Chat was evicted from the LRU: reload only this chat's indexed disk spans so duplicate
		// hits on overlapping/repeated scans never inflate Hits or emit redundant delta writes.
		if _, err := c.anchorsForChat(a.Chat); err != nil {
			c.lastReadErr = err
			k := historyAnchorKey{chat: a.Chat, position: a.Position}
			if c.pendingAnchorIndex == nil {
				c.pendingAnchorIndex = make(map[historyAnchorKey]int)
			}
			if i, ok := c.pendingAnchorIndex[k]; ok {
				mergeHistoryAnchor(&c.pendingAnchors[i], a)
				return false, false
			}
			sanitizeHistoryAnchor(&a)
			c.pendingAnchorIndex[k] = len(c.pendingAnchors)
			c.pendingAnchors = append(c.pendingAnchors, a)
			return false, false
		}
		if b := c.lru.get(a.Chat); b != nil {
			var merged history.HistoryAnchor
			merged, added, upgraded = c.lru.merge(a)
			if added || upgraded {
				c.queuePendingAnchor(merged)
			}
			return added, upgraded
		}
		if c.activeOversized != nil && c.activeOversized.chat == a.Chat {
			merged, add, up, _ := c.activeOversized.mergeAnchor(a)
			if add || up {
				c.queuePendingAnchor(merged)
			}
			return add, up
		}
		var merged history.HistoryAnchor
		merged, added, upgraded = c.lru.merge(a)
		if added || upgraded {
			c.queuePendingAnchor(merged)
		}
		return added, upgraded
	}
	added, upgraded = c.mergeAnchor(a)
	if added || upgraded {
		k := historyAnchorKey{chat: a.Chat, position: a.Position}
		c.queuePendingAnchor(c.Anchors[c.anchorIndex[k]])
	}
	return added, upgraded
}

// mergeAnchor also serves journal replay, which must not queue another write.
func (c *historyAnchorsCache) mergeAnchor(a history.HistoryAnchor) (added, upgraded bool) {
	if a.Chat == "" || a.Position == "" {
		return false, false
	}
	c.recordChat(a.Chat, a.Source)
	if c.anchorIndex == nil {
		c.dedupeAnchors()
	}
	k := historyAnchorKey{chat: a.Chat, position: a.Position}
	if i, ok := c.anchorIndex[k]; ok {
		upgraded = mergeHistoryAnchor(&c.Anchors[i], a)
		if c.lru != nil {
			c.lru.merge(a)
		}
		return false, upgraded
	}
	sanitizeHistoryAnchor(&a)
	c.anchorIndex[k] = len(c.Anchors)
	c.Anchors = append(c.Anchors, a)
	if c.lru != nil {
		c.lru.merge(a)
	}
	return true, false
}

func (c *historyAnchorsCache) queuePendingAnchor(a history.HistoryAnchor) {
	k := historyAnchorKey{chat: a.Chat, position: a.Position}
	if c.pendingAnchorIndex == nil {
		c.pendingAnchorIndex = make(map[historyAnchorKey]int)
	}
	if i, ok := c.pendingAnchorIndex[k]; ok {
		c.pendingAnchors[i] = a
		return
	}
	c.pendingAnchorIndex[k] = len(c.pendingAnchors)
	c.pendingAnchors = append(c.pendingAnchors, a)
}

func historyAnchorAt(a history.HistoryAnchor) time.Time {
	if !a.At.IsZero() || a.Message == nil {
		return a.At
	}
	return a.Message.At
}

func (d *historyDriver) saveAnchors(ctx context.Context, c *historyAnchorsCache) error {
	if err := saveHistoryAnchors(d.data, d.source, c, d.now()); err != nil {
		return failed(ctx, "anchors_save_failed", err)
	}
	return nil
}

// uncovered are the years whose search found nothing or did not finish, newest first.
func (c *historyAnchorsCache) uncovered() []int {
	var out []int
	for _, y := range c.Years {
		if y.Done && (y.Hits == 0 || y.Partial) {
			out = append(out, y.Year)
		}
	}
	return out
}

// historyYears are the calendar years from now back to the text retention (in zone), newest first.
func historyYears(now, cut time.Time, zone *time.Location) []historyAnchorYear {
	now = now.In(zone)
	var out []historyAnchorYear
	for y := now.Year(); y >= cut.In(zone).Year(); y-- {
		since := time.Date(y, 1, 1, 0, 0, 0, 0, zone)
		until := time.Date(y+1, 1, 1, 0, 0, 0, 0, zone).Add(-time.Second)
		if since.Before(cut) {
			since = cut
		}
		if until.After(now) {
			until = now
		}
		out = append(out, historyAnchorYear{Year: y, Since: since.UTC(), Until: until.UTC(),
			Periods: historyAnchorMonths(since.UTC(), until.UTC(), zone)})
	}
	return out
}

// historyAnchorMonths covers [since, until] with natural calendar months in zone, newest first. The first and last
// month are clipped to the exact bounds, so a retention cutoff in the middle of a month does not search before it.
func historyAnchorMonths(since, until time.Time, zone *time.Location) []historyAnchorPeriod {
	if zone == nil {
		zone = time.UTC
	}
	if since.IsZero() || until.IsZero() || until.Before(since) {
		return nil
	}
	var out []historyAnchorPeriod
	end := until
	for !end.Before(since) {
		z := end.In(zone)
		start := time.Date(z.Year(), z.Month(), 1, 0, 0, 0, 0, zone)
		if start.Before(since) {
			start = since
		}
		out = append(out, historyAnchorPeriod{Since: start.UTC(), Until: end.UTC()})
		if !start.After(since) {
			break
		}
		end = start.Add(-time.Second)
	}
	return out
}

// Keep contiguous whole-second coverage for hit recounts and restarts.
// Only a verified descending scan can retire the newer prefix. Revisit
// the watermark second and one extra second for ties at the boundary.
func remainingAnchorWindows(p historyAnchorPeriod, zone *time.Location) []historyAnchorPeriod {
	if p.Descending && !p.MinSeenAt.IsZero() && p.MinSeenAt.After(p.Since) && p.MinSeenAt.Before(p.Until) {
		end := p.MinSeenAt.Truncate(time.Second).Add(time.Second)
		if end.Before(p.Until) {
			done := historyAnchorPeriod{Since: end.Add(time.Second), Until: p.Until, Done: true}
			tail := historyAnchorPeriod{Since: p.Since, Until: end}
			if canSplitHistoryAnchorWindow(tail) {
				return append([]historyAnchorPeriod{done}, splitHistoryAnchorWindow(tail, zone)...)
			}
			return []historyAnchorPeriod{done, tail}
		}
	}
	return splitHistoryAnchorWindow(p, zone)
}

// splitHistoryAnchorWindow turns one too-large window into smaller ones, newest first. A wide legacy window becomes
// natural months; a narrower one is bisected with a one-second boundary so both children cover the old range.
func splitHistoryAnchorWindow(p historyAnchorPeriod, zone *time.Location) []historyAnchorPeriod {
	if p.Until.Sub(p.Since) > anchorMonthlySplitSpan {
		if out := historyAnchorMonths(p.Since, p.Until, zone); len(out) > 1 {
			return out
		}
	}
	// Truncate to a whole second: an odd-second span otherwise puts mid at .500 and mid+1s at .500, leaving the
	// whole-second message between the old Until and the new Since unsearched. The stored windows use inclusive
	// whole-second bounds, so [since, mid] and [mid+1s, until] are contiguous.
	mid := p.Since.Add(p.Until.Sub(p.Since) / 2).Truncate(time.Second)
	if !mid.After(p.Since) || !mid.Before(p.Until) {
		return nil
	}
	return []historyAnchorPeriod{
		{Since: mid.Add(time.Second).UTC(), Until: p.Until},
		{Since: p.Since, Until: mid},
	}
}

func canSplitHistoryAnchorWindow(p historyAnchorPeriod) bool {
	return p.Until.Sub(p.Since) > minAnchorSplitWindow
}

// dense reports pressure observed in this year, including cursors from
// checkpoints written before peak sizes were tracked.
func (y *historyAnchorYear) dense(zone *time.Location) bool {
	if y.Split {
		return true
	}
	if zone == nil {
		zone = time.UTC
	}
	for i := range y.Periods {
		p := &y.Periods[i]
		if max(p.CursorPeak, len(p.Cursor)) >= softAnchorCursorBytes {
			return true
		}
		// Old checkpoints have no split flag or page counts. A completed
		// search with a boundary inside a month proves a legacy split.
		if p.Pages == 0 && p.Done && !p.Partial && i+1 < len(y.Periods) &&
			p.Since.In(zone).Month() == y.Periods[i+1].Until.In(zone).Month() {
			return true
		}
	}
	return false
}

// splitDenseAnchorMonths replaces only unopened windows, newest first. Divide
// the inclusive seconds evenly to avoid a tiny last request in 31-day months.
// Keep the exact outer bounds, including any fractional retention cutoff.
func splitDenseAnchorMonths(y *historyAnchorYear, span time.Duration) bool {
	var out []historyAnchorPeriod
	for i, p := range y.Periods {
		if p.Done || p.Cursor != "" || p.Pages != 0 || p.Until.Sub(p.Since) <= span {
			if out != nil {
				out = append(out, p)
			}
			continue
		}
		if out == nil {
			out = slices.Clone(y.Periods[:i])
		}
		seconds := p.Until.Unix() - p.Since.Unix() + 1
		width := int64(span / time.Second)
		parts := (seconds + width - 1) / width
		end := p.Until
		for n := parts - 1; n > 0; n-- {
			start := time.Unix(p.Since.Unix()+n*seconds/parts, 0).UTC()
			out = append(out, historyAnchorPeriod{Since: start, Until: end})
			end = start.Add(-time.Second)
		}
		out = append(out, historyAnchorPeriod{Since: p.Since, Until: end})
	}
	if out == nil {
		return false
	}
	y.Periods = out
	return true
}

// aggregateHistoryAnchorYear recomputes the year's old fields from its periods. The year-level cursor is never used
// while periods exist: it belongs to a whole-year query and would be invalid for every child window.
func aggregateHistoryAnchorYear(y *historyAnchorYear) {
	if len(y.Periods) == 0 {
		return
	}
	y.Cursor = ""
	y.Hits, y.Partial, y.Done = 0, false, true
	for i := range y.Periods {
		p := &y.Periods[i]
		y.Hits += max(p.Hits, 0)
		y.Partial = y.Partial || p.Partial
		if !p.Done {
			y.Done = false
		}
	}
}

// periodIndexAt is the period containing at, or -1 when the time is outside every period.
func (y *historyAnchorYear) periodIndexAt(at time.Time) int {
	if at.IsZero() {
		return -1
	}
	for i := range y.Periods {
		if !at.Before(y.Periods[i].Since) && !at.After(y.Periods[i].Until) {
			return i
		}
	}
	return -1
}

// recountYearHits rebuilds each period's Hits from the unique anchors already cached. It runs when periods are
// created or split, so hits found before a split are counted once in the child that contains their message time.
// Anchors without a usable time, and times outside the year, are charged to the newest year's first period only;
// otherwise the same undatable anchor would make every older year look non-empty.
// On a disk read failure while evicted, existing period and year hit counts are preserved untouched.
func (c *historyAnchorsCache) recountYearHits(y *historyAnchorYear, catchAll bool) error {
	counts := make([]int, len(y.Periods))
	countOne := func(at time.Time) {
		if len(counts) == 0 {
			return
		}
		j := y.periodIndexAt(at)
		if j < 0 {
			insideYear := !at.IsZero() && !at.Before(y.Since) && !at.After(y.Until)
			if !insideYear && !catchAll {
				return
			}
			j = 0
		}
		counts[j]++
	}
	if !c.evicted {
		for _, a := range c.Anchors {
			countOne(historyAnchorAt(a))
		}
		for i := range y.Periods {
			y.Periods[i].Hits = counts[i]
		}
		aggregateHistoryAnchorYear(y)
		return nil
	}
	seen := make(map[historyAnchorKey]time.Time)
	observe := func(a history.HistoryAnchor) {
		at := historyAnchorAt(a)
		if a.Chat == "" || a.Position == "" {
			countOne(at)
			return
		}
		k := historyAnchorKey{chat: a.Chat, position: a.Position}
		if prev, ok := seen[k]; ok {
			if prev.IsZero() && !at.IsZero() {
				seen[k] = at
			}
			return
		}
		seen[k] = at
	}
	if c.backingPath != "" {
		_, _, _, err := streamAnchorFile(
			c.backingPath,
			func(historyAnchorMeta) {},
			func(historyAnchorDelta) {},
			func(a history.HistoryAnchor, _ anchorDiskSpan) {
				observe(a)
			},
		)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			c.lastReadErr = err
			return err
		}
	} else if c.lru != nil {
		for _, b := range c.lru.byChat {
			for _, a := range b.anchors {
				observe(a)
			}
		}
	}
	for _, a := range c.pendingAnchors {
		observe(a)
	}
	for _, at := range seen {
		countOne(at)
	}
	for i := range y.Periods {
		y.Periods[i].Hits = counts[i]
	}
	aggregateHistoryAnchorYear(y)
	return nil
}

// noteNewHit charges a newly appended anchor to the period covering its time. A source that returns a hit just
// outside the asked window still counts in the period that returned it.
func (y *historyAnchorYear) noteNewHit(a history.HistoryAnchor, current int) {
	if j := y.periodIndexAt(historyAnchorAt(a)); j >= 0 {
		y.Periods[j].Hits++
		return
	}
	if current >= 0 && current < len(y.Periods) {
		y.Periods[current].Hits++
	}
}

// prepareHistoryAnchorPeriods upgrades one year's persisted state in place. Completed years without periods are
// left alone. An unfinished whole-year cursor is inherited by one window with its old progress, so a compatible
// old file resumes exactly where it stopped; an old writer's cursor is also recognized when periods exist, because
// that cursor was made for the whole-year query, not for the stored periods.
func (c *historyAnchorsCache) prepareHistoryAnchorPeriods(y *historyAnchorYear, zone *time.Location) error {
	if y.Done {
		if y.Cursor != "" && len(y.Periods) > 0 {
			// An older writer ignored periods and finished the whole year. Its year-level hits and partial flag
			// are authoritative; do not let stale per-period progress mark that completed year unfinished.
			hits, partial := y.Hits, y.Partial
			for i := range y.Periods {
				y.Periods[i].Done, y.Periods[i].Hits, y.Periods[i].Partial = true, 0, false
			}
			y.Periods[0].Hits, y.Periods[0].Partial = hits, partial
			aggregateHistoryAnchorYear(y)
		}
		y.Cursor = ""
		return nil
	}
	inherited := false
	if !y.Done && y.Cursor != "" {
		// Carry the old hit count and partial flag with the cursor; they describe the same whole-year search.
		y.Periods = []historyAnchorPeriod{{Since: y.Since, Until: y.Until, Cursor: y.Cursor, Hits: y.Hits, Partial: y.Partial}}
		inherited = true
	} else if len(y.Periods) == 0 && !y.Done {
		y.Periods = historyAnchorMonths(y.Since, y.Until, zone)
	}
	if len(y.Periods) == 0 {
		return nil
	}
	y.Cursor = ""
	if !inherited {
		if y.dense(zone) {
			splitDenseAnchorMonths(y, anchorDenseSplitSpan)
		} else if slices.ContainsFunc(c.Years, func(prev historyAnchorYear) bool {
			return prev.Year == y.Year+1 && prev.dense(zone)
		}) {
			splitDenseAnchorMonths(y, 15*24*time.Hour)
		}
		// New, reset and already-periodized years derive their hit counts from the deduplicated anchor store;
		// a repeated scan therefore cannot raise Hits without adding an anchor.
		catchAll := len(c.Years) > 0 && &c.Years[0] == y
		return c.recountYearHits(y, catchAll)
	}
	aggregateHistoryAnchorYear(y)
	return nil
}

// A search keeps one journal in memory across turns. Prepare each year only once:
// rebuilding period hit counts scans every cached anchor.
type historyAnchorSearch struct {
	cache        *historyAnchorsCache
	zone         *time.Location
	year, period int
	prepared     bool
	touched      []string
	touchedSet   map[string]bool
}

func (s *historyAnchorSearch) noteTouched(chat string) {
	if chat == "" {
		return
	}
	if s.touchedSet == nil {
		s.touchedSet = map[string]bool{}
	}
	if s.touchedSet[chat] {
		return
	}
	s.touchedSet[chat] = true
	s.touched = append(s.touched, chat)
}

func (s *historyAnchorSearch) takeTouched() []string {
	out := s.touched
	s.touched = nil
	s.touchedSet = nil
	return out
}

// recordPage merges an accepted search response after the request timer
// stops, before its log and status are written. Local seeds have no year.
func (s *historyAnchorSearch) recordPage(ans history.HistoryAnchors, y *historyAnchorYear, idx int, line *logLine) {
	line.CursorBytes = len(ans.Next)
	var p *historyAnchorPeriod
	if y != nil {
		p = &y.Periods[idx]
		// An old checkpoint with a cursor has no proof for earlier pages.
		first := p.Pages == 0 && p.Cursor == ""
		p.Descending = (first || p.Descending) && ans.MonotonicOrder == "desc"
		p.Pages++
		p.CursorPeak = max(p.CursorPeak, len(p.Cursor), line.CursorBytes)
	}
	for _, a := range ans.Anchors {
		if a.Chat == "" || a.Position == "" {
			if p != nil {
				p.Descending = false
			}
			continue
		}
		s.noteTouched(a.Chat)
		added, upgraded := s.cache.addAnchor(a)
		if added {
			line.New++
		} else if upgraded {
			line.Upgraded++
		}
		if p == nil {
			continue
		}
		at := historyAnchorAt(a)
		if at.IsZero() || at.Before(p.Since) || at.After(p.Until) || !p.MinSeenAt.IsZero() && at.After(p.MinSeenAt) {
			p.Descending = false
		}
		if !at.IsZero() {
			if p.MinSeenAt.IsZero() || at.Before(p.MinSeenAt) {
				p.MinSeenAt = at
			}
			if p.MaxSeenAt.IsZero() || at.After(p.MaxSeenAt) {
				p.MaxSeenAt = at
			}
		}
		if added {
			y.noteNewHit(a, idx)
		} else if j := y.periodIndexAt(at); j >= 0 && y.Periods[j].Hits == 0 {
			y.Periods[j].Hits = 1
		}
	}
}

// wantLocalAnchorSeed reports whether this run should advance the fast local-only anchor seed on localPacer.
func (d *historyDriver) wantLocalAnchorSeed(cache *historyAnchorsCache) bool {
	return cache != nil && !cache.Done &&
		d.info.HistoryLocalAnchors &&
		d.useLocalHistoryPace() &&
		!d.localAnchorSeedDisabled &&
		(cache.LocalSeed == nil || !cache.LocalSeed.Done)
}

// stepLocalAnchors advances at most one fast local-only anchor seed request on localPacer (fill="local", omitting
// Chat/Since/Until). It never marks cache.Done and never mutates remote year or period completion state. If a
// response without error or pace omits fill="local", call.go charges its observation to remotePacer and local
// seeding is disabled for the remainder of this run without marking LocalSeed.Done.
func (d *historyDriver) stepLocalAnchors(ctx context.Context, search *historyAnchorSearch) error {
	if search == nil || !d.wantLocalAnchorSeed(search.cache) {
		return nil
	}
	cache := search.cache
	cursor := ""
	if cache.LocalSeed != nil {
		cursor = cache.LocalSeed.Cursor
	}
	q := history.HistoryAnchorsQuery{
		Fill:   "local",
		Cursor: cursor,
	}
	var ans history.HistoryAnchors
	details := callDetails{anchors: &ans, record: func(line *logLine) {
		if ans.Fill == "local" {
			search.recordPage(ans, nil, 0, line)
		}
	}}
	c, callErr := d.callWithDetails(ctx, d.localPacer, "history_anchors", d.source, "", false, details, func(cctx context.Context) (int, string, string, error) {
		q.Limit = d.localPacer.pace.PageLimit
		a, err := d.src.Anchors(cctx, d.source, q)
		ans = a
		if err == nil && a.Pace == nil && a.Fill != "local" {
			d.localAnchorSeedDisabled = true
		}
		res := "ok"
		if a.Pace != nil {
			res = "paced"
		}
		return len(a.Anchors), res, paceText(a.Pace), err
	})
	if callErr != nil {
		return callErr
	}
	switch {
	case c.err != nil:
		o, code := c.Classify()
		if historyAnchorRequestRefused[code] || (code == "error" && cursor != "" && o == historyStopIt) {
			// Never split remote time windows or stop the whole import for a local cursor/request refusal;
			// clear any unusable local cursor, disable local seeding for this run, and let remote search continue.
			d.localAnchorSeedDisabled = true
			if cache.LocalSeed != nil && cache.LocalSeed.Cursor != "" {
				cache.LocalSeed.Cursor = ""
				if err := d.saveAnchors(ctx, cache); err != nil {
					return err
				}
			}
			return d.after(ctx, c)
		}
		switch o {
		case historyPauseIt:
			if c.stop != nil {
				return c.stop
			}
			return d.pause(ctx, d.pauseWait(code), pauseFor(code))
		case historyStopIt:
			return HaltWhy(true, c.stopWhy(code))
		default:
			d.localAnchorSeedDisabled = true
			return d.after(ctx, c)
		}
	case ans.Pace != nil && ans.Pace.Stop:
		return historySourceStop(ans.Pace)
	case ans.Pace != nil:
		return d.anchorPaced(ctx, c, &ans)
	case ans.Fill != "local":
		// Contract violation: call() already charged observe() to remotePacer and disabled local seeding for
		// this run. Do not mark LocalSeed.Done or advance LocalSeed.Cursor.
		d.localAnchorSeedDisabled = true
		return d.after(ctx, c)
	}
	if cache.LocalSeed == nil {
		cache.LocalSeed = &historyLocalAnchorSeed{}
	}
	switch {
	case !ans.More:
		cache.LocalSeed.Cursor = ""
		cache.LocalSeed.Done = true
	case ans.Next == "" || ans.Next == cursor || len(ans.Next) > maxAnchorCursorBytes:
		// Missing, stuck, or oversized local cursor: stop local seeding for this run without marking Done.
		cache.LocalSeed.Cursor = ""
		d.localAnchorSeedDisabled = true
	default:
		cache.LocalSeed.Cursor = ans.Next
	}
	if cache.lastReadErr != nil {
		err := cache.lastReadErr
		cache.lastReadErr = nil
		return failed(ctx, "anchors_unreadable", err)
	}
	if err := d.saveAnchors(ctx, cache); err != nil {
		return err
	}
	return d.after(ctx, c)
}

// stepAnchors advances at most one source request. A continuation, a pause and
// the first child of a split all stay at the current period index.
func (d *historyDriver) stepAnchors(ctx context.Context, search *historyAnchorSearch) error {
	cache := search.cache
	called := false
	for search.year < len(cache.Years) {
		y := &cache.Years[search.year]
		if !search.prepared {
			if err := cache.prepareHistoryAnchorPeriods(y, search.zone); err != nil {
				return failed(ctx, "anchors_unreadable", err)
			}
			if len(y.Periods) == 0 && !y.Done {
				y.Done, y.Partial = true, true
			}
			aggregateHistoryAnchorYear(y)
			if err := d.saveAnchors(ctx, cache); err != nil {
				return err
			}
			search.prepared = true
		}
		for search.period < len(y.Periods) && y.Periods[search.period].Done {
			search.period++
		}
		if search.period == len(y.Periods) {
			search.year++
			search.period, search.prepared = 0, false
			continue
		}
		if called {
			return nil
		}
		if err := d.gatherAnchorPage(ctx, search, y, search.period); err != nil {
			return err
		}
		called = true
	}
	cache.Done = true
	return d.saveAnchors(ctx, cache)
}

// historyAnchorRequestRefused lists request/window rejections that a smaller search window may fix. Authorization
// and membership codes are deliberately absent: they keep the existing refused handling and never multiply into
// one request per child window.
var historyAnchorRequestRefused = map[string]bool{
	"bad_request":             true,
	"cursor_expired":          true,
	"cursor_invalid":          true,
	"cursor_too_large":        true,
	"cursor_too_long":         true,
	"invalid_argument":        true,
	"invalid_cursor":          true,
	"invalid_input":           true,
	"invalid_parameter":       true,
	"invalid_request":         true,
	"invalid_window":          true,
	"query":                   true,
	"range_too_large":         true,
	"window_too_large":        true,
	"history_anchors_refused": true,
	"anchors_refused":         true,
	"search_refused":          true,
}

func (d *historyDriver) gatherAnchorPage(ctx context.Context, search *historyAnchorSearch, y *historyAnchorYear, idx int) error {
	cache, zone := search.cache, search.zone
	p := &y.Periods[idx]
	// Repair a legacy oversized cursor without sending it. Apply the same split
	// floor as for an oversized continuation returned by a new page.
	split := len(p.Cursor) > maxAnchorCursorBytes
	var c Call
	if !split {
		q := history.HistoryAnchorsQuery{Since: p.Since, Until: p.Until, Cursor: p.Cursor}
		var ans history.HistoryAnchors
		var callErr error
		details := callDetails{anchors: &ans, record: func(line *logLine) {
			search.recordPage(ans, y, idx, line)
		}}
		c, callErr = d.callWithDetails(ctx, d.remotePacer, "history_anchors", d.source, "", false, details, func(cctx context.Context) (int, string, string, error) {
			q.Limit = d.remotePacer.pace.PageLimit
			a, err := d.src.Anchors(cctx, d.source, q)
			ans = a
			res := "ok"
			if a.Pace != nil {
				res = "paced"
			}
			return len(a.Anchors), res, paceText(a.Pace), err
		})
		if callErr != nil {
			return callErr
		}
		switch {
		case c.err != nil:
			o, code := c.Classify()
			explicit := historyAnchorRequestRefused[code]
			// Older connectors lose the stable code of a rejected continuation request and it arrives as
			// "error". A bad opaque cursor is then indistinguishable from other permanent failures, so try a
			// split only after a cursor page: the child's first page keeps the existing stop behavior if the
			// window itself is refused. Timeouts, closed connections, auth, unreadable and transient codes are
			// never candidates (only the missing-code case reaches this fallback).
			suspect := code == "error" && p.Cursor != "" && o == historyStopIt
			switch {
			case (explicit || suspect) && canSplitHistoryAnchorWindow(*p):
				split = true
			case explicit || suspect:
				p.Cursor, p.Done, p.Partial = "", true, true
			default:
				switch o {
				case historyPauseIt:
					if c.stop != nil {
						return c.stop
					}
					return d.pause(ctx, d.pauseWait(code), pauseFor(code))
				case historyStopIt:
					return HaltWhy(true, c.stopWhy(code))
				}
				// A chat/window refusal that splitting cannot improve keeps the old behavior: the year is
				// partial and its chats are read backwards.
				p.Cursor, p.Done, p.Partial = "", true, true
			}
		case ans.Pace != nil && ans.Pace.Stop:
			return historySourceStop(ans.Pace)
		case ans.Pace != nil:
			return d.anchorPaced(ctx, c, &ans)
		default:
			switch {
			case ans.More && len(ans.Next) > maxAnchorCursorBytes && canSplitHistoryAnchorWindow(*p):
				// The next cursor is already too large. Drop it and search both smaller windows from page one;
				// the hits this page added stay in cache and are deduplicated when seen again.
				split = true
			case !ans.More || ans.Next == "" || ans.Next == p.Cursor:
				// More with no new cursor: the rest of this window cannot be paged to, so it is not covered.
				p.Cursor, p.Done = "", true
				p.Partial = ans.More
			case len(ans.Next) > maxAnchorCursorBytes:
				// At the split floor there is no smaller useful window; never store the oversized cursor.
				p.Cursor, p.Done, p.Partial = "", true, true
			default:
				p.Cursor = ans.Next
			}
		}
	}
	resized := false
	if split {
		var children []historyAnchorPeriod
		if canSplitHistoryAnchorWindow(*p) {
			children = remainingAnchorWindows(*p, zone)
		}
		if len(children) == 0 {
			p.Cursor, p.Done, p.Partial = "", true, true
		} else {
			y.Periods = slices.Replace(y.Periods, idx, idx+1, children...)
			y.Split, resized = true, true
		}
	}
	if y.dense(zone) && splitDenseAnchorMonths(y, anchorDenseSplitSpan) {
		resized = true
	}
	if cache.lastReadErr != nil {
		err := cache.lastReadErr
		cache.lastReadErr = nil
		return failed(ctx, "anchors_unreadable", err)
	}
	if resized {
		if err := cache.recountYearHits(y, &cache.Years[0] == y); err != nil {
			return failed(ctx, "anchors_unreadable", err)
		}
	} else {
		aggregateHistoryAnchorYear(y)
	}
	if err := d.saveAnchors(ctx, cache); err != nil {
		return err
	}
	return d.after(ctx, c)
}

// addUnlisted commits the listing and its consent decision together before
// any newly discovered window can enter the work queue.
func (d *historyDriver) addUnlisted(ctx context.Context, cache *historyAnchorsCache) (bool, error) {
	e, err := d.assets(ctx)
	if err != nil {
		return false, halt(false, "kb_unavailable")
	}
	p, ok, err := e.LoadPlan(d.source)
	if err != nil || !ok {
		return false, halt(false, "plan_gone")
	}
	added := cache.unlistedChats(p)
	if len(added) == 0 {
		return false, nil
	}
	if err := p.Regenerate(added, d.now().UTC()); err != nil {
		return false, failed(ctx, "plan_save_failed", err)
	}
	n, err := p.Review(true)
	if errors.Is(err, history.ErrHistorySelectionUnavailable) {
		return false, halt(false, "selection_unavailable")
	}
	if err != nil {
		return false, failed(ctx, "plan_save_failed", err)
	}
	if n > 0 {
		return false, halt(false, "plan_changed", "count", strconv.Itoa(n))
	}
	if err := d.gate(ctx); err != nil {
		return false, err
	}
	d.log(logLine{Event: "plan_expanded", New: len(added)})
	return true, nil
}

// historyAnchorKind is whether an anchor the search found is read around (the owner's own message: Mine) and whether
// it is wanted at all, for what the chat needs. A hit that says neither is taken as the owner's.
func historyAnchorKind(a history.HistoryAnchor, need history.ReadPlan) (mine, ok bool) {
	own := a.Mine || !a.Mention
	switch {
	case own && need.Mine:
		return true, true
	case a.Mention && need.Mentions:
		return false, true
	}
	return false, false
}

func historyAnchorOwnerReacted(a history.HistoryAnchor) bool {
	return a.Message != nil && historyOwnerReacted(*a.Message)
}

func effectiveMentionSpan(w historyWork) int {
	if !w.need.Mentions || (w.chat.Bot && w.need.IgnoreBotSenders) {
		return 0
	}
	return w.need.MentionContext
}

// addDroppedPositions merges newly excluded mention-only anchor positions into have, sorted and deduplicated.
func addDroppedPositions(have, add []int64) []int64 {
	if len(add) == 0 {
		return have
	}
	out := append(slices.Clone(have), add...)
	slices.Sort(out)
	return slices.Compact(out)
}

// syncPositions idempotently merges matching numeric anchors from cache into st.Positions while preserving
// existing covered ranges (Have) and edge timestamps (Edges).
//
// While !cache.Done, a chat with no matching numeric anchors stays untouched (never marked HistoryDone),
// Fallback is left empty, and non-numeric positions wait for cache.Done before falling back to AnchorFilter.
// Once cache.Done is true, Fallback is populated before window finalization and an empty chat (no anchors and
// no fallback years) transitions to HistoryDone.
func (cache *historyAnchorsCache) syncPositions(e Assets, w historyWork, st *history.HistoryState, dropped map[int64]bool) (changed, nonNumeric bool, err error) {
	if st.Positions == nil && st.Filter != nil {
		return false, false, nil
	}
	chatAnchors, err := cache.anchorsForChat(w.chat.ID)
	if err != nil {
		return false, false, err
	}
	var isDropped map[int64]bool
	if len(dropped) > 0 || (st.Positions != nil && len(st.Positions.Dropped) > 0) {
		isDropped = make(map[int64]bool, len(dropped))
		for p := range dropped {
			isDropped[p] = true
		}
		if st.Positions != nil {
			for _, p := range st.Positions.Dropped {
				isDropped[p] = true
			}
		}
	}
	cut := e.CutoffFor(w.need.Days)
	ignoreBotMentions := w.chat.Bot && w.need.IgnoreBotSenders
	if ignoreBotMentions && st.Positions != nil {
		// A resumed checkpoint can predate the bot filter; preserve positions still backed by an owner reaction.
		var reactedPos map[int64]bool
		if w.need.Mine {
			for _, a := range chatAnchors {
				if a.Chat != w.chat.ID || !historyAnchorOwnerReacted(a) || !a.At.IsZero() && a.At.Before(cut) {
					continue
				}
				if p, err := strconv.ParseInt(a.Position, 10, 64); err == nil && p >= 0 {
					if reactedPos == nil {
						reactedPos = map[int64]bool{}
					}
					reactedPos[p] = true
				}
			}
		}
		ps := st.Positions
		n := len(ps.Anchors)
		ps.Anchors = slices.DeleteFunc(ps.Anchors, func(a history.PositionAnchor) bool { return !a.Mine && !reactedPos[a.Pos] })
		changed = len(ps.Anchors) != n
	}
	var hits []history.PositionAnchor
	hitIdx := map[int64]int{}
	for _, a := range chatAnchors {
		if a.Chat != w.chat.ID {
			continue
		}
		reacted := w.need.Mine && historyAnchorOwnerReacted(a)
		mine, ok := historyAnchorKind(a, w.need)
		if ((!ok || (!mine && ignoreBotMentions)) && !reacted) || !a.At.IsZero() && a.At.Before(cut) {
			continue
		}
		p, err := strconv.ParseInt(a.Position, 10, 64)
		if err != nil || p < 0 {
			if cache.Done && st.Positions == nil {
				st.Filter = &history.AnchorFilterState{} // not numbers: read backwards through the filter
				return true, true, nil
			}
			return false, true, nil
		}
		if !mine && isDropped[p] {
			continue
		}
		if i, exists := hitIdx[p]; exists {
			hits[i].Mine = hits[i].Mine || mine
			if hits[i].At.IsZero() && !a.At.IsZero() {
				hits[i].At = a.At
			}
			continue
		}
		hitIdx[p] = len(hits)
		hits = append(hits, history.PositionAnchor{Pos: p, At: a.At, Mine: mine})
	}
	ps := st.Positions
	psWasNil := ps == nil
	if psWasNil {
		if !cache.Done && len(hits) == 0 {
			return false, false, nil
		}
		ps = &history.PositionState{}
		st.Positions = ps
		changed = true
	}
	anchorsChanged := false
	at := make(map[int64]int, len(ps.Anchors))
	for i, a := range ps.Anchors {
		at[a.Pos] = i
	}
	for _, h := range hits {
		if i, exists := at[h.Pos]; exists {
			if h.Mine && !ps.Anchors[i].Mine {
				ps.Anchors[i].Mine = true
				anchorsChanged = true
			}
			if ps.Anchors[i].At.IsZero() && !h.At.IsZero() {
				ps.Anchors[i].At = h.At
				anchorsChanged = true
			}
			continue
		}
		at[h.Pos] = len(ps.Anchors)
		ps.Anchors = append(ps.Anchors, h)
		anchorsChanged = true
	}
	mentionSpan := effectiveMentionSpan(w)
	if anchorsChanged {
		sort.Slice(ps.Anchors, func(i, j int) bool { return ps.Anchors[i].Pos < ps.Anchors[j].Pos })
		changed = true
		if ps.WindowsDone && hasUnreadWindow(ps.Have, historyWindows(ps.Anchors, w.need.Context, mentionSpan)) {
			ps.WindowsDone = false
		}
	}
	if cache.Done {
		// Populate Fallback when initializing PositionState after search completion, or once all known
		// anchor windows are covered (so an existing deferred checkpoint is not mutated before its resumed
		// page call succeeds).
		if !ps.WindowsDone && ps.Year == 0 && !ps.Probed &&
			(psWasNil || !hasUnreadWindow(ps.Have, historyWindows(ps.Anchors, w.need.Context, mentionSpan))) {
			fallback := slices.DeleteFunc(cache.uncovered(), func(y int) bool {
				_, end := historyYearBounds(y, e.Zone())
				return !end.After(cut)
			})
			if !slices.Equal(ps.Fallback, fallback) {
				ps.Fallback = fallback
				changed = true
			}
		}
		if len(ps.Anchors) == 0 && len(ps.Fallback) == 0 && ps.Year == 0 {
			if st.State != history.HistoryDone {
				clearRetry(st)
				st.State = history.HistoryDone
				changed = true
			}
		}
	}
	return changed, false, nil
}

// hasUnreadWindow reports whether any anchor window still has positions not covered by have.
func hasUnreadWindow(have [][2]int64, windows []historyWindow) bool {
	for i := len(windows) - 1; i >= 0; i-- {
		if _, _, found := historyGap(have, windows[i]); found {
			return true
		}
	}
	return false
}

// personalStateReadyDuringSearch reports whether a personal chat checkpoint has at least one unread numeric
// anchor window available right now while anchor search is still in progress.
func (d *historyDriver) personalStateReadyDuringSearch(e Assets, w historyWork, st history.HistoryState, anchors *historyAnchorsCache) (bool, error) {
	if anchors == nil || st.Finished() || st.State == history.HistoryDeferred || d.isDeferredByConfig(w.chat.ID) || d.unreadableDuringSearch[w.chat.ID] {
		return false, nil
	}
	if st.Positions == nil && st.Filter != nil {
		return false, nil
	}
	probe := st
	if st.Positions != nil {
		cp := *st.Positions
		cp.Anchors = slices.Clone(st.Positions.Anchors)
		cp.Dropped = slices.Clone(st.Positions.Dropped)
		cp.Have = slices.Clone(st.Positions.Have)
		cp.Fallback = slices.Clone(st.Positions.Fallback)
		probe.Positions = &cp
	}
	_, nonNumeric, err := anchors.syncPositions(e, w, &probe, d.droppedMentionsFor(w.chat.ID))
	if err != nil {
		d.logf("kbhistory: read anchors for %s: %v", historyHash(d.key, w.chat.FiledAs, w.chat.ID), err)
		return false, err
	}
	if nonNumeric || probe.Positions == nil || len(probe.Positions.Anchors) == 0 {
		return false, nil
	}
	return hasUnreadWindow(probe.Positions.Have, historyWindows(probe.Positions.Anchors, w.need.Context, effectiveMentionSpan(w))), nil
}

func (d *historyDriver) personalReadyDuringSearch(e Assets, w historyWork, anchors *historyAnchorsCache) (bool, error) {
	st, err := d.loadState(e, w)
	if err != nil {
		return false, nil
	}
	return d.personalStateReadyDuringSearch(e, w, st, anchors)
}

// historyWindow is a merged window of positions, inclusive.
type historyWindow struct{ lo, hi int64 }

// historySpan is how far a window reaches on each side of an anchor: mineSpan (the mine rule's context) around the
// owner's own message, mentionSpan (the mentions rule's context) around one that only mentions the owner. A zero
// span keeps the anchor message alone.
func historySpan(a history.PositionAnchor, mineSpan, mentionSpan int) int64 {
	if a.Mine {
		return int64(mineSpan)
	}
	return int64(mentionSpan)
}

// historyWindows are the anchors' windows (historySpan on each side, with the class's span), merged where they
// overlap or touch, oldest first.
func historyWindows(anchors []history.PositionAnchor, mineSpan, mentionSpan int) []historyWindow {
	if len(anchors) == 0 {
		return nil
	}
	raw := make([]historyWindow, len(anchors))
	for i, a := range anchors {
		r := max(int64(0), historySpan(a, mineSpan, mentionSpan))
		hi := a.Pos + r
		if a.Pos > math.MaxInt64-r {
			hi = math.MaxInt64
		}
		raw[i] = historyWindow{lo: max(0, a.Pos-r), hi: hi}
	}
	sort.Slice(raw, func(i, j int) bool {
		if raw[i].lo != raw[j].lo {
			return raw[i].lo < raw[j].lo
		}
		return raw[i].hi < raw[j].hi
	})
	out := raw[:1]
	for _, w := range raw[1:] {
		last := &out[len(out)-1]
		if last.hi == math.MaxInt64 || w.lo <= last.hi+1 {
			last.hi = max(last.hi, w.hi)
			continue
		}
		out = append(out, w)
	}
	return out
}

// historyCover adds [lo, hi] to the merged ranges have.
func historyCover(have [][2]int64, lo, hi int64) [][2]int64 {
	if hi < lo {
		return have
	}
	have = append(have, [2]int64{lo, hi})
	sort.Slice(have, func(i, j int) bool { return have[i][0] < have[j][0] })
	out := have[:1]
	for _, r := range have[1:] {
		last := &out[len(out)-1]
		if r[0] <= last[1]+1 || last[1] == math.MaxInt64 {
			last[1] = max(last[1], r[1])
			continue
		}
		out = append(out, r)
	}
	return out
}

func historyCovered(have [][2]int64, p int64) bool {
	for _, r := range have {
		if p >= r[0] && p <= r[1] {
			return true
		}
	}
	return false
}

// historyGap is the newest part of w that have does not cover (false: w is covered).
func historyGap(have [][2]int64, w historyWindow) (int64, int64, bool) {
	hi := w.hi
	for hi >= w.lo {
		if !historyCovered(have, hi) {
			lo := hi
			for lo > w.lo && !historyCovered(have, lo-1) {
				lo--
			}
			return lo, hi, true
		}
		for _, r := range have { // jump below the range covering hi
			if hi >= r[0] && hi <= r[1] {
				hi = r[0] - 1
				break
			}
		}
	}
	return 0, 0, false
}

// Coverage from another anchor can split a pending mention's window. Read
// the gap containing the mention before its detached upper context.
func nextWindowGap(ps *history.PositionState, w historyWindow, mentionSpan int) (int64, int64, bool) {
	a, b, found := historyGap(ps.Have, w)
	if found && mentionSpan > 0 && a > w.lo {
		for _, x := range ps.Anchors {
			if !x.Mine && x.Pos >= w.lo && x.Pos < a && a-x.Pos <= int64(mentionSpan) && !historyCovered(ps.Have, x.Pos) {
				return historyGap(ps.Have, historyWindow{lo: w.lo, hi: x.Pos})
			}
		}
	}
	return a, b, found
}

// isAroundProofPage reports whether page carries a connector-certified empty interval covering q.Around,
// which stepPositionalMode covers directly via provedAround instead of entering deferred/retry cooldown.
func isAroundProofPage(q history.HistoryQuery, page history.HistoryPage) bool {
	if q.Around == "" || !page.Deferred || page.DeferredReason != "history_around_incomplete" ||
		page.Pace != nil || page.Unreadable || page.Retry || len(page.Messages) != 0 {
		return false
	}
	if page.ProvenLo == nil || page.ProvenHi == nil || *page.ProvenLo < 0 {
		return false
	}
	center, err := strconv.ParseInt(q.Around, 10, 64)
	return err == nil && *page.ProvenLo <= center && center <= *page.ProvenHi
}

// provedAround accepts only the connector's explicit certification of one continuous
// deleted interval. Directional cursors do not prove the interior of an around page.
// The planner supplies one uncovered gap. Require the anchor itself to be newly covered.
func provedAround(page history.HistoryPage, q history.HistoryQuery, have [][2]int64, a, b int64) (int64, int64, bool) {
	if !isAroundProofPage(q, page) {
		return 0, 0, false
	}
	return aroundProofRange(page, q, have, a, b)
}

func aroundProofRange(page history.HistoryPage, q history.HistoryQuery, have [][2]int64, a, b int64) (int64, int64, bool) {
	if page.ProvenLo == nil || page.ProvenHi == nil || *page.ProvenLo < 0 {
		return 0, 0, false
	}
	center, err := strconv.ParseInt(q.Around, 10, 64)
	lo, hi := max(a, *page.ProvenLo), min(b, *page.ProvenHi)
	return lo, hi, err == nil && lo <= center && center <= hi && !historyCovered(have, center)
}

// A directional query supplies one edge of its deleted interval.
func coverEmptyPage(have [][2]int64, q history.HistoryQuery, page history.HistoryPage, a, b int64) [][2]int64 {
	lo, loErr := strconv.ParseInt(page.Older, 10, 64)
	hi, hiErr := strconv.ParseInt(page.Newer, 10, 64)
	switch {
	case q.Before != "":
		if page.Older == "" && page.AtStart() {
			return historyCover(have, 0, b)
		}
		if page.More && loErr == nil && lo >= 0 && lo <= b {
			return historyCover(have, lo, b)
		}
	case q.After != "":
		if page.Newer == "" {
			return historyCover(have, a, math.MaxInt64)
		}
		if hiErr == nil && hi >= a {
			return historyCover(have, a, hi)
		}
	}
	return have
}

// windowQuery reads the selected uncovered interval [a,b]. A remote Around
// returns at most 50 neighbors plus its center. A directional page can
// miss a mention whose sender or @all flag excludes its entire window.
func (d *historyDriver) windowQuery(ps *history.PositionState, a, b int64, mentionSpan int) history.HistoryQuery {
	// A late search hit can sit inside earlier coverage on either side of
	// this gap. Check its center before reading the context it would open.
	if mentionSpan > 0 {
		for _, x := range ps.Anchors {
			if x.Mine || x.MentionChecked || a-x.Pos > int64(mentionSpan) || x.Pos-b > int64(mentionSpan) {
				continue
			}
			if historyCovered(ps.Have, x.Pos) {
				return checkQuery(ps, x.Pos, mentionSpan)
			}
		}
	}
	var q history.HistoryQuery
	if b < math.MaxInt64 && b-a > historyPageLimit && !d.useLocalHistoryPace() &&
		d.pageLimit(d.remotePacer, q) > historyPageLimit {
		hasUnverifiedMention := slices.ContainsFunc(ps.Anchors, func(x history.PositionAnchor) bool {
			return !x.Mine && !x.MentionChecked && x.Pos >= a && x.Pos <= b
		})
		if !hasUnverifiedMention {
			return history.HistoryQuery{Before: strconv.FormatInt(b+1, 10)}
		}
	}
	for i := len(ps.Anchors) - 1; i >= 0; i-- {
		if p := ps.Anchors[i].Pos; p >= a && p <= b && !historyCovered(ps.Have, p) {
			if a == b {
				// Only the center is missing. Unlike a visibility probe, this read still needs coverage.
				return checkQuery(ps, p, mentionSpan)
			}
			q.Around = strconv.FormatInt(p, 10)
			return q
		}
	}
	if a > 0 && (b == math.MaxInt64 || historyCovered(ps.Have, a-1)) {
		return history.HistoryQuery{After: strconv.FormatInt(a-1, 10)}
	}
	return history.HistoryQuery{Before: strconv.FormatInt(b+1, 10)}
}

// historyCheckReach is how far from its center a check read reaches for other pending checks: a remote Around
// answers at most 50 neighbors, so a read of up to 2*24+1 = 49 positions stays within one page.
const historyCheckReach = (historyPageLimit - 1) / 2

// checkQuery reads the one position t needs (a mention center a page already covered before search found it, whose
// sender and @all flags are still unchecked, or the only missing center of a window). It used to read t alone. Mention
// centers in the same state close by need the same one-message read, so the query reaches as far as the farthest of
// them within historyCheckReach and one page checks them all: the page loop checks every anchor it returns
// (MentionChecked, or dropped by the exclusions) exactly as a read of each alone would. t stays the center, so the
// progress rule and a deleted center behave as before; a source that answers fewer neighbors only leaves the rest
// for their own reads.
func checkQuery(ps *history.PositionState, t int64, mentionSpan int) history.HistoryQuery {
	reach := int64(0)
	if mentionSpan > 0 {
		for _, x := range ps.Anchors {
			if d := max(x.Pos-t, t-x.Pos); d > reach && d <= historyCheckReach && pendingCheck(ps, x) {
				reach = d
			}
		}
	}
	return history.HistoryQuery{Around: strconv.FormatInt(t, 10), Limit: int(2*reach + 1)}
}

// pendingCheck: x is a mention anchor whose center is already covered and whose full message was not checked yet.
func pendingCheck(ps *history.PositionState, x history.PositionAnchor) bool {
	return !x.Mine && !x.MentionChecked && historyCovered(ps.Have, x.Pos)
}

func (d *historyDriver) stepPositional(ctx context.Context, e Assets, w historyWork, st *history.HistoryState) (bool, error) {
	return d.stepPositionalMode(ctx, e, w, st, false)
}

func (d *historyDriver) stepPositionalMode(ctx context.Context, e Assets, w historyWork, st *history.HistoryState, searching bool) (bool, error) {
	ps := st.Positions
	if ps.WindowsDone {
		if searching {
			return true, nil
		}
		return d.stepFallback(ctx, e, w, st)
	}
	// The spans are the approved read plan's (the source's history view, resolved per the chat's filing source):
	// mine context for owner anchors, mention context for mention-only anchors.
	mineSpan, mentionSpan := w.need.Context, effectiveMentionSpan(w)
	// The mention predicate is the Selection's single rule for this chat's history view — the same
	// MentionOwns the backward AnchorFilter and WriteHistory's Evaluate use, so include_all and
	// IgnoreBotSenders cannot diverge between the positional and backward paths. The search anchors
	// gathered earlier carry neither sender_type nor mention-all distinction, so both mention filters
	// for a search hit are applied once an around page returns the full message below.
	rules := e.Selection().Anchors(d.source, w.chat.FiledAs)
	mentionPred := rules.Mention
	windows := historyWindows(ps.Anchors, mineSpan, mentionSpan)
	var a, b int64
	found := false
	for i := len(windows) - 1; i >= 0 && !found; i-- {
		a, b, found = nextWindowGap(ps, windows[i], mentionSpan)
	}
	if !found {
		if searching {
			// While account-wide anchor search is still in progress, never emit final omission lines,
			// mark WindowsDone, or transition to HistoryDone: yield from the active queue as running so
			// newly discovered anchors or finishSearch can resume cleanly.
			st.State = history.HistoryRunning
			return true, d.saveState(ctx, e, w, st)
		}
		// A restored Have can be complete before the first page call. Never turn old
		// edge times and counts into new omission lines without checking visibility.
		verified := w.verified || d.verifiedChats[w.id]
		if !verified && len(ps.Anchors) > 0 {
			q := history.HistoryQuery{Around: strconv.FormatInt(ps.Anchors[len(ps.Anchors)-1].Pos, 10), Limit: 1}
			page, c, callErr := d.page(ctx, w, q)
			if handled, done, err := d.answered(ctx, e, w, st, page, c, callErr, nil); handled {
				return done, err
			}
			if len(page.Messages) == 0 {
				_, done, err := d.outcome(ctx, e, w, st, c, historyDeferred, "history_around_incomplete", nil)
				return done, err
			}
			if d.verifiedChats != nil {
				d.verifiedChats[w.id] = true
			}
			if err := d.after(ctx, c); err != nil {
				return false, err
			}
		}
		if err := d.markGaps(ctx, e, w, ps, mineSpan, mentionSpan); err != nil {
			return false, err
		}
		ps.WindowsDone = true
		done := ps.Year == 0 && len(ps.Fallback) == 0
		if done {
			clearRetry(st)
			st.State = history.HistoryDone
		}
		return done, d.saveState(ctx, e, w, st)
	}
	q := d.windowQuery(ps, a, b, mentionSpan)
	page, c, callErr := d.page(ctx, w, q)
	if lo, hi, ok := provedAround(page, q, ps.Have, a, b); ok && callErr == nil && c.err == nil {
		ps.Have = historyCover(ps.Have, lo, hi)
		clearRetry(st)
		st.State, st.LastError = history.HistoryRunning, ""
		if d.verifiedChats != nil {
			d.verifiedChats[w.id] = true
		}
		if err := d.saveState(ctx, e, w, st); err != nil {
			return false, err
		}
		// The proof page is deliberately empty; it is still a page this chat answered.
		d.observeYield(w.id, 0)
		done := searching && !hasUnreadWindow(ps.Have, windows)
		return done, d.after(ctx, c)
	}
	if searching && callErr == nil && st.Deferred == 0 {
		isUnreadable := false
		switch {
		case c.err != nil:
			o, _ := c.Classify()
			isUnreadable = o == historyUnreadable
		case page.Pace == nil && !page.Deferred && page.Unreadable:
			isUnreadable = true
		}
		if isUnreadable {
			// While account-wide anchor search is still in progress and unreadable recovery is still
			// eligible (st.Deferred == 0), never recover with a partial anchor set or
			// write the terminal HistoryUnreadable state. Hold the chat out of the active queue as
			// HistoryRunning until finishSearch() converges it with all searched years.
			if d.unreadableDuringSearch != nil {
				d.unreadableDuringSearch[w.chat.ID] = true
			}
			clearRetry(st)
			st.State, st.LastError = history.HistoryRunning, ""
			if err := d.saveState(ctx, e, w, st); err != nil {
				return false, err
			}
			return true, d.after(ctx, c)
		}
	}
	if handled, done, err := d.answered(ctx, e, w, st, page, c, callErr, func() error { return d.unreadableHits(ctx, e, w, st, page) }); handled {
		return done, err
	}
	if d.verifiedChats != nil {
		d.verifiedChats[w.id] = true
	}
	before := slices.Clone(ps.Have)
	lo, hi := int64(math.MaxInt64), int64(-1)
	var parsed []history.SourceMessage
	var pos []int64
	msgByPos := map[int64]history.SourceMessage{}
	for _, m := range page.Messages {
		p, err := strconv.ParseInt(m.Position, 10, 64)
		if err != nil || p < 0 {
			continue
		}
		parsed, pos = append(parsed, m), append(pos, p)
		msgByPos[p] = m
		lo, hi = min(lo, p), max(hi, p)
		mine := w.need.Mine && m.Mine
		mention := w.need.Mentions && !(w.chat.Bot && w.need.IgnoreBotSenders) && mentionPred(m)
		if !mine && !mention {
			continue
		}
		if i := slices.IndexFunc(ps.Anchors, func(x history.PositionAnchor) bool { return x.Pos == p }); i >= 0 {
			ps.Anchors[i].Mine = ps.Anchors[i].Mine || mine
		} else {
			ps.Anchors = append(ps.Anchors, history.PositionAnchor{Pos: p, At: m.At, Mine: mine})
		}
	}
	sort.Slice(ps.Anchors, func(i, j int) bool { return ps.Anchors[i].Pos < ps.Anchors[j].Pos })
	// A search-found mention anchor has no sender class or @all flag of its own (history.anchors returns
	// position, time and the mine/mention flags; the around page is the first place the full SourceMessage
	// arrives). When that page proves a mention-class anchor is excluded by the effective mentions rule
	// (a bot/agent sender when IgnoreBotSenders is on, or an @all-only message when include_all is false),
	// drop it before windows are rebuilt so it opens no NearMention window and is not written as a mention.
	// A same-position owner anchor (Mine merged from a mine hit or from m.Mine above) keeps its mine window;
	// pages that omit sender_type or mention flags fail open.
	// droppedMentionAnchors is read again by the progress check below.
	var droppedMentionAnchors []int64
	checkedMention := false
	for i, a := range ps.Anchors {
		if a.Mine {
			continue
		}
		m, ok := msgByPos[a.Pos]
		if !ok {
			continue
		}
		if rules.Excluded(m) {
			droppedMentionAnchors = append(droppedMentionAnchors, a.Pos)
		} else if mentionSpan > 0 && !a.MentionChecked {
			ps.Anchors[i].MentionChecked = true
			checkedMention = checkedMention || q.Around == m.Position
		}
	}
	if len(droppedMentionAnchors) > 0 {
		d.noteDroppedMentions(w.chat.ID, droppedMentionAnchors)
		ps.Dropped = addDroppedPositions(ps.Dropped, droppedMentionAnchors)
		ps.Anchors = slices.DeleteFunc(ps.Anchors, func(x history.PositionAnchor) bool {
			return !x.Mine && slices.Contains(droppedMentionAnchors, x.Pos)
		})
	}
	for i, p := range pos {
		if p == 0 {
			ps.Start = parsed[i].At
		}
	}
	// A page around another anchor can overlap an unverified mention's
	// context without returning the mention. Neither write nor cover that
	// context until the mention survives the exclusion check.
	eligible := ps.Anchors
	if mentionSpan > 0 {
		pending := func(x history.PositionAnchor) bool {
			return !x.Mine && !x.MentionChecked
		}
		if slices.ContainsFunc(eligible, pending) {
			eligible = slices.DeleteFunc(slices.Clone(eligible), pending)
		}
	}
	windows = historyWindows(eligible, mineSpan, mentionSpan)
	// Before is b+1 and After is a-1. A page crossing either exclusive
	// cursor cannot establish coverage, even if it claims to be terminal.
	inDirection := (q.Before == "" || hi <= b) && (q.After == "" || lo >= a)
	if hi >= 0 && inDirection {
		for _, w := range windows {
			ps.Have = historyCover(ps.Have, max(lo, w.lo), min(hi, w.hi))
		}
		// A directional page also proves the skipped positions next to its cursor.
		// Around needs explicit evidence beyond the returned span.
		switch {
		case q.Before != "" && hi < b:
			ps.Have = historyCover(ps.Have, max(a, hi+1), b)
		case q.After != "" && lo > a:
			ps.Have = historyCover(ps.Have, a, min(b, lo-1))
		case q.Around != "":
			if l, h, ok := aroundProofRange(page, q, before, a, b); ok {
				ps.Have = historyCover(ps.Have, l, h)
			}
		}
		if q.Before != "" && page.AtStart() {
			ps.Have = historyCover(ps.Have, 0, lo-1)
		}
		if q.After != "" && page.Newer == "" && hi < math.MaxInt64 {
			ps.Have = historyCover(ps.Have, hi+1, math.MaxInt64)
		}
	} else if len(page.Messages) == 0 {
		ps.Have = coverEmptyPage(ps.Have, q, page, a, b)
	}
	// Checking a requested center or dropping a mention is progress even
	// without new coverage. Otherwise stop visibly at the unproved gap.
	if slices.Equal(before, ps.Have) && len(droppedMentionAnchors) == 0 && !checkedMention {
		reason := "history_cursor_unknown"
		if q.Around != "" {
			reason = "history_around_incomplete"
		}
		_, done, err := d.outcome(ctx, e, w, st, c, historyDeferred, reason, nil)
		return done, err
	}
	// A window page that went through in its direction and made progress, and that reached the start of the
	// conversation, says where it began, as the start probe would: that probe is then not sent. Only an earlier
	// time ever replaces a recorded start.
	if inDirection {
		if at, ok := conversationStart(q, page, parsed); ok && (ps.Start.IsZero() || at.Before(ps.Start)) {
			ps.Start = at
		}
	}
	edges := map[int64]bool{}
	for _, x := range eligible {
		r := historySpan(x, mineSpan, mentionSpan)
		edges[x.Pos-r], edges[x.Pos+r] = true, true
	}
	cut := e.CutoffFor(w.need.Days)
	var kept []history.SourceMessage
	near := map[string]bool{}
	nearMention := map[string]bool{}
	for i := range parsed {
		p := pos[i]
		inWindow := slices.ContainsFunc(windows, func(w historyWindow) bool { return p >= w.lo && p <= w.hi })
		ownerReacted := w.need.Mine && historyOwnerReacted(parsed[i])
		if !inWindow && !ownerReacted {
			continue
		}
		if m := parsed[i]; !m.At.IsZero() && m.At.Before(cut) {
			continue
		}
		if inWindow {
			// A mention the search found is one, should the page not say so itself. Who sent a message is the page's
			// word alone: a hit that says neither mine nor mention is read around as the owner's, but its window (near)
			// is all that gives it, never the owner as its sender.
			if w.need.Mentions && !(w.chat.Bot && w.need.IgnoreBotSenders) {
				if j := slices.IndexFunc(eligible, func(x history.PositionAnchor) bool { return x.Pos == p }); j >= 0 && !eligible[j].Mine && !parsed[i].Mine && !historyMention(parsed[i]) {
					parsed[i].Mentioned = true
				}
			}
			if slices.ContainsFunc(eligible, func(x history.PositionAnchor) bool {
				return x.Mine && p >= x.Pos-int64(mineSpan) && p <= x.Pos+int64(mineSpan)
			}) {
				near[historyKey(parsed[i])] = true
			}
			if w.need.Mentions && !(w.chat.Bot && w.need.IgnoreBotSenders) && slices.ContainsFunc(eligible, func(x history.PositionAnchor) bool {
				return !x.Mine && p >= x.Pos-int64(mentionSpan) && p <= x.Pos+int64(mentionSpan)
			}) {
				nearMention[historyKey(parsed[i])] = true
			}
		}
		kept = append(kept, parsed[i])
		if inWindow && edges[p] {
			if ps.Edges == nil {
				ps.Edges = map[int64]time.Time{}
			}
			ps.Edges[p] = parsed[i].At
		}
	}
	added, err := d.write(ctx, e, w, kept, near, nearMention)
	if err != nil {
		return false, err
	}
	st.Read += len(page.Messages)
	st.Written += added
	st.State, st.LastError = history.HistoryRunning, ""
	if err := d.saveState(ctx, e, w, st); err != nil {
		return false, err
	}
	d.observeYield(w.id, len(page.Messages))
	if h := d.takeHalt(); h != nil {
		return false, h
	}
	done := searching && len(eligible) == len(ps.Anchors) && !hasUnreadWindow(ps.Have, windows)
	return done, d.after(ctx, c)
}

// markGaps writes the omission lines between the chat's windows and below the oldest, counted from the positions
// they leave out. Nothing when nothing of the chat was kept (no chat is made out of omission lines).
func (d *historyDriver) markGaps(ctx context.Context, e Assets, w historyWork, ps *history.PositionState, mineSpan, mentionSpan int) error {
	if !e.HasArchive(w.id) {
		return nil
	}
	windows := historyWindows(ps.Anchors, mineSpan, mentionSpan)
	var lines []history.SourceMessage
	for i := 1; i < len(windows); i++ {
		if n := windows[i].lo - windows[i-1].hi - 1; n > 0 {
			// After the older window's newest message, so it sorts between the two.
			if at := historyEdgeAt(ps, windows[i-1], false); !at.IsZero() {
				lines = append(lines, history.OmissionLine(at, int(n)))
			}
		}
	}
	if len(windows) > 0 && windows[0].lo > 0 {
		// Before the oldest window: the minute before its oldest message.
		if at := historyEdgeAt(ps, windows[0], true); !at.IsZero() {
			lines = append(lines, history.OmissionLine(at.Truncate(time.Minute).Add(-time.Second), int(windows[0].lo)))
		}
	}
	_, err := d.write(ctx, e, w, lines, nil, nil)
	return err
}

// historyEdgeAt is the time of a window's oldest (low) or newest message: the one read at its edge, else its
// outermost anchor's.
func historyEdgeAt(ps *history.PositionState, w historyWindow, low bool) time.Time {
	edge := w.hi
	if low {
		edge = w.lo
	}
	if t, ok := ps.Edges[edge]; ok {
		return t
	}
	var at time.Time
	for _, a := range ps.Anchors { // sorted by position
		if a.Pos < w.lo || a.Pos > w.hi {
			continue
		}
		if low {
			return a.At
		}
		at = a.At
	}
	return at
}

// unreadableHits runs only after answered/outcome have ruled out errors,
// pacing and any prior deferral. Permission belongs to this response alone.
func (d *historyDriver) unreadableHits(ctx context.Context, e Assets, w historyWork, st *history.HistoryState, page history.HistoryPage) error {
	if st.Positions == nil || (len(st.Positions.Anchors) == 0 && !(w.need.Mine && len(st.Positions.Dropped) > 0)) {
		return nil
	}
	if !page.CachedAnchorsAllowed || w.cache == nil || !w.cache.Done {
		return d.refreshAnchorHits(ctx, e, w, st)
	}
	known := make(map[int64]bool, len(st.Positions.Anchors))
	for _, hit := range st.Positions.Anchors {
		known[hit.Pos] = true
	}
	droppedKnown := make(map[int64]bool, len(st.Positions.Dropped))
	if w.need.Mine {
		for _, p := range st.Positions.Dropped {
			droppedKnown[p] = true
		}
	}
	cut := e.CutoffFor(w.need.Days)
	rules := e.Selection().Anchors(d.source, w.chat.FiledAs)
	chatAnchors, err := w.cache.anchorsForChat(w.chat.ID)
	if err != nil {
		return failed(ctx, "anchors_unreadable", err)
	}
	var msgs []history.SourceMessage
	seen := map[string]bool{}
	nearMine := map[string]bool{}
	for _, a := range chatAnchors {
		if a.Chat != w.chat.ID || a.Message == nil || !a.At.IsZero() && a.At.Before(cut) {
			continue
		}
		p, err := strconv.ParseInt(a.Position, 10, 64)
		if err != nil || (!known[p] && !droppedKnown[p]) {
			continue
		}
		m := anchorMessage(a)
		reacted := w.need.Mine && historyOwnerReacted(m)
		if !known[p] && !reacted {
			continue
		}
		mine, ok := historyAnchorKind(a, w.need)
		if !ok && !reacted {
			continue
		}
		mine = mine || w.need.Mine && m.Mine
		mention := w.need.Mentions && !(w.chat.Bot && w.need.IgnoreBotSenders) && rules.Mention(m)
		if m.At.Before(cut) || (!mine && !mention && !reacted) {
			continue
		}
		key := historyKey(m)
		// An unflagged hit supplies mine context without asserting authorship.
		if mine && !m.Mine {
			nearMine[key] = true
		}
		if !seen[key] {
			seen[key] = true
			msgs = append(msgs, m)
		}
	}
	return d.writeAnchorHits(ctx, e, w, st, msgs, nearMine)
}

func anchorMessage(a history.HistoryAnchor) history.SourceMessage {
	m := *a.Message
	if m.At.IsZero() {
		m.At = a.At
	}
	m.Mine = m.Mine || a.Mine
	if a.Mention && !historyMention(m) {
		m.Mentioned = true
	}
	return m
}

func historyOwnerReacted(m history.SourceMessage) bool {
	for _, r := range m.Reactions {
		if r.Mine && strings.TrimSpace(r.Key) != "" {
			return true
		}
	}
	return false
}

// refreshAnchorHits preserves the legacy search-only path for unreadable chats.
// A cached hit is never authority to publish its body. Make one paced, chat-scoped
// search for the known window and keep only freshly returned hits at known positions.
// Any previous deferral disables this fallback (answered/outcome).
func (d *historyDriver) refreshAnchorHits(ctx context.Context, e Assets, w historyWork, st *history.HistoryState) error {
	ps := st.Positions
	if ps == nil || (len(ps.Anchors) == 0 && !(w.need.Mine && len(ps.Dropped) > 0)) {
		return nil
	}
	positions := make(map[string]bool)
	droppedOnly := make(map[string]bool)
	var first, last time.Time
	recordWindow := func(pos string, at time.Time) {
		if at.IsZero() {
			return
		}
		positions[pos] = true
		if first.IsZero() || at.Before(first) {
			first = at
		}
		if at.After(last) {
			last = at
		}
	}
	for _, hit := range ps.Anchors {
		recordWindow(strconv.FormatInt(hit.Pos, 10), hit.At)
	}
	if w.need.Mine && w.cache != nil && len(ps.Dropped) > 0 {
		droppedSet := make(map[int64]bool, len(ps.Dropped))
		for _, p := range ps.Dropped {
			droppedSet[p] = true
		}
		if chatAnchors, err := w.cache.anchorsForChat(w.chat.ID); err == nil {
			cut := e.CutoffFor(w.need.Days)
			for _, a := range chatAnchors {
				if a.Chat != w.chat.ID || !historyAnchorOwnerReacted(a) || !a.At.IsZero() && a.At.Before(cut) {
					continue
				}
				p, err := strconv.ParseInt(a.Position, 10, 64)
				if err != nil || !droppedSet[p] {
					continue
				}
				key := strconv.FormatInt(p, 10)
				if !positions[key] {
					droppedOnly[key] = true
				}
				recordWindow(key, a.At)
			}
		}
	}
	if first.IsZero() {
		return nil
	}
	q := history.HistoryAnchorsQuery{Chat: w.chat.ID, Since: first, Until: last.Add(time.Second)}
	var fresh history.HistoryAnchors
	c, err := d.callWithDetails(ctx, d.remotePacer, "history_anchors", w.chat.FiledAs, w.chat.ID, false, callDetails{anchors: &fresh}, func(ctx context.Context) (int, string, string, error) {
		q.Limit = d.remotePacer.pace.PageLimit
		a, err := d.src.Anchors(ctx, d.source, q)
		fresh = a
		return len(a.Anchors), "refresh", paceText(a.Pace), err
	})
	if err != nil {
		return err
	}
	if err := d.after(ctx, c); err != nil {
		return err
	}
	if c.err != nil {
		outcome, code := c.Classify()
		switch outcome {
		case historyStopIt:
			return HaltWhy(true, c.stopWhy(code))
		case historyPauseIt:
			return d.pause(ctx, d.pauseWait(code), pauseFor(code))
		}
		return nil
	}
	if p := fresh.Pace; p != nil {
		if p.Stop {
			return historySourceStop(p)
		}
		code := paceText(p)
		return d.pause(ctx, d.pauseWait(code), pauseFor(code))
	}
	cut := e.CutoffFor(w.need.Days)
	rules := e.Selection().Anchors(d.source, w.chat.FiledAs)
	var msgs []history.SourceMessage
	seen := map[string]bool{}
	nearMine := map[string]bool{}
	for _, a := range fresh.Anchors {
		if a.Chat != w.chat.ID || a.Message == nil || !positions[a.Position] || !a.At.IsZero() && a.At.Before(cut) {
			continue
		}
		m := anchorMessage(a)
		reacted := w.need.Mine && historyOwnerReacted(m)
		if droppedOnly[a.Position] && !reacted {
			continue
		}
		mine, ok := historyAnchorKind(a, w.need)
		if !ok && !reacted {
			continue
		}
		mine = mine || w.need.Mine && m.Mine
		mention := w.need.Mentions && !(w.chat.Bot && w.need.IgnoreBotSenders) && rules.Mention(m)
		if m.At.Before(cut) || (!mine && !mention && !reacted) {
			continue
		}
		// Duplicate hits may carry the same message at multiple positions.
		k := historyKey(m)
		// An unflagged hit supplies mine context without asserting authorship.
		if mine && !m.Mine {
			nearMine[k] = true
		}
		if seen[k] {
			continue
		}
		seen[k] = true
		msgs = append(msgs, m)
	}
	return d.writeAnchorHits(ctx, e, w, st, msgs, nearMine)
}

func (d *historyDriver) writeAnchorHits(ctx context.Context, e Assets, w historyWork, st *history.HistoryState, msgs []history.SourceMessage, nearMine map[string]bool) error {
	saved := d.info.Media
	d.info.Media = false // the chat cannot be read: nor can its images
	added, err := d.write(ctx, e, w, msgs, nearMine, nil)
	d.info.Media = saved
	if err == nil {
		st.Written += added
	}
	return err
}

// conversationStart is the start of the conversation an at-start window page proves: the oldest message time of a
// page that has nothing older (HistoryPage.AtStart). A page read forward (after) and a one-message probe of any
// position but 0 prove nothing about what lies before them, whatever their older flags say.
func conversationStart(q history.HistoryQuery, page history.HistoryPage, parsed []history.SourceMessage) (time.Time, bool) {
	if q.After != "" || (q.Limit == 1 && q.Around != "0") || !page.AtStart() {
		return time.Time{}, false
	}
	var oldest time.Time
	for _, m := range parsed {
		if !m.At.IsZero() && (oldest.IsZero() || m.At.Before(oldest)) {
			oldest = m.At
		}
	}
	return oldest, !oldest.IsZero()
}

// probeStart asks for the start of the conversation (one page around position 0) before any uncovered year is read
// backwards, so the years before it began are never streamed through: with a long text retention, every empty year
// would otherwise read the whole chat below its windows down to its first message.
func (d *historyDriver) probeStart(ctx context.Context, e Assets, w historyWork, st *history.HistoryState) (bool, error) {
	ps := st.Positions
	page, c, callErr := d.page(ctx, w, history.HistoryQuery{Around: "0", Limit: 1})
	if handled, done, err := d.answered(ctx, e, w, st, page, c, callErr, func() error { return d.unreadableHits(ctx, e, w, st, page) }); handled {
		return done, err
	}
	if len(page.Messages) == 0 {
		_, done, err := d.outcome(ctx, e, w, st, c, historyDeferred, "history_around_incomplete", nil)
		return done, err
	}
	var oldest time.Time
	for _, m := range page.Messages {
		if m.Position == "0" {
			oldest = m.At
			break
		}
		if !m.At.IsZero() && (oldest.IsZero() || m.At.Before(oldest)) && page.AtStart() {
			oldest = m.At
		}
	}
	ps.Start, ps.Probed = oldest, true
	st.Read += len(page.Messages)
	st.State, st.LastError = history.HistoryRunning, ""
	if err := d.saveState(ctx, e, w, st); err != nil {
		return false, err
	}
	d.observeYield(w.id, len(page.Messages))
	return false, d.after(ctx, c)
}

// historyYearBounds is the year's [start, end) in zone.
func historyYearBounds(y int, zone *time.Location) (time.Time, time.Time) {
	return time.Date(y, 1, 1, 0, 0, 0, 0, zone), time.Date(y+1, 1, 1, 0, 0, 0, 0, zone)
}

// historyStart is where a year's backward read starts: below the newest-reaching range already read around an anchor
// newer than the year ("" the newest page).
func historyStart(ps *history.PositionState, end time.Time) string {
	best := int64(-1)
	for _, a := range ps.Anchors {
		if a.At.Before(end) {
			continue
		}
		for _, r := range ps.Have {
			if a.Pos >= r[0] && a.Pos <= r[1] && (best < 0 || r[0] < best) {
				best = r[0]
			}
		}
	}
	if best < 0 {
		return ""
	}
	return strconv.FormatInt(best, 10)
}

// stepFallback reads an uncovered year of the chat backwards through the anchor filter (only that year's messages
// go into it), then the next uncovered year; the chat is done when none is left.
func (d *historyDriver) stepFallback(ctx context.Context, e Assets, w historyWork, st *history.HistoryState) (bool, error) {
	ps := st.Positions
	zone := e.Zone()
	if ps.Year == 0 && len(ps.Fallback) > 0 && ps.Start.IsZero() && !ps.Probed {
		return d.probeStart(ctx, e, w, st)
	}
	if ps.Year == 0 {
		// Years that end before the conversation began have nothing of it: not read.
		if !ps.Start.IsZero() {
			ps.Fallback = slices.DeleteFunc(ps.Fallback, func(y int) bool {
				_, end := historyYearBounds(y, zone)
				return !end.After(ps.Start)
			})
		}
		if len(ps.Fallback) == 0 {
			clearRetry(st)
			st.State = history.HistoryDone
			return true, d.saveState(ctx, e, w, st)
		}
		ps.Year, ps.Fallback = ps.Fallback[0], ps.Fallback[1:]
		st.Filter = &history.AnchorFilterState{}
		if st.Cursor == "" {
			_, end := historyYearBounds(ps.Year, zone)
			st.Cursor = historyStart(ps, end)
		}
		if err := d.saveState(ctx, e, w, st); err != nil {
			return false, err
		}
	}
	start, end := historyYearBounds(ps.Year, zone)
	page, c, callErr := d.page(ctx, w, history.HistoryQuery{Before: st.Cursor})
	if handled, done, err := d.answered(ctx, e, w, st, page, c, callErr, func() error { return d.unreadableHits(ctx, e, w, st, page) }); handled {
		return done, err
	}
	msgs := page.Messages
	cut := e.CutoffFor(w.need.Days)
	var in []history.SourceMessage
	older := false
	for _, m := range msgs {
		switch {
		case m.At.Before(start) || m.At.Before(cut):
			older = true
		case m.At.Before(end):
			in = append(in, m)
		}
	}
	atStart := page.AtStart() || page.Older == "" || historyAtZero(msgs) || historyBefore(msgs, cut)
	if !atStart && !older && page.Older == st.Cursor {
		_, done, err := d.outcome(ctx, e, w, st, c, historyChatError, "cursor_stuck", nil)
		return done, err
	}
	rules := e.Selection().Anchors(d.source, w.chat.FiledAs)
	yearDone := older || atStart
	out, nearMine, nearMention := d.pick(w, rules.Mine, rules.Mentions, rules.Mention, st, in, yearDone)
	switch {
	case yearDone: // the year is read; the next one starts from this page again (or nothing is older)
		ps.Year, st.Filter = 0, nil
		if atStart {
			ps.Fallback, st.Cursor = nil, ""
		}
	default:
		st.Cursor = page.Older
	}
	added, err := d.write(ctx, e, w, out, nearMine, nearMention)
	if err != nil {
		return false, err
	}
	st.Read += len(msgs)
	st.Written += added
	st.State, st.LastError = history.HistoryRunning, ""
	done := ps.Year == 0 && len(ps.Fallback) == 0
	if done {
		clearRetry(st)
		st.State = history.HistoryDone
	}
	if err := d.saveState(ctx, e, w, st); err != nil {
		return false, err
	}
	d.observeYield(w.id, len(msgs))
	if h := d.takeHalt(); h != nil {
		return false, h
	}
	return done, d.after(ctx, c)
}
