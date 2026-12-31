package node

// Runtimes (docs/integrations/runtimes.md; wire in docs/protocol/protocol.md "Runtime ↔ node"): agent runtimes without
// a terminal that keep their own sessions — DSH's Web plugin first (docs/integrations/dsh.md) — connect to
// ~/.persona/runtime.sock and feed sessions, status and interactions into this node. They are not internal/host
// engines (which own panes): a runtime has no panes, reports its own sessions/content and runs beside the machine's
// engine. Every runtime speaks one protocol, so a new one needs no code here. The wire is hub↔node JSON lines
// (internal/rpc) on a long-lived conn: the runtime pushes session lists, watched items and live text and asks the
// phone via interaction.create; the node sends every session.* call for a session it lists. Hub and apps see ordinary
// sessions and interactions.

import (
	"cmp"
	"context"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexclaims"
	"github.com/nwverse/persona/server/internal/node/agentexec/remotedriver"
	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/writeboundary"
)

// RuntimeProtocol is the runtime wire's version, answered to runtime.hello; it grows only for changes old runtimes misread.
const RuntimeProtocol = 1

// RuntimeSocketPath is where runtimes reach the node.
func RuntimeSocketPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(identity.SocketDir(home), "runtime.sock")
}

// runtimeCallTimeout bounds one node → runtime call; a history page of a long session is the slow one.
var runtimeCallTimeout = 30 * time.Second

// runtimeSendCallTimeout bounds a call to h that may have to start the session's agent first.
func runtimeSendCallTimeout(h *runtimeConn) time.Duration {
	return cmp.Or(h.traits().coldCall, runtimeCallTimeout)
}

// runtimeAgent is what the agent behind a connection does otherwise than the runtime protocol says. The connection's
// hello settles it (runtimeConn.runs), so a call on the connection asks this and never which agent it is.
type runtimeAgent interface {
	traits() runtimeTraits
	// launcher is the launcher of the connection's own that runs one it does not offer; false when none does.
	launcher(n *Node, name string) (string, bool)
	// modelEffort is the model and effort the agent takes for the ones picked.
	modelEffort(n *Node, launcher, model, effort string) (string, string)
	// readonlyOffer is the sandbox the hello reply hands over for read-only sessions; false when there can be none.
	readonlyOffer(n *Node) ([]string, bool)
	// startOptions adds to session.start's params what the agent takes beside the protocol's own, for session (or the one
	// the start names or continues).
	startOptions(ctx context.Context, n *Node, h *runtimeConn, p runtimeStartParams, session string, readonly bool, params map[string]any) (startAccount, error)
	// recordStart keeps what the agent itself forgets of a session it started.
	recordStart(n *Node, h *runtimeConn, s *proto.Session, p runtimeStartParams, start recordwire.AcceptedStart)
	// limitTurn adds to req the account a session runs on and what keeps it from writing.
	limitTurn(ctx context.Context, n *Node, h *runtimeConn, session, launcher string, req *agentexec.SendRequest, forceRO, setChannel bool) error
	// compose adds to a message what the agent has to be told of the session with each one. model: the one picked for it.
	compose(n *Node, h *runtimeConn, session, model string, req *agentexec.SendRequest)
	// describe adds to a session's info what its row, or the node, knows beside the runtime protocol.
	describe(n *Node, h *runtimeConn, id string, row *proto.Session, conv, rootDir string, summary *proto.SwarmSummary, info map[string]any)
	// refusedAuto: err says that the agent has no auto mode here.
	refusedAuto(err error) bool
	// keepsText: a session's live text does not go to the hub now.
	keepsText(n *Node, h *runtimeConn, session string) bool
	// callError is err as the manager reads it: older agents do not say that nothing was delivered.
	callError(err error, launcher string) error
	// listed looks at the rows of a list the connection pushed.
	listed(n *Node, h *runtimeConn, rows []proto.Session)
}

// runtimeTraits are the facts about an agent that a call decides by. The zero value is a runtime that has none of them.
type runtimeTraits struct {
	coldCall         time.Duration // bounds a call that may start the agent first; 0: runtimeCallTimeout
	readonlySandbox  bool          // a sandbox of the node's keeps its read-only sessions from writing
	isolatesVisitors bool          // it runs a visitor's session in isolation or not at all
	autoMayBypass    bool          // a start in auto mode may run in bypass instead, and says so
	localStore       bool          // it starts in this computer's directories and lists the conversations its CLI keeps here
	companionHost    string        // the start host it serves beside its own runtime id
	companionSteer   bool          // the companion owns the active prompt: a follow-up steers natively without an interrupt
	orchestrator     bool          // it takes an Orchestrator model
	idleCompacts     bool          // the node has it compact an idle session before the next message
	confirmsModes    bool          // it answers a mode change with the mode the session is in, which the node keeps
	plansHere        bool          // the node applies the mode an approved plan asked for
	mcpAhead         bool          // its sessions' MCP tools are looked up before a turn
	stopMarks        bool          // the node marks its stopped sessions until their next message
	sendNowUnmarks   bool          // sending a queued message now ends that mark too
	writeProfile     bool          // it holds the main conversation to a write profile of the node's
}

// startAccount is the account a start runs on: scope and session name its lease until the runtime says its session's id.
type startAccount struct {
	scope, session string
	sandboxed      bool // the session cannot write
}

// runs is the agent h runs, chosen when the node accepted its hello; before that a plain runtime.
func (h *runtimeConn) runs() runtimeAgent {
	if h == nil {
		return plainRuntime{}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.runsLocked()
}

// runsLocked is runs for a caller that holds h.mu.
func (h *runtimeConn) runsLocked() runtimeAgent {
	if h.agentRun == nil {
		return plainRuntime{}
	}
	return h.agentRun
}

// acceptHello keeps what h says about itself and chooses its agent by it. Whether h is a daemon's is known by then: it is
// set when the connection is made. Callers hold h.mu.
func (h *runtimeConn) acceptHello(hello runtimeHello) {
	h.hello, h.agentRun = hello, runtimeAgentFor(hello, h.daemon == "")
}

// runtimeAgentFor chooses the agent of a connection by the agent its hello names, else by its runtime id. here is
// whether it connected to this node's socket; where it runs and what it lists are facts of the agent chosen.
func runtimeAgentFor(hello runtimeHello, here bool) runtimeAgent {
	facts := agyHelloFacts(hello, here)
	switch cmp.Or(hello.Agent, hello.Runtime) {
	case agyAgent:
		return agyRuntimeOf(hello, facts)
	case cursorAgent:
		facts.confirmsModes = true
		return cursorRuntime{plainRuntime{facts}}
	}
	return plainRuntime{facts}
}

func (h *runtimeConn) traits() runtimeTraits { return h.runs().traits() }

// plainRuntime is a runtime the protocol says everything about.
type plainRuntime struct{ facts runtimeTraits }

func (r plainRuntime) traits() runtimeTraits                      { return r.facts }
func (plainRuntime) launcher(_ *Node, name string) (string, bool) { return name, false }
func (plainRuntime) modelEffort(_ *Node, _, model, effort string) (string, string) {
	return model, effort
}
func (plainRuntime) readonlyOffer(*Node) ([]string, bool)                                { return nil, true }
func (plainRuntime) callError(err error, _ string) error                                 { return err }
func (plainRuntime) listed(*Node, *runtimeConn, []proto.Session)                         {}
func (plainRuntime) compose(*Node, *runtimeConn, string, string, *agentexec.SendRequest) {}
func (plainRuntime) describe(*Node, *runtimeConn, string, *proto.Session, string, string, *proto.SwarmSummary, map[string]any) {
}
func (plainRuntime) refusedAuto(error) bool                     { return false }
func (plainRuntime) keepsText(*Node, *runtimeConn, string) bool { return false }
func (plainRuntime) recordStart(*Node, *runtimeConn, *proto.Session, runtimeStartParams, recordwire.AcceptedStart) {
}

func (plainRuntime) startOptions(_ context.Context, _ *Node, h *runtimeConn, p runtimeStartParams, _ string, _ bool, _ map[string]any) (startAccount, error) {
	if !p.Orchestrator.Empty() {
		return startAccount{}, errRuntimeUnsupported(h.label(), "Orchestrator")
	}
	return startAccount{}, nil
}

func (plainRuntime) limitTurn(ctx context.Context, _ *Node, _ *runtimeConn, _, _ string, req *agentexec.SendRequest, forceRO, _ bool) error {
	if forceRO {
		req.EnforceReadonly = true
	}
	_, err := runtimeextras.AgyNativeMigrateChannel(ctx, false, false, nil)
	return err
}

// runtimeIDRe: runtime ids and the session ids a runtime may use. Wider than validID (DSH names them session-<uuid>), never a path.
var runtimeIDRe = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

// runtimeHello is what a runtime says about itself first.
type runtimeHello struct {
	// Runtime is the runtime's id ("dsh"): its sessions' default agent and space kind.
	Runtime string `json:"runtime"`
	// Name is what the apps call it ("DSH"): its sessions' agent_label, the text of errors about them. Default: Runtime.
	Name string `json:"name,omitempty"`
	// Agent is the agent its sessions run, when it is not the runtime itself (a runtime hosting Claude Code).
	Agent   string `json:"agent,omitempty"`
	Version string `json:"version,omitempty"`
	// Instance identifies the process behind the connection (the SDK makes one per runtime); a reconnect says the same
	// while another process with the same runtime id is refused (runtime_conflict). Empty from older runtimes.
	Instance         string `json:"instance,omitempty"`
	CompanionSource  string `json:"companion_source,omitempty"`
	CompanionHash    string `json:"companion_hash,omitempty"`
	CompanionVersion string `json:"companion_version,omitempty"`
	// DataDir is the CLI data directory the runtime runs its agent with (the agy companion dir); it distinguishes an
	// external agy companion on its own account from another (localAgyAccount). Empty from older/non-CLI runtimes.
	DataDir string `json:"data_dir,omitempty"`
	// Launcher, when set, is offered in the new-session form; session.start with it goes to this runtime.
	Launcher string `json:"launcher,omitempty"`
	// LauncherModel is what the form shows next to the launcher (e.g. the runtime's default model).
	LauncherModel string `json:"launcher_model,omitempty"`
	// Launchers are more form entries, each with its agent and models (a multi-agent runtime such as Paseo); runtime.launchers replaces them later.
	Launchers []runtimeLauncher `json:"launchers,omitempty"`
	// HostPIDs names local desktop host processes (e.g. Antigravity Desktop language_server) managed as siblings so child tools/shells pass OS-lineage A2A verification.
	HostPIDs []int `json:"host_pids,omitempty"`
	// Package is the code the node can keep up to date (runtimepkg; docs/integrations/runtimes.md "Auto-update"); a different hash offers an update.
	Package *struct {
		Name string `json:"name"`
		Hash string `json:"hash"`
	} `json:"package,omitempty"`
	Caps struct {
		CheckIdle bool `json:"check_idle"`
		Start     bool `json:"start"`
		Send      bool `json:"send"`
		// Steer: session.send accepts steer: true to steer a running turn mid-turn instead of queueing.
		Steer           bool `json:"steer"`
		Interrupt       bool `json:"interrupt"`
		Rename          bool `json:"rename"`
		Close           bool `json:"close"`
		ReversibleClose bool `json:"reversible_close,omitempty"`
		Rewind          bool `json:"rewind"`
		Fork            bool `json:"fork"`
		Input           bool `json:"input"` // session.input types one line into a particular waiting command
		QueueEdit       bool `json:"queue_edit"`
		QueueSendNow    bool `json:"queue_send_now"`
		// Assistant: its launcher may run the Persona assistant (assistant_runtime.go; docs/integrations/runtimes.md "Assistant").
		Assistant bool `json:"assistant"`
		// RemoteAgent: the assistant runtime runs remotely (cloud API / extension backend) without local filesystem
		// tools; node exposes memory_read/memory_write MCP tools and enforces confirm-writes posture.
		RemoteAgent bool `json:"remote_agent"`
		// StandingMemory: local runtime reads MEMORY.md into its per-session system layer.
		StandingMemory bool `json:"standing_memory,omitempty"`
		// TaskInstructions: session.start accepts task_instructions on a dedicated system-rule channel.
		TaskInstructions bool `json:"task_instructions,omitempty"`
		// SupervisionPolicy: manager-owned supervision_instructions on its own policy channel (separate from user
		// messages) on start/send; a nonempty policy it cannot apply fails closed (#11173).
		SupervisionPolicy bool `json:"supervision_policy"`
		// SupervisionPolicyRotates: a changed policy moves to a new native session with no model-side context (OpenCode
		// 2.x keeps only creation-time instructions); node resends full context plus compaction recovery.
		SupervisionPolicyRotates bool `json:"supervision_policy_rotates,omitempty"`
		// OpeningRecord: takes the opening parameter beside supervision_instructions (nodeassistant.RuntimeOpening).
		OpeningRecord bool `json:"opening_record,omitempty"`
		// InboxPolicy: the built-in companion enforces Persona Inbox origin attestation/isolation before tools/turns on origin:inbox.
		InboxPolicy bool `json:"inbox_policy,omitempty"`
		// GuestIsolation: verified runtime enforces Guest isolation (stripped tools, isolated setup, strict MCP allowlist,
		// clean teardown) for guest conversations such as meeting.room (#20011). Opt-in; default false.
		GuestIsolation bool `json:"guest_isolation,omitempty"`
		// RouterIsolation: runtime enforces router session isolation (empty builtin_tools, default permission_mode,
		// and explicit router_isolated confirmation on session.start/session.send). Opt-in; default false.
		RouterIsolation bool `json:"router_isolation,omitempty"`
		// AssistantEnvironment: the local runtime applies the generic Assistant env (session-scoped gate proxy
		// addresses, never Auth credentials/raw sockets) only to dedicated Assistant workers and replacements.
		AssistantEnvironment   bool `json:"assistant_environment"`
		AssistantWriteBoundary bool `json:"assistant_write_boundary,omitempty"`
		AssistantWriteProfiles bool `json:"assistant_write_profiles,omitempty"`
		EnforceReadonly        bool `json:"enforce_readonly,omitempty"`
		// ChannelScope reports whether the runtime isolates ACP pools by channel.scope without superseding peers.
		ChannelScope bool `json:"channel_scope,omitempty"`
		// Execution reports the actual per-session execution environment via session.execution.
		Execution bool `json:"execution"`
		// Modes: the phone's permission mode and effort for its sessions go to it (session.modes).
		Modes bool `json:"modes"`
		// Model permits session.modes model changes. Models provides live launchers.models discovery.
		Model  bool `json:"model"`
		Models bool `json:"models"`
		// Check performs the launcher availability probe in the runtime's authenticated context.
		Check bool `json:"check"`
		// Resume: session.start with resume takes a Claude session it does not have over, under that id (the machine's engine continuing it, runtimecontrol.go).
		Resume bool `json:"resume"`
		// KeepAlways: it keeps no session rule and asks the hub to remember "Always allow" (#3974), so permission cards that
		// offer always get the node key; a runtime with its own rule (opencode/Paseo) does not say it.
		KeepAlways bool `json:"keep_always"`
		// Seen: session.seen goes to it when the user saw one of its sessions in Persona (#6299) to clear its own unread mark.
		Seen bool `json:"seen"`
		// Archive: session.archive/unarchive go to it for its reversible archive (archive.go).
		Archive bool `json:"archive"`
		// Readonly: a plan-mode session.start starts read-only or is refused readonly_unsupported; never falls back to a writable provider (#3238).
		Readonly             bool `json:"readonly"`
		BackendWorkspaceRoot bool `json:"backend_workspace_root"`
		// SameKind: starts run only its own launchers (#8140); an unknown agent_type is refused launcher_kind_missing instead of
		// another kind, and a missing launcher returns as shell_launcher as before (Cindy; runtimes_samekind.go).
		SameKind bool `json:"same_kind"`
		// Workspaces: it keeps/pushes workspaces and makes worktrees (runtime.workspaces; workspace.prepare/create; runtimeworkspaces.go).
		Workspaces bool `json:"workspaces"`
		// History: sessions.history goes to it (its driver listHistory) for active and inactive sessions in a window (sessions_history.go).
		History bool `json:"history"`
		// BinaryUpdate: runtime.binary_update replaces the CLI binary path in place so new sessions use it while active turns finish on old workers (#21106).
		BinaryUpdate bool `json:"binary_update,omitempty"`
		// VerifySession: session.verify checks on demand whether a session is active, closing the Turn-1 polling gap and revoking archived/deleted sessions immediately.
		VerifySession bool `json:"verify_session,omitempty"`
		ProbeOwner    bool `json:"probe_owner,omitempty"`
		// ResolveCall: session.resolve_call correlates an active tool call to one live session when MCP _meta/OS env is unavailable; fails closed on zero/multiple matches.
		ResolveCall bool `json:"resolve_call,omitempty"`
		DriverSPI   bool `json:"driver_spi,omitempty"` // W7 driver.* namespace (invoke/usage/checkpoint/restore)
	} `json:"caps"`
	// CodexClaims are the Codex app-server instances the runtime serves itself, which the node leaves to it
	// (codex_instance_claims.go): a runtime on the socket's, never a daemon's.
	CodexClaims []codexclaims.Claim         `json:"codex_claims,omitempty"`
	Driver      *proto.DriverDescriptorWire `json:"driver,omitempty"` // optional W7 driver descriptor block
}

// runtimeConn is one connected runtime.
type runtimeConn struct {
	serial    int
	peer      *rpc.Peer
	readSched runtimereg.ReadGate // per-runtime foreground read/watch priority over bulk backfill

	mu sync.Mutex
	// drop ends the connection (RuntimeHost.serve's); nil in tests that make connections by hand.
	drop        func()
	hello       runtimeHello
	driverHello remotedriver.NodeHello    // hello with this connection's own driver, set with it under runtimeRegistry.mu and mu
	toolLists   nodeassistant.ListedTools // what its conversations' MCP servers advertise (mcp_tools_changes.go)
	ready       bool                      // runtime.hello arrived
	sessions    []proto.Session           // its last runtime.sessions
	sessionsGen atomic.Uint64             // incremented on each runtime.sessions delivery; guards stale local cache clears
	// observedModes suppresses unchanged observed_mode reports, read only by this connection's event loop.
	observedModes runtimeextras.ModeBaseline
	// sessionsListed is true once this connection has pushed its first runtime.sessions list.
	// Before that arrives (for example while a freshly started runtime scans disk), absence from
	// runtimeRegistry.owner/known cannot prove a runtime session is gone.
	sessionsListed   bool
	assistantPIDs    map[string]int
	assistantProcIDs map[string]osproc.ProcIdentity
	attestedPIDs     map[string]attestedWorker
	// drivenTold: sessions this connection was told the hub started through another runtime (runtime.driven).
	drivenTold map[string]bool
	// What its list said beyond the rows the apps see: the terminal pane a session runs in (pane_id: the extension of a
	// pi in a herdr pane, pi.go), how the terminal engine resumes one it lists offline (resume_argv), the Claude
	// session whose transcript holds a session's conversation (transcript: a runtime running Claude Code through its
	// SDK, Paseo; runtimetranscript.go), the Codex thread a session's conversation is (codex_thread: a runtime running
	// Codex, Paseo; runtimecodex.go), the Antigravity conversation a session runs (agy_conversation: a runtime running
	// Antigravity CLI, Paseo; runtimeagy.go), and the Claude sessions that conversation ran in before it
	// (earlier_transcripts: a T3 Code thread whose provider thread was replaced; runtimetranscript.go).
	panes       map[string]string
	resume      map[string][]string
	transcripts map[string]string
	earlier     map[string][]string
	// held: the background tasks it still holds for a session whose conversation is a transcript, once its turn is over
	// (background_held: a T3 Code thread after Stop, #31310; runtimetranscript.go).
	held map[string][]string
	// stopCauses are stop causes observed for runtime-owned sessions Persona did not start. They stay on this
	// connection: such sessions have no node session record (see record.Store), and a reconnect loses this observation.
	stopCauses map[string]proto.StopCause
	// closed tracks sessions whose session.close RPC already succeeded on this connection until a post-close
	// runtime.sessions snapshot removes or marks them offline/archived (bridging debounced or in-flight pre-close lists).
	closed   map[string]bool
	closeGen map[string]uint64
	// pendingPlanModes records approved plan target modes awaiting post-apply mode.set confirmation from the runtime.
	pendingPlanModes map[string]pendingPlanMode
	codexThreads     map[string]string
	agyConversations map[string]string
	// agyPaneBackground holds running tasks projected for a live terminal when the ACP row hides them.
	agyPaneBackground map[string][]proto.BackgroundTask
	// agyNative: the rows whose conversation Persona neither started nor continued, as the last list said
	// (agy_native, agyexited.go). An older companion says nothing, and none is.
	agyNative    map[string]bool
	agyACPActive map[string]bool
	agyACPPIDs   map[string]int
	agyPreviews  map[string]agyPreview
	// inputWaits is bound to this connection, guarded by runtimeRegistry.mu.
	inputWaits map[runtimeInputKey]*runtimeInputWait
	// workspaces are its own workspaces as its last runtime.workspaces said (caps.workspaces, runtimeworkspaces.go);
	// workspacesSaid marks that it said them, so a workspace missing now is gone.
	workspaces     []runtimeWorkspace
	workspacesSaid bool
	// pools are its worker pools as its last runtime.pools said (runtimeunlisted.go).
	pools []runtimereg.PoolReport
	// daemon is its id in daemons.json when the node dialed it (daemons.go), "" for a socket runtime.
	daemon string
	// builtinAgy is true only when registerRuntime verified this conn matches the built-in Antigravity companion it spawned (agybridge.go).
	builtinAgy bool
	// localAgy is true only when registerRuntime verified this external agy companion is, for model.run, the node's own
	// local agy sign-in (localAgyAccount), so model.run may answer for its launcher with the node's agy.
	localAgy bool
	// updateOnly is true when an outdated external agy companion advertising a self-updatable package completed an
	// update-only hello without registering: it may fetch updatePackage via runtime.package while events are ignored and other RPCs refused.
	updateOnly    bool
	updatePackage string
	updateRuntime string
	writes        nodeassistant.RuntimeWrites
	// pid is the process at the other end of the socket; 0 when unknown (daemon link, Orca bridge, non-disclosing system).
	// An assistant runtime vouches for descendants' MCP servers (mcpAssistantOf); hostPIDs records verified sibling desktop PIDs.
	pid            int
	procID         osproc.ProcIdentity
	proc           nodekit.RuntimeProcess // pid and its parents, as it connected
	sameUser       bool                   // the process at the other end of the runtime socket runs as this node's user
	hostPIDs       []int
	hostProcIDs    map[int]osproc.ProcIdentity
	sessionPIDs    map[int]string              // live worker PID -> session ID (reported via runtime.session_pids)
	sessionProcIDs map[int]osproc.ProcIdentity // OS start identity per session worker PID (anti-reuse)
	// superseded is true once a newer runtime.hello of the same runtime replaced this conn as stale (guarded by runtimeRegistry.mu).
	superseded                                        bool
	acceptedAt                                        time.Time
	profileGen                                        uint64
	agySandboxSent, helloReplied, enforceReadonlySent bool
	capGen                                            uint64
	agentRun                                          runtimeAgent // what hello chose (runtimeAgentFor), stored with it
	// Per-connection ordered runtime.hub delivery state (guarded by h.mu). hubHolders counts in-flight hellos gating
	// notifications between registerRuntime and the hello-reply write (rpc.AfterReply), so hub events never precede the reply.
	hubHolders       int
	hubNotifying     bool     // true while this connection's drainHubNotifications goroutine is active
	hubStateInit     bool     // true once hello reply or a runtime.hub push recorded hubLastConnected/hubLastEpoch
	hubLastConnected bool     // last connected state delivered to this runtime (hello reply or runtime.hub)
	hubLastEpoch     uint64   // RuntimeHost.hubEpoch of that last delivered state
	hubTargetSeq     uint64   // highest RuntimeHost.hubSeq applied to this connection
	hubTargetEpoch   uint64   // RuntimeHost.hubEpoch of hubTargetSeq
	hubTargetConn    bool     // RuntimeHost connected state of hubTargetSeq
	hubClosed        bool     // connection closed/removed; stop delivering runtime.hub
	keepNotifying    bool     // true while this connection's drainKeepNotifications goroutine is active
	keepLastSeq      uint64   // last keepSeq delivered to this runtime (hello reply or runtime.keep)
	keepTargetSeq    uint64   // highest keepSeq queued for this connection
	keepTarget       []string // kept session list for keepTargetSeq
	liveness         *runtimeextras.RuntimeProbeRunner
}

func (h *runtimeConn) quarantined() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	r := h.liveness
	h.mu.Unlock()
	return r != nil && r.Quarantined()
}

func (h *runtimeConn) startLiveness(ctx context.Context, runner *runtimeextras.RuntimeProbeRunner) {
	h.mu.Lock()
	prev := h.liveness
	if h.hubClosed {
		h.liveness = nil
		h.mu.Unlock()
		prev.Stop()
		return
	}
	h.liveness = runner
	h.mu.Unlock()
	prev.Stop()
	runner.Start(ctx)
}

func (h *runtimeConn) stopLiveness() {
	h.mu.Lock()
	r := h.liveness
	h.liveness = nil
	h.mu.Unlock()
	r.Stop()
}

// isDaemon: the node dialed it (a daemon in daemons.json), it did not connect to the socket.
func (h *runtimeConn) isDaemon() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.daemon != ""
}

// id is the runtime's id ("" before hello).
func (h *runtimeConn) id() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Runtime
}

// isUpdateOnly reports whether this connection completed an update-only hello without registering as an active runtime.
func (h *runtimeConn) isUpdateOnly() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.updateOnly
}

// packageAccess returns the registered runtime id (if ready) and any update-only package/runtime grant.
func (h *runtimeConn) packageAccess() (runtimeID, updatePackage, updateRuntime string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Runtime, h.updatePackage, h.updateRuntime
}

// supportsBinaryUpdate reports whether the runtime can switch new workers to an updated CLI binary live.
func (h *runtimeConn) supportsBinaryUpdate() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Caps.BinaryUpdate
}

// supportsVerifySession reports whether the runtime answers session.verify for on-demand liveness checks.
func (h *runtimeConn) supportsVerifySession() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.ready && h.daemon == "" && h.hello.Caps.VerifySession
}

func (h *runtimeConn) supportsProbeOwner() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.ready && h.daemon == "" && h.hello.Caps.VerifySession && h.hello.Caps.ProbeOwner
}

func (h *runtimeConn) profileGeneration() uint64 {
	if h == nil {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.profileGen
}

// supportsResolveCall reports whether the runtime answers session.resolve_call for live-step attribution.
func (h *runtimeConn) supportsResolveCall() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.ready && h.daemon == "" && h.hello.Caps.ResolveCall
}

// closes says whether it can close a session.
func (h *runtimeConn) closes() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Caps.Close
}

// agent is the agent its sessions run.
func (h *runtimeConn) agent() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.hello.Agent != "" {
		return h.hello.Agent
	}
	return h.hello.Runtime
}

// helloLauncher is the launcher its hello offers for the new-session form ("" when it names none).
func (h *runtimeConn) helloLauncher() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Launcher
}

// listedSessions reports whether this runtime connection has pushed at least one runtime.sessions snapshot.
func (h *runtimeConn) listedSessions() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sessionsListed
}

// assistant: the runtime runs the Persona assistant's conversations (caps.assistant).
func (h *runtimeConn) assistant() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Caps.Assistant
}

// remoteAgent: the runtime runs assistant conversations remotely without local filesystem access (caps.assistant && caps.remote_agent).
func (h *runtimeConn) remoteAgent() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Caps.Assistant && h.hello.Caps.RemoteAgent
}

// isRemoteRuntimeSession reports whether session carries the remote-assistant confirm-writes posture, using durable
// session state, gate proxy marks, and registry records (including ambiguous ownership and startup state load) so
// disconnects or ownership changes never clear the boundary.
func (n *Node) isRemoteRuntimeSession(session string) bool {
	if n == nil || session == "" {
		return false
	}
	id := session
	if parent, _, ok := splitRuntimeChild(session); ok {
		id = parent
	}
	if gp := n.gateOwner().Existing(); gp.RemoteSession(id) || (id != session && gp.RemoteSession(session)) {
		return true
	}
	if n.state != nil {
		for _, candidate := range []string{id, session} {
			if st, ok := n.state.Get(candidate); ok {
				if st.RemoteAgent() {
					return true
				}
				if st.Launcher() != "" {
					if h := n.assistantRuntime(st.Launcher()); h != nil && h.remoteAgent() {
						return true
					}
				}
			}
			if candidate == session {
				break
			}
		}
	}
	if n.runtimes != nil && n.runtimes.isRemoteSession(session) {
		return true
	}
	if n.state != nil && n.state.IsLoading() && runtimeSessionID(id) {
		return true
	}
	return false
}

func (h *runtimeConn) standingMemory() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Caps.Assistant && h.hello.Caps.StandingMemory && !h.hello.Caps.RemoteAgent
}

func (h *runtimeConn) supportsTaskInstructions() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Caps.Start && h.hello.Caps.TaskInstructions
}

// supervisionPolicy: the runtime runs assistant conversations and accepts supervision_instructions on its own policy
// channel (caps.assistant && caps.supervision_policy).
func (h *runtimeConn) supervisionPolicy() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Caps.Assistant && h.hello.Caps.SupervisionPolicy
}

func (h *runtimeConn) openingRecord() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Caps.Assistant && h.hello.Caps.SupervisionPolicy && h.hello.Caps.OpeningRecord
}

// supervisionPolicyRotates reports whether h starts a new native session when a conversation's policy changes.
func (h *runtimeConn) supervisionPolicyRotates() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Caps.Assistant && h.hello.Caps.SupervisionPolicy && h.hello.Caps.SupervisionPolicyRotates
}

func (h *runtimeConn) routerIsolation() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Caps.Assistant && h.hello.Caps.RouterIsolation
}

// inboxPolicyLocked reports whether h is a verified built-in Antigravity companion that satisfies Persona's full Inbox
// isolation policy trust boundary. Callers hold h.mu.
func (h *runtimeConn) inboxPolicyLocked() bool {
	return h.builtinCompanionLocked() && h.hello.Caps.Assistant && h.hello.Caps.InboxPolicy && h.hello.Caps.AssistantEnvironment && !h.hello.Caps.RemoteAgent
}

// inboxPolicy reports whether the runtime is a verified built-in Antigravity companion that satisfies Persona's full
// Inbox isolation policy trust boundary (caps.inbox_policy).
func (h *runtimeConn) inboxPolicy() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.inboxPolicyLocked()
}

type attestedWorker struct {
	pid    int
	procID osproc.ProcIdentity
}

// runtimeSupportsInbox reports whether h is the node's verified built-in Antigravity companion advertising full
// Inbox origin attestation and isolation policy support. External runtimes, daemons, remote agents, and older
// companions without caps.inbox_policy are refused.
func (n *Node) runtimeSupportsInbox(h *runtimeConn) bool {
	if n == nil || !n.isBuiltinAgyRuntime(h) || !h.inboxPolicy() {
		return false
	}
	if n.runtimeHost != nil {
		h.mu.Lock()
		inst := h.hello.Instance
		peer := h.pid
		h.mu.Unlock()
		cur := n.runtimeHost.builtinAgyInstance()
		if cur == "" || cur != inst {
			return false
		}
		if spawned := n.runtimeHost.builtinAgyPID(); spawned > 0 && (runtime.GOOS == "linux" || runtime.GOOS == "darwin") {
			if peer <= 0 || (peer != spawned && !strictDescendant(peer, spawned, parentPID)) {
				return false
			}
		}
	}
	return true
}

// guestIsolationLocked reports whether h is a verified built-in companion that satisfies Persona's Guest isolation
// policy trust boundary (caps.guest_isolation). Callers hold h.mu.
func (h *runtimeConn) guestIsolationLocked() bool {
	return h.builtinCompanionLocked() && h.hello.Caps.Assistant && h.hello.Caps.GuestIsolation && h.hello.Caps.AssistantEnvironment && !h.hello.Caps.RemoteAgent
}

// guestIsolation reports whether the runtime satisfies Persona's Guest isolation trust boundary (caps.guest_isolation).
func (h *runtimeConn) guestIsolation() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.guestIsolationLocked()
}

// runtimeSupportsGuest reports whether h is an attested runtime advertising full Guest isolation support
// (caps.guest_isolation). External runtimes, daemons, remote agents, and older companions are refused fail-closed.
func (n *Node) runtimeSupportsGuest(h *runtimeConn) bool {
	if n == nil || !n.isBuiltinAgyRuntime(h) || !h.guestIsolation() {
		return false
	}
	if n.runtimeHost != nil {
		h.mu.Lock()
		inst := h.hello.Instance
		peer := h.pid
		h.mu.Unlock()
		cur := n.runtimeHost.builtinAgyInstance()
		if cur == "" || cur != inst {
			return false
		}
		if spawned := n.runtimeHost.builtinAgyPID(); spawned > 0 && (runtime.GOOS == "linux" || runtime.GOOS == "darwin") {
			if peer <= 0 || (peer != spawned && !strictDescendant(peer, spawned, parentPID)) {
				return false
			}
		}
	}
	return true
}

// assistantEnvironment permits local, dedicated-worker runtimes to opt into the generic Assistant environment
// (with session-scoped local gate proxy addresses for Auth-backed / relayed gates). A daemon or remote-agent
// runtime can run off-machine or without local filesystem access, where local command paths and local proxy
// addresses must not be sent.
func (h *runtimeConn) assistantEnvironment() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Caps.Assistant && h.hello.Caps.AssistantEnvironment && !h.hello.Caps.RemoteAgent && h.daemon == ""
}
func (h *runtimeConn) externalEnforcedReadonlyRuntimeLocked() bool {
	if h == nil {
		return false
	}
	_, engine := engineRuntimes[h.hello.Runtime]
	return runtimeextras.IsExternalEnforcedReadonlyRuntime(h.hello.Runtime, h.hello.Agent, engine)
}
func (h *runtimeConn) externalEnforcedReadonlyRuntime() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.externalEnforcedReadonlyRuntimeLocked()
}
func (h *runtimeConn) supportsEnforcedReadonlyLocked(launcherAgent string) bool {
	return h.supportsEnforcedReadonlyModeLocked(launcherAgent, true)
}
func (h *runtimeConn) supportsEnforcedReadonlyModeLocked(launcherAgent string, checkNegotiated bool) bool {
	if h == nil {
		return false
	}
	_, engine := engineRuntimes[h.hello.Runtime]
	return runtimeextras.SupportsNegotiatedEnforcedReadonly(h.hello.Runtime, h.hello.Agent, launcherAgent, h.daemon, h.hello.Caps.RemoteAgent, h.hello.Caps.EnforceReadonly, engine, writeboundary.AgyReadonlySandboxSupported(), checkNegotiated && h.helloReplied, h.enforceReadonlySent, h.agySandboxSent)
}
func (h *runtimeConn) supportsEnforcedReadonlyLockedForLauncher(launcher string) bool {
	if h == nil {
		return false
	}
	if launcher = cmp.Or(launcher, h.hello.Launcher); launcher == "" {
		return false
	}
	list := h.launcherListLocked()
	return runtimeextras.LauncherSupports(launcher, len(list), func(i int) (string, string) { return list[i].Name, list[i].Agent }, h.supportsEnforcedReadonlyLocked)
}
func (n *Node) runtimeSupportsEnforcedReadonly(h *runtimeConn) bool {
	return h != nil && h.supportsEnforcedReadonlyMode(true)
}
func (h *runtimeConn) supportsEnforcedReadonlyMode(checkNegotiated bool) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.supportsEnforcedReadonlyModeLocked("", checkNegotiated)
}
func (n *Node) runtimeSupportsEnforcedReadonlyForLauncher(h *runtimeConn, launcher string) bool {
	if n == nil || h == nil {
		return false
	}
	if launcher != "" {
		launcher, _ = h.runs().launcher(n, launcher)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.supportsEnforcedReadonlyLockedForLauncher(launcher)
}

// enforcesReadonly: a session dispatched read-only is held to it on this connection.
func (h *runtimeConn) enforcesReadonly() bool {
	return h.traits().readonlySandbox || h.externalEnforcedReadonlyRuntime()
}
func (h *runtimeConn) launcherIdentity(launcher string) (agent string, known bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	connAgent := cmp.Or(h.hello.Agent, h.hello.Runtime)
	list := h.launcherListLocked()
	return runtimeextras.LauncherIdentity(launcher, connAgent, h.hello.Runtime, h.hello.Launcher, len(list), func(i int) (string, string) {
		l := list[i]
		return l.Name, cmp.Or(l.Agent, connAgent)
	})
}
func (h *runtimeConn) currentCapGen() uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.capGen
}
func (h *runtimeConn) supportsChannelScope() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Caps.ChannelScope
}

// limitTurnParams is the agent's limitTurn for a request that is not a message.
func (n *Node) limitTurnParams(ctx context.Context, h *runtimeConn, sid, launcher string, params map[string]any, forceRO, setChannel bool) error {
	req := runtimeextras.TurnLimits(params)
	err := h.runs().limitTurn(ctx, n, h, sid, launcher, &req, forceRO, setChannel)
	runtimeextras.PutTurnLimits(params, req)
	return err
}

func (b *runtimeRegistry) supportsEnforcedReadonly(agent string) bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	conns := slices.Collect(maps.Values(b.conns))
	b.mu.Unlock()
	return slices.ContainsFunc(conns, func(h *runtimeConn) bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.hello.Agent == agent && h.supportsEnforcedReadonlyLocked("")
	})
}

// label is what the apps call the runtime.
func (h *runtimeConn) label() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.hello.Name != "" {
		return h.hello.Name
	}
	return h.hello.Runtime
}
func splitRuntimeChild(id string) (parent, child string, ok bool) {
	return runtimeextras.SplitChild(id, runtimeIDRe.MatchString)
}

// Bounds on what one runtime row may carry about the work it left running.
const (
	maxRuntimeSubagents  = 50
	maxRuntimeBackground = 50
	maxRuntimeTaskText   = 500
	maxRuntimeLastText   = 200
)

// runtimePreviews reads the previous snapshot only if a row or child reports nothing but
// the botmux sentinel. Ordinary snapshots need no index or extra lock.
func (h *runtimeConn) runtimePreviews() func(id, text string) string {
	var previous map[string]string
	return func(id, text string) string {
		clean := transcript.WithoutBotmuxSentinel(text)
		if clean != "" || text == "" {
			return clean
		}
		if previous == nil {
			h.mu.Lock()
			previous = runtimeextras.PreviewTextIndex(h.sessions)
			h.mu.Unlock()
		}
		return previous[id]
	}
}
func runtimeBackground(source []proto.BackgroundTask, limit int, agy bool) []proto.BackgroundTask {
	return runtimeextras.BackgroundTasks(source, limit, agy)
}

// setResume records how the engine resumes the sessions this runtime lists (resume_argv), replacing the last list's.
func (h *runtimeConn) setResume(m map[string][]string) {
	h.mu.Lock()
	h.resume = m
	h.mu.Unlock()
}

// resumeArgv is how the terminal engine resumes session id, as this runtime said; nil when it did not.
func (h *runtimeConn) resumeArgv(id string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.resume[id]...)
}

// row is this runtime's row for session id.
func (h *runtimeConn) row(id string) (proto.Session, bool) {
	if h == nil {
		return proto.Session{}, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.rowLocked(id)
}

func (h *runtimeConn) setStopCause(id string, cause proto.StopCause) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stopCauses == nil {
		h.stopCauses = map[string]proto.StopCause{}
	}
	h.stopCauses[id] = cause
}

func (h *runtimeConn) stopCause(id string) (proto.StopCause, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	cause, ok := h.stopCauses[id]
	return cause, ok
}

func (h *runtimeConn) clearStopCause(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.stopCauses, id)
}

func (h *runtimeConn) isClosed(id string) bool {
	if h == nil || id == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.closed[id]
}

type pendingPlanMode struct {
	requested string
	actor     *proto.ModeActor
	at        time.Time
}

const pendingPlanModeTTL = 5 * time.Minute

func (h *runtimeConn) notePendingPlanMode(id, requested string, actor *proto.ModeActor) {
	if h == nil || id == "" || requested == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.pendingPlanModes == nil {
		h.pendingPlanModes = map[string]pendingPlanMode{}
	}
	h.pendingPlanModes[id] = pendingPlanMode{requested: requested, actor: actor, at: time.Now()}
}

func (h *runtimeConn) takePendingPlanMode(id string) (pendingPlanMode, bool) {
	if h == nil || id == "" {
		return pendingPlanMode{}, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	p, ok := h.pendingPlanModes[id]
	delete(h.pendingPlanModes, id)
	if !ok || time.Since(p.at) > pendingPlanModeTTL {
		return pendingPlanMode{}, false
	}
	return p, true
}

func (h *runtimeConn) clearPendingPlanMode(id string) {
	if h == nil || id == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.pendingPlanModes, id)
}

// rowLocked looks up a session while the caller holds h.mu.
func (h *runtimeConn) rowLocked(id string) (proto.Session, bool) {
	for _, s := range h.sessions {
		if s.SessionID == id {
			return s, true
		}
	}
	return proto.Session{}, false
}

// listLen is how many rows its last runtime.sessions kept.
func (h *runtimeConn) listLen() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.sessions)
}

func (h *runtimeConn) sessionsCopy() []proto.Session {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]proto.Session(nil), h.sessions...)
}
