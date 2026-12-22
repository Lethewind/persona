package history

import (
	"compress/gzip"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// A final JSONL record without a trailing newline is returned by
// ReadBytes together with io.EOF and must still be streamed (the old loop returned on
// EOF before processing the data and silently dropped the last line).
func TestAppendOnlyLogLastLineWithoutNewline(t *testing.T) {
	p := filepath.Join(t.TempDir(), "log.jsonl")
	content := "{\"id\":\"v1\"}\n{\"id\":\"v2\"}" // last line has no '\n'
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	l := NewAppendOnlyLog(p)
	var ids []string
	if err := l.Stream(func(line []byte) error {
		var rec struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(line, &rec); err != nil {
			return err
		}
		ids = append(ids, rec.ID)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(ids) != 2 || ids[0] != "v1" || ids[1] != "v2" {
		t.Fatalf("newline-less final line was dropped: ids=%v", ids)
	}
	if n, err := l.Count(); err != nil || n != 2 {
		t.Fatalf("Count = %d err=%v, want 2", n, err)
	}
}

// The same last-line handling applies to JSONL decoded out of a monthly gzip archive.
func TestMonthlyRawArchiveLastLineWithoutNewline(t *testing.T) {
	root := t.TempDir()
	rawDir := filepath.Join(root, "raw")
	if err := os.MkdirAll(rawDir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(rawDir, "2025-06.jsonl.gz")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	if _, err := gz.Write([]byte(`{"key":"r1","day":"2025-06-01","text":"one"}` + "\n")); err != nil {
		t.Fatal(err)
	}
	// Final record lacks the trailing newline.
	if _, err := gz.Write([]byte(`{"key":"r2","day":"2025-06-02","text":"two"}`)); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	a, err := NewMonthlyRawArchive(root)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	if err := a.StreamMonth("2025-06", func(e RawEntry) error {
		keys = append(keys, e.Key)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(keys) != 2 || keys[0] != "r1" || keys[1] != "r2" {
		t.Fatalf("raw archive newline-less last entry dropped: keys=%v", keys)
	}
}

// The YYYY-MM month key must reject impossible months (2025-13, 2025-00).
func TestValidMonthStrict(t *testing.T) {
	for _, ok := range []string{"2025-01", "2025-12", "2000-06", "1999-01"} {
		if !validMonth(ok) {
			t.Errorf("validMonth(%q) = false, want true", ok)
		}
	}
	for _, bad := range []string{"2025-13", "2025-00", "2025-1", "25-01", "2025/01", "2025-06-01", "", "abcd-ef"} {
		if validMonth(bad) {
			t.Errorf("validMonth(%q) = true, want false", bad)
		}
	}

	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DayFPLog("2025-13"); err != ErrBadMonth {
		t.Errorf("DayFPLog(2025-13) err=%v, want ErrBadMonth", err)
	}
	a, err := s.RawArchive()
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Append("2025-00", RawEntry{Key: "x"}); err != ErrBadMonth {
		t.Errorf("RawArchive.Append(2025-00) err=%v, want ErrBadMonth", err)
	}
	l, err := s.DigestKeys()
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Append(DigestKeyRecord{Key: "x", Day: "2025-13-01"}); err != ErrBadMonth {
		t.Errorf("DigestKeyLog.Append(day 2025-13-01) err=%v, want ErrBadMonth", err)
	}
}
