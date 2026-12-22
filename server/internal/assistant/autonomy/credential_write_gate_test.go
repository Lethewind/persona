package autonomy

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A connector write the manifest keeps on a card (confirm_always) reaches the autonomous gate like any other prepared
// card: an ordinary one runs with an audit entry, while one whose action name touches credentials or opens a physical
// lock keeps the owner's card in both gates. A caller outside autonomous mode is refused before any of this.
func TestCredentialOrLockWriteKeepsOwnerCard(t *testing.T) {
	trustedMain := EvaluateCaller(NewCallerContext(settings.OrchestrationAutonomous, "srv", "main-1").WithRoles(true, false, false, false))
	guidedMain := EvaluateCaller(NewCallerContext(settings.OrchestrationGuided, "srv", "main-1").WithRoles(true, false, false, false))
	card := func(tool string, class proto.DecisionClass) proto.Interaction {
		return proto.Interaction{Kind: proto.IxPermission, ToolName: tool, DecisionClass: class, ToolInput: json.RawMessage(`{"id":"r1"}`)}
	}

	for _, tc := range []struct {
		name  string
		ix    proto.Interaction
		allow bool
	}{
		{"ordinary confirm_always write", card("examplenotes_append", ""), true},
		{"irreversible verb stays with the tier", card("examplenotes_archive", proto.DecisionIrreversible), true},
		{"word inside another word", card("exampledocs_keynote_update", ""), true},
		{"password reset", card("examplebank_reset_password", proto.DecisionIrreversible), false},
		{"secret rotation", card("examplevault_rotate_secret", ""), false},
		{"door unlock", card("examplehome_unlock_door", ""), false},
		{"alarm disarm", card("examplehome_alarm_disarm", ""), false},
		{"mixed-case unlock", card("ExampleHome_Unlock_Door", ""), false},
		{"benign pin message", card("examplechat_pin_message", ""), true},
		{"benign token usage", card("examplemetrics_token_usage", ""), true},
		{"mcp credential tool", card("mcp__exampleidp__store_credential", proto.DecisionOutward), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for gate, dec := range map[string]GateDecision{
				"prepared": EvaluatePreparedCard(trustedMain, tc.ix, privacy(false), defaultRoutineCommandRisk),
				"hub":      EvaluateHubCard(trustedMain, tc.ix, false, privacy(false)),
			} {
				if dec.Allowed() != tc.allow {
					t.Fatalf("%s gate: allowed=%v reason=%q, want allowed=%v", gate, dec.Allowed(), dec.Reason(), tc.allow)
				}
				if tc.allow && dec.ActionKind() != assistantwire.AutonomousActionExtensionWrite {
					t.Fatalf("%s gate: kind=%q, want extension_write", gate, dec.ActionKind())
				}
				if !tc.allow && dec.Reason() != "credential_or_lock_write_protected" {
					t.Fatalf("%s gate: reason=%q, want credential_or_lock_write_protected", gate, dec.Reason())
				}
			}
			if dec := EvaluatePreparedCard(guidedMain, tc.ix, unasked(t), defaultRoutineCommandRisk); dec.Allowed() || dec.Reason() != guidedMain.Reason() {
				t.Fatalf("guided caller: allowed=%v reason=%q, want the caller's own refusal %q", dec.Allowed(), dec.Reason(), guidedMain.Reason())
			}
			if dec := EvaluateHubCard(guidedMain, tc.ix, false, unasked(t)); dec.Allowed() || dec.Reason() != guidedMain.Reason() {
				t.Fatalf("guided hub caller: allowed=%v reason=%q, want the caller's own refusal %q", dec.Allowed(), dec.Reason(), guidedMain.Reason())
			}
		})
	}
}
