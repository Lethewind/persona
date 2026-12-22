package autonomy

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestDeliveryGateAllowedWithoutDecisionInPersonAndBlockedWithRedlines(t *testing.T) {
	caller := EvaluateCaller(NewCallerContext(settings.OrchestrationAutonomous, "srv", "main").WithRoles(true, false, false, false))
	guided := EvaluateCaller(NewCallerContext(settings.OrchestrationGuided, "srv", "main").WithRoles(true, false, false, false))
	for _, key := range []string{"assistant.delivery_gate", "assistant.done_needs_delivery", " ASSISTANT.DELIVERY_GATE "} {
		for _, action := range []string{"get", "list", "set", "restore", "reset", ""} {
			item := fmt.Sprintf(`{"key":%q,"action":%q}`, key, action)
			for _, payload := range []string{item, `{"changes":[{"key":"assistant.task_lessons","action":"set","value":true},` + item + `]}`} {
				card := proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(payload)}
				for gate, decision := range map[string]GateDecision{
					"prepared": EvaluatePreparedCard(caller, card, privacy(false), defaultRoutineCommandRisk),
					"hub":      EvaluateHubCard(caller, card, false, privacy(false)),
					"agent":    EvaluateAgentCard(caller, card, false, privacy(false)),
				} {
					if !decision.Allowed() {
						t.Errorf("%s %s: allowed=%t (%s), want true", gate, payload, decision.Allowed(), decision.Reason())
					}
				}
				inPerson := card
				inPerson.DecisionClass = proto.DecisionInPerson
				if decision := EvaluatePreparedCard(caller, inPerson, privacy(false), defaultRoutineCommandRisk); decision.Allowed() || decision.Reason() != "physical_secret_or_form" {
					t.Errorf("in-person %s: allowed=%t (%s), want physical_secret_or_form", payload, decision.Allowed(), decision.Reason())
				}
				if decision := EvaluatePreparedCard(guided, card, unasked(t), defaultRoutineCommandRisk); decision.Allowed() {
					t.Errorf("guided %s: unexpectedly allowed (%s)", payload, decision.Reason())
				}
			}
		}
	}
}
