//go:build windows

package codexdesktop

import (
	"fmt"
	"os"
	"sync/atomic"
	"testing"
)

// isolateBusPipeSeq keeps redirected pipe names unique across repeated runs and
// parallel tests in one test binary.
var isolateBusPipeSeq atomic.Int64

// isolateCodexBus points the Windows Codex desktop bus at a named pipe no App or
// test serves and forgets the cached pipe probe, so the send probe fails fast
// and a developer machine running the real Codex App is never dialed. It
// restores the pipe seam and the probe cache in t.Cleanup. This mirrors the
// node suite's useCodexPipe / noFakeCodexBus helper.
func isolateCodexBus(t *testing.T) {
	t.Helper()

	oldName := CodexPipeName
	name := fmt.Sprintf(`\\.\pipe\persona-test-nonexistent-unavailable-%d-%d`, os.Getpid(), isolateBusPipeSeq.Add(1))
	CodexPipeName = func() string { return name }
	// CodexPipeUp is a method value bound to &codexPipeSeen; resetting the
	// zero-value struct at the same address clears its 2s TTL cache.
	codexPipeSeen = PipeProbe{}

	t.Cleanup(func() {
		CodexPipeName = oldName
		codexPipeSeen = PipeProbe{}
	})
}
