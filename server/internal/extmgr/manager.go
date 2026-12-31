// Package extmgr is the manager's extensions, connectors and bots (docs/extensions/extensions.md "Who owns what"), moved here from
// the hub as they were: the extension registry and its tables (plugins, plugin_secrets, plugin_audit, the markets),
// installing, upgrading, rolling back and removing, the markets and auto-upgrade, the programs (extension/host, their
// sandbox and egress proxy, metrics, logs, dev taps), their settings and secrets (only this package opens them), the
// extensions' tokens and their scopes, every contribution's consumer (UI, themes, widgets, shortcuts, the personal
// agents' sources, agent filters, model providers and quota, cua / ego / imessage, programs on computers, the
// assistant's skills, the knowledge base's and the channels' parts); the connector framework with every source
// (connector_secrets, the inbox's rounds, mail, GitHub, iMessage, the lark-cli path, the sign-ins); the Feishu bot's
// long connection and the WeChat bot, their pairing and credentials. It runs in `personad assistant` beside the
// assistant (its inbox, knowledge base and channels take their sources in-process) and the devices (the computers);
// the hub relays the apps' requests on extwire.Routes to it and keeps the last of what it reports. It does not import
// the hub, nor the hub it.
package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/agents"
	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/exttools"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/cliport"
	"github.com/nwverse/persona/server/internal/collabwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicecontrol"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/botlink"
	"github.com/nwverse/persona/server/internal/extmgr/guestdm"
	"github.com/nwverse/persona/server/internal/extmgr/jobrunner"
	"github.com/nwverse/persona/server/internal/extmgr/moduleslot"
	"github.com/nwverse/persona/server/internal/extmgr/outwardwrite"
	"github.com/nwverse/persona/server/internal/extmgr/owneraction"
	"github.com/nwverse/persona/server/internal/extmgr/sourcesubs"
	"github.com/nwverse/persona/server/internal/extmgr/xcall"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lcuconfirm"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/remoteimage"
	"github.com/nwverse/persona/server/internal/secretkey"
	"github.com/nwverse/persona/server/internal/update"
)

// Host is the bus connection to the hub (the manager's).
type Host interface {
	Call(ctx context.Context, method string, params, out any) error
	Notify(event string, params any) error
}

// Devices is the manager's own connections to the computers (internal/devices.Devices).
type Devices interface {
	Has(id string) bool
	CallNode(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error)
}

// Options are how the manager reaches what it needs.
type Options struct {
	BuiltinBootstraps    map[string]extension.BuiltinBootstrap
	BuiltinModuleAliases []string
	ModuleAliasesChanged func()
	// EnableModule turns the owner's switch of one module on. A claim calls it for the module it claimed.
	EnableModule func(ctx context.Context, id string) error
	// Modules seeds this manager's effective module choices before the first live update. The zero value has every
	// module on.
	Modules moduleswitch.Set
	// ClaimedModule is the owning host adapter's exact installation contract and durable authority source for one
	// module whose records survive package replacement. Nil keeps ordinary extension behavior.
	ClaimedModule modapi.ClaimedModulePolicy
	// ClaimMigration executes an explicit owner-confirmed cutover for a claimed module. Nil keeps the read-only
	// status surface unavailable and prevents any implicit migration.
	ClaimMigration ClaimMigrationService
	// HostSpaceBound classifies an extension tool as a product of a host-managed builtin conversation space that
	// has no manifest track kind. HostSpaceAdmit validates the caller's evidence and binding against the live
	// installation and the domain's claim state. The extension manager stays domain-neutral: composition supplies
	// both predicates; nil keeps the declarative track-kind rules only.
	HostSpaceBound func(extensionID, toolID string) bool
	HostSpaceAdmit func(ctx context.Context, extensionID, toolID string, call exttools.SpaceCall, binding exttools.SpaceBinding) bool
	// HostTools lists tool names the assistant owns (built-in prompt definitions) but whose implementation the
	// composition routes to an active claimed extension runtime. A package manifest cannot declare these names: the
	// hub reserves their tool family for its own tools, so the composition supplies the declarations and the same
	// HostSpaceBound/HostSpaceAdmit policy gates discovery and execution. The manager interprets neither domain names
	// nor access values beyond the wire read/write classification.
	HostTools func(extensionID string) []HostToolDecl
	// Dir is the data directory (~/.persona): hub.json, extensions/ in it, and secret.key unless SecretKey says.
	Dir string
	// SecretKey is the manager's own key file (the built-in manager's in its directory, managerconf.OwnFile); "":
	// Dir's secret.key.
	SecretKey string
	// ConfigFile is the manager's manager.json, with its sections of the configuration (managerconf); "": hub.json's.
	ConfigFile string
	Config     *Config // nil: read from Dir and ConfigFile
	Store      Store   // nil: nothing is kept (tests)
	Logf       func(format string, args ...any)
	Build      update.Build
	Hub        Host
	Devices    Devices
	// KeepsChatTitle is the title policy for the Orca bots' chats (agents.HeldBots); nil keeps every title back.
	KeepsChatTitle agents.KeepsChatTitle
	// BlocksAgentSession is the block of a computer's Agent folder rules, for its Orca bots; nil blocks nothing (tests).
	BlocksAgentSession agents.BlocksSession
	BlocksAgentFolder  agents.BlocksFolder // the same of a folder alone: a bot that lives there is refused
	// ManagerID is the manager's id ("" is the built-in one's, the assistant).
	ManagerID string
	// HubURL and HubClient are how the manager reaches the hub (its manager.json's hub, and the client that pins the
	// hub's key), and HubProofKey its proof's key (extwire.ProofKey of its bus token, never the token). A relayed
	// manager's extensions call the hub's API through them (hub_relay.go).
	//
	// HubRemote says the built-in manager does not run as the hub's child beside it: it is a service of its own or
	// runs elsewhere, so Config.Listen is not necessarily the hub's listener and Config.Token is not a credential its
	// extensions may use. Its extensions are relayed like any other manager's. The hub's own child leaves it false and
	// reaches the hub directly at Config.Listen. It has no effect on a non-built-in manager, which is always relayed.
	HubURL      string
	HubClient   *http.Client
	HubProofKey string
	HubRemote   bool
	// Assistant asks the assistant in this process what the hub used to ask it over the bus (same methods and
	// params: channels.receive, feishu.message, inbox.collected, kb.*…); nil: none here (tests).
	Assistant func(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error)
	// DispatchCollabTurn is an in-process port. No extension or model may issue a permit.
	DispatchCollabTurn func(context.Context, collabwire.TurnDispatchRequest, func(context.Context) error) (collabwire.TurnDispatchOutput, error)
	// AssistantEvent tells the assistant an event the hub used to send it (feishu.owner).
	AssistantEvent func(event string, params json.RawMessage)
	WorkspaceTurns func() WorkspaceTurns
	// GuestDM is the host-assembled visitor policy registry.
	GuestDM      guestdm.Service
	ScopedReview scopedReviewer
	// AssistantSocket serves the assistant's WebSocket routes (assistantwire.SocketRoutes: a meeting's audio socket),
	// which the hub relays here over a relay stream like the extensions' routes; nil: they are 404 (tests).
	AssistantSocket http.HandlerFunc
	// AudioStreamAdmission applies the Manager writer-lease gate before a migratable audio WebSocket is proxied to a
	// candidate extension. The legacy Assistant socket applies the same gate itself. nil (tests) admits directly.
	AudioStreamAdmission func() (release func(), ok bool)
	// Runtime is the module-owned private runtime (local bridges and run
	// credentials). The composition root supplies one; nil disables its seams.
	Runtime RuntimeSeams
	// PackageContracts are what the packages that take a module's slot must declare. Such a package is installed only
	// from the official market and only when it fulfills its contract.
	PackageContracts []moduleslot.Contract
	// RecordingCapture returns the assistant's server-internal meeting capture port (a recordingwire.Capture);
	// nil when recording is absent or switched off (tests).
	RecordingCapture func() any
	// RecordingBridge returns the independent host-Ports provider for the recording UDS seams. It does not depend on
	// a live legacy Capture; nil falls back to type-asserting RecordingCapture for older embedders.
	RecordingBridge func() any
	// BuiltinExecutable overrides the binary used for compiled standard extensions. Production leaves it empty and
	// runs the current personad executable; an integration harness can point it at a separately built personad.
	BuiltinExecutable string
	// TranscriptionChanged invalidates the assistant's availability cache after an extension registry change, and when the
	// recording extension starts or stops. It must not block or call back into the registry; nil means no observer.
	TranscriptionChanged func()
	// TracksChanged invalidates the headless track registry after extension contributions change.
	TracksChanged func()
	// MCPToolsChanged tells the assistant its extensions' tools may have changed, so running personad mcp processes
	// list them again (assistant_tools.go). It is invoked only when the offered tool set's key actually changes.
	MCPToolsChanged func()
	// DialRelay opens the hub's relay channel with query.
	DialRelay func(ctx context.Context, query string) (*websocket.Conn, error)
	// Connected says whether the bus is up now (nil: always), and Connection which connection it is: a comparable
	// value, another one for each connection whose handshake went through (nil: none known; hub_relay.go).
	Connected  func() bool
	Connection func() any
	// Ask shows a card on the phones and waits for its answer, in the assistant's interaction queue (its askHub);
	// ctx ending withdraws the card. nil: the hub is asked (tests).
	Ask func(ctx context.Context, ix proto.Interaction) (proto.Resolution, error)
	// AskPrepared retains an assistant-owned mutation through clarification. It is separate from Ask so runtime-owned
	// coding-Agent permission cards cannot accidentally acquire a second execution path.
	AskPrepared func(context.Context, proto.Interaction, approval.Operation) (approval.Outcome, error)
	// SecretFillReady and ApproveSecretFill are the assistant's side of a browser fill (its secret_fill.go;
	// browser_secrets.go here): why a computer cannot take one now (nil when it can), and its hand-off card or Always
	// rules for the items on the site, which say who approved it ("rule", "device:<id>") or, "", the tool's answer.
	// nil: browser_run refuses references.
	SecretFillReady   func(ctx context.Context, machine string) error
	ApproveSecretFill func(ctx context.Context, convMachine, session, machine, site string, items []string, card proto.SecretHandoffInput) (approvedBy, answer string, err error)
	// AssistantMachine is where the assistant's conversations run ("" while not known).
	AssistantMachine func() string
	// AssistantTools are the assistant's tools now (a connector's tool may not shadow one).
	AssistantTools func() []proto.Tool
	// AnswerableCalls supplies live call context for the app's voice handshake.
	AnswerableCalls func(ctx context.Context, extensionID string, hasHubCredential bool) string
	// LauncherReferences are the model providers' keys that hold references, for their providers' details (nil: none).
	LauncherReferences func(ctx context.Context) []LauncherReference
	// Lang and Timezone are the user's language and zone ("" when not known).
	Lang     func() i18n.Lang
	Timezone func() string
	// PublicURL is the hub's web address as the hub runs with it now (its hello, #36081). hub.json's public_url as
	// this process read it at its start is older when the address changed and only the hub was started again; nil,
	// or "" (an older hub, or one with none): that copy.
	PublicURL func() string
	// Pages draws the assistant's pages (Dashboards, #15017) under the reserved extension id PagesExtension
	// (pages_hook.go); nil: there are none (only the default manager has them).
	Pages Pages
	// OnSendFact receives settled send facts asynchronously strictly after DB persistence and outside locks.
	OnSendFact func(connectorwire.SentAsUser, int64)
	// DRQuarantine reports whether the manager is in disaster-recovery quarantine safe mode.
	DRQuarantine func() bool
	// LegacyUIPlaces filters the existing UI discovery feed at the Manager's export boundary.
	LegacyUIPlaces func([]UIPlace) []UIPlace
}

// Manager is the extensions, connectors and bots as the manager runs them.
type Manager struct {
	connectorOAuth connectorOAuthStore
	localUsage     machineUsageCache
	// meetingsL: the meetings the assistant joins and books, at any provider (meetings_api.go).
	meetingsL meetingsLayer
	// handoffRulesMu: one change of the hand-off rules at a time (secret_handoff_rules.go).
	handoffRulesMu sync.Mutex
	// secretUnlockWaits deduplicates and bounds locked-provider unlock waits for browser_run (browser_secrets_wait.go).
	secretUnlockWaits       browserSecretUnlockWaits
	secretUnlockWaitTimeout time.Duration
	secretUnlockNow         func() time.Time
	// ownerUITokens are the one-use owner tokens ui.action hands extensions granted assistant.entries.write
	// (owneraction/ui_tokens.go).
	ownerUITokens owneraction.UITokens
	// inboxReads are each source's latest read by the Inbox, for the Inbox Sources pages (sourcesubs/builtin.go).
	inboxReads sourcesubs.Reads
	// errReports: the error reports' pipeline (error_reports.go).
	errReports errorReports
	// webSpans: each device's web spans this minute (web_telemetry.go).
	webSpans webSpanBudget
	// sdkEnvelopes: each device's Sentry SDK envelopes this minute (sdk_envelope.go).
	sdkEnvelopes sdkEnvelopeBudget
	// browserBackends: pluggable BrowserBackend registry for extension browser.machines / browser.run (#12866).
	browserBackends browserRegistry
	// cookieSync: ephemeral in-memory AES-256-GCM relay for cross-machine browser cookie sync (browser_cookies_sync.go).
	cookieSync cookieSyncVault
	// iphoneTurns: one iphone_do at a time per iPhone, across conversations (iphone.go, iphoneTurn).
	iphoneTurns sync.Map
	// iphoneFollowup: bounded follow-up status refreshes while a paired iPhone is "connecting" (iphone.go).
	iphoneFollowup iphoneFollowup
	// serving: the requests the hub relayed to the extensions being served now, a WebSocket (a voice call, an
	// extension's live view) for as long as it is open (Serving).
	serving atomic.Int64
	// mcpToolsNotifyMu serializes the offered-key compute/compare/update in notifyAssistantToolsNow so concurrent
	// deferred-startup and inline notifications cannot both observe the old key, both fire the callback, or let a
	// stale computation overwrite a newer key (assistant_tools.go). The lock is taken BEFORE the key is computed, so
	// computation itself is part of the serialized transition. mcpToolsLastKey is the last key whose change was
	// notified and mcpToolsKeyKnown says whether any key has been committed (the initial key may be the empty set,
	// which must still fire the first notification); the mutex guards both.
	mcpToolsNotifyMu sync.Mutex
	mcpToolsLastKey  string
	mcpToolsKeyKnown bool
	// mcpToolsKeyHook is a deterministic interleaving seam for the notification regression tests: when non-nil,
	// assistantToolsKey invokes it with the assembled key while mcpToolsNotifyMu is held (key computation runs
	// inside the locked transition). Production leaves it nil.
	mcpToolsKeyHook func(key string)

	opts Options
	cfg  *Config
	// healthClaimFreeBytes is a test seam for server-side disk-capacity measurement. Production uses the manager data
	// directory and never trusts client-supplied available_bytes.
	healthClaimFreeBytes func() (int64, error)
	// larkxPeerUser overrides the direct-chat peer lookup used by the
	// same-source send guard; nil uses the concrete *db.DB inbox projection.
	larkxPeerUser func(ctx context.Context, chatID string) (string, bool, error)
	version       string
	build         update.Build
	logger        *log.Logger
	store         Store
	kbHealth      kbHealthCache
	voiceModels   xcall.PluginModelCache
	sourceSyncNow func() time.Time // test clock for source observations
	secret        *secretkey.Box

	ctx           context.Context
	webBundleUses webBundleUses

	// cloud is the cloud hosts' bindings lock and start-and-reconnects (extension_cloud.go).
	cloud cloudState

	mail                     Mail
	connectors               *connector.Registry
	connectorChanges         sync.Map // connector ID -> *connectorChange
	connectorSettingsPending atomic.Bool
	larkCLIRefreshMu         sync.Mutex
	larkCLIRecovery          larkCLIRecovery
	larkDocs                 larkDocsProbe // whether lark-cli runs here, for the document reader (lark_docs.go)
	// imessageSettingsMu serializes the Messages settings/delete transitions with applyIMessage. The documented
	// lock order for the Messages switch machinery is:
	//
	//	connectorChange(imessage).restart -> runtime lock(id) (extensions.lockRuntime) -> imessageSettingsMu ->
	//	connectorChange(imessage).mu -> connectorChange(imessage).registering -> the leaf locks
	//	(extensions.ps.mu via ownerOf, connector.Registry.mu, the extension registry lock, the markets lock,
	//	providerReader.mu, kbPostsMu).
	//
	// addExtensionConnector and removeExtensionConnector hold connectorChange(imessage).mu and deliberately do not
	// take imessageSettingsMu. The runtime reconciler publishes the reader after the old process stops. The
	// preference reconciler (retryConnectorPreferences, listedConnectors) runs under ch.mu and never takes
	// imessageSettingsMu, the runtime lock or ch.restart. AI paths never restart the extension, so they never take
	// the runtime lock. Lock-free readers (the nodes.call content gate, imessageHeld, the connectors presentation,
	// extension contributions) take no lock beyond connectorOnForProgram's registering.
	imessageSettingsMu imessageContextLock
	imessageArchive    imessageArchiveFence
	imessageReads      sync.RWMutex // joins node calls before the next reader starts
	imessageEpoch      atomic.Uint64
	imessageAIPending  atomic.Bool
	// Owner routes and sharing gates observe the same selected Mac and revision.
	imessageProvider atomic.Pointer[providerReader]
	// imessageSwitch is the single derived switch record for id imessage (#16271, T16271-7): the connector
	// regime (none/package/other/outgoing), the owner's stored generic choice G and whether it is known,
	// the preferences-unread flag, bridge readiness, the effective registry switch E, hostOff (the last registry
	// write was the package derivation and may differ from G), the published Inbox-visibility capability bit and
	// the sampled V. It is written only under connectorChange(imessage).mu by imessageSwitchLocked; lock-free
	// readers (imessageHeld, imessageContentHanded, connectorSwitchShown, the list presentation) load one snapshot
	// and read config/atomics only — they never call connector.Registry.Get/Enabled. imessageSwitchTrace is a test
	// seam invoked under that same lock; production leaves it nil.
	imessageSwitch      atomic.Pointer[imessageSwitchRecord]
	imessageSwitchTrace func(imessageSwitchRecord)
	// imessageRestartTrace is a test seam invoked whenever the Messages owning extension is restarted through the
	// connector-switch path (connectorSwitched). Production leaves it nil; the generic-switch-while-held regression
	// counts restarts through it because a held (effective-off) connector's replacement process does not initialize
	// until the hold releases.
	imessageRestartTrace func(id string)
	// subs are the source subscriptions (subscriptions.go); not running until Run. The connectors' events start before
	// them (connectorChanged).
	subs          sourcesubs.Entry
	connectorsOff sync.Map // connector ID -> true for connectors that default to off
	migrated      sync.Map
	githubExt     githubExtREST
	media         mediaCache
	avatars       *remoteimage.Fetcher // the avatars route's (avatars.go)
	mapTiles      *mapTiles            // the map tiles routes' (map_tiles.go)
	recalls       recallLocks
	jobProbes     jobProbes
	extensions    *extensions
	moduleUpdates sync.Mutex // orders module reconciliation with extension startup
	moduleSwitch  atomic.Pointer[moduleswitch.Set]
	extTokens     extTokens
	// Private per-module sockets and run credentials live in the module-owned
	// Runtime supplied through Options; the manager reaches them only through
	// that generic interface.
	legacyCalls      legacyCalls
	lastLeaseRenewAt atomic.Int64 // unix nanos of last extensionLeaseLoop round (#18578)
	uiPages          pageSessions
	uploads          uploads // files on their way to an extension's page (extension_uploads.go)
	uiDelivery       pageDelivery
	extTerms         extTerminalManager
	agents           *agents.Service
	// orcaBots are the Orca bots found on the computers (orcabots.go, #16891), each an Agents → Bots source.
	orcaBots orcaBotDiscovery
	bots     botHub
	// collab is multi-agent group collaboration, the Messages tab's "collab" source (collab_host.go).
	collab collabHost
	// collabLark is the Feishu liaison of group collaboration (collab_lark.go).
	collabLark collabLark
	channels   channelsHub
	chans      struct{ in inbound }
	// guestDM is the host-assembled visitor policy registry.
	guestDM guestdm.Service
	// clarificationProofs are one-time owner-question attestations issued after
	// a fresh channel action, never reusable approval capabilities.
	clarificationProofs clarificationProofBook
	inbox               inboxSources
	larkDefault         larkDefault
	admin               struct {
		extensions extensionGate
		now        func() time.Time // the admin UI's clock (tests move it)
	}
	// The lease round's clock (nil: time.Now; tests move it).
	extensionLeaseNow func() time.Time

	purgeMu   sync.Mutex
	purgeOnce sync.Once
	purgeWake chan struct{}

	// kbPostsMu drains admitted connector posts before disabling ingestion and deleting saved content.
	kbPostsMu sync.RWMutex

	// apiMux are the manager's routes (Handler).
	apiMux *http.ServeMux

	// machines, byID: the computers (machines.go); fleetMu guards them.
	fleetMu            sync.Mutex
	machines           []*Machine
	byID               map[string]*Machine
	isMemberNow        atomic.Bool
	drQuarantinedNow   atomic.Bool
	drLocalQuarantined atomic.Bool
	roleMemberApplied  atomic.Bool
	hello              atomic.Pointer[assistantwire.Hello]

	// cuaSessions is what is known of the Cua Driver session labels the computer tools call under (computer_session.go).
	cuaSessions cuaSessionBook

	starting atomic.Bool
	started  chan struct{} // closed once Run started everything
	stopped  chan struct{}

	// schedules is the extension job arm/pause loop (#13402, schedules.go); created in New and started from Run.
	schedules *scheduler
	// jobRunner dispatches due pending storage queue jobs for queues that
	// explicitly opt in with dispatch: true (extension_jobrunner.go). It stays
	// disabled by default until explicitly enabled.
	jobRunner *jobrunner.Runner

	reportMu            sync.Mutex
	reportSent          []byte
	reportBotIdentities []extwire.BotIdentity
	lookRefs            extension.LookRefCache
	// reservedLogged are the "<extension> <feature>" pairs whose reserved module feature was dropped and logged once
	// (extension_api.go).
	reservedLogged sync.Map

	// ruleStore keeps the user's per-chat rules (chat_rules.go): the manager's setting connector_chat_rules, made in New.
	// It is set before Run, which reads it as the gate starts (startConnectorGate): assigned later it would race with that
	// read. Tests put another in its place.
	ruleStore userRuleStore
	userRules userRules

	// images are the pictures extensions serve through the hub (extension_images.go).
	images imageProxy

	// droppedWait is noticeDropped's first wait between two tries, doubled after each.
	droppedWait time.Duration
}

// New is the manager of opts; nothing runs until Run.
func New(opts Options) *Manager {
	if opts.Logf == nil {
		opts.Logf = func(string, ...any) {}
	}
	cfg := opts.Config
	if cfg == nil {
		var err error
		if cfg, err = loadConfig(opts.Dir, opts.ConfigFile); err != nil {
			opts.Logf("extensions: configuration: %v", err)
			cfg = &Config{}
		}
	}
	for _, w := range cfg.warnings {
		opts.Logf("extensions: %s", w)
	}
	if cfg.dir == "" {
		cfg.dir = opts.Dir
	}
	if cfg.Lark.CLI != nil && !cliport.Available(opts.Modules) { // built in but switched off: as a build without it
		opts.Logf("extensions: lark.cli is not read: the lark module is switched off in the modules setting")
		c := *cfg
		c.Lark.CLI = nil
		cfg = &c
	}
	modules := opts.Modules
	opts.Modules = moduleswitch.Set{}
	guestDM := opts.GuestDM
	if guestDM == nil {
		guestDM = guestdm.NewRegistry(nil)
	}
	h := &Manager{opts: opts, cfg: cfg, version: opts.Build.Version, build: opts.Build, store: opts.Store,
		logger: log.New(logWriter(opts.Logf), "", 0), guestDM: guestDM}
	h.bots.link = botlink.New(opts.Logf, botlink.DefaultExitTimeout, func(api botport.Client) botlink.Conn { return botport.NewConn(api, h.botEventHandler(api), h.logf) })
	if prepare := usageProvider.Load(); prepare != nil {
		h.localUsage.prepare = *prepare
	}
	h.moduleSwitch.Store(&modules)
	h.secret = secretkey.NewWithFallback(h.secretKeyPath()) // and the old keys while a rotation keeps them
	h.ruleStore = &settingRuleStore{h: h}
	h.byID = map[string]*Machine{}
	h.started = make(chan struct{})
	h.stopped = make(chan struct{})
	h.schedules = newScheduler(h)
	h.jobRunner = h.newJobRunner()
	h.extTokens.dropped = h.tellHubDropped
	h.droppedWait = time.Second
	h.avatars = newAvatars(cfg.dir, h.avatarDoH, opts.Logf)
	h.mapTiles = newMapTiles(cfg, h.avatarDoH, opts.Logf)
	return h
}

// logWriter is a log.Logger's writer onto logf.
type logWriter func(string, ...any)

func (l logWriter) Write(p []byte) (int, error) {
	s := string(p)
	if n := len(s); n > 0 && s[n-1] == '\n' {
		s = s[:n-1]
	}
	l("%s", s)
	return len(p), nil
}

func (h *Manager) logf(format string, args ...any) { h.opts.Logf(format, args...) }

// ---- what the code moved from the hub asks of the hub's parts, here ----

// publicURL is the hub's web address, which its links start with: the one the hub runs with now when it says
// (Options.PublicURL), else hub.json's public_url as this process read it at its start; "" with neither.
func (h *Manager) publicURL() string {
	if h.opts.PublicURL != nil {
		if u := strings.TrimSpace(h.opts.PublicURL()); u != "" {
			return u
		}
	}
	if h.cfg == nil {
		return ""
	}
	return h.cfg.PublicURL
}

// userLang is the user's language (the hub's hello says it).
func (h *Manager) userLang() i18n.Lang {
	if h.opts.Lang != nil {
		if l := h.opts.Lang(); i18n.Valid(l) {
			return l
		}
	}
	return i18n.Default
}

// requestLang is the language of the answer to r: the hub's, passed on with it.
func (h *Manager) requestLang(r *http.Request) i18n.Lang {
	if l := i18n.From(r.Context()); l != "" {
		return l
	}
	if l := principalOf(r.Context()).Lang; i18n.Valid(l) {
		return l
	}
	return i18n.FromRequest(r).Or(h.userLang())
}

// ownerName is whose Persona this is (manager.json assistant.owner, the hub's hello).
func (h *Manager) ownerName() string {
	if hl := h.hello.Load(); hl != nil {
		return hl.Owner
	}
	return ""
}

// isMember: this hub is a member of a mesh group (its center runs what runs once),
// or DR quarantine safe mode is active (suppressing autonomous loops/bots until unquarantined).
// It stays one until followRole has applied the change, whichever flag turned first.
func (h *Manager) isMember() bool { return h.roleMemberApplied.Load() || h.memberNow() }

// memberNow is what the hub and the quarantine say, before the manager follows it.
func (h *Manager) memberNow() bool { return h.isMemberNow.Load() || h.drQuarantined() }

type drQuarantineReader interface {
	GetManagerDRQuarantine(ctx context.Context) (db.DRQuarantine, error)
}

func (h *Manager) drQuarantined() bool {
	if h == nil {
		return false
	}
	if h.opts.DRQuarantine != nil && h.opts.DRQuarantine() {
		return true
	}
	return h.drQuarantinedNow.Load() || h.drLocalQuarantined.Load()
}

func (h *Manager) refreshLocalDRQuarantine(ctx context.Context) {
	if h == nil || h.store == nil {
		return
	}
	r, ok := h.store.(drQuarantineReader)
	if !ok {
		return
	}
	q, err := r.GetManagerDRQuarantine(ctx)
	if err != nil {
		// Fail closed on read error.
		h.drLocalQuarantined.Store(true)
		h.logf("dr: extmgr fail-closed quarantine: %v", err)
		return
	}
	h.drLocalQuarantined.Store(q.Active)
}

// SetDRQuarantine overrides the local DR quarantine state (intended for tests).
func (h *Manager) SetDRQuarantine(active bool) {
	if h != nil {
		h.drLocalQuarantined.Store(active)
	}
}

func (h *Manager) sealKey(plain string) (string, error) { return h.secret.Seal(plain) }

func (h *Manager) openKey(sealed string) (string, error) { return h.secret.Open(sealed) }

// errBusOffline: the hub is not connected.
var errBusOffline = errors.New("not connected to the hub")

// callHub is app.call on the hub's app AppHub.
func (h *Manager) callHub(ctx context.Context, method string, params, out any) error {
	if h.opts.Hub == nil {
		return errBusOffline
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	var res json.RawMessage
	if err := h.opts.Hub.Call(ctx, assistantwire.MethodApp, assistantwire.AppCall{AppID: extwire.AppHub, Method: method, Params: raw}, &res); err != nil {
		return err
	}
	if out == nil || len(res) == 0 {
		return nil
	}
	return json.Unmarshal(res, out)
}

// broadcast sends message to every app (ws.broadcast).
func (h *Manager) broadcast(message any) {
	if h.opts.Hub == nil {
		return
	}
	raw, err := json.Marshal(message)
	if err != nil {
		return
	}
	if err := h.opts.Hub.Notify(assistantwire.EventBroadcast, assistantwire.Broadcast{Message: raw}); err != nil && !errors.Is(err, context.Canceled) {
		h.logf("broadcast: %v", err)
	}
}

// approveOutcome asks the user on the phone to allow a sensitive call (the hub's card), and says how the card ended
// (proto.Resolution.Outcome): a refusal is the user's own decline only when it is proto.OutcomeDeclined; otherwise
// nobody answered it (notApproved).
func (h *Manager) approveOutcome(ctx context.Context, by asker, tool, summary string, input json.RawMessage) (bool, string) {
	return h.approveOutcomeWithClass(ctx, by, tool, summary, input, "")
}

// approveOutcomeWithClass is approveOutcome stamped with a trusted owner decision class.
func (h *Manager) approveOutcomeWithClass(ctx context.Context, by asker, tool, summary string, input json.RawMessage, class proto.DecisionClass) (bool, string) {
	r, _ := h.approveCardWithClass(ctx, by, tool, summary, input, class, false)
	return r.Allow != nil && *r.Allow, r.Outcome()
}

// declinedText is what a call the user declined on the phone answers.
const declinedText = "The user declined this on the phone. Do not retry it unless they ask."

// notApproved is what a call whose card did not let it go answers (outcome: how the card ended): the user's decline
// only when they declined it themselves on a device; otherwise nobody answered it (it expired, was withdrawn or
// cleared, someone else answered it), and the model is told the user did not decline it.
func notApproved(outcome string) proto.ToolResult {
	if outcome == proto.OutcomeDeclined {
		return proto.TextResult(declinedText, true)
	}
	return proto.TextResult(prompts.RenderOutboundUnanswered(prompts.OutboundUnanswered{Outcome: outcome, Nothing: "nothing was done"}), true)
}

// notApprovedResolution surfaces an explicit supervisor denial (with its reason, never claiming the user declined it)
// while keeping notApproved's exact contract for user declines and unanswered outcomes.
func notApprovedResolution(r proto.Resolution) proto.ToolResult {
	if devicecontrol.SupervisorDenied(r) {
		reason := strings.TrimSpace(r.Reason)
		if reason != "" {
			return proto.TextResult("The supervisor denied this device-control request (the user did NOT decline it): "+reason+". Nothing was done.", true)
		}
		return proto.TextResult("The supervisor denied this device-control request (the user did NOT decline it); nothing was done.", true)
	}
	return notApproved(r.Outcome())
}

// refusalWord is how the log says a card ended that did not let a call go: "declined" only for the user's own decline.
func refusalWord(outcome string) string {
	if outcome == proto.OutcomeDeclined {
		return "declined on the phone"
	}
	return "not answered on the phone (" + outcome + ")"
}

// approveCard is approveOutcome for a caller that keeps a record of the answer: it gives the answer itself and the id of the
// card that asked.
func (h *Manager) approveCard(ctx context.Context, by asker, tool, summary string, input json.RawMessage) (proto.Resolution, string) {
	return h.approveCardWithClass(ctx, by, tool, summary, input, "", false)
}

// approveCardWithClass is approveCard stamped with a trusted owner decision class.
func (h *Manager) approveCardWithClass(ctx context.Context, by asker, tool, summary string, input json.RawMessage, class proto.DecisionClass, private bool) (proto.Resolution, string) {
	ix := proto.Interaction{
		ID: "ix_" + randomHex(6), MachineID: by.machine, SessionID: by.session, Kind: proto.IxPermission, ToolName: tool, Summary: summary,
		ToolInput: input, SessionTitle: "Persona", Cwd: h.askerCwd(by), DecisionClass: class, OutwardWrite: class == proto.DecisionOutward, Private: private,
		CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(15 * time.Minute).UTC(),
	}
	var (
		followRule connector.UserRule
		canFollow  bool
	)
	if !private {
		followRule, canFollow = h.clubFollowCardRule(ctx, by, tool, input)
	}
	if canFollow {
		yes := true
		ix.AlwaysLabel = clubFollowAlwaysLabel
		ix.AlwaysHonored = &yes
	}
	r, _ := h.waitInteraction(ctx, ix)
	if canFollow && r.Allow != nil && *r.Allow && r.Always && r.AnsweredBy == "" && !r.Remembered && !r.Late {
		h.grantClubFollowCardRule(ctx, followRule, summary)
	}
	return r, ix.ID
}

// waitInteraction shows ix on the phones and waits for its answer (the assistant's interaction queue, in this
// process; the caller going away withdraws it).
func (h *Manager) waitInteraction(ctx context.Context, ix proto.Interaction) (proto.Resolution, error) {
	if h.opts.Ask == nil {
		return proto.Resolution{}, errAssistantOffline
	}
	r, err := h.opts.Ask(ctx, ix)
	autoIx, _ := lcuconfirm.ApprovalCard(ctx, ix)
	if r.Allow != nil && *r.Allow && !r.UserAllowed() && !proto.MaintenanceAllowed(ix, r, time.Now()) && !devicecontrol.SupervisorAllowed(ix, r, time.Now()) && !proto.AutonomousAllowed(autoIx, r, time.Now()) {
		r.Allow = nil
	}
	if proto.InternalMaintenanceApproval(ix) && r.Remembered {
		r.Allow = nil // forced reruns require a fresh decision, not a remembered grant
	}
	if err != nil || ctx.Err() != nil || !time.Now().Before(ix.ExpiresAt) || r.Late || r.Cancel || r.Dismiss {
		r.Allow = nil
	}
	return r, err
}

func (h *Manager) waitPrepared(ctx context.Context, ix proto.Interaction, op approval.Operation) (approval.Outcome, error) {
	if proto.InternalMaintenanceApproval(ix) {
		if op.Apply == nil {
			return approval.Outcome{}, fmt.Errorf("%w: maintenance operation has no apply callback", approval.ErrNotApplied)
		}
		r, err := h.waitInteraction(ctx, ix)
		if err != nil {
			return approval.Outcome{}, fmt.Errorf("%w: %w", approval.ErrNotApplied, err)
		}
		if ctx.Err() == nil && time.Now().Before(ix.ExpiresAt) && (r.UserAllowed() || proto.MaintenanceAllowed(ix, r, time.Now())) {
			text, err := op.Apply(ctx, r)
			return approval.Outcome{Text: text}, err
		}
		return approval.Outcome{Text: op.Unanswered}, nil
	}
	if h.opts.AskPrepared != nil {
		return h.opts.AskPrepared(ctx, ix, op)
	}
	if h.opts.Ask == nil {
		return approval.Outcome{}, fmt.Errorf("%w: %w", approval.ErrNotApplied, errAssistantOffline)
	}
	// Embedders that predate AskPrepared keep their original one-shot approval
	// behavior. The production assistant supplies AskPrepared for clarification.
	r, err := h.opts.Ask(ctx, ix)
	if err != nil {
		// The legacy wait never entered Apply, and the embedder does not report whether a card was shown.
		return approval.Outcome{CardRegistrationUnknown: true}, fmt.Errorf("%w: %w", approval.ErrNotApplied, err)
	}
	if err := ctx.Err(); err != nil {
		return approval.Outcome{CardRegistered: true}, fmt.Errorf("%w: %w", approval.ErrNotApplied, err)
	}
	if (!ix.ExpiresAt.IsZero() && !time.Now().Before(ix.ExpiresAt)) || r.Late || r.Cancel || r.Dismiss || (ix.Private && r.Remembered) {
		return approval.Outcome{Text: op.Unanswered}, nil
	}
	ownerOnly := op.OwnerOnly && !(op.OutwardUserConfirmable && ix.OutwardWrite && outwardwrite.CanAutoApprove(ctx, h.store))
	autoIx := ix
	if !ownerOnly && op.OutwardUserConfirmable {
		autoIx = outwardwrite.AutonomousCard(ix)
	}
	switch {
	case r.UserAllowed() || !ownerOnly && proto.AutonomousAllowed(autoIx, r, time.Now()): // an OwnerOnly write takes the owner's own answer
		text, err := op.Apply(ctx, r)
		return approval.Outcome{Text: text, CardRegistered: true}, err
	case r.UserDenied():
		text := op.Denied
		if text == "" {
			text = "The user declined the change: nothing changed."
		}
		return approval.Outcome{Text: text}, nil
	default:
		return approval.Outcome{Text: op.Unanswered}, nil
	}
}

// callAssistant asks the assistant in this process (Options.Assistant).
func (h *Manager) callAssistant(ctx context.Context, method string, params, out any) error {
	if h.opts.Assistant == nil {
		return errAssistantOffline
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	res, err := h.opts.Assistant(ctx, method, raw)
	if err != nil {
		return err
	}
	if out == nil || len(res) == 0 {
		return nil
	}
	return json.Unmarshal(res, out)
}

// notifyAssistant tells the assistant in this process an event.
func (h *Manager) notifyAssistant(event string, params any) error {
	if h.opts.AssistantEvent == nil {
		return errAssistantOffline
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	h.opts.AssistantEvent(event, raw)
	return nil
}

// assistantUp: the assistant is here to take calls.
func (h *Manager) assistantUp() bool { return h.opts.Assistant != nil }

// assistantEvents are what this code takes of the assistant's events to the hub (inbox.changed, kb.changed…): they
// come here in-process instead (AssistantSaid).
var assistantEvents = map[string]func(*Manager, json.RawMessage){}

func onAssistantEvent(event string, f func(*Manager, json.RawMessage)) { assistantEvents[event] = f }

// AssistantSaid takes one of the assistant's events that is this code's (handled false: the hub's).
func (h *Manager) AssistantSaid(event string, params json.RawMessage) (handled bool) {
	f, handled := assistantEvents[event]
	if handled && h.startedNow() {
		defer h.containPanic()
		f(h, params)
	}
	return handled
}

// errAssistantOffline is the hub's "the assistant can't be reached right now".
var errAssistantOffline = i18n.Err("hub-assistant_link.offline")

func (h *Manager) String() string { return fmt.Sprintf("extmgr(%s)", h.cfg.dir) }

// secretKeyFile is the key file's name in the data directory (internal/secretkey) when Options.SecretKey is "".
const secretKeyFile = "secret.key"

// secretKeyPath is the key file the manager seals its secrets with.
func (h *Manager) secretKeyPath() string {
	if h.opts.SecretKey != "" {
		return h.opts.SecretKey
	}
	return filepath.Join(h.cfg.dir, secretKeyFile)
}

// RecordingCapture returns the server-internal meeting capture port when recording is enabled; nil otherwise.
func (h *Manager) RecordingCapture() any {
	if h == nil || h.opts.RecordingCapture == nil {
		return nil
	}
	return h.opts.RecordingCapture()
}

// modules gives provider seams the effective switch of this manager.
func (h *Manager) modules() moduleswitch.Set {
	if h != nil {
		if modules := h.moduleSwitch.Load(); modules != nil {
			return *modules
		}
	}
	return moduleswitch.Set{}
}

// notifySendFact dispatches a settled send fact via the configured non-blocking observer.
func (h *Manager) notifySendFact(row connectorwire.SentAsUser, settledSeq int64) {
	if h == nil || h.opts.OnSendFact == nil {
		return
	}
	h.opts.OnSendFact(row, settledSeq)
}

// SyncModules applies the Assistant's published module choices, in the order of its settings writes.
func (h *Manager) SyncModules(modules moduleswitch.Set) {
	h.moduleUpdates.Lock()
	defer h.moduleUpdates.Unlock()
	h.moduleSwitch.Store(&modules)
	if h.startedNow() {
		mailChanged := h.syncMailConnector()
		if (h.syncGitHubConnector() || mailChanged) && h.opts.MCPToolsChanged != nil {
			h.opts.MCPToolsChanged()
		}
		h.notifyAssistantToolsNow() // the claimed module's tools come and go with its switch
	}
}
