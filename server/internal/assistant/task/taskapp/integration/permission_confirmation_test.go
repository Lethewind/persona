package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

type permTestHub struct {
	*resumeFakeHub
	mu             sync.Mutex
	launchers      []proto.Launcher
	scratchCalls   []nodeproto.ScratchWorkspaceRequest
	failStart      error
	nextSeq        int
	decisionReply  string
	loseRetryReply bool
}

func newPermTestHub(launchers ...proto.Launcher) *permTestHub {
	base := newResumeFakeHub()
	base.devices = []assistant.Device{
		{ID: "server", Name: "Server", Home: "/home/server", Online: true, Reachable: true},
		{ID: "box", Name: "Box", Home: "/home/me", Online: true, Reachable: true, ScratchWorkspace: true, ClaudeVersion: "2.1.0"},
	}
	base.setSessions("server", proto.Session{
		SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/server/.persona/assistant",
	})
	if len(launchers) == 0 {
		launchers = []proto.Launcher{{Name: "claude", Agent: "claude"}, {Name: "codex", Agent: "codex"}}
	}
	return &permTestHub{resumeFakeHub: base, launchers: launchers}
}

func (h *permTestHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	switch p.Method {
	case w.DeviceSessionGet:
		var in struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(p.Params, &in)
		h.resumeFakeHub.mu.Lock()
		list := slices.Clone(h.resumeFakeHub.sessions[p.Device])
		h.resumeFakeHub.mu.Unlock()
		for _, s := range list {
			if s.SessionID == in.SessionID {
				return json.Marshal(map[string]any{"ok": true, "session": s})
			}
		}
		return json.Marshal(map[string]any{"ok": false})
	case w.DeviceLaunchersCheck:
		var in struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(p.Params, &in)
		return json.Marshal(proto.LauncherCheck{OK: true, Agent: "claude", Model: "m", Answer: "ok"})
	case w.DeviceLaunchersModelCheck:
		return json.Marshal(map[string]any{"agent": "claude"})
	case "launchers.probe":
		return json.Marshal(map[string]any{"detail": proto.LauncherDetail{Agent: "claude"}})
	case w.DeviceLaunchersList:
		var in struct {
			Source string `json:"source"`
		}
		_ = json.Unmarshal(p.Params, &in)
		h.mu.Lock()
		list := slices.Clone(h.launchers)
		h.mu.Unlock()
		if in.Source == proto.ExternalLauncherSource {
			return json.Marshal(models.LauncherListing{Source: proto.ExternalLauncherSource, Launchers: []proto.Launcher{}})
		}
		return json.Marshal(map[string]any{"launchers": list})
	case nodeproto.MethodWorkspaceScratchPrepare:
		var req nodeproto.ScratchWorkspaceRequest
		_ = json.Unmarshal(p.Params, &req)
		h.mu.Lock()
		h.scratchCalls = append(h.scratchCalls, req)
		h.mu.Unlock()
		return json.Marshal(nodeproto.ScratchWorkspaceResult{
			Path:    "/home/me/.persona/scratch/" + string(req.TodoID),
			Created: !req.DryRun,
		})
	case "workspace.resolve":
		var in struct {
			Path string `json:"path"`
		}
		_ = json.Unmarshal(p.Params, &in)
		cwd := strings.TrimSpace(in.Path)
		return json.Marshal(proto.Workspace{ID: cwd, Cwd: cwd, Available: true})
	case "worktree.status":
		return json.Marshal(proto.WorktreeStatus{})
	case w.DeviceSessionStart:
		var m map[string]any
		_ = json.Unmarshal(p.Params, &m)
		h.mu.Lock()
		h.starts = append(h.starts, m)
		err := h.failStart
		if err != nil {
			h.mu.Unlock()
			return nil, err
		}
		h.nextSeq++
		sid := fmt.Sprintf("perm-sess-%d", h.nextSeq)
		lost := h.loseRetryReply && h.nextSeq == 2
		if lost {
			sid, _ = m["session_id"].(string)
		}
		h.mu.Unlock()
		cwd, _ := m["cwd"].(string)
		mode, _ := m["permission_mode"].(string)
		launcher, _ := m["launcher"].(string)
		agent := "claude"
		if strings.Contains(launcher, "codex") {
			agent = "codex"
		}
		sess := proto.Session{
			SessionID: sid, MachineID: p.Device, Agent: agent, Launcher: launcher,
			Cwd: cwd, PermissionMode: mode, Status: proto.StatusWorking, StartedByPersona: true, UpdatedAt: time.Now().UTC(),
		}
		h.resumeFakeHub.mu.Lock()
		h.resumeFakeHub.sessions[p.Device] = append(h.resumeFakeHub.sessions[p.Device], sess)
		h.resumeFakeHub.mu.Unlock()
		if lost {
			return nil, context.DeadlineExceeded
		}
		return json.Marshal(map[string]any{"session": sess})
	}
	return h.resumeFakeHub.DeviceCall(ctx, p)
}

func (h *permTestHub) startedList() []map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]map[string]any, len(h.starts))
	copy(out, h.starts)
	return out
}

func setupPermService(t *testing.T, hub *permTestHub) (*assistant.Service, *db.DB) {
	t.Helper()
	database := openIsolatedManagerDB(t)
	if err := database.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id":    "server",
		"main":          "conv1",
		"done_delay_ms": 1,
	}); err != nil {
		t.Fatal(err)
	}
	svc := assistant.New(assistant.Options{
		Hub:   hub,
		Store: func() assistant.Store { return database },
		Logf:  safeTestLogf(t),
	})
	t.Cleanup(svc.Close)
	return svc, database
}

func permHTTP(t *testing.T, svc *assistant.Service, method, path string, body any, role string, wantStatus int) []byte {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(data)
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	if role != "" {
		req.Header.Set("X-Persona-Role", role)
	} else {
		req.Header.Set("X-Persona-Role", "full")
	}
	if method == http.MethodPut && path == "/api/v1/assistant" {
		req.Header.Set(w.ManagerHeader, "assistant")
	}
	if method == http.MethodPost && strings.Contains(path, "/accept") {
		req.Header.Set(w.PersonHeader, "1")
	}
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	if rec.Code != wantStatus {
		t.Fatalf("%s %s = %d, want %d: %s", method, path, rec.Code, wantStatus, rec.Body.String())
	}
	return rec.Body.Bytes()
}

func createPlanID(t *testing.T, svc *assistant.Service, tasks []map[string]any) string {
	t.Helper()
	for _, task := range tasks {
		if _, ok := task["role"]; !ok {
			task["role"] = "worker"
		}
		if ro, _ := task["readonly"].(bool); ro {
			if _, ok := task["goal"]; !ok {
				task["goal"] = "Produce review findings"
			}
		} else {
			if _, ok := task["done_when"]; !ok {
				task["done_when"] = []string{"Changes verified"}
			}
		}
	}
	out, err := runToolOn(t, svc, "server", "conv1", "task_plan", map[string]any{"tasks": tasks})
	if err != nil {
		t.Fatalf("task_plan: %v (%s)", err, out)
	}
	raw, _ := json.Marshal(map[string]any{"raw": out})
	_ = raw
	// Parse plan ID from GET /api/v1/task-plans
	body := permHTTP(t, svc, http.MethodGet, "/api/v1/task-plans", nil, "", http.StatusOK)
	var list struct {
		Plans []struct {
			ID string `json:"id"`
		} `json:"plans"`
	}
	if err := json.Unmarshal(body, &list); err != nil || len(list.Plans) == 0 {
		t.Fatalf("list plans: %v (%s)", err, body)
	}
	return list.Plans[len(list.Plans)-1].ID
}

// savedEarlier saves plan id again as an earlier hub would have, its task i in a named mode its card cannot confirm,
// and returns the copy's id.
func savedEarlier(t *testing.T, database *db.DB, id string, i int, mode string) string {
	t.Helper()
	row, err := database.TaskPlan(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	var tasks []map[string]any
	if err := json.Unmarshal(row.Tasks, &tasks); err != nil {
		t.Fatal(err)
	}
	tasks[i]["permission"], tasks[i]["caller_permission"] = mode, mode
	if resolved, ok := tasks[i]["resolved"].(map[string]any); ok {
		resolved["legacy_mode"] = mode
	}
	copied := *row
	copied.ID = id + "e"
	if copied.Tasks, err = json.Marshal(tasks); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateTaskPlan(t.Context(), copied); err != nil {
		t.Fatal(err)
	}
	return copied.ID
}

// The row the owner starts later is one that only turned unsupported after its plan was saved (task_plan refuses a
// plan with one that already is): an earlier hub's plan with a Codex task in a named default.
func TestBatchPermissionPartialStartAndResume(t *testing.T) {
	hub := newPermTestHub(proto.Launcher{Name: "claude", Agent: "claude"}, proto.Launcher{Name: "codex", Agent: "codex"})
	svc, database := setupPermService(t, hub)
	planID := savedEarlier(t, database, createPlanID(t, svc, []map[string]any{
		{"title": "Trip", "prompt": "Plan a trip", "machine": "box", "launcher": "claude", "permission": proto.ModeBypass, "workspace": "scratch"},
		{"title": "Journal", "prompt": "Write a journal", "machine": "box", "launcher": "codex", "permission": proto.ModeBypass, "workspace": "scratch"},
	}), 1, proto.ModeDefault)

	// Preview must be dry-run only and identify ready + unsupported tasks.
	raw := permHTTP(t, svc, http.MethodPost, "/api/v1/task-plans/"+planID+"/permission-preview", map[string]any{}, "", http.StatusOK)
	var review w.PlanPermissionReview
	if err := json.Unmarshal(raw, &review); err != nil {
		t.Fatal(err)
	}
	if review.ReadyCount != 1 || review.BlockedCount != 1 || review.Permissions[0].Effective != proto.ModeBypass || review.Permissions[1].Reason != "unsupported" {
		t.Fatalf("unexpected review: %+v", review)
	}
	hub.mu.Lock()
	for _, sc := range hub.scratchCalls {
		if !sc.DryRun {
			hub.mu.Unlock()
			t.Fatalf("preview created workspace: %+v", sc)
		}
	}
	hub.mu.Unlock()

	// Without start_ready_only or without permissions -> 409.
	permHTTP(t, svc, http.MethodPost, "/api/v1/task-plans/"+planID+"/permission-start", map[string]any{"permissions": review.Permissions}, "", http.StatusConflict)
	permHTTP(t, svc, http.MethodPost, "/api/v1/task-plans/"+planID+"/permission-start", map[string]any{"start_ready_only": true}, "", http.StatusConflict)

	// Partial start dispatches only the ready task.
	permHTTP(t, svc, http.MethodPost, "/api/v1/task-plans/"+planID+"/permission-start", map[string]any{"permissions": review.Permissions, "start_ready_only": true}, "", http.StatusOK)
	waitWorkspaceCond(t, "first task start", func() bool { return len(hub.startedList()) == 1 })
	if got := hub.startedList()[0]["permission_mode"]; got != proto.ModeBypass {
		t.Fatalf("first task mode = %v, want %s", got, proto.ModeBypass)
	}

	// Replaying stale start_ready_only -> 409.
	permHTTP(t, svc, http.MethodPost, "/api/v1/task-plans/"+planID+"/permission-start", map[string]any{"permissions": review.Permissions, "start_ready_only": true}, "", http.StatusConflict)

	// Deferred task remains pending on the original plan; preview with edited mode succeeds.
	row, err := database.TaskPlan(t.Context(), planID)
	if err != nil {
		t.Fatal(err)
	}
	if row.State != "started" {
		t.Fatalf("plan state = %s, want started", row.State)
	}
	resumeBody := map[string]any{"tasks": []map[string]any{{"title": "Ignored", "permission": proto.ModeDefault}, {"permission": proto.ModeBypass}}}
	raw = permHTTP(t, svc, http.MethodPost, "/api/v1/task-plans/"+planID+"/permission-preview", resumeBody, "", http.StatusOK)
	var resumeRev w.PlanPermissionReview
	if err := json.Unmarshal(raw, &resumeRev); err != nil {
		t.Fatal(err)
	}
	if resumeRev.ReadyCount != 1 || resumeRev.BlockedCount != 0 || resumeRev.Permissions[0].Revision != "" || resumeRev.Permissions[1].Effective != proto.ModeBypass {
		t.Fatalf("unexpected resume review: %+v", resumeRev)
	}
	resumeBody["permissions"] = resumeRev.Permissions
	permHTTP(t, svc, http.MethodPost, "/api/v1/task-plans/"+planID+"/permission-start", resumeBody, "", http.StatusOK)
	waitWorkspaceCond(t, "second task start", func() bool { return len(hub.startedList()) == 2 })
	if got := hub.startedList()[1]["permission_mode"]; got != proto.ModeBypass {
		t.Fatalf("second task mode = %v, want %s", got, proto.ModeBypass)
	}

	// Idempotent replay does not start a 3rd task.
	replayRaw := permHTTP(t, svc, http.MethodPost, "/api/v1/task-plans/"+planID+"/permission-start", resumeBody, "", http.StatusOK)
	var replayResp struct {
		Plan struct {
			State string `json:"state"`
			Tasks []struct {
				PermissionDeferred bool `json:"permission_deferred"`
			} `json:"tasks"`
		} `json:"plan"`
	}
	if err := json.Unmarshal(replayRaw, &replayResp); err != nil {
		t.Fatal(err)
	}
	if replayResp.Plan.State != "started" {
		t.Fatalf("replay plan state = %s, want started", replayResp.Plan.State)
	}
	for i, task := range replayResp.Plan.Tasks {
		if task.PermissionDeferred {
			t.Fatalf("replay task %d remained deferred", i)
		}
	}
	row, err = database.TaskPlan(t.Context(), planID)
	if err != nil {
		t.Fatal(err)
	}
	if row.State != "started" {
		t.Fatalf("plan state after replay = %s, want started", row.State)
	}
	if got := len(hub.startedList()); got != 2 {
		t.Fatalf("replay started extra task: count=%d", got)
	}
}

func TestBatchPermissionUnverifiedTargetPauses(t *testing.T) {
	hub := newPermTestHub()
	svc, database := setupPermService(t, hub)
	planID := createPlanID(t, svc, []map[string]any{
		{"title": "Check", "prompt": "Check logs", "machine": "box", "launcher": "claude", "permission": proto.ModeBypass, "workspace": "scratch"},
	})
	hub.setReachable("box", false)
	raw := permHTTP(t, svc, http.MethodPost, "/api/v1/task-plans/"+planID+"/permission-preview", map[string]any{}, "", http.StatusOK)
	var review w.PlanPermissionReview
	if err := json.Unmarshal(raw, &review); err != nil {
		t.Fatal(err)
	}
	if review.ReadyCount != 0 || review.BlockedCount != 1 || review.Permissions[0].Reason != "unverified" {
		t.Fatalf("unverified review = %+v", review)
	}
	for _, readyOnly := range []bool{false, true} {
		permHTTP(t, svc, http.MethodPost, "/api/v1/task-plans/"+planID+"/permission-start", map[string]any{"permissions": review.Permissions, "start_ready_only": readyOnly}, "", http.StatusConflict)
	}
	row, err := database.TaskPlan(t.Context(), planID)
	if err != nil || row.State != "open" || len(hub.startedList()) > 0 {
		t.Fatalf("unverified preview started a task: state=%s err=%v starts=%d", row.State, err, len(hub.startedList()))
	}
}

func TestRetryPermissionReverification(t *testing.T) {
	hub := newPermTestHub(proto.Launcher{Name: "claude", Agent: "claude", Source: "zshrc"}, proto.Launcher{Name: "codex", Agent: "codex", Source: "zshrc"})
	svc, _ := setupPermService(t, hub)
	planID := createPlanID(t, svc, []map[string]any{
		{"title": "Repair", "prompt": "Repair code", "machine": "box", "cwd": "/code/app", "launcher": "claude", "permission": proto.ModeBypass},
	})
	raw := permHTTP(t, svc, http.MethodPost, "/api/v1/task-plans/"+planID+"/permission-preview", map[string]any{}, "", http.StatusOK)
	var review w.PlanPermissionReview
	if err := json.Unmarshal(raw, &review); err != nil {
		t.Fatal(err)
	}
	hub.mu.Lock()
	hub.failStart = errors.New("disk full")
	hub.mu.Unlock()
	permHTTP(t, svc, http.MethodPost, "/api/v1/task-plans/"+planID+"/permission-start", map[string]any{"permissions": review.Permissions}, "", http.StatusOK)

	var todoID string
	waitWorkspaceCond(t, "failed start todo", func() bool {
		body := permHTTP(t, svc, http.MethodGet, "/api/v1/todos", nil, "", http.StatusOK)
		var list struct {
			Todos []struct {
				ID         string `json:"id"`
				StartError string `json:"start_error"`
			} `json:"todos"`
		}
		if json.Unmarshal(body, &list) == nil && len(list.Todos) == 1 && list.Todos[0].StartError != "" {
			todoID = list.Todos[0].ID
			return true
		}
		return false
	})

	before := len(hub.startedList())
	resp := permHTTP(t, svc, http.MethodPost, "/api/v1/todos/"+todoID+"/retry", map[string]any{"launcher": "codex"}, "", http.StatusConflict)
	if !strings.Contains(string(resp), "execution_permission_changed") {
		t.Fatalf("unexpected conflict body: %s", resp)
	}
	hub.mu.Lock()
	hub.failStart = nil
	hub.mu.Unlock()
	permHTTP(t, svc, http.MethodPost, "/api/v1/todos/"+todoID+"/retry", map[string]any{"launcher": "claude"}, "", http.StatusOK)
	waitWorkspaceCond(t, "retried start", func() bool { return len(hub.startedList()) > before })
	if last := hub.startedList()[len(hub.startedList())-1]; last["launcher"] != "claude" || last["permission_mode"] != proto.ModeBypass {
		t.Fatalf("retry lost confirmed target/mode: %+v", last)
	}
}

func TestBatchPermissionPreviewGuards(t *testing.T) {
	hub := newPermTestHub()
	svc, database := setupPermService(t, hub)
	planID := createPlanID(t, svc, []map[string]any{
		{"title": "C", "prompt": "C", "machine": "box", "launcher": "claude", "permission": proto.ModePlan, "workspace": "scratch", "readonly": true},
		{"title": "B", "prompt": "B", "machine": "box", "launcher": "claude", "permission": proto.ModeBypass, "workspace": "scratch"},
	})
	edits := map[string]any{"tasks": []map[string]any{{"permission": "auto"}, {}}}
	raw := permHTTP(t, svc, http.MethodPost, "/api/v1/task-plans/"+planID+"/permission-preview", edits, "", http.StatusOK)
	var review w.PlanPermissionReview
	if err := json.Unmarshal(raw, &review); err != nil {
		t.Fatal(err)
	}
	if review.Permissions[0].Reason != "readonly" || review.Permissions[1].Reason != "" {
		t.Fatalf("unexpected guard review: %+v", review)
	}

	// Tampered preview -> 409.
	tampered := slices.Clone(review.Permissions)
	tampered[1].Effective = proto.ModeDefault
	permHTTP(t, svc, http.MethodPost, "/api/v1/task-plans/"+planID+"/permission-start", map[string]any{"skip_indices": []int{0}, "permissions": tampered}, "", http.StatusConflict)

	// Conflicting skip + allow_overlap -> 400.
	permHTTP(t, svc, http.MethodPost, "/api/v1/task-plans/"+planID+"/permission-preview", map[string]any{"skip_indices": []int{0}, "allow_overlap_indices": []int{0}}, "", http.StatusBadRequest)

	// Read-only role -> 403.
	for _, ep := range []string{"permission-preview", "permission-start"} {
		permHTTP(t, svc, http.MethodPost, "/api/v1/task-plans/"+planID+"/"+ep, map[string]any{}, "readonly", http.StatusForbidden)
	}
	row, err := database.TaskPlan(t.Context(), planID)
	if err != nil || row.State != "open" || len(hub.startedList()) > 0 {
		t.Fatalf("refused preview mutated plan: state=%s err=%v starts=%d", row.State, err, len(hub.startedList()))
	}
}

func TestRoleUsesCodingPermissionWithoutChangingItsModel(t *testing.T) {
	hub := newPermTestHub()
	svc, database := setupPermService(t, hub)
	profile := models.ModelProfiles{Profiles: []models.ModelProfile{{
		ID: "economy", Name: "Economy", DefaultRole: "dev",
		Tiers: map[string]models.ModelTier{
			"dev": {Launcher: "claude", Model: "role-model", PermissionMode: "acceptEdits"},
		},
	}}}
	if err := database.PutSetting(t.Context(), models.ModelProfilesKey, profile); err != nil {
		t.Fatal(err)
	}
	if err := database.PutSetting(t.Context(), models.ModelProfileStateKey, models.ModelProfileState{Active: "economy"}); err != nil {
		t.Fatal(err)
	}
	if err := database.PutSetting(t.Context(), models.ModelRecordKey("agent.new"), models.ModelRecord{
		Revision: 1,
		Binding:  w.ModelBinding{Provider: "launcher.codex", Model: "unused-model", PermissionMode: proto.ModeDefault},
	}); err != nil {
		t.Fatal(err)
	}
	planID := createPlanID(t, svc, []map[string]any{
		{"title": "Role task", "prompt": "Edit code", "machine": "box", "cwd": "/code/app", "tier": "dev"},
	})
	raw := permHTTP(t, svc, http.MethodPost, "/api/v1/task-plans/"+planID+"/permission-preview", map[string]any{}, "", http.StatusOK)
	var review w.PlanPermissionReview
	if err := json.Unmarshal(raw, &review); err != nil {
		t.Fatal(err)
	}
	p := review.Permissions[0]
	if p.Effective != "acceptEdits" || p.Source != "role" || p.RoleHandle != "dev" || p.Reason != "" {
		t.Fatalf("unexpected role preview: %+v", p)
	}

	// One-time override gets source="once".
	raw = permHTTP(t, svc, http.MethodPost, "/api/v1/task-plans/"+planID+"/permission-preview", map[string]any{"tasks": []map[string]any{{"permission": proto.ModeBypass}}}, "", http.StatusOK)
	if err := json.Unmarshal(raw, &review); err != nil {
		t.Fatal(err)
	}
	if review.Permissions[0].Effective != proto.ModeBypass || review.Permissions[0].Source != "once" {
		t.Fatalf("unexpected one-time override: %+v", review.Permissions[0])
	}
}

func TestTaskPermissionPreviewNativeOnlyWithoutIntent(t *testing.T) {
	hub := newPermTestHub(proto.Launcher{Name: "codex", Agent: "codex", Source: "zshrc"})
	svc, database := setupPermService(t, hub)
	if err := database.PutSetting(t.Context(), models.ModelRecordKey("agent.new"), models.ModelRecord{
		Revision: 1,
		Binding:  w.ModelBinding{Provider: "launcher.codex"},
	}); err != nil {
		t.Fatal(err)
	}
	planID := createPlanID(t, svc, []map[string]any{
		{"title": "Native", "prompt": "Inspect", "machine": "box", "cwd": "/code/app", "launcher": "codex"},
	})
	raw := permHTTP(t, svc, http.MethodPost, "/api/v1/task-plans/"+planID+"/permission-preview", map[string]any{}, "", http.StatusOK)
	var review w.PlanPermissionReview
	if err := json.Unmarshal(raw, &review); err != nil {
		t.Fatal(err)
	}
	if review.Permissions[0].Source != "native" || review.Permissions[0].Reason != "" || review.Permissions[0].Effective != "" {
		t.Fatalf("expected native default: %+v", review.Permissions[0])
	}

	// Explicit auto must NOT silently fall back to native.
	raw = permHTTP(t, svc, http.MethodPost, "/api/v1/task-plans/"+planID+"/permission-preview", map[string]any{"tasks": []map[string]any{{"permission": "auto"}}}, "", http.StatusOK)
	if err := json.Unmarshal(raw, &review); err != nil {
		t.Fatal(err)
	}
	if review.Permissions[0].Reason != "unsupported" || review.Permissions[0].Source == "native" {
		t.Fatalf("explicit auto fell back to native: %+v", review.Permissions[0])
	}
}

func TestExecutionPermissionDecision(t *testing.T) {
	hub := newPermTestHub()
	svc, database := setupPermService(t, hub)
	if err := database.PutSetting(t.Context(), models.ModelRecordKey("agent.new"), models.ModelRecord{
		Revision: 1,
		Binding:  w.ModelBinding{Provider: "launcher.claude", PermissionMode: proto.ModeBypass},
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	hub.setSessions("box", proto.Session{
		SessionID: "rev00001", MachineID: "box", Agent: "codex", Launcher: "codex",
		Cwd: "/code/app", PermissionMode: proto.ModePlan, Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: now,
	})
	if _, err := runToolOn(t, svc, "server", "conv1", "agent_send", map[string]any{
		"machine": "box", "session_id": "rev00001", "text": "Review code",
		"task": map[string]any{"title": "Review", "readonly": true, "done_when": []string{"findings posted"}},
	}); err != nil {
		t.Fatalf("agent_send: %v", err)
	}
	rawTodos := permHTTP(t, svc, http.MethodGet, "/api/v1/todos", nil, "", http.StatusOK)
	var list struct {
		Todos []struct {
			ID string `json:"id"`
		} `json:"todos"`
	}
	if err := json.Unmarshal(rawTodos, &list); err != nil || len(list.Todos) != 1 {
		t.Fatalf("todos: %v (%s)", err, rawTodos)
	}
	todoID := list.Todos[0].ID

	// Raise a decision with grants_execute on one option.
	res := svc.Tool(t.Context(), assistant.ToolCall{
		MachineID: "server", SessionID: "conv1", Name: "task_review",
		Arguments: json.RawMessage(`{"todo_id":"` + todoID + `","verdict":"needs_user","why_owner":"irreversible","prior_decision":"none","new_context":"review found a writable fix is needed","headline":"Choose next step","recommend":"Repair","cost_of_waiting":"Blocked","options":[{"label":"Repair","leads_to":"Edit code","grants_execute":true},{"label":"Inspect","leads_to":"Keep reading"}]}`),
	})
	if res.IsError {
		t.Fatalf("task_review: %+v", res)
	}

	rawTodo := permHTTP(t, svc, http.MethodGet, "/api/v1/todos/"+todoID, nil, "", http.StatusOK)
	var todoResp struct {
		Todo struct {
			Ask *struct {
				AskedAt string `json:"asked_at"`
				Options []struct {
					Label               string                     `json:"label"`
					ExecutionPermission *w.TodoExecutionPermission `json:"execution_permission"`
				} `json:"options"`
			} `json:"ask"`
		} `json:"todo"`
	}
	if err := json.Unmarshal(rawTodo, &todoResp); err != nil || todoResp.Todo.Ask == nil {
		t.Fatalf("todo ask: %v (%s)", err, rawTodo)
	}
	ask := todoResp.Todo.Ask
	idx := slices.IndexFunc(ask.Options, func(o struct {
		Label               string                     `json:"label"`
		ExecutionPermission *w.TodoExecutionPermission `json:"execution_permission"`
	}) bool {
		return o.Label == "Repair"
	})
	if idx < 0 || ask.Options[idx].ExecutionPermission == nil {
		t.Fatalf("missing execution_permission on grant option: %+v", ask.Options)
	}
	offer := ask.Options[idx].ExecutionPermission
	if offer.Mode != proto.ModeBypass || offer.Source != "agent" || offer.Workspace != "/code/app" || !slices.Contains(offer.AllowedModes, proto.ModeDefault) {
		t.Fatalf("unexpected offer: %+v", offer)
	}

	// Missing mode/revision -> 409.
	permHTTP(t, svc, http.MethodPost, "/api/v1/todos/"+todoID+"/accept", map[string]string{"asked_at": ask.AskedAt, "option": "Repair"}, "", http.StatusConflict)
	// Bogus mode -> 409.
	permHTTP(t, svc, http.MethodPost, "/api/v1/todos/"+todoID+"/accept", map[string]string{"asked_at": ask.AskedAt, "option": "Repair", "execution_mode": "bogus", "execution_revision": offer.Revision}, "", http.StatusConflict)
	// Valid accept -> 200 + idempotent replay 200 + different mode replay 409.
	permHTTP(t, svc, http.MethodPost, "/api/v1/todos/"+todoID+"/accept", map[string]string{"asked_at": ask.AskedAt, "option": "Repair", "execution_mode": proto.ModeDefault, "execution_revision": offer.Revision}, "", http.StatusOK)
	permHTTP(t, svc, http.MethodPost, "/api/v1/todos/"+todoID+"/accept", map[string]string{"asked_at": ask.AskedAt, "option": "Repair", "execution_mode": proto.ModeDefault, "execution_revision": offer.Revision}, "", http.StatusOK)
	permHTTP(t, svc, http.MethodPost, "/api/v1/todos/"+todoID+"/accept", map[string]string{"asked_at": ask.AskedAt, "option": "Repair", "execution_mode": proto.ModeBypass, "execution_revision": offer.Revision}, "", http.StatusConflict)
}

func TestAgentStartConfirmedPlanRetry(t *testing.T) {
	for _, tc := range []struct {
		name, capability, want string
		lost                   bool
	}{
		{"plan", "plan", "workspace", false}, {"workspace", "workspace", "workspace", false},
		{"full", "full", "full", false}, {"bare", "", "readonly", false}, {"lost reply", "full", "full", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub := newPermTestHub()
			hub.loseRetryReply = tc.lost
			svc, database := setupPermService(t, hub)
			permHTTP(t, svc, http.MethodPut, "/api/v1/assistant", map[string]any{"default_permission_mode": proto.ModeBypass}, "", http.StatusOK)
			id := createPlanID(t, svc, []map[string]any{{
				"title": "Repair retry", "prompt": "Plan a retry fix", "machine": "box", "launcher": "claude",
				"cwd": "/code/app", "permission": proto.ModePlan, "capability": tc.capability, "goal": "Review the retry",
			}})
			endpoint := "/api/v1/task-plans/" + id + "/permission-"
			var review w.PlanPermissionReview
			raw := permHTTP(t, svc, http.MethodPost, endpoint+"preview", map[string]any{}, "", http.StatusOK)
			if err := json.Unmarshal(raw, &review); err != nil || review.ReadyCount != 1 || review.Permissions[0].Effective != proto.ModePlan {
				t.Fatalf("preview: %+v, %v", review, err)
			}
			permHTTP(t, svc, http.MethodPost, endpoint+"start", map[string]any{"permissions": review.Permissions}, "", http.StatusOK)
			waitWorkspaceCond(t, "initial worker", func() bool { return len(hub.startedList()) == 1 })
			todo := waitTodoIDIn(t, svc)
			waitWorkspaceCond(t, "initial binding", func() bool {
				v, ok := todoByID(t, svc, todo)
				return ok && len(v.Agents) == 1
			})
			_, err := runToolJSON(t, svc, "conv1", "agent_start", map[string]any{
				"todo_id": todo, "machine": "box", "cwd": "/code/app", "launcher": "claude", "prompt": "Retry the plan",
			})
			if err != nil {
				t.Fatal(err)
			}
			starts := hub.startedList()
			if len(starts) != 2 {
				t.Fatalf("starts = %d", len(starts))
			}
			for i, start := range starts {
				sid := fmt.Sprintf("perm-sess-%d", i+1)
				if tc.lost && i == 1 {
					sid, _ = start["session_id"].(string)
				}
				row, err := database.Custody(t.Context(), "box", sid)
				var launch w.ResolvedLaunchWire
				if err != nil || row == nil || json.Unmarshal(row.ResolvedLaunch, &launch) != nil {
					t.Fatalf("worker %d custody: %+v, %v", i, row, err)
				}
				if tc.want == "workspace" && start["plan_then"] != proto.ModeDefault || tc.want == "full" && start["plan_then"] != proto.ModeBypass {
					t.Errorf("worker %d plan_then=%v for %q", i, start["plan_then"], tc.want)
				}
				if launch.Capability != tc.want || start["permission_mode"] != proto.ModePlan || (start["enforce_readonly"] == true) != (tc.want == "readonly") {
					t.Errorf("worker %d capability=%q mode=%v readonly=%v", i, launch.Capability, start["permission_mode"], start["enforce_readonly"])
				}
			}
		})
	}
}
