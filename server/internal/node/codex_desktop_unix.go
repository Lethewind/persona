//go:build !windows

package node

import (
	"context"
	"net"
	"os/exec"
	"path/filepath"

	cdx "github.com/nwverse/persona/server/internal/agentexec/codex/codexdesktop"
)

// The Codex App's bus on macOS/Linux: a socket in its Codex home. The
// availability predicates delegate to the engine's single implementation; the
// package vars below stay node-owned because white-box tests reassign them.

func codexDesktopSocket(home string) string { return filepath.Join(home, "ipc", "ipc.sock") }

var codexDesktopQueueCLI = unixCodexDesktopQueueCLI

// codexDesktopBusAvailable requires a listener on the legacy desktop bus, not just the socket file an App update or
// exit can leave behind. A list pass probes once per home. Connecting and closing sends no bus request and changes
// no conversation.
func codexDesktopBusAvailable(home string) bool { return cdx.CodexDesktopBusAvailable(home) }

// codexDesktopAvailable reports whether Persona can deliver messages to a Codex App chat in home, either over the
// legacy follower bus or through the bundled CLI's native thread queue.
func codexDesktopAvailable(home string) bool { return cdx.CodexDesktopAvailable(home) }

func dialCodexDesktopBus(ctx context.Context, home string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "unix", codexDesktopSocket(home))
}

// openCodexThread asks the App to open a thread (it comes to the front, showing it). A variable for tests.
var openCodexThread = func(thread string) error {
	return exec.Command("open", "codex://threads/"+thread).Run()
}
