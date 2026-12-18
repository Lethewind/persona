package all

import (
	"github.com/nwverse/persona/server/internal/collab"
	"github.com/nwverse/persona/server/internal/collabport"
)

// Group collaboration (#18605) is a first-party Core feature, not an optional
// module: its engine (internal/collab) is always compiled and the owner switches
// the behaviour on with the collab.enabled setting. It nevertheless sits behind
// the neutral collabport seam so internal/extmgr depends only on the port; the
// concrete factory is registered here, the composition root, and linked into the
// manager test binary through modules_link_test.go. A trimmed build that leaves
// internal/collab out registers nothing and the manager degrades its collab
// routes without dropping the rest of the hub.
func init() {
	collabport.Provide(collab.NewPortFactory())
}
