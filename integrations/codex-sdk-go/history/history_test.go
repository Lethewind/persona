package history

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/integrations/codex-sdk-go/internal/jsonline"
)

func TestReadEntriesRealShape(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "history.jsonl")
	content := `{"session_id":"11111111-1111-4111-8111-111111111111","text":"first prompt","ts":1780043779}
{"session_id":"11111111-1111-4111-8111-111111111111","text":"second prompt","ts":1780043800}
{"session_id":"22222222-2222-4222-8222-222222222222","text":"other session","ts":1780043900}
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	entries, err := ReadEntries(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 {
		t.Fatalf("entries = %d", len(entries))
	}
	if entries[0].Text != "first prompt" || entries[0].TS != 1780043779 || entries[0].Time.Unix() != 1780043779 {
		t.Fatalf("entry0 = %+v", entries[0])
	}
	groups := EntriesBySession(entries)
	if len(groups["11111111-1111-4111-8111-111111111111"]) != 2 {
		t.Fatalf("grouping = %+v", groups)
	}
}

func TestEntryAcceptsStringTimestamp(t *testing.T) {
	path := filepath.Join(t.TempDir(), "h.jsonl")
	if err := os.WriteFile(path, []byte(`{"session_id":"s","text":"x","ts":"2026-01-01T00:00:00Z"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	entries, err := ReadEntries(path)
	if err != nil {
		t.Fatal(err)
	}
	if entries[0].TS != 1767225600 {
		t.Fatalf("string ts -> %d", entries[0].TS)
	}
}

func TestThreadIndex(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session_index.jsonl")
	content := `{"id":"019f3a90-7e5b-7dd0-8fcb-760078adc38f","thread_name":"Title A","updated_at":"2026-07-07T03:13:14.919176582Z"}
{"id":"019f3b34-9e9e-7eb0-a4a7-82cc76fb0a70","thread_name":"Title B","updated_at":"2026-07-07T06:12:57.558742971Z"}`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	rows, err := ReadThreadIndex(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].ThreadName != "Title A" || rows[0].UpdatedAt.Year() != 2026 {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestIncrementalHistoryCursorAndPartial(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.jsonl")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	r, err := NewReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	_, _ = f.WriteString(`{"session_id":"s","text":"a","ts":1}` + "\n")
	e, err := r.NextEntry()
	if err != nil || e.Text != "a" {
		t.Fatalf("e=%+v err=%v", e, err)
	}
	_, _ = f.WriteString(`{"session_id":"s","text":"par`)
	if _, err := r.NextEntry(); !errors.Is(err, jsonline.ErrPartialLine) {
		t.Fatalf("partial err = %v", err)
	}
	off := r.Offset()
	_, _ = f.WriteString(`tial","ts":2}` + "\n")
	e, err = r.NextEntry()
	if err != nil || e.Text != "partial" {
		t.Fatalf("completed e=%+v err=%v", e, err)
	}
	if off != int64(len(`{"session_id":"s","text":"a","ts":1}`)+1) {
		t.Fatalf("parked offset %d", off)
	}
	if _, err := r.NextEntry(); !errors.Is(err, io.EOF) {
		t.Fatalf("eof=%v", err)
	}
}

func TestReadEntriesSkipsBlankAndMalformedLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.jsonl")
	content := "\n   \r\n" +
		`{"session_id":"s1","text":"first","ts":1780043779}` + "\n" +
		"\t \n" +
		`{corrupt json line` + "\n" +
		`{"session_id":"s2","text":"second","ts":1780043800}` + "\n" +
		`{"session_id":"s3","text":"half-written`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	entries, err := ReadEntries(path)
	if err != nil {
		t.Fatalf("ReadEntries err = %v, want nil", err)
	}
	if len(entries) != 2 || entries[0].SessionID != "s1" || entries[0].Text != "first" ||
		entries[1].SessionID != "s2" || entries[1].Text != "second" {
		t.Fatalf("entries = %+v, want [s1/first, s2/second]", entries)
	}
}

func TestReadThreadIndexSkipsBlankAndMalformedLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session_index.jsonl")
	content := "\n" +
		`{"id":"id-1","thread_name":"Title A","updated_at":"2026-07-07T03:13:14Z"}` + "\n" +
		"   \n" +
		`not-json` + "\n" +
		`{"id":"id-2","thread_name":"Title B","updated_at":"2026-07-07T06:12:57Z"}` + "\n" +
		`{"id":"id-3","thread_name":"partial`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	rows, err := ReadThreadIndex(path)
	if err != nil {
		t.Fatalf("ReadThreadIndex err = %v, want nil", err)
	}
	if len(rows) != 2 || rows[0].ID != "id-1" || rows[0].ThreadName != "Title A" ||
		rows[1].ID != "id-2" || rows[1].ThreadName != "Title B" {
		t.Fatalf("rows = %+v, want [id-1/Title A, id-2/Title B]", rows)
	}
}

func TestIncrementalReaderSkipsBlankLines(t *testing.T) {
	dir := t.TempDir()

	hPath := filepath.Join(dir, "history.jsonl")
	hContent := "\n  \r\n" +
		`{"session_id":"s1","text":"one","ts":1}` + "\n" +
		"\n" +
		`{"session_id":"s2","text":"two","ts":2}` + "\n" +
		"\n" +
		`{"session_id":"s3","text":"partial`
	if err := os.WriteFile(hPath, []byte(hContent), 0o644); err != nil {
		t.Fatal(err)
	}
	hr, err := NewReader(hPath)
	if err != nil {
		t.Fatal(err)
	}
	defer hr.Close()

	e1, err := hr.NextEntry()
	if err != nil || e1.Text != "one" {
		t.Fatalf("e1 = %+v, err = %v", e1, err)
	}
	e2, err := hr.NextEntry()
	if err != nil || e2.Text != "two" {
		t.Fatalf("e2 = %+v, err = %v", e2, err)
	}
	if _, err := hr.NextEntry(); !errors.Is(err, jsonline.ErrPartialLine) {
		t.Fatalf("trailing partial err = %v, want ErrPartialLine", err)
	}

	idxPath := filepath.Join(dir, "session_index.jsonl")
	idxContent := "\n\t\n" +
		`{"id":"t1","thread_name":"One","updated_at":"2026-07-07T03:13:14Z"}` + "\n" +
		"   \n" +
		`{"id":"t2","thread_name":"Two","updated_at":"2026-07-07T03:14:14Z"}` + "\n" +
		"\n"
	if err := os.WriteFile(idxPath, []byte(idxContent), 0o644); err != nil {
		t.Fatal(err)
	}
	tr, err := NewReader(idxPath)
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()

	t1, err := tr.NextThread()
	if err != nil || t1.ThreadName != "One" {
		t.Fatalf("t1 = %+v, err = %v", t1, err)
	}
	t2, err := tr.NextThread()
	if err != nil || t2.ThreadName != "Two" {
		t.Fatalf("t2 = %+v, err = %v", t2, err)
	}
	if _, err := tr.NextThread(); !errors.Is(err, io.EOF) {
		t.Fatalf("eof = %v, want io.EOF", err)
	}
}
