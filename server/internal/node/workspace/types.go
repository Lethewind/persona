package workspace

import "github.com/nwverse/persona/server/internal/node/larkgate"

// FileOwner is the engine's owner metadata type, shared via the larkgate
// package (the node root used a type alias of the same shape).
type FileOwner = larkgate.FileOwner
