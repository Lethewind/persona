package agentexec

import (
	"maps"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// DescriptorVersion is the driver descriptor schema version. The descriptor is
// additive: within the same major version only new optional fields may be
// added, and unknown fields are ignored by every reader.
const DescriptorVersion = 1

// FamilyTraex is the TRAE CLI family. It is a Codex-compatible CLI with its own
// home and transcript store; its historical agent string is "traex".
const FamilyTraex Family = "traex"

// Preferred driver protocols. AdapterKey.Protocol is the driver mechanism, not
// the API wire protocol (the latter lives in RuntimeProfile.WireProtocols).
const (
	// ProtocolCLI is the one-shot/terminal CLI mechanism. It has the same value
	// as ProtocolHeadlessCLI used by the model.run registry.
	ProtocolCLI Protocol = "cli"
	// ProtocolAppServer is a long-lived app-server protocol (Codex).
	ProtocolAppServer Protocol = "app-server"
	// ProtocolACP is the Agent Client Protocol (Antigravity).
	ProtocolACP Protocol = "acp"
)

// DriverDescriptor is the single read-only fact source for one driver family.
// It is registered at assembly time for built-ins and negotiated at runtime
// hello for out-of-process plugins. A descriptor describes presentation and
// capability hints only: it never grants execution authority, which the node
// still decides per connection, ownership and policy.
//
// The shape is additive and all cross-boundary values are strongly typed; there
// is no untyped payload map.
type DriverDescriptor struct {
	// Version is DescriptorVersion.
	Version int `json:"version"`

	Identity     Identity             `json:"identity"`
	Presentation Presentation         `json:"presentation"`
	Vocabulary   Vocabulary           `json:"vocabulary"`
	Uses         Uses                 `json:"uses"`
	Dispatch     DispatchCapabilities `json:"dispatch,omitempty"`
	Runtime      RuntimeProfile       `json:"runtime,omitempty"`
	Behaviors    SessionBehaviors     `json:"behaviors,omitempty"`

	// Takeover is the unified takeover affordance (w7-f5): one strongly typed
	// kind per driver instead of the client-specific Claude/Codex branches.
	Takeover TakeoverCapability `json:"takeover"`

	OriginAttestation OriginPolicy `json:"origin_attestation"`
	GuestIsolation    bool         `json:"guest_isolation,omitempty"`

	// Package mirrors the runtime hello package reference; nil for a built-in CLI.
	Package *PackageRef `json:"package,omitempty"`
}

// Identity is the stable registration identity of a descriptor.
type Identity struct {
	// Family is the canonical product/CLI family (see AdapterKey.Family).
	Family Family `json:"family"`
	// Protocol is the preferred/native driver mechanism.
	Protocol Protocol `json:"protocol,omitempty"`
	// ExtID is set for extension-provided drivers; empty for built-ins. External
	// families are namespaced "<extension-id>/<driver>".
	ExtID ExtensionID `json:"ext_id,omitempty"`
	// RuntimeID is the runtime.sock id when the descriptor is bridged from a peer.
	RuntimeID RuntimeID `json:"runtime_id,omitempty"`
}

// ExtensionID names the extension that contributes an external driver.
type ExtensionID string

// RuntimeID identifies a connected runtime peer for a bridged descriptor.
type RuntimeID string

// IconKind selects how an IconRef resolves.
type IconKind string

const (
	// IconKindBuiltin is one of the core brand keys clients already ship.
	IconKindBuiltin IconKind = "builtin"
	// IconKindExtension is an extension-contributed asset path.
	IconKindExtension IconKind = "extension"
	// IconKindURL is a signed asset URL only.
	IconKindURL IconKind = "url"
)

// IconRef points at a driver mark: a built-in key, an extension asset or a
// signed URL. Plugins never supply an executable or an arbitrary URL.
type IconRef struct {
	Kind IconKind `json:"kind"`
	Key  string   `json:"key,omitempty"`
	Path string   `json:"path,omitempty"`
}

// Brand carries optional color/wordmark tokens. Clients theme with their own
// tokens; empty values fall back to the built-in brand table.
type Brand struct {
	Accent string `json:"accent,omitempty"`
	Glyph  string `json:"glyph,omitempty"`
}

// Presentation is what clients render. Empty values fall back to the built-in
// brand table and then to a generic letter mark.
type Presentation struct {
	// DisplayName is the server-owned brand name, e.g. "Claude Code".
	DisplayName string `json:"display_name"`
	// Aliases are alternate command/product spellings that identify this family.
	// Resolution folds case and separators; aliases never rewrite session ids.
	Aliases []string `json:"aliases,omitempty"`
	Icon    IconRef  `json:"icon"`
	Brand   Brand    `json:"brand,omitempty"`
	// SearchTerms are extra words a picker/search may match.
	SearchTerms []string `json:"search_terms,omitempty"`
}

// PermissionMode is one Persona permission id the descriptor vocabulary can
// name. The set is closed: every id the core understands is a constant here,
// and ParsePermissionMode maps a value this build does not know (for example
// one sent by a newer peer) to PermissionModeUnknown rather than to a real
// mode. The wire boundary owns JSON decoding; the contract uses these typed
// values so a mode cannot be passed where another string is expected.
type PermissionMode string

const (
	// PermissionModeUnknown is the explicit zero/unknown case. It is never a
	// valid mode and must not be offered to a client or sent to a driver.
	PermissionModeUnknown PermissionMode = ""
	PermissionModeDefault PermissionMode = proto.ModeDefault
	PermissionModeAccept  PermissionMode = "acceptEdits"
	PermissionModePlan    PermissionMode = proto.ModePlan
	PermissionModeAuto    PermissionMode = "auto"
	PermissionModeBypass  PermissionMode = proto.ModeBypass
)

// ParsePermissionMode returns the canonical mode for id, or
// PermissionModeUnknown when id is not one of the closed set.
func ParsePermissionMode(id string) PermissionMode {
	switch PermissionMode(id) {
	case PermissionModeDefault, PermissionModeAccept, PermissionModePlan,
		PermissionModeAuto, PermissionModeBypass:
		return PermissionMode(id)
	default:
		return PermissionModeUnknown
	}
}

// EffortLevel is one reasoning-effort id across the driver vocabularies
// (Claude's five plus Codex's minimal/ultra). It is a closed set with the same
// unknown-case contract as PermissionMode.
type EffortLevel string

const (
	EffortLevelUnknown EffortLevel = ""
	EffortLevelMinimal EffortLevel = "minimal"
	EffortLevelLow     EffortLevel = "low"
	EffortLevelMedium  EffortLevel = "medium"
	EffortLevelHigh    EffortLevel = "high"
	EffortLevelXHigh   EffortLevel = "xhigh"
	EffortLevelMax     EffortLevel = "max"
	EffortLevelUltra   EffortLevel = "ultra"
)

// ParseEffortLevel returns the canonical effort for id, or EffortLevelUnknown
// when id is outside the closed set.
func ParseEffortLevel(id string) EffortLevel {
	switch EffortLevel(id) {
	case EffortLevelMinimal, EffortLevelLow, EffortLevelMedium, EffortLevelHigh,
		EffortLevelXHigh, EffortLevelMax, EffortLevelUltra:
		return EffortLevel(id)
	default:
		return EffortLevelUnknown
	}
}

// Vocabulary is the per-driver mode and effort word set. Empty lists mean the
// platform default for the dimension, unless an explicit refusal flag says the
// driver takes none. Every list is an explicit, effective set: the inbox list
// already applies the universal inbox.agent plan prohibition.
type Vocabulary struct {
	// PermissionModes are the Persona permission ids a normal session start
	// accepts, in Persona order (default/acceptEdits/plan/auto/bypassPermissions).
	// An empty list with RefusesStartPermissionModes is true means the start takes
	// no permission mode at all (traex's terminal launcher).
	PermissionModes []PermissionMode `json:"permission_modes,omitempty"`
	// RefusesStartPermissionModes reports that naming a permission mode at start
	// is refused for this driver (dispatchcap refuseMode).
	RefusesStartPermissionModes bool `json:"refuses_start_permission_modes,omitempty"`
	// ChatPermissionModes are the Persona ids the app-server/chat surface accepts
	// when it differs from the start list (traex's chat modes).
	ChatPermissionModes []PermissionMode `json:"chat_permission_modes,omitempty"`
	// InboxPermissionModes are the exact effective permission ids the
	// inbox.agent purpose accepts for this driver, value-for-value the result of
	// dispatchcap.PermissionModeSupportedForPurpose(PurposeAgent, family, 0, mode)
	// over proto.PermissionModes. It is always explicit (never "empty means the
	// start list"): the core rejects plan for every agent under inbox.agent, and
	// agy additionally masks out auto.
	InboxPermissionModes []PermissionMode `json:"inbox_permission_modes,omitempty"`

	// EffortLevels are the effort ids this driver takes, weakest first.
	EffortLevels []EffortLevel `json:"effort_levels,omitempty"`
	// DefaultEffort is the driver's own default; the unknown/empty value lets the
	// CLI decide.
	DefaultEffort EffortLevel `json:"default_effort,omitempty"`
	// AllowAutoEffort reports whether the "auto" selection is valid for model.run
	// (Codex and the Claude default branch accept it; agy and traex do not).
	AllowAutoEffort bool `json:"allow_auto_effort,omitempty"`

	// ModeMapping maps canonical Persona ids to the driver's native argv/value.
	ModeMapping ModeMapping `json:"mode_mapping,omitempty"`
}

// ModeMapping maps Persona canonical mode/effort ids to native driver values.
// The server performs the mapping; clients send only canonical ids. Map keys
// are the closed vocabulary types so an unknown canonical id cannot be hidden
// behind a bare string key.
type ModeMapping struct {
	Permission map[PermissionMode]string `json:"permission,omitempty"`
	Effort     map[EffortLevel]string    `json:"effort,omitempty"`
}

// Uses is the affordance matrix: which entry points this driver serves.
type Uses struct {
	InteractiveSession bool `json:"interactive_session"`
	HostedAssistant    bool `json:"hosted_assistant"`
	ModelInvocation    bool `json:"model_invocation"`
	ModelDiscovery     bool `json:"model_discovery"`
	HealthProbe        bool `json:"health_probe"`
	TerminalPane       bool `json:"terminal_pane"`
	ResumeSession      bool `json:"resume_session"`
}

// DispatchCapabilities is the inbox/review/headless matrix today held by
// dispatchcap.launcherProfile. It is carried here so the descriptor is the
// single read-only fact source; the dispatchcap accessors stay the reference
// implementation until W7-1f projects them from descriptors.
type DispatchCapabilities struct {
	NativeInbox           bool `json:"native_inbox,omitempty"`
	NativeReview          bool `json:"native_review,omitempty"`
	Companion             bool `json:"companion,omitempty"`
	Headless              bool `json:"headless,omitempty"`
	NeedsAssistantBackend bool `json:"needs_assistant_backend,omitempty"`
	ChatModes             bool `json:"chat_modes,omitempty"`
}

// RuntimeProfile is the execution-spec declaration projected from
// proto.RuntimeCapability: the API wire protocols, effort transport, live
// switch dimensions, cross-channel resume and model families.
type RuntimeProfile struct {
	WireProtocols       []proto.WireProtocol `json:"wire_protocols,omitempty"`
	EffortVia           proto.EffortVia      `json:"effort_via,omitempty"`
	LiveSwitch          []string             `json:"live_switch,omitempty"`
	ResumeAcrossChannel bool                 `json:"resume_across_channel,omitempty"`
	ModelFamilies       []string             `json:"model_families,omitempty"`
	Managed             bool                 `json:"managed,omitempty"`
}

// TranscriptKind identifies a driver's transcript store.
type TranscriptKind string

const (
	TranscriptClaudeJSONL  TranscriptKind = "claude-jsonl"
	TranscriptCodexRollout TranscriptKind = "codex-rollout"
	TranscriptCodexSQLite  TranscriptKind = "codex-sqlite"
	TranscriptAgyJSON      TranscriptKind = "agy-json"
	TranscriptRuntimeItems TranscriptKind = "runtime-items"
	TranscriptNone         TranscriptKind = "none"
)

// SessionBehaviors are the session behaviors clients render. The W7-1a built-in
// table fills the facts already pinned by the reference tables; the remaining
// UI/terminal behaviors are completed by later slices as their switches move.
type SessionBehaviors struct {
	// FirstMessageDirectStart is prompt_optional: the driver can start with no
	// first prompt.
	FirstMessageDirectStart bool             `json:"first_message_direct_start,omitempty"`
	Rewind                  bool             `json:"rewind,omitempty"`
	Fork                    bool             `json:"fork,omitempty"`
	RunHere                 bool             `json:"run_here,omitempty"`
	TerminalClaim           bool             `json:"terminal_claim,omitempty"`
	TranscriptKinds         []TranscriptKind `json:"transcript_kinds,omitempty"`
	History                 bool             `json:"history,omitempty"`
	Checkpoint              bool             `json:"checkpoint,omitempty"`
	Assistant               bool             `json:"assistant,omitempty"`
	ModelRun                bool             `json:"model_run,omitempty"`
	ModelCatalog            bool             `json:"model_catalog,omitempty"`
	UsageReader             bool             `json:"usage_reader,omitempty"`
	HookInstall             bool             `json:"hook_install,omitempty"`
}

// TakeoverKind is the unified takeover mechanism a driver supports. It closes
// the cross-client gap where Harmony generalized a Claude takeover while
// Apple/Android only modeled Codex takeover (w7-f5).
type TakeoverKind string

const (
	// TakeoverClaude is the signed-in-device Claude takeover route
	// (session.claude.takeover.prepare/commit).
	TakeoverClaude TakeoverKind = "claude"
	// TakeoverCodex is the Codex app-server/thread takeover route
	// (session.codex.takeover.prepare/commit).
	TakeoverCodex TakeoverKind = "codex"
	// TakeoverDriver is a generic driver-defined takeover for extensions.
	TakeoverDriver TakeoverKind = "driver"
)

// TakeoverCapability is the strongly typed, driver-level takeover affordance.
// Per-session eligibility (running/can_resume/reason) stays on the session
// capabilities; this only declares the mechanism the driver has.
type TakeoverCapability struct {
	Supported bool         `json:"supported"`
	Kind      TakeoverKind `json:"kind,omitempty"`
}

// OriginAttestationKind names how a driver attests its origin/policy.
type OriginAttestationKind string

const (
	AttestationNone              OriginAttestationKind = "none"
	AttestationPIDLineage        OriginAttestationKind = "pid-lineage"
	AttestationVerifiedCompanion OriginAttestationKind = "verified-companion"
	AttestationSandboxRelay      OriginAttestationKind = "sandbox-relay"
)

// OriginPolicy is the security/policy attestation for a driver. It is never
// self-asserted as authority: the node verifies the attestation at runtime.
type OriginPolicy struct {
	// InboxPolicy enforces origin:inbox attestation/isolation
	// (proto.Launcher.InboxPolicy).
	InboxPolicy bool `json:"inbox_policy"`
	// Attestation is the verification mechanism, or AttestationNone.
	Attestation OriginAttestationKind `json:"attestation,omitempty"`
}

// PackageKind selects a PackageRef source.
type PackageKind string

const (
	PackageBuiltin   PackageKind = "builtin"
	PackageExtension PackageKind = "extension"
)

// PackageRef mirrors the runtime hello package identity for update/install.
type PackageRef struct {
	Kind    PackageKind `json:"kind,omitempty"`
	Name    string      `json:"name,omitempty"`
	Version string      `json:"version,omitempty"`
	Path    string      `json:"path,omitempty"`
}

// Clone returns a deep copy of d. Every slice and map the descriptor owns is
// duplicated, and the optional Package pointer is copied, so mutating the
// returned descriptor's nested fields cannot reach the source, a package
// global or the registry's stored copy. Scalar and value-struct fields are
// copied by value.
func (d DriverDescriptor) Clone() DriverDescriptor {
	c := d

	c.Presentation.Aliases = slices.Clone(d.Presentation.Aliases)
	c.Presentation.SearchTerms = slices.Clone(d.Presentation.SearchTerms)

	c.Vocabulary.PermissionModes = slices.Clone(d.Vocabulary.PermissionModes)
	c.Vocabulary.ChatPermissionModes = slices.Clone(d.Vocabulary.ChatPermissionModes)
	c.Vocabulary.InboxPermissionModes = slices.Clone(d.Vocabulary.InboxPermissionModes)
	c.Vocabulary.EffortLevels = slices.Clone(d.Vocabulary.EffortLevels)
	if d.Vocabulary.ModeMapping.Permission != nil {
		c.Vocabulary.ModeMapping.Permission = maps.Clone(d.Vocabulary.ModeMapping.Permission)
	}
	if d.Vocabulary.ModeMapping.Effort != nil {
		c.Vocabulary.ModeMapping.Effort = maps.Clone(d.Vocabulary.ModeMapping.Effort)
	}

	c.Runtime.WireProtocols = slices.Clone(d.Runtime.WireProtocols)
	c.Runtime.LiveSwitch = slices.Clone(d.Runtime.LiveSwitch)
	c.Runtime.ModelFamilies = slices.Clone(d.Runtime.ModelFamilies)

	c.Behaviors.TranscriptKinds = slices.Clone(d.Behaviors.TranscriptKinds)

	if d.Package != nil {
		pkg := *d.Package
		c.Package = &pkg
	}
	return c
}

// normalizeFamilyID folds case and the separators clients and CLIs vary on
// ("trae-cli", "trae_cli", "TraeCLI", "trae cli" all become "traecli"). It is
// used for identification only; session ids and historical agent strings are
// never rewritten.
func normalizeFamilyID(id string) string {
	id = strings.ToLower(strings.TrimSpace(id))
	var b strings.Builder
	b.Grow(len(id))
	for _, r := range id {
		switch r {
		case '_', '-', '.', ' ':
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// DescriptorByFamily resolves a canonical family id or any of its aliases to
// the registered descriptor. The match is normalization-based but the returned
// descriptor keeps its canonical Family. A miss returns the zero descriptor
// and false; callers render an unknown family as a generic driver instead of
// failing.
func DescriptorByFamily(table *Table[DriverDescriptor], family string) (DriverDescriptor, bool) {
	if table == nil || strings.TrimSpace(family) == "" {
		return DriverDescriptor{}, false
	}
	want := normalizeFamilyID(family)
	// Scan in the table's deterministic key order. Lookup takes the table
	// lock and returns a deep copy, so the dynamic table is safe to read while
	// another connection registers or revokes.
	for _, key := range table.Keys() {
		d, ok := table.Lookup(key)
		if !ok {
			continue
		}
		if normalizeFamilyID(string(d.Identity.Family)) == want {
			return d, true
		}
		if slices.ContainsFunc(d.Presentation.Aliases, func(alias string) bool {
			return normalizeFamilyID(alias) == want
		}) {
			return d, true
		}
	}
	return DriverDescriptor{}, false
}

// DescriptorByFamily resolves a family/alias from the registry's descriptor
// table. A nil registry or unknown family returns false rather than an error.
func (r *Registry) DescriptorByFamily(family string) (DriverDescriptor, bool) {
	if r == nil {
		return DriverDescriptor{}, false
	}
	return DescriptorByFamily(&r.Descriptors, family)
}
