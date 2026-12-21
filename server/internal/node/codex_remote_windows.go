package node

import "github.com/nwverse/persona/server/internal/agentexec/codex/codexdaemon"

// privateSocket is the node shell for the hardened Windows control-socket
// check extracted into codexdaemon (W9-A5a).
func privateSocket(path string) error { return codexdaemon.PrivateSocket(path) }

func codexSocketRefused(err error) bool { return codexdaemon.SocketRefused(err) }

// onlyMine keeps the white-box Windows fixture and the node-side name in sync
// with the codexdaemon ACL rule.
func onlyMine(path string) bool { return codexdaemon.OnlyMine(path) }
