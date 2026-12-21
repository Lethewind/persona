package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/larkhost"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	grantWritableChoice = "Authorize writable execution on server"
	grantResearchChoice = "Continue read-only investigation"
	grantDeferChoice    = "Defer until next cycle"
	grantAltWritable    = "Authorize writable hotfix on server"
)

type larkGrantTodoWritesStub interface {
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
	LinkTodoAgentOfDoneTask(context.Context, string, string, string, string, string, string, string, string, string, time.Time, ...*db.TodoRun) ([]string, error)
	AutoLinkUnlinkedTodoAgent(context.Context, string, string, string, string, string, string, string, string, string, time.Time, *db.TodoRun) (bool, []string, error)
	CommitTodoAnswer(context.Context, string, []db.TodoDecisionRow, map[string]any, time.Time) (*db.TodoRow, []db.TodoDecisionRow, error)
	SetTodoDecisionSupersedes(context.Context, string, string, string, time.Time) (*db.TodoDecisionRow, error)
	ReportConcern(context.Context, db.TodoDecisionRow, string) (*db.TodoRow, bool, error)
	SetTodoThread(context.Context, string, db.TodoThread, time.Time) error
	ClearTodoThread(context.Context, string, time.Time) (bool, error)
	SetTodoExternalRun(context.Context, string, w.TodoExternalRun, time.Time) (*db.TodoRow, error)
	CompareAndSetTodoExternalRun(context.Context, string, db.TodoExternalRunReview, time.Time, *db.TodoExternalRunFollowUp) (*db.TodoRow, error)
	ClearTodoExternalRun(context.Context, string, time.Time) (*db.TodoRow, error)
	SetTodoSource(context.Context, string, db.TodoSource) error
	StopTodoSourceReport(context.Context, string, time.Time) (bool, error)
	PlanTodoSourceReport(context.Context, string, string, time.Time, bool, *time.Time) (bool, error)
	ClaimTodoSourceReport(context.Context, string, time.Time, int) (int, string, bool, bool, error)
	ReleaseTodoSourceReport(context.Context, string) error
	ClearTodoSourcePlan(context.Context, string) (bool, error)
	ReviewTodo(context.Context, string, string, bool, time.Time, *db.TodoSupervisionRow, *db.FeedRow, db.TodoReviewGuard, func() error) (*db.TodoRow, bool, error)
	LinkTodoReviewer(context.Context, string, string, string, string, string, string, string, time.Time) error
}

type larkGrantStore struct {
	*platformtest.MemStore
	larkGrantTodoWritesStub

	mu        sync.Mutex
	todos     map[string]db.TodoRow
	agents    []db.TodoAgentRow
	decisions []db.TodoDecisionRow
	sups      map[string]db.TodoSupervisionRow
	plans     map[string]db.TaskPlanRow
	handoffs  map[string]db.TodoContextHandoffRow
	feed      []db.FeedRow
}

func newLarkGrantStore() *larkGrantStore {
	return &larkGrantStore{
		MemStore: &platformtest.MemStore{},
		todos:    map[string]db.TodoRow{},
		sups:     map[string]db.TodoSupervisionRow{},
		plans:    map[string]db.TaskPlanRow{},
		handoffs: map[string]db.TodoContextHandoffRow{},
	}
}

func (s *larkGrantStore) ListTodos(context.Context) ([]db.TodoRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]db.TodoRow, 0, len(s.todos))
	for _, row := range s.todos {
		out = append(out, row)
	}
	return out, nil
}

func (s *larkGrantStore) GetTodo(_ context.Context, id string) (*db.TodoRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.todos[id]
	if !ok {
		return nil, db.ErrTodoNotFound
	}
	return &row, nil
}

func (s *larkGrantStore) CreateTodo(_ context.Context, row db.TodoRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.todos[row.ID] = row
	return nil
}

func (s *larkGrantStore) UpdateTodo(_ context.Context, id string, title, notes *string, done *bool, updatedAt time.Time) (*db.TodoRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.todos[id]
	if !ok {
		return nil, db.ErrTodoNotFound
	}
	if title != nil {
		row.Title = *title
	}
	if notes != nil {
		row.Notes = *notes
	}
	if done != nil {
		if *done {
			row.DoneAt = &updatedAt
		} else {
			row.DoneAt = nil
		}
	}
	row.UpdatedAt = updatedAt
	s.todos[id] = row
	cp := row
	return &cp, nil
}

func (s *larkGrantStore) EditTodo(_ context.Context, id string, e db.TodoEdit, updatedAt time.Time) (*db.TodoRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.todos[id]
	if !ok {
		return nil, db.ErrTodoNotFound
	}
	if e.Title != nil {
		row.Title = *e.Title
	}
	if e.Notes != nil {
		row.Notes = *e.Notes
	}
	if e.DueAt != nil {
		due := *e.DueAt
		row.DueAt = &due
	}
	row.UpdatedAt = updatedAt
	s.todos[id] = row
	cp := row
	return &cp, nil
}

func (s *larkGrantStore) UnlinkTodoAgent(_ context.Context, todoID, machineID, sessionID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	for i := range s.agents {
		if s.agents[i].TodoID == todoID && s.agents[i].MachineID == machineID && s.agents[i].SessionID == sessionID {
			s.agents[i].ReleasedAt = &now
		}
	}
	return nil
}

func (s *larkGrantStore) ListAllTodoSpaces(context.Context) ([]db.TodoSpaceRow, error) {
	return nil, nil
}

func (s *larkGrantStore) ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.agents), nil
}

func (s *larkGrantStore) LinkTodoAgentWithSource(_ context.Context, todoID, machineID, sessionID, title, cwd, agent, startError, source, via string, linkedAt time.Time, _ ...*db.TodoRun) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.agents = append(s.agents, db.TodoAgentRow{
		TodoID: todoID, MachineID: machineID, SessionID: sessionID,
		Title: title, Cwd: cwd, Agent: agent, StartError: startError,
		Source: source, Via: via, LinkedAt: linkedAt,
	})
	return nil, nil
}

func (s *larkGrantStore) UpdateTodoAgentSnapshot(_ context.Context, machineID, sessionID, title, startError string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.agents {
		if s.agents[i].MachineID == machineID && s.agents[i].SessionID == sessionID {
			s.agents[i].Title = title
			s.agents[i].StartError = startError
		}
	}
	return nil
}

func (s *larkGrantStore) ListTodoThreads(context.Context) (map[string]db.TodoThread, error) {
	return map[string]db.TodoThread{}, nil
}

func (s *larkGrantStore) ListTodoSources(context.Context) (map[string]db.TodoSource, error) {
	return map[string]db.TodoSource{}, nil
}

func (s *larkGrantStore) ListTodoDecisions(_ context.Context, todoID string, all bool) ([]db.TodoDecisionRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.TodoDecisionRow
	for _, row := range s.decisions {
		if row.TodoID != todoID {
			continue
		}
		if !all && row.SupersededBy != "" {
			continue
		}
		out = append(out, row)
	}
	return out, nil
}

func (s *larkGrantStore) InsertTodoDecision(_ context.Context, row db.TodoDecisionRow) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, existing := range s.decisions {
		if existing.ID == row.ID {
			return false, nil
		}
	}
	s.decisions = append(s.decisions, row)
	return true, nil
}

func (s *larkGrantStore) ListTodoSupervision(context.Context) ([]db.TodoSupervisionRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]db.TodoSupervisionRow, 0, len(s.sups))
	for _, row := range s.sups {
		out = append(out, row)
	}
	return out, nil
}

func (s *larkGrantStore) PutTodoSupervision(_ context.Context, row db.TodoSupervisionRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sups[row.TodoID] = row
	return nil
}

func (s *larkGrantStore) CreateTaskPlan(_ context.Context, p db.TaskPlanRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.plans[p.ID] = p
	return nil
}

func (s *larkGrantStore) TaskPlan(_ context.Context, id string) (*db.TaskPlanRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.plans[id]
	if !ok {
		return nil, db.ErrTaskPlanNotFound
	}
	return &p, nil
}

func (s *larkGrantStore) TaskPlansByID(_ context.Context, ids []string) ([]db.TaskPlanRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.TaskPlanRow
	for _, id := range ids {
		if p, ok := s.plans[id]; ok {
			out = append(out, p)
		}
	}
	return out, nil
}

func (s *larkGrantStore) TaskPlans(_ context.Context, conversation string) ([]db.TaskPlanRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.TaskPlanRow
	for _, p := range s.plans {
		if p.Conversation == conversation {
			out = append(out, p)
		}
	}
	return out, nil
}

func (s *larkGrantStore) TaskPlansMadeSince(_ context.Context, since time.Time) ([]db.TaskPlanRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.TaskPlanRow
	for _, p := range s.plans {
		if !p.CreatedAt.Before(since) {
			out = append(out, p)
		}
	}
	return out, nil
}

func (s *larkGrantStore) CreateTodoContextHandoff(_ context.Context, r db.TodoContextHandoffRow) (*db.TodoContextHandoffRow, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, existing := range s.handoffs {
		if existing.TodoID == r.TodoID && existing.OperationID == r.OperationID && r.OperationID != "" {
			cp := existing
			return &cp, false, nil
		}
	}
	s.handoffs[r.ID] = r
	cp := r
	return &cp, true, nil
}

func (s *larkGrantStore) UpdateTodoContextHandoffDelivery(_ context.Context, id, targetMachine, targetSession, targetAgent, status, deliveryError string, at time.Time) (*db.TodoContextHandoffRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.handoffs[id]
	if !ok {
		return nil, db.ErrTodoNotFound
	}
	r.TargetMachine, r.TargetSession, r.TargetAgent = targetMachine, targetSession, targetAgent
	r.DeliveryStatus, r.DeliveryError, r.UpdatedAt = status, deliveryError, at
	s.handoffs[id] = r
	cp := r
	return &cp, nil
}

func (s *larkGrantStore) GetTodoContextHandoff(_ context.Context, id string) (*db.TodoContextHandoffRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.handoffs[id]
	if !ok {
		return nil, nil
	}
	cp := r
	return &cp, nil
}

func (s *larkGrantStore) GetTodoContextHandoffByOperation(_ context.Context, todoID, operationID string) (*db.TodoContextHandoffRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.handoffs {
		if r.TodoID == todoID && r.OperationID == operationID {
			cp := r
			return &cp, nil
		}
	}
	return nil, nil
}

func (s *larkGrantStore) ListTodoContextHandoffs(_ context.Context, todoID string) ([]db.TodoContextHandoffRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.TodoContextHandoffRow
	for _, r := range s.handoffs {
		if r.TodoID == todoID {
			out = append(out, r)
		}
	}
	return out, nil
}

func (s *larkGrantStore) UpdateTaskPlan(_ context.Context, id, from, to string, tasks json.RawMessage, at time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.plans[id]
	if !ok || p.State != from {
		return false, nil
	}
	p.State = to
	p.Tasks = slices.Clone(tasks)
	p.UpdatedAt = at
	s.plans[id] = p
	return true, nil
}

func (s *larkGrantStore) AppendFeed(_ context.Context, f db.FeedRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.feed = append(s.feed, f)
	return nil
}

func (s *larkGrantStore) Feed(_ context.Context, conversation string, _ time.Time, _ int) ([]db.FeedRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.FeedRow
	for _, row := range s.feed {
		if row.Conversation == conversation {
			out = append(out, row)
		}
	}
	return out, nil
}

func (s *larkGrantStore) FeedItem(_ context.Context, id string) (*db.FeedRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.feed {
		if s.feed[i].ID == id {
			cp := s.feed[i]
			return &cp, nil
		}
	}
	return nil, nil
}

func (s *larkGrantStore) MarkFeedSent(context.Context, string, string, time.Time, json.RawMessage) ([]db.FeedRow, error) {
	return nil, nil
}

func (s *larkGrantStore) FeedByRef(context.Context, string, []string, int) ([]db.FeedRow, error) {
	return nil, nil
}

type larkGrantStart struct {
	machine string
	params  map[string]any
}

type larkGrantHub struct {
	mu       sync.Mutex
	sessions map[string][]proto.Session
	posts    []string
	starts   []larkGrantStart
	nextCard int
	nextSess int
}

func newLarkGrantHub() *larkGrantHub {
	now := time.Now().UTC()
	return &larkGrantHub{
		sessions: map[string][]proto.Session{
			"box": {
				{
					SessionID:      "agent01",
					MachineID:      "box",
					Cwd:            "/code/app",
					Agent:          "codex",
					Launcher:       "codex",
					PermissionMode: "plan",
					Status:         proto.StatusIdle,
					State:          proto.StateIdle,
					UpdatedAt:      now,
				},
			},
			"server": {
				{
					SessionID: "m1",
					MachineID: "server",
					Assistant: true,
					Status:    proto.StatusIdle,
					State:     proto.StateIdle,
					UpdatedAt: now,
				},
			},
		},
	}
}

func (*larkGrantHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{
		Owner:     "owner",
		Locale:    "en",
		Assistant: w.Placement{MachineID: "server", Machines: []string{"server"}},
	}, nil
}

func (h *larkGrantHub) DeviceCall(_ context.Context, call w.DeviceCall) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if call.Device == w.DeviceAll && call.Method == w.DeviceDevicesList {
		return json.Marshal(map[string]any{
			"devices": []w.Device{
				{ID: "box", Name: "Box", Online: true, Reachable: true},
				{ID: "server", Name: "Server", Online: true, Reachable: true},
			},
			"complete": true,
		})
	}
	if call.Device == w.DeviceAll && call.Method == w.DeviceInteractionsList {
		return json.RawMessage(`{"interactions":[]}`), nil
	}
	var args map[string]any
	_ = json.Unmarshal(call.Params, &args)
	switch call.Method {
	case w.DeviceSessionsList:
		return json.Marshal(map[string]any{"sessions": slices.Clone(h.sessions[call.Device])})
	case w.DeviceSessionGet:
		sid, _ := args["session_id"].(string)
		for _, sess := range h.sessions[call.Device] {
			if sess.SessionID == sid {
				return json.Marshal(map[string]any{"session": sess, "ok": true})
			}
		}
		return json.RawMessage(`{"ok":false}`), nil
	case w.DeviceSessionItems:
		return json.Marshal(map[string]any{
			"items": []proto.Item{
				{Seq: 1, Role: "user", Kind: proto.KindText, Text: "Investigate and prepare the fix."},
			},
		})
	case w.DeviceLaunchersList:
		return json.Marshal(map[string]any{
			"launchers": []proto.Launcher{
				{Name: "claude", Agent: "claude"},
				{Name: "codex", Agent: "codex"},
			},
		})
	case w.DeviceLaunchersProbe:
		name, _ := args["name"].(string)
		return json.Marshal(map[string]any{"detail": proto.LauncherDetail{Agent: name}})
	case "fs.stat":
		rawPaths, _ := args["paths"].([]any)
		stats := make([]map[string]string, 0, len(rawPaths))
		for _, p := range rawPaths {
			if s, ok := p.(string); ok {
				stats = append(stats, map[string]string{"path": s, "kind": "dir"})
			}
		}
		return json.Marshal(map[string]any{"stats": stats})
	case w.DeviceSessionStart:
		h.nextSess++
		sid := fmt.Sprintf("cont_%d", h.nextSess)
		cwd, _ := args["cwd"].(string)
		agent, _ := args["agent"].(string)
		if agent == "" {
			agent = "codex"
		}
		perm, _ := args["permission_mode"].(string)
		sess := proto.Session{
			SessionID:      sid,
			MachineID:      call.Device,
			Cwd:            cwd,
			Agent:          agent,
			Launcher:       agent,
			PermissionMode: perm,
			Status:         proto.StatusWorking,
			State:          proto.StateWorking,
			UpdatedAt:      time.Now().UTC(),
		}
		h.sessions[call.Device] = append(h.sessions[call.Device], sess)
		h.starts = append(h.starts, larkGrantStart{machine: call.Device, params: args})
		return json.Marshal(map[string]any{"session": sess})
	case w.DeviceSessionSend, w.DeviceSessionSendOnce, w.DeviceSessionRename, w.DeviceSessionRenameTabIfCurrent:
		return json.RawMessage(`{"ok":true}`), nil
	default:
		return json.RawMessage(`{}`), nil
	}
}

func (h *larkGrantHub) AppCall(_ context.Context, call w.AppCall) (json.RawMessage, error) {
	if call.AppID == w.AppFeishu {
		switch call.Method {
		case w.FeishuStatusGet:
			return json.Marshal(w.FeishuStatus{
				Ready:    true,
				Enabled:  true,
				Owner:    "ou_owner",
				PairedAt: time.Unix(100, 0),
				Features: w.FeishuFeatures{Main: true, Reports: true, Cards: true, Agents: true},
			})
		case w.FeishuPost:
			h.mu.Lock()
			h.nextCard++
			mid := fmt.Sprintf("om_card_%d", h.nextCard)
			h.posts = append(h.posts, mid)
			h.mu.Unlock()
			return json.Marshal(map[string]any{"message_id": mid})
		case w.FeishuUpdateCard, w.FeishuText:
			return json.RawMessage(`{"ok":true}`), nil
		}
	}
	return json.RawMessage(`{}`), nil
}

func (*larkGrantHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (*larkGrantHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}
func (*larkGrantHub) Broadcast(context.Context, assistant.Broadcast) {}
func (*larkGrantHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}
func (*larkGrantHub) InboxChanged(context.Context, w.InboxChanged) {}
func (*larkGrantHub) Tell(string, any) error                       { return nil }

func (h *larkGrantHub) recordedStarts() []larkGrantStart {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.starts)
}

func (h *larkGrantHub) latestCardID() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.posts) == 0 {
		return ""
	}
	return h.posts[len(h.posts)-1]
}

type larkGrantEnv struct {
	t      *testing.T
	svc    *assistant.Service
	store  *larkGrantStore
	hub    *larkGrantHub
	todoID string
}

type decisionSeed struct {
	recommend  string
	whyOwner   string
	reversible bool
	deadline   string
	options    []map[string]any
}

func newLarkGrantEnv(t *testing.T, seed decisionSeed) (*larkGrantEnv, string, string) {
	t.Helper()
	if !larkhost.InBuild(moduleswitch.Set{}) {
		t.Skip("the lark module is not in this build")
	}
	ctx := t.Context()
	store := newLarkGrantStore()
	hub := newLarkGrantHub()
	const todoID = "todo_exec_grant"
	linkedAt := time.Now().UTC().Add(-2 * time.Minute)
	if err := store.PutSetting(ctx, "assistant", map[string]any{
		"main":         "m1",
		"machine_id":   "server",
		"tasks_kernel": true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateTodo(ctx, db.TodoRow{
		ID:        todoID,
		Title:     "Investigate and fix refresh race",
		Notes:     "Inspect on box, then apply writable fix on server once approved.",
		Origin:    "m1",
		ItemType:  db.ItemTypeTask,
		CreatedAt: linkedAt.Add(-time.Minute),
		UpdatedAt: linkedAt,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.LinkTodoAgentWithSource(ctx, todoID, "box", "agent01", "Investigate and fix refresh race", "/code/app", "codex", "", "", "", linkedAt); err != nil {
		t.Fatal(err)
	}
	if err := store.PutTodoSupervision(ctx, db.TodoSupervisionRow{
		TodoID:     todoID,
		Supervisor: "m1",
		State:      "pending_review",
		Reviews:    json.RawMessage(`[]`),
		UpdatedAt:  linkedAt,
	}); err != nil {
		t.Fatal(err)
	}
	svc := assistant.New(assistant.Options{
		Hub:   hub,
		Store: func() assistant.Store { return store },
		Logf:  safeTestLogf(t),
	})
	t.Cleanup(svc.Close)
	env := &larkGrantEnv{t: t, svc: svc, store: store, hub: hub, todoID: todoID}
	cardID, askedAt := env.raiseDecision(seed)
	return env, cardID, askedAt
}

func (e *larkGrantEnv) raiseDecision(seed decisionSeed) (cardID, askedAt string) {
	e.t.Helper()
	if seed.whyOwner == "" {
		seed.whyOwner = "priority"
	}
	if len(seed.options) == 0 {
		seed.options = []map[string]any{
			{"label": grantResearchChoice, "leads_to": "Keep inspecting read-only on box"},
			{"label": grantWritableChoice, "leads_to": "Apply writable fix on server", "grants_execute": true},
		}
	}
	if seed.recommend == "" {
		seed.recommend = grantWritableChoice
	}
	args := map[string]any{
		"todo_id":         e.todoID,
		"verdict":         "needs_user",
		"why_owner":       seed.whyOwner,
		"prior_decision":  "none",
		"new_context":     "Read-only audit confirmed root cause and fix plan.",
		"reason":          "Choose whether to authorize writable continuation on server.",
		"recommend":       seed.recommend,
		"options":         seed.options,
		"cost_of_waiting": "The fix stays blocked until decided.",
		"reversible":      seed.reversible,
	}
	if seed.deadline != "" {
		args["deadline"] = seed.deadline
	}
	raw, err := json.Marshal(args)
	if err != nil {
		e.t.Fatal(err)
	}
	res := e.svc.Tool(e.t.Context(), assistant.ToolCall{
		Name:      "task_review",
		MachineID: "server",
		SessionID: "m1",
		Arguments: raw,
	})
	if res.IsError {
		e.t.Fatalf("task_review failed: %+v", res)
	}
	cardID = e.hub.latestCardID()
	if cardID == "" {
		e.t.Fatal("expected Feishu decision card to be posted")
	}
	var asks map[string]struct {
		AskedAt   time.Time `json:"asked_at"`
		MessageID string    `json:"message_id"`
		Messages  []string  `json:"messages"`
	}
	ok, err := e.store.Setting(e.t.Context(), "assistant.acceptance", &asks)
	if err != nil || !ok || asks[e.todoID].AskedAt.IsZero() {
		e.t.Fatalf("expected persisted decision ask, ok=%v err=%v asks=%+v", ok, err, asks)
	}
	return cardID, asks[e.todoID].AskedAt.UTC().Format(time.RFC3339Nano)
}

func (e *larkGrantEnv) addReminderCardID(reminderID string) {
	e.t.Helper()
	var asks map[string]map[string]any
	ok, err := e.store.Setting(e.t.Context(), "assistant.acceptance", &asks)
	if err != nil || !ok || asks[e.todoID] == nil {
		e.t.Fatalf("missing acceptance setting: ok=%v err=%v", ok, err)
	}
	var msgs []string
	if raw, ok := asks[e.todoID]["messages"].([]any); ok {
		for _, item := range raw {
			if s, ok := item.(string); ok {
				msgs = append(msgs, s)
			}
		}
	}
	msgs = append(msgs, reminderID)
	asks[e.todoID]["messages"] = msgs
	if err := e.store.PutSetting(e.t.Context(), "assistant.acceptance", asks); err != nil {
		e.t.Fatal(err)
	}
	// Reload through a fresh service backed by the same store so the reminder card ID is active in memory.
	e.svc = assistant.New(assistant.Options{
		Hub:   e.hub,
		Store: func() assistant.Store { return e.store },
		Logf:  safeTestLogf(e.t),
	})
	e.t.Cleanup(e.svc.Close)
}

func (e *larkGrantEnv) decisions() []db.TodoDecisionRow {
	e.t.Helper()
	rows, err := e.store.ListTodoDecisions(e.t.Context(), e.todoID, false)
	if err != nil {
		e.t.Fatal(err)
	}
	return rows
}

func (e *larkGrantEnv) pressFeishuCard(value map[string]any, option, cardID string, verified bool) (*botcard.CardResponse, error) {
	e.t.Helper()
	var press botcard.CardAction
	press.Operator.OpenID = "ou_owner"
	press.Context.ChatID = "oc_p2p"
	press.Context.MessageID = cardID
	press.Action.Value = value
	press.Action.Option = option
	raw, err := json.Marshal(press)
	if err != nil {
		e.t.Fatal(err)
	}
	return e.svc.FeishuAction(e.t.Context(), assistant.FeishuAction{
		Event:               raw,
		VerifiedOwnerButton: verified,
	})
}

func (e *larkGrantEnv) callTaskScope(decisionID string) proto.ToolResult {
	e.t.Helper()
	raw, err := json.Marshal(map[string]any{
		"todo_id":     e.todoID,
		"work_mode":   "execute",
		"decision_id": decisionID,
		"change":      "Switch to writable execution after owner approval.",
		"why":         "Owner approved writable cross-machine continuation.",
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return e.svc.Tool(e.t.Context(), assistant.ToolCall{
		Name:      "task_scope",
		MachineID: "server",
		SessionID: "m1",
		Arguments: raw,
	})
}

// callTaskPlan plans the writable continuation on machine with launcher; "" leaves either to the hub.
func (e *larkGrantEnv) callTaskPlan(machine, launcher string) proto.ToolResult {
	e.t.Helper()
	task := map[string]any{
		"title":          "Continue writable fix",
		"prompt":         "Apply the approved fix and verify tests.",
		"cwd":            "/code/app",
		"role":           "worker",
		"readonly":       false,
		"permission":     "default",
		"continues":      e.todoID,
		"continues_why":  "Continue with writable permission.",
		"user_requested": true,
	}
	if machine != "" {
		task["machine"] = machine
	}
	if launcher != "" {
		task["launcher"] = launcher
	}
	raw, err := json.Marshal(map[string]any{"tasks": []map[string]any{task}})
	if err != nil {
		e.t.Fatal(err)
	}
	return e.svc.Tool(e.t.Context(), assistant.ToolCall{
		Name:      "task_plan",
		MachineID: "server",
		SessionID: "m1",
		Arguments: raw,
	})
}

func (e *larkGrantEnv) waitForContinuationStart(wantMachine, wantPerm string) {
	e.t.Helper()
	waitUntil(e.t, "continuation start", func() bool {
		return len(e.hub.recordedStarts()) == 1
	})
	starts := e.hub.recordedStarts()
	if starts[0].machine != wantMachine || starts[0].params["permission_mode"] != wantPerm {
		e.t.Fatalf("continuation start = (%q, %v), want (%q, %q)", starts[0].machine, starts[0].params["permission_mode"], wantMachine, wantPerm)
	}
}

// permissionChangedText starts assistant-reports.execution_permission_changed in the fixture's English.
const permissionChangedText = "The execution permission or workspace has changed"

func (e *larkGrantEnv) ownerHTTP(method, path string, body map[string]any) *httptest.ResponseRecorder {
	e.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		e.t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(e.t.Context(), method, path, strings.NewReader(string(raw)))
	req.Header.Set(assistant.RoleHeader, "full")
	req.Header.Set(w.PersonHeader, "1")
	rec := httptest.NewRecorder()
	e.svc.ServeHTTP(rec, req)
	return rec
}

// writableOffer is the execution permission the owner's app shows on the writable option (#35900): the predecessor's
// computer and workspace, the runtime that would run there, and the modes it can enforce.
func (e *larkGrantEnv) writableOffer() *w.TodoExecutionPermission {
	e.t.Helper()
	rec := e.ownerHTTP(http.MethodGet, "/api/v1/todos/"+e.todoID, nil)
	var view struct {
		Todo struct {
			Ask *struct {
				Options []struct {
					Label               string                     `json:"label"`
					ExecutionPermission *w.TodoExecutionPermission `json:"execution_permission"`
				} `json:"options"`
			} `json:"ask"`
		} `json:"todo"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil || rec.Code != http.StatusOK || view.Todo.Ask == nil {
		e.t.Fatalf("todo view %d: %s (%v)", rec.Code, rec.Body.String(), err)
	}
	for _, o := range view.Todo.Ask.Options {
		if offer := o.ExecutionPermission; o.Label == grantWritableChoice {
			if offer == nil || offer.Revision == "" || offer.Reason != "" || offer.Machine != "box" || offer.Workspace != "/code/app" ||
				offer.Launcher == "" || offer.Agent == "" || !slices.Contains(offer.AllowedModes, proto.ModeDefault) {
				e.t.Fatalf("writable option offer = %+v", offer)
			}
			return offer
		}
	}
	e.t.Fatalf("no writable option on the decision: %+v", view.Todo.Ask.Options)
	return nil
}

// confirmInApp answers the writable option as the owner's app does since #35900: that option, the mode the owner
// picked from its offer, and the offer's revision.
func (e *larkGrantEnv) confirmInApp(askedAt string) *w.TodoExecutionPermission {
	e.t.Helper()
	offer := e.writableOffer()
	rec := e.ownerHTTP(http.MethodPost, "/api/v1/todos/"+e.todoID+"/accept", map[string]any{"asked_at": askedAt,
		"option": grantWritableChoice, "execution_mode": proto.ModeDefault, "execution_revision": offer.Revision})
	if rec.Code != http.StatusOK {
		e.t.Fatalf("app confirmation HTTP %d: %s", rec.Code, rec.Body.String())
	}
	return offer
}

// assertNeedsExplicitMode checks a Feishu press of the writable option: the card cannot carry an execution mode, and
// a new writable grant needs one for the offered target (#35900), so the press is refused without recording anything
// and the decision stays open for the app.
func (e *larkGrantEnv) assertNeedsExplicitMode(what string, resp *botcard.CardResponse, err error) {
	e.t.Helper()
	var toast *botcard.Toast
	if resp != nil {
		toast = resp.Toast
	}
	if err != nil || toast == nil || toast.Type != "error" || !strings.Contains(toast.Content, permissionChangedText) {
		e.t.Fatalf("%s = (%+v, %v), want the execution permission refusal", what, toast, err)
	}
	if rows := e.decisions(); len(rows) != 0 {
		e.t.Fatalf("%s recorded decisions without an execution mode: %+v", what, rows)
	}
	e.assertExecuteBlocked("")
}

// assertRefusedWithoutMode is assertNeedsExplicitMode for an owner HTTP answer that names no execution mode.
func (e *larkGrantEnv) assertRefusedWithoutMode(rec *httptest.ResponseRecorder) {
	e.t.Helper()
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"code":"execution_permission_changed"`) {
		e.t.Fatalf("answer without an execution mode = HTTP %d: %s, want 409 execution_permission_changed", rec.Code, rec.Body.String())
	}
	if rows := e.decisions(); len(rows) != 0 {
		e.t.Fatalf("answer without an execution mode recorded decisions: %+v", rows)
	}
	e.assertExecuteBlocked("")
}

// assertExecuteUnlocked checks the owner's confirmed grant: card provenance bound to the offered target and mode, a
// continuation elsewhere refused, and the continuation on that target started in the confirmed mode.
func (e *larkGrantEnv) assertExecuteUnlocked(wantChoice string, offer *w.TodoExecutionPermission) {
	e.t.Helper()
	rows := e.decisions()
	if len(rows) != 1 {
		e.t.Fatalf("expected 1 recorded decision, got %+v", rows)
	}
	row := rows[0]
	if row.Choice != wantChoice || row.Source != db.DecisionCard || !row.GrantsExecute ||
		row.SourceMachine != "box" || row.SourceSession != "agent01" || !strings.HasPrefix(row.SourceMessage, "todo:decision@") ||
		row.ExecutionMode != proto.ModeDefault || row.ExecutionWorkspace != offer.Workspace || row.ExecutionRole != offer.RoleHandle ||
		row.ExecutionLauncher != offer.Launcher || row.ExecutionAgent != offer.Agent || row.ExecutionHost != offer.Host {
		e.t.Fatalf("decision provenance mismatch: %+v (offer %+v)", row, offer)
	}
	scopeRes := e.callTaskScope(row.ID)
	if scopeRes.IsError {
		e.t.Fatalf("task_scope(work_mode=execute, decision_id=%s) failed: %+v", row.ID, scopeRes)
	}
	if planRes := e.callTaskPlan("server", "codex"); !planRes.IsError || len(planRes.Content) == 0 ||
		!strings.Contains(planRes.Content[0].Text, permissionChangedText) || len(e.hub.recordedStarts()) != 0 {
		e.t.Fatalf("task_plan on a target the owner did not confirm = %+v, starts %+v", planRes, e.hub.recordedStarts())
	}
	if planRes := e.callTaskPlan("", ""); planRes.IsError {
		e.t.Fatalf("task_plan(continues=%s) on the confirmed target failed: %+v", e.todoID, planRes)
	}
	e.waitForContinuationStart("box", proto.ModeDefault)
	if start := e.hub.recordedStarts()[0]; start.params["launcher"] != offer.Launcher || start.params["cwd"] != offer.Workspace {
		e.t.Fatalf("continuation start %+v, want launcher %q in %q", start.params, offer.Launcher, offer.Workspace)
	}
}

func (e *larkGrantEnv) assertExecuteBlocked(decisionID string) {
	e.t.Helper()
	if decisionID != "" {
		scopeRes := e.callTaskScope(decisionID)
		if !scopeRes.IsError || len(scopeRes.Content) == 0 || !strings.Contains(scopeRes.Content[0].Text, "permission_escalation") {
			e.t.Fatalf("task_scope unexpectedly accepted decision %q: %+v", decisionID, scopeRes)
		}
	}
	planRes := e.callTaskPlan("server", "codex")
	if !planRes.IsError || len(planRes.Content) == 0 || !strings.Contains(planRes.Content[0].Text, "permission_escalation") {
		e.t.Fatalf("task_plan unexpectedly permitted writable continuation: %+v", planRes)
	}
	if starts := e.hub.recordedStarts(); len(starts) != 0 {
		e.t.Fatalf("refused continuation started agents: %+v", starts)
	}
}

// A verified press of the current card reaches the writable option's decision, but since #35900 a new writable grant
// needs an execution mode the owner picked for the offered target, which a Feishu card cannot carry: every such press
// is refused and records nothing, and the owner's confirmation in the app grants the confirmed target.
func TestFeishuIndividualCardOwnerDecisionProvenancePositive(t *testing.T) {
	t.Run("verified recommendation button leaves the grant to the app", func(t *testing.T) {
		e, cardID, askedAt := newLarkGrantEnv(t, decisionSeed{recommend: grantWritableChoice})
		resp, err := e.pressFeishuCard(map[string]any{"a": "accept", "id": e.todoID}, "", cardID, true)
		e.assertNeedsExplicitMode("FeishuAction recommendation button", resp, err)
		e.assertExecuteUnlocked(grantWritableChoice, e.confirmInApp(askedAt))
	})

	t.Run("verified explicit non-recommended option button leaves the grant to the app", func(t *testing.T) {
		e, cardID, askedAt := newLarkGrantEnv(t, decisionSeed{recommend: grantResearchChoice})
		resp, err := e.pressFeishuCard(map[string]any{"a": "accept", "id": e.todoID, "opt": grantWritableChoice}, "", cardID, true)
		e.assertNeedsExplicitMode("FeishuAction explicit option", resp, err)
		e.assertExecuteUnlocked(grantWritableChoice, e.confirmInApp(askedAt))
	})

	t.Run("verified explicit recommended option button leaves the grant to the app", func(t *testing.T) {
		e, cardID, askedAt := newLarkGrantEnv(t, decisionSeed{recommend: grantWritableChoice})
		resp, err := e.pressFeishuCard(map[string]any{"a": "accept", "id": e.todoID, "opt": grantWritableChoice}, "", cardID, true)
		e.assertNeedsExplicitMode("FeishuAction explicit recommended option", resp, err)
		e.assertExecuteUnlocked(grantWritableChoice, e.confirmInApp(askedAt))
	})

	t.Run("verified overflow menu option leaves the grant to the app", func(t *testing.T) {
		e, cardID, askedAt := newLarkGrantEnv(t, decisionSeed{
			recommend: grantResearchChoice,
			options: []map[string]any{
				{"label": grantResearchChoice, "leads_to": "Keep inspecting read-only on box"},
				{"label": grantDeferChoice, "leads_to": "Pause until later"},
				{"label": grantAltWritable, "leads_to": "Apply hotfix on server", "grants_execute": true},
				{"label": grantWritableChoice, "leads_to": "Apply full fix on server", "grants_execute": true},
			},
		})
		encoded := url.Values{"opt": []string{grantWritableChoice}}.Encode()
		resp, err := e.pressFeishuCard(map[string]any{"a": "accept", "id": e.todoID, "_menu": "1"}, encoded, cardID, true)
		e.assertNeedsExplicitMode("FeishuAction overflow option", resp, err)
		e.assertExecuteUnlocked(grantWritableChoice, e.confirmInApp(askedAt))
	})

	t.Run("verified reminder card in ask.Messages leaves the grant to the app", func(t *testing.T) {
		e, _, askedAt := newLarkGrantEnv(t, decisionSeed{recommend: grantWritableChoice})
		const reminderCard = "om_card_reminder_1"
		e.addReminderCardID(reminderCard)
		resp, err := e.pressFeishuCard(map[string]any{"a": "accept", "id": e.todoID}, "", reminderCard, true)
		e.assertNeedsExplicitMode("FeishuAction reminder card", resp, err)
		e.assertExecuteUnlocked(grantWritableChoice, e.confirmInApp(askedAt))
	})
}

func TestFeishuIndividualCardOwnerDecisionProvenanceFailClosedMatrix(t *testing.T) {
	t.Run("unverified FeishuAction recommendation button downgrades and blocks", func(t *testing.T) {
		e, cardID, _ := newLarkGrantEnv(t, decisionSeed{recommend: grantWritableChoice})
		resp, err := e.pressFeishuCard(map[string]any{"a": "accept", "id": e.todoID, "verified_owner_button": true}, "", cardID, false)
		if err != nil || resp == nil || resp.Toast == nil || resp.Toast.Type != "success" {
			t.Fatalf("unexpected response: (%+v, %v)", resp, err)
		}
		rows := e.decisions()
		if len(rows) != 1 || rows[0].Source != db.DecisionManual || rows[0].GrantsExecute {
			t.Fatalf("unverified press gained card provenance: %+v", rows)
		}
		e.assertExecuteBlocked(rows[0].ID)
	})

	t.Run("unverified FeishuAction explicit option button downgrades and blocks", func(t *testing.T) {
		e, cardID, _ := newLarkGrantEnv(t, decisionSeed{recommend: grantResearchChoice})
		resp, err := e.pressFeishuCard(map[string]any{"a": "accept", "id": e.todoID, "opt": grantWritableChoice, "verified_owner_button": true}, "", cardID, false)
		if err != nil || resp == nil || resp.Toast == nil || resp.Toast.Type != "success" {
			t.Fatalf("unexpected response: (%+v, %v)", resp, err)
		}
		rows := e.decisions()
		if len(rows) != 1 || rows[0].Source != db.DecisionManual || rows[0].GrantsExecute {
			t.Fatalf("unverified option press gained card provenance: %+v", rows)
		}
		e.assertExecuteBlocked(rows[0].ID)
	})

	t.Run("companion HTTP notices action route never grants execute", func(t *testing.T) {
		for _, opt := range []string{"", grantWritableChoice} {
			name := "recommendation"
			rec := grantWritableChoice
			if opt != "" {
				name = "explicit_option"
				rec = grantResearchChoice
			}
			t.Run(name, func(t *testing.T) {
				e, cardID, _ := newLarkGrantEnv(t, decisionSeed{recommend: rec})
				var press botcard.CardAction
				press.Operator.OpenID = "ou_owner"
				press.Context.ChatID = "oc_p2p"
				press.Context.MessageID = cardID
				val := map[string]any{"a": "accept", "id": e.todoID}
				if opt != "" {
					val["opt"] = opt
				}
				press.Action.Value = val
				raw, _ := json.Marshal(press)
				req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/assistant/feishu/notices/action", strings.NewReader(string(raw)))
				req.Header.Set(assistant.RoleHeader, "full")
				req.Header.Set(w.PersonHeader, "1")
				recHTTP := httptest.NewRecorder()
				e.svc.ServeHTTP(recHTTP, req)
				if recHTTP.Code != http.StatusOK {
					t.Fatalf("companion action HTTP %d: %s", recHTTP.Code, recHTTP.Body.String())
				}
				rows := e.decisions()
				if len(rows) != 1 || rows[0].Source != db.DecisionManual || rows[0].GrantsExecute {
					t.Fatalf("companion HTTP action gained card provenance: %+v", rows)
				}
				e.assertExecuteBlocked(rows[0].ID)
			})
		}
	})

	t.Run("empty Context.MessageID never grants execute even with VerifiedOwnerButton", func(t *testing.T) {
		for _, opt := range []string{"", grantWritableChoice} {
			name := "recommendation"
			rec := grantWritableChoice
			if opt != "" {
				name = "explicit_option"
				rec = grantResearchChoice
			}
			t.Run(name, func(t *testing.T) {
				e, _, _ := newLarkGrantEnv(t, decisionSeed{recommend: rec})
				val := map[string]any{"a": "accept", "id": e.todoID}
				if opt != "" {
					val["opt"] = opt
				}
				resp, err := e.pressFeishuCard(val, "", "", true)
				if err != nil || resp == nil || resp.Toast == nil || resp.Toast.Type != "success" {
					t.Fatalf("unexpected response: (%+v, %v)", resp, err)
				}
				rows := e.decisions()
				if len(rows) != 1 || rows[0].Source != db.DecisionManual || rows[0].GrantsExecute {
					t.Fatalf("empty MessageID press gained card provenance: %+v", rows)
				}
				e.assertExecuteBlocked(rows[0].ID)
			})
		}
	})

	t.Run("grants_execute=false option never grants execute even when verified", func(t *testing.T) {
		for _, tc := range []struct {
			name, recommend, opt string
		}{
			{"recommended read-only option", grantResearchChoice, ""},
			{"explicit read-only option", grantWritableChoice, grantResearchChoice},
		} {
			t.Run(tc.name, func(t *testing.T) {
				e, cardID, _ := newLarkGrantEnv(t, decisionSeed{recommend: tc.recommend})
				val := map[string]any{"a": "accept", "id": e.todoID}
				if tc.opt != "" {
					val["opt"] = tc.opt
				}
				resp, err := e.pressFeishuCard(val, "", cardID, true)
				if err != nil || resp == nil || resp.Toast == nil || resp.Toast.Type != "success" {
					t.Fatalf("unexpected response: (%+v, %v)", resp, err)
				}
				rows := e.decisions()
				if len(rows) != 1 || rows[0].Source != db.DecisionCard || rows[0].GrantsExecute {
					t.Fatalf("read-only option gained execute grant: %+v", rows)
				}
				e.assertExecuteBlocked(rows[0].ID)
			})
		}
	})

	t.Run("briefing shortcut button never grants execute even with VerifiedOwnerButton and MessageID", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			withOpt   bool
			useCardID bool
		}{
			{"briefing accept button", false, false},
			{"crafted opt plus asked_at on current card", true, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				e, cardID, askedAt := newLarkGrantEnv(t, decisionSeed{recommend: grantWritableChoice})
				val := map[string]any{"a": "accept", "id": e.todoID, "asked_at": askedAt}
				if tc.withOpt {
					val["opt"] = grantWritableChoice
				}
				mid := "om_briefing_card"
				if tc.useCardID {
					mid = cardID
				}
				resp, err := e.pressFeishuCard(val, "", mid, true)
				if err != nil || resp == nil || resp.Toast == nil || resp.Toast.Type != "success" {
					t.Fatalf("unexpected briefing response: (%+v, %v)", resp, err)
				}
				rows := e.decisions()
				if len(rows) != 1 || rows[0].Source != db.DecisionManual || rows[0].GrantsExecute {
					t.Fatalf("briefing button gained card provenance: %+v", rows)
				}
				e.assertExecuteBlocked(rows[0].ID)
			})
		}
	})

	t.Run("Feishu chat text reply OK never grants execute", func(t *testing.T) {
		e, cardID, _ := newLarkGrantEnv(t, decisionSeed{recommend: grantWritableChoice})
		var ev botcard.MessageEvent
		ev.Sender.SenderID.OpenID = "ou_owner"
		ev.Sender.SenderType = "user"
		ev.Message.MessageID = "om_reply_ok"
		ev.Message.ParentID = cardID
		ev.Message.RootID = cardID
		ev.Message.ChatID = "oc_p2p"
		ev.Message.ChatType = "p2p"
		ev.Message.MessageType = "text"
		ev.Message.Content = `{"text":"OK"}`
		raw, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		if err := e.svc.FeishuMessage(t.Context(), assistant.FeishuMessage{Event: raw}); err != nil {
			t.Fatalf("FeishuMessage reply OK: %v", err)
		}
		waitUntil(t, "chat text reply decision recorded", func() bool {
			return len(e.decisions()) > 0
		})
		rows := e.decisions()
		if len(rows) != 1 || rows[0].Source != db.DecisionManual || rows[0].GrantsExecute {
			t.Fatalf("chat text reply OK gained card provenance: %+v", rows)
		}
		e.assertExecuteBlocked(rows[0].ID)
	})

	t.Run("Feishu batch card action never grants execute", func(t *testing.T) {
		e, _, askedAt := newLarkGrantEnv(t, decisionSeed{
			recommend:  grantWritableChoice,
			whyOwner:   "priority",
			reversible: true,
			deadline:   "2h",
		})
		items, _ := json.Marshal([]map[string]string{{
			"todo_id":           e.todoID,
			"option":            grantWritableChoice,
			"expected_ask_id":   "todo:decision@" + askedAt,
			"expected_asked_at": askedAt,
		}})
		resp, err := e.pressFeishuCard(map[string]any{
			"a":     "batch_decide",
			"label": "Batch confirm",
			"items": string(items),
		}, "", "om_batch_card", true)
		if err != nil || resp == nil || resp.Toast == nil || resp.Toast.Type != "success" {
			t.Fatalf("batch_decide response = (%+v, %v), want success", resp, err)
		}
		rows := e.decisions()
		if len(rows) != 1 || rows[0].Source != db.DecisionManual || rows[0].GrantsExecute {
			t.Fatalf("Feishu batch card gained card provenance: %+v", rows)
		}
		e.assertExecuteBlocked(rows[0].ID)
	})

	t.Run("stale or wrong Context.MessageID is rejected without recording", func(t *testing.T) {
		for _, tc := range []struct {
			name, recommend, opt string
		}{
			{"wrong card recommendation button", grantWritableChoice, ""},
			{"wrong card explicit option button", grantResearchChoice, grantWritableChoice},
		} {
			t.Run(tc.name, func(t *testing.T) {
				e, _, _ := newLarkGrantEnv(t, decisionSeed{recommend: tc.recommend})
				val := map[string]any{"a": "accept", "id": e.todoID}
				if tc.opt != "" {
					val["opt"] = tc.opt
				}
				resp, err := e.pressFeishuCard(val, "", "om_stale_card", true)
				if err != nil || resp == nil || resp.Toast == nil || resp.Toast.Type != "info" {
					t.Fatalf("stale card response = (%+v, %v), want info/already_handled", resp, err)
				}
				if rows := e.decisions(); len(rows) != 0 {
					t.Fatalf("stale card unexpectedly recorded decisions: %+v", rows)
				}
				e.assertExecuteBlocked("")
			})
		}

		t.Run("superseded round 1 card pressed after round 2 replaces it", func(t *testing.T) {
			e, round1Card, _ := newLarkGrantEnv(t, decisionSeed{recommend: grantWritableChoice})
			// Round 2 is a new round: the supervisor sent the work back after asking round 1. Raised again in the same
			// round, the decision would be a repeat of the card still waiting.
			if res := e.svc.Tool(t.Context(), assistant.ToolCall{Name: "task_review", MachineID: "server", SessionID: "m1",
				Arguments: json.RawMessage(`{"todo_id":"` + e.todoID + `","verdict":"rework","note":"Narrow the fix to the refresh path."}`)}); res.IsError {
				t.Fatalf("rework: %+v", res)
			}
			round2Card, _ := e.raiseDecision(decisionSeed{recommend: grantWritableChoice})
			if round1Card == round2Card {
				t.Fatalf("expected distinct card IDs across rounds: %q", round1Card)
			}
			resp, err := e.pressFeishuCard(map[string]any{"a": "accept", "id": e.todoID}, "", round1Card, true)
			if err != nil || resp == nil || resp.Toast == nil || resp.Toast.Type != "info" {
				t.Fatalf("superseded card response = (%+v, %v), want info/already_handled", resp, err)
			}
			if rows := e.decisions(); len(rows) != 0 {
				t.Fatalf("superseded round 1 card recorded decision: %+v", rows)
			}
			e.assertExecuteBlocked("")
		})
	})

	t.Run("resp button never grants execute", func(t *testing.T) {
		e, cardID, _ := newLarkGrantEnv(t, decisionSeed{recommend: grantWritableChoice})
		resp, err := e.pressFeishuCard(map[string]any{"a": "accept", "id": e.todoID, "resp": "decide_yourself"}, "", cardID, true)
		if err != nil || resp == nil || resp.Toast == nil || resp.Toast.Type != "success" {
			t.Fatalf("resp button response = (%+v, %v)", resp, err)
		}
		if rows := e.decisions(); len(rows) != 0 {
			t.Fatalf("resp button unexpectedly recorded decisions: %+v", rows)
		}
		e.assertExecuteBlocked("")
	})
}

func TestHTTPOwnerDecisionRoutesProvenanceAudit(t *testing.T) {
	postJSON := func(t *testing.T, svc *assistant.Service, path string, body map[string]any, role, person, ext string) *httptest.ResponseRecorder {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(string(raw)))
		if role != "" {
			req.Header.Set(assistant.RoleHeader, role)
		}
		if person != "" {
			req.Header.Set(w.PersonHeader, person)
		}
		if ext != "" {
			req.Header.Set(assistant.ExtensionHeader, ext)
		}
		rec := httptest.NewRecorder()
		svc.ServeHTTP(rec, req)
		return rec
	}

	// Since #35900 an owner answer to the writable option names the mode the owner picked from its offer and the offer's
	// revision; one without them is refused with nothing recorded, and only the confirmed answer grants.
	t.Run("owner accept route 1-click recommendation needs the explicit option and mode", func(t *testing.T) {
		e, _, askedAt := newLarkGrantEnv(t, decisionSeed{recommend: grantWritableChoice})
		path := "/api/v1/todos/" + e.todoID + "/accept"
		e.assertRefusedWithoutMode(postJSON(t, e.svc, path, map[string]any{"asked_at": askedAt}, "full", "1", ""))
		offer := e.writableOffer()
		// A mode belongs to the option it was picked for: the 1-click accept cannot carry one.
		if rec := postJSON(t, e.svc, path, map[string]any{"asked_at": askedAt, "execution_mode": proto.ModeDefault,
			"execution_revision": offer.Revision}, "full", "1", ""); rec.Code != http.StatusBadRequest {
			t.Fatalf("1-click accept with a mode = HTTP %d: %s, want 400", rec.Code, rec.Body.String())
		}
		rec := postJSON(t, e.svc, path, map[string]any{"asked_at": askedAt, "option": grantWritableChoice,
			"execution_mode": proto.ModeDefault, "execution_revision": offer.Revision}, "full", "1", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("accept HTTP %d: %s", rec.Code, rec.Body.String())
		}
		e.assertExecuteUnlocked(grantWritableChoice, offer)
	})

	t.Run("owner accept route explicit option preserves card grant with its confirmed mode", func(t *testing.T) {
		e, _, askedAt := newLarkGrantEnv(t, decisionSeed{recommend: grantResearchChoice})
		path := "/api/v1/todos/" + e.todoID + "/accept"
		e.assertRefusedWithoutMode(postJSON(t, e.svc, path, map[string]any{"asked_at": askedAt, "option": grantWritableChoice}, "full", "1", ""))
		offer := e.writableOffer()
		e.assertRefusedWithoutMode(postJSON(t, e.svc, path, map[string]any{"asked_at": askedAt, "option": grantWritableChoice,
			"execution_mode": proto.ModeDefault, "execution_revision": "stale-" + offer.Revision}, "full", "1", ""))
		rec := postJSON(t, e.svc, path, map[string]any{"asked_at": askedAt, "option": grantWritableChoice,
			"execution_mode": proto.ModeDefault, "execution_revision": offer.Revision}, "full", "1", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("accept HTTP %d: %s", rec.Code, rec.Body.String())
		}
		e.assertExecuteUnlocked(grantWritableChoice, offer)
	})

	t.Run("owner asks answer route recommended and non-recommended options preserve card grant with its confirmed mode", func(t *testing.T) {
		for _, recChoice := range []string{grantWritableChoice, grantResearchChoice} {
			t.Run("recommend="+recChoice, func(t *testing.T) {
				e, _, askedAt := newLarkGrantEnv(t, decisionSeed{recommend: recChoice})
				path := "/api/v1/todos/" + e.todoID + "/asks/todo:decision@" + askedAt + "/answer"
				e.assertRefusedWithoutMode(postJSON(t, e.svc, path, map[string]any{"option": grantWritableChoice}, "full", "1", ""))
				offer := e.writableOffer()
				rec := postJSON(t, e.svc, path, map[string]any{"option": grantWritableChoice,
					"execution_mode": proto.ModeDefault, "execution_revision": offer.Revision}, "full", "1", "")
				if rec.Code != http.StatusOK {
					t.Fatalf("asks answer HTTP %d: %s", rec.Code, rec.Body.String())
				}
				e.assertExecuteUnlocked(grantWritableChoice, offer)
			})
		}
	})

	t.Run("non-person, extension, and read-only HTTP callers cannot mint execute grant", func(t *testing.T) {
		for _, tc := range []struct {
			name, role, person, ext string
			wantStatus              int
		}{
			{"missing person header", "full", "", "", http.StatusOK},
			{"extension header", "full", "1", "ext_1", http.StatusOK},
			{"read-only device", "read", "1", "", http.StatusForbidden},
		} {
			t.Run(tc.name, func(t *testing.T) {
				e, _, askedAt := newLarkGrantEnv(t, decisionSeed{recommend: grantResearchChoice})
				path := "/api/v1/todos/" + e.todoID + "/asks/todo:decision@" + askedAt + "/answer"
				rec := postJSON(t, e.svc, path, map[string]any{"option": grantWritableChoice}, tc.role, tc.person, tc.ext)
				if rec.Code != tc.wantStatus {
					t.Fatalf("HTTP %d, want %d: %s", rec.Code, tc.wantStatus, rec.Body.String())
				}
				rows := e.decisions()
				if tc.wantStatus == http.StatusForbidden {
					if len(rows) != 0 {
						t.Fatalf("read-only caller wrote decision: %+v", rows)
					}
					e.assertExecuteBlocked("")
					return
				}
				if len(rows) != 1 || rows[0].Source != db.DecisionManual || rows[0].GrantsExecute {
					t.Fatalf("untrusted HTTP caller gained card provenance: %+v", rows)
				}
				e.assertExecuteBlocked(rows[0].ID)
			})
		}
	})
}
