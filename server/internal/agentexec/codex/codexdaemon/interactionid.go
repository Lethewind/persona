package codexdaemon

import (
	"crypto/sha256"
	"encoding/hex"
)

// InteractionID derives the stable, machine-scoped id for a Codex server
// request interaction: the hash binds machine, app-server instance, connection
// generation, thread and the JSON-RPC request id so reconnects and machines
// never collide.
func InteractionID(machine, instance, generation, thread, requestKey string) string {
	h := sha256.Sum256([]byte(machine + "\x00" + instance + "\x00" + generation + "\x00" + thread + "\x00" + requestKey))
	return "codex-" + hex.EncodeToString(h[:])
}
