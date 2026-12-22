package kbhistory

import (
	"math"
	"math/bits"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

const (
	// historyStallLimit trips when remaining fails to decrease this many times in a row.
	historyStallLimit = 6
	// historyZeroYieldLimit trips when a chat receives this many consecutive deferred retry answers without
	// producing real messages, even if remaining keeps decreasing on every call (stalls == 0). Keeping it
	// just above historyStallLimit stops deep empty crawls long before historyRetryLimit.
	historyZeroYieldLimit = 8
	historyRetryLimit     = 256
	// historyChatSlowCooldown is the minimum per-chat retry wait after an isolated slow empty deferred answer,
	// so a slow chat backs off on its own even on a decreasing estimate without slowing healthy chats.
	historyChatSlowCooldown = 2 * time.Minute
	// historyConfigDeferredReason marks a chat deferred by kb.history defer_chats (history-only, preserving
	// cursor, positions, filter and kb.Selection).
	historyConfigDeferredReason = "config_deferred"
)

// scheduleRetry accounts for one deferred answer at the same checkpoint. A first or missing
// estimate proves nothing. After a source restart the estimate can jump far above the old low,
// so compare only adjacent observations. A decrease releases the chat for its next paced turn.
// Every deferred answer consumes both a zero-yield attempt (bounded by historyZeroYieldLimit so
// a chat that ticks remaining down without ever producing messages still stalls) and one of 256
// cumulative attempts. Only real message output, completion or release from hard deferral starts
// a fresh zero-yield budget.
func scheduleRetry(st *history.HistoryState, remaining int64, now time.Time) bool {
	st.Retries++
	st.ZeroYieldRetries++
	st.RetryAt = time.Time{}
	if remaining > 0 && remaining < st.RetryLast {
		st.Stalls = 0
	} else {
		st.Stalls++
	}
	st.RetryLast = remaining
	if st.Stalls >= historyStallLimit || st.ZeroYieldRetries >= historyZeroYieldLimit || st.Retries >= historyRetryLimit {
		return false
	}
	if st.Stalls > 0 {
		delay := min(5*time.Minute<<(st.Stalls-1), time.Hour)
		st.RetryAt = now.Add(delay).UTC()
	} else if delay := historyProgressBackoff(st.Retries); delay > 0 {
		// A decreasing estimate still answered nothing. Polling it on every turn spent paced calls that other
		// chats could use, so repeated empty answers back off per chat even while the estimate falls.
		st.RetryAt = now.Add(delay).UTC()
	}
	return true
}

// historyProgressBackoff is the wait before re-asking a chat whose deferred estimate went down: none after the first
// decrease, then 30s doubling per further empty answer, capped at 30 minutes. retries counts every deferred answer
// since the chat last committed a page (the first one is always a stall, so a decrease is at least the second).
func historyProgressBackoff(retries int) time.Duration {
	if retries <= 2 {
		return 0
	}
	return min(historyProgressBackoffBase<<min(retries-3, 16), historyProgressBackoffCap)
}

const (
	historyProgressBackoffBase = 30 * time.Second
	historyProgressBackoffCap  = 30 * time.Minute
)

func clearRetry(st *history.HistoryState) {
	st.Retries, st.RetryLast, st.Stalls, st.ZeroYieldRetries, st.RetryAt = 0, 0, 0, 0, time.Time{}
}

// clearRetryKeepZeroYield clears per-checkpoint retry backoff after a non-deferred empty page while preserving
// ZeroYieldRetries until the chat produces real messages, finishes or is explicitly requeued.
func clearRetryKeepZeroYield(st *history.HistoryState) {
	st.Retries, st.RetryLast, st.Stalls, st.RetryAt = 0, 0, 0, time.Time{}
}

// nextHistoryWork scans one rotation, returning the earliest deadline only if nobody is ready.
// Deadlines are loaded from the chat checkpoints, never from the best-effort status mirror.
// Among ready chats it picks the best ranked (historyRank: direct messages and chats a stopped run cut off first,
// then by yield per page); equal ranks keep rotation order from start, so similar chats still take turns.
// avoid is the chat whose turn just ended: it is picked again only when no other chat is ready, so a turn still moves
// to another chat after its switch_pages pages as before.
// A chat last says runs last (kb.history run_last) is picked only when no other chat is ready, so the
// rest are read first; while other chats only wait out a retry, a ready last chat runs rather than idling.
// Ranking has no aging within a run: a low-yield chat can be postponed while better-ranked work keeps arriving. It
// still runs when that work finishes or waits, and each new run starts again from the checkpoint seed.
func nextHistoryWork(work []historyWork, start int, now time.Time, last func(historyWork) bool, rank func(historyWork) historyRank, avoid string) (int, time.Duration) {
	var earliest time.Time
	best, again, lateReady := -1, -1, -1
	var bestRank historyRank
	for offset := range work {
		i := (start + offset) % len(work)
		at := work[i].retryAt
		if at.After(now) {
			if earliest.IsZero() || at.Before(earliest) {
				earliest = at
			}
			continue
		}
		if last != nil && last(work[i]) {
			if lateReady < 0 {
				lateReady = i
			}
			continue
		}
		if avoid != "" && work[i].id == avoid {
			if again < 0 {
				again = i
			}
			continue
		}
		if rank == nil {
			return i, 0
		}
		if r := rank(work[i]); best < 0 || r.before(bestRank) {
			best, bestRank = i, r
		}
	}
	switch {
	case best >= 0:
		return best, 0
	case again >= 0:
		return again, 0
	case lateReady >= 0:
		return lateReady, 0
	}
	return start, earliest.Sub(now)
}

// historyRank orders ready chats: first (a direct message, or a chat the previous run stopped in the middle of its
// turn and that has not had a turn since), then the higher yield bucket.
type historyRank struct {
	first bool
	yield int
}

func (r historyRank) before(o historyRank) bool {
	if r.first != o.first {
		return r.first
	}
	return r.yield > o.yield
}

// historyYieldBucket groups messages per page by powers of two, so chats of similar yield share a bucket and rotate:
// 0, 1, 2-3, 4-7, 8-15, 16-31, and 32 or more (a full page) all alike.
func historyYieldBucket(perPage float64) int {
	if perPage <= 0 {
		return 0
	}
	return min(bits.Len(uint(math.Round(perPage))), 6)
}

// historyInterrupted says whether a checkpoint was left by a run that ended while this chat was in the middle of its
// turn: the gate refused the next call (STOP, shutdown or restart) or the source asked the whole import to stop.
// Other pauses are about the chat or its pace and keep their place.
func historyInterrupted(st history.HistoryState) bool {
	return st.State == history.HistoryPaused && (st.LastError == "stopped" || st.LastError == "source_stop")
}

// queued is w with the scheduling hints its checkpoint gives before the run has read a page of it: whether it goes
// first, and the yield it is expected to have. A whole read uses what is left of its estimate (one page at most), or
// nothing while it waits out deferred answers. A personal read only visits windows around anchors, so the chat's
// whole-history estimate says little about its next page: seed it at one message per page instead. A chat without an
// estimate also counts as one, below every whole chat known to have a page to give and above one that answered nothing.
func queued(w historyWork, st history.HistoryState, interrupted bool) historyWork {
	w.interrupted = interrupted
	switch left := w.chat.Estimate - st.Read; {
	case st.Retries > 0:
		w.seed = 0
	case !w.need.Whole:
		w.seed = 1
	case w.chat.Estimate <= 0:
		w.seed = 1
	default:
		w.seed = float64(min(max(left, 1), historyPageLimit))
	}
	return w
}

// rank is w's historyRank in this run: its observed messages per page once it has had a page, else its seed. A chat
// that a stopped run cut off goes first only until its first page in this run.
func (d *historyDriver) rank(w historyWork) historyRank {
	y, seen := d.yields[w.id]
	if !seen {
		y = w.seed
	}
	return historyRank{first: w.chat.Kind == "dm" || w.interrupted && !seen, yield: historyYieldBucket(y)}
}

// betterReady says whether w's turn, having read a page and given under two messages a page so far, should yield
// because a chat that ranks above it (and is not run_last) is ready now. A productive turn keeps its switch_pages
// pages, so a chat a stopped run cut off reads its whole turn again.
func (d *historyDriver) betterReady(work []historyWork, w historyWork, now time.Time) bool {
	r := d.rank(w)
	if _, seen := d.yields[w.id]; !seen || r.yield > 1 {
		return false
	}
	last := d.lastFilter()
	return slices.ContainsFunc(work, func(o historyWork) bool {
		return o.id != w.id && !o.retryAt.After(now) && (last == nil || !last(o)) && d.rank(o).before(r)
	})
}

// observeYield records n messages read by one page of chat id: half the previous estimate, half the new page.
func (d *historyDriver) observeYield(id string, n int) {
	if d.yields == nil {
		return
	}
	if y, ok := d.yields[id]; ok {
		d.yields[id] = (y + float64(max(n, 0))) / 2
		return
	}
	d.yields[id] = float64(max(n, 0))
}

// normalizeChatList is a kb.history chat list (run_last, defer_chats) as the driver keeps it: trimmed, without
// empty or repeated entries.
func normalizeChatList(list []string) []string {
	var out []string
	for _, id := range list {
		if id = strings.TrimSpace(id); id != "" && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// normalizeRunLast is kb.history run_last as the driver keeps it: trimmed, without empty or repeated entries.
func normalizeRunLast(list []string) []string { return normalizeChatList(list) }

// matchesChatList says whether a normalized chat list names chatID: its whole id, or the id after exactly one
// source prefix segment ("<prefix>-<id>", the prefix without a dash). A longer id that merely ends in "-<id>"
// (another account's "<prefix>-<account>-<id>", or a different id) does not match.
func matchesChatList(list []string, chatID string) bool {
	for _, id := range list {
		if chatID == id {
			return true
		}
		if prefix, rest, ok := strings.Cut(chatID, "-"); ok && prefix != "" && rest == id {
			return true
		}
	}
	return false
}

// runsLast says whether a normalized run_last list names w's chat.
func runsLast(list []string, w historyWork) bool { return matchesChatList(list, w.chat.ID) }

// isDeferredByConfig reports whether the source's current kb.history defer_chats list holds chatID deferred.
func (d *historyDriver) isDeferredByConfig(chatID string) bool {
	return matchesChatList(d.deferChats, chatID)
}

// applyConfigDefer transitions an unfinished chat to history-only deferred state while preserving Cursor,
// Positions, Filter, Read, Written, Deferred and Plan. An already-deferred chat keeps its existing reason
// (notably visibility_excluded) so a later release preserves its semantics.
func applyConfigDefer(st *history.HistoryState) {
	if st.Finished() {
		return
	}
	if st.State != history.HistoryDeferred {
		st.State = history.HistoryDeferred
		st.LastError = historyConfigDeferredReason
		st.DeferredReason = historyConfigDeferredReason
		st.DeferredFill = ""
	}
	clearRetry(st)
}

// lastFilter is the run_last predicate of the source's current configuration, nil when it lists nothing.
func (d *historyDriver) lastFilter() func(historyWork) bool {
	list := d.runLast
	if len(list) == 0 {
		return nil
	}
	return func(w historyWork) bool { return runsLast(list, w) }
}

// otherReady says whether a chat run_last does not name is ready now: a run_last chat's turn yields to it.
func otherReady(work []historyWork, now time.Time, last func(historyWork) bool) bool {
	return last != nil && slices.ContainsFunc(work, func(w historyWork) bool { return !last(w) && !w.retryAt.After(now) })
}

// Ordinary gaps retain the entire checkpoint, including buffered context. The
// first resumed page must pass answered before the filter can emit any messages.
// Only an explicit exclusion invalidates the checkpoint. An empty, non-nil filter
// bypasses cached anchors and forces a fresh backward read under the selection.
func releaseDeferred(st *history.HistoryState) {
	if st.DeferredReason == "visibility_excluded" {
		st.Cursor, st.Positions, st.Filter = "", nil, &history.AnchorFilterState{}
	}
	st.State, st.LastError = history.HistoryRunning, ""
	st.DeferredReason, st.DeferredFill = "", ""
	clearRetry(st)
}
