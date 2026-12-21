//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestHTTPPlanStartOverlapReturnsLocalizedUserMessageAndLink(t *testing.T) {
	s, f, _ := briefService(t, "Can you reproduce it with a rotated phone?")
	intent := "Reproduce the landscape login crash on a rotated phone"
	planArgs := briefTask(map[string]any{"title": intent, "prompt": intent, "owner_step": "outward"})

	// Plan is created open while no overlapping work exists yet.
	got, refused := tool(t, s, "task_plan", planArgs)
	planID := planIDRe.FindString(got)
	if refused || planID == "" {
		t.Fatalf("waiting plan: refused=%v got=%s", refused, got)
	}

	// Same work is then dispatched into an existing to-do.
	existing, err := s.createTodo(t.Context(), "Fix the landscape crash on login", "", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	mustDo(t, s.linkTodoAgent(t.Context(), existing.ID, "box", "previous", "login", "/code/other-worktree", "claude"))
	f.mu.Lock()
	f.dispatchMatch = similarityReply
	f.mu.Unlock()
	f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		return FeishuStatus{Ready: true, Enabled: true, PublicURL: "https://hub.example.com"}, nil
	})

	for _, tc := range []struct {
		lang       string
		wantSubstr string
	}{
		{"en", "This work may already be covered by “" + existing.Title + "”."},
		{"zh-Hans", "这项工作可能已由「" + existing.Title + "」处理。"}, // i18n-ignore: verifying localized server response
		{"ja", "この作業はすでに「" + existing.Title + "」で進めている可能性があります。"},
	} {
		t.Run(tc.lang, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/"+planID+"/start", strings.NewReader(`{}`))
			req.Header.Set("Accept-Language", tc.lang)
			rec := httptest.NewRecorder()
			s.ServeHTTP(rec, req)
			if rec.Code != http.StatusConflict {
				t.Fatalf("status = %d, want 409; body = %s", rec.Code, rec.Body.String())
			}
			var body struct {
				Error     string                          `json:"error"`
				Code      string                          `json:"code"`
				Retryable *bool                           `json:"retryable"`
				TodoID    string                          `json:"todo_id"`
				TodoTitle string                          `json:"todo_title"`
				TodoURL   string                          `json:"todo_url"`
				Conflicts []assistantwire.PlanTaskOverlap `json:"conflicts"`
				Plan      *TaskPlan                       `json:"plan"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode error body: %v (%s)", err, rec.Body.String())
			}
			if body.Code != "plan_overlap" {
				t.Fatalf("code = %q, want plan_overlap", body.Code)
			}
			if body.Retryable == nil || *body.Retryable {
				t.Fatalf("retryable = %v, want false", body.Retryable)
			}
			if body.TodoID != existing.ID || body.TodoTitle != existing.Title {
				t.Fatalf("todo link metadata = (%q, %q), want (%q, %q)", body.TodoID, body.TodoTitle, existing.ID, existing.Title)
			}
			wantURL := "https://hub.example.com/todos/" + existing.ID
			if body.TodoURL != wantURL {
				t.Fatalf("todo_url = %q, want %q", body.TodoURL, wantURL)
			}
			if len(body.Conflicts) != 1 || body.Conflicts[0].TaskIndex != 0 ||
				body.Conflicts[0].Certainty != assistantwire.PlanOverlapCertaintySuspected ||
				body.Conflicts[0].TodoID != wireids.TodoID(existing.ID) ||
				body.Conflicts[0].TodoTitle != existing.Title ||
				body.Conflicts[0].TodoURL != wantURL ||
				body.Conflicts[0].TodoState != assistantwire.PlanOverlapTodoStateWaiting {
				t.Fatalf("unexpected conflicts = %+v", body.Conflicts)
			}
			if body.Plan == nil || body.Plan.Start == nil || len(body.Plan.Start.Overlaps) != 1 || body.Plan.Start.Overlaps[0] != body.Conflicts[0] {
				t.Fatalf("unexpected refreshed plan.start.overlaps = %+v", body.Plan)
			}
			if body.Error != tc.wantSubstr {
				t.Fatalf("error = %q, want %q", body.Error, tc.wantSubstr)
			}
			for _, forbidden := range []string{existing.ID, "todo_", "agent_send", "continues", "distinct_from", "Nothing was dispatched"} {
				if strings.Contains(body.Error, forbidden) {
					t.Errorf("user-facing error leaked %q: %q", forbidden, body.Error)
				}
			}
		})
	}

	// GET /api/v1/task-plans reflects cached suspected overlap immediately after the 409 without rerunning LLM.
	getReq := httptest.NewRequest(http.MethodGet, "/api/v1/task-plans?conversation=conv1", nil)
	getRec := httptest.NewRecorder()
	s.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET /task-plans: %d %s", getRec.Code, getRec.Body.String())
	}
	var listResp struct {
		Plans []TaskPlan `json:"plans"`
	}
	if err := json.Unmarshal(getRec.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Plans) != 1 || listResp.Plans[0].Start == nil || len(listResp.Plans[0].Start.Overlaps) != 1 ||
		listResp.Plans[0].Start.Overlaps[0].Certainty != assistantwire.PlanOverlapCertaintySuspected {
		t.Fatalf("expected cached overlap on GET: %+v", listResp.Plans)
	}

	// Fallback relative URL when hub has no configured public_url.
	f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		return FeishuStatus{}, nil
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/"+planID+"/start", strings.NewReader(`{}`))
	req.Header.Set("Accept-Language", "en")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	var fallback struct {
		TodoURL string `json:"todo_url"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &fallback); err != nil {
		t.Fatal(err)
	}
	if fallback.TodoURL != "/todos/"+existing.ID {
		t.Fatalf("fallback todo_url = %q, want /todos/%s", fallback.TodoURL, existing.ID)
	}

	// Agent-facing task_plan refusal text must stay unchanged.
	agentRefusal, agentRefused := tool(t, s, "task_plan", planArgs)
	if !agentRefused {
		t.Fatalf("expected task_plan refusal, got %s", agentRefusal)
	}
	for _, want := range []string{existing.ID, existing.Title, "high overlap", "agent_send", "continues", "distinct_from", "Nothing was dispatched"} {
		if !strings.Contains(agentRefusal, want) {
			t.Errorf("agent-facing refusal lost %q: %s", want, agentRefusal)
		}
	}
}

// A plan whose repository link another open to-do took meanwhile: starting it over HTTP answers a localized,
// plain-language 409 plan_overlap with the task's link, on the database and on an in-memory store; the agent-facing
// task_plan refusal keeps its words.
func TestHTTPPlanStartRepositoryDuplicateOverlap(t *testing.T) {
	link := "https://github.com/example/project/issues/42"
	for _, tc := range []struct {
		name  string
		title bool // the user-facing error names the to-do's title
		setup func(t *testing.T) (s *Service, existing Todo, bind func())
	}{
		{"database", true, func(t *testing.T) (*Service, Todo, func()) {
			s, _, _, existing := repositoryDuplicateService(t)
			s.mainPlansWait = true
			return s, existing, func() { addRepositoryDuplicateLinks(t, s, existing.ID, link) }
		}},
		{"in memory", false, func(t *testing.T) (*Service, Todo, func()) {
			st := &fakeRepoDupStore{
				planMemStore: &planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}},
				links:        map[string][]string{},
			}
			s, _, _ := briefServiceOn(t, st, "Follow up on issue 42")
			existing, err := s.createTodo(t.Context(), "Repair the parser", "Existing work", "conv1", "")
			if err != nil {
				t.Fatal(err)
			}
			return s, existing, func() { st.links[existing.ID] = []string{link} }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, existing, bind := tc.setup(t)
			// Create an open waiting plan before the repository link is bound to the existing to-do.
			got, refused := tool(t, s, "task_plan", briefTask(map[string]any{
				"title":          "Follow up on issue 42",
				"prompt":         "Investigate " + link,
				"user_requested": true,
				"owner_step":     "outward",
			}))
			planID := planIDRe.FindString(got)
			if refused || planID == "" {
				t.Fatalf("waiting plan: refused=%v got=%s", refused, got)
			}
			bind()

			// User clicks Start over HTTP -> localized plain-language 409 plan_overlap with task link.
			req := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/"+planID+"/start", strings.NewReader(`{}`))
			req.Header.Set("Accept-Language", "zh-Hans")
			rec := httptest.NewRecorder()
			s.ServeHTTP(rec, req)
			if rec.Code != http.StatusConflict {
				t.Fatalf("status = %d, want 409; body = %s", rec.Code, rec.Body.String())
			}
			var body struct {
				Error     string `json:"error"`
				Code      string `json:"code"`
				TodoID    string `json:"todo_id"`
				TodoTitle string `json:"todo_title"`
				TodoURL   string `json:"todo_url"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if body.Code != "plan_overlap" || body.TodoID != existing.ID || body.TodoTitle != existing.Title || body.TodoURL != "/todos/"+existing.ID {
				t.Fatalf("unexpected overlap body: %+v", body)
			}
			if tc.title && !strings.Contains(body.Error, existing.Title) {
				t.Fatalf("error = %q, want title %q", body.Error, existing.Title)
			}
			for _, forbidden := range []string{existing.ID, "todo_", "agent_send", "continues", "distinct_from", "Nothing was dispatched"} {
				if strings.Contains(body.Error, forbidden) {
					t.Errorf("user-facing error leaked %q: %q", forbidden, body.Error)
				}
			}

			// Agent-facing task_plan refusal text remains unchanged.
			agentRefusal, agentRefused := tool(t, s, "task_plan", briefTask(map[string]any{
				"title":          "Another follow up on issue 42",
				"prompt":         "Investigate " + link,
				"user_requested": true,
			}))
			if !agentRefused {
				t.Fatalf("expected repository duplicate refusal, got %s", agentRefusal)
			}
			for _, want := range []string{existing.ID, existing.Title, link, "agent_send", "continues", "distinct_from", "Nothing was dispatched"} {
				if !strings.Contains(agentRefusal, want) {
					t.Errorf("agent-facing repository duplicate refusal lost %q: %s", want, agentRefusal)
				}
			}
		})
	}
}

func TestParentTodoWithRunningSubtaskRollsUpInBoardDetailAndSnapshotPostgres(t *testing.T) {
	e, _ := topologyPostgres(t)
	parent := e.create("Parent umbrella goal")
	child := createRequestAndPiece(t, e.s, "", "Running child work", "", parent.ID, nil)
	e.sessions("server", proto.Session{
		SessionID: "worker-1",
		Status:    proto.StatusWorking,
		State:     proto.StateWorking,
		Activity:  "Editing files",
	})
	e.must(http.MethodPut, "/api/v1/todos/"+child.ID+"/agents/server/worker-1", "")

	// List + board projection: parent must appear in working / in_progress, never todo.
	list := readTodoBoardForTest(t, e)
	pi := slices.IndexFunc(list.Todos, func(row listedTodo) bool { return row.ID == parent.ID })
	if pi < 0 {
		t.Fatalf("parent missing from list: %+v", list.Todos)
	}
	parentRow := list.Todos[pi]
	if parentRow.View == nil || parentRow.View.Phase != assistantwire.TodoPhaseWorking || parentRow.View.Section != assistantwire.TodoListSectionWorking {
		t.Fatalf("parent list view = %+v, want working/working", parentRow.View)
	}
	if list.Counts.InProgress != 1 || list.Counts.Sections.Of(assistantwire.TodoListSectionTodo) != 0 {
		t.Fatalf("list counts = %+v, want in_progress=1 todo=0", list.Counts)
	}
	if list.Board == nil {
		t.Fatal("expected board projection")
	}
	ipGroup := requireBoardStatusGroup(t, list.Board, boardSectionInProgress)
	if ipGroup.VisibleCount != 1 || ipGroup.Entries[0].TodoID.String() != parent.ID {
		t.Fatalf("in_progress group = %+v, want parent %s", ipGroup, parent.ID)
	}
	todoGroup := requireBoardStatusGroup(t, list.Board, boardSectionTodo)
	if todoGroup.VisibleCount != 0 {
		t.Fatalf("todo group = %+v, want 0 visible rows", todoGroup)
	}

	// Detail endpoint agrees with list.
	var detail struct{ Todo listedTodo }
	if err := json.Unmarshal(e.must(http.MethodGet, "/api/v1/todos/"+parent.ID, "").Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if detail.Todo.View == nil || detail.Todo.View.Phase != assistantwire.TodoPhaseWorking || detail.Todo.View.Section != assistantwire.TodoListSectionWorking {
		t.Fatalf("parent detail view = %+v, want working/working", detail.Todo.View)
	}

	// Snapshot reports parent as working rather than "not_started".
	snap := e.s.snapshotTasks(t.Context(), "")
	var parentState string
	for _, item := range snap {
		if item.ID == parent.ID {
			parentState = item.State
			break
		}
	}
	if parentState != taskStateLabel("working") {
		t.Fatalf("snapshot parent state = %q, want %q", parentState, taskStateLabel("working"))
	}
}

func TestSnapshotParentTodoRollsUpRunningAndWaitingSubtask(t *testing.T) {
	s, f := newQuietService(t)
	parent, err := s.createTodo(t.Context(), "Parent umbrella goal", "", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	child, err := s.createTodo(t.Context(), "Active subtask", "", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	s.todos.mu.Lock()
	s.todos.todos[child.ID].PartOf = parent.ID
	s.todos.mu.Unlock()
	mustDo(t, s.linkTodoAgent(t.Context(), child.ID, "box", "worker-1", "subtask agent", "/code/app", "claude"))
	f.setSessions("box", proto.Session{
		SessionID: "worker-1",
		MachineID: "box",
		Status:    proto.StatusWorking,
		State:     proto.StateWorking,
		Activity:  "Running checks",
	})

	snap := s.snapshotTasks(t.Context(), "")
	var parentState string
	for _, item := range snap {
		if item.ID == parent.ID {
			parentState = item.State
			break
		}
	}
	if parentState != taskStateLabel("working") {
		t.Fatalf("snapshot parent state = %q, want %q (not %q)", parentState, taskStateLabel("working"), taskStateLabel("not_started"))
	}
}

type fakeRepoDupStore struct {
	*planMemStore
	links map[string][]string
}

func (f *fakeRepoDupStore) TodoRepositories(_ context.Context, id string) (repository.TaskSet, error) {
	urls := f.links[id]
	if len(urls) == 0 {
		return repository.TaskSet{}, nil
	}
	var links []repository.TaskLink
	for _, u := range urls {
		links = append(links, repository.TaskLink{CanonicalURL: u})
	}
	return repository.TaskSet{
		Repositories: []repository.TaskRepository{{Links: links}},
	}, nil
}

func (f *fakeRepoDupStore) CreateTodoWithRepositories(context.Context, db.TodoRow, repository.CreateBindings) error {
	return nil
}

func (f *fakeRepoDupStore) SetTodoRepositories(context.Context, string, repository.SetInput) (repository.TaskSet, error) {
	return repository.TaskSet{}, nil
}

func (f *fakeRepoDupStore) UpdateTaskPlan(_ context.Context, id, from, to string, tasks json.RawMessage, at time.Time) (bool, error) {
	f.pmu.Lock()
	defer f.pmu.Unlock()
	p, ok := f.plans[id]
	if !ok || (from != "" && p.State != from) {
		return false, nil
	}
	p.State, p.Tasks, p.UpdatedAt = to, append([]byte(nil), tasks...), at
	f.plans[id] = p
	return true, nil
}

func (f *fakeRepoDupStore) SetTodoRepositoryLinks(context.Context, string, string, repository.LinksInput) (repository.TaskSet, error) {
	return repository.TaskSet{}, nil
}

func TestParentTodoWithRunningSubtaskRollsUpInBoardAndDetailInMemory(t *testing.T) {
	s, f := newQuietService(t)
	if out, bad := tool(t, s, "todo_create", map[string]any{"title": "Parent umbrella goal"}); bad {
		t.Fatal(out)
	}
	parent, ok := todoByTitle(s, "Parent umbrella goal")
	if !ok {
		t.Fatal("missing parent")
	}
	if out, bad := tool(t, s, "todo_create", map[string]any{"title": "Running child work", "part_of": parent.ID}); bad {
		t.Fatal(out)
	}
	child, ok := todoByTitle(s, "Running child work")
	if !ok {
		t.Fatal("missing child")
	}
	mustDo(t, s.linkTodoAgent(t.Context(), child.ID, "box", "worker-1", "subtask agent", "/code/app", "claude"))
	f.setSessions("box", proto.Session{
		SessionID: "worker-1",
		MachineID: "box",
		Status:    proto.StatusWorking,
		State:     proto.StateWorking,
		Activity:  "Editing files",
	})

	resp := doTodoHTTP(s, http.MethodGet, "/api/v1/todos", "")
	if resp.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos: %d %s", resp.Code, resp.Body.String())
	}
	var payload struct {
		Todos  []listedTodo                       `json:"todos"`
		Counts assistantwire.TodoCounts           `json:"counts"`
		Board  *assistantwire.TodoBoardProjection `json:"board"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	pi := slices.IndexFunc(payload.Todos, func(row listedTodo) bool { return row.ID == parent.ID })
	if pi < 0 {
		t.Fatalf("parent missing from list")
	}
	if v := payload.Todos[pi].View; v == nil || v.Phase != assistantwire.TodoPhaseWorking || v.Section != assistantwire.TodoListSectionWorking {
		t.Fatalf("parent view = %+v, want working/working", v)
	}
	if payload.Counts.InProgress != 1 || payload.Counts.Sections.Of(assistantwire.TodoListSectionTodo) != 0 {
		t.Fatalf("counts = %+v, want in_progress=1 todo=0", payload.Counts)
	}
	ipGroup := requireBoardStatusGroup(t, payload.Board, boardSectionInProgress)
	if ipGroup.VisibleCount != 1 || ipGroup.Entries[0].TodoID.String() != parent.ID {
		t.Fatalf("in_progress group = %+v, want parent %s", ipGroup, parent.ID)
	}
	todoGroup := requireBoardStatusGroup(t, payload.Board, boardSectionTodo)
	if todoGroup.VisibleCount != 0 {
		t.Fatalf("todo group = %+v, want 0 visible", todoGroup)
	}

	detailResp := doTodoHTTP(s, http.MethodGet, "/api/v1/todos/"+parent.ID, "")
	if detailResp.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos/{id}: %d %s", detailResp.Code, detailResp.Body.String())
	}
	var detail struct{ Todo listedTodo }
	if err := json.Unmarshal(detailResp.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if v := detail.Todo.View; v == nil || v.Phase != assistantwire.TodoPhaseWorking || v.Section != assistantwire.TodoListSectionWorking {
		t.Fatalf("parent detail view = %+v, want working/working", v)
	}
}

func TestPlanOverlapSameRequestFanOut(t *testing.T) {
	ctx := t.Context()
	service, _ := newQuietService(t)
	origin := briefRecord{Request: &BriefRequest{Conversation: "main", MessageID: "owner-turn", Via: []string{"main"}}}
	add := func(id, title, direction string) {
		t.Helper()
		todo, err := service.createTaskTodoAs(ctx, id, title, "", direction, "", "", "inbox_"+id, "", direction)
		if err != nil {
			t.Fatal(err)
		}
		if err := service.briefFor(ctx, origin, todo, nil, 0); err != nil {
			t.Fatal(err)
		}
	}
	add("todo_guide", "Update the guide", "docs")
	plan := &TaskPlan{ID: "plan_fanout", Conversation: "app", State: planOpen, Tasks: []PlanTask{{
		Title: "Fix login", DirectionID: "app", Brief: &TaskBrief{briefRecord: origin},
	}}}
	if _, _, err := service.resolvePlanStartOverlaps(ctx, plan, planOpen, nil, planStartOptions{}); err != nil || plan.Tasks[0].Skipped {
		t.Errorf("an independent direction blocked the start: %v", err)
	}
	linked := plan.Tasks[0]
	linked.InboxItem = "inbox_todo_guide"
	match := service.deterministicTaskOverlap(ctx, plan.Conversation, plan.ID, 0, linked, service.overlapCandidateTodos(ctx))
	if match == nil || !match.hardIdentity || match.overlap.Certainty != assistantwire.PlanOverlapCertaintyConfirmed {
		t.Fatal("the same Inbox item must still confirm a cross-direction overlap")
	}

	add("todo_tests", "Add regression tests", "app")
	add("todo_trace", "Trace the crash", "app")
	add("todo_build", "Check the build", "app")
	// Distinct subtasks split from the same user message must not trigger suspected overlap or require distinct_from.
	if _, _, err := service.resolvePlanStartOverlaps(ctx, plan, planOpen, nil, planStartOptions{}); err != nil {
		t.Errorf("distinct subtask from same request blocked start: %v", err)
	}
	if overlaps := service.planOverlaps(ctx, plan); len(overlaps) != 0 {
		t.Errorf("distinct subtask from same request flagged overlap: %+v", overlaps)
	}
	plan.Tasks[0].Title = "  UPDATE the  guide "
	plan.Tasks[0].DistinctFrom = nil
	if overlaps := service.planOverlaps(ctx, plan); len(overlaps) != 1 || overlaps[0].TodoID != "todo_guide" || overlaps[0].Certainty != assistantwire.PlanOverlapCertaintyConfirmed {
		t.Fatalf("matching title across directions must take precedence: %+v", overlaps)
	}
}

func TestPlanOverlapConfirmedActiveWorkingAndCrossRepoSuspected(t *testing.T) {
	ctx := t.Context()
	confirmOutbound := false

	t.Run("active working same scope is confirmed while different cwd stays suspected", func(t *testing.T) {
		s, f := newQuietService(t)
		existing, err := s.createTodo(ctx, "Fix 7 SSTD bugs", "", "conv1", "")
		if err != nil {
			t.Fatal(err)
		}
		mustDo(t, s.linkTodoAgent(ctx, existing.ID, "box", "sess-working", "Fix 7 SSTD bugs", "/code/app", "claude"))
		f.setSessions("box", proto.Session{SessionID: "sess-working", MachineID: "box", Status: proto.StatusWorking, State: proto.StateWorking})
		planFor := func(id, title, prompt, cwd string) *TaskPlan {
			t.Helper()
			plan := &TaskPlan{ID: id, Conversation: "conv1", State: planOpen, Tasks: []PlanTask{{
				Title: title, Prompt: prompt, Machine: "box", Cwd: cwd, ConfirmOutbound: &confirmOutbound,
			}}}
			mustDo(t, s.savePlan(ctx, plan))
			return s.planWithSpace(ctx, plan)
		}
		gotSame := planFor("plan_same_scope", "  fix  7 SSTD bugs ", "Fix the 7 bugs", "/code/app")
		if gotSame.Start == nil || len(gotSame.Start.Overlaps) != 1 {
			t.Fatalf("expected 1 overlap on same-scope plan, got %+v", gotSame.Start)
		}
		ov := gotSame.Start.Overlaps[0]
		if ov.Certainty != assistantwire.PlanOverlapCertaintyConfirmed || ov.TodoState != assistantwire.PlanOverlapTodoStateWorking || ov.TodoID != wireids.TodoID(existing.ID) {
			t.Fatalf("unexpected confirmed overlap = %+v", ov)
		}
		if len(gotSame.Start.Remember) != 0 {
			t.Fatalf("confirmed task must be excluded from Remember, got %+v", gotSame.Start.Remember)
		}

		gotCross := planFor("plan_cross_scope", "Fix 7 SSTD bugs", "Fix in another folder", "/code/other-repo")
		if gotCross.Start == nil || len(gotCross.Start.Overlaps) != 1 || gotCross.Start.Overlaps[0].Certainty != assistantwire.PlanOverlapCertaintySuspected {
			t.Fatalf("expected suspected overlap on cross-scope plan, got %+v", gotCross.Start)
		}
	})

	t.Run("recently done reusable is suspected and cancelled or failedStart never overlaps", func(t *testing.T) {
		s, f := newQuietService(t)
		doneTodo, err := s.createTodo(ctx, "Audit parser errors", "", "conv1", "")
		if err != nil {
			t.Fatal(err)
		}
		mustDo(t, s.linkTodoAgent(ctx, doneTodo.ID, "box", "sess-done", "Audit parser errors", "/code/app", "claude"))
		doneAt := time.Now().Add(-2 * time.Minute)
		s.todos.mu.Lock()
		s.todos.todos[doneTodo.ID].DoneAt = &doneAt
		s.todos.mu.Unlock()
		f.setSessions("box", proto.Session{
			SessionID: "sess-done",
			MachineID: "box",
			Status:    proto.StatusDone,
			State:     proto.StateUnread,
		})

		donePlan := &TaskPlan{
			ID:           "plan_done_overlap",
			Conversation: "conv1",
			State:        planOpen,
			Tasks:        []PlanTask{{Title: "Audit parser errors", Prompt: "Check", Machine: "box", Cwd: "/code/app", ConfirmOutbound: &confirmOutbound}},
		}
		if ovs := s.planOverlaps(ctx, donePlan); len(ovs) != 1 || ovs[0].Certainty != assistantwire.PlanOverlapCertaintySuspected || ovs[0].TodoState != assistantwire.PlanOverlapTodoStateDone {
			t.Fatalf("expected recent done todo to be suspected/done, got %+v", ovs)
		}

		// Cancelled to-do and failedStart to-do must produce zero overlaps.
		cancelledTodo, err := s.createTodo(ctx, "Cancelled task", "", "conv1", "")
		if err != nil {
			t.Fatal(err)
		}
		mustDo(t, s.linkTodoAgent(ctx, cancelledTodo.ID, "box", "sess-cancel", "Cancelled task", "/code/app", "claude"))
		cancelledAt := time.Now()
		s.todos.mu.Lock()
		s.todos.todos[cancelledTodo.ID].DoneAt = &cancelledAt
		s.todos.todos[cancelledTodo.ID].CancelledAt = &cancelledAt
		s.todos.todos[cancelledTodo.ID].DoneBy = db.DoneByCancelled
		s.todos.mu.Unlock()

		failedTodo, err := s.createTodo(ctx, "Failed start task", "", "conv1", "")
		if err != nil {
			t.Fatal(err)
		}
		failedAt := time.Now()
		s.todos.mu.Lock()
		s.todos.todos[failedTodo.ID].DoneAt = &failedAt
		s.todos.todos[failedTodo.ID].StartError = "dial failed"
		s.todos.mu.Unlock()

		cleanPlan := &TaskPlan{
			ID:           "plan_clean_ignored",
			Conversation: "conv1",
			State:        planOpen,
			Tasks: []PlanTask{
				{Title: "Cancelled task", Prompt: "x", Machine: "box", Cwd: "/code/app", ConfirmOutbound: &confirmOutbound},
				{Title: "Failed start task", Prompt: "y", Machine: "box", Cwd: "/code/app", ConfirmOutbound: &confirmOutbound},
			},
		}
		if ovs := s.planOverlaps(ctx, cleanPlan); len(ovs) != 0 {
			t.Fatalf("cancelled/failedStart todos triggered false overlap: %+v", ovs)
		}
	})

	t.Run("ReuseTodo only conflicts when target cannot be reused", func(t *testing.T) {
		s, _ := newQuietService(t)
		openReuse, err := s.createTodo(ctx, "Unstarted backlog item", "", "conv1", "")
		if err != nil {
			t.Fatal(err)
		}
		closedReuse, err := s.createTodo(ctx, "Already finished backlog", "", "conv1", "")
		if err != nil {
			t.Fatal(err)
		}
		closedAt := time.Now()
		s.todos.mu.Lock()
		s.todos.todos[closedReuse.ID].DoneAt = &closedAt
		s.todos.todos[closedReuse.ID].DoneBy = db.DoneByReview
		s.todos.mu.Unlock()

		p := &TaskPlan{
			ID:           "plan_reuse",
			Conversation: "conv1",
			State:        planOpen,
			Tasks: []PlanTask{
				{Title: "Take open", Prompt: "run", ReuseTodo: openReuse.ID, ConfirmOutbound: &confirmOutbound},
				{Title: "Take closed", Prompt: "run", ReuseTodo: closedReuse.ID, ConfirmOutbound: &confirmOutbound},
			},
		}
		ovs := s.planOverlaps(ctx, p)
		if len(ovs) != 1 || ovs[0].TaskIndex != 1 || ovs[0].Certainty != assistantwire.PlanOverlapCertaintyConfirmed || ovs[0].TodoID != wireids.TodoID(closedReuse.ID) {
			t.Fatalf("expected only closed ReuseTodo confirmed overlap, got %+v", ovs)
		}
	})
}

func TestReconcileOpenPlansOnLinkTodoAgentAutoDismissAndPartialCollapse(t *testing.T) {
	ctx := t.Context()
	confirmOutbound := false

	t.Run("single-task open plan auto-dismisses as covered when active matching agent links", func(t *testing.T) {
		s, f := newQuietService(t)
		p := &TaskPlan{
			ID:           "plan_single_auto",
			Conversation: "conv1",
			State:        planOpen,
			CreatedAt:    time.Now().Add(-time.Minute),
			UpdatedAt:    time.Now().Add(-time.Minute),
			Tasks: []PlanTask{{
				Title:           "Fix 7 SSTD bugs",
				Prompt:          "Fix all 7 bugs",
				Machine:         "box",
				Workspace:       &TaskWorkspace{Mode: workspaceScratch},
				ConfirmOutbound: &confirmOutbound,
			}},
		}
		mustDo(t, s.savePlan(ctx, p))

		covering, err := s.createTodo(ctx, "Fix 7 SSTD bugs", "", "conv1", "")
		if err != nil {
			t.Fatal(err)
		}
		f.setSessions("box", proto.Session{
			SessionID: "sess-sstd-live",
			MachineID: "box",
			Status:    proto.StatusWorking,
			State:     proto.StateWorking,
		})
		mustDo(t, s.linkTodoAgent(ctx, covering.ID, "box", "sess-sstd-live", "Fix 7 SSTD bugs", "/home/me/.persona/scratch/"+covering.ID, "claude"))

		updated, err := s.loadPlan(ctx, p.ID)
		if err != nil {
			t.Fatal(err)
		}
		if updated.State != planDismissed || updated.Resolution != planResolutionCovered {
			t.Fatalf("plan state/resolution = (%q, %q), want (%q, %q)", updated.State, updated.Resolution, planDismissed, planResolutionCovered)
		}
		if !updated.Tasks[0].Skipped || updated.Tasks[0].CoveredBy == nil || !updated.Tasks[0].CoveredBy.Auto || updated.Tasks[0].CoveredBy.TodoID != wireids.TodoID(covering.ID) {
			t.Fatalf("unexpected CoveredBy on dismissed plan: %+v", updated.Tasks[0])
		}
		if open, _ := s.openTaskPlans(ctx); len(open) != 0 {
			t.Fatalf("auto-covered plan remained in openTaskPlans: %+v", open)
		}
		if retained := withoutWithdrawn([]*TaskPlan{updated}, nil); len(retained) != 0 {
			t.Fatalf("auto-covered plan was not filtered by withoutWithdrawn: %+v", retained)
		}

		// Confirm a TaskPlanChanged broadcast was sent after auto-dismissing.
		f.mu.Lock()
		sawCoveredBroadcast := slices.Contains(f.events, string(assistantwire.TaskPlanChanged))
		f.mu.Unlock()
		if !sawCoveredBroadcast {
			t.Fatalf("expected TaskPlanChanged broadcast after auto-dismiss")
		}
	})

	t.Run("3-task plan collapses only confirmed item while keeping remaining items open", func(t *testing.T) {
		s, f := newQuietService(t)
		p := &TaskPlan{
			ID:           "plan_multi_partial",
			Conversation: "conv1",
			State:        planOpen,
			CreatedAt:    time.Now().Add(-time.Minute),
			UpdatedAt:    time.Now().Add(-time.Minute),
			Tasks: []PlanTask{
				{Title: "Fix 7 SSTD bugs", Prompt: "Fix 7", Machine: "box", Workspace: &TaskWorkspace{Mode: workspaceScratch}, ConfirmOutbound: &confirmOutbound},
				{Title: "Fix SSTD-007 & 010", Prompt: "Fix 007", Machine: "box", Workspace: &TaskWorkspace{Mode: workspaceScratch}, ConfirmOutbound: &confirmOutbound},
				{Title: "RFC+impl Err & Str", Prompt: "Implement Err & Str", Machine: "box", Workspace: &TaskWorkspace{Mode: workspaceScratch}, ConfirmOutbound: &confirmOutbound},
			},
		}
		mustDo(t, s.savePlan(ctx, p))

		covering, err := s.createTodo(ctx, "Fix 7 SSTD bugs", "", "conv1", "")
		if err != nil {
			t.Fatal(err)
		}
		f.setSessions("box", proto.Session{
			SessionID: "sess-sstd-1",
			MachineID: "box",
			Status:    proto.StatusWorking,
			State:     proto.StateWorking,
		})
		mustDo(t, s.linkTodoAgent(ctx, covering.ID, "box", "sess-sstd-1", "Fix 7 SSTD bugs", "/home/me/.persona/scratch/"+covering.ID, "claude"))

		updated, err := s.loadPlan(ctx, p.ID)
		if err != nil {
			t.Fatal(err)
		}
		if updated.State != planOpen {
			t.Fatalf("partial coverage should leave plan open, got %q", updated.State)
		}
		if !updated.Tasks[0].Skipped || updated.Tasks[0].CoveredBy == nil || !updated.Tasks[0].CoveredBy.Auto {
			t.Fatalf("task 0 should be auto-collapsed: %+v", updated.Tasks[0])
		}
		if updated.Tasks[1].Skipped || updated.Tasks[2].Skipped {
			t.Fatalf("remaining tasks should remain active: t1=%v t2=%v", updated.Tasks[1].Skipped, updated.Tasks[2].Skipped)
		}
		presented := s.planWithSpace(ctx, updated)
		if presented.Start == nil || !slices.Equal(presented.Start.Remember, []int{1, 2}) {
			t.Fatalf("Start.Remember = %+v, want [1 2]", presented.Start)
		}
	})
}

func TestHTTPPlanStartSkipAndAllowOverlapIndices(t *testing.T) {
	ctx := t.Context()
	confirmOutbound := false

	t.Run("skip_indices starts remaining tasks and records CoveredBy attribution", func(t *testing.T) {
		s, f, _ := scratchTaskService(t)
		existing, err := s.createTodo(ctx, "Fix 7 SSTD bugs", "", "conv1", "")
		if err != nil {
			t.Fatal(err)
		}
		// Put existing in a different folder so title overlap is suspected rather than auto-dismissed.
		mustDo(t, s.linkTodoAgent(ctx, existing.ID, "box", "sess-other", "Fix 7 SSTD bugs", "/code/different-repo", "claude"))
		f.setSessions("box", proto.Session{
			SessionID: "sess-other",
			MachineID: "box",
			Status:    proto.StatusIdle,
			State:     proto.StateUnread,
		})

		p := &TaskPlan{
			ID:           "plan_skip_one",
			Conversation: "conv1",
			State:        planOpen,
			CreatedAt:    time.Now(),
			UpdatedAt:    time.Now(),
			Tasks: []PlanTask{
				{Title: "Fix 7 SSTD bugs", Prompt: "Overlap candidate", Machine: "box", Workspace: &TaskWorkspace{Mode: workspaceScratch}, ConfirmOutbound: &confirmOutbound},
				{Title: "Fix SSTD-007 & 010", Prompt: "Run 007", Machine: "box", Workspace: &TaskWorkspace{Mode: workspaceScratch}, ConfirmOutbound: &confirmOutbound},
				{Title: "RFC+impl Err & Str", Prompt: "Run Err", Machine: "box", Workspace: &TaskWorkspace{Mode: workspaceScratch}, ConfirmOutbound: &confirmOutbound},
			},
		}
		mustDo(t, s.savePlan(ctx, p))

		req := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/"+p.ID+"/start", strings.NewReader(`{"skip_indices":[0]}`))
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body = %s", rec.Code, rec.Body.String())
		}
		var body struct {
			Plan *TaskPlan `json:"plan"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Plan == nil {
			t.Fatalf("decode: %v %s", err, rec.Body.String())
		}
		if body.Plan.State != planStarted {
			t.Fatalf("plan.state = %q, want started", body.Plan.State)
		}
		t0 := body.Plan.Tasks[0]
		if !t0.Skipped || t0.TodoID != "" || t0.CoveredBy == nil || t0.CoveredBy.TodoID != wireids.TodoID(existing.ID) || t0.CoveredBy.Auto {
			t.Fatalf("skipped task 0 unexpected: %+v", t0)
		}
		if body.Plan.Tasks[1].TodoID == "" || body.Plan.Tasks[2].TodoID == "" {
			t.Fatalf("expected tasks 1 & 2 to start: t1=%q t2=%q", body.Plan.Tasks[1].TodoID, body.Plan.Tasks[2].TodoID)
		}
		if ruleStartable(t0) {
			t.Fatalf("ruleStartable should skip manually skipped task")
		}
		cards, err := s.taskCards(ctx, []FeedItem{{Kind: feedPlan, Ref: p.ID}}, map[string]*TaskPlan{p.ID: body.Plan})
		if err != nil {
			t.Fatal(err)
		}
		for _, card := range cards {
			if card.Index != nil && *card.Index == 0 {
				t.Fatalf("skipped task 0 must not appear in taskCards: %+v", card)
			}
		}
	})

	t.Run("allow_overlap_indices works only for owner starts on non-hardIdentity suspected matches", func(t *testing.T) {
		s, f, _ := scratchTaskService(t)
		s.briefsOptional = false
		asked := time.Now()
		f.setItems(proto.Item{ID: "m1", Seq: 1, TS: asked, Role: "user", Kind: proto.KindText, Text: "Separate work"})
		f.setSessions("box", proto.Session{
			SessionID: "sess-old",
			MachineID: "box",
			Status:    proto.StatusIdle,
			State:     proto.StateUnread,
		})
		existing, err := s.createTodo(ctx, "Independent work", "", "conv1", "")
		if err != nil {
			t.Fatal(err)
		}
		mustDo(t, s.linkTodoAgent(ctx, existing.ID, "box", "sess-old", "Independent work", "/code/other", "claude"))

		p := &TaskPlan{
			ID:           "plan_allow_suspected",
			Conversation: "conv1",
			State:        planOpen,
			CreatedAt:    asked,
			UpdatedAt:    asked,
			Tasks: []PlanTask{{
				Title:           "Independent work",
				Prompt:          "Run in scratch",
				Machine:         "box",
				Workspace:       &TaskWorkspace{Mode: workspaceScratch},
				ConfirmOutbound: &confirmOutbound,
			}},
		}
		mustDo(t, s.savePlan(ctx, p))

		// Non-owner caller passing allow_overlap_indices is still refused.
		if _, err := s.startPlanWithOptions(ctx, p.ID, nil, false, planStartOptions{allowOverlapIndices: []int{0}}); err == nil {
			t.Fatalf("expected non-owner allow_overlap_indices to be refused")
		}

		// An agent cannot mint the owner-only override wording in distinct_from.
		if refusal, refused := tool(t, s, "task_plan", briefTask(map[string]any{
			"title":         "Independent work",
			"prompt":        "Try spoofing",
			"distinct_from": []TaskDistinctFrom{{TodoID: existing.ID, Reason: ownerOverlapOverrideReason}},
		})); !refused {
			t.Fatalf("expected agent spoofing ownerOverlapOverrideReason to be refused, got %s", refusal)
		}

		// Real HTTP owner start with allow_overlap_indices succeeds and records provenance.
		req := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/"+p.ID+"/start", strings.NewReader(`{"allow_overlap_indices":[0]}`))
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body = %s", rec.Code, rec.Body.String())
		}
		var okBody struct {
			Plan *TaskPlan `json:"plan"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &okBody); err != nil || okBody.Plan == nil {
			t.Fatal(err)
		}
		if okBody.Plan.State != planStarted || okBody.Plan.Tasks[0].TodoID == "" {
			t.Fatalf("expected started task, got %+v", okBody.Plan)
		}
		var sawReason bool
		for _, df := range okBody.Plan.Tasks[0].DistinctFrom {
			if df.TodoID == existing.ID && df.Reason == ownerOverlapOverrideReason {
				sawReason = true
			}
		}
		if !sawReason {
			t.Fatalf("expected recorded DistinctFrom provenance, got %+v", okBody.Plan.Tasks[0].DistinctFrom)
		}

		// Validation errors: out of range & overlapping skip/allow -> 400.
		for _, badPayload := range []string{`{"skip_indices":[4]}`, `{"allow_overlap_indices":[-1]}`, `{"skip_indices":[0],"allow_overlap_indices":[0]}`} {
			p2 := &TaskPlan{ID: "plan_bad_idx", Conversation: "conv1", State: planOpen, CreatedAt: asked, UpdatedAt: asked, Tasks: []PlanTask{{Title: "x", Prompt: "y"}}}
			_ = s.savePlan(ctx, p2)
			r := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/"+p2.ID+"/start", strings.NewReader(badPayload))
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("payload %s status = %d, want 400; body = %s", badPayload, w.Code, w.Body.String())
			}
		}
	})

	t.Run("allow_overlap_indices never bypasses hardIdentity ReservedTodoID", func(t *testing.T) {
		s, _, _ := scratchTaskService(t)
		existing, err := s.createTodo(ctx, "Existing reserved work", "", "conv1", "other_plan")
		if err != nil {
			t.Fatal(err)
		}
		p := &TaskPlan{
			ID:           "plan_hard_id",
			Conversation: "conv1",
			State:        planOpen,
			CreatedAt:    time.Now(),
			UpdatedAt:    time.Now(),
			Tasks: []PlanTask{{
				Title:           "Duplicate reserved",
				Prompt:          "Run",
				Machine:         "box",
				ReservedTodoID:  existing.ID,
				Workspace:       &TaskWorkspace{Mode: workspaceScratch},
				ConfirmOutbound: &confirmOutbound,
			}},
		}
		mustDo(t, s.savePlan(ctx, p))
		req := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/"+p.ID+"/start", strings.NewReader(`{"allow_overlap_indices":[0]}`))
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 auto_covered; body = %s", rec.Code, rec.Body.String())
		}
		var out struct {
			AutoCovered bool      `json:"auto_covered"`
			Plan        *TaskPlan `json:"plan"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if !out.AutoCovered || out.Plan.State != planDismissed || out.Plan.Resolution != planResolutionCovered {
			t.Fatalf("hardIdentity must collapse rather than start duplicate: %+v", out)
		}
	})

	t.Run("allow_overlap_indices overrides multiple repo-linked open todos without second 409", func(t *testing.T) {
		link1 := "https://github.com/example/project/issues/101"
		link2 := "https://github.com/example/project/issues/102"
		st := &fakeRepoDupStore{
			planMemStore: &planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}},
			links:        map[string][]string{},
		}
		s, _, _ := briefServiceOn(t, st, "Combine issue 101 and issue 102")
		existing1, err := s.createTodo(ctx, "First linked task", "Work 101", "conv1", "")
		if err != nil {
			t.Fatal(err)
		}
		existing2, err := s.createTodo(ctx, "Second linked task", "Work 102", "conv1", "")
		if err != nil {
			t.Fatal(err)
		}
		got, refused := tool(t, s, "task_plan", briefTask(map[string]any{
			"title":          "Combine issue 101 and issue 102",
			"prompt":         "Investigate " + link1 + " and " + link2,
			"user_requested": true,
			"owner_step":     "outward",
		}))
		planID := planIDRe.FindString(got)
		if refused || planID == "" {
			t.Fatalf("waiting plan: refused=%v got=%s", refused, got)
		}
		st.links[existing1.ID] = []string{link1}
		st.links[existing2.ID] = []string{link2}

		req := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/"+planID+"/start", strings.NewReader(`{"allow_overlap_indices":[0]}`))
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body = %s", rec.Code, rec.Body.String())
		}
		var okBody struct {
			Plan *TaskPlan `json:"plan"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &okBody); err != nil || okBody.Plan == nil {
			t.Fatalf("decode: %v", err)
		}
		if okBody.Plan.State != planStarted || okBody.Plan.Tasks[0].TodoID == "" {
			t.Fatalf("expected started task, got %+v", okBody.Plan)
		}
		seen := map[string]string{}
		for _, df := range okBody.Plan.Tasks[0].DistinctFrom {
			seen[df.TodoID] = df.Reason
		}
		if seen[existing1.ID] != ownerOverlapOverrideReason || seen[existing2.ID] != ownerOverlapOverrideReason {
			t.Fatalf("expected DistinctFrom for both %s and %s with %q, got %+v", existing1.ID, existing2.ID, ownerOverlapOverrideReason, okBody.Plan.Tasks[0].DistinctFrom)
		}
	})
}

func TestHTTPPlanStartAutoCoveredRaceReturns200(t *testing.T) {
	ctx := t.Context()
	confirmOutbound := false
	s, f, _ := scratchTaskService(t)
	p := &TaskPlan{
		ID:           "plan_race_cover",
		Conversation: "conv1",
		State:        planOpen,
		CreatedAt:    time.Now(),
		UpdatedAt:    time.Now(),
		Tasks: []PlanTask{{
			Title:           "Fix race condition",
			Prompt:          "Fix it",
			Machine:         "box",
			Workspace:       &TaskWorkspace{Mode: workspaceScratch},
			ConfirmOutbound: &confirmOutbound,
		}},
	}
	mustDo(t, s.savePlan(ctx, p))
	// Simulate covering to-do + live agent inserted directly without waiting for async reconcile.
	covering, err := s.createTodo(ctx, "Fix race condition", "", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	s.todos.writing.Lock()
	_ = s.writeTodoAgentLink(ctx, covering.ID, "box", "sess-race", "Fix race condition", "/home/me/.persona/scratch/"+covering.ID, "claude", "", "test", "", false)
	s.todos.writing.Unlock()
	f.setSessions("box", proto.Session{SessionID: "sess-race", MachineID: "box", Status: proto.StatusWorking, State: proto.StateWorking})

	req := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/"+p.ID+"/start", strings.NewReader(`{}`))
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", rec.Code, rec.Body.String())
	}
	var out struct {
		AutoCovered bool      `json:"auto_covered"`
		Plan        *TaskPlan `json:"plan"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.Plan == nil {
		t.Fatal(err)
	}
	if !out.AutoCovered || out.Plan.State != planDismissed || out.Plan.Resolution != planResolutionCovered {
		t.Fatalf("expected auto_covered dismissed plan, got %+v", out)
	}
	if !out.Plan.Tasks[0].Skipped || out.Plan.Tasks[0].CoveredBy == nil || !out.Plan.Tasks[0].CoveredBy.Auto {
		t.Fatalf("expected CoveredBy.Auto on task 0, got %+v", out.Plan.Tasks[0])
	}
}

func TestPlanStartRewritesIntraPlanAfterAndPartOfForSkippedTasks(t *testing.T) {
	ctx := t.Context()
	confirmOutbound := false

	t.Run("confirmed-covered task rebinds downstream After and PartOf to covering todo", func(t *testing.T) {
		s, f, _ := scratchTaskService(t)
		covAfter, err := s.createTodo(ctx, "Step 0 after title", "", "conv1", "other_plan")
		if err != nil {
			t.Fatal(err)
		}
		covPart, err := s.createTodo(ctx, "Step 0 parent title", "", "conv1", "other_plan_p")
		if err != nil {
			t.Fatal(err)
		}
		s.todos.mu.Lock()
		s.todos.todos[covAfter.ID].PartOf = covPart.ID
		s.todos.mu.Unlock()
		f.setSessions("box",
			proto.Session{SessionID: "sess-cov-after", MachineID: "box", Status: proto.StatusWorking, State: proto.StateWorking},
			proto.Session{SessionID: "sess-cov-part", MachineID: "box", Status: proto.StatusWorking, State: proto.StateWorking},
		)
		mustDo(t, s.linkTodoAgent(ctx, covAfter.ID, "box", "sess-cov-after", "Step 0 after title", "/home/me/.persona/scratch/"+covAfter.ID, "claude"))
		mustDo(t, s.linkTodoAgent(ctx, covPart.ID, "box", "sess-cov-part", "Step 0 parent title", "/home/me/.persona/scratch/"+covPart.ID, "claude"))
		p := &TaskPlan{
			ID:           "plan_rebind_deps",
			Conversation: "conv1",
			State:        planOpen,
			CreatedAt:    time.Now(),
			UpdatedAt:    time.Now(),
			Tasks: []PlanTask{
				{Title: "Step 0 after title", Prompt: "run a", ReservedTodoID: "todo_reserved_after", Machine: "box", Workspace: &TaskWorkspace{Mode: workspaceScratch}, ConfirmOutbound: &confirmOutbound},
				{Title: "Step 0 parent title", Prompt: "run p", ReservedTodoID: "todo_reserved_part", Machine: "box", Workspace: &TaskWorkspace{Mode: workspaceScratch}, ConfirmOutbound: &confirmOutbound},
				{Title: "Step 1", Prompt: "run 1", After: []string{"todo_reserved_after"}, PartOf: "todo_reserved_part", Machine: "box", Workspace: &TaskWorkspace{Mode: workspaceScratch}, ConfirmOutbound: &confirmOutbound},
			},
		}
		mustDo(t, s.savePlan(ctx, p))

		req := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/"+p.ID+"/start", strings.NewReader(`{}`))
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body = %s", rec.Code, rec.Body.String())
		}
		var out struct {
			Plan *TaskPlan `json:"plan"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.Plan == nil {
			t.Fatal(err)
		}
		created, ok := s.todoNow(out.Plan.Tasks[2].TodoID)
		if !ok {
			t.Fatalf("missing created todo %q (err=%q)", out.Plan.Tasks[2].TodoID, out.Plan.Tasks[2].Error)
		}
		if !slices.Equal(created.After, []string{covAfter.ID}) || created.PartOf != covPart.ID {
			t.Fatalf("created After=%v PartOf=%q, want After=[%s] PartOf=%s", created.After, created.PartOf, covAfter.ID, covPart.ID)
		}
	})

	t.Run("manually skipped task without coverage drops its ReservedTodoID from After and PartOf", func(t *testing.T) {
		s, _, _ := scratchTaskService(t)
		p := &TaskPlan{
			ID:           "plan_drop_deps",
			Conversation: "conv1",
			State:        planOpen,
			CreatedAt:    time.Now(),
			UpdatedAt:    time.Now(),
			Tasks: []PlanTask{
				{Title: "Skipped step", Prompt: "run 0", ReservedTodoID: "todo_reserved_skip", Machine: "box", Workspace: &TaskWorkspace{Mode: workspaceScratch}, ConfirmOutbound: &confirmOutbound},
				{Title: "Downstream step", Prompt: "run 1", After: []string{"todo_reserved_skip"}, PartOf: "todo_reserved_skip", Machine: "box", Workspace: &TaskWorkspace{Mode: workspaceScratch}, ConfirmOutbound: &confirmOutbound},
			},
		}
		mustDo(t, s.savePlan(ctx, p))
		req := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/"+p.ID+"/start", strings.NewReader(`{"skip_indices":[0]}`))
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body = %s", rec.Code, rec.Body.String())
		}
		var out struct {
			Plan *TaskPlan `json:"plan"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.Plan == nil {
			t.Fatal(err)
		}
		created, ok := s.todoNow(out.Plan.Tasks[1].TodoID)
		if !ok {
			t.Fatalf("missing created todo %q", out.Plan.Tasks[1].TodoID)
		}
		if len(created.After) != 0 || created.PartOf != "" {
			t.Fatalf("dropped dependency leaked: After=%v PartOf=%q", created.After, created.PartOf)
		}
	})
}

func TestStaleContinuationAllowOverlapRequiresOwner(t *testing.T) {
	e := newThreadEnv(t, nil)
	done := time.Now().UTC().Add(-time.Minute)
	putTodo(e.s, Todo{ID: "todo_stale_owner", Title: "Closed continuation target", Origin: "m1", DoneAt: &done})
	p := &TaskPlan{ID: "plan_stale_owner", Conversation: "m1", State: planOpen,
		CreatedAt: done.Add(-time.Hour), UpdatedAt: time.Now().UTC(),
		Tasks: []PlanTask{{Title: "Continue", Continues: "todo_stale_owner", ReuseTodo: "todo_stale_owner"}}}
	if err := e.s.savePlan(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	for _, automatic := range []bool{false, true} {
		opts := planStartOptions{allowOverlapIndices: []int{0}}
		var err error
		if automatic {
			_, err = e.s.startPlanWithReleaseOptions(context.Background(), p.ID, nil, false, &automaticPlanRelease{}, opts)
		} else {
			_, err = e.s.startPlanWithOptions(context.Background(), p.ID, nil, false, opts)
		}
		if err == nil || !strings.Contains(err.Error(), "Closed continuation target") {
			t.Fatalf("automatic=%v Start error = %v, want the stale overlap", automatic, err)
		}
	}
	if got := todoNow(e.s, "todo_stale_owner"); got.DoneAt == nil || !got.DoneAt.Equal(done) || got.ReopenedAt != nil {
		t.Fatalf("non-owner Start changed the closed todo: %+v", got)
	}
}
