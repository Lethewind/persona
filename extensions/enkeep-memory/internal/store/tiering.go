package store

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/redact"
)

const (
	// Hot retention windows for state.json cold/hot tiering.
	HotDigestsDays          = 14
	HotRejectionsDays       = 14
	HotDigsSkipDays         = 30
	HotDoneShownDays        = 30
	HotDoneIndexDays        = 90
	HotRunReportsKeep       = 30
	HotProposalsDecidedDays = 7
	// HotColdEntryDays is 0: unreferenced retired/merged/invalidated non-Live entries move to entries-cold.jsonl immediately.
	HotColdEntryDays    = 0
	HotInactiveItemDays = 60

	// Sidecar filenames co-located beside state.json.
	ItemsSidecarFile  = "items-v3.json"
	QuotesSidecarFile = "quotes-v3.jsonl"
)

// ArchivedDigest preserves the original State.Digests map key alongside the Digest payload.
type ArchivedDigest struct {
	Key    string  `json:"key"`
	Digest *Digest `json:"digest"`
}

// CompactStateReport summarizes a cold/hot tiering pass (dry or applied).
type CompactStateReport struct {
	AsOf                 string `json:"as_of"`
	DryRun               bool   `json:"dry_run"`
	LiveEntriesBefore    int    `json:"live_entries_before"`
	LiveEntriesAfter     int    `json:"live_entries_after"`
	ColdEntriesArchived  int    `json:"cold_entries_archived"`
	DoneMoved            int    `json:"done_moved"`
	DoneArchived         int    `json:"done_archived"`
	DoneShownStripped    int    `json:"done_shown_stripped"`
	DigestsArchived      int    `json:"digests_archived"`
	RejectionsArchived   int    `json:"rejections_archived"`
	DigsArchived         int    `json:"digs_archived"`
	RunReportsArchived   int    `json:"run_reports_archived"`
	ProposalsArchived    int    `json:"proposals_archived"`
	ItemsMoved           int    `json:"items_moved"`
	ItemsArchived        int    `json:"items_archived"`
	QuotesExternalized   int    `json:"quotes_externalized,omitempty"`
	LegacyMemoryArchived bool   `json:"legacy_memory_archived"`
}

func (s *Store) doneIndexPath() string {
	return filepath.Join(s.Dir, "done-index.jsonl")
}

func (s *Store) itemsSidecarPath() string {
	if s.txnItemsStaged.Load() {
		return s.txnItemsPath() // a daily pass in flight released its Items here; the commit promotes them
	}
	return filepath.Join(s.Dir, itemsSidecarFile)
}

// itemsSidecarFile is the committed v3 Items sidecar's name.
const itemsSidecarFile = "items-v3.json"

func (s *Store) quotesSidecarPath() string {
	return filepath.Join(s.Dir, "quotes-v3.jsonl")
}

func (s *Store) archiveDir() string {
	return filepath.Join(s.Dir, "archive")
}

func (s *Store) runReportsDir() string {
	return filepath.Join(s.Dir, "archive", "run-reports")
}

func (s *Store) coldEntriesPath() string {
	return filepath.Join(s.Dir, "archive", "entries-cold.jsonl")
}

func (s *Store) legacyMemoryBackupPath() string {
	return filepath.Join(s.Dir, "backups", "legacy-memory-v3.json.gz")
}

// FileContainsBytes streams path in 64 KiB overlapping chunks in O(1) memory and reports whether needle occurs.
func FileContainsBytes(path string, needle []byte) (bool, error) {
	if len(needle) == 0 {
		return true, nil
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()

	const chunkSize = 64 * 1024
	overlap := len(needle) - 1
	buf := make([]byte, overlap+chunkSize)
	carry := 0
	for {
		n, rerr := f.Read(buf[carry:])
		if n > 0 {
			window := buf[:carry+n]
			if bytes.Contains(window, needle) {
				return true, nil
			}
			if overlap > 0 {
				if len(window) >= overlap {
					copy(buf[:overlap], window[len(window)-overlap:])
					carry = overlap
				} else {
					carry = len(window)
				}
			}
		}
		if errors.Is(rerr, io.EOF) {
			return false, nil
		}
		if rerr != nil {
			return false, rerr
		}
	}
}

// HasDoneIndex reports whether Done records have been separated out of state.json into done-index.jsonl.
func (s *Store) HasDoneIndex() bool {
	if s == nil || s.Dir == "" {
		return false
	}
	if _, err := os.Stat(s.doneIndexPath()); err == nil {
		return true
	}
	matches, _ := filepath.Glob(filepath.Join(s.archiveDir(), "done-*.jsonl.gz"))
	return len(matches) > 0
}

// HasDoneIndexMatch streams done-index.jsonl checking whether any needle appears before loading Done into RAM.
// Returns true for non-tiered legacy states or needles containing JSON-escaped characters.
func (s *Store) HasDoneIndexMatch(needles [][]byte) (bool, error) {
	if s == nil || s.Dir == "" || !s.HasDoneIndex() || len(needles) == 0 {
		return true, nil
	}
	for _, nd := range needles {
		if len(nd) == 0 || bytes.ContainsAny(nd, "\"\\\n\r\t") {
			return true, nil
		}
		ok, err := FileContainsBytes(s.doneIndexPath(), nd)
		if err != nil {
			return true, err
		}
		if ok {
			return true, nil
		}
	}
	return false, nil
}

// HasItemsSidecar reports whether legacy v3 Items have been separated out of state.json into items-v3.json.
func (s *Store) HasItemsSidecar() bool {
	if s == nil || s.Dir == "" {
		return false
	}
	_, err := os.Stat(s.itemsSidecarPath())
	return err == nil
}

// AcquireItems transparently loads items-v3.json into s.S.Items when tiering is active, and returns a release
// function that persists updates and frees s.S.Items from heap when the outermost acquisition finishes.
// For uncompacted legacy states with inline state.json items, AcquireItems is a zero-cost no-op.
// Call with the store's lock held.
func (s *Store) AcquireItems() (func(), error) {
	if s == nil || s.S == nil || !s.HasItemsSidecar() {
		return func() {}, nil
	}
	if s.itemsRefs == 0 {
		if err := s.loadItemsIntoState(); err != nil {
			return func() {}, err
		}
	}
	s.itemsRefs++
	released := false
	return func() {
		if released {
			return
		}
		released = true
		if s.itemsRefs > 0 {
			s.itemsRefs--
		}
		if s.itemsRefs == 0 {
			if !s.NoEvents {
				_ = s.saveItemsSidecarLocked()
			}
			s.S.Items = map[string]*Item{}
		}
	}, nil
}

func (s *Store) loadItemsIntoState() error {
	if s.S.Items == nil {
		s.S.Items = map[string]*Item{}
	}
	inMem := s.S.Items
	loaded := make(map[string]*Item, len(inMem))
	if err := streamItemsSidecar(s.itemsSidecarPath(), func(id string, it *Item) error {
		if it != nil {
			internItem(it)
			loaded[id] = it
		}
		return nil
	}); err != nil {
		return fmt.Errorf("load items-v3.json: %w", err)
	}
	for k, v := range inMem {
		if v != nil {
			loaded[k] = v
		}
	}
	s.S.Items = loaded
	if s.publishedGen > 0 {
		s.itemsGen = s.publishedGen + 1
	}
	return nil
}

func (s *Store) saveItemsSidecarIfLoaded() error {
	if s.itemsRefs > 0 {
		return s.saveItemsSidecarLocked()
	}
	if len(s.S.Items) == 0 {
		return nil
	}
	extra := s.S.Items
	s.S.Items = map[string]*Item{}
	if err := s.loadItemsIntoState(); err != nil {
		s.S.Items = extra
		return err
	}
	for k, v := range extra {
		if v != nil {
			s.S.Items[k] = v
		}
	}
	err := s.saveItemsSidecarLocked()
	s.S.Items = map[string]*Item{}
	return err
}

func (s *Store) saveItemsSidecarLocked() error {
	if s.Dir == "" {
		return nil
	}
	if s.txnActive.Load() {
		// A daily pass in flight: the Items go to its staged copy, promoted at the commit and dropped on an abort.
		err := writeItemsSidecarAtomic(s.txnItemsPath(), s.S.Items)
		s.invalidateItemsIndex()
		if err == nil {
			s.txnItemsStaged.Store(true)
			s.txnFenced.Add(1)
		}
		return err
	}
	err := writeItemsSidecarAtomic(s.itemsSidecarPath(), s.S.Items)
	s.invalidateItemsIndex()
	if err == nil {
		s.itemsSaveCount.Add(1)
	}
	return err
}

func (s *Store) invalidateItemsIndex() {
	if s == nil {
		return
	}
	s.itemsIdxMu.Lock()
	s.itemsIdx = nil
	s.itemsIdxMu.Unlock()
}

// LookupItem resolves a single Item by id from items-v3.json via an auto-validated byte-offset index and ReadAt
// without loading all items into RAM.
func (s *Store) LookupItem(id string) (*Item, bool, error) {
	if s == nil || s.Dir == "" || id == "" {
		return nil, false, nil
	}
	return lookupItemIndexed(s.itemsSidecarPath(), &s.itemsIdxMu, &s.itemsIdx, id)
}

// HasQuoteSidecar reports whether entry.Evidence quotes are externalized in quotes-v3.jsonl.
func (s *Store) HasQuoteSidecar() bool {
	if s == nil || s.Dir == "" {
		return false
	}
	_, err := os.Stat(s.quotesSidecarPath())
	return err == nil
}

func (s *Store) ensureQuoteSidecar() *QuoteSidecar {
	if s == nil || s.Dir == "" {
		return nil
	}
	if s.quoteSidecar == nil || s.quoteSidecar.Path() != s.quotesSidecarPath() {
		s.quoteSidecar = NewQuoteSidecar(s.quotesSidecarPath())
	}
	if s.S != nil && s.S.quotes != s.quoteSidecar {
		s.S.quotes = s.quoteSidecar
	}
	return s.quoteSidecar
}

// LookupQuote resolves an externalized quote by its content key from quotes-v3.jsonl using ReadAt.
func (s *Store) LookupQuote(ref string) (string, bool, error) {
	if s == nil || s.Dir == "" || ref == "" {
		return "", false, nil
	}
	return s.ensureQuoteSidecar().Lookup(ref)
}

// externalizeInlineQuotesLocked strips any inline entry.Evidence.Quote values on hot entries into quotes-v3.jsonl
// before state.json is written. Fast-paths with zero allocations and zero disk writes when no inline quotes exist.
// Call with the store's lock held.
func (s *Store) externalizeInlineQuotesLocked() error {
	if s == nil || s.S == nil || s.Dir == "" || len(s.S.Entries) == 0 {
		return nil
	}
	var affectedIDs []string
	var newQuotes map[string]string
	for id, e := range s.S.Entries {
		if e == nil || len(e.Evidence) == 0 {
			continue
		}
		hasInline := false
		for i := range e.Evidence {
			if q := e.Evidence[i].Quote; q != "" {
				hasInline = true
				rawRef := entry.QuoteRefFor(q)
				if !s.S.IsQuoteRedacted(rawRef) {
					q = redact.Redact(q)
				}
				ref := entry.QuoteRefFor(q)
				if newQuotes == nil {
					newQuotes = map[string]string{}
				}
				newQuotes[ref] = q
			}
		}
		if hasInline {
			affectedIDs = append(affectedIDs, id)
		}
	}
	if len(affectedIDs) == 0 {
		s.ensureQuoteSidecar()
		return nil
	}
	qs := s.ensureQuoteSidecar()
	if _, err := qs.AppendBatch(newQuotes); err != nil {
		return fmt.Errorf("append quotes-v3.jsonl: %w", err)
	}
	for _, id := range affectedIDs {
		e := s.MutateEntry(id)
		if e == nil {
			continue
		}
		for i := range e.Evidence {
			if q := e.Evidence[i].Quote; q != "" {
				rawRef := entry.QuoteRefFor(q)
				if !s.S.IsQuoteRedacted(rawRef) {
					q = redact.Redact(q)
				}
				e.Evidence[i].QuoteRef = entry.QuoteRefFor(q)
				e.Evidence[i].Quote = ""
			}
		}
	}
	return nil
}

// ScrubQuoteSidecar removes unreferenced QuoteRefs from quotes-v3.jsonl after ForgetSources drops evidence.
// Zero-hit (empty droppedRefs or all refs still referenced) performs zero writes and preserves file mtime.
// Call with the store's lock held.
func (s *Store) ScrubQuoteSidecar(droppedRefs map[string]bool) error {
	if s == nil || s.Dir == "" || len(droppedRefs) == 0 {
		return nil
	}
	s.evidenceScrubSeq.Add(1)
	if !s.HasQuoteSidecar() {
		return nil
	}
	toDrop := maps.Clone(droppedRefs)
	if s.S != nil {
		for _, e := range s.S.Entries {
			if e == nil {
				continue
			}
			evList := s.S.EntryEvidence(e)
			for i := range evList {
				if ref := evList[i].QuoteRef; ref != "" {
					delete(toDrop, ref)
				}
			}
		}
	}
	if len(toDrop) == 0 {
		return nil
	}
	if _, serr := os.Stat(s.coldEntriesPath()); serr == nil {
		_ = streamPlainJSONL(s.coldEntriesPath(), func(line []byte) error {
			var e entry.Entry
			if json.Unmarshal(line, &e) != nil {
				return nil
			}
			for i := range e.Evidence {
				if ref := e.Evidence[i].QuoteRef; ref != "" {
					delete(toDrop, ref)
				}
			}
			if len(toDrop) == 0 {
				return ErrStopStream
			}
			return nil
		})
	}
	if len(toDrop) == 0 {
		return nil
	}
	changed, err := rewriteQuotesSidecarFile(s.quotesSidecarPath(), toDrop)
	if err != nil {
		return err
	}
	if changed {
		s.ensureQuoteSidecar().Invalidate()
	}
	return nil
}

func rewriteQuotesSidecarFile(path string, dropKeys map[string]bool) (bool, error) {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	// Pass 1: check for any hit without writing disk so 0-hit preserves file bytes & mtime.
	hit := false
	if err := streamPlainJSONL(path, func(line []byte) error {
		if k, ok := extractQuoteRecordKey(line); ok && dropKeys[k] {
			hit = true
			return ErrStopStream
		}
		return nil
	}); err != nil && !errors.Is(err, ErrStopStream) {
		return false, err
	}
	if !hit {
		return false, nil
	}

	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return false, err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	bw := bufio.NewWriterSize(tmp, eventStreamBufSize)
	if err := streamPlainJSONL(path, func(line []byte) error {
		if k, ok := extractQuoteRecordKey(line); ok && dropKeys[k] {
			return nil
		}
		if _, err := bw.Write(line); err != nil {
			return err
		}
		return bw.WriteByte('\n')
	}); err != nil {
		tmp.Close()
		return false, err
	}
	if err := bw.Flush(); err != nil {
		tmp.Close()
		return false, err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	// Keep empty quotes-v3.jsonl file intact so HasQuoteSidecar() stays active even if all quotes were scrubbed.
	if err := os.Rename(tmpName, path); err != nil {
		return false, err
	}
	_ = SyncDir(dir)
	return true, nil
}

func streamItemsSidecar(path string, fn func(id string, it *Item) error) error {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	dec := json.NewDecoder(bufio.NewReaderSize(f, stateStreamBufSize))
	tok, err := dec.Token()
	if errors.Is(err, io.EOF) || tok == nil {
		return nil
	}
	if err != nil {
		return err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return fmt.Errorf("items-v3.json: expected object, got %v", tok)
	}
	for dec.More() {
		kTok, err := dec.Token()
		if err != nil {
			return err
		}
		id, _ := kTok.(string)
		var it Item
		if err := dec.Decode(&it); err != nil {
			return err
		}
		if err := fn(id, &it); err != nil {
			return err
		}
	}
	_, _ = dec.Token() // closing '}'
	return nil
}

func writeItemsSidecarAtomic(path string, items map[string]*Item) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	bw := bufio.NewWriterSize(tmp, stateStreamBufSize)
	if err := encodeItemsMapStreaming(bw, items); err != nil {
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

// AcquireDone activates the Done sidecar for a run. With the byte-offset index it no longer bulk-loads
// done-index.jsonl plus every archive segment into s.S.Done: a key->byte-offset index
// (done_index.go) serves point queries through DoneGet and full scans through RangeDone,
// keeping heap bounded at 150k+ records. s.S.Done stays the small overlay of records
// written or updated during the acquisition (PutDone); the outermost release flushes those
// as streaming append upserts and drops the overlay. For non-tiered legacy states (no
// done-index and no archive segments) AcquireDone is a zero-cost no-op and s.S.Done remains
// the full inline map persisted inside state.json.
// Call with the store's lock held.
func (s *Store) AcquireDone() (func(), error) {
	if s == nil || s.S == nil || !s.HasDoneIndex() {
		return func() {}, nil
	}
	if s.doneRefs == 0 {
		if s.S.Done == nil {
			s.S.Done = map[string]*Done{}
		}
		if s.doneDirty == nil {
			s.doneDirty = map[string]struct{}{}
		}
		if _, err := s.ensureDoneIndex(); err != nil {
			return func() {}, err
		}
	}
	s.doneRefs++
	released := false
	return func() {
		if released {
			return
		}
		released = true
		if s.doneRefs > 0 {
			s.doneRefs--
		}
		if s.doneRefs == 0 {
			if !s.NoEvents {
				_ = s.flushDoneOverlayLocked()
			}
			s.resetDoneOverlay()
		}
	}, nil
}

// resetDoneOverlay drops the in-process Done overlay and dirty set after the outermost
// acquisition or after CompactState has rewritten the sidecars. The derived offset index
// is kept unless the caller invalidated it after a file rewrite; the next query rebuilds
// it if needed.
func (s *Store) resetDoneOverlay() {
	s.doneMu.Lock()
	s.S.Done = map[string]*Done{}
	s.doneDirty = map[string]struct{}{}
	s.doneMu.Unlock()
}

func internDone(d *Done) {
	if d == nil {
		return
	}
	d.Step = internStr(d.Step)
	d.Chat = internStr(d.Chat)
	d.Day = internStr(d.Day)
	d.Prompt = internStr(d.Prompt)
	d.Ruleset = internStr(d.Ruleset)
	d.Part = internStr(d.Part)
	d.Tier = internStr(d.Tier)
	d.Shown = compactSlice(d.Shown)
}

// saveDoneIndexIfLoaded persists overlay Done writes at Save() checkpoints. Under the byte-offset
// index the durable path is an append-only upsert log (flushDoneOverlayLocked); the
// de-duplicated, Shown-stripped sorted rewrite is CompactState's job.
func (s *Store) saveDoneIndexIfLoaded() error {
	if s == nil || s.Dir == "" || !s.HasDoneIndex() {
		return nil
	}
	return s.flushDoneOverlayLocked()
}

func (s *Store) referenceDay() string {
	if s != nil && s.S != nil && len(s.S.ActiveDays) > 0 {
		best := s.S.ActiveDays[0]
		for _, d := range s.S.ActiveDays[1:] {
			if d > best {
				best = d
			}
		}
		if best != "" {
			return best
		}
	}
	if s != nil && s.Now != nil {
		return s.Now().UTC().Format("2006-01-02")
	}
	return time.Now().UTC().Format("2006-01-02")
}

// RunReport returns r.Report if inline, or loads it on demand from archive/run-reports/<r.ID>.md.
func (s *Store) RunReport(r *Run) string {
	if r == nil {
		return ""
	}
	if r.Report != "" {
		return r.Report
	}
	if s == nil || s.Dir == "" || r.ID == "" {
		return ""
	}
	base := filepath.Base(r.ID)
	if base == "" || base == "." || base == ".." {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(s.runReportsDir(), base+".md"))
	if err != nil {
		return ""
	}
	return string(b)
}

// LoadColdEntry streams archive/entries-cold.jsonl looking for an archived non-live Entry by id.
func (s *Store) LoadColdEntry(id string) (*entry.Entry, bool, error) {
	if s == nil || s.Dir == "" || id == "" {
		return nil, false, nil
	}
	needle := []byte(`"id":"` + id + `"`)
	var found *entry.Entry
	err := streamPlainJSONL(s.coldEntriesPath(), func(line []byte) error {
		if !bytes.Contains(line, needle) {
			return nil
		}
		var e entry.Entry
		if err := json.Unmarshal(line, &e); err != nil {
			return err
		}
		if e.ID == id {
			found = &e
			return ErrStopStream
		}
		return nil
	})
	if err != nil && !errors.Is(err, ErrStopStream) {
		return nil, false, err
	}
	return found, found != nil, nil
}

// RestoreColdEntry loads an archived entry from archive/entries-cold.jsonl back into s.S.Entries
// and atomically removes it from the cold file so operations like Unmerge remain 100% transparent.
// Call with the store's lock held.
func (s *Store) RestoreColdEntry(id string) (*entry.Entry, error) {
	e, ok, err := s.LoadColdEntry(id)
	if err != nil || !ok {
		return nil, err
	}
	s.PutNewEntry(e)
	needle := []byte(`"id":"` + id + `"`)
	_, err = rewritePlainJSONLFile(s.coldEntriesPath(), func(line []byte) ([]byte, bool, error) {
		if !bytes.Contains(line, needle) {
			return line, true, nil
		}
		var cand struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(line, &cand) == nil && cand.ID == id {
			return nil, false, nil
		}
		return line, true, nil
	})
	return e, err
}

// StreamArchivedDigests streams all cold archived Digests from archive/digests-*.jsonl.gz.
func (s *Store) StreamArchivedDigests(fn func(key string, d *Digest) error) error {
	return s.StreamArchivedDigestsSince("", fn)
}

// StreamArchivedDigestsSince streams archived Digests on or after sinceDay (YYYY-MM-DD),
// opening only archive/digests-YYYY-MM.jsonl.gz segments whose month >= sinceDay[:7].
func (s *Store) StreamArchivedDigestsSince(sinceDay string, fn func(key string, d *Digest) error) error {
	if s == nil || s.Dir == "" {
		return nil
	}
	segs, err := filepath.Glob(filepath.Join(s.archiveDir(), "digests-*.jsonl.gz"))
	if err != nil {
		return err
	}
	sinceMonth := ""
	if len(sinceDay) >= 7 && sinceDay[4] == '-' {
		sinceMonth = sinceDay[:7]
	}
	sort.Strings(segs)
	for _, seg := range segs {
		if sinceMonth != "" {
			base := filepath.Base(seg)
			m := strings.TrimSuffix(strings.TrimPrefix(base, "digests-"), ".jsonl.gz")
			if len(m) == 7 && m[4] == '-' && m < sinceMonth {
				continue
			}
		}
		if err := streamGzipJSONL(seg, func(line []byte) error {
			var ad ArchivedDigest
			if err := json.Unmarshal(line, &ad); err != nil {
				return err
			}
			if ad.Digest == nil {
				var d Digest
				if err := json.Unmarshal(line, &d); err != nil {
					return err
				}
				ad.Digest = &d
				ad.Key = d.Chat + "@" + d.Day
			}
			if sinceDay != "" && ad.Digest.Day != "" && ad.Digest.Day < sinceDay {
				return nil
			}
			return fn(ad.Key, ad.Digest)
		}); err != nil {
			if errors.Is(err, ErrStopStream) {
				return nil
			}
			return err
		}
	}
	return nil
}

// StreamArchivedRejections streams all cold archived Rejections from archive/rejections-*.jsonl.gz.
func (s *Store) StreamArchivedRejections(fn func(Rejection) error) error {
	if s == nil || s.Dir == "" {
		return nil
	}
	segs, err := filepath.Glob(filepath.Join(s.archiveDir(), "rejections-*.jsonl.gz"))
	if err != nil {
		return err
	}
	sort.Strings(segs)
	for _, seg := range segs {
		if err := streamGzipJSONL(seg, func(line []byte) error {
			var r Rejection
			if err := json.Unmarshal(line, &r); err != nil {
				return err
			}
			return fn(r)
		}); err != nil {
			if errors.Is(err, ErrStopStream) {
				return nil
			}
			return err
		}
	}
	return nil
}

// ScrubColdArchives streams every cold archive file under archive/ and backups/legacy-memory-v3.json.gz,
// erasing data matching from/droppedDoneKeys/goneTexts with zero writes on untouched segments.
// Call with the store's lock held.
func (s *Store) ScrubColdArchives(from func(ref string) bool, droppedDoneKeys map[string]bool, goneTexts []string, scrubLegacy func([]byte) []byte) (removed int, extraGone []string, err error) {
	return s.ScrubColdArchivesWithQuotes(from, droppedDoneKeys, goneTexts, scrubLegacy, nil)
}

// ScrubColdArchivesWithQuotes extends ScrubColdArchives with hot dropped QuoteRefs so quotes-v3.jsonl
// is scrubbed in a single pass (zero writes on 0-hit). Call with the store's lock held.
func (s *Store) ScrubColdArchivesWithQuotes(from func(ref string) bool, droppedDoneKeys map[string]bool, goneTexts []string, scrubLegacy func([]byte) []byte, droppedQuoteRefs map[string]bool) (removed int, extraGone []string, err error) {
	if s == nil || s.Dir == "" || s.NoEvents {
		return 0, nil, nil
	}
	s.evidenceScrubSeq.Add(1)
	if droppedDoneKeys == nil {
		droppedDoneKeys = map[string]bool{}
	}
	var allDroppedQuoteRefs map[string]bool
	if len(droppedQuoteRefs) > 0 {
		allDroppedQuoteRefs = maps.Clone(droppedQuoteRefs)
	}

	// 1. archive/done-*.jsonl.gz
	if segs, gerr := filepath.Glob(filepath.Join(s.archiveDir(), "done-*.jsonl.gz")); gerr == nil {
		sort.Strings(segs)
		for _, seg := range segs {
			_, rerr := rewriteGzipJSONLFile(seg, func(line []byte) ([]byte, bool, error) {
				var d Done
				if json.Unmarshal(line, &d) != nil {
					return line, true, nil
				}
				if from(d.Chat) {
					if d.Key != "" {
						droppedDoneKeys[d.Key] = true
					}
					if d.Raw != "" {
						_ = os.Remove(filepath.Join(s.Dir, "raw", filepath.Base(d.Raw)))
					}
					return nil, false, nil
				}
				return line, true, nil
			})
			if rerr != nil {
				err = errors.Join(err, rerr)
			}
		}
		// The archive key->segment index is now stale; rebuild on the next Done query.
		s.invalidateDoneIndex()
	}

	// 2. archive/digests-*.jsonl.gz
	if segs, gerr := filepath.Glob(filepath.Join(s.archiveDir(), "digests-*.jsonl.gz")); gerr == nil {
		sort.Strings(segs)
		for _, seg := range segs {
			_, rerr := rewriteGzipJSONLFile(seg, func(line []byte) ([]byte, bool, error) {
				var ad ArchivedDigest
				if json.Unmarshal(line, &ad) != nil || ad.Digest == nil {
					return line, true, nil
				}
				if from(ad.Digest.Chat) {
					for _, pt := range ad.Digest.Points {
						extraGone = append(extraGone, pt.Text)
					}
					removed++
					return nil, false, nil
				}
				return line, true, nil
			})
			if rerr != nil {
				err = errors.Join(err, rerr)
			}
		}
	}

	// 3. archive/rejections-*.jsonl.gz
	if len(droppedDoneKeys) > 0 {
		if segs, gerr := filepath.Glob(filepath.Join(s.archiveDir(), "rejections-*.jsonl.gz")); gerr == nil {
			sort.Strings(segs)
			for _, seg := range segs {
				_, rerr := rewriteGzipJSONLFile(seg, func(line []byte) ([]byte, bool, error) {
					var r Rejection
					if json.Unmarshal(line, &r) != nil {
						return line, true, nil
					}
					if droppedDoneKeys[r.Key] {
						extraGone = append(extraGone, r.Claim)
						removed++
						return nil, false, nil
					}
					return line, true, nil
				})
				if rerr != nil {
					err = errors.Join(err, rerr)
				}
			}
		}
	}

	// 4. archive/digs-*.jsonl.gz
	if segs, gerr := filepath.Glob(filepath.Join(s.archiveDir(), "digs-*.jsonl.gz")); gerr == nil {
		sort.Strings(segs)
		for _, seg := range segs {
			_, rerr := rewriteGzipJSONLFile(seg, func(line []byte) ([]byte, bool, error) {
				var d entry.Dig
				if json.Unmarshal(line, &d) != nil {
					return line, true, nil
				}
				if from(d.Ref) {
					removed++
					return nil, false, nil
				}
				return line, true, nil
			})
			if rerr != nil {
				err = errors.Join(err, rerr)
			}
		}
	}

	// 5. archive/proposals-*.jsonl.gz
	if segs, gerr := filepath.Glob(filepath.Join(s.archiveDir(), "proposals-*.jsonl.gz")); gerr == nil {
		sort.Strings(segs)
		for _, seg := range segs {
			_, rerr := rewriteGzipJSONLFile(seg, func(line []byte) ([]byte, bool, error) {
				var p Proposal
				if json.Unmarshal(line, &p) != nil {
					return line, true, nil
				}
				before := len(p.Evidence)
				p.Evidence = slices.DeleteFunc(p.Evidence, func(ev Evidence) bool { return from(ev.Chat) })
				if len(p.Evidence) == before && !from(p.Target) {
					return line, true, nil
				}
				if from(p.Target) {
					removed++
					return nil, false, nil
				}
				removed += before - len(p.Evidence)
				b, merr := marshalCompactLine(&p)
				if merr != nil {
					return line, true, merr
				}
				return b, true, nil
			})
			if rerr != nil {
				err = errors.Join(err, rerr)
			}
		}
	}

	// 6. archive/items-cold.jsonl.gz
	itemsCold := filepath.Join(s.archiveDir(), "items-cold.jsonl.gz")
	if _, serr := os.Stat(itemsCold); serr == nil {
		_, rerr := rewriteGzipJSONLFile(itemsCold, func(line []byte) ([]byte, bool, error) {
			var it Item
			if json.Unmarshal(line, &it) != nil {
				return line, true, nil
			}
			before := len(it.Evidence)
			it.Evidence = slices.DeleteFunc(it.Evidence, func(ev Evidence) bool { return from(ev.Chat) })
			if len(it.Evidence) == before {
				return line, true, nil
			}
			removed += before - len(it.Evidence)
			if len(it.Evidence) == 0 {
				extraGone = append(extraGone, it.Claim)
				return nil, false, nil
			}
			b, merr := marshalCompactLine(&it)
			if merr != nil {
				return line, true, merr
			}
			return b, true, nil
		})
		if rerr != nil {
			err = errors.Join(err, rerr)
		}
	}

	// 6b. items-v3.json sidecar (when not currently loaded in memory via AcquireItems)
	if s.itemsRefs == 0 && s.HasItemsSidecar() {
		sideRem, sideGone, serr := s.scrubItemsSidecar(from)
		if serr != nil {
			err = errors.Join(err, serr)
		} else {
			removed += sideRem
			extraGone = append(extraGone, sideGone...)
		}
	}

	// 7. archive/entries-cold.jsonl
	if _, serr := os.Stat(s.coldEntriesPath()); serr == nil {
		_, rerr := rewritePlainJSONLFile(s.coldEntriesPath(), func(line []byte) ([]byte, bool, error) {
			var e entry.Entry
			if json.Unmarshal(line, &e) != nil {
				return line, true, nil
			}
			before := len(e.Evidence)
			e.Evidence = slices.DeleteFunc(e.Evidence, func(ev entry.Evidence) bool {
				if !from(ev.Ref) {
					return false
				}
				if ev.QuoteRef != "" {
					if allDroppedQuoteRefs == nil {
						allDroppedQuoteRefs = map[string]bool{}
					}
					allDroppedQuoteRefs[ev.QuoteRef] = true
				}
				return true
			})
			if len(e.Evidence) == before {
				claimsChanged := false
				if e.Claims != nil && e.Claims.V >= 1 && e.Claims.V <= entry.ClaimsVersion {
					for _, u := range e.Claims.Units() {
						if from(u) {
							if ok, ferr := e.Claims.ForgetUnit(u); ferr == nil && ok {
								claimsChanged = true
							}
						}
					}
				}
				if !claimsChanged {
					return line, true, nil
				}
				e.Claims.SetSeen(e.Evidence)
				b, merr := marshalCompactLine(&e)
				if merr != nil {
					return line, true, merr
				}
				return b, true, nil
			}
			removed += before - len(e.Evidence)
			hasOtherClaimsUnit := false
			if e.Claims != nil && e.Claims.V >= 1 && e.Claims.V <= entry.ClaimsVersion {
				for _, u := range e.Claims.Units() {
					if !from(u) {
						hasOtherClaimsUnit = true
						break
					}
				}
			}
			if len(e.Evidence) == 0 && !hasOtherClaimsUnit && e.Grain == entry.Action && e.User == nil && (e.Origin == entry.Behavior || e.Origin == "") {
				extraGone = append(extraGone, e.Text, e.Situation, e.Choice, e.Why)
				return nil, false, nil
			}
			if e.Claims != nil && e.Claims.V >= 1 && e.Claims.V <= entry.ClaimsVersion {
				for _, u := range e.Claims.Units() {
					if from(u) {
						_, _ = e.Claims.ForgetUnit(u)
					}
				}
				e.Claims.SetSeen(e.Evidence)
			}
			b, merr := marshalCompactLine(&e)
			if merr != nil {
				return line, true, merr
			}
			return b, true, nil
		})
		if rerr != nil {
			err = errors.Join(err, rerr)
		}
	}

	// 7b. quotes-v3.jsonl sidecar (zero reads & zero writes when allDroppedQuoteRefs is empty)
	if len(allDroppedQuoteRefs) > 0 && s.HasQuoteSidecar() {
		if qerr := s.ScrubQuoteSidecar(allDroppedQuoteRefs); qerr != nil {
			err = errors.Join(err, qerr)
		}
	}

	// 8. archive/run-reports/*.md
	allGone := append(slices.Clone(goneTexts), extraGone...)
	var needles []string
	for _, g := range allGone {
		if len([]rune(strings.TrimSpace(g))) >= 4 {
			needles = append(needles, strings.TrimSpace(g))
		}
	}
	if len(needles) > 0 {
		if reports, gerr := filepath.Glob(filepath.Join(s.runReportsDir(), "*.md")); gerr == nil {
			for _, rp := range reports {
				raw, rerr := os.ReadFile(rp)
				if rerr != nil {
					continue
				}
				lines := strings.Split(string(raw), "\n")
				changed := false
				kept := make([]string, 0, len(lines))
				for _, ln := range lines {
					hit := false
					for _, nd := range needles {
						if strings.Contains(ln, nd) {
							hit = true
							break
						}
					}
					if hit {
						changed = true
						continue
					}
					kept = append(kept, ln)
				}
				if changed {
					if werr := writeAtomic(rp, []byte(strings.Join(kept, "\n"))); werr != nil {
						err = errors.Join(err, werr)
					}
				}
			}
		}
	}

	// 9. backups/legacy-memory-v3.json.gz
	if scrubLegacy != nil {
		if raw, rerr := readGzipFile(s.legacyMemoryBackupPath()); rerr == nil && len(raw) > 0 {
			out := scrubLegacy(raw)
			if !bytes.Equal(raw, out) {
				if werr := writeGzipFileAtomic(s.legacyMemoryBackupPath(), out); werr != nil {
					err = errors.Join(err, werr)
				}
			}
		}
	}
	return removed, extraGone, err
}

func (s *Store) scrubItemsSidecar(from func(ref string) bool) (removed int, extraGone []string, err error) {
	path := s.itemsSidecarPath()
	// Pass 1: streaming hit check (zero disk writes & mtime preserved when untouched).
	hit := false
	if err := streamItemsSidecar(path, func(_ string, it *Item) error {
		for _, ev := range it.Evidence {
			if from(ev.Chat) {
				hit = true
				return ErrStopStream
			}
		}
		return nil
	}); err != nil && !errors.Is(err, ErrStopStream) {
		return 0, nil, err
	}
	if !hit {
		return 0, nil, nil
	}

	// Pass 2: stream-rewrite items-v3.json element by element in O(1) memory.
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return 0, nil, err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	bw := bufio.NewWriterSize(tmp, stateStreamBufSize)
	se := newStreamEncoder(bw)
	if err := bw.WriteByte('{'); err != nil {
		tmp.Close()
		return 0, nil, err
	}
	first := true
	serr := streamItemsSidecar(path, func(id string, it *Item) error {
		before := len(it.Evidence)
		it.Evidence = slices.DeleteFunc(it.Evidence, func(ev Evidence) bool { return from(ev.Chat) })
		removed += before - len(it.Evidence)
		if len(it.Evidence) == 0 && before > 0 {
			extraGone = append(extraGone, it.Claim)
			return nil
		}
		if !first {
			if err := bw.WriteByte(','); err != nil {
				return err
			}
		}
		first = false
		if err := se.writeString(id); err != nil {
			return err
		}
		if err := bw.WriteByte(':'); err != nil {
			return err
		}
		return se.writeValue(it)
	})
	if serr != nil {
		tmp.Close()
		return removed, extraGone, serr
	}
	if _, err := bw.WriteString("}\n"); err != nil {
		tmp.Close()
		return removed, extraGone, err
	}
	if err := bw.Flush(); err != nil {
		tmp.Close()
		return removed, extraGone, err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return removed, extraGone, err
	}
	if err := tmp.Close(); err != nil {
		return removed, extraGone, err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return removed, extraGone, err
	}
	_ = SyncDir(dir)
	s.invalidateItemsIndex()
	return removed, extraGone, nil
}

// CompactState separates cold historical domains out of state.json into done-index.jsonl and archive/*
// while preserving 100% of Live Entries, Run headers, pending proposals, and recent operational windows.
// Call with the store's lock held.
func (s *Store) CompactState(asOf string, dry bool) (_ *CompactStateReport, retErr error) {
	if s == nil || s.S == nil {
		return nil, errors.New("nil store")
	}
	if !dry && s.TxnActive() {
		return nil, ErrTxnActive
	}
	if strings.TrimSpace(asOf) == "" {
		asOf = s.referenceDay()
	}
	rep := &CompactStateReport{AsOf: asOf, DryRun: dry}
	// The cold tier's entries and digest bodies come back first: archiving a digest whose body is in the cold tier, or
	// leaving a cold entry out of the archive pass, would lose it. A real pass re-tiers on its way out.
	// Acquire the ledger domains needed by CompactState before dry-mode loadColdLocked so cold digest bodies can
	// reattach to s.S.Digests when LazyLedgers is enabled.
	if !dry {
		releaseCold, err := s.AcquireCold()
		if err != nil {
			return nil, err
		}
		defer func() {
			releaseCold()
			if cerr := s.ColdErr(); cerr != nil && retErr == nil {
				retErr = cerr
			}
		}()
	}
	releaseLedgers, err := s.AcquireLedger(LedgerDomainDigests, LedgerDomainRejections, LedgerDomainDigs, LedgerDomainProposals)
	if err != nil {
		return nil, err
	}
	defer releaseLedgers()
	if dry {
		if !s.coldLoaded {
			if err := s.loadColdLocked(); err != nil {
				return nil, err
			}
		}
	}
	st := s.S

	// If already tiered, acquire Done and Items so compaction is cleanly idempotent.
	hadDoneIndex := s.HasDoneIndex()
	var inlineDoneKeys map[string]bool
	if hadDoneIndex && len(st.Done) > 0 {
		inlineDoneKeys = make(map[string]bool, len(st.Done))
		for k := range st.Done {
			inlineDoneKeys[k] = true
		}
	}
	hadItemsSidecar := s.HasItemsSidecar()
	var inlineItemKeys map[string]bool
	if hadItemsSidecar && len(st.Items) > 0 {
		inlineItemKeys = make(map[string]bool, len(st.Items))
		for k := range st.Items {
			inlineItemKeys[k] = true
		}
	}
	releaseDone, err := s.AcquireDone()
	if err != nil {
		return nil, err
	}
	defer releaseDone()
	releaseItems, err := s.AcquireItems()
	if err != nil {
		return nil, err
	}
	defer releaseItems()
	if err := s.HydrateAllEntriesLocked(); err != nil {
		return nil, err
	}

	for _, e := range st.Entries {
		if e != nil && e.Live() {
			rep.LiveEntriesBefore++
		}
	}

	digestCut := addDaysStr(asOf, -HotDigestsDays)
	rejCut := addDaysStr(asOf, -HotRejectionsDays)
	digSkipCut := addDaysStr(asOf, -HotDigsSkipDays)
	doneShownCut := addDaysStr(asOf, -HotDoneShownDays)
	doneArchCut := addDaysStr(asOf, -HotDoneIndexDays)
	propCut := addDaysStr(asOf, -HotProposalsDecidedDays)
	itemColdCut := addDaysStr(asOf, -HotInactiveItemDays)

	// 1. Digests (> 14d -> archive/digests-YYYY-MM.jsonl.gz)
	coldDigestsByMonth := map[string][]ArchivedDigest{}
	var dropDigestKeys []string
	for k, d := range st.Digests {
		if d == nil {
			continue
		}
		if d.Day != "" && d.Day < digestCut {
			m := monthOfDay(d.Day)
			coldDigestsByMonth[m] = append(coldDigestsByMonth[m], ArchivedDigest{Key: k, Digest: d})
			dropDigestKeys = append(dropDigestKeys, k)
			rep.DigestsArchived++
		}
	}

	// 2. Done (all moved out of state.json -> done-index.jsonl; >30d strip Shown; >90d -> archive/done-YYYY-MM.jsonl.gz).
	// Stream the Done byte-offset index instead of materializing the full map.
	coldDoneByMonth, hotDone, err := s.partitionDoneForCompact(doneShownCut, doneArchCut, hadDoneIndex, inlineDoneKeys, rep)
	if err != nil {
		return nil, err
	}

	// 3. Items (> 60d and terminal status -> archive/items-cold.jsonl.gz; all remaining v3 Items -> items-v3.json)
	var coldItems []*Item
	hotItems := map[string]*Item{}
	for id, it := range st.Items {
		if it == nil {
			continue
		}
		archived := false
		switch it.Status {
		case "merged", "rejected", "superseded", "stale":
			if it.LastSeen != "" && it.LastSeen < itemColdCut && !it.Pinned {
				coldItems = append(coldItems, it)
				rep.ItemsArchived++
				archived = true
			}
		}
		if !archived {
			hotItems[id] = it
			if !hadItemsSidecar || inlineItemKeys[id] {
				rep.ItemsMoved++
			}
		}
	}

	// 4. Rejections (> 14d -> archive/rejections-YYYY-MM.jsonl.gz)
	coldRejByMonth := map[string][]Rejection{}
	var keptRej []Rejection
	for _, r := range st.Rejections {
		if r.Day != "" && r.Day < rejCut {
			m := monthOfDay(r.Day)
			coldRejByMonth[m] = append(coldRejByMonth[m], r)
			rep.RejectionsArchived++
		} else {
			keptRej = append(keptRej, r)
		}
	}

	// 5. Digs (keep all non-skip + last 30d skip; archive older skip -> archive/digs-YYYY-MM.jsonl.gz)
	coldDigsByMonth := map[string][]entry.Dig{}
	var keptDigs []entry.Dig
	for _, d := range st.Digs {
		if d.Decision == "skip" && d.Day != "" && d.Day < digSkipCut {
			m := monthOfDay(d.Day)
			coldDigsByMonth[m] = append(coldDigsByMonth[m], d)
			rep.DigsArchived++
		} else {
			keptDigs = append(keptDigs, d)
		}
	}

	// 6. Runs (keep all headers; archive Report bodies older than last 30 -> archive/run-reports/<id>.md)
	inlineFrom := max(0, len(st.Runs)-HotRunReportsKeep)
	var archiveRunIdx []int
	for i := 0; i < inlineFrom; i++ {
		if r := st.Runs[i]; r != nil && r.ID != "" && r.Report != "" {
			archiveRunIdx = append(archiveRunIdx, i)
			rep.RunReportsArchived++
		}
	}

	// 7. Proposals (keep all pending/later/blocked/held/unacked-auto + recent 30d decided; archive older decided)
	coldPropByMonth := map[string][]*Proposal{}
	var keptProps []*Proposal
	for _, p := range st.Proposals {
		if p == nil {
			continue
		}
		hot := p.Status == "pending" || p.Status == "later" || p.Status == "blocked" || p.Status == "held" ||
			(p.Status == "auto" && !p.Acked)
		day := proposalDay(p)
		if !hot && day != "" && day < propCut {
			m := monthOfDay(day)
			coldPropByMonth[m] = append(coldPropByMonth[m], p)
			rep.ProposalsArchived++
		} else {
			keptProps = append(keptProps, p)
		}
	}

	// 8. Cold entries (100% Live + Deleted + marked-wrong + referenced stay hot;
	// all unreferenced retired/merged_into/invalidated non-Live entries move immediately to archive/entries-cold.jsonl).
	referenced := map[string]bool{}
	for _, e := range st.Entries {
		if e == nil {
			continue
		}
		if e.Live() || e.Deleted || isMarkedWrongEntry(e) {
			if e.Parent != "" {
				referenced[e.Parent] = true
			}
			for _, mid := range e.Members {
				referenced[mid] = true
			}
			for _, cid := range e.Counters {
				referenced[cid] = true
			}
		}
	}
	// The exits' sidecars (ledger rules, overview patterns, portrait claims) and every entry a kept one points at stay
	// too: the cold tier's own selection says which entries nothing needs (v0.7 PR-5).
	var keep map[string]bool
	if s.coldKeep != nil {
		keep = s.coldKeep(st)
	}
	maySleep := map[string]bool{}
	for _, id := range SelectCold(st, asOf, keep).Cold {
		maySleep[id] = true
	}
	var dropEntryIDs []string
	dropEntrySet := map[string]bool{}
	for id, e := range st.Entries {
		if e == nil {
			continue
		}
		if e.Live() || e.Deleted || isMarkedWrongEntry(e) || referenced[id] || !maySleep[id] {
			continue
		}
		if e.Status == entry.Retired || e.MergedInto != "" || e.ValidTo != "" {
			dropEntryIDs = append(dropEntryIDs, id)
			dropEntrySet[id] = true
			rep.ColdEntriesArchived++
		}
	}

	// 8b. Externalize entry.Evidence.Quote on remaining hot entries to quotes-v3.jsonl sidecar.
	hadQuoteSidecar := s.HasQuoteSidecar()
	hotInlineQuotes := map[string]string{}
	var quoteEntryIDs []string
	for id, e := range st.Entries {
		if e == nil || dropEntrySet[id] || len(e.Evidence) == 0 {
			continue
		}
		hasInline := false
		for i := range e.Evidence {
			if q := e.Evidence[i].Quote; q != "" {
				hasInline = true
				rawRef := entry.QuoteRefFor(q)
				if !st.IsQuoteRedacted(rawRef) {
					q = redact.Redact(q)
				}
				ref := entry.QuoteRefFor(q)
				hotInlineQuotes[ref] = q
				rep.QuotesExternalized++
			}
		}
		if hasInline {
			quoteEntryIDs = append(quoteEntryIDs, id)
		}
	}

	// 9. LegacyMemory (if already migrated to Entries -> backups/legacy-memory-v3.json.gz)
	archiveLegacy := len(st.LegacyMemory) > 0 && len(st.Entries) > 0
	rep.LegacyMemoryArchived = archiveLegacy

	rep.LiveEntriesAfter = rep.LiveEntriesBefore
	if dry {
		return rep, nil
	}

	// Hydrate any lazy retired entries before archiving to cold-entries.jsonl so truncated
	// evidence, unloaded MemberSummary, or slimmed cold fields are never persisted to the archive.
	var coldEntries []*entry.Entry
	if len(dropEntryIDs) > 0 {
		coldEntries = make([]*entry.Entry, 0, len(dropEntryIDs))
		for _, id := range dropEntryIDs {
			s.HydrateEntryFullLocked(id)
			if s.hydrateErr != nil {
				return nil, fmt.Errorf("archive cold entry %s: %w", id, s.hydrateErr)
			}
			if e := st.Entries[id]; e != nil {
				coldEntries = append(coldEntries, e)
			}
		}
	}

	if err := os.MkdirAll(s.archiveDir(), 0o700); err != nil {
		return nil, err
	}

	// Write all cold archives first (before mutating hot state.json).
	for _, m := range sortedMapKeys(coldDigestsByMonth) {
		list := coldDigestsByMonth[m]
		sort.Slice(list, func(i, j int) bool { return list[i].Key < list[j].Key })
		p := filepath.Join(s.archiveDir(), "digests-"+m+".jsonl.gz")
		if err := appendGzipJSONL(p, len(list), func(i int) any { return list[i] }); err != nil {
			return nil, fmt.Errorf("archive digests %s: %w", m, err)
		}
	}
	for _, m := range sortedMapKeys(coldDoneByMonth) {
		list := coldDoneByMonth[m]
		sort.Slice(list, func(i, j int) bool { return list[i].Key < list[j].Key })
		p := filepath.Join(s.archiveDir(), "done-"+m+".jsonl.gz")
		if err := appendGzipJSONL(p, len(list), func(i int) any { return list[i] }); err != nil {
			return nil, fmt.Errorf("archive done %s: %w", m, err)
		}
	}
	if len(coldItems) > 0 {
		sort.Slice(coldItems, func(i, j int) bool { return coldItems[i].ID < coldItems[j].ID })
		p := filepath.Join(s.archiveDir(), "items-cold.jsonl.gz")
		if err := appendGzipJSONL(p, len(coldItems), func(i int) any { return coldItems[i] }); err != nil {
			return nil, fmt.Errorf("archive items: %w", err)
		}
	}
	for _, m := range sortedMapKeys(coldRejByMonth) {
		list := coldRejByMonth[m]
		p := filepath.Join(s.archiveDir(), "rejections-"+m+".jsonl.gz")
		if err := appendGzipJSONL(p, len(list), func(i int) any { return list[i] }); err != nil {
			return nil, fmt.Errorf("archive rejections %s: %w", m, err)
		}
	}
	for _, m := range sortedMapKeys(coldDigsByMonth) {
		list := coldDigsByMonth[m]
		p := filepath.Join(s.archiveDir(), "digs-"+m+".jsonl.gz")
		if err := appendGzipJSONL(p, len(list), func(i int) any { return list[i] }); err != nil {
			return nil, fmt.Errorf("archive digs %s: %w", m, err)
		}
	}
	if len(archiveRunIdx) > 0 {
		if err := os.MkdirAll(s.runReportsDir(), 0o700); err != nil {
			return nil, err
		}
		for _, idx := range archiveRunIdx {
			r := st.Runs[idx]
			rp := filepath.Join(s.runReportsDir(), filepath.Base(r.ID)+".md")
			if err := writeAtomic(rp, []byte(r.Report)); err != nil {
				return nil, fmt.Errorf("archive run report %s: %w", r.ID, err)
			}
		}
	}
	for _, m := range sortedMapKeys(coldPropByMonth) {
		list := coldPropByMonth[m]
		sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
		p := filepath.Join(s.archiveDir(), "proposals-"+m+".jsonl.gz")
		if err := appendGzipJSONL(p, len(list), func(i int) any { return list[i] }); err != nil {
			return nil, fmt.Errorf("archive proposals %s: %w", m, err)
		}
	}
	if len(coldEntries) > 0 {
		sort.Slice(coldEntries, func(i, j int) bool { return coldEntries[i].ID < coldEntries[j].ID })
		if err := appendPlainJSONL(s.coldEntriesPath(), len(coldEntries), func(i int) any { return coldEntries[i] }); err != nil {
			return nil, fmt.Errorf("archive cold entries: %w", err)
		}
	}
	if archiveLegacy {
		if err := os.MkdirAll(filepath.Dir(s.legacyMemoryBackupPath()), 0o700); err != nil {
			return nil, err
		}
		if err := writeGzipFileAtomic(s.legacyMemoryBackupPath(), st.LegacyMemory); err != nil {
			return nil, fmt.Errorf("archive legacy memory: %w", err)
		}
	}

	// Write done-index.jsonl (always created so HasDoneIndex activates tiering cleanly).
	var hotDoneKeys []string
	for k := range hotDone {
		hotDoneKeys = append(hotDoneKeys, k)
	}
	sort.Strings(hotDoneKeys)
	if err := writePlainJSONLAtomic(s.doneIndexPath(), func(enc *json.Encoder) error {
		for _, k := range hotDoneKeys {
			if err := enc.Encode(hotDone[k]); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("write done-index.jsonl: %w", err)
	}
	// The atomic rename changed identity/size; drop the Done byte-offset index so the next
	// AcquireDone rebuilds spans and archive keys from the new layout.
	s.invalidateDoneIndex()

	// Write items-v3.json sidecar (always created so HasItemsSidecar activates tiering cleanly).
	if err := writeItemsSidecarAtomic(s.itemsSidecarPath(), hotItems); err != nil {
		return nil, fmt.Errorf("write items-v3.json: %w", err)
	}
	s.itemsSaveCount.Add(1)
	s.invalidateItemsIndex()

	// Write or update quotes-v3.jsonl sidecar (idempotent: zero disk writes when already tiered with no new inline quotes).
	if !hadQuoteSidecar {
		keys := sortedMapKeys(hotInlineQuotes)
		if err := writePlainJSONLAtomic(s.quotesSidecarPath(), func(enc *json.Encoder) error {
			for _, k := range keys {
				if err := enc.Encode(QuoteRecord{K: k, Q: hotInlineQuotes[k]}); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return nil, fmt.Errorf("write quotes-v3.jsonl: %w", err)
		}
		s.ensureQuoteSidecar().Invalidate()
	} else if len(hotInlineQuotes) > 0 {
		if _, err := s.ensureQuoteSidecar().AppendBatch(hotInlineQuotes); err != nil {
			return nil, fmt.Errorf("append quotes-v3.jsonl: %w", err)
		}
	}
	s.ensureQuoteSidecar()

	// Apply removals to hot state and mark mutated lazy ledger domains dirty so Save() persists the
	// compacted sidecars when LazyLedgers is enabled.
	if len(dropDigestKeys) > 0 {
		for _, k := range dropDigestKeys {
			delete(st.Digests, k)
		}
		s.MarkLedgerDirty(LedgerDomainDigests)
	}
	if rep.RejectionsArchived > 0 {
		st.Rejections = keptRej
		s.MarkLedgerDirty(LedgerDomainRejections)
	} else {
		st.Rejections = keptRej
	}
	if rep.DigsArchived > 0 {
		st.Digs = keptDigs
		s.MarkLedgerDirty(LedgerDomainDigs)
	} else {
		st.Digs = keptDigs
	}
	for _, idx := range archiveRunIdx {
		st.Runs[idx].Report = ""
	}
	if rep.ProposalsArchived > 0 {
		st.Proposals = keptProps
		s.MarkLedgerDirty(LedgerDomainProposals)
	} else {
		st.Proposals = keptProps
	}
	if s.publishedGen > 0 {
		s.proposalsGen = s.publishedGen + 1
		s.itemsGen = s.publishedGen + 1
	}
	for _, id := range dropEntryIDs {
		delete(st.Entries, id)
		s.deleteEntryLazyKeysLocked(id)
	}
	for _, id := range quoteEntryIDs {
		e := s.MutateEntry(id)
		if e == nil {
			continue
		}
		for i := range e.Evidence {
			if q := e.Evidence[i].Quote; q != "" {
				rawRef := entry.QuoteRefFor(q)
				if !st.IsQuoteRedacted(rawRef) {
					q = redact.Redact(q)
				}
				e.Evidence[i].QuoteRef = entry.QuoteRefFor(q)
				e.Evidence[i].Quote = ""
			}
		}
	}
	if archiveLegacy {
		st.LegacyMemory = nil
	}
	if s.itemsRefs > 0 {
		st.Items = hotItems
	} else {
		st.Items = map[string]*Item{}
	}
	// done-index.jsonl and the monthly archives were just rewritten and the
	// offset index invalidated. Never re-materialize the whole hot partition into
	// st.Done (that would put the full table back on the heap and defeat the byte-offset index), and drop
	// the overlay/dirty set so the Save() below cannot append dirty keys as duplicate
	// lines. The nested AcquireDone release (doneRefs still > 0 here) must not flush a
	// stale overlay either; the outer acquisition's release sees an empty dirty set.
	s.resetDoneOverlay()

	rep.LiveEntriesAfter = 0
	for _, e := range st.Entries {
		if e != nil && e.Live() {
			rep.LiveEntriesAfter++
		}
	}
	if err := s.Save(); err != nil {
		return nil, err
	}
	return rep, nil
}

func isMarkedWrongEntry(e *entry.Entry) bool {
	if e == nil || len(e.Verdicts) == 0 {
		return false
	}
	return e.Verdicts[len(e.Verdicts)-1].Mark == "wrong"
}

func proposalDay(p *Proposal) string {
	if p == nil {
		return ""
	}
	for _, s := range []string{p.Decided, p.Created} {
		if len(s) >= 10 && s[4] == '-' && s[7] == '-' {
			return s[:10]
		}
	}
	return ""
}

func monthOfDay(day string) string {
	if len(day) >= 7 && day[4] == '-' {
		return day[:7]
	}
	return "unknown"
}

func addDaysStr(day string, delta int) string {
	t, err := time.Parse("2006-01-02", day)
	if err != nil {
		return ""
	}
	return t.AddDate(0, 0, delta).Format("2006-01-02")
}

func sortedMapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// ---- Low-level streaming JSONL / Gzip helpers ----

func streamPlainJSONL(path string, fn func(line []byte) error) error {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	br := bufio.NewReaderSize(f, eventStreamBufSize)
	for {
		line, err := ReadLineBounded(br, EventMaxLineBytes)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		if err := fn(trimmed); err != nil {
			return err
		}
	}
}

func streamGzipJSONL(path string, fn func(line []byte) error) error {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()
	br := bufio.NewReaderSize(gz, eventStreamBufSize)
	for {
		line, err := ReadLineBounded(br, EventMaxLineBytes)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		if err := fn(trimmed); err != nil {
			return err
		}
	}
}

func writePlainJSONLAtomic(path string, write func(enc *json.Encoder) error) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	bw := bufio.NewWriterSize(tmp, eventStreamBufSize)
	enc := json.NewEncoder(bw)
	enc.SetEscapeHTML(false)
	if err := write(enc); err != nil {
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

func appendPlainJSONL(path string, n int, item func(i int) any) error {
	if n == 0 {
		return nil
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	bw := bufio.NewWriterSize(tmp, eventStreamBufSize)
	// Copy existing lines verbatim (if any) in O(1) RAM.
	if err := streamPlainJSONL(path, func(line []byte) error {
		if _, err := bw.Write(line); err != nil {
			return err
		}
		return bw.WriteByte('\n')
	}); err != nil {
		tmp.Close()
		return err
	}
	enc := json.NewEncoder(bw)
	enc.SetEscapeHTML(false)
	for i := 0; i < n; i++ {
		if err := enc.Encode(item(i)); err != nil {
			tmp.Close()
			return err
		}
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

func appendGzipJSONL(path string, n int, item func(i int) any) error {
	if n == 0 {
		return nil
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*.jsonl.gz")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	bw := bufio.NewWriterSize(tmp, eventStreamBufSize)
	gz, err := gzip.NewWriterLevel(bw, gzip.BestSpeed)
	if err != nil {
		tmp.Close()
		return err
	}
	if err := streamGzipJSONL(path, func(line []byte) error {
		if _, err := gz.Write(line); err != nil {
			return err
		}
		_, err := gz.Write([]byte{'\n'})
		return err
	}); err != nil {
		gz.Close()
		tmp.Close()
		return err
	}
	enc := json.NewEncoder(gz)
	enc.SetEscapeHTML(false)
	for i := 0; i < n; i++ {
		if err := enc.Encode(item(i)); err != nil {
			gz.Close()
			tmp.Close()
			return err
		}
	}
	if err := gz.Close(); err != nil {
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

func rewritePlainJSONLFile(path string, fn func(line []byte) ([]byte, bool, error)) (bool, error) {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return false, err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	bw := bufio.NewWriterSize(tmp, eventStreamBufSize)
	changed := false
	keptLines := 0
	if err := streamPlainJSONL(path, func(line []byte) error {
		out, keep, err := fn(line)
		if err != nil {
			return err
		}
		if !keep {
			changed = true
			return nil
		}
		if !bytes.Equal(line, out) {
			changed = true
		}
		if _, err := bw.Write(out); err != nil {
			return err
		}
		if err := bw.WriteByte('\n'); err != nil {
			return err
		}
		keptLines++
		return nil
	}); err != nil {
		tmp.Close()
		return false, err
	}
	if !changed {
		_ = tmp.Close()
		return false, nil
	}
	if err := bw.Flush(); err != nil {
		tmp.Close()
		return false, err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	if keptLines == 0 {
		_ = os.Remove(path)
		_ = SyncDir(dir)
		return true, nil
	}
	if err := os.Rename(tmpName, path); err != nil {
		return false, err
	}
	_ = SyncDir(dir)
	return true, nil
}

func rewriteGzipJSONLFile(path string, fn func(line []byte) ([]byte, bool, error)) (bool, error) {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	// Pass 1: check for any hit without writing disk.
	hit := false
	if err := streamGzipJSONL(path, func(line []byte) error {
		out, keep, err := fn(line)
		if err != nil {
			return err
		}
		if !keep || !bytes.Equal(line, out) {
			hit = true
			return ErrStopStream
		}
		return nil
	}); err != nil && !errors.Is(err, ErrStopStream) {
		return false, err
	}
	if !hit {
		return false, nil
	}

	// Pass 2: stream rewrite only hit file.
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-*.jsonl.gz")
	if err != nil {
		return false, err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	bw := bufio.NewWriterSize(tmp, eventStreamBufSize)
	gz, err := gzip.NewWriterLevel(bw, gzip.BestSpeed)
	if err != nil {
		tmp.Close()
		return false, err
	}
	keptLines := 0
	if err := streamGzipJSONL(path, func(line []byte) error {
		out, keep, err := fn(line)
		if err != nil {
			return err
		}
		if !keep {
			return nil
		}
		if _, err := gz.Write(out); err != nil {
			return err
		}
		if _, err := gz.Write([]byte{'\n'}); err != nil {
			return err
		}
		keptLines++
		return nil
	}); err != nil {
		gz.Close()
		tmp.Close()
		return false, err
	}
	if err := gz.Close(); err != nil {
		tmp.Close()
		return false, err
	}
	if err := bw.Flush(); err != nil {
		tmp.Close()
		return false, err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	if keptLines == 0 {
		_ = os.Remove(path)
		_ = SyncDir(dir)
		return true, nil
	}
	if err := os.Rename(tmpName, path); err != nil {
		return false, err
	}
	_ = SyncDir(dir)
	return true, nil
}

func marshalCompactLine(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func readGzipFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	return io.ReadAll(gz)
}

func writeGzipFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*.gz")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	bw := bufio.NewWriterSize(tmp, eventStreamBufSize)
	gz, err := gzip.NewWriterLevel(bw, gzip.BestSpeed)
	if err != nil {
		tmp.Close()
		return err
	}
	if _, err := gz.Write(data); err != nil {
		gz.Close()
		tmp.Close()
		return err
	}
	if err := gz.Close(); err != nil {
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
