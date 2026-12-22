package schedule

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/tooltelemetry"
	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The root's fake hub and Service as the schedule tests that moved here from the root's schedule_*_test.go files with
// their routes, tools and stores (#7891) use them, beyond what the L4 host (host_l4_test.go) answers: the node methods
// a test answers itself (the root fake's answerNode), the answers the root fake gives on its own to what these tests'
// code calls, the machines a test takes offline, and the settings a test saves. Each answer is the root's, for what
// these tests set up; a Host method, node method or app method none of them reaches panics.

// settingsST is what these tests save of the root's Settings besides the time zone (settingsL4): the main
// conversation, and the machine the settings name the assistant's.
type settingsST struct{ Main, MachineID string }

// hubST is hubL4 with what these tests set of the root's fakeHub besides it.
type hubST struct {
	*hubL4
	// nodes are the node methods a test answers (answerNode).
	nodes map[string]func(machine string, params json.RawMessage) (any, error)
	// launcherList is every machine's launcher list (launchers.list), zshrc a machine's own instead.
	launcherList []proto.Launcher
	zshrc        map[string][]proto.Launcher
}

// newFakeHubST is the root's newFakeHub: no machine, nothing answered.
func newFakeHubST() *hubST { return &hubST{hubL4: newFakeHubL4()} }

// withMachine adds the assistant's machine "server" (no sessions yet).
func (f *hubST) withMachine() *hubST {
	f.hubL4.withMachine()
	return f
}

// readyHubST is the root's readyHub (testkit_schedule_test.go): the machine "server" with Claude Code on it. The
// root's has its doctor report Claude Code's version; nothing these tests run asks it (hubL4 panics on the ask).
func readyHubST() *hubST { return newFakeHubST().withMachine() }

// answerNode has the machines' nodes answer method with answer.
func (f *hubST) answerNode(method string, answer func(machine string, params json.RawMessage) (any, error)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.nodes == nil {
		f.nodes = map[string]func(string, json.RawMessage) (any, error){}
	}
	f.nodes[method] = answer
}

// setDevices is the root fake's devices: from now on the hub lists these machines instead of one online machine per
// machine it has sessions on, also after its sessions, locale or machine change and to a Service made on it later.
// The machines' sessions and calls stay the hub's.
func (f *hubST) setDevices(devices ...assistantwire.Device) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.devices = append([]assistantwire.Device{}, devices...)
	f.syncLocked()
}

// call is the root fake's DeviceCall: a machine the hub does not have is no device; then a test's own answer; then
// the fake's own answers to what these tests' code calls; the rest is hubL4's.
func (f *hubST) call(ctx context.Context, device, method string, params any) (any, error) {
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	_, known := f.sessions[device]
	answer := f.nodes[method]
	f.mu.Unlock()
	if !known {
		return nil, fmt.Errorf("%w %q", assistantwire.ErrNoDevice, device)
	}
	if answer != nil {
		return answer(device, raw)
	}
	var a map[string]any
	_ = json.Unmarshal(raw, &a)
	switch method {
	case assistantwire.DeviceAssistantDirectory:
		return map[string]any{"cwd": a["path"]}, nil
	case assistantwire.DeviceLaunchersModelCheck:
		name, _ := a["name"].(string)
		return map[string]any{"agent": launcherAgent(name)}, nil
	case assistantwire.DeviceLaunchersModels:
		// The root fake's models of a launcher (agentModels) and their lock (modelsLocked), which no test here sets.
		name, _ := a["name"].(string)
		return proto.LauncherModels{Agent: launcherAgent(name), Models: []proto.AgentModel{}}, nil
	case assistantwire.DeviceLaunchersList:
		if a["source"] == proto.ExternalLauncherSource {
			panic("hubST: no answer for the external launchers on " + device + " (the root fake's launchers.list)")
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if l, ok := f.zshrc[device]; ok {
			return map[string]any{"launchers": l}, nil
		}
		if f.launcherList == nil {
			return nil, errors.New("no launcher list here")
		}
		return map[string]any{"launchers": f.launcherList}, nil
	}
	return f.hubL4.call(ctx, device, method, params)
}

// launcherAgent is the root fake's (fake_test.go): a launcher is named after the agent it starts.
func launcherAgent(name string) string {
	for _, other := range []string{"codex", "gemini", "traex"} {
		if strings.HasPrefix(name, other) {
			return other
		}
	}
	return "claude"
}

// appCall is the root fake's AppCall for what these tests' code asks of the hub's apps: the extensions' voice plugins
// and the plugins' launcher presets (read when a task's model is checked against the runtime's catalog), none (the root
// fake's voice and presets, which no test here sets). Any other app method panics rather than take an answer the
// root's would not give.
func (f *hubST) appCall(_ context.Context, app, method string, _ any) (any, error) {
	switch app + " " + method {
	case assistantwire.AppPlugins + " " + assistantwire.PluginsVoice:
		return map[string]any{"plugins": nil}, nil
	case assistantwire.AppPlugins + " " + assistantwire.PluginsPresets:
		return map[string]any{"presets": nil}, nil
	}
	panic("hubST: no answer for app " + app + " " + method + " (the root fake's AppCall)")
}

// hostST is the schedule's Host as the root's Service answered it on hub f for these tests: hostL4 with the
// route-only answers (tagsTestHost) and the owner's requests (briefingOwnerHost), and the settings the test saved.
type hostST struct {
	*briefingOwnerHost
	f        *hubST
	settings settingsST
}

// newServiceOnST is the root's newServiceOn on hub f: the schedule with st as its database (nil: none), its routes
// served as the root's Service served them.
func newServiceOnST(t testing.TB, f *hubST, st platform.Store) *Component {
	t.Helper()
	c := newServiceOnL4(t, f.hubL4, st)
	l4 := c.host.(*hostL4)
	l4.HandleCalls(f.call)
	l4.HandleAppCalls(f.appCall)
	mh := &modelsHostST{tagsModelHost: &tagsModelHost{&modelsTestHost{base: l4.FakeBase}}, FakeBase: l4.FakeBase, schedule: c}
	l4.models = models.New(mh)
	// As the root's withSettings (fake_test.go): the fake hub's launchers are each taken as opted in.
	l4.models.AllowAllDiscovered(true)
	c.host = &hostST{briefingOwnerHost: &briefingOwnerHost{&tagsTestHost{l4}}, f: f}
	c.ScheduleRoutes()
	return c
}

// newStorelessST is the root's newStorelessService on hub f: no database.
func newStorelessST(t testing.TB, f *hubST) *Component { return newServiceOnST(t, f, nil) }

// newTestServiceST is the root's newTestService on hub f: a memory database of its own.
func newTestServiceST(t testing.TB, f *hubST) *Component {
	return newServiceOnST(t, f, &platformtest.MemStore{})
}

// setSettingsST is the root's setSettings for what these tests save: the main conversation and the assistant's
// machine.
func setSettingsST(c *Component, fn func(*settingsST)) { fn(&c.host.(*hostST).settings) }

// setZoneST is the root's setSettings of the time zone alone: the Service's location from then on (zone.go).
func setZoneST(t *testing.T, c *Component, name string) {
	t.Helper()
	z, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	c.host.(*hostST).SetLocation(z)
}

// request is the root's request (testkit_models_test.go): method on path, served by the Service.
func request(c *Component, method, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	serveST(c).ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
	return rec
}

// serveST is the root Service's ServeHTTP for the schedule's routes: its mux of the routes the components registered
// (the module runtime's). What the root does first (a deleted conversation's request, an extension's reader request)
// is about requests none of these tests makes.
func serveST(c *Component) http.Handler {
	b := c.host.(*hostST).FakeBase
	mux := http.NewServeMux()
	for _, pattern := range b.Patterns() {
		mux.HandleFunc(pattern, b.Route(pattern))
	}
	return mux
}

// setModel is the root's setModel (fake_test.go): purpose set to b in the Service's model configuration.
func setModel(t *testing.T, c *Component, purpose string, b assistantwire.ModelBinding) {
	t.Helper()
	r, err := c.host.Models().ModelRecord(context.Background(), purpose)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.host.Models().SaveModel(context.Background(), purpose, models.ModelRecord{Revision: r.Revision, Binding: b}); err != nil {
		t.Fatal(err)
	}
}

// effective is the root's effective (profile.go) of the settings saved: the hub's machine for one its hello does not
// list, its launcher for none (Claude Code when it names none either).
func (h *hostST) effective(ctx context.Context) (v struct{ Main, MachineID, Launcher string }) {
	def := h.Hello(ctx).Assistant
	v.Main, v.MachineID = h.settings.Main, h.settings.MachineID
	if v.MachineID == "" || !slices.Contains(def.Machines, v.MachineID) {
		v.MachineID = def.MachineID
	}
	v.Launcher = cmp.Or(def.Launcher, "claude")
	return v
}

// KnownMain is the root's knownMain: the saved settings' main conversation, read.
func (h *hostST) KnownMain(ctx context.Context) (string, bool) { return h.effective(ctx).Main, true }

// SettingsMachineID is the root's settingsMachineID.
func (h *hostST) SettingsMachineID(ctx context.Context) string { return h.effective(ctx).MachineID }

// SelfSpace is the root's selfSpace for a call that names no conversation: no space, known. None of these tests calls
// from a conversation, whose space the root reads off its session, and panics here.
func (h *hostST) SelfSpace(_ context.Context, self string) (string, bool) {
	if self != "" {
		panic("hostST: no answer for the space of " + self + " (the root's selfSpace)")
	}
	return "", true
}

// ValidateScheduleTodo is the root's validateScheduleTodo (schedule_todo_evidence.go) for a call that names no to-do,
// which it accepts. None of these tests names one: that needs the to-do book (#19908), and panics here.
func (h *hostST) ValidateScheduleTodo(_ context.Context, _ string, id *string) error {
	if id == nil || strings.TrimSpace(*id) == "" {
		return nil
	}
	panic("hostST: no answer for todo_id " + *id + " (the root's validateScheduleTodo reads the to-do book)")
}

// SkillOwner is the root's skillOwner: the Service's id, which these tests' Service is not given (Options.ID), so the
// assistant's own.
func (h *hostST) SkillOwner() string { return assistantwire.AssistantID }

func (h *hostST) SignalScheduledTodoSaveFailed(Task, ScheduleRun, string) {}

// SkillCatalogFor is the root's skillCatalogFor: its tool inventory's SkillCatalog (tooltelemetry), over the
// Service's machines and calls, and the assistant's directory on a machine (assistantCwd), which is none on a machine
// that has not reported its home, as none of the hub's here has. What else the root gives the inventory (guests, the
// profile, a send's model, the request's language, pinned skills, the write boundary) it reads only for a
// conversation's own catalog or for its other routes, which no test here reaches: nil, so one that does panics.
func (h *hostST) SkillCatalogFor(ctx context.Context, machine, sid string, params map[string]any) (assistantskills.Catalog, error) {
	assistantCwd := func(d assistantwire.Device) string {
		if d.Home != "" {
			panic("hostST: no answer for the assistant's directory on " + d.ID + " (the root's assistantCwd)")
		}
		return ""
	}
	inv := tooltelemetry.NewInventory(h.Device, h.Session, assistantCwd, nil, h.Call, nil, nil, nil, nil, h.SkillOwner, nil)
	return inv.SkillCatalog(ctx, machine, sid, params)
}

// modelsHostST is the models component's Host as the root's Service answered it (models_wire.go's modelsHost) for
// these tests: the platform's base, and what the models ask of the schedule.
type modelsHostST struct {
	*tagsModelHost
	*platformtest.FakeBase
	schedule *Component
}

// Lang is the root's lang, the user's language: the base's.
func (h *modelsHostST) Lang(ctx context.Context) i18n.Lang { return h.FakeBase.Lang(ctx) }

// PhysicalDeviceLayer is absent from this lightweight fixture; quota documents simply do not exist here.
func (h *modelsHostST) PhysicalDeviceLayer() models.DeviceLayer { return nil }

// Settings is the root's modelSettings (profile.go): the effective settings, with no main machine, permission mode,
// limit fallbacks or collaboration roles saved.
func (h *modelsHostST) Settings(ctx context.Context) models.SettingsView {
	v := h.schedule.host.(*hostST).effective(ctx)
	return models.NewSettingsView(v.MachineID, v.Main, v.MachineID, v.Launcher, "", nil, false)
}

// TaskModelOn is the schedule's own, as the root's modelsHost answers it.
func (h *modelsHostST) TaskModelOn(ctx context.Context, machine string, inherited assistantwire.ModelBinding) (assistantwire.ModelBinding, error) {
	return h.schedule.TaskModelOn(ctx, machine, inherited)
}

// TaskTierCandidates is the schedule's own, as the root's modelsHost answers it.
func (h *modelsHostST) TaskTierCandidates(ctx context.Context, tier, machine string, candidates []assistantwire.TierCandidate, requireCatalog bool) ([]assistantwire.TierCandidate, error) {
	return h.schedule.TaskTierCandidates(ctx, tier, machine, candidates, requireCatalog)
}

// A tier pick with one candidate reads that candidate's cached headroom (#31225), which asks the three below.

// GatewayPool is the root's gatewayPool (gateway_quota_wait.go) with no admission group or managed channel saved, as in
// every test here: no launcher draws on a gateway's quota pool.
func (h *modelsHostST) GatewayPool(context.Context, string) (models.GatewayQuotaPool, bool) {
	return models.GatewayQuotaPool{}, false
}

// HistoryTimeout is the root's historyTimeout (fleet_ix.go), which its TestMain does not shorten.
func (h *modelsHostST) HistoryTimeout() time.Duration { return 5 * time.Second }

// MachineByName is the root's machineByName (tools.go): the hub's machine with that id, else the one with that name or
// SSH host in any case.
func (h *modelsHostST) MachineByName(ctx context.Context, id string) (assistantwire.Device, bool) {
	devices := h.FakeBase.DeviceList(ctx)
	for _, m := range devices {
		if m.ID == id {
			return m, true
		}
	}
	for _, m := range devices {
		if strings.EqualFold(m.Name, id) || strings.EqualFold(m.SSHHost, id) {
			return m, true
		}
	}
	return assistantwire.Device{}, false
}

// The root's Service in these tests has no device layer of its own (Options.Devices; s.devs nil): canonical names a
// machine as given, and the device layer is none.

func (h *modelsHostST) Canonical(machine string) string { return machine }

func (h *modelsHostST) DeviceLayer() models.DeviceLayer { return nil }

// WithoutRequestDeviceMemo is the root's withoutRequestDeviceMemo; no request here carries a device memo.
func (h *modelsHostST) WithoutRequestDeviceMemo(ctx context.Context) context.Context { return ctx }
