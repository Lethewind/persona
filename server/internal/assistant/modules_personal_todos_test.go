package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
)

const personalModuleID = "personal-todos"
const personalItems = modapi.PersonalTodosPath + "/items"
const personalImport = modapi.PersonalTodosPath + "/import/reminders"

func personalTodoEnv(t *testing.T, st Store) *todoEnv {
	t.Helper()
	f := newFakeHub().withMachine()
	s := withSettings(t, f, New(Options{
		Hub: f, Store: func() Store { return st }, Logf: testLogf(t),
		ModulesOff: ReadModuleSwitch(t.Context(), st, t.Logf),
	}))
	return &todoEnv{t: t, s: s, f: f}
}

func setPersonalModule(t *testing.T, st Store, experiment bool, sw ModuleSwitch) {
	t.Helper()
	if err := st.PutSetting(t.Context(), settingsKey, map[string]bool{"tasks_kernel": experiment}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(t.Context(), modulesKey, sw); err != nil {
		t.Fatal(err)
	}
}

func personalModuleCompiled() bool {
	return slices.ContainsFunc(kernel.Builtin(), func(m modapi.Module) bool { return m.Info().ID == personalModuleID })
}

func TestPersonalTodosModuleSwitch(t *testing.T) {
	st := &memStore{}
	assert := func(e *todoEnv, enabled bool) {
		t.Helper()
		if got := slices.Contains(e.s.moduleFeatures(), "module."+personalModuleID); got != enabled {
			t.Fatalf("published module flag = %v, want %v", got, enabled)
		}
		patterns := e.s.Routes()
		checked := 0
		for _, pattern := range assistantwire.Routes {
			method, path, _ := strings.Cut(pattern, " ")
			if !strings.HasPrefix(path, modapi.PersonalTodosPath+"/") {
				continue
			}
			checked++
			if slices.Contains(patterns, pattern) != enabled {
				t.Errorf("%s registration: want enabled = %v", pattern, enabled)
			}
			want := map[bool]int{false: http.StatusNotFound, true: http.StatusForbidden}[enabled]
			path = strings.ReplaceAll(path, "{id}", "todo_example")
			for _, role := range []string{"answer", roleExtension} {
				// The items read is the one checklist GET opened to a scoped extension; the hub attests todos.read (#34745).
				expect := map[bool]int{true: http.StatusOK, false: want}[role == roleExtension && enabled && method == http.MethodGet && path == personalItems]
				if w := e.doAs(role, method, path, "{}"); w.Code != expect {
					t.Errorf("%s as %s with enabled %v: %d %s, want %d", pattern, role, enabled, w.Code, w.Body, expect)
				}
			}
		}
		if checked != 13 {
			t.Fatalf("checked %d personal routes, want 13", checked)
		}
	}
	live := personalTodoEnv(t, st)
	assert(live, false)
	if personalModuleCompiled() {
		for _, on := range []bool{true, false, true} {
			switchTestModule(t, live.s, personalModuleID, on)
			assert(live, on)
		}
	}
}

func personalRequest[T any](t *testing.T, e *todoEnv, method, path, body string, status int) T {
	t.Helper()
	w := e.do(method, path, body)
	if w.Code != status {
		t.Fatalf("%s %s: %d %s, want %d", method, path, w.Code, w.Body, status)
	}
	var out T
	if status != http.StatusNoContent {
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

type personalItemResponse struct {
	Item modapi.PersonalTodo `json:"item"`
}

type personalListResponse struct {
	Items []modapi.PersonalTodo `json:"items"`
}

func TestPersonalTodosSharePostgresWithLegacyClients(t *testing.T) {
	if !personalModuleCompiled() {
		t.Skip("personal-todos is excluded from this build")
	}
	d := todoTestDB(t)
	st := repositorystore.New(d)
	off := personalTodoEnv(t, st)
	legacy := off.create("A legacy note")
	first := `{"items":[{"external_id":"milk","title":"Buy milk","notes":"Two bottles","due_date":"2026-12-01"}]}`
	if got := importBatch(t, off, first); got != (ImportResult{Created: 1}) {
		t.Fatalf("legacy import while off = %+v", got)
	}
	milk := todoTitled(off, "Buy milk")
	if milk == nil {
		t.Fatal("legacy import did not create its item")
	}
	milkURL := personalItems + "/" + milk.ID

	setPersonalModule(t, st, true, ModuleSwitch{Enabled: []string{personalModuleID}})
	on := personalTodoEnv(t, st)
	fromModule := personalRequest[personalItemResponse](t, on, "POST", personalItems, `{"title":"  Call the dentist  ","due_date":"2026-12-02"}`, 201).Item
	moduleURL := personalItems + "/" + string(fromModule.ID)
	if got := on.get(string(fromModule.ID)); got.Title != "Call the dentist" || got.DueDate != "2026-12-02" {
		t.Fatalf("legacy endpoint did not see the module-created item: %+v", got)
	}
	list := personalRequest[personalListResponse](t, on, "GET", personalItems, "", 200).Items
	for _, id := range []string{legacy.ID, milk.ID, string(fromModule.ID)} {
		if !slices.ContainsFunc(list, func(item modapi.PersonalTodo) bool { return string(item.ID) == id }) {
			t.Fatalf("missing item %s in the shared list: %+v", id, list)
		}
	}
	marked := personalRequest[personalItemResponse](t, on, "PUT", moduleURL+"/someday", "", 200).Item
	if marked.SomedayUntil.IsZero() {
		t.Fatal("Someday did not set a mark")
	}
	if got := personalRequest[personalItemResponse](t, on, "DELETE", moduleURL+"/someday", "", 200).Item; !got.SomedayUntil.IsZero() {
		t.Fatal("Someday mark was not cleared")
	}
	if got := personalRequest[personalItemResponse](t, on, "PUT", moduleURL+"/restored", "", 200).Item; got.RestoredAt.IsZero() {
		t.Fatal("restore did not set a mark")
	}
	personalRequest[personalItemResponse](t, on, "PATCH", moduleURL, `{"done":true}`, 200)
	if got := on.get(string(fromModule.ID)); got.DoneAt == nil {
		t.Fatal("legacy endpoint did not see the completion")
	}
	if got := personalRequest[personalItemResponse](t, on, "PATCH", moduleURL, `{"done":false}`, 200).Item; !got.DoneAt.IsZero() || got.DueDate != "2026-12-02" {
		t.Fatalf("reopening should keep an omitted due date: %+v", got)
	}
	if got := personalRequest[personalItemResponse](t, on, "PATCH", moduleURL, `{"done":true,"due_date":null}`, 200).Item; got.DoneAt.IsZero() || got.DueDate != "" {
		t.Fatalf("completing should clear an explicit null due date: %+v", got)
	}

	personalRequest[personalItemResponse](t, on, "PATCH", milkURL, `{"title":"Buy oat milk","notes":"Local note"}`, 200)
	second := strings.Replace(first, "2026-12-01", "2026-12-03", 1)
	if got := personalRequest[modapi.ReminderImportResult](t, on, "POST", personalImport, second, 200); got != (modapi.ReminderImportResult{Updated: 1}) {
		t.Fatalf("module re-import = %+v", got)
	}
	if got := on.get(milk.ID); got.Title != "Buy oat milk" || got.Notes != "Local note" || got.DueDate != "2026-12-03" {
		t.Fatalf("module import overwrote fields that did not change at the source: %+v", got)
	}
	if got := importBatch(t, on, second); got != (ImportResult{Unchanged: 1}) {
		t.Fatalf("legacy API did not see the module's fingerprint: %+v", got)
	}

	third := `{"items":[{"external_id":"flowers","title":"Order flowers"}]}`
	if got := personalRequest[modapi.ReminderImportResult](t, on, "POST", personalImport, third, 200); got != (modapi.ReminderImportResult{Created: 1}) {
		t.Fatalf("new module import = %+v", got)
	}
	flowers := todoTitled(on, "Order flowers")
	if flowers == nil {
		t.Fatal("legacy endpoint did not see the module import")
	}
	on.must("DELETE", "/api/v1/todos/"+flowers.ID, "")
	if got := personalRequest[modapi.ReminderImportResult](t, on, "POST", personalImport, third, 200); got != (modapi.ReminderImportResult{Skipped: 1}) {
		t.Fatalf("module import did not honor legacy deletion: %+v", got)
	}

	personalRequest[struct{}](t, on, "DELETE", milkURL, "", 204)
	setPersonalModule(t, st, true, ModuleSwitch{})
	restarted := personalTodoEnv(t, st)
	if got := importBatch(t, restarted, second); got != (ImportResult{Skipped: 1}) {
		t.Fatalf("legacy import after disabling did not honor the module deletion: %+v", got)
	}
	if w := restarted.do("GET", "/api/v1/todos/"+milk.ID, ""); w.Code != http.StatusNotFound {
		t.Fatalf("deleted item was revived: %d %s", w.Code, w.Body)
	}
	if got := restarted.get(string(fromModule.ID)); got.DoneAt == nil {
		t.Fatal("disabling the module lost the item or its completion")
	}
}

func TestPersonalTodoDetailsOnLegacyAndNewItems(t *testing.T) {
	if !personalModuleCompiled() {
		t.Skip("personal-todos is excluded from this build")
	}
	d := todoTestDB(t)
	st := repositorystore.New(d)
	setPersonalModule(t, st, true, ModuleSwitch{Enabled: []string{personalModuleID}})
	e := personalTodoEnv(t, st)

	old := e.create("An existing note")
	oldURL := personalItems + "/" + old.ID
	details := `"section":"  Errands  ","checklist":[{"id":"pickup","title":"Pick up parcel","done":true}]`
	want := `"section":"Errands","checklist":[{"id":"pickup","title":"Pick up parcel","done":true}]`
	for _, req := range []struct {
		method, path, body string
		status             int
	}{
		{"PATCH", oldURL, "{" + details + "}", 200},
		{"POST", personalItems, `{"title":"A new note",` + details + "}", 201},
		{"PATCH", oldURL, `{"notes":"Ask at the desk"}`, 200},
		{"GET", oldURL, "", 200},
	} {
		w := e.do(req.method, req.path, req.body)
		if w.Code != req.status || !strings.Contains(w.Body.String(), want) {
			t.Fatalf("%s %s: %d %s, want %d with %s", req.method, req.path, w.Code, w.Body, req.status, want)
		}
	}
	if w := e.do("GET", personalItems, ""); w.Code != 200 || strings.Count(w.Body.String(), want) != 2 {
		t.Fatalf("list did not read both sets of details: %d %s", w.Code, w.Body)
	}
	if w := e.do("PATCH", oldURL, `{"title":"Must not be saved","checklist":[{"id":"x","title":"  "}]}`); w.Code != 400 {
		t.Fatalf("invalid checklist: %d %s", w.Code, w.Body)
	}
	if w := e.do("PATCH", oldURL, `{"section":"","checklist":[]}`); w.Code != 200 ||
		strings.Contains(w.Body.String(), "Errands") || strings.Contains(w.Body.String(), "Pick up parcel") ||
		!strings.Contains(w.Body.String(), "An existing note") {
		t.Fatalf("clear: %d %s", w.Code, w.Body)
	}
}

func TestPersonalTodoDetailsValidation(t *testing.T) {
	section := strings.Repeat("界", 64)
	checklist := make([]modapi.PersonalTodoStep, 51)
	for i := range checklist {
		checklist[i] = modapi.PersonalTodoStep{ID: modapi.PersonalTodoStepID(fmt.Sprint(i)), Title: "A step"}
	}
	if edit, err := personalTodoDetailsEdit(modapi.PersonalTodoPlan{Section: new(" " + section + " "), Checklist: checklist[:50]}); err != nil ||
		edit.Section == nil || *edit.Section != section || len(edit.Checklist) == 0 {
		t.Fatalf("valid rune and checklist limits: %+v, %v", edit, err)
	}
	for _, plan := range []modapi.PersonalTodoPlan{
		{Section: new(section + "界")}, {Checklist: checklist},
		{Checklist: []modapi.PersonalTodoStep{{ID: "  ", Title: "A step"}}},
		{Checklist: []modapi.PersonalTodoStep{{ID: "step", Title: "A step"}, {ID: " step ", Title: "Another step"}}},
	} {
		if _, err := personalTodoDetailsEdit(plan); !errors.Is(err, modapi.ErrPersonalTodoInvalid) {
			t.Errorf("invalid details %+v: %v", plan, err)
		}
	}
}

func TestPersonalTodoVisibilitiesExplicitSwitch(t *testing.T) {
	for v, want := range map[todoVerdict]modapi.PersonalTodoVisibility{todoShown: modapi.PersonalTodoShown, todoHidden: modapi.PersonalTodoHidden, todoUntold: modapi.PersonalTodoUntold, 99: modapi.PersonalTodoUntold} {
		if got := personalTodoVisibilities(map[string]todoVerdict{"x": v})["x"]; got != want {
			t.Fatalf("verdict %d -> %d, want %d", v, got, want)
		}
	}
}

type personalTodoLinkReadStore struct {
	Store   *repositorystore.Store
	batches [][]string
}

func (s *personalTodoLinkReadStore) PersonalTodoTaskIDs(ctx context.Context, ids []string) (map[string][]string, error) {
	s.batches = append(s.batches, slices.Clone(ids))
	return s.Store.PersonalTodoTaskIDs(ctx, ids)
}

func TestPersonalTodosBatchLinkedTaskSummaries(t *testing.T) {
	st := &personalTodoLinkReadStore{Store: personalTodoHandoffStore(t)}
	now := time.Now().UTC()
	ctx := t.Context()
	for _, row := range []db.TodoRow{
		{ID: "todo_open", Title: "An open task", ItemType: db.ItemTypeTask, CreatedAt: now, UpdatedAt: now}, {ID: "todo_done", Title: "A completed task", ItemType: db.ItemTypeTask, CreatedAt: now, UpdatedAt: now}, {ID: "todo_unrelated", Title: "Unrelated task", ItemType: db.ItemTypeTask, CreatedAt: now, UpdatedAt: now},
	} {
		if err := st.Store.CreateTodo(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.Store.UpdateTodo(ctx, "todo_done", nil, nil, new(true), now); err != nil {
		t.Fatal(err)
	}
	e := personalTodoEnv(t, overrideRepos(st.Store, st))
	first, second := e.create("First note"), e.create("Second note")
	for _, link := range []db.TaskLinkRow{
		{ID: "first-open", TaskID: "todo_open", Kind: db.PersonalTodoLinkKind, ExternalRef: first.ID}, {ID: "first-done", TaskID: "todo_done", Kind: db.PersonalTodoLinkKind, ExternalRef: first.ID},
		{ID: "second-done", TaskID: "todo_done", Kind: db.PersonalTodoLinkKind, ExternalRef: second.ID}, {ID: "other", TaskID: "todo_unrelated", Kind: "artifact", ExternalRef: first.ID},
	} {
		link.Role, link.CreatedAt, link.UpdatedAt = db.TaskLinkReference(), now, now
		if _, err := st.Store.TaskLinks().CreateLink(ctx, link); err != nil {
			t.Fatal(err)
		}
	}
	list := personalRequest[personalListResponse](t, e, "GET", personalItems, "", 200)
	if len(list.Items) != 2 || len(st.batches) != 1 || !slices.Contains(st.batches[0], first.ID) || !slices.Contains(st.batches[0], second.ID) {
		t.Fatalf("loaded links in batches %v, items: %+v", st.batches, list.Items)
	}
	done := modapi.PersonalTodoLinkedTask{ID: "todo_done", Title: "A completed task", Phase: assistantwire.CoreTaskPhaseDone}
	open := modapi.PersonalTodoLinkedTask{ID: "todo_open", Title: "An open task", Phase: assistantwire.CoreTaskPhaseIdle}
	for _, item := range list.Items {
		want := []modapi.PersonalTodoLinkedTask{done}
		if string(item.ID) == first.ID {
			want = append(want, open)
		}
		if !slices.Equal(item.LinkedTasks, want) || !item.DoneAt.IsZero() {
			t.Fatalf("item %s links = %+v, want %+v, completed = %v", item.ID, item.LinkedTasks, want, !item.DoneAt.IsZero())
		}
	}
	got := personalRequest[personalItemResponse](t, e, "GET", personalItems+"/"+first.ID, "", 200).Item
	if !slices.Equal(got.LinkedTasks, []modapi.PersonalTodoLinkedTask{done, open}) {
		t.Fatalf("detail linked tasks: %+v", got)
	}
}

func TestPersonalTodosKeepMixedHistoryOnTheSameID(t *testing.T) {
	if !personalModuleCompiled() {
		t.Skip("personal-todos is excluded from this build")
	}
	d := todoTestDB(t)
	st := repositorystore.New(d)
	now := time.Now().UTC()
	due := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	for _, row := range []db.TodoRow{
		{ID: "todo_task", Title: "Task only", ItemType: db.ItemTypeTask, CreatedAt: now, UpdatedAt: now}, {ID: "todo_mixed", Title: "Shared task", PlanID: "older-plan", ItemType: db.ItemTypePersonal, DueDate: &due, CreatedAt: now, UpdatedAt: now},
	} {
		if err := d.CreateTodo(t.Context(), row); err != nil {
			t.Fatal(err)
		}
	}
	setPersonalModule(t, st, true, ModuleSwitch{Enabled: []string{personalModuleID}})
	e := personalTodoEnv(t, st)
	path := personalItems + "/todo_mixed"
	for _, req := range []struct {
		method, path, body string
		status             int
	}{
		{"GET", personalItems + "/todo_task", "", 404}, {"POST", personalItems + "/todo_task/delegate", "", 404}, {"POST", personalItems + "/todo_missing/delegate", "", 404},
		{"GET", personalItems + "/todo_task/handoff", "", 404}, {"POST", personalItems + "/todo_task/handoff", `{"text":"Investigate"}`, 404},
		{"GET", path + "/handoff", "", 409}, {"POST", path + "/handoff", `{"text":"Investigate"}`, 409}, {"DELETE", path, "", 409},
		{"PATCH", path, `{"title":"Replace shared title"}`, 409}, {"PATCH", path, `{"done":true}`, 409}, {"PATCH", path, `{"section":"Shared work"}`, 409}, {"PATCH", path, `{"checklist":[]}`, 409},
	} {
		if w := e.do(req.method, req.path, req.body); w.Code != req.status {
			t.Errorf("%s %s: %d %s, want %d", req.method, req.path, w.Code, w.Body, req.status)
		}
	}
	projection := personalRequest[struct {
		Entries []struct {
			ID string `json:"id"`
		} `json:"entries"`
	}](t, e, "GET", modapi.PersonalTodosPath+"/calendar?from=2026-12-01&to=2026-12-07", "", 200)
	if projection.Entries == nil || len(projection.Entries) != 0 {
		t.Fatalf("the personal calendar should leave out the task with a schedule: %+v", projection)
	}
	personalRequest[personalItemResponse](t, e, "PATCH", path, `{"due_date":"2026-12-04"}`, 200)
	if got := e.get("todo_mixed"); got.Title != "Shared task" || got.DoneAt != nil || got.DueDate != "2026-12-04" {
		t.Fatalf("shared task after scheduling: %+v", got)
	}
	for range 2 {
		if got := personalRequest[personalDelegationResponse](t, e, "POST", path+"/delegate", "", 200); got.TaskID != "todo_mixed" {
			t.Fatalf("historical mixed item returned a different task ID: %+v", got)
		}
	}
	if rows, err := d.ListTodos(t.Context()); err != nil || len(rows) != 2 {
		t.Fatalf("mixed item delegation wrote a row: %v, %v", rows, err)
	}
	e.must("PATCH", "/api/v1/todos/todo_mixed", `{"title":"Edit the existing task","done":true}`)
	if got := personalRequest[personalItemResponse](t, e, "GET", path, "", 200).Item; got.Title != "Edit the existing task" ||
		got.DoneAt.IsZero() || !got.ScheduleOnly {
		t.Fatalf("legacy writes did not reach the mixed item: %+v", got)
	}
	if got := personalRequest[personalListResponse](t, e, "GET", personalItems, "", 200).Items; got == nil || len(got) != 0 {
		t.Fatalf("the pure checklist should be an empty array: %+v", got)
	}

	captured := personalRequest[personalItemResponse](t, e, "POST", personalItems, `{"title":"Captured for myself"}`, 201).Item
	e.must("PATCH", "/api/v1/todos/"+string(captured.ID), `{"item_type":"task"}`)
	got := personalRequest[personalItemResponse](t, e, "GET", personalItems+"/"+string(captured.ID), "", 200).Item
	if !got.ScheduleOnly || got.ID != captured.ID {
		t.Fatalf("legacy promotion lost the personal association: %+v", got)
	}
}

func TestPersonalTodosReminderLoopAcrossLiveSwitches(t *testing.T) {
	if !personalModuleCompiled() {
		t.Skip("personal-todos is excluded from this build")
	}
	st := repositorystore.New(todoTestDB(t))
	setPersonalModule(t, st, true, ModuleSwitch{Enabled: modapi.TasksExperimentModules()})
	e := personalTodoEnv(t, st)
	past := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
	schedule := func(title string) string {
		return string(mustMarshal(map[string]any{"title": title, "remind_at": past}))
	}
	first := personalRequest[personalItemResponse](t, e, "POST", personalItems, schedule("First checklist reminder"), 201).Item
	mixed := personalRequest[personalItemResponse](t, e, "POST", personalItems, schedule("Shared reminder"), 201).Item
	e.must("PATCH", "/api/v1/todos/"+string(mixed.ID), `{"item_type":"task"}`)
	for range 2 {
		for _, id := range []modapi.PersonalTodoID{first.ID, mixed.ID} {
			personalRequest[personalDelegationResponse](t, e, "POST", personalItems+"/"+string(id)+"/delegate", "", 200)
		}
	}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); e.s.Run(ctx) }()
	t.Cleanup(func() {
		stop()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("manager did not join the reminder loop on shutdown")
		}
	})
	awaitReminder := func(id string) {
		t.Helper()
		wantKey := "todo-remind:" + id + "@" + past.Format(time.RFC3339)
		waitForCondition(t, 5*time.Second, wantKey, func() bool {
			return slices.ContainsFunc(e.f.pushed(), func(n Notification) bool { return n.RelatedKey == wantKey && n.Level == "P0" })
		})
	}
	awaitReminder(string(first.ID))
	awaitReminder(string(mixed.ID))
	switchTestModule(t, e.s, personalModuleID, false)
	created := personalRequest[struct{ Todo Todo }](t, e, "POST", "/api/v1/todos", schedule("Core reminder while off"), 200)
	awaitReminder(created.Todo.ID)
	switchTestModule(t, e.s, personalModuleID, true)
	next := personalRequest[personalItemResponse](t, e, "POST", personalItems, schedule("Another checklist reminder"), 201).Item
	awaitReminder(string(next.ID))
	for _, id := range []string{string(first.ID), string(mixed.ID), created.Todo.ID, string(next.ID)} {
		if got := e.get(id); got.RemindedAt == nil {
			t.Fatalf("reminder for %s was delivered without a claim", id)
		}
	}
	if pushes := e.f.pushed(); len(pushes) != 4 {
		t.Fatalf("expected one push per reminder, got %+v", pushes)
	}
}
