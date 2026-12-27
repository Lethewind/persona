package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type omissionGuardDevices struct {
	*reconnectSyncDevices
	onCall     func(ctx context.Context, machine, method string, params json.RawMessage) (json.RawMessage, error)
	onSnapshot func(machine string)
}

func (d *omissionGuardDevices) AtomicSessionsSnapshot(dst []proto.Session, id string) ([]proto.Session, bool, bool) {
	if d.onSnapshot != nil {
		d.onSnapshot(id)
	}
	return d.reconnectSyncDevices.AtomicSessionsSnapshot(dst, id)
}

func (d *omissionGuardDevices) CallNode(ctx context.Context, machine, method string, params json.RawMessage) (json.RawMessage, error) {
	if d.onCall != nil {
		return d.onCall(ctx, machine, method, params)
	}
	return d.reconnectSyncDevices.CallNode(ctx, machine, method, params)
}

func (d *omissionGuardDevices) Request(ctx context.Context, method string, raw json.RawMessage) (any, bool, error) {
	if method != devicewire.MethodCall && method != devicewire.MethodRetireCall {
		return d.reconnectSyncDevices.Request(ctx, method, raw)
	}
	var p devicewire.NodeCall
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, true, err
	}
	out, err := d.CallNode(ctx, p.MachineID, p.Method, p.Params)
	return out, true, err
}

type omissionGuardHub struct {
	*reconnectCaptureHub
	devices []assistant.Device
}

func (h *omissionGuardHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method == assistantwire.DeviceDevicesList {
		return json.Marshal(map[string]any{"devices": h.devices})
	}
	return h.reconnectCaptureHub.DeviceCall(ctx, call)
}

func toolResultText(res proto.ToolResult) string {
	var b strings.Builder
	for _, block := range res.Content {
		b.WriteString(block.Text)
	}
	return b.String()
}

func startLocalBusTestServer(t *testing.T, devices []assistant.Device) (string, <-chan *rpc.Peer, *atomic.Bool) {
	t.Helper()
	var omitDevices atomic.Bool
	ready := make(chan *rpc.Peer, 4)
	mux := http.NewServeMux()
	mux.HandleFunc(bus.Path, func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		conn := bus.NewConn(r.Context(), ws)
		peer := rpc.New("test-hub", conn)
		peer.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
			switch method {
			case assistantwire.MethodHello:
				return map[string]any{"owner": "owner", "sessions_patch": true, "incomplete_sessions": true}, nil
			case assistantwire.MethodDevice:
				var dc assistant.DeviceCall
				if json.Unmarshal(params, &dc) == nil && dc.Method == assistantwire.DeviceDevicesList {
					if omitDevices.Load() {
						return map[string]any{"devices": []assistant.Device{}}, nil
					}
					return map[string]any{"devices": devices}, nil
				}
				return map[string]any{}, nil
			default:
				return map[string]any{}, nil
			}
		}
		select {
		case ready <- peer:
		case <-r.Context().Done():
			return
		}
		_ = peer.Serve(r.Context(), conn)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL, ready, &omitDevices
}

func TestAgentReadProbeFailsClosedOnIncompleteSessionsList(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	gen := new(byte)
	baseDevs := &reconnectSyncDevices{
		nodes: map[string]*reconnectSyncNode{
			"box": {
				generation: gen,
				connected:  now.Add(-5 * time.Minute),
				sessions: []proto.Session{
					{MachineID: "box", SessionID: "other-live", Agent: "claude", Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: now},
				},
			},
		},
	}

	probeIncomplete := true
	probeCalls := 0
	devs := &omissionGuardDevices{
		reconnectSyncDevices: baseDevs,
		onCall: func(_ context.Context, _ string, method string, _ json.RawMessage) (json.RawMessage, error) {
			if method == assistantwire.DeviceSessionsList {
				probeCalls++
				payload := map[string]any{"sessions": []proto.Session{{SessionID: "other-live", Agent: "claude"}}}
				if probeIncomplete {
					payload["incomplete"] = true
				}
				return json.Marshal(payload)
			}
			return json.RawMessage(`{}`), nil
		},
	}
	hub := &omissionGuardHub{
		reconnectCaptureHub: &reconnectCaptureHub{epoch: new(byte), incompleteSessions: true},
		devices:             []assistant.Device{{ID: "box", Name: "box", Online: true, Reachable: true}},
	}
	st := &platformtest.MemStore{}
	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Devices: devs,
		Store:   func() assistant.Store { return st },
		Logf:    func(string, ...any) {},
	})

	// 1. While the cached device snapshot itself is incomplete, PhysicalSessionUnlisted fails closed
	//    without calling the node or claiming confirmed absence.
	baseDevs.mu.Lock()
	baseDevs.nodes["box"].incomplete = true
	baseDevs.mu.Unlock()
	res := svc.Tool(t.Context(), assistant.ToolCall{
		Name:      "agent_read",
		Arguments: json.RawMessage(`{"machine":"box","session_id":"active-worker-1"}`),
	})
	text := toolResultText(res)
	if !res.IsError || !strings.Contains(text, "live status is unknown") || probeCalls != 0 {
		t.Fatalf("agent_read on incomplete cached snapshot = (err=%v, probes=%d, text=%q), want unknown with 0 probes",
			res.IsError, probeCalls, text)
	}

	// 2. When cached snapshot is complete but live node sessions.list fallback replies incomplete=true,
	//    probeUnlistedSession must still return unknown rather than "no agent".
	baseDevs.mu.Lock()
	baseDevs.nodes["box"].incomplete = false
	baseDevs.mu.Unlock()
	res = svc.Tool(t.Context(), assistant.ToolCall{
		Name:      "agent_read",
		Arguments: json.RawMessage(`{"machine":"box","session_id":"active-worker-1"}`),
	})
	text = toolResultText(res)
	if !res.IsError || !strings.Contains(text, "live status is unknown") || probeCalls != 1 {
		t.Fatalf("agent_read on incomplete node probe = (err=%v, probes=%d, text=%q), want unknown with 1 probe",
			res.IsError, probeCalls, text)
	}

	// 3. Once the live node returns a complete sessions.list omitting the session, absence is confirmed.
	probeIncomplete = false
	res = svc.Tool(t.Context(), assistant.ToolCall{
		Name:      "agent_read",
		Arguments: json.RawMessage(`{"machine":"box","session_id":"active-worker-1"}`),
	})
	text = toolResultText(res)
	if !res.IsError || !strings.Contains(text, "no agent active-worker-1") || probeCalls != 2 {
		t.Fatalf("agent_read on complete absent probe = (err=%v, probes=%d, text=%q), want confirmed missing with 2 probes",
			res.IsError, probeCalls, text)
	}
}

func waitUntilCondition(t *testing.T, timeout time.Duration, cond func() bool, desc string) {
	t.Helper()
	if cond() {
		return
	}
	ticker := time.NewTicker(15 * time.Millisecond)
	defer ticker.Stop()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case <-ticker.C:
			if cond() {
				return
			}
		case <-timer.C:
			t.Fatalf("timed out waiting for %s", desc)
		}
	}
}

func TestOrphanWatchFailsClosedOnIncompleteSnapshotAndReusesFallback(t *testing.T) {
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip(dbtest.Env + " is required for orphanWatch integration test")
	}
	now := time.Now().UTC().Truncate(time.Second)
	gen := new(byte)
	baseDevs := &reconnectSyncDevices{
		nodes: map[string]*reconnectSyncNode{
			"box": {
				generation: gen,
				connected:  now.Add(-5 * time.Minute),
				incomplete: true,
				sessions: []proto.Session{
					{MachineID: "box", SessionID: "other-live", Agent: "claude", Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: now},
				},
			},
		},
	}

	var probeMu sync.Mutex
	probeMode := "incomplete"
	var probeCalls atomic.Int32
	var snapshotReads atomic.Int32
	devs := &omissionGuardDevices{
		reconnectSyncDevices: baseDevs,
		onSnapshot: func(machine string) {
			if machine == "box" {
				snapshotReads.Add(1)
			}
		},
		onCall: func(_ context.Context, _ string, method string, _ json.RawMessage) (json.RawMessage, error) {
			if method != assistantwire.DeviceSessionsList {
				return json.RawMessage(`{}`), nil
			}
			probeCalls.Add(1)
			probeMu.Lock()
			mode := probeMode
			probeMu.Unlock()
			switch mode {
			case "error":
				return nil, errors.New("probe timeout")
			case "one_live_one_gone":
				return json.Marshal(map[string]any{
					"sessions": []proto.Session{{SessionID: "worker-alive-1", Agent: "claude", Status: proto.StatusWorking}},
				})
			default:
				return json.RawMessage(`{"sessions":[],"incomplete":true}`), nil
			}
		},
	}

	hubURL, _, omitDevices := startLocalBusTestServer(t, []assistant.Device{{ID: "box", Name: "box", Online: true, Reachable: true}})
	bh := assistant.NewBusHub(assistant.BusOptions{Hub: hubURL, Token: "jb_test", Devices: devs, Backoff: 10 * time.Millisecond})
	st, err := db.Open(t.Context(), dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.TruncateForTest(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(t.Context(), "assistant", map[string]any{"main": "main"}); err != nil {
		t.Fatal(err)
	}
	opts := assistant.Options{
		Hub:     bh,
		Devices: devs,
		Store:   func() assistant.Store { return st },
		Logf:    func(string, ...any) {},
		Modules: []modapi.Module{},
	}
	opts.TaskTimings.CloseEvery = 20 * time.Millisecond
	svc := assistant.New(opts)

	for _, row := range []db.TodoSupervisionRow{
		{TodoID: "todo_review", Supervisor: "main", UpdatedAt: now},
		{TodoID: "todo_check", Supervisor: "main", State: "user_check", UpdatedAt: now},
	} {
		if err := st.CreateTodo(t.Context(), db.TodoRow{ID: row.TodoID, Title: row.TodoID, Origin: "main", CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
		if err := st.PutTodoSupervision(t.Context(), row); err != nil {
			t.Fatal(err)
		}
		if _, err := st.LinkTodoAgent(t.Context(), row.TodoID, "box", row.TodoID, "Worker", "/repo", "claude", "", now); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- bh.Run(ctx, svc) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	if err := bh.WaitConnected(ctx); err != nil {
		t.Fatalf("WaitConnected: %v", err)
	}

	seedTodo := func(id, sid string) {
		t.Helper()
		_, err := svc.CommitInboxTask(ctx, db.TodoRow{ID: id, Title: "Task " + id, CreatedAt: now, UpdatedAt: now}, func(ctx context.Context, row db.TodoRow) error {
			return st.CreateTodo(ctx, row)
		})
		if err != nil {
			t.Fatalf("CommitInboxTask(%s): %v", id, err)
		}
		if err := svc.LinkTodoAgent(ctx, id, "box", sid, "Worker", "/repo", "claude"); err != nil {
			t.Fatalf("LinkTodoAgent(%s): %v", id, err)
		}
	}
	seedTodo("todo_alive", "worker-alive-1")
	seedTodo("todo_gone", "worker-gone-2")

	readOrphans := func() map[string]*assistant.TodoOrphan {
		t.Helper()
		rec := httptest.NewRecorder()
		svc.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/todos", nil))
		var resp struct {
			Todos []struct {
				ID       string                `json:"id"`
				Orphaned *assistant.TodoOrphan `json:"orphaned"`
			} `json:"todos"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &resp) != nil {
			t.Fatalf("GET /api/v1/todos: %d %s", rec.Code, rec.Body.String())
		}
		out := map[string]*assistant.TodoOrphan{}
		for _, item := range resp.Todos {
			out[item.ID] = item.Orphaned
		}
		return out
	}

	// 1. Incomplete local snapshot: localFleetDeviceCall(DeviceSessionsList) propagates incomplete=true,
	//    so orphanWatch fails closed with 0 probes and marks neither todo orphaned.
	_ = readOrphans()
	beforeReads := snapshotReads.Load()
	waitUntilCondition(t, 2*time.Second, func() bool { return snapshotReads.Load() >= beforeReads+2 }, "incomplete orphanWatch passes")
	orphans := readOrphans()
	if orphans["todo_alive"] != nil || orphans["todo_gone"] != nil || probeCalls.Load() != 0 {
		t.Fatalf("incomplete snapshot: orphans=%+v probes=%d, want neither orphaned and 0 probes", orphans, probeCalls.Load())
	}

	// 2. Complete snapshot + failing node probe: circuit breaker trips per pass so neither todo is orphaned.
	probeMu.Lock()
	probeMode = "error"
	probeMu.Unlock()
	baseDevs.mu.Lock()
	baseDevs.nodes["box"].incomplete = false
	baseDevs.mu.Unlock()
	waitUntilCondition(t, 2*time.Second, func() bool { return probeCalls.Load() >= 1 }, "failing probe after snapshot became complete")
	orphans = readOrphans()
	if orphans["todo_alive"] != nil || orphans["todo_gone"] != nil {
		t.Fatalf("failing probe should keep both todos non-orphaned, got %+v", orphans)
	}

	// 3. Complete snapshot + legacy sessions.list fallback returning worker-alive-1 only:
	//    todo_gone becomes orphaned(reason="closed"), while todo_alive stays non-orphaned.
	probeMu.Lock()
	probeMode = "one_live_one_gone"
	probeMu.Unlock()
	// The working and owner-check controls keep their confirmed closures throughout both gaps.
	isClosed := func(o *assistant.TodoOrphan) bool { return o != nil && o.Reason == "closed" }
	wantReview := func(stage string, closed bool) {
		t.Helper()
		waitUntilCondition(t, 3*time.Second, func() bool {
			orphans = readOrphans()
			got, ok := orphans["todo_review"]
			return ok && isClosed(orphans["todo_gone"]) && isClosed(orphans["todo_check"]) &&
				(closed && isClosed(got) || !closed && got == nil)
		}, stage)
	}
	wantReview("confirmed closed workers", true)
	if orphans["todo_alive"] != nil {
		t.Fatalf("todo_alive unexpectedly orphaned = %+v", orphans["todo_alive"])
	}

	// 4. An incomplete session snapshot preserves the finding until the task enters review.
	worker := assistant.SessionRef{MachineID: "box", SessionID: "todo_review"}
	baseDevs.mu.Lock()
	baseDevs.nodes["box"].incomplete = true
	baseDevs.mu.Unlock()
	beforeReads = snapshotReads.Load()
	waitUntilCondition(t, 2*time.Second, func() bool { return snapshotReads.Load() >= beforeReads+2 }, "incomplete snapshot after closure")
	wantReview("working task keeps the last finding", true)

	rec := httptest.NewRecorder()
	run := `{"source":"runner","run_id":"checks","status":"done","updated_at":"2026-01-02T03:04:05Z"}`
	svc.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodPut, "/api/v1/todos/todo_review/external-run", strings.NewReader(run)))
	if rec.Code != http.StatusOK {
		t.Fatalf("finish run: %d %s", rec.Code, rec.Body.String())
	}
	wantReview("pending review clears the stale finding", false)
	svc.TurnStarted(ctx, worker)
	baseDevs.mu.Lock()
	baseDevs.nodes["box"].incomplete = false
	baseDevs.nodes["box"].sessions = append(baseDevs.nodes["box"].sessions, proto.Session{
		MachineID: worker.MachineID, SessionID: worker.SessionID, Agent: "claude", Status: proto.StatusOffline, State: proto.StateOffline,
	})
	baseDevs.mu.Unlock()
	wantReview("resumed worker confirmed closed again", true)

	// 5. The node can confirm the worker stopped even while the hub omits its device inventory.
	omitDevices.Store(true)
	park := json.RawMessage(`{"todo_id":"todo_review","verdict":"parked","waiting_on":"external_event","until":"3d","reason":"Queue full",
		"evidence":{"kind":"external_event","next_actor":"external","target":"test queue","url":"https://example.com/queue/1","wake":"A slot opens"}}`)
	res := svc.Tool(ctx, assistant.ToolCall{MachineID: "server", SessionID: "main", Name: "task_review", Arguments: park})
	if res.IsError {
		t.Fatal(toolResultText(res))
	}
	wantReview("parking clears the stale finding without a device inventory", false)
	svc.TurnStarted(ctx, worker)
	omitDevices.Store(false)
	wantReview("closed again after parking", true)
}

func TestLogicalDevicesRequestWiringThroughBusHub(t *testing.T) {
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip(dbtest.Env + " is required for LogicalDevices BusHub wiring test")
	}
	now := time.Now().UTC().Truncate(time.Second)
	const sid = "3cc4dd5e-6ff7-4890-abcd-ef0123456789"
	const aliasID = "alias-worker-3cc4"

	baseDevs := &reconnectSyncDevices{
		nodes: map[string]*reconnectSyncNode{
			"box": {
				generation: new(byte),
				connected:  now.Add(-5 * time.Minute),
				sessions:   []proto.Session{},
			},
		},
	}

	var mu sync.Mutex
	stopReply := json.RawMessage(`{"stopped":false,"closed":false}`)
	devs := &omissionGuardDevices{
		reconnectSyncDevices: baseDevs,
		onCall: func(_ context.Context, _ string, method string, _ json.RawMessage) (json.RawMessage, error) {
			if method == "session.start" {
				s := proto.Session{
					MachineID:        "box",
					SessionID:        sid,
					Agent:            "claude",
					Cwd:              "/workspace/repo",
					Status:           proto.StatusWorking,
					State:            proto.StateWorking,
					Starting:         true,
					StartedByPersona: true,
					UpdatedAt:        now,
				}
				s.SetAliases([]string{aliasID})
				return json.Marshal(map[string]any{"session": s})
			}
			mu.Lock()
			reply := stopReply
			mu.Unlock()
			return reply, nil
		},
	}

	hubURL, peerReady, _ := startLocalBusTestServer(t, []assistant.Device{{ID: "box", Name: "box", Online: true, Reachable: true}})
	bh := assistant.NewBusHub(assistant.BusOptions{Hub: hubURL, Token: "jb_test", Devices: devs, Backoff: 10 * time.Millisecond})
	st, err := db.Open(t.Context(), dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.TruncateForTest(t.Context()); err != nil {
		t.Fatal(err)
	}
	svc := assistant.New(assistant.Options{
		Hub:     bh,
		Devices: devs,
		Store:   func() assistant.Store { return st },
		Logf:    func(string, ...any) {},
		Modules: []modapi.Module{},
	})

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- bh.Serve(ctx, svc) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	var peer *rpc.Peer
	select {
	case peer = <-peerReady:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for hub bus peer")
	}
	if err := bh.WaitConnected(ctx); err != nil {
		t.Fatalf("WaitConnected: %v", err)
	}

	callBus := func(rpcMethod, nodeMethod string, params any) {
		t.Helper()
		pRaw, _ := json.Marshal(params)
		var out json.RawMessage
		if err := peer.Call(ctx, rpcMethod, devicewire.NodeCall{MachineID: "box", Method: nodeMethod, Params: pRaw}, &out); err != nil {
			t.Fatalf("peer.Call(%s/%s): %v", rpcMethod, nodeMethod, err)
		}
	}

	// 1. Hub routes session.start via devices.call -> logicalDevices.Request records recent start.
	callBus(devicewire.MethodCall, "session.start", map[string]any{"cwd": "/workspace/repo"})
	listText := toolResultText(svc.Tool(ctx, assistant.ToolCall{
		Name:      "agents_list",
		Arguments: json.RawMessage(`{"machine":"box"}`),
	}))
	if !strings.Contains(listText, sid[:8]) {
		t.Fatalf("agents_list after devices.call(session.start) missed %s:\n%s", sid, listText)
	}

	// 2. Guarded stop returning stopped=false keeps the recent-start entry visible.
	callBus(devicewire.MethodRetireCall, nodeproto.RetireGuarded, map[string]any{"session_id": aliasID})
	listText = toolResultText(svc.Tool(ctx, assistant.ToolCall{
		Name:      "agents_list",
		Arguments: json.RawMessage(`{"machine":"box"}`),
	}))
	if !strings.Contains(listText, sid[:8]) {
		t.Fatalf("agents_list after refused retire_guarded lost %s:\n%s", sid, listText)
	}

	// 3. Guarded stop returning stopped=true via alias clears the recent-start entry.
	mu.Lock()
	stopReply = json.RawMessage(`{"stopped":true,"closed":false}`)
	mu.Unlock()
	callBus(devicewire.MethodRetireCall, nodeproto.RetireGuarded, map[string]any{"session_id": aliasID})
	listText = toolResultText(svc.Tool(ctx, assistant.ToolCall{
		Name:      "agents_list",
		Arguments: json.RawMessage(`{"machine":"box"}`),
	}))
	if strings.Contains(listText, sid[:8]) {
		t.Fatalf("agents_list after confirmed retire_guarded still listed %s:\n%s", sid, listText)
	}

	// 4. session.stop via devices.call also clears retained entries immediately.
	callBus(devicewire.MethodCall, "session.start", map[string]any{"cwd": "/workspace/repo"})
	callBus(devicewire.MethodCall, "session.stop", map[string]any{"session_id": aliasID})
	listText = toolResultText(svc.Tool(ctx, assistant.ToolCall{
		Name:      "agents_list",
		Arguments: json.RawMessage(`{"machine":"box"}`),
	}))
	if strings.Contains(listText, sid[:8]) {
		t.Fatalf("agents_list after devices.call(session.stop) still listed %s:\n%s", sid, listText)
	}
}
