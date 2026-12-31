package proto

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

// Four-dimension execution (docs/assistant/execution-spec.md): what runs a conversation or an Agent is four
// independent choices, the engine (Runtime), the connection to the upstream (Channel), the canonical model (Model) and
// the thinking effort (Effort). A launcher is a read-only compatibility alias of one (runtime, channel) pair with a
// default model and effort, so every client and `personad launch <name>` that knows only launchers keeps working.
// Nothing here names a channel, a gateway or a model list: those come from what runtimes, channels and computers
// declare.

// ExecutionSpec is the four dimensions. Every field may be empty: it inherits from the layer below (Inherit).
type ExecutionSpec struct {
	// Runtime is the engine that drives the Agent loop on a computer ("claude", "agy", "codex", a runtime plugin's).
	Runtime string `json:"runtime,omitempty"`
	// Channel is the connection the engine reaches its model through: a native sign-in ("native:<runtime>"), a
	// Persona-managed gateway or API (its name), or a computer's own shell launcher ("shell:<name>").
	Channel string `json:"channel,omitempty"`
	// Model is the canonical model id, never with an effort folded into it.
	Model string `json:"model,omitempty"`
	// Effort is the platform's thinking level ("auto", "low" … "max"); the channel's adapter maps it onto the wire.
	Effort string `json:"effort,omitempty"`
}

// Trimmed is s with the spaces around each field removed.
func (s ExecutionSpec) Trimmed() ExecutionSpec {
	return ExecutionSpec{Runtime: strings.TrimSpace(s.Runtime), Channel: strings.TrimSpace(s.Channel),
		Model: strings.TrimSpace(s.Model), Effort: strings.TrimSpace(s.Effort)}
}

// IsZero reports whether s sets no dimension.
func (s ExecutionSpec) IsZero() bool { return s == (ExecutionSpec{}) }

// Inherit fills every dimension s leaves empty from base: the lower layer's value wins only where s says nothing.
func (s ExecutionSpec) Inherit(base ExecutionSpec) ExecutionSpec {
	if s.Runtime == "" {
		s.Runtime = base.Runtime
	}
	if s.Channel == "" {
		s.Channel = base.Channel
	}
	if s.Model == "" {
		s.Model = base.Model
	}
	if s.Effort == "" {
		s.Effort = base.Effort
	}
	return s
}

// nativeChannelPrefix starts the name of a runtime's own sign-in channel.
const nativeChannelPrefix = "native:"

// shellChannelPrefix starts the name of a computer's own shell launcher channel.
const shellChannelPrefix = "shell:"

// NativeChannel is the name of runtime's own sign-in channel.
func NativeChannel(runtime string) string { return nativeChannelPrefix + runtime }

// NativeChannelRuntime is the runtime whose own sign-in channel name is; false for any other channel.
func NativeChannelRuntime(name string) (string, bool) {
	r, ok := strings.CutPrefix(name, nativeChannelPrefix)
	return r, ok && r != ""
}

// ShellChannel is the name of the channel of a computer's own shell launcher called launcher.
func ShellChannel(launcher string) string { return shellChannelPrefix + launcher }

// ShellChannelLauncher is the shell launcher a shell channel name stands for; false for any other channel.
func ShellChannelLauncher(name string) (string, bool) {
	l, ok := strings.CutPrefix(name, shellChannelPrefix)
	return l, ok && l != ""
}

// ChannelKind is how a channel reaches its upstream.
type ChannelKind string

// ChannelNative is a runtime's own sign-in on a computer (a subscription login, an OAuth session).
const ChannelNative ChannelKind = "native"

// ChannelManaged is a gateway or direct API the hub keeps, its key sealed on the hub.
const ChannelManaged ChannelKind = "managed"

// ChannelExternalShell is a computer's own launcher (a shell function, a wrapper script on its PATH).
const ChannelExternalShell ChannelKind = "external_shell"

// Valid reports whether k is one of the kinds.
func (k ChannelKind) Valid() bool {
	return k == ChannelNative || k == ChannelManaged || k == ChannelExternalShell
}

// WireProtocol is an LLM protocol a runtime speaks or a channel serves. The set is open (a runtime plugin may
// declare its own); the constants are the ones the built-in adapters know.
type WireProtocol string

// ProtocolAnthropicMessages is Anthropic's Messages API.
const ProtocolAnthropicMessages WireProtocol = "anthropic_messages"

// ProtocolOpenAIResponses is OpenAI's Responses API.
const ProtocolOpenAIResponses WireProtocol = "openai_responses"

// ProtocolOpenAIChat is OpenAI's Chat Completions API.
const ProtocolOpenAIChat WireProtocol = "openai_chat"

// ProtocolGeminiNative is Gemini's own generateContent API.
const ProtocolGeminiNative WireProtocol = "gemini_native"

// ProtocolACPNative is an engine's own Agent Client Protocol session against its native sign-in.
const ProtocolACPNative WireProtocol = "acp_native"

// WellFormed reports whether p is a protocol name: 1 to 40 of a-z, 0-9 and _.
func (p WireProtocol) WellFormed() bool {
	if len(p) == 0 || len(p) > 40 {
		return false
	}
	for _, r := range p {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_') {
			return false
		}
	}
	return true
}

// EdgeTier is how faithfully a channel serves a model over a protocol.
type EdgeTier string

// EdgeNative is the model's own protocol, passed straight through.
const EdgeNative EdgeTier = "native"

// EdgeBridgedStable is a translation between protocols whose core loop (replies, tools, thinking) is stable.
const EdgeBridgedStable EdgeTier = "bridged_stable"

// EdgeBridgedExperimental is a translation with known behaviour gaps: it is allowed with a notice and kept out of
// the default recommendations.
const EdgeBridgedExperimental EdgeTier = "bridged_experimental"

// Valid reports whether t is one of the tiers.
func (t EdgeTier) Valid() bool {
	return t == EdgeNative || t == EdgeBridgedStable || t == EdgeBridgedExperimental
}

// Rank orders the tiers, best first: native 0, bridged_stable 1, bridged_experimental 2, anything else 3.
func (t EdgeTier) Rank() int {
	switch t {
	case EdgeNative:
		return 0
	case EdgeBridgedStable:
		return 1
	case EdgeBridgedExperimental:
		return 2
	}
	return 3
}

// EffortVia is how a runtime takes a thinking effort.
type EffortVia string

// EffortCLIFlag is a start flag (--effort, -c model_reasoning_effort).
const EffortCLIFlag EffortVia = "cli_flag"

// EffortEnv is an environment variable set at start.
const EffortEnv EffortVia = "env"

// EffortACPConfig is a per-session ACP configuration option.
const EffortACPConfig EffortVia = "acp_config"

// EffortModelSuffix is a model id with the effort appended ("<model>-<effort>"), for upstreams that take only that.
const EffortModelSuffix EffortVia = "model_suffix"

// EffortNone is no effort setting at all.
const EffortNone EffortVia = "none"

// RuntimeCapability is what a runtime declares it can do (its built-in adapter, or a runtime plugin through
// assistant.execution).
type RuntimeCapability struct {
	// Runtime is the runtime's name, as launchers name their agent.
	Runtime string `json:"runtime"`
	// Protocols are the protocols it speaks to a gateway or API, preferred first. Empty: it runs on its own native
	// sign-in or shell launchers only.
	Protocols []WireProtocol `json:"protocols,omitempty"`
	// EffortVia is how it takes a thinking effort.
	EffortVia EffortVia `json:"effort_via,omitempty"`
	// Efforts are the efforts it takes, weakest first; empty is unknown (any).
	Efforts []string `json:"efforts,omitempty"`
	// LiveSwitch are the dimensions a running session changes for its next turn without a restart ("model",
	// "effort"), as its adapter was measured to do. Only the switch classifier and the node's adapters read it.
	LiveSwitch []string `json:"live_switch,omitempty"`
	// ResumeAcrossChannel: after a restart on another channel of a protocol it speaks, the runtime resumes the same
	// session id (its transcript is its own, not the upstream's).
	ResumeAcrossChannel bool `json:"resume_across_channel,omitempty"`
	// StartOnly are the settings it takes only when it starts ("base_url", "key", "headers", "proxy").
	StartOnly []string `json:"start_only,omitempty"`
	// Families are the model families it was made for ("claude", "gpt", "gemini"); a model of another family runs
	// on it only through an experimental bridge. Empty: any family.
	Families []string `json:"families,omitempty"`
	// Managed: a managed launcher runs it, so it runs on every managed channel that serves a protocol it speaks.
	Managed bool `json:"managed,omitempty"`
}

// CanLiveSwitch reports whether a running session of the runtime changes dim without a restart.
func (c RuntimeCapability) CanLiveSwitch(dim string) bool { return slices.Contains(c.LiveSwitch, dim) }

// Speaks reports whether the runtime speaks p.
func (c RuntimeCapability) Speaks(p WireProtocol) bool { return slices.Contains(c.Protocols, p) }

// ChannelEdge is one protocol a channel serves a model over, and how well.
type ChannelEdge struct {
	// Protocol is the protocol.
	Protocol WireProtocol `json:"protocol"`
	// Tier is how faithfully the model is served over it.
	Tier EdgeTier `json:"tier"`
	// WireModel is the id the upstream takes over this protocol when it differs from the canonical one.
	WireModel string `json:"wire_model,omitempty"`
	// EffortVia is model_suffix when the upstream takes the effort only as a model id suffix over this protocol.
	EffortVia EffortVia `json:"effort_via,omitempty"`
	// Warnings are the channel's own words about known gaps on this edge, shown as they are.
	Warnings []string `json:"warnings,omitempty"`
}

// ModelCaps are what a model can do, as its channel declares it; nil: unknown.
type ModelCaps struct {
	// Tools: it calls tools.
	Tools bool `json:"tools,omitempty"`
	// Thinking: it thinks before it answers.
	Thinking bool `json:"thinking,omitempty"`
	// ThinkingText: its thinking comes back as text.
	ThinkingText bool `json:"thinking_text,omitempty"`
	// Images: it reads images.
	Images bool `json:"images,omitempty"`
}

// EffortWire is how a channel takes a model's thinking effort on the wire.
type EffortWire struct {
	// Via is param (the runtime's own effort setting), model_suffix (the effort folded into the model id) or none.
	Via EffortVia `json:"via"`
	// Map is the wire model id of each effort for model_suffix; a level it leaves out is "<model>-<level>".
	Map map[string]string `json:"map,omitempty"`
}

// EffortParam is an effort the runtime passes in its own setting (EffortWire.Via).
const EffortParam EffortVia = "param"

// WireModel is the model id model takes at effort over a model_suffix wire.
func (w EffortWire) WireModel(model, effort string) string {
	if id := w.Map[effort]; id != "" {
		return id
	}
	return model + "-" + effort
}

// ModelPolicyMode is how a channel treats a model it does not list.
type ModelPolicyMode string

// ModelPolicyFixed runs only the listed models.
const ModelPolicyFixed ModelPolicyMode = "fixed"

// ModelPolicyPassthrough runs any model id; the list is a recommendation.
const ModelPolicyPassthrough ModelPolicyMode = "passthrough"

// Valid reports whether m is one of the modes.
func (m ModelPolicyMode) Valid() bool { return m == ModelPolicyFixed || m == ModelPolicyPassthrough }

// ModelDiscover is where the hub reads a channel's models from on request, on save or hourly.
type ModelDiscover struct {
	// Path is the upstream's model list path ("/v1/models").
	Path string `json:"path"`
	// Protocol is the protocol the list is read over.
	Protocol WireProtocol `json:"protocol,omitempty"`
	// Refresh is "manual" (default), "save" or "hourly" (on save and in the background).
	Refresh string `json:"refresh,omitempty"`
	// Include, when set, keeps only the listed models whose id matches one of these patterns ("*" is any run of
	// characters, "?" one character, case-insensitive, matched against the whole id including a vendor prefix).
	Include []string `json:"include,omitempty"`
	// Exclude skips the listed models whose id matches one of these patterns, after Include.
	Exclude []string `json:"exclude,omitempty"`
	// Efforts are the thinking levels given to a discovered model that neither the upstream nor the built-in
	// catalog says anything about; empty: such a model stays without levels.
	Efforts []string `json:"efforts,omitempty"`
	// DefaultEffort is the default level that goes with Efforts; empty: none. It is one of Efforts.
	DefaultEffort string `json:"default_effort,omitempty"`
}

// DiscoveryReport is what the last successful discovery kept of what the upstream listed (read-only, set by the hub).
type DiscoveryReport struct {
	// Listed is how many distinct valid model ids the upstream listed.
	Listed int `json:"listed"`
	// Filtered is how many of them Include / Exclude skipped.
	Filtered int `json:"filtered,omitempty"`
	// Kept is how many of them the channel now lists.
	Kept int `json:"kept"`
	// OverLimit is how many models were left out because the channel lists at most Limit (models the owner added
	// by hand are kept first, then the ones the upstream lists, in its order).
	OverLimit int `json:"over_limit,omitempty"`
	// Limit is the most models one channel lists.
	Limit int `json:"limit"`
	// Filled is how many kept models took their thinking levels from the built-in catalog or the channel's defaults.
	Filled int `json:"filled,omitempty"`
}

// ModelPolicy is how a channel declares its models.
type ModelPolicy struct {
	// DiscoveredAt is the last successful complete discovery, never a failed attempt.
	DiscoveredAt time.Time `json:"discovered_at,omitzero"`
	// Mode is fixed or passthrough.
	Mode ModelPolicyMode `json:"mode"`
	// Discover, when set, is where the model list is read from.
	Discover *ModelDiscover `json:"discover,omitempty"`
	// LastDiscovery is what the last successful discovery kept (read-only, like DiscoveredAt); nil before one.
	LastDiscovery *DiscoveryReport `json:"last_discovery,omitempty"`
}

// EffectiveModelPolicy is the mode a channel with policy p and models runs under: p's own, else passthrough for a
// channel that lists none and fixed for one that lists some (how channels saved before the policy behaved).
func EffectiveModelPolicy(p *ModelPolicy, models []ChannelModel) ModelPolicyMode {
	if p != nil && p.Mode.Valid() {
		return p.Mode
	}
	if len(models) == 0 {
		return ModelPolicyPassthrough
	}
	return ModelPolicyFixed
}

// ChannelEndpoint is one protocol a managed channel serves.
type ChannelEndpoint struct {
	// Protocol is the protocol.
	Protocol WireProtocol `json:"protocol"`
	// BaseURL is where it is served when not at the channel's Base URL.
	BaseURL string `json:"base_url,omitempty"`
	// API: the manager's own direct API calls may use it too (Messages, Responses or Chat Completions).
	API bool `json:"api,omitempty"`
}

// UnmarshalJSON reads an endpoint given as its protocol alone, as channels saved before endpoints had fields were.
func (e *ChannelEndpoint) UnmarshalJSON(b []byte) error {
	if bytes.Equal(bytes.TrimSpace(b), []byte("null")) {
		return nil
	}
	var p WireProtocol
	if err := json.Unmarshal(b, &p); err == nil {
		*e = ChannelEndpoint{Protocol: p}
		return nil
	}
	cp := *e
	type plain ChannelEndpoint
	if err := json.Unmarshal(b, (*plain)(&cp)); err != nil {
		return err
	}
	*e = cp
	return nil
}

// EndpointProtocols are the protocols of endpoints, in order.
func EndpointProtocols(endpoints []ChannelEndpoint) []WireProtocol {
	out := make([]WireProtocol, 0, len(endpoints))
	for _, e := range endpoints {
		out = append(out, e.Protocol)
	}
	return out
}

// ModelFamily is the family a model belongs to: its declared one, else what its canonical id starts with
// ("claude", "gpt" for gpt-* and o<digit>…, "gemini"); "" when neither says.
func ModelFamily(m ChannelModel, id string) string {
	if m.Family != "" {
		return m.Family
	}
	id = strings.ToLower(id)
	switch {
	case strings.HasPrefix(id, "claude"):
		return "claude"
	case strings.HasPrefix(id, "gemini"):
		return "gemini"
	case strings.HasPrefix(id, "gpt"), len(id) > 1 && id[0] == 'o' && id[1] >= '0' && id[1] <= '9':
		return "gpt"
	}
	return ""
}

// ChannelModel is one model a channel offers, by its canonical id.
type ChannelModel struct {
	// OwnedBy is the upstream's reported model owner for display only.
	OwnedBy string `json:"owned_by,omitempty"`
	// Canonical is the canonical model id (no effort suffix).
	Canonical string `json:"canonical"`
	// Name is how people read it; empty: Canonical.
	Name string `json:"name,omitempty"`
	// Efforts are the efforts it takes, weakest first; empty is unknown.
	Efforts []string `json:"efforts,omitempty"`
	// DefaultEffort is what it runs at with no effort given.
	DefaultEffort string `json:"default_effort,omitempty"`
	// ContextWindow in tokens; 0 is unknown.
	ContextWindow int `json:"context_window,omitempty"`
	// MaxOutputTokens is the longest reply it writes; 0 is unknown.
	MaxOutputTokens int `json:"max_output_tokens,omitempty"`
	// Family is the model's family ("claude", "gpt", "gemini"); empty: read from its id (ModelFamily).
	Family string `json:"family,omitempty"`
	// Caps are what it can do; nil: unknown.
	Caps *ModelCaps `json:"caps,omitempty"`
	// EffortWire is how the channel takes its effort; nil: as its edges say (the runtime's own setting by default).
	EffortWire *EffortWire `json:"effort_wire,omitempty"`
	// QuotaPool names the model pool of the channel's quota source it draws on (a per-model usage window's name);
	// empty: the model's own id.
	QuotaPool string `json:"quota_pool,omitempty"`
	// Edges are the protocols it is served over; empty: every endpoint of the channel at its default tier.
	Edges []ChannelEdge `json:"edges,omitempty"`
}

// ChannelQuota is the usage source a channel's accounts are listed under, for dispatch by headroom: a gateway's
// account pool (usage.gateway_accounts) and the provider its accounts are of.
type ChannelQuota struct {
	// Source is the gateway source of the pool.
	Source string `json:"source"`
	// Provider is the provider the pool's accounts are of ("claude", "codex", "antigravity" or "auto").
	Provider string `json:"provider"`
}

// ChannelContributionID identifies one model_channels contribution within an extension.
type ChannelContributionID string

// String returns the contribution ID as it appears on the wire.
func (id ChannelContributionID) String() string { return string(id) }

// ChannelExtensionMode is whether a channel still syncs from its extension or has been detached for manual management.
type ChannelExtensionMode string

const (
	ChannelExtensionLive     ChannelExtensionMode = "live"
	ChannelExtensionDetached ChannelExtensionMode = "detached"
)

// Valid reports whether m is one of the extension modes.
func (m ChannelExtensionMode) Valid() bool {
	return m == ChannelExtensionLive || m == ChannelExtensionDetached
}

// ChannelExtensionHealthState is whether an extension-backed channel is currently synced or serving its cached snapshot.
type ChannelExtensionHealthState string

const (
	ChannelExtensionHealthLive           ChannelExtensionHealthState = "live"
	ChannelExtensionHealthCachedDegraded ChannelExtensionHealthState = "cached_degraded"
)

// Valid reports whether s is one of the health states.
func (s ChannelExtensionHealthState) Valid() bool {
	return s == ChannelExtensionHealthLive || s == ChannelExtensionHealthCachedDegraded
}

// ChannelDegradedReason explains why an extension-backed channel is serving its cached snapshot.
type ChannelDegradedReason string

const (
	ChannelDegradedExtensionStopped  ChannelDegradedReason = "extension_stopped"
	ChannelDegradedExtensionDisabled ChannelDegradedReason = "extension_disabled"
	ChannelDegradedExtensionCrashed  ChannelDegradedReason = "extension_crashed"
	ChannelDegradedUpgradeFailed     ChannelDegradedReason = "upgrade_failed"
	ChannelDegradedRPCTimeout        ChannelDegradedReason = "rpc_timeout"
	ChannelDegradedInvalidSpec       ChannelDegradedReason = "invalid_spec"
	ChannelDegradedUnconfigured      ChannelDegradedReason = "unconfigured"
	ChannelDegradedExtensionRemoved  ChannelDegradedReason = "extension_removed"
)

// Valid reports whether r is one of the degraded reasons.
func (r ChannelDegradedReason) Valid() bool {
	switch r {
	case ChannelDegradedExtensionStopped, ChannelDegradedExtensionDisabled, ChannelDegradedExtensionCrashed,
		ChannelDegradedUpgradeFailed, ChannelDegradedRPCTimeout, ChannelDegradedInvalidSpec,
		ChannelDegradedUnconfigured, ChannelDegradedExtensionRemoved:
		return true
	}
	return false
}

// ChannelSyncFailure is a sanitized single-line error summary from the last failed channel sync (never a secret).
type ChannelSyncFailure string

// ChannelExtensionSource describes the extension backing a managed channel and its snapshot sync state.
type ChannelExtensionSource struct {
	ExtensionID     wireids.ExtensionID         `json:"extension_id"`
	ContributionID  ChannelContributionID       `json:"contribution_id"`
	Mode            ChannelExtensionMode        `json:"mode"`
	SnapshotVersion string                      `json:"snapshot_version,omitempty"`
	SnapshotHash    string                      `json:"snapshot_hash,omitempty"`
	SnapshotETag    string                      `json:"snapshot_etag,omitempty"`
	LastSyncedAt    time.Time                   `json:"last_synced_at,omitzero"`
	HealthState     ChannelExtensionHealthState `json:"health_state,omitempty"`
	DegradedReason  ChannelDegradedReason       `json:"degraded_reason,omitempty"`
	DegradedSince   time.Time                   `json:"degraded_since,omitzero"`
	LastError       ChannelSyncFailure          `json:"last_error,omitempty"`
}

// ChannelReplaceSlot explicitly maps a legacy managed launcher being folded into a channel to a runtime or direct API
// slot (for example a legacy launcher stored with kind=null that actually serves direct messages API calls).
type ChannelReplaceSlot struct {
	Runtime string `json:"runtime,omitempty"`
	API     string `json:"api,omitempty"`
}

// ChannelSupply is what a channel offers, as the hub knows it.
type ChannelSupply struct {
	// Name is the channel's name (ExecutionSpec.Channel).
	Name string `json:"name"`
	// DisplayName is how people read it; empty: Name.
	DisplayName string `json:"display_name,omitempty"`
	// Kind is how it reaches its upstream.
	Kind ChannelKind `json:"kind"`
	// Runtime is the one runtime a native sign-in, a shell launcher or a Persona-managed launcher of its own runs;
	// empty for a managed channel, which runs every runtime that speaks one of its protocols.
	Runtime string `json:"runtime,omitempty"`
	// Runtimes are the runtimes that run on it: Runtime, or, for a managed channel, the runtimes that speak one of
	// its protocols (computed by the hub from the declarations, never stored).
	Runtimes []string `json:"runtimes,omitempty"`
	// Endpoints are the protocols it serves; empty for a native or shell channel (its runtime's own).
	Endpoints []WireProtocol `json:"endpoints,omitempty"`
	// Models are the models it offers; under a passthrough policy, the ones it recommends.
	Models []ChannelModel `json:"models,omitempty"`
	// ModelPolicy is how it treats a model it does not list; nil: EffectiveModelPolicy's default.
	ModelPolicy *ModelPolicy `json:"model_policy,omitempty"`
	// Quota is the usage source its accounts draw on; nil: none declared.
	Quota *ChannelQuota `json:"quota,omitempty"`
	// ExtensionSource describes the extension backing a live channel, if any.
	ExtensionSource *ChannelExtensionSource `json:"extension_source,omitempty"`
	// Rev changes whenever the channel is saved.
	Rev string `json:"rev,omitempty"`
}

// Model is the model of the channel whose canonical id is id; false when it does not list it.
func (c ChannelSupply) Model(id string) (ChannelModel, bool) {
	i := slices.IndexFunc(c.Models, func(m ChannelModel) bool { return m.Canonical == id })
	if i < 0 {
		return ChannelModel{}, false
	}
	return c.Models[i], true
}

// ChannelConfig is one managed channel as Settings shows and edits it. The key, headers and environment are write-only: a view
// says only whether there are any.
type ChannelConfig struct {
	// Name is the channel's name: letters, digits, _ and -.
	Name string `json:"name"`
	// DisplayName is how people read it.
	DisplayName string `json:"display_name,omitempty"`
	// BaseURL is the gateway's address.
	BaseURL string `json:"base_url"`
	// RemoteBaseURL overrides the gateway on remote computers. Omit to keep it, send "" to clear.
	RemoteBaseURL *string `json:"remote_base_url,omitempty"`
	// MachineBaseURLs overrides either address per computer. Empty or null entries remove an override.
	MachineBaseURLs map[string]*string `json:"machine_base_urls,omitempty"`
	// Env is write-only launcher environment, one NAME=value per line. Omit to keep it, send "" to clear.
	Env    *string `json:"env,omitempty"`
	HasEnv bool    `json:"has_env,omitempty"`
	// APIKey (write-only): the key itself; empty on an update keeps the one there. A secret reference here is
	// refused: it goes in APIKeyReference.
	APIKey string `json:"api_key,omitempty"`
	// APIKeyReference (write-only): a secret reference (op://vault/item/field) the key is read from once, now, while
	// the owner saves; the channel keeps the value sealed, and only an explicit rotation asks the reference again.
	APIKeyReference string `json:"api_key_reference,omitempty"`
	// HasKey says the channel has a key.
	HasKey bool `json:"has_key,omitempty"`
	// KeySource is where the key came from: "manual" (typed in) or "reference" (read from a secret provider); empty
	// for no key, or one saved before the channel recorded it.
	KeySource string `json:"key_source,omitempty"`
	// KeyProvider is the provider extension a "reference" key was read from.
	KeyProvider string `json:"key_provider,omitempty"`
	// KeyFingerprintShort tells keys apart without showing one: a keyed hash of the value, cut short.
	KeyFingerprintShort string `json:"key_fp_short,omitempty"`
	// KeyRotatedAt is when the key was last entered or rotated.
	KeyRotatedAt time.Time `json:"key_rotated_at,omitzero"`
	// Headers (write-only): extra request headers, one "Name: value" a line; empty on an update keeps them.
	Headers string `json:"headers,omitempty"`
	// HasHeaders says the channel has headers.
	HasHeaders bool `json:"has_headers,omitempty"`
	// Auth is how the key goes: "api_key" (the default) or "bearer".
	Auth string `json:"auth,omitempty"`
	// Proxy is the HTTP(S) proxy for the gateway.
	Proxy string `json:"proxy,omitempty"`
	// ProxyMasked says Proxy is a host-only projection of a stored credentialed historical proxy.
	ProxyMasked bool `json:"proxy_masked,omitempty"`
	// NoProxy is NO_PROXY for the gateway.
	NoProxy string `json:"no_proxy,omitempty"`
	// Share is its device scope: "all", "selected" or "none".
	Share string `json:"share,omitempty"`
	// ScopeMachines are the computers of a "selected" scope (and the work computers of an "all" one).
	ScopeMachines []string `json:"scope_machines,omitempty"`
	// Delivery is how computers get its key: "on_demand" or "push".
	Delivery string `json:"delivery,omitempty"`
	// Endpoints are the protocols it serves, each where it is served; every managed runtime that speaks one runs on
	// the channel.
	Endpoints []ChannelEndpoint `json:"endpoints"`
	// Models are the models it offers; under a passthrough policy, the ones it recommends.
	Models []ChannelModel `json:"models,omitempty"`
	// ModelPolicy is how it treats a model it does not list; nil: EffectiveModelPolicy's default.
	ModelPolicy *ModelPolicy `json:"model_policy,omitempty"`
	// Quota is the usage source its accounts draw on.
	Quota *ChannelQuota `json:"quota,omitempty"`
	// Aliases (read-only) are the launcher names the hub gives the channel's runtimes and direct APIs, for older
	// clients, older computers and `personad launch <alias>`.
	Aliases []LauncherAlias `json:"aliases,omitempty"`
	// RuntimeSettings are the launch settings of the runtimes and direct APIs it runs (ChannelRuntimeSettings): a view
	// lists one for each that runs; a save changes only the ones it names, and of those only the fields it names.
	RuntimeSettings []ChannelRuntimeSettings `json:"runtime_settings,omitempty"`
	// RemovedModels (read-only) are models its model discovery lists that the owner removed from Models: a refresh
	// leaves them out until a save offers one again by sending it in Models.
	RemovedModels []ChannelModel `json:"removed_models,omitempty"`
	// ReplaceLaunchers (write-only): managed launchers folded into this channel by this save, each of a runtime that
	// speaks one of its protocols, or a direct API it serves; their key and scope seed the channel's when it has none,
	// and the launchers themselves go, their names living on as the aliases of their runtimes.
	ReplaceLaunchers []string `json:"replace_launchers,omitempty"`
	// ReplaceSlots (write-only): optional per-launcher slot override when folding legacy launchers (e.g. kind=null).
	ReplaceSlots map[string]ChannelReplaceSlot `json:"replace_slots,omitempty"`
	// ExtensionSource (read-only): live extension binding and snapshot sync status, if backed by an extension.
	ExtensionSource *ChannelExtensionSource `json:"extension_source,omitempty"`
	// LegacyBindings (write-only) are the bindings an older client still sends (execspec_compat.go); a save reads
	// their alias names and Base URLs and keeps none of them.
	LegacyBindings []LegacyChannelBinding `json:"bindings,omitempty"`
	// Rev changes whenever it is saved.
	Rev string `json:"rev,omitempty"`
	// Updated is when it was last saved.
	Updated time.Time `json:"updated,omitzero"`
}

// MarshalJSON also protects an input accidentally serialized before it becomes a view.
func (c ChannelConfig) MarshalJSON() ([]byte, error) {
	type wire ChannelConfig
	c.Env = nil
	return json.Marshal(wire(c))
}

// ChannelRuntimeSettings are the launch settings of one runtime (or direct API) a managed channel runs: what its
// launcher alias starts with (docs/assistant/execution-spec.md "Runtime settings"). The fields are
// ManagedLauncher's of the same names. A view names every field that is set. A save changes only the fields it
// names: one left out (an older client) keeps what is stored, and "", 0, false or [] clears it.
type ChannelRuntimeSettings struct {
	// Runtime is the runtime ("claude", "codex"); empty for a direct API.
	Runtime string `json:"runtime,omitempty"`
	// API is the direct API ("messages", "responses", "chat"); empty for a runtime.
	API string `json:"api,omitempty"`
	// CodexProvider replaces the Codex gateway options as a unit. An empty object clears them.
	CodexProvider *CodexProviderOptions `json:"codex_provider,omitempty"`
	// Alias (read-only) is the launcher name it runs under.
	Alias string `json:"alias,omitempty"`
	// Model is the default model; empty: the runtime's own.
	Model *string `json:"model,omitempty"`
	// Effort is the default thinking level; empty: the model's.
	Effort *string `json:"effort,omitempty"`
	// SmallModel is Claude Code's model for background requests (ANTHROPIC_SMALL_FAST_MODEL).
	SmallModel *string `json:"small_model,omitempty"`
	// SubagentModel is the model of Claude Code's subagents (CLAUDE_CODE_SUBAGENT_MODEL); SubagentForce makes it win
	// over a subagent's own model (CLAUDE_CODE_SUBAGENT_MODEL_FORCE).
	SubagentModel *string      `json:"subagent_model,omitempty"`
	SubagentForce OptionalBool `json:"subagent_force,omitempty"`
	// OpusModel, SonnetModel, HaikuModel and FableModel are the model of each Claude Code tier
	// (ANTHROPIC_DEFAULT_*_MODEL); empty: the default model.
	OpusModel   *string `json:"opus_model,omitempty"`
	SonnetModel *string `json:"sonnet_model,omitempty"`
	HaikuModel  *string `json:"haiku_model,omitempty"`
	FableModel  *string `json:"fable_model,omitempty"`
	// CompactWindow is Claude Code's auto-compact window (CLAUDE_CODE_AUTO_COMPACT_WINDOW) and MaxContext its context
	// size (CLAUDE_CODE_MAX_CONTEXT_TOKENS), in tokens; 0: from the default model's context window.
	CompactWindow *int `json:"compact_window,omitempty"`
	MaxContext    *int `json:"max_context,omitempty"`
	// DisableOneMillionSuffix keeps model ids bare: no "[1m]" marker, for a gateway that does not route it.
	DisableOneMillionSuffix OptionalBool `json:"disable_one_million_suffix,omitempty"`
	// Args go before the caller's arguments, each starting with "-".
	Args *[]string `json:"args,omitempty"`
}

// ChannelRevision is one point of the channel ledger a rollback returns to.
type ChannelRevision struct {
	// Revision is the catalog's revision this point restores.
	Revision int64 `json:"revision"`
	// At is when the change that replaced it was made.
	At time.Time `json:"at"`
	// Action is "save", "delete", "rollback", "discover" (models refreshed) or "rotate" (a key read again).
	Action string `json:"action"`
	// Channel is the channel that change was about; empty for a rollback.
	Channel string `json:"channel,omitempty"`
	// Channels are the channels the point holds, by name.
	Channels []string `json:"channels"`
}

// ChannelCatalogView is GET /api/v1/execution/channels.
type ChannelCatalogView struct {
	// Revision is the catalog's revision; a save may name it to refuse a concurrent change.
	Revision int64 `json:"revision"`
	// Channels are the managed channels.
	Channels []ChannelConfig `json:"channels"`
	// Rollbacks are the points a rollback returns to, newest first.
	Rollbacks []ChannelRevision `json:"rollbacks"`
}

// MachineReadiness is what the hub last saw of a computer for execution: the runtimes it has, the channels it may
// use now. Known is false when the hub has never seen its launchers.
type MachineReadiness struct {
	// Machine is the computer.
	Machine string `json:"machine"`
	// Name is how people read it.
	Name string `json:"name,omitempty"`
	// Online says it is connected now.
	Online bool `json:"online"`
	// Known says the hub has seen its launchers.
	Known bool `json:"known"`
	// Runtimes are the runtimes installed there.
	Runtimes []string `json:"runtimes,omitempty"`
	// Channels are the channels it may use: its runtimes' own sign-ins and shell launchers, and the managed channels
	// whose scope takes it.
	Channels []string `json:"channels,omitempty"`
	// NotLoggedInChannels lists native channels on this computer whose local sign-in is currently missing.
	// Omitted when none are known to be signed out or on older hubs.
	NotLoggedInChannels []string `json:"not_logged_in_channels,omitempty"`
}

// CombinationLevel is how the hub judges a combination.
type CombinationLevel string

// CombinationAllowed runs silently: a native or stably bridged combination with nothing to say.
const CombinationAllowed CombinationLevel = "allowed"

// CombinationNotice runs, with a gentle note (an experimental bridge, an effort clamped, a model unverified).
const CombinationNotice CombinationLevel = "notice"

// CombinationBlocked does not run; Reasons say why in plain words and Alternatives what would.
const CombinationBlocked CombinationLevel = "blocked"

// CombinationReasonCode says what a reason is about, for clients that act on it.
type CombinationReasonCode string

// The reason codes. A blocking one makes the verdict blocked; the others are notices.
const (
	// ReasonRuntimeUnknown blocks: no runtime of that name is declared.
	ReasonRuntimeUnknown CombinationReasonCode = "runtime_unknown"
	// ReasonChannelUnknown blocks: no channel of that name.
	ReasonChannelUnknown CombinationReasonCode = "channel_unknown"
	// ReasonNoCommonProtocol blocks: the runtime and the channel share no protocol for the model.
	ReasonNoCommonProtocol CombinationReasonCode = "no_common_protocol"
	// ReasonModelNotOffered blocks: the channel lists its models and that one is not among them.
	ReasonModelNotOffered CombinationReasonCode = "model_not_offered"
	// ReasonMachineUnknown blocks: no computer of that id.
	ReasonMachineUnknown CombinationReasonCode = "machine_unknown"
	// ReasonRuntimeNotReady blocks: the computer has not got the runtime.
	ReasonRuntimeNotReady CombinationReasonCode = "runtime_not_ready"
	// ReasonChannelNotReady blocks: the computer has not got the runtime's own sign-in or shell launcher.
	ReasonChannelNotReady CombinationReasonCode = "channel_not_ready"
	// ReasonChannelNotLoggedIn blocks: the runtime is installed on the computer, but its native channel is not signed in.
	ReasonChannelNotLoggedIn CombinationReasonCode = "channel_not_logged_in"
	// ReasonChannelOutOfScope blocks: the managed channel's device scope leaves the computer out.
	ReasonChannelOutOfScope CombinationReasonCode = "channel_out_of_scope"
	// ReasonRuntimeUnmanaged blocks: no managed launcher runs the runtime, so it runs on no managed channel.
	ReasonRuntimeUnmanaged CombinationReasonCode = "runtime_unmanaged"
	// ReasonNotAssistantCapable blocks: the runtime or launcher cannot run Persona assistant chats on this computer.
	ReasonNotAssistantCapable CombinationReasonCode = "not_assistant_capable"
	// ReasonBridgedExperimental notes an experimental cross-protocol bridge.
	ReasonBridgedExperimental CombinationReasonCode = "bridged_experimental"
	// ReasonBridgeWarning notes one of the channel's own words about the edge.
	ReasonBridgeWarning CombinationReasonCode = "bridge_warning"
	// ReasonEffortClamped notes an effort the model does not take, run at the nearest one it does.
	ReasonEffortClamped CombinationReasonCode = "effort_clamped"
	// ReasonEffortIgnored notes an effort the runtime has no setting for.
	ReasonEffortIgnored CombinationReasonCode = "effort_ignored"
	// ReasonModelUnlisted notes a managed channel that lists no models, so the model could not be checked.
	ReasonModelUnlisted CombinationReasonCode = "model_unlisted"
	// ReasonMachineOffline notes a computer that is offline now.
	ReasonMachineOffline CombinationReasonCode = "machine_offline"
	// ReasonReadinessUnknown notes a computer whose launchers the hub has never seen.
	ReasonReadinessUnknown CombinationReasonCode = "readiness_unknown"
)

// Blocks reports whether a reason of code c blocks the combination.
func (c CombinationReasonCode) Blocks() bool {
	switch c {
	case ReasonRuntimeUnknown, ReasonChannelUnknown, ReasonNoCommonProtocol, ReasonModelNotOffered,
		ReasonMachineUnknown, ReasonRuntimeNotReady, ReasonChannelNotReady, ReasonChannelNotLoggedIn, ReasonChannelOutOfScope, ReasonRuntimeUnmanaged,
		ReasonNotAssistantCapable:
		return true
	}
	return false
}

// CombinationReason is one reason of a verdict, in plain words in the request's language.
type CombinationReason struct {
	// Code says what it is about.
	Code CombinationReasonCode `json:"code"`
	// Dimension is the dimension it is about: runtime, channel, model, effort or machine.
	Dimension string `json:"dimension,omitempty"`
	// Text is the reason in plain words.
	Text string `json:"text"`
}

// CombinationVerdict is the hub's judgement of one combination on one computer (or on none).
type CombinationVerdict struct {
	// Spec is the combination judged, its empty dimensions filled as the hub would run it.
	Spec ExecutionSpec `json:"spec"`
	// Level is the judgement.
	Level CombinationLevel `json:"level"`
	// Tier is the edge it runs over; empty when blocked before one was found.
	Tier EdgeTier `json:"tier,omitempty"`
	// Protocol is the protocol it runs over; empty for a native or shell channel's own.
	Protocol WireProtocol `json:"protocol,omitempty"`
	// WireModel is the model id the upstream gets.
	WireModel string `json:"wire_model,omitempty"`
	// WireEffort is the effort the runtime gets (after clamping); empty: the model's default.
	WireEffort string `json:"wire_effort,omitempty"`
	// Recommended says it belongs in the default (everyday) recommendations: not blocked and not experimental.
	Recommended bool `json:"recommended"`
	// Reasons are why it is blocked or what to know, blocking ones first.
	Reasons []CombinationReason `json:"reasons,omitempty"`
	// Alternatives are combinations that would run instead, best first (a blocked verdict's suggestions).
	Alternatives []ExecutionSpec `json:"alternatives,omitempty"`
	// SwitchLevel is, when the request named the execution it switches from (ExecutionValidateRequest.From), what
	// switching to this one takes.
	SwitchLevel SwitchLevel `json:"switch_level,omitempty"`
}

// ExecutionCatalog is GET /api/v1/execution/catalog: the three declarations the matrix is computed from, so a client
// can filter the four selectors against each other, and the launcher aliases, read-only. Verdicts come from
// POST /api/v1/execution/validate.
type ExecutionCatalog struct {
	// Runtimes are the runtime declarations.
	Runtimes []RuntimeCapability `json:"runtimes"`
	// Channels are the channel declarations.
	Channels []ChannelSupply `json:"channels"`
	// Machines are the computers' readiness.
	Machines []MachineReadiness `json:"machines"`
	// Aliases is a deprecated read-only compatibility projection for older app versions (notably Android).
	// Keep it through the rolling-upgrade window; new Web code must not depend on it.
	// These are the launchers, each as the alias of the combination it runs, by name, for the names
	// `personad launch` and older computers use. No pick or verdict is made of them.
	Aliases []LauncherAlias `json:"aliases"`
	// Verdicts are, with ?machine=, the verdict there of every (runtime, channel) pair the declarations run, once for
	// each model and effort its channel lists (once with its alias's default when it lists none). A Claude model listed
	// without levels, or the alias's own when none is listed, takes the levels the hub's built-in model catalog knows
	// for it (#19494).
	Verdicts []CombinationVerdict `json:"verdicts,omitempty"`
}

// LauncherAlias is a launcher as the alias of its runtime and channel, with its own default model and effort.
type LauncherAlias struct {
	// Launcher is the launcher's name, as older clients and `personad launch` use it.
	Launcher string `json:"launcher"`
	// Spec is what it runs.
	Spec ExecutionSpec `json:"spec"`
}

// ExecutionValidateRequest is POST /api/v1/execution/validate.
type ExecutionValidateRequest struct {
	// Spec is the combination; empty dimensions are filled as the hub would run it.
	Spec ExecutionSpec `json:"spec"`
	// Machine is the computer to judge it on; empty: on none (no readiness checks).
	Machine string `json:"machine,omitempty"`
	// Purpose narrows validation to a specific product surface when given (for example "assistant").
	Purpose string `json:"purpose,omitempty"`
	// From is the execution a conversation runs now; given, the verdict says what switching from it takes.
	From *ExecutionSpec `json:"from,omitempty"`
}

// LastGoodSpec is a conversation's last known good execution: the four dimensions its last turn that ended without an
// error ran on.
type LastGoodSpec struct {
	// Spec is the four dimensions.
	Spec ExecutionSpec `json:"spec"`
	// Machine is the computer it ran on.
	Machine string `json:"machine"`
	// At is when that turn ended.
	At time.Time `json:"at"`
}

// ExecTurn is the execution a conversation's turn runs on, as the hub sends it to a computer (assistant.send's and
// assistant.warm's "exec"): the four dimensions, with the model canonical, and what the runtime gets for them. A
// computer that does not know it reads the launcher, model and effort beside it, which the hub sets to the alias and
// the wire values (docs/protocol/rolling-upgrade-compatibility.md).
type ExecTurn struct {
	// Spec is the four dimensions; its model is the canonical one, never the upstream's id.
	Spec ExecutionSpec `json:"spec"`
	// WireModel is the model id the runtime passes upstream (a suffixed effort folded in).
	WireModel string `json:"wire_model,omitempty"`
	// WireEffort is the effort the runtime gets; empty when the effort is in WireModel or the model's default.
	WireEffort string `json:"wire_effort,omitempty"`
}

// SwitchLevel is what switching a conversation from one execution to another takes (docs/assistant/execution-spec.md
// "Switch levels"): the hub decides it, clients only show it.
type SwitchLevel string

// SwitchLive: the running process takes the new model or effort; nothing restarts, nothing is summarized.
const SwitchLive SwitchLevel = "live"

// SwitchResume: the process restarts on the same session (another channel of the same runtime, or a change the runtime
// does not switch live); nothing is summarized and no segment is made.
const SwitchResume SwitchLevel = "resume"

// SwitchHandoff: another computer or runtime: a summary goes to a new segment.
const SwitchHandoff SwitchLevel = "handoff"

// HandoffSummarySource identifies where a logical-segment switch obtained its handoff summary.
type HandoffSummarySource string

const (
	// HandoffSummaryRuntime: read directly from the active source engine's own compaction checkpoint.
	HandoffSummaryRuntime HandoffSummarySource = "runtime"
	// HandoffSummaryPersisted: read from the active segment's persisted source compaction summary.
	HandoffSummaryPersisted HandoffSummarySource = "persisted"
	// HandoffSummaryModel: freshly synthesized by the fallback knowledge-processing model.
	HandoffSummaryModel HandoffSummarySource = "model"
	// HandoffSummaryPrevious: kept an earlier segment's summary after fallback synthesis did not produce one.
	HandoffSummaryPrevious HandoffSummarySource = "previous"
	// HandoffSummaryNone: no handoff summary was available or synthesized.
	HandoffSummaryNone HandoffSummarySource = "none"
)
