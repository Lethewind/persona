package history

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
)

// RawEntry is one historical raw model answer packed into a monthly archive. The Text is
// the model response body (the same content the flat raw/<key> files hold for live days);
// metadata lets the history executor replay or audit without touching the KB.
type RawEntry struct {
	Key  string `json:"key"`
	Chat string `json:"chat,omitempty"`
	Day  string `json:"day"`
	At   string `json:"at,omitempty"`
	Step string `json:"step,omitempty"`
	// Prompt is the daily contract prompt version that produced this answer
	// (e.g. "daily/21"). Optional and omitempty: archive rows written before
	// this field existed decode with an empty Prompt; old lines are never rewritten.
	Prompt string `json:"prompt,omitempty"`
	Text   string `json:"text"`
	// Provenance (E2, daily/21) carries the same birth-context dimensions as the
	// live extraction input and the evidence stamping: system, space, workspace
	// and session class. Optional and omitempty: archive rows written before E2
	// have no block and decode with a nil pointer; replay only needs Key/Chat/Day/Text.
	Provenance *schema.Provenance `json:"provenance,omitempty"`
}

// MonthlyRawArchive appends historical raw answers to history/raw/YYYY-MM.jsonl.gz.
// Each Append writes a fresh, fully flushed gzip member at the file tail; gzip readers
// (Go's gzip.Reader with default multistream, and standard gzip tools) read the
// concatenated members transparently. This gives O(1) append without rewriting a whole
// month and avoids tens of thousands of small raw files for the history era.
type MonthlyRawArchive struct {
	dir string
	mu  sync.Mutex
}

// NewMonthlyRawArchive roots the archive under <historyRoot>/raw.
func NewMonthlyRawArchive(historyRoot string) (*MonthlyRawArchive, error) {
	dir := filepath.Join(historyRoot, "raw")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &MonthlyRawArchive{dir: dir}, nil
}

// Dir returns the archive directory.
func (a *MonthlyRawArchive) Dir() string { return a.dir }

func (a *MonthlyRawArchive) path(month string) (string, error) {
	if !validMonth(month) {
		return "", ErrBadMonth
	}
	return filepath.Join(a.dir, month+".jsonl.gz"), nil
}

// Append packs one entry into the month's gzip archive as a new member.
func (a *MonthlyRawArchive) Append(month string, e RawEntry) error {
	p, err := a.path(month)
	if err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	var line bytes.Buffer
	enc := json.NewEncoder(&line)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(e); err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	gz := gzip.NewWriter(f)
	if _, err := gz.Write(line.Bytes()); err != nil {
		_ = gz.Close()
		_ = f.Close()
		return err
	}
	// Closing the member flushes its trailer; the next append starts a new member.
	if err := gz.Close(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// StreamMonth reads every entry of one month across all concatenated gzip members. A
// missing month is not an error.
func (a *MonthlyRawArchive) StreamMonth(month string, fn func(RawEntry) error) error {
	p, err := a.path(month)
	if err != nil {
		return err
	}
	f, err := os.Open(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("open raw archive %s: %w", month, err)
	}
	defer gz.Close()
	br := bufio.NewReaderSize(gz, 256*1024)
	for {
		line, err := readLineBounded(br)
		// Process a final newline-less record before treating io.EOF as end-of-stream.
		if len(line) > 0 {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 {
				var e RawEntry
				if err := json.Unmarshal(trimmed, &e); err != nil {
					return fmt.Errorf("decode raw archive %s line: %w", month, err)
				}
				if fnErr := fn(e); fnErr != nil {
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

// Months returns the sorted list of months that have an archive file.
func (a *MonthlyRawArchive) Months() ([]string, error) {
	matches, err := filepath.Glob(filepath.Join(a.dir, "[0-9][0-9][0-9][0-9]-[0-9][0-9].jsonl.gz"))
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		base := filepath.Base(m)
		out = append(out, strings.TrimSuffix(base, ".jsonl.gz"))
	}
	sort.Strings(out)
	return out, nil
}

// CountMonth returns the number of packed entries in one month.
func (a *MonthlyRawArchive) CountMonth(month string) (int, error) {
	n := 0
	err := a.StreamMonth(month, func(RawEntry) error { n++; return nil })
	return n, err
}
