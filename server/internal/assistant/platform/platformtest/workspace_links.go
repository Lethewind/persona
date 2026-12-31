package platformtest

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// WorkspaceLinks models the transactional workspace/agent contract without a node
// or Postgres. Hooks pause after commit, before a handler publishes the result.
type WorkspaceLinks struct {
	mu            sync.Mutex
	rows          []db.TodoRow
	spaces        map[string]db.TodoSpaceRow
	agents        []db.TodoAgentRow
	AfterCommit   func()
	AutoBefore    func()
	AutoCommitted chan struct{}
	Fail          error
}

func NewWorkspaceLinks() *WorkspaceLinks {
	now := time.Now().UTC()
	return &WorkspaceLinks{rows: []db.TodoRow{
		{ID: "task_a", Title: "Task A", CreatedAt: now, UpdatedAt: now},
		{ID: "task_b", Title: "Task B", CreatedAt: now, UpdatedAt: now}}, spaces: map[string]db.TodoSpaceRow{}}
}

func (st *WorkspaceLinks) ListTodos(context.Context) ([]db.TodoRow, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	return slices.Clone(st.rows), nil
}

func (st *WorkspaceLinks) ListAllTodoSpaces(context.Context) ([]db.TodoSpaceRow, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	var rows []db.TodoSpaceRow
	for _, row := range st.spaces {
		rows = append(rows, row)
	}
	return rows, nil
}

func (st *WorkspaceLinks) ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	return slices.Clone(st.agents), nil
}

func (*WorkspaceLinks) ListTodoThreads(context.Context) (map[string]db.TodoThread, error) {
	return nil, nil
}

func (*WorkspaceLinks) ListTodoSources(context.Context) (map[string]db.TodoSource, error) {
	return nil, nil
}

func (st *WorkspaceLinks) removeAgents(todo, key string) {
	st.agents = slices.DeleteFunc(st.agents, func(a db.TodoAgentRow) bool { return a.TodoID == todo && a.Source == "space" && a.Via == key })
}

func (st *WorkspaceLinks) LinkTodoSpace(_ context.Context, todo, mid, space string, at time.Time, _ db.KeptLinks) (string, error) {
	st.mu.Lock()
	if st.Fail != nil {
		err := st.Fail
		st.mu.Unlock()
		return "", err
	}
	key := db.TodoSpaceKey(mid, space)
	old := st.spaces[key].TodoID
	if old != todo {
		st.removeAgents(old, key)
	}
	st.spaces[key] = db.TodoSpaceRow{TodoID: todo, MachineID: mid, Space: space, LinkedAt: at}
	hook := st.AfterCommit
	st.AfterCommit = nil
	st.mu.Unlock()
	if hook != nil {
		hook()
	}
	return old, nil
}

func (st *WorkspaceLinks) UnlinkTodoSpace(_ context.Context, todo, mid, space string, _ db.KeptLinks) error {
	st.mu.Lock()
	if st.Fail != nil {
		err := st.Fail
		st.mu.Unlock()
		return err
	}
	key := db.TodoSpaceKey(mid, space)
	if st.spaces[key].TodoID != todo {
		st.mu.Unlock()
		return db.ErrTodoNotFound
	}
	delete(st.spaces, key)
	st.removeAgents(todo, key)
	hook := st.AfterCommit
	st.AfterCommit = nil
	st.mu.Unlock()
	if hook != nil {
		hook()
	}
	return nil
}

func (st *WorkspaceLinks) LinkTodoAgentWithSource(_ context.Context, todo, mid, sid, title, cwd, agent, startError, source, via string, at time.Time, _ ...*db.TodoRun) ([]string, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	for i := range st.agents {
		a := &st.agents[i]
		if a.MachineID == mid && a.SessionID == sid {
			a.ReleasedAt = &at
		}
	}
	st.agents = slices.DeleteFunc(st.agents, func(a db.TodoAgentRow) bool { return a.TodoID == todo && a.MachineID == mid && a.SessionID == sid })
	st.agents = append(st.agents, db.TodoAgentRow{TodoID: todo, MachineID: mid, SessionID: sid, Title: title, Cwd: cwd, Agent: agent, StartError: startError, Source: source, Via: via, LinkedAt: at})
	return nil, nil
}

func (st *WorkspaceLinks) AutoLinkUnlinkedTodoAgent(ctx context.Context, todo, mid, sid, title, cwd, agent, startError, source, via string, at time.Time, _ *db.TodoRun) (bool, []string, error) {
	if st.AutoBefore != nil {
		st.AutoBefore()
	}
	if st.AutoCommitted != nil {
		defer close(st.AutoCommitted)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, a := range st.agents {
		if a.MachineID == mid && a.SessionID == sid && (a.TodoID == todo || a.ReleasedAt == nil) {
			return false, nil, nil
		}
	}
	st.agents = append(st.agents, db.TodoAgentRow{TodoID: todo, MachineID: mid, SessionID: sid, Title: title, Cwd: cwd, Agent: agent, StartError: startError, Source: source, Via: via, LinkedAt: at})
	return true, nil, nil
}

func (*WorkspaceLinks) UpdateTodoAgentSnapshot(context.Context, string, string, string, string) error {
	return nil
}

func (st *WorkspaceLinks) DeleteTodo(_ context.Context, todo string) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.rows = slices.DeleteFunc(st.rows, func(row db.TodoRow) bool { return row.ID == todo })
	for key, row := range st.spaces {
		if row.TodoID == todo {
			delete(st.spaces, key)
		}
	}
	st.agents = slices.DeleteFunc(st.agents, func(row db.TodoAgentRow) bool { return row.TodoID == todo })
	return nil
}

func (st *WorkspaceLinks) RenameTodoSpace(_ context.Context, mid, old, newName string, _ db.KeptLinks) (bool, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	oldKey, newKey := db.TodoSpaceKey(mid, old), db.TodoSpaceKey(mid, newName)
	row, ok := st.spaces[oldKey]
	if !ok {
		return false, nil
	}
	delete(st.spaces, oldKey)
	if _, exists := st.spaces[newKey]; exists {
		st.removeAgents(row.TodoID, oldKey)
		return true, nil
	}
	row.Space = newName
	st.spaces[newKey] = row
	for i := range st.agents {
		if st.agents[i].Source == "space" && st.agents[i].Via == oldKey {
			st.agents[i].Via = newKey
		}
	}
	return false, nil
}
