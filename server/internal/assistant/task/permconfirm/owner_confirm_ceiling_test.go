package permconfirm_test

import (
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// The owner's confirmation of an unverified row never lifts a workspace ceiling: a start in Full access is refused
// when the task or its resolved launch is capped at workspace, while a mode under the ceiling, or Full access on a
// task without that ceiling, still starts on the confirmation.
func TestOwnerConfirmedStartKeepsTheWorkspaceCeiling(t *testing.T) {
	wrapper := models.StartAgent{Agent: "claude", Source: "zshrc"} // no Snapshot: what the launcher runs is unproven
	confirmed := func(mode string) *assistantwire.TaskPermissionPreview {
		return &assistantwire.TaskPermissionPreview{
			Requested: mode, Effective: mode, Source: permconfirm.OwnerConfirmedSource, Reason: "unverified", AllowedModes: []string{mode},
			Machine: "mac", Launcher: "cc-wrap", Agent: "claude", Host: proto.EngineHerdr, Workspace: "/Users/me", Revision: "rev-1",
		}
	}
	start := func(mode, capability, launchCapability string) error {
		r := assistantwire.ResolvedLaunchWire{LegacyLauncher: "cc-wrap", LegacyMode: mode, Capability: launchCapability}
		return permconfirm.ValidateTaskPermissionStart(confirmed(mode), false, mode, capability, "mac", proto.EngineHerdr, "/Users/me", "", r, wrapper)
	}
	for _, tc := range []struct {
		name, mode, capability, launch string
		refused                        bool
	}{
		{"full access on a workspace-capped task", proto.ModeBypass, "workspace", "full", true},
		{"full access under a workspace launch ceiling", proto.ModeBypass, "", "workspace", true},
		{"full access without a workspace ceiling", proto.ModeBypass, "", "full", false},
		{"accept edits on a workspace-capped task", "acceptEdits", "workspace", "workspace", false},
	} {
		err := start(tc.mode, tc.capability, tc.launch)
		if refused := errors.Is(err, permconfirm.ErrExecutionPermissionChanged); refused != tc.refused || !refused && err != nil {
			t.Errorf("%s: err = %v, want refused %v", tc.name, err, tc.refused)
		}
	}
}
