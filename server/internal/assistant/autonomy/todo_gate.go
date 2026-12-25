package autonomy

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
)

// maxTodoAuditTargets bounds how many to-do ids one audit entry names.
const maxTodoAuditTargets = 8

// IsTodoManageTool reports whether tool is one of the to-do management writes TodoManage may take off the phone:
// todo_delete, todo_reopen and todo_complete.
func IsTodoManageTool(tool string) bool {
	switch strings.ToLower(canonicalInnerTool(tool)) {
	case "todo_delete", "todo_reopen", "todo_complete":
		return true
	}
	return false
}

// TodoGuard tells, for one to-do id, whether its space keeps changes behind the owner (private), whether it still
// has a live Agent (active), and whether it has an active external run (externalRun). A missing to-do answers true for all.
type TodoGuard func(id string) (private, active, externalRun bool)

// plainReopen excludes combined requests that also start or send to an Agent.
// Both flows share the same card tool name.
func plainReopen(ix proto.Interaction) bool {
	if canonicalInnerTool(ix.ToolName) != "todo_reopen" || ix.OutwardWrite || connector.HasRepeatedField(ix.ToolInput) {
		return false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(ix.ToolInput, &fields) != nil || len(fields["id"]) == 0 {
		return false
	}
	for key, v := range fields {
		if key != "id" && !(key == "resume" && string(v) == "false") {
			return false
		}
	}
	return true
}

// EvaluateTodoManage decides whether a to-do management card (confirmTodoCard: todo_delete, todo_reopen,
// todo_complete) may run without the phone card under autonomous mode.
//
// It never takes a card off the phone for an untrusted caller (EvaluateCaller), a physical-secret or form card, a
// privacy-space boundary (the caller's conversation or any target to-do's space), a card with no to-do it can name,
// or a todo_delete with active work or todo_complete with a running external run: deleting active work and detaching
// an active external run stay the owner's decision, while reversible todo_complete (with only live Agents) and todo_reopen
// may run cardless under autonomous mode. privacySpaceOutbound is asked only once the checks before it pass.
func EvaluateTodoManage(caller TrustDecision, ix proto.Interaction, todoID string, privacySpaceOutbound func() bool, guard TodoGuard) GateDecision {
	tool := strings.ToLower(canonicalInnerTool(ix.ToolName))
	if !IsTodoManageTool(tool) {
		return denyGate("not_todo_manage_tool")
	}
	taintedReversibleTodo := caller.AllowedForInternalLowRisk() && !caller.Allowed() && !ix.OutwardWrite && (tool == "todo_complete" || plainReopen(ix))
	if !caller.Allowed() && !(caller.CanAudit() && plainReopen(ix)) && !taintedReversibleTodo {
		return denyGate(caller.Reason())
	}
	if ix.Kind != proto.IxPermission {
		return denyGate("not_permission_card")
	}
	if tool == "todo_complete" && (ix.DecisionClass == proto.DecisionIrreversible || ix.DecisionClass == proto.DecisionMoney || ix.DecisionClass == proto.DecisionInPerson) {
		return denyGate("hard_protected_question")
	}
	if isPhysicalSecretOrForm(ix) {
		return denyGate("physical_secret_or_form")
	}
	if HasAuthLink(ix) {
		return denyGate("login_or_auth_link_protected")
	}
	ids, ok := todoManageTargets(todoID, ix.ToolInput)
	if !ok {
		return denyGate("unresolved_todo_target")
	}
	if guard == nil || privacySpaceOutbound == nil {
		return denyGate("missing_todo_guard")
	}
	if privacySpaceOutbound() {
		return denyGate("privacy_space_outbound_protected")
	}
	for _, id := range ids {
		private, active, externalRun := guard(id)
		if private {
			return denyGate("privacy_space_outbound_protected")
		}
		if (active && tool == "todo_delete") || (externalRun && tool != "todo_reopen") {
			return denyGate("todo_active_work_protected")
		}
	}
	return allowGate(assistantwire.AutonomousActionTodoManage, todoAuditTarget(ids), "autonomous_"+tool)
}

// ExecuteTodoManage runs EvaluateTodoManage and, when it allows the card off the phone, records the structured audit
// entry first: it reports true only once that entry is saved, so a to-do change never runs cardless unaudited.
func ExecuteTodoManage(ctx context.Context, engine *Engine, st SettingStore, caller TrustDecision, ix proto.Interaction, todoID string, privacySpaceOutbound func() bool, guard TodoGuard) bool {
	gate := EvaluateTodoManage(caller, ix, todoID, privacySpaceOutbound, guard)
	if !gate.Allowed() || engine == nil || st == nil {
		return false
	}
	_, err := engine.Record(ctx, st, NewTodoManageAuditInput(caller, gate, ix))
	return err == nil
}

// NewTodoManageAuditInput is the audit entry of a cardless to-do management write: the tool, the to-do ids, the
// card's own one-line summary (it names the title clipped), and whether the change can be undone by hand.
func NewTodoManageAuditInput(caller TrustDecision, gate GateDecision, ix proto.Interaction) AuditInput {
	tool := strings.ToLower(canonicalInnerTool(ix.ToolName))
	sum := strings.TrimSpace(ix.Summary)
	if sum == "" {
		sum = tool + " " + gate.Target()
	}
	after := "executed_cardless (reversible with todo_reopen)"
	switch tool {
	case "todo_delete":
		after = "executed_cardless (irreversible)"
	case "todo_reopen":
		after = "executed_cardless (reversible with todo_complete)"
	}
	return NewAuditInput(caller, gate.ActionKind(), tool, gate.Target(), clipRunes(oneLine(sum), 200)).WithBeforeAfter("pending_card", after)
}

// todoManageTargets is todoID together with the id / ids the card's input names, each once; false when there is none
// or the input cannot be read.
func todoManageTargets(todoID string, raw json.RawMessage) ([]string, bool) {
	var ids []string
	add := func(id string) {
		if id = strings.TrimSpace(id); id != "" && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	add(todoID)
	if len(strings.TrimSpace(string(raw))) > 0 {
		var in struct {
			ID  json.RawMessage `json:"id"`
			IDs json.RawMessage `json:"ids"`
		}
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, false
		}
		if len(in.ID) > 0 && string(in.ID) != "null" {
			var id string
			if err := json.Unmarshal(in.ID, &id); err != nil {
				return nil, false
			}
			add(id)
		}
		if len(in.IDs) > 0 && string(in.IDs) != "null" {
			var list []string
			if err := json.Unmarshal(in.IDs, &list); err != nil {
				return nil, false
			}
			for _, id := range list {
				add(id)
			}
		}
	}
	return ids, len(ids) > 0
}

func todoAuditTarget(ids []string) string {
	if len(ids) <= maxTodoAuditTargets {
		return strings.Join(ids, ", ")
	}
	return strings.Join(ids[:maxTodoAuditTargets], ", ") + ", …"
}
