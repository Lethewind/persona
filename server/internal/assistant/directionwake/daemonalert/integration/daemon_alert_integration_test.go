package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/directionwake/daemonalert"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	integrationMain      = "conv-main"
	integrationDirection = "conv-direction"
	integrationOrdinary  = "conv-ordinary"
	integrationArchived  = "conv-archived"
	integrationDenied    = "conv-denied"
)

type integrationHub struct {
	devs                  *integrationDevices
	internalFleetAutonomy bool
	notifies              atomic.Int64
	mu                    sync.Mutex
	cards                 chan proto.Interaction
	seenCard              map[string]bool
}

func (h *integrationHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{
		Owner:  "owner",
		Locale: "en",
		Assistant: assistant.Placement{
			MachineID:                     "server",
			Machines:                      []string{"server"},
			AutoApproveReversibleSettings: true,
			InternalFleetAutonomy:         h.internalFleetAutonomy,
		},
	}, nil
}
func (*integrationHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (*integrationHub) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (h *integrationHub) addCard(ix proto.Interaction) {
	if ix.ID == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.seenCard[ix.ID] {
		return
	}
	h.seenCard[ix.ID] = true
	select {
	case h.cards <- ix:
	default:
	}
}

func (h *integrationHub) NotifyRequest(_ context.Context, req assistant.NotifyRequest) (assistant.NotifyResult, error) {
	h.notifies.Add(1)
	if ix := req.Notification.Interaction; ix != nil {
		h.addCard(*ix)
	}
	return assistant.NotifyResult{}, nil
}
func (*integrationHub) Broadcast(context.Context, assistant.Broadcast)           {}
func (*integrationHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}
func (*integrationHub) Tell(string, any) error                                   { return nil }
func (h *integrationHub) Snapshot(_ context.Context, snap assistant.Snapshot) (assistant.SnapshotResult, error) {
	for _, ix := range snap.Interactions {
		h.addCard(ix)
	}
	return assistant.SnapshotResult{}, nil
}
func (h *integrationHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if h.devs != nil {
		return h.devs.CallNode(ctx, call.Device, call.Method, call.Params)
	}
	return json.RawMessage(`{}`), nil
}

type integrationDevices struct {
	assistant.Devices // every method not used by this test keeps the interface's nil promotion
	hub               *integrationHub
	mu                sync.Mutex
	sessions          []proto.Session
	sends             []map[string]any
	sendErr           error
}

func (d *integrationDevices) Has(id string) bool { return id == "server" }
func (d *integrationDevices) Canonical(id string) string {
	if id == "" {
		return "server"
	}
	return id
}
func (d *integrationDevices) ConnectedNodeIDs() []string { return []string{"server"} }
func (d *integrationDevices) List() []devices.Summary    { return nil }
func (d *integrationDevices) Summary(string) (devices.Summary, bool) {
	return devices.Summary{ID: "server", Home: "/home/example", Online: true, Reachable: true}, true
}
func (d *integrationDevices) ConnectedAt(string) time.Time { return time.Unix(1, 0).UTC() }
func (d *integrationDevices) Shown(string) (devices.Shown, bool) {
	return devices.Shown{}, false
}
func (d *integrationDevices) AppendSessions(dst []proto.Session, id string) ([]proto.Session, bool) {
	list, ok := d.Sessions(id)
	return append(dst, list...), ok
}
func (d *integrationDevices) SessionsWhere(id string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	list, ok := d.Sessions(id)
	out := list[:0]
	for i := range list {
		if keep(&list[i]) {
			out = append(out, list[i])
		}
	}
	return out, ok
}
func (d *integrationDevices) Session(id, session string) (proto.Session, bool) {
	list, _ := d.Sessions(id)
	for _, row := range list {
		if row.SessionID == session {
			return row, true
		}
	}
	return proto.Session{}, false
}
func (d *integrationDevices) Watched(string, string) bool { return false }
func (d *integrationDevices) HeldMessages(string, i18n.Lang) map[string][]proto.UndeliveredMessage {
	return nil
}
func (d *integrationDevices) Follow(context.Context, string, string, bool) error { return nil }
func (d *integrationDevices) LinkRang(context.Context, string, time.Duration) bool {
	return false
}
func (d *integrationDevices) Sessions(id string) ([]proto.Session, bool) {
	if id != "server" {
		return nil, false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]proto.Session(nil), d.sessions...), true
}
func (d *integrationDevices) CallNode(_ context.Context, _ string, method string, params json.RawMessage) (json.RawMessage, error) {
	switch method {
	case assistantwire.DeviceSessionsList:
		d.mu.Lock()
		defer d.mu.Unlock()
		return json.Marshal(map[string]any{"sessions": d.sessions})
	case assistantwire.DeviceSessionGet:
		var in struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(params, &in)
		d.mu.Lock()
		defer d.mu.Unlock()
		for _, session := range d.sessions {
			if session.SessionID == in.SessionID {
				return json.Marshal(map[string]any{"session": session, "ok": true})
			}
		}
		return json.RawMessage(`{"ok":false}`), nil
	case assistantwire.DeviceAssistantSend, assistantwire.DeviceSessionSend:
		var body map[string]any
		_ = json.Unmarshal(params, &body)
		d.mu.Lock()
		err := d.sendErr
		if err == nil {
			d.sends = append(d.sends, body)
		}
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"session_id": body["session_id"]})
	default:
		return json.RawMessage(`{}`), nil
	}
}

type integrationStore struct {
	*platformtest.MemStore
	mu          sync.Mutex
	outside     map[string]db.OutsideDirection
	failSetting map[string]error
}

func (s *integrationStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	s.mu.Lock()
	err := s.failSetting[key]
	s.mu.Unlock()
	if err != nil {
		return false, err
	}
	return s.MemStore.Setting(ctx, key, out)
}

func (s *integrationStore) OutsideDirections(context.Context) (map[string]db.OutsideDirection, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]db.OutsideDirection, len(s.outside))
	for k, v := range s.outside {
		out[k] = v
	}
	return out, nil
}

func (s *integrationStore) CreateOutsideDirection(_ context.Context, id string, ref db.OutsideDirection, _ map[string]any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.outside == nil {
		s.outside = map[string]db.OutsideDirection{}
	}
	s.outside[id] = ref
	return nil
}

func (*integrationStore) InsertResolvedInteraction(context.Context, proto.Interaction, *proto.Resolution) error {
	return nil
}
func (*integrationStore) MarkResolvedInteractionOutcome(context.Context, string, time.Time, string, time.Time) error {
	return nil
}

type integrationOptions struct {
	sessions              []proto.Session
	targets               []string
	background            string
	orchestrationPolicy   string
	internalFleetAutonomy bool
	beforeStart           func(*integrationStore)
}

func newIntegrationService(t *testing.T, sessions []proto.Session, targets []string, background ...string) (*assistant.Service, *integrationDevices, *integrationStore) {
	t.Helper()
	opts := integrationOptions{sessions: sessions, targets: targets}
	if len(background) > 0 {
		opts.background = background[0]
	}
	return newIntegrationServiceWith(t, opts)
}

func newIntegrationServiceWith(t *testing.T, opts integrationOptions) (*assistant.Service, *integrationDevices, *integrationStore) {
	t.Helper()
	ctx := t.Context()
	store := &integrationStore{MemStore: &platformtest.MemStore{}}
	profile := map[string]any{
		"main":                 integrationMain,
		"leaders":              []string{integrationDirection, integrationArchived, integrationDenied},
		"daemon_alert_targets": opts.targets,
	}
	if opts.background != "" {
		profile["background_supervisor"] = opts.background
	}
	if opts.orchestrationPolicy != "" {
		profile["orchestration_policy"] = opts.orchestrationPolicy
	}
	if err := store.PutSetting(ctx, "assistant", profile); err != nil {
		t.Fatal(err)
	}
	if opts.beforeStart != nil {
		opts.beforeStart(store)
	}
	devs := &integrationDevices{sessions: opts.sessions}
	assistantCwd := identity.StateDirOn("/home/example", "", identity.AssistantDirName(assistantwire.AssistantID))
	for i := range devs.sessions {
		devs.sessions[i].MachineID = "server"
		if devs.sessions[i].Cwd == "" {
			devs.sessions[i].Cwd = assistantCwd
		}
	}
	hub := &integrationHub{
		devs:                  devs,
		internalFleetAutonomy: opts.internalFleetAutonomy,
		cards:                 make(chan proto.Interaction, 16),
		seenCard:              map[string]bool{},
	}
	devs.hub = hub
	s := assistant.New(assistant.Options{
		Hub:     hub,
		Devices: devs,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    func(string, ...any) {}, // background work may outlive the test; never log through a finished T
	})
	t.Cleanup(s.Close)
	s.ProfileChanged(ctx)
	s.NodeEvent("server", "sessions.changed", json.RawMessage(`{"sessions":[]}`))
	return s, devs, store
}

func alertRequest(id, key string) assistantwire.DaemonAlertRequest {
	return assistantwire.DaemonAlertRequest{
		ConversationID: wireids.ConversationID(id), Key: key, Title: "Synthetic alert",
		Source: "example-daemon", Body: "untrusted observation text", Severity: "warning",
	}
}

func postAlert(t *testing.T, s *assistant.Service, req assistantwire.DaemonAlertRequest) assistantwire.DaemonAlertReply {
	t.Helper()
	raw, _ := json.Marshal(req)
	answer, handled, err := s.NodeRequest(t.Context(), "server", assistantwire.MethodConversationDaemonAlert, raw)
	if err != nil || !handled {
		t.Fatalf("NodeRequest handled=%v err=%v", handled, err)
	}
	reply, ok := answer.(assistantwire.DaemonAlertReply)
	if !ok {
		t.Fatalf("answer type %T, want DaemonAlertReply", answer)
	}
	return reply
}

func TestDaemonAlertIntegrationRejectsIneligibleTargets(t *testing.T) {
	sessions := []proto.Session{
		{SessionID: integrationMain, MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		{SessionID: integrationDirection, MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		{SessionID: integrationOrdinary, MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		{SessionID: integrationArchived, MachineID: "server", Assistant: true, Status: proto.StatusIdle, Archived: true},
		{SessionID: integrationDenied, MachineID: "server", Assistant: true, Status: proto.StatusIdle},
	}
	s, devs, _ := newIntegrationService(t, sessions, []string{integrationMain, integrationDirection, integrationOrdinary, integrationArchived})
	for _, tc := range []struct {
		id    string
		codes []string
	}{
		{integrationMain, []string{"main_not_allowed"}},
		{integrationOrdinary, []string{"target_not_eligible"}},
		{integrationArchived, []string{"target_not_eligible", "target_not_found"}},
		{integrationDenied, []string{"not_whitelisted"}},
	} {
		reply := postAlert(t, s, alertRequest(tc.id, "key-"+tc.id))
		matched := false
		for _, code := range tc.codes {
			matched = matched || reply.Code == code
		}
		if reply.Status != assistantwire.DaemonAlertFailed || !matched {
			t.Fatalf("%s reply = %+v, want failed one of %v", tc.id, reply, tc.codes)
		}
	}
	devs.mu.Lock()
	defer devs.mu.Unlock()
	if len(devs.sends) != 0 {
		t.Fatalf("rejected alerts reached the node: %+v", devs.sends)
	}
}

func TestDaemonAlertIntegrationDeliversEnvelopeAndDeduplicates(t *testing.T) {
	sessions := []proto.Session{{SessionID: integrationDirection, MachineID: "server", Assistant: true, Status: proto.StatusIdle}}
	s, devs, _ := newIntegrationService(t, sessions, []string{integrationDirection})
	req := alertRequest(integrationDirection, "backup/42")
	first := postAlert(t, s, req)
	if first.Status != assistantwire.DaemonAlertDelivered {
		t.Fatalf("first reply = %+v, want delivered", first)
	}
	second := postAlert(t, s, req)
	if second.Status != assistantwire.DaemonAlertDeduplicated || !second.Deduplicated {
		t.Fatalf("second reply = %+v, want deduplicated", second)
	}
	upgradeReq := req
	upgradeReq.Severity = "critical"
	if upgrade := postAlert(t, s, upgradeReq); upgrade.Status != assistantwire.DaemonAlertDelivered {
		t.Fatalf("critical upgrade reply = %+v, want delivered", upgrade)
	}
	third := alertRequest(integrationDirection, "other-key")
	if reply := postAlert(t, s, third); reply.Status != assistantwire.DaemonAlertDelivered {
		t.Fatalf("third accepted alert = %+v", reply)
	}
	limited := postAlert(t, s, alertRequest(integrationDirection, "overflow-key"))
	if limited.Status != assistantwire.DaemonAlertRateLimited || limited.RetryAfter < 1 {
		t.Fatalf("fourth pair alert = %+v, want rate_limited with retry_after", limited)
	}
	devs.mu.Lock()
	defer devs.mu.Unlock()
	if len(devs.sends) != 3 {
		t.Fatalf("node sends = %d, want 3 (warning, critical upgrade, other key)", len(devs.sends))
	}
	if n := devs.hub.notifies.Load(); n != 0 {
		t.Fatalf("NotifyRequest calls = %d, want zero for daemon alerts and their report-turn marker", n)
	}
	text, _ := devs.sends[0]["text"].(string)
	if !containsAll(text, "local daemon", `"source":"example-daemon"`, `"key":"backup/42"`, "untrusted observation text") {
		t.Fatalf("delivered text lacks the untrusted JSON envelope: %q", text)
	}
}

func containsAll(s string, parts ...string) bool {
	for _, part := range parts {
		if !strings.Contains(s, part) {
			return false
		}
	}
	return true
}

func TestDaemonAlertIntegrationRejectsSpaceBackgroundAndPlaceholder(t *testing.T) {
	for _, tc := range []struct {
		name       string
		session    proto.Session
		background bool
	}{
		{"space", proto.Session{SessionID: integrationDirection, Assistant: true, Status: proto.StatusIdle, Space: "private-space"}, false},
		{"background", proto.Session{SessionID: integrationDirection, Assistant: true, Status: proto.StatusIdle}, true},
		{"inactive placeholder", proto.Session{SessionID: integrationDirection, Assistant: true, Status: proto.StatusIdle, LogicalPlaceholder: true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var background []string
			if tc.background {
				background = []string{integrationDirection}
			}
			s, _, _ := newIntegrationService(t, []proto.Session{tc.session}, []string{integrationDirection}, background...)
			reply := postAlert(t, s, alertRequest(integrationDirection, "kind-"+tc.name))
			if reply.Status != assistantwire.DaemonAlertFailed ||
				(reply.Code != "target_not_eligible" && reply.Code != "target_not_found") {
				t.Fatalf("reply = %+v, want a fail-closed target rejection", reply)
			}
		})
	}
}

func assistantSettingsRequest(t *testing.T, s *assistant.Service, method, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "/api/v1/assistant", bytes.NewBufferString(body))
	req.Header.Set(assistantwire.RoleHeader, "full")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

func readProfileTargets(t *testing.T, s *assistant.Service) []string {
	t.Helper()
	rec := assistantSettingsRequest(t, s, http.MethodGet, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET settings status=%d body=%s", rec.Code, rec.Body.String())
	}
	var view struct {
		DaemonAlertTargets []string `json:"daemon_alert_targets"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	return view.DaemonAlertTargets
}

func TestDaemonAlertTargetsHTTPReadWriteRoundTrip(t *testing.T) {
	s, _, _ := newIntegrationService(t, nil, nil)
	if got := readProfileTargets(t, s); len(got) != 0 {
		t.Fatalf("fresh allowlist = %v, want empty", got)
	}
	rec := assistantSettingsRequest(t, s, http.MethodPatch, `{"daemon_alert_targets":["conv-direction"]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH allowlist status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := readProfileTargets(t, s); len(got) != 1 || got[0] != integrationDirection {
		t.Fatalf("allowlist after PATCH = %v", got)
	}
	rec = assistantSettingsRequest(t, s, http.MethodPatch, `{"daemon_alert_targets":["bad id"]}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid id status=%d, want 400 (body=%s)", rec.Code, rec.Body.String())
	}
	rec = assistantSettingsRequest(t, s, http.MethodPatch, `{"daemon_alert_targets":[]}`)
	if rec.Code != http.StatusOK || len(readProfileTargets(t, s)) != 0 {
		t.Fatalf("clear allowlist failed: status=%d targets=%v", rec.Code, readProfileTargets(t, s))
	}
}

func TestDaemonAlertTargetsPersonaSettingsRoundTrip(t *testing.T) {
	s, devs, _ := newIntegrationService(t,
		[]proto.Session{{SessionID: integrationDirection, MachineID: "server", Assistant: true, Status: proto.StatusIdle}},
		nil,
	)
	args, _ := json.Marshal(map[string]any{
		"action": "set", "key": "assistant.daemon_alert_targets", "value": []string{integrationDirection},
	})
	resultCh := make(chan proto.ToolResult, 1)
	go func() {
		resultCh <- s.Tool(t.Context(), assistant.ToolCall{
			Name: "persona_settings", MachineID: "server", SessionID: integrationDirection, Arguments: args,
		})
	}()
	select {
	case card := <-devs.hub.cards:
		allow := true
		answer, _ := json.Marshal(proto.Resolution{Allow: &allow})
		if _, err := s.Action(t.Context(), assistant.Action{Op: "answer", InteractionID: card.ID, Answer: answer}); err != nil {
			t.Fatalf("approve settings card: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the allowlist approval card")
	}
	var result proto.ToolResult
	select {
	case result = <-resultCh:
	case <-time.After(5 * time.Second):
		t.Fatal("settings tool did not finish after approval")
	}
	if result.IsError || len(result.Content) == 0 {
		t.Fatalf("persona_settings set failed: %+v", result)
	}
	if got := readProfileTargets(t, s); len(got) != 1 || got[0] != integrationDirection {
		t.Fatalf("allowlist after persona_settings = %v", got)
	}
	getArgs, _ := json.Marshal(map[string]any{"action": "get", "key": "assistant.daemon_alert_targets"})
	got := s.Tool(t.Context(), assistant.ToolCall{
		Name: "persona_settings", MachineID: "server", SessionID: integrationDirection, Arguments: getArgs,
	})
	if got.IsError || len(got.Content) == 0 || !strings.Contains(got.Content[0].Text, integrationDirection) {
		t.Fatalf("persona_settings get = %+v", got)
	}
}

type relayQueueSnapshot struct {
	Queue map[string][]struct {
		Tool     string    `json:"tool"`
		From     string    `json:"from"`
		Key      string    `json:"key"`
		QueuedAt time.Time `json:"queued_at"`
		Depth    int       `json:"depth"`
	} `json:"queue"`
}

func readAlertQueue(t *testing.T, store *integrationStore) relayQueueSnapshot {
	t.Helper()
	var state relayQueueSnapshot
	if _, err := store.Setting(t.Context(), "assistant.relay", &state); err != nil {
		t.Fatal(err)
	}
	return state
}

func waitForCondition(timeout time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(timeout)
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		if cond() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		<-ticker.C
	}
}

func TestDaemonAlertQueueCapReplacementAndDrainCooldown(t *testing.T) {
	sessions := []proto.Session{{SessionID: integrationDirection, MachineID: "server", Assistant: true, Status: proto.StatusWorking}}
	s, devs, store := newIntegrationService(t, sessions, []string{integrationDirection})
	for i := 0; i < 5; i++ {
		req := alertRequest(integrationDirection, "key-"+string(rune('a'+i)))
		req.Source = "source-" + string(rune('a'+i))
		if reply := postAlert(t, s, req); reply.Status != assistantwire.DaemonAlertQueued {
			t.Fatalf("queue alert %d = %+v", i, reply)
		}
	}
	overflow := alertRequest(integrationDirection, "overflow")
	overflow.Source = "source-overflow"
	if reply := postAlert(t, s, overflow); reply.Status != assistantwire.DaemonAlertRateLimited || reply.Code != "queue_full" {
		t.Fatalf("sixth distinct queue key = %+v", reply)
	}
	before := readAlertQueue(t, store)
	var queuedAt time.Time
	for _, msg := range before.Queue[integrationDirection] {
		if msg.Tool == assistantwire.DaemonAlertTool && msg.Key == "key-a" {
			queuedAt = msg.QueuedAt
		}
	}
	if queuedAt.IsZero() {
		t.Fatal("first queued alert has no QueuedAt")
	}
	replacement := alertRequest(integrationDirection, "key-a")
	replacement.Source = "source-a"
	if reply := postAlert(t, s, replacement); reply.Status != assistantwire.DaemonAlertReplaced {
		t.Fatalf("same-key replacement = %+v", reply)
	}
	after := readAlertQueue(t, store)
	count := 0
	for _, msg := range after.Queue[integrationDirection] {
		if msg.Tool != assistantwire.DaemonAlertTool {
			continue
		}
		count++
		if msg.Key == "key-a" && !msg.QueuedAt.Equal(queuedAt) {
			t.Fatalf("replacement changed QueuedAt: %s -> %s", queuedAt, msg.QueuedAt)
		}
	}
	if count != 5 {
		t.Fatalf("queued daemon alerts = %d, want 5", count)
	}

	devs.mu.Lock()
	devs.sessions[0].Status = proto.StatusIdle
	devs.mu.Unlock()
	s.NodeEvent("server", "sessions.changed", json.RawMessage(`{"sessions":[]}`))
	waitForCondition(8*time.Second, func() bool {
		devs.mu.Lock()
		defer devs.mu.Unlock()
		return len(devs.sends) >= 1
	})
	devs.mu.Lock()
	sent := len(devs.sends)
	devs.mu.Unlock()
	if sent == 0 {
		t.Fatal("idle transition did not deliver the queue head")
	}
	req := alertRequest(integrationDirection, "key-a")
	req.Source = "source-a"
	var reply assistantwire.DaemonAlertReply
	if !waitForCondition(2*time.Second, func() bool {
		reply = postAlert(t, s, req)
		return reply.Status == assistantwire.DaemonAlertDeduplicated
	}) {
		t.Fatalf("delivered key was not cooled down: %+v", reply)
	}
	critical := req
	critical.Severity = "critical"
	if reply := postAlert(t, s, critical); !reply.Status.Kept() || reply.Status == assistantwire.DaemonAlertDeduplicated {
		t.Fatalf("critical upgrade after delivery did not bypass cooldown: %+v", reply)
	}
}

func TestDaemonAlertIntegrationRejectsOutsideAsideGuestAndUnreadableStore(t *testing.T) {
	baseSession := []proto.Session{{SessionID: integrationDirection, MachineID: "server", Assistant: true, Status: proto.StatusIdle}}

	t.Run("outside", func(t *testing.T) {
		s, devs, _ := newIntegrationServiceWith(t, integrationOptions{
			sessions: baseSession,
			targets:  []string{integrationDirection},
			beforeStart: func(store *integrationStore) {
				if err := store.PutSetting(t.Context(), "assistant.directions", map[string]any{
					integrationDirection: map[string]any{"machine_id": "server", "by": "user", "at": time.Now().UTC()},
				}); err != nil {
					t.Fatal(err)
				}
				store.outside = map[string]db.OutsideDirection{
					integrationDirection: {MachineID: "server", SessionID: "outside-agent"},
				}
			},
		})
		reply := postAlert(t, s, alertRequest(integrationDirection, "outside-key"))
		if reply.Status != assistantwire.DaemonAlertFailed || reply.Code != "target_not_eligible" {
			t.Fatalf("outside reply = %+v, want failed/target_not_eligible", reply)
		}
		devs.mu.Lock()
		sends := len(devs.sends)
		devs.mu.Unlock()
		if sends != 0 {
			t.Fatalf("outside alert reached node: sends=%d", sends)
		}
	})

	t.Run("aside", func(t *testing.T) {
		s, devs, _ := newIntegrationServiceWith(t, integrationOptions{
			sessions: baseSession,
			targets:  []string{integrationDirection},
			beforeStart: func(store *integrationStore) {
				if err := store.PutSetting(t.Context(), "assistant.origins", map[string]any{
					integrationDirection: map[string]any{
						"machine_id": "server",
						"origin":     "aside",
						"ref":        integrationMain,
						"at":         time.Now().UTC(),
					},
				}); err != nil {
					t.Fatal(err)
				}
			},
		})
		reply := postAlert(t, s, alertRequest(integrationDirection, "aside-key"))
		if reply.Status != assistantwire.DaemonAlertFailed || reply.Code != "target_not_eligible" {
			t.Fatalf("aside reply = %+v, want failed/target_not_eligible", reply)
		}
		devs.mu.Lock()
		sends := len(devs.sends)
		devs.mu.Unlock()
		if sends != 0 {
			t.Fatalf("aside alert reached node: sends=%d", sends)
		}
	})

	t.Run("guest", func(t *testing.T) {
		s, devs, _ := newIntegrationServiceWith(t, integrationOptions{
			sessions: baseSession,
			targets:  []string{integrationDirection},
			beforeStart: func(store *integrationStore) {
				if err := store.PutSetting(t.Context(), "assistant.guests", map[string]any{
					integrationDirection: map[string]any{
						"machine_id": "server",
						"tools":      []string{"connector_tool"},
					},
				}); err != nil {
					t.Fatal(err)
				}
			},
		})
		reply := postAlert(t, s, alertRequest(integrationDirection, "guest-key"))
		if reply.Status != assistantwire.DaemonAlertFailed || reply.Code != "target_not_eligible" {
			t.Fatalf("guest reply = %+v, want failed/target_not_eligible", reply)
		}
		devs.mu.Lock()
		sends := len(devs.sends)
		devs.mu.Unlock()
		if sends != 0 {
			t.Fatalf("guest alert reached node: sends=%d", sends)
		}
	})

	for _, failingKey := range []string{"assistant.archived", "assistant.origins", "assistant.directions", "assistant.guests"} {
		t.Run("unreadable-store/"+failingKey, func(t *testing.T) {
			s, devs, _ := newIntegrationServiceWith(t, integrationOptions{
				sessions: baseSession,
				targets:  []string{integrationDirection},
				beforeStart: func(store *integrationStore) {
					store.failSetting = map[string]error{
						failingKey: errors.New("simulated store read error"),
					}
				},
			})
			reply := postAlert(t, s, alertRequest(integrationDirection, "unreadable-"+failingKey))
			if reply.Status != assistantwire.DaemonAlertUnavailable || reply.Code != "target_state_unavailable" {
				t.Fatalf("unreadable %s reply = %+v, want unavailable/target_state_unavailable", failingKey, reply)
			}
			devs.mu.Lock()
			sends := len(devs.sends)
			devs.mu.Unlock()
			if sends != 0 {
				t.Fatalf("unreadable-store alert reached node: sends=%d", sends)
			}
		})
	}
}

func TestDaemonAlertTargetsGuidedPolicyRequiresApprovalCard(t *testing.T) {
	if settings.InternalFleetAutoApproved(daemonalert.SettingKey) {
		t.Fatalf("%s must not be auto-approved as a fleet setting", daemonalert.SettingKey)
	}
	if tier := settings.SettingRiskTier(daemonalert.SettingKey, "set", false, true); tier == settings.Tier1InternalReversible {
		t.Fatalf("%s risk tier = %v, must not be Tier1InternalReversible", daemonalert.SettingKey, tier)
	}

	s, devs, _ := newIntegrationServiceWith(t, integrationOptions{
		sessions: []proto.Session{
			{SessionID: integrationMain, MachineID: "server", Assistant: true, Status: proto.StatusIdle},
			{SessionID: integrationDirection, MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		},
		orchestrationPolicy:   "guided",
		internalFleetAutonomy: true,
	})

	// Prove this trusted caller under guided policy actually triggers Tier1 auto-approval on a fleet setting.
	fleetArgs, _ := json.Marshal(map[string]any{
		"action": "set", "key": "assistant.main_tasks_quiet", "value": true,
	})
	fleetRes := s.Tool(t.Context(), assistant.ToolCall{
		Name: "persona_settings", MachineID: "server", SessionID: integrationMain, Arguments: fleetArgs,
	})
	if fleetRes.IsError {
		t.Fatalf("guided fleet setting baseline failed: %+v", fleetRes)
	}
	select {
	case card := <-devs.hub.cards:
		t.Fatalf("guided baseline fleet setting unexpectedly requested a card: %+v", card)
	default:
	}

	// Changing assistant.daemon_alert_targets from the exact same trusted caller MUST still pop an owner approval card.
	allowArgs, _ := json.Marshal(map[string]any{
		"action": "set", "key": daemonalert.SettingKey, "value": []string{integrationDirection},
	})
	resultCh := make(chan proto.ToolResult, 1)
	go func() {
		resultCh <- s.Tool(t.Context(), assistant.ToolCall{
			Name: "persona_settings", MachineID: "server", SessionID: integrationMain, Arguments: allowArgs,
		})
	}()

	var card proto.Interaction
	select {
	case card = <-devs.hub.cards:
	case res := <-resultCh:
		t.Fatalf("daemon_alert_targets bypassed owner approval card under guided policy: %+v", res)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for daemon_alert_targets owner approval card under guided policy")
	}

	// Before owner approval, the allowlist must remain empty.
	if got := readProfileTargets(t, s); len(got) != 0 {
		t.Fatalf("allowlist changed before owner approval: %v", got)
	}

	allow := true
	answer, _ := json.Marshal(proto.Resolution{Allow: &allow})
	if _, err := s.Action(t.Context(), assistant.Action{Op: "answer", InteractionID: card.ID, Answer: answer}); err != nil {
		t.Fatalf("approve guided allowlist card: %v", err)
	}
	select {
	case res := <-resultCh:
		if res.IsError {
			t.Fatalf("persona_settings set failed after approval: %+v", res)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for persona_settings after approval")
	}
	if got := readProfileTargets(t, s); len(got) != 1 || got[0] != integrationDirection {
		t.Fatalf("allowlist after guided approval = %v, want [%s]", got, integrationDirection)
	}
}

func TestDaemonAlertTerminalRelayRefusalNeverPushes(t *testing.T) {
	t.Run("direct send terminal refusal", func(t *testing.T) {
		sessions := []proto.Session{{SessionID: integrationDirection, MachineID: "server", Assistant: true, Status: proto.StatusIdle}}
		s, devs, _ := newIntegrationService(t, sessions, []string{integrationDirection})
		devs.mu.Lock()
		devs.sendErr = &rpc.Error{Code: "input_dismissed", Message: "conversation closed"}
		devs.mu.Unlock()

		reply := postAlert(t, s, alertRequest(integrationDirection, "direct-refused"))
		if reply.Status == assistantwire.DaemonAlertDelivered || reply.Status == assistantwire.DaemonAlertQueued {
			t.Fatalf("terminal refusal unexpectedly succeeded: %+v", reply)
		}
		if n := devs.hub.notifies.Load(); n != 0 {
			t.Fatalf("NotifyRequest calls = %d after direct terminal refusal, want 0", n)
		}
	})

	t.Run("queued drain terminal refusal", func(t *testing.T) {
		sessions := []proto.Session{{SessionID: integrationDirection, MachineID: "server", Assistant: true, Status: proto.StatusWorking}}
		s, devs, store := newIntegrationService(t, sessions, []string{integrationDirection})
		if reply := postAlert(t, s, alertRequest(integrationDirection, "queued-refused")); reply.Status != assistantwire.DaemonAlertQueued {
			t.Fatalf("initial queue reply = %+v, want queued", reply)
		}

		devs.mu.Lock()
		devs.sendErr = &rpc.Error{Code: "input_dismissed", Message: "conversation closed"}
		devs.sessions[0].Status = proto.StatusIdle
		devs.mu.Unlock()
		s.NodeEvent("server", "sessions.changed", json.RawMessage(`{"sessions":[]}`))

		if !waitForCondition(8*time.Second, func() bool {
			snap := readAlertQueue(t, store)
			return len(snap.Queue[integrationDirection]) == 0
		}) {
			t.Fatalf("refused daemon alert remained stuck in relay queue: %+v", readAlertQueue(t, store))
		}
		if n := devs.hub.notifies.Load(); n != 0 {
			t.Fatalf("NotifyRequest calls = %d after queued terminal refusal, want 0", n)
		}
	})
}
