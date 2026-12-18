package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	devicestate "github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type autoReviewDevices struct {
	hub *autoReviewHub
}

func (autoReviewDevices) Hello(json.RawMessage) {}
func (autoReviewDevices) BusUp()                {}
func (autoReviewDevices) Request(context.Context, string, json.RawMessage) (any, bool, error) {
	return nil, false, nil
}
func (autoReviewDevices) Event(string, json.RawMessage) bool     { return false }
func (autoReviewDevices) Handler(next http.Handler) http.Handler { return next }
func (autoReviewDevices) Canonical(id string) string             { return id }
func (autoReviewDevices) Has(string) bool                        { return false }
func (autoReviewDevices) CallNode(context.Context, string, string, json.RawMessage) (json.RawMessage, error) {
	return nil, errors.New("unused")
}
func (autoReviewDevices) ConnectedNodeIDs() []string { return []string{"server", "box"} }
func (autoReviewDevices) List() []devicestate.Summary {
	return []devicestate.Summary{
		{ID: "server", Name: "Server", Online: true, Reachable: true},
		{ID: "box", Name: "Box", Online: true, Reachable: true},
	}
}
func (d autoReviewDevices) Summary(id string) (devicestate.Summary, bool) {
	for _, s := range d.List() {
		if s.ID == id {
			return s, true
		}
	}
	return devicestate.Summary{}, false
}
func (autoReviewDevices) Shown(string) (devicestate.Shown, bool) { return devicestate.Shown{}, false }
func (d autoReviewDevices) Sessions(machine string) ([]proto.Session, bool) {
	d.hub.mu.Lock()
	defer d.hub.mu.Unlock()
	list, ok := d.hub.sessions[machine]
	return slices.Clone(list), ok
}
func (d autoReviewDevices) Session(machine, sid string) (proto.Session, bool) {
	d.hub.mu.Lock()
	defer d.hub.mu.Unlock()
	for _, s := range d.hub.sessions[machine] {
		if s.SessionID == sid {
			return s, true
		}
	}
	return proto.Session{}, false
}
func (autoReviewDevices) Notify(devicewire.NodeEvent)  {}
func (autoReviewDevices) SetKeep(map[string][]string)  {}
func (autoReviewDevices) SetAttention(link.Attention)  {}
func (autoReviewDevices) Watched(string, string) bool  { return false }
func (autoReviewDevices) ConnectedAt(string) time.Time { return time.Time{} }
func (autoReviewDevices) Follow(context.Context, string, string, bool) error {
	return nil
}
func (autoReviewDevices) MachineResources(string) (*proto.Machine, *proto.MetricSample, *bool) {
	return nil, nil, nil
}
func (autoReviewDevices) Usage() assistantwire.UsageSummary { return assistantwire.UsageSummary{} }
func (autoReviewDevices) CapacitySnapshot(context.Context) proto.CapacitySnapshot {
	return proto.CapacitySnapshot{}
}
func (autoReviewDevices) UsageAccounts(context.Context) []proto.UsageAccount { return nil }
func (autoReviewDevices) UsageGatewayAccounts() proto.GatewayAccounts        { return proto.GatewayAccounts{} }
func (autoReviewDevices) UsageGatewaySourceForURL(string) (string, bool)     { return "", false }
func (autoReviewDevices) GatewayRetryAt(string, string, time.Time) time.Time { return time.Time{} }
func (autoReviewDevices) LinkRang(context.Context, string, time.Duration) bool {
	return false
}
func (autoReviewDevices) HeldMessages(string, i18n.Lang) map[string][]proto.UndeliveredMessage {
	return nil
}
func (autoReviewDevices) HeldRetry(context.Context, string, string) (bool, error)  { return false, nil }
func (autoReviewDevices) HeldDelete(context.Context, string, string) (bool, error) { return false, nil }
func (autoReviewDevices) AgentTransfer(context.Context, devicestate.AgentTransfer) (devicestate.AgentTransferResult, error) {
	return devicestate.AgentTransferResult{}, nil
}
func (d autoReviewDevices) AppendSessions(dst []proto.Session, id string) ([]proto.Session, bool) {
	list, ok := d.Sessions(id)
	return append(dst, list...), ok
}
func (d autoReviewDevices) SessionsWhere(id string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	list, ok := d.Sessions(id)
	if !ok {
		return nil, false
	}
	var out []proto.Session
	for i := range list {
		if keep(&list[i]) {
			out = append(out, list[i])
		}
	}
	return out, true
}

const (
	arWorktree   = "/wt/app/fix-auth"
	arCopyDir    = "/wt/app/fix-auth-review"
	arRepoRoot   = "/code/app"
	arMainConv   = "main-conv"
	arWorkerSess = "worker-s1"
	arTodoID     = "todo_ar_1"
	arPlanID     = "plan_ar_1"
	arWhyMain    = "\u4efb\u52a1\u5728\u4ed3\u5e93\u7684\u4e3b\u5de5\u4f5c\u533a\uff0c\u65e0\u6cd5\u5f52\u5c5e\u672a\u63d0\u4ea4\u6539\u52a8"
)

type autoReviewStore struct {
	*backlogStore
	agents []db.TodoAgentRow
	plans  map[string]db.TaskPlanRow
}

func (s *autoReviewStore) ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.agents), nil
}

func (s *autoReviewStore) PutTodoSupervision(_ context.Context, row db.TodoSupervisionRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	row.AutoReview = slices.Clone(row.AutoReview)
	row.Reviews = slices.Clone(row.Reviews)
	for i := range s.supervision {
		if s.supervision[i].TodoID == row.TodoID {
			s.supervision[i] = row
			return nil
		}
	}
	s.supervision = append(s.supervision, row)
	return nil
}

func (s *autoReviewStore) TaskPlan(_ context.Context, id string) (*db.TaskPlanRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.plans[id]
	if !ok {
		return nil, db.ErrTaskPlanNotFound
	}
	cp := p
	cp.Tasks = slices.Clone(p.Tasks)
	return &cp, nil
}

func (s *autoReviewStore) persistedAutoReview(todoID string) (map[string]any, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, row := range s.supervision {
		if row.TodoID == todoID && len(row.AutoReview) > 0 && string(row.AutoReview) != "null" {
			var out map[string]any
			if err := json.Unmarshal(row.AutoReview, &out); err == nil {
				return out, true
			}
		}
	}
	return nil, false
}

func cloneJSONValue[T any](t *testing.T, v T) T {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("clone marshal: %v", err)
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("clone unmarshal: %v", err)
	}
	return out
}

func (s *autoReviewStore) clone(t *testing.T) *autoReviewStore {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	base := newBacklogStore(s.useLaterStore)
	base.nextLaterID = s.nextLaterID
	base.settleCalls = s.settleCalls
	for k, v := range s.settings {
		base.settings[k] = slices.Clone(v)
	}
	maps.Copy(base.revs, s.revs)
	base.todos = cloneJSONValue(t, s.todos)
	base.supervision = cloneJSONValue(t, s.supervision)
	base.laterItems = cloneJSONValue(t, s.laterItems)
	base.laterSends = cloneJSONValue(t, s.laterSends)
	plans := make(map[string]db.TaskPlanRow, len(s.plans))
	for k, p := range s.plans {
		cp := p
		cp.Tasks = slices.Clone(p.Tasks)
		plans[k] = cp
	}
	return &autoReviewStore{
		backlogStore: base,
		agents:       cloneJSONValue(t, s.agents),
		plans:        plans,
	}
}

type autoReviewHub struct {
	mu              sync.Mutex
	hello           assistant.Hello
	sessions        map[string][]proto.Session
	transcript      map[string][]proto.Item
	starts          []map[string]any
	sends           []recordedSend
	logs            []string
	startErr        error
	startModel      string
	snapshotEntered chan struct{}
	releaseSnapshot chan struct{}
	nextStartSeq    int
	closedSessions  map[string]bool
}

func (h *autoReviewHub) logf(format string, args ...any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.logs = append(h.logs, fmt.Sprintf(format, args...))
}

func (h *autoReviewHub) dumpLogs() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return strings.Join(h.logs, "\n")
}

func (h *autoReviewHub) Hello(context.Context) (assistant.Hello, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello, nil
}

func (h *autoReviewHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch call.Method {
	case assistant.DeviceDevicesList:
		return json.Marshal(map[string]any{
			"devices": []assistant.Device{
				{ID: "server", Name: "Server", Online: true, Reachable: true},
				{ID: "box", Name: "Box", Online: true, Reachable: true},
			},
			"complete": true,
		})
	case assistant.DeviceSessionsList:
		return json.Marshal(map[string]any{"sessions": slices.Clone(h.sessions[call.Device])})
	case assistant.DeviceSessionGet:
		var in struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(call.Params, &in)
		for _, sess := range h.sessions[call.Device] {
			if sess.SessionID == in.SessionID {
				return json.Marshal(map[string]any{"session": sess, "ok": true})
			}
		}
		return json.RawMessage(`{"ok":false}`), nil
	case assistant.DeviceSessionItems:
		var in struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(call.Params, &in)
		return json.Marshal(map[string]any{"items": slices.Clone(h.transcript[in.SessionID])})
	case "worktree.status":
		var in struct {
			Cwd string `json:"cwd"`
		}
		_ = json.Unmarshal(call.Params, &in)
		if strings.HasPrefix(in.Cwd, "/wt/app/") {
			return json.Marshal(proto.WorktreeStatus{Path: in.Cwd, Worktree: true, Root: arRepoRoot})
		}
		return json.Marshal(proto.WorktreeStatus{Path: in.Cwd})
	case "git.review":
		return json.Marshal(proto.GitReview{
			Root:  arWorktree,
			Scope: proto.ReviewBranch,
			Base:  proto.GitReviewBase{Short: "0a1b2c3", Subject: "init"},
			Files: []proto.GitReviewFile{{
				Path:   "auth.go",
				Status: "modified",
				Added:  2,
				Hunks:  []proto.GitHunk{{OldStart: 1, NewStart: 1, Lines: []string{"+return nil"}}},
			}},
		})
	case "worktree.snapshot":
		entered, release := h.snapshotEntered, h.releaseSnapshot
		if entered != nil || release != nil {
			h.snapshotEntered = nil
			h.mu.Unlock()
			if entered != nil {
				close(entered)
			}
			if release != nil {
				select {
				case <-release:
				case <-ctx.Done():
					h.mu.Lock()
					return nil, ctx.Err()
				}
			}
			h.mu.Lock()
		}
		return json.Marshal(proto.WorktreeSnapshot{Path: arCopyDir, Root: arWorktree, Head: "def456"})
	case "session.start":
		var params map[string]any
		_ = json.Unmarshal(call.Params, &params)
		h.starts = append(h.starts, params)
		if h.startErr != nil {
			return nil, h.startErr
		}
		h.nextStartSeq++
		sid := fmt.Sprintf("reviewer-s%d", h.nextStartSeq)
		launcher, _ := params["launcher"].(string)
		agent := "claude"
		if strings.HasPrefix(launcher, "codex") {
			agent = "codex"
		}
		model, _ := params["model"].(string)
		if h.startModel != "" {
			model = h.startModel
		}
		sess := proto.Session{
			SessionID: sid, MachineID: call.Device, Cwd: arCopyDir, Launcher: launcher, Agent: agent, Model: model, Status: proto.StatusIdle,
		}
		h.sessions[call.Device] = append(h.sessions[call.Device], sess)
		return json.Marshal(map[string]any{"session": sess})
	case "session.close", assistantwire.DeviceSessionStop:
		var in struct {
			SessionID string `json:"session_id"`
		}
		if json.Unmarshal(call.Params, &in) == nil && in.SessionID != "" {
			if h.closedSessions == nil {
				h.closedSessions = map[string]bool{}
			}
			h.closedSessions[in.SessionID] = true
		}
		return json.RawMessage(`{"ok":true}`), nil
	case "worktree.remove":
		return json.Marshal(proto.WorktreeRemoved{Removed: true})
	case assistantwire.DeviceChannelStart:
		var req assistantwire.ChannelStartRequest
		_ = json.Unmarshal(call.Params, &req)
		if req.ID == "" {
			return json.RawMessage(`{"epoch":"test-node"}`), nil
		}
		var in struct {
			SessionID string `json:"session_id"`
			OnceID    string `json:"once_id"`
			Text      string `json:"text"`
		}
		rawParams, _ := json.Marshal(req.Params)
		_ = json.Unmarshal(rawParams, &in)
		h.sends = append(h.sends, recordedSend{SessionID: in.SessionID, OnceID: in.OnceID, Text: in.Text})
		return json.Marshal(map[string]any{"session_id": in.SessionID})
	case assistant.DeviceSessionSend, assistantwire.DeviceSessionSendOnce, assistantwire.DeviceAssistantSend:
		var in struct {
			SessionID string `json:"session_id"`
			OnceID    string `json:"once_id"`
			Text      string `json:"text"`
		}
		_ = json.Unmarshal(call.Params, &in)
		h.sends = append(h.sends, recordedSend{SessionID: in.SessionID, OnceID: in.OnceID, Text: in.Text})
		return json.Marshal(map[string]any{"session_id": in.SessionID, "ok": true})
	case "launcher.models":
		return nil, errors.New("unsupported in test")
	default:
		return json.RawMessage(`{}`), nil
	}
}

func (*autoReviewHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (*autoReviewHub) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (*autoReviewHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}
func (*autoReviewHub) Broadcast(context.Context, assistant.Broadcast)           {}
func (*autoReviewHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}
func (*autoReviewHub) Tell(string, any) error                                   { return nil }
func (*autoReviewHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}

func (h *autoReviewHub) snapshotStarts() []map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.starts)
}

func (h *autoReviewHub) snapshotSends() []recordedSend {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.sends)
}

func newJudgeServer(t *testing.T) ai.Config {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"content":     []any{map[string]any{"type": "text", "text": `{"verdict":"done","reason":"Implementation finished"}`}},
			"stop_reason": "end_turn",
		})
	}))
	t.Cleanup(srv.Close)
	keyPath := filepath.Join(t.TempDir(), "judge.key")
	if err := os.WriteFile(keyPath, []byte("test-api-key-"+t.Name()), 0o600); err != nil {
		t.Fatal(err)
	}
	return ai.Config{BaseURL: srv.URL, APIKeyFile: keyPath, Model: "fake-judge"}
}

func newAutoReviewEnv(t *testing.T, worker proto.Session, reviewTier []models.TierCandidate, initialAR json.RawMessage) (*assistant.Service, *autoReviewStore, *autoReviewHub) {
	t.Helper()
	now := time.Now().UTC()
	base := newBacklogStore(false)
	base.seedSetting("assistant", map[string]any{
		"machine_id":            "server",
		"main":                  arMainConv,
		"main_machine_id":       "server",
		"auto_supervision_mode": "all",
	})
	base.seedSetting(models.ModelRecordKey(models.PurposeReviewCode), models.ModelRecord{
		Binding: assistantwire.ModelBinding{Provider: "launcher.claude", Model: "claude-opus-5-5"},
	})
	if len(reviewTier) > 0 {
		base.seedSetting(models.ModelProfilesKey, models.ModelProfiles{
			Revision: 1,
			Profiles: []models.ModelProfile{{
				ID:   "default",
				Name: "Default",
				Tiers: map[string]models.ModelTier{
					"review": {Candidates: reviewTier},
				},
			}},
		})
		base.seedSetting(models.ModelProfileStateKey, models.ModelProfileState{Active: "default"})
	}
	base.todos = []db.TodoRow{{
		ID: arTodoID, Title: "Fix auth token refresh", Notes: "Update refresh retry logic",
		Origin: arMainConv, PlanID: arPlanID, CreatedAt: now.Add(-time.Hour), UpdatedAt: now,
	}}
	supState := ""
	if len(initialAR) > 0 {
		supState = "pending_review"
	}
	base.supervision = []db.TodoSupervisionRow{{
		TodoID: arTodoID, Supervisor: arMainConv, State: supState, DoneWhen: []string{"Unit tests pass"},
		AutoReview: initialAR, UpdatedAt: now,
	}}
	tasksRaw, err := json.Marshal([]map[string]any{{
		"todo_id":            arTodoID,
		"title":              "Fix auth token refresh",
		"machine":            "box",
		"cwd":                arWorktree,
		"readonly":           false,
		"workspace":          assistantwire.TaskWorkspace{Mode: assistantwire.WorkspaceModeNew},
		"workspace_resolved": assistantwire.TaskWorkspaceResolved{Machine: "box", Path: arWorktree, Created: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	st := &autoReviewStore{
		backlogStore: base,
		agents: []db.TodoAgentRow{{
			TodoID: arTodoID, MachineID: "box", SessionID: worker.SessionID,
			Title: "Worker", Cwd: arWorktree, Agent: worker.Agent, LinkedAt: now.Add(-30 * time.Minute),
		}},
		plans: map[string]db.TaskPlanRow{
			arPlanID: {ID: arPlanID, Conversation: arMainConv, State: "started", Tasks: tasksRaw, CreatedAt: now.Add(-time.Hour), UpdatedAt: now},
		},
	}
	hub := &autoReviewHub{
		hello: assistant.Hello{
			Owner:     "owner",
			Locale:    "en",
			Assistant: assistantwire.Placement{MachineID: "server"},
			Models: assistantwire.HubModels{
				AI: newJudgeServer(t),
				Launchers: map[string][]assistantwire.ConfiguredLauncher{
					"box": {
						{Launcher: proto.Launcher{Name: "claude", Agent: "claude"}, AgentType: "claude"},
						{Launcher: proto.Launcher{Name: "codex", Agent: "codex"}, AgentType: "codex"},
					},
				},
			},
		},
		sessions: map[string][]proto.Session{
			"server": {{SessionID: arMainConv, MachineID: "server", Assistant: true, Status: proto.StatusIdle, UpdatedAt: now}},
			"box":    {worker},
		},
		transcript: map[string][]proto.Item{},
	}
	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Devices: autoReviewDevices{hub: hub},
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    hub.logf,
	})
	return svc, st, hub
}

func triggerDoneCheck(t *testing.T, svc *assistant.Service, todoID string) {
	t.Helper()
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/"+todoID+"/done-check", strings.NewReader(`{"apply":true}`))
	svc.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("POST done-check status = %d: %s", w.Code, w.Body.String())
	}
}

func callTodoGet(t *testing.T, svc *assistant.Service, todoID string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"name":       "todo_get",
		"session_id": arMainConv,
		"assistant":  true,
		"args":       map[string]any{"id": todoID},
	})
	if err != nil {
		t.Fatal(err)
	}
	reply, handled, err := svc.NodeRequest(t.Context(), "server", "mcp.call", raw)
	if err != nil || !handled {
		t.Fatalf("NodeRequest(todo_get): handled=%v err=%v", handled, err)
	}
	res, ok := reply.(proto.ToolResult)
	if !ok || res.IsError {
		t.Fatalf("todo_get failed: %+v", reply)
	}
	var parts []string
	for _, c := range res.Content {
		if c.Text != "" {
			parts = append(parts, c.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func waitAutoReview(t *testing.T, hub *autoReviewHub, what string, cond func() bool) {
	t.Helper()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		<-tick.C
	}
	t.Fatalf("timed out waiting for %s\nlogs:\n%s", what, hub.dumpLogs())
}

func flushQueuedReviewDigest(t *testing.T, st *autoReviewStore, hub *autoReviewHub, todoID string, seedReview bool) string {
	t.Helper()
	// Snapshot the store before entering the synctest bubble so svc2 never shares state with svc's real-clock timers.
	snap := st.clone(t)
	var got string
	synctest.Test(t, func(t *testing.T) {
		now := time.Now().UTC().Truncate(time.Microsecond)
		if seedReview {
			snap.mu.Lock()
			if len(snap.supervision) > 0 {
				snap.supervision[0].UpdatedAt = now
			}
			snap.mu.Unlock()
			seedKey := "review@" + now.Format(time.RFC3339Nano)
			snap.seedSetting(relaySettingKey, map[string]any{
				"supervise_pending": map[string]any{
					todoID + "|review": map[string]any{
						"Todo":   todoID,
						"Kind":   "review",
						"Key":    seedKey,
						"Detail": "Implementation finished",
						"At":     now,
					},
				},
			})
		} else if raw := snap.rawSetting(relaySettingKey); len(raw) > 0 {
			// Normalize real-clock At timestamps into the synctest bubble clock so scheduleDigestLocked fires promptly.
			var doc map[string]any
			if json.Unmarshal(raw, &doc) == nil {
				if pend, ok := doc["supervise_pending"].(map[string]any); ok {
					for _, entry := range pend {
						if m, ok := entry.(map[string]any); ok {
							m["At"] = now
						}
					}
					snap.seedSetting(relaySettingKey, doc)
				}
			}
		}
		digestHub := &autoReviewHub{
			hello:      assistant.Hello{Owner: "owner", Locale: "en", Assistant: assistantwire.Placement{MachineID: "server"}},
			sessions:   map[string][]proto.Session{},
			transcript: map[string][]proto.Item{},
		}
		hub.mu.Lock()
		for k, v := range hub.sessions {
			digestHub.sessions[k] = slices.Clone(v)
		}
		for k, v := range hub.transcript {
			digestHub.transcript[k] = slices.Clone(v)
		}
		hub.mu.Unlock()
		svc2 := assistant.New(assistant.Options{
			Hub:     digestHub,
			Devices: autoReviewDevices{hub: digestHub},
			Store:   func() assistant.Store { return snap },
			Modules: []modapi.Module{},
			Logf:    digestHub.logf,
		})
		// Trigger ensureTodosLoaded -> restoreSupervisePending and drain the gather timer.
		_ = callTodoGet(t, svc2, todoID)
		<-time.After(30 * time.Second)
		synctest.Wait()
		sends := digestHub.snapshotSends()
		if len(sends) == 0 {
			t.Fatalf("no supervisor digest delivered; relay=%s\nlogs:\n%s", snap.rawSetting(relaySettingKey), digestHub.dumpLogs())
		}
		got = sends[0].Text
	})
	return got
}

func TestAutoReviewSameModelHeterogeneousFallbackAndRuntimeFallback(t *testing.T) {
	t.Run("switches to active profile review tier candidate when worker matches primary", func(t *testing.T) {
		worker := proto.Session{
			SessionID: arWorkerSess, MachineID: "box", Cwd: arWorktree, WorkspaceCwd: arWorktree,
			RepoRoot: arRepoRoot, Worktree: arWorktree, Launcher: "claude", Agent: "claude",
			Model: "claude-opus-5-5", Status: proto.StatusDone, LastText: "Done, tests pass.",
			UpdatedAt: time.Now().UTC(),
		}
		svc, st, hub := newAutoReviewEnv(t, worker, []models.TierCandidate{
			{Launcher: "claude", Model: "claude-opus-5-5"},
			{Launcher: "codex", Model: "gpt-5", PermissionMode: "bypassPermissions"},
		}, nil)
		triggerDoneCheck(t, svc, arTodoID)
		waitAutoReview(t, hub, "heterogeneous reviewer start", func() bool {
			ar, ok := st.persistedAutoReview(arTodoID)
			return ok && ar["session_id"] != nil && ar["session_id"] != ""
		})
		starts := hub.snapshotStarts()
		if len(starts) != 1 {
			t.Fatalf("starts = %d, want 1", len(starts))
		}
		if starts[0]["launcher"] != "codex" || starts[0]["model"] != "gpt-5" || starts[0]["permission_mode"] != proto.ModePlan {
			t.Fatalf("expected heterogeneous codex/gpt-5 in strict plan mode, got %+v", starts[0])
		}
		ar, _ := st.persistedAutoReview(arTodoID)
		if ar["same_model_warning"] == true {
			t.Fatalf("expected same_model_warning=false after heterogeneous switch, got %+v", ar)
		}
		if ar["worker_launcher"] != "claude" || ar["worker_model"] != "claude-opus-5-5" {
			t.Fatalf("expected persisted worker identity, got %+v", ar)
		}
	})

	t.Run("detects worker runtime fallback where live Model differs from RequestedModel", func(t *testing.T) {
		reqSonnet := "claude-sonnet-4-6"
		worker := proto.Session{
			SessionID: arWorkerSess, MachineID: "box", Cwd: arWorktree, WorkspaceCwd: arWorktree,
			RepoRoot: arRepoRoot, Worktree: arWorktree, Launcher: "claude", Agent: "claude",
			Model: "passthrough/anthropic/claude-opus-5-5[1m]", RequestedModel: &reqSonnet,
			Status: proto.StatusDone, LastText: "Done, tests pass.", UpdatedAt: time.Now().UTC(),
		}
		svc, st, hub := newAutoReviewEnv(t, worker, []models.TierCandidate{
			{Launcher: "codex", Model: "gpt-5"},
		}, nil)
		triggerDoneCheck(t, svc, arTodoID)
		waitAutoReview(t, hub, "heterogeneous reviewer start after runtime fallback", func() bool {
			ar, ok := st.persistedAutoReview(arTodoID)
			return ok && ar["session_id"] != nil && ar["session_id"] != ""
		})
		starts := hub.snapshotStarts()
		if len(starts) != 1 || starts[0]["launcher"] != "codex" || starts[0]["model"] != "gpt-5" {
			t.Fatalf("expected switch to codex/gpt-5 using live runtime Model, got %+v", starts)
		}
	})

	t.Run("all-same-model persists same_model_warning and emits warnings in digest and todo_get", func(t *testing.T) {
		worker := proto.Session{
			SessionID: arWorkerSess, MachineID: "box", Cwd: arWorktree, WorkspaceCwd: arWorktree,
			RepoRoot: arRepoRoot, Worktree: arWorktree, Launcher: "claude", Agent: "claude",
			Model: "claude-opus-5-5", Status: proto.StatusDone, LastText: "Done, tests pass.",
			UpdatedAt: time.Now().UTC(),
		}
		svc, st, hub := newAutoReviewEnv(t, worker, nil, nil)
		triggerDoneCheck(t, svc, arTodoID)
		var reviewerSID string
		waitAutoReview(t, hub, "same-model reviewer start", func() bool {
			ar, ok := st.persistedAutoReview(arTodoID)
			sid, _ := ar["session_id"].(string)
			reviewerSID = sid
			return ok && sid != ""
		})
		ar, _ := st.persistedAutoReview(arTodoID)
		if ar["same_model_warning"] != true || ar["worker_model"] != "claude-opus-5-5" || ar["worker_launcher"] != "claude" {
			t.Fatalf("expected persisted same_model_warning=true and worker identity, got %+v", ar)
		}

		// Finish reviewer turn cleanly and inspect todo_get + supervisor digest.
		hub.mu.Lock()
		hub.transcript[reviewerSID] = []proto.Item{{Kind: proto.KindText, Role: "assistant", Text: "LGTM\n<review-findings count=\"0\" blocking=\"0\"/>"}}
		hub.mu.Unlock()
		svc.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: reviewerSID})
		waitAutoReview(t, hub, "clean same-model review terminal state and pending relay signal", func() bool {
			cur, ok := st.persistedAutoReview(arTodoID)
			return ok && cur["state"] == "clean" && bytes.Contains(st.rawSetting(relaySettingKey), []byte(arTodoID))
		})
		todoText := callTodoGet(t, svc, arTodoID)
		if !strings.Contains(todoText, "same_model_warning=true") || !strings.Contains(todoText, "claude (claude-opus-5-5)") {
			t.Fatalf("todo_get missing same_model_warning:\n%s", todoText)
		}
		digest := flushQueuedReviewDigest(t, st, hub, arTodoID, false)
		if !strings.Contains(digest, "WARNING: same-model self-review") || !strings.Contains(digest, "claude (claude-opus-5-5)") {
			t.Fatalf("supervisor digest missing same-model warning:\n%s", digest)
		}
	})

	t.Run("post-start started.Model runtime fallback updates model and same_model_warning", func(t *testing.T) {
		worker := proto.Session{
			SessionID: arWorkerSess, MachineID: "box", Cwd: arWorktree, WorkspaceCwd: arWorktree,
			RepoRoot: arRepoRoot, Worktree: arWorktree, Launcher: "claude", Agent: "claude",
			Model: "claude-opus-5-5", Status: proto.StatusDone, LastText: "Done, tests pass.",
			UpdatedAt: time.Now().UTC(),
		}
		svc, st, hub := newAutoReviewEnv(t, worker, nil, nil)
		st.seedSetting(models.ModelRecordKey(models.PurposeReviewCode), models.ModelRecord{
			Binding: assistantwire.ModelBinding{Provider: "launcher.claude", Model: "claude-sonnet-4-6"},
		})
		hub.mu.Lock()
		hub.startModel = "claude-opus-5-5"
		hub.mu.Unlock()
		triggerDoneCheck(t, svc, arTodoID)
		waitAutoReview(t, hub, "reviewer start with runtime fallback model", func() bool {
			ar, ok := st.persistedAutoReview(arTodoID)
			sid, _ := ar["session_id"].(string)
			return ok && sid != ""
		})
		ar, _ := st.persistedAutoReview(arTodoID)
		if ar["model"] != "claude-opus-5-5" || ar["same_model_warning"] != true {
			t.Fatalf("expected post-start model=claude-opus-5-5 and same_model_warning=true, got %+v", ar)
		}
	})

	t.Run("endAutoReview runtime fallback updates leader model and same_model_warning", func(t *testing.T) {
		for _, tc := range []struct {
			name           string
			workerLauncher string
			workerModel    string
			wantWarn       bool
		}{
			{"matching_worker", "claude", "claude-opus-5-5", true},
			{"heterogeneous_worker", "codex", "gpt-5", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				worker := proto.Session{
					SessionID: arWorkerSess, MachineID: "box", Cwd: arWorktree, WorkspaceCwd: arWorktree,
					RepoRoot: arRepoRoot, Worktree: arWorktree, Launcher: tc.workerLauncher, Agent: tc.workerLauncher,
					Model: tc.workerModel, Status: proto.StatusDone, LastText: "Done.", UpdatedAt: time.Now().UTC(),
				}
				svc, st, hub := newAutoReviewEnv(t, worker, nil, nil)
				st.seedSetting(models.ModelRecordKey(models.PurposeReviewCode), models.ModelRecord{
					Binding: assistantwire.ModelBinding{Provider: "launcher.claude", Model: "claude-sonnet-4-6"},
				})
				triggerDoneCheck(t, svc, arTodoID)
				var reviewerSID string
				waitAutoReview(t, hub, "leader reviewer start", func() bool {
					ar, ok := st.persistedAutoReview(arTodoID)
					sid, _ := ar["session_id"].(string)
					reviewerSID = sid
					return ok && sid != ""
				})
				hub.mu.Lock()
				for i := range hub.sessions["box"] {
					if hub.sessions["box"][i].SessionID == reviewerSID {
						hub.sessions["box"][i].Model = "claude-opus-5-5"
					}
				}
				hub.transcript[reviewerSID] = []proto.Item{{Kind: proto.KindText, Role: "assistant", Text: "LGTM\n<review-findings count=\"0\" blocking=\"0\"/>"}}
				hub.mu.Unlock()
				svc.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: reviewerSID})
				waitAutoReview(t, hub, "leader clean terminal state", func() bool {
					ar, ok := st.persistedAutoReview(arTodoID)
					return ok && ar["state"] == "clean"
				})
				ar, _ := st.persistedAutoReview(arTodoID)
				gotWarn := ar["same_model_warning"] == true
				if ar["model"] != "claude-opus-5-5" || gotWarn != tc.wantWarn {
					t.Fatalf("leader auto_review = %+v, want model=claude-opus-5-5 same_model_warning=%v", ar, tc.wantWarn)
				}
			})
		}
	})

	t.Run("singleflight follower persists metadata pre-start and recomputes same_model_warning on runtime fallback", func(t *testing.T) {
		worker := proto.Session{
			SessionID: arWorkerSess, MachineID: "box", Cwd: arWorktree, WorkspaceCwd: arWorktree,
			RepoRoot: arRepoRoot, Worktree: arWorktree, Launcher: "claude", Agent: "claude",
			Model: "claude-opus-5-5", Status: proto.StatusDone, LastText: "Done.", UpdatedAt: time.Now().UTC(),
		}
		svc, st, hub := newAutoReviewEnv(t, worker, nil, nil)
		st.seedSetting(models.ModelRecordKey(models.PurposeReviewCode), models.ModelRecord{
			Binding: assistantwire.ModelBinding{Provider: "launcher.claude", Model: "claude-sonnet-4-6"},
		})
		entered := make(chan struct{})
		release := make(chan struct{})
		defer func() {
			select {
			case <-release:
			default:
				close(release)
			}
		}()
		hub.mu.Lock()
		hub.snapshotEntered = entered
		hub.releaseSnapshot = release
		hub.mu.Unlock()

		// Start explicit session review (#1808) as the Singleflight leader and pause it inside worktree.snapshot.
		type httpResult struct {
			code int
			body string
		}
		leaderDone := make(chan httpResult, 1)
		go func() {
			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/box/"+arWorkerSess+"/review", strings.NewReader(`{}`))
			svc.ServeHTTP(w, req)
			leaderDone <- httpResult{code: w.Code, body: w.Body.String()}
		}()
		select {
		case <-entered:
		case res := <-leaderDone:
			t.Fatalf("session review leader returned before snapshot: status=%d body=%s\nlogs:\n%s", res.code, res.body, hub.dumpLogs())
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for session review leader worktree.snapshot\nlogs:\n%s", hub.dumpLogs())
		}

		// Trigger auto-review follower while leader is blocked before session.start; verify metadata persists pre-start.
		triggerDoneCheck(t, svc, arTodoID)
		waitAutoReview(t, hub, "follower pre-start persistence", func() bool {
			ar, ok := st.persistedAutoReview(arTodoID)
			return ok && ar["dedup_joined"] == true &&
				ar["worker_launcher"] == "claude" && ar["worker_model"] == "claude-opus-5-5" &&
				ar["launcher"] == "claude" && ar["model"] == "claude-sonnet-4-6"
		})
		if ar, _ := st.persistedAutoReview(arTodoID); ar["session_id"] != nil && ar["session_id"] != "" {
			t.Fatalf("expected follower session_id empty before leader starts, got %+v", ar)
		}

		close(release)
		select {
		case res := <-leaderDone:
			if res.code != http.StatusOK {
				t.Fatalf("session review leader status=%d body=%s", res.code, res.body)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for session review leader HTTP response\nlogs:\n%s", hub.dumpLogs())
		}
		var reviewerSID string
		waitAutoReview(t, hub, "follower joins started reviewer", func() bool {
			ar, ok := st.persistedAutoReview(arTodoID)
			sid, _ := ar["session_id"].(string)
			reviewerSID = sid
			return ok && sid != ""
		})
		if ar, _ := st.persistedAutoReview(arTodoID); ar["same_model_warning"] == true || ar["model"] != "claude-sonnet-4-6" {
			t.Fatalf("expected heterogeneous initial follower state before runtime fallback, got %+v", ar)
		}

		// Simulate mid-turn runtime fallback to claude-opus-5-5 before TurnEnded.
		hub.mu.Lock()
		for i := range hub.sessions["box"] {
			if hub.sessions["box"][i].SessionID == reviewerSID {
				hub.sessions["box"][i].Model = "claude-opus-5-5"
			}
		}
		hub.transcript[reviewerSID] = []proto.Item{{Kind: proto.KindText, Role: "assistant", Text: "LGTM\n<review-findings count=\"0\" blocking=\"0\"/>"}}
		hub.mu.Unlock()

		svc.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: reviewerSID})
		waitAutoReview(t, hub, "follower clean terminal state after runtime fallback", func() bool {
			ar, ok := st.persistedAutoReview(arTodoID)
			return ok && ar["state"] == "clean"
		})
		if len(hub.snapshotStarts()) != 1 {
			t.Fatalf("expected 1 deduplicated reviewer start, got %d", len(hub.snapshotStarts()))
		}
		ar, _ := st.persistedAutoReview(arTodoID)
		if ar["model"] != "claude-opus-5-5" || ar["same_model_warning"] != true || ar["dedup_joined"] != true || ar["worker_model"] != "claude-opus-5-5" {
			t.Fatalf("follower should record fallback model with same_model_warning=true: %+v", ar)
		}
	})

	t.Run("autoReviewTick finishing dedup follower before leader seals fallback model on flight", func(t *testing.T) {
		worker := proto.Session{
			SessionID: arWorkerSess, MachineID: "box", Cwd: arWorktree, WorkspaceCwd: arWorktree,
			RepoRoot: arRepoRoot, Worktree: arWorktree, Launcher: "claude", Agent: "claude",
			Model: "claude-opus-5-5", Status: proto.StatusDone, LastText: "Done.", UpdatedAt: time.Now().UTC(),
		}
		svc, st, hub := newAutoReviewEnv(t, worker, nil, nil)
		st.seedSetting(models.ModelRecordKey(models.PurposeReviewCode), models.ModelRecord{
			Binding: assistantwire.ModelBinding{Provider: "launcher.claude", Model: "claude-sonnet-4-6"},
		})
		entered := make(chan struct{})
		release := make(chan struct{})
		defer func() {
			select {
			case <-release:
			default:
				close(release)
			}
		}()
		hub.mu.Lock()
		hub.snapshotEntered = entered
		hub.releaseSnapshot = release
		hub.mu.Unlock()

		type httpResult struct {
			code int
			body string
		}
		leaderDone := make(chan httpResult, 1)
		go func() {
			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/box/"+arWorkerSess+"/review", strings.NewReader(`{}`))
			svc.ServeHTTP(w, req)
			leaderDone <- httpResult{code: w.Code, body: w.Body.String()}
		}()
		select {
		case <-entered:
		case res := <-leaderDone:
			t.Fatalf("session review leader returned before snapshot: status=%d body=%s", res.code, res.body)
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for leader worktree.snapshot\nlogs:\n%s", hub.dumpLogs())
		}
		triggerDoneCheck(t, svc, arTodoID)
		waitAutoReview(t, hub, "follower joins flight pre-start", func() bool {
			ar, ok := st.persistedAutoReview(arTodoID)
			return ok && ar["dedup_joined"] == true
		})
		close(release)
		select {
		case res := <-leaderDone:
			if res.code != http.StatusOK {
				t.Fatalf("session review leader status=%d body=%s", res.code, res.body)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for session review leader HTTP response\nlogs:\n%s", hub.dumpLogs())
		}
		var runID, reviewerSID string
		waitAutoReview(t, hub, "follower shares started reviewer", func() bool {
			ar, ok := st.persistedAutoReview(arTodoID)
			runID, _ = ar["id"].(string)
			reviewerSID, _ = ar["session_id"].(string)
			return ok && runID != "" && reviewerSID != ""
		})

		// Capture the shared *codereview.Flight before starting Run so we can inspect its sealed result after completion.
		coord := reflect.ValueOf(svc).Elem().FieldByName("autoRuns").FieldByName("coord")
		binding := coord.Elem().FieldByName("runFlights").MapIndex(reflect.ValueOf(runID))
		if !binding.IsValid() || binding.FieldByName("flight").IsNil() {
			t.Fatalf("missing bound flight for follower run %q", runID)
		}
		flight := binding.FieldByName("flight")

		// Simulate mid-turn fallback and completed reply without invoking TurnEnded; startup superviseWatch runs
		// autoReviewTick before sessionReviewTick, so the DedupJoined follower completes the flight first.
		hub.mu.Lock()
		for i := range hub.sessions["box"] {
			if hub.sessions["box"][i].SessionID == reviewerSID {
				hub.sessions["box"][i].Model = "claude-opus-5-5"
			}
		}
		hub.transcript[reviewerSID] = []proto.Item{{Kind: proto.KindText, Role: "assistant", Text: "LGTM\n<review-findings count=\"0\" blocking=\"0\"/>"}}
		hub.mu.Unlock()

		runCtx, cancelRun := context.WithCancel(t.Context())
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			svc.Run(runCtx)
		}()
		defer func() {
			cancelRun()
			<-stopped
		}()

		waitAutoReview(t, hub, "autoReviewTick finishes follower and closes reviewer", func() bool {
			ar, ok := st.persistedAutoReview(arTodoID)
			hub.mu.Lock()
			closed := hub.closedSessions[reviewerSID]
			hub.mu.Unlock()
			return ok && ar["state"] == "clean" && closed
		})
		cancelRun()
		<-stopped

		ar, _ := st.persistedAutoReview(arTodoID)
		if ar["model"] != "claude-opus-5-5" || ar["same_model_warning"] != true || ar["dedup_joined"] != true {
			t.Fatalf("follower auto_review = %+v, want model=claude-opus-5-5 same_model_warning=true dedup_joined=true", ar)
		}
		if !flight.Elem().FieldByName("doneOnce").Bool() {
			t.Fatal("expected shared flight to be completed")
		}
		if gotModel := flight.Elem().FieldByName("result").FieldByName("Model").String(); gotModel != "claude-opus-5-5" {
			t.Fatalf("shared flight result.Model = %q, want claude-opus-5-5", gotModel)
		}
	})
}

func TestAutoReviewFailedQualityGateWarningsE2E(t *testing.T) {
	cases := []struct {
		name    string
		errText string
		outcome assistantwire.AutoReviewOutcome
	}{
		{"timeout", codereview.WhyTimeout, assistantwire.AutoReviewOutcomeTimedOut},
		{"no_reviewer_err", codereview.WhyNoReviewerErr + "offline", assistantwire.AutoReviewOutcomeFailed},
		{"review_main", arWhyMain, assistantwire.AutoReviewOutcomeFailed},
		{"silent", codereview.WhySilent, assistantwire.AutoReviewOutcomeFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now().UTC()
			arRaw, err := json.Marshal(map[string]any{
				"id": "rv_fail_" + tc.name, "state": "failed", "work": now.Format(time.RFC3339Nano),
				"round": 0, "machine_id": "box", "cwd": arWorktree,
				"launcher": "codex", "model": "gpt-5",
				"started_at": now.Add(-time.Minute), "ended_at": now,
				"outcome": tc.outcome, "error": tc.errText,
			})
			if err != nil {
				t.Fatal(err)
			}
			worker := proto.Session{
				SessionID: arWorkerSess, MachineID: "box", Cwd: arWorktree, WorkspaceCwd: arWorktree,
				RepoRoot: arRepoRoot, Worktree: arWorktree, Launcher: "claude", Agent: "claude",
				Model: "claude-opus-5-5", Status: proto.StatusIdle, UpdatedAt: now,
			}
			svc, st, hub := newAutoReviewEnv(t, worker, nil, arRaw)
			todoText := callTodoGet(t, svc, arTodoID)
			if !strings.Contains(todoText, `warning="independent automatic review failed; do NOT treat as passed or self-merge"`) {
				t.Fatalf("todo_get missing failed-review warning:\n%s", todoText)
			}
			digest := flushQueuedReviewDigest(t, st, hub, arTodoID, true)
			for _, want := range []string{
				"\u6ca1\u8bc4\u5ba1\u6210\uff08" + tc.errText + "\uff09",
				"WARNING: independent automatic review did NOT complete; do NOT treat this as passed or self-merge.",
			} {
				if !strings.Contains(digest, want) {
					t.Fatalf("digest missing %q:\n%s", want, digest)
				}
			}
		})
	}
}
