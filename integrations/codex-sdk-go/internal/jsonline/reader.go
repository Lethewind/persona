// Package jsonline implements the offset-accurate, half-line-safe line reader
// the Codex-family rollout and history parsers share. It lives under internal
// because it is an implementation detail of the public rollout/history packages.
package jsonline

import (
	"bytes"
	"errors"
	"fmt"
	"io"
)

// ErrPartialLine is returned by Reader.Next when the bytes left in the stream
// are a line without its terminating newline. A writer that is still appending
// (a live rollout) has not finished that line yet; the reader keeps it buffered
// and its Offset stays at the line's first byte.
var ErrPartialLine = errors.New("jsonline: incomplete line without newline")

// defaultChunk is the read granularity. A rollout line can be large (tool
// outputs and image data), but the buffer grows as needed, so this is only the
// initial fill size.
const defaultChunk = 64 * 1024

// maxConsecutiveEmptyReads matches bufio.Reader's bound on (0, nil) reads from
// an underlying io.Reader before reporting io.ErrNoProgress.
const maxConsecutiveEmptyReads = 100

// Reader reads newline-delimited lines while tracking the exact byte offset of
// the next unconsumed line. It tolerates a line split across arbitrary reads:
// a trailing fragment without '\n' is retained until the rest arrives.
//
// The zero value is not usable; use New.
type Reader struct {
	r    io.Reader
	base int64 // absolute offset of buf[0] in the underlying stream
	buf  []byte
	off  int // index of the next unconsumed byte in buf
	eof  bool
	err  error // non-EOF read error deferred until buffered complete lines drain
	// lastStart is the absolute offset of the line returned by the last
	// successful Next/NextFinal call.
	lastStart int64
}

// New returns a Reader over r starting at offset zero. Offset is relative to
// the start of r's stream; callers that reopen a file at a persisted cursor
// should use NewAt with an io.ReadSeeker.
func New(r io.Reader) *Reader {
	return &Reader{r: r}
}

// NewAt returns a Reader over rs positioned at offset. It is the resume entry
// point: offset must be a value previously reported by Offset after a complete
// line.
func NewAt(rs io.ReadSeeker, offset int64) (*Reader, error) {
	if offset < 0 {
		return nil, fmt.Errorf("jsonline: negative offset %d", offset)
	}
	pos, err := rs.Seek(offset, io.SeekStart)
	if err != nil {
		return nil, err
	}
	return &Reader{r: rs, base: pos}, nil
}

// Offset is the absolute byte offset of the next line to read. It only advances
// past a line once that line (including its newline) has been returned, so a
// persisted cursor never skips a half-written line.
func (r *Reader) Offset() int64 { return r.base + int64(r.off) }

// LastStart is the absolute offset of the line most recently returned by
// Next or NextFinal.
func (r *Reader) LastStart() int64 { return r.lastStart }

// Partial returns the bytes of the unterminated line currently buffered, or
// nil when the reader is not parked on a partial line. The returned slice is
// valid until the next call to Next.
func (r *Reader) Partial() []byte {
	if r.off >= len(r.buf) {
		return nil
	}
	return r.buf[r.off:]
}

// Next returns the next complete line with its trailing newline and any
// carriage return removed. At clean end of stream it returns io.EOF. When the
// stream ends on an unterminated fragment (a truncated or still-growing file),
// it returns ErrPartialLine with the fragment retained; Next can be called
// again after more bytes arrive.
func (r *Reader) Next() ([]byte, error) {
	refilled := false
	for {
		if i := bytes.IndexByte(r.buf[r.off:], '\n'); i >= 0 {
			start := r.base + int64(r.off)
			line := r.buf[r.off : r.off+i]
			// Strip a single trailing CR so CRLF files parse like LF files.
			if n := len(line); n > 0 && line[n-1] == '\r' {
				line = line[:n-1]
			}
			r.off += i + 1
			r.lastStart = start
			// Compaction is lazy (in fill): the returned line aliases buf and
			// must stay valid for the caller until the next read.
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
			// Give the underlying reader one more chance: a growing file can
			// have appended bytes since the EOF that ended a previous call,
			// whether parked on a partial fragment or at a clean line boundary.
			// Only one refill per call keeps a permanently-at-EOF reader from
			// spinning.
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

// NextFinal returns the next line, accepting an unterminated final fragment as
// a complete line. It is for one-shot reads of closed files, where a missing
// trailing newline is legal. It returns io.EOF at clean end.
func (r *Reader) NextFinal() ([]byte, error) {
	line, err := r.Next()
	if errors.Is(err, ErrPartialLine) {
		start := r.base + int64(r.off)
		fragment := append([]byte(nil), r.Partial()...)
		if len(fragment) == 0 {
			return nil, io.EOF
		}
		// Consume the fragment so a following call reports EOF.
		r.off = len(r.buf)
		r.lastStart = start
		r.compact()
		if n := len(fragment); n > 0 && fragment[n-1] == '\r' {
			fragment = fragment[:n-1]
		}
		return fragment, nil
	}
	return line, err
}

// fill reads one chunk into the buffer, compacting consumed bytes first.
func (r *Reader) fill() error {
	r.compact()
	if cap(r.buf)-len(r.buf) == 0 {
		grown := make([]byte, len(r.buf), max(len(r.buf)*2, defaultChunk))
		copy(grown, r.buf)
		r.buf = grown
	}
	for range maxConsecutiveEmptyReads {
		n, err := r.r.Read(r.buf[len(r.buf):cap(r.buf)])
		if n < 0 {
			return errors.New("jsonline: reader returned negative count from Read")
		}
		r.buf = r.buf[:len(r.buf)+n]
		if n > 0 {
			r.eof = false
			if err != nil {
				if errors.Is(err, io.EOF) {
					r.eof = true
				} else {
					r.err = err
				}
			}
			return nil
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				r.eof = true
				return nil
			}
			return err
		}
	}
	return io.ErrNoProgress
}

// compact moves unconsumed bytes to the front and re-bases the offset.
func (r *Reader) compact() {
	if r.off == 0 {
		return
	}
	if r.off >= len(r.buf) {
		r.base += int64(len(r.buf))
		r.buf = r.buf[:0]
		r.off = 0
		return
	}
	r.base += int64(r.off)
	r.buf = append(r.buf[:0], r.buf[r.off:]...)
	r.off = 0
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}
