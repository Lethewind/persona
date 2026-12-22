package models

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// What the model-configuration, tier, pick, provider and agent tests that moved here from fifteen root test files
// (models_tier_alias, models_read_failure, models_inbox_agent, model_pick, models_config_dir, tier_pick,
// tier_model_catalog, models_external_directory, models_lark_agent, model_profile_tools, models_main,
// models_assistant_fit, channel_alias_title, model_profile_managed and requested_model; #7891) need beyond what earlier
// moves gave the host: copies of root test helpers the root keeps for its own tests, and two of the root fake hub's
// records. What earlier moves added is used as it is: serviceHost's helpers, downStoreL1's and errorOfL1's kin
// (host_l1_test.go), pickerServiceL2 and testResolveL2 (host_l2_test.go), putTierProfilesL3, storedTiersL3 and tierOfL3
// (host_l3_test.go), and the device layer setDevsT5 gives (host_t5_test.go). Each copy says what of the root's it is;
// names another move may add too carry the suffix M8. None is a method of serviceHost.

// settingsFaultStoreM8 is the root's settingsFaultStore (testkit_models) as these tests use it: serviceHost's copy
// (settingsFaultStore: reads counted by key, a failing read, the read hook), plus the root's count of prefix reads,
// which that copy left out. The count is kept under the copy's mutex, as the root keeps it under its own. The root's
// failing prefix read and failing second write are left out: no test here sets them.
type settingsFaultStoreM8 struct {
	*settingsFaultStore
	prefixReads int
}

func newSettingsFaultStoreM8() *settingsFaultStoreM8 {
	return &settingsFaultStoreM8{settingsFaultStore: newSettingsFaultStore()}
}

func (st *settingsFaultStoreM8) SettingsPrefix(ctx context.Context, prefix string) (map[string]json.RawMessage, error) {
	st.mu.Lock()
	st.prefixReads++
	st.mu.Unlock()
	return st.MemStore.SettingsPrefix(ctx, prefix)
}

// chatAliasFixtureM8 is the root's chatAliasFixture (models_tier_alias_test): a Chat Completions provider "chat" with
// a sealed key whose tier fields map sonnet and the small model, on a store that counts its reads.
func chatAliasFixtureM8(t *testing.T) (*Component, *serviceHost, *settingsFaultStoreM8) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.ownModels = true
	st := newSettingsFaultStoreM8()
	s := newServiceOn(t, f, st)
	key, err := s.SealKey("chat-alias-test-key")
	if err != nil {
		t.Fatal(err)
	}
	putLaunchers(t, s, StoredLauncher{ManagedLauncher: proto.ManagedLauncher{
		Name: "chat", Kind: "api", API: "chat", BaseURL: "https://chat.example.com",
		Model: "gw/default", SonnetModel: "gw/sonnet", SmallModel: "gw/fast",
	}, KeySealed: key})
	return s, f, st
}

// clearChatAliasTiersM8 is the root's clearChatAliasTiers (models_tier_alias_test): the provider saved with its tier
// fields cleared, as the provider route answers it. The route is served by whatever host s has (appCallsHostM8 serves
// serviceHost's).
func clearChatAliasTiersM8(t *testing.T, s *Component) (int, string) {
	t.Helper()
	body := `{"kind":"api","api":"chat","base_url":"https://chat.example.com","model":"gw/default","small_model":"","sonnet_model":"","haiku_model":""}`
	return launcherCall(t, s.host.(http.Handler), "PUT", "/api/v1/launchers/chat", body)
}

// putAliasRecordM8 is the root's putAliasRecord (models_tier_alias_test): a model record written straight to the store.
func putAliasRecordM8(t *testing.T, st *settingsFaultStoreM8, key string, revision int64, binding assistantwire.ModelBinding) {
	t.Helper()
	if err := st.PutSetting(context.Background(), key, ModelRecord{Revision: revision, Binding: binding}); err != nil {
		t.Fatal(err)
	}
}

// appCallsHostM8 is serviceHost with the root fake hub's record of the app calls (fakeHub.appCalls): every call the
// component makes to the hub's apps, noted under the hub's lock and then answered as serviceHost answers it. The root's
// fake notes only the calls a test answers itself (none in these tests), so its list never holds the plugins app's
// calls; this one notes them all.
type appCallsHostM8 struct {
	*serviceHost
	appCalls []assistantwire.AppCall
}

func (h *appCallsHostM8) AppCall(ctx context.Context, app, method string, params any, out any) error {
	raw, _ := json.Marshal(params)
	h.mu.Lock()
	h.appCalls = append(h.appCalls, assistantwire.AppCall{AppID: app, Method: method, Params: raw})
	h.mu.Unlock()
	return h.serviceHost.AppCall(ctx, app, method, params, out)
}

// chatAliasAppCallsFixtureM8 is chatAliasFixtureM8 whose component asks its hub's apps through appCallsHostM8, the hub
// whose app calls the root's chatAliasFixture let a test read.
func chatAliasAppCallsFixtureM8(t *testing.T) (*Component, *appCallsHostM8, *settingsFaultStoreM8) {
	t.Helper()
	s, f, st := chatAliasFixtureM8(t)
	h := &appCallsHostM8{serviceHost: f}
	s.host = h
	return s, h, st
}

// recover is the root's providerReadFaults.recover (models_read_failure_test), and also ends the afterWrite mode,
// which only these tests use: managed-provider reads work again. serviceHost's copy of the store left it out until
// the tests that call it moved here.
func (st *providerReadFailureStore) recover() {
	st.faultMu.Lock()
	defer st.faultMu.Unlock()
	st.failAt, st.afterWrite = 0, false
}

// appRequestM8 is the root's appRequest (testkit_models): an app's request as the hub relays it (http.request), in
// lang, served by the component's routes on the host.
func appRequestM8(t *testing.T, s *Component, method, path, body, lang string) *httptest.ResponseRecorder {
	t.Helper()
	path, query, _ := strings.Cut(path, "?")
	res, err := serveHTTP(context.Background(), s.host.(*serviceHost), assistantwire.HTTPRequest{Method: method, Path: path, Query: query, Body: []byte(body),
		Header: map[string][]string{"Accept-Language": {lang}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	w.Code = res.Status
	w.Body.Write(res.Body)
	return w
}

// setExternalAdvertisementM8 is the root's setExternalAdvertisement (models_external_test): the computer's launcher
// list advertises l in place of the launcher of its name, with l's models.
func setExternalAdvertisementM8(f *serviceHost, l proto.Launcher) {
	f.mu.Lock()
	defer f.mu.Unlock()
	list := slices.Clone(f.launcherList)
	for i := range list {
		if list[i].Name == l.Name {
			list[i] = l
		}
	}
	f.launcherList = list
	f.agentModels[l.Name] = l.External.Models
}

// testChannelM8 is the root's testChannel (testkit_task): an execution channel on a fake gateway with two endpoints,
// one model and the Claude Code and Codex bindings.
const testChannelM8 = `{"base_url":"https://gw.example.com","api_key":"` + fakeKey + `",
	"endpoints":["anthropic_messages","openai_responses"],
	"models":[{"canonical":"m1","efforts":["low","high"]}],
	"bindings":[{"runtime":"claude","alias":"gw-claude"},{"runtime":"codex","alias":"gw-codex","model":"m1"}]}`

// managedProfileServiceM8 is the root's managedProfileService (testkit_models): modelService's component with the
// device layer the root's profileToolsDevices gives (the machine "server" with the main conversation and an ordinary
// session) and a gateway "gw".
func managedProfileServiceM8(t *testing.T) (*Component, *serviceHost, *platformtest.MemStore) {
	t.Helper()
	s, f, st := modelService(t)
	d := newFleetDevsT5()
	d.add("server", "Server")
	d.setSessions("server", []proto.Session{{SessionID: "main", Cwd: "/home/u/.persona/assistant"},
		{SessionID: "ordinary", Cwd: "/code/app", PaneID: "pane-1"}})
	f.setDevsT5(d)
	putLaunchers(t, s, StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw", Model: "live-main", SmallModel: "live-small", Effort: "low"}})
	return s, f, st
}

// managedJSONM8 is the root's managedJSON (testkit_models): value as JSON text.
func managedJSONM8(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// managedProfileM8 is the root's managedProfile (testkit_models): profile id as the component shows it.
func managedProfileM8(t *testing.T, s *Component, id string) ModelProfileView {
	t.Helper()
	view := profilesOf(t, s)
	i := slices.IndexFunc(view.Profiles, func(p ModelProfileView) bool { return p.ID == id })
	if i < 0 {
		t.Fatalf("profile %s missing from %+v", id, view.Profiles)
	}
	return view.Profiles[i]
}

// rootHostM8 is the nil Host with the root's answers (models_wire.go's modelsHost) to what these tests reach and
// serviceHost leaves to the nil Host: where a conversation runs, the logical conversations' picks, index and execution
// machine, whether a store is installed, and a context holding the request's devices. Each answers as the root's
// Service does for these tests' hubs and stores and goes on to the Host it wraps (the nil Host's panic) where the root
// would need more than these tests give it. It wraps what already stands in for the nil Host (rootHostL2,
// deviceSessionsHostT5), so a host has all of them whichever is given first; serviceHost's own methods come first.
type rootHostM8 struct {
	Host
	h *serviceHost
}

// PhysicalDeviceLayer is absent from this lightweight test host.
func (rootHostM8) PhysicalDeviceLayer() DeviceLayer { return nil }

// withRootHostM8 gives f's nil Host the root's answers (rootHostM8) once, before the test runs anything on it. It
// wraps what already stands in for the nil Host; on a nil Host it wraps a new deviceSessionsHostT5, the stand-in
// setDevsT5 would give, and a later setDevsT5 keeps it.
func withRootHostM8(f *serviceHost) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch inner := f.serviceHostStub.Host.(type) {
	case rootHostM8:
	case nil:
		f.serviceHostStub.Host = rootHostM8{Host: deviceSessionsHostT5{h: f}, h: f}
	default:
		f.serviceHostStub.Host = rootHostM8{Host: inner, h: f}
	}
}

// LogicalRefusal is the root's logicalRefusal (logical_calls.go): a bad request carrying the non-delivery receipt, and
// for explicit_switch_required its reason, which the apps answer with a switch.
func (r rootHostM8) LogicalRefusal(ctx context.Context, code string) error {
	data := json.RawMessage(`{"delivered":"none"}`)
	if code == "explicit_switch_required" {
		data = json.RawMessage(`{"delivered":"none","reason":"explicit_switch_required"}`)
	}
	return &rpc.Error{Code: assistantwire.CodeBadRequest, Message: i18n.T(i18n.From(ctx), "assistant-conversation_segments."+code), Data: data}
}

// logicalStoreM8 is what the root's logical conversation stores (ports.LogicalConversationStore, and the
// logicalPickStore over it) have and no store in these tests has: a store without it is neither.
type logicalStoreM8 interface {
	LogicalConversations(context.Context) ([]db.LogicalConversation, error)
}

// ConversationMachine is the root's conversationMachine (directions.go) up to its main-conversation rule: machine
// when the request named one, the assistant's machine for no conversation, the main conversation's route machine for
// the main one. Past that the root asks the computers' session lists and the directions, which these tests never reach.
func (r rootHostM8) ConversationMachine(ctx context.Context, sid, machine string) string {
	if machine != "" {
		return machine
	}
	cfg := r.h.Settings(ctx)
	if sid == "" {
		return cfg.machineID
	}
	if cfg.main != "" && cfg.main == sid {
		return cfg.mainRouteMachine
	}
	return r.Host.ConversationMachine(ctx, sid, machine)
}

// LogicalExecutionMachine is the root's logicalExecutionMachine (logical_pick.go) on a store that keeps no logical
// conversations: machine itself.
func (r rootHostM8) LogicalExecutionMachine(ctx context.Context, machine, session string) string {
	if _, ok := r.h.Store().(logicalStoreM8); !ok {
		return machine
	}
	return r.Host.LogicalExecutionMachine(ctx, machine, session)
}

// LogicalUpdatePick is the root's logicalUpdatePick (logical_pick.go) on a store that keeps no logical conversations:
// the pick is not a logical conversation's, so the component's own book takes it.
func (r rootHostM8) LogicalUpdatePick(ctx context.Context, session string, change func(ModelPick, bool) (*ModelPick, bool)) (bool, error) {
	if _, ok := r.h.Store().(logicalStoreM8); !ok {
		return false, nil
	}
	return r.Host.LogicalUpdatePick(ctx, session, change)
}

// LogicalPickConversation is the root's logicalPickConversation (logical_pick.go) on a store that keeps no logical
// conversations: the conversation is no logical one, so its pick is the component's own.
func (r rootHostM8) LogicalPickConversation(ctx context.Context, machine, session string) (*db.LogicalConversation, error) {
	if _, ok := r.h.Store().(logicalStoreM8); !ok {
		return nil, nil
	}
	return r.Host.LogicalPickConversation(ctx, machine, session)
}

// LogicalIndex is the root's logicalIndex (logical_devices.go) on a store that keeps no logical conversations: none.
func (r rootHostM8) LogicalIndex() ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation, error) {
	if _, ok := r.h.Store().(logicalStoreM8); !ok {
		return nil, nil, nil
	}
	return r.Host.LogicalIndex()
}

// StoreInstalled is the root's storeInstalled (service.go) for a Service made by New, as every one here is: New
// installs the store accessor even when it hands out no store.
func (r rootHostM8) StoreInstalled() bool { return true }

// WithRequestDevices is the root's withRequestDevices (devices_list_cache.go): ctx carries a request's device memo
// that holds the devices given, so reads under it ask the hub for no list. serviceHost reads its devices without
// asking a hub, and every caller here hands in the list it just read from the host, so the memo is serviceHost's
// marker (requestDeviceMemoKey) with no settings memo, as the root's has none.
func (r rootHostM8) WithRequestDevices(ctx context.Context, _ ...assistantwire.Device) context.Context {
	return context.WithValue(ctx, requestDeviceMemoKey{}, true)
}

// pickFixtureM8 is the root's pickFixture (testkit_models): pickFixture on a host with the root's answers
// (withRootHostM8).
func pickFixtureM8(t *testing.T) (*Component, *serviceHost) {
	t.Helper()
	s, f := pickFixture(t)
	withRootHostM8(f)
	return s, f
}

// externalPickFixtureM8 is the root's externalPickFixture (testkit_models): externalPickFixture on a host with the
// root's answers (withRootHostM8).
func externalPickFixtureM8(t *testing.T) (*Component, *serviceHost, proto.Launcher) {
	t.Helper()
	s, f, l := externalPickFixture(t)
	withRootHostM8(f)
	return s, f, l
}

// newServiceOnM8 is the root's newServiceOn: newServiceOn on a host with the root's answers (withRootHostM8).
func newServiceOnM8(t *testing.T, f *serviceHost, st platform.Store) *Component {
	t.Helper()
	withRootHostM8(f)
	return newServiceOn(t, f, st)
}

// modelServiceM8 is the root's modelService: modelService on a host with rootHostL2's answers (withRootHostL2), of
// which a start reads the root's wait for a launcher list. The tests that use it reach none of rootHostM8's.
func modelServiceM8(t *testing.T) (*Component, *serviceHost, *platformtest.MemStore) {
	t.Helper()
	s, f, st := modelService(t)
	withRootHostL2(f)
	return s, f, st
}
