package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/todohandoff"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type routingMemStore struct {
	*intMemStore
	mu       sync.Mutex
	rows     map[string]db.ModelRoutingRow
	handoffs map[string]db.TodoContextHandoffRow
	routed   chan db.ModelRoutingRow
}

func (s *routingMemStore) CreateTodoContextHandoff(_ context.Context, r db.TodoContextHandoffRow) (*db.TodoContextHandoffRow, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.handoffs == nil {
		s.handoffs = map[string]db.TodoContextHandoffRow{}
	}
	for _, h := range s.handoffs {
		if h.TodoID == r.TodoID && h.OperationID == r.OperationID {
			cp := h
			return &cp, false, nil
		}
	}
	s.handoffs[r.ID] = r
	cp := r
	return &cp, true, nil
}

func (s *routingMemStore) UpdateTodoContextHandoffDelivery(_ context.Context, id, targetMachine, targetSession, targetAgent, status, deliveryError string, at time.Time) (*db.TodoContextHandoffRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, ok := s.handoffs[id]
	if !ok {
		return nil, nil
	}
	h.TargetMachine, h.TargetSession, h.TargetAgent, h.DeliveryStatus, h.DeliveryError = targetMachine, targetSession, targetAgent, status, deliveryError
	h.DeliveredAt = &at
	s.handoffs[id] = h
	cp := h
	return &cp, nil
}

func (s *routingMemStore) GetTodoContextHandoff(_ context.Context, id string) (*db.TodoContextHandoffRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, ok := s.handoffs[id]
	if !ok {
		return nil, nil
	}
	cp := h
	return &cp, nil
}

func (s *routingMemStore) GetTodoContextHandoffByOperation(_ context.Context, todoID, operationID string) (*db.TodoContextHandoffRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, h := range s.handoffs {
		if h.TodoID == todoID && h.OperationID == operationID {
			cp := h
			return &cp, nil
		}
	}
	return nil, nil
}

func (s *routingMemStore) ListTodoContextHandoffs(_ context.Context, todoID string) ([]db.TodoContextHandoffRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.TodoContextHandoffRow
	for _, h := range s.handoffs {
		if h.TodoID == todoID {
			out = append(out, h)
		}
	}
	return out, nil
}

func (s *routingMemStore) TaskPlansMadeSince(_ context.Context, _ time.Time) ([]db.TaskPlanRow, error) {
	return nil, nil
}

func (s *routingMemStore) LatestModelRouting(_ context.Context, todoID string) (*db.ModelRoutingRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.rows[todoID]
	if !ok {
		return nil, nil
	}
	cp := row
	return &cp, nil
}

func (s *routingMemStore) PutModelRouting(_ context.Context, row db.ModelRoutingRow) error {
	s.mu.Lock()
	if s.rows == nil {
		s.rows = map[string]db.ModelRoutingRow{}
	}
	s.rows[row.TodoID] = row
	s.mu.Unlock()
	if s.routed != nil {
		select {
		case s.routed <- row:
		default:
		}
	}
	return nil
}

type keepTestHub struct {
	*intTestHub
	seq    int
	linked chan assistantwire.TodoLink
}

func (h *keepTestHub) Snapshot(ctx context.Context, snap assistant.Snapshot) (assistant.SnapshotResult, error) {
	if snap.Todos != nil && len(snap.Todos.Links) == 1 {
		select {
		case h.linked <- snap.Todos.Links[0]:
		default:
		}
	}
	return h.intTestHub.Snapshot(ctx, snap)
}

func (h *keepTestHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method == "session.start" || call.Method == "session.create" {
		h.mu.Lock()
		h.lastStart = call.Params
		h.seq++
		sid := "worker-" + string(rune('0'+h.seq))
		h.mu.Unlock()
		h.starts <- call.Device
		return json.Marshal(map[string]any{
			"ok":         true,
			"session_id": sid,
			"machine_id": call.Device,
			"session":    map[string]any{"session_id": sid, "machine_id": call.Device, "status": "working"},
		})
	}
	return h.intTestHub.DeviceCall(ctx, call)
}

var planIDRe = regexp.MustCompile(`plan_[0-9a-f]+`)

func setupContinuationKeepIntegration(t *testing.T) (*assistant.Service, *keepTestHub, *routingMemStore, string) {
	t.Helper()
	ctx := t.Context()
	st := &routingMemStore{
		intMemStore: &intMemStore{
			MemStore:       &platformtest.MemStore{},
			planUpdated:    make(chan db.TaskPlanRow, 16),
			placementAdded: make(chan struct{}, 1),
		},
		rows:   map[string]db.ModelRoutingRow{},
		routed: make(chan db.ModelRoutingRow, 8),
	}
	for k, v := range map[string]any{
		"assistant": map[string]any{
			"machine_id":           "hub-box",
			"main":                 "main-sess",
			"orchestration_policy": "autonomous",
			"prompt_direct":        false,
			"collaboration_roles":  true,
		},
		models.ModelProfilesKey: models.ModelProfiles{
			Revision: 1,
			Profiles: []models.ModelProfile{{
				ID: "p", Name: "P",
				Tiers: map[string]models.ModelTier{
					"dev": {
						CandidatePolicy: models.CandidatePolicyOrdered,
						Candidates:      []models.TierCandidate{{Launcher: "codex-b", Model: "m-codex"}},
					},
				},
			}},
		},
		models.ModelProfileStateKey: models.ModelProfileState{Active: "p"},
	} {
		if err := st.PutSetting(ctx, k, v); err != nil {
			t.Fatal(err)
		}
	}
	hub := &keepTestHub{intTestHub: newIntTestHub(), linked: make(chan assistantwire.TodoLink, 1)}
	hub.mu.Lock()
	hub.launchers["healthy-disk"] = []proto.Launcher{
		{Name: "claude-a", Agent: "claude", Source: "zshrc"},
		{Name: "codex-b", Agent: "codex", Source: "zshrc"},
	}
	hub.sessions["healthy-disk"] = nil
	hub.mu.Unlock()
	devs := newIntTestDevices(hub.intTestHub)
	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     hub,
		Devices: devs,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    t.Logf,
	})
	initArgs, _ := json.Marshal(map[string]any{"tasks": []any{map[string]any{
		"title": "Keep secondary candidate", "prompt": "Initial run", "machine": "healthy-disk", "cwd": "/home/dev/repo",
		"readonly": true, "tier": "dev", "goal": "initial work", "done_when": []any{"done"},
	}}})
	initRes := svc.Tool(ctx, assistant.ToolCall{MachineID: "hub-box", SessionID: "main-sess", Name: "task_plan", Arguments: initArgs})
	if initRes.IsError || len(initRes.Content) == 0 {
		t.Fatalf("initial task_plan failed: %+v", initRes)
	}
	select {
	case <-hub.starts:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for initial start")
	}
	var todoID, prevSess string
	select {
	case row := <-st.routed:
		todoID, prevSess = row.TodoID, row.SessionID
	case <-time.After(5 * time.Second):
		t.Fatal("initial start did not record model_routing row")
	}
	// Routing is recorded before the first Agent is linked. The continuation must
	// see that predecessor to exercise a real handoff.
	select {
	case link := <-hub.linked:
		if link.TodoID != todoID || link.SessionID != prevSess {
			t.Fatalf("initial link %+v does not match routing for %s/%s", link, todoID, prevSess)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("initial Agent was not linked")
	}
	// Now promote claude-a ahead of codex-b in tier "dev" (so codex-b is now the non-first candidate)
	// and mark the previous codex-b session offline.
	if err := st.PutSetting(ctx, models.ModelProfilesKey, models.ModelProfiles{
		Revision: 2,
		Profiles: []models.ModelProfile{{
			ID: "p", Name: "P",
			Tiers: map[string]models.ModelTier{
				"dev": {
					CandidatePolicy: models.CandidatePolicyOrdered,
					Candidates: []models.TierCandidate{
						{Launcher: "claude", Model: "m-claude"},
						{Launcher: "codex-b", Model: "m-codex"},
					},
				},
			},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	st.mu.Lock()
	row := st.rows[todoID]
	row.Candidate, row.Of = 1, 2
	st.rows[todoID] = row
	st.mu.Unlock()
	hub.mu.Lock()
	hub.sessions["healthy-disk"] = []proto.Session{{
		SessionID: prevSess, MachineID: "healthy-disk", Status: proto.StatusOffline,
		Agent: "codex", Launcher: "codex-b", Model: "m-codex", Cwd: "/home/dev/repo",
	}}
	hub.mu.Unlock()
	return svc, hub, st, todoID
}

func TestContinuationKeepsSecondaryCandidateConsistentBetweenHandoffAndStart(t *testing.T) {
	svc, hub, st, todoID := setupContinuationKeepIntegration(t)
	ctx := t.Context()

	args, _ := json.Marshal(map[string]any{"tasks": []any{map[string]any{
		"title": "Follow up", "prompt": "Continue the work", "machine": "healthy-disk", "cwd": "/home/dev/repo",
		"readonly": true, "tier": "dev", "continues": todoID, "continues_why": "keep going",
		"goal": "finish the change", "done_when": []any{"tests pass"},
	}}})
	res := svc.Tool(ctx, assistant.ToolCall{MachineID: "hub-box", SessionID: "main-sess", Name: "task_plan", Arguments: args})
	if res.IsError {
		t.Fatalf("task_plan failed: %+v", res)
	}
	select {
	case machine := <-hub.starts:
		if machine != "healthy-disk" {
			t.Fatalf("started on %q, want healthy-disk", machine)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for continuation start; plan result=%s", res.Content[0].Text)
	}

	hub.mu.Lock()
	raw := hub.lastStart
	hub.mu.Unlock()
	var start struct {
		Launcher string `json:"launcher"`
		Model    string `json:"model"`
		Prompt   string `json:"prompt"`
	}
	if err := json.Unmarshal(raw, &start); err != nil {
		t.Fatal(err)
	}
	if start.Launcher != "codex-b" || start.Model != "m-codex" {
		t.Fatalf("launched process drifted from kept candidate: launcher=%q model=%q", start.Launcher, start.Model)
	}
	if !strings.Contains(start.Prompt, "strategy same_profile_refresh") {
		t.Fatalf("expected same_profile_refresh handoff, got prompt:\n%s", start.Prompt)
	}
	if strings.Contains(start.Prompt, "m-claude") {
		t.Fatalf("handoff leaked first-candidate model m-claude:\n%s", start.Prompt)
	}
	handoffs, _ := todohandoff.NewRepository(st).List(ctx, todoID)
	if len(handoffs) != 1 || handoffs[0].Strategy != "same_profile_refresh" || handoffs[0].TargetLauncher != "codex-b" || handoffs[0].TargetModel != "m-codex" || handoffs[0].TargetTier != "dev" {
		t.Fatalf("persisted handoff mismatched launched process: %+v", handoffs)
	}
}

func TestContinuationExplicitLauncherOverrideStillSwitchesFromKeptCandidate(t *testing.T) {
	svc, hub, st, todoID := setupContinuationKeepIntegration(t)
	ctx := t.Context()

	args, _ := json.Marshal(map[string]any{"tasks": []any{map[string]any{
		"title": "Switch engine", "prompt": "Switch to claude", "machine": "healthy-disk", "cwd": "/home/dev/repo",
		"readonly": true, "tier": "dev", "launcher": "claude", "model": "m-claude",
		"continues": todoID, "continues_why": "explicit switch",
		"goal": "finish on claude", "done_when": []any{"tests pass"},
	}}})
	res := svc.Tool(ctx, assistant.ToolCall{MachineID: "hub-box", SessionID: "main-sess", Name: "task_plan", Arguments: args})
	if res.IsError {
		t.Fatalf("task_plan failed: %+v", res)
	}
	if id := planIDRe.FindString(res.Content[0].Text); id != "" {
		w := httptest.NewRecorder()
		svc.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/"+id+"/start", strings.NewReader(`{}`)))
		if w.Code != http.StatusOK && w.Code != http.StatusConflict {
			t.Fatalf("start plan: %d %s", w.Code, w.Body.String())
		}
	}
	select {
	case <-hub.starts:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for explicit-override continuation start")
	}

	hub.mu.Lock()
	raw := hub.lastStart
	hub.mu.Unlock()
	var start struct {
		Launcher string `json:"launcher"`
		Model    string `json:"model"`
		Prompt   string `json:"prompt"`
	}
	if err := json.Unmarshal(raw, &start); err != nil {
		t.Fatal(err)
	}
	if start.Launcher != "claude" || start.Model != "m-claude" {
		t.Fatalf("explicit override did not launch claude/m-claude: launcher=%q model=%q", start.Launcher, start.Model)
	}
	if strings.Contains(start.Prompt, "strategy same_profile_refresh") {
		t.Fatalf("explicit engine switch should not emit same_profile_refresh:\n%s", start.Prompt)
	}
	handoffs, _ := todohandoff.NewRepository(st).List(ctx, todoID)
	if len(handoffs) != 1 || handoffs[0].Strategy == "same_profile_refresh" || handoffs[0].TargetLauncher != "claude" || handoffs[0].TargetModel != "m-claude" {
		t.Fatalf("explicit switch persisted handoff mismatch: %+v", handoffs)
	}
}
