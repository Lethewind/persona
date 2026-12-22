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
	"context"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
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

// agyRuntimeColdCallTimeout bounds node → Antigravity companion calls (session.send, /compact, session.modes) that may cold-start an agy acp worker through agy_cold_start_gate, initialize, origin attestation and loadSession.
var agyRuntimeColdCallTimeout = 2 * time.Minute

func runtimeSendCallTimeout(h *runtimeConn) time.Duration {
	if h != nil && h.agent() == agyAgent {
		return agyRuntimeColdCallTimeout
	}
	return runtimeCallTimeout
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
	RelayTicket      string `json:"relay_ticket,omitempty"` // W7-2b run ticket from node/runtimerelay; empty for direct built-in/daemon connections.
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
		// SupervisionPolicy: manager-owned supervision_instructions on its own policy channel (separate from user
		// messages) on start/send; a nonempty policy it cannot apply fails closed (#11173).
		SupervisionPolicy bool `json:"supervision_policy"`
		// SupervisionPolicyRotates: a changed policy moves to a new native session with no model-side context (OpenCode
		// 2.x keeps only creation-time instructions); node resends full context plus compaction recovery.
		SupervisionPolicyRotates bool `json:"supervision_policy_rotates,omitempty"`
		// InboxPolicy: the built-in companion enforces Persona Inbox origin attestation/isolation before tools/turns on origin:inbox.
		InboxPolicy bool `json:"inbox_policy,omitempty"`
		// GuestIsolation: verified runtime enforces Guest isolation (stripped tools, isolated setup, strict MCP allowlist,
		// clean teardown) for guest conversations such as meeting.room (#20011). Opt-in; default false.
		GuestIsolation bool `json:"guest_isolation,omitempty"`
		// AssistantEnvironment: the local runtime applies the generic Assistant env (session-scoped gate proxy
		// addresses, never Auth credentials/raw sockets) only to dedicated Assistant workers and replacements.
		AssistantEnvironment   bool `json:"assistant_environment"`
		AssistantWriteBoundary bool `json:"assistant_write_boundary,omitempty"`
		AssistantWriteProfiles bool `json:"assistant_write_profiles,omitempty"`
		// EnforceReadonly reports whether a local Antigravity runtime enforces OS-sandboxed read-only sessions.
		EnforceReadonly bool `json:"enforce_readonly,omitempty"`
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
	CodexClaims []runtimeCodexClaim         `json:"codex_claims,omitempty"`
	Driver      *proto.DriverDescriptorWire `json:"driver,omitempty"` // optional W7 driver descriptor block
}

// runtimeConn is one connected runtime.
type runtimeConn struct {
	serial    int
	peer      *rpc.Peer
	readSched runtimeReadGate // per-runtime foreground read/watch priority over bulk backfill

	mu sync.Mutex
	// drop ends the connection (RuntimeHost.serve's); nil in tests that make connections by hand.
	drop     func()
	hello    runtimeHello
	ready    bool            // runtime.hello arrived
	sessions []proto.Session // its last runtime.sessions
	// observedModes suppresses unchanged observed_mode reports, read only by this connection's event loop.
	observedModes runtimeextras.ModeBaseline
	// sessionsListed is true once this connection has pushed its first runtime.sessions list.
	// Before that arrives (for example while a freshly started runtime scans disk), absence from
	// runtimeRegistry.owner/known cannot prove a runtime session is gone.
	sessionsListed bool
	watched        map[string]bool // sessions this connection was asked to watch, including an attempt still pending
	// watchTokens identifies the current attempt for each watched session. The counter is per connection and is never
	// reset while it can have an RPC outstanding, so a late error cannot clear a newer attempt or a later hub watch.
	watchTokens      map[string]uint64
	nextWatchToken   uint64
	assistantPIDs    map[string]int
	assistantProcIDs map[string]osproc.ProcIdentity
	attestedPIDs     map[string]attestedWorker
	// onWatchFailed is nil in production and used by concurrency tests to observe completion after locks are released.
	onWatchFailed func()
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
	// connection: such sessions have no node session record (see stateFile), and a reconnect loses this observation.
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
	// pools are its worker pools as its last runtime.pools said (runtime_pools.go).
	pools []runtimePoolReport
	// daemon is its id in daemons.json when the node dialed it (daemons.go), "" for a socket runtime.
	daemon string
	// relayExt is the trusted extension id when this conn entered via a per-plugin runtimerelay upstream; "" for direct/daemon/bridge conns. It is node-set from the relay's grant, never from hello.
	relayExt string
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
	// pid is the process at the other end of the socket; 0 when unknown (daemon link, Orca bridge, non-disclosing system).
	// An assistant runtime vouches for descendants' MCP servers (mcpAssistantOf); hostPIDs records verified sibling desktop PIDs.
	pid            int
	procID         osproc.ProcIdentity
	sameUser       bool // the process at the other end of the runtime socket runs as this node's user
	hostPIDs       []int
	hostProcIDs    map[int]osproc.ProcIdentity
	sessionPIDs    map[int]string              // live worker PID -> session ID (reported via runtime.session_pids)
	sessionProcIDs map[int]osproc.ProcIdentity // OS start identity per session worker PID (anti-reuse)
	// superseded is true once a newer runtime.hello of the same runtime replaced this conn as stale (guarded by runtimeRegistry.mu).
	superseded bool
	acceptedAt time.Time
	profileGen uint64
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

// agent is the agent its sessions run.
func (h *runtimeConn) agent() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.hello.Agent != "" {
		return h.hello.Agent
	}
	return h.hello.Runtime
}

// agyCompanion: h is an Antigravity CLI companion (integrations/antigravity companion.mjs), built-in or external (a
// second agy account with a runtime id and launcher of its own): it runs agy and its hello says which companion it is
// (companion_source). A start naming host agy may go to it (startRuntimeIn); Antigravity Desktop and other runtimes
// running agy declare no companion source.
func (h *runtimeConn) agyCompanion() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	agent := h.hello.Agent
	if agent == "" {
		agent = h.hello.Runtime
	}
	return h.ready && agent == agyAgent && strings.TrimSpace(h.hello.CompanionSource) != ""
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
// session state, gateProxy marks, and registry records (including ambiguous ownership and startup state load) so
// disconnects or ownership changes never clear the boundary.
func (n *Node) isRemoteRuntimeSession(session string) bool {
	if n == nil || session == "" {
		return false
	}
	id := session
	if parent, _, ok := splitRuntimeChild(session); ok {
		id = parent
	}
	if n.gates().remoteSession(id) || (id != session && n.gates().remoteSession(session)) {
		return true
	}
	if n.state != nil {
		for _, candidate := range []string{id, session} {
			if st, ok := n.state.get(candidate); ok {
				if st.RemoteAgent {
					return true
				}
				if st.Launcher != "" {
					if h := n.assistantRuntime(st.Launcher); h != nil && h.remoteAgent() {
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
	if n.state != nil && n.state.isLoading() && runtimeSessionID(id) {
		return true
	}
	return false
}

func (h *runtimeConn) standingMemory() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Caps.Assistant && h.hello.Caps.StandingMemory && !h.hello.Caps.RemoteAgent
}

// supervisionPolicy: the runtime runs assistant conversations and accepts supervision_instructions on its own policy
// channel (caps.assistant && caps.supervision_policy).
func (h *runtimeConn) supervisionPolicy() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Caps.Assistant && h.hello.Caps.SupervisionPolicy
}

// supervisionPolicyRotates reports whether h starts a new native session when a conversation's policy changes.
func (h *runtimeConn) supervisionPolicyRotates() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Caps.Assistant && h.hello.Caps.SupervisionPolicy && h.hello.Caps.SupervisionPolicyRotates
}

// inboxPolicyLocked reports whether h is a verified built-in Antigravity companion that satisfies Persona's full Inbox
// isolation policy trust boundary. Callers hold h.mu.
func (h *runtimeConn) inboxPolicyLocked() bool {
	return h != nil && h.builtinAgy && h.daemon == "" && h.hello.Runtime == agyRuntimeID &&
		h.hello.Caps.Assistant && h.hello.Caps.InboxPolicy && h.hello.Caps.AssistantEnvironment && !h.hello.Caps.RemoteAgent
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
	return h != nil && h.builtinAgy && h.daemon == "" && h.hello.Runtime == agyRuntimeID &&
		h.hello.Caps.Assistant && h.hello.Caps.GuestIsolation && h.hello.Caps.AssistantEnvironment && !h.hello.Caps.RemoteAgent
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

func (h *runtimeConn) supportsEnforcedReadonlyLocked() bool {
	return h != nil && h.hello.Agent == agyAgent && h.daemon == "" && !h.hello.Caps.RemoteAgent &&
		h.hello.Caps.EnforceReadonly && writeboundary.AgyReadonlySandboxSupported()
}

func (n *Node) runtimeSupportsEnforcedReadonly(h *runtimeConn) bool {
	if n == nil || h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.supportsEnforcedReadonlyLocked()
}

func (n *Node) applyAgySessionParams(ctx context.Context, h *runtimeConn, sid, launcher string, params map[string]any, forceRO, setChannel bool) error {
	if h == nil || h.agent() != agyAgent {
		return nil
	}
	enforceRO := forceRO || (sid != "" && n.isDispatchReadonly(sid))
	if enforceRO && !n.runtimeSupportsEnforcedReadonly(h) {
		return readonlyStartUnsupported()
	}
	var ch *agyChannelSpec
	if launcher != "" && (setChannel || enforceRO) {
		var err error
		if ch, err = n.agyChannelForRuntime(ctx, h, launcher); err != nil {
			return err
		}
		if ch != nil && setChannel {
			params["channel"] = ch
		}
	}
	if enforceRO {
		sb, err := n.agyReadonlySandbox(ch)
		if err != nil {
			return readonlyStartUnsupported()
		}
		params["enforce_readonly"] = true
		params["readonly_sandbox"] = sb
	}
	return nil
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
		return h.hello.Agent == agent && h.supportsEnforcedReadonlyLocked()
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

// splitRuntimeChild splits the id of a runtime session's subagent, "<parent>@<child>" (the id Claude's subagents have
// too: docs/protocol/protocol.md "Runtime ↔ node"); false for any other id.
func splitRuntimeChild(id string) (parent, child string, ok bool) {
	parent, child, ok = strings.Cut(id, "@")
	return parent, child, ok && runtimeIDRe.MatchString(parent) && runtimeIDRe.MatchString(child)
}

// Bounds on what one runtime row may carry about the work it left running.
const (
	maxRuntimeSubagents  = 50
	maxRuntimeBackground = 50
	maxRuntimeTaskText   = 500
	// maxRuntimeLastText is as much of a row's last_text as the node's own rows keep (snippet).
	maxRuntimeLastText = 200
)

// bridgePreview shortens engine replies before they go over the local runtime connection.
// Strip marker lines before snippet flattens them. A marker-only update stays a single
// marker on this connection so the receiving node can keep the session's previous words.
func bridgePreview(text string) string {
	words := transcript.WithoutBotmuxSentinel(text)
	if text != "" && words == "" {
		return transcript.BotmuxSentinel
	}
	return snippet(words)
}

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
			previous = make(map[string]string, len(h.sessions))
			for i := range h.sessions {
				s := &h.sessions[i]
				previous[s.SessionID] = s.LastText
				for _, a := range s.Subagents {
					previous[a.SessionID] = a.LastText
				}
			}
			h.mu.Unlock()
		}
		return previous[id]
	}
}

// runtimeWork keeps a row's subagents and background tasks to what the apps can use: subagents with a valid id, each
// readable as "<session>@<id>" (whatever the runtime wrote there), background tasks with an id; text clipped, the
// lists bounded. A runtime's background task has no output file of this machine's to open.
func runtimeWork(s *proto.Session, agy bool, preview func(id, text string) string) {
	subs := s.Subagents[:0:0]
	seen := map[string]bool{}
	for _, a := range s.Subagents {
		if len(subs) == maxRuntimeSubagents || !runtimeIDRe.MatchString(a.ID) || seen[a.ID] {
			continue
		}
		seen[a.ID] = true
		a.SessionID = s.SessionID + "@" + a.ID
		a.Description = clipRuntimeTaskText(a.Description)
		a.LastText = clipRuntimeTaskText(preview(a.SessionID, a.LastText))
		a.Type, a.Model = clipRuntimeTaskText(a.Type), clipRuntimeTaskText(a.Model)
		subs = append(subs, a)
	}
	s.Subagents = subs
	if len(s.Subagents) == 0 {
		s.Subagents = nil
	}
	s.Background = runtimeBackground(s.Background, maxRuntimeBackground, agy)
	s.SetBackgroundEnded(runtimeBackground(s.BackgroundEnded(), agyBackgroundEndedLimit, agy))
}

func clipRuntimeTaskText(t string) string {
	if r := []rune(t); len(r) > maxRuntimeTaskText {
		return string(r[:maxRuntimeTaskText]) + "…"
	}
	return t
}

// runtimePlan keeps a runtime row's plan within the PlanInfo contract (docs/integrations/agent-goal.md "Plan"):
// positive Total, Done within [0, Total], Current on one line clipped to 120 runes, bounded valid Items, and At in UTC.
func runtimePlan(p *proto.PlanInfo) *proto.PlanInfo {
	if p == nil || p.Total <= 0 {
		return nil
	}
	cp := *p
	if cp.Done < 0 {
		cp.Done = 0
	} else if cp.Done > cp.Total {
		cp.Done = cp.Total
	}
	cp.Current = proto.ClipPlanLine(cp.Current)
	cp.Items = proto.SanitizePlanSteps(p.Items)
	if !cp.At.IsZero() {
		cp.At = cp.At.UTC()
	}
	return &cp
}

// runtimeBackground bounds and sanitizes task metadata from the runtime wire.
func runtimeBackground(source []proto.BackgroundTask, limit int, agy bool) []proto.BackgroundTask {
	var bg []proto.BackgroundTask
	for _, t := range source {
		if len(bg) == limit {
			break
		}
		if strings.TrimSpace(string(t.ID)) == "" {
			continue
		}
		switch {
		case t.Kind == proto.BackgroundTaskKindAgent:
		case agy && (t.Kind == proto.BackgroundTaskKindMonitor || t.Kind == proto.BackgroundTaskKindWorkflow):
		default:
			t.Kind = proto.BackgroundTaskKindShell
		}
		t.ID, t.Description, t.Command, t.OutputFile = proto.BackgroundTaskID(clipRuntimeTaskText(string(t.ID))), clipRuntimeTaskText(t.Description), clipRuntimeTaskText(t.Command), ""
		bg = append(bg, t)
	}
	return bg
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
