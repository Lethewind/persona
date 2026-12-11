package inboxautoagent_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type autoAgentMemStore struct {
	platformtest.MemStore
	imu   sync.Mutex
	rows  map[string][]byte
	done  map[string]*time.Time
	putCh chan string
}

func newAutoAgentMemStore() *autoAgentMemStore {
	return &autoAgentMemStore{
		rows:  map[string][]byte{},
		done:  map[string]*time.Time{},
		putCh: make(chan string, 64),
	}
}

func (s *autoAgentMemStore) PutInboxItem(_ context.Context, id string, data []byte, _ time.Time, doneAt *time.Time) error {
	s.imu.Lock()
	s.rows[id] = append([]byte(nil), data...)
	if doneAt != nil {
		cp := *doneAt
		s.done[id] = &cp
	} else {
		s.done[id] = nil
	}
	s.imu.Unlock()
	select {
	case s.putCh <- id:
	default:
	}
	return nil
}

func (s *autoAgentMemStore) InboxItems(_ context.Context, doneSince time.Time, each func(raw []byte) error) error {
	s.imu.Lock()
	var out [][]byte
	for id, raw := range s.rows {
		if d := s.done[id]; d == nil || d.After(doneSince) {
			out = append(out, append([]byte(nil), raw...))
		}
	}
	s.imu.Unlock()
	for _, raw := range out {
		if err := each(raw); err != nil {
			return err
		}
	}
	return nil
}

func (s *autoAgentMemStore) InboxItem(_ context.Context, id string) ([]byte, bool, error) {
	s.imu.Lock()
	defer s.imu.Unlock()
	raw, ok := s.rows[id]
	if !ok {
		return nil, false, nil
	}
	return append([]byte(nil), raw...), true, nil
}

func (s *autoAgentMemStore) StoredInboxSources(context.Context) ([]string, error) { return nil, nil }
func (s *autoAgentMemStore) StoredInboxSourceLabels(context.Context) ([]db.InboxSourceLabel, error) {
	return nil, nil
}
func (s *autoAgentMemStore) DeleteInboxSource(context.Context, string, []string) ([]string, error) {
	return nil, nil
}
func (s *autoAgentMemStore) DoneInboxItems(context.Context, db.InboxDoneQuery) ([]db.InboxRow, error) {
	return nil, nil
}
func (s *autoAgentMemStore) DoneInboxDays(context.Context, string, bool) ([]db.InboxDay, error) {
	return nil, nil
}
func (s *autoAgentMemStore) DoneInboxItemsByID(context.Context, []string) ([][]byte, error) {
	return nil, nil
}
func (s *autoAgentMemStore) PurgeInboxItems(context.Context, time.Time) (int64, error) {
	return 0, nil
}

type autoAgentHub struct {
	mu            sync.Mutex
	cfg           assistantwire.InboxConfig
	sessions      map[string][]proto.Session
	starts        []map[string]any
	sends         []map[string]any
	interrupts    []string
	notifications []assistantwire.Notification
	configCalls   int
	startErr      error
	sendErr       error
	startGate     chan struct{}
	startEntered  chan struct{}
	startDone     chan map[string]any
	sendDone      chan map[string]any
	interruptDone chan string
	notifyDone    chan assistantwire.Notification
	nextAgent     int
}

func newAutoAgentHub(cfg assistantwire.InboxConfig) *autoAgentHub {
	return &autoAgentHub{
		cfg: cfg,
		sessions: map[string][]proto.Session{
			"server": {{SessionID: "s1", MachineID: "server", Status: proto.StatusWorking, UpdatedAt: time.Now().UTC()}},
		},
		startDone:     make(chan map[string]any, 16),
		sendDone:      make(chan map[string]any, 32),
		interruptDone: make(chan string, 16),
		notifyDone:    make(chan assistantwire.Notification, 16),
	}
}

func (h *autoAgentHub) setSendErr(err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sendErr = err
}

func (h *autoAgentHub) configCallCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.configCalls
}

func (h *autoAgentHub) setConfig(fn func(*assistantwire.InboxConfig)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	fn(&h.cfg)
}

func (h *autoAgentHub) setSession(machine string, sess proto.Session) {
	h.mu.Lock()
	defer h.mu.Unlock()
	list := h.sessions[machine]
	for i := range list {
		if list[i].SessionID == sess.SessionID {
			list[i] = sess
			h.sessions[machine] = list
			return
		}
	}
	h.sessions[machine] = append(list, sess)
}

func (h *autoAgentHub) startCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.starts)
}

func (h *autoAgentHub) sendCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.sends)
}

func (h *autoAgentHub) interruptList() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.interrupts)
}

func (h *autoAgentHub) notifyList() []assistantwire.Notification {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.notifications)
}

func (h *autoAgentHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{
		Owner:     "Alice",
		Locale:    "en",
		Assistant: assistantwire.Placement{MachineID: "server", Launcher: "claude"},
	}, nil
}

func (h *autoAgentHub) AppCall(_ context.Context, call assistant.AppCall) (json.RawMessage, error) {
	if call.Method == assistantwire.InboxConfigMethod {
		h.mu.Lock()
		h.configCalls++
		cfg := h.cfg
		h.mu.Unlock()
		return json.Marshal(cfg)
	}
	return json.RawMessage(`{}`), nil
}

func (h *autoAgentHub) Tell(string, any) error                         { return nil }
func (h *autoAgentHub) Broadcast(context.Context, assistant.Broadcast) {}
func (h *autoAgentHub) InboxChanged(context.Context, assistantwire.InboxChanged) {
}
func (h *autoAgentHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (h *autoAgentHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}

func (h *autoAgentHub) NotifyRequest(_ context.Context, req assistant.NotifyRequest) (assistant.NotifyResult, error) {
	h.mu.Lock()
	h.notifications = append(h.notifications, req.Notification)
	h.mu.Unlock()
	select {
	case h.notifyDone <- req.Notification:
	default:
	}
	return assistant.NotifyResult{}, nil
}

func (h *autoAgentHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Device == assistant.DeviceAll && call.Method == assistant.DeviceDevicesList {
		return json.Marshal(map[string]any{
			"devices":  []assistant.Device{{ID: "server", Name: "server", Online: true, Reachable: true}},
			"complete": true,
		})
	}
	var a map[string]any
	_ = json.Unmarshal(call.Params, &a)
	switch call.Method {
	case assistant.DeviceLaunchersList:
		return json.Marshal(map[string]any{
			"launchers": []proto.Launcher{{Name: "claude", Agent: "claude"}},
		})
	case "fs.stat":
		var stats []map[string]string
		for _, p := range a["paths"].([]any) {
			stats = append(stats, map[string]string{"path": p.(string), "kind": "dir"})
		}
		return json.Marshal(map[string]any{"stats": stats})
	case "workspace.resolve":
		path, _ := a["path"].(string)
		return json.Marshal(proto.Workspace{Cwd: path, Available: true})
	case "worktree.status":
		return json.Marshal(proto.WorktreeStatus{})
	case assistant.DeviceAssistantPrepare:
		return json.Marshal(map[string]any{"cwd": "/tmp/assistant"})
	case assistant.DeviceSessionsList:
		h.mu.Lock()
		list := slices.Clone(h.sessions[call.Device])
		h.mu.Unlock()
		return json.Marshal(map[string]any{"sessions": list})
	case assistant.DeviceSessionGet:
		sid, _ := a["session_id"].(string)
		h.mu.Lock()
		list := slices.Clone(h.sessions[call.Device])
		h.mu.Unlock()
		for _, sess := range list {
			if sess.SessionID == sid {
				return json.Marshal(map[string]any{"session": sess, "ok": true})
			}
		}
		return json.Marshal(map[string]any{"ok": false})
	case "session.interrupt":
		sid, _ := a["session_id"].(string)
		h.mu.Lock()
		h.interrupts = append(h.interrupts, sid)
		list := h.sessions[call.Device]
		for i := range list {
			if list[i].SessionID == sid {
				list[i].Status = proto.StatusIdle
				list[i].PendingInteractions = 0
			}
		}
		h.sessions[call.Device] = list
		h.mu.Unlock()
		select {
		case h.interruptDone <- sid:
		default:
		}
		return json.Marshal(map[string]any{"settled": true})
	case assistant.DeviceSessionStart:
		h.mu.Lock()
		gate := h.startGate
		entered := h.startEntered
		h.mu.Unlock()
		if entered != nil {
			select {
			case entered <- struct{}{}:
			default:
			}
		}
		if gate != nil {
			select {
			case <-gate:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		h.mu.Lock()
		h.starts = append(h.starts, a)
		err := h.startErr
		if err != nil {
			h.mu.Unlock()
			select {
			case h.startDone <- a:
			default:
			}
			return nil, err
		}
		h.nextAgent++
		sid := fmt.Sprintf("sub-%d", h.nextAgent)
		cwd, _ := a["cwd"].(string)
		sess := proto.Session{
			SessionID: sid,
			MachineID: call.Device,
			Cwd:       cwd,
			Agent:     "claude",
			Status:    proto.StatusWorking,
			UpdatedAt: time.Now().UTC(),
		}
		h.sessions[call.Device] = append(h.sessions[call.Device], sess)
		h.mu.Unlock()
		select {
		case h.startDone <- a:
		default:
		}
		return json.Marshal(map[string]any{"session": sess})
	case assistant.DeviceAssistantSend:
		h.mu.Lock()
		h.sends = append(h.sends, a)
		sid, _ := a["session_id"].(string)
		if sid == "" {
			h.nextAgent++
			sid = fmt.Sprintf("twin-%d", h.nextAgent)
			h.sessions[call.Device] = append(h.sessions[call.Device], proto.Session{
				SessionID: sid,
				MachineID: call.Device,
				Cwd:       "/tmp/assistant",
				Agent:     "claude",
				Assistant: true,
				Status:    proto.StatusWorking,
				UpdatedAt: time.Now().UTC(),
			})
		}
		h.mu.Unlock()
		select {
		case h.sendDone <- a:
		default:
		}
		return json.Marshal(map[string]any{"session_id": sid})
	case assistant.DeviceSessionSend, assistant.DeviceSessionSendOnce:
		h.mu.Lock()
		h.sends = append(h.sends, a)
		err := h.sendErr
		h.mu.Unlock()
		select {
		case h.sendDone <- a:
		default:
		}
		if err != nil {
			return nil, err
		}
		return json.RawMessage(`{}`), nil
	case assistant.DeviceSessionRename, assistantwire.DeviceSessionRenameTabIfCurrent:
		return json.RawMessage(`{"ok":true}`), nil
	default:
		return json.RawMessage(`{}`), nil
	}
}

func intPtr(v int) *int { return &v }

func seedHandledItem(t *testing.T, st *autoAgentMemStore, id string, mutate func(map[string]any)) {
	t.Helper()
	now := time.Now().UTC().Add(-2 * time.Minute)
	row := map[string]any{
		"id":           id,
		"source":       "lark",
		"kind":         assistant.KindGroup,
		"account":      "feishu",
		"account_name": "Lark",
		"title":        "Q4 Metrics Group",
		"sender":       "Bob",
		"last":         "msg-100",
		"count":        1,
		"started_at":   now,
		"updated_at":   now,
		"tier":         assistant.TierAction,
		"triaged_at":   "msg-100",
		"summary":      "Bob asked for a Q4 metrics breakdown table",
		"context":      "Bob: Can you pull the Q4 metrics and prepare a summary table?",
		"lark":         map[string]any{"account_id": 1, "feed_id": "feed-q4", "start_position": "msg-100"},
		"agent": map[string]any{
			"state":      assistant.AgentRunning,
			"machine_id": "server",
			"session_id": "s1",
		},
		"handling": map[string]any{
			"state":      assistant.HandlingLooking,
			"updated_at": now,
		},
	}
	if mutate != nil {
		mutate(row)
	}
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutInboxItem(t.Context(), id, raw, now, nil); err != nil {
		t.Fatal(err)
	}
}

func newTestService(t *testing.T, st *autoAgentMemStore, hub *autoAgentHub) *assistant.Service {
	t.Helper()
	s := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    func(string, ...any) {},
	})
	// Prime inbox loading via HTTP GET.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/inbox", nil)
	req.Header.Set(assistant.RoleHeader, "full")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/inbox = %d: %s", rec.Code, rec.Body)
	}
	return s
}

func getItemState(t *testing.T, s *assistant.Service, id string) map[string]any {
	t.Helper()
	raw, ok := s.InboxItemJSON(t.Context(), id)
	if !ok {
		t.Fatalf("item %q not found", id)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal item %q: %v", id, err)
	}
	return out
}

func postInbox(t *testing.T, s *assistant.Service, path, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set(assistant.RoleHeader, "full")
	req.Header.Set("Accept-Language", "en")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func callInboxSuggest(t *testing.T, s *assistant.Service, st *autoAgentMemStore, itemID string, args map[string]any) proto.ToolResult {
	t.Helper()
	if _, has := args["processing_turn"]; !has && st != nil && itemID != "" {
		if raw, ok, _ := st.InboxItem(t.Context(), itemID); ok {
			var stored map[string]any
			if json.Unmarshal(raw, &stored) == nil {
				if ag, _ := stored["agent"].(map[string]any); ag != nil {
					if turn, _ := ag["processing_turn"].(string); turn != "" {
						args["processing_turn"] = turn
					}
				}
			}
		}
	}
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return s.Tool(t.Context(), assistant.ToolCall{
		Name:      "inbox_suggest",
		Arguments: raw,
		MachineID: "server",
		SessionID: "s1",
	})
}

func waitForPendingDrained(t *testing.T, st *autoAgentMemStore, itemID string) string {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		if raw, ok, _ := st.InboxItem(t.Context(), itemID); ok {
			var stored map[string]any
			if json.Unmarshal(raw, &stored) == nil {
				if ag, _ := stored["agent"].(map[string]any); ag != nil {
					pending, _ := ag["pending"].([]any)
					turn, _ := ag["processing_turn"].(string)
					if len(pending) == 0 && turn != "" {
						return turn
					}
				}
			}
		}
		select {
		case <-st.putCh:
		case <-deadline:
			t.Fatalf("timed out waiting for pending notes to drain on %q", itemID)
		}
	}
}

func waitForAutoStartCleared(t *testing.T, s *assistant.Service, st *autoAgentMemStore, id string) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		item := getItemState(t, s, id)
		sug, _ := item["suggestion"].(map[string]any)
		if sug == nil || sug["auto_start_at"] == nil {
			return
		}
		select {
		case <-st.putCh:
		case <-deadline:
			t.Fatalf("timed out waiting for auto_start_at to clear on %q: %+v", id, sug)
		}
	}
}

func waitForChan[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		var zero T
		t.Fatalf("timed out waiting for %s", what)
		return zero
	}
}

func waitForSendContaining(t *testing.T, hub *autoAgentHub, substr string) string {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		hub.mu.Lock()
		for _, m := range hub.sends {
			if txt, _ := m["text"].(string); strings.Contains(txt, substr) {
				hub.mu.Unlock()
				return txt
			}
		}
		hub.mu.Unlock()
		select {
		case <-hub.sendDone:
		case <-deadline:
			hub.mu.Lock()
			all := fmt.Sprintf("%+v", hub.sends)
			hub.mu.Unlock()
			t.Fatalf("timed out waiting for assistant send containing %q; sends=%s", substr, all)
		}
	}
}

func TestServiceAutoStartImmediateNonBlockingAndCompletionNotify(t *testing.T) {
	st := newAutoAgentMemStore()
	seedHandledItem(t, st, "lark:f1:100", nil)
	hub := newAutoAgentHub(assistantwire.InboxConfig{
		Agent: assistantwire.InboxAgentConfig{
			Enabled:               true,
			AutoStartAgent:        true,
			AutoStartDelayMinutes: intPtr(0),
		},
	})
	// Hold session.start behind a gate to prove inbox_suggest returns immediately without blocking on agent_start.
	hub.startGate = make(chan struct{})
	hub.startEntered = make(chan struct{}, 1)
	s := newTestService(t, st, hub)

	const taskPrompt = "Query Q4 revenue metrics and produce a local markdown summary table"
	res := callInboxSuggest(t, s, st, "lark:f1:100", map[string]any{
		"kind":    "agent",
		"text":    taskPrompt,
		"summary": "Bob asked for Q4 metrics",
		"note":    "Needs a local metrics query",
	})
	if res.IsError {
		t.Fatalf("inbox_suggest returned error: %+v", res)
	}

	// Background goroutine reaches session.start only after inbox_suggest already returned.
	waitForChan(t, hub.startEntered, "background auto-start entering session.start")
	close(hub.startGate)
	started := waitForChan(t, hub.startDone, "session.start completion")

	prompt, _ := started["prompt"].(string)
	if !strings.Contains(prompt, inboxautoagent.WrapPrompt(taskPrompt)) {
		t.Fatalf("launched prompt missing guardrail wrapper:\n%s", prompt)
	}

	// Wait until the processing conversation receives and acknowledges the auto-started Agent note.
	startedNote := waitForSendContaining(t, hub, "automatically")
	if !strings.Contains(startedNote, taskPrompt) {
		t.Fatalf("auto-start note missing original instruction:\n%s", startedNote)
	}
	_ = waitForPendingDrained(t, st, "lark:f1:100")

	item := getItemState(t, s, "lark:f1:100")
	if item["suggestion"] != nil {
		t.Fatalf("suggestion should be consumed after auto-start: %+v", item["suggestion"])
	}
	handling, _ := item["handling"].(map[string]any)
	if handling["state"] != assistant.HandlingAgent {
		t.Fatalf("handling.state = %v, want %q", handling["state"], assistant.HandlingAgent)
	}
	var sawAutoConfirmed, sawAgentChain bool
	for _, rawEntry := range item["chain"].([]any) {
		e, _ := rawEntry.(map[string]any)
		if e["kind"] == assistant.ChainConfirmed && e["via"] == assistant.ViaAssistant {
			sawAutoConfirmed = true
		}
		if e["kind"] == assistant.ChainAgent {
			sawAgentChain = true
			if txt, _ := e["text"].(string); strings.Contains(txt, "NEVER send external") {
				t.Fatalf("chain agent title leaked guardrail text: %q", txt)
			}
		}
	}
	if !sawAutoConfirmed || !sawAgentChain {
		t.Fatalf("expected auto-confirmed and agent chain entries; sawConfirmed=%v sawAgent=%v chain=%+v", sawAutoConfirmed, sawAgentChain, item["chain"])
	}

	// Simulate the auto-started child Agent finishing its work.
	hub.setSession("server", proto.Session{
		SessionID: "sub-1",
		MachineID: "server",
		Status:    proto.StatusIdle,
		LastText:  "Q4 revenue grew 12% YoY; summary saved to local report.",
		UpdatedAt: time.Now().UTC(),
	})
	s.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "server", SessionID: "sub-1"})
	waitForSendContaining(t, hub, "Q4 revenue grew 12% YoY")
	stopTurn := waitForPendingDrained(t, st, "lark:f1:100")

	// Anti-loop check: if the AI twin proposes another kind=agent for the same Last, it must NOT be scheduled for auto-start.
	res2 := callInboxSuggest(t, s, st, "lark:f1:100", map[string]any{
		"kind":            "agent",
		"text":            "Do a second pass on the same message",
		"processing_turn": stopTurn,
	})
	if res2.IsError {
		t.Fatalf("second inbox_suggest(agent) error: %+v", res2)
	}
	itemAfterLoop := getItemState(t, s, "lark:f1:100")
	sugLoop, _ := itemAfterLoop["suggestion"].(map[string]any)
	if sugLoop["auto_start_at"] != nil {
		t.Fatalf("second kind=agent for same Last must not schedule auto_start_at: %+v", sugLoop)
	}
	if hub.startCount() != 1 {
		t.Fatalf("startCount = %d, want 1 (no runaway re-auto-start)", hub.startCount())
	}

	// Now AI twin submits a reviewable reply draft -> triggers exactly one deduplicated ready notification.
	res3 := callInboxSuggest(t, s, st, "lark:f1:100", map[string]any{
		"kind":            "reply",
		"text":            "Q4 revenue is up 12% YoY; I put the breakdown table together.",
		"note":            "Ready for your review before sending.",
		"processing_turn": stopTurn,
	})
	if res3.IsError {
		t.Fatalf("inbox_suggest(reply) error: %+v", res3)
	}
	n := waitForChan(t, hub.notifyDone, "auto-agent ready notification")
	if n.Kind != assistant.NotifyPush || n.GateClass != assistantwire.PushGateDecision {
		t.Fatalf("unexpected notification kind/gate: %+v", n)
	}
	if !strings.HasPrefix(n.ID, "inbox-auto-agent-ready-lark:f1:100-") {
		t.Fatalf("unexpected notification ID: %q", n.ID)
	}
	if !strings.Contains(n.Body, "Q4 Metrics Group") || !strings.Contains(n.Body, "/inbox/lark:f1:100") {
		t.Fatalf("unexpected notification title/body: %+v", n)
	}

	// Submitting another revision must not send a duplicate ready notification because AutoAgentNotify was cleared.
	res4 := callInboxSuggest(t, s, st, "lark:f1:100", map[string]any{
		"kind":            "reply",
		"text":            "Q4 revenue is up 12% YoY (revised).",
		"processing_turn": stopTurn,
	})
	if res4.IsError {
		t.Fatalf("revised inbox_suggest(reply) error: %+v", res4)
	}
	if got := len(hub.notifyList()); got != 1 {
		t.Fatalf("notification count = %d, want 1", got)
	}
}

func TestServiceAutoStartDelayWindowUserInterventionAndRestartRecovery(t *testing.T) {
	t.Run("delay schedules future auto_start_at and does not start early", func(t *testing.T) {
		st := newAutoAgentMemStore()
		seedHandledItem(t, st, "lark:f1:200", nil)
		hub := newAutoAgentHub(assistantwire.InboxConfig{
			Agent: assistantwire.InboxAgentConfig{
				Enabled:               true,
				AutoStartAgent:        true,
				AutoStartDelayMinutes: intPtr(5),
			},
		})
		s := newTestService(t, st, hub)

		before := time.Now().UTC()
		res := callInboxSuggest(t, s, st, "lark:f1:200", map[string]any{
			"kind": "agent",
			"text": "Investigate latency spike",
		})
		if res.IsError {
			t.Fatalf("inbox_suggest error: %+v", res)
		}
		item := getItemState(t, s, "lark:f1:200")
		sug, _ := item["suggestion"].(map[string]any)
		rawAt, _ := sug["auto_start_at"].(string)
		at, err := time.Parse(time.RFC3339Nano, rawAt)
		if err != nil {
			t.Fatalf("invalid auto_start_at %q: %v", rawAt, err)
		}
		delta := at.Sub(before)
		if delta < 4*time.Minute || delta > 6*time.Minute {
			t.Fatalf("auto_start_at delta = %v, want ~5m", delta)
		}
		if hub.startCount() != 0 {
			t.Fatalf("started early during 5m delay window")
		}

		// User rejects during delay window -> suggestion cleared and never started.
		code, _ := postInbox(t, s, "/api/v1/inbox/lark:f1:200/suggestion", `{"version":1,"action":"reject"}`)
		if code != http.StatusOK {
			t.Fatalf("reject status = %d", code)
		}
		if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{}); err != nil {
			t.Fatal(err)
		}
		if hub.startCount() != 0 {
			t.Fatalf("rejected suggestion was auto-started")
		}
	})

	t.Run("disabling auto_start_agent clears pending deadlines", func(t *testing.T) {
		st := newAutoAgentMemStore()
		past := time.Now().UTC().Add(-time.Minute)
		seedHandledItem(t, st, "lark:f1:201", func(row map[string]any) {
			row["suggest_seq"] = 1
			row["suggestion"] = map[string]any{
				"version":       1,
				"kind":          assistant.SuggestAgent,
				"text":          "Prepare summary",
				"at":            past.Add(-time.Minute),
				"auto_start_at": past,
			}
		})
		hub := newAutoAgentHub(assistantwire.InboxConfig{
			Agent: assistantwire.InboxAgentConfig{
				Enabled:               true,
				AutoStartAgent:        true,
				AutoStartDelayMinutes: intPtr(5),
			},
		})
		s := newTestService(t, st, hub)

		hub.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.AutoStartAgent = false })
		if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{}); err != nil {
			t.Fatal(err)
		}
		waitForAutoStartCleared(t, s, st, "lark:f1:201")
		if hub.startCount() != 0 {
			t.Fatalf("auto-started after feature was disabled")
		}
	})

	t.Run("persisted overdue auto_start_at recovers after restart", func(t *testing.T) {
		st := newAutoAgentMemStore()
		past := time.Now().UTC().Add(-2 * time.Minute)
		seedHandledItem(t, st, "lark:f1:202", func(row map[string]any) {
			row["suggest_seq"] = 1
			row["suggestion"] = map[string]any{
				"version":       1,
				"kind":          assistant.SuggestAgent,
				"text":          "Recover overdue task after restart",
				"at":            past.Add(-5 * time.Minute),
				"auto_start_at": past,
			}
		})
		hub := newAutoAgentHub(assistantwire.InboxConfig{
			Agent: assistantwire.InboxAgentConfig{
				Enabled:               true,
				AutoStartAgent:        true,
				AutoStartDelayMinutes: intPtr(5),
			},
		})
		s := newTestService(t, st, hub)

		// Triggering a collection round runs handPass -> checkInboxAutoAgents.
		if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{}); err != nil {
			t.Fatal(err)
		}
		started := waitForChan(t, hub.startDone, "recovered overdue auto-start")
		if prompt, _ := started["prompt"].(string); !strings.Contains(prompt, "Recover overdue task after restart") {
			t.Fatalf("unexpected recovered prompt: %s", prompt)
		}
	})

	t.Run("closing item during delay window prevents auto-start", func(t *testing.T) {
		st := newAutoAgentMemStore()
		past := time.Now().UTC().Add(-time.Minute)
		seedHandledItem(t, st, "lark:f1:203", func(row map[string]any) {
			row["suggest_seq"] = 1
			row["suggestion"] = map[string]any{
				"version":       1,
				"kind":          assistant.SuggestAgent,
				"text":          "Should not run after user closes item",
				"at":            past.Add(-5 * time.Minute),
				"auto_start_at": past,
			}
		})
		hub := newAutoAgentHub(assistantwire.InboxConfig{
			Agent: assistantwire.InboxAgentConfig{
				Enabled:               true,
				AutoStartAgent:        true,
				AutoStartDelayMinutes: intPtr(5),
			},
		})
		s := newTestService(t, st, hub)

		code, _ := postInbox(t, s, "/api/v1/inbox/lark:f1:203/done", `{}`)
		if code != http.StatusOK {
			t.Fatalf("done status = %d", code)
		}
		if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{}); err != nil {
			t.Fatal(err)
		}
		if hub.startCount() != 0 {
			t.Fatalf("closed item was auto-started")
		}
	})

	t.Run("manual confirm launches without auto-start guardrail or duplicate completion push", func(t *testing.T) {
		st := newAutoAgentMemStore()
		seedHandledItem(t, st, "lark:f1:204", nil)
		hub := newAutoAgentHub(assistantwire.InboxConfig{
			Agent: assistantwire.InboxAgentConfig{
				Enabled:               true,
				AutoStartAgent:        true,
				AutoStartDelayMinutes: intPtr(5),
			},
		})
		s := newTestService(t, st, hub)

		const promptText = "Check billing discrepancies manually"
		res := callInboxSuggest(t, s, st, "lark:f1:204", map[string]any{
			"kind": "agent",
			"text": promptText,
		})
		if res.IsError {
			t.Fatalf("inbox_suggest error: %+v", res)
		}

		// Owner manually presses Start during the wait window.
		code, _ := postInbox(t, s, "/api/v1/inbox/lark:f1:204/suggestion", `{"version":1,"action":"confirm"}`)
		if code != http.StatusOK {
			t.Fatalf("manual confirm status = %d", code)
		}
		started := waitForChan(t, hub.startDone, "manual session.start")
		if p, _ := started["prompt"].(string); strings.Contains(p, "NEVER send external") {
			t.Fatalf("manual confirm should not wrap prompt with auto-start guardrail:\n%s", p)
		}
		waitForSendContaining(t, hub, promptText)
		_ = waitForPendingDrained(t, st, "lark:f1:204")

		// Child Agent finishes -> follow-up reply must NOT send auto-start completion push.
		hub.setSession("server", proto.Session{
			SessionID: "sub-1",
			MachineID: "server",
			Status:    proto.StatusIdle,
			LastText:  "Billing check complete.",
			UpdatedAt: time.Now().UTC(),
		})
		s.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "server", SessionID: "sub-1"})
		waitForSendContaining(t, hub, "Billing check complete.")
		stopTurn := waitForPendingDrained(t, st, "lark:f1:204")
		resReply := callInboxSuggest(t, s, st, "lark:f1:204", map[string]any{
			"kind":            "reply",
			"text":            "Billing check is complete; everything matches.",
			"processing_turn": stopTurn,
		})
		if resReply.IsError {
			t.Fatalf("reply suggest error: %+v", resReply)
		}
		if got := len(hub.notifyList()); got != 0 {
			t.Fatalf("manual confirm triggered unexpected auto-start notifications: %+v", hub.notifyList())
		}
	})

	t.Run("owner instruct cancels auto-start", func(t *testing.T) {
		st := newAutoAgentMemStore()
		seedHandledItem(t, st, "lark:f1:205", nil)
		hub := newAutoAgentHub(assistantwire.InboxConfig{
			Agent: assistantwire.InboxAgentConfig{
				Enabled:               true,
				AutoStartAgent:        true,
				AutoStartDelayMinutes: intPtr(5),
			},
		})
		s := newTestService(t, st, hub)
		if res := callInboxSuggest(t, s, st, "lark:f1:205", map[string]any{"kind": "agent", "text": "Original task"}); res.IsError {
			t.Fatalf("inbox_suggest error: %+v", res)
		}
		code, _ := postInbox(t, s, "/api/v1/inbox/lark:f1:205/suggestion", `{"version":1,"action":"instruct","text":"Check staging first instead"}`)
		if code != http.StatusOK {
			t.Fatalf("instruct status = %d", code)
		}
		waitForSendContaining(t, hub, "Check staging first instead")
		if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{}); err != nil {
			t.Fatal(err)
		}
		if hub.startCount() != 0 {
			t.Fatalf("instructed item was auto-started")
		}
	})

	t.Run("concurrency cap throttles simultaneous auto-starts", func(t *testing.T) {
		st := newAutoAgentMemStore()
		base := time.Now().UTC().Add(-5 * time.Minute)
		for i, id := range []string{"lark:f1:210", "lark:f1:211", "lark:f1:212"} {
			due := base.Add(time.Duration(i) * time.Second)
			sid := fmt.Sprintf("s%d", i+1)
			seedHandledItem(t, st, id, func(row map[string]any) {
				row["suggest_seq"] = 1
				row["agent"] = map[string]any{
					"state":      assistant.AgentRunning,
					"machine_id": "server",
					"session_id": sid,
				}
				row["suggestion"] = map[string]any{
					"version":       1,
					"kind":          assistant.SuggestAgent,
					"text":          "Task " + id,
					"at":            due.Add(-time.Minute),
					"auto_start_at": due,
				}
			})
		}
		hub := newAutoAgentHub(assistantwire.InboxConfig{
			Agent: assistantwire.InboxAgentConfig{
				Enabled:               true,
				AutoStartAgent:        true,
				AutoStartDelayMinutes: intPtr(5),
				Concurrency:           2,
			},
		})
		for _, sid := range []string{"s2", "s3"} {
			hub.setSession("server", proto.Session{SessionID: sid, MachineID: "server", Status: proto.StatusWorking, UpdatedAt: time.Now().UTC()})
		}
		s := newTestService(t, st, hub)
		if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{}); err != nil {
			t.Fatal(err)
		}
		waitForChan(t, hub.startDone, "first throttled auto-start")
		waitForChan(t, hub.startDone, "second throttled auto-start")
		waitForSendContaining(t, hub, "Task lark:f1:211")
		if got := hub.startCount(); got != 2 {
			t.Fatalf("startCount = %d, want 2 under Concurrent=2 cap", got)
		}
		third := getItemState(t, s, "lark:f1:212")
		if third["suggestion"] == nil {
			t.Fatalf("third item should remain pending while concurrency cap is full")
		}
	})
}

func TestServiceAutoStartDoubleAuthAndFailureNotifications(t *testing.T) {
	t.Run("visibility exclusion blocks auto-start and clears auto_start_at", func(t *testing.T) {
		st := newAutoAgentMemStore()
		past := time.Now().UTC().Add(-time.Minute)
		seedHandledItem(t, st, "lark:f1:300", func(row map[string]any) {
			row["suggest_seq"] = 1
			row["suggestion"] = map[string]any{
				"version":       1,
				"kind":          assistant.SuggestAgent,
				"text":          "Must be blocked by visibility",
				"at":            past.Add(-5 * time.Minute),
				"auto_start_at": past,
			}
		})
		hub := newAutoAgentHub(assistantwire.InboxConfig{
			Agent: assistantwire.InboxAgentConfig{
				Enabled:               true,
				AutoStartAgent:        true,
				AutoStartDelayMinutes: intPtr(5),
			},
			Visibility: &assistantwire.InboxVisibilityConfig{
				Chats: []string{"feed-q4"},
			},
		})
		s := newTestService(t, st, hub)
		if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{}); err != nil {
			t.Fatal(err)
		}
		waitForAutoStartCleared(t, s, st, "lark:f1:300")
		if hub.startCount() != 0 {
			t.Fatalf("visibility-excluded item was auto-started")
		}
	})

	t.Run("agent_start failure notifies once and never retries infinitely", func(t *testing.T) {
		st := newAutoAgentMemStore()
		past := time.Now().UTC().Add(-time.Minute)
		seedHandledItem(t, st, "lark:f1:301", func(row map[string]any) {
			row["suggest_seq"] = 1
			row["suggestion"] = map[string]any{
				"version":       1,
				"kind":          assistant.SuggestAgent,
				"text":          "Trigger failing start",
				"at":            past.Add(-5 * time.Minute),
				"auto_start_at": past,
			}
		})
		hub := newAutoAgentHub(assistantwire.InboxConfig{
			Agent: assistantwire.InboxAgentConfig{
				Enabled:               true,
				AutoStartAgent:        true,
				AutoStartDelayMinutes: intPtr(5),
			},
		})
		hub.startErr = errors.New("node offline")
		s := newTestService(t, st, hub)

		if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{}); err != nil {
			t.Fatal(err)
		}
		n := waitForChan(t, hub.notifyDone, "auto-agent start failure notification")
		if n.ID != "inbox-auto-agent-failed-lark:f1:301-1" || n.GateClass != assistantwire.PushGateDecision {
			t.Fatalf("unexpected failure notification: %+v", n)
		}

		// Subsequent collection rounds must never retry the consumed suggestion.
		if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{}); err != nil {
			t.Fatal(err)
		}
		if hub.startCount() != 1 || len(hub.notifyList()) != 1 {
			t.Fatalf("unexpected retry: starts=%d notifies=%d", hub.startCount(), len(hub.notifyList()))
		}
	})

	t.Run("child agent turn error sends single failure notification", func(t *testing.T) {
		st := newAutoAgentMemStore()
		seedHandledItem(t, st, "lark:f1:302", nil)
		hub := newAutoAgentHub(assistantwire.InboxConfig{
			Agent: assistantwire.InboxAgentConfig{
				Enabled:               true,
				AutoStartAgent:        true,
				AutoStartDelayMinutes: intPtr(0),
			},
		})
		s := newTestService(t, st, hub)
		res := callInboxSuggest(t, s, st, "lark:f1:302", map[string]any{
			"kind": "agent",
			"text": "Run failing query",
		})
		if res.IsError {
			t.Fatalf("inbox_suggest error: %+v", res)
		}
		waitForChan(t, hub.startDone, "session.start")
		waitForSendContaining(t, hub, "Run failing query")

		hub.setSession("server", proto.Session{
			SessionID: "sub-1",
			MachineID: "server",
			Status:    proto.StatusIdle,
			TurnError: "database query timed out",
			UpdatedAt: time.Now().UTC(),
		})
		s.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "server", SessionID: "sub-1"})
		n := waitForChan(t, hub.notifyDone, "child agent execution failure notification")
		if !strings.HasPrefix(n.ID, "inbox-auto-agent-failed-lark:f1:302-") {
			t.Fatalf("unexpected failure notification ID: %+v", n)
		}
		if !strings.Contains(n.Body, "database query timed out") {
			t.Fatalf("failure notification missing error detail: %+v", n)
		}
	})
}
