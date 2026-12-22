package proto

// LarkRule is one rule of the assistant's Feishu write gate (node/larkgate.go): a Lark gateway agent API call matching
// Method ("*" for any), Path (segments; "*" one segment, "**" the rest) and, when set, the top-level fields of its
// JSON body, gets Action: "allow" (run it), "confirm" (the user approves it on the phone first) or "deny".
// hub.json's lark_gate rules come first, then the built-in ones; the first match decides.
type LarkRule struct {
	Method string         `json:"method"`
	Path   string         `json:"path"`
	Body   map[string]any `json:"body,omitempty"`
	Action string         `json:"action"`
}

// CommandGateAction is the verdict of an operator-defined assistant.command_gate rule.
type CommandGateAction string

const (
	CommandGateActionAllow   CommandGateAction = "allow"
	CommandGateActionConfirm CommandGateAction = "confirm"
	CommandGateActionDeny    CommandGateAction = "deny"
)

// Valid reports whether a is a supported CommandGateAction value.
func (a CommandGateAction) Valid() bool {
	switch a {
	case CommandGateActionAllow, CommandGateActionConfirm, CommandGateActionDeny:
		return true
	default:
		return false
	}
}

// CommandGateRule is one operator-defined Bash command rule in manager.json assistant.command_gate.rules.
// Rules are evaluated in order; the first matching rule wins. All specified match criteria within a rule
// are AND-combined.
type CommandGateRule struct {
	Name        string            `json:"name,omitempty"`
	Executable  string            `json:"executable,omitempty"`
	Executables []string          `json:"executables,omitempty"`
	Prefix      []string          `json:"prefix,omitempty"`
	PathGlob    string            `json:"path_glob,omitempty"`
	Regex       string            `json:"regex,omitempty"`
	Modes       []string          `json:"modes,omitempty"`
	Action      CommandGateAction `json:"action"`
	Reason      string            `json:"reason,omitempty"`
}

// CommandGateMode controls how strictly the assistant's Bash command gate intervenes on owner sessions.
// The zero value ("") behaves identically to CommandGateModeDefault.
type CommandGateMode string

const (
	CommandGateModeDefault        CommandGateMode = "default"
	CommandGateModeConnectorsOnly CommandGateMode = "connectors_only"
	CommandGateModeOff            CommandGateMode = "off"
)

// Valid reports whether m is a supported non-empty CommandGateMode value.
func (m CommandGateMode) Valid() bool {
	switch m {
	case CommandGateModeDefault, CommandGateModeConnectorsOnly, CommandGateModeOff:
		return true
	default:
		return false
	}
}

// CommandGatePolicy holds opt-in, file-only operator overrides for the assistant's Bash command gate.
// Every flag defaults to false, Mode defaults to "" (same as "default"), TrustedCLIs defaults to empty,
// and Rules defaults to empty (strictest behavior). Hard redlines (credential paths, explicit deny/confirm
// connector rules, guest/plan boundaries, and Inbox mutation/outbound boundaries) are never relaxed.
type CommandGatePolicy struct {
	Mode                        CommandGateMode `json:"mode,omitempty"`
	AllowLocalDownloadPaths     bool            `json:"allow_local_download_paths,omitempty"`
	RelaxNonGatedBypassScripts  bool            `json:"relax_non_gated_bypass_scripts,omitempty"`
	AllowInboxLocalReadOnlyBash bool            `json:"allow_inbox_local_readonly_bash,omitempty"`
	UnattendedFullAccess        bool            `json:"unattended_full_access,omitempty"`
	TrustedCLIs                 []string        `json:"trusted_clis,omitempty"`
	// Rules are ordered operator-defined rules for local Bash commands in owner, local, non-space, non-remote,
	// non-guest, non-Inbox Assistant conversations. Omitted on the wire when empty.
	Rules []CommandGateRule `json:"rules,omitempty"`
}

// AssistantLark is what the assistant's machine needs to gate its skills' Feishu commands: the write gate's extra
// rules, lark-cli and the plugins' command gates. Sent by the hub to the assistant's node only; never written to disk
// or logs. (It no longer carries the Lark gateway's base and token: that is an extension's now, which supplies its own gate
// and credentials through Gates; an older hub's "account", "base" and "token" are unknown keys and ignored.)
type AssistantLark struct {
	Rules  []LarkRule `json:"rules,omitempty"`
	CLI    *LarkCLI   `json:"cli,omitempty"`    // lark-cli is configured (hub.json lark.cli, docs/plans/plan-lark-cli.md)
	Prefer string     `json:"prefer,omitempty"` // "cli", or the serving extension's own source: the primary one when both are there
	// Gates are the command gates of the assistant's skills (plugins' assistant.gate, docs/extensions/extensions.md "Assistant"):
	// a command calling an HTTP API as the user, its credentials and the rules its calls go by.
	Gates []CommandGate `json:"gates,omitempty"`
	// MCPServers are the extensions' MCP servers for the assistant (mcp_servers, docs/extensions/extensions.md "MCP servers").
	MCPServers []AssistantMCPServer `json:"mcp_servers,omitempty"`
	// Policy holds opt-in, file-only operator overrides from manager.json. Omitted on the wire when all flags are false.
	Policy        CommandGatePolicy      `json:"policy,omitzero"`
	WriteBoundary AssistantWriteBoundary `json:"write_boundary,omitzero"`
	// OutboundVoiceGate propagates the active outbound voice gate mode ("advisory" or "strict") to nodes.
	// Omitted on the wire when "off" or unset so default behavior stays unchanged.
	OutboundVoiceGate OutboundVoiceGateMode `json:"outbound_voice_gate,omitempty"`
	// ApprovalInlinePreview controls whether outward message approval cards render an inline target and body
	// preview on the first screen. Unset (omitted) shows it; only "off" hides it.
	ApprovalInlinePreview ApprovalInlinePreview `json:"approval_inline_preview,omitempty"`
	// ApprovalInlinePreviewMaxChars caps the inline preview body length in runes. Zero uses the node default (8000).
	ApprovalInlinePreviewMaxChars int `json:"approval_inline_preview_max_chars,omitempty"`
	// AutoMemoryOff: manager.json's assistant.auto_memory is false, so the node starts the conversations in the
	// assistant's own directory without the shared memory (#31570). Omitted (false) keeps it.
	AutoMemoryOff bool `json:"auto_memory_off,omitempty"`
}

// AssistantMCPServer is one extension's MCP server for the Claude assistant: a command line on its machine, its tools
// as mcp__<ID>__<tool> (node/assistant_mcp.go). Allow run without asking, Deny are never callable, the rest go by the
// conversation's permission mode.
type AssistantMCPServer struct {
	Plugin   string   `json:"plugin,omitempty"`
	ID       string   `json:"id"`
	Command  string   `json:"command"`
	Env      string   `json:"env,omitempty"`
	Args     []string `json:"args,omitempty"`
	Requires []string `json:"requires,omitempty"`
	Allow    []string `json:"allow,omitempty"`
	Deny     []string `json:"deny,omitempty"`
}

// CommandGate is one skill command that calls an HTTP API as the user (`<command> METHOD PATH [BODY] [curl flags]`),
// as the assistant's machine gates it (node/larkgate.go): the command on the assistant's PATH runs the skill's
// script with Env; every Bash call of it is read, and its calls go by Rules (the first match; none matching is
// confirmed on the phone). With Auth the credentials stay in the node: BaseEnv points at its proxy, which adds them
// and holds every request to Rules (node/gateproxy.go, #1317).
type CommandGate struct {
	Plugin  string `json:"plugin,omitempty"`
	Command string `json:"command"` // the name on the assistant's PATH
	Script  string `json:"script"`  // the script it runs, relative to the skills directory ("<skill>/scripts/x.sh")
	Title   string `json:"title"`   // what the phone card says it acts on ("on <Title>…", in Chinese)
	// Env is put into the assistant's process; BaseEnv names the one holding the API's base URL (curl / wget at its
	// host is refused); Secret are names the assistant may never mention (the token); AllowedEnv may be set before
	// the command (VAR=x cmd …).
	Env        map[string]string `json:"env,omitempty"`
	BaseEnv    string            `json:"base_env,omitempty"`
	Secret     []string          `json:"secret,omitempty"`
	AllowedEnv []string          `json:"allowed_env,omitempty"`
	Headers    []string          `json:"headers,omitempty"`     // -H headers the command may be given (lowercase)
	PathPrefix string            `json:"path_prefix,omitempty"` // dropped from a call's path ("/agent/v1")
	Rules      []LarkRule        `json:"rules,omitempty"`
	// Actions name what a call does on the phone card: the first whose pattern (a regexp over "METHOD /path")
	// matches.
	Actions []GateAction `json:"actions,omitempty"`
	// Tool is the command as a tool for an assistant on a runtime without Bash ({args: [words after the command]}).
	Tool *GateTool `json:"tool,omitempty"`
	// Auth is how the node's proxy puts the credentials on a request; nil: Env goes into the assistant's process
	// whole, Secret included (a gate whose script needs its secret itself, or a hub from before #1317).
	Auth *GateAuth `json:"auth,omitempty"`
	// Relay: the API is the extension's unix socket on the manager's machine, named by SocketEnv (#12904). The hub
	// gives such a gate no Auth, so a node from before keeps putting Env (socket and token) into the process; a node
	// that knows Relay proxies it as a gate with Auth, giving the process its proxy address in BaseEnv and neither
	// the socket nor Secret, and sends each call to the manager (MethodGateRelay), which adds the credentials.
	Relay     bool   `json:"relay,omitempty"`
	SocketEnv string `json:"socket_env,omitempty"`
}

// GateAuth is a command gate's credentials as its API takes them: the header Header set to Value, each ${NAME} in it
// replaced by that one of the gate's Env.
type GateAuth struct {
	Header string `json:"header"`
	Value  string `json:"value"`
}

// GateAction names a kind of call for the phone card.
type GateAction struct {
	Pattern string `json:"pattern"`
	What    string `json:"what"`
}

// GateTool is a command gate's tool for runtimes.
type GateTool struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// LarkCLI is how the assistant's machine runs lark-cli.
type LarkCLI struct {
	Bin     string `json:"bin,omitempty"`
	Profile string `json:"profile,omitempty"`
}

// ApprovalInlinePreview is AssistantLark.ApprovalInlinePreview, a closed set: the owner's switch for the inline
// target and body preview on outward message approval cards. The zero value is unset, the default: the preview is
// shown. A node reads a value it does not know as unset too, so only an explicit off ever hides the preview.
type ApprovalInlinePreview string

const (
	ApprovalInlinePreviewOn  ApprovalInlinePreview = "on"
	ApprovalInlinePreviewOff ApprovalInlinePreview = "off"
)

// Valid: one of the set (unset is not).
func (p ApprovalInlinePreview) Valid() bool {
	return p == ApprovalInlinePreviewOn || p == ApprovalInlinePreviewOff
}

// Shown reports whether approval cards render the inline preview: every value but off, unset included.
func (p ApprovalInlinePreview) Shown() bool { return p != ApprovalInlinePreviewOff }

// ApprovalInlinePreviewOf is the wire value of the owner's saved switch; nil (never set) stays unset.
func ApprovalInlinePreviewOf(on *bool) ApprovalInlinePreview {
	switch {
	case on == nil:
		return ""
	case *on:
		return ApprovalInlinePreviewOn
	default:
		return ApprovalInlinePreviewOff
	}
}

// ApprovalInlinePreviewMaxChars returns the effective preview body cap; unset or invalid settings use 8000 runes.
func ApprovalInlinePreviewMaxChars(value *int) int {
	if value != nil && *value >= 200 && *value <= 16000 {
		return *value
	}
	return 8000
}

// ValidApprovalInlinePreviewMaxChars accepts an omitted value, a default reset, or a supported body cap.
func ValidApprovalInlinePreviewMaxChars(value *int) bool {
	return value == nil || *value == 0 || (*value >= 200 && *value <= 16000)
}

// NormalizeApprovalInlinePreviewMaxChars copies a supplied cap, representing a default reset as nil.
func NormalizeApprovalInlinePreviewMaxChars(value *int) *int {
	if value == nil || *value == 0 {
		return nil
	}
	n := *value
	return &n
}

// WithAutoMemoryOff is cfg with manager.json's assistant.auto_memory switch (AutoMemoryOff).
func (cfg AssistantLark) WithAutoMemoryOff(off bool) AssistantLark {
	cfg.AutoMemoryOff = off
	return cfg
}

// WithApprovalSettings applies the manager's authoritative gate and preview settings to a node configuration.
func (cfg AssistantLark) WithApprovalSettings(policy CommandGatePolicy, voice OutboundVoiceGateMode, preview *bool, maxChars *int) AssistantLark {
	cfg.Policy, cfg.OutboundVoiceGate = policy, voice
	cfg.ApprovalInlinePreview = ApprovalInlinePreviewOf(preview)
	cfg.ApprovalInlinePreviewMaxChars = ApprovalInlinePreviewMaxChars(maxChars)
	return cfg
}
