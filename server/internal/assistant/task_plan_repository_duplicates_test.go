//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func assertRepositoryDuplicateNoDispatch(t *testing.T, s *Service, f *fakeHub, database *db.DB, plans, todos int) {
	t.Helper()
	saved, err := database.TaskPlans(t.Context(), "conv1")
	if err != nil || len(saved) != plans || todoCount(s) != todos || len(f.started()) != 0 {
		t.Fatalf("refusal had side effects: plans=%d, todos=%d, starts=%d, error=%v",
			len(saved), todoCount(s), len(f.started()), err)
	}
}

func TestTaskPlanRepositoryDuplicateRefusesBeforeSideEffects(t *testing.T) {
	links := []string{
		"https://github.com/example/project/issues/17",
		"https://github.com/example/project/pull/17",
		"https://gitlab.com/group/subgroup/project/-/issues/17",
		"https://gitlab.com/group/subgroup/project/-/merge_requests/17",
		"http://gitlab.example.com:8080/group/project/-/issues/17",
		"https://github.example.com/group/project/pull/17",
	}
	s, f, database, todo := repositoryDuplicateService(t, links...)
	for _, link := range links {
		for _, field := range []string{"title", "goal", "prompt"} {
			t.Run(field+"/"+link, func(t *testing.T) {
				task := briefTask(map[string]any{field: "Follow up on " + link, "user_requested": true})
				got, isErr := tool(t, s, "task_plan", task)
				if !isErr {
					t.Fatalf("accepted a fresh duplicate task: %s", got)
				}
				for _, want := range []string{todo.ID, todo.Title, link, "continues", "continues_why", "todo_id", "distinct_from"} {
					if !strings.Contains(got, want) {
						t.Errorf("refusal lacks %q: %s", want, got)
					}
				}
				assertRepositoryDuplicateNoDispatch(t, s, f, database, 0, 1)
			})
		}
	}
	t.Run("reference beyond the goal display limit", func(t *testing.T) {
		got, isErr := tool(t, s, "task_plan", briefTask(map[string]any{"goal": strings.Repeat("x", 310) + " " + links[0]}))
		if !isErr || !strings.Contains(got, todo.ID) {
			t.Fatalf("goal clipping hid the reference: %s", got)
		}
		assertRepositoryDuplicateNoDispatch(t, s, f, database, 0, 1)
	})
	t.Run("whole plan is refused", func(t *testing.T) {
		first := briefTask(map[string]any{"user_requested": true})["tasks"].([]map[string]any)[0]
		second := briefTask(map[string]any{"prompt": links[0]})["tasks"].([]map[string]any)[0]
		got, isErr := tool(t, s, "task_plan", map[string]any{"tasks": []map[string]any{first, second}})
		if !isErr || !strings.Contains(got, "task 2") {
			t.Fatalf("accepted part of a duplicate plan: %s", got)
		}
		assertRepositoryDuplicateNoDispatch(t, s, f, database, 0, 1)
	})
}

func TestTaskPlanParentPreviewAndExplicitSelection(t *testing.T) {
	const issue = "https://github.com/example/project/issues/17"
	s, f, database, matched := repositoryDuplicateService(t, issue)
	ctx := t.Context()
	f.setSessions("server", proto.Session{SessionID: "conv1", Assistant: true}, proto.Session{SessionID: "other", Assistant: true})
	_, err := s.sessions(ctx, "server")
	mustDo(t, err)
	root, err := s.createTodo(ctx, "Parser project", "", "", "")
	mustDo(t, err)
	pieceTool(t, s, "conv1", "todo_update", map[string]any{"id": matched.ID, "part_of": root.ID})
	foreign, err := s.createTodo(ctx, matched.Title, "", "other", "")
	mustDo(t, err)
	addRepositoryDuplicateLinks(t, s, foreign.ID, issue)
	s.todos.mu.Lock()
	s.todos.activeBySession[[2]string{"server", "conv1"}] = matched.ID
	s.todos.mu.Unlock()

	preview := func(fields map[string]any) assistantwire.ParentPreview {
		t.Helper()
		input := briefTask(fields)
		input["preview_parents"] = true
		got, failed := tool(t, s, "task_plan", input)
		_, raw, found := strings.Cut(got, "\n")
		var rows []assistantwire.ParentPreview
		if failed || !found || json.Unmarshal([]byte(raw), &rows) != nil || len(rows) != 1 {
			t.Fatalf("expected a parent preview, got %q", got)
		}
		assertRepositoryDuplicateNoDispatch(t, s, f, database, 0, 3)
		return rows[0]
	}
	fields := map[string]any{"title": matched.Title + " tests", "prompt": "Check parser test coverage at " + issue}
	row := preview(fields)
	if !row.ConfirmParent || len(row.ParentCandidates) != 1 {
		t.Fatalf("expected one root to confirm: %+v", row)
	}
	candidate := row.ParentCandidates[0]
	if string(candidate.TodoID) != matched.ID || string(candidate.SuggestedPartOf) != root.ID ||
		len(candidate.Evidence) != 3 || candidate.Evidence[0].Kind != assistantwire.ParentEvidenceSourceTask ||
		candidate.Evidence[1] != (assistantwire.ParentEvidence{Kind: assistantwire.ParentEvidenceRepositoryLink, Detail: issue}) ||
		candidate.Evidence[2].Kind != assistantwire.ParentEvidencePossibleDuplicate {
		t.Fatalf("wrong parent or evidence: %+v", candidate)
	}
	fields["part_of"] = root.ID
	if explicit := preview(fields); string(explicit.PartOf) != root.ID || explicit.ConfirmParent || len(explicit.ParentCandidates) != 0 {
		t.Fatalf("preview should preserve an explicit choice: %+v", explicit)
	}
	fields["distinct_from"] = []TaskDistinctFrom{
		{TodoID: matched.ID, Reason: "Independent test coverage review"},
		{TodoID: foreign.ID, Reason: "Independent test coverage review"},
	}
	fields["owner_step"] = "irreversible"
	out, failed := tool(t, s, "task_plan", briefTask(fields))
	if failed {
		t.Fatal(out)
	}
	plans, err := database.TaskPlans(ctx, "conv1")
	if err != nil || len(plans) != 1 {
		t.Fatalf("dispatch should save exactly one plan: %v, %v", plans, err)
	}
	plan, err := s.loadPlan(ctx, plans[0].ID)
	if err != nil || len(plan.Tasks) != 1 || plan.Tasks[0].PartOf != root.ID {
		t.Fatalf("saved plan did not retain the explicit parent: %+v, %v", plan, err)
	}
	delete(fields, "part_of")
	fields["title"] = "Independent regression check"
	out, failed = tool(t, s, "task_plan", briefTask(fields))
	if failed {
		t.Fatal(out)
	}
	plans, err = database.TaskPlans(ctx, "conv1")
	if err != nil || len(plans) != 2 {
		t.Fatalf("expected a second plan: %v, %v", plans, err)
	}
	for _, saved := range plans {
		if saved.ID == plan.ID {
			continue
		}
		independent, err := s.loadPlan(ctx, saved.ID)
		if err != nil || len(independent.Tasks) != 1 || independent.Tasks[0].PartOf != "" {
			t.Fatalf("normal dispatch inferred a parent: %+v, %v", independent, err)
		}
	}
}

type parentBriefStore struct {
	records.BriefStore
	headers map[string]db.TaskBriefHeader
	queries [][]string
}

func (b *parentBriefStore) TaskBriefWindow(context.Context, time.Time) ([]db.TaskBriefRow, map[string]db.TaskBriefHeader, []db.TaskBriefTodoRow, error) {
	return nil, b.headers, nil, nil
}

func (b *parentBriefStore) TaskBriefsByID(_ context.Context, ids []string) ([]db.TaskBriefRow, error) {
	b.queries = append(b.queries, ids)
	var rows []db.TaskBriefRow
	for _, id := range ids {
		rows = append(rows, db.TaskBriefRow{ID: id})
	}
	return rows, nil
}

func TestFindPlanParentsBatchesColdBriefs(t *testing.T) {
	s, _, _ := briefService(t, "Check parser coverage")
	mustDo(t, s.ensureTodosLoaded(t.Context()))
	store := &parentBriefStore{headers: map[string]db.TaskBriefHeader{}}
	closed := time.Now().Add(-30 * 24 * time.Hour)
	s.todos.mu.Lock()
	s.tbriefs.mu.Lock()
	s.tbriefs.init()
	for i := range 300 {
		id := fmt.Sprintf("m%d", i)
		s.todos.todos[id] = &Todo{ID: id, Title: "Archived work", Origin: "conv1", DoneAt: &closed}
		s.tbriefs.links[id] = taskBriefLink{Brief: id}
		store.headers[id] = db.TaskBriefHeader{Conversations: []string{"conv1"}}
	}
	store.headers["m0"] = db.TaskBriefHeader{Conversations: []string{"other"}}
	_, history, _, err := records.LoadBriefs(t.Context(), store, func(r db.TaskBriefRow) *taskBrief {
		if r.ID == "m2" {
			return nil
		}
		return &taskBrief{rec: briefRecord{ID: r.ID, Request: &BriefRequest{Conversation: "conv1", MessageID: r.ID}}}
	})
	s.tbriefs.history = history
	s.tbriefs.mu.Unlock()
	s.todos.mu.Unlock()
	mustDo(t, err)
	result := make([]assistantwire.ParentPreview, 1)
	mustDo(t, s.findPlanParents(t.Context(), "server", "conv1", []PlanTask{{Title: "Check parser coverage"}}, []map[string]bool{{}}, false, result))
	if len(store.queries) != 1 || len(store.queries[0]) != 299 || slices.Contains(store.queries[0], "m0") {
		t.Fatalf("unexpected brief queries: %v", store.queries)
	}
	if got := result[0].ParentCandidates; !result[0].ConfirmParent || len(got) != 1 || got[0].TodoID != "m1" || got[0].SuggestedPartOf != "m1" {
		t.Fatalf("wrong parent: %+v", result)
	}
}

type failedParentPreviewFeedStore struct{}

func (failedParentPreviewFeedStore) FeedConversations(context.Context, []string, []string) (map[string][]string, error) {
	return nil, errors.New("test parent preview feed read failure")
}

func TestTaskPlanParentPreviewFailsClosedOnReadError(t *testing.T) {
	database := taskRecoveryDatabase(t)
	s, f := newQuietServiceOn(t, overrideDB(database, failedParentPreviewFeedStore{}))
	todo, err := s.createTodo(t.Context(), "Repair the parser", "Existing work", "conv1", "")
	mustDo(t, err)
	s.todos.mu.Lock()
	s.todos.activeBySession[[2]string{"server", "conv1"}] = todo.ID
	s.todos.mu.Unlock()
	input := briefTask(map[string]any{"prompt": "Check parser coverage"})
	input["preview_parents"] = true
	got, failed := tool(t, s, "task_plan", input)
	if !failed || !strings.Contains(got, "test parent preview feed read failure") {
		t.Fatalf("parent preview did not surface the read failure: %s", got)
	}
	assertRepositoryDuplicateNoDispatch(t, s, f, database, 0, 1)
}

func TestTaskPlanRepositoryRejectsUnsafeURLsBeforePlanning(t *testing.T) {
	const link = "https://github.com/example/project/issues/17"
	s, f, database, todo := repositoryDuplicateService(t, link)
	for _, field := range []string{"title", "goal", "prompt"} {
		for _, mode := range []string{"new", "distinct", "continues", "todo_id"} {
			t.Run(field+"/"+mode, func(t *testing.T) {
				unsafe := link + "?private_token=test-only"
				over := map[string]any{field: unsafe, "user_requested": true}
				switch mode {
				case "distinct":
					over["distinct_from"] = []TaskDistinctFrom{{TodoID: todo.ID, Reason: "Separate investigation"}}
				case "continues", "todo_id":
					over[mode], over["continues_why"] = todo.ID, "Follow-up requested by the owner"
				}
				got, isErr := tool(t, s, "task_plan", briefTask(over))
				if !isErr || !strings.Contains(got, "unsafe repository issue/PR URL") ||
					strings.Contains(got, unsafe) || strings.Contains(got, "test-only") {
					t.Fatalf("unsafe URL was admitted or echoed: %s", got)
				}
				assertRepositoryDuplicateNoDispatch(t, s, f, database, 0, 1)
			})
		}
	}
	t.Run("whole plan without a saved match", func(t *testing.T) {
		first := briefTask(nil)["tasks"].([]map[string]any)[0]
		second := briefTask(map[string]any{"prompt": "https://github.com/example/other/pull/19?signature=test-only#%zz"})["tasks"].([]map[string]any)[0]
		got, isErr := tool(t, s, "task_plan", map[string]any{"tasks": []map[string]any{first, second}})
		if !isErr || !strings.Contains(got, "task 2: unsafe repository") || strings.Contains(got, "test-only") {
			t.Fatalf("unsafe second task was admitted or echoed: %s", got)
		}
		assertRepositoryDuplicateNoDispatch(t, s, f, database, 0, 1)
	})
}

func TestTaskPlanRepositoryRechecksUnsafeURLAtStart(t *testing.T) {
	s, f, database, _ := repositoryDuplicateService(t)
	if got, isErr := tool(t, s, "task_plan", briefTask(map[string]any{"readonly": false, "prompt": "https://github.com/example/project/issues/17?private_token=test-only"})); !isErr ||
		!strings.Contains(got, "unsafe repository") || strings.Contains(got, "test-only") {
		t.Fatalf("auto-startable plan admitted or echoed an unsafe URL: %q (isErr=%v)", got, isErr)
	}
	assertRepositoryDuplicateNoDispatch(t, s, f, database, 0, 1)
	if got, isErr := tool(t, s, "task_plan", briefTask(map[string]any{"readonly": false, "owner_step": ownerStepOutward})); isErr {
		t.Fatal(got)
	}
	rows, err := database.TaskPlans(t.Context(), "conv1")
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	edits := []PlanTask{{Prompt: "https://github.com/example/project/issues/17?private_token=test-only"}}
	if _, err := s.startPlan(t.Context(), rows[0].ID, edits, false); err == nil ||
		!strings.Contains(err.Error(), "unsafe repository") || strings.Contains(err.Error(), "test-only") {
		t.Fatalf("waiting card dispatched or echoed an unsafe URL: %v", err)
	}
	assertRepositoryDuplicateNoDispatch(t, s, f, database, 1, 1)
	plan, err := s.loadPlan(t.Context(), rows[0].ID)
	if err != nil || plan.State != planOpen {
		t.Fatal("refused card no longer waits", plan, err)
	}
}

func TestTaskPlanRepositoryDuplicateUsesOnlySavedOpenLinks(t *testing.T) {
	const link = "https://github.com/example/project/issues/17"
	for _, tc := range []struct {
		name   string
		saved  string
		prompt string
		done   bool
	}{
		{"different repository", link, "https://github.com/example/other/issues/17", false},
		{"different provider", link, "https://gitlab.com/example/project/-/issues/17", false},
		{"different host", link, "https://github.example.com/example/project/issues/17", false},
		{"different kind", link, "https://github.com/example/project/pull/17", false},
		{"different number", link, "https://github.com/example/project/issues/18", false},
		{"different self-hosted scheme", "http://gitlab.example.com/group/project/-/issues/17", "https://gitlab.example.com/group/project/-/issues/17", false},
		{"different self-hosted port", "https://gitlab.example.com:8080/group/project/-/issues/17", "https://gitlab.example.com/group/project/-/issues/17", false},
		{"bare number stays advisory", link, "Follow up on #17", false},
		{"notes and legacy PR URL are not saved associations", "", link, false},
		{"closed to-do", link, link, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var links []string
			if tc.saved != "" {
				links = []string{tc.saved}
			}
			s, f, database, todo := repositoryDuplicateService(t, links...)
			s.todos.mu.Lock()
			original := s.todos.todos[todo.ID]
			original.Title, original.Notes, original.PRURL = "Fix the login crash", tc.prompt, tc.prompt
			if tc.done {
				original.DoneAt = new(time.Now())
			}
			s.todos.mu.Unlock()
			got, isErr := tool(t, s, "task_plan", briefTask(map[string]any{"readonly": false, "prompt": tc.prompt}))
			if isErr || !strings.Contains(got, "without asking") {
				t.Fatalf("refused or failed to auto-start unrelated or closed work: %s (isErr=%v)", got, isErr)
			}
			assertTaskPlanAudited(t, s, planID(t, got))
			waitFor(t, "auto-started unrelated work", func() bool { return len(f.started()) == 1 })
			if saved, err := database.TaskPlans(t.Context(), "conv1"); err != nil || len(saved) != 1 || todoCount(s) != 2 {
				t.Fatalf("unexpected auto-start state: plans=%d todos=%d err=%v", len(saved), todoCount(s), err)
			}
			// Admission reads must not import a link from notes or legacy metadata.
			set, err := repositorystore.New(database).TodoRepositories(t.Context(), todo.ID)
			if err != nil || tc.saved == "" && len(set.Repositories) != 0 {
				t.Fatalf("read changed saved associations: %+v, %v", set, err)
			}
		})
	}
}

func TestTaskPlanRepositoryDuplicateDistinctReasonsPersist(t *testing.T) {
	const link = "https://github.com/example/project/issues/17"
	s, f, database, todo := repositoryDuplicateService(t, link)
	other, err := s.createTodo(t.Context(), "Document the parser", "", "conv1", "")
	mustDo(t, err)
	addRepositoryDuplicateLinks(t, s, other.ID, link)
	valid := []TaskDistinctFrom{
		{TodoID: todo.ID, Reason: "This task documents the public interface; the existing task repairs parsing."},
		{TodoID: other.ID, Reason: "This task covers migration examples, not the existing reference documentation."},
	}
	for _, tc := range []struct {
		name string
		in   any
	}{
		{"missing", nil},
		{"empty reason", []TaskDistinctFrom{{TodoID: todo.ID, Reason: " \n "}}},
		{"missing todo", []TaskDistinctFrom{{Reason: "Separate work"}}},
		{"wrong todo", []TaskDistinctFrom{{TodoID: "todo_other", Reason: "Separate work"}}},
		{"only one of two conflicts", valid[:1]},
		{"duplicate declarations", []TaskDistinctFrom{valid[0], valid[0]}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, isErr := tool(t, s, "task_plan", briefTask(map[string]any{"prompt": link, "distinct_from": tc.in}))
			if !isErr {
				t.Fatalf("accepted invalid distinct-work declaration: %s", got)
			}
			assertRepositoryDuplicateNoDispatch(t, s, f, database, 0, 2)
		})
	}
	got, isErr := tool(t, s, "task_plan", briefTask(map[string]any{
		"readonly": false, "owner_step": ownerStepOutward, "prompt": link, "distinct_from": valid,
	}))
	if isErr {
		t.Fatal(got)
	}
	rows, err := database.TaskPlans(t.Context(), "conv1")
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	plan, err := s.loadPlan(t.Context(), rows[0].ID)
	if err != nil || plan.Tasks[0].Brief == nil || !slices.Equal(plan.Tasks[0].Brief.DistinctFrom, valid) {
		t.Fatalf("plan brief lost reasons: %+v, %v", plan, err)
	}
	// The original may close while the distinct-work card waits; that is not a new conflict.
	s.todos.mu.Lock()
	s.todos.todos[other.ID].DoneAt = new(time.Now())
	s.todos.mu.Unlock()
	started, err := s.startPlan(t.Context(), plan.ID, nil, false)
	if err != nil || started.Tasks[0].TodoID == "" {
		t.Fatalf("separate work could not start: %+v, %v", started, err)
	}
	waitFor(t, "distinct worker start", func() bool { return len(f.started()) == 1 })
	restarted, _ := newQuietServiceOn(t, database)
	mustDo(t, restarted.ensureTodosLoaded(t.Context()))
	brief, ok := restarted.briefOfTodo(started.Tasks[0].TodoID)
	if !ok || !slices.Equal(brief.DistinctFrom, valid) {
		t.Fatalf("stored brief lost distinct-work reasons after restart: %+v", brief)
	}
	brief.DistinctFrom[0].Reason = "Changed by a reader"
	again, _ := restarted.briefOfTodo(started.Tasks[0].TodoID)
	if !slices.Equal(again.DistinctFrom, valid) {
		t.Fatal("a returned brief aliases its immutable record")
	}
}

func TestTaskPlanRepositoryDuplicatePreservesExplicitReuse(t *testing.T) {
	for _, field := range []string{"continues", "todo_id"} {
		t.Run(field, func(t *testing.T) {
			const link = "https://github.com/example/project/issues/17"
			s, f, database, todo := repositoryDuplicateService(t, link)
			args := briefTask(map[string]any{"readonly": false, "prompt": link, field: todo.ID, "continues_why": "Owner-requested follow-up"})
			got, isErr := tool(t, s, "task_plan", args)
			if isErr {
				t.Fatalf("refused explicit %s: %s", field, got)
			}
			assertRepositoryDuplicateNoDispatch(t, s, f, database, 1, 1)
		})
	}
}

func TestTaskPlanRepositoryDuplicateRechecksWaitingCards(t *testing.T) {
	const link = "https://github.com/example/project/issues/17"
	for _, edit := range []bool{false, true} {
		t.Run(fmt.Sprintf("edited=%t", edit), func(t *testing.T) {
			s, f, database, todo := repositoryDuplicateService(t)
			prompt := link
			if edit {
				prompt = "Unrelated work"
				addRepositoryDuplicateLinks(t, s, todo.ID, link)
			}
			got, isErr := tool(t, s, "task_plan", briefTask(map[string]any{"readonly": false, "owner_step": ownerStepOutward, "prompt": prompt}))
			if isErr {
				t.Fatal(got)
			}
			rows, err := database.TaskPlans(t.Context(), "conv1")
			if err != nil || len(rows) != 1 {
				t.Fatal(rows, err)
			}
			var edits []PlanTask
			if edit {
				// Card edits cannot inject an unvalidated distinct-work override.
				edits = []PlanTask{{Prompt: link, DistinctFrom: []TaskDistinctFrom{{TodoID: todo.ID, Reason: "Injected by an edit"}}}}
			} else {
				addRepositoryDuplicateLinks(t, s, todo.ID, link)
			}
			if _, err := s.startPlan(t.Context(), rows[0].ID, edits, false); err == nil || !strings.Contains(err.Error(), todo.ID) {
				t.Fatalf("waiting card bypassed conflict: %v", err)
			}
			assertRepositoryDuplicateNoDispatch(t, s, f, database, 1, 1)
			plan, err := s.loadPlan(t.Context(), rows[0].ID)
			if err != nil || plan.State != planOpen {
				t.Fatal("refused card no longer waits", plan, err)
			}
		})
	}
}

type failedDuplicateRepositoryStore struct{}

func (failedDuplicateRepositoryStore) TodoRepositories(context.Context, string) (repository.TaskSet, error) {
	return repository.TaskSet{}, errors.New("test repository read failure")
}

func TestTaskPlanRepositoryDuplicateFailsClosedOnReadError(t *testing.T) {
	const link = "https://github.com/example/project/issues/17"
	_, _, database, _ := repositoryDuplicateService(t, link)
	s, f := newQuietServiceOn(t, overrideRepos(repositorystore.New(database), failedDuplicateRepositoryStore{}))
	got, isErr := tool(t, s, "task_plan", briefTask(map[string]any{"prompt": link}))
	if !isErr || !strings.Contains(got, "test repository read failure") {
		t.Fatalf("repository read failure was ignored: %s", got)
	}
	assertRepositoryDuplicateNoDispatch(t, s, f, database, 0, 1)
}

func TestTaskPlanRepositoryDuplicateFailsClosedWithoutStore(t *testing.T) {
	s, f := newQuietService(t)
	if _, err := s.createTodo(t.Context(), "Existing work", "", "", ""); err != nil {
		t.Fatal(err)
	}
	got, isErr := tool(t, s, "task_plan", briefTask(map[string]any{"prompt": "https://github.com/example/project/issues/17"}))
	if !isErr || !strings.Contains(got, "repository links are unavailable") || todoCount(s) != 1 || len(f.started()) != 0 {
		t.Fatalf("missing association store was ignored: %s", got)
	}
}

func TestTaskPlanRepositoryDuplicateLeaderCannotBypass(t *testing.T) {
	const link = "https://github.com/example/project/issues/17"
	s, f, database, todo := repositoryDuplicateService(t, link)
	scope := &leaderScope{task: todo, agent: TodoAgent{MachineID: "box", SessionID: "leader", Cwd: "/code/app"}}
	task := briefTask(map[string]any{"readonly": false, "prompt": link})
	raw, _ := json.Marshal(task)
	if _, err := s.taskPlanFrom(t.Context(), "box", "leader:box/leader", raw, scope); err == nil || !strings.Contains(err.Error(), todo.ID) {
		t.Fatalf("leader worker bypassed conflict: %v", err)
	}
	assertRepositoryDuplicateNoDispatch(t, s, f, database, 0, 1)
	task = briefTask(map[string]any{"readonly": false, "prompt": link,
		"distinct_from": []TaskDistinctFrom{{TodoID: todo.ID, Reason: "A bounded documentation worker, separate from the parent implementation."}}})
	raw, _ = json.Marshal(task)
	tasks, err := scope.workerTasks(raw)
	if err != nil || len(tasks) != 1 || len(tasks[0].DistinctFrom) != 1 {
		t.Fatal("leader schema lost the explicit distinction", tasks, err)
	}
	mustDo(t, s.checkPlanRepositoryDuplicates(t.Context(), tasks))
}
