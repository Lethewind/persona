// Package history reads the Codex-family append-only history indexes:
//
//   - history.jsonl: one {"session_id","text","ts"} line per submitted prompt
//     (ts is epoch seconds);
//   - session_index.jsonl: one {"id","thread_name","updated_at"} line per
//     indexed thread.
//
// Both files are plain JSONL and may be appended to concurrently with reads, so
// the Reader uses the same offset-accurate, half-line-safe machinery as
// package rollout.
package history

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/nwverse/persona/integrations/codex-sdk-go/internal/jsonline"
)

// Entry is one history.jsonl prompt record.
type Entry struct {
	// SessionID is the rollout/thread UUID the prompt belongs to.
	SessionID string `json:"session_id"`
	// Text is the submitted prompt text.
	Text string `json:"text"`
	// TS is the event time as epoch seconds (the wire format is an integer).
	TS int64 `json:"ts"`
	// Time is TS as UTC; zero when TS is absent.
	Time time.Time `json:"-"`
}

// UnmarshalJSON accepts the wire integer ts and tolerates a string timestamp
// for forks that emit RFC3339.
func (e *Entry) UnmarshalJSON(data []byte) error {
	type alias Entry
	var head struct {
		alias
		TSRaw json.RawMessage `json:"ts"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return err
	}
	*e = Entry(head.alias)
	if len(head.TSRaw) > 0 && string(head.TSRaw) != "null" {
		var n int64
		if err := json.Unmarshal(head.TSRaw, &n); err == nil {
			e.TS = n
		} else {
			var s string
			if err := json.Unmarshal(head.TSRaw, &s); err == nil && s != "" {
				if t, perr := time.Parse(time.RFC3339Nano, s); perr == nil {
					e.TS = t.Unix()
					e.Time = t
				}
			}
		}
	}
	if e.TS != 0 && e.Time.IsZero() {
		e.Time = time.Unix(e.TS, 0).UTC()
	}
	return nil
}

// ThreadIndex is one session_index.jsonl row.
type ThreadIndex struct {
	ID         string    `json:"id"`
	ThreadName string    `json:"thread_name"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// Reader incrementally reads a JSONL index file.
type Reader struct {
	jl   *jsonline.Reader
	file *os.File
}

// NewReader opens path at offset zero.
func NewReader(path string) (*Reader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	return &Reader{jl: jsonline.New(f), file: f}, nil
}

// NewReaderAt resumes at a previously persisted byte offset.
func NewReaderAt(path string, offset int64) (*Reader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	jl, err := jsonline.NewAt(f, offset)
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return &Reader{jl: jl, file: f}, nil
}

// Offset is the next line's byte offset.
func (r *Reader) Offset() int64 { return r.jl.Offset() }

// Close closes the file.
func (r *Reader) Close() error { return r.file.Close() }

// NextEntry reads the next history.jsonl entry, skipping blank lines. A
// partial trailing line yields jsonline.ErrPartialLine and stays buffered.
func (r *Reader) NextEntry() (*Entry, error) {
	for {
		line, err := r.jl.Next()
		if err != nil {
			return nil, err
		}
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var e Entry
		if err := json.Unmarshal(line, &e); err != nil {
			return nil, fmt.Errorf("history: malformed entry at %d: %w", r.jl.LastStart(), err)
		}
		return &e, nil
	}
}

// NextThread reads the next session_index.jsonl row, skipping blank lines.
func (r *Reader) NextThread() (*ThreadIndex, error) {
	for {
		line, err := r.jl.Next()
		if err != nil {
			return nil, err
		}
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var t ThreadIndex
		if err := json.Unmarshal(line, &t); err != nil {
			return nil, fmt.Errorf("history: malformed thread index row at %d: %w", r.jl.LastStart(), err)
		}
		return &t, nil
	}
}

// ReadEntries reads every valid entry of history.jsonl, accepting a final line
// without a newline and skipping blank or malformed/half-written lines.
func ReadEntries(path string) ([]Entry, error) {
	r, err := NewReader(path)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var out []Entry
	for {
		line, err := r.jl.NextFinal()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return out, err
		}
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var e Entry
		if err := json.Unmarshal(line, &e); err != nil {
			continue
		}
		out = append(out, e)
	}
	return out, nil
}

// ReadThreadIndex reads every valid row of session_index.jsonl, accepting a
// final line without a newline and skipping blank or malformed/half-written
// lines.
func ReadThreadIndex(path string) ([]ThreadIndex, error) {
	r, err := NewReader(path)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var out []ThreadIndex
	for {
		line, err := r.jl.NextFinal()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return out, err
		}
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var t ThreadIndex
		if err := json.Unmarshal(line, &t); err != nil {
			continue
		}
		out = append(out, t)
	}
	return out, nil
}

// EntriesBySession groups entries by session id while preserving file order.
func EntriesBySession(entries []Entry) map[string][]Entry {
	out := make(map[string][]Entry)
	for _, e := range entries {
		if e.SessionID == "" {
			continue
		}
		out[e.SessionID] = append(out[e.SessionID], e)
	}
	return out
}
