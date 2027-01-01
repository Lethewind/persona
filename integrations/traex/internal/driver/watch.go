package driver

import (
	"context"
	"os"
	"time"

	runtimesdk "github.com/nwverse/persona/integrations/runtime-sdk-go"

	"github.com/nwverse/persona/integrations/traex/internal/traexstore"
)

// watchLoop periodically rescans the home, pushes the session snapshot and
// tails rollouts for on-disk sessions. App-server sessions not yet flushed to
// a rollout are fed by the app-server event bridge. The interval is bounded
// and cancellable through Close.
func (d *Driver) watchLoop(ctx context.Context) {
	defer d.wg.Done()
	ticker := time.NewTicker(d.cfg.PollInterval)
	defer ticker.Stop()

	d.rescan(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-d.closed:
			return
		case <-ticker.C:
			d.rescan(ctx)
		}
	}
}

func (d *Driver) rescan(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	sessions, err := d.store.Scan()
	if err != nil {
		return
	}
	rows := d.projectSessions(sessions)
	if _, err := d.rt.PushSessions(rows, nil); err != nil {
		// Transient disconnects are retried by the SDK client.
		_ = err
	}
	d.tailDisk(ctx, sessions)
}

// seedStateFromDisk initializes one state's sequence book and byte cursor from
// the canonical rollout projection. It is idempotent per state. The book is
// seeded with every projected item (not capped to a backward page) so live
// events and disk tails share one monotonic authority; the cursor starts at
// the last complete newline so the existing transcript is not re-pushed (it is
// available via session.items).
func (d *Driver) seedStateFromDisk(st *sessionState, canonicalID string) error {
	d.mu.Lock()
	if st.cursorSeeded {
		d.mu.Unlock()
		return nil
	}
	d.mu.Unlock()

	path, err := d.store.PathFor(canonicalID)
	if err != nil {
		return err
	}
	return d.seedStateFromFile(st, canonicalID, path)
}

// seedStateFromFile is seedStateFromDisk for a resolved rollout path.
func (d *Driver) seedStateFromFile(st *sessionState, canonicalID, path string) error {
	history, err := traexstore.ReadHistoryToken(path)
	if err != nil {
		return err
	}
	items, offset, partial, err := traexstore.TailFile(path, 0, 1)
	if err != nil && !partial {
		return err
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	if st.cursorSeeded {
		return nil
	}
	if st.book == nil {
		st.book = newSeqBook()
	}
	st.book.seedDisk(items)
	st.book.adoptCount(int64(len(items)))
	st.book.setHistory(history)
	st.cursor = offset
	st.rolloutPath = path
	st.cursorSeeded = true
	st.diskKnown = true
	if st.AppThread == "" {
		st.AppThread = canonicalID
	}
	return nil
}

// tailDisk initializes cursors for newly seen disk sessions and then reads
// only lines appended since the last committed offset. Every tailed item is
// routed through the session's unified seq book so a live event that already
// claimed the same stable identity is not pushed twice and seq never regresses.
// A half-written trailing line is parked by the rollout reader and never
// advances the cursor.
func (d *Driver) tailDisk(ctx context.Context, sessions []traexstore.Session) {
	for _, s := range sessions {
		if ctx.Err() != nil {
			return
		}
		canonical := s.ID
		sid := d.identity.ResolveNodeID(canonical)
		st := d.stateFor(sid)
		d.mu.Lock()
		if st.AppThread == "" {
			st.AppThread = canonical
		}
		d.mu.Unlock()
		d.syncRollout(st, sid, canonical, s.Path)
	}
}

// syncDisk is syncRollout for the live bridge, which has no scan result.
// emitLiveItem calls it before allocating a live sequence so unseen rollout
// predecessors (for example the just-appended user prompt) receive their
// canonical seqs first and are pushed ahead of the live item (P1-3).
func (d *Driver) syncDisk(st *sessionState, sid, canonical string) {
	if canonical == "" {
		d.mu.Lock()
		canonical = st.AppThread
		d.mu.Unlock()
	}
	if canonical == "" {
		return
	}

	d.syncRollout(st, sid, canonical, "")
}

// syncRollout catches one session's durable rollout up to its current tip and
// pushes newly visible items in canonical sequence order. It is the single
// disk catch-up path shared by the periodic watcher and the live bridge.
//
// path is the rollout the watcher's scan selected. Without one it is resolved
// here, which walks the whole sessions tree. So is the path of a session that
// last read another file: since the scan, a live item or a takeover may have
// followed a newer rollout.
//
// diskMu serializes the byte cursor so the poller and a live event never tail
// the same range twice. The book supplies the push-once dedup.
func (d *Driver) syncRollout(st *sessionState, sid, canonical, path string) {
	st.diskMu.Lock()
	defer st.diskMu.Unlock()

	d.mu.Lock()
	seeded, last := st.cursorSeeded, st.rolloutPath
	d.mu.Unlock()
	if path == "" || seeded && path != last {
		var err error
		if path, err = d.store.PathFor(canonical); err != nil {
			return
		}
	}
	if !seeded {
		// Seeding establishes the baseline cursor at the current tip and
		// registers the canonical prefix; the baseline itself is served by
		// session.items/backfill rather than re-pushed.
		if err := d.seedStateFromFile(st, canonical, path); err != nil {
			return
		}
		return
	}

	d.mu.Lock()
	offset := st.cursor
	d.mu.Unlock()

	// Detect source-generation rewrites (truncation, compaction, atomic replace,
	// or in-place prefix rewrite) via HistoryToken or a shrunken file size.
	// On rewrite, reseed st.book from offset 0 for the new generation and emit
	// the protocol history + from_seq:0 reset so live pushes stay aligned with
	// Store.ReadPage and after_seq queries.
	curHistory, err := traexstore.ReadHistoryToken(path)
	if err != nil {
		return
	}
	rewritten := false
	prevHistory := st.book.historyToken()
	if prevHistory != "" && curHistory != "" && curHistory != prevHistory {
		rewritten = true
	} else if offset > 0 {
		if fi, err := os.Stat(path); err == nil && fi.Size() < offset {
			rewritten = true
		}
	}

	if rewritten {
		items, next, partial, err := traexstore.TailFile(path, 0, 1)
		if err != nil && !partial {
			return
		}
		if st.book == nil {
			d.mu.Lock()
			if st.book == nil {
				st.book = newSeqBook()
			}
			d.mu.Unlock()
		}
		st.book.resetDisk(items, curHistory)
		d.mu.Lock()
		if cur := d.sessions[sid]; cur == st {
			cur.cursor = next
			cur.rolloutPath = path
			cur.log = append(cur.log[:0], items...)
			cur.logHistory = curHistory
		}
		d.mu.Unlock()
		d.pushRewriteReset(sid, curHistory, items)
		return
	}

	items, next, partial, err := traexstore.TailFile(path, offset, 0)
	if err != nil && !partial {
		return
	}
	// When partial is true, Tail already parked next at the last complete
	// newline boundary before the trailing fragment. Advance the cursor to
	// next and emit any complete items preceding it; only the trailing
	// fragment waits for the next tick.

	d.mu.Lock()
	if cur := d.sessions[sid]; cur == st {
		cur.cursor = next
		cur.rolloutPath = path
	}
	d.mu.Unlock()
	if curHistory != "" {
		st.book.setHistory(curHistory)
	}

	if len(items) == 0 {
		return
	}

	batch := make([]runtimesdk.SessionItem, 0, len(items))
	for _, it := range items {
		seq, dup := st.book.assignItem(it)
		if dup {
			continue
		}
		it.Seq = seq
		batch = append(batch, it)
		if it.Kind == "text" && it.Role == "assistant" {
			_ = d.rt.PushSessionDelta(sid, it.Text)
		}
	}
	if len(batch) == 0 {
		return
	}
	_ = d.rt.PushSessionItems(runtimesdk.SessionItemsEvent{
		SessionID: sid,
		Items:     batch,
		History:   curHistory,
		ToSeq:     batch[len(batch)-1].Seq,
	})
}

// pushRewriteReset emits the full rewritten generation starting at from_seq:0
// with the new history token, chunked to MaxForwardLimit while preserving
// shared-seq groups so each frame carries a complete contiguous range.
func (d *Driver) pushRewriteReset(sid, history string, items []runtimesdk.SessionItem) {
	if len(items) == 0 {
		_ = d.rt.PushSessionItems(runtimesdk.SessionItemsEvent{
			SessionID: sid,
			Items:     []runtimesdk.SessionItem{},
			History:   history,
			FromSeq:   runtimesdk.Ptr(0),
			ToSeq:     0,
		})
		return
	}
	from := 0
	for start := 0; start < len(items); {
		end := start + traexstore.MaxForwardLimit
		if end > len(items) {
			end = len(items)
		}
		for end < len(items) && items[end].Seq == items[end-1].Seq {
			end++
		}
		chunk := items[start:end]
		toSeq := chunk[len(chunk)-1].Seq
		moreAfter := end < len(items)
		_ = d.rt.PushSessionItems(runtimesdk.SessionItemsEvent{
			SessionID: sid,
			Items:     chunk,
			History:   history,
			FromSeq:   runtimesdk.Ptr(from),
			ToSeq:     toSeq,
			MoreAfter: moreAfter,
		})
		from = int(toSeq)
		start = end
	}
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}
