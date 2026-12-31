package taskworkspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
)

type testTaskPort struct {
	modapi.TaskPort
	ready bool
}

func (p *testTaskPort) FleetReady() bool { return p.ready }

type testTodoPort struct {
	modapi.TodoPort
	loaded  bool
	board   func(modapi.WorkspaceBoardQuery) (*modapi.WorkspaceBoard, error)
	history func(modapi.WorkspaceHistoryQuery) (modapi.WorkspaceHistoryPage, bool, error)
}

func (p *testTodoPort) InventoryLoaded() bool { return p.loaded }
func (p *testTodoPort) WorkspaceConfig() modapi.WorkspaceConfigPort {
	return nil // Probe and role tests never enter the configuration handlers.
}
func (p *testTodoPort) WorkspaceOrchestration() modapi.WorkspaceOrchestrationPort {
	return nil
}
func (p *testTodoPort) WorkspaceGovernance() modapi.WorkspaceGovernancePort {
	return nil
}
func (p *testTodoPort) WorkspaceBoard(_ context.Context, q modapi.WorkspaceBoardQuery) (*modapi.WorkspaceBoard, error) {
	return p.board(q)
}
func (p *testTodoPort) WorkspaceHistory(_ context.Context, q modapi.WorkspaceHistoryQuery) (modapi.WorkspaceHistoryPage, bool, error) {
	return p.history(q)
}

type testHost struct {
	modapi.Host
	mux       *http.ServeMux
	tasks     testTaskPort
	todos     testTodoPort
	words     modapi.OwnerUtterancePort
	jobs      map[string]func(context.Context) error
	settings  []modapi.Setting
	tools     []modapi.MCPTool
	routes    []string
	records   modapi.RecordsPort
	schedules modapi.SchedulePort
	events    modapi.EventPort
}

func (h *testHost) Schedules() modapi.SchedulePort { return h.schedules }
func (h *testHost) Events() modapi.EventPort       { return h.events }

func (h *testHost) AddSetting(s modapi.Setting) error {
	h.settings = append(h.settings, s)
	return nil
}

func (h *testHost) AddMCPTool(t modapi.MCPTool) error {
	h.tools = append(h.tools, t)
	return nil
}

func (*testHost) Prompts() modapi.PromptPort { return testPrompts{} }

// testPrompts names each tool's description after it, with an empty schema.
type testPrompts struct{ modapi.PromptPort }

// Translate echoes what the module asks the host's catalog for: the language, the key and the arguments in key order.
func (testPrompts) Translate(lang, key string, args map[string]any) string {
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(args)) {
		parts = append(parts, k+"="+fmt.Sprint(args[k]))
	}
	if len(parts) == 0 {
		return lang + ":" + key
	}
	return lang + ":" + key + "{" + strings.Join(parts, ",") + "}"
}

func (testPrompts) ToolPrompt(name string) (string, modapi.ToolSchema) {
	return "the " + name + " tool", modapi.ToolSchema(`{"type":"object"}`)
}

func (h *testHost) OwnerUtterances() modapi.OwnerUtterancePort { return h.words }

func (h *testHost) AddBackgroundJob(name string, run func(context.Context) error) error {
	if h.jobs == nil {
		h.jobs = map[string]func(context.Context) error{}
	}
	h.jobs[name] = run
	return nil
}

func (h *testHost) AddHubRoute(pattern string, handler http.HandlerFunc) error {
	h.routes = append(h.routes, pattern)
	h.mux.HandleFunc(pattern, handler)
	return nil
}

func (h *testHost) Records() modapi.RecordsPort { return h.records }

func (h *testHost) Tasks() modapi.TaskPort { return &h.tasks }
func (h *testHost) Todos() modapi.TodoPort { return &h.todos }
func (*testHost) Logf(string, ...any)      {}

func TestTaskWorkspaceBoardQuery(t *testing.T) {
	h := &testHost{mux: http.NewServeMux()}
	if err := (Module{}).Register(h); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, params string
		query        modapi.WorkspaceBoardQuery
		readErr      error
		status       int
	}{
		{name: "unfiltered", status: http.StatusOK},
		{name: "filters", params: "?direction=dir_release&repository=repo_web&stale=true",
			query: modapi.WorkspaceBoardQuery{Direction: "dir_release", Repository: "repo_web",
				Repositories: []modapi.WorkspaceRepositoryID{"repo_web"}, StaleAfter: 72 * time.Hour}, status: http.StatusOK},
		{name: "repeated repositories", params: "?repository=repo_web&repository=repo_api",
			query: modapi.WorkspaceBoardQuery{Repositories: []modapi.WorkspaceRepositoryID{"repo_web", "repo_api"}}, status: http.StatusOK},
		{name: "comma-separated repositories", params: "?repository=repo_web,repo_api",
			query: modapi.WorkspaceBoardQuery{Repositories: []modapi.WorkspaceRepositoryID{"repo_web", "repo_api"}}, status: http.StatusOK},
		{name: "mixed repositories with spaces and duplicates", params: "?repository=&repository=+repo_api+,%20,,repo_web&repository=repo_api,repo_docs&repository=repo_web",
			query: modapi.WorkspaceBoardQuery{Repositories: []modapi.WorkspaceRepositoryID{"repo_api", "repo_web", "repo_docs"}}, status: http.StatusOK},
		{name: "deduplicated single repository", params: "?repository=+repo_web+,&repository=repo_web",
			query: modapi.WorkspaceBoardQuery{Repository: "repo_web", Repositories: []modapi.WorkspaceRepositoryID{"repo_web"}}, status: http.StatusOK},
		{name: "blank repositories", params: "?repository=+,,&repository=%20", status: http.StatusOK},
		{name: "direction tree", params: "?direction=dir_release&include_open_children=true",
			query: modapi.WorkspaceBoardQuery{Direction: "dir_release", IncludeOpenChildren: true}, status: http.StatusOK},
		{name: "default folding", params: "?include_open_children=false", status: http.StatusOK},
		{name: "invalid child option", params: "?include_open_children=perhaps", status: http.StatusBadRequest},
		{name: "custom age in hours", params: "?stale_hours=0.5",
			query: modapi.WorkspaceBoardQuery{StaleAfter: 30 * time.Minute}, status: http.StatusOK},
		{name: "explicitly include fresh work", params: "?stale=false&stale_hours=12", status: http.StatusOK},
		{name: "invalid stale", params: "?stale=perhaps", status: http.StatusBadRequest},
		{name: "invalid age", params: "?stale_hours=NaN", status: http.StatusBadRequest},
		{name: "age must be positive", params: "?stale_hours=0", status: http.StatusBadRequest},
		{name: "unavailable", readErr: errors.New("ledger unavailable"), status: http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			h.todos.board = func(query modapi.WorkspaceBoardQuery) (*modapi.WorkspaceBoard, error) {
				called = true
				if !reflect.DeepEqual(query, tc.query) {
					t.Errorf("query = %+v, want %+v", query, tc.query)
				}
				return &modapi.WorkspaceBoard{}, tc.readErr
			}
			r := httptest.NewRequest(http.MethodGet, modapi.TaskWorkspacePath+"/board"+tc.params, nil)
			r.Header.Set("X-Persona-Role", "full")
			w := httptest.NewRecorder()
			h.mux.ServeHTTP(w, r)
			if w.Code != tc.status || called != (tc.status != http.StatusBadRequest) {
				t.Fatalf("board = %d %s, ledger read = %v, want status %d", w.Code, w.Body, called, tc.status)
			}
			if w.Code == http.StatusOK && w.Header().Get("Content-Type") != "application/json" {
				t.Errorf("content type = %q", w.Header().Get("Content-Type"))
			}
		})
	}
}

func TestTaskWorkspaceProbes(t *testing.T) {
	m := Module{}
	h := &testHost{mux: http.NewServeMux()}
	if err := m.Register(h); err != nil {
		t.Fatal(err)
	}
	get := func(path, role string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("X-Persona-Role", role)
		w := httptest.NewRecorder()
		h.mux.ServeHTTP(w, r)
		return w
	}
	for _, pattern := range m.Info().HubRoutes {
		method, path, _ := strings.Cut(pattern, " ")
		path = strings.NewReplacer("{id}", "example", "{task_id}", "example").Replace(path)
		for _, role := range []string{"answer", "extension"} {
			r := httptest.NewRequest(method, path, nil)
			r.Header.Set("X-Persona-Role", role)
			w := httptest.NewRecorder()
			h.mux.ServeHTTP(w, r)
			if w.Code != http.StatusForbidden {
				t.Errorf("%s for %s credentials = %d, want 403", pattern, role, w.Code)
			}
		}
	}
	w := get(modapi.TaskWorkspacePath+"/capabilities", "full")
	var features []string
	if err := json.Unmarshal(w.Body.Bytes(), &features); w.Code != http.StatusOK || err != nil || !slices.Equal(features, []string{"module.task-workspace"}) {
		t.Fatalf("capabilities = %d %s, err = %v", w.Code, w.Body, err)
	}
	for _, tc := range []struct {
		fleetReady, inventoryLoaded bool
		status                      int
	}{
		{false, true, http.StatusServiceUnavailable},
		{true, false, http.StatusServiceUnavailable},
		{true, true, http.StatusNoContent},
	} {
		h.tasks.ready, h.todos.loaded = tc.fleetReady, tc.inventoryLoaded
		if w := get(modapi.TaskWorkspacePath+"/health", "full"); w.Code != tc.status {
			t.Errorf("health with fleet ready = %v, inventory loaded = %v: got %d, want %d", tc.fleetReady, tc.inventoryLoaded, w.Code, tc.status)
		}
	}
}

// testWords is the owner-words port as the module uses it: it counts the triage loops the module's job runs, and its
// progress records what the module hands it.
type testWords struct {
	modapi.OwnerUtterancePort
	runs     int
	progress testProgress
}

func (w *testWords) RunOwnerUtteranceTriage(context.Context) error {
	w.runs++
	return nil
}

func (w *testWords) OwnerWordsProgress() modapi.OwnerWordsProgressPort { return &w.progress }

// testProgress is the progress as the module uses it: the away threshold its loop was handed for the stored settings
// a test asks about, how often a run was asked for, and what the run's tools passed on.
type testProgress struct {
	modapi.OwnerWordsProgressPort
	away      func(json.RawMessage) time.Duration
	starts    int
	running   bool
	written   []modapi.OwnerWordsProgressWrite
	read      []modapi.OwnerWordsProgressRead
	finished  []string
	callers   []modapi.ToolCall
	sorted    []modapi.OwnerWordsSortStep
	sortCalls int
}

func (p *testProgress) Run(_ context.Context, away func(json.RawMessage) time.Duration) error {
	p.away = away
	return nil
}

func (p *testProgress) Start(context.Context, *modapi.ToolCall) (modapi.OwnerWordsProgressStart, error) {
	p.starts++
	if p.running {
		return modapi.OwnerWordsProgressStart{Tasks: 3, Waiting: 1}, nil
	}
	return modapi.OwnerWordsProgressStart{Started: true}, nil
}

func (p *testProgress) Read(_ context.Context, call modapi.ToolCall, r modapi.OwnerWordsProgressRead) (string, error) {
	p.callers, p.read = append(p.callers, call), append(p.read, r)
	return "read", nil
}

func (p *testProgress) Write(_ context.Context, call modapi.ToolCall, w modapi.OwnerWordsProgressWrite) (string, error) {
	p.callers, p.written = append(p.callers, call), append(p.written, w)
	return "written", nil
}

func (p *testProgress) Finish(_ context.Context, call modapi.ToolCall, note string) (string, error) {
	p.callers, p.finished = append(p.callers, call), append(p.finished, note)
	return "done", nil
}

func (p *testProgress) SortItems(_ context.Context, call modapi.ToolCall) (string, error) {
	p.callers, p.sortCalls = append(p.callers, call), p.sortCalls+1
	return "items", nil
}

func (p *testProgress) SortApply(_ context.Context, call modapi.ToolCall, in modapi.OwnerWordsSortApply) (string, error) {
	p.callers, p.sortCalls, p.sorted = append(p.callers, call), p.sortCalls+1, append(p.sorted, in.Items...)
	return "applied", nil
}

func (p *testProgress) SortDone(_ context.Context, call modapi.ToolCall) (string, error) {
	p.callers, p.sortCalls = append(p.callers, call), p.sortCalls+1
	return "done", nil
}

// The module is what runs the triage of the owner's words: it adds the job its manifest declares, and the job runs the
// port's triage loop; a host with no port (registration-only) gets no job.
func TestTaskWorkspaceRunsTheOwnerWordsTriage(t *testing.T) {
	words := &testWords{}
	h := &testHost{mux: http.NewServeMux(), words: words}
	if err := (Module{}).Register(h); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains((Module{}).Info().BackgroundJobs, ownerWordsTriageJob) {
		t.Fatalf("the manifest's background_jobs %v lack %q", (Module{}).Info().BackgroundJobs, ownerWordsTriageJob)
	}
	for _, key := range []string{modapi.OwnerWordsTriageEnabledKey, modapi.OwnerWordsTriageEveryKey} {
		if !slices.Contains((Module{}).Info().Settings, key) || !slices.ContainsFunc(h.settings, func(s modapi.Setting) bool { return s.Key == key }) {
			t.Fatalf("the module did not declare and register %s", key)
		}
	}
	run, ok := h.jobs[ownerWordsTriageJob]
	if !ok || len(h.jobs) != 2 {
		t.Fatalf("jobs = %v, want %q and %q", slices.Collect(maps.Keys(h.jobs)), ownerWordsTriageJob, ownerWordsProgressJob)
	}
	if err := run(t.Context()); err != nil || words.runs != 1 {
		t.Fatalf("the job ran the triage %d times (err %v), want once", words.runs, err)
	}
	bare := &testHost{mux: http.NewServeMux()}
	if err := (Module{}).Register(bare); err != nil || len(bare.jobs) != 0 {
		t.Fatalf("without a port: err %v, jobs %d, want none", err, len(bare.jobs))
	}
}

func TestOKRManifestKeepsOnlyTheReadBoard(t *testing.T) {
	h := &testHost{mux: http.NewServeMux(), records: newMemoryRecords()}
	if err := (Module{}).Register(h); err != nil {
		t.Fatal(err)
	}
	info := (Module{}).Info()
	wantCollections := []string{"okr_state", "okr_observations", "okr_evidence", "okr_rollups"}
	if !slices.Equal(info.RecordCollections, wantCollections) {
		t.Fatalf("record_collections = %v, want %v", info.RecordCollections, wantCollections)
	}
	// The frozen collections stay declared; the retired schedule slot and reconcile job are gone.
	if len(info.Schedules) != 0 {
		t.Fatalf("schedules = %v, want none", info.Schedules)
	}
	if wantJobs := []string{"owner-words-triage", "owner-words-progress"}; !slices.Equal(info.BackgroundJobs, wantJobs) {
		t.Fatalf("background_jobs = %v, want %v", info.BackgroundJobs, wantJobs)
	}
	if _, ok := h.jobs["okr-collection-reconcile"]; ok {
		t.Fatal("the retired okr-collection-reconcile job was registered")
	}

	readRoute := "GET " + modapi.TaskWorkspacePath + "/okr/directions/{id}"
	if !slices.Contains(info.HubRoutes, readRoute) || !slices.Contains(h.routes, readRoute) {
		t.Fatalf("read route missing: declared=%v registered=%v", slices.Contains(info.HubRoutes, readRoute), slices.Contains(h.routes, readRoute))
	}
	var okrRoutes []string
	for _, route := range h.routes {
		if strings.Contains(route, "/okr/") {
			okrRoutes = append(okrRoutes, route)
		}
	}
	if !slices.Equal(okrRoutes, []string{readRoute}) {
		t.Fatalf("registered okr routes = %v, want only %q", okrRoutes, readRoute)
	}
	for _, route := range info.HubRoutes {
		if strings.Contains(route, "/okr/") && route != readRoute {
			t.Errorf("retired okr route remains in manifest: %s", route)
		}
	}

	readTool := "workspace_okr_get"
	if !slices.Contains(info.MCPTools, readTool) {
		t.Fatalf("read tool missing from manifest: %v", info.MCPTools)
	}
	var okrTools []string
	for _, tool := range h.tools {
		if strings.HasPrefix(tool.Name, "workspace_okr_") {
			okrTools = append(okrTools, tool.Name)
		}
	}
	if !slices.Equal(okrTools, []string{readTool}) {
		t.Fatalf("registered okr tools = %v, want only %q", okrTools, readTool)
	}
	for _, name := range info.MCPTools {
		if strings.HasPrefix(name, "workspace_okr_") && name != readTool {
			t.Errorf("retired okr tool remains in manifest: %s", name)
		}
	}
}
