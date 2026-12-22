package analogy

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
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/history"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stance"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stancev2"
)

const maxFrameLineBytes = 1 << 20 // 1 MiB safety bound per JSONL line

// processLocks serializes goroutines inside one process alongside OS flock.
var processLocks sync.Map // canonical lock path -> *sync.Mutex

func lockMutexFor(path string) *sync.Mutex {
	v, _ := processLocks.LoadOrStore(path, &sync.Mutex{})
	return v.(*sync.Mutex)
}

// StoreDir returns <dataDir>/analogy.
func StoreDir(dataDir string) string {
	d := strings.TrimSpace(dataDir)
	if d == "" {
		return ""
	}
	return filepath.Join(d, SubDir)
}

// LockPath returns <dataDir>/analogy/analogy.lock.
func LockPath(dataDir string) string {
	return filepath.Join(StoreDir(dataDir), LockFile)
}

// FramesPath returns <dataDir>/analogy/frames.jsonl.
func FramesPath(dataDir string) string {
	return filepath.Join(StoreDir(dataDir), FramesFile)
}

// FramesIndexPath returns <dataDir>/analogy/frames-index.json.
func FramesIndexPath(dataDir string) string {
	return filepath.Join(StoreDir(dataDir), FramesIndexFile)
}

// RulersPath returns <dataDir>/analogy/rulers.json.
func RulersPath(dataDir string) string {
	return filepath.Join(StoreDir(dataDir), RulersFile)
}

// ProcessedPositionsPath returns <dataDir>/analogy/processed-positions.json.
func ProcessedPositionsPath(dataDir string) string {
	return filepath.Join(StoreDir(dataDir), ProcessedPositionsFile)
}

// NegativeTransfersPath returns <dataDir>/analogy/negative-transfers.jsonl.
func NegativeTransfersPath(dataDir string) string {
	return filepath.Join(StoreDir(dataDir), NegativeTransfersFile)
}

// LedgerFeedbackPath returns <dataDir>/analogy/ledger-feedback.jsonl.
func LedgerFeedbackPath(dataDir string) string {
	return filepath.Join(StoreDir(dataDir), LedgerFeedbackFile)
}

// AnalogyTracePath returns <dataDir>/analogy/analogy-trace.jsonl.
func AnalogyTracePath(dataDir string) string {
	return filepath.Join(StoreDir(dataDir), AnalogyTraceFile)
}

// MetricsDailyPath returns <dataDir>/analogy/metrics-daily.jsonl.
func MetricsDailyPath(dataDir string) string {
	return filepath.Join(StoreDir(dataDir), MetricsDailyFile)
}

// AcquireFileLock acquires both an in-process mutex and an OS-level exclusive
// advisory lock (flock LOCK_EX) on <dataDir>/analogy/analogy.lock.
// Callers MUST invoke the returned release function and NEVER hold this lock
// across model calls or nested with Store.mu / stance-v2.lock.
func AcquireFileLock(dataDir string) (func(), error) {
	sub := StoreDir(dataDir)
	if sub == "" {
		return nil, errors.New("analogy lock dir is empty")
	}
	if err := os.MkdirAll(sub, 0o700); err != nil {
		return nil, fmt.Errorf("mkdir %s for analogy lock: %w", sub, err)
	}
	_ = os.Chmod(sub, 0o700)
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

// TryAcquireFileLock attempts to acquire both the in-process mutex and an
// OS-level non-blocking advisory lock (LOCK_EX|LOCK_NB) on analogy.lock.
// It NEVER blocks: when either lock is currently held, it immediately returns
// (nil, false, nil) so online read paths stay non-blocking.
func TryAcquireFileLock(dataDir string) (func(), bool, error) {
	sub := StoreDir(dataDir)
	if sub == "" {
		return nil, false, errors.New("analogy lock dir is empty")
	}
	if err := os.MkdirAll(sub, 0o700); err != nil {
		return nil, false, fmt.Errorf("mkdir %s for analogy lock: %w", sub, err)
	}
	_ = os.Chmod(sub, 0o700)
	lp := filepath.Join(sub, LockFile)
	if abs, err := filepath.Abs(lp); err == nil {
		lp = abs
	}
	mu := lockMutexFor(lp)
	if !mu.TryLock() {
		return nil, false, nil
	}

	f, err := os.OpenFile(lp, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		mu.Unlock()
		return nil, false, fmt.Errorf("open %s: %w", LockFile, err)
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		_ = f.Close()
		mu.Unlock()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("flock non-blocking %s: %w", LockFile, err)
	}

	var once sync.Once
	return func() {
		once.Do(func() {
			_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			_ = f.Close()
			mu.Unlock()
		})
	}, true, nil
}

// corruptLineMeta stores strictly content-free diagnostic metadata for a skipped
// corrupt JSONL line. It NEVER stores raw text, actors, rationales, or source refs.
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

func cleanupOrphanTmpFilesLocked(dataDir string) {
	sub := StoreDir(dataDir)
	entries, err := os.ReadDir(sub)
	if err != nil {
		return
	}
	for _, de := range entries {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		if strings.HasPrefix(name, ".") && strings.HasSuffix(name, ".tmp") {
			_ = os.Remove(filepath.Join(sub, name))
		}
	}
}

// LoadFramesReadOnly reads frames.jsonl without acquiring the file lock or
// mutating disk. Returns (frames, hasCorruptionOrTornTail, err).
func LoadFramesReadOnly(dataDir string) ([]Frame, bool, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, false, nil
	}
	return loadFramesFile(FramesPath(dataDir), false)
}

// LoadFramesAndRepair reads frames.jsonl, repairing any torn trailing line and
// quarantining mid-file corrupt lines into metadata-only frames.corrupt-*.jsonl.
// Caller MUST hold analogy.lock.
func LoadFramesAndRepairLocked(dataDir string) ([]Frame, bool, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, false, nil
	}
	return loadFramesFile(FramesPath(dataDir), true)
}

func loadFramesFile(path string, repair bool) ([]Frame, bool, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}

	br := bufio.NewReaderSize(f, 64*1024)
	var (
		frames         []Frame
		seenID         = make(map[string]int)
		validEnd       int64
		offset         int64
		lineNum        int
		needsTrunc     bool
		corruptMid     []corruptLineMeta
		pendingBadMeta *corruptLineMeta
	)

	addFrame := func(fr Frame) {
		if fr.FrameID == "" {
			fr.FrameID = DeterministicFrameID(fr)
		}
		if idx, exists := seenID[fr.FrameID]; exists {
			// Latest record for same FrameID wins (e.g. outcome update).
			frames[idx] = fr
			return
		}
		seenID[fr.FrameID] = len(frames)
		frames = append(frames, fr)
	}

	for {
		lineStart := offset
		line, rerr := readRawLineBounded(br, maxFrameLineBytes)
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
				corruptMid = append(corruptMid, *pendingBadMeta)
				pendingBadMeta = nil
			}
			var fr Frame
			if uerr := json.Unmarshal(trimmed, &fr); uerr != nil {
				offset += lineLen
				if errors.Is(rerr, io.EOF) {
					needsTrunc = true
					break
				}
				meta := makeCorruptLineMeta(path, lineNum, lineStart, trimmed, "json_unmarshal_error")
				pendingBadMeta = &meta
			} else if !hasNL && errors.Is(rerr, io.EOF) {
				offset += lineLen
				needsTrunc = true
				break
			} else {
				addFrame(fr)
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
		needsTrunc = true
	}

	if len(corruptMid) > 0 {
		if !repair {
			return frames, true, nil
		}
		subDir := filepath.Dir(path)
		if qerr := writeQuarantineMeta(subDir, corruptMid); qerr != nil {
			return nil, false, fmt.Errorf("analogy quarantine corrupt metadata: %w", qerr)
		}
		if werr := writeFramesJSONLAtomic(subDir, frames); werr != nil {
			return nil, false, fmt.Errorf("analogy rewrite after quarantine: %w", werr)
		}
		return frames, true, nil
	}

	if needsTrunc && repair {
		if err := os.Truncate(path, validEnd); err != nil {
			return nil, false, fmt.Errorf("analogy repair truncate %s: %w", FramesFile, err)
		}
		_ = os.Chmod(path, 0o600)
	}
	return frames, needsTrunc, nil
}

func readRawLineBounded(br *bufio.Reader, maxBytes int) ([]byte, error) {
	var out []byte
	for {
		frag, err := br.ReadSlice('\n')
		out = append(out, frag...)
		if len(out) > maxBytes && errors.Is(err, bufio.ErrBufferFull) {
			return out, fmt.Errorf("analogy jsonl line exceeds %d bytes", maxBytes)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return out, err
	}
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
	name := fmt.Sprintf("frames.corrupt-%d.jsonl", time.Now().UTC().UnixNano())
	return writeBytesAtomic(subDir, name, buf.Bytes())
}

// IsMetadataOnlyQuarantineFile verifies that every non-empty line in a quarantine
// file conforms strictly to corruptLineMeta (zero raw text or source refs).
func IsMetadataOnlyQuarantineFile(path string) bool {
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

// ListLegacyRawQuarantineFiles returns any frames.corrupt-*.jsonl files that
// are not strictly metadata-only (e.g. from external tampering or legacy writes).
func ListLegacyRawQuarantineFiles(dataDir string) []string {
	sub := StoreDir(dataDir)
	if sub == "" {
		return nil
	}
	matches, err := filepath.Glob(filepath.Join(sub, "frames.corrupt-*.jsonl"))
	if err != nil || len(matches) == 0 {
		return nil
	}
	var legacy []string
	for _, fp := range matches {
		if !IsMetadataOnlyQuarantineFile(fp) {
			legacy = append(legacy, fp)
		}
	}
	sort.Strings(legacy)
	return legacy
}

func scrubLegacyRawQuarantineFilesLocked(dataDir string) error {
	legacy := ListLegacyRawQuarantineFiles(dataDir)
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

func ensureFramesTailCleanLocked(path string) (bool, error) {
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
		_, repaired, lerr := loadFramesFile(path, true)
		return repaired, lerr
	}
	return false, nil
}

// BuildFramesIndex builds a deterministic FramesIndexSnapshot from frames.
func BuildFramesIndex(frames []Frame, now string, pendingForgets []string) *FramesIndexSnapshot {
	entries := make([]FrameIndexEntry, 0, len(frames))
	var sum FrameSummary
	for _, f := range frames {
		st := NormalizeFrameStatus(f.Status)
		sum.Total++
		if st == FrameStatusRetired {
			sum.Retired++
		} else {
			sum.Active++
			switch NormalizeAllowedDomain(f.Domain) {
			case DomainWork:
				sum.Work++
			case DomainLife:
				sum.Life++
			}
		}
		entries = append(entries, FrameIndexEntry{
			FrameID:        f.FrameID,
			PositionID:     f.PositionID,
			Domain:         f.Domain,
			OriginSpace:    f.OriginSpace,
			OriginProjects: slices.Clone(f.OriginProjects),
			OriginMonth:    f.OriginMonth,
			Outcome:        NormalizeOutcome(f.Outcome),
			Soft:           f.Soft.Clone(),
			CompactSummary: TruncateUTF8Bytes(f.CompactSummary, MaxCompactSummaryBytes),
			SourceRefs:     slices.Clone(f.SourceRefs),
			PrimedBy:       f.PrimedBy,
			Status:         st,
			UpdatedAt:      f.UpdatedAt,
		})
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].UpdatedAt != entries[j].UpdatedAt {
			return entries[i].UpdatedAt > entries[j].UpdatedAt
		}
		return entries[i].FrameID < entries[j].FrameID
	})
	return &FramesIndexSnapshot{
		Version:        StateVersion,
		UpdatedAt:      now,
		PendingForgets: slices.Clone(pendingForgets),
		Entries:        entries,
		Summary:        sum,
	}
}

// LoadFramesIndex reads frames-index.json read-only without acquiring the file lock.
func LoadFramesIndex(dataDir string) (*FramesIndexSnapshot, error) {
	snap, _, err := loadFramesIndexWithExistence(dataDir)
	return snap, err
}

func loadFramesIndexWithExistence(dataDir string) (*FramesIndexSnapshot, bool, error) {
	empty := &FramesIndexSnapshot{
		Version: StateVersion,
		Entries: []FrameIndexEntry{},
	}
	if strings.TrimSpace(dataDir) == "" {
		return empty, false, nil
	}
	raw, err := os.ReadFile(FramesIndexPath(dataDir))
	if errors.Is(err, os.ErrNotExist) {
		return empty, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var snap FramesIndexSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return nil, false, fmt.Errorf("decode %s: %w", FramesIndexFile, err)
	}
	if snap.Entries == nil {
		snap.Entries = []FrameIndexEntry{}
	}
	if snap.Version == 0 {
		snap.Version = StateVersion
	}
	return &snap, true, nil
}

// LoadRulers reads rulers.json read-only without acquiring the file lock.
func LoadRulers(dataDir string) (*RulersSnapshot, error) {
	snap, _, err := loadRulersWithExistence(dataDir)
	return snap, err
}

func loadRulersWithExistence(dataDir string) (*RulersSnapshot, bool, error) {
	empty := &RulersSnapshot{
		Version: StateVersion,
		Rulers:  []*Ruler{},
	}
	if strings.TrimSpace(dataDir) == "" {
		return empty, false, nil
	}
	raw, err := os.ReadFile(RulersPath(dataDir))
	if errors.Is(err, os.ErrNotExist) {
		return empty, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var snap RulersSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return nil, false, fmt.Errorf("decode %s: %w", RulersFile, err)
	}
	if snap.Rulers == nil {
		snap.Rulers = []*Ruler{}
	}
	if snap.Version == 0 {
		snap.Version = StateVersion
	}
	snap.Summary = SummarizeRulers(snap.Rulers)
	return &snap, true, nil
}

// SaveRulersLocked atomically persists rulers.json (0600). Caller MUST hold analogy.lock.
func SaveRulersLocked(dataDir string, snap *RulersSnapshot) error {
	if snap == nil {
		snap = &RulersSnapshot{Version: StateVersion, Rulers: []*Ruler{}}
	}
	if snap.Version == 0 {
		snap.Version = StateVersion
	}
	if snap.Rulers == nil {
		snap.Rulers = []*Ruler{}
	}
	if snap.UpdatedAt == "" {
		snap.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	snap.Summary = SummarizeRulers(snap.Rulers)
	return writeJSONAtomic(StoreDir(dataDir), RulersFile, snap)
}

// LoadProcessedPositions reads processed-positions.json read-only without locking.
func LoadProcessedPositions(dataDir string) (*ProcessedPositionsState, error) {
	empty := &ProcessedPositionsState{
		Version:   StateVersion,
		Positions: make(map[string]string),
	}
	if strings.TrimSpace(dataDir) == "" {
		return empty, nil
	}
	raw, err := os.ReadFile(ProcessedPositionsPath(dataDir))
	if errors.Is(err, os.ErrNotExist) {
		return empty, nil
	}
	if err != nil {
		return nil, err
	}
	var st ProcessedPositionsState
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, fmt.Errorf("decode %s: %w", ProcessedPositionsFile, err)
	}
	if st.Positions == nil {
		st.Positions = make(map[string]string)
	}
	if st.Version == 0 {
		st.Version = StateVersion
	}
	return &st, nil
}

// SaveProcessedPositionsLocked atomically persists processed-positions.json (0600).
// Caller MUST hold analogy.lock.
func SaveProcessedPositionsLocked(dataDir string, st *ProcessedPositionsState) error {
	if st == nil {
		st = &ProcessedPositionsState{Version: StateVersion, Positions: make(map[string]string)}
	}
	if st.Version == 0 {
		st.Version = StateVersion
	}
	if st.Positions == nil {
		st.Positions = make(map[string]string)
	}
	if st.UpdatedAt == "" {
		st.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	return writeJSONAtomic(StoreDir(dataDir), ProcessedPositionsFile, st)
}

// AppendFrameAndSaveLocked appends one guarded Frame to frames.jsonl, rebuilds
// frames-index.json atomically, and optionally updates processed-positions.json.
// Caller MUST hold analogy.lock.
func AppendFrameAndSaveLocked(dataDir string, f Frame, posID, posFP string, now time.Time) error {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowStr := now.UTC().Format(time.RFC3339)
	if err := drainPendingForgetsLocked(dataDir); err != nil {
		return err
	}
	sub := StoreDir(dataDir)
	if err := os.MkdirAll(sub, 0o700); err != nil {
		return err
	}
	cleanupOrphanTmpFilesLocked(dataDir)
	if _, err := ensureFramesTailCleanLocked(FramesPath(dataDir)); err != nil {
		return err
	}
	existing, _, err := loadFramesFile(FramesPath(dataDir), true)
	if err != nil {
		return err
	}
	if f.FrameID == "" {
		f.FrameID = DeterministicFrameID(f)
	}
	if f.CreatedAt == "" {
		f.CreatedAt = nowStr
	}
	if f.UpdatedAt == "" {
		f.UpdatedAt = nowStr
	}

	duplicate := false
	var retiredPriorIDs []string
	for i, cur := range existing {
		if cur.FrameID == f.FrameID {
			existing[i] = f
			duplicate = true
			continue
		}
		// Retire superseded older active Frames for the same PositionID so stale
		// versions never continue voting or feeding Ruler induction prompts.
		if f.PositionID != "" &&
			cur.PositionID == f.PositionID &&
			NormalizeFrameStatus(cur.Status) == FrameStatusActive {
			existing[i].Status = FrameStatusRetired
			existing[i].UpdatedAt = nowStr
			if cur.FrameID != "" {
				retiredPriorIDs = append(retiredPriorIDs, cur.FrameID)
			}
		}
	}
	retiredPrior := len(retiredPriorIDs) > 0
	if duplicate || retiredPrior {
		if !duplicate {
			existing = append(existing, f)
		}
		if err := writeFramesJSONLAtomic(sub, existing); err != nil {
			return err
		}
	} else {
		if err := appendFrameLineLocked(sub, f); err != nil {
			return err
		}
		existing = append(existing, f)
	}

	idxSnap := BuildFramesIndex(existing, nowStr, nil)
	if err := writeJSONAtomic(sub, FramesIndexFile, idxSnap); err != nil {
		return err
	}

	if retiredPrior {
		rulSnap, rulExists, rerr := loadRulersWithExistence(dataDir)
		if rerr != nil {
			return fmt.Errorf("load %s after frame version replacement: %w", RulersFile, rerr)
		}
		if rulExists {
			migrated := false
			if NormalizeFrameStatus(f.Status) == FrameStatusActive && f.FrameID != "" {
				migrated = migrateRulerSupportingFrames(rulSnap.Rulers, retiredPriorIDs, f.FrameID)
			}
			frameMap := make(map[string]Frame, len(existing))
			for _, fr := range existing {
				frameMap[fr.FrameID] = fr
			}
			reconciled := ReconcileRulersWithFrames(rulSnap.Rulers, frameMap, nowStr, false)
			if migrated || reconciled {
				sortRulersDeterministic(rulSnap.Rulers)
				rulSnap.UpdatedAt = nowStr
				if serr := SaveRulersLocked(dataDir, rulSnap); serr != nil {
					return serr
				}
			}
		}
	}

	if posID != "" && posFP != "" {
		proc, err := LoadProcessedPositions(dataDir)
		if err != nil {
			return err
		}
		proc.Positions[posID] = posFP
		proc.UpdatedAt = nowStr
		if err := SaveProcessedPositionsLocked(dataDir, proc); err != nil {
			return err
		}
	}
	return nil
}

func appendFrameLineLocked(subDir string, f Frame) error {
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	fp := filepath.Join(subDir, FramesFile)
	file, err := os.OpenFile(fp, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := file.Write(b); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	syncDir(subDir)
	return nil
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

// drainPendingForgetsLocked completes any interrupted ForgetSources pass
// persisted in PendingForgets before any new commit or Forget runs.
func drainPendingForgetsLocked(dataDir string) error {
	idxSnap, idxExists, err := loadFramesIndexWithExistence(dataDir)
	if err != nil {
		return err
	}
	rulSnap, rulExists, err := loadRulersWithExistence(dataDir)
	if err != nil {
		return err
	}
	var pending []string
	if idxExists && len(idxSnap.PendingForgets) > 0 {
		pending = append(pending, idxSnap.PendingForgets...)
	}
	if rulExists && len(rulSnap.PendingForgets) > 0 {
		for _, tok := range rulSnap.PendingForgets {
			if !slices.Contains(pending, tok) {
				pending = append(pending, tok)
			}
		}
	}
	if len(pending) == 0 {
		return nil
	}
	match := func(ref string) bool {
		return matchesPendingForget(ref, pending)
	}
	nowStr := time.Now().UTC().Format(time.RFC3339)
	sub := StoreDir(dataDir)

	frames, _, err := loadFramesFile(FramesPath(dataDir), true)
	if err != nil {
		return err
	}
	keptFrames, removedPosIDs, changedFrames, removedFrameIDs := filterFramesByForgetWithIDs(frames, match)
	if changedFrames {
		if err := writeFramesJSONLAtomic(sub, keptFrames); err != nil {
			return err
		}
	}

	if len(removedPosIDs) > 0 {
		proc, err := LoadProcessedPositions(dataDir)
		if err != nil {
			return err
		}
		procChanged := false
		for pid := range removedPosIDs {
			if _, ok := proc.Positions[pid]; ok {
				delete(proc.Positions, pid)
				procChanged = true
			}
		}
		if procChanged {
			proc.UpdatedAt = nowStr
			if err := SaveProcessedPositionsLocked(dataDir, proc); err != nil {
				return err
			}
		}
	}

	if err := scrubLegacyRawQuarantineFilesLocked(dataDir); err != nil {
		return err
	}
	if _, err := purgeFeedbackAndNegTransfersLocked(dataDir, match, removedFrameIDs); err != nil {
		return err
	}
	if _, err := purgeTracesForFramesLocked(dataDir, removedFrameIDs); err != nil {
		return err
	}

	frameMap := make(map[string]Frame, len(keptFrames))
	for _, f := range keptFrames {
		frameMap[f.FrameID] = f
	}
	if rulExists {
		ReconcileRulersWithFrames(rulSnap.Rulers, frameMap, nowStr, true)
		rulSnap.PendingForgets = nil
		rulSnap.UpdatedAt = nowStr
		if err := SaveRulersLocked(dataDir, rulSnap); err != nil {
			return err
		}
	}
	if idxExists {
		cleanIdx := BuildFramesIndex(keptFrames, nowStr, nil)
		if err := writeJSONAtomic(sub, FramesIndexFile, cleanIdx); err != nil {
			return err
		}
	}
	return nil
}

// ForgetSourcePrefixes removes forgotten source prefixes (e.g. "<source>-") from
// <dataDir>/analogy/, retiring any active Rulers whose distinct supporting contexts
// drop below MinRulerContexts (2). Zero hits produce strictly zero disk writes.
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

// ForgetSources removes all Frame references matching match(ref) from
// <dataDir>/analogy/, removes Frames whose SourceRefs drop to zero, clears
// corresponding processed-positions entries, demotes any Ruler whose distinct
// supporting contexts drop below 2 to "retired" ("retired_by_forget"), scrubs
// legacy raw quarantine files, and performs ZERO disk writes on zero hits.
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

	// 0. Finish any pending forget left by an earlier crash.
	if err := drainPendingForgetsLocked(dataDir); err != nil {
		return 0, err
	}

	matchedRefSet := make(map[string]struct{})
	recordMatchedRef := func(ref string) {
		if len(prefixes) == 0 && ref != "" {
			matchedRefSet[ref] = struct{}{}
		}
	}

	// 1. Read-only scan of frames.jsonl.
	frames, hasCorruptFrames, err := loadFramesFile(FramesPath(dataDir), false)
	if err != nil {
		return 0, err
	}
	frameHits := 0
	for _, f := range frames {
		hit := false
		for _, ref := range f.SourceRefs {
			if match(ref) {
				hit = true
				recordMatchedRef(ref)
			}
		}
		if hit {
			frameHits++
		}
	}

	// 2. Read-only scan of frames-index.json for any crash-residual SourceRefs.
	idxSnap, idxExists, err := loadFramesIndexWithExistence(dataDir)
	if err != nil {
		return 0, err
	}
	indexHits := 0
	if idxExists {
		for _, e := range idxSnap.Entries {
			hit := false
			for _, ref := range e.SourceRefs {
				if match(ref) {
					hit = true
					recordMatchedRef(ref)
				}
			}
			if hit {
				indexHits++
			}
		}
	}

	// 3. Check for any legacy non-metadata quarantine files needing scrubbing,
	//    and check feedback/negative-transfer logs for matching source_refs or removed frames.
	legacyQuarantine := ListLegacyRawQuarantineFiles(dataDir)
	_, _, _, removedFrameIDsPre := filterFramesByForgetWithIDs(frames, match)
	auxHits, err := countForgetHitsInFeedbackAndNegTransfers(dataDir, match, removedFrameIDsPre)
	if err != nil {
		return 0, err
	}

	// Zero-hit guarantee: zero disk writes and untouched mtimes when nothing matches.
	if frameHits == 0 && indexHits == 0 && len(legacyQuarantine) == 0 && !hasCorruptFrames && auxHits == 0 {
		return 0, nil
	}

	cleanupOrphanTmpFilesLocked(dataDir)

	if hasCorruptFrames {
		frames, _, err = loadFramesFile(FramesPath(dataDir), true)
		if err != nil {
			return 0, err
		}
	}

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

	nowStr := time.Now().UTC().Format(time.RFC3339)
	keptFrames, removedPosIDs, framesChanged, removedFrameIDs := filterFramesByForgetWithIDs(frames, match)
	frameMap := make(map[string]Frame, len(keptFrames))
	for _, f := range keptFrames {
		frameMap[f.FrameID] = f
	}

	// 4. Write clean snapshots FIRST with PendingForgets set so a crash mid-forget
	//    cannot expose forgotten references or stale active Rulers.
	rulSnap, rulExists, err := loadRulersWithExistence(dataDir)
	if err != nil {
		return 0, err
	}
	rulChanged := false
	if rulExists {
		rulChanged = ReconcileRulersWithFrames(rulSnap.Rulers, frameMap, nowStr, true)
		if rulChanged || len(pendingTokens) > 0 {
			rulSnap.PendingForgets = pendingTokens
			rulSnap.UpdatedAt = nowStr
			if err := SaveRulersLocked(dataDir, rulSnap); err != nil {
				return 0, err
			}
		}
	}

	newIdx := BuildFramesIndex(keptFrames, nowStr, pendingTokens)
	if idxExists || framesChanged || indexHits > 0 {
		if err := writeJSONAtomic(sub, FramesIndexFile, newIdx); err != nil {
			return 0, err
		}
	}

	// 5. Rewrite frames.jsonl excluding forgotten refs/frames.
	if framesChanged {
		if err := writeFramesJSONLAtomic(sub, keptFrames); err != nil {
			return 0, err
		}
	}

	// 6. Remove forgotten position entries from processed-positions.json.
	if len(removedPosIDs) > 0 {
		proc, err := LoadProcessedPositions(dataDir)
		if err != nil {
			return 0, err
		}
		procChanged := false
		for pid := range removedPosIDs {
			if _, ok := proc.Positions[pid]; ok {
				delete(proc.Positions, pid)
				procChanged = true
			}
		}
		if procChanged {
			proc.UpdatedAt = nowStr
			if err := SaveProcessedPositionsLocked(dataDir, proc); err != nil {
				return 0, err
			}
		}
	}

	// 7. Scrub any legacy raw quarantine files to metadata-only and purge matching
	//    ledger-feedback, negative-transfers, and trace frame references.
	if len(legacyQuarantine) > 0 {
		if err := scrubLegacyRawQuarantineFilesLocked(dataDir); err != nil {
			return 0, err
		}
	}
	auxRemoved, err := purgeFeedbackAndNegTransfersLocked(dataDir, match, removedFrameIDs)
	if err != nil {
		return 0, err
	}
	traceRemoved, err := purgeTracesForFramesLocked(dataDir, removedFrameIDs)
	if err != nil {
		return 0, err
	}

	// 8. Clear PendingForgets now that every storage layer is clean.
	if rulExists && len(rulSnap.PendingForgets) > 0 {
		rulSnap.PendingForgets = nil
		if err := SaveRulersLocked(dataDir, rulSnap); err != nil {
			return 0, err
		}
	}
	if (idxExists || framesChanged || indexHits > 0) && len(newIdx.PendingForgets) > 0 {
		newIdx.PendingForgets = nil
		if err := writeJSONAtomic(sub, FramesIndexFile, newIdx); err != nil {
			return 0, err
		}
	}

	removedTotal := frameHits + auxRemoved + traceRemoved
	if removedTotal == 0 {
		removedTotal = indexHits
	}
	if removedTotal == 0 {
		removedTotal = len(legacyQuarantine)
	}
	if removedTotal == 0 && hasCorruptFrames {
		removedTotal = 1
	}
	return removedTotal, nil
}

func filterFramesByForget(frames []Frame, match func(ref string) bool) (kept []Frame, removedPosIDs map[string]bool, changed bool) {
	kept, removedPosIDs, changed, _ = filterFramesByForgetWithIDs(frames, match)
	return kept, removedPosIDs, changed
}

func filterFramesByForgetWithIDs(frames []Frame, match func(ref string) bool) (kept []Frame, removedPosIDs map[string]bool, changed bool, removedFrameIDs map[string]bool) {
	kept = make([]Frame, 0, len(frames))
	removedPosIDs = make(map[string]bool)
	removedFrameIDs = make(map[string]bool)
	for _, f := range frames {
		if len(f.SourceRefs) == 0 {
			kept = append(kept, f)
			continue
		}
		var surviving []string
		hit := false
		for _, ref := range f.SourceRefs {
			if match(ref) {
				hit = true
				continue
			}
			surviving = append(surviving, ref)
		}
		if !hit {
			kept = append(kept, f)
			continue
		}
		changed = true
		if len(surviving) == 0 {
			if f.PositionID != "" {
				removedPosIDs[f.PositionID] = true
			}
			if f.FrameID != "" {
				removedFrameIDs[f.FrameID] = true
			}
			continue
		}
		cp := f.Clone()
		cp.SourceRefs = surviving
		kept = append(kept, cp)
	}
	return kept, removedPosIDs, changed, removedFrameIDs
}

func writeFramesJSONLAtomic(subDir string, frames []Frame) error {
	var buf bytes.Buffer
	for _, f := range frames {
		b, err := json.Marshal(f)
		if err != nil {
			return err
		}
		buf.Write(b)
		buf.WriteByte('\n')
	}
	return writeBytesAtomic(subDir, FramesFile, buf.Bytes())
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
		return errors.New("analogy store dir is empty")
	}
	if err := os.MkdirAll(subDir, 0o700); err != nil {
		return fmt.Errorf("mkdir %s: %w", subDir, err)
	}
	_ = os.Chmod(subDir, 0o700)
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

// DerivationOptions controls one post-daily Frame + Ruler derivation pass.
type DerivationOptions struct {
	Day             string
	Mode            string
	MaxPositions    int
	WallClockBudget time.Duration
	PrivateKeywords []string
	Gate            *history.ModelGate
	MemoryGuard     *history.MemoryGuard
	YieldFunc       func() bool
	Now             func() time.Time
	Logf            func(format string, args ...any)
}

// HasStoreDir reports whether <dataDir>/analogy already exists on disk.
func HasStoreDir(dataDir string) bool {
	sub := StoreDir(dataDir)
	if sub == "" {
		return false
	}
	_, err := os.Stat(sub)
	return err == nil
}

// migrateRulerSupportingFrames replaces retired prior FrameIDs from the same
// PositionID in-place with newFrameID so routine version refreshes of a held
// position do not drop healthy Ruler support before admission re-evaluation.
func migrateRulerSupportingFrames(rulers []*Ruler, retiredIDs []string, newFrameID string) bool {
	if len(rulers) == 0 || len(retiredIDs) == 0 || strings.TrimSpace(newFrameID) == "" {
		return false
	}
	retiredSet := make(map[string]bool, len(retiredIDs))
	for _, id := range retiredIDs {
		if id != "" {
			retiredSet[id] = true
		}
	}
	migrated := false
	for _, r := range rulers {
		if r == nil || len(r.SupportingFrames) == 0 {
			continue
		}
		changed := false
		out := make([]string, 0, len(r.SupportingFrames))
		seen := make(map[string]bool, len(r.SupportingFrames))
		for _, fid := range r.SupportingFrames {
			cur := strings.TrimSpace(fid)
			if cur == "" {
				continue
			}
			if retiredSet[cur] {
				cur = newFrameID
				changed = true
			}
			if !seen[cur] {
				seen[cur] = true
				out = append(out, cur)
			}
		}
		if changed {
			slices.Sort(out)
			r.SupportingFrames = out
			migrated = true
		}
	}
	return migrated
}

// framesIndexConsistent reports whether frames-index.json matches frames on
// count, summary, and per-FrameID status (auto-healing crash windows where
// frames.jsonl was updated before frames-index.json).
func framesIndexConsistent(dataDir string, frames []Frame) bool {
	diskIdx, idxExists, err := loadFramesIndexWithExistence(dataDir)
	if err != nil {
		return false
	}
	if len(frames) == 0 {
		return !idxExists || (len(diskIdx.Entries) == 0 && diskIdx.Summary.Total == 0)
	}
	if !idxExists {
		return false
	}
	expected := BuildFramesIndex(frames, "", nil)
	if diskIdx.Summary != expected.Summary || len(diskIdx.Entries) != len(expected.Entries) {
		return false
	}
	statusByID := make(map[string]string, len(expected.Entries))
	for _, e := range expected.Entries {
		statusByID[e.FrameID] = e.Status
	}
	for _, e := range diskIdx.Entries {
		want, ok := statusByID[e.FrameID]
		if !ok || NormalizeFrameStatus(e.Status) != want {
			return false
		}
	}
	return true
}

// ReconcileLifecycleUnlocked runs deterministic Frame/Ruler lifecycle
// reconciliation against positions under analogy.lock (zero model calls, zero
// disk writes when already aligned). Safe to call even when the stance-v2 pass
// yielded before derivation.
func ReconcileLifecycleUnlocked(
	dataDir string,
	positions map[string]*stancev2.Position,
	now time.Time,
) (int, int, error) {
	if strings.TrimSpace(dataDir) == "" || positions == nil || !HasStoreDir(dataDir) {
		return 0, 0, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	rel, err := AcquireFileLock(dataDir)
	if err != nil {
		return 0, 0, err
	}
	defer rel()
	return reconcileFramesAndRulersWithPositionsLocked(dataDir, positions, now.UTC().Format(time.RFC3339))
}

// reconcileFramesAndRulersWithPositionsLocked deterministically retires any
// active Frame whose source PositionID is missing from positions or no longer
// eligible (non-held, unverified, or health), rebuilds frames-index.json if
// missing or inconsistent, and reconciles rulers.json (byForget=false).
// Performs ZERO disk writes when nothing changes. Caller MUST hold analogy.lock.
func reconcileFramesAndRulersWithPositionsLocked(
	dataDir string,
	positions map[string]*stancev2.Position,
	nowStr string,
) (retiredFrames int, retiredRulers int, err error) {
	if positions == nil {
		return 0, 0, nil
	}
	if err := drainPendingForgetsLocked(dataDir); err != nil {
		return 0, 0, err
	}
	frames, hasCorrupt, err := loadFramesFile(FramesPath(dataDir), false)
	if err != nil {
		return 0, 0, err
	}
	retireInactive := func(list []Frame) int {
		n := 0
		for i := range list {
			if NormalizeFrameStatus(list[i].Status) != FrameStatusActive {
				continue
			}
			pid := strings.TrimSpace(list[i].PositionID)
			if pid == "" {
				continue
			}
			pos, ok := positions[pid]
			if !ok || pos == nil {
				list[i].Status = FrameStatusRetired
				list[i].UpdatedAt = nowStr
				n++
				continue
			}
			if eligible, _ := PositionEligibleForFrame(pos); !eligible {
				list[i].Status = FrameStatusRetired
				list[i].UpdatedAt = nowStr
				n++
			}
		}
		return n
	}

	retiredFrames = retireInactive(frames)

	frameMap := make(map[string]Frame, len(frames))
	for _, f := range frames {
		if f.FrameID != "" {
			frameMap[f.FrameID] = f
		}
	}

	rulSnap, rulExists, err := loadRulersWithExistence(dataDir)
	if err != nil {
		return 0, 0, err
	}
	rulChanged := false
	if rulExists {
		activeBefore := SummarizeRulers(rulSnap.Rulers).Active
		rulChanged = ReconcileRulersWithFrames(rulSnap.Rulers, frameMap, nowStr, false)
		if rulChanged {
			activeAfter := SummarizeRulers(rulSnap.Rulers).Active
			if activeBefore > activeAfter {
				retiredRulers = activeBefore - activeAfter
			}
		}
	}

	indexNeedsRebuild := retiredFrames == 0 && !framesIndexConsistent(dataDir, frames)

	// Zero-change guarantee: strictly ZERO disk writes when everything is already aligned.
	if retiredFrames == 0 && !rulChanged && !hasCorrupt && !indexNeedsRebuild {
		return 0, 0, nil
	}

	sub := StoreDir(dataDir)
	cleanupOrphanTmpFilesLocked(dataDir)

	if hasCorrupt {
		frames, _, err = loadFramesFile(FramesPath(dataDir), true)
		if err != nil {
			return 0, 0, err
		}
		retiredFrames = retireInactive(frames)
		frameMap = make(map[string]Frame, len(frames))
		for _, f := range frames {
			if f.FrameID != "" {
				frameMap[f.FrameID] = f
			}
		}
		if rulExists {
			rulSnap, _, err = loadRulersWithExistence(dataDir)
			if err != nil {
				return 0, 0, err
			}
			activeBefore := SummarizeRulers(rulSnap.Rulers).Active
			rulChanged = ReconcileRulersWithFrames(rulSnap.Rulers, frameMap, nowStr, false)
			activeAfter := SummarizeRulers(rulSnap.Rulers).Active
			if activeBefore > activeAfter {
				retiredRulers = activeBefore - activeAfter
			} else {
				retiredRulers = 0
			}
		}
		indexNeedsRebuild = retiredFrames == 0 && !framesIndexConsistent(dataDir, frames)
	}

	if retiredFrames > 0 {
		if err := writeFramesJSONLAtomic(sub, frames); err != nil {
			return 0, 0, err
		}
	}
	if retiredFrames > 0 || indexNeedsRebuild || hasCorrupt {
		idxSnap := BuildFramesIndex(frames, nowStr, nil)
		if err := writeJSONAtomic(sub, FramesIndexFile, idxSnap); err != nil {
			return 0, 0, err
		}
	}
	if rulExists && rulChanged {
		sortRulersDeterministic(rulSnap.Rulers)
		rulSnap.UpdatedAt = nowStr
		if err := SaveRulersLocked(dataDir, rulSnap); err != nil {
			return 0, 0, err
		}
	}
	return retiredFrames, retiredRulers, nil
}

// DerivationReport summarizes one RunDailyDerivationUnlocked execution (content-free).
type DerivationReport struct {
	PositionsScanned      int            `json:"positions_scanned"`
	PositionsAttempted    int            `json:"positions_attempted"`
	PositionsSkipped      int            `json:"positions_skipped"`
	FramesAccepted        int            `json:"frames_accepted"`
	FramesRetired         int            `json:"frames_retired,omitempty"`
	BoilerplateRejected   int            `json:"boilerplate_rejected"`
	EntityLeakBlocked     int            `json:"entity_leak_blocked"`
	HealthDomainBlocked   int            `json:"health_domain_blocked"`
	HardConstraintBlocked int            `json:"hard_constraint_blocked"`
	PrivacyBlocked        int            `json:"privacy_blocked"`
	RulersInduced         int            `json:"rulers_induced"`
	RulersRetired         int            `json:"rulers_retired,omitempty"`
	RulersActive          int            `json:"rulers_active"`
	RulersActiveBytes     int            `json:"rulers_active_bytes"`
	Yielded               bool           `json:"yielded,omitempty"`
	YieldReason           string         `json:"yield_reason,omitempty"`
	ModelCallsByID        map[string]int `json:"model_calls_by_id,omitempty"`
	ForbiddenGPTCalls     int            `json:"forbidden_gpt_calls,omitempty"`
	ForbiddenGPTBlocked   int            `json:"forbidden_gpt_blocked,omitempty"`
	InTokens              int            `json:"in_tokens,omitempty"`
	OutTokens             int            `json:"out_tokens,omitempty"`
	Errors                int            `json:"errors,omitempty"`
}

// RunDailyDerivationUnlocked reconciles existing Frames/Rulers against the
// current stancev2 positions snapshot (retiring Frames whose source positions
// left held or disappeared), then sequentially derives new de-entitized Frames
// from eligible held positions and incrementally maintains Rulers OUTSIDE both
// Store.Lock() and analogy.lock during model calls.
//
// Concurrency contract: callers MUST hold Curator.runMu (or an equivalent lock
// mutually exclusive with ForgetSources) so derivation never races against a
// concurrent ForgetSources purge while analogy.lock is released across model calls.
func RunDailyDerivationUnlocked(
	ctx context.Context,
	dataDir string,
	m model.Model,
	rt *model.Route,
	positions map[string]*stancev2.Position,
	opts DerivationOptions,
) (DerivationReport, error) {
	var rep DerivationReport
	if strings.TrimSpace(dataDir) == "" || positions == nil {
		return rep, nil
	}

	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	start := nowFn()
	nowStr := start.UTC().Format(time.RFC3339)

	// Step 0: Deterministic lifecycle reconciliation (zero model calls; zero disk
	// writes when nothing changed) whenever <dataDir>/analogy/ already exists.
	if HasStoreDir(dataDir) {
		rel, lerr := AcquireFileLock(dataDir)
		if lerr != nil {
			rep.Errors++
			return rep, lerr
		}
		retF, retR, rerr := reconcileFramesAndRulersWithPositionsLocked(dataDir, positions, nowStr)
		rel()
		if rerr != nil {
			rep.Errors++
			return rep, rerr
		}
		rep.FramesRetired = retF
		rep.RulersRetired = retR
	}

	if len(positions) == 0 {
		return rep, nil
	}
	if m == nil {
		return rep, model.ErrUnavailable
	}
	if rt == nil {
		rep.ForbiddenGPTBlocked++
		return rep, stance.ErrNoAllowedModel
	}
	cleanRoute, err := stance.SanitizeNoGPTRoute(rt)
	if err != nil {
		rep.ForbiddenGPTBlocked++
		return rep, err
	}

	wallBudget := opts.WallClockBudget
	if wallBudget < 0 {
		wallBudget = 0
	}
	maxPos := opts.MaxPositions
	if maxPos <= 0 {
		maxPos = DefaultMaxPositionsPerPass
	}

	proc, err := LoadProcessedPositions(dataDir)
	if err != nil {
		return rep, err
	}

	// Deterministic candidate selection: eligible held positions with changed fingerprint.
	candidates := make([]*stancev2.Position, 0, len(positions))
	for _, pos := range positions {
		if pos == nil {
			continue
		}
		rep.PositionsScanned++
		if IsHealthDomain(pos.Domain) {
			if strings.EqualFold(pos.Status, stancev2.PosHeld) {
				rep.HealthDomainBlocked++
			}
			rep.PositionsSkipped++
			continue
		}
		ok, _ := PositionEligibleForFrame(pos)
		if !ok {
			rep.PositionsSkipped++
			continue
		}
		fp := PositionFingerprint(pos)
		if proc.Positions[pos.PositionID] == fp {
			rep.PositionsSkipped++
			continue
		}
		candidates = append(candidates, pos.Clone())
	}
	if len(candidates) == 0 {
		return rep, nil
	}

	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].UpdatedAt != candidates[j].UpdatedAt {
			return candidates[i].UpdatedAt > candidates[j].UpdatedAt
		}
		return candidates[i].PositionID < candidates[j].PositionID
	})
	if len(candidates) > maxPos {
		candidates = candidates[:maxPos]
	}

	recordModel := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		if rep.ModelCallsByID == nil {
			rep.ModelCallsByID = make(map[string]int)
		}
		rep.ModelCallsByID[id]++
	}

	shouldYield := func() (bool, string) {
		if ctx.Err() != nil {
			return true, "context_canceled"
		}
		if opts.YieldFunc != nil && opts.YieldFunc() {
			return true, "background_paused"
		}
		if opts.MemoryGuard != nil {
			if yield, _ := opts.MemoryGuard.ShouldYield(); yield {
				return true, "memory_rss"
			}
		}
		if wallBudget > 0 && nowFn().Sub(start) >= wallBudget {
			return true, "wall_clock_budget"
		}
		return false, ""
	}

	newFramesAdded := 0
	for _, pos := range candidates {
		if y, reason := shouldYield(); y {
			rep.Yielded = true
			rep.YieldReason = reason
			break
		}
		var relGate func()
		if opts.Gate != nil {
			var gerr error
			relGate, gerr = opts.Gate.Acquire(ctx)
			if gerr != nil {
				rep.Yielded = true
				rep.YieldReason = "gate_canceled"
				break
			}
		}
		res, xerr := ExtractFrameFromPosition(ctx, m, cleanRoute, pos, FrameExtractOptions{
			PrivateKeywords: opts.PrivateKeywords,
			Now:             nowFn,
		})
		if relGate != nil {
			relGate()
		}
		rep.PositionsAttempted++
		if res.ModelCalled {
			recordModel(res.Model)
			rep.InTokens += res.InTokens
			rep.OutTokens += res.OutTokens
		}
		if xerr != nil {
			rep.Errors++
			if errors.Is(xerr, errForbiddenModelResponse) {
				rep.ForbiddenGPTCalls++
			} else if errors.Is(xerr, stance.ErrNoAllowedModel) {
				rep.ForbiddenGPTBlocked++
			}
			if ctx.Err() != nil {
				rep.Yielded = true
				rep.YieldReason = "context_canceled"
				break
			}
			// Do not record processed fingerprint on transient model errors.
			continue
		}

		fp := PositionFingerprint(pos)
		if res.Frame == nil {
			switch res.RejectReason {
			case RejectBoilerplate:
				rep.BoilerplateRejected++
			case RejectEntityLeak:
				rep.EntityLeakBlocked++
			case RejectHealthDomain:
				rep.HealthDomainBlocked++
			case RejectMissingHardConstraint:
				rep.HardConstraintBlocked++
			case RejectPrivacyKeyword:
				rep.PrivacyBlocked++
			}
			// Mark deterministic skip/reject processed so daily runs do not repeat waste.
			if rel, lerr := AcquireFileLock(dataDir); lerr == nil {
				if derr := drainPendingForgetsLocked(dataDir); derr == nil {
					if curProc, perr := LoadProcessedPositions(dataDir); perr == nil {
						curProc.Positions[pos.PositionID] = fp
						curProc.UpdatedAt = nowFn().UTC().Format(time.RFC3339)
						_ = SaveProcessedPositionsLocked(dataDir, curProc)
					}
				}
				rel()
			}
			continue
		}

		// Commit accepted Frame under short-lived analogy.lock.
		rel, lerr := AcquireFileLock(dataDir)
		if lerr != nil {
			rep.Errors++
			return rep, lerr
		}
		cerr := AppendFrameAndSaveLocked(dataDir, *res.Frame, pos.PositionID, fp, nowFn())
		rel()
		if cerr != nil {
			rep.Errors++
			return rep, cerr
		}
		rep.FramesAccepted++
		newFramesAdded++
	}

	// Incrementally induce/reconcile Rulers whenever new Frames landed and budget permits.
	if newFramesAdded > 0 {
		if y, reason := shouldYield(); y {
			rep.Yielded = true
			rep.YieldReason = reason
			return rep, nil
		}
		allFrames, _, ferr := LoadFramesReadOnly(dataDir)
		if ferr != nil {
			rep.Errors++
			return rep, ferr
		}
		existingSnap, rerr := LoadRulers(dataDir)
		if rerr != nil {
			rep.Errors++
			return rep, rerr
		}

		var relGate func()
		if opts.Gate != nil {
			var gerr error
			relGate, gerr = opts.Gate.Acquire(ctx)
			if gerr != nil {
				rep.Yielded = true
				rep.YieldReason = "gate_canceled"
				return rep, nil
			}
		}
		indRes, ierr := InduceRulers(ctx, m, cleanRoute, allFrames, existingSnap.Rulers, opts.PrivateKeywords, nowFn())
		if relGate != nil {
			relGate()
		}
		for mid, cnt := range indRes.ModelCallsByID {
			if rep.ModelCallsByID == nil {
				rep.ModelCallsByID = make(map[string]int)
			}
			rep.ModelCallsByID[mid] += cnt
		}
		rep.InTokens += indRes.InTokens
		rep.OutTokens += indRes.OutTokens
		if ierr != nil {
			rep.Errors++
			if errors.Is(ierr, errForbiddenModelResponse) {
				rep.ForbiddenGPTCalls++
			} else if errors.Is(ierr, stance.ErrNoAllowedModel) {
				rep.ForbiddenGPTBlocked++
			}
			persistDerivationMetric(dataDir, opts, rep, nowFn)
			return rep, ierr
		}

		if indRes.ModelCalled || indRes.InducedCount > 0 {
			rel, lerr := AcquireFileLock(dataDir)
			if lerr != nil {
				rep.Errors++
				return rep, lerr
			}
			err = func() error {
				defer rel()
				if derr := drainPendingForgetsLocked(dataDir); derr != nil {
					return derr
				}
				latestFrames, _, lferr := loadFramesFile(FramesPath(dataDir), true)
				if lferr != nil {
					return lferr
				}
				frameMap := make(map[string]Frame, len(latestFrames))
				for _, f := range latestFrames {
					frameMap[f.FrameID] = f
				}
				latestSnap, lserr := LoadRulers(dataDir)
				if lserr != nil {
					return lserr
				}
				mergedRulers := make([]*Ruler, 0, len(latestSnap.Rulers)+len(indRes.Rulers))
				for _, r := range latestSnap.Rulers {
					if r != nil {
						mergedRulers = append(mergedRulers, r.Clone())
					}
				}
				for _, r := range indRes.Rulers {
					if r != nil {
						mergedRulers = mergeRulerIntoSlice(mergedRulers, r.Clone())
					}
				}
				nowStr := nowFn().UTC().Format(time.RFC3339)
				ReconcileRulersWithFrames(mergedRulers, frameMap, nowStr, false)
				sortRulersDeterministic(mergedRulers)
				snap := &RulersSnapshot{
					Version:   StateVersion,
					UpdatedAt: nowStr,
					Rulers:    mergedRulers,
					Summary:   SummarizeRulers(mergedRulers),
				}
				rep.RulersInduced = indRes.InducedCount
				rep.RulersActive = snap.Summary.Active
				rep.RulersActiveBytes = snap.Summary.ActiveBytes
				return SaveRulersLocked(dataDir, snap)
			}()
			if err != nil {
				rep.Errors++
				return rep, err
			}
		}
	}

	persistDerivationMetric(dataDir, opts, rep, nowFn)

	return rep, nil
}

func persistDerivationMetric(dataDir string, opts DerivationOptions, rep DerivationReport, nowFn func() time.Time) {
	if rep.PositionsAttempted == 0 && rep.RulersInduced == 0 && rep.ForbiddenGPTCalls == 0 {
		return
	}
	metricDay := strings.TrimSpace(opts.Day)
	if metricDay == "" {
		metricDay = nowFn().UTC().Format("2006-01-02")
	}
	if rel, lerr := AcquireFileLock(dataDir); lerr == nil {
		_ = AppendDailyMetricLocked(dataDir, AnalogyDailyMetric{
			Day:                   metricDay,
			RecordedAt:            nowFn().UTC().Format(time.RFC3339),
			Mode:                  opts.Mode,
			FramesAttempted:       rep.PositionsAttempted,
			FramesAccepted:        rep.FramesAccepted,
			BoilerplateRejected:   rep.BoilerplateRejected,
			EntityLeakBlocked:     rep.EntityLeakBlocked,
			HealthDomainBlocked:   rep.HealthDomainBlocked,
			HardConstraintBlocked: rep.HardConstraintBlocked,
			PrivacyBlocked:        rep.PrivacyBlocked,
			RulersInduced:         rep.RulersInduced,
			ModelCallsByID:        rep.ModelCallsByID,
			ForbiddenGPTCalls:     rep.ForbiddenGPTCalls,
			ForbiddenGPTBlocked:   rep.ForbiddenGPTBlocked,
			TokensIn:              rep.InTokens,
			TokensOut:             rep.OutTokens,
		})
		rel()
	}
}
