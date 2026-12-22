package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func recordedTimeoutFailure() *rpc.Error {
	return &rpc.Error{
		Message: "Codex opened in a new tab on the computer, but did not recognise its session within 180 seconds\nError: workspace routing discovery timed out",
		Data:    json.RawMessage(`{"idempotency_recorded":true}`),
	}
}

type autoRetryStore struct {
	*staleAcceptStore
	failUpdate atomic.Bool
	onUpdate   func(s *autoRetryStore, id, expect, next string, tasks json.RawMessage)
	onGetPlan  func(id string)
}

func newAutoRetryStore() *autoRetryStore {
	return &autoRetryStore{staleAcceptStore: newStaleAcceptStore()}
}

func (s *autoRetryStore) TaskPlan(ctx context.Context, id string) (*db.TaskPlanRow, error) {
	row, err := s.staleAcceptStore.TaskPlan(ctx, id)
	if s.onGetPlan != nil {
		s.onGetPlan(id)
	}
	return row, err
}

func (s *autoRetryStore) TaskPlansQueued(_ context.Context, _ time.Time) ([]db.TaskPlanRow, error) {
	s.plansMu.Lock()
	defer s.plansMu.Unlock()
	out := make([]db.TaskPlanRow, 0, len(s.plans))
	for _, row := range s.plans {
		if row.State == "started" {
			out = append(out, row)
		}
	}
	return out, nil
}

func (s *autoRetryStore) UpdateTaskPlan(ctx context.Context, id, expectState, nextState string, tasks json.RawMessage, at time.Time) (bool, error) {
	if s.onUpdate != nil {
		s.onUpdate(s, id, expectState, nextState, tasks)
	}
	if s.failUpdate.Load() {
		return false, errors.New("simulated plan write failure")
	}
	return s.staleAcceptStore.UpdateTaskPlan(ctx, id, expectState, nextState, tasks, at)
}

type autoRetryHub struct {
	*resumeFakeHub
	mu            sync.Mutex
	onStart       func(h *autoRetryHub, params map[string]any) (string, error)
	onStartStatus func(h *autoRetryHub, p proto.StartStatusParams) (proto.StartStatus, error)
	launchers     map[string][]proto.Launcher
	checks        map[string]proto.LauncherCheck
	nextSeq       int
}

func newAutoRetryHub() *autoRetryHub {
	base := newResumeFakeHub()
	base.devices = []assistant.Device{
		{ID: "server", Name: "server", Home: "/home/me", Online: true, Reachable: true},
		{ID: "box", Name: "box", Home: "/Users/me", Online: true, Reachable: true, StartIdempotency: true},
	}
	base.setSessions("server", proto.Session{
		SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/me/.persona/assistant",
	})
	base.setSessions("box")
	base.hello.Agents.LauncherHealth.Enabled = new(true)
	return &autoRetryHub{
		resumeFakeHub: base,
		launchers: map[string][]proto.Launcher{
			"box": {
				{Name: "first", Agent: "claude", Source: "zshrc"},
				{Name: "second", Agent: "claude", Source: "zshrc"},
			},
		},
		checks: map[string]proto.LauncherCheck{},
	}
}

func (h *autoRetryHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	switch p.Method {
	case w.DeviceSessionStart:
		var m map[string]any
		b, _ := json.Marshal(p.Params)
		_ = json.Unmarshal(b, &m)
		h.resumeFakeHub.mu.Lock()
		h.resumeFakeHub.starts = append(h.resumeFakeHub.starts, m)
		h.resumeFakeHub.mu.Unlock()
		h.mu.Lock()
		fn := h.onStart
		h.nextSeq++
		sid := "sess-" + string(rune('a'+h.nextSeq))
		h.mu.Unlock()
		if fn != nil {
			gotSID, err := fn(h, m)
			if err != nil {
				return nil, err
			}
			if gotSID != "" {
				sid = gotSID
			}
		}
		cwd, _ := m["cwd"].(string)
		out, _ := json.Marshal(map[string]any{"session": proto.Session{SessionID: sid, Cwd: cwd, Agent: "claude"}})
		return out, nil
	case w.DeviceLaunchersList:
		var m map[string]any
		b, _ := json.Marshal(p.Params)
		_ = json.Unmarshal(b, &m)
		h.mu.Lock()
		list := append([]proto.Launcher(nil), h.launchers[p.Device]...)
		h.mu.Unlock()
		if m["source"] == proto.ExternalLauncherSource {
			external := []proto.Launcher{}
			for _, l := range list {
				if proto.IsExternalLauncher(l.Name) {
					external = append(external, l)
				}
			}
			out, _ := json.Marshal(models.LauncherListing{Source: proto.ExternalLauncherSource, Launchers: external})
			return out, nil
		}
		out, _ := json.Marshal(map[string]any{"launchers": list})
		return out, nil
	case models.DeviceLaunchersCatalog:
		return nil, fmt.Errorf("unknown method %s", p.Method)
	case w.DeviceLaunchersModels:
		out, _ := json.Marshal(proto.LauncherModels{Agent: "claude", Models: []proto.AgentModel{{ID: "model-one"}}})
		return out, nil
	case w.DeviceLaunchersCheck:
		var m map[string]any
		b, _ := json.Marshal(p.Params)
		_ = json.Unmarshal(b, &m)
		name, _ := m["name"].(string)
		h.mu.Lock()
		c, ok := h.checks[p.Device+"/"+name]
		h.mu.Unlock()
		if ok {
			out, _ := json.Marshal(c)
			return out, nil
		}
		out, _ := json.Marshal(proto.LauncherCheck{OK: true, Agent: "claude", Model: "model-one", Answer: "ok"})
		return out, nil
	case proto.MethodStartStatus:
		var sp proto.StartStatusParams
		b, _ := json.Marshal(p.Params)
		_ = json.Unmarshal(b, &sp)
		h.mu.Lock()
		fn := h.onStartStatus
		h.mu.Unlock()
		if fn != nil {
			st, err := fn(h, sp)
			if err != nil {
				return nil, err
			}
			out, _ := json.Marshal(st)
			return out, nil
		}
		return nil, fmt.Errorf("unknown method %s", p.Method)
	case "workspace.resolve":
		var in struct {
			Path string `json:"path"`
		}
		b, _ := json.Marshal(p.Params)
		_ = json.Unmarshal(b, &in)
		cwd := strings.TrimSpace(in.Path)
		return json.Marshal(proto.Workspace{ID: cwd, Cwd: cwd, Available: true})
	default:
		return h.resumeFakeHub.DeviceCall(ctx, p)
	}
}

func (h *autoRetryHub) startCalls() []map[string]any {
	h.resumeFakeHub.mu.Lock()
	defer h.resumeFakeHub.mu.Unlock()
	return append([]map[string]any(nil), h.resumeFakeHub.starts...)
}

func newAutoRetryService(t *testing.T, h *autoRetryHub, st *autoRetryStore, backoff []time.Duration) *assistant.Service {
	t.Helper()
	ctx := t.Context()
	if err := st.PutSetting(ctx, models.ModelRecordKey("agent.new"), models.ModelRecord{
		Binding: w.ModelBinding{Provider: "launcher.first", Model: "model-one", Effort: "high"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, "assistant", map[string]any{
		"machine_id":          "server",
		"main":                "conv1",
		"collaboration_roles": false,
	}); err != nil {
		t.Fatal(err)
	}
	s := assistant.New(assistant.Options{
		Hub:            h,
		Store:          func() assistant.Store { return st },
		Logf:           func(string, ...any) {},
		StartAutoRetry: backoff,
	})
	t.Cleanup(s.Close)
	return s
}

func createAndWaitAutoRetryPlan(t *testing.T, s *assistant.Service, st *autoRetryStore, title string) (string, assistant.Todo) {
	t.Helper()
	planID := startAutoRetryPlan(t, s, title)
	var todoID string
	waitWorkspaceCond(t, "plan persisted with todo_id", func() bool {
		st.plansMu.Lock()
		_, ok := st.plans[planID]
		st.plansMu.Unlock()
		if !ok {
			return false
		}
		todoID = planTaskSnapshot(t, st, planID).TodoID
		return todoID != ""
	})
	var settled assistant.Todo
	waitWorkspaceCond(t, "auto-retry task start to settle", func() bool {
		td, ok := todoByID(t, s, todoID)
		if ok && (len(td.Agents) == 1 || td.StartError != "") {
			settled = td
			return true
		}
		return false
	})
	return planID, settled
}

func healthOf(t *testing.T, st *autoRetryStore, machine, launcher string) models.LauncherHealth {
	t.Helper()
	var hs models.HealthStore
	if _, err := st.Setting(t.Context(), models.LaunchersHealthKey, &hs); err != nil {
		t.Fatal(err)
	}
	for _, r := range hs.Records {
		if r.Machine == machine && r.Launcher == launcher {
			return r
		}
	}
	return models.LauncherHealth{}
}

type planTaskState struct {
	TodoID       string      `json:"todo_id"`
	StartOpID    string      `json:"start_op_id"`
	Error        string      `json:"error"`
	Run          *db.TodoRun `json:"todo_run,omitempty"`
	StartAttempt *struct {
		Key string `json:"idempotency_key"`
	} `json:"start_attempt,omitempty"`
	Placement *struct {
		Reason string `json:"reason"`
	} `json:"placement,omitempty"`
	Queue *struct {
		Key     string `json:"key"`
		Claimed bool   `json:"claimed"`
	} `json:"queue"`
}

func planTaskSnapshot(t *testing.T, st *autoRetryStore, planID string) planTaskState {
	t.Helper()
	st.plansMu.Lock()
	row := st.plans[planID]
	st.plansMu.Unlock()
	var rawTasks []planTaskState
	if err := json.Unmarshal(row.Tasks, &rawTasks); err != nil || len(rawTasks) == 0 {
		t.Fatalf("unmarshal plan tasks: %v raw=%s", err, row.Tasks)
	}
	return rawTasks[0]
}

func planStartAttemptKey(t *testing.T, st *autoRetryStore, planID string) proto.StartIdempotencyKey {
	t.Helper()
	return proto.StartIdempotencyKey(planTaskSnapshot(t, st, planID).StartOpID)
}

func stuckRetryCount(t *testing.T, st *autoRetryStore, todoID string) int {
	t.Helper()
	var ledger struct {
		Retries map[string]*struct {
			Count int `json:"count"`
		} `json:"retries"`
	}
	if _, err := st.Setting(t.Context(), "assistant.stuck_watch", &ledger); err != nil {
		t.Fatal(err)
	}
	if r := ledger.Retries[todoID]; r != nil {
		return r.Count
	}
	return 0
}

func todoByID(t *testing.T, s *assistant.Service, todoID string) (assistant.Todo, bool) {
	t.Helper()
	code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
	if code != http.StatusOK {
		return assistant.Todo{}, false
	}
	var resp struct {
		Todos []assistant.Todo `json:"todos"`
	}
	if json.Unmarshal(body, &resp) != nil {
		return assistant.Todo{}, false
	}
	for _, td := range resp.Todos {
		if td.ID == todoID {
			return td, true
		}
	}
	return assistant.Todo{}, false
}

func startAutoRetryPlan(t *testing.T, s *assistant.Service, title string) string {
	t.Helper()
	out, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title":     title,
		"role":      "worker",
		"machine":   "box",
		"cwd":       "/Users/me/code/app",
		"why":       "the repository is on box",
		"prompt":    "Run the task.",
		"done_when": []string{"Task finishes"},
	}}})
	planID := cleanupPlanID.FindString(out)
	if err != nil || planID == "" {
		t.Fatalf("task_plan failed: err=%v out=%s", err, out)
	}
	if code, body := resumeHTTPJSON(t, s, http.MethodPost, taskPlansPath+planID+"/start", map[string]any{}); code != http.StatusOK {
		t.Fatalf("start plan %s: status=%d body=%s", planID, code, body)
	}
	return planID
}

func enableBackupLauncher(t *testing.T, s *assistant.Service, h *autoRetryHub) {
	t.Helper()
	for _, name := range []string{"first", "second"} {
		requireCleanupHTTP(t, s, http.MethodPut, "/api/v1/execution/discovered", map[string]any{
			"machine": "box", "source": "zshrc", "launcher": name, "enabled": true,
		})
	}
	requireCleanupHTTP(t, s, http.MethodPost, "/api/v1/launchers/health/check", map[string]any{
		"machine": "box", "launcher": "second",
	})
	h.mu.Lock()
	h.checks["box/first"] = proto.LauncherCheck{Error: "request timed out after 90s"}
	h.mu.Unlock()
}

// A definite failure the node recorded under its start key is replayed from the node's receipt on every automatic
// retry with that key. The retry must mint a fresh key instead of asking again with the recorded one, and the task
// must still start once the launcher works.
func TestAutoRetryAfterRecordedStartFailureUsesFreshKey(t *testing.T) {
	st := newAutoRetryStore()
	h := newAutoRetryHub()
	recorded := recordedTimeoutFailure()
	var calls atomic.Int32
	h.onStart = func(_ *autoRetryHub, _ map[string]any) (string, error) {
		if calls.Add(1) < 3 {
			return "", recorded
		}
		return "sess-ok", nil
	}
	s := newAutoRetryService(t, h, st, []time.Duration{time.Millisecond, 2 * time.Millisecond, 3 * time.Millisecond})
	_, todo := createAndWaitAutoRetryPlan(t, s, st, "retry a recorded refusal")
	if len(todo.Agents) != 1 || todo.StartError != "" {
		t.Fatalf("todo = %+v, want started after retries", todo)
	}
	starts := h.startCalls()
	if len(starts) != 3 {
		t.Fatalf("starts = %d, want 3", len(starts))
	}
	seen := map[proto.StartIdempotencyKey]bool{}
	for i, stCall := range starts {
		key := proto.KeyOfStart(stCall)
		if key == "" {
			t.Fatalf("start %d sent no idempotency key: %v", i, stCall)
		}
		if seen[key] {
			t.Fatalf("start %d reused recorded key %q", i, key)
		}
		seen[key] = true
	}
}

// An uncertain outcome keeps its saved start key so the retry replays the same key and the node can never start a duplicate.
func TestAutoRetryUncertainRecordedOutcomeKeepsSavedKey(t *testing.T) {
	st := newAutoRetryStore()
	h := newAutoRetryHub()
	uncertain := errors.Join(context.DeadlineExceeded, &rpc.Error{
		Message: "deadline exceeded",
		Data:    json.RawMessage(`{"idempotency_recorded":true,"delivered":"unknown"}`),
	})
	var calls atomic.Int32
	h.onStart = func(_ *autoRetryHub, _ map[string]any) (string, error) {
		if calls.Add(1) == 1 {
			return "", uncertain
		}
		return "sess-replayed", nil
	}
	s := newAutoRetryService(t, h, st, []time.Duration{time.Millisecond, 2 * time.Millisecond})
	_, todo := createAndWaitAutoRetryPlan(t, s, st, "keep key on uncertain recorded outcome")
	if len(todo.Agents) != 1 || todo.StartError != "" {
		t.Fatalf("todo = %+v, want started on replay", todo)
	}
	starts := h.startCalls()
	if len(starts) != 2 {
		t.Fatalf("starts = %d, want 2", len(starts))
	}
	k1, k2 := proto.KeyOfStart(starts[0]), proto.KeyOfStart(starts[1])
	if k1 == "" || k1 != k2 {
		t.Fatalf("uncertain recorded outcome changed start key: first=%q second=%q", k1, k2)
	}
}

// When the recorded failure cannot be cleared from the plan (the write fails), the automatic retry must stop instead
// of dispatching with the old key.
func TestAutoRetryStopsWhenRecordedAttemptCannotBeCleared(t *testing.T) {
	st := newAutoRetryStore()
	h := newAutoRetryHub()
	recorded := recordedTimeoutFailure()
	var once sync.Once
	h.onStart = func(_ *autoRetryHub, _ map[string]any) (string, error) {
		once.Do(func() { st.failUpdate.Store(true) })
		return "", recorded
	}
	s := newAutoRetryService(t, h, st, []time.Duration{time.Millisecond, 2 * time.Millisecond})
	planID, todo := createAndWaitAutoRetryPlan(t, s, st, "stop when plan clear fails")
	if todo.StartError == "" {
		t.Fatalf("todo = %+v, want a failed start", todo)
	}
	starts := h.startCalls()
	if len(starts) != 1 {
		t.Fatalf("session.start calls = %d, want 1: retry dispatched after clear failed", len(starts))
	}
	if got, want := planStartAttemptKey(t, st, planID), proto.KeyOfStart(starts[0]); got == "" || got != want {
		t.Fatalf("plan lost recorded attempt key: got %q, want %q", got, want)
	}
	if got := stuckRetryCount(t, st, todo.ID); got != 0 {
		t.Fatalf("stuck ledger retry count = %d, want 0 when no retry was actually dispatched", got)
	}
}

// When the persisted plan holds a different attempt key before clear runs (another try saved one meanwhile), clearing
// must treat the old goroutine as superseded: stop retries, leave the newer plan attempt untouched, and never overwrite
// the plan error or fail the to-do.
func TestAutoRetryStopsWhenPlanHoldsDifferentAttemptKey(t *testing.T) {
	st := newAutoRetryStore()
	h := newAutoRetryHub()
	recorded := recordedTimeoutFailure()
	newerKey := proto.NewStartIdempotencyKey(time.Now().Add(time.Minute))
	var swapped atomic.Bool
	var supersededSeen atomic.Bool
	h.onStart = func(_ *autoRetryHub, m map[string]any) (string, error) {
		if swapped.CompareAndSwap(false, true) {
			oldKey := string(proto.KeyOfStart(m))
			st.plansMu.Lock()
			for id, row := range st.plans {
				if strings.Contains(string(row.Tasks), oldKey) {
					row.Tasks = json.RawMessage(strings.ReplaceAll(string(row.Tasks), oldKey, string(newerKey)))
					st.plans[id] = row
				}
			}
			st.plansMu.Unlock()
		}
		return "", recorded
	}
	ctx := t.Context()
	if err := st.PutSetting(ctx, models.ModelRecordKey("agent.new"), models.ModelRecord{
		Binding: w.ModelBinding{Provider: "launcher.first", Model: "model-one", Effort: "high"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, "assistant", map[string]any{
		"machine_id": "server", "main": "conv1", "collaboration_roles": false,
	}); err != nil {
		t.Fatal(err)
	}
	s := assistant.New(assistant.Options{
		Hub:            h,
		Store:          func() assistant.Store { return st },
		StartAutoRetry: []time.Duration{time.Millisecond, 2 * time.Millisecond},
		Logf: func(format string, args ...any) {
			if strings.Contains(fmt.Sprintf(format, args...), "start attempt superseded") {
				supersededSeen.Store(true)
			}
		},
	})
	t.Cleanup(s.Close)

	title := "leave newer plan attempt alone"
	planID := startAutoRetryPlan(t, s, title)
	waitWorkspaceCond(t, "superseded goroutine to detect key mismatch", supersededSeen.Load)
	s.Close()

	starts := h.startCalls()
	if len(starts) != 1 {
		t.Fatalf("session.start calls = %d, want 1: retry dispatched despite different plan key", len(starts))
	}
	snap := planTaskSnapshot(t, st, planID)
	if proto.StartIdempotencyKey(snap.StartOpID) != newerKey {
		t.Fatalf("plan's newer attempt key was overwritten: got %q, want %q", snap.StartOpID, newerKey)
	}
	if snap.Error != "" {
		t.Fatalf("superseded goroutine wrote stale plan error %q", snap.Error)
	}
	todo, ok := todoByID(t, s, snap.TodoID)
	if !ok {
		t.Fatal("todo disappeared")
	}
	if todo.StartError != "" || todo.DoneAt != nil {
		t.Fatalf("superseded goroutine mutated todo state: %+v", todo)
	}
	if got := stuckRetryCount(t, st, todo.ID); got != 0 {
		t.Fatalf("stuck ledger retry count = %d, want 0", got)
	}
}

// Even without automatic retries, final failure settlement must skip mutating the to-do or plan when the persisted
// plan has already moved to a newer start attempt key.
func TestStartFailureSettlementSkipsSupersededAttempt(t *testing.T) {
	st := newAutoRetryStore()
	h := newAutoRetryHub()
	newerKey := proto.NewStartIdempotencyKey(time.Now().Add(time.Minute))
	var swapped atomic.Bool
	var settlementChecked atomic.Bool
	st.onGetPlan = func(string) {
		if swapped.Load() {
			settlementChecked.Store(true)
		}
	}
	h.onStart = func(_ *autoRetryHub, m map[string]any) (string, error) {
		if swapped.CompareAndSwap(false, true) {
			oldKey := string(proto.KeyOfStart(m))
			st.plansMu.Lock()
			for id, row := range st.plans {
				if strings.Contains(string(row.Tasks), oldKey) {
					row.Tasks = json.RawMessage(strings.ReplaceAll(string(row.Tasks), oldKey, string(newerKey)))
					st.plans[id] = row
				}
			}
			st.plansMu.Unlock()
		}
		return "", &rpc.Error{Code: "permission_denied", Message: "denied", Data: json.RawMessage(`{"idempotency_recorded":true}`)}
	}
	s := newAutoRetryService(t, h, st, []time.Duration{})
	title := "skip settlement after plan key swap"
	planID := startAutoRetryPlan(t, s, title)
	waitWorkspaceCond(t, "settlement to check persisted plan", settlementChecked.Load)
	s.Close()

	snap := planTaskSnapshot(t, st, planID)
	if proto.StartIdempotencyKey(snap.StartOpID) != newerKey || snap.Error != "" {
		t.Fatalf("superseded settlement overwrote plan: %+v", snap)
	}
	todo, ok := todoByID(t, s, snap.TodoID)
	if !ok || todo.StartError != "" || todo.DoneAt != nil {
		t.Fatalf("superseded settlement mutated todo: ok=%v todo=%+v", ok, todo)
	}
}

func TestStartFailureSettlementMissingPlanMatchesLoadPlanError(t *testing.T) {
	t.Run("keyed_missing_plan_is_superseded", func(t *testing.T) {
		st := newAutoRetryStore()
		h := newAutoRetryHub()
		var deleted atomic.Bool
		var settlementChecked atomic.Bool
		st.onGetPlan = func(string) {
			if deleted.Load() {
				settlementChecked.Store(true)
			}
		}
		h.onStart = func(_ *autoRetryHub, _ map[string]any) (string, error) {
			if deleted.CompareAndSwap(false, true) {
				st.plansMu.Lock()
				clear(st.plans)
				st.plansMu.Unlock()
			}
			return "", &rpc.Error{Code: "permission_denied", Message: "denied", Data: json.RawMessage(`{"idempotency_recorded":true}`)}
		}
		s := newAutoRetryService(t, h, st, []time.Duration{})
		_ = startAutoRetryPlan(t, s, "missing plan supersedes keyed start")
		waitWorkspaceCond(t, "settlement to check missing plan", settlementChecked.Load)
		s.Close()

		var todos []assistant.Todo
		code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
		if code != http.StatusOK {
			t.Fatalf("GET /api/v1/todos = %d %s", code, body)
		}
		var resp struct {
			Todos []assistant.Todo `json:"todos"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			t.Fatal(err)
		}
		todos = resp.Todos
		if len(todos) != 1 || todos[0].StartError != "" || todos[0].DoneAt != nil {
			t.Fatalf("missing plan failed to supersede keyed settlement: todos=%+v", todos)
		}
	})

	t.Run("unkeyed_missing_plan_still_settles", func(t *testing.T) {
		st := newAutoRetryStore()
		h := newAutoRetryHub()
		h.devices[1].StartIdempotency = false
		var deleted atomic.Bool
		h.onStart = func(_ *autoRetryHub, _ map[string]any) (string, error) {
			if deleted.CompareAndSwap(false, true) {
				st.plansMu.Lock()
				clear(st.plans)
				st.plansMu.Unlock()
			}
			return "", &rpc.Error{Code: "permission_denied", Message: "denied"}
		}
		s := newAutoRetryService(t, h, st, []time.Duration{})
		_ = startAutoRetryPlan(t, s, "missing plan unkeyed start still fails")
		var todo assistant.Todo
		waitWorkspaceCond(t, "unkeyed start on missing plan to settle", func() bool {
			code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
			if code != http.StatusOK {
				return false
			}
			var resp struct {
				Todos []assistant.Todo `json:"todos"`
			}
			if json.Unmarshal(body, &resp) != nil || len(resp.Todos) != 1 {
				return false
			}
			if resp.Todos[0].StartError != "" && resp.Todos[0].DoneAt != nil {
				todo = resp.Todos[0]
				return true
			}
			return false
		})
		if todo.StartError == "" || todo.DoneAt == nil {
			t.Fatalf("unkeyed start on missing plan did not settle: %+v", todo)
		}
	})
}

// Real unconfirmed RPC receipts (delivered:"unknown" without context.DeadlineExceeded, or start_outcome_unknown)
// carrying idempotency_recorded:true must keep the saved key across both automatic retries and final failure settlement.
func TestAutoRetryUnconfirmedRPCReceiptKeepsKeyThroughExhaustion(t *testing.T) {
	for _, tc := range []struct {
		name       string
		err        *rpc.Error
		backoff    []time.Duration
		wantStarts int
	}{
		{
			name: "uncoded_delivered_unknown_exhausts_retries",
			err: &rpc.Error{
				Message: "session.start timed out waiting for confirmation",
				Data:    json.RawMessage(`{"idempotency_recorded":true,"delivered":"unknown"}`),
			},
			backoff:    []time.Duration{time.Millisecond, 2 * time.Millisecond},
			wantStarts: 3,
		},
		{
			name: "coded_start_outcome_unknown_direct_settlement",
			err: &rpc.Error{
				Code:    proto.CodeStartOutcomeUnknown,
				Message: "The computer could not confirm the previous Agent start.",
				Data:    json.RawMessage(`{"idempotency_recorded":true}`),
			},
			backoff:    []time.Duration{time.Millisecond},
			wantStarts: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := newAutoRetryStore()
			h := newAutoRetryHub()
			h.onStart = func(_ *autoRetryHub, _ map[string]any) (string, error) {
				return "", tc.err
			}
			s := newAutoRetryService(t, h, st, tc.backoff)
			planID, todo := createAndWaitAutoRetryPlan(t, s, st, "keep unconfirmed key "+tc.name)
			if todo.StartError == "" || todo.DoneAt == nil {
				t.Fatalf("todo = %+v, want failed after exhaustion", todo)
			}
			starts := h.startCalls()
			if len(starts) != tc.wantStarts {
				t.Fatalf("starts = %d, want %d", len(starts), tc.wantStarts)
			}
			firstKey := proto.KeyOfStart(starts[0])
			if firstKey == "" {
				t.Fatalf("first start had no idempotency key: %v", starts[0])
			}
			for i, call := range starts {
				if got := proto.KeyOfStart(call); got != firstKey {
					t.Fatalf("start %d changed unconfirmed key: got %q, want %q", i, got, firstKey)
				}
			}
			if got := planStartAttemptKey(t, st, planID); got != firstKey {
				t.Fatalf("final failure cleared unconfirmed key on plan: got %q, want %q", got, firstKey)
			}
		})
	}
}

// Same-key replay after an unconfirmed outcome must stay bound to the original launcher and attribute any replayed
// failure to that launcher instead of switching to a healthy backup launcher or tainting backup health.
func TestAutoRetrySameKeyReplayStaysBoundToOriginalLauncher(t *testing.T) {
	st := newAutoRetryStore()
	h := newAutoRetryHub()
	unconfirmed := &rpc.Error{
		Message: "session.start timed out waiting for confirmation",
		Data:    json.RawMessage(`{"idempotency_recorded":true,"delivered":"unknown"}`),
	}
	h.onStart = func(_ *autoRetryHub, _ map[string]any) (string, error) {
		return "", unconfirmed
	}
	s := newAutoRetryService(t, h, st, []time.Duration{time.Millisecond, 2 * time.Millisecond})
	enableBackupLauncher(t, s, h)

	planID, todo := createAndWaitAutoRetryPlan(t, s, st, "bind same-key replay to original launcher")
	if todo.StartError == "" {
		t.Fatalf("todo = %+v, want failed after unconfirmed replays exhaust", todo)
	}
	starts := h.startCalls()
	if len(starts) != 3 {
		t.Fatalf("session.start calls = %d, want 3 (all on primary); startError=%q", len(starts), todo.StartError)
	}
	firstKey := proto.KeyOfStart(starts[0])
	for i, call := range starts {
		if call["launcher"] != "first" {
			t.Fatalf("start %d switched launcher to %v on same-key replay, want first", i, call["launcher"])
		}
		if got := proto.KeyOfStart(call); got != firstKey {
			t.Fatalf("start %d changed key from %q to %q", i, firstKey, got)
		}
	}
	if got := planStartAttemptKey(t, st, planID); got != firstKey {
		t.Fatalf("plan lost unconfirmed attempt key: got %q, want %q", got, firstKey)
	}
	if r := healthOf(t, st, "box", "second"); r.State != models.HealthOK || r.Kind != "" || r.Failing() {
		t.Fatalf("same-key replay tainted backup launcher health: %+v", r)
	}
}

// Waiting while the original keyed start is still pending on the node must not consume retry dispatch budget or mark
// the task start-failed when waits exhaust; genuinely failing retries must still settle as failed.
func TestAutoRetryPendingOriginalStartPreservesWaitingAndExhaustedFailuresFail(t *testing.T) {
	t.Run("pending_at_exhaustion_preserves_waiting", func(t *testing.T) {
		st := newAutoRetryStore()
		h := newAutoRetryHub()
		unconfirmed := &rpc.Error{
			Message: "session.start timed out waiting for confirmation",
			Data:    json.RawMessage(`{"idempotency_recorded":true,"delivered":"unknown"}`),
		}
		var statusChecks atomic.Int32
		h.onStart = func(_ *autoRetryHub, _ map[string]any) (string, error) {
			return "", unconfirmed
		}
		h.onStartStatus = func(_ *autoRetryHub, p proto.StartStatusParams) (proto.StartStatus, error) {
			statusChecks.Add(1)
			if p.IdempotencyKey == "" {
				return proto.StartStatus{State: proto.StartStatusUnknown}, nil
			}
			return proto.StartStatus{State: proto.StartStatusPending}, nil
		}
		s := newAutoRetryService(t, h, st, []time.Duration{time.Millisecond, 2 * time.Millisecond})
		title := "preserve waiting while original key is pending"
		planID := startAutoRetryPlan(t, s, title)

		waitWorkspaceCond(t, "pending start parked in waiting queue", func() bool {
			st.plansMu.Lock()
			_, ok := st.plans[planID]
			st.plansMu.Unlock()
			if !ok {
				return false
			}
			snap := planTaskSnapshot(t, st, planID)
			return snap.Queue != nil && snap.Queue.Key == "machine_reconnect"
		})
		starts := h.startCalls()
		if len(starts) != 1 {
			t.Fatalf("session.start calls = %d, want 1 while original key remained pending", len(starts))
		}
		if statusChecks.Load() < 3 {
			t.Fatalf("start.status checks = %d, want >= 3 (during waits and on exhaustion)", statusChecks.Load())
		}
		snap := planTaskSnapshot(t, st, planID)
		if proto.StartIdempotencyKey(snap.StartOpID) != proto.KeyOfStart(starts[0]) || snap.Error != "" {
			t.Fatalf("pending plan state unexpected: %+v", snap)
		}
		todo, ok := todoByID(t, s, snap.TodoID)
		if !ok || todo.StartError != "" || todo.DoneAt != nil || len(todo.Agents) != 0 {
			t.Fatalf("pending start was falsely marked failed: ok=%v todo=%+v", ok, todo)
		}
		if got := stuckRetryCount(t, st, todo.ID); got != 0 {
			t.Fatalf("stuck ledger retry count = %d, want 0 when only waiting on pending start", got)
		}
	})

	t.Run("pending_wait_does_not_consume_retry_budget", func(t *testing.T) {
		st := newAutoRetryStore()
		h := newAutoRetryHub()
		unconfirmed := &rpc.Error{
			Message: "session.start timed out waiting for confirmation",
			Data:    json.RawMessage(`{"idempotency_recorded":true,"delivered":"unknown"}`),
		}
		recorded := recordedTimeoutFailure()
		var startsCount atomic.Int32
		var statusChecks atomic.Int32
		h.onStart = func(_ *autoRetryHub, _ map[string]any) (string, error) {
			switch startsCount.Add(1) {
			case 1:
				return "", unconfirmed
			case 2:
				return "", recorded
			default:
				return "sess-after-pending", nil
			}
		}
		h.onStartStatus = func(_ *autoRetryHub, _ proto.StartStatusParams) (proto.StartStatus, error) {
			if statusChecks.Add(1) == 1 {
				return proto.StartStatus{State: proto.StartStatusPending}, nil
			}
			return proto.StartStatus{State: proto.StartStatusUnknown}, nil
		}
		s := newAutoRetryService(t, h, st, []time.Duration{time.Millisecond, 2 * time.Millisecond})
		_, todo := createAndWaitAutoRetryPlan(t, s, st, "pending wait preserves retry budget")
		if len(todo.Agents) != 1 || todo.StartError != "" {
			t.Fatalf("todo = %+v, want started using full retry budget after pending wait", todo)
		}
		if got := len(h.startCalls()); got != 3 {
			t.Fatalf("session.start calls = %d, want 3 (initial + 2 full retries after 1 pending wait)", got)
		}
		if got := stuckRetryCount(t, st, todo.ID); got != 2 {
			t.Fatalf("stuck ledger retry count = %d, want 2 dispatched retries", got)
		}
	})

	t.Run("all_retries_failing_settles_failed", func(t *testing.T) {
		st := newAutoRetryStore()
		h := newAutoRetryHub()
		recorded := recordedTimeoutFailure()
		h.onStart = func(_ *autoRetryHub, _ map[string]any) (string, error) {
			return "", recorded
		}
		h.onStartStatus = func(_ *autoRetryHub, _ proto.StartStatusParams) (proto.StartStatus, error) {
			return proto.StartStatus{State: proto.StartStatusUnknown}, nil
		}
		s := newAutoRetryService(t, h, st, []time.Duration{time.Millisecond, 2 * time.Millisecond})
		planID, todo := createAndWaitAutoRetryPlan(t, s, st, "all retries fail settles failed")
		if todo.StartError == "" || todo.DoneAt == nil {
			t.Fatalf("todo = %+v, want settled failed", todo)
		}
		if got := len(h.startCalls()); got != 3 {
			t.Fatalf("session.start calls = %d, want 3", got)
		}
		if got := stuckRetryCount(t, st, todo.ID); got != 2 {
			t.Fatalf("stuck ledger retry count = %d, want 2", got)
		}
		waitWorkspaceCond(t, "definite final failure clears key on plan", func() bool {
			return planStartAttemptKey(t, st, planID) == ""
		})
	})
}

// After a recorded failure is cleared, the automatic retry switches to a healthy backup launcher with a fresh key,
// and the primary's old error is not counted against the backup's health.
func TestAutoRetryRecordedFailureSwitchesToBackupWithFreshKey(t *testing.T) {
	st := newAutoRetryStore()
	h := newAutoRetryHub()
	recorded := recordedTimeoutFailure()
	seen := map[proto.StartIdempotencyKey]*rpc.Error{}
	var seenMu sync.Mutex
	h.onStart = func(_ *autoRetryHub, m map[string]any) (string, error) {
		key := proto.KeyOfStart(m)
		seenMu.Lock()
		defer seenMu.Unlock()
		if prev, ok := seen[key]; ok {
			return "", prev // simulate node replaying the recorded error for the same key
		}
		if len(seen) == 0 {
			seen[key] = recorded
			return "", recorded
		}
		return "sess-backup", nil
	}
	s := newAutoRetryService(t, h, st, []time.Duration{time.Millisecond, 2 * time.Millisecond})
	for _, name := range []string{"first", "second"} {
		requireCleanupHTTP(t, s, http.MethodPut, "/api/v1/execution/discovered", map[string]any{
			"machine": "box", "source": "zshrc", "launcher": name, "enabled": true,
		})
	}
	requireCleanupHTTP(t, s, http.MethodPost, "/api/v1/launchers/health/check", map[string]any{
		"machine": "box", "launcher": "second",
	})
	h.mu.Lock()
	h.checks["box/first"] = proto.LauncherCheck{Error: "request timed out after 90s"}
	h.mu.Unlock()
	_, todo := createAndWaitAutoRetryPlan(t, s, st, "switch to healthy backup with fresh key")
	if len(todo.Agents) != 1 || todo.StartError != "" {
		t.Fatalf("todo = %+v, want started on backup launcher", todo)
	}
	starts := h.startCalls()
	if len(starts) != 2 {
		t.Fatalf("session.start calls = %d, want 2 (primary, backup)", len(starts))
	}
	if starts[0]["launcher"] != "first" || starts[1]["launcher"] != "second" {
		t.Fatalf("launchers = %v then %v, want first then second", starts[0]["launcher"], starts[1]["launcher"])
	}
	firstKey, secondKey := proto.KeyOfStart(starts[0]), proto.KeyOfStart(starts[1])
	if firstKey == "" || secondKey == "" || firstKey == secondKey {
		t.Fatalf("keys = %q then %q, want a fresh key for the backup", firstKey, secondKey)
	}
	if r := healthOf(t, st, "box", "first"); r.State != models.HealthFailing || r.Kind != models.ErrKindTimeout {
		t.Fatalf("primary health = %+v, want failing timeout", r)
	}
	if r := healthOf(t, st, "box", "second"); r.State != models.HealthOK || r.Kind != "" || r.Failing() {
		t.Fatalf("primary's old error tainted backup launcher health: %+v", r)
	}
}

// Reconnect replays and coded unconfirmed receipts must reconcile keyed start.status before failing the to-do so a
// start the node confirms is still pending stays waiting instead of flipping to start-failed.
func TestReconnectReplayAndCodedUnconfirmedReceiptReconcilePendingStart(t *testing.T) {
	t.Run("reconnect_replay_still_pending_preserves_waiting", func(t *testing.T) {
		st := newAutoRetryStore()
		h := newAutoRetryHub()
		unconfirmed := &rpc.Error{
			Message: "session.start timed out waiting for confirmation",
			Data:    json.RawMessage(`{"idempotency_recorded":true,"delivered":"unknown"}`),
		}
		var starts atomic.Int32
		h.onStart = func(_ *autoRetryHub, _ map[string]any) (string, error) {
			starts.Add(1)
			return "", unconfirmed
		}
		h.onStartStatus = func(_ *autoRetryHub, p proto.StartStatusParams) (proto.StartStatus, error) {
			if p.IdempotencyKey == "" {
				return proto.StartStatus{State: proto.StartStatusUnknown}, nil
			}
			return proto.StartStatus{State: proto.StartStatusPending}, nil
		}
		s := newAutoRetryService(t, h, st, []time.Duration{time.Millisecond})
		planID := startAutoRetryPlan(t, s, "reconnect replay pending stays open")
		waitWorkspaceCond(t, "initial pending start parked", func() bool {
			st.plansMu.Lock()
			_, ok := st.plans[planID]
			st.plansMu.Unlock()
			if !ok {
				return false
			}
			snap := planTaskSnapshot(t, st, planID)
			return snap.Queue != nil && snap.Queue.Key == "machine_reconnect" && !snap.Queue.Claimed
		})
		// Trigger reconnect re-dispatch while the node still reports pending.
		s.NodeConnected(t.Context(), "box")
		waitWorkspaceCond(t, "reconnect replay attempted", func() bool {
			return starts.Load() >= 2
		})
		waitWorkspaceCond(t, "reconnect replay settled back to waiting or failed", func() bool {
			snap := planTaskSnapshot(t, st, planID)
			td, ok := todoByID(t, s, snap.TodoID)
			if !ok {
				return false
			}
			return td.StartError != "" || (snap.Queue != nil && snap.Queue.Key == "machine_reconnect" && !snap.Queue.Claimed)
		})
		snap := planTaskSnapshot(t, st, planID)
		todo, ok := todoByID(t, s, snap.TodoID)
		if !ok || todo.StartError != "" || todo.DoneAt != nil {
			t.Fatalf("reconnect replay marked pending start failed: ok=%v todo=%+v snap=%+v", ok, todo, snap)
		}
		if snap.Queue == nil || snap.Queue.Key != "machine_reconnect" || snap.Queue.Claimed {
			t.Fatalf("expected reconnect waiting queue retained after pending replay, got %+v", snap)
		}
	})

	t.Run("coded_unconfirmed_receipt_reconciles_pending_start", func(t *testing.T) {
		st := newAutoRetryStore()
		h := newAutoRetryHub()
		coded := &rpc.Error{
			Code:    proto.CodeStartOutcomeUnknown,
			Message: "The computer could not confirm the previous Agent start.",
			Data:    json.RawMessage(`{"idempotency_recorded":true}`),
		}
		h.onStart = func(_ *autoRetryHub, _ map[string]any) (string, error) {
			return "", coded
		}
		h.onStartStatus = func(_ *autoRetryHub, p proto.StartStatusParams) (proto.StartStatus, error) {
			if p.IdempotencyKey == "" {
				return proto.StartStatus{State: proto.StartStatusUnknown}, nil
			}
			return proto.StartStatus{State: proto.StartStatusPending}, nil
		}
		s := newAutoRetryService(t, h, st, []time.Duration{time.Millisecond})
		planID := startAutoRetryPlan(t, s, "coded unconfirmed receipt pending")
		waitWorkspaceCond(t, "coded unconfirmed receipt settled", func() bool {
			st.plansMu.Lock()
			_, ok := st.plans[planID]
			st.plansMu.Unlock()
			if !ok {
				return false
			}
			snap := planTaskSnapshot(t, st, planID)
			if snap.TodoID == "" {
				return false
			}
			td, ok := todoByID(t, s, snap.TodoID)
			return ok && (td.StartError != "" || (snap.Queue != nil && snap.Queue.Key == "machine_reconnect"))
		})
		snap := planTaskSnapshot(t, st, planID)
		todo, ok := todoByID(t, s, snap.TodoID)
		if !ok || todo.StartError != "" || todo.DoneAt != nil {
			t.Fatalf("coded unconfirmed receipt marked pending start failed: ok=%v todo=%+v snap=%+v", ok, todo, snap)
		}
		if snap.Queue == nil || snap.Queue.Key != "machine_reconnect" {
			t.Fatalf("expected pending coded start parked in machine_reconnect, got %+v", snap)
		}
	})
}

// Legacy persisted start attempts that lack Launcher must recover a verifiable launcher when present, or query only
// the receipt when none can be verified, never dispatching or attributing failure to a newly configured default.
func TestLegacyAttemptWithoutLauncherDoesNotGuessNewDefault(t *testing.T) {
	setupLegacyQueuedAttempt := func(t *testing.T, withResolved bool) (*autoRetryStore, *autoRetryHub, *assistant.Service, string, proto.StartIdempotencyKey) {
		t.Helper()
		st := newAutoRetryStore()
		h := newAutoRetryHub()
		s := newAutoRetryService(t, h, st, []time.Duration{time.Millisecond})
		enableBackupLauncher(t, s, h)
		// Default launcher has moved to "second" while the legacy attempt ran earlier without saving Launcher.
		if err := st.PutSetting(t.Context(), models.ModelRecordKey("agent.new"), models.ModelRecord{
			Binding: w.ModelBinding{Provider: "launcher.second", Model: "model-one", Effort: "high"},
		}); err != nil {
			t.Fatal(err)
		}
		// Park an initial attempt, then rewrite its persisted task to simulate an older server's attempt without Launcher.
		var parked atomic.Bool
		h.onStart = func(_ *autoRetryHub, _ map[string]any) (string, error) {
			if parked.CompareAndSwap(false, true) {
				return "", rpc.ErrClosed
			}
			return "", &rpc.Error{Message: "unexpected start replay", Data: json.RawMessage(`{"idempotency_recorded":true}`)}
		}
		planID := startAutoRetryPlan(t, s, "legacy attempt missing launcher")
		waitWorkspaceCond(t, "initial attempt parked for reconnect", func() bool {
			st.plansMu.Lock()
			_, ok := st.plans[planID]
			st.plansMu.Unlock()
			if !ok {
				return false
			}
			snap := planTaskSnapshot(t, st, planID)
			return snap.Queue != nil && snap.Queue.Key == "machine_reconnect" && !snap.Queue.Claimed
		})
		key := planStartAttemptKey(t, st, planID)
		st.plansMu.Lock()
		row := st.plans[planID]
		var tasks []map[string]any
		if err := json.Unmarshal(row.Tasks, &tasks); err != nil {
			st.plansMu.Unlock()
			t.Fatal(err)
		}
		if sa, ok := tasks[0]["start_attempt"].(map[string]any); ok {
			delete(sa, "launcher")
		}
		delete(tasks[0], "launcher")
		delete(tasks[0], "dispatch")
		if withResolved {
			tasks[0]["resolved"] = map[string]any{"legacy_launcher": "first", "runtime": "claude", "model": "model-one"}
		} else {
			delete(tasks[0], "resolved")
		}
		raw, err := json.Marshal(tasks)
		if err != nil {
			st.plansMu.Unlock()
			t.Fatal(err)
		}
		row.Tasks = raw
		st.plans[planID] = row
		st.plansMu.Unlock()
		h.resumeFakeHub.mu.Lock()
		h.resumeFakeHub.starts = nil
		h.resumeFakeHub.mu.Unlock()
		return st, h, s, planID, key
	}

	t.Run("unverifiable_launcher_queries_receipt_without_guessing_new_default", func(t *testing.T) {
		st, h, s, planID, key := setupLegacyQueuedAttempt(t, false)
		var statusQueries atomic.Int32
		h.onStartStatus = func(_ *autoRetryHub, p proto.StartStatusParams) (proto.StartStatus, error) {
			if p.IdempotencyKey == key {
				statusQueries.Add(1)
			}
			return proto.StartStatus{State: proto.StartStatusUnknown}, nil
		}
		s.NodeConnected(t.Context(), "box")
		waitWorkspaceCond(t, "legacy attempt settled", func() bool {
			snap := planTaskSnapshot(t, st, planID)
			td, ok := todoByID(t, s, snap.TodoID)
			return ok && td.StartError != ""
		})
		if got := h.startCalls(); len(got) != 0 {
			t.Fatalf("legacy attempt without verifiable launcher dispatched session.start to guessed candidate: %+v", got)
		}
		if statusQueries.Load() == 0 {
			t.Fatalf("expected receipt-only start.status query for legacy key %q", key)
		}
		if got := planStartAttemptKey(t, st, planID); got != key {
			t.Fatalf("legacy key cleared: got %q, want %q", got, key)
		}
		if r := healthOf(t, st, "box", "second"); r.State != models.HealthOK || r.Kind != "" || r.Failing() {
			t.Fatalf("legacy attempt tainted new default launcher health: %+v", r)
		}
	})

	t.Run("unverifiable_launcher_adopts_started_receipt", func(t *testing.T) {
		st, h, s, planID, key := setupLegacyQueuedAttempt(t, false)
		h.onStartStatus = func(_ *autoRetryHub, p proto.StartStatusParams) (proto.StartStatus, error) {
			if p.IdempotencyKey == key {
				return proto.StartStatus{State: proto.StartStatusStarted, SessionID: "sess-legacy-ok"}, nil
			}
			return proto.StartStatus{State: proto.StartStatusUnknown}, nil
		}
		s.NodeConnected(t.Context(), "box")
		waitWorkspaceCond(t, "legacy started receipt adopted", func() bool {
			snap := planTaskSnapshot(t, st, planID)
			td, ok := todoByID(t, s, snap.TodoID)
			return ok && len(td.Agents) == 1
		})
		if got := h.startCalls(); len(got) != 0 {
			t.Fatalf("expected receipt adoption without session.start replay, got %d calls", len(got))
		}
	})

	t.Run("verifiable_resolved_launcher_replays_original", func(t *testing.T) {
		st, h, s, planID, key := setupLegacyQueuedAttempt(t, true)
		h.onStart = func(_ *autoRetryHub, _ map[string]any) (string, error) {
			return "sess-recovered-first", nil
		}
		s.NodeConnected(t.Context(), "box")
		waitWorkspaceCond(t, "legacy attempt with resolved launcher adopted", func() bool {
			snap := planTaskSnapshot(t, st, planID)
			td, ok := todoByID(t, s, snap.TodoID)
			return ok && len(td.Agents) == 1
		})
		starts := h.startCalls()
		if len(starts) != 1 || starts[0]["launcher"] != "first" || proto.KeyOfStart(starts[0]) != key {
			t.Fatalf("expected replay on recovered launcher first with key %q, got %+v", key, starts)
		}
	})
}

// Even if a newer attempt key is written right after an unlocked pre-check reads the old key, atomic failure
// settlement must detect the supersession and leave the to-do and newer plan attempt untouched.
func TestStartFailureSettlementRejectsKeySwapAfterPrecheck(t *testing.T) {
	st := newAutoRetryStore()
	h := newAutoRetryHub()
	newerKey := proto.NewStartIdempotencyKey(time.Now().Add(time.Minute))
	var oldKey atomic.Value
	var postStartReads atomic.Int32
	var swapped atomic.Bool
	st.onGetPlan = func(id string) {
		k, _ := oldKey.Load().(string)
		if k == "" {
			return
		}
		// Swap to newerKey right after the early pre-check reads the old key (simulating a TOCTOU race before fail).
		if postStartReads.Add(1) == 1 && swapped.CompareAndSwap(false, true) {
			st.plansMu.Lock()
			if row, ok := st.plans[id]; ok && strings.Contains(string(row.Tasks), k) {
				row.Tasks = json.RawMessage(strings.ReplaceAll(string(row.Tasks), k, string(newerKey)))
				st.plans[id] = row
			}
			st.plansMu.Unlock()
		}
	}
	h.onStart = func(_ *autoRetryHub, m map[string]any) (string, error) {
		oldKey.Store(string(proto.KeyOfStart(m)))
		return "", &rpc.Error{Code: "permission_denied", Message: "denied", Data: json.RawMessage(`{"idempotency_recorded":true}`)}
	}
	s := newAutoRetryService(t, h, st, []time.Duration{})
	planID := startAutoRetryPlan(t, s, "atomic settlement rejects key swap")
	waitWorkspaceCond(t, "key swap after precheck observed", swapped.Load)
	s.Close()

	snap := planTaskSnapshot(t, st, planID)
	if proto.StartIdempotencyKey(snap.StartOpID) != newerKey || snap.Error != "" {
		t.Fatalf("raced settlement corrupted plan: %+v", snap)
	}
	todo, ok := todoByID(t, s, snap.TodoID)
	if !ok || todo.StartError != "" || todo.DoneAt != nil {
		t.Fatalf("raced settlement failed todo after key swap: ok=%v todo=%+v", ok, todo)
	}
}

// When clearing the old recorded key succeeds but saving the new attempt key fails before any retry RPC is sent,
// no retry must be counted in the stuck ledger.
func TestAutoRetryNewAttemptSaveFailureDoesNotIncrementRetryCount(t *testing.T) {
	st := newAutoRetryStore()
	h := newAutoRetryHub()
	recorded := recordedTimeoutFailure()
	var startSeen atomic.Bool
	var clearDone atomic.Bool
	st.onUpdate = func(store *autoRetryStore, _ string, _, _ string, tasks json.RawMessage) {
		if !startSeen.Load() {
			return
		}
		if clearDone.Load() {
			store.failUpdate.Store(true)
			return
		}
		// Allow the first post-start clear (clearRecordedStartAttempt) to succeed; fail the next save
		// (ensureStartAttempt saving the new key).
		if !strings.Contains(string(tasks), `"start_attempt"`) {
			clearDone.Store(true)
		}
	}
	h.onStart = func(_ *autoRetryHub, _ map[string]any) (string, error) {
		startSeen.Store(true)
		return "", recorded
	}
	s := newAutoRetryService(t, h, st, []time.Duration{time.Millisecond, 2 * time.Millisecond})
	_, todo := createAndWaitAutoRetryPlan(t, s, st, "new key save failure zero retries")
	if todo.StartError == "" || todo.DoneAt == nil {
		t.Fatalf("todo = %+v, want failed after new key save error", todo)
	}
	if !clearDone.Load() {
		t.Fatal("expected clearRecordedStartAttempt to succeed before failing new key save")
	}
	if got := len(h.startCalls()); got != 1 {
		t.Fatalf("session.start calls = %d, want 1 (zero retries dispatched after new key save failed)", got)
	}
	if got := stuckRetryCount(t, st, todo.ID); got != 0 {
		t.Fatalf("stuck ledger retry count = %d, want 0 when new key save failed before dispatch", got)
	}
}

// A stale started receipt from an attempt key that has already been superseded (same run) must not link the old
// session, clear the newer attempt key, or clear the newer attempt's queue.
func TestStaleSuccessReceiptAfterKeySwapKeepsNewAttemptAndQueue(t *testing.T) {
	t.Run("reconcile_started_receipt_after_key_swap", func(t *testing.T) {
		st := newAutoRetryStore()
		h := newAutoRetryHub()
		newerKey := proto.NewStartIdempotencyKey(time.Now().Add(time.Minute))
		unconfirmed := &rpc.Error{
			Message: "session.start timed out waiting for confirmation",
			Data:    json.RawMessage(`{"idempotency_recorded":true,"delivered":"unknown"}`),
		}
		var planIDVal atomic.Value
		var swapped atomic.Bool
		h.onStart = func(_ *autoRetryHub, _ map[string]any) (string, error) {
			return "", unconfirmed
		}
		h.onStartStatus = func(_ *autoRetryHub, sp proto.StartStatusParams) (proto.StartStatus, error) {
			if swapped.CompareAndSwap(false, true) {
				pid, _ := planIDVal.Load().(string)
				st.plansMu.Lock()
				if row, ok := st.plans[pid]; ok {
					var raw []map[string]any
					if err := json.Unmarshal(row.Tasks, &raw); err == nil && len(raw) > 0 {
						raw[0]["start_op_id"] = string(newerKey)
						raw[0]["start_attempt"] = map[string]any{
							"idempotency_key": string(newerKey),
							"machine_id":      "box",
							"launcher":        "first",
							"since":           time.Now().UTC(),
						}
						raw[0]["queue"] = map[string]any{
							"key":       "machine_reconnect",
							"reason":    "waiting for newer attempt",
							"queued_at": time.Now().UTC(),
							"next_at":   time.Now().UTC().Add(time.Minute),
						}
						if updated, err := json.Marshal(raw); err == nil {
							row.Tasks = updated
							st.plans[pid] = row
						}
					}
				}
				st.plansMu.Unlock()
			}
			return proto.StartStatus{State: proto.StartStatusStarted, SessionID: "sess-stale-a"}, nil
		}
		s := newAutoRetryService(t, h, st, []time.Duration{})
		out, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
			"title":     "stale started receipt keeps newer key",
			"role":      "worker",
			"machine":   "box",
			"cwd":       "/Users/me/code/app",
			"why":       "the repository is on box",
			"prompt":    "Run the task.",
			"done_when": []string{"Task finishes"},
		}}})
		planID := cleanupPlanID.FindString(out)
		if err != nil || planID == "" {
			t.Fatalf("task_plan failed: err=%v out=%s", err, out)
		}
		planIDVal.Store(planID)
		if code, body := resumeHTTPJSON(t, s, http.MethodPost, taskPlansPath+planID+"/start", map[string]any{}); code != http.StatusOK {
			t.Fatalf("start plan %s: status=%d body=%s", planID, code, body)
		}
		waitWorkspaceCond(t, "stale start.status swap ran", swapped.Load)
		s.Close()

		snap := planTaskSnapshot(t, st, planID)
		if proto.StartIdempotencyKey(snap.StartOpID) != newerKey {
			t.Fatalf("stale started receipt cleared/overwrote newer key: got %q, want %q", snap.StartOpID, newerKey)
		}
		if snap.Queue == nil || snap.Queue.Key != "machine_reconnect" {
			t.Fatalf("stale started receipt cleared/mutated newer queue: %+v", snap.Queue)
		}
		todo, ok := todoByID(t, s, snap.TodoID)
		if !ok || len(todo.Agents) != 0 || todo.StartError != "" || todo.DoneAt != nil {
			t.Fatalf("stale started receipt mutated todo: ok=%v todo=%+v", ok, todo)
		}
	})

	t.Run("direct_start_success_after_precheck_key_swap", func(t *testing.T) {
		st := newAutoRetryStore()
		h := newAutoRetryHub()
		newerKey := proto.NewStartIdempotencyKey(time.Now().Add(time.Minute))
		var oldKey atomic.Value
		var postStartReads atomic.Int32
		var swapped atomic.Bool
		st.onGetPlan = func(id string) {
			k, _ := oldKey.Load().(string)
			if k == "" {
				return
			}
			// Swap to newerKey right after the early pre-check reads the old key before linkPlanAgent runs.
			if postStartReads.Add(1) == 1 && swapped.CompareAndSwap(false, true) {
				st.plansMu.Lock()
				if row, ok := st.plans[id]; ok {
					var raw []map[string]any
					if err := json.Unmarshal(row.Tasks, &raw); err == nil && len(raw) > 0 {
						raw[0]["start_op_id"] = string(newerKey)
						raw[0]["start_attempt"] = map[string]any{
							"idempotency_key": string(newerKey),
							"machine_id":      "box",
							"launcher":        "first",
							"since":           time.Now().UTC(),
						}
						raw[0]["queue"] = map[string]any{
							"key":       "machine_reconnect",
							"reason":    "waiting for newer attempt",
							"queued_at": time.Now().UTC(),
							"next_at":   time.Now().UTC().Add(time.Minute),
						}
						if updated, err := json.Marshal(raw); err == nil {
							row.Tasks = updated
							st.plans[id] = row
						}
					}
				}
				st.plansMu.Unlock()
			}
		}
		h.onStart = func(_ *autoRetryHub, m map[string]any) (string, error) {
			oldKey.Store(string(proto.KeyOfStart(m)))
			return "sess-stale-direct", nil
		}
		s := newAutoRetryService(t, h, st, []time.Duration{})
		planID := startAutoRetryPlan(t, s, "atomic link rejects post-precheck key swap")
		waitWorkspaceCond(t, "post-precheck key swap observed", swapped.Load)
		s.Close()

		snap := planTaskSnapshot(t, st, planID)
		if proto.StartIdempotencyKey(snap.StartOpID) != newerKey {
			t.Fatalf("raced success cleared/overwrote newer key: got %q, want %q", snap.StartOpID, newerKey)
		}
		if snap.Queue == nil || snap.Queue.Key != "machine_reconnect" {
			t.Fatalf("raced success cleared/mutated newer queue: %+v", snap.Queue)
		}
		todo, ok := todoByID(t, s, snap.TodoID)
		if !ok || len(todo.Agents) != 0 || todo.StartError != "" || todo.DoneAt != nil {
			t.Fatalf("raced success linked stale session or mutated todo: ok=%v todo=%+v", ok, todo)
		}
	})
}

// When an automatic retry is refused during s.call's pre-dispatch LauncherScopeErr check (rpc.ErrNotSent) with zero
// additional DeviceCall invocations, the retry counter in the stuck ledger must not increment.
func TestAutoRetryLauncherScopePrecheckNotSentDoesNotIncrementRetryCount(t *testing.T) {
	st := newAutoRetryStore()
	h := newAutoRetryHub()
	recorded := recordedTimeoutFailure()
	var calls atomic.Int32
	var cleared atomic.Bool
	var scopeRestricted atomic.Bool
	var svc *assistant.Service
	st.onUpdate = func(store *autoRetryStore, _ string, _, _ string, tasks json.RawMessage) {
		if calls.Load() == 0 {
			return
		}
		if !cleared.Load() {
			if !strings.Contains(string(tasks), `"start_attempt"`) {
				cleared.Store(true)
			}
			return
		}
		// Restrict launcher scope right after ensureStartAttempt saves the retry's new key
		// (immediately before callNode -> s.call), so s.call rejects at LauncherScopeErr before callDevice.
		if strings.Contains(string(tasks), `"start_attempt"`) && scopeRestricted.CompareAndSwap(false, true) {
			if err := store.PutSetting(context.Background(), models.LaunchersManagedKey, []models.StoredLauncher{
				{ManagedLauncher: proto.ManagedLauncher{Name: "first"}, Share: models.ShareNone},
			}); err != nil {
				t.Errorf("PutSetting managed launchers: %v", err)
			}
			// Invalidate the managed-launcher cache through the existing model-config write path.
			req := httptest.NewRequest(http.MethodPut, "/api/v1/model-config/purposes/agent.new", strings.NewReader(`{"revision":0}`))
			req.Header.Set(w.RoleHeader, "full")
			rec := httptest.NewRecorder()
			svc.ServeHTTP(rec, req)
			if rec.Code == http.StatusInternalServerError {
				t.Errorf("PUT model-config = %d %s", rec.Code, rec.Body.String())
			}
		}
	}
	h.onStart = func(_ *autoRetryHub, _ map[string]any) (string, error) {
		if calls.Add(1) == 1 {
			return "", recorded
		}
		return "unexpected-second-call", nil
	}
	svc = newAutoRetryService(t, h, st, []time.Duration{time.Millisecond, 2 * time.Millisecond})
	_, todo := createAndWaitAutoRetryPlan(t, svc, st, "launcher scope precheck not sent zero retries")
	if !scopeRestricted.Load() {
		t.Fatal("expected managed launcher scope restriction to trigger after new attempt save")
	}
	if todo.StartError == "" || todo.DoneAt == nil {
		t.Fatalf("todo = %+v, want failed after scope refusal", todo)
	}
	if got := len(h.startCalls()); got != 1 {
		t.Fatalf("session.start DeviceCalls = %d, want 1 (retry rejected before callDevice)", got)
	}
	if got := stuckRetryCount(t, st, todo.ID); got != 0 {
		t.Fatalf("stuck ledger retry count = %d, want 0 when retry was NotSent at precheck", got)
	}
}

// Two tasks in the same plan sharing one workspace must not deadlock when the first task fails and synchronously
// drains the second task waiting on that workspace.
func TestSamePlanWorkspaceWaiterDrainsWithoutDeadlockOnTaskFailure(t *testing.T) {
	st := newAutoRetryStore()
	h := newAutoRetryHub()
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var firstOnce sync.Once
	var secondStarted atomic.Bool
	h.onStart = func(_ *autoRetryHub, m map[string]any) (string, error) {
		prompt, _ := m["prompt"].(string)
		if strings.Contains(prompt, "Run task A.") {
			firstOnce.Do(func() { close(firstStarted) })
			<-releaseFirst
			return "", &rpc.Error{Code: "permission_denied", Message: "denied", Data: json.RawMessage(`{"idempotency_recorded":true}`)}
		}
		secondStarted.Store(true)
		return "sess-task-b", nil
	}
	s := newAutoRetryService(t, h, st, []time.Duration{})
	out, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{
		{
			"title":     "same-plan task-a",
			"role":      "worker",
			"machine":   "box",
			"cwd":       "/Users/me/code/shared-app",
			"workspace": map[string]any{"existing": "/Users/me/code/shared-app", "queue": true},
			"why":       "the repository is on box",
			"prompt":    "Run task A.",
			"done_when": []string{"Task A finishes"},
		},
		{
			"title":     "same-plan task-b",
			"role":      "worker",
			"machine":   "box",
			"cwd":       "/Users/me/code/shared-app",
			"workspace": map[string]any{"existing": "/Users/me/code/shared-app", "queue": true},
			"why":       "the repository is on box",
			"prompt":    "Run task B.",
			"done_when": []string{"Task B finishes"},
		},
	}})
	planID := cleanupPlanID.FindString(out)
	if err != nil || planID == "" {
		t.Fatalf("task_plan failed: err=%v out=%s", err, out)
	}
	if code, body := resumeHTTPJSON(t, s, http.MethodPost, taskPlansPath+planID+"/start", map[string]any{}); code != http.StatusOK {
		t.Fatalf("start plan %s: status=%d body=%s", planID, code, body)
	}
	select {
	case <-firstStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for task A to reach session.start")
	}
	// Wait until task B is parked in the workspace queue on the same plan.
	waitWorkspaceCond(t, "task B parked in workspace queue", func() bool {
		st.plansMu.Lock()
		row := st.plans[planID]
		st.plansMu.Unlock()
		var tasks []planTaskState
		if err := json.Unmarshal(row.Tasks, &tasks); err != nil || len(tasks) < 2 {
			return false
		}
		return tasks[1].Queue != nil && tasks[1].Queue.Key == "workspace_occupied"
	})
	// Fail task A: draining task B on the same plan must not deadlock on planEdits.
	close(releaseFirst)
	waitWorkspaceCond(t, "task A failed and task B drained to started", func() bool {
		st.plansMu.Lock()
		row := st.plans[planID]
		st.plansMu.Unlock()
		var tasks []planTaskState
		if err := json.Unmarshal(row.Tasks, &tasks); err != nil || len(tasks) < 2 {
			return false
		}
		tdA, okA := todoByID(t, s, tasks[0].TodoID)
		tdB, okB := todoByID(t, s, tasks[1].TodoID)
		return okA && tdA.StartError != "" && tdA.DoneAt != nil && okB && len(tdB.Agents) == 1 && secondStarted.Load()
	})
}

// After an unconfirmed timeout marks the original launcher unhealthy, same-key replay must preserve timeout
// health deferral for the bound pair (without switching launchers) and reconcile the existing key if pre-dispatch
// resolution fails while the original start is still pending or already started.
func TestSameKeyReplayWithUnhealthyOriginalLauncherReconcilesInsteadOfFailing(t *testing.T) {
	st := newAutoRetryStore()
	h := newAutoRetryHub()
	var starts atomic.Int32
	var statusChecks atomic.Int32
	h.onStart = func(_ *autoRetryHub, m map[string]any) (string, error) {
		if starts.Add(1) == 1 {
			return "", context.DeadlineExceeded
		}
		return "sess-replayed-first", nil
	}
	h.onStartStatus = func(_ *autoRetryHub, _ proto.StartStatusParams) (proto.StartStatus, error) {
		if statusChecks.Add(1) == 1 {
			return proto.StartStatus{State: proto.StartStatusUnknown}, nil
		}
		return proto.StartStatus{State: proto.StartStatusPending}, nil
	}
	s := newAutoRetryService(t, h, st, []time.Duration{time.Millisecond, 2 * time.Millisecond})
	enableBackupLauncher(t, s, h)
	_, todo := createAndWaitAutoRetryPlan(t, s, st, "same-key replay defers timeout health on bound launcher")
	if len(todo.Agents) != 1 || todo.StartError != "" {
		t.Fatalf("todo = %+v, want started on bound launcher first after timeout deferral", todo)
	}
	calls := h.startCalls()
	if len(calls) != 2 {
		t.Fatalf("session.start calls = %d, want 2", len(calls))
	}
	if calls[0]["launcher"] != "first" || calls[1]["launcher"] != "first" {
		t.Fatalf("launchers = %v then %v, want bound launcher first on both attempts", calls[0]["launcher"], calls[1]["launcher"])
	}
	if proto.KeyOfStart(calls[0]) != proto.KeyOfStart(calls[1]) {
		t.Fatalf("keys changed across unconfirmed replay: %q vs %q", proto.KeyOfStart(calls[0]), proto.KeyOfStart(calls[1]))
	}
}

// A stale pending receipt whose attempt key was superseded (during start.status or right before parking)
// must never write its reconnect wait queue onto the newer attempt.
func TestStalePendingReceiptAfterKeySwapDoesNotParkReconnectOnNewAttempt(t *testing.T) {
	swapPlanKey := func(st *autoRetryStore, planID string, newerKey proto.StartIdempotencyKey) {
		st.plansMu.Lock()
		defer st.plansMu.Unlock()
		if row, ok := st.plans[planID]; ok {
			var raw []map[string]any
			if err := json.Unmarshal(row.Tasks, &raw); err == nil && len(raw) > 0 {
				raw[0]["start_op_id"] = string(newerKey)
				raw[0]["start_attempt"] = map[string]any{
					"idempotency_key": string(newerKey),
					"machine_id":      "box",
					"launcher":        "first",
					"since":           time.Now().UTC(),
				}
				if updated, err := json.Marshal(raw); err == nil {
					row.Tasks = updated
					st.plans[planID] = row
				}
			}
		}
	}

	t.Run("stale_pending_during_status_query_does_not_park_new_attempt", func(t *testing.T) {
		st := newAutoRetryStore()
		h := newAutoRetryHub()
		newerKey := proto.NewStartIdempotencyKey(time.Now().Add(time.Minute))
		unconfirmed := &rpc.Error{
			Message: "session.start timed out waiting for confirmation",
			Data:    json.RawMessage(`{"idempotency_recorded":true,"delivered":"unknown"}`),
		}
		var planIDVal atomic.Value
		var swapped atomic.Bool
		h.onStart = func(_ *autoRetryHub, _ map[string]any) (string, error) {
			return "", unconfirmed
		}
		h.onStartStatus = func(_ *autoRetryHub, _ proto.StartStatusParams) (proto.StartStatus, error) {
			if swapped.CompareAndSwap(false, true) {
				pid, _ := planIDVal.Load().(string)
				swapPlanKey(st, pid, newerKey)
			}
			return proto.StartStatus{State: proto.StartStatusPending}, nil
		}
		s := newAutoRetryService(t, h, st, []time.Duration{})
		out, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
			"title":     "stale pending during status query",
			"role":      "worker",
			"machine":   "box",
			"cwd":       "/Users/me/code/app",
			"why":       "the repository is on box",
			"prompt":    "Run the task.",
			"done_when": []string{"Task finishes"},
		}}})
		planID := cleanupPlanID.FindString(out)
		if err != nil || planID == "" {
			t.Fatalf("task_plan failed: err=%v out=%s", err, out)
		}
		planIDVal.Store(planID)
		if code, body := resumeHTTPJSON(t, s, http.MethodPost, taskPlansPath+planID+"/start", map[string]any{}); code != http.StatusOK {
			t.Fatalf("start plan %s: status=%d body=%s", planID, code, body)
		}
		waitWorkspaceCond(t, "stale pending status swap observed", swapped.Load)
		s.Close()

		snap := planTaskSnapshot(t, st, planID)
		if proto.StartIdempotencyKey(snap.StartOpID) != newerKey {
			t.Fatalf("plan key = %q, want %q", snap.StartOpID, newerKey)
		}
		if snap.Queue != nil {
			t.Fatalf("stale pending receipt parked reconnect queue onto newer attempt: %+v", snap.Queue)
		}
		todo, ok := todoByID(t, s, snap.TodoID)
		if !ok || todo.StartError != "" || todo.DoneAt != nil {
			t.Fatalf("stale pending receipt mutated todo: ok=%v todo=%+v", ok, todo)
		}
	})

	t.Run("stale_pending_key_swap_after_status_query_before_park_rejected", func(t *testing.T) {
		st := newAutoRetryStore()
		h := newAutoRetryHub()
		newerKey := proto.NewStartIdempotencyKey(time.Now().Add(time.Minute))
		unconfirmed := &rpc.Error{
			Message: "session.start timed out waiting for confirmation",
			Data:    json.RawMessage(`{"idempotency_recorded":true,"delivered":"unknown"}`),
		}
		var statusReturned atomic.Bool
		var postStatusReads atomic.Int32
		var swapped atomic.Bool
		st.onGetPlan = func(id string) {
			if !statusReturned.Load() {
				return
			}
			// Let ReconcileKeyedAttempt's post-query check pass (read #1), then swap before parkReconnectStart's replaceTaskQueue.
			if postStatusReads.Add(1) == 1 && swapped.CompareAndSwap(false, true) {
				swapPlanKey(st, id, newerKey)
			}
		}
		h.onStart = func(_ *autoRetryHub, _ map[string]any) (string, error) {
			return "", unconfirmed
		}
		h.onStartStatus = func(_ *autoRetryHub, _ proto.StartStatusParams) (proto.StartStatus, error) {
			statusReturned.Store(true)
			return proto.StartStatus{State: proto.StartStatusPending}, nil
		}
		s := newAutoRetryService(t, h, st, []time.Duration{})
		planID := startAutoRetryPlan(t, s, "stale pending swap before park")
		waitWorkspaceCond(t, "post-status key swap observed", swapped.Load)
		s.Close()

		snap := planTaskSnapshot(t, st, planID)
		if proto.StartIdempotencyKey(snap.StartOpID) != newerKey {
			t.Fatalf("plan key = %q, want %q", snap.StartOpID, newerKey)
		}
		if snap.Queue != nil {
			t.Fatalf("stale pending receipt parked queue after post-query key swap: %+v", snap.Queue)
		}
		todo, ok := todoByID(t, s, snap.TodoID)
		if !ok || todo.StartError != "" || todo.DoneAt != nil {
			t.Fatalf("stale pending receipt mutated todo after key swap: ok=%v todo=%+v", ok, todo)
		}
	})
}

type noopDevicesHost struct{}

func (noopDevicesHost) Call(context.Context, string, any, any) error { return nil }
func (noopDevicesHost) Notify(string, any) error                     { return nil }

// Retry accounting must distinguish confirmed device-layer NotSent (devices.CallNode returning wrapped
// apierr.ErrOffline before writing RPC), mid-flight unknown disconnects, and confirmed node failures.
func TestAutoRetryDistinguishesDeviceNotSentUnknownAndConfirmedSent(t *testing.T) {
	t.Run("device_offline_before_write_not_counted_and_bounded", func(t *testing.T) {
		st := newAutoRetryStore()
		h := newAutoRetryHub()
		devCtx, devCancel := context.WithCancel(t.Context())
		realDevs := devices.New(devices.Options{
			Hub: noopDevicesHost{},
			DialNode: func(string) func(context.Context) (net.Conn, error) {
				return func(context.Context) (net.Conn, error) {
					return nil, errors.New("dial offline")
				}
			},
		})
		devDone := make(chan struct{})
		go func() {
			defer close(devDone)
			_ = realDevs.Run(devCtx)
		}()
		t.Cleanup(func() {
			devCancel()
			<-devDone
		})
		realDevs.Configure(devicewire.Config{Machines: []json.RawMessage{json.RawMessage(`{"id":"box","name":"box"}`)}})
		waitWorkspaceCond(t, "offline machine registered in devices", func() bool {
			return realDevs.Has("box")
		})

		recorded := recordedTimeoutFailure()
		var calls atomic.Int32
		var deviceOfflineCalls atomic.Int32
		h.onStart = func(_ *autoRetryHub, m map[string]any) (string, error) {
			if calls.Add(1) == 1 {
				return "", recorded
			}
			deviceOfflineCalls.Add(1)
			raw, _ := json.Marshal(m)
			_, err := realDevs.CallNode(context.Background(), "box", assistant.DeviceSessionStart, raw)
			return "", err
		}
		h.onStartStatus = func(_ *autoRetryHub, _ proto.StartStatusParams) (proto.StartStatus, error) {
			return proto.StartStatus{State: proto.StartStatusUnknown}, nil
		}
		s := newAutoRetryService(t, h, st, []time.Duration{time.Millisecond, 2 * time.Millisecond})
		planID := startAutoRetryPlan(t, s, "device offline before write zero retries")
		waitWorkspaceCond(t, "bounded device-offline waits parked for reconnect", func() bool {
			st.plansMu.Lock()
			_, ok := st.plans[planID]
			st.plansMu.Unlock()
			if !ok {
				return false
			}
			snap := planTaskSnapshot(t, st, planID)
			return snap.Queue != nil && snap.Queue.Key == "machine_reconnect"
		})
		if deviceOfflineCalls.Load() != 2 {
			t.Fatalf("device offline retries = %d, want 2 bounded waits", deviceOfflineCalls.Load())
		}
		snap := planTaskSnapshot(t, st, planID)
		if got := stuckRetryCount(t, st, snap.TodoID); got != 0 {
			t.Fatalf("stuck ledger retry count = %d, want 0 when devices.CallNode returned pre-write offline", got)
		}
		starts := h.startCalls()
		if len(starts) != 3 {
			t.Fatalf("total start hooks = %d, want 3 (1 initial + 2 bounded offline checks)", len(starts))
		}
		if proto.KeyOfStart(starts[1]) != proto.KeyOfStart(starts[2]) || starts[1]["launcher"] != starts[2]["launcher"] {
			t.Fatalf("offline retry did not preserve dedup key/launcher: %v vs %v", starts[1], starts[2])
		}
	})

	t.Run("mid_flight_disconnect_unknown_counted_keeps_key_and_launcher", func(t *testing.T) {
		st := newAutoRetryStore()
		h := newAutoRetryHub()
		recorded := recordedTimeoutFailure()
		var calls atomic.Int32
		h.onStart = func(_ *autoRetryHub, _ map[string]any) (string, error) {
			switch calls.Add(1) {
			case 1:
				return "", recorded
			case 2:
				// Mid-flight link drop after request left the manager: NOT rpc.ErrNotSent.
				return "", fmt.Errorf("box: %w", rpc.ErrDropped)
			default:
				return "sess-after-drop", nil
			}
		}
		h.onStartStatus = func(_ *autoRetryHub, _ proto.StartStatusParams) (proto.StartStatus, error) {
			return proto.StartStatus{State: proto.StartStatusUnknown}, nil
		}
		s := newAutoRetryService(t, h, st, []time.Duration{time.Millisecond, 2 * time.Millisecond})
		enableBackupLauncher(t, s, h)
		_, todo := createAndWaitAutoRetryPlan(t, s, st, "mid-flight drop counted and preserves key")
		if len(todo.Agents) != 1 || todo.StartError != "" {
			t.Fatalf("todo = %+v, want started after replaying key on original launcher", todo)
		}
		if got := stuckRetryCount(t, st, todo.ID); got != 2 {
			t.Fatalf("stuck ledger retry count = %d, want 2 (both written retry and replay counted)", got)
		}
		starts := h.startCalls()
		if len(starts) != 3 {
			t.Fatalf("session.start calls = %d, want 3", len(starts))
		}
		// Retry #1 switched to backup "second" after recorded failure on "first"; after mid-flight drop on "second",
		// retry #2 must keep the same key and stay bound to "second".
		if starts[1]["launcher"] != "second" || starts[2]["launcher"] != "second" {
			t.Fatalf("launchers = %v, %v, %v; want second bound across mid-flight drop", starts[0]["launcher"], starts[1]["launcher"], starts[2]["launcher"])
		}
		if proto.KeyOfStart(starts[1]) != proto.KeyOfStart(starts[2]) {
			t.Fatalf("key changed across mid-flight drop: %q vs %q", proto.KeyOfStart(starts[1]), proto.KeyOfStart(starts[2]))
		}
	})

	t.Run("confirmed_sent_node_refusal_counted_and_switches_backup", func(t *testing.T) {
		st := newAutoRetryStore()
		h := newAutoRetryHub()
		recorded := recordedTimeoutFailure()
		var calls atomic.Int32
		h.onStart = func(_ *autoRetryHub, _ map[string]any) (string, error) {
			if calls.Add(1) == 1 {
				return "", recorded
			}
			return "sess-backup-ok", nil
		}
		s := newAutoRetryService(t, h, st, []time.Duration{time.Millisecond, 2 * time.Millisecond})
		enableBackupLauncher(t, s, h)
		_, todo := createAndWaitAutoRetryPlan(t, s, st, "confirmed sent failure switches backup")
		if len(todo.Agents) != 1 || todo.StartError != "" {
			t.Fatalf("todo = %+v, want started on backup", todo)
		}
		if got := stuckRetryCount(t, st, todo.ID); got != 1 {
			t.Fatalf("stuck ledger retry count = %d, want 1 for confirmed sent retry", got)
		}
		starts := h.startCalls()
		if len(starts) != 2 || starts[0]["launcher"] != "first" || starts[1]["launcher"] != "second" || proto.KeyOfStart(starts[0]) == proto.KeyOfStart(starts[1]) {
			t.Fatalf("expected fresh key on healthy backup second, got %+v", starts)
		}
	})
}

type runTrackedAutoRetryStore struct {
	*autoRetryStore
	runMu sync.Mutex
	runs  map[string]db.TodoRun
}

func newRunTrackedAutoRetryStore() *runTrackedAutoRetryStore {
	return &runTrackedAutoRetryStore{
		autoRetryStore: newAutoRetryStore(),
		runs:           map[string]db.TodoRun{},
	}
}

func (s *runTrackedAutoRetryStore) ReadTodoRun(_ context.Context, id string) (db.TodoRun, error) {
	s.runMu.Lock()
	defer s.runMu.Unlock()
	return s.runs[id], nil
}

func (s *runTrackedAutoRetryStore) QueueTodoRun(_ context.Context, id string, restart bool, expected *db.TodoRun) (db.TodoRun, error) {
	s.runMu.Lock()
	defer s.runMu.Unlock()
	cur := s.runs[id]
	if expected != nil && cur != *expected {
		return db.TodoRun{}, db.ErrTodoRunChanged
	}
	if cur.RunEpoch == 0 || restart {
		cur.RunEpoch++
		s.runs[id] = cur
	}
	return cur, nil
}

// Offline-queued starts have no start_attempt key until the first reconnect dispatch mints one.
// When that first reconnect receives a pending receipt, cleanup must release the claim using the
// attempt key and run owned by that execution so a later reconnect replays the same key once,
// while stale cleanups still refuse to touch a concurrently swapped attempt key or run.
func TestOfflineReconnectMintedKeyReleasesClaimAndReplaysOnce(t *testing.T) {
	createOfflineQueuedPlan := func(t *testing.T, s *assistant.Service, h *autoRetryHub, readPlan func(string) planTaskState, title string) string {
		t.Helper()
		out, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
			"title":     title,
			"role":      "worker",
			"machine":   "box",
			"cwd":       "/Users/me/code/app",
			"why":       "the repository is on box",
			"prompt":    "Run the task.",
			"done_when": []string{"Task finishes"},
		}}})
		planID := cleanupPlanID.FindString(out)
		if err != nil || planID == "" {
			t.Fatalf("task_plan failed: err=%v out=%s", err, out)
		}
		h.setReachable("box", false)
		s.NodeConnected(t.Context(), "server")
		if code, body := resumeHTTPJSON(t, s, http.MethodPost, taskPlansPath+planID+"/start", map[string]any{}); code != http.StatusOK {
			t.Fatalf("start plan %s: status=%d body=%s", planID, code, body)
		}
		waitWorkspaceCond(t, "offline start parked without attempt key", func() bool {
			snap := readPlan(planID)
			return snap.TodoID != "" && snap.Queue != nil && snap.Queue.Key == "machine_reconnect" && !snap.Queue.Claimed
		})
		snap := readPlan(planID)
		if snap.StartOpID != "" || snap.StartAttempt != nil {
			t.Fatalf("offline enqueue unexpectedly minted attempt key before reconnect: %+v", snap)
		}
		if got := len(h.startCalls()); got != 0 {
			t.Fatalf("offline enqueue dispatched %d starts, want 0", got)
		}
		return planID
	}

	t.Run("in_memory_offline_without_key_mints_key_pending_releases_and_replays_once", func(t *testing.T) {
		st := newRunTrackedAutoRetryStore()
		h := newAutoRetryHub()
		unconfirmed := &rpc.Error{
			Message: "session.start timed out waiting for confirmation",
			Data:    json.RawMessage(`{"idempotency_recorded":true,"delivered":"unknown"}`),
		}
		var starts atomic.Int32
		var pendingChecked atomic.Bool
		h.onStart = func(_ *autoRetryHub, _ map[string]any) (string, error) {
			if starts.Add(1) == 1 {
				return "", unconfirmed
			}
			return "sess-reconnected-once", nil
		}
		h.onStartStatus = func(_ *autoRetryHub, p proto.StartStatusParams) (proto.StartStatus, error) {
			if p.IdempotencyKey == "" {
				return proto.StartStatus{State: proto.StartStatusUnknown}, nil
			}
			pendingChecked.Store(true)
			return proto.StartStatus{State: proto.StartStatusPending}, nil
		}
		ctx := t.Context()
		if err := st.PutSetting(ctx, models.ModelRecordKey("agent.new"), models.ModelRecord{
			Binding: w.ModelBinding{Provider: "launcher.first", Model: "model-one", Effort: "high"},
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.PutSetting(ctx, "assistant", map[string]any{
			"machine_id":          "server",
			"main":                "conv1",
			"collaboration_roles": false,
		}); err != nil {
			t.Fatal(err)
		}
		s := assistant.New(assistant.Options{
			Hub:            h,
			Store:          func() assistant.Store { return st },
			Logf:           func(string, ...any) {},
			StartAutoRetry: []time.Duration{},
		})
		t.Cleanup(s.Close)

		readPlan := func(planID string) planTaskState {
			st.plansMu.Lock()
			_, ok := st.plans[planID]
			st.plansMu.Unlock()
			if !ok {
				return planTaskState{}
			}
			return planTaskSnapshot(t, st.autoRetryStore, planID)
		}
		planID := createOfflineQueuedPlan(t, s, h, readPlan, "offline reconnect mints key and releases claim")

		h.setReachable("box", true)
		s.NodeConnected(ctx, "box")
		waitWorkspaceCond(t, "first reconnect checked pending status", pendingChecked.Load)

		waitClaimReleased := func(desc string) {
			timer := time.NewTimer(3 * time.Second)
			defer timer.Stop()
			ticker := time.NewTicker(20 * time.Millisecond)
			defer ticker.Stop()
			for {
				snap := readPlan(planID)
				if snap.Queue != nil && !snap.Queue.Claimed {
					return
				}
				select {
				case <-ticker.C:
				case <-timer.C:
					t.Fatalf("%s: %+v", desc, snap)
				}
			}
		}
		waitClaimReleased("first reconnect with newly minted key left queue stuck claimed")
		snap := readPlan(planID)
		if snap.Queue == nil || snap.Queue.Key != "machine_reconnect" || snap.Queue.Claimed {
			t.Fatalf("first reconnect with newly minted key left queue stuck claimed: %+v", snap)
		}
		if snap.StartAttempt == nil || snap.StartAttempt.Key == "" || snap.StartOpID != snap.StartAttempt.Key {
			t.Fatalf("minted start attempt key not preserved after claim release: %+v", snap)
		}
		if snap.Run == nil || snap.Run.RunEpoch == 0 {
			t.Fatalf("todo_run not persisted on minted attempt: %+v", snap)
		}
		mintedKey := proto.StartIdempotencyKey(snap.StartAttempt.Key)

		// Second reconnect must replay the exact same minted key and link the session once.
		s.NodeConnected(ctx, "box")
		var settled assistant.Todo
		waitWorkspaceCond(t, "replayed minted key linked once", func() bool {
			td, ok := todoByID(t, s, snap.TodoID)
			if ok && (len(td.Agents) > 0 || td.StartError != "") {
				settled = td
				return true
			}
			return false
		})
		if len(settled.Agents) != 1 || settled.Agents[0].SessionID != "sess-reconnected-once" || settled.StartError != "" {
			t.Fatalf("todo = %+v, want single linked session sess-reconnected-once", settled)
		}
		calls := h.startCalls()
		if len(calls) != 2 {
			t.Fatalf("session.start calls = %d, want 2", len(calls))
		}
		if proto.KeyOfStart(calls[0]) != mintedKey || proto.KeyOfStart(calls[1]) != mintedKey {
			t.Fatalf("replayed keys = %q then %q, want %q on both", proto.KeyOfStart(calls[0]), proto.KeyOfStart(calls[1]), mintedKey)
		}
		waitWorkspaceCond(t, "queue and attempt cleared after link", func() bool {
			after := readPlan(planID)
			return after.Queue == nil && after.StartAttempt == nil && after.StartOpID == ""
		})
		// A further reconnect must not dispatch or link again.
		s.NodeConnected(ctx, "box")
		s.Close()
		if got := len(h.startCalls()); got != 2 {
			t.Fatalf("extra reconnect dispatched duplicate start: %d calls", got)
		}
		if td, ok := todoByID(t, s, snap.TodoID); !ok || len(td.Agents) != 1 {
			t.Fatalf("todo after extra reconnect = %+v (ok=%v), want 1 agent", td, ok)
		}
	})

	for _, tc := range []struct {
		name    string
		swapKey bool
	}{
		{name: "stale_reconnect_cleanup_rejects_concurrent_key_swap", swapKey: true},
		{name: "stale_reconnect_cleanup_rejects_concurrent_run_change", swapKey: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := newRunTrackedAutoRetryStore()
			h := newAutoRetryHub()
			newerKey := proto.NewStartIdempotencyKey(time.Now().Add(time.Minute))
			unconfirmed := &rpc.Error{
				Message: "session.start timed out waiting for confirmation",
				Data:    json.RawMessage(`{"idempotency_recorded":true,"delivered":"unknown"}`),
			}
			var statusReturned atomic.Bool
			var postStatusReads atomic.Int32
			var mutated atomic.Bool
			var wantKey string
			var wantRun int64
			wantReason := "newer-claim-placement"
			st.onGetPlan = func(id string) {
				if !statusReturned.Load() {
					return
				}
				// Let ReconcileKeyedAttempt's post-query check pass (read #1), then mutate before releaseReconnectClaim's replaceTaskQueue.
				if postStatusReads.Add(1) != 1 || !mutated.CompareAndSwap(false, true) {
					return
				}
				st.plansMu.Lock()
				defer st.plansMu.Unlock()
				row, ok := st.plans[id]
				if !ok {
					return
				}
				var raw []map[string]any
				if err := json.Unmarshal(row.Tasks, &raw); err != nil || len(raw) == 0 {
					return
				}
				if tc.swapKey {
					wantKey = string(newerKey)
					raw[0]["start_op_id"] = wantKey
					raw[0]["start_attempt"] = map[string]any{
						"idempotency_key": wantKey,
						"machine_id":      "box",
						"launcher":        "first",
						"since":           time.Now().UTC(),
					}
				} else {
					wantKey, _ = raw[0]["start_op_id"].(string)
					runObj, _ := raw[0]["todo_run"].(map[string]any)
					curEpoch := int64(1)
					if runObj != nil {
						if f, ok := runObj["run_epoch"].(float64); ok {
							curEpoch = int64(f)
						}
					}
					wantRun = curEpoch + 1
					raw[0]["todo_run"] = map[string]any{"reopen_epoch": int64(0), "run_epoch": wantRun}
				}
				raw[0]["placement"] = map[string]any{
					"task_id": raw[0]["todo_id"],
					"target":  "box",
					"reason":  wantReason,
				}
				if updated, err := json.Marshal(raw); err == nil {
					row.Tasks = updated
					st.plans[id] = row
				}
			}
			h.onStart = func(_ *autoRetryHub, _ map[string]any) (string, error) {
				return "", unconfirmed
			}
			h.onStartStatus = func(_ *autoRetryHub, _ proto.StartStatusParams) (proto.StartStatus, error) {
				statusReturned.Store(true)
				return proto.StartStatus{State: proto.StartStatusPending}, nil
			}
			ctx := t.Context()
			if err := st.PutSetting(ctx, models.ModelRecordKey("agent.new"), models.ModelRecord{
				Binding: w.ModelBinding{Provider: "launcher.first", Model: "model-one", Effort: "high"},
			}); err != nil {
				t.Fatal(err)
			}
			if err := st.PutSetting(ctx, "assistant", map[string]any{
				"machine_id":          "server",
				"main":                "conv1",
				"collaboration_roles": false,
			}); err != nil {
				t.Fatal(err)
			}
			s := assistant.New(assistant.Options{
				Hub:            h,
				Store:          func() assistant.Store { return st },
				Logf:           func(string, ...any) {},
				StartAutoRetry: []time.Duration{},
			})
			t.Cleanup(s.Close)

			readPlan := func(planID string) planTaskState {
				st.plansMu.Lock()
				_, ok := st.plans[planID]
				st.plansMu.Unlock()
				if !ok {
					return planTaskState{}
				}
				return planTaskSnapshot(t, st.autoRetryStore, planID)
			}
			planID := createOfflineQueuedPlan(t, s, h, readPlan, tc.name)
			h.setReachable("box", true)
			s.NodeConnected(ctx, "box")
			waitWorkspaceCond(t, "concurrent mutation injected before reconnect claim release", mutated.Load)
			s.Close()

			snap := readPlan(planID)
			if snap.Queue == nil || !snap.Queue.Claimed {
				t.Fatalf("stale reconnect cleanup released or cleared newer claim: %+v", snap)
			}
			if snap.Placement == nil || snap.Placement.Reason != wantReason {
				t.Fatalf("stale reconnect cleanup overwrote placement: got %+v, want reason %q", snap.Placement, wantReason)
			}
			if snap.StartOpID != wantKey {
				t.Fatalf("plan key = %q, want %q", snap.StartOpID, wantKey)
			}
			if !tc.swapKey && (snap.Run == nil || snap.Run.RunEpoch != wantRun) {
				t.Fatalf("plan run = %+v, want run_epoch %d", snap.Run, wantRun)
			}
		})
	}

	t.Run("postgres_offline_without_key_mints_key_pending_releases_and_replays_once", func(t *testing.T) {
		dbURL := os.Getenv("PERSONA_TEST_DATABASE_URL")
		if dbURL == "" {
			t.Skip("PERSONA_TEST_DATABASE_URL not set")
		}
		ctx := t.Context()
		pgStore, err := db.Open(ctx, dbURL, db.AllSets)
		if err != nil {
			t.Fatalf("db.Open: %v", err)
		}
		t.Cleanup(pgStore.Close)
		if err := pgStore.PutSetting(ctx, models.ModelRecordKey("agent.new"), models.ModelRecord{
			Binding: w.ModelBinding{Provider: "launcher.first", Model: "model-one", Effort: "high"},
		}); err != nil {
			t.Fatal(err)
		}
		if err := pgStore.PutSetting(ctx, "assistant", map[string]any{
			"machine_id":          "server",
			"main":                "conv1",
			"collaboration_roles": false,
		}); err != nil {
			t.Fatal(err)
		}
		h := newAutoRetryHub()
		unconfirmed := &rpc.Error{
			Message: "session.start timed out waiting for confirmation",
			Data:    json.RawMessage(`{"idempotency_recorded":true,"delivered":"unknown"}`),
		}
		var starts atomic.Int32
		var pendingChecked atomic.Bool
		h.onStart = func(_ *autoRetryHub, _ map[string]any) (string, error) {
			if starts.Add(1) == 1 {
				return "", unconfirmed
			}
			return "sess-pg-reconnected-once", nil
		}
		h.onStartStatus = func(_ *autoRetryHub, p proto.StartStatusParams) (proto.StartStatus, error) {
			if p.IdempotencyKey == "" {
				return proto.StartStatus{State: proto.StartStatusUnknown}, nil
			}
			pendingChecked.Store(true)
			return proto.StartStatus{State: proto.StartStatusPending}, nil
		}
		s := assistant.New(assistant.Options{
			Hub:            h,
			Store:          func() assistant.Store { return pgStore },
			Logf:           func(string, ...any) {},
			StartAutoRetry: []time.Duration{},
		})
		t.Cleanup(s.Close)

		readPlan := func(planID string) planTaskState {
			row, err := pgStore.TaskPlan(ctx, planID)
			if err != nil || row == nil {
				return planTaskState{}
			}
			var rawTasks []planTaskState
			if err := json.Unmarshal(row.Tasks, &rawTasks); err != nil || len(rawTasks) == 0 {
				return planTaskState{}
			}
			return rawTasks[0]
		}
		planID := createOfflineQueuedPlan(t, s, h, readPlan, "postgres offline reconnect mints key and releases claim")

		h.setReachable("box", true)
		s.NodeConnected(ctx, "box")
		waitWorkspaceCond(t, "postgres first reconnect checked pending status", pendingChecked.Load)

		timer := time.NewTimer(3 * time.Second)
		defer timer.Stop()
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			snap := readPlan(planID)
			if snap.Queue != nil && !snap.Queue.Claimed {
				break
			}
			select {
			case <-ticker.C:
			case <-timer.C:
				t.Fatalf("postgres first reconnect with newly minted key left queue stuck claimed: %+v", snap)
			}
		}
		snap := readPlan(planID)
		if snap.Queue == nil || snap.Queue.Key != "machine_reconnect" || snap.Queue.Claimed {
			t.Fatalf("postgres first reconnect with newly minted key left queue stuck claimed: %+v", snap)
		}
		if snap.StartAttempt == nil || snap.StartAttempt.Key == "" || snap.Run == nil {
			t.Fatalf("postgres minted key or todo_run missing after claim release: %+v", snap)
		}
		mintedKey := proto.StartIdempotencyKey(snap.StartAttempt.Key)

		s.NodeConnected(ctx, "box")
		var settled assistant.Todo
		waitWorkspaceCond(t, "postgres replayed minted key linked once", func() bool {
			td, ok := todoByID(t, s, snap.TodoID)
			if ok && (len(td.Agents) > 0 || td.StartError != "") {
				settled = td
				return true
			}
			return false
		})
		if len(settled.Agents) != 1 || settled.Agents[0].SessionID != "sess-pg-reconnected-once" || settled.StartError != "" {
			t.Fatalf("postgres todo = %+v, want single linked session sess-pg-reconnected-once", settled)
		}
		calls := h.startCalls()
		if len(calls) != 2 || proto.KeyOfStart(calls[0]) != mintedKey || proto.KeyOfStart(calls[1]) != mintedKey {
			t.Fatalf("postgres start calls = %+v, want 2 calls with minted key %q", calls, mintedKey)
		}
		waitWorkspaceCond(t, "postgres queue and attempt cleared after link", func() bool {
			after := readPlan(planID)
			return after.Queue == nil && after.StartAttempt == nil && after.StartOpID == ""
		})
	})
}

type autoRetryDevices struct {
	*devices.Devices
	hub *autoRetryHub
}

func (d *autoRetryDevices) Has(id string) bool         { return id == "box" || id == "server" }
func (d *autoRetryDevices) Canonical(id string) string { return id }
func (d *autoRetryDevices) Summary(id string) (devices.Summary, bool) {
	if !d.Has(id) {
		return devices.Summary{}, false
	}
	return devices.Summary{ID: id, Name: id, Online: true, Reachable: true}, true
}
func (d *autoRetryDevices) List() []devices.Summary {
	return []devices.Summary{
		{ID: "server", Name: "server", Online: true, Reachable: true},
		{ID: "box", Name: "box", Online: true, Reachable: true},
	}
}
func (d *autoRetryDevices) ConnectedNodeIDs() []string { return []string{"server", "box"} }
func (d *autoRetryDevices) Shown(id string) (devices.Shown, bool) {
	return devices.Shown{Listed: d.Has(id)}, d.Has(id)
}
func (d *autoRetryDevices) Sessions(id string) ([]proto.Session, bool) {
	if !d.Has(id) {
		return nil, false
	}
	d.hub.resumeFakeHub.mu.Lock()
	defer d.hub.resumeFakeHub.mu.Unlock()
	return append([]proto.Session(nil), d.hub.resumeFakeHub.sessions[id]...), true
}
func (d *autoRetryDevices) Session(id, sid string) (proto.Session, bool) {
	list, ok := d.Sessions(id)
	if !ok {
		return proto.Session{}, false
	}
	for _, sess := range list {
		if sess.SessionID == sid {
			return sess, true
		}
	}
	return proto.Session{}, false
}
func (d *autoRetryDevices) Call(ctx context.Context, id, method string, params any) (json.RawMessage, error) {
	raw, _ := json.Marshal(params)
	return d.hub.DeviceCall(ctx, assistant.DeviceCall{Device: id, Method: method, Params: raw})
}

// Synchronized concurrent smoke test verifying that start settlement (failure via failTodoWithPlan
// and success via linkTodoAgentMembership) and authorizeTaskTerminal both reach their target paths
// on the same started plan without deadlocking. Because neither path yields to a store hook between
// acquiring todos.writing and planEdits (and no production test hooks are added), this verifies
// concurrent execution rather than deterministically forcing the pre-fix lock-inversion deadlock.
func TestStartSettlementAndTerminalAuthorizeDoNotDeadlock(t *testing.T) {
	for _, tc := range []struct {
		name      string
		failTaskA bool
	}{
		{name: "fail_settlement_and_terminal_authorize", failTaskA: true},
		{name: "link_settlement_and_terminal_authorize", failTaskA: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := newAutoRetryStore()
			h := newAutoRetryHub()
			releaseA := make(chan struct{})
			var releaseOnce sync.Once
			unblockA := func() { releaseOnce.Do(func() { close(releaseA) }) }
			t.Cleanup(unblockA)

			aEntered := make(chan struct{})
			var aOnce sync.Once
			h.onStart = func(_ *autoRetryHub, m map[string]any) (string, error) {
				tab, _ := m["tab_name"].(string)
				if strings.Contains(tab, "task-a") {
					aOnce.Do(func() { close(aEntered) })
					<-releaseA
					if tc.failTaskA {
						return "", &rpc.Error{Message: "launcher refused task-a", Data: json.RawMessage(`{"idempotency_recorded":true}`)}
					}
					return "sess-a", nil
				}
				return "sess-b", nil
			}
			ctx := t.Context()
			if err := st.PutSetting(ctx, models.ModelRecordKey("agent.new"), models.ModelRecord{
				Binding: w.ModelBinding{Provider: "launcher.first", Model: "model-one", Effort: "high"},
			}); err != nil {
				t.Fatal(err)
			}
			if err := st.PutSetting(ctx, "assistant", map[string]any{
				"machine_id":          "server",
				"main":                "conv1",
				"collaboration_roles": false,
			}); err != nil {
				t.Fatal(err)
			}
			devs := &autoRetryDevices{Devices: devices.New(devices.Options{}), hub: h}
			s := assistant.New(assistant.Options{
				Hub:            h,
				Devices:        devs,
				Store:          func() assistant.Store { return st },
				Logf:           func(string, ...any) {},
				StartAutoRetry: []time.Duration{},
			})
			// Ensure unblockA runs before s.Close() (LIFO cleanup: register s.Close first, then unblockA).
			t.Cleanup(s.Close)
			t.Cleanup(unblockA)

			out, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{
				{
					"title":     "task-a",
					"role":      "worker",
					"machine":   "box",
					"cwd":       "/Users/me/code/app-a",
					"why":       "the repository is on box",
					"prompt":    "Run task A.",
					"done_when": []string{"Task A finishes"},
				},
				{
					"title":     "task-b",
					"role":      "worker",
					"machine":   "box",
					"cwd":       "/Users/me/code/app-b",
					"why":       "the repository is on box",
					"prompt":    "Run task B.",
					"done_when": []string{"Task B finishes"},
				},
			}})
			planID := cleanupPlanID.FindString(out)
			if err != nil || planID == "" {
				t.Fatalf("task_plan failed: err=%v out=%s", err, out)
			}
			if code, body := resumeHTTPJSON(t, s, http.MethodPost, taskPlansPath+planID+"/start", map[string]any{}); code != http.StatusOK {
				t.Fatalf("start plan %s: status=%d body=%s", planID, code, body)
			}
			select {
			case <-aEntered:
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for task A to enter session.start")
			}
			var todoA, todoB string
			waitWorkspaceCond(t, "task B linked while task A is in flight", func() bool {
				st.plansMu.Lock()
				row, ok := st.plans[planID]
				st.plansMu.Unlock()
				if !ok {
					return false
				}
				var tasks []planTaskState
				if json.Unmarshal(row.Tasks, &tasks) != nil || len(tasks) != 2 {
					return false
				}
				todoA, todoB = tasks[0].TodoID, tasks[1].TodoID
				td, ok := todoByID(t, s, todoB)
				return ok && len(td.Agents) == 1
			})

			// Mark task B accepted by review with pending terminal cleanup on an idle session.
			if res, rerr := runToolJSON(t, s, "conv1", "task_review", map[string]any{
				"todo_id": todoB,
				"verdict": "accepted",
				"note":    "Reviewed task B",
				"checks":  []map[string]any{{"criterion": "Task B finishes", "met": true, "evidence": "verified"}},
			}); rerr != nil {
				t.Fatalf("task_review task B failed: err=%v res=%s", rerr, res)
			}
			tdB, ok := todoByID(t, s, todoB)
			if !ok || tdB.DoneAt == nil || tdB.DoneBy != db.DoneByReview {
				t.Fatalf("task B not accepted by review: ok=%v todo=%+v", ok, tdB)
			}
			h.setSessions("box", proto.Session{
				SessionID:        "sess-b",
				MachineID:        "box",
				Cwd:              "/Users/me/code/app-b",
				Agent:            "claude",
				Status:           proto.StatusIdle,
				StartedByPersona: true,
				PaneID:           "pane-b",
				TabID:            "tab-b",
				WorkspaceID:      "ws-b",
			})
			st.plansMu.Lock()
			row := st.plans[planID]
			var rawTasks []map[string]any
			if err := json.Unmarshal(row.Tasks, &rawTasks); err != nil || len(rawTasks) != 2 {
				st.plansMu.Unlock()
				t.Fatalf("unmarshal plan tasks: %v", err)
			}
			rawTasks[1]["close_tab_on_accept"] = true
			rawTasks[1]["terminal_cleanup"] = devicewire.TaskTerminalPending
			rawTasks[1]["terminal_target"] = map[string]any{
				"machine":      "box",
				"session_id":   "sess-b",
				"pane_id":      "pane-b",
				"tab_id":       "tab-b",
				"workspace_id": "ws-b",
				"token":        "tok-b",
			}
			updatedTasks, err := json.Marshal(rawTasks)
			if err != nil {
				st.plansMu.Unlock()
				t.Fatal(err)
			}
			row.Tasks = updatedTasks
			st.plans[planID] = row
			st.plansMu.Unlock()

			reqRaw, err := json.Marshal(devicewire.TaskTerminalCloseRequest{
				TodoID:     todoB,
				AcceptedAt: *tdB.DoneAt,
				Terminal: devicewire.TaskTerminal{
					SessionID:   "sess-b",
					PaneID:      "pane-b",
					TabID:       "tab-b",
					WorkspaceID: "ws-b",
					Token:       "tok-b",
				},
			})
			if err != nil {
				t.Fatal(err)
			}

			// Align task A settlement with authorizeTaskTerminal right after its pre-lock taskTerminalPlan read.
			var authArmed atomic.Bool
			var authReleased atomic.Bool
			st.onGetPlan = func(id string) {
				if id == planID && authArmed.Load() && authReleased.CompareAndSwap(false, true) {
					unblockA()
				}
			}
			authArmed.Store(true)

			type authResult struct {
				out     any
				handled bool
				err     error
			}
			authDone := make(chan authResult, 1)
			go func() {
				out, handled, rerr := s.NodeRequest(ctx, "box", devicewire.MethodAuthorizeTaskTerminal, reqRaw)
				authDone <- authResult{out: out, handled: handled, err: rerr}
			}()

			select {
			case res := <-authDone:
				if res.err != nil || !res.handled {
					t.Fatalf("authorizeTaskTerminal = (out=%#v, handled=%v, err=%v), want handled without error", res.out, res.handled, res.err)
				}
				reply, _ := res.out.(map[string]bool)
				if !reply["authorized"] {
					t.Fatalf("authorizeTaskTerminal = %#v, want authorized=true", res.out)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("deadlock or timeout waiting for authorizeTaskTerminal")
			}
			unblockA()

			waitWorkspaceCond(t, "task A settled without deadlock", func() bool {
				td, ok := todoByID(t, s, todoA)
				if !ok {
					return false
				}
				if tc.failTaskA {
					return td.StartError != "" && td.DoneAt != nil
				}
				return len(td.Agents) == 1 && td.Agents[0].SessionID == "sess-a" && td.StartError == ""
			})

			st.plansMu.Lock()
			finalRow := st.plans[planID]
			st.plansMu.Unlock()
			var finalTasks []struct {
				Error              string `json:"error"`
				TerminalAuthorized bool   `json:"terminal_authorized"`
			}
			if err := json.Unmarshal(finalRow.Tasks, &finalTasks); err != nil || len(finalTasks) != 2 {
				t.Fatalf("unmarshal final plan tasks: %v raw=%s", err, string(finalRow.Tasks))
			}
			if !finalTasks[1].TerminalAuthorized {
				t.Fatalf("authorizeTaskTerminal did not persist terminal_authorized=true: %+v", finalTasks[1])
			}
			if tc.failTaskA && finalTasks[0].Error == "" {
				t.Fatalf("fail settlement did not record plan task error: %+v", finalTasks[0])
			}
		})
	}
}

var _ assistant.Store = (*autoRetryStore)(nil)
var _ db.TaskPlanRow
