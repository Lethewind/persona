package herdr

import (
	"context"
	"errors"
)

// Herdr's server is not started on Windows: the node keeps reporting it missing,
// as before. The Unix launcher (systemd/detached process/flock) is excluded on
// Windows; these are the matching platform stubs.

// ErrUnsupportedWindows is the fixed launch failure on Windows.
var ErrUnsupportedWindows = errors.New("starting herdr is not supported on Windows")

// LaunchServer reports that starting the classic Herdr server is unsupported.
func LaunchServer(context.Context, string, string) (<-chan error, error) {
	return nil, ErrUnsupportedWindows
}

// LaunchServerWith is LaunchServer with injected ops; the ops are unused.
func LaunchServerWith(context.Context, string, string, LauncherOps) (<-chan error, error) {
	return nil, ErrUnsupportedWindows
}

// LockDir is a no-op on Windows (the Unix flock guard has no counterpart here).
func LockDir(string) (func(), error) { return func() {}, nil }

// PaneShell is empty on Windows: Herdr does not read HERDR_AGENT there.
var PaneShell = func() string { return "" }

// RestoreShells is replaced by the node's PowerShell-aware resolver; the default
// here mirrors the Unix shape for tests that build the package on Windows.
var RestoreShells = func(string) []string { return nil }
