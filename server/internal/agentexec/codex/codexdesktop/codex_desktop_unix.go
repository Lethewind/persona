//go:build !windows

package codexdesktop

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// The Codex App's bus on macOS: a socket in its Codex home (codex_desktop.go).

func codexDesktopSocket(home string) string { return filepath.Join(home, "ipc", "ipc.sock") }

var CodexDesktopQueueCLI = unixCodexDesktopQueueCLI

// CodexDesktopBusAvailable requires a listener on the legacy desktop bus, not just the socket file an App update or
// exit can leave behind. A list pass probes once per home. Connecting and closing sends no bus request and changes
// no conversation.
func CodexDesktopBusAvailable(home string) bool {
	if home == "" {
		return false
	}
	st, err := os.Stat(codexDesktopSocket(home))
	if err != nil || st.Mode()&os.ModeSocket == 0 {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	conn, err := dialCodexDesktopBus(ctx, home)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// CodexDesktopAvailable reports whether Persona can deliver messages to a Codex App chat in home, either over the
// legacy follower bus or through the bundled macOS CLI's native thread queue (codex_desktop_native_queue.go).
func CodexDesktopAvailable(home string) bool {
	if home == "" {
		return false
	}
	if CodexDesktopBusAvailable(home) {
		return true
	}
	return CodexDesktopQueueCLI(home) != ""
}

func dialCodexDesktopBus(ctx context.Context, home string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "unix", codexDesktopSocket(home))
}

// OpenCodexThread asks the App to open a thread (it comes to the front, showing it). A variable for tests.
var OpenCodexThread = func(thread string) error {
	return exec.Command("open", "codex://threads/"+thread).Run()
}
