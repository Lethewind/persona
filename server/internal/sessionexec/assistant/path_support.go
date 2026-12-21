package assistant

import (
	"path/filepath"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/localpath"
)

// UUIDPattern matches the lowercase UUID grammar used by meeting room ids.
var UUIDPattern = lazyre.New(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// realPathFresh resolves symlinks with no list-pass cache, matching the node
// root's nil-pass realPath behavior.
func realPathFresh(p string) string {
	return localpath.ResolveExisting(p, filepath.EvalSymlinks)
}
