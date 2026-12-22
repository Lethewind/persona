package history

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"sync"
)

// DigestKeyRecord is one cold historical Digest idempotency key kept outside state.json.
// Historical Digest keys live in monthly cold segments plus an out-of-heap ordered
// key file so idempotency still holds as the key set grows to 100k.
type DigestKeyRecord struct {
	Key      string `json:"key"`
	Chat     string `json:"chat,omitempty"`
	Day      string `json:"day"`
	Month    string `json:"month"`
	StoredAt string `json:"stored_at,omitempty"`
	Bytes    int    `json:"bytes,omitempty"`
}

// DigestKeyLog is the monthly plain-JSONL cold key log under history/digest-keys/.
// Appends are durable and ordered; existence checks stream the months (a cold operation
// run during reconciliation/compaction, not on the hot daily path).
type DigestKeyLog struct {
	dir string
	mu  sync.Mutex
}

// NewDigestKeyLog roots the log under <historyRoot>/digest-keys.
func NewDigestKeyLog(historyRoot string) (*DigestKeyLog, error) {
	dir := filepath.Join(historyRoot, "digest-keys")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &DigestKeyLog{dir: dir}, nil
}

// Dir returns the log directory.
func (l *DigestKeyLog) Dir() string { return l.dir }

func (l *DigestKeyLog) path(month string) (string, error) {
	if !validMonth(month) {
		return "", ErrBadMonth
	}
	return filepath.Join(l.dir, month+".jsonl"), nil
}

// Append adds one key record. If rec.Month is empty it is derived from rec.Day
// (YYYY-MM-DD); an invalid day/month is rejected.
func (l *DigestKeyLog) Append(rec DigestKeyRecord) error {
	month := rec.Month
	if month == "" {
		if len(rec.Day) >= 7 {
			month = rec.Day[:7]
		}
	}
	if !validMonth(month) {
		return ErrBadMonth
	}
	rec.Month = month
	l.mu.Lock()
	defer l.mu.Unlock()
	log := NewAppendOnlyLog(mustPath(l, month))
	return log.AppendJSON(rec)
}

func mustPath(l *DigestKeyLog, month string) string {
	p, _ := l.path(month)
	return p
}

// StreamMonth streams one month's key records in file order.
func (l *DigestKeyLog) StreamMonth(month string, fn func(DigestKeyRecord) error) error {
	p, err := l.path(month)
	if err != nil {
		return err
	}
	log := NewAppendOnlyLog(p)
	return log.Stream(func(line []byte) error {
		var rec DigestKeyRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			return err
		}
		return fn(rec)
	})
}

// Months returns the sorted list of months with a key log.
func (l *DigestKeyLog) Months() ([]string, error) {
	matches, err := filepath.Glob(filepath.Join(l.dir, "[0-9][0-9][0-9][0-9]-[0-9][0-9].jsonl"))
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		base := filepath.Base(m)
		out = append(out, base[:len(base)-len(".jsonl")])
	}
	sort.Strings(out)
	return out, nil
}

// HasKey reports whether key is present in any monthly log.
func (l *DigestKeyLog) HasKey(key string) (bool, error) {
	months, err := l.Months()
	if err != nil {
		return false, err
	}
	for _, m := range months {
		found := false
		err := l.StreamMonth(m, func(rec DigestKeyRecord) error {
			if rec.Key == key {
				found = true
				return ErrStopStream
			}
			return nil
		})
		if err != nil {
			return false, err
		}
		if found {
			return true, nil
		}
	}
	return false, nil
}

// Count returns the total number of key records across months.
func (l *DigestKeyLog) Count() (int, error) {
	months, err := l.Months()
	if err != nil {
		return 0, err
	}
	n := 0
	for _, m := range months {
		c, err := NewAppendOnlyLog(mustPath(l, m)).Count()
		if err != nil {
			return n, err
		}
		n += c
	}
	return n, nil
}

// ErrNotFound is reserved for future typed lookups; kept so callers can distinguish an
// absent sidecar from an empty one if needed.
var ErrNotFound = errors.New("history: record not found")
