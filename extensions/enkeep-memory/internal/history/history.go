// Package history provides storage primitives for the History Lane sidecar
// directory (<enkeep data dir>/history/).
//
// The History Lane keeps all of its
// state in this sidecar tree so that it never grows state.json:
//
//   - dirty.jsonl / queue.jsonl: durable append-only JSONL logs (AppendOnlyLog / Queue),
//     the persistent dirty-set and work queue for discovery and execution passes;
//   - watermark.json: per-chat KB watermarks (WatermarkStore), atomically rewritten;
//   - dayfp/YYYY-MM.jsonl: per-day fingerprints (written by the location layer on the
//     same AppendOnlyLog primitive);
//   - raw/YYYY-MM.jsonl.gz: historical raw model answers packed monthly as concatenated
//     gzip members (MonthlyRawArchive), append-only without rewriting the month;
//   - digest-keys/YYYY-MM.jsonl: cold historical Digest key logs (DigestKeyLog) that keep
//     idempotency keys outside state.json.
//
// This package owns only file primitives and their tests. Discovery, fingerprinting,
// queue de-duplication/scheduling and the run executor are built on top in later PRs and
// must not be added here ahead of their own PR scope.
package history

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
)

// DirName is the sidecar directory name inside the extension data directory.
const DirName = "history"

var monthRe = regexp.MustCompile(`^[0-9]{4}-(0[1-9]|1[0-2])$`)

// validMonth reports whether m is a YYYY-MM month key (calendar correctness of the month
// number is checked by the caller's date parsing where needed; the regex keeps paths safe).
func validMonth(m string) bool {
	return monthRe.MatchString(m)
}

// Store roots every History Lane sidecar under <dataDir>/history. The sidecar primitives
// are process-wide singletons per Store: callers (the app event path and a discovery run in
// the same process) must share one mutex per log/queue, otherwise two DirtySet/TypedQueue
// instances would serialize their appends and compactions on different locks and a compaction
// rename could race an append.
type Store struct {
	root string

	dirtyLog   *AppendOnlyLog
	dirtySet   *DirtySet
	queueLog   *Queue
	typedQueue *TypedQueue
	watermarks *WatermarkStore
}

// Open creates (if needed) the history sidecar root with owner-only permissions and builds
// the cached sidecar singletons.
func Open(dataDir string) (*Store, error) {
	root := filepath.Join(dataDir, DirName)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	s := &Store{root: root}
	s.dirtyLog = NewAppendOnlyLog(s.Path("dirty.jsonl"))
	s.dirtySet = NewDirtySet(s.dirtyLog)
	s.queueLog = NewQueue(s.Path("queue.jsonl"))
	s.typedQueue = NewTypedQueue(s.queueLog)
	s.watermarks = NewWatermarkStore(s.Path("watermark.json"))
	return s, nil
}

// Root returns the sidecar root directory.
func (s *Store) Root() string { return s.root }

// Path joins elements under the sidecar root.
func (s *Store) Path(elem ...string) string {
	return filepath.Join(append([]string{s.root}, elem...)...)
}

// DirtyLog is the persistent kb.changed hint set (dirty chat ids), one JSON record per
// append; the discovery layer merges repeated ids. The same instance is shared with DirtySet.
func (s *Store) DirtyLog() *AppendOnlyLog {
	return s.dirtyLog
}

// DirtySet is the typed, concurrency-safe dirty set over the cached DirtyLog.
func (s *Store) DirtySet() *DirtySet {
	return s.dirtySet
}

// QueueLog is the persistent (chat, day, fingerprint, ...) work queue primitive; the same
// instance is shared with TypedQueue.
func (s *Store) QueueLog() *Queue {
	return s.queueLog
}

// TypedQueue is the typed envelope queue over the cached QueueLog.
func (s *Store) TypedQueue() *TypedQueue {
	return s.typedQueue
}

// Watermarks is the per-chat watermark sidecar.
func (s *Store) Watermarks() *WatermarkStore {
	return s.watermarks
}

// DayFPLog returns the monthly day-fingerprint log for month (YYYY-MM). A distinct log
// instance per month is fine: the run-scoped DayFPCache owns and reuses it for one round.
func (s *Store) DayFPLog(month string) (*AppendOnlyLog, error) {
	if !validMonth(month) {
		return nil, ErrBadMonth
	}
	if err := os.MkdirAll(s.Path("dayfp"), 0o700); err != nil {
		return nil, err
	}
	return NewAppendOnlyLog(s.Path("dayfp", month+".jsonl")), nil
}

// RawArchive is the monthly packed raw-answer archive.
func (s *Store) RawArchive() (*MonthlyRawArchive, error) {
	return NewMonthlyRawArchive(s.root)
}

// DigestKeys is the monthly cold Digest key log.
func (s *Store) DigestKeys() (*DigestKeyLog, error) {
	return NewDigestKeyLog(s.root)
}

// writeJSONAtomic writes v as indented JSON to path via a temp file + fsync + rename,
// so readers never observe a half-written sidecar.
func writeJSONAtomic(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(b); err != nil {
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
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
