package models

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

// Settings › Model providers (docs/integrations/launchers.md): every launcher in one list. Those in each machine's ~/.zshrc are found by its
// node and remembered by the hub (it hands them over: launchers.zshrc); those added in the app are the assistant's —
// base URL, model, and the API key AES-GCM sealed with the manager's own secret.key (docs/assistant/managers.md "The built-in
// manager's own files") — and given to every node, which runs them as `personad launch <name>`. Deleting a
// ~/.zshrc launcher only hides it in Persona.

const (
	LaunchersManagedKey = "launchers.managed" // []storedLauncher
	LaunchersHiddenKey  = "launchers.hidden"  // []string: ~/.zshrc launcher names hidden in Persona
	// LaunchersMachineKeysKey: []machineKey, a provider's key for one computer (models_launchers_scope.go).
	LaunchersMachineKeysKey = "launchers.machine_keys"
	LaunchersZshrcKey       = "launchers.zshrc" // map machine id → []proto.Launcher, the last list seen
	// launchersMetaKey: map machine id → launcherMeta (its shell, rc file, when its list last came in).
	launchersMetaKey = "launchers.zshrc.meta"
)

// LauncherSyncTimeout is how long the list waits for one machine (its node caches a minute and keeps listing past
// it, so a slow rc file is there the next time); the page shows that machine as timed out with its last list.
var LauncherSyncTimeout = 10 * time.Second
var pickerSlackFloor time.Duration // PickerSlack's least, zero in production; short-timeout tests raise it

// launcherMeta is what is kept of a machine's last good launcher list besides the list.
type launcherMeta struct {
	Shell    string    `json:"shell,omitempty"`
	RCFile   string    `json:"rc_file,omitempty"`
	SyncedAt time.Time `json:"synced_at"`
	Partial  bool      `json:"partial,omitempty"`
}

// LauncherSync is how one machine's launchers came in this time, for Settings › Model providers (docs/integrations/launchers.md, “Sync state”):
// ok, offline (not connected: its last list shows, marked), timeout (no answer in launcherSyncTimeout) or error
// (Error says why).
type LauncherSync struct {
	Machine  string     `json:"machine"`
	Name     string     `json:"name"`
	State    string     `json:"state"`
	Error    string     `json:"error,omitempty"`
	Shell    string     `json:"shell,omitempty"`
	RCFile   string     `json:"rc_file,omitempty"`
	SyncedAt *time.Time `json:"synced_at,omitempty"` // the last good list, also for one that did not answer now
}

// defaultRCFile is where a node from before the rc_file field found its launchers: it only ran zsh scripts there.
const defaultRCFile = "~/.zshrc"

// StoredLauncher is a provider added in Persona as kept in settings: the key sealed.
type StoredLauncher struct {
	proto.ManagedLauncher
	KeySealed string `json:"key_sealed,omitempty"`
	// HeadersSealed: Headers (ANTHROPIC_CUSTOM_HEADERS) sealed like the key; the embedded Headers is never stored.
	HeadersSealed  string               `json:"headers_sealed,omitempty"`
	EnvSealed      string               `json:"env_sealed,omitempty"`      // Env (#5953) sealed the same way; Env itself is never stored
	Preset         string               `json:"preset,omitempty"`          // the preset (built-in or a plugin's) it was added from
	GatewayCatalog *gatewayModelCatalog `json:"gateway_catalog,omitempty"` // last complete gateway report, separate from saved model edits
	// DisplayName is what the apps call it (any language, "Zhipu GLM"); Name stays the ASCII id the launch uses.
	DisplayName string `json:"display_name,omitempty"`
	// Share and ScopeMachines are its device scope (models_launchers_scope.go): "all", "selected", "none"; "" is a
	// record from before scopes, every confirmed computer as then.
	Share         string   `json:"share,omitempty"`
	ScopeMachines []string `json:"scope_machines,omitempty"`
	// RemoteBaseURL and MachineBaseURLs are the Base URLs other computers get (models_launchers_baseurl.go): every
	// computer but the hub's own, and single computers by id. Empty: the stored Base URL, unless it is loopback.
	RemoteBaseURL   string            `json:"remote_base_url,omitempty"`
	MachineBaseURLs map[string]string `json:"machine_base_urls,omitempty"`
	// ViaMachine (kind api): the computer whose node sends this connection's requests (models_via.go); "" the manager.
	ViaMachine string    `json:"via_machine,omitempty"`
	Created    time.Time `json:"created"`
	Updated    time.Time `json:"updated"`
	// ChannelAlias is the channel the launcher is an alias of (execution_channels.go): made on every read, never
	// stored.
	ChannelAlias string `json:"-"`
}

// LauncherView is one launcher for the app: where it comes from, which machines have it; never the key.
type LauncherView struct {
	Kind                   string                  `json:"kind,omitempty"`
	Agent                  string                  `json:"agent,omitempty"`
	API                    string                  `json:"api,omitempty"`
	Name                   string                  `json:"name"`
	Fallbacks              []proto.FallbackTarget  `json:"fallbacks,omitempty"`
	DisplayName            string                  `json:"display_name,omitempty"` // managed: the name shown, "" shows Name
	Source                 string                  `json:"source"`                 // zshrc (an rc file's) | persona | agy | builtin (plain claude)
	BaseURL                string                  `json:"base_url,omitempty"`
	Model                  string                  `json:"model,omitempty"`
	SmallModel             string                  `json:"small_model,omitempty"`
	SubagentModel          string                  `json:"subagent_model,omitempty"`
	CustomModel            string                  `json:"custom_model,omitempty"`
	CustomModelName        string                  `json:"custom_model_name,omitempty"`
	CustomModelDescription string                  `json:"custom_model_description,omitempty"`
	Args                   []string                `json:"args,omitempty"`
	HasKey                 bool                    `json:"has_key,omitempty"`
	Auth                   string                  `json:"auth,omitempty"`     // managed: api_key (x-api-key) or bearer
	Machines               []string                `json:"machines,omitempty"` // zshrc: the machines whose rc file defines it; builtin: that have claude
	Hidden                 bool                    `json:"hidden,omitempty"`
	PermissionModes        proto.PermissionModeSet `json:"permission_modes,omitempty"`
	DefaultPermissionMode  string                  `json:"default_permission_mode,omitempty"`
	// RCFiles (source zshrc only): the files it was found in (~/.zshrc, ~/.bashrc: each machine's login shell's), for the group title.
	RCFiles []string `json:"rc_files,omitempty"`
	// Stale (zshrc, builtin): the machines of Machines that did not answer this time (offline, timed out, failed):
	// what they had the last time.
	Stale []string `json:"stale,omitempty"`
	// Versions (builtin): Claude Code's version on each machine that said.
	Versions map[string]string `json:"versions,omitempty"`
	// Managed only (#2455, proto.ManagedLauncher's fields): never header values, only has_headers and header_names.
	// Models is the provider's durable selection: the models the user checked/saved. Clients render these as the
	// checked set. Gateway-catalog rows are merged into their metadata but never expand this list on their own.
	Models []proto.ProviderModel `json:"models,omitempty"`
	// CatalogModels is the full universe the gateway currently reports (reconciled with saved metadata and active
	// bindings), for clients that render an "available to add" list. Older clients ignore it and keep using Models.
	CatalogModels []proto.ProviderModel `json:"catalog_models,omitempty"`
	ModelSync     *gatewayModelSync     `json:"model_sync,omitempty"`
	OpusModel     string                `json:"opus_model,omitempty"`
	SonnetModel   string                `json:"sonnet_model,omitempty"`
	HaikuModel    string                `json:"haiku_model,omitempty"`
	FableModel    string                `json:"fable_model,omitempty"`
	SubagentForce bool                  `json:"subagent_force,omitempty"`
	HasHeaders    bool                  `json:"has_headers,omitempty"`
	// HeaderNames identifies configured fields without returning their secret values.
	HeaderNames   []string `json:"header_names,omitempty"`
	HasEnv        bool     `json:"has_env,omitempty"` // never the environment itself
	Proxy         string   `json:"proxy,omitempty"`
	ProxyMasked   bool     `json:"proxy_masked,omitempty"`
	NoProxy       string   `json:"no_proxy,omitempty"`
	TimeoutMS     int      `json:"timeout_ms,omitempty"`
	CompactWindow int      `json:"compact_window,omitempty"`
	MaxContext    int      `json:"max_context,omitempty"`

	CodexProvider proto.CodexProviderOptions `json:"codex_provider,omitzero"`
	// DisableOneMillionSuffix is the provider's capability choice: its gateway catalog names bare model IDs and does
	// not route the "[1m]" name marker, so the node must not append it (the window still goes as numeric env).
	DisableOneMillionSuffix bool   `json:"disable_one_million_suffix,omitempty"`
	Effort                  string `json:"effort,omitempty"`
	// Origin is ManagedLauncher.Source ("" made by hand, "zshrc:<alias>@<machine>", "preset:<id>"); "source" is taken.
	Origin string `json:"origin,omitempty"`
	// Channel (managed) is the channel this launcher is a read-only alias of (docs/assistant/execution-spec.md
	// "Launchers are aliases"): clients show it read-only and edit it through the channel, as the launcher routes
	// refuse to change it on its own (err_alias_read_only). Empty for a launcher of its own.
	Channel string `json:"channel,omitempty"`
	// Local and Program (managed): the computer's own CLI and the program it runs (proto.ManagedLauncher).
	Local   bool   `json:"local,omitempty"`
	Program string `json:"program,omitempty"`
	// Managed only: the device scope (docs/integrations/launchers.md "Device scope and on-demand delivery"). LegacyScope:
	// saved before scopes, read as all (work computers too) + push + use. KeyMachines: the computers with a key of their own.
	Share         string   `json:"share,omitempty"`
	ScopeMachines []string `json:"scope_machines,omitempty"`
	// RemoteBaseURL and MachineBaseURLs (managed): the Base URLs other computers get (models_launchers_baseurl.go).
	RemoteBaseURL   string            `json:"remote_base_url,omitempty"`
	MachineBaseURLs map[string]string `json:"machine_base_urls,omitempty"`
	Delivery        string            `json:"delivery,omitempty"`
	OwnService      string            `json:"own_service,omitempty"`
	KeyMachines     []string          `json:"key_machines,omitempty"`
	LegacyScope     bool              `json:"legacy_scope,omitempty"`
	// Pi (managed): pi can use it too on the computers in its scope (proto.ManagedLauncher.PiAPI,
	// docs/integrations/pi.md "Persona's model providers").
	Pi bool `json:"pi,omitempty"`
	// ViaMachine (managed, kind api): the computer that sends its requests; "" this manager (models_via.go).
	ViaMachine string `json:"via_machine,omitempty"`
	// KeyReference (managed): the key is a reference to a provider extension's secret: the reference and what it
	// names, never the value (launcher_secrets.go). MachineKeyReferences: the same for the computers' own keys.
	KeyReference         *SecretReferenceView            `json:"key_reference,omitempty"`
	MachineKeyReferences map[string]*SecretReferenceView `json:"machine_key_references,omitempty"`
	keySealed            string                          // the stored key, for withKeyReferences
	// Definition per machine (zshrc launchers, detail only): the function body, secrets masked.
	Definitions map[string]string `json:"definitions,omitempty"`
	// Details per machine (zshrc launchers, detail only): what the launcher really sets when run (node/launcherprobe.go).
	Details map[string]proto.LauncherDetail `json:"details,omitempty"`
	// Internal provenance for model.run, assistant, and inbox compatibility checks (never serialized): whether this view
	// came from a verified built-in Antigravity companion, which machines have a model.run-compatible entry, and which
	// machines support assistant or inbox chats (non-nil when built from machine snapshots).
	builtinCompanion         bool
	modelRun                 bool
	remoteAgent              bool
	driver                   *proto.DriverDescriptorWire
	companionMachines        []string
	ModelRunMachines         []string `json:"-"`
	assistantMachines        []string
	assistantCheckedMachines []string
	inboxMachines            []string
	guestMachines            []string
}

// PickerSlack bounds what a picker waits past the scan: the node's held list, a refresh's reserve for it, own-service probes.
func PickerSlack() time.Duration { return max(LauncherSyncTimeout/10, pickerSlackFloor) }

// launcherView is a managed launcher for the app: never the key or the headers.
func launcherView(l StoredLauncher) LauncherView {
	v := LauncherView{Kind: l.Kind, Agent: l.Agent, API: l.API, Name: l.Name, Fallbacks: l.Fallbacks, DisplayName: l.DisplayName, Source: "persona", BaseURL: l.BaseURL, Model: l.Model, SmallModel: l.SmallModel,
		SubagentModel: l.SubagentModel, CustomModel: l.CustomModel, CustomModelName: l.CustomModelName,
		CustomModelDescription: l.CustomModelDescription, Args: l.Args, CodexProvider: l.CodexProvider, HasKey: l.KeySealed != "", Auth: l.Auth,
		Models: l.Models, OpusModel: l.OpusModel, SonnetModel: l.SonnetModel, HaikuModel: l.HaikuModel, FableModel: l.FableModel,
		SubagentForce: l.SubagentForce, HasHeaders: l.HeadersSealed != "", HasEnv: l.EnvSealed != "", Proxy: safeProxyForView(l.Proxy),
		ProxyMasked: l.Proxy != safeProxyForView(l.Proxy), NoProxy: l.NoProxy, TimeoutMS: l.TimeoutMS,
		CompactWindow: l.CompactWindow, MaxContext: l.MaxContext, DisableOneMillionSuffix: l.DisableOneMillionSuffix, Effort: l.Effort, Origin: l.Source,
		Channel: l.ChannelAlias, Local: l.Local, Program: l.Program,
		Share: l.share(), ScopeMachines: l.ScopeMachines, RemoteBaseURL: l.RemoteBaseURL, MachineBaseURLs: l.MachineBaseURLs, Delivery: l.delivery(), OwnService: l.ownService(), LegacyScope: l.Share == "",
		Pi: l.PiAPI() != "" && l.share() != ShareNone, ViaMachine: l.ViaMachine, keySealed: l.KeySealed}
	if l.Kind == proto.KindFallback {
		v.Share, v.Delivery, v.OwnService, v.LegacyScope, v.Pi = "", "", "", false, false
	}
	return v
}

func managedLaunchersOf(list []StoredLauncher) []proto.ManagedLauncher {
	out := make([]proto.ManagedLauncher, len(list))
	for i, l := range list {
		out[i] = l.ManagedLauncher
	}
	return out
}

// launcherView adds the only header metadata safe to reopen in an editor: field names, never their values. An
// unreadable sealed record keeps HasHeaders so the owner can replace or clear it without a value being exposed.
func (c *Component) launcherView(l StoredLauncher) LauncherView {
	v := launcherView(l)
	if v.HasHeaders {
		if raw, err := c.OpenKey(l.HeadersSealed); err == nil {
			for _, header := range parseHeaders(raw) {
				v.HeaderNames = append(v.HeaderNames, header[0])
			}
		}
	}
	return v
}

var managedLauncherName = lazyre.New(`^[A-Za-z_][A-Za-z0-9_-]*$`)

// ReservedLauncherNames are taken by claude itself and the /api/v1/launchers/<word> routes.
var ReservedLauncherNames = []string{"claude", "presets", "test", "discover", "import", "health"}

// ---- the key ----

// The providers' keys are sealed with the manager's own secret.key (internal/secretkey; the built-in manager's is a
// copy of the data directory's, which sealed them before they were the assistant's, docs/assistant/managers.md "The built-in
// manager's own files").

func (c *Component) SealKey(plain string) (string, error) { return c.models.secret.Seal(plain) }

func (c *Component) OpenKey(sealed string) (string, error) { return c.models.secret.Open(sealed) }

// ---- what is stored ----

type ManagedSnapshotKey struct{}

// WithManagedSnapshot lets nested model resolution use the same checked provider list as the
// operation holding models.mu, including fallback and in-use decisions.
func WithManagedSnapshot(ctx context.Context, list []StoredLauncher) context.Context {
	return context.WithValue(ctx, ManagedSnapshotKey{}, list)
}

type SettingsMemoKey struct{}

// settingsMemo is what one read-only request has read of the settings, by key: Settings › Model configuration
// resolves every purpose against the same provider list and records, which would otherwise be read again for each.
type settingsMemo struct {
	mu      sync.Mutex
	vals    map[string]memoVal
	managed *managedLaunchersSnapshot
}

type memoVal struct {
	raw   json.RawMessage
	found bool
}

// WithSettingsMemo lets memoSetting read each key once for the rest of ctx. Only for requests that write none of
// the keys read through it: a write in the same ctx would not be seen.
func WithSettingsMemo(ctx context.Context) context.Context {
	if _, ok := ctx.Value(SettingsMemoKey{}).(*settingsMemo); ok {
		return ctx
	}
	return context.WithValue(ctx, SettingsMemoKey{}, &settingsMemo{vals: map[string]memoVal{}})
}

// MemoSetting is st.Setting, read once per key when ctx has a memo (withSettingsMemo). Every call decodes into out
// anew, so callers that change what they got do not change what the next one gets; a failed read is not kept.
func MemoSetting(ctx context.Context, st platform.Store, key string, out any) (bool, error) {
	m, ok := ctx.Value(SettingsMemoKey{}).(*settingsMemo)
	if !ok {
		return st.Setting(ctx, key, out)
	}
	m.mu.Lock()
	v, hit := m.vals[key]
	m.mu.Unlock()
	if !hit {
		var raw json.RawMessage
		found, err := st.Setting(ctx, key, &raw)
		if err != nil {
			return false, err
		}
		v = memoVal{raw: raw, found: found}
		m.mu.Lock()
		m.vals[key] = v
		m.mu.Unlock()
	}
	if !v.found {
		return false, nil
	}
	return true, json.Unmarshal(v.raw, out)
}

func (c *Component) StoredLaunchers(ctx context.Context) []StoredLauncher {
	list, _ := c.StoredLaunchersKnown(ctx)
	return list
}

// StoredLaunchersKnown is storedLaunchers with whether the list is really known: false means the setting could not be
// read, which is not the same as no managed launcher. Callers that judge whether a launcher still exists must not read
// an unknown list as "it is gone": a message would be refused as launcher_missing while the provider is still
// configured (#4437). No database configured counts as no managed launchers, as storedLaunchers always did.
func (c *Component) StoredLaunchersKnown(ctx context.Context) ([]StoredLauncher, bool) {
	if list, ok := ctx.Value(ManagedSnapshotKey{}).([]StoredLauncher); ok {
		return list, true
	}
	if c == nil || c.host == nil {
		return nil, true
	}
	view, known := c.managedLaunchersView(ctx)
	return slices.Clone(view.list), known
}

var errManagedLaunchersRead = errors.New("managed provider configuration unavailable")

// errChannelsRead: the managed channels, whose aliases are managed launchers too, could not be read.
var errChannelsRead = errors.New("managed channels unavailable")

// errRuntimeCapsRead: assistant.execution's custom runtimes, which make some channel aliases, could not be read.
var errRuntimeCapsRead = errors.New("runtime capabilities unavailable")

// ReadStoredLaunchers preserves every raw sealed record for mutation decisions. A missing setting is empty;
// storage and JSON failures abort the operation. Decryption belongs to consumers that need credentials,
// so an explicitly replaced or removed corrupt credential remains repairable.
func (c *Component) ReadStoredLaunchers(ctx context.Context) (list []StoredLauncher, err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("%w: %w", errManagedLaunchersRead, err)
		}
	}()
	st := c.host.Store()
	if st == nil {
		return nil, i18n.Err("assistant-models.err_no_database")
	}
	if _, err := st.Setting(ctx, LaunchersManagedKey, &list); err != nil {
		return nil, err
	}
	catalog, ok := c.channelCatalog(ctx) // what a channel change made is there at once (execChannelBook)
	if !ok {
		return nil, errChannelsRead
	}
	caps, ok := c.runtimeCapsKnown(ctx)
	if !ok {
		return nil, errRuntimeCapsRead
	}
	return WithChannelAliases(list, catalog, caps), nil
}

// readHiddenLaunchers reads launchers.hidden from the store itself (never a request's memo) for a change to it, made
// under models.mu so no other hide or restore is lost; a failed read fails the change instead of emptying the list.
func (c *Component) readHiddenLaunchers(ctx context.Context) ([]string, error) {
	st := c.host.Store()
	if st == nil {
		return nil, i18n.Err("assistant-models.err_no_database")
	}
	var list []string
	_, err := st.Setting(ctx, LaunchersHiddenKey, &list)
	return list, err
}

func (c *Component) HiddenLaunchers(ctx context.Context) []string {
	var list []string
	if st := c.host.Store(); st != nil {
		_, _ = MemoSetting(ctx, st, LaunchersHiddenKey, &list)
	}
	if names, _ := ctx.Value(unhiddenKey{}).([]string); len(names) > 0 && len(list) > 0 {
		list = slices.DeleteFunc(slices.Clone(list), func(h string) bool { return slices.Contains(names, h) })
	}
	return list
}

type unhiddenKey struct{}

// WithUnhidden has hiddenLaunchers leave configured names out: a launcher that a configuration or a conversation still names keeps
// running when it is hidden, as the hide route says; hiding takes it out of the pickers only (#4659).
func WithUnhidden(ctx context.Context, names ...string) context.Context {
	return context.WithValue(ctx, unhiddenKey{}, names)
}

func (c *Component) PutSetting(ctx context.Context, key string, v any) error {
	st := c.host.Store()
	if st == nil {
		return errors.New("no database")
	}
	if err := st.PutSetting(ctx, key, v); err != nil {
		return err
	}
	c.onSettingWritten(key)
	return nil
}
