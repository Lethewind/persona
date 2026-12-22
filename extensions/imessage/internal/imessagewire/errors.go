// Package imessagewire is the reader contract between the official imessage package's Mac program and its hub
// program (and, in the host repository, between the manager and the built-in module). The page and status types in
// reader.go are copied verbatim from nwverse/persona at the commit pinned in ../../port.json; this file carries the
// small id and sentinel errors the ported reader names, with the exact messages the built-in contract had.
package imessagewire

import "errors"

// ID is the connector's id: the key in the hub's connector registry, the node RPCs' "id" and the manifest's
// connector id. The official package keeps the built-in id so hand-off, rollback and the stored configuration carry
// over unchanged.
const ID = "imessage"

// Why a read failed (errors.Is). The Mac program maps these to the wire codes the built-in reader returned
// (no_permission, no_chat); the hub side maps the node call's codes back to the same sentinels in later slices.
var (
	// ErrNoPermission: macOS does not let this process read the Messages data (Full Disk Access).
	ErrNoPermission = errors.New("no permission to read the Messages data")
	// ErrNoChat: no conversation has that id.
	ErrNoChat = errors.New("no such conversation")
)
