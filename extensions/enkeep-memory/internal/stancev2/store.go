package stancev2

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/history"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stance"
)

const maxEventLineBytes = 1 << 20 // 1 MiB safety bound per JSONL line

// maxEventsFileBytes is overridable in package tests to exercise rolling archive compression.
var maxEventsFileBytes int64 = DefaultMaxEventsFileBytes

// processLocks serializes goroutines inside one process alongside OS flock.
var processLocks sync.Map // canonical lock path -> *sync.Mutex

func lockMutexFor(path string) *sync.Mutex {
	v, _ := processLocks.LoadOrStore(path, &sync.Mutex{})
	return v.(*sync.Mutex)
}

// StoreDir returns <dataDir>/stance-shadow-v2.
func StoreDir(dataDir string) string {
	d := strings.TrimSpace(dataDir)
	if d == "" {
		return ""
	}
	return filepath.Join(d, SubDir)
}

// LockPath returns <dataDir>/stance-shadow-v2/stance-v2.lock.
func LockPath(dataDir string) string {
	return filepath.Join(StoreDir(dataDir), LockFile)
}

// EventsPath returns <dataDir>/stance-shadow-v2/events.jsonl.
func EventsPath(dataDir string) string {
	return filepath.Join(StoreDir(dataDir), EventsFile)
}

// PositionsPath returns <dataDir>/stance-shadow-v2/positions.json.
func PositionsPath(dataDir string) string {
	return filepath.Join(StoreDir(dataDir), PositionsFile)
}

// ProcessedRefsPath returns <dataDir>/stance-shadow-v2/processed-refs.json.
func ProcessedRefsPath(dataDir string) string {
	return filepath.Join(StoreDir(dataDir), ProcessedRefsFile)
}

// MetricsDailyPath returns <dataDir>/stance-shadow-v2/metrics-daily.jsonl.
func MetricsDailyPath(dataDir string) string {
	return filepath.Join(StoreDir(dataDir), MetricsDailyFile)
}

// ArchivePath returns <dataDir>/stance-shadow-v2/archive.
func ArchivePath(dataDir string) string {
	return filepath.Join(StoreDir(dataDir), ArchiveDir)
}

// AcquireFileLock acquires both an in-process mutex and an OS-level exclusive
// advisory lock (flock LOCK_EX) on <dataDir>/stance-shadow-v2/stance-v2.lock.
// Callers MUST invoke the returned release function and NEVER hold this lock
// across model calls or nested with Store.mu / stances-state.lock.
func AcquireFileLock(dataDir string) (func(), error) {
	sub := StoreDir(dataDir)
	if sub == "" {
		return nil, errors.New("stancev2 lock dir is empty")
	}
	if err := os.MkdirAll(sub, 0o700); err != nil {
		return nil, fmt.Errorf("mkdir %s for stancev2 lock: %w", sub, err)
	}
	lp := filepath.Join(sub, LockFile)
	if abs, err := filepath.Abs(lp); err == nil {
		lp = abs
	}
	mu := lockMutexFor(lp)
	mu.Lock()

	f, err := os.OpenFile(lp, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		mu.Unlock()
		return nil, fmt.Errorf("open %s: %w", LockFile, err)
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if err == nil {
			break
		}
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		_ = f.Close()
		mu.Unlock()
		return nil, fmt.Errorf("flock %s: %w", LockFile, err)
	}

	var once sync.Once
	return func() {
		once.Do(func() {
			_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			_ = f.Close()
			mu.Unlock()
		})
	}, nil
}

// cleanupOrphanTmpFilesLocked removes leftover hidden temporary files left by
// a prior crash mid-atomic-write inside stance-shadow-v2/ and archive/.
// Caller MUST hold stance-v2.lock so no active writer is racing.
func cleanupOrphanTmpFilesLocked(dataDir string) {
	for _, dir := range []string{StoreDir(dataDir), ArchivePath(dataDir)} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, de := range entries {
			if de.IsDir() {
				continue
			}
			name := de.Name()
			if strings.HasPrefix(name, ".") && strings.HasSuffix(name, ".tmp") {
				_ = os.Remove(filepath.Join(dir, name))
			}
		}
	}
}

// LoadEventsAndRepair reads all archived events and active events.jsonl,
// automatically truncating any torn trailing line in events.jsonl and
// quarantining any mid-file corrupt lines to events.corrupt-*.jsonl (0600)
// so neither daily runs nor ForgetSources are ever permanently bricked.
func LoadEventsAndRepair(dataDir string) ([]StanceEvent, bool, error) {
	var all []StanceEvent
	seenID := make(map[string]bool)
	seenIdem := make(map[string]bool)

	appendUnique := func(ev StanceEvent) {
		id := ev.EventID
		if id == "" {
			id = DeterministicEventID(ev)
			ev.EventID = id
		}
		if seenID[id] {
			return
		}
		if ev.IdempotencyKey != "" && seenIdem[ev.IdempotencyKey] {
			return
		}
		seenID[id] = true
		if ev.IdempotencyKey != "" {
			seenIdem[ev.IdempotencyKey] = true
		}
		all = append(all, ev)
	}

	archEvents, err := loadArchiveEvents(dataDir)
	if err != nil {
		return nil, false, err
	}
	for _, ev := range archEvents {
		appendUnique(ev)
	}

	active, repaired, err := loadActiveEventsFile(EventsPath(dataDir), true)
	if err != nil {
		return nil, repaired, err
	}
	for _, ev := range active {
		appendUnique(ev)
	}
	return all, repaired, nil
}

// LoadEventsReadOnly reads archived and active events without mutating disk.
func LoadEventsReadOnly(dataDir string) ([]StanceEvent, bool, error) {
	var all []StanceEvent
	seenID := make(map[string]bool)
	seenIdem := make(map[string]bool)

	appendUnique := func(ev StanceEvent) {
		id := ev.EventID
		if id == "" {
			id = DeterministicEventID(ev)
			ev.EventID = id
		}
		if seenID[id] {
			return
		}
		if ev.IdempotencyKey != "" && seenIdem[ev.IdempotencyKey] {
			return
		}
		seenID[id] = true
		if ev.IdempotencyKey != "" {
			seenIdem[ev.IdempotencyKey] = true
		}
		all = append(all, ev)
	}

	archEvents, err := loadArchiveEvents(dataDir)
	if err != nil {
		return nil, false, err
	}
	for _, ev := range archEvents {
		appendUnique(ev)
	}

	active, torn, err := loadActiveEventsFile(EventsPath(dataDir), false)
	if err != nil {
		return nil, torn, err
	}
	for _, ev := range active {
		appendUnique(ev)
	}
	return all, torn, nil
}

// loadActiveEventsFile scans events.jsonl.
// corruptLineMeta stores strictly content-free diagnostic metadata for a skipped
// corrupt JSONL line. It NEVER stores raw text, quotes, propositions, or source refs.
type corruptLineMeta struct {
	RecordedAt string `json:"recorded_at"`
	SourceFile string `json:"source_file"`
	LineNumber int    `json:"line_number"`
	ByteOffset int64  `json:"byte_offset"`
	ByteLength int    `json:"byte_length"`
	SHA256     string `json:"sha256"`
	Reason     string `json:"reason"`
}

func makeCorruptLineMeta(sourceFile string, lineNum int, byteOffset int64, raw []byte, reason string) corruptLineMeta {
	sum := sha256.Sum256(raw)
	return corruptLineMeta{
		RecordedAt: time.Now().UTC().Format(time.RFC3339),
		SourceFile: filepath.Base(sourceFile),
		LineNumber: lineNum,
		ByteOffset: byteOffset,
		ByteLength: len(raw),
		SHA256:     hex.EncodeToString(sum[:]),
		Reason:     reason,
	}
}

func sha256HexString(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func deterministicIdempotencyKey(ref, fp string, slot int) string {
	h := sha256.New()
	_, _ = h.Write([]byte(strings.TrimSpace(ref)))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(strings.TrimSpace(fp)))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(strconv.Itoa(slot)))
	return "idem-" + hex.EncodeToString(h.Sum(nil)[:12])
}

// loadActiveEventsFile reads events.jsonl with strict corruption handling:
//   - Trailing incomplete/unparseable line (even followed by blank lines): repaired
//     by truncating cleanly to the exact byte offset of the last valid record.
//   - Mid-file corrupt line (followed by valid records): when repair=true, content-free
//     metadata (line number, byte offset, length, SHA-256, static reason) is recorded
//     to events.corrupt-<ts>.jsonl (0600) and events.jsonl is atomically rewritten
//     with the valid records so ForgetSources and daily passes never brick permanently
//     and no raw message text or source ref is ever retained in quarantine files.
func loadActiveEventsFile(path string, repair bool) ([]StanceEvent, bool, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}

	br := bufio.NewReaderSize(f, 64*1024)
	var (
		events         []StanceEvent
		validEnd       int64
		offset         int64
		lineNum        int
		needsTrunc     bool
		corruptMid     []corruptLineMeta
		pendingBadMeta *corruptLineMeta
	)
	for {
		lineStart := offset
		line, rerr := readRawLineBounded(br, maxEventLineBytes)
		lineLen := int64(len(line))
		if lineLen > 0 {
			lineNum++
		}
		hasNL := len(line) > 0 && line[len(line)-1] == '\n'
		trimmed := bytes.TrimSpace(line)

		if len(trimmed) == 0 {
			offset += lineLen
			if pendingBadMeta == nil && len(corruptMid) == 0 {
				if hasNL {
					validEnd = offset
				} else if lineLen > 0 {
					needsTrunc = true
				}
			}
		} else {
			if pendingBadMeta != nil {
				// A valid or subsequent non-empty line follows a bad line -> mid-file corruption.
				corruptMid = append(corruptMid, *pendingBadMeta)
				pendingBadMeta = nil
			}
			var ev StanceEvent
			if uerr := json.Unmarshal(trimmed, &ev); uerr != nil {
				offset += lineLen
				if errors.Is(rerr, io.EOF) {
					// Unparseable final line at EOF -> torn tail.
					needsTrunc = true
					break
				}
				meta := makeCorruptLineMeta(path, lineNum, lineStart, trimmed, "json_unmarshal_error")
				pendingBadMeta = &meta
			} else if !hasNL && errors.Is(rerr, io.EOF) {
				// Complete-looking JSON without trailing newline at EOF -> incomplete append.
				offset += lineLen
				needsTrunc = true
				break
			} else {
				events = append(events, ev)
				offset += lineLen
				if len(corruptMid) == 0 {
					validEnd = offset
				}
			}
		}

		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			_ = f.Close()
			return nil, false, rerr
		}
	}
	if cerr := f.Close(); cerr != nil {
		return nil, false, cerr
	}
	if pendingBadMeta != nil {
		// Unparseable line was indeed the last non-empty line before EOF -> torn tail.
		needsTrunc = true
	}

	if len(corruptMid) > 0 {
		if !repair {
			return events, true, nil
		}
		subDir := filepath.Dir(path)
		if qerr := writeQuarantineMeta(subDir, corruptMid); qerr != nil {
			return nil, false, fmt.Errorf("stancev2 quarantine corrupt metadata: %w", qerr)
		}
		if werr := writeEventsJSONLAtomic(subDir, events); werr != nil {
			return nil, false, fmt.Errorf("stancev2 rewrite after quarantine: %w", werr)
		}
		return events, true, nil
	}

	if needsTrunc && repair {
		if err := os.Truncate(path, validEnd); err != nil {
			return nil, false, fmt.Errorf("stancev2 repair truncate %s: %w", EventsFile, err)
		}
		_ = os.Chmod(path, 0o600)
	}
	return events, needsTrunc, nil
}

func writeQuarantineMeta(subDir string, metas []corruptLineMeta) error {
	if len(metas) == 0 {
		return nil
	}
	var buf bytes.Buffer
	for _, m := range metas {
		b, err := json.Marshal(m)
		if err != nil {
			return err
		}
		buf.Write(b)
		buf.WriteByte('\n')
	}
	name := fmt.Sprintf("events.corrupt-%d.jsonl", time.Now().UTC().UnixNano())
	return writeBytesAtomic(subDir, name, buf.Bytes())
}

// isMetadataOnlyQuarantineFile verifies that every non-empty line in a quarantine
// file conforms strictly to corruptLineMeta (no raw text or source refs).
func isMetadataOnlyQuarantineFile(path string) bool {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	allowedKeys := map[string]bool{
		"recorded_at": true,
		"source_file": true,
		"line_number": true,
		"byte_offset": true,
		"byte_length": true,
		"sha256":      true,
		"reason":      true,
	}
	for _, line := range bytes.Split(raw, []byte{'\n'}) {
		t := bytes.TrimSpace(line)
		if len(t) == 0 {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal(t, &obj); err != nil || len(obj) == 0 {
			return false
		}
		for k := range obj {
			if !allowedKeys[k] {
				return false
			}
		}
		sha, ok := obj["sha256"].(string)
		if !ok || len(sha) != 64 {
			return false
		}
	}
	return true
}

func listLegacyRawQuarantineFiles(dataDir string) []string {
	sub := StoreDir(dataDir)
	matches, err := filepath.Glob(filepath.Join(sub, "events.corrupt-*.jsonl"))
	if err != nil || len(matches) == 0 {
		return nil
	}
	var legacy []string
	for _, fp := range matches {
		if !isMetadataOnlyQuarantineFile(fp) {
			legacy = append(legacy, fp)
		}
	}
	return legacy
}

func scrubLegacyRawQuarantineFilesLocked(dataDir string) error {
	legacy := listLegacyRawQuarantineFiles(dataDir)
	for _, fp := range legacy {
		raw, err := os.ReadFile(fp)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return err
		}
		var metas []corruptLineMeta
		var off int64
		lineNum := 0
		for _, line := range bytes.Split(raw, []byte{'\n'}) {
			lineNum++
			t := bytes.TrimSpace(line)
			if len(t) > 0 {
				metas = append(metas, makeCorruptLineMeta(fp, lineNum, off, t, "legacy_quarantine_scrubbed"))
			}
			off += int64(len(line)) + 1
		}
		if len(metas) == 0 {
			_ = os.Remove(fp)
			continue
		}
		var buf bytes.Buffer
		for _, m := range metas {
			b, merr := json.Marshal(m)
			if merr != nil {
				return merr
			}
			buf.Write(b)
			buf.WriteByte('\n')
		}
		if err := writeBytesAtomic(filepath.Dir(fp), filepath.Base(fp), buf.Bytes()); err != nil {
			return err
		}
	}
	return nil
}

// ensureActiveEventsTailCleanLocked checks in O(1) whether active events.jsonl
// ends cleanly with a newline. If a partial/torn tail exists, repairs it before
// appending or rotating so new events never concatenate onto a torn JSON line.
func ensureActiveEventsTailCleanLocked(path string) (bool, error) {
	fi, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) || (err == nil && fi.Size() == 0) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	var last [1]byte
	_, rerr := f.ReadAt(last[:], fi.Size()-1)
	_ = f.Close()
	if rerr != nil || last[0] != '\n' {
		_, repaired, lerr := loadActiveEventsFile(path, true)
		return repaired, lerr
	}
	return false, nil
}

// peekActiveEventsTailSeq reads the last valid Seq from the tail of active
// events.jsonl in O(1) (scanning at most 64 KiB from EOF) so incremental commits
// can detect and reconcile any crash window between events append and positions.json.
func peekActiveEventsTailSeq(path string) (uint64, bool, error) {
	fi, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) || (err == nil && fi.Size() == 0) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	const tailWindow int64 = 64 * 1024
	start := fi.Size() - tailWindow
	if start < 0 {
		start = 0
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, false, err
	}
	buf := make([]byte, fi.Size()-start)
	_, rerr := f.ReadAt(buf, start)
	_ = f.Close()
	if rerr != nil && !errors.Is(rerr, io.EOF) {
		return 0, false, rerr
	}
	lines := bytes.Split(buf, []byte{'\n'})
	for i := len(lines) - 1; i >= 0; i-- {
		t := bytes.TrimSpace(lines[i])
		if len(t) == 0 {
			continue
		}
		if start > 0 && i == 0 {
			// Single trailing line exceeded tailWindow; signal caller to scan full active file.
			return 0, true, nil
		}
		var hdr struct {
			Seq uint64 `json:"seq"`
		}
		if err := json.Unmarshal(t, &hdr); err != nil {
			// Trailing line is corrupt; signal caller to run active-file repair+reconcile.
			return 0, true, nil
		}
		return hdr.Seq, false, nil
	}
	return 0, false, nil
}

func readRawLineBounded(br *bufio.Reader, maxBytes int) ([]byte, error) {
	var out []byte
	for {
		frag, err := br.ReadSlice('\n')
		out = append(out, frag...)
		if len(out) > maxBytes && errors.Is(err, bufio.ErrBufferFull) {
			return out, fmt.Errorf("stancev2 jsonl line exceeds %d bytes", maxBytes)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return out, err
	}
}

func listArchiveFiles(dataDir string) ([]string, error) {
	archDir := ArchivePath(dataDir)
	entries, err := os.ReadDir(archDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var files []string
	for _, de := range entries {
		if !de.IsDir() && strings.HasPrefix(de.Name(), "events-") && strings.HasSuffix(de.Name(), ".jsonl.gz") {
			files = append(files, filepath.Join(archDir, de.Name()))
		}
	}
	sort.Strings(files)
	return files, nil
}

func loadArchiveEvents(dataDir string) ([]StanceEvent, error) {
	files, err := listArchiveFiles(dataDir)
	if err != nil {
		return nil, err
	}
	var out []StanceEvent
	for _, fp := range files {
		evs, _, rerr := readGzipEventsFile(fp)
		if rerr != nil {
			return nil, rerr
		}
		out = append(out, evs...)
	}
	return out, nil
}

// readGzipEventsFile decodes one gzip archive file, skipping corrupt lines and
// recording their count instead of failing hard so ForgetSources and bootstrap
// recovery remain resilient to single-line corruption.
func readGzipEventsFile(path string) ([]StanceEvent, int, error) {
	var out []StanceEvent
	skipped, err := streamGzipEvents(path, func(ev StanceEvent) {
		out = append(out, ev)
	})
	return out, skipped, err
}

// buildSeenIndexesFromSnapshot constructs strictly bounded O(1) dedup maps from
// the sliding windows persisted in positions.json (never scanning all positions
// or decompressing archives).
func buildSeenIndexesFromSnapshot(snap *PositionsSnapshot) (seenID, seenIdem map[string]bool) {
	seenID = make(map[string]bool, len(snap.RecentEventIDs))
	seenIdem = make(map[string]bool, len(snap.RecentIdempotency))
	for _, id := range snap.RecentEventIDs {
		if id != "" {
			seenID[id] = true
		}
	}
	for _, k := range snap.RecentIdempotency {
		if k != "" {
			seenIdem[k] = true
		}
	}
	return seenID, seenIdem
}

func appendBoundedWindow(slice []string, item string, limit int) []string {
	if item == "" {
		return slice
	}
	slice = append(slice, item)
	if limit > 0 && len(slice) > limit {
		slice = slice[len(slice)-limit:]
	}
	return slice
}

// reconcileActiveEventsGapLocked checks active events.jsonl for any torn tail
// or events with Seq > snap.LastSeq (caused by a prior crash or write failure
// between events.jsonl fsync and positions.json rename) and folds the missing
// tail events into snap before assigning new Seq numbers.
func reconcileActiveEventsGapLocked(dataDir string, snap *PositionsSnapshot, asOf time.Time) (bool, error) {
	path := EventsPath(dataDir)
	repaired, err := ensureActiveEventsTailCleanLocked(path)
	if err != nil {
		return false, err
	}
	tailSeq, needsFullActiveScan, err := peekActiveEventsTailSeq(path)
	if err != nil {
		return false, err
	}
	if !repaired && !needsFullActiveScan && tailSeq <= snap.LastSeq {
		return false, nil
	}

	activeEvents, _, err := loadActiveEventsFile(path, true)
	if err != nil {
		return false, err
	}
	seenID, seenIdem := buildSeenIndexesFromSnapshot(snap)
	var gap []StanceEvent
	maxSeq := snap.LastSeq
	for _, ev := range activeEvents {
		if ev.Seq <= snap.LastSeq {
			continue
		}
		if ev.EventID == "" {
			ev.EventID = DeterministicEventID(ev)
		}
		if seenID[ev.EventID] || (ev.IdempotencyKey != "" && seenIdem[ev.IdempotencyKey]) {
			if ev.Seq > maxSeq {
				maxSeq = ev.Seq
			}
			continue
		}
		seenID[ev.EventID] = true
		if ev.IdempotencyKey != "" {
			seenIdem[ev.IdempotencyKey] = true
		}
		if ev.Seq > maxSeq {
			maxSeq = ev.Seq
		}
		gap = append(gap, ev)
	}
	if len(gap) == 0 && maxSeq <= snap.LastSeq {
		return false, nil
	}
	if len(gap) > 0 {
		FoldEventsIncremental(snap.Positions, gap, asOf)
		for _, ev := range gap {
			snap.RecentEventIDs = appendBoundedWindow(snap.RecentEventIDs, ev.EventID, DefaultMaxRecentSeenIDs)
			if ev.IdempotencyKey != "" {
				snap.RecentIdempotency = appendBoundedWindow(snap.RecentIdempotency, ev.IdempotencyKey, DefaultMaxRecentSeenIDs)
			}
		}
	}
	snap.LastSeq = maxSeq
	snap.UpdatedAt = asOf.Format(time.RFC3339)
	snap.Summary = SummarizePositions(snap.Positions)
	return true, nil
}

// AppendAndFoldIncrementalLocked performs an O(len(incoming)) append and
// incremental fold under stance-v2.lock without ever re-reading full history or
// decompressing archive/*.jsonl.gz.
//
// Crash-safety invariants:
//   - Completes any pending forget operations recorded in positions.json first.
//   - Ensures active events.jsonl has a clean trailing newline before appending
//     and reconciles any Seq gap (events appended before a prior positions.json
//     write failure) into snap.
//   - Rolls back partial writes via f.Truncate(origSize)+f.Sync() on Write/Sync error.
//   - Advances ActiveMonth only when cross-month rotation succeeds.
func AppendAndFoldIncrementalLocked(
	ctx context.Context,
	dataDir string,
	incoming []StanceEvent,
	asOf time.Time,
) ([]StanceEvent, *PositionsSnapshot, FoldStats, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, nil, FoldStats{}, ctx.Err()
	}
	sub := StoreDir(dataDir)
	if sub == "" {
		return nil, nil, FoldStats{}, errors.New("stancev2 data dir is empty")
	}
	if err := os.MkdirAll(sub, 0o700); err != nil {
		return nil, nil, FoldStats{}, err
	}
	cleanupOrphanTmpFilesLocked(dataDir)

	if err := drainPendingForgetsLocked(dataDir); err != nil {
		return nil, nil, FoldStats{}, err
	}

	now := asOf.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}

	snap, snapExists, err := loadPositionsWithExistence(dataDir)
	if err != nil {
		return nil, nil, FoldStats{}, err
	}

	// Bootstrap positions.json once if missing while active or archived events exist on disk.
	if !snapExists {
		_, activeErr := os.Stat(EventsPath(dataDir))
		archFiles, _ := listArchiveFiles(dataDir)
		if activeErr == nil || len(archFiles) > 0 {
			bootSnap, _, berr := FoldAndSavePositionsLocked(dataDir, now)
			if berr != nil {
				return nil, nil, FoldStats{}, berr
			}
			snap = bootSnap
			snapExists = true
		}
	}

	// Reconcile any torn tail or crash-window events (Seq > snap.LastSeq) before assigning new Seq.
	reconciled, rerr := reconcileActiveEventsGapLocked(dataDir, snap, now)
	if rerr != nil {
		return nil, nil, FoldStats{}, rerr
	}

	// Cross-month rotation check before appending new month's events.
	// If reconciliation folded gap events from active events.jsonl, durably
	// commit the reconciled positions.json FIRST so a subsequent rotation +
	// positions write failure can never seal unreconciled events inside an archive.
	// Never advance ActiveMonth when rotation fails so the next commit retries.
	curMonth := now.Format("2006-01")
	effectiveMonth := curMonth
	if snap.ActiveMonth != "" && snap.ActiveMonth != curMonth {
		if reconciled {
			if werr := writeJSONAtomic(sub, PositionsFile, snap); werr != nil {
				return nil, snap, FoldStats{}, werr
			}
			reconciled = false
		}
		if rotErr := rotateActiveEventsLocked(dataDir, snap.ActiveMonth, now); rotErr != nil {
			effectiveMonth = snap.ActiveMonth
		}
	}

	seenID, seenIdem := buildSeenIndexesFromSnapshot(snap)
	maxSeq := snap.LastSeq

	inBatchPromoted := make(map[string]string)
	var toAppend []StanceEvent
	for _, raw := range incoming {
		ev := raw.Clone()
		if ev.EventID == "" {
			ev.EventID = DeterministicEventID(ev)
		}
		if seenID[ev.EventID] {
			continue
		}
		if ev.IdempotencyKey != "" && seenIdem[ev.IdempotencyKey] {
			continue
		}
		maxSeq++
		ev.Seq = maxSeq
		if mergeTargetID, expID, createdHeldID := resolvePromotedMergeTargetForCommit(ev, snap.Positions, inBatchPromoted); mergeTargetID != "" {
			ev.PromotedMergeTargetID = mergeTargetID
		} else if expID != "" && createdHeldID != "" {
			inBatchPromoted[expID] = createdHeldID
		}
		seenID[ev.EventID] = true
		if ev.IdempotencyKey != "" {
			seenIdem[ev.IdempotencyKey] = true
		}
		toAppend = append(toAppend, ev)
	}
	if len(toAppend) == 0 {
		if reconciled {
			snap.ActiveMonth = effectiveMonth
			if werr := writeJSONAtomic(sub, PositionsFile, snap); werr != nil {
				return nil, snap, FoldStats{}, werr
			}
		}
		return nil, snap, FoldStats{}, nil
	}

	if ctx != nil && ctx.Err() != nil {
		return nil, snap, FoldStats{}, ctx.Err()
	}

	// Append only the new events (single O_APPEND write + fsync) with rollback on short write/sync error.
	path := EventsPath(dataDir)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, snap, FoldStats{}, fmt.Errorf("open %s: %w", EventsFile, err)
	}
	fi, serr := f.Stat()
	if serr != nil {
		_ = f.Close()
		return nil, snap, FoldStats{}, fmt.Errorf("stat %s: %w", EventsFile, serr)
	}
	origSize := fi.Size()

	var buf bytes.Buffer
	for _, ev := range toAppend {
		b, merr := json.Marshal(ev)
		if merr != nil {
			_ = f.Close()
			return nil, snap, FoldStats{}, fmt.Errorf("marshal stancev2 event: %w", merr)
		}
		buf.Write(b)
		buf.WriteByte('\n')
	}
	rollbackAppend := func() {
		_ = f.Truncate(origSize)
		_ = f.Sync()
		_ = f.Close()
	}
	if n, werr := f.Write(buf.Bytes()); werr != nil || n != buf.Len() {
		rollbackAppend()
		if werr == nil {
			werr = io.ErrShortWrite
		}
		return nil, snap, FoldStats{}, fmt.Errorf("append %s: %w", EventsFile, werr)
	}
	if err := f.Sync(); err != nil {
		rollbackAppend()
		return nil, snap, FoldStats{}, fmt.Errorf("sync %s: %w", EventsFile, err)
	}
	if err := f.Close(); err != nil {
		return nil, snap, FoldStats{}, err
	}

	// Incrementally fold ONLY the newly appended events onto the in-memory snapshot.
	stats := FoldEventsIncremental(snap.Positions, toAppend, now)
	snap.LastSeq = maxSeq
	snap.UpdatedAt = now.Format(time.RFC3339)
	snap.ActiveMonth = effectiveMonth
	for _, ev := range toAppend {
		snap.RecentEventIDs = appendBoundedWindow(snap.RecentEventIDs, ev.EventID, DefaultMaxRecentSeenIDs)
		if ev.IdempotencyKey != "" {
			snap.RecentIdempotency = appendBoundedWindow(snap.RecentIdempotency, ev.IdempotencyKey, DefaultMaxRecentSeenIDs)
		}
	}
	snap.Summary = SummarizePositions(snap.Positions)
	if err := writeJSONAtomic(sub, PositionsFile, snap); err != nil {
		return toAppend, snap, stats, err
	}

	// Size-based streaming gzip rotation after durable positions commit.
	_ = maybeRotateEventsBySizeLocked(dataDir, now)
	return toAppend, snap, stats, nil
}

func maybeRotateEventsBySizeLocked(dataDir string, now time.Time) error {
	path := EventsPath(dataDir)
	fi, err := os.Stat(path)
	if err != nil || fi.Size() < maxEventsFileBytes {
		return nil
	}
	return rotateActiveEventsLocked(dataDir, now.UTC().Format("2006-01"), now)
}

func rotateActiveEventsLocked(dataDir, monthLabel string, now time.Time) error {
	path := EventsPath(dataDir)
	fi, err := os.Stat(path)
	if err != nil || fi.Size() == 0 {
		return nil
	}
	// Repair any torn tail or mid-file corruption BEFORE compressing so a bad
	// line is never sealed inside an immutable archive file.
	if _, _, rerr := loadActiveEventsFile(path, true); rerr != nil {
		return rerr
	}
	fi, err = os.Stat(path)
	if err != nil || fi.Size() == 0 {
		return nil
	}
	archDir := ArchivePath(dataDir)
	if err := os.MkdirAll(archDir, 0o700); err != nil {
		return err
	}
	if strings.TrimSpace(monthLabel) == "" {
		monthLabel = now.UTC().Format("2006-01")
	}
	target := filepath.Join(archDir, fmt.Sprintf("events-%s-%d.jsonl.gz", monthLabel, now.UTC().UnixNano()))

	src, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()

	tmp, err := os.CreateTemp(archDir, ".events-arch-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpPath) }
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	gz := gzip.NewWriter(tmp)
	if _, err := io.Copy(gz, src); err != nil {
		_ = gz.Close()
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := gz.Close(); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpPath, target); err != nil {
		cleanup()
		return err
	}
	syncDir(archDir)
	if err := os.Truncate(path, 0); err != nil {
		return err
	}
	syncDir(StoreDir(dataDir))
	return nil
}

// FoldAndSavePositionsLocked deterministically folds all events into positions.json
// and writes the snapshot atomically (0600). Used on startup repair, ForgetSources,
// or explicit full rebuilds (NOT on every unit commit). Caller must hold stance-v2.lock.
func FoldAndSavePositionsLocked(dataDir string, asOf time.Time) (*PositionsSnapshot, FoldStats, error) {
	if err := drainPendingForgetsLocked(dataDir); err != nil {
		return nil, FoldStats{}, err
	}
	events, _, err := LoadEventsAndRepair(dataDir)
	if err != nil {
		return nil, FoldStats{}, err
	}
	return foldSliceAndSavePositionsLocked(dataDir, events, asOf)
}

func foldSliceAndSavePositionsLocked(dataDir string, events []StanceEvent, asOf time.Time) (*PositionsSnapshot, FoldStats, error) {
	var lastSeq uint64
	recentIDs := make([]string, 0, min(len(events), DefaultMaxRecentSeenIDs))
	recentIdem := make([]string, 0, min(len(events), DefaultMaxRecentSeenIDs))
	for _, ev := range events {
		if ev.Seq > lastSeq {
			lastSeq = ev.Seq
		}
		recentIDs = appendBoundedWindow(recentIDs, ev.EventID, DefaultMaxRecentSeenIDs)
		if ev.IdempotencyKey != "" {
			recentIdem = appendBoundedWindow(recentIdem, ev.IdempotencyKey, DefaultMaxRecentSeenIDs)
		}
	}
	positions, stats := FoldEvents(events, asOf)
	now := asOf.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	snap := &PositionsSnapshot{
		Version:           StateVersion,
		UpdatedAt:         now.Format(time.RFC3339),
		LastSeq:           lastSeq,
		ActiveMonth:       now.Format("2006-01"),
		RecentEventIDs:    recentIDs,
		RecentIdempotency: recentIdem,
		Positions:         positions,
		Summary:           SummarizePositions(positions),
	}
	if err := writeJSONAtomic(StoreDir(dataDir), PositionsFile, snap); err != nil {
		return nil, stats, err
	}
	return snap, stats, nil
}

// LoadPositions reads positions.json read-only without acquiring the file lock.
func LoadPositions(dataDir string) (*PositionsSnapshot, error) {
	snap, _, err := loadPositionsWithExistence(dataDir)
	return snap, err
}

// LoadPositionsWithExistence reads positions.json read-only without acquiring
// the file lock and reports whether positions.json physically exists on disk.
func LoadPositionsWithExistence(dataDir string) (*PositionsSnapshot, bool, error) {
	return loadPositionsWithExistence(dataDir)
}

func loadPositionsWithExistence(dataDir string) (*PositionsSnapshot, bool, error) {
	empty := &PositionsSnapshot{
		Version:   StateVersion,
		Positions: make(map[string]*Position),
	}
	if strings.TrimSpace(dataDir) == "" {
		return empty, false, nil
	}
	raw, err := os.ReadFile(PositionsPath(dataDir))
	if errors.Is(err, os.ErrNotExist) {
		return empty, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var snap PositionsSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return nil, false, fmt.Errorf("decode %s: %w", PositionsFile, err)
	}
	if snap.Positions == nil {
		snap.Positions = make(map[string]*Position)
	}
	if snap.Version == 0 {
		snap.Version = StateVersion
	}
	return &snap, true, nil
}

// LoadProcessedRefs reads processed-refs.json read-only.
func LoadProcessedRefs(dataDir string) (*ProcessedRefsState, error) {
	empty := &ProcessedRefsState{
		Version: StateVersion,
		Refs:    make(map[string]string),
	}
	if strings.TrimSpace(dataDir) == "" {
		return empty, nil
	}
	raw, err := os.ReadFile(ProcessedRefsPath(dataDir))
	if errors.Is(err, os.ErrNotExist) {
		return empty, nil
	}
	if err != nil {
		return nil, err
	}
	var st ProcessedRefsState
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, fmt.Errorf("decode %s: %w", ProcessedRefsFile, err)
	}
	if st.Refs == nil {
		st.Refs = make(map[string]string)
	}
	if st.Version == 0 {
		st.Version = StateVersion
	}
	return &st, nil
}

// SaveProcessedRefsLocked atomically writes processed-refs.json (0600).
func SaveProcessedRefsLocked(dataDir string, st *ProcessedRefsState) error {
	if st == nil {
		st = &ProcessedRefsState{Version: StateVersion, Refs: make(map[string]string)}
	}
	if st.Version == 0 {
		st.Version = StateVersion
	}
	if st.Refs == nil {
		st.Refs = make(map[string]string)
	}
	if st.UpdatedAt == "" {
		st.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	return writeJSONAtomic(StoreDir(dataDir), ProcessedRefsFile, st)
}

// AppendDailyMetricLocked appends one content-free DailyMetric line
// to metrics-daily.jsonl (0600).
func AppendDailyMetricLocked(dataDir string, m DailyMetric) error {
	sub := StoreDir(dataDir)
	if sub == "" {
		return errors.New("stancev2 data dir is empty")
	}
	if err := os.MkdirAll(sub, 0o700); err != nil {
		return err
	}
	if m.RecordedAt == "" {
		m.RecordedAt = time.Now().UTC().Format(time.RFC3339)
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	f, err := os.OpenFile(MetricsDailyPath(dataDir), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func matchesPendingForget(ref string, pending []string) bool {
	if len(pending) == 0 || strings.TrimSpace(ref) == "" {
		return false
	}
	_, id, _ := strings.Cut(ref, "/")
	var refHash string
	for _, tok := range pending {
		if strings.HasPrefix(tok, "prefix:") {
			pfx := strings.TrimPrefix(tok, "prefix:")
			if pfx != "" && strings.HasPrefix(id, pfx) {
				return true
			}
		} else if strings.HasPrefix(tok, "refsha:") {
			if refHash == "" {
				refHash = sha256HexString(ref)
			}
			if refHash == strings.TrimPrefix(tok, "refsha:") {
				return true
			}
		}
	}
	return false
}

// drainPendingForgetsLocked finishes any interrupted ForgetSources pass recorded
// in positions.json PendingForgets BEFORE any subsequent commit or ForgetSources
// re-fold runs, preventing forgotten sources from resurrecting after a crash
// between positions.json write and event/archive rewrites.
func drainPendingForgetsLocked(dataDir string) error {
	snap, exists, err := loadPositionsWithExistence(dataDir)
	if err != nil || !exists || len(snap.PendingForgets) == 0 {
		return err
	}
	pending := slices.Clone(snap.PendingForgets)
	match := func(ref string) bool {
		return matchesPendingForget(ref, pending)
	}
	sub := StoreDir(dataDir)

	// 1. Rewrite any archive files containing pending forgotten refs or corrupt skipped lines.
	archFiles, err := listArchiveFiles(dataDir)
	if err != nil {
		return err
	}
	rewroteArch := false
	for _, fp := range archFiles {
		rem, skipped, serr := scanArchiveMatches(fp, match)
		if serr != nil {
			return serr
		}
		if rem > 0 || skipped > 0 {
			if err := rewriteGzipArchiveStreaming(fp, match); err != nil {
				return err
			}
			rewroteArch = true
		}
	}
	if rewroteArch {
		syncDir(ArchivePath(dataDir))
	}

	// 2. Rewrite active events.jsonl excluding pending forgotten refs.
	activeEvents, _, err := loadActiveEventsFile(EventsPath(dataDir), true)
	if err != nil {
		return err
	}
	var keptActive []StanceEvent
	activeChanged := false
	for _, ev := range activeEvents {
		if match(ev.Ref) {
			activeChanged = true
			continue
		}
		keptActive = append(keptActive, ev)
	}
	if activeChanged {
		if err := writeEventsJSONLAtomic(sub, keptActive); err != nil {
			return err
		}
	}

	// 3. Remove pending forgotten refs from processed-refs.json.
	proc, err := LoadProcessedRefs(dataDir)
	if err != nil {
		return err
	}
	procChanged := false
	for ref := range proc.Refs {
		if match(ref) {
			delete(proc.Refs, ref)
			procChanged = true
		}
	}
	if procChanged {
		proc.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		if err := SaveProcessedRefsLocked(dataDir, proc); err != nil {
			return err
		}
	}

	// 4. Scrub any legacy non-metadata quarantine files.
	if err := scrubLegacyRawQuarantineFilesLocked(dataDir); err != nil {
		return err
	}

	// 5. Clear PendingForgets now that all storage layers are clean.
	snap.PendingForgets = nil
	snap.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	return writeJSONAtomic(sub, PositionsFile, snap)
}

// ForgetSourcePrefixes removes all events, processed-ref fingerprints, and any
// residual position references whose ref ID starts with any prefix in prefixes
// (e.g. "<source>-") from <dataDir>/stance-shadow-v2/.
//
// Compared to ForgetSources, passing explicit prefixes allows PendingForgets to
// record source-prefix tokens durably in positions.json during the rewrite window
// so a mid-forget crash can never resurrect forgotten entries on a later Forget.
func ForgetSourcePrefixes(dataDir string, prefixes []string) (int, error) {
	var clean []string
	for _, p := range prefixes {
		p = strings.TrimSpace(p)
		if p != "" && !slices.Contains(clean, p) {
			clean = append(clean, p)
		}
	}
	if strings.TrimSpace(dataDir) == "" || len(clean) == 0 {
		return 0, nil
	}
	match := func(ref string) bool {
		_, id, _ := strings.Cut(ref, "/")
		for _, pfx := range clean {
			if strings.HasPrefix(id, pfx) {
				return true
			}
		}
		return false
	}
	return forgetSourcesEntry(dataDir, clean, match)
}

// ForgetSources removes all events, processed-ref fingerprints, and any residual
// position references matching match(ref) from <dataDir>/stance-shadow-v2/.
//
// Crash-safety, privacy & bounded-memory guarantees:
//   - Drains any incomplete PendingForgets from a prior crash before scanning.
//   - Scans positions.SourceRefs as well as events/processed-refs so crash-left
//     positions residues are self-healed even when events were already pruned.
//   - Zero-hit guarantee: when no directory exists or zero refs match across
//     events, archives, processed-refs, positions, and legacy quarantine files,
//     performs ZERO disk writes.
//   - Cleans up any stale orphan .*.tmp files under lock before writing and
//     ensures quarantine files store metadata/hashes only (never raw text or refs).
//   - Streams archive files one by one (never retaining multiple archives in RAM),
//     writing the clean positions.json FIRST with PendingForgets set, rewriting
//     affected archives/events/processed-refs, and then clearing PendingForgets.
func ForgetSources(dataDir string, match func(ref string) bool) (int, error) {
	if strings.TrimSpace(dataDir) == "" || match == nil {
		return 0, nil
	}
	return forgetSourcesEntry(dataDir, nil, match)
}

func forgetSourcesEntry(dataDir string, prefixes []string, match func(ref string) bool) (int, error) {
	sub := StoreDir(dataDir)
	if _, err := os.Stat(sub); errors.Is(err, os.ErrNotExist) {
		return 0, nil
	} else if err != nil {
		return 0, err
	}

	release, err := AcquireFileLock(dataDir)
	if err != nil {
		return 0, err
	}
	defer release()

	// 0. Finish any pending forget from an interrupted earlier run before full re-fold.
	if err := drainPendingForgetsLocked(dataDir); err != nil {
		return 0, err
	}

	matchedRefSet := make(map[string]struct{})
	recordMatchedRef := func(ref string) {
		if len(prefixes) == 0 && ref != "" {
			matchedRefSet[ref] = struct{}{}
		}
	}

	// 1. Inspect processed-refs.json (read-only).
	proc, err := LoadProcessedRefs(dataDir)
	if err != nil {
		return 0, err
	}
	var removedRefs []string
	for ref := range proc.Refs {
		if match(ref) {
			removedRefs = append(removedRefs, ref)
			recordMatchedRef(ref)
		}
	}

	// 2. Inspect existing positions.json for any crash-residual SourceRefs (read-only).
	existingPos, posExists, err := loadPositionsWithExistence(dataDir)
	if err != nil {
		return 0, err
	}
	posHits := 0
	if posExists {
		for _, p := range existingPos.Positions {
			if p == nil {
				continue
			}
			hitPos := false
			for _, ref := range p.SourceRefs {
				if match(ref) {
					hitPos = true
					recordMatchedRef(ref)
				}
			}
			if hitPos {
				posHits++
			}
		}
	}

	// 3. Inspect active events.jsonl (read-only first).
	activeEvents, _, err := loadActiveEventsFile(EventsPath(dataDir), false)
	if err != nil {
		return 0, err
	}
	removedActive := 0
	for _, ev := range activeEvents {
		if match(ev.Ref) {
			removedActive++
			recordMatchedRef(ev.Ref)
		}
	}

	// 4. Stream-scan archive files one by one to check hits or corrupt skipped lines
	//    without holding all archive contents in memory simultaneously.
	archFiles, err := listArchiveFiles(dataDir)
	if err != nil {
		return 0, err
	}
	var hitArchives []string
	removedArch := 0
	corruptArchSkipped := 0
	for _, fp := range archFiles {
		rem := 0
		skipped, serr := streamGzipEvents(fp, func(ev StanceEvent) {
			if match(ev.Ref) {
				rem++
				recordMatchedRef(ev.Ref)
			}
		})
		if serr != nil {
			return 0, serr
		}
		if rem > 0 || skipped > 0 {
			removedArch += rem
			corruptArchSkipped += skipped
			hitArchives = append(hitArchives, fp)
		}
	}

	// 4b. Check for any legacy non-metadata quarantine files needing scrubbing.
	legacyQuarantine := listLegacyRawQuarantineFiles(dataDir)

	totalRemoved := removedActive + removedArch + len(removedRefs)
	if totalRemoved == 0 && posHits == 0 && len(legacyQuarantine) == 0 && corruptArchSkipped == 0 {
		// Strictly zero disk writes on zero hits (preserves all file mtimes).
		return 0, nil
	}

	// Clean up any stale crash-orphan temp files before writing.
	cleanupOrphanTmpFilesLocked(dataDir)

	// Repair any mid-file corruption in active events.jsonl (metadata-only quarantine).
	if removedActive > 0 || posHits > 0 {
		activeEvents, _, err = loadActiveEventsFile(EventsPath(dataDir), true)
		if err != nil {
			return 0, err
		}
	}

	// Build privacy-safe PendingForgets tokens (source prefixes or SHA-256 ref hashes).
	var pendingTokens []string
	if len(prefixes) > 0 {
		pendingTokens = make([]string, 0, len(prefixes))
		for _, pfx := range prefixes {
			pendingTokens = append(pendingTokens, "prefix:"+pfx)
		}
	} else {
		for ref := range matchedRefSet {
			pendingTokens = append(pendingTokens, "refsha:"+sha256HexString(ref))
		}
	}
	sort.Strings(pendingTokens)

	// 5. Stream-fold surviving events across archives + active into a fresh
	//    PositionsSnapshot in memory, and write positions.json FIRST with
	//    PendingForgets set so even a crash before event/archive rewrites leaves
	//    zero forgotten propositions visible and auto-drains on the next lock.
	now := time.Now().UTC()
	positions := make(map[string]*Position)
	var lastSeq uint64
	recentIDs := make([]string, 0, DefaultMaxRecentSeenIDs)
	recentIdem := make([]string, 0, DefaultMaxRecentSeenIDs)
	seenFoldID := make(map[string]bool)
	seenFoldIdem := make(map[string]bool)

	feedEvent := func(ev StanceEvent) {
		if match(ev.Ref) {
			return
		}
		id := ev.EventID
		if id == "" {
			id = DeterministicEventID(ev)
			ev.EventID = id
		}
		if seenFoldID[id] {
			return
		}
		if ev.IdempotencyKey != "" && seenFoldIdem[ev.IdempotencyKey] {
			return
		}
		seenFoldID[id] = true
		if ev.IdempotencyKey != "" {
			seenFoldIdem[ev.IdempotencyKey] = true
		}
		if ev.Seq > lastSeq {
			lastSeq = ev.Seq
		}
		recentIDs = appendBoundedWindow(recentIDs, id, DefaultMaxRecentSeenIDs)
		if ev.IdempotencyKey != "" {
			recentIdem = appendBoundedWindow(recentIdem, ev.IdempotencyKey, DefaultMaxRecentSeenIDs)
		}
		FoldEventsIncremental(positions, []StanceEvent{ev}, time.Time{})
	}

	for _, fp := range archFiles {
		if _, err := streamGzipEvents(fp, feedEvent); err != nil {
			return 0, err
		}
	}
	var keptActive []StanceEvent
	for _, ev := range activeEvents {
		if match(ev.Ref) {
			continue
		}
		keptActive = append(keptActive, ev)
		feedEvent(ev)
	}
	var decayStats FoldStats
	applyDecayPass(positions, now, &decayStats)

	var newSnap *PositionsSnapshot
	if removedActive > 0 || removedArch > 0 || posHits > 0 {
		newSnap = &PositionsSnapshot{
			Version:           StateVersion,
			UpdatedAt:         now.Format(time.RFC3339),
			LastSeq:           lastSeq,
			ActiveMonth:       now.Format("2006-01"),
			RecentEventIDs:    recentIDs,
			RecentIdempotency: recentIdem,
			PendingForgets:    pendingTokens,
			Positions:         positions,
			Summary:           SummarizePositions(positions),
		}
		if err := writeJSONAtomic(sub, PositionsFile, newSnap); err != nil {
			return 0, err
		}
	}

	// 6. Stream-rewrite each affected archive file one at a time (bounded memory).
	for _, fp := range hitArchives {
		if err := rewriteGzipArchiveStreaming(fp, match); err != nil {
			return 0, err
		}
	}
	if len(hitArchives) > 0 {
		syncDir(ArchivePath(dataDir))
	}

	// 7. Atomically rewrite active events.jsonl when changed.
	if removedActive > 0 {
		if err := writeEventsJSONLAtomic(sub, keptActive); err != nil {
			return 0, err
		}
	}

	// 8. Atomically rewrite processed-refs.json when changed.
	if len(removedRefs) > 0 {
		for _, ref := range removedRefs {
			delete(proc.Refs, ref)
		}
		proc.UpdatedAt = now.Format(time.RFC3339)
		if err := SaveProcessedRefsLocked(dataDir, proc); err != nil {
			return 0, err
		}
	}

	// 9. Scrub any legacy raw quarantine files so no raw text/ref survives anywhere.
	if len(legacyQuarantine) > 0 {
		if err := scrubLegacyRawQuarantineFilesLocked(dataDir); err != nil {
			return 0, err
		}
	}

	// 10. Clear PendingForgets now that every storage layer has been purged cleanly.
	if newSnap != nil && len(newSnap.PendingForgets) > 0 {
		newSnap.PendingForgets = nil
		if err := writeJSONAtomic(sub, PositionsFile, newSnap); err != nil {
			return 0, err
		}
	}

	if totalRemoved == 0 && posHits > 0 {
		return posHits, nil
	}
	if totalRemoved == 0 && len(legacyQuarantine) > 0 {
		return len(legacyQuarantine), nil
	}
	if totalRemoved == 0 && corruptArchSkipped > 0 {
		return corruptArchSkipped, nil
	}
	return totalRemoved, nil
}

func scanArchiveMatches(path string, match func(ref string) bool) (matched int, skipped int, err error) {
	skipped, err = streamGzipEvents(path, func(ev StanceEvent) {
		if match(ev.Ref) {
			matched++
		}
	})
	return matched, skipped, err
}

// streamGzipEvents streams valid events from one gzip archive file, skipping
// corrupt JSON lines or truncated gzip tails instead of returning hard errors
// so ForgetSources and bootstrap recovery are never permanently blocked.
func streamGzipEvents(path string, fn func(StanceEvent)) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()

	gz, err := gzip.NewReader(f)
	if err != nil {
		// Unreadable gzip header/stream: skip archive content with skipped=1 instead of bricking Forget.
		return 1, nil
	}
	defer func() { _ = gz.Close() }()

	br := bufio.NewReaderSize(gz, 64*1024)
	skipped := 0
	for {
		line, rerr := readRawLineBounded(br, maxEventLineBytes)
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			var ev StanceEvent
			if uerr := json.Unmarshal(trimmed, &ev); uerr != nil {
				skipped++
			} else {
				fn(ev)
			}
		}
		if errors.Is(rerr, io.EOF) || errors.Is(rerr, io.ErrUnexpectedEOF) {
			if errors.Is(rerr, io.ErrUnexpectedEOF) {
				skipped++
			}
			break
		}
		if rerr != nil {
			// Skip unreadable corrupt gzip payload tail rather than hard-failing Forget.
			skipped++
			break
		}
	}
	return skipped, nil
}

// rewriteGzipArchiveStreaming filters one gzip archive file in streaming fashion
// (constant memory) and atomically replaces or removes it.
func rewriteGzipArchiveStreaming(target string, match func(ref string) bool) error {
	dir := filepath.Dir(target)
	tmp, err := os.CreateTemp(dir, ".events-arch-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpPath) }
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	gzOut := gzip.NewWriter(tmp)
	keptCount := 0
	var writeErr error
	_, streamErr := streamGzipEvents(target, func(ev StanceEvent) {
		if writeErr != nil || match(ev.Ref) {
			return
		}
		b, merr := json.Marshal(ev)
		if merr != nil {
			writeErr = merr
			return
		}
		if _, werr := gzOut.Write(append(b, '\n')); werr != nil {
			writeErr = werr
			return
		}
		keptCount++
	})
	if streamErr != nil || writeErr != nil {
		_ = gzOut.Close()
		_ = tmp.Close()
		cleanup()
		if streamErr != nil {
			return streamErr
		}
		return writeErr
	}
	if err := gzOut.Close(); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if keptCount == 0 {
		cleanup()
		if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := os.Rename(tmpPath, target); err != nil {
		cleanup()
		return err
	}
	return nil
}

func writeEventsJSONLAtomic(subDir string, events []StanceEvent) error {
	var buf bytes.Buffer
	for _, ev := range events {
		b, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		buf.Write(b)
		buf.WriteByte('\n')
	}
	return writeBytesAtomic(subDir, EventsFile, buf.Bytes())
}

func writeJSONAtomic(subDir, filename string, v any) error {
	payload, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal %s: %w", filename, err)
	}
	payload = append(payload, '\n')
	return writeBytesAtomic(subDir, filename, payload)
}

func writeBytesAtomic(subDir, filename string, payload []byte) error {
	if strings.TrimSpace(subDir) == "" {
		return errors.New("stancev2 store dir is empty")
	}
	if err := os.MkdirAll(subDir, 0o700); err != nil {
		return fmt.Errorf("mkdir %s: %w", subDir, err)
	}
	tmp, err := os.CreateTemp(subDir, "."+filename+"-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp for %s: %w", filename, err)
	}
	tmpPath := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpPath) }
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("chmod temp for %s: %w", filename, err)
	}
	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("write temp for %s: %w", filename, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("sync temp for %s: %w", filename, err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("close temp for %s: %w", filename, err)
	}
	target := filepath.Join(subDir, filename)
	if err := os.Rename(tmpPath, target); err != nil {
		cleanup()
		return fmt.Errorf("rename temp to %s: %w", filename, err)
	}
	syncDir(subDir)
	return nil
}

func syncDir(dir string) {
	if df, err := os.Open(dir); err == nil {
		_ = df.Sync()
		_ = df.Close()
	}
}

// RunOptions controls incremental shadow batch execution.
type RunOptions struct {
	Day             string
	Mode            string
	SkipProcessed   bool
	DryRun          bool
	MaxUnits        int
	WallClockBudget time.Duration
	PrivateKeywords []string
	Gate            *history.ModelGate
	MemoryGuard     *history.MemoryGuard
	YieldFunc       func() bool
	Now             func() time.Time
	Logf            func(format string, args ...any)
}

// BatchReport summarizes one ApplyUnitsUnlocked invocation.
type BatchReport struct {
	UnitsScanned             int
	UnitsAttempted           int
	UnitsSkippedMeta         int
	UnitsSkippedProcessed    int
	UnitsYieldedRSS          int
	Yielded                  bool
	YieldReason              string
	ExchangeEvents           int
	ShortRebuttalAccepted    int
	DualTrackOtherBlocked    int
	AIRuleBlocked            int
	PrivacyBlocked           int
	GateRejected             int
	LinkerTotal              int
	LinkerUnlinked           int
	LinkerContested          int
	LinkerExplicitSupersede  int
	SilentSupersedeBlocked   int
	ExploringPromotedBlocked int
	PeakVmRSSMiB             int64
	ModelCallsByID           map[string]int
	ForbiddenGPTBlocked      int
	InTokens                 int
	OutTokens                int
	Errors                   int
	StateDirty               bool
}

// ApplyUnitsUnlocked streams units sequentially OUTSIDE the file lock during
// model calls, committing each finished unit incrementally under stance-v2.lock
// in O(unit) time without re-reading historical archives. If ctx cancels mid-unit
// (including mid-linking), the entire in-flight unit is dropped cleanly without
// partial writes or duplicate records on rerun.
func ApplyUnitsUnlocked(
	ctx context.Context,
	dataDir string,
	m model.Model,
	rt *model.Route,
	units []Unit,
	opts RunOptions,
) (BatchReport, error) {
	var rep BatchReport
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	start := nowFn()

	if rt == nil {
		rep.ForbiddenGPTBlocked++
		return rep, stance.ErrNoAllowedModel
	}
	cleanRoute, err := stance.SanitizeNoGPTRoute(rt)
	if err != nil {
		rep.ForbiddenGPTBlocked++
		return rep, err
	}

	maxUnits := opts.MaxUnits
	if maxUnits <= 0 {
		maxUnits = DefaultDailyMaxUnits
	}
	ranked := RankAndQuotaUnits(units, maxUnits)
	if len(ranked) == 0 {
		return rep, nil
	}

	wallBudget := opts.WallClockBudget
	if wallBudget < 0 {
		wallBudget = 0
	}

	procState, err := LoadProcessedRefs(dataDir)
	if err != nil {
		return rep, err
	}
	posSnap, err := LoadPositions(dataDir)
	if err != nil {
		return rep, err
	}
	currentPositions := make(map[string]*Position, len(posSnap.Positions))
	for id, p := range posSnap.Positions {
		if p != nil {
			currentPositions[id] = p.Clone()
		}
	}

	recordModelCall := func(modelID string) {
		id := strings.TrimSpace(modelID)
		if id == "" {
			return
		}
		if rep.ModelCallsByID == nil {
			rep.ModelCallsByID = make(map[string]int)
		}
		rep.ModelCallsByID[id]++
	}

	var batchErr error
	for _, u := range ranked {
		if ctx.Err() != nil {
			rep.Yielded = true
			rep.YieldReason = "context_canceled"
			batchErr = ctx.Err()
			break
		}
		if wallBudget > 0 && nowFn().Sub(start) >= wallBudget {
			rep.Yielded = true
			rep.YieldReason = "wall_clock_budget"
			break
		}
		if opts.YieldFunc != nil && opts.YieldFunc() {
			rep.Yielded = true
			rep.YieldReason = "yield_signal"
			break
		}
		if opts.MemoryGuard != nil {
			shouldYield, miB := opts.MemoryGuard.ShouldYield()
			if miB > rep.PeakVmRSSMiB {
				rep.PeakVmRSSMiB = miB
			}
			if shouldYield {
				rep.Yielded = true
				rep.YieldReason = fmt.Sprintf("memory_pressure:%dMiB>%dMiB", miB, opts.MemoryGuard.Threshold())
				rep.UnitsYieldedRSS++
				break
			}
		}
		if maxUnits > 0 && rep.UnitsAttempted >= maxUnits {
			rep.Yielded = true
			rep.YieldReason = fmt.Sprintf("unit_cap:%d", maxUnits)
			break
		}

		rep.UnitsScanned++
		if u.IsMetadataOnly() {
			rep.UnitsSkippedMeta++
			continue
		}
		fp := Fingerprint(u)
		if opts.SkipProcessed && u.Ref != "" && procState.Refs[u.Ref] == fp {
			rep.UnitsSkippedProcessed++
			continue
		}

		var releaseGate func()
		if opts.Gate != nil {
			rel, gerr := opts.Gate.Acquire(ctx)
			if gerr != nil {
				rep.Yielded = true
				rep.YieldReason = "context_canceled"
				batchErr = gerr
				break
			}
			releaseGate = rel
		}

		rep.UnitsAttempted++
		xres, xerr := ExtractUnit(ctx, m, cleanRoute, u, opts.PrivateKeywords...)
		if releaseGate != nil {
			releaseGate()
		}
		if xerr != nil {
			rep.Errors++
			if errors.Is(xerr, stance.ErrNoAllowedModel) {
				rep.ForbiddenGPTBlocked++
			}
			if opts.Logf != nil {
				opts.Logf("enkeep-memory: stancev2 extract ref=%s failed: %v", u.Ref, xerr)
			}
			if errors.Is(xerr, model.ErrUnavailable) || errors.Is(xerr, stance.ErrNoAllowedModel) || ctx.Err() != nil {
				batchErr = xerr
				break
			}
			continue
		}

		recordModelCall(xres.Model)
		rep.InTokens += xres.InTokens
		rep.OutTokens += xres.OutTokens
		if xres.SkippedMetadataOnly {
			rep.UnitsSkippedMeta++
			continue
		}
		rep.ShortRebuttalAccepted += xres.ShortRebuttalAccepted
		rep.DualTrackOtherBlocked += xres.DualTrackOtherBlocked
		rep.AIRuleBlocked += xres.AIRuleBlocked
		rep.PrivacyBlocked += xres.PrivacyBlocked
		rep.GateRejected += len(xres.Rejected)

		// Decoupled linking for each extracted event (outside file lock).
		// Atomicity: if ctx cancels mid-linking, discard the whole in-flight unit
		// so partial events are never persisted without processed-refs.
		linkedEvents := make([]StanceEvent, 0, len(xres.Events))
		unitCanceled := false
		for _, ev := range xres.Events {
			if ctx.Err() != nil {
				unitCanceled = true
				batchErr = ctx.Err()
				break
			}
			var linkGateRel func()
			needModel := len(SelectLinkCandidates(ev, currentPositions, defaultLinkerCandidates)) > 0 &&
				strings.TrimSpace(ev.ExplicitTargetID) == ""
			if needModel && opts.Gate != nil {
				rel, gerr := opts.Gate.Acquire(ctx)
				if gerr != nil {
					unitCanceled = true
					batchErr = gerr
					break
				}
				linkGateRel = rel
			}
			lres, lerr := LinkEvent(ctx, m, cleanRoute, ev, currentPositions)
			if linkGateRel != nil {
				linkGateRel()
			}
			if ctx.Err() != nil {
				unitCanceled = true
				batchErr = ctx.Err()
				break
			}
			if lerr != nil {
				rep.Errors++
				if errors.Is(lerr, stance.ErrNoAllowedModel) {
					rep.ForbiddenGPTBlocked++
				}
				if opts.Logf != nil {
					opts.Logf("enkeep-memory: stancev2 link ref=%s failed: %v", u.Ref, lerr)
				}
				ev.LinkerRelation = RelUnlinked
				rep.LinkerTotal++
				rep.LinkerUnlinked++
				linkedEvents = append(linkedEvents, ev)
				continue
			}
			if lres.ModelCalled {
				recordModelCall(lres.Model)
				rep.InTokens += lres.InTokens
				rep.OutTokens += lres.OutTokens
			}
			ev.LinkerRelation = lres.Decision.Relation
			ev.LinkedPositionID = lres.Decision.TargetPositionID
			rep.LinkerTotal++
			switch lres.Decision.Relation {
			case RelUnlinked:
				rep.LinkerUnlinked++
			case RelContested:
				rep.LinkerContested++
			case RelExplicitSupersede:
				rep.LinkerExplicitSupersede++
			}
			if lres.SilentSupersedeBlocked {
				rep.SilentSupersedeBlocked++
			}
			if lres.ExploringPromotedBlocked {
				rep.ExploringPromotedBlocked++
			}
			// Defense in depth: re-check privacy before adding to commit batch.
			if EventMatchesPrivacyKeywords(ev, opts.PrivateKeywords) {
				rep.PrivacyBlocked++
				rep.GateRejected++
				continue
			}
			linkedEvents = append(linkedEvents, ev)
		}

		if unitCanceled || ctx.Err() != nil {
			rep.Yielded = true
			rep.YieldReason = "context_canceled"
			if batchErr == nil {
				batchErr = ctx.Err()
			}
			break
		}

		rep.ExchangeEvents += len(linkedEvents)

		// Assign deterministic per-unit/per-slot IdempotencyKeys so reruns after
		// any crash window deduplicate reliably even if model phrasing varies.
		for idx := range linkedEvents {
			if strings.TrimSpace(linkedEvents[idx].IdempotencyKey) == "" {
				linkedEvents[idx].IdempotencyKey = deterministicIdempotencyKey(u.Ref, fp, idx)
			}
		}

		if opts.DryRun || strings.TrimSpace(dataDir) == "" {
			if u.Ref != "" {
				procState.Refs[u.Ref] = fp
			}
			continue
		}

		// Commit this unit incrementally under a brief lock (O(1) w.r.t. archive history).
		releaseLock, lerr := AcquireFileLock(dataDir)
		if lerr != nil {
			batchErr = lerr
			break
		}
		var commitErr error
		if ctx.Err() != nil {
			commitErr = ctx.Err()
		}
		commitNow := nowFn().UTC()
		if commitErr == nil && len(linkedEvents) > 0 {
			_, snap, _, aerr := AppendAndFoldIncrementalLocked(ctx, dataDir, linkedEvents, commitNow)
			if aerr != nil {
				commitErr = aerr
			} else if snap != nil {
				// Reuse the freshly committed snapshot map directly (read-only during
				// subsequent Linker calls) without O(N) per-unit deep copying.
				currentPositions = snap.Positions
				if snap.ActiveMonth != "" && snap.ActiveMonth != commitNow.Format("2006-01") {
					rep.Errors++
				}
				rep.StateDirty = true
			}
		}
		// Once events are durably committed (commitErr == nil), ALWAYS record
		// processed-refs regardless of late ctx cancellation so the unit is not
		// re-extracted on the next pass.
		if commitErr == nil && u.Ref != "" {
			freshProc, perr := LoadProcessedRefs(dataDir)
			if perr != nil {
				commitErr = perr
			} else {
				freshProc.Refs[u.Ref] = fp
				freshProc.UpdatedAt = commitNow.Format(time.RFC3339)
				if serr := SaveProcessedRefsLocked(dataDir, freshProc); serr != nil {
					commitErr = serr
				} else {
					procState.Refs[u.Ref] = fp
					rep.StateDirty = true
				}
			}
		}
		releaseLock()
		if commitErr != nil {
			if errors.Is(commitErr, context.Canceled) || errors.Is(commitErr, context.DeadlineExceeded) {
				rep.Yielded = true
				rep.YieldReason = "context_canceled"
			}
			batchErr = commitErr
			break
		}
		if ctx.Err() != nil {
			rep.Yielded = true
			rep.YieldReason = "context_canceled"
			batchErr = ctx.Err()
			break
		}
	}

	if !opts.DryRun && strings.TrimSpace(dataDir) != "" && (rep.UnitsScanned > 0 || rep.Yielded || rep.Errors > 0) {
		if rel, lerr := AcquireFileLock(dataDir); lerr == nil {
			_ = AppendDailyMetricLocked(dataDir, DailyMetric{
				Day:                      strings.TrimSpace(opts.Day),
				RecordedAt:               nowFn().UTC().Format(time.RFC3339),
				Mode:                     strings.TrimSpace(opts.Mode),
				UnitsScanned:             rep.UnitsScanned,
				UnitsAttempted:           rep.UnitsAttempted,
				UnitsSkippedMeta:         rep.UnitsSkippedMeta,
				UnitsSkippedProcessed:    rep.UnitsSkippedProcessed,
				UnitsYieldedRSS:          rep.UnitsYieldedRSS,
				Yielded:                  rep.Yielded,
				YieldReason:              rep.YieldReason,
				ExchangeEventsTotal:      rep.ExchangeEvents,
				ShortRebuttalAccepted:    rep.ShortRebuttalAccepted,
				DualTrackOtherBlocked:    rep.DualTrackOtherBlocked,
				AIRuleBlocked:            rep.AIRuleBlocked,
				PrivacyBlocked:           rep.PrivacyBlocked,
				GateRejectedTotal:        rep.GateRejected,
				LinkerTotal:              rep.LinkerTotal,
				LinkerUnlinked:           rep.LinkerUnlinked,
				LinkerContested:          rep.LinkerContested,
				LinkerExplicitSupersede:  rep.LinkerExplicitSupersede,
				SilentSupersedeBlocked:   rep.SilentSupersedeBlocked,
				ExploringPromotedBlocked: rep.ExploringPromotedBlocked,
				DurationMS:               nowFn().Sub(start).Milliseconds(),
				PeakVmRSSMiB:             rep.PeakVmRSSMiB,
				ModelCallsByID:           rep.ModelCallsByID,
				ForbiddenGPTBlocked:      rep.ForbiddenGPTBlocked,
				TokensIn:                 rep.InTokens,
				TokensOut:                rep.OutTokens,
				Errors:                   rep.Errors,
			})
			rel()
		}
	}

	return rep, batchErr
}

// Keep slices import used for clean builds if needed.
var _ = slices.Contains[[]string, string]
