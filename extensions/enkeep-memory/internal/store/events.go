package store

import (
	"bufio"
	"bytes"
	"compress/gzip"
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
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

const (
	// EventMaxLineBytes is the safe per-line memory ceiling for streaming JSONL readers (4 MiB).
	EventMaxLineBytes = 4 << 20
	// EventRotateBytes is the active events.jsonl size threshold for automatic gzip archival (16 MiB).
	EventRotateBytes = 16 << 20
	// EventArchiveMaxAgeMonths is the default age retention ceiling for archived event segments.
	EventArchiveMaxAgeMonths = 12
	// EventArchiveMaxTotalBytes is the default total compressed byte ceiling for events-archive/.
	EventArchiveMaxTotalBytes = 256 << 20
	// DefaultEventsLimit bounds Store.Events() so callers cannot accidentally materialize unbounded logs.
	DefaultEventsLimit = 100_000
	// eventBatchFlushChunk bounds in-memory EventBatch accumulation during large runs.
	eventBatchFlushChunk = 512
	// eventStreamBufSize is the bufio buffer size for streaming reads and writes (64 KiB).
	eventStreamBufSize = 64 * 1024
)

var (
	// ErrEventLineTooLong is returned when a JSONL line exceeds EventMaxLineBytes.
	ErrEventLineTooLong = errors.New("event log line exceeds maximum allowed size")
	// ErrStopStream lets a StreamEvents callback stop iteration early without error.
	ErrStopStream = errors.New("stop event stream")
)

// EventArchiveMeta describes one compressed archive segment under events-archive/.
type EventArchiveMeta struct {
	File           string `json:"file"`
	Lines          int    `json:"lines"`
	RawBytes       int64  `json:"raw_bytes"`
	GzBytes        int64  `json:"gz_bytes"`
	FirstAt        string `json:"first_at,omitempty"`
	LastAt         string `json:"last_at,omitempty"`
	SHA256Raw      string `json:"sha256_raw,omitempty"`
	SchemaVersions []int  `json:"schema_versions,omitempty"`
}

// ReadLineBounded reads a single line terminated by '\n' (or EOF) with a hard byte limit.
// Unlike bufio.Scanner (64 KiB cap), it safely supports lines up to maxBytes in O(line) memory
// while preventing unbounded allocation on malformed inputs without newlines.
func ReadLineBounded(br *bufio.Reader, maxBytes int) ([]byte, error) {
	if maxBytes <= 0 {
		maxBytes = EventMaxLineBytes
	}
	frag, err := br.ReadSlice('\n')
	if err == nil {
		if len(frag) > maxBytes {
			return nil, ErrEventLineTooLong
		}
		out := make([]byte, len(frag))
		copy(out, frag)
		return out, nil
	}
	if errors.Is(err, io.EOF) {
		if len(frag) == 0 {
			return nil, io.EOF
		}
		if len(frag) > maxBytes {
			return nil, ErrEventLineTooLong
		}
		out := make([]byte, len(frag))
		copy(out, frag)
		return out, nil
	}
	if !errors.Is(err, bufio.ErrBufferFull) {
		return nil, err
	}
	var buf bytes.Buffer
	buf.Grow(min(len(frag)*2, maxBytes))
	buf.Write(frag)
	for errors.Is(err, bufio.ErrBufferFull) {
		frag, err = br.ReadSlice('\n')
		if buf.Len()+len(frag) > maxBytes {
			// Drain remainder of oversized line so caller can fail cleanly without partial state.
			for errors.Is(err, bufio.ErrBufferFull) {
				_, err = br.ReadSlice('\n')
			}
			return nil, ErrEventLineTooLong
		}
		buf.Write(frag)
		if err != nil && !errors.Is(err, bufio.ErrBufferFull) && !errors.Is(err, io.EOF) {
			return nil, err
		}
	}
	return buf.Bytes(), nil
}

// SyncDir flushes directory metadata after atomic renames (best-effort on filesystems that do not support dir sync).
func SyncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	cerr := d.Close()
	if err != nil {
		return err
	}
	return cerr
}

func (s *Store) eventsPath() string {
	return filepath.Join(s.Dir, "events.jsonl")
}

func (s *Store) eventsArchiveDir() string {
	return filepath.Join(s.Dir, "events-archive")
}

func (s *Store) eventRotateLimit() int64 {
	if s.evRotateMax > 0 {
		return s.evRotateMax
	}
	return EventRotateBytes
}

// SetEventRotateBytes overrides the active events.jsonl rotation threshold (useful for tests).
func (s *Store) SetEventRotateBytes(limit int64) {
	s.evRotateMax = limit
}

// BeginEventBatch buffers subsequent AppendEvents calls until EndEventBatch or FlushEvents.
// Nested calls are refcounted; chunks auto-flush at eventBatchFlushChunk to keep RAM O(1).
// Call with the store's lock held.
func (s *Store) BeginEventBatch() {
	if s.evBatchDepth == 0 {
		s.evBatchWritten = 0
	}
	s.evBatchDepth++
}

// EndEventBatch closes one batch nesting level and flushes when the outermost batch finishes.
// When zero events were appended during the batch, it skips disk sync and rotation completely so
// read-only or 0-hit passes never spuriously rotate large uncompacted event logs.
// Call with the store's lock held.
func (s *Store) EndEventBatch() error {
	if s.evBatchDepth > 0 {
		s.evBatchDepth--
	}
	if s.evBatchDepth == 0 {
		written := s.evBatchWritten
		s.evBatchWritten = 0
		if written == 0 && len(s.evBatch) == 0 {
			return nil
		}
		if len(s.evBatch) > 0 {
			return s.FlushEvents()
		}
		return s.maybeRotateEvents("")
	}
	return nil
}

// FlushEvents writes any buffered EventBatch records to events.jsonl, syncs, and rotates if needed.
// When no events are buffered, FlushEvents is a zero-cost no-op (never spuriously rotates).
// Call with the store's lock held.
func (s *Store) FlushEvents() error {
	if s.NoEvents || s.Dir == "" {
		s.evBatch = nil
		return nil
	}
	if len(s.evBatch) == 0 {
		return nil
	}
	evs := s.evBatch
	s.evBatch = nil
	return s.writeEventsChunk(evs, true)
}

// AppendEvents appends events to the event log (buffered if BeginEventBatch is active, else flushed immediately).
// Call with the store's lock held.
func (s *Store) AppendEvents(evs ...entry.Event) error {
	if len(evs) == 0 || s.NoEvents || s.Dir == "" {
		return nil
	}
	if s.evBatchDepth > 0 {
		s.evBatchWritten += len(evs)
		s.evBatch = append(s.evBatch, evs...)
		if len(s.evBatch) >= eventBatchFlushChunk {
			chunk := s.evBatch
			s.evBatch = nil
			return s.writeEventsChunk(chunk, false)
		}
		return nil
	}
	return s.writeEventsChunk(evs, true)
}

func eventMonth(at string) string {
	if len(at) >= 7 && at[4] == '-' {
		return at[:7]
	}
	return ""
}

func (s *Store) writeEventsChunk(evs []entry.Event, syncFile bool) error {
	if len(evs) == 0 || s.NoEvents || s.Dir == "" {
		return nil
	}
	if s.txnEvents {
		return s.writeTxnEventsLocked(evs) // a daily pass in flight: staged until its commit
	}
	// Check cross-month rollover before appending so active events.jsonl stays single-month when crossing months.
	if incoming := eventMonth(evs[0].At); incoming != "" {
		if err := s.maybeRotateForMonth(incoming); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(s.eventsPath(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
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
	if syncFile {
		if err := f.Sync(); err != nil {
			f.Close()
			return err
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	return s.maybeRotateEvents(eventMonth(evs[len(evs)-1].At))
}

func firstEventMonthInFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	br := bufio.NewReaderSize(f, 8*1024)
	for {
		line, err := ReadLineBounded(br, EventMaxLineBytes)
		if errors.Is(err, io.EOF) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		var env struct {
			At string `json:"at"`
		}
		if json.Unmarshal(trimmed, &env) == nil && env.At != "" {
			return eventMonth(env.At), nil
		}
		return "", nil
	}
}

func (s *Store) maybeRotateForMonth(incomingMonth string) error {
	if incomingMonth == "" {
		return nil
	}
	info, err := os.Stat(s.eventsPath())
	if errors.Is(err, os.ErrNotExist) || err != nil || info.Size() == 0 {
		return nil
	}
	firstM, err := firstEventMonthInFile(s.eventsPath())
	if err != nil || firstM == "" || firstM >= incomingMonth {
		return nil
	}
	return s.RotateEvents()
}

func (s *Store) maybeRotateEvents(currentMonth string) error {
	if s.txnEvents {
		return nil
	}
	info, err := os.Stat(s.eventsPath())
	if errors.Is(err, os.ErrNotExist) || err != nil || info.Size() == 0 {
		return nil
	}
	if info.Size() >= s.eventRotateLimit() {
		return s.RotateEvents()
	}
	if currentMonth != "" {
		firstM, err := firstEventMonthInFile(s.eventsPath())
		if err == nil && firstM != "" && firstM < currentMonth {
			return s.RotateEvents()
		}
	}
	return nil
}

// RotateEvents atomically archives the active events.jsonl into events-archive/events-YYYY-MM-NNN.jsonl.gz
// plus its sidecar .meta.json, then enforces retention limits. Call with the store's lock held.
func (s *Store) RotateEvents() error {
	if s.txnEvents {
		return nil // events.jsonl is not touched while a daily pass stages its events
	}
	if s.Dir == "" {
		return nil
	}
	activePath := s.eventsPath()
	info, err := os.Stat(activePath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Size() == 0 {
		return nil
	}
	archDir := s.eventsArchiveDir()
	if err := os.MkdirAll(archDir, 0o700); err != nil {
		return err
	}
	rotPath := filepath.Join(archDir, fmt.Sprintf(".rotating-%d.jsonl", s.Now().UTC().UnixNano()))
	if err := os.Rename(activePath, rotPath); err != nil {
		return err
	}
	_ = SyncDir(s.Dir)
	if _, _, err := WriteEventArchiveFromFile(archDir, rotPath); err != nil {
		return err
	}
	_ = os.Remove(rotPath)
	_ = SyncDir(archDir)
	return s.PruneEventArchives()
}

// RecoverRotatingEvents completes archival of any .rotating-*.jsonl left behind by an interrupted rotation.
func (s *Store) RecoverRotatingEvents() error {
	if s.Dir == "" {
		return nil
	}
	archDir := s.eventsArchiveDir()
	matches, err := filepath.Glob(filepath.Join(archDir, ".rotating-*.jsonl"))
	if err != nil || len(matches) == 0 {
		return nil
	}
	sort.Strings(matches)
	for _, rotPath := range matches {
		info, err := os.Stat(rotPath)
		if err != nil || info.IsDir() {
			continue
		}
		if info.Size() == 0 {
			_ = os.Remove(rotPath)
			continue
		}
		if _, _, err := WriteEventArchiveFromFile(archDir, rotPath); err != nil {
			return err
		}
		_ = os.Remove(rotPath)
	}
	_ = SyncDir(archDir)
	return s.PruneEventArchives()
}

// WriteEventArchiveFromFile streams a raw JSONL file into a new gzipped archive segment and sidecar .meta.json
// inside archiveDir using O(1) memory.
func WriteEventArchiveFromFile(archiveDir, rawPath string) (string, *EventArchiveMeta, error) {
	if err := os.MkdirAll(archiveDir, 0o700); err != nil {
		return "", nil, err
	}
	in, err := os.Open(rawPath)
	if err != nil {
		return "", nil, err
	}
	defer in.Close()

	tmp, err := os.CreateTemp(archiveDir, ".events-tmp-*.jsonl.gz")
	if err != nil {
		return "", nil, err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	bw := bufio.NewWriterSize(tmp, eventStreamBufSize)
	gz, err := gzip.NewWriterLevel(bw, gzip.BestSpeed)
	if err != nil {
		tmp.Close()
		return "", nil, err
	}
	hasher := sha256.New()
	meta := &EventArchiveMeta{}
	verSet := map[int]bool{}
	month := ""

	br := bufio.NewReaderSize(in, eventStreamBufSize)
	for {
		line, err := ReadLineBounded(br, EventMaxLineBytes)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			gz.Close()
			tmp.Close()
			return "", nil, err
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		// Ensure every archived line ends with '\n'.
		if len(line) == 0 || line[len(line)-1] != '\n' {
			line = append(line, '\n')
		}
		if _, err := gz.Write(line); err != nil {
			gz.Close()
			tmp.Close()
			return "", nil, err
		}
		_, _ = hasher.Write(line)
		meta.Lines++
		meta.RawBytes += int64(len(line))

		var env struct {
			V  int    `json:"v"`
			At string `json:"at"`
		}
		if json.Unmarshal(trimmed, &env) == nil {
			v := env.V
			if v < 2 {
				v = 1
			}
			verSet[v] = true
			if env.At != "" {
				if meta.FirstAt == "" || env.At < meta.FirstAt {
					meta.FirstAt = env.At
				}
				if meta.LastAt == "" || env.At > meta.LastAt {
					meta.LastAt = env.At
				}
				if month == "" {
					month = eventMonth(env.At)
				}
			}
		}
	}
	if err := gz.Close(); err != nil {
		tmp.Close()
		return "", nil, err
	}
	if err := bw.Flush(); err != nil {
		tmp.Close()
		return "", nil, err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return "", nil, err
	}
	info, err := tmp.Stat()
	if err != nil {
		tmp.Close()
		return "", nil, err
	}
	meta.GzBytes = info.Size()
	if err := tmp.Close(); err != nil {
		return "", nil, err
	}

	if month == "" {
		month = time.Now().UTC().Format("2006-01")
	}
	for v := range verSet {
		meta.SchemaVersions = append(meta.SchemaVersions, v)
	}
	sort.Ints(meta.SchemaVersions)
	meta.SHA256Raw = hex.EncodeToString(hasher.Sum(nil))

	segName, err := nextArchiveSegmentName(archiveDir, month)
	if err != nil {
		return "", nil, err
	}
	segPath := filepath.Join(archiveDir, segName)
	meta.File = segName
	if err := os.Rename(tmpName, segPath); err != nil {
		return "", nil, err
	}
	metaPath := archiveMetaPath(segPath)
	if err := writeJSONAtomic(metaPath, meta); err != nil {
		return segPath, meta, err
	}
	_ = SyncDir(archiveDir)
	return segPath, meta, nil
}

func archiveMetaPath(segPath string) string {
	base := strings.TrimSuffix(segPath, ".jsonl.gz")
	return base + ".meta.json"
}

func nextArchiveSegmentName(archiveDir, month string) (string, error) {
	prefix := "events-" + month + "-"
	matches, err := filepath.Glob(filepath.Join(archiveDir, prefix+"*.jsonl.gz"))
	if err != nil {
		return "", err
	}
	maxSeq := 0
	for _, p := range matches {
		name := filepath.Base(p)
		rest := strings.TrimPrefix(name, prefix)
		rest = strings.TrimSuffix(rest, ".jsonl.gz")
		if n, err := strconv.Atoi(rest); err == nil && n > maxSeq {
			maxSeq = n
		}
	}
	return fmt.Sprintf("%s%03d.jsonl.gz", prefix, maxSeq+1), nil
}

// EventArchiveSegments returns sorted absolute paths of all archived event segments.
func (s *Store) EventArchiveSegments() ([]string, error) {
	if s.Dir == "" {
		return nil, nil
	}
	matches, err := filepath.Glob(filepath.Join(s.eventsArchiveDir(), "events-*.jsonl.gz"))
	if err != nil {
		return nil, err
	}
	sort.Strings(matches)
	return matches, nil
}

// PruneEventArchives enforces the 12-month age cap and 256 MiB total size cap on events-archive/,
// deleting the oldest segments first.
func (s *Store) PruneEventArchives() error {
	segs, err := s.EventArchiveSegments()
	if err != nil || len(segs) == 0 {
		return err
	}
	type segInfo struct {
		path  string
		month string
		size  int64
	}
	var list []segInfo
	var total int64
	latestMonth := ""
	for _, p := range segs {
		fi, err := os.Stat(p)
		if err != nil {
			continue
		}
		m := archiveSegmentMonth(filepath.Base(p))
		if m > latestMonth {
			latestMonth = m
		}
		list = append(list, segInfo{path: p, month: m, size: fi.Size()})
		total += fi.Size()
	}
	if len(list) == 0 {
		return nil
	}
	cutoffMonth := ""
	if latestMonth != "" {
		if t, err := time.Parse("2006-01", latestMonth); err == nil {
			cutoffMonth = t.AddDate(0, -(EventArchiveMaxAgeMonths - 1), 0).Format("2006-01")
		}
	}
	removeSeg := func(seg segInfo) {
		_ = os.Remove(seg.path)
		_ = os.Remove(archiveMetaPath(seg.path))
		total -= seg.size
	}
	kept := list[:0]
	for _, seg := range list {
		if cutoffMonth != "" && seg.month != "" && seg.month < cutoffMonth {
			removeSeg(seg)
			continue
		}
		kept = append(kept, seg)
	}
	for len(kept) > 1 && total > EventArchiveMaxTotalBytes {
		removeSeg(kept[0])
		kept = kept[1:]
	}
	return nil
}

func archiveSegmentMonth(base string) string {
	rest, ok := strings.CutPrefix(base, "events-")
	if !ok || len(rest) < 7 || rest[4] != '-' {
		return ""
	}
	return rest[:7]
}

// StreamEvents streams every event oldest-first across events-archive/events-*.jsonl.gz followed by
// active events.jsonl in O(1) memory (< 256 KiB). Returning ErrStopStream stops early without error.
func (s *Store) StreamEvents(fn func(*entry.Event) error) error {
	if s.Dir == "" {
		return nil
	}
	if len(s.evBatch) > 0 {
		if err := s.FlushEvents(); err != nil {
			return err
		}
	}
	segs, err := s.EventArchiveSegments()
	if err != nil {
		return err
	}
	for _, seg := range segs {
		if err := streamEventGzipFile(seg, fn); err != nil {
			if errors.Is(err, ErrStopStream) {
				return nil
			}
			return fmt.Errorf("stream %s: %w", filepath.Base(seg), err)
		}
	}
	if err := streamEventPlainFile(s.eventsPath(), fn); err != nil {
		if errors.Is(err, ErrStopStream) {
			return nil
		}
		return err
	}
	return nil
}

func streamEventGzipFile(path string, fn func(*entry.Event) error) error {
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
	return streamEventReader(gz, fn)
}

func streamEventPlainFile(path string, fn func(*entry.Event) error) error {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	return streamEventReader(f, fn)
}

func streamEventReader(r io.Reader, fn func(*entry.Event) error) error {
	br := bufio.NewReaderSize(r, eventStreamBufSize)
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
		var ev entry.Event
		if err := json.Unmarshal(trimmed, &ev); err != nil {
			return err
		}
		if err := fn(&ev); err != nil {
			return err
		}
	}
}

// Events reads up to DefaultEventsLimit events via StreamEvents (for tests and small offline tools).
func (s *Store) Events() ([]entry.Event, error) {
	return s.EventsLimit(DefaultEventsLimit)
}

// EventsLimit reads at most limit events oldest-first via StreamEvents (limit <= 0 uses DefaultEventsLimit).
func (s *Store) EventsLimit(limit int) ([]entry.Event, error) {
	if limit <= 0 {
		limit = DefaultEventsLimit
	}
	var out []entry.Event
	err := s.StreamEvents(func(ev *entry.Event) error {
		if len(out) >= limit {
			return ErrStopStream
		}
		out = append(out, *ev)
		return nil
	})
	return out, err
}

func eventEqual(a, b *entry.Event) bool {
	return a.V == b.V &&
		a.At == b.At &&
		a.Run == b.Run &&
		a.Kind == b.Kind &&
		a.Entry == b.Entry &&
		a.Other == b.Other &&
		a.From == b.From &&
		a.To == b.To &&
		a.Detail == b.Detail &&
		bytes.Equal(a.Patch, b.Patch) &&
		bytes.Equal(a.Data, b.Data)
}

func cloneEventFields(ev *entry.Event) entry.Event {
	cp := *ev
	if len(ev.Patch) > 0 {
		cp.Patch = bytes.Clone(ev.Patch)
	}
	if len(ev.Data) > 0 {
		cp.Data = bytes.Clone(ev.Data)
	}
	return cp
}

// RewriteEvents streams through all archived segments and active events.jsonl in O(1) memory, applying keep to each
// event. Untouched archive segments incur zero disk writes and keep their bytes and mtime intact.
// Call with the store's lock held.
func (s *Store) RewriteEvents(keep func(*entry.Event) bool) error {
	if s.TxnActive() {
		return ErrTxnActive
	}
	if s.Dir == "" || s.NoEvents {
		return nil
	}
	if len(s.evBatch) > 0 {
		if err := s.FlushEvents(); err != nil {
			return err
		}
	}
	segs, err := s.EventArchiveSegments()
	if err != nil {
		return err
	}
	for _, seg := range segs {
		if err := rewriteEventArchiveSegment(seg, keep); err != nil {
			return fmt.Errorf("rewrite %s: %w", filepath.Base(seg), err)
		}
	}
	return rewriteActiveEventsFile(s.eventsPath(), keep)
}

func rewriteActiveEventsFile(path string, keep func(*entry.Event) bool) error {
	in, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer in.Close()

	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".events-tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	bw := bufio.NewWriterSize(tmp, eventStreamBufSize)
	enc := json.NewEncoder(bw)
	enc.SetEscapeHTML(false)

	br := bufio.NewReaderSize(in, eventStreamBufSize)
	changed := false
	for {
		line, err := ReadLineBounded(br, EventMaxLineBytes)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			tmp.Close()
			return err
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		var ev entry.Event
		if err := json.Unmarshal(trimmed, &ev); err != nil {
			tmp.Close()
			return err
		}
		before := cloneEventFields(&ev)
		if !keep(&ev) {
			changed = true
			continue
		}
		if !eventEqual(&before, &ev) {
			changed = true
			if err := enc.Encode(ev); err != nil {
				tmp.Close()
				return err
			}
			continue
		}
		// Unchanged event: copy original bytes directly to avoid unnecessary re-encoding.
		if _, err := bw.Write(trimmed); err != nil {
			tmp.Close()
			return err
		}
		if err := bw.WriteByte('\n'); err != nil {
			tmp.Close()
			return err
		}
	}
	if !changed {
		_ = tmp.Close()
		return nil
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
	if err := in.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	_ = SyncDir(dir)
	return nil
}

func rewriteEventArchiveSegment(segPath string, keep func(*entry.Event) bool) error {
	// Pass 1: read-only streaming scan; exits immediately on first hit, avoiding any write on untouched segments.
	hit := false
	if err := streamEventGzipFile(segPath, func(ev *entry.Event) error {
		before := cloneEventFields(ev)
		if !keep(ev) || !eventEqual(&before, ev) {
			hit = true
			return ErrStopStream
		}
		return nil
	}); err != nil && !errors.Is(err, ErrStopStream) {
		return err
	}
	if !hit {
		return nil
	}

	// Pass 2: stream-rewrite only the hit segment to a temp .gz file and atomically replace it + update .meta.json.
	in, err := os.Open(segPath)
	if err != nil {
		return err
	}
	defer in.Close()
	gzIn, err := gzip.NewReader(in)
	if err != nil {
		return err
	}
	defer gzIn.Close()

	dir := filepath.Dir(segPath)
	tmp, err := os.CreateTemp(dir, ".events-tmp-*.jsonl.gz")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	bw := bufio.NewWriterSize(tmp, eventStreamBufSize)
	gzOut, err := gzip.NewWriterLevel(bw, gzip.BestSpeed)
	if err != nil {
		tmp.Close()
		return err
	}
	hasher := sha256.New()
	meta := &EventArchiveMeta{File: filepath.Base(segPath)}
	verSet := map[int]bool{}
	var lineBuf bytes.Buffer
	lineEnc := json.NewEncoder(&lineBuf)
	lineEnc.SetEscapeHTML(false)

	br := bufio.NewReaderSize(gzIn, eventStreamBufSize)
	for {
		line, err := ReadLineBounded(br, EventMaxLineBytes)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			gzOut.Close()
			tmp.Close()
			return err
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		var ev entry.Event
		if err := json.Unmarshal(trimmed, &ev); err != nil {
			gzOut.Close()
			tmp.Close()
			return err
		}
		before := cloneEventFields(&ev)
		if !keep(&ev) {
			continue
		}
		var outLine []byte
		if !eventEqual(&before, &ev) {
			lineBuf.Reset()
			if err := lineEnc.Encode(ev); err != nil {
				gzOut.Close()
				tmp.Close()
				return err
			}
			outLine = lineBuf.Bytes()
		} else {
			outLine = trimmed
			outLine = append(outLine, '\n')
		}
		if _, err := gzOut.Write(outLine); err != nil {
			gzOut.Close()
			tmp.Close()
			return err
		}
		_, _ = hasher.Write(outLine)
		meta.Lines++
		meta.RawBytes += int64(len(outLine))
		v := ev.V
		if v < 2 {
			v = 1
		}
		verSet[v] = true
		if ev.At != "" {
			if meta.FirstAt == "" || ev.At < meta.FirstAt {
				meta.FirstAt = ev.At
			}
			if meta.LastAt == "" || ev.At > meta.LastAt {
				meta.LastAt = ev.At
			}
		}
	}
	if err := gzOut.Close(); err != nil {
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
	fi, err := tmp.Stat()
	if err != nil {
		tmp.Close()
		return err
	}
	meta.GzBytes = fi.Size()
	if err := tmp.Close(); err != nil {
		return err
	}
	_ = gzIn.Close()
	_ = in.Close()

	if meta.Lines == 0 {
		_ = os.Remove(segPath)
		_ = os.Remove(archiveMetaPath(segPath))
		_ = SyncDir(dir)
		return nil
	}
	for v := range verSet {
		meta.SchemaVersions = append(meta.SchemaVersions, v)
	}
	sort.Ints(meta.SchemaVersions)
	meta.SHA256Raw = hex.EncodeToString(hasher.Sum(nil))
	if err := os.Rename(tmpName, segPath); err != nil {
		return err
	}
	if err := writeJSONAtomic(archiveMetaPath(segPath), meta); err != nil {
		return err
	}
	_ = SyncDir(dir)
	return nil
}

// EventLogStats reports active and archived event log sizes for telemetry and diagnostics.
type EventLogStats struct {
	ActiveBytes   int64
	ArchiveCount  int
	ArchiveBytes  int64
	ArchiveRawSum int64
}

// EventStats inspects events.jsonl and events-archive/ sizes without reading event contents.
func (s *Store) EventStats() EventLogStats {
	var st EventLogStats
	if s == nil || s.Dir == "" {
		return st
	}
	if fi, err := os.Stat(s.eventsPath()); err == nil {
		st.ActiveBytes = fi.Size()
	}
	segs, err := s.EventArchiveSegments()
	if err != nil {
		return st
	}
	st.ArchiveCount = len(segs)
	for _, seg := range segs {
		if fi, err := os.Stat(seg); err == nil {
			st.ArchiveBytes += fi.Size()
		}
		if raw, err := os.ReadFile(archiveMetaPath(seg)); err == nil {
			var meta EventArchiveMeta
			if json.Unmarshal(raw, &meta) == nil {
				st.ArchiveRawSum += meta.RawBytes
			}
		}
	}
	return st
}
