package history

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
)

// ErrBadMonth is returned when a YYYY-MM month key is malformed or unsafe as a path.
var ErrBadMonth = errors.New("history: month must be YYYY-MM")

// maxLogLine bounds a single JSONL record while streaming sidecar logs (16 MiB is far
// above any queue/fingerprint/watermark record and below the store's own line bounds).
const maxLogLine = 16 << 20

// AppendOnlyLog is a durable append-only JSONL file. Every append is one Write of the
// full line plus newline followed by fsync; a crash can only leave a partial final line,
// which RepairTornTail removes. The log never rewrites existing bytes, so concurrent
// readers and later compaction stay simple.
type AppendOnlyLog struct {
	path string
	mu   sync.Mutex
}

// NewAppendOnlyLog returns a log rooted at path (the parent directory is created on append).
func NewAppendOnlyLog(path string) *AppendOnlyLog {
	return &AppendOnlyLog{path: path}
}

// Path returns the log file path.
func (l *AppendOnlyLog) Path() string { return l.path }

// AppendJSON appends one JSON-encoded record (HTML escaping off, matching the extension's
// other JSONL writers).
func (l *AppendOnlyLog) AppendJSON(v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return err
	}
	return l.AppendLine(bytes.TrimRight(buf.Bytes(), "\n"))
}

// AppendLine appends one raw JSON line; a trailing newline is added if absent.
func (l *AppendOnlyLog) AppendLine(line []byte) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(l.path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	payload := make([]byte, 0, len(line)+1)
	payload = append(payload, line...)
	if len(payload) == 0 || payload[len(payload)-1] != '\n' {
		payload = append(payload, '\n')
	}
	if _, err := f.Write(payload); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// Stream calls fn for every non-empty trimmed line in file order. fn may return
// ErrStopStream to stop early. A missing file is not an error.
func (l *AppendOnlyLog) Stream(fn func(line []byte) error) error {
	f, err := os.Open(l.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	br := bufio.NewReaderSize(f, 256*1024)
	for {
		line, err := readLineBounded(br)
		// A final record without a trailing newline is returned together with io.EOF;
		// process the data first, otherwise the last line is silently dropped.
		if len(line) > 0 {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 {
				if fnErr := fn(trimmed); fnErr != nil {
					if errors.Is(fnErr, ErrStopStream) {
						return nil
					}
					return fnErr
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

// Count returns the number of non-empty lines.
func (l *AppendOnlyLog) Count() (int, error) {
	n := 0
	err := l.Stream(func([]byte) error { n++; return nil })
	return n, err
}

// RepairTornTail truncates a partial final line left by a crashed append. It reports
// whether a repair happened. A clean file (or a missing one) is a no-op.
func (l *AppendOnlyLog) RepairTornTail() (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	f, err := os.Open(l.path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	br := bufio.NewReaderSize(f, 64*1024)
	var off int64
	lastStart := int64(-1)
	lastHadNewline := true
	for {
		line, rerr := br.ReadBytes('\n')
		if len(line) > 0 {
			lastStart = off
			off += int64(len(line))
			lastHadNewline = bytes.HasSuffix(line, []byte{'\n'})
		}
		if rerr != nil {
			break
		}
	}
	_ = f.Close()
	if lastStart < 0 || lastHadNewline {
		return false, nil
	}
	if err := os.Truncate(l.path, lastStart); err != nil {
		return false, err
	}
	if rf, err := os.OpenFile(l.path, os.O_RDWR, 0o600); err == nil {
		_ = rf.Sync()
		_ = rf.Close()
	}
	return true, syncDir(filepath.Dir(l.path))
}

// ErrStopStream is the sentinel a Stream callback returns to stop iteration early.
var ErrStopStream = errors.New("history: stop stream")

// readLineBounded reads one line, rejecting records larger than maxLogLine.
func readLineBounded(br *bufio.Reader) ([]byte, error) {
	line, err := br.ReadBytes('\n')
	if len(line) > maxLogLine {
		return nil, fmt.Errorf("history: log line exceeds %d bytes", maxLogLine)
	}
	return line, err
}

// Queue is the durable work-queue file primitive. The discovery and execution layers define the typed
// envelope (chat, day, fingerprint, era, source, enqueued-at, batch); this type only
// guarantees durable append, ordered streaming and torn-tail repair.
type Queue struct {
	log *AppendOnlyLog
}

// NewQueue wraps a queue JSONL path.
func NewQueue(path string) *Queue {
	return &Queue{log: NewAppendOnlyLog(path)}
}

// Log exposes the underlying append log (for repair/count operations).
func (q *Queue) Log() *AppendOnlyLog { return q.log }

// Enqueue appends one queue record as JSON.
func (q *Queue) Enqueue(record any) error { return q.log.AppendJSON(record) }

// Range streams queue records as raw JSON lines in enqueue order.
func (q *Queue) Range(fn func(raw json.RawMessage) error) error {
	return q.log.Stream(func(line []byte) error {
		return fn(json.RawMessage(append(json.RawMessage(nil), line...)))
	})
}

// Len returns the number of queued records (including any later-acknowledged lines until
// compaction rewrites the queue).
func (q *Queue) Len() (int, error) { return q.log.Count() }

// RepairTornTail repairs a crashed append.
func (q *Queue) RepairTornTail() (bool, error) { return q.log.RepairTornTail() }
