package assistant

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/settings/timezone"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Test helpers of the models tests that tests in other files also use. A testkit_*_test.go file
// holds helpers only (no Test, Benchmark, Fuzz or Example functions) and carries no shard
// build tag, so every shard build of this package compiles it.

// LatestModelRouting answers a to-do's latest active model_routing row from the rows written so far, as the database
// does (candidate_keep.go taskKeep).
func (m *memStore) LatestModelRouting(_ context.Context, todo string) (*db.ModelRoutingRow, error) {
	routing := m.ModelRoutings()
	for i := len(routing) - 1; i >= 0; i-- {
		if r := routing[i]; r.Active && r.TodoID == todo {
			return &r, nil
		}
	}
	return nil, nil
}
func paceAt(now time.Time, label string, minutes int, elapsed time.Duration, used float64, model string) proto.UsageWindow {
	reset := now.Add(time.Duration(minutes)*time.Minute - elapsed)
	return proto.UsageWindow{Label: label, WindowMinutes: minutes, UsedPercent: used, ResetsAt: &reset, Model: model}
}

// routingRig is a manager with two machines, a settings store and a fleet fake whose usage, capacity and gateway
// inventory a test controls.
func routingRig(t *testing.T) (*Service, *fleetDevs) {
	t.Helper()
	f := newFakeHub()
	f.devices = []Device{
		{ID: "m1", Name: "m1", Home: "/home/me", Online: true, Reachable: true},
		{ID: "m2", Name: "m2", Home: "/home/me", Online: true, Reachable: true},
	}
	d := newFleetDevs()
	d.add("m1", "m1")
	d.add("m2", "m2")
	st := &memStore{}
	return New(Options{Hub: f, Store: func() Store { return st }, Logf: t.Logf, Devices: d}), d
}

// putRcLaunchers stores machine → launchers as the last-seen rc-file list (launchers.zshrc).
func putRcLaunchers(t *testing.T, s *Service, seen map[string][]proto.Launcher) {
	t.Helper()
	if err := s.models().PutSetting(context.Background(), models.LaunchersZshrcKey, seen); err != nil {
		t.Fatal(err)
	}
}

const fallbackRouteError = "API Error: 404 model fallback-model not available at the upstream"

func refusalFallback() *proto.ModelRefusal {
	return &proto.ModelRefusal{Subtype: "model_refusal_fallback", OriginalModel: "primary-model",
		FallbackModel: "fallback-model", Category: "synthetic-policy", Scope: "session"}
}

// startConv is an app's POST /api/v1/assistant/conversations in English: its status, the new session, and its pick.
func startConv(t *testing.T, s *Service, body string) (int, proto.Session) {
	t.Helper()
	r := appRequest(t, s, "POST", "/api/v1/assistant/conversations", body, "en")
	var out struct {
		Session proto.Session `json:"session"`
	}
	_ = json.Unmarshal(r.Body.Bytes(), &out)
	if r.Code != 200 {
		t.Logf("start: %d %s", r.Code, r.Body.String())
	}
	return r.Code, out.Session
}

// pickFixture is mainChatFixture with the main conversation "main" and a side conversation "side" (on cx) on "server",
// Model configuration › Main chat on gw, and two more providers: "far", kept off every computer, and "own", which
// skips computers with their own Claude Code sign-in (as "server" has).
func pickFixture(t *testing.T) (*Service, *fakeHub) {
	t.Helper()
	s, f := mainChatFixture(t)
	putLaunchers(t, s,
		models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw", BaseURL: "https://gw.example", Model: "m1"}},
		models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "codex-gw", Agent: "codex", BaseURL: "https://gw.example/v1", Model: "gpt"}},
		models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "far", BaseURL: "https://far.example", Model: "m2"}, Share: models.ShareNone},
		models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "own", BaseURL: "https://own.example", Model: "m3", OwnService: proto.OwnServiceSkip}})
	f.ownServices = map[string]proto.OwnServiceState{"server/claude": {Agent: "claude", Known: true, Own: true}}
	setModel(t, s, "assistant", ModelBinding{Provider: "launcher.gw"})
	setSettings(t, s, func(v *Settings) { v.Main = "main" })
	f.setSessions("server", proto.Session{SessionID: "main", Assistant: true, Launcher: "claude"}, // native: its picks stay in its profile
		proto.Session{SessionID: "side", Assistant: true, Launcher: "cx", Model: "gpt-5"},
		proto.Session{SessionID: "agent", Launcher: "claude"})
	return s, f
}

// appRequest is an app's request as the hub relays it (http.request), in lang.
func appRequest(t *testing.T, s *Service, method, path, body, lang string) *httptest.ResponseRecorder {
	t.Helper()
	path, query, _ := strings.Cut(path, "?")
	res, err := serveHTTP(context.Background(), s, assistantwire.HTTPRequest{Method: method, Path: path, Query: query, Body: []byte(body),
		Header: map[string][]string{"Accept-Language": {lang}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	w.Code = res.Status
	w.Body.Write(res.Body)
	return w
}

// putPick is an app's PUT …/model in English.
func putPick(t *testing.T, s *Service, sid, body string) *httptest.ResponseRecorder {
	t.Helper()
	return appRequest(t, s, "PUT", "/api/v1/assistant/conversations/"+sid+"/model", body, "en")
}

// errorBody is an error answer's code and words.
func errorBody(t *testing.T, r *httptest.ResponseRecorder) (code, msg string) {
	t.Helper()
	var b struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(r.Body.Bytes(), &b); err != nil {
		t.Fatalf("%d %s: %v", r.Code, r.Body.String(), err)
	}
	return b.Code, b.Error
}
func send(t *testing.T, s *Service, sid string, params map[string]any) (map[string]any, error) {
	t.Helper()
	params["text"] = "hi"
	return s.SendParams(context.Background(), SendParams{MachineID: "server", SessionID: sid, Lang: "en", Params: params})
}

func managedProfileService(t *testing.T) (*Service, *fakeHub, *downStore) {
	t.Helper()
	s, f, st := modelService(t)
	profileToolsDevices(s)
	putLaunchers(t, s, models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw", Model: "live-main", SmallModel: "live-small", Effort: "low"}})
	return s, f, st
}
func managedBusinessSnapshot(t *testing.T, s *Service, st *downStore) map[string]string {
	t.Helper()
	values, _ := profileStoreSnapshot(st.memStore)
	keys := []string{models.ModelProfilesKey, models.ModelProfileStateKey, models.LaunchersManagedKey, settingsKey}
	for _, id := range models.ModelCategoryIDs {
		keys = append(keys, models.ModelRecordKey(id))
	}
	out := map[string]string{}
	for _, key := range keys {
		out[key] = string(values[key])
	}
	return out
}
func runManagedProfileTool(t *testing.T, s *Service, name string, args any, allow bool, check func(proto.Interaction), beforeAnswer func(), expectNotPending ...bool) proto.ToolResult {
	t.Helper()
	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- s.Tool(context.Background(), ToolCall{Name: name, Arguments: json.RawMessage(managedJSON(t, args)), MachineID: "server", SessionID: "main"})
	}()
	card, ok := awaitCard(s)
	if !ok {
		t.Fatal("no approval card")
	}
	if check != nil {
		check(card)
	}
	if beforeAnswer != nil {
		beforeAnswer()
	}
	raw, _ := json.Marshal(proto.Resolution{Allow: &allow})
	if _, err := s.Action(context.Background(), Action{Op: "answer", InteractionID: card.ID, Answer: raw}); slices.Contains(expectNotPending, true) != errors.Is(err, cardanswer.ErrNotPending) || (!slices.Contains(expectNotPending, true) && err != nil) {
		t.Fatal(err)
	}
	select {
	case result := <-done:
		return result
	case <-time.After(5 * time.Second):
		t.Fatal("approved model-profile tool did not finish")
		return proto.ToolResult{}
	}
}
func managedJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
func managedToolText(t *testing.T, result proto.ToolResult) string {
	t.Helper()
	if result.IsError || len(result.Content) != 1 {
		t.Fatalf("tool result: %+v", result)
	}
	return result.Content[0].Text
}
func managedProfile(t *testing.T, s *Service, id string) models.ModelProfileView {
	t.Helper()
	view := profilesOf(t, s)
	i := slices.IndexFunc(view.Profiles, func(p models.ModelProfileView) bool { return p.ID == id })
	if i < 0 {
		t.Fatalf("profile %s missing from %+v", id, view.Profiles)
	}
	return view.Profiles[i]
}

// profileTaskStore adds only the plan operations needed by task dispatch to the existing settings fake.
type profileTaskStore struct {
	*memStore
	planMu  sync.Mutex
	plans   map[string]db.TaskPlanRow
	feed    []db.FeedRow
	failKey string // the setting whose reads fail ("": none)
}

func (st *profileTaskStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if st.failKey != "" && key == st.failKey {
		return false, errors.New("simulated store outage")
	}
	return st.memStore.Setting(ctx, key, out)
}

func (st *profileTaskStore) CreateTaskPlan(_ context.Context, p db.TaskPlanRow) error {
	st.planMu.Lock()
	defer st.planMu.Unlock()
	p.Tasks = slices.Clone(p.Tasks)
	st.plans[p.ID] = p
	return nil
}
func (st *profileTaskStore) TaskPlan(_ context.Context, id string) (*db.TaskPlanRow, error) {
	st.planMu.Lock()
	defer st.planMu.Unlock()
	p, ok := st.plans[id]
	if !ok {
		return nil, db.ErrTaskPlanNotFound
	}
	p.Tasks = slices.Clone(p.Tasks)
	return &p, nil
}
func (st *profileTaskStore) TaskPlansByID(_ context.Context, ids []string) ([]db.TaskPlanRow, error) {
	st.planMu.Lock()
	defer st.planMu.Unlock()
	return memPlansByID(st.plans, ids), nil
}
func (st *profileTaskStore) UpdateTaskPlan(_ context.Context, id, from, to string, tasks json.RawMessage, at time.Time) (bool, error) {
	st.planMu.Lock()
	defer st.planMu.Unlock()
	p, ok := st.plans[id]
	if !ok || p.State != from {
		return false, nil
	}
	p.State, p.Tasks, p.UpdatedAt = to, slices.Clone(tasks), at
	st.plans[id] = p
	return true, nil
}
func (st *profileTaskStore) AppendFeed(_ context.Context, row db.FeedRow) error {
	st.planMu.Lock()
	defer st.planMu.Unlock()
	row.Body = slices.Clone(row.Body)
	st.feed = append(st.feed, row)
	return nil
}
func (st *profileTaskStore) Feed(_ context.Context, conversation string, since time.Time, limit int) ([]db.FeedRow, error) {
	st.planMu.Lock()
	defer st.planMu.Unlock()
	var out []db.FeedRow
	for _, row := range st.feed {
		if row.Conversation != conversation || (!since.IsZero() && !row.At.After(since)) {
			continue
		}
		cp := row
		cp.Body = slices.Clone(row.Body)
		out = append(out, cp)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}
func (st *profileTaskStore) FeedItem(_ context.Context, id string) (*db.FeedRow, error) {
	st.planMu.Lock()
	defer st.planMu.Unlock()
	for _, row := range st.feed {
		if row.ID == id {
			cp := row
			cp.Body = slices.Clone(row.Body)
			return &cp, nil
		}
	}
	return nil, nil
}

func profileMCPCall(t *testing.T, s *Service, session, name string, args any, assistant, guest bool) proto.ToolResult {
	t.Helper()
	return privacyRequest(t, s, "server", "mcp.call", map[string]any{"session_id": session, "name": name, "args": args, "assistant": assistant, "guest": guest}).(proto.ToolResult)
}
func requireProfileMCP(t *testing.T, s *Service, name string, args any, out any) {
	t.Helper()
	res := profileMCPCall(t, s, "main", name, args, true, false)
	if res.IsError || len(res.Content) != 1 {
		t.Fatalf("%s: %+v", name, res)
	}
	if out != nil {
		if err := json.Unmarshal([]byte(res.Content[0].Text), out); err != nil {
			t.Fatalf("%s: %v: %s", name, err, res.Content[0].Text)
		}
	}
}
func profileToolsDevices(s *Service) *fleetDevs {
	d := newFleetDevs()
	d.add("server", "Server")
	d.setSessions("server", []proto.Session{{SessionID: "main", Cwd: "/home/u/.persona/assistant"},
		{SessionID: "ordinary", Cwd: "/code/app", PaneID: "pane-1"}})
	s.devs = d
	return d
}
func newProfileTaskService(t *testing.T) (*Service, *fakeHub, *profileTaskStore) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.sessions["box"] = nil
	f.ownModels = true
	f.settings = &Settings{MachineID: "server", Zone: timezone.Named("UTC")}
	st := &profileTaskStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}
	s := newServiceOn(t, f, st)
	d := profileToolsDevices(s)
	d.add("box", "Box")
	ps := models.ModelProfiles{Revision: 1, Profiles: []models.ModelProfile{
		{ID: "economy", Name: "Economy", Tiers: map[string]models.ModelTier{"standard": {Launcher: "claude", Model: "test-economy", Effort: "low"}}},
		{ID: "performance", Name: "Performance", Tiers: map[string]models.ModelTier{"standard": {Launcher: "codex", Model: "test-performance", Effort: "high"}}},
		{ID: "empty", Name: "Empty"},
	}}
	if err := st.PutSetting(context.Background(), models.ModelProfilesKey, ps); err != nil {
		t.Fatal(err)
	}
	requireProfileMCP(t, s, "model_profile_switch", map[string]any{"id": "economy"}, nil)
	return s, f, st
}
func dispatchProfilePlan(t *testing.T, s *Service, st *profileTaskStore, task PlanTask) *TaskPlan {
	t.Helper()
	res := profileMCPCall(t, s, "main", "task_plan", map[string]any{"tasks": []PlanTask{task}}, true, false)
	if res.IsError {
		t.Fatalf("task_plan: %+v", res)
	}
	st.planMu.Lock()
	var id string
	for key := range st.plans {
		id = key
	}
	n := len(st.plans)
	st.planMu.Unlock()
	if n != 1 {
		t.Fatalf("task_plan stored %d plans", n)
	}
	p, err := s.loadPlan(context.Background(), id)
	if err != nil || p.State != planOpen || len(p.Tasks) != 1 {
		t.Fatalf("task_plan: %+v err=%v", p, err)
	}
	return p
}
func profilePlanTask() PlanTask {
	return PlanTask{Title: "Fix the login crash", Prompt: "Fix the login crash and verify the change", Role: "worker", Machine: "box", Cwd: "/code/app", Tier: "standard", Permission: "bypassPermissions"}
}
func (s *Service) testResolve(ctx context.Context, in assistantwire.LaunchDraftInput, skipDefaults bool) (assistantwire.ResolvedLaunchWire, *models.TierPick, error) {
	return s.models().ResolveLaunch(ctx, models.LaunchResolveReq{
		Draft: in, DraftFn: launchadapt.DraftFromAgentStart, SkipModelDefaults: skipDefaults, AllowUnlistedMachine: true, SkipPresenceCheck: true,
		Caller: assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
	})
}
func profileNodeStarts(f *fakeHub) []DeviceCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var calls []DeviceCall
	for _, call := range f.calls {
		if call.Method == DeviceSessionStart {
			calls = append(calls, call)
		}
	}
	return calls
}
func profileStoreSnapshot(st *memStore) (map[string][]byte, int) {
	return maps.Clone(st.RawPrefix("")), st.Puts()
}
func requireProfileStoreUnchanged(t *testing.T, st *memStore, values map[string][]byte, puts int) {
	t.Helper()
	got, n := profileStoreSnapshot(st)
	if !reflect.DeepEqual(got, values) || n != puts {
		t.Fatalf("failed or no-op operation changed stored settings: writes %d -> %d", puts, n)
	}
}

// memOver is memStore with some methods replaced, the shared type of the tests' slow, failing or watched memory stores
// (each type that embeds memStore costs the test binary a compiled wrapper per method): a func field set runs instead of
// the method of its name, and passes through by calling the memStore itself; a nil one runs memStore's own.
type memOver struct {
	*memStore
	setting                func(ctx context.Context, key string, out any) (bool, error)
	putSetting             func(ctx context.Context, key string, v any) error
	putSettings            func(ctx context.Context, values map[string]any) error
	insertChannelAdmission func(ctx context.Context, row db.ChannelAdmission, settings map[string]any) (int64, error)
	feedByRef              func(ctx context.Context, ref string, kinds []string, limit int) ([]db.FeedRow, error)
	feedConversations      func(ctx context.Context, refs, kinds []string) (map[string][]string, error)
}

func (o *memOver) Setting(ctx context.Context, key string, out any) (bool, error) {
	if o.setting != nil {
		return o.setting(ctx, key, out)
	}
	return o.memStore.Setting(ctx, key, out)
}
func (o *memOver) PutSetting(ctx context.Context, key string, v any) error {
	if o.putSetting != nil {
		return o.putSetting(ctx, key, v)
	}
	return o.memStore.PutSetting(ctx, key, v)
}
func (o *memOver) PutSettings(ctx context.Context, values map[string]any) error {
	if o.putSettings != nil {
		return o.putSettings(ctx, values)
	}
	return o.memStore.PutSettings(ctx, values)
}
func (o *memOver) InsertChannelAdmission(ctx context.Context, row db.ChannelAdmission, settings map[string]any) (int64, error) {
	if o.insertChannelAdmission != nil {
		return o.insertChannelAdmission(ctx, row, settings)
	}
	return o.memStore.InsertChannelAdmission(ctx, row, settings)
}
func (o *memOver) FeedByRef(ctx context.Context, ref string, kinds []string, limit int) ([]db.FeedRow, error) {
	if o.feedByRef != nil {
		return o.feedByRef(ctx, ref, kinds, limit)
	}
	return o.memStore.FeedByRef(ctx, ref, kinds, limit)
}
func (o *memOver) FeedConversations(ctx context.Context, refs, kinds []string) (map[string][]string, error) {
	if o.feedConversations != nil {
		return o.feedConversations(ctx, refs, kinds)
	}
	return o.memStore.FeedConversations(ctx, refs, kinds)
}
func profilesOf(t *testing.T, s *Service) models.ModelProfilesView {
	t.Helper()
	v, err := s.models().ModelProfilesView(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return v
}
func storeProfiles(t *testing.T, st *downStore, profiles ...models.ModelProfile) {
	t.Helper()
	if err := st.PutSetting(context.Background(), models.ModelProfilesKey, models.ModelProfiles{Revision: 1, Profiles: profiles}); err != nil {
		t.Fatal(err)
	}
}
func rpcCode(err error) string { return codeOf(err) }

// usageStore keeps the counted calls in memory, added up by purpose as db.DB does.
type usageStore struct {
	*downStore
	mu    sync.Mutex
	calls []db.ModelCall
	wait  func(context.Context) error // runs first in each AddModelCall, failing it with its error (nil: none)
}

func (u *usageStore) AddModelCall(ctx context.Context, _ time.Time, c db.ModelCall) error {
	if u.wait != nil {
		if err := u.wait(ctx); err != nil {
			return err
		}
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.calls = append(u.calls, c)
	return nil
}
func (u *usageStore) ModelUsageByPurpose(context.Context, time.Time, int) (map[string]db.ModelUsage, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	out := map[string]db.ModelUsage{}
	for _, c := range u.calls {
		v := out[c.Purpose]
		v.Calls++
		if c.Failed {
			v.Failures++
		}
		v.InputTokens += c.InputTokens
		v.OutputTokens += c.OutputTokens
		v.CacheReadInputTokens += c.CacheReadInputTokens
		v.CacheCreationInputTokens += c.CacheCreationInputTokens
		out[c.Purpose] = v
	}
	return out, nil
}

func externalTestLauncher() proto.Launcher {
	e := &proto.ExternalLauncher{AdapterID: "sample-adapter", ExternalTarget: proto.ExternalTarget{
		ID: "sample-target", Name: "Sample connection", Engine: "claude-code", Revision: "recipe-one",
		Capabilities:    proto.ExternalCapabilities{Contexts: []string{"main-chat"}, Runtimes: []string{"cli"}, Platforms: []string{"posix"}},
		CredentialState: "configured",
		Models:          []proto.AgentModel{{ID: "vendor/model-one", Name: "First model", Default: true}, {ID: "vendor/model-two", Name: "Second model"}},
	}}
	return proto.Launcher{Name: proto.ExternalLauncherName(e.AdapterID, e.ID), Source: proto.ExternalLauncherSource,
		Agent: "claude", Assistant: true, External: e}
}
func externalPickFixture(t *testing.T) (*Service, *fakeHub, proto.Launcher) {
	t.Helper()
	s, f := pickFixture(t)
	l := externalTestLauncher()
	f.mu.Lock()
	f.launcherList = append(f.launcherList, l)
	f.devices = []Device{{ID: "server", Name: "Computer", Online: true, Reachable: true, ExternalInventory: true}}
	f.agentModels = map[string][]proto.AgentModel{l.Name: l.External.Models}
	f.mu.Unlock()
	return s, f, l
}
func pickExternal(t *testing.T, s *Service, l proto.Launcher, model string) models.ModelPick {
	t.Helper()
	r := putPick(t, s, "main", fmt.Sprintf(`{"launcher":%q,"model":%q}`, l.Name, model))
	if r.Code != 200 {
		t.Fatalf("external pick: %d %s", r.Code, r.Body.String())
	}
	pick, ok := s.models().ModelPickOf(t.Context(), "server", "main")
	if !ok {
		t.Fatal("external pick was not kept")
	}
	return pick
}

// The alias every hide case imports from m1 ("Laptop"): its own gateway and key.
var hideAlias = models.ZshrcAlias{Alias: "acc", Command: "claude", File: "~/.bashrc", Env: map[string]string{
	"ANTHROPIC_BASE_URL": "https://a.example.com", "ANTHROPIC_API_KEY": importKeyA, "ANTHROPIC_MODEL": "a1"}}

// hideTestHub is an import hub with three computers: the assistant's (server), m1 (Laptop, imported from)
// and m2 (Studio); rc are their rc-file launchers. The other computers have no aliases of their own.
func hideTestHub(t *testing.T, aliases []models.ZshrcAlias, rc map[string][]proto.Launcher) (*Service, http.Handler) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.ownModels = true
	s := newServiceOn(t, f, &downStore{memStore: &memStore{}})
	f.devices = []Device{{ID: "server", Name: "server", Online: true, Reachable: true}, {ID: "m1", Name: "Laptop", Online: true, Reachable: true},
		{ID: "m2", Name: "Studio", Online: true, Reachable: true}}
	for _, d := range f.devices {
		f.sessions[d.ID] = nil // a node answers there
	}
	f.zshrc = rc
	var mu sync.Mutex
	old := models.ZshrcAliases
	underLock := 0
	models.ZshrcAliases = func(_ context.Context, _ *models.Component, machine string) ([]models.ZshrcAlias, error) {
		if machine == "m1" {
			return aliases, nil
		}
		// No node is asked while the configuration lock is held (the import asks before it takes the lock).
		free := s.models().ModelsConfigState().Mu.TryLock()
		if free {
			s.models().UnlockModels()
		}
		mu.Lock()
		if !free {
			underLock++
		}
		mu.Unlock()
		return nil, nil
	}
	t.Cleanup(func() {
		models.ZshrcAliases = old
		if underLock > 0 {
			t.Errorf("%d computers were asked for their aliases under the configuration lock", underLock)
		}
	})
	return s, s
}
func sealedKey(t *testing.T, s *Service, key string) string {
	t.Helper()
	sealed, err := s.models().SealKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return sealed
}

// settingsFaultStore is a memStore that counts reads by key, fails reads of failRead, can fail the second individual
// write (and every batch write with it), and runs onRead before a read is answered.
type settingsFaultStore struct {
	*memStore
	mu            sync.Mutex
	reads         map[string]int
	prefixReads   int
	failRead      string
	failPrefix    error
	failSecondPut bool
	putCalls      int
	onRead        func(st *settingsFaultStore, key string, n int)
}

func newSettingsFaultStore() *settingsFaultStore {
	return &settingsFaultStore{memStore: &memStore{}, reads: map[string]int{}}
}
func (st *settingsFaultStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	st.mu.Lock()
	st.reads[key]++
	n, hook := st.reads[key], st.onRead
	st.mu.Unlock()
	if hook != nil {
		hook(st, key, n)
	}
	st.mu.Lock()
	failRead := st.failRead
	st.mu.Unlock()
	if key == failRead {
		return false, errors.New("database unavailable")
	}
	return st.memStore.Setting(ctx, key, out)
}
func (st *settingsFaultStore) SettingsPrefix(ctx context.Context, prefix string) (map[string]json.RawMessage, error) {
	st.mu.Lock()
	st.prefixReads++
	fail := st.failPrefix
	st.mu.Unlock()
	if fail != nil {
		return nil, fail
	}
	return st.memStore.SettingsPrefix(ctx, prefix)
}
func (st *settingsFaultStore) PutSetting(ctx context.Context, key string, value any) error {
	st.mu.Lock()
	fail := false
	if st.failSecondPut {
		st.putCalls++
		fail = st.putCalls == 2
	}
	st.mu.Unlock()
	if fail {
		return errors.New("database unavailable")
	}
	return st.memStore.PutSetting(ctx, key, value)
}
func (st *settingsFaultStore) PutSettings(ctx context.Context, values map[string]any) error {
	st.mu.Lock()
	failSecondPut := st.failSecondPut
	st.mu.Unlock()
	if failSecondPut {
		return errors.New("database unavailable")
	}
	return st.memStore.PutSettings(ctx, values)
}
func (st *settingsFaultStore) setFailRead(key string) {
	st.mu.Lock()
	st.failRead = key
	st.mu.Unlock()
}
func (st *settingsFaultStore) setFailPrefix(err error) {
	st.mu.Lock()
	st.failPrefix = err
	st.mu.Unlock()
}
func (st *settingsFaultStore) setFailSecondPut(v bool) {
	st.mu.Lock()
	st.failSecondPut = v
	st.mu.Unlock()
}
func (st *settingsFaultStore) setOnRead(fn func(st *settingsFaultStore, key string, n int)) {
	st.mu.Lock()
	st.onRead = fn
	st.mu.Unlock()
}

// Fake aliases only: no real gateway, key or header.
const (
	importKeyA   = "sk-test-import-a"
	importKeyB   = "sk-test-import-b"
	importHeader = "X-Test-Secret: hdr-test-value"
)

// Values only an import's secrets hold: none may reach a preview or an answer.
const (
	importEnvSecret   = "env-test-secret-value"
	importProxySecret = "proxy-test-password"
)

var importAliases = []models.ZshrcAlias{
	{Alias: "gcc", Command: "claude", File: "~/.bashrc", Env: map[string]string{"ANTHROPIC_BASE_URL": "https://gw.example.com", "ANTHROPIC_API_KEY": importKeyA,
		"ANTHROPIC_MODEL": "glm-5", "ANTHROPIC_CUSTOM_HEADERS": importHeader, "DISABLE_TELEMETRY": "1",
		"CLAUDE_CODE_MAX_OUTPUT_TOKENS": "64000", "GATEWAY_LABEL": "team blue", "AWS_SECRET_ACCESS_KEY": importEnvSecret,
		"HTTPS_PROXY": "http://user:" + importProxySecret + "@proxy.example.com:8080", "EXTRA_MARK": importEnvSecret + "-kept"}},
	{Alias: "gcc2", Command: "claude", Env: map[string]string{"ANTHROPIC_BASE_URL": "https://gw.example.com", "ANTHROPIC_API_KEY": importKeyA,
		"ANTHROPIC_MODEL": "glm-air"}},
	{Alias: "kcc", Command: "claude", Env: map[string]string{"ANTHROPIC_BASE_URL": "https://k.example.com", "ANTHROPIC_AUTH_TOKEN": importKeyB,
		"ANTHROPIC_MODEL": "kimi-k3[1m]"}},
}

// scopeService has three computers: "server" (the assistant's), "mac", and "work" (carrying legacy WorkMachines metadata).
func scopeService(t *testing.T) (*Service, *fakeHub) {
	t.Helper()
	s, f, _ := modelService(t)
	f.sessions["mac"], f.sessions["work"] = nil, nil
	f.hello.Assistant.WorkMachines = []string{"work"}
	f.catalogNodes = true
	return s, f
}
func addProvider(t *testing.T, s *Service, body string) models.LauncherView {
	t.Helper()
	r := request(s, "POST", "/api/v1/launchers", body)
	if r.Code != http.StatusOK {
		t.Fatalf("add: %d %s", r.Code, r.Body)
	}
	var out struct {
		Launcher models.LauncherView `json:"launcher"`
	}
	if err := json.Unmarshal(r.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Launcher
}
func pull(t *testing.T, s *Service, machine, name string, own *proto.OwnServiceState) (proto.ManagedLauncher, error) {
	t.Helper()
	params := map[string]any{"name": name}
	if own != nil {
		params["own_service"] = own
	}
	raw, _ := json.Marshal(params)
	out, handled, err := s.NodeAnswer(context.Background(), machine, models.NodeLaunchersPull, raw)
	if !handled {
		t.Fatal("launchers.pull not answered by the assistant")
	}
	if err != nil {
		return proto.ManagedLauncher{}, err
	}
	return out.(map[string]any)["launcher"].(proto.ManagedLauncher), nil
}
func codeOf(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

// pickerOf is GET /api/v1/machines/{machine}/launchers?purpose=purpose: what New Agent's picker lists, and what it
// shows off with why.
func pickerOf(t *testing.T, s *Service, machine, purpose string) picker {
	t.Helper()
	path := "/api/v1/machines/" + machine + "/launchers"
	if purpose != "" {
		path += "?purpose=" + purpose
	}
	r := request(s, "GET", path, "")
	if r.Code != http.StatusOK {
		t.Fatalf("%s: %d %s", path, r.Code, r.Body)
	}
	var out picker
	if err := json.Unmarshal(r.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

type picker struct {
	Launchers   []proto.Launcher             `json:"launchers"`
	Unavailable []models.UnavailableLauncher `json:"unavailable"`
}

func (p picker) names() []string {
	var out []string
	for _, l := range p.Launchers {
		out = append(out, l.Name)
	}
	return out
}

type memLogicalStore struct {
	Store
	mu    sync.Mutex
	convs map[[2]string]*db.LogicalConversation
}

func newMemLogicalFixture(t *testing.T, active logwire.Segment) (*Service, *fakeHub, *memLogicalStore) {
	t.Helper()
	s, f := pickFixture(t)
	st := &memLogicalStore{
		Store: s.store(),
		convs: map[[2]string]*db.LogicalConversation{
			{"server", "main"}: {
				MachineID: "server", SessionID: "main", Epoch: 2,
				Segments: []logwire.Segment{reloadSegment("one", 1, "main", "claude", "claude", "retired"), active},
			},
		},
	}
	svc := newServiceOn(t, f, st)
	f.mu.Lock()
	f.known["main"] = true
	f.known[active.SessionID] = true
	agent, source, _ := strings.Cut(active.Engine, "|runtime:") // the computer has the launcher the active segment runs
	f.launcherList = append(f.launcherList, proto.Launcher{Name: active.Launcher, Source: source, Agent: agent, Assistant: true})
	f.mu.Unlock()
	return svc, f, st
}

// reloadSegment builds a segment on "server". Tests can set the model and effort on the result.
func reloadSegment(id string, ordinal int, session, engine, launcher, state string) logwire.Segment {
	return logwire.Segment{ID: id, Ordinal: ordinal, MachineID: "server", SessionID: session, Engine: engine, Launcher: launcher, State: state}
}
func (m *memLogicalStore) LogicalConversation(_ context.Context, machine, session string) (*db.LogicalConversation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.convs[[2]string{machine, session}]
	if c == nil {
		return nil, nil
	}
	cp := *c
	cp.Segments = append([]logwire.Segment(nil), c.Segments...)
	return &cp, nil
}
func (m *memLogicalStore) LogicalConversations(_ context.Context) ([]db.LogicalConversation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]db.LogicalConversation, 0, len(m.convs))
	for _, c := range m.convs {
		cp := *c
		cp.Segments = append([]logwire.Segment(nil), c.Segments...)
		out = append(out, cp)
	}
	return out, nil
}
func (m *memLogicalStore) AdoptConversationAliases(context.Context, string, string, string, string, string, string, []string) error {
	return nil
}
func (m *memLogicalStore) CheckConversationEpoch(ctx context.Context, machine, session string, _ int64) (*db.LogicalConversation, error) {
	c, err := m.LogicalConversation(ctx, machine, session)
	if err == nil && c == nil {
		err = db.ErrConversationEpoch
	}
	return c, err
}
func (m *memLogicalStore) AcquireConversationLease(ctx context.Context, req db.ConversationLeaseRequest) (*db.ConversationLease, *db.LogicalConversation, error) {
	if req.RequireDrained {
		return nil, nil, db.ErrConversationSwitchBusy
	}
	c, err := m.CheckConversationEpoch(ctx, req.Machine, req.Session, req.Epoch)
	if err != nil {
		return nil, nil, err
	}
	return memConversationLease(req), c, nil
}
func (m *memLogicalStore) RenewConversationLease(_ context.Context, l *db.ConversationLease, ttl time.Duration) (time.Time, error) {
	return time.Now().Add(ttl), nil
}
func (m *memLogicalStore) ReleaseConversationLease(context.Context, *db.ConversationLease) error {
	return nil
}
func (m *memLogicalStore) BeginConversationSwitch(context.Context, string, string, db.ConversationSwitch) error {
	return nil
}
func (m *memLogicalStore) PrepareConversationSegment(context.Context, string, string, string, logwire.Segment, db.SegmentRoute, int) error {
	return nil
}
func (m *memLogicalStore) ActivateConversationSegment(context.Context, string, string, string, int64) error {
	return nil
}
func (m *memLogicalStore) ConversationSwitch(context.Context, string, string, string) (*db.ConversationSwitch, error) {
	return nil, nil
}
func (m *memLogicalStore) ObserveConversationSource(context.Context, string, string, string) error {
	return nil
}
func (m *memLogicalStore) ObserveConversationRevision(context.Context, string, string, int64) error {
	return nil
}
func (m *memLogicalStore) ConversationSegmentClosed(context.Context, string) error { return nil }

func (m *memLogicalStore) EnqueueConversationInput(context.Context, string, string, string, int64, json.RawMessage) error {
	return nil
}
func (m *memLogicalStore) ConversationInputReceipt(context.Context, string, string, string, json.RawMessage) (string, error) {
	return "", nil
}
func (m *memLogicalStore) ClaimConversationInput(context.Context, string, string, int64) (*db.ConversationInput, error) {
	return nil, nil
}

var (
	_ logicalConversationStore        = (*memLogicalStore)(nil)
	_ logicalhistory.LogicalPickStore = (*memLogicalStore)(nil)
	_ logicalSegmentInputStore        = (*memLogicalStore)(nil)
)

func (m *memLogicalStore) ResolveConversationInput(context.Context, string, string, string, string) error {
	return nil
}
func (m *memLogicalStore) ConversationSegmentDispatched(context.Context, string, string, string) (bool, error) {
	return true, nil
}
func (m *memLogicalStore) MarkConversationSegmentDispatched(context.Context, string, string, string) error {
	return nil
}
func (m *memLogicalStore) SetConversationPick(_ context.Context, machine, session string, _ int64, pick db.ConversationPick) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c := m.convs[[2]string{machine, session}]; c != nil {
		for i := range c.Segments {
			if c.Segments[i].State == "active" {
				c.Segments[i].Launcher = pick.Launcher
				if c.Routes == nil {
					c.Routes = map[string]db.SegmentRoute{}
				}
				c.Routes[c.Segments[i].ID] = db.SegmentRoute{Runtime: pick.Runtime, Channel: pick.Channel}
				c.Segments[i].Model = pick.Model
				c.Segments[i].Effort = pick.Effort
			}
		}
	}
	return nil
}

const fakeKey = "sk-test-probe-0123456789"

// launcherTestService is the manager with its launcher routes (it is the handler too).
func launcherTestService(t *testing.T) (*Service, http.Handler) {
	s, _, _ := modelService(t)
	return s, s
}
func launcherCall(t *testing.T, mux http.Handler, method, path, body string) (int, string) {
	t.Helper()
	r := httptest.NewRecorder()
	mux.ServeHTTP(r, httptest.NewRequest(method, path, strings.NewReader(body)))
	return r.Code, r.Body.String()
}

// noCatalog is a fake gateway without a model catalog. Since #25509 a read of the provider list starts a background
// GET /v1/models per managed gateway; it answers that and local node port probes 404, so h sees only the calls under test.
func noCatalog(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && (r.URL.Path == "/v1/models" || r.URL.Path == "/" && (r.UserAgent() == "persona-ports" || r.UserAgent() == compat.PortProbeAgent)) {
			http.NotFound(w, r)
			return
		}
		h(w, r)
	})
}

func ptr[T any](v T) *T { return &v }

// rawSetting is key's value as the store holds it.
func rawSetting(t *testing.T, s *Service, key string) string {
	t.Helper()
	var raw json.RawMessage
	if _, err := s.store().Setting(context.Background(), key, &raw); err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// putRawSetting stores raw under key, as an older hub wrote it.
func putRawSetting(t *testing.T, s *Service, key, raw string) {
	t.Helper()
	if err := s.store().PutSetting(context.Background(), key, json.RawMessage(raw)); err != nil {
		t.Fatal(err)
	}
}

// downStore is a store that stops answering when fail is set.
type downStore struct {
	*memStore
	mu   sync.Mutex
	fail bool
}

func (s *downStore) failing(on bool) { s.mu.Lock(); s.fail = on; s.mu.Unlock() }

func (s *downStore) down() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.fail }

func (s *downStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if s.down() {
		return false, errors.New("database unavailable")
	}
	return s.memStore.Setting(ctx, key, out)
}
func (s *downStore) SettingsPrefix(ctx context.Context, prefix string) (map[string]json.RawMessage, error) {
	if s.down() {
		return nil, errors.New("database unavailable")
	}
	return s.memStore.SettingsPrefix(ctx, prefix)
}
func (s *downStore) PutSetting(ctx context.Context, key string, v any) error {
	if s.down() {
		return errors.New("database unavailable")
	}
	return s.memStore.PutSetting(ctx, key, v)
}
func (s *downStore) PutSettings(ctx context.Context, values map[string]any) error {
	if s.down() {
		return errors.New("database unavailable")
	}
	return s.memStore.PutSettings(ctx, values)
}

// modelService is an assistant on a fake hub with one machine (server) whose hub.json has no model connection; the
// test sets f.hello.Models.
func modelService(t *testing.T) (*Service, *fakeHub, *downStore) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.ownModels = true
	st := &downStore{memStore: &memStore{}}
	return newServiceOn(t, f, st), f, st
}
func modelRequest(s *Service, method, id, body string) *httptest.ResponseRecorder {
	path := "/api/v1/model-config"
	if id != "" {
		path += "/purposes/" + id
	}
	r := httptest.NewRecorder()
	s.ServeHTTP(r, httptest.NewRequest(method, path, strings.NewReader(body)))
	return r
}
func request(s *Service, method, path, body string) *httptest.ResponseRecorder {
	return serve(s, method, path, body)
}
func purposeOf(t *testing.T, s *Service, id string) models.ModelPurpose {
	t.Helper()
	r := modelRequest(s, "GET", id, "")
	if r.Code != 200 {
		t.Fatalf("%s: %d %s", id, r.Code, r.Body.String())
	}
	var out struct {
		Purpose models.ModelPurpose `json:"purpose"`
	}
	if err := json.Unmarshal(r.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Purpose
}
func putLaunchers(t *testing.T, s *Service, list ...models.StoredLauncher) {
	t.Helper()
	if err := s.models().PutSetting(context.Background(), models.LaunchersManagedKey, list); err != nil {
		t.Fatal(err)
	}
}

// viaDevs answers model.http as a node would, or with err. With run set it answers model.run instead, as a node
// would, or with err, and keeps the params of each run in runs.
type viaDevs struct {
	Devices
	calls atomic.Int32
	viaMu sync.Mutex
	err   error
	saw   proto.ModelHTTPParams
	run   bool
	runs  []proto.ModelRunParams // under viaMu
	usage ai.Usage               // each run's usage
	text  string                 // each run's answer, "": "answer to <prompt>"
	onRun func()                 // optional hook invoked after recording a run
}

func (d *viaDevs) getErr() error                { d.viaMu.Lock(); defer d.viaMu.Unlock(); return d.err }
func (d *viaDevs) Has(id string) bool           { return id == "server" }
func (d *viaDevs) Canonical(id string) string   { return id }
func (d *viaDevs) List() []devices.Summary      { return nil }
func (d *viaDevs) ConnectedAt(string) time.Time { return time.Time{} }
func (d *viaDevs) CallNode(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
	if d.run {
		return d.answerRun(id, method, params)
	}
	d.calls.Add(1)
	if method != proto.MethodModelHTTP || id != "server" {
		return nil, fmt.Errorf("unexpected %s on %s", method, id)
	}
	if err := d.getErr(); err != nil {
		return nil, err
	}
	var p proto.ModelHTTPParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}
	d.viaMu.Lock()
	d.saw = p
	d.viaMu.Unlock()
	req, _ := http.NewRequestWithContext(ctx, cmp.Or(p.Method, http.MethodPost), p.URL, bytes.NewReader(p.Body))
	if hdr := http.Header(p.Header).Clone(); hdr != nil {
		req.Header = hdr
	}
	req.Header.Set("X-Sent-By", "node")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return json.Marshal(proto.ModelHTTPAnswer{Status: resp.StatusCode, Header: resp.Header, Body: body})
}

func (d *viaDevs) answerRun(id, method string, params json.RawMessage) (json.RawMessage, error) {
	if method != proto.MethodModelRun || id != "server" {
		return nil, fmt.Errorf("unexpected %s on %s", method, id)
	}
	var p proto.ModelRunParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}
	d.viaMu.Lock()
	d.runs = append(d.runs, p)
	onRun := d.onRun
	d.viaMu.Unlock()
	if onRun != nil {
		defer onRun()
	}
	if d.err != nil {
		return nil, d.err
	}
	return json.Marshal(proto.ModelRunAnswer{Text: cmp.Or(d.text, "answer to "+p.Prompt), Model: "m-run", Usage: d.usage})
}

// resultText is a tool result's text.
func resultText(res proto.ToolResult) string {
	if len(res.Content) == 0 {
		return ""
	}
	return res.Content[0].Text
}

// pickerService is an assistant on machine server, which lists claude and fast, with one profile in use.
func pickerService(t *testing.T, tiers map[string]models.ModelTier) (*Service, *fakeHub) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.launcherList = []proto.Launcher{{Name: "claude"}, {Name: "fast", Model: "m-fast"}}
	s := newTestService(t, f)
	putTierProfiles(t, s, "economy", tiers, nil)
	return s, f
}

// putTierProfiles stores two profiles (economy in use, unless active says otherwise) as a hub that has used them has.
func putTierProfiles(t *testing.T, s *Service, active string, economy, performance map[string]models.ModelTier) {
	t.Helper()
	ctx := context.Background()
	ps := models.ModelProfiles{Revision: 1, Profiles: []models.ModelProfile{
		{ID: "economy", Name: "Economy", Tiers: economy},
		{ID: "performance", Name: "Performance", Tiers: performance},
	}}
	if err := s.store().PutSetting(ctx, models.ModelProfilesKey, ps); err != nil {
		t.Fatal(err)
	}
	if err := s.store().PutSetting(ctx, models.ModelProfileStateKey, models.ModelProfileState{Active: active}); err != nil {
		t.Fatal(err)
	}
}

func storedTiers(t *testing.T, s *Service) (models.ModelProfiles, models.ModelProfileState) {
	t.Helper()
	ps, _, err := s.models().ReadModelProfiles(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	st, err := s.models().ReadModelProfileState(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return ps, st
}

func tierOf(ps models.ModelProfiles, profile, tier string) (models.ModelTier, bool) {
	for _, p := range ps.Profiles {
		if p.ID == profile {
			t, ok := p.Tiers[tier]
			return t, ok
		}
	}
	return models.ModelTier{}, false
}

func addScheduledTask(t *testing.T, s *Service, task schedule.Task) {
	t.Helper()
	sc := s.schedule().LoadSchedule(context.Background())
	sc.Mu.Lock()
	defer sc.Mu.Unlock()
	if err := s.schedule().SaveLocked(sc, append(sc.Tasks, task)); err != nil {
		t.Fatal(err)
	}
}
