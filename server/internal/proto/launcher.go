package proto

import (
	"cmp"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
)

type AgyProfileID string

const AgyProfileSource = "agy-profile"

// AgyProfileIDPattern is the registry's syntax before excluding reserved accounts.
const AgyProfileIDPattern = `^[a-z0-9][a-z0-9_-]{0,31}$`

var agyProfileID = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(AgyProfileIDPattern) })

func ValidAgyProfileID(id string) bool {
	return id != "default" && id != "native" && agyProfileID().MatchString(id)
}

// ValidAgyProfileLauncher checks syntax only. IsAgyProfile verifies the node's account metadata.
func ValidAgyProfileLauncher(name string) bool {
	id, ok := strings.CutPrefix(name, "agy@")
	return ok && ValidAgyProfileID(id)
}

func IsAgyAccountLauncher(name string) bool {
	return name == "agy" || strings.HasPrefix(name, "agy@")
}

func AgyProfileUsageSource(id AgyProfileID) string {
	return AgyProfileSource + ":" + string(id)
}

func AgyAccountScope(launcher, fallback string) string {
	if id, ok := strings.CutPrefix(launcher, "agy@"); ok && id != "" {
		return AgyProfileUsageSource(AgyProfileID(id))
	}
	return fallback
}

func (l Launcher) IsAgyProfile() bool {
	return l.Source == AgyProfileSource && l.Agent == "agy" && l.BaseURL == "" && ValidAgyProfileID(string(l.ProfileID)) &&
		l.Name == "agy@"+string(l.ProfileID) && l.QuotaScope == AgyProfileUsageSource(l.ProfileID)
}

func ActiveAgySession(s *Session) bool {
	return IsAgyAccountLauncher(s.Launcher) && (s.Starting || s.Status == StatusWorking) && !s.IsDeleted()
}

type Launcher struct {
	Name string `json:"name"`
	// QuotaScope is the opaque execution account instance advertised by the node.
	QuotaScope     string       `json:"quota_scope,omitempty"`
	ProfileID      AgyProfileID `json:"profile_id,omitempty"`
	IsolationMode  string       `json:"isolation_mode,omitempty"`
	ActiveSessions int          `json:"active_sessions,omitempty"`
	BaseURL        string       `json:"base_url"`
	Model          string       `json:"model"`
	// Source: "zshrc" (a function in the machine's ~/.zshrc), "path" (a wrapper script on its PATH, node/pathlaunchers.go), "persona" (managed in Settings › Models, the manager's assistant/models/models_launchers.go) "claude_desktop" (claude-desktop, a new session in Claude's desktop app, node/claudedesktop_new.go) or "codex_app" (codex-app, a new chat in the Codex App, node/codexapp_new.go). Empty
	// from an older node: zshrc.
	Source string `json:"source,omitempty"`
	// Path is where a launcher of source "path" is, from "~" under the home directory: the wrapper script the shell
	// runs for its name, which a hand-off card names (docs/extensions/secret-providers.md "The hand-off to one Agent
	// run"). Older nodes leave it out.
	Path string `json:"path,omitempty"`
	// ShellKind is what a launcher of source "zshrc" is in the login shell: a function or an alias. Older nodes leave it
	// out.
	ShellKind LauncherShellKind `json:"shell_kind,omitempty"`
	// RuntimeFallback is node-local discovery provenance: an ordinary CLI command yields to a connected runtime
	// offering the same launcher. Explicit shell definitions never do. This flag is not part of the wire protocol.
	RuntimeFallback bool `json:"-"`
	// ConfigDir is the launcher's literal CLAUDE_CONFIG_DIR (when known), kept node-local for matching terminal
	// sessions whose ANTHROPIC_BASE_URL is empty or ambiguous. Not part of the wire protocol.
	ConfigDir string `json:"-"`
	// Agent is what it starts when not Claude Code: "codex" (plain codex, or an alias running it; docs/integrations/codex.md
	// "Starting from the phone").
	Agent string `json:"agent,omitempty"`
	// PromptOptional: a Codex launcher this node starts with no first message too (docs/integrations/codex.md
	// "Starting without a first message"). Older nodes leave it out: their Codex starts need the first message.
	PromptOptional bool `json:"prompt_optional,omitempty"`
	// ReadonlyUnsupported reports a Codex launcher whose arguments conflict with a read-only start.
	ReadonlyUnsupported bool `json:"readonly_unsupported,omitempty"`
	// EnforceReadonly reports that starting this local runtime launcher with readonly runs inside an enforced sandbox + runtime gate.
	EnforceReadonly bool `json:"enforce_readonly,omitempty"`
	// RunHere: a Codex launcher this node starts in a shell pane the user picked (Run Agent Here) and never closes or
	// queues that pane for cleanup when the start fails (#5504; docs/integrations/terminal.md, section 21). Older
	// nodes leave it out: Run Agent Here offers them Claude Code only.
	RunHere bool `json:"run_here,omitempty"`
	// PermissionModes are the permission modes a start on a runtime's launcher takes when its agent is not Claude Code
	// (whose five the apps know), Persona's ids (#8261): default, the agent's own approval, which the apps send as no
	// mode, and bypassPermissions where it has an Allow all (Paseo's Auto Accept and Codex's full-access). A list
	// tells the apps the start takes what the runtime says: the modes listed (a choice only with two or more) and the
	// efforts its models list. Older nodes and runtimes leave it out; the apps then keep their own rule.
	PermissionModes PermissionModeSet `json:"permission_modes,omitempty"`
	// Assistant: a runtime's launcher that may run the Persona assistant (docs/integrations/runtimes.md "Assistant"), whatever its agent.
	Assistant bool `json:"assistant,omitempty"`
	// SupervisionPolicy is an explicitly verified runtime instruction channel, independent of Assistant.
	SupervisionPolicy bool `json:"supervision_policy,omitempty"`
	// External is a sanitized, machine-local adapter advertisement. It grants no execution authority.
	External *ExternalLauncher `json:"external,omitempty"`
	// AssistantFor: on an Assistant launcher, the Agent launcher of this computer it runs the assistant for, as the
	// runtime declares it (the person who set it up says it is the same agent and account): integrations/grok's
	// grok-chat for the Paseo provider grok, which only starts Agents. The main chat's picker points that one at it
	// (docs/integrations/runtimes.md "Assistant"); nothing is ever run on one in place of the other. Older runtimes
	// leave it out. A string, so Launcher stays comparable.
	AssistantFor string `json:"assistant_for,omitempty"`
	// AutoAccept: a runtime's launcher whose agents ask for approval unless a switch is on, which a start in
	// bypassPermissions turns on (Paseo's Auto Accept: its ACP providers such as Grok, and OpenCode;
	// docs/integrations/paseo.md). The Agents Persona itself starts on it run with the switch on, as Claude Code's run in
	// bypassPermissions (#8141). Older nodes and runtimes leave it out.
	AutoAccept bool `json:"auto_accept,omitempty"`
	// DisplayName is what the apps call it: a Persona-managed provider's own name (the manager sets it,
	// launcher_auto_name), or a runtime's name for a provider it runs (Paseo's label, "Grok"; #8261). Empty: Name.
	DisplayName string `json:"display_name,omitempty"`
	// Pi: a Persona-managed provider pi can use on this computer too (ManagedLauncher.PiAPI, docs/integrations/pi.md
	// "Persona's model providers").
	Pi bool `json:"pi,omitempty"`
	// BuiltinCompanion: this runtime launcher is backed by the node's own built-in Antigravity companion (wrapping the
	// local `agy` CLI), not an external runtime. Set only by the node when the verified built-in companion registers.
	BuiltinCompanion bool `json:"builtin_companion,omitempty"`
	// ModelRun: an API purpose's model.run may run on this runtime launcher. Set only by the node: for the built-in
	// Antigravity companion's launcher, for an external Antigravity companion on the node's own local agy sign-in
	// (#28936), or for a connected dynamic driver whose live descriptor declares model invocation and model-run
	// behavior and whose ModelInvoker is registered at the same adapter key. Older nodes leave it out:
	// BuiltinCompanion alone then says it.
	ModelRun bool `json:"model_run,omitempty"`
	// RemoteAgent: an Antigravity CLI launcher whose conversations run on remote agents (`agy --remote-agent`): the
	// node's built-in agy-remote-cli row, or a wrapper or alias that passes the flag (docs/integrations/launchers.md
	// "Work agents: pi, the Cursor CLI, the Antigravity CLI"). It starts only in a terminal pane: never on a companion,
	// and the node runs no model request or usage probe through it (its check asks for its models instead). Not the companion's remote instance (agy-remote).
	// Older nodes leave it out.
	RemoteAgent bool `json:"remote_agent,omitempty"`
	// InboxPolicy: this verified built-in companion enforces Persona's Inbox origin attestation and isolation policy
	// on origin:inbox. Set only by the node when all built-in companion and local environment requirements hold.
	InboxPolicy bool `json:"inbox_policy,omitempty"`
	// GuestIsolation: this verified runtime enforces Persona's Guest isolation attestation and policy contract
	// (stripped built-in tools, isolated owner setup, strict MCP allowlist, and deterministic teardown) for guest
	// conversations such as meeting.room (#20011). Set only by the node when attestation requirements hold.
	GuestIsolation bool `json:"guest_isolation,omitempty"`
	// Driver is the optional driver capability descriptor for this launcher's family (brand, aliases, modes,
	// efforts, affordances and takeover). It is an additive, read-only hint: an older node omits it and an older
	// client ignores it; a newer client falls back to its built-in brand table and generic rendering for an
	// unknown family. It grants no execution authority.
	Driver *DriverDescriptorWire `json:"driver,omitempty"`
}

// LauncherShellKind is what defines a launcher in the login shell's startup files.
type LauncherShellKind string

// The launchers a login shell defines.
const (
	LauncherShellFunction LauncherShellKind = "function"
	LauncherShellAlias    LauncherShellKind = "alias"
)

// SourceCodexApp is Launcher.Source for the Codex desktop app launcher ("codex-app").
const SourceCodexApp = "codex_app"

// StartInstead is what a new session's start asked for and does not run with, as an engine runtime that runs only its
// own launchers answers session.start (caps.same_kind, Paseo; docs/integrations/paseo.md "A launcher Paseo does not
// have"): the launcher it has no usable provider of (one of the same kind of agent runs instead: the session's
// launcher), the model that one does not offer (it runs its own default), the effort the model does not offer (the
// session's effort is the one it runs at; none: the model's default). Each empty field ran as asked. The node passes it
// on with the session (session.start's instead); the hub and the manager say it where the start was asked for.
type StartInstead struct {
	Launcher string `json:"launcher,omitempty"`
	Model    string `json:"model,omitempty"`
	Effort   string `json:"effort,omitempty"`
}

// CodeLauncherKindMissing: such an engine has no usable provider of the kind of agent a start's launcher starts, so
// nothing was started and no other kind of agent runs in its place (#8140).
const CodeLauncherKindMissing = "launcher_kind_missing"

// LauncherDetail is what a ~/.zshrc launcher really sets (the node runs it with the agent stubbed out,
// node/launcherprobe.go): every field the page shows; secrets are never in it.
type LauncherDetail struct {
	Agent         string          `json:"agent"` // claude, codex, traex
	BaseURL       string          `json:"base_url,omitempty"`
	Auth          string          `json:"auth,omitempty"` // which variable carries the key (its value is not here)
	Models        []LauncherModel `json:"models,omitempty"`
	ContextWindow int             `json:"context_window,omitempty"`
	CompactWindow int             `json:"compact_window,omitempty"` // when it differs from the window
	Effort        string          `json:"effort,omitempty"`
	TimeoutMS     int             `json:"timeout_ms,omitempty"`
	Args          []string        `json:"args,omitempty"`
	Env           []LauncherEnv   `json:"env,omitempty"` // the other settings, secrets as •••
	Error         string          `json:"error,omitempty"`
}

// LauncherCheck is one "Test" run: a real one-word request through the launcher.
type LauncherCheck struct {
	QuotaRefreshed bool   `json:"quota_refreshed,omitempty"` // explicit native quota read completed; absent on older runtimes
	QuotaScope     string `json:"quota_scope,omitempty"`
	OK             bool   `json:"ok"`
	// NotLoggedIn reports that a native sign-in channel has no local login credentials (zero-request local probe).
	NotLoggedIn bool   `json:"not_logged_in,omitempty"`
	Agent       string `json:"agent,omitempty"`
	Model       string `json:"model,omitempty"` // which model answered
	Answer      string `json:"answer,omitempty"`
	Millis      int    `json:"millis"`
	Error       string `json:"error,omitempty"`
	// AssistantTurn: the check ran as the assistant runs a turn of conversation (launchers.check assistant_turn, a node
	// with launcher_check_assistant_turn, Claude Code launchers only); absent, it was the plain check.
	AssistantTurn bool `json:"assistant_turn,omitempty"`
}

// FailOnCLIError turns a passing check whose whole answer is the CLI's error line (CLIErrorKind: a used-up quota, a
// signed-out account, the service's own error) into the failure it is: the line becomes Error, and nothing answered
// (#18444). The test used to say such a launcher works while every request on it failed.
func (c *LauncherCheck) FailOnCLIError() {
	if !c.OK {
		return
	}
	if kind, _ := CLIErrorKind(c.Answer); kind != "" {
		c.OK, c.Error, c.Answer = false, strings.TrimSpace(c.Answer), ""
	}
}

// ClaudeAuthStatus is what a node's claude.auth_status found: `claude auth status --json` run as the launcher runs
// claude (docs/assistant/onboarding.md 4.3). It spends no tokens. Only these fields leave the machine: never the account's
// email or organization, never a key (KeySource names where a key came from, e.g. ANTHROPIC_API_KEY).
type ClaudeAuthStatus struct {
	State       string `json:"state"`                  // ClaudeLoggedIn, ClaudeNotLoggedIn or ClaudeAuthUnknown
	AuthMethod  string `json:"auth_method,omitempty"`  // Claude Code's authMethod: claude.ai, api_key, api_key_helper, oauth_token, third_party, none
	APIProvider string `json:"api_provider,omitempty"` // firstParty, bedrock, vertex…
	KeySource   string `json:"key_source,omitempty"`
	Version     string `json:"version,omitempty"` // Claude Code's, when known
	Reason      string `json:"reason,omitempty"`  // why it is unknown: ClaudeAuthOld, ClaudeAuthNotClaude, ClaudeAuthUnreadable, ClaudeAuthTimeout
}

// ClaudeAuthStatus states and the reasons for an unknown one.
const (
	ClaudeLoggedIn    = "logged_in"
	ClaudeNotLoggedIn = "not_logged_in"
	ClaudeAuthUnknown = "unknown"

	ClaudeAuthOld        = "old_claude" // a Claude Code before `claude auth` (2.1.41)
	ClaudeAuthNotClaude  = "not_claude" // the launcher runs Codex or a runtime
	ClaudeAuthUnreadable = "unreadable" // no status in what it printed (claude not found, a launcher that drops the arguments)
	ClaudeAuthTimeout    = "timeout"
)

// LauncherRepair is what a node did for launchers.repair (docs/server/launcher-health.md): one of its fixed repairs.
type LauncherRepair struct {
	OK          bool   `json:"ok"`
	Unsupported bool   `json:"unsupported,omitempty"` // this repair does not apply to the launcher's agent
	Output      string `json:"output,omitempty"`      // the command's last lines, secrets as •••
}

type LauncherModel struct {
	Role  string `json:"role"` // main model, Opus, small model, subagent… (in Chinese)
	Env   string `json:"env"`
	Model string `json:"model"`
}

// LocalCLIDefault summarizes the local CLI configuration default (for unmanaged launchers) without exposing absolute $HOME paths.
type LocalCLIDefault struct {
	Model          string              `json:"model,omitempty"`
	ModelName      string              `json:"model_name,omitempty"`
	Effort         string              `json:"effort,omitempty"`
	OriginFile     string              `json:"origin_file,omitempty"`     // display-safe tilde path e.g. "~/.codex/config.toml"
	SettingsTarget string              `json:"settings_target,omitempty"` // "codex" | "claude" | "agy" | "omp"
	Warning        string              `json:"warning,omitempty"`
	IgnoredModel   string              `json:"ignored_model,omitempty"`
	SuggestedModel string              `json:"suggested_model,omitempty"`
	Orchestrator   *OrchestratorConfig `json:"orchestrator,omitempty"`
}

// EffortRuleMode declares how clients determine selectable thinking efforts for models in a LauncherModels catalog:
//   - "any":    a model's listed efforts, or all standard levels when a model does not list any
//   - "listed": only the efforts explicitly listed on the selected model (none when empty)
//   - "none":   this launcher does not accept a thinking effort
type EffortRuleMode string

const (
	EffortRuleAny    EffortRuleMode = "any"
	EffortRuleListed EffortRuleMode = "listed"
	EffortRuleNone   EffortRuleMode = "none"
)

// EffortID names a selectable thinking effort level on the wire (e.g. "minimal", "low", "medium", "high", "xhigh", "max").
type EffortID string

// ModelEffortOption is one selectable thinking effort advertised by the server for an AgentModel, in display order
// (weakest first). When picking this effort runs a distinct concrete model ID (for example Cursor effort variants
// folded into one row), Model names that concrete ID; empty means the row's own ID is used.
type ModelEffortOption struct {
	ID    EffortID `json:"id"`
	Model string   `json:"model,omitempty"`
}

// LauncherModels is what a launcher's agent offers in its /model menu, for "New agent"'s model picker
// (node/launcher_models.go). No models: its agent has no list to ask for (a compatible CLI, a runtime's).
type LauncherModels struct {
	Agent  string       `json:"agent"`
	Models []AgentModel `json:"models"`
	// ModelPolicy is how this launcher's channel treats models not in Models: "fixed" (listed models only) or
	// "passthrough" (any model ID accepted; Models are recommendations). Omitted by older nodes/hubs.
	ModelPolicy ModelPolicyMode `json:"model_policy,omitempty"`
	// EffortRule declares how clients determine selectable efforts for models in Models ("any", "listed", or "none").
	// Optional for backward compatibility: when omitted, clients fall back to their legacy per-agent rule.
	EffortRule EffortRuleMode `json:"effort_rule,omitempty"`
	// Locked: why a model picked here would not reach the agent (the launcher fixes its own --model); empty: it would.
	Locked string `json:"locked,omitempty"`
	// SupportsStartModel: the node verified a new native omp session can take a model in this host.
	SupportsStartModel bool `json:"supports_start_model,omitempty"`
	// SupportsStartServiceTier means this launcher and host accept a native Codex tier on session.start.
	SupportsStartServiceTier bool `json:"supports_start_service_tier,omitempty"`
	// LocalDefault describes the active local CLI config default and any ignored/invalid config warning.
	LocalDefault *LocalCLIDefault `json:"local_default,omitempty"`
}

// ModelPrice is the catalog's reference price in USD per one million tokens. It is display metadata, not a gateway quote.
type ModelPrice struct {
	Input     float64  `json:"input"`
	Output    float64  `json:"output"`
	CacheRead *float64 `json:"cache_read,omitempty"`
	// CacheWrite: a 5-minute cache write; CacheWrite1h a 1-hour one (absent: CacheWrite's price, as cindy prices it).
	CacheWrite   *float64 `json:"cache_write,omitempty"`
	CacheWrite1h *float64 `json:"cache_write_1h,omitempty"`
}

// AgentModel is one model of the list: Claude Code's initialize, Codex's model/list.
type AgentModel struct {
	// OwnedBy is the upstream's reported model owner for display only.
	OwnedBy       string `json:"owned_by,omitempty"`
	ID            string `json:"id"` // what --model takes (Claude's aliases too: opus, sonnet…)
	Name          string `json:"name"`
	Description   string `json:"description,omitempty"`
	ContextWindow int    `json:"context_window,omitempty"`
	// Resolved: the model an alias stands for with this launcher's settings (opus → its model id).
	Resolved string `json:"resolved,omitempty"`
	// ResolvedOffered: the gateway's own catalog also lists Resolved verbatim as a selectable ID.
	// Absent when unknown. The node preserves this evidence on the alias row without adding a picker row.
	ResolvedOffered bool `json:"resolved_offered,omitempty"`
	// Default: what the agent runs when no model is given; picking it is the same as picking none.
	Default bool `json:"default,omitempty"`
	// Efforts: the thinking efforts it takes, weakest first; none: no effort setting.
	Efforts       []string `json:"efforts,omitempty"`
	DefaultEffort string   `json:"default_effort,omitempty"`
	// EffortOptions: ordered server-supplied thinking effort choices for this model, each optionally naming the concrete
	// model ID run when that effort is selected. Clients display these verbatim when present without deriving per-agent
	// effort rules; older clients continue reading Efforts and EffortModels.
	EffortOptions []ModelEffortOption `json:"effort_options,omitempty"`
	// ServiceTiers: the speed choices this model natively advertises (Codex's serviceTiers), unchanged.
	ServiceTiers []ServiceTier `json:"service_tiers,omitempty"`
	// Custom: an id the user typed that the agent's own list does not have, remembered on the hub for this machine
	// and launcher after it ran (#1644, assistant/models/models_custom.go); listed after the agent's own, most recent first.
	// Known typed IDs can carry catalog levels. NoEffort distinguishes a known empty set from an unknown ID.
	Custom   bool `json:"custom,omitempty"`
	NoEffort bool `json:"no_effort,omitempty"`
	// Price is the built-in catalog's exact-entry reference price; nil when unknown or inherited from another model.
	Price *ModelPrice `json:"price,omitempty"`
	// Aliases: the other spellings the manager folded into this row because they run the same model with the same
	// context window on this launcher (Claude Code's tier aliases on a gateway whose tiers name one model, #10365,
	// assistant/models/models_launchers_fold.go). Each still picks this row: a saved pick of one keeps working.
	Aliases []string `json:"aliases,omitempty"`
	// EffortModels: the upstream takes this model's effort as a model id suffix, and the manager folded those ids into
	// this one row (docs/assistant/model-config.md "One row per model"): the id each effort runs as, by effort. They
	// are in Aliases too. A pick is this row's id and an effort; the hub sends the suffixed id (the effort is not passed
	// on its own), and a running session that names one of them runs this row at that effort.
	EffortModels map[string]string `json:"effort_models,omitempty"`
	// Orchestrator advertises default planner and executor model IDs when this entry is an Antigravity Orchestrator.
	Orchestrator *OrchestratorSpec `json:"orchestrator,omitempty"`
	// EdgeTier is set when a multi-protocol channel serves this model to the launcher's runtime over a cross-protocol
	// bridge ("bridged_stable" or "bridged_experimental"); empty for native or undeclared paths.
	EdgeTier EdgeTier `json:"edge_tier,omitempty"`
}

type LauncherEnv struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// ManagedLauncher is a launcher kept by the hub (Settings › Models): what `personad launch <name>` sets before it runs claude.
// The key only goes to nodes (in memory), never to the app.
const KindFallback = "fallback"

// FallbackTarget names one ordered target in a composite fallback provider (kind: "fallback").
type FallbackTarget struct {
	Provider string `json:"provider"`
	Model    string `json:"model,omitempty"`
	Effort   string `json:"effort,omitempty"`
}

type ManagedLauncher struct {
	Kind       string           `json:"kind,omitempty"`  // launcher (default), api, or fallback
	Agent      string           `json:"agent,omitempty"` // claude (default), codex, or agy
	API        string           `json:"api,omitempty"`   // messages, responses, or chat for direct API providers
	Name       string           `json:"name"`
	Fallbacks  []FallbackTarget `json:"fallbacks,omitempty"` // ordered degradation targets for kind: "fallback"
	BaseURL    string           `json:"base_url"`
	Model      string           `json:"model"`
	SmallModel string           `json:"small_model,omitempty"`
	// SubagentModel is CLAUDE_CODE_SUBAGENT_MODEL; "" keeps the model (the old behaviour).
	SubagentModel string `json:"subagent_model,omitempty"`
	// CustomModel is the gateway's /model extra entry (ANTHROPIC_CUSTOM_MODEL_OPTION) and how it reads.
	CustomModel            string `json:"custom_model,omitempty"`
	CustomModelName        string `json:"custom_model_name,omitempty"`
	CustomModelDescription string `json:"custom_model_description,omitempty"`
	// Args go before the caller's (e.g. --dangerously-skip-permissions).
	Args   []string `json:"args,omitempty"`
	APIKey string   `json:"api_key,omitempty"`
	// Auth is how the key goes to the gateway: "api_key" (x-api-key, ANTHROPIC_API_KEY; the default) or "bearer"
	// (Authorization: Bearer, ANTHROPIC_AUTH_TOKEN), for gateways that take only that.
	Auth string `json:"auth,omitempty"`

	// The provider as cindy models it (#2455): what is known of each model the gateway serves, the model per Claude
	// Code tier, and the gateway's own needs. All optional; an older launcher reads as before.
	//
	// Models: the gateway's models with their context window and thinking levels (the first is not the default; Model
	// is). A model whose window is over 200K runs as "<id>[1m]" (CLI and SDK), its compact window capped to it, unless
	// DisableOneMillionSuffix turns the name marker off for a relay whose catalog names bare IDs.
	Models []ProviderModel `json:"models,omitempty"`
	// DisableOneMillionSuffix opts out of Persona's automatic "[1m]" model-name marker (node sdkModel/tierModel).
	// False (the zero value, and every record saved before this field) keeps the historical behavior: the session model
	// gets the marker when its declared window is over 200K, and an explicit tier/small/subagent model when its window is
	// 1M or more. Set it for a gateway whose model catalog lists bare IDs with the window as a numeric field and does not
	// route the marked spelling: the stored IDs pass through unchanged, while the context window is still sent
	// numerically (CLAUDE_CODE_MAX_CONTEXT_TOKENS / CLAUDE_CODE_AUTO_COMPACT_WINDOW from MaxContext, CompactWindow and
	// Models[].ContextWindow). An ID that already ends in "[1m]" is always kept as written.
	DisableOneMillionSuffix bool `json:"disable_one_million_suffix,omitempty"`
	// The model of each Claude Code tier (ANTHROPIC_DEFAULT_*_MODEL); "" is Model.
	OpusModel   string `json:"opus_model,omitempty"`
	SonnetModel string `json:"sonnet_model,omitempty"`
	HaikuModel  string `json:"haiku_model,omitempty"`
	FableModel  string `json:"fable_model,omitempty"`
	// SubagentForce: CLAUDE_CODE_SUBAGENT_MODEL_FORCE=1 (the subagent model wins over an agent's own model:).
	SubagentForce bool `json:"subagent_force,omitempty"`
	// Headers: ANTHROPIC_CUSTOM_HEADERS, one "Name: value" a line. A secret like the key: sealed at rest, never sent
	// back to clients (they see HasHeaders and, in the manager's LauncherView, only the configured names).
	Headers    string `json:"headers,omitempty"`
	HasHeaders bool   `json:"has_headers,omitempty"`
	// Proxy / NoProxy: HTTP_PROXY and HTTPS_PROXY / NO_PROXY for the gateway.
	Proxy   string `json:"proxy,omitempty"`
	NoProxy string `json:"no_proxy,omitempty"`
	// Env: more environment for the launch, one NAME=value a line (#5953), set last: it wins over what Persona sets,
	// the shell's environment and the user's settings env. A secret like the key: sealed at rest, never sent back to
	// clients (they see HasEnv).
	Env    string `json:"env,omitempty"`
	HasEnv bool   `json:"has_env,omitempty"`
	// TimeoutMS: API_TIMEOUT_MS; 0 is 3000000 for a gateway (BaseURL set), Claude Code's own default otherwise.
	TimeoutMS int `json:"timeout_ms,omitempty"`
	// CompactWindow: CLAUDE_CODE_AUTO_COMPACT_WINDOW; 0 is the default model's context window (none when unknown).
	// Assistant conversations follow it like agents do (#3066); the main one and the leader conversations are held to
	// assistant.main_compact_window when that is smaller (#7314, #15318).
	CompactWindow int `json:"compact_window,omitempty"`
	// MaxContext: CLAUDE_CODE_MAX_CONTEXT_TOKENS; 0 is the default model's context window when it is over 200K.
	MaxContext int `json:"max_context,omitempty"`
	// Effort: the default thinking level when the caller gives none (passed as --effort by personad launch, #2307).
	Effort string `json:"effort,omitempty"`
	// Source: where it came from: "" (made by hand), "zshrc:<alias>@<machine id>" (imported), "preset:<id>".
	Source string `json:"source,omitempty"`

	// Device scope and on-demand delivery (docs/integrations/launchers.md "Device scope and on-demand delivery").
	// Delivery: "on_demand" (a computer fetches the secrets the first time it needs them) or "push" (each computer in
	// scope fetches them as soon as it connects); "" is a record from before scopes: push.
	Delivery string `json:"delivery,omitempty"`
	// OwnService: "skip" (not used on a computer whose harness has a usable service of its own) or "use"; "" is use.
	OwnService string `json:"own_service,omitempty"`
	// Withheld (launchers.catalog only): APIKey, Headers and Env are left out; the node asks launchers.pull for them.
	Withheld bool `json:"withheld,omitempty"`
	// Rev changes whenever the provider is saved: a node drops what it pulled of an older one.
	Rev string `json:"rev,omitempty"`
	// ProcRev (launchers.catalog only) changes when what a running process was started with does: everything Rev
	// follows but the model list (docs/assistant/execution-spec.md, "Switch levels"). A node keys its processes by it,
	// so a change of the models alone restarts none; "" (an older hub) keys them by the whole entry, as before.
	ProcRev string `json:"proc_rev,omitempty"`
	// Channel is the managed channel this launcher is a read-only alias of (docs/assistant/execution-spec.md): its key,
	// Base URL, headers, proxy and scope are the channel's, shared by every runtime the channel runs. "" is a launcher
	// of its own, as before channels.
	Channel string `json:"channel,omitempty"`
	// Local: the launcher is this computer's own Claude Code (docs/integrations/launchers.md "This computer's CLI"):
	// Program signs in and reaches its gateway by itself, so Persona adds only what the launcher sets and clears nothing
	// else. A node from before it would run plain claude on the computer's own sign-in: only a node that announces
	// local_launchers_v1 is told of one.
	Local bool `json:"local,omitempty"`
	// Program is what a Local launcher runs: a name on PATH, an absolute path or a "~/" path, never a command line;
	// "" is claude.
	Program string `json:"program,omitempty"`
}

// The values of ManagedLauncher.Delivery and OwnService.
const (
	DeliveryOnDemand = "on_demand"
	DeliveryPush     = "push"
	OwnServiceSkip   = "skip"
	OwnServiceUse    = "use"
)

// Pushed: every computer in scope fetches the provider's secrets as soon as it connects.
func (l ManagedLauncher) Pushed() bool { return l.Delivery == "" || l.Delivery == DeliveryPush }

// SkipsOwnService: the provider is not used on a computer whose harness already has a usable service of its own.
func (l ManagedLauncher) SkipsOwnService() bool { return l.OwnService == OwnServiceSkip }

// ProgramName is what a Local launcher runs.
func (l ManagedLauncher) ProgramName() string { return cmp.Or(l.Program, "claude") }

// Public is the provider without its secrets, as launchers.catalog names it to a node that pulls them.
func (l ManagedLauncher) Public() ManagedLauncher {
	l.APIKey, l.Headers, l.Env, l.HasHeaders, l.HasEnv, l.Withheld = "", "", "", false, false, true
	return l
}

// OwnServiceState is what a node found of a harness's own service (launchers.own_service, launchers.pull): Known
// false when it could not tell (no detection for that harness, a timeout). Via names how, never a secret: "login",
// "api_key", "launcher".
type OwnServiceState struct {
	Agent string `json:"agent"`
	Known bool   `json:"known"`
	Own   bool   `json:"own"`
	Via   string `json:"via,omitempty"`
}

// Codes of a refused launchers.pull and of a start the manager refuses for a provider's scope.
const (
	CodeLauncherOutOfScope = "launcher_out_of_scope"
	CodeLauncherOwnService = "launcher_own_service"
	// CodeLauncherKeyUnresolved: the key that computer uses is a reference its provider extension did not resolve
	// (off, signed out, not found…); the message is the provider's reason (docs/extensions/secret-providers.md).
	CodeLauncherKeyUnresolved = "launcher_key_unresolved"
)

// ProviderModel is one model a provider's gateway serves (cindy's ProviderRuntimeModelConfig, the Anthropic part).
type ProviderModel struct {
	// OwnedBy is the upstream's reported model owner for display only.
	OwnedBy string `json:"owned_by,omitempty"`
	ID      string `json:"id"`
	Name    string `json:"name,omitempty"`
	// ContextWindow in tokens; 0 is unknown (Claude Code then assumes 200K).
	ContextWindow int `json:"context_window,omitempty"`
	// MaxOutputTokens: the longest reply the gateway says the model writes; 0 is unknown.
	MaxOutputTokens int `json:"max_output_tokens,omitempty"`
	// Efforts: the thinking levels it takes (low, medium, high, xhigh, max); empty is unknown (all are offered),
	// unless NoEffort says it takes none.
	Efforts []string `json:"efforts,omitempty"`
	// AllEfforts: every level the gateway reported, present only when some fall outside EffortLevels: in discovery's
	// answer the gateway's own words (EffortWords), once saved those the provider's agent or API takes (Codex's
	// minimal and ultra, a direct API's none). Efforts is always these as Claude Code takes them
	// (ProjectEfforts(AllEfforts, EffortLevels)), so a reader that knows only Efforts never gets a level it can't use.
	AllEfforts    []string `json:"all_efforts,omitempty"`
	DefaultEffort string   `json:"default_effort,omitempty"`
	// NoEffort: the gateway said the model takes no thinking level (Efforts is then empty, which alone is unknown).
	NoEffort bool `json:"no_effort,omitempty"`
	// ImageInput and ToolCalls: whether the gateway says the model takes images and tools; nil is unknown.
	ImageInput *bool `json:"image_input,omitempty"`
	ToolCalls  *bool `json:"tool_calls,omitempty"`
	// InheritedFrom is the catalog id an unlisted newer generation took a missing context window or thinking
	// level from. Empty for an exact catalog entry, and when the gateway already reported every one of those.
	InheritedFrom string `json:"inherited_from,omitempty"`
	// Price is the exact catalog entry's reference price. It is never inherited from an earlier generation.
	Price *ModelPrice `json:"price,omitempty"`
	// Manual is wizard provenance: the row was typed by hand through the add-by-id row rather than returned by a
	// gateway discovery. The web catalog reconciliation keeps such rows when a fresh complete discovery no longer
	// lists the id (#22753); persisting the marker with the model list makes that protection survive save and
	// reopen. It is metadata only and never changes how the model is resolved or launched.
	Manual bool `json:"manual,omitempty"`
	// ReportedModel is the upstream model ID the gateway is known to echo back for this model when requests use a
	// route alias (for example requesting "gateway/team-alpha-cc" while replies echo "model-alpha-20261118").
	// Empty means no alias expectation is declared; reply-model comparison then checks only the requested ID itself.
	ReportedModel string `json:"reported_model,omitempty"`
}

// BearerAuth: the launcher's key goes as Authorization: Bearer (ANTHROPIC_AUTH_TOKEN) rather than x-api-key.
func (l ManagedLauncher) BearerAuth() bool { return l.Auth == "bearer" }

// AgentType is the agent CLI this managed launcher runs ("claude" by default, or "codex" / "agy").
func (l ManagedLauncher) AgentType() string {
	if l.Agent != "" {
		return l.Agent
	}
	return "claude"
}

// CustomHeadersSupported reports whether this managed runtime has a real launch-time channel for every configured
// header. A probe may send a header over HTTP even when the runtime cannot; those combinations must be refused instead
// of presenting the probe as proof of a working launch.
func (l ManagedLauncher) CustomHeadersSupported() bool {
	if l.Kind == KindFallback {
		return false
	}
	switch l.AgentType() {
	case "claude", "codex":
		return true
	case "omp":
		// omp documents ANTHROPIC_CUSTOM_HEADERS for its Anthropic provider behind a non-Anthropic base URL.
		return (l.API == "" || l.API == "messages") && !AnthropicAPI(l.LaunchBaseURL())
	default:
		return false
	}
}

// PiAPI is the pi API (pi's registerProvider "api") a provider speaks when pi can use it too (docs/integrations/pi.md
// "Persona's model providers"): "anthropic-messages" for a Messages provider that runs Claude Code (or Oh My Pi, which
// takes the same gateway), "openai-responses" for a Codex one; "" for the rest (Antigravity, a direct API connection
// that speaks Responses or Chat Completions, which the node is never sent), and for a provider with a proxy of its
// own: pi sends straight to the gateway, and one reachable only through that proxy would fail every turn. A Local
// launcher names no gateway at all.
func (l ManagedLauncher) PiAPI() string {
	if l.Proxy != "" || l.Local || l.Kind == KindFallback {
		return ""
	}
	if l.Kind == "api" {
		if l.API == "" || l.API == "messages" {
			return "anthropic-messages"
		}
		return ""
	}
	switch l.AgentType() {
	case "claude", "omp":
		return "anthropic-messages"
	case "codex":
		return "openai-responses"
	}
	return ""
}

// MessagesBase: the provider's Base URL reaches its agent as ANTHROPIC_BASE_URL (node managedEnv), which gets
// /v1/messages added to it: a Messages provider whose agent is not Codex or agy (they take OPENAI_BASE_URL /
// GOOGLE_GEMINI_BASE_URL). Responses and Chat Completions bases keep their /v1.
func (l ManagedLauncher) MessagesBase() bool {
	if l.Kind == KindFallback {
		return false
	}
	if a := l.AgentType(); a == "codex" || a == "agy" {
		return false
	}
	return l.API == "" || l.API == "messages"
}

// LaunchBaseURL is the Base URL as the provider's agent or direct API takes it: a Messages base through
// MessagesBaseURL, a Chat Completions or Responses base through APIBaseURL, and any other as stored. The hub stores
// and delivers it, and the node launches with it, so a provider saved before the hub dropped a trailing /v1 or pasted
// endpoint path still reaches what Test connection called.
func (l ManagedLauncher) LaunchBaseURL() string {
	if l.Kind == KindFallback {
		return ""
	}
	if l.MessagesBase() {
		return MessagesBaseURL(l.BaseURL)
	}
	if l.AgentType() == "codex" {
		return APIBaseURL(l.BaseURL, "responses")
	}
	if l.API == "chat" || l.API == "responses" {
		return APIBaseURL(l.BaseURL, l.API)
	}
	return l.BaseURL
}

// AnthropicAPIHost is the host of Anthropic's own API: where Claude Code goes with no Base URL.
const AnthropicAPIHost = "api.anthropic.com"

// AnthropicAPI: base (a Base URL) is Anthropic's own API, not a relay, a gateway or another vendor. The probe's
// error reading (the manager's models_probe.go) and the node's provider environment (launcherenv.go) both ask.
func AnthropicAPI(base string) bool {
	u, err := url.Parse(strings.TrimSpace(base))
	return err == nil && strings.EqualFold(u.Hostname(), AnthropicAPIHost)
}

// APIBaseURL normalizes a gateway Base URL for api ("messages"/empty, "responses", or "chat"), stripping a pasted
// trailing endpoint path while keeping /v1 on OpenAI-compatible bases ("https://host/v1/v1/chat/completions" →
// "https://host/v1/v1") and preserving bare /responses deployment prefixes ("https://gw/responses" stays unchanged;
// "https://gw/v1/responses" → "https://gw/v1").
func APIBaseURL(base, api string) string {
	switch api {
	case "", "messages":
		return MessagesBaseURL(base)
	case "chat":
		return trimSinglePathSuffix(base, "/chat/completions")
	case "responses":
		return trimVersionedEndpointSuffix(base, "/responses")
	default:
		return strings.TrimRight(strings.TrimSpace(base), "/")
	}
}

// MessagesBaseURL is a gateway address as ANTHROPIC_BASE_URL takes it. Unlike APIBaseURL for "chat" and "responses",
// MessagesBaseURL produces an ANTHROPIC_BASE_URL without a trailing /v1: Claude Code (node/launcherenv.go) and
// connection probes (assistant/models/models_probe.go) unconditionally append /v1/messages themselves, and saving plus
// launch-time re-application require strict idempotence (MessagesBaseURL(got) == got; a run of /v1 goes whole).
//
// Normalization runs in two ordered phases: first strip a pasted /v1/messages endpoint suffix (only /messages
// preceded by /v1, never a /messages deployment prefix), then strip any trailing /v1 segments so
// "https://gw/prefix/v1/" → "https://gw/prefix" and both "https://gw/messages/v1" and
// "https://gw/messages/v1/messages" → "https://gw/messages". Anything else (no host, a query) is only trimmed.
func MessagesBaseURL(base string) string {
	return trimBasePathSuffix(trimVersionedEndpointSuffix(base, "/messages"), "/v1")
}

func splitBaseURLPath(base string) (root, path string, ok bool) {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || u.Opaque != "" || u.RawQuery != "" || u.Fragment != "" {
		return base, "", false
	}
	authority := strings.Index(base, "//") + len("//")
	slash := strings.IndexByte(base[authority:], '/')
	if slash < 0 {
		return base, "", false // no path
	}
	return base[:authority+slash], base[authority+slash:], true
}

// trimVersionedEndpointSuffix drops a single pasted /v1<suffix> endpoint (e.g. /v1/messages or /v1/responses) while
// keeping the preceding /v1 and leaving bare deployment prefixes ("https://gw/messages", "https://gw/responses") intact.
func trimVersionedEndpointSuffix(base, suffix string) string {
	root, path, ok := splitBaseURLPath(base)
	if !ok {
		return root
	}
	rest, found := strings.CutSuffix(path, suffix)
	if !found {
		return root + path
	}
	rest = strings.TrimRight(rest, "/")
	if !strings.HasSuffix(rest, "/v1") {
		return root + path
	}
	return root + rest
}

func trimSinglePathSuffix(base, suffix string) string {
	root, path, ok := splitBaseURLPath(base)
	if !ok {
		return root
	}
	if rest, found := strings.CutSuffix(path, suffix); found {
		return root + strings.TrimRight(rest, "/")
	}
	return root + path
}

func trimBasePathSuffix(base, suffix string) string {
	root, path, ok := splitBaseURLPath(base)
	if !ok {
		return root
	}
	for {
		rest, found := strings.CutSuffix(path, suffix)
		if !found {
			return root + path
		}
		path = strings.TrimRight(rest, "/")
	}
}

// The agents the node starts without Claude Code's permission mode and effort (Codex takes its own sandbox and
// effort): the hub matches what the node does with one a start names (assistant/models/launcher_modes.go), and node
// TestStartModeAgentTypesMatchTheNode keeps these lists and the node's together.
//
// WorkAgentTypes are the work agents (docs/integrations/launchers.md "Work agents"): pi, the Cursor CLI and the
// Antigravity CLI. The node starts them with the two ignored rather than refusing the start (node/control.go, #8151).
var WorkAgentTypes = []string{"pi", "cursor", "agy"}

// NoModeAgentTypes are the other terminal agents whose starts refuse Persona permission modes, TRAE CLI and Oh My Pi.
var NoModeAgentTypes = []string{"traex", "omp"}

// IsWorkAgentType: agent is one of WorkAgentTypes.
func IsWorkAgentType(agent string) bool { return slices.Contains(WorkAgentTypes, agent) }

// IsNoModeAgentType: agent is one of NoModeAgentTypes.
func IsNoModeAgentType(agent string) bool { return slices.Contains(NoModeAgentTypes, agent) }
