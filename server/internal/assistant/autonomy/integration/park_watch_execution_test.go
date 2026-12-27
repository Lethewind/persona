package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

type parkWatchIntegrationStore struct {
	*autonomyMemStore
	mu          sync.Mutex
	rows        map[string]db.ParkWatchRow // key: todoID + "\n" + parkAt.UTC().Truncate(time.Microsecond)
	granted     map[string]string          // key: machine + "\n" + command
	approvedErr error
	claimCount  int
	finishCount int
}

func newParkWatchIntegrationStore() *parkWatchIntegrationStore {
	return &parkWatchIntegrationStore{
		autonomyMemStore: &autonomyMemStore{MemStore: &platformtest.MemStore{}},
		rows:             map[string]db.ParkWatchRow{},
		granted:          map[string]string{},
	}
}

func parkWatchRowKey(todoID string, parkAt time.Time) string {
	return todoID + "\n" + parkAt.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
}

func (st *parkWatchIntegrationStore) PutParkWatch(_ context.Context, r db.ParkWatchRow) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	k := parkWatchRowKey(r.TodoID, r.ParkAt)
	if _, exists := st.rows[k]; exists {
		return nil
	}
	if len(r.Observation) == 0 {
		r.Observation = json.RawMessage(`{}`)
	}
	r.Condition = slices.Clone(r.Condition)
	r.Observation = slices.Clone(r.Observation)
	st.rows[k] = r
	return nil
}

func (st *parkWatchIntegrationStore) ClaimParkWatches(_ context.Context, now time.Time) ([]db.ParkWatchRow, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	var out []db.ParkWatchRow
	for k, r := range st.rows {
		if r.Stopped || !r.Until.After(now) || r.NextAt.After(now) || r.LeaseUntil.After(now) {
			continue
		}
		r.LeaseUntil = now.Add(3 * time.Minute)
		st.rows[k] = r
		cp := r
		cp.Condition = slices.Clone(r.Condition)
		cp.Observation = slices.Clone(r.Observation)
		out = append(out, cp)
		if len(out) == db.ParkWatchClaimLimit {
			break
		}
	}
	st.claimCount += len(out)
	return out, nil
}

func (st *parkWatchIntegrationStore) FinishParkWatch(_ context.Context, r db.ParkWatchRow) (bool, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	k := parkWatchRowKey(r.TodoID, r.ParkAt)
	cur, ok := st.rows[k]
	if !ok || cur.Stopped || !cur.LeaseUntil.Equal(r.LeaseUntil) {
		return false, nil
	}
	r.LeaseUntil = time.Time{}
	r.Condition = slices.Clone(r.Condition)
	r.Observation = slices.Clone(r.Observation)
	st.rows[k] = r
	st.finishCount++
	return true, nil
}

func (st *parkWatchIntegrationStore) ParkWatchApproved(_ context.Context, machine, command string) (bool, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.approvedErr != nil {
		return false, st.approvedErr
	}
	return st.granted[machine+"\n"+command] != "", nil
}

func (st *parkWatchIntegrationStore) ApproveParkWatch(_ context.Context, machine, command, id string, _ time.Time) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.granted[machine+"\n"+command] = id
	return nil
}

func (st *parkWatchIntegrationStore) ControlParkWatch(_ context.Context, id string, parkAt time.Time, stop bool, now time.Time) (bool, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	k := parkWatchRowKey(id, parkAt)
	r, ok := st.rows[k]
	if !ok || r.Stopped || !r.Until.After(now) {
		return false, nil
	}
	r.Stopped = stop
	r.NextAt = now
	st.rows[k] = r
	return true, nil
}

func (st *parkWatchIntegrationStore) rowFor(todoID string, parkAt time.Time) (db.ParkWatchRow, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	r, ok := st.rows[parkWatchRowKey(todoID, parkAt)]
	if !ok {
		return db.ParkWatchRow{}, false
	}
	r.Condition = slices.Clone(r.Condition)
	r.Observation = slices.Clone(r.Observation)
	return r, true
}

func (st *parkWatchIntegrationStore) makeDue(todoID string, parkAt, nextAt time.Time) {
	st.mu.Lock()
	defer st.mu.Unlock()
	k := parkWatchRowKey(todoID, parkAt)
	if r, ok := st.rows[k]; ok {
		r.NextAt = nextAt
		r.LeaseUntil = time.Time{}
		st.rows[k] = r
	}
}

func (st *parkWatchIntegrationStore) grantCount() int {
	st.mu.Lock()
	defer st.mu.Unlock()
	return len(st.granted)
}

func (st *parkWatchIntegrationStore) finishes() int {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.finishCount
}

func (st *parkWatchIntegrationStore) setApprovedErr(err error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.approvedErr = err
}

type parkWatchIntegrationHub struct {
	*autonomyTestHub
	spawnMu   sync.Mutex
	spawnSeq  int
	sendMu    sync.Mutex
	sentTexts []string
}

func (h *parkWatchIntegrationHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method == assistant.DeviceSessionStart {
		h.spawnMu.Lock()
		h.spawnSeq++
		sid := fmt.Sprintf("worker-%d", h.spawnSeq)
		h.spawnMu.Unlock()
		sess := proto.Session{SessionID: sid, Assistant: false, Cwd: "/home/dev/work", Status: proto.StatusIdle}
		h.addSessions(sess)
		return json.Marshal(map[string]any{"session": sess})
	}
	if call.Method == assistant.DeviceAssistantSend {
		var p struct {
			Text string `json:"text"`
		}
		if json.Unmarshal(call.Params, &p) == nil && p.Text != "" {
			h.sendMu.Lock()
			h.sentTexts = append(h.sentTexts, p.Text)
			h.sendMu.Unlock()
		}
	}
	return h.autonomyTestHub.DeviceCall(ctx, call)
}

func (h *parkWatchIntegrationHub) sentTextJoined() string {
	h.sendMu.Lock()
	defer h.sendMu.Unlock()
	return strings.Join(h.sentTexts, "\n")
}

type parkWatchIntegrationDevices struct {
	*autonomyTestDevices
	mu         sync.Mutex
	callsByCmd map[string]int
	hash       string
	summary    string
	exitCode   int
}

func (d *parkWatchIntegrationDevices) NodeAnnounced(_, capability string) bool {
	return capability == nodeproto.ParkWatch || capability == nodeproto.ParkWatchPatterns || capability == nodeproto.ParkWatchSinkRedirects
}

func (d *parkWatchIntegrationDevices) Request(ctx context.Context, method string, params json.RawMessage) (any, bool, error) {
	if method != devicewire.MethodCall {
		return d.autonomyTestDevices.Request(ctx, method, params)
	}
	var p devicewire.NodeCall
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, true, err
	}
	out, err := d.CallNode(ctx, p.MachineID, p.Method, p.Params)
	return out, true, err
}

func (d *parkWatchIntegrationDevices) CallNode(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
	if method == proto.MethodWatchCheck {
		var p proto.RoutineCheckParams
		_ = json.Unmarshal(params, &p)
		d.mu.Lock()
		if d.callsByCmd == nil {
			d.callsByCmd = map[string]int{}
		}
		d.callsByCmd[p.Command]++
		res := proto.RoutineCheckResult{
			ExitCode:   d.exitCode,
			OutputHash: d.hash,
			Summary:    d.summary,
		}
		d.mu.Unlock()
		return json.Marshal(res)
	}
	return d.autonomyTestDevices.CallNode(ctx, id, method, params)
}

func (d *parkWatchIntegrationDevices) calls(command string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.callsByCmd[command]
}

func (d *parkWatchIntegrationDevices) setOutput(hash, summary string, exitCode int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.hash = hash
	d.summary = summary
	d.exitCode = exitCode
}

type watchLogRecorder struct {
	mu    sync.Mutex
	lines []string
}

func (l *watchLogRecorder) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *watchLogRecorder) has(sub string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, line := range l.lines {
		if strings.Contains(line, sub) {
			return true
		}
	}
	return false
}

func seedParkWatchService(t *testing.T, tier string, autoApprove bool) (*assistant.Service, *parkWatchIntegrationStore, *parkWatchIntegrationDevices, *watchLogRecorder, *parkWatchIntegrationHub) {
	t.Helper()
	ctx := context.Background()
	st := newParkWatchIntegrationStore()
	if err := st.PutSetting(ctx, "assistant", map[string]any{
		"machine_id":              "server",
		"main":                    "main-sess",
		"leaders":                 []string{"lead-sess"},
		"orchestration_policy":    tier,
		"park_watch_auto_approve": autoApprove,
	}); err != nil {
		t.Fatal(err)
	}
	hub := &parkWatchIntegrationHub{autonomyTestHub: newAutonomyTestHub(assistant.Device{
		ID:        "server",
		Name:      "Server",
		Home:      "/home/dev",
		Online:    true,
		Reachable: true,
	})}
	hub.sessions["server"] = []proto.Session{
		{SessionID: "main-sess", Assistant: true, Cwd: "/home/dev/.persona/assistant", PermissionMode: "default"},
		{SessionID: "lead-sess", Assistant: true, Cwd: "/home/dev/.persona/assistant", PermissionMode: "default"},
	}
	devs := &parkWatchIntegrationDevices{
		autonomyTestDevices: &autonomyTestDevices{hub: hub.autonomyTestHub},
		hash:                strings.Repeat("a", 64),
		summary:             "running",
	}
	logs := &watchLogRecorder{}
	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     hub,
		Devices: devs,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    logs.logf,
	})
	return svc, st, devs, logs, hub
}

func setOrchestrationTier(t *testing.T, st *parkWatchIntegrationStore, tier string, autoApprove bool) {
	t.Helper()
	if err := st.PutSetting(context.Background(), "assistant", map[string]any{
		"machine_id":              "server",
		"main":                    "main-sess",
		"leaders":                 []string{"lead-sess"},
		"orchestration_policy":    tier,
		"park_watch_auto_approve": autoApprove,
	}); err != nil {
		t.Fatal(err)
	}
}

func spawnSupervisedTodo(t *testing.T, svc *assistant.Service, devs *parkWatchIntegrationDevices, title string) (todoID, workerSession string) {
	t.Helper()
	ctx := context.Background()
	args := mustJSON(t, map[string]any{
		"summary": title,
		"tasks": []map[string]any{{
			"title":          title,
			"machine":        "server",
			"cwd":            "/home/dev/work",
			"prompt":         "Execute " + title,
			"done_when":      []string{"Deployment reaches terminal state"},
			"expect_minutes": 30,
		}},
	})
	res := svc.Tool(ctx, assistant.ToolCall{
		Name:      "task_plan",
		MachineID: "server",
		SessionID: "main-sess",
		Arguments: args,
	})
	if res.IsError {
		t.Fatalf("task_plan %q failed: %+v", title, res)
	}
	txt := toolResultText(res)
	todoID = todoIDRe.FindString(txt)
	if todoID == "" {
		t.Fatalf("missing todo id in task_plan output: %q", txt)
	}
	waitUntilTrue(t, "spawned worker bound to "+todoID, func() bool {
		item := fetchTodoView(t, svc, todoID)
		agents, _ := item["agents"].([]any)
		if len(agents) == 0 {
			return false
		}
		first, _ := agents[0].(map[string]any)
		sid, _ := first["session_id"].(string)
		if sid == "" {
			return false
		}
		workerSession = sid
		return true
	})
	return todoID, workerSession
}

func callAgentMCP(t *testing.T, svc *assistant.Service, machine, session, name string, args json.RawMessage) proto.ToolResult {
	t.Helper()
	raw := mustJSON(t, map[string]any{
		"session_id": session,
		"name":       name,
		"args":       args,
		"assistant":  false,
	})
	out, handled, err := svc.NodeRequest(context.Background(), machine, "mcp.call", raw)
	if !handled || err != nil {
		t.Fatalf("NodeRequest mcp.call %s: handled=%v err=%v", name, handled, err)
	}
	res, ok := out.(proto.ToolResult)
	if !ok {
		t.Fatalf("NodeRequest mcp.call %s returned %T", name, out)
	}
	return res
}

func waitUntilTrue(t *testing.T, desc string, cond func() bool) {
	t.Helper()
	if cond() {
		return
	}
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		if cond() {
			return
		}
		select {
		case <-deadline.C:
			t.Fatalf("timed out waiting for %s", desc)
		case <-tick.C:
		}
	}
}

func requestManualWatchCheckUntil(t *testing.T, svc *assistant.Service, todoID string, parkAt time.Time, desc string, cond func() bool) {
	t.Helper()
	body := fmt.Sprintf(`{"park_at":%q}`, parkAt.Format(time.RFC3339Nano))
	post := func() {
		rec := doHTTP(t, svc, http.MethodPost, "/api/v1/todos/"+todoID+"/watch/check", "full", body)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("manual watch/check for %s = %d %s, want 202", todoID, rec.Code, rec.Body.String())
		}
	}
	post()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(15 * time.Millisecond)
	defer tick.Stop()
	polls := 0
	for {
		if cond() {
			return
		}
		select {
		case <-deadline.C:
			t.Fatalf("timed out waiting for %s", desc)
		case <-tick.C:
			polls++
			if polls%5 == 0 {
				post()
			}
		}
	}
}

func parkWatchAuditCount(t *testing.T, svc *assistant.Service) int {
	t.Helper()
	rec := doHTTP(t, svc, http.MethodGet, "/api/v1/assistant/autonomy/audit?action_kind=park_watch", "full", "")
	var list assistantwire.AutonomousAuditList
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &list) != nil {
		t.Fatalf("audit query status=%d body=%s", rec.Code, rec.Body.String())
	}
	return list.Total
}

func fetchTodoView(t *testing.T, svc *assistant.Service, id string) map[string]any {
	t.Helper()
	rec := doHTTP(t, svc, http.MethodGet, "/api/v1/todos", "full", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Todos []map[string]any `json:"todos"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode todos: %v", err)
	}
	for _, item := range payload.Todos {
		if item["id"] == id {
			return item
		}
	}
	t.Fatalf("todo %s not found in list", id)
	return nil
}

func watchParkAtFromTodo(t *testing.T, svc *assistant.Service, id string) time.Time {
	t.Helper()
	item := fetchTodoView(t, svc, id)
	var raw string
	if waitObj, ok := item["wait"].(map[string]any); ok {
		if watchObj, ok := waitObj["watch"].(map[string]any); ok {
			raw, _ = watchObj["park_at"].(string)
		}
	}
	if raw == "" {
		if sup, ok := item["supervision"].(map[string]any); ok {
			if parked, ok := sup["parked"].(map[string]any); ok {
				raw, _ = parked["at"].(string)
			}
		}
	}
	if raw == "" {
		t.Fatalf("missing watch park_at in todo %s: wait=%+v supervision=%+v", id, item["wait"], item["supervision"])
	}
	at, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		t.Fatalf("parse park_at %q: %v", raw, err)
	}
	return at
}

func TestParkWatchDrainsFullBatches(t *testing.T) {
	for _, count := range []int{9, 17} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			svc, st, devs, _, _ := seedParkWatchService(t, settings.OrchestrationAutonomous, false)
			args := mustJSON(t, map[string]any{
				"kind": "blocked", "text": "Waiting for build",
				"watch": map[string]any{
					"until": "1h", "target": "Build", "wake": "Build changes",
					"condition": map[string]any{"machine": "server", "command": "gh run list", "trigger": "changed"},
				},
			})
			var id string
			for i := range count {
				todoID, worker := spawnSupervisedTodo(t, svc, devs, fmt.Sprintf("Watch build %d", i))
				if res := callAgentMCP(t, svc, "server", worker, "report_to_supervisor", args); res.IsError {
					t.Fatalf("park %s: %+v", todoID, res)
				}
				id = todoID
			}
			// One manual check must drain the backlog without another request or tick.
			body := fmt.Sprintf(`{"park_at":%q}`, watchParkAtFromTodo(t, svc, id).Format(time.RFC3339Nano))
			rec := doHTTP(t, svc, http.MethodPost, "/api/v1/todos/"+id+"/watch/check", "full", body)
			if rec.Code != http.StatusAccepted {
				t.Fatal(rec.Code, rec.Body.String())
			}
			waitUntilTrue(t, "all watches finished", func() bool { return st.finishes() == count })
			st.mu.Lock()
			defer st.mu.Unlock()
			for _, row := range st.rows {
				if !row.LeaseUntil.IsZero() || !row.NextAt.After(time.Now()) {
					t.Fatalf("watch %s still leased or due", row.TodoID)
				}
			}
		})
	}
}

func TestAutonomousParkWatchExecutionSweepManualAndRevertToGuided(t *testing.T) {
	ctx := context.Background()
	svc, st, devs, logs, _ := seedParkWatchService(t, settings.OrchestrationAutonomous, false)

	todoID, _ := spawnSupervisedTodo(t, svc, devs, "Verify deployment job 42")
	helperID, _ := spawnSupervisedTodo(t, svc, devs, "Low-risk watch helper")

	const highCmd = "custom-cli jobs get 42"
	const lowCmd = "gh run list"
	until := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)

	reviewArgs := mustJSON(t, map[string]any{
		"todo_id":    todoID,
		"verdict":    "parked",
		"waiting_on": "external_event",
		"until":      until,
		"reason":     "Waiting for job 42 to finish",
		"evidence": map[string]any{
			"kind":       "watch",
			"target":     "Job 42",
			"wake":       "Job 42 output changes",
			"next_actor": "external",
			"watch": map[string]any{
				"machine":    "server",
				"command":    highCmd,
				"trigger":    "changed",
				"interval_s": 60,
				"timeout_s":  10,
			},
		},
	})
	res := svc.Tool(ctx, assistant.ToolCall{
		Name:      "task_review",
		MachineID: "server",
		SessionID: "main-sess",
		Arguments: reviewArgs,
	})
	if res.IsError {
		t.Fatalf("task_review park watch failed: %+v", res)
	}

	// Security invariant: autonomous admission must NOT persist an exact grant in park_watch_approvals.
	if st.grantCount() != 0 {
		t.Fatalf("autonomous admission persisted %d permanent park_watch_approvals grants, want 0", st.grantCount())
	}
	if audits := parkWatchAuditCount(t, svc); audits != 1 {
		t.Fatalf("autonomous admission audit count = %d, want 1", audits)
	}

	// Wait for the initial sweep triggered by task_review to run the command (1 preflight + 1 sweep = 2)
	// and publish the baseline observation onto the todo before triggering a manual re-check.
	parkAt := watchParkAtFromTodo(t, svc, todoID)
	waitUntilTrue(t, "initial autonomous sweep executes watch and records baseline observation", func() bool {
		row, ok := st.rowFor(todoID, parkAt)
		if !ok || devs.calls(highCmd) < 2 {
			return false
		}
		var obs db.ParkWatchObservation
		if json.Unmarshal(row.Observation, &obs) != nil || obs.CheckedAt.IsZero() || obs.Baseline == "" || !row.NextAt.After(time.Now().UTC()) {
			return false
		}
		item := fetchTodoView(t, svc, todoID)
		sup, _ := item["supervision"].(map[string]any)
		parked, _ := sup["parked"].(map[string]any)
		return parked["watch_observation"] != nil
	})
	if audits := parkWatchAuditCount(t, svc); audits != 1 {
		t.Fatalf("periodic sweep wrote duplicate audit records: count=%d, want 1", audits)
	}

	// Manual "Check now" (POST /api/v1/todos/{id}/watch/check) with changed output must execute, record hit, and wake review.
	devs.setOutput(strings.Repeat("b", 64), "completed", 0)
	requestManualWatchCheckUntil(t, svc, todoID, parkAt, "manual watch/check detects change and wakes todo to pending", func() bool {
		if devs.calls(highCmd) < 3 {
			return false
		}
		row, ok := st.rowFor(todoID, parkAt)
		if !ok || row.WakeKey == "" {
			return false
		}
		item := fetchTodoView(t, svc, todoID)
		sup, _ := item["supervision"].(map[string]any)
		return sup["state"] == "pending_review"
	})
	if audits := parkWatchAuditCount(t, svc); audits != 1 {
		t.Fatalf("manual watch/check wrote duplicate audit records: count=%d, want 1", audits)
	}

	// Re-park a fresh round under autonomous, then switch policy back to guided: execution must stop immediately.
	const highCmd2 = "custom-cli jobs get 43"
	devs.setOutput(strings.Repeat("c", 64), "queued", 0)
	reviewArgs2 := mustJSON(t, map[string]any{
		"todo_id":    todoID,
		"verdict":    "parked",
		"waiting_on": "external_event",
		"until":      until,
		"reason":     "Waiting for job 43 to finish",
		"evidence": map[string]any{
			"kind":       "watch",
			"target":     "Job 43",
			"wake":       "Job 43 output changes",
			"next_actor": "external",
			"watch": map[string]any{
				"machine":    "server",
				"command":    highCmd2,
				"trigger":    "changed",
				"interval_s": 60,
				"timeout_s":  10,
			},
		},
	})
	if res := svc.Tool(ctx, assistant.ToolCall{Name: "task_review", MachineID: "server", SessionID: "main-sess", Arguments: reviewArgs2}); res.IsError {
		t.Fatalf("second park watch failed: %+v", res)
	}
	parkAt2 := watchParkAtFromTodo(t, svc, todoID)
	waitUntilTrue(t, "second round baseline execution", func() bool { return devs.calls(highCmd2) >= 2 })
	callsBeforeGuided := devs.calls(highCmd2)

	// Switch back to guided while park_watch_auto_approve remains false and no exact approval exists.
	setOrchestrationTier(t, st, settings.OrchestrationGuided, false)

	// Manual "Check now" must fail loudly with 403 Forbidden (never a false 202 Accepted).
	checkBody2 := fmt.Sprintf(`{"park_at":%q}`, parkAt2.Format(time.RFC3339Nano))
	rec := doHTTP(t, svc, http.MethodPost, "/api/v1/todos/"+todoID+"/watch/check", "full", checkBody2)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("manual watch/check after revert to guided = %d %s, want 403", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "requires approval") {
		t.Fatalf("expected localized approval message, got %q", rec.Body.String())
	}
	if devs.calls(highCmd2) != callsBeforeGuided {
		t.Fatalf("refused manual watch/check executed command: calls=%d want=%d", devs.calls(highCmd2), callsBeforeGuided)
	}
	if !logs.has("manual watch check refused (policy_not_autonomous)") {
		t.Fatalf("expected refusal log for policy_not_autonomous")
	}

	// Drive a real sweepParkWatches pass while the high-risk watch is due under guided:
	// checkParkWatch must skip execution, log clearly, and release its lease + advance NextAt.
	helperArgs := mustJSON(t, map[string]any{
		"todo_id":    helperID,
		"verdict":    "parked",
		"waiting_on": "external_event",
		"until":      until,
		"reason":     "Low-risk helper watch",
		"evidence": map[string]any{
			"kind":       "watch",
			"target":     "CI run",
			"wake":       "Run changes",
			"next_actor": "external",
			"watch": map[string]any{
				"machine":    "server",
				"command":    lowCmd,
				"trigger":    "changed",
				"interval_s": 60,
				"timeout_s":  10,
			},
		},
	})
	if res := svc.Tool(ctx, assistant.ToolCall{Name: "task_review", MachineID: "server", SessionID: "main-sess", Arguments: helperArgs}); res.IsError {
		t.Fatalf("helper low-risk park failed: %+v", res)
	}
	helperParkAt := watchParkAtFromTodo(t, svc, helperID)
	waitUntilTrue(t, "helper low-risk watch baseline", func() bool {
		if devs.calls(lowCmd) < 2 {
			return false
		}
		item := fetchTodoView(t, svc, helperID)
		sup, _ := item["supervision"].(map[string]any)
		parked, _ := sup["parked"].(map[string]any)
		return parked["watch_observation"] != nil
	})

	// Make todoID's high-risk watch due again, then trigger sweep via the low-risk helper's watch/check.
	st.makeDue(todoID, parkAt2, time.Now().UTC().Add(-time.Second))
	finishesBefore := st.finishes()
	requestManualWatchCheckUntil(t, svc, helperID, helperParkAt, "guided sweep skips high-risk watch with log and releases lease", func() bool {
		return logs.has("watch execution skipped (policy_not_autonomous)") && st.finishes() >= finishesBefore+2
	})
	if devs.calls(highCmd2) != callsBeforeGuided {
		t.Fatalf("guided sweep executed high-risk watch: calls=%d want=%d", devs.calls(highCmd2), callsBeforeGuided)
	}
	skippedRow, ok := st.rowFor(todoID, parkAt2)
	if !ok || !skippedRow.LeaseUntil.IsZero() || !skippedRow.NextAt.After(time.Now().UTC()) {
		t.Fatalf("skipped row did not release lease and advance NextAt: %+v", skippedRow)
	}

	// Re-enabling autonomous immediately lets manual watch/check execute without waiting on a stale 3m lease.
	setOrchestrationTier(t, st, settings.OrchestrationAutonomous, false)
	requestManualWatchCheckUntil(t, svc, todoID, parkAt2, "watch executes immediately after re-enabling autonomous", func() bool {
		return devs.calls(highCmd2) >= callsBeforeGuided+1
	})
}

func TestAutonomousParkWatchAgentRecordedByAndRevert(t *testing.T) {
	svc, st, devs, _, _ := seedParkWatchService(t, settings.OrchestrationAutonomous, false)

	todoID, workerSess := spawnSupervisedTodo(t, svc, devs, "Deploy service 99")
	const agentCmd = "custom-cli deploy status 99"

	reportArgs := mustJSON(t, map[string]any{
		"kind": "blocked",
		"text": "Waiting for deployment 99",
		"watch": map[string]any{
			"until":  "1h",
			"target": "Deployment 99",
			"wake":   "Deployment finishes",
			"condition": map[string]any{
				"machine":    "server",
				"command":    agentCmd,
				"trigger":    "changed",
				"interval_s": 60,
				"timeout_s":  10,
			},
		},
	})
	res := callAgentMCP(t, svc, "server", workerSess, "report_to_supervisor", reportArgs)
	if res.IsError {
		t.Fatalf("report_to_supervisor watch failed: %+v", res)
	}
	if st.grantCount() != 0 {
		t.Fatalf("agent autonomous watch persisted permanent grant: %d", st.grantCount())
	}

	parkAt := watchParkAtFromTodo(t, svc, todoID)
	callsAfterAdmit := devs.calls(agentCmd)
	rec := doHTTP(t, svc, http.MethodPost, "/api/v1/todos/"+todoID+"/watch/check", "full", fmt.Sprintf(`{"park_at":%q}`, parkAt.Format(time.RFC3339Nano)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("agent watch manual check under autonomous = %d %s, want 202", rec.Code, rec.Body.String())
	}
	waitUntilTrue(t, "agent watch executes under autonomous", func() bool {
		row, ok := st.rowFor(todoID, parkAt)
		if !ok || devs.calls(agentCmd) <= callsAfterAdmit {
			return false
		}
		var obs db.ParkWatchObservation
		return json.Unmarshal(row.Observation, &obs) == nil && !obs.CheckedAt.IsZero()
	})

	// Switching to guided must immediately deny manual check.
	setOrchestrationTier(t, st, settings.OrchestrationGuided, false)
	rec = doHTTP(t, svc, http.MethodPost, "/api/v1/todos/"+todoID+"/watch/check", "full", fmt.Sprintf(`{"park_at":%q}`, parkAt.Format(time.RFC3339Nano)))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("agent watch manual check under guided = %d %s, want 403", rec.Code, rec.Body.String())
	}
}

func TestAutonomousParkWatchWaitUntilAgentWaitAndRevert(t *testing.T) {
	svc, st, devs, _, _ := seedParkWatchService(t, settings.OrchestrationAutonomous, false)
	if err := st.PutSetting(context.Background(), "assistant", map[string]any{
		"machine_id":              "server",
		"main":                    "main-sess",
		"leaders":                 []string{"lead-sess"},
		"orchestration_policy":    settings.OrchestrationAutonomous,
		"park_watch_auto_approve": false,
		"wait_until":              true,
	}); err != nil {
		t.Fatal(err)
	}

	todoID, workerSess := spawnSupervisedTodo(t, svc, devs, "Wait for build 101")
	const waitCmd = "custom-cli build status 101"
	waitArgs := mustJSON(t, map[string]any{
		"reason": "Waiting for build 101 to finish",
		"until":  "1h",
		"target": "Build 101",
		"watch": map[string]any{
			"machine":    "server",
			"command":    waitCmd,
			"trigger":    "changed",
			"interval_s": 60,
			"timeout_s":  10,
		},
	})
	res := callAgentMCP(t, svc, "server", workerSess, "wait_until", waitArgs)
	if res.IsError {
		t.Fatalf("wait_until watch failed: %+v", res)
	}
	if st.grantCount() != 0 {
		t.Fatalf("wait_until autonomous watch persisted permanent grant: %d", st.grantCount())
	}

	parkAt := watchParkAtFromTodo(t, svc, todoID)
	callsAfterAdmit := devs.calls(waitCmd)
	rec := doHTTP(t, svc, http.MethodPost, "/api/v1/todos/"+todoID+"/watch/check", "full", fmt.Sprintf(`{"park_at":%q}`, parkAt.Format(time.RFC3339Nano)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("wait_until watch manual check under autonomous = %d %s, want 202", rec.Code, rec.Body.String())
	}
	waitUntilTrue(t, "wait_until AgentWait watch executes under autonomous", func() bool {
		row, ok := st.rowFor(todoID, parkAt)
		if !ok || devs.calls(waitCmd) <= callsAfterAdmit {
			return false
		}
		var obs db.ParkWatchObservation
		return json.Unmarshal(row.Observation, &obs) == nil && !obs.CheckedAt.IsZero()
	})

	setOrchestrationTier(t, st, settings.OrchestrationGuided, false)
	rec = doHTTP(t, svc, http.MethodPost, "/api/v1/todos/"+todoID+"/watch/check", "full", fmt.Sprintf(`{"park_at":%q}`, parkAt.Format(time.RFC3339Nano)))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("wait_until watch manual check under guided = %d %s, want 403", rec.Code, rec.Body.String())
	}
}

func TestAutonomousParkWatchForbiddenAndStoreErrorFailClosed(t *testing.T) {
	ctx := context.Background()
	svc, st, devs, logs, _ := seedParkWatchService(t, settings.OrchestrationAutonomous, false)

	todoID, _ := spawnSupervisedTodo(t, svc, devs, "Verify policy fail-closed")
	until := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)

	// 1. Forbidden command is always refused at admission even under autonomous.
	forbidArgs := mustJSON(t, map[string]any{
		"todo_id":    todoID,
		"verdict":    "parked",
		"waiting_on": "external_event",
		"until":      until,
		"reason":     "Try forbidden read",
		"evidence": map[string]any{
			"kind":       "watch",
			"target":     "Secret file",
			"wake":       "Never",
			"next_actor": "external",
			"watch": map[string]any{
				"machine":    "server",
				"command":    "cat .persona/hub.json",
				"trigger":    "changed",
				"interval_s": 60,
				"timeout_s":  10,
			},
		},
	})
	if res := svc.Tool(ctx, assistant.ToolCall{Name: "task_review", MachineID: "server", SessionID: "main-sess", Arguments: forbidArgs}); !res.IsError || !strings.Contains(res.Content[0].Text, "forbidden") {
		t.Fatalf("forbidden watch unexpectedly admitted: %+v", res)
	}
	if devs.calls("cat .persona/hub.json") != 0 {
		t.Fatalf("forbidden watch command executed")
	}

	// 2. Park a valid high-risk watch, then inject an approval store error: manual watch/check must fail with 500
	// (never false 202), and background sweep must log and skip without executing.
	const cmd = "custom-cli jobs get 88"
	validArgs := mustJSON(t, map[string]any{
		"todo_id":    todoID,
		"verdict":    "parked",
		"waiting_on": "external_event",
		"until":      until,
		"reason":     "Wait for job 88",
		"evidence": map[string]any{
			"kind":       "watch",
			"target":     "Job 88",
			"wake":       "Changes",
			"next_actor": "external",
			"watch": map[string]any{
				"machine":    "server",
				"command":    cmd,
				"trigger":    "changed",
				"interval_s": 60,
				"timeout_s":  10,
			},
		},
	})
	if res := svc.Tool(ctx, assistant.ToolCall{Name: "task_review", MachineID: "server", SessionID: "main-sess", Arguments: validArgs}); res.IsError {
		t.Fatalf("park watch failed: %+v", res)
	}
	parkAt := watchParkAtFromTodo(t, svc, todoID)
	waitUntilTrue(t, "baseline execution", func() bool { return devs.calls(cmd) >= 2 })
	callsBeforeErr := devs.calls(cmd)

	st.setApprovedErr(errors.New("approval table unavailable"))
	defer st.setApprovedErr(nil)
	rec := doHTTP(t, svc, http.MethodPost, "/api/v1/todos/"+todoID+"/watch/check", "full", fmt.Sprintf(`{"park_at":%q}`, parkAt.Format(time.RFC3339Nano)))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("store error manual watch/check = %d %s, want 500", rec.Code, rec.Body.String())
	}
	if devs.calls(cmd) != callsBeforeErr {
		t.Fatalf("watch executed despite approval store error: calls=%d want=%d", devs.calls(cmd), callsBeforeErr)
	}
	if !logs.has("manual watch check authorization failed (approval_store_error)") {
		t.Fatalf("expected approval_store_error log")
	}
}
