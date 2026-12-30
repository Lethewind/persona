//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func linkStrPtr(v string) *string { return &v }
func linkInt64Ptr(v int64) *int64 { return &v }

type memLinkTodoStore struct {
	Store
	todoStore
	mu         sync.Mutex
	todos      map[string]db.TodoRow
	agents     []db.TodoAgentRow
	runningIDs map[string]bool
}

func newMemLinkTodoStore(running map[string]bool, rows ...db.TodoRow) *memLinkTodoStore {
	m := &memLinkTodoStore{
		Store:      &memStore{},
		todos:      make(map[string]db.TodoRow, len(rows)),
		runningIDs: make(map[string]bool, len(running)),
	}
	for id, v := range running {
		m.runningIDs[id] = v
	}
	for _, r := range rows {
		m.todos[r.ID] = cloneLinkTodoRow(r)
	}
	return m
}

func cloneLinkTodoRow(r db.TodoRow) db.TodoRow {
	cp := r
	cp.After = slices.Clone(r.After)
	return cp
}

func (m *memLinkTodoStore) ListTodos(context.Context) ([]db.TodoRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]db.TodoRow, 0, len(m.todos))
	for _, r := range m.todos {
		out = append(out, cloneLinkTodoRow(r))
	}
	return out, nil
}

func (m *memLinkTodoStore) ListAllTodoSpaces(context.Context) ([]db.TodoSpaceRow, error) {
	return nil, nil
}

func (m *memLinkTodoStore) ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.agents), nil
}

func (m *memLinkTodoStore) ListTodoThreads(context.Context) (map[string]db.TodoThread, error) {
	return map[string]db.TodoThread{}, nil
}

func (m *memLinkTodoStore) ListTodoSources(context.Context) (map[string]db.TodoSource, error) {
	return map[string]db.TodoSource{}, nil
}

func (m *memLinkTodoStore) ListTodoDecisions(context.Context, string, bool) ([]db.TodoDecisionRow, error) {
	return nil, nil
}

func (m *memLinkTodoStore) CreateTodo(_ context.Context, r db.TodoRow) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.todos[r.ID] = cloneLinkTodoRow(r)
	return nil
}

func (m *memLinkTodoStore) GetTodo(_ context.Context, id string) (*db.TodoRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.todos[id]
	if !ok {
		return nil, db.ErrTodoNotFound
	}
	cp := cloneLinkTodoRow(r)
	return &cp, nil
}

func (m *memLinkTodoStore) EditTodo(_ context.Context, id string, e db.TodoEdit, updatedAt time.Time) (*db.TodoRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.todos[id]
	if !ok {
		return nil, db.ErrTodoNotFound
	}
	if err := db.CheckExpectedVersion(e.ExpectedVersion, r.StateRevision); err != nil {
		return nil, err
	}
	e.Apply(&r, updatedAt)
	r.StateRevision++
	m.todos[id] = cloneLinkTodoRow(r)
	cp := cloneLinkTodoRow(r)
	return &cp, nil
}

func (m *memLinkTodoStore) hasActiveAgentLocked(todoID string) bool {
	for _, a := range m.agents {
		if a.TodoID == todoID && a.ReleasedAt == nil && a.DismissedAt == nil && a.StartError == "" {
			return true
		}
	}
	return false
}

func (m *memLinkTodoStore) linkLocked(todoID, mid, sid, title, cwd, agent, startError, source, via string, linkedAt time.Time, allowDone, handedOver, recoverStartFailed bool) ([]string, error) {
	target, ok := m.todos[todoID]
	if !ok {
		return nil, db.ErrTodoNotFound
	}
	if target.DoneAt != nil && !allowDone && !(recoverStartFailed && startError == "" && target.StartError != "") {
		return nil, db.ErrTodoCompleted
	}
	var released []string
	seenRel := map[string]bool{}
	for i := range m.agents {
		a := &m.agents[i]
		if a.MachineID == mid && a.SessionID == sid && a.ReleasedAt == nil && a.TodoID != todoID {
			a.ReleasedAt = &linkedAt
			if !seenRel[a.TodoID] {
				seenRel[a.TodoID] = true
				released = append(released, a.TodoID)
			}
		}
	}
	for _, oid := range released {
		other := m.todos[oid]
		other.UpdatedAt = linkedAt
		if other.DoneAt == nil && m.runningIDs[oid] && !m.hasActiveAgentLocked(oid) {
			other.StateRevision++
			m.runningIDs[oid] = false
		}
		m.todos[oid] = other
	}

	idx := slices.IndexFunc(m.agents, func(a db.TodoAgentRow) bool {
		return a.TodoID == todoID && a.MachineID == mid && a.SessionID == sid
	})
	if idx >= 0 {
		m.agents[idx].LinkedAt = linkedAt
		m.agents[idx].ReleasedAt = nil
		m.agents[idx].DismissedAt = nil
		m.agents[idx].Source = source
		m.agents[idx].Via = via
		m.agents[idx].StartError = startError
	} else {
		m.agents = append(m.agents, db.TodoAgentRow{
			TodoID: todoID, MachineID: mid, SessionID: sid, LinkedAt: linkedAt,
			Title: title, Cwd: cwd, Agent: agent, StartError: startError, Source: source, Via: via,
		})
	}

	target.UpdatedAt = linkedAt
	bumped := false
	if target.DoneAt == nil && startError == "" {
		if !m.runningIDs[todoID] {
			m.runningIDs[todoID] = true
			bumped = true
		}
		if handedOver && target.SomedayUntil != nil {
			target.SomedayUntil = nil
			bumped = true
		}
	} else if recoverStartFailed && startError == "" && target.StartError != "" {
		target.DoneAt = nil
		target.DoneBy = ""
		target.DoneReason = ""
		target.StartError = ""
		m.runningIDs[todoID] = true
		bumped = true
	}
	if bumped {
		target.StateRevision++
	}
	m.todos[todoID] = target
	return released, nil
}

func (m *memLinkTodoStore) LinkTodoAgentWithSource(_ context.Context, todoID, mid, sid, title, cwd, agent, startError, source, via string, linkedAt time.Time, _ ...*db.TodoRun) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.linkLocked(todoID, mid, sid, title, cwd, agent, startError, source, via, linkedAt, false, false, false)
}

func (m *memLinkTodoStore) LinkTodoAgentOfDoneTask(_ context.Context, todoID, mid, sid, title, cwd, agent, startError, source, via string, linkedAt time.Time, _ ...*db.TodoRun) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.linkLocked(todoID, mid, sid, title, cwd, agent, startError, source, via, linkedAt, true, false, false)
}

func (m *memLinkTodoStore) AutoLinkUnlinkedTodoAgent(_ context.Context, todoID, mid, sid, title, cwd, agent, startError, source, via string, linkedAt time.Time, _ *db.TodoRun) (bool, []string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	released, err := m.linkLocked(todoID, mid, sid, title, cwd, agent, startError, source, via, linkedAt, false, false, false)
	return err == nil, released, err
}

func (m *memLinkTodoStore) AutoLinkUnlinkedTodoAgentOfDoneTask(_ context.Context, todoID, mid, sid, title, cwd, agent, startError, source, via string, linkedAt time.Time, _ *db.TodoRun) (bool, []string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	released, err := m.linkLocked(todoID, mid, sid, title, cwd, agent, startError, source, via, linkedAt, true, false, startError == "")
	return err == nil, released, err
}

func (m *memLinkTodoStore) UpdateTodoAgentSnapshot(context.Context, string, string, string, string) error {
	return nil
}

type partialPlanLinkStore struct {
	Store
	mu    sync.Mutex
	todos map[string]db.TodoRow
}

func (p *partialPlanLinkStore) FailTodoForPlanTask(context.Context, string, string, time.Time, string, int, string, ...*db.TodoRun) (*db.TodoRow, error) {
	return nil, errors.New("unused in link test")
}

func (p *partialPlanLinkStore) LinkTodoAgentForPlanTask(_ context.Context, todoID, _, _, _, _, _, _, _, _ string, _ bool, linkedAt time.Time, _ string, _ int, _ string, _ ...*db.TodoRun) ([]string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var released []string
	for id, row := range p.todos {
		if id != todoID {
			row.StateRevision++
			row.UpdatedAt = linkedAt
			p.todos[id] = row
			released = append(released, id)
		}
	}
	target := p.todos[todoID]
	target.StateRevision++
	target.UpdatedAt = linkedAt
	p.todos[todoID] = target
	return released, nil
}

func (p *partialPlanLinkStore) GetTodo(_ context.Context, id string) (*db.TodoRow, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	row, ok := p.todos[id]
	if !ok {
		return nil, db.ErrTodoNotFound
	}
	cp := cloneLinkTodoRow(row)
	return &cp, nil
}

func TestLinkTodoAgentSyncsStateRevision(t *testing.T) {
	t.Run("full todoStore", func(t *testing.T) {
		ctx := t.Context()
		now := time.Now().UTC()
		st := newMemLinkTodoStore(
			map[string]bool{"todoA": true, "todoB": false, "todoC": true},
			db.TodoRow{ID: "todoA", Title: "Todo A", CreatedAt: now, UpdatedAt: now, StateRevision: 1},
			db.TodoRow{ID: "todoB", Title: "Todo B", CreatedAt: now, UpdatedAt: now, StateRevision: 1},
			db.TodoRow{ID: "todoC", Title: "Todo C", CreatedAt: now, UpdatedAt: now, StateRevision: 4},
		)
		st.agents = []db.TodoAgentRow{
			{TodoID: "todoA", MachineID: "box", SessionID: "s1", LinkedAt: now, Source: "manual"},
			{TodoID: "todoC", MachineID: "box", SessionID: "s2", LinkedAt: now, Source: "manual"},
			{TodoID: "todoC", MachineID: "box", SessionID: "s3", LinkedAt: now, Source: "manual"},
		}
		e := newTodoEnv(t, st)
		e.f.setSessions("box",
			proto.Session{SessionID: "s1", MachineID: "box", Status: proto.StatusIdle},
			proto.Session{SessionID: "s2", MachineID: "box", Status: proto.StatusIdle},
			proto.Session{SessionID: "s3", MachineID: "box", Status: proto.StatusIdle},
		)

		if err := e.s.linkTodoAgent(ctx, "todoB", "box", "s1", "Worker", "/code", "claude"); err != nil {
			t.Fatalf("linkTodoAgent(s1 -> todoB): %v", err)
		}
		rowA, _ := st.GetTodo(ctx, "todoA")
		rowB, _ := st.GetTodo(ctx, "todoB")
		memA, _ := e.s.todoNow("todoA")
		memB, _ := e.s.todoNow("todoB")
		if rowA.StateRevision != 2 || memA.StateRevision != 2 {
			t.Fatalf("todoA revision mismatch: db=%d mem=%d, want 2", rowA.StateRevision, memA.StateRevision)
		}
		if rowB.StateRevision != 2 || memB.StateRevision != 2 {
			t.Fatalf("todoB revision mismatch: db=%d mem=%d, want 2", rowB.StateRevision, memB.StateRevision)
		}

		for _, id := range []string{"todoA", "todoB"} {
			_, err := e.s.editTodo(ctx, id, db.TodoEdit{Title: linkStrPtr("stale"), ExpectedVersion: linkInt64Ptr(1)})
			var conflict *db.TodoVersionConflictError
			if !errors.As(err, &conflict) {
				t.Fatalf("%s stale edit error = %v, want *db.TodoVersionConflictError", id, err)
			}
			updated, err := e.s.editTodo(ctx, id, db.TodoEdit{Title: linkStrPtr("fresh-" + id), ExpectedVersion: linkInt64Ptr(2)})
			if err != nil {
				t.Fatalf("%s current edit failed: %v", id, err)
			}
			if updated.StateRevision != 3 {
				t.Fatalf("%s revision after edit = %d, want 3", id, updated.StateRevision)
			}
		}

		// Releasing s2 from todoC while s3 remains active must NOT bump todoC revision.
		if err := e.s.linkTodoAgent(ctx, "todoB", "box", "s2", "Worker 2", "/code", "claude"); err != nil {
			t.Fatalf("linkTodoAgent(s2 -> todoB): %v", err)
		}
		rowC, _ := st.GetTodo(ctx, "todoC")
		memC, _ := e.s.todoNow("todoC")
		if rowC.StateRevision != 4 || memC.StateRevision != 4 {
			t.Fatalf("todoC with remaining active agent changed revision: db=%d mem=%d, want 4", rowC.StateRevision, memC.StateRevision)
		}
	})

	t.Run("partial planTaskSettlementStore with GetTodo", func(t *testing.T) {
		ctx := t.Context()
		now := time.Now().UTC()
		pst := &partialPlanLinkStore{
			Store: &memStore{},
			todos: map[string]db.TodoRow{},
		}
		e := newTodoEnv(t, pst)
		if e.s.todoDB() != nil {
			t.Fatal("precondition failed: partial store must not implement full todoStore")
		}
		e.f.setSessions("box", proto.Session{SessionID: "s1", MachineID: "box", Status: proto.StatusIdle})

		todoA, err := e.s.createTodo(ctx, "Todo A", "", "conv1", "")
		if err != nil {
			t.Fatal(err)
		}
		todoB, err := e.s.createTodo(ctx, "Todo B", "", "conv1", "")
		if err != nil {
			t.Fatal(err)
		}
		if err := e.s.linkTodoAgent(ctx, todoA.ID, "box", "s1", "Worker", "/code", "claude"); err != nil {
			t.Fatal(err)
		}
		revA := todoNow(e.s, todoA.ID).StateRevision
		revB := todoNow(e.s, todoB.ID).StateRevision
		pst.mu.Lock()
		pst.todos[todoA.ID] = db.TodoRow{ID: todoA.ID, Title: "Todo A", CreatedAt: now, UpdatedAt: now, StateRevision: revA}
		pst.todos[todoB.ID] = db.TodoRow{ID: todoB.ID, Title: "Todo B", CreatedAt: now, UpdatedAt: now, StateRevision: revB}
		pst.mu.Unlock()

		pt := PlanTask{TodoID: todoB.ID, Title: "Todo B", Cwd: "/code", startedAgent: "claude", planID: "plan-1"}
		if err := e.s.linkPlanAgent(ctx, pt, "box", "s1", false); err != nil {
			t.Fatalf("linkPlanAgent: %v", err)
		}
		memA := todoNow(e.s, todoA.ID)
		memB := todoNow(e.s, todoB.ID)
		if memA.StateRevision != revA+1 || memB.StateRevision != revB+1 {
			t.Fatalf("partial store link did not sync revisions: A=%d (want %d), B=%d (want %d)",
				memA.StateRevision, revA+1, memB.StateRevision, revB+1)
		}

		_, err = e.s.editTodo(ctx, todoA.ID, db.TodoEdit{Title: linkStrPtr("stale"), ExpectedVersion: linkInt64Ptr(revA)})
		var conflict *db.TodoVersionConflictError
		if !errors.As(err, &conflict) {
			t.Fatalf("stale edit on released todoA = %v, want *db.TodoVersionConflictError", err)
		}
		updated, err := e.s.editTodo(ctx, todoA.ID, db.TodoEdit{Title: linkStrPtr("fresh"), ExpectedVersion: linkInt64Ptr(revA + 1)})
		if err != nil {
			t.Fatalf("fresh edit on released todoA: %v", err)
		}
		if updated.StateRevision != revA+2 {
			t.Fatalf("todoA revision after edit = %d, want %d", updated.StateRevision, revA+2)
		}
	})
}

func TestWriteDelayedDoneCreationSyncsStateRevision(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC()
	st := newMemLinkTodoStore(
		map[string]bool{"todoA": true, "todoDone": false},
		db.TodoRow{ID: "todoA", Title: "Running Sibling", CreatedAt: now, UpdatedAt: now, StateRevision: 1},
		db.TodoRow{ID: "todoDone", Title: "Done Creation", CreatedAt: now, UpdatedAt: now, DoneAt: &now, StateRevision: 4},
	)
	st.agents = []db.TodoAgentRow{
		{TodoID: "todoA", MachineID: "box", SessionID: "s1", LinkedAt: now, Source: "manual"},
	}
	e := newTodoEnv(t, st)
	if err := e.s.ensureTodosLoaded(ctx); err != nil {
		t.Fatal(err)
	}

	e.s.todos.writing.Lock()
	linked, err := e.s.writeDelayedDoneCreation(ctx, "todoDone", "box", proto.Session{
		SessionID: "s1",
		MachineID: "box",
		Title:     "Worker",
		Cwd:       "/code",
		Agent:     "claude",
	}, "", now.Add(time.Second), nil)
	e.s.todos.writing.Unlock()
	if err != nil || !linked {
		t.Fatalf("writeDelayedDoneCreation = (%v, %v), want (true, nil)", linked, err)
	}

	rowA, _ := st.GetTodo(ctx, "todoA")
	memA := todoNow(e.s, "todoA")
	if rowA.StateRevision != 2 || memA.StateRevision != 2 {
		t.Fatalf("todoA revision after writeDelayedDoneCreation: db=%d mem=%d, want 2", rowA.StateRevision, memA.StateRevision)
	}

	_, err = e.s.editTodo(ctx, "todoA", db.TodoEdit{Title: linkStrPtr("stale"), ExpectedVersion: linkInt64Ptr(1)})
	var conflict *db.TodoVersionConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("stale edit on released sibling todoA = %v, want *db.TodoVersionConflictError", err)
	}
	updated, err := e.s.editTodo(ctx, "todoA", db.TodoEdit{Title: linkStrPtr("fresh"), ExpectedVersion: linkInt64Ptr(2)})
	if err != nil || updated.StateRevision != 3 {
		t.Fatalf("current edit on released sibling todoA = (%+v, %v), want revision=3", updated, err)
	}
}

type linkRapidCleanupTB struct {
	testing.TB
	cleanups []func()
}

func (r *linkRapidCleanupTB) Cleanup(fn func()) {
	r.cleanups = append(r.cleanups, fn)
}

func (r *linkRapidCleanupTB) runCleanups() {
	for i := len(r.cleanups) - 1; i >= 0; i-- {
		r.cleanups[i]()
	}
}

func TestTodoStorelessLinkRevisionRapidProperty(t *testing.T) {
	type modelAgent struct {
		sid        string
		released   bool
		dismissed  bool
		startError string
	}
	type modelTodo struct {
		id          string
		rev         int64
		done        bool
		failedStart bool
		someday     bool
		supState    string
		agents      []modelAgent
	}
	hasActive := func(m modelTodo) bool {
		for _, a := range m.agents {
			if !a.released && !a.dismissed && a.startError == "" {
				return true
			}
		}
		return false
	}
	isRunning := func(m modelTodo) bool {
		if m.done || m.failedStart || !hasActive(m) {
			return false
		}
		switch m.supState {
		case todobook.ReviewParked, todobook.ReviewNeedsUser, todobook.ReviewUserCheck, todobook.ReviewPending, reviewTimedOut, reviewClosing, todobook.ReviewCancelled:
			return false
		}
		return true
	}

	rapid.Check(t, func(rt *rapid.T) {
		tb := &linkRapidCleanupTB{TB: t}
		defer tb.runCleanups()
		ctx := t.Context()
		f := newFakeHub().withMachine()
		s := storelessService(tb, f)
		if s.todoDB() != nil {
			rt.Fatal("expected store-less service")
		}

		ids := []string{"t0", "t1", "t2"}
		models := make(map[string]*modelTodo, len(ids))
		now := time.Now().UTC()
		future := now.Add(24 * time.Hour)

		for _, id := range ids {
			tRow, err := s.createTaskTodoAs(ctx, id, "Task "+id, "", "conv1", "", "", "", "", "")
			if err != nil {
				rt.Fatalf("create %s: %v", id, err)
			}
			supState := rapid.SampledFrom([]string{"", todobook.ReviewParked, todobook.ReviewNeedsUser, todobook.ReviewUserCheck, todobook.ReviewRework}).Draw(rt, "sup_"+id)
			someday := rapid.Bool().Draw(rt, "someday_"+id)
			s.todos.mu.Lock()
			cur := s.todos.todos[id]
			if supState != "" {
				cur.Supervision = &Supervision{State: supState, Supervisor: "conv1"}
			}
			if someday {
				somedayCopy := future
				cur.SomedayUntil = &somedayCopy
			}
			rev := cur.StateRevision
			s.todos.mu.Unlock()
			models[id] = &modelTodo{
				id:       tRow.ID,
				rev:      rev,
				someday:  someday,
				supState: supState,
			}
		}

		steps := rapid.IntRange(5, 25).Draw(rt, "steps")
		for step := range steps {
			op := rapid.IntRange(0, 2).Draw(rt, "op")
			targetID := rapid.SampledFrom(ids).Draw(rt, "target")
			if op < 2 {
				sid := rapid.SampledFrom([]string{"s1", "s2"}).Draw(rt, "sid")
				handedOver := rapid.Bool().Draw(rt, "handedOver")
				startErr := ""
				if rapid.IntRange(0, 4).Draw(rt, "errRoll") == 0 {
					startErr = "launch failed"
				}
				err := s.linkTodoAgentMembership(ctx, targetID, "box", sid, "Worker", "/code", "claude", startErr, "manual", "", todoAgentLinkMode{
					handedOver: func(Todo) bool { return handedOver },
				})
				if err != nil {
					rt.Fatalf("step %d linkTodoAgentMembership: %v", step, err)
				}

				for _, oid := range ids {
					if oid == targetID {
						continue
					}
					other := models[oid]
					wasRunning := isRunning(*other)
					releasedOther := false
					for i := range other.agents {
						if other.agents[i].sid == sid && !other.agents[i].released {
							other.agents[i].released = true
							releasedOther = true
						}
					}
					if wasRunning && releasedOther && !hasActive(*other) {
						other.rev++
					}
				}

				target := models[targetID]
				hadActiveBefore := hasActive(*target)
				leavesSomeday := handedOver && target.someday
				if leavesSomeday {
					target.someday = false
				}
				idx := slices.IndexFunc(target.agents, func(a modelAgent) bool { return a.sid == sid })
				if idx >= 0 {
					target.agents[idx].released = false
					target.agents[idx].dismissed = false
					target.agents[idx].startError = startErr
				} else {
					target.agents = append(target.agents, modelAgent{sid: sid, startError: startErr})
				}
				if !target.done && startErr == "" && (leavesSomeday || !hadActiveBefore) {
					target.rev++
				}
			} else {
				m := models[targetID]
				if m.rev > 0 {
					stale := m.rev - 1
					_, err := s.editTodo(ctx, targetID, db.TodoEdit{
						Title:           linkStrPtr("stale"),
						ExpectedVersion: &stale,
					})
					var conflict *db.TodoVersionConflictError
					if !errors.As(err, &conflict) {
						rt.Fatalf("step %d stale edit on %s (stale=%d current=%d) returned err=%v, want TodoVersionConflictError",
							step, targetID, stale, m.rev, err)
					}
				}
				curRev := m.rev
				updated, err := s.editTodo(ctx, targetID, db.TodoEdit{
					Title:           linkStrPtr("updated"),
					ExpectedVersion: &curRev,
				})
				if err != nil {
					rt.Fatalf("step %d fresh edit on %s (expected=%d) failed: %v", step, targetID, curRev, err)
				}
				m.rev++
				if updated.StateRevision != m.rev {
					rt.Fatalf("step %d edit return rev=%d, want %d", step, updated.StateRevision, m.rev)
				}
			}

			for _, id := range ids {
				got, ok := s.todoNow(id)
				if !ok {
					rt.Fatalf("step %d missing %s", step, id)
				}
				if got.StateRevision != models[id].rev {
					rt.Fatalf("step %d %s StateRevision=%d, want model %d", step, id, got.StateRevision, models[id].rev)
				}
			}
		}
	})
}

func TestTodoLinkRevisionConcurrentReaders(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC()
	st := newMemLinkTodoStore(
		map[string]bool{"todoA": true, "todoB": false},
		db.TodoRow{ID: "todoA", Title: "Todo A", CreatedAt: now, UpdatedAt: now, StateRevision: 1},
		db.TodoRow{ID: "todoB", Title: "Todo B", CreatedAt: now, UpdatedAt: now, StateRevision: 1},
	)
	st.agents = []db.TodoAgentRow{
		{TodoID: "todoA", MachineID: "box", SessionID: "s1", LinkedAt: now, Source: "manual"},
	}
	e := newTodoEnv(t, st)
	e.f.setSessions("box", proto.Session{SessionID: "s1", MachineID: "box", Status: proto.StatusIdle})

	stop := make(chan struct{})
	var readerWG, writerWG sync.WaitGroup

	// Parallel readers verifying monotonic StateRevision under concurrent links & edits.
	for range 4 {
		readerWG.Add(1)
		go func() {
			defer readerWG.Done()
			var maxA, maxB int64
			for {
				select {
				case <-stop:
					return
				default:
				}
				if a, ok := e.s.todoNow("todoA"); ok {
					if a.StateRevision < maxA {
						t.Errorf("todoA StateRevision decreased: %d < %d", a.StateRevision, maxA)
						return
					}
					maxA = a.StateRevision
				}
				if b, ok := e.s.todoNow("todoB"); ok {
					if b.StateRevision < maxB {
						t.Errorf("todoB StateRevision decreased: %d < %d", b.StateRevision, maxB)
						return
					}
					maxB = b.StateRevision
				}
				_ = e.s.todosOf(ctx, "")
				_ = e.s.snapshot(ctx)
			}
		}()
	}

	// Concurrent linker + CAS editor.
	writerWG.Add(1)
	go func() {
		defer writerWG.Done()
		for i := range 20 {
			target := "todoB"
			if i%2 == 1 {
				target = "todoA"
			}
			if err := e.s.linkTodoAgent(ctx, target, "box", "s1", "Worker", "/code", "claude"); err != nil {
				t.Errorf("linkTodoAgent(%s): %v", target, err)
				return
			}
		}
	}()

	writerWG.Add(1)
	go func() {
		defer writerWG.Done()
		for range 20 {
			cur, ok := e.s.todoNow("todoA")
			if !ok {
				continue
			}
			rev := cur.StateRevision
			_, err := e.s.editTodo(ctx, "todoA", db.TodoEdit{Title: linkStrPtr("concurrent"), ExpectedVersion: &rev})
			var conflict *db.TodoVersionConflictError
			if err != nil && !errors.As(err, &conflict) {
				t.Errorf("unexpected editTodo error: %v", err)
				return
			}
		}
	}()

	writerWG.Wait()
	close(stop)
	readerWG.Wait()

	for _, id := range []string{"todoA", "todoB"} {
		row, err := st.GetTodo(ctx, id)
		if err != nil {
			t.Fatalf("GetTodo(%s): %v", id, err)
		}
		mem, ok := e.s.todoNow(id)
		if !ok || mem.StateRevision != row.StateRevision {
			t.Fatalf("%s final StateRevision mismatch: mem=%d db=%d", id, mem.StateRevision, row.StateRevision)
		}
	}
}

func TestAutoLinkTodoStateRevision(t *testing.T) {
	t.Run("store-less", func(t *testing.T) {
		ctx := t.Context()
		e := newTodoEnv(t, nil)
		t1, err := e.s.createTodo(ctx, "Auto link target", "", "conv1", "")
		if err != nil {
			t.Fatal(err)
		}
		rev0 := t1.StateRevision
		linked := e.s.autoLinkTodos("box", []proto.Session{{
			SessionID: "s_auto",
			MachineID: "box",
			Status:    proto.StatusWorking,
			Hierarchy: &proto.SessionHierarchy{CreationID: t1.ID},
			UpdatedAt: time.Now().UTC(),
		}})
		if !linked {
			t.Fatal("expected autoLinkTodos to link session")
		}
		after := todoNow(e.s, t1.ID)
		if after.StateRevision != rev0+1 {
			t.Fatalf("store-less autoLinkTodos revision = %d, want %d", after.StateRevision, rev0+1)
		}
	})

	t.Run("store", func(t *testing.T) {
		ctx := t.Context()
		now := time.Now().UTC()
		st := newMemLinkTodoStore(
			map[string]bool{"t_auto": false},
			db.TodoRow{ID: "t_auto", Title: "Auto link stored", CreatedAt: now, UpdatedAt: now, StateRevision: 1},
		)
		e := newTodoEnv(t, st)
		if err := e.s.ensureTodosLoaded(ctx); err != nil {
			t.Fatal(err)
		}
		linked := e.s.autoLinkTodos("box", []proto.Session{{
			SessionID: "s_auto_db",
			MachineID: "box",
			Status:    proto.StatusWorking,
			Hierarchy: &proto.SessionHierarchy{CreationID: "t_auto"},
			UpdatedAt: now.Add(time.Second),
		}})
		if !linked {
			t.Fatal("expected autoLinkTodos to link session")
		}
		waitFor(t, "autoLinkTodos state_revision sync", func() bool {
			row, err := st.GetTodo(ctx, "t_auto")
			return err == nil && row.StateRevision == 2 && todoNow(e.s, "t_auto").StateRevision == 2
		})
	})
}

type partialLinkTodoNoGetTodoStore struct {
	Store
	todoStore // intentionally left nil; GetTodo is not implemented
	mu        sync.Mutex
	rows      []db.TodoRow
	linkCalls int
}

func (p *partialLinkTodoNoGetTodoStore) ListTodos(context.Context) ([]db.TodoRow, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.rows), nil
}

func (p *partialLinkTodoNoGetTodoStore) ListAllTodoSpaces(context.Context) ([]db.TodoSpaceRow, error) {
	return nil, nil
}

func (p *partialLinkTodoNoGetTodoStore) ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error) {
	return nil, nil
}

func (p *partialLinkTodoNoGetTodoStore) ListTodoThreads(context.Context) (map[string]db.TodoThread, error) {
	return map[string]db.TodoThread{}, nil
}

func (p *partialLinkTodoNoGetTodoStore) ListTodoSources(context.Context) (map[string]db.TodoSource, error) {
	return map[string]db.TodoSource{}, nil
}

func (p *partialLinkTodoNoGetTodoStore) ListTodoDecisions(context.Context, string, bool) ([]db.TodoDecisionRow, error) {
	return nil, nil
}

func (p *partialLinkTodoNoGetTodoStore) LinkTodoAgentWithSource(context.Context, string, string, string, string, string, string, string, string, string, time.Time, ...*db.TodoRun) ([]string, error) {
	p.mu.Lock()
	p.linkCalls++
	p.mu.Unlock()
	return nil, nil
}

func TestLinkTodoAgentPartialStoreWithoutGetTodoStateRevision(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC()
	st := &partialLinkTodoNoGetTodoStore{
		Store: &memStore{},
		rows: []db.TodoRow{{
			ID:            "t_partial_link",
			Title:         "Partial store link",
			CreatedAt:     now,
			UpdatedAt:     now,
			StateRevision: 1,
		}},
	}
	e := newTodoEnv(t, st)
	if err := e.s.linkTodoAgent(ctx, "t_partial_link", "box", "s_partial", "Worker", "/code", "claude"); err != nil {
		t.Fatalf("linkTodoAgent with partial todoStore failed: %v", err)
	}
	st.mu.Lock()
	calls := st.linkCalls
	st.mu.Unlock()
	if calls != 1 {
		t.Fatalf("LinkTodoAgentWithSource calls = %d, want 1", calls)
	}
	got := todoNow(e.s, "t_partial_link")
	if !slices.ContainsFunc(got.Agents, func(a TodoAgent) bool {
		return a.MachineID == "box" && a.SessionID == "s_partial" && a.Active()
	}) {
		t.Fatalf("expected active agent s_partial linked on t_partial_link, got %+v", got.Agents)
	}
}
