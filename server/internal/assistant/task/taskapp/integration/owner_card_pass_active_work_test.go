package integration_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/larkhost"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

type passActiveDevs struct {
	*devices.Devices
	hub *larkGrantHub
}

func (passActiveDevs) Has(id string) bool         { return id == "box" || id == "server" }
func (passActiveDevs) Canonical(id string) string { return id }
func (passActiveDevs) Summary(id string) (devices.Summary, bool) {
	if id != "box" && id != "server" {
		return devices.Summary{}, false
	}
	return devices.Summary{ID: id, Name: id, Online: true, Reachable: true}, true
}
func (passActiveDevs) Shown(id string) (devices.Shown, bool) {
	if id != "box" && id != "server" {
		return devices.Shown{}, false
	}
	return devices.Shown{Listed: true}, true
}
func (passActiveDevs) List() []devices.Summary {
	return []devices.Summary{
		{ID: "box", Name: "box", Online: true, Reachable: true},
		{ID: "server", Name: "server", Online: true, Reachable: true},
	}
}
func (d passActiveDevs) Sessions(id string) ([]proto.Session, bool) {
	if !d.Has(id) {
		return nil, false
	}
	d.hub.mu.Lock()
	defer d.hub.mu.Unlock()
	return slices.Clone(d.hub.sessions[id]), true
}
func (d passActiveDevs) Session(id, sid string) (proto.Session, bool) {
	list, ok := d.Sessions(id)
	if !ok {
		return proto.Session{}, false
	}
	for _, c := range list {
		if c.SessionID == sid {
			return c, true
		}
	}
	return proto.Session{}, false
}
func (d passActiveDevs) Call(ctx context.Context, id, method string, params any) (json.RawMessage, error) {
	raw, _ := json.Marshal(params)
	return d.hub.DeviceCall(ctx, assistant.DeviceCall{Device: id, Method: method, Params: raw})
}

type passActiveStore struct {
	*larkGrantStore
}

func (s *passActiveStore) ReviewTodo(_ context.Context, id, _ string, accepted bool, at time.Time, ledger *db.TodoSupervisionRow, _ *db.FeedRow, _ db.TodoReviewGuard, guard func() error) (*db.TodoRow, bool, error) {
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
	closed := false
	if accepted && row.DoneAt == nil {
		row.DoneAt = &at
		row.UpdatedAt = at
		s.todos[id] = row
		closed = true
	}
	if ledger != nil {
		s.sups[id] = *ledger
	}
	cp := row
	return &cp, closed, nil
}

type passActiveEnv struct {
	t      *testing.T
	svc    *assistant.Service
	store  *passActiveStore
	hub    *larkGrantHub
	todoID string
}

func (e *passActiveEnv) pressCard(value map[string]any, cardID string) (*botcard.CardResponse, error) {
	e.t.Helper()
	var press botcard.CardAction
	press.Operator.OpenID = "ou_owner"
	press.Context.ChatID = "oc_p2p"
	press.Context.MessageID = cardID
	press.Action.Value = value
	raw, err := json.Marshal(press)
	if err != nil {
		e.t.Fatal(err)
	}
	return e.svc.FeishuAction(e.t.Context(), assistant.FeishuAction{
		Event:               raw,
		VerifiedOwnerButton: true,
	})
}

func setupPassActiveWorkEnv(t *testing.T) (*passActiveEnv, string, string) {
	t.Helper()
	if !larkhost.InBuild(moduleswitch.Set{}) {
		t.Skip("the lark module is not in this build")
	}
	ctx := t.Context()
	store := &passActiveStore{larkGrantStore: newLarkGrantStore()}
	hub := newLarkGrantHub()
	const todoID = "todo_pass_active"
	linkedAt := time.Now().UTC().Add(-2 * time.Minute)
	if err := store.PutSetting(ctx, "assistant", map[string]any{
		"main":         "m1",
		"machine_id":   "server",
		"tasks_kernel": true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateTodo(ctx, db.TodoRow{
		ID:        todoID,
		Title:     "Verify fix while background loop runs",
		Origin:    "m1",
		ItemType:  db.ItemTypeTask,
		CreatedAt: linkedAt.Add(-time.Minute),
		UpdatedAt: linkedAt,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.LinkTodoAgentWithSource(ctx, todoID, "box", "agent01", "Verify fix", "/code/app", "codex", "", "", "", linkedAt); err != nil {
		t.Fatal(err)
	}
	if err := store.PutTodoSupervision(ctx, db.TodoSupervisionRow{
		TodoID:     todoID,
		Supervisor: "m1",
		State:      "pending_review",
		Reviews:    json.RawMessage(`[]`),
		UpdatedAt:  linkedAt,
	}); err != nil {
		t.Fatal(err)
	}
	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		Devices: passActiveDevs{Devices: devices.New(devices.Options{}), hub: hub},
		Logf:    safeTestLogf(t),
	})
	t.Cleanup(svc.Close)

	setAgent := func(loop *proto.LoopInfo) {
		sess := proto.Session{
			SessionID: "agent01",
			MachineID: "box",
			Agent:     "codex",
			Status:    proto.StatusIdle,
			State:     proto.StateIdle,
			Loop:      loop,
			UpdatedAt: time.Now().UTC(),
		}
		hub.mu.Lock()
		hub.sessions["box"] = []proto.Session{sess}
		hub.mu.Unlock()
		svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "box", Sessions: []proto.Session{sess}})
	}
	setAgent(nil)

	raw, err := json.Marshal(map[string]any{
		"todo_id":    todoID,
		"verdict":    "accepted",
		"user_check": true,
		"note":       "Ready for owner verification.",
	})
	if err != nil {
		t.Fatal(err)
	}
	res := svc.Tool(ctx, assistant.ToolCall{
		Name:      "task_review",
		MachineID: "server",
		SessionID: "m1",
		Arguments: raw,
	})
	if res.IsError {
		t.Fatalf("task_review(user_check) failed: %+v", res)
	}
	var asks map[string]struct {
		AskedAt   time.Time `json:"asked_at"`
		MessageID string    `json:"message_id"`
	}
	waitUntil(t, "verification ask and card posted", func() bool {
		ok, err := store.Setting(ctx, "assistant.acceptance", &asks)
		return err == nil && ok && !asks[todoID].AskedAt.IsZero() && hub.latestCardID() != ""
	})
	setAgent(&proto.LoopInfo{Kind: "cron", Prompt: "poll", NextAt: time.Now().UTC().Add(time.Minute)})
	return &passActiveEnv{t: t, svc: svc, store: store, hub: hub, todoID: todoID}, hub.latestCardID(), asks[todoID].AskedAt.UTC().Format(time.RFC3339Nano)
}

func TestOwnerCardPassAndReplyCloseActiveWorkWhileTaskDecidedRefuses(t *testing.T) {
	todoDone := func(t *testing.T, e *passActiveEnv) bool {
		t.Helper()
		row, err := e.store.GetTodo(t.Context(), e.todoID)
		if err != nil {
			t.Fatalf("read todo: err=%v", err)
		}
		return row.DoneAt != nil
	}

	t.Run("Feishu card Pass closes with active loop", func(t *testing.T) {
		e, cardID, _ := setupPassActiveWorkEnv(t)
		resp, err := e.pressCard(map[string]any{"a": "accept", "id": e.todoID}, cardID)
		if err != nil || resp == nil || resp.Toast == nil || resp.Toast.Type != "success" {
			t.Fatalf("Feishu card Pass failed: (%+v, %v)", resp, err)
		}
		if !todoDone(t, e) {
			t.Fatal("Feishu card Pass left task open")
		}
	})

	t.Run("Feishu briefing Pass closes with active loop", func(t *testing.T) {
		e, _, askedAt := setupPassActiveWorkEnv(t)
		resp, err := e.pressCard(map[string]any{"a": "accept", "id": e.todoID, "asked_at": askedAt}, "")
		if err != nil || resp == nil || resp.Toast == nil || resp.Toast.Type != "success" {
			t.Fatalf("Feishu briefing Pass failed: (%+v, %v)", resp, err)
		}
		if !todoDone(t, e) {
			t.Fatal("Feishu briefing Pass left task open")
		}
	})

	t.Run("Feishu reply Pass closes with active loop", func(t *testing.T) {
		e, cardID, _ := setupPassActiveWorkEnv(t)
		var ev botcard.MessageEvent
		ev.Sender.SenderID.OpenID = "ou_owner"
		ev.Sender.SenderType = "user"
		ev.Message.MessageID = "om_reply_pass"
		ev.Message.ParentID = cardID
		ev.Message.RootID = cardID
		ev.Message.ChatID = "oc_p2p"
		ev.Message.ChatType = "p2p"
		ev.Message.MessageType = "text"
		ev.Message.Content = `{"text":"通过"}`
		raw, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		if err := e.svc.FeishuMessage(t.Context(), assistant.FeishuMessage{Event: raw}); err != nil {
			t.Fatalf("FeishuMessage reply: %v", err)
		}
		waitUntil(t, "chat reply Pass closes todo", func() bool { return todoDone(t, e) })
	})

	t.Run("task_decided refuses active loop with actionable work guidance", func(t *testing.T) {
		e, _, _ := setupPassActiveWorkEnv(t)
		raw, err := json.Marshal(map[string]any{"todo_id": e.todoID, "option": "Pass", "said": "通过"})
		if err != nil {
			t.Fatal(err)
		}
		res := e.svc.Tool(t.Context(), assistant.ToolCall{
			Name:      "task_decided",
			MachineID: "server",
			SessionID: "m1",
			Arguments: raw,
		})
		text, _ := json.Marshal(res)
		if !res.IsError || !strings.Contains(string(text), "loop (cron)") || todoDone(t, e) {
			t.Fatalf("task_decided = %+v (done=%v); want refusal naming loop (cron)", res, todoDone(t, e))
		}
	})
}
