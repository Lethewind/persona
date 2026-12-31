//go:build !persona_without_task_workspace && !persona_core_only

package all

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace"
)

var pgOkrTemplate = sync.OnceValues(func() (string, error) {
	ctx := context.Background()
	u, err := dbtest.Template(ctx, os.Getenv(dbtest.Env))
	if err != nil {
		return "", err
	}
	d, err := db.Open(ctx, u, db.ManagerSet)
	if err != nil {
		return "", err
	}
	d.Close()
	return db.DatabaseName(u), nil
})

func pgOkrDB(t *testing.T) *db.DB {
	t.Helper()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	template, err := pgOkrTemplate()
	if err != nil {
		t.Fatal(err)
	}
	u, err := dbtest.Copy(t.Context(), base, template)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := dbtest.Return(dbtest.ForTest(context.Background(), t.Name()), base, u); err != nil {
			t.Logf("dbtest: database not reused: %v", err)
		}
	})
	d, err := db.Open(t.Context(), u, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	return d
}

// pgOkrSpaceRecords binds the kernel record engine to the task-workspace
// module space, exactly as the manager host does for a loaded module.
type pgOkrSpaceRecords struct {
	space   modapi.RecordSpace
	backend modapi.RecordBackend
}

func (r pgOkrSpaceRecords) Get(ctx context.Context, q modapi.RecordGetQuery) (modapi.RecordGetResult, error) {
	return r.backend.GetRecords(ctx, r.space, q)
}
func (r pgOkrSpaceRecords) Scan(ctx context.Context, q modapi.RecordScanQuery) (modapi.RecordScanResult, error) {
	return r.backend.ScanRecords(ctx, r.space, q)
}
func (r pgOkrSpaceRecords) Commit(ctx context.Context, b modapi.RecordCommitRequest) (modapi.RecordCommitResult, error) {
	return r.backend.CommitRecords(ctx, r.space, b)
}

type pgOkrConfig struct {
	modapi.WorkspaceConfigPort
	mu   sync.Mutex
	dirs []modapi.WorkspaceDirection
}

func (c *pgOkrConfig) CheckTarget(http.ResponseWriter, *http.Request) bool { return true }
func (c *pgOkrConfig) WriteError(w http.ResponseWriter, _ error) {
	http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
}
func (c *pgOkrConfig) Direction(_ context.Context, id modapi.WorkspaceDirectionID) (modapi.WorkspaceDirection, error) {
	for _, d := range c.dirs {
		if d.ID == id {
			return d, nil
		}
	}
	return modapi.WorkspaceDirection{}, errors.New("direction not visible")
}
func (c *pgOkrConfig) Directions(context.Context) ([]modapi.WorkspaceDirection, error) {
	return c.dirs, nil
}

type pgOkrTodos struct {
	modapi.TodoPort
	config modapi.WorkspaceConfigPort
}

func (t *pgOkrTodos) WorkspaceConfig() modapi.WorkspaceConfigPort { return t.config }
func (t *pgOkrTodos) WorkspaceOrchestration() modapi.WorkspaceOrchestrationPort {
	return struct {
		modapi.WorkspaceOrchestrationPort
	}{}
}
func (t *pgOkrTodos) WorkspaceGovernance() modapi.WorkspaceGovernancePort {
	return struct{ modapi.WorkspaceGovernancePort }{}
}

type pgOkrPrompts struct{}

func (pgOkrPrompts) ToolPrompt(name string) (string, modapi.ToolSchema) {
	return name, modapi.ToolSchema(`{"type":"object"}`)
}
func (pgOkrPrompts) Translate(_, key string, _ map[string]any) string { return key }

type pgOkrRun struct {
	key, requestID, runID string
}

// pgOkrSchedules is a concurrency-safe owned-schedule double. It drives the
// real module consumer exactly as the core script slot does before the node
// RPC; the record engine under test is real Postgres.
type pgOkrSchedules struct {
	mu        sync.Mutex
	tasks     map[string]modapi.OwnedSchedule
	enabled   map[string]bool
	consumers map[string]modapi.ScheduleConsumer
	runs      []pgOkrRun

	inspectCalls int

	entered chan struct{}
	release chan struct{}
	payload json.RawMessage

	// armSignal is invoked by the first SetEnabled(true) from reconcile.
	armSignal func()
	// inspectHook lets the test wait for one background-job sweep without sleep.
	inspectHook func()
	trace       []string
}

func (p *pgOkrSchedules) soleKey() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	for key := range p.tasks {
		return key
	}
	return ""
}

func (p *pgOkrSchedules) note(format string, args ...any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.trace = append(p.trace, fmt.Sprintf(format, args...))
}

func newPgOkrSchedules() *pgOkrSchedules {
	return &pgOkrSchedules{
		tasks:     map[string]modapi.OwnedSchedule{},
		enabled:   map[string]bool{},
		consumers: map[string]modapi.ScheduleConsumer{},
	}
}

const pgOkrSlot = "okr-collection"

func (p *pgOkrSchedules) RegisterSlot(slot string, consumer modapi.ScheduleConsumer) error {
	p.note("RegisterSlot %s", slot)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.consumers[slot] = consumer
	return nil
}

func (p *pgOkrSchedules) EnsureTask(_ context.Context, spec modapi.OwnedTaskSpec) (modapi.OwnedSchedule, error) {
	p.note("EnsureTask %s", spec.Key)
	p.mu.Lock()
	defer p.mu.Unlock()
	if cur, ok := p.tasks[spec.Key]; ok {
		return cur, nil
	}
	cur := modapi.OwnedSchedule{
		OwnerKey: spec.Key, TaskID: modapi.OwnedScheduleID("task-" + spec.Key),
		Generation: 1, Activation: 1, Approved: true,
	}
	p.tasks[spec.Key] = cur
	return cur, nil
}

func (p *pgOkrSchedules) Inspect(_ context.Context, key string) (modapi.OwnedSchedule, error) {
	p.note("Inspect %s", key)
	if p.inspectHook != nil {
		p.inspectHook()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.inspectCalls++
	cur, ok := p.tasks[key]
	if !ok {
		return modapi.OwnedSchedule{}, modapi.ErrScheduleNotEligible
	}
	cur.Enabled = p.enabled[key]
	return cur, nil
}

func (p *pgOkrSchedules) SetEnabled(_ context.Context, key string, enabled bool) (modapi.OwnedSchedule, error) {
	p.note("SetEnabled %s=%v", key, enabled)
	p.mu.Lock()
	defer p.mu.Unlock()
	cur, ok := p.tasks[key]
	if !ok {
		return modapi.OwnedSchedule{}, modapi.ErrScheduleNotEligible
	}
	p.enabled[key] = enabled
	cur.Enabled = enabled
	p.tasks[key] = cur
	if enabled && p.armSignal != nil {
		p.armSignal()
	}
	return cur, nil
}

func (p *pgOkrSchedules) Retire(_ context.Context, key string, taskID modapi.OwnedScheduleID) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	cur, ok := p.tasks[key]
	if !ok || cur.TaskID != taskID {
		return modapi.ErrScheduleNotEligible
	}
	p.enabled[key] = false
	cur.Enabled = false
	p.tasks[key] = cur
	return nil
}

func (p *pgOkrSchedules) AuthorizeCollector(_ context.Context, key string, spec modapi.CollectorSpec) (modapi.OwnedSchedule, error) {
	p.note("Authorize %s", key)
	p.mu.Lock()
	defer p.mu.Unlock()
	cur, ok := p.tasks[key]
	if !ok {
		cur = modapi.OwnedSchedule{OwnerKey: key, TaskID: modapi.OwnedScheduleID("task-" + key), Generation: 1, Activation: 1, Approved: true}
	}
	cur.Collector = modapi.CollectorGrant{
		Approved: true, AllowManual: spec.AllowManual, Consumer: pgOkrSlot, Generation: cur.Generation,
		Manifest: spec.Manifest,
	}
	p.tasks[key] = cur
	return cur, nil
}

func (p *pgOkrSchedules) RunOwnedManual(ctx context.Context, key, requestID string) (modapi.OwnedManualRun, error) {
	p.mu.Lock()
	cur := p.tasks[key]
	consumer := p.consumers[pgOkrSlot]
	entered, release := p.entered, p.release
	payload := p.payload
	p.mu.Unlock()

	runID := "run_" + fmt.Sprintf("%016x", hashOkrRequest(key, requestID))
	occ := modapi.ScheduleOccurrence{
		OwnerKey: key, TaskID: cur.TaskID,
		RunID: modapi.ScheduleRunID(runID), RequestID: modapi.ManualRequestID(requestID),
	}
	if err := consumer.DispatchSchedule(ctx, occ); err != nil {
		return modapi.OwnedManualRun{RunID: occ.RunID}, err
	}
	p.mu.Lock()
	p.runs = append(p.runs, pgOkrRun{key: key, requestID: requestID, runID: runID})
	p.mu.Unlock()

	if entered != nil {
		close(entered)
		select {
		case <-release:
		case <-ctx.Done():
			return modapi.OwnedManualRun{RunID: occ.RunID}, ctx.Err()
		}
	}
	if payload != nil {
		artifact, ok := consumer.(modapi.ScheduleArtifactConsumer)
		if !ok {
			return modapi.OwnedManualRun{RunID: occ.RunID}, modapi.ErrScheduleUnavailable
		}
		if err := artifact.DispatchArtifact(ctx, occ, payload); err != nil {
			return modapi.OwnedManualRun{RunID: occ.RunID}, err
		}
	}
	return modapi.OwnedManualRun{RunID: occ.RunID}, nil
}

func hashOkrRequest(key, requestID string) uint64 {
	// FNV is enough for a stable test run identity; the module derives its own.
	var h uint64 = 1469598103934665603
	for _, b := range []byte(key + "\x00" + requestID) {
		h ^= uint64(b)
		h *= 1099511628211
	}
	return h
}

// RunOwnedEvent is required by modapi.SchedulePort. Event-triggered OKR collection was removed; the module no
// longer registers an event consumer, so the test double rejects every event run.
func (p *pgOkrSchedules) RunOwnedEvent(context.Context, string, string, string, time.Time) (modapi.OwnedEventRun, error) {
	return modapi.OwnedEventRun{}, modapi.ErrScheduleNotEligible
}

type pgOkrHost struct {
	modapi.Host
	mux       *http.ServeMux
	records   modapi.RecordsPort
	schedules *pgOkrSchedules
	todos     modapi.TodoPort
	jobs      map[string]func(context.Context) error
}

func (h *pgOkrHost) AddHubRoute(pattern string, handler http.HandlerFunc) error {
	h.mux.HandleFunc(pattern, handler)
	return nil
}
func (h *pgOkrHost) AddBackgroundJob(name string, run func(context.Context) error) error {
	if h.jobs == nil {
		h.jobs = map[string]func(context.Context) error{}
	}
	h.jobs[name] = run
	return nil
}
func (h *pgOkrHost) AddMCPTool(modapi.MCPTool) error            { return nil }
func (h *pgOkrHost) AddSetting(modapi.Setting) error            { return nil }
func (h *pgOkrHost) Logf(string, ...any)                        {}
func (h *pgOkrHost) Prompts() modapi.PromptPort                 { return pgOkrPrompts{} }
func (h *pgOkrHost) OwnerUtterances() modapi.OwnerUtterancePort { return nil }
func (h *pgOkrHost) Tasks() modapi.TaskPort                     { return nil }
func (h *pgOkrHost) Todos() modapi.TodoPort                     { return h.todos }
func (h *pgOkrHost) Records() modapi.RecordsPort                { return h.records }
func (h *pgOkrHost) Schedules() modapi.SchedulePort             { return h.schedules }
func (h *pgOkrHost) Events() modapi.EventPort                   { return nil }

type pgOkrEnv struct {
	t         *testing.T
	server    *httptest.Server
	host      *pgOkrHost
	schedules *pgOkrSchedules
	direction string
	tenure    string
	key       string
	db        *db.DB
}

func newPgOkrEnv(t *testing.T, name string) *pgOkrEnv {
	t.Helper()
	database := pgOkrDB(t)

	direction := "pg-" + name
	tenure := "term"
	dirs := []modapi.WorkspaceDirection{{
		ID: modapi.WorkspaceDirectionID(direction), TenureID: modapi.WorkspaceTenureID(tenure),
	}}
	config := &pgOkrConfig{dirs: dirs}
	schedules := newPgOkrSchedules()
	backend := kernel.NewRecordBackend("pg-okr-test", func() platform.Store { return database })
	records := pgOkrSpaceRecords{
		space: modapi.RecordSpace{
			ModuleID:    "task-workspace",
			Collections: []string{"okr_state", "okr_observations", "okr_evidence", "okr_rollups"},
		},
		backend: backend,
	}
	host := &pgOkrHost{
		mux:       http.NewServeMux(),
		records:   records,
		schedules: schedules,
		todos:     &pgOkrTodos{config: config},
	}
	if err := (taskworkspace.Module{}).Register(host); err != nil {
		t.Fatalf("register module: %v", err)
	}

	env := &pgOkrEnv{
		t: t, server: httptest.NewServer(host.mux), host: host, schedules: schedules,
		direction: direction, tenure: tenure, key: "b/" + direction + "/" + tenure, db: database,
	}
	t.Cleanup(env.server.Close)
	return env
}

func (e *pgOkrEnv) url(path string) string {
	return e.server.URL + modapi.TaskWorkspacePath + "/okr/directions/" + e.direction + path
}

func (e *pgOkrEnv) raw(method, path string, body any) (int, map[string]any) {
	e.t.Helper()
	var reader *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			e.t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	req, err := http.NewRequest(method, e.url(path), reader)
	if err != nil {
		e.t.Fatal(err)
	}
	req.Header.Set(assistantwire.RoleHeader, "full")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatalf("request %s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	var decoded map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&decoded)
	return resp.StatusCode, decoded
}

// TestPostgresOkrLegacyRecordsRemainReadOnly seeds rows in the four retired
// collections directly and proves the retained read-only board GET never
// writes, updates or removes them. The write/collection endpoints are gone.
func TestPostgresOkrLegacyRecordsRemainReadOnly(t *testing.T) {
	e := newPgOkrEnv(t, "readonly")
	ctx := t.Context()
	collections := []string{"okr_state", "okr_observations", "okr_evidence", "okr_rollups"}

	var ops []modapi.RecordOperation
	for ci, collection := range collections {
		for i := range 3 {
			key := fmt.Sprintf("legacy/%d/%d", ci, i)
			data, err := json.Marshal(map[string]any{"series_id": "old", "value": i})
			if err != nil {
				t.Fatal(err)
			}
			ops = append(ops, modapi.RecordOperation{
				Op:         modapi.RecordOpPut,
				Collection: modapi.RecordCollection(collection),
				Key:        modapi.RecordLogicalKey(key),
				Expected:   0,
				Data:       data,
			})
		}
	}
	if _, err := e.host.records.Commit(ctx, modapi.RecordCommitRequest{Ops: ops}); err != nil {
		t.Fatalf("seed legacy records: %v", err)
	}
	before := map[string]map[string][]byte{}
	for _, collection := range collections {
		before[collection] = scanPgOkrCollection(t, e, collection)
	}

	status, body := e.raw(http.MethodGet, "", nil)
	if status != http.StatusOK {
		t.Fatalf("read-only board status %d: %v", status, body)
	}

	for _, collection := range collections {
		after := scanPgOkrCollection(t, e, collection)
		if !reflect.DeepEqual(before[collection], after) {
			t.Fatalf("collection %s changed after read: before=%v after=%v", collection, before[collection], after)
		}
	}
}

// TestPostgresOkrCollectionEndpointsAndSlotRemoved proves the old OKR write
// HTTP surface and the module schedule slot registration are gone. Schedule
// execution isolation itself is covered in the assistant/schedule package;
// here the module no longer registers a consumer or reconcile job.
func TestPostgresOkrCollectionEndpointsAndSlotRemoved(t *testing.T) {
	e := newPgOkrEnv(t, "removed")

	if len(e.schedules.consumers) != 0 {
		t.Fatalf("module registered schedule slots after retirement: %v", e.schedules.consumers)
	}
	if _, ok := e.host.jobs["okr-collection-reconcile"]; ok {
		t.Fatal("okr-collection-reconcile job still registered")
	}

	removed := []struct {
		method string
		path   string
	}{
		{http.MethodPut, "/cycles"},
		{http.MethodPut, "/controls"},
		{http.MethodPost, "/collection/authorize"},
		{http.MethodPost, "/collection/run"},
		{http.MethodPost, "/observations"},
		{http.MethodPost, "/artifacts"},
		{http.MethodGet, "/history"},
		{http.MethodGet, "/guidance"},
		{http.MethodPost, "/proposals"},
		{http.MethodPost, "/proposals/current/decide"},
		{http.MethodPost, "/cycles/cycle/rollover"},
		{http.MethodPost, "/guidance/unmute"},
		{http.MethodPost, "/guidance"},
	}
	for _, tc := range removed {
		status, body := e.raw(tc.method, tc.path, map[string]any{})
		if status != http.StatusNotFound {
			t.Fatalf("%s %s = %d, want 404 (%v)", tc.method, tc.path, status, body)
		}
	}

	// The single retained read endpoint still exists.
	status, _ := e.raw(http.MethodGet, "", nil)
	if status != http.StatusOK {
		t.Fatalf("retained GET board status %d, want 200", status)
	}
}

func scanPgOkrCollection(t *testing.T, e *pgOkrEnv, collection string) map[string][]byte {
	t.Helper()
	result, err := e.host.records.Scan(t.Context(), modapi.RecordScanQuery{
		Collection: modapi.RecordCollection(collection),
		Order:      modapi.RecordScanSortAsc,
		Limit:      modapi.RecordScanLimit,
	})
	if err != nil {
		t.Fatalf("scan %s: %v", collection, err)
	}
	rows := make(map[string][]byte, len(result.Records))
	for _, record := range result.Records {
		rows[string(record.Key)] = append([]byte(nil), record.Data...)
	}
	return rows
}
