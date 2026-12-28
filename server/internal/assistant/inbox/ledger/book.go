package ledger

import (
	"bytes"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/feed"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	KeepDone    = 3 * 24 * time.Hour // done items are the list's (for undo) this long, the newest ListDone of them
	ForgetAfter = 8 * 24 * time.Hour // and are held in memory (so old unread messages don't come back) this long
	// ListDone: of those, a list carries the newest this many; Done pages the rest from the history.
	ListDone = 200
	// KeepHistory: done items stay in the database this long; PurgeEvery is how often those past it are deleted.
	KeepHistory = 90 * 24 * time.Hour
	PurgeEvery  = time.Hour
)

// Book holds the Inbox's items and everything that decides what of them is kept: the lock, the load, the order of the
// saves, the undo of a write that failed, the filings under way, the running round and the user's rules.
//
// Its locks, outermost first: rounds, saves, the store's transaction, the items (mu). The rules' locks are outside
// saves, and loadMu is outside the rules' and the items'. Under mu nothing waits, reads or writes a store.
type Book struct {
	core   Core
	flows  Flows
	after  After
	stops  *inboxautoagent.HardBrakeQueue // conversations a filing stops; its own lock is inside mu
	titles Titles                         // under mu

	loadMu sync.Mutex  // one load at a time
	loaded atomic.Bool // what the store keeps was read: until then nothing is taken or written
	saving sync.Mutex  // snapshots and writes in the same order

	mu         itemLock
	items      map[string]*record.InboxItem
	mark       map[string]uint64  // bumped on each change of an id: a rollback's identity check
	filing     map[string]*Filing // pending filing ownership, independent of an unrelated change
	cardFiling feed.FilingTracker // last committed effective filing time per item
	closing    inboxreconcile.Closures[*record.InboxItem]
	acting     map[string]bool // items whose accepted action is being started
	purgedAt   time.Time       // the last purge of the history
	listMemo   inboxview.ListMemo[record.InboxItem]
	batch      *Round // while a collection runs

	running sync.Mutex // one collection applied at a time; guards epoch and seq
	epoch   string     // the hub's run and its last round applied
	seq     uint64

	mutesMu    sync.Mutex // one read-change-save of the kept mutes at a time
	mutes      []InboxMute
	policiesMu sync.Mutex // one read-change-save of the kept policies at a time
	policies   []InboxPolicy
	extRuleVis inboxcontext.RuleVisSnapshot

	snapshots inboxview.Snapshots // the lists answered with a cursor; it has its own lock

	countMu  sync.Mutex
	counting counting
}

// itemLock is the items' lock. It knows when it is held, so that Held hands out the items only then.
type itemLock struct {
	sync.Mutex
	held bool
}

func (l *itemLock) Lock() {
	l.Mutex.Lock()
	l.held = true
}

func (l *itemLock) TryLock() bool {
	if !l.Mutex.TryLock() {
		return false
	}
	l.held = true
	return true
}

func (l *itemLock) Unlock() {
	l.held = false
	l.Mutex.Unlock()
}

// New is an empty book. Nothing is read until ready.
func New(core Core, flows Flows, after After, stops *inboxautoagent.HardBrakeQueue, titles Titles) *Book {
	return &Book{core: core, flows: flows, after: after, stops: stops, titles: titles, items: map[string]*record.InboxItem{},
		mark: map[string]uint64{}, filing: map[string]*Filing{}, acting: map[string]bool{}}
}

// UserLang is the user's language for what the Inbox writes for people.
func (b *Book) UserLang() i18n.Lang { return b.core.Lang() }

// Publish is the sole entry that installs or replaces an item in b.items under b.mu.
// Mutations invalidate both the row bytes and the ordered list memo.
func (b *Book) Publish(id string, it *record.InboxItem) {
	if prev := b.items[id]; prev != nil && prev != it {
		b.closing.Finish(prev, false, nil)
	}
	b.items[id] = it
	b.Relist(id)
}

// Unpublish removes a newly staged item whose initial persistence failed, under b.mu.
func (b *Book) Unpublish(id string) {
	delete(b.items, id)
	b.Relist(id)
}

// drop forgets an item, under b.mu, with what the flows keep of it: they would otherwise keep it for the life of the
// hub. A flow holding or waiting for a lock of the item finds it gone and stops.
func (b *Book) Drop(id string) {
	b.closing.Finish(b.items[id], false, nil)
	b.Unpublish(id)
	delete(b.filing, id)
	delete(b.acting, id)
	b.flows.Forgotten(id)
	b.cardFiling.Forget(id)
}

func (b *Book) cardFilingInfoLocked(saved map[string]*record.InboxItem, failed map[string]bool) func(string) (*time.Time, string, bool, []string, bool) {
	return func(id string) (*time.Time, string, bool, []string, bool) {
		it := saved[id]
		if it == nil || failed[id] {
			if it = b.items[id]; it != nil {
				it, _ = b.filingSnapshot(it, nil)
			}
		}
		if it == nil {
			return nil, "", false, nil, false
		}
		sent := it.DoneAt != nil && it.DoneBy == "replied" && it.HasChainEventAt(record.ChainSent, *it.DoneAt)
		members := make([]string, len(it.MergedFrom))
		for i, ref := range it.MergedFrom {
			members[i] = ref.ID
		}
		return it.DoneAt, it.MergedInto, sent, members, true
	}
}

func (b *Book) ObserveCardFiling(it *record.InboxItem) {
	b.cardFiling.ObserveItem(it.ID, b.cardFilingInfoLocked(nil, nil))
}

func (b *Book) seedCardFiling(it *record.InboxItem) {
	b.cardFiling.SeedItem(it.ID, b.cardFilingInfoLocked(nil, nil))
}

func (b *Book) commitCardFilingLocked(ids []string, saved map[string]*record.InboxItem, failed map[string]bool) feed.FilingUpdate {
	return b.cardFiling.CommitBatch(ids, failed, b.cardFilingInfoLocked(saved, failed))
}

// touched stamps a new per-id mutation generation under b.mu: a rollback checks its stamp to tell its own write
// apart from a concurrent same-valued one (two reopens, two unlinks), which value equality cannot. The item changed,
// so the list encodes it again.
func (b *Book) Touched(id string) uint64 {
	b.Relist(id)
	b.mark[id]++
	return b.mark[id]
}

// IsCurrent reports whether it is still the live item pointer stored under its id, under b.mu.
func (b *Book) IsCurrent(it *record.InboxItem) bool { return it != nil && b.items[it.ID] == it }

// MarkOf returns the current mutation generation of id, under b.mu.
func (b *Book) MarkOf(id string) uint64 { return b.mark[id] }

// SameMark reports whether it is still live and no mutation generation superseded gen, under b.mu.
func (b *Book) SameMark(it *record.InboxItem, gen uint64) bool {
	return b.IsCurrent(it) && b.mark[it.ID] == gen
}

// TouchIfCurrent stamps a new generation when it is still live, under b.mu.
func (b *Book) TouchIfCurrent(it *record.InboxItem) (uint64, bool) {
	if !b.IsCurrent(it) {
		return 0, false
	}
	return b.Touched(it.ID), true
}

// HoldsState reports whether it still matches the exact pointer, generation and serialized state left by a write.
func (b *Book) HoldsState(it *record.InboxItem, gen uint64, applied []byte) bool {
	return b.SameMark(it, gen) && bytes.Equal(record.StateOf(it), applied)
}

// Mutate applies mutate to item id under b.mu and settles an Write for conditional rollback on store failure.
func (b *Book) Mutate(id string, mutate func(*record.InboxItem) error) (*Write, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it, ok := b.items[id]
	if !ok {
		return nil, ErrNoItem
	}
	w := BeginWrite(it)
	if err := mutate(it); err != nil {
		b.Restore(w)
		return nil, err
	}
	b.Settle(w)
	return w, nil
}

// Threads is the items (and the running round's) by thread, for a collection that looks up one thread per
// thing: OpenFor on each scanned the whole inbox, a week of chats for each of a source's few hundred unread ones.
// key is the item's thread among the ones looked up, false for an item of another source; in, when set, says whether
// key(it) is thread, ok, without making the key (OpenFor asks it of each item filed under a thread). Under b.mu.
type Threads struct {
	key func(*record.InboxItem) (string, bool)
	in  func(it *record.InboxItem, thread string) bool
	by  map[string][]*record.InboxItem
}

// NewThreads is an index with nothing filed yet; in is optional.
func NewThreads(key func(*record.InboxItem) (string, bool), in func(it *record.InboxItem, thread string) bool) *Threads {
	return &Threads{key: key, in: in, by: map[string][]*record.InboxItem{}}
}

// threads files every item by key.
func (b *Book) Threads(key func(*record.InboxItem) (string, bool), in func(it *record.InboxItem, thread string) bool) *Threads {
	x := NewThreads(key, in)
	b.Each(x.File)
	return x
}

// file files an item threads meets: each comes once, so it is not looked for first, as note does.
func (x *Threads) File(it *record.InboxItem) {
	if k, ok := x.key(it); ok {
		x.by[k] = append(x.by[k], it)
	}
}

// note files it under its thread: an item added, or one whose thread may have changed. An entry under a thread it
// has left is skipped by the lookups.
func (x *Threads) Note(it *record.InboxItem) {
	if k, ok := x.key(it); ok && !slices.Contains(x.by[k], it) {
		x.by[k] = append(x.by[k], it)
	}
}

// OpenFor finds the open item of a thread (one this round started too); done is the newest done one. A thread can
// have two open items (an older one moved back after a newer one started): the newest gathers what comes next, the
// same one every collection, so the older one does not become a copy of it (#3796).
func (x *Threads) OpenFor(thread string) (open, done *record.InboxItem) {
	for _, it := range x.by[thread] {
		if !x.under(it, thread) {
			continue
		}
		if it.DoneAt == nil { // a member of a merged row is collected into as any open row
			if open == nil || NewerItem(it, open) {
				open = it
			}
		} else if done == nil || NewerItem(it, done) {
			done = it
		}
	}
	return open, done
}

// others are a thread's items besides it.
func (x *Threads) Others(thread string, it *record.InboxItem) (out []*record.InboxItem) {
	for _, o := range x.by[thread] {
		if o != it && x.under(o, thread) {
			out = append(out, o)
		}
	}
	return out
}

// under says whether it is still filed under thread: its thread may have changed since it was.
func (x *Threads) under(it *record.InboxItem, thread string) bool {
	if x.in != nil {
		return x.in(it, thread)
	}
	k, ok := x.key(it)
	return ok && k == thread
}

// NewerItem: a holds a later move than b (by its time, then its id, so a tie picks the same one every time).
func NewerItem(a, b *record.InboxItem) bool {
	if !a.UpdatedAt.Equal(b.UpdatedAt) {
		return a.UpdatedAt.After(b.UpdatedAt)
	}
	return a.ID > b.ID
}

// each calls f for every item, and every item the running round started, under b.mu.
func (b *Book) Each(f func(*record.InboxItem)) {
	for _, it := range b.items {
		f(it)
	}
	if b.batch != nil {
		for _, it := range b.batch.items {
			f(it)
		}
	}
}

// has says whether an item (or one the running round started) has id, under b.mu.
func (b *Book) Has(id string) bool {
	_, ok := b.items[id]
	return ok || b.batch.started(id)
}

func (b *Book) SnapshotItemListed(id string) (record.InboxItem, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if it := b.items[id]; it != nil {
		return it.Listed(), true
	}
	return record.InboxItem{}, false
}

// Judge asks judge about the live item (nil: none is held under id) under the lock: a flow's read-only verdict, with
// the item as listed.
func (b *Book) Judge(id string, judge func(*record.InboxItem) error) (record.InboxItem, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.items[id]
	var out record.InboxItem
	err := judge(it)
	if it != nil {
		out = it.Listed()
	}
	return out, err
}

func (b *Book) SnapshotListedOf(it *record.InboxItem) record.InboxItem {
	b.mu.Lock()
	defer b.mu.Unlock()
	if cur := b.items[it.ID]; cur != nil {
		return cur.Listed()
	}
	return it.Listed()
}

func (b *Book) SnapshotListedLocked(id string, now time.Time) (record.InboxItem, bool) {
	it, ok := b.items[id]
	if !ok || it.DoneAt != nil && it.DoneAt.Before(now.Add(-KeepDone)) {
		return record.InboxItem{}, false
	}
	return it.Listed(), true
}

func (b *Book) SnapshotShownLocked(id string) (record.InboxItem, bool) {
	it, ok := b.items[id]
	if !ok {
		return record.InboxItem{}, false
	}
	if it.MergedInto != "" {
		if sv := b.items[it.MergedInto]; sv != nil {
			it = sv
		}
	}
	return it.Shown(), true
}

// relist drops the kept bytes of an item that changed: the list encodes it again. Under b.mu.
func (b *Book) Relist(id string) { b.listMemo.Forget(id) }

// ForgetListed drops the kept bytes of the items changed, under b.mu.
func (b *Book) ForgetListed(changed []*record.InboxItem) {
	for _, it := range changed {
		b.Relist(it.ID)
	}
}

// ListedDoneCut is where a list of all (connectors' items too) or not cuts the done items within cutoff. Under b.mu.
func (b *Book) ListedDoneCut(cutoff time.Time, all bool) inboxview.DoneCut {
	return inboxview.ComputeDoneCut(b.items, cutoff, all, ListDone, func(it *record.InboxItem) (string, *time.Time, bool) {
		return it.ID, it.DoneAt, it.Connector != nil
	})
}

// answered is the lists answered with a cursor, for the next question that names one.
func (b *Book) Answered() *inboxview.Snapshots { return &b.snapshots }

// ChainAdd appends an entry stamped with the next id, keeping the newest record.ChainMax. An item from before chains
// (none yet, but messages and a tier) gets its two synthesized entries first, so they don't vanish. The item changed,
// so the list encodes it again: many changes put an entry here and make a call before they save, or never save (a
// reply kept open). Under b.mu.
func (b *Book) ChainAdd(it *record.InboxItem, e record.InboxChainEntry) {
	b.Relist(it.ID)
	if len(it.Chain) == 0 && e.Kind != record.ChainReceived {
		it.Chain = record.SynthesizedChain(b.UserLang(), it)
		it.ChainSeq = len(it.Chain)
	}
	if e.At.IsZero() {
		e.At = b.core.Now().UTC()
	}
	it.ChainSeq++
	e.ID = "c" + strconv.Itoa(it.ChainSeq)
	it.Chain = append(it.Chain, e)
	it.Chain = inboxcontext.TrimChain(it.Chain, record.ChainMax, func(e record.InboxChainEntry) string { return e.Kind }, record.ChainConfirmed, record.ChainRejected, record.ChainInstructed)
}

// file files an item (done_by by) and records it on the chain. Under b.mu.
func (b *Book) File(it *record.InboxItem, at time.Time, by string) {
	it.Done(at, by)
	if key := inboxcontext.DoneChainKey(by, record.DoneByManager, record.NowDoneAgedOut, record.NowDoneSuperseded); key != "" {
		b.ChainAdd(it, record.InboxChainEntry{Kind: record.ChainDone, At: at.UTC(), Text: i18n.T(b.UserLang(), "assistant-inbox_chain."+key), By: by})
	}
}

// NormalizeHandoff gives an item's hand-off the title its conversation has now; under b.mu. It says whether that
// changed anything.
func (b *Book) NormalizeHandoff(it *record.InboxItem) bool {
	return it != nil && it.Suggestion != nil && b.titles.NormalizeTitle(it.Suggestion.Kind, it.Suggestion.MachineID, it.Suggestion.SessionID, &it.Suggestion.TargetTitle)
}

// RetitleHandoffs takes where the main conversations are now and puts their titles right on the items.
func (b *Book) RetitleHandoffs(roots [][2]string, logical []db.LogicalConversation, logicalOK bool, sameMachine func(a, b string) bool) {
	lang := b.UserLang()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.titles.Update(roots, logical, logicalOK, lang, sameMachine) {
		for _, it := range b.items {
			if b.NormalizeHandoff(it) {
				b.Relist(it.ID)
			}
		}
	}
}

// counting is TellNeedsYou's state, under countMu: a teller runs (telling), and the inbox changed since it last
// counted (again).
type counting struct{ telling, again bool }

// TellNeedsYou has the after-commit side count the items that need the user and tell the number: after every change,
// once what is stored was first read, and after each handshake. Nothing is told while the stored items are unread.
//
// It never waits for the hub: one teller at a time counts and tells on its own goroutine, and a change that comes
// while it does is counted and told by it afterwards. So a save's tail is not held up by a connection that stalls,
// the counts reach the hub in the order they were counted, and the last one told is of the inbox as it is.
func (b *Book) TellNeedsYou() {
	if !b.loaded.Load() {
		return
	}
	b.countMu.Lock()
	if b.counting.telling {
		b.counting.again = true
		b.countMu.Unlock()
		return
	}
	b.counting.telling = true
	b.countMu.Unlock()
	counter := b.after.Counter()
	go func() {
		for {
			counter.Tell()
			b.countMu.Lock()
			if !b.counting.again {
				b.counting.telling = false
				b.countMu.Unlock()
				return
			}
			b.counting.again = false
			b.countMu.Unlock()
			counter = b.after.Counter()
		}
	}()
}
