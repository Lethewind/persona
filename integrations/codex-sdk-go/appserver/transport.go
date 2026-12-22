package appserver

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
)

// defaultMaxFrameBytes bounds a single inbound line. App-server frames can
// carry large tool outputs; 64 MiB matches the sibling runtime SDK.
const defaultMaxFrameBytes = 64 * 1024 * 1024

// Transport is a line-delimited JSON-RPC byte channel. It is io.Closer-safe
// for concurrent use: writes are serialized. The default implementation is
// StdioTransport over a subprocess's stdin/stdout.
type Transport interface {
	ReadFrame() ([]byte, error)
	WriteFrame(line []byte) error
	Close() error
}

// MaxFrameConfigurer is an optional Transport capability: the client applies
// WithMaxFrameBytes through SetMaxFrameBytes during construction, before the
// read loop starts.
type MaxFrameConfigurer interface {
	SetMaxFrameBytes(n int)
}

// stdioTransport reads newline-delimited JSON from r and writes lines to w.
type stdioTransport struct {
	r       *bufio.Reader
	w       io.Writer
	maxLine int
	writeMu sync.Mutex
}

// NewStdioTransport wraps stdout/stdin-style streams. Typically pass
// cmd.StdoutPipe() as r and cmd.Stdin as w.
func NewStdioTransport(r io.Reader, w io.Writer) Transport {
	return &stdioTransport{
		r:       bufio.NewReaderSize(r, 64*1024),
		w:       w,
		maxLine: defaultMaxFrameBytes,
	}
}

// SetMaxFrameBytes overrides the inbound/outbound line limit. It must be
// called before ReadFrame/WriteFrame traffic starts (NewClient does this from
// WithMaxFrameBytes during construction).
func (t *stdioTransport) SetMaxFrameBytes(n int) {
	if n > 0 {
		t.maxLine = n
	}
}

// ReadFrame returns one trimmed JSON line. Blank lines are skipped. A line
// exceeding the limit returns an error.
func (t *stdioTransport) ReadFrame() ([]byte, error) {
	for {
		line, err := readLineLimited(t.r, t.maxLine)
		if err != nil {
			return nil, err
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		return trimmed, nil
	}
}

// frameTooLargeError reports a frame exceeding the configured byte limit.
// Outbound frame-limit rejections happen before any bytes reach the underlying
// writer, so the connection remains healthy.
type frameTooLargeError struct {
	limit int
}

func (e frameTooLargeError) Error() string {
	return fmt.Sprintf("appserver: frame exceeds %d bytes", e.limit)
}

// WriteFrame appends a newline and writes the frame atomically under the write
// lock.
func (t *stdioTransport) WriteFrame(line []byte) error {
	if len(line) > t.maxLine {
		return frameTooLargeError{limit: t.maxLine}
	}
	data := append(append([]byte(nil), line...), '\n')
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	n, err := t.w.Write(data)
	if err != nil {
		return err
	}
	if n != len(data) {
		return io.ErrShortWrite
	}
	return nil
}

// Close is a no-op for an in-memory/stream transport whose owners close the
// underlying files. Process-backed transports should close stdin/process
// separately.
func (t *stdioTransport) Close() error { return nil }

func readLineLimited(r *bufio.Reader, limit int) ([]byte, error) {
	var buf []byte
	for {
		frag, err := r.ReadSlice('\n')
		if len(buf)+len(frag) > limit {
			return nil, frameTooLargeError{limit: limit}
		}
		buf = append(buf, frag...)
		if err == nil {
			return buf, nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(err, io.EOF) && len(buf) > 0 {
			return buf, nil
		}
		return nil, err
	}
}

// encodeFrame marshals v as one JSON line.
func encodeFrame(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return b, nil
}
