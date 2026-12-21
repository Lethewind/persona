//go:build !windows

package node

import "github.com/nwverse/persona/server/internal/agentexec/codex/codexdaemon"

// privateSocket is the node shell for the hardened Unix control-socket check
// extracted into codexdaemon (W9-A5a).
func privateSocket(path string) error { return codexdaemon.PrivateSocket(path) }

func codexSocketRefused(err error) bool { return codexdaemon.SocketRefused(err) }
