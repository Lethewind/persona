package store

// Hot evidence sidecar (split layout, schema 3).
//
// Entries that carry evidenceExternalMin or more evidence rows keep only one representative row (the latest) in
// state.json; the complete []entry.Evidence lives in evidence/hot-evidence-gen-<N>.jsonl, one record per line:
//
//	{"id":"<entry id>","ev":[...]}   the entry's complete evidence
//	{"id":"<entry id>","del":true}   the entry no longer keeps its evidence here
//
// A later record for the same id supersedes an earlier one. Compaction writes a fresh generation sorted by id and a
// sparse offset index (.idx, one reference every evidenceSparseEvery records) that a lazy reader binary-searches;
// records appended after compaction form a short unsorted tail that a lazy reader scans once.
//
// The writer state is guarded by Store.saveMu. state.json records the generation and the committed byte length of
// the file it was written against (splitCoreMark), so records a crashed save appended past that length are ignored on
// load and truncated by the next save: the evidence a load sees always matches the entries beside it.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

const (
	// EvidenceDirName is the directory (under the data directory) holding the hot evidence sidecar.
	EvidenceDirName = "evidence"

	evidenceFilePrefix   = "hot-evidence-gen-"
	evidenceIndexVersion = 1
	evidenceSparseEvery  = 64
	// evidenceExternalMin is the evidence row count from which an entry's rows move to the sidecar.
	evidenceExternalMin = 2
	// Compaction thresholds: superseded records outnumber live ones, or the unsorted tail grew large.
	evidenceCompactMinGarbage = 4096
	evidenceCompactTailBytes  = 64 << 20
	evidenceReadBufSize       = 256 * 1024
)

func evidenceGenName(gen int) string {
	return evidenceFilePrefix + strconv.Itoa(gen) + ".jsonl"
}

func evidenceGenPath(dataDir string, gen int) string {
	return filepath.Join(dataDir, EvidenceDirName, evidenceGenName(gen))
}

func evidenceIdxPath(dataDir string, gen int) string {
	return filepath.Join(dataDir, EvidenceDirName, evidenceFilePrefix+strconv.Itoa(gen)+".idx")
}

// evidenceExternal reports whether e's evidence is kept in the sidecar rather than inline in state.json.
func evidenceExternal(e *entry.Entry) bool {
	return e != nil && len(e.Evidence) >= evidenceExternalMin
}

// evidenceRecord is one line of the evidence sidecar.
type evidenceRecord struct {
	ID  string           `json:"id"`
	Ev  []entry.Evidence `json:"ev,omitempty"`
	Del bool             `json:"del,omitempty"`
}

// evidenceSparseRef points at the first record of a block of the sorted region.
type evidenceSparseRef struct {
	ID  string `json:"id"`
	Off int64  `json:"off"`
}

// evidenceIndexFile is the .idx file written at compaction.
type evidenceIndexFile struct {
	Version       int                 `json:"version"`
	Gen           int                 `json:"gen"`
	SortedRecords int                 `json:"sorted_records"`
	SortedBytes   int64               `json:"sorted_bytes"`
	SortedSHA256  string              `json:"sorted_sha256"`
	Every         int                 `json:"every"`
	Sparse        []evidenceSparseRef `json:"sparse"`
}

// entryDiskView is how an entry with externalized evidence is written into state.json: every field of the entry,
// its evidence cut to the representative (latest) row, and the marks saying the complete rows are in the sidecar.
// The outer Evidence field shadows the embedded one (encoding/json keeps the shallower field).
type entryDiskView struct {
	*entry.Entry
	Evidence []entry.Evidence `json:"evidence"`
	EvExt    bool             `json:"ev_ext,omitempty"`
	EvCnt    int              `json:"ev_cnt,omitempty"`
}

// Precomputed lazyEvidenceMeta flag bits (computed once over the full evidence slice).
const (
	lazyEvHasSelfFactQuote uint16 = 1 << iota
	lazyEvHasPersonFactQuote
	lazyEvHasDirectSelfAuth
	lazyEvAllUntrustedAgent
	lazyEvHasDirectSelfCorr
	lazyEvHardMultiDay
	lazyEvAllHistory
	lazyEvAllS3S4
	lazyEvHasSrcAgentSelf
	lazyEvHasQuote
)

// lazyEvidenceMeta records an externalized entry's full evidence row count and precomputed
// derived predicates so serve-mode lazy reads answer Claims readability, counts, years,
// authority/self-fact/hard/score/clock/band0/min-day checks in O(1) without touching disk.
type lazyEvidenceMeta struct {
	ptr            *entry.Entry // exact *entry.Entry pointer this metadata is bound to
	count          int
	days           int
	seen           string
	minDay         string // smallest valid YYYY-MM-DD (len==10) ev.Day across all rows (interned string)
	singleYear     string
	singleCnt      int
	yearCounts     map[string]int
	bestAuthWeight int    // highest ev.Authority.Weight() across all rows, or -1 if none set
	flags          uint16 // lazyEv* bitmask
	selfCorrDays   uint16 // distinct non-empty days of selfLine(ev) rows
	allReported    bool   // true when len(ev) > 0 and every row is Reported or AuthReportedByOther
}

func makeLazyEvidenceMeta(e *entry.Entry, ev []entry.Evidence) lazyEvidenceMeta {
	meta := lazyEvidenceMeta{
		ptr:            e,
		count:          len(ev),
		days:           distinctEvidenceDays(ev),
		seen:           entry.ClaimsSeenDigest(ev),
		bestAuthWeight: -1,
		allReported:    len(ev) > 0,
	}
	allUntrusted := len(ev) > 0
	allHistory := len(ev) > 0
	allS3S4 := len(ev) > 0
	for _, row := range ev {
		if len(row.Day) == 10 && (meta.minDay == "" || row.Day < meta.minDay) {
			meta.minDay = row.Day
		}
		if row.Authority != "" {
			if w := row.Authority.Weight(); w > meta.bestAuthWeight {
				meta.bestAuthWeight = w
			}
		}
		if !row.Reported && row.Authority != entry.AuthReportedByOther {
			meta.allReported = false
		}
		if entry.SelfFactEvidenceMatch(row) {
			meta.flags |= lazyEvHasSelfFactQuote
		}
		if entry.PersonFactEvidenceMatch(row) {
			meta.flags |= lazyEvHasPersonFactQuote
		}
		if entry.IsDirectSelfAuthorityEvidence(row) {
			meta.flags |= lazyEvHasDirectSelfAuth
		}
		if !entry.IsUntrustedAgentEvidence(row) {
			allUntrusted = false
		}
		if entry.IsDirectSelfCorrectionEvidence(row) {
			meta.flags |= lazyEvHasDirectSelfCorr
		}
		if row.Era != entry.EraHistory {
			allHistory = false
		}
		if row.Source != entry.SrcAgent && row.Source != entry.SrcTools {
			allS3S4 = false
		}
		if row.Source == entry.SrcAgent && entry.SelfLineEvidence(row) {
			meta.flags |= lazyEvHasSrcAgentSelf
		}
		if row.HasQuote() {
			meta.flags |= lazyEvHasQuote
		}
		y := evidenceYearPrefix(row.Day)
		if y == "" {
			continue
		}
		if meta.yearCounts != nil {
			meta.yearCounts[y]++
			continue
		}
		if meta.singleYear == "" {
			meta.singleYear = y
			meta.singleCnt = 1
			continue
		}
		if meta.singleYear == y {
			meta.singleCnt++
			continue
		}
		meta.yearCounts = map[string]int{
			meta.singleYear: meta.singleCnt,
			y:               1,
		}
		meta.singleYear = ""
		meta.singleCnt = 0
	}
	if allUntrusted {
		meta.flags |= lazyEvAllUntrustedAgent
	}
	if allHistory {
		meta.flags |= lazyEvAllHistory
	}
	if allS3S4 {
		meta.flags |= lazyEvAllS3S4
	}
	if n := entry.CorrectionDaysFromEvidence(ev); n > 0 {
		if n > 0xffff {
			n = 0xffff
		}
		meta.selfCorrDays = uint16(n)
		if n >= 2 && entry.HardMultiDayFromEvidence(ev) {
			meta.flags |= lazyEvHardMultiDay
		}
	}
	return meta
}

func evidenceYearPrefix(day string) string {
	if len(day) < 4 {
		return ""
	}
	for i := 0; i < 4; i++ {
		if day[i] < '0' || day[i] > '9' {
			return ""
		}
	}
	return day[:4]
}

func distinctEvidenceDays(ev []entry.Evidence) int {
	if len(ev) == 0 {
		return 0
	}
	if len(ev) == 1 {
		if ev[0].Day != "" {
			return 1
		}
		return 0
	}
	var days map[string]struct{}
	first := ""
	for _, row := range ev {
		if row.Day == "" {
			continue
		}
		if first == "" {
			first = row.Day
			continue
		}
		if row.Day == first {
			continue
		}
		if days == nil {
			days = map[string]struct{}{first: {}}
		}
		days[row.Day] = struct{}{}
	}
	if days != nil {
		return len(days)
	}
	if first != "" {
		return 1
	}
	return 0
}

// entryIsLazy reports whether e currently holds only its representative row while its complete
// evidence remains on disk in the evidence sidecar.
func entryIsLazy(e *entry.Entry, evLazy map[string]lazyEvidenceMeta) (lazyEvidenceMeta, bool) {
	if e == nil || len(evLazy) == 0 {
		return lazyEvidenceMeta{}, false
	}
	meta, ok := evLazy[e.ID]
	if !ok || meta.ptr != e || len(e.Evidence) >= meta.count {
		return lazyEvidenceMeta{}, false
	}
	return meta, true
}

// persistEntryView returns the value encoded for e in a split state.json.
func persistEntryView(e *entry.Entry) any {
	return persistEntryViewWithLazy(e, nil)
}

// persistEntryViewWithLazy returns the value encoded for e in a split state.json, preserving
// ev_ext/ev_cnt for entries whose complete evidence stays lazily on disk.
func persistEntryViewWithLazy(e *entry.Entry, evLazy map[string]lazyEvidenceMeta) any {
	if e == nil {
		return nil
	}
	if meta, lazy := entryIsLazy(e, evLazy); lazy {
		rep := e.Evidence
		if len(rep) > 1 {
			rep = rep[len(rep)-1:]
		}
		return &entryDiskView{Entry: e, Evidence: rep, EvExt: true, EvCnt: meta.count}
	}
	if !evidenceExternal(e) {
		return e
	}
	n := len(e.Evidence)
	return &entryDiskView{Entry: e, Evidence: e.Evidence[n-1:], EvExt: true, EvCnt: n}
}

// encodeEvidenceLine encodes rec as one JSON line (trailing newline included), exactly as the sidecar stores it.
func encodeEvidenceLine(rec *evidenceRecord) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(rec); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// evidenceSidecar is the hot evidence sidecar of one data directory.
type evidenceSidecar struct {
	dataDir string

	// Writer state (guarded by Store.saveMu once the sidecar belongs to a Store).
	gen           int   // current generation (0: none written yet)
	size          int64 // committed bytes of the generation file
	sortedBytes   int64 // the sorted (compacted) prefix of the file
	sortedRecords int
	sortedSHA     string
	records       int                 // records in the committed bytes
	garbage       int                 // superseded or deleted records in the committed bytes
	sums          map[string][32]byte // live externalized id -> sha256 of its current record line
	// seen remembers, per live externalized id, the entry and evidence length its sum was last computed from, when
	// that entry was frozen at the time (shared with a published snapshot, so MutateEntry clones it instead of
	// changing it in place). The same frozen entry with the same length encodes to the same record, so diff reuses
	// its sum without encoding it again. diffs counts the diffs since the last full rescan.
	seen        map[string]evidenceSeen
	diffs       int
	lastEncoded int // records the last diff encoded

	// Lazy read side (concurrent with serve-mode writers via ioMu).
	ioMu      sync.RWMutex
	reads     atomic.Int64
	lazyMu    sync.Mutex
	lazyReady bool
	lazyErr   error
	sparse    []evidenceSparseRef
	tail      map[string]int64 // id -> offset of its latest tail record; -1 when deleted in the tail
}

func newEvidenceSidecar(dataDir string) *evidenceSidecar {
	return &evidenceSidecar{dataDir: dataDir, sums: map[string][32]byte{}}
}

// cloneForUpgrade creates an independent writer-side copy of es so an upgrade attempt can diff or
// build a new generation without mutating or overwriting prevRT.ev before the swap commits.
// It copies the sorted-region sparse index under lock so the cloned sidecar immediately serves
// lazy lookups after upgrade commit without copying any mutex values or reader-side caches.
func (es *evidenceSidecar) cloneForUpgrade() *evidenceSidecar {
	if es == nil {
		return nil
	}
	es.ioMu.RLock()
	defer es.ioMu.RUnlock()
	es.lazyMu.Lock()
	sparse := slices.Clone(es.sparse)
	es.lazyMu.Unlock()
	cp := &evidenceSidecar{
		dataDir:       es.dataDir,
		gen:           es.gen,
		size:          es.size,
		sortedBytes:   es.sortedBytes,
		sortedRecords: es.sortedRecords,
		sortedSHA:     es.sortedSHA,
		records:       es.records,
		garbage:       es.garbage,
		sums:          maps.Clone(es.sums),
		seen:          maps.Clone(es.seen),
		diffs:         es.diffs,
		sparse:        sparse,
	}
	if cp.sums == nil {
		cp.sums = map[string][32]byte{}
	}
	return cp
}

// ReadCount returns how many lazy on-disk evidence lookups were made.
func (es *evidenceSidecar) ReadCount() int64 {
	if es == nil {
		return 0
	}
	return es.reads.Load()
}

// liveEntries is the number of entries whose evidence the sidecar currently holds.
func (es *evidenceSidecar) liveEntries() int {
	if es == nil {
		return 0
	}
	return len(es.sums)
}

// loadEvidenceSidecar reads generation gen of dataDir's sidecar up to limit committed bytes (limit < 0: the whole
// file). Every live record is passed to visit (when not nil) in file order of its latest version. A torn last line
// (no newline, or undecodable at the very end) ends the read; an undecodable line before the end is an error.
func loadEvidenceSidecar(dataDir string, gen int, limit int64, visit func(id string, ev []entry.Evidence)) (*evidenceSidecar, error) {
	es := newEvidenceSidecar(dataDir)
	if gen <= 0 {
		return es, nil
	}
	es.gen = gen
	if idx, err := readEvidenceIndex(dataDir, gen); err == nil && idx != nil {
		es.sortedBytes = idx.SortedBytes
		es.sortedRecords = idx.SortedRecords
		es.sortedSHA = idx.SortedSHA256
		es.sparse = idx.Sparse
	} else if err != nil {
		return nil, err
	}
	f, err := os.Open(evidenceGenPath(dataDir, gen))
	if err != nil {
		return nil, fmt.Errorf("evidence sidecar: %w", err)
	}
	defer f.Close()
	live := map[string][]entry.Evidence{}
	order := []string{}
	br := bufio.NewReaderSize(f, evidenceReadBufSize)
	var off int64
	for {
		if limit >= 0 && off >= limit {
			break
		}
		line, rerr := br.ReadBytes('\n')
		if len(line) == 0 && rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			return nil, fmt.Errorf("evidence sidecar: %w", rerr)
		}
		if rerr != nil || line[len(line)-1] != '\n' {
			break // torn tail: a save crashed mid-append
		}
		if limit >= 0 && off+int64(len(line)) > limit {
			break // past the bytes state.json was written against
		}
		var rec evidenceRecord
		if err := json.Unmarshal(line, &rec); err != nil || rec.ID == "" {
			// An undecodable record is tolerated only as the very last line.
			if _, perr := br.Peek(1); perr != nil {
				break
			}
			if err == nil {
				err = errors.New("record without id")
			}
			return nil, fmt.Errorf("evidence sidecar: record at byte %d: %w", off, err)
		}
		es.records++
		if _, ok := es.sums[rec.ID]; ok {
			es.garbage++
		}
		if rec.Del {
			if _, ok := es.sums[rec.ID]; ok {
				delete(es.sums, rec.ID)
				delete(live, rec.ID)
			}
			es.garbage++
		} else {
			es.sums[rec.ID] = sha256.Sum256(line)
			if _, seen := live[rec.ID]; !seen {
				order = append(order, rec.ID)
			}
			live[rec.ID] = internStoreEvidenceRows(rec.Ev)
		}
		off += int64(len(line))
	}
	es.size = off
	if es.sortedBytes > es.size {
		// The index describes more than the committed bytes: drop it, so a lazy lookup scans the whole file.
		es.sortedBytes = 0
		es.sortedRecords = 0
		es.sortedSHA = ""
		es.sparse = nil
	}
	if visit != nil {
		for _, id := range order {
			if ev, ok := live[id]; ok {
				visit(id, ev)
			}
		}
	}
	return es, nil
}

// internStoreEvidenceRows interns the strings of decoded evidence rows (the same pool the state decoder uses).
func internStoreEvidenceRows(ev []entry.Evidence) []entry.Evidence {
	for i := range ev {
		ev[i].Source = internStr(ev[i].Source)
		ev[i].Ref = internStr(ev[i].Ref)
		ev[i].Day = internStr(ev[i].Day)
		ev[i].Speaker = internStr(ev[i].Speaker)
		ev[i].Who = internStr(ev[i].Who)
		ev[i].Role = internStr(ev[i].Role)
	}
	return ev
}

func readEvidenceIndex(dataDir string, gen int) (*evidenceIndexFile, error) {
	b, err := os.ReadFile(evidenceIdxPath(dataDir, gen))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("evidence index: %w", err)
	}
	var idx evidenceIndexFile
	if err := json.Unmarshal(b, &idx); err != nil {
		return nil, fmt.Errorf("evidence index: %w", err)
	}
	if idx.Version != evidenceIndexVersion || idx.Gen != gen {
		return nil, fmt.Errorf("evidence index: version %d gen %d does not match gen %d", idx.Version, idx.Gen, gen)
	}
	return &idx, nil
}

// evidenceSeen is the entry (and its evidence length) a live record's sum was computed from.
type evidenceSeen struct {
	e *entry.Entry
	n int
}

// evidenceFullRescanEvery bounds how many diffs may reuse remembered sums before one encodes every record again.
const evidenceFullRescanEvery = 64

// evidenceDiff is what a save must write to bring the sidecar to a set of entries.
type evidenceDiff struct {
	lines    [][]byte
	sums     map[string][32]byte
	seen     map[string]evidenceSeen
	replaced int // lines that supersede or delete a live record
	dels     int // deletion records (garbage themselves)
	encoded  int // records encoded by this diff (the rest reused a remembered sum)
}

// diff compares entries with the sidecar's live records; only records whose bytes changed (and deletions of entries
// no longer externalized) are returned. An entry is encoded only when it changed since the last diff: an entry that
// was frozen then (its generation at most that diff's frozen generation, a published copy-on-write generation) and
// is still the same pointer with the same evidence length reuses its remembered sum. frozen is the store's
// published generation as of the snapshot (0: no copy-on-write protection, every entry is encoded). full encodes
// every entry regardless, as does every evidenceFullRescanEvery-th diff.
func (es *evidenceSidecar) diff(entries map[string]*entry.Entry, frozen uint64, full bool) (*evidenceDiff, error) {
	return es.diffCtx(nil, entries, frozen, nil, full)
}

func (es *evidenceSidecar) diffCtx(ctx context.Context, entries map[string]*entry.Entry, frozen uint64, evLazy map[string]lazyEvidenceMeta, full bool) (*evidenceDiff, error) {
	es.diffs++
	if es.diffs >= evidenceFullRescanEvery {
		full = true
	}
	if full {
		es.diffs = 0
	}
	d := &evidenceDiff{sums: make(map[string][32]byte, len(es.sums))}
	es.lastEncoded = 0
	if frozen > 0 {
		d.seen = make(map[string]evidenceSeen, len(es.sums))
	}
	ids := make([]string, 0, len(entries))
	for id, e := range entries {
		if _, lazy := entryIsLazy(e, evLazy); lazy || evidenceExternal(e) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for i, id := range ids {
		if i&0xff == 0 {
			if err := ctxErr(ctx); err != nil {
				return nil, err
			}
		}
		e := entries[id]
		if _, lazy := entryIsLazy(e, evLazy); lazy {
			// Unhydrated lazy entry: its full evidence is unchanged on disk in the active generation.
			if old, ok := es.sums[id]; ok {
				d.sums[id] = old
				continue
			}
			// Fallback if sums had no entry (should not happen on committed sidecars): read from disk.
			ev, ok, err := es.lookup(id)
			if err != nil {
				return nil, fmt.Errorf("evidence sidecar: lazy read %s: %w", id, err)
			}
			if !ok || len(ev) < evidenceExternalMin {
				continue
			}
			line, err := encodeEvidenceLine(&evidenceRecord{ID: id, Ev: ev})
			if err != nil {
				return nil, fmt.Errorf("evidence sidecar: encode %s: %w", id, err)
			}
			d.encoded++
			es.lastEncoded = d.encoded
			d.sums[id] = sha256.Sum256(line)
			d.lines = append(d.lines, line)
			continue
		}
		isFrozen := frozen > 0 && e.Gen() <= frozen
		if !full && isFrozen {
			if old, ok := es.sums[id]; ok {
				if was, ok := es.seen[id]; ok && was.e == e && was.n == len(e.Evidence) {
					d.sums[id] = old
					d.seen[id] = was
					continue
				}
			}
		}
		line, err := encodeEvidenceLine(&evidenceRecord{ID: id, Ev: e.Evidence})
		if err != nil {
			return nil, fmt.Errorf("evidence sidecar: encode %s: %w", id, err)
		}
		d.encoded++
		es.lastEncoded = d.encoded
		sum := sha256.Sum256(line)
		d.sums[id] = sum
		if isFrozen {
			d.seen[id] = evidenceSeen{e: e, n: len(e.Evidence)}
		}
		if old, ok := es.sums[id]; ok && old == sum {
			continue
		} else if ok {
			d.replaced++
		}
		d.lines = append(d.lines, line)
	}
	var gone []string
	for id := range es.sums {
		if _, ok := d.sums[id]; !ok {
			gone = append(gone, id)
		}
	}
	sort.Strings(gone)
	for i, id := range gone {
		if i&0xff == 0 {
			if err := ctxErr(ctx); err != nil {
				return nil, err
			}
		}
		line, err := encodeEvidenceLine(&evidenceRecord{ID: id, Del: true})
		if err != nil {
			return nil, err
		}
		d.lines = append(d.lines, line)
		d.replaced++
		d.dels++
	}
	return d, nil
}

// needsCompaction reports whether applying d by appending would leave too much superseded data behind.
func (es *evidenceSidecar) needsCompaction(d *evidenceDiff) bool {
	if es.gen == 0 {
		return true
	}
	garbage := es.garbage + d.replaced + d.dels
	if garbage >= evidenceCompactMinGarbage && garbage*2 > es.records+len(d.lines) {
		return true
	}
	var add int64
	for _, l := range d.lines {
		add += int64(len(l))
	}
	tail := es.size - es.sortedBytes + add
	return tail >= evidenceCompactTailBytes && tail > es.sortedBytes
}

// apply brings the sidecar on disk to entries: an append of d's lines, or a compaction into a new generation when
// forced or when appending would leave too much garbage. It changes nothing when d is empty and nothing is forced.
func (es *evidenceSidecar) apply(d *evidenceDiff, entries map[string]*entry.Entry, force bool) error {
	return es.applyCtx(nil, d, entries, nil, force)
}

func (es *evidenceSidecar) applyCtx(ctx context.Context, d *evidenceDiff, entries map[string]*entry.Entry, evLazy map[string]lazyEvidenceMeta, force bool) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	if !force && len(d.lines) == 0 && es.gen > 0 {
		es.seen = d.seen
		return nil
	}
	if force || es.needsCompaction(d) {
		if err := es.compactCtx(ctx, entries, d.sums, evLazy); err != nil {
			return err
		}
		es.seen = d.seen
		return nil
	}
	es.ioMu.Lock()
	defer es.ioMu.Unlock()
	path := evidenceGenPath(es.dataDir, es.gen)
	f, err := os.OpenFile(path, os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("evidence sidecar: open for append: %w", err)
	}
	// Drop anything a crashed save appended past the committed length before appending.
	if fi, serr := f.Stat(); serr == nil && fi.Size() != es.size {
		if err := f.Truncate(es.size); err != nil {
			f.Close()
			return fmt.Errorf("evidence sidecar: truncate torn tail: %w", err)
		}
	}
	if _, err := f.Seek(es.size, io.SeekStart); err != nil {
		f.Close()
		return err
	}
	bw := bufio.NewWriterSize(f, 64*1024)
	var n int64
	for i, l := range d.lines {
		if i&0xff == 0 {
			if err := ctxErr(ctx); err != nil {
				f.Close()
				return err
			}
		}
		if _, err := bw.Write(l); err != nil {
			f.Close()
			return err
		}
		n += int64(len(l))
	}
	if err := bw.Flush(); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	es.size += n
	es.records += len(d.lines)
	es.garbage += d.replaced + d.dels
	es.sums = d.sums
	es.seen = d.seen
	es.lazyReset()
	return nil
}

// compact writes generation gen+1 holding exactly the externalized entries (sorted by id) and its sparse index.
// The previous generation is deleted only after state.json names the new one (finishCommit).
func (es *evidenceSidecar) compact(entries map[string]*entry.Entry, sums map[string][32]byte) error {
	return es.compactCtx(nil, entries, sums, nil)
}

func (es *evidenceSidecar) compactCtx(ctx context.Context, entries map[string]*entry.Entry, sums map[string][32]byte, evLazy map[string]lazyEvidenceMeta) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	dir := filepath.Join(es.dataDir, EvidenceDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	ids := make([]string, 0, len(sums))
	for id := range sums {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	next := es.gen + 1
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	bw := bufio.NewWriterSize(tmp, 256*1024)
	h := sha256.New()
	idx := &evidenceIndexFile{Version: evidenceIndexVersion, Gen: next, Every: evidenceSparseEvery}
	var off int64
	newSums := make(map[string][32]byte, len(ids))
	for i, id := range ids {
		if i&0xff == 0 {
			if err := ctxErr(ctx); err != nil {
				tmp.Close()
				return err
			}
		}
		e := entries[id]
		var ev []entry.Evidence
		if _, lazy := entryIsLazy(e, evLazy); lazy {
			got, ok, lerr := es.lookupNoCount(id)
			if lerr != nil {
				tmp.Close()
				return fmt.Errorf("evidence sidecar: compact lazy %s: %w", id, lerr)
			}
			if !ok || len(got) < evidenceExternalMin {
				continue
			}
			ev = got
		} else if evidenceExternal(e) {
			ev = e.Evidence
		} else {
			continue
		}
		line, err := encodeEvidenceLine(&evidenceRecord{ID: id, Ev: ev})
		if err != nil {
			tmp.Close()
			return err
		}
		if idx.SortedRecords%evidenceSparseEvery == 0 {
			idx.Sparse = append(idx.Sparse, evidenceSparseRef{ID: id, Off: off})
		}
		if _, err := bw.Write(line); err != nil {
			tmp.Close()
			return err
		}
		h.Write(line)
		newSums[id] = sha256.Sum256(line)
		off += int64(len(line))
		idx.SortedRecords++
	}
	if err := ctxErr(ctx); err != nil {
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
	idx.SortedBytes = off
	idx.SortedSHA256 = hex.EncodeToString(h.Sum(nil))
	if err := os.Rename(tmpName, evidenceGenPath(es.dataDir, next)); err != nil {
		return err
	}
	ib, err := json.Marshal(idx)
	if err != nil {
		return err
	}
	if err := writeAtomic(evidenceIdxPath(es.dataDir, next), ib); err != nil {
		return err
	}
	_ = SyncDir(dir)
	es.ioMu.Lock()
	es.gen = next
	es.size = off
	es.sortedBytes = off
	es.sortedRecords = idx.SortedRecords
	es.sortedSHA = idx.SortedSHA256
	es.records = idx.SortedRecords
	es.garbage = 0
	es.sums = newSums
	es.sparse = idx.Sparse
	es.lazyReset()
	es.ioMu.Unlock()
	return nil
}

// finishCommit deletes generations other than the current one once state.json names the current generation.
func (es *evidenceSidecar) finishCommit() {
	if es == nil {
		return
	}
	es.ioMu.Lock()
	gen := es.gen
	if gen > 0 {
		removeStaleEvidenceGens(es.dataDir, gen)
	}
	es.ioMu.Unlock()
}

// removeStaleEvidenceGens deletes every evidence generation file of dataDir other than keep.
func removeStaleEvidenceGens(dataDir string, keep int) {
	dir := filepath.Join(dataDir, EvidenceDirName)
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, de := range ents {
		name := de.Name()
		if de.IsDir() || !strings.HasPrefix(name, evidenceFilePrefix) {
			continue
		}
		rest := strings.TrimPrefix(name, evidenceFilePrefix)
		rest = strings.TrimSuffix(strings.TrimSuffix(rest, ".jsonl"), ".idx")
		g, err := strconv.Atoi(rest)
		if err != nil || g == keep {
			continue
		}
		_ = os.Remove(filepath.Join(dir, name))
	}
}

func (es *evidenceSidecar) lazyReset() {
	es.lazyMu.Lock()
	es.lazyReady = false
	es.lazyErr = nil
	es.tail = nil
	es.lazyMu.Unlock()
}

// lookup reads one entry's complete evidence from disk: the latest tail record when there is one, otherwise the
// sorted region through the sparse index (at most evidenceSparseEvery records scanned).
func (es *evidenceSidecar) lookup(id string) ([]entry.Evidence, bool, error) {
	if es == nil || id == "" {
		return nil, false, nil
	}
	es.ioMu.RLock()
	defer es.ioMu.RUnlock()
	if es.gen <= 0 {
		return nil, false, nil
	}
	es.reads.Add(1)
	return es.lookupRLocked(id)
}

func (es *evidenceSidecar) lookupNoCount(id string) ([]entry.Evidence, bool, error) {
	if es == nil || id == "" {
		return nil, false, nil
	}
	es.ioMu.RLock()
	defer es.ioMu.RUnlock()
	if es.gen <= 0 {
		return nil, false, nil
	}
	return es.lookupRLocked(id)
}

func (es *evidenceSidecar) lookupRLocked(id string) ([]entry.Evidence, bool, error) {
	if err := es.ensureLazy(); err != nil {
		return nil, false, err
	}
	if off, ok := es.tail[id]; ok {
		if off < 0 {
			return nil, false, nil
		}
		rec, err := es.readRecordAt(off)
		if err != nil {
			return nil, false, err
		}
		if rec.ID != id || rec.Del {
			return nil, false, nil
		}
		return rec.Ev[:len(rec.Ev):len(rec.Ev)], true, nil
	}
	if es.sortedBytes == 0 {
		return nil, false, nil
	}
	if len(es.sparse) == 0 {
		return nil, false, fmt.Errorf("evidence sidecar: missing sparse index for gen %d (sorted_bytes=%d)", es.gen, es.sortedBytes)
	}
	i := sort.Search(len(es.sparse), func(i int) bool { return es.sparse[i].ID > id }) - 1
	if i < 0 {
		return nil, false, nil
	}
	f, err := os.Open(evidenceGenPath(es.dataDir, es.gen))
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	if fi, serr := f.Stat(); serr != nil {
		return nil, false, serr
	} else if fi.Size() < es.size {
		return nil, false, fmt.Errorf("evidence sidecar: file truncated (size=%d < committed=%d)", fi.Size(), es.size)
	}
	start := es.sparse[i].Off
	br := evidenceReaderPool.Get().(*bufio.Reader)
	br.Reset(io.NewSectionReader(f, start, es.sortedBytes-start))
	defer func() {
		br.Reset(nil)
		evidenceReaderPool.Put(br)
	}()
	for n := 0; n < evidenceSparseEvery; n++ {
		line, rerr := br.ReadBytes('\n')
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			return nil, false, fmt.Errorf("evidence sidecar: read: %w", rerr)
		}
		if len(line) == 0 {
			if rerr != nil {
				break
			}
			continue
		}
		if line[len(line)-1] != '\n' {
			return nil, false, fmt.Errorf("evidence sidecar: truncated record in sorted block %d", i)
		}
		var rec evidenceRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			return nil, false, fmt.Errorf("evidence sidecar: %w", err)
		}
		if rec.ID == id {
			if rec.Del {
				return nil, false, nil
			}
			ev := internStoreEvidenceRows(rec.Ev)
			return ev[:len(ev):len(ev)], true, nil
		}
		if rec.ID > id || rerr != nil {
			break
		}
	}
	return nil, false, nil
}

func (es *evidenceSidecar) ensureLazy() error {
	es.lazyMu.Lock()
	defer es.lazyMu.Unlock()
	if es.lazyReady {
		return nil
	}
	if es.sortedBytes > 0 && len(es.sparse) == 0 && es.gen > 0 {
		idx, err := readEvidenceIndex(es.dataDir, es.gen)
		if err != nil {
			es.lazyErr = err
			return err
		}
		if idx == nil || idx.SortedBytes != es.sortedBytes || len(idx.Sparse) == 0 {
			err = fmt.Errorf("evidence sidecar: sparse index missing or mismatched for gen %d (want sorted_bytes=%d)", es.gen, es.sortedBytes)
			es.lazyErr = err
			return err
		}
		es.sparse = idx.Sparse
	}
	tail := map[string]int64{}
	if es.size > es.sortedBytes {
		f, err := os.Open(evidenceGenPath(es.dataDir, es.gen))
		if err != nil {
			es.lazyErr = err
			return err
		}
		defer f.Close()
		br := bufio.NewReaderSize(io.NewSectionReader(f, es.sortedBytes, es.size-es.sortedBytes), evidenceReadBufSize)
		off := es.sortedBytes
		for {
			line, rerr := br.ReadBytes('\n')
			if len(line) > 0 && line[len(line)-1] == '\n' {
				var head struct {
					ID  string `json:"id"`
					Del bool   `json:"del"`
				}
				if err := json.Unmarshal(line, &head); err == nil && head.ID != "" {
					if head.Del {
						tail[head.ID] = -1
					} else {
						tail[head.ID] = off
					}
				}
				off += int64(len(line))
			}
			if rerr != nil {
				if !errors.Is(rerr, io.EOF) {
					es.lazyErr = rerr
					return rerr
				}
				break
			}
		}
	}
	es.tail = tail
	es.lazyErr = nil
	es.lazyReady = true
	return nil
}

func (es *evidenceSidecar) readRecordAt(off int64) (*evidenceRecord, error) {
	f, err := os.Open(evidenceGenPath(es.dataDir, es.gen))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi, serr := f.Stat(); serr != nil {
		return nil, serr
	} else if fi.Size() < es.size {
		return nil, fmt.Errorf("evidence sidecar: file truncated (size=%d < committed=%d)", fi.Size(), es.size)
	}
	return es.readRecordFromFileAt(f, off)
}

var evidenceReaderPool = sync.Pool{
	New: func() any {
		return bufio.NewReaderSize(nil, 64*1024)
	},
}

func (es *evidenceSidecar) readRecordFromFileAt(f *os.File, off int64) (*evidenceRecord, error) {
	br := evidenceReaderPool.Get().(*bufio.Reader)
	br.Reset(io.NewSectionReader(f, off, es.size-off))
	defer func() {
		br.Reset(nil)
		evidenceReaderPool.Put(br)
	}()
	line, rerr := br.ReadBytes('\n')
	if rerr != nil && !errors.Is(rerr, io.EOF) {
		return nil, fmt.Errorf("evidence sidecar: read at %d: %w", off, rerr)
	}
	if len(line) == 0 {
		if rerr != nil {
			return nil, rerr
		}
		return nil, io.EOF
	}
	if line[len(line)-1] != '\n' {
		return nil, fmt.Errorf("evidence sidecar: truncated record at %d", off)
	}
	var rec evidenceRecord
	if err := json.Unmarshal(line, &rec); err != nil {
		return nil, fmt.Errorf("evidence sidecar: %w", err)
	}
	rec.Ev = internStoreEvidenceRows(rec.Ev)
	return &rec, nil
}

// lookupBatch resolves a batch of entry IDs with a single file open, coalescing sorted-region
// sparse blocks so multiple IDs sharing one block are scanned once. Safe for concurrent readers.
func (es *evidenceSidecar) lookupBatch(ids []string) (map[string][]entry.Evidence, error) {
	if es == nil || len(ids) == 0 {
		return nil, nil
	}
	es.ioMu.RLock()
	defer es.ioMu.RUnlock()
	if es.gen <= 0 {
		return nil, nil
	}
	if err := es.ensureLazy(); err != nil {
		return nil, err
	}
	f, err := os.Open(evidenceGenPath(es.dataDir, es.gen))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi, serr := f.Stat(); serr != nil {
		return nil, serr
	} else if fi.Size() < es.size {
		return nil, fmt.Errorf("evidence sidecar: file truncated (size=%d < committed=%d)", fi.Size(), es.size)
	}

	out := make(map[string][]entry.Evidence, len(ids))
	type blockReq struct {
		blockIdx int
		ids      []string
	}
	var sortedIDs []string
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		if off, ok := es.tail[id]; ok {
			if off < 0 {
				continue
			}
			es.reads.Add(1)
			rec, rerr := es.readRecordFromFileAt(f, off)
			if rerr != nil {
				return out, rerr
			}
			if rec.ID == id && !rec.Del {
				out[id] = rec.Ev[:len(rec.Ev):len(rec.Ev)]
			}
			continue
		}
		sortedIDs = append(sortedIDs, id)
	}
	if len(sortedIDs) == 0 || es.sortedBytes == 0 {
		return out, nil
	}
	if len(es.sparse) == 0 {
		return out, fmt.Errorf("evidence sidecar: missing sparse index for gen %d (sorted_bytes=%d)", es.gen, es.sortedBytes)
	}
	sort.Strings(sortedIDs)

	var blocks []blockReq
	for _, id := range sortedIDs {
		idx := sort.Search(len(es.sparse), func(i int) bool { return es.sparse[i].ID > id }) - 1
		if idx < 0 {
			continue
		}
		if len(blocks) > 0 && blocks[len(blocks)-1].blockIdx == idx {
			blocks[len(blocks)-1].ids = append(blocks[len(blocks)-1].ids, id)
		} else {
			blocks = append(blocks, blockReq{blockIdx: idx, ids: []string{id}})
		}
	}

	br := evidenceReaderPool.Get().(*bufio.Reader)
	defer func() {
		br.Reset(nil)
		evidenceReaderPool.Put(br)
	}()
	for _, blk := range blocks {
		es.reads.Add(1)
		start := es.sparse[blk.blockIdx].Off
		br.Reset(io.NewSectionReader(f, start, es.sortedBytes-start))
		want := blk.ids
		pos := 0
		for n := 0; n < evidenceSparseEvery && pos < len(want); n++ {
			line, rerr := br.ReadBytes('\n')
			if rerr != nil && !errors.Is(rerr, io.EOF) {
				return out, fmt.Errorf("evidence sidecar: batch read: %w", rerr)
			}
			if len(line) == 0 {
				if rerr != nil {
					break
				}
				continue
			}
			if line[len(line)-1] != '\n' {
				return out, fmt.Errorf("evidence sidecar: truncated record in sorted block %d", blk.blockIdx)
			}
			var rec evidenceRecord
			if uerr := json.Unmarshal(line, &rec); uerr != nil {
				return out, fmt.Errorf("evidence sidecar: %w", uerr)
			}
			for pos < len(want) && want[pos] < rec.ID {
				pos++
			}
			if pos < len(want) && rec.ID == want[pos] {
				if !rec.Del {
					ev := internStoreEvidenceRows(rec.Ev)
					out[rec.ID] = ev[:len(ev):len(ev)]
				}
				pos++
			}
			if pos >= len(want) || rec.ID > want[len(want)-1] || rerr != nil {
				break
			}
		}
	}
	return out, nil
}

// streamLazy streams all live records matching want (nil means all) directly without buffering
// the full sidecar map in memory. Lock order: es.ioMu.RLock -> es.lazyMu.Lock.
// Callbacks run while es.ioMu.RLock is held and MUST NOT re-enter State write paths or evSidecar.
func (es *evidenceSidecar) streamLazy(want func(id string) bool, visit func(id string, ev []entry.Evidence)) error {
	if es == nil || visit == nil {
		return nil
	}
	es.ioMu.RLock()
	defer es.ioMu.RUnlock()
	if es.gen <= 0 {
		return nil
	}
	if err := es.ensureLazy(); err != nil {
		return err
	}
	f, err := os.Open(evidenceGenPath(es.dataDir, es.gen))
	if err != nil {
		return err
	}
	defer f.Close()
	if fi, serr := f.Stat(); serr != nil {
		return serr
	} else if fi.Size() < es.size {
		return fmt.Errorf("evidence sidecar: file truncated (size=%d < committed=%d)", fi.Size(), es.size)
	}

	if es.sortedBytes > 0 {
		br := bufio.NewReaderSize(io.NewSectionReader(f, 0, es.sortedBytes), evidenceReadBufSize)
		for {
			line, rerr := br.ReadBytes('\n')
			if rerr != nil && !errors.Is(rerr, io.EOF) {
				return fmt.Errorf("evidence sidecar: stream read: %w", rerr)
			}
			if len(line) > 0 {
				if line[len(line)-1] != '\n' {
					return fmt.Errorf("evidence sidecar: truncated record line during stream")
				}
				var head struct {
					ID  string `json:"id"`
					Del bool   `json:"del"`
				}
				if uerr := json.Unmarshal(line, &head); uerr != nil {
					return fmt.Errorf("evidence sidecar: corrupt record header during stream: %w", uerr)
				}
				if head.ID != "" && !head.Del {
					if _, shadowed := es.tail[head.ID]; !shadowed && (want == nil || want(head.ID)) {
						var rec evidenceRecord
						if uerr := json.Unmarshal(line, &rec); uerr != nil {
							return fmt.Errorf("evidence sidecar: corrupt record %s during stream: %w", head.ID, uerr)
						}
						if !rec.Del {
							ev := internStoreEvidenceRows(rec.Ev)
							visit(rec.ID, ev[:len(ev):len(ev)])
						}
					}
				}
			}
			if rerr != nil {
				break
			}
		}
	}
	for id, off := range es.tail {
		if off < 0 || (want != nil && !want(id)) {
			continue
		}
		rec, rerr := es.readRecordFromFileAt(f, off)
		if rerr != nil {
			return rerr
		}
		if rec.ID == id && !rec.Del {
			visit(id, rec.Ev[:len(rec.Ev):len(rec.Ev)])
		}
	}
	return nil
}

// EntryEvidence returns e's complete evidence. It is e.Evidence itself unless s was loaded with lazy evidence and e
// carries only its representative row, in which case the rows are read from the active serve transient cache or
// from the evidence sidecar on demand (one sparse-index lookup). Returned slices are capacity-capped so callers
// appending to a returned slice never mutate a shared transient backing array. Safe for concurrent readers.
func (s *State) EntryEvidence(e *entry.Entry) []entry.Evidence {
	if e == nil {
		return nil
	}
	if s == nil || s.evLazy == nil || s.evSidecar == nil {
		return e.Evidence
	}
	meta, lazy := entryIsLazy(e, s.evLazy)
	if !lazy || meta.count <= len(e.Evidence) {
		return e.Evidence
	}
	if cached, ok := s.transient.lookupEv(e.ID); ok {
		return cached
	}
	ev, ok, err := s.evSidecar.lookup(e.ID)
	if err != nil {
		log.Printf("enkeep-memory: evidence sidecar lookup %s failed: %v", e.ID, err)
		return e.Evidence
	}
	if !ok {
		return e.Evidence
	}
	ev = ev[:len(ev):len(ev)]
	s.transient.storeEv(e.ID, ev)
	return ev
}

// ForEachEntryEvidence visits every entry matching filter (nil means all non-nil entries) with its
// complete evidence slice. Under lazy evidence mode, externalized entries are streamed in a single
// sequential pass without building a large in-memory map, keeping peak heap minimal.
//
// Contract: fn runs while the evidence sidecar read lock (es.ioMu.RLock) may be held; callbacks MUST
// NOT re-enter State write paths or evSidecar mutations. Callers that must abort on sidecar I/O or
// corruption errors should call ForEachEntryEvidenceE instead.
func (s *State) ForEachEntryEvidence(filter func(e *entry.Entry) bool, fn func(e *entry.Entry, ev []entry.Evidence)) {
	if err := s.ForEachEntryEvidenceE(filter, fn); err != nil {
		log.Printf("enkeep-memory: evidence sidecar stream failed: %v", err)
	}
}

// ForEachEntryEvidenceE is ForEachEntryEvidence returning any sidecar I/O or corruption error
// encountered while streaming externalized entries, instead of silently falling back to single-row
// representative slices.
//
// Contract: fn runs while es.ioMu.RLock may be held and MUST NOT re-enter State write paths or evSidecar.
func (s *State) ForEachEntryEvidenceE(filter func(e *entry.Entry) bool, fn func(e *entry.Entry, ev []entry.Evidence)) error {
	if s == nil || fn == nil || len(s.Entries) == 0 {
		return nil
	}
	var lazyWant map[string]*entry.Entry
	for id, e := range s.Entries {
		if e == nil || (filter != nil && !filter(e)) {
			continue
		}
		if meta, lazy := entryIsLazy(e, s.evLazy); lazy && meta.count > len(e.Evidence) && s.evSidecar != nil {
			if cached, ok := s.transient.lookupEv(id); ok {
				fn(e, cached)
				continue
			}
			if lazyWant == nil {
				lazyWant = map[string]*entry.Entry{}
			}
			lazyWant[id] = e
			continue
		}
		fn(e, e.Evidence)
	}
	if len(lazyWant) == 0 {
		return nil
	}
	visited := make(map[string]bool, len(lazyWant))
	if err := s.evSidecar.streamLazy(
		func(id string) bool { _, ok := lazyWant[id]; return ok },
		func(id string, ev []entry.Evidence) {
			if e := lazyWant[id]; e != nil {
				visited[id] = true
				fn(e, ev)
			}
		},
	); err != nil {
		return err
	}
	for id, e := range lazyWant {
		if !visited[id] {
			fn(e, e.Evidence)
		}
	}
	return nil
}

// EntrySelfFact reports entry.SelfFact(e) in O(1) without reading the evidence sidecar on disk.
func (s *State) EntrySelfFact(e *entry.Entry) bool {
	if e == nil {
		return false
	}
	if s != nil {
		if meta, lazy := entryIsLazy(e, s.evLazy); lazy {
			return entry.SelfFactWithFlag(e, meta.flags&lazyEvHasSelfFactQuote != 0)
		}
	}
	return entry.SelfFact(e)
}

// EntryPersonFact reports entry.PersonFact(e) in O(1) without reading the evidence sidecar on disk.
func (s *State) EntryPersonFact(e *entry.Entry) bool {
	if e == nil {
		return false
	}
	if s != nil {
		if meta, lazy := entryIsLazy(e, s.evLazy); lazy {
			return entry.PersonFactWithFlag(e, meta.flags&lazyEvHasPersonFactQuote != 0)
		}
	}
	return entry.PersonFact(e)
}

// EntryHard reports entry.Hard(e) in O(1) without reading the evidence sidecar on disk.
func (s *State) EntryHard(e *entry.Entry) bool {
	if e == nil {
		return false
	}
	if s != nil {
		if meta, lazy := entryIsLazy(e, s.evLazy); lazy {
			return entry.HardWithFlag(e, meta.flags&lazyEvHardMultiDay != 0)
		}
	}
	return entry.Hard(e)
}

// EntryScore reports entry.Score(e) in O(1) without reading the evidence sidecar on disk.
func (s *State) EntryScore(e *entry.Entry) int {
	if e == nil {
		return 0
	}
	if s != nil {
		if meta, lazy := entryIsLazy(e, s.evLazy); lazy {
			return entry.ScoreWithCorrectionDays(e, int(meta.selfCorrDays))
		}
	}
	return entry.Score(e)
}

// EntryIsUntrustedAgentOnly reports entry.IsUntrustedAgentOnly(e) in O(1) without touching disk.
func (s *State) EntryIsUntrustedAgentOnly(e *entry.Entry) bool {
	if e == nil {
		return false
	}
	if s != nil {
		if meta, lazy := entryIsLazy(e, s.evLazy); lazy {
			return entry.IsUntrustedAgentOnlyWithFlag(e, meta.count > 0, meta.flags&lazyEvAllUntrustedAgent != 0)
		}
	}
	return entry.IsUntrustedAgentOnly(e)
}

// EntryClockOf reports entry.ClockOf(e) in O(1) without touching disk.
func (s *State) EntryClockOf(e *entry.Entry) entry.ClockKind {
	if e == nil {
		return entry.ClockEphemeral
	}
	if s != nil {
		if meta, lazy := entryIsLazy(e, s.evLazy); lazy {
			return entry.ClockOfWithFlags(e, meta.flags&lazyEvHasSelfFactQuote != 0, meta.flags&lazyEvHasDirectSelfAuth != 0)
		}
	}
	return entry.ClockOf(e)
}

// EntryHasDirectSelfCorrection reports entry.HasDirectSelfCorrection(e) in O(1) without touching disk.
func (s *State) EntryHasDirectSelfCorrection(e *entry.Entry) bool {
	if e == nil {
		return false
	}
	if s != nil {
		if meta, lazy := entryIsLazy(e, s.evLazy); lazy {
			return entry.HasDirectSelfCorrectionWithFlag(e, meta.flags&lazyEvHasDirectSelfCorr != 0)
		}
	}
	return entry.HasDirectSelfCorrection(e)
}

// EntryBand0ExclusionReason reports entry.Band0ExclusionReason(e) in O(1) without touching disk.
func (s *State) EntryBand0ExclusionReason(e *entry.Entry) string {
	if e == nil {
		return entry.Band0ExcludeInactive
	}
	if s != nil {
		if meta, lazy := entryIsLazy(e, s.evLazy); lazy {
			return entry.Band0ExclusionReasonWithFlag(e, meta.flags&lazyEvHasDirectSelfCorr != 0)
		}
	}
	return entry.Band0ExclusionReason(e)
}

// EntryPassesBand0SecondaryGate reports entry.PassesBand0SecondaryGate(e) in O(1) without touching disk.
func (s *State) EntryPassesBand0SecondaryGate(e *entry.Entry) bool {
	return s.EntryBand0ExclusionReason(e) == ""
}

// EntryAllHistoryEvidence reports whether e has at least one evidence row and every row has Era == EraHistory,
// in O(1) without reading the evidence sidecar on disk.
func (s *State) EntryAllHistoryEvidence(e *entry.Entry) bool {
	if e == nil {
		return false
	}
	if s != nil {
		if meta, lazy := entryIsLazy(e, s.evLazy); lazy {
			return meta.count > 0 && meta.flags&lazyEvAllHistory != 0
		}
	}
	if len(e.Evidence) == 0 {
		return false
	}
	for _, ev := range e.Evidence {
		if ev.Era != entry.EraHistory {
			return false
		}
	}
	return true
}

// EntryAllS3S4Evidence reports whether e is not user-owned, has at least one evidence row, and every row
// comes solely from SrcAgent or SrcTools, in O(1) without reading the evidence sidecar on disk.
func (s *State) EntryAllS3S4Evidence(e *entry.Entry) bool {
	if e == nil || entry.IsTrueUserOwned(e) {
		return false
	}
	if s != nil {
		if meta, lazy := entryIsLazy(e, s.evLazy); lazy {
			return meta.count > 0 && meta.flags&lazyEvAllS3S4 != 0
		}
	}
	if len(e.Evidence) == 0 {
		return false
	}
	for _, ev := range e.Evidence {
		if ev.Source != entry.SrcAgent && ev.Source != entry.SrcTools {
			return false
		}
	}
	return true
}

// EntryEvidenceHasQuote reports whether any evidence row of e satisfies ev.HasQuote() in O(1) without disk I/O.
// EntryResidentEvidence returns ONLY the in-memory resident evidence slice of e without
// consulting the lazy evidence sidecar on disk. Callers MUST only use this for O(1)
// negative short-circuits (followed by EntryEvidence when inconclusive) or fingerprints
// that separately hash EntryEvidenceCount and EntryEvidenceLazySeen.
func (s *State) EntryResidentEvidence(e *entry.Entry) []entry.Evidence {
	if e == nil {
		return nil
	}
	return e.Evidence
}

func (s *State) EntryEvidenceHasQuote(e *entry.Entry) bool {
	if e == nil {
		return false
	}
	if s != nil {
		if meta, lazy := entryIsLazy(e, s.evLazy); lazy {
			return meta.flags&lazyEvHasQuote != 0
		}
	}
	for _, ev := range e.Evidence {
		if ev.HasQuote() {
			return true
		}
	}
	return false
}

// EntryEvidenceMinDay returns the lexicographically smallest 10-character (YYYY-MM-DD) ev.Day
// across all evidence rows of e in O(1) without reading the evidence sidecar on disk.
func (s *State) EntryEvidenceMinDay(e *entry.Entry) string {
	if e == nil {
		return ""
	}
	if s != nil {
		if meta, lazy := entryIsLazy(e, s.evLazy); lazy {
			return meta.minDay
		}
	}
	best := ""
	for _, ev := range e.Evidence {
		if len(ev.Day) == 10 && (best == "" || ev.Day < best) {
			best = ev.Day
		}
	}
	return best
}

// EntryHasSrcAgentSelfEvidence reports whether e carries at least one SrcAgent self-line evidence row
// (used by TemplateQuotes to skip lazy entries with zero S3 self lines without touching disk).
func (s *State) EntryHasSrcAgentSelfEvidence(e *entry.Entry) bool {
	if e == nil {
		return false
	}
	if s != nil {
		if meta, lazy := entryIsLazy(e, s.evLazy); lazy {
			return meta.flags&lazyEvHasSrcAgentSelf != 0
		}
	}
	for _, ev := range e.Evidence {
		if ev.Source == entry.SrcAgent && entry.SelfLineEvidence(ev) {
			return true
		}
	}
	return false
}

// EntryEvidenceCount returns the complete evidence row count of e without reading the evidence sidecar on disk.
func (s *State) EntryEvidenceCount(e *entry.Entry) int {
	if e == nil {
		return 0
	}
	if s != nil {
		if meta, lazy := entryIsLazy(e, s.evLazy); lazy {
			return meta.count
		}
	}
	return len(e.Evidence)
}

// EntryEvidenceDays returns the number of distinct non-empty evidence days of e without reading the evidence sidecar on disk.
func (s *State) EntryEvidenceDays(e *entry.Entry) int {
	if e == nil {
		return 0
	}
	if s != nil {
		if meta, lazy := entryIsLazy(e, s.evLazy); lazy {
			return meta.days
		}
	}
	return distinctEvidenceDays(e.Evidence)
}

// EntryEvidenceYearCounts invokes fn for each distinct 4-digit evidence year and its row count
// without reading the evidence sidecar on disk when e is lazily loaded.
func (s *State) EntryEvidenceYearCounts(e *entry.Entry, fn func(year string, count int)) {
	if e == nil || fn == nil {
		return
	}
	if s != nil {
		if meta, lazy := entryIsLazy(e, s.evLazy); lazy {
			if meta.yearCounts != nil {
				for y, n := range meta.yearCounts {
					fn(y, n)
				}
				return
			}
			if meta.singleYear != "" && meta.singleCnt > 0 {
				fn(meta.singleYear, meta.singleCnt)
			}
			return
		}
	}
	var singleYear string
	singleCnt := 0
	var multi map[string]int
	for _, ev := range e.Evidence {
		y := evidenceYearPrefix(ev.Day)
		if y == "" {
			continue
		}
		if multi != nil {
			multi[y]++
			continue
		}
		if singleYear == "" {
			singleYear = y
			singleCnt = 1
			continue
		}
		if singleYear == y {
			singleCnt++
			continue
		}
		multi = map[string]int{singleYear: singleCnt, y: 1}
		singleYear = ""
		singleCnt = 0
	}
	if multi != nil {
		for y, n := range multi {
			fn(y, n)
		}
		return
	}
	if singleYear != "" && singleCnt > 0 {
		fn(singleYear, singleCnt)
	}
}

// IsEvidenceLazy reports whether e currently holds only a representative row with complete evidence on disk.
func (s *State) IsEvidenceLazy(e *entry.Entry) bool {
	if s == nil || e == nil {
		return false
	}
	_, lazy := entryIsLazy(e, s.evLazy)
	return lazy
}

// HasLazyEvidence reports whether s currently tracks any lazily externalized entries.
func (s *State) HasLazyEvidence() bool {
	return s != nil && len(s.evLazy) > 0 && s.evSidecar != nil
}

// ClaimsReadable validates c (defaulting to e.Claims when c is nil) against e's full evidence digest
// without reading the evidence sidecar on disk for lazy entries.
func (s *State) ClaimsReadable(e *entry.Entry, c *entry.Claims) (bool, string) {
	if c == nil && e != nil {
		c = e.Claims
	}
	if e == nil {
		return c.ReadableFor(nil)
	}
	if s != nil {
		if meta, lazy := entryIsLazy(e, s.evLazy); lazy {
			return c.ReadableForDigest(meta.seen)
		}
	}
	return c.ReadableFor(e.Evidence)
}

// EntryBestEvidenceAuthorityWeight returns the highest ev.Authority.Weight() across all
// evidence rows of e (or -1 if no row sets Authority) with zero sidecar disk I/O for lazy entries.
func (s *State) EntryBestEvidenceAuthorityWeight(e *entry.Entry) int {
	if e == nil {
		return -1
	}
	if s != nil {
		if meta, lazy := entryIsLazy(e, s.evLazy); lazy {
			return meta.bestAuthWeight
		}
	}
	best := -1
	for _, ev := range e.Evidence {
		if ev.Authority != "" {
			if w := ev.Authority.Weight(); w > best {
				best = w
			}
		}
	}
	return best
}

// EntryEvidenceAllReported reports whether e has at least one evidence row and every row is
// reported or third-party attributed, with zero sidecar disk I/O for lazy entries.
func (s *State) EntryEvidenceAllReported(e *entry.Entry) bool {
	if e == nil {
		return false
	}
	if s != nil {
		if meta, lazy := entryIsLazy(e, s.evLazy); lazy {
			return meta.allReported
		}
	}
	if len(e.Evidence) == 0 {
		return false
	}
	for _, ev := range e.Evidence {
		if !ev.Reported && ev.Authority != entry.AuthReportedByOther {
			return false
		}
	}
	return true
}

// EntryEvidenceLazySeen returns the precomputed ClaimsSeenDigest for a lazy entry ("" and false when hydrated).
func (s *State) EntryEvidenceLazySeen(e *entry.Entry) (string, bool) {
	if s == nil || e == nil {
		return "", false
	}
	meta, lazy := entryIsLazy(e, s.evLazy)
	if !lazy {
		return "", false
	}
	return meta.seen, true
}

// EvidenceDiskReads returns how many lazy evidence lookups went to disk for s (0 when evidence is in memory).
func (s *State) EvidenceDiskReads() int64 {
	if s == nil || s.evSidecar == nil {
		return 0
	}
	return s.evSidecar.ReadCount()
}

// evidenceFileSHA256 hashes the committed bytes of the current generation (for the manifest at migration).
func evidenceFileSHA256(dataDir string, gen int, size int64) (string, error) {
	if gen <= 0 {
		return "", nil
	}
	f, err := os.Open(evidenceGenPath(dataDir, gen))
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, io.LimitReader(f, size)); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
