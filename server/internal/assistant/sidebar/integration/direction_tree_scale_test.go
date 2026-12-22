package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type scaleDirectionStore struct {
	*directionTreeStore
	mu              sync.Mutex
	lastStateIDsLen atomic.Int64
	tracks          []db.Track
	trackKinds      []db.TrackKind
}

func (s *scaleDirectionStore) Tracks(context.Context) ([]db.Track, error) { return s.tracks, nil }
func (s *scaleDirectionStore) TrackKinds(context.Context) ([]db.TrackKind, error) {
	return s.trackKinds, nil
}

func (s *scaleDirectionStore) ListTodoStates(_ context.Context, ids []string) (map[string]db.TodoStateRow, error) {
	s.lastStateIDsLen.Store(int64(len(ids)))
	return nil, nil
}

func (s *scaleDirectionStore) UpdateTodoAgentSnapshot(context.Context, string, string, string, string) error {
	return nil
}

func (s *scaleDirectionStore) PutTodoSupervision(context.Context, db.TodoSupervisionRow) error {
	return nil
}

func (s *scaleDirectionStore) CreateTodo(_ context.Context, r db.TodoRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.todos = append(s.todos, r)
	return nil
}

func (s *scaleDirectionStore) EditTodo(_ context.Context, id string, edit db.TodoEdit, now time.Time) (*db.TodoRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.todos {
		if s.todos[i].ID != id {
			continue
		}
		row := s.todos[i]
		if edit.Done != nil {
			if *edit.Done {
				t := now
				row.DoneAt = &t
			} else {
				row.DoneAt = nil
			}
		}
		if edit.DoneReason != nil {
			row.DoneReason = *edit.DoneReason
		}
		row.UpdatedAt = now
		s.todos[i] = row
		return &row, nil
	}
	return nil, db.ErrTodoNotFound
}

func TestDirectionTreeSkipsHistoricalClosedTodosAndPreservesDependencies(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	oldDone := now.Add(-30 * 24 * time.Hour)
	st := &scaleDirectionStore{directionTreeStore: &directionTreeStore{MemStore: &platformtest.MemStore{}}}
	kindConfig, err := json.Marshal(assistantwire.TrackKindConfig{
		Schema: assistantwire.TrackKindSchema, Template: "space", Context: "track",
		Attention:   assistantwire.TrackAttention{PushCap: assistantwire.LevelP0, DeepDefault: "quick", EnterMode: "none"},
		Supervision: "none", Assembly: "track",
	})
	if err != nil {
		t.Fatal(err)
	}
	st.trackKinds = []db.TrackKind{{Slug: "space", Title: "Space", Config: kindConfig, Revision: 1}}
	st.tracks = []db.Track{{
		Supervisor: "private-seat", Slug: "private-space", Kind: "space", Template: "space",
		DirName: "tracks/private-space", ConfigOverride: []byte(`{"space_privacy":true}`), Revision: 1,
	}}
	if err := st.PutSetting(t.Context(), "assistant", assistant.Settings{
		MachineID: "box", MainMachineID: "box", Main: "main", Leaders: []string{"lead_a", "lead_b"},
	}); err != nil {
		t.Fatal(err)
	}

	// Seed 5,103 unrelated historical closed todos.
	for i := range 5103 {
		d := oldDone
		st.todos = append(st.todos, db.TodoRow{
			ID:        fmt.Sprintf("todo_old_%04d", i),
			Title:     fmt.Sprintf("Old archived work %d", i),
			Origin:    "lead_a",
			DoneAt:    &d,
			CreatedAt: oldDone.Add(-time.Hour),
			UpdatedAt: oldDone,
		})
	}

	// Closed PartOf parent carrying DirectionID "lead_a" for an open child task.
	closedParentDone := oldDone
	st.todos = append(st.todos,
		db.TodoRow{
			ID: "todo_closed_parent", Title: "Closed umbrella", DoneAt: &closedParentDone,
			CreatedAt: oldDone.Add(-2 * time.Hour), UpdatedAt: oldDone,
			DirectionID: "lead_a", DirectionStored: true,
		},
		db.TodoRow{
			ID: "todo_open_child", Title: "Open child step",
			CreatedAt: now.Add(-time.Hour), UpdatedAt: now,
			PartOf: "todo_closed_parent",
		},
	)

	// Closed leader task whose sourceLeader agent owns an open worker task in "lead_b".
	closedLeaderDone := oldDone
	st.todos = append(st.todos,
		db.TodoRow{
			ID: "todo_closed_leader", Title: "Closed leader task", DoneAt: &closedLeaderDone,
			CreatedAt: oldDone.Add(-2 * time.Hour), UpdatedAt: oldDone,
		},
		db.TodoRow{
			ID: "todo_open_worker", Title: "Open worker task",
			CreatedAt: now.Add(-time.Hour), UpdatedAt: now,
		},
	)
	st.agents = append(st.agents, db.TodoAgentRow{
		TodoID: "todo_closed_leader", MachineID: "box", SessionID: "leader_sess", Source: "leader", LinkedAt: oldDone,
	})
	st.supervision = append(st.supervision,
		db.TodoSupervisionRow{TodoID: "todo_closed_leader", Supervisor: "lead_b"},
		db.TodoSupervisionRow{TodoID: "todo_open_worker", Supervisor: "box/leader_sess"},
	)

	// Failed-start todo superseded by a closed replacement sharing the same issue reference.
	failedDone := now.Add(-30 * time.Minute)
	coverDone := now.Add(-10 * time.Minute)
	st.todos = append(st.todos,
		db.TodoRow{
			ID: "todo_failed_superseded", Title: "Fix crash #99123", StartError: "boom",
			DoneAt: &failedDone, CreatedAt: now.Add(-time.Hour), UpdatedAt: failedDone,
		},
		db.TodoRow{
			ID: "todo_closed_cover", Title: "Fix crash #99123",
			DoneAt: &coverDone, CreatedAt: now.Add(-20 * time.Minute), UpdatedAt: coverDone,
		},
	)

	// A closed worker inherits a private owner through a closed leader. Its shared Agent must stay hidden
	// even when an unrelated public task still lists that Agent.
	st.todos = append(st.todos,
		db.TodoRow{
			ID: "todo_private_closed_leader", Title: "Private closed leader", DoneAt: &oldDone,
			CreatedAt: oldDone.Add(-2 * time.Hour), UpdatedAt: oldDone,
		},
		db.TodoRow{
			ID: "todo_private_closed_worker", Title: "Private closed worker", DoneAt: &oldDone,
			CreatedAt: oldDone.Add(-time.Hour), UpdatedAt: oldDone,
		},
		db.TodoRow{
			ID: "todo_open_shared", Title: "Public current work", DirectionID: "lead_a", DirectionStored: true,
			CreatedAt: now.Add(-time.Hour), UpdatedAt: now,
		},
	)
	st.agents = append(st.agents,
		db.TodoAgentRow{TodoID: "todo_private_closed_leader", MachineID: "box", SessionID: "private_leader_agent", Source: "leader", LinkedAt: oldDone},
		db.TodoAgentRow{TodoID: "todo_private_closed_worker", MachineID: "box", SessionID: "shared_agent", LinkedAt: oldDone},
		db.TodoAgentRow{TodoID: "todo_open_shared", MachineID: "box", SessionID: "shared_agent", LinkedAt: now},
	)
	st.supervision = append(st.supervision,
		db.TodoSupervisionRow{TodoID: "todo_private_closed_leader", Supervisor: "private-seat"},
		db.TodoSupervisionRow{TodoID: "todo_private_closed_worker", Supervisor: "box/private_leader_agent"},
		db.TodoSupervisionRow{TodoID: "todo_open_shared", Supervisor: "lead_a"},
	)

	d := &inventory{Devices: devices.New(devices.Options{}), rows: map[string][]proto.Session{"box": {}}}
	svc := assistant.New(assistant.Options{Hub: &hub{}, Devices: d, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}})

	type treePayload struct {
		Directions []directionTreeNode `json:"directions"`
	}
	got := directionTreeGET[treePayload](t, svc, conversationTreePath)

	// Only the small closure (6 todos), never the 5,103 unrelated historical closed todos, should be projected.
	if n := st.lastStateIDsLen.Load(); n > 16 {
		t.Fatalf("direction tree projected %d todos, want <= 16 (5,103 historical closed todos must be skipped)", n)
	}
	byDir := map[string][]string{}
	for _, dir := range got.Directions {
		byDir[dir.ID] = dir.taskIDs()
	}
	if !slices.Contains(byDir["lead_a"], "todo_open_child") {
		t.Fatalf("open child lost direction from closed PartOf parent: %+v", byDir)
	}
	if !slices.Contains(byDir["lead_b"], "todo_open_worker") {
		t.Fatalf("open worker lost direction from closed leader task: %+v", byDir)
	}
	for dirID, ids := range byDir {
		if slices.Contains(ids, "todo_failed_superseded") {
			t.Fatalf("superseded failed-start leaked into direction %q: %+v", dirID, ids)
		}
	}
	sharedTaskFound := false
	for _, dir := range got.Directions {
		for _, task := range dir.Tasks {
			if task.ID == "todo_open_shared" {
				sharedTaskFound = true
				if len(task.Agents) != 0 {
					t.Fatalf("closed private worker's inherited owner did not hide the shared Agent: %+v", task.Agents)
				}
			}
		}
	}
	if !sharedTaskFound {
		t.Fatal("public task was removed instead of only its private shared Agent")
	}

	// Creating, closing, and cancelling a todo must invalidate caches immediately.
	createReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/todos",
		strings.NewReader(`{"title":"Fresh live task","origin":"lead_a"}`))
	createW := httptest.NewRecorder()
	svc.ServeHTTP(createW, createReq)
	if createW.Code != http.StatusOK && createW.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/todos: %d %s", createW.Code, createW.Body.String())
	}
	var created struct {
		Todo struct {
			ID string `json:"id"`
		} `json:"todo"`
	}
	if err := json.Unmarshal(createW.Body.Bytes(), &created); err != nil || created.Todo.ID == "" {
		t.Fatalf("created todo decode: %v %s", err, createW.Body.String())
	}
	createdID := created.Todo.ID
	afterCreate := directionTreeGET[treePayload](t, svc, conversationTreePath)
	foundCreated := false
	for _, dir := range afterCreate.Directions {
		if slices.Contains(dir.taskIDs(), createdID) {
			foundCreated = true
		}
	}
	if !foundCreated {
		t.Fatalf("newly created todo %s missing from direction tree: %+v", createdID, afterCreate.Directions)
	}

	// Closing removes it immediately from the direction tree.
	closeReq := httptest.NewRequestWithContext(t.Context(), http.MethodPatch, "/api/v1/todos/"+createdID,
		strings.NewReader(`{"done":true}`))
	closeW := httptest.NewRecorder()
	svc.ServeHTTP(closeW, closeReq)
	if closeW.Code != http.StatusOK {
		t.Fatalf("PATCH close: %d %s", closeW.Code, closeW.Body.String())
	}
	afterClose := directionTreeGET[treePayload](t, svc, conversationTreePath)
	for _, dir := range afterClose.Directions {
		if slices.Contains(dir.taskIDs(), createdID) {
			t.Fatalf("closed todo %s stayed in direction tree", createdID)
		}
	}
}

func BenchmarkDirectionTreeBuild(b *testing.B) {
	now := time.Now().UTC().Truncate(time.Second)
	oldDone := now.Add(-30 * 24 * time.Hour)
	recentDone := now.Add(-2 * time.Hour)
	leads := []string{"lead_a", "lead_b", "lead_c"}

	st := &scaleDirectionStore{directionTreeStore: &directionTreeStore{MemStore: &platformtest.MemStore{}}}
	if err := st.PutSetting(b.Context(), "assistant", assistant.Settings{
		MachineID: "box", MainMachineID: "box", Main: "main", Leaders: leads,
	}); err != nil {
		b.Fatal(err)
	}
	for i := range 5103 {
		d := oldDone
		st.todos = append(st.todos, db.TodoRow{
			ID:        fmt.Sprintf("todo_old_%04d", i),
			Title:     fmt.Sprintf("Historical task %d", i),
			Origin:    leads[i%len(leads)],
			DoneAt:    &d,
			CreatedAt: oldDone.Add(-time.Hour),
			UpdatedAt: oldDone,
		})
	}
	for i := range 141 {
		id := fmt.Sprintf("todo_cur_%03d", i)
		row := db.TodoRow{
			ID:        id,
			Title:     fmt.Sprintf("Current task %d", i),
			Origin:    leads[i%len(leads)],
			CreatedAt: now.Add(-time.Hour),
			UpdatedAt: now.Add(-10 * time.Minute),
		}
		if i < 20 {
			d := recentDone
			row.DoneAt = &d
		}
		st.todos = append(st.todos, row)
		st.supervision = append(st.supervision, db.TodoSupervisionRow{
			TodoID:     id,
			Supervisor: leads[i%len(leads)],
		})
	}
	st.agents = append(st.agents, db.TodoAgentRow{
		TodoID: "todo_cur_020", MachineID: "box", SessionID: "active_sess", LinkedAt: now,
	})
	rows := []proto.Session{{MachineID: "box", SessionID: "active_sess", Status: proto.StatusWorking, State: proto.StateWorking}}
	d := &inventory{Devices: devices.New(devices.Options{}), rows: map[string][]proto.Session{"box": rows}}
	svc := assistant.New(assistant.Options{Hub: &hub{}, Devices: d, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}})
	// Warm load.
	readRefreshTree(b, svc)
	if n := st.lastStateIDsLen.Load(); n > 200 {
		b.Fatalf("expected skipped historical closed todos, got %d projected", n)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := range b.N {
		// Invalidate direction tree generation via session update on the active task's machine, then rebuild.
		rows[0].Rev = int64(i + 1)
		svc.SessionsChanged(b.Context(), assistant.DeviceSessions{MachineID: "box", Sessions: rows})
		readRefreshTree(b, svc)
	}
}
