//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/sdk/go/wire"
	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/testkit"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func clearTestDevices(announced bool) *devsOver {
	d := overDevs(newFleetDevs())
	d.nodeAnnounced = func(machine, capability string) bool {
		return announced && machine == "server" && capability == nodeproto.AssistantSegmentClear
	}
	return d
}

func clearTestFixture(t *testing.T, status string, announced bool) (*Service, *db.DB, *devsOver) {
	t.Helper()
	s, _, d, oldHistory := historyFixture(t)
	devices := clearTestDevices(announced)
	node := devices.add("server", "Fixture")
	devices.setSessions("server", []proto.Session{
		{SessionID: "lead-chat", Assistant: true, Cwd: "/home/u/.persona/assistant", Agent: "codex", Launcher: "codex", Model: "test-model", PermissionMode: "default", Status: status},
		{SessionID: "side-chat", Assistant: true, Cwd: "/home/u/.persona/assistant", Agent: "codex", Launcher: "codex", Status: proto.StatusIdle},
		{SessionID: "empty-chat", Assistant: true, Cwd: "/home/u/.persona/assistant", Agent: "codex", Launcher: "codex", Model: "test-model", Status: proto.StatusIdle},
	})
	s.devs = logicalTestDevices(devices, s)
	node.call = func(method string, raw json.RawMessage) (any, error) {
		var p struct {
			Session string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &p)
		switch method {
		case DeviceSessionItems:
			if p.Session == "empty-chat" {
				return historyPage{History: "empty", Items: []proto.Item{}}, nil
			}
			return oldHistory.page("server", raw)
		case "session.item":
			return oldHistory.items[0], nil
		case "assistant.segment.turn":
			state := map[string]any{"status": status}
			if status == proto.StatusWorking {
				state["turn_id"], state["expires_at"] = "running-turn", time.Now().Add(time.Minute)
			}
			return state, nil
		case "assistant.segment.interrupt":
			return map[string]any{"settled": true, "status": proto.StatusIdle}, nil
		case "assistant.segment.check":
			return devicewire.SegmentTarget{Registered: true, Engine: "codex", SupervisionPolicy: true, Prepare: true}, nil
		case "assistant.segment.prepare":
			return map[string]any{"session_id": "empty-chat", "prepared": true}, nil
		case "assistant.prepare":
			return map[string]string{"cwd": "/example/assistant"}, nil
		default:
			return map[string]bool{"ok": true}, nil
		}
	}
	return s, d, devices
}

func clearTestPost(t *testing.T, s *Service, id, token string) (int, map[string]any) {
	t.Helper()
	p, err := json.Marshal(map[string]any{"machine_id": "server", "operation_id": "my-clear", "expected_epoch": 1, "confirmation_token": token})
	if err != nil {
		t.Fatal(err)
	}
	status, raw := conversationSwitchTestCall(t, s, http.MethodPost, "/api/v1/assistant/conversations/"+id+"/clear", "", string(p))
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return status, out
}

func TestDirectionClearHTTP(t *testing.T) {
	t.Run("idle preserves the public identity", func(t *testing.T) {
		s, d, devices := clearTestFixture(t, proto.StatusIdle, true)
		status, out := clearTestPost(t, s, "lead-chat", "")
		if status != http.StatusOK || out["phase"] != "accepted" {
			t.Fatalf("idle clear HTTP %d: %v", status, out)
		}
		c, err := d.LogicalConversation(t.Context(), "server", "lead-chat")
		if err != nil || c == nil {
			t.Fatalf("logical conversation: %+v %v", c, err)
		}
		a, ok := c.Active()
		if !ok || c.Epoch != 2 || c.SessionID != "lead-chat" || a.SessionID != "empty-chat" || !s.isLeader(t.Context(), c.SessionID) {
			t.Fatalf("clear lost the direction or its new segment: %+v", c)
		}
		status, out = clearTestPost(t, s, "lead-chat", "")
		if status != http.StatusOK || out["phase"] != "accepted" || len(devices.callsTo("server", "assistant.segment.prepare")) != 1 {
			t.Fatalf("replayed clear HTTP %d: %v", status, out)
		}
	})
	t.Run("busy requires confirmation for the reported turn", func(t *testing.T) {
		s, _, devices := clearTestFixture(t, proto.StatusWorking, true)
		status, out := clearTestPost(t, s, "lead-chat", "")
		state, _ := out["state"].(map[string]any)
		token, _ := out["confirmation_token"].(string)
		if status != http.StatusConflict || out["code"] != "segment_confirmation_required" || state["turn_id"] != "running-turn" || token == "" {
			t.Fatalf("preflight HTTP %d: %v", status, out)
		}
		if calls := devices.callsTo("server", "assistant.segment.interrupt"); len(calls) != 0 {
			t.Fatalf("preflight interrupted a turn: %s", calls)
		}
		status, out = clearTestPost(t, s, "lead-chat", token)
		calls := devices.callsTo("server", "assistant.segment.interrupt")
		if status != http.StatusOK || out["phase"] != "accepted" || len(calls) != 1 || !strings.Contains(string(calls[0]), `"expected_turn_id":"running-turn"`) {
			t.Fatalf("confirmed clear HTTP %d %v; interrupt calls %s", status, out, calls)
		}
		if calls := devices.callsTo("server", "session.interrupt"); len(calls) != 0 {
			t.Fatalf("clear used ordinary stop: %s", calls)
		}
	})
	t.Run("old node rejects eligible conversations and ineligible chats are refused", func(t *testing.T) {
		s, _, devices := clearTestFixture(t, proto.StatusIdle, false)
		for _, id := range []string{"lead-chat", "side-chat"} {
			if status, out := clearTestPost(t, s, id, ""); status != http.StatusConflict || out["code"] != "segment_clear_unsupported" {
				t.Fatalf("old-node %s HTTP %d: %v", id, status, out)
			}
		}
		if status, out := clearTestPost(t, s, "missing-chat", ""); status != http.StatusConflict || out["code"] != "segment_clear_ineligible" {
			t.Fatalf("ineligible conversation HTTP %d: %v", status, out)
		}
		if calls := devices.callsTo("server", "assistant.segment.turn"); len(calls) != 0 {
			t.Fatalf("ineligible requests reached the Node: %s", calls)
		}
	})
}

func clearTestWrapNode(devices *devsOver, wrap func(func(string, json.RawMessage) (any, error), string, json.RawMessage) (any, error)) {
	devices.mu.Lock()
	defer devices.mu.Unlock()
	node := devices.machines["server"]
	previous := node.call
	node.call = func(method string, raw json.RawMessage) (any, error) { return wrap(previous, method, raw) }
}

func TestDirectionClearRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		state      map[string]any
		refuse     bool
	}{
		{name: "changed turn", code: "segment_turn_changed", state: map[string]any{"status": "working", "turn_id": "next-turn"}},
		{name: "blocked interaction", code: "segment_interaction_pending", state: map[string]any{"status": "blocked"}},
		{name: "unpreservable background work", code: "segment_background_work", refuse: true},
		{name: "unconfirmed interrupt", code: "segment_interrupt_unconfirmed", refuse: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, devices := clearTestFixture(t, proto.StatusWorking, true)
			_, preflight := clearTestPost(t, s, "lead-chat", "")
			token, _ := preflight["confirmation_token"].(string)
			if token == "" {
				t.Fatalf("no confirmation: %v", preflight)
			}
			clearTestWrapNode(devices, func(previous func(string, json.RawMessage) (any, error), method string, raw json.RawMessage) (any, error) {
				if method == "assistant.segment.interrupt" && tc.refuse {
					return nil, &rpc.Error{Code: tc.code, Data: json.RawMessage(`{"status":"working","turn_id":"running-turn"}`)}
				}
				if method == "assistant.segment.turn" && tc.state != nil {
					return tc.state, nil
				}
				return previous(method, raw)
			})
			status, out := clearTestPost(t, s, "lead-chat", token)
			if status != http.StatusConflict || out["code"] != tc.code || out["state"] == nil || len(devices.callsTo("server", "assistant.segment.prepare")) != 0 {
				t.Fatalf("clear refused %d: %v", status, out)
			}
			if !tc.refuse && len(devices.callsTo("server", "assistant.segment.interrupt")) != 0 {
				t.Fatal("manager interrupted a blocked or changed turn")
			}
		})
	}
	t.Run("expired confirmation", func(t *testing.T) {
		s, _, devices := clearTestFixture(t, proto.StatusWorking, true)
		status, out := clearTestPost(t, s, "lead-chat", "invalid-or-expired")
		if status != http.StatusConflict || out["code"] != "segment_confirmation_expired" || out["state"] == nil || len(devices.callsTo("server", "assistant.segment.interrupt")) != 0 {
			t.Fatalf("expired confirmation HTTP %d: %v", status, out)
		}
	})
}

func TestDirectionClearFreezesDeliveriesAndFollowups(t *testing.T) {
	ctx := t.Context()
	s, d, devices := clearTestFixture(t, proto.StatusIdle, true)
	now := time.Now().UTC()
	const followup = "due-followup"
	sc, err := s.schedule().LockedSchedule(ctx)
	if err != nil {
		t.Fatal(err)
	}
	err = s.schedule().SaveLocked(sc, []schedule.Task{{ID: followup, MachineID: "server", SessionID: "lead-chat", Title: "Check pending work", Prompt: "Continue the follow-up", Repeat: schedule.RepeatOnce, Enabled: true, At: now}})
	sc.Mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	var preparing atomic.Bool
	clearTestWrapNode(devices, func(previous func(string, json.RawMessage) (any, error), method string, raw json.RawMessage) (any, error) {
		if method == "assistant.segment.prepare" && !preparing.Swap(true) {
			return nil, rpc.ErrClosed
		}
		if method == "assistant.segment.receipt" && !preparing.Load() {
			return map[string]any{"session_id": "empty-chat", "prepared": true}, nil
		}
		return previous(method, raw)
	})
	status, out := clearTestPost(t, s, "lead-chat", "")
	if status != http.StatusAccepted || out["phase"] != "in_doubt" {
		t.Fatalf("clear receipt was lost: HTTP %d %v", status, out)
	}
	p := map[string]any{"session_id": "lead-chat", "text": "message while clearing", "client_msg_id": "held-message"}
	var queued logicalQueuedReply
	if err := s.call(ctx, "server", DeviceAssistantSend, p, &queued); err != nil || !queued.Queued {
		t.Fatalf("input was not held: %+v %v", queued, err)
	}
	s.schedule().RunDue(ctx, now.Add(time.Second))
	sc.Inflight.Wait()
	sc, err = s.schedule().LockedSchedule(ctx)
	if err != nil {
		t.Fatal(err)
	}
	i := sc.IndexLocked(followup)
	stillDue := i >= 0 && sc.Tasks[i].Enabled && sc.Tasks[i].LastRun.IsZero()
	sc.Mu.Unlock()
	if !stillDue || len(devices.callsTo("server", DeviceAssistantSend)) != 0 {
		t.Fatalf("follow-up was consumed or something sent before activation: due=%v sends=%s", stillDue, devices.callsTo("server", DeviceAssistantSend))
	}
	preparing.Store(false)
	status, out = clearTestPost(t, s, "lead-chat", "")
	if status != http.StatusOK || out["phase"] != "accepted" {
		t.Fatalf("recovered clear HTTP %d %v", status, out)
	}
	c, err := d.LogicalConversation(ctx, "server", "lead-chat")
	if err != nil || c == nil || c.Epoch != 2 {
		t.Fatalf("recovered root: %+v %v", c, err)
	}
	calls := devices.callsTo("server", DeviceAssistantSend)
	if len(calls) != 1 || !strings.Contains(string(calls[0]), `"session_id":"empty-chat"`) || !strings.Contains(string(calls[0]), `"text":"message while clearing"`) {
		t.Fatalf("held message did not reach the empty segment exactly once: %s", calls)
	}
	s.schedule().RunDue(ctx, now.Add(2*time.Second))
	sc.Inflight.Wait()
	calls = devices.callsTo("server", DeviceAssistantSend)
	if len(calls) != 2 || !strings.Contains(string(calls[1]), `"session_id":"empty-chat"`) || !strings.Contains(string(calls[1]), "Continue the follow-up") {
		t.Fatalf("follow-up did not reach the new physical segment: %s", calls)
	}
}

func TestDirectionClearFeedBoundary(t *testing.T) {
	s, _, _ := clearTestFixture(t, proto.StatusIdle, true)
	put := func(id string) {
		t.Helper()
		if added, err := s.appendFeedOnce(context.Background(), id, "lead-chat", feedNotice, "", noticeBody{Text: id}); err != nil || !added {
			t.Fatalf("seed feed %s: %v", id, err)
		}
	}
	put("before-clear")
	if status, out := clearTestPost(t, s, "lead-chat", ""); status != http.StatusOK {
		t.Fatalf("clear HTTP %d: %v", status, out)
	}
	put("after-clear")
	for _, tc := range []struct{ query, want, absent string }{
		{"", "after-clear", "before-clear"},
		{"?paginate=1", "after-clear", "before-clear"},
		{"?paginate=1&before_clear=1", "before-clear", "after-clear"},
	} {
		status, body := conversationSwitchTestCall(t, s, http.MethodGet, "/api/v1/assistant/conversations/lead-chat/feed"+tc.query, "", "")
		if status != http.StatusOK || !strings.Contains(string(body), tc.want) || strings.Contains(string(body), tc.absent) {
			t.Errorf("feed %s HTTP %d: %s", tc.query, status, body)
		}
	}
}

func TestDirectionClearConcurrentRetry(t *testing.T) {
	s, d, devices := clearTestFixture(t, proto.StatusIdle, true)
	started, unblock := make(chan struct{}), make(chan struct{})
	var release sync.Once
	defer release.Do(func() { close(unblock) })
	clearTestWrapNode(devices, func(previous func(string, json.RawMessage) (any, error), method string, raw json.RawMessage) (any, error) {
		if method == "assistant.segment.retire" && !strings.Contains(string(raw), "superseded_at_epoch") {
			select {
			case <-started:
				return nil, errors.New("duplicate retirement")
			default:
				close(started)
				<-unblock
			}
		}
		return previous(method, raw)
	})
	type reply struct {
		status int
		body   map[string]any
	}
	done := make(chan reply, 1)
	go func() {
		status, out := clearTestPost(t, s, "lead-chat", "")
		done <- reply{status, out}
	}()
	select {
	case <-started:
	case out := <-done:
		t.Fatalf("retirement did not start: %+v", out)
	case <-time.After(5 * time.Second):
		t.Fatal("retirement did not start")
	}
	if status, out := clearTestPost(t, s, "lead-chat", ""); status != http.StatusAccepted || out["phase"] != "prepared" {
		t.Fatalf("concurrent replay HTTP %d: %v", status, out)
	}
	status, body := conversationSwitchTestCall(t, s, http.MethodPost, "/api/v1/assistant/conversations/lead-chat/clear", "", `{"machine_id":"server","operation_id":"competing-clear","expected_epoch":1}`)
	if status != http.StatusConflict || !strings.Contains(string(body), `"code":"busy"`) {
		t.Fatalf("competing operation HTTP %d: %s", status, body)
	}
	release.Do(func() { close(unblock) })
	select {
	case out := <-done:
		if out.status != http.StatusOK || out.body["phase"] != "accepted" {
			t.Fatalf("first request HTTP %d: %v", out.status, out.body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("activation did not complete")
	}
	if calls := devices.callsTo("server", "assistant.segment.retire"); len(calls) != 2 {
		t.Fatalf("retirement and epoch seal must each run once: %s", calls)
	}
	c, err := d.LogicalConversation(t.Context(), "server", "lead-chat")
	if err != nil || c == nil || c.Epoch != 2 || c.ClearFloorSeq == nil || len(devices.callsTo("server", "assistant.segment.prepare")) != 1 {
		t.Fatalf("no unique activation: %+v %v", c, err)
	}
}

func TestDirectionClearPreservesConversationRelay(t *testing.T) {
	ctx := t.Context()
	s, d, devices := clearTestFixture(t, proto.StatusIdle, true)
	var ready atomic.Bool
	clearTestWrapNode(devices, func(previous func(string, json.RawMessage) (any, error), method string, raw json.RawMessage) (any, error) {
		switch method {
		case "assistant.segment.prepare":
			return nil, rpc.ErrClosed
		case "assistant.segment.receipt":
			if ready.Load() {
				return map[string]any{"session_id": "empty-chat", "prepared": true}, nil
			}
		}
		return previous(method, raw)
	})
	if status, out := clearTestPost(t, s, "lead-chat", ""); status != http.StatusAccepted {
		t.Fatalf("clear did not wait for preparation: %d %v", status, out)
	}
	if reply, err := s.toolConversationSend(ctx, "side-chat", json.RawMessage(`{"id":"lead-chat","text":"Relay during clear"}`)); err != nil || !strings.Contains(reply, "queued") {
		t.Fatalf("relay was not retained: %q %v", reply, err)
	}
	if calls := devices.callsTo("server", DeviceAssistantSend); len(calls) != 0 {
		t.Fatalf("relay reached the old physical session: %s", calls)
	}
	if n := s.queuedFor("lead-chat"); n != 1 {
		t.Fatalf("relay did not remain pending in the public conversation: queued=%d", n)
	}
	pending, err := d.ConversationInputPending(ctx, "server", "lead-chat")
	if err != nil || pending {
		t.Fatalf("relay entered the execution queue before activation: %v %v", pending, err)
	}
	ready.Store(true)
	if status, out := clearTestPost(t, s, "lead-chat", ""); status != http.StatusOK {
		t.Fatalf("clear did not activate: %d %v", status, out)
	}
	waitFor(t, "relay to reach the new segment", func() bool {
		s.logicalHistory().LogicalSweep(ctx)
		calls := devices.callsTo("server", DeviceAssistantSend)
		if len(calls) > 1 {
			t.Fatalf("relay duplicated: %s", calls)
		}
		return len(calls) == 1 && strings.Contains(string(calls[0]), `"session_id":"empty-chat"`) && strings.Contains(string(calls[0]), "Relay during clear")
	})
}

func TestDirectionClearPreservesSupervisionReport(t *testing.T) {
	testkit.Slow(t, "waits out the relay look gap (about 10 s)")
	ctx := t.Context()
	s, d, devices := clearTestFixture(t, proto.StatusIdle, true)
	superviseTimed(t, s, superviseTimings{gather: 900 * time.Millisecond})
	rows, _ := devices.Sessions("server")
	devices.setSessions("server", append(rows, proto.Session{SessionID: "worker-session", Agent: "claude", Status: proto.StatusIdle}))
	todo, err := s.createTodo(ctx, "Direction work", "", "lead-chat", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.superviseTodo(ctx, todo.ID, "lead-chat", []string{"Record the result"}, 30); err != nil {
		t.Fatal(err)
	}
	if err := s.linkTodoAgent(ctx, todo.ID, "server", "worker-session", "Worker", "/example/project", "claude"); err != nil {
		t.Fatal(err)
	}
	const report = "The direction check finished successfully"
	ready := atomic.Bool{}
	var received atomic.Pointer[proto.Item]
	clearTestWrapNode(devices, func(previous func(string, json.RawMessage) (any, error), method string, raw json.RawMessage) (any, error) {
		switch method {
		case "assistant.segment.prepare":
			return nil, rpc.ErrClosed
		case "assistant.segment.receipt":
			if ready.Load() {
				return map[string]any{"session_id": "empty-chat", "prepared": true}, nil
			}
		case DeviceAssistantSend, DeviceSessionItems:
			var p struct {
				SessionID string `json:"session_id"`
				Text      string `json:"text"`
			}
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			if p.SessionID != "empty-chat" {
				break
			}
			if method == DeviceAssistantSend {
				received.Store(&proto.Item{ID: "report-check", Seq: 1, Role: "user", Kind: proto.KindText, Text: p.Text, TS: time.Now()})
				return map[string]any{"session_id": p.SessionID}, nil
			}
			if item := received.Load(); item != nil {
				return map[string]any{"history": "empty", "items": []proto.Item{*item}, "from_seq": 0, "to_seq": 1}, nil
			}
		}
		return previous(method, raw)
	})
	if status, body := clearTestPost(t, s, "lead-chat", ""); status != http.StatusAccepted {
		t.Fatalf("clear did not wait for preparation: %d %v", status, body)
	}
	if reply := s.mcpCall(ctx, "server", "worker-session", "report_to_supervisor", json.RawMessage(`{"kind":"done","text":"The direction check finished successfully"}`), false); reply.IsError {
		t.Fatalf("worker report was refused: %+v", reply)
	}
	// Drive the ordinary supervision digest while the clear still has no target receipt.
	s.sendDigest(ctx)
	if n := s.queuedFor("lead-chat"); n != 1 || len(devices.callsTo("server", DeviceAssistantSend)) != 0 {
		t.Fatalf("supervision report is not held in the relay queue: queued=%d sends=%s", n, devices.callsTo("server", DeviceAssistantSend))
	}
	pending, err := d.ConversationInputPending(ctx, "server", "lead-chat")
	if err != nil || pending {
		t.Fatalf("report entered the execution queue before activation: %v %v", pending, err)
	}
	ready.Store(true)
	if status, body := clearTestPost(t, s, "lead-chat", ""); status != http.StatusOK {
		t.Fatalf("clear did not activate: %d %v", status, body)
	}
	waitFor(t, "worker report to reach the new segment", func() bool {
		s.logicalHistory().LogicalSweep(ctx)
		item := received.Load()
		return item != nil && strings.Contains(item.Text, report)
	})
	// A queued send is confirmed only by its transcript item, at the ordinary relay retry interval.
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.NewTimer(relayLookGap + 5*time.Second)
	defer deadline.Stop()
	for s.queuedFor("lead-chat") != 0 {
		select {
		case <-deadline.C:
			t.Fatal("supervision did not acknowledge the delivered transcript item")
		case <-ticker.C:
			s.drainIfIdle(ctx, "server", "lead-chat")
		}
	}
	calls := devices.callsTo("server", DeviceAssistantSend)
	if len(calls) != 1 || !strings.Contains(string(calls[0]), `"session_id":"empty-chat"`) {
		t.Fatalf("report was not delivered exactly once to the new segment: %s", calls)
	}
	stored, ok := s.todoNow(todo.ID)
	if !ok || stored.DoneAt != nil || stored.Supervision == nil || stored.Supervision.Supervisor != "lead-chat" || stored.Origin != "lead-chat" {
		t.Fatalf("report or clear changed task ownership: %+v", stored)
	}
}

func TestDirectionClearIdleAndBusyStates(t *testing.T) {
	t.Run("at-rest node statuses succeed even with stale hub row or legacy unverified reason", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			rowStatus string
			turnState map[string]any
		}{
			{
				name:      "done node with unknown hub row and legacy reason",
				rowStatus: proto.StatusUnknown,
				turnState: map[string]any{"status": proto.StatusDone, "reason": "segment_turn_unverified"},
			},
			{
				name:      "done node with stale working hub row and legacy reason",
				rowStatus: proto.StatusWorking,
				turnState: map[string]any{"status": proto.StatusDone, "reason": "segment_turn_unverified"},
			},
			{
				name:      "interrupted node with unknown hub row",
				rowStatus: proto.StatusUnknown,
				turnState: map[string]any{"status": proto.StatusInterrupted},
			},
			{
				name:      "offline node with unknown hub row",
				rowStatus: proto.StatusUnknown,
				turnState: map[string]any{"status": proto.StatusOffline},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s, d, devices := clearTestFixture(t, tc.rowStatus, true)
				clearTestWrapNode(devices, func(previous func(string, json.RawMessage) (any, error), method string, raw json.RawMessage) (any, error) {
					if method == "assistant.segment.turn" {
						return tc.turnState, nil
					}
					return previous(method, raw)
				})
				status, out := clearTestPost(t, s, "lead-chat", "")
				if status != http.StatusOK || out["phase"] != "accepted" {
					t.Fatalf("expected idle clear 200 accepted, got HTTP %d: %v", status, out)
				}
				c, err := d.LogicalConversation(t.Context(), "server", "lead-chat")
				if err != nil || c == nil || c.Epoch != 2 {
					t.Fatalf("expected activated cleared segment, got %+v %v", c, err)
				}
			})
		}
	})

	t.Run("running turn without turn ID still refuses without interrupting", func(t *testing.T) {
		s, _, devices := clearTestFixture(t, proto.StatusWorking, true)
		clearTestWrapNode(devices, func(previous func(string, json.RawMessage) (any, error), method string, raw json.RawMessage) (any, error) {
			if method == "assistant.segment.turn" {
				return map[string]any{"status": proto.StatusWorking, "reason": "segment_turn_unverified"}, nil
			}
			return previous(method, raw)
		})
		status, out := clearTestPost(t, s, "lead-chat", "")
		if status != http.StatusConflict || out["code"] != "segment_turn_unverified" {
			t.Fatalf("expected 409 segment_turn_unverified for working unverified turn, got HTTP %d: %v", status, out)
		}
		if calls := devices.callsTo("server", "assistant.segment.interrupt"); len(calls) != 0 {
			t.Fatalf("must not interrupt unverified running turn: %s", calls)
		}
		if calls := devices.callsTo("server", "session.interrupt"); len(calls) != 0 {
			t.Fatalf("must not send session.interrupt: %s", calls)
		}
		if calls := devices.callsTo("server", "assistant.segment.prepare"); len(calls) != 0 {
			t.Fatalf("must not prepare new segment for running turn: %s", calls)
		}
	})

	t.Run("unknown node status fails closed even when cached hub row is idle", func(t *testing.T) {
		s, _, devices := clearTestFixture(t, proto.StatusIdle, true)
		clearTestWrapNode(devices, func(previous func(string, json.RawMessage) (any, error), method string, raw json.RawMessage) (any, error) {
			if method == "assistant.segment.turn" {
				return map[string]any{"status": proto.StatusUnknown, "reason": "segment_turn_unverified"}, nil
			}
			return previous(method, raw)
		})
		status, out := clearTestPost(t, s, "lead-chat", "")
		if status != http.StatusConflict || out["code"] != "segment_turn_unverified" {
			t.Fatalf("expected fail-closed 409 segment_turn_unverified, got HTTP %d: %v", status, out)
		}
		if calls := devices.callsTo("server", "assistant.segment.prepare"); len(calls) != 0 {
			t.Fatalf("must not prepare new segment when node status is unknown: %s", calls)
		}
	})

	t.Run("background work and non-turn busy states report specific refusal codes", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			mutate func(*proto.Session)
			want   string
		}{
			{
				name:   "background task running",
				mutate: func(row *proto.Session) { row.Background = []proto.BackgroundTask{{ID: "bg-1", Kind: "monitor"}} },
				want:   "segment_background_work",
			},
			{
				name:   "queued input waiting",
				mutate: func(row *proto.Session) { row.Queued = []string{"next message"} },
				want:   "busy",
			},
			{
				name:   "compaction running",
				mutate: func(row *proto.Session) { row.Compaction = &proto.Compaction{State: proto.CompactionRunning} },
				want:   "busy",
			},
			{
				name:   "session starting",
				mutate: func(row *proto.Session) { row.Starting = true },
				want:   "busy",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s, _, devices := clearTestFixture(t, proto.StatusDone, true)
				rows, _ := devices.Sessions("server")
				for i := range rows {
					if rows[i].SessionID == "lead-chat" {
						tc.mutate(&rows[i])
					}
				}
				devices.setSessions("server", rows)
				clearTestWrapNode(devices, func(previous func(string, json.RawMessage) (any, error), method string, raw json.RawMessage) (any, error) {
					if method == "assistant.segment.turn" {
						return map[string]any{"status": proto.StatusDone, "reason": "segment_turn_unverified"}, nil
					}
					return previous(method, raw)
				})
				status, out := clearTestPost(t, s, "lead-chat", "")
				if status != http.StatusConflict || out["code"] != tc.want {
					t.Fatalf("expected 409 %s, got HTTP %d: %v", tc.want, status, out)
				}
			})
		}
	})
}

func TestDirectionClearFeedViewBoundary(t *testing.T) {
	ctx := t.Context()
	s, d, _ := clearTestFixture(t, proto.StatusIdle, true)
	put := func(id string) string {
		t.Helper()
		at := time.Now().UTC()
		data, err := json.Marshal(map[string]any{"fallback": id, "sections": []any{}})
		if err != nil {
			t.Fatal(err)
		}
		if err := d.CreateAssistantView(ctx, db.AssistantViewRow{ID: id, Conversation: "lead-chat", MachineID: "server", View: data, Version: 1, CreatedAt: at, UpdatedAt: at},
			db.FeedRow{ID: id + "-feed", Conversation: "lead-chat", Kind: "view", Ref: id, At: at}); err != nil {
			t.Fatal(err)
		}
		key := wire.AssistantBlockKey(id+"-item", 0)
		if _, err := d.RegisterAssistantViewBlock(ctx, db.AssistantViewBlockRow{Conversation: "lead-chat", Key: key, MachineID: "server", ItemID: id + "-item", View: data, CreatedAt: at}); err != nil {
			t.Fatal(err)
		}
		for _, target := range []string{id, key} {
			_, created, err := d.BeginAssistantViewAction(ctx, db.AssistantViewActionRow{Conversation: "lead-chat", Key: target, Action: "confirm", ClientMsgID: target + "-input", MessageID: target + "-reply", MachineID: "server", Text: "Confirm", At: at}, 1)
			if err != nil || !created {
				t.Fatalf("seed view action %s: %v (%v)", target, created, err)
			}
		}
		return key
	}
	before := put("view-before-clear")
	if status, out := clearTestPost(t, s, "lead-chat", ""); status != http.StatusOK {
		t.Fatalf("clear HTTP %d: %v", status, out)
	}
	after := put("view-after-clear")
	for _, c := range []struct{ path, want, absent, block, otherBlock string }{
		{"", "view-after-clear", "view-before-clear", after, before},
		{"?paginate=1&before_clear=1", "view-before-clear", "view-after-clear", before, after},
	} {
		status, body := conversationSwitchTestCall(t, s, http.MethodGet, "/api/v1/assistant/conversations/lead-chat/feed"+c.path, "", "")
		var snapshot struct {
			Views   map[string]json.RawMessage `json:"views"`
			Actions map[string]json.RawMessage `json:"view_actions"`
			Blocks  []string                   `json:"view_blocks"`
		}
		if err := json.Unmarshal(body, &snapshot); err != nil || status != http.StatusOK {
			t.Fatalf("feed HTTP %d: %s (%v)", status, body, err)
		}
		if len(snapshot.Actions) != 2 || snapshot.Actions[c.want] == nil || snapshot.Actions[c.block] == nil {
			t.Errorf("feed %q exposed actions from the wrong side of the boundary: %s", c.path, body)
		}
		if !strings.Contains(string(snapshot.Views[c.want]), c.want) || snapshot.Views[c.absent] != nil || len(snapshot.Blocks) != 1 || snapshot.Blocks[0] != c.block {
			t.Errorf("feed %q did not honor the clear boundary: %s (unexpected block %s)", c.path, body, c.otherBlock)
		}
	}
}

func TestDirectionClearFirstContext(t *testing.T) {
	ctx := t.Context()
	s, _, _ := clearTestFixture(t, proto.StatusIdle, true)
	todo, err := s.createTodo(ctx, "Latest direction work", "", "lead-chat", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.createTodo(ctx, "Other direction work", "", "side-chat", ""); err != nil {
		t.Fatal(err)
	}
	if status, out := clearTestPost(t, s, "lead-chat", ""); status != http.StatusOK {
		t.Fatalf("clear HTTP %d: %v", status, out)
	}
	editDirections(t, s, func(m map[string]*directionowner.Direction) {
		m["lead-chat"] = &directionowner.Direction{Notes: "Latest direction instruction"}
	})
	s.memoryEntries = &memEntrySource{entries: []proto.AssistantEntry{
		{Type: "decision", By: "user", Trust: "user_verbatim", Status: "active", Text: "Respect the current decision", At: time.Now(), Scope: proto.AssistantEntryScope{Executor: "assistant", Personal: true}},
		{Type: "decision", By: "user", Trust: "user_verbatim", Status: "active", Text: "Other project decision", At: time.Now(), Scope: proto.AssistantEntryScope{Executor: "assistant", Project: []string{"other-project"}, Personal: true}},
	}}
	s.live.cache.Publish(&prompts.Snapshot{Tasks: []prompts.SnapshotTask{{Title: "Old cached direction work", Owner: prompts.SnapshotOwner{Origin: "lead-chat"}}}}, nil, false, 0, time.Now())
	answer, ok, err := s.NodeAnswer(ctx, "server", "assistant.context", json.RawMessage(`{"session_id":"empty-chat","recovery_id":"previous-context"}`))
	if err != nil || !ok {
		t.Fatalf("first context: %+v %t %v", answer, ok, err)
	}
	out := answer.(ContextResult)
	for _, want := range []string{"Latest direction work", "Latest direction instruction", "Respect the current decision"} {
		if !strings.Contains(out.Text, want) {
			t.Fatalf("first context omitted %q: %+v", want, out)
		}
	}
	for _, absent := range []string{"Old cached direction work", "Other direction work", "Other project decision"} {
		if strings.Contains(out.Text, absent) {
			t.Fatalf("first context included %q: %+v", absent, out)
		}
	}
	if out.Recovery != "" {
		t.Fatalf("first context included compaction recovery: %+v", out)
	}
	if stored, found := s.todoNow(todo.ID); !found || stored.Origin != "lead-chat" {
		t.Fatalf("clear moved direction work: %+v", stored)
	}
}

// profileRig is clearTestFixture on Claude Code for the managed private profile tests (#33900): managed gw-key and gw-b
// (API keys; gw-key's are secrets no answer may show), gw-oauth and gw-oauth-2 (signed in through their own profiles),
// native claude and claude-alt, and the default on gw-key. Its node says Claude Code's sign-in is signedIn, prepares a
// cleared segment on the launcher asked (refusing claude and gw-oauth as signed out, or any with prepareErr), and
// refuses a send naming claude as it refuses resuming a managed private profile's transcript out of it (refused).
type profileRig struct {
	s          *Service
	d          *db.DB
	devices    *devsOver
	signedIn   string
	prepareErr error
	refused    int
}

const profileSecretKey, profileSecretEnv = "sk-example-secret", "ANTHROPIC_AUTH_TOKEN=example-secret-token"

// profileRows are idle assistant rows of Claude Code, each "session:launcher".
func profileRows(rows ...string) []proto.Session {
	var out []proto.Session
	for _, row := range rows {
		id, launcher, _ := strings.Cut(row, ":")
		out = append(out, proto.Session{SessionID: id, Assistant: true, Cwd: "/home/u/.persona/assistant", Agent: "claude", Launcher: launcher, Status: proto.StatusIdle})
	}
	return out
}

// putProfileLaunchers saves the rig's managed connections named, all four by default.
func putProfileLaunchers(t *testing.T, s *Service, names ...string) {
	t.Helper()
	keys := map[string][2]string{"gw-key": {profileSecretKey, profileSecretEnv}, "gw-b": {"example-key"}}
	var out []models.StoredLauncher
	for _, name := range strings.Fields(cmp.Or(strings.Join(names, " "), "gw-key gw-b gw-oauth gw-oauth-2")) {
		out = append(out, models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: name, Agent: "claude", BaseURL: "https://" + name + ".example", APIKey: keys[name][0], Env: keys[name][1]}})
	}
	putLaunchers(t, s, out...)
}

func newProfileRig(t *testing.T, rows ...string) *profileRig {
	t.Helper()
	s, d, devices := clearTestFixture(t, proto.StatusIdle, true)
	r := &profileRig{s: s, d: d, devices: devices, signedIn: proto.ClaudeNotLoggedIn}
	putProfileLaunchers(t, s)
	setModel(t, s, "assistant", ModelBinding{Provider: "launcher.gw-key"})
	devices.setSessions("server", profileRows(rows...))
	s.hub.(*fakeHub).launcherList = []proto.Launcher{{Name: "claude", Agent: "claude", Assistant: true}, {Name: "claude-alt", Agent: "claude", Assistant: true}}
	take := func(raw json.RawMessage) (any, error) {
		var p struct{ Launcher string }
		if _ = json.Unmarshal(raw, &p); p.Launcher == "claude" {
			r.refused++
			return nil, &rpc.Error{Code: "assistant_launcher_profile_switch", Data: json.RawMessage(`{"delivered":"none"}`)}
		}
		return map[string]any{"ok": true}, nil
	}
	s.hub.(*fakeHub).answerNode(DeviceAssistantSend, func(_ string, raw json.RawMessage) (any, error) { return take(raw) })
	clearTestWrapNode(devices, func(previous func(string, json.RawMessage) (any, error), method string, raw json.RawMessage) (any, error) {
		var p struct{ Launcher string }
		_ = json.Unmarshal(raw, &p)
		switch {
		case method == "assistant.segment.check":
			return devicewire.SegmentTarget{Registered: true, Engine: "claude", SupervisionPolicy: true, Prepare: true}, nil
		case method == "claude.auth_status":
			return proto.ClaudeAuthStatus{State: r.signedIn}, nil
		case method == "assistant.segment.prepare" && (p.Launcher == "claude" || p.Launcher == "gw-oauth"):
			return nil, &rpc.Error{Code: proto.TurnErrorNotLoggedIn, Message: "not signed in", Data: json.RawMessage(`{"delivered":"none"}`)}
		case method == "assistant.segment.prepare" && r.prepareErr != nil:
			return nil, r.prepareErr
		case method == "assistant.segment.prepare":
			devices.mu.Lock()
			defer devices.mu.Unlock()
			row := profileRows(fmt.Sprintf("segment-%d:%s", len(devices.machines["server"].sessions), p.Launcher))[0]
			devices.machines["server"].sessions = append(devices.machines["server"].sessions, row)
			return map[string]any{"session_id": row.SessionID, "prepared": true}, nil
		case method == DeviceAssistantSend || method == DeviceSessionSend:
			return take(raw)
		}
		return previous(method, raw)
	})
	return r
}

// deliver sends conversation sid a message with params as the hub does: the send's params, the node call, and the queue
// a switched conversation's segment starts with. A send the node refused is an error too.
func (r *profileRig) deliver(t *testing.T, sid string, params map[string]any) (map[string]any, error) {
	t.Helper()
	before := r.refused
	p, err := send(t, r.s, sid, params)
	if err == nil {
		p["session_id"] = sid
		err = r.s.call(t.Context(), "server", DeviceAssistantSend, p, &json.RawMessage{})
	}
	if c, _ := r.d.LogicalConversation(t.Context(), "server", sid); err == nil && c != nil && c.Epoch > 1 {
		err = r.s.logicalHistory().DrainLogicalInput(t.Context(), r.d, c)
	}
	if err == nil && r.refused != before {
		err = errors.New("the node refused the send")
	}
	return p, err
}

// clear asks in lang to clear conversation sid at its epoch as the apps do: again while background work an earlier
// clear left keeps it busy, and once accepted, again for its outcome when its switch settled.
func (r *profileRig) clear(t *testing.T, sid, op string, lang i18n.Lang) (int, map[string]any) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"machine_id": "server", "operation_id": op, "expected_epoch": r.epoch(t, sid)})
	var res *httptest.ResponseRecorder
	ask := func() bool {
		res = appRequest(t, r.s, http.MethodPost, "/api/v1/assistant/conversations/"+sid+"/clear", string(body), string(lang))
		return res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), `"code":"busy"`)
	}
	waitFor(t, "the conversation to take a clear", ask)
	if res.Code == http.StatusOK || res.Code == http.StatusAccepted {
		waitFor(t, "the clear to settle", func() bool { // reconciled as the history loop's sweep does after a lock conflict
			c, _ := r.d.LogicalConversation(t.Context(), "server", sid)
			if c != nil && c.Switch != nil {
				r.s.logicalHistory().LogicalSweep(t.Context())
			}
			return c != nil && c.Switch == nil
		})
		conversationSwitchTestSettle(t, r.s)
		ask()
	}
	var out map[string]any
	_ = json.Unmarshal(res.Body.Bytes(), &out)
	return res.Code, out
}

// pick saves launcher in place as conversation sid's active segment's pick, as before the check, once its row is free.
func (r *profileRig) pick(t *testing.T, sid, launcher string) {
	t.Helper()
	c, _ := r.d.LogicalConversation(t.Context(), "server", sid)
	waitFor(t, "the segment's pick to save", func() bool {
		err := r.d.SetConversationPick(t.Context(), "server", sid, c.Epoch, db.ConversationPick{Launcher: launcher})
		if err != nil && !errors.Is(err, db.ErrConversationRowLocked) {
			t.Fatal(err)
		}
		return err == nil
	})
}

// epoch is conversation sid's epoch, 1 before it has a logical row.
func (r *profileRig) epoch(t *testing.T, sid string) int64 {
	if c, _ := r.d.LogicalConversation(t.Context(), "server", sid); c != nil {
		return c.Epoch
	}
	return 1
}

// active is the launcher conversation sid's active segment runs, "" before it switched.
func (r *profileRig) active(t *testing.T, sid string) string {
	if c, _ := r.d.LogicalConversation(t.Context(), "server", sid); c != nil && c.Epoch > 1 {
		a, _ := c.Active()
		return a.Launcher
	}
	return ""
}

// isSwitchRefusal is a refusal that asks for a switch with a handoff (explicit_switch_required).
func isSwitchRefusal(err error) bool {
	refusal := (*rpc.Error)(nil)
	return errors.As(err, &refusal) && strings.Contains(string(refusal.Data), `"reason":"explicit_switch_required"`)
}

// A direction lead whose transcript is in a managed connection's private profile (gw-key) is switched in place to
// native claude, sent to, then cleared; the node refuses a resume out of that profile and claude's signed-out profile.
func TestDirectionClearManagedProfileScenario(t *testing.T) {
	ctx := t.Context()
	r := newProfileRig(t, "lead-chat:gw-key")
	s := r.s
	// Cleared once already, its active segment is a later one. A pick saved in place as before the fix leaves it stuck.
	if status, out := r.clear(t, "lead-chat", "first-clear", i18n.En); status != http.StatusOK || r.active(t, "lead-chat") != "gw-key" {
		t.Fatalf("first clear HTTP %d %v on %q", status, out, r.active(t, "lead-chat"))
	}
	r.pick(t, "lead-chat", "claude")
	if _, err := r.deliver(t, "lead-chat", map[string]any{"client_msg_id": "stuck"}); err == nil {
		t.Fatal("the stuck conversation's send went")
	}
	// Clear rescues it on the connection it ran on, since claude's new-conversation profile is signed out, and says so.
	if status, out := r.clear(t, "lead-chat", "rescue-clear", i18n.En); status != http.StatusOK || r.active(t, "lead-chat") != "gw-key" {
		t.Fatalf("clear of the stuck conversation HTTP %d %v on %q", status, out, r.active(t, "lead-chat"))
	}
	if code, feed := conversationSwitchTestCall(t, s, http.MethodGet, "/api/v1/assistant/conversations/lead-chat/feed", "", ""); code != http.StatusOK || !strings.Contains(string(feed), "clear-signed-out-rescue-clear") || !strings.Contains(string(feed), "gw-key") {
		t.Errorf("the cleared feed does not show the connection Clear continued on: %d %s", code, feed)
	}
	// The in-place switch is now refused for a switch with a handoff, and the next send goes where the transcript is.
	if res := putPick(t, s, "lead-chat", `{"launcher":"claude"}`); res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), `"reason":"explicit_switch_required"`) || r.active(t, "lead-chat") != "gw-key" {
		t.Errorf("in-place switch out of the managed profile: %d %s, now on %q", res.Code, res.Body.String(), r.active(t, "lead-chat"))
	}
	if _, err := r.deliver(t, "lead-chat", map[string]any{"client_msg_id": "after-refused-switch"}); err != nil {
		t.Errorf("send after the refused switch: %v", err)
	}
	// A message naming native claude itself is refused the same way before it reaches the node.
	before := r.refused
	_, err := send(t, s, "lead-chat", map[string]any{"launcher": "claude"})
	direct := s.call(ctx, "server", DeviceAssistantSend, map[string]any{"session_id": "lead-chat", "text": "hi", "client_msg_id": "direct", "launcher": "claude"}, &json.RawMessage{})
	for _, err := range []error{err, direct} {
		if !isSwitchRefusal(err) || r.refused != before {
			t.Errorf("a message naming claude: %v (node refusals %d -> %d)", err, before, r.refused)
		}
	}
	// A clear that does not commit leaves no notice of a connection it never moved to.
	r.prepareErr = &rpc.Error{Code: "rate_limited", Data: json.RawMessage(`{"delivered":"none"}`)}
	r.pick(t, "lead-chat", "claude")
	if status, out := r.clear(t, "lead-chat", "failed-clear", i18n.En); status != http.StatusConflict || out["code"] != "segment_clear_unavailable" {
		t.Fatalf("clear refused by the fallback's preparation: HTTP %d %v", status, out)
	}
	if items, err := s.feedItems(ctx, "lead-chat", time.Time{}); err != nil || strings.Contains(fmt.Sprint(items), "clear-signed-out-failed-clear") {
		t.Errorf("a failed clear left a notice: %v %v", items, err)
	}
	// Without a fallback (sign-in unknown), Clear's refusal is the node's reason, naming the connection.
	r.prepareErr, r.signedIn = nil, proto.ClaudeAuthUnknown
	if status, out := r.clear(t, "lead-chat", "refused-clear", i18n.En); status != http.StatusConflict || out["code"] != "segment_clear_not_logged_in" || out["launcher"] != "claude" || !strings.Contains(fmt.Sprint(out["message"]), "claude") {
		t.Fatalf("clear refused for a signed-out profile: HTTP %d %v", status, out)
	}
}

// A message naming native claude on a never-switched conversation on gw-key is refused before the node as a pick of it
// is, keeping the pick book as it was: side chats with and without a pick, and a Lark one (#33900, review 2 R2-3).
func TestPerMessageLauncherStaysInTheManagedProfile(t *testing.T) {
	ctx := t.Context()
	r := newProfileRig(t, "side-nopick:gw-key", "side-withpick:gw-key", "lark-chat:gw-key")
	r.s.originSet(ctx, "server", "lark-chat", conversationhistory.OriginLarkAgent, "lark-ext", "lark-ext")
	if res := putPick(t, r.s, "side-withpick", `{"launcher":"gw-key","effort":"high"}`); res.Code != http.StatusOK {
		t.Fatalf("a pick on gw-key: %d %s", res.Code, res.Body.String())
	}
	for _, sid := range []string{"side-nopick", "side-withpick", "lark-chat"} {
		before, had := r.s.models().ModelPickOf(ctx, "server", sid)
		if _, err := r.deliver(t, sid, map[string]any{"launcher": "claude", "client_msg_id": sid + "-claude"}); !isSwitchRefusal(err) {
			t.Fatalf("%s: a message naming claude: %v", sid, err)
		}
		if after, has := r.s.models().ModelPickOf(ctx, "server", sid); has != had || after.Launcher != before.Launcher {
			t.Fatalf("%s: the refused message changed the pick book: %+v -> %+v", sid, before, after)
		}
		if p, err := r.deliver(t, sid, map[string]any{"client_msg_id": sid + "-next"}); err != nil || p["launcher"] != "gw-key" {
			t.Fatalf("%s: the next message: %v %v", sid, p["launcher"], err)
		}
	}
}

// A Lark conversation follows its purpose's default on every message, with no picker or Clear to recover: on gw-key it
// keeps gw-key when that default moves to native claude, as every conversation following a default does (R2-1).
func TestLarkConversationKeepsItsManagedProfile(t *testing.T) {
	ctx := t.Context()
	r := newProfileRig(t, "lark-orig:gw-key", "larkx-chat:gw-key")
	r.s.originSet(ctx, "server", "lark-orig", conversationhistory.OriginLarkAgent, "lark-ext", "lark-ext")
	r.s.originSet(ctx, "server", "larkx-chat", conversationhistory.OriginChannel, "larkx", "larkx")
	setModel(t, r.s, models.PurposeLarkAgent, ModelBinding{Provider: "launcher.claude"})
	for _, sid := range []string{"lark-orig", "larkx-chat"} {
		if p, err := r.deliver(t, sid, map[string]any{"client_msg_id": sid}); err != nil || p["launcher"] != "gw-key" {
			t.Fatalf("%s: send after the default moved to claude: %v %v", sid, p["launcher"], err)
		}
		if code, out := r.clear(t, sid, "clear-"+sid, i18n.En); code != http.StatusConflict || out["code"] != "segment_clear_ineligible" {
			t.Fatalf("%s: clear HTTP %d %v, want none for a Lark conversation", sid, code, out)
		}
	}
}

// chatPool is execution pool "chat": its candidate is native claude, or gw-b for the one read after moving is set.
type chatPool struct{ moving atomic.Bool }

func (*chatPool) LookupNodePool(context.Context, string) (proto.ExecutionPoolID, error) {
	return "chat", nil
}

func (p *chatPool) ResolvePurposePool(context.Context, string, string) (proto.ExecutionPoolResolveResult, error) {
	return proto.ExecutionPoolResolveResult{PoolID: "chat", Kind: proto.ExecutionPoolNode, Machine: "server",
		Launcher: map[bool]string{false: "claude", true: "gw-b"}[p.moving.Swap(false)], Verdict: proto.CombinationVerdict{Level: proto.CombinationAllowed}}, nil
}

// What the hub relays to a never-switched main chat or background supervisor on gw-key, and what the owner types to it,
// keeps gw-key when the default leaves its managed profile: the default, the main chat's pool (also one that moves out
// after the owner's check) or the supervisor's role fallback while gw-key is unhealthy; a relay with no hub row, too.
func TestRelaysKeepTheManagedProfile(t *testing.T) {
	for _, leave := range []string{"default", "pool", "pool moves", "role fallback", "no row"} {
		t.Run(leave, func(t *testing.T) {
			ctx, pool, want := t.Context(), &chatPool{}, map[bool]any{false: "gw-key", true: "gw-b"}[leave == "pool moves"]
			r := newProfileRig(t, "main-chat:gw-key", "bg-sup:gw-key")
			setSettings(t, r.s, func(cfg *Settings) { cfg.Main, cfg.BackgroundSupervisor = "main-chat", "bg-sup" })
			switch chat := proto.ExecutionPoolID("chat"); leave {
			case "pool", "pool moves":
				r.s.models().SetPoolPort(pool)
				if err := r.s.models().WriteModelRecord(ctx, models.PurposeMain, modelRecordOf(t, r.s, models.PurposeMain).Revision, ModelBinding{Provider: "launcher.gw-key"}, nil, false, &chat); err != nil {
					t.Fatal(err)
				}
			case "role fallback":
				setCollaborationRoles(t, r.s, true)
				var roles struct{ Revision int64 }
				if g := request(r.s, http.MethodGet, "/api/v1/model-roles", ""); json.Unmarshal(g.Body.Bytes(), &roles) != nil {
					t.Fatalf("GET the roles: HTTP %d %s", g.Code, g.Body.String())
				}
				body := fmt.Sprintf(`{"revision":%d,"candidates":[{"launcher":"gw-key"},{"launcher":"claude"}]}`, roles.Revision)
				if w := request(r.s, http.MethodPut, "/api/v1/model-roles/supervise", body); w.Code != http.StatusOK {
					t.Fatalf("PUT the supervisor's role: HTTP %d %s", w.Code, w.Body.String())
				}
				r.s.models().RecordHealth(ctx, "server", "gw-key", models.HealthResult{Agent: "claude", Err: "upstream 503", Kind: models.ErrKindOther})
			default:
				setModel(t, r.s, "assistant", ModelBinding{Provider: "launcher.claude"})
			}
			if leave == "no row" {
				r.devices.setSessions("server", nil)
			}
			for _, sid := range []string{"main-chat", "bg-sup"} {
				if wake := map[string]any{"text": "wake"}; r.s.a2aHop.A2AAssistantWakeModel(ctx, "server", sid, wake) != nil || wake["launcher"] != nil && wake["launcher"] != "gw-key" {
					t.Errorf("%s's wake runs on %v, want what it ran", sid, wake["launcher"])
				}
				if _, _, err := r.s.sendRelay(ctx, "server", sid, relayMsg{Tool: noticeTool, Text: "Task completed", At: time.Now()}); err != nil {
					t.Errorf("a notice relayed to %s: %s", sid, rpcCode(err))
				}
				if leave == "no row" {
					continue
				}
				pool.moving.Store(leave == "pool moves") // its check reads gw-b, and any later read claude
				if p, err := r.deliver(t, sid, map[string]any{"client_msg_id": "owner-" + sid}); err != nil || p["launcher"] != want {
					t.Errorf("the owner's message to %s runs on %v (%v), want %v", sid, p["launcher"], err, want)
				}
			}
		})
	}
}

// A conversation on gw-key, which can't run here, passes over a recovery substitute that would leave its managed profile
// (claude) for the next one configured (gw-b), named in the note; with only claude configured nothing is sent (R3-2).
func TestRecoverySubstituteKeepsTheManagedProfile(t *testing.T) {
	r := newProfileRig(t, "side-chat:gw-key", "larkx-chat:gw-key")
	r.s.originSet(t.Context(), "server", "larkx-chat", conversationhistory.OriginChannel, "larkx", "larkx")
	putLaunchers(t, r.s, models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw-key", Agent: "claude", BaseURL: "https://gw-key.example", APIKey: profileSecretKey, OwnService: proto.OwnServiceSkip}},
		models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw-b", Agent: "claude", BaseURL: "https://gw-b.example", APIKey: "example-key"}})
	f := r.s.hub.(*fakeHub)
	recovery := func(fallbacks ...string) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.ownServices = map[string]proto.OwnServiceState{"server/claude": {Agent: "claude", Known: true, Own: true}} // gw-key skips it
		f.hello.Models.LauncherRecovery = map[string]LauncherRecovery{"server": {WaitSeconds: 1, Fallbacks: map[string][]string{"gw-key": fallbacks}}}
	}
	recovery("claude", "gw-b")
	for _, sid := range []string{"side-chat", "larkx-chat"} {
		ctx, note := models.WithLauncherNote(t.Context())
		p, err := r.s.SendParams(ctx, SendParams{MachineID: "server", SessionID: sid, Lang: "en", Params: map[string]any{"text": "hi"}})
		if err != nil || p["launcher"] != "gw-b" || !strings.Contains(*note, "gw-b") || strings.Contains(*note, "claude") {
			t.Fatalf("%s: runs on %v, note %q (%v), want gw-b", sid, p["launcher"], *note, err)
		}
		if p["session_id"] = sid; r.s.call(ctx, "server", DeviceAssistantSend, p, &json.RawMessage{}) != nil || r.refused != 0 {
			t.Fatalf("%s: the node refused gw-b", sid)
		}
	}
	recovery("claude")
	_, err := r.s.SendParams(t.Context(), SendParams{MachineID: "server", SessionID: "side-chat", Lang: "en", Params: map[string]any{"text": "hi"}})
	if want := i18n.T(i18n.En, "assistant-start.launcher_substitute_leaves_profile", i18n.Args{"launcher": "gw-key", "machine": "server", "to": "claude"}); err == nil || err.Error() != want {
		t.Fatalf("with only claude configured: %v, want %q", err, want)
	}
}

// A direction lead on gw-key pinned to native claude runs on gw-key, switched or not: a pin out of the managed profile is
// skipped as one of another engine is. A Clear falling back from signed-out claude moves the pin along (R2-2).
func TestDirectionPinOutOfTheManagedProfile(t *testing.T) {
	ctx := t.Context()
	r := newProfileRig(t, "lead-chat:gw-key")
	if code, raw := conversationSwitchTestCall(t, r.s, http.MethodPut, "/api/v1/model-config/direction-pins/lead-chat", "full", `{"provider":"launcher.claude"}`); code != http.StatusOK {
		t.Fatalf("PUT the direction pin: HTTP %d %s", code, raw)
	}
	sends := func(ids ...string) {
		t.Helper()
		for _, id := range ids {
			if p, err := r.deliver(t, "lead-chat", map[string]any{"client_msg_id": id}); err != nil || p["launcher"] != "gw-key" {
				t.Fatalf("%s: %v %v", id, p["launcher"], err)
			}
		}
	}
	pin := func() string { p, _ := r.s.models().DirectionModelPin(ctx, "lead-chat"); return p.Provider }
	sends("unswitched")
	if code, out := r.clear(t, "lead-chat", "clear", i18n.En); code != http.StatusOK || r.active(t, "lead-chat") != "gw-key" {
		t.Fatalf("clear: HTTP %d %v", code, out)
	}
	sends("cleared-1", "cleared-2", "cleared-3")
	if res := request(r.s, http.MethodDelete, "/api/v1/assistant/conversations/lead-chat/model", ""); res.Code != http.StatusOK || pin() != "launcher.claude" {
		t.Fatalf("DELETE …/model: %d %s, pin %q", res.Code, res.Body.String(), pin())
	}
	sends("after-delete")
	r.pick(t, "lead-chat", "claude")
	if code, out := r.clear(t, "lead-chat", "fallback-clear", i18n.En); code != http.StatusOK || r.active(t, "lead-chat") != "gw-key" || pin() != "launcher.gw-key" {
		t.Fatalf("clear falling back from signed-out claude: HTTP %d %v, pin %q", code, out, pin())
	}
	sends("after-fallback-1", "after-fallback-2")
}

// The managed private profile boundary across conversations and connections (#33900, review 2): defaults, stale picks
// and their recovery in each language, in-place moves between connections, a signed-out profile's Clear, a removed
// connection, and a switched conversation's stale pick recovered by a switch.
func TestManagedProfileBoundaryMatrix(t *testing.T) {
	ctx := t.Context()
	r := newProfileRig(t, "main-chat:gw-key", "lead-chat:gw-key", "task-chat:gw-key", "side-chat:gw-key", "native-main:claude", "oauth-side:gw-oauth", "switched-side:gw-key")
	s := r.s
	setSettings(t, s, func(v *Settings) { v.Main = "main-chat" })
	s.originSet(ctx, "server", "task-chat", conversationhistory.OriginTask, "task-1", "")
	setModel(t, s, "assistant", ModelBinding{Provider: "launcher.claude"})
	for _, sid := range []string{"main-chat", "lead-chat", "task-chat"} {
		if p, err := r.deliver(t, sid, map[string]any{"client_msg_id": "default-" + sid}); err != nil || p["launcher"] != "gw-key" {
			t.Fatalf("%s following the default to claude: %v %v", sid, p["launcher"], err)
		}
	}
	stale := func() {
		if err := s.models().SetModelPick(ctx, "side-chat", &models.ModelPick{MachineID: "server", Launcher: "claude"}); err != nil {
			t.Fatal(err)
		}
	}
	stale()
	seen := map[string]bool{}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		err := s.sendModel(ctx, "server", "side-chat", map[string]any{"client_msg_id": "stale-" + string(lang)}, lang)
		want := i18n.T(lang, "assistant-conversation_segments.profile_pick_stale", i18n.Args{"launcher": "claude", "previous": "gw-key"})
		if refusal := (*rpc.Error)(nil); !errors.As(err, &refusal) || refusal.Message != want || seen[want] || !strings.Contains(string(refusal.Data), `"previous":"gw-key"`) {
			t.Fatalf("%s: send on a stale pick: %v", lang, err)
		}
		seen[want] = true
	}
	for _, c := range []struct{ method, body, want string }{{http.MethodPut, `{"launcher":"gw-key"}`, "gw-key"}, {http.MethodPut, `{"launcher":"gw-b"}`, "gw-b"}, {http.MethodDelete, "", "gw-key"}} {
		stale()
		if res := appRequest(t, s, c.method, "/api/v1/assistant/conversations/side-chat/model", c.body, "en"); res.Code != http.StatusOK {
			t.Fatalf("%s %s on a stale pick: %d %s", c.method, c.body, res.Code, res.Body.String())
		}
		if p, err := r.deliver(t, "side-chat", map[string]any{"client_msg_id": "recovered-" + c.want + c.method}); err != nil || p["launcher"] != c.want {
			t.Fatalf("send after %s %s: %v %v", c.method, c.body, p["launcher"], err)
		}
	}
	for _, c := range []struct {
		sid, launcher string
		code          int
	}{
		{"side-chat", "claude", http.StatusConflict}, {"side-chat", "gw-b", http.StatusOK}, {"side-chat", "gw-oauth", http.StatusConflict},
		{"oauth-side", "gw-key", http.StatusConflict}, {"oauth-side", "gw-oauth-2", http.StatusConflict},
		// Out of no private profile: the node refuses no resume there, though moving into a signed-in profile hands off.
		{"native-main", "claude-alt", http.StatusOK}, {"native-main", "gw-key", http.StatusOK}, {"native-main", "gw-oauth", http.StatusOK},
	} {
		if res := putPick(t, s, c.sid, `{"launcher":"`+c.launcher+`"}`); res.Code != c.code || c.code == http.StatusConflict && !strings.Contains(res.Body.String(), `"reason":"explicit_switch_required"`) {
			t.Fatalf("%s to %s in place: %d %s", c.sid, c.launcher, res.Code, res.Body.String())
		}
	}
	// A signed-out managed profile's Clear says which connection, in each language.
	r.devices.setSessions("server", profileRows("lead-chat:gw-oauth", "side-chat:gw-key", "switched-side:gw-key"))
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		want := i18n.T(lang, "assistant-conversation_segments.segment_clear_not_logged_in", i18n.Args{"launcher": "gw-oauth"})
		if code, out := r.clear(t, "lead-chat", "clear-oauth-"+string(lang), lang); code != http.StatusConflict || out["code"] != "segment_clear_not_logged_in" || out["launcher"] != "gw-oauth" || out["message"] != want || seen[want] {
			t.Fatalf("%s: clear on signed-out gw-oauth: HTTP %d %v", lang, code, out)
		}
		seen[want] = true
	}
	// Removed, gw-key keeps no conversation in its profile.
	putProfileLaunchers(t, s, "gw-b", "gw-oauth")
	if res := putPick(t, s, "side-chat", `{"launcher":"claude"}`); res.Code != http.StatusOK {
		t.Fatalf("pick of claude after gw-key was removed: %d %s", res.Code, res.Body.String())
	}
	// A switched conversation whose segment kept a pick out of its profile (gw-oauth on gw-key) is recovered by a switch.
	putProfileLaunchers(t, s)
	switchTo := func(op string, epoch int64) {
		body, _ := json.Marshal(map[string]any{"source_machine_id": "server", "operation_id": op, "expected_epoch": epoch, "machine_id": "server", "launcher": "gw-key"})
		if code, raw := conversationSwitchTestCall(t, s, http.MethodPost, "/api/v1/assistant/conversations/switched-side/switch", "", string(body)); code != http.StatusOK && code != http.StatusAccepted {
			t.Fatalf("switch %s: HTTP %d %s", op, code, raw)
		}
		c, _ := r.d.LogicalConversation(ctx, "server", "switched-side")
		if err := s.logicalHistory().AdvanceLogicalSwitch(ctx, r.d, c, nil); err != nil {
			t.Fatalf("switch %s: %v", op, err)
		}
	}
	switchTo("first-switch", 1)
	if _, err := r.deliver(t, "switched-side", map[string]any{"client_msg_id": "switched-first"}); err != nil {
		t.Fatalf("first turn after the switch: %v", err)
	}
	r.pick(t, "switched-side", "gw-oauth")
	if res := putPick(t, s, "switched-side", `{"launcher":"gw-key"}`); res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), `"reason":"explicit_switch_required"`) {
		t.Fatalf("switched gw-oauth to gw-key in place: %d %s", res.Code, res.Body.String())
	}
	if switchTo("recovery-switch", 2); r.active(t, "switched-side") != "gw-key" || r.epoch(t, "switched-side") != 3 {
		t.Fatalf("after the recovery switch epoch %d runs %q", r.epoch(t, "switched-side"), r.active(t, "switched-side"))
	}
}

// A Clear falling back from signed-out claude to gw-key says so in the owner's language in the feed the apps read, showing
// none of gw-key's secrets; a stored refusal whose intent is lost still answers (#33900, review 2).
func TestDirectionClearFallbackNoticeLanguagesAndSecrets(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		t.Run(string(lang), func(t *testing.T) {
			r := newProfileRig(t, "lead-chat:gw-key")
			f := r.s.hub.(*fakeHub)
			f.mu.Lock()
			f.hello.Locale = string(lang)
			f.mu.Unlock()
			if code, out := r.clear(t, "lead-chat", "first-clear", lang); code != http.StatusOK {
				t.Fatalf("first clear: HTTP %d %v", code, out)
			}
			r.pick(t, "lead-chat", "claude")
			code, out := r.clear(t, "lead-chat", "fallback-clear", lang)
			feed := appRequest(t, r.s, http.MethodGet, "/api/v1/assistant/conversations/lead-chat/feed", "", string(lang))
			want := i18n.T(lang, "assistant-conversation_segments.clear_signed_out_notice", i18n.Args{"launcher": "claude", "fallback": "gw-key"})
			if code != http.StatusOK || feed.Code != http.StatusOK || !strings.Contains(feed.Body.String(), "clear-signed-out-fallback-clear") || !strings.Contains(feed.Body.String(), want) {
				t.Fatalf("fallback clear HTTP %d %v; feed %d %s", code, out, feed.Code, feed.Body.String())
			}
			if all := fmt.Sprint(out) + feed.Body.String(); strings.Contains(all, profileSecretKey) || strings.Contains(all, "example-secret-token") {
				t.Fatalf("a secret of gw-key in the clear's answer or the feed: %s", all)
			}
		})
	}
	t.Run("lost intent", func(t *testing.T) {
		ctx := t.Context()
		r := newProfileRig(t, "lead-chat:claude")
		if err := r.d.AdoptConversation(ctx, "server", "lead-chat", "seg-1", "claude", "h1"); err != nil {
			t.Fatal(err)
		}
		c, _ := r.d.LogicalConversation(ctx, "server", "lead-chat")
		op := &db.ConversationSwitch{OperationID: "lost-intent", Phase: "rejected", Error: clearNotLoggedIn, Request: json.RawMessage(`{}`)}
		if out, err := r.s.logicalHistory().DirectionClearReceipt(ctx, r.d, c, op, assistantwire.DirectionClearResponse{OperationID: "lost-intent"}); err != nil || out.Code != clearNotLoggedIn || out.Launcher != "" {
			t.Fatalf("receipt of a refusal without its intent: %+v %v", out, err)
		}
	})
}

// A cleared context starts a new segment, whose row has no refused turn: what waited goes in there.
func TestDirectionClearOpensRefusedConversation(t *testing.T) {
	s, _, devices := clearTestFixture(t, proto.StatusIdle, true)
	rows, _ := s.devs.Sessions("server")
	rows[slices.IndexFunc(rows, func(c proto.Session) bool { return c.SessionID == "lead-chat" })].TurnError = "The model's safeguards flagged this request."
	devices.setSessions("server", rows)
	reply, err := s.toolConversationSend(t.Context(), "side-chat", json.RawMessage(`{"id":"lead-chat","text":"Waits for the clear"}`))
	if err != nil || !strings.Contains(reply, "queued") || len(devices.callsTo("server", DeviceAssistantSend)) != 0 {
		t.Fatalf("%q %v", reply, err)
	}
	clearTestPost(t, s, "lead-chat", "")
	waitFor(t, "the message to go into the new segment", func() bool {
		s.logicalHistory().LogicalSweep(t.Context())
		list, _ := s.devs.Sessions("server")
		s.drainRelays("server", list)
		calls := devices.callsTo("server", DeviceAssistantSend)
		return len(calls) == 1 && strings.Contains(string(calls[0]), "Waits for the clear")
	})
}
