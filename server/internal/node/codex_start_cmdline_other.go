//go:build !windows

package node

import "github.com/nwverse/persona/server/internal/agentexec/codex/codexstart"

// Check the final native command line (a no-op outside Windows); the leaf
// owns the Windows UTF-16/32767 check.
func codexStartCommandLine(argv []string) error { return codexstart.CheckCommandLine(argv) }
