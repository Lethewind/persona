package store

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// Done byte-offset index.
//
// AcquireDone used to stream done-index.jsonl together with every archive/done-*.jsonl.gz
// segment into s.S.Done (a map[string]*Done) on every RunDaily; at 33k records the heap
// footprint was already tight against the 320 MiB soft limit and 100k+ historical units
// would have made it the hard memory blocker for the History Lane. The index below maps
// each Done key to the exact byte span of its latest JSONL line in done-index.jsonl, so a
// point query reads and decodes one record via ReadAt instead of loading the whole table.
// Archive monthly gzip segments are keyed to their segment file (gzip is not seekable);
// archive hits stream that one segment and stop at the key, and full scans stream all
// segments in O(1) record memory.
//
// The on-disk format is unchanged: done-index.jsonl stays plain JSONL. The index is a
// derived cache rebuilt automatically when the file's size/mtime/identity changes (atomic
// rename from compaction), and a torn tail from a crashed append is truncated and rebuilt.

// doneOffsetIndex is the derived key -> location index for Done records.
type doneOffsetIndex struct {
	fi         os.FileInfo // identity of done-index.jsonl at scan time (nil when absent)
	size       int64
	modTime    time.Time
	hotMissing bool

	// spans maps a Done key to the byte span of its latest line in done-index.jsonl.
	spans map[string]byteSpan
	// archives maps an archive-only Done key to its monthly segment base name
	// (archive/done-YYYY-MM.jsonl.gz); later sorted segments win.
	archives map[string]string
	hotLines int
}

func (idx *doneOffsetIndex) matches(fi os.FileInfo) bool {
	if idx == nil || fi == nil || idx.hotMissing || idx.fi == nil {
		return false
	}
	return fi.Size() == idx.size && fi.ModTime().Equal(idx.modTime) && os.SameFile(fi, idx.fi)
}

// doneIndexCorruptError describes an unparseable Done index line. tail is true when the
// bad line is the final partial write of the file (a torn append), which is safely
// repairable by truncating at the line start.
type doneIndexCorruptError struct {
	line   int
	offset int64
	tail   bool
	err    error
}

func (e *doneIndexCorruptError) Error() string {
	return fmt.Sprintf("done-index.jsonl line %d at offset %d: %v", e.line, e.offset, e.err)
}
func (e *doneIndexCorruptError) Unwrap() error { return e.err }

// scanDoneIndexSpans streams done-index.jsonl recording the exact byte span of every
// non-empty line and the key of its latest occurrence. It returns the partial spans map
// and a corrupt-line error (with the line's start offset) when a line is not valid JSON.
func scanDoneIndexSpans(path string) (map[string]byteSpan, int, *doneIndexCorruptError) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, nil
	}
	defer f.Close()
	br := bufio.NewReaderSize(f, 256*1024)
	spans := map[string]byteSpan{}
	var off int64
	lines := 0
	for {
		line, readErr := br.ReadBytes('\n')
		if len(line) > 0 {
			lineStart := off
			record := bytes.TrimRight(line, "\r\n")
			recLen := int64(len(record))
			off += int64(len(line))
			lines++
			if len(bytes.TrimSpace(record)) > 0 {
				var head struct {
					Key string `json:"key"`
				}
				if jerr := json.Unmarshal(record, &head); jerr != nil {
					return spans, lines, &doneIndexCorruptError{
						line: lines, offset: lineStart, tail: errors.Is(readErr, io.EOF), err: jerr,
					}
				}
				if head.Key != "" {
					if recLen > math.MaxInt32 {
						return spans, lines, &doneIndexCorruptError{
							line: lines, offset: lineStart, tail: false,
							err: fmt.Errorf("record length %d exceeds indexable span", recLen),
						}
					}
					spans[head.Key] = byteSpan{off: lineStart, length: int32(recLen)}
				}
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return spans, lines, &doneIndexCorruptError{line: lines, offset: off, tail: false, err: readErr}
		}
	}
	return spans, lines, nil
}

// repairDoneTornTail truncates done-index.jsonl at offset, removing a partial final
// record left by a crashed append, and fsyncs the file.
func repairDoneTornTail(path string, offset int64) error {
	if err := os.Truncate(path, offset); err != nil {
		return err
	}
	if f, err := os.OpenFile(path, os.O_RDWR, 0o600); err == nil {
		_ = f.Sync()
		_ = f.Close()
	}
	return SyncDir(filepath.Dir(path))
}

// scanDoneArchiveKeys builds key -> segment-base for every archive/done-*.jsonl.gz segment
// in sorted order (later months override earlier ones for duplicate keys).
func scanDoneArchiveKeys(archiveDir string) (map[string]string, error) {
	keys := map[string]string{}
	segs, err := filepath.Glob(filepath.Join(archiveDir, "done-*.jsonl.gz"))
	if err != nil {
		return nil, err
	}
	sort.Strings(segs)
	for _, seg := range segs {
		base := filepath.Base(seg)
		err := streamGzipJSONL(seg, func(line []byte) error {
			var head struct {
				Key string `json:"key"`
			}
			if json.Unmarshal(line, &head) == nil && head.Key != "" {
				keys[head.Key] = base
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("scan Done archive %s: %w", base, err)
		}
	}
	return keys, nil
}

// invalidateDoneIndex drops the cached offset index so the next query rebuilds it from
// disk (after an atomic rewrite or compaction rename).
func (s *Store) invalidateDoneIndex() {
	if s == nil {
		return
	}
	s.doneMu.Lock()
	s.doneIdx = nil
	s.doneMu.Unlock()
}

// ensureDoneIndex returns the cached offset index, rebuilding it when the hot file
// changed or is missing. The returned index's maps are only safe to read while holding
// s.doneMu.RLock (append flushes mutate the hot span map in place under the write lock).
func (s *Store) ensureDoneIndex() (*doneOffsetIndex, error) {
	path := s.doneIndexPath()
	fi, statErr := os.Stat(path)
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return nil, statErr
	}
	hotMissing := errors.Is(statErr, os.ErrNotExist)

	s.doneMu.RLock()
	cur := s.doneIdx
	if cur != nil && cur.hotMissing == hotMissing && (hotMissing || cur.matches(fi)) {
		s.doneMu.RUnlock()
		return cur, nil
	}
	s.doneMu.RUnlock()

	s.doneMu.Lock()
	defer s.doneMu.Unlock()
	// Double-check after acquiring the write lock: another goroutine may have rebuilt.
	if s.doneIdx != nil && s.doneIdx.hotMissing == hotMissing && (hotMissing || s.doneIdx.matches(fi)) {
		return s.doneIdx, nil
	}

	idx := &doneOffsetIndex{hotMissing: hotMissing, spans: map[string]byteSpan{}, archives: map[string]string{}}
	if !hotMissing {
		spans, lines, cerr := scanDoneIndexSpans(path)
		if cerr != nil {
			// A torn append at EOF is self-healed by truncating the partial line and
			// rescanning; any other corruption is reported rather than silently dropping
			// records.
			if cerr.tail {
				if rerr := repairDoneTornTail(path, cerr.offset); rerr == nil {
					spans, lines, cerr = scanDoneIndexSpans(path)
				}
			}
			if cerr != nil {
				return nil, fmt.Errorf("build Done offset index: %w", cerr)
			}
		}
		idx.spans = spans
		idx.hotLines = lines
		fi2, err := os.Stat(path)
		if err != nil {
			return nil, err
		}
		idx.fi = fi2
		idx.size = fi2.Size()
		idx.modTime = fi2.ModTime()
	}
	archives, err := scanDoneArchiveKeys(s.archiveDir())
	if err != nil {
		return nil, err
	}
	idx.archives = archives
	s.doneIdx = idx
	return idx, nil
}

// doneHotSpan is one hot-index entry snapshot (key + byte span).
type doneHotSpan struct {
	key  string
	span byteSpan
}

// doneHotSnapshot returns a copy of the current hot span entries under the leaf read
// lock, so callers can iterate and do file I/O without holding the lock and without
// racing an append flush that adds spans to the live map.
func (s *Store) doneHotSnapshot() []doneHotSpan {
	s.doneMu.RLock()
	defer s.doneMu.RUnlock()
	idx := s.doneIdx
	if idx == nil || idx.hotMissing || len(idx.spans) == 0 {
		return nil
	}
	out := make([]doneHotSpan, 0, len(idx.spans))
	for k, sp := range idx.spans {
		out = append(out, doneHotSpan{key: k, span: sp})
	}
	// Ascending offsets make the single-handle ReadAt scan a sequential read.
	sort.Slice(out, func(i, j int) bool { return out[i].span.off < out[j].span.off })
	return out
}

// doneOverlaySnapshot returns a copy of the overlay records and key set under the leaf
// read lock. The returned *Done pointers are shared (callers in production hold the
// Store lock and own State mutation); the slice/map themselves are safe to iterate after
// the lock is released.
func (s *Store) doneOverlaySnapshot() ([]*Done, map[string]bool) {
	s.doneMu.RLock()
	defer s.doneMu.RUnlock()
	keys := make(map[string]bool, len(s.S.Done))
	recs := make([]*Done, 0, len(s.S.Done))
	for k, d := range s.S.Done {
		if d != nil {
			keys[k] = true
			recs = append(recs, d)
		}
	}
	return recs, keys
}

// readDoneSpanFromFile decodes one record at span from an already-open hot file handle.
func readDoneSpanFromFile(f *os.File, span byteSpan) (*Done, error) {
	if span.length <= 0 {
		return nil, nil
	}
	buf := make([]byte, span.length)
	if _, err := io.ReadFull(io.NewSectionReader(f, span.off, int64(span.length)), buf); err != nil {
		return nil, err
	}
	var d Done
	if err := json.Unmarshal(bytes.TrimSpace(buf), &d); err != nil {
		return nil, err
	}
	return &d, nil
}

func readDoneAtSpan(path string, span byteSpan) (*Done, error) {
	if span.length <= 0 {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	buf := make([]byte, span.length)
	if _, err := io.ReadFull(io.NewSectionReader(f, span.off, int64(span.length)), buf); err != nil {
		return nil, err
	}
	var d Done
	if err := json.Unmarshal(bytes.TrimSpace(buf), &d); err != nil {
		return nil, err
	}
	return &d, nil
}

// readArchivedDone finds one key in a monthly Done gzip segment, streaming and stopping
// at the first match.
func (s *Store) readArchivedDone(segmentBase, key string) (*Done, error) {
	if segmentBase == "" || key == "" {
		return nil, nil
	}
	seg := filepath.Join(s.archiveDir(), filepath.Base(segmentBase))
	var found *Done
	err := streamGzipJSONL(seg, func(line []byte) error {
		var d Done
		if err := json.Unmarshal(line, &d); err != nil {
			return nil
		}
		if d.Key == key {
			found = &d
			return ErrStopStream
		}
		return nil
	})
	if err != nil && !errors.Is(err, ErrStopStream) {
		return nil, err
	}
	return found, nil
}

// DoneGet resolves one Done record by key with bounded memory: the live overlay map first
// (records written this process), then the byte-offset index of done-index.jsonl (one
// ReadAt + decode), then the archive monthly segment that owns the key. All in-memory
// map reads happen under doneMu.RLock; file I/O runs after the lock is released.
func (s *Store) DoneGet(key string) (*Done, bool, error) {
	if s == nil || s.S == nil || key == "" {
		return nil, false, nil
	}
	hasIndex := s.HasDoneIndex()

	var idxPtr *doneOffsetIndex
	s.doneMu.RLock()
	if d := s.S.Done[key]; d != nil {
		s.doneMu.RUnlock()
		return d, true, nil
	}
	var span byteSpan
	hasSpan := false
	var seg string
	hasSeg := false
	idxPtr = s.doneIdx
	if idxPtr != nil {
		if sp, ok := idxPtr.spans[key]; ok {
			span, hasSpan = sp, true
		}
		if sg, ok := idxPtr.archives[key]; ok {
			seg, hasSeg = sg, true
		}
	}
	s.doneMu.RUnlock()

	if !hasIndex {
		return nil, false, nil
	}
	// The index may not be built yet; ensure builds it and refreshes the cached maps.
	if idxPtr == nil && !hasSpan && !hasSeg {
		if _, err := s.ensureDoneIndex(); err != nil {
			return nil, false, err
		}
		s.doneMu.RLock()
		if idx := s.doneIdx; idx != nil {
			if sp, ok := idx.spans[key]; ok {
				span, hasSpan = sp, true
			}
			if sg, ok := idx.archives[key]; ok {
				seg, hasSeg = sg, true
			}
		}
		s.doneMu.RUnlock()
	}
	if hasSpan {
		d, err := readDoneAtSpan(s.doneIndexPath(), span)
		if err != nil {
			return nil, false, err
		}
		if d != nil {
			return d, true, nil
		}
	}
	if hasSeg {
		d, err := s.readArchivedDone(seg, key)
		if err != nil {
			return nil, false, err
		}
		if d != nil {
			return d, true, nil
		}
	}
	return nil, false, nil
}

// DoneHas reports whether a Done record with key exists.
func (s *Store) DoneHas(key string) (bool, error) {
	_, ok, err := s.DoneGet(key)
	return ok, err
}

// DoneCount returns the number of effective unique Done keys across the live overlay,
// the hot done-index spans and the archive segment key map (overlay wins; hot overrides
// archive), for diagnostics and memory reports. All map reads are under doneMu.RLock.
func (s *Store) DoneCount() (int, error) {
	if s == nil || s.S == nil {
		return 0, nil
	}
	if !s.HasDoneIndex() {
		s.doneMu.RLock()
		n := len(s.S.Done)
		s.doneMu.RUnlock()
		return n, nil
	}
	if _, err := s.ensureDoneIndex(); err != nil {
		return 0, err
	}
	s.doneMu.RLock()
	defer s.doneMu.RUnlock()
	n := len(s.S.Done) // overlay keys are the newest and always count
	if idx := s.doneIdx; idx != nil {
		for k := range idx.spans {
			if _, overlay := s.S.Done[k]; !overlay {
				n++
			}
		}
		for k := range idx.archives {
			if _, hot := idx.spans[k]; hot {
				continue
			}
			if _, overlay := s.S.Done[k]; overlay {
				continue
			}
			n++
		}
	}
	return n, nil
}

// DoneHasChat reports whether any Done record for the given chat ref exists with the
// given step (empty step matches any). It streams the effective set with early stop.
func (s *Store) DoneHasChat(chat, step string) (bool, error) {
	found := false
	err := s.RangeDone(func(d *Done) error {
		if d != nil && d.Chat == chat && (step == "" || d.Step == step) {
			found = true
			return ErrStopStream
		}
		return nil
	})
	return found, err
}

// RangeDone streams the effective Done set in O(1) record memory: the current overlay
// snapshot first, then the latest hot-index record per key via a single shared file
// handle (ReadAt per span — no per-record open/close), then archive segments line by
// line. Keys present in the overlay or hot index are skipped; archive keys are de-duplicated
// across monthly segments (a key may be copied into more than one segment by rewrites).
// All map snapshots are taken under doneMu.RLock and the lock is released before file I/O
// and before invoking fn, so a callback that calls PutDone/Save (append flush) cannot
// race or corrupt the iteration. Returning ErrStopStream from fn stops the scan cleanly.
func (s *Store) RangeDone(fn func(*Done) error) error {
	if s == nil || s.S == nil || fn == nil {
		return nil
	}
	overlay, overlayKeys := s.doneOverlaySnapshot()
	for _, d := range overlay {
		if err := fn(d); err != nil {
			if errors.Is(err, ErrStopStream) {
				return nil
			}
			return err
		}
	}
	if !s.HasDoneIndex() {
		return nil
	}
	if _, err := s.ensureDoneIndex(); err != nil {
		return err
	}
	hot := s.doneHotSnapshot()
	hotKeys := make(map[string]bool, len(hot))
	for _, h := range hot {
		hotKeys[h.key] = true
	}
	if len(hot) > 0 {
		f, err := os.Open(s.doneIndexPath())
		if err != nil {
			return err
		}
		for _, h := range hot {
			if overlayKeys[h.key] {
				continue
			}
			d, rerr := readDoneSpanFromFile(f, h.span)
			if rerr != nil {
				_ = f.Close()
				return rerr
			}
			if d == nil {
				continue
			}
			if err := fn(d); err != nil {
				_ = f.Close()
				if errors.Is(err, ErrStopStream) {
					return nil
				}
				return err
			}
		}
		if err := f.Close(); err != nil {
			return err
		}
	}
	segs, err := filepath.Glob(filepath.Join(s.archiveDir(), "done-*.jsonl.gz"))
	if err != nil {
		return err
	}
	sort.Strings(segs)
	// Scan newest month segment first: seenArchive then makes the latest segment's
	// record win for a key copied into several segments (matching DoneGet's
	// key->latest-segment index). Hot/overlay keys are already represented by newer
	// records and are skipped.
	seenArchive := map[string]bool{}
	for si := len(segs) - 1; si >= 0; si-- {
		seg := segs[si]
		err := streamGzipJSONL(seg, func(line []byte) error {
			var d Done
			if err := json.Unmarshal(line, &d); err != nil {
				return nil
			}
			if d.Key == "" {
				return nil
			}
			if hotKeys[d.Key] || overlayKeys[d.Key] || seenArchive[d.Key] {
				return nil
			}
			seenArchive[d.Key] = true
			return fn(&d)
		})
		if err != nil {
			if errors.Is(err, ErrStopStream) {
				return nil
			}
			return fmt.Errorf("range Done archive %s: %w", filepath.Base(seg), err)
		}
	}
	return nil
}

// PutDone upserts a Done record into the live overlay and marks it for the next durable
// append flush. All production Done writes go through here (or direct inline-map writes
// in non-tiered test stores, which Save persists via state.json as before). The overlay
// and dirty maps are guarded by doneMu so concurrent DoneGet/RangeDone/DoneCount readers
// stay race-free.
func (s *Store) PutDone(d *Done) {
	if s == nil || s.S == nil || d == nil || d.Key == "" {
		return
	}
	s.doneMu.Lock()
	defer s.doneMu.Unlock()
	if s.S.Done == nil {
		s.S.Done = map[string]*Done{}
	}
	if s.doneDirty == nil {
		s.doneDirty = map[string]struct{}{}
	}
	s.S.Done[d.Key] = d
	s.doneDirty[d.Key] = struct{}{}
	if s.doneJournalOn {
		s.doneJournal = append(s.doneJournal, d.Key)
	}
}

// StartDoneJournal starts noting the keys of the Done records put from now on (a daily pass notes each unit's keys
// in its checkpoint); TakeDoneJournal returns and forgets those noted so far, StopDoneJournal stops.
func (s *Store) StartDoneJournal() {
	s.doneMu.Lock()
	s.doneJournalOn, s.doneJournal = true, nil
	s.doneMu.Unlock()
}

// TakeDoneJournal: see StartDoneJournal.
func (s *Store) TakeDoneJournal() []string {
	s.doneMu.Lock()
	defer s.doneMu.Unlock()
	out := s.doneJournal
	s.doneJournal = nil
	return out
}

// StopDoneJournal: see StartDoneJournal.
func (s *Store) StopDoneJournal() {
	s.doneMu.Lock()
	s.doneJournalOn, s.doneJournal = false, nil
	s.doneMu.Unlock()
}

// HasDirtyDone reports whether uncommitted Done overlay records are waiting to be flushed.
func (s *Store) HasDirtyDone() bool {
	if s == nil {
		return false
	}
	s.doneMu.RLock()
	n := len(s.doneDirty)
	s.doneMu.RUnlock()
	return n > 0
}

// DiscardDirtyDone drops all uncommitted Done overlay records across the store's shared
// doneDirty set without flushing them to done-index.jsonl. Callers aborting before
// state.json commits invoke this before releasing AcquireDone so done-index.jsonl does not
// advance ahead of state.json. Because doneDirty is store-wide (not scoped per caller),
// callers must hold Store.Lock() exclusively across their AcquireDone window (as daily
// Stage 2 does). For legacy inline stores (no separate done-index.jsonl), Done is persisted
// atomically inside state.json itself, so this is a no-op. Call with the store's lock held.
func (s *Store) DiscardDirtyDone() {
	if s == nil || s.S == nil || !s.HasDoneIndex() {
		return
	}
	s.doneMu.Lock()
	for k := range s.doneDirty {
		delete(s.S.Done, k)
	}
	s.doneDirty = map[string]struct{}{}
	s.doneMu.Unlock()
}

// DirtyDoneRecords returns copies of the Done overlay records written since the last durable
// flush, sorted by key. A daily pass that keeps its work in its own checkpoint until the final
// commit takes them before releasing AcquireDone (which discards them, so done-index.jsonl never
// runs ahead of state.json) and puts them back under a fresh acquisition right before the commit
// that saves state.json. Legacy inline stores keep Done inside state.json and return nil.
// Call with the store's lock held.
func (s *Store) DirtyDoneRecords() []*Done {
	if s == nil || s.S == nil || !s.HasDoneIndex() {
		return nil
	}
	s.doneMu.RLock()
	defer s.doneMu.RUnlock()
	out := make([]*Done, 0, len(s.doneDirty))
	for k := range s.doneDirty {
		d := s.S.Done[k]
		if d == nil {
			continue
		}
		cp := *d
		cp.Shown = append([]int(nil), d.Shown...)
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// clearDirtyDoneLocked clears doneDirty after a legacy inline state.json write commits.
func (s *Store) clearDirtyDoneLocked() {
	if s == nil {
		return
	}
	s.doneMu.Lock()
	if len(s.doneDirty) > 0 {
		s.doneDirty = map[string]struct{}{}
	}
	s.doneMu.Unlock()
}

// appendDoneLine encodes one Done record exactly like the atomic index writer
// (HTML escaping off) and returns the JSON line including its trailing newline.
func encodeDoneLine(d *Done, cutoffShown string) ([]byte, error) {
	rec := d
	if cutoffShown != "" && d.Day != "" && d.Day < cutoffShown && len(d.Shown) > 0 {
		cp := *d
		cp.Shown = nil
		rec = &cp
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(rec); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// flushDoneOverlayLocked appends all dirty overlay Done records to done-index.jsonl as
// an upsert log (the offset index updates in place; the next compaction rewrites a
// de-duplicated, Shown-stripped sorted file). Production callers hold the Store lock; the
// Done subsystem leaf write lock is held for the whole append+commit so that concurrent
// index rebuilds cannot scan/truncate a file mid-append and concurrent readers never see
// a half-updated index.
func (s *Store) flushDoneOverlayLocked() error {
	if s == nil || s.Dir == "" || s.S == nil {
		return nil
	}
	s.doneMu.Lock()
	defer s.doneMu.Unlock()
	if len(s.doneDirty) == 0 {
		return nil
	}
	type pending struct {
		key string
		d   *Done
	}
	var pend []pending
	for k := range s.doneDirty {
		if d := s.S.Done[k]; d != nil {
			pend = append(pend, pending{k, d})
		}
	}
	sort.Slice(pend, func(i, j int) bool { return pend[i].key < pend[j].key })
	if len(pend) == 0 {
		s.doneDirty = map[string]struct{}{}
		return nil
	}
	if s.txnActive.Load() {
		// A daily pass in flight: the records wait for its commit (TakeTxnDone) instead of running ahead of state.json.
		for _, p := range pend {
			cp := *p.d
			cp.Shown = append([]int(nil), p.d.Shown...)
			s.txnDone = append(s.txnDone, &cp)
		}
		s.doneDirty = map[string]struct{}{}
		s.txnFenced.Add(1)
		return nil
	}
	path := s.doneIndexPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	pre, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	curOff := pre.Size()
	cutoffShown := addDaysStr(s.referenceDay(), -HotDoneShownDays)
	type appendedSpan struct {
		key  string
		span byteSpan
	}
	var appended []appendedSpan
	for _, p := range pend {
		line, err := encodeDoneLine(p.d, cutoffShown)
		if err != nil {
			_ = f.Close()
			return err
		}
		start := curOff
		n, werr := f.Write(line)
		if werr != nil {
			_ = f.Close()
			return werr
		}
		curOff += int64(n)
		// The encoded line ends with exactly one '\n'; the span covers the JSON bytes.
		recLen := int64(len(bytes.TrimRight(line, "\r\n")))
		if recLen <= math.MaxInt32 {
			appended = append(appended, appendedSpan{key: p.key, span: byteSpan{off: start, length: int32(recLen)}})
		}
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	_ = SyncDir(filepath.Dir(path))
	// Commit the new spans under the same write lock (held for the whole flush).
	if s.doneIdx != nil && !s.doneIdx.hotMissing {
		if fi, serr := os.Stat(path); serr == nil {
			s.doneIdx.fi = fi
			s.doneIdx.size = fi.Size()
			s.doneIdx.modTime = fi.ModTime()
			for _, a := range appended {
				s.doneIdx.spans[a.key] = a.span
			}
		} else {
			s.doneIdx = nil
		}
	} else {
		s.doneIdx = nil
	}
	for _, p := range pend {
		delete(s.doneDirty, p.key)
	}
	return nil
}

// InvalidateDoneIndex drops the cached offset index so the next query rebuilds it from
// disk. Call after any external rewrite of done-index.jsonl or archive/done-*.jsonl.gz
// (compaction, Forget's cold-archive scrub).
func (s *Store) InvalidateDoneIndex() {
	s.invalidateDoneIndex()
}

// ScrubDoneByChat removes every Done record whose Chat ref matches match from the hot
// done-index.jsonl via an atomic line rewrite and drops matching overlay entries. It
// returns the matched hot/overlay records (for raw-answer file cleanup) and the number of
// physical hot lines removed. Archive monthly gz segments are handled separately by
// ScrubColdArchivesWithQuotes, which rewrites them with the same predicate and removes
// their raw files; this keeps one owner per storage tier.
func (s *Store) ScrubDoneByChat(match func(chat string) bool) (dropped []*Done, hotRemovedLines int, err error) {
	if s == nil || s.S == nil || match == nil {
		return nil, 0, nil
	}
	s.doneMu.Lock()
	for k, d := range s.S.Done {
		if d != nil && match(d.Chat) {
			dropped = append(dropped, d)
			delete(s.S.Done, k)
			if s.doneDirty != nil {
				delete(s.doneDirty, k)
			}
		}
	}
	s.doneMu.Unlock()
	if !s.HasDoneIndex() {
		return dropped, 0, nil
	}
	if _, err := s.ensureDoneIndex(); err != nil {
		return dropped, 0, err
	}
	path := s.doneIndexPath()
	matchedHot := map[string]*Done{}
	changed, rerr := rewritePlainJSONLFile(path, func(line []byte) ([]byte, bool, error) {
		var d Done
		if jerr := json.Unmarshal(line, &d); jerr != nil {
			// Keep unparseable lines untouched; the index self-heal path reports them.
			return line, true, nil
		}
		if d.Key != "" && match(d.Chat) {
			hotRemovedLines++
			cp := d
			matchedHot[d.Key] = &cp
			return nil, false, nil
		}
		return line, true, nil
	})
	if rerr != nil {
		return dropped, hotRemovedLines, rerr
	}
	for _, d := range matchedHot {
		dropped = append(dropped, d)
	}
	if changed {
		s.invalidateDoneIndex()
	}
	return dropped, hotRemovedLines, nil
}

// partitionDoneForCompact is the streaming byte-offset-index replacement for CompactState's old
// "iterate the fully loaded s.S.Done" Done partition. For a first compaction of a legacy
// inline state (no done-index yet) the records are the inline s.S.Done map; for a tiered
// store the effective hot set is read from the byte-offset index (latest span per key),
// with the current overlay winning. Archive-only keys are not revisited: they already live
// in archive/done-*.jsonl.gz and must stay there (second compaction idempotency).
// It applies the same Shown stripping and month split as the old loop and accumulates the
// same CompactStateReport counters.
func (s *Store) partitionDoneForCompact(doneShownCut, doneArchCut string, hadDoneIndex bool, inlineDoneKeys map[string]bool, rep *CompactStateReport) (coldByMonth map[string][]*Done, hot map[string]*Done, err error) {
	coldByMonth = map[string][]*Done{}
	hot = map[string]*Done{}
	consider := func(d *Done, inline bool) {
		if d == nil || d.Key == "" {
			return
		}
		cp := *d
		if cp.Day != "" && cp.Day < doneShownCut && len(cp.Shown) > 0 {
			cp.Shown = nil
			rep.DoneShownStripped++
		}
		if cp.Day != "" && cp.Day < doneArchCut {
			m := monthOfDay(cp.Day)
			coldByMonth[m] = append(coldByMonth[m], &cp)
			rep.DoneArchived++
		} else {
			hot[d.Key] = &cp
		}
		if !hadDoneIndex || inlineDoneKeys[d.Key] {
			rep.DoneMoved++
		}
	}
	if !hadDoneIndex {
		for _, d := range s.S.Done {
			consider(d, true)
		}
		return coldByMonth, hot, nil
	}
	if _, err := s.ensureDoneIndex(); err != nil {
		return nil, nil, err
	}
	overlay := map[string]*Done{}
	for k, d := range s.S.Done {
		if d != nil {
			overlay[k] = d
		}
	}
	hotSpans := s.doneHotSnapshot()
	if len(hotSpans) > 0 {
		f, err := os.Open(s.doneIndexPath())
		if err != nil {
			return nil, nil, err
		}
		for _, h := range hotSpans {
			if _, ok := overlay[h.key]; ok {
				continue
			}
			d, rerr := readDoneSpanFromFile(f, h.span)
			if rerr != nil {
				_ = f.Close()
				return nil, nil, rerr
			}
			consider(d, false)
		}
		if err := f.Close(); err != nil {
			return nil, nil, err
		}
	}
	for k, d := range overlay {
		consider(d, inlineDoneKeys[k])
	}
	return coldByMonth, hot, nil
}
