// Package hub serves the iPhone / Watch apps and coordinates the nodes on every machine.
package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/federation"
	"github.com/nwverse/persona/server/internal/hub/hubttft"
	"github.com/nwverse/persona/server/internal/hub/publicshare"
	"github.com/nwverse/persona/server/internal/hub/sessioncache"
	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/telemetry"
	"github.com/nwverse/persona/server/internal/update"
	"github.com/nwverse/persona/server/internal/wireids"
)

type Hub struct {
	// projectReview: wakes the owner-input relay (project_review.go).
	projectReview projectReviewRelay
	passwordLogin passwordLoginState
	browserLogin  browserLoginState
	urlSign       urlSignState
	// errs: the hub's own error reports on their way to the managers (error_reports.go).
	errs hubErrors

	deployCtx     context.Context // canceled with the hub; node updates finish before the database closes
	nodeWorkers   sync.WaitGroup
	shutdown      *shutdownBudget
	wsStopping    bool // guarded by mu; prevents new WaitGroup additions during shutdown
	wsHandlers    sync.WaitGroup
	wsConnections map[*client]struct{} // includes connections still registering their device session
	relay         relayState           // the connections relayed to the manager: Persona Link (devices_relay.go)
	linkPing      [2]time.Duration     // tests: heartbeat interval and timeout of new links
	listedWait    time.Duration        // tests: how long a started session is awaited in the list (0: listedWaitMax)
	bus           busState             // the services' connections and the roster (bus.go)
	// extProofs are the managers' proofs' nonces seen lately, extRoster the roster's answers lately about managers off
	// the bus that proofs name (extensions_proof.go).
	extProofs proofNonces
	extRoster rosterSeen
	// extLost are when this hub started and when managers' bus connections ended here lately (extensions_proof.go).
	extLost busLosses
	// clarificationProofs are short-lived, one-time full-device web question proofs.
	clarificationProofs hubClarificationProofBook
	// tests: replaces os.Hostname
	hostname func() (string, error)

	cfg        *Config
	readOnlyMu sync.RWMutex // leaf lock guarding runtime toggles of cfg.Security.AllowReadOnlySessions
	version    string
	build      update.Build    // channel, build number, where updates come from (docs/operations/hub-update.md)
	upd        *updater        // updating itself to the publisher's release (selfupdate.go)
	recovery   recoveryService // read-only whole-install Recovery inventory (recovery_routes.go)
	changelog  hubChangelog    // deployment history and derived highlights (changelog.go)
	// quiesce and assistantProc pause the hub's own writers for a Web
	// development snapshot (quiesce.go).
	quiesce       writeQuiescer
	assistantProc assistantGate
	healthMon     healthMonitor // readiness & four-threshold self-heal circuit (#18578)
	// deviceFinishes: device sessions that ended while a snapshot paused
	// writes, written on resume (devicesessions.go).
	deviceFinishesMu      sync.Mutex
	deviceFinishesFlushMu sync.Mutex
	deviceFinishes        []deviceSessionFinish
	deviceFinishesRunning bool
	testAfterFinishAppend func()
	testAfterFinishRefuse func()
	clientOps             clientOpsWake
	codexPendingMu        sync.Mutex
	codexPending          map[string]*codexSaveEntry
	looksGoneMu           sync.Mutex
	looksGonePending      []string
	assistantProfileSave  assistantProfileSaveState
	logger                *log.Logger
	traffic               trafficLog // privacy-safe minute counters, flushed to the journal
	machines              []*Machine
	byID                  map[string]*Machine
	// fs.watch: generation fences stale node writes, and forced replays survive machine-ID recreation.
	fsWatchGenMu         sync.Mutex
	fsWatchGen           map[string]uint64
	fsWatchEpoch         uint64
	fsWatchEpochDeferred atomic.Bool
	fsWatchForceMu       sync.Mutex
	fsWatchForceByID     map[string]bool
	push                 *Pusher
	gradingReconcile     pushGradingLayerReconciler
	agentWork            agentWork    // whether the manager is there to ask (agents_link.go)
	store                Store        // nil in unit tests: nothing is persisted
	lockTests            lockTestWake // wakes the lock test dispatcher when a test is scheduled (locktest.go)

	terms terminals  // the terminal tab's live streams (terminal.go)
	fulls fullRelays // the web's full herdr views (herdrclient.go)

	devices      devicesState     // the manager's machines as it reports them (devices_link.go)
	backfillGate readPriorityGate // yields bulk history backfills to foreground reads/watches (read_priority.go)
	trust        machineTrust     // the computers waiting to be confirmed (machine_trust.go)
	// machineAdd: one computer is added for a pairing code at a time (machines_add.go), so two get different ids.
	machineAdd sync.Mutex
	// linkSwitch: the switches of ssh computers to Persona Link under way (link_switch.go).
	linkSwitch linkSwitches

	// handedOver: the managers' pushes and outbox items delivered lately, so one sent again is delivered once
	// (outbox_relay.go).
	handedOver seenItems

	mutesMu     sync.Mutex
	mutesSend   sync.Mutex // one send of the mutes to the managers at a time (fleet_link.go)
	mutes       *Pins      // muted spaces / agents (no pushes); loaded from settings on first use
	pinsMu      sync.Mutex
	pinsSend    sync.Mutex // one send of the pins to the managers at a time (fleet_link.go)
	pins        *Pins      // pinned spaces / agents; loaded from settings on first use
	deletedSend sync.Mutex // one send of the hub's deleted-session notes to the managers at a time (fleet_link.go)

	todoOwnersMu sync.RWMutex
	todoOwners   map[string]string // todo id -> manager id
	todoAnswers  todoAnswers       // manager-tagged to-do lists, revalidated on each read

	inboxForms   inboxForms   // the inbox lists' items as localized lately (inbox_forms.go)
	inboxAnswers inboxAnswers // the merged inbox answer, reused while no manager's inbox moved (inbox_answers.go)
	// handoffRecorded: the refused approvals of hand-off cards recorded lately (secret_handoff.go).
	handoffRecorded handoffRecorded

	// machineEventsMu keeps machine-list snapshots in the order they are queued.
	machineEventsMu sync.Mutex
	// sessionsSent: each machine's last session list sent to the apps, as encoded (broadcastSessions).
	sessionsMu   sync.Mutex
	sessionsSent map[string][]sentSession
	listCache    runtimeList // opt-in indexed transport rows; initialized by the first paginated reader
	// agentChanges: what each listed session's state was in that list, and the agent.changed events still to send the
	// extensions (agent_changed.go); has its own lock, taken inside sessionsMu.
	agentChanges agentChanges
	// origins: what repository each listed directory holds, as its computer said when a catalog asked
	// (sessions_catalog.go); the book and its lock live in sessioncache.
	origins sessioncache.OriginBook

	mu      sync.Mutex
	clients map[*client]struct{}
	events  *eventLog // what was broadcast lately, numbered (eventlog.go); guarded by mu
	// rings: the notify events kept for the devices without a push route while they have no ws_notify socket
	// (notifyring.go); guarded by mu.
	rings notifyRings

	// linkDesktops: the computers whose Persona Link says the user is at them (desktops.go); guarded by mu.
	linkDesktops linkDesktops

	// stopping: a planned stop has begun (beginStop, docs/operations/hub-restart.md): what the stop itself causes (machines going
	// offline, their questions ending) is not news for the apps, which reconnect to the next hub in a moment.
	stopping atomic.Bool
	// slot: the hub's edge started this process (hub_edge.go, docs/operations/hub-restart.md "Blue-green switching: the hub's edge"); it listens on the edge's
	// sockets, and an update or a rollback hands over to the next slot instead of exec'ing. nil: the hub listens itself.
	slot *hubedge.Slot
	// deltas: the live text of each session's message being generated, as last relayed (machine, session -> text): a
	// client subscribing in the middle of it gets it after the backlog instead of waiting for the next token.
	deltas              map[[2]string]string
	ttft                hubttft.Tracker
	sessionCache        sessioncache.Cache
	phoneTools          map[string]db.PhoneToolRegistration
	clientOS            map[string]string // credential -> latest client_hello.os.name ("iOS", "iPadOS", …); guarded by mu
	calls               map[string]chan proto.ToolResult
	deviceRelayCalls    map[string]*deviceRelayPending
	deviceRelaySeen     map[wireids.DeviceID]bool
	deviceRelayByExt    map[string]int
	deviceRelayByDevice map[wireids.DeviceID]int
	wokeAt              map[string]time.Time // device -> last silent push to wake it for a tool call
	live                *liveActivities      // the lock screen / Dynamic Island activity (liveactivity.go)
	// primaryPhone: the device the owner chose to take phone calls first (phone_primary.go); the zero value is
	// Automatic. Under mu; primaryPhoneMu keeps one choice written at a time.
	primaryPhone   phonePrimary
	primaryPhoneMu sync.Mutex

	// phoneToolsMu: one phone tool registration written at a time, so the rows and phoneTools agree on the latest.
	// Never held with mu taken first; the write it covers runs outside mu (#5358).
	phoneToolsMu sync.Mutex
	phoneWrites  phoneWriteQueue

	// helloWrites persists client metadata in ordered, coalescing consumers (hello_writes.go).
	helloWrites      helloWriteWorkers
	phoneToolUpdates phoneToolUpdates

	// askVia replaces fleet.ask in tests that play the manager (waitInteraction).
	askVia func(context.Context, proto.Interaction) (proto.Resolution, error)
	// prepared owns hub-side retained settings handles (prepared_settings.go).
	prepared preparedSettings
	// reported is what the manager told of the nodes' interactions and the fleet (fleet_link.go).
	reported fleetCache

	ports         portOpens          // ports the user opened in the app (ports.go)
	previewOrigin previewOriginState // isolated wildcard-subdomain preview proxy (preview_origin.go)
	// assistant: what the assistant (internal/assistant, its own process on the bus) last reported (assistant_link.go).
	assistant assistantState
	owners    ownerCache    // the default manager, kept a moment (ownership.go)
	others    managerStates // the other managers' (manager_state.go)
	moving    moves         // who carries what changing (ownership_moves.go)
	// userLocale: the user's language, an i18n.Lang; langs: each device's language that decides it (locale.go)
	userLocale atomic.Value
	langs      userLangs
	apps       clientApps  // the apps' versions as they last said (client_apps.go)
	deleted    deletedBook // conversations taken out of the apps' lists (deleted_sessions.go)

	deletedConversationContent map[[2]string]bool // Manager/conversation transport tombstones; guarded by mu.

	secret          secretState                         // secretkey.go
	devtok          devTokens                           // device token lookups (devicetokens.go)
	readonlyMu      sync.Mutex                          // serializes active-cap checks on read-only session issuance (readonly_sessions.go)
	viewLinks       viewLinkStore                       // short-lived read-only view link tokens (view_links.go)
	shareIngress    shareIngress                        // anonymous admission limits; no sharing business state
	sharingService  atomic.Pointer[publicshare.Sharing] // SHARE-1 stateful sharing/site takeover (lazy; see sharing_shell.go)
	review          reviewRuntimeState                  // isolated external snapshot review rate limits & IP salt (review_shares.go)
	artifacts       artifactsRuntimeState               // published static pages runtime state (artifacts_*.go)
	shareTurnProofs turnStartProofBook                  // short-lived one-time start proofs for delegated sharing claims
	public          publicState                         // TLS identity, listener and advertised addresses (public.go)
	sends           sendLog                             // messages being / just sent, by client_msg_id (send.go)
	fresh           freshStarts                         // agents started for a todo without a prompt, until their first message (assistant_todos.go)
	// ext is what the hub keeps of the extensions, connectors and bots, the manager's (extensions_link.go).
	ext   extLink
	admin adminState // the admin UI (admin.go, docs/operations/admin.md)

	apiMux *http.ServeMux // the API's routes: the one a request goes to decides what an extension's token may do

	mesh        meshState        // the other hubs of the mesh group (mesh.go)
	tunnel      linkTunnelState  // raw-TLS Persona Link tunnels over the mesh (peer_tunnel.go)
	peerFed     *federation.Peer // converged peer dial/link/pair/tunnel/auth core (hub/federation)
	peerFedOnce sync.Once        // guards one-time federation component construction
	fleet       fleet            // guards machines and byID (machines.go)
	// historyReads are the history rows an extension's or scoped token was given lately, which it may read though
	// the live list does not have them (sessions_history.go).
	historyReads sessioncache.HistoryReads

	todoLinks todoLinks // what the assistant reports of its todos' agents (assistant_todos.go)

	// The looks built into personad (persona.go; nil in unit tests) and the tier each tiered look shows (persona_tiers.go).
	builtinLooks fs.FS
	tiers        personaTierState
}

// Store is the hub's persistence (internal/db on Postgres).
type Store interface {
	CreateLockTest(ctx context.Context, t db.LockTest) error
	LockTest(ctx context.Context, deviceID, testID string) (*db.LockTest, error)
	DueLockTests(ctx context.Context, at time.Time) ([]db.LockTest, error)
	NextLockTestDue(ctx context.Context) (*time.Time, error)
	AttemptLockTest(ctx context.Context, testID string, sessionID int64, at time.Time) (bool, error)
	ReceiveLockTest(ctx context.Context, deviceID, testID string, shown *bool, at time.Time) (*db.LockTest, error)
	RecoverLockTests(ctx context.Context, at time.Time) error
	PruneLockTests(ctx context.Context, before time.Time) error
	InsertDeviceSession(ctx context.Context, s db.DeviceSession) (int64, error)
	UpdateDeviceSessionHeartbeat(ctx context.Context, id int64, interval int) error
	FinishDeviceSession(ctx context.Context, id int64, at time.Time, reason string, interval int) error
	StopDeviceSessions(ctx context.Context, at time.Time) error
	PruneDeviceSessions(ctx context.Context, before time.Time) error
	DeviceSessions(ctx context.Context, deviceID string, since, until time.Time) (db.DeviceSessionHistory, error)
	BeginClientOp(ctx context.Context, op db.ClientOp) (*db.ClientOp, bool, error)
	ClientOp(ctx context.Context, id string) (*db.ClientOp, error)
	FinishClientOp(ctx context.Context, id, state string, result json.RawMessage) error
	SettleClientOps(ctx context.Context, kinds []string, manager, ref, state string) ([]db.SettledOp, error)
	RecoverClientOps(ctx context.Context) error
	CleanupClientOps(ctx context.Context, before time.Time) error
	ReplacePhoneTools(ctx context.Context, registration db.PhoneToolRegistration) error
	PhoneTools(ctx context.Context) ([]db.PhoneToolRegistration, error)
	FindQueuedPhoneWrite(ctx context.Context, tool string, args json.RawMessage) (*db.PhoneWrite, error)
	EnqueuePhoneWrite(ctx context.Context, id, tool string, args json.RawMessage) (*db.PhoneWrite, error)
	PhoneWrites(ctx context.Context) ([]db.PhoneWrite, error)
	QueuedPhoneWrites(ctx context.Context) ([]db.PhoneWrite, error)
	ClaimPhoneWrite(ctx context.Context, id string) (bool, error)
	FinishPhoneWrite(ctx context.Context, id, state string, result json.RawMessage) error
	CancelPhoneWrite(ctx context.Context, id string) (*db.PhoneWrite, error)
	RecoverPhoneWrites(ctx context.Context) error
	ClaimSend(ctx context.Context, id, machine, session string) (string, error)
	SettleSend(ctx context.Context, id, state string) error
	UpsertDevice(ctx context.Context, d db.Device) error
	Devices(ctx context.Context) ([]db.Device, error)
	DeleteDevice(ctx context.Context, id string) error
	DeleteDeviceIfCurrent(ctx context.Context, expected db.Device) (bool, error)
	ReconcilePushDevices(ctx context.Context, at time.Time, maxIdle time.Duration) ([]db.PushDeviceRetirement, error)
	SetDevicePrefs(ctx context.Context, id, credential string, prefs json.RawMessage) error
	LiveActivities(ctx context.Context) ([]db.LiveActivity, error)
	SaveLiveActivity(ctx context.Context, v db.LiveActivity) error
	ClaimLiveActivityStart(ctx context.Context, device, startToken string, at time.Time, cooldown, maxAge time.Duration) (time.Time, bool, error)
	HoldLiveActivityStart(ctx context.Context, device string, asOf time.Time, hold time.Duration) (bool, error)
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, v any) error
	TakeSetting(ctx context.Context, key string, out any) (bool, error)
	CreateDeviceToken(ctx context.Context, t db.DeviceToken, hash string) error
	DeviceTokenByHash(ctx context.Context, hash string) (*db.DeviceToken, error)
	DeviceTokens(ctx context.Context) ([]db.DeviceToken, error)
	RevokeDeviceToken(ctx context.Context, id string) (bool, error)
	TouchDeviceToken(ctx context.Context, id string) error
	CreatePairToken(ctx context.Context, hash string, expiresAt time.Time, machine string) error
	PairTokenByHash(ctx context.Context, hash string) (*db.PairToken, error)
	RedeemPairToken(ctx context.Context, pairHash string, device db.DeviceToken, tokenHash string) (bool, error)
	// A switch of an ssh computer to Persona Link (link_switch.go): whether it has a link already, and undoing exactly
	// the code a switch made and the credential it became.
	MachineLinkInUse(ctx context.Context, machine string) (bool, error)
	RevokeLinkPair(ctx context.Context, hash, machine string) (credentialID string, found bool, err error)
}

func Run(ctx context.Context, b update.Build) error {
	claimInherited() // before anything can start a process: runHub starts the manager before it listens (listen.go)
	logger := log.New(os.Stderr, "", log.LstdFlags)
	// An update that keeps failing goes back before anything else can fail, the config included (selfupdate.go).
	boot := newUpdater(&Hub{build: b, version: b.Version, logger: logger})
	updating, err := boot.boot()
	if err != nil {
		return fmt.Errorf("update recovery: %w", err)
	}
	cfg, err := boot.loadStartupConfig()
	if err != nil {
		if boot.controlledBoot != nil {
			return boot.failedControlledStart(*boot.controlledBoot, err)
		}
		return err
	}
	err = runConfigured(ctx, b, cfg, updating, nil, boot.controlledBoot)
	if err != nil && boot.controlledBoot != nil {
		return boot.failedControlledStart(*boot.controlledBoot, err)
	}
	return err
}

// runConfigured runs the hub until ctx ends; updating: an update is under way, this process confirms it. slot: the
// edge started it (nil: it listens itself).
func runConfigured(ctx context.Context, b update.Build, cfg *Config, updating bool, slot *hubedge.Slot, controlled *update.Pending) error {
	budget := newShutdownBudget(cfg)
	defer budget.close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	return budget.run(ctx, func() error { return runHub(ctx, b, cfg, budget, updating, slot, controlled) })
}

func runHub(ctx context.Context, b update.Build, cfg *Config, budget *shutdownBudget, updating bool, slot *hubedge.Slot, controlled *update.Pending) (runErr error) {
	// The stop asked for (stop) begins with beginStop, before anything sees its context end (restart.go).
	stop, requestStop := context.WithCancel(ctx)
	defer requestStop()
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()

	h := &Hub{
		deployCtx: ctx,
		shutdown:  budget, cfg: cfg, version: b.Version, build: b, logger: slot.Logger(),
		byID: map[string]*Machine{}, clients: map[*client]struct{}{}, calls: map[string]chan proto.ToolResult{},
		slot: slot,
	}
	defer func() { h.flushTraffic(time.Now(), true) }()
	h.bus.stats = newBusStats(h.logf)
	if h.bus.stats != nil {
		defer h.bus.stats.flush(true)
	}
	h.extLost.started = time.Now() // managers' extensions may call before their managers are back (extensions_proof.go)
	h.teeErrors()                  // the log's error lines become reports while an extension takes them (error_reports.go)
	defer telemetry.Start("persona-hub", b.Version, cfg.Telemetry, h.telemetryNames, h.logf).Stop()
	h.builtinLooks = builtinPersonaFS()
	h.live = newLiveActivities(h)
	if err := cfg.checkPrivateNetworkOnly(); err != nil {
		return err // before anything starts that could reach past the private network
	}
	if err := cfg.checkArtifacts(); err != nil {
		return err
	}
	h.upd = newUpdater(h)
	h.upd.controlledBoot = controlled
	h.upd.requestCutoverStop = requestStop
	h.upd.confirmed = !updating // an update under way is confirmed by this process (its watchdog waits for that)
	h.upd.logSource()
	var replayCutover func()
	if controlled != nil {
		var err error
		replayCutover, err = h.upd.executeControlled(stop, *controlled)
		if err != nil {
			return err
		}
	}
	// Reserve a tiny control-plane bulkhead for auth token lookups so primary-pool traffic spikes never fail auth with 503.
	const hubControlConns = 2
	database, err := db.Open(
		ctx, cfg.DatabaseURL, db.HubSet,
		db.WithMigrationCompatibility(db.CurrentCompatibility(db.HubMigrationTrack())),
		db.WithRolePool(db.PoolControl, hubControlConns),
		db.WithLogf(h.logf),
	)
	if err != nil {
		return err
	}
	defer func() {
		stopped := h.closeDatabaseAfterWorkers(cancel, database.CloseContext)
		if p := h.upd.cutoverShutdown.Load(); p != nil {
			if !h.stopping.Load() {
				stopped = errors.Join(stopped, errors.New("controlled switch requires a planned Hub shutdown"))
			}
			runErr = errors.Join(runErr, h.upd.finishControlledShutdown(*p, errors.Join(runErr, stopped)))
		}
	}()
	h.store = database
	h.loadDRStartup(ctx) // fail-closed DR quarantine & instance ID before writers, phone queue, pushes, mesh, or assistant start
	if err := h.loadMachineRevocations(ctx); err != nil {
		return fmt.Errorf("load machine revocations: %w", err)
	}
	if err := h.validateDevicesOwner(ctx); err != nil {
		return err
	}
	if err := h.validateFixedManager(ctx, "ui_placements_owner", h.cfg.UIPlacementsOwner); err != nil {
		return err
	}
	h.startHelloWriters()
	go func() {
		select {
		case <-stop.Done():
			h.beginStop()
			cancel()
		case <-ctx.Done():
		}
	}()
	if err := h.startClientOps(ctx); err != nil {
		return err
	}
	if err := h.initHubID(ctx); err != nil {
		return err
	}
	h.loadEventLog(ctx)
	if replayCutover != nil {
		replayCutover()
	}
	// The interactions left pending are the manager's to take back (assistant/fleet_ix.go restoreInteractions).
	h.importLegacy(ctx)
	h.loadUserLang(ctx)
	h.loadPhoneTools()
	h.loadPhonePrimary(ctx)
	if err := h.startPhoneWrites(ctx); err != nil {
		return err
	}
	h.push = newPusher(cfg.dir, h.store, h.logf)
	h.push.quiesce = &h.quiesce
	h.push.revoked = h.isDeviceRevoked
	h.push.web = newWebPusher(h.store, h.logf) // browsers' subscriptions and the VAPID key, in the hub's settings (#7459)
	h.push.web.quiesce = &h.quiesce
	h.push.web.revoked = h.isDeviceRevoked
	h.push.web.drQuarantined = h.drQuarantined
	h.push.traffic = h.recordTraffic
	h.push.desktopOnline = h.desktopOnline
	h.push.desktopOpen = h.desktopOpen
	h.push.hubID = h.hubID
	h.push.userLang = h.userLang
	h.push.userLoc = h.userLocation
	h.push.attention = h.attentionMode
	h.push.privateOnly = cfg.Security.PrivateNetworkOnly          // own APNs key only, sealed (push.go relayed, push_send.go)
	h.push.devicesChanged = func() { go h.fleetClientsChanged() } // a phone that takes MCP forms by push (fleet_link.go)
	h.push.onZeroAccepted = h.pushZeroAccepted                    // zero-acceptance alert push report to originating manager
	h.push.drQuarantined = h.drQuarantined
	go h.projectReviewOwnerLoop(ctx)
	go h.push.maintenanceLoop(ctx)
	h.loadArtifactPause(ctx)
	go h.artifactsMaintenanceLoop(ctx)
	// The machines are the manager's to connect (devices_link.go); until it reports them they show as before a
	// restart (what it handed over), before the assistant's process starts and takes that hand-over.
	h.loadMachineTrust(ctx) // before the manager connects them and the assistant asks (machine_trust.go)
	h.loadSharingSite(ctx)  // in the manager's first hand-over (sharing_site.go)
	h.startDevices(ctx)
	go h.machineTrustLoop(ctx)
	h.initMesh(ctx) // before the manager connects: a member leaves its computers to the center (mesh_group.go)
	go h.terminalKeepalive(ctx)
	go h.fullKeepalive(ctx)
	go h.live.run(ctx)
	// A deploy's one-shot SIGHUP can land while this slot is still accepting the
	// resident. Ask again, throttled, while that process is still the previous executable.
	startResidentHandoverWatch(ctx, h.version, h.build.Number, h.logf)
	h.sayMovedSections()
	h.sayRetiredKeys()
	h.slot.ExpectManager(h.cfg.Assistant.StartsBuiltin()) // before serveHTTP listens: clients' first requests wait for it
	// The assistant, its own process on the bus (assistant_process.go); it carries the machines, so the hub's stop
	// waits for it as it waited for the node connections.
	h.nodeWorkers.Add(1)
	go func() {
		defer h.nodeWorkers.Done()
		h.superviseAssistant(ctx)
	}()
	go h.healthMonitorLoop(ctx)
	h.loadAssistantProfile(ctx) // the user's zone and the main conversation before the assistant reports (assistant_profile.go)
	h.loadExtReport(ctx)        // what the apps saw of the extensions, until the manager reports (extensions_link.go)
	go h.personaTiersLoop(ctx)
	if controlled == nil && h.slot == nil {
		h.upd.start(ctx)
	}
	go h.adminStartup(ctx) // the admin UI's first-run setup code, while it has no password (admin_setupcode.go)
	if err := h.startPublic(ctx); err != nil {
		return err
	}
	h.startMesh(ctx)
	return h.serveHTTP(ctx)
}

// closeDatabaseAfterWorkers is runHub's real cleanup sequence. serveHTTP has already closed and joined app socket
// handlers when this starts; accepted hello reports drain before the finite node workers and the database close.
func (h *Hub) closeDatabaseAfterWorkers(cancel context.CancelFunc, closeDatabase func(context.Context) error) error {
	cancel()
	hello := h.shutdown.step(h, "hello writes", func(context.Context) error {
		h.stopHelloWriters()
		return nil
	})
	nodes := h.shutdown.stepWithin(h, "node connections", shutdownWorkersTimeout, func(context.Context) error {
		h.nodeWorkers.Wait()
		return nil
	})
	var handover error
	if h.stopping.Load() {
		handover = h.shutdown.step(h, "hand over the event log", h.saveEventLog)
	}
	// Every stop, planned or not: the next process may be a build from before hub_push_sent (push_grading.go mirrorSent).
	push := h.shutdown.step(h, "delivered pushes for an older build", func(ctx context.Context) error {
		if h.quiesce.switching.Load() {
			ctx = withQuiesceHeld(ctx)
		}
		return h.push.mirrorSent(ctx)
	})
	closed := h.shutdown.step(h, "close database", closeDatabase)
	return errors.Join(hello, nodes, handover, push, closed)
}

func (h *Hub) logf(format string, args ...any) { h.logger.Printf(format, args...) }

func (h *Hub) broadcastMachines() {
	if h.pruneSessionListMachines() {
		h.broadcastSessionListNotice()
	}
	h.machineEventsMu.Lock()
	h.broadcast(proto.NewMachinesEvent(h.machineList()))
	h.machineEventsMu.Unlock()
	h.meshTouch() // a member's record says which of its computers the center can reach through it
	h.assistantUpdated()
}

// sessionsChanged sends the apps the machine's list as the hub has it (the manager's last, fleet_link.go).
func (h *Hub) sessionsChanged(m *Machine) {
	h.broadcastSessions(m, m.keptSessions())
}

func (h *Hub) machineName(id string) string {
	if m := h.localMachine(id); m != nil {
		return m.name()
	}
	return id
}

// ---- MCP tools ----

func (h *Hub) loadPhoneTools() {
	if h.store == nil {
		return
	}
	tools, err := h.store.PhoneTools(context.Background())
	if err != nil {
		h.logf("load phone tools: %v", err)
		return
	}
	h.mu.Lock()
	h.phoneTools = make(map[string]db.PhoneToolRegistration, len(tools))
	for _, r := range tools {
		h.phoneTools[r.DeviceID] = r
	}
	h.mu.Unlock()
}

// phoneToolsTimeout bounds a phone tool registration's write (the pool has no statement_timeout); tests shorten it.
var phoneToolsTimeout = 5 * time.Second

// setPhoneTools records a phone's latest tool set. With a store, one consumer writes registrations in message order;
// only the newest pending registration for each device is saved. The connection's live tool names were already
// updated by onClientMessage, so calls to that phone do not wait for persistence (#6889).
func (h *Hub) setPhoneTools(registration db.PhoneToolRegistration) {
	if h.store == nil {
		h.writePhoneTools(registration)
		return
	}
	q := &h.phoneToolUpdates
	h.startHelloWriters()
	q.mu.Lock()
	if replacePendingPhoneToolsLocked(q, registration) {
		q.mu.Unlock()
		wakeHelloWriter(h.helloWrites.toolsWake)
		return
	}
	q.mu.Unlock()
	// Only a distinct pending device consumes room. Replacing an already queued device needs no slot and can never
	// leave one connection stuck behind its own repeated registration for that device.
	if !h.admitHelloReport(h.helloWrites.toolsSlot, phoneToolsTimeout, &h.helloWrites.toolsDrop, "phone tools") {
		return
	}
	q.mu.Lock()
	replaced := replacePendingPhoneToolsLocked(q, registration)
	if !replaced {
		if q.pending == nil {
			q.pending = map[string]db.PhoneToolRegistration{}
		}
		q.pending[registration.DeviceID] = registration
		q.order = append(q.order, registration.DeviceID)
	}
	q.mu.Unlock()
	if replaced {
		// Another producer queued this device while this one waited for admission. Its existing slot covers the update.
		releaseHelloReports(h.helloWrites.toolsSlot, 1)
	}
	wakeHelloWriter(h.helloWrites.toolsWake)
}

// replacePendingPhoneToolsLocked replaces a queued device and moves it to its latest message position. The caller
// holds q.mu; false means the device needs a newly admitted pending entry.
func replacePendingPhoneToolsLocked(q *phoneToolUpdates, registration db.PhoneToolRegistration) bool {
	if _, queued := q.pending[registration.DeviceID]; !queued {
		return false
	}
	q.pending[registration.DeviceID] = registration
	for i, id := range q.order {
		if id == registration.DeviceID {
			copy(q.order[i:], q.order[i+1:])
			q.order[len(q.order)-1] = registration.DeviceID
			break
		}
	}
	return true
}

// writePhoneTools saves a phone's tools, then lists them. The write runs outside h.mu, the hub's global lock: a stalled
// database used to stop every broadcast and client message with it (#5358). Only the phone-tool consumer calls this
// for a persistent hub, so an older registration cannot finish after and replace a newer one.
func (h *Hub) writePhoneTools(registration db.PhoneToolRegistration) {
	defer h.wakePhoneWrites()
	h.phoneToolsMu.Lock()
	defer h.phoneToolsMu.Unlock()
	if h.store != nil {
		ctx, cancel := context.WithTimeout(context.Background(), phoneToolsTimeout)
		err := h.store.ReplacePhoneTools(ctx, registration)
		cancel()
		if err != nil {
			h.logf("save phone tools: %v", err)
			return
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	// Revoked while the rows were written: revoked() already cleared this device under h.mu, so it must not come back.
	if registration.CredentialID != "" && h.isDeviceRevoked(registration.CredentialID) {
		return
	}
	if h.phoneTools == nil {
		h.phoneTools = map[string]db.PhoneToolRegistration{}
	}
	registration.UpdatedAt = time.Now()
	h.phoneTools[registration.DeviceID] = registration
	dropReplacedPhoneToolsLocked(h.phoneTools, registration)
}

// dropReplacedPhoneToolsLocked forgets the registrations a device's newer one replaces: the same credential under
// another device id. A reinstall keeps the credential (the keychain) but starts a new push id (UserDefaults), so the
// old id's tools stayed listed for the model and drew its wakes, though no app offered them any more: a phone_* call
// then answered that the iPhone was not connected while it was (ReplacePhoneTools deletes the same rows). The caller
// holds h.mu.
func dropReplacedPhoneToolsLocked(registrations map[string]db.PhoneToolRegistration, newer db.PhoneToolRegistration) {
	if newer.CredentialID == "" {
		return
	}
	for id, r := range registrations {
		if id != newer.DeviceID && r.CredentialID == newer.CredentialID {
			delete(registrations, id)
		}
	}
}

// phoneToolList is the phones' tools, one of each name (the longest description wins): what the manager lists
// first for every conversation and agent (app.call phone, fleet_link.go).
func (h *Hub) phoneToolList() []proto.Tool {
	hints := h.phoneDeviceHints()
	h.mu.Lock()
	ids := make([]string, 0, len(h.phoneTools))
	for id := range h.phoneTools {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var tools []proto.Tool
	byName := map[string]int{}
	for _, id := range ids {
		reg := h.phoneTools[id]
		isIPad := h.isRegIPadLocked(reg, hints)
		for _, tool := range reg.Tools {
			if isIPad && isPhoneHealthTool(tool.Name) {
				continue
			}
			if i, ok := byName[tool.Name]; ok {
				if len([]rune(tool.Description)) > len([]rune(tools[i].Description)) ||
					(tool.Description == tools[i].Description && len(tool.InputSchema) > len(tools[i].InputSchema)) {
					tools[i] = tool
				}
			} else {
				byName[tool.Name] = len(tools)
				tools = append(tools, tool)
			}
		}
	}
	h.mu.Unlock()
	if tools == nil {
		tools = []proto.Tool{}
	}
	return h.withPhoneWriteTools(tools)
}

func (h *Hub) callPhone(ctx context.Context, name string, args json.RawMessage) proto.ToolResult {
	return h.callPhoneWithWait(ctx, name, args, nil)
}

// callPhoneWithWait is callPhone with the ephemeral reporter for an opted-in MCP call; nil keeps the old behavior.
func (h *Hub) callPhoneWithWait(ctx context.Context, name string, args json.RawMessage, report func(proto.MCPWaitKind)) proto.ToolResult {
	return h.callPhoneWithWaitAutonomous(ctx, name, args, report, false)
}

// phoneToolAutonomousEligible is the hub's independent secondary check for autonomous phone writes.
// OS permission sheets (phone_health_request_access), secret clipboard files (phone_clipboard_set with file),
// and physical home-security controls (locks/doors/garage/security systems) always stay owner-confirmed.
func phoneToolAutonomousEligible(name string, args json.RawMessage) bool {
	if name == "phone_health_request_access" {
		return false
	}
	if name == "phone_clipboard_set" {
		var in struct {
			File string `json:"file"`
		}
		if len(args) > 0 && json.Unmarshal(args, &in) != nil {
			return false
		}
		return strings.TrimSpace(in.File) == ""
	}
	if !phoneConfirmedTools[name] {
		return false
	}
	if name == "phone_home_control" {
		var in struct {
			Control string `json:"control"`
		}
		if len(args) > 0 && json.Unmarshal(args, &in) != nil {
			return false
		}
		switch strings.ToLower(strings.TrimSpace(in.Control)) {
		case "lock", "door", "garage_door", "security_system":
			return false
		}
	}
	return true
}

func (h *Hub) callPhoneWithWaitAutonomous(ctx context.Context, name string, args json.RawMessage, report func(proto.MCPWaitKind), autonomous bool) proto.ToolResult {
	if result, handled := h.phoneWriteTool(ctx, name, args); handled {
		return result
	}
	args, queue, err := phoneQueueOption(name, args)
	if err != nil {
		return proto.TextResult(err.Error(), true)
	}
	if queue && h.store != nil {
		lookupCtx, cancel := context.WithTimeout(ctx, phoneToolsTimeout)
		existing, err := h.store.FindQueuedPhoneWrite(lookupCtx, name, args)
		cancel()
		if err != nil {
			return proto.TextResult(err.Error(), true)
		}
		if existing != nil {
			h.wakePhoneWrites()
			go h.requestPhoneWake(name)
			return phoneWriteResult(existing)
		}
	}
	// Which device takes it (docs/apple/phone-tools.md "Which device takes a call"): the primary device the owner chose
	// while it offers the tool, else the automatic order (phone_primary.go). Health and workout tools skip iPadOS and
	// prefer iOS (phone_health_route.go).
	hints := h.phoneDeviceHints()
	primary, primaryName, offers := h.primaryPhoneForWithHints(name, hints)
	wakeFor := ""
	if offers {
		wakeFor = primary
	}
	c := h.phoneClientPreferringWithHints(name, wakeFor, hints)
	attemptedWake := false
	if c == nil || (offers && c.device != primary) { // nobody connected takes it, or the primary device is not connected
		switch {
		case queue: // waits for the phone: with a primary device, for that one, even while another is connected
			return h.enqueuePhoneWrite(ctx, name, args)
		case phoneOnScreenTools[name]: // never woken for (#4192); a connected device stands in
			if c == nil {
				if isPhoneHealthTool(name) {
					if ipadName, onlyIPad := h.onlyIPadConnectedForHealth(); onlyIPad {
						return proto.TextResult(prompts.RenderPhoneHealthNoIOSDevice(prompts.PhoneHealthNoIOSDevice{Device: ipadName, Tool: name}), true)
					}
				}
				return proto.TextResult(phoneNotOnScreen, true)
			}
		default:
			c = nil
			var woken *client
			woken, attemptedWake = h.wakePhone(ctx, name, wakeFor)
			if woken != nil {
				c = woken
			} else if offers && ctx.Err() == nil {
				// The primary device did not come: another connected device answers, unless the caller has gone
				// meanwhile (a write would ask on that device for a call nobody waits for).
				c = h.phoneClientPreferring(name, wakeFor)
			}
		}
	}
	if c == nil && offers {
		return proto.TextResult(prompts.RenderPhonePrimaryOffline(prompts.PhonePrimaryOffline{Primary: primaryName}), true)
	}
	if c == nil {
		if !attemptedWake {
			if device, connected := h.connectedPhoneWithout(name); connected {
				// A phone is connected and answers its other tools, but its app does not offer this one: the data source
				// is off or not allowed there. "Not connected" sent the user to open an app that was already open.
				return proto.TextResult(prompts.RenderPhoneToolNotOffered(prompts.PhoneToolNotOffered{Device: device, Tool: name}), true)
			}
			if isPhoneHealthTool(name) {
				if ipadName, onlyIPad := h.onlyIPadConnectedForHealth(); onlyIPad {
					return proto.TextResult(prompts.RenderPhoneHealthNoIOSDevice(prompts.PhoneHealthNoIOSDevice{Device: ipadName, Tool: name}), true)
				}
			}
		}
		return proto.TextResult(phoneNotConnected, true)
	}
	standIn := primary != "" && c.device != primary // a primary device is chosen, and another one answers
	id := randomHex(8)
	ch := make(chan proto.ToolResult, 1)
	h.mu.Lock()
	h.calls[id] = ch
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.calls, id)
		h.mu.Unlock()
	}()
	autoEligible := autonomous && phoneToolAutonomousEligible(name, args)
	wireCall := map[string]any{"type": "tool_call", "call_id": id, "name": name, "args": args}
	if autoEligible {
		wireCall["autonomous"] = true
	}
	c.sendJSON(wireCall)
	wait, confirmed := phoneCallWait, phoneConfirmedTools[name]
	if confirmed {
		wait = phoneConfirmWait
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	if confirmed && !autoEligible && report != nil {
		report(proto.MCPWaitApproval)
		defer report(proto.MCPWaitComputer)
	}
	select {
	case r := <-ch:
		r = compat.AnnotateHealthSnapshot(name, r)
		if !r.IsError && (name == "phone_calendar_create_event" || name == "phone_reminders_create") {
			// A completed quick-result write came from this selected connection. Queued receipts returned above have
			// no executing device, and older clients leave whichever identity fields they do not supply absent.
			h.mu.Lock()
			r.SourceDeviceName = c.name
			h.mu.Unlock()
			c.mu.Lock()
			r.SourceDevicePlatform = c.meta.Platform
			c.mu.Unlock()
		}
		if standIn {
			r = withStandInNote(r, h.standInName(c), primaryName)
		}
		return r
	case <-ctx.Done():
		if confirmed {
			return proto.TextResult("Timed out waiting for the user to approve this on the phone. The approval may still be "+
				"open there, or the change may already be saved: check first (list the events / reminders / alarms / contacts) "+
				"and do not just call it again.", true)
		}
		return proto.TextResult("Timed out waiting for the iPhone (is the Persona app still open?).", true)
	}
}

// phoneCallWait is how long the hub waits for the phone to answer a call; phoneConfirmWait the same for a write the
// user approves on the phone first (as long as an ask_user question): the phone may be in a pocket, and an approval
// that comes after the hub stopped waiting is still carried out on iOS, so a short wait made the agent ask again
// and save the same thing twice (#4427).
var (
	phoneCallWait    = 2 * time.Minute
	phoneConfirmWait = 30 * time.Minute
)

// phoneConfirmedTools are the phone's tools that wait for the user before they finish (docs/apple/phone-tools.md
// "Confirmation flow"): writes approved on a card, and the ones the user finishes in a system sheet (a message they
// send themselves, #2279).
var phoneConfirmedTools = map[string]bool{
	"phone_calendar_create_event": true,
	"phone_calendar_update_event": true, // #2276
	"phone_calendar_delete_event": true,
	"phone_reminders_create":      true,
	"phone_reminders_complete":    true,
	"phone_reminders_update":      true,
	"phone_reminders_delete":      true,
	"phone_health_write_sample":   true,
	"phone_alarm_create":          true, // #2278
	"phone_timer_start":           true,
	"phone_alarm_cancel":          true,
	"phone_messages_compose":      true, // #2279: the user sends or cancels in the compose sheet
	"phone_call_start":            true, // #2280
	"phone_shortcuts_register":    true, // #2283
	"phone_home_control":          true, // #2285
	"phone_home_run_scene":        true,
	"phone_contacts_create":       true, // #2286
	"phone_contacts_update":       true,
}

// phoneOnScreenTools work only while Persona is the app on the phone's screen (docs/apple/phone-tools.md
// "Foreground restrictions"): iOS gives an app in the background no clipboard, so a silent push would wake Persona for a
// call it can only refuse (#4192). With no phone connected that offers one, the hub answers at once instead, as it
// already does for an Android phone, which stops offering them when Persona leaves the screen (and is never woken by
// push). A phone connected in the background still gets the call and refuses it itself.
var phoneOnScreenTools = map[string]bool{
	"phone_clipboard_get": true,
	"phone_clipboard_set": true,
	// The system's Health permission screen shows only over the app on screen (#13740).
	"phone_health_request_access": true,
}

// phoneNotOnScreen is the answer to a phoneOnScreenTools call no connected phone can take.
const phoneNotOnScreen = "Persona is not open on the user's phone, and the phone lets only the app on screen use the " +
	"clipboard or ask for Health access: ask the user to open Persona, then retry."

// phoneNotConnected is a phone call's answer when no phone is connected and none woke up in the background.
const phoneNotConnected = "The user's iPhone is not connected and did not wake up in the background: ask them to open the Persona app, then retry."

// connectedPhoneWithout is the connected phone a call would pick were it not for the tool (real devices before
// simulators, skipping iPadOS and preferring iOS for Health/workout tools, then the one active last): its name ("" when
// it gave none), and whether it is connected without tool.
func (h *Hub) connectedPhoneWithout(tool string) (string, bool) {
	hints := h.phoneDeviceHints()
	health := isPhoneHealthTool(tool)
	h.mu.Lock()
	defer h.mu.Unlock()
	c := h.phoneClientMatchingLocked("", "", hints, health, health)
	if c == nil || c.phoneToolNames[tool] {
		return "", false
	}
	return c.name, true
}

// connectedPhoneIDsLocked are the push ids and credentials of the phones connected now. Waking one of them would
// bring nothing: its app is already here, with the tools it offers. The caller holds h.mu.
func (h *Hub) connectedPhoneIDsLocked() map[string]bool {
	ids := map[string]bool{}
	for c := range h.clients {
		select {
		case <-c.done:
			continue
		default:
		}
		if !c.phone {
			continue
		}
		for _, id := range []string{c.phoneID, c.pushDevice, c.device} {
			if id != "" {
				ids[id] = true
			}
		}
	}
	return ids
}

// requestPhoneWake selects a provider and asks iOS to wake it without waiting for a connection.
// It reports whether a provider can be woken, including when a recent request throttles this push.
func (h *Hub) requestPhoneWake(name string) bool {
	if !h.push.ready() {
		return false
	}
	hints := h.phoneDeviceHints()
	health := isPhoneHealthTool(name)
	h.mu.Lock()
	primary, offers := h.primaryPhoneLocked(name, hints)
	connected := h.connectedPhoneIDsLocked()
	var candidates []db.PhoneToolRegistration
	for _, r := range h.phoneTools {
		if r.Platform != "" && r.Platform != "ios" {
			continue
		}
		if health && h.isRegIPadLocked(r, hints) {
			continue // never wake an iPadOS device for Health/workout tools
		}
		if connected[r.DeviceID] || (r.CredentialID != "" && connected[r.CredentialID]) {
			continue // already connected without the tool: a wake changes nothing, and the call would wait 20 s for it
		}
		if offers && r.CredentialID != primary { // with a primary device chosen, that one is woken (phone_primary.go)
			continue
		}
		for _, tool := range r.Tools {
			if tool.Name == name {
				candidates = append(candidates, r)
				break
			}
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		if health {
			iosI, iosJ := h.isRegIOSPhoneLocked(candidates[i], hints), h.isRegIOSPhoneLocked(candidates[j], hints)
			if iosI != iosJ {
				return iosI
			}
		}
		if candidates[i].UpdatedAt.Equal(candidates[j].UpdatedAt) {
			return candidates[i].DeviceID < candidates[j].DeviceID
		}
		return candidates[i].UpdatedAt.After(candidates[j].UpdatedAt)
	})
	if h.wokeAt == nil {
		h.wokeAt = map[string]time.Time{}
	}
	wakeIDs := map[string]bool{}
	for _, r := range candidates {
		if time.Since(h.wokeAt[r.DeviceID]) < 30*time.Second {
			break
		}
		h.wokeAt[r.DeviceID] = time.Now()
		wakeIDs[r.DeviceID] = true
		if r.CredentialID != "" {
			wakeIDs[r.CredentialID] = true
		}
		// Old push registrations have no credential binding until the app next registers.
		if r.Platform == "" {
			wakeIDs["legacy"] = true
		}
		break
	}
	h.mu.Unlock()
	if len(candidates) == 0 {
		return false
	}
	if len(wakeIDs) > 0 {
		h.push.wakeDevices("tool", wakeIDs)
	}
	return true
}

// wakePhone asks iOS to wake the app in the background (silent push) and waits briefly for it to connect: with primary
// not empty, for the primary device's app (another device connecting does not end the wait), else for any eligible
// phone's. It also reports whether an offline provider wake was attempted.
func (h *Hub) wakePhone(ctx context.Context, name, primary string) (*client, bool) {
	if !h.requestPhoneWake(name) {
		return nil, false
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	t := time.NewTicker(300 * time.Millisecond)
	defer t.Stop()
	for {
		if c := h.phoneClientOf(name, primary); c != nil {
			h.logf("phone woke up for a tool call in %d ms", time.Since(start).Milliseconds())
			return c, true
		}
		select {
		case <-ctx.Done():
			h.logf("phone did not wake up for a tool call within 20 s")
			return nil, true
		case <-t.C:
		}
	}
}

func (h *Hub) toolResult(id string, r proto.ToolResult) {
	h.mu.Lock()
	ch := h.calls[id]
	h.mu.Unlock()
	if ch != nil {
		select {
		case ch <- r:
		default:
		}
	}
}
