package store

// Sharded hot-entry and member-summary sidecars (split layout, reader version 5).
//
// In reader version 5, state.json holds only the slim control core and lightweight metadata, while
// hot entries and their read-only MemberSummary projections live in two append-only generation
// sidecars under entries/:
//
//	entries/hot-entries-gen-<N>.jsonl     {"id":"...","e":{...}} | {"id":"...","del":true}
//	entries/hot-entries-gen-<N>.idx       EKIX sparse binary index over the sorted compacted prefix
//	entries/member-summary-gen-<N>.jsonl  {"id":"...","ms":{...}} | {"id":"...","del":true}
//	entries/member-summary-gen-<N>.idx    EKIX sparse binary index over the sorted compacted prefix
//
// In hot-entries-gen-<N>.jsonl, MemberSummary is always omitted (it lives exclusively in
// member-summary-gen-<N>.jsonl) and Evidence follows the same representative-row + ev_ext/ev_cnt
// contract as earlier split layouts.
//
// Incremental saves append only changed or deleted records to the active generation; compaction
// rewrites a fresh ID-sorted generation plus its EKIX binary index and removes stale generations
// only after state.json commits the new generation in split_core (finishCommit).
//
// Unloaded/slimmed entries in serve mode (msLazy / coldLazy) never overwrite their persisted bytes
// on Save or compaction: diffCtx preserves their existing checksums without encoding, and
// compactCtx copies their exact raw JSONL lines from the previous generation in O(1) extra memory.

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
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

const (
	// EntriesDirName is the directory (under the data directory) holding sharded hot-entry and
	// member-summary sidecars in split reader version 5.
	EntriesDirName = "entries"

	hotEntriesFilePrefix    = "hot-entries-gen-"
	memberSummaryFilePrefix = "member-summary-gen-"

	entryCompactTailBytes = 32 << 20
	entryReadBufSize      = 256 * 1024
)

var entryCompactMinGarbage = 2048

func hotEntriesGenName(gen int) string {
	return hotEntriesFilePrefix + strconv.Itoa(gen) + ".jsonl"
}

func hotEntriesGenPath(dataDir string, gen int) string {
	return filepath.Join(dataDir, EntriesDirName, hotEntriesGenName(gen))
}

// HotEntriesGenPath returns the path to entries/hot-entries-gen-<gen>.jsonl under dataDir.
func HotEntriesGenPath(dataDir string, gen int) string {
	return hotEntriesGenPath(dataDir, gen)
}

func hotEntriesIdxPath(dataDir string, gen int) string {
	return filepath.Join(dataDir, EntriesDirName, hotEntriesFilePrefix+strconv.Itoa(gen)+".idx")
}

func memberSummaryGenName(gen int) string {
	return memberSummaryFilePrefix + strconv.Itoa(gen) + ".jsonl"
}

func memberSummaryGenPath(dataDir string, gen int) string {
	return filepath.Join(dataDir, EntriesDirName, memberSummaryGenName(gen))
}

func memberSummaryIdxPath(dataDir string, gen int) string {
	return filepath.Join(dataDir, EntriesDirName, memberSummaryFilePrefix+strconv.Itoa(gen)+".idx")
}

// hotEntryDiskView is how an entry is encoded into entries/hot-entries-gen-<N>.jsonl:
// MemberSummary is always omitted (stored separately in member-summary-gen-<N>.jsonl), and
// externalized Evidence is cut to its latest representative row with ev_ext/ev_cnt markers.
type hotEntryDiskView struct {
	*entry.Entry
	Evidence      []entry.Evidence     `json:"evidence"`
	MemberSummary *entry.MemberSummary `json:"member_summary,omitempty"`
	EvExt         bool                 `json:"ev_ext,omitempty"`
	EvCnt         int                  `json:"ev_cnt,omitempty"`
}

func persistHotEntryView(e *entry.Entry, evLazy map[string]lazyEvidenceMeta) *hotEntryDiskView {
	return persistHotEntryViewFor(e, e, evLazy)
}

func persistHotEntryViewFor(diskE, stateE *entry.Entry, evLazy map[string]lazyEvidenceMeta) *hotEntryDiskView {
	if diskE == nil {
		return nil
	}
	if meta, lazy := entryIsLazy(stateE, evLazy); lazy {
		rep := diskE.Evidence
		if len(rep) > 1 {
			rep = rep[len(rep)-1:]
		}
		return &hotEntryDiskView{Entry: diskE, Evidence: rep, EvExt: true, EvCnt: meta.count}
	}
	if evidenceExternal(diskE) {
		n := len(diskE.Evidence)
		return &hotEntryDiskView{Entry: diskE, Evidence: diskE.Evidence[n-1:], EvExt: true, EvCnt: n}
	}
	return &hotEntryDiskView{Entry: diskE, Evidence: diskE.Evidence}
}

type hotEntryEncodeRecord struct {
	ID    string            `json:"id"`
	Entry *hotEntryDiskView `json:"e,omitempty"`
	Del   bool              `json:"del,omitempty"`
}

type hotEntryDecodeRecord struct {
	ID    string       `json:"id"`
	Entry *entry.Entry `json:"e,omitempty"`
	Del   bool         `json:"del,omitempty"`
}

type memberSummaryRecord struct {
	ID  string               `json:"id"`
	MS  *entry.MemberSummary `json:"ms,omitempty"`
	Del bool                 `json:"del,omitempty"`
}

type entryTailLoc struct {
	off    int64
	length int
	del    bool
}

func encodeHotEntryLine(rec *hotEntryEncodeRecord) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(rec); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func encodeMemberSummaryLine(rec *memberSummaryRecord) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(rec); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func internDecodedEntry(e *entry.Entry) {
	if e == nil {
		return
	}
	InternEntry(e)
}

func removeStaleEntriesGens(dataDir, prefix string, keep int) {
	dir := filepath.Join(dataDir, EntriesDirName)
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, de := range ents {
		name := de.Name()
		if de.IsDir() || !strings.HasPrefix(name, prefix) {
			continue
		}
		rest := strings.TrimPrefix(name, prefix)
		rest = strings.TrimSuffix(strings.TrimSuffix(rest, ".jsonl"), ".idx")
		g, err := strconv.Atoi(rest)
		if err != nil || g == keep {
			continue
		}
		_ = os.Remove(filepath.Join(dir, name))
	}
}

// rawSidecarCursor streams raw JSONL lines from a previous generation during compaction so
// untouched lazy entries preserve their exact on-disk bytes in O(1) extra memory.
type rawSidecarCursor struct {
	f         *os.File
	br        *bufio.Reader
	tail      map[string][]byte // id -> raw line (nil means deleted in tail)
	curID     string
	curLine   []byte
	sortedEOF bool
}

func openRawSidecarCursor(path string, sortedBytes, size int64) (*rawSidecarCursor, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if sortedBytes < 0 || sortedBytes > size {
		sortedBytes = 0
	}
	c := &rawSidecarCursor{
		f:    f,
		tail: map[string][]byte{},
	}
	if size > sortedBytes {
		tbr := bufio.NewReaderSize(io.NewSectionReader(f, sortedBytes, size-sortedBytes), entryReadBufSize)
		for {
			line, rerr := tbr.ReadBytes('\n')
			if len(line) > 0 && line[len(line)-1] == '\n' {
				var head struct {
					ID  string `json:"id"`
					Del bool   `json:"del"`
				}
				if err := json.Unmarshal(line, &head); err == nil && head.ID != "" {
					if head.Del {
						c.tail[head.ID] = nil
					} else {
						cp := make([]byte, len(line))
						copy(cp, line)
						c.tail[head.ID] = cp
					}
				}
			}
			if rerr != nil {
				break
			}
		}
	}
	if sortedBytes > 0 {
		c.br = bufio.NewReaderSize(io.NewSectionReader(f, 0, sortedBytes), entryReadBufSize)
		if err := c.advance(); err != nil {
			_ = f.Close()
			return nil, err
		}
	} else {
		c.sortedEOF = true
	}
	return c, nil
}

func (c *rawSidecarCursor) close() {
	if c != nil && c.f != nil {
		_ = c.f.Close()
		c.f = nil
	}
}

func (c *rawSidecarCursor) advance() error {
	if c.sortedEOF || c.br == nil {
		c.sortedEOF = true
		c.curID = ""
		c.curLine = nil
		return nil
	}
	for {
		line, rerr := c.br.ReadBytes('\n')
		if len(line) == 0 && rerr != nil {
			if errors.Is(rerr, io.EOF) {
				c.sortedEOF = true
				c.curID = ""
				c.curLine = nil
				return nil
			}
			return rerr
		}
		if len(line) == 0 || line[len(line)-1] != '\n' {
			c.sortedEOF = true
			c.curID = ""
			c.curLine = nil
			return nil
		}
		var head struct {
			ID  string `json:"id"`
			Del bool   `json:"del"`
		}
		if err := json.Unmarshal(line, &head); err != nil || head.ID == "" {
			if rerr != nil {
				c.sortedEOF = true
				c.curID = ""
				c.curLine = nil
				return nil
			}
			return fmt.Errorf("entries sidecar: invalid sorted record: %w", err)
		}
		if head.Del {
			if rerr != nil {
				c.sortedEOF = true
				c.curID = ""
				c.curLine = nil
				return nil
			}
			continue
		}
		c.curID = head.ID
		c.curLine = line
		return nil
	}
}

// lookupRaw returns the raw newline-terminated JSONL record for id. Caller must query IDs in
// strictly ascending order.
func (c *rawSidecarCursor) lookupRaw(id string) ([]byte, bool, error) {
	if c == nil || id == "" {
		return nil, false, nil
	}
	if line, ok := c.tail[id]; ok {
		if len(line) == 0 {
			return nil, false, nil
		}
		return line, true, nil
	}
	for !c.sortedEOF && c.curID < id {
		if err := c.advance(); err != nil {
			return nil, false, err
		}
	}
	if !c.sortedEOF && c.curID == id {
		cp := make([]byte, len(c.curLine))
		copy(cp, c.curLine)
		if err := c.advance(); err != nil {
			return nil, false, err
		}
		return cp, true, nil
	}
	return nil, false, nil
}

// --- hotEntriesSidecar ---

type hotEntrySeen struct {
	e     *entry.Entry
	evCnt int
	evExt bool
}

type hotEntriesDiff struct {
	lines       [][]byte
	sums        map[string][32]byte
	seen        map[string]hotEntrySeen
	replaced    int
	dels        int
	encoded     int
	mustCompact bool
}

type hotEntriesSidecar struct {
	dataDir string

	// Writer state (guarded by Store.saveMu once attached to a Store).
	gen           int
	size          int64
	sortedBytes   int64
	sortedRecords int
	sortedSHA     string
	indexBytes    int64
	indexSHA      string
	records       int
	garbage       int
	sums          map[string][32]byte
	seen          map[string]hotEntrySeen
	diffs         int
	lastEncoded   int

	// Concurrent lazy read side (guarded by ioMu; lazy state guarded by lazyMu under ioMu).
	ioMu      sync.RWMutex
	reads     atomic.Int64
	lazyMu    sync.Mutex
	lazyReady bool
	lazyErr   error
	blocks    []coldIndexBlock
	idxFile   *os.File
	dataFile  *os.File
	tail      map[string]entryTailLoc
}

func newHotEntriesSidecar(dataDir string) *hotEntriesSidecar {
	return &hotEntriesSidecar{dataDir: dataDir, sums: map[string][32]byte{}}
}

func (hs *hotEntriesSidecar) ReadCount() int64 {
	if hs == nil {
		return 0
	}
	return hs.reads.Load()
}

func (hs *hotEntriesSidecar) hasGen() bool {
	if hs == nil {
		return false
	}
	hs.ioMu.RLock()
	ok := hs.gen > 0
	hs.ioMu.RUnlock()
	return ok
}

func (hs *hotEntriesSidecar) liveEntries() int {
	if hs == nil {
		return 0
	}
	return len(hs.sums)
}

func (hs *hotEntriesSidecar) ref() SplitEntriesRef {
	if hs == nil {
		return SplitEntriesRef{}
	}
	return SplitEntriesRef{
		Gen:           hs.gen,
		Bytes:         hs.size,
		SortedBytes:   hs.sortedBytes,
		SortedRecords: hs.sortedRecords,
		SortedSHA256:  hs.sortedSHA,
		IndexBytes:    hs.indexBytes,
		IndexSHA256:   hs.indexSHA,
		Records:       hs.records,
		Entries:       len(hs.sums),
	}
}

func (hs *hotEntriesSidecar) closeFilesLocked() {
	if hs.idxFile != nil {
		_ = hs.idxFile.Close()
		hs.idxFile = nil
	}
	if hs.dataFile != nil {
		_ = hs.dataFile.Close()
		hs.dataFile = nil
	}
	hs.blocks = nil
	hs.tail = nil
	hs.lazyReady = false
	hs.lazyErr = nil
}

func (hs *hotEntriesSidecar) lazyReset() {
	hs.lazyMu.Lock()
	hs.closeFilesLocked()
	hs.lazyMu.Unlock()
}

func (hs *hotEntriesSidecar) Close() error {
	if hs == nil {
		return nil
	}
	hs.ioMu.Lock()
	hs.lazyReset()
	hs.ioMu.Unlock()
	return nil
}

func loadHotEntriesSidecar(dataDir string, ref SplitEntriesRef, limit int64, visit func(id string, e *entry.Entry)) (*hotEntriesSidecar, error) {
	hs := newHotEntriesSidecar(dataDir)
	if ref.Gen <= 0 {
		return hs, nil
	}
	hs.gen = ref.Gen
	hs.sortedBytes = ref.SortedBytes
	hs.sortedRecords = ref.SortedRecords
	hs.sortedSHA = ref.SortedSHA256
	hs.indexBytes = ref.IndexBytes
	hs.indexSHA = ref.IndexSHA256

	f, err := os.Open(hotEntriesGenPath(dataDir, ref.Gen))
	if err != nil {
		return nil, fmt.Errorf("hot entries sidecar: %w", err)
	}
	defer f.Close()

	live := map[string]*entry.Entry{}
	order := []string{}
	br := bufio.NewReaderSize(f, entryReadBufSize)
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
			return nil, fmt.Errorf("hot entries sidecar: %w", rerr)
		}
		if rerr != nil || line[len(line)-1] != '\n' {
			break // torn tail from crashed append
		}
		if limit >= 0 && off+int64(len(line)) > limit {
			break
		}
		var rec hotEntryDecodeRecord
		if err := json.Unmarshal(line, &rec); err != nil || rec.ID == "" {
			if _, perr := br.Peek(1); perr != nil {
				break
			}
			if err == nil {
				err = errors.New("record without id")
			}
			return nil, fmt.Errorf("hot entries sidecar: record at byte %d: %w", off, err)
		}
		hs.records++
		if _, ok := hs.sums[rec.ID]; ok {
			hs.garbage++
		}
		if rec.Del || rec.Entry == nil {
			if _, ok := hs.sums[rec.ID]; ok {
				delete(hs.sums, rec.ID)
				delete(live, rec.ID)
			}
			hs.garbage++
		} else {
			if rec.Entry.ID == "" {
				rec.Entry.ID = rec.ID
			}
			internDecodedEntry(rec.Entry)
			hs.sums[rec.ID] = sha256.Sum256(line)
			if _, seen := live[rec.ID]; !seen {
				order = append(order, rec.ID)
			}
			live[rec.ID] = rec.Entry
		}
		off += int64(len(line))
	}
	hs.size = off
	if hs.sortedBytes > hs.size || hs.sortedBytes < 0 {
		hs.sortedBytes = 0
		hs.sortedRecords = 0
		hs.sortedSHA = ""
		hs.indexBytes = 0
		hs.indexSHA = ""
	}
	if visit != nil {
		for _, id := range order {
			if e, ok := live[id]; ok {
				visit(id, e)
			}
		}
	}
	return hs, nil
}

func effectiveEvidenceState(e *entry.Entry, evLazy map[string]lazyEvidenceMeta) (int, bool) {
	if meta, lazy := entryIsLazy(e, evLazy); lazy {
		return meta.count, true
	}
	if evidenceExternal(e) {
		return len(e.Evidence), true
	}
	return len(e.Evidence), false
}

func (hs *hotEntriesSidecar) diffCtx(
	ctx context.Context,
	entries map[string]*entry.Entry,
	frozen uint64,
	evLazy map[string]lazyEvidenceMeta,
	coldLazy map[string]coldLazyMeta,
	full bool,
) (*hotEntriesDiff, error) {
	hs.diffs++
	if hs.diffs >= evidenceFullRescanEvery {
		full = true
	}
	if full {
		hs.diffs = 0
	}
	d := &hotEntriesDiff{sums: make(map[string][32]byte, len(entries))}
	hs.lastEncoded = 0
	if frozen > 0 {
		d.seen = make(map[string]hotEntrySeen, len(entries))
	}
	ids := make([]string, 0, len(entries))
	for id, e := range entries {
		if e != nil && id != "" {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	if hs.gen == 0 {
		d.mustCompact = true
	}
	var (
		linesCount int
		linesBytes int64
	)
	recordLine := func(line []byte) {
		linesCount++
		linesBytes += int64(len(line))
		if d.mustCompact {
			return
		}
		if hs.wouldCompact(d.replaced, d.dels, linesCount, linesBytes) {
			d.mustCompact = true
			d.lines = nil
			return
		}
		d.lines = append(d.lines, line)
	}
	for i, id := range ids {
		if i&0xff == 0 {
			if err := ctxErr(ctx); err != nil {
				return nil, err
			}
		}
		e := entries[id]
		if _, slim := entryIsColdLazy(e, coldLazy); slim {
			// Untouched slimmed entry: preserve its exact persisted checksum without encoding or
			// overwriting its stripped cold fields.
			if old, ok := hs.sums[id]; ok {
				d.sums[id] = old
				continue
			}
			// Fallback if sums lacked id: read full record from disk; fail closed if unavailable.
			diskE, ok, err := hs.lookupNoCount(id)
			if err != nil {
				return nil, fmt.Errorf("hot entries sidecar: lazy read %s: %w", id, err)
			}
			if !ok || diskE == nil {
				return nil, fmt.Errorf("hot entries sidecar: missing slimmed entry %s on disk", id)
			}
			line, err := encodeHotEntryLine(&hotEntryEncodeRecord{ID: id, Entry: persistHotEntryViewFor(diskE, e, evLazy)})
			if err != nil {
				return nil, fmt.Errorf("hot entries sidecar: encode %s: %w", id, err)
			}
			d.encoded++
			hs.lastEncoded = d.encoded
			d.sums[id] = sha256.Sum256(line)
			recordLine(line)
			continue
		}
		evCnt, evExt := effectiveEvidenceState(e, evLazy)
		isFrozen := frozen > 0 && e.Gen() <= frozen
		if !full && isFrozen {
			if old, ok := hs.sums[id]; ok {
				if was, ok := hs.seen[id]; ok && was.e == e && was.evCnt == evCnt && was.evExt == evExt {
					d.sums[id] = old
					d.seen[id] = was
					continue
				}
			}
		}
		line, err := encodeHotEntryLine(&hotEntryEncodeRecord{ID: id, Entry: persistHotEntryView(e, evLazy)})
		if err != nil {
			return nil, fmt.Errorf("hot entries sidecar: encode %s: %w", id, err)
		}
		d.encoded++
		hs.lastEncoded = d.encoded
		sum := sha256.Sum256(line)
		d.sums[id] = sum
		if isFrozen {
			d.seen[id] = hotEntrySeen{e: e, evCnt: evCnt, evExt: evExt}
		}
		if old, ok := hs.sums[id]; ok && old == sum {
			continue
		} else if ok {
			d.replaced++
		}
		recordLine(line)
	}
	var gone []string
	for id := range hs.sums {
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
		d.replaced++
		d.dels++
		if d.mustCompact {
			continue
		}
		line, err := encodeHotEntryLine(&hotEntryEncodeRecord{ID: id, Del: true})
		if err != nil {
			return nil, err
		}
		recordLine(line)
	}
	return d, nil
}

func (hs *hotEntriesSidecar) wouldCompact(replaced, dels, addLines int, addBytes int64) bool {
	if hs.gen == 0 {
		return true
	}
	garbage := hs.garbage + replaced + dels
	if garbage >= entryCompactMinGarbage && garbage*2 > hs.records+addLines {
		return true
	}
	tail := hs.size - hs.sortedBytes + addBytes
	return tail >= entryCompactTailBytes && tail > hs.sortedBytes
}

func (hs *hotEntriesSidecar) needsCompaction(d *hotEntriesDiff) bool {
	if d.mustCompact || hs.gen == 0 {
		return true
	}
	var add int64
	for _, l := range d.lines {
		add += int64(len(l))
	}
	return hs.wouldCompact(d.replaced, d.dels, len(d.lines), add)
}

func (hs *hotEntriesSidecar) applyCtx(
	ctx context.Context,
	d *hotEntriesDiff,
	entries map[string]*entry.Entry,
	evLazy map[string]lazyEvidenceMeta,
	coldLazy map[string]coldLazyMeta,
	force bool,
) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	if !force && !d.mustCompact && len(d.lines) == 0 && hs.gen > 0 {
		hs.seen = d.seen
		return nil
	}
	if force || hs.needsCompaction(d) {
		if err := hs.compactCtx(ctx, entries, d.sums, evLazy, coldLazy); err != nil {
			return err
		}
		hs.seen = d.seen
		return nil
	}
	hs.ioMu.Lock()
	defer hs.ioMu.Unlock()
	hs.lazyReset()
	path := hotEntriesGenPath(hs.dataDir, hs.gen)
	f, err := os.OpenFile(path, os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("hot entries sidecar: open for append: %w", err)
	}
	if fi, serr := f.Stat(); serr == nil && fi.Size() != hs.size {
		if err := f.Truncate(hs.size); err != nil {
			_ = f.Close()
			return fmt.Errorf("hot entries sidecar: truncate torn tail: %w", err)
		}
	}
	if _, err := f.Seek(hs.size, io.SeekStart); err != nil {
		_ = f.Close()
		return err
	}
	bw := bufio.NewWriterSize(f, 64*1024)
	var n int64
	for i, l := range d.lines {
		if i&0xff == 0 {
			if err := ctxErr(ctx); err != nil {
				_ = f.Close()
				return err
			}
		}
		if _, err := bw.Write(l); err != nil {
			_ = f.Close()
			return err
		}
		n += int64(len(l))
	}
	if err := bw.Flush(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	hs.size += n
	hs.records += len(d.lines)
	hs.garbage += d.replaced + d.dels
	hs.sums = d.sums
	hs.seen = d.seen
	return nil
}

// compactDirectCtx streams every live entry directly to a new sorted generation + EKIX index
// in a single pass with zero intermediate d.lines buffering and 1x serialization.
func (hs *hotEntriesSidecar) compactDirectCtx(
	ctx context.Context,
	entries map[string]*entry.Entry,
	frozen uint64,
	evLazy map[string]lazyEvidenceMeta,
	coldLazy map[string]coldLazyMeta,
) error {
	return hs.compactStreamCtx(ctx, entries, nil, frozen, evLazy, coldLazy, true)
}

func (hs *hotEntriesSidecar) compactCtx(
	ctx context.Context,
	entries map[string]*entry.Entry,
	sums map[string][32]byte,
	evLazy map[string]lazyEvidenceMeta,
	coldLazy map[string]coldLazyMeta,
) error {
	return hs.compactStreamCtx(ctx, entries, sums, 0, evLazy, coldLazy, false)
}

func (hs *hotEntriesSidecar) compactStreamCtx(
	ctx context.Context,
	entries map[string]*entry.Entry,
	sums map[string][32]byte,
	frozen uint64,
	evLazy map[string]lazyEvidenceMeta,
	coldLazy map[string]coldLazyMeta,
	buildSeen bool,
) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	dir := filepath.Join(hs.dataDir, EntriesDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	var ids []string
	hasLazy := false
	if sums != nil {
		ids = make([]string, 0, len(sums))
		for id := range sums {
			ids = append(ids, id)
			if !hasLazy {
				if _, slim := entryIsColdLazy(entries[id], coldLazy); slim {
					hasLazy = true
				}
			}
		}
	} else {
		ids = make([]string, 0, len(entries))
		for id, e := range entries {
			if e == nil || id == "" {
				continue
			}
			ids = append(ids, id)
			if !hasLazy {
				if _, slim := entryIsColdLazy(e, coldLazy); slim {
					hasLazy = true
				}
			}
		}
	}
	sort.Strings(ids)

	var prevCur *rawSidecarCursor
	if hasLazy {
		if hs.gen <= 0 {
			return errors.New("hot entries sidecar: cannot compact slimmed entries without a previous generation")
		}
		var cerr error
		prevCur, cerr = openRawSidecarCursor(hotEntriesGenPath(hs.dataDir, hs.gen), hs.sortedBytes, hs.size)
		if cerr != nil {
			return fmt.Errorf("hot entries sidecar: open prev gen %d for compaction: %w", hs.gen, cerr)
		}
		defer prevCur.close()
	}

	next := hs.gen + 1
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	bw := bufio.NewWriterSize(tmp, entryReadBufSize)
	h := sha256.New()
	recs := make([]coldEntriesIndexRecord, 0, len(ids))
	newSums := make(map[string][32]byte, len(ids))
	var newSeen map[string]hotEntrySeen
	if buildSeen && frozen > 0 {
		newSeen = make(map[string]hotEntrySeen, len(ids))
	}
	var off int64
	encoded := 0

	for i, id := range ids {
		if i&0xff == 0 {
			if err := ctxErr(ctx); err != nil {
				_ = tmp.Close()
				return err
			}
		}
		e := entries[id]
		if e == nil {
			continue
		}
		var line []byte
		if _, slim := entryIsColdLazy(e, coldLazy); slim {
			if prevCur == nil {
				_ = tmp.Close()
				return fmt.Errorf("hot entries sidecar: compact lazy %s: missing previous generation cursor", id)
			}
			raw, ok, lerr := prevCur.lookupRaw(id)
			if lerr != nil {
				_ = tmp.Close()
				return fmt.Errorf("hot entries sidecar: compact lazy %s: %w", id, lerr)
			}
			if !ok || len(raw) == 0 {
				_ = tmp.Close()
				return fmt.Errorf("hot entries sidecar: compact lazy %s: record missing on disk", id)
			}
			line = raw
		} else {
			var eerr error
			line, eerr = encodeHotEntryLine(&hotEntryEncodeRecord{ID: id, Entry: persistHotEntryView(e, evLazy)})
			if eerr != nil {
				_ = tmp.Close()
				return eerr
			}
			encoded++
			if newSeen != nil && e.Gen() <= frozen {
				evCnt, evExt := effectiveEvidenceState(e, evLazy)
				newSeen[id] = hotEntrySeen{e: e, evCnt: evCnt, evExt: evExt}
			}
		}
		if _, err := bw.Write(line); err != nil {
			_ = tmp.Close()
			return err
		}
		h.Write(line)
		newSums[id] = sha256.Sum256(line)
		recs = append(recs, coldEntriesIndexRecord{
			id:       id,
			entryOff: off,
			entryLen: len(line),
		})
		off += int64(len(line))
	}
	if err := ctxErr(ctx); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := bw.Flush(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, hotEntriesGenPath(hs.dataDir, next)); err != nil {
		return err
	}
	idxBytes, idxSHA, err := writeSparseEntriesIndexFile(hotEntriesIdxPath(hs.dataDir, next), recs)
	if err != nil {
		return err
	}
	_ = SyncDir(dir)

	hs.ioMu.Lock()
	hs.gen = next
	hs.size = off
	hs.sortedBytes = off
	hs.sortedRecords = len(recs)
	hs.sortedSHA = hex.EncodeToString(h.Sum(nil))
	hs.indexBytes = idxBytes
	hs.indexSHA = idxSHA
	hs.records = len(recs)
	hs.garbage = 0
	hs.sums = newSums
	if buildSeen {
		hs.seen = newSeen
		hs.diffs = 0
		hs.lastEncoded = encoded
	} else {
		hs.lastEncoded += encoded
	}
	hs.lazyReset()
	hs.ioMu.Unlock()
	return nil
}

func (hs *hotEntriesSidecar) finishCommit() {
	if hs == nil {
		return
	}
	hs.ioMu.Lock()
	gen := hs.gen
	if gen > 0 {
		removeStaleEntriesGens(hs.dataDir, hotEntriesFilePrefix, gen)
	}
	hs.ioMu.Unlock()
}

func (hs *hotEntriesSidecar) ensureLazyRLocked() error {
	hs.lazyMu.Lock()
	defer hs.lazyMu.Unlock()
	if hs.lazyReady {
		return nil
	}
	dataPath := hotEntriesGenPath(hs.dataDir, hs.gen)
	df, err := os.Open(dataPath)
	if err != nil {
		return err
	}

	var (
		idxf   *os.File
		blocks []coldIndexBlock
	)
	if hs.sortedBytes > 0 {
		expectedIdx := int64(-1)
		if hs.indexBytes > 0 {
			expectedIdx = hs.indexBytes
		}
		if f, blks, ierr := openSparseEntriesIndexPath(hotEntriesIdxPath(hs.dataDir, hs.gen), expectedIdx); ierr == nil {
			idxf = f
			blocks = blks
		}
	}

	tail := map[string]entryTailLoc{}
	scanStart := hs.sortedBytes
	if idxf == nil && hs.sortedBytes > 0 {
		// Index unavailable or corrupt: scan the whole committed file into tail so lookups remain lossless.
		scanStart = 0
	}
	if hs.size > scanStart {
		br := bufio.NewReaderSize(io.NewSectionReader(df, scanStart, hs.size-scanStart), entryReadBufSize)
		off := scanStart
		for {
			line, rerr := br.ReadBytes('\n')
			if len(line) > 0 && line[len(line)-1] == '\n' {
				var head struct {
					ID  string `json:"id"`
					Del bool   `json:"del"`
				}
				if err := json.Unmarshal(line, &head); err == nil && head.ID != "" {
					tail[head.ID] = entryTailLoc{off: off, length: len(line), del: head.Del}
				}
				off += int64(len(line))
			}
			if rerr != nil {
				if !errors.Is(rerr, io.EOF) {
					_ = df.Close()
					if idxf != nil {
						_ = idxf.Close()
					}
					return rerr
				}
				break
			}
		}
	}
	hs.dataFile = df
	hs.idxFile = idxf
	hs.blocks = blocks
	hs.tail = tail
	hs.lazyErr = nil
	hs.lazyReady = true
	return nil
}

func (hs *hotEntriesSidecar) lookup(id string) (*entry.Entry, bool, error) {
	if hs == nil || id == "" {
		return nil, false, nil
	}
	hs.ioMu.RLock()
	defer hs.ioMu.RUnlock()
	if hs.gen <= 0 {
		return nil, false, nil
	}
	hs.reads.Add(1)
	return hs.lookupRLocked(id)
}

func (hs *hotEntriesSidecar) lookupNoCount(id string) (*entry.Entry, bool, error) {
	if hs == nil || id == "" {
		return nil, false, nil
	}
	hs.ioMu.RLock()
	defer hs.ioMu.RUnlock()
	if hs.gen <= 0 {
		return nil, false, nil
	}
	return hs.lookupRLocked(id)
}

func (hs *hotEntriesSidecar) lookupRLocked(id string) (*entry.Entry, bool, error) {
	if err := hs.ensureLazyRLocked(); err != nil {
		return nil, false, err
	}
	var off int64
	var length int
	if loc, ok := hs.tail[id]; ok {
		if loc.del || loc.length <= 0 {
			return nil, false, nil
		}
		off, length = loc.off, loc.length
	} else {
		if hs.idxFile == nil || len(hs.blocks) == 0 {
			return nil, false, nil
		}
		loc, ok := lookupInSparseEntriesIndex(hs.idxFile, hs.blocks, id, nil)
		if !ok || loc.entryLen <= 0 {
			return nil, false, nil
		}
		off, length = loc.entryOff, loc.entryLen
	}
	buf := make([]byte, length)
	n, err := hs.dataFile.ReadAt(buf, off)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, false, fmt.Errorf("hot entries sidecar: read %s: %w", id, err)
	}
	if n != length {
		return nil, false, fmt.Errorf("hot entries sidecar: short read for %s (%d != %d)", id, n, length)
	}
	var rec hotEntryDecodeRecord
	if err := json.Unmarshal(buf, &rec); err != nil {
		return nil, false, fmt.Errorf("hot entries sidecar: decode %s: %w", id, err)
	}
	if rec.Del || rec.Entry == nil || rec.ID != id {
		return nil, false, nil
	}
	if rec.Entry.ID == "" {
		rec.Entry.ID = rec.ID
	}
	internDecodedEntry(rec.Entry)
	return rec.Entry, true, nil
}

// streamAll reads the committed generation sequentially and invokes visit for every live entry.
func (hs *hotEntriesSidecar) streamAll(visit func(id string, e *entry.Entry)) error {
	if hs == nil || visit == nil {
		return nil
	}
	hs.ioMu.RLock()
	defer hs.ioMu.RUnlock()
	if hs.gen <= 0 {
		return nil
	}
	ref := SplitEntriesRef{Gen: hs.gen, Bytes: hs.size, SortedBytes: hs.sortedBytes}
	_, err := loadHotEntriesSidecar(hs.dataDir, ref, hs.size, visit)
	return err
}

// --- memberSummarySidecar ---

type memberSummarySeen struct {
	e  *entry.Entry
	ms *entry.MemberSummary
}

type memberSummaryDiff struct {
	lines       [][]byte
	sums        map[string][32]byte
	seen        map[string]memberSummarySeen
	replaced    int
	dels        int
	encoded     int
	mustCompact bool
}

type memberSummarySidecar struct {
	dataDir string

	// Writer state (guarded by Store.saveMu once attached to a Store).
	gen           int
	size          int64
	sortedBytes   int64
	sortedRecords int
	sortedSHA     string
	indexBytes    int64
	indexSHA      string
	records       int
	garbage       int
	sums          map[string][32]byte
	seen          map[string]memberSummarySeen
	diffs         int
	lastEncoded   int

	// Concurrent lazy read side.
	ioMu      sync.RWMutex
	reads     atomic.Int64
	lazyMu    sync.Mutex
	lazyReady bool
	lazyErr   error
	blocks    []coldIndexBlock
	idxFile   *os.File
	dataFile  *os.File
	tail      map[string]entryTailLoc
}

func newMemberSummarySidecar(dataDir string) *memberSummarySidecar {
	return &memberSummarySidecar{dataDir: dataDir, sums: map[string][32]byte{}}
}

func (ms *memberSummarySidecar) ReadCount() int64 {
	if ms == nil {
		return 0
	}
	return ms.reads.Load()
}

func (ms *memberSummarySidecar) hasGen() bool {
	if ms == nil {
		return false
	}
	ms.ioMu.RLock()
	ok := ms.gen > 0
	ms.ioMu.RUnlock()
	return ok
}

func (ms *memberSummarySidecar) liveEntries() int {
	if ms == nil {
		return 0
	}
	return len(ms.sums)
}

func (ms *memberSummarySidecar) ref() SplitEntriesRef {
	if ms == nil {
		return SplitEntriesRef{}
	}
	return SplitEntriesRef{
		Gen:           ms.gen,
		Bytes:         ms.size,
		SortedBytes:   ms.sortedBytes,
		SortedRecords: ms.sortedRecords,
		SortedSHA256:  ms.sortedSHA,
		IndexBytes:    ms.indexBytes,
		IndexSHA256:   ms.indexSHA,
		Records:       ms.records,
		Entries:       len(ms.sums),
	}
}

func (ms *memberSummarySidecar) closeFilesLocked() {
	if ms.idxFile != nil {
		_ = ms.idxFile.Close()
		ms.idxFile = nil
	}
	if ms.dataFile != nil {
		_ = ms.dataFile.Close()
		ms.dataFile = nil
	}
	ms.blocks = nil
	ms.tail = nil
	ms.lazyReady = false
	ms.lazyErr = nil
}

func (ms *memberSummarySidecar) lazyReset() {
	ms.lazyMu.Lock()
	ms.closeFilesLocked()
	ms.lazyMu.Unlock()
}

func (ms *memberSummarySidecar) Close() error {
	if ms == nil {
		return nil
	}
	ms.ioMu.Lock()
	ms.lazyReset()
	ms.ioMu.Unlock()
	return nil
}

func loadMemberSummarySidecar(dataDir string, ref SplitEntriesRef, limit int64, visit func(id string, m *entry.MemberSummary)) (*memberSummarySidecar, error) {
	ms := newMemberSummarySidecar(dataDir)
	if ref.Gen <= 0 {
		return ms, nil
	}
	ms.gen = ref.Gen
	ms.sortedBytes = ref.SortedBytes
	ms.sortedRecords = ref.SortedRecords
	ms.sortedSHA = ref.SortedSHA256
	ms.indexBytes = ref.IndexBytes
	ms.indexSHA = ref.IndexSHA256

	f, err := os.Open(memberSummaryGenPath(dataDir, ref.Gen))
	if err != nil {
		return nil, fmt.Errorf("member summary sidecar: %w", err)
	}
	defer f.Close()

	live := map[string]*entry.MemberSummary{}
	order := []string{}
	br := bufio.NewReaderSize(f, entryReadBufSize)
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
			return nil, fmt.Errorf("member summary sidecar: %w", rerr)
		}
		if rerr != nil || line[len(line)-1] != '\n' {
			break // torn tail from crashed append
		}
		if limit >= 0 && off+int64(len(line)) > limit {
			break
		}
		var rec memberSummaryRecord
		if err := json.Unmarshal(line, &rec); err != nil || rec.ID == "" {
			if _, perr := br.Peek(1); perr != nil {
				break
			}
			if err == nil {
				err = errors.New("record without id")
			}
			return nil, fmt.Errorf("member summary sidecar: record at byte %d: %w", off, err)
		}
		ms.records++
		if _, ok := ms.sums[rec.ID]; ok {
			ms.garbage++
		}
		if rec.Del || rec.MS == nil {
			if _, ok := ms.sums[rec.ID]; ok {
				delete(ms.sums, rec.ID)
				delete(live, rec.ID)
			}
			ms.garbage++
		} else {
			internMemberSummary(rec.MS)
			ms.sums[rec.ID] = sha256.Sum256(line)
			if _, seen := live[rec.ID]; !seen {
				order = append(order, rec.ID)
			}
			live[rec.ID] = rec.MS
		}
		off += int64(len(line))
	}
	ms.size = off
	if ms.sortedBytes > ms.size || ms.sortedBytes < 0 {
		ms.sortedBytes = 0
		ms.sortedRecords = 0
		ms.sortedSHA = ""
		ms.indexBytes = 0
		ms.indexSHA = ""
	}
	if visit != nil {
		for _, id := range order {
			if m, ok := live[id]; ok {
				visit(id, m)
			}
		}
	}
	return ms, nil
}

func (ms *memberSummarySidecar) diffCtx(
	ctx context.Context,
	entries map[string]*entry.Entry,
	frozen uint64,
	msLazy map[string]msLazyMeta,
	full bool,
) (*memberSummaryDiff, error) {
	ms.diffs++
	if ms.diffs >= evidenceFullRescanEvery {
		full = true
	}
	if full {
		ms.diffs = 0
	}
	d := &memberSummaryDiff{sums: make(map[string][32]byte, len(ms.sums))}
	ms.lastEncoded = 0
	if frozen > 0 {
		d.seen = make(map[string]memberSummarySeen, len(ms.sums))
	}
	ids := make([]string, 0, len(entries))
	for id, e := range entries {
		if e == nil || id == "" {
			continue
		}
		if _, lazy := entryIsMSLazy(e, msLazy); lazy || e.MemberSummary != nil {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	if ms.gen == 0 {
		d.mustCompact = true
	}
	var (
		linesCount int
		linesBytes int64
	)
	recordLine := func(line []byte) {
		linesCount++
		linesBytes += int64(len(line))
		if d.mustCompact {
			return
		}
		if ms.wouldCompact(d.replaced, d.dels, linesCount, linesBytes) {
			d.mustCompact = true
			d.lines = nil
			return
		}
		d.lines = append(d.lines, line)
	}
	for i, id := range ids {
		if i&0xff == 0 {
			if err := ctxErr(ctx); err != nil {
				return nil, err
			}
		}
		e := entries[id]
		if _, lazy := entryIsMSLazy(e, msLazy); lazy {
			// Unloaded MemberSummary in serve mode: preserve its on-disk bytes untouched.
			if old, ok := ms.sums[id]; ok {
				d.sums[id] = old
				continue
			}
			got, ok, err := ms.lookupNoCount(id)
			if err != nil {
				return nil, fmt.Errorf("member summary sidecar: lazy read %s: %w", id, err)
			}
			if !ok || got == nil {
				return nil, fmt.Errorf("member summary sidecar: missing lazy summary %s on disk", id)
			}
			line, err := encodeMemberSummaryLine(&memberSummaryRecord{ID: id, MS: got})
			if err != nil {
				return nil, fmt.Errorf("member summary sidecar: encode %s: %w", id, err)
			}
			d.encoded++
			ms.lastEncoded = d.encoded
			d.sums[id] = sha256.Sum256(line)
			recordLine(line)
			continue
		}
		if e.MemberSummary == nil {
			continue
		}
		isFrozen := frozen > 0 && e.Gen() <= frozen
		if !full && isFrozen {
			if old, ok := ms.sums[id]; ok {
				if was, ok := ms.seen[id]; ok && was.e == e && was.ms == e.MemberSummary {
					d.sums[id] = old
					d.seen[id] = was
					continue
				}
			}
		}
		line, err := encodeMemberSummaryLine(&memberSummaryRecord{ID: id, MS: e.MemberSummary})
		if err != nil {
			return nil, fmt.Errorf("member summary sidecar: encode %s: %w", id, err)
		}
		d.encoded++
		ms.lastEncoded = d.encoded
		sum := sha256.Sum256(line)
		d.sums[id] = sum
		if isFrozen {
			d.seen[id] = memberSummarySeen{e: e, ms: e.MemberSummary}
		}
		if old, ok := ms.sums[id]; ok && old == sum {
			continue
		} else if ok {
			d.replaced++
		}
		recordLine(line)
	}
	var gone []string
	for id := range ms.sums {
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
		d.replaced++
		d.dels++
		if d.mustCompact {
			continue
		}
		line, err := encodeMemberSummaryLine(&memberSummaryRecord{ID: id, Del: true})
		if err != nil {
			return nil, err
		}
		recordLine(line)
	}
	return d, nil
}

func (ms *memberSummarySidecar) wouldCompact(replaced, dels, addLines int, addBytes int64) bool {
	if ms.gen == 0 {
		return true
	}
	garbage := ms.garbage + replaced + dels
	if garbage >= entryCompactMinGarbage && garbage*2 > ms.records+addLines {
		return true
	}
	tail := ms.size - ms.sortedBytes + addBytes
	return tail >= entryCompactTailBytes && tail > ms.sortedBytes
}

func (ms *memberSummarySidecar) needsCompaction(d *memberSummaryDiff) bool {
	if d.mustCompact || ms.gen == 0 {
		return true
	}
	var add int64
	for _, l := range d.lines {
		add += int64(len(l))
	}
	return ms.wouldCompact(d.replaced, d.dels, len(d.lines), add)
}

func (ms *memberSummarySidecar) applyCtx(
	ctx context.Context,
	d *memberSummaryDiff,
	entries map[string]*entry.Entry,
	msLazy map[string]msLazyMeta,
	force bool,
) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	if !force && !d.mustCompact && len(d.lines) == 0 && ms.gen > 0 {
		ms.seen = d.seen
		return nil
	}
	if force || ms.needsCompaction(d) {
		if err := ms.compactCtx(ctx, entries, d.sums, msLazy); err != nil {
			return err
		}
		ms.seen = d.seen
		return nil
	}
	ms.ioMu.Lock()
	defer ms.ioMu.Unlock()
	ms.lazyReset()
	path := memberSummaryGenPath(ms.dataDir, ms.gen)
	f, err := os.OpenFile(path, os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("member summary sidecar: open for append: %w", err)
	}
	if fi, serr := f.Stat(); serr == nil && fi.Size() != ms.size {
		if err := f.Truncate(ms.size); err != nil {
			_ = f.Close()
			return fmt.Errorf("member summary sidecar: truncate torn tail: %w", err)
		}
	}
	if _, err := f.Seek(ms.size, io.SeekStart); err != nil {
		_ = f.Close()
		return err
	}
	bw := bufio.NewWriterSize(f, 64*1024)
	var n int64
	for i, l := range d.lines {
		if i&0xff == 0 {
			if err := ctxErr(ctx); err != nil {
				_ = f.Close()
				return err
			}
		}
		if _, err := bw.Write(l); err != nil {
			_ = f.Close()
			return err
		}
		n += int64(len(l))
	}
	if err := bw.Flush(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	ms.size += n
	ms.records += len(d.lines)
	ms.garbage += d.replaced + d.dels
	ms.sums = d.sums
	ms.seen = d.seen
	return nil
}

// compactDirectCtx streams every live MemberSummary directly to a new sorted generation + EKIX index
// in a single pass with zero intermediate d.lines buffering and 1x serialization.
func (ms *memberSummarySidecar) compactDirectCtx(
	ctx context.Context,
	entries map[string]*entry.Entry,
	frozen uint64,
	msLazy map[string]msLazyMeta,
) error {
	return ms.compactStreamCtx(ctx, entries, nil, frozen, msLazy, true)
}

func (ms *memberSummarySidecar) compactCtx(
	ctx context.Context,
	entries map[string]*entry.Entry,
	sums map[string][32]byte,
	msLazy map[string]msLazyMeta,
) error {
	return ms.compactStreamCtx(ctx, entries, sums, 0, msLazy, false)
}

func (ms *memberSummarySidecar) compactStreamCtx(
	ctx context.Context,
	entries map[string]*entry.Entry,
	sums map[string][32]byte,
	frozen uint64,
	msLazy map[string]msLazyMeta,
	buildSeen bool,
) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	dir := filepath.Join(ms.dataDir, EntriesDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	var ids []string
	hasLazy := false
	if sums != nil {
		ids = make([]string, 0, len(sums))
		for id := range sums {
			ids = append(ids, id)
			if !hasLazy {
				if _, lazy := entryIsMSLazy(entries[id], msLazy); lazy {
					hasLazy = true
				}
			}
		}
	} else {
		ids = make([]string, 0, len(entries))
		for id, e := range entries {
			if e == nil || id == "" {
				continue
			}
			_, lazy := entryIsMSLazy(e, msLazy)
			if !lazy && e.MemberSummary == nil {
				continue
			}
			ids = append(ids, id)
			if lazy {
				hasLazy = true
			}
		}
	}
	sort.Strings(ids)

	var prevCur *rawSidecarCursor
	if hasLazy {
		if ms.gen <= 0 {
			return errors.New("member summary sidecar: cannot compact lazy summaries without a previous generation")
		}
		var cerr error
		prevCur, cerr = openRawSidecarCursor(memberSummaryGenPath(ms.dataDir, ms.gen), ms.sortedBytes, ms.size)
		if cerr != nil {
			return fmt.Errorf("member summary sidecar: open prev gen %d for compaction: %w", ms.gen, cerr)
		}
		defer prevCur.close()
	}

	next := ms.gen + 1
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	bw := bufio.NewWriterSize(tmp, entryReadBufSize)
	h := sha256.New()
	recs := make([]coldEntriesIndexRecord, 0, len(ids))
	newSums := make(map[string][32]byte, len(ids))
	var newSeen map[string]memberSummarySeen
	if buildSeen && frozen > 0 {
		newSeen = make(map[string]memberSummarySeen, len(ids))
	}
	var off int64
	encoded := 0

	for i, id := range ids {
		if i&0xff == 0 {
			if err := ctxErr(ctx); err != nil {
				_ = tmp.Close()
				return err
			}
		}
		e := entries[id]
		if e == nil {
			continue
		}
		var line []byte
		if _, lazy := entryIsMSLazy(e, msLazy); lazy {
			if prevCur == nil {
				_ = tmp.Close()
				return fmt.Errorf("member summary sidecar: compact lazy %s: missing previous generation cursor", id)
			}
			raw, ok, lerr := prevCur.lookupRaw(id)
			if lerr != nil {
				_ = tmp.Close()
				return fmt.Errorf("member summary sidecar: compact lazy %s: %w", id, lerr)
			}
			if !ok || len(raw) == 0 {
				_ = tmp.Close()
				return fmt.Errorf("member summary sidecar: compact lazy %s: record missing on disk", id)
			}
			line = raw
		} else {
			if e.MemberSummary == nil {
				continue
			}
			var eerr error
			line, eerr = encodeMemberSummaryLine(&memberSummaryRecord{ID: id, MS: e.MemberSummary})
			if eerr != nil {
				_ = tmp.Close()
				return eerr
			}
			encoded++
			if newSeen != nil && e.Gen() <= frozen {
				newSeen[id] = memberSummarySeen{e: e, ms: e.MemberSummary}
			}
		}
		if _, err := bw.Write(line); err != nil {
			_ = tmp.Close()
			return err
		}
		h.Write(line)
		newSums[id] = sha256.Sum256(line)
		recs = append(recs, coldEntriesIndexRecord{
			id:       id,
			entryOff: off,
			entryLen: len(line),
		})
		off += int64(len(line))
	}
	if err := ctxErr(ctx); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := bw.Flush(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, memberSummaryGenPath(ms.dataDir, next)); err != nil {
		return err
	}
	idxBytes, idxSHA, err := writeSparseEntriesIndexFile(memberSummaryIdxPath(ms.dataDir, next), recs)
	if err != nil {
		return err
	}
	_ = SyncDir(dir)

	ms.ioMu.Lock()
	ms.gen = next
	ms.size = off
	ms.sortedBytes = off
	ms.sortedRecords = len(recs)
	ms.sortedSHA = hex.EncodeToString(h.Sum(nil))
	ms.indexBytes = idxBytes
	ms.indexSHA = idxSHA
	ms.records = len(recs)
	ms.garbage = 0
	ms.sums = newSums
	if buildSeen {
		ms.seen = newSeen
		ms.diffs = 0
		ms.lastEncoded = encoded
	} else {
		ms.lastEncoded += encoded
	}
	ms.lazyReset()
	ms.ioMu.Unlock()
	return nil
}

func (ms *memberSummarySidecar) finishCommit() {
	if ms == nil {
		return
	}
	ms.ioMu.Lock()
	gen := ms.gen
	if gen > 0 {
		removeStaleEntriesGens(ms.dataDir, memberSummaryFilePrefix, gen)
	}
	ms.ioMu.Unlock()
}

func (ms *memberSummarySidecar) ensureLazyRLocked() error {
	ms.lazyMu.Lock()
	defer ms.lazyMu.Unlock()
	if ms.lazyReady {
		return nil
	}
	dataPath := memberSummaryGenPath(ms.dataDir, ms.gen)
	df, err := os.Open(dataPath)
	if err != nil {
		return err
	}

	var (
		idxf   *os.File
		blocks []coldIndexBlock
	)
	if ms.sortedBytes > 0 {
		expectedIdx := int64(-1)
		if ms.indexBytes > 0 {
			expectedIdx = ms.indexBytes
		}
		if f, blks, ierr := openSparseEntriesIndexPath(memberSummaryIdxPath(ms.dataDir, ms.gen), expectedIdx); ierr == nil {
			idxf = f
			blocks = blks
		}
	}

	tail := map[string]entryTailLoc{}
	scanStart := ms.sortedBytes
	if idxf == nil && ms.sortedBytes > 0 {
		scanStart = 0
	}
	if ms.size > scanStart {
		br := bufio.NewReaderSize(io.NewSectionReader(df, scanStart, ms.size-scanStart), entryReadBufSize)
		off := scanStart
		for {
			line, rerr := br.ReadBytes('\n')
			if len(line) > 0 && line[len(line)-1] == '\n' {
				var head struct {
					ID  string `json:"id"`
					Del bool   `json:"del"`
				}
				if err := json.Unmarshal(line, &head); err == nil && head.ID != "" {
					tail[head.ID] = entryTailLoc{off: off, length: len(line), del: head.Del}
				}
				off += int64(len(line))
			}
			if rerr != nil {
				if !errors.Is(rerr, io.EOF) {
					_ = df.Close()
					if idxf != nil {
						_ = idxf.Close()
					}
					return rerr
				}
				break
			}
		}
	}
	ms.dataFile = df
	ms.idxFile = idxf
	ms.blocks = blocks
	ms.tail = tail
	ms.lazyErr = nil
	ms.lazyReady = true
	return nil
}

func (ms *memberSummarySidecar) lookup(id string) (*entry.MemberSummary, bool, error) {
	if ms == nil || id == "" {
		return nil, false, nil
	}
	ms.ioMu.RLock()
	defer ms.ioMu.RUnlock()
	if ms.gen <= 0 {
		return nil, false, nil
	}
	ms.reads.Add(1)
	return ms.lookupRLocked(id)
}

func (ms *memberSummarySidecar) lookupNoCount(id string) (*entry.MemberSummary, bool, error) {
	if ms == nil || id == "" {
		return nil, false, nil
	}
	ms.ioMu.RLock()
	defer ms.ioMu.RUnlock()
	if ms.gen <= 0 {
		return nil, false, nil
	}
	return ms.lookupRLocked(id)
}

func (ms *memberSummarySidecar) lookupRLocked(id string) (*entry.MemberSummary, bool, error) {
	if err := ms.ensureLazyRLocked(); err != nil {
		return nil, false, err
	}
	var off int64
	var length int
	if loc, ok := ms.tail[id]; ok {
		if loc.del || loc.length <= 0 {
			return nil, false, nil
		}
		off, length = loc.off, loc.length
	} else {
		if ms.idxFile == nil || len(ms.blocks) == 0 {
			return nil, false, nil
		}
		loc, ok := lookupInSparseEntriesIndex(ms.idxFile, ms.blocks, id, nil)
		if !ok || loc.entryLen <= 0 {
			return nil, false, nil
		}
		off, length = loc.entryOff, loc.entryLen
	}
	buf := make([]byte, length)
	n, err := ms.dataFile.ReadAt(buf, off)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, false, fmt.Errorf("member summary sidecar: read %s: %w", id, err)
	}
	if n != length {
		return nil, false, fmt.Errorf("member summary sidecar: short read for %s (%d != %d)", id, n, length)
	}
	var rec memberSummaryRecord
	if err := json.Unmarshal(buf, &rec); err != nil {
		return nil, false, fmt.Errorf("member summary sidecar: decode %s: %w", id, err)
	}
	if rec.Del || rec.MS == nil || rec.ID != id {
		return nil, false, nil
	}
	internMemberSummary(rec.MS)
	return rec.MS, true, nil
}

// streamAll reads the committed generation sequentially and invokes visit for every live MemberSummary.
func (ms *memberSummarySidecar) streamAll(visit func(id string, m *entry.MemberSummary)) error {
	if ms == nil || visit == nil {
		return nil
	}
	ms.ioMu.RLock()
	defer ms.ioMu.RUnlock()
	if ms.gen <= 0 {
		return nil
	}
	ref := SplitEntriesRef{Gen: ms.gen, Bytes: ms.size, SortedBytes: ms.sortedBytes}
	_, err := loadMemberSummarySidecar(ms.dataDir, ref, ms.size, visit)
	return err
}
