package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/workspaceboard"
)

type memoryBoardStore struct {
	platformtest.MemStore
	mu        sync.Mutex
	snapshots map[string]db.WorkspaceSnapshotRow
}

func newMemoryBoardStore() *memoryBoardStore {
	return &memoryBoardStore{snapshots: map[string]db.WorkspaceSnapshotRow{}}
}

func (*memoryBoardStore) WorkspaceBoard(context.Context) (workspaceboard.State, error) {
	return workspaceboard.Default(), nil
}
func (*memoryBoardStore) SaveWorkspaceBoard(context.Context, int64, workspaceboard.State) (workspaceboard.State, error) {
	return workspaceboard.State{}, errors.New("catalog read mutated the board")
}
func (s *memoryBoardStore) ListWorkspaceSnapshots(context.Context) ([]db.WorkspaceSnapshotRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.WorkspaceSnapshotRow
	for _, row := range s.snapshots {
		row.Data = slices.Clone(row.Data)
		out = append(out, row)
	}
	return out, nil
}
func (s *memoryBoardStore) SaveWorkspaceSnapshot(_ context.Context, mid string, data json.RawMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.snapshots[mid] = db.WorkspaceSnapshotRow{MachineID: mid, Data: slices.Clone(data), UpdatedAt: time.Now()}
	return nil
}

type nodeFunc func(context.Context, string, json.RawMessage) (any, error)
type boardDevs struct {
	assistant.Devices
	nodes    map[string]nodeFunc
	rows     []devices.Summary
	sessions map[string][]proto.Session
}

func newBoardDevs() *boardDevs {
	return &boardDevs{Devices: grouptest.Inventory("laptop").Fleet(), nodes: map[string]nodeFunc{}, sessions: map[string][]proto.Session{}}
}
func (d *boardDevs) add(id string, fn nodeFunc) {
	d.rows = append(d.rows, devices.Summary{ID: id, Name: id, Online: true, Reachable: true})
	d.nodes[id] = fn
}
func (d *boardDevs) setOnline(id string, on bool) {
	for i := range d.rows {
		if d.rows[i].ID == id {
			d.rows[i].Online = on
			d.rows[i].Reachable = on
		}
	}
}
func (d *boardDevs) Has(id string) bool                          { return d.nodes[id] != nil }
func (d *boardDevs) List() []devices.Summary                     { return slices.Clone(d.rows) }
func (d *boardDevs) setSessions(id string, rows []proto.Session) { d.sessions[id] = rows }
func (d *boardDevs) SessionsWhere(id string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	var out []proto.Session
	for _, row := range d.sessions[id] {
		if keep(&row) {
			out = append(out, row)
		}
	}
	return out, d.Has(id)
}
func (d *boardDevs) CallNode(ctx context.Context, id, method string, raw json.RawMessage) (json.RawMessage, error) {
	fn := d.nodes[id]
	if fn == nil {
		return nil, devices.ErrNoMachine
	}
	out, err := fn(ctx, method, raw)
	if err != nil {
		return nil, err
	}
	return json.Marshal(out)
}
func newBoardService(st assistant.Store, d *boardDevs) *assistant.Service {
	return assistant.New(assistant.Options{Hub: grouptest.Inventory("laptop"), Devices: d, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}})
}
func catalogRequest(s *assistant.Service, path string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", path, nil)
	r.Header.Set(assistantwire.RoleHeader, "full")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}
func directoryNode(_ context.Context, method string, _ json.RawMessage) (any, error) {
	switch method {
	case "workspaces.list":
		return proto.WorkspacesResponse{Workspaces: []proto.Workspace{{ID: "empty", Source: "herdr", SourceID: "empty", Title: "Weather", Cwd: "/work/weather", Available: true}}}, nil
	case "fs.stat":
		return map[string]any{"stats": []map[string]string{{"path": "/work/weather", "kind": "dir"}}}, nil
	}
	return nil, errors.New("unexpected operation: " + method)
}
