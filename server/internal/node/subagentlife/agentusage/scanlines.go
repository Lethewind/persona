package agentusage

import (
	"io"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexlivetools"
)

// eachLine calls fn for every complete line and returns the bytes those lines take.
func eachLine(r io.Reader, fn func([]byte)) int64 {
	return codexlivetools.ScanLines(r, func(line []byte, _, _ int64) bool { fn(line); return true })
}
