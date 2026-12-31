package subagentlife

import (
	"bytes"
	"io"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexlivetools"
)

// eachLine calls fn for every complete line and returns the bytes those lines take (a partial last line is left
// for the next scan).
func eachLine(r io.Reader, fn func([]byte)) int64 {
	return codexlivetools.ScanLines(r, func(line []byte, _, _ int64) bool { fn(line); return true })
}

// withLineAt calls fn with the line of size bytes at off in r (one ScanLines gave).
func withLineAt(r io.ReaderAt, off, size int64, fn func([]byte)) {
	buf := make([]byte, size)
	if n, err := r.ReadAt(buf, off); int64(n) == size || err == nil {
		fn(bytes.TrimSpace(buf[:n]))
	}
}
