package autonomy

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestDirectionPromptAllowedInAutonomousModeWithRedlines(t *testing.T) {
	callers := map[string]TrustDecision{
		"lead": EvaluateCaller(NewCallerContext(settings.OrchestrationAutonomous, "srv", "conv_lead").WithRoles(false, true, false, false)),
		"main": EvaluateCaller(NewCallerContext(settings.OrchestrationAutonomous, "srv", "main").WithRoles(true, false, false, false)),
	}
	guided := EvaluateCaller(NewCallerContext(settings.OrchestrationGuided, "srv", "main").WithRoles(true, false, false, false))
	for role, caller := range callers {
		if !caller.Allowed() {
			t.Fatalf("%s caller not autonomous-allowed: %+v", role, caller)
		}
		for _, key := range []string{"direction.conv_lead.prompt", " DIRECTION.CONV_LEAD.PROMPT "} {
			for _, action := range []string{"get", "list", "set", "restore", "reset", ""} {
				item := fmt.Sprintf(`{"key":%q,"action":%q}`, key, action)
				payloads := []string{
					item,
					`{"changes":[` + item + `]}`,
					`{"action":"batch","changes":[{"key":"assistant.task_lessons","action":"set","value":true},` + item + `]}`,
				}
				for _, payload := range payloads {
					card := proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(payload)}
					for gate, decision := range map[string]GateDecision{
						"prepared": EvaluatePreparedCard(caller, card, privacy(false), defaultRoutineCommandRisk),
						"hub":      EvaluateHubCard(caller, card, false, privacy(false)),
						"agent":    EvaluateAgentCard(caller, card, false, privacy(false)),
					} {
						if !decision.Allowed() {
							t.Errorf("%s %s %s: allowed=%t (%s), want true", role, gate, payload, decision.Allowed(), decision.Reason())
						}
					}
					if decision := EvaluatePreparedCard(guided, card, unasked(t), defaultRoutineCommandRisk); decision.Allowed() {
						t.Errorf("guided %s: unexpectedly allowed (%s)", payload, decision.Reason())
					}
					if decision := EvaluatePreparedCard(caller, card, privacy(true), defaultRoutineCommandRisk); decision.Allowed() || decision.Reason() != "privacy_space_outbound_protected" {
						t.Errorf("%s privacy %s: allowed=%t (%s), want privacy_space_outbound_protected", role, payload, decision.Allowed(), decision.Reason())
					}
				}
			}
		}
	}
	taintedCallers := map[string]TrustDecision{
		"tainted_lead": EvaluateCaller(NewCallerContext(settings.OrchestrationAutonomous, "srv", "conv_lead").WithRoles(false, true, false, false).WithExternalDataTurn(true)),
		"tainted_main": EvaluateCaller(NewCallerContext(settings.OrchestrationAutonomous, "srv", "main").WithRoles(true, false, false, false).WithExternalDataTurn(true)),
	}
	for role, caller := range taintedCallers {
		for _, key := range []string{"direction.conv_lead.prompt", " DIRECTION.CONV_LEAD.PROMPT "} {
			for _, action := range []string{"get", "list", "set", "restore", "reset", ""} {
				item := fmt.Sprintf(`{"key":%q,"action":%q}`, key, action)
				wantAllow := action == "get" || action == "list"
				for _, payload := range []string{
					item,
					`{"changes":[` + item + `]}`,
					`{"action":"batch","changes":[{"key":"assistant.task_lessons","action":"set","value":true},` + item + `]}`,
				} {
					card := proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(payload)}
					for gate, decision := range map[string]GateDecision{
						"prepared": EvaluatePreparedCard(caller, card, privacy(false), defaultRoutineCommandRisk),
						"hub":      EvaluateHubCard(caller, card, false, privacy(false)),
						"agent":    EvaluateAgentCard(caller, card, false, privacy(false)),
					} {
						if decision.Allowed() != wantAllow || (!wantAllow && decision.Reason() != "direction_prompt_owner_approval_required") {
							t.Errorf("%s %s %s: allowed=%t (%s), want allowed=%t", role, gate, payload, decision.Allowed(), decision.Reason(), wantAllow)
						}
					}
				}
			}
		}
	}
}
