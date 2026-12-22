package permconfirm_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestP0D1SupportsConfirmedModeAllowsLocalExternalWrapper(t *testing.T) {
	extLauncher := proto.ExternalLauncherPrefix + "0123456789abcdef0123456789abcdef"
	cases := []struct {
		name   string
		engine string
		launch assistantwire.ResolvedLaunchWire
		fit    models.StartAgent
		mode   string
		want   bool
	}{
		{
			name:   "external claude wrapper bypass with explicit modes",
			engine: proto.EngineHerdr,
			launch: assistantwire.ResolvedLaunchWire{LegacyLauncher: extLauncher, Host: proto.EngineHerdr},
			fit: models.StartAgent{
				Agent:           "claude",
				Snapshot:        "claude",
				Source:          proto.ExternalLauncherSource,
				PermissionModes: proto.PermissionModeSetOf(proto.ModeDefault, proto.ModeBypass),
			},
			mode: proto.ModeBypass,
			want: true,
		},
		{
			name:   "external claude wrapper default terminal mode",
			engine: proto.EngineHerdr,
			launch: assistantwire.ResolvedLaunchWire{LegacyLauncher: extLauncher, Host: proto.EngineHerdr},
			fit: models.StartAgent{
				Agent:    "claude",
				Snapshot: "claude",
				Source:   proto.ExternalLauncherSource,
			},
			mode: proto.ModeDefault,
			want: true,
		},
		{
			name:   "external codex wrapper bypass",
			engine: proto.EngineHerdr,
			launch: assistantwire.ResolvedLaunchWire{LegacyLauncher: extLauncher, Host: proto.EngineHerdr},
			fit: models.StartAgent{
				Agent:           "codex",
				Snapshot:        "codex",
				Source:          proto.ExternalLauncherSource,
				PermissionModes: proto.PermissionModeSetOf(proto.ModePlan, proto.ModeBypass),
			},
			mode: proto.ModeBypass,
			want: true,
		},
		{
			name:   "external wrapper rejects unsupported mode outside PermissionModes",
			engine: proto.EngineHerdr,
			launch: assistantwire.ResolvedLaunchWire{LegacyLauncher: extLauncher, Host: proto.EngineHerdr},
			fit: models.StartAgent{
				Agent:           "claude",
				Snapshot:        "claude",
				Source:          proto.ExternalLauncherSource,
				PermissionModes: proto.PermissionModeSetOf(proto.ModeDefault),
			},
			mode: proto.ModeBypass,
			want: false,
		},
		{
			name:   "external wrapper rejects unproven snapshot",
			engine: proto.EngineHerdr,
			launch: assistantwire.ResolvedLaunchWire{LegacyLauncher: extLauncher, Host: proto.EngineHerdr},
			fit: models.StartAgent{
				Agent:  "claude",
				Source: proto.ExternalLauncherSource,
			},
			mode: proto.ModeBypass,
			want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := permconfirm.SupportsConfirmedMode(tc.engine, tc.launch, tc.fit, tc.mode); got != tc.want {
				t.Fatalf("SupportsConfirmedMode = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestP0D1BlockDependentsDoesNotCascadeUnverifiedOrOwnerConfirmable(t *testing.T) {
	upstream := assistantwire.TaskPermissionPreview{
		Requested:    proto.ModeBypass,
		Source:       "launcher",
		Reason:       "unverified",
		AllowedModes: []string{},
		Machine:      "mac",
		Launcher:     "cc-wrap",
		Agent:        "claude",
		Host:         proto.EngineHerdr,
		Workspace:    "/code/app",
		Revision:     "rev-0",
	}
	upstream.UnverifiedCause = permconfirm.CauseAgentUnknown // a resolved target whose launcher's agent is unproven
	previews := []assistantwire.TaskPermissionPreview{
		upstream,
		{Revision: "rev-1", Effective: proto.ModeBypass, Machine: "mac", Workspace: "/code/app"},
		{Revision: "rev-2", Effective: proto.ModeBypass, Machine: "mac", Workspace: "/code/app"},
	}
	afters := [][]string{{}, {"todo_0"}, {}}
	partOfs := []string{"", "", "todo_0"}
	reserved := []string{"todo_0", "todo_1", "todo_2"}
	reuse := []string{"", "", ""}

	ready, blocked := permconfirm.BlockDependents(previews, afters, partOfs, reserved, reuse)
	if ready != 2 || blocked != 1 {
		t.Fatalf("ready=%d blocked=%d, want ready=2 blocked=1 (previews=%+v)", ready, blocked, previews)
	}
	if previews[0].Reason != "unverified" {
		t.Fatalf("upstream reason = %q, want unverified", previews[0].Reason)
	}
	if previews[1].Reason != "" || previews[2].Reason != "" {
		t.Fatalf("unverified upstream cascaded blocked_dependency to ready dependents: p1=%q p2=%q", previews[1].Reason, previews[2].Reason)
	}

	// Wire backward-compatibility: confirming the unverified upstream row starts both upstream and downstream cleanly.
	previews[0].OwnerConfirmable = permconfirm.OwnerConfirmable(previews[0])
	if !previews[0].OwnerConfirmable {
		t.Fatalf("expected OwnerConfirmable=true on resolved unverified upstream")
	}
	confirmed := permconfirm.MarkOwnerConfirmed(previews, []int{0})
	if err := permconfirm.CheckConfirmedReview(confirmed, previews, ready, blocked, false); err != nil {
		t.Fatalf("confirming unverified upstream with ready dependents failed: %v", err)
	}

	// Redline: genuine hard-blocked upstream (unsupported/readonly) MUST still cascade blocked_dependency.
	hardBlocked := []assistantwire.TaskPermissionPreview{
		{Revision: "h-0", Reason: "unsupported"},
		{Revision: "h-1", Effective: proto.ModeBypass},
	}
	r2, b2 := permconfirm.BlockDependents(hardBlocked, [][]string{{}, {"todo_h0"}}, []string{"", ""}, []string{"todo_h0", "todo_h1"}, []string{"", ""})
	if r2 != 0 || b2 != 2 || hardBlocked[1].Reason != "blocked_dependency" {
		t.Fatalf("hard-blocked upstream failed to cascade: ready=%d blocked=%d previews=%+v", r2, b2, hardBlocked)
	}
}
