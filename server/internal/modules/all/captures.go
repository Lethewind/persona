//go:build !persona_without_captures && !persona_core_only

package all

import (
	"github.com/nwverse/persona/server/internal/captureshost"
	"github.com/nwverse/persona/server/internal/modules/captures"
)

// The quick-capture module: its WRITE route and sort/file loop are reached through internal/captureshost. The Core
// keeps the historical read plane (GET and BriefLines) in internal/assistant/captures, so switching the module off
// preserves reads of existing rows.
func init() {
	modules = append(modules, captures.Module{})
	captureshost.Provide(captures.Module{}.Info().ID, func(h captureshost.Host) captureshost.Layer {
		return captures.New(h)
	})
}
