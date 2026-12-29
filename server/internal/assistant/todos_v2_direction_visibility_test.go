//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTodosV2DirectionVisibilityPrecedenceAndInheritance(t *testing.T) {
	base := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	directions := map[string]string{"dir_a": "Alpha", "dir_b": "Beta", "dir_c": "Gamma"}
	items := []listedTodo{
		{Todo: Todo{ID: "explicit_wins", DirectionID: " dir_c ", Supervision: &Supervision{Supervisor: "dir_a"}, Origin: "dir_b", PartOf: "sup_parent", CreatedAt: base}},
		{Todo: Todo{ID: "sup_wins", Supervision: &Supervision{Supervisor: "dir_a"}, Origin: "dir_b", PartOf: "origin_parent", CreatedAt: base}},
		{Todo: Todo{ID: "origin_wins", Supervision: &Supervision{Supervisor: "conv_main"}, Origin: "dir_b", PartOf: "sup_parent", CreatedAt: base}},
		{Todo: Todo{ID: "sup_parent", Supervision: &Supervision{Supervisor: "dir_a"}, CreatedAt: base}}, {Todo: Todo{ID: "origin_parent", Origin: "dir_b", CreatedAt: base}},
		{Todo: Todo{ID: "mid_undirected", PartOf: "sup_parent", CreatedAt: base}}, {Todo: Todo{ID: "leaf_inherited", PartOf: "mid_undirected", CreatedAt: base}},
		{Todo: Todo{ID: "cyc_empty_a", PartOf: "cyc_empty_b", CreatedAt: base}}, {Todo: Todo{ID: "cyc_empty_b", PartOf: "cyc_empty_a", CreatedAt: base}},
		{Todo: Todo{ID: "cyc_dir_a", DirectionID: "dir_a", PartOf: "cyc_dir_b", CreatedAt: base}}, {Todo: Todo{ID: "cyc_dir_b", PartOf: "cyc_dir_a", CreatedAt: base}},
		{Todo: Todo{ID: "umbrella_unanimous", CreatedAt: base}}, {Todo: Todo{ID: "umbrella_child_1", PartOf: "umbrella_unanimous", Supervision: &Supervision{Supervisor: "dir_b"}, CreatedAt: base}},
		{Todo: Todo{ID: "umbrella_child_2", PartOf: "umbrella_unanimous", Origin: "dir_b", CreatedAt: base}}, {Todo: Todo{ID: "umbrella_sibling_undirected", PartOf: "umbrella_unanimous", CreatedAt: base}},
		{Todo: Todo{ID: "umbrella_grandchild_undirected", PartOf: "umbrella_sibling_undirected", CreatedAt: base}}, {Todo: Todo{ID: "umbrella_mixed", CreatedAt: base}},
		{Todo: Todo{ID: "mixed_child_a", PartOf: "umbrella_mixed", DirectionID: "dir_a", CreatedAt: base}}, {Todo: Todo{ID: "mixed_child_b", PartOf: "umbrella_mixed", DirectionID: "dir_b", CreatedAt: base}},
		{Todo: Todo{ID: "mixed_sibling_undirected", PartOf: "umbrella_mixed", CreatedAt: base}}, {Todo: Todo{ID: "umbrella_unknown_dir", CreatedAt: base}},
		{Todo: Todo{ID: "unknown_dir_child", PartOf: "umbrella_unknown_dir", DirectionID: "dir_unlisted", CreatedAt: base}},
	}
	want := map[string]string{
		"explicit_wins": "dir_c", "sup_wins": "dir_a", "origin_wins": "dir_b",
		"sup_parent": "dir_a", "origin_parent": "dir_b", "mid_undirected": "dir_a", "leaf_inherited": "dir_a",
		"cyc_empty_a": "", "cyc_empty_b": "", "cyc_dir_a": "dir_a", "cyc_dir_b": "dir_a",
		"umbrella_unanimous": "dir_b", "umbrella_child_1": "dir_b", "umbrella_child_2": "dir_b",
		"umbrella_sibling_undirected": "dir_b", "umbrella_grandchild_undirected": "dir_b",
		"umbrella_mixed": "", "mixed_child_a": "dir_a", "mixed_child_b": "dir_b", "mixed_sibling_undirected": "",
		"umbrella_unknown_dir": "", "unknown_dir_child": "dir_unlisted",
	}
	assertResolved := func(label string, got map[string]string) {
		t.Helper()
		for id, w := range want {
			if got[id] != w {
				t.Errorf("%s[%s] = %q, want %q", label, id, got[id], w)
			}
		}
		for id, g := range got {
			if _, ok := want[id]; !ok {
				t.Errorf("%s: unexpected key %s = %q", label, id, g)
			}
		}
	}
	s := withKnowledge(&Service{})
	assertResolved("resolveEffectiveDirections", s.directionOwners(items).resolveEffectiveDirections(items, directions))
	rev := slices.Clone(items)
	slices.Reverse(rev)
	assertResolved("resolveEffectiveDirections(reversed)", s.directionOwners(rev).resolveEffectiveDirections(rev, directions))
}

func TestTodosV2DetailInheritsDirectionOnlyFromVisibleAncestors(t *testing.T) {
	e := treeEnv(t)
	parent := e.task("Parent from a private space", func(todo *Todo) {
		todo.DirectionID = "conv_lead_a"
		todo.Agents = append(todo.Agents, TodoAgent{MachineID: "server", SessionID: "private", Cwd: identity.HealthDir("/home/owner")})
	})
	child := e.task("Child outside the private space", func(todo *Todo) { todo.PartOf, todo.directionStored = parent, false })
	public := e.task("Visible parent", func(todo *Todo) { todo.DirectionID = "conv_lead_b" })
	publicChild := e.task("Visible child", func(todo *Todo) { todo.PartOf, todo.directionStored = public, false })
	read := func(role, id string) (int, listedTodo) {
		t.Helper()
		w := doTopologyHTTP(e.s, role, http.MethodGet, "/api/v1/todos/"+id, "")
		var payload struct{ Todo listedTodo }
		requireSupervisionOK(t, json.Unmarshal(w.Body.Bytes(), &payload))
		return w.Code, payload.Todo
	}
	if code, _ := read(roleExtension, parent); code != http.StatusNotFound {
		t.Fatalf("private parent status = %d", code)
	}
	if code, row := read("", child); code != http.StatusOK || row.EffectiveDirectionName != "Android parity" {
		t.Fatalf("owner detail: status=%d direction=%q", code, row.EffectiveDirectionName)
	}
	if code, row := read(roleExtension, child); code != http.StatusOK || row.EffectiveDirectionID != "" || row.EffectiveDirectionName != "" {
		t.Fatalf("extension detail: status=%d direction=%q (%q)", code, row.EffectiveDirectionID, row.EffectiveDirectionName)
	}
	if code, row := read(roleExtension, publicChild); code != http.StatusOK || row.EffectiveDirectionName != "Push relay" {
		t.Fatalf("extension detail with visible parent: status=%d direction=%q", code, row.EffectiveDirectionName)
	}
}

func TestTodosV2DirectionVisibilityHTTPListPaginatedAndSingle(t *testing.T) {
	e := treeEnv(t)
	s := e.s
	setTodosV2Enabled(t, s, false)
	explicitParentID := e.task("Explicit parent", func(todo *Todo) { todo.DirectionID = "conv_lead_a" })
	inheritedChildID := e.task("Inherited child", func(todo *Todo) { todo.PartOf, todo.directionStored = explicitParentID, false })
	umbrellaID := e.task("Umbrella goal", func(todo *Todo) { todo.directionStored = false })
	umbrellaChildID := e.task("Umbrella directed child", func(todo *Todo) {
		todo.PartOf, todo.directionStored, todo.Supervision = umbrellaID, false, &Supervision{Supervisor: "conv_lead_b"}
	})
	umbrellaSiblingID := e.task("Umbrella undirected sibling", func(todo *Todo) { todo.PartOf, todo.directionStored = umbrellaID, false })
	mixedParentID := e.task("Mixed umbrella", func(todo *Todo) {})
	mixedChildAID := e.task("Mixed child A", func(todo *Todo) { todo.PartOf, todo.DirectionID = mixedParentID, "conv_lead_a" })
	mixedChildBID := e.task("Mixed child B", func(todo *Todo) { todo.PartOf, todo.DirectionID = mixedParentID, "conv_lead_b" })
	standaloneID := e.task("Standalone undirected", func(todo *Todo) {})
	getJSON := func(path string, dst any) {
		t.Helper()
		resp := doTodoHTTP(s, http.MethodGet, path, "")
		if resp.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, resp.Code, resp.Body.String())
		}
		if err := json.Unmarshal(resp.Body.Bytes(), dst); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
	}
	type wantDir struct{ id, name string }
	wantByID := map[string]wantDir{
		explicitParentID: {"conv_lead_a", "Android parity"}, inheritedChildID: {"conv_lead_a", "Android parity"},
		umbrellaID: {"conv_lead_b", "Push relay"}, umbrellaChildID: {"conv_lead_b", "Push relay"},
		umbrellaSiblingID: {"conv_lead_b", "Push relay"}, mixedParentID: {"", ""},
		mixedChildAID: {"conv_lead_a", "Android parity"}, mixedChildBID: {"conv_lead_b", "Push relay"}, standaloneID: {"", ""},
	}
	checkDir := func(label, id string, row listedTodo) {
		if want, ok := wantByID[id]; ok && (row.EffectiveDirectionID != want.id || row.EffectiveDirectionName != want.name) {
			t.Errorf("%s[%s]: got (%q, %q), want (%q, %q)", label, id, row.EffectiveDirectionID, row.EffectiveDirectionName, want.id, want.name)
		}
	}
	var onList struct {
		Todos []listedTodo                       `json:"todos"`
		Board *assistantwire.TodoBoardProjection `json:"board"`
	}
	getJSON("/api/v1/todos", &onList)
	failSupervisionIf(t, onList.Board == nil, "todos_v2=true expected board in GET /api/v1/todos")
	byID, boardDirOf := make(map[string]listedTodo, len(onList.Todos)), map[string]string{}
	for _, row := range onList.Todos {
		byID[row.ID] = row
	}
	for _, g := range onList.Board.DirectionGroups {
		for _, tid := range g.TodoIds {
			boardDirOf[string(tid)] = string(g.DirectionID)
		}
	}
	for id, want := range wantByID {
		row, ok := byID[id]
		failSupervisionIf(t, !ok, "missing todo %s in GET /api/v1/todos", id)
		checkDir("GET /api/v1/todos", id, row)
		if boardDirOf[id] != want.id {
			t.Errorf("board.direction_groups[%s] = %q, want %q", id, boardDirOf[id], want.id)
		}
	}
	var onBounded struct {
		Todos []listedTodo `json:"todos"`
	}
	getJSON("/api/v1/todos?closed_limit=1", &onBounded)
	for _, row := range onBounded.Todos {
		checkDir("bounded", row.ID, row)
	}
	seenPaged := map[string]listedTodo{}
	for cursor, page := "", 0; page < 10; page++ {
		path := "/api/v1/todos?limit=2"
		if cursor != "" {
			path += "&cursor=" + cursor
		}
		var pagePayload struct {
			Todos      []listedTodo `json:"todos"`
			NextCursor string       `json:"next_cursor"`
			HasMore    bool         `json:"has_more"`
		}
		getJSON(path, &pagePayload)
		for _, row := range pagePayload.Todos {
			seenPaged[row.ID] = row
		}
		if !pagePayload.HasMore {
			break
		}
		cursor = pagePayload.NextCursor
	}
	for id := range wantByID {
		if row, ok := seenPaged[id]; !ok {
			t.Fatalf("paginated walk missing todo %s", id)
		} else {
			checkDir("paginated", id, row)
		}
	}
	for _, id := range []string{inheritedChildID, umbrellaID, umbrellaSiblingID, mixedParentID, standaloneID} {
		var single struct {
			Todo listedTodo `json:"todo"`
		}
		getJSON("/api/v1/todos/"+id, &single)
		checkDir("GET /api/v1/todos", id, single.Todo)
	}
}

func TestTodosV2DirectionVisibilityTodoCreateAutoPopulate(t *testing.T) {
	ctx, e := context.Background(), treeEnv(t)
	s := e.s
	parentWithDirID := e.task("Parent with direction", func(todo *Todo) { todo.DirectionID = "conv_lead_b" })
	checkCreate := func(label, caller, want string, payload map[string]any) {
		t.Helper()
		if out, err := s.toolTodo(ctx, "mac", caller, "todo_create", todoUpdateArgs(t, payload)); err != nil {
			t.Fatalf("%s todo_create: %q %v", label, out, err)
		}
		created, ok := todoByTitle(s, payload["title"].(string))
		if !ok || created.DirectionID != want {
			t.Fatalf("%s: found=%v direction_id=%q, want %q", label, ok, created.DirectionID, want)
		}
	}
	checkCreate("legacy_leader", "conv_lead_a", "conv_lead_a", map[string]any{"title": "Legacy leader create"})
	checkCreate("legacy_piece", "conv_main", "conv_lead_b", map[string]any{"title": "Legacy piece create", "part_of": parentWithDirID})
	setTodosV2Enabled(t, s, true)
	checkCreate("v2_leader_default", "conv_lead_a", "conv_lead_a", map[string]any{"title": "V2 leader default"})
	checkCreate("v2_leader_explicit", "conv_lead_a", "conv_lead_b", map[string]any{"title": "V2 leader explicit", "direction_id": "conv_lead_b"})
	checkCreate("v2_piece_inherit", "conv_main", "conv_lead_b", map[string]any{"title": "V2 piece inherit", "part_of": parentWithDirID})
	checkCreate("v2_piece_explicit", "conv_main", "conv_lead_a", map[string]any{"title": "V2 piece explicit", "part_of": parentWithDirID, "direction_id": "conv_lead_a"})
	checkCreate("v2_main_plain", "conv_main", "", map[string]any{"title": "V2 main plain"})
}

func todoUpdateArgs(t *testing.T, fields map[string]any) json.RawMessage {
	t.Helper()
	return mustMarshalJSON(t, fields)
}

func backlogIDs(s *Service, self string) []string {
	list, _, _ := s.collectSupervisorBacklog(context.Background(), self, "")
	ids := make([]string, 0, len(list))
	for _, t := range list {
		ids = append(ids, t.ID)
	}
	slices.Sort(ids)
	return ids
}

func mustContainsAll(t *testing.T, got string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		failSupervisionIf(t, !strings.Contains(got, want), "%q missing %q", got, want)
	}
}

func mustEditDir(t *testing.T, s *Service, id, dir string) {
	t.Helper()
	requireSupervisionOK(t, supervisionEditError(s.editTodo(t.Context(), id, db.TodoEdit{DirectionID: &dir})))
}

func assertReviewAuth(t *testing.T, s *Service, id, allowed string, rejected ...string) {
	t.Helper()
	args := todoUpdateArgs(t, map[string]any{
		"todo_id": id, "verdict": reviewAccepted, "note": "Verified.",
		"checks": []map[string]any{{"criterion": "Checks pass", "met": true, "evidence": "go test passed"}},
	})
	for _, caller := range rejected {
		if out, err := s.toolTaskReview(t.Context(), caller, args); err == nil || !strings.Contains(err.Error(), "was not handed out from this conversation") {
			t.Fatalf("caller %s review on %s: out=%q err=%v, want rejection", caller, id, out, err)
		}
	}
	if allowed != "" {
		if out, err := s.toolTaskReview(t.Context(), allowed, args); err != nil || todoNow(s, id).DoneAt == nil {
			t.Fatalf("%s task_review on %s: %q %v (done=%v)", allowed, id, out, err, todoNow(s, id).DoneAt)
		}
	}
}

func TestTodoDirectionLabelAloneBelongsToItsLead(t *testing.T) {
	ctx, base := context.Background(), time.Date(2026, 12, 4, 14, 0, 0, 0, time.UTC)
	s, f, _, _ := newAutopullFixture(t, base, "lead1", "lead2")
	putTestTodo(s, &Todo{ID: "t_label", Title: "Add parser tests", DirectionID: "lead1", Origin: "lead2", CreatedAt: base})
	if got := backlogIDs(s, "lead1"); !slices.Equal(got, []string{"t_label"}) {
		t.Fatalf("lead1's backlog = %v, want [t_label]", got)
	}
	if got := backlogIDs(s, "lead2"); len(got) != 0 {
		t.Fatalf("opener's backlog still holds labelled to-do: %v", got)
	}
	if got := s.autopullIdleDirectionsTick(ctx); got != 1 || f.sentTo("lead1") != 1 || f.sentTo("lead2") != 0 {
		t.Fatalf("autopull woke %d (lead1 %d, lead2 %d), want lead1 only", got, f.sentTo("lead1"), f.sentTo("lead2"))
	}
	if text, _ := f.lastSend(t)["text"].(string); !strings.Contains(text, "[t_label]") {
		t.Fatalf("wake does not offer labelled to-do:\n%s", text)
	}
	mine := json.RawMessage(`{"conversation_id":"self"}`)
	if out, err := s.toolTodoListFor(ctx, "lead1", mine); err != nil || !strings.Contains(out, "t_label") {
		t.Fatalf("lead1 list: %q %v", out, err)
	}
	putTestTodo(s, &Todo{ID: "t_other", Title: "Add lexer tests", DirectionID: "lead1", Origin: "main1", CreatedAt: base})
	if out, err := s.toolTodoListFor(ctx, "lead2", mine); err != nil || strings.Contains(out, "t_other") {
		t.Fatalf("lead2 list shows another direction's to-do: %q %v", out, err)
	}
	if _, err := s.reusableTodo(ctx, "lead1", "t_other", false); err != nil {
		t.Fatalf("lead cannot take labelled to-do: %v", err)
	}
	_, err := s.reusableTodo(ctx, "lead2", "t_other", false)
	failSupervisionIf(t, err == nil || strings.Contains(err.Error(), "leave todo_id out"), "unexpected refusal: %v", err)
	mustContainsAll(t, err.Error(), "The direction lead lead1 holds it", "transfer_supervision", "do not open another to-do")
	putTestTodo(s, &Todo{ID: "t_led", Title: "Add scanner tests", DirectionID: "lead1", Origin: "main1", Supervision: &Supervision{Supervisor: "lead2"}, CreatedAt: base})
	if _, err := s.reusableTodo(ctx, "lead1", "t_led", false); err == nil || !strings.Contains(err.Error(), "The direction lead lead2 holds it") {
		t.Fatalf("label overrode supervisor: %v", err)
	}
	if got := backlogIDs(s, "lead2"); !slices.Equal(got, []string{"t_led"}) {
		t.Fatalf("supervisor backlog = %v, want [t_led]", got)
	}
}

func mustTodoFrom(t *testing.T, s *Service, title, origin string) Todo {
	t.Helper()
	todo, err := s.createTodo(t.Context(), title, "", origin, "")
	requireSupervisionOK(t, err)
	return todo
}

func mustUpdateTodo(t *testing.T, s *Service, machine, self string, fields map[string]any) string {
	t.Helper()
	out, err := s.toolTodoUpdate(t.Context(), machine, self, todoUpdateArgs(t, fields))
	failSupervisionIf(t, err != nil, "todo_update(%s, %v): %q %v", self, fields, out, err)
	return out
}

func TestTaskPlanOnLabelledTodoMakesTheLeadItsSupervisor(t *testing.T) {
	s, _ := transferEnv(t)
	todo := mustTodoFrom(t, s, "Fix the login crash", "conv1")
	mustEditDir(t, s, todo.ID, "lead0001")
	raw := todoUpdateArgs(t, map[string]any{"tasks": []map[string]any{{
		"todo_id": todo.ID, "title": "Fix the login crash", "prompt": "Fix the login crash and add a test", "machine": "box",
		"cwd": "/code/app", "readonly": true, "why": "the repository is on box", "done_when": []string{"PR merged to main"}, "expect_minutes": 30,
	}}})
	if out, err := s.toolTaskPlan(t.Context(), "lead0001", raw); err != nil {
		t.Fatalf("lead plan on labelled to-do: %s %v", out, err)
	}
	waitFor(t, "the task's Agent", func() bool { return len(todoNow(s, todo.ID).Agents) == 1 })
	if got := todoNow(s, todo.ID); got.Supervision == nil || got.Supervision.Supervisor != "lead0001" || todoCount(s) != 1 {
		t.Fatalf("after lead took it: supervision %+v, %d to-dos", got.Supervision, todoCount(s))
	}
}

func TestTaskPlanAndTransferSupervisionTaskReviewAuth(t *testing.T) {
	t.Run("todo_create then task_plan(todo_id) backfills origin and lets lead review", func(t *testing.T) {
		s, f := transferEnv(t)
		ctx := t.Context()
		if out, err := s.toolTodoCreate(ctx, "server", "conv1", todoUpdateArgs(t, map[string]any{"title": "Fix queue stall", "direction_id": "lead0001"})); err != nil {
			t.Fatalf("todo_create: %q %v", out, err)
		}
		todo, _ := todoByTitle(s, "Fix queue stall")
		failSupervisionIf(t, todo.Origin != "" || todo.DirectionID != "lead0001", "created todo: origin=%q dir=%q", todo.Origin, todo.DirectionID)
		plan := todoUpdateArgs(t, map[string]any{"tasks": []map[string]any{{
			"todo_id": todo.ID, "title": "Fix queue stall", "prompt": "Fix the stall and run tests", "machine": "box",
			"cwd": "/code/app", "readonly": true, "why": "the repository is on box", "done_when": []string{"Checks pass"}, "expect_minutes": 30,
		}}})
		if out, err := s.toolTaskPlan(ctx, "lead0001", plan); err != nil {
			t.Fatalf("task_plan(todo_id): %q %v", out, err)
		}
		waitFor(t, "dispatched agent", func() bool { return len(todoNow(s, todo.ID).Agents) == 1 })
		got := todoNow(s, todo.ID)
		failSupervisionIf(t, got.Origin != "lead0001" || got.Supervision == nil || got.Supervision.Supervisor != "lead0001", "after task_plan(todo_id): origin=%q sup=%+v", got.Origin, got.Supervision)
		f.setSessions("box", proto.Session{MachineID: "box", SessionID: got.Agents[0].SessionID, Status: proto.StatusIdle})
		requireSupervisionOK(t, supervisionEditError(s.reportToSupervisor(ctx, "box", got.Agents[0].SessionID, json.RawMessage(`{"kind":"done","text":"Checks passed","findings":[]}`), time.Now())))
		assertReviewAuth(t, s, todo.ID, "lead0001", "conv1", "lead0002", "side0001")
	})
	t.Run("transfer_supervision unblocks legacy empty-origin and new supervisor review", func(t *testing.T) {
		s, f := transferEnv(t)
		ctx := t.Context()
		makeLegacy := func(sid string) Todo {
			td := onBoxTask(t, s, sid, "", false)
			mustEditDir(t, s, td.ID, "lead0001")
			requireSupervisionOK(t, s.superviseTodo(ctx, td.ID, "lead0001", []string{"Checks pass"}, 30, "plan"))
			f.setSessions("box", proto.Session{MachineID: "box", SessionID: sid, Status: proto.StatusIdle})
			return todoNow(s, td.ID)
		}
		selfRepair := makeLegacy("leg0001")
		mustUpdateTodo(t, s, "server", "lead0001", map[string]any{"id": selfRepair.ID, "conversation_id": "self", "transfer_supervision": true})
		if got := todoNow(s, selfRepair.ID); got.Origin != "lead0001" || got.Supervision.Supervisor != "lead0001" {
			t.Fatalf("after self-repair: origin=%q sup=%+v", got.Origin, got.Supervision)
		}
		assertReviewAuth(t, s, selfRepair.ID, "lead0001", "conv1", "lead0002", "side0001")
		handoff := makeLegacy("leg0002")
		if _, err := s.toolTodoUpdate(ctx, "server", "lead0002", todoUpdateArgs(t, map[string]any{"id": handoff.ID, "direction_id": "lead0002", "transfer_supervision": true})); err == nil {
			t.Fatal("unrelated lead0002 transferred lead0001's legacy task")
		}
		mustUpdateTodo(t, s, "server", "lead0001", map[string]any{"id": handoff.ID, "direction_id": "lead0002", "transfer_supervision": true})
		if got := todoNow(s, handoff.ID); got.Origin != "lead0002" || got.Supervision.Supervisor != "lead0002" {
			t.Fatalf("after legacy handoff: origin=%q sup=%+v", got.Origin, got.Supervision)
		}
		assertReviewAuth(t, s, handoff.ID, "lead0002", "lead0001", "conv1", "side0001")
		ownerOwn := onBoxTask(t, s, "ownr0002", "", false, "Checks pass")
		assertReviewAuth(t, s, ownerOwn.ID, "", "conv1", "lead0001", "side0001")
	})
}

func TestTodoLabelledForOutsideDirectionIsNobodysBacklog(t *testing.T) {
	ctx, base := context.Background(), time.Date(2026, 12, 4, 14, 0, 0, 0, time.UTC)
	s, f, _, _ := newAutopullFixture(t, base, "lead1")
	setSettings(t, s, func(v *Settings) { v.Leaders = []string{"lead1", "dir_outside"} })
	setDirections(t, s, map[string]*directionowner.Direction{
		"lead1":       {By: directionowner.ByUser, Name: "Parser", At: base},
		"dir_outside": {By: directionowner.ByUser, Name: "Outside", At: base, Outside: &directionowner.DirectionOutside{MachineID: "server", SessionID: "agent-1"}},
	})
	putTestTodo(s, &Todo{ID: "t_out", Title: "Add parser tests", DirectionID: "dir_outside", Origin: "lead1", CreatedAt: base})
	if got := backlogIDs(s, "lead1"); len(got) != 0 {
		t.Fatalf("opener backlog holds outside-direction to-do: %v", got)
	}
	if got := s.autopullIdleDirectionsTick(ctx); got != 0 || f.sent() != 0 {
		t.Fatalf("autopull woke %d (%d sends) for outside-direction to-do", got, f.sent())
	}
}

func TestTodoUpdateTransferSupervision(t *testing.T) {
	label := func(id, dir string, transfer bool) map[string]any {
		return map[string]any{"id": id, "direction_id": dir, "transfer_supervision": transfer}
	}
	t.Run("the label alone leaves the supervisor and says so", func(t *testing.T) {
		s, _ := transferEnv(t)
		task := onBoxTask(t, s, "work0001", "conv1", false, "Checks pass")
		out := mustUpdateTodo(t, s, "server", "conv1", map[string]any{"id": task.ID, "direction_id": "lead0001"})
		if got := todoNow(s, task.ID); got.DirectionID != "lead0001" || got.Supervision.Supervisor != "conv1" || taskCardWake(s, "lead0001", task.ID) != "" {
			t.Fatalf("label-only update moved supervision: %+v", got.Supervision)
		}
		mustContainsAll(t, out, "Still supervised by the main conversation (conv1).", "Direction lead0001 will not pull it and cannot take it.", "To hand it to lead0001 call again with transfer_supervision=true.")
		out = mustUpdateTodo(t, s, "server", "conv1", map[string]any{"id": task.ID, "transfer_supervision": true})
		failSupervisionIf(t, strings.Contains(out, "Still supervised") || strings.Contains(out, "not transferred"), "transfer to current label: %q", out)
		if got := todoNow(s, task.ID); got.Supervision.Supervisor != "lead0001" || got.DirectionID != "lead0001" || taskCardWake(s, "lead0001", task.ID) != wakeActive {
			t.Fatalf("lead did not get task: %+v", got.Supervision)
		}
	})
	t.Run("the main conversation hands a task over and takes it back", func(t *testing.T) {
		s, f := transferEnv(t)
		ctx := t.Context()
		task := onBoxTask(t, s, "work0001", "conv1", false, "Checks pass")
		f.mu.Lock()
		callsBefore := len(f.calls)
		f.mu.Unlock()
		out := mustUpdateTodo(t, s, "server", "conv1", label(task.ID, "lead0001", true))
		failSupervisionIf(t, !strings.HasPrefix(out, "Updated: ") || strings.Contains(out, "Still supervised"), "hand-over: %q", out)
		if got := todoNow(s, task.ID); got.Supervision.Supervisor != "lead0001" || got.Supervision.SupervisorSource != "explicit" || got.DirectionID != "lead0001" ||
			got.Origin != "conv1" || len(got.Agents) != 1 || taskCardWake(s, "lead0001", task.ID) != wakeActive {
			t.Fatalf("after hand-over: %+v", got)
		}
		requireSupervisionEqual(t, s.digestTo(ctx, s.settings(ctx), superviseSignal{Todo: task.ID, Kind: sigStalled}), "lead0001", "supervision goes to %s, want lead0001")
		mustUpdateTodo(t, s, "server", "conv1", label(task.ID, "", true))
		if got := todoNow(s, task.ID); got.Supervision.Supervisor != "conv1" || got.DirectionID != "" {
			t.Fatalf("after hand-back: label %q, %+v", got.DirectionID, got.Supervision)
		}
		assertNoAgentControlCalls(t, f, callsBefore)
	})
	t.Run("a lead hands over its own task", func(t *testing.T) {
		s, f := transferEnv(t)
		task := onBoxTask(t, s, "leadw001", "lead0001", false, "Checks pass")
		mustUpdateTodo(t, s, "server", "lead0001", label(task.ID, "lead0002", true))
		if got := todoNow(s, task.ID); got.Supervision.Supervisor != "lead0002" || got.DirectionID != "lead0002" {
			t.Fatalf("after lead hand-over: label %q, %+v", got.DirectionID, got.Supervision)
		}
		f.setSessions("box", proto.Session{MachineID: "box", SessionID: "leadw001", Status: proto.StatusIdle})
		assertReviewAuth(t, s, task.ID, "lead0002", "lead0001", "conv1", "side0001")
	})
	t.Run("refusals write nothing", func(t *testing.T) {
		for _, tc := range []struct {
			name, self, session, origin string
			fields                      map[string]any
			wants                       []string
		}{
			{"a lead on main's task", "lead0001", "work0001", "conv1", map[string]any{"direction_id": "lead0001", "notes": "mine now", "transfer_supervision": true}, []string{"supervised by the main conversation (conv1)", "only the main conversation or the owner can move it"}},
			{"a lead on another lead's task", "lead0001", "lead2001", "lead0002", map[string]any{"direction_id": "lead0001", "transfer_supervision": true}, []string{"supervised by the direction lead lead0002", "only that supervisor, the main conversation, or the owner can move it"}},
			{"neither main nor lead", "side0001", "sidew001", "side0001", map[string]any{"direction_id": "lead0001", "notes": "take it", "transfer_supervision": true}, []string{"only the main conversation or a supervisor transfers supervision", "nothing changed"}},
			{"owner's own to-do", "conv1", "ownr0001", "", map[string]any{"direction_id": "lead0001", "transfer_supervision": true}, []string{"is the owner's own: it stays theirs"}},
			{"no label to go by", "conv1", "work0001", "conv1", map[string]any{"transfer_supervision": true}, []string{"is filed under no direction", "direction_id"}},
			{"non-current direction", "conv1", "work0001", "conv1", map[string]any{"direction_id": "side0001", "transfer_supervision": true}, []string{`direction_id "side0001" is not a current direction`}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s, f := transferEnv(t)
				task := onBoxTask(t, s, tc.session, tc.origin, false, "Checks pass")
				before, sends := taskLedger(t, s, "conv1", "lead0001", "lead0002", "side0001"), f.sent()
				tc.fields["id"] = task.ID
				out, err := s.toolTodoUpdate(t.Context(), "server", tc.self, todoUpdateArgs(t, tc.fields))
				failSupervisionIf(t, err == nil, "accepted: %q, want refusal %v", out, tc.wants)
				mustContainsAll(t, err.Error(), tc.wants...)
				failSupervisionIf(t, taskLedger(t, s, "conv1", "lead0001", "lead0002", "side0001") != before || f.sent() != sends, "refused transfer mutated ledger or woke a conversation")
			})
		}
	})
	t.Run("a to-do with no ledger gets none", func(t *testing.T) {
		s, _ := transferEnv(t)
		todo := mustTodoFrom(t, s, "Sketch the release notes", "lead0002")
		out := mustUpdateTodo(t, s, "server", "conv1", label(todo.ID, "lead0001", true))
		if got := todoNow(s, todo.ID); got.Supervision != nil || got.DirectionID != "lead0001" || taskCardWake(s, "lead0001", todo.ID) != "" {
			t.Fatalf("transfer made ledger for unassigned to-do: %+v", got)
		}
		mustContainsAll(t, out, "This to-do has no supervision ledger, so there was none to transfer.", "It belongs to direction lead0001 by its label: lead0001 pulls it and can take it.")
		out = mustUpdateTodo(t, s, "server", "conv1", map[string]any{"id": todo.ID, "direction_id": ""})
		mustContainsAll(t, out, "This to-do has no supervision ledger. It now belongs to the direction lead lead0002 by the conversation that opened it.")
		if got := todoNow(s, todo.ID); got.DirectionID != "" || got.Supervision != nil {
			t.Fatalf("after clearing label: %+v", got)
		}
	})
	t.Run("notes-only update adds no ownership lines", func(t *testing.T) {
		s, _ := transferEnv(t)
		task := onBoxTask(t, s, "work0001", "conv1", false, "Checks pass")
		mustEditDir(t, s, task.ID, "lead0001")
		if out := mustUpdateTodo(t, s, "server", "conv1", map[string]any{"id": task.ID, "notes": "checked"}); strings.Count(out, "\n") != 1 || !strings.Contains(out, "\nStatus the owner sees: ") {
			t.Fatalf("notes update: %q", out)
		}
	})
}

func TestTodoUpdateTransferClearsTheRoomBeforeTheLeadIsWoken(t *testing.T) {
	s, f := transferEnv(t)
	ctx := t.Context()
	task := onBoxTask(t, s, "work0001", "conv1", false, "Checks pass")
	room := "conv1"
	requireSupervisionOK(t, supervisionEditError(s.editTodo(ctx, task.ID, db.TodoEdit{ConversationID: &room})))
	mustContainsAll(t, mustUpdateTodo(t, s, "server", "conv1", map[string]any{"id": task.ID, "direction_id": "lead0001"}),
		`Still tied to conversation conv1's room. lead0001 cannot list it with conversation_id="self". To untie, pass conversation_id="".`)
	type seen struct{ room, label string }
	woken := make(chan seen, 1)
	f.mu.Lock()
	f.onTell = func() {
		if taskCardWake(s, "lead0001", task.ID) == "" {
			return
		}
		cur := todoNow(s, task.ID)
		select {
		case woken <- seen{cur.ConversationID, cur.DirectionID}:
		default:
		}
	}
	f.mu.Unlock()
	out := mustUpdateTodo(t, s, "server", "conv1", map[string]any{"id": task.ID, "conversation_id": "", "transfer_supervision": true})
	f.mu.Lock()
	f.onTell = nil
	f.mu.Unlock()
	failSupervisionIf(t, strings.Contains(out, "Still tied"), "transfer with room cleared: %q", out)
	if got := todoNow(s, task.ID); got.ConversationID != "" || got.Supervision.Supervisor != "lead0001" || taskCardWake(s, "lead0001", task.ID) != wakeActive {
		t.Fatalf("after call: room %q, %+v", got.ConversationID, got.Supervision)
	}
	select {
	case at := <-woken:
		failSupervisionIf(t, at.room != "" || at.label != "lead0001", "lead woken while tied to room %q (label %q)", at.room, at.label)
	default:
	}
	if list, err := s.toolTodoListFor(ctx, "lead0001", json.RawMessage(`{"conversation_id":"self"}`)); err != nil || !strings.Contains(list, task.ID) {
		t.Fatalf("new lead's list: %q %v", list, err)
	}
}

func healthLeadEnv(t *testing.T) (*Service, *fakeHub, Todo) {
	t.Helper()
	ctx := t.Context()
	s, f, _ := infoUseService(t)
	f.setHello(func(h *Hello) { h.Assistant.MachineID, h.Assistant.Machines = "qa-machine", []string{"qa-machine"} })
	setSettings(t, s, func(v *Settings) {
		v.Main, v.Leaders, v.MachineID = "qa-main-chat", []string{"qa-health-1", "qa-lead-2"}, "qa-machine"
	})
	f.setSessions("qa-machine", proto.Session{SessionID: "qa-health-1", MachineID: "qa-machine", Assistant: true, Space: SpaceHealth},
		proto.Session{SessionID: "qa-lead-2", MachineID: "qa-machine", Assistant: true},
		proto.Session{SessionID: "qa-main-chat", MachineID: "qa-machine", Assistant: true})
	failSupervisionIf(t, !s.selfPolicy(ctx, "qa-health-1").ConfirmsOutbound(), "fixture did not install isolated track policy")
	todo := mustTodoFrom(t, s, "Sample follow-up", "qa-health-1")
	requireSupervisionOK(t, s.superviseTodo(ctx, todo.ID, "qa-health-1", []string{"Checks pass"}, 30))
	return s, f, todoNow(s, todo.ID)
}

func storedTodos(t *testing.T, s *Service) string {
	t.Helper()
	s.todos.mu.RLock()
	todos := make([]Todo, 0, len(s.todos.todos))
	for _, td := range s.todos.todos {
		todos = append(todos, copyTodoLocked(td))
	}
	s.todos.mu.RUnlock()
	slices.SortFunc(todos, func(a, b Todo) int { return strings.Compare(a.ID, b.ID) })
	b, err := json.Marshal(todos)
	requireSupervisionOK(t, err)
	return string(b)
}

func TestTodoUpdateTransferDeclinedOnTheCardChangesNothing(t *testing.T) {
	s, f, todo := healthLeadEnv(t)
	ctx := context.Background()
	before, sends := storedTodos(t, s), f.sent()
	answerOutboundIn(t, s, "qa-health-1", "todo_update", todo.Title, "", false)
	out, err := s.toolTodoUpdate(ctx, "qa-machine", "qa-health-1", todoUpdateArgs(t, map[string]any{
		"id": todo.ID, "direction_id": "qa-lead-2", "notes": "over to you", "transfer_supervision": true}))
	failSupervisionIf(t, err == nil && (strings.HasPrefix(out, "Updated: ") || out == ""), "declined update reported success: %q", out)
	failSupervisionIf(t, storedTodos(t, s) != before || f.sent() != sends || taskCardWake(s, "qa-lead-2", todo.ID) != "", "declined transfer mutated state or woke target: %q %v", out, err)
}

func TestTodoUpdateTransferStepFailingKeepsFieldsAndSaysSo(t *testing.T) {
	s, _, todo := healthLeadEnv(t)
	ctx := context.Background()
	done := make(chan struct{})
	go func() {
		defer close(done)
		card, ok := awaitCard(s)
		if !ok {
			t.Error("no card on the phone")
			return
		}
		if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool {
			v.Supervisor, v.SupervisorSource = "qa-main-chat", "explicit"
			return true
		}); err != nil {
			t.Error(err)
		}
		allow := true
		raw, _ := json.Marshal(proto.Resolution{Allow: &allow})
		if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: raw}); err != nil {
			t.Error(err)
		}
	}()
	out := mustUpdateTodo(t, s, "qa-machine", "qa-health-1", map[string]any{
		"id": todo.ID, "direction_id": "qa-lead-2", "notes": "over to you", "transfer_supervision": true})
	<-done
	got := todoNow(s, todo.ID)
	if got.Notes != "over to you" || got.DirectionID != "qa-lead-2" || got.Supervision == nil ||
		got.Supervision.Supervisor != "qa-main-chat" || taskCardWake(s, "qa-lead-2", todo.ID) != "" {
		t.Fatalf("unexpected state after blocked move: %+v", got)
	}
	mustContainsAll(t, out, "Updated: ", "Fields saved. Supervision was not transferred: the main conversation (qa-main-chat) took it over in the meantime.", "The main conversation (qa-main-chat) still supervises it.")
	failSupervisionIf(t, strings.Contains(out, "transfer_supervision=true"), "receipt repeats hand-over advice after transfer failure: %q", out)
}

func TestTodoDirectionLabelMustBeACurrentDirection(t *testing.T) {
	const want = `is not a current direction`
	for _, ghost := range []string{"ghost001", "side0001"} {
		t.Run(ghost, func(t *testing.T) {
			s, _ := transferEnv(t)
			ctx := t.Context()
			todo := mustTodoFrom(t, s, "Keep me", "conv1")
			before := taskLedger(t, s, "conv1", "lead0001")
			if out, err := s.toolTodoCreate(ctx, "server", "conv1", todoUpdateArgs(t, map[string]any{"title": "Filed nowhere", "direction_id": ghost})); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("todo_create: %q %v", out, err)
			}
			if out, err := s.toolTodoUpdate(ctx, "server", "conv1", todoUpdateArgs(t, map[string]any{"id": todo.ID, "direction_id": ghost, "notes": "x"})); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("todo_update: %q %v", out, err)
			}
			plan := todoUpdateArgs(t, map[string]any{"tasks": []map[string]any{
				{"title": "First piece", "prompt": "Do the first piece and add a test", "machine": "box", "cwd": "/code/app", "readonly": true, "why": "the repository is on box", "done_when": []string{"PR merged to main"}, "expect_minutes": 30},
				{"title": "Second piece", "prompt": "Do the second piece and add a test", "machine": "box", "cwd": "/code/lib", "readonly": true, "why": "the repository is on box", "done_when": []string{"PR merged to main"}, "expect_minutes": 30, "direction_id": ghost},
			}})
			if out, err := s.toolTaskPlan(ctx, "conv1", plan); err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "task 2") {
				t.Fatalf("task_plan: %q %v", out, err)
			}
			if rr := reorganizeRequest(s, "full", `{"ids":["`+todo.ID+`"],"direction_id":"`+ghost+`"}`); rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), want) {
				t.Fatalf("reorganize: %d %s", rr.Code, rr.Body.String())
			}
			if taskLedger(t, s, "conv1", "lead0001") != before || todoCount(s) != 1 {
				t.Fatalf("refused label wrote something: %d to-dos", todoCount(s))
			}
			if items, _, _ := s.feed(ctx, "conv1", time.Time{}); len(items) != 0 {
				t.Fatalf("refused plan left a card: %+v", items)
			}
		})
	}
	s, _ := transferEnv(t)
	if out, err := s.toolTodoCreate(t.Context(), "server", "conv1", todoUpdateArgs(t, map[string]any{"title": "Filed under a direction", "direction_id": "lead0001"})); err != nil {
		t.Fatalf("todo_create current direction: %q %v", out, err)
	}
	todo, _ := todoByTitle(s, "Filed under a direction")
	mustUpdateTodo(t, s, "server", "conv1", map[string]any{"id": todo.ID, "direction_id": ""})
}

func TestEndedDirectionClearsLabelOnlyOpenTodos(t *testing.T) {
	s, _ := transferEnv(t)
	ctx := t.Context()
	file := func(title, origin, dir string) Todo {
		t.Helper()
		todo := mustTodoFrom(t, s, title, origin)
		mustEditDir(t, s, todo.ID, dir)
		return todo
	}
	open, closed, elsewhere := file("Filed and open", "conv1", "lead0001"), file("Filed and done", "conv1", "lead0001"), file("Filed elsewhere", "conv1", "lead0002")
	requireSupervisionOK(t, supervisionEditError(s.editTodo(ctx, closed.ID, todoDoneEdit(true))))
	led := onBoxTask(t, s, "leadw001", "lead0001", false, "Checks pass")
	setSettings(t, s, func(v *Settings) { v.Leaders = []string{"lead0002"} })
	requireSupervisionEqual(t, s.handBackDirectionTasks(ctx, "lead0001"), 1, "handed back %d supervised tasks, want 1")
	if got := todoNow(s, open.ID); got.DirectionID != "" || got.Supervision != nil {
		t.Fatalf("open to-do kept ended label: %+v", got)
	}
	if got := todoNow(s, closed.ID); got.DirectionID != "lead0001" {
		t.Fatalf("closed to-do lost direction: %q", got.DirectionID)
	}
	if got := todoNow(s, elsewhere.ID); got.DirectionID != "lead0002" {
		t.Fatalf("other direction to-do touched: %q", got.DirectionID)
	}
	if got := todoNow(s, led.ID); got.Supervision == nil || got.Supervision.Supervisor != "conv1" || got.DirectionID != "" {
		t.Fatalf("supervised task not handed back: label %q, %+v", got.DirectionID, got.Supervision)
	}
}

func TestDirectionUnassignedTodosSkipsWaitingAndPersonal(t *testing.T) {
	s, _ := transferEnv(t)
	ctx, base := t.Context(), time.Now().Add(-time.Hour)
	setDirections(t, s, map[string]*directionowner.Direction{"lead0001": {By: directionowner.ByUser, Name: "Parser", At: base}})
	for _, td := range []*Todo{
		{ID: "t_ready", Title: "Add parser tests", DirectionID: "lead0001", Origin: "conv1", CreatedAt: base},
		{ID: "t_wait_kind", Title: "Choose the grammar", DirectionID: "lead0001", Origin: "conv1", WaitingKind: db.WaitingKindOwnerDecision, CreatedAt: base},
		{ID: "t_wait_on", Title: "Vendor reply", DirectionID: "lead0001", Origin: "conv1", WaitingOn: "The vendor's answer", CreatedAt: base},
		{ID: "t_personal", Title: "Renew passport", DirectionID: "lead0001", Origin: "conv1", ItemType: db.ItemTypePersonal, CreatedAt: base},
	} {
		putTestTodo(s, td)
	}
	got := s.directionUnassignedTodos(ctx, "lead0001")
	mustContainsAll(t, got, "(t_ready)")
	for _, id := range []string{"t_wait_kind", "t_wait_on", "t_personal"} {
		failSupervisionIf(t, strings.Contains(got, id), "%s offered to scheduled turn:\n%s", id, got)
	}
}
