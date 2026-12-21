// Package captures is the optional quick-capture module (#13502, tracking issue #35361 "make quick capture an
// optional built-in module with a Core read plane"): the WRITE route POST /api/v1/assistant/captures and the
// background sort/tag/file/push loop live here. The historical READ plane (GET the list with its category
// sensitivity projection and the briefing lines) stays in Core (internal/assistant/captures), so with this module
// switched off or built out (persona_without_captures, persona_core_only) existing assistant_captures rows remain
// fully readable.
//
// The Core reaches this module through internal/captureshost, filled by internal/modules/all; this module reaches
// the Core through its Host interface, which is structurally the same surface as captureshost.Host (the composition
// root asserts it). It depends only on the standard library, the neutral captureswire/assistantwire contracts and the
// listed leaf libraries; it never imports internal/db.
//
//persona:layer application
package captures

import (
	_ "embed"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/modapi"
)

//go:embed module.json
var manifest []byte

// Module is the captures module.
type Module struct{}

// Info is the embedded manifest (module.json, checked against schema/module.schema.json).
func (Module) Info() modapi.Info {
	var info modapi.Info
	if err := json.Unmarshal(manifest, &info); err != nil {
		panic("captures: module.json: " + err.Error()) // embedded and tested: never at run time
	}
	return info
}

// Register adds nothing through modapi: the kernel announces the feature flag (module.captures, its manifest's), and
// the write route and sort loop reach the Core through internal/captureshost, made per manager.
func (Module) Register(modapi.Host) error { return nil }
