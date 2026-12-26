package integration_test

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
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

const testGiB = int64(1) << 30

type intTestHub struct {
	mu           sync.Mutex
	devices      []assistant.Device
	sessions     map[string][]proto.Session
	launchers    map[string][]proto.Launcher
	starts       chan string
	lastStart    json.RawMessage
	statHook     func(context.Context, json.RawMessage) (json.RawMessage, error)
	statCalls    int
	statDuration time.Duration
	repoOrigin   string
	dispatchOn   bool
}

func newIntTestHub() *intTestHub {
	return &intTestHub{
		devices: []assistant.Device{
			{ID: "hub-box", Name: "Hub", Kind: "local", Home: "/home/dev", Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
			{ID: "low-disk", Name: "Low Disk", Kind: "remote", Home: "/home/dev", Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
			{ID: "healthy-disk", Name: "Healthy Disk", Kind: "remote", Home: "/home/dev", Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
			{ID: "offline-box", Name: "Offline", Kind: "remote", Home: "/home/dev"},
		},
		sessions: map[string][]proto.Session{
			"hub-box": {
				{SessionID: "main-sess", Assistant: true, Cwd: "/home/dev/.persona/assistant", PermissionMode: "default"},
				{SessionID: "pub-work", Status: proto.StatusWorking, Cwd: "/work/repo"},
				{SessionID: "priv-space", Status: proto.StatusWorking, Space: "health", Cwd: identity.HealthDir("/home/dev")},
			},
			"low-disk":     {},
			"healthy-disk": {{SessionID: "w1", Status: proto.StatusWorking, Cwd: "/work/repo"}},
		},
		launchers: map[string][]proto.Launcher{
			"hub-box":      {{Name: "fast", Agent: "codex", Source: "persona"}, {Name: "backup", Agent: "claude", Source: "persona"}},
			"low-disk":     {{Name: "fast", Agent: "codex", Source: "persona"}, {Name: "backup", Agent: "claude", Source: "persona"}},
			"healthy-disk": {{Name: "fast", Agent: "codex", Source: "persona"}, {Name: "backup", Agent: "claude", Source: "persona"}},
		},
		starts: make(chan string, 16),
	}
}

func (h *intTestHub) Hello(context.Context) (assistant.Hello, error) {
	hello := assistant.Hello{Owner: "owner", Locale: "en", Assistant: assistant.Placement{MachineID: "hub-box"}}
	if h.dispatchOn {
		on := true
		hello.Agents.Dispatch.Enabled = &on
	}
	return hello, nil
}

func (h *intTestHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch call.Method {
	case assistant.DeviceDevicesList:
		return json.Marshal(map[string]any{"devices": h.devices, "complete": true})
	case assistant.DeviceSessionsList:
		return json.Marshal(map[string]any{"sessions": h.sessions[call.Device]})
	case assistant.DeviceSessionGet:
		var args struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(call.Params, &args)
		for _, sess := range h.sessions[call.Device] {
			if sess.SessionID == args.SessionID {
				return json.Marshal(map[string]any{"session": sess, "ok": true})
			}
		}
		return json.RawMessage(`{"ok":false}`), nil
	case assistant.DeviceLaunchersList:
		return json.Marshal(map[string]any{"launchers": h.launchers[call.Device]})
	case "git.status":
		var req struct {
			Cwd string `json:"cwd"`
		}
		_ = json.Unmarshal(call.Params, &req)
		return json.Marshal(proto.RepositoryIdentity{Version: 1, IsRepo: true, Cwd: req.Cwd, Origin: h.repoOrigin})
	case "session.create", "session.start":
		h.lastStart = call.Params
		h.starts <- call.Device
		return json.RawMessage(`{"session_id":"worker-1","ok":true}`), nil
	case "fs.stat":
		h.statCalls++
		if h.statHook != nil {
			started := time.Now()
			out, err := h.statHook(ctx, call.Params)
			h.statDuration = time.Since(started)
			return out, err
		}
		var req struct {
			Paths []string `json:"paths"`
		}
		_ = json.Unmarshal(call.Params, &req)
		type stat struct {
			Path string `json:"path"`
			Kind string `json:"kind"`
		}
		stats := make([]stat, 0, len(req.Paths))
		for _, p := range req.Paths {
			stats = append(stats, stat{Path: p, Kind: "dir"})
		}
		return json.Marshal(map[string]any{"stats": stats})
	default:
		return json.RawMessage(`{}`), nil
	}
}

func (*intTestHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (*intTestHub) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (*intTestHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}
func (*intTestHub) Broadcast(context.Context, assistant.Broadcast)           {}
func (*intTestHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}
func (*intTestHub) Tell(string, any) error                                   { return nil }
func (*intTestHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}

type intTestDevices struct {
	hub       *intTestHub
	mu        sync.Mutex
	machines  map[string]*proto.Machine
	samples   map[string]*proto.MetricSample
	manifests map[string]*proto.MachineCapabilityManifest
}

var _ assistant.Devices = (*intTestDevices)(nil)

func makeSample(load float64, memTotalGiB, memUsedGiB int64, procs int, disks ...proto.DiskSpace) *proto.MetricSample {
	return &proto.MetricSample{
		T:           time.Now().Unix(),
		Load:        &load,
		MemTotal:    memTotalGiB * testGiB,
		MemUsed:     memUsedGiB * testGiB,
		ClaudeProcs: &procs,
		Disks:       disks,
	}
}

func newIntTestDevices(hub *intTestHub) *intTestDevices {
	return &intTestDevices{
		hub: hub,
		machines: map[string]*proto.Machine{
			"hub-box":      {ID: "hub-box", Name: "Hub", Kind: "local", OS: "linux", Arch: "amd64", Online: true, System: &proto.System{OS: "linux", Arch: "amd64", Cores: 8, Memory: 32 * testGiB}},
			"low-disk":     {ID: "low-disk", Name: "Low Disk", Kind: "remote", OS: "linux", Arch: "amd64", Online: true, System: &proto.System{OS: "linux", Arch: "amd64", Cores: 16, Memory: 64 * testGiB}},
			"healthy-disk": {ID: "healthy-disk", Name: "Healthy Disk", Kind: "remote", OS: "linux", Arch: "amd64", Online: true, System: &proto.System{OS: "linux", Arch: "amd64", Cores: 8, Memory: 32 * testGiB}},
			"offline-box":  {ID: "offline-box", Name: "Offline", Kind: "remote", OS: "linux", Error: "secret-internal-ssh-error"},
		},
		samples: map[string]*proto.MetricSample{
			"hub-box":      makeSample(0.5, 32, 16, 1, proto.DiskSpace{Mount: "/", Free: 120 * testGiB, Total: 500 * testGiB}),
			"low-disk":     makeSample(0.2, 64, 16, 0, proto.DiskSpace{Mount: "/workspace", Free: 6 * testGiB, Total: 200 * testGiB}),
			"healthy-disk": makeSample(1.2, 32, 12, 1, proto.DiskSpace{Mount: "/", Free: 240 * testGiB, Total: 500 * testGiB}),
		},
	}
}

func (*intTestDevices) Hello(json.RawMessage)                  {}
func (*intTestDevices) BusUp()                                 {}
func (*intTestDevices) SetKeep(map[string][]string)            {}
func (*intTestDevices) Event(string, json.RawMessage) bool     { return false }
func (*intTestDevices) Handler(next http.Handler) http.Handler { return next }
func (d *intTestDevices) Has(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, ok := d.machines[id]
	return ok
}
func (*intTestDevices) Canonical(id string) string { return id }
func (*intTestDevices) ConnectedNodeIDs() []string {
	return []string{"hub-box", "low-disk", "healthy-disk"}
}
func (*intTestDevices) ConnectedAt(string) time.Time      { return time.Time{} }
func (*intTestDevices) Watched(string, string) bool       { return false }
func (*intTestDevices) Usage() assistantwire.UsageSummary { return assistantwire.UsageSummary{} }
func (*intTestDevices) CapacitySnapshot(context.Context) proto.CapacitySnapshot {
	return proto.CapacitySnapshot{}
}
func (*intTestDevices) UsageAccounts(context.Context) []proto.UsageAccount   { return nil }
func (*intTestDevices) UsageGatewayAccounts() proto.GatewayAccounts          { return proto.GatewayAccounts{} }
func (*intTestDevices) UsageGatewaySourceForURL(string) (string, bool)       { return "", false }
func (*intTestDevices) GatewayRetryAt(string, string, time.Time) time.Time   { return time.Time{} }
func (*intTestDevices) Follow(context.Context, string, string, bool) error   { return nil }
func (*intTestDevices) SetAttention(link.Attention)                          {}
func (*intTestDevices) LinkRang(context.Context, string, time.Duration) bool { return false }
func (*intTestDevices) HeldMessages(string, i18n.Lang) map[string][]proto.UndeliveredMessage {
	return nil
}
func (*intTestDevices) HeldRetry(context.Context, string, string) (bool, error)  { return false, nil }
func (*intTestDevices) HeldDelete(context.Context, string, string) (bool, error) { return false, nil }
func (*intTestDevices) AgentTransfer(context.Context, devices.AgentTransfer) (devices.AgentTransferResult, error) {
	return devices.AgentTransferResult{}, errors.New("unused")
}
func (d *intTestDevices) MachineResources(id string) (*proto.Machine, *proto.MetricSample, *bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	m, s := d.machines[id], d.samples[id]
	if m == nil {
		return nil, nil, nil
	}
	cpM := *m
	if s == nil {
		return &cpM, nil, nil
	}
	cpS := *s
	cpS.Disks = slices.Clone(s.Disks)
	return &cpM, &cpS, nil
}
func (d *intTestDevices) CapabilityManifest(id string) (*proto.MachineCapabilityManifest, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	m, ok := d.manifests[id]
	if !ok || m == nil {
		return nil, false
	}
	cp := *m
	cp.CLIs = slices.Clone(m.CLIs)
	cp.Repos = slices.Clone(m.Repos)
	return &cp, true
}
func (d *intTestDevices) CapabilityManifestSnapshot() (map[string]string, map[string]proto.MachineCapabilityManifest, map[string]bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	online := make(map[string]string, len(d.machines))
	manifests := make(map[string]proto.MachineCapabilityManifest, len(d.manifests))
	supported := make(map[string]bool, len(d.machines))
	for id, m := range d.machines {
		if m != nil && m.Online {
			online[id] = m.Name
		}
		if cm := d.manifests[id]; cm != nil {
			cp := *cm
			cp.CLIs = slices.Clone(cm.CLIs)
			cp.Repos = slices.Clone(cm.Repos)
			manifests[id] = cp
			supported[id] = true
		}
	}
	return online, manifests, supported
}
func (d *intTestDevices) Shown(id string) (devices.Shown, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if m, ok := d.machines[id]; ok {
		return devices.Shown{Listed: m.Online}, true
	}
	return devices.Shown{}, false
}
func (d *intTestDevices) List() []devices.Summary {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]devices.Summary, 0, len(d.machines))
	for _, id := range []string{"hub-box", "low-disk", "healthy-disk", "offline-box"} {
		if m, ok := d.machines[id]; ok {
			out = append(out, devices.Summary{ID: m.ID, Name: m.Name, Home: "/home/dev", Online: m.Online, Reachable: m.Online})
		}
	}
	return out
}
func (d *intTestDevices) Summary(id string) (devices.Summary, bool) {
	for _, s := range d.List() {
		if s.ID == id {
			return s, true
		}
	}
	return devices.Summary{}, false
}
func (d *intTestDevices) Sessions(id string) ([]proto.Session, bool) {
	d.hub.mu.Lock()
	defer d.hub.mu.Unlock()
	rows, ok := d.hub.sessions[id]
	return slices.Clone(rows), ok
}
func (d *intTestDevices) AppendSessions(dst []proto.Session, id string) ([]proto.Session, bool) {
	rows, ok := d.Sessions(id)
	return append(dst, rows...), ok
}
func (d *intTestDevices) SessionsWhere(id string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	rows, ok := d.Sessions(id)
	out := rows[:0]
	for i := range rows {
		if keep(&rows[i]) {
			out = append(out, rows[i])
		}
	}
	return out, ok
}
func (d *intTestDevices) Session(id, session string) (proto.Session, bool) {
	d.hub.mu.Lock()
	defer d.hub.mu.Unlock()
	for _, row := range d.hub.sessions[id] {
		if row.SessionID == session {
			return row, true
		}
	}
	return proto.Session{}, false
}
func (d *intTestDevices) CallNode(ctx context.Context, machine, method string, params json.RawMessage) (json.RawMessage, error) {
	return d.hub.DeviceCall(ctx, assistant.DeviceCall{Device: machine, Method: method, Params: params})
}
func (d *intTestDevices) Request(ctx context.Context, method string, params json.RawMessage) (any, bool, error) {
	if method != devicewire.MethodCall {
		return nil, false, nil
	}
	var p devicewire.NodeCall
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, true, err
	}
	out, err := d.CallNode(ctx, p.MachineID, p.Method, p.Params)
	return out, true, err
}

type intMemStore struct {
	*platformtest.MemStore
	mu             sync.Mutex
	plans          map[string]db.TaskPlanRow
	placements     []db.PlacementRow
	planUpdated    chan db.TaskPlanRow
	placementAdded chan struct{}
}

// This fixture stores no feed history. An unavailable feed would hide even a
// public task from the scheduler and race its lease with immediate fallback.
func (*intMemStore) FeedConversations(context.Context, []string, []string) (map[string][]string, error) {
	return map[string][]string{}, nil
}

func (st *intMemStore) CreateTaskPlan(_ context.Context, p db.TaskPlanRow) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.plans == nil {
		st.plans = map[string]db.TaskPlanRow{}
	}
	p.Tasks = slices.Clone(p.Tasks)
	st.plans[p.ID] = p
	return nil
}
func (st *intMemStore) TaskPlan(_ context.Context, id string) (*db.TaskPlanRow, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	p, ok := st.plans[id]
	if !ok {
		return nil, db.ErrTaskPlanNotFound
	}
	p.Tasks = slices.Clone(p.Tasks)
	return &p, nil
}
func (st *intMemStore) TaskPlansByID(_ context.Context, ids []string) ([]db.TaskPlanRow, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	var out []db.TaskPlanRow
	for _, id := range ids {
		if p, ok := st.plans[id]; ok {
			p.Tasks = slices.Clone(p.Tasks)
			out = append(out, p)
		}
	}
	return out, nil
}
func (st *intMemStore) TaskPlans(_ context.Context, conversation string) ([]db.TaskPlanRow, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	var out []db.TaskPlanRow
	for _, p := range st.plans {
		if p.Conversation == conversation {
			p.Tasks = slices.Clone(p.Tasks)
			out = append(out, p)
		}
	}
	return out, nil
}
func (st *intMemStore) UpdateTaskPlan(_ context.Context, id, from, to string, tasks json.RawMessage, at time.Time) (bool, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	p, ok := st.plans[id]
	if !ok || p.State != from {
		return false, nil
	}
	p.State = to
	p.Tasks = slices.Clone(tasks)
	p.UpdatedAt = at
	st.plans[id] = p
	if st.planUpdated != nil {
		select {
		case st.planUpdated <- p:
		default:
		}
	}
	return true, nil
}
func (st *intMemStore) TaskPlansQueued(_ context.Context, since time.Time) ([]db.TaskPlanRow, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	var out []db.TaskPlanRow
	for _, p := range st.plans {
		if p.UpdatedAt.IsZero() || !p.UpdatedAt.Before(since) {
			p.Tasks = slices.Clone(p.Tasks)
			out = append(out, p)
		}
	}
	return out, nil
}
func (st *intMemStore) PutPlacement(_ context.Context, row db.PlacementRow) error {
	st.mu.Lock()
	st.placements = append(st.placements, row)
	ch := st.placementAdded
	st.mu.Unlock()
	if ch != nil {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	return nil
}

func newIntegrationService(t *testing.T, adm map[string]any, health ...models.LauncherHealth) (*assistant.Service, *intTestHub, *intTestDevices, *intMemStore) {
	t.Helper()
	ctx := context.Background()
	st := &intMemStore{
		MemStore:       &platformtest.MemStore{},
		planUpdated:    make(chan db.TaskPlanRow, 16),
		placementAdded: make(chan struct{}, 1),
	}
	if len(health) > 0 {
		if err := st.PutSetting(ctx, models.LaunchersHealthKey, models.HealthStore{Records: health}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.PutSetting(ctx, "assistant", map[string]any{
		"machine_id":           "hub-box",
		"main":                 "main-sess",
		"orchestration_policy": "autonomous",
		// The standard prompt profile, whose snapshot lists the model profile's tiers (the direct one leaves them to tools).
		"prompt_direct": false,
	}); err != nil {
		t.Fatal(err)
	}
	if adm != nil {
		if err := st.PutSetting(ctx, "assistant.admission", adm); err != nil {
			t.Fatal(err)
		}
	}
	hub := newIntTestHub()
	devs := newIntTestDevices(hub)
	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     hub,
		Devices: devs,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    func(string, ...any) {},
	})
	return svc, hub, devs, st
}

func TestMachineResourcesAndMachinesListExposeRankedRecommendations(t *testing.T) {
	svc, _, _, _ := newIntegrationService(t, map[string]any{"enabled": true})
	ctx := context.Background()

	// 1. Read-only HTTP endpoint GET /api/v1/assistant/machine-resources (extension token privacy verified).
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/machine-resources", nil)
	req.Header.Set(assistant.RoleHeader, "extension")
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("machine-resources status = %d body = %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, leak := range []string{"secret-internal-ssh-error", "priv-space", "pub-work"} {
		if strings.Contains(body, leak) {
			t.Fatalf("machine-resources leaked %q: %s", leak, body)
		}
	}
	var resp struct {
		Recommendations []assistantwire.MachinePlacementRecommendation `json:"recommendations"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Recommendations) != 4 {
		t.Fatalf("recommendations len = %d, want 4: %+v", len(resp.Recommendations), resp.Recommendations)
	}
	// Healthy-disk hosts must rank ahead of low-disk host despite low-disk having 48 GiB free RAM.
	if !resp.Recommendations[0].Eligible || resp.Recommendations[0].Rank != 1 || resp.Recommendations[0].MachineID == "low-disk" {
		t.Fatalf("rank 1 = %+v, low-disk must not beat healthy-disk hosts", resp.Recommendations[0])
	}
	if resp.Recommendations[2].MachineID != "low-disk" || !resp.Recommendations[2].Eligible || resp.Recommendations[2].Rank != 3 {
		t.Fatalf("rank 3 = %+v, want low-disk", resp.Recommendations[2])
	}
	// Extension token must exclude private space session on hub-box (working_agents = 1, not 2).
	for _, r := range resp.Recommendations {
		if r.MachineID == "hub-box" {
			if r.Headroom == nil || r.Headroom.WorkingAgents == nil || *r.Headroom.WorkingAgents != 1 {
				t.Fatalf("hub-box extension headroom leaked space session: %+v", r.Headroom)
			}
		}
	}
	last := resp.Recommendations[3]
	if last.MachineID != "offline-box" || last.Eligible || len(last.Exclusions) != 1 || last.Exclusions[0].Key != "offline" {
		t.Fatalf("offline exclusion = %+v", last)
	}

	// 2. machines_list MCP tool returns the same ranked recommendations contract.
	res := svc.Tool(ctx, assistant.ToolCall{
		MachineID: "hub-box",
		SessionID: "main-sess",
		Name:      "machines_list",
		Arguments: json.RawMessage(`{}`),
	})
	if res.IsError || len(res.Content) == 0 {
		t.Fatalf("machines_list failed: %+v", res)
	}
	var toolResp struct {
		Recommendations []assistantwire.MachinePlacementRecommendation `json:"recommendations"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].Text), &toolResp); err != nil {
		t.Fatalf("decode machines_list: %v (%s)", err, res.Content[0].Text)
	}
	if len(toolResp.Recommendations) != 4 || toolResp.Recommendations[0].MachineID == "low-disk" {
		t.Fatalf("machines_list recommendations = %+v", toolResp.Recommendations)
	}
	if !strings.Contains(toolResp.Recommendations[0].Summary, "free RAM") || !strings.Contains(toolResp.Recommendations[0].Summary, "free disk") {
		t.Fatalf("machines_list rank 1 summary missing headroom metrics: %q", toolResp.Recommendations[0].Summary)
	}
}

func TestMachineResourcesProcessLimitExcludesPrivateSpaceCount(t *testing.T) {
	// Configure a process limit of 2 on a host running 1 public session + 2 private-space sessions (total = 3).
	// Total count (3) is distinct from both the public working count (1) and the configured limit (2).
	svc, hub, _, _ := newIntegrationService(t, map[string]any{
		"enabled":              true,
		"max_claude_procs":     2,
		"hub_max_claude_procs": 2,
	})
	hub.mu.Lock()
	hub.sessions["hub-box"] = append(hub.sessions["hub-box"], proto.Session{
		SessionID: "priv-space-2",
		Status:    proto.StatusWorking,
		Space:     "health",
		Cwd:       identity.HealthDir("/home/dev"),
	})
	hub.mu.Unlock()
	// Deliver the fleet session snapshot so s.workingSessions("hub-box") reports all 3 working sessions
	// (1 public + 2 private-space), triggering admission_procs against the limit of 2 even though
	// the node's raw metric sample only reports 1 claude process.
	svc.FleetUp(context.Background())
	svc.NodeEvent("hub-box", "sessions.changed", nil)

	findRec := func(t *testing.T, recs []assistantwire.MachinePlacementRecommendation, id string) assistantwire.MachinePlacementRecommendation {
		t.Helper()
		for _, r := range recs {
			if string(r.MachineID) == id {
				return r
			}
		}
		t.Fatalf("machine %q missing from recommendations: %+v", id, recs)
		return assistantwire.MachinePlacementRecommendation{}
	}
	findExclusion := func(t *testing.T, exs []assistantwire.MachinePlacementExclusion, key string) assistantwire.MachinePlacementExclusion {
		t.Helper()
		for _, ex := range exs {
			if ex.Key == key {
				return ex
			}
		}
		t.Fatalf("exclusion %q missing from %+v", key, exs)
		return assistantwire.MachinePlacementExclusion{}
	}

	// 1. Extension and scoped tokens (excludeSpaces=true): hard admission still marks hub-box ineligible,
	// while working_agents, exclusion text, summary, and args.count never expose the unpruned global count (3).
	for _, role := range []string{"extension", "scoped"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/machine-resources", nil)
		req.Header.Set(assistant.RoleHeader, role)
		svc.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("role=%s status=%d body=%s", role, rec.Code, rec.Body.String())
		}
		var resp struct {
			Machines        []assistantwire.MachineResourceSummary         `json:"machines"`
			Recommendations []assistantwire.MachinePlacementRecommendation `json:"recommendations"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("role=%s decode: %v", role, err)
		}
		for _, m := range resp.Machines {
			if m.ID == "hub-box" {
				if m.WorkingAgents == nil || *m.WorkingAgents != 1 {
					t.Fatalf("role=%s hub-box summary working_agents = %v, want 1", role, m.WorkingAgents)
				}
			}
		}
		hubRec := findRec(t, resp.Recommendations, "hub-box")
		if hubRec.Eligible || hubRec.Rank != 0 {
			t.Fatalf("role=%s hub-box must remain ineligible under process cap: %+v", role, hubRec)
		}
		if hubRec.Headroom == nil || hubRec.Headroom.WorkingAgents == nil || *hubRec.Headroom.WorkingAgents != 1 {
			t.Fatalf("role=%s hub-box headroom leaked private sessions: %+v", role, hubRec.Headroom)
		}
		ex := findExclusion(t, hubRec.Exclusions, "assistant-tasks.admission_procs")
		if ex.Args == nil || ex.Args.Count != nil || ex.Args.Limit != "2" {
			t.Fatalf("role=%s admission_procs args = %+v, want nil count and limit 2", role, ex.Args)
		}
		if strings.Contains(ex.Reason, "3") || strings.Contains(hubRec.Summary, "3") {
			t.Fatalf("role=%s leaked global working count 3: reason=%q summary=%q", role, ex.Reason, hubRec.Summary)
		}
		if !strings.Contains(ex.Reason, "2") || strings.Contains(ex.Reason, "{") {
			t.Fatalf("role=%s unexpected admission_procs reason: %q", role, ex.Reason)
		}
	}

	// 2. Owner HTTP request and machines_list MCP tool (excludeSpaces=false) retain the full global count (3).
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/machine-resources", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("owner machine-resources status=%d body=%s", rec.Code, rec.Body.String())
	}
	var ownerResp struct {
		Recommendations []assistantwire.MachinePlacementRecommendation `json:"recommendations"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &ownerResp); err != nil {
		t.Fatal(err)
	}
	ownerHub := findRec(t, ownerResp.Recommendations, "hub-box")
	if ownerHub.Eligible {
		t.Fatalf("owner hub-box should be ineligible: %+v", ownerHub)
	}
	if ownerHub.Headroom == nil || ownerHub.Headroom.WorkingAgents == nil || *ownerHub.Headroom.WorkingAgents != 3 {
		t.Fatalf("owner hub-box headroom working_agents = %+v, want 3", ownerHub.Headroom)
	}
	ownerEx := findExclusion(t, ownerHub.Exclusions, "assistant-tasks.admission_procs")
	if ownerEx.Args == nil || ownerEx.Args.Count == nil || *ownerEx.Args.Count != 3 || ownerEx.Args.Limit != "2" {
		t.Fatalf("owner admission_procs args = %+v, want count=3 limit=2", ownerEx.Args)
	}
	if !strings.Contains(ownerEx.Reason, "3") || !strings.Contains(ownerEx.Reason, "2") {
		t.Fatalf("owner admission_procs reason = %q, want count 3 and limit 2", ownerEx.Reason)
	}

	res := svc.Tool(context.Background(), assistant.ToolCall{
		MachineID: "hub-box",
		SessionID: "main-sess",
		Name:      "machines_list",
		Arguments: json.RawMessage(`{}`),
	})
	if res.IsError || len(res.Content) == 0 {
		t.Fatalf("machines_list failed: %+v", res)
	}
	var toolResp struct {
		Recommendations []assistantwire.MachinePlacementRecommendation `json:"recommendations"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].Text), &toolResp); err != nil {
		t.Fatal(err)
	}
	toolHub := findRec(t, toolResp.Recommendations, "hub-box")
	toolEx := findExclusion(t, toolHub.Exclusions, "assistant-tasks.admission_procs")
	if toolHub.Eligible || toolEx.Args == nil || toolEx.Args.Count == nil || *toolEx.Args.Count != 3 || toolEx.Args.Limit != "2" {
		t.Fatalf("machines_list hub-box exclusion = %+v (eligible=%v), want ineligible count=3 limit=2", toolEx, toolHub.Eligible)
	}
}

func TestAutomaticPlacementPrefersHealthyDiskAndRecordsConcreteReason(t *testing.T) {
	svc, hub, _, st := newIntegrationService(t, map[string]any{"enabled": true})
	ctx := context.Background()

	// Dispatch without explicit machine so automatic placement chooses between low-disk (48 GiB RAM, 6 GiB disk)
	// and healthy-disk (20 GiB RAM, 240 GiB disk).
	res := svc.Tool(ctx, assistant.ToolCall{
		MachineID: "hub-box",
		SessionID: "main-sess",
		Name:      "task_plan",
		Arguments: json.RawMessage(`{
			"tasks":[{
				"title":"Disk-aware automatic placement",
				"prompt":"Run build and tests",
				"cwd":"/home/dev/repo",
				"role":"worker",
				"readonly":true,
				"goal":"Verify disk-aware auto placement",
				"user_requested":true,
				"why":"Test disk-aware placement"
			}]
		}`),
	})
	if res.IsError {
		t.Fatalf("task_plan failed: %+v", res)
	}
	select {
	case picked := <-hub.starts:
		if picked != "healthy-disk" {
			t.Fatalf("auto placement picked %q, want healthy-disk", picked)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for automatic placement start")
	}

	// Verify persisted placement decision carries concrete headroom metrics and reason (not static "kernel fallback: lowest load").
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	var found bool
	for !found {
		st.mu.Lock()
		rows := slices.Clone(st.placements)
		st.mu.Unlock()
		for _, row := range rows {
			var dec struct {
				ReasonKey string                                  `json:"reason_key"`
				Reason    string                                  `json:"reason"`
				Headroom  *assistantwire.MachinePlacementHeadroom `json:"headroom"`
			}
			if json.Unmarshal(row.Decision, &dec) == nil && dec.ReasonKey == "fallback_recommend" {
				found = true
				if strings.Contains(dec.Reason, "kernel fallback: lowest load") {
					t.Fatalf("placement still uses generic static fallback string: %q", dec.Reason)
				}
				if !strings.Contains(dec.Reason, "20.0 GiB") || !strings.Contains(dec.Reason, "240.0 GiB") {
					t.Fatalf("placement reason missing concrete memory/disk headroom: %q", dec.Reason)
				}
				if dec.Headroom == nil || dec.Headroom.MemoryAvailableBytes == nil || dec.Headroom.DiskFreeBytes == nil {
					t.Fatalf("placement missing structured headroom: %+v", dec.Headroom)
				}
				break
			}
		}
		if found {
			break
		}
		select {
		case <-st.placementAdded:
		case <-timer.C:
			t.Fatal("no persisted fallback_recommend placement record found")
		}
	}
}

func dispatchNodeResult(t *testing.T, svc *assistant.Service, machine, session, args string) proto.ToolResult {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"session_id": session, "name": "dispatch_start", "args": json.RawMessage(args)})
	if err != nil {
		t.Fatal(err)
	}
	out, handled, err := svc.NodeRequest(t.Context(), machine, "mcp.call", raw)
	if err != nil || !handled {
		t.Fatalf("dispatch node request handled=%v err=%v", handled, err)
	}
	result, ok := out.(proto.ToolResult)
	if !ok {
		t.Fatalf("dispatch result type %T", out)
	}
	return result
}

func TestDispatchStartAutoPlacementContracts(t *testing.T) {
	t.Run("invalid constraints", func(t *testing.T) {
		svc, hub, _, _ := newIntegrationService(t, nil)
		hub.dispatchOn = true
		res := dispatchNodeResult(t, svc, "hub-box", "caller-1", `{"machine":"auto","cwd":"/home/dev/repo","prompt":"choose","placement_constraints":{"os":"plan9"}}`)
		if !res.IsError || !strings.Contains(fmt.Sprint(res), "placement_constraints.os") {
			t.Fatalf("invalid constraints result = %+v", res)
		}
	})

	t.Run("unknown caller", func(t *testing.T) {
		svc, hub, _, _ := newIntegrationService(t, nil)
		hub.dispatchOn = true
		res := dispatchNodeResult(t, svc, "missing", "caller-1", `{"machine":"auto","cwd":"/home/dev/repo","prompt":"choose"}`)
		if !res.IsError {
			t.Fatalf("unknown caller result = %+v", res)
		}
	})

	t.Run("workload reaches slot admission", func(t *testing.T) {
		for _, tc := range []struct {
			workload string
			refuse   bool
		}{{"light", false}, {"heavy", true}} {
			t.Run(tc.workload, func(t *testing.T) {
				svc, hub, devs, _ := newIntegrationService(t, map[string]any{"enabled": true, "dynamic_slots": "on"})
				hub.dispatchOn = true
				devs.samples["healthy-disk"] = makeSample(1.2, 32, 25, 1, proto.DiskSpace{Mount: "/", Free: 240 * testGiB, Total: 500 * testGiB})
				args := fmt.Sprintf(`{"machine":"auto","cwd":"/home/dev/repo","prompt":"choose","placement_constraints":{"candidate_machines":["healthy-disk"],"workload":%q}}`, tc.workload)
				res := dispatchNodeResult(t, svc, "hub-box", "caller-1", args)
				if tc.refuse {
					if !res.IsError || !strings.Contains(fmt.Sprint(res), "no available computer") {
						t.Fatalf("heavy workload result = %+v", res)
					}
					return
				}
				if res.IsError {
					t.Fatalf("light workload failed: %+v", res)
				}
				select {
				case picked := <-hub.starts:
					if picked != "healthy-disk" {
						t.Fatalf("light workload picked %q", picked)
					}
				case <-time.After(10 * time.Second):
					t.Fatal("timed out waiting for light workload dispatch")
				}
			})
		}
	})

	t.Run("require hub", func(t *testing.T) {
		svc, hub, _, _ := newIntegrationService(t, nil)
		hub.dispatchOn = true
		res := dispatchNodeResult(t, svc, "low-disk", "caller-1", `{"machine":"auto","cwd":"/home/dev/repo","prompt":"choose","placement_constraints":{"require_hub":true}}`)
		if res.IsError {
			t.Fatalf("require_hub dispatch failed: %+v", res)
		}
		select {
		case picked := <-hub.starts:
			if picked != "hub-box" {
				t.Fatalf("require_hub picked %q, want hub-box", picked)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for hub dispatch")
		}
	})

	t.Run("auto selects hub without require_hub", func(t *testing.T) {
		svc, hub, devs, _ := newIntegrationService(t, nil)
		hub.dispatchOn = true
		devs.samples["hub-box"] = makeSample(0.2, 64, 8, 0, proto.DiskSpace{Mount: "/", Free: 400 * testGiB, Total: 500 * testGiB})
		res := dispatchNodeResult(t, svc, "low-disk", "caller-1", `{"machine":"auto","cwd":"/home/dev/repo","prompt":"choose"}`)
		if res.IsError {
			t.Fatalf("auto dispatch to hub failed: %+v", res)
		}
		select {
		case picked := <-hub.starts:
			if picked != "hub-box" {
				t.Fatalf("auto dispatch picked %q, want hub-box", picked)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for hub auto dispatch")
		}
	})
}

func TestAutomaticPlacementTreatsHubAsOrdinaryCandidateAndKeepsRequireHub(t *testing.T) {
	t.Run("overloaded non-hub workers select healthy hub", func(t *testing.T) {
		svc, hub, devs, _ := newIntegrationService(t, map[string]any{"enabled": true})
		devs.mu.Lock()
		devs.samples["healthy-disk"] = makeSample(99.0, 32, 12, 1, proto.DiskSpace{Mount: "/", Free: 240 * testGiB, Total: 500 * testGiB})
		devs.samples["low-disk"] = makeSample(99.0, 64, 16, 0, proto.DiskSpace{Mount: "/workspace", Free: 6 * testGiB, Total: 200 * testGiB})
		devs.mu.Unlock()

		res := svc.Tool(t.Context(), assistant.ToolCall{
			MachineID: "hub-box",
			SessionID: "main-sess",
			Name:      "task_plan",
			Arguments: json.RawMessage(`{"tasks":[{"title":"Hub ordinary candidate","prompt":"Run on healthy hub","cwd":"/home/dev/repo","role":"worker","readonly":true,"goal":"Use healthy hub","user_requested":true,"why":"Workers overloaded","placement_constraints":{"os":"linux"}}]}`),
		})
		if res.IsError {
			t.Fatalf("task_plan failed: %+v", res)
		}
		select {
		case picked := <-hub.starts:
			if picked != "hub-box" {
				t.Fatalf("auto placement picked %q, want hub-box", picked)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for hub-box start")
		}
	})

	t.Run("require_hub true still rejects non-hub and selects hub", func(t *testing.T) {
		svc, hub, devs, _ := newIntegrationService(t, map[string]any{"enabled": true})
		// Give healthy-disk far more free RAM so only require_hub=true keeps hub-box chosen, and put hub-box over
		// its process limit briefly if needed. First check extension assign with an owner-visible pending task:
		devs.mu.Lock()
		devs.samples["healthy-disk"] = makeSample(0.1, 128, 8, 0, proto.DiskSpace{Mount: "/", Free: 500 * testGiB, Total: 1000 * testGiB})
		devs.mu.Unlock()

		// Acquire an extension lease via GET /placement/pending (owner role sees all tasks; extension role sets lease).
		pendingRec := httptest.NewRecorder()
		pendingReq := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/placement/pending", nil)
		pendingReq.Header.Set(assistant.RoleHeader, "extension")
		pendingReq.Header.Set(assistant.ExtensionHeader, "sched-ext")
		svc.ServeHTTP(pendingRec, pendingReq)
		if pendingRec.Code != http.StatusOK {
			t.Fatalf("pending = %d %s", pendingRec.Code, pendingRec.Body.String())
		}

		res := svc.Tool(t.Context(), assistant.ToolCall{
			MachineID: "hub-box",
			SessionID: "main-sess",
			Name:      "task_plan",
			Arguments: json.RawMessage(`{"tasks":[{"title":"Require hub","prompt":"Run only on hub","cwd":"/home/dev/repo","role":"worker","readonly":true,"goal":"Verify require_hub","user_requested":true,"why":"Needs hub","placement_constraints":{"require_hub":true}}]}`),
		})
		if res.IsError {
			t.Fatalf("task_plan failed: %+v", res)
		}

		listRec := httptest.NewRecorder()
		listReq := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/placement/pending", nil)
		svc.ServeHTTP(listRec, listReq)
		var listed struct {
			Tasks []assistantwire.PlacementPendingTask `json:"tasks"`
		}
		if err := json.Unmarshal(listRec.Body.Bytes(), &listed); err != nil || len(listed.Tasks) != 1 {
			t.Fatalf("pending tasks = %d %s (err=%v)", listRec.Code, listRec.Body.String(), err)
		}
		todoID := string(listed.Tasks[0].TodoID)

		badRec := httptest.NewRecorder()
		badReq := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/placement/"+todoID+"/assign", strings.NewReader(`{"machine":"healthy-disk","reason":"try non-hub","version":1}`))
		svc.ServeHTTP(badRec, badReq)
		if badRec.Code != http.StatusUnprocessableEntity || !strings.Contains(badRec.Body.String(), "hub_required") {
			t.Fatalf("non-hub assign = %d %s, want 422 hub_required", badRec.Code, badRec.Body.String())
		}

		okRec := httptest.NewRecorder()
		okReq := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/placement/"+todoID+"/assign", strings.NewReader(`{"machine":"hub-box","reason":"hub required","version":1}`))
		svc.ServeHTTP(okRec, okReq)
		if okRec.Code != http.StatusOK {
			t.Fatalf("hub assign = %d %s, want 200", okRec.Code, okRec.Body.String())
		}
		select {
		case picked := <-hub.starts:
			if picked != "hub-box" {
				t.Fatalf("require_hub picked %q, want hub-box", picked)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for require_hub start")
		}
	})
}

func TestAdmissionReroutePersistsMappedRepositoryCwd(t *testing.T) {
	const mapped = "/srv/repos/app"
	svc, hub, _, st := newIntegrationService(t, map[string]any{
		"enabled": true,
		"machines": map[string]any{
			"low-disk": map[string]any{"min_memory_bytes": 128 * testGiB},
		},
		"repo_paths": map[string]any{
			"github.com/example/app": map[string]any{"healthy-disk": mapped},
		},
	})
	hub.repoOrigin = "github.com/example/app"
	res := svc.Tool(t.Context(), assistant.ToolCall{
		MachineID: "hub-box",
		SessionID: "main-sess",
		Name:      "task_plan",
		Arguments: json.RawMessage(`{
			"tasks":[{
				"title":"Reroute mapped repository",
				"prompt":"Run checks",
				"cwd":"/home/dev/repo",
				"machine":"low-disk",
				"machine_policy":"flexible",
				"launcher":"",
				"readonly":true,
				"user_requested":true,
				"placement_constraints":{"candidate_machines":["healthy-disk"]}
			}]
		}`),
	})
	if res.IsError {
		t.Fatalf("task_plan failed: %+v", res)
	}
	select {
	case picked := <-hub.starts:
		if picked != "healthy-disk" {
			t.Fatalf("reroute picked %q, want healthy-disk", picked)
		}
	case <-time.After(10 * time.Second):
		st.mu.Lock()
		for _, plan := range st.plans {
			t.Logf("plan state=%s tasks=%s", plan.State, plan.Tasks)
		}
		t.Logf("statCalls=%d placements=%d", hub.statCalls, len(st.placements))
		st.mu.Unlock()
		t.Fatal("timed out waiting for rerouted start")
	}
	hub.mu.Lock()
	raw := hub.lastStart
	hub.mu.Unlock()
	var start struct {
		Cwd string `json:"cwd"`
	}
	if err := json.Unmarshal(raw, &start); err != nil {
		t.Fatal(err)
	}
	if start.Cwd != mapped {
		t.Fatalf("rerouted start cwd = %q, want mapped %q; params=%s", start.Cwd, mapped, raw)
	}
}

func TestTaskPlanTierWithExplicitExecution(t *testing.T) {
	for _, tc := range []struct {
		name, tier, fields, effort string
		preset                     models.ModelTier
		refuse                     bool
	}{
		{
			name: "codex-primary-with-claude-fallback", tier: "core",
			fields: `"runtime":"codex"`, effort: "high",
			preset: models.ModelTier{Candidates: []models.TierCandidate{
				{Launcher: "codex", Model: "example/gpt", Effort: "high"},
				{Launcher: "claude", Model: "example/sonnet", Effort: "high"},
			}},
		},
		{
			name: "explicit-codex-overrides-claude-tier", tier: "review",
			fields: `"runtime":"codex","model":"example/gpt","effort":"medium"`, effort: "medium",
			preset: models.ModelTier{Launcher: "claude", Model: "example/sonnet", Effort: "high"},
		},
		{
			name: "explicit-channel-selects-fallback", tier: "core",
			fields: `"runtime":"codex","channel":"native:codex","model":"example/gpt","effort":"medium"`, effort: "medium",
			preset: models.ModelTier{Candidates: []models.TierCandidate{
				{Launcher: "claude", Model: "example/sonnet", Effort: "high"},
				{Launcher: "codex", Model: "example/default", Effort: "high"},
			}},
		},
		{
			name: "incompatible-explicit-pair-is-refused", tier: "core",
			fields: `"runtime":"codex","channel":"native:claude","model":"example/gpt"`,
			preset: models.ModelTier{Launcher: "claude", Model: "example/sonnet"},
			refuse: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, hub, _, st := newIntegrationService(t, nil)
			hub.mu.Lock()
			hub.launchers["healthy-disk"] = []proto.Launcher{
				{Name: "codex", Agent: "codex", Source: "path"},
				{Name: "claude", Agent: "claude", Source: "path"},
			}
			hub.mu.Unlock()
			if len(tc.preset.Candidates) > 0 {
				tc.preset.SetFirst(tc.preset.Candidates[0])
			}
			ctx := t.Context()
			profiles := models.ModelProfiles{Profiles: []models.ModelProfile{
				{ID: "test", Name: "Test", Tiers: map[string]models.ModelTier{tc.tier: tc.preset}},
			}}
			if err := st.PutSetting(ctx, models.ModelProfilesKey, profiles); err != nil {
				t.Fatal(err)
			}
			if err := st.PutSetting(ctx, models.ModelProfileStateKey, models.ModelProfileState{Active: "test"}); err != nil {
				t.Fatal(err)
			}
			res := svc.Tool(ctx, assistant.ToolCall{
				MachineID: "hub-box", SessionID: "main-sess", Name: "task_plan",
				Arguments: json.RawMessage(`{"tasks":[{"title":"Ping","permission":"bypassPermissions","prompt":"Reply with pong","machine":"healthy-disk","cwd":"/home/dev/repo","goal":"Check task dispatch","user_requested":true,"tier":"` + tc.tier + `",` + tc.fields + `}]}`),
			})
			if tc.refuse {
				if !res.IsError || !strings.Contains(fmt.Sprint(res), "channel_unavailable: incompatible") {
					t.Fatalf("plan result = %+v, want incompatible", res)
				}
				select {
				case <-hub.starts:
					t.Fatal("incompatible plan started")
				default:
				}
				return
			}
			if res.IsError {
				t.Fatalf("task_plan failed: %+v", res)
			}
			select {
			case machine := <-hub.starts:
				if machine != "healthy-disk" {
					t.Fatalf("started on %q, want healthy-disk", machine)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("timed out waiting for task start")
			}

			hub.mu.Lock()
			raw := hub.lastStart
			hub.mu.Unlock()
			var start struct {
				Launcher string `json:"launcher"`
				Model    string `json:"model"`
				Effort   string `json:"effort"`
				Exec     struct {
					Spec proto.ExecutionSpec `json:"spec"`
				} `json:"exec"`
			}
			if err := json.Unmarshal(raw, &start); err != nil {
				t.Fatal(err)
			}
			if start.Launcher != "codex" || start.Model != "example/gpt" || start.Effort != tc.effort ||
				start.Exec.Spec.Runtime != "codex" || start.Exec.Spec.Channel != "native:codex" {
				t.Fatalf("start = %+v, want codex / native:codex / example/gpt / %s", start, tc.effort)
			}
		})
	}
}

func TestTierViewsAndSnapshotDisplayConcreteResolvedModelNames(t *testing.T) {
	svc, _, _, st := newIntegrationService(t, map[string]any{"enabled": true})
	ctx := context.Background()

	// Configure two Persona-managed launchers with concrete default models/efforts.
	if err := st.PutSetting(ctx, models.LaunchersManagedKey, []models.StoredLauncher{
		{ManagedLauncher: proto.ManagedLauncher{Name: "fast", Agent: "codex", Model: "gpt-6.2-sol", Effort: "high"}, DisplayName: "Fast"},
		{ManagedLauncher: proto.ManagedLauncher{Name: "backup", Agent: "claude", Model: "claude-sonnet-4-6", Effort: "medium"}, DisplayName: "Backup"},
	}); err != nil {
		t.Fatal(err)
	}
	// Configure an active model profile whose tier omits explicit model overrides (inheriting launcher defaults)
	// and defines a multi-candidate fallback chain.
	if err := st.PutSetting(ctx, models.ModelProfilesKey, models.ModelProfiles{
		Revision: 1,
		Profiles: []models.ModelProfile{{
			ID:   "prod",
			Name: "Production",
			Tiers: map[string]models.ModelTier{
				"dev": {
					Launcher:        "fast",
					CandidatePolicy: assistantwire.CandidatePolicyOrdered,
					Candidates: []assistantwire.TierCandidate{
						{Launcher: "fast"},
						{Launcher: "backup"},
					},
					Description: "Primary engineering lane",
				},
			},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, models.ModelProfileStateKey, models.ModelProfileState{Active: "prod"}); err != nil {
		t.Fatal(err)
	}

	// 1. GET /api/v1/model-profiles: tiers_resolved includes concrete resolved primary + fallback candidates.
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/model-profiles", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("model-profiles status = %d body = %s", rec.Code, rec.Body.String())
	}
	var mp struct {
		Profiles []struct {
			ID            string `json:"id"`
			TiersResolved map[string]struct {
				Model      string `json:"model"`
				Effort     string `json:"effort"`
				Candidates []struct {
					Launcher string `json:"launcher"`
					Model    string `json:"model"`
					Effort   string `json:"effort"`
				} `json:"candidates"`
			} `json:"tiers_resolved"`
		} `json:"profiles"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &mp); err != nil {
		t.Fatal(err)
	}
	devResolved := mp.Profiles[0].TiersResolved["dev"]
	if devResolved.Model != "gpt-6.2-sol" || devResolved.Effort != "high" {
		t.Fatalf("tiers_resolved[dev] = %+v, want gpt-6.2-sol/high", devResolved)
	}
	if len(devResolved.Candidates) != 2 || devResolved.Candidates[1].Model != "claude-sonnet-4-6" || devResolved.Candidates[1].Effort != "medium" {
		t.Fatalf("tiers_resolved[dev].candidates = %+v, want fallback claude-sonnet-4-6/medium", devResolved.Candidates)
	}

	// 2. GET /api/v1/assistant/worker-presets?machine=healthy-disk: exposes resolved_model, resolved_effort, and fallback_models.
	rec = httptest.NewRecorder()
	svc.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/worker-presets?machine=healthy-disk", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("worker-presets status = %d body = %s", rec.Code, rec.Body.String())
	}
	var wp struct {
		Presets []struct {
			Name           string   `json:"name"`
			Model          string   `json:"model"`
			ResolvedModel  string   `json:"resolved_model"`
			ResolvedEffort string   `json:"resolved_effort"`
			FallbackModels []string `json:"fallback_models"`
		} `json:"presets"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &wp); err != nil {
		t.Fatal(err)
	}
	if len(wp.Presets) != 1 || wp.Presets[0].Name != "dev" || wp.Presets[0].Model != "" ||
		wp.Presets[0].ResolvedModel != "gpt-6.2-sol" || wp.Presets[0].ResolvedEffort != "high" ||
		len(wp.Presets[0].FallbackModels) != 1 || !strings.Contains(wp.Presets[0].FallbackModels[0], "claude-sonnet-4-6") {
		t.Fatalf("worker-presets = %+v", wp.Presets)
	}

	// 3. GET /api/v1/machines/healthy-disk/launchers: picker tiers carry concrete resolved_model and fallback_models.
	rec = httptest.NewRecorder()
	svc.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/machines/healthy-disk/launchers", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("machine launchers status = %d body = %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"resolved_model":"gpt-6.2-sol"`) || !strings.Contains(rec.Body.String(), "claude-sonnet-4-6") {
		t.Fatalf("machine launchers tiers missing concrete resolved model/fallback: %s", rec.Body.String())
	}

	// 4. Assistant context snapshot (with lookup tool present) shows concrete resolved model + effort + fallback chain.
	snap := svc.Context(ctx, assistant.ContextParams{MachineID: "hub-box", SessionID: "main-sess"}).Text
	if !strings.Contains(snap, "dev (codex · gpt-6.2-sol · high / claude · claude-sonnet-4-6 · medium)") {
		t.Fatalf("assistant snapshot missing concrete tier->model mapping:\n%s", snap)
	}
}

func TestPlanAutoMachineEditAndWorkspacePreview(t *testing.T) {
	seedPlan := func(t *testing.T, st *intMemStore, id string, tasks []map[string]any) {
		t.Helper()
		raw, err := json.Marshal(tasks)
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		if err := st.CreateTaskPlan(context.Background(), db.TaskPlanRow{
			ID: id, Conversation: "main-sess", State: "open", Tasks: raw, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("workspace_preview_accepts_empty_and_auto_machine_and_rejects_local_bound", func(t *testing.T) {
		svc, _, _, st := newIntegrationService(t, map[string]any{"enabled": true})
		seedPlan(t, st, "plan_empty_machine", []map[string]any{{
			"title": "Auto task", "prompt": "Run checks", "cwd": "/work/repo",
			"machine": "", "readonly": true, "role": "worker",
		}})
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/plan_empty_machine/workspace-preview", strings.NewReader(`{"tasks":[{}]}`))
		svc.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("empty-machine workspace preview = %d %s, want 200", rec.Code, rec.Body.String())
		}

		seedPlan(t, st, "plan_switch_auto", []map[string]any{{
			"title": "Switchable", "prompt": "Run checks", "cwd": "/work/repo",
			"machine": "low-disk", "readonly": true, "role": "worker",
			"workspace":          map[string]any{"existing": "/work/repo"},
			"workspace_inferred": true,
			"workspace_resolved": map[string]any{"machine": "low-disk", "path": "/work/repo"},
		}})
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/plan_switch_auto/workspace-preview", strings.NewReader(`{"tasks":[{"machine":"auto"}]}`))
		svc.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("auto workspace preview = %d %s, want 200", rec.Code, rec.Body.String())
		}
		var previewResp struct {
			Plan struct {
				Tasks []struct {
					Machine           string `json:"machine"`
					WorkspaceResolved any    `json:"workspace_resolved"`
				} `json:"tasks"`
			} `json:"plan"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &previewResp); err != nil {
			t.Fatal(err)
		}
		if len(previewResp.Plan.Tasks) != 1 || previewResp.Plan.Tasks[0].Machine != "" || previewResp.Plan.Tasks[0].WorkspaceResolved != nil {
			t.Fatalf("auto preview did not clear machine/workspace_resolved: %s", rec.Body.String())
		}

		seedPlan(t, st, "plan_local_existing", []map[string]any{{
			"title": "Pinned checkout", "prompt": "Edit local checkout", "cwd": "/work/repo",
			"machine": "low-disk", "readonly": false, "role": "worker",
			"workspace": map[string]any{"existing": "/work/repo"},
		}})
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/plan_local_existing/workspace-preview", strings.NewReader(`{"tasks":[{"machine":"auto"}]}`))
		svc.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("local-bound auto preview = %d %s, want 400", rec.Code, rec.Body.String())
		}
	})

	t.Run("start_with_machine_auto_enters_auto_placement_queue_and_picks_healthy_disk", func(t *testing.T) {
		svc, hub, _, st := newIntegrationService(t, map[string]any{"enabled": true})
		seedPlan(t, st, "plan_auto_start", []map[string]any{{
			"title": "Portable check", "prompt": "Inspect repo", "cwd": "/home/dev/repo",
			"machine": "low-disk", "machine_policy": "fixed", "readonly": true, "role": "worker",
			"workspace":          "none",
			"workspace_resolved": map[string]any{"machine": "low-disk", "path": "/home/dev/repo"},
			"reroute":            map[string]any{"from_machine": hub.devices[0].ID, "to_machine": "low-disk", "reason": "stale"},
		}})
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/plan_auto_start/start", strings.NewReader(`{"tasks":[{"machine":"auto"}]}`))
		svc.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("start with machine=auto = %d %s, want 200", rec.Code, rec.Body.String())
		}
		select {
		case startedMachine := <-hub.starts:
			if startedMachine != "healthy-disk" {
				t.Fatalf("auto placement picked %q, want healthy-disk", startedMachine)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for auto-placed start")
		}
	})

	t.Run("start_with_machine_auto_rejects_local_bound_and_omitted_machine_keeps_original", func(t *testing.T) {
		svc, hub, _, st := newIntegrationService(t, map[string]any{"enabled": true})
		seedPlan(t, st, "plan_local_start", []map[string]any{{
			"title": "Pinned checkout", "prompt": "Inspect local checkout", "cwd": "/work/repo",
			"machine": "low-disk", "readonly": true, "role": "worker",
			"workspace": map[string]any{"existing": "/work/repo"},
		}})
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/plan_local_start/start", strings.NewReader(`{"tasks":[{"machine":"auto"}]}`))
		svc.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("local-bound auto start = %d %s, want 400", rec.Code, rec.Body.String())
		}

		// Legacy client omitting machine keeps the originally assigned machine.
		seedPlan(t, st, "plan_legacy_start", []map[string]any{{
			"title": "Legacy edit", "prompt": "Inspect repo", "cwd": "/home/dev/repo",
			"machine": "low-disk", "readonly": true, "role": "worker",
			"workspace": "none",
		}})
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/plan_legacy_start/start", strings.NewReader(`{"tasks":[{"title":"Legacy renamed"}]}`))
		svc.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("legacy start = %d %s, want 200", rec.Code, rec.Body.String())
		}
		select {
		case startedMachine := <-hub.starts:
			if startedMachine != "low-disk" {
				t.Fatalf("legacy omitted machine changed target to %q, want low-disk", startedMachine)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for legacy start")
		}
	})
}
