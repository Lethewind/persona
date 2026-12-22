package integration_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

const relayPrioritySettingKey = "assistant.relay"

type priorityRelayStore struct {
	*platformtest.MemStore
	mu       sync.Mutex
	settings map[string][]byte
	revs     map[string]int64
	events   map[string][]byte
	injected bool
	onCAS    func(st *priorityRelayStore)
}

func newPriorityRelayStore() *priorityRelayStore {
	return &priorityRelayStore{
		MemStore: &platformtest.MemStore{},
		settings: map[string][]byte{},
		revs:     map[string]int64{},
		events:   map[string][]byte{},
	}
}

func (s *priorityRelayStore) seedSetting(key string, v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.settings[key] = raw
	s.revs[key]++
}

func (s *priorityRelayStore) rawSetting(key string) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.settings[key])
}

func (s *priorityRelayStore) Setting(_ context.Context, key string, out any) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, ok := s.settings[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

func (s *priorityRelayStore) PutSetting(_ context.Context, key string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.settings[key] = raw
	s.revs[key]++
	return nil
}

func (s *priorityRelayStore) SettingWithRevision(_ context.Context, key string, out any) (int64, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, ok := s.settings[key]
	if !ok {
		return 0, false, nil
	}
	return s.revs[key], true, json.Unmarshal(raw, out)
}

func (s *priorityRelayStore) CompareSettingRevision(_ context.Context, key string, expectedRev int64, v any) (int64, bool, error) {
	if key == relayPrioritySettingKey {
		s.mu.Lock()
		cb := s.onCAS
		fire := !s.injected && cb != nil
		if fire {
			s.injected = true
		}
		s.mu.Unlock()
		if fire {
			cb(s)
		}
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return 0, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.revs[key] != expectedRev {
		return 0, false, nil
	}
	s.revs[key]++
	s.settings[key] = raw
	return s.revs[key], true, nil
}

func priorityEventKey(machine, session, id string) string {
	return machine + "\x00" + session + "\x00" + id
}

func (s *priorityRelayStore) PutSystemEventPayload(_ context.Context, machine, session, id string, payload []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events[priorityEventKey(machine, session, id)] = slices.Clone(payload)
	return nil
}

func (s *priorityRelayStore) SystemEventPayloadPage(_ context.Context, machine, session, id string, offset, limit int) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	body := s.events[priorityEventKey(machine, session, id)]
	if offset < 0 || limit <= 0 || offset >= len(body) {
		return nil, nil
	}
	return slices.Clone(body[offset:min(len(body), offset+limit)]), nil
}

type recordedPrioritySend struct {
	SessionID string
	OnceID    string
	Text      string
	Source    string
}

type priorityRelayHub struct {
	mu         sync.Mutex
	sessions   []proto.Session
	sends      []recordedPrioritySend
	transcript map[string][]proto.Item
}

func (h *priorityRelayHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{
		Locale:    "en",
		Assistant: assistant.Placement{MachineID: "server"},
	}, nil
}

func (h *priorityRelayHub) DeviceCall(_ context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	switch call.Method {
	case assistant.DeviceSessionsList:
		h.mu.Lock()
		list := slices.Clone(h.sessions)
		h.mu.Unlock()
		return json.Marshal(map[string]any{"sessions": list})
	case assistant.DeviceSessionGet:
		var in struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(call.Params, &in)
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, sess := range h.sessions {
			if sess.SessionID == in.SessionID {
				return json.Marshal(map[string]any{"session": sess, "ok": true})
			}
		}
		return json.Marshal(map[string]any{"ok": false})
	case assistant.DeviceSessionItems:
		var in struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(call.Params, &in)
		h.mu.Lock()
		items := slices.Clone(h.transcript[in.SessionID])
		h.mu.Unlock()
		return json.Marshal(map[string]any{"items": items})
	case assistant.DeviceSessionSend, assistantwire.DeviceAssistantSend:
		var in struct {
			SessionID     string               `json:"session_id"`
			Text          string               `json:"text"`
			OnceID        string               `json:"once_id"`
			MessageSource *proto.MessageSource `json:"message_source"`
		}
		_ = json.Unmarshal(call.Params, &in)
		srcKind := ""
		if in.MessageSource != nil {
			srcKind = in.MessageSource.Kind
		}
		h.mu.Lock()
		if h.transcript == nil {
			h.transcript = map[string][]proto.Item{}
		}
		h.sends = append(h.sends, recordedPrioritySend{
			SessionID: in.SessionID,
			OnceID:    in.OnceID,
			Text:      in.Text,
			Source:    srcKind,
		})
		h.transcript[in.SessionID] = append(h.transcript[in.SessionID], proto.Item{
			Role: "user",
			Kind: proto.KindText,
			Text: in.Text,
			TS:   time.Now().UTC(),
		})
		h.mu.Unlock()
		if in.SessionID == "" {
			return json.Marshal(map[string]any{"ok": true, "session_id": "spawned-conv"})
		}
		return json.Marshal(map[string]any{"ok": true})
	}
	return json.RawMessage(`{}`), nil
}

func (*priorityRelayHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (*priorityRelayHub) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (*priorityRelayHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}
func (*priorityRelayHub) Broadcast(context.Context, assistant.Broadcast) {}
func (*priorityRelayHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}
func (*priorityRelayHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}
func (*priorityRelayHub) Tell(string, any) error                                   { return nil }

func (h *priorityRelayHub) setSessions(sessions ...proto.Session) {
	h.mu.Lock()
	h.sessions = slices.Clone(sessions)
	h.mu.Unlock()
}

func (h *priorityRelayHub) snapshotSessions() []proto.Session {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.sessions)
}

func (h *priorityRelayHub) snapshotSends() []recordedPrioritySend {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.sends)
}

type relayQueueSnapshot struct {
	Queue map[string][]struct {
		OnceID   string `json:"once_id"`
		From     string `json:"from"`
		Tool     string `json:"tool"`
		Text     string `json:"text"`
		Priority string `json:"priority"`
	} `json:"queue"`
}

func readRelaySnapshot(t *testing.T, st *priorityRelayStore) relayQueueSnapshot {
	t.Helper()
	raw := st.rawSetting(relayPrioritySettingKey)
	if len(raw) == 0 {
		return relayQueueSnapshot{}
	}
	var snap relayQueueSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatalf("unmarshal relay state: %v", err)
	}
	return snap
}

func newPriorityRelayService(st assistant.Store, sessions ...proto.Session) (*assistant.Service, *priorityRelayHub) {
	hub := &priorityRelayHub{sessions: slices.Clone(sessions), transcript: map[string][]proto.Item{}}
	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
	})
	return svc, hub
}

func drainOneTurn(svc *assistant.Service, hub *priorityRelayHub) {
	svc.SessionsChanged(context.Background(), assistant.DeviceSessions{
		MachineID: "server",
		Sessions:  hub.snapshotSessions(),
	})
	synctest.Wait()
}

func callConversationSend(t *testing.T, svc *assistant.Service, from string, payload map[string]any) proto.ToolResult {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return svc.Tool(context.Background(), assistant.ToolCall{
		MachineID: "server",
		SessionID: from,
		Name:      "conversation_send",
		Arguments: raw,
	})
}

func seedSupervisionQueue(st *priorityRelayStore, conv string, base time.Time, texts ...string) {
	items := make([]map[string]any, len(texts))
	for i, text := range texts {
		at := base.Add(time.Duration(i) * time.Second).UTC()
		items[i] = map[string]any{
			"once_id":    "sup-once-" + string(rune('a'+i)),
			"from":       "supervise",
			"from_title": "Supervision",
			"tool":       "supervise",
			"text":       text,
			"at":         at,
			"queued_at":  at,
		}
	}
	st.seedSetting(relayPrioritySettingKey, map[string]any{
		"queue": map[string][]map[string]any{conv: items},
	})
}

func TestPriorityPreemptsThreeQueuedSupervisionMessages(t *testing.T) {
	for _, tc := range []struct {
		name     string
		priority string
		aged     bool
	}{
		{name: "urgent preempts fresh supervision backlog", priority: "urgent", aged: false},
		{name: "p0 preempts fresh supervision backlog", priority: "p0", aged: false},
		{name: "aged supervision beats new urgent", priority: "urgent", aged: true},
		{name: "aged supervision beats new p0", priority: "p0", aged: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				st := newPriorityRelayStore()
				const mainID, leadID = "main-conv", "lead-conv"
				// Queue-level preemption is explicitly enabled for this regression.
				st.seedSetting("assistant", map[string]any{
					"machine_id":   "server",
					"main":         mainID,
					"leaders":      []string{leadID},
					"urgent_relay": true,
				})
				base := time.Now().UTC()
				if tc.aged {
					base = base.Add(-10 * time.Minute)
				}
				seedSupervisionQueue(st, leadID, base, "sup-item-1", "sup-item-2", "sup-item-3")

				svc, hub := newPriorityRelayService(st,
					proto.Session{SessionID: mainID, MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Main"},
					proto.Session{SessionID: leadID, MachineID: "server", Assistant: true, Status: proto.StatusWorking, Title: "Direction Lead"},
				)

				res := callConversationSend(t, svc, mainID, map[string]any{
					"id":       leadID,
					"text":     "priority-order-now",
					"priority": tc.priority,
				})
				if res.IsError {
					t.Fatalf("conversation_send failed: %+v", res)
				}

				snap := readRelaySnapshot(t, st)
				q := snap.Queue[leadID]
				if len(q) != 4 {
					t.Fatalf("queue len = %d, want 4", len(q))
				}
				if q[0].Priority != tc.priority || !strings.Contains(q[0].Text, "priority-order-now") {
					t.Fatalf("queue head = %+v, want priority=%s message first", q[0], tc.priority)
				}

				hub.setSessions(
					proto.Session{SessionID: mainID, MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Main"},
					proto.Session{SessionID: leadID, MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Direction Lead"},
				)
				for range 4 {
					drainOneTurn(svc, hub)
				}

				sends := hub.snapshotSends()
				if len(sends) != 4 {
					t.Fatalf("sent %d messages, want 4", len(sends))
				}
				wantOrder := []string{"priority-order-now", "sup-item-1", "sup-item-2", "sup-item-3"}
				if tc.aged {
					wantOrder = []string{"sup-item-1", "sup-item-2", "sup-item-3", "priority-order-now"}
				}
				for i, want := range wantOrder {
					if !strings.Contains(sends[i].Text, want) {
						t.Fatalf("send[%d] = %q, want %s", i, sends[i].Text, want)
					}
				}
			})
		})
	}
}

func TestPriorityTierOrderingAndStrictFIFODequeue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := newPriorityRelayStore()
		const mainID, leadID = "main-conv", "lead-conv"
		st.seedSetting("assistant", map[string]any{
			"machine_id":   "server",
			"main":         mainID,
			"leaders":      []string{leadID},
			"urgent_relay": true,
		})
		seedSupervisionQueue(st, leadID, time.Now().UTC(), "sup-1", "sup-2")

		svc, hub := newPriorityRelayService(st,
			proto.Session{SessionID: mainID, MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Main"},
			proto.Session{SessionID: leadID, MachineID: "server", Assistant: true, Status: proto.StatusWorking, Title: "Direction Lead"},
		)

		sendsIn := []struct {
			text     string
			priority string
		}{
			{"normal-1", ""},
			{"urgent-1", "urgent"},
			{"p0-1", "p0"},
			{"urgent-2", "urgent"},
			{"p0-2", "p0"},
			{"normal-2", "normal"},
		}
		for _, item := range sendsIn {
			payload := map[string]any{"id": leadID, "text": item.text}
			if item.priority != "" {
				payload["priority"] = item.priority
			}
			if res := callConversationSend(t, svc, mainID, payload); res.IsError {
				t.Fatalf("send %s failed: %+v", item.text, res)
			}
		}

		hub.setSessions(
			proto.Session{SessionID: mainID, MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Main"},
			proto.Session{SessionID: leadID, MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Direction Lead"},
		)
		for range 8 {
			drainOneTurn(svc, hub)
		}

		sends := hub.snapshotSends()
		wantOrder := []string{"p0-1", "p0-2", "urgent-1", "urgent-2", "sup-1", "sup-2", "normal-1", "normal-2"}
		if len(sends) != len(wantOrder) {
			t.Fatalf("delivered %d messages, want %d", len(sends), len(wantOrder))
		}
		for i, want := range wantOrder {
			if !strings.Contains(sends[i].Text, want) {
				t.Fatalf("delivery[%d] = %q, want %s", i, sends[i].Text, want)
			}
		}
	})
}

func TestConcurrentCASMergePreservesPriorityOrderWithoutLoss(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := newPriorityRelayStore()
		const mainID, leadID = "main-conv", "lead-conv"
		st.seedSetting("assistant", map[string]any{
			"machine_id":   "server",
			"main":         mainID,
			"leaders":      []string{leadID},
			"urgent_relay": true,
		})
		t0 := time.Now().UTC()
		seedSupervisionQueue(st, leadID, t0, "sup-1", "sup-2", "sup-3")

		st.onCAS = func(cur *priorityRelayStore) {
			var doc map[string]any
			if err := json.Unmarshal(cur.rawSetting(relayPrioritySettingKey), &doc); err != nil {
				panic(err)
			}
			queues := doc["queue"].(map[string]any)
			list := queues[leadID].([]any)
			list = append(list, map[string]any{
				"once_id":    "sup-once-concurrent",
				"from":       "supervise",
				"from_title": "Supervision",
				"tool":       "supervise",
				"text":       "sup-concurrent",
				"at":         t0.Add(4 * time.Second).UTC(),
				"queued_at":  t0.Add(4 * time.Second).UTC(),
			})
			queues[leadID] = list
			cur.seedSetting(relayPrioritySettingKey, doc)
		}

		svc, hub := newPriorityRelayService(st,
			proto.Session{SessionID: mainID, MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Main"},
			proto.Session{SessionID: leadID, MachineID: "server", Assistant: true, Status: proto.StatusWorking, Title: "Direction Lead"},
		)

		res := callConversationSend(t, svc, mainID, map[string]any{
			"id":       leadID,
			"text":     "p0-after-cas-conflict",
			"priority": "p0",
		})
		if res.IsError {
			t.Fatalf("conversation_send under CAS conflict failed: %+v", res)
		}

		snap := readRelaySnapshot(t, st)
		q := snap.Queue[leadID]
		wantTexts := []string{"p0-after-cas-conflict", "sup-1", "sup-2", "sup-3", "sup-concurrent"}
		if len(q) != len(wantTexts) {
			t.Fatalf("merged queue len = %d, want %d (%+v)", len(q), len(wantTexts), q)
		}
		for i, want := range wantTexts {
			if !strings.Contains(q[i].Text, want) {
				t.Fatalf("merged queue[%d] = %q, want %s", i, q[i].Text, want)
			}
		}

		hub.setSessions(
			proto.Session{SessionID: mainID, MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Main"},
			proto.Session{SessionID: leadID, MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Direction Lead"},
		)
		for range len(wantTexts) {
			drainOneTurn(svc, hub)
		}
		sends := hub.snapshotSends()
		if len(sends) != len(wantTexts) {
			t.Fatalf("delivered %d messages, want %d", len(sends), len(wantTexts))
		}
		for i, want := range wantTexts {
			if !strings.Contains(sends[i].Text, want) {
				t.Fatalf("delivery[%d] = %q, want %s", i, sends[i].Text, want)
			}
		}
	})
}

func TestDefaultOmittedPriorityMatchesExistingFIFOBehavior(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := newPriorityRelayStore()
		const mainID, leadID, workerID = "main-conv", "lead-conv", "worker-conv"
		st.seedSetting("assistant", map[string]any{
			"machine_id": "server",
			"main":       mainID,
			"leaders":    []string{leadID},
		})
		seedSupervisionQueue(st, leadID, time.Now().UTC(), "sup-1", "sup-2")

		svc, hub := newPriorityRelayService(st,
			proto.Session{SessionID: mainID, MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Main"},
			proto.Session{SessionID: leadID, MachineID: "server", Assistant: true, Status: proto.StatusWorking, Title: "Direction Lead"},
			proto.Session{SessionID: workerID, MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Worker"},
		)

		// Omitted priority and explicit "normal" stay zero-valued in JSON and remain strictly FIFO behind supervision.
		if res := callConversationSend(t, svc, mainID, map[string]any{"id": leadID, "text": "plain-default"}); res.IsError {
			t.Fatalf("default send failed: %+v", res)
		}
		if res := callConversationSend(t, svc, mainID, map[string]any{"id": leadID, "text": "explicit-normal", "priority": "normal"}); res.IsError {
			t.Fatalf("normal send failed: %+v", res)
		}
		// Non-main callers cannot spoof either p0 or urgent, even with queue priority disabled.
		if res := callConversationSend(t, svc, workerID, map[string]any{"id": leadID, "text": "spoof-p0", "priority": "p0"}); !res.IsError {
			t.Fatalf("expected non-main p0 to be refused, got %+v", res)
		}
		if res := callConversationSend(t, svc, workerID, map[string]any{"id": leadID, "text": "spoof-urgent", "priority": "urgent"}); !res.IsError {
			t.Fatalf("expected non-main urgent to be refused, got %+v", res)
		}
		// interrupt: true without Settings.UrgentRelay still queues instead of interjecting into a working turn.
		if res := callConversationSend(t, svc, mainID, map[string]any{"id": leadID, "text": "no-interject-default", "priority": "urgent", "interrupt": true}); res.IsError {
			t.Fatalf("urgent interrupt with UrgentRelay off should queue, got error: %+v", res)
		}
		if len(hub.snapshotSends()) != 0 {
			t.Fatalf("expected zero immediate interjections while UrgentRelay is off, got %d", len(hub.snapshotSends()))
		}

		raw := string(st.rawSetting(relayPrioritySettingKey))
		snap := readRelaySnapshot(t, st)
		q := snap.Queue[leadID]
		if len(q) != 5 {
			t.Fatalf("queue len = %d, want 5", len(q))
		}
		wantOrder := []string{"sup-1", "sup-2", "plain-default", "explicit-normal", "no-interject-default"}
		for i, want := range wantOrder {
			if !strings.Contains(q[i].Text, want) {
				t.Fatalf("queue[%d] = %q, want %s", i, q[i].Text, want)
			}
		}
		if q[3].Priority != "" || q[4].Priority != "" || strings.Contains(raw, `"normal"`) {
			t.Fatalf("normal relays must omit priority in persisted JSON: q[3]=%q q[4]=%q", q[3].Priority, q[4].Priority)
		}

		hub.setSessions(
			proto.Session{SessionID: mainID, MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Main"},
			proto.Session{SessionID: leadID, MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Direction Lead"},
			proto.Session{SessionID: workerID, MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Worker"},
		)
		for range len(wantOrder) {
			drainOneTurn(svc, hub)
		}
		sends := hub.snapshotSends()
		if len(sends) != len(wantOrder) {
			t.Fatalf("delivered %d messages, want %d", len(sends), len(wantOrder))
		}
		for i, want := range wantOrder {
			if !strings.Contains(sends[i].Text, want) {
				t.Fatalf("delivery[%d] = %q, want %s", i, sends[i].Text, want)
			}
		}
	})
}
