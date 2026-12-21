package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
)

type sotaDispatchStore struct {
	*meshStore
	plans chan db.TaskPlanRow
	mu    sync.Mutex
	rows  map[string]db.TaskPlanRow
}

func (s *sotaDispatchStore) CreateTaskPlan(_ context.Context, plan db.TaskPlanRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows[plan.ID] = plan
	s.plans <- plan
	return nil
}

func (s *sotaDispatchStore) TaskPlan(_ context.Context, id string) (*db.TaskPlanRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.rows[id]
	if !ok {
		return nil, db.ErrTaskPlanNotFound
	}
	return &row, nil
}

func (s *sotaDispatchStore) UpdateTaskPlan(_ context.Context, id, from, to string, tasks json.RawMessage, at time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.rows[id]
	if !ok || row.State != from {
		return false, nil
	}
	row.State, row.Tasks, row.UpdatedAt = to, tasks, at
	s.rows[id] = row
	return true, nil
}

func (*sotaDispatchStore) PutModelRouting(context.Context, db.ModelRoutingRow) error { return nil }
func (*sotaDispatchStore) PutPlacement(context.Context, db.PlacementRow) error       { return nil }

func (*sotaDispatchStore) StartedTaskPlansForTodo(context.Context, string) ([]db.TaskPlanRow, error) {
	return nil, nil // The fixture's to-dos have no execution history.
}

func TestMCPAssistantSurfacesDispatchAndRollback(t *testing.T) {
	ctx := t.Context()
	h := newTestHub(t)
	connectTaskNode(t, h, "box")
	const mainID, leaderID = "main-session", "direction-session"
	store := &sotaDispatchStore{meshStore: newMeshStore(), plans: make(chan db.TaskPlanRow, 4), rows: make(map[string]db.TaskPlanRow)}
	if err := store.PutSetting(ctx, "assistant", assistant.Settings{Main: mainID, MachineID: "box", Leaders: []string{leaderID}}); err != nil {
		t.Fatal(err)
	}
	visibility := assistantwire.ToolVisibilityPolicies{Roles: map[assistantwire.ToolVisibilityRole]assistantwire.ToolVisibilityRule{
		assistantwire.ToolRoleMain: {Denylist: []string{toolfold.AdvancedSendTool}},
	}}
	if err := store.PutSetting(ctx, "assistant.tool_visibility", visibility); err != nil {
		t.Fatal(err)
	}
	if err := store.PutSetting(ctx, schedule.TasksKey, []schedule.Task{{
		ID: "fu_example", Title: "Review", Prompt: "Review progress", Repeat: schedule.RepeatOnce, SessionID: mainID,
	}}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutSetting(ctx, schedule.RunsKey, []schedule.ScheduleRun{{
		ID: "run-example", RefID: "fu_example", SessionID: mainID, At: time.Now(), Status: "ok",
	}}); err != nil {
		t.Fatal(err)
	}
	setManagerJSON(t, h, "assistant.sota_tool_surface", true)
	svc := connectAssistant(t, h, store).svc
	request := func(method string, params any) any {
		t.Helper()
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		out, handled, err := svc.NodeRequest(ctx, "box", method, raw)
		if err != nil || !handled {
			t.Fatalf("%s handled=%v: %v", method, handled, err)
		}
		return out
	}
	list := func(session string, supportsSOTA, supportsScene bool) assistantwire.MCPToolsReply {
		t.Helper()
		out := request(assistantwire.NodeMCPTools, map[string]any{
			"session_id": session, "assistant": true, "with_sota_surface": supportsSOTA, "with_sota_surface_scene": supportsScene,
		})
		raw, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		var reply assistantwire.MCPToolsReply
		if err := json.Unmarshal(raw, &reply); err != nil || reply.Error != "" || len(reply.Tools) == 0 {
			t.Fatalf("discovery: %s (%v)", raw, err)
		}
		return reply
	}
	call := func(session, name string, arguments json.RawMessage, once ...bool) proto.ToolResult {
		t.Helper()
		params := map[string]any{"session_id": session, "assistant": true, "name": name, "args": arguments}
		if len(once) != 0 && once[0] {
			params["compact_schedule_once"] = true
		}
		out := request("mcp.call", params)
		res, ok := out.(proto.ToolResult)
		if !ok {
			t.Fatalf("%s returned %T", name, out)
		}
		return res
	}
	hasTool := func(reply assistantwire.MCPToolsReply, name string, deferred bool) bool {
		return slices.ContainsFunc(reply.Tools, func(tool proto.Tool) bool { return tool.Name == name && tool.DeferLoading == deferred })
	}
	dispatchOffersTodo := func(reply assistantwire.MCPToolsReply) bool {
		return slices.ContainsFunc(reply.Tools, func(tool proto.Tool) bool {
			return tool.Name == toolfold.DispatchTool && strings.Contains(string(tool.InputSchema), `"todo_id"`)
		})
	}
	main := list(mainID, true, true)
	if !main.SOTASurface || main.SOTAScene != toolfold.SceneMain.Name() || !hasTool(main, toolfold.DispatchTool, false) ||
		!dispatchOffersTodo(main) || !hasTool(main, "task_plan", true) || hasTool(main, toolfold.AdvancedSendTool, true) {
		t.Fatal("main discovery did not apply the compact surface and owner denylist")
	}
	leader := list(leaderID, true, true)
	if !leader.SOTASurface || leader.SOTAScene != toolfold.SceneLeader.Name() || !hasTool(leader, toolfold.DispatchTool, false) ||
		!hasTool(leader, "leader_progress", false) || !hasTool(leader, "task_get", false) || !hasTool(leader, "task_list", false) ||
		!hasTool(leader, "task_create", false) || !hasTool(leader, "task_update", false) || !hasTool(leader, "task_plan", true) ||
		!hasTool(leader, toolfold.AdvancedSendTool, true) || !dispatchOffersTodo(leader) {
		t.Fatal("direction discovery did not advertise its compact core")
	}
	for _, legacy := range []string{"todo_get", "todo_list", "todo_create", "todo_update"} {
		if slices.ContainsFunc(leader.Tools, func(tool proto.Tool) bool { return tool.Name == legacy }) {
			t.Fatalf("direction discovery still lists the legacy alias %s", legacy)
		}
	}
	if reply := list(mainID, true, false); !reply.SOTASurface || reply.SOTAScene != "" ||
		!hasTool(reply, toolfold.DispatchTool, false) || dispatchOffersTodo(reply) {
		t.Fatal("a Main-only compact client did not receive its original dispatch schema")
	}
	for _, reply := range []assistantwire.MCPToolsReply{list(mainID, false, false), list(leaderID, true, false), list("ordinary", true, true)} {
		if reply.SOTASurface || hasTool(reply, toolfold.DispatchTool, false) || !hasTool(reply, "task_plan", false) {
			t.Fatal("legacy main client or ordinary conversation changed its tool surface")
		}
	}
	args := json.RawMessage(`{"title":"Fix example","prompt":"Update the example","machine":"box","cwd":"/code/app","readonly":false,"workspace":"none","done_when":["example builds"],"user_requested":false}`)
	if res := call("ordinary", toolfold.DispatchTool, args); !res.IsError {
		t.Fatalf("ordinary conversation accepted task_dispatch: %+v", res)
	}
	if res := call("main-session", toolfold.AdvancedSendTool, json.RawMessage(`{}`)); !res.IsError {
		t.Fatalf("owner-denied agent_send_advanced was accepted: %+v", res)
	}
	if res := call("main-session", "schedule_followup", json.RawMessage(`{"at":"30m","title":"Review","prompt":"Review progress"}`), true); res.IsError {
		t.Fatalf("compact one-shot follow-up failed: %+v", res)
	}
	var scheduled []schedule.Task
	if ok, err := store.Setting(ctx, schedule.TasksKey, &scheduled); err != nil || !ok || len(scheduled) != 1 ||
		scheduled[0].At.IsZero() || !scheduled[0].Enabled || scheduled[0].Repeat != schedule.RepeatOnce {
		t.Fatalf("one-shot follow-up became a recurring or duplicate task: %+v (%v)", scheduled, err)
	}
	if res := call("main-session", "schedule_followup", json.RawMessage(`{"at":"30m","prompt":"Check","every":"1h"}`), true); !res.IsError ||
		!strings.Contains(res.Content[0].Text, "schedule_routine") {
		t.Fatalf("compact scheduling accepted recurrence: %+v", res)
	}
	if res := call("main-session", "schedule_routine", json.RawMessage(`{"every":"1m","prompt":"Check"}`)); !res.IsError ||
		!strings.Contains(res.Content[0].Text, "use a duration") {
		t.Fatalf("advanced interval did not reach the legacy follow-up handler: %+v", res)
	}
	if res := call("main-session", toolfold.DispatchTool, args); res.IsError {
		t.Fatalf("task_dispatch did not reach the existing plan pipeline: %+v", res)
	}
	select {
	case row := <-store.plans:
		var tasks []assistant.PlanTask
		if err := json.Unmarshal(row.Tasks, &tasks); err != nil || len(tasks) != 1 || tasks[0].Role != "worker" || tasks[0].Title != "Fix example" || tasks[0].UserRequested {
			t.Fatalf("persisted task plan: %s (%v)", row.Tasks, err)
		}
	default:
		t.Fatal("no task plan was persisted")
	}
	createTodo := func(session, title string) string {
		t.Helper()
		input, err := json.Marshal(map[string]string{"title": title})
		if err != nil {
			t.Fatal(err)
		}
		res := call(session, "todo_create", input)
		if res.IsError || len(res.Content) == 0 {
			t.Fatalf("create an existing to-do: %+v", res)
		}
		for _, field := range strings.Fields(res.Content[0].Text) {
			if strings.HasPrefix(field, "todo_") && field != "todo_id" {
				return strings.TrimSuffix(field, "):")
			}
		}
		t.Fatalf("no to-do ID in creation receipt: %+v", res)
		return ""
	}
	otherTodo := createTodo(mainID, "Keep this with the owner")
	directionTodo := createTodo(leaderID, "Reuse this to-do")
	reuse := func(id string) json.RawMessage {
		return json.RawMessage(strings.TrimSuffix(string(args), "}") + `,"todo_id":"` + id + `"}`)
	}
	if res := call(leaderID, toolfold.DispatchTool, reuse(otherTodo)); !res.IsError ||
		len(res.Content) == 0 || strings.Contains(res.Content[0].Text, "no such todo") {
		t.Fatalf("a direction dispatched another conversation's to-do: %+v", res)
	}
	if res := call(leaderID, toolfold.DispatchTool, reuse(directionTodo)); res.IsError {
		t.Fatalf("a direction could not dispatch its existing to-do: %+v", res)
	}
	select {
	case row := <-store.plans:
		var tasks []assistant.PlanTask
		if err := json.Unmarshal(row.Tasks, &tasks); err != nil || row.Conversation != leaderID ||
			len(tasks) != 1 || tasks[0].ReuseTodo != directionTodo {
			t.Fatalf("persisted direction plan: %s (%v)", row.Tasks, err)
		}
	default:
		t.Fatal("no direction plan was persisted")
	}
	if res := call(leaderID, "schedule_routine", json.RawMessage(`{"every":"1m","prompt":"Check"}`)); !res.IsError ||
		!strings.Contains(res.Content[0].Text, "use a duration") {
		t.Fatalf("advanced direction interval did not reach the follow-up handler: %+v", res)
	}
	if res := call(leaderID, "schedule_followup", json.RawMessage(`{"at":"30m","prompt":"Check","every":"1h"}`), true); !res.IsError ||
		!strings.Contains(res.Content[0].Text, "schedule_routine") {
		t.Fatalf("compact direction scheduling accepted recurrence: %+v", res)
	}
	if res := call(leaderID, toolfold.AdvancedSendTool, json.RawMessage(`{"machine":"box","session_id":"s1","text":"Check","wait_seconds":-1}`)); !res.IsError ||
		!strings.Contains(res.Content[0].Text, "wait_seconds must be a nonnegative integer") {
		t.Fatalf("advanced direction send did not reach its original handler: %+v", res)
	}
	visibilityChange := httptest.NewRequest(http.MethodPut, assistantwire.ToolVisibilityRoute,
		strings.NewReader(`{"tool_visibility":{"roles":{"main":{"denylist":["schedule_followup"]}}}}`)).WithContext(ctx)
	visibilityChange.Header.Set(assistantwire.RoleHeader, "full")
	w := httptest.NewRecorder()
	svc.ServeHTTP(w, visibilityChange)
	if w.Code != http.StatusOK {
		t.Fatalf("change visibility: %d %s", w.Code, w.Body)
	}
	if reply := list(mainID, true, true); !hasTool(reply, toolfold.AdvancedSendTool, true) || hasTool(reply, "schedule_followup", false) {
		t.Fatal("live owner policy did not update the listed compact tools")
	}
	if res := call("main-session", toolfold.AdvancedSendTool, json.RawMessage(`{"machine":"box","session_id":"s1","text":"Check","wait_seconds":-1}`)); !res.IsError ||
		!strings.Contains(res.Content[0].Text, "wait_seconds must be a nonnegative integer") {
		t.Fatalf("advanced agent send did not reach its original handler: %+v", res)
	}
	if res := call("main-session", "schedule_routine", json.RawMessage(`{"at":"30m","prompt":"Check"}`)); !res.IsError {
		t.Fatalf("advanced routine bypassed owner denial of schedule_followup: %+v", res)
	}
	setManagerJSON(t, h, "assistant.sota_tool_surface", false)
	for _, session := range []string{mainID, leaderID} {
		rolledBack := list(session, true, true)
		if rolledBack.SOTASurface || hasTool(rolledBack, toolfold.DispatchTool, false) || !hasTool(rolledBack, "task_plan", false) {
			t.Fatalf("switch-off did not restore the legacy surface for %s", session)
		}
		if res := call(session, toolfold.DispatchTool, args); !res.IsError {
			t.Fatalf("rolled-back task_dispatch was accepted for %s: %+v", session, res)
		}
	}
}
