package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	_ "github.com/nwverse/persona/server/internal/modules/all"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/secretkey"
)

type fleetAuditRecord struct {
	ix      proto.Interaction
	res     *proto.Resolution
	outcome string
}

type fleetTestStore struct {
	*durableBatchMemStore
	mu             sync.Mutex
	audits         []fleetAuditRecord
	insertErr      error
	watches        map[assistantwire.ExternalWatchID]assistantwire.ExternalWatch
	plans          map[string]db.TaskPlanRow
	feed           []db.FeedRow
	onBeforePut    func(key string)
	onBeforeInsert func()
}

func newFleetTestStore() *fleetTestStore {
	return &fleetTestStore{
		durableBatchMemStore: newDurableBatchMemStore(),
		watches:              map[assistantwire.ExternalWatchID]assistantwire.ExternalWatch{},
		plans:                map[string]db.TaskPlanRow{},
	}
}

func (st *fleetTestStore) PutSetting(ctx context.Context, key string, v any) error {
	st.mu.Lock()
	hook := st.onBeforePut
	st.onBeforePut = nil
	st.mu.Unlock()
	if hook != nil {
		hook(key)
	}
	return st.durableBatchMemStore.PutSetting(ctx, key, v)
}

func (st *fleetTestStore) InsertResolvedInteraction(_ context.Context, ix proto.Interaction, res *proto.Resolution) error {
	st.mu.Lock()
	hook := st.onBeforeInsert
	st.onBeforeInsert = nil
	st.mu.Unlock()
	if hook != nil {
		hook()
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.insertErr != nil {
		return st.insertErr
	}
	var cp *proto.Resolution
	if res != nil {
		v := *res
		cp = &v
	}
	st.audits = append(st.audits, fleetAuditRecord{ix: ix, res: cp, outcome: "attempted"})
	return nil
}

func (st *fleetTestStore) MarkResolvedInteractionOutcome(_ context.Context, id string, _ time.Time, outcome string, _ time.Time) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	for i := range st.audits {
		if st.audits[i].ix.ID == id {
			st.audits[i].outcome = outcome
		}
	}
	return nil
}

func (st *fleetTestStore) FinishInteraction(context.Context, string, string, *proto.Resolution) error {
	return nil
}

func (st *fleetTestStore) FinishInteractionOccurrence(context.Context, proto.Interaction, string, *proto.Resolution) (bool, bool, error) {
	return true, false, nil
}

func (st *fleetTestStore) InteractionOutcome(context.Context, string) (string, *proto.Resolution, error) {
	return "", nil, nil
}

func (st *fleetTestStore) Interactions(context.Context, string, string, int) ([]db.InteractionRecord, error) {
	return nil, nil
}

func (st *fleetTestStore) AllowAlways(context.Context, string, string, []string) error { return nil }
func (st *fleetTestStore) AlwaysAllowed(context.Context, string, []string) (bool, error) {
	return false, nil
}
func (st *fleetTestStore) MarkSeen(context.Context, string, string, time.Time) error { return nil }
func (st *fleetTestStore) SeenTimes(context.Context) (map[[2]string]time.Time, error) {
	return map[[2]string]time.Time{}, nil
}

func (st *fleetTestStore) lastAudit() (fleetAuditRecord, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.audits) == 0 {
		return fleetAuditRecord{}, false
	}
	return st.audits[len(st.audits)-1], true
}

func (st *fleetTestStore) auditCount() int {
	st.mu.Lock()
	defer st.mu.Unlock()
	return len(st.audits)
}

func (st *fleetTestStore) CreateExternalWatch(_ context.Context, id assistantwire.ExternalWatchID, in assistantwire.ExternalWatchInput, now time.Time) (assistantwire.ExternalWatch, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	w := assistantwire.ExternalWatch{
		ID:                 id,
		ExternalWatchInput: in,
		Status:             assistantwire.ExternalWatchActive,
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	st.watches[id] = w
	return w, nil
}

func (st *fleetTestStore) ExternalWatch(_ context.Context, id assistantwire.ExternalWatchID) (assistantwire.ExternalWatch, bool, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	w, ok := st.watches[id]
	return w, ok, nil
}

func (st *fleetTestStore) ListExternalWatches(_ context.Context, space string, status assistantwire.ExternalWatchStatus) ([]assistantwire.ExternalWatch, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	var out []assistantwire.ExternalWatch
	for _, w := range st.watches {
		if w.Space == space && (status == "" || w.Status == status) {
			out = append(out, w)
		}
	}
	return out, nil
}

func (st *fleetTestStore) ListAllExternalWatches(_ context.Context, status assistantwire.ExternalWatchStatus) ([]assistantwire.ExternalWatch, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	var out []assistantwire.ExternalWatch
	for _, w := range st.watches {
		if status == "" || w.Status == status {
			out = append(out, w)
		}
	}
	return out, nil
}

func (st *fleetTestStore) SetExternalWatchStatus(_ context.Context, id assistantwire.ExternalWatchID, status assistantwire.ExternalWatchStatus, now time.Time) (assistantwire.ExternalWatch, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	w, ok := st.watches[id]
	if !ok {
		return assistantwire.ExternalWatch{}, errors.New("watch not found")
	}
	w.Status = status
	w.UpdatedAt = now
	st.watches[id] = w
	return w, nil
}

func (st *fleetTestStore) DeleteExternalWatch(_ context.Context, id assistantwire.ExternalWatchID) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	delete(st.watches, id)
	return nil
}

func (st *fleetTestStore) CreateTaskPlan(_ context.Context, row db.TaskPlanRow) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	row.Tasks = slices.Clone(row.Tasks)
	st.plans[row.ID] = row
	return nil
}

func (st *fleetTestStore) TaskPlan(_ context.Context, id string) (*db.TaskPlanRow, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	row, ok := st.plans[id]
	if !ok {
		return nil, nil
	}
	cp := row
	cp.Tasks = slices.Clone(row.Tasks)
	return &cp, nil
}

func (st *fleetTestStore) TaskPlansByID(_ context.Context, ids []string) ([]db.TaskPlanRow, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	var out []db.TaskPlanRow
	for _, id := range ids {
		if row, ok := st.plans[id]; ok {
			cp := row
			cp.Tasks = slices.Clone(row.Tasks)
			out = append(out, cp)
		}
	}
	return out, nil
}

func (st *fleetTestStore) TaskPlans(_ context.Context, conv string) ([]db.TaskPlanRow, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	var out []db.TaskPlanRow
	for _, row := range st.plans {
		if conv == "" || row.Conversation == conv {
			cp := row
			cp.Tasks = slices.Clone(row.Tasks)
			out = append(out, cp)
		}
	}
	return out, nil
}

func (st *fleetTestStore) UpdateTaskPlan(_ context.Context, id, expectState, nextState string, tasks json.RawMessage, updatedAt time.Time) (bool, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	row, ok := st.plans[id]
	if !ok || (expectState != "" && row.State != expectState) {
		return false, nil
	}
	row.State = nextState
	row.Tasks = slices.Clone(tasks)
	row.UpdatedAt = updatedAt
	st.plans[id] = row
	return true, nil
}

func (st *fleetTestStore) AppendFeed(_ context.Context, row db.FeedRow) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.feed = append(st.feed, row)
	return nil
}

type fleetTestTrust struct {
	mu      sync.Mutex
	pending []string
	err     error
}

func (tr *fleetTestTrust) PendingMachineIDs(context.Context) ([]string, error) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.err != nil {
		return nil, tr.err
	}
	return slices.Clone(tr.pending), nil
}

type fleetTestAgentDirs struct {
	mu    sync.Mutex
	rules map[string][]proto.HiddenAgentDir
}

func (d *fleetTestAgentDirs) HiddenAgentDirs(_ context.Context, id string) ([]proto.HiddenAgentDir, string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.rules[id]), "/srv/dev", nil
}

func (d *fleetTestAgentDirs) EditHiddenAgentDirs(_ context.Context, id string, edit func([]proto.HiddenAgentDir) ([]proto.HiddenAgentDir, error)) ([]proto.HiddenAgentDir, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	next, err := edit(slices.Clone(d.rules[id]))
	if err != nil {
		return nil, err
	}
	d.rules[id] = next
	return slices.Clone(next), nil
}

type fleetTestHerdrSessions struct {
	mu      sync.Mutex
	blocked map[string][]string
}

func (h *fleetTestHerdrSessions) HerdrSessions(_ context.Context, id string) (proto.HerdrSessionsState, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return proto.HerdrSessionsState{Blocked: slices.Clone(h.blocked[id])}, nil
}

func (h *fleetTestHerdrSessions) EditBlockedHerdrSessions(_ context.Context, id string, edit func([]string) ([]string, error)) ([]string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	next, err := edit(slices.Clone(h.blocked[id]))
	if err != nil {
		return nil, err
	}
	h.blocked[id] = next
	return slices.Clone(next), nil
}

type fleetTestHub struct {
	*batchTestHub
	mu            sync.Mutex
	fleetAutonomy bool
	launchers     map[string][]proto.Launcher
	retired       []string
	started       []string
	items         map[string][]proto.Item // session.items answers: a patrol turn makes its caller unattended
	whole         map[string]bool         // machines whose lists their nodes sent whole on this connection (Shown)
}

func newFleetTestHub(fleetAutonomy bool, devices ...assistant.Device) *fleetTestHub {
	return &fleetTestHub{
		batchTestHub:  newBatchTestHub("en", false, devices...),
		fleetAutonomy: fleetAutonomy,
		launchers: map[string][]proto.Launcher{
			"server": {
				{Name: "claude", Agent: "claude", Model: "claude-sonnet-4-6", PermissionModes: proto.PermissionModeSetOf("default", "plan", "bypassPermissions")},
				{Name: "codex", Agent: "codex", Model: "gpt-5", PermissionModes: proto.PermissionModeSetOf("default", "plan", "bypassPermissions")},
				{Name: "metered", Agent: "claude", Model: "claude-sonnet-4-6", PermissionModes: proto.PermissionModeSetOf("default", "bypassPermissions")},
				{Name: "proxy", Agent: "claude", Model: "claude-sonnet-4-6", PermissionModes: proto.PermissionModeSetOf("default", "bypassPermissions")},
			},
			"box": {
				{Name: "claude", Agent: "claude", Model: "claude-sonnet-4-6", PermissionModes: proto.PermissionModeSetOf("default", "plan", "bypassPermissions")},
				{Name: "codex", Agent: "codex", Model: "gpt-5", PermissionModes: proto.PermissionModeSetOf("default", "plan", "bypassPermissions")},
			},
		},
	}
}

func (h *fleetTestHub) Hello(context.Context) (assistant.Hello, error) {
	h.mu.Lock()
	on := h.fleetAutonomy
	h.mu.Unlock()
	ids := make([]string, 0, len(h.devices))
	for _, d := range h.devices {
		ids = append(ids, d.ID)
	}
	return assistant.Hello{
		Owner:  "owner",
		Locale: "en",
		Assistant: assistant.Placement{
			MachineID:                     "server",
			Machines:                      ids,
			Launcher:                      "claude",
			AutoApproveReversibleSettings: h.autoApproveReversible,
			InternalFleetAutonomy:         on,
		},
	}, nil
}

func (h *fleetTestHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	switch call.Method {
	case "launchers.list":
		h.mu.Lock()
		ls := slices.Clone(h.launchers[call.Device])
		h.mu.Unlock()
		return json.Marshal(map[string]any{"launchers": ls})
	case assistant.DeviceSessionItems: // a test's own items first (a patrol turn), else a known session's owner turn
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(call.Params, &p)
		h.mu.Lock()
		items, own := h.items[p.SessionID]
		known := slices.ContainsFunc(h.sessions[call.Device], func(s proto.Session) bool { return s.SessionID == p.SessionID })
		h.mu.Unlock()
		if own {
			return json.Marshal(map[string]any{"items": slices.Clone(items)})
		}
		if !known {
			return json.RawMessage(`{"items":[]}`), nil
		}
		return json.RawMessage(`{"items":[{"role":"user","kind":"text","text":"Run the tests"}]}`), nil
	case "session.retire", "session.retire_guarded":
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(call.Params, &p)
		h.mu.Lock()
		h.retired = append(h.retired, call.Device+":"+p.SessionID)
		h.mu.Unlock()
		return json.RawMessage(`{"closed":true}`), nil
	case "session.start":
		var p struct {
			Cwd string `json:"cwd"`
		}
		_ = json.Unmarshal(call.Params, &p)
		h.mu.Lock()
		h.started = append(h.started, call.Device+":"+p.Cwd)
		h.mu.Unlock()
		return json.RawMessage(`{"session_id":"agent_started_1"}`), nil
	default:
		return h.batchTestHub.DeviceCall(ctx, call)
	}
}

type fleetTestDevices struct {
	assistant.Devices
	hub *fleetTestHub
}

func (d *fleetTestDevices) Has(id string) bool {
	_, ok := d.Summary(id)
	return ok
}

func (d *fleetTestDevices) CallNode(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
	return d.hub.DeviceCall(ctx, assistant.DeviceCall{Device: id, Method: method, Params: params})
}

func (d *fleetTestDevices) Canonical(id string) string { return id }

func (d *fleetTestDevices) List() []devices.Summary {
	out := make([]devices.Summary, 0, len(d.hub.devices))
	for _, dev := range d.hub.devices {
		out = append(out, devices.Summary{ID: dev.ID, Name: dev.Name, Home: dev.Home, Online: dev.Online, Reachable: dev.Reachable})
	}
	return out
}

func (d *fleetTestDevices) ConnectedNodeIDs() []string {
	var ids []string
	for _, dev := range d.hub.devices {
		if dev.Online {
			ids = append(ids, dev.ID)
		}
	}
	return ids
}

func (d *fleetTestDevices) Summary(id string) (devices.Summary, bool) {
	for _, dev := range d.hub.devices {
		if dev.ID == id {
			return devices.Summary{ID: dev.ID, Name: dev.Name, Home: dev.Home, Online: dev.Online, Reachable: dev.Reachable}, true
		}
	}
	return devices.Summary{}, false
}

func (d *fleetTestDevices) Shown(id string) (devices.Shown, bool) {
	_, ok := d.Summary(id)
	d.hub.mu.Lock()
	defer d.hub.mu.Unlock()
	return devices.Shown{Listed: d.hub.whole[id]}, ok
}

func (d *fleetTestDevices) MachineResources(string) (*proto.Machine, *proto.MetricSample, *bool) {
	return nil, nil, nil
}

func (d *fleetTestDevices) Sessions(id string) ([]proto.Session, bool) {
	d.hub.mu.Lock()
	out := slices.Clone(d.hub.sessions[id])
	d.hub.mu.Unlock()
	return out, d.Has(id)
}

func (d *fleetTestDevices) AppendSessions(dst []proto.Session, id string) ([]proto.Session, bool) {
	d.hub.mu.Lock()
	out := append(dst, d.hub.sessions[id]...)
	d.hub.mu.Unlock()
	return out, d.Has(id)
}

func (d *fleetTestDevices) SessionsWhere(id string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	if !d.Has(id) {
		return nil, false
	}
	d.hub.mu.Lock()
	sessions := slices.Clone(d.hub.sessions[id])
	d.hub.mu.Unlock()
	var out []proto.Session
	for _, s := range sessions {
		cp := s
		if keep(&cp) {
			out = append(out, cp)
		}
	}
	return out, true
}

func (d *fleetTestDevices) Session(id, session string) (proto.Session, bool) {
	d.hub.mu.Lock()
	defer d.hub.mu.Unlock()
	for _, s := range d.hub.sessions[id] {
		if s.SessionID == session {
			return s, true
		}
	}
	return proto.Session{}, false
}

func (d *fleetTestDevices) ConnectedAt(string) time.Time { return time.Now().Add(-time.Minute) }
func (d *fleetTestDevices) Watched(string, string) bool  { return false }
func (d *fleetTestDevices) Usage() assistantwire.UsageSummary {
	return assistantwire.UsageSummary{}
}
func (d *fleetTestDevices) CapacitySnapshot(context.Context) proto.CapacitySnapshot {
	return proto.CapacitySnapshot{}
}
func (d *fleetTestDevices) UsageAccounts(context.Context) []proto.UsageAccount { return nil }
func (d *fleetTestDevices) UsageGatewayAccounts() proto.GatewayAccounts {
	return proto.GatewayAccounts{}
}
func (d *fleetTestDevices) UsageGatewaySourceForURL(string) (string, bool)     { return "", false }
func (d *fleetTestDevices) GatewayRetryAt(string, string, time.Time) time.Time { return time.Time{} }
func (d *fleetTestDevices) SetKeep(map[string][]string)                        {}
func (d *fleetTestDevices) Follow(context.Context, string, string, bool) error { return nil }
func (d *fleetTestDevices) LinkRang(context.Context, string, time.Duration) bool {
	return false
}
func (d *fleetTestDevices) HeldMessages(string, i18n.Lang) map[string][]proto.UndeliveredMessage {
	return nil
}

func newFleetHarness(t *testing.T, on bool) (*assistant.Service, *fleetTestHub, *fleetTestStore, *fleetTestTrust, *fleetTestAgentDirs, *fleetTestHerdrSessions) {
	t.Helper()
	devices := []assistant.Device{
		{ID: "server", Name: "Server", Home: "/srv/dev", Online: true, Reachable: true},
		{ID: "box", Name: "Box", Home: "/srv/dev", Online: true, Reachable: true},
		{ID: "pending", Name: "Pending", Home: "/srv/dev", Online: true, Reachable: true},
	}
	hub := newFleetTestHub(on, devices...)
	hub.sessions["server"] = []proto.Session{
		{SessionID: "main-1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/srv/dev/code"},
		{SessionID: "chat-1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/srv/dev/code"},
		{SessionID: "lead-1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/srv/dev/code"},
		{SessionID: "plan-only", MachineID: "server", Assistant: true, Status: proto.StatusIdle, PermissionMode: "plan", Cwd: "/srv/dev/code"},
		{SessionID: "default-only", MachineID: "server", Assistant: true, Status: proto.StatusIdle, PermissionMode: "default", Cwd: "/srv/dev/code"},
	}
	hub.sessions["box"] = []proto.Session{
		{SessionID: "idle-agent", MachineID: "box", Title: "Worker Idle", Status: proto.StatusIdle, Cwd: "/srv/dev/code/app", Launcher: "claude"},
		{SessionID: "busy-agent", MachineID: "box", Title: "Boxusy", Status: proto.StatusWorking, Cwd: "/srv/dev/code/app", Launcher: "claude"},
		{SessionID: "blocked-agent", MachineID: "box", Title: "Boxlocked", Status: proto.StatusBlocked, PendingInteractions: 1, Cwd: "/srv/dev/code/app", Launcher: "claude"},
	}
	hub.sessions["pending"] = []proto.Session{
		{SessionID: "pending-idle", MachineID: "pending", Title: "Pending Idle", Status: proto.StatusIdle, Cwd: "/srv/dev/code/app", Launcher: "claude"},
	}
	store := newFleetTestStore()
	trust := &fleetTestTrust{pending: []string{"pending"}}
	dirs := &fleetTestAgentDirs{rules: map[string][]proto.HiddenAgentDir{}}
	herdr := &fleetTestHerdrSessions{blocked: map[string][]string{}}
	// Seed main chat and a managed API launcher + Claude proxy launcher + model profiles.
	if err := store.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id": "server",
		"main":       "main-1",
		"leaders":    []string{"lead-1"},
	}); err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(t.TempDir(), "secret.key")
	sealedKey, err := secretkey.New(keyPath).Seal("test-fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PutSetting(t.Context(), "launchers.managed", []map[string]any{
		{"name": "metered", "kind": "api", "api": "chat", "base_url": "https://api.example.com/v1", "model": "gpt-5", "key_sealed": sealedKey},
		{"name": "proxy", "kind": "launcher", "api": "messages", "base_url": "https://api.anthropic.com", "model": "claude-sonnet-4-6", "key_sealed": sealedKey},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutSetting(t.Context(), models.ModelProfilesKey, map[string]any{
		"revision": 1,
		"profiles": []map[string]any{{
			"id":   "work",
			"name": "Work",
			"purposes": map[string]any{
				"assistant": map[string]any{"provider": "launcher.claude"},
			},
			"tiers": map[string]any{
				"std": map[string]any{
					"launcher": "claude",
					"model":    "claude-sonnet-4-6",
					"candidates": []map[string]any{
						{"launcher": "claude", "model": "claude-sonnet-4-6"},
						{"launcher": "codex", "model": "gpt-5"},
					},
				},
			},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutSetting(t.Context(), models.ModelProfileStateKey, map[string]any{
		"active": "work",
	}); err != nil {
		t.Fatal(err)
	}
	var logMu sync.Mutex
	logDone := false
	t.Cleanup(func() {
		logMu.Lock()
		logDone = true
		logMu.Unlock()
	})
	s := assistant.New(assistant.Options{
		Hub:           hub,
		Store:         func() assistant.Store { return store },
		Devices:       &fleetTestDevices{hub: hub},
		Trust:         trust,
		AgentDirs:     dirs,
		HerdrSessions: herdr,
		SecretKey:     keyPath,
		Logf: func(format string, args ...any) {
			logMu.Lock()
			defer logMu.Unlock()
			if !logDone {
				t.Logf(format, args...)
			}
		},
	})
	return s, hub, store, trust, dirs, herdr
}

func runToolWithCardDeny(t *testing.T, s *assistant.Service, hub *fleetTestHub, call assistant.ToolCall) (proto.ToolResult, proto.Interaction, bool) {
	t.Helper()
	return runToolWithCardDenyIn(t, t.Context(), s, hub, call)
}

// runToolWithCardDenyIn is runToolWithCardDeny in the turn parent stands for (one that read outside content, say).
func runToolWithCardDenyIn(t *testing.T, parent context.Context, s *assistant.Service, hub *fleetTestHub, call assistant.ToolCall) (proto.ToolResult, proto.Interaction, bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- s.Tool(ctx, call)
	}()
	select {
	case res := <-done:
		return res, proto.Interaction{}, false
	case card := <-hub.cards:
		no := false
		raw, _ := json.Marshal(proto.Resolution{Allow: &no})
		_, _ = s.Action(ctx, assistant.Action{Op: "answer", InteractionID: card.ID, Answer: raw})
		select {
		case res := <-done:
			return res, card, true
		case <-ctx.Done():
			t.Fatalf("tool %s did not return after denying card %s", call.Name, card.ID)
			return proto.ToolResult{}, card, true
		}
	case <-ctx.Done():
		t.Fatalf("tool %s timed out waiting for result or card", call.Name)
		return proto.ToolResult{}, proto.Interaction{}, false
	}
}

func toolText(r proto.ToolResult) string {
	var parts []string
	for _, c := range r.Content {
		parts = append(parts, c.Text)
	}
	return strings.Join(parts, "\n")
}

func seedGuidedOwner(t *testing.T, store interface {
	PutSetting(context.Context, string, any) error
}, session string) {
	t.Helper()
	if err := store.PutSetting(t.Context(), "assistant.origins", map[string]any{session: map[string]any{"machine_id": "server", "origin": "user", "by": "start", "at": time.Now().UTC()}}); err != nil {
		t.Fatal(err)
	}
}

func TestGuidedTier1WithoutFleetSwitch(t *testing.T) {
	s, hub, store, _, _, _ := newFleetHarness(t, false)
	seedGuidedOwner(t, store, "chat-1") // the user's own conversation: a trusted internal caller
	res, card, gotCard := runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{"action":"set","key":"assistant.notes","value":"Updated note"}`),
	})
	if res.IsError || gotCard || store.auditCount() != 1 {
		t.Fatalf("expected audited internal note, got %v %v", res, card)
	}
	// A non-chain idle agent close needs no switch either: audited, no card (TestArchiveCloseOutsideChainWithoutFleetSwitch).
	res, card, gotCard = runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      "agent_archive",
		MachineID: "server",
		SessionID: "chat-1",
		Arguments: json.RawMessage(`{"machine":"box","session_id":"idle-agent","close":true}`),
	})
	if res.IsError || gotCard || store.auditCount() != 2 {
		t.Fatalf("default-off non-chain agent_archive(close=true) should close with an audit record, got %v %v", res, card)
	}
	// Internal schedules are also eligible without the legacy switch.
	res, card, gotCard = runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      "schedule_routine",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{"title":"Status check","prompt":"Check status","cron":"*/30 * * * *","push":"asked"}`),
	})
	if res.IsError || gotCard || store.auditCount() != 3 {
		t.Fatalf("expected audited internal schedule, got %v %v", res, card)
	}
	// Watch source without explicit user request still requires card.
	_, card, gotCard = runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      "watch_source",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{"action":"create","title":"Repo alerts","external_ref":{"provider":"github","container":{"kind":"repository","id":"example/repo"}},"on_match":"notify"}`),
	})
	if !gotCard {
		t.Fatal("default-off watch_source create must require card")
	}
}

func TestFleetAutonomyModuleSettingBugFixAndRestore(t *testing.T) {
	if !slices.ContainsFunc(kernel.Builtin(), func(m modapi.Module) bool { return m.Info().ID == "task-workspace" }) {
		t.Skip("Task Workspace, whose setting this is, is outside this build")
	}
	s, hub, store, _, _, _ := newFleetHarness(t, true)
	const initialBriefing = `{"stalled_minutes":25,"silent_minutes":120,"orphan_minutes":10,"card_minutes":3,"max_rows":14}`
	if err := store.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id":     "server",
		"main":           "main-1",
		"leaders":        []string{"lead-1"},
		"briefing_waits": json.RawMessage(initialBriefing),
	}); err != nil {
		t.Fatal(err)
	}

	res, _, gotCard := runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{"action":"set","key":"` + modapi.OwnerWordsTriageEnabledKey + `","value":true}`),
	})
	if gotCard || res.IsError {
		t.Fatalf("expected audited cardless save for %s, gotCard=%v res=%+v", modapi.OwnerWordsTriageEnabledKey, gotCard, res)
	}

	var saved map[string]json.RawMessage
	if _, err := store.Setting(t.Context(), "assistant", &saved); err != nil {
		t.Fatal(err)
	}
	if string(saved["owner_words_triage_enabled"]) != "true" {
		t.Fatalf("owner_words_triage_enabled = %s, want true", saved["owner_words_triage_enabled"])
	}
	if string(saved["briefing_waits"]) != initialBriefing {
		t.Fatalf("modules.go regression: briefing_waits was overwritten! got %s, want %s", saved["briefing_waits"], initialBriefing)
	}

	audit, ok := store.lastAudit()
	if !ok || audit.outcome != "saved" {
		t.Fatalf("expected saved audit record, got ok=%v audit=%+v", ok, audit)
	}
	var auditInput struct {
		Switch  string `json:"switch"`
		Restore struct {
			Tool      string          `json:"tool"`
			Arguments json.RawMessage `json:"arguments"`
		} `json:"restore"`
	}
	if err := json.Unmarshal(audit.ix.ToolInput, &auditInput); err != nil {
		t.Fatalf("parse audit input: %v", err)
	}
	if auditInput.Switch != settings.InternalFleetAutonomyKey || auditInput.Restore.Tool != "persona_settings" {
		t.Fatalf("unexpected audit payload: %+v", auditInput)
	}
	// Replay exact recorded restore call.
	restoreRes, _, restoreCard := runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      auditInput.Restore.Tool,
		MachineID: "server",
		SessionID: "main-1",
		Arguments: auditInput.Restore.Arguments,
	})
	if restoreCard || restoreRes.IsError {
		t.Fatalf("restore failed: card=%v res=%+v", restoreCard, restoreRes)
	}
	saved = nil
	if _, err := store.Setting(t.Context(), "assistant", &saved); err != nil {
		t.Fatal(err)
	}
	if len(saved["owner_words_triage_enabled"]) != 0 {
		t.Fatalf("expected restored unset owner_words_triage_enabled, got %s", saved["owner_words_triage_enabled"])
	}
	if string(saved["briefing_waits"]) != initialBriefing {
		t.Fatalf("restore clobbered briefing_waits: got %s", saved["briefing_waits"])
	}
}

func TestFleetAutonomyModelProfileClearCaptureDeactivate(t *testing.T) {
	s, hub, store, _, _, _ := newFleetHarness(t, true)

	// 1. model_profile_clear is permanently hard-locked with DecisionIrreversible.
	_, card, gotCard := runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      "model_profile_clear",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{}`),
	})
	if !gotCard {
		t.Fatal("model_profile_clear must ALWAYS require owner approval even when internal_fleet_autonomy is true")
	}
	if card.DecisionClass != proto.DecisionIrreversible {
		t.Fatalf("model_profile_clear DecisionClass = %q, want %q", card.DecisionClass, proto.DecisionIrreversible)
	}

	// 2. model_profile_deactivate skips card with DecisionDirection and writes audit history.
	res, _, gotCard := runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      "model_profile_deactivate",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{}`),
	})
	if gotCard || res.IsError {
		t.Fatalf("model_profile_deactivate failed: card=%v res=%+v", gotCard, res)
	}
	audit, ok := store.lastAudit()
	if !ok || audit.outcome != "saved" || audit.ix.DecisionClass != proto.DecisionDirection {
		t.Fatalf("model_profile_deactivate audit = %+v", audit)
	}

	// 3. model_profile_capture skips card with DecisionDirection and writes audit history.
	if err := store.PutSetting(t.Context(), "model_config.assistant", map[string]any{
		"revision": 1,
		"binding":  map[string]any{"provider": "launcher.codex"},
	}); err != nil {
		t.Fatal(err)
	}
	res, _, gotCard = runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      "model_profile_capture",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{"id":"work"}`),
	})
	if gotCard || res.IsError {
		t.Fatalf("model_profile_capture failed: card=%v res=%+v", gotCard, res)
	}
	audit, ok = store.lastAudit()
	if !ok || audit.outcome != "saved" || audit.ix.DecisionClass != proto.DecisionDirection {
		t.Fatalf("model_profile_capture audit = %+v", audit)
	}
}

func TestModelTierEffortSettingRoundTrip(t *testing.T) {
	s, hub, store, _, _, _ := newFleetHarness(t, true)
	ctx := t.Context()
	if err := store.PutSetting(ctx, models.LaunchersManagedKey, []models.StoredLauncher{{ManagedLauncher: proto.ManagedLauncher{
		Name: "gateway", Kind: "launcher", Agent: "claude", Model: "example-no-thinking", BaseURL: "https://api.example.com",
		Models: []proto.ProviderModel{{ID: "example-no-thinking", NoEffort: true}},
	}}}); err != nil {
		t.Fatal(err)
	}
	profiles := models.ModelProfiles{Revision: 1, Profiles: []models.ModelProfile{
		{ID: "economy", Name: "Economy", Tiers: map[string]models.ModelTier{"core": {Launcher: "gateway", Model: "example-no-thinking"}}},
		{ID: "performance", Name: "Performance", Tiers: map[string]models.ModelTier{"core": {Launcher: "claude", Effort: "legacy-invalid"}}},
	}}
	if err := store.PutSetting(ctx, models.ModelProfilesKey, profiles); err != nil {
		t.Fatal(err)
	}
	if err := store.PutSetting(ctx, models.ModelProfileStateKey, models.ModelProfileState{Active: "economy"}); err != nil {
		t.Fatal(err)
	}
	call := assistant.ToolCall{MachineID: "server", SessionID: "main-1", Name: "persona_settings"}
	call.Arguments = json.RawMessage(`{"action":"set","key":"model_profiles.tiers","value":{"tier":"core","effort":"low","profiles":["economy"]}}`)
	if res, _, card := runToolWithCardDeny(t, s, hub, call); !res.IsError || card {
		t.Fatalf("unsupported effort reached approval: %+v", res)
	}
	call.Arguments = json.RawMessage(`{"action":"set","key":"model_profiles.tiers","value":{"tier":"core","effort":"none","profiles":["economy"]}}`)
	if res, _, card := runToolWithCardDeny(t, s, hub, call); res.IsError || card {
		t.Fatalf("persona_settings refused none: %+v", res)
	}
	var saved models.ModelProfiles
	if ok, err := store.Setting(ctx, models.ModelProfilesKey, &saved); err != nil || !ok {
		t.Fatalf("read saved profiles: found %v, error %v", ok, err)
	}
	if len(saved.Profiles) != 2 || saved.Profiles[0].ID != "economy" || saved.Profiles[0].Tiers["core"].Effort != "none" ||
		saved.Profiles[1].ID != "performance" || saved.Profiles[1].Tiers["core"].Effort != "legacy-invalid" {
		t.Fatalf("saved profiles = %+v", saved)
	}
	call.Arguments = json.RawMessage(`{"action":"get","key":"model_profiles.tiers"}`)
	if res := s.Tool(ctx, call); res.IsError || !strings.Contains(toolText(res), "example-no-thinking · none") {
		t.Fatalf("get omitted the saved effort: %+v", res)
	}
}

func TestFleetAutonomyPayloadGuardsEndToEnd(t *testing.T) {
	s, hub, store, _, _, _ := newFleetHarness(t, true)

	// 1. model_profiles.tiers: clean reorder/prune passes with audit + exact restore.
	res, _, gotCard := runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{"action":"set","key":"model_profiles.tiers","value":{"tier":"std","candidates":[{"launcher":"codex","model":"gpt-5"}],"description":"Cleaned"}}`),
	})
	if gotCard || res.IsError {
		t.Fatalf("clean model_profiles.tiers should auto-approve, gotCard=%v res=%+v", gotCard, res)
	}
	audit, ok := store.lastAudit()
	if !ok || audit.outcome != "saved" || audit.ix.DecisionClass != proto.DecisionDirection {
		t.Fatalf("clean tier audit = %+v", audit)
	}
	var auditInput struct {
		Restore struct {
			Tool      string          `json:"tool"`
			Arguments json.RawMessage `json:"arguments"`
		} `json:"restore"`
	}
	if err := json.Unmarshal(audit.ix.ToolInput, &auditInput); err != nil {
		t.Fatal(err)
	}
	restoreRes, _, restoreCard := runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      auditInput.Restore.Tool,
		MachineID: "server",
		SessionID: "main-1",
		Arguments: auditInput.Restore.Arguments,
	})
	if restoreCard || restoreRes.IsError {
		t.Fatalf("tier restore failed: card=%v res=%+v", restoreCard, restoreRes)
	}

	// 2. model_profiles.tiers: Kind=="api" provider is rejected before card, and Claude proxy API warning launcher stays DecisionMoney card.
	res, card, gotCard := runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{"action":"set","key":"model_profiles.tiers","value":{"tier":"std","launcher":"metered"}}`),
	})
	if !res.IsError && (!gotCard || card.DecisionClass != proto.DecisionMoney) {
		t.Fatalf("metered API tier edit must be refused or card with DecisionMoney, got err=%v card=%v class=%q", res.IsError, gotCard, card.DecisionClass)
	}

	// 3. model_profiles.tiers: adding Claude proxy API warning launcher stays DecisionMoney card.
	_, card, gotCard = runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{"action":"set","key":"model_profiles.tiers","value":{"tier":"std","launcher":"proxy"}}`),
	})
	if !gotCard || card.DecisionClass != proto.DecisionMoney {
		t.Fatalf("API warning tier edit must card with DecisionMoney, got card=%v class=%q", gotCard, card.DecisionClass)
	}

	// 4. model_profiles.tiers: permission_mode escalation to bypassPermissions stays DecisionInPerson card.
	_, card, gotCard = runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{"action":"set","key":"model_profiles.tiers","value":{"tier":"std","permission_mode":"bypassPermissions"}}`),
	})
	if !gotCard || card.DecisionClass != proto.DecisionInPerson {
		t.Fatalf("bypassPermissions tier escalation must card with DecisionInPerson, got card=%v class=%q", gotCard, card.DecisionClass)
	}

	// 5. model_profiles.bindings: clean subscription passes (+ exact restore); metered API stays DecisionMoney; bypass stays DecisionInPerson.
	res, _, gotCard = runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{"action":"set","key":"model_profiles.bindings","value":{"profile":"work","purposes":{"assistant":{"provider":"launcher.codex"}}}}`),
	})
	if gotCard || res.IsError {
		t.Fatalf("clean model_profiles.bindings should auto-approve, gotCard=%v res=%+v", gotCard, res)
	}
	audit, ok = store.lastAudit()
	if !ok || audit.outcome != "saved" || audit.ix.DecisionClass != proto.DecisionDirection {
		t.Fatalf("clean model_profiles.bindings audit = %+v", audit)
	}
	if err := json.Unmarshal(audit.ix.ToolInput, &auditInput); err != nil {
		t.Fatal(err)
	}
	restoreRes, _, restoreCard = runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      auditInput.Restore.Tool,
		MachineID: "server",
		SessionID: "main-1",
		Arguments: auditInput.Restore.Arguments,
	})
	if restoreCard || restoreRes.IsError {
		t.Fatalf("model_profiles.bindings restore failed: card=%v res=%+v", restoreCard, restoreRes)
	}
	_, card, gotCard = runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{"action":"set","key":"model_profiles.bindings","value":{"profile":"work","purposes":{"kb":{"provider":"launcher.metered"}}}}`),
	})
	if !gotCard || card.DecisionClass != proto.DecisionMoney {
		t.Fatalf("metered API profile binding must card with DecisionMoney, got card=%v class=%q", gotCard, card.DecisionClass)
	}
	_, card, gotCard = runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{"action":"set","key":"model_profiles.bindings","value":{"profile":"work","purposes":{"assistant":{"provider":"launcher.codex","permission_mode":"bypassPermissions"}}}}`),
	})
	if !gotCard || card.DecisionClass != proto.DecisionInPerson {
		t.Fatalf("bypass profile binding must card with DecisionInPerson, got card=%v class=%q", gotCard, card.DecisionClass)
	}

	// 5b. model_config.kb: metered API provider stays DecisionMoney card; subscription model_config.agent.delegate passes with audit.
	res, card, gotCard = runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{"action":"set","key":"model_config.kb","value":"launcher.metered"}`),
	})
	if !gotCard || card.DecisionClass != proto.DecisionMoney {
		t.Fatalf("metered API model_config.kb must card with DecisionMoney, got card=%v class=%q text=%s", gotCard, card.DecisionClass, toolText(res))
	}
	res, _, gotCard = runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{"action":"set","key":"model_config.agent.delegate","value":"launcher.codex"}`),
	})
	if gotCard || res.IsError {
		t.Fatalf("clean subscription model_config.agent.delegate should auto-approve, gotCard=%v res=%+v", gotCard, res)
	}

	// 6. assistant.launcher: subscription codex passes; API-warning proxy stays DecisionMoney card; Kind=="api" refused.
	res, _, gotCard = runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{"action":"set","key":"assistant.launcher","value":"codex"}`),
	})
	if gotCard || res.IsError {
		t.Fatalf("clean subscription assistant.launcher should auto-approve, gotCard=%v res=%+v", gotCard, res)
	}
	res, card, gotCard = runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{"action":"set","key":"assistant.launcher","value":"proxy"}`),
	})
	if !gotCard || card.DecisionClass != proto.DecisionMoney {
		t.Fatalf("API-warning assistant.launcher must card with DecisionMoney, got card=%v class=%q text=%s", gotCard, card.DecisionClass, toolText(res))
	}

	// 7. assistant.limit_fallbacks: subscription passes; adding proxy or metered stays DecisionMoney.
	res, _, gotCard = runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{"action":"set","key":"assistant.limit_fallbacks","value":["codex","claude"]}`),
	})
	if gotCard || res.IsError {
		t.Fatalf("clean subscription limit_fallbacks should auto-approve, gotCard=%v res=%+v", gotCard, res)
	}
	res, card, gotCard = runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{"action":"set","key":"assistant.limit_fallbacks","value":["codex","proxy"]}`),
	})
	if !gotCard || card.DecisionClass != proto.DecisionMoney {
		t.Fatalf("API-warning limit_fallbacks must card with DecisionMoney, got card=%v class=%q text=%s", gotCard, card.DecisionClass, toolText(res))
	}

	// 8. model_config.task.<orphan> null cleanup passes with audit.
	if err := store.PutSetting(t.Context(), "model_config.task.orphan_job", map[string]any{
		"revision": 1,
		"binding":  map[string]any{"provider": "launcher.claude"},
	}); err != nil {
		t.Fatal(err)
	}
	res, _, gotCard = runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{"action":"set","key":"model_config.task.orphan_job","value":null}`),
	})
	if gotCard || res.IsError {
		t.Fatalf("orphan task model cleanup should auto-approve, gotCard=%v res=%+v", gotCard, res)
	}
}

func TestFleetAutonomyAllowlistSettingsAuditAndConcurrency(t *testing.T) {
	s, hub, store, _, dirs, herdr := newFleetHarness(t, true)

	cases := []struct {
		action, key, value string
	}{
		{"set", "assistant.notes", `"Internal fleet notes"`},
		{"set", "assistant.machine_fallbacks", `["box"]`},
		{"set", "assistant.machine_fallback_minutes", `15`},
		{"set", "assistant.admission", `{"direction_cap":3}`},
		{"set", "assistant.todos_v2_auto_seen", `"subtasks"`},
		{"set", "assistant.todos_v2_digest_window_minutes", `60`},
		{"set", "assistant.tool_folding", `true`},
		{"set", "assistant.max_rework_rounds", `4`},
		{"add", "agents.hidden_dirs", `{"machine":"box","pattern":"~/scratch","action":"hide"}`},
		{"add", "agents.blocked_herdr_sessions", `{"machine":"box","session":"sample-session"}`},
	}
	for _, tc := range cases {
		res, _, gotCard := runToolWithCardDeny(t, s, hub, assistant.ToolCall{
			Name:      "persona_settings",
			MachineID: "server",
			SessionID: "main-1",
			Arguments: json.RawMessage(fmt.Sprintf(`{"action":%q,"key":%q,"value":%s}`, tc.action, tc.key, tc.value)),
		})
		if gotCard || res.IsError {
			t.Fatalf("%s %s failed: card=%v res=%+v", tc.action, tc.key, gotCard, res)
		}
		audit, ok := store.lastAudit()
		if !ok || audit.outcome != "saved" {
			t.Fatalf("%s %s missing saved audit: %+v", tc.action, tc.key, audit)
		}
	}
	if len(dirs.rules["box"]) != 1 || len(herdr.blocked["box"]) != 1 {
		t.Fatalf("expected hidden_dirs and blocked_herdr_sessions saved, got dirs=%+v herdr=%+v", dirs.rules, herdr.blocked)
	}

	// Pending target machine on agents.hidden_dirs must NOT skip card.
	_, _, gotCard := runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{"action":"add","key":"agents.hidden_dirs","value":{"machine":"pending","pattern":"~/scratch","action":"hide"}}`),
	})
	if !gotCard {
		t.Fatal("agents.hidden_dirs targeting pending machine must require approval card")
	}

	// Write-ahead history failure aborts with 0 mutation.
	store.mu.Lock()
	store.insertErr = errors.New("history disk full")
	store.mu.Unlock()
	res, _, gotCard := runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{"action":"set","key":"assistant.notes","value":"Must not persist"}`),
	})
	store.mu.Lock()
	store.insertErr = nil
	store.mu.Unlock()
	if gotCard || !res.IsError {
		t.Fatalf("failed write-ahead audit must error without card: gotCard=%v res=%+v", gotCard, res)
	}
	var saved map[string]any
	_, _ = store.Setting(t.Context(), "assistant", &saved)
	if saved["notes"] != "Internal fleet notes" {
		t.Fatalf("write-ahead failure mutated notes: %v", saved["notes"])
	}

	// Concurrent edit under lock records outcome="not_saved" and leaves concurrent value intact.
	store.mu.Lock()
	store.onBeforePut = func(string) {}
	store.mu.Unlock()
	// Inject a concurrent mutation right after InsertResolvedInteraction runs by using a wrapper hook:
	// First capture a clean value, then mutate assistant.notes during InsertResolvedInteraction via a fresh store hook.
	if err := store.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id": "server",
		"main":       "main-1",
		"leaders":    []string{"lead-1"},
		"notes":      "baseline",
	}); err != nil {
		t.Fatal(err)
	}
	// Seed cache with baseline via get, then simulate concurrent DB update before auto-save executes.
	_ = s.Tool(t.Context(), assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{"action":"get","key":"assistant.notes"}`),
	})
	store.mu.Lock()
	store.onBeforeInsert = func() {
		_ = store.durableBatchMemStore.PutSetting(t.Context(), "assistant", map[string]any{
			"machine_id": "server",
			"main":       "main-1",
			"leaders":    []string{"lead-1"},
			"notes":      "concurrent-other-writer",
		})
	}
	store.mu.Unlock()
	staleRes, _, staleCard := runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{"action":"set","key":"assistant.notes","value":"my-new-value"}`),
	})
	if staleCard || !staleRes.IsError {
		t.Fatalf("concurrent edit must fail stale without card: card=%v res=%+v", staleCard, staleRes)
	}
	staleAudit, ok := store.lastAudit()
	if !ok || staleAudit.outcome != "not_saved" {
		t.Fatalf("expected concurrent stale edit audit outcome=not_saved, got %+v", staleAudit)
	}

	// Pending caller machine fails closed (must raise card).
	_, _, gotCard = runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "pending",
		SessionID: "pending-idle",
		Arguments: json.RawMessage(`{"action":"set","key":"assistant.notes","value":"From pending caller"}`),
	})
	if !gotCard {
		t.Fatal("pending caller machine must fail closed and require approval card")
	}
}

func TestFleetAutonomyPermanentHardLocks(t *testing.T) {
	locked := []struct {
		action, key, value string
	}{
		{"set", "assistant.outbound_identity", `{"name":"Example"}`},
		{"set", "assistant.outbound_privacy", `"strict"`},
		{"set", "assistant.outbound_voice_gate", `"strict"`},
		{"set", "assistant.chat_reply_relay", `true`},
		{"set", "assistant.claude_interactive", `true`},
		{"set", "assistant.meeting_transcription_default", `"cloud"`},
		{"set", "assistant.recording_audio_days", `30`},
		{"set", "assistant.minutes_days", `30`},
		{"set", "modules", `{"id":"briefing","enabled":false}`},
		{"set", "assistant.standing_authorizations", `{"rules":[{"id":"r1","scope":"internal","summary":"test"}]}`},
		{"set", "assistant.rulebooks", `{"enabled":true}`},
		{"add", "tasks.trust", `{"machine":"box","dir":"/srv/dev/code/app","access":"edit"}`},
		{"set", "assistant.readonly_mode", `"off"`},
		{"set", "assistant.tool_folding_sensitive", `"fold"`},
		{"set", "assistant.start_requested_tasks", `false`},
		{"set", "assistant.agent_card_supervision", `"all"`},
		{"set", "assistant.agent_cards_to_owner", `true`},
		{"set", "assistant.question_timeout_minutes", `10`},
		// From the default tier the only change left is autonomous, which a tool may never make; a model_led write is
		// now guided, so here it would change nothing.
		{"set", "assistant.orchestration_policy", `"autonomous"`},
		{"set", "assistant.autopull_idle_directions", `true`},
		{"set", "assistant.autopull_replenish_idle_directions", `true`},
	}
	for _, tc := range locked {
		t.Run(tc.key, func(t *testing.T) {
			s, hub, _, _, _, _ := newFleetHarness(t, true)
			res, _, gotCard := runToolWithCardDeny(t, s, hub, assistant.ToolCall{
				Name:      "persona_settings",
				MachineID: "server",
				SessionID: "main-1",
				Arguments: json.RawMessage(fmt.Sprintf(`{"action":%q,"key":%q,"value":%s}`, tc.action, tc.key, tc.value)),
			})
			if !gotCard && !res.IsError {
				t.Fatalf("HARD-LOCK BREACH: %s auto-approved without card! text=%s", tc.key, toolText(res))
			}
		})
	}
}

func TestFleetAutonomyTaskPlanPillarB(t *testing.T) {
	s, hub, store, trust, _, _ := newFleetHarness(t, true)
	seedGuidedOwner(t, store, "chat-1")

	// 1. Ordinary non-supervisor conversation dispatches writable task on confirmed box (not in tasks.trust).
	res := s.Tool(t.Context(), assistant.ToolCall{
		Name:      "task_plan",
		MachineID: "server",
		SessionID: "chat-1",
		Arguments: json.RawMessage(`{"tasks":[{"title":"Run unit tests","role":"worker","prompt":"Run go test","done_when":["go test passes"],"machine":"box","cwd":"/srv/dev/code/app"}]}`),
	})
	text := toolText(res)
	if res.IsError || !strings.Contains(text, cardpolicy.FleetAutonomyPlanReason) {
		t.Fatalf("expected fleet autonomy auto-start with reason %q, got err=%v text=%s", cardpolicy.FleetAutonomyPlanReason, res.IsError, text)
	}

	// 2. Sensitive/root directories must NOT auto-start.
	for _, badDir := range []string{"/", "/srv/dev/.ssh", "/srv/dev/.persona", "/srv/dev/.lark-cli", "/srv/dev/.config"} {
		res := s.Tool(t.Context(), assistant.ToolCall{
			Name:      "task_plan",
			MachineID: "server",
			SessionID: "chat-1",
			Arguments: json.RawMessage(fmt.Sprintf(`{"tasks":[{"title":"Bad dir","role":"worker","prompt":"Inspect","done_when":["checked"],"machine":"box","cwd":%q}]}`, badDir)),
		})
		if strings.Contains(toolText(res), cardpolicy.FleetAutonomyPlanReason) {
			t.Fatalf("blocked directory %q must NOT auto-start via fleet autonomy: %s", badDir, toolText(res))
		}
	}

	// 3. Pending target machine must NOT auto-start.
	res = s.Tool(t.Context(), assistant.ToolCall{
		Name:      "task_plan",
		MachineID: "server",
		SessionID: "chat-1",
		Arguments: json.RawMessage(`{"tasks":[{"title":"Pending host","role":"worker","prompt":"Run","done_when":["ok"],"machine":"pending","cwd":"/srv/dev/code/app"}]}`),
	})
	if strings.Contains(toolText(res), cardpolicy.FleetAutonomyPlanReason) {
		t.Fatalf("pending machine must NOT auto-start: %s", toolText(res))
	}

	// 4. Capability ceiling: plan-only caller cannot auto-start writable task.
	res = s.Tool(t.Context(), assistant.ToolCall{
		Name:      "task_plan",
		MachineID: "server",
		SessionID: "plan-only",
		Arguments: json.RawMessage(`{"tasks":[{"title":"Writable from plan","role":"worker","prompt":"Edit","done_when":["ok"],"machine":"box","cwd":"/srv/dev/code/app"}]}`),
	})
	if strings.Contains(toolText(res), cardpolicy.FleetAutonomyPlanReason) {
		t.Fatalf("plan-only caller must NOT auto-start writable task: %s", toolText(res))
	}

	// 5. Capability ceiling: default caller cannot auto-start bypassPermissions task.
	res = s.Tool(t.Context(), assistant.ToolCall{
		Name:      "task_plan",
		MachineID: "server",
		SessionID: "default-only",
		Arguments: json.RawMessage(`{"tasks":[{"title":"Bypass from default","role":"worker","prompt":"Edit","done_when":["ok"],"machine":"box","cwd":"/srv/dev/code/app","permission":"bypassPermissions"}]}`),
	})
	if strings.Contains(toolText(res), cardpolicy.FleetAutonomyPlanReason) {
		t.Fatalf("default caller must NOT auto-start bypassPermissions task: %s", toolText(res))
	}

	// 6. owner_step must still hold for owner confirmation.
	res = s.Tool(t.Context(), assistant.ToolCall{
		Name:      "task_plan",
		MachineID: "server",
		SessionID: "chat-1",
		Arguments: json.RawMessage(`{"tasks":[{"title":"Needs human","role":"worker","prompt":"Check","done_when":["ok"],"machine":"box","cwd":"/srv/dev/code/app","owner_step":"Approve external release"}]}`),
	})
	if strings.Contains(toolText(res), cardpolicy.FleetAutonomyPlanReason) {
		t.Fatalf("owner_step task must NOT auto-start: %s", toolText(res))
	}

	// 7. Unknown trust error fails closed.
	trust.mu.Lock()
	trust.err = errors.New("db unavailable")
	trust.mu.Unlock()
	s2 := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return newFleetTestStore() }, Devices: &fleetTestDevices{hub: hub}, Trust: trust, Logf: t.Logf})
	res = s2.Tool(t.Context(), assistant.ToolCall{
		Name:      "task_plan",
		MachineID: "server",
		SessionID: "chat-1",
		Arguments: json.RawMessage(`{"tasks":[{"title":"Unknown trust","role":"worker","prompt":"Run","done_when":["ok"],"machine":"box","cwd":"/srv/dev/code/app"}]}`),
	})
	if strings.Contains(toolText(res), cardpolicy.FleetAutonomyPlanReason) {
		t.Fatalf("errTrustUnknown must fail closed: %s", toolText(res))
	}
}

func TestFleetAutonomyAgentArchiveClosePillarC(t *testing.T) {
	s, hub, store, _, _, _ := newFleetHarness(t, true)
	seedGuidedOwner(t, store, "chat-1") // the user's own conversation: a trusted internal caller

	// 1. Non-chain idle close on confirmed box succeeds without card and records interactions/history.
	res, _, gotCard := runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      "agent_archive",
		MachineID: "server",
		SessionID: "chat-1",
		Arguments: json.RawMessage(`{"machine":"box","session_id":"idle-agent","close":true}`),
	})
	if gotCard || res.IsError {
		t.Fatalf("expected audited cardless idle close, gotCard=%v res=%+v", gotCard, res)
	}
	audit, ok := store.lastAudit()
	if !ok || audit.outcome != "saved" || audit.ix.ToolName != "agent_archive" {
		t.Fatalf("idle close audit = %+v", audit)
	}
	if !strings.Contains(string(audit.ix.ToolInput), `"agent_unarchive"`) {
		t.Fatalf("expected agent_unarchive restore in audit: %s", audit.ix.ToolInput)
	}
	hub.mu.Lock()
	retired := slices.Clone(hub.retired)
	hub.mu.Unlock()
	if !slices.Contains(retired, "box:idle-agent") {
		t.Fatalf("expected session.retire on box:idle-agent, got %v", retired)
	}

	// 2. Busy agent is still refused.
	res, _, gotCard = runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      "agent_archive",
		MachineID: "server",
		SessionID: "chat-1",
		Arguments: json.RawMessage(`{"machine":"box","session_id":"busy-agent","close":true}`),
	})
	if gotCard || !res.IsError {
		t.Fatalf("busy agent close must be refused without card: card=%v res=%+v", gotCard, res)
	}

	// 3. force=true stays gated by phone approval card for non-chain callers.
	_, _, gotCard = runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      "agent_archive",
		MachineID: "server",
		SessionID: "chat-1",
		Arguments: json.RawMessage(`{"machine":"box","session_id":"blocked-agent","close":true,"force":true}`),
	})
	if !gotCard {
		t.Fatal("non-chain agent_archive(force=true) must still require approval card")
	}

	// 4. Pending target machine stays gated by phone approval card.
	_, _, gotCard = runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      "agent_archive",
		MachineID: "server",
		SessionID: "chat-1",
		Arguments: json.RawMessage(`{"machine":"pending","session_id":"pending-idle","close":true}`),
	})
	if !gotCard {
		t.Fatal("idle close on pending machine must still require approval card")
	}
}

// With assistant.internal_fleet_autonomy off, the user's own conversation (a trusted internal caller) archives and
// closes an idle Agent outside its custody chain without a card, after an undoable history record. The callers and
// Agents the phone still asks about keep their card (or are refused before one): a scheduled turn, a turn that read
// outside content, a guest, an Inbox conversation, a computer still waiting to be confirmed, an Agent in a Space. A
// busy Agent stays refused and force keeps its card.
func TestArchiveCloseOutsideChainWithoutFleetSwitch(t *testing.T) {
	s, hub, store, _, _, _ := newFleetHarness(t, false)
	hub.sessions["server"] = append(hub.sessions["server"],
		proto.Session{SessionID: "patrol-1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/srv/dev/code"},
		proto.Session{SessionID: "guest-1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/srv/dev/code"},
		proto.Session{SessionID: "inbox-1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/srv/dev/code"},
		proto.Session{SessionID: "space-conv", MachineID: "server", Assistant: true, Space: "qa", Status: proto.StatusIdle, Cwd: "/srv/dev/code"},
	)
	hub.sessions["box"] = append(hub.sessions["box"], proto.Session{SessionID: "space-agent", MachineID: "box", Title: "Space Idle",
		Space: "qa", Status: proto.StatusIdle, Cwd: "/srv/dev/code/app", Launcher: "claude"})
	hub.items = map[string][]proto.Item{"patrol-1": {{Role: "user", Kind: proto.KindText, Text: "Check the fleet",
		Source: &proto.MessageSource{Kind: proto.SourcePatrol}}}}
	if err := store.PutSetting(t.Context(), "assistant.guests", map[string]any{
		"guest-1": map[string]any{"machine_id": "server", "tools": []string{"agent_archive"}, "kind": "bot_group"},
	}); err != nil {
		t.Fatal(err)
	}
	origins := map[string]any{"inbox-1": map[string]any{"machine_id": "server", "origin": assistant.OriginInbox, "by": "start", "at": time.Now().UTC()}}
	for _, owner := range []string{"chat-1", "patrol-1", "space-conv"} { // opened by the user: only the turn or the Space differs
		origins[owner] = map[string]any{"machine_id": "server", "origin": "user", "by": "start", "at": time.Now().UTC()}
	}
	if err := store.PutSetting(t.Context(), "assistant.origins", origins); err != nil {
		t.Fatal(err)
	}
	closeIn := func(turn context.Context, caller, machine, target string, extra string) (proto.ToolResult, bool) {
		res, _, gotCard := runToolWithCardDenyIn(t, turn, s, hub, assistant.ToolCall{Name: "agent_archive", MachineID: "server", SessionID: caller,
			Arguments: json.RawMessage(`{"machine":"` + machine + `","session_id":"` + target + `","close":true` + extra + `}`)})
		return res, gotCard
	}
	closeCall := func(caller, machine, target string, extra string) (proto.ToolResult, bool) {
		return closeIn(t.Context(), caller, machine, target, extra)
	}
	retired := func() []string {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return slices.Clone(hub.retired)
	}

	// The phone still asks: a turn that read outside content (instructions in it may not speak for the user), a
	// scheduled turn's caller, a computer still pending, a Space conversation's own Agent.
	if res, gotCard := closeIn(autonomy.WithExternalDataTurnContext(t.Context()), "chat-1", "box", "idle-agent", ""); !gotCard ||
		!strings.Contains(toolText(res), "nothing changed") {
		t.Fatalf("a turn that read outside content: want the phone card (declined, nothing changed), got card=%v res=%s", gotCard, toolText(res))
	}
	for _, tc := range []struct{ name, caller, machine, target string }{
		{"scheduled turn", "patrol-1", "box", "idle-agent"},
		{"pending computer", "chat-1", "pending", "pending-idle"},
		{"agent in a Space", "space-conv", "box", "space-agent"},
	} {
		if res, gotCard := closeCall(tc.caller, tc.machine, tc.target, ""); !gotCard || !strings.Contains(toolText(res), "nothing changed") {
			t.Fatalf("%s: want the phone card (declined, nothing changed), got card=%v res=%s", tc.name, gotCard, toolText(res))
		}
	}
	// A guest or an Inbox conversation never closes it: refused before any card, or asked.
	for _, caller := range []string{"guest-1", "inbox-1"} {
		if res, gotCard := closeCall(caller, "box", "idle-agent", ""); !gotCard && !res.IsError {
			t.Fatalf("%s closed an Agent outside its custody chain with no card: %s", caller, toolText(res))
		}
	}
	// Outside the Space, its Agent is not even found.
	if res, gotCard := closeCall("chat-1", "box", "space-agent", ""); gotCard || !res.IsError {
		t.Fatalf("an Agent in a Space must stay out of reach for a caller outside it: card=%v res=%s", gotCard, toolText(res))
	}
	// Busy stays refused without a card; force keeps its card.
	if res, gotCard := closeCall("chat-1", "box", "busy-agent", ""); gotCard || !res.IsError {
		t.Fatalf("busy agent close must be refused without card: card=%v res=%s", gotCard, toolText(res))
	}
	if _, gotCard := closeCall("chat-1", "box", "blocked-agent", `,"force":true`); !gotCard {
		t.Fatal("non-chain agent_archive(force=true) must still require the card")
	}
	if got := retired(); len(got) != 0 || store.auditCount() != 0 {
		t.Fatalf("nothing above may close or record a cardless close: retired %v, %d audit records", got, store.auditCount())
	}

	// The user's own conversation closes the idle Agent outside its chain: no card, an undoable record first.
	res, gotCard := closeCall("chat-1", "box", "idle-agent", "")
	if gotCard || res.IsError || !strings.Contains(toolText(res), "close: closed") {
		t.Fatalf("expected a cardless archive and close, card=%v res=%s", gotCard, toolText(res))
	}
	audit, ok := store.lastAudit()
	if !ok || audit.outcome != "saved" || audit.ix.ToolName != "agent_archive" || !strings.Contains(string(audit.ix.ToolInput), `"agent_unarchive"`) {
		t.Fatalf("idle close audit = %+v", audit)
	}
	if got := retired(); !slices.Equal(got, []string{"box:idle-agent"}) {
		t.Fatalf("expected session.retire on box:idle-agent only, got %v", got)
	}
}

func TestFleetAutonomyScheduleAndWatchPillarD(t *testing.T) {
	s, hub, store, _, _, _ := newFleetHarness(t, true)

	// 1. Internal >=15m schedule_routine without run_if skips card and writes audit.
	res, _, gotCard := runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      "schedule_routine",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{"title":"Fleet status","prompt":"Check fleet","cron":"*/30 * * * *","push":"asked"}`),
	})
	if gotCard || res.IsError {
		t.Fatalf("internal schedule_routine should auto-approve, gotCard=%v res=%+v", gotCard, res)
	}
	audit, ok := store.lastAudit()
	if !ok || audit.outcome != "saved" || audit.ix.ToolName != "schedule_routine" {
		t.Fatalf("schedule_routine audit = %+v", audit)
	}

	// 2. Internal >=15m schedule_followup skips card and writes audit.
	res, _, gotCard = runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      "schedule_followup",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{"title":"Build watch","prompt":"Check CI","every":"20m","push":"asked"}`),
	})
	if gotCard || res.IsError {
		t.Fatalf("internal schedule_followup should auto-approve, gotCard=%v res=%+v", gotCard, res)
	}
	audit, ok = store.lastAudit()
	if !ok || audit.outcome != "saved" || audit.ix.ToolName != "schedule_followup" {
		t.Fatalf("schedule_followup audit = %+v", audit)
	}

	// 3. HARD-LOCK: schedule_routine with new run_if MUST require card even with internal_fleet_autonomy on.
	_, _, gotCard = runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      "schedule_routine",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{"title":"With run_if","prompt":"Check","cron":"*/30 * * * *","push":"asked","run_if":{"command":"git status"}}`),
	})
	if !gotCard {
		t.Fatal("HARD-LOCK BREACH: schedule_routine with run_if must ALWAYS require approval")
	}

	// 4. push=every, inbox=every, and <15m without until MUST still require card.
	for _, tc := range []struct {
		name, args string
	}{
		{"push every", `{"title":"Noisy","prompt":"Check","cron":"*/30 * * * *","push":"every"}`},
		{"inbox every", `{"title":"Inbox noisy","prompt":"Check","cron":"*/30 * * * *","push":"asked","inbox":"every"}`},
		{"too frequent without until", `{"title":"Fast","prompt":"Check","cron":"*/5 * * * *","push":"asked"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sSub, hubSub, _, _, _, _ := newFleetHarness(t, true)
			_, _, gotCard := runToolWithCardDeny(t, sSub, hubSub, assistant.ToolCall{
				Name:      "schedule_routine",
				MachineID: "server",
				SessionID: "main-1",
				Arguments: json.RawMessage(tc.args),
			})
			if !gotCard {
				t.Fatalf("schedule_routine (%s) must still require approval card", tc.name)
			}
		})
	}

	// 5. watch_source create and resume skip card with audit and exact restore args.
	res, _, gotCard = runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      "watch_source",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{"action":"create","title":"Repo alerts","external_ref":{"provider":"github","container":{"kind":"repository","id":"example/repo"}},"on_match":"notify"}`),
	})
	if gotCard || res.IsError {
		t.Fatalf("watch_source create should auto-approve, gotCard=%v res=%+v", gotCard, res)
	}
	var created struct {
		Watch assistantwire.ExternalWatch `json:"watch"`
	}
	if err := json.Unmarshal([]byte(toolText(res)), &created); err != nil || created.Watch.ID == "" {
		t.Fatalf("parse watch create output: %v text=%s", err, toolText(res))
	}
	audit, ok = store.lastAudit()
	if !ok || audit.outcome != "saved" || audit.ix.ToolName != "watch_source" || !strings.Contains(string(audit.ix.ToolInput), `"delete"`) {
		t.Fatalf("watch_source create audit = %+v", audit)
	}

	// Pause then resume watch_source -> resume also skips card with pause restore.
	pauseRes := s.Tool(t.Context(), assistant.ToolCall{
		Name:      "watch_source",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(fmt.Sprintf(`{"action":"pause","watch_id":%q}`, created.Watch.ID)),
	})
	if pauseRes.IsError {
		t.Fatalf("watch pause failed: %s", toolText(pauseRes))
	}
	res, _, gotCard = runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      "watch_source",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(fmt.Sprintf(`{"action":"resume","watch_id":%q}`, created.Watch.ID)),
	})
	if gotCard || res.IsError {
		t.Fatalf("watch_source resume should auto-approve, gotCard=%v res=%+v", gotCard, res)
	}
	audit, ok = store.lastAudit()
	if !ok || audit.outcome != "saved" || !strings.Contains(string(audit.ix.ToolInput), `"pause"`) {
		t.Fatalf("watch_source resume audit = %+v", audit)
	}
}

func TestFleetAutonomyAdmissionTimeWindowsAndCAS(t *testing.T) {
	s, hub, store, _, _, _ := newFleetHarness(t, true)

	// Time-window admission settings (#27013) work seamlessly with audited cardless execution.
	winVal := `{"timezone":"UTC","windows":[{"name":"workday","days":[1,2,3,4,5],"start":"09:00","end":"18:00","max_claude_procs":4}]}`
	res, _, gotCard := runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(fmt.Sprintf(`{"action":"set","key":"assistant.admission","value":%s}`, winVal)),
	})
	if gotCard || res.IsError {
		t.Fatalf("time-window assistant.admission should auto-approve, gotCard=%v res=%+v", gotCard, res)
	}
	audit, ok := store.lastAudit()
	if !ok || audit.outcome != "saved" || !strings.Contains(string(audit.ix.ToolInput), `"workday"`) {
		t.Fatalf("expected saved time-window admission audit, got %+v", audit)
	}
	var cur assistantwire.AdmissionSettings
	if found, err := store.Setting(t.Context(), "assistant.admission", &cur); err != nil || !found || cur.Revision != 1 || cur.Timezone != "UTC" || len(cur.Windows) != 1 || cur.Windows[0].Name != "workday" {
		t.Fatalf("stored admission after time-window save = found:%v err:%v cur:%+v", found, err, cur)
	}

	// Concurrent revision bump before CAS write records outcome="not_saved" and preserves the concurrent value.
	store.mu.Lock()
	store.onBeforeInsert = func() {
		other := cur
		other.Revision = cur.Revision + 1
		cap := 9
		other.DirectionCap = &cap
		_ = store.durableBatchMemStore.PutSetting(t.Context(), "assistant.admission", other)
	}
	store.mu.Unlock()
	staleRes, _, staleCard := runToolWithCardDeny(t, s, hub, assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{"action":"set","key":"assistant.admission","value":{"direction_cap":2}}`),
	})
	if staleCard || !staleRes.IsError {
		t.Fatalf("stale assistant.admission CAS must error without card, gotCard=%v res=%+v", staleCard, staleRes)
	}
	staleAudit, ok := store.lastAudit()
	if !ok || staleAudit.outcome != "not_saved" {
		t.Fatalf("expected concurrent stale admission audit outcome=not_saved, got %+v", staleAudit)
	}
	var afterStale assistantwire.AdmissionSettings
	if _, err := store.Setting(t.Context(), "assistant.admission", &afterStale); err != nil || afterStale.DirectionCap == nil || *afterStale.DirectionCap != 9 {
		t.Fatalf("concurrent admission value was overwritten: err=%v got=%+v", err, afterStale)
	}
}

func TestGuidedTier1AutonomousSettingKeepsEngineRollback(t *testing.T) {
	s, hub, store, _, _, _ := newFleetHarness(t, true)
	if err := store.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main-1", "orchestration_policy": "autonomous", "auto_approve_reversible_settings": true, "recent_task_chats": false}); err != nil {
		t.Fatal(err)
	}
	res, _, card := runToolWithCardDeny(t, s, hub, assistant.ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "main-1", Arguments: json.RawMessage(`{"action":"set","key":"assistant.recent_task_chats","value":true}`)})
	if res.IsError || card || store.auditCount() != 0 {
		t.Fatalf("autonomous setting took the wrong path: %+v card=%v", res, card)
	}
	request := func(method, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), method, "/api/v1/assistant/autonomy/audit"+path, nil)
		req.Header.Set(assistant.RoleHeader, "full")
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		return rec
	}
	var list assistantwire.AutonomousAuditList
	rec := request("GET", "")
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list.Entries) != 1 || !list.Entries[0].Reversible || list.Entries[0].Tier != "autonomous" {
		t.Fatalf("missing reversible audit: %s", rec.Body)
	}
	if rb := request("POST", "/"+string(list.Entries[0].ID)+"/rollback"); rb.Code != 200 {
		t.Fatalf("rollback failed: %s", rb.Body)
	}
	var restored assistant.Settings
	if ok, err := store.Setting(t.Context(), "assistant", &restored); err != nil || !ok || restored.RecentTaskChats == nil || *restored.RecentTaskChats {
		t.Fatalf("setting not restored: %v", err)
	}
}
