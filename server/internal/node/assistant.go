package node

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
	"github.com/nwverse/persona/server/internal/node/assistant/turnend"
	"github.com/nwverse/persona/server/internal/node/codexqueue"
	"github.com/nwverse/persona/server/internal/node/codexspare"
	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/node/mcpcatalog"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/resident"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/steerrest"
	"github.com/nwverse/persona/server/internal/node/subagentlife"
	"github.com/nwverse/persona/server/internal/node/turnresume"
	"github.com/nwverse/persona/server/internal/promptcontent"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/telemetry"
	"github.com/nwverse/persona/server/internal/transcript"
)

// The assistant (the app's "Chat" tab) runs Claude Code headless — `<launcher> -p --input-format stream-json
// --output-format stream-json --include-partial-messages` — instead of in a herdr tab: nothing appears in herdr,
// tokens stream as they are generated, and switching the launcher (model) just restarts the process with --resume.
// A launcher that runs Codex gets `codex app-server` instead (assistant_codex.go).

// A long conversation is compacted (docs/assistant/assistant.md "Compaction"): every restart after the prompt cache expired (an hour)
// writes the whole context again, half a million tokens for an assistant conversation that had never been compacted.
// Claude Code compacts on its own once the context nears the auto-compact window, also under -p (tested on 2.1.314), by
// default the model's own window. Every conversation follows what the launcher declares (#3066:
// CLAUDE_CODE_AUTO_COMPACT_WINDOW, CLAUDE_CODE_MAX_CONTEXT_TOKENS, a managed launcher's CompactWindow / MaxContext /
// model window), else the model; only the main conversation and the leader conversations on a managed launcher or a
// native Claude Code launcher are held to the manager's assistant.main_compact_window when the launcher declares no
// smaller one (#7314, #15318).
// Codex alike with model_auto_compact_token_limit. Claude Code's own idle compaction only runs in interactive sessions,
// so a process about to be let go with more than 75% of its window in context (the declared one, else the one Claude
// Code reports; assistantIdleCompact until either is known) is sent /compact first, while its cache is still warm: the
// next start reads a summary instead, and nobody waits for it.
//
// assistantIdleCompact is 75% of standardWindow, the smallest window Claude Code holds a current model to (and the one
// it assumes for a model it does not know). Claude Code reports the real window at the end of every turn, before a
// process can be idle, so it only stands for an agent that reports none: there it never waits past a 200K window.
const assistantIdleCompact = standardWindow / 4 * 3

// assistantAllowedTools run without asking outside Plan mode: Persona's own tools (the hub asks the phone itself before the ones that
// send something on the user's behalf — mail_send, phone writes; Feishu writes through an extension's gated command pass larkgate.go).
// Plan rejects MCP before consulting this list. Without the list every notify_user or schedule_followup waited for a tap on the phone,
// so a follow-up firing at night just stalled.
const assistantAllowedTools = "mcp__persona"

// assistantBuiltinTools keeps the headless assistant's file, shell, web, skill and sub-agent capabilities without
// the software-development, notebook, worktree, LSP, workflow and Claude-specific scheduling surfaces. Persona MCP
// tools are not affected by this built-in allow-list; scheduling and user questions use their Persona tools instead.
// ToolSearch is in the list because --tools filters it too: without it, the tools of every MCP server other than
// Persona's (deferred since #5838: the user's own servers, claude.ai connectors) are listed but can never be loaded
// (#5839).
const assistantBuiltinTools = "Bash,Read,Write,Edit,Monitor,Skill,Agent,ListAgents,SendMessage,TaskStop,WebFetch,WebSearch,ToolSearch"

// SendMessage is a Claude built-in, not a Persona MCP call, so the manager/node origin guard cannot classify its
// cross-Agent resume or message. Inbox handling keeps the investigation tools but must finish through inbox_suggest.
const assistantInboxBuiltinTools = "Bash,Read,Write,Edit,Monitor,Skill,Agent,ListAgents,TaskStop,WebFetch,WebSearch,ToolSearch"

var errAssistantOriginUnknown = errors.New(assistantwire.OriginUnavailableMessage)
var errAssistantOriginBusy = errors.New("conversation origin changed while the previous assistant process is busy")

type assistantProc struct {
	fixedEffort string // immutable launcher or settings override for this Claude process

	cacheProxy    assistantCacheProxy
	runner        *runnerProcess
	runnerAdopted atomic.Bool // hot takeover (keeper adoption / runner restore), not a fresh spawn (#41396)
	id            string
	agent         string // "claude" (stream-json) or "codex" (app-server, assistant_codex.go)
	cx            *codexConn
	launcher      string
	cwd           string
	cmd           *exec.Cmd
	stdin         io.WriteCloser
	exited        chan struct{}
	// exitDone closes once the exit-watcher goroutine finishes post-exit notifications (recordAssistantExitError,
	// emitDelta, notifySessions), after exited has already closed.
	exitDone chan struct{}
	// reaped is set as soon as Wait returns, before the process group is swept and exited closes: the system may give
	// its pid to another process from then on, so it no longer names this conversation (attributable).
	reaped atomic.Bool
	// pidStart is procStartMark of its pid when it started ("" where the system does not tell): a pid whose mark has
	// changed since belongs to another process (localAssistantRoots).
	pidStart string
	born     time.Time
	// personaMCPOnly is fixed at a Claude or Codex process start. A warm spare must still match
	// the hub's current capability before it becomes a new conversation.
	personaMCPOnly bool
	mcpStartup     mcpcatalog.ClaudeStartup
	startNotice    mcpcatalog.TurnNotice
	codexRoutine   string // immutable read-only routine tool scope of this app-server
	// writeLaunchPolicy is immutable for the process, like its registered hooks and sandbox.
	writeLaunchPolicy proto.AssistantWriteBoundary
	// categories is the (PERSONA_CATEGORIES value, known) state its commands start with (categories_env.go): from the immutable
	// categoriesFile once its hook said so (categoriesLive), else fixed at its start. Under mu, with categoriesLive.
	categories     sessionCategoriesState
	categoriesFile string
	categoriesLive bool
	// guest: started as a guest conversation (no Bash, no gateEnv / PERSONA_CATEGORIES).
	guest bool
	// visitor: started as a visitor-tree session (no built-in file/command tools, no auto-memory, Persona MCP only).
	visitor bool
	// direct: started with the direct prompt profile's launch (directRole in a direct directory, assistant_start.go);
	// fixed for the process. directSession reads it for the command gate.
	direct bool
	// guestLaunchDone: the one-shot pre-start launcher.env bootstrap for a local Claude guest has completed.
	guestLaunchDone atomic.Bool
	// origin is set before the process can make its first model tool call, including while Codex still has a proc-* id.
	origin string
	// stderrDone closes when its stderr ends (watchAssistantStderr has read all of it): what a failed start printed
	// is complete only then. nil for Codex.
	stderrDone chan struct{}
	stdoutDone *nodekit.DoneOnce // closes when the Claude stdout reader reaches EOF; nil for an adopted runner's
	// ready closes at its first JSON line on stdout (claude): it started. nil for Codex.
	ready        chan struct{}
	readyOnce    sync.Once
	shellReadyAt time.Time // guarded by mu; shell init completed, before invoking the launcher
	stopReason   string    // guarded by mu; a node-initiated startup/control failure
	unreadErr    error     // guarded by mu; stdout scanner error that forced stopUnreadAssistant

	wmu    sync.Mutex   // one writer on stdin at a time (messages and control requests)
	reqSeq atomic.Int64 // control request ids

	settingsMu sync.Mutex                               // serializes settings until their control responses arrive
	controls   map[string]chan assistantControlResponse // guarded by mu

	mu          sync.Mutex
	mode        string // permission mode / effort level acknowledged by Claude (modes.go)
	effort      string
	model       modelExecution
	fingerprint string
	// procKey is processKey of what it was started with: a send with the same one and another model or effort goes in
	// live (assistant_live_switch.go).
	procKey string
	// turnRecovery belongs to the turn currently answering on this process. A newer request may cancel the
	// conversation-map entry, but must not rewrite this older turn's retry budget before its result arrives.
	turnRecovery  *assistantTurnRecovery
	catalogDigest string // startup snapshot, protected by mu
	toolLists     nodeassistant.ListedTools
	mcpRevision   string // the prepared MCP configuration read at process startup
	// noAskSkills and noAsk: the assistant's skills its no-ask rules came from (--allowedTools, assistantTools) and what
	// those rules were (assistantskills.NoAskKey) when it started: they too are read only at start, so once a granted
	// skill comes, changes or goes, the next idle message resumes it in a fresh process (noAskStale).
	noAskSkills, noAsk string
	canBypass          bool // started with --permission-mode bypassPermissions: only then can it switch there (needsRestartFor)
	busy               bool
	turnInterrupted    bool      // user-initiated Codex turn/interrupt for the active turn; cleared on turn start/completion
	interruptedAt      time.Time // latest result proving a turn was interrupted; matches the steer issued time (#33624)
	// finalMessage: message_delta reported end_turn. The process may still be busy until result, but a message
	// arriving in that gap is after the answer, not an interjection.
	finalMessage bool
	lastActive   time.Time
	parentTextAt time.Time       // last nonempty parent text, including a delta still waiting for flushPartial
	partial      strings.Builder // text of the assistant message being generated
	lastDelta    time.Time
	deltaSent    string // the partial text last sent (appendDeltaLocked, flushPartial)
	deltaArmed   bool   // a trailing send of the partial text is on its way (flushPartial)

	tasks           []string                  // running background tasks and monitors (descriptions), from background_tasks_changed / task lifecycle
	taskDetails     []assistantBackgroundTask // live metadata (id, kind, description, startedAt) parallel to tasks
	taskTracker     subagentlife.Tracker      // reconciles background_tasks_changed with task_started/updated/notification
	tasksObserved   bool                      // an explicit background list was received; nil alone is not empty evidence
	tasksRevision   uint64                    // changes to background evidence, including invalidation
	tasksCleaning   int                       // outstanding Codex clean requests
	tasksSyncDone   chan struct{}
	tasksSyncAgain  bool
	taskStopPending atomic.Bool

	context       int // tokens in the conversation's context at its last request (claude), or after a compaction
	compactIdleAt int
	compacting    bool // an idle compaction is running (compactIdle)
	compacted     bool // compactIdle ran in this process: it is let go when idle again
	manual        bool // an explicit /compact (manual or idle-aware delivery): its end is reported
	requested     bool // its first request was logged

	compactLang     i18n.Lang
	compactCanceled bool // Claude reported a local cancellation before the command's result
	// compactionStartedAt is the StartedAt generation of the compaction this process is running (stamped from the
	// session record when compactAssistantProc/compactIdle start it). The stream completion readers clear the
	// compaction flags before they finalize the Running record, so sweepCompactions uses this generation to tell
	// that completion window apart from a replacement process that never ran the compaction (#21590 review P2).
	compactionStartedAt time.Time

	// release: the main conversation's release policy as the reaper last read it from its record (assistant_reap.go).
	release           nodeassistant.ReleaseWindow
	releaseCompaction bool // the compaction before releasing the process reports its end
	// tui: started as interactive Claude Code through `personad assistant-tui` (assistant_tui.go). tuiNote: why it
	// runs claude -p although interactive was asked for (the bridge fell back, or a recent fallback holds new starts
	// off); "" when it runs as asked.
	tui           bool
	inputJournal  string // where its bridge tracks the owner's messages; "": it tracks none
	tuiNote       string
	stderrTail    []string // its last assistantStderrTail stderr lines (watchAssistantStderr)
	claudeVersion string   // the Claude Code its system/init named (claude_code_version), "" before it

	// declaredWindow: the window the launcher declares (assistantCompaction.declared), 0 for none; replyModel: the
	// model of the conversation's last reply. compactIdleAt follows the window Claude Code reports for it (followWindow).
	declaredWindow int
	replyModel     string
	// toolSearch: what its start did about Claude Code's tool search, and endpoint where its requests go, "" Anthropic's
	// own API (assistant_tool_search.go). Set at the start, never changed.
	toolSearch toolSearchStart
	endpoint   string
	// repliedAt: when replyModel last answered (assistant_recovery.go: a transient "model does not exist" on it).
	repliedAt time.Time

	// usageChecked: how far the transcript was checked for an impossible usage at the end of its turns
	// (assistant_usage.go); 0: from the start.
	usageChecked int64

	// Cleared with this process or its context. A successful result can race the write receipt.
	supervisionDecisions assistant.SupervisionDelivery

	turnError     string // the latest turn failed on the model service, as Codex's app-server said it (#2571)
	turnErrorKind string // proto.TurnErrorTransient, User or UsageLimit
	// localFirstTurn: what a new conversation on a local launcher owes after its first turn (assistant_start.go)
	localFirstTurn *localFirstTurn

	// written: the user's messages written to Claude, in order, until its command_lifecycle says it started, cancelled
	// or finished them; the ones it said it queued are the conversation's queue (assistant_queue.go, #4342).
	written []assistantInput
	waiting []string // ids of the ones an interactive Claude Code's bridge has not started typing (inputWaiting)
	// lifecycle: it printed a command_lifecycle line, so it says what became of every message (Claude Code 2.1.322
	// says queued within a millisecond of the write, measured); until it says it, a message may still be on its way in
	// (workingLocked). turns: which turn it runs, as its reader sees its lines (the reports of turnStarted).
	lifecycle bool
	turns     runtimeextras.TurnState
	work      turnend.Work // what the running turn has done, for the line about one that ends with no reply; its reader's alone

	// owner routes via the stable Resident Router: one shared per resident process, rebound on reconnect, or private per proc standalone (#4259); zero in synthetic tests.
	owner resident.Owner[*Node]
	// stopped: stop() has been invoked on this process, so its exit waiter sweeps any straggler descendants from its
	// process group before dropping it from liveAssistants and closing exited.
	stopped atomic.Bool

	// round: it runs a round of the background supervisor, resumed at the end of the conversation's first turn
	// (assistant_round.go). It is never compacted when idle: that would cut the first turn off the chain the next
	// round resumes on.
	round bool
	// requireInit: the process started with --resume-session-at (either a supervision round or a pending assistant
	// rewind) and has started only once it prints system/init, not a pre-init error result line.
	requireInit bool
	// toolSet: the tool set it was started with, "" every tool of the assistant's, roundToolSet a round's
	// (assistant_round.go). A message that needs another set restarts it once it settled (assistantSend).
	toolSet string
	// retire: a message that needs every tool (or carries a same-role supervision-policy text revision) went into
	// this process while it worked; it is let go once it settled (assistant_round.go roundSettled), so the next
	// message starts fresh. settleArmed: that look is on its way (settleSoon). retiring mirrors retire for lock-free
	// checks in readAssistant.
	retire, settleArmed bool
	retiring            atomic.Bool
	// awaited: a message that needs every tool waits for this round's process to end its turn (assistant_round.go
	// awaitRoundTurn); a Stop meanwhile ends the process at once and lets that message go in once it exited
	// (assistantInterrupt), and awaitStopped says so to the wait.
	awaited, awaitStopped bool
	// lastOut: the last output or turn send, as nanoseconds since born on the monotonic clock (printed, quiet).
	// reading: the line reader is on a line now, so the lines behind it are not read yet (readAssistant).
	lastOut atomic.Int64
	reading atomic.Int32
	// initSeen: it printed its system/init. Claude Code prints one as each turn starts (measured on 2.1.322): the first
	// starts the turn of the message that started the process, already busy, and every later one starts a turn the
	// node may not have asked for (readAssistant).
	initSeen bool
	// staleLooked: when its turn was last checked against runtime state (assistant_stale_turn.go).
	staleLooked time.Time
	// staleProbing: an asynchronous Codex stale-turn probe is currently in flight (assistant_stale_turn.go).
	staleProbing bool
}

func (p *assistantProc) write(line []byte) error {
	p.wmu.Lock()
	defer p.wmu.Unlock()
	_, err := p.stdin.Write(append(line, '\n'))
	return err
}

// started marks the process as having started: its first JSON line came out (a round's: its init, readAssistant).
func (p *assistantProc) started() {
	if p.ready != nil {
		p.readyOnce.Do(func() { close(p.ready) })
	}
}

// hasStarted says started was called (or there is nothing to wait for).
func (p *assistantProc) hasStarted() bool {
	if p.ready == nil {
		return true
	}
	select {
	case <-p.ready:
		return true
	default:
		return false
	}
}

func (p *assistantProc) alive() bool {
	select {
	case <-p.exited:
		return false
	default:
		return true
	}
}

// attributable: the process still runs as this conversation, so its pid may name it. Not once Wait has returned
// (reaped), even while its group is still being swept and exited is still open.
func (p *assistantProc) attributable() bool { return !p.reaped.Load() && p.alive() }

// assistantPIDStart is procStartMark of cmd's process ("" without one).
func assistantPIDStart(cmd *exec.Cmd) string {
	if cmd == nil || cmd.Process == nil {
		return ""
	}
	return procStartMark(cmd.Process.Pid)
}

// detachReaped takes a process whose Wait has returned out of its owner's tables (procs, akeys, spare) at once,
// before its group is swept: from here on its pid can be another process's, and a table still holding it would let
// that process speak as the conversation (localAssistantRoots). It returns the owner it was taken from, whether it was
// that owner's spare, and the turn recovery its exit finishes (ownsRecovery decides, with the owner's mu held, whether
// the current recovery is this exit's; nil: none).
func (n *Node) detachReaped(p *assistantProc, id, key string, ownsRecovery func() bool) (owner *Node, wasSpare bool, recovery *assistantTurnRecovery) {
	p.reaped.Store(true)
	n.retireAuthority(true, p, false) // exited between two connections
	owner = p.ownerOr(n)
	owner.mu.Lock()
	defer owner.mu.Unlock()
	current := owner.processes.Forget(id, key, p)
	if wasSpare = owner.spare == p; wasSpare {
		owner.spare = nil
	}
	if current {
		keepLaunch(&owner.policy, p) // a crash keeps it too (launchWritePolicy)
		if ownsRecovery == nil || ownsRecovery() {
			recovery = owner.recoveryReg().Lookup(id)
		}
	}
	return owner, wasSpare, recovery
}

// isAssistantSession tells assistant conversations (headless) apart from herdr sessions.
func (n *Node) isAssistantSession(id string) bool { return n.isAssistantSessionIn(id, nil) }

// isAssistantSessionIn is isAssistantSession with the assistant's project name and a Codex rollout's stat taken once
// per list pass (codexListPass).
func (n *Node) isAssistantSessionIn(id string, pass *codexListPass) bool {
	assistant, _ := n.assistantSessionRoute(id, pass)
	return assistant
}

func (n *Node) assistantSessionRoute(id string, pass *codexListPass) (assistant bool, cwd string) {
	if pass != nil {
		if r, ok := pass.assistantRoutes[id]; ok {
			return r.assistant, r.cwd
		}
		defer func() {
			if pass.assistantRoutes == nil {
				pass.assistantRoutes = make(map[string]assistantRouteMemo, 64)
			}
			pass.assistantRoutes[id] = assistantRouteMemo{assistant: assistant, cwd: cwd}
		}()
	}
	n.mu.Lock()
	ok := n.processes.Has(id)
	a := n.agents[id]
	knownPath := n.paths[id]
	n.mu.Unlock()
	if ok || n.externalStarts.has(id) || n.isRoundFork(id) {
		return true, ""
	}
	// A real host pane is stronger evidence than a working directory: users may resume a terminal session there.
	// Keep owned headless processes above this check, even if a stale host snapshot still mentions the session.
	if a.PaneID != "" {
		return false, ""
	}
	var st sessionState
	var hasState bool
	if n.state != nil {
		if st, hasState = n.state.get(id); hasState {
			if (st.RuntimeAssistant && st.Pane == "") || n.roomStateIn(st, pass) {
				return true, ""
			}
			if cwd := n.resolvedCodexAssistantDir(id, st, pass); cwd != "" {
				if st.Cwd == "" {
					return true, cwd
				}
				return true, ""
			}
			if canRestoreCodexAssistant(st) && (st.OriginKnown || identity.IsAssistantDir(st.Cwd)) {
				if _, known := n.codexSource(id); known || st.Launcher == "codex" || strings.HasPrefix(id, "c0de-") {
					return true, ""
				}
			}
		}
	}
	// Only this node's own assistant directories, under any spelling of its data directory: another Persona's on this
	// computer have the same shape (#22961).
	// For a registered non-assistant Codex source without a runtime Claude transcript alias, findOwnTranscriptPath
	// takes its codexSource branch and can only return a Codex rollout or codex-app-history path; skip that full
	// lookup unless src.path itself lies in an assistant project directory.
	checkTranscript := true
	if !compat.IsAssistantTranscript(knownPath) && !(hasState && identity.IsAssistantDir(st.Cwd)) && n.runtimes.transcriptOf(id) == "" {
		if src, isCodex := n.codexSource(id); isCodex {
			checkTranscript = src.path != "" && pass.ownPersona(n).assistantProject(filepath.Base(filepath.Dir(src.path)))
		}
	}
	if checkTranscript {
		if p := n.transcriptPathIn(id, pass); p != "" && pass.ownPersona(n).assistantProject(filepath.Base(filepath.Dir(p))) {
			return true, ""
		}
	}
	// A conversation an agent runtime runs (assistant_runtime.go), listed before this node kept its state.
	if s, _, ok := n.runtimes.rowOf(id); ok && identity.IsAssistantDir(s.Cwd) && !s.IsAssistantSubagent() {
		return true, ""
	}
	return false, ""
}

// assistantResumable: conversation id can be continued, its process is running or its transcript is still on disk.
// A scheduled task's own conversation is sent with resume_only, so one that is gone (cleaned up after 30 days, or
// never written) starts a new conversation at the hub instead of a blank one under the old id (docs/assistant/assistant.md
// "Scheduled tasks").
func (n *Node) assistantResumable(id string) bool {
	if _, _, known := n.runtimes.belongs(id); known { // runtime ownership is independent of local state or id shape
		return true
	}
	if id == "" || !validID(id) {
		return false
	}
	n.mu.Lock()
	p := n.processes.Session(id)
	n.mu.Unlock()
	return (p != nil && p.alive()) || n.transcriptPath(id) != ""
}

func (n *Node) isManagedRuntimeLauncher(name string) bool {
	if name == "" {
		return false
	}
	if m, ok := n.managedLauncher(name); ok && m.AgentType() == "agy" {
		return true
	}
	if n.autoCompanions && !shellLauncherNames()[name] &&
		(name == agyRuntimeID || name == opencodeRuntimeID || name == kiroRuntimeID) {
		return true
	}
	if n.autoCompanionsOn() && hasDiscoveredAgyWrapperEnv(name) {
		return true
	}
	return false
}

// pendingAutoCompanionRuntime is the built-in companion (agy, opencode, kiro) whose own id prefixes id ("agy-…") when
// this node supervises the built-in companions; it does not say whether that companion is connected now.
func (n *Node) pendingAutoCompanionRuntime(id string) (string, bool) {
	if isAgyDesktopSessionID(id) {
		if n.runtimeHost != nil && n.runtimeHost.agyDesktopStarting() {
			return agyDesktopRuntimeID, true
		}
		return "", false
	}
	if !n.autoCompanionsOn() || !runtimeSessionID(id) {
		return "", false
	}
	for _, rtID := range []string{agyRuntimeID, opencodeRuntimeID, kiroRuntimeID} {
		if strings.HasPrefix(id, rtID+"-") {
			return rtID, true
		}
	}
	return "", false
}

// autoCompanionsOn: this node supervises the built-in companions: a stdio node sets it on itself, a resident node
// (`personad node --attach`) on the runtime host its connections share.
func (n *Node) autoCompanionsOn() bool {
	return n.autoCompanions || (n.runtimeHost != nil && n.runtimeHost.autoCompanions)
}

// runtimeResumablePending reports whether id looks like an existing runtime conversation whose runtime has not yet
// connected or finished pushing its first session list after a node restart.
func (n *Node) runtimeResumablePending(id, launcher string) bool {
	if id == "" || n.runtimes == nil {
		return false
	}
	var st sessionState
	var hasState bool
	if n.state != nil {
		st, hasState = n.state.get(id)
	}
	rl := launcherOr(st.Launcher, launcher)
	rt := n.assistantRuntime(rl)
	if rt == nil && launcher != "" && launcher != rl {
		rt = n.assistantRuntime(launcher)
	}
	if rt == nil && runtimeSessionID(id) {
		rt, _ = n.runtimes.assistantRuntimeByPrefix(id)
	}
	if rt != nil {
		return !rt.listedSessions()
	}
	if hasState && (runtimeSessionID(id) || st.EngineRuntime != "" || st.RemoteAgent || n.isManagedRuntimeLauncher(rl)) {
		return true
	}
	if n.isManagedRuntimeLauncher(launcher) {
		return true
	}
	if runtimeSessionID(id) {
		if _, pending := n.runtimes.unlistedAssistantRuntime(); pending {
			return true
		}
		if _, pending := n.pendingAutoCompanionRuntime(id); pending {
			return true
		}
	}
	return false
}

// checkAssistantResumable verifies that a resume_only send may continue conversation id.
// Unlike assistantResumable, it distinguishes a truly missing conversation ("is gone") from a runtime conversation
// whose owning runtime has not connected or pushed its initial session list yet after a restart (runtimeAway),
// and probes a ready runtime for older sessions outside its recent session window before concluding gone.
func (n *Node) checkAssistantResumable(ctx context.Context, id, launcher string) error {
	if n.assistantResumable(id) {
		return nil
	}
	if id == "" {
		return fmt.Errorf("conversation %s is gone", id)
	}
	if n.state != nil && n.state.isLoading() {
		if err := n.state.loaded(ctx); err != nil {
			return err
		}
		if n.assistantResumable(id) {
			return nil
		}
	}
	var st sessionState
	var hasState bool
	if n.state != nil {
		st, hasState = n.state.get(id)
	}
	if st.SegmentOperation != "" && st.AwaitingFirstMessage && validID(id) && !st.RuntimeAssistant && n.assistantRuntime(st.Launcher) == nil {
		// An empty Claude start has no transcript. Its reserved ID can be opened with --session-id again.
		agent, _ := n.assistantAgent(ctx, st.Launcher)
		switch agent {
		case "claude":
			return nil
		case "codex":
			return missingSegmentGeneration(ctx)
		}
	}
	if n.runtimes == nil {
		return fmt.Errorf("conversation %s is gone", id)
	}
	rl := launcherOr(st.Launcher, launcher)
	rt := n.assistantRuntime(rl)
	if rt == nil && launcher != "" && launcher != rl {
		rt = n.assistantRuntime(launcher)
	}
	if rt == nil && runtimeSessionID(id) {
		rt, _ = n.runtimes.assistantRuntimeByPrefix(id)
	}
	if rt != nil {
		if !rt.listedSessions() {
			return n.runtimeAway(ctx, cmp.Or(rt.label(), rl))
		}
		if !hasState {
			return fmt.Errorf("conversation %s is gone", id)
		}
		if gone := n.runtimes.goneOf(id); gone != nil {
			return fmt.Errorf("conversation %s is gone", id)
		}
		if rt.peer == nil {
			return n.runtimeAway(ctx, cmp.Or(rt.label(), rl))
		}
		cctx, cancel := context.WithTimeout(ctx, runtimeClaimTimeout)
		var page struct {
			Items []json.RawMessage `json:"items"`
		}
		err := rt.peer.Call(cctx, "session.items", map[string]any{"session_id": id, "limit": 1}, &page)
		cancel()
		if hasSession(err) {
			n.runtimes.claim(rt, id)
			return nil
		}
		if rpcCode(err) == codeNotFound {
			n.runtimes.unclaim(id, err)
			return fmt.Errorf("conversation %s is gone", id)
		}
		return n.runtimeAway(ctx, cmp.Or(rt.label(), rl))
	}
	if hasState && (runtimeSessionID(id) || st.EngineRuntime != "" || st.RemoteAgent || n.isManagedRuntimeLauncher(rl)) {
		return n.runtimeAway(ctx, cmp.Or(rl, st.EngineRuntime))
	}
	if n.isManagedRuntimeLauncher(launcher) {
		return n.runtimeAway(ctx, launcher)
	}
	if runtimeSessionID(id) {
		if label, pending := n.runtimes.unlistedAssistantRuntime(); pending {
			return n.runtimeAway(ctx, cmp.Or(rl, label))
		}
		if rtID, pending := n.pendingAutoCompanionRuntime(id); pending {
			return n.runtimeAway(ctx, cmp.Or(rl, rtID))
		}
	}
	return fmt.Errorf("conversation %s is gone", id)
}

type sendTraceKey struct{}

// assistantInputOrigin resolves an existing conversation's origin for both content checks and sends.
func assistantInputOrigin(st sessionState, requested modelExecution, resume bool) (origin string, known bool) {
	return nodeassistant.InputOrigin(requested.Origin, requested.OriginKnown, st.OriginKnown, resume, st.Origin)
}

// assistantSend delivers a user message, starting or restarting the headless claude when needed.
// id == "" starts a new conversation and returns its id.
func (n *Node) assistantSend(ctx context.Context, id, cwd, launcher, text string, images []proto.Image, mode, effort string, options ...modelExecution) (_ string, sendErr error) {
	if webBundleSessionReserved(id, newIDFrom(ctx)) {
		return "", errWebBundleReviewSession
	}
	if text != "" || len(images) != 0 {
		n.inputCacheWarm(id)
	}
	clientID, _ := ctx.Value(sendTraceKey{}).(string)
	timing := telemetry.NodeSendIn(ctx, n.logf, proto.SendTraceID(clientID), rpc.CallerTrace(ctx)).Via("assistant")
	defer func() { timing.End(sendErr) }() // the node's span of the send, unless input_written ended it
	timing.Mark("assistant_received", true)
	if launcher != "" && !validNodeLauncherName(launcher) {
		return "", fmt.Errorf("invalid launcher %q", launcher)
	}
	if id != "" || newIDFrom(ctx) != "" {
		if err := n.awaitStateLoaded(ctx); err != nil {
			return "", err
		}
	}
	strictRuntime := n.strictRuntimeSession(id, executionOption(options).Strict)
	if id != "" && !validID(id) && !n.runtimeAssistant(id) && !strictRuntime {
		return "", fmt.Errorf("invalid session id %q", id)
	}
	externalLauncher := launcher
	if externalLauncher == "" && id != "" {
		if saved, ok := n.state.get(id); ok {
			externalLauncher = saved.Launcher
		}
	}
	if proto.IsExternalLauncher(externalLauncher) {
		key := cmp.Or(id, newIDFrom(ctx))
		if key != "" {
			var finish func()
			ctx, finish = n.beginExternalStartup(ctx, key)
			defer finish()
		}
	}
	var previousStopAt int64
	if id != "" {
		release, err := n.beginInput(ctx, id)
		if err != nil {
			return "", err
		}
		defer release()
		state, _ := n.state.get(id)
		previousStopAt = state.StopCauseAt
		if err := n.a2aSendReady(ctx, id); err != nil {
			return "", err
		}
	}
	if state, ok := n.state.get(id); ok && state.SegmentRetired {
		return "", refusal("conversation_retired", i18n.T(i18n.From(ctx), "rpc-errors.conversation_retired"), nil)
	}
	if externalStartupOf(ctx) != nil && ctx.Err() != nil {
		return "", externalAdapterError(ctx, ctx.Err())
	}
	timing.Mark("typing_locked", true)
	n.mu.Lock()
	runningProc := n.processes.Session(id)
	n.mu.Unlock()
	if err := n.checkLiveAssistantDir(runningProc); err != nil {
		return "", err
	}
	if err := turnresume.SendGate(ctx, n, id); err != nil {
		return "", err
	}
	if strings.HasPrefix(clientMsgIDFrom(ctx), "model-retry:") {
		st, _ := n.state.get(id)
		if st.StopCause != "" && !st.StopCause.AllowsSupervisorResume() {
			return "", n.stoppedRefusal(id)
		}
		if st.TaskExecution {
			return "", errAssistantRecoveryCancelled // a stale manager wake cannot take over the task's strict retry
		}
	}
	recovery, restart := assistantRecoveryOf(ctx)
	recoverySwitched := false
	var recoveryProc *assistantProc
	var recoveryTasksRevision uint64
	if recovery != nil {
		n.mu.Lock()
		valid := n.recoveryReg().Lookup(id) == recovery
		recoverySwitched = valid && recovery.switched
		p := n.processes.Session(id)
		n.mu.Unlock()
		if !valid {
			return "", errAssistantRecoveryCancelled
		}
		restart = restart || p.cacheWarmTripped()
		if restart {
			if p == nil {
				return "", errAssistantRecoveryTasks
			}
			// A successful explicit empty list is the only proof that a restart kills no background work.
			if p.cx != nil {
				if !p.cx.syncTasks(ctx) {
					return "", errAssistantRecoveryTasks
				}
			} else if p.agent == "claude" {
				p.syncClaudeTasks(ctx)
			}
			p.mu.Lock()
			safe := p.tasksEmptyLocked()
			recoveryProc, recoveryTasksRevision = p, p.tasksRevision
			p.mu.Unlock()
			if !safe {
				return "", errAssistantRecoveryTasks
			}
			// The old process stops below, once the new start is checked: one refused here keeps the conversation (#3495).
		}
	} else {
		n.cancelAssistantRecovery(id)
	}
	restartForRecovery := recovery != nil && restart
	resume := id != ""
	if resume && recovery == nil {
		// Never replay a refused target from a logical segment or a stale pick.
		if pendingMode, pendingEffort, failed := n.assistantExec().PendingModes(id); failed && (pendingMode != "" && mode == pendingMode || pendingEffort != "" && effort == pendingEffort) {
			return "", refusal(proto.CodeModesUnsupported, i18n.T(i18n.From(ctx), "rpc-errors.session_modes_unavailable"), map[string]any{"delivered": "none"})
		}
		if err := n.flushConversationEdit(ctx, id); err != nil {
			return "", err
		}
	}
	st, _ := n.state.get(id)
	if resume && cwd == "" && st.Cwd == "" {
		cwd = n.resolvedCodexAssistantDir(id, st, nil)
	}
	if executionOption(options).Strict {
		if err := n.checkTaskDirectory(id, cwd, launcher); err != nil {
			return "", err
		}
		_, _, strictRuntime = n.runtimes.belongs(id)
	}
	// External authority and the raw runtime must be checked before guest/resume normalization can replace options.
	requested := executionOption(options)
	callerModeExplicit := requested.PermissionModeExplicit && mode != ""
	public := requested.Public // audience belongs to this input, even when launcher normalization replaces execution
	requestedLauncher := launcherOr(launcher, st.Launcher)
	if proto.IsExternalLauncher(requestedLauncher) || requested.External != nil {
		bindingID := id
		if bindingID == "" {
			bindingID = newIDFrom(ctx)
		}
		if err := n.checkExternalAssistant(ctx, bindingID, requestedLauncher, requested, false); err != nil {
			return "", err
		}
	}
	// Read and consume the one-shot choice before guest or launcher normalization can replace options. A resumed send
	// must never lose an explicit tier and quietly continue on the thread's current speed.
	startTier := executionOption(options).ServiceTier
	if startTier != "" {
		options = slices.Clone(options)
		for i := range options {
			options[i].ServiceTier = ""
		}
		if resume {
			return "", nodeassistant.ServiceTierRefusal(ctx, "assistant_service_tier_start_only")
		}
	}
	if err := n.validAssistantModes(ctx, launcherOr(launcher, st.Launcher), mode, effort); err != nil {
		return "", err
	}
	isMain, mainWindow := executionOption(options).IsMain, executionOption(options).MainCompactWindow
	isLeader := executionOption(options).IsLeader
	policy := executionOption(options).SupervisionInstructions
	policyResolved := executionOption(options).SupervisionResolved || policy != ""
	policyRole := executionOption(options).SupervisionRole
	policyRoleResolved := executionOption(options).SupervisionRoleResolved || policyRole != assistantwire.SupervisionRoleNone
	stoppedBackgroundTasks := stoppedBackgroundTasksFrom(ctx)
	if !policyResolved {
		policy = st.SupervisionInstructions
	}
	// The tone card follows its own key: absent keeps the stored card (an A2A delivery, a node-local send), "" clears it.
	style := executionOption(options).StyleInstructions
	if !executionOption(options).StyleResolved && style == "" {
		style = st.StyleInstructions
	}
	systemPrompt := executionOption(options).SystemPrompt
	if !executionOption(options).SystemPromptResolved && systemPrompt == "" {
		systemPrompt = st.SystemPrompt
	}
	if !policyRoleResolved {
		if !policyResolved {
			policyRole = st.SupervisionRole
		} else {
			policyRole = assistantwire.SupervisionRoleNone
		}
	}
	interject := executionOption(options).Interject // this message, not the conversation (assistant_interject.go)
	if len(options) == 0 {
		isMain, mainWindow = st.IsMain, st.MainCompactWindow
		isLeader = st.IsLeader
	}
	// A guest conversation (assistant_guest.go): a new one asked for, or one that is.
	guest, guestKind, guestWebRead := st.Guest, st.GuestKind, st.GuestWebRead
	guestIsRoom := false
	if !resume {
		guest, guestKind, guestWebRead = guestFrom(ctx), guestKindFrom(ctx), guestWebReadFrom(ctx)
		if guest == nil && guestKind == "" {
			// Refuse starting an unisolated (non-guest) assistant (Claude, Codex, etc.) inside a guest/room directory
			// or colliding with an existing guest/meeting-room session ID via new_session_id.
			if newID := newIDFrom(ctx); newID != "" {
				if isGuest, isRoom, _, _, _ := n.guestSessionInfo(newID, cwd); isGuest {
					if isRoom {
						return "", errRoomRecord
					}
					return "", errGuestAgent
				}
			}
			if n.roomCwd(cwd) {
				return "", errRoomRecord
			}
			if n.guestExtensionCwd(cwd) {
				return "", errGuestAgent
			}
		} else {
			guestIsRoom = guestKind == guestMeeting || n.roomCwd(cwd)
			effectiveKind := guestKind
			if guestIsRoom {
				effectiveKind = guestMeeting
			}
			if checkGuestToolsForKind(effectiveKind, guest) != nil {
				if guestIsRoom {
					return "", errRoomRecord
				}
				return "", errGuestAgent
			}
		}
	} else {
		isGuest, isRoom, infoKind, infoTools, _ := n.guestSessionInfo(id, cwd)
		if isGuest {
			guestIsRoom = isRoom
			// A guest (including a meeting's room or corrupted .persona/guest record) is never resumed without its
			// validated tool list: without it its process would run with the owner assistant's built-in tools and setup.
			effectiveKind := infoKind
			if isRoom {
				effectiveKind = guestMeeting
			}
			if checkGuestToolsForKind(effectiveKind, infoTools) != nil {
				if isRoom {
					return "", errRoomRecord
				}
				return "", errGuestAgent
			}
			guest = infoTools
			if guestKind == "" {
				guestKind = infoKind
			}
			if isRoom && st.GuestKind != guestMeeting {
				guestKind, st.GuestKind = guestMeeting, guestMeeting
				n.state.update(id, func(v *sessionState) bool {
					v.GuestKind = guestMeeting
					return true
				})
			}
		}
	}
	if guest == nil && requested.Visitor {
		if resume && !st.Visitor && !n.isVisitorSession(id) {
			return "", nodekit.ErrVisitorMismatch
		}
		if !resume && newIDFrom(ctx) != "" {
			if existing, ok := n.state.get(newIDFrom(ctx)); ok && !existing.Visitor {
				return "", nodekit.ErrVisitorMismatch
			}
		}
	}
	visitor := guest == nil && ((!resume && requested.Visitor) || st.Visitor || n.isVisitorSession(id))
	router, routerErr := resolveRouterSessionState(requested.SessionProfile, st.SessionProfile, resume)
	if guest == nil && !visitor {
		if routerErr != nil {
			return "", routerErr
		}
		if router {
			if mode, routerErr = resolveRouterMode(true, mode, callerModeExplicit); routerErr != nil {
				return "", refusal(assistantwire.CodeRouterPermissionUnsupported, routerErr.Error(), nil)
			}
		}
	} else {
		router = false
	}
	if guest != nil && mode != "" && mode != proto.ModeDefault {
		// Guests (both Claude and runtime) never escalate permission mode or inherit persisted/cached non-default modes.
		mode = ""
	}
	if visitor {
		mode = proto.ModeDefault
	}
	origin, originKnown := assistantInputOrigin(st, requested, resume)
	if resume && requested.OriginDecisionRequired && !originKnown && guest == nil && !visitor {
		// A pre-upgrade record has no ordinary-origin decision. Neither an older manager's send nor a non-empty caller
		// origin proves one; wait for the new manager's explicit origin_known instead of starting ordinary built-ins.
		return "", assistantStartupRefusal(errAssistantOriginUnknown)
	}
	if mode == "" && guest == nil && !visitor {
		var running, onRuntime bool
		var runtimeAgent string
		if resume {
			n.mu.Lock()
			p := n.processes.Session(id)
			running = p != nil && p.alive()
			n.mu.Unlock()
			if row, h, ok := n.runtimes.rowOf(id); ok {
				onRuntime = true
				running = row.Status != proto.StatusOffline
				runtimeAgent = cmp.Or(row.Agent, h.agent())
			} else {
				_, _, runtimeOwned := n.runtimes.belongs(id)
				onRuntime = runtimeOwned || n.runtimeAssistant(id)
			}
		}
		// A deliberate conversation choice wins. For Claude Code and TRAE, a stopped/new process follows the manager's current
		// default; legacy AppMode/transcript evidence is used only when an older manager supplied no default. Other
		// agents always keep that legacy precedence, and a live process keeps its mode until a later stopped resume.
		if st.AppModeExplicit {
			mode = st.AppMode
		}
		if mode == "" && !running && requested.DefaultPermissionMode != "" {
			defaultAgent := ""
			if resume {
				if onRuntime {
					defaultAgent = cmp.Or(runtimeAgent, assistantOnRuntime)
				} else {
					defaultAgent = n.conversationAgent(id)
				}
			}
			if defaultAgent == "" {
				defaultAgent, _ = n.assistantAgent(ctx, launcherOr(requestedLauncher, "claude"))
			}
			if defaultAgent == "claude" || defaultAgent == traexAgent ||
				(!resume && defaultAgent == cursorAgent && cursor.ECursorACPPermissionModes.Has(requested.DefaultPermissionMode)) {
				mode = requested.DefaultPermissionMode
			}
		}
		if mode == "" {
			mode = st.AppMode
		}
		if mode == "" {
			mode = cmp.Or(n.assistantModeOf(id), proto.ModeBypass)
		}
	}
	if origin == originInbox && guest == nil {
		// Only the manager's dedicated field may carry the AI twin's own saved mode. The generic caller mode and an older
		// manager's missing field stay in default. A live process keeps its mode; a new or stopped process uses the setting.
		alreadyInbox := st.Origin == originInbox
		keepCurrent := false
		if resume && alreadyInbox {
			n.mu.Lock()
			p := n.processes.Session(id)
			keepCurrent = p != nil && p.alive()
			n.mu.Unlock()
			if !keepCurrent {
				if row, _, ok := n.runtimes.rowOf(id); ok && row.Status != proto.StatusOffline {
					keepCurrent = true
				}
			}
		}
		current := ""
		if keepCurrent {
			// The incoming generic mode is caller-controlled, not evidence of what this process runs. Read the live
			// conversation's actual mode so neither an old nor a current manager can elevate it through that field.
			current, _ = n.modesOf(id)
			current = cmp.Or(current, st.AppMode, proto.ModeDefault)
		}
		mode = inboxPermissionMode(requested.InboxPermissionMode, current, keepCurrent)
	}
	if err := checkFileReferenceAudience(ctx, text, origin, guest != nil || visitor, public); err != nil {
		return "", err
	}
	if guest != nil || visitor {
		if refs, err := assistantskills.References(text); err != nil || len(refs) != 0 {
			return "", skillSelectionError(assistantskills.ErrReference)
		}
		if guest != nil && resume {
			launcher, options = "", nil // it keeps what it started on (the hub sends none either)
		}
	}
	crossEngineResume := false
	own, switched, err := n.assistantResumeLauncher(ctx, id, launcher, st)
	if err != nil {
		return "", err
	}
	if switched && !strictRuntime {
		if executionOption(options).Strict {
			return "", errors.New("task execution context differs from this conversation; start a new conversation")
		}
		n.logger.Printf("assistant %s: resumes on %s, the kind of agent it was started on, not on %s", short(id), launcherOr(own, st.Launcher), launcher)
		launcher, options = own, nil // the model picked for the other launcher is not this one's
		crossEngineResume = true
	}
	execution := executionOption(options)
	turnresume.ArmFlags(ctx, &execution.TurnResumeToolsDisabled, &execution.OriginDecisionRequired)
	execution.Public = public
	execution.Origin = origin
	// A new conversation has no legacy origin to recover. A resumed one gets here only with the manager's explicit
	// decision or a previously persisted one; internal sends retain the decision already in session state.
	execution.OriginKnown = originKnown
	execution.Visitor = visitor
	if router {
		execution.SessionProfile = assistantwire.SessionProfileRouter
	}
	if execution.Source.Role == "" {
		execution.Source = st.ModelSource
	}
	// An agent runtime's launcher, or a conversation one runs (assistant_runtime.go): it keeps its model; the node
	// keeps the conversation's state, snapshot, mode and memory.
	rl := launcherOr(launcher, st.Launcher)
	if proto.IsExternalLauncher(rl) {
		if router {
			return "", refusal(assistantwire.CodeRouterRuntimeUnsupported, "external launchers do not support isolated router sessions", nil)
		}
		if visitor {
			n.logVisitorWithoutIsolation(cmp.Or(id, newIDFrom(ctx)), rl)
		}
		execution.IsMain = isMain && guest == nil && !visitor
		bindingID := id
		if bindingID == "" {
			bindingID = newIDFrom(ctx)
		}
		if err := n.checkExternalAssistant(ctx, bindingID, rl, execution, false); err != nil {
			return "", err
		}
	}
	// Cursor ACP main-assistant route (cursoracp_assistant.go): keeps Caps.Assistant=false and authorizes
	// MCP strictly via Node.cursorAssistantRoots root-PID lineage binding.
	if cursorH, cursorRuns := n.cursorAssistantRoute(id, rl); cursorH != nil || cursorRuns || n.cursorAssistantLauncher(rl) {
		infoGuest := false
		if id != "" {
			infoGuest, _, _, _, _ = n.guestSessionInfo(id, cwd)
		}
		if err := nodekit.OwnersOnly(ctx, guest != nil || infoGuest, visitor, errGuestAgent); err != nil {
			return "", err
		}
		if router {
			return "", refusal(assistantwire.CodeRouterRuntimeUnsupported, "cursor ACP does not support isolated router sessions", nil)
		}
		if startTier != "" {
			return "", nodeassistant.ServiceTierRefusal(ctx, "assistant_service_tier_unsupported")
		}
		if id != "" && !cursorRuns {
			return "", nodeassistant.AgentSwitchNewConversationRefusal(ctx)
		}
		if err := n.checkSessionFileCwd(ctx, id, cwd, text, st); err != nil {
			return "", err
		}
		skillCwd := n.runtimeAssistantCwd(id, cwd, st)
		selected, err := n.selectedSkills(ctx, id, skillCwd, rl, text, execution)
		if err != nil {
			return "", err
		}
		superviseRoundFrom(ctx).set(roundKept, roundWhyUnsupported)
		return n.assistantSendCursorACP(ctx, cursorH, id, cwd, rl, text, images, mode, effort, execution, isMain, callerModeExplicit, origin, originKnown, selected)
	}
	onRuntime, runs := n.assistantRuntimeRoute(id, rl, strictRuntime)
	if nodekit.VisitorBinding(ctx) != "" && !n.runtimeSupportsGuest(onRuntime) || nodekit.VisitorRuntime(ctx) != "" && (onRuntime == nil || id != "") {
		return "", nodekit.ErrVisitorMismatch
	}
	if strings.HasPrefix(rl, agyProfilePrefix) && onRuntime == nil && !runs {
		return "", errors.New("agy-profile: a local Antigravity companion is required")
	}
	if onRuntime != nil || runs {
		infoGuest := false
		if id != "" {
			infoGuest, _, _, _, _ = n.guestSessionInfo(id, cwd)
		}
		isGuest := guest != nil || infoGuest
		if isGuest {
			targetRuntime := onRuntime
			if targetRuntime == nil && id != "" {
				var label string
				var known bool
				targetRuntime, label, known = n.runtimes.belongs(id)
				if targetRuntime == nil && known {
					return "", n.runtimeAway(ctx, cmp.Or(label, rl))
				}
			}
			if !n.runtimeSupportsGuest(targetRuntime) {
				return "", errGuestAgent
			}
			mode = proto.ModeDefault
		}
		if visitor && !isGuest {
			ctx = nodekit.WithVisitor(ctx)
			mode = proto.ModeDefault
		}
		var fileRuntime *runtimeConn
		if refs, err := promptcontent.Files(text); err != nil || len(refs) > 0 {
			var ok bool
			fileRuntime, ok = n.promptFileRuntimeFor(id, launcher, onRuntime, runs)
			if !ok {
				return "", fileRuntimeUnsupported(ctx)
			}
		}
		if origin == originInbox && !isGuest {
			targetRuntime := onRuntime
			if targetRuntime == nil && id != "" {
				var label string
				var known bool
				targetRuntime, label, known = n.runtimes.belongs(id)
				if targetRuntime == nil && known && st.Origin == originInbox {
					return "", n.runtimeAway(ctx, cmp.Or(label, rl))
				}
			}
			if !n.runtimeSupportsInbox(targetRuntime) {
				// External runtimes and older companions do not attest origin before tool/MCP loading. Refuse rather
				// than leave an unguarded startup window; verified built-in Antigravity, Claude, and Codex enforce I1-I11.
				return "", refusal(
					proto.CodeLauncherIncompatible,
					i18n.T(i18n.From(ctx), "rpc-errors.inbox_launcher_unsupported"),
					map[string]any{"retryable": false, "reason": "inbox_launcher_unsupported"},
				)
			}
			if resume && !originKnown {
				return "", assistantStartupRefusal(errAssistantOriginUnknown)
			}
			if mode == "auto" || mode == proto.ModePlan {
				mode = proto.ModeDefault
			}
		}
		if startTier != "" {
			return "", nodeassistant.ServiceTierRefusal(ctx, "assistant_service_tier_unsupported")
		}
		if execution.ConfigDir != "" && !isGuest {
			return "", errors.New(assistantwire.ConfigDirClaudeOnly)
		}
		if !execution.Orchestrator.Empty() {
			if onRuntime == nil {
				_, label, _ := n.runtimes.belongs(id)
				return "", n.runtimeAway(ctx, cmp.Or(rl, label))
			}
			if onRuntime.agent() != agyAgent {
				return "", refusal("unsupported", "orchestrator settings require an Antigravity runtime", nil)
			}
		}
		if id != "" && (onRuntime == nil || !runs) && !(runs && launcher == "") { // another kind of agent than its own
			return "", nodeassistant.AgentSwitchNewConversationRefusal(ctx)
		}
		if err := n.checkSessionFileCwd(ctx, id, cwd, text, st); err != nil {
			return "", err
		}
		skillCwd := n.runtimeAssistantCwd(id, cwd, st)
		fileLauncher := rl
		if fileLauncher == "" && fileRuntime != nil {
			fileLauncher = fileRuntime.id()
		}
		files, err := n.selectedFiles(ctx, text, skillCwd, fileLauncher, execution.Runtime)
		if err != nil {
			return "", err
		}
		if len(files) > 0 {
			cwd = skillCwd
		}
		selected, err := n.selectedSkills(ctx, id, skillCwd, rl, text, execution)
		if err != nil {
			return "", err
		}
		if len(files) > 0 {
			text += "\n\n" + prompts.RenderAssistantSelectedFiles(files, agentPromptLanguage(ctx))
		}
		eff := effort
		if eff == "" {
			eff = execution.Effort
		}
		execution.SystemPrompt = systemPrompt
		ctx = context.WithValue(ctx, runtimeCacheExecutionKey{}, execution)
		ctx = withRuntimeOrchestrator(ctx, execution.Orchestrator)
		ctx = withRuntimeInterject(ctx, interject)
		ctx = context.WithValue(ctx, runtimeMainConversationKey{}, isMain && guest == nil)
		superviseRoundFrom(ctx).set(roundKept, roundWhyUnsupported) // a runtime keeps its own context (assistant_round.go)
		return n.assistantSendRuntime(telemetry.WithNodeSend(ctx, timing), onRuntime, id, cwd, rl, text, images, mode, execution.Public, execution.Strict, callerModeExplicit, origin, originKnown, selected, previousStopAt, execution.Model, eff, policy, style)
	}
	if !execution.Orchestrator.Empty() {
		return "", refusal("unsupported", "orchestrator settings require an Antigravity runtime", nil)
	}
	if len(options) == 0 || (execution.Fingerprint == "" && execution.Model == "") {
		if launcher == "" || launcher == st.Launcher {
			// What it ran, with this message's claude_interactive: the manager's switch, sent with every message, not a
			// model pick (assistant_tui.go). Without it a message that picks no model (a supervision message, a relay)
			// started claude -p, and restarted a conversation that runs interactive Claude Code.
			execution = modelExecution{Source: execution.Source, CacheKeepalive: execution.CacheKeepalive, Strict: execution.Strict, Model: st.Model, Effort: st.ModelEffort, UseEffort: st.ModelFingerprint != "", Fingerprint: st.ModelFingerprint, SupervisionInstructions: st.SupervisionInstructions, SupervisionRole: st.SupervisionRole, StyleInstructions: st.StyleInstructions, SessionProfile: assistantwire.SessionProfile(st.SessionProfile), SystemPrompt: st.SystemPrompt, Origin: origin, OriginKnown: originKnown, Visitor: visitor, Interactive: execution.Interactive, FollowsSetting: execution.FollowsSetting || st.FollowsSetting || (crossEngineResume && requested.FollowsSetting), PersistedModel: st.Model != "" && guest == nil && !visitor}
		}
	}
	if launcher != "" && st.Launcher != "" && launcher != st.Launcher && execution.Fingerprint == "" {
		execution.UseEffort = true
		execution.Fingerprint = "launcher-default"
	}
	execution.Public = public
	if effort != "" {
		execution.Effort = effort
	}
	if execution.PersistedModel && execution.Model != "" && !proto.ValidModelID(execution.Model) {
		execution.Model, execution.Effort, execution.UseEffort, execution.Fingerprint, execution.PersistedModel = "", effort, true, "launcher-default", false
	}
	if err := execution.checkModel(); err != nil {
		return "", err
	}
	if err := n.validAssistantModes(ctx, rl, "", execution.Effort); err != nil {
		return "", err
	}
	if launcher == "" && id != "" {
		launcher = st.Launcher
	}
	if launcher == "" && resume && n.conversationAgent(id) == "codex" {
		launcher = "codex"
	}
	if launcher == "" {
		launcher = "claude"
	}
	if err := n.ensureManaged(ctx, launcher); err != nil { // the conversation's own provider (managed.go)
		return "", err
	}
	if execution.PersistedModel && execution.Model != "" {
		n.sanitizePersistedModel(ctx, id, launcher, st, &execution, crossEngineResume, isMain || st.IsMain || execution.FollowsSetting, effort)
	}
	if crossEngineResume && execution.Model == "" && execution.Fingerprint == "" && guest == nil {
		execution.UseEffort = true
		execution.Fingerprint = "launcher-default"
	}
	execution.IsMain = isMain && guest == nil
	isSupervision := resume && ctx.Value(supervisionDeliveryKey{}) == true
	execution.supervision = isSupervision
	protected := strictProtectedExecution(execution) || n.recoveryProtected(id)
	if recovery == nil && id != "" && protected {
		// Discard a pre-upgrade fallback hold/marker. The manager's current model choice is authoritative,
		// even while that model is still quota-limited; do not probe or substitute another execution.
		n.mu.Lock()
		legacyHold := n.fallbacks[id] != nil
		n.mu.Unlock()
		if legacyHold || n.modelRecovery(id) != nil {
			n.releaseModelRecovery(id, execution.Model)
		}
	}
	if recovery == nil && id != "" && !protected && !execution.Strict && !proto.IsExternalLauncher(launcher) {
		askedModel := execution.Model
		// The fallback that answered (#3788). holdExpired is declared apart: ":=" would shadow execution in this block.
		var holdExpired bool
		execution, holdExpired = n.heldFallbackWithExpiry(id, launcher, execution)
		execution = n.applyModelRecoveryReturn(ctx, id, askedModel, execution, holdExpired)
	}
	execution.IsMain = isMain && guest == nil && !visitor
	execution.IsLeader = isLeader && guest == nil && !visitor && !execution.IsMain
	// The window the manager holds the main conversation and each leader conversation to (#7314, #15318), never a
	// guest's. Managed launchers and unmanaged native Claude launchers apply it (capWindow); anywhere else it would
	// only change the fingerprint and restart the conversation for nothing.
	execution.MainCompactWindow = 0
	if guest == nil && !visitor {
		execution.MainCompactWindow = n.mainWindowOn(launcher, mainWindow)
	}
	execution.SupervisionInstructions = st.SupervisionInstructions
	execution.SupervisionRole = st.SupervisionRole
	if policyResolved {
		execution.SupervisionInstructions = policy
		execution.SupervisionRole = policyRole
	} else if policyRoleResolved {
		execution.SupervisionRole = policyRole
	}
	execution.StyleInstructions, execution.SystemPrompt = style, systemPrompt
	if router {
		execution.SessionProfile = assistantwire.SessionProfileRouter
	}
	if guest != nil || visitor {
		execution.FixedInstructions, execution.SupervisionInstructions = "", ""
		execution.SupervisionRole = assistantwire.SupervisionRoleNone
		execution.StyleInstructions, execution.SystemPrompt, execution.SessionProfile = "", "", assistantwire.SessionProfileDefault
		if visitor {
			execution.CacheKeepalive, execution.Interactive = nil, false
		}
	}
	var existing *assistantProc
	if proto.IsExternalLauncher(launcher) {
		n.mu.Lock()
		existing = n.processes.Session(id)
		n.mu.Unlock()
	}
	if execution.Model != "" && !sameExternalProcessModel(existing, launcher, execution.Model) {
		if _, err := n.launcherModelCheck(ctx, launcher, execution.Model); err != nil {
			return "", nodekit.PreparationFailed(err) // a probe that ran out of time sent nothing
		}
		timing.Mark("model_checked", true) // a launcher probe when its kept one is stale (assistant_profile_probe.go)
	}
	execution.IsMain = isMain && guest == nil && !visitor
	agent, err := n.assistantAgent(ctx, launcher)
	if err != nil {
		return "", err
	}
	timing.Mark("agent_resolved", true)
	if agent == "codex" {
		// Neither the Claude terminal mode nor the cache refresh proxy is used by
		// the Codex app-server. Keep them out of both startup and reuse decisions.
		execution.Interactive, execution.CacheKeepalive = false, nil
	}
	if startTier != "" && agent != "codex" {
		return "", nodeassistant.ServiceTierRefusal(ctx, "assistant_service_tier_unsupported")
	}
	if guest != nil && agent != "claude" {
		return "", errGuestAgent
	}
	if visitor && agent != "claude" && agent != "codex" {
		n.logVisitorWithoutIsolation(cmp.Or(id, newIDFrom(ctx)), cmp.Or(agent, launcher))
	}
	if resume && agent == "codex" {
		if runningProc != nil && runningProc.alive() {
			cwd = runningProc.cwd
		} else if cwd, err = n.codexAssistantResumeDir(id, st); err != nil {
			return "", err
		}
	}
	asked := ""
	if agent == "claude" {
		if _, err := n.resolveClaudeModelArg(ctx, launcher, execution.Model); err != nil {
			return "", err
		}
		asked = n.startProfile(executionOption(options).ConfigDir, guestKind, resume)
		execution.ConfigDir, err = n.assistantProfileSelection(ctx, id, launcher, asked, resume)
		if err != nil {
			return "", err
		}
		timing.Mark("profile_selected", true)
	} else if executionOption(options).ConfigDir != "" {
		return "", errors.New(assistantwire.ConfigDirClaudeOnly)
	}
	execution.StartupContext = ctx
	// Validate the file scope before taking a spare or persisting a conversation.
	fileCwd := cwd
	if guest != nil {
		if fileCwd == "" {
			fileCwd = strings.TrimSpace(st.Cwd)
		}
		if err := n.checkGuestCwd(guestIsRoom, fileCwd); err != nil {
			return "", err
		}
	} else if fileCwd == "" {
		fileCwd = n.storedCwd(st.Cwd)
	}
	files, err := n.selectedFiles(ctx, text, fileCwd, launcher, execution.Runtime)
	if err != nil {
		return "", err
	}
	timing.Mark("files_selected", true)
	if len(files) > 0 {
		// An empty cwd would let a new send adopt a spare in any directory. Require the directory that was checked.
		cwd = fileCwd
	}
	{
		isolated := guest != nil || visitor
		prepCwd := cmp.Or(cwd, fileCwd)
		fixed, _ := nodeassistant.ReadPreparedInstructions(prepCwd, agent != "claude")
		sup := execution.SupervisionInstructions
		if !isolated && execution.IsMain && execution.Origin != originInbox && execution.External == nil && !n.preparedPrompt(prepCwd).direct {
			sup = nodekit.GuidedMainPolicy(prepCwd, n.preparedPrompt(prepCwd).guidedReference, execution.SupervisionRole, sup)
		}
		eff, next, frozen := nodeassistant.ResolveExecutionOpening(resume, st.Opening, isolated, nodeassistant.NewOpeningInputs(
			fixed, sup, execution.SupervisionRole, execution.StyleInstructions, execution.SystemPrompt,
		))
		execution.FixedInstructions, execution.SupervisionInstructions, execution.SupervisionRole, execution.StyleInstructions, execution.SystemPrompt = eff.Parts()
		execution.OpeningFrozen, execution.opening = frozen, next
	}
	var p *assistantProc
	var preStateWritten, spawnedHere bool
	var rewindBackupPath, rewindOrigPath string
	preDeliveryErr := func() error {
		if ctx.Err() == nil {
			return nil
		}
		err := nodekit.PreStartContextError(ctx, timing.Start())
		if proto.IsExternalLauncher(launcher) {
			err = externalAdapterError(ctx, ctx.Err())
		}
		if spawnedHere {
			n.stopAssistantProcess(id)
			n.notifySessionsSoon()
		} else if preStateWritten && id != "" {
			n.state.delete(id)
		}
		if rewindBackupPath != "" {
			n.restorePendingRewindReset(id, rewindOrigPath, rewindBackupPath)
		}
		return err
	}
	if id == "" && guest != nil {
		// Never the warm spare: it was started with the assistant's tools. Its process reads Guest from the state.
		// Under the id the hub asked for when it gave one (a meeting's room: made once, also across a restart).
		id = cmp.Or(newIDFrom(ctx), newUUID())
		n.state.put(id, sessionState{Launcher: launcher, Cwd: fileCwd, Model: execution.Model, ModelFingerprint: execution.Fingerprint, ModelEffort: execution.Effort, Guest: guest, GuestKind: guestKind, GuestWebRead: guestWebRead})
		preStateWritten = true
	} else if id == "" && (visitor || router) {
		// Visitor and router sessions never adopt a warm spare.
		if !visitor || agent != "codex" { // a visitor Codex thread has no native id yet
			id = cmp.Or(newIDFrom(ctx), newUUID())
		}
	} else if id == "" && newIDFrom(ctx) != "" && agent == "claude" {
		id = newIDFrom(ctx) // never the spare either: it has an id of its own
	} else if id == "" {
		// The spare was started without --permission-mode, and bypassPermissions can't be switched to later.
		if p = n.adoptSpareFor(cwd, launcher, mode, execution); p != nil {
			id, launcher, cwd = p.id, p.launcher, p.cwd
			p.mu.Lock()
			p.origin = origin // no model turn ran as a spare; every later MCP call now carries this conversation's origin
			p.mu.Unlock()
		} else if agent == "claude" {
			id = newUUID()
		}
	}
	if id != "" && (origin != "" || visitor || router || resume && originKnown) {
		// A Claude process can discover MCP as soon as it starts. Persist the origin/visitor/router mark before spawning it so even
		// that first request is classified as this conversation, not as an ordinary Agent with the same session id. An
		// explicitly ordinary resumed decision must also clear a persisted Inbox origin before tool selection and spawn.
		// On a new conversation, also record the requested model so session snapshots before persistAssistantSendMetadata
		// do not publish requested_model="" (launcher default) for an explicit model start.
		n.state.updateOrCreate(id, sessionState{Launcher: launcher, Cwd: fileCwd, Model: execution.Model, ModelFingerprint: execution.Fingerprint, ModelEffort: execution.Effort, Visitor: visitor}, func(v *sessionState) bool {
			v.Origin, v.OriginKnown = origin, originKnown
			v.Visitor = visitor // a visitor's record stays one (storeLocked)
			if router {
				v.SessionProfile = string(assistantwire.SessionProfileRouter)
			}
			if (origin != "" || visitor || router) && !execution.supervision {
				v.Launcher = launcher
				v.Cwd = cmp.Or(cwd, v.Cwd, fileCwd)
			}
			if !resume {
				v.Model, v.ModelFingerprint, v.ModelEffort = execution.Model, execution.Fingerprint, execution.Effort
				preStateWritten = preStateWritten || p == nil
			}
			return true
		})
	}
	// A reused warm process is already running: its profile needs no sign-in check (a spare is only adopted in the
	// start's own profile). A cold start asks before anything is spawned.
	if p == nil && agent == "claude" && !resume {
		if err := n.assistantNewProfileAuth(ctx, launcher, asked, execution.ConfigDir); err != nil {
			return "", err
		}
		timing.Mark("auth_checked", true)
	}
	timing.Mark("preflight_done", true)
	if cwd == "" {
		cwd = fileCwd
	}
	selectionSession := id
	if !resume {
		selectionSession = "" // a newly allocated Claude id has no resumable profile yet
	}
	selected, err := n.selectedSkills(ctx, selectionSession, cwd, launcher, text, execution)
	if err != nil {
		return "", err
	}
	selectedLauncher, selectedExecution := launcher, execution
	// The live snapshot the message starts with, asked for while the process starts (assistant_context.go). A new
	// Codex conversation has no id yet: it can't be the main one.
	hasInput := strings.TrimSpace(text) != "" || len(images) > 0
	snapc := make(chan contextAnswer, 1)
	if guest != nil || visitor || !hasInput || execution.Public {
		snapc <- contextAnswer{} // guests, visitors and public mentions get no owner state; empty starts leave it for the first real message
	} else {
		go func(id, cwd, query string) { snapc <- n.assistantContextForCwd(id, cwd, query) }(id, cwd, text)
	}
	if id == "" { // a new app-server conversation: the server picks the thread ID
		if err := preDeliveryErr(); err != nil {
			return "", err
		}
		if p, err = n.spawnAssistantAppServer(agent, "", cwd, launcher, false, false, mode, execution); err != nil {
			return "", assistantStartupRefusal(err)
		}
		id, spawnedHere = p.id, true
	}

	// One at a time with restoreModel and compactions on this conversation's process (model_restore.go): a restore
	// either sees the process this send made busy, or this send starts a new one after the restore closed it.
	lockedID := id
	defer n.assistantExec().Life().Take(lockedID)()
	timing.Mark("lifecycle_locked", true)
	n.mu.Lock()
	p = n.processes.Session(id)
	n.mu.Unlock()
	var why nodekit.RestartWhy // why this send starts the conversation's process instead of writing into the live one
	if resume {
		if err := n.checkLiveAssistantDir(p); err != nil {
			return "", err
		}
	}
	if restartForRecovery && p != recoveryProc {
		return "", errAssistantRecoveryTasks
	}
	// A trailing refused turn stays in the transcript and, since Claude Code rebuilds the messages of a resume from the
	// newest chain, would be merged into the next ordinary prompt. Stop the idle process that holds the refused turn in
	// memory (and its sessions/<pid>.json lock file) first, then prune the refused tail so the next spawn resumes cold
	// on clean history. Skip during immediate model-switch recovery (recovery != nil): sendAssistantRecovery sends only
	// prompts.RenderModelRetry(), which relies on the interrupted request still being in the transcript for the
	// fallback model to answer.
	// A pending rewind already leaves the refused turn out, and may go on from a line inside it: cutting the file would take
	// that line away and leave the conversation nothing to resume at.
	if agent == "claude" && id != "" && recovery == nil && (hasInput || resume) && !n.rewindPending(id) {
		canHeal := p == nil || !p.alive()
		if !canHeal {
			subagentBusy := n.hasRunningSubagent(id)
			p.mu.Lock()
			canHeal = !p.workingLocked() && len(p.tasks) == 0 && !subagentBusy
			p.mu.Unlock()
		}
		if canHeal && n.transcriptHasTrailingClaudeRefusal(id) {
			if p != nil {
				if held := n.takeAssistant(id); held != nil {
					stopAndWait([]*assistantProc{held})
				}
				n.clearTasks(id)
				p = nil
				why.Add("refusal_heal")
			}
			if pruned, clean := n.healClaudeRefusalTranscript(id); pruned {
				n.mu.Lock()
				delete(n.ctxSent, id) // a fresh process takes the whole snapshot
				n.mu.Unlock()
				if !clean { // its file went with its only turn: started again below, an empty chat meanwhile
					drop := n.startsBegun.begin(id, n.startWait())
					defer func() {
						if sendErr != nil {
							drop()
						}
					}()
				}
			}
		}
	}
	// Claude takes bypassPermissions only at start; Codex gets the policy with every turn (codexPolicy).
	if p != nil && p.alive() && p.agent != agent {
		return "", nodeassistant.AgentSwitchNewConversationRefusal(ctx)
	}
	if p.cacheWarmTripped() {
		if err := n.recycleSendCacheWarm(ctx, p, recoveryProc, recoveryTasksRevision); err != nil {
			return "", err
		}
		p = nil
		why.Add("cache_warm")
	}
	// Pending assistant rewind (#18238): consume persisted --resume-session-at anchor or first-message reset
	// before supervision-round handling. Only consumed for turns carrying real user input.
	var round spawnRound
	var forceFreshRewind bool
	if agent == "claude" && id != "" && recovery == nil && hasInput {
		var prepErr error
		round, forceFreshRewind, rewindBackupPath, rewindOrigPath, prepErr = n.prepareClaudePendingRewind(ctx, id, p)
		if prepErr != nil {
			return "", prepErr
		}
		if (round.rewind || forceFreshRewind) && p != nil {
			p = nil
			why.Add("rewind")
		}
	}
	// A round of the background supervisor resumes at the end of its first turn, in a new process (assistant_round.go):
	// the idle one stops once it settled, and the round gets the whole snapshot, the earlier ones being out of its
	// context. One that began to work meanwhile (a turn Claude Code started on its own) takes the round as before.
	joins := false // the round goes in as before because the process works: it joins that process (below)
	if r := superviseRoundFrom(ctx); r != nil && !round.rewind && !forceFreshRewind {
		round = n.superviseRound(ctx, r, id, p, agent, guest != nil)
		if round.anchor != "" && p != nil && !n.stopSettled(ctx, p) {
			r.set(roundKept, roundWhyBusy)
			n.logf("assistant %s: supervision round goes in as before (%s)", short(id), roundWhyBusy)
			round = spawnRound{}
		}
		joins = r.keptBusy()
		if round.anchor != "" {
			if p != nil {
				n.clearTasks(id) // idle, with no background task (superviseRound)
				p = nil
				why.Add("supervision_round")
			}
			n.mu.Lock()
			delete(n.ctxSent, id)
			n.mu.Unlock()
		}
	}
	// A follow-up may carry the next segment's settings while the current
	// process is still answering or waiting for approval. Keep its controls
	// and authorization unchanged; the manager keeps the next model pick.
	keepSettings := p != nil && p.alive() && (p.agent == "claude" || p.agent == "codex") && !restartForRecovery && n.conversationEditBlocked(id, p)
	askedMode, askedEffort := mode, effort // what this send asked for, if a role change restarts the process after all
	if keepSettings {
		mode, effort = "", ""
	} else if p != nil && p.launcher == launcher && p.alive() && p.fixedEffort != "" {
		if err := checkFixedAssistantEffort(p.fixedEffort, cmp.Or(effort, execution.Effort)); err != nil {
			return "", err
		}
	}
	want := mode
	if want == "" && p != nil {
		want, _ = n.modesOf(id)
	}
	// The tool set this message needs is round.toolSet: the round's when the round starts from the first turn (p is
	// gone by then), else every tool: the owner's message, a supervision message once
	// assistant.background_supervisor_keeps_context is on, any message of a manager that asks for no round, and a round
	// that goes in as before. A process a round started has fewer tools and is never idle-compacted, so once it settled
	// it is replaced by a plain --resume with every tool, compacted when idle as any other process (assistant_round.go).
	resumeToolsDisabled := turnresume.From(ctx) != nil
	routineChanged := p != nil && p.agent == "codex" && p.codexRoutine != execution.codexRoutineScope(want)
	otherTools := p != nil && (routineChanged || p.toolSet != round.toolSet || p.model.TurnResumeToolsDisabled != resumeToolsDisabled)
	if otherTools && p.round && superviseRoundFrom(ctx) == nil && recovery == nil && !resumeToolsDisabled {
		// A message that needs every tool, for a round's process at work: it waits for the turn to end (bounded), so it
		// goes into a plain resume with every tool below rather than into the round's process (assistant_round.go).
		n.awaitRoundTurn(ctx, p)
	}
	currentExecution := execution
	// A process keeps its first tool list. It is replaced only when it listed none (#35070), before the first message (an
	// owner registered after an empty start can change the tools), and on the first idle send after a compaction.
	mcpSchemaStale, catalogChecked := false, true
	refreshed := execution.opening.Refreshes(st.Opening)
	if p != nil && resume {
		p.mu.Lock()
		idle := !p.workingLocked() && !p.releaseCompaction
		p.mu.Unlock()
		if idle {
			mcpSchemaStale = n.missingPersonaMCP.RebuildPending(p.id)
			if refreshed || st.AwaitingFirstMessage {
				changed, checked := n.staleCatalog(ctx, p, st.Opening)
				mcpSchemaStale, catalogChecked = changed || mcpSchemaStale, checked
				timing.Mark("catalog_checked", true) // the hub's tool catalog (mcp.tools)
			}
			// Until Codex writes a rollout, this process is the only copy of the thread: the rebuild waits.
			if mcpSchemaStale && st.AwaitingFirstMessage && p.agent == "codex" && p.cx != nil && p.alive() {
				_, mcpSchemaStale = n.codexAssistantResumeSource(id, nil)
			}
		} else if refreshed {
			execution.opening = nil // the whole record waits for an idle process
		}
	}
	// Pin only a process this send can actually retain. A restart for tools, permissions, categories or recovery must
	// use the manager's current revision, never the old process's binding in a new process.
	categoriesStale := guest == nil && n.categoriesStale(p, cwd)
	if guest == nil && p != nil && !categoriesStale {
		n.updateLiveCategories(p, cwd) // a relaxing change, such as a tag that came after an unknown one
	}
	noAskStale := p != nil && (p.noAskStale() || p.agent == "claude" && p.mcpRevision != n.preparedMCPMounts(cwd).Revision)
	if proto.IsExternalLauncher(launcher) && p != nil && p.alive() && !otherTools && !mcpSchemaStale && !restartForRecovery && !p.needsRestartFor(want) && !noAskStale && !categoriesStale {
		execution = pinExternalExecution(p, launcher, execution)
	}
	writePolicyStale := false
	if p != nil && (p.agent == "claude" || p.agent == "codex") {
		launchPolicy, policyKnown, policyCurrent := n.assistantWriteLaunchPolicyCurrent(ctx, execution)
		timing.Mark("policy_checked", true) // the write policy, asked of the hub when the kept one is a minute old
		if !policyKnown && launchPolicy.IsZero() || !policyCurrent && execpolicy.KeepSandbox(p.writeLaunchPolicy, launchPolicy) {
			// No policy to go by (none fetched, or invalidated), or one that cannot be verified and would drop its OS
			// sandbox: the process keeps the boundary it was started with, never restarted without it (a replacement
			// started for another reason gets it through launchWritePolicy).
			launchPolicy = p.writeLaunchPolicy
		}
		writePolicyStale = !p.writeLaunchPolicy.Equal(launchPolicy)
	}
	if !keepSettings && p != nil && !otherTools && !mcpSchemaStale && !restartForRecovery && !p.needsRestartFor(want) && !noAskStale && !categoriesStale && !writePolicyStale && !n.toolSearchStale(p) {
		n.liveSwitch(ctx, p, launcher, execution) // L0: only the model or effort changed, into the running process
	}
	executionChanged := p != nil && (p.launcher != launcher || p.fingerprint != n.executionFingerprint(launcher, execution) || n.tuiEffortStale(p, execution))
	if p != nil && (!p.alive() || executionChanged || p.needsRestartFor(want) || noAskStale || mcpSchemaStale || otherTools || n.toolSearchStale(p) || categoriesStale || writePolicyStale) {
		// What makes it stale, read before anything below stops it: logged only if it is replaced.
		var stale nodekit.RestartWhy
		stale.When(!p.alive(), "dead")
		stale.When(executionChanged, "execution")
		stale.When(p.needsRestartFor(want), "mode")
		stale.When(mcpSchemaStale, "mcp_schema")
		stale.When(noAskStale, "no_ask")
		stale.When(otherTools, "tools")
		stale.When(n.toolSearchStale(p), "tool_search")
		stale.When(categoriesStale, "categories")
		stale.When(writePolicyStale, "write_boundary")
		stale.When(restartForRecovery, "recovery")
		if !restartForRecovery {
			p.refreshIdleCodexTasks(ctx, p.agent == "codex")
		}
		if err := preDeliveryErr(); err != nil {
			return "", err
		}
		runningSubagent := p.agent == "claude" && p.alive() && n.hasRunningSubagent(id)
		// A settings edit still queued (not refused) also holds them: a restart would run without it (#39586).
		queuedMode, queuedEffort, queuedFailed := n.assistantExec().PendingModes(id)
		editHeldElsewhere := keepSettings && (n.conversationEditBlocked(id, nil) || !queuedFailed && queuedMode+queuedEffort != "")
		p.mu.Lock()
		var turnRunning, pendingAsks bool
		if p.cx != nil {
			p.cx.mu.Lock()
			turnRunning, pendingAsks = p.cx.turnID != "", len(p.cx.asks) > 0
			p.cx.mu.Unlock()
		}
		originChanged := routineChanged || assistantOriginToolPolicy(p.origin) != assistantOriginToolPolicy(origin) ||
			assistantOriginToolPolicy(p.model.Origin) != assistantOriginToolPolicy(origin)
		supervisionSwitch := (execution.supervision || p.model.supervision) && (p.launcher != launcher || !sameTurn(p.model, execution))
		visitorChanged := p.visitor != visitor || p.model.Visitor != visitor || p.model.IsRouter() != router
		policyChanged := p.model.SupervisionInstructions != execution.SupervisionInstructions
		sameRoleRevision := prompts.SameRolePolicyRevision(p.model.SupervisionInstructions, execution.SupervisionInstructions, p.model.SupervisionRole, execution.SupervisionRole)
		roleChanged := policyChanged && !sameRoleRevision && !(execution.SupervisionRole != assistantwire.SupervisionRoleNone && nodeassistant.FirstRegistrationBaseline(p.model.SupervisionRole, p.model.SupervisionInstructions))
		styleWas := p.model.StyleInstructions
		// Protect active compaction, turns, background tasks, and subagents from replacement (#21579).
		foreground, compacting := p.foregroundLocked()
		active := p.busy || len(p.tasks) > 0 || runningSubagent || p.compacting || p.manual || p.releaseCompaction
		if originChanged || visitorChanged || categoriesStale || writePolicyStale || proto.IsExternalLauncher(p.launcher) || proto.IsExternalLauncher(launcher) {
			active = p.workingLocked() || runningSubagent
		}
		if otherTools {
			active = p.workingLocked() || runningSubagent || joins
		}
		if roleChanged && p.cx != nil && !p.busy && !p.compacting && !p.manual && !turnRunning && !pendingAsks && !slices.ContainsFunc(p.written, p.holdsLocked) && !(otherTools && joins) {
			// Codex background terminals never wake the conversation, which is reported idle once its turn ends: refusing a role
			// change for them, or for settings kept (#38984) only for them (stale before the refresh above too), deadlocks it for
			// good (HTTP 409, no Stop). It restarts and cleans the terminals left, a long one the user left running too; the new
			// process takes the mode and effort this send asked for, as an unblocked send's does (Codex has no fixed effort). An
			// edit queued meanwhile keeps the refusal, as before: the restart would not apply it.
			active = active && len(p.tasks) == 0
			keepSettings = keepSettings && (editHeldElsewhere || p.releaseCompaction || len(p.controls) > 0)
			if !keepSettings {
				mode, effort = askedMode, askedEffort
			}
		}
		active = active || keepSettings && (executionChanged || p.needsRestartForLocked(want)) || mcpSchemaStale && (p.workingLocked() || p.releaseCompaction) || roleChanged && (pendingAsks || turnRunning)
		cleanCodexTasks := p.cx != nil && len(p.tasks) > 0
		tasksRevision, tasksEmpty := p.tasksRevision, p.tasksEmptyLocked()
		p.mu.Unlock()
		alive := p.alive()
		// Only the tone card changed (style_instructions): wording, never a role, a model or a task's context, so it
		// never refuses a send. The same execution with the process's card is the process's own fingerprint.
		restyled := false
		if executionChanged && styleWas != execution.StyleInstructions && p.launcher == launcher && !n.tuiEffortStale(p, execution) {
			same := execution
			same.StyleInstructions = styleWas
			restyled = p.fingerprint == n.executionFingerprint(launcher, same)
		}
		if (otherTools || mcpSchemaStale) && !active && alive && !restartForRecovery && p.agent != "codex" {
			active = !n.stopSettled(ctx, p) // once it settled: one that began to work meanwhile is not cut
		}
		// #20009: a done resident Claude can retain a stale non-empty task inventory when the
		// empty background_tasks_changed that cleared its finished tasks was missed in a long-lived
		// conversation. The categories branch above then keeps the process "active" via workingLocked
		// and every later message is refused with assistant_categories_busy until the process is killed.
		// Re-sync the authoritative inventory; an empty result makes the idle process replaceable so
		// the restart below starts it with the new PERSONA_CATEGORIES. A still-listed task keeps the
		// busy refusal (the #13246 work-protection guard).
		if categoriesStale && active && !restartForRecovery && p.agent == "claude" && n.categoriesIdleRecycleAllowed(ctx, p) {
			active = false
			n.logf("assistant %s: idle resident with stale categories task inventory re-synced empty; recycling with updated categories (#20009)", short(id))
		}
		// Recovery owns the hold on its failed turn. A role change still waits for pending asks on that process.
		if active && p.alive() && (!restartForRecovery || roleChanged && pendingAsks) {
			if writePolicyStale {
				return "", errors.New(i18n.T(i18n.From(ctx), "node-write-boundary.profile_busy"))
			}
			if visitorChanged {
				return "", nodekit.ErrVisitorBusy
			}
			if originChanged {
				// Unlike a model switch, an origin change cannot queue onto the old process: its built-in tools are the
				// security boundary. Keep the old work intact and let the manager retry once the process is idle.
				return "", errAssistantOriginBusy
			}
			if proto.IsExternalLauncher(p.launcher) || proto.IsExternalLauncher(launcher) {
				return "", externalRefusal(ctx, "adapter_busy")
			}
			// An ordinary message, not one of the follow-up role's own deliveries, a supervision round or a recovery.
			ordinary := p.agent == "claude" && !isSupervision && recovery == nil && superviseRoundFrom(ctx) == nil && !execution.Strict
			if (roleChanged || supervisionSwitch) && (!ordinary || supervisionSwitch && (foreground || compacting)) {
				// Do not kill active work, or deliver a new role's message on the old system
				// policy. Manager-generated messages remain queued for an idle retry.
				return "", p.busyRefusal(ctx, "rpc-errors.assistant_supervision_busy", "rpc-errors.assistant_supervision_background_tasks")
			}
			if categoriesStale && !n.updateLiveCategories(p, cwd) {
				// Do not kill active work, or deliver a turn onto a process whose PERSONA_CATEGORIES
				// lacks newly accumulated categories or stays known while categories are unknown.
				// The send_timing trace stops at lifecycle_locked: this line says why (#13246).
				n.logf("assistant %s: refused a message: its information categories %s while the process works (%s)",
					short(id), n.categoriesChangeWord(p, cwd), p.workWord())
				return "", p.busyRefusal(ctx, "rpc-errors.assistant_categories_busy", "rpc-errors.assistant_categories_background_tasks")
			}
			if execution.Strict && executionChanged && !restyled {
				return "", errors.New("task execution context differs from this conversation; start a new conversation")
			}
			var keptOn string // what the process still runs on: it is let go once settled, so the next message starts on the current one
			switch {
			case recovery != nil:
			case otherTools && superviseRoundFrom(ctx) == nil:
				keptOn = "a supervision round's tools" // still at work after awaitRoundTurn; a round kept as busy is the round's own
			case roleChanged || supervisionSwitch:
				keptOn = "its earlier task follow-up role or model"
			case sameRoleRevision:
				keptOn = "its earlier supervision policy text" // for example after a hub upgrade
			case categoriesStale:
				keptOn = "its earlier start environment" // its commands already read the new categories
			case restyled:
				keptOn = "its earlier tone card"
			}
			if keptOn != "" {
				p.mu.Lock()
				p.retire = true
				p.retiring.Store(true)
				p.mu.Unlock()
				n.settleSoon(p)
				n.logf("assistant %s: still working: the message goes in on %s, and the process is let go once it settled", short(id), keptOn)
			}
			// Answering, or running background tasks a new process would kill: the message goes to this process on
			// what it runs, and the switch waits for the first message after it is idle. Refusing it left the user
			// unable to send while the conversation kept starting tasks (#1554).
			p.mu.Lock()
			launcher, execution = p.launcher, p.model
			execution.opening = nil // active process kept its prior opening; defer any post-compaction refresh until replacement
			if p.needsRestartForLocked(mode) {
				mode = "" // start-only: noted as applied, it would never get its new process
			}
			p.mu.Unlock()
		} else {
			if err := preDeliveryErr(); err != nil {
				return "", err
			}
			if otherTools && alive {
				n.logf("assistant %s: started with a supervision round's tools: restarted with every tool for this message", short(id)) // settled, or a recovery's restart
			}
			roleChangeCodex := roleChanged && p.cx != nil && alive
			ordinaryCodex := p.agent == "codex" && p.cx != nil && alive && !restartForRecovery && !roleChangeCodex
			cleanCodex := !restartForRecovery && cleanCodexTasks && alive
			if cleanCodex {
				n.logf("assistant %s: cleaning lingering Codex background terminals before restarting", short(id))
			}
			if restartForRecovery {
				if p != recoveryProc || !n.detachAssistantForRestart(recoveryProc, &recoveryTasksRevision, true) {
					return "", errAssistantRecoveryTasks
				}
			} else if roleChangeCodex && !n.detachAssistantForRestart(p, nil, false) {
				return "", p.busyRefusal(ctx, "rpc-errors.assistant_supervision_busy", "rpc-errors.assistant_supervision_background_tasks")
			} else if ordinaryCodex && (!tasksEmpty || !n.detachAssistantForRestart(p, &tasksRevision, false)) {
				if categoriesStale {
					return "", p.busyRefusal(ctx, "rpc-errors.assistant_categories_busy", "rpc-errors.assistant_categories_background_tasks")
				}
				return "", cacheWarmBusy(ctx)
			}
			if cleanCodex {
				p.cx.cleanBackgroundTerminals(context.WithoutCancel(ctx))
			}
			n.missingPersonaMCP.MarkRebuildAttempted(id)
			if roleChangeCodex || restartForRecovery || ordinaryCodex {
				p.forgetTaskInventory()
				p.stop()
				n.clearTasks(id)
			} else {
				n.stopAssistantProcessAndForgetTasks(id)
			}
			p = nil
			for _, r := range stale {
				why.Add(r)
			}
			if proto.IsExternalLauncher(launcher) {
				execution = currentExecution
			}
		}
	}
	// Carry origin and supervision identity past model recovery or busy process adoption.
	execution.Origin, execution.OriginKnown, execution.supervision = origin, originKnown || execution.OriginKnown, isSupervision
	// Display the explicit effort or the one folded into the model ID without sending it twice.
	noteEffort := cmp.Or(effort, modelswitch.FoldedSpecEffort(execution.Execution))
	fresh := p == nil
	if !fresh && refreshed {
		execution.opening = execution.opening.KeepTools(st.Opening, catalogChecked)
	}
	if fresh {
		if err := preDeliveryErr(); err != nil {
			return "", err
		}
	}
	if startTier == "" {
		n.noteModes(id, mode, noteEffort) // the ordinary start keeps its original ordering
	}
	turnresume.ArmFlags(ctx, &execution.TurnResumeToolsDisabled, nil)
	hasResumeTranscript := func(agent string) bool {
		return n.assistantHasResumeTranscript(id, execution.ConfigDir, agent == "claude" && !forceFreshRewind && !round.rewind)
	}
	if p != nil {
		p.mu.Lock()
		// The flag records the process's current delivery identity for busy/cancel and recovery protection; it never
		// changes the conversation's persisted model or effort.
		if execution.supervision && !p.workingLocked() {
			p.model.supervision = true
		} else if !execution.supervision {
			p.model.supervision = false
		}
		p.mu.Unlock()
	}
	var wantResume bool
	if p == nil {
		if resume {
			n.logf("assistant %s: starts its process (%s)", short(id), why)
		}
		id = codexspare.BeforeColdStart(codexSparePort{n}, resume, agent, id)
		wantResume = resume && !forceFreshRewind && (agent == "codex" || agent == traexAgent || hasResumeTranscript(agent))
		if p, err = n.spawnAssistantWith(id, cwd, launcher, wantResume, false, round, execution); err != nil {
			if perr := preDeliveryErr(); perr != nil {
				return "", perr
			}
			if errors.Is(err, errCodexAssistantThreadUnresolved) && st.SegmentOperation != "" && st.AwaitingFirstMessage {
				return "", missingSegmentGeneration(ctx)
			}
			if rewindBackupPath != "" {
				n.restorePendingRewindReset(id, rewindOrigPath, rewindBackupPath)
			}
			if execution.PersistedModel && execution.Model != "" && assistantModelRouteUnavailable(err.Error()) {
				n.noteModelRouteUnavailable(id, launcher, execution.Model)
				n.clearStalePersistedModel(id, launcher, execution.Model)
			}
			return "", assistantStartupRefusal(err)
		}
		spawnedHere = true
		if id == "" {
			id = p.id
		}
		defer codexspare.LockFor(codexSparePort{n}, lockedID, id)()
	}
	if !resume && !hasInput && execution.Strict && origin == "task" && p.agent == "codex" && p.cx != nil {
		p.cx.mu.Lock()
		raw, model := p.cx.threadID, p.cx.speedModel
		p.cx.mu.Unlock()
		if err := nodekit.PrepareScheduledCodex(ctx, raw, model, p.cx.call, codexMethodMissing, func() bool {
			_, ok := n.codexAssistantResumeSource(id, nil)
			return ok
		}); err != nil {
			n.stopAssistantProcess(id)
			return "", assistantStartupRefusal(err)
		}
	}
	if title, preparing := ctx.Value(segmentTitleKey{}).(string); preparing && p.cx != nil {
		// Codex writes the empty rollout when named. The receipt must remain resumable after idle release.
		p.cx.mu.Lock()
		rawID := p.cx.threadID
		p.cx.mu.Unlock()
		if err := p.cx.call(ctx, "thread/name/set", map[string]any{"threadId": rawID, "name": title}, nil); err != nil {
			n.logf("assistant %s: could not persist prepared Codex thread: %v", short(id), err)
			n.stopAssistantProcess(id)
			return "", refusal("missing_generation", i18n.T(i18n.From(ctx), "assistant-conversation_segments.missing_generation"), nil)
		}
	}
	if startTier != "" {
		// Acknowledge the native setting before persisting or exposing the new conversation. This process is either a
		// cold start or an adopted spare, so a refusal must stop it rather than leave an unused conversation behind.
		if err := p.cx.setSpeed(ctx, startTier); err != nil {
			n.logf("assistant %s: Codex refused service tier %q before its first turn: %v", short(id), startTier, err)
			n.stopAssistantProcess(id)
			n.notifySessions()
			return "", nodeassistant.ServiceTierRefusal(ctx, "assistant_service_tier_refused")
		}
		n.noteModes(id, mode, noteEffort)
	}
	fromRecovery := execution.FromRecovery || recoverySwitched
	n.persistAssistantSendMetadata(id, launcher, cwd, execution, fromRecovery, resume, hasInput)

	n.persistModes(id, mode, noteEffort, callerModeExplicit && origin != originInbox && guest == nil && !visitor) // after saving state, including defaults filled on resume
	if resume {
		if err := n.checkLiveAssistantDir(p); err != nil {
			return "", err
		}
	}
	// A compaction this request just ran already settled the context; do not start a second one in the idle pass.
	if compacted, err := n.explicitCompactBeforeInput(ctx, p, text, images); err != nil {
		return "", err
	} else if !compacted {
		if err := n.idleCompactBeforeInput(ctx, p); err != nil {
			return "", err
		}
	}
	// Idle compaction can trip the proxy while this send is waiting for its result. Only /compact reached the old CLI.
	if p.cacheWarmTripped() {
		if err := n.recycleSendCacheWarm(ctx, p, recoveryProc, recoveryTasksRevision); err != nil {
			return "", err
		}
		if err := preDeliveryErr(); err != nil {
			return "", err
		}
		n.logf("assistant %s: starts its process (%s)", short(id), nodekit.RestartWhy{"cache_warm_after_compaction"})
		wantResume = p.agent == "codex" || hasResumeTranscript(p.agent)
		p, err = n.spawnAssistantWith(id, cwd, launcher, wantResume, false, round, execution)
		if err != nil {
			return "", assistantStartupRefusal(err)
		}
		fresh, spawnedHere = true, true
	}
	n.noteAssistantRecoveryProcess(ctx, p)
	if !hasInput && p.cx != nil {
		// Codex has no startup settings controls; do not allocate a turn for an empty start.
		err := n.syncAssistantModes(ctx, p)
		nodeassistant.AwaitList(n.notifySessionsSoon(), listPushWait)
		if err != nil {
			return "", err
		}
		if err := finishExternalStartup(ctx); err != nil {
			return "", err
		}
		return id, nil
	}
	if hasInput && (launcher != selectedLauncher || execution != selectedExecution || len(selected) > 0 && p.agent == "claude") {
		// A new native conversation uses the file scope checked before startup. A resumed one can retain an
		// existing process's launcher and runtime while a switch waits.
		if resume && len(files) > 0 {
			files, err = n.selectedFiles(ctx, text, cwd, launcher, execution.Runtime)
			if err != nil {
				return "", err
			}
		}
		// An active process may retain its old environment while a switch waits. Never send selections to that
		// different environment simply because the display names match. Claude startup can also
		// reveal a managed-policy cache; recheck before handing exact-file instructions to it.
		selected, err = n.selectedSkills(ctx, id, cwd, launcher, text, execution)
		if err != nil {
			return "", err
		}
	}
	if len(files) > 0 && !runtimeextras.SendingHeld(ctx) { // a held message names them already
		text += "\n\n" + prompts.RenderAssistantSelectedFiles(files, agentPromptLanguage(ctx))
	}
	retryMode, retryEffort := n.modesOf(id) // retain the request before an unconfirmed control can roll it back
	// Controls do not depend on the live context. Start their acknowledged sync
	// while the snapshot RPC is pending, but join both before writing any input.
	// Busy state and context receipts still change only at the delivery boundary.
	var modec chan error
	if p.agent == "claude" {
		modec = make(chan error, 1)
		modesCtx := preparationSpent(ctx, timing.Start())
		if keepSettings && !fresh {
			modec <- nil
		} else {
			go func() { modec <- n.syncAssistantModes(modesCtx, p) }()
		}
	}
	var live string
	var stoppedNote string
	commit := func() {}
	if hasInput {
		n.passTUIInputs(ctx, p)
		answer := <-snapc
		timing.Mark("context_received", true)
		if n.contextOlder(id, answer) { // an overlapping send went first with a newer read (assistant_context.go)
			answer = n.assistantContextForCwd(id, cwd, text)
		}
		live, commit = n.turnContext(id, answer)
		text, commit = p.supervisionInput(text, ctx.Value(supervisionDeliveryKey{}) == true && recovery == nil, commit)
		if len(stoppedBackgroundTasks) > 0 {
			stoppedNote = prompts.RenderAssistantStoppedTasks(prompts.AssistantStoppedTasks{
				Tasks:    stoppedBackgroundTasks,
				Language: agentPromptLanguage(ctx),
			})
		}
	}
	if p.cx != nil {
		if resume {
			if err := n.checkLiveAssistantDir(p); err != nil {
				return "", err
			}
		}
		if err := preDeliveryErr(); err != nil {
			return "", err
		}
		p.mu.Lock()
		p.beginTurnLocked(clientID, execution, recovery, fromRecovery)
		p.printed()
		p.mu.Unlock()
		n.clearAssistantExitError(id)
		codexLive := live
		if stoppedNote != "" {
			if codexLive != "" {
				codexLive += "\n\n" + stoppedNote
			} else {
				codexLive = stoppedNote
			}
		}
		if err := p.cx.deliver(ctx, codexLive, text, images, selected...); err != nil {
			p.mu.Lock()
			p.busy = p.cx.turn() != ""
			p.mu.Unlock()
			if execution.PersistedModel && execution.Model != "" && assistantModelRouteUnavailable(err.Error()) {
				n.noteModelRouteUnavailable(id, launcher, execution.Model)
				n.clearStalePersistedModel(id, launcher, execution.Model)
			}
			if maybeDelivered(err) {
				return "", err // keep the uncertain receipt so a retry cannot send twice
			}
			return "", fmt.Errorf("send to %s: %w", p.agent, err)
		}
		n.inputAccepted(ctx, id, previousStopAt, false)
		n.commitModelChoice(id, execution)
		commit()
		nodeassistant.AwaitList(n.notifySessionsSoon(), listPushWait)
		return id, nil
	}

	// A model recovery's resend continues the failed turn its busy flag holds: no message of the owner's, so no
	// interjection (#10178).
	midTurn := recovery == nil && !fresh && p.midTurn()
	interject = interject && midTurn && !p.compactionInProgress() && !n.steerBlocked(id)
	background := interject && p.interjects()
	content := []map[string]any{}
	if live != "" {
		content = append(content, map[string]any{"type": "text", "text": live})
	}
	if stoppedNote != "" {
		content = append(content, map[string]any{"type": "text", "text": stoppedNote})
	}
	if len(selected) > 0 {
		skills := make([]prompts.AssistantSelectedSkill, len(selected))
		for i, e := range selected {
			skills[i] = prompts.AssistantSelectedSkill{Name: e.Name, Path: e.Path, Ref: e.ID}
		}
		content = append(content, map[string]any{"type": "text", "text": prompts.RenderAssistantSelectedSkills(skills)})
	}
	if midTurn {
		content = append(content, nodeassistant.InterjectNote(background))
	}
	for _, img := range images {
		content = append(content, map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": img.Mime, "data": img.Data}})
	}
	if strings.TrimSpace(text) != "" || len(images) == 0 {
		content = append(content, map[string]any{"type": "text", "text": text})
	}
	skillOwner, _ := ctx.Value(skillOwnerKey{}).(string)
	in := assistantInput{text: text, images: images, content: content, supervision: ctx.Value(supervisionDeliveryKey{}) == true, skillOwner: skillOwner, beforeWrite: turnresume.BeforeWriteHook(ctx, n, id), turn: runtimeextras.InputOf(ctx, clientMsgIDFrom(ctx))}
	in.recoverID = n.tuiOwnerInput(ctx, p, text)
	in.hubAt, _ = ctx.Value(tuiHubTimeKey{}).(time.Time)
	startAttemptsAt := time.Now()
	if fresh && !p.born.IsZero() {
		startAttemptsAt = p.born
	}
	retryLimit := assistantStartRetries
	for attempt := 1; ; attempt++ {
		if proto.IsExternalLauncher(launcher) && ctx.Err() != nil {
			return "", externalAdapterError(ctx, ctx.Err())
		}
		var controlErr error
		if attempt == 1 {
			controlErr = <-modec
		} else {
			controlErr = n.syncAssistantModes(ctx, p) // a retry has its own new process
		}
		if controlErr != nil {
			n.notifySessionsSoon() // the modes it kept, or went back to
		}
		var unconfirmed *assistantControlUnconfirmed
		timing.Mark("preparation_joined", controlErr == nil) // context may have fallen back; this marks the join, not snapshot success
		if controlErr != nil && (!fresh || ctx.Err() != nil || !errors.As(controlErr, &unconfirmed)) {
			return "", controlErr
		}
		if controlErr == nil && !hasInput {
			// Allocation and its retries confirm settings without consuming a
			// snapshot, acknowledging context, or starting a context-only turn.
			if err := finishExternalStartup(ctx); err != nil {
				return "", err
			}
			nodeassistant.AwaitList(n.notifySessionsSoon(), listPushWait)
			return id, nil
		}
		if controlErr == nil {
			if err := preDeliveryErr(); err != nil {
				return "", err
			}
			space := mcpcatalog.RequiresSpaceTools(identity.InSpace(p.cwd), p.origin == originInbox, p.guest || p.visitor, execution.Source.Routine, p.toolSet)
			if err := p.mcpStartup.EnsureReady(ctx, space, p.controlAnswer); err != nil {
				if fresh && errors.Is(err, io.EOF) && ctx.Err() == nil {
					controlErr = err
				} else {
					if ctx.Err() != nil {
						err = nodekit.PreStartContextError(ctx, timing.Start())
					} else if errors.Is(err, io.EOF) {
						err = host.Mark(errors.New(i18n.T(i18n.From(ctx), "node-assistant-start.not_delivered")), err)
					}
					n.stopAssistantProcess(id)
					n.notifySessionsSoon()
					tuisubmit.ReleaseOwner(p.inputJournal, in.recoverID)
					n.restorePendingRewindReset(id, rewindOrigPath, rewindBackupPath)
					return "", assistantStartupRefusal(err)
				}
			}
		} else if proto.IsExternalLauncher(launcher) && ctx.Err() != nil {
			return "", externalAdapterError(ctx, ctx.Err())
		}
		// Stop came first. A process started for this message, or one with no bridge to check it, does not get it.
		if tracked := p.inputJournal != ""; in.recoverID != "" && (tracked || !p.tui && p.tuiNote != "") && tuisubmit.InputStopped(n.tuiInputPath(id), in.hubAt) {
			previousStopAt = -1 // the conversation stays stopped
			if fresh || !tracked {
				err := tuisubmit.CancelInput(ctx, n.tuiInputPath(id), in.recoverID, in.hubAt, tracked)
				if fresh {
					n.stopAssistantProcess(id)
				}
				if rewindBackupPath != "" { // the rewind waits for the next message
					n.restorePendingRewindReset(id, rewindOrigPath, rewindBackupPath)
				}
				if err != nil {
					return "", refusal(notDelivered, i18n.T(i18n.From(ctx), "node-assistant-start.not_delivered"), nil)
				}
				n.scheduleTUIInputReports(id)
				n.notifySessionsSoon()
				return id, nil
			}
		}
		if attempt == 1 && interject && !background && p.midTurn() {
			issuedAt := time.Now()
			if err := interruptForSteer(ctx, func(ctx context.Context) (bool, error) {
				return false, p.control(ctx, map[string]any{"subtype": "interrupt"})
			}, func(context.Context) bool {
				p.mu.Lock()
				busy, interruptedAt := p.busy, p.interruptedAt
				p.mu.Unlock()
				a, live := n.agent(id)
				return steerrest.Settled(busy, interruptedAt, issuedAt, live, n.liveStatus(id, a, time.Now()))
			}); err != nil {
				return "", err
			}
		}
		p.mu.Lock()
		wasBusy := p.beginTurnLocked(clientID, execution, recovery, fromRecovery)
		p.printed() // Claude's idle record and transcript can still describe the previous turn.
		in.midTurn = wasBusy
		p.compacted = false // a new turn: compact again when it is idle and long
		p.partial.Reset()
		p.mu.Unlock()
		n.clearAssistantExitError(id)
		var timeout *assistantControlTimeoutError
		retryControl := errors.As(controlErr, &timeout)
		werr := controlErr
		a2aOpt := a2aPriorityFrom(ctx)
		if werr == nil {
			sentAt := time.Now()
			if a2aOpt.urgent() && wasBusy {
				werr = n.writeUrgentInput(ctx, p, in)
			} else {
				werr = p.writeInput(in) // a new id each attempt: a process that died may have written the last one down
			}
			_, in.turn = in.turn.MessageID("") // a held message's own id is for the first attempt only
			if werr == nil {
				if n.commitModelChoice(id, execution); !wasBusy {
					n.ttft.arm(id, sentAt, "")
				} else {
					markSendQueued(ctx) // written into a running turn: it joins that turn or waits for its end (assistant_queue.go)
				}
			}
			timing.Mark("input_written", werr == nil)
		}
		switch {
		case werr != nil && !fresh:
			n.stopAssistantProcess(id)
			n.notifySessionsSoon() // the modes it took, and the process gone
			return "", fmt.Errorf("send to claude: %w", werr)
		case werr != nil && !retryControl:
			werr = p.startFailure() // it is gone already: say why, not that the pipe is closed (#2581)
		case werr != nil:
			werr = fmt.Errorf("%s: %w", i18n.T(i18n.Default, "node-assistant-start.not_delivered"), werr)
		case fresh:
			werr = p.awaitStart(assistantStartWait)
			if werr != nil {
				timing.Mark("start_failed", false)
			} else {
				select {
				case <-p.ready:
					timing.Mark("process_ready", true)
				default:
					timing.Mark("start_wait_elapsed", true) // awaitStart's timeout is not observed readiness
				}
			}
		}
		if werr == nil {
			if background {
				n.backgroundForeground(p)
			} else if a2aOpt.Interrupt && wasBusy && !interject && !n.steerBlocked(id) {
				n.interruptSendNowBestEffort(p)
			}
			break
		}
		timing.Mark("start_attempt_failed", false)
		n.stopAssistantProcess(id)
		tuisubmit.ReleaseOwner(p.inputJournal, in.recoverID) // written again below, or refused
		if round.rewind {
			// Fail closed: never silently fall back to plain --resume <id>, which would expose truncated history (#18238).
			n.logf("assistant %s: rewind resume at anchor %s failed (%v); refusing without fallback", short(id), round.anchor, werr)
			return "", rewindError(rewindFailed, "Could not resume from the rewind point; your message was not sent.")
		}
		if round.anchor != "" {
			// The round's start was refused (Claude Code changed its undocumented --resume-session-at, or the anchor
			// went meanwhile): the message goes in as before, once, and the next round tries again.
			n.logf("assistant %s: the supervision round did not start from its first turn (%v); resuming it as before", short(id), werr)
			round = spawnRound{}
			superviseRoundFrom(ctx).set(roundKept, roundWhyStartFailed)
			// An unconfirmed control rolled these back; the plain fallback
			// must confirm the same request, just like an ordinary retry.
			n.noteModes(id, retryMode, retryEffort)
			n.persistModesIn(id, cwd, retryMode, retryEffort)
			if err := preDeliveryErr(); err != nil {
				return "", err
			}
			wantResume = resume && hasResumeTranscript(p.agent)
			if p, err = n.spawnAssistant(id, cwd, launcher, wantResume, false, execution); err != nil {
				return "", err
			}
			spawnedHere = true
			n.noteAssistantRecoveryProcess(ctx, p)
			continue
		}
		retryResume := resume && !wantResume && !forceFreshRewind && ctx.Err() == nil &&
			p.agent == "claude" && p.refusedSessionID() && n.claudeResumeFallback(id, execution.ConfigDir, false)
		if !retryResume && ((!p.missingCommand() && !retryControl) || attempt > retryLimit) {
			timing.Mark("start_failed", false)
			if rewindBackupPath != "" {
				n.restorePendingRewindReset(id, rewindOrigPath, rewindBackupPath)
			}
			if retryControl {
				return "", refusal("assistant_control_failed", i18n.T(i18n.Default, "node-assistant-start.attempts_exhausted", i18n.Args{
					"attempts": attempt, "wait": time.Since(startAttemptsAt).Round(100 * time.Millisecond).String(), "reason": werr.Error(),
				}), nil)
			}
			return "", p.startRefusal(werr)
		}
		// Retry only before user input was written: a missing executable, an unconfirmed startup deadline or a refused
		// --session-id.
		delay := assistantStartRetryDelay
		if retryResume {
			n.logf("assistant %s: Claude refused --session-id as already in use, retrying with --resume", short(id))
			retryLimit, delay = attempt, 0 // the resume is the final start
		} else {
			n.logf("assistant %s: %s (attempt %d), starting it again in %s", id[:8], werr, attempt, delay)
		}
		select {
		case <-ctx.Done():
			if rewindBackupPath != "" {
				n.restorePendingRewindReset(id, rewindOrigPath, rewindBackupPath)
			}
			return "", p.startRefusal(werr)
		case <-time.After(delay):
		}
		// No user input was delivered on this attempt. Restore the requested settings for the new process.
		// Keep the original choices when retrying that transient startup failure.
		n.noteModes(id, retryMode, retryEffort)
		n.persistModesIn(id, cwd, retryMode, retryEffort)
		wantResume = retryResume || resume && !forceFreshRewind && hasResumeTranscript(p.agent)
		if p, err = n.spawnAssistantWith(id, cwd, launcher, wantResume, false, round, execution); err != nil {
			if rewindBackupPath != "" {
				n.restorePendingRewindReset(id, rewindOrigPath, rewindBackupPath)
			}
			return "", err
		}
		n.noteAssistantRecoveryProcess(ctx, p) // the replacement is the process the recovery follows now (#3495)
	}
	if err := finishExternalStartup(ctx); err != nil {
		return "", err
	}
	n.inputAccepted(ctx, id, previousStopAt, round.rewind || forceFreshRewind)
	commit()
	nodeassistant.AwaitList(n.notifySessionsSoon(), listPushWait)
	return id, nil
}

func (p *assistantProc) beginTurnLocked(clientID string, execution modelExecution, recovery *assistantTurnRecovery, fromRecovery bool) bool {
	wasBusy := p.busy
	if p.runner != nil && !wasBusy {
		p.runner.trace.Begin(clientID)
	}
	p.busy = true
	p.turnInterrupted = false
	p.turnError, p.turnErrorKind = "", ""
	p.lastActive = time.Now()
	p.model.NewModelChoice = execution.NewModelChoice
	if recovery != nil || !wasBusy {
		p.turnRecovery = recovery
		p.model.PersistedModel = execution.PersistedModel
		p.model.FromRecovery = fromRecovery
	}
	return wasBusy
}

func (p *assistantProc) finishTurnLocked() {
	p.busy = false
	if p.runner != nil {
		p.runner.trace.Clear()
	}
}

// storedCwd is where a conversation resumed without a folder runs: the folder it ran in before (the node's state, kept
// in the hub's database), else the assistant directory. A stored folder that is gone (the data directory moved,
// docs/operations/persona-cutover.md) is the folder of the same name in the data directory when there is one (the assistant
// directory, the health space, another manager's), else the assistant directory: it is never made again where it was,
// which would start the conversation in an empty folder without its instructions and memory (#6299). On a scoped
// node the assistant directory is its own (assistantFallbackDir), and a stored built-in one goes back to it
// (unlistedAssistantDir): resumed outside the scope, the conversation was never listed.
func (n *Node) storedCwd(stored string) string {
	return nodeassistant.StoredCwd(stored, n.home, dirExists, n.unlistedAssistantDir, n.assistantFallbackDir)
}

// readAssistant turns the stream-json output into live deltas and turn-finished signals.
// The structured messages themselves come from the transcript, like every other session.
func (n *Node) readAssistant(p *assistantProc, r io.Reader) {
	started := n
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	// While a line is handled (a result's transcript refresh and pushes can take a while), the ones behind it wait in
	// the pipe: the process is not quiet until the reader is back at the pipe (assistant_round.go quiet).
	for ; sc.Scan(); p.lineRead() {
		p.reading.Add(1)
		n := p.ownerOr(started) // a resident node's next connection may have taken it over (assistant_keep.go)
		line := sc.Bytes()
		if string(line) == assistantShellReady {
			p.mu.Lock()
			p.shellReadyAt = time.Now()
			p.mu.Unlock()
			n.logf("assistant %s: shell initialization completed elapsed_ms=%d", short(p.id), time.Since(p.born).Milliseconds())
			continue
		}
		if len(line) == 0 || line[0] != '{' { // interactive zsh may print banners
			continue
		}
		p.printed()
		var ev struct {
			Type      string                   `json:"type"`
			Subtype   string                   `json:"subtype"`
			SessionID string                   `json:"session_id"`
			Tasks     json.RawMessage          `json:"tasks"`
			Tools     []string                 `json:"tools"`
			Version   string                   `json:"claude_code_version"`
			Response  assistantControlResponse `json:"response"`
			Command   string                   `json:"command_uuid"` // command_lifecycle: the user message it is about
			State     string                   `json:"state"`        // and what became of it (assistant_queue.go)
			Event     struct {
				Type  string `json:"type"`
				Delta struct {
					Type        string `json:"type"`
					Text        string `json:"text"`
					Thinking    string `json:"thinking"`
					PartialJSON string `json:"partial_json"`
					StopReason  string `json:"stop_reason"`
				} `json:"delta"`
				Message struct {
					ID    string `json:"id"`
					Model string `json:"model"`
					Usage struct {
						Input       int  `json:"input_tokens"`
						CacheRead   *int `json:"cache_read_input_tokens"`
						CacheCreate *int `json:"cache_creation_input_tokens"`
					} `json:"usage"`
				} `json:"message"`
			} `json:"event"`
			Compact struct {
				Post int `json:"post_tokens"`
			} `json:"compact_metadata"`
			ParentToolUseID *string                         `json:"parent_tool_use_id"`
			IsError         bool                            `json:"is_error"`
			Result          string                          `json:"result"`
			InterruptAt     string                          `json:"interrupt_at"`
			Errors          json.RawMessage                 `json:"errors"`
			LocalCommand    string                          `json:"local_command_source"`
			Waiting         []string                        `json:"waiting"` // tuiWaitingType
			Withdrawn       string                          `json:"withdrawn"`
			Reason          string                          `json:"reason"` // tuiFallbackSubtype: why interactive did not start
			ModelUsage      map[string]assistant.ModelUsage `json:"modelUsage"`
		}
		if err := json.Unmarshal(line, &ev); err != nil {
			p.invalidateUpdateTasks()
			// A field of another type than the node reads (a gateway's token count as a string, say) fails the line
			// but not the fields around it, which are decoded all the same. A turn's end is still its end: dropped,
			// the conversation stayed working until its next turn ended (#14351).
			var mismatch *json.UnmarshalTypeError
			if (ev.Type != "result" && ev.Type != "system") || !errors.As(err, &mismatch) {
				continue
			}
		}
		if p.round && ev.SessionID != "" && ev.SessionID != p.id && validID(ev.SessionID) {
			n.noteRoundFork(ev.SessionID, p.id)
		}
		switch {
		case p.round:
			n.settleSoon(p) // its row says working until it settled (assistant_round.go); it starts with its init (below)
		case p.requireInit:
			// --resume-session-at for a pending rewind starts only once system/init arrives (assistant_rewind.go).
		case p.tui && tuiFallbackLine(line):
			// the bridge's notice that it runs claude -p instead (assistant_tui_bridge.go fallback) is no start: the
			// print-mode command's own first line is, and one that exits before printing any fails the start as it
			// would without the bridge
		case ev.Type == tuisubmit.WaitingType || ev.Type == "persona_input_delivery" || ev.Type == "persona_input_recovery_warning":
			// Recovery can speak before the interactive or print-mode process starts.
		default:
			p.started()
		}
		if p.retiring.Load() && !p.round {
			n.settleSoon(p)
		}
		if p.requireInit && ev.Type == "result" && !p.hasStarted() {
			// A process that refuses its --resume-session-at (assistant_round.go, assistant_rewind.go) prints only a result
			// (error_during_execution, no turn) and exits 1, saying why on stderr too (measured on Claude Code 2.1.322).
			// That is no start, so awaitStart reports the failure cleanly without treating it as a completed turn.
			continue
		}
		switch ev.Type {
		case "system":
			if ev.Subtype == "init" {
				// Claude Code prints its init as each turn starts (measured on 2.1.322), before the model is asked: the
				// first one in the turn of the message that started the process, which made it busy already. A later one
				// starts a turn the node may not have asked for: the one it takes a finished background task's
				// notification up in, right after it emptied its task list. Busy from here, not from the model's first
				// token seconds later: in between nothing would show it working, and a restart then (a round, a new tool
				// set, assistant_round.go) would kill the turn. Not for a compaction's init, which comes right before its
				// end (the compaction is work of its own: workingLocked).
				p.mu.Lock()
				toolsDisabled := p.model.TurnResumeToolsDisabled
				if ev.Version != "" {
					p.claudeVersion = ev.Version
				}
				resumed := p.initSeen && !p.busy && !p.compacting
				p.initSeen = true
				if resumed {
					p.busy, p.lastActive = true, time.Now()
				}
				p.mu.Unlock()
				p.started()          // a round's process's start; any other's started with its first line
				if ev.Tools != nil { // an interactive Claude Code's bridge names none (assistant_tui.go)
					p.startNotice.Set(n.toolsAtStart(p.id, ev.Tools, !p.guest && p.personaMCPOnly && !toolsDisabled, mcpcatalog.RequiresSpaceTools(identity.InSpace(p.cwd), p.origin == originInbox, p.guest || p.visitor, p.model.Source.Routine, p.toolSet)))
				}
				if resumed {
					n.ttft.arm(p.id, time.Now(), "")
					n.notifySessionsSoon()
				}
				continue
			}
			if ev.Subtype == "compact_boundary" {
				n.forgetCacheWarm(p.id)
				p.mu.Lock()
				p.context = ev.Compact.Post
				report := p.manual || p.releaseCompaction
				p.manual, p.releaseCompaction = false, false
				p.mu.Unlock()
				n.recordIdleCompactionContext(p.id, ev.Compact.Post)
				n.contextCompacted(p.id)
				if report {
					n.compactionEnded(p.id, "")
				}
				continue
			}
			if ev.Subtype == tuiFallbackSubtype {
				n.tuiFellBack(p, ev.Reason)
				continue
			}
			if ev.Subtype == "task_started" || ev.Subtype == "task_updated" || ev.Subtype == "task_notification" {
				if handled, changed := p.recordStreamTaskEvent(n, ev.Subtype, line); handled {
					if changed {
						n.notifySessionsSoon()
					}
					if p.retiring.Load() {
						n.settleSoon(p)
					}
				}
				continue
			}
			if ev.Subtype != "background_tasks_changed" {
				continue
			}
			if _, _, err := p.recordBackgroundTasksChanged(n, ev.Tasks); err != nil {
				n.logf("assistant background inventory: %v", err)
				continue
			}
			// A subagent/background shell starting or ending must reach the hub without waiting for the next poll;
			// notifySessionsSoon coalesces bursts (#29846).
			n.notifySessionsSoon()
			if p.retiring.Load() {
				n.settleSoon(p)
			}
		case "control_response":
			p.controlResponse(ev.Response)
		case "persona_input_delivery":
			n.scheduleTUIInputReports(p.id)
		case tuisubmit.WaitingType:
			n.inputWaiting(p, ev.Waiting, ev.Withdrawn)
		case "persona_input_recovery_warning":
			n.warnTUIInputRecovery(p.id, p)
		case "command_lifecycle":
			if ev.State == "started" {
				n.ttft.arm(p.id, time.Now(), ev.Command)
				p.turnStarted(ev.Command).Send(n.peer) // the turn the message runs in (assistant_queue.go)
			}
			if p.commandLifecycle(ev.Command, ev.State) {
				n.notifySessionsSoon() // the queue strip shows it, or no longer
			}
		case "rate_limit_event":
			// the account's subscription windows after a reply (#12855, usagewindows_claudestream.go)
			n.claudeStreamUsage(p.launcher, p.model.ConfigDir, line, time.Now())
		case "stream_event":
			if ev.ParentToolUseID != nil && *ev.ParentToolUseID != "" {
				// A subagent's stream (#4495): its words are not the conversation's live text, its start does not clear
				// the conversation's text or turn error, and its stop is not what the conversation just said. Its own
				// transcript has its words; here it only shows the conversation is at work.
				p.mu.Lock()
				p.lastActive = time.Now()
				p.mu.Unlock()
				continue
			}
			switch ev.Event.Type {
			case "message_start":
				if p.cacheProxy != nil {
					p.cacheProxy.Confirm(ev.Event.Message.ID)
				}
				// A turn can start without a message from us: claude takes up a finished background task's
				// notification on its own, and a message sent meanwhile waits behind it. The result of that turn
				// cleared busy while claude went on working, so the phone showed the chat as finished. Its init (above)
				// or the queued message's started (commandLifecycle) set busy already; this is the last word.
				// A new message: the last one's text is in the transcript by now. Clear the app's live text, or a
				// message that went on to call tools stays on screen twice (its item, and the live copy) meanwhile.
				u := ev.Event.Message.Usage
				p.mu.Lock()
				had := p.partial.Len() > 0
				p.partial.Reset()
				p.turnError = ""
				p.turnErrorKind = ""
				resumed := !p.busy
				p.busy = true
				p.turns.Began() // a message taken in now joins this turn, whoever started it
				p.work.Stopped("")
				p.finalMessage = false
				p.lastActive = time.Now()
				first, plausible, background := false, false, p.round || p.model.SupervisionRole == assistantwire.SupervisionRoleBackground
				if tokens := runtimeextras.CacheTotal(u.Input, u.CacheRead, u.CacheCreate); ev.ParentToolUseID == nil && (tokens == 0 || transcript.PlausibleContext(tokens, 0)) {
					// a subagent's requests are its own context (they do not get here; the check stays for an empty
					// parent id); a gateway's impossible number is none (assistant_usage.go), and the zeros it reports on
					// the other replies of a turn say nothing either: the last real one stands
					if tokens > 0 {
						p.context = tokens
					}
					if m := ev.Event.Message.Model; m != "" {
						p.replyModel, p.repliedAt = m, time.Now()
					}
					plausible, first, p.requested = true, !p.requested, true
				}
				p.mu.Unlock()
				n.clearAssistantExitError(p.id)
				if plausible {
					var st sessionState
					if n.state != nil {
						st, _ = n.state.get(p.id)
					}
					n.logf("assistant %s: request attribution %s", p.id[:8], runtimeextras.RequestAttributionFields(p.id, first, p.runnerAdopted.Load(), st.IsMain, st.IsLeader, identity.InSpace(p.cwd), background, p.agent, cmp.Or(p.pidStart, "unknown"), runtimeextras.CacheTotal(u.Input, u.CacheRead, u.CacheCreate), u.CacheRead, u.CacheCreate))
				}
				if resumed {
					n.notifySessionsSoon()
				}
				if had {
					n.emitDelta(p.id, "")
				}
			case "content_block_delta":
				if ev.Event.Delta.Text != "" || ev.Event.Delta.Thinking != "" || ev.Event.Delta.PartialJSON != "" {
					runtimeextras.LogFirstToken(n.ttft.firstToken, n.logger, p.id, p.agent, cmp.Or(p.pidStart, "unknown"))
				}
				if ev.Event.Delta.Type != "text_delta" {
					continue
				}
				p.mu.Lock()
				text := n.appendDeltaLocked(p, ev.Event.Delta.Text)
				p.mu.Unlock()
				if text != "" {
					n.emitDelta(p.id, text)
				}
			case "message_delta":
				if ev.Event.Delta.StopReason != "" {
					p.mu.Lock()
					p.finalMessage = ev.Event.Delta.StopReason == "end_turn"
					p.work.Stopped(ev.Event.Delta.StopReason)
					p.lastActive = time.Now()
					p.mu.Unlock()
				}
			case "message_stop":
				// The finished block lands in the transcript; keep showing it until the item arrives.
				p.mu.Lock()
				text := p.partial.String()
				p.deltaSent = text
				p.mu.Unlock()
				n.emitDelta(p.id, text)
			}
		case "assistant":
			p.work.Message(line, time.Now())
			// Claude Code reports local command output here, then sends a successful result with no text.
			if ev.LocalCommand == claudeCompactionCanceled {
				p.mu.Lock()
				p.compactCanceled = p.manual || p.releaseCompaction
				p.mu.Unlock()
			}
		case "result":
			n.ttft.clearPending(p.id)
			var kinds []string
			if ev.IsError {
				kinds = n.claudeResultKinds(p.id)
			}
			recovering := n.recoverAssistantResult(p, ev.IsError, ev.Result, kinds...)
			var lost string
			if !recovering && !ev.IsError {
				lost, _ = p.checkFirstTurn()
			}
			n.answerOnly.ObserveResult(p.id, recovering) // a recovery retry keeps the answer-only fence (#33624 R5-P2)
			if !recovering {
				n.clearAssistantRecovery(p, !ev.IsError)
				if ev.IsError {
					n.handleModelRouteFailure(p, ev.Result)
				} else {
					// A turn that ended well is newer evidence than an exhausted chain: the failure card's cause and reset
					// time must not survive onto a later error, so drop the marker on any successful result (#7824).
					if r := n.modelRecovery(p.id); r != nil && r.ChainExhausted {
						n.clearModelRecovery(p.id)
					}
				}
			}
			p.mu.Lock()
			reportCompaction, reportsTurns, turnEnded := p.manual || p.releaseCompaction, p.lifecycle, runtimeextras.TurnReport{}
			compactLang, compactCanceled := p.compactLang, p.compactCanceled
			contextTokens := p.context
			p.interruptedAt = steerrest.ObserveInterrupt(p.interruptedAt, ev.Result, ev.InterruptAt, time.Now()) // transcript time beats read time (#33624 R2-Q3)
			p.manual, p.releaseCompaction = false, false
			p.compactLang, p.compactCanceled = "", false
			window := nodeassistant.ReportedWindow(ev.ModelUsage, p.replyModel)
			changed, idleAt := p.followWindow(window), p.compactIdleAt
			p.compacting = false
			if !recovering {
				p.finishTurnLocked()
				turnEnded = p.turns.Ended(p.id)
				p.finalMessage = false
				// A failed turn (is_error, or an answer that is only an auth / upstream error) is the session's turn
				// error, as Codex's is: the apps show it failed and the push says so (#4669). The transcript may hold no
				// line for it at all (a start refused before the model ran).
				if text, kind := p.startNotice.Wrap(turnend.Failure(ev.IsError, ev.Result, kinds, redactCheck)); text != "" {
					p.turnError, p.turnErrorKind = text, kind
				}
				if lost != "" {
					p.turnError, p.turnErrorKind = lost, proto.TurnErrorUser
				}
			}
			if p.supervisionDecisions.Active() {
				p.supervisionDecisions.Finish(!recovering && ev.Subtype == "success" && !ev.IsError && p.turnError == "" && !steerrest.InterruptedResult(ev.Result))
			}
			unanswered := p.work.End(line, recovering || reportCompaction || p.turnError != "", len(p.tasks) > 0, cmp.Or(p.launcher, "claude"), p.model.Model, p.replyModel, time.Now())
			p.lastActive = time.Now()
			p.partial.Reset()
			p.mu.Unlock()
			if unanswered != "" {
				n.logger.Printf("assistant %s: %s", short(p.id), unanswered)
			}
			n.clearAssistantExitError(p.id)
			if contextTokens > 0 {
				n.recordIdleCompactionContext(p.id, contextTokens)
			}
			if changed {
				n.logger.Printf("assistant %s: the model's window is %d tokens, idle compaction at %d", p.id[:8], window, idleAt)
			}
			if reportCompaction { // /compact ended without a boundary
				var details []string
				_ = json.Unmarshal(ev.Errors, &details)
				n.compactionEnded(p.id, compactFailure(compactLang, compactCanceled, ev.IsError, ev.Result, details...))
			}
			if f, err := n.file(p.id); err == nil {
				n.refresh(p.id, f)
			}
			n.emitDelta(p.id, "")
			if !recovering {
				if reportsTurns { // it said which turn runs each message (command_lifecycle): the turn's end too
					turnEnded.Send(n.peer)
				}
				n.notifySessionsSoon() // not here on the reader: a long build held up the control answers a send waits on
				go n.checkTurnUsage(p, ev.IsError && promptTooLong(ev.Result))
				if p.cacheWarmTripped() {
					go func() {
						n := p.ownerOr(n)
						defer n.assistantExec().Life().Take(p.id)()
						n.recycleTrippedCacheWarm(p)
					}()
				}
			}
		}
	}
	if sc.Err() == nil {
		p.stdoutDone.Close() // once, however many readers reached an end (a test feeds a started process its lines)
	}
	stopUnreadAssistant(p.ownerOr(started).logger, p, short(p.id), sc.Err())
}

// stopUnreadAssistant stops a process whose stdout the node can no longer read (a line longer than the scanner's
// buffer: a big image or tool result). Nobody drains its stdout any more, so it would block on its next write and
// never exit, leaving its conversation busy for good; stopped, its exit watcher cleans up. os.ErrClosed is the pipe
// closed by cmd.Wait: the process has already exited.
func stopUnreadAssistant(logger *log.Logger, p *assistantProc, name string, err error) {
	nodeassistant.StopUnreadAssistant(logger, name, err, w123StartProc{p})
}

// deltaEvery limits session.delta sends to the hub. Each send carries the whole reply so far.
const deltaEvery = 80 * time.Millisecond

// appendDeltaLocked records parent text under p.mu even when the live stream is throttled.
// Arm one trailing send so the end of a burst never waits for the next one (#6651).
func (n *Node) appendDeltaLocked(p *assistantProc, delta string) string {
	if delta == "" {
		return ""
	}
	p.partial.WriteString(delta)
	p.parentTextAt = time.Now()
	if wait := deltaEvery - p.parentTextAt.Sub(p.lastDelta); wait > 0 {
		if !p.deltaArmed {
			p.deltaArmed = true
			time.AfterFunc(wait, func() { p.ownerOr(n).flushPartial(p) })
		}
		return ""
	}
	text := p.partial.String()
	p.lastDelta, p.deltaSent = p.parentTextAt, text
	return text
}

// flushPartial is the armed send: the reply's text as it is now, unless it is empty (a new message or the turn's end
// cleared it meanwhile) or was sent already. Under deltaMu with the read, so a clear sent after the read goes after it.
func (n *Node) flushPartial(p *assistantProc) {
	n.deltaMu.Lock()
	defer n.deltaMu.Unlock()
	p.mu.Lock()
	p.deltaArmed = false
	text := p.partial.String()
	if text == "" || text == p.deltaSent {
		p.mu.Unlock()
		return
	}
	p.lastDelta, p.deltaSent = time.Now(), text
	p.mu.Unlock()
	n.notifyDelta(p.id, text)
}

// emitDelta sends a conversation's live text ("" clears it). Sends are serialized (deltaMu) with flushPartial's.
func (n *Node) emitDelta(id, text string) {
	n.deltaMu.Lock()
	defer n.deltaMu.Unlock()
	n.notifyDelta(id, text)
}

func (n *Node) notifyDelta(id, text string) {
	text = transcript.CodexLiveText(text)
	n.execution().Output().RememberDelta(id, text)
	n.sendDelta(id, text)
}

func (n *Node) sendDelta(id, text string) {
	if n.peer != nil {
		_ = n.peer.Notify("session.delta", map[string]any{"session_id": id, "text": text})
	}
}

// needsRestartFor: the process can't switch to mode, a new one has to start in it. Claude refuses
// set_permission_mode bypassPermissions unless it was started in that mode (Persona doesn't pass
// --dangerously-skip-permissions), so switching there resumes the conversation in a fresh process.
func (p *assistantProc) needsRestartFor(mode string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.needsRestartForLocked(mode)
}

// needsRestartForLocked is needsRestartFor with p.mu held.
func (p *assistantProc) needsRestartForLocked(mode string) bool {
	if p.agent == "codex" && mode != "" {
		return p.codexRoutine != p.model.codexRoutineScope(mode)
	}
	if p.agent == "claude" && p.tui && p.tuiNote == "" {
		// Interactive Claude Code takes its permission mode as a start flag only (assistant_tui.go).
		return mode != "" && nodekit.ComparableMode(mode) != nodekit.ComparableMode(p.mode)
	}
	return p.agent == "claude" && mode == proto.ModeBypass && !p.canBypass
}

// effortNeedsRestartLocked: an interactive process takes its effort as a start flag only, so another one needs a new
// process (assistant_tui.go). p.mu is held.
func (p *assistantProc) effortNeedsRestartLocked(effort string) bool {
	return p.agent == "claude" && p.tui && p.tuiNote == "" && effort != "" && effort != p.effort
}

// recoverAssistantTasks runs once the session state is loaded: conversations whose background tasks or monitors
// were running when the node went down (its connection ended and it stopped its conversations, stopAtConnectionEnd,
// or a service restart killed them with it) get a message saying so, which wakes them up to re-arm what still matters.
// Without it they would wait forever for a notification that cannot come. send delivers the message (assistantSend).
// The record is cleared only once the message went: one that failed (its launcher not up yet after the restart, the
// deadline) keeps it, so the next connection tells the conversation instead of nobody ever doing so. A send that timed
// out after all but was delivered tells it twice, which is harmless; never telling it is not (#6306).
func (n *Node) recoverAssistantTasks(send func(id, text string) error) {
	n.recoverAssistantTaskBatch(context.Background(), send, nil)
}

func (n *Node) recoverAssistantTaskBatch(ctx context.Context, send func(id, text string) error, attempted map[string]bool) {
	n.state.mu.Lock()
	lost := map[string]sessionState{}
	for id, st := range n.state.Sessions {
		if len(st.Tasks) > 0 && !attempted[id] {
			lost[id] = st
		}
		if len(st.RewindHeld) > 0 {
			go n.sendHeld(context.WithoutCancel(ctx), id)
		}
	}
	n.state.mu.Unlock()
	for id, st := range lost {
		if ctx.Err() != nil {
			return
		}
		if n.resolvedCodexAssistantDir(id, st, nil) == "" {
			continue
		}
		tasks := st.Tasks
		n.mu.Lock()
		running := n.processes.Has(id)
		n.mu.Unlock()
		if running {
			continue
		}
		if attempted != nil {
			attempted[id] = true
		}
		if err := send(id, prompts.RenderLostTasks(tasks)); err != nil {
			n.logger.Printf("assistant %s: tell it about lost background tasks (kept for the next connection): %v", short(id), err)
			continue
		}
		n.forgetLostTasks(id, tasks)
		n.logger.Printf("assistant %s: %d background tasks lost in the restart, told the conversation", short(id), len(tasks))
	}
}

// forgetLostTasks clears the lost tasks the conversation was just told about (recoverAssistantTasks), only while the
// record still holds them: what the woken conversation re-armed in the meantime is its new list and stays.
func (n *Node) forgetLostTasks(id string, told []string) {
	n.state.update(id, func(v *sessionState) bool {
		if !slices.Equal(v.Tasks, told) {
			return false
		}
		v.Tasks = nil
		return true
	})
}

func (p *assistantProc) noAskStale() bool {
	return nodeassistant.NoAskStale(p.agent, p.cwd, p.noAskSkills, p.noAsk)
}

func (n *Node) persistAssistantSendMetadata(id, launcher, cwd string, execution modelExecution, fromRecovery, resume, hasInput bool) {
	opening := execution.opening
	if hasInput {
		opening = n.withListedTools(id, opening)
	}
	n.state.updateOrCreate(id, sessionState{}, func(st *sessionState) bool {
		cwd := cmp.Or(cwd, st.Cwd)
		launcherChanged := st.Launcher != launcher
		modelChanged := !fromRecovery && (st.Model != execution.Model || st.ModelFingerprint != execution.Fingerprint ||
			st.ModelEffort != execution.Effort || st.ModelFromRecovery && !execution.PersistedModel)
		awaitingInput := !resume && !hasInput && !st.AwaitingFirstMessage
		mergedOpening := nodeassistant.PersistOpening(st.Opening, opening, st.Guest != nil || execution.Visitor || st.Visitor)
		if !launcherChanged && !modelChanged && !awaitingInput && st.Cwd == cwd && st.Opening.Equal(mergedOpening) &&
			st.Origin == execution.Origin && st.OriginKnown == execution.OriginKnown && (st.Visitor || !execution.Visitor) && st.ModelSource == execution.Source &&
			st.IsMain == execution.IsMain && st.IsLeader == execution.IsLeader && st.MainCompactWindow == execution.MainCompactWindow &&
			st.ConfigDir == execution.ConfigDir && st.FollowsSetting == execution.FollowsSetting &&
			st.SupervisionInstructions == execution.SupervisionInstructions && st.SupervisionRole == execution.SupervisionRole &&
			st.StyleInstructions == execution.StyleInstructions && st.SystemPrompt == execution.SystemPrompt && (!execution.IsRouter() || st.SessionProfile == string(assistantwire.SessionProfileRouter)) && (!hasInput || st.TaskExecution == execution.Strict) {
			return false
		}
		if st.StartedAt.IsZero() {
			st.StartedAt = time.Now().UTC()
		}
		st.Launcher, st.Cwd = launcher, cwd
		if !fromRecovery || launcherChanged {
			st.Model, st.ModelFingerprint, st.ModelEffort = execution.Model, execution.Fingerprint, execution.Effort
			if fromRecovery || !execution.PersistedModel {
				st.ModelFromRecovery = fromRecovery
			}
		}
		st.Origin, st.OriginKnown, st.Visitor = execution.Origin, execution.OriginKnown, execution.Visitor
		st.ModelSource = execution.Source
		st.IsMain, st.IsLeader, st.MainCompactWindow = execution.IsMain, execution.IsLeader, execution.MainCompactWindow
		st.SupervisionInstructions = execution.SupervisionInstructions
		st.SupervisionRole = execution.SupervisionRole
		st.StyleInstructions, st.SystemPrompt = execution.StyleInstructions, execution.SystemPrompt
		st.Opening = mergedOpening
		if execution.IsRouter() {
			st.SessionProfile = string(assistantwire.SessionProfileRouter)
		}
		st.FollowsSetting = execution.FollowsSetting
		st.ConfigDir = execution.ConfigDir
		if hasInput {
			st.TaskExecution = execution.Strict
		}
		if awaitingInput {
			st.AwaitingFirstMessage = true
		}
		return true
	})
}

// assistantSessions lists running headless conversations as live sessions.
func (n *Node) assistantSessions() []proto.Session {
	return n.assistantSessionsIn(nil)
}

func (n *Node) assistantSessionsIn(pass *codexListPass) []proto.Session {
	n.mu.Lock()
	procs := make([]*assistantProc, 0, n.processes.Count())
	for _, p := range n.processes.Active() {
		procs = append(procs, p)
	}
	reg := n.recoveryReg()
	recovering := make(map[string]bool, reg.Len())
	reg.Range(func(id string, r *assistantTurnRecovery) bool {
		recovering[id] = true
		if running := n.processes.Has(id); !running && r.running && r.proc != nil {
			// A model switch has already stopped the old process and not registered its replacement yet. Keep the turn
			// working: an offline row here can fail and rerun a scheduled task while its fallback is still starting.
			procs = append(procs, r.proc)
		}
		return true
	})
	n.mu.Unlock()
	var out []proto.Session
	for _, p := range procs {
		n.reconcileStaleTurn(p) // a turn whose end the node missed is over here, for every reader of the row (#14351)
		p.mu.Lock()
		// A registered replacement is still starting until its recovery message is sent. A round's process works until it
		// settled (assistant_round.go): the manager keeps supervision messages for it queued meanwhile.
		busy := p.busy || recovering[p.id] || p.round && !p.settledLocked()
		status := proto.StatusDone // finished turn; the hub turns it into idle once seen
		if busy {
			status = proto.StatusWorking
		}
		updated, parentTextAt := p.lastActive, p.parentTextAt
		turnError := p.turnError
		turnErrorKind := p.turnErrorKind
		var queued []string
		if busy {
			queued = nodeassistant.W122QueueTexts(p.queuedLocked()) // typed while it works and not taken yet (assistant_queue.go)
		}
		interactive, withdrawable := p.tui && p.tuiNote == "", tuisubmit.Withdrawable(p.ownerInputsLocked(), p.waiting)
		liveTasks := p.backgroundTaskDetailsLocked()
		procModel := p.model.Model
		checksQueue := p.agent == "claude" && (!p.tui || p.tuiNote != "") // interactive Claude Code lists no queue
		p.mu.Unlock()
		if !busy {
			if st, ok := n.state.get(p.id); ok && st.AwaitingFirstMessage {
				status = proto.StatusIdle
			}
		}
		s := proto.Session{SessionID: p.id, Cwd: p.cwd, Status: status, Launcher: p.launcher, UpdatedAt: updated.UTC(),
			Queued: queued}
		// The proc's agent kind is authoritative for both stream-json Claude processes (cx is nil) and Codex
		// app-server ones (cx set). Gating this on cx used to leave every warm Claude assistant conversation with
		// an empty Agent on sessions.list (scheduled and direction supervisor chats whose spare Claude process stays
		// registered).
		if p.agent != "" {
			s.Agent = p.agent
		}
		var record turnFailure // the transcript's word on a failed turn
		var m quickMeta
		if path := n.transcriptPathIn(p.id, pass); path != "" {
			if st, err := pass.stat(path); err == nil {
				m = n.meta(path, st)
				s.Title, s.Model, s.LastText, s.Rev = m.title, m.model, snippet(nodeassistant.AnswerText(m.answer, m.lastText)), st.Size()
				s.Loop, s.Goal, s.Plan = m.loop, m.goal, m.plan
				n.setSessionContext(&s, m)
				// Background shells outlive the turn, as in a pane's session: a channel run (Lark) waits for the turn
				// they start, and a list shows them (channel.Background).
				n.setBackground(&s, m)
				s.Subagents = n.subagentsInPass(p.id, pass) // native Agent children, as in sessions.go (#29846)
				s.ModelFallback = m.modelFallback
				n.setModelRestore(&s, path, m)
				untitled(&s, m)
				if !busy {
					s.UpdatedAt = lastUsed(m, st)
					record = m.turnErr
				} else if !recovering[p.id] && !m.turnClosed && (m.turnOpen || m.claudeTurn) {
					if nodekit.ApplyManagedProgress(&s, parentTextAt, m.activity, m.doingAt) {
						m.putActivity(&s)
					}
				}
			}
		}
		if len(liveTasks) > 0 {
			mergeLiveBackgroundTasks(&s, liveTasks)
		}
		n.setBackgroundWait(&s) // bgwait.go: a background wait keeps a finished turn "waiting" in the lists (#29846)
		// Publish persisted/acknowledged modes even before the first turn writes a transcript file
		// (for example, an empty conversation start awaiting its first message).
		s.PermissionMode, s.Effort = n.currentModes(p.id, m)
		if !busy { // a finished turn's failure: what Codex's app-server said, else the transcript's (Claude Code's, a rollout's)
			if turnError != "" {
				record = reported(turnError, turnErrorKind, record)
			}
			record.set(&s)
		}
		liveCodex := p.agent == "codex" && p.cx != nil
		if liveCodex {
			p.cx.mu.Lock()
			checklist := p.cx.checklist
			threadID := p.cx.threadID
			p.cx.mu.Unlock()
			checklist.apply(&s, m.codexPlanAt)
			p.cx.speedRow(&s)
			// The persistent Codex queue waits while a turn runs and also while an interrupted
			// thread is paused, so project it whenever the cache has it (never only while busy).
			if threadID != "" {
				s.Queued = codexqueue.DisplayTexts(n.codexQueuedTexts(threadID))
			}
		}
		// A queue-only capability set would suppress the headless defaults in assistantRewindCaps.
		n.decorateIn(&s, pass)
		if s.Capabilities != nil {
			s.Capabilities.QueueExpected = checksQueue || liveCodex
		}
		if liveCodex && s.Capabilities != nil {
			s.Capabilities.QueueEdit = proto.Bool(true)
			s.Capabilities.QueueSendNow = proto.Bool(true)
		}
		if interactive && s.Capabilities != nil {
			s.Capabilities.QueueEdit, s.Capabilities.QueueWithdraw = proto.Bool(false), &withdrawable
			s.SetWithdrawnQueuedIDs(n.withdrawnQueuedIDs(p.id))
		}
		if s.RequestedModel == nil {
			requestedModel := procModel
			s.RequestedModel = &requestedModel
		}
		out = append(out, s)
	}
	return out
}

// notifySessions pushes the session list right away instead of waiting for the next poll. A list the manager holds
// already, byte for byte, does not go again (sessions_sent.go).
func (n *Node) notifySessions() {
	if n.peer == nil {
		return
	}
	list, incomplete := n.sessionListWithCompleteness(context.Background(), false)
	n.notifyList(list, incomplete)
}

// notifySessionsSoon is notifySessions without holding the caller for the list. A message's send returns once its
// line is written (after awaitList's short wait): building the list reads every row's transcript and the hosts'
// panes, and on a computer with a few hundred sessions that took longer than the manager waits for the send (90 s),
// so a delivered message was reported failed and sent again. Asks that come while a list is being built fold into one
// more build after it, so the last list pushed has them all, and sends in a row build one list at a time. The channel
// closes once a list built after the ask has gone out.
func (n *Node) notifySessionsSoon() <-chan struct{} {
	return n.scheduleSessionsSoon(true)
}

// publishSessionsSoon coalesces runtime lists while keeping publish's startup guard and revision-only pushes.
func (n *Node) publishSessionsSoon() <-chan struct{} {
	return n.scheduleSessionsSoon(false)
}

func (n *Node) scheduleSessionsSoon(notify bool) <-chan struct{} {
	done := make(chan struct{})
	b := &n.listPush
	b.mu.Lock()
	if b.stopped || n.peer == nil {
		b.mu.Unlock()
		close(done)
		return done
	}
	if b.building {
		b.again = true
		b.nextNotify = b.nextNotify || notify
		b.next = append(b.next, done) // the build running began before this ask: the one after it answers
		b.mu.Unlock()
		return done
	}
	b.building = true
	b.current = append(b.current, done)
	b.wg.Go(func() {
		for {
			if notify {
				n.notifySessions()
			} else {
				list, incomplete := n.sessionListWithCompleteness(context.Background(), false)
				n.publish(list, incomplete)
			}
			b.mu.Lock()
			b.pushed++
			for _, c := range b.current {
				close(c)
			}
			b.current = nil
			if !b.again {
				b.building = false
				b.mu.Unlock()
				return
			}
			notify, b.nextNotify = b.nextNotify, false
			b.again, b.current, b.next = false, b.next, nil
			b.mu.Unlock()
		}
	})
	b.mu.Unlock()
	return done
}

// listPush coalesces requests into the running build and at most one queued build.
type listPush struct {
	mu                       sync.Mutex
	wg                       sync.WaitGroup
	stopped, building, again bool
	nextNotify               bool            // an assistant ask requires the next build to send all changed fields
	current, next            []chan struct{} // closed when the corresponding build has gone out
	pushed                   int
}

// listPushWait is how long a send waits for the list that shows its conversation working, so its answer goes after
// that list as it did when the list was built inside the send (the manager drains its queues and counts rounds by
// the lists it is pushed). A list slower than this is not waited for: the answer goes first, and the list after it.
var listPushWait = 3 * time.Second

// notifyList is notifySessions with the list built.
func (n *Node) notifyList(list []proto.Session, incomplete bool) {
	if !n.canPublishSessionList() {
		n.noteSessionGateDrop("notify")
		return
	}
	list = n.visibleSessions(list)
	key := nodekit.ListKeyWithCompleteness(list, 0, incomplete)
	n.mu.Lock()
	n.rememberSessionProbeListLocked(list, incomplete)
	n.lastList = key
	n.revsChanged(list)
	n.mu.Unlock()
	n.sendSessions(list, incomplete, false, 0)
}

func (n *Node) StopCause(id string) proto.StopCause            { return n.stopCause(id) }
func (n *Node) Refusal(code, reason string) error              { return refusal(code, reason, nil) }
func (n *Node) PeerCall() turnresume.PeerCall                  { return n.peer }
func (n *Node) Transcript(id string) (*transcript.File, error) { return n.file(id) }
func (n *Node) Refresh(id string, f *transcript.File) error    { return n.refresh(id, f) }
func (n *Node) EchoTag(id string, items []proto.Item) []proto.Item {
	return n.echoes.tag(id, echoInTranscript, items)
}
func (n *Node) RunnerSlot(id string) (<-chan struct{}, bool, bool) {
	s := runnerSlots.owner(id)
	if s == nil {
		return nil, false, false
	}
	return s.done, s.childFinished(), true
}
func (n *Node) ProcState(id string) (bool, bool, bool) {
	n.mu.Lock()
	p := n.processes.Session(id)
	n.mu.Unlock()
	if p == nil {
		return false, false, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.alive(), p.model.TurnResumeToolsDisabled, p.workingLocked() || p.stopReason != "" || p.turnError != ""
}
