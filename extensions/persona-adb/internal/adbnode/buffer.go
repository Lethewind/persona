package adbnode

import "strings"

// boundedBuffer captures command output up to Limit bytes; writes beyond the
// limit are discarded but Truncated is set. It is safe for single-writer use
// (exec writes stdout/stderr to distinct buffers).
type boundedBuffer struct {
	buf       strings.Builder
	Limit     int
	written   int
	Truncated bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if b.Limit <= 0 {
		b.Limit = DefaultMaxOutputBytes
	}
	remaining := b.Limit - b.written
	if remaining > 0 {
		if n <= remaining {
			b.buf.Write(p)
		} else {
			b.buf.Write(p[:remaining])
			b.Truncated = true
		}
	} else {
		b.Truncated = true
	}
	b.written += n
	return n, nil
}

func (b *boundedBuffer) String() string {
	return b.buf.String()
}
