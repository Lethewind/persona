package models

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/feedwindow"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/reqbody"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/quota"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/secretkey"
)

// serviceHost is the Host the root package's Service is for the component (models_wire.go's modelsHost), as the root's
// tests built that Service: on the root's fake hub (fake_test.go's fakeHub, most with the machine "server"), with an
// in-memory store or none, no device layer (Service.devs nil: no fleet), no trust source and no settings of its own
// saved. The tests that moved here from the root package built such a Service only to reach the component
// (#7891); they run on this host instead, so a change to the component runs them without compiling the root.
//
// Each Host method answers what the root's answers for that Service, and the hub's side keeps the fake hub's field
// names, so the moved tests set and read them as they did. The Host is embedded nil: a method none of these tests
// needs panics instead of answering a guess, and whoever moves the next test adds it here the same way.
type serviceHostStub struct{ Host }

// PhysicalDeviceLayer is absent from this lightweight test host.
func (serviceHostStub) PhysicalDeviceLayer() DeviceLayer { return nil }

type serviceHost struct {
	serviceHostStub
	*platformtest.FakeBase
	c   *Component
	mux *http.ServeMux

	mu sync.Mutex
	// hello is the hub's manager.hello answer.
	hello assistantwire.Hello
	// sessions are the machines the hub has, each with its sessions; devices, when set, is what devices.list answers
	// instead of one online machine per key of sessions. devicesFull: devices.list says its list is complete (a
	// machine not in it was removed); devicesOther: its ids kept out of it (pending, leaving, absorbed).
	sessions     map[string][]proto.Session
	devices      []assistantwire.Device
	devicesFull  bool
	devicesOther []string
	// devs is Service.devs (nil: no device layer, as the root's tests' Service has); refs is Service.refs.
	devs DeviceLayer
	refs LauncherSecrets
	// The nodes: launchers.list's answer (nil: the list fails), a machine's own list over it, launchers.models' by
	// launcher, what launchers.managed gave each machine, the calls made, and answers a test gives by method.
	launcherList []proto.Launcher
	zshrc        map[string][]proto.Launcher
	agentModels  map[string][]proto.AgentModel
	managed      map[string][]proto.ManagedLauncher
	calls        []assistantwire.DeviceCall
	nodes        map[string]nodeAnswer
	// offline are the machines whose nodes the test has answer offline (its own answers read it).
	offline map[string]bool
	// catalogNodes: the nodes take launchers.catalog (a node from before it answers unknown method); catalog is what
	// each got.
	catalogNodes bool
	catalog      map[string][]proto.ManagedLauncher
	// ownServices are launchers.own_service's answers by machine/agent (none: unknown method).
	ownServices map[string]proto.OwnServiceState
	// The launchers' health: launchers.check's answers by "machine/launcher" (none: it works) and the checks asked
	// for; checkWait, when set, runs before each launchers.check is answered, outside the lock, and its error is the
	// call's.
	checks    map[string]proto.LauncherCheck
	checked   []string
	checkWait func(ctx context.Context) error
	// The hub's plugins app: the launcher presets and the extensions granted models.
	presets       []LauncherPreset
	modelExts     []assistantwire.ModelExtension
	modelChannels func(json.RawMessage) (any, error)
	// quotas: plugins.quota's answer by launcher name, a report or an error (none: no extension knows it)
	quotas map[string]any
	// ownModels: the test sets the hello's models itself, so it gets no fake model.
	ownModels bool
	// prefs is the root's settingsBook for the component made last: its own settings as read last.
	prefs atomic.Pointer[settingsBook]
}

// settingsBook is the root's (profile.go): the settings read last, when, and a count of the saves, so a read begun
// before a save does not replace what it saved.
type settingsBook struct {
	change sync.Mutex // one change at a time
	mu     sync.Mutex
	cached *rootSettings
	at     time.Time
	gen    uint64
}

// settingsFresh is the root's: how long the settings read last are used before they are read again.
const settingsFresh = 5 * time.Second

// nodeAnswer answers a node method a test arranged (fakeHub.answerNode).
type nodeAnswer func(device string, params json.RawMessage) (any, error)

// newFakeHub is the root's fake hub, with no machine yet: the host before a component is made on it.
func newFakeHub() *serviceHost {
	return &serviceHost{mux: http.NewServeMux(), sessions: map[string][]proto.Session{}, managed: map[string][]proto.ManagedLauncher{},
		offline: map[string]bool{}}
}

// withMachine adds the assistant's machine "server" (no sessions yet).
func (h *serviceHost) withMachine() *serviceHost {
	h.sessions["server"] = nil
	h.hello.Assistant.MachineID = "server"
	return h
}

// newServiceOn is the root's newServiceOn: the component on f with st as its store (nil: none), made as the root's New
// makes it (newComponentOn), with the discovered launchers allowed everywhere and the hello's model the fake one unless
// the test set its models (the root's withSettings).
func newServiceOn(t *testing.T, f *serviceHost, st platform.Store) *Component {
	t.Helper()
	f.fakeModel(t)
	c := newComponentOn(t, f, st)
	c.discoveredAllowAll = true
	return c
}

// newComponentOn is the root's New(Options{Hub: f, Store: st}): the component on f with st as its store (nil: none),
// its secret key and its routes, and settings of its own not read yet. A second one on the same hub is the root's
// Service made again on it (a restart). The hub keeps all it holds, as the root's fake hub does: its own fields and
// the FakeBase made with the first one (sessions, devices, node and app handlers, logs, events), whose run and log
// stay those of the first one's test. The new component serves its routes in place of the first one's, so no request
// may be in flight while it is made, and it reads its settings into a cache of its own, as the root's new Service
// does (the swap is atomic: a goroutine of the first one reads one cache or the other).
func newComponentOn(tb testing.TB, f *serviceHost, st platform.Store) *Component {
	tb.Helper()
	if f.FakeBase == nil {
		f.FakeBase = platformtest.NewBase(tb)
	}
	f.SetStore(st)
	f.mux = http.NewServeMux()
	f.prefs.Store(&settingsBook{})
	c := New(f)
	liveComponents.add(c)
	tb.Cleanup(func() {
		waitGatewayRefreshes(c)
		liveComponents.remove(c)
	})
	f.c = c
	c.SetModelsSecret(secretkey.NewWithFallback(""))
	c.StartPresetRoutes()
	c.ModelPickRoutes()
	c.LastGoodRoutes()
	c.ExecutionRoutes()
	c.ModelConfigRoutes()
	c.PurposeHealthRoutes()
	c.ModelProfileRoutes()
	c.LauncherRoutes()
	c.MachineLauncherRoutes()
	c.WorkSessionStartRoutes()
	c.LauncherQuotaRoutes()
	c.ProviderProbeRoutes()
	c.ProviderCatalogRoutes()
	c.LauncherImportRoutes()
	c.LauncherHealthRoutes()
	return c
}

// waitGatewayRefreshes waits for the model-catalog reads that c's provider lists started in the background (#25509).
// They read http.DefaultTransport and write the store, so none may outlive the test that started it (newComponentOn's
// cleanup), and none may be reading while interceptProbe writes the transport (waitLiveRefreshes).
func waitGatewayRefreshes(c *Component) {
	b := &c.gatewayModels
	b.mu.Lock()
	var pending []chan struct{}
	for _, r := range b.byName {
		if r.state == gatewaySyncing {
			pending = append(pending, r.done)
		}
	}
	b.mu.Unlock()
	for _, done := range pending {
		<-done
	}
}

// liveComponents are the components newComponentOn made whose tests have not ended.
var liveComponents componentSet

type componentSet struct {
	mu sync.Mutex
	on map[*Component]bool
}

func (s *componentSet) add(c *Component) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.on == nil {
		s.on = map[*Component]bool{}
	}
	s.on[c] = true
}

func (s *componentSet) remove(c *Component) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.on, c)
}

// waitLiveRefreshes waits for every live component's background catalog reads (waitGatewayRefreshes). interceptProbe
// calls it around its writes of http.DefaultTransport: a test that makes its component first registers interceptProbe's
// cleanup later, so that cleanup runs before the component's own wait.
func waitLiveRefreshes() {
	liveComponents.mu.Lock()
	live := slices.Collect(maps.Keys(liveComponents.on))
	liveComponents.mu.Unlock()
	for _, c := range live {
		waitGatewayRefreshes(c)
	}
}

// newTestService is the root's newTestService: the component on f with an in-memory store.
func newTestService(t *testing.T, f *serviceHost) *Component {
	t.Helper()
	return newServiceOn(t, f, &platformtest.MemStore{})
}

// newStorelessService is the root's newStorelessService: the component on f with no database.
func newStorelessService(t *testing.T, f *serviceHost) *Component {
	t.Helper()
	return newServiceOn(t, f, nil)
}

// discoveredTestService is the root's discoveredTestService: two workstations with discovered launchers stored, one
// Persona-managed launcher, and the production opt-in gate for discovered launchers.
func discoveredTestService(t *testing.T) (*Component, *serviceHost) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.devices = []assistantwire.Device{
		{ID: "box-a", Name: "Workstation A", Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
		{ID: "box-b", Name: "Worker B", Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
	}
	boxALaunchers := []proto.Launcher{
		{Name: "claude", Source: "builtin", Agent: "claude"},
		{Name: "codex", Source: "zshrc", Agent: "codex"},
		{Name: "cursor", Source: "zshrc", Agent: "cursor", DisplayName: "Cursor"},
		{Name: "agy", Source: "agy", Agent: "agy", BuiltinCompanion: true, Assistant: true},
		{Name: "dsh", Source: "dsh", Agent: "dsh"},
		{Name: "provider-a", Source: "dsh", Agent: "dsh"},
		{Name: "embedded-rt", Source: "embedded-rt", Agent: "dsh"},
		{Name: "pi-web", Source: "pi-files", Agent: "pi"},
		{Name: "pi", Source: "zshrc", Agent: "pi"},
		{Name: "claude-desktop", Source: proto.SourceClaudeDesktop, Agent: "claude"},
		{Name: "codex-app", Source: proto.SourceCodexApp, Agent: "codex"},
		{Name: "work-shell", Source: "zshrc"},
	}
	boxBLaunchers := []proto.Launcher{
		{Name: "claude", Source: "builtin", Agent: "claude"},
		{Name: "codex", Source: "zshrc", Agent: "codex"},
		{Name: "pi", Source: "zshrc", Agent: "pi"},
		{Name: "provider-b", Source: "dsh", Agent: "dsh"},
	}
	f.zshrc = map[string][]proto.Launcher{
		"box-a": boxALaunchers,
		"box-b": boxBLaunchers,
	}
	s := newServiceOn(t, f, &platformtest.MemStore{})
	s.discoveredAllowAll = false // exercise production opt-in gate
	if New(nil).discoveredAllowAll {
		t.Fatal("production Component must enforce discovered opt-in by default")
	}
	ctx := context.Background()
	if err := s.host.Store().PutSetting(ctx, LaunchersZshrcKey, f.zshrc); err != nil {
		t.Fatal(err)
	}
	// Add one Persona-managed launcher to verify Core managed entries always stay visible.
	managed := []StoredLauncher{{
		ManagedLauncher: proto.ManagedLauncher{
			Name:    "gw-primary",
			Agent:   "claude",
			BaseURL: "https://gw.example.com",
			Model:   "claude-opus-5-5",
		},
		Share: ShareAll,
	}}
	if err := s.host.Store().PutSetting(ctx, LaunchersManagedKey, managed); err != nil {
		t.Fatal(err)
	}
	return s, f
}

// importTestHub is the root's importTestHub: the model service whose machine's shell aliases are aliases (or err).
func importTestHub(t *testing.T, aliases []ZshrcAlias, err error) (*Component, http.Handler) {
	s, f, _ := modelService(t)
	old := ZshrcAliases
	ZshrcAliases = func(context.Context, *Component, string) ([]ZshrcAlias, error) { return aliases, err }
	t.Cleanup(func() { ZshrcAliases = old })
	return s, f
}

// fakeModel gives the hello the root fake hub's model unless the test set its models (fakeHub.fakeModel): a Messages
// API that answers with empty text, as the root's answers a call no test arranged an answer for, under a key of its
// own (ai shares a quota hold by address and credential, and a recycled test port belongs to a new fixture). The
// moved tests only need the hello to name a model: none of them asks it anything (the root's fake fails a JSON-only
// judge prompt instead; a test that asks one moves with that answer added here).
func (h *serviceHost) fakeModel(t *testing.T) {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ownModels || h.hello.Models.AI.BaseURL != "" {
		return
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/" { // a node's port probe, not this test's client
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"content": []any{map[string]any{"type": "text", "text": ""}}, "stop_reason": "end_turn"})
	}))
	t.Cleanup(srv.Close)
	key := filepath.Join(t.TempDir(), "key")
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	if err := os.WriteFile(key, []byte(hex.EncodeToString(b)), 0o600); err != nil {
		t.Fatal(err)
	}
	h.hello.Models.AI = ai.Config{BaseURL: srv.URL, APIKeyFile: key, Model: "fake"}
}

// ServeHTTP serves the component's routes, as the root's Service serves them among its own.
func (h *serviceHost) ServeHTTP(w http.ResponseWriter, r *http.Request) { h.mux.ServeHTTP(w, r) }

func (h *serviceHost) Handle(pattern string, fn http.HandlerFunc) {
	h.FakeBase.Handle(pattern, fn)
	h.mux.HandleFunc(pattern, fn)
}

// The hub's side of platform.Base, as the root's Service reads it from its fake hub.

func (h *serviceHost) Hello(context.Context) assistantwire.Hello {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello
}

func (h *serviceHost) Lang(ctx context.Context) i18n.Lang {
	return i18n.Lang(h.Hello(ctx).Locale).Or(i18n.Default)
}

func (h *serviceHost) RequestLang(r *http.Request) i18n.Lang {
	if l := i18n.From(r.Context()); l != "" {
		return l
	}
	return i18n.FromRequest(r).Or(h.Lang(r.Context()))
}

func (h *serviceHost) DeviceList(context.Context) []assistantwire.Device {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.devicesLocked()
}

func (h *serviceHost) Device(ctx context.Context, id string) (assistantwire.Device, bool) {
	for _, d := range h.DeviceList(ctx) {
		if d.ID == id {
			return d, true
		}
	}
	return assistantwire.Device{}, false
}

// devicesLocked is devices.list's answer (h.mu held).
func (h *serviceHost) devicesLocked() []assistantwire.Device {
	if h.devices != nil {
		return slices.Clone(h.devices)
	}
	out := []assistantwire.Device{}
	for id := range h.sessions {
		out = append(out, assistantwire.Device{ID: id, Name: id, Online: true, Reachable: true})
	}
	return out
}

func (h *serviceHost) Call(ctx context.Context, device, method string, params, out any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	res, err := h.deviceCall(ctx, assistantwire.DeviceCall{Device: device, Method: method, Params: raw})
	if err != nil || out == nil || len(res) == 0 {
		return err
	}
	return json.Unmarshal(res, out)
}

// deviceCall is the fake hub's answer to a node call the models make (fakeHub.deviceCall).
func (h *serviceHost) deviceCall(ctx context.Context, p assistantwire.DeviceCall) (json.RawMessage, error) {
	if p.Method == assistantwire.DeviceLaunchersCheck {
		h.mu.Lock()
		wait := h.checkWait
		h.mu.Unlock()
		if wait != nil {
			if err := wait(ctx); err != nil {
				return nil, err
			}
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, p)
	if p.Device == assistantwire.DeviceAll && p.Method == assistantwire.DeviceDevicesList {
		return json.Marshal(map[string]any{"devices": h.devicesLocked(), "complete": h.devicesFull, "others": h.devicesOther})
	}
	if _, ok := h.sessions[p.Device]; !ok {
		return nil, fmt.Errorf("%w %q", assistantwire.ErrNoDevice, p.Device)
	}
	if answer := h.nodes[p.Method]; answer != nil {
		out, err := answer(p.Device, p.Params)
		if err != nil {
			return nil, err
		}
		return json.Marshal(out)
	}
	var a map[string]any
	_ = json.Unmarshal(p.Params, &a)
	name, _ := a["name"].(string)
	switch p.Method {
	case assistantwire.DeviceLaunchersCheck:
		h.checked = append(h.checked, p.Device+"/"+name)
		turn := a["assistant_turn"] == true && launcherAgent(name) == "claude"
		if c, ok := h.checks[p.Device+"/"+name]; ok {
			c.AssistantTurn = c.AssistantTurn || turn
			return json.Marshal(c)
		}
		return json.Marshal(proto.LauncherCheck{OK: true, Agent: launcherAgent(name), Model: "m", Answer: "ok", AssistantTurn: turn})
	case assistantwire.DeviceLaunchersRepair:
		return nil, errors.New("unknown method launchers.repair")
	case assistantwire.DeviceLaunchersProbe:
		return json.Marshal(map[string]any{"detail": proto.LauncherDetail{Agent: launcherAgent(name)}})
	case assistantwire.DeviceLaunchersModelCheck:
		return json.Marshal(map[string]any{"agent": launcherAgent(name)})
	case assistantwire.DeviceLaunchersList:
		if a["source"] == proto.ExternalLauncherSource {
			list, ok := h.zshrc[p.Device]
			if !ok {
				list = h.launcherList
			}
			external := []proto.Launcher{}
			for _, l := range list {
				if proto.IsExternalLauncher(l.Name) {
					external = append(external, l)
				}
			}
			return json.Marshal(LauncherListing{Source: proto.ExternalLauncherSource, Launchers: external})
		}
		if l, ok := h.zshrc[p.Device]; ok {
			return json.Marshal(map[string]any{"launchers": l})
		}
		if h.launcherList == nil {
			return nil, errors.New("no launcher list here")
		}
		return json.Marshal(map[string]any{"launchers": h.launcherList})
	case assistantwire.DeviceLaunchersModels:
		list := h.agentModels[name]
		if list == nil {
			list = []proto.AgentModel{}
		}
		return json.Marshal(proto.LauncherModels{Agent: launcherAgent(name), Models: list})
	case DeviceLaunchersCatalog:
		if !h.catalogNodes {
			return nil, fmt.Errorf("unknown method %s", p.Method)
		}
		var m struct {
			Launchers []proto.ManagedLauncher `json:"launchers"`
		}
		_ = json.Unmarshal(p.Params, &m)
		if h.catalog == nil {
			h.catalog = map[string][]proto.ManagedLauncher{}
		}
		h.catalog[p.Device] = m.Launchers
		return json.RawMessage(`{"ok":true}`), nil
	case DeviceLaunchersOwnService:
		agent, _ := a["agent"].(string)
		st, ok := h.ownServices[p.Device+"/"+agent]
		if !ok {
			return nil, fmt.Errorf("unknown method %s", p.Method)
		}
		return json.Marshal(st)
	case assistantwire.DeviceLaunchersManaged:
		var m struct {
			Launchers []proto.ManagedLauncher `json:"launchers"`
		}
		_ = json.Unmarshal(p.Params, &m)
		h.managed[p.Device] = m.Launchers
		return json.RawMessage(`{"ok":true}`), nil
	case assistantwire.DeviceClaudeAuthStatus:
		return nil, errors.New("unknown method claude.auth_status")
	}
	return json.RawMessage(`{}`), nil
}

// answerNode has the machines' nodes answer method with answer (fakeHub.answerNode).
func (h *serviceHost) answerNode(method string, answer nodeAnswer) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.nodes == nil {
		h.nodes = map[string]nodeAnswer{}
	}
	h.nodes[method] = answer
}

// launcherAgent is the agent a launcher the fake hub's nodes list starts, by its name.
func launcherAgent(name string) string {
	for _, other := range []string{"codex", "gemini", "traex"} {
		if strings.HasPrefix(name, other) {
			return other
		}
	}
	return "claude"
}

// AppCall is the fake hub's answer to the plugins app's methods the models call (fakeHub.AppCall).
func (h *serviceHost) AppCall(_ context.Context, app, method string, params any, out any) error {
	h.mu.Lock()
	var res any
	switch app + " " + method {
	case assistantwire.AppPlugins + " " + assistantwire.PluginsQuota:
		name, _ := params.(map[string]any)["name"].(string)
		answer, ok := h.quotas[name]
		h.mu.Unlock()
		if err, isErr := answer.(error); isErr {
			return err
		}
		if !ok {
			return quota.ErrUnsupported
		}
		raw, err := json.Marshal(map[string]any{"report": answer})
		if err != nil || out == nil {
			return err
		}
		return json.Unmarshal(raw, out)
	case assistantwire.AppPlugins + " " + assistantwire.PluginsPresets:
		res = map[string]any{"presets": h.presets}
	case assistantwire.AppPlugins + " " + assistantwire.PluginsVoice:
		res = map[string]any{"plugins": nil}
	case assistantwire.AppPlugins + " " + assistantwire.PluginsModelChannels:
		answer := h.modelChannels
		h.mu.Unlock()
		if answer == nil {
			return fmt.Errorf("unexpected %s %s", app, method)
		}
		raw, err := json.Marshal(params)
		if err != nil {
			return err
		}
		channels, err := answer(raw)
		if err != nil {
			return err
		}
		raw, err = json.Marshal(channels)
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, out)
	case assistantwire.AppPlugins + " " + assistantwire.PluginsModels:
		res = map[string]any{"extensions": h.modelExts}
	case assistantwire.AppPlugins + " " + assistantwire.PluginsNeedTriage:
		res = map[string]any{"names": nil}
	}
	h.mu.Unlock()
	if res == nil {
		return fmt.Errorf("unexpected %s %s", app, method)
	}
	raw, err := json.Marshal(res)
	if err != nil || out == nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// The models' own Host methods, as the root's modelsHost answers them for its tests' Service.

func (*serviceHost) AgyNodeConfigureCall(context.Context, string) (devicewire.NodeCall, bool) {
	return devicewire.NodeCall{}, false
}

func (*serviceHost) BotmuxOwnerNodeCall(context.Context, string) (devicewire.NodeCall, bool) {
	return devicewire.NodeCall{}, false
}

func (h *serviceHost) AssistantID() string { return "" }

func (h *serviceHost) DeviceLayer() DeviceLayer {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.devs
}

func (h *serviceHost) PhysicalDeviceLayer() DeviceLayer { return h.DeviceLayer() }

func (h *serviceHost) FleetOn() bool { return h.DeviceLayer() != nil }

func (h *serviceHost) Standalone() bool { return false }

func (h *serviceHost) Canonical(machine string) string {
	if d := h.DeviceLayer(); d != nil {
		return d.Canonical(machine)
	}
	return machine
}

func (h *serviceHost) SameMachine(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if d := h.DeviceLayer(); d != nil {
		return d.Canonical(a) == d.Canonical(b)
	}
	return a == b
}

func (h *serviceHost) MachinePending(context.Context, string) bool { return false }

func (h *serviceHost) SecretRefs() LauncherSecrets {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.refs
}

// rootSettingsKey is the setting the root keeps its own settings in (profile.go's settingsKey).
const rootSettingsKey = "assistant"

// savedSettings are the root's own settings as saved (zero when never written; most tests save none), kept
// settingsFresh as the root keeps them; false when the store cannot be read (Service.savedSettings).
func (h *serviceHost) savedSettings(ctx context.Context) (rootSettings, bool) {
	b := h.prefs.Load()
	st := h.Store()
	b.mu.Lock()
	if b.cached != nil && (st == nil || time.Since(b.at) < settingsFresh) {
		v := *b.cached
		b.mu.Unlock()
		return v, true
	}
	gen := b.gen
	b.mu.Unlock()
	var v rootSettings
	if st != nil {
		if _, err := st.Setting(ctx, rootSettingsKey, &v); err != nil {
			return rootSettings{}, false
		}
	}
	b.mu.Lock()
	if b.gen == gen { // no change was saved meanwhile (else what this read is older than what is cached)
		b.cached, b.at = &v, time.Now()
	} else if b.cached != nil {
		v = *b.cached
	}
	b.mu.Unlock()
	return v, true
}

// settingsLastGood is savedSettings, or after a failed read the settings read last (Service.settingsLastGood).
func (h *serviceHost) settingsLastGood(ctx context.Context) (rootSettings, bool) {
	if v, ok := h.savedSettings(ctx); ok {
		return v, true
	}
	b := h.prefs.Load()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cached == nil {
		return rootSettings{}, false
	}
	return *b.cached, true
}

// updateSettings changes the saved settings with fn and saves them, as the root's updateSettings does.
func (h *serviceHost) updateSettings(ctx context.Context, fn func(*rootSettings)) error {
	b := h.prefs.Load()
	b.change.Lock()
	defer b.change.Unlock()
	b.mu.Lock()
	b.at = time.Time{} // read them again
	b.mu.Unlock()
	v, ok := h.savedSettings(ctx)
	if !ok {
		return errors.New("the assistant's settings could not be read")
	}
	fn(&v)
	if proto.IsExternalLauncher(v.Launcher) {
		return i18n.Err("external-adapter.purpose_unsupported")
	}
	if st := h.Store(); st != nil {
		if err := st.PutSetting(ctx, rootSettingsKey, v); err != nil {
			return err
		}
	}
	b.mu.Lock()
	b.cached, b.at = &v, time.Now()
	b.gen++
	b.mu.Unlock()
	return nil
}

// rootSettings are the fields of the root's Settings the models read.
type rootSettings struct {
	MachineID             string   `json:"machine_id"`
	Launcher              string   `json:"launcher"`
	DefaultPermissionMode string   `json:"default_permission_mode,omitempty"`
	Main                  string   `json:"main,omitempty"`
	MainMachineID         string   `json:"main_machine_id,omitempty"`
	LimitFallbacks        []string `json:"limit_fallbacks,omitempty"`
	CollaborationRoles    *bool    `json:"collaboration_roles,omitempty"`
}

// effective is the root's effective: the hello's machine and launcher where the saved settings name none.
func (h *serviceHost) effective(ctx context.Context, v rootSettings) rootSettings {
	def := h.Hello(ctx).Assistant
	if v.MachineID == "" || !slices.Contains(def.Machines, v.MachineID) {
		v.MachineID = def.MachineID
	}
	v.Launcher = cmp.Or(v.Launcher, def.Launcher, "claude")
	return v
}

// Settings is the root's modelSettings: the settings in effect (settingsLastGood, effective), the main conversation's
// computer the one confirmed else the assistant's (mainRouteMachine), collaboration roles on only when saved on
// (settings.BoolOn).
func (h *serviceHost) Settings(ctx context.Context) SettingsView {
	saved, _ := h.settingsLastGood(ctx)
	v := h.effective(ctx, saved)
	mainRoute := cmp.Or(v.MainMachineID, v.MachineID)
	roles := v.CollaborationRoles != nil && *v.CollaborationRoles
	return NewSettingsView(v.MachineID, v.Main, mainRoute, v.Launcher, v.DefaultPermissionMode, v.LimitFallbacks, roles)
}

func (h *serviceHost) SavedLauncher(ctx context.Context) (string, bool) {
	v, ok := h.savedSettings(ctx)
	return v.Launcher, ok
}

func (h *serviceHost) SavedEffectiveLauncher(ctx context.Context) (string, bool) {
	v, ok := h.savedSettings(ctx)
	if !ok {
		return "", false
	}
	return h.effective(ctx, v).Launcher, true
}

// AssistantDefaultLauncher is the root's assistantDefaultLauncher: the cached settings while fresh, else one read that
// does not refresh the cache.
func (h *serviceHost) AssistantDefaultLauncher(ctx context.Context) string {
	var v rootSettings
	b := h.prefs.Load()
	b.mu.Lock()
	if b.cached != nil && (h.Store() == nil || time.Since(b.at) < settingsFresh) {
		v = *b.cached
		b.mu.Unlock()
		return h.effective(ctx, v).Launcher
	}
	b.mu.Unlock()
	if st := h.Store(); st != nil {
		_, _ = st.Setting(ctx, rootSettingsKey, &v)
	}
	return h.effective(ctx, v).Launcher
}

func (h *serviceHost) MainMachine(ctx context.Context) string { return h.Settings(ctx).machineID }

func (h *serviceHost) LauncherNow(ctx context.Context) string {
	if rec, err := h.c.ModelRecord(ctx, "assistant"); err == nil && rec.Binding.Provider != "" {
		return strings.TrimPrefix(rec.Binding.Provider, "launcher.")
	}
	return h.Settings(ctx).launcher
}

func (h *serviceHost) MachineByName(ctx context.Context, id string) (assistantwire.Device, bool) {
	list := h.DeviceList(ctx)
	for _, m := range list {
		if m.ID == id {
			return m, true
		}
	}
	for _, m := range list {
		if strings.EqualFold(m.Name, id) || strings.EqualFold(m.SSHHost, id) {
			return m, true
		}
	}
	return assistantwire.Device{}, false
}

// AdmissionLauncherGroups is the root's admissionLauncherGroups: the launcher groups of the admission setting as
// saved, and whether the gate is on (Enabled nil means on). With no store, nothing saved or a store that cannot be
// read, that is the zero AdmissionSettings: no launcher groups and the gate on (Service.admissionSettings, whose
// cache these tests never fill). The root reads this key; a test that saves it gets its own groups here too.
func (h *serviceHost) AdmissionLauncherGroups(ctx context.Context) ([]LauncherGroup, bool) {
	var v assistantwire.AdmissionSettings
	if st := h.Store(); st != nil {
		if _, err := st.Setting(ctx, "assistant.admission", &v); err != nil {
			v = assistantwire.AdmissionSettings{}
		}
	}
	return v.LauncherGroups, v.Enabled == nil || *v.Enabled
}

// OrcaChatStarts: the root's test Service is given no OrcaChats (Options{}), so no computer starts New Agents as Orca
// chats and a default opens nowhere else (modelsHost.OrcaChatStarts).
func (h *serviceHost) OrcaChatStarts(context.Context, string) bool { return false }

// TaskViews is the root's (modelsHost.TaskViews, the schedule's task views) for a schedule no test edits: the two
// default routines its first read moves over (schedule.DefaultRoutines, in the hub's language), the evening one off.
// No model record names them unless a test saves one. Two things are not modelled, as no moved test reaches them: a
// schedule that cannot be read (the root answers nil, and the models then fail with err_read_tasks; this answer is
// never nil), and labels fixed at that first read (these are in the hub's language at each call). A test that fails
// the schedule's store keys or changes the hub's language moves with that added here.
func (h *serviceHost) TaskViews(ctx context.Context) []assistantwire.TaskView {
	l := h.Lang(ctx)
	return []assistantwire.TaskView{
		{ID: "morning", Label: i18n.T(l, "assistant-schedule.morning"), Repeat: "daily", Enabled: true},
		{ID: "evening", Label: i18n.T(l, "assistant-schedule.evening"), Repeat: "daily"},
	}
}

// NodeSessionsWhere is the root's nodeSessionsWhere: the device layer's cached sessions, none without one (Service.devs
// nil, as the root's tests' Service has). A device layer's sessions are left to the nil Host: no moved test reads them.
func (h *serviceHost) NodeSessionsWhere(machine string, keep func(*proto.Session) bool) ([]proto.Session, int) {
	if h.DeviceLayer() == nil {
		return nil, 0
	}
	return h.serviceHostStub.NodeSessionsWhere(machine, keep)
}

// ProfileChanged: of what the root does when the profile changes, the launcher lists are the models'.
func (h *serviceHost) ProfileChanged(context.Context) { h.c.InvalidateLauncherListCache("") }

// StartEventWrite runs write on its own goroutine, as the root's does before its Service runs.
func (h *serviceHost) StartEventWrite(write func()) { go write() }

func (h *serviceHost) HistoryTimeout() time.Duration { return 5 * time.Second }

// The root's per-request device list memo (devices_list_cache.go): the fake keeps no list, only the marks the models
// read, and the models' settings memo the root's memo turns on with it. The fake has no WithRequestDevices: the root's
// seeds the memo with the devices it is given; the tests that reach it get rootHostM8's (host_m8_test.go).

type requestDeviceMemoKey struct{}

func (h *serviceHost) WithRequestDeviceMemo(ctx context.Context) context.Context {
	return context.WithValue(WithSettingsMemo(ctx), requestDeviceMemoKey{}, true)
}

func (h *serviceHost) WithoutRequestDeviceMemo(ctx context.Context) context.Context {
	if !h.InRequestDeviceMemo(ctx) {
		return ctx
	}
	ctx = context.WithValue(ctx, requestDeviceMemoKey{}, nil)
	return context.WithValue(ctx, SettingsMemoKey{}, nil)
}

func (h *serviceHost) InRequestDeviceMemo(ctx context.Context) bool {
	on, _ := ctx.Value(requestDeviceMemoKey{}).(bool)
	return on
}

// The root's test helpers the moved tests use, for the component on serviceHost.

// modelService is the root's modelService: the component on a hub with the machine server whose hello has no model
// connection (the test sets h.hello.Models), and its store.
func modelService(t *testing.T) (*Component, *serviceHost, *platformtest.MemStore) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.ownModels = true
	st := &platformtest.MemStore{}
	return newServiceOn(t, f, st), f, st
}

// scopeService is the root's scopeService: modelService's component with three computers, "server" (the assistant's),
// "mac", and "work" (carrying legacy WorkMachines metadata), whose nodes take launchers.catalog.
func scopeService(t *testing.T) (*Component, *serviceHost) {
	t.Helper()
	s, f, _ := modelService(t)
	f.sessions["mac"], f.sessions["work"] = nil, nil
	f.hello.Assistant.WorkMachines = []string{"work"}
	f.catalogNodes = true
	return s, f
}

// launcherTestService is the root's launcherTestService: modelService's component with its routes served.
func launcherTestService(t *testing.T) (*Component, http.Handler) {
	s, h, _ := modelService(t)
	return s, h
}

// modelRequest is the root's modelRequest: method on the model configuration, or on its purpose id (on serviceHost,
// or on a host a test wrapped around it).
func modelRequest(s *Component, method, id, body string) *httptest.ResponseRecorder {
	path := "/api/v1/model-config"
	if id != "" {
		path += "/purposes/" + id
	}
	r := httptest.NewRecorder()
	s.host.(http.Handler).ServeHTTP(r, httptest.NewRequest(method, path, strings.NewReader(body)))
	return r
}

// request is the root's request (testkit_fleet's serve): method on path as the app asks it.
func request(s *Component, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set(feedwindow.Header, feedwindow.Feature) // testkit_todo's asApp
	w := httptest.NewRecorder()
	s.host.(*serviceHost).ServeHTTP(w, r)
	return w
}

// getJSON is the root's getJSON (testkit_launcher): GET path's body, failing the test on anything but 200.
func getJSON(t *testing.T, s *Component, path string) []byte {
	t.Helper()
	w := request(s, "GET", path, "")
	if w.Code != 200 {
		t.Fatalf("GET %s: %d %s", path, w.Code, w.Body)
	}
	return w.Body.Bytes()
}

// launcherNamesAt is the root's launcherNamesAt (testkit_launcher): what GET path offers, in order.
func launcherNamesAt(t *testing.T, s *Component, path string) []string {
	t.Helper()
	var body struct {
		Launchers []LauncherWithHealth `json:"launchers"`
	}
	raw := getJSON(t, s, path)
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	names := make([]string, 0, len(body.Launchers))
	for _, l := range body.Launchers {
		names = append(names, l.Name)
	}
	return names
}

// customIDs is the root's customIDs (models_custom_test): the ids of a /model list's custom entries, in order.
func customIDs(res proto.LauncherModels) []string {
	var out []string
	for _, m := range res.Models {
		if m.Custom {
			out = append(out, m.ID)
		}
	}
	return out
}

// machineModels is the root's machineModels (models_custom_test): the /model list of launcher on machine.
func machineModels(t *testing.T, s *Component, machine, launcher string) proto.LauncherModels {
	t.Helper()
	r := request(s, "GET", "/api/v1/machines/"+machine+"/launchers/"+launcher+"/models", "")
	if r.Code != http.StatusOK {
		t.Fatalf("models: %d %s", r.Code, r.Body.String())
	}
	var res proto.LauncherModels
	if err := json.Unmarshal(r.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	return res
}

// mustManagedForNodes is the root's mustManagedForNodes (models_test): what the nodes are given, failing the test on
// an error.
func mustManagedForNodes(t *testing.T, s *Component, ctx context.Context) []proto.ManagedLauncher {
	t.Helper()
	list, err := s.ManagedForNodes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// purposeOf is the root's purposeOf: the purpose id as the model configuration route answers it.
func purposeOf(t *testing.T, s *Component, id string) ModelPurpose {
	t.Helper()
	r := modelRequest(s, "GET", id, "")
	if r.Code != 200 {
		t.Fatalf("%s: %d %s", id, r.Code, r.Body.String())
	}
	var out struct {
		Purpose ModelPurpose `json:"purpose"`
	}
	if err := json.Unmarshal(r.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Purpose
}

// modelRecordOf is what s's model configuration has purpose set to.
func modelRecordOf(t *testing.T, s *Component, purpose string) ModelRecord {
	t.Helper()
	r, err := s.ModelRecord(context.Background(), purpose)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// setModel sets purpose to b in s's model configuration.
func setModel(t *testing.T, s *Component, purpose string, b assistantwire.ModelBinding) {
	t.Helper()
	r := modelRecordOf(t, s, purpose)
	if err := s.SaveModel(context.Background(), purpose, ModelRecord{Revision: r.Revision, Binding: b}); err != nil {
		t.Fatal(err)
	}
}

func rpcCode(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

func storeProfiles(t *testing.T, st *platformtest.MemStore, profiles ...ModelProfile) {
	t.Helper()
	if err := st.PutSetting(context.Background(), ModelProfilesKey, ModelProfiles{Revision: 1, Profiles: profiles}); err != nil {
		t.Fatal(err)
	}
}

func profileStoreSnapshot(st *platformtest.MemStore) (map[string][]byte, int) {
	return maps.Clone(st.RawPrefix("")), st.Puts()
}

func requireProfileStoreUnchanged(t *testing.T, st *platformtest.MemStore, values map[string][]byte, puts int) {
	t.Helper()
	got, n := profileStoreSnapshot(st)
	if !reflect.DeepEqual(got, values) || n != puts {
		t.Fatalf("failed or no-op operation changed stored settings: writes %d -> %d", puts, n)
	}
}

func providerSettings(st *platformtest.MemStore) (map[string][]byte, int) {
	result := maps.Clone(st.RawPrefix(""))
	for key, value := range result {
		result[key] = bytes.Clone(value)
	}
	return result, st.Puts()
}

// withRequestLang is the root's withRequestLang: r with its Accept-Language in its context.
func withRequestLang(r *http.Request) *http.Request {
	if l := i18n.FromRequest(r); l != "" {
		return r.WithContext(i18n.With(r.Context(), l))
	}
	return r
}

// serveHTTP is the root's serveHTTP (bus.go): an app's request the hub relayed (http.request), answered by h's
// routes, an error that is an i18n.Message in the request's language, else in fallback's (the user's).
func serveHTTP(ctx context.Context, h http.Handler, p assistantwire.HTTPRequest, fallback func(context.Context) i18n.Lang) (assistantwire.HTTPResponse, error) {
	target := p.Path
	if p.Query != "" {
		target += "?" + p.Query
	}
	ctx = p.WithContext(ctx)
	r, err := http.NewRequestWithContext(ctx, p.Method, target, bytes.NewReader(p.Body))
	if err != nil {
		return assistantwire.HTTPResponse{}, &rpc.Error{Code: bus.CodeInvalidParams, Message: err.Error()}
	}
	r.Header = p.CanonicalHeader()
	r.ContentLength = int64(len(p.Body))
	if len(p.Body) > 0 {
		r.Body = reqbody.NewRelayed(p.Body)
	}
	r = withRequestLang(r)
	w := &relayRecorder{header: http.Header{}, lang: func() i18n.Lang {
		if l := i18n.FromRequest(r); l != "" {
			return l
		}
		if fallback != nil {
			return fallback(ctx)
		}
		return ""
	}}
	h.ServeHTTP(w, r)
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return assistantwire.HTTPResponse{ShareAuthority: w.shareAuthority, AssistantShareAuthority: w.assistantShareAuthority, Status: w.status, Header: w.header, Body: w.body.Bytes()}.WithBodyGzip(p.AcceptBodyGzip), nil
}

// relayRecorder is the root's recorder (bus.go): a response kept to send back whole.
type relayRecorder struct {
	shareAuthority          *devicewire.ShareAuthority
	assistantShareAuthority *devicewire.AssistantShareAuthority
	header                  http.Header
	status                  int
	body                    bytes.Buffer
	lang                    func() i18n.Lang
}

func (w *relayRecorder) Lang() i18n.Lang {
	if w.lang == nil {
		return ""
	}
	return w.lang()
}

func (w *relayRecorder) SetShareAuthority(a devicewire.ShareAuthority) { w.shareAuthority = &a }
func (w *relayRecorder) SetAssistantShareAuthority(a devicewire.AssistantShareAuthority) {
	w.assistantShareAuthority = &a
}
func (w *relayRecorder) Header() http.Header { return w.header }
func (w *relayRecorder) Grow(n int)          { w.body.Grow(n) }
func (w *relayRecorder) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.body.Write(p)
}
func (w *relayRecorder) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}

const fakeKey = "sk-test-probe-0123456789"

func launcherCall(t *testing.T, mux http.Handler, method, path, body string) (int, string) {
	t.Helper()
	r := httptest.NewRecorder()
	mux.ServeHTTP(r, httptest.NewRequest(method, path, strings.NewReader(body)))
	return r.Code, r.Body.String()
}

func putLaunchers(t *testing.T, s *Component, list ...StoredLauncher) {
	t.Helper()
	if err := s.PutSetting(context.Background(), LaunchersManagedKey, list); err != nil {
		t.Fatal(err)
	}
}

type probeRoundTrip func(*http.Request) (*http.Response, error)

func (f probeRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Intercept every request, including those with the official hostname: no test contacts DeepSeek. Neither write of
// http.DefaultTransport happens while a live component's background catalog read may be reading it.
func interceptProbe(t *testing.T, f probeRoundTrip) {
	t.Helper()
	waitLiveRefreshes()
	old := http.DefaultTransport
	http.DefaultTransport = f
	t.Cleanup(func() {
		waitLiveRefreshes()
		http.DefaultTransport = old
	})
}

func probeResponse(r *http.Request, status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}
}

// noCatalog is the root's noCatalog (testkit_models): a fake gateway without a model catalog. Since #25509 a read of
// the provider list starts a background GET /v1/models per managed gateway; it answers that and local node port probes
// 404, so h sees only the calls under test.
func noCatalog(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && (r.URL.Path == "/v1/models" || r.URL.Path == "/" && (r.UserAgent() == "persona-ports" || r.UserAgent() == compat.PortProbeAgent)) {
			http.NotFound(w, r)
			return
		}
		h(w, r)
	})
}

// jsonText is v as JSON text (the root's inbox_group.go).
func jsonText(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func healthState(s *Component, machine, launcher string) LauncherHealth {
	r, _ := s.LauncherHealth(context.Background(), machine, launcher)
	return r
}

// viaDevs answers model.http as a node would, or with err.
type viaDevs struct {
	DeviceLayer
	calls atomic.Int32
	viaMu sync.Mutex
	err   error
	saw   proto.ModelHTTPParams
}

func (d *viaDevs) getErr() error                          { d.viaMu.Lock(); defer d.viaMu.Unlock(); return d.err }
func (d *viaDevs) Has(id string) bool                     { return id == "server" }
func (d *viaDevs) Canonical(id string) string             { return id }
func (d *viaDevs) List() []devices.Summary                { return nil }
func (d *viaDevs) Summary(string) (devices.Summary, bool) { return devices.Summary{}, false }
func (d *viaDevs) ConnectedAt(string) time.Time           { return time.Time{} }
func (d *viaDevs) CallNode(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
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

// fakeLauncherSecrets is a provider extension for exv:// references, with what extmgr keeps of launcher keys: values
// by reference, every resolution that reached the provider noted, a kept value answering until it is revoked.
type fakeLauncherSecrets struct {
	mu       sync.Mutex
	values   map[string]string
	resolved []string // reference|launcher|machine
	forgot   []string
	// keeps: keep values as extmgr does (off: every use asks the provider). kept is what is kept, by
	// reference|launcher|machine; away: references whose provider cannot be asked now (not signed in).
	keeps bool
	kept  map[string]string
	away  map[string]bool
	// channelAsks counts ChannelSecret calls: a channel's key asks only on a save or a rotation.
	channelAsks int
}

func keptName(ref, launcher, machine string) string { return ref + "|" + launcher + "|" + machine }

func vaultResolutionError(code string) error {
	message := i18n.Err("hub-extension_secrets."+code, i18n.Args{"provider": "Example Vault"})
	return NewSecretResolutionError(code, 0, message, message)
}

// resolve is the provider's answer for ref, as extmgr's resolveSecret takes it (f.mu held): a revoking failure drops
// what is kept of ref.
func (f *fakeLauncherSecrets) resolve(ref, launcher, machine string) (string, error) {
	f.resolved = append(f.resolved, keptName(ref, launcher, machine))
	if f.away[ref] {
		return "", vaultResolutionError("not_signed_in")
	}
	if v, ok := f.values[ref]; ok {
		return v, nil
	}
	for k := range f.kept {
		if strings.HasPrefix(k, ref+"|") {
			delete(f.kept, k)
		}
	}
	return "", vaultResolutionError("not_found")
}

func (f *fakeLauncherSecrets) keep(ref, launcher, machine, v string) {
	if f.kept == nil {
		f.kept = map[string]string{}
	}
	for k := range f.kept {
		if strings.HasPrefix(k, ref+"|"+launcher+"|") {
			f.kept[k] = v
		}
	}
	f.kept[keptName(ref, launcher, machine)] = v
}

func (f *fakeLauncherSecrets) LauncherSecret(_ context.Context, ref, launcher, machine string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.kept[keptName(ref, launcher, machine)]
	if ok && f.keeps {
		return v, nil
	}
	fresh, err := f.resolve(ref, launcher, machine)
	switch {
	case err == nil:
		f.keep(ref, launcher, machine, fresh)
	case ok && f.keeps && f.away[ref]:
		return v, nil
	}
	return fresh, err
}

func (f *fakeLauncherSecrets) RefreshLauncherSecret(_ context.Context, ref, launcher, machine string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, err := f.resolve(ref, launcher, machine)
	if err == nil {
		f.keep(ref, launcher, machine, v)
	}
	return err
}

// ChannelSecret asks the provider every time, keeping nothing (extmgr's does the same): noted as ref|channel|.
func (f *fakeLauncherSecrets) ChannelSecret(_ context.Context, ref, channel string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.channelAsks++
	return f.resolve(ref, channel, "")
}

func (f *fakeLauncherSecrets) ForgetLauncherSecrets(launcher string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.forgot = append(f.forgot, launcher)
	for k := range f.kept {
		if strings.Split(k, "|")[1] == launcher {
			delete(f.kept, k)
		}
	}
}

func (f *fakeLauncherSecrets) RetainLauncherSecrets(_ context.Context, keep func(launcher, machine, reference string) bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k := range f.kept {
		p := strings.Split(k, "|")
		if !keep(p[1], p[2], p[0]) {
			delete(f.kept, k)
			f.forgot = append(f.forgot, k)
		}
	}
}

func (f *fakeLauncherSecrets) SecretProviderOf(ref string) (extension.SecretProvider, bool) {
	if !strings.HasPrefix(ref, "exv://") {
		return extension.SecretProvider{}, false
	}
	return extension.SecretProvider{Extension: "example-vault", Contribution: "vault", Name: "Example Vault"}, true
}

func (f *fakeLauncherSecrets) SecretReference(_ context.Context, ref string) *SecretReferenceView {
	return &SecretReferenceView{Provider: "example-vault", ProviderName: "Example Vault", Reference: ref, Title: "Item › " + ref[strings.LastIndex(ref, "/")+1:]}
}

// setSettings is the root's setSettings: fn applied to the root's own settings and saved, then what the root does when
// they change, of which the models' part is ProfileChanged (Service.settingsChanged).
func setSettings(t testing.TB, s *Component, fn func(*rootSettings)) {
	t.Helper()
	h := s.host.(*serviceHost)
	if err := h.updateSettings(context.Background(), fn); err != nil {
		t.Fatal(err)
	}
	h.ProfileChanged(context.Background())
}

// setCollaborationRoles is the root's setCollaborationRoles: collaboration roles saved on or off.
func setCollaborationRoles(t testing.TB, s *Component, on bool) {
	t.Helper()
	if err := s.host.(*serviceHost).updateSettings(context.Background(), func(v *rootSettings) { v.CollaborationRoles = &on }); err != nil {
		t.Fatal(err)
	}
}

// setSessions replaces the sessions machine has (fakeHub.setSessions), on the hub and in the session lookup the
// component reads them from.
func (h *serviceHost) setSessions(machine string, list ...proto.Session) {
	h.mu.Lock()
	h.sessions[machine] = slices.Clone(list)
	h.mu.Unlock()
	if h.FakeBase != nil {
		h.SetSessions(machine, list...)
	}
}

// profilesOf is the root's profilesOf (testkit_models): the model profiles as the component shows them.
func profilesOf(t *testing.T, s *Component) ModelProfilesView {
	t.Helper()
	v, err := s.ModelProfilesView(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func jsonInt(n int64) string {
	raw, _ := json.Marshal(n)
	return string(raw)
}

// rawSetting is the root's rawSetting (testkit_models): key's value as the store holds it.
func rawSetting(t *testing.T, s *Component, key string) string {
	t.Helper()
	var raw json.RawMessage
	if _, err := s.host.Store().Setting(context.Background(), key, &raw); err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// putRawSetting is the root's putRawSetting (testkit_models): raw stored under key, as an older hub wrote it.
func putRawSetting(t *testing.T, s *Component, key, raw string) {
	t.Helper()
	if err := s.host.Store().PutSetting(context.Background(), key, json.RawMessage(raw)); err != nil {
		t.Fatal(err)
	}
}

// launcherHealthHub is the root's launcherHealthHub (testkit_launcher): a hub with three machines (the assistant's
// "server", a broken "l4", a healthy "box") that all run the launcher "work", which model settings › Agents starts with.
func launcherHealthHub(t *testing.T) (*Component, *serviceHost) {
	t.Helper()
	wasStagger := HealthStagger
	HealthStagger = 40 * time.Millisecond // the real one would add half a minute to every round here
	t.Cleanup(func() { HealthStagger = wasStagger })
	f := newFakeHub().withMachine()
	f.sessions["l4"], f.sessions["box"] = nil, nil
	f.devices = []assistantwire.Device{
		{ID: "server", Name: "server", Home: "/home/me", Online: true, Reachable: true},
		{ID: "l4", Name: "l4", Home: "/home/me", SSHHost: "l4-ssh", Online: true, Reachable: true},
		{ID: "box", Name: "box", Home: "/Users/me", Online: true, Reachable: true},
	}
	f.launcherList = []proto.Launcher{{Name: "work"}}
	f.checks = map[string]proto.LauncherCheck{
		"l4/work": {Agent: "claude", Error: `API Error: 400 Bare Claude model name cannot be routed`},
	}
	f.hello.Agents.LauncherHealth.Enabled = new(true) // off unless hub.json says so
	s := newTestService(t, f)
	setModel(t, s, "agent.new", assistantwire.ModelBinding{Provider: "launcher.work"})
	return s, f
}

// checkedNow is the root's checkedNow (launcher_health_terminal_test): the launchers.check calls so far, as
// "machine/launcher".
func checkedNow(f *serviceHost) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.checked...)
}

// checkedCount is the root's checkedCount (launcher_health_limit_test): how many launchers.check calls key got.
func checkedCount(f *serviceHost, key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, k := range f.checked {
		if k == key {
			n++
		}
	}
	return n
}

// editHealth is the root's editHealth (launcher_health_limit_test): edit run on launcher's record on machine.
func editHealth(s *Component, machine, launcher string, edit func(*LauncherHealth)) {
	target := s.ResolveHealthTarget(context.Background(), machine, launcher)
	s.health.Mu.Lock()
	defer s.health.Mu.Unlock()
	r, _ := s.health.RecordFor(machine, launcher, target)
	edit(r)
}

// postJSON is the root's postJSON (launcher_health_test): POST path's body, failing the test on anything but 200.
func postJSON(t *testing.T, s *Component, path string) []byte {
	t.Helper()
	w := request(s, "POST", path, "")
	if w.Code != 200 {
		t.Fatalf("POST %s: %d %s", path, w.Code, w.Body)
	}
	return w.Body.Bytes()
}

// mainChatFixture is the root's mainChatFixture (testkit_launcher): the machine server listing claude, a codex
// launcher, a paseo relay, an Antigravity runtime and traex, and two managed gateways.
func mainChatFixture(t *testing.T) (*Component, *serviceHost) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.launcherList = []proto.Launcher{
		{Name: "claude"},
		{Name: "cx", Agent: "codex"},
		{Name: "cc-relay", Source: "paseo"},
		{Name: "agy-rt", Source: "agy", Agent: "agy", Assistant: true},
		{Name: "traex", Agent: "traex", BaseURL: "(traex)"},
	}
	s := newTestService(t, f)
	putLaunchers(t, s,
		StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw", BaseURL: "https://gw.example", Model: "m1"}},
		StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "codex-gw", Agent: "codex", BaseURL: "https://gw.example/v1", Model: "gpt"}})
	return s, f
}

// pickFixture is the root's pickFixture (testkit_models): mainChatFixture with two more gateways (one shared with no
// computer, one that skips the agent's own service), the main chat on gw, and the main, a side and an agent session.
func pickFixture(t *testing.T) (*Component, *serviceHost) {
	t.Helper()
	s, f := mainChatFixture(t)
	putLaunchers(t, s,
		StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw", BaseURL: "https://gw.example", Model: "m1"}},
		StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "codex-gw", Agent: "codex", BaseURL: "https://gw.example/v1", Model: "gpt"}},
		StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "far", BaseURL: "https://far.example", Model: "m2"}, Share: ShareNone},
		StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "own", BaseURL: "https://own.example", Model: "m3", OwnService: proto.OwnServiceSkip}})
	f.ownServices = map[string]proto.OwnServiceState{"server/claude": {Agent: "claude", Known: true, Own: true}}
	setModel(t, s, "assistant", assistantwire.ModelBinding{Provider: "launcher.gw"})
	setSettings(t, s, func(v *rootSettings) { v.Main = "main" })
	f.setSessions("server", proto.Session{SessionID: "main", Assistant: true, Launcher: "gw"},
		proto.Session{SessionID: "side", Assistant: true, Launcher: "cx", Model: "gpt-5"},
		proto.Session{SessionID: "agent", Launcher: "claude"})
	return s, f
}

// externalTestLauncher is the root's externalTestLauncher (testkit_models): an external adapter's launcher with two
// models.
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

// externalPickFixture is the root's externalPickFixture (testkit_models): pickFixture whose computer lists the
// external launcher too and keeps an external inventory.
func externalPickFixture(t *testing.T) (*Component, *serviceHost, proto.Launcher) {
	t.Helper()
	s, f := pickFixture(t)
	l := externalTestLauncher()
	f.mu.Lock()
	f.launcherList = append(f.launcherList, l)
	f.devices = []assistantwire.Device{{ID: "server", Name: "Computer", Online: true, Reachable: true, ExternalInventory: true}}
	f.agentModels = map[string][]proto.AgentModel{l.Name: l.External.Models}
	f.mu.Unlock()
	return s, f, l
}

// providerReadFailureStore began as the root's store of that name (models_read_failure_test), now providerReadFaults,
// which lacks the afterWrite mode only these tests use. Only managed-provider reads fail; writes and unrelated settings
// remain available. A selected read fails once, so an unchecked reread can appear healthy again. Its recover is in
// host_m8_test.go, beside the tests that call it.
type providerReadFailureStore struct {
	*platformtest.MemStore
	faultMu           sync.Mutex
	reads, failAt     int
	afterWrite, wrote bool
}

func (st *providerReadFailureStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == LaunchersManagedKey {
		st.faultMu.Lock()
		st.reads++
		fail := st.failAt == st.reads || st.failAt < 0 || st.afterWrite && st.wrote
		st.faultMu.Unlock()
		if fail {
			return false, errors.New("synthetic managed-provider read failure")
		}
	}
	return st.MemStore.Setting(ctx, key, out)
}

func (st *providerReadFailureStore) PutSetting(ctx context.Context, key string, value any) error {
	err := st.MemStore.PutSetting(ctx, key, value)
	if err == nil && key == LaunchersManagedKey {
		st.faultMu.Lock()
		st.wrote = true
		st.faultMu.Unlock()
	}
	return err
}

// providerPushes is the root's providerPushes (models_read_failure_test): the launchers.managed calls so far.
func providerPushes(f *serviceHost) []assistantwire.DeviceCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var result []assistantwire.DeviceCall
	for _, call := range f.calls {
		if call.Method == assistantwire.DeviceLaunchersManaged {
			result = append(result, call)
		}
	}
	return result
}

// providerReadFixture is the root's providerReadFixture (models_read_failure_test): an API provider and a runnable
// one seeded through the real handlers, every secret synthetic, the machine's shell aliases importAliases (the root's
// fixture hub answers launchers.zshrc with them; here its nodes do), and the store failing as providerReadFailureStore says.
func providerReadFixture(t *testing.T) (*Component, *serviceHost, *providerReadFailureStore) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.ownModels = true
	f.answerNode(assistantwire.DeviceLaunchersZshrc, func(string, json.RawMessage) (any, error) {
		return map[string]any{"aliases": importAliases}, nil
	})
	st := &platformtest.MemStore{}
	s := newServiceOn(t, f, st)
	for _, body := range []string{
		`{"name":"old_api","kind":"api","api":"responses","base_url":"https://api.example.com/v1","model":"original","api_key":"synthetic-api-key"}`,
		`{"name":"old_launcher","base_url":"https://gw.example.com","model":"original","api_key":"sk-test-import-a","headers":"X-Test: synthetic-launcher-header","env":"X_TEST_TOKEN=synthetic-env","args":["--verbose"],"effort":"high"}`,
	} {
		if r := request(s, "POST", "/api/v1/launchers", body); r.Code != http.StatusOK {
			t.Fatalf("seed: %d %s", r.Code, r.Body)
		}
	}
	// Keep API fallback purposes on the surviving gateway, so deletion tests exercise an unused provider.
	for _, id := range []string{"kb", "inbox.triage"} {
		if err := st.PutSetting(context.Background(), ModelRecordKey(id), ModelRecord{Revision: 1, Binding: assistantwire.ModelBinding{Provider: "launcher.old_launcher"}}); err != nil {
			t.Fatal(err)
		}
	}
	// Settle display caches before counting mutation effects.
	s.LauncherViews(context.Background())
	fault := &providerReadFailureStore{MemStore: st}
	f.SetStore(fault)
	return s, f, fault
}

// storedProviders is the root's storedProviders (models_read_failure_test): the managed providers st holds.
func storedProviders(t *testing.T, st *platformtest.MemStore) []StoredLauncher {
	t.Helper()
	var list []StoredLauncher
	if _, err := st.Setting(context.Background(), LaunchersManagedKey, &list); err != nil {
		t.Fatal(err)
	}
	return list
}

const providerEditBody = `{"kind":"api","api":"responses","base_url":"https://api.example.com/v1","model":"edited"}`
const providerImportBody = `{"machine":"server","providers":["gcc","kcc"]}`

// Values only an import's secrets hold: none may reach a preview or an answer (testkit_models).
const (
	importEnvSecret   = "env-test-secret-value"
	importProxySecret = "proxy-test-password"
)

// importAliases are the root's (testkit_models): fake aliases only, no real gateway, key or header.
var importAliases = []ZshrcAlias{
	{Alias: "gcc", Command: "claude", File: "~/.bashrc", Env: map[string]string{"ANTHROPIC_BASE_URL": "https://gw.example.com", "ANTHROPIC_API_KEY": importKeyA,
		"ANTHROPIC_MODEL": "glm-5", "ANTHROPIC_CUSTOM_HEADERS": importHeader, "DISABLE_TELEMETRY": "1",
		"CLAUDE_CODE_MAX_OUTPUT_TOKENS": "64000", "GATEWAY_LABEL": "team blue", "AWS_SECRET_ACCESS_KEY": importEnvSecret,
		"HTTPS_PROXY": "http://user:" + importProxySecret + "@proxy.example.com:8080", "EXTRA_MARK": importEnvSecret + "-kept"}},
	{Alias: "gcc2", Command: "claude", Env: map[string]string{"ANTHROPIC_BASE_URL": "https://gw.example.com", "ANTHROPIC_API_KEY": importKeyA,
		"ANTHROPIC_MODEL": "glm-air"}},
	{Alias: "kcc", Command: "claude", Env: map[string]string{"ANTHROPIC_BASE_URL": "https://k.example.com", "ANTHROPIC_AUTH_TOKEN": importKeyB,
		"ANTHROPIC_MODEL": "kimi-k3[1m]"}},
}

// previewProviders is the root's previewProviders (models_import_test): the import preview's providers, failing the
// test on an error or none.
func previewProviders(t *testing.T, mux http.Handler) []ImportedProvider {
	t.Helper()
	r := importRequest(mux, "GET", "")
	if r.Code != 200 {
		t.Fatalf("%d %s", r.Code, r.Body.String())
	}
	var out struct {
		Providers []ImportedProvider `json:"providers"`
	}
	if err := json.Unmarshal(r.Body.Bytes(), &out); err != nil || len(out.Providers) == 0 {
		t.Fatalf("%s: %v", r.Body.String(), err)
	}
	return out.Providers
}

// previewSources is the root's previewSources (models_import_test): the preview's sources of its first provider.
func previewSources(t *testing.T, mux http.Handler) []ImportSource {
	t.Helper()
	return previewProviders(t, mux)[0].Sources
}

// The alias every hide case imports from m1 ("Laptop"): its own gateway and key (testkit_models).
var hideAlias = ZshrcAlias{Alias: "acc", Command: "claude", File: "~/.bashrc", Env: map[string]string{
	"ANTHROPIC_BASE_URL": "https://a.example.com", "ANTHROPIC_API_KEY": importKeyA, "ANTHROPIC_MODEL": "a1"}}

// hideRemote is what another computer's node answers for its own aliases (err: no answer).
type hideRemote struct {
	aliases []ZshrcAlias
	err     error
}

// hideTestHub is the root's hideTestHub (testkit_models): an import hub with three computers, the assistant's
// (server), m1 (Laptop, imported from) and m2 (Studio); rc are their rc-file launchers.
func hideTestHub(t *testing.T, aliases []ZshrcAlias, rc map[string][]proto.Launcher) (*Component, http.Handler) {
	t.Helper()
	s, mux, _ := hideTestHubOn(t, &platformtest.MemStore{}, aliases, rc, nil)
	return s, mux
}

// hideTestHubOn is the root's hideTestHubOn (testkit_models): hideTestHub on store st, the other computers answering
// their own aliases from remote (none: they have none); asked are the computers other than m1 asked for theirs.
func hideTestHubOn(t *testing.T, st platform.Store, aliases []ZshrcAlias, rc map[string][]proto.Launcher, remote map[string]hideRemote) (*Component, http.Handler, *[]string) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.ownModels = true
	s := newServiceOn(t, f, st)
	f.devices = []assistantwire.Device{{ID: "server", Name: "server", Online: true, Reachable: true}, {ID: "m1", Name: "Laptop", Online: true, Reachable: true},
		{ID: "m2", Name: "Studio", Online: true, Reachable: true}}
	for _, d := range f.devices {
		f.sessions[d.ID] = nil // a node answers there
	}
	f.zshrc = rc
	var mu sync.Mutex
	asked := []string{}
	old := ZshrcAliases
	underLock := 0
	ZshrcAliases = func(_ context.Context, _ *Component, machine string) ([]ZshrcAlias, error) {
		if machine == "m1" {
			return aliases, nil
		}
		// No node is asked while the configuration lock is held (the import asks before it takes the lock).
		free := s.models.Mu.TryLock()
		if free {
			s.UnlockModels()
		}
		mu.Lock()
		asked = append(asked, machine)
		if !free {
			underLock++
		}
		mu.Unlock()
		return remote[machine].aliases, remote[machine].err
	}
	t.Cleanup(func() {
		ZshrcAliases = old
		if underLock > 0 {
			t.Errorf("%d computers were asked for their aliases under the configuration lock", underLock)
		}
	})
	return s, f, &asked
}

// settingsFaultStore is the root's (testkit_models): a MemStore that counts reads by key, fails reads of failRead,
// fails selected batch writes, and runs onRead before a read is answered. The root's failing prefix reads and failing
// second write are left out: no test here uses them.
type settingsFaultStore struct {
	*platformtest.MemStore
	mu        sync.Mutex
	reads     map[string]int
	failRead  string
	failBatch string
	onRead    func(st *settingsFaultStore, key string, n int)
}

func newSettingsFaultStore() *settingsFaultStore {
	return &settingsFaultStore{MemStore: &platformtest.MemStore{}, reads: map[string]int{}}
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
	return st.MemStore.Setting(ctx, key, out)
}

func (st *settingsFaultStore) PutSettings(ctx context.Context, values map[string]any) error {
	st.mu.Lock()
	failBatch := st.failBatch
	st.mu.Unlock()
	if _, ok := values[failBatch]; ok && failBatch != "" {
		return errors.New("database unavailable")
	}
	return st.MemStore.PutSettings(ctx, values)
}

func (st *settingsFaultStore) setFailRead(key string) {
	st.mu.Lock()
	st.failRead = key
	st.mu.Unlock()
}

func (st *settingsFaultStore) setFailBatch(key string) {
	st.mu.Lock()
	st.failBatch = key
	st.mu.Unlock()
}

func (st *settingsFaultStore) setOnRead(fn func(st *settingsFaultStore, key string, n int)) {
	st.mu.Lock()
	st.onRead = fn
	st.mu.Unlock()
}

func (st *settingsFaultStore) readCount(key string) int {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.reads[key]
}
