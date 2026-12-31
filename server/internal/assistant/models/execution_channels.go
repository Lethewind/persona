package models

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Managed channels (docs/assistant/execution-spec.md "Channels"): one gateway or API connection, its key, headers,
// proxy and device scope kept once, run by every managed runtime that speaks one of the protocols it serves. Nothing
// binds a runtime to a channel: what runs where is the protocols' intersection (execution_spec.go). For the clients,
// computers and `personad launch <alias>` that know only launchers, withChannelAliases makes a launcher alias of
// each such runtime (and of each direct API endpoint) on every read of launchers.managed, so the delivery to the
// computers (catalog, pull, scope, the computers' own keys) is the launchers' own and nothing is copied. The aliases
// are never stored as launchers (persistedLaunchers) and are edited only through their channel; the names a channel
// already had (an older save's bindings, launchers folded into it) are kept.
//
// Every change is a point of the channel ledger a rollback returns to, the launchers a change folded into a channel
// included. Like a launcher's save, a change only updates the records and their revision and tells the computers:
// no running session is stopped (docs/assistant/execution-spec.md "Changes never stop a running session").

// ExecChannelsKey is execution.channels: []storedChannel, key, headers and environment sealed.
const ExecChannelsKey = "execution.channels"

// execChannelLedgerKey is execution.channels.ledger: []ledgerChannel, the channels of every rollback point.
const execChannelLedgerKey = "execution.channels.ledger"

// execChannelLedgerLaunchersKey is execution.channels.ledger_launchers: []ledgerLauncher, the launchers a change
// replaced, by point.
const execChannelLedgerLaunchersKey = "execution.channels.ledger_launchers"

// execChannelStateKey is execution.channels.state: execChannelState.
const execChannelStateKey = "execution.channels.state"

// maxChannelPoints bounds the ledger; the oldest point goes first.
const maxChannelPoints = 10

// maxChannels bounds the catalog.
const maxChannels = 64

// maxChannelAliasNames bounds the alias names one channel keeps.
const maxChannelAliasNames = 16

// maxChannelModels bounds one channel's models.
const maxChannelModels = 256

// maxChannelEndpoints bounds one channel's protocols.
const maxChannelEndpoints = 8

// execChannelFresh is how long a read keeps the catalog it read (a change replaces it at once).
const execChannelFresh = 5 * time.Second

// ChannelAliasName is a launcher name a channel keeps for one of its runtimes or direct APIs, with that alias's
// default model, effort and launch settings: the name older clients and `personad launch <name>` know it by, and
// what the alias starts with (docs/assistant/execution-spec.md "Runtime settings").
type ChannelAliasName struct {
	// Runtime is the runtime; empty for a direct API.
	Runtime string `json:"runtime,omitempty"`
	// API is the direct API ("messages", "responses", "chat"); empty for a runtime.
	API string `json:"api,omitempty"`
	// Name is the launcher name.
	Name string `json:"name"`
	// Model is the alias's default model; empty: the runtime's own.
	Model string `json:"model,omitempty"`
	// Effort is the alias's default effort; empty: the model's.
	Effort string `json:"effort,omitempty"`
	// SmallModel, CompactWindow and Args are launch tuning (Claude Code's small model and auto-compact window, a
	// runtime's extra arguments such as Codex's), and so are SubagentModel, SubagentForce, the model of each Claude
	// Code tier, MaxContext and DisableOneMillionSuffix (proto.ManagedLauncher's fields of the same names). The owner
	// sets them in the channel's runtime settings, or they come from the launcher folded into this slot; the alias
	// carries them on, so an older computer reading the alias starts the runtime as configured. They tune the launch
	// only; every runtime that speaks a channel protocol runs on it with or without them.
	SmallModel              string   `json:"small_model,omitempty"`
	CompactWindow           int      `json:"compact_window,omitempty"`
	Args                    []string `json:"args,omitempty"`
	SubagentModel           string   `json:"subagent_model,omitempty"`
	SubagentForce           bool     `json:"subagent_force,omitempty"`
	OpusModel               string   `json:"opus_model,omitempty"`
	SonnetModel             string   `json:"sonnet_model,omitempty"`
	HaikuModel              string   `json:"haiku_model,omitempty"`
	FableModel              string   `json:"fable_model,omitempty"`
	MaxContext              int      `json:"max_context,omitempty"`
	DisableOneMillionSuffix bool     `json:"disable_one_million_suffix,omitempty"`

	CodexProvider proto.CodexProviderOptions `json:"codex_provider,omitzero"`
}

// tuned says n carries launch tuning of its own.
func (n ChannelAliasName) tuned() bool {
	return n.SmallModel != "" || n.CompactWindow != 0 || len(n.Args) > 0 || n.SubagentModel != "" || n.SubagentForce ||
		n.OpusModel != "" || n.SonnetModel != "" || n.HaikuModel != "" || n.FableModel != "" || n.MaxContext != 0 ||
		n.DisableOneMillionSuffix || n.CodexProvider != (proto.CodexProviderOptions{})
}

// withTuningOf is n with o's launch tuning in place of its own.
func (n ChannelAliasName) withTuningOf(o ChannelAliasName) ChannelAliasName {
	n.SmallModel, n.CompactWindow, n.Args = o.SmallModel, o.CompactWindow, slices.Clone(o.Args)
	n.SubagentModel, n.SubagentForce, n.MaxContext = o.SubagentModel, o.SubagentForce, o.MaxContext
	n.OpusModel, n.SonnetModel, n.HaikuModel, n.FableModel = o.OpusModel, o.SonnetModel, o.HaikuModel, o.FableModel
	n.DisableOneMillionSuffix = o.DisableOneMillionSuffix
	n.CodexProvider = o.CodexProvider
	return n
}

// sameSlot: n and o name the same runtime or the same direct API.
func (n ChannelAliasName) sameSlot(o ChannelAliasName) bool {
	return n.Runtime == o.Runtime && n.API == o.API
}

// channelExtensionBinding binds a managed channel to an extension's model_channels contribution while storing its
// last-known-good snapshot metadata and live/degraded sync health. The channel body itself is the usable snapshot.
type channelExtensionBinding struct {
	ExtensionID     wireids.ExtensionID               `json:"extension_id"`
	ContributionID  proto.ChannelContributionID       `json:"contribution_id"`
	Mode            proto.ChannelExtensionMode        `json:"mode"`
	SnapshotVersion string                            `json:"snapshot_version,omitempty"`
	SnapshotHash    string                            `json:"snapshot_hash,omitempty"`
	SnapshotETag    string                            `json:"snapshot_etag,omitempty"`
	LastSyncedAt    time.Time                         `json:"last_synced_at,omitzero"`
	HealthState     proto.ChannelExtensionHealthState `json:"health_state,omitempty"`
	DegradedReason  proto.ChannelDegradedReason       `json:"degraded_reason,omitempty"`
	DegradedSince   time.Time                         `json:"degraded_since,omitzero"`
	LastError       proto.ChannelSyncFailure          `json:"last_error,omitempty"`
}

func cloneChannelExtensionBinding(b *channelExtensionBinding) *channelExtensionBinding {
	if b == nil {
		return nil
	}
	cp := *b
	return &cp
}

func (b *channelExtensionBinding) wire() *proto.ChannelExtensionSource {
	if b == nil {
		return nil
	}
	return &proto.ChannelExtensionSource{
		ExtensionID:     b.ExtensionID,
		ContributionID:  b.ContributionID,
		Mode:            b.Mode,
		SnapshotVersion: b.SnapshotVersion,
		SnapshotHash:    b.SnapshotHash,
		SnapshotETag:    b.SnapshotETag,
		LastSyncedAt:    b.LastSyncedAt,
		HealthState:     b.HealthState,
		DegradedReason:  b.DegradedReason,
		DegradedSince:   b.DegradedSince,
		LastError:       b.LastError,
	}
}

// StoredChannel is a managed channel as kept: its key, headers and environment sealed.
type StoredChannel struct {
	// Extension binds this channel to an extension's model_channels contribution when live-managed or detached.
	Extension *channelExtensionBinding `json:"extension,omitempty"`
	// DiscoveredModels is the previous upstream snapshot, used to preserve manual field overrides.
	DiscoveredModels []proto.ChannelModel `json:"discovered_models,omitempty"`
	// DiscoveryManual records field ownership even when a manual value equals the upstream value.
	DiscoveryManual map[string][]string `json:"discovery_manual,omitempty"`
	// DiscoveryRemoved are the canonical ids of discovered models the owner took out of Models: a refresh leaves them
	// out until a save lists one again (removedByOwner), and forgets one the upstream no longer lists.
	DiscoveryRemoved []string `json:"discovery_removed,omitempty"`
	// Name is the channel's name.
	Name string `json:"name"`
	// DisplayName is how people read it.
	DisplayName string `json:"display_name,omitempty"`
	// BaseURL is the gateway's address.
	BaseURL string `json:"base_url"`
	// RemoteBaseURL and MachineBaseURLs follow the same precedence as a stored launcher.
	RemoteBaseURL   string            `json:"remote_base_url,omitempty"`
	MachineBaseURLs map[string]string `json:"machine_base_urls,omitempty"`
	EnvSealed       string            `json:"env_sealed,omitempty"`
	// KeySealed is the key, sealed: the value itself, which every use opens (execution_channel_credentials.go).
	KeySealed string `json:"key_sealed,omitempty"`
	// KeyReferenceSealed is the secret reference KeySealed was read from (extension.SealedReference), sealed: read
	// again only by an explicit rotation. Empty for a key typed in.
	KeyReferenceSealed string `json:"key_reference_sealed,omitempty"`
	// Credential says where KeySealed came from; nil for a key saved before it was recorded.
	Credential *channelCredential `json:"credential,omitempty"`
	// HeadersSealed are the extra headers, sealed.
	HeadersSealed string `json:"headers_sealed,omitempty"`
	// Auth is api_key or bearer.
	Auth string `json:"auth,omitempty"`
	// Proxy is the gateway's proxy.
	Proxy string `json:"proxy,omitempty"`
	// NoProxy is NO_PROXY.
	NoProxy string `json:"no_proxy,omitempty"`
	// Share is the device scope.
	Share string `json:"share,omitempty"`
	// ScopeMachines are the scope's computers.
	ScopeMachines []string `json:"scope_machines,omitempty"`
	// Delivery is on_demand or push.
	Delivery string `json:"delivery,omitempty"`
	// Endpoints are the protocols it serves (a channel saved before they had fields keeps bare protocol names, which
	// read the same).
	Endpoints []proto.ChannelEndpoint `json:"endpoints"`
	// Models are the models it offers.
	Models []proto.ChannelModel `json:"models,omitempty"`
	// ModelPolicy is how it treats a model it does not list; nil: proto.EffectiveModelPolicy's default.
	ModelPolicy *proto.ModelPolicy `json:"model_policy,omitempty"`
	// Quota is its usage source.
	Quota *proto.ChannelQuota `json:"quota,omitempty"`
	// AliasNames are the launcher names it keeps for its runtimes and direct APIs.
	AliasNames []ChannelAliasName `json:"alias_names,omitempty"`
	// LegacyBindings are a channel's bindings as saved before endpoints and alias names: read once, by
	// upgradeLegacy, and never written again.
	LegacyBindings []proto.LegacyChannelBinding `json:"bindings,omitempty"`
	// Created is when it was first saved.
	Created time.Time `json:"created"`
	// Updated is when it was last saved; its revision.
	Updated time.Time `json:"updated"`
}

// Rev is what changes whenever the channel is saved; its aliases carry it.
func (c StoredChannel) Rev() string { return strconv.FormatInt(c.Updated.UnixNano(), 36) }

// apiProtocol is the protocol of a direct API word ("" and "messages" are Messages).
func apiProtocol(api string) proto.WireProtocol {
	return managedProtocol(proto.ManagedLauncher{Kind: "api", API: api}, nil)
}

// apiWord is the direct API word of protocol p; "" for one no direct API speaks.
func apiWord(p proto.WireProtocol) string {
	switch p {
	case proto.ProtocolAnthropicMessages:
		return "messages"
	case proto.ProtocolOpenAIResponses:
		return "responses"
	case proto.ProtocolOpenAIChat:
		return "chat"
	}
	return ""
}

// protocols are the protocols the channel serves.
func (c StoredChannel) protocols() []proto.WireProtocol { return proto.EndpointProtocols(c.Endpoints) }

// endpoint is the index of the channel's endpoint of protocol p; -1 when it serves none.
func (c StoredChannel) endpoint(p proto.WireProtocol) int {
	return slices.IndexFunc(c.Endpoints, func(e proto.ChannelEndpoint) bool { return e.Protocol == p })
}

// runtimeProtocol is the protocol rc runs the channel over: the first it prefers that the channel serves.
func (c StoredChannel) runtimeProtocol(rc proto.RuntimeCapability) (proto.WireProtocol, bool) {
	for _, p := range rc.Protocols {
		if c.endpoint(p) >= 0 {
			return p, true
		}
	}
	return "", false
}

// KeepAliasName records n as the channel's name for its slot, replacing the one there.
// A name without launch tuning of its own (an older client's binding) keeps the tuning of the slot's name there.
func (c *StoredChannel) KeepAliasName(n ChannelAliasName) {
	if i := slices.IndexFunc(c.AliasNames, n.sameSlot); i >= 0 && !n.tuned() {
		n = n.withTuningOf(c.AliasNames[i])
	}
	c.setAliasName(n)
}

// setAliasName records n, as it is, as the channel's entry for its slot: the one there goes, n comes last.
func (c *StoredChannel) setAliasName(n ChannelAliasName) {
	c.AliasNames = slices.DeleteFunc(slices.Clone(c.AliasNames), n.sameSlot)
	c.AliasNames = append(c.AliasNames, n)
}

// placeBaseURL serves protocol p at url when it differs from the channel's Base URL and the endpoint has none; false
// when the endpoint already serves another address.
func (c *StoredChannel) placeBaseURL(p proto.WireProtocol, url string) bool {
	i := c.endpoint(p)
	if i < 0 {
		return false
	}
	if url == "" || url == c.BaseURL || url == c.Endpoints[i].BaseURL {
		return true
	}
	if c.Endpoints[i].BaseURL != "" {
		return false
	}
	c.Endpoints = slices.Clone(c.Endpoints)
	c.Endpoints[i].BaseURL = url
	return true
}

// upgradeLegacy reads a channel saved with bindings (or a save from an older client) as endpoints and alias names:
// each binding's name stays the name of its runtime or direct API, its Base URL that of its protocol's endpoint, a
// direct API binding marks its endpoint for direct API use. The bindings themselves go.
func (c StoredChannel) upgradeLegacy(caps map[string]proto.RuntimeCapability) StoredChannel {
	if len(c.LegacyBindings) == 0 {
		return c
	}
	c.Endpoints = slices.Clone(c.Endpoints)
	for _, b := range c.LegacyBindings {
		n := ChannelAliasName{Runtime: b.Runtime, Name: b.Alias, Model: b.Model, Effort: b.Effort}
		var p proto.WireProtocol
		if b.API != "" {
			n.Runtime, n.API, p = "", b.API, apiProtocol(b.API)
			if i := c.endpoint(p); i >= 0 {
				c.Endpoints[i].API = true
			}
		} else if rc, ok := caps[b.Runtime]; ok {
			p, _ = c.runtimeProtocol(rc)
		}
		if n.Name != "" && !slices.ContainsFunc(c.AliasNames, n.sameSlot) {
			c.AliasNames = append(c.AliasNames, n)
		}
		c.placeBaseURL(p, b.BaseURL)
	}
	c.LegacyBindings = nil
	return c
}

// ChannelRun is one runtime or direct API a channel runs, under its launcher alias.
type ChannelRun struct {
	ChannelAliasName
	Protocol proto.WireProtocol `json:"-"`
	BaseURL  string             `json:"-"`
}

// Runs are what the channel runs: a direct API per endpoint marked for it, and every managed runtime of caps that
// speaks one of its protocols (by runtime name), each under the name the channel keeps for it, else
// "<channel>-<runtime>" ("<channel>-api-<api>" for a direct API).
func (c StoredChannel) Runs(caps map[string]proto.RuntimeCapability) []ChannelRun {
	c = c.upgradeLegacy(caps)
	named := func(n ChannelAliasName, fallback string) ChannelAliasName {
		if i := slices.IndexFunc(c.AliasNames, n.sameSlot); i >= 0 {
			return c.AliasNames[i]
		}
		n.Name = fallback
		return n
	}
	var out []ChannelRun
	for _, e := range c.Endpoints {
		if word := apiWord(e.Protocol); e.API && word != "" {
			n := named(ChannelAliasName{API: word}, c.Name+"-api-"+word)
			out = append(out, ChannelRun{ChannelAliasName: n, Protocol: e.Protocol, BaseURL: cmp.Or(e.BaseURL, c.BaseURL)})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(caps)) {
		rc := caps[name]
		if !rc.Managed {
			continue
		}
		p, ok := c.runtimeProtocol(rc)
		if !ok {
			continue
		}
		n := named(ChannelAliasName{Runtime: name}, c.Name+"-"+name)
		out = append(out, ChannelRun{ChannelAliasName: n, Protocol: p, BaseURL: cmp.Or(c.Endpoints[c.endpoint(p)].BaseURL, c.BaseURL)})
	}
	return out
}

// supply is the channel's own declaration; the runtimes on it are computed by execDecl from the protocols.
func (c StoredChannel) supply() proto.ChannelSupply {
	sup := proto.ChannelSupply{Name: c.Name, DisplayName: c.DisplayName, Kind: proto.ChannelManaged,
		Endpoints: c.protocols(), Models: slices.Clone(c.Models), Rev: c.Rev()}
	if c.ModelPolicy != nil {
		p := *c.ModelPolicy
		sup.ModelPolicy = &p
	}
	if c.Quota != nil {
		q := *c.Quota
		sup.Quota = &q
	}
	sup.ExtensionSource = c.Extension.wire()
	return sup
}

// View is the channel as Settings shows it: never the key, headers or environment.
func (c StoredChannel) View(caps map[string]proto.RuntimeCapability) proto.ChannelConfig {
	c = c.upgradeLegacy(caps)
	v := proto.ChannelConfig{Name: c.Name, DisplayName: c.DisplayName, BaseURL: c.BaseURL, HasKey: c.KeySealed != "",
		HasEnv:     c.EnvSealed != "",
		HasHeaders: c.HeadersSealed != "", Auth: c.Auth, Proxy: safeProxyForView(c.Proxy),
		ProxyMasked: c.Proxy != safeProxyForView(c.Proxy), NoProxy: c.NoProxy, Share: c.Share,
		ScopeMachines: slices.Clone(c.ScopeMachines), Delivery: c.Delivery, Endpoints: slices.Clone(c.Endpoints),
		Models: slices.Clone(c.Models), ExtensionSource: c.Extension.wire(), Rev: c.Rev(), Updated: c.Updated, Aliases: []proto.LauncherAlias{}}
	if c.RemoteBaseURL != "" {
		v.RemoteBaseURL = new(c.RemoteBaseURL)
	}
	if len(c.MachineBaseURLs) != 0 {
		v.MachineBaseURLs = make(map[string]*string, len(c.MachineBaseURLs))
		for id, base := range c.MachineBaseURLs {
			v.MachineBaseURLs[id] = new(base)
		}
	}
	if v.Endpoints == nil {
		v.Endpoints = []proto.ChannelEndpoint{}
	}
	if c.ModelPolicy != nil {
		p := *c.ModelPolicy
		v.ModelPolicy = &p
	}
	if c.Quota != nil {
		q := *c.Quota
		v.Quota = &q
	}
	for _, r := range c.Runs(caps) {
		v.Aliases = append(v.Aliases, proto.LauncherAlias{Launcher: r.Name,
			Spec: proto.ExecutionSpec{Runtime: r.Runtime, Channel: c.Name, Model: r.Model, Effort: r.Effort}})
		v.RuntimeSettings = append(v.RuntimeSettings, runtimeSettingsOf(r))
	}
	v.RemovedModels = c.removedModels()
	return v
}

// ProviderModels are the channel's models as a launcher lists them: by canonical id, and, where the upstream takes
// the effort as a suffix, each effort's wire id too, so a runtime that reads only ids keeps finding them.
func (c StoredChannel) ProviderModels() []proto.ProviderModel {
	return c.providerModelsFor("")
}

// providerModelsFor filters c's models to those whose declared edges speak protocol (or that declare no edges, meaning
// every endpoint of c serves them), picking the best matching edge when expanding model_suffix effort variants.
func (c StoredChannel) providerModelsFor(protocol proto.WireProtocol) []proto.ProviderModel {
	var out []proto.ProviderModel
	for _, m := range c.Models {
		var matched proto.ChannelEdge
		if protocol != "" && len(m.Edges) > 0 {
			found := false
			for _, e := range m.Edges {
				if e.Protocol != protocol {
					continue
				}
				if !found || e.Tier.Rank() < matched.Tier.Rank() {
					matched, found = e, true
				}
			}
			if !found {
				continue
			}
		}
		pm := proto.ProviderModel{ID: m.Canonical, Name: m.Name, OwnedBy: m.OwnedBy, ContextWindow: m.ContextWindow,
			MaxOutputTokens: m.MaxOutputTokens}
		if m.EffortWire != nil && m.EffortWire.Via == proto.EffortNone {
			pm.NoEffort = true
		} else {
			pm.Efforts = proto.ProjectEfforts(m.Efforts, proto.EffortLevels)
			pm.DefaultEffort = m.DefaultEffort
			if !slices.Equal(pm.Efforts, m.Efforts) {
				pm.AllEfforts = slices.Clone(m.Efforts)
			}
		}
		out = append(out, pm)
		if w, ok := suffixWire(m, matched); ok {
			for _, e := range m.Efforts {
				out = append(out, proto.ProviderModel{ID: w.WireModel(m.Canonical, e), OwnedBy: m.OwnedBy, ContextWindow: m.ContextWindow,
					MaxOutputTokens: m.MaxOutputTokens, NoEffort: true})
			}
		}
	}
	return out
}

// Alias is run r of the channel as the managed launcher it stands for.
func (c StoredChannel) Alias(r ChannelRun) StoredLauncher {
	agent := r.Runtime
	if agent == "claude" {
		agent = "" // as a launcher made by hand names Claude Code
	}
	l := StoredLauncher{RemoteBaseURL: c.RemoteBaseURL, MachineBaseURLs: maps.Clone(c.MachineBaseURLs), EnvSealed: c.EnvSealed,
		KeySealed: c.KeySealed, HeadersSealed: c.HeadersSealed, DisplayName: c.DisplayName, Share: c.Share,
		ScopeMachines: slices.Clone(c.ScopeMachines), Created: c.Created, Updated: c.Updated, ChannelAlias: c.Name}
	l.ManagedLauncher = proto.ManagedLauncher{Agent: agent, API: r.API, Name: r.Name, BaseURL: r.BaseURL,
		Model: r.Model, Effort: r.Effort, Auth: c.Auth, Proxy: c.Proxy, NoProxy: c.NoProxy, Delivery: c.Delivery,
		Channel: c.Name, Models: c.providerModelsFor(r.Protocol), SmallModel: r.SmallModel, CompactWindow: r.CompactWindow,
		Args: slices.Clone(r.Args), SubagentModel: r.SubagentModel, SubagentForce: r.SubagentForce, OpusModel: r.OpusModel,
		SonnetModel: r.SonnetModel, HaikuModel: r.HaikuModel, FableModel: r.FableModel, MaxContext: r.MaxContext,
		DisableOneMillionSuffix: r.DisableOneMillionSuffix, CodexProvider: r.CodexProvider}
	if r.API != "" {
		l.Kind = "api"
	}
	return l
}

// WithChannelAliases is the managed launchers as every reader sees them: real, then each channel's aliases in order.
// A real launcher keeps its name: an alias of the same name (which a save refuses) is left out.
func WithChannelAliases(owned []StoredLauncher, channels []StoredChannel, caps map[string]proto.RuntimeCapability) []StoredLauncher {
	if len(channels) == 0 {
		return owned
	}
	out := slices.Clone(owned)
	taken := map[string]bool{}
	for _, l := range owned {
		taken[l.Name] = true
	}
	for _, c := range channels {
		for _, r := range c.Runs(caps) {
			if taken[r.Name] {
				continue
			}
			taken[r.Name] = true
			out = append(out, c.Alias(r))
		}
	}
	return out
}

// RuntimeCaps are the runtime declarations: the built-in adapters' with assistant.execution's over them, kept as long
// as the channel catalog is (every launcher read needs them to make the channels' aliases).
func (c *Component) RuntimeCaps(ctx context.Context) map[string]proto.RuntimeCapability {
	caps, _ := c.runtimeCapsKnown(ctx)
	return caps
}

// runtimeCapsKnown is RuntimeCaps with whether assistant.execution was read. A failed read returns the built-ins but
// is not cached: treating the custom runtimes as absent could remove their channels' aliases, and the next read tries
// again at once.
func (c *Component) runtimeCapsKnown(ctx context.Context) (map[string]proto.RuntimeCapability, bool) {
	b := &c.execChannels
	b.Mu.Lock()
	if b.caps != nil && time.Since(b.capsAt) < execChannelFresh {
		caps := b.caps
		b.Mu.Unlock()
		return caps, true
	}
	b.Mu.Unlock()
	settings, ok := c.executionSettingsKnown(ctx)
	caps := MergeRuntimeCaps(BuiltinRuntimeCaps(), settings.Runtimes)
	if !ok {
		return caps, false
	}
	b.Mu.Lock()
	b.caps, b.capsAt = caps, time.Now()
	b.gen++
	b.Mu.Unlock()
	return caps, true
}

// persistedLaunchers is list without the channels' aliases: what launchers.managed keeps.
func persistedLaunchers(list []StoredLauncher) []StoredLauncher {
	out := make([]StoredLauncher, 0, len(list))
	for _, l := range list {
		if l.ChannelAlias == "" {
			out = append(out, l)
		}
	}
	return out
}

// errChannelAlias refuses to edit or delete launcher l on its own: it is a channel's alias.
func errChannelAlias(l StoredLauncher) error {
	return i18n.Err("assistant-execution.err_alias_read_only", i18n.Args{"launcher": l.Name, "channel": l.ChannelAlias})
}

// ---- reading ----

// execChannelBook caches the catalog for reads, at most execChannelFresh: a change replaces it at once, and the key
// rotation, which re-seals the stored values, is seen within that time.
type execChannelBook struct {
	Mu   sync.Mutex      `json:"-"`
	At   time.Time       `json:"-"`
	List []StoredChannel `json:"-"`
	// caps are the runtime declarations read at capsAt (runtimeCaps); never written to by a reader.
	caps   map[string]proto.RuntimeCapability
	capsAt time.Time
	gen    uint64
	// listGen counts explicit channel mutations, not a read filling the cache, so a view being assembled can tell
	// its own catalog load from a concurrent change.
	listGen uint64
}

func (b *execChannelBook) Set(list []StoredChannel) {
	b.set(list, true)
}

func (b *execChannelBook) cache(list []StoredChannel) {
	b.set(list, false)
}

func (b *execChannelBook) set(list []StoredChannel, mutation bool) {
	b.Mu.Lock()
	b.List, b.At = slices.Clone(list), time.Now()
	b.gen++
	if mutation {
		b.listGen++
	}
	b.Mu.Unlock()
}

func (b *execChannelBook) invalidate() {
	b.Mu.Lock()
	b.At = time.Time{}
	b.List = nil
	b.gen++
	b.listGen++
	b.Mu.Unlock()
}

func (b *execChannelBook) mutationGen() uint64 {
	b.Mu.Lock()
	defer b.Mu.Unlock()
	return b.listGen
}

func (b *execChannelBook) freshGen() (uint64, bool) {
	b.Mu.Lock()
	defer b.Mu.Unlock()
	fresh := !b.At.IsZero() && time.Since(b.At) < execChannelFresh &&
		b.caps != nil && time.Since(b.capsAt) < execChannelFresh
	return b.gen, fresh
}

// channelCatalog is the managed channels for a read; false when they could not be read.
func (c *Component) channelCatalog(ctx context.Context) ([]StoredChannel, bool) {
	b := &c.execChannels
	b.Mu.Lock()
	if !b.At.IsZero() && time.Since(b.At) < execChannelFresh {
		list := slices.Clone(b.List)
		b.Mu.Unlock()
		return list, true
	}
	b.Mu.Unlock()
	list, err := c.ReadChannelCatalog(ctx)
	if err != nil {
		c.host.Logf("execution: read %s: %v", ExecChannelsKey, err)
		return nil, false
	}
	b.cache(list)
	return list, true
}

// ReadChannelCatalog reads the managed channels from the store itself, for a change; no database is none.
func (c *Component) ReadChannelCatalog(ctx context.Context) ([]StoredChannel, error) {
	st := c.host.Store()
	if st == nil {
		return nil, nil
	}
	var list []StoredChannel
	if _, err := st.Setting(ctx, ExecChannelsKey, &list); err != nil {
		return nil, err
	}
	return list, nil
}

// execChannelPoint is one rollback point: the catalog at a revision, and what restoring it also does to the real
// launchers.
type execChannelPoint struct {
	// Revision is the catalog's revision the point restores.
	Revision int64 `json:"revision"`
	// At is when the change that replaced it was made.
	At time.Time `json:"at"`
	// Action is that change: save, delete or rollback.
	Action string `json:"action"`
	// Channel is the channel it was about.
	Channel string `json:"channel,omitempty"`
	// Names are the point's channels.
	Names []string `json:"names"`
	// Drop are the real launchers restoring it removes again (the ones a rollback brought back).
	Drop []string `json:"drop,omitempty"`
}

// execChannelState is the catalog's revision and its rollback points, oldest first.
type execChannelState struct {
	// Revision is the catalog's revision: every change adds one.
	Revision int64 `json:"revision"`
	// Points are the rollback points, oldest first.
	Points []execChannelPoint `json:"points,omitempty"`
}

// ledgerChannel is a channel of a rollback point.
type ledgerChannel struct {
	StoredChannel
	// Point is the revision of the point it belongs to.
	Point int64 `json:"point"`
}

// ledgerLauncher is a real launcher a rollback point brings back.
type ledgerLauncher struct {
	StoredLauncher
	// Point is the revision of the point it belongs to.
	Point int64 `json:"point"`
}

// execChannelRecords is everything a channel change reads and writes.
type execChannelRecords struct {
	owned    []StoredLauncher
	catalog  []StoredChannel
	state    execChannelState
	ledger   []ledgerChannel
	launched []ledgerLauncher
	removed  []removedLauncher // nil: unchanged
}

// readChannelRecords reads them all from the store, s.models.mu held; any failed read fails the change.
func (c *Component) readChannelRecords(ctx context.Context) (execChannelRecords, error) {
	var r execChannelRecords
	list, err := c.ReadStoredLaunchers(ctx)
	if err != nil {
		return r, err
	}
	r.owned = persistedLaunchers(list)
	if r.catalog, err = c.ReadChannelCatalog(ctx); err != nil {
		return r, err
	}
	st := c.host.Store()
	for key, out := range map[string]any{execChannelStateKey: &r.state, execChannelLedgerKey: &r.ledger,
		execChannelLedgerLaunchersKey: &r.launched} {
		if _, err := st.Setting(ctx, key, out); err != nil {
			return r, err
		}
	}
	return r, nil
}

// point makes what the change about to be made replaces a rollback point: the catalog as it is, the real launchers
// the change removes (brought back by restoring it) and the ones restoring it removes again. Then the oldest points
// go past maxChannelPoints, and the revision moves on.
func (r *execChannelRecords) point(now time.Time, action, channel string, removed []StoredLauncher, drop []string) {
	p := execChannelPoint{Revision: r.state.Revision, At: now, Action: action, Channel: channel, Names: []string{}, Drop: drop}
	for _, c := range r.catalog {
		c.Proxy = stripProxyUserinfo(c.Proxy)
		p.Names = append(p.Names, c.Name)
		r.ledger = append(r.ledger, ledgerChannel{StoredChannel: c, Point: p.Revision})
	}
	for _, l := range removed {
		l.Proxy = stripProxyUserinfo(l.Proxy)
		r.launched = append(r.launched, ledgerLauncher{StoredLauncher: l, Point: p.Revision})
	}
	r.state.Points = append(r.state.Points, p)
	if n := len(r.state.Points) - maxChannelPoints; n > 0 {
		r.state.Points = slices.Delete(r.state.Points, 0, n)
	}
	r.keepPoints()
	r.state.Revision++
}

// keepPoints drops the ledger rows of points that are gone.
func (r *execChannelRecords) keepPoints() {
	kept := map[int64]bool{}
	for _, p := range r.state.Points {
		kept[p.Revision] = true
	}
	r.ledger = slices.DeleteFunc(r.ledger, func(c ledgerChannel) bool { return !kept[c.Point] })
	r.launched = slices.DeleteFunc(r.launched, func(l ledgerLauncher) bool { return !kept[l.Point] })
}

// restore is the catalog and real launchers of the point at index i, and the names of the real launchers it brought
// back; the point itself is taken out of the ledger. Restored channels get a new revision (now), so a computer
// drops what it pulled of the version it replaces.
func (r *execChannelRecords) restore(i int, now time.Time, caps map[string]proto.RuntimeCapability) (catalog []StoredChannel, owned []StoredLauncher, back []string, dropped []StoredLauncher) {
	p := r.state.Points[i]
	catalog = []StoredChannel{}
	for _, c := range r.ledger {
		if c.Point == p.Revision {
			ch := c.StoredChannel
			ch.Proxy = stripProxyUserinfo(ch.Proxy)
			ch.Updated = now
			catalog = append(catalog, ch)
		}
	}
	taken := map[string]bool{}
	for _, l := range WithChannelAliases(nil, catalog, caps) {
		taken[l.Name] = true
	}
	for _, l := range r.owned {
		if slices.Contains(p.Drop, l.Name) {
			dropped = append(dropped, l)
			continue
		}
		taken[l.Name] = true
		owned = append(owned, l)
	}
	for _, l := range r.launched {
		if l.Point == p.Revision && !taken[l.Name] {
			taken[l.Name] = true
			l.StoredLauncher.Proxy = stripProxyUserinfo(l.StoredLauncher.Proxy)
			owned = append(owned, l.StoredLauncher)
			back = append(back, l.Name)
		}
	}
	r.state.Points = slices.Delete(r.state.Points, i, i+1)
	r.keepPoints()
	return catalog, owned, back, dropped
}

// storeChannelRecords writes r (the catalog, the ledger and the real launchers with the aliases the catalog makes) in
// one transaction and tells the computers, as a launcher's save does (a computer's own key for an alias that is gone
// goes with it); s.models.mu held.
func (c *Component) storeChannelRecords(ctx context.Context, r execChannelRecords) error {
	catalog, ledger, launched := r.catalog, r.ledger, r.launched
	if catalog == nil {
		catalog = []StoredChannel{}
	}
	if ledger == nil {
		ledger = []ledgerChannel{}
	}
	if launched == nil {
		launched = []ledgerLauncher{}
	}
	more := map[string]any{ExecChannelsKey: catalog, execChannelStateKey: r.state, execChannelLedgerKey: ledger,
		execChannelLedgerLaunchersKey: launched}
	if r.removed != nil {
		more[launchersRemovedKey] = r.removed
	}
	if err := c.storeManagedAnd(ctx, WithChannelAliases(r.owned, catalog, c.RuntimeCaps(ctx)), more); err != nil {
		return err
	}
	c.execChannels.Set(catalog)
	return nil
}

// ---- changing ----

var (
	ErrChannelRevision   = errors.New("channel catalog revision mismatch")
	errChannelNotFound   = errors.New("no such channel")
	errChannelNoRollback = errors.New("no channel rollback point")
)

// channelErr is err in the user's words, or err itself.
func channelErr(err error) error {
	switch {
	case errors.Is(err, ErrChannelRevision):
		return i18n.Err("assistant-execution.err_channel_revision")
	case errors.Is(err, errChannelNotFound):
		return i18n.Err("assistant-execution.err_channel_not_found")
	case errors.Is(err, errChannelNoRollback):
		return i18n.Err("assistant-execution.err_no_rollback")
	}
	return err
}

// checkChannel checks in's own fields as a channel.
func checkChannel(in proto.ChannelConfig, validateProxy bool) error {
	bad := func(field string) error {
		return i18n.Err("assistant-execution.err_channel_field", i18n.Args{"channel": in.Name, "field": field})
	}
	if len(in.Name) > 64 || !managedLauncherName.MatchString(in.Name) {
		return i18n.Err("assistant-execution.err_channel_name", i18n.Args{"name": in.Name})
	}
	if in.Env != nil {
		if err := CheckEnv(*in.Env); err != nil {
			return err
		}
	}
	if !strictChannelURL(in.BaseURL) {
		return bad("base_url")
	}
	if validateProxy {
		if err := checkProxyURL(in.Proxy); err != nil {
			return err
		}
	}
	if len(in.Endpoints) == 0 || len(in.Endpoints) > maxChannelEndpoints {
		return bad("endpoints")
	}
	for i, e := range in.Endpoints {
		if !e.Protocol.WellFormed() || slices.ContainsFunc(in.Endpoints[:i], func(o proto.ChannelEndpoint) bool { return o.Protocol == e.Protocol }) ||
			e.BaseURL != "" && !strictChannelURL(e.BaseURL) || e.API && apiWord(e.Protocol) == "" {
			return bad("endpoints")
		}
	}
	switch {
	case !slices.Contains([]string{"", "api_key", "bearer"}, in.Auth):
		return bad("auth")
	case !slices.Contains([]string{"", ShareAll, ShareSelected, ShareNone}, in.Share):
		return bad("share")
	case in.Share == ShareSelected && len(in.ScopeMachines) == 0:
		return bad("scope_machines")
	case !slices.Contains([]string{"", proto.DeliveryOnDemand, proto.DeliveryPush}, in.Delivery):
		return bad("delivery")
	case in.Quota != nil && !(GatewayQuotaPool{Source: in.Quota.Source, Provider: in.Quota.Provider}).Valid():
		return i18n.Err("assistant-execution.err_channel_quota", i18n.Args{"channel": in.Name})
	case len(in.Models) > maxChannelModels:
		return bad("models")
	case in.ModelPolicy != nil && (!in.ModelPolicy.Mode.Valid() ||
		in.ModelPolicy.Mode == proto.ModelPolicyFixed && len(in.Models) == 0 && !discoverOnSave(in.ModelPolicy) ||
		!validModelDiscover(in.ModelPolicy.Discover, in.Endpoints)):
		return bad("model_policy")
	}
	for i, m := range in.Models {
		if m.Canonical == "" || CheckModelID(m.Canonical) != nil ||
			slices.ContainsFunc(in.Models[:i], func(o proto.ChannelModel) bool { return o.Canonical == m.Canonical }) {
			return bad("models")
		}
		for _, e := range m.Edges {
			if !e.Protocol.WellFormed() || !e.Tier.Valid() {
				return bad("models")
			}
		}
		if w := m.EffortWire; w != nil && !slices.Contains([]proto.EffortVia{proto.EffortParam, proto.EffortModelSuffix, proto.EffortNone}, w.Via) {
			return bad("models")
		}
	}
	for _, b := range in.LegacyBindings {
		if !slices.Contains([]string{"", "messages", "responses", "chat"}, b.API) {
			return bad("bindings")
		}
	}
	return nil
}

// checkChannelRuns checks what c runs beside the others and the real launchers: something runs on it, every alias
// name is a launcher name of its own, none taken by a real launcher (unless folded in by this save) or by another
// channel's alias.
func (s *Component) checkChannelRuns(c StoredChannel, r execChannelRecords, caps map[string]proto.RuntimeCapability, replaced []string) error {
	runs := c.Runs(caps)
	if len(runs) == 0 {
		return i18n.Err("assistant-execution.err_channel_runs_nothing", i18n.Args{"channel": cmp.Or(c.DisplayName, c.Name),
			"offers": protocolList(c.protocols())})
	}
	if len(c.AliasNames) > maxChannelAliasNames {
		return i18n.Err("assistant-execution.err_channel_field", i18n.Args{"channel": c.Name, "field": "aliases"})
	}
	own := map[string]bool{}
	for _, l := range r.owned {
		own[l.Name] = true
	}
	if own[c.Name] && !slices.Contains(replaced, c.Name) {
		return i18n.Err("assistant-execution.err_channel_name_taken", i18n.Args{"name": c.Name})
	}
	others := map[string]string{}
	for _, o := range r.catalog {
		if o.Name == c.Name {
			continue
		}
		for _, x := range o.Runs(caps) {
			others[x.Name] = o.Name
		}
	}
	seen := map[string]bool{}
	for _, x := range runs {
		if !managedLauncherName.MatchString(x.Name) || len(x.Name) > 80 || slices.Contains(ReservedLauncherNames, x.Name) ||
			proto.IsExternalLauncher(x.Name) || seen[x.Name] {
			return i18n.Err("assistant-execution.err_channel_field", i18n.Args{"channel": c.Name, "field": "aliases"})
		}
		seen[x.Name] = true
		if o, ok := others[x.Name]; ok || own[x.Name] && !slices.Contains(replaced, x.Name) {
			return i18n.Err("assistant-execution.err_alias_taken", i18n.Args{"launcher": x.Name, "channel": cmp.Or(o, x.Name)})
		}
	}
	return s.checkChannelCredentials(c)
}

// foldLauncher folds the real launcher l into c: its name becomes the alias name of its runtime (or its direct API)
// and its Base URL that of the protocol it speaks. When slot explicitly names a runtime or direct API (used to adopt
// legacy launchers saved with kind=null), it overrides launcher kind inference. Refused when no protocol of c serves
// it, or the slot is folded twice.
func (c *StoredChannel) foldLauncher(l StoredLauncher, slot proto.ChannelReplaceSlot, caps map[string]proto.RuntimeCapability, folded []ChannelAliasName) error {
	slot.Runtime = strings.TrimSpace(slot.Runtime)
	slot.API = strings.TrimSpace(slot.API)
	// A channel is a gateway: folding the computer's own CLI into one would drop that it is one.
	if l.Local || slot.Runtime != "" && slot.API != "" {
		return i18n.Err("assistant-execution.err_replace", i18n.Args{"launcher": l.Name, "channel": c.Name})
	}
	n := ChannelAliasName{Name: l.Name, Model: l.Model, Effort: l.Effort, SmallModel: l.SmallModel,
		CompactWindow: l.CompactWindow, Args: slices.Clone(l.Args), SubagentModel: l.SubagentModel,
		SubagentForce: l.SubagentForce, OpusModel: l.OpusModel, SonnetModel: l.SonnetModel, HaikuModel: l.HaikuModel,
		FableModel: l.FableModel, MaxContext: l.MaxContext, DisableOneMillionSuffix: l.DisableOneMillionSuffix}
	var p proto.WireProtocol
	switch {
	case slot.API != "":
		if !slices.Contains([]string{"messages", "responses", "chat"}, slot.API) {
			return i18n.Err("assistant-execution.err_replace", i18n.Args{"launcher": l.Name, "channel": c.Name})
		}
		n.API = slot.API
		p = apiProtocol(n.API)
		if i := c.endpoint(p); i >= 0 {
			c.Endpoints = slices.Clone(c.Endpoints)
			c.Endpoints[i].API = true
		} else {
			p = ""
		}
	case slot.Runtime != "":
		n.Runtime = slot.Runtime
		if rc, ok := caps[n.Runtime]; ok && rc.Managed {
			p, _ = c.runtimeProtocol(rc)
		}
	case l.Kind == "api":
		n.API = cmp.Or(l.API, "messages")
		p = apiProtocol(n.API)
		if i := c.endpoint(p); i >= 0 {
			c.Endpoints = slices.Clone(c.Endpoints)
			c.Endpoints[i].API = true
		} else {
			p = ""
		}
	default:
		n.Runtime = l.AgentType()
		if rc, ok := caps[n.Runtime]; ok && rc.Managed {
			p, _ = c.runtimeProtocol(rc)
		}
	}
	if n.Runtime == "codex" {
		n.CodexProvider = l.CodexProvider
	}
	if p == "" || slices.ContainsFunc(folded, n.sameSlot) || !c.placeBaseURL(p, l.BaseURL) {
		return i18n.Err("assistant-execution.err_replace", i18n.Args{"launcher": l.Name, "channel": c.Name})
	}
	// A channel shares one environment and one address per computer across all aliases.
	c.RemoteBaseURL = cmp.Or(c.RemoteBaseURL, l.RemoteBaseURL)
	c.EnvSealed = cmp.Or(c.EnvSealed, l.EnvSealed)
	if len(l.MachineBaseURLs) > 0 {
		bases := maps.Clone(l.MachineBaseURLs)
		maps.Copy(bases, c.MachineBaseURLs)
		c.MachineBaseURLs = bases
	}
	c.KeepAliasName(n)
	return nil
}

// SaveChannel keeps in (over the channel of its name), folding the launchers it replaces into it, as a change at
// revision (nil: whatever the catalog's is).
func (s *Component) SaveChannel(ctx context.Context, in proto.ChannelConfig, revision *int64) error {
	changed := true
	return s.saveChannel(ctx, in, revision, &in.Proxy, &changed)
}

func (s *Component) saveChannel(ctx context.Context, in proto.ChannelConfig, revision *int64, proxy *string, proxyChanged *bool) error {
	in = trimChannelConfig(in)
	now := time.Now().UTC()
	addresses := scopeInput{RemoteBaseURL: in.RemoteBaseURL, MachineBaseURLs: in.MachineBaseURLs}
	if err := s.checkScope(ctx, addresses); err != nil {
		return err
	}
	// The key first, before models.mu: a reference is read from its provider, which may ask the owner.
	key, err := s.readChannelKeyInput(ctx, in, now)
	if err != nil {
		return err
	}
	foldedKeys := s.readFoldedKeys(ctx, in) // the launchers' keys that are references, read now: the channel keeps values
	caps := s.RuntimeCaps(ctx)
	s.models.Mu.Lock()
	defer s.models.Mu.Unlock()
	r, err := s.readChannelRecords(ctx)
	if err != nil {
		return err
	}
	if revision != nil && *revision != r.state.Revision {
		return ErrChannelRevision
	}
	i := slices.IndexFunc(r.catalog, func(c StoredChannel) bool { return c.Name == in.Name })
	if i < 0 && len(r.catalog) >= maxChannels {
		return i18n.Err("assistant-execution.err_channel_field", i18n.Args{"channel": in.Name, "field": "channels"})
	}
	oldProxy := ""
	if i >= 0 {
		oldProxy = r.catalog[i].Proxy
	}
	proxyProvided := proxy != nil
	proxyEchoedMask := oldProxy != "" && proxyProvided && in.Proxy == safeProxyForView(oldProxy)
	// Channel PUT is a full replacement. Installed Android builds omit a blank proxy after the user clears it, so
	// an omitted key clears by default. Only an explicit proxy_changed:false, or an unchanged mask echoed by an older
	// client, identifies an unrelated edit that must retain a historical credentialed proxy.
	proxyPreserved := oldProxy != "" && ((!proxyProvided && proxyChanged != nil && !*proxyChanged) ||
		(proxyProvided && proxyEchoedMask && (proxyChanged == nil || !*proxyChanged)))
	if proxyPreserved {
		in.Proxy = oldProxy
	}
	proxyExplicit := !proxyPreserved
	if proxyExplicit {
		if err := checkProxyURL(in.Proxy); err != nil {
			return err
		}
	}
	if err := checkChannel(in, proxyExplicit); err != nil {
		return err
	}
	var storedModels []proto.ChannelModel
	if i >= 0 {
		storedModels = r.catalog[i].Models
	}
	// Reported ownership belongs to discovery, even when an older editor omits it.
	owners := make(map[string]string, len(storedModels))
	for _, m := range storedModels {
		owners[m.Canonical] = m.OwnedBy
	}
	in.Models = slices.Clone(in.Models)
	for i, m := range in.Models {
		in.Models[i].OwnedBy = owners[m.Canonical]
	}
	if err := checkModelEdits(in.Name, in.Models, storedModels); err != nil {
		return err
	}
	c := StoredChannel{Name: in.Name, DisplayName: in.DisplayName, BaseURL: in.BaseURL, Auth: in.Auth, Proxy: in.Proxy,
		NoProxy: in.NoProxy, Share: in.Share, ScopeMachines: in.ScopeMachines, Delivery: in.Delivery,
		Endpoints: in.Endpoints, Models: in.Models, ModelPolicy: in.ModelPolicy, Quota: in.Quota, Created: now, Updated: now}
	if c.ModelPolicy != nil {
		policy := *c.ModelPolicy
		policy.DiscoveredAt, policy.LastDiscovery = time.Time{}, nil
		c.ModelPolicy = &policy
	}
	if i >= 0 {
		old := r.catalog[i].upgradeLegacy(caps)
		c.Created, c.KeySealed, c.HeadersSealed = old.Created, old.KeySealed, old.HeadersSealed
		c.RemoteBaseURL, c.MachineBaseURLs, c.EnvSealed = old.RemoteBaseURL, old.MachineBaseURLs, old.EnvSealed
		c.KeyReferenceSealed, c.Credential = old.KeyReferenceSealed, old.Credential
		c.Extension = cloneChannelExtensionBinding(old.Extension)
		c.DiscoveredModels = old.DiscoveredModels
		c.DiscoveryManual = old.DiscoveryManual
		c.DiscoveryRemoved = removedByOwner(old, in.Models)
		if c.ModelPolicy == nil && old.ModelPolicy != nil {
			policy := *old.ModelPolicy
			if old.ModelPolicy.Discover != nil {
				d := *old.ModelPolicy.Discover
				policy.Discover = &d
			}
			c.ModelPolicy = &policy
		}
		if c.ModelPolicy != nil {
			policy := *c.ModelPolicy
			policy.DiscoveredAt, policy.LastDiscovery = time.Time{}, nil // read-only: a client cannot forge a discovery
			if old.ModelPolicy != nil {
				policy.DiscoveredAt, policy.LastDiscovery = old.ModelPolicy.DiscoveredAt, old.ModelPolicy.LastDiscovery
			}
			c.ModelPolicy = &policy
		}
		c.AliasNames = slices.Clone(old.AliasNames) // the names it had stay its names
	}
	// An older client's bindings say only names and Base URLs.
	c.LegacyBindings = in.LegacyBindings
	if up := c.upgradeLegacy(caps); len(in.LegacyBindings) > 0 {
		for _, b := range in.LegacyBindings {
			n := ChannelAliasName{Runtime: b.Runtime, Name: b.Alias, Model: b.Model, Effort: b.Effort}
			if b.API != "" {
				n.Runtime, n.API = "", b.API
			}
			if n.Name != "" {
				up.KeepAliasName(n)
			}
		}
		c = up
	}
	var removed []StoredLauncher
	var folded []ChannelAliasName
	for _, name := range in.ReplaceLaunchers {
		j := slices.IndexFunc(r.owned, func(l StoredLauncher) bool { return l.Name == name })
		if j < 0 {
			return i18n.Err("assistant-execution.err_replace", i18n.Args{"launcher": name, "channel": in.Name})
		}
		l := r.owned[j]
		if err := c.foldLauncher(l, in.ReplaceSlots[name], caps, folded); err != nil {
			return err
		}
		folded = append(folded, c.AliasNames[len(c.AliasNames)-1])
		removed = append(removed, l)
		if fk, ok := foldedKeys[name]; ok && c.KeySealed == "" && fk.was == l.KeySealed {
			// a reference: the channel keeps the value read for it, and the reference to rotate from
			k, err := s.sealChannelKey(fk.value, "", channelCredential{Source: ChannelKeyReference, Provider: fk.provider}, now)
			if err != nil {
				return err
			}
			c.KeySealed, c.KeyReferenceSealed, c.Credential = k.keySealed, l.KeySealed, &k.credential
		} else if c.KeySealed == "" && l.KeySealed != "" {
			// a launcher's key moves into the channel as it is: the Hub-held key a launcher had stays the channel's
			c.KeySealed, c.KeyReferenceSealed, c.Credential = l.KeySealed, "", s.foldedCredential(l.KeySealed, now)
		}
		if c.HeadersSealed == "" {
			c.HeadersSealed = l.HeadersSealed
		}
		if in.Share == "" && c.Share == "" {
			c.Share, c.ScopeMachines = l.share(), slices.Clone(l.ScopeMachines)
		}
		c.Auth, c.Proxy, c.NoProxy = cmp.Or(c.Auth, l.Auth), cmp.Or(c.Proxy, l.Proxy), cmp.Or(c.NoProxy, l.NoProxy)
		c.Delivery = cmp.Or(c.Delivery, l.Delivery)
	}
	// The runtime settings the save names come last: what the owner set wins over a launcher folded in by the same save.
	if err := c.applyRuntimeSettings(in.RuntimeSettings, caps); err != nil {
		return err
	}
	c.RemoteBaseURL, c.MachineBaseURLs = addresses.baseURLs(c.RemoteBaseURL, c.MachineBaseURLs)
	if key != nil {
		cred := key.credential
		c.KeySealed, c.KeyReferenceSealed, c.Credential = key.keySealed, key.referenceSealed, &cred
	}
	seal := func(dst *string, value string) error {
		if value == "" {
			*dst = ""
			return nil
		}
		sealed, err := s.SealKey(value)
		if err != nil {
			return err
		}
		*dst = sealed
		return nil
	}
	if in.Headers != "" {
		if err := seal(&c.HeadersSealed, in.Headers); err != nil {
			return err
		}
	}
	if in.Env != nil {
		if err := seal(&c.EnvSealed, strings.TrimSpace(*in.Env)); err != nil {
			return err
		}
	}
	if err := s.checkChannelRuns(c, r, caps, in.ReplaceLaunchers); err != nil {
		return err
	}
	// Explicit replacements and proxy values supplied by folded launchers are new persisted values and cannot carry
	// userinfo. An untouched historical channel proxy is existing data and survives an unrelated launcher fold.
	if proxyExplicit || c.Proxy != oldProxy {
		if err := checkStoredChannelProxy(c); err != nil {
			return err
		}
	}
	c.Share, c.Delivery = cmp.Or(c.Share, ShareAll), cmp.Or(c.Delivery, proto.DeliveryOnDemand)
	if c.hourlyDiscovery() && c.Extension != nil && c.Extension.Mode == proto.ChannelExtensionLive {
		return i18n.Err("assistant-execution.err_channel_field", i18n.Args{"channel": c.Name, "field": "model_policy"})
	}
	if discoverOnSave(c.ModelPolicy) {
		// Slow upstream IO must not hold up conversation picks or unrelated catalog readers. Recheck both
		// channels and launchers after reacquiring the lock; a concurrent edit wins over this stale save.
		s.models.Mu.Unlock()
		discoveryErr := s.discoverChannel(ctx, &c)
		s.models.Mu.Lock()
		if discoveryErr != nil {
			return discoveryErr
		}
		fresh, readErr := s.readChannelRecords(ctx)
		if readErr != nil {
			return readErr
		}
		if fresh.state.Revision != r.state.Revision || !reflect.DeepEqual(fresh.owned, r.owned) {
			return ErrChannelRevision
		}
		now = time.Now().UTC()
		c.Updated = now
	}
	r.point(now, "save", c.Name, removed, nil)
	r.owned = slices.DeleteFunc(r.owned, func(l StoredLauncher) bool { return slices.Contains(in.ReplaceLaunchers, l.Name) })
	r.catalog = slices.Clone(r.catalog)
	if i >= 0 {
		r.catalog[i] = c
	} else {
		r.catalog = append(r.catalog, c)
	}
	slices.SortFunc(r.catalog, func(a, b StoredChannel) int { return strings.Compare(a.Name, b.Name) })
	return s.storeChannelRecords(ctx, r)
}

// checkStoredChannelProxy validates the raw merged record, not its settings projection, which intentionally masks
// historical userinfo. Extension adoption and live-spec updates use the same final-record gate as manual saves.
func checkStoredChannelProxy(c StoredChannel) error { return checkProxyURL(c.Proxy) }

// trimChannelConfig is in with the spaces around its words removed.
func trimChannelConfig(in proto.ChannelConfig) proto.ChannelConfig {
	in.Name, in.DisplayName, in.BaseURL = strings.TrimSpace(in.Name), strings.TrimSpace(in.DisplayName), strings.TrimSpace(in.BaseURL)
	in.APIKeyReference = strings.TrimSpace(in.APIKeyReference)
	in.APIKey, in.Auth, in.Proxy, in.NoProxy = strings.TrimSpace(in.APIKey), strings.TrimSpace(in.Auth), strings.TrimSpace(in.Proxy), strings.TrimSpace(in.NoProxy)
	in.Share, in.Delivery = strings.TrimSpace(in.Share), strings.TrimSpace(in.Delivery)
	in.Endpoints = slices.Clone(in.Endpoints)
	for i := range in.Endpoints {
		e := &in.Endpoints[i]
		e.Protocol, e.BaseURL = proto.WireProtocol(strings.TrimSpace(string(e.Protocol))), strings.TrimSpace(e.BaseURL)
	}
	in.LegacyBindings = slices.Clone(in.LegacyBindings)
	for i := range in.LegacyBindings {
		b := &in.LegacyBindings[i]
		b.Runtime, b.Alias, b.API = strings.TrimSpace(b.Runtime), strings.TrimSpace(b.Alias), strings.TrimSpace(b.API)
		b.BaseURL, b.Model, b.Effort = strings.TrimSpace(b.BaseURL), strings.TrimSpace(b.Model), strings.TrimSpace(b.Effort)
	}
	in.Aliases, in.RemovedModels = nil, nil // read-only
	in.ExtensionSource = nil
	in.RuntimeSettings = trimRuntimeSettings(in.RuntimeSettings)
	if len(in.ReplaceSlots) > 0 {
		slots := make(map[string]proto.ChannelReplaceSlot, len(in.ReplaceSlots))
		for k, v := range in.ReplaceSlots {
			slots[strings.TrimSpace(k)] = proto.ChannelReplaceSlot{
				Runtime: strings.TrimSpace(v.Runtime),
				API:     strings.TrimSpace(v.API),
			}
		}
		in.ReplaceSlots = slots
	}
	if in.Quota != nil {
		q := proto.ChannelQuota{Source: strings.TrimSpace(in.Quota.Source), Provider: strings.TrimSpace(in.Quota.Provider)}
		in.Quota = &q
	}
	return in
}

// deleteChannel removes the channel called name, and with it its aliases, as a change at revision (nil: any).
func (s *Component) deleteChannel(ctx context.Context, name string, revision *int64) error {
	s.models.Mu.Lock()
	r, err := s.readChannelRecords(ctx)
	if err != nil {
		s.models.Mu.Unlock()
		return err
	}
	if revision != nil && *revision != r.state.Revision {
		s.models.Mu.Unlock()
		return ErrChannelRevision
	}
	i := slices.IndexFunc(r.catalog, func(c StoredChannel) bool { return c.Name == name })
	if i < 0 {
		s.models.Mu.Unlock()
		return errChannelNotFound
	}
	caps := s.RuntimeCaps(ctx)
	deleted := r.catalog[i].upgradeLegacy(caps)
	removedAliases := map[string]bool{}
	for _, run := range deleted.Runs(caps) {
		if alias := strings.TrimSpace(run.Name); alias != "" {
			removedAliases[alias] = true
		}
	}
	for _, alias := range deleted.AliasNames {
		if aliasName := strings.TrimSpace(alias.Name); aliasName != "" {
			removedAliases[aliasName] = true
		}
	}
	r.point(time.Now().UTC(), "delete", name, nil, nil)
	r.catalog = slices.Delete(slices.Clone(r.catalog), i, i+1)
	for _, other := range r.catalog {
		for _, run := range other.Runs(caps) {
			delete(removedAliases, run.Name)
		}
	}
	for _, owned := range r.owned {
		delete(removedAliases, owned.Name)
	}
	if r.removed, err = s.recordRemoved(ctx, WithChannelAliases(nil, []StoredChannel{deleted}, caps), slices.Sorted(maps.Keys(removedAliases))); err == nil {
		err = s.storeChannelRecords(ctx, r)
	}
	s.models.Mu.Unlock()
	if err == nil && len(removedAliases) > 0 {
		s.pruneRemovedLauncherPicks(ctx, func(_, launcher string) bool { return removedAliases[launcher] })
	}
	return err
}

// rollbackChannels restores the rollback point of revision (nil: the newest). What it replaces becomes a point of its
// own, so a rollback can be undone the same way. Like any change, it stops no running session: new sessions, and
// each running one's next turn, use what it restores.
func (c *Component) rollbackChannels(ctx context.Context, revision *int64) error {
	c.models.Mu.Lock()
	defer c.models.Mu.Unlock()
	r, err := c.readChannelRecords(ctx)
	if err != nil {
		return err
	}
	i := len(r.state.Points) - 1
	if revision != nil {
		i = slices.IndexFunc(r.state.Points, func(p execChannelPoint) bool { return p.Revision == *revision })
	}
	if i < 0 {
		return errChannelNoRollback
	}
	now := time.Now().UTC()
	catalog, owned, back, dropped := r.restore(i, now, c.RuntimeCaps(ctx))
	r.point(now, "rollback", "", dropped, back)
	r.catalog, r.owned = catalog, owned
	return c.storeChannelRecords(ctx, r)
}

// ChannelCatalogView is GET /api/v1/execution/channels.
func (s *Component) ChannelCatalogView(ctx context.Context) (proto.ChannelCatalogView, error) {
	catalog, err := s.ReadChannelCatalog(ctx)
	if err != nil {
		return proto.ChannelCatalogView{}, err
	}
	var state execChannelState
	if st := s.host.Store(); st != nil {
		if _, err := st.Setting(ctx, execChannelStateKey, &state); err != nil {
			return proto.ChannelCatalogView{}, err
		}
	}
	caps := s.RuntimeCaps(ctx)
	v := proto.ChannelCatalogView{Revision: state.Revision, Channels: []proto.ChannelConfig{}, Rollbacks: []proto.ChannelRevision{}}
	for _, c := range catalog {
		v.Channels = append(v.Channels, s.channelConfigView(c, caps))
	}
	for i := len(state.Points) - 1; i >= 0; i-- {
		p := state.Points[i]
		v.Rollbacks = append(v.Rollbacks, proto.ChannelRevision{Revision: p.Revision, At: p.At, Action: p.Action,
			Channel: p.Channel, Channels: slices.Clone(p.Names)})
	}
	return v, nil
}

// ChannelQuotaOf is the usage source of the channel launcher is an alias of; false for a launcher of its own, or a
// channel that declares none.
func (s *Component) ChannelQuotaOf(ctx context.Context, launcher string) (GatewayQuotaPool, bool) {
	l, ok := s.ManagedNamed(ctx, launcher)
	if !ok || l.Channel == "" {
		return GatewayQuotaPool{}, false
	}
	catalog, _ := s.channelCatalog(ctx)
	i := slices.IndexFunc(catalog, func(c StoredChannel) bool { return c.Name == l.Channel })
	if i < 0 || catalog[i].Quota == nil {
		return GatewayQuotaPool{}, false
	}
	pool := GatewayQuotaPool{Source: catalog[i].Quota.Source, Provider: catalog[i].Quota.Provider}
	return pool, pool.Valid()
}

// channelPoolModel is the name model's use is counted under in the quota source of launcher's channel: the model's
// declared pool, else model itself.
func (s *Component) channelPoolModel(ctx context.Context, launcher, model string) string {
	l, ok := s.ManagedNamed(ctx, launcher)
	if !ok || l.Channel == "" || model == "" {
		return model
	}
	catalog, _ := s.channelCatalog(ctx)
	for _, c := range catalog {
		if c.Name != l.Channel {
			continue
		}
		ch := c.supply()
		if m, _, ok := FindModel(ch, model); ok && m.QuotaPool != "" {
			return m.QuotaPool
		}
	}
	return model
}

// ChannelAliasTitle is what a picker that lists launchers one row each (the iPhone's native picker, the web's provider
// rows) calls one of a channel's aliases: "<runtime> · <channel>", so every row says which engine runs on which channel
// without its launcher ID ("<channel>-<runtime>"); a direct API is the channel's own name. The channel's display name
// is used, else its name. Only the shown name changes: selection, presets and defaults keep the alias's ID.
func ChannelAliasTitle(l StoredLauncher) string {
	channel := strings.TrimSpace(l.DisplayName)
	if channel == "" {
		channel = l.ChannelAlias
	}
	if l.Kind == "api" {
		return channel
	}
	return channelRuntimeTitle(l.AgentType()) + " · " + channel
}

// channelRuntimeTitle is a runtime's product name, as the apps' built-in titles name it; an unknown runtime keeps its
// own name.
func channelRuntimeTitle(runtime string) string {
	switch runtime {
	case "claude":
		return "Claude Code"
	case "codex":
		return "Codex"
	case "agy":
		return "Antigravity CLI"
	case "omp":
		return "Oh My Pi"
	case "cursor":
		return "Cursor"
	case "gemini":
		return "Gemini CLI"
	}
	return runtime
}
