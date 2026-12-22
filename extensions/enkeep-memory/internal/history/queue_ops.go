package history

import (
	"encoding/json"
	"os"
	"sort"
	"sync"
	"time"
)

// Typed queue event kinds persisted in history/queue.jsonl over the Queue storage primitive.
// Every line is a QueueItem envelope; the Kind discriminates the lifecycle event. Discovery only
// produces "enqueued" events (plus the "superseded" skip written when a newer fingerprint
// for the same (chat, day) replaces a pending one); the replay below understands all three
// so the queue is a real event log from day one.
const (
	QueueKindEnqueued = "enqueued"
	QueueKindAcked    = "acked"
	QueueKindSkipped  = "skipped"
)

// SkipReasonSuperseded marks a pending (chat, day, old-fingerprint) item terminated by a
// newer fingerprint for the same (chat, day).
const SkipReasonSuperseded = "superseded"

// SkipReasonCurrentEra marks a pending current-era item that the history executor would
// never consume because current days belong to the online daily lane. The terminal record
// is intentionally preserved with this distinct reason so an operator can find it and
// enqueue it again if the horizon or the channel's scope changes.
const SkipReasonCurrentEra = "current_era_online_lane"

// Automatic queue compaction thresholds. The event log stays append-only between
// compactions: once it has more than twice as many lines as pending keys plus a fixed
// baseline, a full rewrite is cheaper than retaining the terminal history. The bound is
// O(pending) rather than O(all events); it never drops a pending item.
const (
	queueCompactBaselineLines = 1024
	queueCompactPendingFactor = 2
)

// Era labels stamped on every queued (chat, day) pair. The epoch boundary comes from
// history_lane.history_horizon via DiscoverConfig; slot adjudication lives in internal/settle
// (history_era.go) and the active-day and frequency-promotion halves live in internal/curate.
const (
	EraHistory = "history"
	EraCurrent = "current"
)

// QueueItem is the typed queue envelope. The dedup identity is
// (Chat, Day, Fingerprint): the same content fingerprint already pending is never enqueued
// twice. Batch groups the items discovered in one RunDiscover round (executor batch finalization
// will use it).
type QueueItem struct {
	Chat        string `json:"chat"`
	Day         string `json:"day"`
	Fingerprint string `json:"fingerprint"`
	Era         string `json:"era"`
	Source      string `json:"source,omitempty"`
	EnqueuedAt  string `json:"enqueued_at"`
	Batch       string `json:"batch"`
	// Kind is QueueKindEnqueued/QueueKindAcked/QueueKindSkipped.
	Kind string `json:"kind"`
	// Reason is carried by terminal events (skip reason / ack note), optional.
	Reason string `json:"reason,omitempty"`
	// EventAt is the terminal-event timestamp for acked/skipped records.
	EventAt string `json:"event_at,omitempty"`
}

// QueueKey is the stable dedup identity of a queue item.
func QueueKey(chat, day, fingerprint string) string {
	return chat + "\x00" + day + "\x00" + fingerprint
}

// TypedQueue wraps the durable Queue JSONL primitive with typed envelopes, idempotent enqueue,
// newest-to-oldest scheduling, terminal Ack/Skip events, supersession and compaction.
//
// The folded pending state is cached in memory under mu and reused for O(1) dedup; the
// cache is invalidated when the file's size/modtime changes outside this instance (another
// Store/process), while this instance's own mutations update the cache incrementally and
// refresh the stat. Every read and mutation takes mu, so concurrent callers are race-free.
type TypedQueue struct {
	q  *Queue
	mu sync.Mutex

	cache     *queueReplay
	cacheSize int64
	cacheMod  time.Time
}

// NewTypedQueue wraps a durable Queue (typically Store.QueueLog()).
func NewTypedQueue(q *Queue) *TypedQueue {
	return &TypedQueue{q: q}
}

// Queue returns the underlying durable queue primitive.
func (t *TypedQueue) Queue() *Queue { return t.q }

// RepairTornTail self-heals a partial final append and drops the cached replay so the next
// read reloads the repaired file.
func (t *TypedQueue) RepairTornTail() (bool, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	repaired, err := t.q.RepairTornTail()
	t.cache = nil
	return repaired, err
}

// chatDayKey indexes pending queue keys by (chat, day) for O(1) same-day supersede.
func chatDayKey(chat, day string) string { return chat + "\x00" + day }

// queueReplay is the derived pending state of the event log.
type queueReplay struct {
	items map[string]QueueItem // key -> latest enqueued item still pending
	order []string             // first-seen key order (may repeat across re-enqueue cycles)
	// lines is the number of JSONL records folded into this replay, including terminal
	// events and stale order entries. Compaction resets it to len(items).
	lines int
	// byChatDay maps chatDayKey(chat, day) to the set of pending QueueKeys for that day,
	// making same-(chat,day) supersession an O(1) lookup instead of scanning all pending.
	byChatDay map[string]map[string]struct{}
}

// addIndexLocked records key under its (chat, day) index.
func (r *queueReplay) addIndex(key string, it QueueItem) {
	cd := chatDayKey(it.Chat, it.Day)
	set, ok := r.byChatDay[cd]
	if !ok {
		set = map[string]struct{}{}
		r.byChatDay[cd] = set
	}
	set[key] = struct{}{}
}

// removeIndexLocked removes key from its (chat, day) index and drops empty sets.
func (r *queueReplay) removeIndex(key string, it QueueItem) {
	cd := chatDayKey(it.Chat, it.Day)
	if set, ok := r.byChatDay[cd]; ok {
		delete(set, key)
		if len(set) == 0 {
			delete(r.byChatDay, cd)
		}
	}
}

// replayQueue streams the whole queue log and folds enqueue/ack/skip events. Acknowledged
// or skipped keys leave the pending set; a later enqueue re-adds them. Empty/unknown kinds
// are treated as enqueued so legacy raw queue records remain readable.
func replayQueue(q *Queue) (*queueReplay, error) {
	r := &queueReplay{
		items:     map[string]QueueItem{},
		byChatDay: map[string]map[string]struct{}{},
	}
	err := q.Range(func(raw json.RawMessage) error {
		var it QueueItem
		if err := json.Unmarshal(raw, &it); err != nil {
			return err
		}
		r.lines++
		key := QueueKey(it.Chat, it.Day, it.Fingerprint)
		if it.Chat == "" || it.Day == "" {
			return nil
		}
		switch it.Kind {
		case QueueKindAcked, QueueKindSkipped:
			if _, pending := r.items[key]; pending {
				delete(r.items, key)
				r.removeIndex(key, it)
			}
		default: // enqueued (including records written without a kind)
			if _, exists := r.items[key]; !exists {
				r.order = append(r.order, key)
			}
			r.items[key] = it
			r.addIndex(key, it)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return r, nil
}

// pendingList returns the pending items in stable enqueue order, de-duplicated by key.
func (r *queueReplay) pendingList() []QueueItem {
	out := make([]QueueItem, 0, len(r.items))
	seen := map[string]bool{}
	for _, key := range r.order {
		it, ok := r.items[key]
		if !ok || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, it)
	}
	return out
}

// statMatchesLocked reports whether the file on disk still matches the cached stat.
// Callers hold t.mu.
func (t *TypedQueue) statMatchesLocked() bool {
	fi, err := os.Stat(t.q.Log().Path())
	if err != nil {
		return false
	}
	return fi.Size() == t.cacheSize && fi.ModTime().Equal(t.cacheMod)
}

// refreshStatLocked records the current file stat as the cache's baseline. Callers hold t.mu.
func (t *TypedQueue) refreshStatLocked() {
	if fi, err := os.Stat(t.q.Log().Path()); err == nil {
		t.cacheSize = fi.Size()
		t.cacheMod = fi.ModTime()
	}
}

// replayLocked returns the folded pending state, reloading from disk when the cache is
// absent or the file changed externally. Callers hold t.mu.
func (t *TypedQueue) replayLocked() (*queueReplay, error) {
	if t.cache != nil && t.statMatchesLocked() {
		return t.cache, nil
	}
	r, err := replayQueue(t.q)
	if err != nil {
		return nil, err
	}
	t.cache = r
	t.refreshStatLocked()
	return r, nil
}

// Pending returns all currently pending items in enqueue (oldest-first) order.
func (t *TypedQueue) Pending() ([]QueueItem, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	r, err := t.replayLocked()
	if err != nil {
		return nil, err
	}
	return r.pendingList(), nil
}

// PendingCount returns the number of pending (not acked/skipped) items.
func (t *TypedQueue) PendingCount() (int, error) {
	p, err := t.Pending()
	if err != nil {
		return 0, err
	}
	return len(p), nil
}

// QueueEventCounts is the durable event-log tally for the history-status ops
// surface: the number of enqueued (including legacy kind-less) events, terminal
// acked and skipped events ever appended, plus the folded current pending count.
// It ranges the log once and is safe for concurrent use.
type QueueEventCounts struct {
	Pending        int `json:"pending"`
	EnqueuedEvents int `json:"enqueued_events"`
	AckedEvents    int `json:"acked_events"`
	SkippedEvents  int `json:"skipped_events"`
}

// EventCounts folds the queue event log into lifecycle totals.
func (t *TypedQueue) EventCounts() (QueueEventCounts, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var c QueueEventCounts
	err := t.q.Range(func(raw json.RawMessage) error {
		var it QueueItem
		if err := json.Unmarshal(raw, &it); err != nil {
			return nil // a torn/partial tail is repaired separately by RunExecute
		}
		switch it.Kind {
		case QueueKindAcked:
			c.AckedEvents++
		case QueueKindSkipped:
			c.SkippedEvents++
		default:
			c.EnqueuedEvents++
		}
		return nil
	})
	if err != nil {
		return c, err
	}
	r, err := t.replayLocked()
	if err != nil {
		return c, err
	}
	c.Pending = len(r.pendingList())
	return c, nil
}

// DequeueBatch returns up to n pending items scheduled newest-day-first
// (stable sort from newest day to oldest). Equal days keep enqueue order.
// n <= 0 returns all. Dequeue is a read-only view: the history executor claims items by
// processing them and then calls Ack/Skip, so a crash between dequeue and ack leaves the
// item pending for the next round.
func (t *TypedQueue) DequeueBatch(n int) ([]QueueItem, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	r, err := t.replayLocked()
	if err != nil {
		return nil, err
	}
	pending := r.pendingList()
	sort.SliceStable(pending, func(i, j int) bool {
		return pending[i].Day > pending[j].Day
	})
	if n > 0 && len(pending) > n {
		pending = pending[:n]
	}
	return pending, nil
}

// EnqueueIfNew appends an enqueued event unless the same (chat, day, fingerprint) is already
// pending. It reports whether a new event was appended. The item's Kind is forced to
// enqueued and EnqueuedAt defaults to now.
func (t *TypedQueue) EnqueueIfNew(item QueueItem) (bool, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	r, err := t.replayLocked()
	if err != nil {
		return false, err
	}
	key := QueueKey(item.Chat, item.Day, item.Fingerprint)
	if _, pending := r.items[key]; pending {
		return false, nil
	}
	item.Kind = QueueKindEnqueued
	if item.EnqueuedAt == "" {
		item.EnqueuedAt = nowRFC3339Nano()
	}
	if err := t.q.Enqueue(item); err != nil {
		return false, err
	}
	r.items[key] = item
	r.order = append(r.order, key)
	r.addIndex(key, item)
	r.lines++
	t.refreshStatLocked()
	return true, nil
}

// EnqueueSuperseding enqueues item and first terminates every pending item with the same
// (Chat, Day) but a different fingerprint by appending a durable skipped event with reason
// "superseded". This keeps at most one latest pending item per (chat, day), so Shadow
// QueuePending counts align 1:1 with the latest discovered day content. It returns false
// (without writing anything) when the exact same (chat, day, fingerprint) is already
// pending; otherwise it reports whether the enqueue event was appended and how many older
// pending items were superseded. The same-day lookup uses the byChatDay index (O(1)).
func (t *TypedQueue) EnqueueSuperseding(item QueueItem) (bool, int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	r, err := t.replayLocked()
	if err != nil {
		return false, 0, err
	}
	key := QueueKey(item.Chat, item.Day, item.Fingerprint)
	if _, pending := r.items[key]; pending {
		return false, 0, nil
	}
	var old []QueueItem
	for oldKey := range r.byChatDay[chatDayKey(item.Chat, item.Day)] {
		cur, ok := r.items[oldKey]
		if !ok {
			continue
		}
		if cur.Fingerprint != item.Fingerprint {
			old = append(old, cur)
		}
	}
	for _, prev := range old {
		prevKey := QueueKey(prev.Chat, prev.Day, prev.Fingerprint)
		ev := prev
		ev.Kind = QueueKindSkipped
		ev.Reason = SkipReasonSuperseded
		ev.EventAt = nowRFC3339Nano()
		if err := t.q.Enqueue(ev); err != nil {
			return false, len(old), err
		}
		delete(r.items, prevKey)
		r.removeIndex(prevKey, prev)
		r.lines++
	}
	item.Kind = QueueKindEnqueued
	if item.EnqueuedAt == "" {
		item.EnqueuedAt = nowRFC3339Nano()
	}
	if err := t.q.Enqueue(item); err != nil {
		return false, len(old), err
	}
	r.items[key] = item
	r.order = append(r.order, key)
	r.addIndex(key, item)
	r.lines++
	t.refreshStatLocked()
	return true, len(old), nil
}

// Ack appends a durable acked event for the item's identity.
func (t *TypedQueue) Ack(item QueueItem) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.appendTerminalLocked(item, QueueKindAcked, "")
}

// Skip appends a durable skipped event with a short reason.
func (t *TypedQueue) Skip(item QueueItem, reason string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.appendTerminalLocked(item, QueueKindSkipped, reason)
}

// appendTerminalLocked appends a terminal event and folds it into the cached state.
// Callers hold t.mu.
func (t *TypedQueue) appendTerminalLocked(item QueueItem, kind, reason string) error {
	ev := item
	ev.Kind = kind
	ev.Reason = reason
	ev.EventAt = nowRFC3339Nano()
	if err := t.q.Enqueue(ev); err != nil {
		return err
	}
	if t.cache != nil {
		key := QueueKey(item.Chat, item.Day, item.Fingerprint)
		delete(t.cache.items, key)
		t.cache.removeIndex(key, item)
		t.cache.lines++
	}
	t.refreshStatLocked()
	return nil
}

// SkipPendingEra terminates every pending item with the given era using reason. It is used
// to remove current-era backlog that the history executor never consumes. Each terminal
// event is appended (never deleted), so the reason remains searchable and the item can be
// explicitly enqueued again later. The returned count is the number of items skipped
// before an append error, if any.
func (t *TypedQueue) SkipPendingEra(era, reason string) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	r, err := t.replayLocked()
	if err != nil {
		return 0, err
	}
	defer t.refreshStatLocked()
	targets := make([]QueueItem, 0)
	for _, it := range r.items {
		if it.Era == era {
			targets = append(targets, it)
		}
	}
	sort.Slice(targets, func(i, j int) bool {
		return QueueKey(targets[i].Chat, targets[i].Day, targets[i].Fingerprint) <
			QueueKey(targets[j].Chat, targets[j].Day, targets[j].Fingerprint)
	})
	at := nowRFC3339Nano()
	skipped := 0
	for _, it := range targets {
		ev := it
		ev.Kind = QueueKindSkipped
		ev.Reason = reason
		ev.EventAt = at
		if err := t.q.Enqueue(ev); err != nil {
			return skipped, err
		}
		key := QueueKey(it.Chat, it.Day, it.Fingerprint)
		delete(r.items, key)
		r.removeIndex(key, it)
		r.lines++
		skipped++
	}
	return skipped, nil
}

// CompactIfNeeded rewrites the event log when its line count exceeds the pending-set
// bound. It reports whether a rewrite ran and how many pending records it kept. Calling it
// repeatedly is cheap: one cached stat check and, when below the threshold, no rewrite.
func (t *TypedQueue) CompactIfNeeded() (bool, int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	r, err := t.replayLocked()
	if err != nil {
		return false, 0, err
	}
	limit := queueCompactBaselineLines + queueCompactPendingFactor*len(r.items)
	if r.lines <= limit {
		return false, len(r.items), nil
	}
	kept, err := t.compactLocked(r)
	return true, kept, err
}

// Compact rewrites queue.jsonl as one enqueued record per currently pending key, dropping
// all terminal events and superseded duplicates. It returns the number of pending records
// kept. The pending set is preserved exactly; the rewrite is atomic and serialized against
// every typed mutation, and the in-memory cache is rebuilt from the rewritten file.
func (t *TypedQueue) Compact() (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	r, err := t.replayLocked()
	if err != nil {
		return 0, err
	}
	return t.compactLocked(r)
}

// compactLocked implements Compact while t.mu is held and r is the current replay.
func (t *TypedQueue) compactLocked(r *queueReplay) (int, error) {
	pending := r.pendingList()
	lines := make([][]byte, 0, len(pending))
	next := &queueReplay{
		items:     map[string]QueueItem{},
		order:     make([]string, 0, len(pending)),
		byChatDay: map[string]map[string]struct{}{},
		lines:     len(pending),
	}
	for _, it := range pending {
		it.Kind = QueueKindEnqueued
		it.Reason = ""
		it.EventAt = ""
		b, err := json.Marshal(it)
		if err != nil {
			return 0, err
		}
		lines = append(lines, b)
		key := QueueKey(it.Chat, it.Day, it.Fingerprint)
		next.items[key] = it
		next.order = append(next.order, key)
		next.addIndex(key, it)
	}
	if err := rewriteJSONLAtomic(t.q.Log().Path(), lines); err != nil {
		return 0, err
	}
	t.cache = next
	t.refreshStatLocked()
	return len(lines), nil
}

func nowRFC3339Nano() string {
	return time.Now().UTC().Format(time.RFC3339Nano)
}
