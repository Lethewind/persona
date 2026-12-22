package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/githubdiag"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type statusTestHub struct {
	assistant.Hub
}

func (*statusTestHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{
		Owner:     "owner",
		Locale:    "en",
		Assistant: assistant.Placement{MachineID: "server"},
	}, nil
}

func (*statusTestHub) DeviceCall(_ context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	switch call.Method {
	case assistant.DeviceDevicesList:
		return json.Marshal(map[string]any{"devices": []assistant.Device{{ID: "server", Name: "Server", Home: "/home/dev", Online: true, Reachable: true}}, "complete": true})
	case assistantwire.DeviceSessionsList:
		return json.Marshal(map[string]any{"sessions": []proto.Session{}})
	case assistantwire.DeviceSessionItems:
		return json.Marshal(map[string]any{"items": []proto.Item{}})
	default:
		return json.RawMessage(`{}`), nil
	}
}

func (*statusTestHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (*statusTestHub) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (*statusTestHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}
func (*statusTestHub) Broadcast(context.Context, assistant.Broadcast) {}
func (*statusTestHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}
func (*statusTestHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}
func (*statusTestHub) Tell(string, any) error                                   { return nil }

type statusGitHubExt struct {
	assistant.ExtensionTools
	mu        sync.Mutex
	connected bool
	get       func(ctx context.Context, path string, out any) (bool, error)
}

func (e *statusGitHubExt) GitHubConnected(context.Context) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.connected
}

func (e *statusGitHubExt) GitHubGet(ctx context.Context, path string, out any) (bool, error) {
	e.mu.Lock()
	fn := e.get
	e.mu.Unlock()
	if fn == nil {
		return false, nil
	}
	return fn(ctx, path, out)
}

type recoveryTodoWrites interface {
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
	LinkTodoReviewer(context.Context, string, string, string, string, string, string, string, time.Time) error
}

type recoveryStore struct {
	*platformtest.MemStore
	recoveryTodoWrites
	mu       sync.Mutex
	todoRows []db.TodoRow
	supRows  []db.TodoSupervisionRow
}

func (s *recoveryStore) ListTodos(context.Context) ([]db.TodoRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]db.TodoRow, len(s.todoRows))
	copy(out, s.todoRows)
	return out, nil
}
func (*recoveryStore) ListAllTodoSpaces(context.Context) ([]db.TodoSpaceRow, error) { return nil, nil }
func (*recoveryStore) ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error) { return nil, nil }
func (s *recoveryStore) ListTodoSupervision(context.Context) ([]db.TodoSupervisionRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]db.TodoSupervisionRow, len(s.supRows))
	copy(out, s.supRows)
	return out, nil
}
func (*recoveryStore) ListTodoThreads(context.Context) (map[string]db.TodoThread, error) {
	return nil, nil
}
func (*recoveryStore) ListTodoSources(context.Context) (map[string]db.TodoSource, error) {
	return nil, nil
}
func (*recoveryStore) ListTodoDecisions(context.Context, string, bool) ([]db.TodoDecisionRow, error) {
	return nil, nil
}
func (*recoveryStore) InsertTodoDecision(context.Context, db.TodoDecisionRow) (bool, error) {
	return true, nil
}
func (*recoveryStore) OpenTaskPlans(context.Context) ([]db.TaskPlanRow, error) { return nil, nil }
func (*recoveryStore) Feed(context.Context, string, time.Time, int) ([]db.FeedRow, error) {
	return nil, nil
}
func (s *recoveryStore) ReviewTodo(_ context.Context, id, reason string, closeTodo bool, now time.Time, sup *db.TodoSupervisionRow, _ *db.FeedRow, _ db.TodoReviewGuard, _ func() error) (*db.TodoRow, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.todoRows {
		if s.todoRows[i].ID == id {
			if closeTodo {
				at := now.UTC()
				s.todoRows[i].DoneAt = &at
				s.todoRows[i].DoneReason = reason
				s.todoRows[i].DoneBy = db.DoneByReview
			}
			if sup != nil {
				replaced := false
				for j := range s.supRows {
					if s.supRows[j].TodoID == id {
						s.supRows[j] = *sup
						replaced = true
						break
					}
				}
				if !replaced {
					s.supRows = append(s.supRows, *sup)
				}
			}
			row := s.todoRows[i]
			return &row, true, nil
		}
	}
	return nil, false, nil
}

type assistantAuthView struct {
	DeliveryGate     string                         `json:"delivery_gate"`
	GitHubAuthStatus assistantwire.GitHubAuthStatus `json:"github_auth_status"`
}

func getAssistantProfile(t *testing.T, svc *assistant.Service, role, extName, ifNoneMatch string) (*httptest.ResponseRecorder, assistantAuthView) {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/assistant", nil)
	req.Header.Set(assistantwire.ManagerHeader, "assistant")
	req.Header.Set(assistantwire.RoleHeader, role)
	if extName != "" {
		req.Header.Set(assistantwire.ExtensionHeader, extName)
	}
	if ifNoneMatch != "" {
		req.Header.Set("If-None-Match", ifNoneMatch)
	}
	svc.ServeHTTP(rec, req)
	var view assistantAuthView
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
			t.Fatalf("decode GET /api/v1/assistant: %v\nbody=%s", err, rec.Body.String())
		}
	}
	return rec, view
}

func writeTestBin(t *testing.T, dir, name, script string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestAssistantEndpointExposesGitHubAuthStatusForUIAndExtensions(t *testing.T) {
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv(githubdiag.CLIPathEnv, "")
	t.Setenv("GH_CONFIG_DIR", t.TempDir())
	t.Setenv("PATH", t.TempDir())

	cfgDir := t.TempDir()
	cfgPath := filepath.Join(cfgDir, "manager.json")
	ext := &statusGitHubExt{connected: false}

	st := &platformtest.MemStore{}
	svc := assistant.New(assistant.Options{
		ID:               "assistant",
		Hub:              &statusTestHub{},
		Store:            func() assistant.Store { return st },
		RepositoryConfig: cfgPath,
		Modules:          []modapi.Module{},
		Logf:             func(string, ...any) {},
	})
	svc.SetExtensions(ext)

	// 1. No auth configured: both full UI and read-only extension see missing/cli_not_found + stable ETag.
	rec1, view1 := getAssistantProfile(t, svc, "full", "", "")
	if rec1.Code != http.StatusOK {
		t.Fatalf("full GET status = %d", rec1.Code)
	}
	if view1.DeliveryGate != "merged" ||
		view1.GitHubAuthStatus.State != assistantwire.GitHubAuthMissing ||
		view1.GitHubAuthStatus.Reason != githubdiag.ReasonCLINotFound ||
		view1.GitHubAuthStatus.CheckedAt.IsZero() {
		t.Fatalf("full GET missing = %+v", view1)
	}
	etag := rec1.Header().Get("ETag")
	if etag == "" {
		t.Fatal("expected ETag on GET /api/v1/assistant")
	}
	rec304, _ := getAssistantProfile(t, svc, "full", "", etag)
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("conditional GET within TTL = %d, want 304 (etag=%q)", rec304.Code, etag)
	}

	recExt, viewExt := getAssistantProfile(t, svc, "extension", "health-reader", "")
	if recExt.Code != http.StatusOK || viewExt.GitHubAuthStatus != view1.GitHubAuthStatus {
		t.Fatalf("extension GET = %d %+v, want same cached status %+v", recExt.Code, viewExt.GitHubAuthStatus, view1.GitHubAuthStatus)
	}

	// 2. Shadowed non-GitHub gh on PATH reports missing/cli_shadowed immediately.
	shadowDir := t.TempDir()
	writeTestBin(t, shadowDir, "gh", "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then printf 'other-tool 1.0\\n'; exit 0; fi\nexit 1\n")
	t.Setenv("PATH", shadowDir)
	_, viewShadow := getAssistantProfile(t, svc, "full", "", "")
	if viewShadow.GitHubAuthStatus.State != assistantwire.GitHubAuthMissing || viewShadow.GitHubAuthStatus.Reason != githubdiag.ReasonCLIShadowed {
		t.Fatalf("shadowed GET = %+v, want missing/%s", viewShadow.GitHubAuthStatus, githubdiag.ReasonCLIShadowed)
	}

	// 3. Official authenticated gh later in PATH supersedes shadowed binary.
	realDir := t.TempDir()
	writeTestBin(t, realDir, "gh", "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then printf 'gh version 2.60.0\\nhttps://github.com/cli/cli/releases/tag/v2.60.0\\n'; exit 0; fi\nif [ \"$1\" = \"auth\" ] && [ \"$2\" = \"status\" ]; then printf 'Logged in to github.com\\n'; exit 0; fi\nexit 1\n")
	t.Setenv("PATH", shadowDir+string(os.PathListSeparator)+realDir)
	_, viewCLI := getAssistantProfile(t, svc, "extension", "health-reader", "")
	if viewCLI.GitHubAuthStatus.State != assistantwire.GitHubAuthReady || viewCLI.GitHubAuthStatus.Reason != githubdiag.ReasonCLIAuthenticated {
		t.Fatalf("official gh past shadow = %+v, want ready/%s", viewCLI.GitHubAuthStatus, githubdiag.ReasonCLIAuthenticated)
	}

	// 4. manager.json github.token_file reports ready/token_file without leaking the token in JSON.
	t.Setenv("PATH", shadowDir)
	const secret = "synthetic-http-token-file-secret"
	tokPath := filepath.Join(cfgDir, "github.token")
	if err := os.WriteFile(tokPath, []byte(secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, []byte(fmt.Sprintf(`{"github":{"token_file":%q}}`, tokPath)), 0o600); err != nil {
		t.Fatal(err)
	}
	recTok, viewTok := getAssistantProfile(t, svc, "full", "", "")
	if viewTok.GitHubAuthStatus.State != assistantwire.GitHubAuthReady || viewTok.GitHubAuthStatus.Reason != githubdiag.ReasonTokenFile {
		t.Fatalf("token_file GET = %+v, want ready/%s", viewTok.GitHubAuthStatus, githubdiag.ReasonTokenFile)
	}
	if strings.Contains(recTok.Body.String(), secret) {
		t.Fatal("GET /api/v1/assistant leaked token_file secret")
	}

	// 5. Removing token_file flips status to error/token_file_unreadable.
	if err := os.Remove(tokPath); err != nil {
		t.Fatal(err)
	}
	_, viewErr := getAssistantProfile(t, svc, "full", "", "")
	if viewErr.GitHubAuthStatus.State != assistantwire.GitHubAuthError || viewErr.GitHubAuthStatus.Reason != githubdiag.ReasonTokenFileUnreadable {
		t.Fatalf("removed token_file GET = %+v, want error/%s", viewErr.GitHubAuthStatus, githubdiag.ReasonTokenFileUnreadable)
	}

	// 6. Connecting the standalone GitHub extension flips status to ready/extension_connected.
	ext.mu.Lock()
	ext.connected = true
	ext.mu.Unlock()
	_, viewConnected := getAssistantProfile(t, svc, "extension", "health-reader", "")
	if viewConnected.GitHubAuthStatus.State != assistantwire.GitHubAuthReady || viewConnected.GitHubAuthStatus.Reason != githubdiag.ReasonExtensionConnected {
		t.Fatalf("connected extension GET = %+v, want ready/%s", viewConnected.GitHubAuthStatus, githubdiag.ReasonExtensionConnected)
	}
}

func TestTaskReviewAuthMissingReworkAndRecoveryAcceptance(t *testing.T) {
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv(githubdiag.CLIPathEnv, "")
	t.Setenv("GH_CONFIG_DIR", t.TempDir())

	shadowDir := t.TempDir()
	writeTestBin(t, shadowDir, "gh", "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then printf 'unrelated-gh 1.0\\n'; exit 0; fi\nexit 1\n")
	t.Setenv("PATH", shadowDir)

	const (
		todoID = "todo_k2_recovery"
		prURL  = "https://github.com/example/project/pull/42"
		sha    = "0123456789abcdef0123456789abcdef01234567"
	)
	now := time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC)
	pendingAt := now.Add(-3 * time.Hour)

	mem := &platformtest.MemStore{}
	if err := mem.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id": "server",
		"main":       "main-sess",
	}); err != nil {
		t.Fatal(err)
	}
	if err := mem.PutSetting(t.Context(), db.TodoStagesKey, map[string]any{
		todoID: map[string]any{
			"stage": "review",
			"pr":    prURL,
			"prs":   []string{prURL},
			"check": map[string]any{
				"verdict": "done",
				"at":      pendingAt,
				"delivery_verification": assistantwire.DeliveryVerification{
					SchemaVersion: 1,
					CheckedAt:     pendingAt,
					Checks: []assistantwire.DeliveryCheck{{
						Kind:    assistantwire.DeliveryCheckPR,
						URL:     prURL,
						Status:  assistantwire.DeliveryUnverified,
						Reason:  "pr_read_failed",
						Summary: "GitHub authentication unavailable: gh on PATH is not the official GitHub CLI and no environment authorization (no anonymous fallback)",
					}},
				},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	st := &recoveryStore{
		MemStore: mem,
		todoRows: []db.TodoRow{{
			ID:        todoID,
			Title:     "Close merged PR once Hub GitHub auth recovers",
			Origin:    "main-sess",
			CreatedAt: pendingAt,
			UpdatedAt: pendingAt,
		}},
		supRows: []db.TodoSupervisionRow{{
			TodoID:       todoID,
			Supervisor:   "main-sess",
			State:        "pending_review",
			PendingSince: &pendingAt,
			UpdatedAt:    pendingAt,
		}},
	}
	ext := &statusGitHubExt{connected: false}
	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     &statusTestHub{},
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    func(string, ...any) {},
	})
	svc.SetExtensions(ext)

	// 1. While Hub GitHub auth is missing (shadowed gh), rework citing only the auth/PR-read failure is refused.
	reworkRes := svc.Tool(t.Context(), assistant.ToolCall{
		Name:      "task_review",
		MachineID: "server",
		SessionID: "main-sess",
		Arguments: json.RawMessage(fmt.Sprintf(`{"todo_id":%q,"verdict":"rework","note":"pr_read_failed: GitHub authentication unavailable"}`, todoID)),
	})
	if !reworkRes.IsError || len(reworkRes.Content) == 0 || !strings.Contains(reworkRes.Content[0].Text, "GitHub authentication") {
		t.Fatalf("expected auth-missing rework refusal, got %+v", reworkRes)
	}

	// 2. Acceptance under default merged delivery_gate fails closed with diagnostic while auth is missing.
	acceptBlocked := svc.Tool(t.Context(), assistant.ToolCall{
		Name:      "task_review",
		MachineID: "server",
		SessionID: "main-sess",
		Arguments: json.RawMessage(fmt.Sprintf(`{"todo_id":%q,"verdict":"accepted","note":"PR is merged"}`, todoID)),
	})
	if !acceptBlocked.IsError {
		t.Fatalf("expected delivery_gate refusal while auth missing, got %+v", acceptBlocked)
	}

	// 3. Once Hub GitHub auth recovers (extension connects), status flips to ready and acceptance closes the task cleanly.
	ext.mu.Lock()
	ext.connected = true
	ext.get = func(_ context.Context, path string, out any) (bool, error) {
		if path == "/repos/example/project/pulls/42" {
			return true, json.Unmarshal([]byte(`{"merged":true,"merge_commit_sha":"`+sha+`"}`), out)
		}
		return false, nil
	}
	ext.mu.Unlock()

	_, view := getAssistantProfile(t, svc, "full", "", "")
	if view.GitHubAuthStatus.State != assistantwire.GitHubAuthReady || view.GitHubAuthStatus.Reason != githubdiag.ReasonExtensionConnected {
		t.Fatalf("recovered GET /api/v1/assistant = %+v", view.GitHubAuthStatus)
	}

	acceptRecovered := svc.Tool(t.Context(), assistant.ToolCall{
		Name:      "task_review",
		MachineID: "server",
		SessionID: "main-sess",
		Arguments: json.RawMessage(fmt.Sprintf(`{"todo_id":%q,"verdict":"accepted","note":"Verified merged PR after auth recovery"}`, todoID)),
	})
	if acceptRecovered.IsError {
		t.Fatalf("expected acceptance to succeed after auth recovery, got %+v", acceptRecovered)
	}
	st.mu.Lock()
	done := st.todoRows[0].DoneAt != nil
	st.mu.Unlock()
	if !done {
		t.Fatal("task was not closed after GitHub auth recovery and acceptance")
	}
}
