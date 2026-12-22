package store

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// A daily pass is one transaction on the store. Between BeginTxn and CommitTxn nothing the pass (or anyone else)
// changes in memory reaches the disk: state.json, the epochs and dirty-recordings sidecars and the cold tier are not
// written, the Done overlay is not flushed, Items released go to a staged copy of items-v3.json and events go to a
// staged log beside events.jsonl. The commit promotes the staged Items before it writes state.json and appends the
// staged events right after it (FinishTxnEvents); an abort drops both and leaves the store poisoned: its memory is
// no longer what the disk holds, so every write stays fenced until ReloadFromDiskLocked reads the disk again.
//
// Writes fenced this way return as if they had succeeded (the caller's change stays in memory: the commit writes it,
// a reload drops it); TxnFencedWrites counts them. Code that must not lose a change checks TxnActive first and
// queues or refuses it.

const (
	txnItemsName  = "items-v3.txn.json"
	txnEventsName = "events.txn.jsonl"
)

// ErrTxnActive is returned by maintenance writes that cannot wait in memory while a daily pass is in flight.
var ErrTxnActive = errors.New("store: a daily pass is in flight; try again after it")

func (s *Store) txnItemsPath() string  { return filepath.Join(s.Dir, txnItemsName) }
func (s *Store) txnEventsPath() string { return filepath.Join(s.Dir, txnEventsName) }

// discardTxnFiles removes what a transaction that never committed left behind (a crash during a daily pass): the next
// transaction does it as it begins, so another process opening the store never touches a pass's staged files.
func discardTxnFiles(dir string) {
	_ = os.Remove(filepath.Join(dir, txnItemsName))
	_ = os.Remove(filepath.Join(dir, txnEventsName))
}

// BeginTxn starts the daily pass's transaction. Call it with the lock held, on a store that is not poisoned.
func (s *Store) BeginTxn() {
	if s == nil || s.Dir == "" || s.NoEvents {
		return
	}
	discardTxnFiles(s.Dir)
	s.txnItemsStaged.Store(false)
	s.txnEvents = true
	s.txnDone = nil
	s.txnPoisoned.Store(false)
	// Serialize activation with out-of-band ledger writers that take saveMu without the store lock, so a project
	// cache write cannot slip through the instant the transaction begins.
	s.saveMu.Lock()
	s.stagedKBCache = nil
	s.txnActive.Store(true)
	s.saveMu.Unlock()
}

// TxnActive reports whether a daily pass's transaction (or a poisoned store waiting for its reload) fences writes.
// It is safe without the lock.
func (s *Store) TxnActive() bool { return s != nil && s.txnActive.Load() }

// TxnPoisoned reports whether an aborted transaction left memory that differs from the disk. Safe without the lock.
func (s *Store) TxnPoisoned() bool { return s != nil && s.txnPoisoned.Load() }

// TxnFencedWrites counts the writes the transaction fence kept off the disk since the store opened.
func (s *Store) TxnFencedWrites() int64 {
	if s == nil {
		return 0
	}
	return s.txnFenced.Load()
}

// fenced reports (and counts) a write the transaction keeps in memory. Call it with the lock held.
func (s *Store) fenced() bool {
	if s == nil || !s.txnActive.Load() {
		return false
	}
	s.txnFenced.Add(1)
	return true
}

// TakeTxnDone returns the Done records other holders released during the transaction (they were kept, not
// flushed) and forgets them: the commit puts them back under its own acquisition. Call it with the lock held.
func (s *Store) TakeTxnDone() []*Done {
	out := s.txnDone
	s.txnDone = nil
	return out
}

// CommitTxn lifts the fence for the commit: the staged items-v3.json replaces the real one, and the next saves write
// state.json again. Events stay staged until FinishTxnEvents, called once state.json is written. Call it with the
// lock held.
func (s *Store) CommitTxn() error {
	if s == nil || !s.txnActive.Load() {
		return nil
	}
	if s.txnPoisoned.Load() {
		return errors.New("store: commit of an aborted transaction")
	}
	s.inFlightSaves.Add(1)
	defer s.inFlightSaves.Add(-1)
	if s.txnItemsStaged.Load() {
		if err := os.Rename(s.txnItemsPath(), filepath.Join(s.Dir, itemsSidecarFile)); err != nil {
			return fmt.Errorf("store: promote staged items: %w", err)
		}
		_ = SyncDir(s.Dir)
		s.txnItemsStaged.Store(false)
		s.invalidateItemsIndex()
		s.itemsSaveCount.Add(1)
	}
	s.saveMu.Lock()
	s.txnActive.Store(false)
	s.saveMu.Unlock()
	return nil
}

// FinishTxnEvents appends the transaction's staged events (and any still buffered) to events.jsonl, rotating as
// usual, and stops staging. Call it with the lock held, after the commit wrote state.json.
func (s *Store) FinishTxnEvents() error {
	if s == nil || !s.txnEvents {
		return nil
	}
	s.inFlightSaves.Add(1)
	defer s.inFlightSaves.Add(-1)
	if err := s.FlushEvents(); err != nil { // the buffered rest joins the staged log first, in order
		return err
	}
	s.txnEvents = false
	path := s.txnEventsPath()
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	br := bufio.NewReaderSize(f, eventStreamBufSize)
	var chunk []entry.Event
	flush := func() error {
		if len(chunk) == 0 {
			return nil
		}
		err := s.writeEventsChunk(chunk, true)
		chunk = nil
		return err
	}
	for {
		line, rerr := ReadLineBounded(br, EventMaxLineBytes)
		if len(line) > 0 {
			var ev entry.Event
			if json.Unmarshal(line, &ev) == nil {
				chunk = append(chunk, ev)
			}
			if len(chunk) >= eventBatchFlushChunk {
				if err := flush(); err != nil {
					f.Close()
					return err
				}
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			f.Close()
			return rerr
		}
	}
	f.Close()
	if err := flush(); err != nil {
		return err
	}
	return os.Remove(path)
}

// writeTxnEventsLocked appends events to the staged log (no rotation: events.jsonl is not touched).
func (s *Store) writeTxnEventsLocked(evs []entry.Event) error {
	f, err := os.OpenFile(s.txnEventsPath(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	bw := bufio.NewWriterSize(f, eventStreamBufSize)
	enc := json.NewEncoder(bw)
	enc.SetEscapeHTML(false)
	for _, ev := range evs {
		if err := enc.Encode(ev); err != nil {
			f.Close()
			return err
		}
	}
	if err := bw.Flush(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// AbortTxn drops what the transaction staged (events, Items, Done records) and leaves the store poisoned: writes
// stay fenced until ReloadFromDiskLocked. Call it with the lock held.
func (s *Store) AbortTxn() {
	if s == nil || (!s.txnActive.Load() && !s.txnEvents) {
		return
	}
	s.DiscardEventBatch()
	s.DiscardDirtyItems()
	s.DiscardDirtyDone()
	s.txnDone = nil
	s.txnPoisoned.Store(true)
	s.saveMu.Lock()
	s.stagedKBCache = nil
	s.txnActive.Store(true)
	s.saveMu.Unlock()
}

// DiscardEventBatch drops the buffered events and the transaction's staged log without writing them.
// Call it with the lock held.
func (s *Store) DiscardEventBatch() {
	if s == nil {
		return
	}
	s.evBatch = nil
	s.evBatchWritten = 0
	s.txnEvents = false
	if s.Dir != "" {
		_ = os.Remove(s.txnEventsPath())
	}
}

// DiscardDirtyItems drops the transaction's staged items-v3.json and the Items held in memory, so the next
// acquisition reads the committed sidecar again. Call it with the lock held.
func (s *Store) DiscardDirtyItems() {
	if s == nil {
		return
	}
	if s.txnItemsStaged.Load() {
		_ = os.Remove(s.txnItemsPath())
		s.txnItemsStaged.Store(false)
		s.invalidateItemsIndex()
	}
	if s.S != nil && s.itemsRefs == 0 && s.HasItemsSidecar() {
		s.S.Items = map[string]*Item{}
	}
}

// ReloadFromDiskLocked replaces the store's memory with what the disk holds, the way Open reads it, and lifts the
// fence. An aborted daily pass calls it so a pass run again in the same process starts from the committed state.
// The old state is let go before the new one is read, so the two are never both held. Long-lived parts that are
// not the state (the LiveDelta log, fast-seen, the quote sidecar handle, counters and hooks) stay. Call it with the
// lock held and no Done, Items or cold-tier acquisition outstanding.
func (s *Store) ReloadFromDiskLocked() error {
	if s == nil || s.Dir == "" {
		return nil
	}
	if ledgerRefs := s.totalLedgerRefs(); s.doneRefs > 0 || s.itemsRefs > 0 || s.coldRefs > 0 || s.evBatchDepth > 0 || ledgerRefs > 0 {
		return fmt.Errorf("store: reload with acquisitions outstanding (done=%d items=%d cold=%d events=%d ledgers=%d)",
			s.doneRefs, s.itemsRefs, s.coldRefs, s.evBatchDepth, ledgerRefs)
	}
	s.DiscardEventBatch()
	s.DiscardDirtyItems()
	s.txnDone = nil
	// The stopped pass's state goes first so the old and the new are not held at once; a read that fails leaves an
	// empty state in its place (never nil) and the store still poisoned and fenced: nothing is saved from it, and
	// the next holder of the run lock reads again.
	s.S = nil
	fresh := &Store{Dir: s.Dir, Now: s.Now, fastSeen: s.fastSeen, openOpts: s.openOpts}
	failed := func(err error) error {
		empty := &State{Version: Version}
		now := time.Now
		if s.Now != nil {
			now = s.Now
		}
		empty.init(now())
		s.S = empty
		return err
	}
	s.recMu.Lock()
	var preLoadMarkSeq map[string]uint64
	if len(s.recMarkSeq) > 0 {
		preLoadMarkSeq = maps.Clone(s.recMarkSeq)
	}
	s.recMu.Unlock()
	if err := fresh.loadStateLocked(); err != nil {
		return failed(err)
	}
	if err := fresh.openColdTier(); err != nil {
		return failed(err)
	}
	if fresh.cold == nil {
		fresh.coldLoaded = true
	}
	fresh.replayHistoryStageLocked()
	fresh.S.quotes = s.quoteSidecar
	s.S = fresh.S
	if s.publishedGen > 0 {
		// The state read is shared with no snapshot yet: its domains may be changed in place until the next
		// publish (as after Replace).
		s.publishedGen++
		next := s.publishedGen + 1
		s.graphGen, s.contactsGen, s.proposalsGen, s.itemsGen = next, next, next, next
		s.evLazyGen, s.msLazyGen, s.coldLazyGen = next, next, next
	}
	s.cold, s.coldLoaded, s.coldFlattened, s.coldDirty, s.coldErr = fresh.cold, fresh.coldLoaded, fresh.coldFlattened, nil, nil
	s.histStageMu.Lock()
	s.histStageSize, s.histStageBase = fresh.histStageSize, fresh.histStageBase
	s.histStageMu.Unlock()
	s.saveMu.Lock()
	if s.split != nil {
		if s.split.hot != nil {
			_ = s.split.hot.Close()
		}
		if s.split.ms != nil {
			_ = s.split.ms.Close()
		}
	}
	s.split = fresh.split
	s.splitOn.Store(fresh.split != nil)
	if fresh.saveSeq > s.saveSeq {
		s.saveSeq = fresh.saveSeq
	}
	s.stagedKBCache = nil
	s.txnActive.Store(false)
	s.saveMu.Unlock()
	s.pendingDehydrateEntries = nil
	s.hydrateErr = nil
	s.ledgerMu.Lock()
	s.ledgerSlots = fresh.ledgerSlots
	s.ledgerMu.Unlock()
	s.recMu.Lock()
	s.recBase, s.recSHA, s.recInUse = maps.Clone(s.S.DirtyRecordings), fresh.recSHA, fresh.recInUse
	s.recBaseSeq = s.lastSavedSeq
	s.recClearedSeq = nil
	for k := range s.recExtra {
		if preSeq, ok := preLoadMarkSeq[k]; ok && s.recMarkSeq[k] <= preSeq {
			if _, merged := s.S.DirtyRecordings[k]; merged {
				delete(s.recExtra, k)
			}
		}
	}
	s.recMu.Unlock()
	s.doneMu.Lock()
	s.doneIdx, s.doneDirty = nil, map[string]struct{}{}
	s.doneMu.Unlock()
	s.invalidateItemsIndex()
	s.txnEvents = false
	s.txnPoisoned.Store(false)
	s.txnReloads.Add(1)
	return nil
}

// TxnReloads counts ReloadFromDiskLocked calls since the store opened.
func (s *Store) TxnReloads() int64 {
	if s == nil {
		return 0
	}
	return s.txnReloads.Load()
}
