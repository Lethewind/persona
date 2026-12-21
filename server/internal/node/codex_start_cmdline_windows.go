//go:build windows

package node

import "github.com/nwverse/persona/server/internal/agentexec/codex/codexstart"

// Check the final native command line, including quoting and its NUL
// terminator. The check itself lives in codexstart; this is the node shell.
func codexStartCommandLine(argv []string) error { return codexstart.CheckCommandLine(argv) }
