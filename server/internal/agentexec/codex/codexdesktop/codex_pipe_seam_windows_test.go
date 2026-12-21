//go:build windows

package codexdesktop

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tailscale/go-winio"

	"github.com/nwverse/persona/server/internal/agentexec/codex/appdb"
)

// TestCodexPipeSeamsResolveAtCallTime proves the engine's Windows availability
// and dial paths read the overridable PipeName/PipeUp seams at call time. The
// node bridge points these at its own test-redirectable vars; a package-level
// capture of the default name would keep reaching the real App pipe.
func TestCodexPipeSeamsResolveAtCallTime(t *testing.T) {
	oldName, oldUp := CodexPipeName, CodexPipeUp
	t.Cleanup(func() { CodexPipeName, CodexPipeUp = oldName, oldUp })

	const redirected = `\\.\pipe\persona-cdx-seam-redirect`
	var probed string
	CodexPipeName = func() string { return redirected }
	CodexPipeUp = func(name string) bool { probed = name; return true }

	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, appdb.GlobalStateJSONName), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if !CodexDesktopBusAvailable(home) {
		t.Fatal("bus unavailable for the redirected, up pipe with App state")
	}
	if probed != redirected {
		t.Fatalf("PipeUp probed %q, want redirected %q", probed, redirected)
	}

	CodexPipeUp = func(string) bool { return false }
	if CodexDesktopBusAvailable(home) {
		t.Fatal("bus available while the redirected pipe is down")
	}
}

// TestCodexPipeDialUsesRedirectedName proves dialCodexDesktopBus connects to the
// call-time PipeName rather than the compiled-in default. It uses a real fake
// listener and channel handoff, with no polling or sleep.
func TestCodexPipeDialUsesRedirectedName(t *testing.T) {
	oldName := CodexPipeName
	t.Cleanup(func() { CodexPipeName = oldName })

	name := fmt.Sprintf(`\\.\pipe\persona-cdx-seam-dial-%d`, os.Getpid())
	listener, err := winio.ListenPipe(name, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	CodexPipeName = func() string { return name }

	accepted := make(chan struct{}, 1)
	go func() {
		conn, err := listener.Accept()
		if err == nil {
			_ = conn.Close()
			accepted <- struct{}{}
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := dialCodexDesktopBus(ctx, "")
	if err != nil {
		t.Fatalf("dial redirected pipe: %v", err)
	}
	defer conn.Close()
	select {
	case <-accepted:
	case <-ctx.Done():
		t.Fatal("the fake listener never accepted the redirected dial")
	}
}
