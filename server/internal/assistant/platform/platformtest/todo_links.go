package platformtest

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// LinkRows models the revisions committed by a link transaction independently
// of the in-memory book. Only a move of the last worker stops a running task.
type LinkRows struct {
	mu         sync.Mutex
	todos      map[string]db.TodoRow
	agents     []db.TodoAgentRow
	runningIDs map[string]bool
}

func NewLinkRows(agents []db.TodoAgentRow, rows ...db.TodoRow) *LinkRows {
	m := &LinkRows{
		todos:      make(map[string]db.TodoRow, len(rows)),
		runningIDs: make(map[string]bool), agents: slices.Clone(agents),
	}
	for _, a := range agents {
		m.runningIDs[a.TodoID] = true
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

func (m *LinkRows) ListTodos(context.Context) ([]db.TodoRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]db.TodoRow, 0, len(m.todos))
	for _, r := range m.todos {
		out = append(out, cloneLinkTodoRow(r))
	}
	return out, nil
}

func (m *LinkRows) ListAllTodoSpaces(context.Context) ([]db.TodoSpaceRow, error) {
	return nil, nil
}

func (m *LinkRows) ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.agents), nil
}

func (m *LinkRows) ListTodoThreads(context.Context) (map[string]db.TodoThread, error) {
	return map[string]db.TodoThread{}, nil
}

func (m *LinkRows) ListTodoSources(context.Context) (map[string]db.TodoSource, error) {
	return map[string]db.TodoSource{}, nil
}

func (m *LinkRows) ListTodoDecisions(context.Context, string, bool) ([]db.TodoDecisionRow, error) {
	return nil, nil
}

func (m *LinkRows) CreateTodo(_ context.Context, r db.TodoRow) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.todos[r.ID] = cloneLinkTodoRow(r)
	return nil
}

func (m *LinkRows) GetTodo(_ context.Context, id string) (*db.TodoRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.todos[id]
	if !ok {
		return nil, db.ErrTodoNotFound
	}
	cp := cloneLinkTodoRow(r)
	return &cp, nil
}

func (m *LinkRows) EditTodo(_ context.Context, id string, e db.TodoEdit, updatedAt time.Time) (*db.TodoRow, error) {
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

func (m *LinkRows) hasActiveAgentLocked(todoID string) bool {
	for _, a := range m.agents {
		if a.TodoID == todoID && a.ReleasedAt == nil && a.DismissedAt == nil && a.StartError == "" {
			return true
		}
	}
	return false
}

func (m *LinkRows) linkLocked(todoID, mid, sid, title, cwd, agent, startError, source, via string, linkedAt time.Time, allowDone, recoverStartFailed bool) ([]string, error) {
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

func (m *LinkRows) LinkTodoAgentWithSource(_ context.Context, todoID, mid, sid, title, cwd, agent, startError, source, via string, linkedAt time.Time, _ ...*db.TodoRun) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.linkLocked(todoID, mid, sid, title, cwd, agent, startError, source, via, linkedAt, false, false)
}

func (m *LinkRows) LinkTodoAgentOfDoneTask(_ context.Context, todoID, mid, sid, title, cwd, agent, startError, source, via string, linkedAt time.Time, _ ...*db.TodoRun) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.linkLocked(todoID, mid, sid, title, cwd, agent, startError, source, via, linkedAt, true, false)
}

func (m *LinkRows) AutoLinkUnlinkedTodoAgent(_ context.Context, todoID, mid, sid, title, cwd, agent, startError, source, via string, linkedAt time.Time, _ *db.TodoRun) (bool, []string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	released, err := m.linkLocked(todoID, mid, sid, title, cwd, agent, startError, source, via, linkedAt, false, false)
	return err == nil, released, err
}

func (m *LinkRows) AutoLinkUnlinkedTodoAgentOfDoneTask(_ context.Context, todoID, mid, sid, title, cwd, agent, startError, source, via string, linkedAt time.Time, _ *db.TodoRun) (bool, []string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	released, err := m.linkLocked(todoID, mid, sid, title, cwd, agent, startError, source, via, linkedAt, true, startError == "")
	return err == nil, released, err
}

func (m *LinkRows) UpdateTodoAgentSnapshot(context.Context, string, string, string, string) error {
	return nil
}

// PlanLinkRows provides individual reads and plan settlement but no inventory.
type PlanLinkRows struct {
	mu    sync.Mutex
	todos map[string]db.TodoRow
}

func (p *PlanLinkRows) Seed(a, b db.TodoRow) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.todos = map[string]db.TodoRow{a.ID: a, b.ID: b}
}

func (p *PlanLinkRows) FailTodoForPlanTask(context.Context, string, string, time.Time, string, int, string, ...*db.TodoRun) (*db.TodoRow, error) {
	return nil, errors.New("unused in link test")
}

func (p *PlanLinkRows) LinkTodoAgentForPlanTask(_ context.Context, todoID, _, _, _, _, _, _, _, _ string, _ bool, linkedAt time.Time, _ string, _ int, _ string, _ ...*db.TodoRun) ([]string, error) {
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

func (p *PlanLinkRows) GetTodo(_ context.Context, id string) (*db.TodoRow, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	row, ok := p.todos[id]
	if !ok {
		return nil, db.ErrTodoNotFound
	}
	cp := cloneLinkTodoRow(row)
	return &cp, nil
}
