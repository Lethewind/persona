package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/reconcile"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type deadlockHub struct {
	assistant.Hub
	mu             sync.Mutex
	sessions       map[string]proto.Session
	sendNowErr     map[string]error
	sendNowCalls   map[string]int
	queueEditCalls map[string]int
	assistantSends map[string]int
	sessionSends   map[string]int
	notifyCalls    int
	sentCh         chan string
}

func newDeadlockHub(initial ...proto.Session) *deadlockHub {
	h := &deadlockHub{
		sessions:       map[string]proto.Session{},
		sendNowErr:     map[string]error{},
		sendNowCalls:   map[string]int{},
		queueEditCalls: map[string]int{},
		assistantSends: map[string]int{},
		sessionSends:   map[string]int{},
		sentCh:         make(chan string, 32),
	}
	for _, s := range initial {
		h.sessions[s.SessionID] = s
	}
	return h
}

func (h *deadlockHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{
		Locale:    "en",
		Assistant: assistantwire.Placement{MachineID: "server", Launcher: "claude"},
	}, nil
}

func (h *deadlockHub) CredentialRevoked(context.Context, string) (bool, error)  { return false, nil }
func (h *deadlockHub) Broadcast(context.Context, assistant.Broadcast)           {}
func (h *deadlockHub) Tell(string, any) error                                   { return nil }
func (h *deadlockHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}
func (h *deadlockHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}

func (h *deadlockHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	h.mu.Lock()
	h.notifyCalls++
	h.mu.Unlock()
	return assistant.NotifyResult{OK: true}, nil
}

func (h *deadlockHub) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}

func (h *deadlockHub) DeviceCall(_ context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	var p struct {
		SessionID string `json:"session_id"`
	}
	_ = json.Unmarshal(call.Params, &p)

	h.mu.Lock()
	defer h.mu.Unlock()

	switch call.Method {
	case assistant.DeviceDevicesList:
		raw, _ := json.Marshal(map[string]any{
			"devices": []assistantwire.Device{{ID: "server", Name: "Server", Online: true, Reachable: true}},
		})
		return raw, nil

	case assistant.DeviceLaunchersList:
		raw, _ := json.Marshal(map[string]any{
			"launchers": []proto.Launcher{
				{Name: "claude", Source: "builtin", Agent: "claude", Assistant: true, SupervisionPolicy: true},
				{Name: "codex", Source: "builtin", Agent: "codex", Assistant: true, SupervisionPolicy: true},
			},
		})
		return raw, nil

	case assistantwire.DeviceSessionsList:
		list := make([]proto.Session, 0, len(h.sessions))
		for _, s := range h.sessions {
			list = append(list, s)
		}
		raw, _ := json.Marshal(map[string]any{"sessions": list})
		return raw, nil

	case assistantwire.DeviceSessionGet:
		s, ok := h.sessions[p.SessionID]
		raw, _ := json.Marshal(map[string]any{"session": s, "ok": ok})
		return raw, nil

	case assistantwire.DeviceSessionItems:
		raw, _ := json.Marshal(map[string]any{"items": []proto.Item{{Seq: 1, Role: "assistant", Kind: proto.KindText, Text: "prior reply"}}})
		return raw, nil

	case reconcile.MethodSessionQueueSendNow:
		h.sendNowCalls[p.SessionID]++
		if err := h.sendNowErr[p.SessionID]; err != nil {
			return nil, err
		}
		if s, ok := h.sessions[p.SessionID]; ok {
			s.Queued = nil
			s.QueuedRelayed = 0
			h.sessions[p.SessionID] = s
		}
		return json.RawMessage(`{"sent":true}`), nil

	case "session.queue.edit":
		h.queueEditCalls[p.SessionID]++
		return json.RawMessage(`{}`), nil

	case assistantwire.DeviceAssistantSend:
		h.assistantSends[p.SessionID]++
		select {
		case h.sentCh <- p.SessionID:
		default:
		}
		raw, _ := json.Marshal(map[string]any{"session_id": p.SessionID})
		return raw, nil

	case assistantwire.DeviceSessionSend, assistantwire.DeviceSessionSendOnce:
		h.sessionSends[p.SessionID]++
		return json.RawMessage(`{}`), nil

	default:
		return json.RawMessage(`{}`), nil
	}
}

func (h *deadlockHub) sessionList() []proto.Session {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]proto.Session, 0, len(h.sessions))
	for _, s := range h.sessions {
		out = append(out, s)
	}
	return out
}

func (h *deadlockHub) sessionOf(id string) proto.Session {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sessions[id]
}

func toolText(r proto.ToolResult) string {
	var parts []string
	for _, c := range r.Content {
		if c.Text != "" {
			parts = append(parts, c.Text)
		}
	}
	return strings.Join(parts, "\n")
}

type persistedRelayDoc struct {
	Queue            map[string][]persistedRelayItem `json:"queue,omitempty"`
	Later            map[string][]persistedRelayItem `json:"later,omitempty"`
	SupervisePending map[string]persistedSignal      `json:"supervise_pending,omitempty"`
}

type persistedRelayItem struct {
	OnceID         string    `json:"once_id,omitempty"`
	Signals        string    `json:"signals,omitempty"`
	From           string    `json:"from"`
	FromTitle      string    `json:"from_title"`
	Tool           string    `json:"tool"`
	Text           string    `json:"text"`
	At             time.Time `json:"at"`
	QueuedAt       time.Time `json:"queued_at,omitzero"`
	Depth          int       `json:"depth,omitempty"`
	TriedAt        time.Time `json:"tried_at,omitzero"`
	DeliveryQueued bool      `json:"delivery_queued,omitempty"`
	WakeReason     string    `json:"wake_reason,omitempty"`
	CoalescedCount int       `json:"coalesced_count,omitempty"`
}

type persistedSignal struct {
	Todo string `json:"Todo"`
	Kind string `json:"Kind"`
	Key  string `json:"Key"`
}

// TestPostgresSIGKILL18hDeadlockCoalescingStateAndPatrol reproduces the 12-17 SIGKILL 18h
// deadlock scenario against a real PostgreSQL database under -race:
//  1. 25 repeated wakes coalesce into 1 durable PG entry and survive Manager restart with
//     pinned OnceID, preserved earliest QueuedAt, and CoalescedCount == 24.
//  2. SIGKILL-paused runtime queues suppress drain amplification and unify conversation_read,
//     conversations_list, GET /segments, and logical switch refusal (zero split-brain), while
//     non-waking Later-only queues stay idle across all views and patrol.
//  3. Default observe patrol detects view_conflict & stuck_runtime_queue with zero side effects.
//  4. Explicit enforce patrol recovers the strictly verified safe subset via send_now, drains
//     the coalesced wake until PG queue is empty, preserves missing-resumeKey (queue_changed)
//     queues intact in blocked state without deleting or popping up cards, and fails closed on
//     user-authored runtime queues.
func TestPostgresSIGKILL18hDeadlockCoalescingStateAndPatrol(t *testing.T) {
	ctx := context.Background()
	database, err := db.Open(ctx, namedTestURL(t, "sigkill-deadlock"), db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	if err := database.TruncateForTest(ctx); err != nil {
		t.Fatal(err)
	}

	const (
		machine       = "server"
		callerConv    = "conv-caller"
		deadlockConv  = "conv-deadlock"
		missingResKey = "conv-missing-resume"
		unsafeConv    = "conv-unsafe"
		laterOnlyConv = "conv-later-only"
	)
	t0 := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	stalledAt := t0.Add(-18 * time.Hour)
	pureWakeText := "📋 督办：你派出去的任务有 1 个要你处理\n（这是 Persona 的督办消息，不是用户发的。）\n<persona-supervision level=\"triage\" />\n检查进度"

	if err := database.PutSetting(ctx, settings.ProfileKey, map[string]any{
		"machine_id": machine,
		"main":       callerConv,
	}); err != nil {
		t.Fatal(err)
	}
	if err := database.PutSetting(ctx, convswitch.SegmentsKey, map[string]any{"enabled": true}); err != nil {
		t.Fatal(err)
	}

	hub := newDeadlockHub(
		proto.Session{SessionID: callerConv, MachineID: machine, Assistant: true, Title: "Main", Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: t0},
		proto.Session{SessionID: deadlockConv, MachineID: machine, Assistant: true, Title: "Deadlocked", Status: proto.StatusIdle, State: proto.StateIdle, Queued: []string{pureWakeText}, UpdatedAt: stalledAt},
		proto.Session{SessionID: missingResKey, MachineID: machine, Assistant: true, Title: "MissingResumeKey", Status: proto.StatusIdle, State: proto.StateIdle, Queued: []string{pureWakeText}, UpdatedAt: stalledAt},
		proto.Session{SessionID: unsafeConv, MachineID: machine, Assistant: true, Title: "UserPromptPaused", Status: proto.StatusIdle, State: proto.StateIdle, Queued: []string{"please deploy this branch"}, UpdatedAt: stalledAt},
		proto.Session{SessionID: laterOnlyConv, MachineID: machine, Assistant: true, Title: "QuietLaterOnly", Status: proto.StatusIdle, State: proto.StateIdle, Queued: []string{"来自「Peer」（不唤醒）：fyi"}, QueuedRelayed: 1, UpdatedAt: t0},
	)
	hub.sendNowErr[missingResKey] = &rpc.Error{Code: "queue_changed", Message: "missing resumeKey"}

	newService := func() *assistant.Service {
		store := repositorystore.New(database)
		svc := assistant.New(assistant.Options{
			Hub:     hub,
			Store:   func() assistant.Store { return store },
			Modules: []modapi.Module{},
		})
		t.Cleanup(svc.Close)
		return svc
	}

	// Phase 1: Enqueue 25 repeated wakes for deadlockConv and verify QueuedAt preservation.
	svc1 := newService()
	if n, err := svc1.QueueWake(ctx, deadlockConv, "promise_check", "Persona", "promise_check", "sigkill_wake", "wake #1", t0); err != nil || n != 1 {
		t.Fatalf("initial QueueWake = (%d, %v), want (1, nil)", n, err)
	}
	var firstDoc persistedRelayDoc
	if found, err := database.Setting(ctx, "assistant.relay", &firstDoc); err != nil || !found || len(firstDoc.Queue[deadlockConv]) != 1 {
		t.Fatalf("read initial assistant.relay: found=%v err=%v doc=%+v", found, err, firstDoc)
	}
	firstQueuedAt := firstDoc.Queue[deadlockConv][0].QueuedAt
	if firstQueuedAt.IsZero() {
		t.Fatal("initial persisted QueuedAt must be non-zero")
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 24)
	for i := 2; i <= 25; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			n, qErr := svc1.QueueWake(ctx, deadlockConv, "promise_check", "Persona", "promise_check", "sigkill_wake", "wake refresh", t0.Add(time.Duration(i)*time.Second))
			if qErr != nil {
				errCh <- qErr
				return
			}
			if n != 1 {
				errCh <- &rpc.Error{Code: "unexpected_len", Message: "queue grew past 1"}
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for qErr := range errCh {
		t.Fatalf("concurrent QueueWake failed: %v", qErr)
	}

	var persisted persistedRelayDoc
	found, err := database.Setting(ctx, "assistant.relay", &persisted)
	if err != nil || !found {
		t.Fatalf("read persisted assistant.relay: found=%v err=%v", found, err)
	}
	gotQ := persisted.Queue[deadlockConv]
	if len(gotQ) != 1 || gotQ[0].CoalescedCount != 24 || gotQ[0].OnceID == "" || gotQ[0].WakeReason != "sigkill_wake" {
		t.Fatalf("persisted coalesced queue = %+v, want len=1 coalesced=24 pinned once_id", gotQ)
	}
	if !gotQ[0].QueuedAt.Equal(firstQueuedAt) {
		t.Fatalf("QueuedAt mutated on coalesce: got %v, want earliest %v", gotQ[0].QueuedAt, firstQueuedAt)
	}

	// Phase 2: Fresh Manager instance (restart) observes unified state, suppresses drain amplification,
	// and keeps Later-only conversation idle across read/list/segments/patrol.
	t.Setenv(reconcile.EnvConversationReconcileMode, "")
	svc2 := newService()
	svc2.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: machine, Sessions: hub.sessionList()})
	hub.mu.Lock()
	if hub.assistantSends[deadlockConv] != 0 || hub.sessionSends[deadlockConv] != 0 {
		t.Fatalf("drain sent into SIGKILL-paused runtime queue: assistant=%d session=%d",
			hub.assistantSends[deadlockConv], hub.sessionSends[deadlockConv])
	}
	hub.mu.Unlock()

	readRes := svc2.Tool(ctx, assistant.ToolCall{
		Name:      "conversation_read",
		MachineID: machine,
		SessionID: callerConv,
		Arguments: json.RawMessage(`{"id":"` + deadlockConv + `"}`),
	})
	if readText := toolText(readRes); readRes.IsError || !strings.Contains(readText, "execution=paused") || !strings.Contains(readText, "reason=runtime_queue_paused") {
		t.Fatalf("conversation_read split-brain: isErr=%v text=%q", readRes.IsError, readText)
	}

	// Later-only conversation must stay idle (no execution=paused suffix) across read and /segments.
	readLater := svc2.Tool(ctx, assistant.ToolCall{
		Name:      "conversation_read",
		MachineID: machine,
		SessionID: callerConv,
		Arguments: json.RawMessage(`{"id":"` + laterOnlyConv + `"}`),
	})
	if txt := toolText(readLater); readLater.IsError || strings.Contains(txt, "execution=paused") {
		t.Fatalf("later-only conversation misreported as paused: isErr=%v text=%q", readLater.IsError, txt)
	}
	segLaterReq := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/conversations/"+laterOnlyConv+"/segments?machine_id="+machine, nil)
	segLaterRec := httptest.NewRecorder()
	svc2.ServeHTTP(segLaterRec, segLaterReq)
	var segLaterBody map[string]any
	if err := json.Unmarshal(segLaterRec.Body.Bytes(), &segLaterBody); err != nil || segLaterBody["execution_state"] != "idle" {
		t.Fatalf("later-only GET /segments = %+v (err=%v), want execution_state=idle", segLaterBody, err)
	}

	listRes := svc2.Tool(ctx, assistant.ToolCall{
		Name:      "conversations_list",
		MachineID: machine,
		SessionID: callerConv,
		Arguments: json.RawMessage(`{}`),
	})
	if listText := toolText(listRes); listRes.IsError || !strings.Contains(listText, deadlockConv) || !strings.Contains(listText, "paused") {
		t.Fatalf("conversations_list missing paused mark: isErr=%v text=%q", listRes.IsError, listText)
	}

	segReq := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/conversations/"+deadlockConv+"/segments?machine_id="+machine, nil)
	segRec := httptest.NewRecorder()
	svc2.ServeHTTP(segRec, segReq)
	if segRec.Code != http.StatusOK {
		t.Fatalf("GET /segments status=%d body=%s", segRec.Code, segRec.Body.String())
	}
	var segBody map[string]any
	if err := json.Unmarshal(segRec.Body.Bytes(), &segBody); err != nil {
		t.Fatal(err)
	}
	if segBody["execution_state"] != "paused" || segBody["execution_reason"] != "runtime_queue_paused" {
		t.Fatalf("GET /segments execution fields = %+v", segBody)
	}

	swReq := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/"+deadlockConv+"/switch",
		strings.NewReader(`{"operation_id":"op-deadlock-1","expected_epoch":1,"source_machine_id":"server","machine_id":"server","launcher":"codex"}`))
	swRec := httptest.NewRecorder()
	svc2.ServeHTTP(swRec, swReq)
	if swRec.Code == http.StatusOK || !strings.Contains(swRec.Body.String(), "busy") {
		t.Fatalf("switch did not refuse SIGKILL-paused conversation as busy: code=%d body=%s", swRec.Code, swRec.Body.String())
	}

	// Phase 3: Default observe patrol detects anomalies with ZERO writes, ZERO send_now, ZERO deletes, ZERO popups.
	obs1 := svc2.RunConversationPatrol(ctx, t0)
	obs2 := svc2.RunConversationPatrol(ctx, t0.Add(6*time.Minute))
	if obs1.Mode() != reconcile.PatrolObserve || obs2.Mode() != reconcile.PatrolObserve {
		t.Fatalf("default patrol mode = %q / %q, want observe", obs1.Mode().String(), obs2.Mode().String())
	}
	if obs2.AnomalyCount(reconcile.AnomalyViewConflict) != 3 || obs2.AnomalyCount(reconcile.AnomalyStuckRuntimeQueue) != 3 || obs2.AnomalyCount(reconcile.AnomalyStuckManagerQueue) != 0 {
		t.Fatalf("observe sweep 2 anomalies: view=%d stuck_rt=%d stuck_mgr=%d",
			obs2.AnomalyCount(reconcile.AnomalyViewConflict), obs2.AnomalyCount(reconcile.AnomalyStuckRuntimeQueue), obs2.AnomalyCount(reconcile.AnomalyStuckManagerQueue))
	}
	if obs2.Recovered() != 0 || obs2.Blocked() != 0 {
		t.Fatalf("observe sweep 2 performed actions: recovered=%d blocked=%d", obs2.Recovered(), obs2.Blocked())
	}
	hub.mu.Lock()
	if len(hub.sendNowCalls) != 0 || len(hub.queueEditCalls) != 0 || hub.notifyCalls != 0 {
		t.Fatalf("observe mode had side effects: sendNow=%v edit=%v notify=%d", hub.sendNowCalls, hub.queueEditCalls, hub.notifyCalls)
	}
	hub.mu.Unlock()

	// Phase 4: Explicit enforce patrol recovers safe subset, isolates missing-resumeKey & unsafe without deleting!
	t.Setenv(reconcile.EnvConversationReconcileMode, "enforce")
	svc3 := newService()
	_ = svc3.RunConversationPatrol(ctx, t0)
	enf := svc3.RunConversationPatrol(ctx, t0.Add(6*time.Minute))
	if enf.Mode() != reconcile.PatrolEnforce || enf.Recovered() != 1 || enf.Blocked() != 2 {
		t.Fatalf("enforce sweep = (mode=%s recovered=%d blocked=%d)", enf.Mode().String(), enf.Recovered(), enf.Blocked())
	}

	hub.mu.Lock()
	if hub.sendNowCalls[deadlockConv] != 1 || hub.sendNowCalls[missingResKey] != 1 || hub.sendNowCalls[unsafeConv] != 0 {
		t.Fatalf("enforce send_now = %v", hub.sendNowCalls)
	}
	if len(hub.queueEditCalls) != 0 || hub.notifyCalls != 0 {
		t.Fatalf("enforce deleted queues or popped up cards: edit=%v notify=%d", hub.queueEditCalls, hub.notifyCalls)
	}
	hub.mu.Unlock()

	if q := hub.sessionOf(missingResKey).Queued; !slices.Equal(q, []string{pureWakeText}) {
		t.Fatalf("missing-resumeKey queue was altered/deleted: %+v", q)
	}
	readBlocked := svc3.Tool(ctx, assistant.ToolCall{
		Name:      "conversation_read",
		MachineID: machine,
		SessionID: callerConv,
		Arguments: json.RawMessage(`{"id":"` + missingResKey + `"}`),
	})
	if txt := toolText(readBlocked); readBlocked.IsError || !strings.Contains(txt, "execution=blocked") || !strings.Contains(txt, reconcile.ReasonMissingResumeKeyReviewRequired) {
		t.Fatalf("missing-resumeKey conversation_read = %q (err=%v)", txt, readBlocked.IsError)
	}
	readUnsafe := svc3.Tool(ctx, assistant.ToolCall{
		Name:      "conversation_read",
		MachineID: machine,
		SessionID: callerConv,
		Arguments: json.RawMessage(`{"id":"` + unsafeConv + `"}`),
	})
	if txt := toolText(readUnsafe); readUnsafe.IsError || !strings.Contains(txt, "execution=blocked") || !strings.Contains(txt, "unsafe_runtime_queue_stuck") {
		t.Fatalf("unsafe conversation_read = %q (err=%v)", txt, readUnsafe.IsError)
	}

	_ = svc3.RunConversationPatrol(ctx, t0.Add(15*time.Minute))
	hub.mu.Lock()
	if hub.sendNowCalls[missingResKey] != 1 {
		t.Fatalf("missingResKey retried send_now after isolation: %d", hub.sendNowCalls[missingResKey])
	}
	hub.mu.Unlock()

	// Once safe deadlockConv's runtime queue cleared via send_now, SessionsChanged drains the 1 coalesced wake
	// and retires the durable PostgreSQL assistant.relay queue entry cleanly.
	svc3.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: machine, Sessions: hub.sessionList()})
	select {
	case gotID := <-hub.sentCh:
		if gotID != deadlockConv {
			t.Fatalf("drained unexpected conversation %q, want %q", gotID, deadlockConv)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for coalesced wake to drain after safe recovery")
	}
	hub.mu.Lock()
	if hub.assistantSends[deadlockConv] != 1 {
		t.Fatalf("expected exactly 1 coalesced assistant.send after recovery, got %d", hub.assistantSends[deadlockConv])
	}
	hub.mu.Unlock()

	// Wait until the background drain retirement commits to PostgreSQL (zero time.Sleep).
	ticker := time.NewTicker(15 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.After(5 * time.Second)
	for {
		var afterDrain persistedRelayDoc
		if _, err := database.Setting(ctx, "assistant.relay", &afterDrain); err == nil && len(afterDrain.Queue[deadlockConv]) == 0 {
			break
		}
		select {
		case <-deadline:
			var snap persistedRelayDoc
			_, _ = database.Setting(ctx, "assistant.relay", &snap)
			t.Fatalf("PG assistant.relay queue for %s did not drain empty: %+v", deadlockConv, snap.Queue[deadlockConv])
		case <-ticker.C:
		}
	}
}

// TestPostgresConcurrentWakeCoalescingCASConflicts exercises real PostgreSQL row-revision CAS
// conflicts across two independent *assistant.Service instances (and direct CompareSettingRevision
// writers) verifying:
//
//	(a) concurrent sibling appends across stale services never duplicate or drop items;
//	(b) concurrent retirement of M0 does NOT lose a newly admitted wake M1 or its SupervisePending ack;
//	(c) concurrent TriedAt + DeliveryQueued marking on M0 preserves M0 untouched and appends M1 with a distinct OnceID;
//	(d) concurrent coalescing of distinct structured supervise signals across two stale services merges BOTH signals and exact CoalescedCount.
func TestPostgresConcurrentWakeCoalescingCASConflicts(t *testing.T) {
	ctx := context.Background()
	database, err := db.Open(ctx, namedTestURL(t, "wake-cas-conflicts"), db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	if err := database.TruncateForTest(ctx); err != nil {
		t.Fatal(err)
	}

	const machine = "server"
	t0 := time.Date(2026, 12, 19, 13, 0, 0, 0, time.UTC)
	if err := database.PutSetting(ctx, settings.ProfileKey, map[string]any{"machine_id": machine, "main": "conv-main"}); err != nil {
		t.Fatal(err)
	}
	hub := newDeadlockHub(
		proto.Session{SessionID: "conv-main", MachineID: machine, Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: t0},
	)
	newService := func() *assistant.Service {
		store := repositorystore.New(database)
		svc := assistant.New(assistant.Options{
			Hub:     hub,
			Store:   func() assistant.Store { return store },
			Modules: []modapi.Module{},
		})
		t.Cleanup(svc.Close)
		return svc
	}
	readRelay := func(t *testing.T) (persistedRelayDoc, int64) {
		t.Helper()
		var doc persistedRelayDoc
		rev, found, err := database.SettingWithRevision(ctx, "assistant.relay", &doc)
		if err != nil || !found {
			t.Fatalf("SettingWithRevision(assistant.relay): found=%v err=%v", found, err)
		}
		return doc, rev
	}
	mustCAS := func(t *testing.T, rev int64, doc persistedRelayDoc) int64 {
		t.Helper()
		nextRev, saved, err := database.CompareSettingRevision(ctx, "assistant.relay", rev, doc)
		if err != nil || !saved {
			t.Fatalf("CompareSettingRevision(rev=%d): saved=%v err=%v", rev, saved, err)
		}
		return nextRev
	}
	encodeSigs := func(sigs ...persistedSignal) string {
		b, err := json.Marshal(sigs)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	t.Run("a_concurrent_sibling_append_across_two_services", func(t *testing.T) {
		if err := database.PutSetting(ctx, "assistant.relay", persistedRelayDoc{}); err != nil {
			t.Fatal(err)
		}
		svcA, svcB := newService(), newService()
		// Seed initial item through svcA, then warm svcB at the same PG revision so both hold rev R.
		if _, err := svcA.QueueWake(ctx, "conv-a", "promise_check", "Persona", "promise_check", "reason_a", "seed", t0); err != nil {
			t.Fatal(err)
		}
		if _, err := svcB.QueueWake(ctx, "conv-warm", "promise_check", "Persona", "promise_check", "warm", "warm", t0); err != nil {
			t.Fatal(err)
		}
		// Now svcA is stale (missing conv-warm). Both svcA and svcB append distinct siblings concurrently.
		var wg sync.WaitGroup
		errCh := make(chan error, 2)
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, err := svcA.QueueWake(ctx, "conv-a", "promise_check", "Persona", "promise_check", "reason_a", "coalesce-a", t0.Add(time.Minute))
			errCh <- err
		}()
		go func() {
			defer wg.Done()
			_, err := svcB.QueueWake(ctx, "conv-a", "promise_check", "Persona", "promise_check", "reason_b", "sibling-b", t0.Add(2*time.Minute))
			errCh <- err
		}()
		wg.Wait()
		close(errCh)
		for err := range errCh {
			if err != nil {
				t.Fatalf("concurrent dual-service QueueWake failed: %v", err)
			}
		}
		doc, _ := readRelay(t)
		q := doc.Queue["conv-a"]
		if len(q) != 2 {
			t.Fatalf("conv-a queue len = %d, want 2: %+v", len(q), q)
		}
		if q[0].WakeReason != "reason_a" || q[0].CoalescedCount != 1 || q[1].WakeReason != "reason_b" || q[1].CoalescedCount != 0 {
			t.Fatalf("unexpected sibling merge result: %+v", q)
		}
	})

	t.Run("b_concurrent_retirement_of_M0_preserves_M1_and_acks_supervise_pending", func(t *testing.T) {
		sig0 := persistedSignal{Todo: "todo-0", Kind: "matter_escalated", Key: "k0"}
		sig1 := persistedSignal{Todo: "todo-1", Kind: "matter_escalated", Key: "k1"}
		if err := database.PutSetting(ctx, "assistant.relay", persistedRelayDoc{
			SupervisePending: map[string]persistedSignal{"matter_escalated@k1": sig1},
		}); err != nil {
			t.Fatal(err)
		}
		svcA := newService()
		if n, err := svcA.QueueWake(ctx, "conv-b", "supervise", "督办", "supervise", "", "digest-0", t0, encodeSigs(sig0)); err != nil || n != 1 {
			t.Fatalf("seed M0 = (%d, %v)", n, err)
		}
		// Another writer retires M0 in PG while leaving sig1 in supervise_pending; svcA still caches M0!
		doc, rev := readRelay(t)
		delete(doc.Queue, "conv-b")
		mustCAS(t, rev, doc)

		// svcA admits M1(sig1): hits real CAS conflict, rebases onto empty fresh queue -> MUST NOT drop M1, MUST ack sig1!
		if n, err := svcA.QueueWake(ctx, "conv-b", "supervise", "督办", "supervise", "", "digest-1", t0.Add(time.Minute), encodeSigs(sig1)); err != nil || n != 1 {
			t.Fatalf("admit M1 after M0 retired = (%d, %v), want (1, nil)", n, err)
		}
		after, _ := readRelay(t)
		if len(after.Queue["conv-b"]) != 1 || after.Queue["conv-b"][0].Text != "digest-1" || after.Queue["conv-b"][0].CoalescedCount != 0 {
			t.Fatalf("M1 lost or corrupted after concurrent M0 retirement: %+v", after.Queue["conv-b"])
		}
		if _, stillPending := after.SupervisePending["matter_escalated@k1"]; stillPending {
			t.Fatalf("SupervisePending was not acked on CAS rebase: %+v", after.SupervisePending)
		}
	})

	t.Run("c_concurrent_TriedAt_and_DeliveryQueued_preserved_with_distinct_OnceID", func(t *testing.T) {
		if err := database.PutSetting(ctx, "assistant.relay", persistedRelayDoc{}); err != nil {
			t.Fatal(err)
		}
		svcA := newService()
		if n, err := svcA.QueueWake(ctx, "conv-c", "promise_check", "Persona", "promise_check", "same_reason", "identical-wake", t0); err != nil || n != 1 {
			t.Fatalf("seed M0 = (%d, %v)", n, err)
		}
		// Another writer marks M0 as tried & delivery_queued in PG while keeping its implicit hash identity;
		// svcA still caches untried M0!
		doc, rev := readRelay(t)
		triedAt := t0.Add(10 * time.Second)
		origOnceID := doc.Queue["conv-c"][0].OnceID
		doc.Queue["conv-c"][0].TriedAt = triedAt
		doc.Queue["conv-c"][0].DeliveryQueued = true
		mustCAS(t, rev, doc)

		// svcA admits M1 with the EXACT same WakeReason, At, and Text: CAS rebase MUST skip tried M0,
		// preserve TriedAt/DeliveryQueued/OnceID untouched, and synthesize a non-empty distinct OnceID for M1!
		if n, err := svcA.QueueWake(ctx, "conv-c", "promise_check", "Persona", "promise_check", "same_reason", "identical-wake", t0); err != nil || n != 2 {
			t.Fatalf("admit M1 after M0 tried = (%d, %v), want (2, nil)", n, err)
		}
		after, _ := readRelay(t)
		q := after.Queue["conv-c"]
		if len(q) != 2 {
			t.Fatalf("conv-c queue len = %d, want 2: %+v", len(q), q)
		}
		if q[0].OnceID != origOnceID || !q[0].TriedAt.Equal(triedAt) || !q[0].DeliveryQueued {
			t.Fatalf("tried M0 was clobbered: %+v", q[0])
		}
		if q[1].OnceID == "" || q[1].OnceID == q[0].OnceID || !q[1].TriedAt.IsZero() || q[1].DeliveryQueued {
			t.Fatalf("appended M1 collided on OnceID or inherited tried state: m0=%+v m1=%+v", q[0], q[1])
		}
	})

	t.Run("d_concurrent_supervise_signal_coalescing_preserves_both_signals_and_exact_count", func(t *testing.T) {
		// Informational signals: a digest that waits on a decision keeps its own QueuedAt and is never coalesced.
		sig0 := persistedSignal{Todo: "todo-0", Kind: "review", Key: "s0"}
		sig1 := persistedSignal{Todo: "todo-1", Kind: "review", Key: "s1"}
		sig2 := persistedSignal{Todo: "todo-2", Kind: "review", Key: "s2"}
		if err := database.PutSetting(ctx, "assistant.relay", persistedRelayDoc{
			Queue: map[string][]persistedRelayItem{
				"conv-d": {{
					OnceID:    "K0-supervise",
					From:      "supervise",
					FromTitle: "督办",
					Tool:      "supervise",
					Text:      "digest-0",
					Signals:   encodeSigs(sig0),
					At:        t0,
					QueuedAt:  t0,
					Depth:     1,
				}},
			},
			SupervisePending: map[string]persistedSignal{
				"todo-1|review": sig1,
				"todo-2|review": sig2,
			},
		}); err != nil {
			t.Fatal(err)
		}
		svcA, svcB := newService(), newService()
		// Warm both services at the exact same revision by reading a non-mutating view.
		svcA.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: machine, Sessions: hub.sessionList()})
		svcB.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: machine, Sessions: hub.sessionList()})

		// svcA admits sig1 first (bumps PG rev), then svcB (holding stale rev!) admits sig2 -> real PG CAS conflict + rebase!
		if n, err := svcA.QueueWake(ctx, "conv-d", "supervise", "督办", "supervise", "", "digest-1", t0.Add(time.Minute), encodeSigs(sig1)); err != nil || n != 1 {
			t.Fatalf("svcA admit sig1 = (%d, %v), want (1, nil)", n, err)
		}
		if n, err := svcB.QueueWake(ctx, "conv-d", "supervise", "督办", "supervise", "", "digest-2", t0.Add(2*time.Minute), encodeSigs(sig2)); err != nil || n != 1 {
			t.Fatalf("svcB admit sig2 on stale rev = (%d, %v), want (1, nil)", n, err)
		}

		after, _ := readRelay(t)
		q := after.Queue["conv-d"]
		if len(q) != 1 || q[0].OnceID != "K0-supervise" || q[0].CoalescedCount != 2 {
			t.Fatalf("coalesced supervise queue = %+v, want len=1 OnceID=K0-supervise CoalescedCount=2", q)
		}
		var mergedSigs []persistedSignal
		if err := json.Unmarshal([]byte(q[0].Signals), &mergedSigs); err != nil {
			t.Fatalf("unmarshal merged signals: %v", err)
		}
		gotKeys := make([]string, 0, len(mergedSigs))
		for _, g := range mergedSigs {
			gotKeys = append(gotKeys, g.Key)
		}
		slices.Sort(gotKeys)
		if !slices.Equal(gotKeys, []string{"s0", "s1", "s2"}) {
			t.Fatalf("merged signal keys = %v, want [s0 s1 s2]", gotKeys)
		}
		if len(after.SupervisePending) != 0 {
			t.Fatalf("SupervisePending still has unacked entries: %+v", after.SupervisePending)
		}
	})
}

// TestPostgresEnforcePatrolDrainsStuckManagerQueue verifies end-to-end against real PostgreSQL
// that enforce-mode ConversationPatrol on a stuck_manager_queue (rtQ == 0, aged safe Manager wake)
// does NOT self-suppress its own DrainConversation -> drainRelays call, delivers assistant.send,
// and drains the PG assistant.relay queue empty.
func TestPostgresEnforcePatrolDrainsStuckManagerQueue(t *testing.T) {
	ctx := context.Background()
	database, err := db.Open(ctx, namedTestURL(t, "enforce-stuck-mgr"), db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	if err := database.TruncateForTest(ctx); err != nil {
		t.Fatal(err)
	}

	const (
		machine      = "server"
		stuckMgrConv = "conv-stuck-mgr"
	)
	t0 := time.Date(2026, 12, 19, 14, 0, 0, 0, time.UTC)
	if err := database.PutSetting(ctx, settings.ProfileKey, map[string]any{"machine_id": machine, "main": "conv-main"}); err != nil {
		t.Fatal(err)
	}
	if err := database.PutSetting(ctx, "assistant.relay", persistedRelayDoc{
		Queue: map[string][]persistedRelayItem{
			stuckMgrConv: {{
				From:       "promise_check",
				FromTitle:  "Persona",
				Tool:       "promise_check",
				WakeReason: "aged_mgr_wake",
				Text:       "check stalled promise",
				At:         t0.Add(-10 * time.Minute),
				QueuedAt:   t0.Add(-10 * time.Minute),
				Depth:      1,
			}},
		},
	}); err != nil {
		t.Fatal(err)
	}

	hub := newDeadlockHub(
		proto.Session{SessionID: stuckMgrConv, MachineID: machine, Assistant: true, Title: "StuckMgr", Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: t0},
	)
	store := repositorystore.New(database)
	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
	})
	t.Cleanup(svc.Close)

	t.Setenv(reconcile.EnvConversationReconcileMode, "enforce")
	report := svc.RunConversationPatrol(ctx, t0)
	if report.Mode() != reconcile.PatrolEnforce || report.AnomalyCount(reconcile.AnomalyStuckManagerQueue) != 1 || report.Recovered() != 1 {
		t.Fatalf("enforce stuck_manager_queue report = (mode=%s mgr=%d rec=%d)",
			report.Mode().String(), report.AnomalyCount(reconcile.AnomalyStuckManagerQueue), report.Recovered())
	}

	select {
	case gotID := <-hub.sentCh:
		if gotID != stuckMgrConv {
			t.Fatalf("drained unexpected conversation %q, want %q", gotID, stuckMgrConv)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("enforce patrol self-suppressed or failed to drain stuck_manager_queue")
	}
	hub.mu.Lock()
	if hub.assistantSends[stuckMgrConv] != 1 {
		t.Fatalf("assistant.send count = %d, want 1", hub.assistantSends[stuckMgrConv])
	}
	hub.mu.Unlock()

	ticker := time.NewTicker(15 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.After(5 * time.Second)
	for {
		var afterDrain persistedRelayDoc
		if _, err := database.Setting(ctx, "assistant.relay", &afterDrain); err == nil && len(afterDrain.Queue[stuckMgrConv]) == 0 {
			break
		}
		select {
		case <-deadline:
			var snap persistedRelayDoc
			_, _ = database.Setting(ctx, "assistant.relay", &snap)
			t.Fatalf("PG assistant.relay queue for %s did not drain empty: %+v", stuckMgrConv, snap.Queue[stuckMgrConv])
		case <-ticker.C:
		}
	}
}
