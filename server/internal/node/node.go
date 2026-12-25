// Package node runs on every machine: it drives herdr/claude locally and talks to the hub over stdio RPC.
package node

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/errreport"
	"github.com/nwverse/persona/server/internal/errreport/nodeerrors"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/actionbatchgate"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/focusbox"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	light "github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	"github.com/nwverse/persona/server/internal/node/clipshare"
	"github.com/nwverse/persona/server/internal/node/codexqueue"
	"github.com/nwverse/persona/server/internal/node/compactbeforeinput"
	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/hooks/hookreceipt"
	"github.com/nwverse/persona/server/internal/node/hubwatch"
	"github.com/nwverse/persona/server/internal/node/machineops"
	filelocal "github.com/nwverse/persona/server/internal/node/machineops/local"
	"github.com/nwverse/persona/server/internal/node/mcpcatalog"
	"github.com/nwverse/persona/server/internal/node/netdiag"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	previewlocal "github.com/nwverse/persona/server/internal/node/preview/local"
	"github.com/nwverse/persona/server/internal/node/resident"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/screenport"
	"github.com/nwverse/persona/server/internal/node/secgate/readonlyreport"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/startreceipt"
	"github.com/nwverse/persona/server/internal/node/steerrest"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/node/turnresume"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/nodeupdate"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/quota"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/spacedoc/spacedocadapt"
	"github.com/nwverse/persona/server/internal/stoploss"
	"github.com/nwverse/persona/server/internal/streams"
	"github.com/nwverse/persona/server/internal/sysmon"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/telemetry"
	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/transcript/diskindex"
	"github.com/nwverse/persona/server/internal/wireids"
)

type Node struct {
	logical         *sessionexec.Binding[context.Context]
	readonlyReports *readonlyreport.Registry
	answerOnly      steerrest.AnswerOnlyGuards // answer-again turns must not execute/write tools (#33624 R2-Q5)

	pollExists               pollExistsCache
	pollDirNames             pollDirNamesCache
	agyOutside               agyOutsideCache // the agy processes in terminals no engine runs (agyoutside.go)
	agyModelPool             *agyModelRunPool
	agyProfileCalls          map[string]map[chan struct{}]context.CancelFunc
	runtimeUsage             runtimeUsageReports
	runtimeItemsFlights      runtimeItemsFlightGroup
	runtimeUserInputsFlights runtimeUserInputsFlightGroup
	runtimeBackfillGate      runtimeReadGate // yields bulk runtime backfills to foreground reads/watches (runtime_read_sched.go)
	// usageDirs resolves the directories the usage names, while this connection's manager keeps them (usage_dirs.go).
	usageDirs usageDirsOn

	// Only the manager's initial node.info can negotiate source delivery on this connection.
	sourceSend            atomic.Pointer[bool]
	managerInfoOnce       sync.Once
	managerToolVisibility atomic.Bool
	managerNetTunnel      atomic.Bool
	managerRouteLeases    atomic.Bool
	managerListPatch      atomic.Bool // the manager takes sessions.patch (sessions_sent.go)
	managerGoalWait       atomic.Bool // the manager answers structured goal wait queries and pushes goal syncs
	netTunnels            netTunnelState
	stopLoss              stoploss.NodeState

	// The assistant's one memory (memory_merge.go), both under memoryMu: per project key, the other profiles' notes
	// already merged, and when a merge that failed is tried again.
	memoryMerged     map[string]map[string]bool
	memoryMergeRetry map[string]time.Time

	memoryMu sync.Mutex

	scratchMu   sync.Mutex
	homeSpaceMu sync.Mutex // panes.home: one look, find or make, open at a time (panes_home.go)
	Version     string

	updater            *nodeupdate.Manager // resident-owned, shared across attach connections
	reload             *ResidentReload     // admission/draining while the attach transport stays available
	driverRegistry     *agentexec.Registry // process-level capability dispatch; injected by nodecmd, defaulted for direct construction
	bundleOS           string
	launchBundleUpdate func(context.Context, string, string) error

	// dataDirOnce finds the data folder the path guard refuses the credentials of (pathguard.go dataDirs).
	dataDirOnce sync.Once
	dataDirList []string

	// decided: calls another PermissionRequest hook answered (hookdecided.go).
	decided hooks.Authorizer
	// questions: AskUserQuestion calls shared by the terminal and the phone (questioncalls.go).
	questions hooks.Questions
	receipts  hookreceipt.Queue
	// closeoutBriefs: what the manager said to tell each starting session of the closeout's form (closeout_start.go).
	closeoutBriefs closeoutBriefs
	// desktopSeen: when someone was found attending a session in Claude's desktop app (claudedesktop_unread.go).
	desktopSeen desktop.SeenStore

	// boot: when this node and, when known, its computer started (zero in unit tests without node.New).
	boot struct{ node, host time.Time }

	// claudeStart, claudeReady: when set, how long a start waits for the shell to run claude, then for claude's
	// input box, in place of claudeStartWait and claudeReadyWait (tests; claudeready.go). readyPoll replaces only
	// the Claude/Codex polling interval for scripted hosts; the normal interval remains 500 ms.
	claudeStart, claudeReady, readyPoll time.Duration
	// idleCompactWait shortens only the unattended delivery wait in tests, not the running compaction.
	idleCompactWait time.Duration
	// shellSettle, shellQuiet, shellAsk: when set, how long a start waits at most for a new tab's shell to settle, how
	// long its screen must stay the same, and how long a startup question may stay on screen, in place of
	// shellSettleWait, shellQuietFor and shellQuestionWait (tests; shellsettle.go).
	shellSettle, shellQuiet, shellAsk time.Duration
	// shellSettled: the fixture's shell is already ready (tests whose herdr call traces have no settle reads).
	// A real node always watches the new tab's shell (shellsettle.go).
	shellSettled bool

	// firstPromptParent owns background delivery checks in an isolated fixture. Nil keeps the normal detached
	// lifetime: a start's request may end before its first message reaches the transcript.
	firstPromptParent context.Context
	// serveCtx ends queued terminal work when this node connection is replaced.
	serveCtx context.Context

	// doctorAt replaces the places node.doctor looks at (tests; doctor_rpc.go).
	doctorAt func() DoctorOptions
	// machineProcs replaces process inspection and signaling in tests (machine_procs.go).
	machineProcs *machineProcsOps
	// serviceRunner replaces service action commands in tests.
	serviceRunner *machineServiceRunner
	// fileReadDeps replaces file.read's filesystem operations in tests.
	fileReadDeps   *fileReadDependencies
	workspaceState localws.State
	// usageSvc is the disk usage map's scans, cache and trash ledger (machine_storage_usage.go), built once.
	usageSvcOnce sync.Once
	usageSvc     *machineops.UsageService

	home                string
	allowTempCodexHomes bool   // tests with short-lived fixture homes only; production leaves this false
	pruneBeforeRelock   func() // test seam: mutate liveness/configuration after disk checks and before relocking
	listHomeAlias       listHomeAlias
	sessionScope        *nodeSessionScope
	dir                 string // ~/.persona
	exe                 string // this program's file, links followed: what an update replaces ("" in tests: bin)
	bin                 string // the spelling of this program handed to the processes it starts (selfprogram.go)
	uid                 string // the computer's own id (machineuid.go); empty when it could not be read or made

	// signingOnce caches the darwin code-signing probe behind node.info (#21415); signingProbe is a test seam.
	signingOnce   sync.Once
	signingResult *proto.NodeSigning
	signingProbe  signingProbeFunc

	personaStartedSessionsOnly atomic.Bool
	sessionListingPending      atomic.Bool
	switching                  nodekit.SwitchAdmission
	listIncomplete             atomic.Bool
	sessionConfigReady         chan struct{} // closed once this connection receives its initial session policy
	assistantConfigReady       chan struct{} // closed by the first full node.configure
	// Program is what bin is (nodeproto.ProgramPersonad / ProgramPersonaNode), for node.info; "" says nothing.
	Program string
	// Edition is the edition bin was built as (nodeproto.EditionFull when nothing says), for node.info.
	Edition nodeproto.Edition
	// ResidentSocket is the resident node's attach socket, for a node serving its connection itself (`node --stdio`
	// that found none listening, nodecmd): it moves to one that starts later (attach_watch.go). "" never looks.
	ResidentSocket string
	// managed: launchers kept by the hub (managed.go)
	managed managedLaunchers
	// external is registered only by this node's trusted local configuration.
	external *externalAdapterRegistry
	// repoAdapters holds the machine-local repository registrations read at startup.
	repoAdapters *repoAdapterRegistry
	// deliveryVerifiers holds optional fixed gate-status commands read from the node-local trusted config.
	deliveryVerifiers *deliveryVerifierRegistry
	// externalStarts contains cancelable initialization only, never the lifetime of an established conversation.
	externalStarts externalStarts
	// startOps tracks in-flight and completed op_ids for new-Agent starts (start_op.go, #10674).
	startOps startOpLog
	// workspaceStarts serializes concurrent exclusive task starts per normalized workspace directory (#21106).
	workspaceStarts workspaceStartGuard

	hosts    *host.Registry // the terminal hosts, by kind (hosts.go): the one of the machine's engine
	eng      engineState    // which engine, and its change stream (engine.go)
	owners   ownership      // which host owns a session seen live in two (ownership.go)
	hstart   herdrStarter   // starting herdr's server when it is not running (herdrstart.go)
	hinstall herdrInstaller // installing herdr when there is none (herdrinstall.go)
	// engEpoch counts engine switches (n.mu): a refresh applies its result only when no switch happened meanwhile.
	engEpoch       uint64
	peer           *rpc.Peer
	logger         *log.Logger
	toolVisibility toolVisibilityCache
	// missingPersonaMCP bounds the zero-Persona-tool startup rebuild fallback per conversation.
	missingPersonaMCP mcpcatalog.MissingGuard
	// hubPersonaContracts is connection-local: Attach makes a fresh Node on each reconnect.
	hubPersonaContracts atomic.Bool
	// hubMCPWait gates the opt-in interim local-socket lines on the authenticated hub's advertised feature.
	hubMCPWait atomic.Bool
	// managerOwnerLines: the manager named assistantwire.ManagerFeatureOwnerLines in node.configure, so the node reads
	// its Agents' new lines and reports them to it (ownerlines.go). Connection-local, like hubPersonaContracts.
	managerOwnerLines atomic.Bool
	// ownerLines is the report (ownerlines.go): a resident node's, carried from connection to connection (attach.go),
	// else made on first use (n.mu).
	ownerLines *ownerLineReport
	// mcpWaits are only the local calls that asked for progress updates, by their opaque per-call id.
	mcpWaitMu sync.Mutex
	mcpWaits  map[string]*pendingMCPWait
	// The LCU stdio session and its MCP machinery live in the computer-use module (nodecua); this root keeps only the
	// peer-bound elicit callback and the lcuComputerCall delegate (lcu_peer.go).

	// claudeStartDir: the CLAUDE_CONFIG_DIR plain `claude` is started with (hub.json machines[].claude_start_dir,
	// managed.go); "" leaves claude to its default.
	claudeStartDir atomic.Pointer[string]
	fsw            fsWatcher // the folders the web panels have open (fswatch.go)

	mu      sync.Mutex
	titleMu sync.Mutex // orders the custom-title lines renames write (rename.go retitle)
	deltaMu sync.Mutex // orders the session.delta sends (emitDelta, flushPartial)
	state   *stateFile
	files   map[string]*transcript.File // session id -> parsed transcript
	paths   map[string]string           // session id -> transcript path
	pathsAt map[string]time.Time        // when a path was last reported or chosen (transcriptPath looks again after 30 s)
	// agyShown: agy pane row -> the conversation it showed when it was last listed (agyaliases.go).
	agyShown map[string]agyShown
	// agyStopped: agy conversation -> the pane the user closed or stopped it in, and when (agystopped.go).
	agyStopped map[string]agyStop
	agyResume  runtimeextras.Tracker
	// agyCompactions holds checkpoint cursors. Each cursor is accessed under its session's typing lock.
	agyCompactions     map[string]*agyCompactionCursor
	projectGlobs       atomic.Int64          // counts project lookups (globProjects)
	senders            senderIndex           // the sending calls in this disk's transcripts (senders.go)
	projectDirectories projectDirectoryCache // directory entries shared by session discovery and the usage sweep
	dirProbes          localpath.Probes      // bounded availability probes for Claude and Antigravity directories
	// claudeSearchDirsMemo memoizes claudeSessionSearchDirs, the pid-miss fan-out root list, for a short window: an agent
	// poll resolves it once per pid, so without the memo a fleet burst re-probes every root for every pid (#27051).
	// Keyed by the process-scan generation and invalidated by hub config edits; the TTL bounds state/FS changes.
	claudeSearchDirsMu    sync.Mutex
	claudeSearchDirsAt    time.Time
	claudeSearchDirsGen   uint64
	claudeSearchDirsCache *mcpcatalog.SessionFileIndex
	// liveClaudeScans counts liveClaudes calls, each a glob+stat+proc scan of every sessions/*.json directory.
	liveClaudeScans atomic.Int64
	listPush        listPush // the list pushes sends ask for, one build at a time (notifySessionsSoon)
	watches         map[string]*watch
	agyWatchHashes  *lru[string, agyWatchBaseline] // session id -> last observed watch/page stepHashes across watch rebuilds (agypane.go)
	agyRevisions    *lru[string, agyRevision]
	agyMetas        *lru[string, *agyMetaEntry]
	agyScreenErrs   transcriptindex.AgyScreenErrorBook // conversation -> errors agy showed only on its screen (agyscreenerror.go)
	agyParentSubs   *lru[string, agyParentSubagentInfo]
	agyReports      map[string]agyHookReport      // pane -> what its agy hook last said (agyhooks.go)
	agyStarting     runtimeextras.AgyStartPanes   // panes with an in-flight Persona-started interactive agy launch (workagent.go)
	agyBound        map[string]agyPaneBinding     // herdr pane -> last accepted non-subagent agy conversation (agypane.go)
	agyCleared      map[string]map[string]bool    // pane -> previous conversations excluded after session.clear
	hostAgyRaw      map[string]map[string]string  // host kind -> pane -> pre-enrichment host-reported agy conversation
	agyRoots        agyRootsState                 // agy data directories besides the default (agyroots.go)
	agyTitles       map[string]*agyTitleBook      // metadata path -> agy's own conversation titles, as last read (agytitle.go)
	agyHerdrTitles  panebind.AgyHerdrTitleTracker // herdr pane -> last resolved title synced via agent.rename (agytitle.go)
	// pumping: the shared watch pump runs (session_watch.go watchPump); it stops when watches is empty.
	pumping bool
	// waiting: watches of sessions with no transcript yet (watchFor), so session.unwatch finds them (#5389).
	waiting   map[string]*watch
	agents    map[string]host.Agent // session id -> live agent
	traexLive map[string]bool       // traex session ids live on the previous sessionList pass (stopped-thread history refresh)
	// onAgentsList: the parked sessions whose pane is on Claude's agents list, listed in it read-only (claudebg.go).
	onAgentsList map[string]bool
	// lastPanes: the pane each session was last seen live in (it is no longer live when its agent exits or is
	// suspended), to tell the two apart when a send finds it gone on a host that cannot resume it.
	lastPanes map[string]string
	launches  map[string]claudeLaunch // herdr pane -> how Persona started its Claude, for herdr's restore (herdrresume.go)
	resumes   resumeLocks             // one resume report at a time per herdr pane (herdrresume.go reportResume)
	panes     map[string]string       // pane id -> session id (learned from hooks)
	idAlias   map[string]paneAlias    // fallback row id -> the session the pane turned out to run (pifamily.go)
	layouts   map[string]layout       // host kind -> space / slot names from its last snapshot
	processes assistant.Processes[*assistantProc]
	// assistantState is the single handle for assistant-Chat fields that no root
	// white-box test pins by a bare Node selector; see assistantState.
	assistantState assistantState
	exitErrors     map[string]assistantExitError // unexpected mid-turn assistant exits (assistant_turn_failure.go)
	// session id -> last manager-attested categories (categories_env.go)
	spare *assistantProc // warm process waiting for the next new conversation

	lastList         string                     // serialized last sessions.changed payload
	sessionProbeList []proto.Session            // immutable visible rows, for stop vetoes only while incomplete
	sessionProbeAt   time.Time                  // zero until a complete inventory replaces all rows
	searchMu         sync.Mutex                 // one sessions.search scan per node at a time (sessions_search.go)
	searchActive     *searchSlot                // the scan a new call cancels and replaces
	gateClosedSince  time.Time                  // when sessionListingPending was armed on this connection
	gateDropLogAt    time.Time                  // last rate-limited closed-gate drop log
	gateDropCount    int                        // suppressed publishes since last closed-gate log
	gateLoggedDrop   bool                       // whether a closed-gate drop was logged on this connection
	sent             nodekit.SentList           // the last sessions.changed as written, not written twice (sessions_sent.go)
	listRows         atomic.Int32               // rows the last sessionList gathered before its keep pass: the next one's size
	lastRevs         map[string]int64           // session id -> rev as last pushed (sessions.changed or sessions.revs)
	metas            map[string]quickMeta       // transcript path -> cached meta; deleted ones leave it (meta_prune.go)
	orcaHeads        orcaWorkerHeads            // transcripts that open with Orca's dispatch preamble (orcaworkers.go)
	goneDirs         map[string]time.Time       // cwd -> newest mtime of a deleted transcript pruned from metas (dirsByUse)
	bgScans          map[string]*bgScan         // transcript path -> incremental background-task scan
	panePIDs         map[string]panePID         // pane -> its claude pid (machines without herdr's claude integration)
	processSessions  map[string]string          // pane -> session its claude process last named (panes_bind.go)
	codexPanePIDs    map[string]codexPanePID    // pane -> its running codex pid (codex_terminal_modes.go)
	paneSeen         map[string]time.Time       // claude pane without a host session id -> first seen (zero: there when node started)
	modes            map[string]sessionModes    // session id -> mode / effort set from the app (modes.go)
	heldSends        heldSendLog                // messages outside Claudes held, by session (heldsend.go)
	heldScans        heldScanCache              // memoized transcript-take verdicts for held records (held_scan_cache.go)
	terms            map[string]*termStream     // session id -> its terminal streaming to the hub (terminal.go)
	termOutput       localTermOutput            // local read-only sockets attached to a Hub watch
	fulls            map[string]*fullClient     // client id -> a full herdr client running for the web (fullclient.go)
	focus            focusState                 // focus sync for the full views (focus.go)
	suggests         map[string]*suggestState   // session id -> Claude's suggested next message (suggestion.go)
	boxDrafts        boxDraftMemory             // pane -> the draft the box probe last found there (boxprobe.go)
	checkpoints      checkpointTracker          // per-turn working-tree snapshots (checkpoint.go)
	driving          map[string]bool            // session id -> Persona is working its TUI (a picker it opened is not "blocked")
	blockedAt        map[string]time.Time       // session id -> when host status first became blocked without clearing
	dialogs          paneDialogs                // pane -> the dialog its last screen read showed (dialogstatus.go)
	pluginAsks       pluginAsks                 // pane -> "Turn on the plugin …?" taken up there (claudeplugin_ask.go)
	allowed          allowWatches               // session -> its pane, followed after an allow (allowwatch.go)
	firstWait        sync.WaitGroup             // first messages being checked (firstprompt.go)
	engLists         sync.WaitGroup             // new engines' session lists being built in the background (useEngine)
	resumeWait       sync.WaitGroup             // herdr resume reports running in the background (herdrresume.go, hooksplugin.go)
	lostFirst        lostPrompts                // session id -> why its first message did not go in (firstprompt.go)
	workSent         workSent                   // Cursor / agy pane -> when a message last went in (worksent.go)
	agyQueues        agy.QueueBook              // busy agy pane -> queued follow-up prompts and screen previews (agyqueue.go)
	events           *herdrEvents               // herdr's event stream (herdrevents.go)
	hostSig          map[string]*watcherSignals // change signals of the registered watcher hosts, by host kind (herdrevents.go)
	cdirs            *claudeDirs                // Claude Code config directories in use (claudedirs.go)
	cfiles           claudeFiles                // every claude's sessions/<pid>.json as last parsed (claudefiles.go)
	agySnapshots     *lru[string, *agyPaneSnapshot]
	agySnapshotBytes int64
	agyReadLocks     [32]sync.Mutex // per-conversation striped lock for agyRead (agypane.go), decoupled from pushLock
	ttft             turnTTFTTracker
	toolViews        toolViewTracker
	// foldGrants is the node-local "session × original tool name" grant table
	// for folded meta-tool cards (#23568); persisted to fold-grants.json when dir is set.
	foldGrants       nodekit.FoldGrantTable
	hooks            *hooks.Turns // per-session turn counters from Persona's hooks (hookturn.go)
	live             liveReplies  // the replies Claude is showing, from its MessageDisplay hook (livereply.go)
	bgWait           bgWatch      // whether background commands only wait (bgwait.go)
	codices          *codexRegistry
	codexQueues      codexqueue.WireCache[*codexRemote] // short-TTL app-server queue text projection (#21867)
	codexWithdrawals codexqueue.Withdrawals             // Codex queued messages removed before entering the transcript (#32509)
	codexHooks       map[string]codexHookState          // session -> last observation, under mu
	codexHookPanes   map[string]string                  // pane -> observed Codex session, under mu

	foregroundStall foregroundStallWatch

	// Injectable daemon lifecycle command; nil uses the installed Codex CLI.
	codexDaemonRestart func(context.Context, string) error

	assistantManagerID atomic.Pointer[string] // nil: unknown; empty: explicitly unowned

	oldCache        map[string]oldCodexLookup // opaque-id hits and misses, bounded by directory stamps and a one-minute TTL
	takeovers       codexTakeovers
	claudeTakeovers claudeTakeovers
	usageWin        usageWindowsState // subscription rate-limit windows (usagewindows.go, #2432)
	machineID       string
	channelStarts   channelStartBook  // receipts for plugin-channel first turns
	echoes          echoLog           // sends tied to their transcript lines (echo.go)
	goalSync        codexGoalSyncBook // one pause/resume attempt per task wait generation (codex_goal_sync.go)
	withdraws       withdrawState     // messages Claude Code took back before answering them (withdrawn.go)
	cx              codexCards        // Codex questions and approvals listed to the hub (codexask.go)
	kept            map[string]bool   // sessions always listed (node.configure keep_sessions)
	forked          map[string]bool   // sessions "Branch to new chat" made (fork.go): listed however short they are
	// forked background supervision round session id -> base supervisor id (assistant_round.go)
	// ccPlugins: Persona's Claude Code plugin in the sessions outside Persona's terminals that loaded it (ccplugin.go).
	ccPlugins ccPluginRegistry
	// uncertainResumes: resumes whose outcome was uncertain, which the assistant's next resume waits out
	// (stop_provenance.go).
	uncertainResumes resumeStarts
	// freshForks: branches nothing has started yet, which a message may start (stopped.go); a stopped agent may not.
	freshForks     map[string]bool
	starts         startLog           // sessions starting in the background (starting.go)
	ups            uploads            // files arriving from the phone (upload.go)
	fileOps        fileOperations     // copy / zip progress polled by the phone and web (fileoperation.go)
	archiveStreams archiveStreamCache // bounded in-memory cursors for file.archive_entry (file_archive.go)
	sysOnce        sync.Once          // system: read once (metrics.go)
	sys            proto.System
	health         machineHealth // disks and limits near exhaustion, read with the samples (machine_health.go)

	// Streaming uploads and test hooks for machine file browser (machine_files_write.go).
	mfUps                        machineFileUploads
	machineFileUploadMaxBytes    int64                 // test override (0 = proto.MachineFileUploadMaxBytes)
	machineFileWriteBeforeVerify func()                // test hook invoked before pre-rename re-verification
	machineFilePreviewAfterRead  func()                // test hook invoked after preview read before post-read stat verification
	copyBeforeTreeHook           func()                // test hook invoked in copyOne before copyTree
	copyEng                      *filelocal.CopyEngine // pinned-root copy engine (filecopy_shell.go), made on first use
	zipEng                       *filelocal.ZipEngine  // zip archive engine (zip_shell.go), made on first use

	// droppedResume: herdr servers (ServerID) found too old to keep a resume command, each warned about once
	// (herdrresume.go warnDroppedResume).
	droppedResume map[string]bool

	// startsBegun: when the latest start of a session that starts does not hold began (transcript_files.go).
	startsBegun startsBegun
	// missingTranscripts: live Claudes seen working with no transcript found (transcript_missing.go).
	missingTranscripts missingTranscripts

	// share: what the node keeps of launcher switches outside the state records, shared by a resident node's Nodes
	// (switch_share.go, attach.go); nil until the first use when attach set none (switches).
	share atomic.Pointer[switchShare]

	// The pi family's panes listed by their fallback id, and omp's stopped sessions (pifamily.go, ompdisk.go).
	familySeen map[string]familySeenPane // omp pane -> first seen (zero: there when the node started), last session
	ompDisk    *light.DiskStore
	// ompFullIndex is the uncapped catalog of every omp session file (sessions.history and old stopped sessions);
	// ompTranscripts caches the parsed pi-compatible JSONL of stopped omp sessions for session.items paging.
	ompFullIndex   *light.FullIndex
	ompTranscripts *light.TranscriptCache
	ompFiles       map[string]string // omp session id -> the session file herdr's omp integration reported (ompresume.go)

	// cursor reads Cursor CLI's conversations under ~/.cursor once the manager turns it on (node.configure
	// cursor_history, cursor_history.go); off by default.
	cursor cursorState
	// cursorACPOff disables the default Cursor ACP start path so new Cursor starts fall back to terminal mode
	// (node.configure cursor_acp, cursoracp_route.go); off (ACP enabled) by default.
	cursorACPOff atomic.Bool
	// cursorDefaultMode is the configured default permission mode for new Cursor sessions when no explicit
	// permission_mode is passed (node.configure cursor_default_permission_mode); defaults to bypassPermissions.
	cursorDefaultMode atomic.Pointer[string]
	// cursorPanes: which conversation each Cursor pane runs and its turn (cursor_pane.go)
	cursorPanes cursor.PaneStore
	// cursorAsk: when each open Cursor approval card was first seen (cursorask.go)
	cursorAsk cursor.AskTracker

	// usageRetried: when a conversation's message was last sent again after its transcript's usage was repaired
	// (assistant_usage.go): once in a while at most. Under mu; nil until the first.
	usageRetried map[string]time.Time

	// Antigravity automatic compaction. Policy, account reservations, and per-session
	// tracking each own their synchronization; pendingIxSessions stores immutable snapshots.
	agyIdlePolicy     compactbeforeinput.AgyIdlePolicy
	agyQuota          compactbeforeinput.AgyQuotaGate
	agyIdle           agy.IdleCompactor
	pendingIxSessions atomic.Pointer[map[string]bool]
	// adoptedFailures: failures a handover carried here, resumed once this connection's session state is loaded.
	adoptedFailures []adoptedFailure
	// fallbacks: each conversation's last model switch that answered, and the hold on it (assistant_fallback_hold.go).
	fallbacks map[string]*assistantFallback
	// unavailable: launcher + "\x00" + model a recovery found the gateway does not serve, and until when it is skipped.
	unavailable map[string]time.Time
	// recoveryMarks: the client-visible, node-owned record of each protected conversation's model recovery (#7824).
	// The durable copy lives in session state (state.put); this map is the working one and its hydration source.
	recoveryMarks map[string]*proto.ModelRecovery

	// The active manager session uses the registry belonging to its process's runtime services.
	runtimes       *runtimeRegistry
	runtimeHost    *RuntimeHost
	autoCompanions bool
	// resident is the process-long L1 kernel shared by every Node generation (nil on standalone/test Nodes).
	resident *resident.Resident
	mgrEpoch resident.ConnEpoch
	// keeperState is the compat view of the process-long conversation state; read via keeper() (W6-2 moves it).
	keeperState *assistantKeeper
	// Resuming (attach_resume.go): a resident node keeps a connection whose transport ended resumeWindow for the
	// manager to take back; onPeer is told the connection's peer once it is made.
	resumeWindow time.Duration
	onPeer       func(*rpc.Peer)
	// unread: what the connection this one replaced wrote that its manager may not have read, for a next manager
	// that asks for it (unread_carry.go); nil without one.
	unread *unreadCarry
	// hookOut sends a resident node's hook events without holding the hooks (hook_outbox.go).
	hookOut hooks.Observer
	// replayed is closed once what standby took while no manager was connected went to this one (spool_replay.go): new
	// hooks wait for it, so the manager hears them after the older ones. nil (tests' Nodes): nothing waits.
	replayed chan struct{}
	// ahead: the sessions and panes of live hooks that went before the replay (spool_replay.go).
	ahead hooks.ReplayAhead
	// spool is the resident node's (Attach), nil elsewhere: a node that serves by itself neither keeps nor replays.
	spool *hooks.Spool
	// stateReady is closed once the session state came from the manager (loadState, or a later try, reloadState);
	// stateMissed once the first try failed.
	stateReady  chan struct{}
	stateMissed chan struct{}

	// codexStarting: panes a Codex start is opening (codex_start.go): no thread is guessed for them meanwhile.
	codexStarting map[string]bool
	// codexClaims: public thread ids claimed by starting panes until bindPane and the initial state.put.
	codexClaims map[string]string
	// codexWaiting: Codex panes opened with no first message, by pane, until their thread is known (codex_waiting.go);
	// codexAttached: such a row's id → the thread it became; codexWaitLooking: the look for their threads runs.
	codexWaiting     map[string]*codexWait
	codexAttached    map[string]codexAttach
	codexManual      map[string]string // a manually attached thread, only while Codex still runs in its pane
	codexWaitLooking bool
	// codexAbandoned: failed starts whose pane could not be closed; a retry must close it before opening another.
	codexAbandoned map[string][]codexAbandonedStart
	// keptStarts: the tabs of failed starts kept open for a while, by pane (shellsettle.go keepStartTab); n.mu.
	keptStarts map[string]keptStart
	// finishedSince: when each finished Agent's terminal was first seen at rest, with its screen; agentTerms: the
	// terminals opened for Agents on engines without marks of their own (finished_close.go); herdrTabMarks: server-scoped
	// fallback ownership for herdr tabs whose initial persona_tab metadata report failed (personatab.go); n.mu.
	finishedSince map[string]finishedClock
	agentTerms    map[string]string       // pane -> the session it was opened for ("agent": not known yet)
	agentRoots    map[string]bool         // first shells of Agent worktrees on engines without tokens (personatab.go)
	herdrTabMarks map[string]herdrTabMark // pane -> {serverID, id} when herdr ReportMetadata failed transiently

	expectedTokensMu sync.Mutex
	expectedTokens   map[string]map[string]string
	expectedSynced   bool

	// ctxSent: assistant conversation → the snapshot sections it has seen. ctxOpenTodoIndex/ctxTools live in assistantState.
	ctxSent map[string]map[string]string
	ctxRev  map[string]int64 // assistant conversation → the revision of the last snapshot delivered to it (contextOlder)

	// ports: the agents' listening ports (ports.go); streams: the forwarded connections to them (streams.Mux).
	ports   portState
	streams *streams.Mux
	preview previewlocal.Host

	// hostAgents: each host's agents in its last answer (refreshHosts), kept for a host that does not answer.
	// Per-host snapshot sequence numbers and agentsGen keep delayed older snapshots from overwriting newer live state (#2133).
	// agentsGen numbers each merge of hostAgents as it is taken; agentsCommitted is the newest one written into agents. A
	// merge gives way only to a newer one already written, never to one still running (#17826).
	hostAgents      map[string][]host.Agent
	hostSnapSeq     map[string]uint64
	hostLayoutSeq   map[string]uint64
	hostAgentsSeq   map[string]uint64
	agentsGen       uint64
	agentsCommitted uint64
	// paneClaudes: when the outside-claude list first saw each claude whose environment names an engine pane, by pid
	// (claudeInPane's grace while its engine has not reported it yet).
	paneClaudes map[int]paneClaudeSeen
	// workspaceDirs avoids resolving every listed session directory every second.
	workspaceDirs workspaceDirectoryCache

	// fileUse: when each parsed transcript in files was last asked for (a counter), to drop the least recently used.
	fileUse map[string]uint64
	useTick uint64

	// Execution authority is published as one snapshot. Transport changes only invalidate it.
	policy               execpolicy.PolicyStore
	actionBatches        actionbatchgate.Book
	larkCfgTransport     uint64
	larkCfgTransportLive bool
	larkCfgTransportSeen bool
	larkAllowed          map[string]bool
	// secrets is a test's own hand-offs; nil: the process's, shared by every connection (secretenv.go handoffs).
	secrets *secretStage
	// gp is the proxy that adds the gates' credentials, made at its first use (gateproxy.go, #1317).
	gp *gateProxy
	// lark-cli (larkcligate.go): each command's risk level as lark-cli reported it, where the binary is, and the login
	// shell's PATH directories (larkLoginPATH, trustedPATH).
	larkRisks    map[string]string
	larkCLIPaths map[string]string
	larkPATH     []string
	larkPATHAt   time.Time

	// assistantPrepared keeps each assistant directory's last prepare state (clicall.go).
	assistantPrepared map[string]assistantPrepareState

	// claudeV is claude's version as last asked (agentplugin.go).
	claudeV claudeVersionCache
	// claudeNativeV belongs to the native Windows executable, independent of node.info's shell probe.
	claudeNativeV claudeVersionCache
	// engRep: the engines node.info said last, Orca's row as told since (orcaengine.go).
	engRep engineReport

	// agentFilters: the extensions' filters of sessions kept out of the list (node.configure, agentfilters.go)
	agentFilters []proto.AgentFilter
	// agentDirsBlocked: the patterns of the Agent folder rules that block (node.configure agent_dirs_blocked, agentdirs.go)
	agentDirsBlocked []string
	// herdrSessionsBlocked: named herdr sessions kept out of Persona (node.configure herdr_sessions_blocked, herdrsessions.go)
	herdrSessionsBlocked []string
	// herdrBlockedIDs: session ID -> named herdr session for sessions seen inside a blocked herdr session (herdrsessions.go)
	herdrBlockedIDs map[string]string

	restores    restoreMarks     // "back to the configured model" asked, until newer model evidence (model_restore.go)
	hookFlights hookFlights      // hook calls in progress by session: their process waits on them (model_restore.go)
	activeAsks  hooks.ActiveAsks // blocking interaction.create RPCs in progress by session and question call (hooks.go)
	// activeAsksShared is the process-long table bound from Resident for a
	// resident Node. When set, production ask/status paths use it so a reconnect
	// generation observes the same pending questions; nil keeps the per-Node
	// activeAsks value for standalone and test Nodes.
	activeAsksShared *hooks.ActiveAsks
	outsideListed    map[string]bool // sessions last listed by claudeSessions (guarded by mu; claudebg.go)
	outsideListGen   atomic.Uint64   // bumped when outside approval state changes so pollAgents drops stale snapshots

	// dialogWait: first messages waiting for the dialog that kept them out to be answered (firstprompt.go).
	dialogWait sync.WaitGroup
	// media: the screen-share module's per-node live-video / Phone Screen / RFB-login service (screenport). It is nil
	// in a build without the module; screenMedia() additionally returns nil when the hub switched it off, so a live
	// screen then runs as the plain relayed 5900 stream. The login registry, busy count and Phone Screen sessions now
	// live in internal/modules/screen-share/nodescreen behind this port.
	media screenport.Media
	// links: the screen sessions (#6398, screenlink): a live screen whose phone asked for one has its RFB and video
	// streams as channels of one session, so they can move between routes without losing a byte. nil: never.
	links   screenport.Links
	linksMu sync.Mutex // serialize session admission with module shutdown
	// inputs: pixel scrolling (#7775, inputhelper.go): on a Mac, each paired 5900 stream is read for the phone's scroll
	// records, which go to Persona Input. The RFB record parser is the screen-share module's InputWrap; without it the
	// streams pass as they come.
	inputs      *screenInputs
	methodsOnce sync.Once
	rpcMethods  Methods
}

// assistantState holds assistant-Chat fields no root white-box test accesses by
// a bare n.<field> selector. Lock discipline is unchanged (n.mu or the field's
// own mutex); test-pinned assistant fields stay on Node.
type assistantState struct {
	cacheWarm            *assistantCachePool                                 // warm launcher cache pool (assistant_cache_keepalive.go)
	skillImports         assistantskills.Importer                            // native skill-directory importer
	compactDoneSnapshots map[string]compactDoneSnapshot                      // Compaction=Done rows for conversations with no live process or transcript (#24951), guarded by mu
	assistantCategories  map[string]sessionCategoriesState                   // session id -> last manager-attested categories
	roundForks           map[string]string                                   // forked supervision round id -> base supervisor id
	recovery             *assistantrecovery.Registry[*assistantTurnRecovery] // bounded model-failure table, shared by generations/keeper
	recoveryClosed       bool                                                // the ending Node halted recovery attempts
	recoveryPersistMu    sync.Mutex                                          // serializes recovery-marker snapshot with state update
	profileSeedMu        sync.Mutex                                          // orders assistant profile hook-seed across starts
	assistantSkillsMu    sync.Mutex                                          // native skill dirs/instructions across concurrent prepares
	resumeSignIn         resumeSignInCache                                   // launcher sign-in per profile for resume
	ctxOpenTodoIndex     map[string]string                                   // last raw Todo index across compaction (baseline only)
	ctxTools             map[string][]string                                 // tools the assistant process last started with
}

// activeAskTable returns the process-long ask table for a resident Node, or the
// Node-private table for standalone/test Nodes. It is nil-safe: a zero Node
// still gets a usable value table.
func (n *Node) activeAskTable() *hooks.ActiveAsks {
	if n != nil && n.activeAsksShared != nil {
		return n.activeAsksShared
	}
	return &n.activeAsks
}

// nodeRPC adapts domains that still live on Node. Each connection binds its
// own receiver, using the same table and name checks as the command's bindings.
var nodeBindings = map[methodName]func(*Node, *Methods){}

func nodeRPC[P, R any](name methodName, fn func(*Node, context.Context, P) (R, error)) {
	name.mustAllow(false, fn != nil)
	register(&nodeBindings, name, func(n *Node, methods *Methods) {
		Bind(methods, string(name), func(ctx context.Context, p P) (R, error) { return fn(n, ctx, p) })
	})
}

func (n *Node) methods() *Methods {
	n.methodsOnce.Do(func() {
		for _, bind := range nodeBindings {
			bind(n, &n.rpcMethods)
		}
		BindSession(&n.rpcMethods, assistantwire.DeviceAssistantCodexTitle, func(ctx context.Context, a Admission, p nodeproto.CodexTitleParams) (any, error) {
			return ok(nodekit.NameCodexThread(ctx, a.SessionID(), p.Title, n.codexAssistantTitle, a.Check))
		})
		BindSession(&n.rpcMethods, "session.side_promote", func(ctx context.Context, a Admission, _ struct{}) (map[string]string, error) {
			return n.promoteSide(ctx, a.SessionID(), false)
		})
	})
	return &n.rpcMethods
}

// NodeOption configures one Node instance. Options are applied by New and never shared between Nodes.
type NodeOption func(*Node)

// New assembles a fresh method table for one connection. Arguments may be NodeOptions or legacy methods-binding functions.
func New(version string, args ...any) (*Node, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	// ssh sessions get a minimal PATH; herdr and claude usually live in ~/.local/bin. Tools a version manager installs
	// (git-lfs through mise, #10127) come after the rest (toolpath.go).
	// A later hub connection of a resident node starts from the PATH the last New made, without hub.json's directories
	// (withoutExtraPath): those already lead with these, and the configure that follows puts hub.json's back.
	extra := []string{filepath.Join(home, ".local/bin"), filepath.Join(home, "bin"), filepath.Join(home, "go/bin"), "/opt/homebrew/bin", "/usr/local/bin", "/usr/local/go/bin"}
	path, resident := withoutExtraPath(os.Getenv("PATH"))
	if !resident {
		path = withDirsBefore(path, extra)
	}
	path = withDirsAfter(path, versionManagerShims(home, os.Getenv))
	os.Setenv("PATH", path)
	resetExtraPath(path)
	dir, err := identity.PrepareHome(home)
	if err != nil {
		return nil, err
	}
	exe, bin, err := selfProgram(home, dir) // after PrepareHome: its alias is one of bin's spellings (selfprogram.go)
	if err != nil {
		return nil, err
	}
	scope, err := readNodeSessionScope(home, dir)
	if err != nil {
		return nil, err
	}
	n := &Node{
		Version: version,
		home:    home,
		dir:     dir,
		exe:     exe,
		bin:     bin,
		logger:  log.New(errreport.Stderr, "node: ", log.LstdFlags|log.Lmsgprefix),
		files:   map[string]*transcript.File{},
		paths:   map[string]string{},
		watches: map[string]*watch{},
		agents:  map[string]host.Agent{},
		panes:   map[string]string{},

		metas:    map[string]quickMeta{},
		bgScans:  map[string]*bgScan{},
		panePIDs: map[string]panePID{},
		modes:    map[string]sessionModes{},
		driving:  map[string]bool{},
		events:   newHerdrEvents(),
		// Only the opt-in out-of-process resident-upgrade E2E enables this: its
		// isolated Codex fixture lives under the short /tmp root for socket length.
		// Production keeps the temporary-home protection (#34815).
		allowTempCodexHomes: os.Getenv("PERSONA_NODE_E2E_ALLOW_TEMP_CODEX_HOMES") == "1",
		cdirs:               newClaudeDirs(),
		hooks:               newHookTurns(),
		codices:             newCodexRegistry(),
		runtimes:            newRuntimeRegistry(),
	}
	n.boot.node, n.boot.host = time.Now().UTC(), sysmon.BootTime()
	// The screen-share module's per-node media service (live video, Phone Screen, RFB login). The host reads n's mux,
	// logger, awake hold and screen sessions lazily (n.streams is built when the node starts serving), so it is safe to
	// construct here. Nil in a build without the module; the switch is applied at each use via screenMedia().
	n.media = screenport.NewMedia(&nodeScreenHost{n: n})
	if runtime.GOOS == "darwin" && n.media != nil {
		n.inputs = &screenInputs{logf: n.logger.Printf, signed: n.media.SignedIn} // Persona Input (#7775)
	}
	for _, arg := range args {
		switch v := arg.(type) {
		case NodeOption:
			v(n)
		case func(*Methods, string, string, *log.Logger):
			v(n.methods(), home, dir, n.logger)
		default:
			return nil, fmt.Errorf("node.New: unsupported option %T", arg)
		}
	}
	n.sessionScope = scope
	n.codices.index.logf = n.logf
	// Seed the hub-capability snapshot from the node-local cache so a HUP/deploy
	// process replacement's startup mcp.json write keeps the confirmed namespace
	// policy instead of briefly rewriting the dual legacy registration.
	n.seedHubPersonaContracts()
	// The write boundary last recorded on this computer, until a fetch succeeds (write_boundary_seed.go): a main
	// conversation started before the manager answers does not start without it.
	n.seedWriteBoundaryPolicy()
	n.loadWriteBoundaryStarts() // and the conversations it started protected (write_boundary_starts.go)
	if n.external, err = loadExternalAdapterRegistry(); err != nil {
		n.logger.Printf("external adapter: configuration unavailable")
	}
	if n.repoAdapters, err = loadRepoAdapterRegistry(dir); err != nil {
		n.logger.Printf("repository adapter configuration rejected: %v", err)
	}
	if n.deliveryVerifiers, err = loadDeliveryVerifierRegistryFromEnv(); err != nil {
		n.logger.Printf("delivery verifier configuration rejected: %v", err)
	}
	if n.uid, err = LoadMachineUID(dir); err != nil {
		n.logger.Printf("machine uid: %v", err) // the hubs then treat this computer as theirs alone
	}
	n.loadBlockedAgentDirs()     // before the first hook or replay: the hub tells them again once connected (agentdirs.go)
	n.loadBlockedHerdrSessions() // before the first host scan or hook (herdrsessions.go)
	if n.dir != "" {
		if err := n.foldGrants.BindFile(filepath.Join(n.dir, foldGrantsFile)); err != nil {
			n.logger.Printf("fold grants: %v", err)
		}
	}
	// Persona Screen/Phone Screen wiring (the macOS video helper starter, Phone Screen cluster and leftover restore)
	// happens inside the screen-share module's Service.New when this is macOS; the node core only supplies the host.
	// Screen sessions (#6398), from the screen-share module (internal/node/screenport): with direct routes, a listener
	// on this computer's LAN and Tailscale addresses, only while a session is live, and never when the macOS firewall
	// would ask about it. Without the module a live screen is the plain relayed stream.
	if newLinks := screenport.New(); newLinks != nil {
		n.links = newLinks(n.logger.Printf)
	}
	n.configureCodex(proto.CodexConfig{})
	n.hosts = host.NewRegistry(nodeHosts(proto.EngineHerdr, false, n.logger.Printf)...) // herdr until engine.use, botmux until the hub says
	n.syncHerdrHostBlocked()
	n.resetSignals()
	n.state = newState()
	n.ports.kick = make(chan struct{}, 1)
	go sweepTerminalUploads(dir, time.Now()) // pasted files older than a week (upload_sweep.go)
	if cacheDir, err := localpath.PrivateCacheDir("transcript-index"); err == nil {
		diskindex.ConfigureRoot(cacheDir, diskindex.DefaultMaxBytes)
	}
	return n, nil
}

// ServeStandalone runs the stdio protocol with its own local endpoints after
// nodecmd has determined that there is no resident to relay to.
func ServeStandalone(ctx context.Context, n *Node, config LocalConfig, in io.Reader, out io.Writer) error {
	n.autoCompanions = true
	return serveStandalone(ctx, n, config, in, out)
}

func serveStandalone(ctx context.Context, n *Node, config LocalConfig, in io.Reader, out io.Writer) error {
	ctx, end := context.WithCancelCause(ctx)
	defer end(nil)
	owner := newSocketOwner(config.AttachPath+".run", nil, config.HookPath, config.RuntimePath)
	if err := owner.claimStandalone(ctx, config); err != nil {
		return fmt.Errorf("standalone node sockets: %w", err)
	}
	defer owner.close(nil)
	if config.OnStandaloneClaimed != nil {
		config.OnStandaloneClaimed(ctx)
	}
	n.prepareAgentFiles()
	rh := NewRuntimeHost(n.Version, config.DataDir, config.RuntimePath)
	rh.autoCompanions = n.autoCompanions
	services, stopLocal := owner.startLocal(ctx, config, rh, nil, n.logf)
	defer stopLocal()
	// A hub that pings and then falls silent is gone (a half-open link, #30255): the connection ends so that this
	// process exits and frees the sockets the hub's next node needs (hubwatch.Watch).
	hub, moves := hubwatch.New(in, time.Now), n.ResidentSocket != ""
	n.onPeer = func(p *rpc.Peer) {
		p.ObserveFrame = hub.Observe
		if moves {
			go n.moveToResident(ctx, p, func() { end(errMovedToResident) })
		}
	}
	go n.watchHub(ctx, hub, hubSilence, end)
	r, release := hubwatch.ReadUntilDone(ctx, hub)
	defer release()
	err := n.Serve(ctx, r, out, services)
	if cause := context.Cause(ctx); errors.Is(cause, errMovedToResident) || errors.Is(cause, hubwatch.ErrSilent) {
		return nil
	}
	return err
}

func (n *Node) prepareAgentFiles() {
	if err := n.writeClaudeConfig(); err != nil {
		n.logger.Printf("write claude config: %v", err)
	}
	n.ensureAgyHooks()      // agyhooks.go
	n.ensureAgyDesktopMCP() // agy_desktop_mcp.go
}

// Serve runs the manager protocol for one session using injected local services.
func (n *Node) Serve(ctx context.Context, r io.Reader, w io.Writer, local *localServices) error {
	ctx, cancel := context.WithCancel(tuisubmit.WithInputReportWake(ctx))
	defer cancel()
	n.serveCtx = hooks.WithNodeLife(ctx, ctx)
	defer n.releaseReadonlyReports() // standalone ends grants; resident shares them through carry
	if n.keeper() != nil {
		defer n.handOverAssistants() // last, once nothing of this connection runs (assistant_keep.go)
	}
	defer n.withdraws.looks.Open(ctx)() // nothing of this connection reads transcripts once it has ended
	n.logical = n.execution().Connect(ctx)
	defer n.logical.Release()
	n.sessionConfigReady = make(chan struct{})
	n.assistantConfigReady = make(chan struct{})
	n.sessionListingPending.Store(true)
	n.usageWin.mu.Lock()
	n.usageWin.awaitingConfig = true
	n.usageWin.mu.Unlock()
	n.mu.Lock()
	n.gateClosedSince, n.gateDropLogAt, n.gateDropCount, n.gateLoggedDrop = time.Now(), time.Time{}, 0, false
	n.mu.Unlock()
	n.peer = rpc.New("n", w)
	runtimeextras.ApplyNodeLimits(n.peer, n.logger.Printf)
	n.peer.AcceptTrace = true // the hub's trace, passed on by the manager: a send's span starts under it (assistantSend)
	n.peer.AcceptEpoch = true
	// Every outbound line hides values handed to Agent starts (secretenv.go).
	// Terminal frames have already been scrubbed for both output paths.
	n.peer.LineFilter = n.scrubRPCLine
	if n.updater != nil {
		n.peer.LineWritten = updateResponseWritten(n.updater.ResponseWritten)
	}
	// A manager that knows lanes asks for them after node.info (docs/protocol/protocol.md "Lanes"): pongs and answers
	// then pass file chunks and updates on the way.
	n.peer.EnableLanes(nodeproto.ControlLane, nodeproto.BulkLane)
	n.peer.CreditReplies(nodeproto.NodeCreditReplies...)
	n.stopLoss.Reset()
	if n.resumeWindow > 0 { // a resident node's: the connection outlives a transport that ends (attach_resume.go)
		n.peer.EnableResume(n.resumeWindow)
		n.peer.OnLost = func(err error) {
			n.revokeLostTerminalOutput()
			runtimeextras.LogNodeConnectionLostForHandover(n.logger.Printf, err, n.resumeWindow, n.resident.HandoverHold().IsConnPlannedDisconnect(&n.mgrEpoch))
		}
	}
	n.peer.TrackReplies = n.reload != nil || assistantwire.HotHandoverEnabled()
	// A tool call whose caller went away (the assistant's turn stopped, a hook killed) ends on the hub too: an
	// approval it was waiting on is withdrawn, not left to run the call when allowed later (#2597).
	n.peer.Cancels = map[string]bool{"mcp.call": true, "state.load": true, assistantwire.NodeInTurn: true, assistantwire.NodeToolErrorRecall: true}
	n.peer.OnRequest = n.handle
	n.peer.BufferNotify = n.resident.HandoverHold().BufferNotifyFunc(&n.mgrEpoch)
	n.streams = streams.New(n.peer.Notify)
	defer n.external.Close()
	n.netTunnels.reset()
	defer n.netTunnels.reset()
	defer n.preview.Close()
	defer n.endScreenLinks()
	defer n.streams.CloseAll()
	defer n.mfUps.abortAll()
	defer n.archiveStreams.closeAll()
	defer n.closeFulls() // none of the web's full herdr clients outlives this hub connection (fullclient.go)
	defer func() {
		if n.keeper() == nil {
			n.existingSourceProxy().Close()
		}
	}() // release standalone Node attribution proxy after warm agy pool stops
	defer n.closeAgyModelRunPool() // tear down any warm agy acp model.run worker before Serve exits (modelrun_agy_pool.go)
	n.peer.OnEventContext = func(ctx context.Context, event string, params json.RawMessage) {
		if n.resident.HandoverHold().HandleEvent(ctx, n.resident.ManagerEpochs(), &n.mgrEpoch, n.peer, event, params) {
			return
		}
		if n.resident.ManagerEpochs().CheckRPC(ctx, &n.mgrEpoch, event) == nil &&
			!n.receipts.Signal(event, params) && !n.onMCPWait(event, params) && !n.streams.Event(event, params) && !n.onFullEvent(event, params) && !n.onRouteFenceEvent(event, params) &&
			!n.onSessionsResync(event) && !n.stopLoss.HandleEvent(event, params, func() { n.stopLoss.ScheduleInterrupt(ctx, func() { _ = n.interruptStopLossMatches() }) }) {
			n.onTerminalEvent(event, params)
		}
	}
	if n.onPeer != nil {
		n.onPeer(n.peer)
	}
	if n.external != nil {
		peer := n.peer
		n.external.SetOnChange(func() { _ = peer.Notify("launchers.changed", map[string]any{}) })
	}
	n.reload.peer(n.peer, func() {
		cancel()
		if closer, ok := r.(io.Closer); ok {
			_ = closer.Close()
		}
	}, n.termOutput.RevokeAll)
	defer n.reload.peer(n.peer, nil)
	// Existing runners can call their gate before the first new session starts.
	// Bind once here so an old callback cannot switch a resident proxy back.
	defer n.gates().cur.Bind(n).Release()
	n.fsw.start(ctx, func(c fsChanged) { _ = n.peer.Notify(methodFsChanged, c) })
	defer n.fsw.close()
	if local != nil {
		n.runtimeHost = local.runtime
		n.runtimes = local.runtime.reg
	}

	n.cdirs.report = func(dirs []string) { _ = n.peer.Notify("claude.dirs", map[string]any{"dirs": dirs}) }
	go n.watchClaudePlugin(ctx) // claudeplugin.go
	n.engRep.extraKick = make(chan struct{}, 1)
	go n.watchEngineReports(ctx) // orcaengine.go
	n.codices.report = func(cfg proto.CodexConfig) { _ = n.peer.Notify("codex.inventory", cfg) }
	go n.runCodex(ctx)
	var adopted []*assistantProc
	if n.keeper() != nil { // before the state loads: a conversation taken over has lost no background task
		n.installRunnerAdoptions() // runners an earlier node process handed over (runner_handover.go)
		adopted = n.keeper().adopt(n)
	}
	var detachRuntime func()
	startLocalSession := func() {
		n.startState(ctx, adopted)
		if rh := n.runtimeHost; rh != nil {
			detachRuntime = rh.attach(n)
		}
	}
	if local == nil {
		startLocalSession()
	} else {
		retire := local.hooks.activate(n.serveCtx, n, startLocalSession)
		defer retire()
	}
	if detachRuntime != nil {
		defer detachRuntime()
	}

	go n.startWhenConfigured(ctx) // polling and the engine's events, once the hub said which engine (engine.go)
	go n.warmTranscripts(ctx)
	reaped := make(chan struct{})
	go func() { defer close(reaped); n.reapAssistants(ctx) }()
	if n.keeper() == nil {
		// The end of this connection is the end of its conversations (stopAtConnectionEnd): returned only once they
		// have exited, since the process exits right after (`node --stdio`) and they would go on without it (#4259).
		defer func() {
			cancel()
			select {
			case <-reaped:
			case <-time.After(reaperStopWait()):
			}
			n.ownerLineReport().stop()
		}()
	}
	go n.meterUsage(ctx, n.stateReady)
	go n.backfillUsage(ctx, n.stateReady) // the days before the hub's history, once (usage_backfill.go)
	go n.resplitUsage(ctx, n.stateReady)  // the last week split by directory, once (usage_resplit.go)
	go n.runUsageWindows(ctx)
	go n.sampleMetrics(ctx)
	go nodeerrors.Run(ctx, n.peer) // its own error reports, to the manager (nodeerrors.Report)
	go n.watchPorts(ctx)
	go n.modelRecoveryLoop(ctx)
	go n.closeFinishedLoop(ctx) // finished Agents' terminals after their grace period (finished_close.go)
	go n.localWorkspace().RunWorktreeCacheSweepLoop(ctx)
	go n.keepProbesFresh(ctx) // a message after a quiet spell finds its launcher's probe fresh (#9097)
	n.startTodoTokensReconciler(ctx)
	defer n.starts.close()
	defer n.switches().leave(n) // the records of a switch still running go to the next connection's Node
	// First once the connection ended: the hook events it never sent are in the spool before the next one replays it.
	defer n.hookOut.Wait(5 * time.Second)
	defer n.termOutput.RevokeAll()
	err := n.peer.Serve(ctx, r)
	cancel() // accepted local calls stay with this session as it ends
	return err
}

// startState loads the session state for this connection and, on a resident node's, replays what its standby took
// (spool_replay.go): the replay waits for the state, and local dispatch for the replay. A first try that
// fails is tried again on this connection (reloadState).
func (n *Node) startState(ctx context.Context, adopted []*assistantProc) {
	n.stateReady, n.stateMissed = make(chan struct{}), make(chan struct{})
	// Before anything lists or takes a hook: nothing is written or cached on a guess about a session not loaded yet.
	n.state.beginLoad()
	go func() {
		ok := n.loadState(ctx)
		n.noteVisitorProcesses() // of what the runtimes listed before
		if ok {
			close(n.stateReady)
			go n.recoverTUIInputsAfterConfig(ctx)
		} else {
			close(n.stateMissed)
		}
		n.resumeAssistants(adopted)
		n.resumeAdoptedFailures(ok)
		if !ok && n.reloadState(ctx) {
			n.persistAdoptedCodexTasks(adopted)
			n.noteVisitorProcesses()
			n.ultracodeStateReloaded() // stored observations read in again; what was seen meanwhile of Persona's sessions written
			close(n.stateReady)
			go n.recoverTUIInputsAfterConfig(ctx)
		}
	}()
	go n.retryWorkerReports(ctx)
	go n.retryTUIInputReports(ctx)
	if n.spool != nil {
		n.replayed = make(chan struct{})
		go func() {
			if n.replaySpool(ctx, n.spool) { // notifications the manager did not take: again on this connection
				n.replay().RetryNotifications(ctx, n.spool)
			}
		}()
	}
}

// foldGrantsFile keeps node-local per-session "Always" grants for non-sensitive folded MCP tools.
const foldGrantsFile = "fold-grants.json"

// stateLoadTimeout bounds one try of state.load.
const stateLoadTimeout = 20 * time.Second

// loadState pulls session state from the hub and uploads legacy sessions.json once.
func (n *Node) loadState(ctx context.Context) bool {
	defer n.ultracodeStateLoaded()
	n.resident.StateDirty().NextConnEpoch()
	n.state.mu.Lock()
	n.state.persist, n.state.onDelete = n.persistState, func(id string) { n.resident.StateDirty().ClearClean(id, 0) }
	n.state.mu.Unlock()
	n.importLegacyState()
	return n.fetchState(ctx)
}

// reloadState retries state.load on backoff until it succeeds or ctx ends.
func (n *Node) reloadState(ctx context.Context) bool {
	for i := 0; ; i++ {
		if !sleepCtx(ctx, hooks.RetryWait(i)) {
			return false
		}
		if n.fetchState(ctx) {
			n.logger.Printf("load state from hub: loaded on try %d", i+2)
			return true
		}
	}
}

func (n *Node) notifyState(id string, v sessionState) error { return n.notifyStateVer(id, v, 0, 0) }
func (n *Node) notifyStateVer(id string, v sessionState, ver, epoch uint64) error {
	return n.peer.Notify("state.put", struct {
		SessionID string       `json:"session_id"`
		State     sessionState `json:"state"`
		Version   uint64       `json:"version,omitempty"`
		ConnEpoch uint64       `json:"conn_epoch,omitempty"`
	}{id, v, ver, epoch})
}

// persistState records dirty state and pushes state.put through the hub.
func (n *Node) persistState(id string, v sessionState) {
	sd := n.resident.StateDirty()
	ver := resident.RecordState(sd, id, v)
	if n.peer == nil {
		devicewire.ShareCreationLog(n.logf, id, "node_notify", "peer_unavailable")
		return
	}
	if err := n.notifyStateVer(id, v, ver, sd.ConnEpoch()); err != nil {
		devicewire.ShareCreationLog(n.logf, id, "node_notify", "send_error")
		n.switches().keep(n, id, v)
	} else if v.CreationID != "" || v.Incarnation != "" {
		devicewire.ShareCreationLog(n.logf, id, "node_notify", "sent_unacknowledged")
	}
}

func (n *Node) fetchState(ctx context.Context) bool {
	if n.peer == nil {
		return false
	}
	loadCtx, cancel := context.WithTimeout(ctx, stateLoadTimeout)
	defer cancel()
	var res struct {
		Sessions      map[string]sessionState   `json:"sessions"`
		OlderStarts   []string                  `json:"older_persona_starts"`
		AgyIdleQuotas *devicewire.AgyIdleQuotas `json:"agy_idle_quotas"`
		StopLoss      *proto.StopLossSnapshot   `json:"stop_loss"`
		KeepsRewinds  bool                      `json:"keeps_rewinds"`
	}
	if err := n.peer.Call(loadCtx, "state.load", map[string]any{"agy_idle_quotas": true}, &res); err != nil {
		n.logger.Printf("load state from hub: %v", err)
		return false
	}
	n.agyQuota.Restore(res.AgyIdleQuotas, n.peer, n.logger)
	n.restoreBackendOrcaStarts(res.Sessions)
	n.state.persistMu.Lock()
	resident.ReconcileMerged(n.resident.StateDirty(), res.Sessions, n.state.merge, func(id string) (sessionState, bool, bool) {
		n.state.mu.Lock()
		cur, ok := n.state.Sessions[id]
		_, rev := n.state.revokedGuests[id]
		n.state.mu.Unlock()
		return cur, ok, rev
	}, func(v sessionState) bool { return v.Guest != nil && len(v.Guest) == 0 },
		func(id string, v sessionState, ver, epoch uint64) { _ = n.notifyStateVer(id, v, ver, epoch) })
	n.state.persistMu.Unlock()
	n.state.rememberOlderStarts(res.OlderStarts)
	if applied, _ := n.stopLoss.ApplyStateLoad(res.StopLoss); applied {
		n.stopLoss.ScheduleInterrupt(ctx, func() { _ = n.interruptStopLossMatches() })
	}
	forgetOfflineScan()
	n.flushSegmentInputs()
	n.switches().receive(n)
	n.clearKeptStopTaskInventories()
	go n.recoverAssistantTasksAfterConfig(ctx, func(id, text string) error { return n.recoverAssistantSend(ctx, id, text) })
	panes := n.state.panes()
	n.mu.Lock()
	for pane, id := range panes {
		if _, ok := n.panes[pane]; !ok {
			n.panes[pane] = id
		}
	}
	n.mu.Unlock()
	n.cursor.roots.SetAuthorityReady(true)
	n.cursor.roots.Restore(n.cursorBridgeHost())
	if n.execution().NoteKeepsRewinds(res.KeepsRewinds) {
		n.notifySessionsSoon()
	}
	return true
}

func (n *Node) recoverAssistantTasksAfterConfig(ctx context.Context, send func(id, text string) error) {
	if n.assistantConfigReady == nil {
		n.recoverAssistantTaskBatch(ctx, send, nil)
		return
	}
	wait := time.NewTimer(configWait)
	defer wait.Stop()
	select {
	case <-n.assistantConfigReady:
		n.recoverAssistantTaskBatch(ctx, send, nil)
		return
	case <-ctx.Done():
		return
	case <-wait.C:
	}
	attempted := map[string]bool{}
	n.recoverAssistantTaskBatch(ctx, send, attempted)
	select {
	case <-n.assistantConfigReady:
		n.recoverAssistantTaskBatch(ctx, send, attempted)
	case <-ctx.Done():
	}
}

// recoverAssistantSend needs an explicit origin decision before it may resume a pre-upgrade record. Without one, an
// Inbox session would be indistinguishable from an ordinary one and could recover with ordinary built-in tools.
// Keep its lost tasks for the next connection instead. A known ordinary record retains the older-hub fallback.
func (n *Node) recoverAssistantSend(ctx context.Context, id, text string) error {
	ctx, cancel := context.WithTimeout(ctx, 150*time.Second) // covers the Persona tools wait (65s) and one reload (45s)
	defer cancel()
	if err := n.stopLoss.WaitReady(ctx); err != nil {
		return err
	}
	launcher, execution, err := n.recoveryExecution(ctx, id)
	if err != nil {
		return err
	}
	if dec, blocked := n.stopLoss.BlocksNewStart(n.stopLossTarget(id, launcher, execution.Model)); blocked {
		return stoploss.NewBlockedError(dec)
	}
	_, err = n.assistantSend(ctx, id, "", launcher, text, nil, "", "", execution)
	return err
}

// recoveryExecution is how lost-task recovery starts conversation id: the manager's decision, or without one, the
// stored origin and, whether it is the main conversation, startsAsMain's answer (the stored mark or the boundary kept
// for it), so a protected main conversation is not recovered without its write boundary.
func (n *Node) recoveryExecution(ctx context.Context, id string) (string, modelExecution, error) {
	launcher, execution, answered := n.assistantModelDecision(ctx, id)
	if !answered || !execution.OriginKnown {
		st, ok := n.state.get(id)
		if !ok || !st.OriginKnown {
			return "", modelExecution{}, errors.New("manager origin attestation unavailable; lost tasks kept for retry")
		}
		execution.IsMain = n.startsAsMain(id, st.IsMain, execution, answered)
		execution.Origin, execution.OriginKnown, execution.Visitor = st.Origin, true, st.Visitor
	} else if !execution.IsMain {
		n.forgetWriteLaunchKept(id) // the manager's word that it is not the main conversation
	}
	if execution.Visitor && !n.isVisitorSession(id) {
		return "", modelExecution{}, nodekit.ErrVisitorMismatch
	}
	if n.isVisitorSession(id) {
		execution.Visitor = true
	}
	execution.OriginDecisionRequired = true
	return launcher, execution, nil
}

func (n *Node) handle(ctx context.Context, method string, params json.RawMessage) (result any, resultErr error) {
	if resident.NeedsSwitchAdmission(method) {
		done, err := n.switching.Enter()
		if err != nil {
			return nil, err
		}
		defer done()
	}
	ctx, endSpan := runtimeextras.StartNodeSpan(ctx, method)
	defer func() { endSpan(resultErr) }()
	if method == assistantwire.MethodManagerHandover {
		return n.resident.HandoverHold().HandleMethod(ctx, n.resident.ManagerEpochs(), &n.mgrEpoch, n.peer, params)
	}
	if err := n.resident.ManagerEpochs().CheckRPC(ctx, &n.mgrEpoch, method); err != nil {
		return nil, err
	}
	if n.reload != nil {
		if resident.IsHeadlessReloadMethod(method) {
			if err := n.reload.enterHeadless(); err != nil {
				return nil, err
			}
		}
		done, err := n.reload.enter()
		if err != nil {
			return nil, err // explicitly not started: the manager can retry on the replacement
		}
		if !rpc.AfterReply(ctx, done) {
			defer done()
		}
	}
	if method == "session.image" {
		return n.handleSessionImage(ctx, params)
	}
	result, resultErr = n.handleMethod(ctx, method, params)
	if resultErr == nil {
		n.markHubServing(method)
	} else if method == "session.screen" || method == "session.screen.before" || method == "session.keys" {
		// Classify at the RPC boundary so internal screen readers still see the original host error.
		if errors.Is(resultErr, host.ErrUnsupported) {
			resultErr = failure("unsupported", resultErr.Error(), map[string]any{"reason": "terminal_unsupported", "retryable": false})
		}
	}
	return result, nodekit.CodedGuestRefusal(resultErr, errGuestAgent)
}

// markHubServing lets a dropped deployment handover try again once this connection
// has actually been configured. node.info is earlier, while the manager is still adopting the peer.
func (n *Node) markHubServing(method string) {
	if n.reload == nil || n.peer == nil {
		return
	}
	if method != "node.configure" && method != "sessions.list" {
		return
	}
	n.reload.MarkServing(n.peer)
}

func (n *Node) handleMethod(ctx context.Context, method string, params json.RawMessage) (result any, resultErr error) {
	if strings.HasPrefix(method, "agentbot.") {
		return n.handleAgentBot(ctx, method, params)
	}
	if strings.HasPrefix(method, "assistant.segment.") {
		switch method {
		case "assistant.segment.turn", "assistant.segment.interrupt":
			return n.assistantSegmentTurn(ctx, method, params)
		case "assistant.segment.check", "assistant.segment.prepare", "assistant.segment.receipt", "assistant.segment.input", "assistant.segment.retire", "assistant.segment.restore":
			return n.assistantSegment(ctx, method, params)
		}
	}
	if method == "assistant.send" || method == "session.send" || method == proto.MethodSessionSendUnseen || method == assistantwire.DeviceAssistantAnswerAgain || method == assistantwire.DeviceSessionSendOnce {
		if err := n.segmentSendRefusal(ctx, params); err != nil {
			return nil, err
		}
	}
	if verb, ok := strings.CutPrefix(method, methodGitBackendPrefix); ok {
		return n.localWorkspace().BackendGit(ctx, verb, params)
	}
	if method == devicewire.MethodStartBackendSession {
		var envelope struct {
			Workspace json.RawMessage `json:"backend_workspace"`
			Visitor   bool            `json:"visitor"`
		}
		if err := json.Unmarshal(params, &envelope); err != nil {
			return nil, err
		}
		if envelope.Visitor {
			n.logVisitorWithoutIsolation("", "backend")
		}
		return n.localWorkspace().Execute(ctx, method, envelope.Workspace, params)
	}
	if strings.HasPrefix(method, "node.update.") {
		return n.handleUpdate(ctx, method, params)
	}
	if method == "task.workspace.capabilities" {
		return taskworkspace.Capabilities{
			Capability:        taskworkspace.Capability,
			Start:             true,
			EmptyRepositories: true,
			LocalGit:          true,
			SafeReclaim:       n.localWorkspace().SafeWorkspaceReclaim(),
			MirrorCacheOnly:   true,
		}, nil
	}
	if strings.HasPrefix(method, "task.workspace.") {
		return n.localWorkspace().Execute(ctx, strings.TrimPrefix(method, "task.workspace."), params, nil)
	}
	switch method {
	case nodeproto.SourceSend:
		if enabled := n.sourceSend.Load(); enabled == nil || !*enabled {
			return nil, refusal("source_permissions_not_negotiated", "The connected manager did not negotiate source permissions", nil)
		}
		method = "session.send"
		ctx = withSourceDelivery(ctx, params)
	case nodeproto.OwnerInterrupt:
		method = "session.interrupt"
		ctx, _ = withOwnerDelivery(ctx)
	case nodeproto.OwnerCardAnswer:
		method = "codex.answer"
		ctx, _ = withOwnerDelivery(ctx)
	}
	if method == "session.send" || method == "codex.answer" {
		ctx = promptLanguageContext(ctx, params)
	}
	if r, err, ok := n.methods().Dispatch(stoploss.WithSync(ctx, func(_ context.Context, p proto.StopLossSyncParams) (proto.StopLossSyncResult, error) {
		return n.stopLoss.HandleSync(p, n.interruptStopLossMatches)
	}), method, params); ok {
		return r, err
	}
	switch method {
	case devicewire.MethodTerminalOutputGrant, devicewire.MethodTerminalOutputUpdate:
		return n.terminalOutputRPC(ctx, method, params)
	case "session.share_projection":
		return n.shareProjection(ctx, params)
	case devicewire.MethodCloseTaskTerminal:
		var a devicewire.TaskTerminalCloseRequest
		if err := json.Unmarshal(params, &a); err != nil {
			return nil, err
		}
		status := n.closeTaskTerminal(ctx, a.Terminal, func() bool {
			var out struct {
				Authorized bool `json:"authorized"`
			}
			return n.peer != nil && n.peer.Call(ctx, devicewire.MethodAuthorizeTaskTerminal, a, &out) == nil && out.Authorized
		})
		return map[string]string{"status": status}, nil
	}
	if strings.HasPrefix(method, "plugin.node.") { // plugins' programs on this computer (plugins.go)
		return n.handlePlugins(ctx, method, params)
	}
	switch method { // the machine page's diagnosis and cache cleanup (machdiag/)
	case proto.MethodMachineDiagnose:
		return netdiag.Diagnose(ctx, params)
	case proto.MethodMachineCleanup:
		return netdiag.Cleanup(ctx, params)
	case proto.MethodMachineStorageCleanup:
		return n.machineStorageCleanup(ctx, params)
	}
	if method == codexTakeoverPrepare || method == codexTakeoverCommit {
		return n.codexTakeoverCall(ctx, method, params)
	}
	if method == proto.ClaudeTakeoverPrepare || method == proto.ClaudeTakeoverCommit {
		return n.claudeTakeoverCall(ctx, method, params)
	}
	type callParams struct {
		CheckStopped            bool                           `json:"check_stopped"`
		Path                    string                         `json:"path"`
		SessionID               string                         `json:"session_id"`
		CreationID              string                         `json:"creation_id"`
		Incarnation             string                         `json:"incarnation"`
		TodoCreationID          string                         `json:"todo_creation_id"`
		OpID                    string                         `json:"op_id"`
		ExclusiveWorkspace      bool                           `json:"exclusive_workspace"`
		CodexEffortFallback     string                         `json:"codex_effort_fallback"`
		TaskTerminalToken       string                         `json:"task_terminal_token"`
		Cwd                     string                         `json:"cwd"`
		Launcher                string                         `json:"launcher"`
		RequireLauncher         bool                           `json:"require_launcher"`
		AgentType               string                         `json:"agent_type"`
		Model                   string                         `json:"model"`
		ModelAliases            proto.ModelAliases             `json:"model_aliases"`
		ExplicitModel           string                         `json:"explicit_model"`
		ModelFingerprint        string                         `json:"model_fingerprint"`
		ProcFingerprint         string                         `json:"proc_fingerprint"`
		SupervisionInstructions *string                        `json:"supervision_instructions"`
		SupervisionRole         *assistantwire.SupervisionRole `json:"supervision_role"`
		DirectLeader            bool                           `json:"direct_leader"`
		StyleInstructions       *string                        `json:"style_instructions"`
		SessionProfile          assistantwire.SessionProfile   `json:"session_profile"`
		SystemPrompt            *string                        `json:"system_prompt"`
		StoppedBackgroundTasks  []string                       `json:"stopped_background_tasks"`
		ConfigDir               string                         `json:"config_dir"`
		Prompt                  string                         `json:"prompt"`
		CompactHandoffID        string                         `json:"compact_handoff_id"`
		ResumeSessionID         string                         `json:"resume_session_id"`
		ResumeAutomatic         bool                           `json:"resume_automatic"`
		A2AWakeOnSend           bool                           `json:"a2a_wake_on_send"`
		A2APriority             string                         `json:"a2a_priority"`
		A2AInterrupt            bool                           `json:"a2a_interrupt"`
		ResumeOutsideHealth     bool                           `json:"resume_outside_health"` // session.start: an extension's resume the hub does not list (resumeOutsideHealth)
		Host                    string                         `json:"host"`                  // session.start: the enabled host to open in ("" the default host, #2576)
		TaskID                  string                         `json:"task_id"`
		WorkspaceID             string                         `json:"workspace_id"`
		WorkspaceLabel          string                         `json:"workspace_label"`
		ReopenWorktreeWorkspace bool                           `json:"reopen_worktree_workspace"`
		NameHint                string                         `json:"name_hint"` // session.start: what a start whose first message goes after it is named after (codexapp_new.go)
		Text                    string                         `json:"text"`
		SkillOwner              string                         `json:"skill_owner"` // manager-owned identity for explicit skill selections
		Images                  []proto.Image                  `json:"images"`
		PreKeys                 []string                       `json:"pre_keys"`
		Keys                    []string                       `json:"keys"`
		Lines                   int                            `json:"lines"`
		Dialog                  bool                           `json:"dialog"` // session.screen: a newer hub's screen-card read (readScreen's card, #23323)
		BeforeSeq               int                            `json:"before_seq"`
		AfterSeq                *int                           `json:"after_seq"`
		Limit                   int                            `json:"limit"`
		SinceSeq                int                            `json:"since_seq"`
		Source                  string                         `json:"source"`
		Format                  string                         `json:"format"`
		Turns                   int                            `json:"turns"`
		LazyImages              bool                           `json:"lazy_images"`
		UserInputs              bool                           `json:"user_inputs"`
		MetaOnly                bool                           `json:"meta_only"`
		Highlights              bool                           `json:"highlights"`
		PendingToolUseIDs       []string                       `json:"pending_tool_use_ids,omitempty"`
		StarredItemIDs          []string                       `json:"starred_item_ids,omitempty"`
		StrictRead              bool                           `json:"strict_read"`
		FoldWork                bool                           `json:"fold_work"`
		FromSeq                 int                            `json:"from_seq"`
		ThroughSeq              int                            `json:"through_seq"`
		Name                    string                         `json:"name"`
		Pane                    string                         `json:"pane"`      // panes.*: a pane the host lists
		InPane                  string                         `json:"in_pane"`   // session.start: a failed start's kept tab to start in (startremedy.go)
		Direction               string                         `json:"direction"` // panes.split: right or down
		TabID                   string                         `json:"tab_id"`    // tabs.*, guarded session tab rename
		Label                   string                         `json:"label"`     // tabs.rename
		Kind                    string                         `json:"kind"`      // tabs.*, panes.git: the host kind ("" the engine's)
		Op                      string                         `json:"op"`        // panes.git: fetch, pull or push
		Action                  string                         `json:"action"`    // launchers.repair: which of its fixed repairs
		TabName                 *string                        `json:"tab_name"`
		ExpectedTabName         string                         `json:"expected_tab_name"` // guarded session tab rename from automatic naming
		TZ                      string                         `json:"tz"`                // the user's time zone
		DesktopApp              string                         `json:"desktop_app"`
		DesktopProjectID        string                         `json:"desktop_project_id"`
		CreateDirectory         bool                           `json:"create_directory"`
		IdempotencyKey          string                         `json:"idempotency_key"`
		BoundDirectories        []string                       `json:"bound_directories"`
		ContentTaint            *proto.ContentTaint            `json:"content_taint,omitzero"`
		ClearContentTaint       bool                           `json:"clear_content_taint,omitempty"`
		BoundaryConstraints     *proto.BoundaryConstraints     `json:"boundary_constraints,omitempty"`
		// HTTP is a quota plugin's request to send to a launcher's gateway (launchers.http); nil asks for the gateway.
		HTTP             *quota.Request                `json:"http,omitempty"`
		Async            bool                          `json:"async"`
		DeferMCP         bool                          `json:"defer_mcp"` // a supervised agy start links its role before MCP and the first prompt
		Title            *string                       `json:"title"`
		PermissionMode   string                        `json:"permission_mode"`
		EnforceReadonly  bool                          `json:"enforce_readonly"` // hub-resolved readonly capability, independent of the legacy permission mode (Y1)
		PlanThen         string                        `json:"plan_then"`        // session.start in plan mode: the mode after its plan (planthen.go)
		SecretTicket     string                        `json:"secret_ticket"`    // session.start: a hand-off's values for this new Claude Code start (secretenv.go)
		Effort           string                        `json:"effort"`
		Orchestrator     *proto.OrchestratorConfig     `json:"orchestrator"`
		Exec             *proto.ExecTurn               `json:"exec"` // assistant.send / warm: the spec the turn runs (proto.ExecTurn)
		Speed            string                        `json:"speed"`
		ServiceTier      string                        `json:"service_tier"`
		Ultracode        *bool                         `json:"ultracode"`
		TaskAttachments  string                        `json:"task_attachments"`
		TaskInstructions string                        `json:"task_instructions"`
		Goal             string                        `json:"goal"` // session.start: a /goal typed after the first message is in (startgoal.go)
		DismissLost      bool                          `json:"dismiss_lost"`
		TaskInput        bool                          `json:"task_input"`
		TaskExecution    bool                          `json:"task_execution"`
		ResumeOnly       bool                          `json:"resume_only"`
		CompactOrigin    string                        `json:"compact_origin,omitempty"`
		OnlyRunning      bool                          `json:"only_running"` // assistant.compact: refuse not_running rather than start the process
		IsMain           bool                          `json:"is_main"`
		IsLeader         bool                          `json:"is_leader"`
		IncludeReference bool                          `json:"include_reference"`
		ReferenceOnly    bool                          `json:"reference_only"`
		SkipBackground   bool                          `json:"skip_background"`     // assistant.handoff: leave the background rounds out of the recent messages
		MainCompact      int                           `json:"main_compact_window"` // assistant.send, session.send, assistant.warm: the main or a leader conversation's (model_config.go)
		FollowsSetting   bool                          `json:"follows_setting"`
		Interject        bool                          `json:"interject_background"`
		Steer            *bool                         `json:"steer"`  // distinguish explicit Queue from a legacy send
		Public           bool                          `json:"public"` // a public mention turn: no owner live snapshot on this input
		CacheKeepalive   *assistantwire.CacheKeepalive `json:"cache_keepalive"`
		IdleCompaction   *assistantwire.IdleCompaction `json:"idle_compaction"`
		MessageSource    *proto.MessageSource          `json:"message_source"`
		ClientMsgID      string                        `json:"client_msg_id"`
		AtItemID         string                        `json:"at_item_id"` // session.fork: the reply to branch off at
		Side             bool                          `json:"side"`       // session.fork: a side chat with text as its question (fork_side.go)
		Lang             string                        `json:"lang"`       // session.fork with side and assistant.compact: the interface language
		Refresh          bool                          `json:"refresh"`    // launchers.models/list: ask again, not the kept list
		CacheOnly        bool                          `json:"cache_only"` // launchers.list: read the last completed shell discovery without waiting
		Purpose          string                        `json:"purpose"`    // launchers.models/check: assistant runs outside the Agent engine
		RefreshQuota     bool                          `json:"refresh_quota"`
		AssistantTurn    bool                          `json:"assistant_turn"` // launchers.check: shaped as an assistant turn (launchercheck_assistant.go)
		Conversation     string                        `json:"conversation"`   // launchers.check with assistant_turn: the conversation whose profile it runs in
		Configured       bool                          `json:"configured"`     // launchers.models, .probe, .http, .model.check: hub.json names this launcher
		Guest            *guestParams                  `json:"guest"`          // assistant.send: a new guest conversation (assistant_guest.go)
		ModelSource      modelhttp.Source              `json:"model_source"`
		Origin           string                        `json:"origin"`       // assistant.send: the manager-recorded source of this conversation
		OriginKnown      bool                          `json:"origin_known"` // explicit manager decision; false from an older manager
		VisitorBind      string                        `json:"visitor_bind"`
		VisitorRuntime   string                        `json:"visitor_runtime"` // the runtime a visitor's start is for, under the id given
		Visitor          bool                          `json:"visitor"`         // manager-vouched visitor-tree session
		NewSessionID     string                        `json:"new_session_id"`  // assistant.send: start the new conversation under this id
		Raw              json.RawMessage               `json:"-"`

		InboxPermissionMode    string `json:"inbox_permission_mode"`    // manager-only AI-twin choice; absent from an older manager
		DefaultPermissionMode  string `json:"default_permission_mode"`  // manager default, not a conversation choice
		PermissionModeExplicit bool   `json:"permission_mode_explicit"` // generic mode is a deliberate conversation choice

		Runtime         string                   `json:"runtime"` // external admission only; never selects a native runtime
		External        *proto.ExternalExecution `json:"external"`
		ConfiguredAgent string                   `json:"configured_agent"` // strict work-session options: hub.json specifies the harness

		// SuperviseRound: assistant.send of a round of the background supervisor, resumed at the end of its first turn
		// (assistant_round.go); the answer says whether it was (context, why).
		SuperviseRound bool `json:"supervise_round"`
		// Categories / CategoriesUnknown: manager-attested information categories for an existing conversation's
		// process (PERSONA_CATEGORIES, categories_env.go); both absent from an older manager.
		Categories        *[]string `json:"categories"`
		CategoriesUnknown bool      `json:"categories_unknown"`

		// Interactive: assistant.send, session.send and assistant.warm run Claude as interactive Claude Code
		// (assistant_tui.go).
		Interactive       bool      `json:"claude_interactive"`
		RecoverOwnerInput bool      `json:"recover_owner_input"`
		HubInputAt        time.Time `json:"hub_input_at"`
		// TUISubmitConfirm is the manager's tui_submit_confirm value for the interactive bridge.
		TUISubmitConfirm *bool `json:"tui_submit_confirm"`

		// Explicit subagent provenance on session.start (omitted for normal user-started sessions).
		IsSubagent      bool   `json:"is_subagent"`
		ParentSessionID string `json:"parent_session_id"`
		ParentMachineID string `json:"parent_machine_id"`
		SubagentOrigin  string `json:"subagent_origin"`
	}
	var p callParams
	// Ordinary conversations ignore legacy runtime selections and always use the CLI. External selections keep the
	// raw value only to refuse unsupported requests before normalization or process start.
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
	}
	if p.VisitorBind != "" {
		if !p.Visitor || p.Guest != nil || p.ResumeSessionID != "" || !(method == "assistant.send" && p.NewSessionID != "" && p.SessionID == "" ||
			method == "session.start" && p.Host == proto.HostAgy && p.SessionID != "" && p.InPane == "") {
			return nil, nodekit.ErrVisitorMismatch
		}
		ctx = nodekit.WithVisitorBinding(ctx, p.VisitorBind)
	}
	if p.VisitorRuntime != "" {
		if !p.Visitor || p.Guest != nil || p.ResumeSessionID != "" || !(method == "assistant.send" && p.NewSessionID != "" && p.SessionID == "" ||
			method == "session.start" && p.SessionID != "" && p.InPane == "") {
			return nil, nodekit.ErrVisitorMismatch
		}
		ctx = nodekit.WithVisitorRuntime(ctx, p.VisitorRuntime)
	}
	if webBundleSessionReserved(p.SessionID, p.ResumeSessionID, p.NewSessionID) {
		return nil, errWebBundleReviewSession
	}
	fenceSID := p.SessionID
	if fenceSID == "" && devicewire.IsSessionStart(method) {
		fenceSID = p.ResumeSessionID
	}
	if fenceSID != "" {
		fenceSID = n.resolveSessionAlias(method, fenceSID)
	}
	ctx, admitErr := n.admitSession(ctx, fenceSID, params)
	if admitErr != nil {
		return nil, admitErr
	}
	switch method {
	case "session.a2a.send":
		// This path is called by the manager's delivery queue. The separate
		// method prevents older nodes from ignoring the idle-only guard.
		a2aOpt := a2aPriorityOpts{Priority: p.A2APriority, Interrupt: p.A2AInterrupt}
		if err := n.a2aSessionReadyFor(ctx, fenceSID, p.A2AWakeOnSend, true, a2aOpt); err != nil {
			return nil, err
		}
		ctx = context.WithValue(ctx, a2aIdleKey{}, p.A2AWakeOnSend)
		if a2aOpt.urgent() || a2aOpt.Interrupt {
			ctx = withA2APriority(ctx, a2aOpt)
		}
		if err := n.segmentSendRefusal(ctx, params); err != nil {
			return nil, err
		}
		ctx = promptLanguageContext(ctx, params)
		p.ClearContentTaint = false
		method = "session.send"
	case "session.a2a.wake":
		if route, routePresent, routeValid := parseRouteParamStrict(params); routePresent {
			if !routeValid {
				return nil, routeUnavailable(route)
			}
			ctx = withSessionRoute(ctx, route)
		}
		id := n.resolveAlias(p.SessionID)
		cause := n.stopCause(id)
		if cause != proto.StopIdle && cause != proto.StopRestart {
			return nil, refusal("a2a_session_busy", "A2A can resume a session only after an idle stop or restart", nil)
		}
		if webBundleSessionReserved(id) {
			return nil, errWebBundleReviewSession
		}
		// A wake resumes the existing session. Never let start-only options
		// such as a new launcher or permission mode ride along from the wire.
		p = callParams{
			ResumeAutomatic: true, ResumeSessionID: id, Prompt: p.Text,
			ClientMsgID: p.ClientMsgID, MessageSource: p.MessageSource,
			SupervisionInstructions: p.SupervisionInstructions, StyleInstructions: p.StyleInstructions, SessionProfile: p.SessionProfile, SystemPrompt: p.SystemPrompt,
			ModelSource: p.ModelSource, Origin: p.Origin, OriginKnown: p.OriginKnown,
			InboxPermissionMode: p.InboxPermissionMode, DefaultPermissionMode: p.DefaultPermissionMode,
			IsMain: p.IsMain, MainCompact: p.MainCompact, Interactive: p.Interactive,
			ContentTaint: p.ContentTaint,
		}
		method, params = "session.start", nil
	}
	// Before anything else reads the id (a backend session's pin, an alias, a Codex thread, a runtime's session): an
	// extension's resume of a conversation the hub does not list goes on only for one this computer has outside the
	// health space (#10941). A refusal that holds for any id comes first (resumeHostRefusal): an engine that is away
	// may have it, and the owner's resume is told the same, whatever the id.
	if devicewire.IsSessionStart(method) && p.ResumeOutsideHealth && p.ResumeSessionID != "" && !n.resumeOutsideHealth(ctx, p.ResumeSessionID) {
		if err := n.resumeHostRefusal(ctx, p.Host); err != nil {
			return nil, err
		}
		return nil, resumeUnknown()
	}
	sessionSend := method == "session.send" || method == proto.MethodSessionSendUnseen
	if localws.LaunchFrom(ctx) == nil && (sessionSend || method == "session.start" && p.ResumeSessionID != "") {
		id := p.ResumeSessionID
		if sessionSend {
			id = p.SessionID
		}
		b, lock, err := n.localWorkspace().PinBackendSession(ctx, id, p.Cwd, !sessionSend)
		if err != nil {
			return nil, err
		}
		if b != nil {
			defer lock.Close()
			ctx = b.Context(ctx)
			p.Cwd = b.Root()
		}
	}
	hasSelectedSkills := false
	if sessionSend && !n.isAssistantSession(p.SessionID) {
		refs, err := assistantskills.References(p.Text)
		if err != nil {
			return nil, skillSelectionError(err)
		}
		hasSelectedSkills = len(refs) > 0
		ctx = withSkillOwner(ctx, p.SkillOwner)
	}
	if sessionSend {
		// An @-quoted session's address (#13831), before any path below takes the message and records its echo: a Codex
		// waiting for its first message, a runtime's session (Paseo's too), a stopped omp, an agy or Cursor pane, and
		// session.send below. Those that read the text from params read it there.
		if noted := n.withSessionMentions(ctx, p.SessionID, p.Text); noted != p.Text {
			p.Text, params = noted, codexask.WithParam(params, "text", noted)
		}
	}
	clearPreviousID := wireids.SessionID(p.SessionID)
	if isCodexWaitID(p.SessionID) && (strings.HasPrefix(method, "session.") || strings.HasPrefix(method, "terminal.")) {
		// A Codex opened with no first message (codex_waiting.go): the thread it became since the client looked, or
		// what its row answers while it waits.
		if t := n.codexAttachedThread(p.SessionID); t != "" {
			p.SessionID, params = t, codexask.WithSessionID(params, t)
		} else if w := n.codexWaitByID(p.SessionID); w != nil {
			if method == "session.send" {
				if hasSelectedSkills {
					return nil, skillSelectionError(assistantskills.ErrReference)
				}
				return n.sendFirstCodexCall(ctx, w, params, p.Text, p.Images)
			}
			if r, err, handled := n.codexWaitCalls(method, p.SessionID, p.UserInputs); handled {
				return r, err
			}
		}
	}
	if strings.HasPrefix(method, "session.") {
		if id := n.resolveSessionAlias(method, p.SessionID); p.SessionID != "" && id != p.SessionID {
			p.SessionID, params = id, codexask.WithSessionID(params, id)
		}
		if id := n.resolveAlias(p.ResumeSessionID); p.ResumeSessionID != "" && id != p.ResumeSessionID {
			p.ResumeSessionID, params = id, codexask.WithParam(params, "resume_session_id", id)
		}
	}
	if sessionSend || method == "session.start" && p.ResumeSessionID != "" {
		id := p.SessionID
		if method == "session.start" {
			id = p.ResumeSessionID
		}
		if err := n.waitCheckpoint(ctx, id); err != nil {
			return nil, err
		}
	}
	if n.codexBlocked(p.SessionID) && (strings.HasPrefix(method, "session.") || strings.HasPrefix(method, "terminal.") || method == "assistant.send" || method == assistantwire.DeviceAssistantAnswerAgain || method == "assistant.permissions.reset") {
		return nil, refusal("identity_conflict", "会话 ID 与另一来源重复，不能判断操作目标；未读取或发送", nil)
	}
	if n.codexBlocked(p.ResumeSessionID) && devicewire.IsSessionStart(method) {
		return nil, refusal("identity_conflict", "会话 ID 与另一来源重复，不能恢复", nil)
	}
	if method == "assistant.send" || sessionSend {
		clientMsgID := p.ClientMsgID
		if nodeassistant.IsSyntheticSegmentMsgID(clientMsgID) {
			clientMsgID = ""
		}
		source := prompts.ItemSource(proto.Item{Role: "user", Kind: proto.KindText, Text: p.Text, Source: p.MessageSource, ClientMsgID: clientMsgID})
		if source == nil && clientMsgID == "" && !prompts.UserAuthoredContext(p.Text) {
			if injected := prompts.ParseInjected(p.Text); injected != nil && injected.Kind == proto.InjectedTaskNotice {
				source = &proto.MessageSource{Kind: proto.InjectedTaskNotice}
			}
		}
		input := idleCompactionInput{
			At: time.Now(), Policy: p.IdleCompaction, Source: source,
		}
		ctx = context.WithValue(ctx, idleCompactionInputKey{}, input)
		n.noteIdleCompactionInput(p.SessionID, input)
	}
	if method == proto.MethodSessionContextDetail {
		return n.sessionContextDetail(ctx, p.SessionID)
	}
	if method == "session.skills" {
		return n.sessionSkillCatalog(ctx, p.SkillOwner, p.SessionID)
	}
	if devicewire.IsSessionStart(method) && n.externalCodex(p.ResumeSessionID) && !n.codexResumable(withStartHost(ctx, p.Host), p.ResumeSessionID) { // codex_resume.go
		if src, ok := n.codexSource(p.ResumeSessionID); ok && codexAppOrigin(src) {
			if running, _ := n.codexAppRunningNow(src.home); running {
				return nil, refusal("codex_read_only", i18n.T(i18n.From(ctx), "codex-takeover.app_running"), nil)
			}
		}
		return nil, refusal("codex_read_only", "外部 Codex 会话只能接入原 app-server，不能用启动器恢复", nil)
	}
	route, routePresent, routeValid := parseRouteParamStrict(params)
	if routePresent && !routeValid {
		return nil, routeUnavailable(route)
	}
	hasRoute := routePresent && routeValid
	if !hasRoute {
		route, hasRoute = sessionRouteFrom(ctx)
	}
	if method == "session.modes" {
		var pick struct {
			Queue  bool `json:"queue"`
			Cancel bool `json:"cancel_queued_model"`
		}
		if err := json.Unmarshal(params, &pick); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		if pick.Queue || pick.Cancel {
			if pick.Queue && pick.Cancel || p.PermissionMode != "" || p.Launcher != "" ||
				pick.Cancel && (p.Model != "" || p.Effort != "") || !p.Orchestrator.Empty() {
				return nil, i18n.Err("model-queue.separate_request")
			}
			// A runtime queues its own (Antigravity, #38181): the request goes on to it below.
			if _, _, runtime := n.runtimes.belongs(p.SessionID); !runtime {
				if hasRoute && route.Kind != proto.SessionRouteTerminal {
					return nil, routeUnavailable(route)
				}
				if hasRoute {
					ctx = withSessionRoute(ctx, route)
				}
				return n.queuedModelModes(ctx, p.SessionID, p.Model, p.Effort, pick.Cancel)
			}
		}
	}
	// Runtime sessions accept their current launcher and keep their normal mode dispatch. For a terminal session,
	// picking its current launcher drops a pending switch. Picking another launcher records a switch before dispatch.
	if method == "session.modes" && strings.TrimSpace(p.Launcher) != "" {
		var pick struct {
			From string `json:"from"`
		}
		_ = json.Unmarshal(params, &pick)
		if runtime, err := n.checkRuntimeModesLauncher(ctx, p.SessionID, p.Launcher, pick.From, route); err != nil {
			return nil, err
		} else if runtime {
			// The runtime (or its assistant path) applies the mode and effort below.
		} else {
			if err := n.awaitStateLoaded(ctx); err != nil {
				return nil, err
			}
			if p.Visitor || n.isVisitorSession(p.SessionID) {
				return nil, nodekit.ErrVisitorSwitch
			}
			if handled, changed, err := n.launcherModes(ctx, p.SessionID, p.Launcher, pick.From, p.Model, p.PermissionMode, p.Effort); err != nil {
				return nil, err
			} else if handled {
				return map[string]any{"ok": true, "changed": changed}, nil
			} else if changed {
				defer func() {
					if resultErr != nil {
						resultErr = partialModesErr(resultErr)
						return
					}
					if m, ok := result.(map[string]any); ok {
						m["changed"] = true
					}
				}()
			}
		}
	}
	const codexNoTerminal = "这个会话没有终端或启动器控制能力，请在原 app-server 中操作" // i18n-ignore
	dl, err := runtimeextras.ParseDialogAnswer(method, params)
	if err != nil {
		return nil, err
	}
	if dl.CodexPane != "" {
		expected := proto.SessionRouteRef{Kind: proto.SessionRouteTerminal, ID: terminalRouteID(dl.CodexPane)}
		if !dl.AllowsTerminal(route, expected) || !n.confirmCodexPane(ctx, p.SessionID, dl.CodexPane, expected) {
			return nil, refusal("codex_read_only", codexNoTerminal, nil)
		}
		route, hasRoute = expected, true
	}
	if hasRoute {
		if route.Kind == proto.SessionRouteAppServer {
			if terminal := n.codexTerminalControlRoute(method, p.SessionID); terminal.Valid() {
				route = terminal
			} else {
				p.SessionID = n.codexSessionIDForRoute(p.SessionID, route)
			}
		}
		ctx = withSessionRoute(ctx, route)
	}
	if method == nodeproto.MethodSessionClear {
		var clear devicewire.SessionClearParams
		if err := json.Unmarshal(params, &clear); err != nil {
			return nil, err
		}
		result, err := n.clearSession(ctx, p.SessionID, clear.Title)
		if err != nil {
			return nil, err
		}
		result.PreviousSessionID = clearPreviousID
		return result, nil
	}
	// A session a connected runtime lists is the runtime's, also when its thread is in this machine's own Codex inventory
	// (a Codex CLI process the runtime hosts): its calls go on to the runtime below, unless a manager-leased route
	// explicitly selects an app-server or terminal route (#12604).
	forceAppServer := hasRoute && route.Kind == proto.SessionRouteAppServer
	if forceAppServer || (!hasRoute && func() bool { h, _, _ := n.runtimes.belongs(p.SessionID); return h == nil }() && n.externalCodex(p.SessionID)) {
		switch method {
		case "session.keys", "session.screen", "session.screen.before", "terminal.watch", "session.close", "session.rename", "assistant.send":
			return nil, refusal("codex_read_only", codexNoTerminal, nil)
		case "session.queue.edit":
			if !forceAppServer {
				return nil, refusal("codex_read_only", codexNoTerminal, nil)
			}
			var edit struct {
				Keep          []int    `json:"keep"`
				ExpectedQueue []string `json:"expected_queue"`
			}
			if err := json.Unmarshal(params, &edit); err != nil {
				return nil, err
			}
			queue, err := n.editCodexQueue(ctx, p.SessionID, edit.Keep, edit.ExpectedQueue)
			return map[string]any{"queue": queue}, err
		case "session.queue.send_now":
			// #21867 real-UI round 4: the manager leases the app_server route to a default /t pane Codex too
			// (two live routes tie and app_server sorts first), so blacklisting this method here made the Web's
			// Send now a guaranteed 409 even though sendCodexQueuedNow is the app-server reconcile (pinned
			// owner/turn, full-page uniqueness, steer + queue/delete). Dispatch directly under an explicit
			// app_server lease so app-server-only sessions without a pane agent work too; only the un-routed
			// external/read-only Codex stays refused here.
			if !forceAppServer {
				return nil, refusal("codex_read_only", codexNoTerminal, nil)
			}
			if err := n.sendCodexQueuedNow(ctx, p.SessionID); err != nil {
				n.reconcileNothingQueued(nil, "", 0, err)
				return nil, err
			}
			return map[string]any{"sent": true}, nil
		case "session.modes":
			if err := p.Orchestrator.Validate(); err != nil {
				return nil, refusal("invalid_orchestrator_model", err.Error(), nil)
			}
			if !p.Orchestrator.Empty() {
				return nil, refusal("orchestrator_override_unsupported", "Orchestrator Planner/Executor settings are only supported on Antigravity runtime sessions", nil)
			}
			// The owning app-server confirms settings on this thread only.
			if c, t, driven := n.codexEffortThreadCtx(ctx, p.SessionID); driven {
				wait, err := n.setCodexSettings(ctx, p.SessionID, c, t, p.Model, p.PermissionMode, p.Effort)
				if err != nil {
					return nil, err
				}
				if wait {
					answer := n.modesAnswer(p.SessionID, "", "queued")
					answer["queued"] = true
					if p.Effort != "" {
						answer["pending_effort"] = p.Effort
					}
					return answer, nil
				}
				return n.modesAnswer(p.SessionID, p.PermissionMode, ""), nil
			}
			if forceAppServer {
				return nil, routeUnavailable(route)
			}
			if src, found := n.codexSource(p.SessionID); found && codexDesktopChat(src) {
				return ok(n.codexDesktopModes(ctx, p.SessionID, src, p.Model, p.PermissionMode, p.Effort))
			}
			return nil, refusal("codex_read_only", codexNoTerminal, nil)
		case "session.interrupt":
			return ok(n.interruptCodex(ctx, p.SessionID))
		}
	}
	// Before the runtimes: a session another tool owns is refused, not handed on. Neither closes the agent's pane
	// (retire.go, #4754): session.retire is what a hub before #4754 asks, answered as it expects ("closed").
	if method == "session.retire" {
		var a struct {
			CloseTerminal bool            `json:"close_terminal"` // the user's "Archive and close", or close-on-end (#10355)
			AfterExit     bool            `json:"after_exit"`     // also the shell an Agent that quit left (#10355)
			StopCause     proto.StopCause `json:"stop_cause"`
		}
		_ = json.Unmarshal(params, &a)
		done, _, err := n.retire(ctx, p.SessionID, a.CloseTerminal, a.AfterExit, a.StopCause)
		return map[string]any{"closed": done}, err
	}
	if method == "session.retire_guarded" {
		var a struct {
			CloseTerminal     bool            `json:"close_terminal"`
			RuntimeOnly       bool            `json:"runtime_only"`
			StopCause         proto.StopCause `json:"stop_cause"`
			ExpectedRev       int64           `json:"expected_rev"`
			HasExpectedRev    bool            `json:"has_expected_rev"`
			ExpectedUpdatedAt time.Time       `json:"expected_updated_at"`
			ExpectedPane      string          `json:"expected_pane_id"`
		}
		if err := json.Unmarshal(params, &a); err != nil {
			return nil, refusal(notRetirable, "invalid guarded retire parameters: "+err.Error(), nil)
		}
		guard := retireActivityGuard{
			Active:            true,
			RuntimeOnly:       a.RuntimeOnly,
			ExpectedRev:       a.ExpectedRev,
			HasExpectedRev:    a.HasExpectedRev,
			ExpectedUpdatedAt: a.ExpectedUpdatedAt,
			ExpectedPane:      a.ExpectedPane,
		}
		if hasRoute {
			if route.Kind == proto.SessionRouteRuntime {
				h, targetSID, gen, ok := n.runtimeForRouteGen(route)
				if !a.RuntimeOnly || !ok || targetSID != p.SessionID {
					return nil, routeUnavailable(route)
				}
				guard.LeasedRuntime, guard.LeasedGen, guard.HasLease = h, gen, true
			} else if a.RuntimeOnly {
				return nil, routeUnavailable(route)
			}
		}
		done, token, err := n.retire(ctx, p.SessionID, a.CloseTerminal, false, a.StopCause, guard)
		if err != nil {
			return nil, err
		}
		return runtimeextras.MergeRetireGuardResult(done, token), nil
	}
	if method == "session.stop" || method == nodeproto.StopIfIdle {
		var a struct {
			Retire        bool            `json:"retire"`
			CloseTerminal bool            `json:"close_terminal"`
			Cause         proto.StopCause `json:"stop_cause"`
		}
		_ = json.Unmarshal(params, &a)
		cause, err := sessionexec.ResolveStop(a.Cause, a.Retire, a.CloseTerminal, method == nodeproto.StopIfIdle)
		if err != nil {
			return nil, refusal(notRetirable, err.Error(), nil)
		}
		if method == nodeproto.StopIfIdle && a.CloseTerminal {
			stopped, closed, err := n.closeIdleTerminal(ctx, p.SessionID, cause)
			return map[string]any{"stopped": stopped, "closed": closed}, err
		}
		stopped, err := n.stopWithGuard(ctx, p.SessionID, a.Retire, cause, method == nodeproto.StopIfIdle)
		return map[string]any{"stopped": stopped}, err
	}
	if method == "session.restore_model" { // model_restore.go (#2528): closes an idle headless process, sends nothing
		return n.restoreModel(ctx, p.SessionID)
	}
	if method == "session.focus" {
		if focusbox.Available && os.Getenv("PERSONA_FOCUS_LAB_DIR") != "" {
			if v, err := n.privateChat(p.SessionID).Control(params); err == nil {
				return v, nil
			}
		}
		return nil, refusal("codex_read_only", "Private outbox unavailable or changed.", nil)
	}
	if method == "session.speed" {
		return ok(n.setSessionSpeed(ctx, p.SessionID, p.ServiceTier))
	}
	if method == "session.ultracode" {
		return ok(n.setUltracode(ctx, p.SessionID, p.Ultracode, p.DismissLost))
	}
	admission := Admission{method: methodName(method), sessionID: p.SessionID, lease: admissionFrom(ctx)}
	if h := n.methods().sessions[admission.method]; h != nil {
		if err := admission.Check(); err != nil {
			return nil, err
		}
		return h(ctx, admission, params)
	}
	if method == "session.fork" && p.Side { // a side chat (fork_side.go): before a runtime is asked to fork
		if _, _, held := n.agyOpenCall(method, p.SessionID); held { // its native fork would load it in the companion's agy
			return nil, refusal(codeAgyInTerminal, i18n.T(i18n.Default, "rpc-errors.agy_in_terminal"), nil)
		}
		var opts sendOpts
		_ = json.Unmarshal(params, &opts)
		return n.side(ctx, p.SessionID, p.Text, p.Lang, opts.ClientMsgID)
	}
	// A session of a runtime (runtimes.go): the runtime answers every call about it, also for an older session it no
	// longer lists; one whose runtime is away is refused, never resumed in a terminal as a Claude session. An
	// assistant conversation a runtime runs is the assistant's to send to, stop and set modes on (its snapshot and
	// mode go with each message: assistant_runtime.go); the rest (pages, watch, images) is the runtime's.
	if (assistantCall[method] || method == "session.send" || method == proto.MethodSessionSendUnseen ||
		method == "session.modes" || method == "session.fork" || method == "session.rewind" || method == "session.compact" || method == "session.queue.send_now") && p.SessionID != "" {
		if err := n.awaitStateLoaded(ctx); err != nil {
			return nil, err
		}
	}
	if assistantCall[method] && n.runtimeAssistant(p.SessionID) {
		// falls through to the assistant's branches below
	} else if hasRoute && route.Kind == proto.SessionRouteRuntime {
		h, targetSID, gen, ok := n.runtimeForRouteGen(route)
		if !ok {
			return nil, routeUnavailable(route)
		}
		gen, memRev, err := n.validateDesktopOwner(ctx, method, targetSID, h, gen, true)
		if err != nil {
			return nil, err
		}
		if hasSelectedSkills {
			return nil, skillSelectionError(assistantskills.ErrReference)
		}
		if pane, a, held := n.agyOpenCall(method, targetSID); held { // a leased route never drives what a terminal agy has open
			return n.agyHeldCall(ctx, method, targetSID, pane, a, params, paneMessage{Text: p.Text, Images: p.Images, Source: p.MessageSource})
		}
		cleanParams := cleanRuntimeRouteParams(params, targetSID)
		if err := n.switchNowElsewhere(method, targetSID, cleanParams); err != nil {
			return nil, err
		}
		dctx := withRuntimeDispatchCtx(ctx, gen, true)
		if isAgyDesktopSessionID(targetSID) {
			dctx = runtimeextras.WithRuntimeDesktopDispatchCtx(ctx, gen, true, memRev)
		}
		if res, err, handled := n.runtimeHandle(dctx, h, method, cleanParams); handled {
			return res, err
		}
	} else if hasRoute && (route.Kind == proto.SessionRouteAppServer || route.Kind == proto.SessionRouteTerminal) {
		// Manager-leased app_server or terminal route bypasses runtime interception (#12604).
	} else if res, err, handled := n.agySubagentCall(ctx, method, p.SessionID, params); handled {
		return res, err
	} else if pane, a, held := n.agyOpenCall(method, p.SessionID); held {
		return n.agyHeldCall(ctx, method, p.SessionID, pane, a, params, paneMessage{Text: p.Text, Images: p.Images, Source: p.MessageSource})
	} else if a, ok := n.agent(p.SessionID); ok && a.Agent == cursorAgent {
		// A live Cursor pane owns its conversation (cursor-cli-<uuid> or fallback cursor-<pane>) ahead of both the
		// optional cursor-cli companion and the built-in disk history reader, so send/interrupt/approve/terminal work.
		if res, err, handled := n.workAgentCalls(ctx, method, p.SessionID, a, params, paneMessage{Text: p.Text, Images: p.Images, Source: p.MessageSource}); handled {
			return res, err
		}
	} else if method == "session.info" && p.CheckStopped && !hasRoute && validID(p.SessionID) && n.knownSession(p.SessionID) {
		// A retained native launch can outlive its transcript. Never ask arbitrary
		// runtime peers to claim that ID just to inspect its current ownership.
		if h, label, owned := n.runtimes.belongs(p.SessionID); owned && h == nil {
			return nil, n.runtimeAway(ctx, label)
		}
		return n.sessionStopCheck(ctx, p.SessionID)
	} else if h, gen, memRev, err := n.runtimeForGen(ctx, method, p.SessionID); err != nil {
		return nil, err
	} else if h != nil {
		if hasSelectedSkills {
			return nil, skillSelectionError(assistantskills.ErrReference)
		}
		if err := n.switchNowElsewhere(method, p.SessionID, params); err != nil {
			return nil, err // the runtime would take the message without the switch (launcher_switch.go)
		}
		dctx := withRuntimeDispatchCtx(ctx, gen, false)
		if isAgyDesktopSessionID(p.SessionID) {
			dctx = runtimeextras.WithRuntimeDesktopDispatchCtx(ctx, gen, false, memRev)
		}
		if res, err, handled := n.runtimeHandle(dctx, h, method, params); handled {
			return res, err
		}
	} else if n.ompStopped(method, p.SessionID) { // a stopped omp: a notice, and a send resumes it (ompcalls.go)
		if res, err, handled := n.ompOfflineCalls(ctx, method, p.SessionID, params); handled {
			return res, err
		}
	} else if n.cursorStored(method, p.SessionID) { // a Cursor CLI conversation read from disk (cursor_history.go)
		return n.cursorOfflineCalls(ctx, method, p.SessionID, params)
	} else if a, ok := n.agent(p.SessionID); ok && (a.Agent == cursorAgent || a.Agent == agyAgent) {
		// Herdr drives the pane (workagent.go). Messages go through agent.prompt, and Persona sends Esc through
		// herdr to interrupt. Agy reads the verified pane conversation when available. Cursor shows a terminal notice.
		if res, err, handled := n.workAgentCalls(ctx, method, p.SessionID, a, params, paneMessage{Text: p.Text, Images: p.Images, Source: p.MessageSource}); handled {
			return res, err
		}
	} else if r, ok := n.terminalOnly(p.SessionID); ok { // a pi or opencode without its extension, any other agent (opencode.go)
		if hasSelectedSkills {
			return nil, skillSelectionError(assistantskills.ErrReference)
		}
		if err := n.switchNowElsewhere(method, p.SessionID, params); err != nil {
			return nil, err
		}
		if res, err, handled := n.terminalOnlyCalls(ctx, method, p.SessionID, r); handled {
			return res, err
		}
	}
	// A Persona-managed provider whose secrets this computer has not fetched yet: fetched before anything runs it
	// (managed.go; the manager refuses one out of this computer's scope).
	if name := managedUser(method, p.Launcher, p.Name); name != "" {
		if err := n.ensureManaged(ctx, name); err != nil {
			return nil, err
		}
	}
	switch method {
	case "session.attach":
		return ok(n.attachCodex(ctx, p.SessionID))
	case "ping": // the hub checking a tailcat connection is alive (its userspace TCP has no keepalive)
		return map[string]any{}, nil
	case "node.info":
		var q nodeproto.NodeInfoQuery
		if len(params) == 0 || json.Unmarshal(params, &q) == nil {
			n.stopLoss.ObserveManagerSync(slices.Contains(q.ManagerFeatures, nodeproto.StopLossSync))
		}
		if json.Unmarshal(params, &q) == nil {
			// Source evidence is opt-in on the very first handshake. An empty
			// feature list cannot be upgraded by a subsequent info probe.
			n.sourceSend.CompareAndSwap(nil, new(slices.Contains(q.ManagerFeatures, nodeproto.SourcePermissions)))
			resident.ApplyManagerFeatures(q.ManagerFeatures, &n.managerInfoOnce, &n.managerToolVisibility, &n.managerNetTunnel, &n.managerRouteLeases, &n.managerListPatch, &n.managerGoalWait)
			n.resident.ManagerEpochs().NoteHandshake(&n.mgrEpoch, q.ManagerScope, q.ManagerEpoch, rpc.CallerEpoch(ctx))
			n.resident.HandoverHold().ObserveHandshake(ctx, &n.mgrEpoch, n.peer, q.ManagerEpoch, rpc.CallerEpoch(ctx), q.Probation)
			if q.RouteEpochPrefix != "" {
				n.execution().Routes().NotePrefix(q.RouteEpochPrefix)
			}
			n.writeUnread(ctx, q.Replay) // before the answer: the last manager's unread events come first
		}
		return n.info(ctx), nil
	case "herdr.server.start": // the "Start" button beside "herdr is not running" (herdrstart.go)
		return n.startHerdrServer(ctx)
	case "herdr.server.status": // whether it answers now: the hub asks when an app reads the row (herdrstart.go)
		running, known := n.herdrRunning(ctx)
		installing, installErr := n.herdrInstalling() // herdrinstall.go
		return map[string]any{"running": running, "known": known, "installing": installing, "install_error": installErr}, nil
	case "credential.gh_token": // the GitHub connector's token from this machine's gh login (credential.go)
		var c struct {
			Host string `json:"host"`
		}
		_ = json.Unmarshal(params, &c)
		return ghToken(ctx, c.Host)
	case "engine.use": // the engine the user chose for this machine (engine.go)
		// A hub with sets (#2576) sends hosts and default beside the single engine; an older one, the engine alone.
		var e struct {
			Engine  string    `json:"engine"`
			Hosts   *[]string `json:"hosts"`
			Default string    `json:"default"`
		}
		if err := json.Unmarshal(params, &e); err != nil {
			return nil, err
		}
		var err error
		if e.Hosts != nil {
			err = n.useEngineChoice(ctx, proto.EngineChoice{Hosts: *e.Hosts, Default: e.Default})
		} else {
			err = n.useEngine(ctx, e.Engine)
		}
		if err != nil {
			return nil, err
		}
		if n.runtimeHost != nil { // engine bridges the node runs (paseo/orca/cindy/t3code)
			// Drive every engine row of the AdapterKey bridge table from the same
			// engine-enable predicate; adding an engine is a table row, not a call here.
			for _, d := range bridgeDrivers {
				if d.engine == "" {
					continue
				}
				d.enable(n.runtimeHost, n.hostEnabled(d.engine))
			}
		}
		n.configured()
		c := n.engineChoice()
		return map[string]any{"engine": n.engine(), "hosts": c.Hosts, "default": c.Default}, nil
	case "node.configure":
		var c struct {
			// HubFeatures comes from the hub at handoff or when a live module changes. A full handoff without
			// it means an older hub, and other partial configuration updates leave it alone.
			HubFeatures *[]string `json:"hub_features"`
			ClaudeDirs  []string  `json:"claude_dirs"`
			// ClaudeConfigDirs: the configured subset of ClaudeDirs, when the hub names it (claudedirs.go, #17288).
			// nil is an older hub: temporary roots in its mixed list stay conservatively.
			ClaudeConfigDirs *[]string `json:"claude_config_dirs"`
			// ClaudeDirsBlocked: patterns of config directories kept out (claudedirs.go); nil leaves them as they are.
			ClaudeDirsBlocked *[]string `json:"claude_dirs_blocked"`
			// CodexDirsBlocked: patterns of CODEX_HOME directories kept out (codexdirs.go, #24650); nil leaves them as they are.
			CodexDirsBlocked *[]string `json:"codex_dirs_blocked"`
			// AgentDirsBlocked: patterns of working folders whose sessions are kept out (agentdirs.go, #10053); nil
			// leaves them as they are.
			AgentDirsBlocked *[]string `json:"agent_dirs_blocked"`
			// HerdrSessionsBlocked: named herdr sessions kept out of Persona (herdrsessions.go, #14898); nil
			// leaves them as they are.
			HerdrSessionsBlocked *[]string          `json:"herdr_sessions_blocked"`
			Codex                *proto.CodexConfig `json:"codex"`
			MachineID            string             `json:"machine_id"`
			ManagerID            json.RawMessage    `json:"manager_id"`
			// Keep: sessions always listed, however old or crowded out (the assistant's main conversation).
			Keep *[]string `json:"keep_sessions"`
			// Botmux: list botmux's sessions (hub.json machines[].botmux); nil (a call that says nothing of it, an
			// older hub) leaves it as it is (useBotmux).
			Botmux *bool `json:"botmux"`
			// PersonaStartedSessionsOnly is optional in a partial update; a full handoff without it resets to off.
			PersonaStartedSessionsOnly *bool `json:"persona_started_sessions_only"`
			// A live enable carries the provenance that state.load omitted while the filter was off.
			OlderPersonaStarts []string `json:"older_persona_starts"`
			// ClaudeStartDir: the CLAUDE_CONFIG_DIR plain `claude` starts with (hub.json machines[].claude_start_dir);
			// nil (an older hub) leaves it as it is, "" clears it.
			ClaudeStartDir *string `json:"claude_start_dir"`
			// HerdrAutostart: start herdr's server when it is not running (hub.json machines[].herdr_autostart,
			// herdrstart.go); nil (an older hub) leaves it on.
			HerdrAutostart *bool `json:"herdr_autostart"`
			// HerdrAutoinstall: the node's own starts install herdr when there is none (hub.json
			// machines[].herdr_autoinstall, herdrinstall.go); nil (an older hub) leaves it as it is (off).
			HerdrAutoinstall *bool `json:"herdr_autoinstall"`
			// ClaudeGlobalHooks: report-only hooks in the default claude config directory's settings.json
			// (hub.json machines[].claude_global_hooks, globalhooks.go); nil (an older hub) leaves them as they are.
			ClaudeGlobalHooks *bool `json:"claude_global_hooks"`
			// UsageWindows: read the agents' subscription rate-limit windows (hub.json machines[].usage_windows,
			// usagewindows.go, #2432); nil (an older hub) leaves it as it is.
			UsageWindows *bool `json:"usage_windows"`
			// An empty provider list clears the opt-outs. RawMessage distinguishes omission from explicit null.
			UsageWindowsDisabledProviders json.RawMessage `json:"usage_windows_disabled_providers"`
			// AgentFilters: the extensions' filters of sessions left out (agentfilters.go); nil (an older hub, a call
			// that says nothing of them) leaves them as they are.
			AgentFilters *[]proto.AgentFilter `json:"agent_filters"`
			// ClaudeLiveReplies: the Agents' starts load the live replies plugin (Settings › Claude Code, hooksplugin.go,
			// #1309); nil (an older hub) leaves it as it is, on at first.
			ClaudeLiveReplies *bool `json:"claude_live_replies"`
			// LiveReplies: the same switch per engine (#26900, hooksplugin.go setAgyLiveReplies): "claude" as above,
			// "agy" for Antigravity's ACP stream and landed-step activity. An engine the hub does not name is left as
			// it is; nil (an older hub) leaves every one as it is.
			LiveReplies *map[string]bool `json:"live_replies"`
			// OpGuard: the sessions Persona starts get the 1Password CLI guard (Settings › Machines, secgate/op_guard.go,
			// #25340); nil (an older hub) leaves the owner's last choice as it is, on at first.
			OpGuard *bool `json:"op_guard"`
			// ExtraPath: directories at the front of the node's PATH (hub.json machines[].extra_path, toolpath.go);
			// nil (an older hub, a call that says nothing of it) leaves PATH as it is, [] takes them out.
			ExtraPath *[]string `json:"extra_path"`
			// PrivateNetwork: the hub is in office network mode (hub.json security.private_network_only), so this node's
			// tailcat endpoint stops (netdiag.StopTailcat); nil or false (an older hub) leaves it as it is.
			PrivateNetwork *bool `json:"private_network"`
			// AgyIdleCompaction: proactive idle auto-compaction policy for Antigravity sessions (agy_idle_compact.go);
			// nil leaves the current policy (or defaults) unchanged.
			AgyIdleCompaction *assistantwire.AgyIdleCompaction `json:"agy_idle_compaction"`
			// PendingInteractionSessions: session IDs on this machine currently holding pending hub interaction cards
			// (ask_user / approval), so idle auto-compaction does not compact sessions waiting on the user.
			PendingInteractionSessions *[]string `json:"pending_interaction_sessions"`
			// WorktreeBuildCache opts into reusing warm Cargo target/ build caches across Git worktrees (#26264);
			// nil leaves the current setting unchanged.
			WorktreeBuildCache *bool `json:"worktree_build_cache"`
			// BotmuxOwnerUnionID: the BotMux Owner Union ID of Settings › Agents (modules/engines-extra/botmuxhost/owner.go), "" for none;
			// nil (an older hub, a call that says nothing of it) leaves it as it is.
			BotmuxOwnerUnionID *string `json:"botmux_owner_union_id"`
			// ManagerFeatures: what the manager itself takes from the node (assistantwire.ManagerFeatureOwnerLines),
			// in a full configuration or a partial one of its own (nodeproto.OwnerLines). Another partial update omits
			// it; a full configuration without it is a manager that takes nothing.
			ManagerFeatures *[]string `json:"manager_features"`
			// CursorHistory: list this computer's Cursor CLI conversations read-only (cursor_history.go), sent by the
			// manager while Cursor is switched on for it under Settings › discovered tools. nil leaves it as it is,
			// except that a full configuration without it (an older manager) turns it off.
			CursorHistory *bool `json:"cursor_history"`
			// CursorACP: master switch for starting new Cursor sessions through `cursor-agent acp` instead of a
			// terminal pane (cursoracp_route.go). Defaults to true when omitted.
			CursorACP *bool `json:"cursor_acp"`
			// CursorDefaultPermissionMode: default permission mode for new Cursor sessions when no explicit
			// permission_mode is passed (cursoracp_route.go, cursoracp_bridge.go). Defaults to bypassPermissions.
			CursorDefaultPermissionMode *string `json:"cursor_default_permission_mode"`
			// LegacyCursorAssistant: ignored compatibility field so partial {"cursor_assistant": bool}
			// updates from older hubs do not wipe claude_dirs.
			LegacyCursorAssistant json.RawMessage `json:"cursor_assistant"`
		}
		if err := json.Unmarshal(params, &c); err != nil {
			return nil, err
		}
		disabledProviders, providersPresent, err := usagequota.DecodeDisabledProviders(c.UsageWindowsDisabledProviders)
		if err != nil {
			return nil, err
		}
		usageConfigWithoutValues := usagequota.UsageConfigReadyWithoutValues(c.UsageWindows != nil, disabledProviders != nil, c.MachineID != "", providersPresent)
		var managerID *string
		if len(c.ManagerID) > 0 {
			if err := json.Unmarshal(c.ManagerID, &managerID); err != nil {
				return nil, err
			}
			if managerID == nil {
				managerID = new(string)
			} else if *managerID == "" {
				*managerID = assistantwire.AssistantID
			}
		}
		if managerID != nil {
			n.assistantManagerID.Store(managerID)
			n.confirmWriteBoundarySeed(*managerID) // a recorded boundary of another manager is not gone by
			n.recordHeldWriteBoundary()
		}
		if c.PrivateNetwork != nil && *c.PrivateNetwork {
			netdiag.StopTailcat()
		}
		if c.ExtraPath != nil { // before herdr_autostart: a herdr server the node starts next has them too
			n.setExtraPath(*c.ExtraPath)
		}
		if c.HubFeatures != nil { // the modules the hub's manager switched off (modules.go); a partial update says nothing of them
			n.applyHubModules(*c.HubFeatures) // Tern/Rex hosts follow the engines-extra switch at once (engine.go)
		}
		if c.HubFeatures != nil || c.MachineID != "" {
			n.applyHubCapabilities(c.HubFeatures)
		}
		if c.ManagerFeatures != nil || c.MachineID != "" {
			n.managerOwnerLines.Store(c.ManagerFeatures != nil && slices.Contains(*c.ManagerFeatures, assistantwire.ManagerFeatureOwnerLines))
		}
		if c.CursorHistory != nil {
			n.setCursorHistory(*c.CursorHistory)
		} else if c.MachineID != "" {
			n.setCursorHistory(false) // the manager's own call follows a new connection's configuration
		}
		if c.CursorACP != nil {
			n.setCursorACP(*c.CursorACP)
		}
		if c.CursorDefaultPermissionMode != nil {
			n.setCursorDefaultPermissionMode(*c.CursorDefaultPermissionMode)
		}
		if c.ClaudeDirsBlocked != nil {
			n.setBlockedClaudeDirs(*c.ClaudeDirsBlocked)
		}
		if c.ClaudeDirs != nil || ((c.HubFeatures == nil || c.MachineID != "") &&
			c.Keep == nil && c.AgyIdleCompaction == nil && c.PendingInteractionSessions == nil &&
			c.BotmuxOwnerUnionID == nil && c.ManagerFeatures == nil && c.CodexDirsBlocked == nil && !providersPresent &&
			c.CursorHistory == nil && c.CursorACP == nil && c.CursorDefaultPermissionMode == nil && len(c.LegacyCursorAssistant) == 0) { // partial updates leave the directories
			n.setKnownClaudeDirsWithExplicit(c.ClaudeDirs, c.ClaudeConfigDirs)
		}
		if c.CodexDirsBlocked != nil {
			n.setBlockedCodexDirs(*c.CodexDirsBlocked)
		}
		if c.Codex != nil {
			n.configureCodex(*c.Codex)
			n.codexHanded()
		}
		if c.MachineID != "" {
			n.mu.Lock()
			if n.machineID != c.MachineID {
				n.termOutput.RevokeAll()
				n.machineID = c.MachineID
			}
			n.mu.Unlock()
			transcript.LocalMachine.Store(c.MachineID)
		}
		if c.Keep != nil {
			if n.setKept(*c.Keep) && c.MachineID == "" {
				n.notifySessionsSoon()
			}
		}
		if c.Botmux != nil {
			n.useBotmux(*c.Botmux, false)
		}
		if c.BotmuxOwnerUnionID != nil {
			n.setBotmuxOwner(*c.BotmuxOwnerUnionID)
		}
		if c.ClaudeStartDir != nil {
			d := strings.TrimSpace(*c.ClaudeStartDir)
			if n.sessionScope != nil {
				d = n.sessionScope.claude
			}
			n.claudeStartDir.Store(&d)
		}
		if c.HerdrAutostart != nil {
			n.setHerdrAutostart(*c.HerdrAutostart)
		}
		if c.HerdrAutoinstall != nil {
			n.setHerdrAutoinstall(*c.HerdrAutoinstall)
		}
		if c.ClaudeGlobalHooks != nil {
			n.applyGlobalHooks(*c.ClaudeGlobalHooks)
		}
		if c.UsageWindows != nil && !*c.UsageWindows { // stop collection before changing provider opt-outs
			n.setUsageWindows(false)
		}
		if disabledProviders != nil {
			n.setUsageWindowsDisabledProviders(disabledProviders)
		} else if usageConfigWithoutValues {
			n.usageWin.mu.Lock()
			n.usageWin.awaitingConfig = false
			n.usageWin.mu.Unlock()
		}
		if c.UsageWindows != nil && *c.UsageWindows {
			n.setUsageWindows(true)
		}
		if c.AgentFilters != nil {
			n.setAgentFilters(*c.AgentFilters)
		}
		if c.AgentDirsBlocked != nil {
			n.setBlockedAgentDirs(*c.AgentDirsBlocked)
		}
		if c.HerdrSessionsBlocked != nil {
			n.setBlockedHerdrSessions(*c.HerdrSessionsBlocked)
		}
		if c.ClaudeLiveReplies != nil {
			n.setLiveReplies(*c.ClaudeLiveReplies)
		}
		if c.LiveReplies != nil {
			for engine, on := range *c.LiveReplies {
				switch engine {
				case "claude":
					n.setLiveReplies(on) // the map's word wins over the old field when both are sent
				case "agy":
					n.setAgyLiveReplies(on)
				}
			}
		}
		if c.OpGuard != nil {
			n.setOpGuard(*c.OpGuard)
		}
		if c.AgyIdleCompaction != nil {
			n.setAgyIdleCompaction(*c.AgyIdleCompaction)
		}
		if c.PendingInteractionSessions != nil {
			n.setPendingInteractionSessions(*c.PendingInteractionSessions)
		}
		if c.WorktreeBuildCache != nil {
			n.workspaceState.EnableBuildCache(*c.WorktreeBuildCache)
			if !*c.WorktreeBuildCache {
				go n.localWorkspace().SweepWorktreeCaches(context.Background(), time.Now())
			}
		}
		if c.PersonaStartedSessionsOnly != nil || c.MachineID != "" {
			on := c.PersonaStartedSessionsOnly != nil && *c.PersonaStartedSessionsOnly
			if len(c.OlderPersonaStarts) > 0 {
				n.state.rememberOlderStarts(c.OlderPersonaStarts)
				forgetOfflineScan()
			}
			if before := n.personaStartedSessionsOnly.Swap(on); c.MachineID == "" && before != on {
				n.notifySessionsSoon()
			}
		}
		if c.MachineID != "" {
			n.sessionConfigReceived()
			n.mu.Lock()
			if n.assistantConfigReady != nil {
				select {
				case <-n.assistantConfigReady:
				default:
					close(n.assistantConfigReady)
				}
			}
			n.mu.Unlock()
		}
		return map[string]any{"claude_dirs": n.claudeConfigDirs()}, nil
	case "usage.windows": // subscription rate-limit windows collected on this computer (usagewindows.go, #2432)
		return n.usageSnapshot(), nil
	case "launchers.list":
		if p.Source == proto.ExternalLauncherSource {
			return n.externalLauncherList(ctx, p.Refresh)
		}
		if p.Host != "" {
			// What a start in that host can run (the manager's New Agent and its starts, #8140): where it is an engine
			// runtime that runs only its own launchers, its providers and what starts elsewhere whatever the host.
			if h := n.exclusiveRuntime(withStartHost(ctx, p.Host)); h != nil {
				ls := n.withAgyProfileLaunchers(n.engineHostLaunchers(h))
				if withDesktop, added := n.withDesktopLauncher(ls); added {
					ls = withDesktop
				}
				if withApp, added := n.withCodexAppLauncher(ls); added {
					ls = withApp
				}
				return map[string]any{"launchers": typedLaunchers(ls, n.driverRegistry), "host": p.Host, "host_runtime": true}, nil
			}
		}
		forced := p.Refresh
		cacheOnly := p.CacheOnly && !forced && p.Host == "" && p.Source == ""
		var ls []proto.Launcher
		var err error
		launcherCache.Lock()
		// An edited startup file clears at like an invalidation: that list is wrong, not just old.
		if !forced && (cacheOnly || launcherListFreshLocked(time.Now()) || !launcherCache.at.IsZero()) {
			ls = launcherCache.list
		}
		launcherCache.Unlock()
		if ls == nil && !cacheOnly { // only a refresh, or no usable list yet, waits for the login shell
			ls, err = n.shellLaunchers(ctx, forced)
		} else if !cacheOnly { // an expired list is answered at once and read again in the background
			ls, _ = n.cachedLaunchersWithSettings()
		}
		ls = n.withAgyProfileLaunchers(ls)
		if !forced && slices.ContainsFunc(ls, func(l proto.Launcher) bool { return l.Source == agyProfileSource }) {
			err = nil
		}
		bl := n.runtimes.launchers()
		if len(bl) > 0 {
			// Explicit shell launchers keep their names; a discovered CLI fallback yields to its connected runtime.
			// Ordinary pickers keep independently usable overlays when shell discovery fails. Forced recovery reads
			// retain the error: a partial catalog is not fresh evidence that an alias disappeared.
			ls = n.withRuntimeQuotaScopes(n.runtimes.withShell(bl, ls))
			if !forced {
				err = nil
			}
		}
		if !cacheOnly { // Desktop executable discovery can run through the login shell.
			if withDesktop, added := n.withDesktopLauncher(ls); added { // Claude's desktop app (claudedesktop_new.go)
				ls = withDesktop
				if !forced {
					err = nil
				}
			}
			if withApp, added := n.withCodexAppLauncher(ls); added { // the Codex App (codexapp_new.go)
				ls = withApp
				if !forced {
					err = nil
				}
			}
		}
		shell, rcFile := launcherShell()
		out := map[string]any{"launchers": typedLaunchers(launcherQuotaScopes(cursor.WithAssistantCap(n.withManagedCodexReadonly(ls), n.cursorAssistantCapable())), n.driverRegistry), "shell": shell, "rc_file": rcFile}
		if p.Host != "" {
			out["host"] = p.Host // answered for that host: a terminal's (or an engine away), whose launchers these are
		}
		return out, err
	case "launchers.managed", "launchers.catalog": // the providers added in Persona (managed.go): all with their secrets, or this computer's scope
		var c struct {
			Launchers []proto.ManagedLauncher `json:"launchers"`
		}
		if err := json.Unmarshal(params, &c); err != nil {
			return nil, err
		}
		if method == "launchers.catalog" {
			n.setCatalog(c.Launchers)
		} else {
			n.setManaged(c.Launchers)
		}
		return map[string]any{"ok": true}, nil
	case "launchers.own_service": // whether a harness has a usable service of its own here (ownservice.go)
		var a struct {
			Agent string `json:"agent"`
		}
		_ = json.Unmarshal(params, &a)
		return n.ownService(ctx, a.Agent), nil
	case "launchers.model.check":
		if err := n.runnableLauncher(ctx, p.Name, p.Configured); err != nil {
			return nil, err
		}
		probeCtx := withLauncherPurpose(withStartHost(ctx, p.Host), p.Purpose)
		roles := p.Orchestrator.Normalized()
		out := map[string]any{"agent": ""}
		if p.Model != "" || roles == nil {
			agent, err := n.launcherModelCheck(probeCtx, p.Name, p.Model)
			if err != nil {
				return nil, err
			}
			out["agent"] = agent
		}
		if roles != nil {
			checked, err := n.launcherOrchestratorCheck(probeCtx, p.Name, p.Model, p.SessionID, roles)
			if err != nil {
				return nil, err
			}
			out["orchestrator_checked"] = checked
		}
		return out, nil
	case "launchers.zshrc": // the hub importing this machine's claude aliases as providers (zshrc.go)
		return n.zshrcLaunchers()
	case "launchers.show":
		def, err := n.launcherDefinition(ctx, p.Name)
		return map[string]any{"definition": def}, err
	case "launchers.check": // what a start in that host (the default host when none) would run (#8140)
		return n.launcherCheckWith(withLauncherPurpose(withStartHost(ctx, p.Host), p.Purpose), p.Name, launcherCheckOpts{model: p.Model,
			refreshQuota: p.RefreshQuota, assistantTurn: p.AssistantTurn, effort: p.Effort, conversation: p.Conversation, configDir: p.ConfigDir}), nil
	case "claude.auth_status": // whether Claude Code is signed in as the launcher runs it, no model request (claudeauth.go)
		return n.claudeAuthStatusWith(ctx, p.Name, claudeAuthOpts{purpose: p.Purpose, conversation: p.Conversation, configDir: p.ConfigDir})
	case "launchers.repair": // the hub's launcher health (docs/server/launcher-health.md)
		if err := n.runnableLauncher(ctx, p.Name, false); err != nil {
			return nil, err
		}
		return n.launcherRepair(ctx, p.Name, p.Action)
	case "launchers.probe":
		if err := n.runnableLauncher(ctx, p.Name, p.Configured); err != nil {
			return nil, err
		}
		d, _ := n.launcherProbeCached(ctx, p.Name)
		return map[string]any{"detail": d}, nil
	case "launchers.models":
		if proto.IsExternalLauncher(p.Name) {
			return n.externalLauncherModels(ctx, p.Name, p.Refresh)
		}
		if !p.Configured && p.AgentType == "" && !n.knownLauncher(ctx, p.Name) { // either: the hub vouches, from hub.json
			return nil, fmt.Errorf("unknown launcher %q", p.Name)
		}
		modelCtx := withLauncherPurpose(withStartHost(ctx, p.Host), p.Purpose) // in that host (#8140)
		res, err := n.launcherModels(modelCtx, p.Name, p.AgentType, p.Refresh)
		if err == nil && res.Agent == "codex" && n.terminalStartSpeedSupported(modelCtx, p.Name) {
			_, res.SupportsStartServiceTier = n.codexLauncher(modelCtx, p.Name)
		}
		return res, err
	case "launchers.http":
		if err := n.runnableLauncher(ctx, p.Name, p.Configured); err != nil {
			return nil, err
		}
		return n.launcherHTTP(ctx, p.Name, p.HTTP)
	case "dirs.list":
		return n.dirs(p.Path)
	case "workspaces.list":
		n.configured()
		n.useBotmux(true, true)
		return n.listWorkspaces(ctx)
	case "workspace.resolve":
		var a struct {
			Terminal bool `json:"terminal"` // cwd as a terminal here opens it (workspaces.go)
		}
		_ = json.Unmarshal(params, &a)
		return n.resolveWorkspace(p.Path, a.Terminal)
	case "workspace.create":
		return n.createWorkspaceProjectWithBindings(ctx, p.Path, p.Name, p.DesktopApp, p.IdempotencyKey, p.CreateDirectory, p.BoundDirectories)
	case "sessions.list":
		var handoff struct {
			UpdateHandoff *bool `json:"update_handoff"`
		}
		_ = json.Unmarshal(params, &handoff)
		if handoff.UpdateHandoff != nil {
			n.reload.SetHeadlessPaused(*handoff.UpdateHandoff)
		}
		n.sessionConfigReceived() // an older manager can list without sending node.configure
		n.configured()            // a hub that lists without engine.use keeps herdr (engine.go)
		n.useBotmux(true, true)   // and one that lists without saying botmux keeps it, as before (hostbotmux_bridge.go)
		n.sent.Answering(ctx)     // the manager may take this list as its own: the next push goes whatever it is
		if n.personaStartedSessionsOnly.Load() {
			if err := n.state.loaded(ctx); err != nil {
				return nil, err
			}
		}
		list, incomplete := n.sessionListWithCompleteness(ctx, true)
		visible, filterCounts := n.visibleSessionsWithCounts(list)
		n.rememberSessionProbeList(visible, incomplete)
		// The node no longer refuses an update while conversations are busy — every session is held by a
		// detached session host and handed over at the exit. The legacy Hub deployment path still decodes
		// update_busy from older nodes; the current session_host_v1 flow does not read it.
		// An explicitly empty list is a successful read. Missing or null
		// inventories cannot authorize a planned restart.
		if visible == nil {
			visible = []proto.Session{}
		}
		reply := map[string]any{"sessions": visible, "persona_filter": filterCounts}
		if incomplete {
			reply["incomplete"] = true
			// Clear lastList so a subsequent complete publish is not suppressed as equal to an earlier pre-reply complete list.
			n.mu.Lock()
			n.lastList = ""
			n.mu.Unlock()
		}
		return reply, nil
	case "session.start.options":
		return n.workSessionOptions(ctx, p.Name, p.ConfiguredAgent, p.Host, p.Configured, true)
	case "session.start", devicewire.MethodStartWorkSession:
		startKey := proto.StartIdempotencyKey(p.IdempotencyKey)
		if startKey == "" && p.OpID != "" && p.ResumeSessionID == "" && p.InPane == "" {
			key := proto.StartIdempotencyKey(p.OpID)
			if _, err := key.IssuedAt(); err == nil {
				startKey = key // same reservation even through an older manager
			}
		}
		if startKey != "" {
			if p.ResumeSessionID != "" || p.InPane != "" {
				return nil, refusal("invalid_params", "idempotency_key requires a new Agent", nil)
			}
			replay, finish, err := n.switches().starts.Begin(ctx, n.dir, startKey)
			if err != nil {
				return nil, err
			}
			if finish == nil {
				return replay, nil
			}
			defer startreceipt.Finish(finish, &result, &resultErr, n.logf)
		}
		var modelAliases *proto.ModelAliases
		if err := p.ModelAliases.Validate(); err != nil {
			return nil, err
		}
		if err := p.Orchestrator.Validate(); err != nil {
			return nil, refusal("invalid_orchestrator_model", err.Error(), nil)
		}
		p.Orchestrator = p.Orchestrator.Normalized()
		if dec, blocked := n.stopLoss.CheckStart(cmp.Or(p.TodoCreationID, p.TaskID, p.CreationID), cmp.Or(p.SessionID, p.ResumeSessionID), p.Launcher, p.Model, n.lookupStopLossSession); blocked {
			return nil, refusal(proto.CodeStopLossBlocked, dec.Reason(), nil)
		}
		if p.Orchestrator != nil && p.ResumeSessionID != "" {
			return nil, refusal("orchestrator_override_unsupported", "orchestrator settings require a new Antigravity session", nil)
		}
		if (p.IsSubagent || p.ParentSessionID != "" || p.ParentMachineID != "" || p.SubagentOrigin != "") && p.ResumeSessionID != "" {
			return nil, refusal("subagent_resume_unsupported", "subagent provenance requires a new session", nil)
		}
		subagentStart := p.IsSubagent || p.ParentSessionID != "" || p.ParentMachineID != "" || p.SubagentOrigin != ""
		if len(p.ModelAliases) != 0 {
			_, onRuntime := engineRuntimes[cmp.Or(p.Host, n.defaultKind())]
			runtime, _ := n.startRuntimeIn(withStartHost(ctx, p.Host), p.Launcher)
			if p.ResumeSessionID != "" || onRuntime || runtime != nil || isDesktopLauncher(p.Launcher) ||
				isCodexAppLauncher(p.Launcher) || n.startAgentType(p.Launcher, p.AgentType) != "claude" {
				return nil, refusal("model_aliases_unsupported", "model_aliases require a new Claude Code terminal session", nil)
			}
			modelAliases = &p.ModelAliases
		}
		if p.ResumeSessionID == "" && p.OpID != "" {
			existing, finishOp, err := n.beginStartOp(ctx, p.OpID)
			if err != nil {
				return nil, err
			}
			if existing != nil {
				return n.creationResultWithTodo(existing, nil, "", p.CreationID, p.Incarnation, p.TodoCreationID)
			}
			defer func() {
				var sess *proto.Session
				if resultErr == nil {
					if out, ok := result.(map[string]any); ok {
						sess, _ = out["session"].(*proto.Session)
					}
				}
				finishOp(sess)
			}()
		}
		if p.ResumeSessionID == "" && (p.ExclusiveWorkspace || localws.LaunchFrom(ctx) != nil) && strings.TrimSpace(p.Cwd) != "" {
			releaseWS, ok := n.beginWorkspaceStart(p.Cwd)
			if !ok {
				return nil, refusal(proto.CodeWorkspaceStartInFlight, "Another task session is already starting in this workspace.", map[string]any{"retryable": true})
			}
			defer releaseWS()
			if p.ExclusiveWorkspace {
				if existing, active := n.liveSessionInWorkspace(p.Cwd); active {
					return nil, refusal(proto.CodeWorkspaceSessionActive, "A live session is already running in this workspace.", map[string]any{"session_id": existing.SessionID})
				}
			}
		}
		if p.BoundaryConstraints != nil {
			normBC, err := p.BoundaryConstraints.Normalize()
			if err != nil {
				return nil, refusal("invalid_params", err.Error(), nil)
			}
			if normBC.Active() {
				n.applySessionBoundaryConstraints(cmp.Or(p.SessionID, p.ResumeSessionID), normBC)
				defer func() {
					if sess := nodekit.StartResultSession(result, resultErr); sess != nil {
						n.applySessionBoundaryConstraints(sess.SessionID, normBC)
					}
				}()
			}
		}
		if p.ContentTaint.Active() || p.ClearContentTaint {
			ct, clr := p.ContentTaint.Clone(), p.ClearContentTaint && nodekit.ClearContentTaintExact(params)
			if pre := cmp.Or(p.SessionID, p.ResumeSessionID); pre != "" {
				n.applySessionContentTaint(pre, ct, clr)
			}
			defer func() {
				if sess := nodekit.StartResultSession(result, resultErr); sess != nil {
					n.applySessionContentTaint(sess.SessionID, ct, clr)
				}
			}()
		}
		if subagentStart {
			parentSID, parentMID := strings.TrimSpace(p.ParentSessionID), strings.TrimSpace(p.ParentMachineID)
			origin := cmp.Or(strings.TrimSpace(p.SubagentOrigin), proto.SubagentOriginDispatch)
			defer func() {
				if sess := nodekit.StartResultSession(result, resultErr); sess != nil {
					n.recordStartSubagent(sess, parentSID, parentMID, origin)
				}
			}()
		}
		if err := n.guardAgentDirectory(ctx, p.Cwd); err != nil {
			return nil, err
		}
		// A full disk, or processes or open files at their limit, would break the start: say so (machine_health.go).
		if err := n.startHealthRefusal(ctx, p.Cwd); err != nil {
			return nil, err
		}
		// A launcher may append rules to the first message. Machine rules alone must never start a turn.
		hasInput := strings.TrimSpace(p.Prompt) != "" || strings.TrimSpace(p.TaskInstructions) != "" ||
			strings.TrimSpace(p.TaskAttachments) != "" || len(p.Images) > 0
		if p.ResumeSessionID == "" && hasInput && !p.Visitor && !n.isVisitorSession(p.SessionID) {
			p.TaskInstructions = n.agentStartRules(p.TaskInstructions)
		}
		speed, err := n.prepareSessionStartSpeed(ctx, p.Speed, p.Launcher, p.AgentType, p.Host, p.ResumeSessionID)
		if err != nil {
			return nil, err
		}
		p.Speed = speed
		if err := n.checkStartServiceTier(withStartHost(ctx, p.Host), p.ServiceTier, p.Speed, p.Launcher, p.AgentType, p.ResumeSessionID); err != nil {
			return nil, err
		}
		var rp runtimeStartParams
		var runtimeImages []proto.Image
		if method == "session.start" && len(p.Images) > 0 &&
			(p.ResumeSessionID == "" || p.AgentType != ompAgent && launcherAgentType(p.Launcher) != ompAgent) {
			startCtx := withStartHost(ctx, p.Host)
			runtime, _ := n.startRuntimeIn(startCtx, p.Launcher)
			if (p.ResumeSessionID == "" && runtime != nil && (runtime.id() == agyAgent || runtime.id() == agyDesktopRuntimeID) && !n.usesAgyPane(startCtx, p.Launcher, p.AgentType)) ||
				n.willRouteCursorACPStart(ctx, p.Host, p.InPane, p.ResumeSessionID, p.Launcher, p.AgentType) {
				runtimeImages = p.Images
			} else {
				paths, err := n.saveImages(p.Images)
				if err != nil {
					return nil, err
				}
				// Terminal starts use the same attachment block as session.send.
				p.Prompt = strings.TrimSpace(strings.TrimSpace(p.Prompt) + "\n\n<attached_images>\n" + strings.Join(paths, "\n") + "\n</attached_images>")
			}
		}
		ctx, taskSpace := withTaskSpace(ctx, p.TaskID, p.WorkspaceID, p.WorkspaceLabel)
		if p.ReopenWorktreeWorkspace && taskSpace == nil {
			ctx = context.WithValue(ctx, reopenWorktreeWorkspaceKey{}, true)
		}
		// Capture the resume boundary before launching, so an identical historical input cannot match.
		var echo *echoRecord
		if p.ClientMsgID != "" {
			after := echoAfter{in: echoInTranscript}
			if p.ResumeSessionID != "" {
				after = n.echoBase(p.ResumeSessionID)
			}
			echo = &echoRecord{ClientMsgID: p.ClientMsgID, Source: p.MessageSource, Images: len(p.Images), SentAt: time.Now(), AfterSeq: after.seq, In: after.in}
			defer func() {
				out, _ := result.(map[string]any)
				session, _ := out["session"].(*proto.Session)
				if resultErr == nil && echo != nil && session != nil {
					echo.recordStart(n, session.SessionID, rp.Prompt)
				}
			}()
		}
		if p.ResumeSessionID != "" {
			defer n.execution().Recovery().Take(p.ResumeSessionID)()
			ctx = withOmpResumeSend(ctx, p.Images, p.ClientMsgID) // what a resumed omp is sent with the prompt (ompresume.go)
		}
		if p.ResumeAutomatic {
			if err := n.supervisorResumeAllowed(p.ResumeSessionID, p.PermissionMode, p.Launcher); err != nil {
				return nil, err
			}
		}
		if n.effectiveStopCause(p.ResumeSessionID).AllowsSupervisorResume() {
			// Consume the old stop before starting: a failed/interrupted resume is not another confirmed idle stop.
			if err := n.saveStopCause(ctx, p.ResumeSessionID, proto.StopUnknown); err != nil {
				return nil, err
			}
		}
		if p.ResumeSessionID != "" {
			// The owner's resume too: an uncertain start of either holds off the assistant's next one (resumeSettle).
			id, done := p.ResumeSessionID, n.uncertainResumes.begin(p.ResumeSessionID, time.Now())
			automatic := p.ResumeAutomatic
			defer func() {
				done(resultErr)
				if automatic {
					// The assistant's own resume that does not bring the Agent up leaves it stopped by that step, not by
					// the user: resume_failed, which the assistant may try again, never unknown (#11441).
					n.noteResumeFailed(id, resultErr)
				}
			}()
		}
		if p.ResumeSessionID != "" && p.Host == "" {
			resumeCtx, err := n.forkTerminal(n.withResumeHost(ctx, p.ResumeSessionID), p.ResumeSessionID)
			if err != nil {
				return nil, err
			}
			p.Host = n.startKind(resumeCtx)
		}
		var work workStartOptions
		if method == devicewire.MethodStartWorkSession {
			if p.ResumeSessionID != "" {
				return nil, workStartRefused("work_target_required", "A work session must be new.")
			}
			cwd, _, err := n.checkStart(p.Cwd, p.Launcher, "", p.PermissionMode, p.Effort, p.AgentType)
			if err != nil {
				return nil, workStartRefused("work_project_unavailable", "The project folder or start options are no longer valid.")
			}
			p.Cwd = cwd
			opts, err := n.workSessionOptions(ctx, p.Launcher, p.ConfiguredAgent, p.Host, p.Configured, p.Model != "")
			if err != nil {
				return nil, err
			}
			if err := opts.validate(p.AgentType, p.Model, p.Prompt, p.Async); err != nil {
				return nil, err
			}
			work, p.Host = opts, opts.host
		}
		if (p.CreationID != "" || p.TodoCreationID != "") && p.ResumeSessionID == "" && p.SessionID != "" {
			if _, exists := n.state.get(p.SessionID); exists {
				return nil, errors.New("creation identifier requires a new session")
			}
			if n.transcriptPath(p.SessionID) != "" {
				return nil, errors.New("creation identifier cannot adopt existing history")
			}
		}
		if !wantsUltracode(p.Ultracode) {
			p.Ultracode = nil // off is what a new process is anyway: as if left out (no checks, no command)
		}
		if p.Ultracode != nil {
			kind := p.AgentType
			if kind == "" {
				kind = launcherAgentType(p.Launcher)
			}
			if kind == ompAgent {
				return nil, ompOptionsRefusal(ctx)
			}
			if _, runtime := engineRuntimes[cmp.Or(p.Host, n.defaultKind())]; runtime { // the start's host is a runtime (Paseo)
				kind = "runtime"
			}
			if h, _ := n.startRuntimeIn(withStartHost(ctx, p.Host), p.Launcher); h != nil { // what runtimeStart below would start it in
				kind = "runtime"
			}
			if err := n.checkUltracodeStart(ctx, p.Ultracode, kind); err != nil {
				return nil, err
			}
		}
		// A goal is set after the first message is in, so a start without a first message cannot take one: a new
		// Claude Code or Codex in a terminal is the only start that does (startgoal.go, codex_start_goal.go).
		goal := cleanStartGoal(p.Goal)
		if goal != "" {
			kind := p.AgentType
			if kind == "" {
				kind = launcherAgentType(p.Launcher)
			}
			if _, runtime := engineRuntimes[cmp.Or(p.Host, n.defaultKind())]; runtime {
				kind = "runtime"
			}
			if h, _ := n.startRuntime(p.Launcher); h != nil {
				kind = "runtime"
			}
			if isDesktopLauncher(p.Launcher) || isCodexAppLauncher(p.Launcher) {
				kind = "app"
			}
			if err := n.checkStartGoal(goal, kind, cmp.Or(p.Host, n.defaultKind()), p.ResumeSessionID, p.Prompt); err != nil {
				return nil, err
			}
		}
		tab := ""
		if p.TabName != nil {
			tab = *p.TabName
		}
		rp = runtimeStartParams{Cwd: p.Cwd, Prompt: nodekit.TaskFallback(nodekit.TaskFallback(p.Prompt, p.TaskInstructions), p.TaskAttachments), Launcher: p.Launcher, Model: p.Model, PermissionMode: p.PermissionMode,
			Effort: p.Effort, PlanThen: p.PlanThen, EnforceReadonly: p.EnforceReadonly, Orchestrator: p.Orchestrator, ModelSource: p.ModelSource, WorkspaceID: p.WorkspaceID, DesktopProjectID: p.DesktopProjectID, Resume: p.ResumeSessionID, AgentType: p.AgentType, ClientMsgID: p.ClientMsgID, Images: runtimeImages, RequireLauncher: p.RequireLauncher, DeferMCP: p.DeferMCP}
		if (isDesktopLauncher(p.Launcher) || isCodexAppLauncher(p.Launcher)) &&
			strings.TrimSpace(p.Prompt) == "" && strings.TrimSpace(p.TaskAttachments) == "" {
			// Platform instructions configure a task; they are not a desktop conversation's first message.
			rp.Prompt = ""
		}
		if p.ResumeSessionID == "" && runtimeIDRe.MatchString(p.SessionID) {
			// Preserve the hub ID for recovery after a lost start response.
			rp.SessionID = p.SessionID
		}
		if p.SecretTicket != "" { // only a new Claude Code start in a terminal takes one (control.go secretStartProblem)
			_, onRuntime := engineRuntimes[cmp.Or(p.Host, n.defaultKind())]
			if h, _ := n.startRuntimeIn(withStartHost(ctx, p.Host), p.Launcher); h != nil || onRuntime || p.ResumeSessionID != "" || isDesktopLauncher(p.Launcher) || isCodexAppLauncher(p.Launcher) {
				return nil, refusal(secretEnvAgentCode, secretEnvAgentText, nil)
			}
			if !n.handoffs().has(p.SecretTicket) {
				return nil, refusal(secretEnvGoneCode, errSecretTicket.Error(), nil)
			}
		}
		if !p.Orchestrator.Empty() && (isDesktopLauncher(p.Launcher) || isCodexAppLauncher(p.Launcher)) {
			return nil, refusal("orchestrator_unsupported", "Orchestrator settings require an Antigravity launcher", nil)
		}
		visitor, err := n.checkAgentVisitor(ctx, p.ResumeSessionID, p.SessionID, p.Cwd, p.Visitor)
		if err != nil {
			return nil, err
		}
		before := n.sessionsBefore(visitor)
		if visitor {
			if p.SecretTicket != "" {
				return nil, nodekit.ErrVisitorSecret
			}
			p.PlanThen, rp.PlanThen, rp.Visitor = "", "", true
			if n.startAgentType(p.Launcher, p.AgentType) == "claude" {
				p.PermissionMode, rp.PermissionMode = proto.ModeDefault, proto.ModeDefault
			}
		}
		if p.VisitorBind != "" {
			// An attested start must not fall through to a desktop or shell launcher.
			h, model := n.startRuntimeIn(withStartHost(ctx, p.Host), p.Launcher)
			if !n.runtimeSupportsGuest(h) {
				return nil, nodekit.ErrVisitorMismatch
			}
			work.runtime, work.runtimeModel = h, cmp.Or(rp.Model, model)
		}
		if p.VisitorRuntime != "" && (isDesktopLauncher(p.Launcher) || isCodexAppLauncher(p.Launcher) || p.VisitorRuntime == opencodeRuntimeID) {
			return nil, nodekit.ErrVisitorMismatch
		}
		if work.runtime != nil {
			rp.Model = work.runtimeModel
			if !p.Orchestrator.Empty() && work.runtime.agent() != agyAgent {
				return nil, refusal("orchestrator_unsupported", "Orchestrator settings require an Antigravity launcher", nil)
			}
			s, instead, err := n.runtimeStartOn(ctx, work.runtime, rp)
			res, err := n.creationResultWithTodo(s, err, p.ResumeSessionID, p.CreationID, p.Incarnation, p.TodoCreationID, taskSpace)
			return withInstead(res, err, instead)
		}
		if method == "session.start" {
			if s, err, ok := n.startInDesktopApp(ctx, rp); ok { // a new session in Claude's desktop app (claudedesktop_new.go)
				if err = n.noteUnisolatedVisitorStart(before, visitor, s, err, "claude-desktop"); err != nil {
					s = nil
				}
				return n.creationResultWithTodo(s, err, p.ResumeSessionID, p.CreationID, p.Incarnation, p.TodoCreationID, taskSpace)
			}
		}
		if method == "session.start" && p.ResumeSessionID == "" {
			if s, err, ok := n.startInCodexApp(ctx, rp, p.NameHint); ok { // a new chat in the Codex App (codexapp_new.go)
				if err = n.noteUnisolatedVisitorStart(before, visitor, s, err, "codex-app"); err != nil {
					s = nil
				}
				return n.creationResultWithTodo(s, err, p.ResumeSessionID, p.CreationID, p.Incarnation, p.TodoCreationID, taskSpace)
			}
			// A runtime's launcher; on a host whose engine runs only its own launchers, any name it offers (#8140).
			if s, instead, err, ok := n.runtimeStart(withStartHost(ctx, p.Host), rp); ok {
				res, err := n.creationResultWithTodo(s, err, p.ResumeSessionID, p.CreationID, p.Incarnation, p.TodoCreationID, taskSpace)
				return withInstead(res, err, instead)
			}
		}
		if method == "session.start" {
			if s, err, ok := n.tryStartCursorACP(ctx, p.Host, p.InPane, p.ResumeSessionID, p.Launcher, p.AgentType, rp); ok {
				if err = n.noteUnisolatedVisitorStart(before, visitor, s, err, "cursor"); err != nil {
					s = nil
				}
				return n.creationResultWithTodo(s, err, p.ResumeSessionID, p.CreationID, p.Incarnation, p.TodoCreationID, taskSpace)
			}
		}
		if err := n.checkStartHost(p.Host); err != nil {
			return nil, err
		}
		ctx = withStartHost(ctx, p.Host)
		if _, ok := engineRuntimes[n.startKind(ctx)]; ok { // the start's host is a runtime (Paseo): it is its (runtimecontrol.go)
			s, instead, err := n.startOnEngineRuntime(ctx, rp)
			res, err := n.creationResultWithTodo(s, err, p.ResumeSessionID, p.CreationID, p.Incarnation, p.TodoCreationID, taskSpace)
			return withInstead(res, err, instead)
		} else if p.VisitorRuntime != "" { // for a runtime, not a terminal
			return nil, nodekit.ErrVisitorMismatch
		}
		// The terminal worker owns the echo, including when the RPC returns before it starts.
		terminalEcho := echo
		echo = nil
		if n.startAgentType(p.Launcher, p.AgentType) == agyAgent &&
			(p.EnforceReadonly || (p.ResumeSessionID != "" && n.isDispatchReadonly(p.ResumeSessionID))) {
			return nil, readonlyStartUnsupported()
		}
		if p.Async && p.ResumeSessionID == "" && n.startAgentType(p.Launcher, p.AgentType) == "claude" {
			s, err := n.startAsyncIn(p.Host, p.SessionID, p.Cwd, p.Launcher, p.Prompt, p.WorkspaceID, p.PermissionMode, p.Effort, tab, modelExecution{startEcho: terminalEcho, ModelAliases: modelAliases, ExplicitModel: p.ExplicitModel, CodexEffortFallback: p.CodexEffortFallback, Source: p.ModelSource, InPane: p.InPane, PlanThen: p.PlanThen, EnforceReadonly: p.EnforceReadonly, Visitor: visitor, Model: p.Model, Effort: p.Effort, Orchestrator: p.Orchestrator, UseEffort: p.ModelFingerprint != "", Fingerprint: p.ModelFingerprint, Ultracode: p.Ultracode, SecretTicket: p.SecretTicket, Goal: goal, Speed: p.Speed, TaskInstructions: p.TaskInstructions, TaskAttachments: p.TaskAttachments, taskSpace: taskSpace})
			return n.creationResultWithTodo(s, err, p.ResumeSessionID, p.CreationID, p.Incarnation, p.TodoCreationID, taskSpace)
		}
		r := resumed{cwd: p.Cwd, launcher: p.Launcher, mode: p.PermissionMode, effort: p.Effort, tab: tab,
			taskID: p.TaskID, workspaceID: p.WorkspaceID, workspaceLabel: p.WorkspaceLabel,
			execution: modelExecution{startEcho: terminalEcho, ModelAliases: modelAliases, ExplicitModel: p.ExplicitModel, CodexEffortFallback: p.CodexEffortFallback, Source: p.ModelSource, InPane: p.InPane, PlanThen: p.PlanThen, EnforceReadonly: p.EnforceReadonly, Visitor: visitor, Model: p.Model, Effort: p.Effort, Orchestrator: p.Orchestrator, ServiceTier: p.ServiceTier, UseEffort: p.ModelFingerprint != "", Fingerprint: p.ModelFingerprint, Ultracode: p.Ultracode, SecretTicket: p.SecretTicket, Goal: goal, Speed: p.Speed, TaskInstructions: p.TaskInstructions, TaskAttachments: p.TaskAttachments, taskSpace: taskSpace}}
		if p.ResumeSessionID == "" {
			r.execution.CompactHandoffID = p.CompactHandoffID
		} else {
			// Serialize Resume with launcher switches and other resumes.
			defer n.resumeTurn(ctx, p.ResumeSessionID)() // and a switch to the other engine does not resume it beside this
			r = n.fillResume(p.ResumeSessionID, r)       // what it ran with, for what the start leaves out (retire.go)
			if isGuest, isRoom, _, _, _ := n.guestSessionInfo(p.ResumeSessionID, r.cwd); isGuest {
				if isRoom {
					return nil, errRoomRecord
				}
				return nil, errGuestAgent
			}
			if n.startAgentType(r.launcher, p.AgentType) == ompAgent {
				// omp restores the model from its session file. Only an explicit override should reach the refusal.
				r.execution.Model = p.Model
			}
			ctx, taskSpace = withTaskSpace(ctx, r.taskID, r.workspaceID, r.workspaceLabel)
			// Resume in the previous shell when still available (stopped.go).
			ctx = n.inKeptTerminal(ctx, p.ResumeSessionID, r.cwd)
		}
		// A hub-assigned Claude ID lets the hub reconcile a lost response.
		newID := ""
		if validID(p.SessionID) {
			newID = p.SessionID
		}
		mark := taskTerminalStart{token: p.TaskTerminalToken}
		if method == "session.start" && p.ResumeSessionID == "" && p.InPane == "" && validID(mark.token) {
			ctx = context.WithValue(ctx, taskTerminalStartKey{}, &mark)
		}
		s, err := n.start(ctx, r.cwd, r.launcher, p.Prompt, p.ResumeSessionID, r.workspaceID, r.mode, r.effort, r.tab, newID, p.AgentType, r.execution)
		if err == nil && s != nil && p.ResumeSessionID == "" && p.Title != nil && strings.TrimSpace(*p.Title) != "" {
			s.Title = cmp.Or(s.HerdrTabName(), strings.TrimSpace(*p.Title))
		}
		if err == nil && p.ResumeSessionID != "" {
			n.forkStarted(p.ResumeSessionID)
		}
		result, err := n.creationResultWithTodo(s, err, p.ResumeSessionID, p.CreationID, p.Incarnation, p.TodoCreationID, taskSpace)
		if err == nil && s != nil && mark.pane != "" {
			if target := n.taskTerminalReceipt(ctx, s, mark); target != nil {
				result.(map[string]any)["task_terminal"] = target
			}
		}
		return result, err
	case "session.fork": // "Branch to new chat" (fork.go)
		id, err := n.fork(ctx, p.SessionID, p.AtItemID)
		return map[string]any{"session_id": id}, err
	case "assistant.content":
		execution := modelExecution{Source: p.ModelSource, Strict: p.TaskExecution, Runtime: p.Runtime, ConfigDir: p.ConfigDir,
			Origin: p.Origin, OriginKnown: p.OriginKnown, Visitor: p.Visitor, Public: p.Public}
		sctx := withSkillOwner(context.WithValue(ctx, taskInputKey{}, true), p.SkillOwner)
		return map[string]any{"valid": true}, n.validatePromptContent(sctx, p.SessionID, p.Cwd, p.Launcher, p.Text, execution)
	case "assistant.directory":
		directory, err := n.taskDirectory(p.Path)
		if errors.Is(err, os.ErrNotExist) {
			return nil, &rpc.Error{Code: assistantwire.CodeTaskDirectoryMissing, Message: err.Error()}
		}
		return directory, err
	case "assistant.execution":
		return n.assistantExecution(ctx, p.SessionID), nil
	case "assistant.send", assistantwire.DeviceAssistantAnswerAgain, assistantwire.DeviceAssistantResumeTurn:
		if p.SessionID == "" {
			if dec, blocked := n.stopLoss.CheckStart("", "", p.Launcher, p.Model, n.lookupStopLossSession); blocked {
				return nil, refusal(proto.CodeStopLossBlocked, dec.Reason(), nil)
			}
		}
		defer func() { n.answerOnly.ClearOnError(method, p.SessionID, resultErr) }() // answer-again write refusal disarms (#33624 R3-B1)
		if p.ResumeOnly {
			if err := n.checkAssistantResumable(ctx, p.SessionID, p.Launcher); err != nil {
				return nil, err
			}
		}
		sctx := withSkillOwner(ctx, p.SkillOwner)
		if p.TaskInput {
			sctx = context.WithValue(promptLanguageContext(sctx, params), taskInputKey{}, true)
		}
		sctx, rerr := turnresume.HandleSendRPC(sctx, n, method, params, p.SessionID, p.NewSessionID)
		if rerr != nil {
			return nil, rerr
		}
		n.answerOnly.SyncSend(method, p.SessionID, time.Now()) // answer-again arms; another send clears a lost-result guard (#33624 Q5)
		if p.NewSessionID != "" {
			// A start under a given id (a meeting's room, its follow-up: made once, also across a restart). One the
			// node has already is that conversation: nothing is sent again.
			if p.SessionID != "" || !validID(p.NewSessionID) && (p.VisitorRuntime == "" || !runtimeSessionID(p.NewSessionID)) {
				return nil, errors.New("bad new_session_id")
			}
			if err := n.awaitStateLoaded(ctx); err != nil {
				return nil, err
			}
			existing := n.findGuestRoomSession(p.NewSessionID)
			known := n.knowsConversation(p.NewSessionID)
			if p.VisitorBind != "" && (known || existing != "") || p.VisitorRuntime != "" && (existing != "" || known && !n.isVisitorSession(p.NewSessionID)) {
				return nil, nodekit.ErrVisitorMismatch
			}
			if existing != "" {
				return map[string]any{"session_id": existing, "existed": true, "guest_runtime": true}, nil
			}
			if known {
				return map[string]any{"session_id": p.NewSessionID, "existed": true}, nil
			}
			sctx = withNewID(sctx, p.NewSessionID)
		}
		if p.Guest != nil {
			if p.SessionID != "" {
				return nil, errors.New("only a new conversation can be started as a guest")
			}
			switch p.Guest.Kind {
			case "", guestMeeting, "larkx_dm", "bot_group": // larkx_dm/bot_group mirror assistant guest kinds
			default:
				return nil, fmt.Errorf("unknown guest kind %q", p.Guest.Kind)
			}
			if err := checkGuestToolsForKind(p.Guest.Kind, p.Guest.Tools); err != nil {
				return nil, err
			}
			sctx = withGuestSpec(sctx, p.Guest.Tools, p.Guest.Kind, p.Guest.WebRead)
		}
		var round *roundResult
		if p.SuperviseRound && p.SessionID != "" && p.NewSessionID == "" && p.Guest == nil {
			sctx, round = withSuperviseRound(sctx)
		}
		var opts sendOpts
		_ = json.Unmarshal(params, &opts)
		sctx = compactbeforeinput.WithExplicit(sctx, opts.CompactIfFull)
		if p.ModelSource.Role != "" && !n.isAssistantSession(p.SessionID) {
			n.state.update(p.SessionID, func(st *sessionState) bool {
				st.ModelSource = p.ModelSource.Safe()
				return true
			})
		}
		if !nodeassistant.IsSyntheticSegmentMsgID(opts.ClientMsgID) {
			sctx = withClientMsgID(sctx, opts.ClientMsgID) // a runtime's message goes under it (assistant_runtime.go)
		}
		sctx = runtimeextras.WithAgyMigrateAuthMode(runtimeextras.WithOnceID(sctx, opts.OnceID), params)
		sctx = nodekit.WithStartOpID(withSupervisionDelivery(sctx, p.MessageSource), p.OpID)
		if p.ContentTaint.Active() || p.ClearContentTaint {
			ct, clr := p.ContentTaint.Clone(), p.ClearContentTaint && nodekit.ClearContentTaintExact(params)
			if pre := cmp.Or(p.SessionID, p.NewSessionID); pre != "" {
				n.applySessionContentTaint(pre, ct, clr)
			}
			defer func() {
				if resultErr == nil {
					if sid := nodekit.AssistantResultSessionID(result); sid != "" {
						n.applySessionContentTaint(sid, ct, clr)
					}
				}
			}()
		}
		n.setSessionCategories(p.SessionID, p.Categories, p.CategoriesUnknown)
		sctx, queued := sessionexec.WithQueueReceipt(sctx)
		if p.SessionID == "" && (p.NewSessionID == "" || p.SessionProfile.IsRouter()) && p.OpID != "" {
			existing, finishOp, err := n.beginStartOp(ctx, p.OpID)
			if err != nil {
				return nil, err
			}
			if existing != nil {
				return n.assistantSendResult(existing.SessionID, nil), nil // the start asked again: whether it waited unknown
			}
			defer func() {
				var sess *proto.Session
				if resultErr == nil {
					if out, ok := result.(map[string]any); ok {
						if sid, _ := out["session_id"].(string); sid != "" {
							sess = &proto.Session{SessionID: sid, Launcher: p.Launcher, Cwd: p.Cwd, Assistant: true}
						}
					}
				}
				finishOp(sess)
			}()
		}
		send := func() (string, error) {
			return n.assistantSend(withStoppedBackgroundTasks(sctx, p.StoppedBackgroundTasks), p.SessionID, p.Cwd, p.Launcher, p.Text, p.Images, p.PermissionMode, p.Effort, (modelExecution{Source: p.ModelSource, Strict: p.TaskExecution, PlanThen: p.PlanThen, EnforceReadonly: p.EnforceReadonly, Model: p.Model, Effort: p.Effort, Orchestrator: p.Orchestrator, ServiceTier: p.ServiceTier, UseEffort: p.ModelFingerprint != "", Fingerprint: p.ModelFingerprint, ProcFingerprint: p.ProcFingerprint, Runtime: n.externalRuntime(p.SessionID, p.Launcher, p.Runtime), External: p.External, IsMain: p.IsMain, IsLeader: p.IsLeader, MainCompactWindow: p.MainCompact, FollowsSetting: p.FollowsSetting, CacheKeepalive: p.CacheKeepalive, ConfigDir: p.ConfigDir, Origin: p.Origin, OriginKnown: p.OriginKnown, Visitor: p.Visitor, InboxPermissionMode: p.InboxPermissionMode, DefaultPermissionMode: p.DefaultPermissionMode, PermissionModeExplicit: p.PermissionModeExplicit, OriginDecisionRequired: true, Public: p.Public, Interject: p.Interject, Interactive: p.Interactive, TUISubmitConfirm: p.TUISubmitConfirm}).withExec(p.Exec).withSupervision(p.SupervisionInstructions).withSupervisionRole(p.SupervisionRole).withDirectLeader(p.DirectLeader).withStyle(p.StyleInstructions).withSessionProfile(p.SessionProfile, p.SystemPrompt))
		}
		if p.NewSessionID == "" && p.SessionID == "" && opts.ClientMsgID != "" {
			// A new conversation's first message with its client_msg_id (one a person's own app opened, the manager's
			// start.go humanStart): the conversation's id, the warm spare's or a new one, is known once it started, so
			// its first line is expected from then on, as sent when it was typed (echo.go).
			at := time.Now()
			id, err := send()
			if err == nil && id != "" {
				n.expectFirstLine(id, opts.ClientMsgID, p.Text, len(p.Images), at)
			}
			return n.assistantSendResult(id, queued), err
		}
		if dedupKey := runtimeextras.ResolveAssistantDedupKey(p.SessionID, opts.OnceID, opts.ClientMsgID); p.NewSessionID == "" && p.SessionID != "" && dedupKey != "" {
			var id string
			cachedQueued, err := n.execution().Deliveries().OnceQueued(dedupKey, func() (sessionexec.QueueReceipt, error) {
				var err error
				id, err = send()
				if err == nil {
					n.recordSegmentInput(p.SessionID, opts.ClientMsgID)
					if id != "" && id != p.SessionID {
						n.recordSegmentInput(id, opts.ClientMsgID)
					}
				}
				return *queued, err
			})
			if err == nil {
				if id == "" {
					id = p.SessionID // the same message asked again: its first send's receipt answers
				}
				n.recordSegmentInput(p.SessionID, opts.ClientMsgID)
				if id != p.SessionID {
					n.recordSegmentInput(id, opts.ClientMsgID)
				}
			}
			return round.answer(n.assistantSendResult(id, &cachedQueued)), err
		}
		if p.NewSessionID == "" || opts.ClientMsgID == "" {
			id, err := send()
			return round.answer(n.assistantSendResult(id, queued)), err
		}
		// A start under a given id with its first message's client_msg_id (a meeting's room, its follow-up, Just me's
		// new main chat): sent once, and its transcript item carries the id, as a session.send's (echo.go).
		var id string
		err := n.execution().Deliveries().Once(opts.ClientMsgID, func() error {
			return n.sendEchoed(p.NewSessionID, opts.ClientMsgID, p.Text, len(p.Images), echoAfter{}, func() (err error) {
				id, err = send()
				return err
			})
		})
		if err == nil && id == "" {
			id, queued = p.NewSessionID, nil // the same start asked again while it went: that conversation
		}
		return n.assistantSendResult(id, queued), err
	case "assistant.guest_prepare": // a guest conversation's directory (assistant_guest.go)
		return n.assistantGuestPrepare(params)
	case "assistant.guest_delete": // a meeting's room, at its transcript's cut (assistant_guest.go)
		return n.assistantGuestDeleteCtx(ctx, params)
	case "session.modes":
		if err := p.Orchestrator.Validate(); err != nil {
			return nil, refusal("invalid_orchestrator_model", err.Error(), nil)
		}
		if !p.Orchestrator.Empty() {
			return nil, refusal("orchestrator_override_unsupported", "Orchestrator Planner/Executor settings are only supported on Antigravity runtime sessions", nil)
		}
		var options struct {
			QueueEffort bool `json:"queue_effort"`
		}
		_ = json.Unmarshal(params, &options)
		pending, changed, applied, err := n.setModelAndModes(ctx, p.SessionID, p.Model, p.PermissionMode, p.Effort, options.QueueEffort, nil)
		if err != nil {
			return nil, err
		}
		answer := n.modesAnswer(p.SessionID, p.PermissionMode, applied)
		answer["changed"] = changed
		if pending {
			answer["pending_effort"] = p.Effort
		}
		return answer, nil
	case "assistant.compact": // the user compacting an assistant conversation, or the hub a meeting's room (assistant_compact.go)
		if p.Visitor && p.SessionID != "" {
			if err := n.awaitStateLoaded(ctx); err != nil {
				return nil, err
			}
			if !n.isVisitorSession(p.SessionID) {
				return nil, nodekit.ErrVisitorMismatch
			}
		}
		return ok(n.assistantCompact(i18n.With(ctx, i18n.Lang(p.Lang)), p.SessionID, p.OnlyRunning, p.CompactOrigin))
	case "assistant.handoff": // what a new main conversation is told about the old one
		var h Handoff
		var err error
		if !p.ReferenceOnly {
			h, err = n.assistantHandoff(ctx, p.SessionID, p.SkipBackground)
		}
		if err == nil && (p.IncludeReference || p.ReferenceOnly) {
			h.NativeSessionID, h.TranscriptPath = n.handoffReference(p.SessionID)
		}
		return h, err
	case "assistant.warm":
		return ok(n.assistantWarm(p.Cwd, p.Launcher, (modelExecution{Source: p.ModelSource, PlanThen: p.PlanThen, EnforceReadonly: p.EnforceReadonly, Visitor: p.Visitor, Model: p.Model, Effort: p.Effort, UseEffort: p.ModelFingerprint != "", Fingerprint: p.ModelFingerprint, ProcFingerprint: p.ProcFingerprint, ConfigDir: p.ConfigDir, IsMain: p.IsMain, IsLeader: p.IsLeader, MainCompactWindow: p.MainCompact, Interactive: p.Interactive, TUISubmitConfirm: p.TUISubmitConfirm}).withExec(p.Exec).withSupervision(p.SupervisionInstructions).withSupervisionRole(p.SupervisionRole).withDirectLeader(p.DirectLeader).withStyle(p.StyleInstructions).withSessionProfile(p.SessionProfile, p.SystemPrompt)))
	case "assistant.memory":
		var a memoryOp
		if err := json.Unmarshal(params, &a); err != nil {
			return nil, err
		}
		return n.assistantMemory(a)
	case "session.switch": // the switch picked a moment before, carried out now with no message (launcher_switch.go)
		var to struct {
			From string `json:"from"`
		}
		_ = json.Unmarshal(params, &to)
		return ok(n.switchIdle(ctx, p.SessionID, p.Launcher, to.From, p.Model))
	case proto.MethodSessionEchoStatus:
		if conv, ok := agyConversationID(p.SessionID); ok && n.echoes.known(p.SessionID) {
			_, _, _ = n.agyServeConversation(ctx, "session.items", p.SessionID, "", conv, json.RawMessage(`{"limit":1}`))
		}
		check := n.checkEcho(ctx, p.SessionID, p.ClientMsgID)
		return proto.SessionEchoStatus{State: check.state}, nil
	case "session.send", proto.MethodSessionSendUnseen:
		var opts sendOpts
		parseErr := json.Unmarshal(params, &opts)
		if result, handled, err := n.focusHold(method, p.SessionID, p.Text, opts, parseErr != nil || p.ContentTaint.Active() || p.ClearContentTaint || len(p.Images) > 0 || p.Interject || (p.Steer != nil && *p.Steer), params); handled {
			return result, err
		}
		// Every owner channel (Web/iOS/Android/channel) sends normal messages through
		// session.send. A non-answer-again send clears any guard left by a lost answer_again
		// result, including echo-dedup/unseen-retry returns (#33624 R3-B1).
		n.answerOnly.SyncSend(method, p.SessionID, time.Now())
		var isAssistant bool
		var assistantCwd string
		if p.ModelSource.Role != "" {
			isAssistant, assistantCwd = n.assistantSessionRoute(p.SessionID, nil)
			if !isAssistant {
				n.state.update(p.SessionID, func(st *sessionState) bool {
					st.ModelSource = p.ModelSource.Safe()
					return true
				})
			}
		}
		if cause := n.stopCause(p.SessionID); strings.HasPrefix(opts.ClientMsgID, "model-retry:") && cause != "" && !cause.AllowsSupervisorResume() {
			return nil, n.stoppedRefusal(p.SessionID)
		}
		ctx, sendSpace := withTaskSpace(ctx, opts.TaskID, opts.WorkspaceID, opts.WorkspaceLabel)
		var retry *echoRecord
		var previous *sessionexec.Receipt
		if method == proto.MethodSessionSendUnseen {
			check := n.checkEcho(ctx, p.SessionID, opts.ClientMsgID)
			switch check.state {
			case proto.EchoSeen:
				return ok(nil)
			case proto.EchoKnownUnseen:
				retry, previous = &check.record, check.previous
			default:
				return nil, echoUnconfirmed()
			}
		}
		ctx = context.WithValue(ctx, sendTraceKey{}, opts.ClientMsgID)
		ctx = telemetry.WithNodeSend(ctx, telemetry.BeginNodeSend(n.logf, proto.SendTraceID(opts.ClientMsgID), rpc.CallerTrace(ctx))) // message.node, whichever way it goes
		ctx = withSupervisionDelivery(ctx, p.MessageSource)
		// claudepeer.go: who wrote it, for the relay head of an outside Claude's inbox and the card of a message it holds
		ctx = withRelayFrom(ctx, dialogwire.HeldSend{From: opts.RelayFrom, FromRuntime: opts.RelayFromRuntime, FromSession: opts.RelayFromSession}, opts.RelayFromMachine)
		ctx, waits := withComputerWait(ctx)    // claudebg.go: an outside Claude took it behind a dialog
		ctx, queued := withSendQueued(ctx)     // codex_desktop_queue.go: it waits behind the turn under way
		ctx, compacted := withCompactNote(ctx) // compact_before_send.go: compacted first, or held for it (#11137)
		var owner *ownerDelivery
		if opts.OwnerInput && ownerInputExact(params) {
			ctx, owner = withOwnerDelivery(ctx) // ccplugin.go: which way the owner's message went in
		}
		if p.ContentTaint.Active() {
			n.applySessionContentTaint(p.SessionID, p.ContentTaint, false)
		}
		clearTaint := !p.ContentTaint.Active() && ((p.ClearContentTaint && nodekit.ClearContentTaintExact(params)) || (owner != nil && nodekit.IsCleanOwnerText(p.Text)))
		interject := opts.Steer || p.Interject || a2aPriorityFrom(ctx).Interrupt
		if p.Steer != nil {
			ctx = withRuntimeInterject(ctx, interject)
		}
		syntheticSegment := nodeassistant.IsSyntheticSegmentMsgID(opts.ClientMsgID)
		err := n.execution().Deliveries().OnceReplacing(opts.ClientMsgID, previous, func() error {
			if retry != nil {
				if clearTaint && n.awaitStateLoaded(ctx) == nil {
					n.applySessionContentTaint(p.SessionID, nil, true)
				}
				return telemetry.NodeSendOf(ctx).Handed(n.sendUnseen(ctx, p.SessionID, p.Text, p.Images, opts, *retry))
			}
			sendFn := func() error {
				if err := n.awaitStateLoaded(ctx); err != nil {
					return err
				}
				if p.ModelSource.Role == "" {
					isAssistant, assistantCwd = n.assistantSessionRoute(p.SessionID, nil)
				}
				if p.Visitor && !n.isVisitorSession(p.SessionID) {
					return nodekit.ErrVisitorMismatch
				}
				if isAssistant {
					if clearTaint {
						n.applySessionContentTaint(p.SessionID, nil, true)
					}
					n.setSessionCategories(p.SessionID, p.Categories, p.CategoriesUnknown)
					msgCtx := ctx
					if !syntheticSegment {
						msgCtx = withClientMsgID(msgCtx, opts.ClientMsgID)
						if p.RecoverOwnerInput && p.MessageSource == nil && opts.OnceID == "" {
							msgCtx = context.WithValue(msgCtx, tuiOwnerInputKey{}, opts.ClientMsgID)
							msgCtx = context.WithValue(msgCtx, tuiHubTimeKey{}, p.HubInputAt)
						}
					}
					// The assistant branch returns before sendCompacting, so carry compact_if_full into assistantSend.
					msgCtx = runtimeextras.WithAgyMigrateAuthMode(compactbeforeinput.WithExplicit(msgCtx, opts.CompactIfFull), params)
					_, err := n.assistantSend(withStoppedBackgroundTasks(withSkillOwner(msgCtx, p.SkillOwner), p.StoppedBackgroundTasks), p.SessionID, assistantCwd, p.Launcher, p.Text, p.Images, "", p.Effort, (modelExecution{Source: p.ModelSource, PlanThen: p.PlanThen, EnforceReadonly: p.EnforceReadonly, Model: p.Model, Effort: p.Effort, Orchestrator: p.Orchestrator, UseEffort: p.ModelFingerprint != "", Fingerprint: p.ModelFingerprint, ProcFingerprint: p.ProcFingerprint, Runtime: n.externalRuntime(p.SessionID, p.Launcher, p.Runtime), External: p.External, IsMain: p.IsMain, IsLeader: p.IsLeader, MainCompactWindow: p.MainCompact, FollowsSetting: p.FollowsSetting, CacheKeepalive: p.CacheKeepalive, ConfigDir: p.ConfigDir, Origin: p.Origin, OriginKnown: p.OriginKnown, Visitor: p.Visitor, InboxPermissionMode: p.InboxPermissionMode, DefaultPermissionMode: p.DefaultPermissionMode, PermissionModeExplicit: p.PermissionModeExplicit, OriginDecisionRequired: true, Public: p.Public, Interject: interject, Interactive: p.Interactive, TUISubmitConfirm: p.TUISubmitConfirm}).withExec(p.Exec).withSupervision(p.SupervisionInstructions).withSupervisionRole(p.SupervisionRole).withDirectLeader(p.DirectLeader).withStyle(p.StyleInstructions).withSessionProfile(p.SessionProfile, p.SystemPrompt))
					return err
				}
				if err := runtimeextras.ApplyAgyNativeMigrateFromContext(runtimeextras.WithAgyMigrateAuthMode(ctx, params), false, true, nil); err != nil {
					return err
				}
				if isGuest, isRoom, _, _, _ := n.guestSessionInfo(p.SessionID, ""); isGuest {
					if isRoom {
						return errRoomRecord
					}
					return errGuestAgent
				}
				if clearTaint {
					n.applySessionContentTaint(p.SessionID, nil, true)
				}
				callOpts := opts
				if syntheticSegment {
					callOpts.ClientMsgID = ""
				}
				if callOpts.CompactIfFull { // compact_before_send.go (#11137)
					return telemetry.NodeSendOf(ctx).Handed(n.sendCompacting(ctx, p.SessionID, p.Text, p.Images, callOpts))
				}
				return telemetry.NodeSendOf(ctx).Handed(n.send(ctx, p.SessionID, p.Text, p.Images, callOpts))
			}
			if syntheticSegment {
				err := sendFn()
				if err == nil {
					n.recordSegmentInput(p.SessionID, opts.ClientMsgID)
				}
				return err
			}
			var after echoAfter
			if opts.ClientMsgID != "" {
				after = n.echoBase(p.SessionID)
			}
			return n.sendWithEcho(p.SessionID, opts.ClientMsgID, p.Text, len(p.Images), after, p.MessageSource, nil, sendFn) // echo.go
		})
		telemetry.NodeSendOf(ctx).End(err) // message.node unless input_written ended it: a refusal, a send already had
		if err != nil {
			return ok(withOwnerRoute(err, owner)) // ccplugin.go: an unconfirmed relay still says why it was relayed
		}
		res := map[string]any{"ok": true}
		if *waits {
			res["waits_on_computer"] = true
		}
		if *queued {
			res["queued"] = true
			runtimeextras.QueuedInput(p.SessionID, runtimeextras.InputNamed(opts.ClientMsgID, opts.OnceID)).Send(n.peer) // autonomy/taint
		}
		if compacted.held {
			res["compact_after_turn"] = true
		}
		if compacted.done {
			res["compacted"] = true
		}
		if owner != nil && owner.as != "" {
			res["delivered_as"] = owner.as
			if owner.reason != "" {
				res["relay_reason"] = owner.reason
			}
		}
		withTaskSpaceReply(res, sendSpace)
		return res, nil
	case "session.echoes": // what the hub kept of earlier sends (echo.go), after this node started
		var a struct {
			Echoes []echoRecord `json:"echoes"`
		}
		if err := json.Unmarshal(params, &a); err != nil {
			return nil, err
		}
		n.restoreEchoes(a.Echoes)
		return ok(nil)
	case "start.keys": // into a failed start's kept tab (startremedy.go, #2570)
		if err := n.startKeys(ctx, p.Pane, p.Text, p.Keys); err != nil {
			return nil, err
		}
		return ok(nil)
	case proto.MethodStartContinue: // the owner's answer to a start's startup question, then the start again (startcontinue.go)
		var a proto.StartContinueParams
		if err := json.Unmarshal(params, &a); err != nil {
			return nil, err
		}
		s, err := n.startContinue(ctx, a.SessionID, a.Choice)
		if err != nil {
			return nil, err
		}
		return map[string]any{"session": s}, nil
	case proto.MethodStartAnswer: // the same answer into a failed task start's kept tab, which the hub starts again in (startcontinue.go)
		var a proto.StartAnswerParams
		if err := json.Unmarshal(params, &a); err != nil {
			return nil, err
		}
		typed, err := n.startAnswer(ctx, a.Pane, a.Line, a.Choice)
		if err != nil {
			return nil, err
		}
		return proto.StartAnswerResult{OK: true, Typed: &typed}, nil
	case "session.keys":
		if a, ok := n.agent(p.SessionID); ok {
			defer n.forgetDialog(a.PaneID) // the dialog it showed may be gone (dialogstatus.go)
		}
		if dl.Multi {
			return ok(n.dialogMulti(ctx, p.SessionID, dl.Rev, dl.Options, dl.FreeText))
		}
		if dl.Rev != "" { // an answer to a dialog card: only into that same dialog (sendsafe.go)
			keys, pre, err := n.dialogKeys(ctx, p.SessionID, dl.Rev, dl.Option)
			if err != nil {
				return nil, err
			}
			if keys != nil {
				p.Keys, p.PreKeys = keys, pre
			}
		}
		if err := n.typingRefusal(p.SessionID, p.Text, p.Keys, p.PreKeys); err != nil {
			return nil, err
		}
		if len(p.PreKeys) > 0 {
			if err := n.keys(ctx, p.SessionID, p.PreKeys, ""); err != nil {
				return nil, err
			}
			time.Sleep(150 * time.Millisecond) // the TUI opens the field the keys picked before the text arrives
		}
		if err := n.keys(ctx, p.SessionID, p.Keys, p.Text); err != nil || dl.Option == "" {
			return ok(err)
		}
		// The last question of several answered: the review tab that follows is submitted (dialogmulti.go).
		if pane, err := n.paneFor(ctx, p.SessionID); err == nil {
			return ok(n.submitReview(ctx, pane))
		}
		return ok(nil)
	case "session.rewind": // Claude Code's /rewind, driven on the screen (rewind.go)
		var o rewindOpts
		if err := json.Unmarshal(params, &o); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return n.rewind(ctx, p.SessionID, o)
	case "session.branches": // read-only Claude JSONL abandoned branch summaries (#18238)
		branches, err := n.sessionBranches(p.SessionID)
		if err != nil {
			return nil, err
		}
		return map[string]any{"branches": branches}, nil
	case "session.branch_subtree": // read-only abandoned branch subtree items (#18238)
		var a struct {
			RootUUID string `json:"root_uuid"`
			Unfolded bool   `json:"unfolded"`
		}
		if err := json.Unmarshal(params, &a); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return n.sessionBranchSubtree(p.SessionID, a.RootUUID, !a.Unfolded)
	case "codex.answer": // the phone's answer to a Codex question or approval card (codexask.go)
		var a struct {
			ID            string           `json:"id"`
			CreatedAt     time.Time        `json:"created_at"`
			WaitUntilIdle bool             `json:"wait_until_idle"`
			AllowNative   bool             `json:"allow_native_question"`
			Resolution    proto.Resolution `json:"resolution"`
		}
		if err := json.Unmarshal(params, &a); err != nil {
			return nil, err
		}
		return ok(n.codexAnswerAtDelivery(ctx, p.SessionID, a.ID, a.CreatedAt, a.Resolution, a.WaitUntilIdle, a.AllowNative))
	case "assistant.permissions.reset":
		restart, err := n.resetAssistantPermissions(ctx, p.SessionID)
		return map[string]any{"ok": err == nil, "restart_required": restart}, err
	case "session.interrupt":
		if n.isAssistantSession(p.SessionID) {
			return ok(n.assistantInterruptAt(p.SessionID, p.HubInputAt))
		}
		if _, live := n.agent(p.SessionID); !live {
			// A claude outside Persona's panes (the desktop app's, another terminal's): through its inbox (claudebg.go).
			if handled, err := n.interruptOutside(ctx, p.SessionID); handled {
				return ok(err)
			}
		}
		if err := n.switchingRefusal(p.SessionID); err != nil { // as keys says it, before the turn's state
			return nil, err
		}
		// Resolve once, then judge the agent on that actual route. paneFor may discover a host agent or an outside
		// tmux Claude that the first lookup did not know; both need the same no-Esc-on-idle guard (#10827).
		pane, err := n.paneFor(ctx, p.SessionID)
		over := n.turnOver(p.SessionID) // before the key: the Escape itself may end a turn
		background := over && n.backgroundRuns(p.SessionID)
		settled := false
		if err == nil {
			if a, ok := n.agent(p.SessionID); ok {
				settled = !n.escStops(ctx, p.SessionID, a)
			} else if c, ok := n.outsideClaude(p.SessionID); ok && outsidePane(c) == pane {
				settled = !n.outsideEscStops(ctx, pane, c)
				// There is no host agent for turnOver here: Claude's own idle/shell status proves the foreground is over.
				// Keep the background-specific result on this route too, instead of reporting plain not_running (#10828).
				background = settled && n.backgroundRuns(p.SessionID)
			}
		}
		if settled {
			if background {
				// No Escape goes into a finished turn's box (#10827), but a background command still running is not a
				// successful interruption either: keep #10828's explicit outcome and terminal recovery instruction.
				return ok(refusal(proto.CodeTurnOverBackground, i18n.T(i18n.From(ctx), "rpc-errors."+proto.CodeTurnOverBackground), nil))
			}
			return map[string]any{"ok": true, "settled": true, "not_running": true}, nil
		}
		var qPath string
		var qStat os.FileInfo
		if qPath = n.transcriptPath(p.SessionID); qPath != "" {
			qStat, _ = os.Stat(qPath)
		}
		n.dropSuggestion(p.SessionID)
		if err == nil {
			n.logf("session %s: sending Esc source=session.interrupt at_ms=%d", p.SessionID, time.Now().UnixMilli())
			err = n.sendKeys(ctx, pane, "esc")
			if err == nil {
				n.withdraws.rearm(p.SessionID)
			}
		}
		if err == nil && qPath != "" {
			n.forgetMeta(qPath)
			n.notifySessionsSoon()
			if qStat != nil {
				n.watchQueueSettle(qPath, qStat.Size(), qStat.ModTime())
			}
		}
		return ok(err)
	case "session.screen.before":
		var a struct {
			SessionID string   `json:"session_id"`
			Anchor    []string `json:"anchor"`
			Lines     int      `json:"lines"`
			Loaded    int      `json:"loaded"`
			Format    string   `json:"format"`
		}
		if err := json.Unmarshal(params, &a); err != nil {
			return nil, err
		}
		return n.screenBefore(ctx, a.SessionID, a.Anchor, a.Lines, a.Loaded, a.Format == "ansi")
	case "session.screen":
		text, status, approvalOwned, err := n.readScreen(ctx, p.SessionID, p.Lines, p.Source, p.Format == "ansi", p.Dialog)
		res := map[string]any{"text": text, "status": status}
		if approvalOwned {
			res["codex_approval_owned"] = true
		}
		if rev := dialogRev(text, p.Lines, p.Source, p.Format); rev != "" {
			res["dialog_rev"] = rev
		}
		if held, ok := n.heldSends.on(p.SessionID, text); p.Dialog && ok {
			res["held"] = held // the message an outside Claude holds on this screen, sent by this node (heldsend.go)
		} else if p.Dialog && text == "" && status == proto.StatusOffline {
			// A Claude session Persona cannot read a terminal pane from (desktop app / IDE, #25972) reads as
			// offline/empty and has no screen dialog to match against, but the node kept the peer message it sent
			// and saw Claude's "Held peer message" transcript notice. Reconcile the record lifetime first (#26490):
			// drop it once the transcript shows the message taken or the Held-dialog waiting episode ended on the
			// computer, so a later unrelated block does not re-show a stale card. Then return the newest confirmed
			// record as a read-only held payload: a bare dialogwire.Held plus a stable "ro…" revision, no
			// Deliver/Deny keys, so the assistant projects the existing HeldMessageCard in its no-action form. A
			// kept send whose hold notice never appeared (unconfirmed/dropped) is not shown.
			if c, found := n.outsideClaude(p.SessionID); found {
				n.reconcileHeldSends(p.SessionID, c)
			} else {
				n.reconcileHeldSends(p.SessionID, claudeProc{SessionID: p.SessionID})
			}
			if h, ok := n.heldSends.latest(p.SessionID, time.Now()); ok && h.held {
				// The stable occurrence revision rides the ordinary dialog_rev field; the held payload is exactly a
				// dialogwire.Held (cause + sender/text, no Deliver/Deny keys), so the hub projects the keyless card.
				res["dialog_rev"] = h.cardRev()
				res["held"] = dialogwire.Held{
					Cause:    h.cause,
					HeldSend: h.send,
				}
			}
		}
		if ms := n.screenRefresh(p.SessionID); ms > 0 {
			res["refresh_ms"] = ms // a client polling a screen that cannot stream may read it this often (#17048)
		}
		return res, err
	case "terminal.watch":
		var a struct {
			Control       *termControl                     `json:"control"`
			Pace          devicewire.TerminalPace          `json:"pace"`
			OutputWatchID devicewire.TerminalOutputWatchID `json:"output_watch_id"`
		}
		_ = json.Unmarshal(params, &a)
		return n.terminalWatchWithOutput(ctx, p.SessionID, a.Control, a.Pace, n.terminalOutputWatch(ctx, a.OutputWatchID))
	case devicewire.MethodTerminalPace:
		var a devicewire.TerminalPaceParams
		if err := json.Unmarshal(params, &a); err != nil {
			return nil, err
		}
		if s := n.termStreamOf(string(a.SessionID)); s != nil {
			s.SetPace(a.Pace.Gap())
		}
		return map[string]bool{"ok": true}, nil
	case "panes.list": // the terminal browser: every workspace, tab and pane, agent or shell (panes.go)
		n.configured()
		res, err := n.listPanes(ctx)
		if err == nil {
			n.paneForegrounds(ctx, &res)
		}
		return res, err
	case "panes.new": // an explicit "New terminal" from the browser: a shell tab in a workspace (panes.go)
		var a struct {
			Kind        string `json:"kind"`
			WorkspaceID string `json:"workspace_id"`
			Cwd         string `json:"cwd"` // the file page's Open Terminal Here (#5832)
		}
		_ = json.Unmarshal(params, &a)
		return n.newShell(ctx, a.Kind, a.WorkspaceID, a.Cwd)
	case "panes.close_finished": // the user's "Close finished terminals" (stopped.go, #4754)
		var a struct {
			Panes   string `json:"panes"`
			Preview bool   `json:"preview"`
		}
		_ = json.Unmarshal(params, &a)
		return n.closeFinished(ctx, a.Panes, a.Preview)
	case "panes.close":
		return ok(n.closePane(ctx, p.Pane))
	case "panes.split":
		return n.splitPane(ctx, p.Pane, p.Direction)
	case "panes.agent": // "Run agent here…": a launcher's agent in a plain shell pane (panes_actions.go)
		before := n.sessionsBefore(p.Visitor)
		s, err := n.runAgentInPane(nodekit.WithVisitorIf(ctx, p.Visitor), p.Pane, p.Launcher)
		if err != nil {
			return nil, err
		}
		if err := n.noteUnisolatedVisitorStart(before, p.Visitor, s, nil, cmp.Or(p.Launcher, "panes.agent")); err != nil {
			return nil, err
		}
		return map[string]any{"session_id": s.SessionID}, nil
	case "panes.git":
		dir, err := n.gitDirOf(ctx, p.Pane, p.WorkspaceID, p.Kind)
		if err != nil {
			return nil, err
		}
		return n.gitOp(ctx, dir, p.Op)
	case methodWorktreePrepare: // "New worktree…": what the dialog starts from (worktree.go)
		var in worktreePrepareParams
		if err := json.Unmarshal(params, &in); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		if in.Cwd != "" {
			if err := n.guardAgentDirectory(ctx, in.Cwd); err != nil {
				return nil, err
			}
		}
		if in.Composer {
			return n.worktreeComposerPrepare(worktreeComposerContext(ctx, params), in.Kind, in.WorkspaceID)
		}
		return n.worktreePrepareBranch(worktreeComposerContext(ctx, params), in)
	case methodWorktreeCreate: // a Git worktree of a workspace's repository, opened as a workspace (worktree.go)
		var in worktreeCreateParams
		if err := json.Unmarshal(params, &in); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		if err := in.ValidateWorkspaceKey(); err != nil {
			return nil, err
		}
		if in.ForAgent {
			if err := n.guardAgentDirectory(ctx, in.Cwd); err != nil {
				return nil, err
			}
		}
		if in.Composer {
			return n.worktreeCompose(worktreeComposerContext(ctx, params), in.Kind, in.WorkspaceID.String(), params)
		}
		if err := rejectComposerFields(ctx, params); err != nil {
			return nil, err
		}
		if in.AutoName {
			if strings.TrimSpace(in.Branch) != "" || strings.TrimSpace(in.Path) != "" {
				return nil, errors.New("Choose automatic naming or an explicit branch and path")
			}
			return n.worktreeCreateAutomatic(withAgentWorktree(worktreeComposerContext(ctx, params), in.ForAgent), in.Kind, in.WorkspaceID.String(), in.Cwd, in.ParentWorkspaceID.String())
		}
		ctx = withAgentWorktree(worktreeComposerContext(ctx, params), in.ForAgent)
		return n.worktreeCreateFixed(ctx, in)
	case methodWorktreeSource, methodWorktreePreset, methodWorktreeDelete:
		var in worktreeSourceParams
		if err := json.Unmarshal(params, &in); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		switch method {
		case methodWorktreeSource:
			return n.worktreeSources(worktreeComposerContext(ctx, params), in.Kind, in.WorkspaceID, params)
		case methodWorktreePreset:
			return n.worktreeSavePreset(worktreeComposerContext(ctx, params), in.Kind, in.WorkspaceID, params)
		}
		return n.worktreeDelete(worktreeComposerContext(ctx, params), in.Kind, in.WorkspaceID, params)
	case methodWorktreeAdd, methodWorktreeStatus, methodWorktreeRemove: // a new agent's own worktree (agentworktree.go, #6115)
		ctx = worktreeComposerContext(ctx, params) // its refusals in the request's language (the hub sends it)
		switch method {
		case methodWorktreeAdd:
			var in worktreeAddParams
			_ = json.Unmarshal(params, &in)
			return n.worktreeAdd(ctx, in.Kind, in.Cwd, in.Branch, in.NameHint)
		case methodWorktreeStatus:
			var in worktreeStatusParams
			_ = json.Unmarshal(params, &in)
			return n.worktreeStatus(ctx, in.Kind, in.Cwd)
		}
		var in worktreeRemoveParams
		_ = json.Unmarshal(params, &in)
		return n.worktreeRemove(ctx, in.Kind, in.Path, in.DeleteBranch, in.Force)
	case methodWorktreeSnapshot: // a reviewer's own copy of an agent's change (reviewsnapshot.go, #2173)
		var in worktreeSnapshotParams
		_ = json.Unmarshal(params, &in)
		return n.worktreeSnapshot(ctx, in.Kind, in.Cwd, in.NameHint)
	case "tabs.close":
		return ok(n.closeTab(ctx, p.Kind, p.TabID))
	case "tabs.rename":
		return ok(n.renameTab(ctx, p.Kind, p.TabID, p.Label))
	case "terminal.unwatch":
		n.terminalUnwatch(p.SessionID)
		return ok(nil)
	case "herdr.client.open": // the web's full herdr view: herdr's own client in a PTY (fullclient.go)
		return n.fullOpen(ctx, params)
	case "session.image":
		var a struct {
			ItemID string `json:"item_id"`
		}
		_ = json.Unmarshal(params, &a)
		f, err := n.file(p.SessionID)
		if err != nil {
			return nil, n.readErr(p.SessionID, err)
		}
		n.refresh(p.SessionID, f)
		it, err := f.Full(a.ItemID)
		if err != nil {
			return nil, fmt.Errorf("session %s: %w", p.SessionID, err)
		}
		if it.Image == nil {
			return nil, fmt.Errorf("no image %s in session %s", a.ItemID, p.SessionID)
		}
		return it.Image, nil
	case "session.visualization":
		var a struct {
			ItemID string `json:"item_id"`
		}
		_ = json.Unmarshal(params, &a)
		return n.visualizationHTML(ctx, p.SessionID, a.ItemID)
	case "session.item": // one item whole: the text a page cut (full_size)
		var a struct {
			ItemID string `json:"item_id"`
		}
		_ = json.Unmarshal(params, &a)
		read := n.file
		if p.StrictRead {
			read = n.exportFile
		}
		f, err := read(p.SessionID)
		if err != nil {
			return nil, n.readErr(p.SessionID, err)
		}
		if p.StrictRead {
			if err := n.refreshExport(p.SessionID, f); err != nil {
				return nil, err
			}
		} else if err := n.refreshForPage(p.SessionID, f); err != nil && proto.PositionalItemID(a.ItemID) {
			if errors.Is(err, os.ErrNotExist) {
				return nil, n.readErr(p.SessionID, noTranscript{p.SessionID})
			}
			return nil, err
		}
		it, err := f.Full(a.ItemID)
		if errors.Is(err, transcript.ErrSourceChanged) {
			return nil, &rpc.Error{Code: codeNotFound, Message: err.Error()}
		}
		if err != nil {
			return nil, fmt.Errorf("session %s: %w", p.SessionID, err)
		}
		it.Image = nil // images come from session.image
		one := []proto.Item{it}
		n.toolViews.attach(p.SessionID, one, false, f)
		n.ttft.annotate(p.SessionID, one, false)
		f.MarkBeforeCompact(one)
		it = n.echoed(p.SessionID, f, one)[0]
		if p.StrictRead {
			return struct {
				proto.Item
				StrictRead      bool `json:"strict_read"`
				SourceTextBytes int  `json:"source_text_bytes"`
			}{it, true, len(it.Text)}, nil
		}
		return it, nil
	case proto.MethodSessionInputPreviews, proto.MethodSessionItemsWindow:
		return n.transcriptNavigation(ctx, p.SessionID, method, params)
	case "session.items":
		read := n.file
		if p.StrictRead {
			read = n.exportFile
		}
		f, err := read(p.SessionID)
		if err != nil {
			if !p.StrictRead {
				if conv, ok := strings.CutPrefix(p.SessionID, agyAgent+"-"); ok && uuidRe.MatchString(conv) {
					dir := n.agyRootFor(conv)
					if root, rerr := agyBrain(dir, conv); rerr == nil {
						defer root.Close()
						if h, _, aerr := n.agyRead(root, filepath.Join(dir, conv), conv, nil); aerr == nil {
							var ap agyPageParams
							_ = json.Unmarshal(params, &ap)
							return agyHistoryPageWith(h, ap, p.SessionID, &n.toolViews), nil
						}
					}
				}
			}
			// Nothing written yet: an empty chat; else not_found with its reason. A live Claude that has worked for long
			// with no transcript found is not one that has not written yet (transcript_missing.go).
			if !p.StrictRead && n.startingSession(p.SessionID) && !n.transcriptOverdue(p.SessionID) {
				if p.UserInputs {
					return proto.UserInputIndex{Inputs: []proto.UserInputPosition{}}, nil
				}
				page := map[string]any{"items": []proto.Item{}, "has_more": false}
				if st, ok := n.state.get(p.SessionID); ok && st.AwaitingFirstMessage && st.Pane == "" {
					// The reserved headless conversation has an empty history until its first transcript is written.
					return withSpan(page, transcript.Span{History: "unwritten:" + p.SessionID}, true), nil
				}
				return page, nil
			}
			if session, _, _ := strings.Cut(p.SessionID, subagentSep); p.BeforeSeq > 0 && !p.UserInputs && !p.StrictRead && n.knownSession(session) {
				// An older page of a session the node knows (or of its subagent): the end of its history, as before
				// #11388. Only the latest page says why there is none; released apps ask an older page again on an
				// error (#11450).
				return map[string]any{"items": []proto.Item{}, "has_more": false}, nil
			}
			return nil, n.readErr(p.SessionID, err)
		}
		if p.StrictRead {
			if err := n.refreshExport(p.SessionID, f); err != nil {
				return nil, err
			}
		} else if p.UserInputs && p.MetaOnly {
			if err := n.refreshForPage(p.SessionID, f); err != nil {
				return nil, err
			}
		} else if p.UserInputs {
			if err := n.refresh(p.SessionID, f); err != nil {
				return nil, err
			}
		} else {
			_ = n.refreshForPage(p.SessionID, f) // not behind a catch-up's pushes (#13677)
		}
		if p.UserInputs {
			if p.Highlights {
				if p.MetaOnly {
					return f.CompactUserInputsWithHighlights(ctx, p.BeforeSeq, p.PendingToolUseIDs, p.StarredItemIDs)
				}
				return f.UserInputsWithHighlights(ctx, p.BeforeSeq, p.PendingToolUseIDs, p.StarredItemIDs)
			}
			if p.MetaOnly {
				return f.CompactUserInputs(ctx, p.BeforeSeq)
			}
			return f.UserInputs(ctx, p.BeforeSeq)
		}
		// Items are kept without their image data; a caller that did not ask for lazy images (an older hub) gets it.
		// Finished subagents' results carry what they used (agent_usage.go).
		items := func(items []proto.Item) []proto.Item {
			if !p.LazyImages {
				items = f.WithImages(items)
			}
			agentUsage(f, items)
			f.MarkBeforeCompact(items)
			return nonNil(n.echoed(p.SessionID, f, items))
		}
		limit := p.Limit
		if limit <= 0 || limit > 500 {
			limit = 80
		}
		if p.ThroughSeq > 0 { // a fold being opened: the lines it stands for
			page, more, span := f.RangeSpan(p.FromSeq, p.ThroughSeq, 1000)
			page = n.applyBotmuxTurns(ctx, p.SessionID, f, page, false)
			n.toolViews.attach(p.SessionID, page, false, f)
			n.ttft.annotate(p.SessionID, page, false)
			return withSpan(map[string]any{"items": items(page), "more": more}, span, true), nil
		}
		// Pages counted back from the end fold the agent's work for callers that ask (transcript.FoldWork).
		fold := func(page []proto.Item) []proto.Item {
			page = n.applyBotmuxTurns(ctx, p.SessionID, f, page, false)
			n.toolViews.attach(p.SessionID, page, p.BeforeSeq == 0, f)
			n.ttft.annotate(p.SessionID, page, p.BeforeSeq == 0)
			activeIDs := func() []string {
				return resident.BackgroundPendingToolUseIDs(n.ccPlugins.permLedger(), n.activeAskTable(), p.SessionID)
			}
			return transcript.FoldNodePage(f, page, params, p.FoldWork, p.BeforeSeq, activeIDs)
		}
		if p.AfterSeq != nil {
			// more_after: the 500 cap cut it short; the caller asks again after the last seq (or takes the latest page).
			page, more, span := f.After(*p.AfterSeq, 500)
			page = n.applyBotmuxTurns(ctx, p.SessionID, f, page, true)
			n.toolViews.attach(p.SessionID, page, true, f)
			n.ttft.annotate(p.SessionID, page, true)
			return withSpan(map[string]any{"items": items(page), "has_more": false, "more_after": more}, span, true), nil
		}
		if p.Turns > 0 { // the phone pages by exchanges (user prompt + answer), not by rows
			page, more, span := f.PageTurns(p.BeforeSeq, min(p.Turns, 10), transcript.TurnPageRawLimit(params))
			return withSpan(map[string]any{"items": items(fold(page)), "has_more": more}, span, false), nil
		}
		page, more, span := f.Page(p.BeforeSeq, limit)
		result := withSpan(map[string]any{"items": items(fold(page)), "has_more": more}, span, p.StrictRead)
		if p.StrictRead {
			result["strict_read"] = true
		}
		return result, nil
	case "session.watch":
		// The stream outlives this request: it follows the connection (rpc.ConnContext), not the reply.
		return ok(n.watchFor(rpc.ConnContext(ctx), p.SessionID, p.SinceSeq))
	case "session.unwatch":
		n.unwatch(p.SessionID)
		return ok(nil)
	case "session.seen": // the user saw it in Persona: only a runtime keeping its own unread mark is told (runtimes_calls.go)
		return ok(nil)
	case "codex.settings":
		list, err := n.getCodexSettings()
		return map[string]any{"settings": list}, err
	case "codex.settings.set":
		var a struct {
			Key   string `json:"key"`
			Value any    `json:"value"`
		}
		if err := json.Unmarshal(params, &a); err != nil {
			return nil, err
		}
		if err := n.setCodexSetting(a.Key, a.Value); err != nil {
			return nil, err
		}
		list, err := n.getCodexSettings()
		return map[string]any{"settings": list}, err
	case "agy.settings":
		list, err := n.getAgySettings()
		return map[string]any{"settings": list}, err
	case "agy.settings.set":
		var a struct {
			Key   string `json:"key"`
			Value any    `json:"value"`
		}
		if err := json.Unmarshal(params, &a); err != nil {
			return nil, err
		}
		if err := n.setAgySetting(a.Key, a.Value); err != nil {
			return nil, err
		}
		list, err := n.getAgySettings()
		return map[string]any{"settings": list}, err
	case "omp.settings":
		list, err := n.getOmpSettings()
		return map[string]any{"settings": list}, err
	case "omp.settings.set":
		var a struct {
			Key   string `json:"key"`
			Value any    `json:"value"`
		}
		if err := json.Unmarshal(params, &a); err != nil {
			return nil, err
		}
		if err := n.setOmpSetting(a.Key, a.Value); err != nil {
			return nil, err
		}
		list, err := n.getOmpSettings()
		return map[string]any{"settings": list}, err
	case "grok.settings":
		list, err := n.getGrokSettings()
		return map[string]any{"settings": list}, err
	case "grok.settings.set":
		var a struct {
			Key   string `json:"key"`
			Value any    `json:"value"`
		}
		if err := json.Unmarshal(params, &a); err != nil {
			return nil, err
		}
		if err := n.setGrokSetting(a.Key, a.Value); err != nil {
			return nil, err
		}
		list, err := n.getGrokSettings()
		return map[string]any{"settings": list}, err
	case "claude.dirs.list": // every config directory the node knows, blocked ones too (claudedirs.go)
		return map[string]any{"dirs": n.listClaudeDirs()}, nil
	case "claude.settings", "claude.settings.set":
		var a struct {
			Key    string `json:"key"`
			Value  any    `json:"value"`
			Locale string `json:"locale"`
		}
		if len(params) > 0 {
			if err := json.Unmarshal(params, &a); err != nil {
				return nil, err
			}
		}
		if method == "claude.settings.set" {
			if err := n.setClaudeSetting(a.Key, a.Value); err != nil {
				return nil, err
			}
		}
		list, err := n.getClaudeSettings(i18n.Resolve(a.Locale))
		return map[string]any{"settings": list}, err
	case methodFileUploadBegin, methodFileUploadChunk, methodFileUploadEnd, methodFileUploadAbort:
		return n.uploadCall(method, params)
	case methodFileRename, methodFileMove, methodFileTrash, methodFileRestore:
		return n.fileEditCall(method, params)
	case methodFileMkdir, methodFileWrite, methodFileZip, methodFileCopy, methodFileChmod, methodFileOperation: // new folders, text files, zips, copies, permissions and their progress (filemake.go, filecopy.go)
		return n.fileMake(ctx, method, params)
	case "health.reports.list", "health.reports.delete":
		return n.healthReportsCall(method, params)
	case methodFileChunk:
		var chunk proto.FileChunkRequest
		if err := json.Unmarshal(params, &chunk); err != nil {
			return nil, err
		}
		return n.readFileChunk(chunk)
	case proto.MethodMachineFilesRoots, proto.MethodMachineFilesList, proto.MethodMachineFilesPreview,
		proto.MethodMachineFilesTail, proto.MethodMachineFilesChunk,
		proto.MethodMachineFilesWrite, proto.MethodMachineFilesCreate,
		proto.MethodMachineFilesRename, proto.MethodMachineFilesDelete,
		proto.MethodMachineFilesUploadBegin, proto.MethodMachineFilesUploadChunk,
		proto.MethodMachineFilesUploadEnd, proto.MethodMachineFilesUploadAbort:
		return n.handleMachineFiles(ctx, method, params)
	case methodGitBlob:
		var b proto.GitBlobRequest
		if err := json.Unmarshal(params, &b); err != nil {
			return nil, err
		}
		return n.gitBlob(ctx, b)
	case methodFileConvert:
		var c proto.FileConvertRequest
		if err := json.Unmarshal(params, &c); err != nil {
			return nil, err
		}
		return n.convertFile(ctx, c)
	case methodFileThumb:
		var t proto.FileThumbRequest
		if err := json.Unmarshal(params, &t); err != nil {
			return nil, err
		}
		return n.fileThumb(ctx, t)
	case methodFileRead:
		var in fileReadParams
		if err := json.Unmarshal(params, &in); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		fc, err := n.readFile(in.Path, in.Cwd, in.Offset, in.Stream)
		return fc, readMissing(err)
	case "port.dial":
		return n.portDial(ctx, params)
	case "screen.dial", "screen.phone": // the screen-share module's per-node methods (screenport.ScreenMethod)
		return n.screenMethod(ctx, method, params)
	case "port.probe":
		return n.portProbeRPC(ctx, params)
	case methodPreviewServers: // a session folder's dev servers, from its .claude/launch.json (preview_launch.go)
		return previewlocal.Servers(ctx, params)
	case methodPreviewStart: // run one of them in a new terminal tab, after the user confirmed its command
		return previewlocal.Start(ctx, params, panePrefix, n.previewTerminal, n.refreshPreview)
	case methodPreviewOpen: // a headless browser tab on a port of this computer, on a stream (preview.go)
		return n.preview.Open(ctx, params, n.streams, n.logf)
	case methodFsStat: // detail: the Info sheet (files_info.go)
		var in fsStatParams
		if err := json.Unmarshal(params, &in); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return map[string]any{"stats": n.statPaths(in.Paths, in.Cwd, in.Detail)}, nil
	case "space.rename":
		name, err := n.renameSpace(ctx, p.WorkspaceID, p.Name)
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "name": name}, nil
	case methodWorktreeRename: // its refusals in the request's language (the hub sends it)
		var in worktreeRenameParams
		if err := json.Unmarshal(params, &in); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return ok(n.renameWorktree(worktreeComposerContext(ctx, params), in.Kind, in.WorkspaceID, in.Name))
	case "session.rename":
		return ok(n.renameSession(ctx, p.SessionID, p.TabName, p.Title))
	case assistantwire.DeviceSessionRenameTabIfCurrent:
		if p.TabName == nil || strings.TrimSpace(*p.TabName) == "" || p.ExpectedTabName == "" {
			return nil, fmt.Errorf("current and new tab names are required")
		}
		return ok(n.renameObservedTab(ctx, p.SessionID, p.TabID, p.ExpectedTabName, *p.TabName))
	case "todo.sync_session_tokens":
		var in struct {
			Tokens map[string]map[string]string `json:"tokens"`
		}
		if err := json.Unmarshal(params, &in); err != nil {
			return nil, err
		}
		return ok(n.syncTodoTokens(ctx, in.Tokens))
	case methodFsList, methodFsTaskList:
		var in fsListParams
		if err := json.Unmarshal(params, &in); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		list := n.listDir
		if method == methodFsTaskList {
			list = n.listTaskDir
		}
		res, err := list(in.Path, in.Cwd)
		return res, readMissing(err)
	case methodFsFind: // every file under cwd, for the web palette's file search (files_find.go)
		var in fsFindParams
		if err := json.Unmarshal(params, &in); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return n.findFiles(ctx, in.Cwd, in.Limit)
	case devicewire.KnowledgeSearch:
		var in devicewire.KnowledgeSearchRequest
		if err := json.Unmarshal(params, &in); err != nil {
			return nil, err
		}
		return n.searchKnowledge(ctx, in)
	case devicewire.KnowledgeRead:
		var in devicewire.KnowledgeReadRequest
		if err := json.Unmarshal(params, &in); err != nil {
			return nil, err
		}
		return n.readKnowledge(in)
	case methodFsWatch: // the folders and Git directories the web panels have open (fswatch.go)
		return n.fsWatch(params)
	case methodGitStatus:
		var in gitStatusParams
		if err := json.Unmarshal(params, &in); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		if in.IdentityOnly {
			return n.gitIdentity(ctx, in.Cwd)
		}
		return n.gitStatus(ctx, in.Cwd)
	case methodGitPull:
		var in gitCwdParams
		if err := json.Unmarshal(params, &in); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return n.gitPull(ctx, in.Cwd)
	case methodGitDiff:
		var in gitDiffParams
		if err := json.Unmarshal(params, &in); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return n.gitDiff(ctx, in.Cwd, in.Path, in.Staged)
	case methodGitShow:
		var in gitShowParams
		if err := json.Unmarshal(params, &in); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return n.gitShow(ctx, in.Cwd, in.Hash)
	case methodGitReview: // every file a scope changed, with its hunks, for the web's Review panel (gitreview.go)
		var rv proto.GitReviewRequest
		if err := json.Unmarshal(params, &rv); err != nil {
			return nil, err
		}
		return n.gitReview(ctx, rv)
	case methodGitLog:
		var in gitLogParams
		if err := json.Unmarshal(params, &in); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		list, err := n.gitLog(ctx, in.Cwd, in.Skip, in.Limit)
		return map[string]any{"commits": list}, err
	case methodGitStage, methodGitCommit, methodGitPush, methodGitBranches, methodGitSwitch, methodGitStash, methodGitPR, methodGitPRCreate, methodGitPRMerge:
		return n.gitWrite(ctx, method, params) // the Git panel's writes and pull request (gitwrite.go, gitpr.go)
	case "skills.import":
		return n.importSkill(ctx, params)
	case "skills.list": // the skills the assistant gets on this machine (docs/operations/hub-update.md "Skills move out of the binary")
		var catalog struct {
			skillCatalogRequest
			Catalog bool `json:"catalog"`
		}
		if err := json.Unmarshal(params, &catalog); err != nil {
			return nil, err
		}
		if catalog.Catalog {
			return n.skillCatalog(ctx, catalog.skillCatalogRequest)
		}
		cwd := p.Cwd
		if cwd == "" {
			cwd = n.assistantDirOf(".persona/assistant")
			key := assistantPrepareDir(cwd)
			n.mu.Lock()
			// Older callers omit cwd; keep discovery for a sole non-default assistant.
			if _, prepared := n.assistantPrepared[key]; !prepared && len(n.assistantPrepared) == 1 {
				for dir := range n.assistantPrepared {
					cwd = dir
				}
			}
			n.mu.Unlock()
		}
		return map[string]any{"skills": assistantskills.List(assistantskills.UserDir(), n.skillSelection(cwd))}, nil
	case "assistant.prepare":
		var a struct {
			Dir               string                             `json:"dir"`
			MCPMounts         assistantwire.AssistantMCPMounts   `json:"mcp_mounts"`
			PinnedSkills      assistantwire.PinnedSkillSelection `json:"pinned_skills"`
			ClaudeMD          string                             `json:"claude_md"`
			WorkGuideMD       string                             `json:"work_guide_md"`
			WorkGuideFeatures nodeproto.WorkGuideFeatures        `json:"work_guide_features"`
			ViewsGuideMD      string                             `json:"views_guide_md"`
			SettingsV2        *bool                              `json:"settings_v2"`
			// NonClaude carries runtime-neutral instructions.
			NonClaude nodeproto.AssistantInstructionVariants `json:"non_claude_instructions"`
			// ExtensionInstructionsIndex carries opt-in indexed extension instructions and managed reference files.
			ExtensionInstructionsIndex *nodeproto.ExtensionInstructionsIndex `json:"extension_instructions_index,omitempty"`
			// Connectors are the hub's signed in: the built-in skills that need one go in the directory (Requires).
			Connectors []string `json:"connectors"`
			// CLIs are their command lines (name → connector id), on the assistant's PATH (node/clicall.go).
			CLIs map[string]string `json:"clis"`
			// PluginSkills are the hub's plugins' skills (nil from a hub without plugins: those kept stay).
			PluginSkills []assistantskills.PluginSkill `json:"plugin_skills"`
			// DenyDirs are the directories (relative to HOME, as Dir) of the tracks the assistant's other
			// conversations' Read and Edit are denied, each with its track's slug (nodeproto.DenyDirs, healthdeny.go);
			// nil from a manager that does not send them: the list kept stays.
			DenyDirs []denyDir `json:"deny_dirs"`
			// Space names a track's own directory (nodeproto.TrackSpaces, node/assistant/space.go); nil for the
			// assistant's and the health space's.
			Space *nodeassistant.SpacePrepare `json:"space"`
			// TrackKind is the kind of the directory's track (orchestration for the assistant's own), which its
			// processes get as PERSONA_TRACK_KIND (track_kind_env.go); "" from a manager that does not say it.
			TrackKind string `json:"track_kind"`
			// Categories are the default information categories of the directory's track ([] for general), which its
			// processes get as PERSONA_CATEGORIES (categories_env.go); nil from a manager that does not say them.
			Categories *[]string `json:"categories"`
			// PromptProfile is "direct" for the manager's direct prompt profile (direct_prompt.go); "" is standard.
			// SupervisionReference carries the complete policy for direct and slim guided main conversations.
			PromptProfile        string `json:"prompt_profile"`
			SupervisionReference string `json:"supervision_reference"`
		}
		if err := json.Unmarshal(params, &a); err != nil || a.Dir == "" || strings.Contains(a.Dir, "..") {
			return nil, fmt.Errorf("bad assistant dir")
		}
		if a.DenyDirs != nil {
			n.setDenyDirs(a.Dir, a.DenyDirs)
		}
		dir, err := n.preparedDir(a.Dir)
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		fullClaudeMD := a.ClaudeMD
		fullNonClaudeMD := a.NonClaude.Full
		nonClaudeMD := a.NonClaude.Full
		compactViews := false
		n.assistantState.assistantSkillsMu.Lock()
		defer n.assistantState.assistantSkillsMu.Unlock()
		if a.Space == nil {
			if idx := a.ExtensionInstructionsIndex; idx != nil && len(idx.Guides) > 0 {
				if err := nodeassistant.SyncExtensionGuideFiles(dir, idx.Guides); err != nil {
					n.logger.Printf("assistant: extension guides fallback to inline: %v", err)
				} else {
					if idx.ClaudeMD != "" {
						a.ClaudeMD = idx.ClaudeMD
					}
					if idx.WorkGuideMD != "" {
						a.WorkGuideMD = idx.WorkGuideMD
					}
					if idx.ViewsGuideMD != "" {
						a.ViewsGuideMD = idx.ViewsGuideMD
					}
					if idx.NonClaude.Full != "" {
						a.NonClaude = idx.NonClaude
						nonClaudeMD = a.NonClaude.Full
					}
				}
			} else if err := nodeassistant.SyncExtensionGuideFiles(dir, nil); err != nil {
				n.logger.Printf("assistant: cleanup extension guides: %v", err)
			}
		}
		// Before every message: a connector signed out since the last one takes its skill (and tg) away.
		key := assistantPrepareDir(dir)
		var prepCats string
		var prepCatsKnown bool
		if a.Categories != nil {
			prepCats, prepCatsKnown = categoriesValue(*a.Categories)
		}
		n.mu.Lock()
		if n.assistantPrepared == nil {
			n.assistantPrepared = map[string]assistantPrepareState{}
		}
		var guidedReference string
		if a.Space == nil {
			guidedReference = a.SupervisionReference
		}
		n.assistantPrepared[key] = assistantPrepareState{connectors: a.Connectors, clis: a.CLIs, workGuide: a.WorkGuideMD != "", workGuideFeatures: a.WorkGuideFeatures,
			guidedReference: guidedReference,
			settingsSkill:   a.SettingsV2 == nil || *a.SettingsV2,
			trackKind:       trackKindValue(a.TrackKind), categories: prepCats, categoriesKnown: prepCatsKnown, mcpMounts: a.MCPMounts,
			direct: a.Space == nil && a.PromptProfile == nodekit.PromptProfileDirect}
		n.mu.Unlock()
		var need []string
		if a.PluginSkills != nil {
			var err error
			if need, err = assistantskills.ApplyPlugins(assistantskills.PluginDir(), a.PluginSkills); err != nil {
				n.logger.Printf("assistant: plugin skills: %v", err)
			}
		}
		if err := n.syncAssistantSkills(dir); err != nil {
			n.logger.Printf("assistant: skills: %v", err)
		} else {
			workReady := a.WorkGuideMD != "" && assistantskills.WorkGuideReady(dir)
			switch {
			case a.ViewsGuideMD != "" && assistantskills.ViewsGuideReady(dir) && (a.WorkGuideMD == "" || workReady):
				// This is the final compact form: if work guidance was requested, its skill is ready too.
				a.ClaudeMD = a.ViewsGuideMD
				nonClaudeMD = cmp.Or(a.NonClaude.Views, nonClaudeMD)
				compactViews = true
			case workReady:
				// Keep the complete view procedure until its own managed skill is ready.
				a.ClaudeMD = a.WorkGuideMD
				nonClaudeMD = cmp.Or(a.NonClaude.WorkGuide, nonClaudeMD)
			}
		}
		if section, _ := assistantskills.PinnedSection(a.PinnedSkills, n.skillSelection(dir)); section != "" {
			for _, instructions := range []*string{&a.ClaudeMD, &fullClaudeMD, &nonClaudeMD, &fullNonClaudeMD} {
				if *instructions != "" {
					*instructions += section
				}
			}
		}
		if a.Space != nil {
			spaceMD, err := nodeassistant.PrepareSpaceDir(dir, *a.Space)
			if err != nil {
				return nil, err
			}
			md := []byte(nodeassistant.SpaceInstructions(a.ClaudeMD, spaceMD))
			for _, name := range []string{"CLAUDE.md", "AGENTS.md"} {
				if err := nodeassistant.WriteIfChanged(filepath.Join(dir, name), md); err != nil {
					return nil, err
				}
			}
			return map[string]any{"cwd": dir, "plugin_skills_need": need, "space_md_digest": spacedocadapt.Read(spaceMD).Digest}, nil
		}
		// Keep the complete source beside compact instructions. A later per-send skill sync can revoke readiness;
		// assistantRuntimeSkills restores these bytes instead of leaving a compact prompt with a personal guide.
		mode := nodeassistant.AssistantInstructionModeFull
		if compactViews {
			mode = nodeassistant.AssistantInstructionModeViews
		}
		if err := nodeassistant.WriteIfChanged(filepath.Join(dir, nodeassistant.AssistantInstructionFallback), []byte(fullClaudeMD)); err != nil {
			return nil, err
		}
		nonClaudeFallback := filepath.Join(dir, nodeassistant.AssistantNonClaudeFallback)
		if fullNonClaudeMD != "" {
			if err := nodeassistant.WriteIfChanged(nonClaudeFallback, []byte(fullNonClaudeMD)); err != nil {
				return nil, err
			}
		} else if err := os.Remove(nonClaudeFallback); err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		if err := nodeassistant.WriteIfChanged(filepath.Join(dir, nodeassistant.AssistantInstructionMode), []byte(mode)); err != nil {
			return nil, err
		}
		if err := nodekit.WriteSupervisionReference(dir, a.PromptProfile, a.SupervisionReference, nodeassistant.WriteIfChanged); err != nil {
			if guidedReference == "" {
				return nil, err
			}
			n.logf("assistant: guided supervision reference unavailable, keeping inline instructions: %v", err)
		}
		if err := nodeassistant.WriteAssistantInstructionFiles(dir, a.ClaudeMD, nonClaudeMD); err != nil {
			return nil, err
		}
		return map[string]any{"cwd": dir, "plugin_skills_need": need}, nil
	case "session.info":
		if p.CheckStopped && !hasRoute && validID(p.SessionID) {
			return n.sessionStopCheck(ctx, p.SessionID)
		}
		return n.sessionInfo(ctx, p.SessionID)
	case proto.MethodSessionSwarm:
		return n.sessionSwarm(ctx, p.SessionID, params)
	case "session.queue.edit":
		var a struct {
			Keep []int `json:"keep"`
		}
		_ = json.Unmarshal(params, &a)
		if n.isAssistantSession(p.SessionID) { // a Persona conversation's queue is claude's, over stream-json (#4342)
			return n.assistantEditQueue(ctx, p.SessionID, a.Keep)
		}
		queue, err := n.editQueue(ctx, p.SessionID, a.Keep)
		return map[string]any{"queue": queue}, err
	case "session.queue.send_now": // #6088
		send := n.sendQueuedNow
		if n.isAssistantSession(p.SessionID) {
			send = n.assistantSendNow // #4342
		}
		if err := send(ctx, p.SessionID); err != nil {
			n.reconcileNothingQueued(nil, "", 0, err)
			return nil, err
		}
		return map[string]any{"sent": true}, nil
	case "workspace.close":
		if p.Host == host.Orca {
			return n.closeOrcaTaskSpace(ctx, p.TaskID, p.WorkspaceID)
		}
		return n.closeTaskSpace(ctx, p.TaskID, p.WorkspaceID)
	case "assistant.cache_clear":
		var policy struct {
			Enabled *bool `json:"cache_keepalive_enabled"`
		}
		if err := json.Unmarshal(params, &policy); err == nil && policy.Enabled != nil {
			n.cacheWarmPool().setCacheWarmEnabled(*policy.Enabled)
		}
		n.forgetCacheWarm(p.SessionID)
		return ok(nil)
	case "session.close":
		n.forgetCacheWarm(p.SessionID)
		var closeParams struct {
			Force bool `json:"force"`
			// TerminalToken: the user confirmed closing what a refusal said the stopped Agent's terminal holds now
			// (its close_token, close_occupant.go, #22965).
			TerminalToken string `json:"terminal_token"`
		}
		_ = json.Unmarshal(params, &closeParams)
		if closeParams.Force {
			if n.isAssistantSession(p.SessionID) || n.runtimeAssistant(p.SessionID) || !n.waitsOnUser(ctx, p.SessionID) {
				return nil, refusal("agent_busy", "the Agent is no longer waiting for confirmation", nil)
			}
		}
		if n.runtimeAssistant(p.SessionID) { // the runtime keeps the conversation; a running turn stops, as a process would
			n.runtimes.revokeOriginStartsForSession(nil, p.SessionID)
			n.runtimes.revokeGuestStartsForSession(nil, p.SessionID)
			if h, _, _ := n.runtimes.belongs(p.SessionID); h != nil && h.id() == cursor.ECursorACPRuntimeID {
				return ok(n.closeCursorACPAssistantSession(ctx, h, p.SessionID))
			} else if n.isCursorACPSession(p.SessionID) {
				if ch := n.cursorACPRuntime(); ch != nil {
					return ok(n.closeCursorACPAssistantSession(ctx, ch, p.SessionID))
				}
			}
			if s, _, listed := n.runtimes.rowOf(p.SessionID); listed && s.Status == proto.StatusWorking {
				_ = n.assistantInterruptRuntime(ctx, p.SessionID)
			}
			return ok(nil)
		}
		if n.isAssistantSession(p.SessionID) {
			defer n.execution().Writes().Take(p.SessionID)()
			if err := n.stopTUIInputs(p.SessionID); err != nil {
				return nil, err
			}
			n.forgetCacheWarm(p.SessionID)
			n.cancelAssistantRecovery(p.SessionID)
			n.stopAssistantProcessAndForgetTasks(p.SessionID)
			return ok(nil)
		}
		release := n.execution().Recovery().Take(p.SessionID)
		defer release()
		unlock := n.execution().Writes().Take(p.SessionID)
		defer unlock()
		return ok(n.close(withCloseTerminalToken(ctx, closeParams.TerminalToken), p.SessionID))
	case "session.archive_guarded":
		return nil, refusal("unsupported", "session does not support guarded retirement archive", nil)
	case "session.archive", "session.unarchive": // the tool's own archive (archive.go); a runtime's answers above
		if method == "session.archive" {
			n.forgetCacheWarm(p.SessionID)
		}
		return n.nativeArchive(ctx, p.SessionID, method == "session.archive")
	}
	return n.legacyBuiltinCall(ctx, method, params)
}

func ok(err error) (any, error) { return nodekit.OK(err) }

// sessionInfo is session.info for a session with a transcript here: what the transcript says (counts, model, version,
// branch), its launcher, and the modes it runs with now.
func (n *Node) sessionInfo(ctx context.Context, id string) (map[string]any, error) {
	desktopDeleted := func(path string, missing bool, fallback error) error {
		return nodekit.DesktopSessionDeletedError(path, missing, func(written time.Time, hasTime bool) bool {
			n.mu.Lock()
			kept, forked := n.kept[id], n.forked[id]
			n.mu.Unlock()
			x := readClaudeDesktopIndex(n.home)
			return hasTime && x.DeletedTranscript(id, written, kept, forked) || !hasTime && x.DeletedExplicit(id, kept, forked)
		}, func() error { return n.readErr(id, fallback) })
	}
	f, err := n.file(id)
	if err != nil {
		if src, ok := n.codexSource(id); ok {
			model, effort := "", ""
			if c, t, driven := n.codexEffortThread(id); driven {
				model = n.codexModelNow(id, c, t, "")
				effort = n.codexEffortNow(id, c, t, "")
			} else if codexDesktopChat(src) {
				var row proto.Session
				row.SessionID = id
				n.codexDesktopEffortRow(&row, src, quickMeta{})
				model, effort = row.Model, row.Effort
			}
			return nodekit.CodexUnavailableSessionInfo(id, src.thread, model, effort, n.effectiveStopCause(id)), nil
		}
		var nt noTranscript
		if errors.As(err, &nt) {
			return nil, desktopDeleted("", true, err)
		}
		return nil, n.readErr(id, err)
	}
	if err := n.refresh(id, f); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, desktopDeleted("", true, noTranscript{id})
		}
		return nil, err
	}
	m := f.Meta()
	if !m.Codex && m.Surface == transcript.SurfaceDesktop {
		if err := desktopDeleted(f.Where(), false, noTranscript{id}); err != nil {
			return nil, err
		}
	}
	st, _ := n.state.get(id)
	if st.Launcher == "" {
		st.Launcher = n.inferLauncher(id)
	}
	model := n.shownModel(id, m.Model)
	mode, effort := n.modesOf(id)
	if c, t, driven := n.codexEffortThread(id); driven {
		model = n.codexModelNow(id, c, t, m.Model)
		effort = n.codexEffortNow(id, c, t, m.Effort) // what the app-server runs it with (codex_effort.go)
	} else if src, ok := n.codexSource(id); ok && codexDesktopChat(src) {
		var row proto.Session
		row.SessionID, row.Model = id, m.Model
		n.codexDesktopEffortRow(&row, src, n.metaOf(id))
		model, effort = row.Model, row.Effort
	}
	assistant := n.isAssistantSession(id)
	if pane, err := n.paneFor(ctx, id); err == nil && !assistant {
		if screen, err := n.readPane(ctx, pane, "visible", 60); err == nil && tuiMode(screen) != "" {
			mode = tuiMode(screen) // shift+tab in the terminal shows up in the transcript only with the next prompt
		}
	}
	path := f.Where()
	cwd := m.Cwd // an agent's latest directory
	if assistant {
		cwd = n.assistantCwd(id, path, cwd) // a conversation's own, where it started (#2368)
	}
	return nodekit.SessionInfoMap(id, path, cwd, model, st.Launcher, mode, effort, m, assistant,
		n.effectiveStopCause(id), st.TaskID, st.WorkspaceID, st.WorkspaceLabel), nil
}

// assistantCwd is the directory assistant conversation id runs in: its running process's, else where it started as
// its record or its transcript at path says it (assistantHome over the quick meta), else latest, its transcript's
// latest directory. Not where the model's last `cd` left the shell (#2368).
func (n *Node) assistantCwd(id, path, latest string) string {
	n.mu.Lock()
	p := n.processes.Session(id)
	n.mu.Unlock()
	if p != nil && p.cwd != "" {
		return p.cwd
	}
	cwd := latest
	if fi, err := os.Stat(path); err == nil {
		cwd = firstNonEmpty(n.meta(path, fi).cwd, latest)
	}
	return n.assistantHome(id, cwd)
}

// withSpan writes a transcript.Span's history, to_seq, next_before_seq and continuation-only from_seq.
func withSpan(m map[string]any, sp transcript.Span, continues bool) map[string]any {
	sp.WritePosition(m, continues)
	return m
}

func nonNil(items []proto.Item) []proto.Item { return nodekit.NonNilItems(items) }

func managedUser(method, launcher, name string) string {
	return nodekit.ManagedUser(method, launcher, name)
}

func (n *Node) info(ctx context.Context) proto.NodeInfo {
	choice := n.engineChoice()
	host, _ := os.Hostname()
	hv := n.herdrVersion(ctx)
	canUpdate, updateReason := n.updater.Capability()
	running, runningKnown := n.herdrRunning(ctx)
	before, reattached := n.runnerCounts()
	return proto.NodeInfo{
		Protocol:           nodeproto.Version,
		Program:            n.Program,
		Edition:            nodeproto.Edition(n.Edition.Marker()), // left out by a full build
		Executable:         cmp.Or(n.exe, n.bin),                  // the update target: the file, never a link to it
		ProtocolMin:        nodeproto.MinManagerVersion,
		Capabilities:       n.capabilities(), // secret_env only from a resident node (secretenv.go)
		NodeUpdate:         canUpdate,
		NodeUpdateReason:   updateReason,
		UpdateManagedBy:    n.updateManagedBy(),
		UpdateDraining:     n.reload.UpdateDraining(),
		ModelConfiguration: true,
		Hostname:           host,
		OS:                 runtime.GOOS,
		Arch:               runtime.GOARCH,
		Home:               n.home,
		HomeReal:           realHome(n.home),
		DataDir:            n.dir,
		HerdrVersion:       hv,
		HerdrRunning:       running,
		HerdrRunningKnown:  runningKnown,
		ClaudeVersion:      n.claudeV.set(claudeVersionOf(ctx)),
		Version:            n.Version,
		System:             n.system(ctx),
		Engine:             n.engine(),
		Engines:            n.engRep.said(n.engines(ctx, hv)),
		EngineHosts:        &choice, // this node takes sets in engine.use (the hub then sends it hosts and default)
		MachineUID:         n.uid,
		BuiltinPrograms:    builtinProgramsInfo(),
		BuiltinHandoffs:    builtinHandoffsInfo(),
		Clipboard:          clipshare.Support(),
		ClaudePlugin:       n.claudePluginStatus(),
		Instance:           processInstance(),
		Runners:            n.runnerInventory(), // runner_handover.go: the resident keeper's runner inventory
		RunnersBefore:      before,
		RunnersReattached:  reattached,
		Handover:           n.handoverReport(), // runner_handover.go: reported with session_host_v1
		Signing:            n.signingInfo(ctx), // darwin code-signing state for the signing-setup offer (#21415); nil off macOS
	}
}

// herdrRunning says whether classic herdr's server answers on this machine, and whether the node can tell at all: a
// machine driving Herdr App's herdr-core has no classic socket, so nothing is claimed about it (herdrstart.go).
func (n *Node) herdrRunning(ctx context.Context) (running, known bool) {
	h, ok := n.hosts.Get(host.Herdr).(*herdrHost)
	if !ok || h.c == nil {
		return false, false
	}
	return herdrProbe(ctx, h.c.Socket)
}

func claudeVersion(ctx context.Context) string {
	v, _ := claudeProbe(ctx)
	return v
}

func claudeProbe(ctx context.Context) (version string, missing bool) {
	return nodekit.ClaudeProbe(ctx, func(c context.Context) ([]byte, error) {
		cmd := loginShell(c, localClaudeVersionCommand())
		killGroupOnCancel(cmd) // and does not wait on for a child that keeps the output open
		return cmd.Output()
	}, claude.ProbeResult)
}

func parseClaudeVersion(out string) string { return nodekit.ParseClaudeVersion(out) }

func (n *Node) sessionBoundaryConstraints(id string) *proto.BoundaryConstraints {
	if n == nil || n.state == nil {
		return nil
	}
	return n.state.boundaryConstraints(n.canonicalAssistantSession(id))
}
func (n *Node) hasSessionBoundaryConstraints(id string) bool {
	return n.sessionBoundaryConstraints(id).Active()
}
func (n *Node) applySessionBoundaryConstraints(id string, bc *proto.BoundaryConstraints) {
	if n != nil && n.state != nil && bc.Active() {
		if sid := n.canonicalAssistantSession(id); sid != "" {
			n.state.setBoundaryConstraints(sid, bc)
		}
	}
}
func (n *Node) sessionContentTaint(id string) *proto.ContentTaint {
	if n == nil || n.state == nil {
		return nil
	}
	return n.state.contentTaint(n.canonicalAssistantSession(id))
}
func (n *Node) hasSessionContentTaint(id string) bool { return n.sessionContentTaint(id).Active() }
func (n *Node) taintEnforcesSession(id string) bool {
	return n.hasSessionContentTaint(id) && n.policy.TaintPivot().Mode() == proto.TaintExecPolicyEnforce
}
func (n *Node) applySessionContentTaint(id string, ct *proto.ContentTaint, clear bool) {
	if n == nil || n.state == nil {
		return
	}
	sid := n.canonicalAssistantSession(id)
	if sid == "" {
		return
	}
	n.state.setContentTaint(sid, ct, clear && !ct.Active())
	if clear && !ct.Active() {
		if ev, ok := n.policy.TaintPivot().ClearSession(sid); ok && n.peer != nil {
			_ = n.peer.Notify(proto.EventTaintPivot, ev)
		}
	}
}
func (n *Node) taintPivotOutcome(ctx context.Context, sid, cwd, command, permMode string, ix proto.Interaction) (larkCheckOutcome, bool, error) {
	var notify func(proto.TaintPivotEvent)
	if n.peer != nil {
		notify = func(ev proto.TaintPivotEvent) { _ = n.peer.Notify(proto.EventTaintPivot, ev) }
	}
	dec, reason, card, pending, handled, err := actionbatchgate.EvaluateTaintPivot(ctx, n.policy.TaintPivot(), n.sessionContentTaint(sid), n.canonicalAssistantSession(sid), cwd, command, permMode, n.state != nil && n.isAssistantSession(sid), n.peer != nil, ix, func() string { return "ix_" + randHex(6) }, notify, n.ask)
	return larkCheckOutcome{decision: dec, reason: reason, card: card, pending: pending}, handled, err
}

func (n *Node) lookupStopLossSession(sid string) (wf, dir, launcher, model string) {
	if n.state != nil {
		if st, ok := n.state.get(sid); ok {
			if st.TaskID != "" {
				wf = "todo:" + st.TaskID
			}
			launcher, model = st.Launcher, st.Model
		}
	}
	return wf, dir, launcher, model
}
func (n *Node) stopLossTarget(sid, launcher, model string) stoploss.Target {
	wf, dir, stL, stM := n.lookupStopLossSession(sid)
	return stoploss.NewTarget().WithSession(sid).WithWorkflow(wf).WithDirection(dir).WithLauncher(cmp.Or(launcher, stL)).WithModel(cmp.Or(model, stM))
}
func (n *Node) stopLossProtected(id string) bool {
	return n.activeAskTable().Active(id) || n.hasPendingInteraction(id) || n.waitsForInput(id) || n.ccPlugins.hasActivePermission(id)
}
func (n *Node) interruptStopLossMatches() []string {
	n.mu.Lock()
	var active [][2]string
	for _, p := range n.processes.Keys() {
		if p != nil && p.id != "" {
			active = append(active, [2]string{p.id, p.launcher})
		}
	}
	n.mu.Unlock()
	var rtSessions []proto.Session
	if n.runtimes != nil {
		rtSessions = n.runtimes.appendSessions(nil)
	}
	return n.stopLoss.SweepAndInterrupt(active, rtSessions, n.lookupStopLossSession, n.stopLossProtected, n.assistantInterrupt, func(id string) error {
		ictx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return n.assistantInterruptRuntime(ictx, id)
	})
}
func interactiveShell() (string, error) {
	return nodekit.InteractiveShell(windowsLoginShell, loginShellProgram)
}
func loginShell(ctx context.Context, script string) *exec.Cmd {
	return nodekit.LoginShellCmd(ctx, script, windowsLoginShell, powerShellProcessScript, loginShellProgram, shellFlag)
}

func marshalJSON(v any) ([]byte, error) { return json.MarshalIndent(v, "", "  ") }

// writeFileAtomic replaces path whole with b (writeAtomic).
func writeFileAtomic(path string, b []byte) error { return writeAtomic(path, bytes.NewReader(b)) }

func writeAtomic(path string, r io.Reader) error { return localpath.WriteAtomic(path, r) }

func shellQuote(s string) string { return osproc.ShellQuote(s) }

// herdrVersion is the herdr host's version ("" without one): node.info's herdr_version.
func (n *Node) herdrVersion(ctx context.Context) string {
	if h := n.hosts.Get(host.Herdr); h != nil {
		return h.Version(ctx)
	}
	return ""
}

var sleepCtx = hooks.SleepContext

func (n *Node) privateChat(id string) focusbox.Client {
	src, ok := n.codexSource(id)
	return focusbox.NewClient(id, src.home, src.thread, ok,
		func() bool {
			return n.sessionScope == nil && !n.codexBlocked(id) && rolloutUUID(src.thread) && codexDesktopChat(src)
		},
		func() bool { return n.hasSessionContentTaint(id) }).
		WithHistory(codexHistoryDBPath, readSQLiteJSON).
		WithQueue(func() string {
			if !codexDesktopChat(codexSource{home: src.home, thread: src.thread, path: rolloutPath(src.home, src.thread)}) {
				return ""
			}
			return codexDesktopQueueCLI(src.home)
		},
			func(ctx context.Context) bool { return n.codexDesktopQueuePaused(ctx, src) },
			func(ctx context.Context, cli string) (focusbox.Call, func(), error) {
				s, err := startCodexStdio(ctx, cli, src.home, os.TempDir())
				if err != nil {
					return nil, nil, err
				}
				return s.call, func() { s.close() }, nil
			})
}

func (n *Node) focusHold(method, id, text string, o sendOpts, unsupported bool, params []byte) (any, bool, error) {
	if os.Getenv("PERSONA_FOCUS_LAB_DIR") == "" {
		return nil, false, nil
	}
	if focusbox.Available {
		state, handled, err := n.privateChat(id).Intercept(o.ClientMsgID, text, func() bool {
			return method == "session.send" && o.OwnerInput && ownerInputExact(params) && !unsupported && !o.Steer && !o.CompactIfFull && !o.SwitchNow && !o.ApplySwitch && o.RelayFrom == "" && o.OnceID == ""
		})
		if !handled {
			return nil, false, nil
		}
		if err == nil && state == "unknown" {
			return nil, true, uncertain(errors.New("Previous attempt unconfirmed. Check the private outbox before continuing."))
		}
		if err == nil && state != "cancelled" {
			return map[string]any{"ok": true, "focus_state": state, "waits_on_computer": state == "held", "queued": state == "queued"}, true, nil
		}
	}
	return nil, true, refusal("codex_read_only", "Private outbox unavailable or unsupported request. Nothing submitted.", nil)
}
