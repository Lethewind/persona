package all

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/moduleswitch/switchtest"
)

var wantStandards []string

// Every provider seam a module of this build fills follows the run-time module switch (docs/architecture/
// core-and-modules.md, "The switch"): present with the module on, absent with it switched off, exactly as in a build
// without it. A new seam that ignores the switch fails here. Run with each persona_without_<id> tag as well.
func TestEverySeamFollowsTheSwitch(t *testing.T) {
	// kernel.Provide hands the kernel the built module list; collabport.Provide
	// registers the always-compiled first-party collab engine behind its neutral
	// port (its behaviour is gated by collab.enabled, not a module switch).
	switchtest.Check(t, ".", slices.Concat(wantModules, wantStandards),
		[]string{"kernel.Provide", "collabport.Provide"}, nil)
}
