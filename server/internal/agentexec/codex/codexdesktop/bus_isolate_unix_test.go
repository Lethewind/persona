//go:build !windows

package codexdesktop

import "testing"

// isolateCodexBus is a no-op on Unix-like systems. The Codex desktop bus is a
// private Unix socket under each test's temp home (<home>/ipc/ipc.sock), which
// t.TempDir guarantees does not exist, so the probe cannot reach a real App and
// there is no process-wide pipe name to redirect.
func isolateCodexBus(t *testing.T) {
	t.Helper()
}
