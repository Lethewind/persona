package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

type workspaceStartHub struct {
	*resumeFakeHub
	wsMu           sync.Mutex
	home           string
	repoRoot       string
	physical       map[string]*taskworkspace.Record
	overrideRoot   func(todoID string) string
	acquireErr     error
	nextSessionSeq int
	backendStarts  []map[string]any
}

func newWorkspaceStartHub(home, repoRoot string) *workspaceStartHub {
	base := newResumeFakeHub()
	base.devices = []assistant.Device{
		{ID: "server", Name: "Server", Home: "/home/server", Online: true, Reachable: true},
		{ID: "box", Name: "Box", Home: home, Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
	}
	base.setSessions("server", proto.Session{
		SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant",
	})
	return &workspaceStartHub{
		resumeFakeHub: base,
		home:          home,
		repoRoot:      repoRoot,
		physical:      map[string]*taskworkspace.Record{},
	}
}

func (h *workspaceStartHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == w.DeviceSessionItems {
		var in struct {
			SessionID string `json:"session_id"`
		}
		if json.Unmarshal(p.Params, &in) == nil && in.SessionID == "conv1" {
			return json.RawMessage(`{"items":[{"role":"user","kind":"text","text":"Proceed"}]}`), nil
		}
	}
	if p.Method == w.DeviceAssistantSend || p.Method == w.DeviceSessionSend || p.Method == w.DeviceSessionSendOnce {
		var m map[string]any
		_ = json.Unmarshal(p.Params, &m)
		if len(m) == 0 {
			b, _ := json.Marshal(p.Params)
			_ = json.Unmarshal(b, &m)
		}
		h.resumeFakeHub.mu.Lock()
		h.resumeFakeHub.sends = append(h.resumeFakeHub.sends, m)
		h.resumeFakeHub.mu.Unlock()
		return json.RawMessage(`{"ok":true}`), nil
	}
	switch p.Method {
	case "workspace.resolve":
		var in struct {
			Path string `json:"path"`
		}
		b, _ := json.Marshal(p.Params)
		_ = json.Unmarshal(b, &in)
		cwd := strings.TrimSpace(in.Path)
		if cwd == "~" {
			cwd = h.home
		} else if strings.HasPrefix(cwd, "~/") {
			cwd = h.home + "/" + strings.TrimPrefix(cwd, "~/")
		}
		cwd = path.Clean(cwd)
		return json.Marshal(proto.Workspace{ID: cwd, Cwd: cwd, Available: true})
	case "worktree.status":
		var in struct {
			Cwd string `json:"cwd"`
		}
		b, _ := json.Marshal(p.Params)
		_ = json.Unmarshal(b, &in)
		if path.Clean(in.Cwd) == h.repoRoot {
			return json.Marshal(proto.WorktreeStatus{Path: h.repoRoot, Branch: "main"})
		}
		return json.Marshal(proto.WorktreeStatus{})
	case taskworkspace.LocalSourceMethod:
		var req taskworkspace.LocalSourceRequest
		b, _ := json.Marshal(p.Params)
		_ = json.Unmarshal(b, &req)
		if path.Clean(req.Cwd) != h.repoRoot {
			return json.Marshal(taskworkspace.LocalSource{})
		}
		return json.Marshal(taskworkspace.LocalSource{
			Repository: &repositorywire.PreparationRepository{
				RepoID:         "local",
				DirectoryAlias: "app",
				RequestedRef:   repositorywire.RequestedRef{Kind: "branch", Value: "main"},
				Local: &repositorywire.LocalCheckout{
					CommonDir: h.repoRoot + "/.git",
					Commit:    strings.Repeat("a", 40),
				},
			},
		})
	case "workspace.naming.resolve":
		var src workspacenaming.Source
		b, _ := json.Marshal(p.Params)
		_ = json.Unmarshal(b, &src)
		return json.Marshal(workspacenaming.Resolve(src, workspacenaming.NodeContext{Home: h.home}))
	case taskworkspace.MethodPrefix + "capabilities":
		return json.Marshal(taskworkspace.Capabilities{Capability: taskworkspace.Capability, LocalGit: true, Start: true, EmptyRepositories: true})
	case taskworkspace.MethodPrefix + "prepare":
		var req taskworkspace.Request
		b, _ := json.Marshal(p.Params)
		_ = json.Unmarshal(b, &req)
		r := taskworkspace.Record{
			SchemaVersion: 1, WorkspaceID: req.WorkspaceID, OperationID: req.OperationID,
			NodeOperationID: req.OperationID, Plan: req.Plan, InputDigest: taskworkspace.InputKey(req.Plan),
			State: "ready", Uses: []string{},
		}
		for i, rp := range req.Plan.Repositories {
			input := req.Plan.Source.Repositories.Repositories[i]
			commit := strings.Repeat("a", 40)
			common := h.repoRoot + "/.git"
			if input.Local != nil {
				commit, common = input.Local.Commit, input.Local.CommonDir
			}
			r.Repositories = append(r.Repositories, taskworkspace.Instance{
				RepoID: rp.RepoID, Input: input, Origin: repositorywire.WorkspaceOriginManaged,
				RelativePath: rp.RelativePath, Path: rp.AbsolutePath, CommonDir: common,
				TaskBranch: rp.TaskBranch, ResolvedRef: "refs/heads/main", ResolvedCommit: commit, State: "ready",
			})
		}
		h.wsMu.Lock()
		h.physical[req.OperationID] = &r
		h.wsMu.Unlock()
		return json.Marshal(r)
	case taskworkspace.MethodPrefix + "inspect", taskworkspace.MethodPrefix + "acquire", taskworkspace.MethodPrefix + "release":
		var req taskworkspace.Request
		b, _ := json.Marshal(p.Params)
		_ = json.Unmarshal(b, &req)
		h.wsMu.Lock()
		defer h.wsMu.Unlock()
		if p.Method == taskworkspace.MethodPrefix+"acquire" && h.acquireErr != nil {
			if prob, ok := h.acquireErr.(*taskworkspace.Problem); ok {
				return json.Marshal(taskworkspace.Record{Error: prob})
			}
			return nil, h.acquireErr
		}
		if r, ok := h.physical[req.OperationID]; ok {
			if p.Method == taskworkspace.MethodPrefix+"release" {
				r.Launch = nil
			}
			return json.Marshal(*r)
		}
		return json.Marshal(taskworkspace.Record{Error: taskworkspace.Failure("not_found", "inspect", req.OperationID, "", "")})
	case w.DeviceAssistantSend, w.DeviceSessionSend, w.DeviceSessionSendOnce:
		var m map[string]any
		_ = json.Unmarshal(p.Params, &m)
		if len(m) == 0 {
			b, _ := json.Marshal(p.Params)
			_ = json.Unmarshal(b, &m)
		}
		h.resumeFakeHub.mu.Lock()
		h.resumeFakeHub.sends = append(h.resumeFakeHub.sends, m)
		h.resumeFakeHub.mu.Unlock()
		return json.RawMessage(`{"ok":true}`), nil
	case w.DeviceSessionStart, devicewire.MethodStartBackendSession:
		var m map[string]any
		b, _ := json.Marshal(p.Params)
		_ = json.Unmarshal(b, &m)
		h.wsMu.Lock()
		h.backendStarts = append(h.backendStarts, m)
		h.nextSessionSeq++
		sid := fmt.Sprintf("sess-fresh-%d", h.nextSessionSeq)
		h.wsMu.Unlock()
		cwd, _ := m["cwd"].(string)
		sess := proto.Session{
			SessionID: sid, MachineID: p.Device, Agent: "claude", Launcher: "claude-code",
			Cwd: cwd, Status: proto.StatusWorking, StartedByPersona: true, UpdatedAt: time.Now().UTC(),
		}
		h.resumeFakeHub.mu.Lock()
		h.resumeFakeHub.sessions[p.Device] = append(h.resumeFakeHub.sessions[p.Device], sess)
		h.resumeFakeHub.mu.Unlock()
		return json.Marshal(map[string]any{"session": sess})
	}
	return h.resumeFakeHub.DeviceCall(ctx, p)
}

func (h *workspaceStartHub) sendsTo(sessionID string) []string {
	h.resumeFakeHub.mu.Lock()
	defer h.resumeFakeHub.mu.Unlock()
	var out []string
	for _, m := range h.resumeFakeHub.sends {
		if sid, _ := m["session_id"].(string); sid == sessionID {
			if text, _ := m["text"].(string); text != "" {
				out = append(out, text)
			}
		}
	}
	return out
}

func waitWorkspaceCond(t *testing.T, desc string, cond func() bool) {
	t.Helper()
	timer := time.NewTimer(20 * time.Second)
	defer timer.Stop()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		if cond() {
			return
		}
		select {
		case <-ticker.C:
		case <-timer.C:
			t.Fatalf("timed out waiting for %s", desc)
		}
	}
}

type todoListView struct {
	Todos []struct {
		ID         string     `json:"id"`
		Title      string     `json:"title"`
		StartError string     `json:"start_error"`
		DoneAt     *time.Time `json:"done_at"`
		Agents     []struct {
			MachineID string `json:"machine_id"`
			SessionID string `json:"session_id"`
			Cwd       string `json:"cwd"`
		} `json:"agents"`
	} `json:"todos"`
}

func listTodosHTTP(t *testing.T, s *assistant.Service) todoListView {
	t.Helper()
	code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos = %d: %s", code, body)
	}
	var resp todoListView
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode todos: %v", err)
	}
	return resp
}

func findTodoByTitle(t *testing.T, s *assistant.Service, title string) (id, startErr string, doneAt *time.Time, agents []string, found bool) {
	t.Helper()
	for _, td := range listTodosHTTP(t, s).Todos {
		if td.Title == title {
			for _, a := range td.Agents {
				agents = append(agents, a.SessionID)
			}
			return td.ID, td.StartError, td.DoneAt, agents, true
		}
	}
	return "", "", nil, nil, false
}

// End-to-end regression for #27580 bugs 1 and 3:
//   - An active task running directly in the managed workspace base directory (<home>/workspace)
//     must trigger a dispatch warning and must NOT block descendant managed worktrees
//     (<home>/workspace/task-<todo-id>).
//   - A genuine same-worktree conflict is still blocked with task_workspace_worktree_in_use,
//     and both todo.start_error and the supervision failed signal name the occupying task,
//     the occupied path, and what to do.
func TestWorkspaceBaseDirOccupancyWarningAndSupervisionDetail(t *testing.T) {
	_, store := openTerminalTestDB(t)
	ctx := t.Context()
	if err := store.PutSetting(ctx, "assistant", map[string]any{
		"machine_id": "server",
		"main":       "conv1",
	}); err != nil {
		t.Fatal(err)
	}
	const homeDir = "/home/me"
	const baseDir = homeDir + "/workspace"
	const repoRoot = homeDir + "/code/app"

	hub := newWorkspaceStartHub(homeDir, repoRoot)
	s := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    t.Logf,
	})
	defer s.Close()

	// 1. Dispatch Task A directly in <home>/workspace: verify advisory warning.
	planOutA, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{
		"tasks": []map[string]any{{
			"title":     "Task A in base dir",
			"goal":      "Inspect files in base dir",
			"role":      "worker",
			"machine":   "box",
			"cwd":       baseDir,
			"workspace": "none",
			"why":       "box has the folder",
			"prompt":    "Check workspace contents",
			"done_when": []string{"Report summary"},
		}},
	})
	if err != nil {
		t.Fatalf("task_plan Task A: %v", err)
	}
	if !strings.Contains(planOutA, "workspace base directory") {
		t.Fatalf("task_plan output missing workspace base directory warning: %q", planOutA)
	}
	waitWorkspaceCond(t, "Task A agent linked in base dir", func() bool {
		_, _, _, agents, ok := findTodoByTitle(t, s, "Task A in base dir")
		return ok && len(agents) == 1
	})

	// 2. Dispatch Task B with workspace="new": its managed worktree lives under <home>/workspace/task-<id>.
	// Task A in <home>/workspace must NOT block Task B.
	if _, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{
		"tasks": []map[string]any{{
			"title":     "Task B in managed worktree",
			"goal":      "Fix bug in isolated worktree",
			"role":      "worker",
			"machine":   "box",
			"cwd":       repoRoot,
			"workspace": "new",
			"why":       "box has the repo",
			"prompt":    "Implement the fix",
			"done_when": []string{"Tests pass"},
		}},
	}); err != nil {
		t.Fatalf("task_plan Task B: %v", err)
	}
	waitWorkspaceCond(t, "Task B started inside descendant worktree despite Task A in base dir", func() bool {
		_, startErr, _, agents, ok := findTodoByTitle(t, s, "Task B in managed worktree")
		if ok && startErr != "" {
			t.Fatalf("Task B failed unexpectedly while Task A only occupied base dir: %s", startErr)
		}
		return ok && len(agents) == 1
	})

	// 3. Genuine conflict: Task C occupies a specific worktree path, and Task D targets that exact worktree.
	const sharedWorktree = baseDir + "/task-shared-conflict"
	now := time.Now().UTC()
	const holderID = "todo_holder_c"
	if err := store.CreateTodo(ctx, db.TodoRow{
		ID: holderID, Title: "Task C holding worktree", Origin: "conv1", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.LinkTodoAgentWithSource(ctx, holderID, "box", "sess-holder-c", "Task C holding worktree", sharedWorktree, "claude", "", "manual", "", now); err != nil {
		t.Fatal(err)
	}
	hub.resumeFakeHub.mu.Lock()
	hub.resumeFakeHub.sessions["box"] = append(hub.resumeFakeHub.sessions["box"], proto.Session{
		SessionID: "sess-holder-c", MachineID: "box", Agent: "claude", Cwd: sharedWorktree, Status: proto.StatusWorking, UpdatedAt: now,
	})
	hub.resumeFakeHub.mu.Unlock()
	// Configure workspace_rules so Task D resolves to sharedWorktree cleanly with a valid digest.
	if err := store.PutSetting(ctx, "assistant", map[string]any{
		"machine_id": "server",
		"main":       "conv1",
		"workspace_rules": map[string]any{
			"base_directory":          "{home}/workspace",
			"task_directory_template": "task-shared-conflict",
		},
	}); err != nil {
		t.Fatal(err)
	}
	s2 := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    t.Logf,
	})

	if _, err := runToolJSON(t, s2, "conv1", "task_plan", map[string]any{
		"tasks": []map[string]any{{
			"title":     "Task D colliding worktree",
			"goal":      "Try to start in occupied worktree",
			"role":      "worker",
			"machine":   "box",
			"cwd":       repoRoot,
			"workspace": "new",
			"why":       "box has the repo",
			"prompt":    "Run build",
			"done_when": []string{"Build succeeds"},
		}},
	}); err != nil {
		t.Fatalf("task_plan Task D: %v", err)
	}

	var taskDStartErr string
	waitWorkspaceCond(t, "Task D failed due to genuine same-worktree conflict", func() bool {
		_, startErr, doneAt, _, ok := findTodoByTitle(t, s2, "Task D colliding worktree")
		if ok && doneAt != nil && startErr != "" {
			taskDStartErr = startErr
			return true
		}
		return false
	})
	for _, want := range []string{"task_workspace_worktree_in_use", holderID, "Task C holding worktree", sharedWorktree} {
		if !strings.Contains(taskDStartErr, want) {
			t.Fatalf("Task D StartError = %q, missing %q", taskDStartErr, want)
		}
	}

	// Verify the supervision message produced for conv1 (delivered or queued in assistant.relay)
	// includes the full human detail, not bare task_workspace_worktree_in_use.
	var supMsg string
	waitWorkspaceCond(t, "supervision failed signal for conv1", func() bool {
		for _, text := range hub.sendsTo("conv1") {
			if strings.Contains(text, "signal=failed") && strings.Contains(text, "Task D colliding worktree") {
				supMsg = text
				return true
			}
		}
		var relayDoc struct {
			Queue map[string][]struct {
				Text string `json:"text"`
			} `json:"queue"`
		}
		if ok, err := store.Setting(ctx, "assistant.relay", &relayDoc); err == nil && ok {
			for _, m := range relayDoc.Queue["conv1"] {
				if strings.Contains(m.Text, "signal=failed") && strings.Contains(m.Text, "Task D colliding worktree") {
					supMsg = m.Text
					return true
				}
			}
		}
		return false
	})
	for _, want := range []string{"task_workspace_worktree_in_use", holderID, "Task C holding worktree", sharedWorktree} {
		if !strings.Contains(supMsg, want) {
			t.Fatalf("supervision failed message missing %q:\n%s", want, supMsg)
		}
	}
}

// End-to-end regression for #27580 bug 2:
// After an admission failure (worktree_in_use) where pt.Cwd still holds the main checkout
// while pt.WorkspaceResolved holds the planned worktree, retrying the failed to-do must NEVER
// attach an idle/finished session from a different, already-closed to-do sitting in the main
// checkout (or even in the worktree). It starts a fresh agent, or leaves the to-do cleanly
// failed with 0 agents so task_plan(todo_id=...) is not refused.
func TestFailedStartRetryNeverAttachesClosedTodoSession(t *testing.T) {
	database, store := openTerminalTestDB(t)
	ctx := t.Context()
	if err := store.PutSetting(ctx, "assistant", map[string]any{
		"machine_id": "server",
		"main":       "conv1",
	}); err != nil {
		t.Fatal(err)
	}
	const homeDir = "/home/me"
	const repoRoot = homeDir + "/code/app"

	now := time.Now().UTC()
	closedAt := now.Add(-2 * time.Minute)
	// Seed already-closed Todo X with an idle/finished read-only review session in the main checkout.
	const closedTodoID = "todo_closed_review"
	const closedSessID = "sess-closed-review"
	if err := store.CreateTodo(ctx, db.TodoRow{
		ID: closedTodoID, Title: "Closed read-only review", Origin: "conv1",
		DoneAt: &closedAt, DoneBy: db.DoneByReview, CreatedAt: closedAt.Add(-time.Minute), UpdatedAt: closedAt,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.LinkTodoAgentOfDoneTask(ctx, closedTodoID, "box", closedSessID, "Closed read-only review", repoRoot, "claude", "", "assistant_start", closedTodoID, closedAt.Add(-30*time.Second)); err != nil {
		t.Fatal(err)
	}

	// Seed Todo B whose admission failed with worktree_in_use before pt.Cwd was patched to worktreeB.
	const todoBID = "todo_b_failed_start"
	const planBID = "plan_b_failed_start"
	const opBID = "op_todo_b_admission_fail"
	failedAt := now.Add(-10 * time.Second)
	snap, err := repositorywire.LocalSnapshot("assistant", todoBID, repositorywire.PreparationRepository{
		RepoID:         "local",
		DirectoryAlias: "app",
		RequestedRef:   repositorywire.RequestedRef{Kind: "branch", Value: "main"},
		Local: &repositorywire.LocalCheckout{
			CommonDir: repoRoot + "/.git",
			Commit:    strings.Repeat("a", 40),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	effRules, ruleSources := workspacenaming.Effective(workspacenaming.Rules{}, workspacenaming.Rules{})
	prevB := workspacenaming.Resolve(workspacenaming.Source{
		Manager:      "assistant",
		TodoID:       todoBID,
		Title:        "Task B failed admission",
		MachineID:    "box",
		Timezone:     "UTC",
		PlannedAt:    failedAt,
		Layout:       repositorywire.LayoutRoot,
		Rules:        effRules,
		RuleSources:  ruleSources,
		Repositories: snap,
	}, workspacenaming.NodeContext{Home: homeDir})
	if prevB.Plan == nil {
		t.Fatalf("failed to construct naming plan fixture: %+v", prevB.Diagnostics)
	}
	namingPlan := prevB.Plan
	worktreeB := namingPlan.RootPath
	if err := store.CreateTodo(ctx, db.TodoRow{
		ID: todoBID, Title: "Task B failed admission", Origin: "conv1", PlanID: planBID,
		StartError: "task_workspace_worktree_in_use: occupied", DoneAt: &failedAt, CreatedAt: failedAt, UpdatedAt: failedAt,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveWorkspaceNamingPlan(ctx, todoBID, opBID, 0, *namingPlan); err != nil {
		t.Fatal(err)
	}
	planTasks, err := json.Marshal([]map[string]any{{
		"title":     "Task B failed admission",
		"goal":      "Fix issue in isolated worktree",
		"role":      "worker",
		"machine":   "box",
		"cwd":       repoRoot,
		"prompt":    "Apply fix",
		"done_when": []string{"Tests pass"},
		"todo_id":   todoBID,
		"workspace": "new",
		"workspace_resolved": map[string]any{
			"machine":      "box",
			"path":         worktreeB,
			"operation_id": opBID,
		},
		"workspace_error": taskworkspace.Failure("worktree_in_use", "admission", opBID, "", worktreeB),
		"error":           "task_workspace_worktree_in_use: occupied",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateTaskPlan(ctx, db.TaskPlanRow{
		ID: planBID, Conversation: "conv1", State: "started", Tasks: planTasks, CreatedAt: failedAt, UpdatedAt: failedAt,
	}); err != nil {
		t.Fatal(err)
	}

	hub := newWorkspaceStartHub(homeDir, repoRoot)
	// List the closed to-do's finished review session in repoRoot (still idle/done, fresh timestamp).
	hub.setSessions("box", proto.Session{
		SessionID:        closedSessID,
		MachineID:        "box",
		Agent:            "claude",
		Launcher:         "claude-code",
		Cwd:              repoRoot,
		SourceKind:       proto.SourceRuntime,
		StartedByPersona: true,
		Status:           proto.StatusDone,
		UpdatedAt:        now,
	})
	// Keep the first retry failing at admission/acquire with worktree_in_use to prove
	// Todo B stays failed with 0 agents rather than stealing sess-closed-review.
	hub.wsMu.Lock()
	hub.acquireErr = taskworkspace.FailureReason("worktree_in_use", "acquire", opBID, "", worktreeB, fmt.Errorf("worktree %s still busy on retry", worktreeB))
	hub.wsMu.Unlock()

	s := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    t.Logf,
	})
	defer s.Close()

	// Retry 1: start fails -> must leave 0 agents on Todo B (never attach closedSessID).
	code, body := resumeHTTPJSON(t, s, http.MethodPost, "/api/v1/todos/"+todoBID+"/retry", map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("POST retry = %d: %s", code, body)
	}
	waitWorkspaceCond(t, "Todo B finishes failing retry with 0 agents", func() bool {
		td, err := database.GetTodo(ctx, todoBID)
		return err == nil && td.DoneAt != nil && strings.Contains(td.StartError, "still busy on retry")
	})
	_, _, _, agentsAfterFail, found := findTodoByTitle(t, s, "Task B failed admission")
	if !found || len(agentsAfterFail) != 0 {
		t.Fatalf("after failed retry Todo B agents = %v, want 0 (must not attach %s)", agentsAfterFail, closedSessID)
	}

	// Because no wrong agent was attached, task_plan with todo_id=todoBID must NOT be refused with "an agent is already working on it".
	hub.wsMu.Lock()
	hub.acquireErr = nil
	hub.wsMu.Unlock()
	replanOut, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{
		"tasks": []map[string]any{{
			"todo_id":   todoBID,
			"title":     "Task B failed admission",
			"goal":      "Fix issue in isolated worktree",
			"role":      "worker",
			"machine":   "box",
			"cwd":       repoRoot,
			"workspace": "new",
			"why":       "box has the repo",
			"prompt":    "Apply fix",
			"done_when": []string{"Tests pass"},
		}},
	})
	if err != nil {
		t.Fatalf("task_plan(todo_id=%s) after failed start should not be refused: %v", todoBID, err)
	}
	t.Logf("replanOut = %s", replanOut)
	waitWorkspaceCond(t, "Task B starts a fresh agent after re-plan", func() bool {
		_, _, doneAt, agents, ok := findTodoByTitle(t, s, "Task B failed admission")
		return ok && doneAt == nil && len(agents) == 1
	})
	_, _, _, agentsAfterStart, _ := findTodoByTitle(t, s, "Task B failed admission")
	if len(agentsAfterStart) != 1 || agentsAfterStart[0] == closedSessID {
		t.Fatalf("Todo B agents = %v, want a single fresh agent, never %s", agentsAfterStart, closedSessID)
	}
}
