//go:build !assistant_shard || assistant_todo

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs/briefstest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"net/http"
	"net/http/httptest"
	"pgregory.net/rapid"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestTodosListKeepsItsSettingsSnapshotDuringSLAChange(t *testing.T) {
	for _, hours := range []int{12, 24} {
		name := fmt.Sprintf("from %dh", hours)
		t.Run(name, func(t *testing.T) {
			s := manyTodos(0)
			now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
			clock := &fakeClock{now: now}
			s.tpush.SetAfter(clock.After)
			s.viewBook.SetClockForTest(nil, clock.After)
			pendingAt := now.Add(-15 * time.Hour)
			s.todos.mu.Lock()
			s.todos.todos["todo_pending"] = &Todo{ID: "todo_pending", Title: "Ready for review",
				CreatedAt: pendingAt.Add(-time.Hour), UpdatedAt: pendingAt, Origin: "conv_main",
				Supervision: &Supervision{State: todobook.ReviewPending, PendingSince: &pendingAt, UpdatedAt: pendingAt}}
			s.todos.mu.Unlock()
			setSettings(t, s, func(v *Settings) { v.TodosV2PendingReviewSLAHours = new(hours) })
			s.viewBook.SetClockForTest(func() time.Time { return now }, clock.After)
			before := serve(s, "GET", "/api/v1/todos", "")
			tag := before.Header().Get(assistantwire.TodoRevisionHeader)
			if before.Code != http.StatusOK || tag == "" {
				t.Fatalf("initial list: %d %s, revision %q", before.Code, before.Body, tag)
			}
			var changed bool
			s.viewBook.SetClockForTest(func() time.Time {
				if !changed {
					changed = true
					// The PUT has committed while the list has collected its rows, before it projects
					// them and before the PUT publishes the revision invalidation.
					_, err := s.updateSettings(context.Background(), func(v *Settings) error {
						v.TodosV2PendingReviewSLAHours = new(36 - hours)
						return nil
					})
					if err != nil {
						t.Fatal(err)
					}
				}
				return now
			}, clock.After)
			during := serve(s, "GET", "/api/v1/todos", "")
			if during.Code != http.StatusOK || !bytes.Equal(during.Body.Bytes(), before.Body.Bytes()) ||
				during.Header().Get(assistantwire.TodoRevisionHeader) != tag {
				t.Errorf("list across SLA change (started with %dh): %d %s with revision %q, want original %s with revision %q",
					hours, during.Code, during.Body, during.Header().Get(assistantwire.TodoRevisionHeader), before.Body, tag)
			}
			after := serve(s, "GET", "/api/v1/todos", "")
			next := after.Header().Get(assistantwire.TodoRevisionHeader)
			var list todosList
			if err := json.Unmarshal(after.Body.Bytes(), &list); after.Code != http.StatusOK || err != nil ||
				list.Board == nil || next == "" || next == tag {
				t.Fatalf("next list did not reflect the new SLA %dh: %d %s with revision %q", 36-hours, after.Code, after.Body, next)
			}
			if w := readTodosRevision(s, next); w.Code != http.StatusNotModified {
				t.Errorf("the next list revision differs from the revision endpoint: %d %s", w.Code, w.Body)
			}
		})
	}
}

func readTodosRevision(s *Service, tag string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, "/api/v1/todos/revision", nil)
	if tag != "" {
		r.Header.Set("If-None-Match", tag)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

// The pushed read's cheap validator (#13804): a full read leaves a token for exactly the rows and stable views it sent.
// Repeating the same conditional read neither rebuilds the list nor changes the token; every write that can change the
// list does, including marks that deliberately leave updated_at alone.
func TestTodosRevisionCoversFullRowsAndStableViews(t *testing.T) {
	s := manyTodos(40)
	s.todos.mu.Lock()
	s.todos.todos["todo_bench000003"].DoneAt = nil // Someday accepts only an open to-do.
	s.todos.mu.Unlock()
	full := httptest.NewRecorder()
	s.ServeHTTP(full, httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil))
	tag := full.Header().Get("X-Persona-Todos-Revision")
	if full.Code != http.StatusOK || tag == "" {
		t.Fatalf("full list: %d, revision %q", full.Code, tag)
	}
	if got := readTodosRevision(s, tag); got.Code != http.StatusNotModified || got.Body.Len() != 0 || got.Header().Get("ETag") != tag {
		t.Fatalf("unchanged revision: %d %q %q, want 304 with no body", got.Code, got.Header().Get("ETag"), got.Body.String())
	}
	// A push clears the per-push told book, not the stable classes the revision uses. Repeating that notification alone
	// must not manufacture a full-list change.
	s.viewBook.Pushed(s)
	if got := readTodosRevision(s, tag); got.Code != http.StatusNotModified {
		t.Fatalf("the push alone changed the revision: %d %s", got.Code, got.Body.String())
	}
	// Exercise the public mark routes rather than updated_at: seen, restored and Someday all notify without an edit.
	for _, tc := range []struct {
		name, method, path, body string
	}{
		{"seen", http.MethodPut, "/api/v1/todos/todo_bench000001/seen", ""},
		{"restored", http.MethodPut, "/api/v1/todos/todo_bench000002/restored", ""},
		{"someday", http.MethodPut, "/api/v1/todos/todo_bench000003/someday", `{"until":"2027-01-01T00:00:00Z"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := readTodosRevision(s, "").Header().Get("ETag")
			r := httptest.NewRequest(tc.method, tc.path, nil)
			if tc.body != "" {
				r = httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			}
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			if w.Code != http.StatusOK {
				t.Fatalf("mark: %d %s", w.Code, w.Body.String())
			}
			after := readTodosRevision(s, "").Header().Get("ETag")
			if after == "" || after == before {
				t.Fatalf("revision stayed %q after %s", before, tc.name)
			}
		})
	}
}

func TestTodosRevisionChangesWithV2SettingsWithoutRows(t *testing.T) {
	e := directionEnv(t, &memStore{})
	s := e.s
	s.tpush.SetAfter(e.clock.After)
	full := func(t *testing.T) string {
		t.Helper()
		w := e.must(http.MethodGet, "/api/v1/todos", "")
		var body todosList
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || len(body.Todos) != 0 || body.Board == nil {
			t.Fatalf("full list: %s, %v", w.Body.String(), err)
		}
		tag := w.Header().Get(assistantwire.TodoRevisionHeader)
		if tag == "" {
			t.Fatal("full list has no revision")
		}
		return tag
	}
	tag := full(t)
	for _, tc := range []struct {
		name, body string
	}{
		{"unfold children", `{"todos_v2_fold_children":false}`},
		{"pending review SLA", `{"todos_v2_pending_review_sla_hours":12}`},
		{"can wait SLA", `{"todos_v2_can_wait_sla_hours":72}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writes := s.revision.Writes()
			pushes := todosSent(e.todoEnv)
			w, _ := permissionSettingsRequest(t, s, http.MethodPut, "/api/v1/assistant", s.managerIdentity(), "full", tc.body)
			if w.Code != http.StatusOK {
				t.Fatalf("save settings: %d %s", w.Code, w.Body.String())
			}
			got := readTodosRevision(s, tag)
			next := got.Header().Get("ETag")
			if got.Code != http.StatusOK || next == "" || next == tag {
				t.Fatalf("saved setting left revision %q: %d %s", tag, got.Code, got.Body.String())
			}
			if s.revision.Writes() <= writes {
				t.Fatal("saved setting did not bump the write revision")
			}
			if fullTag := full(t); fullTag != next {
				t.Fatalf("full list revision = %q, want %q", fullTag, next)
			}
			e.clock.advance(todosSettle)
			if todosSent(e.todoEnv) != pushes+1 {
				t.Fatal("saved setting did not push a list refresh")
			}
			if same := readTodosRevision(s, next); same.Code != http.StatusNotModified {
				t.Fatalf("unchanged settings: %d %s", same.Code, same.Body.String())
			}
			tag = next
		})
	}
}

func TestTodosRevisionChangesWithDirectionNamesWithoutRows(t *testing.T) {
	st := &memStore{}
	e := directionEnv(t, st)
	s := e.s
	s.tpush.SetAfter(e.clock.After)
	const lead = "conv_lead_a"
	e.title(lead, "Direction title")
	e.leaders(lead)
	setSettings(t, s, func(v *Settings) { v.Main = "conv_main" })
	e.syncLeaders()
	e.clock.advance(todosSettle)
	for _, v2 := range []bool{false, true} {
		setSettings(t, s, func(v *Settings) { v.TodosV2 = &v2 })
		tag := e.must(http.MethodGet, "/api/v1/todos", "").Header().Get(assistantwire.TodoRevisionHeader)
		writes := s.revision.Writes()
		pushes := todosSent(e.todoEnv)
		if v2 {
			if _, err := runJSON(t, s, "conv_main", "direction_name", map[string]any{"id": lead, "name": "Named by the secretary"}); err != nil {
				t.Fatal(err)
			}
		} else {
			e.must(http.MethodPut, "/api/v1/assistant/directions/"+lead+"/name", `{"name":"Named by the owner"}`)
		}
		got := readTodosRevision(s, tag)
		next := got.Header().Get("ETag")
		if tag == "" || got.Code != http.StatusOK || next == "" || tag == next {
			t.Fatalf("rename (v2 = %v) left revision %q: %d %s", v2, tag, got.Code, got.Body.String())
		}
		if s.revision.Writes() <= writes {
			t.Fatal("direction rename did not bump the write revision")
		}
		e.clock.advance(todosSettle)
		if todosSent(e.todoEnv) != pushes+1 {
			t.Fatal("direction rename did not push a list refresh")
		}
	}
	tag := readTodosRevision(s, "").Header().Get("ETag")
	writes := s.revision.Writes()
	st.FailPuts(errors.New("test write failure"))
	put := doTodoHTTP(s, http.MethodPut, "/api/v1/assistant/directions/"+lead+"/name", `{"name":"Unsaved name"}`)
	if put.Code != http.StatusServiceUnavailable {
		t.Fatalf("failed rename: %d %s", put.Code, put.Body.String())
	}
	if got := readTodosRevision(s, tag); got.Code != http.StatusNotModified || s.revision.Writes() != writes {
		t.Fatalf("failed rename invalidated the list: %d %s", got.Code, got.Body.String())
	}
}

func TestTodosRevisionFingerprintsProjectionInputs(t *testing.T) {
	e := directionEnv(t, &memStore{})
	s := e.s
	setTodosV2Enabled(t, s, false)
	s.tpush.SetAfter(e.clock.After)
	const lead = "conv_lead_a"
	e.title(lead, "Direction title")
	e.leaders(lead)
	e.syncLeaders()
	e.clock.advance(todosSettle)
	tag := e.must(http.MethodGet, "/api/v1/todos", "").Header().Get(assistantwire.TodoRevisionHeader)
	if tag == "" {
		t.Fatal("full list has no revision")
	}
	writes := s.revision.Writes()
	changed := func(input string) {
		t.Helper()
		got := readTodosRevision(s, tag)
		next := got.Header().Get("ETag")
		if got.Code != http.StatusOK || next == "" || next == tag {
			t.Fatalf("%s was missing from the fingerprint: %d %s", input, got.Code, got.Body.String())
		}
		tag = next
	}

	// Simulate fresh inputs without the profile and direction writers' notifications.
	for _, setting := range []struct {
		name string
		edit func(*Settings)
	}{
		{"fold children", func(v *Settings) { v.TodosV2FoldChildren = new(false) }},
		{"pending review SLA", func(v *Settings) { v.TodosV2PendingReviewSLAHours = new(12) }},
		{"can wait SLA", func(v *Settings) { v.TodosV2CanWaitSLAHours = new(72) }},
	} {
		if _, err := s.updateSettings(t.Context(), func(v *Settings) error {
			setting.edit(v)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		changed(setting.name)
	}
	coreBefore := e.must(http.MethodGet, "/api/v1/tasks/revision", "").Header().Get("ETag")
	e.title(lead, "Renamed fallback title")
	changed("direction fallback label")
	if s.revision.Writes() != writes {
		t.Fatal("a write notification masked the fingerprint check")
	}
	if got := e.must(http.MethodGet, "/api/v1/tasks/revision", "").Header().Get("ETag"); got == "" || got == coreBefore {
		t.Fatalf("core task revision missed the direction label: %q", coreBefore)
	}
	pushes := todosSent(e.todoEnv)
	e.syncLeaders()
	e.clock.advance(todosSettle)
	if s.revision.Writes() <= writes || todosSent(e.todoEnv) != pushes+1 {
		t.Fatal("direction sync did not invalidate and push the changed fallback label")
	}
}

// A revision read is a lock-and-hash operation, not another projection. Once a full read has produced its token, even a
// forced reload boundary does not make the conditional read rebuild or reload the list just to answer 304.
func TestTodosRevisionUnchangedDoesNotReadTheStore(t *testing.T) {
	s := manyTodos(40)
	full := httptest.NewRecorder()
	s.ServeHTTP(full, httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil))
	tag := full.Header().Get("X-Persona-Todos-Revision")
	if tag == "" {
		t.Fatal("full list has no revision")
	}
	s.todos.mu.Lock()
	s.todos.loaded = false
	s.todos.mu.Unlock()

	w := readTodosRevision(s, tag)
	if w.Code != http.StatusNotModified {
		t.Fatalf("revision rebuilt or reloaded the list: %d %s", w.Code, w.Body.String())
	}
}

func TestTodosRevisionFullListBodyStaysComplete(t *testing.T) {
	s := manyTodos(4)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil))
	if w.Code != http.StatusOK || len(w.Body.Bytes()) < 1000 {
		t.Fatalf("legacy full list: %d, %d bytes", w.Code, w.Body.Len())
	}
	for _, field := range []string{`"brief"`, `"lineage"`, `"view"`, `"notes"`} {
		if !strings.Contains(w.Body.String(), field) {
			t.Errorf("legacy full list lost %s", field)
		}
	}
}

func TestTodosRevisionChangesWithBrief(t *testing.T) {
	s := manyTodos(1)
	full := httptest.NewRecorder()
	s.ServeHTTP(full, httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil))
	tag := full.Header().Get("X-Persona-Todos-Revision")
	if tag == "" {
		t.Fatal("full list has no revision")
	}
	briefstest.AppendEvent(t, &s.tbriefs, s, "brief_bench000000", briefs.BriefEvent{Kind: "scope", Change: "cover the narrow case too"})
	w := readTodosRevision(s, tag)
	if w.Code != http.StatusOK || w.Header().Get("ETag") == tag {
		t.Fatalf("brief change left revision %q: %d", tag, w.Code)
	}
}

func TestTodoCreatePushPrecedesFeedAndExposesWriteSeq(t *testing.T) {
	f := newFakeHub()
	s := newTestService(t, f)
	s.tpush.SetAfter(func(d time.Duration, send func()) {
		if d <= 0 {
			send()
		}
	})
	ctx := t.Context()
	todo, err := s.createTaskTodo(ctx, "First task", "", "conv_main", "plan_first", "")
	if err != nil {
		t.Fatal(err)
	}
	seq := s.revision.Writes()
	if seq == 0 {
		t.Fatal("creation did not advance the write sequence")
	}
	s.broadcastEvent(ctx, assistantwire.FeedEvent{Type: assistantwire.FeedItemChanged, Item: assistantwire.FeedItem{
		ID: "feed_test", Conversation: "conv_main", Kind: feedTask, Ref: todo.ID, TodoWriteSeq: seq,
	}})
	f.mu.Lock()
	events := strings.Join(f.events, ",")
	f.mu.Unlock()
	if strings.Index(events, "todos") < 0 || strings.Index(events, "todos") > strings.Index(events, "assistant_feed") {
		t.Fatalf("todos did not precede assistant_feed: %s", events)
	}
	s.revision.Changed()
	if s.revision.Writes() <= seq {
		t.Fatal("write sequence is not monotonic")
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil))
	if got, err := strconv.ParseUint(w.Header().Get(assistantwire.TodoWriteSeqHeader), 10, 64); err != nil || got == 0 {
		t.Fatalf("write-seq header %q: %v", w.Header().Get(assistantwire.TodoWriteSeqHeader), err)
	}
}

// The service must publish both sides of a committed move before accepting
// another edit, even when a plan writer offers only individual row reads.
func TestLinkTodoAgentSyncsStateRevision(t *testing.T) {
	t.Run("full todoStore", func(t *testing.T) {
		s, rows := linkFixture(t, false)
		if err := s.linkTodoAgent(t.Context(), "todoB", "box", "s1", "Worker", "/code", "claude"); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"todoA", "todoB"} {
			checkLinkRevision(t, s, rows, id, 2)
			checkLinkEdit(t, t.Context(), s, id, 2)
		}
		if err := s.linkTodoAgent(t.Context(), "todoB", "box", "s2", "Worker 2", "/code", "claude"); err != nil {
			t.Fatal(err)
		}
		checkLinkRevision(t, s, rows, "todoC", 4) // s3 is still running.
	})
	t.Run("partial planTaskSettlementStore with GetTodo", func(t *testing.T) {
		st := &struct {
			Store
			platformtest.PlanLinkRows
		}{Store: &memStore{}}
		e := newTodoEnv(t, st)
		s, ctx := e.s, t.Context()
		if s.todoDB() != nil {
			t.Fatal("plan store must not implement todoStore")
		}
		e.f.setSessions("box", proto.Session{SessionID: "s1", MachineID: "box", Status: proto.StatusIdle})
		a := mustCreateTodo(t, ctx, s, "Todo A", "").ID
		b := mustCreateTodo(t, ctx, s, "Todo B", "").ID
		if err := s.linkTodoAgent(ctx, a, "box", "s1", "Worker", "/code", "claude"); err != nil {
			t.Fatal(err)
		}
		revA, revB := todoNow(s, a).StateRevision, todoNow(s, b).StateRevision
		st.Seed(db.TodoRow{ID: a, StateRevision: revA}, db.TodoRow{ID: b, StateRevision: revB})
		pt := PlanTask{TodoID: b, Title: "Todo B", Cwd: "/code", startedAgent: "claude", planID: "plan-1"}
		if err := s.linkPlanAgent(ctx, pt, "box", "s1", false); err != nil {
			t.Fatal(err)
		}
		checkLinkRevision(t, s, st, a, revA+1)
		checkLinkRevision(t, s, st, b, revB+1)
		checkLinkEdit(t, t.Context(), s, a, revA+1)
	})
}

type linkRows struct {
	Store
	unusedTodoMethods
	*platformtest.LinkRows
}

func linkFixture(t *testing.T, done bool) (*Service, *linkRows) {
	t.Helper()
	now := time.Now().UTC()
	b := db.TodoRow{ID: "todoB", Title: "Todo B", CreatedAt: now, UpdatedAt: now, StateRevision: 1}
	if done {
		b.DoneAt, b.StateRevision = &now, 4
	}
	st := &linkRows{Store: &memStore{}, LinkRows: platformtest.NewLinkRows([]db.TodoAgentRow{
		{TodoID: "todoA", MachineID: "box", SessionID: "s1", LinkedAt: now, Source: "manual"},
		{TodoID: "todoC", MachineID: "box", SessionID: "s2", LinkedAt: now, Source: "manual"},
		{TodoID: "todoC", MachineID: "box", SessionID: "s3", LinkedAt: now, Source: "manual"},
	}, db.TodoRow{ID: "todoA", Title: "Todo A", CreatedAt: now, UpdatedAt: now, StateRevision: 1}, b,
		db.TodoRow{ID: "todoC", Title: "Todo C", CreatedAt: now, UpdatedAt: now, StateRevision: 4})}
	e := newTodoEnv(t, st)
	e.f.setSessions("box", proto.Session{SessionID: "s1", MachineID: "box", Status: proto.StatusIdle},
		proto.Session{SessionID: "s2", MachineID: "box", Status: proto.StatusIdle},
		proto.Session{SessionID: "s3", MachineID: "box", Status: proto.StatusIdle})
	if err := e.s.ensureTodosLoaded(t.Context()); err != nil {
		t.Fatal(err)
	}
	return e.s, st
}

func checkLinkRevision(t *testing.T, s *Service, rows interface {
	GetTodo(context.Context, string) (*db.TodoRow, error)
}, id string, want int64) {
	t.Helper()
	row, err := rows.GetTodo(t.Context(), id)
	current, ok := s.todoNow(id)
	if err != nil || row == nil || !ok || row.StateRevision != want || current.StateRevision != want {
		t.Fatalf("%s: stored=%+v err=%v found=%t memory=%d, want revision %d", id, row, err, ok, current.StateRevision, want)
	}
}

func checkLinkEdit(t rapid.TB, ctx context.Context, s *Service, id string, rev int64) {
	t.Helper()
	if rev > 0 {
		_, err := s.editTodo(ctx, id, db.TodoEdit{Title: ptr("stale"), ExpectedVersion: ptr(rev - 1)})
		var conflict *db.TodoVersionConflictError
		if !errors.As(err, &conflict) {
			t.Fatalf("%s at %d: stale edit returned %v, want version conflict", id, rev, err)
		}
	}
	updated, err := s.editTodo(ctx, id, db.TodoEdit{Title: ptr("fresh-" + id), ExpectedVersion: &rev})
	if err != nil || updated.StateRevision != rev+1 {
		t.Fatalf("%s: edit at %d returned revision %d, err=%v", id, rev, updated.StateRevision, err)
	}
}

func TestWriteDelayedDoneCreationSyncsStateRevision(t *testing.T) {
	s, rows := linkFixture(t, true)
	session := proto.Session{SessionID: "s1", MachineID: "box", Title: "Worker", Cwd: "/code", Agent: "claude"}
	s.todos.writing.Lock()
	linked, err := s.writeDelayedDoneCreation(t.Context(), "todoB", "box", session, "", time.Now().UTC().Add(time.Second), nil)
	s.todos.writing.Unlock()
	if err != nil || !linked {
		t.Fatalf("delayed link = %t, %v", linked, err)
	}
	checkLinkRevision(t, s, rows, "todoA", 2)
	checkLinkEdit(t, t.Context(), s, "todoA", 2)
}

func TestAutoLinkTodoStateRevision(t *testing.T) {
	autoLink := func(t *testing.T, s *Service, id, sid string, at time.Time) {
		t.Helper()
		if !s.autoLinkTodos("box", []proto.Session{{SessionID: sid, MachineID: "box", Status: proto.StatusWorking,
			Hierarchy: &proto.SessionHierarchy{CreationID: id}, UpdatedAt: at}}) {
			t.Fatal("expected auto-link")
		}
	}
	t.Run("store-less", func(t *testing.T) {
		s := newTodoEnv(t, nil).s
		task := mustCreateTodo(t, t.Context(), s, "Auto link target", "")
		autoLink(t, s, task.ID, "s_auto", time.Now().UTC())
		if got := todoNow(s, task.ID).StateRevision; got != task.StateRevision+1 {
			t.Fatalf("auto-link revision = %d, want %d", got, task.StateRevision+1)
		}
	})
	t.Run("store", func(t *testing.T) {
		s, st := linkFixture(t, false)
		autoLink(t, s, "todoB", "s_auto_db", time.Now().UTC().Add(time.Second))
		waitFor(t, "auto-link revision", func() bool {
			row, err := st.GetTodo(t.Context(), "todoB")
			return err == nil && row.StateRevision == 2 && todoNow(s, "todoB").StateRevision == 2
		})
	})
}

func TestLinkTodoAgentPartialStoreWithoutGetTodoStateRevision(t *testing.T) {
	st := newCtxAwareLinkStore() // Only inventory is implemented. A direct GetTodo would panic.
	now := time.Now().UTC()
	st.rows = []db.TodoRow{{ID: "partial", Title: "Partial store link", CreatedAt: now, UpdatedAt: now, StateRevision: 1}}
	s := newTodoEnv(t, st).s
	if err := s.linkTodoAgent(t.Context(), "partial", "box", "s_partial", "Worker", "/code", "claude"); err != nil {
		t.Fatal(err)
	}
	a := agentOf(todoNow(s, "partial"), "s_partial")
	if st.linkCount() != 1 || a == nil || a.MachineID != "box" || !a.Active() {
		t.Fatalf("link attempts=%d, agent=%+v", st.linkCount(), a)
	}
}

func TestTodoLinkRevisionConcurrentReaders(t *testing.T) {
	s, rows := linkFixture(t, false)
	ctx := t.Context()
	read := func(id string) int64 { return todoNow(s, id).StateRevision }
	snapshot := func() {
		s.todosOf(ctx, "")
		s.snapshot(ctx)
	}
	link := func(id string) error { return s.linkTodoAgent(ctx, id, "box", "s1", "Worker", "/code", "claude") }
	edit := func(id string, rev int64) error {
		_, err := s.editTodo(ctx, id, db.TodoEdit{Title: ptr("concurrent"), ExpectedVersion: &rev})
		return err
	}
	platformtest.RaceLinks(t, read, snapshot, link, edit)
	for _, id := range []string{"todoA", "todoB"} {
		checkLinkRevision(t, s, rows, id, read(id))
	}
}

type linkTrial struct {
	testing.TB
	trial *rapid.T
}

func (tb linkTrial) Cleanup(f func()) { tb.trial.Cleanup(f) }

func TestTodoStorelessLinkRevisionRapidProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		s := storelessService(linkTrial{t, rt}, newFakeHub().withMachine())
		if s.todoDB() != nil {
			rt.Fatal("expected store-less service")
		}
		ids := []string{"t0", "t1", "t2"}
		model := platformtest.LinkModel{}
		states := []string{"", todobook.ReviewParked, todobook.ReviewNeedsUser, todobook.ReviewUserCheck, todobook.ReviewRework}
		for _, id := range ids {
			if _, err := s.createTaskTodoAs(t.Context(), id, "Task "+id, "", "conv1", "", "", "", "", ""); err != nil {
				rt.Fatal(err)
			}
			state := rapid.SampledFrom(states).Draw(rt, "sup_"+id)
			someday := rapid.Bool().Draw(rt, "someday_"+id)
			s.todos.mu.Lock()
			task := s.todos.todos[id]
			if state != "" {
				task.Supervision = &Supervision{State: state, Supervisor: "conv1"}
			}
			if someday {
				task.SomedayUntil = ptr(time.Now().UTC().Add(24 * time.Hour))
			}
			model.Add(id, task.StateRevision, someday, state == "" || state == todobook.ReviewRework)
			s.todos.mu.Unlock()
		}
		for step := range rapid.IntRange(5, 25).Draw(rt, "steps") {
			op := rapid.IntRange(0, 2).Draw(rt, "op")
			target := rapid.SampledFrom(ids).Draw(rt, "target")
			if op < 2 {
				sid := rapid.SampledFrom([]string{"s1", "s2"}).Draw(rt, "sid")
				handover := rapid.Bool().Draw(rt, "handedOver")
				failure := ""
				if rapid.IntRange(0, 4).Draw(rt, "errRoll") == 0 {
					failure = "launch failed"
				}
				mode := todoAgentLinkMode{handedOver: func(Todo) bool { return handover }}
				if err := s.linkTodoAgentMembership(t.Context(), target, "box", sid, "Worker", "/code", "claude", failure, "manual", "", mode); err != nil {
					rt.Fatalf("step %d: %v", step, err)
				}
				model.Link(target, sid, handover, failure == "")
			} else {
				checkLinkEdit(rt, t.Context(), s, target, model[target].Revision)
				model[target].Revision++
			}
			for _, id := range ids {
				task, ok := s.todoNow(id)
				if !ok || task.StateRevision != model[id].Revision {
					rt.Fatalf("step %d %s found=%t revision=%d want %d", step, id, ok, task.StateRevision, model[id].Revision)
				}
			}
		}
	})
}
