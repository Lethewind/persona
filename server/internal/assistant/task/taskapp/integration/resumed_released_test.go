package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/noderecovery"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

type resumedReleasedStore struct {
	*waitUntilIntegrationStore
	hookMu    sync.Mutex
	onSetting func(key string)
}

func (s *resumedReleasedStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	s.hookMu.Lock()
	fn := s.onSetting
	s.hookMu.Unlock()
	if fn != nil {
		fn(key)
	}
	return s.waitUntilIntegrationStore.Setting(ctx, key, out)
}

func newResumedReleasedStore() *resumedReleasedStore {
	return &resumedReleasedStore{waitUntilIntegrationStore: newWaitUntilIntegrationStore()}
}

func (s *resumedReleasedStore) ReviewTodo(_ context.Context, id, reason string, accepted bool, at time.Time, ledger *db.TodoSupervisionRow, _ *db.FeedRow, _ db.TodoReviewGuard, guard func() error) (*db.TodoRow, bool, error) {
	if guard != nil {
		if err := guard(); err != nil {
			return nil, false, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.todos[id]
	if !ok {
		return nil, false, db.ErrTodoNotFound
	}
	if ledger != nil {
		s.sups[id] = *ledger
	}
	if accepted || reason != "" {
		t := at
		row.DoneAt = &t
		row.DoneReason = reason
		row.UpdatedAt = at
		s.todos[id] = row
	}
	cp := row
	return &cp, true, nil
}

func (s *resumedReleasedStore) UnlinkTodoAgent(_ context.Context, todoID, machineID, sessionID string) error {
	now := time.Now().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.agents {
		if s.agents[i].TodoID == todoID && s.agents[i].MachineID == machineID && s.agents[i].SessionID == sessionID {
			t := now
			s.agents[i].ReleasedAt = &t
			s.agents[i].DismissedAt = &t
		}
	}
	return nil
}

type recoveryDevices struct {
	*devices.Devices
	hub        *staleAcceptHub
	callHub    assistant.Hub
	machines   map[string]time.Time
	sessHookMu sync.Mutex
	onSessions func(id string)
}

func (d *recoveryDevices) Has(id string) bool {
	_, ok := d.machines[id]
	return ok
}

func (d *recoveryDevices) Canonical(id string) string { return id }

func (d *recoveryDevices) Summary(id string) (devices.Summary, bool) {
	if !d.Has(id) {
		return devices.Summary{}, false
	}
	return devices.Summary{ID: id, Name: id, Online: true, Reachable: true}, true
}

func (d *recoveryDevices) List() []devices.Summary {
	out := make([]devices.Summary, 0, len(d.machines))
	for id := range d.machines {
		out = append(out, devices.Summary{ID: id, Name: id, Online: true, Reachable: true})
	}
	return out
}

func (d *recoveryDevices) ConnectedNodeIDs() []string {
	out := make([]string, 0, len(d.machines))
	for id := range d.machines {
		out = append(out, id)
	}
	return out
}

func (d *recoveryDevices) ConnectedAt(id string) time.Time { return d.machines[id] }

func (d *recoveryDevices) Shown(id string) (devices.Shown, bool) {
	return devices.Shown{Listed: d.Has(id)}, d.Has(id)
}

func (d *recoveryDevices) Session(id, sid string) (proto.Session, bool) {
	if !d.Has(id) {
		return proto.Session{}, false
	}
	d.hub.mu.Lock()
	rows := append([]proto.Session(nil), d.hub.sessions[id]...)
	d.hub.mu.Unlock()
	return sessionIn(rows, true, sid)
}

func (d *recoveryDevices) Sessions(id string) ([]proto.Session, bool) {
	d.sessHookMu.Lock()
	fn := d.onSessions
	d.sessHookMu.Unlock()
	if fn != nil {
		fn(id)
	}
	if !d.Has(id) {
		return nil, false
	}
	d.hub.mu.Lock()
	defer d.hub.mu.Unlock()
	return append([]proto.Session(nil), d.hub.sessions[id]...), true
}

func (d *recoveryDevices) Call(ctx context.Context, id, method string, params any) (json.RawMessage, error) {
	raw, _ := json.Marshal(params)
	call := assistant.DeviceCall{Device: id, Method: method, Params: raw}
	if d.callHub != nil {
		return d.callHub.DeviceCall(ctx, call)
	}
	return d.hub.DeviceCall(ctx, call)
}

func seedResumedTaskWithStore(t *testing.T, st *resumedReleasedStore, hub *staleAcceptHub, devs *recoveryDevices, machine, sid string) (*assistant.Service, string) {
	t.Helper()
	ctx := t.Context()
	if err := st.PutSetting(ctx, "assistant", map[string]any{
		"machine_id":    "server",
		"main":          "main0001",
		"done_delay_ms": 1,
	}); err != nil {
		t.Fatal(err)
	}
	hub.setSessions("server", proto.Session{
		SessionID: "main0001", MachineID: "server", Assistant: true,
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
	})
	hub.setSessions(machine, proto.Session{
		SessionID: sid, MachineID: machine, Agent: "claude", Title: "Worker",
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app", UpdatedAt: time.Now(),
	})
	s := newService(assistant.Options{Hub: hub, Devices: devs, Store: func() assistant.Store { return st }, Logf: safeTestLogf(t)})
	if _, err := runToolOn(t, s, "server", "main0001", "agent_send", map[string]any{
		"machine": machine, "session_id": sid, "text": "Fix the bug",
		"task": map[string]any{"title": "Fix bug", "done_when": []string{"tests pass"}},
	}); err != nil {
		t.Fatalf("agent_send adopt: %v", err)
	}
	code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos = %d: %s", code, body)
	}
	var list struct {
		Todos []staleTodoDetail `json:"todos"`
	}
	if err := json.Unmarshal(body, &list); err != nil || len(list.Todos) != 1 {
		t.Fatalf("expected 1 todo, got %d (%s)", len(list.Todos), body)
	}
	id := list.Todos[0].ID
	ref := assistant.SessionRef{MachineID: machine, SessionID: sid}
	s.TurnStarted(ctx, ref)
	runDoneCheck(t, s, id)
	s.TurnStarted(ctx, ref)
	if cur := readStaleTodo(t, s, id); cur.Supervision == nil || cur.Supervision.ResumedAt == nil {
		t.Fatalf("expected resumed_at set before test, got %+v", cur.Supervision)
	}
	return s, id
}

func TestResumedReviewAfterNodeRecoveryCoveredMergedPR(t *testing.T) {
	t.Run("merged_pr_releases_all_agents_and_allows_accept", func(t *testing.T) {
		ctx := t.Context()
		st := newResumedReleasedStore()
		hub := newStaleAcceptHub(t, `{"verdict":"done","reason":"tests pass"}`)
		now := time.Now().UTC()
		devs := &recoveryDevices{
			Devices:  devices.New(devices.Options{}),
			hub:      hub,
			machines: map[string]time.Time{"server": now.Add(-time.Hour), "box": now.Add(-time.Hour)},
		}
		s1, id := seedResumedTaskWithStore(t, st, hub, devs, "box", "wrk00001")
		s1.Close()

		if err := st.PutSetting(ctx, "assistant", map[string]any{
			"machine_id":    "server",
			"main":          "main0001",
			"done_delay_ms": 1,
			"delivery_gate": "off",
		}); err != nil {
			t.Fatal(err)
		}
		// Simulate PR merged and an extended outage on box before reconnecting.
		mergedAt := now.Add(-5 * time.Minute)
		if err := st.PutSetting(ctx, db.TodoStagesKey, map[string]any{
			id: map[string]any{
				"stage": "pr",
				"pr":    "https://github.com/org/repo/pull/101",
				"pr_status": map[string]any{
					"url":       "https://github.com/org/repo/pull/101",
					"state":     "merged",
					"merged_at": mergedAt.Format(time.RFC3339Nano),
				},
			},
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.PutSetting(ctx, noderecovery.SettingKey, []map[string]any{{
			"machine":     "box",
			"last_online": now.Add(-30 * time.Minute).Format(time.RFC3339Nano),
			"offline_at":  now.Add(-20 * time.Minute).Format(time.RFC3339Nano),
		}}); err != nil {
			t.Fatal(err)
		}

		devs.machines["box"] = now
		hub.setSessions("box", proto.Session{
			SessionID: "wrk00001", MachineID: "box", Agent: "claude", Title: "Worker",
			Status: proto.StatusOffline, State: proto.StateOffline, Cwd: "/code/app", UpdatedAt: now.Add(-25 * time.Minute),
		})
		s2 := newService(assistant.Options{Hub: hub, Devices: devs, Store: func() assistant.Store { return st }, Logf: safeTestLogf(t)})
		t.Cleanup(s2.Close)

		// Also record a turn start on the live service (matching production where the hub heard round 2 before outage).
		s2.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: "wrk00001"})
		s2.NodeConnected(ctx, "box")

		after := readStaleTodo(t, s2, id)
		if len(after.Agents) != 1 || after.Agents[0].ReleasedAt == nil {
			t.Fatalf("expected node_recovery recoveryCovered to release old agent, got %+v", after.Agents)
		}
		if after.Supervision.ResumedAt != nil {
			t.Errorf("expected releaseCoveredNodeAgents to clear stale resumed_at when no active agent remains, got %+v", after.Supervision)
		}
		view, err := runToolOn(t, s2, "server", "main0001", "task_get", map[string]any{"id": id})
		if err != nil || strings.Contains(view, "new_round_pending") {
			t.Errorf("task_get must not stay blocked after recoveryCovered release: err=%v view=%s", err, view)
		}
		if _, err := runToolOn(t, s2, "server", "main0001", "task_review", map[string]any{
			"todo_id": id, "verdict": "accepted", "note": "Merged PR verified", "checks": acceptChecks(),
		}); err != nil {
			t.Fatalf("task_review(accepted) after node_recovery release failed: %v", err)
		}
		closed := readStaleTodo(t, s2, id)
		if closed.DoneAt == nil || closed.Supervision.State != "accepted" || closed.Supervision.ResumedAt != nil {
			t.Fatalf("expected accepted closed task, got done_at=%v sup=%+v", closed.DoneAt, closed.Supervision)
		}
	})

	t.Run("covered_by_other_node_keeps_resumed_marker", func(t *testing.T) {
		ctx := t.Context()
		st := newResumedReleasedStore()
		hub := newStaleAcceptHub(t, `{"verdict":"done","reason":"tests pass"}`)
		now := time.Now().UTC()
		devs := &recoveryDevices{
			Devices:  devices.New(devices.Options{}),
			hub:      hub,
			machines: map[string]time.Time{"server": now.Add(-time.Hour), "box": now.Add(-time.Hour), "other": now.Add(-time.Hour)},
		}
		s1, id := seedResumedTaskWithStore(t, st, hub, devs, "box", "wrk00001")
		if _, err := st.LinkTodoAgentWithSource(ctx, id, "other", "wrk00002", "Takeover worker", "/code/app", "claude", "", "manual", "", now.Add(-5*time.Minute)); err != nil {
			t.Fatal(err)
		}
		s1.Close()

		if err := st.PutSetting(ctx, noderecovery.SettingKey, []map[string]any{{
			"machine":     "box",
			"last_online": now.Add(-30 * time.Minute).Format(time.RFC3339Nano),
			"offline_at":  now.Add(-20 * time.Minute).Format(time.RFC3339Nano),
		}}); err != nil {
			t.Fatal(err)
		}
		devs.machines["box"] = now
		hub.setSessions("box", proto.Session{
			SessionID: "wrk00001", MachineID: "box", Agent: "claude", Title: "Worker",
			Status: proto.StatusOffline, State: proto.StateOffline, Cwd: "/code/app", UpdatedAt: now.Add(-25 * time.Minute),
		})
		hub.setSessions("other", proto.Session{
			SessionID: "wrk00002", MachineID: "other", Agent: "claude", Title: "Takeover worker",
			Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app", UpdatedAt: now,
		})
		s2 := newService(assistant.Options{Hub: hub, Devices: devs, Store: func() assistant.Store { return st }, Logf: safeTestLogf(t)})
		t.Cleanup(s2.Close)

		s2.NodeConnected(ctx, "box")

		after := readStaleTodo(t, s2, id)
		if after.Supervision.ResumedAt == nil {
			t.Fatalf("resumed_at must stay set while takeover agent on other node is still active")
		}
		_, err := runToolOn(t, s2, "server", "main0001", "task_review", map[string]any{
			"todo_id": id, "verdict": "accepted", "note": "Should stay blocked", "checks": acceptChecks(),
		})
		if err == nil || !strings.Contains(err.Error(), "Takeover worker") {
			t.Fatalf("expected active takeover worker to block accept by name, got %v", err)
		}
	})
}

func TestResumedReviewAfterAllAgentsReleased(t *testing.T) {
	for _, tc := range []struct {
		name      string
		dismissed bool
		userCheck bool
	}{
		{"legacy_released_close", false, false},
		{"legacy_released_user_check", false, true},
		{"unlinked_dismissed_close", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st := newResumedReleasedStore()
			hub := newStaleAcceptHub(t, `{"verdict":"done","reason":"tests pass"}`)
			now := time.Now().UTC()
			devs := &recoveryDevices{
				Devices:  devices.New(devices.Options{}),
				hub:      hub,
				machines: map[string]time.Time{"server": now.Add(-time.Hour), "box": now.Add(-time.Hour)},
			}
			s, id := seedResumedTaskWithStore(t, st, hub, devs, "box", "wrk00001")

			if tc.dismissed {
				t.Cleanup(s.Close)
				// Unlink/dismiss the sole agent on the live service (turnStartHeard is true).
				if code, body := resumeHTTPJSON(t, s, http.MethodDelete, "/api/v1/todos/"+id+"/agents/box/wrk00001", nil); code != http.StatusOK {
					t.Fatalf("DELETE agent link = %d: %s", code, body)
				}
			} else {
				// Simulate a pre-existing/legacy task whose sole agent was released while resumed_at
				// and a later follow-up timestamp prevented stopped-round auto-reconcile.
				resumedAt := *readStaleTodo(t, s, id).Supervision.ResumedAt
				s.Close()
				if err := st.ReleaseTodoAgent(ctx, id, "box", "wrk00001", now); err != nil {
					t.Fatal(err)
				}
				followedUp := resumedAt.Add(time.Second)
				sup := st.sups[id]
				sup.FollowedUpAt = &followedUp
				sup.UpdatedAt = followedUp
				if err := st.PutTodoSupervision(ctx, sup); err != nil {
					t.Fatal(err)
				}
				s = newService(assistant.Options{Hub: hub, Devices: devs, Store: func() assistant.Store { return st }, Logf: safeTestLogf(t)})
				t.Cleanup(s.Close)
			}

			before := readStaleTodo(t, s, id)
			if before.Supervision == nil || before.Supervision.ResumedAt == nil {
				t.Fatalf("expected resumed_at marker to stay before explicit review, got %+v", before.Supervision)
			}
			if !tc.dismissed && (len(before.Agents) != 1 || before.Agents[0].ReleasedAt == nil) {
				t.Fatalf("expected sole agent released, got %+v", before.Agents)
			}

			view, err := runToolOn(t, s, "server", "main0001", "task_get", map[string]any{"id": id})
			if err != nil || strings.Contains(view, "new_round_pending") {
				t.Errorf("task_get blocked = %v, want false (err=%v)", strings.Contains(view, "new_round_pending"), err)
			}
			if readStaleTodo(t, s, id).Supervision.ResumedAt == nil {
				t.Fatal("task_get must not mutate persisted resumed_at before explicit review")
			}

			if _, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
				"todo_id": id, "verdict": "accepted", "user_check": tc.userCheck, "note": "Verified legacy released task", "checks": acceptChecks(),
			}); err != nil {
				t.Fatalf("task_review(accepted) failed on legacy released-agent task: %v", err)
			}
			got := readStaleTodo(t, s, id)
			if got.Supervision.ResumedAt != nil || (got.DoneAt == nil) != tc.userCheck {
				t.Fatalf("unexpected review result: done_at=%v sup=%+v", got.DoneAt, got.Supervision)
			}
		})
	}

	t.Run("leader_review_accepts_released_worker", func(t *testing.T) {
		ctx := t.Context()
		st := newResumedReleasedStore()
		hub := newStaleAcceptHub(t, `{"verdict":"done","reason":"worker done"}`)
		now := time.Now().UTC()
		if err := st.PutSetting(ctx, "assistant", map[string]any{
			"machine_id":    "server",
			"main":          "main0001",
			"done_delay_ms": 1,
		}); err != nil {
			t.Fatal(err)
		}
		hub.setSessions("server", proto.Session{
			SessionID: "main0001", MachineID: "server", Assistant: true,
			Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
		})
		const leadSID = "lead0002"
		hub.setSessions("box", proto.Session{
			SessionID: leadSID, MachineID: "box", Agent: "claude", Title: "Lead feature",
			Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app", PaneID: "%1", UpdatedAt: now,
		})
		devs := &recoveryDevices{
			Devices:  devices.New(devices.Options{}),
			hub:      hub,
			machines: map[string]time.Time{"server": now.Add(-time.Hour), "box": now.Add(-time.Hour)},
		}
		s := newService(assistant.Options{Hub: hub, Devices: devs, Store: func() assistant.Store { return st }, Logf: safeTestLogf(t)})
		t.Cleanup(s.Close)

		if res, err := runToolOn(t, s, "server", "main0001", "agent_supervise", map[string]any{
			"machine": "box", "session_id": leadSID, "role": "leader", "done_when": []string{"feature complete"},
		}); err != nil {
			t.Fatalf("agent_supervise leader: %v (%s)", err, res)
		}
		if res, err := runAgentToolOn(t, s, "box", leadSID, "task_plan", map[string]any{
			"tasks": []map[string]any{{
				"title": "Worker step", "role": "worker",
				"goal": "Implement helper", "prompt": "Implement helper", "done_when": []string{"tests pass"},
			}},
		}); err != nil {
			t.Fatalf("worker task_plan: %v (%s)", err, res)
		}
		var workerTodo staleTodoDetail
		waitUntil(t, "leader worker todo linked", func() bool {
			code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
			if code != http.StatusOK {
				return false
			}
			var list struct {
				Todos []staleTodoDetail `json:"todos"`
			}
			if json.Unmarshal(body, &list) != nil {
				return false
			}
			for _, td := range list.Todos {
				if td.Title == "Worker step" && len(td.Agents) == 1 {
					workerTodo = td
					return true
				}
			}
			return false
		})
		workerSID := workerTodo.Agents[0].SessionID
		s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: workerSID})
		runDoneCheck(t, s, workerTodo.ID)
		s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: workerSID})
		if code, body := resumeHTTPJSON(t, s, http.MethodDelete, "/api/v1/todos/"+workerTodo.ID+"/agents/box/"+workerSID, nil); code != http.StatusOK {
			t.Fatalf("DELETE worker link = %d: %s", code, body)
		}
		if res, err := runAgentToolOn(t, s, "box", leadSID, "task_review", map[string]any{
			"todo_id": workerTodo.ID, "verdict": "accepted", "note": "Verified after worker release", "checks": acceptChecks(),
		}); err != nil {
			t.Fatalf("leader task_review(accepted) after worker release failed: %v (%s)", err, res)
		}
		got := readStaleTodo(t, s, workerTodo.ID)
		if got.DoneAt == nil || got.Supervision.ResumedAt != nil {
			t.Fatalf("leader review did not close task cleanly: done_at=%v sup=%+v", got.DoneAt, got.Supervision)
		}
	})
}

type blockingStartHub struct {
	*staleAcceptHub
	started chan struct{}
	release chan struct{}
}

func (h *blockingStartHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == assistantwire.DeviceSessionStart {
		select {
		case h.started <- struct{}{}:
		default:
		}
		select {
		case <-h.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return h.staleAcceptHub.DeviceCall(ctx, p)
}

func TestResumedReviewZeroActiveAgentsGuards(t *testing.T) {
	t.Run("interrupted_round_still_refused", func(t *testing.T) {
		ctx := t.Context()
		st := newResumedReleasedStore()
		hub := newStaleAcceptHub(t, `{"verdict":"done","reason":"tests pass"}`)
		now := time.Now().UTC()
		devs := &recoveryDevices{
			Devices:  devices.New(devices.Options{}),
			hub:      hub,
			machines: map[string]time.Time{"server": now.Add(-time.Hour), "box": now.Add(-time.Hour)},
		}
		s1, id := seedResumedTaskWithStore(t, st, hub, devs, "box", "wrk00001")
		resumedAt := *readStaleTodo(t, s1, id).Supervision.ResumedAt
		s1.Close()

		if err := st.ReleaseTodoAgent(ctx, id, "box", "wrk00001", now); err != nil {
			t.Fatal(err)
		}
		if err := st.PutSetting(ctx, "assistant.task_turns", map[string]any{
			"since": now.Add(-time.Hour).Format(time.RFC3339Nano),
			"turns": map[string]any{
				id: map[string]any{
					"machine": "box",
					"session": "wrk00001",
					"key":     "turn-aborted#notice",
					"state":   "interrupted",
					"work":    resumedAt.Format(time.RFC3339Nano),
					"at":      resumedAt.Add(time.Second).Format(time.RFC3339Nano),
					"seen":    resumedAt.Add(time.Second).Format(time.RFC3339Nano),
				},
			},
		}); err != nil {
			t.Fatal(err)
		}

		s2 := newService(assistant.Options{Hub: hub, Devices: devs, Store: func() assistant.Store { return st }, Logf: safeTestLogf(t)})
		t.Cleanup(s2.Close)

		view, err := runToolOn(t, s2, "server", "main0001", "task_get", map[string]any{"id": id})
		if err != nil || !strings.Contains(view, "new_round_pending") {
			t.Fatalf("interrupted zero-agent round must stay blocked in task_get: err=%v view=%s", err, view)
		}
		_, err = runToolOn(t, s2, "server", "main0001", "task_review", map[string]any{
			"todo_id": id, "verdict": "accepted", "note": "Should be refused", "checks": acceptChecks(),
		})
		if err == nil || !strings.Contains(err.Error(), "interrupted") || strings.Contains(err.Error(), "waiting for completion judgment") {
			t.Fatalf("expected interrupted refusal without promising judgment, got %v", err)
		}
		if got := readStaleTodo(t, s2, id); got.DoneAt != nil || got.Supervision.ResumedAt == nil {
			t.Fatalf("refused review must not consume resumed_at: done_at=%v sup=%+v", got.DoneAt, got.Supervision)
		}
	})

	t.Run("never_linked_task_still_refused", func(t *testing.T) {
		ctx := t.Context()
		st := newResumedReleasedStore()
		hub := newStaleAcceptHub(t, `{"verdict":"done","reason":"tests pass"}`)
		now := time.Now().UTC()
		devs := &recoveryDevices{
			Devices:  devices.New(devices.Options{}),
			hub:      hub,
			machines: map[string]time.Time{"server": now.Add(-time.Hour), "box": now.Add(-time.Hour)},
		}
		if err := st.PutSetting(ctx, "assistant", map[string]any{
			"machine_id":    "server",
			"main":          "main0001",
			"done_delay_ms": 1,
		}); err != nil {
			t.Fatal(err)
		}
		hub.setSessions("server", proto.Session{
			SessionID: "main0001", MachineID: "server", Assistant: true,
			Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
		})
		const id = "todo_never_linked"
		if err := st.CreateTodo(ctx, db.TodoRow{
			ID: id, Title: "Never linked", ItemType: db.ItemTypeTask, Origin: "main0001",
			CreatedAt: now.Add(-time.Minute), UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		followedUp := now.Add(time.Second)
		if err := st.PutTodoSupervision(ctx, db.TodoSupervisionRow{
			TodoID: id, Supervisor: "main0001", DoneWhen: []string{"tests pass"},
			ResumedAt: &now, FollowedUpAt: &followedUp, UpdatedAt: followedUp,
		}); err != nil {
			t.Fatal(err)
		}

		s := newService(assistant.Options{Hub: hub, Devices: devs, Store: func() assistant.Store { return st }, Logf: safeTestLogf(t)})
		t.Cleanup(s.Close)

		view, err := runToolOn(t, s, "server", "main0001", "task_get", map[string]any{"id": id})
		if err != nil || !strings.Contains(view, "new_round_pending") {
			t.Fatalf("task with zero historical links must stay blocked: err=%v view=%s", err, view)
		}
		if _, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
			"todo_id": id, "verdict": "accepted", "note": "Should be refused", "checks": acceptChecks(),
		}); err == nil {
			t.Fatal("expected refusal when task never had any linked agent")
		}
	})

	t.Run("start_in_flight_still_refused", func(t *testing.T) {
		st := newResumedReleasedStore()
		baseHub := newStaleAcceptHub(t, `{"verdict":"done","reason":"tests pass"}`)
		hub := &blockingStartHub{
			staleAcceptHub: baseHub,
			started:        make(chan struct{}, 1),
			release:        make(chan struct{}),
		}
		now := time.Now().UTC()
		devs := &recoveryDevices{
			Devices:  devices.New(devices.Options{}),
			hub:      baseHub,
			machines: map[string]time.Time{"server": now.Add(-time.Hour), "box": now.Add(-time.Hour)},
		}
		s1, id := seedResumedTaskWithStore(t, st, baseHub, devs, "box", "wrk00001")
		s1.Close()

		baseHub.setSessions("box", proto.Session{
			SessionID: "wrk00001", MachineID: "box", Agent: "claude", Title: "Worker",
			Status: proto.StatusOffline, State: proto.StateOffline, Cwd: "/code/app",
			Capabilities: &proto.SessionCapabilities{Read: true, StopCause: proto.StopExit}, UpdatedAt: now,
		})
		s2 := newService(assistant.Options{Hub: hub, Devices: devs, Store: func() assistant.Store { return st }, Logf: safeTestLogf(t)})
		t.Cleanup(func() {
			close(hub.release)
			s2.Close()
		})

		if _, err := runToolOn(t, s2, "server", "main0001", "task_plan", map[string]any{
			"tasks": []map[string]any{{
				"title": "Fix bug", "role": "worker", "goal": "Continue fixing the bug",
				"todo_id": id, "machine": "box", "cwd": "/code/app",
				"prompt": "Continue fixing the bug", "done_when": []string{"tests pass"},
			}},
		}); err != nil {
			t.Fatalf("task_plan takeover: %v", err)
		}
		select {
		case <-hub.started:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for replacement start to reach DeviceSessionStart")
		}

		mid := readStaleTodo(t, s2, id)
		if mid.Supervision == nil || mid.Supervision.ResumedAt == nil {
			t.Fatalf("expected resumed_at still set while replacement start is in flight, got %+v", mid.Supervision)
		}
		active := 0
		for _, a := range mid.Agents {
			if a.ReleasedAt == nil {
				active++
			}
		}
		if active != 0 {
			t.Fatalf("expected 0 active agents while replacement start is in flight, got %d (%+v)", active, mid.Agents)
		}

		view, err := runToolOn(t, s2, "server", "main0001", "task_get", map[string]any{"id": id})
		if err != nil || !strings.Contains(view, "new_round_pending") {
			t.Fatalf("in-flight start must stay blocked in task_get: err=%v view=%s", err, view)
		}
		if _, err := runToolOn(t, s2, "server", "main0001", "task_review", map[string]any{
			"todo_id": id, "verdict": "accepted", "note": "Must not race in-flight start", "checks": acceptChecks(),
		}); err == nil {
			t.Fatal("expected refusal while replacement start is in flight")
		}
		if got := readStaleTodo(t, s2, id); got.DoneAt != nil || got.Supervision.ResumedAt == nil {
			t.Fatalf("refused review during in-flight start mutated state: done_at=%v sup=%+v", got.DoneAt, got.Supervision)
		}
	})
}

type itemsOverrideHub struct {
	*staleAcceptHub
	itemsMu sync.Mutex
	items   map[string][]proto.Item
}

func (h *itemsOverrideHub) setItems(sid string, items ...proto.Item) {
	h.itemsMu.Lock()
	if h.items == nil {
		h.items = map[string][]proto.Item{}
	}
	h.items[sid] = append([]proto.Item(nil), items...)
	h.itemsMu.Unlock()
}

func (h *itemsOverrideHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == assistantwire.DeviceSessionItems {
		var args struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(p.Params, &args)
		h.itemsMu.Lock()
		items, ok := h.items[args.SessionID]
		cp := append([]proto.Item(nil), items...)
		h.itemsMu.Unlock()
		if ok {
			return json.Marshal(map[string]any{"items": cp})
		}
	}
	return h.staleAcceptHub.DeviceCall(ctx, p)
}

func TestResumedReviewWriteBoundaryRechecksInterruptedRound(t *testing.T) {
	ctx := t.Context()
	st := newResumedReleasedStore()
	baseHub := newStaleAcceptHub(t, `{"verdict":"done","reason":"tests pass"}`)
	hub := &itemsOverrideHub{staleAcceptHub: baseHub}
	now := time.Now().UTC()
	devs := &recoveryDevices{
		Devices:  devices.New(devices.Options{}),
		hub:      baseHub,
		callHub:  hub,
		machines: map[string]time.Time{"server": now.Add(-time.Hour), "box": now.Add(-time.Hour)},
	}
	if err := st.PutSetting(ctx, "assistant", map[string]any{
		"machine_id":    "server",
		"main":          "main0001",
		"done_delay_ms": 1,
	}); err != nil {
		t.Fatal(err)
	}
	baseHub.setSessions("server", proto.Session{
		SessionID: "main0001", MachineID: "server", Assistant: true,
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
	})
	baseHub.setSessions("box", proto.Session{
		SessionID: "wrk00001", MachineID: "box", Agent: "claude", Title: "Worker",
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app", UpdatedAt: now,
	})
	s := newService(assistant.Options{Hub: hub, Devices: devs, Store: func() assistant.Store { return st }, Logf: safeTestLogf(t)})
	t.Cleanup(s.Close)

	if _, err := runToolOn(t, s, "server", "main0001", "agent_send", map[string]any{
		"machine": "box", "session_id": "wrk00001", "text": "Fix the bug",
		"task": map[string]any{"title": "Fix bug", "done_when": []string{"tests pass"}},
	}); err != nil {
		t.Fatalf("agent_send adopt: %v", err)
	}
	code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos = %d: %s", code, body)
	}
	var list struct {
		Todos []staleTodoDetail `json:"todos"`
	}
	if err := json.Unmarshal(body, &list); err != nil || len(list.Todos) != 1 {
		t.Fatalf("expected 1 todo, got %d (%s)", len(list.Todos), body)
	}
	id := list.Todos[0].ID
	ref := assistant.SessionRef{MachineID: "box", SessionID: "wrk00001"}
	s.TurnStarted(ctx, ref)
	runDoneCheck(t, s, id)
	s.TurnStarted(ctx, ref)
	resumedAt := *readStaleTodo(t, s, id).Supervision.ResumedAt
	priorEnd := resumedAt.Add(-time.Minute)
	// Round 1 ended cleanly before resumed_at; worker is now StatusDone.
	hub.setItems("wrk00001",
		proto.Item{ID: "r1-text", Role: "assistant", Kind: proto.KindText, Text: "Round 1 done.", TS: priorEnd.Add(-time.Second)},
		proto.Item{ID: "r1-end", Kind: "turn_duration", TS: priorEnd},
	)
	baseHub.setSessions("box", proto.Session{
		SessionID: "wrk00001", MachineID: "box", Agent: "claude", Title: "Worker",
		Status: proto.StatusDone, State: proto.StateIdle, Cwd: "/code/app",
		Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: now,
	})

	// Trigger TurnEnded and pause settleTurnReporting right after taskOf snapshotted the task
	// (before Track(ctx, t.ID) marks settling=true).
	settleEntered := make(chan struct{})
	unblockSettle := make(chan struct{})
	var paused atomic.Bool
	devs.sessHookMu.Lock()
	devs.onSessions = func(machine string) {
		if machine != "box" || !paused.CompareAndSwap(false, true) {
			return
		}
		close(settleEntered)
		select {
		case <-unblockSettle:
		case <-ctx.Done():
		}
	}
	devs.sessHookMu.Unlock()
	t.Cleanup(func() {
		select {
		case <-unblockSettle:
		default:
			close(unblockSettle)
		}
	})

	s.TurnEnded(ctx, ref)
	select {
	case <-settleEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for TurnEnded settle goroutine to enter taskAgentsReached")
	}

	// Dismiss/release the sole worker so active links drop to 0 (ReviewNoActiveAgents path).
	if code, body := resumeHTTPJSON(t, s, http.MethodDelete, "/api/v1/todos/"+id+"/agents/box/wrk00001", nil); code != http.StatusOK {
		t.Fatalf("DELETE agent link = %d: %s", code, body)
	}

	// Between checkStaleAccept pre-check (ReviewNoActiveAgents) and completionMu write-boundary commit,
	// unblock the in-flight TurnEnded settle so it records turnInterrupted in the ledger and finishes.
	var hookFired atomic.Bool
	st.hookMu.Lock()
	st.onSetting = func(key string) {
		if key != "assistant.outbound_commitments" || !hookFired.CompareAndSwap(false, true) {
			return
		}
		hub.setItems("wrk00001",
			proto.Item{ID: "r2-u", Role: "user", Kind: proto.KindText, Text: "Continue round 2", TS: resumedAt},
			proto.Item{ID: "r2-a", Role: "assistant", Kind: proto.KindText, Text: "Halfway through...", TS: resumedAt.Add(500 * time.Millisecond)},
			proto.Item{ID: "r2-abort", Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice, TS: resumedAt.Add(time.Second)},
		)
		close(unblockSettle)
		waitUntil(t, "turnInterrupted recorded in ledger before write boundary", func() bool {
			var doc struct {
				Turns map[string]struct {
					State   string `json:"state"`
					Receipt bool   `json:"receipt"`
				} `json:"turns"`
			}
			ok, err := st.waitUntilIntegrationStore.Setting(ctx, "assistant.task_turns", &doc)
			if err != nil || !ok {
				return false
			}
			return doc.Turns[id].State == "interrupted" && doc.Turns[id].Receipt
		})
	}
	st.hookMu.Unlock()

	_, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
		"todo_id": id, "verdict": "accepted", "note": "Should be refused at write boundary", "checks": acceptChecks(),
	})
	if !hookFired.Load() {
		t.Fatal("test hook did not fire between pre-check and write boundary")
	}
	if err == nil || !strings.Contains(err.Error(), "interrupted") {
		t.Fatalf("expected write-boundary interrupted refusal, got err=%v", err)
	}
	if got := readStaleTodo(t, s, id); got.DoneAt != nil || got.Supervision.ResumedAt == nil {
		t.Fatalf("interrupted round must not be accepted or consume resumed_at: done_at=%v sup=%+v", got.DoneAt, got.Supervision)
	}
}
