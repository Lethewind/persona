package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

const directionTreePath = "/api/v1/assistant/directions/tree"
const conversationTreePath = directionTreePath + "?conversation_homes=1"

type directionTreeStore struct {
	*platformtest.MemStore
	directionTodoWrites
	todos       []db.TodoRow
	agents      []db.TodoAgentRow
	supervision []db.TodoSupervisionRow
}

func newDirectionTreeStore(t *testing.T, settings assistant.Settings) *directionTreeStore {
	t.Helper()
	store := &directionTreeStore{MemStore: &platformtest.MemStore{}}
	if err := store.PutSetting(t.Context(), "assistant", settings); err != nil {
		t.Fatal(err)
	}
	return store
}

func (s *directionTreeStore) ListTodos(context.Context) ([]db.TodoRow, error) { return s.todos, nil }
func (s *directionTreeStore) ListAllTodoSpaces(context.Context) ([]db.TodoSpaceRow, error) {
	return nil, nil
}
func (s *directionTreeStore) ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error) {
	return s.agents, nil
}
func (s *directionTreeStore) ListTodoSupervision(context.Context) ([]db.TodoSupervisionRow, error) {
	return s.supervision, nil
}
func (s *directionTreeStore) ListTodoThreads(context.Context) (map[string]db.TodoThread, error) {
	return nil, nil
}
func (s *directionTreeStore) ListTodoSources(context.Context) (map[string]db.TodoSource, error) {
	return nil, nil
}

func newDirectionTreeService(t *testing.T, store *directionTreeStore, h assistant.Hub) *assistant.Service {
	t.Helper()
	return assistant.New(assistant.Options{
		ID: "assistant", Hub: h, Store: func() assistant.Store { return store }, Modules: []modapi.Module{},
	})
}

type directionTreeHub struct {
	*hub
	rowsByMachine map[string][]proto.Session
	deviceLists   atomic.Int64
}

func (h *directionTreeHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	switch call.Method {
	case assistant.DeviceSessionsList:
		return json.Marshal(map[string][]proto.Session{"sessions": h.rowsByMachine[call.Device]})
	case assistant.DeviceDevicesList:
		h.deviceLists.Add(1)
	}
	return h.hub.DeviceCall(ctx, call)
}

type directionTreeNode struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Secretary bool   `json:"secretary"`
	Counts    struct {
		Planned int `json:"planned"`
	} `json:"counts"`
	Tasks []struct {
		ID     string `json:"id"`
		Agents []struct {
			SessionID string `json:"session_id"`
		} `json:"agents"`
	} `json:"tasks"`
}

func (n directionTreeNode) taskIDs() []string {
	ids := make([]string, 0, len(n.Tasks))
	for _, task := range n.Tasks {
		ids = append(ids, task.ID)
	}
	return ids
}

func directionTreeGET[T any](t *testing.T, svc *assistant.Service, path string) T {
	t.Helper()
	w := httptest.NewRecorder()
	svc.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
	var out T
	if err := json.Unmarshal(w.Body.Bytes(), &out); w.Code != http.StatusOK || err != nil {
		t.Fatalf("GET %s: %d %s (%v)", path, w.Code, w.Body, err)
	}
	return out
}

func TestDirectionTreePlacesTasksWithTheirLiveConversation(t *testing.T) {
	for _, mode := range []struct {
		name string
		v2   bool
	}{{"legacy task projection", false}, {"current task projection", true}} {
		t.Run(mode.name, func(t *testing.T) {
			store := newDirectionTreeStore(t, assistant.Settings{
				MachineID: "box", MainMachineID: "box", Main: "main", Leaders: []string{"pinned"}, TodosV2: &mode.v2,
			})
			now := time.Now().UTC()
			endedAt := now.Add(-time.Hour)
			if err := store.PutSetting(t.Context(), "assistant.directions", map[string]any{
				"ended": map[string]any{"machine_id": "box", "by": "user", "at": endedAt.Add(-time.Hour), "ended_at": endedAt},
			}); err != nil {
				t.Fatal(err)
			}
			// The node can still list these rows while the assistant's archive and deletion records take effect.
			store.SetRaw("assistant.archived", []byte(`{"archived":{"machine_id":"box","by":"user","at":"2025-01-01T12:00:00Z"}}`))
			store.SetRaw(db.ConversationDeletionsKey, []byte(`{"[\"box\",\"deleted\"]":{"machine_id":"box","session_id":"deleted","at":"2025-01-01T12:00:00Z"}}`))
			for _, row := range []struct{ id, conversation, origin, direction string }{
				{"linked", "garden", "painting", ""},
				{"legacy", "", "painting", ""},
				{"pinned-work", "garden", "", "pinned"},
				{"ended-work", "ended", "ended", "ended"},
				{"main-work", "main", "", ""},
				{"archive-work", "archived", "", ""},
				{"deleted-work", "deleted", "", ""},
				{"missing-work", "missing", "", ""},
				{"agent-work", "agent-only", "", ""},
				{"manual-work", "", "", ""},
			} {
				store.todos = append(store.todos, db.TodoRow{
					ID: row.id, Title: "Sort the supplies", ConversationID: row.conversation, Origin: row.origin,
					DirectionID: row.direction, CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: now,
				})
			}
			store.supervision = []db.TodoSupervisionRow{
				{TodoID: "linked", Supervisor: "main"},
				{TodoID: "pinned-work", Supervisor: "pinned"},
				{TodoID: "ended-work", Supervisor: "main"},
			}
			h := &hub{rows: []proto.Session{
				{SessionID: "main", Assistant: true, Title: "Main"},
				{SessionID: "pinned", Assistant: true, Title: "Reading list"},
				{SessionID: "ended", Assistant: true, Title: "Old plans"},
				{SessionID: "garden", Assistant: true, Title: "Garden ideas"},
				{SessionID: "painting", Assistant: true, Title: "Painting classes"},
				{SessionID: "agent-only", Title: "Standalone Agent"},
				{SessionID: "archived", Assistant: true, Title: "Old garden ideas"},
				{SessionID: "deleted", Assistant: true, Title: "Old art supplies"},
			}}
			svc := newDirectionTreeService(t, store, h)
			legacy := directionTreeGET[struct {
				Directions    []directionTreeNode `json:"directions"`
				Conversations json.RawMessage     `json:"conversations"`
			}](t, svc, directionTreePath)
			if legacy.Conversations != nil || len(legacy.Directions) != 2 {
				t.Fatalf("legacy tree changed shape: %+v", legacy)
			}
			fallback := []string{"agent-work", "archive-work", "deleted-work", "ended-work", "main-work", "manual-work", "missing-work"}
			legacyFallback := slices.Sorted(slices.Values(append(slices.Clone(fallback), "legacy", "linked")))
			sec := legacy.Directions[1]
			if got := slices.Sorted(slices.Values(sec.taskIDs())); !sec.Secretary || !slices.Equal(got, legacyFallback) || sec.Counts.Planned != len(got) {
				t.Fatalf("legacy secretary tasks: got %v, want %v (%+v)", got, legacyFallback, sec)
			}

			tree := directionTreeGET[struct {
				Directions    []directionTreeNode `json:"directions"`
				Conversations []directionTreeNode `json:"conversations"`
			}](t, svc, conversationTreePath)
			if len(tree.Directions) != 2 || len(tree.Conversations) != 2 {
				t.Fatalf("modern tree groups: %+v", tree)
			}
			if pinned := tree.Directions[0]; pinned.ID != "pinned" || !slices.Equal(pinned.taskIDs(), []string{"pinned-work"}) {
				t.Fatalf("pinned direction: %+v", pinned)
			}
			sec = tree.Directions[1]
			if got := slices.Sorted(slices.Values(sec.taskIDs())); !sec.Secretary || !slices.Equal(got, fallback) {
				t.Fatalf("modern secretary tasks: got %v, want %v", got, fallback)
			}
			for i, want := range []struct{ id, name, task string }{
				{"garden", "Garden ideas", "linked"}, {"painting", "Painting classes", "legacy"},
			} {
				got := tree.Conversations[i]
				if got.ID != want.id || got.Name != want.name || !slices.Equal(got.taskIDs(), []string{want.task}) || got.Counts.Planned != 1 {
					t.Fatalf("conversation %d: %+v, want %+v", i, got, want)
				}
			}
			item := directionTreeGET[struct {
				Todo struct {
					Supervision struct {
						Supervisor string `json:"supervisor"`
					} `json:"supervision"`
				} `json:"todo"`
			}](t, svc, "/api/v1/todos/linked")
			if got := item.Todo.Supervision.Supervisor; got != "main" {
				t.Fatalf("display placement changed supervision: %q", got)
			}
		})
	}
}

func TestDirectionTreeUsesRecordedConversationHostWithoutDeviceProbe(t *testing.T) {
	store := newDirectionTreeStore(t, assistant.Settings{MachineID: "box", MainMachineID: "box", Main: "main"})
	store.SetRaw("assistant.origins", []byte(`{"chat-herbs":{"machine_id":"remote","origin":"user","by":"start"}}`))
	now := time.Now().UTC()
	store.todos = []db.TodoRow{{ID: "herbs", Title: "Compare herbs for shade", ConversationID: "chat-herbs", CreatedAt: now, UpdatedAt: now}}
	h := &directionTreeHub{hub: &hub{}, rowsByMachine: map[string][]proto.Session{
		"box":    {{SessionID: "main", Assistant: true}},
		"remote": {{SessionID: "chat-herbs", Assistant: true, Title: "Kitchen garden"}},
	}}
	tree := directionTreeGET[struct {
		Conversations []directionTreeNode `json:"conversations"`
	}](t, newDirectionTreeService(t, store, h), conversationTreePath)
	if len(tree.Conversations) != 1 || tree.Conversations[0].ID != "chat-herbs" ||
		!slices.Equal(tree.Conversations[0].taskIDs(), []string{"herbs"}) {
		t.Fatalf("recorded conversation host was not used: %+v", tree.Conversations)
	}
	if got := h.deviceLists.Load(); got != 0 {
		t.Fatalf("tree performed %d remote device discovery calls", got)
	}

	emptyStore := newDirectionTreeStore(t, assistant.Settings{MachineID: "box", Main: "main"})
	empty := directionTreeGET[map[string]json.RawMessage](t, newDirectionTreeService(t, emptyStore, h), conversationTreePath)
	if empty["conversations"] != nil {
		t.Fatalf("empty conversations must be omitted: %s", empty["conversations"])
	}
}

// directionTodoWrites satisfies the todo store seam without allowing this fixture to mutate its seeded rows.
type directionTodoWrites interface {
	CreateTodo(context.Context, db.TodoRow) error
	UpdateTodo(context.Context, string, *string, *string, *bool, time.Time) (*db.TodoRow, error)
	EditTodo(context.Context, string, db.TodoEdit, time.Time) (*db.TodoRow, error)
	SeeTodo(context.Context, string, *time.Time) (*db.TodoRow, error)
	AutoSeeTodo(context.Context, string, time.Time, *time.Time, time.Time) (*db.TodoRow, bool, error)
	RestoreTodo(context.Context, string, time.Time) (*db.TodoRow, error)
	SetTodoSomeday(context.Context, string, *time.Time) (*db.TodoRow, error)
	ClaimTodoReminder(context.Context, string, time.Time, time.Time) (bool, error)
	RetitleTodo(context.Context, string, string, string, time.Time) (*db.TodoRow, bool, error)
	FailTodo(context.Context, string, string, time.Time, ...*db.TodoRun) (*db.TodoRow, error)
	AutoDoneTodo(context.Context, string, string, time.Time, time.Time, func() error, ...*db.TodoRun) (*db.TodoRow, bool, error)
	RetryTodo(context.Context, string, time.Time, ...time.Time) (*db.TodoRow, *db.TodoRun, error)
	DeleteTodo(context.Context, string) error
	LinkTodoSpace(context.Context, string, string, string, time.Time, db.KeptLinks) (string, error)
	UnlinkTodoSpace(context.Context, string, string, string, db.KeptLinks) error
	RenameTodoSpace(context.Context, string, string, string, db.KeptLinks) (bool, error)
	LinkTodoAgentWithSource(context.Context, string, string, string, string, string, string, string, string, string, time.Time, ...*db.TodoRun) ([]string, error)
	LinkTodoAgentOfDoneTask(context.Context, string, string, string, string, string, string, string, string, string, time.Time, ...*db.TodoRun) ([]string, error)
	AutoLinkUnlinkedTodoAgent(context.Context, string, string, string, string, string, string, string, string, string, time.Time, *db.TodoRun) (bool, []string, error)
	UnlinkTodoAgent(context.Context, string, string, string) error
	UpdateTodoAgentSnapshot(context.Context, string, string, string, string) error
	ListTodoDecisions(context.Context, string, bool) ([]db.TodoDecisionRow, error)
	InsertTodoDecision(context.Context, db.TodoDecisionRow) (bool, error)
	CommitTodoAnswer(context.Context, string, []db.TodoDecisionRow, map[string]any, time.Time) (*db.TodoRow, []db.TodoDecisionRow, error)
	SetTodoDecisionSupersedes(context.Context, string, string, string, time.Time) (*db.TodoDecisionRow, error)
	ReportConcern(context.Context, db.TodoDecisionRow, string) (*db.TodoRow, bool, error)
	SetTodoThread(context.Context, string, db.TodoThread, time.Time) error
	ClearTodoThread(context.Context, string, time.Time) (bool, error)
	SetTodoExternalRun(context.Context, string, assistantwire.TodoExternalRun, time.Time) (*db.TodoRow, error)
	CompareAndSetTodoExternalRun(context.Context, string, db.TodoExternalRunReview, time.Time, *db.TodoExternalRunFollowUp) (*db.TodoRow, error)
	GetTodo(context.Context, string) (*db.TodoRow, error)
	ClearTodoExternalRun(context.Context, string, time.Time) (*db.TodoRow, error)
	SetTodoSource(context.Context, string, db.TodoSource) error
	StopTodoSourceReport(context.Context, string, time.Time) (bool, error)
	PlanTodoSourceReport(context.Context, string, string, time.Time, bool, *time.Time) (bool, error)
	ClaimTodoSourceReport(context.Context, string, time.Time, int) (int, string, bool, bool, error)
	ReleaseTodoSourceReport(context.Context, string) error
	ClearTodoSourcePlan(context.Context, string) (bool, error)
	PutTodoSupervision(context.Context, db.TodoSupervisionRow) error
	ReviewTodo(context.Context, string, string, bool, time.Time, *db.TodoSupervisionRow, *db.FeedRow, db.TodoReviewGuard, func() error) (*db.TodoRow, bool, error)
	LinkTodoReviewer(context.Context, string, string, string, string, string, string, string, time.Time) error
}
