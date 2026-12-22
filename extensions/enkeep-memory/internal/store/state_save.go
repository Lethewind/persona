package store

// Short-lock saves.
//
// A save is two steps. Under the store's lock, prepareSaveLocked flushes what must precede state.json (events, the
// quotes and items sidecars, fast-seen cursors) and takes a snapshot of what state.json will hold, numbered by
// saveSeq. Writing the snapshot (the evidence and ledger sidecars of the split layout, then state.json) happens under
// saveMu, which serializes writers and drops a snapshot older than the one already on disk. Save writes its snapshot
// before it returns, still under the store's lock, exactly as before; a detached save (PrepareDetachedSave) takes a
// copy-on-write snapshot in milliseconds and writes it after the caller released the lock, so readers and kb.changed
// are not held up by a large write.

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// SaveSnapshot is one state save: what state.json (and, in the split layout, the sidecars) will hold.
type SaveSnapshot struct {
	st             *Store
	seq            uint64
	now            time.Time
	split          *splitRuntime
	core           *State // in-lock saves: the state.json view (tiered Done/Items and, when split, the ledger cleared)
	head           []byte // detached saves: the encoded fields before "entries" (starting with '{')
	tail           []byte // detached saves: the encoded fields after "entries"
	entries        map[string]*entry.Entry
	evLazy         map[string]lazyEvidenceMeta // entries whose complete evidence stays on disk in the sidecar
	msLazy         map[string]msLazyMeta       // entries whose MemberSummary stays on disk in member-summary sidecar
	coldLazy       map[string]coldLazyMeta     // entries whose serve-slimmed cold fields stay on disk in hot-entries sidecar
	ledger         *State                      // split: the loaded ledger domains to write
	loadedLedgers  map[string]bool             // split: ledger sidecar files loaded in memory for this snapshot
	ledgerDirtySeq map[LedgerDomain]uint64     // split: per-domain dirtySeq captured at prepareSaveLocked
	base           int                         // the in-memory MinReaderVersion (a split core records it in its mark)
	dirtyBase      map[string]string           // State.DirtyRecordings as of the snapshot
	recSnapMarkSeq map[string]uint64           // per-ID recMarkSeq at prepareSaveLocked, for safe recExtra eviction
	recClearedSeq  map[string]uint64           // per-ID mark seqs cleared by ClearDirtyRecordingsLocked before this save
	hasDone        bool
	detached       bool   // true when written after releasing Store.mu
	stagedOff      int64  // history staging log bytes the snapshot covers
	frozen         uint64 // published copy-on-write generation: entries at or below it are not changed in place
	written        bool
	committed      bool // true only when this snapshot actually wrote sidecars + state.json (not superseded)
}

func (s *Store) nowTime() time.Time {
	if s != nil && s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// prepareSaveLocked runs the steps that must precede state.json and snapshots the state. With detach the snapshot
// does not share anything the store may change after the lock is released: the entries map is copied (the entries
// themselves are frozen by advancing the copy-on-write generation) and every other field is encoded now. Call it
// with the store's lock held.
func (s *Store) prepareSaveLocked(detach bool) (*SaveSnapshot, error) {
	if s.hydrateErr != nil {
		return nil, fmt.Errorf("store: save blocked after entry hydration failure: %w", s.hydrateErr)
	}
	s.reconcileDirtyColdClaimsLocked()
	if err := s.FlushEvents(); err != nil {
		return nil, err
	}
	hasDone := s.HasDoneIndex()
	hasItems := s.HasItemsSidecar()
	if s.HasQuoteSidecar() {
		if err := s.externalizeInlineQuotesLocked(); err != nil {
			return nil, err
		}
	}
	if hasItems {
		if err := s.saveItemsSidecarIfLoaded(); err != nil {
			return nil, err
		}
	}
	if s.BeforeStateWriteHook != nil {
		if err := s.BeforeStateWriteHook(); err != nil {
			return nil, err
		}
	}
	s.syncFastSeenBeforeSaveLocked()
	s.saveSeq++
	var recSnapMarkSeq, recClearedSeq map[string]uint64
	s.recMu.Lock()
	if len(s.recMarkSeq) > 0 {
		recSnapMarkSeq = maps.Clone(s.recMarkSeq)
	}
	if len(s.recClearedSeq) > 0 {
		recClearedSeq = maps.Clone(s.recClearedSeq)
	}
	s.recMu.Unlock()
	p := &SaveSnapshot{
		st:             s,
		seq:            s.saveSeq,
		now:            s.nowTime(),
		split:          s.split,
		base:           s.S.MinReaderVersion,
		dirtyBase:      maps.Clone(s.S.DirtyRecordings),
		recSnapMarkSeq: recSnapMarkSeq,
		recClearedSeq:  recClearedSeq,
		hasDone:        hasDone,
		detached:       detach,
		stagedOff:      s.historyStageOffset(),
		entries:        s.S.Entries,
		evLazy:         s.S.evLazy,
		msLazy:         s.S.msLazy,
		coldLazy:       s.S.coldLazy,
		frozen:         s.publishedGen,
	}
	if p.dirtyBase == nil {
		p.dirtyBase = map[string]string{}
	}
	// Never re-inline tiered Done or v3 Items back into state.json; keep in-memory maps intact for active callers.
	cp := *s.S
	if hasDone {
		cp.Done = nil
	}
	if hasItems {
		cp.Items = nil
	}
	if p.split != nil {
		loaded := make(map[string]bool, len(ledgerDomains))
		dirtySeqs := make(map[LedgerDomain]uint64, len(allLazyLedgerDomains))
		s.ledgerMu.Lock()
		for _, d := range ledgerDomains {
			if dom, ok := canonicalLedgerDomain(d.file); ok && s.openOpts.LazyLedgers && s.ledgerSlots != nil {
				if slot := s.ledgerSlots[dom]; slot != nil {
					if slot.loaded {
						loaded[d.file] = true
						dirtySeqs[dom] = slot.dirtySeq
					}
					continue
				}
			}
			loaded[d.file] = true
		}
		s.ledgerMu.Unlock()
		p.loadedLedgers = loaded
		p.ledgerDirtySeq = dirtySeqs
		if detach {
			p.ledger = cloneLedgerStateFiltered(s.S, loaded)
		} else {
			p.ledger = shareLedgerStateFiltered(s.S, loaded)
		}
		clearLedgerFields(&cp)
		cp.Entries = nil // v5 split core externalizes hot entries and member summaries under entries/
		cp.MinReaderVersion = SplitReaderVersion
	}
	if !detach {
		p.core = &cp
		return p, nil
	}
	// Freeze the entries and the graph the snapshot shares: MutateEntry and MutateGraph clone them from now on.
	s.publishedGen++
	p.frozen = s.publishedGen
	if s.S.Graph != nil {
		s.S.Graph.SealSnapshot()
	}
	p.entries = maps.Clone(s.S.Entries)
	head, tail, err := encodeStateParts(&cp, p.split != nil)
	if err != nil {
		return nil, err
	}
	p.head, p.tail = head, tail
	return p, nil
}

// encodeStateParts encodes the fields of s before and after "entries" (split: as a split core).
func encodeStateParts(s *State, split bool) ([]byte, []byte, error) {
	var hb, tb bytes.Buffer
	bw := bufio.NewWriter(&hb)
	e := newStreamEncoder(bw)
	comma := false
	if err := bw.WriteByte('{'); err != nil {
		return nil, nil, err
	}
	if err := encodeStateHead(e, &comma, s, split); err != nil {
		return nil, nil, err
	}
	if err := bw.Flush(); err != nil {
		return nil, nil, err
	}
	bw.Reset(&tb)
	if err := encodeStateTail(e, &comma, s); err != nil {
		return nil, nil, err
	}
	if err := bw.Flush(); err != nil {
		return nil, nil, err
	}
	return hb.Bytes(), tb.Bytes(), nil
}

// writeSnapshotSaveMuLocked writes p: the split sidecars first (so a state.json never names evidence or ledger
// content that is not on disk), then state.json. A snapshot older than the newest one written is dropped. Call it
// with saveMu held.
func (s *Store) writeSnapshotSaveMuLocked(p *SaveSnapshot) error {
	if p == nil || p.written {
		return nil
	}
	if p.seq <= s.lastSavedSeq || p.split != s.split {
		p.written = true // superseded by a newer save (or by a migration or rehydration)
		return nil
	}
	if s.SaveWriteHook != nil {
		s.SaveWriteHook()
	}
	var (
		mark                 *splitCoreMark
		crossVersion         bool
		prevManBackedUp      bool
		prevMan              *SplitManifest
		prevManPath          = filepath.Join(s.Dir, splitPrevManifestName)
		crossRecSeqBefore    uint64
		rollbackCrossVersion func(removeUncommitted bool)
	)
	if p.split != nil {
		if p.split.man != nil {
			manCopy := *p.split.man
			prevMan = &manCopy
		}
		if p.split.man != nil && p.split.man.MinReaderVersion != SplitReaderVersion {
			crossVersion = true
			prevSums := maps.Clone(p.split.sums)
			prevSizes := maps.Clone(p.split.sizes)
			prevFiles := maps.Clone(p.split.files)
			prevDomainSeq := maps.Clone(p.split.domainSeq)
			prevReportSums := maps.Clone(p.split.reportSums)
			prevInlineRuns := maps.Clone(p.split.inlineRunReports)
			prevGraphPtr, prevGraphRev := p.split.graphPtr, p.split.graphRev
			prevEvScrubDone := p.split.evScrubDone
			prevEv := p.split.ev
			prevEvGen := 0
			if prevEv != nil {
				prevEvGen = prevEv.gen
			}
			prevHot := p.split.hot
			prevMS := p.split.ms
			var createdV4Files []string
			if prevMan.MinReaderVersion == SplitV3ReaderVersion {
				for _, rel := range []string{LedgerRejectionsFile, LedgerProposalsFile, LedgerDigestsFile, LedgerTelemetryFile} {
					if _, err := os.Stat(splitPath(s.Dir, rel)); errors.Is(err, os.ErrNotExist) {
						createdV4Files = append(createdV4Files, rel)
					}
				}
			}
			_, crossRecSeqBefore = s.dirtyRecordingsUnionWithSeq()
			upgradeStaged := map[string]string{}
			pendingMan := filepath.Join(s.Dir, splitPendingManifestName)
			if prevEv != nil && prevEv.gen > 0 {
				p.split.ev = prevEv.cloneForUpgrade()
			}
			p.split.hot = newHotEntriesSidecar(s.Dir)
			p.split.ms = newMemberSummarySidecar(s.Dir)
			rollbackCrossVersion = func(removeUncommitted bool) {
				_ = os.Remove(pendingMan)
				for _, staged := range upgradeStaged {
					_ = os.Remove(staged)
				}
				if removeUncommitted {
					if p.split.hot != nil && p.split.hot != prevHot {
						_ = p.split.hot.Close()
					}
					if p.split.ms != nil && p.split.ms != prevMS {
						_ = p.split.ms.Close()
					}
					_ = os.RemoveAll(filepath.Join(s.Dir, EntriesDirName))
					for _, rel := range createdV4Files {
						_ = os.Remove(splitPath(s.Dir, rel))
					}
					if p.split.ev != nil && p.split.ev.gen > prevEvGen {
						_ = os.Remove(evidenceGenPath(s.Dir, p.split.ev.gen))
						_ = os.Remove(evidenceIdxPath(s.Dir, p.split.ev.gen))
					}
				}
				p.split.man = prevMan
				p.split.ev = prevEv
				p.split.evScrubDone = prevEvScrubDone
				p.split.hot = prevHot
				p.split.ms = prevMS
				p.split.sums = prevSums
				p.split.sizes = prevSizes
				p.split.files = prevFiles
				p.split.domainSeq = prevDomainSeq
				p.split.reportSums = prevReportSums
				p.split.inlineRunReports = prevInlineRuns
				p.split.graphPtr = prevGraphPtr
				p.split.graphRev = prevGraphRev
			}
			if _, err := p.split.writeSidecarsToManifestCtx(nil, p, false, pendingMan, upgradeStaged); err != nil {
				rollbackCrossVersion(true)
				return err
			}
			if err := backupSplitPrevManifest(s.Dir); err != nil {
				rollbackCrossVersion(true)
				return fmt.Errorf("state split: backup previous manifest: %w", err)
			}
			if err := backupSplitPrevFiles(s.Dir, upgradeStaged); err != nil {
				_ = os.Remove(prevManPath)
				rollbackCrossVersion(true)
				return fmt.Errorf("state split: backup previous sidecars: %w", err)
			}
			dirtyRowUpdated, err := s.swapUpgradeStagedFiles(p.split, p, upgradeStaged, crossRecSeqBefore)
			if err != nil {
				_ = s.restoreSplitPrevFilesRecSafe(crossRecSeqBefore)
				_ = os.Remove(prevManPath)
				rollbackCrossVersion(true)
				return err
			}
			if dirtyRowUpdated {
				if err := p.split.writeManifestLedgerRowUpdatePath(p.now, p.split.man.Seq, LedgerDirtyRecordingsFile, p.split.files[LedgerDirtyRecordingsFile], pendingMan); err != nil {
					_ = s.restoreSplitPrevFilesRecSafe(crossRecSeqBefore)
					_ = os.Remove(prevManPath)
					rollbackCrossVersion(true)
					return fmt.Errorf("state split: refresh pending manifest: %w", err)
				}
			}
			if err := os.Rename(pendingMan, filepath.Join(s.Dir, SplitManifestName)); err != nil {
				_ = s.restoreSplitPrevFilesRecSafe(crossRecSeqBefore)
				_ = os.Remove(prevManPath)
				rollbackCrossVersion(true)
				return fmt.Errorf("state split: swap manifest: %w", err)
			}
			_ = SyncDir(s.Dir)
			prevManBackedUp = true
		} else {
			backedUp, err := p.split.writeSidecars(p, false)
			if err != nil {
				if backedUp {
					if rerr := restoreSplitPrevManifest(s.Dir); rerr == nil && prevMan != nil {
						p.split.man = prevMan
					}
				}
				return err
			}
			prevManBackedUp = backedUp
		}
		ev := p.split.ev
		hot := p.split.hot
		ms := p.split.ms
		markSeq := p.seq
		if p.split.man != nil {
			markSeq = p.split.man.Seq
		}
		mark = &splitCoreMark{
			Schema:               SplitSchemaVersion,
			Seq:                  markSeq,
			BaseMinReaderVersion: p.base,
			EvidenceGen:          ev.gen,
			EvidenceBytes:        ev.size,
			EvidenceEntries:      ev.liveEntries(),
			EntriesGen:           hot.gen,
			EntriesBytes:         hot.size,
			EntriesCount:         hot.liveEntries(),
			MemberSummaryGen:     ms.gen,
			MemberSummaryBytes:   ms.size,
			MemberSummaryCount:   ms.liveEntries(),
		}
	} else if _, _, err := s.writeDirtyRecordingsFromSnapshot(p, false); err != nil {
		return err
	}
	rollbackOnStateErr := func() {
		if crossVersion {
			_ = s.restoreSplitPrevFilesRecSafe(crossRecSeqBefore)
			if rerr := restoreSplitPrevManifest(s.Dir); rerr == nil && rollbackCrossVersion != nil {
				rollbackCrossVersion(true)
			}
			return
		}
		if prevManBackedUp {
			if rerr := restoreSplitPrevManifest(s.Dir); rerr == nil && prevMan != nil {
				p.split.man = prevMan
			}
		}
	}
	if p.split != nil && s.AfterManifestWriteHook != nil {
		if err := s.AfterManifestWriteHook(); err != nil {
			rollbackOnStateErr()
			return err
		}
	}
	path := filepath.Join(s.Dir, "state.json")
	err := writeFileAtomicWith(path, func(bw *bufio.Writer) error {
		if p.core != nil {
			return encodeStateStreamingWith(bw, p.core, nil, mark)
		}
		if _, err := bw.Write(p.head); err != nil {
			return err
		}
		e := newStreamEncoder(bw)
		comma := true // the head always writes "version"
		if p.split == nil {
			if err := encodeStateEntries(e, &comma, p.entries, nil); err != nil {
				return err
			}
		}
		if _, err := bw.Write(p.tail); err != nil {
			return err
		}
		return encodeStateClose(e, &comma, mark)
	})
	if err != nil {
		rollbackOnStateErr()
		return err
	}
	if prevManBackedUp {
		_ = os.Remove(prevManPath)
		if crossVersion {
			_ = os.RemoveAll(filepath.Join(s.Dir, splitPrevFilesDirName))
			s.stagedKBCache = nil
		}
		_ = SyncDir(s.Dir)
	}
	p.written = true
	p.committed = true
	s.lastSavedSeq = p.seq
	s.stateSaveCount.Add(1)
	if fi, serr := os.Stat(path); serr == nil {
		s.stateFileBytes.Store(fi.Size())
	}
	if p.split != nil {
		p.split.ev.finishCommit()
		p.split.hot.finishCommit()
		p.split.ms.finishCommit()
	}
	s.truncateHistoryStageIfCovered(p.stagedOff)
	return nil
}

// finishSaveLocked runs what follows a committed state.json: fast-seen and claims markers, lazy ledger
// unload for domains committed with zero refs, then the done index (strictly after state.json).
// Call it with the store's lock held.
func (s *Store) finishSaveLocked(p *SaveSnapshot) error {
	s.markFastSeenSyncedAfterSaveLocked()
	s.ensureClaimsWrittenMarkerLocked()
	s.onLedgersSavedLocked(p)
	if p.hasDone {
		if s.BeforeDoneFlushHook != nil {
			if err := s.BeforeDoneFlushHook(); err != nil {
				return err
			}
		}
		return s.saveDoneIndexIfLoaded()
	}
	s.clearDirtyDoneLocked()
	return nil
}

// detachedSaveSafeLocked reports whether a detached save may be taken: there is a data directory, no cold tier is
// loaded (its save re-tiers), no test hook expects the in-lock order, and nothing waits for the save to commit (dirty
// done records, unsynced fast-seen cursors, the first claims marker).
func (s *Store) detachedSaveSafeLocked() bool {
	if s == nil || s.S == nil || s.Dir == "" {
		return false
	}
	if s.cold != nil && s.coldLoaded {
		return false
	}
	if s.BeforeStateWriteHook != nil || s.BeforeDoneFlushHook != nil {
		return false
	}
	if s.split != nil {
		s.saveMu.Lock()
		crossVer := s.split != nil && s.split.man != nil && s.split.man.MinReaderVersion != SplitReaderVersion
		s.saveMu.Unlock()
		if crossVer {
			return false
		}
	}
	s.doneMu.RLock()
	dirtyDone := len(s.doneDirty) > 0
	s.doneMu.RUnlock()
	if dirtyDone {
		return false
	}
	if fs := s.fastSeen; fs != nil {
		fs.mu.Lock()
		pending := fs.dirtyPrimary || len(fs.unflushedCue) > 0 || len(fs.unappliedCue) > 0
		fs.mu.Unlock()
		if pending {
			return false
		}
	}
	if !s.claimsMarkerWritten {
		for _, e := range s.S.Entries {
			if e != nil && e.Claims != nil {
				return false
			}
		}
	}
	return true
}

// PrepareDetachedSave snapshots the state for a save written after the caller releases the lock
// (SaveSnapshot.Write). When a detached save is not possible it saves in the lock, as Save does, and returns a nil
// snapshot. Call it with the store's lock held.
func (s *Store) PrepareDetachedSave() (*SaveSnapshot, error) {
	if s == nil || s.S == nil || s.Dir == "" || s.fenced() {
		return nil, nil
	}
	s.inFlightSaves.Add(1)
	defer s.inFlightSaves.Add(-1)
	if !s.detachedSaveSafeLocked() {
		return nil, s.Save()
	}
	p, err := s.prepareSaveLocked(true)
	if err != nil {
		return nil, err
	}
	if !s.detachedSaveSafeLocked() {
		// The flushes of the preparation left something that must follow state.json: save in the lock.
		p.detached = false
		s.saveMu.Lock()
		err := s.writeSnapshotSaveMuLocked(p)
		s.saveMu.Unlock()
		if err != nil {
			return nil, err
		}
		return nil, s.finishSaveLocked(p)
	}
	return p, nil
}

// SaveReleasingLock saves like Save, but writes the snapshot with the store's lock released (when a detached save is
// possible; otherwise it saves in the lock), so readers, kb.changed and tools are not held up by the write, and a
// write already in flight never makes a lock holder wait. The caller holds the lock before and after the call; the
// state may have changed meanwhile. Use it where nothing after the save relies on the state staying as it was and
// no entry obtained before the save is mutated afterwards (the snapshot froze them; MutateEntry clones them again).
// When it returns nil the snapshot is on disk (or superseded by a newer one that is).
func (s *Store) SaveReleasingLock() error {
	if s == nil {
		return nil
	}
	done := s.BeginInFlightSave()
	defer done()
	p, err := s.PrepareDetachedSave()
	if err != nil || p == nil {
		return err
	}
	werr := func() error {
		s.mu.Unlock()
		defer s.mu.Lock() // retaken even if the write panics, so the caller's deferred Unlock stays balanced
		return p.Write()
	}()
	if werr != nil {
		return werr
	}
	s.FinishDetachedSaveLocked(p)
	return nil
}

// Write writes a detached snapshot. Call it without the store's lock; a nil snapshot writes nothing.
func (p *SaveSnapshot) Write() error {
	if p == nil || p.st == nil {
		return nil
	}
	s := p.st
	s.inFlightSaves.Add(1)
	defer s.inFlightSaves.Add(-1)
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	return s.writeSnapshotSaveMuLocked(p)
}

// Seq is the snapshot's save sequence number.
func (p *SaveSnapshot) Seq() uint64 {
	if p == nil {
		return 0
	}
	return p.seq
}

// writeFileAtomicWith writes path through a temporary file in its directory (fsynced, renamed, directory synced).
func writeFileAtomicWith(path string, fill func(*bufio.Writer) error) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".state-tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	bw := bufio.NewWriterSize(tmp, stateStreamBufSize)
	if err := fill(bw); err != nil {
		tmp.Close()
		return err
	}
	if err := bw.Flush(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	_ = SyncDir(dir)
	return nil
}

// EvidenceReadCount returns how many lazy on-disk evidence lookups the live state made (0 when its evidence is in
// memory, as in a serving store).
func (s *Store) EvidenceReadCount() int64 {
	if s == nil || s.S == nil {
		return 0
	}
	return s.S.EvidenceDiskReads()
}
