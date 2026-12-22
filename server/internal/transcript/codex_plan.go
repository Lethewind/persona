package transcript

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

type codexPlanCall struct {
	id    string
	todos json.RawMessage
}

// codexTodos maps the execution checklist to the same TodoWrite input the clients already replay and FoldWork preserves.
func codexTodos(raw json.RawMessage) json.RawMessage {
	var args struct {
		Plan []struct{ Step, Status string }
	}
	if json.Unmarshal(raw, &args) != nil || args.Plan == nil {
		return nil
	}
	type todo struct {
		Content string `json:"content"`
		Status  string `json:"status"`
	}
	list := make([]todo, 0, len(args.Plan))
	for _, step := range args.Plan {
		if strings.TrimSpace(step.Step) == "" {
			return nil
		}
		if step.Status == "inProgress" {
			step.Status = "in_progress"
		}
		switch step.Status {
		case "pending", "in_progress", "completed":
		default:
			return nil
		}
		list = append(list, todo{step.Step, step.Status})
	}
	data, _ := json.Marshal(map[string]any{"todos": list})
	return data
}

// CodexLivePlan reads turn/plan/updated params. A valid empty checklist returns nil, true.
func CodexLivePlan(params json.RawMessage, at time.Time) (*proto.PlanInfo, bool) {
	todos := codexTodos(params)
	if todos == nil {
		return nil, false
	}
	var meta Meta
	meta.applyCodexTodos(proto.Item{ToolName: "TodoWrite"}, proto.Item{}, todos)
	meta.countPlan(at)
	return meta.Plan, true
}

func (m *Meta) applyCodexTodos(use, result proto.Item, todos json.RawMessage) {
	if change, ok := taskSnapshot(use, result, taskObject(todos)); ok {
		m.applyPlan(change, "")
	}
}

func (m *Meta) codexPlanResponse(seq int, l codexLine) []proto.Item {
	if len(m.codexPlanCalls) == 0 && !bytes.Contains(l.Payload, []byte("update_plan")) {
		return nil
	}
	var p struct {
		Type, Name, Arguments string
		CallID                string `json:"call_id"`
	}
	if json.Unmarshal(l.Payload, &p) != nil || p.CallID == "" {
		return nil
	}
	if p.Type == "function_call" && (p.Name == "update_plan" || p.Name == "functions.update_plan") {
		if data := codexTodos([]byte(p.Arguments)); data != nil {
			calls := slices.Clone(m.codexPlanCalls)
			calls = slices.DeleteFunc(calls, func(c codexPlanCall) bool { return c.id == p.CallID })
			if len(calls) >= planPendingMax {
				calls = calls[1:]
			}
			m.codexPlanCalls = append(calls, codexPlanCall{p.CallID, data})
			m.pendingIDs()
		}
		return nil
	}
	if p.Type != "function_call_output" {
		return nil
	}
	for i, call := range m.codexPlanCalls {
		if call.id != p.CallID {
			continue
		}
		m.codexPlanCalls = slices.Delete(slices.Clone(m.codexPlanCalls), i, i+1)
		m.pendingIDs()
		var result struct{ Output json.RawMessage }
		if json.Unmarshal(l.Payload, &result) != nil {
			return nil
		}
		var text string
		if json.Unmarshal(result.Output, &text) != nil {
			var out struct {
				Content string
				Success *bool
			}
			if json.Unmarshal(result.Output, &out) != nil || (out.Success != nil && !*out.Success) {
				return nil
			}
			text = out.Content
		}
		if strings.TrimSpace(text) == "Plan updated" {
			return m.codexPlanRevision(seq, l.Timestamp, call.id, call.todos)
		}
		break
	}
	return nil
}

func (m *Meta) codexPlanEvent(seq int, at time.Time, raw json.RawMessage) []proto.Item {
	todos := codexTodos(raw)
	if todos == nil {
		return nil
	}
	// The native event confirms this call. Its later wire output may arrive after another plan.
	for i, pending := range m.codexPlanCalls {
		if bytes.Equal(pending.todos, todos) {
			m.codexPlanCalls = slices.Delete(slices.Clone(m.codexPlanCalls), i, i+1)
			m.pendingIDs()
			break
		}
	}
	return m.codexPlanRevision(seq, at, "", todos)
}

func (m *Meta) codexPlanRevision(seq int, at time.Time, id string, todos json.RawMessage) []proto.Item {
	if todos == nil || bytes.Equal(todos, m.codexLastPlan) {
		return nil
	}
	m.codexLastPlan = todos
	if id == "" {
		id = fmt.Sprintf("codex-plan-%d", seq)
	}
	items := codexTool(m, func(part int, id, role, kind string) proto.Item {
		return proto.Item{ID: fmt.Sprintf("%s#%d", id, part), Seq: seq, TS: at, Role: role, Kind: kind}
	}, id, "TodoWrite", todos, "Plan updated", false)
	m.applyCodexTodos(items[0], items[1], todos)
	m.CodexPlanAt = at
	items[1].PlanSnapshot = m.planChanged(at)
	m.codexWorked(items)
	return m.codexModel(items)
}
