package integration_test

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// stallStore is an in-memory assistant.Store plus the root todoStore/supervisionStore surfaces.
// Its method signatures mirror server/internal/assistant/todos.go's unexported todoStore exactly
// so the Service loads seeded rows instead of falling back to an empty in-memory task map.
type stallStore struct {
	*platformtest.MemStore

	mu          sync.Mutex
	todos       []db.TodoRow
	agents      []db.TodoAgentRow
	supervision []db.TodoSupervisionRow
}

func newStallStore() *stallStore {
	return &stallStore{MemStore: &platformtest.MemStore{}}
}

func (s *stallStore) ListTodos(context.Context) ([]db.TodoRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]db.TodoRow(nil), s.todos...), nil
}
func (s *stallStore) ListAllTodoSpaces(context.Context) ([]db.TodoSpaceRow, error) {
	return nil, nil
}
func (s *stallStore) ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]db.TodoAgentRow(nil), s.agents...), nil
}
func (s *stallStore) ListTodoSupervision(context.Context) ([]db.TodoSupervisionRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]db.TodoSupervisionRow(nil), s.supervision...), nil
}
func (s *stallStore) ListTodoDecisions(context.Context, string, bool) ([]db.TodoDecisionRow, error) {
	return nil, nil
}
func (s *stallStore) InsertTodoDecision(context.Context, db.TodoDecisionRow) (bool, error) {
	return false, nil
}
func (s *stallStore) PutTodoSupervision(context.Context, db.TodoSupervisionRow) error { return nil }
func (s *stallStore) ReviewTodo(context.Context, string, string, bool, time.Time, *db.TodoSupervisionRow, *db.FeedRow, db.TodoReviewGuard, func() error) (*db.TodoRow, bool, error) {
	return nil, false, nil
}
func (s *stallStore) LinkTodoReviewer(context.Context, string, string, string, string, string, string, string, time.Time) error {
	return nil
}
func (s *stallStore) CreateTodo(context.Context, db.TodoRow) error { return nil }
func (s *stallStore) UpdateTodo(context.Context, string, *string, *string, *bool, time.Time) (*db.TodoRow, error) {
	return nil, nil
}
func (s *stallStore) EditTodo(context.Context, string, db.TodoEdit, time.Time) (*db.TodoRow, error) {
	return nil, nil
}
func (s *stallStore) SeeTodo(context.Context, string, *time.Time) (*db.TodoRow, error) {
	return nil, nil
}
func (s *stallStore) AutoSeeTodo(context.Context, string, time.Time, *time.Time, time.Time) (*db.TodoRow, bool, error) {
	return nil, false, nil
}
func (s *stallStore) RestoreTodo(context.Context, string, time.Time) (*db.TodoRow, error) {
	return nil, nil
}
func (s *stallStore) SetTodoSomeday(context.Context, string, *time.Time) (*db.TodoRow, error) {
	return nil, nil
}
func (s *stallStore) ClaimTodoReminder(context.Context, string, time.Time, time.Time) (bool, error) {
	return false, nil
}
func (s *stallStore) RetitleTodo(context.Context, string, string, string, time.Time) (*db.TodoRow, bool, error) {
	return nil, false, nil
}
func (s *stallStore) FailTodo(context.Context, string, string, time.Time, ...*db.TodoRun) (*db.TodoRow, error) {
	return nil, nil
}
func (s *stallStore) AutoDoneTodo(context.Context, string, string, time.Time, time.Time, func() error, ...*db.TodoRun) (*db.TodoRow, bool, error) {
	return nil, false, nil
}
func (s *stallStore) RetryTodo(context.Context, string, time.Time, ...time.Time) (*db.TodoRow, *db.TodoRun, error) {
	return nil, nil, nil
}
func (s *stallStore) DeleteTodo(context.Context, string) error { return nil }
func (s *stallStore) LinkTodoSpace(context.Context, string, string, string, time.Time, db.KeptLinks) (string, error) {
	return "", nil
}
func (s *stallStore) UnlinkTodoSpace(context.Context, string, string, string, db.KeptLinks) error {
	return nil
}
func (s *stallStore) RenameTodoSpace(context.Context, string, string, string, db.KeptLinks) (bool, error) {
	return false, nil
}
func (s *stallStore) LinkTodoAgentWithSource(context.Context, string, string, string, string, string, string, string, string, string, time.Time, ...*db.TodoRun) ([]string, error) {
	return nil, nil
}
func (s *stallStore) LinkTodoAgentOfDoneTask(context.Context, string, string, string, string, string, string, string, string, string, time.Time, ...*db.TodoRun) ([]string, error) {
	return nil, nil
}
func (s *stallStore) AutoLinkUnlinkedTodoAgent(context.Context, string, string, string, string, string, string, string, string, string, time.Time, *db.TodoRun) (bool, []string, error) {
	return false, nil, nil
}
func (s *stallStore) UnlinkTodoAgent(context.Context, string, string, string) error { return nil }
func (s *stallStore) UpdateTodoAgentSnapshot(context.Context, string, string, string, string) error {
	return nil
}
func (s *stallStore) CommitTodoAnswer(context.Context, string, []db.TodoDecisionRow, map[string]any, time.Time) (*db.TodoRow, []db.TodoDecisionRow, error) {
	return nil, nil, nil
}
func (s *stallStore) SetTodoDecisionSupersedes(context.Context, string, string, string, time.Time) (*db.TodoDecisionRow, error) {
	return nil, nil
}
func (s *stallStore) ReportConcern(context.Context, db.TodoDecisionRow, string) (*db.TodoRow, bool, error) {
	return nil, false, nil
}
func (s *stallStore) ListTodoThreads(context.Context) (map[string]db.TodoThread, error) {
	return map[string]db.TodoThread{}, nil
}
func (s *stallStore) SetTodoThread(context.Context, string, db.TodoThread, time.Time) error {
	return nil
}
func (s *stallStore) ClearTodoThread(context.Context, string, time.Time) (bool, error) {
	return false, nil
}
func (s *stallStore) SetTodoExternalRun(context.Context, string, assistantwire.TodoExternalRun, time.Time) (*db.TodoRow, error) {
	return nil, nil
}
func (s *stallStore) CompareAndSetTodoExternalRun(context.Context, string, db.TodoExternalRunReview, time.Time, *db.TodoExternalRunFollowUp) (*db.TodoRow, error) {
	return nil, nil
}
func (s *stallStore) GetTodo(context.Context, string) (*db.TodoRow, error) { return nil, nil }
func (s *stallStore) ClearTodoExternalRun(context.Context, string, time.Time) (*db.TodoRow, error) {
	return nil, nil
}
func (s *stallStore) ListTodoSources(context.Context) (map[string]db.TodoSource, error) {
	return map[string]db.TodoSource{}, nil
}
func (s *stallStore) SetTodoSource(context.Context, string, db.TodoSource) error { return nil }
func (s *stallStore) StopTodoSourceReport(context.Context, string, time.Time) (bool, error) {
	return false, nil
}
func (s *stallStore) PlanTodoSourceReport(context.Context, string, string, time.Time, bool, *time.Time) (bool, error) {
	return false, nil
}
func (s *stallStore) ClaimTodoSourceReport(context.Context, string, time.Time, int) (int, string, bool, bool, error) {
	return 0, "", false, false, nil
}
func (s *stallStore) ReleaseTodoSourceReport(context.Context, string) error     { return nil }
func (s *stallStore) ClearTodoSourcePlan(context.Context, string) (bool, error) { return false, nil }
