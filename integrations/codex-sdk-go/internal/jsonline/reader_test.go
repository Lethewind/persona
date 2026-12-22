package jsonline

import (
	"bytes"
	"errors"
	"io"
	"os"
	"testing"
)

func TestReaderBasicLinesAndOffsets(t *testing.T) {
	data := []byte("alpha\nbeta\ngamma\n")
	r := New(bytes.NewReader(data))

	want := []string{"alpha", "beta", "gamma"}
	offs := []int64{0, 6, 11}
	for i, w := range want {
		line, err := r.Next()
		if err != nil {
			t.Fatalf("Next %d: %v", i, err)
		}
		if string(line) != w {
			t.Fatalf("line %d = %q, want %q", i, line, w)
		}
		if got := r.LastStart(); got != offs[i] {
			t.Fatalf("last start %d = %d, want %d", i, got, offs[i])
		}
		if got := r.Offset(); got != offs[i]+int64(len(w))+1 {
			t.Fatalf("offset after %d = %d, want %d", i, got, offs[i]+int64(len(w))+1)
		}
	}
	if _, err := r.Next(); !errors.Is(err, io.EOF) {
		t.Fatalf("final Next err = %v, want EOF", err)
	}
}

func TestReaderCRLF(t *testing.T) {
	r := New(bytes.NewReader([]byte("a\r\nb\r\n")))
	l1, err := r.Next()
	if err != nil || string(l1) != "a" {
		t.Fatalf("l1=%q err=%v", l1, err)
	}
	l2, err := r.Next()
	if err != nil || string(l2) != "b" {
		t.Fatalf("l2=%q err=%v", l2, err)
	}
}

func TestReaderPartialLineHeldAndResumed(t *testing.T) {
	// A growing file: first flush ends mid-line, then the writer appends the
	// rest and closes.
	dir := t.TempDir()
	path := dir + "/rollout.jsonl"
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("first\nsec"); err != nil {
		t.Fatal(err)
	}
	_ = f.Sync()

	r, err := NewAt(seekFile(t, path), 0)
	if err != nil {
		t.Fatal(err)
	}
	line, err := r.Next()
	if err != nil || string(line) != "first" {
		t.Fatalf("first line=%q err=%v", line, err)
	}
	// "sec" has no newline yet: Next must report ErrPartialLine.
	if _, err := r.Next(); !errors.Is(err, ErrPartialLine) {
		t.Fatalf("partial err = %v, want ErrPartialLine", err)
	}
	if got := string(r.Partial()); got != "sec" {
		t.Fatalf("partial = %q, want sec", got)
	}
	if r.Offset() != int64(len("first\n")) {
		t.Fatalf("offset parked at %d, want %d", r.Offset(), len("first\n"))
	}

	// Writer flushes the remainder.
	if _, err := f.WriteString("ond\nthird\n"); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	line, err = r.Next()
	if err != nil || string(line) != "second" {
		t.Fatalf("resumed line=%q err=%v", line, err)
	}
	line, err = r.Next()
	if err != nil || string(line) != "third" {
		t.Fatalf("third line=%q err=%v", line, err)
	}
	if _, err := r.Next(); !errors.Is(err, io.EOF) {
		t.Fatalf("eof err = %v", err)
	}
}

// seekFile opens path as an io.ReadSeeker for NewAt.
func seekFile(t *testing.T, path string) *os.File {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func TestReaderNextFinalAcceptsNoTrailingNewline(t *testing.T) {
	r := New(bytes.NewReader([]byte("a\nb")))
	l, err := r.NextFinal()
	if err != nil || string(l) != "a" {
		t.Fatalf("l1=%q err=%v", l, err)
	}
	l, err = r.NextFinal()
	if err != nil || string(l) != "b" {
		t.Fatalf("l2=%q err=%v", l, err)
	}
	if _, err := r.NextFinal(); !errors.Is(err, io.EOF) {
		t.Fatalf("err=%v want EOF", err)
	}
}

func TestReaderLargeLineSpansChunks(t *testing.T) {
	// Force many internal fills with a line larger than the initial buffer.
	big := bytes.Repeat([]byte("x"), 300000)
	data := append(append([]byte("head\n"), big...), '\n')
	data = append(data, []byte("tail\n")...)
	r := New(bytes.NewReader(data))

	l, err := r.Next()
	if err != nil || string(l) != "head" {
		t.Fatalf("head=%q err=%v", l, err)
	}
	l, err = r.Next()
	if err != nil || len(l) != len(big) || !bytes.Equal(l, big) {
		t.Fatalf("big line len=%d err=%v", len(l), err)
	}
	l, err = r.Next()
	if err != nil || string(l) != "tail" {
		t.Fatalf("tail=%q err=%v", l, err)
	}
}

func TestReaderNewAtSeeksCursor(t *testing.T) {
	data := []byte("aaaa\nbbbb\ncccc\n")
	rs := bytes.NewReader(data)
	r, err := NewAt(rs, 5) // start of bbbb
	if err != nil {
		t.Fatal(err)
	}
	l, err := r.Next()
	if err != nil || string(l) != "bbbb" {
		t.Fatalf("at 5: %q %v", l, err)
	}
}

func TestReaderEmpty(t *testing.T) {
	r := New(bytes.NewReader(nil))
	if _, err := r.Next(); !errors.Is(err, io.EOF) {
		t.Fatalf("empty err=%v", err)
	}
}

func TestReaderObservesAppendsAfterCleanEOF(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/tail.jsonl"
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })

	r, err := NewAt(seekFile(t, path), 0)
	if err != nil {
		t.Fatal(err)
	}

	// Catch up on an empty file (clean EOF at offset 0).
	if _, err := r.Next(); !errors.Is(err, io.EOF) {
		t.Fatalf("initial empty Next err = %v, want io.EOF", err)
	}

	// Writer appends a complete line, reader consumes it and catches up to clean EOF again.
	if _, err := f.WriteString("first\n"); err != nil {
		t.Fatal(err)
	}
	line, err := r.Next()
	if err != nil || string(line) != "first" {
		t.Fatalf("after first append: line=%q err=%v", line, err)
	}
	if _, err := r.Next(); !errors.Is(err, io.EOF) {
		t.Fatalf("post-first EOF err = %v, want io.EOF", err)
	}

	// Writer appends a second complete line and a partial line after clean EOF.
	if _, err := f.WriteString("second\npart"); err != nil {
		t.Fatal(err)
	}
	line, err = r.Next()
	if err != nil || string(line) != "second" {
		t.Fatalf("after second append: line=%q err=%v", line, err)
	}
	if got := r.LastStart(); got != int64(len("first\n")) {
		t.Fatalf("second LastStart = %d, want %d", got, len("first\n"))
	}
	if _, err := r.Next(); !errors.Is(err, ErrPartialLine) {
		t.Fatalf("partial after second append err = %v, want ErrPartialLine", err)
	}

	// Complete the partial line and verify clean EOF still stops without spinning.
	if _, err := f.WriteString("ial\n"); err != nil {
		t.Fatal(err)
	}
	line, err = r.Next()
	if err != nil || string(line) != "partial" {
		t.Fatalf("completed partial: line=%q err=%v", line, err)
	}
	if _, err := r.Next(); !errors.Is(err, io.EOF) {
		t.Fatalf("final EOF err = %v, want io.EOF", err)
	}
}
