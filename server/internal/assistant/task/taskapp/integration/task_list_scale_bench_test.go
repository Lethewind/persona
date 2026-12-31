package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

// scale2400Store simulates a production-scale manager database (~104 open + 2,308 closed todos)
// implementing assistant.Store, records.WindowStore, ColdHeaderVersion, TodoListSourceVersion,
// ListTodoStateChanges, ListTodoRepositories, and TodoRolePipelines while counting every store
// query for before/after comparison.
type scale2400Store struct {
	mu           sync.RWMutex
	settings     map[string]json.RawMessage
	seq          atomic.Int64
	todos        map[string]db.TodoRow
	allIDs       []string
	coldIDs      []string
	residentIDs  []string
	agents       []db.TodoAgentRow
	repos        map[string][]repository.TaskRepository
	pipelines    map[string]*db.TodoRolePipelineRow
	states       map[string]db.TodoStateRow
	stateVer     map[string]string
	stages       map[string]json.RawMessage
	coldVerCalls atomic.Int64
	coldVerEpoch atomic.Int64
	onStagesRead func()
	queries      struct {
		version      atomic.Int64
		historyPage  atomic.Int64
		listTodos    atomic.Int64
		briefWindow  atomic.Int64
		stagesByID   atomic.Int64
		stateChanges atomic.Int64
		repos        atomic.Int64
		pipelines    atomic.Int64
	}
}

func newScale2400Store(openCount, closedCount int, now time.Time) *scale2400Store {
	st := &scale2400Store{
		settings:  make(map[string]json.RawMessage),
		todos:     make(map[string]db.TodoRow, openCount+closedCount),
		repos:     make(map[string][]repository.TaskRepository, openCount/2),
		pipelines: make(map[string]*db.TodoRolePipelineRow, 4),
		states:    make(map[string]db.TodoStateRow, openCount+closedCount),
		stateVer:  make(map[string]string, openCount+closedCount),
		stages:    make(map[string]json.RawMessage, openCount+closedCount),
	}
	st.seq.Store(100)
	oldDone := now.Add(-30 * 24 * time.Hour)
	for i := range openCount {
		id := fmt.Sprintf("todo_open_%04d", i)
		created := now.Add(-time.Duration(i+1) * time.Hour)
		row := db.TodoRow{
			ID:            id,
			Title:         fmt.Sprintf("Investigate steady-state task latency #%d", i),
			Notes:         "Detailed open task notes for projection benchmark.",
			Origin:        "conv_main",
			CreatedAt:     created,
			UpdatedAt:     created,
			StateRevision: 1,
		}
		execState := "idle"
		if i == 0 {
			execState = "running"
			st.stages[id] = json.RawMessage(`{"stage":"execute","stage_kind":"code"}`)
			st.agents = append(st.agents, db.TodoAgentRow{
				TodoID:    id,
				MachineID: "mac",
				SessionID: "run_linked",
				Title:     "Linked worker",
				LinkedAt:  created,
			})
		}
		st.todos[id] = row
		st.allIDs = append(st.allIDs, id)
		st.residentIDs = append(st.residentIDs, id)
		st.states[id] = db.TodoStateRow{
			State: db.TodoStateRecord{
				Lifecycle:      "open",
				ExecutionState: execState,
			},
		}
		st.stateVer[id] = "1"
		if i%3 == 0 {
			st.repos[id] = []repository.TaskRepository{{
				RepoID: "repo_persona",
				SourceSnapshot: repository.SourceSnapshot{
					Identity: repository.Identity{CanonicalURL: "https://github.com/nwverse/persona", Path: "nwverse/persona"},
				},
			}}
		}
	}
	for i := range closedCount {
		id := fmt.Sprintf("todo_closed_%04d", i)
		created := oldDone.Add(-time.Duration(i+1) * time.Hour)
		doneAt := created.Add(30 * time.Minute)
		row := db.TodoRow{
			ID:            id,
			Title:         fmt.Sprintf("Completed historical task item #%d (issue #%d)", i, 10000+i),
			Notes:         "Historical task notes.",
			Origin:        "conv_main",
			CreatedAt:     created,
			UpdatedAt:     doneAt,
			DoneAt:        &doneAt,
			StateRevision: 2,
			Terminal: &db.TodoTerminalHeader{
				Lifecycle:      "closed",
				CloseReason:    "user_done",
				ExecutionState: "idle",
			},
		}
		st.todos[id] = row
		st.allIDs = append(st.allIDs, id)
		st.coldIDs = append(st.coldIDs, id)
		st.states[id] = db.TodoStateRow{
			State: db.TodoStateRecord{
				Lifecycle:      "closed",
				CloseReason:    "user_done",
				ExecutionState: "idle",
			},
		}
		st.stateVer[id] = "2"
		st.stages[id] = json.RawMessage(`{"stage":"done"}`)
	}
	slices.Sort(st.coldIDs)
	slices.Sort(st.residentIDs)
	return st
}

func (s *scale2400Store) Setting(_ context.Context, key string, out any) (bool, error) {
	s.mu.RLock()
	raw, ok := s.settings[key]
	s.mu.RUnlock()
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

func (s *scale2400Store) PutSetting(_ context.Context, key string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.settings[key] = raw
	s.mu.Unlock()
	return nil
}

func (s *scale2400Store) PutPlacement(context.Context, db.PlacementRow) error       { return nil }
func (s *scale2400Store) PutModelRouting(context.Context, db.ModelRoutingRow) error { return nil }
func (s *scale2400Store) CreateTaskPlan(context.Context, db.TaskPlanRow) error      { return nil }
func (s *scale2400Store) TaskPlan(context.Context, string) (*db.TaskPlanRow, error) {
	return nil, db.ErrTaskPlanNotFound
}
func (s *scale2400Store) TaskPlansByID(context.Context, []string) ([]db.TaskPlanRow, error) {
	return nil, nil
}
func (s *scale2400Store) TaskPlans(context.Context, string) ([]db.TaskPlanRow, error) {
	return nil, nil
}
func (s *scale2400Store) UpdateTaskPlan(context.Context, string, string, string, json.RawMessage, time.Time) (bool, error) {
	return false, nil
}
func (s *scale2400Store) AppendFeed(context.Context, db.FeedRow) error { return nil }
func (s *scale2400Store) Feed(context.Context, string, time.Time, int) ([]db.FeedRow, error) {
	return nil, nil
}
func (s *scale2400Store) FeedItem(context.Context, string) (*db.FeedRow, error) { return nil, nil }
func (s *scale2400Store) MarkFeedSent(context.Context, string, string, time.Time, json.RawMessage) ([]db.FeedRow, error) {
	return nil, nil
}
func (s *scale2400Store) FeedByRef(context.Context, string, []string, int) ([]db.FeedRow, error) {
	return nil, nil
}

func (s *scale2400Store) resetCounts() {
	s.queries.version.Store(0)
	s.queries.historyPage.Store(0)
	s.queries.listTodos.Store(0)
	s.queries.briefWindow.Store(0)
	s.queries.stagesByID.Store(0)
	s.queries.stateChanges.Store(0)
	s.queries.repos.Store(0)
	s.queries.pipelines.Store(0)
	s.coldVerCalls.Store(0)
}

func (s *scale2400Store) totalHeavyQueries() int64 {
	return s.queries.historyPage.Load() +
		s.queries.listTodos.Load() +
		s.queries.briefWindow.Load() +
		s.queries.stagesByID.Load() +
		s.queries.stateChanges.Load() +
		s.queries.repos.Load() +
		s.queries.pipelines.Load()
}

func (s *scale2400Store) TodoListSourceVersion(context.Context) (string, error) {
	s.queries.version.Add(1)
	return strconv.FormatInt(s.seq.Load(), 10), nil
}

func (s *scale2400Store) ColdHeaderVersion(_ context.Context, resident []string) (string, error) {
	s.coldVerCalls.Add(1)
	s.mu.RLock()
	defer s.mu.RUnlock()
	return fmt.Sprintf("cold:%d:%d:%d", len(s.coldIDs), len(resident), s.coldVerEpoch.Load()), nil
}

func (s *scale2400Store) ListTodos(ctx context.Context) ([]db.TodoRow, error) {
	s.queries.listTodos.Add(1)
	s.mu.RLock()
	defer s.mu.RUnlock()
	selected := db.SelectedTodoIDs(ctx)
	if selected != nil {
		out := make([]db.TodoRow, 0, len(selected))
		for _, id := range selected {
			if row, ok := s.todos[id]; ok {
				out = append(out, row)
			}
		}
		return out, nil
	}
	out := make([]db.TodoRow, 0, len(s.todos))
	for _, row := range s.todos {
		out = append(out, row)
	}
	return out, nil
}

func (s *scale2400Store) ListAllTodoSpaces(context.Context) ([]db.TodoSpaceRow, error) {
	return nil, nil
}
func (s *scale2400Store) ListAllTodoAgents(ctx context.Context) ([]db.TodoAgentRow, error) {
	selected := db.SelectedTodoIDs(ctx)
	if selected == nil {
		return slices.Clone(s.agents), nil
	}
	want := make(map[string]struct{}, len(selected))
	for _, id := range selected {
		want[id] = struct{}{}
	}
	var out []db.TodoAgentRow
	for _, a := range s.agents {
		if _, ok := want[a.TodoID]; ok {
			out = append(out, a)
		}
	}
	return out, nil
}
func (s *scale2400Store) ListTodoThreads(context.Context) (map[string]db.TodoThread, error) {
	return map[string]db.TodoThread{}, nil
}
func (s *scale2400Store) ListTodoSources(context.Context) (map[string]db.TodoSource, error) {
	return map[string]db.TodoSource{}, nil
}
func (s *scale2400Store) ListTodoSupervision(context.Context) ([]db.TodoSupervisionRow, error) {
	return nil, nil
}
func (s *scale2400Store) ResidentTodoIDs(context.Context, time.Time) ([]string, error) {
	return slices.Clone(s.residentIDs), nil
}
func (s *scale2400Store) TodoGroup(_ context.Context, id string) ([]string, error) {
	return []string{id}, nil
}
func (s *scale2400Store) TodoHistoryPage(_ context.Context, after string, resident []string, limit int) ([]string, error) {
	s.queries.historyPage.Add(1)
	excluded := make(map[string]struct{}, len(resident))
	for _, id := range resident {
		excluded[id] = struct{}{}
	}
	start, found := slices.BinarySearch(s.coldIDs, after)
	if found {
		start++
	}
	out := make([]string, 0, min(limit, len(s.coldIDs)-start))
	for i := start; i < len(s.coldIDs) && len(out) < limit; i++ {
		id := s.coldIDs[i]
		if _, skip := excluded[id]; !skip {
			out = append(out, id)
		}
	}
	return out, nil
}
func (s *scale2400Store) ColdTodoCount(_ context.Context, resident []string) (int, error) {
	excluded := make(map[string]struct{}, len(resident))
	for _, id := range resident {
		excluded[id] = struct{}{}
	}
	n := 0
	for _, id := range s.coldIDs {
		if _, skip := excluded[id]; !skip {
			n++
		}
	}
	return n, nil
}
func (s *scale2400Store) VisitColdTodos(context.Context, time.Time, []string, func(string, int64, time.Time, time.Time, bool)) error {
	return nil
}
func (s *scale2400Store) TodoSessionHolders(context.Context, string, string) ([]string, error) {
	return nil, nil
}
func (s *scale2400Store) VisitTodoSessionDirs(context.Context, []string, func(string, string, string, string)) error {
	return nil
}
func (s *scale2400Store) LatestClosedTodo(context.Context, string, string) (string, error) {
	return "", nil
}
func (s *scale2400Store) TodoDetailsByID(_ context.Context, ids []string) ([]db.TodoDetail, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]db.TodoDetail, 0, len(ids))
	for _, id := range ids {
		if row, ok := s.todos[id]; ok {
			out = append(out, db.TodoDetail{ID: id, Notes: row.Notes})
		}
	}
	return out, nil
}
func (s *scale2400Store) TaskBriefWindow(context.Context, time.Time) ([]db.TaskBriefRow, map[string]db.TaskBriefHeader, []db.TaskBriefTodoRow, error) {
	s.queries.briefWindow.Add(1)
	return nil, map[string]db.TaskBriefHeader{}, nil, nil
}
func (s *scale2400Store) TaskBriefsByID(context.Context, []string) ([]db.TaskBriefRow, error) {
	return nil, nil
}
func (s *scale2400Store) TodoStagesByID(_ context.Context, ids []string, out any) error {
	s.queries.stagesByID.Add(1)
	s.mu.RLock()
	hook := s.onStagesRead
	s.mu.RUnlock()
	if hook != nil {
		hook()
	}
	m := make(map[string]json.RawMessage, len(ids))
	for _, id := range ids {
		if raw, ok := s.stages[id]; ok {
			m[id] = raw
		}
	}
	encoded, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return json.Unmarshal(encoded, out)
}
func (s *scale2400Store) PutTodoStage(context.Context, string, any, map[string]any) error { return nil }
func (s *scale2400Store) ListTodoStates(_ context.Context, ids []string) (map[string]db.TodoStateRow, error) {
	s.queries.stateChanges.Add(1)
	out := make(map[string]db.TodoStateRow, len(ids))
	for _, id := range ids {
		if row, ok := s.states[id]; ok {
			out[id] = row
		}
	}
	return out, nil
}
func (s *scale2400Store) ListTodoStateChanges(_ context.Context, ids []string, known map[string]string) (map[string]db.TodoStateRow, map[string]string, error) {
	s.queries.stateChanges.Add(1)
	changed := make(map[string]db.TodoStateRow)
	versions := make(map[string]string, len(ids))
	for _, id := range ids {
		ver, ok := s.stateVer[id]
		if !ok {
			continue
		}
		versions[id] = ver
		if known[id] != ver {
			changed[id] = s.states[id]
		}
	}
	return changed, versions, nil
}
func (s *scale2400Store) ListTodoRepositories(_ context.Context, ids []string) (map[string][]repository.TaskRepository, error) {
	s.queries.repos.Add(1)
	out := make(map[string][]repository.TaskRepository)
	for _, id := range ids {
		if rows, ok := s.repos[id]; ok {
			out[id] = slices.Clone(rows)
		}
	}
	return out, nil
}
func (s *scale2400Store) TodoRolePipeline(_ context.Context, id string) (*db.TodoRolePipelineRow, error) {
	if row, ok := s.pipelines[id]; ok {
		return row, nil
	}
	return nil, db.ErrTodoRolePipelineNotFound
}
func (s *scale2400Store) TodoRolePipelines(_ context.Context, ids []string) ([]*db.TodoRolePipelineRow, error) {
	s.queries.pipelines.Add(1)
	var out []*db.TodoRolePipelineRow
	for _, id := range ids {
		if row, ok := s.pipelines[id]; ok {
			out = append(out, row)
		}
	}
	return out, nil
}
func (s *scale2400Store) PutTodoRolePipeline(context.Context, string, json.RawMessage, int64, time.Time) (*db.TodoRolePipelineRow, error) {
	return nil, nil
}
func (s *scale2400Store) DeleteTodoRolePipeline(context.Context, string) error { return nil }

// Write-side stubs satisfying assistant's internal todoStore interface for read/projection benchmarks.
func (s *scale2400Store) CreateTodo(context.Context, db.TodoRow) error { return nil }
func (s *scale2400Store) UpdateTodo(context.Context, string, *string, *string, *bool, time.Time) (*db.TodoRow, error) {
	return nil, nil
}
func (s *scale2400Store) EditTodo(context.Context, string, db.TodoEdit, time.Time) (*db.TodoRow, error) {
	return nil, nil
}
func (s *scale2400Store) SeeTodo(context.Context, string, *time.Time) (*db.TodoRow, error) {
	return nil, nil
}
func (s *scale2400Store) AutoSeeTodo(context.Context, string, time.Time, *time.Time, time.Time) (*db.TodoRow, bool, error) {
	return nil, false, nil
}
func (s *scale2400Store) RestoreTodo(context.Context, string, time.Time) (*db.TodoRow, error) {
	return nil, nil
}
func (s *scale2400Store) SetTodoSomeday(context.Context, string, *time.Time) (*db.TodoRow, error) {
	return nil, nil
}
func (s *scale2400Store) ClaimTodoReminder(context.Context, string, time.Time, time.Time) (bool, error) {
	return false, nil
}
func (s *scale2400Store) RetitleTodo(context.Context, string, string, string, time.Time) (*db.TodoRow, bool, error) {
	return nil, false, nil
}
func (s *scale2400Store) FailTodo(context.Context, string, string, time.Time, ...*db.TodoRun) (*db.TodoRow, error) {
	return nil, nil
}
func (s *scale2400Store) AutoDoneTodo(context.Context, string, string, time.Time, time.Time, func() error, ...*db.TodoRun) (*db.TodoRow, bool, error) {
	return nil, false, nil
}
func (s *scale2400Store) RetryTodo(context.Context, string, time.Time, ...time.Time) (*db.TodoRow, *db.TodoRun, error) {
	return nil, nil, nil
}
func (s *scale2400Store) DeleteTodo(context.Context, string) error { return nil }
func (s *scale2400Store) LinkTodoSpace(context.Context, string, string, string, time.Time, db.KeptLinks) (string, error) {
	return "", nil
}
func (s *scale2400Store) UnlinkTodoSpace(context.Context, string, string, string, db.KeptLinks) error {
	return nil
}
func (s *scale2400Store) RenameTodoSpace(context.Context, string, string, string, db.KeptLinks) (bool, error) {
	return false, nil
}
func (s *scale2400Store) LinkTodoAgentWithSource(context.Context, string, string, string, string, string, string, string, string, string, time.Time, ...*db.TodoRun) ([]string, error) {
	return nil, nil
}
func (s *scale2400Store) LinkTodoAgentOfDoneTask(context.Context, string, string, string, string, string, string, string, string, string, time.Time, ...*db.TodoRun) ([]string, error) {
	return nil, nil
}
func (s *scale2400Store) AutoLinkUnlinkedTodoAgent(context.Context, string, string, string, string, string, string, string, string, string, time.Time, *db.TodoRun) (bool, []string, error) {
	return false, nil, nil
}
func (s *scale2400Store) UnlinkTodoAgent(context.Context, string, string, string) error { return nil }
func (s *scale2400Store) UpdateTodoAgentSnapshot(context.Context, string, string, string, string) error {
	return nil
}
func (s *scale2400Store) ListTodoDecisions(context.Context, string, bool) ([]db.TodoDecisionRow, error) {
	return nil, nil
}
func (s *scale2400Store) InsertTodoDecision(context.Context, db.TodoDecisionRow) (bool, error) {
	return false, nil
}
func (s *scale2400Store) CommitTodoAnswer(context.Context, string, []db.TodoDecisionRow, map[string]any, time.Time) (*db.TodoRow, []db.TodoDecisionRow, error) {
	return nil, nil, nil
}
func (s *scale2400Store) SetTodoDecisionSupersedes(context.Context, string, string, string, time.Time) (*db.TodoDecisionRow, time.Time, error) {
	return nil, time.Time{}, nil
}
func (s *scale2400Store) ReportConcern(context.Context, db.TodoDecisionRow, string) (*db.TodoRow, bool, error) {
	return nil, false, nil
}
func (s *scale2400Store) SetTodoThread(context.Context, string, db.TodoThread, time.Time) error {
	return nil
}
func (s *scale2400Store) ClearTodoThread(context.Context, string, time.Time) (bool, error) {
	return false, nil
}
func (s *scale2400Store) SetTodoExternalRun(context.Context, string, w.TodoExternalRun, time.Time) (*db.TodoRow, error) {
	return nil, nil
}
func (s *scale2400Store) CompareAndSetTodoExternalRun(context.Context, string, db.TodoExternalRunReview, time.Time, *db.TodoExternalRunFollowUp) (*db.TodoRow, error) {
	return nil, nil
}
func (s *scale2400Store) GetTodo(_ context.Context, id string) (*db.TodoRow, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	row, ok := s.todos[id]
	if !ok {
		return nil, db.ErrTodoNotFound
	}
	return &row, nil
}
func (s *scale2400Store) ClearTodoExternalRun(context.Context, string, time.Time) (*db.TodoRow, error) {
	return nil, nil
}
func (s *scale2400Store) SetTodoSource(context.Context, string, db.TodoSource) error { return nil }
func (s *scale2400Store) StopTodoSourceReport(context.Context, string, time.Time) (bool, error) {
	return false, nil
}
func (s *scale2400Store) PlanTodoSourceReport(context.Context, string, string, time.Time, bool, *time.Time) (bool, error) {
	return false, nil
}
func (s *scale2400Store) ClaimTodoSourceReport(context.Context, string, time.Time, int) (int, string, bool, bool, error) {
	return 0, "", false, false, nil
}
func (s *scale2400Store) ReleaseTodoSourceReport(context.Context, string) error { return nil }
func (s *scale2400Store) ClearTodoSourcePlan(context.Context, string) (bool, error) {
	return false, nil
}

var (
	_ assistant.Store     = (*scale2400Store)(nil)
	_ records.WindowStore = (*scale2400Store)(nil)
)

type scale2400Devices struct {
	*devices.Devices
	mu          sync.RWMutex
	sessions    map[string][]proto.Session
	connectedAt time.Time
}

func newScale2400Devices(now time.Time) *scale2400Devices {
	return &scale2400Devices{
		Devices:     devices.New(devices.Options{}),
		sessions:    map[string][]proto.Session{},
		connectedAt: now.Add(-time.Hour),
	}
}

func (d *scale2400Devices) setSessions(machine string, rows []proto.Session) {
	d.mu.Lock()
	d.sessions[machine] = append([]proto.Session(nil), rows...)
	d.mu.Unlock()
}

func (d *scale2400Devices) Has(id string) bool           { return id == "mac" }
func (d *scale2400Devices) Canonical(id string) string   { return id }
func (d *scale2400Devices) ConnectedNodeIDs() []string   { return []string{"mac"} }
func (d *scale2400Devices) ConnectedAt(string) time.Time { return d.connectedAt }
func (d *scale2400Devices) Summary(id string) (devices.Summary, bool) {
	if id != "mac" {
		return devices.Summary{}, false
	}
	return devices.Summary{ID: "mac", Name: "Mac", Online: true, Reachable: true}, true
}
func (d *scale2400Devices) List() []devices.Summary {
	return []devices.Summary{{ID: "mac", Name: "Mac", Online: true, Reachable: true}}
}
func (d *scale2400Devices) Shown(id string) (devices.Shown, bool) {
	return devices.Shown{Listed: id == "mac"}, id == "mac"
}
func (d *scale2400Devices) Sessions(id string) ([]proto.Session, bool) {
	if id != "mac" {
		return nil, false
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	return append([]proto.Session(nil), d.sessions[id]...), true
}
func (d *scale2400Devices) AppendSessions(dst []proto.Session, id string) ([]proto.Session, bool) {
	rows, ok := d.Sessions(id)
	if !ok {
		return dst, false
	}
	return append(dst, rows...), true
}
func (d *scale2400Devices) SessionsWhere(id string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	if id != "mac" {
		return nil, false
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	var out []proto.Session
	for i := range d.sessions[id] {
		if keep(&d.sessions[id][i]) {
			out = append(out, d.sessions[id][i])
		}
	}
	return out, true
}
func (d *scale2400Devices) Session(id, sid string) (proto.Session, bool) {
	rows, ok := d.Sessions(id)
	return sessionIn(rows, ok, sid)
}

func newScale2400Service(tb testing.TB) (*assistant.Service, *scale2400Store, *scale2400Devices) {
	tb.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	st := newScale2400Store(104, 2308, now)
	// Enable collaboration_roles feature so projectionPipelines exercises TodoRolePipelines as in production.
	on := true
	var cfg assistant.Settings
	cfg.Features.Try("collaboration_roles", &on)
	_ = st.PutSetting(ctx, "assistant", cfg)
	_ = st.PutSetting(ctx, db.ModulesSettingKey, assistant.ModuleSwitch{Enabled: []string{w.TaskWorkspaceModule}})

	devs := newScale2400Devices(now)
	initial := []proto.Session{{
		SessionID:  "run_linked",
		Title:      "Linked worker",
		State:      proto.StateWorking,
		Status:     proto.StatusWorking,
		StateSince: now.Add(-time.Minute),
		UpdatedAt:  now,
		Activity:   "running tests",
	}}
	devs.setSessions("mac", initial)

	svc := newService(assistant.Options{
		Hub:        cardsNode{},
		Store:      func() assistant.Store { return st },
		Devices:    devs,
		ModulesOff: assistant.ReadModuleSwitch(ctx, st, func(string, ...any) {}),
		Logf:       func(string, ...any) {},
	})
	tb.Cleanup(svc.Close)

	// Load todos and seed RunTracker with the initial working session before benchmarks/tests start.
	cold := doScaleReq(svc, "/api/v1/tasks", "")
	if cold.Code != http.StatusOK {
		tb.Fatalf("initial /api/v1/tasks = %d %s", cold.Code, cold.Body)
	}
	var list struct {
		Counts struct {
			Open   int `json:"open"`
			Closed int `json:"closed"`
		} `json:"counts"`
	}
	if err := json.Unmarshal(cold.Body.Bytes(), &list); err != nil {
		tb.Fatal(err)
	}
	if list.Counts.Open != 104 || list.Counts.Closed != 2308 {
		tb.Fatalf("counts = %+v, want open=104 closed=2308", list.Counts)
	}
	svc.SessionsChanged(ctx, w.DeviceSessions{MachineID: "mac", Sessions: initial})
	svc.ViewSettle()
	return svc, st, devs
}

func doScaleReq(svc http.Handler, target, inm string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.Header.Set(w.RoleHeader, "full")
	if inm != "" {
		req.Header.Set("If-None-Match", inm)
	}
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	return rec
}

func BenchmarkScale2400_Tasks304_Steady(b *testing.B) {
	svc, st, _ := newScale2400Service(b)
	cold := doScaleReq(svc, "/api/v1/tasks", "")
	if cold.Code != http.StatusOK {
		b.Fatalf("cold = %d %s", cold.Code, cold.Body)
	}
	etag := cold.Header().Get("ETag")
	st.resetCounts()
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		res := doScaleReq(svc, "/api/v1/tasks", etag)
		if res.Code != http.StatusNotModified {
			b.Fatalf("status = %d, want 304", res.Code)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(st.totalHeavyQueries())/float64(b.N), "heavy_q/op")
}

// BenchmarkScale2400_Tasks304_DuringSettleWindow reproduces the production settle-window bug:
// a linked run transitions (arming the 1s Settle window via SessionsChanged), one fresh
// GET /api/v1/tasks builds and returns 200 with the new ETag, and subsequent conditional GETs
// arrive before Settle finishes.
func BenchmarkScale2400_Tasks304_DuringSettleWindow(b *testing.B) {
	svc, st, devs := newScale2400Service(b)
	if cold := doScaleReq(svc, "/api/v1/tasks", ""); cold.Code != http.StatusOK {
		b.Fatalf("cold = %d", cold.Code)
	}
	now := time.Now().UTC()
	asking := []proto.Session{{
		SessionID:           "run_linked",
		Title:               "Linked worker",
		State:               proto.StateNeedsYou,
		Status:              proto.StatusBlocked,
		PendingInteractions: 1,
		Asks:                "Approve plan?",
		StateSince:          now,
		UpdatedAt:           now,
	}}
	devs.setSessions("mac", asking)
	svc.SessionsChanged(context.Background(), w.DeviceSessions{MachineID: "mac", Sessions: asking})

	fresh := doScaleReq(svc, "/api/v1/tasks", "")
	if fresh.Code != http.StatusOK {
		b.Fatalf("fresh = %d", fresh.Code)
	}
	etag := fresh.Header().Get("ETag")
	st.resetCounts()
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		res := doScaleReq(svc, "/api/v1/tasks", etag)
		if res.Code != http.StatusNotModified {
			b.Fatalf("status = %d, want 304", res.Code)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(st.totalHeavyQueries())/float64(b.N), "heavy_q/op")
}

// BenchmarkScale2400_Tasks304_ConcurrentWith200Build runs concurrent conditional 304 GETs on /api/v1/tasks
// alongside continuous 200 list builds on /api/v1/todos (varying closed_limit so each 200 exercises a full
// list.build without mutating task state), verifying 304 stays fast and non-blocking under concurrent load.
func BenchmarkScale2400_Tasks304_ConcurrentWith200Build(b *testing.B) {
	svc, _, _ := newScale2400Service(b)
	cold := doScaleReq(svc, "/api/v1/tasks", "")
	if cold.Code != http.StatusOK {
		b.Fatalf("cold = %d", cold.Code)
	}
	etag := cold.Header().Get("ETag")
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
				res := doScaleReq(svc, fmt.Sprintf("/api/v1/todos?closed_limit=%d", 50+(i%50)), "")
				if res.Code != http.StatusOK {
					return
				}
			}
		}
	}()
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			res := doScaleReq(svc, "/api/v1/tasks", etag)
			if res.Code != http.StatusNotModified {
				b.Errorf("status = %d, want 304", res.Code)
				return
			}
		}
	})
	b.StopTimer()
	close(stop)
	<-done
}

func BenchmarkScale2400_Tasks200_Build(b *testing.B) {
	svc, st, _ := newScale2400Service(b)
	if cold := doScaleReq(svc, "/api/v1/tasks", ""); cold.Code != http.StatusOK {
		b.Fatalf("warm = %d", cold.Code)
	}
	st.resetCounts()
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		st.seq.Add(1)
		res := doScaleReq(svc, "/api/v1/tasks", "")
		if res.Code != http.StatusOK {
			b.Fatalf("status = %d", res.Code)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(st.totalHeavyQueries())/float64(b.N), "heavy_q/op")
}

func BenchmarkScale2400_Todos200_BoundedListBuild(b *testing.B) {
	svc, st, _ := newScale2400Service(b)
	if cold := doScaleReq(svc, "/api/v1/todos?closed_limit=50", ""); cold.Code != http.StatusOK {
		b.Fatalf("warm = %d", cold.Code)
	}
	st.resetCounts()
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		st.seq.Add(1)
		res := doScaleReq(svc, "/api/v1/todos?closed_limit=50", "")
		if res.Code != http.StatusOK {
			b.Fatalf("status = %d", res.Code)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(st.totalHeavyQueries())/float64(b.N), "heavy_q/op")
}

func BenchmarkScale2400_WorkspaceBoard200_Build(b *testing.B) {
	if !slices.ContainsFunc(kernel.Builtin(), func(m modapi.Module) bool { return m.Info().ID == w.TaskWorkspaceModule }) {
		b.Skip("task-workspace module is not compiled into this build")
	}
	svc, st, _ := newScale2400Service(b)
	target := modapi.TaskWorkspacePath + "/board"
	if cold := doScaleReq(svc, target, ""); cold.Code != http.StatusOK {
		b.Fatalf("warm board = %d %s", cold.Code, cold.Body)
	}
	st.resetCounts()
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		st.seq.Add(1)
		res := doScaleReq(svc, target, "")
		if res.Code != http.StatusOK {
			b.Fatalf("board status = %d %s", res.Code, res.Body)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(st.totalHeavyQueries())/float64(b.N), "heavy_q/op")
}
