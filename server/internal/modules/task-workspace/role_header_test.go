package taskworkspace

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/modapi"
)

type stubOrchestration struct {
	modapi.WorkspaceOrchestrationPort
}
type stubGovernance struct{ modapi.WorkspaceGovernancePort }

type spyWorkspaceConfig struct {
	modapi.WorkspaceConfigPort
	calls *atomic.Int64
}

func (p *spyWorkspaceConfig) CheckTarget(w http.ResponseWriter, _ *http.Request) bool {
	p.calls.Add(1)
	w.WriteHeader(http.StatusTeapot)
	return false
}

type spyTaskPort struct {
	modapi.TaskPort
	calls *atomic.Int64
}

func (p *spyTaskPort) FleetReady() bool {
	p.calls.Add(1)
	return true
}

type spyTodoPort struct {
	modapi.TodoPort
	calls         *atomic.Int64
	config        modapi.WorkspaceConfigPort
	orchestration modapi.WorkspaceOrchestrationPort
	governance    modapi.WorkspaceGovernancePort
}

func (p *spyTodoPort) InventoryLoaded() bool {
	p.calls.Add(1)
	return true
}

func (p *spyTodoPort) WorkspaceConfig() modapi.WorkspaceConfigPort { return p.config }
func (p *spyTodoPort) WorkspaceOrchestration() modapi.WorkspaceOrchestrationPort {
	return p.orchestration
}
func (p *spyTodoPort) WorkspaceGovernance() modapi.WorkspaceGovernancePort { return p.governance }

func (p *spyTodoPort) WorkspaceBoard(context.Context, modapi.WorkspaceBoardQuery) (*modapi.WorkspaceBoard, error) {
	p.calls.Add(1)
	return &modapi.WorkspaceBoard{}, nil
}

func (p *spyTodoPort) WorkspaceHistory(context.Context, modapi.WorkspaceHistoryQuery) (modapi.WorkspaceHistoryPage, bool, error) {
	p.calls.Add(1)
	return modapi.WorkspaceHistoryPage{Items: []modapi.WorkspaceHistoryItem{}}, false, nil
}

func (p *spyTodoPort) TodoTitle(string) (string, bool) {
	p.calls.Add(1)
	return "title", true
}

type spyProgressPort struct {
	modapi.OwnerWordsProgressPort
	calls *atomic.Int64
}

func (p *spyProgressPort) Start(context.Context, *modapi.ToolCall) (modapi.OwnerWordsProgressStart, error) {
	p.calls.Add(1)
	return modapi.OwnerWordsProgressStart{Started: true}, nil
}

type spyWordsPort struct {
	modapi.OwnerUtterancePort
	calls    *atomic.Int64
	progress modapi.OwnerWordsProgressPort
}

func (p *spyWordsPort) RunOwnerUtteranceTriage(context.Context) error {
	p.calls.Add(1)
	return nil
}

func (p *spyWordsPort) OwnerWordsProgress() modapi.OwnerWordsProgressPort {
	return p.progress
}

func (p *spyWordsPort) TriageOwnerUtteranceWindow(context.Context, modapi.OwnerUtteranceWindow) (modapi.OwnerUtteranceWindowRun, error) {
	p.calls.Add(1)
	return modapi.OwnerUtteranceWindowRun{}, nil
}

func (p *spyWordsPort) LatestOwnerUtteranceWindow(context.Context, bool) (modapi.OwnerUtteranceWindowRun, bool) {
	p.calls.Add(1)
	return modapi.OwnerUtteranceWindowRun{}, false
}

func (p *spyWordsPort) CorrectOwnerUtterance(context.Context, modapi.OwnerUtteranceCorrection) error {
	p.calls.Add(1)
	return nil
}

type customHost struct {
	modapi.Host
	mux       *http.ServeMux
	tasks     modapi.TaskPort
	todos     modapi.TodoPort
	words     modapi.OwnerUtterancePort
	jobs      map[string]func(context.Context) error
	settings  []modapi.Setting
	tools     []modapi.MCPTool
	records   modapi.RecordsPort
	schedules modapi.SchedulePort
	events    modapi.EventPort
}

func (h *customHost) AddSetting(s modapi.Setting) error {
	h.settings = append(h.settings, s)
	return nil
}
func (h *customHost) AddMCPTool(t modapi.MCPTool) error {
	h.tools = append(h.tools, t)
	return nil
}
func (*customHost) Prompts() modapi.PromptPort                   { return testPrompts{} }
func (h *customHost) OwnerUtterances() modapi.OwnerUtterancePort { return h.words }
func (h *customHost) Tasks() modapi.TaskPort                     { return h.tasks }
func (h *customHost) Todos() modapi.TodoPort                     { return h.todos }
func (*customHost) Logf(string, ...any)                          {}
func (h *customHost) AddBackgroundJob(name string, run func(context.Context) error) error {
	if h.jobs == nil {
		h.jobs = map[string]func(context.Context) error{}
	}
	h.jobs[name] = run
	return nil
}
func (h *customHost) AddHubRoute(pattern string, handler http.HandlerFunc) error {
	h.mux.HandleFunc(pattern, handler)
	return nil
}
func (h *customHost) Records() modapi.RecordsPort    { return h.records }
func (h *customHost) Schedules() modapi.SchedulePort { return h.schedules }
func (h *customHost) Events() modapi.EventPort       { return h.events }

func TestRoleHeaderRejectsMultiValueAndMalformedHeaders(t *testing.T) {
	var calls atomic.Int64
	h := &customHost{
		mux:   http.NewServeMux(),
		tasks: &spyTaskPort{calls: &calls},
		todos: &spyTodoPort{
			calls:         &calls,
			config:        &spyWorkspaceConfig{calls: &calls},
			orchestration: stubOrchestration{},
			governance:    stubGovernance{},
		},
		words: &spyWordsPort{
			calls:    &calls,
			progress: &spyProgressPort{calls: &calls},
		},
	}
	if err := (Module{}).Register(h); err != nil {
		t.Fatal(err)
	}
	patterns := (Module{}).Info().HubRoutes
	if len(patterns) != 31 {
		t.Fatalf("manifest declares %d hub routes, want 31", len(patterns))
	}

	send := func(pattern string, setHeader func(http.Header)) *httptest.ResponseRecorder {
		method, path, _ := strings.Cut(pattern, " ")
		path = strings.NewReplacer("{id}", "example", "{task_id}", "example", "{proposal_id}", "proposal-1", "{cycle_id}", "cycle-1").Replace(path)
		req := httptest.NewRequest(method, path, strings.NewReader(`{}`))
		if setHeader != nil {
			setHeader(req.Header)
		}
		rec := httptest.NewRecorder()
		h.mux.ServeHTTP(rec, req)
		return rec
	}

	rejected := []struct {
		name      string
		setHeader func(http.Header)
	}{
		{"single_empty", func(hdr http.Header) { hdr.Add(roleHeader, "") }},
		{"single_whitespace", func(hdr http.Header) { hdr.Add(roleHeader, "   ") }},
		{"full_then_readonly", func(hdr http.Header) {
			hdr.Add(roleHeader, "full")
			hdr.Add(roleHeader, "readonly")
		}},
		{"empty_then_readonly", func(hdr http.Header) {
			hdr.Add(roleHeader, "")
			hdr.Add(roleHeader, "readonly")
		}},
		{"duplicate_full", func(hdr http.Header) {
			hdr.Add(roleHeader, "full")
			hdr.Add(roleHeader, "full")
		}},
		{"readonly_then_full", func(hdr http.Header) {
			hdr.Add(roleHeader, "readonly")
			hdr.Add(roleHeader, "full")
		}},
		{"duplicate_empty", func(hdr http.Header) {
			hdr.Add(roleHeader, "")
			hdr.Add(roleHeader, "")
		}},
		{"full_then_answer", func(hdr http.Header) {
			hdr.Add(roleHeader, "full")
			hdr.Add(roleHeader, "answer")
		}},
		{"empty_then_answer", func(hdr http.Header) {
			hdr.Add(roleHeader, "")
			hdr.Add(roleHeader, "answer")
		}},
		{"comma_joined", func(hdr http.Header) { hdr.Add(roleHeader, "full, readonly") }},
		{"uppercase_full", func(hdr http.Header) { hdr.Add(roleHeader, "FULL") }},
		{"mixed_case_full", func(hdr http.Header) { hdr.Add(roleHeader, "Full") }},
		{"restricted_extension", func(hdr http.Header) { hdr.Add(roleHeader, "extension") }},
		{"restricted_readonly", func(hdr http.Header) { hdr.Add(roleHeader, "readonly") }},
		{"restricted_answer", func(hdr http.Header) { hdr.Add(roleHeader, "answer") }},
		{"restricted_scoped", func(hdr http.Header) { hdr.Add(roleHeader, "scoped") }},
		{"non_canonical_restricted", func(hdr http.Header) { hdr["x-persona-role"] = []string{"readonly"} }},
		{"non_canonical_empty", func(hdr http.Header) { hdr["x-persona-role"] = []string{""} }},
		{"non_canonical_dual_full_readonly", func(hdr http.Header) {
			hdr[roleHeader] = []string{"full"}
			hdr["x-persona-role"] = []string{"readonly"}
		}},
		{"non_canonical_dual_full_full", func(hdr http.Header) {
			hdr[roleHeader] = []string{"full"}
			hdr["x-persona-role"] = []string{"full"}
		}},
		{"non_canonical_two_mixed_cases", func(hdr http.Header) {
			hdr["x-persona-role"] = []string{"full"}
			hdr["X-PERSONA-ROLE"] = []string{"readonly"}
		}},
		{"empty_canonical_with_non_canonical_restricted", func(hdr http.Header) {
			hdr[roleHeader] = []string{}
			hdr["x-persona-role"] = []string{"readonly"}
		}},
	}

	for _, pattern := range patterns {
		for _, tc := range rejected {
			t.Run(pattern+"/reject/"+tc.name, func(t *testing.T) {
				before := calls.Load()
				rec := send(pattern, tc.setHeader)
				if rec.Code != http.StatusForbidden {
					t.Fatalf("%s (%s): status=%d body=%s, want 403", pattern, tc.name, rec.Code, rec.Body.String())
				}
				if got := calls.Load(); got != before {
					t.Fatalf("%s (%s): port calls=%d, want 0 new calls", pattern, tc.name, got-before)
				}
			})
		}
	}

	allowed := []struct {
		name      string
		setHeader func(http.Header)
	}{
		{"absent_header", nil},
		{"single_full", func(hdr http.Header) { hdr.Add(roleHeader, "full") }},
		{"trimmed_full", func(hdr http.Header) { hdr.Add(roleHeader, "  full\t") }},
		{"full_with_empty_non_canonical_slice", func(hdr http.Header) {
			hdr[roleHeader] = []string{"full"}
			hdr["x-persona-role"] = []string{}
		}},
	}

	for _, tc := range allowed {
		t.Run("allow/"+tc.name, func(t *testing.T) {
			for _, pattern := range patterns {
				before := calls.Load()
				rec := send(pattern, tc.setHeader)
				if rec.Code == http.StatusForbidden {
					t.Fatalf("%s (%s): got 403, want route to pass role guard", pattern, tc.name)
				}
				if strings.HasSuffix(pattern, "/capabilities") {
					if rec.Code != http.StatusOK {
						t.Fatalf("%s (%s): status=%d, want 200", pattern, tc.name, rec.Code)
					}
					continue
				}
				if calls.Load() <= before {
					t.Fatalf("%s (%s): expected downstream port call after role guard, got none (status=%d)", pattern, tc.name, rec.Code)
				}
			}
		})
	}
	t.Run("allow/nil_header_map", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, modapi.TaskWorkspacePath+"/capabilities", nil)
		req.Header = nil
		rec := httptest.NewRecorder()
		h.mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("nil Header map: status=%d body=%s, want 200", rec.Code, rec.Body.String())
		}
	})
}

func TestWorkspaceRoutesRequireTargetAndService(t *testing.T) {
	var checks atomic.Int64
	config := &spyWorkspaceConfig{calls: &checks}
	for _, tc := range []struct {
		name       string
		todos      *spyTodoPort
		want       int
		wantChecks int64
	}{
		{"no target", &spyTodoPort{orchestration: stubOrchestration{}, governance: stubGovernance{}}, http.StatusServiceUnavailable, 0},
		{"no service", &spyTodoPort{config: config}, http.StatusServiceUnavailable, 0},
		{"target refused", &spyTodoPort{config: config, orchestration: stubOrchestration{}, governance: stubGovernance{}}, http.StatusTeapot, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &customHost{mux: http.NewServeMux(), todos: tc.todos}
			if err := (Module{}).Register(h); err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{"/hierarchy/example", "/decisions/groups"} {
				before := checks.Load()
				rec := httptest.NewRecorder()
				h.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, modapi.TaskWorkspacePath+path, nil))
				if rec.Code != tc.want {
					t.Errorf("GET %s = %d, want %d", path, rec.Code, tc.want)
				}
				if got := checks.Load() - before; got != tc.wantChecks {
					t.Errorf("GET %s target checks = %d, want %d", path, got, tc.wantChecks)
				}
			}
		})
	}
}

func TestNilPortsGuardBoardHistoryAndProgressRegistration(t *testing.T) {
	t.Run("nil_todos_and_tasks_ports", func(t *testing.T) {
		h := &customHost{mux: http.NewServeMux()}
		if err := (Module{}).Register(h); err != nil {
			t.Fatalf("Register: %v", err)
		}
		if len(h.jobs) != 0 || len(h.tools) != 1 {
			t.Fatalf("without ports: jobs=%d tools=%d, want 0 and 1 read-only okr tool", len(h.jobs), len(h.tools))
		}
		for _, path := range []string{
			modapi.TaskWorkspacePath + "/board",
			modapi.TaskWorkspacePath + "/board?stale=perhaps",
			modapi.TaskWorkspacePath + "/history",
			modapi.TaskWorkspacePath + "/history?limit=0",
			modapi.TaskWorkspacePath + "/health",
			modapi.TaskWorkspacePath + "/directions",
			modapi.TaskWorkspacePath + "/hierarchy/example",
			modapi.TaskWorkspacePath + "/decisions/groups",
		} {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set(roleHeader, "full")
			rec := httptest.NewRecorder()
			h.mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("GET %s without todos port = %d %s, want 503", path, rec.Code, rec.Body.String())
			}

			badReq := httptest.NewRequest(http.MethodGet, path, nil)
			badReq.Header.Add(roleHeader, "full")
			badReq.Header.Add(roleHeader, "readonly")
			badRec := httptest.NewRecorder()
			h.mux.ServeHTTP(badRec, badReq)
			if badRec.Code != http.StatusForbidden {
				t.Fatalf("GET %s with multi-value role without todos port = %d, want 403", path, badRec.Code)
			}
		}
	})

	t.Run("words_present_with_nil_progress_subport", func(t *testing.T) {
		var calls atomic.Int64
		h := &customHost{
			mux:   http.NewServeMux(),
			words: &spyWordsPort{calls: &calls, progress: nil},
		}
		if err := (Module{}).Register(h); err != nil {
			t.Fatalf("Register: %v", err)
		}
		if _, ok := h.jobs[ownerWordsTriageJob]; !ok {
			t.Fatalf("expected %q job to be registered when words port is non-nil", ownerWordsTriageJob)
		}
		if _, ok := h.jobs[ownerWordsProgressJob]; ok {
			t.Fatalf("unexpected %q job registered when OwnerWordsProgress() is nil", ownerWordsProgressJob)
		}
		for _, tool := range h.tools {
			if slices.Contains([]string{"workspace_progress", "workspace_progress_read", "workspace_progress_write", "workspace_progress_done"}, tool.Name) {
				t.Fatalf("unexpected progress tool %q registered when OwnerWordsProgress() is nil", tool.Name)
			}
		}
		if err := h.jobs[ownerWordsTriageJob](t.Context()); err != nil || calls.Load() != 1 {
			t.Fatalf("triage job: err=%v calls=%d, want nil and 1", err, calls.Load())
		}

		req := httptest.NewRequest(http.MethodPost, modapi.TaskWorkspacePath+"/progress", nil)
		req.Header.Set(roleHeader, "full")
		rec := httptest.NewRecorder()
		h.mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("POST /progress with nil progress subport = %d %s, want 503", rec.Code, rec.Body.String())
		}
	})
}

func TestHistoryMoreWithEmptyItemsDoesNotPanic(t *testing.T) {
	h := &testHost{mux: http.NewServeMux()}
	if err := (Module{}).Register(h); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		items []modapi.WorkspaceHistoryItem
	}{
		{"nil_items", nil},
		{"empty_items", []modapi.WorkspaceHistoryItem{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h.todos.history = func(modapi.WorkspaceHistoryQuery) (modapi.WorkspaceHistoryPage, bool, error) {
				return modapi.WorkspaceHistoryPage{Items: tc.items, TotalCount: 3}, true, nil
			}
			w := getWorkspaceHistory(h, "?limit=1")
			if w.Code != http.StatusOK {
				t.Fatalf("history (%s) = %d %s, want 200", tc.name, w.Code, w.Body.String())
			}
			var page modapi.WorkspaceHistoryPage
			if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
				t.Fatalf("unmarshal history (%s): %v", tc.name, err)
			}
			if page.NextCursor != "" {
				t.Fatalf("history (%s) NextCursor = %q, want empty", tc.name, page.NextCursor)
			}
		})
	}
}
