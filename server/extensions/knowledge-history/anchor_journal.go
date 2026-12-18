package kbhistory

// Anchor persistence is a compact snapshot line followed by append-only delta lines:
//
//	{"format":1,"source":"...","years":[...],"anchors":[...],...}\n
//	{"v":1,"updated_at":"...","years":[...],"anchors":[...]}\n
//	...
//
// A page save writes only the years whose small cursor/period state changed and the anchor merges from that page.
// When the delta area reaches historyAnchorCompactAfter, the next save atomically replaces the file with one fresh
// snapshot. A process or machine failure can leave a partial final line; loading ignores the unreadable tail without
// touching the file and asks the next writer to compact, because loading also happens before the import lock is held.
// The previous whole-file JSON (Format 0) is read as-is and rewritten once as a snapshot by the first save; there is
// no second write path afterwards.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

const (
	historyAnchorFormat       = 1
	historyAnchorDeltaVersion = 1
	// historyAnchorCompactAfter bounds the delta area, and therefore replay work and the bytes appended between
	// full snapshots. It is independent of the total number of anchors.
	historyAnchorCompactAfter int64 = 8 << 20
)

// historyAnchorDelta is one save's changes. Years are complete year/period records, keyed by Year on replay, so a
// cursor, hit count, split or completion flag is restored exactly. Anchors are merge operations, the same operation
// addAnchor applies in memory. Done and Since are small enough to repeat in every record.
type historyAnchorDelta struct {
	V         int                     `json:"v"`
	UpdatedAt time.Time               `json:"updated_at"`
	Done      bool                    `json:"done,omitempty"`
	Since     time.Time               `json:"since,omitzero"`
	LocalSeed *historyLocalAnchorSeed `json:"local_seed,omitempty"`
	Years     []historyAnchorYear     `json:"years,omitempty"`
	Anchors   []history.HistoryAnchor `json:"anchors,omitempty"`
}

// historyAnchorMeta is the non-anchor metadata of a snapshot record.
type historyAnchorMeta struct {
	Format    int
	Source    string
	Years     []historyAnchorYear
	Done      bool
	LocalSeed *historyLocalAnchorSeed
	Since     time.Time
	UpdatedAt time.Time
}

type anchorFileStat struct {
	size    int64
	modTime time.Time
}

func (c *historyAnchorsCache) compactThreshold() int64 {
	if c.compactAfter > 0 {
		return c.compactAfter
	}
	return historyAnchorCompactAfter
}

func unsupportedAnchorFormat(path string, format int) error {
	return fmt.Errorf("%s: unsupported anchor format %d", filepath.Base(path), format)
}

// streamAnchorFile streams a Format 1 append log or legacy Format 0 whole-file JSON document
// without loading the entire file into a single byte slice or holding every anchor in memory.
// Each decoded anchor is passed with its on-disk byte span so callers can maintain a lightweight
// per-chat offset index for targeted LRU miss reloads and streaming compaction.
func streamAnchorFile(
	path string,
	onSnapshotMeta func(historyAnchorMeta),
	onDeltaMeta func(historyAnchorDelta),
	onAnchor func(history.HistoryAnchor, anchorDiskSpan),
) (deltaBytes int64, needsCompact bool, stat anchorFileStat, err error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, false, anchorFileStat{}, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return 0, false, anchorFileStat{}, err
	}
	fileSize := info.Size()
	stat = anchorFileStat{size: fileSize, modTime: info.ModTime()}

	br := bufio.NewReaderSize(f, 64*1024)
	dec := json.NewDecoder(br)

	tok, err := dec.Token()
	if err != nil {
		return 0, false, stat, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return 0, false, stat, fmt.Errorf("%s: expected JSON object", filepath.Base(path))
	}

	var meta historyAnchorMeta
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return 0, false, stat, fmt.Errorf("%s: %w", filepath.Base(path), err)
		}
		key, ok := keyTok.(string)
		if !ok {
			return 0, false, stat, fmt.Errorf("%s: expected object field name", filepath.Base(path))
		}
		switch key {
		case "format":
			if err := dec.Decode(&meta.Format); err != nil {
				return 0, false, stat, fmt.Errorf("%s: %w", filepath.Base(path), err)
			}
		case "source":
			if err := dec.Decode(&meta.Source); err != nil {
				return 0, false, stat, fmt.Errorf("%s: %w", filepath.Base(path), err)
			}
		case "years":
			if err := dec.Decode(&meta.Years); err != nil {
				return 0, false, stat, fmt.Errorf("%s: %w", filepath.Base(path), err)
			}
		case "done":
			if err := dec.Decode(&meta.Done); err != nil {
				return 0, false, stat, fmt.Errorf("%s: %w", filepath.Base(path), err)
			}
		case "local_seed":
			if err := dec.Decode(&meta.LocalSeed); err != nil {
				return 0, false, stat, fmt.Errorf("%s: %w", filepath.Base(path), err)
			}
		case "since":
			if err := dec.Decode(&meta.Since); err != nil {
				return 0, false, stat, fmt.Errorf("%s: %w", filepath.Base(path), err)
			}
		case "updated_at":
			if err := dec.Decode(&meta.UpdatedAt); err != nil {
				return 0, false, stat, fmt.Errorf("%s: %w", filepath.Base(path), err)
			}
		case "anchors":
			arrTok, err := dec.Token()
			if err != nil {
				return 0, false, stat, fmt.Errorf("%s: %w", filepath.Base(path), err)
			}
			if arrTok == nil {
				continue // JSON null
			}
			if delim, ok := arrTok.(json.Delim); !ok || delim != '[' {
				return 0, false, stat, fmt.Errorf("%s: expected anchors array", filepath.Base(path))
			}
			for dec.More() {
				startOff := dec.InputOffset()
				var a history.HistoryAnchor
				if err := dec.Decode(&a); err != nil {
					return 0, false, stat, fmt.Errorf("%s: %w", filepath.Base(path), err)
				}
				endOff := dec.InputOffset()
				var sp anchorDiskSpan
				if endOff > startOff && endOff-startOff <= math.MaxInt32 {
					sp = anchorDiskSpan{off: startOff, length: int32(endOff - startOff)}
				}
				onAnchor(a, sp)
			}
			endTok, err := dec.Token()
			if err != nil {
				return 0, false, stat, fmt.Errorf("%s: %w", filepath.Base(path), err)
			}
			if delim, ok := endTok.(json.Delim); !ok || delim != ']' {
				return 0, false, stat, fmt.Errorf("%s: expected anchors array end", filepath.Base(path))
			}
		default:
			var discard json.RawMessage
			if err := dec.Decode(&discard); err != nil {
				return 0, false, stat, fmt.Errorf("%s: %w", filepath.Base(path), err)
			}
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return 0, false, stat, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != '}' {
		return 0, false, stat, fmt.Errorf("%s: expected object end", filepath.Base(path))
	}

	if meta.Format > historyAnchorFormat {
		return 0, false, stat, unsupportedAnchorFormat(path, meta.Format)
	}
	onSnapshotMeta(meta)

	// Format 0 is a legacy complete (usually indented) JSON document; the first save rewrites it once as Format 1.
	if meta.Format != historyAnchorFormat {
		if _, err := dec.Token(); err != io.EOF {
			if err == nil {
				return 0, false, stat, fmt.Errorf("%s: trailing data after legacy snapshot", filepath.Base(path))
			}
			return 0, false, stat, fmt.Errorf("%s: %w", filepath.Base(path), err)
		}
		return 0, true, stat, nil
	}

	snapEnd := dec.InputOffset()
	if snapEnd >= fileSize {
		// Complete snapshot line with no trailing newline: accept its state and ask the next writer to compact.
		return 0, fileSize > 0, stat, nil
	}
	if _, err := f.Seek(snapEnd, io.SeekStart); err != nil {
		return 0, false, stat, err
	}
	lr := bufio.NewReaderSize(f, 64*1024)

	rest, readErr := lr.ReadBytes('\n')
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return 0, false, stat, readErr
	}
	if len(bytes.TrimSpace(rest)) > 0 {
		// Trailing non-whitespace on the Format 1 snapshot line is a corrupt snapshot, not a valid log.
		return 0, false, stat, fmt.Errorf("%s: trailing data on snapshot line", filepath.Base(path))
	}
	baseEnd := snapEnd + int64(len(rest))
	valid := baseEnd
	lastEndedWithNewline := len(rest) > 0 && rest[len(rest)-1] == '\n'

	if !errors.Is(readErr, io.EOF) {
		for {
			lineOff := valid
			line, lerr := lr.ReadBytes('\n')
			if lerr != nil && !errors.Is(lerr, io.EOF) {
				return 0, false, stat, lerr
			}
			if len(line) == 0 && errors.Is(lerr, io.EOF) {
				break
			}
			hasNL := len(line) > 0 && line[len(line)-1] == '\n'
			if len(bytes.TrimSpace(line)) > 0 {
				var d historyAnchorDelta
				if err := json.Unmarshal(line, &d); err != nil {
					// A partial final write ends at the last complete line. The same recovery is safe for a damaged
					// middle line: dropping later deltas only makes the next scan repeat pages and merge their anchors
					// again; no year state is advanced without its record.
					break
				}
				if d.V != historyAnchorDeltaVersion {
					return 0, false, stat, fmt.Errorf("%s: unsupported anchor delta version %d", filepath.Base(path), d.V)
				}
				onDeltaMeta(d)
				var sp anchorDiskSpan
				if len(line) > 0 && len(line) <= math.MaxInt32 {
					sp = anchorDiskSpan{off: lineOff, length: int32(len(line)), isDelta: true}
				}
				for _, a := range d.Anchors {
					onAnchor(a, sp)
				}
			}
			valid += int64(len(line))
			lastEndedWithNewline = hasNL
			if errors.Is(lerr, io.EOF) {
				break
			}
		}
	}

	if valid < fileSize || (fileSize > 0 && !lastEndedWithNewline) {
		// Never truncate here: this read also happens before the run lock is taken, while another process may be
		// appending. The next save holds the writer lock and atomically compacts the accepted state instead.
		needsCompact = true
	}
	deltaBytes = max(0, valid-baseEnd)
	return deltaBytes, needsCompact, stat, nil
}

// readHistoryAnchors reads either the append log or a legacy whole-file JSON document with default LRU bounds.
func readHistoryAnchors(path, source string) (*historyAnchorsCache, error) {
	return readHistoryAnchorsWithLimits(path, source, defaultHistoryAnchorMaxEntries, defaultHistoryAnchorMaxBytes)
}

func readHistoryAnchorsWithLimits(path, source string, maxEntries int, maxBytes int64) (*historyAnchorsCache, error) {
	// Older files and overlapping rescans can hold the same hit more than once. Build the key index up front so
	// every later writer (including keepAnchorHits for an unreadable chat) sees one record per chat and position.
	// When the store exceeds maxEntries or maxBytes, evicted chats reload by their indexed disk spans on demand
	// so every writer still sees the exact deduplicated record per chat and position.
	c := &historyAnchorsCache{
		Source:      source,
		Format:      historyAnchorFormat,
		backingPath: path,
		maxEntries:  maxEntries,
		maxBytes:    maxBytes,
		anchorIndex: make(map[historyAnchorKey]int),
		lru:         newAnchorChatLRU(),
		diskSpans:   make(map[string][]anchorDiskSpan),
	}
	evictedChats := make(map[string]bool)
	onEvict := func(chat string) {
		evictedChats[chat] = true
	}
	indexComplete := true

	deltaBytes, needsCompact, stat, err := streamAnchorFile(
		path,
		func(meta historyAnchorMeta) {
			c.Format = historyAnchorFormat
			c.Source = meta.Source
			c.Years = meta.Years
			c.Done = meta.Done
			c.LocalSeed = meta.LocalSeed
			c.Since = meta.Since
			c.UpdatedAt = meta.UpdatedAt
		},
		func(d historyAnchorDelta) {
			c.applyDeltaMeta(d)
		},
		func(a history.HistoryAnchor, sp anchorDiskSpan) {
			if a.Chat != "" && a.Position != "" {
				if sp.length > 0 {
					c.recordDiskSpan(a.Chat, sp)
				} else {
					indexComplete = false
				}
			}
			c.ingestLoadedAnchor(a, evictedChats, onEvict)
		},
	)
	if errors.Is(err, fs.ErrNotExist) {
		c.needsCompact = true
		c.diskIndexValid = true
		c.diskIndexSize = 0
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	if indexComplete {
		c.diskIndexValid = true
		c.diskIndexSize = stat.size
		c.diskIndexModTime = stat.modTime
	} else {
		c.invalidateDiskIndex()
	}
	c.deltaBytes = deltaBytes
	c.needsCompact = needsCompact || c.deltaBytes >= c.compactThreshold()
	return c, nil
}

func loadHistoryAnchorsWithLimits(data, source string, maxEntries int, maxBytes int64) (*historyAnchorsCache, error) {
	c, err := readHistoryAnchorsWithLimits(historyAnchorsPath(data, source), source, maxEntries, maxBytes)
	if err != nil {
		return nil, err
	}
	c.savedYears = cloneHistoryAnchorYears(c.Years)
	c.pendingAnchors = nil
	c.pendingAnchorIndex = make(map[historyAnchorKey]int)
	return c, nil
}

// loadHistoryAnchorsSummary streams only metadata and distinct (chat, source) pairs without
// retaining anchors or message bodies, keeping periodic completion and job-snapshot polls tiny.
func loadHistoryAnchorsSummary(data, source string) (*historyAnchorsSummary, error) {
	path := historyAnchorsPath(data, source)
	s := &historyAnchorsSummary{
		Source: source,
		Format: historyAnchorFormat,
	}
	_, _, _, err := streamAnchorFile(
		path,
		func(meta historyAnchorMeta) {
			s.Format = historyAnchorFormat
			s.Source = meta.Source
			s.Years = meta.Years
			s.Done = meta.Done
			s.LocalSeed = meta.LocalSeed
			s.Since = meta.Since
			s.UpdatedAt = meta.UpdatedAt
		},
		func(d historyAnchorDelta) {
			s.Done = d.Done
			s.Since = d.Since
			s.UpdatedAt = d.UpdatedAt
			if d.LocalSeed != nil {
				cp := *d.LocalSeed
				s.LocalSeed = &cp
			}
			for _, y := range d.Years {
				i := slices.IndexFunc(s.Years, func(old historyAnchorYear) bool { return old.Year == y.Year })
				if i >= 0 {
					s.Years[i] = y
				} else {
					s.Years = append(s.Years, y)
				}
			}
			sort.SliceStable(s.Years, func(i, j int) bool { return s.Years[i].Year > s.Years[j].Year })
		},
		func(a history.HistoryAnchor, _ anchorDiskSpan) {
			// Match full-load recordChat: ignore unusable entries with empty chat or position so
			// completion() and addUnlisted() agree on unlisted chats.
			if a.Chat != "" && a.Position != "" {
				s.recordChat(a.Chat, a.Source)
			}
		},
	)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	return s, nil
}

func (c *historyAnchorsCache) applyDeltaMeta(d historyAnchorDelta) {
	c.Done = d.Done
	c.Since = d.Since
	c.UpdatedAt = d.UpdatedAt
	if d.LocalSeed != nil {
		cp := *d.LocalSeed
		c.LocalSeed = &cp
	}
	for _, y := range d.Years {
		i := slices.IndexFunc(c.Years, func(old historyAnchorYear) bool { return old.Year == y.Year })
		if i >= 0 {
			c.Years[i] = y
		} else {
			c.Years = append(c.Years, y)
		}
	}
	sort.SliceStable(c.Years, func(i, j int) bool { return c.Years[i].Year > c.Years[j].Year })
}

func (c *historyAnchorsCache) ingestLoadedAnchor(a history.HistoryAnchor, evictedChats map[string]bool, onEvict func(string)) {
	if a.Chat == "" || a.Position == "" {
		if !c.evicted {
			c.Anchors = append(c.Anchors, a)
		}
		return
	}
	c.recordChat(a.Chat, a.Source)
	if !c.evicted {
		k := historyAnchorKey{chat: a.Chat, position: a.Position}
		if i, ok := c.anchorIndex[k]; ok {
			mergeHistoryAnchor(&c.Anchors[i], a)
		} else {
			c.anchorIndex[k] = len(c.Anchors)
			c.Anchors = append(c.Anchors, a)
		}
		c.lru.merge(a)
		c.enforceBounds(onEvict)
		return
	}
	// Once eviction has occurred, never insert a partial bucket for a chat whose earlier anchors
	// were already evicted during this stream; an on-demand miss reloads all of its indexed spans.
	if evictedChats[a.Chat] {
		return
	}
	c.lru.merge(a)
	c.enforceBounds(onEvict)
}

func cloneHistoryAnchorYears(years []historyAnchorYear) map[int]historyAnchorYear {
	out := make(map[int]historyAnchorYear, len(years))
	for _, y := range years {
		y.Periods = append([]historyAnchorPeriod(nil), y.Periods...)
		out[y.Year] = y
	}
	return out
}

func historyAnchorPeriodEqual(a, b historyAnchorPeriod) bool {
	return a.CursorPeak == b.CursorPeak && a.Pages == b.Pages && a.Descending == b.Descending &&
		a.MinSeenAt.Equal(b.MinSeenAt) && a.MaxSeenAt.Equal(b.MaxSeenAt) &&
		a.Cursor == b.Cursor && a.Done == b.Done && a.Hits == b.Hits && a.Partial == b.Partial &&
		a.Since.Equal(b.Since) && a.Until.Equal(b.Until)
}

func historyAnchorYearEqual(a, b historyAnchorYear) bool {
	if a.Split != b.Split || a.Year != b.Year || a.Cursor != b.Cursor || a.Done != b.Done || a.Hits != b.Hits ||
		a.Partial != b.Partial || !a.Since.Equal(b.Since) || !a.Until.Equal(b.Until) ||
		len(a.Periods) != len(b.Periods) {
		return false
	}
	for i := range a.Periods {
		if !historyAnchorPeriodEqual(a.Periods[i], b.Periods[i]) {
			return false
		}
	}
	return true
}

func (c *historyAnchorsCache) changedYears() []historyAnchorYear {
	var out []historyAnchorYear
	for _, y := range c.Years {
		old, ok := c.savedYears[y.Year]
		if !ok || !historyAnchorYearEqual(old, y) {
			out = append(out, y)
		}
	}
	return out
}

func (c *historyAnchorsCache) clearPending() {
	c.pendingAnchors = nil
	c.pendingAnchorIndex = make(map[historyAnchorKey]int)
}

func appendSynced(path string, raw []byte) (appendOff, newSize int64, modTime time.Time, err error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 0, 0, time.Time{}, err
	}
	infoBefore, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return 0, 0, time.Time{}, err
	}
	appendOff = infoBefore.Size()
	n, werr := f.Write(raw)
	if werr == nil && n != len(raw) {
		werr = io.ErrShortWrite
	}
	if werr == nil {
		werr = f.Sync()
	}
	if werr == nil {
		if infoAfter, serr := f.Stat(); serr == nil {
			newSize = infoAfter.Size()
			modTime = infoAfter.ModTime()
		}
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return appendOff, newSize, modTime, werr
}

func saveHistoryAnchors(data, source string, c *historyAnchorsCache, now time.Time) error {
	c.UpdatedAt = now.UTC()
	path := historyAnchorsPath(data, source)
	c.backingPath = path
	if c.savedYears == nil {
		// A cache built in memory rather than loaded has no baseline; its first save must create the snapshot.
		c.needsCompact = true
	}
	if c.needsCompact || c.deltaBytes >= c.compactThreshold() {
		return compactHistoryAnchors(path, c)
	}
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return compactHistoryAnchors(path, c)
		}
		return err
	}

	var seed *historyLocalAnchorSeed
	if c.LocalSeed != nil {
		cp := *c.LocalSeed
		seed = &cp
	}
	d := historyAnchorDelta{
		V:         historyAnchorDeltaVersion,
		UpdatedAt: c.UpdatedAt,
		Done:      c.Done,
		Since:     c.Since,
		LocalSeed: seed,
		Years:     c.changedYears(),
		Anchors:   c.pendingAnchors,
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if err := os.MkdirAll(Dir(data), 0o700); err != nil {
		return err
	}
	appendOff, newSize, modTime, err := appendSynced(path, raw)
	if err != nil {
		// The append may have left a partial line. A retry in this process must replace the whole log rather than
		// append behind a damaged record; load performs the same truncation after a restart.
		c.needsCompact = true
		c.invalidateDiskIndex()
		return err
	}

	if c.diskIndexValid {
		if len(raw) <= math.MaxInt32 && newSize > 0 {
			sp := anchorDiskSpan{off: appendOff, length: int32(len(raw)), isDelta: true}
			for _, a := range d.Anchors {
				if a.Chat != "" && a.Position != "" {
					c.recordDiskSpan(a.Chat, sp)
				}
			}
			c.diskIndexSize = newSize
			c.diskIndexModTime = modTime
		} else {
			c.invalidateDiskIndex()
		}
	}

	n := int64(len(raw))
	c.writeBytes += n
	c.appendBytes += n
	c.maxAppendBytes = max(c.maxAppendBytes, n)
	c.deltaBytes += n
	c.savedYears = cloneHistoryAnchorYears(c.Years)
	c.clearPending()
	c.needsCompact = c.deltaBytes >= c.compactThreshold()
	c.enforceBounds(nil)
	return nil
}

type countingBufWriter struct {
	bw *bufio.Writer
	n  int64
}

func (w *countingBufWriter) Write(p []byte) (int, error) {
	n, err := w.bw.Write(p)
	w.n += int64(n)
	return n, err
}

func (w *countingBufWriter) WriteString(s string) error {
	n, err := w.bw.WriteString(s)
	w.n += int64(n)
	return err
}

// compactAnchorMeta holds only the small deduplicated metadata of one anchor key during
// streaming compaction; on-disk Message payloads are NOT retained in memory across pass 1.
type compactAnchorMeta struct {
	key        historyAnchorKey
	mine       bool
	mention    bool
	at         time.Time
	source     string
	hasMessage bool
	msgSpan    anchorDiskSpan
	pendingMsg *history.SourceMessage
}

type compactOutputItem struct {
	key     historyAnchorKey
	unkeyed *history.HistoryAnchor
}

func compactHistoryAnchors(path string, c *historyAnchorsCache) error {
	c.Format = historyAnchorFormat
	c.backingPath = path
	written, newSpans, indexOK, stat, err := streamCompactSnapshot(path, c)
	if err != nil {
		return err
	}
	if indexOK {
		c.diskSpans = newSpans
		c.diskIndexValid = true
		c.diskIndexSize = stat.size
		c.diskIndexModTime = stat.modTime
	} else {
		c.invalidateDiskIndex()
	}
	c.writeBytes += written
	c.fullBytes += written
	c.fullWrites++
	c.deltaBytes = 0
	c.needsCompact = false
	c.savedYears = cloneHistoryAnchorYears(c.Years)
	c.clearPending()
	c.enforceBounds(nil)
	return nil
}

// streamCompactSnapshot atomically rewrites the Format 1 snapshot by streaming each anchor
// directly to a temporary file through a 64 KiB buffer, without materializing all anchors or
// a monolithic JSON byte slice in memory. When c.evicted is true, pass 1 deduplicates metadata
// only (no on-disk Message bodies retained) and pass 2 streams each anchor while reading any
// on-disk Message payload one span at a time via ReadAt.
func streamCompactSnapshot(path string, c *historyAnchorsCache) (written int64, newSpans map[string][]anchorDiskSpan, indexOK bool, stat anchorFileStat, retErr error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0, nil, false, anchorFileStat{}, err
	}

	var items []compactOutputItem
	var byKey map[historyAnchorKey]*compactAnchorMeta
	var oldFile *os.File

	if c.evicted {
		byKey = make(map[historyAnchorKey]*compactAnchorMeta)
		observe := func(a history.HistoryAnchor, sp anchorDiskSpan, fromPending bool) {
			if a.Chat == "" || a.Position == "" {
				cp := a
				items = append(items, compactOutputItem{unkeyed: &cp})
				return
			}
			k := historyAnchorKey{chat: a.Chat, position: a.Position}
			st, ok := byKey[k]
			if !ok {
				st = &compactAnchorMeta{key: k}
				byKey[k] = st
				items = append(items, compactOutputItem{key: k})
			}
			st.mine = st.mine || a.Mine
			st.mention = st.mention || a.Mention
			if st.at.IsZero() && !a.At.IsZero() {
				st.at = a.At
			}
			if st.source == "" {
				st.source = a.Source
			}
			if !st.hasMessage && a.Message != nil {
				st.hasMessage = true
				if fromPending {
					sanitizeHistoryAnchor(&a)
					st.pendingMsg = a.Message
				} else {
					st.msgSpan = sp
				}
			}
		}
		_, _, _, err := streamAnchorFile(
			path,
			func(historyAnchorMeta) {},
			func(historyAnchorDelta) {},
			func(a history.HistoryAnchor, sp anchorDiskSpan) {
				observe(a, sp, false)
			},
		)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return 0, nil, false, anchorFileStat{}, err
		}
		for _, a := range c.pendingAnchors {
			observe(a, anchorDiskSpan{}, true)
		}
		if f, err := os.Open(path); err == nil {
			oldFile = f
			defer oldFile.Close()
		} else if !errors.Is(err, fs.ErrNotExist) {
			return 0, nil, false, anchorFileStat{}, err
		}
	}

	tmp, err := os.CreateTemp(dir, ".anchors-*.tmp")
	if err != nil {
		return 0, nil, false, anchorFileStat{}, err
	}
	tmpPath := tmp.Name()
	defer func() {
		if retErr != nil {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		return 0, nil, false, anchorFileStat{}, err
	}

	cw := &countingBufWriter{bw: bufio.NewWriterSize(tmp, 64*1024)}
	writeJSONField := func(prefix string, v any) error {
		if err := cw.WriteString(prefix); err != nil {
			return err
		}
		raw, err := json.Marshal(v)
		if err != nil {
			return err
		}
		_, err = cw.Write(raw)
		return err
	}

	if err := cw.WriteString(`{"format":`); err != nil {
		return 0, nil, false, anchorFileStat{}, err
	}
	if err := writeJSONField("", historyAnchorFormat); err != nil {
		return 0, nil, false, anchorFileStat{}, err
	}
	if err := writeJSONField(`,"source":`, c.Source); err != nil {
		return 0, nil, false, anchorFileStat{}, err
	}
	if err := writeJSONField(`,"years":`, c.Years); err != nil {
		return 0, nil, false, anchorFileStat{}, err
	}

	newSpans = make(map[string][]anchorDiskSpan)
	indexOK = true
	writeAnchorElem := func(idx int, a history.HistoryAnchor) error {
		if idx > 0 {
			if err := cw.WriteString(","); err != nil {
				return err
			}
		}
		startOff := cw.n
		raw, err := json.Marshal(a)
		if err != nil {
			return err
		}
		if _, err := cw.Write(raw); err != nil {
			return err
		}
		endOff := cw.n
		if a.Chat != "" && a.Position != "" {
			if endOff > startOff && endOff-startOff <= math.MaxInt32 {
				newSpans[a.Chat] = append(newSpans[a.Chat], anchorDiskSpan{
					off:    startOff,
					length: int32(endOff - startOff),
				})
			} else {
				indexOK = false
			}
		}
		return nil
	}

	if c.evicted {
		if len(items) > 0 {
			if err := cw.WriteString(`,"anchors":[`); err != nil {
				return 0, nil, false, anchorFileStat{}, err
			}
			var readBuf []byte
			for idx, item := range items {
				var a history.HistoryAnchor
				if item.unkeyed != nil {
					a = *item.unkeyed
				} else {
					st := byKey[item.key]
					a = history.HistoryAnchor{
						Chat:     st.key.chat,
						Position: st.key.position,
						Source:   st.source,
						At:       st.at,
						Mine:     st.mine,
						Mention:  st.mention,
					}
					if st.pendingMsg != nil {
						a.Message = st.pendingMsg
					} else if st.hasMessage && oldFile != nil && st.msgSpan.length > 0 {
						msg, err := readAnchorMessageFromSpan(oldFile, st.msgSpan, st.key, &readBuf)
						if err != nil {
							return 0, nil, false, anchorFileStat{}, err
						}
						a.Message = msg
					}
				}
				if err := writeAnchorElem(idx, a); err != nil {
					return 0, nil, false, anchorFileStat{}, err
				}
			}
			if err := cw.WriteString("]"); err != nil {
				return 0, nil, false, anchorFileStat{}, err
			}
		}
	} else if len(c.Anchors) > 0 {
		if err := cw.WriteString(`,"anchors":[`); err != nil {
			return 0, nil, false, anchorFileStat{}, err
		}
		for idx, a := range c.Anchors {
			if err := writeAnchorElem(idx, a); err != nil {
				return 0, nil, false, anchorFileStat{}, err
			}
		}
		if err := cw.WriteString("]"); err != nil {
			return 0, nil, false, anchorFileStat{}, err
		}
	}

	if c.Done {
		if err := cw.WriteString(`,"done":true`); err != nil {
			return 0, nil, false, anchorFileStat{}, err
		}
	}
	if c.LocalSeed != nil {
		if err := writeJSONField(`,"local_seed":`, c.LocalSeed); err != nil {
			return 0, nil, false, anchorFileStat{}, err
		}
	}
	if !c.Since.IsZero() {
		if err := writeJSONField(`,"since":`, c.Since); err != nil {
			return 0, nil, false, anchorFileStat{}, err
		}
	}
	if err := writeJSONField(`,"updated_at":`, c.UpdatedAt); err != nil {
		return 0, nil, false, anchorFileStat{}, err
	}
	if err := cw.WriteString("}\n"); err != nil {
		return 0, nil, false, anchorFileStat{}, err
	}
	if err := cw.bw.Flush(); err != nil {
		return 0, nil, false, anchorFileStat{}, err
	}
	if err := tmp.Sync(); err != nil {
		return 0, nil, false, anchorFileStat{}, err
	}
	if err := tmp.Close(); err != nil {
		return 0, nil, false, anchorFileStat{}, err
	}
	if oldFile != nil {
		_ = oldFile.Close()
		oldFile = nil
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return 0, nil, false, anchorFileStat{}, err
	}
	if info, serr := os.Stat(path); serr == nil {
		stat = anchorFileStat{size: info.Size(), modTime: info.ModTime()}
	} else {
		indexOK = false
	}
	return cw.n, newSpans, indexOK, stat, nil
}

func readAnchorMessageFromSpan(f *os.File, sp anchorDiskSpan, key historyAnchorKey, buf *[]byte) (*history.SourceMessage, error) {
	if cap(*buf) < int(sp.length) {
		*buf = make([]byte, sp.length)
	} else {
		*buf = (*buf)[:sp.length]
	}
	if _, err := f.ReadAt(*buf, sp.off); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if sp.isDelta {
		var d historyAnchorDelta
		if err := json.Unmarshal(*buf, &d); err != nil {
			return nil, err
		}
		for _, a := range d.Anchors {
			if a.Chat == key.chat && a.Position == key.position && a.Message != nil {
				sanitizeHistoryAnchor(&a)
				return a.Message, nil
			}
		}
		return nil, nil
	}
	var a history.HistoryAnchor
	if err := json.Unmarshal(trimSnapshotElementPrefix(*buf), &a); err != nil {
		return nil, err
	}
	if a.Message != nil {
		sanitizeHistoryAnchor(&a)
		return a.Message, nil
	}
	return nil, nil
}
