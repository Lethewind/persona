package jsonline

import (
	"bytes"
	"errors"
	"io"
	"math/rand/v2"
	"testing"
)

func oracleIndexNewline(b []byte, from int) int {
	for i := from; i < len(b); i++ {
		if b[i] == '\n' {
			return i
		}
	}
	return -1
}

// oracleNext is Reader.Next with a byte-by-byte newline scan.
func oracleNext(r *Reader) ([]byte, error) {
	refilled := false
	for {
		if i := oracleIndexNewline(r.buf, r.off); i >= 0 {
			start := r.base + int64(r.off)
			line := r.buf[r.off:i]
			if n := len(line); n > 0 && line[n-1] == '\r' {
				line = line[:n-1]
			}
			r.off = i + 1
			r.lastStart = start
			return line, nil
		}
		if r.err != nil {
			err := r.err
			r.err = nil
			return nil, err
		}
		if r.eof {
			if refilled {
				if r.off >= len(r.buf) {
					return nil, io.EOF
				}
				return nil, ErrPartialLine
			}
			refilled = true
			if err := r.fill(); err != nil {
				return nil, err
			}
			continue
		}
		if err := r.fill(); err != nil {
			return nil, err
		}
		if r.eof {
			refilled = true
		}
	}
}

// chunkedReader returns data in chunks of the given sizes. A zero size is an
// end of file that later data follows, as in a file that is still growing.
type chunkedReader struct {
	data  []byte
	sizes []int
}

func (c *chunkedReader) Read(p []byte) (int, error) {
	if len(c.sizes) == 0 || len(c.data) == 0 {
		return 0, io.EOF
	}
	if c.sizes[0] == 0 {
		c.sizes = c.sizes[1:]
		return 0, io.EOF
	}
	n := copy(p, c.data[:min(c.sizes[0], len(c.data))])
	c.data = c.data[n:]
	c.sizes[0] -= n
	if c.sizes[0] == 0 {
		c.sizes = c.sizes[1:]
	}
	return n, nil
}

// requireSameLines drives both scans over the same chunks and compares every
// result together with the cursor state. It returns the number of lines.
func requireSameLines(t *testing.T, data []byte, sizes []int) int {
	t.Helper()
	got := New(&chunkedReader{data: data, sizes: append([]int(nil), sizes...)})
	want := New(&chunkedReader{data: data, sizes: append([]int(nil), sizes...)})
	lines, ends := 0, 0
	for ends <= len(sizes) {
		gotLine, gotErr := got.Next()
		wantLine, wantErr := oracleNext(want)
		if !bytes.Equal(gotLine, wantLine) || (gotLine == nil) != (wantLine == nil) || gotErr != wantErr {
			t.Fatalf("line %d = %.80q, %v; want %.80q, %v", lines, gotLine, gotErr, wantLine, wantErr)
		}
		if got.Offset() != want.Offset() || got.LastStart() != want.LastStart() || !bytes.Equal(got.Partial(), want.Partial()) {
			t.Fatalf("after line %d: offset %d start %d partial %.80q; want %d %d %.80q", lines,
				got.Offset(), got.LastStart(), got.Partial(), want.Offset(), want.LastStart(), want.Partial())
		}
		switch {
		case gotErr == nil:
			lines++
		case errors.Is(gotErr, io.EOF), errors.Is(gotErr, ErrPartialLine):
			ends++
		default:
			t.Fatal(gotErr)
		}
	}
	return lines
}

func TestNextNewlinePositions(t *testing.T) {
	// Every newline position around the word and vector sizes a fast scan uses,
	// behind a first line that shifts where the scan starts.
	for first := range 9 {
		for n := range 130 {
			data := bytes.Repeat([]byte{'x'}, first)
			data = append(data, '\n')
			data = append(data, bytes.Repeat([]byte{0x8a}, n)...)
			data = append(data, "\n\x0b\r\n"...)
			if lines := requireSameLines(t, data, []int{len(data)}); lines != 3 {
				t.Fatalf("first %d, second %d: %d lines, want 3", first, n, lines)
			}
		}
	}
}

func TestNextNewlineRandomChunks(t *testing.T) {
	alphabet := []byte{'\n', '\n', '\r', 0x0b, 0x8a, 0x00, 0xff, 'a', 'b', 'c', 'd', 'e'}
	r := rand.New(rand.NewPCG(7, 11))
	total := 0
	for range 2000 {
		data := make([]byte, r.IntN(400))
		for i := range data {
			data[i] = alphabet[r.IntN(len(alphabet))]
		}
		var sizes []int
		for left := len(data); left > 0; {
			n := min(r.IntN(60), left)
			sizes = append(sizes, n)
			left -= n
		}
		total += requireSameLines(t, data, sizes)
	}
	if total < 10000 {
		t.Fatalf("only %d lines compared", total)
	}
}

func TestNextNewlineLongLines(t *testing.T) {
	var data []byte
	for _, n := range []int{defaultChunk - 1, defaultChunk, 1, 3 * defaultChunk, 0, defaultChunk + 1} {
		data = append(data, bytes.Repeat([]byte{'x'}, n)...)
		data = append(data, '\r', '\n')
	}
	data = append(data, "tail"...)
	for _, sizes := range [][]int{{len(data)}, {defaultChunk, 0, 1, len(data)}, {5, 2 * defaultChunk, 0, len(data)}} {
		if lines := requireSameLines(t, data, sizes); lines != 6 {
			t.Fatalf("chunks %v: %d lines, want 6", sizes, lines)
		}
	}
}
