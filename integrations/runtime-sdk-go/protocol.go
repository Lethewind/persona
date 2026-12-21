package runtimesdk

import "encoding/json"

// ProtocolVersion is the runtime.sock wire protocol version.
const ProtocolVersion = 1

// Well-known node feature flags advertised in runtime.hello replies.
const (
	FeatureDriverSPI       = "driver_spi"
	FeaturePreferRunning   = "prefer_running"
	FeatureResumeArgv      = "resume_argv"
	FeatureHandover        = "handover"
	FeatureTranscript      = "transcript"
	FeatureLaunchers       = "launchers"
	FeatureStartParams     = "start_params"
	FeatureModes           = "modes"
	FeatureResume          = "resume"
	FeatureWorkspaces      = "workspaces"
	FeatureUsage           = "usage"
	FeatureUsageWindows    = "usage_windows"
	FeatureSessionLive     = "session_live"
	FeatureKeepSessions    = "keep_sessions"
	FeatureRuntimePools    = "runtime_pools"
	FeatureInput           = "input"
	FeatureLeaderTools     = "leader_tools"
	FeatureA2AMCP          = "a2a_mcp"
	FeatureAssistantPIDs   = "assistant_pids"
	FeatureCodexClaims     = "codex_claims"
	FeatureAgyConversation = "agy_conversation"
)

// Standard runtime.sock RPC method names (dot-delimited).
const (
	MethodRuntimeCheckIdle  = "runtime.check_idle"
	MethodRuntimeHello      = "runtime.hello"
	MethodRuntimePackage    = "runtime.package"
	MethodSessionStart      = "session.start"
	MethodSessionSend       = "session.send"
	MethodSessionSendUnseen = "session.send_unseen"
	MethodSessionItems      = "session.items"
	MethodSessionItem       = "session.item"
	MethodSessionImage      = "session.image"
	MethodSessionWatch      = "session.watch"
	MethodSessionUnwatch    = "session.unwatch"
	MethodSessionInterrupt  = "session.interrupt"
	MethodSessionRename     = "session.rename"
	MethodSessionClose      = "session.close"
	MethodSessionModes      = "session.modes"
	MethodSessionSeen       = "session.seen"
	MethodSessionArchive    = "session.archive"
	MethodSessionUnarchive  = "session.unarchive"
	MethodSessionRewind     = "session.rewind"
	MethodSessionFork       = "session.fork"
	MethodSessionsHistory   = "sessions.history"

	// Optional driver.* SPI methods (negotiated via features: ["driver_spi"] and caps.driver_spi).
	MethodDriverDescriptor = "driver.descriptor"
	MethodDriverHealth     = "driver.health"
	MethodDriverModels     = "driver.models"
	MethodDriverInvoke     = "driver.invoke"
	MethodDriverTakeover   = "driver.takeover"
)

// Standard runtime.sock one-way event names (dot-delimited).
const (
	EventRPCCancel               = "rpc.cancel"
	EventRuntimeSessions         = "runtime.sessions"
	EventRuntimeLaunchers        = "runtime.launchers"
	EventRuntimeHub              = "runtime.hub"
	EventRuntimeDriven           = "runtime.driven"
	EventRuntimeKeep             = "runtime.keep"
	EventSessionItems            = "session.items"
	EventSessionDelta            = "session.delta"
	EventDriverDescriptorChanged = "driver.descriptor.changed"
)

// wireFrame is the JSON-lines envelope shared with personad's internal/rpc.
type wireFrame struct {
	ID     string          `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Event  string          `json:"event,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *RPCError       `json:"error,omitempty"`
}

// CancelEvent is the payload of an rpc.cancel notification.
type CancelEvent struct {
	ID string `json:"id"`
}

// HelloRequest is the runtime → node payload for runtime.hello.
type HelloRequest struct {
	Runtime  string `json:"runtime"`
	Name     string `json:"name,omitempty"`
	Agent    string `json:"agent,omitempty"`
	Version  string `json:"version,omitempty"`
	Instance string `json:"instance,omitempty"`
	// RelayTicket is the W7-2b per-run relay ticket the node minted and handed
	// to the child via PERSONA_RUNTIME_TICKET. It is empty for direct/daemon
	// connections. The node verifies it against the active run grant.
	RelayTicket      string            `json:"relay_ticket,omitempty"`
	CompanionSource  string            `json:"companion_source,omitempty"`
	CompanionHash    string            `json:"companion_hash,omitempty"`
	CompanionVersion string            `json:"companion_version,omitempty"`
	DataDir          string            `json:"data_dir,omitempty"`
	Launcher         string            `json:"launcher,omitempty"`
	LauncherModel    string            `json:"launcher_model,omitempty"`
	Launchers        []HelloLauncher   `json:"launchers,omitempty"`
	HostPIDs         []int             `json:"host_pids,omitempty"`
	Package          *HelloPackage     `json:"package,omitempty"`
	Caps             HelloCaps         `json:"caps"`
	Driver           *DriverDescriptor `json:"driver,omitempty"`
	CodexClaims      []CodexClaim      `json:"codex_claims,omitempty"`
}

// HelloPackage identifies the runtime code package for auto-update negotiation.
type HelloPackage struct {
	Name string `json:"name"`
	Hash string `json:"hash"`
}

// HelloLauncher describes a launcher advertised in runtime.hello or runtime.launchers.
type HelloLauncher struct {
	Name            string                 `json:"name"`
	Model           string                 `json:"model,omitempty"`
	Agent           string                 `json:"agent,omitempty"`
	Models          []AgentModel           `json:"models,omitempty"`
	PromptOptional  bool                   `json:"prompt_optional,omitempty"`
	AutoAccept      bool                   `json:"auto_accept,omitempty"`
	DisplayName     string                 `json:"display_name,omitempty"`
	PermissionModes []DriverPermissionMode `json:"permission_modes,omitempty"`
	AssistantFor    string                 `json:"assistant_for,omitempty"`
}

// AgentModel is one model of a launcher's list. It mirrors
// server/internal/proto.AgentModel field by field on the wire: the node
// decodes runtime.hello launchers[].models into []proto.AgentModel, so a bare
// JSON string fails that decode. Unknown future fields are ignored by the node.
type AgentModel struct {
	ID              string              `json:"id"`
	Name            string              `json:"name"`
	Description     string              `json:"description,omitempty"`
	ContextWindow   int                 `json:"context_window,omitempty"`
	Resolved        string              `json:"resolved,omitempty"`
	ResolvedOffered bool                `json:"resolved_offered,omitempty"`
	Default         bool                `json:"default,omitempty"`
	Efforts         []string            `json:"efforts,omitempty"`
	DefaultEffort   string              `json:"default_effort,omitempty"`
	EffortOptions   []ModelEffortOption `json:"effort_options,omitempty"`
	ServiceTiers    []ServiceTier       `json:"service_tiers,omitempty"`
	Custom          bool                `json:"custom,omitempty"`
	Price           *ModelPrice         `json:"price,omitempty"`
	Aliases         []string            `json:"aliases,omitempty"`
	EffortModels    map[string]string   `json:"effort_models,omitempty"`
	Orchestrator    *OrchestratorSpec   `json:"orchestrator,omitempty"`
	EdgeTier        string              `json:"edge_tier,omitempty"`
}

// ModelEffortOption is one effort choice that may run a distinct concrete model.
// Mirrors proto.ModelEffortOption.
type ModelEffortOption struct {
	ID    string `json:"id"`
	Model string `json:"model,omitempty"`
}

// ServiceTier is a speed tier a model advertises. Mirrors proto.ServiceTier.
type ServiceTier struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// ModelPrice is the catalog's reference price in USD per million tokens.
// Mirrors proto.ModelPrice.
type ModelPrice struct {
	Input        float64  `json:"input"`
	Output       float64  `json:"output"`
	CacheRead    *float64 `json:"cache_read,omitempty"`
	CacheWrite   *float64 `json:"cache_write,omitempty"`
	CacheWrite1h *float64 `json:"cache_write_1h,omitempty"`
}

// OrchestratorSpec names the default planner and executor models of an
// Antigravity Orchestrator model. Mirrors proto.OrchestratorSpec.
type OrchestratorSpec struct {
	DefaultPlanner  string `json:"default_planner,omitempty"`
	DefaultExecutor string `json:"default_executor,omitempty"`
}

// CodexClaim names a Codex app-server instance served by a local runtime.
type CodexClaim struct {
	Home     string `json:"home,omitempty"`
	Endpoint string `json:"endpoint,omitempty"`
}

// HelloCaps declares the operations supported by the runtime connection.
type HelloCaps struct {
	CheckIdle                bool `json:"check_idle,omitempty"`
	Start                    bool `json:"start"`
	Send                     bool `json:"send"`
	Steer                    bool `json:"steer,omitempty"`
	Interrupt                bool `json:"interrupt"`
	Rename                   bool `json:"rename"`
	Close                    bool `json:"close"`
	Rewind                   bool `json:"rewind,omitempty"`
	Fork                     bool `json:"fork,omitempty"`
	Input                    bool `json:"input,omitempty"`
	QueueEdit                bool `json:"queue_edit,omitempty"`
	QueueSendNow             bool `json:"queue_send_now,omitempty"`
	Assistant                bool `json:"assistant,omitempty"`
	RemoteAgent              bool `json:"remote_agent,omitempty"`
	SupervisionPolicy        bool `json:"supervision_policy,omitempty"`
	SupervisionPolicyRotates bool `json:"supervision_policy_rotates,omitempty"`
	InboxPolicy              bool `json:"inbox_policy,omitempty"`
	GuestIsolation           bool `json:"guest_isolation,omitempty"`
	AssistantEnvironment     bool `json:"assistant_environment,omitempty"`
	AssistantWriteBoundary   bool `json:"assistant_write_boundary,omitempty"`
	AssistantWriteProfiles   bool `json:"assistant_write_profiles,omitempty"`
	Execution                bool `json:"execution,omitempty"`
	Modes                    bool `json:"modes,omitempty"`
	Model                    bool `json:"model,omitempty"`
	Models                   bool `json:"models,omitempty"`
	Check                    bool `json:"check,omitempty"`
	Resume                   bool `json:"resume,omitempty"`
	KeepAlways               bool `json:"keep_always,omitempty"`
	Seen                     bool `json:"seen,omitempty"`
	Archive                  bool `json:"archive,omitempty"`
	Readonly                 bool `json:"readonly,omitempty"`
	BackendWorkspaceRoot     bool `json:"backend_workspace_root,omitempty"`
	SameKind                 bool `json:"same_kind,omitempty"`
	Workspaces               bool `json:"workspaces,omitempty"`
	History                  bool `json:"history,omitempty"`
	BinaryUpdate             bool `json:"binary_update,omitempty"`
	VerifySession            bool `json:"verify_session,omitempty"`
	ResolveCall              bool `json:"resolve_call,omitempty"`
	DriverSPI                bool `json:"driver_spi,omitempty"`
}

// HelloResponse is the node → runtime reply to runtime.hello.
type HelloResponse struct {
	Protocol     int          `json:"protocol"`
	NodeVersion  string       `json:"node_version,omitempty"`
	Hub          *bool        `json:"hub,omitempty"`
	Features     []string     `json:"features,omitempty"`
	KeepSessions []string     `json:"keep_sessions,omitempty"`
	Update       *UpdateOffer `json:"update,omitempty"`
}

// HubConnected reports whether the node indicated a live hub connection.
// Older nodes omit the hub field, which defaults to true.
func (r HelloResponse) HubConnected() bool {
	if r.Hub == nil {
		return true
	}
	return *r.Hub
}

// HasFeature reports whether feature is present in r.Features.
func (r HelloResponse) HasFeature(feature string) bool {
	for _, f := range r.Features {
		if f == feature {
			return true
		}
	}
	return false
}

// UpdateOffer describes a runtime package update offered by the node.
type UpdateOffer struct {
	Name    string `json:"name"`
	Hash    string `json:"hash"`
	Version string `json:"version,omitempty"`
}

// RuntimeHubEvent is the payload of a node → runtime runtime.hub notification.
type RuntimeHubEvent struct {
	Connected *bool `json:"connected,omitempty"`
}

// RuntimeDrivenEvent is the payload of a node → runtime runtime.driven notification.
type RuntimeDrivenEvent struct {
	SessionID string `json:"session_id"`
}

// RuntimeKeepEvent is the payload of a node → runtime runtime.keep notification.
type RuntimeKeepEvent struct {
	Sessions []string `json:"sessions"`
}

// SessionRow is one session snapshot entry sent in runtime.sessions.
type SessionRow struct {
	SessionID        string               `json:"session_id"`
	Title            string               `json:"title,omitempty"`
	CWD              string               `json:"cwd,omitempty"`
	Status           string               `json:"status,omitempty"`
	Agent            string               `json:"agent,omitempty"`
	AgentLabel       string               `json:"agent_label,omitempty"`
	Model            string               `json:"model,omitempty"`
	UpdatedAt        string               `json:"updated_at,omitempty"`
	StartedAt        string               `json:"started_at,omitempty"`
	LastText         string               `json:"last_text,omitempty"`
	Rev              int64                `json:"rev,omitempty"`
	SpaceID          string               `json:"space_id,omitempty"`
	SpaceName        string               `json:"space_name,omitempty"`
	WorkspaceID      string               `json:"workspace_id,omitempty"`
	Launcher         string               `json:"launcher,omitempty"`
	PermissionMode   DriverPermissionMode `json:"permission_mode,omitempty"`
	Effort           DriverEffortLevel    `json:"effort,omitempty"`
	Starting         bool                 `json:"starting,omitempty"`
	StartError       string               `json:"start_error,omitempty"`
	StartedByPersona bool                 `json:"started_by_persona,omitempty"`
	IsSubagent       bool                 `json:"is_subagent,omitempty"`
	ParentSessionID  string               `json:"parent_session_id,omitempty"`
	Archived         bool                 `json:"archived,omitempty"`
	Deleted          bool                 `json:"deleted,omitempty"`
}

// SessionsEvent is the payload of a runtime.sessions notification.
type SessionsEvent struct {
	Sessions            []SessionRow `json:"sessions"`
	UnlistedTranscripts []string     `json:"unlisted_transcripts,omitempty"`
}

// SessionItem is one strongly typed transcript item sent in session.items.
type SessionItem struct {
	ID          string          `json:"id,omitempty"`
	Seq         int64           `json:"seq,omitempty"`
	Kind        string          `json:"kind,omitempty"`
	Role        string          `json:"role,omitempty"`
	Text        string          `json:"text,omitempty"`
	Timestamp   string          `json:"ts,omitempty"`
	ClientMsgID string          `json:"client_msg_id,omitempty"`
	ToolName    string          `json:"tool_name,omitempty"`
	ToolUseID   string          `json:"tool_use_id,omitempty"`
	ToolInput   json.RawMessage `json:"tool_input,omitempty"`
	IsError     bool            `json:"is_error,omitempty"`
	Lazy        bool            `json:"lazy,omitempty"`
	FullSize    int             `json:"full_size,omitempty"`
}

// SessionItemsEvent is the payload of a session.items notification.
type SessionItemsEvent struct {
	SessionID string        `json:"session_id"`
	Items     []SessionItem `json:"items"`
	History   string        `json:"history,omitempty"`
	// FromSeq is the continuation cursor. It is a pointer so an explicit zero
	// survives serialization: the node treats "from_seq":0 as a reset of the
	// pushed cursor (server/internal/node/runtimes_events.go). nil omits the
	// key; use Ptr(0) to send the reset.
	FromSeq   *int  `json:"from_seq,omitempty"`
	ToSeq     int64 `json:"to_seq"`
	MoreAfter bool  `json:"more_after,omitempty"`
	Update    bool  `json:"update,omitempty"`
}

// Ptr returns a pointer to v. It makes explicit-zero optional fields such as
// SessionItemsEvent.FromSeq representable: Ptr(0) serializes as 0 while a nil
// pointer omits the key.
func Ptr[T any](v T) *T { return &v }

// SessionDeltaEvent is the payload of a session.delta notification.
type SessionDeltaEvent struct {
	SessionID string `json:"session_id"`
	Text      string `json:"text"`
}

// SendImage is an image attachment carried on session.send.
type SendImage struct {
	Mime string `json:"mime"`
	Data string `json:"data"`
	Name string `json:"name,omitempty"`
}

// SendRequest is the strongly typed node → runtime payload for session.send and session.send_unseen.
// Its fields mirror every key the node puts on the wire in
// server/internal/node/assistant_runtime.go (the turn map and the origin /
// inbox / guest blocks). Fields this SDK version does not model are preserved
// verbatim in RawParams.
type SendRequest struct {
	SessionID               string               `json:"session_id"`
	Text                    string               `json:"text,omitempty"`
	Images                  []SendImage          `json:"images,omitempty"`
	ClientMsgID             string               `json:"client_msg_id,omitempty"`
	Steer                   bool                 `json:"steer,omitempty"`
	Assistant               bool                 `json:"assistant,omitempty"`
	Context                 string               `json:"context,omitempty"`
	Mode                    DriverPermissionMode `json:"mode,omitempty"`
	MemoryDir               string               `json:"memory_dir,omitempty"`
	SupervisionInstructions *string              `json:"supervision_instructions,omitempty"`
	A2AWakeOnSend           bool                 `json:"a2a_wake_on_send,omitempty"`

	// Env is the environment the node prepared for this turn (assistant,
	// inbox and guest leases). Nil when the node sends none.
	Env map[string]string `json:"env,omitempty"`
	// Model and Effort are the turn's explicit selection; empty means the
	// launcher default applies.
	Model  string            `json:"model,omitempty"`
	Effort DriverEffortLevel `json:"effort,omitempty"`

	// Origin is the turn's source ("inbox" for an Inbox follow-up); empty for
	// a normal send. OriginToken is the one-time attestation token the node
	// issues for an inbox worker restart.
	Origin      string `json:"origin,omitempty"`
	OriginToken string `json:"origin_token,omitempty"`
	// InboxPolicy restricts an inbox-originated turn; present only with Origin "inbox".
	InboxPolicy *InboxPolicy `json:"inbox_policy,omitempty"`

	// GuestPolicy is the isolation policy for a guest turn and GuestToken the
	// one-time attestation token for its worker.
	GuestPolicy *GuestPolicy `json:"guest_policy,omitempty"`
	GuestToken  string       `json:"guest_token,omitempty"`

	// RestartWorker tells the runtime its worker must be restarted or
	// re-attested before the turn runs (origin change, policy rotation).
	RestartWorker bool `json:"restart_worker,omitempty"`

	// Agent-specific Antigravity turn fields. Channel is the per-account
	// isolated pool spec the node builds in agyChannelSpec; it is an object on
	// the wire, never a bare string.
	Channel       *ChannelSpec      `json:"channel,omitempty"`
	NativeChannel bool              `json:"native_channel,omitempty"`
	Orchestrator  *SendOrchestrator `json:"orchestrator,omitempty"`

	// Assistant write boundary / profile fields.
	AssistantWriteBoundary   bool     `json:"assistant_write_boundary,omitempty"`
	AssistantSandbox         []string `json:"assistant_sandbox,omitempty"`
	AssistantWriteGeneration int64    `json:"assistant_write_generation,omitempty"`

	// RawParams is the complete original node payload. It is populated on
	// decode as an escape hatch for fields not modeled above and is never
	// serialized back by ordinary JSON marshaling.
	RawParams json.RawMessage `json:"-"`
}

// UnmarshalJSON decodes the strong fields and retains the full raw payload.
func (r *SendRequest) UnmarshalJSON(data []byte) error {
	type plain SendRequest // avoid recursing into UnmarshalJSON
	var decoded plain
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*r = SendRequest(decoded)
	r.RawParams = append(json.RawMessage(nil), data...)
	return nil
}

// InboxPolicy is the node-forwarded policy for an inbox-originated turn,
// mirroring server/internal/node.inboxRuntimePolicy.
type InboxPolicy struct {
	DenyReadPaths     []string `json:"deny_read_paths,omitempty"`
	ForbidElicitation bool     `json:"forbid_elicitation"`
	ForceCommandAsk   bool     `json:"force_command_ask"`
}

// GuestPolicy is the node-forwarded isolation policy for a guest turn,
// mirroring server/internal/node.guestRuntimePolicy.
type GuestPolicy struct {
	Kind              string   `json:"kind,omitempty"`
	Tools             []string `json:"tools"`
	Cwd               string   `json:"cwd"`
	StripBuiltinTools bool     `json:"strip_builtin_tools"`
	IsolateOwnerSetup bool     `json:"isolate_owner_setup"`
}

// ChannelSpec is the isolated Antigravity channel routing and credential
// descriptor the node forwards as "channel" on session.send (and session.start).
// It mirrors server/internal/node.agyChannelSpec exactly: each
// (id, auth_mode, rev) runs in its own isolated ACP process pool, and Env
// carries that channel's environment. The node always emits an object; a
// native OAuth pool with no spec omits the key and sets native_channel instead.
type ChannelSpec struct {
	ID       string            `json:"id"`
	AuthMode string            `json:"auth_mode"`
	Rev      string            `json:"rev,omitempty"`
	Env      map[string]string `json:"env,omitempty"`
}

// SendOrchestrator is the Antigravity orchestrator configuration forwarded on
// session.send, mirroring server/internal/proto.OrchestratorConfig.
type SendOrchestrator struct {
	Planner  string `json:"planner,omitempty"`
	Executor string `json:"executor,omitempty"`
}

// SendResult is the runtime → node reply for session.send and session.send_unseen.
type SendResult struct {
	OK           bool `json:"ok"`
	Queued       bool `json:"queued,omitempty"`
	ContextReset bool `json:"context_reset,omitempty"`
}

// SendErrorData is the optional structured RPCError.Data on a failed session.send.
type SendErrorData struct {
	Delivered string `json:"delivered,omitempty"`
}

// DriverDescriptorResult is the reply to driver.descriptor.
type DriverDescriptorResult struct {
	Descriptor DriverDescriptor `json:"descriptor"`
}

// DriverDescriptorChangedEvent is the payload of driver.descriptor.changed.
type DriverDescriptorChangedEvent struct {
	Descriptor DriverDescriptor `json:"descriptor"`
}

// DriverHealthRequest is the optional request payload for driver.health.
type DriverHealthRequest struct {
	Launcher string `json:"launcher,omitempty"`
	CWD      string `json:"cwd,omitempty"`
}

// DriverHealthResult is the reply to driver.health.
type DriverHealthResult struct {
	OK      bool   `json:"ok"`
	Version string `json:"version,omitempty"`
	Detail  string `json:"detail,omitempty"`
	Error   string `json:"error,omitempty"`
	Code    string `json:"code,omitempty"`
}

// DriverModelsRequest is the optional request payload for driver.models.
type DriverModelsRequest struct {
	Launcher string `json:"launcher,omitempty"`
	Refresh  bool   `json:"refresh,omitempty"`
}

// DriverModelInfo describes one model returned by driver.models.
type DriverModelInfo struct {
	ID            string              `json:"id"`
	Name          string              `json:"name,omitempty"`
	Efforts       []DriverEffortLevel `json:"efforts,omitempty"`
	DefaultEffort DriverEffortLevel   `json:"default_effort,omitempty"`
	ContextWindow int                 `json:"context_window,omitempty"`
}

// DriverModelsResult is the reply to driver.models.
type DriverModelsResult struct {
	Models       []DriverModelInfo `json:"models"`
	DefaultModel string            `json:"default_model,omitempty"`
	Locked       bool              `json:"locked,omitempty"`
}

// DriverInvokeRequest is the optional request payload for driver.invoke.
type DriverInvokeRequest struct {
	Model     string            `json:"model,omitempty"`
	Prompt    string            `json:"prompt"`
	System    string            `json:"system,omitempty"`
	Effort    DriverEffortLevel `json:"effort,omitempty"`
	MaxTokens int               `json:"max_tokens,omitempty"`
	TimeoutMS int               `json:"timeout_ms,omitempty"`
}

// DriverInvokeResult is the reply to driver.invoke.
type DriverInvokeResult struct {
	OK    bool   `json:"ok"`
	Model string `json:"model,omitempty"`
	Text  string `json:"text,omitempty"`
	Error string `json:"error,omitempty"`
	Code  string `json:"code,omitempty"`
}

// DriverTakeoverAction selects prepare or commit for driver.takeover.
type DriverTakeoverAction string

const (
	DriverTakeoverPrepare DriverTakeoverAction = "prepare"
	DriverTakeoverCommit  DriverTakeoverAction = "commit"
)

// DriverTakeoverRequest is the optional request payload for driver.takeover.
type DriverTakeoverRequest struct {
	Action    DriverTakeoverAction `json:"action"`
	SessionID string               `json:"session_id"`
	CWD       string               `json:"cwd,omitempty"`
	Token     string               `json:"token,omitempty"`
}

// DriverTakeoverResult is the reply to driver.takeover.
type DriverTakeoverResult struct {
	OK        bool   `json:"ok"`
	SessionID string `json:"session_id,omitempty"`
	Token     string `json:"token,omitempty"`
	Error     string `json:"error,omitempty"`
	Code      string `json:"code,omitempty"`
}
