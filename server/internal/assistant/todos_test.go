//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"net/http/httptest"
	"os"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant/todo/statestore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The todos (todos.go, todo_decisions.go, todo_sessions.go) as the apps reach them and as the hub snapshot reports them.

func TestTodosCRUDAndPatch(t *testing.T) {
	todoStores(t, func(t *testing.T, e *todoEnv, _ *db.DB) {
		if w := e.do("POST", "/api/v1/todos", `{"title":""}`); w.Code != http.StatusBadRequest {
			t.Fatalf("empty title: %d", w.Code)
		}
		w := e.must("POST", "/api/v1/todos", `{"title":"天气 App 发 1.3 版","notes":"测试说明"}`)
		if !strings.Contains(w.Body.String(), `"agents":[]`) {
			t.Fatalf("created = %s", w.Body)
		}
		var created struct{ Todo Todo }
		_ = json.Unmarshal(w.Body.Bytes(), &created)
		id := created.Todo.ID
		if id == "" || created.Todo.Title != "天气 App 发 1.3 版" || created.Todo.Notes != "测试说明" {
			t.Fatalf("created = %+v", created.Todo)
		}
		if w := e.must("GET", "/api/v1/todos", ""); !strings.Contains(w.Body.String(), `"agents":[]`) || e.list()[0].ID != id {
			t.Fatalf("list = %s", w.Body)
		}

		var patched struct{ Todo Todo }
		_ = json.Unmarshal(e.must("PATCH", "/api/v1/todos/"+id, `{"title":"新标题"}`).Body.Bytes(), &patched)
		if patched.Todo.Title != "新标题" || patched.Todo.Notes != "测试说明" {
			t.Fatalf("patched = %+v", patched.Todo)
		}
		_ = json.Unmarshal(e.must("PATCH", "/api/v1/todos/"+id, `{"done":true}`).Body.Bytes(), &patched)
		if patched.Todo.DoneAt == nil {
			t.Fatal("not done")
		}
		_ = json.Unmarshal(e.must("PATCH", "/api/v1/todos/"+id, `{"done":false}`).Body.Bytes(), &patched)
		if patched.Todo.DoneAt != nil || patched.Todo.ReopenedAt == nil {
			t.Fatalf("reopened = %+v", patched.Todo)
		}
		todosToldNow(t, e.s)
		if got := e.f.eventTypes(); !strings.Contains(got, "todos") {
			t.Fatalf("the apps were not told: %q", got)
		}

		e.must("DELETE", "/api/v1/todos/"+id, "")
		if w := e.do("PATCH", "/api/v1/todos/"+id, `{"done":false}`); w.Code != http.StatusNotFound {
			t.Fatalf("PATCH after delete: %d", w.Code)
		}
	})
}

// An agent works for one todo at a time: linked to another it moved; a done todo is on no session, reopened it is back.
func TestTodoAgentLinkTransferAndUnlink(t *testing.T) {
	todoStores(t, func(t *testing.T, e *todoEnv, _ *db.DB) {
		e.f.setSessions("macbook", proto.Session{MachineID: "macbook", SessionID: "s1", Title: "测试 Agent", Cwd: "/code/weather", Agent: "claude"})
		t1, t2 := e.create("待办 1"), e.create("待办 2")
		e.must("PUT", "/api/v1/todos/"+t1.ID+"/agents/macbook/s1", "")
		if got := e.todoOf("macbook", "s1"); got != t1.ID {
			t.Fatalf("s1 on %q", got)
		}
		if a := agentOf(*e.get(t1.ID), "s1"); a == nil || a.Title != "测试 Agent" || a.Cwd != "/code/weather" || a.Agent != "claude" {
			t.Fatalf("agent = %+v", a)
		}
		snap := e.f.lastSnapshot()
		if snap.Todos == nil || len(snap.Todos.Links) != 1 || snap.Todos.Links[0].Title != "待办 1" {
			t.Fatalf("the hub was told %+v", snap.Todos)
		}

		e.must("PUT", "/api/v1/todos/"+t2.ID+"/agents/macbook/s1", "")
		if got := e.todoOf("macbook", "s1"); got != t2.ID {
			t.Fatalf("s1 on %q after the move", got)
		}
		if a := agentOf(*e.get(t1.ID), "s1"); a == nil || a.ReleasedAt == nil {
			t.Fatalf("todo 1's agent = %+v", a)
		}
		if a := agentOf(*e.get(t2.ID), "s1"); a == nil || a.ReleasedAt != nil {
			t.Fatalf("todo 2's agent = %+v", a)
		}

		e.must("PATCH", "/api/v1/todos/"+t2.ID, `{"done":true}`)
		if got := e.todoOf("macbook", "s1"); got != "" {
			t.Fatalf("s1 on a done todo: %q", got)
		}
		if w := e.do("PUT", "/api/v1/todos/"+t2.ID+"/agents/macbook/s2", ""); w.Code != http.StatusConflict {
			t.Fatalf("link to a done todo: %d", w.Code)
		}
		e.must("PATCH", "/api/v1/todos/"+t2.ID, `{"done":false}`)
		if got := e.todoOf("macbook", "s1"); got != t2.ID {
			t.Fatalf("s1 after the reopen: %q", got)
		}
		e.must("DELETE", "/api/v1/todos/"+t2.ID+"/agents/macbook/s1", "")
		if got := e.todoOf("macbook", "s1"); got != "" {
			t.Fatalf("s1 after its removal: %q", got)
		}
		if w := e.do("DELETE", "/api/v1/todos/"+t2.ID+"/agents/macbook/nope", ""); w.Code != http.StatusNotFound {
			t.Fatalf("removing an agent it never had: %d", w.Code)
		}
	})
}

// countingStore counts the agents' title writes.
type countingStore struct {
	DB            *db.DB
	snapshotCalls atomic.Int64
}

func (c *countingStore) UpdateTodoAgentSnapshot(ctx context.Context, machineID, sessionID, title, startError string) error {
	c.snapshotCalls.Add(1)
	return c.DB.UpdateTodoAgentSnapshot(ctx, machineID, sessionID, title, startError)
}

// The links keep the agents' titles and start errors as their sessions say: written once however many lists come
// while it is on its way.
func TestTodoSnapshotAsyncUpdateAndDedupe(t *testing.T) {
	database := todoTestDB(t)
	cStore := &countingStore{DB: database}
	e := newTodoEnv(t, overrideDB(cStore.DB, cStore))
	e.f.setSessions("macbook", proto.Session{SessionID: "s1", Title: "初始标题", Cwd: "/code", Agent: "claude"})
	todo := e.create("待办 A")
	e.must("PUT", "/api/v1/todos/"+todo.ID+"/agents/macbook/s1", "")
	for range 5 {
		e.sessions("macbook", proto.Session{SessionID: "s1", Title: "新 Agent 标题", Cwd: "/code", Agent: "claude", StartError: "start failed reason"})
	}
	waitFor(t, "the title", func() bool {
		a := agentOf(*e.get(todo.ID), "s1")
		return a != nil && a.Title == "新 Agent 标题" && a.StartError == "start failed reason"
	})
	time.Sleep(100 * time.Millisecond)
	if calls := cStore.snapshotCalls.Load(); calls != 1 {
		t.Fatalf("%d writes, want 1", calls)
	}
	agents, err := database.ListAllTodoAgents(context.Background())
	if err != nil || len(agents) != 1 || agents[0].Title != "新 Agent 标题" || agents[0].StartError != "start failed reason" {
		t.Fatalf("stored: %+v %v", agents, err)
	}
}

// A working agent's title flickers its status mark: the link is written once without the mark, later lists push nothing.
func TestTodoSnapshotIgnoresTitleStatusMarks(t *testing.T) {
	database := todoTestDB(t)
	cStore := &countingStore{DB: database}
	e := newTodoEnv(t, overrideDB(cStore.DB, cStore))
	e.f.setSessions("macbook", proto.Session{SessionID: "s1", Title: "Claude Code", Cwd: "/code", Agent: "claude"})
	todo := e.create("Spinner")
	e.must("PUT", "/api/v1/todos/"+todo.ID+"/agents/macbook/s1", "")
	todosTold(t, e.s) // the link's own event is out
	linked := todosSent(e)
	e.sessions("macbook", proto.Session{SessionID: "s1", Title: "◐ Fix the build", Cwd: "/code", Agent: "claude"})
	waitFor(t, "the title", func() bool {
		a := agentOf(*e.get(todo.ID), "s1")
		return a != nil && a.Title == "Fix the build"
	})
	waitFor(t, "the first write", func() bool { return cStore.snapshotCalls.Load() == 1 })
	waitFor(t, "the first write's event", func() bool { return todosSent(e) > linked })
	todosTold(t, e.s)
	before := todosSent(e)
	for _, frame := range []string{"◓ Fix the build", "◑ Fix the build", "◒ Fix the build", "⠋ Fix the build", "✳ Fix the build", "Fix the build"} {
		e.sessions("macbook", proto.Session{SessionID: "s1", Title: frame, Cwd: "/code", Agent: "claude"})
	}
	// A session list decides at once whether a link's snapshot needs writing: a write it scheduled is either still
	// marked syncing or has already reached the store, so nothing scheduled can be missed here.
	e.s.todos.mu.Lock()
	syncing := len(e.s.todos.snapshotSyncing)
	e.s.todos.mu.Unlock()
	if calls := cStore.snapshotCalls.Load(); calls != 1 || syncing != 0 {
		t.Fatalf("%d title writes (%d under way) for one title's animation frames, want 1", calls, syncing)
	}
	todosTold(t, e.s) // any event the frames armed goes out before it is counted
	if after := todosSent(e); after != before {
		t.Fatalf("animation frames pushed %d to-do events, want none", after-before)
	}
	agents, err := database.ListAllTodoAgents(context.Background())
	if err != nil || len(agents) != 1 || agents[0].Title != "Fix the build" {
		t.Fatalf("stored: %+v %v", agents, err)
	}
}

// A device that may only answer (the watch) writes no todo.
func TestTodoRoutesReadOnlyForbidden(t *testing.T) {
	e := newTodoEnv(t, nil)
	todo := e.create("待办")
	for _, c := range []struct{ method, path, body string }{
		{"POST", "/api/v1/todos", `{"title":"手表写待办"}`},
		{"PATCH", "/api/v1/todos/" + todo.ID, `{"title":"改"}`},
		{"DELETE", "/api/v1/todos/" + todo.ID, ""},
		{"PUT", "/api/v1/todos/" + todo.ID + "/agents/m/s", ""},
		{"DELETE", "/api/v1/todos/" + todo.ID + "/agents/m/s", ""},
		{"PUT", "/api/v1/todos/" + todo.ID + "/spaces/macbook/any", ""},
		{"DELETE", "/api/v1/todos/" + todo.ID + "/spaces/macbook/any", ""},
		{"POST", "/api/v1/todos/" + todo.ID + "/decisions", `{"question":"q","choice":"c"}`},
		{"PATCH", "/api/v1/todos/" + todo.ID + "/decisions/dec_x", `{"supersedes_id":""}`},
		{"POST", "/api/v1/todos/" + todo.ID + "/done-check", ""},
		{"POST", "/api/v1/todos/" + todo.ID + "/retry", ""},
	} {
		if w := e.doAs("answer", c.method, c.path, c.body); w.Code != http.StatusForbidden {
			t.Fatalf("%s %s as the watch: %d", c.method, c.path, w.Code)
		}
	}
	if w := e.doAs("answer", "GET", "/api/v1/todos", ""); w.Code != http.StatusOK {
		t.Fatalf("the watch reads the todos: %d", w.Code)
	}
}

// The hub asks before an agent is handed work (assistant.todo_handoff) and links it after (assistant.todo_link).
func TestTodoHandoffAndLink(t *testing.T) {
	e := newTodoEnv(t, nil)
	ctx := context.Background()
	if res, err := e.s.TodoHandoff(ctx, TodoHandoff{TodoID: "nope", Text: "x"}); err != nil || res.Found || res.Text != "x" || res.Status != 404 {
		t.Fatalf("unknown todo: %+v %v", res, err)
	}
	todo := e.create("发版")
	res, err := e.s.TodoHandoff(ctx, TodoHandoff{TodoID: todo.ID, Text: "去发版"})
	if err != nil || !res.Found || res.Title != "发版" || res.DoneAt != nil || res.Text != "去发版" || res.Status != 0 {
		t.Fatalf("open todo (no decisions without a store): %+v %v", res, err)
	}
	if linked, err := e.s.TodoLink(ctx, TodoLinkParams{TodoID: todo.ID, MachineID: "box", SessionID: "s9", Cwd: "/code",
		Prompt: "<persona-context kind=\"context\" title=\"待办\">说明</persona-context>\n去发版"}); err != nil || linked.Title != "发版" {
		t.Fatalf("link: %+v %v", linked, err)
	}
	if got := e.todoOf("box", "s9"); got != todo.ID {
		t.Fatalf("linked to %q", got)
	}
	e.must("PATCH", "/api/v1/todos/"+todo.ID, `{"done":true}`)
	if res, _ := e.s.TodoHandoff(ctx, TodoHandoff{TodoID: todo.ID}); res.DoneAt == nil || res.Status != 409 {
		t.Fatalf("done todo: %+v", res)
	}
	if _, err := e.s.TodoLink(ctx, TodoLinkParams{TodoID: todo.ID, MachineID: "box", SessionID: "s8"}); !errors.Is(err, db.ErrTodoCompleted) {
		t.Fatalf("link to a done todo: %v", err)
	}
}

// What the hub shows: the open todos' links, the agents of quiet tasks (done past quietKeep left out, working for a non-quiet todo spared).
func TestTodoReport(t *testing.T) {
	e := newTodoEnv(t, nil)
	long := time.Now().Add(-quietKeep - time.Hour)
	recent := time.Now().Add(-time.Hour)
	putTodo(e.s, Todo{ID: "t_task", Title: "任务", Origin: "conv1", Agents: []TodoAgent{{MachineID: "box", SessionID: "s1"}}})
	putTodo(e.s, Todo{ID: "t_hand", Title: "手建", Agents: []TodoAgent{{MachineID: "box", SessionID: "s2"}}})
	putTodo(e.s, Todo{ID: "t_quiet", Title: "安静", Origin: "main", Quiet: true, DoneAt: &recent,
		Agents: []TodoAgent{{MachineID: "box", SessionID: "s3"}, {MachineID: "box", SessionID: "s2"}}})
	putTodo(e.s, Todo{ID: "t_old", Title: "很早", Origin: "main", Quiet: true, DoneAt: &long, Agents: []TodoAgent{{MachineID: "box", SessionID: "s4"}}})
	r := e.s.todoReport(context.Background())
	if len(r.Links) != 2 || r.Links[0].TodoID != "t_task" || !r.Links[0].Task || r.Links[1].TodoID != "t_hand" || r.Links[1].Task {
		t.Fatalf("links = %+v", r.Links)
	}
	if len(r.Quiet) != 1 || r.Quiet[0].SessionID != "s3" {
		t.Fatalf("quiet = %+v", r.Quiet)
	}
	setSettings(t, e.s, func(v *Settings) { v.Main, v.MainMachineID = "s9", "box" }) // main is never quiet (#33115)
	putTodo(e.s, Todo{ID: "t_main", Title: "主对话任务", Origin: "main", Quiet: true, DoneAt: &recent, Agents: []TodoAgent{{MachineID: "box", SessionID: "s9"}}})
	if r := e.s.todoReport(context.Background()); len(r.Quiet) != 1 || r.Quiet[0].SessionID != "s3" {
		t.Fatalf("main conversation marked quiet = %+v", r.Quiet)
	}
	e.s.publish(context.Background())
	if snap := e.f.lastSnapshot(); snap.Partial || snap.Todos == nil || len(snap.Todos.Links) != 2 {
		t.Fatalf("snapshot = %+v", snap)
	}
}

// A judgment that began before the user reopened the todo does not close it.
func TestAutoDoneKeepsTheUsersChange(t *testing.T) {
	e := newTodoEnv(t, nil)
	todo := e.create("修")
	before := time.Now()
	e.must("PATCH", "/api/v1/todos/"+todo.ID, `{"done":true}`)
	e.must("PATCH", "/api/v1/todos/"+todo.ID, `{"done":false}`)
	if ok, err := e.s.autoDoneTodo(context.Background(), todo.ID, "做完了", before); ok || err != nil {
		t.Fatalf("a stale judgment closed it: %v %v", ok, err)
	}
	if ok, err := e.s.autoDoneTodoWithGuard(context.Background(), todo.ID, "做完了", time.Now(), func(context.Context, pgx.Tx, db.TodoRow) error { before = time.Time{}; return nil }); !ok || err != nil {
		t.Fatalf("a judgment of later work: %v %v", ok, err)
	}
	if got := e.get(todo.ID); got.DoneAt == nil || got.DoneBy != db.DoneByAuto || got.DoneReason != "做完了" || !before.IsZero() {
		t.Fatalf("todo = %+v", got)
	}
}

// failingStore fails reading the todos while failLoad is set.
type failingStore struct {
	DB       *db.DB
	failLoad atomic.Bool
}

func (f *failingStore) ListTodos(ctx context.Context) ([]db.TodoRow, error) {
	if f.failLoad.Load() {
		return nil, errors.New("simulated db failure")
	}
	return f.DB.ListTodos(ctx)
}

// gatedTodoStore holds the first write after armed is set, once it has committed, until release is
// closed: a second device's write can then commit while the first one has not reached memory yet.
type gatedTodoStore struct {
	DB        *db.DB
	armed     atomic.Bool
	committed chan struct{}
	release   chan struct{}
}

func newGatedTodoStore(database *db.DB) *gatedTodoStore {
	return &gatedTodoStore{DB: database, committed: make(chan struct{}), release: make(chan struct{})}
}

func (g *gatedTodoStore) UpdateTodo(ctx context.Context, id string, title, notes *string, done *bool, at time.Time) (*db.TodoRow, error) {
	row, err := g.DB.UpdateTodo(ctx, id, title, notes, done, at)
	g.hold()
	return row, err
}

// EditTodo is the PATCH route's write (editTodo), held like UpdateTodo.
func (g *gatedTodoStore) EditTodo(ctx context.Context, id string, e db.TodoEdit, at time.Time) (*db.TodoRow, error) {
	row, err := g.DB.EditTodo(ctx, id, e, at)
	g.hold()
	return row, err
}

// Transaction also gates explicit reopen, whose edge and lifecycle changes commit together.
func (g *gatedTodoStore) Transaction(ctx context.Context, work func(pgx.Tx) error) error {
	err := g.DB.Transaction(ctx, work)
	g.hold()
	return err
}

// hold holds the first write after armed is set until release is closed.
func (g *gatedTodoStore) hold() {
	if g.armed.CompareAndSwap(true, false) {
		close(g.committed)
		<-g.release
	}
}

func raceTodoWrites(s *Service, g *gatedTodoStore, first, second func()) {
	g.armed.Store(true)
	raceHeld(s, g.committed, g.release, first, second)
}

// raceHeld runs first, held by its store once its write committed, against second, which starts only then. Without
// the ordering second lands in memory before first does; with it, second waits for first, on the to-do write lock
// first holds (todoBook.writing). first is let go (release) once second finished or waits on that lock, or had a
// second to (the wait only bounds how long the ordering is given to show; the result asserted does not depend on it).
func raceHeld(s *Service, committed <-chan struct{}, release chan struct{}, first, second func()) {
	firstDone, secondDone := make(chan struct{}), make(chan struct{}, 1) // secondDone holds one once second finished
	go func() { defer close(firstDone); first() }()
	<-committed
	go func() { defer func() { secondDone <- struct{}{} }(); second() }()
	lock := fmt.Sprintf("lockSlow(%p)", &s.todos.writing) // what second's goroutine, made here, waits on
	waits := func(g string) bool { return strings.Contains(g, lock) && strings.Contains(g, ".raceHeld in ") }
	for end := time.Now().Add(time.Second); len(secondDone) == 0 && time.Now().Before(end) && !slices.ContainsFunc(goroutineStacks(), waits); {
		time.Sleep(time.Millisecond) // sleep-ok: polls second's goroutine, for at most the second above
	}
	close(release)
	<-firstDone
	<-secondDone
}

// todoDoneBoth is whether todo id is done in memory (as the apps list it) and in the store.
func todoDoneBoth(t *testing.T, e *todoEnv, database *db.DB, id string) (mem, row bool) {
	t.Helper()
	got := e.get(id)
	if got == nil {
		t.Fatalf("todo %s not listed", id)
	}
	stored, err := database.GetTodo(t.Context(), id)
	mustDo(t, err)
	return got.DoneAt != nil, stored.DoneAt != nil
}

// Two devices: A's PATCH {done:true} commits, B's {done:false} commits after it. Memory ends as the store does
// (open), not with A's older row applied last.
func TestTodoPatchOrder(t *testing.T) {
	g := newGatedTodoStore(todoTestDB(t))
	e := newTodoEnv(t, overrideDB(g.DB, g))
	todo := e.create("two devices")
	var a, b int
	raceTodoWrites(e.s, g,
		func() { a = e.do("PATCH", "/api/v1/todos/"+todo.ID, `{"done":true}`).Code },
		func() { b = e.do("PATCH", "/api/v1/todos/"+todo.ID, `{"done":false}`).Code })
	if a != http.StatusOK || b != http.StatusOK {
		t.Fatalf("PATCH codes: %d %d", a, b)
	}
	if mem, row := todoDoneBoth(t, e, g.DB, todo.ID); mem || row {
		t.Fatalf("done in memory %v, in the store %v; want both open", mem, row)
	}
}

// reopenTodo (a rejected acceptance) against the user's PATCH {done:true} committed after it: memory ends done.
func TestTodoReopenOrder(t *testing.T) {
	g := newGatedTodoStore(todoTestDB(t))
	at := time.Now().UTC().Add(-8 * 24 * time.Hour)
	seedTodos(t, g.DB, db.TodoRow{ID: "history", Title: "reopened", Notes: "retain", CreatedAt: at, UpdatedAt: at, DoneAt: &at})
	e := newTodoEnv(t, overrideDB(g.DB, g))
	todo, ok, err := e.s.todo(t.Context(), "history")
	if err != nil || !ok || todo.Notes != "retain" || todoNow(e.s, "history").Notes != "" {
		t.Fatal("historical details", err)
	}
	var reopenErr error
	var b int
	raceTodoWrites(e.s, g,
		func() { reopenErr = e.s.reopenTodo(context.Background(), todo.ID) },
		func() { b = e.do("PATCH", "/api/v1/todos/"+todo.ID, `{"done":true}`).Code })
	if reopenErr != nil || b != http.StatusOK {
		t.Fatalf("reopen %v, PATCH %d", reopenErr, b)
	}
	if mem, row := todoDoneBoth(t, e, g.DB, todo.ID); !mem || !row || todoNow(e.s, todo.ID).Notes != "retain" {
		t.Fatalf("done in memory %v, in the store %v; want both done", mem, row)
	}
}

// A supervisor finishing acceptance after the user's direct completion must not replace
// the user marker with done_by=review, which would reopen the task on later agent activity.
func TestUserCompletionWinsLateSupervisorAcceptance(t *testing.T) {
	g := newGatedTodoStore(todoTestDB(t))
	e := newTodoEnv(t, overrideDB(g.DB, g))
	ctx := context.Background()
	todo, err := e.s.createTodo(ctx, "Review rollout", "Choose a rollout", "conv1", "")
	mustDo(t, err)
	e.f.setSessions("box", idleAgent(time.Now().Add(-time.Hour)))
	mustDo(t, e.s.linkTodoAgent(ctx, todo.ID, "box", "s1", "Rollout", "/code/app", "claude"))
	e.s.superviseTodo(ctx, todo.ID, "conv1", nil, 0)
	var status int
	var closed bool
	var reviewErr error
	raceTodoWrites(e.s, g,
		func() { status = e.do("PATCH", "/api/v1/todos/"+todo.ID, `{"done":true}`).Code },
		func() { closed, reviewErr = e.s.reviewDoneTodo(ctx, todo.ID, "Accepted later", true) })
	if status != http.StatusOK || closed || reviewErr != nil {
		t.Fatalf("PATCH %d, review closed %v: %v", status, closed, reviewErr)
	}
	reloadTodos(t, e.s)
	e.s.taskWorking(ctx, "box", "s1", startRow{})
	stored, err := g.DB.GetTodo(ctx, todo.ID)
	got := todoNow(e.s, todo.ID)
	if err != nil || stored.DoneAt == nil || stored.DoneBy != "" || got.DoneAt == nil || got.DoneBy != "" {
		t.Fatalf("the user's completion changed: memory %+v, store %+v, error %v", got, stored, err)
	}
}

// The todos not read yet (the store failing) are no empty list: the routes answer 503 and the report is left out
// (the hub keeps the last one); once the store answers they are read.
func TestTodosCacheReliability(t *testing.T) {
	database := todoTestDB(t)
	now := time.Now().UTC()
	if err := database.CreateTodo(context.Background(), db.TodoRow{ID: "t_exist", Title: "已存在的待办", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	fStore := &failingStore{DB: database}
	fStore.failLoad.Store(true)
	e := newTodoEnv(t, overrideDB(fStore.DB, fStore))
	if w := e.do("GET", "/api/v1/todos", ""); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET while failing: %d", w.Code)
	}
	if w := e.do("PATCH", "/api/v1/todos/t_exist", `{"title":"改"}`); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("PATCH while failing: %d", w.Code)
	}
	e.s.publish(context.Background())
	if snap := e.f.lastSnapshot(); !snap.Partial || snap.Todos != nil {
		t.Fatalf("snapshot while failing: partial %v todos %+v", snap.Partial, snap.Todos)
	}
	e.sessions("macbook", proto.Session{SessionID: "s1", SpawnFrom: "t_exist@box/p1", Status: proto.StatusWorking}) // not read on a list
	fStore.failLoad.Store(false)
	if got := e.list(); len(got) != 1 || got[0].ID != "t_exist" {
		t.Fatalf("after recovery: %+v", got)
	}
}

// Writes, reads and session lists at once (run with -race).
func TestTodosConcurrencyRace(t *testing.T) {
	e := newTodoEnv(t, todoTestDB(t))
	var list []proto.Session
	for i := range 5 {
		list = append(list, proto.Session{MachineID: "macbook", SessionID: fmt.Sprintf("s_%d", i), Title: fmt.Sprintf("Agent %d", i), SpaceName: "w"})
	}
	e.f.setSessions("macbook", list...)
	todo := e.create("并发测试待办")
	stop := make(chan struct{})
	var wg sync.WaitGroup
	loop := func(f func(i int)) {
		wg.Go(func() {
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
					f(i)
					time.Sleep(2 * time.Millisecond)
				}
			}
		})
	}
	loop(func(i int) { e.do("PATCH", "/api/v1/todos/"+todo.ID, fmt.Sprintf(`{"done":%v}`, i%2 == 0)) })
	loop(func(i int) {
		sid := fmt.Sprintf("s_%d", i%5)
		e.do("PUT", "/api/v1/todos/"+todo.ID+"/agents/macbook/"+sid, "")
		e.do("DELETE", "/api/v1/todos/"+todo.ID+"/agents/macbook/"+sid, "")
	})
	loop(func(int) {
		e.do("GET", "/api/v1/todos", "")
		_, _ = e.s.TodoHandoff(context.Background(), TodoHandoff{TodoID: todo.ID, Text: "x"})
	})
	loop(func(int) {
		e.s.SessionsChanged(context.Background(), DeviceSessions{MachineID: "macbook", Sessions: list})
		_ = e.s.todoReport(context.Background())
	})
	time.Sleep(500 * time.Millisecond)
	close(stop)
	wg.Wait()
}

// ---- decisions ----

func listDecisions(t *testing.T, e *todoEnv, todoID, query string) []db.TodoDecisionRow {
	t.Helper()
	var out struct{ Decisions []db.TodoDecisionRow }
	if err := json.Unmarshal(e.must("GET", "/api/v1/todos/"+todoID+"/decisions"+query, "").Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Decisions
}

func TestTodoDecisionsAddAndSupersede(t *testing.T) {
	e := newTodoEnv(t, todoTestDB(t))
	todoID := e.create("天气 App 发 1.3 版").ID
	if w := e.do("POST", "/api/v1/todos/"+todoID+"/decisions", `{"question":"  ","choice":"x"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("empty question: %d", w.Code)
	}
	if w := e.do("GET", "/api/v1/todos/todo_nope/decisions", ""); w.Code != http.StatusNotFound {
		t.Fatalf("unknown todo: %d", w.Code)
	}
	if got := listDecisions(t, e, todoID, ""); got == nil || len(got) != 0 {
		t.Fatalf("a todo without decisions lists [] (not null): %#v", got)
	}

	var first struct{ Decision db.TodoDecisionRow }
	_ = json.Unmarshal(e.must("POST", "/api/v1/todos/"+todoID+"/decisions", `{"question":"先发哪个平台？","choice":"iOS","reason":"测试员多"}`).Body.Bytes(), &first)
	// The todo moves with it, so apps that reload decisions on updated_at see it.
	if got := e.get(todoID); !got.UpdatedAt.Equal(first.Decision.CreatedAt) {
		t.Fatalf("todo updated_at = %v, want the decision's %v", got.UpdatedAt, first.Decision.CreatedAt)
	}
	if first.Decision.ID == "" || first.Decision.Source != db.DecisionManual || first.Decision.Reason != "测试员多" {
		t.Fatalf("added = %+v", first.Decision)
	}

	var second struct{ Decision db.TodoDecisionRow }
	_ = json.Unmarshal(e.must("POST", "/api/v1/todos/"+todoID+"/decisions",
		`{"question":"先发哪个平台？","choice":"安卓","reason":"iOS 审核卡住了","supersedes_id":"`+first.Decision.ID+`"}`).Body.Bytes(), &second)
	if live := listDecisions(t, e, todoID, ""); len(live) != 1 || live[0].ID != second.Decision.ID || live[0].SupersedesID != first.Decision.ID {
		t.Fatalf("in effect = %+v, want only the second", live)
	}
	if all := listDecisions(t, e, todoID, "?all=1"); len(all) != 2 || all[0].ID != first.Decision.ID || all[0].SupersededBy != second.Decision.ID {
		t.Fatalf("all = %+v", all)
	}
	if w := e.do("PATCH", "/api/v1/todos/"+todoID+"/decisions/"+first.Decision.ID, `{"supersedes_id":"`+second.Decision.ID+`"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("superseding a later one: %d", w.Code)
	}
	if w := e.do("PATCH", "/api/v1/todos/"+todoID+"/decisions/dec_nope", `{"supersedes_id":""}`); w.Code != http.StatusNotFound {
		t.Fatalf("unknown decision: %d", w.Code)
	}
	e.must("PATCH", "/api/v1/todos/"+todoID+"/decisions/"+second.Decision.ID, `{"supersedes_id":""}`)
	if live := listDecisions(t, e, todoID, ""); len(live) != 2 {
		t.Fatalf("after undo, in effect = %+v", live)
	}
}

// Without the database there is nowhere to keep decisions: 503, not an empty list.
func TestTodoDecisionsNeedTheStore(t *testing.T) {
	e := newTodoEnv(t, nil)
	todo := e.create("x")
	if w := e.do("GET", "/api/v1/todos/"+todo.ID+"/decisions", ""); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("decisions without a store: %d", w.Code)
	}
}

// The user answers a question card of an agent working on the todo (interaction.resolved): each answered question
// becomes a decision, once; cards of agents on no todo, permissions and dismissed cards write nothing.
func TestCardAnswerRecordsDecision(t *testing.T) {
	e := newTodoEnv(t, todoTestDB(t))
	e.f.setSessions("box", proto.Session{SessionID: "s1", Title: "Migration Agent"})
	todoID := e.create("天气 App 发 1.3 版").ID
	e.must("PUT", "/api/v1/todos/"+todoID+"/agents/box/s1", "")
	questions := []proto.Question{
		{Question: "用哪个迁移号？", Options: []proto.QuestionOption{{Label: "0311"}, {Label: "0271"}}},
		{Question: "要不要做安卓？", Options: []proto.QuestionOption{{Label: "另拆 issue"}, {Label: "一起做"}}},
	}
	resolved := func(ix proto.Interaction, r proto.Resolution) {
		e.s.InteractionResolved(context.Background(), InteractionResolved{Interaction: ix, Resolution: r, Status: map[bool]string{true: "dismissed", false: "resolved"}[r.Dismiss]})
	}
	answers := proto.Resolution{Answers: map[string]string{"用哪个迁移号？": "0311", "要不要做安卓？": "另拆 issue"}}
	// Each card made as the manager makes it when the agent asks: bound to the todo its agent works on then (#23886).
	q := createdCard(e.s, proto.Interaction{ID: "ix_q", MachineID: "box", SessionID: "s1", Kind: proto.IxQuestion, Questions: questions})
	resolved(q, answers)
	allow := true
	resolved(createdCard(e.s, proto.Interaction{ID: "ix_p", MachineID: "box", SessionID: "s1", Kind: proto.IxPermission, ToolName: "Bash"}),
		proto.Resolution{Allow: &allow})
	resolved(createdCard(e.s, proto.Interaction{ID: "ix_d", MachineID: "box", SessionID: "s1", Kind: proto.IxQuestion, Questions: questions[:1]}),
		proto.Resolution{Dismiss: true})
	resolved(createdCard(e.s, proto.Interaction{ID: "ix_o", MachineID: "box", SessionID: "other", Kind: proto.IxQuestion, Questions: questions[:1]}),
		proto.Resolution{Answers: map[string]string{"用哪个迁移号？": "0271"}})
	got := listDecisions(t, e, todoID, "?all=1")
	if len(got) != 2 {
		t.Fatalf("decisions = %+v, want the two answers of ix_q", got)
	}
	for i, want := range [][2]string{{"用哪个迁移号？", "0311"}, {"要不要做安卓？", "另拆 issue"}} {
		d := got[i]
		if d.Question != want[0] || d.Choice != want[1] || d.Source != db.DecisionCard || d.SourceMachine != "box" ||
			d.SourceSession != "s1" || d.SourceMessage != "ix_q" {
			t.Fatalf("decision %d = %+v", i, d)
		}
	}
	// The same answer reported again (a retried resolve) writes nothing new.
	resolved(q, answers)
	if again := listDecisions(t, e, todoID, "?all=1"); len(again) != 2 {
		t.Fatalf("after a second report: %+v", again)
	}
	// Handed to an agent: the decisions go first (the hub's TestHandoffCarriesDecisions has the whole text).
	if res, _ := e.s.TodoHandoff(context.Background(), TodoHandoff{TodoID: todoID, Text: "Ship"}); !strings.Contains(res.Text, "the user's answer to a question from “Migration Agent”") ||
		!strings.Contains(res.Text, questions[0].Question) || !strings.HasSuffix(res.Text, "\n\nShip") {
		t.Fatalf("handoff = %q", res.Text)
	}
}

// An agent on a todo reads its decisions and notes its own (todo_decisions / todo_decision_add, #5279): always on
// the todo it works on, marked as the agent's; an agent on no todo has none, and a bad supersedes_id is refused.
func TestAgentReadsAndNotesDecisions(t *testing.T) {
	e := newTodoEnv(t, todoTestDB(t))
	ctx := context.Background()
	e.f.setSessions("box", proto.Session{SessionID: "s1", Title: "迁移 Agent"}, proto.Session{SessionID: "s2", Title: "闲着的 Agent"})
	todoID := e.create("天气 App 发 1.3 版").ID
	other := e.create("别的事").ID
	e.must("PUT", "/api/v1/todos/"+todoID+"/agents/box/s1", "")
	e.must("POST", "/api/v1/todos/"+other+"/decisions", `{"question":"别的事的问题","choice":"别的事的答案"}`)
	e.must("POST", "/api/v1/todos/"+todoID+"/decisions", `{"question":"先发哪个平台？","choice":"iOS"}`)
	tool := func(session, name, args string) proto.ToolResult {
		return e.s.agentTool(ctx, "box", session, name, json.RawMessage(args))
	}

	// Its own todo's decisions only, the user's marked as theirs.
	res := tool("s1", "todo_decisions", `{}`)
	var read struct {
		Todo      struct{ ID string }
		Decisions []agentDecisionView
	}
	if res.IsError || json.Unmarshal([]byte(res.Content[0].Text), &read) != nil || read.Todo.ID != todoID || len(read.Decisions) != 1 ||
		read.Decisions[0].Choice != "iOS" || read.Decisions[0].By != "user" {
		t.Fatalf("read: %+v", res)
	}
	userDecision := read.Decisions[0].ID

	// The user's call is theirs to change: replacing it is refused, and it stays in effect.
	if res := tool("s1", "todo_decision_add", `{"question":"先发哪个平台？","choice":"安卓","supersedes_id":"`+string(userDecision)+`"}`); !res.IsError ||
		!strings.Contains(res.Content[0].Text, "the user's") {
		t.Fatalf("replace the user's: %+v", res)
	}
	// It notes its own: kept as the agent's, with where it came from; a later one of its own may replace it.
	res = tool("s1", "todo_decision_add", `{"question":"迁移号用哪个？","choice":"0311","reason":"0271 已占"}`)
	if res.IsError || !strings.Contains(res.Content[0].Text, todoID) {
		t.Fatalf("add: %+v", res)
	}
	own := listDecisions(t, e, todoID, "")[1]
	if own.Choice != "0311" || own.Source != db.DecisionAgent || own.SourceMachine != "box" || own.SourceSession != "s1" {
		t.Fatalf("after add: %+v", own)
	}
	if res := tool("s1", "todo_decision_add", `{"question":"迁移号用哪个？","choice":"0312","supersedes_id":"`+own.ID+`"}`); res.IsError {
		t.Fatalf("replace its own: %+v", res)
	}
	live := listDecisions(t, e, todoID, "")
	if len(live) != 2 || live[0].ID != string(userDecision) || live[1].Choice != "0312" || live[1].SupersedesID != own.ID {
		t.Fatalf("in effect: %+v", live)
	}
	if res := tool("s1", "todo_decisions", `{}`); !strings.Contains(res.Content[0].Text, `"by":"agent"`) ||
		!strings.Contains(res.Content[0].Text, `"by":"user"`) {
		t.Fatalf("read again: %+v", res)
	}
	if h, _ := e.s.TodoHandoff(ctx, TodoHandoff{TodoID: todoID, Text: "Ship"}); !strings.Contains(h.Text, "recorded by the Agent during the work, not decided by the user") {
		t.Fatalf("handoff = %q", h.Text)
	}

	// Refused: no question or choice, superseding another todo's decision; the other todo is untouched.
	otherDecision := listDecisions(t, e, other, "")[0].ID
	for _, bad := range []string{`{"question":"q"}`, `{"question":" ","choice":"c"}`,
		`{"question":"q","choice":"c","supersedes_id":"` + otherDecision + `"}`} {
		if res := tool("s1", "todo_decision_add", bad); !res.IsError {
			t.Fatalf("%s: %+v", bad, res)
		}
	}
	if got := listDecisions(t, e, other, "?all=1"); len(got) != 1 {
		t.Fatalf("other todo: %+v", got)
	}

	// An agent on no todo, or a call from no session: nothing to read or note, and nothing written.
	if res := tool("s2", "todo_decision_add", `{"question":"q","choice":"c"}`); res.IsError || !strings.Contains(res.Content[0].Text, "not working on an open todo") {
		t.Fatalf("no todo: %+v", res)
	}
	if res := tool("", "todo_decisions", `{}`); !res.IsError || !strings.Contains(res.Content[0].Text, "which agent session") {
		t.Fatalf("no session: %+v", res)
	}
	if got := listDecisions(t, e, todoID, "?all=1"); len(got) != 3 {
		t.Fatalf("decisions = %+v", got)
	}

	// At most reportLimit notes in reportWindow (two went in above).
	for i := 2; i < reportLimit; i++ {
		if res := tool("s1", "todo_decision_add", fmt.Sprintf(`{"question":"q%d","choice":"c"}`, i)); res.IsError {
			t.Fatalf("note %d: %+v", i, res)
		}
	}
	if res := tool("s1", "todo_decision_add", `{"question":"one more","choice":"c"}`); !res.IsError || !strings.Contains(res.Content[0].Text, "too many") {
		t.Fatalf("over the limit: %+v", res)
	}

	// Once the todo is done its agent is on no open todo.
	e.must("PATCH", "/api/v1/todos/"+todoID, `{"done":true}`)
	if res := tool("s1", "todo_decisions", `{}`); res.IsError || !strings.Contains(res.Content[0].Text, "not working on an open todo") {
		t.Fatalf("done todo: %+v", res)
	}
}

// Without the database an agent's decision tools say so instead of pretending.
func TestAgentDecisionToolsNeedTheStore(t *testing.T) {
	e := newTodoEnv(t, nil)
	if res := e.s.agentTool(context.Background(), "box", "s1", "todo_decisions", json.RawMessage(`{}`)); !res.IsError {
		t.Fatalf("without a store: %+v", res)
	}
}

// pausingAutoDoneStore closes the todo in the database, then tells the test and waits for it before answering, the
// way a slow round trip leaves room for other writers between the store's write and memory's.
type pausingAutoDoneStore struct {
	DB              *db.DB
	stored, release chan struct{}
}

func (p *pausingAutoDoneStore) AutoDoneTodo(ctx context.Context, id, reason string, at, workSince time.Time, guard func() error, runs ...*db.TodoRun) (*db.TodoRow, bool, error) {
	r, ok, err := p.DB.AutoDoneTodo(ctx, id, reason, at, workSince, guard)
	p.stored <- struct{}{}
	<-p.release
	return r, ok, err
}

// The database closed the todo: memory follows it even when something that does not touch done (an agent's title
// synced, a link) bumped the todo's updated time while the store was writing.
func TestAutoDoneFollowsTheStoreAfterAnUnrelatedBump(t *testing.T) {
	database := todoTestDB(t)
	st := &pausingAutoDoneStore{DB: database, stored: make(chan struct{}), release: make(chan struct{})}
	e := newTodoEnv(t, overrideDB(st.DB, st))
	todo := e.create("修")
	type result struct {
		ok  bool
		err error
	}
	done := make(chan result, 1)
	go func() {
		ok, err := e.s.autoDoneTodo(context.Background(), todo.ID, "做完了", time.Now().Add(-time.Minute))
		done <- result{ok, err}
	}()
	<-st.stored
	e.s.todos.mu.Lock() // as updateTodoAgentSnapshots does (todo_sessions.go)
	e.s.todos.todos[todo.ID].UpdatedAt = time.Now().Add(time.Second)
	e.s.todos.mu.Unlock()
	close(st.release)
	if r := <-done; !r.ok || r.err != nil {
		t.Fatalf("autoDoneTodo = %v %v, want closed", r.ok, r.err)
	}
	if got := e.get(todo.ID); got.DoneAt == nil || got.DoneBy != db.DoneByAuto || got.DoneReason != "做完了" {
		t.Fatalf("memory = %+v, want done by auto", got)
	}
	rows, err := database.ListTodos(context.Background())
	if err != nil || len(rows) != 1 || rows[0].DoneAt == nil || rows[0].DoneBy != db.DoneByAuto {
		t.Fatalf("store = %+v %v", rows, err)
	}
}

// The user's reopen that reached the database first stands: the store refuses the stale judgment and memory stays
// open, as the database has it.
func TestAutoDoneRefusedByTheStoreLeavesItOpen(t *testing.T) {
	database := todoTestDB(t)
	e := newTodoEnv(t, database)
	todo := e.create("修")
	before := time.Now().Add(-time.Minute)
	e.must("PATCH", "/api/v1/todos/"+todo.ID, `{"done":true}`)
	e.must("PATCH", "/api/v1/todos/"+todo.ID, `{"done":false}`)
	if ok, err := e.s.autoDoneTodo(context.Background(), todo.ID, "做完了", before); ok || err != nil {
		t.Fatalf("a stale judgment closed it: %v %v", ok, err)
	}
	if got := e.get(todo.ID); got.DoneAt != nil || got.ReopenedAt == nil {
		t.Fatalf("memory = %+v, want open", got)
	}
	rows, err := database.ListTodos(context.Background())
	if err != nil || len(rows) != 1 || rows[0].DoneAt != nil {
		t.Fatalf("store = %+v %v", rows, err)
	}
}

// raceAutoDone holds autoDoneTodo once its store write committed and runs other meanwhile (raceHeld), then lets the
// judgment reach memory: a writer that committed after it must not be undone by its older row.
func raceAutoDone(t *testing.T, e *todoEnv, st *pausingAutoDoneStore, id string, other func()) {
	t.Helper()
	var ok bool
	var err error
	raceHeld(e.s, st.stored, st.release, func() {
		ok, err = e.s.autoDoneTodo(context.Background(), id, "做完了", time.Now().Add(-time.Minute))
	}, other)
	if err != nil || !ok {
		t.Fatalf("autoDoneTodo = %v %v, want it closed", ok, err)
	}
}

// A retitle committed after the judgment's close: memory keeps the new title, as the store has it.
func TestAutoDoneThenRetitleKeepsTheNewTitle(t *testing.T) {
	database := todoTestDB(t)
	st := &pausingAutoDoneStore{DB: database, stored: make(chan struct{}), release: make(chan struct{})}
	e := newTodoEnv(t, overrideDB(st.DB, st))
	todo := e.create("old title")
	var retitled bool
	var retitleErr error
	raceAutoDone(t, e, st, todo.ID, func() {
		_, retitled, retitleErr = e.s.retitleTodo(context.Background(), todo.ID, "old title", "new title")
	})
	if !retitled || retitleErr != nil {
		t.Fatalf("retitleTodo = %v %v", retitled, retitleErr)
	}
	rows, err := database.ListTodos(context.Background())
	if err != nil || len(rows) != 1 || rows[0].Title != "new title" {
		t.Fatalf("store = %+v %v", rows, err)
	}
	if got := e.get(todo.ID); got.Title != "new title" || got.DoneAt == nil {
		t.Fatalf("memory title %q done %v; want the store's %q, done", got.Title, got.DoneAt != nil, rows[0].Title)
	}
}

// A failed start that arrives after the judgment's close is refused: a completed to-do does not fail (#18538). The
// store keeps the close without a start error, and memory agrees with it.
func TestAutoDoneThenFailKeepsTheClose(t *testing.T) {
	database := todoTestDB(t)
	st := &pausingAutoDoneStore{DB: database, stored: make(chan struct{}), release: make(chan struct{})}
	e := newTodoEnv(t, overrideDB(st.DB, st))
	todo := e.create("修")
	var failErr error
	raceAutoDone(t, e, st, todo.ID, func() { failErr = e.s.failTodo(context.Background(), todo.ID, "agent did not start") })
	if !errors.Is(failErr, db.ErrTodoCompleted) {
		t.Fatalf("failTodo after the close = %v, want %v", failErr, db.ErrTodoCompleted)
	}
	rows, err := database.ListTodos(context.Background())
	if err != nil || len(rows) != 1 || rows[0].DoneAt == nil || rows[0].StartError != "" {
		t.Fatalf("store = %+v %v", rows, err)
	}
	if got := e.get(todo.ID); got.DoneAt == nil || got.StartError != "" {
		t.Fatalf("memory done %v, start error %q; want the store's close and no start error", got.DoneAt != nil, got.StartError)
	}
}

// A delayed done creation-id uses the guarded automatic-link transaction and mirrors only its committed result. A
// manual link committed after the automatic decision wins in both Postgres and assistant memory (#5732).
func TestDelayedDoneCreationStoreKeepsManualChoice(t *testing.T) {
	database := todoTestDB(t)
	s, _ := newQuietServiceOn(t, database)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	for _, row := range []db.TodoRow{
		{ID: "t_done", Title: "done", CreatedAt: now, UpdatedAt: now, DoneAt: &now},
		{ID: "t_hand", Title: "hand", CreatedAt: now, UpdatedAt: now},
	} {
		if err := database.CreateTodo(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	reloadTodos(t, s)
	if _, err := database.LinkTodoAgentWithSource(ctx, "t_hand", "box", "s_choice", "", "", "", "", "manual", "", now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	linked := s.autoLinkTodos("box", []proto.Session{{SessionID: "s_choice", MachineID: "box", Status: proto.StatusWorking,
		Hierarchy: &proto.SessionHierarchy{CreationID: "t_done"}, UpdatedAt: now.Add(2 * time.Second)}})
	if linked {
		t.Fatal("a late manual membership was reported as a new delayed auto-link")
	}
	if got := todoNow(s, "t_done"); len(got.Agents) != 0 {
		t.Fatalf("memory overrode the later manual choice: %+v", got.Agents)
	}
	rows, err := database.ListAllTodoAgents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.MachineID == "box" && row.SessionID == "s_choice" && (row.TodoID != "t_hand" || row.ReleasedAt != nil) {
			t.Fatalf("database membership = %+v", row)
		}
	}

	linked = s.autoLinkTodos("box", []proto.Session{{SessionID: "s_exact", MachineID: "box", Status: proto.StatusWorking,
		Hierarchy: &proto.SessionHierarchy{CreationID: "t_done"}, UpdatedAt: now.Add(3 * time.Second)}})
	if !linked {
		t.Fatal("the exact unlinked done creation was not retained")
	}
	got := todoNow(s, "t_done")
	if got.DoneAt == nil || len(got.Agents) != 1 || got.Agents[0].SessionID != "s_exact" {
		t.Fatalf("done creation after the guarded store write = %+v", got)
	}
}

func TestColdTodoProgressView(t *testing.T) {
	st := todoTestDB(t)
	ctx := t.Context()
	old := time.Now().UTC().Add(-8 * 24 * time.Hour)
	seedTodos(t, st, db.TodoRow{ID: "history", Title: "Finished", CreatedAt: old, UpdatedAt: old, DoneAt: &old})
	mustDo(t, st.PutTodoSupervision(ctx, db.TodoSupervisionRow{TodoID: "history", Supervisor: "owner", UpdatedAt: old}))
	s := newTodoEnv(t, st).s
	mustDo(t, s.ensureTodosLoaded(ctx))
	read := func(text string) *TaskProgress {
		p := &TaskProgress{Kind: upReportProgress, Text: text, Evidence: []string{"reference"}}
		s.todos.mu.Lock()
		s.todos.todos["history"].Supervision.Progress = p
		s.todos.mu.Unlock()
		row, ok, err := (taskWorkspaceHost{s: s}).TaskNow(ctx, "history", true)
		if err != nil || !ok {
			t.Fatalf("read history: %v", err)
		}
		return row.(journeyTodo).t.Supervision.Progress
	}
	read("working").Evidence[0] = "changed"
	if todoNow(s, "history").Supervision.Progress.Evidence[0] != "reference" || read(i18n.T(i18n.Langs[0], codexRouteNoticeKey)) != nil {
		t.Fatal("progress evidence aliased or route notice exposed")
	}
}

// After a normal restart a project to-do done more than 7 days ago keeps its notes out of memory
// (cold history). Get, list and both handover exports must still read it, with the notes from the database. Synthetic data only.
func TestProjectTodoColdHistoryAfterRestart(t *testing.T) {
	ctx := context.Background()
	base := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if base == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	own, drop, err := dbtest.Own(ctx, base)
	if err != nil || own == base {
		t.Skipf("needs a role that can create databases: %v", err)
	}
	t.Cleanup(drop)
	d, err := db.Open(ctx, own, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	d.UseTodoState(statestore.Machine{})
	d.SetProjectTodoNotesKey([]byte("fictitious-isolated-test-key-not-a-secret"))
	const mgr = "mgr-synth"
	f := newFakeHub()
	start := func() *Service {
		s := newServiceOn(t, f, d)
		s.id = mgr
		if _, err := s.loadTodoInventory(ctx); err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := start()
	sc, _ := d.CreateProjectTodoScope(ctx, "proj-synth", "ns-synth", mgr, "owner-synth")
	_, wtok, _ := d.IssueProjectTodoCredential(ctx, sc.ID, db.ProjectTodoWriter, "o")
	_, rtok, _ := d.IssueProjectTodoCredential(ctx, sc.ID, db.ProjectTodoReader, "o")
	fr := db.FreezeRecord{FSha: db.Sha256Hex([]byte("l")), Entries: map[string]db.FreezeEntry{"1": {Sha: db.Sha256Hex([]byte("e")), State: "resolved"}}, A: []int{}, X: []int{}, O: []int{1}}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err = d.FreezeProjectTodoScope(ctx, sc.ID, fr, db.ScopeSplitDigest(fr.A, fr.X, fr.O), "o")
	must(err)
	seal := db.SealRecord{IdentityTail: db.Sha256Hex([]byte("i")), LocatorTail: db.Sha256Hex([]byte("l")), EvidenceListSha: db.EvidenceListDigest(nil), Floor: 1}
	v, err := d.VerifyProjectTodoScope(ctx, sc.ID, nil, seal, nil, "o")
	must(err)
	must(d.ApproveProjectTodoVerification(ctx, sc.ID, v.Seq, db.Sha256Hex([]byte("r")), "o"))
	must(d.EnableProjectTodoScope(ctx, sc.ID, nil, fr.FSha, seal, nil, "o"))
	must(d.OpenProjectTodoDelivery(ctx, sc.ID, db.Sha256Hex([]byte("e")), "o"))
	sc, _ = d.ProjectTodoScopeByID(ctx, sc.ID)
	look := func(tok string) db.ProjectTodoPrincipal {
		p, _, _ := d.LookupProjectTodoCredential(ctx, db.Sha256Hex([]byte(tok)), mgr)
		return p
	}
	w, r := look(wtok), look(rtok)
	do := func(s *Service, p *db.ProjectTodoPrincipal, method, path, body string) (int, map[string]any) {
		t.Helper()
		var req *http.Request
		if p != nil {
			req = httptest.NewRequest(method, "/api/v1/project-todos/"+sc.ActiveBinding+path, strings.NewReader(body))
			req.Header.Set(assistantwire.RoleHeader, assistantwire.ProjectTodoRole)
			req.Header.Set(assistantwire.ProjectTodoCredentialHeader, p.CredentialID)
			req.Header.Set(assistantwire.ProjectTodoGenerationHeader, fmt.Sprint(p.Generation))
			req.Header.Set(assistantwire.ProjectTodoRoleHeader, p.Role)
			req.Header.Set(assistantwire.ProjectTodoBindingHeader, p.BindingID)
			req.Header.Set(assistantwire.ProjectTodoManagerHeader, p.ManagerID)
		} else {
			req = httptest.NewRequest(method, "/api/v1/project-todos-admin/scopes/"+sc.ID+path, strings.NewReader(body))
			req.Header.Set(assistantwire.RoleHeader, "full")
		}
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	const notes = "cold history synthetic notes"
	code, out := do(s, &w, "POST", "/todos", fmt.Sprintf(`{"op_id":"00000000-0000-4000-8000-000000000001","generation":%d,"source_type":"ledger-issue","source_id":"11","origin_ref":"%s","title":"eleven","notes":%q}`, sc.Generation, db.Sha256Hex([]byte("b")), notes))
	if code != 200 {
		t.Fatalf("create: %d %v", code, out)
	}
	res := out["op"].(map[string]any)["result"].(map[string]any)
	id, inst := res["todo_id"].(string), res["instance_ref"].(string)
	if code, out = do(s, &w, "PATCH", "/todos/"+id, fmt.Sprintf(`{"op_id":"00000000-0000-4000-8000-000000000002","generation":%d,"source_key":"ledger-issue:11","instance_id":"%s","base_version":1,"set":{"status":"done","title":"eleven done"}}`, sc.Generation, inst)); code != 200 {
		t.Fatalf("done: %d %v", code, out)
	}
	// The category refresh only logs its failures, so a run of it is never taken as fulfilled.
	pre, _ := d.ProjectTodoIntegrity(ctx, sc.ID)
	refresh := ""
	for _, it := range pre {
		if it.Kind == "category_refresh" {
			refresh = it.State
		}
	}
	if refresh != "manual" {
		t.Fatalf("category refresh after a retitling completion: %q, want manual", refresh)
	}
	must(d.Transaction(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE todos SET done_at = now() - interval '8 days', updated_at = now() - interval '8 days' WHERE id = $1`, id)
		return err
	}))
	s2 := start() // the restart
	if mem, ok := s2.todoNow(id); !ok || mem.Notes != "" || !s2.todos.history.Cold(id) {
		t.Fatalf("precondition: the restarted book keeps it as cold history (notes %q, cold %v)", mem.Notes, s2.todos.history.Cold(id))
	}
	if code, out = do(s2, &w, "GET", "/todos/"+id, ""); code != 200 || out["notes"] != notes || out["status"] != "done" {
		t.Fatalf("get after restart: %d %v", code, out)
	}
	if code, out = do(s2, &r, "GET", "/todos", ""); code != 200 || out["count"].(float64) != 1 || out["members"].([]any)[0].(map[string]any)["notes"] != notes {
		t.Fatalf("list after restart: %d %v", code, out)
	}
	_, err = d.StopProjectTodoScope(ctx, sc.ID, "o", "")
	must(err)
	sc, _ = d.ProjectTodoScopeByID(ctx, sc.ID)
	fd := db.Sha256Hex([]byte("fd-1-1"))
	_, err = d.RegisterFinalization(ctx, sc.ID, db.Finalization{Round: 1, Attempt: 1, Digest: fd, PrevSha: db.FinalizeGenesis(sc.Digest), AttemptID: db.AttemptID(sc.Digest, 1, 1, fd)}, "p")
	must(err)
	items, _ := d.ProjectTodoIntegrity(ctx, sc.ID)
	for _, it := range items {
		must(d.DecideProjectTodoIntegrity(ctx, sc.ID, it.Item, "no_action", "", "o"))
	}
	entryNotes := func(out map[string]any) any {
		for _, e := range out["entries"].([]any) {
			if e.(map[string]any)["key"] == "ledger-issue:11" {
				return e.(map[string]any)["notes_full"]
			}
		}
		return nil
	}
	code, out = do(s2, nil, "POST", "/handover-export", `{"kind":"E1"}`)
	if code != 200 || entryNotes(out) != notes {
		t.Fatalf("first export after restart: %d %v", code, out)
	}
	must(d.MarkProjectTodoStopped(ctx, sc.ID, out["export_digest"].(string), "o"))
	if code, out = do(s2, nil, "POST", "/handover-export", `{"kind":"E2"}`); code != 200 || entryNotes(out) != notes {
		t.Fatalf("final export after restart: %d %v", code, out)
	}
	if row, _ := d.GetTodo(ctx, id); row.Notes != notes {
		t.Fatalf("stored notes changed: %q", row.Notes)
	}
	// While a catch-up claim is held, the owner's ordinary edit and delete get 409 catchup_in_progress.
	e2 := out
	ap, err := d.RegisterApproval(ctx, sc.ID, db.Approval{K: 1, R: 1, FinalizeDigest: fd, E2Digest: e2["export_digest"].(string),
		FactsDigest: e2["facts_digest"].(string), PrevApproval: db.ApprovalGenesis(sc.Digest), PlanDigest: db.Sha256Hex([]byte("plan"))}, "o")
	must(err)
	epoch, err := d.AcquireReleaseOwnership(ctx, sc.ID, "catchup-synth")
	must(err)
	_, err = d.OpenCatchupClaim(ctx, sc.ID, db.ClaimOpen{OwnerID: "catchup-synth", Epoch: epoch, Mode: db.CatchupWrite, ApprovalDigest: ap.Digest,
		PlanDigest: ap.PlanDigest, Item: 1})
	must(err)
	for _, req := range []*http.Request{httptest.NewRequest("PATCH", "/api/v1/todos/"+id, strings.NewReader(`{"title":"owner edit"}`)),
		httptest.NewRequest("DELETE", "/api/v1/todos/"+id, nil)} {
		rec := httptest.NewRecorder()
		s2.ServeHTTP(rec, req)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"catchup_in_progress"`) {
			t.Fatalf("%s under a claim: %d %s", req.Method, rec.Code, rec.Body)
		}
	}
}
