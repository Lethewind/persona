package assistant

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/a2ahop"
	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/agentnaming"
	"github.com/nwverse/persona/server/internal/assistant/agentswitch"
	"github.com/nwverse/persona/server/internal/assistant/aisearch"
	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/autopull"
	"github.com/nwverse/persona/server/internal/assistant/bgjob"
	"github.com/nwverse/persona/server/internal/assistant/briefingadapt"
	"github.com/nwverse/persona/server/internal/assistant/cardburst"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/checkpointfork"
	"github.com/nwverse/persona/server/internal/assistant/clubagentread"
	"github.com/nwverse/persona/server/internal/assistant/commandgate"
	"github.com/nwverse/persona/server/internal/assistant/convattention"
	"github.com/nwverse/persona/server/internal/assistant/conversation/archive"
	channelbook "github.com/nwverse/persona/server/internal/assistant/conversation/channels"
	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/conversation/mainchat"
	"github.com/nwverse/persona/server/internal/assistant/conversation/origins"
	titlebook "github.com/nwverse/persona/server/internal/assistant/conversation/titles"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/convorganize"
	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/convproject"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/convtags"
	"github.com/nwverse/persona/server/internal/assistant/devicelist"
	"github.com/nwverse/persona/server/internal/assistant/dispatchguard"
	"github.com/nwverse/persona/server/internal/assistant/exttools"
	"github.com/nwverse/persona/server/internal/assistant/exttranscribe"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/handoffstats"
	"github.com/nwverse/persona/server/internal/assistant/healthtell"
	"github.com/nwverse/persona/server/internal/assistant/hometerm"
	"github.com/nwverse/persona/server/internal/assistant/infoaccess"
	"github.com/nwverse/persona/server/internal/assistant/infotagcap"
	"github.com/nwverse/persona/server/internal/assistant/infotagwait"
	"github.com/nwverse/persona/server/internal/assistant/inturn"
	"github.com/nwverse/persona/server/internal/assistant/keptwatch"
	"github.com/nwverse/persona/server/internal/assistant/kernel/assembly"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/limitwait"
	"github.com/nwverse/persona/server/internal/assistant/livecalls"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/machinehandoff"
	"github.com/nwverse/persona/server/internal/assistant/machineresources"
	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	"github.com/nwverse/persona/server/internal/assistant/mcpwaitreport"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/memorycontrols/provenance"
	"github.com/nwverse/persona/server/internal/assistant/memorydream"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/modruntime"
	"github.com/nwverse/persona/server/internal/assistant/northstar"
	"github.com/nwverse/persona/server/internal/assistant/outboundcomposeadapt"
	"github.com/nwverse/persona/server/internal/assistant/outboundonce"
	"github.com/nwverse/persona/server/internal/assistant/ownconfig"
	"github.com/nwverse/persona/server/internal/assistant/ownerstyle"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/source"
	"github.com/nwverse/persona/server/internal/assistant/parkwatch"
	"github.com/nwverse/persona/server/internal/assistant/phonetools"
	"github.com/nwverse/persona/server/internal/assistant/promisecheck"
	"github.com/nwverse/persona/server/internal/assistant/promisecheck/promisecheckadapt"
	"github.com/nwverse/persona/server/internal/assistant/pushgrade"
	"github.com/nwverse/persona/server/internal/assistant/readiness"
	"github.com/nwverse/persona/server/internal/assistant/relayfold"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistant/remoteimagehttp"
	"github.com/nwverse/persona/server/internal/assistant/repomirrors"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistant/reviews"
	"github.com/nwverse/persona/server/internal/assistant/reworkescalation"
	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	"github.com/nwverse/persona/server/internal/assistant/safetyrefusal"
	"github.com/nwverse/persona/server/internal/assistant/saved"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/screencard"
	"github.com/nwverse/persona/server/internal/assistant/searchindex"
	"github.com/nwverse/persona/server/internal/assistant/secondopinionadapt"
	"github.com/nwverse/persona/server/internal/assistant/secrets"
	"github.com/nwverse/persona/server/internal/assistant/sessionauth"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/settings/processpolicy"
	"github.com/nwverse/persona/server/internal/assistant/settings/standing"
	"github.com/nwverse/persona/server/internal/assistant/settings/toolbudget"
	"github.com/nwverse/persona/server/internal/assistant/setuproutes"
	"github.com/nwverse/persona/server/internal/assistant/suggestnext"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/swarmboard"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistant/task/background"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistant/task/decisionbridge"
	"github.com/nwverse/persona/server/internal/assistant/task/orphans"
	"github.com/nwverse/persona/server/internal/assistant/task/revision"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistant/task/turns"
	"github.com/nwverse/persona/server/internal/assistant/task/wakemarks"
	"github.com/nwverse/persona/server/internal/assistant/todo/categories"
	"github.com/nwverse/persona/server/internal/assistant/todo/statestore"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistant/toolnodewait"
	"github.com/nwverse/persona/server/internal/assistant/toolscope"
	"github.com/nwverse/persona/server/internal/assistant/tooltelemetry"
	"github.com/nwverse/persona/server/internal/assistant/topics"
	"github.com/nwverse/persona/server/internal/assistant/traytell"
	"github.com/nwverse/persona/server/internal/assistant/turnchanges"
	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementscatalog"
	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementshttp"
	"github.com/nwverse/persona/server/internal/assistant/urgentcall"
	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/assistant/webfonts"
	"github.com/nwverse/persona/server/internal/assistant/writerlease"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/captureshost"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/execpoolhost"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/meetingsession/meetingsessionapp"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"github.com/nwverse/persona/server/internal/remoteimage"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/secretkey"
	"golang.org/x/sync/singleflight"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Options are what a Service runs with. OrcaChats is what the models ask of the computers' switches: the devices'.
// OrcaChatStarts says the switch is on for machine id and Orca is in its engine set (models/orca_chat_default.go).
type OrcaChats interface {
	OrcaChatStarts(ctx context.Context, id string) bool
}

type Options struct {
	Hub             Hub
	PrepareOutbound outboundPreparation
	// Store is read on every use: nil, or a func returning nil, means no database (unit tests); state stays in memory only.
	Store func() Store
	Logf  func(format string, args ...any)
	// KB is the knowledge base it keeps (kb.go); nil: none.
	KB *knowledge.Options
	// Devices is the manager's own connections to the computers: with them, what comes from the nodes is its own
	// (fleet.go); nil (unit tests): no fleet.
	Devices Devices
	// Trust says which computers wait to be confirmed (machine_trust.go): the devices, from the hub's handover; nil
	// (unit tests): none.
	Trust MachineTrust
	// AgentDirs keeps each computer's hidden Agent folders (hidden_agent_dirs.go): the devices; nil: nothing hidden.
	AgentDirs AgentDirs
	// HerdrSessions keeps each computer's blocked named herdr sessions (herdr_sessions.go): the devices; nil: none.
	HerdrSessions HerdrSessions
	// OrcaChats says which computers start a person's New Agents as Orca chats (orca_chat_default.go): the devices;
	// nil: none does.
	OrcaChats OrcaChats
	// SecretKey is the path of the key the model providers' keys are sealed with (the manager's own secret.key,
	// models_launchers.go); "" makes one for this run only (tests).
	SecretKey string
	// Build is this manager's version, kept with what the north star records (northstar/north_star.go); "" in tests.
	Build string
	// ID is the manager this assistant is ("" and assistantwire.AssistantID: the built-in one). Its directories on a
	// computer are named after it (identity.AssistantDirName, docs/assistant/managers.md "Directories on a computer").
	ID string
	// RepositoryConfig is this manager's operator configuration file. Only its
	// explicit repository_trusted_targets can opt private destinations in.
	RepositoryConfig string
	// RemoteImageCache is where the remote image route keeps the pictures it fetched (remoteimagehttp; a cache the
	// directory of which may be deleted at any time); "" keeps them in no file (tests).
	RemoteImageCache string
	// DecisionScratchRoot is the manager-host directory whose images a decision may read when the request targets
	// this manager. Production sets it under HostDataDir; "" disables the scratch allowance.
	DecisionScratchRoot string
	// Modules are the feature modules to load (modules.go): nil, the built-in ones compiled into this binary
	// (internal/modules/all); empty, none.
	Modules []modapi.Module
	// ModulesOff are the ids of modules switched off (the modules settings row, ReadModuleSwitch).
	ModulesOff []string
	// RecordingTimings and RecordingTimingLists override the recording module's times by name (its timings.go), and
	// RecordingFeedNow and RecordingFeedAfter its attending feeder's clock and timer (nil: the real ones). A test and
	// tuning knob of the code that builds the Service: never a user setting, not read from settings, hub.json or any
	// route. Unset, the module runs with its defaults.
	RecordingTimings     map[string]time.Duration
	RecordingTimingLists map[string][]time.Duration
	RecordingFeedNow     func() time.Time
	RecordingFeedAfter   func(time.Duration, func()) func() bool
	// LarkTimings and LarkTimingLists override the lark module's times by name (its timings.go): a test and tuning
	// knob as RecordingTimings is. Unset, the module runs with its defaults.
	LarkTimings     map[string]time.Duration
	LarkTimingLists map[string][]time.Duration
	// SpeakerTurnsImport enables the debug-only PUT /api/v1/recordings/{id}/speakers/turns route (#17674), matching
	// manager.json's kb.speaker_turns_import. Read at start only; off by default.
	SpeakerTurnsImport bool
	// RelayNow overrides time.Now for relay backoff and drain scheduling (tests; nil uses time.Now).
	RelayNow func() time.Time
	// StartAutoRetry overrides startAutoRetryBackoff for automatic task-start retries (tests; nil uses the default).
	StartAutoRetry []time.Duration
	// TaskTimings overrides task-supervision cadences for tests (zero fields keep defaults).
	TaskTimings struct {
		ReportDelay, ReportRetry, AcceptTick, DeployTick, CloseEvery, CloseIdle, QuietMarkKeep time.Duration
	}
	// WriterLeaseFence binds task-supervision outbound calls to a writer-lease fence (tests; production uses StartWriterLeaseSession).
	WriterLeaseFence writerlease.Fence
}

// Service is the assistant. It implements Handler.
type Service struct {
	parkWatchSweep        parkwatch.SweepGate
	agentWaitSweep        sync.Mutex
	agentWaitWg           sync.WaitGroup
	agentWaitWakeLocks    sync.Map // todoID + NUL + review time: one delivery attempt per wait round
	criterionObservations criterionObservationBook
	toolVisibility        toolVisibilityBook
	goalSync              goalSyncBook
	goalSyncReportFailure func(Todo, SessionRef, string) // tests observe the one supervisor notice
	blockerReconcile      todoBlockerReconciler
	moduleRuntime         modruntime.Runtime
	moduleChanges         *settings.ModuleChanges
	// moduleSwitch is the startup switch used by the provider seams (recording, Lark and others).
	moduleSwitch     moduleswitch.Set
	compactRecovery  compactRecoveryCache
	compactionCycles agentdelivery.CompactionCycleTracker
	agyNodePush      agyNodeConfigPush
	botmuxOwnerComp  botmuxOwnerRef // the BotMux Owner Union ID, made on first use (agents_display.go)
	// nodeRecovery tracks node online/boot timestamps to run recovery sweeps after outages or reboots (#14781).
	nodeRecovery nodeRecoveryBook
	// sendFanout: whom each conversation woke with conversation_send lately (conversation_fanout.go).
	sendFanout         sendFanout
	machineHandoffWake chan struct{}
	// a2aHop is the stateful A2A delivery/wake/in-turn engine (a2ahop package).
	a2aHop           *a2ahop.Engine
	a2aLogicalWrites chan struct{}
	a2aWakes         a2aWakeBook
	a2aInTurn        inturn.Book[inTurnNote] // reports and chain cards for a conversation's next tool call (a2a_inturn.go)
	history          durableHistoryRef       // durable conversation history, made on first use (logicalhistory_compat.go)
	notifs           notificationBook        // the log's lock, records, quotes and delivery follow-ups (push_delivery_followup.go)
	branches         logicalHistoryRef       // logical history and branches (platform_host.go)
	// agentDirs keeps each computer's hidden Agent folders (hidden_agent_dirs.go); nil: none.
	agentDirs AgentDirs
	// projectReview relays owner input and task events to the configured review session (project_review.go); nil: off.
	projectReview *projectReview
	// herdrSessions keeps each computer's blocked named herdr sessions (herdr_sessions.go); nil: none.
	herdrSessions HerdrSessions
	// orcaChats says which computers start a person's New Agents as Orca chats (orca_chat_default.go); nil: none.
	orcaChats OrcaChats
	// remoteImages fetches the pictures replies name by address for the apps (remoteimagehttp).
	remoteImages *remoteimage.Fetcher
	// channelPicture fetches an answer's pictures for a channel that sends them (channelimages/fetch.go): remoteImages.Get,
	// a fake in tests.
	channelPicture func(ctx context.Context, caller, rawURL string, size int) (*remoteimage.Image, error)
	// inboxExt is what the extensions wrote for the Inbox, read at most once a minute (extension_context.go).
	inboxExt inboxExtensionCache
	// extTr are the extensions' transcription jobs running now (extensions.go).
	extTr exttranscribe.Jobs
	// integrationReads is the owning extension manager's settings reader, installed before Run.
	integrationReads integrationReads
	// id is Options.ID: the manager this assistant is.
	id               string
	repositoriesMu   sync.Mutex
	commitments      outboundBook
	repositoryConfig string
	repositoryCheck  func(context.Context, repository.Identity) error // tests only; production uses the guarded checker
	// gitlabReview reads a GitLab merge request (tests only; production uses the guarded checker, internal/assistant/gitlabhost).
	gitlabReview func(ctx context.Context, id repository.Identity, link repository.TaskLink, token string) (repository.ReviewStatus, error)
	// repoExt is the extensions' repository providers (SetExtensions; repository_providers.go); nil: none.
	repoExt           repository.Extensions
	nodeRepoInventory nodeRepoInventoryCache
	// repoStarted is closed once repoExt lists its providers (its manager has started); nil: it always does.
	repoStarted <-chan struct{}
	// reportedLinks are the reported links a provider is asked about off the event loops (todo_repository_providers.go).
	reportedLinks reportedLinkBook
	// build is Options.Build.
	build string
	// directionsOwner holds the leaders' records, the supervision roles beside them and the leaders' reports
	// (directions.go; conversation/direction), made at first use.
	directionsOwner atomic.Pointer[directionowner.Owner]
	// convProjects: the knowledge-base project of each conversation (#31854), which a direction record's own goes before.
	convProjects convproject.Book
	// leaderReportRun: one reading of the ledger for the leaders' reports at a time (leader_reports.go).
	leaderReportRun leaderReportRun
	// northstarComponent holds the north star's component, made at first use for a Service a test builds as a literal.
	northstarComponent atomic.Pointer[northstar.Component]
	// nodeAnswering: the computers' requests being answered now, but the ones that wait on a person (idle.go).
	nodeAnswering atomic.Int64
	// taskStarting counts queued and running task starts through linking or failure bookkeeping (idle.go).
	taskStarting atomic.Int64
	// leaderStarts counts leaders through linking: only legacy one-shot discovery waits for them (task_leader.go).
	leaderStarts atomic.Int64
	// mcpChanges wakes tool discovery when task membership, leader rights, visibility, language or the extension
	// manager's MCPToolsChanged signal change the tool list; the cursor lives in the exttools component.
	mcpChanges exttools.Changes
	// toolNodeWait overrides default per-method tool node timeouts in tests (tool_node_wait.go).
	toolNodeWait map[string]time.Duration
	// ext is the extensions' tools in this process (extensions.go SetExtensions); nil: none (tests).
	ext ExtensionTools
	// clubAgents follows personal Agent sessions tracked as to-do external runs (club_agent_runs.go).
	clubAgents clubagentread.Follower
	// trackKindsExt supplies declarative domain-space kinds from enabled extensions.
	trackKindsExt domainTrackKinds
	// extOwners keeps the extensions the user marked as their own for the profile (internal/assistant/infoaccess).
	extOwners infoaccess.OwnerCache
	// startDefaultsFor answers a task start's defaults from the extension layer (start_defaults.go); nil: no defaults.
	startDefaultsFor func(ctx context.Context, facts models.StartFacts) (models.StartDefaults, bool, error)
	// startCandidates lists the presets a start-defaults rule can pick on a machine (models/start_candidates.go); nil: the
	// built-in model-profile source. A dynamic candidates source is injected here without touching matching or retries.
	startCandidates models.CandidateSource
	modelsComponent atomic.Pointer[models.Component] // platform_host.go: models()
	viewsComponent  atomic.Pointer[views.Component]  // platform_host.go: viewsComp()
	// todoCategoriesComponent is Smart Categories, optional to-do organization metadata (todocategories_wire.go:
	// todoCategories() reads it, and makes it for a Service a test builds as a literal).
	todoCategoriesComponent atomic.Pointer[categories.Component]
	// Background components are shared by their loops, routes and recovery, including on a zero-value Service.
	backgroundComponents struct {
		briefing         *briefingadapt.Runner
		schedule         atomic.Pointer[schedule.Component]
		memoryDream      atomic.Pointer[memorydream.Component]
		memoryProvenance *provenance.Service
		prepareOutbound  outboundPreparation
		outboundCompose  atomic.Pointer[outboundcomposeadapt.Component]
		meetingSession   atomic.Pointer[meetingsessionapp.Service]
		recordingRuntime *meetingbook.RecordingRuntime
		checkpointFork   *checkpointfork.Component // one for the routes and the tool (session_checkpoints.go)
	}
	// refs is the provider extensions' values for launcher keys that are references (launcher_secrets.go); nil: none.
	refs models.LauncherSecrets
	// trans reaches the transcription contributions: the extensions' when they offer it (SetExtensions); nil: none
	// (tests).
	trans              exttranscribe.Transcribers
	transcriptionReady exttranscribe.Ready // whether a meeting and dictation can use them (meeting_transcription_settings.go)
	dictationComp      dictationSocketRef  // the dictation socket, made on first use (sockets.go)
	// heard is told when the owner speaks in a conversation (extensions.go ownerHeard): the extensions' when they
	// listen; nil: none.
	heard ownerHeard
	// humanSent: the messages a person's own app sent, as the hub vouched (secret_handoff.go).
	humanSent humanSends
	// originDevices tracks the hub-authenticated paired device ID of the latest user turn per conversation
	// (connector_context.go).
	originDevices  connector.OriginDevices
	storeApprovals secrets.Approvals
	ownerWaits     ownerActionWaits
	durables       approvalDurableRef // the durable prepared approvals, made on first use (approvaldurable_wire.go)
	hubMu          sync.Mutex
	hub            Hub
	storeFn        atomic.Pointer[func() Store]
	entriesDial    entriesRef // the memory ledger's API, made at its first use (entries.go)
	// memoryEntries is where the memory assembler reads the ledger in tests; nil reads the manager database
	// (memory_assemble_entry.go).
	memoryEntries memoryEntrySource
	// memoryExtension hands the assembler the memory extension's entries, its second source; nil hands none
	// (memory_assemble_entry.go).
	memoryExtension memoryExtensionSource
	// trustSrc is Options.Trust.
	trustSrc MachineTrust
	logf     func(format string, args ...any)
	// runWorkerOutcome overrides asynchronous outcome startup in tests; nil uses a goroutine.
	runWorkerOutcome func(func())
	// runRetry is how long after a failed run the retry goes (0: runRetryDelay; tests shorten it).
	runRetry time.Duration
	// taskRetry is how long a task waits before its one retry after a dropped link (0: taskStartRetryDelay; tests
	// shorten it).
	taskRetry time.Duration
	// startAutoRetry is the wait before each automatic retry of a task start that failed transiently (nil:
	// startAutoRetryBackoff; tests shorten it, start_auto_retry.go).
	startAutoRetry []time.Duration
	// continuePolled, when set (tests), is told each time a sent "Continue"'s guard begins its next read of the agent
	// (n from 1), after it handled the read before: a test waits on the guard with it (continueTask).
	continuePolled func(n int)
	// leaderResume bounds each attempt to put a supervision message into a closed task leader agent, and is the first
	// wait of the retries after one failed (0: leaderResumeWait; tests shorten it, task_leader.go leaderResumeTime).
	leaderResume time.Duration
	// superviseTimes are how supervision messages gather and space out (zero fields: the package's; tests shorten
	// them, supervise_signals.go superviseTimings).
	superviseTimes superviseTimings
	// noReportHold: a report goes out without waiting for its Agent's stop (reportStopHold). Tests about what a report
	// says set it; supervise_slim_test.go's turn it off again.
	noReportHold bool
	// todoAskAfter is how long a linked to-do goes without progress before its recurring check asks the owner (0:
	// scheduleAskAfter's floor; tests shorten it, schedule_todo_evidence.go).
	todoAskAfter time.Duration
	// logicalInputClock is the clock a logical input's delivery deadline is checked against (logical_undelivered.go;
	// nil: time.Now, tests set it). The logicalhistory component reads it through its write port.
	logicalInputClock func() time.Time
	// machineNow is the clock collectMachineSnapshots checks sample freshness and silent-node age against (nil: time.Now, tests set it).
	machineNow func() time.Time
	// backlogHintNow is the clock wait-state backlog hint dedup reads (orchestration_policy.go; nil: time.Now, tests set it).
	backlogHintNow func() time.Time
	backlogHints   backlogHintBook
	autopull       autopull.Book // orchestration_autopull.go: opt-in idle direction autopull under autonomous
	// driftCheckNow is the clock stage drift checks read (supervise_drift.go; nil: time.Now, tests set it).
	driftCheckNow   func() time.Time
	driftCheckModel driftChatModel // nil: resolves direct-API inbox.triage via purpose circuit; tests can override.
	// digestUrgencyModel is the optional small model used only by the enabled routine digest; nil resolves the usual
	// inbox.triage / supervision_triage purpose. Tests inject deterministic verdicts and failures.
	digestUrgencyModel jsonModel
	driftChecks        driftCheckBook
	// ownerstyleComponent is the owner style component (inbox_visibility.go: ownerstyle() reads it, and makes it for
	// a Service a test builds as a literal): the tone adaptation's model and its cap on adaptations in flight.
	ownerstyleComponent atomic.Pointer[ownerstyle.Component]
	// kernel is the registry the modules register through (kernel/seam; seam_slots.go): sealed once New returns, it
	// answers their bus methods and runs their hooks. routing is the Kernel a module's route functions register
	// through while routesThrough runs them.
	kernel             *seam.Registry
	routing            *seam.Kernel
	standingJudgeModel jsonModel                            // nil: the configured agent.delegate model; tests can supply a deterministic model.
	standing           standing.Book                        // standing authorizations and communication settings serialize through their owner
	oneShot            approvaldurable.CompositeOneShotBook // composite one-shot bot group send approvals (approvaldurable)
	// rules: the answers to suggested rules, and the last count of what earns one (rule_suggest.go).
	rules ruleSuggestState
	// setupMu serializes the reads and the one write of the weekly setup block's book (setup_suggest.go).
	setupMu sync.Mutex
	// prepared is what this hub last gave a machine's node for a directory (key: machine id NUL directory), the
	// CLAUDE.md and the plugin skills, by prepareSpaceIf; refreshInstructions gives again what differs.
	prepareLocks cardLocks
	preparedMu   sync.Mutex
	prepared     map[string]preparedState
	epoch        string
	// recoveryBootEpoch is the stable per-manager boot epoch for restart recovery (#16099).
	// Lazily initialized when a zero-value Service{} is constructed in tests.
	recoveryBootEpoch atomic.Pointer[string]
	born              time.Time // backgroundSignedOut distinguishes logins from before this boot.
	pubMu             struct {
		sync.Mutex
		build  sync.Mutex
		sender fleetinventory.SnapshotPublisher
	} // build orders snapshots; Mutex orders card reconciliation; sender delivers RPCs lock-free.
	seq                 uint64
	urgentcallComponent atomic.Pointer[urgentcall.Component]
	// calls are the calls going on now on the owner's devices (live_calls.go).
	calls              livecalls.Calls
	startingAssistants sessionauth.Starts // machine_privacy.go
	// running is Run's context: it ends when the service stops (runCtx).
	running atomic.Pointer[context.Context]
	// stopping is set once shutdown drain begins so no new scheduled runs or relay drains start.
	stopping atomic.Bool
	// shutdownDrain overrides defaultShutdownDrainTimeout in tests (0 uses the default).
	shutdownDrain time.Duration
	// writerLease: the handler a state write's confirmed lease loss calls, at most once, and its reclaim guard.
	writerLease writerlease.Watch
	// interrupts: the interrupted receipts re-sent when their tasks change (interruptions.go).
	interrupts       interruptBook
	titles           titlebook.Book                        // conversation/titles
	extEvents        extEventBook                          // extension_event.go
	phoneKept        phonetools.Cache                      // fleet_tools.go: the phone's tools as the hub last listed them
	agentNames       atomic.Pointer[agentnaming.Component] // agent naming, made at first use
	taskActivity     taskActivityBook                      // task_close_activity.go: owner input/view activity, not read receipts
	taskCloseStops   taskCloseStopBook                     // tasks_close_stops.go: stopped Agents of completed tasks
	spawnedDone      spawnedDoneBook                       // tasks_spawned_close.go: completed task_spawn sessions on open to-dos
	prefs            settingsBook                          // profile.go
	guard            dispatchGuardBook                     // dispatch_guard.go
	main             atomic.Pointer[mainchat.Chat]         // main_chat.go, made at first use
	mainAutoCompact  maincompact.Book                      // main_auto_compact.go
	archived         atomic.Pointer[archive.Archive]       // conversations.go, made at first use
	tags             convtags.Book[storedSettings]         // conversation_tags.go
	directionFilings directionSessionsBook                 // direction_sessions.go
	originsBook      atomic.Pointer[origins.Book]          // where the conversations come from, made on first use (origins.go)
	webPublish       webPublishing                         // the web publishing port, and the Agents other callers started (origins.go)
	guests           guestBook                             // larkx_dm.go
	relays           relayBook                             // conversations.go
	quietMessages    keptwatch.RateBook                    // quiet_messages.go: external quiet note rate limiting
	eventLaunches    sync.Map                              // event ID to systemEventLaunchWait
	chatReplies      chatReplyBook                         // chat_reply.go: what conversations that wrote as the user were told of the chats
	undelivered      undeliveredSide                       // relay_later.go: the owner's messages that could not go in (assistant/undelivered)
	quotes           quoteBook                             // relay_quote.go: the owner's messages relays carried, verified
	handovers        relayfold.HandoverBook                // the owner's words handed to and from a direction's lead
	avail            availBook                             // conversations.go: the rounds the manager saw, and the component
	quiet            quietBook                             // quiet.go
	supervise        superviseBook                         // supervise_signals.go
	stuck            stuckBook                             // stuck_watch.go
	preempt          preemptBook                           // owner_preempt.go
	tbriefs          briefs.Book                           // task/briefs: the brief book and its locks
	handoffs         todoHandoffRecordStore                // test store, used only when the manager has no database
	search           atomic.Pointer[searchindex.Component] // the chat search index (internal/assistant/searchindex)
	// knowledge is the knowledge base (internal/assistant/knowledge; knowledge_wire.go). Only New builds one, and
	// only through it is a Service's knowledge base reachable: a test that builds a zero-value Service{} and takes a
	// path that reads the knowledge base (any kbGet, kbDir or kbWritable caller) wraps it in withKnowledge first
	// (helpers_test.go). Before #22547 these were two value fields (kb, kbDisk), so a zero Service answered "off"
	// instead.
	knowledge            *knowledge.Component
	deletedConversations conversationDeleteBook // conversation_delete.go
	convSpaces           convSpaceBook          // conversation_space.go
	trackReg             trackRegistry          // track_registry.go
	spaceRecs            spaceRecordingBook     // space_recordings.go
	infoTags             infotagcap.Cache       // info_tag.go
	infoTagWaiting       infotagwait.Book       // info_use.go
	capturesMod          captureshost.Layer     // the optional captures write module, nil without it (capture_sort.go)
	healthTells          atomic.Pointer[healthtell.Component]
	spaceFill            spaceBackfill          // conversation_space_backfill.go
	outcomeLines         outcomeLines           // todo_outcome.go
	workerOutcomes       workerOutcomes         // worker_memory.go
	conversationGuard    conversationWriteGuard // conversation_inflight.go: global write barrier + in-flight registry
	interactiveTurnWake  chan struct{}
	// noBackground: there is no background supervisor whatever the setting says, so the main conversation gets its
	// own tasks' signals. Only the tests of what the main conversation's own supervision does set it; the hub never does.
	noBackground bool
	// briefsOptional: task_plan takes a task without done_when / expect_minutes (briefRequiredForPolicy). Only the
	// tests of what a plan does once it exists set it; the hub never does.
	briefsOptional bool
	// asideComp is the side chats (internal/assistant/aside), made on first use by asides() (aside_policy.go).
	asideComp asideRef
	// mainPlansWait: a plan from the main conversation waits on its card as an ordinary conversation's does, as before
	// decision rights (task_plan). Only the tests written before then, which start the main conversation's plans from
	// their cards, set it; the hub never does.
	mainPlansWait bool
	// noInfoTag: nothing is tagged with information categories whatever model info.tag has (infoTagConfigured), as
	// with none set up. Tests turn tagging off unless they are about it: a model's socket inside a synctest bubble
	// never counts as blocked.
	noInfoTag         bool
	background        background.Book // supervise_background.go
	autoRuns          autoReviewBook  // supervise_autoreview.go
	sessionReviews    sessionReviewRef
	dispatch          dispatchBook              // dispatch.go: dispatch_start, dispatch_read
	admission         admissionBook             // admission.go: execution-agent resource and direction gate
	poolOwners        poolOwnerBook             // pool_owners.go: which execution pool started which work
	placementSched    placementSchedulerBook    // placement_queue.go: pending_placement scheduler leases and fallback loop
	adoptMu           sync.Mutex                // agent_control.go: one agent_supervise at a time
	accept            *acceptance.Book          // the rounds the owner is asked to settle, and the outside decisions
	decisionSends     agentdelivery.SendBook    // decision_answer_receipt.go
	pushQuiet         quietSwitch               // push_quiet.go: the hub's low-distraction switch as last read
	attention         attentionClock            // attention.go: the attention mode as last read, and its end
	deploy            deployProbe               // deploy_check.go: is the work in the running hub
	prEventLocks      cardLocks                 // serializes a PR envelope's node send and receipt reconciliation
	prStatusClaims    cardLocks                 // serializes the application of a to-do's committed PR observations
	prFeedback        prFeedbackBook            // pr_feedback.go: per-PR feedback cursors and routing serialization
	parkReplies       parkReplyBook             // park_reply.go: bounded source reads for explicitly bound person replies
	upReports         supervisequeue.ReportRate // agent_control.go: report_to_supervisor
	noteRate          supervisequeue.ReportRate // todo_decisions.go: todo_decision_add
	topicFollowups    topicFollowupBook         // topic_followup.go: activity in already linked task topics
	dismissals        *acceptance.Dismissals    // the reviews the owner hid or put off (task_review_dismissals.go)
	supervisorSettles supervisorSettleBook      // decision_supervisor_reply.go: exact choices waiting for their send (#13041)
	repoRootsMu       sync.Mutex                // pr_number_ref.go: one write of the repository roots at a time
	// ownerVerifiesAll: every deployed task asks the owner to verify, not only the big ones (ownerVerifies; tests).
	ownerVerifiesAll    bool
	visualEvidenceRoot  string        // optional contained artifact root for local visual evidence reads (visual_evidence.go)
	decisionScratchRoot string        // contained host scratch artifacts used for decision screenshots
	later               laterBook     // later.go: questions that can wait for a briefing
	reporters           reporterBook  // reporters.go
	tasks               tasksState    // tasks.go
	taskSpaces          taskSpaceBook // task_space.go: herdr leader-task placement and ownership
	questions           questions     // tools.go (ask_user)
	// deadlineSweeping: a sweep of the decisions past their deadline is running (decision_deadline.go).
	deadlineSweeping   atomic.Bool
	askTodos           askTodoBook                       // ask_todo.go: the questions nobody answered, now to-dos
	askLaters          askround.Book                     // ask_later.go: the questions asked without waiting, still out
	approvals          approvaldurable.JournalFlow       // approval journal + delivery/recovery flow (approvaldurable/journal_flow.go)
	cards              cardLedger                        // card_layers.go: the cards pushed to the owner, counted by day, source and which of the six kinds
	cardAsks           sync.Map                          // card_layers.go: the source of each card ask has up (interaction id → source)
	ownerQuestions     *cardburst.OwnerQuestionGate      // fleet_ix.go: one push per owner question
	live               contextState                      // context.go
	rulebooksComponent rulebooksRef                      // settings_tool.go: the managed rulebooks and tone cards (internal/assistant/rulebooks, tonecards)
	todos              todoBook                          // todos.go
	rolePipelines      rolepipeline.Book                 // role_pipeline.go: the collaboration role stages of a task
	personalHandoffs   singleflight.Group                // concurrent retries of the same personal to-do hand-off
	work               workBook                          // agents_work.go: the Agents business
	reply              replyBook                         // agents_reply.go: the reminders of questions left unanswered
	channelBook        atomic.Pointer[channelbook.Book]  // what the channels are set to and wait for, made on first use (channels.go)
	tposts             threadPoster                      // the lark module's thread_posts.go: what a todo tells its chat thread
	lark               larkLayer                         // lark.go: the lark module's layer, the outbound channel port (s.chat())
	tevents            todoEvents                        // todo_events.go: what the extensions are told of the todos
	tpush              todosPush                         // todos.go: the {"type":"todos"} waiting for the rest of its write
	outbound           atomic.Pointer[outboundonce.Gate] // info_use.go, made at first use
	dtree              directionTreeBook                 // direction_tree.go: the direction tree the apps were last told of
	viewBook           revision.View                     // todo_view_push.go: what the apps were told each to-do is filed under
	revision           revision.Book                     // todo_revision.go: the pushed read's cheap validator
	todoListResponses  todoListResponseCache
	offers             routeBook   // route.go: the directions offered for New chats
	fleetUp            atomic.Bool // the fleet has been brought up since this process started (FleetUp): the pending cards are the real ones (lark_board.go)
	inbox              inboxBook   // inbox_book.go
	board              boardBook   // workspace_board.go: the workspace board
	devs               Devices     // the computers (devices.go); nil: no fleet
	devicesList        *devicelist.Cache[devicesListReply]
	mcpWaits           mcpwaitreport.Calls // live opted-in mcp.call requests, by their validated call id
	agentArchives      agentArchiveBook
	spaceCloses        spaceCloseBook                          // close a space's previews and undos (space_close.go)
	orphans            orphans.Book                            // tasks_orphan.go: the open to-dos nobody works on
	agentNative        agentNativeBook                         // the tools' own archives (agent_archive_native.go)
	switchQ            agentswitch.Queue                       // agents_switch's switches waiting for their agents' turns to end (internal/assistant/agentswitch)
	fleet              fleetBook                               // what comes from the nodes (fleet.go)
	convAttention      atomic.Pointer[convattention.Component] // the main conversation's silent-round unread cache
	nextSug            atomic.Pointer[suggestnext.Component]   // the hub-made next-message suggestions
	qTimeout           cardpolicy.Book                         // due questions left waiting for the owner (ask_timeout.go)
	// convswitchComponent is the conversation switch book's component; convswitch() makes it on first use, including
	// for a Service built as a literal.
	convswitchComponent atomic.Pointer[convswitch.Component]
	// delegateHook stands in for Delegate in tests (fleet_delegate.go).
	delegateHook func(context.Context, DelegateParams) (DelegateResult, error)
	// fleetEnded, when set, sees every card's end the channels are told (tests).
	fleetEnded func(ix proto.Interaction, r *proto.Resolution)
	// ixResolved, when set, sees every answered card the assistant is told of (tests).
	ixResolved func(InteractionResolved)
	// postCardHook runs after a Feishu post's first terminal/occurrence check and
	// before it claims the ledger (tests: an older in-flight post racing a replacement).
	postCardHook func(proto.Interaction)
	trust        trustBook // machine_trust.go: the computers waiting to be confirmed
	// readinessComponent holds the main conversation's readiness, made at first use for a Service a test builds as
	// a literal too.
	readinessComponent atomic.Pointer[readiness.Component]
	// pieceWriteHook, when set, runs as a write of part_of/after (editTodo, insertTodo) has passed its caller's check
	// and is about to take todoBook.writing (tests: two writes held there both passed against the same graph).
	pieceWriteHook func(id string)
	// editWriteHook, when set, runs as any edit (editTodo) is about to take todos.writing, after pieceWriteHook: tests
	// use it to change the to-do in between (a DELETE racing the edit).
	editWriteHook func(id string)
	// todoItemCopyHook, when set, runs in GET /api/v1/todos/{id} and GET /api/v1/todos/{id}/timeline right before copying
	// the to-do, after todoScoped has passed (tests: a health link added in between).
	todoItemCopyHook func(id string)
	// acceptSweepHook, when set, runs in the acceptance sweeps' unlocked window, after a todo is read (tests).
	acceptSweepHook func(id string)

	dbridge *decisionbridge.Bridge // task/decisionbridge: optional external decision callback client
	// deadlineDefaultHook, when set, runs in the deadline sweep after it found no owner choice on its way for decision
	// id and before it takes the default or marks the reminder (tests: the choice arrives in between).
	deadlineDefaultHook func(id string)
	// supervisorSettleHook, when set, runs as a delivered owner choice of decision id is about to be settled: it is
	// claimed in the book, and the card's action lock is not taken yet (tests: the deadline sweep runs in between).
	supervisorSettleHook func(id string)
	// sendsSettleHook, when set, runs in sendsSettle once the task is opened again, before the turn held for it is
	// taken up (tests).
	sendsSettleHook func()
	// digestTakenHook, when set, runs as a digest has taken its batch out of the gather and before it marks the batch
	// sent (sendDigestLocked; tests: the same signal raised again in between).
	digestTakenHook func()
	// askRetryHook, when set, runs as the asks route's Retry has found the failed start its ask names, before the start
	// reads the to-do again (tests: the to-do reopens or fails anew in between).
	askRetryHook func(id string)
	// sessionsSeen, when set, sees every machine's list SessionsChanged is handed (tests).
	sessionsSeen func(DeviceSessions)
	// meetingModel stands in for the meeting.answer model in tests (nil: the configured one).
	execPools    execpoolhost.Layer   // the execution pools module, nil without it (execpool_layer.go)
	recOpts      *recordingwire.Knobs // Options' recording knobs, injected into meetingSession tests
	meetingModel kb.Model
	// speakerTurnsImport is kb.speaker_turns_import read once at start (off by default); no app or PUT /api/v1/assistant
	// can change it.
	speakerTurnsImport atomic.Bool
	// sockets makes socketMux, ServeSocket's (sockets.go).
	sockets   sync.Once
	socketMux *http.ServeMux
	// navMu: one change of the user's navigation choices at a time, each read and written whole (navigation.go)
	navMu            sync.Mutex
	idleArchiveAudit idleArchiveAuditBook   // agent_archive_idle.go: audited guarded idle archive-and-close records
	commandGate      *commandgate.Component // assistant/commandgate: the file-only assistant.command_gate policy
	// repomirrorsComponent is the repomirrors component (repositories.go: repomirrors() reads it, and makes it for a
	// Service a test builds as a literal).
	repomirrorsComponent atomic.Pointer[repomirrors.Component]
	// topicsComponent is the conversation topics component (topics() below reads it, and makes it for a Service a test
	// builds as a literal).
	topicsComponent atomic.Pointer[topics.Component]
}

// topics returns the conversation topics component, making it on first use. The component keeps its workers and book
// in the Service's atomic pointer; its Host adapter and typed ports live in kernel/assembly.
func (s *Service) topics() *topics.Component {
	if c := s.topicsComponent.Load(); c != nil {
		return c
	}
	s.topicsComponent.CompareAndSwap(nil, assembly.NewTopics(s, s, newTopicsPorts(s),
		topics.WithExtensionSource(func() any { return s.ext }),
		topics.WithSpaceHidden(s.extensionHides),
		topics.WithSpaceDomain(func(ctx context.Context, space string) string { return s.spaceProfile(ctx, space).Domain }),
		topics.WithOutwardReader(s.outwardReader)))
	return s.topicsComponent.Load()
}

func newTopicsPorts(s *Service) assembly.TopicsPorts {
	return assembly.TopicsPorts{
		ConversationLink: func(session, machine string) string {
			return s.logicalHistory().ConversationLink(session, machine, s.id)
		},
		AutoOn:              s.conversationTopicsAutoOn,
		ContextOn:           s.conversationTopicsContextOn,
		ConversationEvent:   s.conversationEvent,
		HistoryEligible:     s.historyEligible,
		HistorySession:      s.historySession,
		IsBackgroundSession: s.isBackgroundSession,
		IsGuest:             s.isGuest,
		KnowledgeModel:      func() topics.JSONModel { return s.models().PurposeModel("kb") },
		LogicalChanged:      func() { s.logicalHistory().LogicalChanged() },
		LogicalConversationSpace: func(ctx context.Context, c *db.LogicalConversation) (string, bool) {
			return s.logicalHistory().LogicalConversationSpace(ctx, c)
		},
		LogicalFullItem: s.logicalFullItem,
		LogicalHistoryPage: func(ctx context.Context, st topics.LogicalStore, c *db.LogicalConversation, p historyParams) (historyPage, error) {
			return s.logicalHistoryPage(ctx, st, c, p)
		},
		NoteSpace:           s.conversationTopicNoteSpace,
		Persistent:          s.conversationTopicBoardPersistent,
		PhysicalAliases:     s.physicalAliases,
		PhysicalHistoryCall: s.physicalHistoryCall,
		PhysicalSameMachine: s.physicalSameMachine,
		RecoverySpace:       s.conversationTopicsRecoverySpace,
		RequestMachine:      s.conversationTopicRequestMachine,
		SourceExecutionIdentity: func(ctx context.Context, machine string, row proto.Session, listed bool) (string, string) {
			if agent := proto.SessionEngineAgent(row); listed && models.AssistantKind(agent) != "" {
				if id := proto.AssistantExecutionIdentity(agent, row.SourceKind, row.SourceInstanceID, row.Launcher); id != "" {
					return id, row.Launcher
				}
			}
			launcher := s.settings(ctx).Launcher
			agent := s.models().LauncherAgent(ctx, machine, launcher)
			return proto.AssistantExecutionIdentity(cmp.Or(models.AssistantKind(agent), "claude"), "", "", launcher), ""
		},
		SpaceConversationOnMachine: s.spaceConversationOnMachine,
		TodoJourney:                s.conversationTopicTodoJourney,
		TodoOpen:                   s.conversationTopicTodoOpen,
		TodoViews:                  s.conversationTopicTodoViews,
		WithRequestDeviceMemo:      withRequestDeviceMemo,
	}
}

// machineHandoff moves the owner's agents to another computer as one background job. It holds no state, so the root
// makes one on each use; the to-do book, the main conversation and the to-do handoff stay here behind typed ports.
type machineHandoffStore = machinehandoff.Store

func (s *Service) machineHandoff() *machinehandoff.Component {
	return assembly.NewMachineHandoff(newMachineHandoffPorts(s))
}

func (s *Service) machineHandoffRoutes() { s.machineHandoff().Routes() }

func (s *Service) machineHandoffsLoop(ctx context.Context) { s.machineHandoff().Loop(ctx) }

func newMachineHandoffPorts(s *Service) assembly.MachineHandoffPorts {
	return assembly.MachineHandoffPorts{
		Store:             s.store,
		Logf:              func(format string, args ...any) { s.logf(format, args...) },
		Device:            s.device,
		DeviceList:        s.devices,
		SameMachine:       s.sameMachine,
		Handle:            s.handle,
		Wake:              func() chan struct{} { return s.machineHandoffWake },
		FeedItem:          s.feedItem,
		DecoratedSession:  s.decoratedSession,
		AppendFeedItem:    s.appendFeedItem,
		BroadcastFeedItem: s.broadcastFeedItem,
		EnsureTodosLoaded: func(ctx context.Context) error {
			if err := s.ensureTodosLoaded(ctx); err != nil {
				return errTodosUnavailable
			}
			return nil
		},
		HandoffTodo: func(machine, session string) (id, title string, ok bool) {
			t, ok := s.todos.activeTodo([2]string{machine, session})
			if !ok || !machineHandoffOwnsAgent(t, machine, session) {
				return "", "", false
			}
			return t.ID, t.Title, true
		},
		HandoffByOp: s.getTodoContextHandoffByOp,
		ExecuteHandoff: func(ctx context.Context, todoID, opID, target string, source SessionRef) (*TodoContextHandoff, string, error) {
			hd, _, code, err := s.executeOwnerTodoHandoff(ownerStart(ctx), todoID, todoHandoffPostRequest{
				OperationID: opID, Machine: target, expectedSource: source,
			})
			return hd, code, err
		},
		Main: s.mainConversation().ReserveMain,
	}
}

var _ Handler = (*Service)(nil)

// New makes the assistant; nothing runs until the hub calls it.
func New(o Options) *Service {
	// What the modules row switches off with another (modapi.ImpliedOff): ReadModuleSwitch's Off has added it already, a caller that names ids itself has not.
	o.ModulesOff = modapi.WithImpliedOff(o.ModulesOff)
	s := &Service{moduleSwitch: moduleswitch.Off(o.ModulesOff...), hub: o.Hub, logf: o.Logf, epoch: randomHex(8), tasks: newTasksState(), born: time.Now(),
		devs: o.Devices, trustSrc: o.Trust, agentDirs: o.AgentDirs, herdrSessions: o.HerdrSessions, orcaChats: o.OrcaChats, id: o.ID, build: o.Build, repositoryConfig: o.RepositoryConfig,
		decisionScratchRoot: o.DecisionScratchRoot, startAutoRetry: o.StartAutoRetry,
		machineHandoffWake: make(chan struct{}, 1), a2aLogicalWrites: make(chan struct{}, 4),
		devicesList: devicelist.New[devicesListReply](time.Now), superviseTimes: *cmp.Or(newSuperviseTimes.Load(), new(superviseTimings))}
	if s.logf == nil {
		s.logf = func(string, ...any) {}
	}
	s.tasks.trust = settings.NewTrustWriter(func() settings.TrustStore { return s.store() }, s.logf)
	s.tasks.starts.OnInFlightChange(s.todos.workCache.Invalidate)
	s.todos.markers = wakemarks.New(func() wakemarks.Store { return s.store() }, s.logf)
	s.wireTokenSync(func(run func()) { go run() })
	s.dbridge = decisionbridge.New(
		s.todosConfig,
		s.todos.activeTodoForSession,
		func(id string) string {
			if t, ok := s.todoNow(id); ok {
				return t.Title
			}
			return ""
		},
		s.logf,
		nil,
	)
	s.titles.Bind(titlesHost{s})
	s.backgroundComponents.prepareOutbound = o.PrepareOutbound
	// The A2A engine owns its wake channel and shares the canonical wake/in-turn
	// books below by pointer, so the Service and the engine are one writer per book.
	s.a2aHop = assembly.NewA2AHop(s, s, &s.a2aWakes, &s.a2aInTurn, newA2AHopPorts(s))
	if _, bus := o.Hub.(*BusHub); bus && !s.fleetOn() {
		s.todoListResponses.sessions = new(todolist.SessionSnapshots)
	}
	s.ownerQuestions = cardburst.NewOwnerQuestionGate(time.Now, func(ix proto.Interaction) bool {
		return s.inputCardSource(ix, false) == cardOwnerTurnQuestion
	}, s.fleet.cards.Has)
	s.knowledge = newKnowledge(s, o.KB) // the knowledge base (knowledge_wire.go); it opens when first needed
	s.relays.now = o.RelayNow
	if o.SpeakerTurnsImport {
		s.speakerTurnsImport.Store(true)
	} else if b, ok := o.Hub.(*BusHub); ok && b.speakerTurnsImport {
		s.speakerTurnsImport.Store(true)
	} else if o.RepositoryConfig != "" {
		if own, err := ownconfig.Read(o.RepositoryConfig, maxSupervisionBatchMinutes); err == nil && own.KB != nil && own.KB.SpeakerTurnsImport {
			s.speakerTurnsImport.Store(true)
		}
	}
	bootEpoch := "boot_" + randomHex(8)
	s.recoveryBootEpoch.Store(&bootEpoch)
	s.tasks.timings = o.TaskTimings
	s.setStore(o.Store)
	s.dismissals = newDismissals(s)
	s.accept = newAcceptance(s)
	s.writerLease.SetFence(o.WriterLeaseFence)
	// The turn ledger owns its lock, maps and recovery state. The judging and recovery gates and the round bases stay
	// on tasksState; the ledger shares their addresses and the quiet book. The store and device reads are deferred so
	// the ledger never keeps a temporary tasksState literal.
	s.tasks.turns = s.newTurnLedger(func() roundbind.RoundStore { return s.store() })
	s.tasks.judging.Observe(s.observeStoreWriteErr) // a supervision write the writer lease refused stops the manager
	s.tasks.judging.Bind(s.writerLease.Bind)        // task supervision's model, node and card calls end with the writer lease
	s.remoteImages = remoteimage.New(remoteimage.Options{CacheDir: o.RemoteImageCache, Logf: o.Logf, DoH: func() string { return remoteimagehttp.DoH(s.repositoryConfig) }})
	if _, ok := s.store().(logicalhistory.LogicalConversationStore); ok && s.devs != nil {
		s.devs = logicalhistory.NewLogicalDevices(s.devs, s.logicalHistory())
	}
	s.fleet.telemetry = tooltelemetry.New(s.id, func() tooltelemetry.Database { return tooltelemetry.DatabaseOf(s.store()) }, s.logf).WithToolBudgets(func(ctx context.Context) toolbudget.Settings { return s.settings(ctx).ToolBudgets })
	s.prefs.mcpLanguage = s.toolLanguage(context.Background())
	gateHost := commandGateHost{s}
	s.commandGate = commandgate.New(gateHost, s.mcpChanges.Notify).WithRejectionNotice(gateHost.notifyPolicyRejected)
	// The kept old keys too while a rotation keeps them (keyrotate.go).
	s.models().SetModelsSecret(secretkey.NewWithFallback(o.SecretKey))
	convpins.ArchiveRoutes(s.handle, validSessionID, func(ctx context.Context, id string, on bool) error {
		_, err := s.archive().Set(ctx, s.directionMachine(ctx, s.settings(ctx), id), id, on, titleByUser)
		return err
	})
	convtags.Routes(s.handle, s.tagEditor())
	convorganize.Routes(s.handle, tagsHost{s, s})
	convproject.Routes(s.handle, &s.convProjects, convProjectHost{s})
	s.topics().Routes()
	s.conversationDeleteRoutes()
	s.logicalSwitchRoutes()
	s.machineHandoffRoutes()
	s.models().ModelPickRoutes()
	s.models().LastGoodRoutes()  // execution_lastgood.go
	s.models().ExecutionRoutes() // execution_routes.go
	s.executionPoolRoutes()      // execpool_layer.go
	s.agentArchiveRoutes()
	s.spaceCloseRoutes()
	s.idleArchiveRoutes()
	s.alwaysRoutes()
	s.infoAccess().Routes()
	s.trackRoutes()
	s.captureRoutes() // captures/captures.go: quick capture
	s.standingAuthorizationRoutes()
	s.reactions().Routes(s.handle)
	s.outboundMessageRoutes()
	outboundcomposeadapt.RegisterDocBriefRoute(s.handle, s.outboundComposers)
	s.ruleSuggestionRoutes()
	s.selfCheckRoutes()
	livecalls.NewWired(s, s, s.broadcastLiveCalls, &s.calls, func() bool { return !s.writerLease.D3Closed() }).Routes() // livecalls/live_calls.go
	s.attentionRoutes()                                                                                                 // attention.go
	s.reporterRoutes()
	s.directionRoutes()
	s.directionOutsideRoutes()
	s.dispatchPolicyRoutes() // dispatch_policy_routes.go
	reworkescalation.RegisterRoutes(s.handle, s.store())
	s.dispatchGuardRoutes() // dispatch_guard.go
	s.toolVisibilityRoutes()
	s.capabilityRoutes()
	toolscope.ToolSurfaceRoutes(s.handle, s)
	s.models().StartPresetRoutes()
	s.startDefaultsRoutes() // start_defaults_routes.go
	machineresources.RegisterRoutes(s.handle, s)
	swarmboard.RegisterRoutes(s.handle, swarmBoardHost{s})
	s.placementRoutes() // placement_queue.go
	s.directionTreeRoutes()
	s.organizationSnapshotRoutes()
	s.directionSessionRoutes()
	s.quietMessageRoutes()
	s.routeRoutes()
	s.agentRouteRoutes()
	s.directionNameRoutes()
	s.directionNotesRoutes()
	s.originRoutes()
	s.asides().Routes()
	s.profileRoutes()
	s.entries().Routes()
	setuproutes.Routes(s, s.managerIdentity(), s.settingsChanged)
	s.handle(assistantwire.RouteHandoffLatency, handoffstats.Handler(s.location, func() any { return s.workDB() }, s.handoffsPending))
	s.interactiveTurnWake = make(chan struct{}, 2)
	s.startRoutes()
	s.capabilityInventory().InventoryRoutes(s.handle)
	s.moduleChanges = settings.NewModuleChanges(nil)
	s.healthRoutes() // permanent read-only Health history (health_layer.go)
	s.schedule().ScheduleRoutes()
	s.schedule().ScheduleGrantRoutes()
	reg := s.newRegistry() // the typed seam the modules register through (seam_ports.go)
	defer reg.Seal()       // New returns it sealed: registering later is a defect
	domainEntries.Register(reg,
		func(k seam.Kernel, routes func(*Service)) { s.routesThrough(k, func() { routes(s) }) },
		func(ctx context.Context, loop func(*Service, context.Context)) { loop(s, ctx) })
	assembly.Register(reg, s.store, s, s.agentNaming(), s.readiness(),
		func(id string) (string, bool) { m, ok := s.fleetMachineByID(id, false); return m.ID, ok },
		s.extensionReaderRequest,
		s.entityHidesSession,
		todoWriter,
		assembly.NewMachinePorts(
			func(ctx context.Context) (string, string) { cfg := s.settings(ctx); return cfg.MachineID, cfg.Main },
			s.savedSettings, s.updateSettingsChecked,
			func(v *Settings, id string) { v.MachineID = id }, func(v Settings) string { return v.MachineID }, func() string { return s.id },
			s.mainLauncherNow, s.models, s.convswitch, s.conversationSwitchResolver, s.schedule,
			func() any { return s.ext }, func() any { return s.logicalHistory().PhysicalDevices() }),
		s.spaceCwd)
	assembly.RegisterReporting(reg, s.availability(), s.northStar(), s.skillImport())
	assembly.RegisterConvSwitch(reg, s.convswitch())
	assembly.RegisterAutoFresh(reg, s.autoFresh())
	assembly.RegisterUndelivered(reg, s.keptMessages())
	assembly.RegisterNotifyLog(reg, s.notifyLog())
	assembly.RegisterLogicalHistory(reg, s.logicalHistory())
	assembly.RegisterOwnerStyle(reg, s.ownerstyle())
	assembly.RegisterSearchIndex(reg, s.searchIndex())
	assembly.RegisterUrgentCall(reg, s.urgentcall())
	// Keep workout validation/retry semantics available as soon as Health is claimed or frozen (including live claim without restart).
	assembly.RegisterWorkouts(reg, s.workouts())
	assembly.RegisterMemoryDreaming(reg, s.memoryDreams())
	reg.Register(saved.NewModule(func() saved.PromptStore { return s.store() }, assembly.SavedRevisions(s.store),
		func() seam.Broadcaster { return s.currentHub() }).WithOriginals(s.call))
	assembly.RegisterExternalSources(reg, s.externalSources())
	reg.Register(integrationsV1Compat{s: s})
	reg.Register(s.overviewDigestRoutes().WithIDs(promisecheckadapt.IDs)) // the Overview's digest and outline; its extraction (#38708)
	s.capabilityCatalogRoutes()
	reg.Register(source.NewModule(ownerWordsHost{s, s}))   // owner_messages (ownerwords/source; its host: owner_agent_words.go)
	reg.Register(hometerm.NewModule(ownerWordsHost{s, s})) // home_terminal_read (#24424; listed: homeTerminalTools)
	// The capture-sort loop lives in the optional captures module and starts via s.captureLoop in Service.Run.
	assembly.RegisterRulebooks(reg, s.rulebooks())                                         // rulebook_read tool and rulebook-views loop (rulebooks/module.go)
	reg.Register(turnchanges.NewModule(s))                                                 // the Changed files card's switch (#23287)
	reg.Register(promisecheck.NewModule(s, promiseCheckHost{s, s}, promisecheckadapt.IDs)) // untracked follow-up promises
	registerAiSearch(reg, s)
	s.resourceRoutes()
	s.repositoryRoutes()
	reg.Register(s.repoMirrors())
	s.taskRoutes()
	s.viewsComp().ViewActionRoutes()
	s.todayRoutes()
	s.todoAcceptRoute()
	s.todoRoutes()
	s.rolePipelineRoutes()      // role_pipeline.go: the collaboration roles Labs trial
	s.sessionCheckpointRoutes() // session_checkpoints.go: the rewind Labs trial
	s.taskReadRoutes()
	s.handle("POST /api/v1/later/{id}/handled", schedule.LaterHandledHandler(s.laterHandled))
	reviews.BindWeekly(s.weeklyReviews, s.handle, s.store)
	s.sessionReviews.scoped = secondopinionadapt.Bind(secondOpinionHost{s}, func() any { return s.ext }, s.lang, s.handle)
	s.handleTask(assistantwire.RouteTaskQuiet, s.putTaskQuiet)
	s.taskLinkRoutes()
	s.agentRoutes()
	s.sessionReviewComp().Routes()
	s.workspaceBoardRoutes()
	s.navigationRoutes()
	uiplacementshttp.Routes(s.handle, s.managerIdentity(), s.uiPlacementsStore, s.publishPlacements, uiplacementshttp.UpgradeBaseline, uiplacementshttp.WithUsagePool(db.Background), uiplacementshttp.WithBackgroundActivityBridge(uiplacementshttp.NewStoreBackgroundActivityBridge(s.uiPlacementsStore, s.settingsChanged)), uiplacementshttp.WithBots(s.listsBot), uiplacementshttp.WithReleasedCatalog(uiPlacementsReleased()))
	webfonts.Routes(s.handle, func() webfonts.Store { return s.store() })
	s.channelRoutes()
	// The recording module's layer, before its routes (kbRoutes) and its hello capabilities (recording.go).
	s.recOpts = recordingwire.NewKnobs(o.RecordingTimings, o.RecordingTimingLists, o.RecordingFeedNow, o.RecordingFeedAfter)
	s.lark.timings, s.lark.lists = maps.Clone(o.LarkTimings), maps.Clone(o.LarkTimingLists)
	s.loadRecording()
	s.knowledge.LoadUI() // the knowledge history import's module (knowledge/knowledge_ui.go)
	reg.Register(bgjob.WithExtensions(s, &s.extEvents.jobs, s.knowledge))
	reg.Register(knowledge.NewModule(s.knowledge)) // the knowledge base's entries, through its own Kernel
	s.durableHistory().Routes()
	reg.Register(newInboxModule(s)) // the Inbox's routes, bus methods, hooks and snapshot part (inbox_module.go)
	s.models().ModelConfigRoutes()
	s.models().PurposeHealthRoutes()
	s.models().ModelProfileRoutes()
	s.models().LauncherRoutes()
	s.models().MachineLauncherRoutes()
	s.models().WorkSessionStartRoutes()
	s.models().LauncherQuotaRoutes()
	s.models().ProviderProbeRoutes()
	s.models().ProviderCatalogRoutes()
	s.models().LauncherImportRoutes()
	s.models().LauncherHealthRoutes()
	remoteimagehttp.Routes(s.handle, s.remoteImages, s.logf)
	wireCoreComponents(s)
	// Core routes form the reserved namespace for module routes. Runtime module access starts only after New returns.
	s.loadModules(o.Modules, o.ModulesOff)
	s.expireSupervisionHolds(context.Background(), time.Now())
	return s
}

// handle adds one of the routes the hub relays; while routesThrough runs a module's route functions, it registers
// the route through that module's Kernel instead (seam_slots.go).
func (s *Service) handle(pattern string, fn http.HandlerFunc) {
	if k := s.routing; k != nil {
		k.Route(seam.NewRoute(pattern, fn))
		return
	}
	s.serveRoute(pattern, fn)
}

// serveRoute binds pattern among the routes the hub relays.
func (s *Service) serveRoute(pattern string, fn http.HandlerFunc) {
	s.moduleRuntime.Bind(pattern, s.scopeRoute(pattern, fn), true)
}
func (s *Service) scopeRoute(pattern string, fn http.HandlerFunc) http.HandlerFunc {
	if _, path, _ := strings.Cut(pattern, " "); strings.HasPrefix(path, "/api/v1/todos/{id}") {
		return s.todoScoped(fn)
	}
	return fn
}
func (s *Service) handleFallback(pattern string, fn http.HandlerFunc) {
	s.moduleRuntime.Bind(pattern, fn, false)
}
func (s *Service) Routes() []string { return s.moduleRuntime.Current().Routes() }
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.prefs.profileFlight.Invalidate()
		defer s.prefs.profileFlight.Invalidate()
	}
	if err := s.deletedConversationRequest(r); err != nil {
		apierr.Call(w, err)
		return
	}
	if s.serveHealthCompat(w, r) {
		return
	}
	s.serveTold(w, r, s.moduleRuntime.ServeHTTP)
}

// fullRole: the request came from a device that may do everything (RoleHeader; none: a test's own request). The
// components read it the same way, so the rule itself is requestrole.Full (#24453).
func fullRole(r *http.Request) bool { return requestrole.Full(r) }

// todoWriter says whether r may change todos: a full device, or an extension token. The hub relays an extension's
// request only to the routes its granted scopes open (extwire.RouteScopes: todos.write), so reaching a todo write
// here already means the extension holds todos.write.
func todoWriter(r *http.Request) bool {
	return fullRole(r) || r.Header.Get(RoleHeader) == roleExtension
}

// store returns the assistant's current Store (nil when running without a database).
func (s *Service) store() Store {
	s.bindRelayBooks()
	return s.currentStore()
}

// currentStore reads the injected store without binding the relay books (their load callbacks use it).
func (s *Service) currentStore() Store {
	if fn := s.storeFn.Load(); fn != nil && *fn != nil {
		return (*fn)()
	}
	return nil
}
func (s *Service) publishPlacements(ctx context.Context, event assistantwire.UIPlacementInvalidation) {
	s.broadcastEvent(ctx, assistantwire.UIPlacementChangedEvent{Type: assistantwire.UIPlacementChangedType, UIPlacementInvalidation: event})
}
func (s *Service) uiPlacementsStore() uiplacementshttp.Store {
	st, _ := s.store().(uiplacementshttp.Store)
	return st
}
func (s *Service) listsBot() bool { return fleetinventory.ListsBot(s.devs) } // the default of Android's Bots section (#42489)
func uiPlacementsReleased() uiplacementscatalog.ReleasedSource {
	return uiplacementscatalog.DefaultReleasedSource()
}

// storeInstalled: a store accessor is installed (New installs one; a bare Service has none).
func (s *Service) storeInstalled() bool { return s.storeFn.Load() != nil }

// storeAccessor returns the installed store accessor (nil on a bare Service created without New).
func (s *Service) storeAccessor() func() Store {
	if fn := s.storeFn.Load(); fn != nil {
		return *fn
	}
	return nil
}

// setStore installs fn as the store accessor. Production sets it once in New; tests swap it through setStore so
// background readers calling s.store() synchronize with the swap.
func (s *Service) setStore(fn func() Store) {
	if fn == nil {
		fn = func() Store { return nil }
	}
	if database, ok := fn().(interface{ UseTodoState(db.TodoStateMachine) }); ok {
		database.UseTodoState(statestore.Machine{})
	}
	s.storeFn.Store(&fn)
	s.bindRelayBooks()
	traytell.Invalidate()
}

// runCtx ends when the service stops: Run's context; background before Run (tests).
func (s *Service) runCtx() context.Context {
	if p := s.running.Load(); p != nil {
		return *p
	}
	return context.Background()
}

// owner is how the assistant calls the user: manager.json's assistant.owner, else the Chinese word for "user".
func (s *Service) owner(ctx context.Context) string {
	if o := strings.TrimSpace(s.hello(ctx).Owner); o != "" {
		return o
	}
	return "用户"
}

// hello is the hub's answer to manager.hello (Hub.Hello); an error or nil hub leaves it empty.
func (s *Service) hello(ctx context.Context) Hello {
	hub := s.currentHub()
	if hub == nil {
		return Hello{}
	}
	h, err := hub.Hello(ctx)
	if err != nil {
		s.logf("assistant: hello: %v", err)
		rejectTodoListCache(ctx)
	}
	return h
}

// todosConfig returns manager.json's optional todos section overlaid on the hub's hello (nil when unset: all off).
func (s *Service) todosConfig(ctx context.Context) *assistantwire.TodosConfig {
	return s.hello(ctx).Todos
}

// lang is the user's language (the hub's hello, docs/protocol/i18n.md "Protocol"): what the assistant's own texts for people are
// written in when no request is in front of them (task notices, cards, records in a conversation).
func (s *Service) lang(ctx context.Context) i18n.Lang {
	lang := i18n.Lang(s.hello(ctx).Locale).Or(i18n.Default)
	observeTodoListInput(ctx, lang, s.lang)
	return lang
}

// call is a DeviceCall whose answer is read into out (nil: not read).
func (s *Service) call(ctx context.Context, device, method string, params, out any) error {
	var pass *safetyrefusal.Pass
	if method == DeviceAssistantSend || a2aDeliveryMethod(method) { // first, so that a message that has to wait leaves nothing written
		var err error
		if pass, err = s.relays.refusals.Admit(ctx, params, func(id string) bool { return s.refused(ctx, device, id) }); err != nil {
			return err
		}
		defer pass.Close()
	}
	wireMethod := method
	method = devicewire.SessionPolicyMethod(method)
	if !dispatchguard.WakeBypassed(ctx) {
		if err := s.goalWakeBeforeSend(ctx, device, method, params); err != nil {
			return beforeNodeWrite(method, rpc.NotSent(err))
		}
	}
	kept, before := "", (func(string) (bool, error))(nil) // a visitor's start: kept as theirs under the id it is given, and the one it answers unless known before (larkxdm/visitor_starts.go)
	if p := larkxComponent(s).StartRequest(params, agentnaming.StartsSession(method) || method == DeviceAssistantSend); agentnaming.StartsSession(method) || method == DeviceAssistantSend && p["session_id"] == nil || method == "assistant.aside" {
		todo, _ := s.todoNow(cmp.Or(p["todo_creation_id"], p["creation_id"], ctx.Value(placementTaskKey{}), any("")).(string)) // the to-do it is for
		from, _ := ctx.Value(startFromKey{}).(string)                                                                          // else what started it
		visitorRoot := cmp.Or(requestrole.Visitor(ctx), s.visitor(ctx, "", cmp.Or(todo.Origin, from)))
		root, known, err := larkxComponent(s).KeepStart(ctx, visitorRoot, cmp.Or(todo.Origin, from), device, method, p, s.startRuns, func(ctx context.Context, machine string) (func(string) (bool, error), error) {
			given, _ := p["new_session_id"].(string)
			if method != DeviceAssistantSend && p["launcher"] != "codex" {
				given = ""
			}
			return s.knownBefore(ctx, machine, given, visitorRoot)
		})
		if kept, before = root, known; err != nil {
			return beforeNodeWrite(method, rpc.NotSent(err)) // (guest.go)
		} else if root != "" {
			defer larkxComponent(s).EndBinding(p)
			params = p // a typed request too: as kept, under the id it is given
		} else if known != nil {
			defer known("") // the owner's: under way until it answers, or is not sent (unless its answer was lost)
		}
	}
	sessionSend := method == DeviceSessionSend || method == DeviceSessionSendOnce || a2aDeliveryMethod(method)
	// A write is checked/counted under the guard's read side, never held across the node call (#18578).
	if conversationWrite(method) {
		leave, err := s.admitConversationWrite(ctx, params, func() error { return s.conversationParamsAvailable(ctx, device, params) })
		if err != nil {
			return beforeNodeWrite(method, err)
		}
		defer leave()
		defer s.todoListResponses.sessions.Invalidate(device)
	} else if method != DeviceSessionGet && method != "session.unwatch" {
		if err := s.conversationParamsAvailable(ctx, device, params); err != nil {
			return beforeNodeWrite(method, err)
		}
	}
	if method == DeviceSessionItems || method == DeviceAssistantHandoff || method == "session.item" || method == "session.image" ||
		method == proto.MethodSessionInputPreviews || method == proto.MethodSessionItemsWindow || method == proto.MethodSessionSwarm {
		raw, err := json.Marshal(params)
		if err != nil {
			return err
		}
		if result, handled, err := s.logicalCall(ctx, device, method, raw); handled {
			if err != nil || out == nil {
				return err
			}
			return json.Unmarshal(result, out)
		}
		if result, handled, err := s.historyCall(ctx, device, method, raw); handled {
			if err != nil || out == nil {
				return err
			}
			return json.Unmarshal(result, out)
		}
	}
	taken := false // the node took this send (or may have): a direction's notes block it carried counts as given
	if p, ok := params.(map[string]any); ok && agentnaming.StartsSession(method) {
		models.SessionStartModelSource(p, func(id string) modelhttp.Source { return s.conversationModelSource(ctx, device, id) })
	}
	if p, ok := params.(map[string]any); ok && (method == DeviceAssistantSend || method == DeviceAssistantWarm || sessionSend ||
		method == assistantwire.DeviceAssistantAnswerAgain || method == assistantwire.DeviceAssistantResumeTurn) {
		id, _ := p["session_id"].(string)
		if id != "" {
			if _, trusted := p["model_source"].(modelhttp.Source); !trusted {
				p["model_source"] = s.conversationModelSource(ctx, device, id)
			}
			if method == DeviceAssistantSend || method == assistantwire.DeviceAssistantAnswerAgain || method == assistantwire.DeviceAssistantResumeTurn {
				s.putConversationCategories(ctx, device, id, p)
			}
		} else if method == DeviceAssistantWarm {
			p["model_source"] = modelhttp.Source{Role: "main"}
		}
		carried := ""
		if method == DeviceSessionSendOnce || method == assistantwire.DeviceAssistantAnswerAgain ||
			method == DeviceSessionSend || method == DeviceAssistantSend {
			carried = directionowner.NotesMessage(p)
		}
		pctx, carry := directionowner.WithNotesCarry(ctx, carried)
		ctx = pctx
		// Settled however this returns: a send refused before it left was not taken (direction_notes.go).
		defer func() { s.directions().SettleNotes(ctx, carry, taken) }()
		if err := s.putSupervisionInstructions(pctx, device, id, p); err != nil {
			return beforeNodeWrite(method, err)
		}
		if method == DeviceAssistantSend || sessionSend || method == assistantwire.DeviceAssistantResumeTurn {
			// Initial assistant.send starts do not pass through SendParams, and Inbox continuations use session.send.
			// The hub forwards session.send_once to the same node entry, so attest it here before that forwarding too.
			// Attest the explicit ordinary/unknown decision on every manager-owned node send.
			newConversation := method == DeviceAssistantSend && id == ""
			startOrigin := ""
			if newConversation {
				startOrigin, _ = p["origin"].(string)
			} else {
				delete(p, "origin") // an existing conversation trusts only the manager's origin book
			}
			origin, originKnown := s.managerOriginDecision(ctx, device, id, startOrigin, newConversation)
			delete(p, "origin_known")
			if originKnown {
				p["origin_known"] = true
			}
			if origin != "" {
				p["origin"] = origin
			}
			if err := s.putInboxPermissionMode(ctx, device, id, p, origin, originKnown); err != nil {
				return beforeNodeWrite(method, err)
			}
			if !originKnown || (origin != "" && origin != conversationhistory.OriginTask) || p["is_main"] == true {
				delete(p, devicewire.LegacyTaskExecution)
			}
			if sessionSend {
				cfg := s.settings(ctx)
				if id != "" && id == cfg.Main && device == cfg.mainRouteMachine() {
					p["is_main"] = true // internal sends must not restart main on ordinary-chat compaction settings
				}
			}
		}
	}
	roundKind := "" // the round the message starts, when it is one the owner did not start (owner_preempt.go)
	if p, ok := params.(map[string]any); ok && (method == DeviceAssistantSend || sessionSend) {
		if text, ok := p["text"].(string); ok {
			source, _ := p["message_source"].(*proto.MessageSource)
			if id, _ := p["session_id"].(string); source != nil && method == DeviceAssistantSend {
				// What the round it starts is spent on (availability/availability.go). Only a source the sender named: a relay
				// without one is noted by deliverRelay, and one read off the text below is not what started it.
				s.availability().AvailInput(device, id, source.Kind, time.Now())
			}
			if source == nil {
				source = prompts.ItemSource(proto.Item{Role: "user", Kind: proto.KindText, Text: text})
			}
			roundKind = prompts.BackgroundRoundKind(text, source)
			if source != nil {
				p["message_source"] = source
				p["text"] = prompts.MessageSourceText(text, source)
			}
			s.autonomyEngine().TrackTurnSource(s.canonical(device), p, source, meetingSource(p), time.Now())
		}
	}
	if p, ok := params.(map[string]any); ok && sessionSend {
		if id, _ := p["session_id"].(string); id != "" {
			s.workTold(device, id) // the turn it starts is this manager's doing, not the owner's hand (setup_suggest.go)
		}
	}
	laterTaken := func(bool) {}
	if p, ok := params.(map[string]any); ok && method == DeviceAssistantSend {
		// What conversation_send with wake: false kept for this conversation goes in with this message (relay_later.go).
		var err error
		laterTaken, err = s.withRelayLater(ctx, device, p)
		if err != nil {
			return beforeNodeWrite(method, err)
		}
	}
	if p, ok := params.(map[string]any); ok && method == DeviceAssistantSend {
		if id, _ := p["session_id"].(string); id != "" {
			// Manager-initiated turns into an existing conversation (relays, scheduled runs, etc.) never originate
			// from a user device; clear any prior human turn's origin device before dispatch.
			s.clearConversationOriginDevice(id)
		}
		// The node reads a missing is_main as false, and is_main is part of what a process runs: a relay into the main
		// conversation (deliverRelay) without it started that conversation, or restarted it when idle, on the ordinary
		// compaction limits (#3028). Only this manager knows which conversation is main; what a sender set stands.
		if _, set := p["is_main"]; !set {
			id, _ := p["session_id"].(string)
			cfg := s.settings(ctx)
			p["is_main"] = id != "" && cfg.Main == id && cfg.mainRouteMachine() == device
		}
		sid, _ := p["session_id"].(string)
		relaypriority.EnforceMachineCallbackInterject(p, s.settings(ctx).Process.On(processpolicy.InterjectKey), relaypriority.BoolPtrOn(s.settings(ctx).RelayNoInterruptOwnerTurn), s.a2aOwnerTurnActive(sid, time.Now()))
	}
	if p, ok := params.(map[string]any); ok && (method == DeviceAssistantSend || sessionSend) {
		id, _ := p["session_id"].(string)
		cfg := s.settings(ctx)
		// The idle/turn-end compaction policy travels with the main conversation and every
		// current direction lead; the node gates its unattended-delivery and release
		// compaction on this policy being present (#15318 window delivery alone was not enough).
		role := ""
		switch {
		case id != "":
			role = s.compactRole(ctx, cfg, device, id)
		case p["is_main"] == true:
			// A brand-new main start carries is_main but no session_id yet; the role is main by
			// the manager's attestation, mirroring the pre-change is_main-only behavior.
			role = "main"
		}
		if role != "" {
			p["idle_compaction"] = s.settings(ctx).IdleCompact.MainPolicy()
			if id != "" {
				s.noteMainAutoCompactInput(device, id)
			}
		}
	}
	if p, ok := params.(map[string]any); ok && (method == DeviceAssistantSend || sessionSend) {
		// Every manager-owned send into an existing conversation attests the cache refresh role here, not only those
		// through sendModel: a leader's supervision digest, a relay, an A2A delivery or an Inbox continuation can be
		// what starts the process, and the node mounts the refresh proxy only at a start (#12786). A new conversation's
		// start (no id yet) keeps what start put; whatever a caller set for an existing one is replaced.
		if id, _ := p["session_id"].(string); id != "" {
			cfg := s.settings(ctx)
			s.putCacheKeepalive(ctx, device, id, cfg.Main == id && cfg.mainRouteMachine() == device, p)
		}
	}
	if p, ok := params.(map[string]any); ok && (method == DeviceAssistantSend || method == DeviceAssistantWarm || sessionSend || method == assistantwire.DeviceAssistantResumeTurn) {
		// The window the main conversation and each direction's lead are held to (main_compact_window.go), as sendModel
		// puts it: a start, a relay, an internal message (a lead's supervision digest, #15318) and the spare warmed for
		// the main conversation's next start carry it, or the node starts the conversation again on its launcher's
		// window (and never adopts the spare). Put on every send, a value a caller set included: the node applies the
		// window that comes with any conversation, so only this manager says which ones are held to it.
		sid, _ := p["session_id"].(string)
		nid, _ := p["new_session_id"].(string)
		id := cmp.Or(sid, nid) // #41213: a new main's first send has only the preassigned id
		cfg := s.settings(ctx)
		role := s.compactRole(ctx, cfg, device, id)
		putMainCompactWindow(ctx, s, cfg, device, id, p, role != "" || s.supervisionRoleOf(ctx, id).IsLeader())
		// The manager alone attests the leader role; overwrite any caller-supplied value so a
		// non-leader conversation cannot open the node's leader idle-compaction gate.
		if role == "leader" {
			p["is_leader"] = true
		} else {
			delete(p, "is_leader")
		}
		// Interactive Claude Code (#10058) and follows_setting key the node's process (processpolicy.Settings.PutSend).
		s.settings(ctx).Process.PutSend(id, s.supervisionPolicyOf().FollowsSetting(ctx, id), p)
	}
	if p, ok := params.(map[string]any); ok && models.StartScopeMethods[method] {
		// A Persona-managed provider out of this computer's scope does not run there (models_launchers_scope.go).
		if name, _ := p["launcher"].(string); name != "" {
			scopeMachine := device
			if id, _ := p["session_id"].(string); id != "" {
				scopeMachine = s.logicalExecutionMachine(ctx, device, id)
			}
			if err := s.models().LauncherScopeErr(ctx, scopeMachine, name); err != nil {
				if method == DeviceAssistantSend {
					s.northStar().RecordManagerSend(device, p, nil, err) // a failed start or resume all the same (northstar/north_star.go)
				}
				return beforeNodeWrite(method, err)
			}
		}
	}
	if p, ok := params.(map[string]any); ok && (method == DeviceAssistantSend || sessionSend) &&
		p[holdPushesParam] != true && !(p[holdPushesParam] == false && roundKind == proto.SourceSupervision) && !meetingSource(p) {
		// A meeting's batch is no one speaking there either: its turn is a side exchange (meeting_turns.go).
		if id, _ := p["session_id"].(string); id != "" {
			if err := s.releasePushes(ctx, id); err != nil {
				laterTaken(false)
				return beforeNodeWrite(method, err)
			}
		}
	}
	endorsed, err := larkxComponent(s).EndorseNodeCall(method, params, kept, func(id string) string { return s.visitorOfNonGuest(ctx, device, id) }, func() bool { return s.nodeSupportsVisitor(device) })
	if err != nil {
		laterTaken(false)
		return beforeNodeWrite(method, rpc.NotSent(err))
	}
	params = endorsed
	var round *roundStart
	if p, ok := params.(map[string]any); ok && method == DeviceAssistantSend && !meetingSource(p) {
		round = s.roundStarting(device, p, roundKind) // read before the send: its conversation is working right after
	}
	taskRoot, taskSpaceHeld := taskSpaceRootFromContext(ctx)
	if taskRoot == "" && (method == DeviceSessionSend || method == deviceTaskStart) {
		if p, ok := params.(map[string]any); ok && (method == DeviceSessionSend || p["resume_session_id"] != nil) {
			taskRoot = s.attachTaskSpaceResume(ctx, device, method, p)
		}
	}
	if taskRoot != "" && !taskSpaceHeld && (method == DeviceSessionSend || method == deviceTaskStart) {
		unlock := s.lockTaskSpace(taskRoot)
		defer unlock()
	}
	assignmentAt := time.Now().UTC()
	ctx = memoryapp.DeferDispatch(ctx)
	ctx, wireParams := agyRelayWireParams(ctx, device, method, params)
	raw, err := json.Marshal(larkxComponent(s).PrepareVisitorStart(kept, wireParams))
	if err != nil {
		return beforeNodeWrite(method, err)
	}
	p := DeviceCall{Device: device, Method: nodeMethod(wireMethod, params), Params: raw}
	if devicewire.IsSessionStart(p.Method) {
		if del, ok := devicewire.ShareDelegationOf(ctx); ok {
			d := del
			p.ShareDelegation = &d
		}
	}
	a, channelStart := ctx.Value(channelStartKey{}).(*channelStartAttempt)
	if channelStart && method == DeviceAssistantSend {
		if device != a.machine {
			return beforeNodeWrite(method, errors.New("the channel start's computer changed"))
		}
		if a.epoch != "" {
			var payload assistantwire.ChannelStartPayload
			if err := json.Unmarshal(raw, &payload); err != nil {
				return beforeNodeWrite(method, err)
			}
			p.Method = assistantwire.DeviceChannelStart
			p.Params, err = json.Marshal(assistantwire.ChannelStartRequest{Epoch: a.epoch, ID: a.id, Params: &payload})
			if err != nil {
				return beforeNodeWrite(method, err)
			}
		}
	}
	cctx, cancel, bounded := toolnodewait.Bound(ctx, method, s.toolNodeWait) // a model's tool waits for a silent node only so long
	if channelStart && method == DeviceAssistantSend {
		a.issued = true
	}
	if attempted, ok := ctx.Value(launchAttemptedKey{}).(*atomic.Bool); ok && attempted != nil {
		attempted.Store(true)
	}
	res, err := larkxComponent(s).FirstMessage(device, method, params, s.nodeSession, func() (json.RawMessage, error) {
		res, err := s.callDevice(cctx, p)
		if err == nil && (sessionSend || agentnaming.StartsSession(method)) {
			s.tasks.sendsTaken.Took(device, memoryapp.SyncDispatch(ctx, params), time.Now()) // before any bookkeeping of the answer (agentSendNote.sent)
		}
		pass.Used(err == nil || relayInDoubt(err) || sendUnknown(err))
		return res, err
	})
	res, err = larkxComponent(s).KeepAnswer(ctx, kept, device, method, params, res, err, before) // answered under another id: kept theirs too, stopped, or refused (larkxdm/visitor_starts.go; FirstMessage: a waiting Codex's first message, the owner's start)
	params = memoryapp.SyncDispatch(ctx, params)
	if err != nil && sessionSend {
		if sent, ok := params.(map[string]any); ok {
			id, _ := sent["session_id"].(string)
			err = screencard.Refusal(ctx, s, proto.Session{MachineID: device, SessionID: id}, err)
		}
	}
	if bounded && err != nil && ctx.Err() == nil && errors.Is(context.Cause(cctx), toolnodewait.ErrNodeSilent) {
		lastReport := time.Duration(-1) // none known
		if s.devs != nil {
			if _, sample, _ := s.devs.MachineResources(device); sample != nil && !sample.ObservedAt().IsZero() {
				lastReport = max(time.Since(sample.ObservedAt()), 0)
			}
		}
		err = toolnodewait.NewSilentError(err, s.machineName(device), method, s.toolNodeWait, lastReport)
	}
	cancel()
	taken = (err == nil && !logicalQueuedOrDup(res)) || (err != nil && !sendNotTaken(err))
	s.turnResumeComponent().RecordManagerCall(ctx, device, method, params, res, taken)
	if taskRoot != "" && (method == DeviceSessionSend || method == deviceTaskStart) {
		s.noteTaskSpaceResult(ctx, taskRoot, device, res)
	}
	if err == nil && method != DeviceSessionGet && method != "session.unwatch" {
		err = afterNodeWrite(method, s.conversationParamsAvailable(ctx, device, params))
	}
	if err == nil {
		s.roundStartSent(round, res) // whose round it is, for the owner's next message (owner_preempt.go)
	}
	if err == nil && (method == DeviceSessionSend || method == DeviceSessionSendOnce) {
		if sent, ok := params.(map[string]any); ok {
			if id, _ := sent["session_id"].(string); id != "" {
				actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				s.notePersonaAssignment(actx, device, id, assignmentAt)
				cancel()
			}
		}
	}
	if err == nil && agentnaming.StartsSession(method) {
		if started, ok := agentnaming.DesktopStartCalled(params, res); ok {
			s.agentNaming().NameDesktopStart(device, started) // a session it made in Claude's desktop app (agentnaming)
		}
	}
	laterTaken(err == nil)
	if sent, ok := params.(map[string]any); ok && method == DeviceAssistantSend {
		s.northStar().RecordManagerSend(device, sent, res, err) // the north star's availability (northstar/north_star.go)
		s.autonomyEngine().TrackSendAnswer(s.canonical(device), sent, res, err == nil, err != nil && (sendNotTaken(err) || refusedForGood(err) || supervisequeue.IsConversationBusy(err)), time.Now())
	} else if ok && err == nil && (method == DeviceSessionSend || method == DeviceSessionSendOnce) {
		s.autonomyEngine().TrackInputQueued(s.canonical(device), sent, res, time.Now()) // an input queued ahead (autonomy/taint)
	}
	if err != nil || out == nil || len(res) == 0 {
		return err
	}
	return afterNodeWrite(method, json.Unmarshal(res, out))
}
func logicalQueuedOrDup(res json.RawMessage) bool {
	if len(res) == 0 {
		return false
	}
	var r struct {
		Delivered string `json:"delivered"`
		Duplicate bool   `json:"duplicate"`
	}
	return json.Unmarshal(res, &r) == nil && (r.Delivered == logicalhistory.LogicalDeliveredLater || r.Duplicate)
}

// appCall is an AppCall whose answer is read into out (nil: not read).
func (s *Service) appCall(ctx context.Context, app, method string, params, out any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	p := AppCall{AppID: app, Method: method, Params: raw}
	res, ok, err := s.localFleetAppCall(ctx, p) // the interaction queue (fleet_routes.go)
	if !ok {
		res, err = roundbind.DoSend(ctx, func(fctx context.Context) (json.RawMessage, error) { return s.hub.AppCall(fctx, p) })
	}
	if err != nil || out == nil || len(res) == 0 {
		return err
	}
	return json.Unmarshal(res, out)
}

// sessions are a machine's sessions as the apps get them; ErrNoDevice when the hub has no such machine.
func (s *Service) sessions(ctx context.Context, machine string) ([]proto.Session, error) {
	list, _, err := s.sessionsMuted(ctx, machine)
	return s.deletionRows(ctx, machine, list, false), err
}

// sessionsMuted is sessions, and which of them are muted (the agent or its space: pushes off), by session id, as
// sessions.list says.
func (s *Service) sessionsMuted(ctx context.Context, machine string) ([]proto.Session, map[string]bool, error) {
	list, muted, _, err := s.sessionsMutedWithCompleteness(ctx, machine)
	return list, muted, err
}
func (s *Service) sessionsMutedWithCompleteness(ctx context.Context, machine string) ([]proto.Session, map[string]bool, bool, error) {
	if list, muted, complete, ok, err := s.localSessionsComplete(ctx, machine); ok {
		return list, muted, complete, err
	}
	var res struct {
		Sessions   []proto.Session `json:"sessions"`
		Muted      []string        `json:"muted"`
		Incomplete bool            `json:"incomplete"`
	}
	err := s.call(ctx, machine, DeviceSessionsList, map[string]any{}, &res)
	muted := make(map[string]bool, len(res.Muted))
	for _, id := range res.Muted {
		muted[id] = true
	}
	return res.Sessions, muted, err == nil && !res.Incomplete, err
}
func fetchSession(ctx context.Context, s *Service, machine, id string) (proto.Session, bool, error) {
	var res struct {
		Session proto.Session `json:"session"`
		OK      bool          `json:"ok"`
	}
	if err := s.call(ctx, machine, DeviceSessionGet, map[string]any{"session_id": id}, &res); err != nil {
		return proto.Session{}, false, err
	}
	if res.OK {
		limitwait.DecorateFetched(&res.Session) // keeps a transient error's recovery time (#34892)
	}
	return res.Session, res.OK, nil
}

// session is one session as the hub currently caches it. Callers that act on absence
// (returning "no agent", stopping/restarting, or declaring a session gone) must use
// sessionState or findAgent* so a lagging cache is distinguished from confirmed absence.
func (s *Service) session(ctx context.Context, machine, id string) (proto.Session, bool) {
	sess, ok, _ := fetchSession(ctx, s, machine, id)
	return sess, ok
}

// sessionState resolves machine/id into a three-state presence result: present in the
// hub cache, confirmed missing on a listed live node connection, or unknown (RPC error,
// unlisted/offline connection, or live node contradicting the cache).
func (s *Service) sessionState(ctx context.Context, machine, id string) (proto.Session, sessionPresence, error) {
	sess, ok, err := fetchSession(ctx, s, machine, id)
	if err != nil {
		if errors.Is(err, ErrNoDevice) {
			return proto.Session{}, sessionPresenceMissing, err
		}
		return proto.Session{}, sessionPresenceUnknown, err
	}
	if ok {
		return sess, sessionPresencePresent, nil
	}
	return proto.Session{}, s.probeUnlistedSession(ctx, machine, id, false), nil
}

// standalone: the assistant runs with neither a hub nor a devices layer (a test's, an embedder's), so there is no
// computer to sync with.
func (s *Service) standalone() bool { return s.hub == nil && s.devs == nil }

// devices are the user's machines.
func (s *Service) devices(ctx context.Context) []Device {
	return slices.Clone(s.deviceInventory(ctx).Devices)
}

// device is the machine by id; false when the hub has none.
func (s *Service) device(ctx context.Context, id string) (Device, bool) {
	d, ok, _ := s.deviceWithErr(ctx, id)
	return d, ok
}

// startParams are what a new conversation starts with.
type startParams struct {
	modelSource         modelhttp.Source
	TaskModel           *ModelBinding
	MachineID           string
	Cwd                 string
	TaskExecution       bool
	LegacyTaskExecution bool
	PromptSelections    bool
	Visitor             bool                 // not the owner's (StartParams.Visitor): a task a conversation not the owner's scheduled
	DMVisitor           string               // whose private-DM visitor's tree (StartParams.DMVisitor): a task one of theirs scheduled
	Text                string               `json:"text"`
	PermissionMode      string               `json:"permission_mode,omitempty"`
	Purpose             string               `json:"purpose,omitempty"` // the model configuration's purpose; "" is the assistant's
	Space               string               `json:"space,omitempty"`   // "health" starts it in the health space (docs/assistant/health.md)
	Origin              string               `json:"origin,omitempty"`  // where it comes from (origins.go); "" is the user's
	OriginRef           string               `json:"origin_ref,omitempty"`
	Source              *proto.MessageSource `json:"source,omitempty"`
	// NewSessionID starts the conversation under this id (a Claude Code one; another agent picks its own).
	NewSessionID string `json:"new_session_id,omitempty"`
}

// kbReady: there is a knowledge base (kb.go; on, opened or about to).
func (s *Service) kbReady(ctx context.Context) bool { return s.knowledge.On(ctx) }

// push asks the hub to push n to the user (notify.request).
func (s *Service) push(ctx context.Context, n Notification) {
	_, _ = s.pushResult(ctx, n)
}

// pushResult is push with the hub's answer: Held/reason say ln mode kept the notice for the briefing instead of
// alerting the phone (notify_user shows that to the model).
func (s *Service) pushResult(ctx context.Context, n Notification) (NotifyResult, error) {
	n.Kind = NotifyPush
	if n.CardID != "" {
		n.ID = "card:" + n.CardID // a card's push asked for again replaces the one the phone shows (managerPushCollapseID)
	} else if n.ID == "" {
		n.ID = "ntf_" + randomHex(8)
	}
	// A track's push_cap holds the level (track_attention.go).
	s.notifyGate().CapPush(ctx, &n)
	s.applyTodosV2PushAttention(ctx, &n)
	src := cardSourceOf(ctx)
	n.GateClass = cardGateClass(src, n)
	if n.Asked { // the conversation pushed what matters itself: its own finished push is left out (fleet_push.go)
		s.fleet.done.NoteAsked(n.SessionID, time.Now())
	}
	ctx = withCardLedger(ctx, src, n.SessionID)
	if held, ok := pushgrade.LocalUnverifiedP0Hold(n, s.hello(ctx).UnverifiedP0Held); ok {
		s.noteCardResult(ctx, src, n, held)
		return held, nil
	}
	res, err := s.hub.NotifyRequest(ctx, NotifyRequest{Notification: n})
	if err != nil {
		s.logf("assistant: push: %v", err)
	} else {
		s.noteCardResult(ctx, "", n, res) // its source is on ctx (withCard; card_layers.go)
		if res.Held && pushgrade.IsDecisionGateHeldReason(res.Reason) && !n.Asked && !callerRecordsNotification(src) {
			s.recordNotification(ctx, notificationEntry{
				id:         n.ID,
				kind:       assistantwire.NotificationKindNotifyUser,
				source:     cmp.Or(src, cardUntagged),
				title:      n.Title,
				body:       n.Body,
				machineID:  n.DeviceID,
				sessionID:  n.SessionID,
				space:      n.Track,
				held:       true,
				heldReason: res.Reason,
			})
		}
	}
	return res, err
}

// callerRecordsNotification reports card sources whose pushResult caller writes its own richer notification record.
func callerRecordsNotification(src string) bool {
	return slices.Contains([]string{cardKBHistory, cardKBOutage, cardHealthClaim, cardStaleTodoOwner, cardScheduleFailed, cardScheduleRecovered, cardScheduleSkipped, cardScheduleStreak, cardScheduleLimitRetry, cardOwnerAccepted}, src)
}

// event tells the apps what changed (ws.broadcast: the hub sends ev to them as it is).
func (s *Service) event(ctx context.Context, ev map[string]any) {
	if kind, _ := ev["type"].(string); conversationContentEvent(kind) {
		id, _ := ev["conversation"].(string)
		if s.conversationIDAvailable(ctx, id) != nil {
			return // a deleted conversation's content goes to nobody
		}
	}
	s.broadcastEvent(ctx, ev)
}

// conversationEvent sends the apps ev, an event with conversation's content, unless that conversation was deleted
// (the typed form of event's check, #15397 P7).
func (s *Service) conversationEvent(ctx context.Context, conversation string, ev any) {
	if s.conversationIDAvailable(ctx, conversation) != nil {
		return // a deleted conversation's content goes to nobody
	}
	s.broadcastEvent(ctx, ev)
}
func (s *Service) currentHub() Hub {
	s.hubMu.Lock()
	hub := s.hub
	s.hubMu.Unlock()
	return hub
}
func (s *Service) broadcastEvent(ctx context.Context, ev any) {
	if hub := s.currentHub(); hub != nil {
		if raw, err := json.Marshal(ev); err == nil {
			hub.Broadcast(ctx, Broadcast{Message: raw})
		}
	}
}

// publish reports the whole snapshot (manager.snapshot) after a change.
func (s *Service) publish(ctx context.Context)                 { s.publishSnapshot(ctx, true) }
func (s *Service) publishSnapshot(ctx context.Context, d bool) { s.publishSnapshotMode(ctx, d, false) }
func (s *Service) publishSnapshotMode(ctx context.Context, directions, force bool) {
	finishFleet := s.commitSnapshotMode(ctx, directions, force)
	s.fleet.followUp(finishFleet)
	if directions {
		s.directionsSoon()
	}
}

func (s *Service) commitSnapshotMode(ctx context.Context, directions, force bool) func() {
	s.seedFleetSessionViews(fleetinventory.WithDeferredSeedTagRefresh(ctx))
	if err := s.ensureTodosLoaded(ctx); err != nil {
		s.logf("assistant: snapshot: to-dos: %v", err)
	}
	s.loadWorkReport(ctx)
	pre := s.prefs.profile.Preload(ctx, s.store, withProfileDigest, s.logf)
	s.pubMu.build.Lock()
	snap, slim := s.snapshotWith(ctx, pre), s.hello(ctx).SlimSnapshot
	s.pubMu.Lock()
	snap = s.addSnapshotCards(ctx, snap)
	s.seq++
	snap.Epoch, snap.Seq, snap.At = s.epoch, s.seq, time.Now().UTC()
	finishFleet := s.fleetKeepSnapshot(snap)
	if finishFleet != nil {
		snap.Interactions = nil
	} else if s.fleetOn() {
		finishFleet = s.refreshUnknownTagMachines
	}
	if directions {
		s.directionTreeSoon()
	}
	ticket := s.pubMu.sender.Enqueue(fleetinventory.SlimSnapshot(snap, slim), force)
	s.pubMu.Unlock()
	s.pubMu.build.Unlock()
	if err := s.pubMu.sender.Deliver(ctx, ticket, func(ctx context.Context, out Snapshot) error {
		_, err := s.currentHub().Snapshot(ctx, out)
		return err
	}); err != nil && !errors.Is(err, ErrStaleSnapshot) {
		s.logf("assistant: snapshot: %v", err)
	}
	return finishFleet
}

func (s *Service) Resync(ctx context.Context) {
	s.publishSnapshotMode(ctx, true, true)
	s.fleet.sidebar.PublishObserved(s.managerIdentity(), func(event assistantwire.SidebarEvent) {
		s.broadcastEvent(ctx, assistantwire.SidebarEvent{Type: "assistant_settings", Manager: event.Manager, Sidebar: event.Sidebar})
	})
}
func (s *Service) seedBookSessionViews(ctx context.Context, cfg Settings) (map[string]*SessionView, func(string, string) *SessionView, map[string]titlebook.View, bool) {
	views := map[string]*SessionView{}
	view := func(id, machine string) *SessionView {
		return swarmboard.SessionViewOf(views, id, func() string { return machine })
	}
	titles, ok := s.titles.Snapshot()
	partial := !ok
	for id, t := range titles {
		view(id, t.MachineID()).Title = t.Title()
	}
	archived, ok := s.archive().Machines()
	partial = partial || !ok
	opened, ok := s.origins().All(context.Background())
	partial = partial || !ok
	for id, o := range opened {
		if cur := views[id]; cur != nil && cur.MachineID != "" && !o.OnMachine(cur.MachineID, s.sameMachine) {
			continue
		}
		v := view(id, o.Machine())
		v.Origin, v.OriginRef, v.OpenedBy = o.Kind(), o.Ref(), o.Extension()
		// Inbox processing belongs to its item, not Recent; keep it archived without changing saved origin.
		v.Archived = o.Is(conversationhistory.OriginInbox) && id != cfg.Main
	}
	partial = !s.webPublish.agents.OverlaySessionViews(ctx, s.store(), s.logf, views, s.sameMachine) || partial
	for id, machine := range archived {
		view(id, machine).Archived = true
	}
	tagRecords, ok := s.conversationTagsRecords()
	partial = partial || !ok
	for id, rec := range tagRecords {
		if rec != nil && len(rec.Tags) > 0 {
			view(id, rec.MachineID).Tags = slices.Clone(rec.Tags)
		}
	}
	picks, ok := s.models().ModelPicksSet()
	partial = partial || !ok
	activeIDs := s.supervisors(ctx).ActiveIDs(ctx)
	pinned := s.models().PinnedPicks(ctx, cfg.Main, activeIDs, picks)
	for id, p := range picks {
		pick := p.ProtoPick()
		pick.Pinned = pinned[id]
		view(id, p.MachineID).ModelPick = pick
	}
	convpins.ApplyPlacementViews(views, view, cfg.Lists.Placements(), cfg.Main, cfg.BackgroundSupervisor, activeIDs, validSessionID)
	return views, view, titles, partial
}

func (s *Service) snapshot(ctx context.Context) Snapshot {
	return s.snapshotWith(ctx, s.prefs.profile.Preload(ctx, s.store, withProfileDigest, s.logf))
}

// Only the preloaded profile and in-memory updates are available under the build lock.
func (s *Service) snapshotWith(ctx context.Context, pre settings.ProfileSnapshotLoad[storedSettings]) Snapshot {
	_, savedOK, last, _ := s.prefs.profile.ResolveForSnapshot(pre)
	if !savedOK {
		rejectTodoListCache(ctx)
	}
	raw, _ := settings.ProfileValue(last)
	cfg := s.effective(ctx, raw)
	// Schedule location and cold relay and Inbox loads run through shared callbacks.
	ctx = context.WithValue(ctx, &s.prefs.profile, &cfg)
	views, view, titles, partial := s.seedBookSessionViews(ctx, cfg)
	hosted := func(id string) *SessionView { // a missing row's computer is the one hosting id
		return swarmboard.SessionViewOf(views, id, func() string { return s.directionMachine(ctx, cfg, id) })
	}
	directions, ok := s.directions().Views(ctx)
	snap := Snapshot{Partial: partial || !ok, TasksKernel: true}
	for id, d := range directions {
		hosted(id).Direction = d
	}
	// Show active names from the direction tree without changing the stored titles.
	for id, name := range s.directionSessionNames(ctx, cfg, titles) {
		if d := s.directions().Of(id); name != "" && (d == nil || d.Outside == nil) {
			hosted(id).Title = name
		}
	}
	snap.Tasks = s.schedule().TaskViews(ctx)
	snap.Todos = s.loadedTodoReport()
	snap.Profile = s.profileWith(ctx, cfg, savedOK, snap.Tasks, snap.Todos)
	snap.Channels = s.channels().Report()
	snap.Partial = snap.Partial || snap.Tasks == nil || snap.Todos == nil || snap.Profile == nil || snap.Channels == nil
	queued, ok := s.queuedRelaysWith(context.WithoutCancel(ctx))
	snap.Partial = snap.Partial || !ok
	for id, q := range queued {
		hosted(id).Queued = q
	}
	kept, ok := s.keptMessages().Views(ctx)
	snap.Partial = snap.Partial || !ok
	for id, q := range kept {
		for _, k := range q {
			v := view(id, k.Machine)
			v.Undelivered = append(v.Undelivered, k.Shown()) // the owner's messages that could not go in (assistant/undelivered)
		}
	}
	logicalKept, ok := s.logicalHistory().LogicalUndeliveredViews(ctx)
	snap.Partial = snap.Partial || !ok
	for key, q := range logicalKept {
		v := view(key[1], key[0])
		v.Undelivered = append(v.Undelivered, q...) // a logical conversation's input that has not gone in (logical_undelivered.go)
	}
	s.relays.mu.Lock()
	waiting := safetyrefusal.Waiting(s.relays.st.SetupNotified, func(id string) int { return s.relays.st.Queue.Waiting(id) })
	s.relays.mu.Unlock()
	for id, n := range waiting {
		hosted(id).UpdatesPausedCount = n
	}
	for _, id := range s.heldConversations() {
		hosted(id).Supervising = true // a supervision message started its turn: not pushed (supervise_digest.go)
	}
	if cfg.Main != "" { // Keep the machine supplied by earlier runtime fields when they created the row.
		view(cfg.Main, cfg.mainRouteMachine()).Title = mainTitle // never its first message, a model's name or a rename (#1313)
	}
	s.kernel.Snapshot(ctx, &snap)       // the modules' parts (the Inbox's), before snap.Work: fleetKeepSnapshot reads both
	snap.Work = s.loadedWorkReport(ctx) // before the cards: they are read back with it
	snap.Partial = snap.Partial || snap.Work == nil
	snap.Sessions = make([]SessionView, 0, len(views))
	for _, v := range views {
		snap.Sessions = append(snap.Sessions, *v)
	}
	sort.Slice(snap.Sessions, func(i, j int) bool { return snap.Sessions[i].SessionID < snap.Sessions[j].SessionID })
	return snap
}
func (s *Service) addSnapshotCards(ctx context.Context, snap Snapshot) Snapshot {
	snap.Interactions = append(s.pendingQuestions(), s.workCards()...)
	reviews, ok := s.sessionReviewInteractions(ctx)
	snap.Interactions = append(snap.Interactions, reviews...)
	snap.Partial = snap.Partial || !ok
	return snap
}

// UserSpoke: the user is talking in the conversation again: back in the list, and it works for them, not for a chain
// of conversations.
func (s *Service) UserSpoke(ctx context.Context, r SessionRef) {
	s.userSpokeText(ctx, r, "")
}
func (s *Service) userSpokeText(ctx context.Context, r SessionRef, text string) {
	s.UserSpokeMessage(ctx, r, text, "", true)
}

// UserSpokeMessage is session.user_spoke as the hub tells it: the owner's text when a person's own app sent it, and
// the send's client_msg_id ("" from an older hub or a client that names none), which its session.assistant_sent
// carries too. Exported for the integration tests (autonomy/integration), which have no bus to tell it over.
func (s *Service) UserSpokeMessage(ctx context.Context, r SessionRef, text, clientMsgID string, countEngagement bool) {
	s.reactions().Promote(ctx, r.MachineID, r.SessionID)
	s.noteOrdinaryTurnStarted(ctx, r.SessionID)
	s.rememberTaskCloseExcerpt(r, text)
	s.rememberSessionActivity(ctx, r.MachineID, r.SessionID)
	wasFolded := countEngagement && s.agentPrefs().IsFolded(r.MachineID, r.SessionID)
	if countEngagement {
		s.fleet.list.UserMessage(ctx, activityHost{s}, r.MachineID, r.SessionID, time.Now().UTC())
	}
	s.clearSpawnedDone(r.MachineID, r.SessionID)
	s.availability().AvailOwnerSpoke(r, time.Now()) // before anything else: what the conversation is doing as the message comes (availability/availability.go)
	s.noteMainAutoCompactInput(r.MachineID, r.SessionID)
	if exitText(text) {
		s.retireTodoWork(false, [2]string{r.MachineID, r.SessionID}) // /exit or /quit starts no turn that could cancel the wake
	}
	s.agentDecisionSpoke(ctx, r, time.Now(), text)
	// A supervisor / direction conversation is never a task's active worker session, so the
	// Agent-chat path above finds nothing for it. Settle the needs_user cards it supervises by
	// reverse lookup instead (decision_supervisor_reply.go). Provenance-marked input is ignored.
	if s.ActiveTodoOf(r.MachineID, r.SessionID) == "" {
		s.supervisorDecisionSpoke(ctx, r, time.Now(), text, clientMsgID)
	}
	s.ownerHeard(r.SessionID)
	go s.ownerAppeared(context.WithoutCancel(ctx), "user_spoke", r.SessionID)
	s.clearToolLoop([2]string{r.MachineID, r.SessionID}, loopUserInput)
	s.progressMade(r.MachineID, r.SessionID, time.Now()) // told something: a new stretch (supervise_progress.go)
	// A meeting's turn under way is the user's from here on (meeting_turns.go).
	s.meetingHooks().TurnUserSpoke(r.MachineID, r.SessionID)
	s.autonomyEngine().ClearExternalDataTurnForUserSpoke(ctx, s.canonical(r.MachineID), r.SessionID, clientMsgID, text)
	s.clearAutopullQuietTurn(r.MachineID, r.SessionID)
	s.clearAutopullReplenishTurn(r.MachineID, r.SessionID)
	s.releasePushes(ctx, r.SessionID) // the new input may still be queued behind the supervision round
	s.withdrawWaitingCards(r.SessionID)
	s.askLaterSpoke(ctx, r.SessionID) // one asked without waiting stays up; that they wrote is kept (ask_later.go)
	s.archive().ReopenForMessage(r.MachineID, r.SessionID)
	unsnoozed, _ := s.agentPrefs().ClearSnooze(ctx, r.MachineID, r.SessionID, nil, false)
	dropped, promoted := s.suggestNext().Drop(r.MachineID, r.SessionID), s.agentPrefs().PromoteCaptured(ctx, r.MachineID, r.SessionID, wasFolded)
	if unsnoozed || dropped || promoted || s.supervisedQuietUnreadEnabled() || s.agentPrefs().UnreadQuietPolicy().Any() { // a message went in: its suggestion is spent (suggest_next.go) and quiet-unread surfaces
		s.publishSessions(r.MachineID)
	}
	s.userSpoke(r.SessionID, clientMsgID)
	if s.reporterStopped(ctx, r.SessionID) { // talked to again: its tasks are told to it again (#3308)
		s.setReporterStopped(ctx, r.SessionID, "")
	}
}

// TurnStarted: one of a task's agents is working; what was going to be done about an agent's last turn is off.
func (s *Service) TurnStarted(ctx context.Context, r SessionRef) {
	s.todoListResponses.sessions.Invalidate(r.MachineID)
	s.autonomyEngine().NoteExternalDataTurnStarted(s.canonical(r.MachineID), r.SessionID)
	if s.meetingHooks().TurnStarted(r.MachineID, r.SessionID, true) {
		return // a meeting's batch started it: a side exchange (meeting_turns.go)
	}
	s.fleet.cards.TurnStarted(r.MachineID, r.SessionID)
	s.turnStartedObserved(ctx, r, true, turns.StartRow{})
}

// turnStartedObserved: session r started a turn; row is the list's row that showed it (zero: the hub's own word).
func (s *Service) turnStartedObserved(ctx context.Context, r SessionRef, newTurn bool, row turns.StartRow) {
	s.noteOrdinaryTurnStarted(ctx, r.SessionID)
	s.tasks.quiet.Started(r.MachineID, r.SessionID) // a turn with no output before this one is over (task/quiet)
	s.taskWorking(ctx, r.MachineID, r.SessionID, row)
	s.workStartedObserved(ctx, r.MachineID, r.SessionID, time.Now(), newTurn)
	s.availability().AvailTurnStarted(r.MachineID, r.SessionID, newTurn, time.Now())
	s.viewsComp().PageTurnStarted(r.MachineID, r.SessionID, time.Now()) // a tap on a page it took up (views/pages_actions.go)
}

// TurnEnded: a task's agent may be done (in the background: it waits for the agents to settle), an agent's turn is
// triaged; a new conversation is named after its first turn.
func (s *Service) TurnEnded(ctx context.Context, r SessionRef) {
	ctx = s.observeEnd(ctx, r.MachineID, time.Now())
	s.todoListResponses.sessions.Invalidate(r.MachineID)
	s.clearDeliveryFollowupTurn(r.SessionID)
	s.a2aRecipientIdle(ctx, a2aRef{r.MachineID, r.SessionID})
	if ctx.Value(approvalEndHandledKey{}) == nil { // turnEndSeen did both already (fleet_sessions.go)
		clarifyFlow.TurnEnded(resolvePortFor(s), r.MachineID, r.SessionID)
		s.autonomyEngine().ClearExternalDataTurnOnTurnEnded(s.canonical(r.MachineID), r.SessionID)
	}
	meeting := s.meetingHooks().TurnEnded(r.MachineID, r.SessionID)
	if !meeting {
		end, known := ctx.Value(supervisionEndKey{}).(supervisionEnd)
		if !known {
			end = s.remedyTurnEnded(ctx, r.SessionID)
		}
		end.resolved(func(done supervisionEnd) {
			s.turnEnded(context.WithValue(ctx, supervisionEndKey{}, done), r, false)
		})
		return
	}
	s.turnEnded(ctx, r, meeting)
}

// turnEnded is TurnEnded; meeting: the turn was a meeting's batch's (meeting_turns.go), a side exchange that is
// neither a task's progress nor triaged, mirrored or a reason to name the conversation.
func (s *Service) turnEnded(ctx context.Context, r SessionRef, meeting bool) {
	s.tasks.quiet.Ended(r.MachineID, r.SessionID, time.Now()) // the turn a Stop interrupted, if one did (task/quiet)
	s.clearToolLoop([2]string{r.MachineID, r.SessionID}, loopTurnChanged)
	go s.viewsComp().RegisterInlineTurn(context.WithoutCancel(ctx), r)
	s.afterSettle(context.WithoutCancel(ctx), s.viewsComp().RegisterInlineTurnSettled, r.MachineID, r.SessionID)
	s.afterSettle(context.WithoutCancel(ctx), s.observeSettledToolItems, r.MachineID, r.SessionID)
	if !meeting {
		s.infoTagTurnEnded(ctx, r.SessionID)              // its categories are not known until it is tagged (info_use.go)
		s.infoTagTurnStart(ctx, r.MachineID, r.SessionID) // and its tagging starts now, not after the done delay
		s.backgroundRoundTurnEnded(ctx, r.SessionID, time.Now())
		s.availability().AvailTurnEnded(ctx, r.MachineID, r.SessionID, time.Now()) // an assistant conversation's round (availability/availability.go)
		s.viewsComp().PageTurnEnded(r.MachineID, r.SessionID, time.Now())          // the taps on pages it took up are answered (views/pages_actions.go)
		s.scheduleTaskTurnSettle(context.WithoutCancel(ctx), r.MachineID, r.SessionID)
		// A review's reviewer answered (supervise_autoreview.go, agents_session_review.go): task supervision's, ended by
		// the stop as the rest of it (stopTasks).
		s.tasks.judging.Go(context.WithoutCancel(ctx), "", func(ctx context.Context) { s.autoReviewTurnEnded(ctx, r.MachineID, r.SessionID) })
		go s.sessionReviewTurnEnded(context.WithoutCancel(ctx), r.MachineID, r.SessionID)
		go s.workTurnEnded(context.WithoutCancel(ctx), r.MachineID, r.SessionID)    // its triage (agents_work_turns.go)
		go s.channelTurnEnded(context.WithoutCancel(ctx), r.MachineID, r.SessionID) // a channel's answer, the sync mirror
	}
	// A usage limit marks the launcher there until it resets (launcher_health.go).
	s.afterSettle(context.WithoutCancel(ctx), s.models().LauncherLimitTurnSettled, r.MachineID, r.SessionID)
	// A turn that ended well keeps what it ran on as the conversation's last known good (execution_lastgood.go).
	s.afterSettle(context.WithoutCancel(ctx), s.models().LastGoodTurnSettled, r.MachineID, r.SessionID)
	if !meeting {
		// An assistant turn that failed is logged; a conversation conversation_new opened tells its parent (spawned.go).
		s.afterSettle(context.WithoutCancel(ctx), s.assistantTurnSettled, r.MachineID, r.SessionID)
		s.afterSettle(context.WithoutCancel(ctx), s.schedule().ReconcileRun, r.MachineID, r.SessionID)
		s.afterSettle(context.WithoutCancel(ctx), s.topics().TurnSettled, r.MachineID, r.SessionID)
		s.turnSettledHooks(context.WithoutCancel(ctx), r) // the modules' (the Inbox's Agents; seam_slots.go)
		// What the turn said is tagged with its information categories (info_tag.go).
		s.afterSettle(context.WithoutCancel(ctx), s.infoTagTurnSettled, r.MachineID, r.SessionID)
		// Judge whether the settled assistant turn set direction or reached a conclusion (views/timeline_importance.go).
		s.afterSettle(context.WithoutCancel(ctx), s.viewsComp().TimelineImportanceTurnSettled, r.MachineID, r.SessionID)
		// A usage limit moves a conversation the owner relies on to a backup launcher (limit_fallback.go).
		s.afterSettle(context.WithoutCancel(ctx), s.limitFallbackTurnSettled, r.MachineID, r.SessionID)
		// Main conversation idle automatic compaction (main_auto_compact.go).
		s.noteMainAutoCompactTurnEnded(ctx, r.MachineID, r.SessionID)
		s.scheduleMainAutoCompact(context.WithoutCancel(ctx), s.mainAutoCompactTurnSettled, r.MachineID, r.SessionID)
	}
	if !meeting {
		s.spawnPinAfterTurn(ctx, r.MachineID, r.SessionID)
		s.titleAfterTurn(ctx, r.MachineID, r.SessionID)
	}
}

// afterSettle runs settled for machine's session sid once its turn stayed still (settleDelay, read now), on a timer:
// a goroutine asleep through the window would hold a stack per pending turn end (#2472). Each call is its own run.
func (s *Service) afterSettle(ctx context.Context, settled func(context.Context, string, string), machine, sid string) {
	time.AfterFunc(s.settleDelay(ctx), func() { settled(ctx, machine, sid) })
}

// interactionResolvedSoon is InteractionResolved on its own goroutine: whoever ended the card does not wait for the
// hook. The run is counted, so a test's fixture can wait for it before it puts back what the hook reads.
func (s *Service) interactionResolvedSoon(ctx context.Context, r InteractionResolved) {
	s.fleet.resolvedRuns.Go(func() { s.InteractionResolved(ctx, r) })
}

// InteractionResolved: the user dealt with a card of a task's agent: the conversation keeps a record of it, and the
// todo of the agent the calls made in it (its decisions).
func (s *Service) InteractionResolved(ctx context.Context, r InteractionResolved) {
	if f := s.ixResolved; f != nil {
		f(r)
	}
	s.availability().AvailAskEnded(r, time.Now()) // who answered it, and after how long (availability/availability.go)
	s.taskPlanApproval()
	s.taskAnswered(ctx, r.Interaction, r.Resolution, r.Status)
	s.cardDecisions(ctx, r.Interaction, r.Resolution, r.Status)
	if r.Status != "failed" {
		s.dbridge.Approval(ctx, r)
	}
	s.escalatedResolved(ctx, r.Interaction, r.Resolution, r.Status) // an approval the user gave on an escalation (ask_route.go)
	// A quiet task's waiting notice may still be in its delay window or queued behind a turn: drop it now unless the
	// task still waits on another card. An agent machine the recheck cannot reach is not an answer, so the notice
	// is left for the drain-time recheck.
	if t, ok := s.taskOf(ctx, r.Interaction.MachineID, r.Interaction.SessionID); r.Status != "failed" && ok && t.Quiet {
		if waits, known := s.taskNeedsRecheck(ctx, t); known && !waits {
			if s.dropQueuedNeeds(t.ID) {
				s.publish(ctx)
			}
		}
	}
}

// SessionsChanged: messages from other conversations go to those no longer running; the todos follow the list
// (todo_sessions.go).
func (s *Service) SessionsChanged(ctx context.Context, d DeviceSessions) {
	ctx = bgDeletionReadCtx(ctx)
	s.todoListResponses.sessions.Invalidate(d.MachineID)
	if f := s.sessionsSeen; f != nil {
		f(d)
	}
	s.todos.observeResumedSessions(d)
	s.noteNodeOnline(d.MachineID, time.Now())
	s.toolLoopsChanged(d)
	s.progressSessions(d, time.Now()) // what the working agents do, for no_progress (supervise_progress.go)
	s.mainAutoCompactSessions(ctx, d.MachineID, d.Sessions)
	if s.retractConfirmedStartUnknowns(ctx, d.Sessions) {
		s.drainRelays(d.MachineID, d.Sessions)
	}
	s.schedule().SessionsUpdated(d.MachineID, d.Sessions) // session idle edge: wake busy-held schedules and busy-deferred retries
	s.keptMessages().Seen(d)                              // kept owner messages go once their conversation runs again (assistant/undelivered)
	s.viewsComp().ViewActionsSeen(d)                      // pending card actions retry once their conversation settles (views/view_actions.go)
	s.origins().Changed(d.MachineID, d.Sessions)          // conversations from before origins were noted (origins.go)
	// The conversations' spaces, before what may tell an extension of a to-do (conversation_space.go).
	s.conversationSpacesListed(d.MachineID, d.Sessions)
	s.todosSessionsChanged(ctx, d)
	s.rulebooks().ViewsListed(ctx, d) // views waiting for this computer to connect again (rulebooks/rulebook_materialize.go)
	s.taskSpacesSessionsChanged(ctx, d)
	todoRunsChangedForSessions(s, "raw", d.MachineID, d.Sessions, !s.fleetOn()) // the local fleet already invalidates on publication; recheck below after processing
	s.taskStageSessions(ctx, d)
	s.nativeArchivesListed(d.MachineID)                                 // agent_archive_native.go
	agentswitch.New(agentSwitchHost{s}, &s.switchQ).Listed(d.MachineID) // a queued launcher switch whose turn ended (internal/assistant/agentswitch)
	s.convswitch().Wake()                                               // queued Assistant conversation batch items (internal/assistant/convswitch)
	s.models().FollowStarts(ctx, d)                                     // the app's starts, for launcher health (launcher_health_starts.go)
	s.directionTreeSessions(d)                                          // an Agent of the direction tree may have moved (direction_tree.go)
	s.agentNaming().SessionsChanged(d)
	s.autoFresh().ObserveCompactions(d.MachineID, d.Sessions)
	if ids := s.noteNodeSessionsOwned(d.MachineID, d.Sessions); len(ids) > 0 {
		s.larkModule().AskSessionVerified(d.MachineID, ids)
	}
}
func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
func registerAiSearch(reg *seam.Registry, s *Service) {
	reg.Register(aisearch.NewModule(s,
		aisearch.WithLaunchers(func(ctx context.Context, emit func(id, label, provider, model string, cfg ai.Config)) {
			mc := s.models()
			for _, l := range mc.StoredLaunchers(ctx) {
				if l.Kind != "api" && !models.MessagesAPI(l.API) {
					continue
				}
				for _, pm := range aisearch.LauncherModels(l.Models, l.Model) {
					if cfg, err := mc.ApiConfig(ctx, assistantwire.ModelBinding{Provider: models.LauncherProvider(l.Name), Model: pm.ID}); err == nil {
						id, lbl, prov := aisearch.FormatLauncherOption(l.Name, l.DisplayName, pm.ID, pm.Name)
						emit(id, lbl, prov, pm.ID, cfg)
					}
				}
			}
			for _, lp := range aisearch.LegacyModelProviders() {
				if c, err := mc.ApiConfig(ctx, assistantwire.ModelBinding{Provider: lp}); err == nil && c.BaseURL != "" && c.Model != "" {
					emit(lp+"/"+c.Model, c.Model, "hub", c.Model, c)
				}
			}
		}),
		aisearch.WithSessionCatalog(func(ctx context.Context, emit func(hostID, hostName string, sess proto.Session, assistant bool)) {
			for _, dev := range s.devices(ctx) {
				rows, _ := s.sessions(ctx, dev.ID)
				for _, row := range rows {
					emit(dev.ID, dev.Name, row, false)
				}
			}
			chats, _ := s.searchIndex().Conversations(ctx)
			for _, c := range chats {
				emit(c.MachineID, "", c, true)
			}
		}),
		aisearch.WithWriteFence(func(ctx context.Context, run func(isDeleted func(machine, id string) (bool, error))) {
			defer s.conversationGuard.HoldRead()()
			run(func(m, id string) (bool, error) { _, del, err := s.deletedConversation(ctx, m, id); return del, err })
		}),
		aisearch.WithRemoteChat(func(ctx context.Context, cfg ai.Config, req ai.Request) (ai.Reply, error) {
			if cfg.RunLauncher != "" {
				return s.models().AiClient(cfg).Chat(ctx, req)
			}
			if cfg.ViaMachine != "" {
				return aisearch.SafeChatWithTransport(ctx, cfg, req, models.ViaNode{S: s.models(), Machine: cfg.ViaMachine})
			}
			return aisearch.SafeDirectChat(ctx, cfg, req)
		}),
	))
}

// broadcastLiveCalls sends the apps the changed live_calls message; Hub's broadcast reads the receiver's Service.
func (s *Service) broadcastLiveCalls(ctx context.Context, end ...assistantwire.LiveCallID) {
	s.broadcastEvent(ctx, assistantwire.LiveCallsChanged{Type: assistantwire.LiveCallsMessageTypeLiveCalls, End: end})
}
