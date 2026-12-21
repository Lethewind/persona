//go:build !windows

package node

import (
	"context"
	"sync"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/herdr"
)

// The systemd unit parsing/launch, detached process/log opening, flock and
// account-shell resolution moved to agentexec/termhost/herdr/launcher_unix.go.
// These thin seams keep the node's historical names, the replaceable test ops
// and the shell variables other node files resolve through.

func launchHerdrServer(ctx context.Context, bin, sock string) (<-chan error, error) {
	return herdr.LaunchServer(ctx, bin, sock)
}

type herdrLauncherOps = herdr.LauncherOps

var herdrOps = herdr.DefaultLauncherOps()

func launchHerdrServerWith(ctx context.Context, bin, sock string, ops herdrLauncherOps) (<-chan error, error) {
	return herdr.LaunchServerWith(ctx, bin, sock, ops)
}

func lockHerdrDir(dir string) (func(), error) { return herdr.LockDir(dir) }

// systemdUserManagerAvailable is also used by the agent-scope probe outside the
// Herdr cluster, so the node keeps its name as a delegate.
func systemdUserManagerAvailable() bool { return herdr.SystemdUserManagerAvailable() }

// userShell is the login shell; panes.go and the live tests resolve it too.
func userShell() string { return herdr.UserShell() }

// herdrPaneShell is the login shell Herdr inherited from the node. A var for
// tests; the once-value keeps the account lookup cached.
var herdrPaneShell = sync.OnceValue(userShell)

// herdrRestoreShells are the shells that read a resume_argv after Herdr restarts.
var herdrRestoreShells = func(string) []string { return []string{herdrPaneShell()} }
