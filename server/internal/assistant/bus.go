package assistant

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/dbpools"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/managerhost"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/navprefs/navprefshttp"
	"github.com/nwverse/persona/server/internal/assistant/northstar"
	"github.com/nwverse/persona/server/internal/assistant/ownconfig"
	"github.com/nwverse/persona/server/internal/assistant/reconcile"
	"github.com/nwverse/persona/server/internal/assistant/reqbody"
	"github.com/nwverse/persona/server/internal/assistant/sessionspatch"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/spacework"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/todo/projecttodo"
	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementshttp"
	"github.com/nwverse/persona/server/internal/assistant/urgentcall"
	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/memtrim"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

var (
	decodeBody      = reqbody.Decode
	decodeLargeBody = reqbody.DecodeLarge
	writeBodyErr    = reqbody.WriteErr
)

// The assistant on the hub's bus (docs/protocol/protocol.md "Bus"): BusHub is Hub over a bus.Client connection, and serves
// the hub's calls and events with a Service. The connection stays up while Run runs: it dials with the assistant's
// token, says manager.hello, keeps the answer (manager.updated replaces it), reports the whole snapshot, and dials
// again when it drops.

// BusOptions are where the hub is and how to reach it.
type BusOptions struct {
	// ID is the manager it connects as, the one its token is for (manager.hello); "" is the assistant the hub starts.
	ID         string
	Hub        string // the hub's base URL (http(s)://host:port)
	Token      string // the assistant's bus token (jb_…)
	HTTPClient *http.Client
	OnHubPins  func(fp, fpNext string)
	Version    string // this build's, for the hub's roster
	Deploy     string // how it was started: "child" (the hub's), DeployService, "external", "docker"
	// MachineUID is the host's local machine UID (~/.persona/machine-uid) for manager.hello; when empty and
	// HostDataDir is set, manager.hello reads <HostDataDir>/machine-uid without creating it.
	MachineUID  string
	HostDataDir string
	Backoff     time.Duration // before dialing again, doubling to a minute (zero: the protocol's 1 s; tests shorten it)
	Logf        func(format string, args ...any)
	// Devices is the manager's own connections to the computers (devices.go); nil: the hub has them (tests).
	Devices Devices
	// Extensions is the manager's extensions, connectors and bots (extensions.go); nil: none here (tests).
	Extensions Extensions
	// StopWhenRevoked: Run returns bus.ErrRevoked once the hub refuses the token (bus.Client.StopWhenRevoked);
	// StopWhenRejected: any refusal counts (bus.Client.StopWhenRejected).
	StopWhenRevoked, StopWhenRejected bool
	// StopForRestart cancels a supervised manager's run. Nil means there is no safe remote restart.
	StopForRestart func()
	// Outbox keeps the pushes and the apps' live updates made while the hub is away, for when it is back
	// (outbox.go); nil: they are lost then (tests).
	Outbox OutboxStore
	// ConfigFile is the manager's manager.json: its sections go over the hub's hello (ownconfig); "": the
	// hello as it is (tests).
	ConfigFile       string
	OnWake           func(context.Context) error
	SideEffectGate   *rpc.SideEffectGate
	HandoverGen      int64
	OnProbationReady func(context.Context) error
	OnStageBReady    func()
	OnFirstHello     func(context.Context)
}

// BusHub is Hub over the bus.
type BusHub struct {
	client *bus.Client
	opts   BusOptions

	mu             sync.Mutex
	hello          Hello
	own            ownconfig.Config // startup-only settings
	deviceConfigMu sync.Mutex       // serialize devices.config with retiring its transport
	devicePinConn  uint64           // conn that already applied devices.config hub pins; guarded by deviceConfigMu
	sourceMu       sync.Mutex       // orders connection changes, file merges and delivery to consumers
	files          settings.SourceFiles
	inputs         settings.DomainInputs
	svc            *Service
	ctx            context.Context // Serve's
	// httpH serves the hub's http.request for httpOf (httpHandler), under mu.
	httpH  http.Handler
	httpOf *Service

	// helloed is closed once the first hello's answer is kept (setHello): the hub's calls and events can come in on
	// their own goroutines before that answer is, and what they need of it (the hub's kb settings, its machines)
	// would be missing — they wait for it (waitHello).
	helloed   chan struct{}
	helloOnce sync.Once
	// keptConn is the connection (conns as OnConnecting counted it) whose hello's answer was kept last, and keptNext is
	// closed when a later one's is (waitHelloAfter); both guarded by mu.
	keptConn uint64
	keptNext chan struct{}
	// lossWaited, when not 0, is one more than the connection after which no hello was kept within helloWait of
	// events lost on it: the line does not wait for it again (eventsLost). takeEvents' own.
	lossWaited uint64

	events  *eventQueue // the hub's events, taken in the order they came (bus_events.go)
	lists   sessionspatch.Publisher
	conns   atomic.Uint64 // the connections whose hello was answered: the current one's number (busEvent.conn)
	pending atomic.Int64  // events received and not yet taken
	// taking, when set, sees each event as it is taken out of the line, before it is handled (tests).
	taking func(busEvent)
	// answering: the hub's requests being answered now (a tool call, an app's call): idle (idle.go) waits for them.
	answering atomic.Int64

	status        *bus.ManagerStatusReporter
	statusChanged chan struct{}

	// deltas are the text a followed conversation writes (session.delta), the latest one per conversation: one waits
	// in events for each at most, so they never crowd out the others (bus_events.go).
	deltaMu sync.Mutex
	deltas  map[string]json.RawMessage

	out      *outbox // nil: none (outbox.go)
	dr       reconcile.DRGate
	reported *report // the current connection's report of the manager's state (outbox.go); guarded by mu
	// speakerTurnsImport is kb.speaker_turns_import read once at manager start (ownconfig); never updated by setHello.
	speakerTurnsImport bool
	stageB             *dbpools.StageBGate
	handover           atomic.Pointer[dbpools.HandoverController]
}

var _ urgentcall.CallRinger = (*BusHub)(nil) // Ringer's type assertion fails silently (nothing rings): checked here

// CallRing is call.ring: the hub rings the owner's phones once.
func (b *BusHub) CallRing(ctx context.Context, c assistantwire.CallRing) (assistantwire.CallRingResult, error) {
	res, err := buswire.Call(ctx, b.client, assistantwire.CallRingMethod, assistantwire.CallRingRequest{Call: c})
	return res, busError(err)
}

type busEvent struct {
	end    *endObservation
	name   string
	params json.RawMessage
	conn   uint64 // the connection it came on (BusHub.conns as it was read)
	key    string // of one of which only the newest matters and that came while the line was long (eventKey); else ""
	lost   int    // not an event of the hub's: the note of this many that the full line did not keep (eventsLost)
}

// hubConnKey holds, in a ctx, the connection to the hub an event came on (busEvent.conn).
type hubConnKey struct{}

// ctx is ctx for handling ev: it says which connection ev came on (hubConnOf).
func (ev busEvent) ctx(ctx context.Context) context.Context {
	return context.WithValue(ctx, hubConnKey{}, ev.conn)
}

// hubConnOf is the connection to the hub the event ctx handles came on: 0 for one that did not come over the bus.
func hubConnOf(ctx context.Context) uint64 {
	conn, _ := ctx.Value(hubConnKey{}).(uint64)
	return conn
}

var _ Hub = (*BusHub)(nil)

// NewBusHub is the hub as the assistant reaches it over the bus; Run connects it.
func NewBusHub(o BusOptions) *BusHub {
	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}
	b := &BusHub{opts: o, events: newEventQueue(), helloed: make(chan struct{}), out: newOutbox(o.Outbox), statusChanged: make(chan struct{}, 1), stageB: dbpools.NewStageBGate(o.OnProbationReady != nil)}
	if own, err := ownconfig.Read(o.ConfigFile, maxSupervisionBatchMinutes); err == nil { // it read as the manager started (moveConfig)
		b.own = own
	}
	b.files = settings.NewSourceFiles(b.own)
	b.speakerTurnsImport = b.own.KB != nil && b.own.KB.SpeakerTurnsImport
	reviewEnabled := b.own.ProjectReview.Enabled
	reviewAppInputs := reviewEnabled && b.own.ProjectReview.AppInputs
	host, _ := os.Hostname()
	id := cmp.Or(o.ID, assistantwire.AssistantID)
	b.client = &bus.Client{
		// The manager's extensions stop waiting for a card when their caller does (extmgr's interactions.wait). A switch
		// to Persona Link that gave up on the hub's begin (its time ran out) has the hub give it up too, so it changes
		// nothing the manager no longer waits for (internal/devices link_switch.go).
		// Retirement requests also end with their caller, so renewed activity can cancel the guarded stop.
		Cancels: map[string]bool{
			assistantwire.MethodApp:          true,
			assistantwire.MethodDeviceRetire: true,
			devicewire.MethodLinkSwitchBegin: true,
			devicewire.MethodSSHProbe:        true,
		},
		Hub: o.Hub, Token: o.Token, HTTPClient: o.HTTPClient, Logf: o.Logf, Backoff: o.Backoff,
		StopWhenRevoked: o.StopWhenRevoked, StopWhenRejected: o.StopWhenRejected, StopWhenSuperseded: true,
		// The hub's own manager (its child, or the built-in one's service dialing the hub's local address) is on the
		// hub's machine: compressing its messages saves no network, and costs both ends the compressor's state.
		Uncompressed: o.Deploy == "child" || o.Deploy == DeployService && id == assistantwire.AssistantID && bus.IsLoopbackHub(o.Hub),
		HelloMethod:  assistantwire.MethodHello, ManagerLanes: true, QueryNodeTraces: bus.NodeTraceQuerierFrom(func() any { return b.opts.Devices }),
		HelloParams: func() any {
			status := b.status.Hello()
			params := map[string]any{"id": id, "host": host, "os": runtime.GOOS, "arch": runtime.GOARCH,
				"deploy": o.Deploy, "version": o.Version, "capabilities": status.Capabilities, "project_review_app_inputs": reviewAppInputs}
			if uid := b.machineUID(); uid != "" {
				params["machine_uid"] = uid
			}
			if status.PendingRestart {
				params["pending_restart"] = true
			}
			if len(status.ModuleFeatures) > 0 {
				params["features"] = status.ModuleFeatures
			}
			if svc := b.service(); svc != nil {
				if lease := svc.boundWriterLease(); lease != nil && lease.Epoch > 0 {
					params["writer_epoch"] = lease.Epoch
					if lease.Probation && assistantwire.HotHandoverEnabled() {
						params["probation"] = true
						if o.HandoverGen > 0 {
							params["handover"] = o.HandoverGen
						}
					}
				}
			}
			return params
		},
		OnConnecting: func() (rpc.EventHandler, bus.HelloHandler) {
			b.sourceMu.Lock()
			b.deviceConfigMu.Lock()
			conn := b.conns.Add(1)
			b.deviceConfigMu.Unlock()
			b.sourceMu.Unlock()
			if svc := b.service(); svc != nil {
				svc.phoneKept.Reconnected() // the phones may have changed while the hub was away (#40169)
				svc.invalidateDevicesList()
			}
			return func(event string, params json.RawMessage) {
				// Credential revocation goes to both managers and can write to their stores.
				if event == bus.EventCredentialRevoked {
					b.queueEventFrom(conn, event, params)
					return
				}
				if event == devicewire.EventConfig {
					b.deviceConfigMu.Lock()
					defer b.deviceConfigMu.Unlock()
					if conn != b.conns.Load() {
						return
					}
					if b.applyHubPins(params, false) {
						b.devicePinConn = conn
					}
				}
				if o.Devices != nil && o.Devices.Event(event, params) {
					if event == devicewire.EventConfig {
						if svc := b.service(); svc != nil {
							svc.invalidateDevicesList()
							svc.ownershipMayHaveChanged()
						}
					}
					return // the computers' (devices.go), in the order they came
				}
				if ext := b.opts.Extensions; ext != nil && ext.Event(event, params) {
					return // the extensions' (extensions.go)
				}
				b.queueEventFrom(conn, event, params)
			}, func(raw json.RawMessage) error { return b.onHello(conn, raw) }
		},
		// A node's tool call that its caller stopped waiting for ends at the hub too (fleet_tools.go).
		OnRequest: func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			return managerhost.AnswerRestart(ctx, method, params, b.answer, b.opts.StopForRestart)
		},
		OnWake: o.OnWake,
	}
	capabilities := []string{assistantwire.CapabilityConfigOwn, assistantwire.CapabilitySettingsCopy, assistantwire.CapabilityAgentSessionArchives,
		assistantwire.CapabilityAgentSessionArchiveClose, assistantwire.CapabilityAgentSessionIdleArchive, assistantwire.CapabilityAgentSessionVisibility, assistantwire.CapabilityAgentNaming, assistantwire.CapabilityAgentAutoname, assistantwire.CapabilityMachinesOwn,
		assistantwire.CapabilityMeetingAttendance, assistantwire.CapabilityMeetingConversation, assistantwire.CapabilityMeetingPhotos, assistantwire.CapabilityMeetingLiveView,
		assistantwire.CapabilityMeetingHighlights, assistantwire.CapabilityMeetingNotes, assistantwire.CapabilityMeetingEcho, assistantwire.CapabilityMeetingTranscription, assistantwire.CapabilityMeetingSpeakers,
		assistantwire.CapabilityExecutionPools, assistantwire.CapabilityEntityLinks, assistantwire.CapabilityExecutionPoolReserve, assistantwire.CapabilityAgentStartPlan,
		assistantwire.CapabilityTaskInput, assistantwire.CapabilityRecordingDay, assistantwire.CapabilityAssistantSearch, assistantwire.CapabilityHealthIntake, assistantwire.CapabilityHealthItems, assistantwire.CapabilityHealthStrength, assistantwire.CapabilityHealthTell, assistantwire.CapabilityPhoneHealth, assistantwire.CapabilityAssistantSegments, assistantwire.CapabilityAssistantNewSegment, assistantwire.CapabilityAssistantDirectionClear, assistantwire.CapabilityAssistantTimelineV1, assistantwire.CapabilityDirectionSessions, assistantwire.CapabilityExternalQuietMessages, assistantwire.CapabilityHTTPBodyStream, assistantwire.CapabilityAssistantStartServiceTier, assistantwire.CapabilityAssistantStartOpID,
		assistantwire.CapabilityMCPWait, assistantwire.CapabilitySessionsSideFold, assistantwire.CapabilitySessionsSpaceOrder, assistantwire.CapabilityCountsView, assistantwire.CapabilityRemoteImages, assistantwire.CapabilityTodoView,
		assistantwire.CapabilityTodoRevision, assistantwire.CapabilityTodoPlaces, assistantwire.CapabilityTodoAsks, assistantwire.CapabilityTodoTimeline, assistantwire.CapabilityTodoImages, devicewire.SharingCapability, devicewire.DevelopmentPackagesCapability, devicewire.PublishedPackagesCapability,
		assistantwire.CapabilityExtensionInfoAccessScoped, assistantwire.CapabilityQuickActions, assistantwire.CapabilityConversationTopics, assistantwire.CapabilityConversationOrganize, assistantwire.CapabilityManagerRestart, devicewire.SSHProbeCapability, assistantwire.CapabilityBusLanes, devicewire.ContentSearchCapability, assistantwire.CapabilityDaemonAlertWake}
	capabilities = append(append(capabilities, taskCapabilities()...), handoffCapabilities()...)
	capabilities = append(capabilities, assistantwire.CapabilityTodoDecisionLater, assistantwire.CapabilityTaskDecisionLater, assistantwire.CapabilityPlanPermissionPreview)
	if reviewEnabled {
		capabilities = append(capabilities, assistantwire.CapabilityProjectReview)
	}
	capabilities = append(capabilities, assistantwire.CapabilityIntegrationsProjection, assistantwire.CapabilityCatalogV1, assistantwire.CapabilityFeedTail,
		assistantwire.CapabilityNavigationTabs, assistantwire.CapabilityTodoListNotes,
		assistantwire.CapabilityTodoRelatedConversation, assistantwire.CapabilityModelRoles, assistantwire.CapabilityModelOverrideWrites,
		assistantwire.CapabilityModelSwitchAll, devicewire.CapabilityTerminalOutput, assistantwire.CapabilityFeatureChannels, assistantwire.CapabilityChannelProxyPreserve, assistantwire.CapabilityAgentForks, assistantwire.CapabilityAssistantAsideImages, assistantwire.CapabilityDecisionReplyImages)
	b.status = bus.NewManagerStatusReporter(b.client, func() ([]string, []string) {
		svc := b.service()
		caps := withRecording(withPools(slices.Clone(capabilities), svc), svc)
		if svc == nil {
			return views.WithPages(spacework.FilterHealthCapabilities(caps, false, false), id, nil), nil
		}
		modules := svc.moduleFeatures() // one reading of Health's ownership: its capabilities follow the flag in it
		caps = spacework.FilterHealthCapabilities(caps, slices.Contains(modules, "module."+healthhost.ModuleID), svc.moduleRuntime.Current().Switch().On(healthhost.ModuleID))
		if svc.fleetOn() {
			caps = append(caps, assistantwire.CapabilitySessionHandoff, assistantwire.CapabilityAgentStartResults)
		}
		caps = navprefshttp.WithSidebarVisibility(caps, svc.store())
		caps = uiplacementshttp.WithCapabilities(caps, svc.uiPlacementsStore(), uiPlacementsReleased())
		return views.WithPages(caps, id, svc.viewsComp()), modules
	})
	return b
}

func (b *BusHub) SetHandoverController(c *dbpools.HandoverController) { b.handover.Store(c) }
func (b *BusHub) CloseConn() {
	if p := b.client.Peer(); p != nil {
		p.Close(errors.New("handover confirmed: reconnect active"))
	}
}

// Run keeps the connection to the hub up and serves it with svc, and runs svc's own work (its schedule) from when it
// first connected (it needs the hub's hello: where it runs, the user's time zone), until ctx ends.
func (b *BusHub) Run(ctx context.Context, svc *Service) error {
	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	if b.stageB == nil {
		go svc.sourceSyncLoop(runCtx)
	}
	// The manager stops when runCtx ends: its supervision of tasks stops for good first (stopTasks, as on Close), then
	// svc's work ends and drains, so none outlasting the drain writes. Service.Run's own end stops none: tests run a
	// service again.
	svcCtx, endSvc := context.WithCancel(context.WithoutCancel(runCtx))
	defer context.AfterFunc(runCtx, func() { stopTasks(svc); endSvc() })()
	runDone := make(chan struct{})
	var ranService atomic.Bool
	var probErr atomic.Pointer[error]
	go func() {
		defer close(runDone)
		if b.client.Wait(runCtx) == nil {
			if b.opts.OnProbationReady != nil {
				if perr := b.opts.OnProbationReady(runCtx); perr != nil {
					b.opts.Logf("handover probation confirm failed: %v", perr)
					probErr.Store(&perr)
					cancelRun()
					return
				}
				mctx, mcancel := context.WithTimeout(runCtx, bus.HelloTimeout)
				if merr := svc.models().MigrateTriageInheritance(mctx); merr != nil {
					b.opts.Logf("migrate inbox triage model inheritance after confirm: %v", merr)
				}
				mcancel()
				b.stageB.MarkReady(b.opts.OnStageBReady)
				go svc.sourceSyncLoop(runCtx)
			}
			if b.opts.OnFirstHello != nil {
				b.opts.OnFirstHello(runCtx)
			}
			ranService.Store(true)
			svc.Run(svcCtx)
		}
	}()
	err := b.Serve(runCtx, svc)
	cancelRun()
	<-runDone
	if !ranService.Load() {
		stopTasks(svc)
		shutdown(svc, svc.shutdownDrainBudget())
	}
	if perr := probErr.Load(); perr != nil {
		return *perr
	}
	return err
}

// Serve is Run without svc's own work: the connection alone. When it ends, svc's modules stop (kernel/seam: the
// knowledge base lets its data directory go for good).
func (b *BusHub) Serve(ctx context.Context, svc *Service) error {
	if svc.devs != nil {
		b.opts.Devices = svc.devs
	}
	if b.speakerTurnsImport {
		svc.speakerTurnsImport.Store(true)
	}
	if config := b.own.ProjectReview; config.Enabled {
		store, ok := b.opts.Outbox.(*db.DB)
		if !ok {
			return errors.New("project_review requires the manager's Postgres store")
		}
		svc.projectReview = &projectReview{projectReviewConfig: config, db: store, wake: make(chan struct{}, 1)}
	}
	b.mu.Lock()
	b.svc, b.ctx = svc, ctx
	b.mu.Unlock()
	defer svc.kernel.Stopped()
	defer svc.larkWait(2 * time.Second) // the Feishu agent messages' workers end with the connection's last calls
	go b.takeEvents(ctx)
	go b.reportManagerStatus(ctx)
	go func() {
		if b.stageB.Wait(ctx) {
			b.runOutbox(ctx)
		}
	}()
	return b.client.Run(ctx)
}

// Connected: the connection to the hub is up now (the knowledge base closes while it is not, kb.go).
func (b *BusHub) Connected() bool { return b.client.Peer() != nil }

// WaitConnected blocks until the hub bus handshake completes or ctx ends.
func (b *BusHub) WaitConnected(ctx context.Context) error { return b.client.Wait(ctx) }

// SendManagerHandover sends a manager.handover control RPC (begin/confirmed/aborted) to the hub.
func (b *BusHub) SendManagerHandover(ctx context.Context, msg assistantwire.ManagerHandover) error {
	return dbpools.SendManagerHandover(ctx, b.client.Call, msg)
}

// machineUID returns the host's local machine UID for manager.hello ("" when unavailable).
func (b *BusHub) machineUID() string {
	if uid := strings.TrimSpace(b.opts.MachineUID); uid != "" {
		return uid
	}
	if b.opts.HostDataDir != "" {
		return identity.ReadMachineUID(b.opts.HostDataDir)
	}
	return ""
}

// PublishManagerStatus schedules a report without making the settings writer wait for the bus.
func (b *BusHub) PublishManagerStatus() {
	select {
	case b.statusChanged <- struct{}{}:
	default:
	}
}

func (b *BusHub) reportManagerStatus(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-b.statusChanged:
			b.status.Publish()
		}
	}
}

// SetPendingRestart reports that a replaced program binary is waiting for an idle restart.
func (b *BusHub) SetPendingRestart(pending bool) { b.status.SetPendingRestart(pending) }

// CredentialRevoked checks the hub's credential status for a kept message's sender.
func (b *BusHub) CredentialRevoked(ctx context.Context, id string) (bool, error) {
	return bus.CredentialRevoked(ctx, b.client.Call, id)
}

func (b *BusHub) BindShareTurn(ctx context.Context, p assistantwire.ShareBindTurnParams) (assistantwire.ShareBindTurnResult, error) {
	return buswire.Call(ctx, b.client, assistantwire.ShareBindTurnMethod, p)
}

func (b *BusHub) IssueSharePlanGrants(ctx context.Context, p assistantwire.ShareIssuePlanGrantsParams) (assistantwire.ShareIssuePlanGrantsResult, error) {
	return buswire.Call(ctx, b.client, assistantwire.ShareIssuePlanGrantsMethod, p)
}

func (b *BusHub) applyHubPins(raw json.RawMessage, fromHello bool) bool {
	if b.opts.OnHubPins == nil {
		return false
	}
	fp, fpNext, ok := managerhost.DecodeDevicesPins(raw, fromHello)
	if !ok {
		return false
	}
	b.opts.OnHubPins(fp, fpNext)
	return true
}

// onHello keeps the hub's answer to manager.hello and restores the full snapshot on each connection.
func (b *BusHub) onHello(conn uint64, res json.RawMessage) error {
	b.sourceMu.Lock()
	defer b.sourceMu.Unlock()
	if conn != b.conns.Load() {
		return nil
	}
	var reply struct {
		Hello
		assistantwire.ManagerStatusHello
	}
	if err := json.Unmarshal(res, &reply); err != nil {
		return err
	}
	b.deviceConfigMu.Lock()
	if conn == b.conns.Load() && b.devicePinConn != conn {
		b.applyHubPins(res, true)
	}
	b.deviceConfigMu.Unlock()
	h := reply.Hello
	b.mu.Lock()
	svc, ctx := b.svc, b.ctx
	b.mu.Unlock()
	h, changes := b.mergeHello(ctx, svc, h, true)
	probation := b.stageB.InProbation()
	if svc != nil && !probation {
		// Migrate against the merged config before the first request or background loop can use it.
		migrationCtx, cancel := context.WithTimeout(ctx, bus.HelloTimeout)
		err := svc.models().MigrateTriageInheritance(migrationCtx)
		cancel()
		if err != nil {
			return fmt.Errorf("migrate inbox triage model inheritance: %w", err)
		}
	}
	b.markHelloed()
	if svc != nil {
		svc.ownershipMayHaveChanged() // a reconnect's hello carries the machines; the hub sends no devices.config for them
	}
	if svc != nil && h.Mutes != nil {
		svc.setMutes(*h.Mutes) // the hub's, before anything is pushed (fleet_mutes.go)
	}
	if svc != nil && h.Pins != nil {
		svc.setPins(*h.Pins) // the hub's, for Agents Highlights ranking and the space order, before any list is told (fleet_pins.go)
	}
	if svc != nil && h.DeletedSessions != nil {
		svc.setHubDeleted(*h.DeletedSessions) // the hub's sessions.deleted notes, before manager-side visibility reads (fleet_deleted.go, #21216)
	}
	b.helloKept(conn)
	if probation {
		if ctx != nil {
			resCopy := bytes.Clone(res)
			go func() {
				if b.stageB.Wait(ctx) && conn == b.conns.Load() {
					_ = b.afterHelloStageB(ctx, conn, svc, h, resCopy, changes, reply.LiveManagerStatus)
				}
			}()
		}
		return nil
	}
	return b.afterHelloStageB(ctx, conn, svc, h, res, changes, reply.LiveManagerStatus)
}

func (b *BusHub) afterHelloStageB(ctx context.Context, conn uint64, svc *Service, h Hello, res json.RawMessage, changes settings.SourceChanges, liveStatus bool) error {
	reported := b.newReport()
	if e := b.opts.Extensions; e != nil && ctx != nil {
		mine, err := json.Marshal(h) // with manager.json's sections over the hub's
		if err != nil {
			return err
		}
		e.Hello(mine)
		reported.Add(1)
		go func() {
			defer reported.Done()
			if b.client.Wait(ctx) == nil {
				e.BusUp()
			}
		}()
	}
	if d := b.opts.Devices; d != nil && ctx != nil {
		d.Hello(res)
		if svc != nil {
			svc.forgetPendingRead() // the hand-over is in: read again for the connections BusUp sets up (machine_trust.go)
		}
		reported.Add(1)
		go func() { // once the connection counts as up (after this returns)
			defer reported.Done()
			if b.client.Wait(ctx) == nil {
				d.BusUp()
				if svc != nil {
					svc.models().RefreshLaunchersAfterReconnect(ctx)
					svc.fleetUpReset(ctx, !h.SessionsPatch) // the interactions, the lists and the fleet (fleet_events.go)
				}
			}
		}()
	}
	reported.seal()
	b.status.AfterHello(ctx, liveStatus)
	if svc != nil {
		svc.pubMu.sender.Reset()
		svc.workReconnected() // turns that ended while it was away are looked for at the next tick (agents_work.go)
		go func() {
			if b.client.Wait(ctx) == nil && conn == b.conns.Load() {
				applySourceChanges(ctx, svc, changes)
				svc.Resync(context.WithoutCancel(ctx))
				svc.replayPendingDecisionAnswers(context.WithoutCancel(ctx), 24*time.Hour) // and the answers settled while the hub was away (#25289)
			}
		}()
		go func() {
			if b.client.Wait(ctx) == nil {
				svc.kernel.Connected(context.WithoutCancel(ctx))
			}
		}()
		go svc.channelsReconnected(context.WithoutCancel(ctx))
		go svc.kernel.Helloed(context.WithoutCancel(ctx))
		if h.SessionsPatch || h.ArchivedPatch {
			svc.fleet.sentMu.Lock()
			svc.fleet.sent.Reset()
			svc.fleet.sentMu.Unlock()
		}
	}
	return nil
}

// Wait returns once the connection is up, its handshake went through, and any Stage-A probation confirmed.
func (b *BusHub) Wait(ctx context.Context) error {
	if err := b.client.Wait(ctx); err != nil {
		return err
	}
	if !b.stageB.Wait(ctx) {
		return ctx.Err()
	}
	return nil
}

// Client is the bus connection (for the devices: their calls and events to the hub).
func (b *BusHub) Client() *bus.Client { return b.client }

func (b *BusHub) markHelloed() { b.helloOnce.Do(func() { close(b.helloed) }) }

func applySourceChanges(ctx context.Context, s *Service, changes settings.SourceChanges) {
	if changes.SetupRelays() {
		s.resumeSetupRelays(ctx, "", "")
	}
	if changes.SupervisionPin() {
		s.rescheduleSupervision()
	}
	if changes.View() {
		broadcastSettingsChanged(ctx, s)
	}
}

func (b *BusHub) initDRQuarantine(ctx context.Context) {
	b.dr.LoadLocal(ctx, b.opts.Outbox, b.opts.Logf)
}

func (b *BusHub) drQuarantined() bool { return b != nil && b.dr.Active() }

// sourceMu orders the merge and its consumers: old inputs are read before the new file even for an identical hello.
func (b *BusHub) mergeHello(ctx context.Context, s *Service, h Hello, reconnect bool) (Hello, settings.SourceChanges) {
	if b.dr.SyncFromHub(ctx, b.opts.Outbox, h.Assistant.DRQuarantine, b.opts.Logf) && !b.dr.Active() && b.out != nil {
		b.wakeOutbox()
	}
	if b.dr.Active() {
		h.Assistant.Standby = true
		h.Assistant.DRQuarantine = true
	}
	oldInputs := b.inputs
	h, newInputs := b.files.Merge(h, b.opts.ConfigFile, maxSupervisionBatchMinutes, b.opts.Logf)
	keep := func() {
		b.mu.Lock()
		b.hello, b.inputs = h, newInputs
		b.mu.Unlock()
	}
	var changes settings.SourceChanges
	if s == nil {
		keep()
		return h, changes
	}
	s.phoneKept.SetEventDriven(h.CacheInvalidationEvents)
	s.devicesList.SetEventDriven(h.CacheInvalidationEvents)
	if reconnect && b.keptConn == 0 {
		s.prefs.profile.Invalidate(nil)
	} else {
		changes = s.prefs.profile.RefreshSources(ctx, oldInputs, newInputs, s.store, withProfileDigest, s.logf, func(record storedSettings) settings.SavedDefaults {
			v := record.Value()
			return settings.Saved(v.MachineID, v.Launcher, v.Notes, v.OutboundVoice).
				WithMain(v.Main, v.MainMachineID, v.Zone.Name()).WithPreferences(v.MemoryDreaming, v.SupervisionBatchMinutes)
		})
	}
	s.refreshToolVisibility(ctx, reconnect, changes.MCP(), keep)
	if reconnect || changes.Inventory() {
		s.invalidateDevicesList()
	}
	if reconnect || changes.Context() {
		s.resetLiveSnapshot()
	}
	for _, machine := range changes.Launchers() {
		s.models().InvalidateLauncherListCache(machine.String())
	}
	s.memoryDreams().Background().Wake() // standby release and the hub's dreaming default are read from the kept hello
	return h, changes
}

// helloWait bounds how long a call or event of the hub's waits for the first hello's answer to be kept.
var helloWait = 10 * time.Second

// waitHello returns once the first hello's answer is kept (at once after that), or after helloWait or ctx.
func (b *BusHub) waitHello(ctx context.Context) {
	select {
	case <-b.helloed:
		return
	default:
	}
	t := time.NewTimer(helloWait)
	defer t.Stop()
	select {
	case <-b.helloed:
	case <-t.C:
	case <-ctx.Done():
	}
}

// helloKept says connection conn's hello answer is kept: what waited for one later than another's goes on.
func (b *BusHub) helloKept(conn uint64) {
	b.mu.Lock()
	b.keptConn = conn
	next := b.keptNext
	b.keptNext = nil
	b.mu.Unlock()
	if next != nil {
		close(next)
	}
}

// waitHelloAfter returns true once the hello's answer of a connection made after conn is kept (at once when one
// is), false after helloWait or ctx.
func (b *BusHub) waitHelloAfter(ctx context.Context, conn uint64) bool {
	var t *time.Timer
	for {
		b.mu.Lock()
		if b.keptConn > conn {
			b.mu.Unlock()
			return true
		}
		if b.keptNext == nil {
			b.keptNext = make(chan struct{})
		}
		next := b.keptNext
		b.mu.Unlock()
		if t == nil {
			t = time.NewTimer(helloWait)
			defer t.Stop()
		}
		select {
		case <-next:
		case <-t.C:
			return false
		case <-ctx.Done():
			return false
		}
	}
}

// ---- what the assistant asks of the hub ----

func (b *BusHub) Hello(context.Context) (Hello, error) { return b.helloNow(), nil }

// helloNow is the hello's answer as last kept, with fail-closed local DR quarantine overlaid.
func (b *BusHub) helloNow() Hello {
	b.mu.Lock()
	h := b.hello
	b.mu.Unlock()
	if b.dr.Active() {
		h.Assistant.Standby = true
		h.Assistant.DRQuarantine = true
	}
	return h
}

func (b *BusHub) DefersNodeParams() bool {
	return b != nil && (b.opts.Devices == nil || devicewire.DefersNodeParams(b.opts.Devices, nil))
}

func (b *BusHub) DeviceCall(ctx context.Context, p DeviceCall) (json.RawMessage, error) {
	if out, ok, err := b.localDeviceCall(ctx, p); ok { // the manager's own machines (devices.go)
		return out, err
	}
	if !devicewire.IsReadCallMethod(p.Method) {
		release, err := b.opts.SideEffectGate.Acquire(ctx, "bus.device:"+p.Method)
		if err != nil {
			return nil, beforeNodeWrite(devicewire.SessionPolicyMethod(p.Method), err)
		}
		defer release()
	}
	method := assistantwire.DeviceMethod
	if nodeproto.SupportsRetireCancel(p.Method) {
		method = assistantwire.DeviceRetireMethod
	}
	var err error
	if p.Params, err = devicewire.ResolveNodeParams(ctx, p.Method, p.Params); err != nil {
		return nil, beforeNodeWrite(devicewire.SessionPolicyMethod(p.Method), err)
	}
	out, err := buswire.Call(ctx, b.client, method, p)
	var re *rpc.Error
	if method == assistantwire.DeviceRetireMethod && nodeproto.FallsBackToLegacyCall(p.Method) &&
		errors.As(err, &re) && re.Code == bus.CodeInvalidParams && strings.Contains(re.Message, "device.retire requires") {
		out, err = buswire.Call(ctx, b.client, assistantwire.DeviceMethod, p)
	}
	return managerhost.FinishDeviceCall(p.Method, out, err, busError, tracksNodeWrite)
}

func (b *BusHub) AppCall(ctx context.Context, p AppCall) (json.RawMessage, error) {
	if d, ok := ctx.Deadline(); ok { // the hub stops when the caller stops waiting (a model call it would go on with)
		p.TimeoutMS = max(time.Until(d).Milliseconds(), 1)
	}
	if out, ok, err := b.localAppCall(ctx, p); ok { // extensions (ungated: re-entrant callbacks gate outbound sends)
		return out, err
	}
	release, err := b.opts.SideEffectGate.Acquire(ctx, "bus.app:"+p.Method)
	if err != nil {
		return nil, err
	}
	defer release()
	out, err := buswire.Call(ctx, b.client, assistantwire.AppMethod, p)
	return out, busError(err)
}

func (b *BusHub) NotifyRequest(ctx context.Context, p NotifyRequest) (NotifyResult, error) {
	return b.sendPush(ctx, p)
}

func (b *BusHub) serveCtx() context.Context {
	b.mu.Lock()
	ctx := b.ctx
	b.mu.Unlock()
	if ctx != nil {
		return ctx
	}
	return context.Background()
}

func (b *BusHub) Tell(event string, params any) error {
	return b.lists.Tell(b.client, b.helloNow, b.opts.SideEffectGate, event, params)
}

func (b *BusHub) Broadcast(ctx context.Context, m Broadcast) {
	if err := b.sendBroadcast(ctx, m); err != nil {
		b.opts.Logf("assistant: %s: %v", assistantwire.EventBroadcast, err)
	}
}

func (b *BusHub) Snapshot(ctx context.Context, s Snapshot) (SnapshotResult, error) {
	b.keepFromSnapshot(s) // what the nodes keep listing is the manager's to tell them (devices.go)
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := buswire.Call(ctx, b.client, assistantwire.SnapshotMethod, s)
	return out, busError(err)
}

// codedError is an error that came over the bus with a code: its message as the hub wrote it, its kind as the
// assistant's code checks it (errors.Is).
type codedError struct {
	msg    string
	code   string // the hub's (assistantwire.Code…)
	reason string // the refusal's data reason, if any (devicewire.RefusalOtherManager)
	kind   error
}

func (e *codedError) Error() string     { return e.msg }
func (e *codedError) Unwrap() error     { return e.kind }
func (e *codedError) RelayCode() string { return e.code }

// RefusalCode names a refusal that stays until something changes (conversationhistory.ClassifyReadFailure): a machine
// another manager owns. Any other coded error is "".
func (e *codedError) RefusalCode() string {
	if e.code == assistantwire.CodeNoDevice && e.reason == devicewire.RefusalOtherManager {
		return e.reason
	}
	return ""
}

// busError gives the hub's coded errors back their kind: a machine the hub does not have, one that is offline, a
// node link that dropped, a stale snapshot. Other errors (a node's own coded refusal among
// them) stay *rpc.Error, as they were on the hub.
func busError(err error) error {
	if msg, code, reason, kind, ok := managerhost.ClassifyBusError(err); ok {
		return &codedError{msg: msg, code: code, reason: reason, kind: kind}
	}
	return err
}

// ownershipMayHaveChanged: the hub's machine config, this manager's own machines or a new hello may have moved a machine
// to this manager. The search index then reads again, once, what such a machine refused while another manager had it.
// It runs on its own goroutine: the hello it reads may still be on its way.
func (s *Service) ownershipMayHaveChanged() {
	search := s.search.Load()
	if search == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(s.runCtx(), bus.HelloTimeout)
		defer cancel()
		var hello []string
		var helloRead bool
		search.RetryOwnershipRefusals(func(machine string) bool {
			if s.devs != nil && s.devs.Has(machine) {
				return true
			}
			if !helloRead {
				hello, helloRead = s.hello(ctx).Assistant.Machines, true
			}
			return slices.Contains(hello, machine)
		})
	}()
}

// answer is request with the hub's coded errors given back their code: an answer the assistant could not give because
// of the hub (a machine that is offline, a node link that dropped) reaches the app as the hub's own error would.
func (b *BusHub) answer(ctx context.Context, method string, params json.RawMessage) (any, error) {
	if out, handled, err := dbpools.HandleHandoverControlRPC(b.handover.Load(), ctx, method, params); handled {
		return out, err
	}
	b.answering.Add(1)
	defer b.answering.Add(-1)
	out, err := b.request(ctx, method, params)
	var ce *codedError
	if errors.As(err, &ce) {
		return nil, &rpc.Error{Code: ce.code, Message: ce.msg}
	}
	return out, err
}

// ---- what the hub asks of the assistant ----

func (b *BusHub) service() *Service {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.svc
}

// httpHandler serves the hub's http.request for s: s's routes, with the machines' and the nodes' routes that are the
// manager's in front (devices.go, fleet_routes.go). Built once per service, not per request: the two ServeMuxes and
// their twenty routes were 0.1 ms and 33 KB of every relayed request. Their handlers read everything when they run.
func (b *BusHub) httpHandler(s *Service) http.Handler {
	d := b.opts.Devices
	if d == nil {
		return s
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.httpOf != s || b.httpH == nil {
		b.httpH, b.httpOf = s.fleetHandler(d.Handler(s)), s
	}
	return b.httpH
}

// handleBusRequest binds a handler to its descriptor and uses the bus's existing decoder.
func handleBusRequest[P, R any](ctx context.Context, _ buswire.Method[P, R], decode func(any) error, run func(context.Context, P) (R, error)) (any, error) {
	var p P
	if err := decode(&p); err != nil {
		return nil, err
	}
	return run(ctx, p)
}

func (b *BusHub) request(ctx context.Context, method string, params json.RawMessage) (reply any, requestErr error) {
	b.waitHello(ctx)
	s := b.service()
	decode := func(v any) error {
		if err := json.Unmarshal(params, v); err != nil {
			return &rpc.Error{Code: bus.CodeInvalidParams, Message: method + ": " + err.Error()}
		}
		return nil
	}
	switch method {
	case assistantwire.MethodAppointmentsAvailability, assistantwire.MethodAppointmentsBook,
		assistantwire.MethodAppointmentsCancel, assistantwire.MethodAppointmentsFinish,
		assistantwire.MethodAppointmentsRing, assistantwire.MethodAppointmentsStatus:
		return appointmentHost{s}.request(ctx, method, params)
	case assistantwire.MethodChangelogSummary:
		return handleBusRequest(ctx, assistantwire.ChangelogSummaryMethod, decode, s.summarizeChangelog)
	case assistantwire.MethodSettingsCopyTarget:
		return handleBusRequest(ctx, assistantwire.SettingsCopyTargetMethod, decode, settings.CopyTargetHandler(settingsHost{s, s}))
	case assistantwire.MethodOutboundPrivacy:
		return handleBusRequest(ctx, assistantwire.OutboundPrivacyMethod, decode, func(ctx context.Context, p assistantwire.OutboundPrivacyParams) (assistantwire.OutboundPrivacyResult, error) {
			return assistantwire.OutboundPrivacyResult{Clear: !s.outboundPrivacyNeedsOwner(ctx, p.Text)}, nil
		})
	case assistantwire.MethodRulebookWriterCheck:
		return handleBusRequest(ctx, assistantwire.RulebookWriterCheckMethod, decode, func(ctx context.Context, p assistantwire.RulebookWriterCheckParams) (assistantwire.RulebookWriterCheckResult, error) {
			return assistantwire.RulebookWriterCheckResult{Allowed: s.rulebooks().WriterCheck(ctx, p.Rulebook, p.Conversation)}, nil
		})
	case assistantwire.MethodHTTP:
		return handleBusRequest(ctx, assistantwire.HTTPMethod, decode, func(ctx context.Context, p assistantwire.HTTPRequest) (assistantwire.HTTPResponse, error) {
			defer memtrim.AfterLarge(len(p.Body)) // a large upload's buffers go back to the system after it
			return serveHTTP(ctx, b.httpHandler(s), p, s.lang)
		})
	case assistantwire.MethodHTTPStreamed: // http.request with its body on a relay of its own (bus_body.go)
		return handleBusRequest(ctx, assistantwire.HTTPStreamedMethod, decode, func(ctx context.Context, p assistantwire.HTTPRequest) (assistantwire.HTTPResponse, error) {
			body, err := bus.StreamedBody(ctx, b.opts.Hub, b.opts.Token, b.opts.HTTPClient, p.BodyStream)
			if err != nil {
				return assistantwire.HTTPResponse{}, &rpc.Error{Code: assistantwire.CodeBodyIncomplete, Message: method + ": " + err.Error()}
			}
			p.Body, p.BodyStream, p.AcceptBodyGzip = body, nil, false
			defer memtrim.AfterLarge(len(p.Body))
			return serveHTTP(ctx, b.httpHandler(s), p, s.lang)
		})
	case assistantwire.MethodTools:
		return handleBusRequest(ctx, assistantwire.ToolsMethod, decode, func(ctx context.Context, target assistantwire.SessionRef) (assistantwire.ToolsResult, error) {
			return assistantwire.ToolsResult{Tools: s.ToolsFor(ctx, target.MachineID, target.SessionID)}, nil
		})
	case assistantwire.MethodTool:
		return handleBusRequest(ctx, assistantwire.ToolMethod, decode, func(ctx context.Context, p assistantwire.ToolCall) (proto.ToolResult, error) {
			return s.logicalHistory().Tool(ctx, p), nil
		})
	case assistantwire.MethodContext:
		return handleBusRequest(ctx, assistantwire.ContextMethod, decode, func(ctx context.Context, p assistantwire.ContextParams) (assistantwire.ContextResult, error) {
			return s.Context(db.Send(ctx), p), nil
		})
	case assistantwire.MethodAction:
		return handleBusRequest(ctx, assistantwire.ActionMethod, decode, s.Action)
	case assistantwire.MethodTodoHandoff:
		return handleBusRequest(ctx, assistantwire.TodoHandoffMethod, decode, s.TodoHandoff)
	case assistantwire.MethodTodoLink:
		return handleBusRequest(ctx, assistantwire.TodoLinkMethod, decode, s.TodoLink)
	case assistantwire.MethodStart:
		return handleBusRequest(ctx, assistantwire.StartMethod, decode, func(ctx context.Context, p assistantwire.StartParams) (assistantwire.StartResult, error) {
			sess, err := s.Start(ctx, p)
			return assistantwire.StartResult{Session: sess}, err
		})
	case assistantwire.MethodProjectReviewOwnerInput:
		return handleBusRequest(ctx, assistantwire.ProjectReviewOwnerInputMethod, decode, func(ctx context.Context, p assistantwire.ProjectReviewOwnerInput) (buswire.None, error) {
			return buswire.None{}, s.projectReviewOwnerInput(ctx, p)
		})
	case assistantwire.MethodSendParams:
		var p SendParams
		if err := decode(&p); err != nil {
			return nil, err
		}
		if s.keptMessages().KeepsBehind(db.Send(ctx), p) { // older owner messages to it are kept: this one goes after them (assistant/undelivered)
			return nil, &rpc.Error{Code: assistantwire.CodeUndeliveredAhead, Message: "older messages to this conversation wait to go in"}
		}
		ctx, note := models.WithLauncherNote(db.Send(ctx))
		// The owner's message, which the hub sends and reports: its parameters may move a direction's notes block
		// (direction_notes.go), settled by the hub's notice, or now when they are refused and nothing is sent. A
		// message they were already given for is the hub's retry, which moves nothing: it is tied to its first attempt
		// while that one waits for its notice (OwnerNotes).
		msg, _ := p.Params["client_msg_id"].(string)
		ctx, carry := s.directions().OwnerNotes(ctx, p.SessionID, msg)
		params, err := s.SendParams(ctx, p)
		if err != nil {
			s.directions().OwnerNotesRefused(ctx, carry)
			s.appSendRefused(p.MachineID, p.SessionID, err) // the hub sends nothing: no ConversationSent (northstar/north_star.go)
			return nil, err
		}
		if target, _ := params[ownerApprovalHandledParam].(string); target != "" {
			s.directions().OwnerNotesRefused(ctx, carry) // an approval is not a model turn or a conversation message
			s.forgetUnusedOwnerRelayLater(ctx, p.SessionID, msg)
			return map[string]any{"params": params}, nil
		}
		if _, err := s.withOwnerRelayLater(ctx, p.MachineID, p.SessionID, msg, params, true); err != nil {
			s.directions().OwnerNotesRefused(ctx, carry)
			s.reactions().Settle(ctx, ConversationSent{MachineID: p.MachineID, SessionID: p.SessionID, ClientMsgID: msg, Outcome: assistantwire.ConversationFailed})
			s.appSendRefused(p.MachineID, p.SessionID, err)
			return nil, err
		}
		s.directions().OwnerNotesSent(ctx, carry, msg)
		if *note != "" {
			return map[string]any{"params": params, "launcher_note": *note}, nil
		}
		return map[string]any{"params": params}, nil
	case assistantwire.MethodProjectTodoAuthorize: // whose ptc_ credential a hash is (assistant/todo/projecttodo)
		return handleBusRequest(ctx, assistantwire.ProjectTodoAuthorizeMethod, decode, projecttodo.Authorize(projectTodoHost{s}))
	case assistantwire.MethodKeepUndelivered:
		return handleBusRequest(ctx, assistantwire.KeepUndeliveredMethod, decode, func(ctx context.Context, p assistantwire.KeepUndeliveredParams) (assistantwire.KeepUndeliveredResult, error) {
			kept, err := s.keptMessages().KeepUndelivered(db.Send(ctx), p)
			return assistantwire.KeepUndeliveredResult{Undelivered: &kept}, err
		})
	case assistantwire.MethodRename:
		var p RenameParams
		if err := decode(&p); err != nil {
			return nil, err
		}
		return s.Rename(ctx, p)
	case assistantwire.MethodAgentStartParams, assistantwire.MethodAgentResumeParams, assistantwire.MethodAgentTabName, assistantwire.MethodAgentManualTitle, assistantwire.MethodAgentExternalOrigin, assistantwire.MethodAgentForks:
		return b.agentRequest(ctx, s, method, decode) // agents_bus.go
	case assistantwire.MethodExecutionPoolResolve, assistantwire.MethodExecutionPoolReserve, assistantwire.MethodExecutionPoolRelease:
		return s.handleExecPoolBus(ctx, method, decode)
	// The channels' (channels.go, feishu.go).
	case assistantwire.MethodChannelUnbound:
		var p ChannelUnbound
		if err := decode(&p); err != nil {
			return nil, err
		}
		return map[string]any{}, s.ChannelUnbound(ctx, p)
	case assistantwire.MethodChannelReceive:
		var p ChannelReceive
		if err := decode(&p); err != nil {
			return nil, err
		}
		return map[string]any{}, s.ChannelReceive(ctx, p)
	case assistantwire.MethodChannelPress:
		return s.ChannelPress(ctx, decode)
	case assistantwire.MethodFeishuMessage:
		var p FeishuMessage
		if err := decode(&p); err != nil {
			return nil, err
		}
		return map[string]any{}, s.FeishuMessage(ctx, p)
	case assistantwire.MethodFeishuAction:
		var p FeishuAction
		if err := decode(&p); err != nil {
			return nil, err
		}
		return s.FeishuAction(ctx, p)
	case assistantwire.MethodFeishuHandoff:
		var p assistantwire.FeishuHandoff
		if err := decode(&p); err != nil {
			return nil, err
		}
		return map[string]any{}, s.larkModule().Handoff(ctx, p)
	case assistantwire.MethodLarkxDMGuest, assistantwire.MethodGuardedGuest:
		var p assistantwire.LarkxDMGuestTurn
		if err := decode(&p); err != nil {
			return nil, err
		}
		return map[string]any{}, larkxComponent(s).StartAdmitted(ctx, method, p, s.models().PurposeModel)
	case assistantwire.MethodLarkxWorkspaceRevoked:
		var p assistantwire.LarkxWorkspaceRevoke
		if err := decode(&p); err != nil {
			return nil, err
		}
		return map[string]any{}, larkxComponent(s).RevokeWorkspace(ctx, p)
	case assistantwire.MethodFeishuGuest:
		var p assistantwire.FeishuGuestTurn
		if err := decode(&p); err != nil {
			return nil, err
		}
		return map[string]any{}, s.larkModule().Guest(ctx, p)
	case assistantwire.MethodFeishuView:
		return s.FeishuView(ctx), nil
	case assistantwire.MethodFeishuMenu:
		var p FeishuMenu
		if err := decode(&p); err != nil {
			return nil, err
		}
		return map[string]any{}, s.FeishuMenu(ctx, p)
	case assistantwire.MethodFleetSessionLookup:
		return handleBusRequest(ctx, assistantwire.FleetSessionLookupMethod, decode, s.fleetSessionLookup)
	case assistantwire.MethodFleetAsk:
		return handleBusRequest(ctx, assistantwire.FleetAskMethod, decode, func(ctx context.Context, p assistantwire.FleetAskParams) (proto.Resolution, error) {
			return s.askHub(ctx, p.Interaction)
		})
	case assistantwire.MethodFleetAskPrepared:
		var p struct {
			Interaction proto.Interaction `json:"interaction"`
			Replacement string            `json:"replacement"`
		}
		if err := decode(&p); err != nil {
			return nil, err
		}
		return b.askPreparedHub(ctx, p.Interaction, p.Replacement)
	case assistantwire.MethodAssistantLarkInvalidate:
		return handleBusRequest(ctx, assistantwire.AssistantLarkInvalidateMethod, decode,
			func(ctx context.Context, _ buswire.None) (buswire.None, error) { return s.invalidateAssistantLark(ctx) })
	case assistantwire.MethodHealthDeep:
		return handleBusRequest(ctx, assistantwire.HealthDeepMethod, decode,
			func(ctx context.Context, _ buswire.None) (assistantwire.HealthDeepReport, error) {
				return dbpools.HealthDeepWithDevices(ctx, s.store(), b.opts.Extensions, s.devs, dbpools.ManagerBreakerProbe(ctx, s.modelsComponent.Load(), s.cardBurstTracker(), b.opts.Extensions, s.background.BreakerSnapshots, s.softFailTracker().BreakerSnapshots, s.autonomyEngine().TaintExecPolicyBreakerSnapshots, stopLossCtrl(s).BreakerSnapshots)), nil
			})
	case assistantwire.MethodGitHubAuthStatus:
		return handleBusRequest(ctx, assistantwire.GitHubAuthStatusMethod, decode,
			func(ctx context.Context, _ buswire.None) (assistantwire.GitHubAuthStatus, error) {
				return s.githubAuthStatus(ctx), nil
			})
	}
	if out, ok, err := s.conversationsRequest(ctx, method, params); ok { // extensions' assistant.read (conversations_rpc.go)
		return out, err
	}
	if out, ok, err := s.rulebooks().Request(ctx, method, params); ok { // extensions' managed rulebooks (rulebooks/rulebooks_rpc.go)
		return out, err
	}
	if out, ok, err := s.tonecards().Request(ctx, method, params); ok { // extensions' style.* (tonecards/rpc.go)
		return out, err
	}
	if out, ok, err := s.extensionEventRequest(ctx, method, params); ok { // extensions' assistant.event (extension_event.go)
		return out, err
	}
	if out, ok, err := s.healthBridge().Request(ctx, method, params); ok {
		return out, err
	} // claimed Health host actions (healthtell)
	if out, ok, err := s.kernel.Answer(ctx, method, params); ok { // the modules' (kernel/seam: the Inbox's, kb.*)
		return out, err
	}
	if e := b.opts.Extensions; e != nil {
		if out, ok, err := e.Request(ctx, method, params); ok { // extensions.* (extensions.go)
			if method == extwire.MethodAuthorize && err == nil {
				if a, ok := out.(extwire.Authorized); ok && a.Extension != "" {
					a.Owner = extwire.OwnerThirdParty
					if s.infoAccess().ExtensionIsOwner(ctx, a.Extension) {
						a.Owner = extwire.OwnerConfirmed
					}
					return a, nil
				}
			}
			return out, err
		}
	}
	if out, ok, err := s.models().ModelsRequest(ctx, method, params); ok { // the hub's plugins' (models_hub.go)
		return out, err
	}
	if out, ok, err := s.transcriptionRequest(ctx, method, params); ok { // extensions' transcription (extension_transcribe.go)
		return out, err
	}
	if out, ok, err := s.meetingChoiceRequest(ctx, method, params); ok { // the Volcengine extension's switch (meeting_transcription_choice.go)
		return out, err
	}
	if d := b.opts.Devices; d != nil {
		var commitEffort func()
		projectTurnMemory := func(c context.Context, callMethod string, req, raw json.RawMessage) json.RawMessage {
			return memoryapp.ProjectSessionReadTurnMemory(c, s.store(), func(cc context.Context) bool { return settings.BoolOn(s.settings(cc).MemoryTurnDisplay) }, s.logicalSessionRoot, callMethod, req, raw)
		}
		if method == devicewire.MethodCall || method == devicewire.MethodReadCall || method == devicewire.MethodRetireCall {
			var p devicewire.NodeCall
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, managerhost.BeforeDeviceDispatch(ctx, err)
			}
			if method == devicewire.MethodReadCall && !devicewire.IsReadCallMethod(p.Method) {
				return nil, managerhost.BeforeDeviceDispatch(ctx, &rpc.Error{Code: bus.CodeInvalidParams, Message: "devices.read_call requires a read-only node method"})
			}
			if method == devicewire.MethodRetireCall && !nodeproto.SupportsRetireCancel(p.Method) {
				return nil, managerhost.BeforeDeviceDispatch(ctx, &rpc.Error{Code: bus.CodeInvalidParams, Message: "devices.retire_call requires a cancellable retirement method"})
			}
			// The caller's time bounds the manager's own steps before the node call too (#18578): a database that
			// cannot answer the checks below answers CodeDeadline in time instead of holding the caller past its own
			// timeout. The node call (d.Request) applies it again after any hold, as before.
			pre := ctx
			if p.TimeoutMS > 0 {
				var cancel context.CancelFunc
				pre, cancel = context.WithTimeout(ctx, time.Duration(p.TimeoutMS)*time.Millisecond)
				defer cancel()
			}
			machine := d.Canonical(p.MachineID)
			if method == devicewire.MethodCall && p.Method == "session.modes" {
				release, commit, err := s.models().BeginPickEffort(pre, machine, p.Params)
				if err != nil {
					return nil, managerhost.BeforeDeviceDispatch(pre, err)
				}
				if release != nil {
					defer release()
					commitEffort = commit
				}
			}
			check := func() error {
				if p.Method == "session.unwatch" {
					return nil
				}
				return s.conversationParamsAvailable(pre, machine, p.Params)
			}
			// A write is checked/counted under the guard's read side, never held across the node call (#18578).
			if conversationWrite(p.Method) {
				leave, err := s.admitConversationWrite(pre, p.Params, check)
				if err != nil {
					return nil, managerhost.BeforeDeviceDispatch(pre, err)
				}
				defer leave()
			} else if err := check(); err != nil {
				return nil, managerhost.BeforeDeviceDispatch(pre, err)
			}
			if devicewire.IsSessionStart(p.Method) {
				finish := s.beginPlacementBind(ctx, machine, p.Params)
				defer func() { raw, _ := reply.(json.RawMessage); finish(raw, requestErr) }()
			}
			if p.Method == assistantwire.DeviceSessionRewind && pre.Value(logicalhistory.RewindInnerKey{}) == nil {
				var of struct {
					Session string `json:"session_id"`
				}
				_ = json.Unmarshal(p.Params, &of)
				if s.refused(pre, machine, of.Session) { // the owner's edited message goes in before what waited,
					s.userSpoke(of.Session) // also when the node lists the rewound conversation before it answers
					defer s.userSpoke(of.Session)
				}
				out, err := s.logicalHistory().Rewind(pre, machine, p)
				return out, entryDeadline(pre, err)
			}
			if logicalSendMethod(p.Method) {
				s.logicalHistory().NoteSendEditGroup(machine, p.Params)
			}
			var highlightReq views.HighlightRequestParams
			var highlightOn bool
			if p.Method == DeviceSessionItems {
				pre = withCachedDevices(pre)
				if hp, ok := views.ParseHighlightRequest(p.Params); ok {
					highlightReq, highlightOn = hp, true
					if enriched := s.viewsComp().PrepareHighlightParams(pre, machine, hp, p.Params); len(enriched) != len(p.Params) || string(enriched) != string(p.Params) {
						p.Params = enriched
						if re, err := json.Marshal(p); err == nil {
							params = re
						}
					}
				}
			}
			finishRead := func(out json.RawMessage, err error, wrap func(context.Context, error) error) (json.RawMessage, error) {
				if err != nil && p.Method == assistantwire.DeviceSessionItem {
					if archived, ok := s.logicalHistory().ArchivedItem(pre, machine, p.Params, err); ok {
						return projectTurnMemory(pre, p.Method, p.Params, archived), nil
					}
				}
				if err == nil {
					if highlightOn {
						out = s.viewsComp().OverlayTimelineHighlights(pre, machine, highlightReq.SessionID, out)
					}
					if p.Method == DeviceSessionItems {
						out = s.logicalHistory().OverlayBranches(pre, machine, p.Params, out)
					}
					out = projectTurnMemory(pre, p.Method, p.Params, out)
				}
				return out, wrap(pre, err)
			}
			if out, handled, err := s.logicalCall(withLogicalTransport(pre, method, p), machine, p.Method, p.Params); handled {
				return finishRead(out, err, managerhost.DispatchError)
			}
			if out, handled, err := s.historyCall(pre, machine, p.Method, p.Params); handled {
				return finishRead(out, err, entryDeadline)
			}
		}
		if out, ok, err := d.Request(ctx, method, params); ok { // devices.* (devices.go)
			if err == nil {
				switch method {
				case devicewire.MethodMachinesPut, devicewire.MethodMachinesRemove, devicewire.MethodEnginePut:
					s.invalidateDevicesList()
					if method != devicewire.MethodEnginePut {
						s.ownershipMayHaveChanged()
					}
				}
			}
			if err != nil && (method == devicewire.MethodCall || method == devicewire.MethodReadCall) {
				var p devicewire.NodeCall
				if json.Unmarshal(params, &p) == nil && p.Method == assistantwire.DeviceSessionItem {
					if archived, found := s.logicalHistory().ArchivedItem(ctx, d.Canonical(p.MachineID), p.Params, err); found {
						return projectTurnMemory(ctx, p.Method, p.Params, archived), nil
					}
				}
			}
			if err == nil && (method == devicewire.MethodCall || method == devicewire.MethodRetireCall) {
				var p devicewire.NodeCall
				_ = json.Unmarshal(params, &p)
				if p.Method != "session.unwatch" {
					if err := s.conversationParamsAvailable(ctx, d.Canonical(p.MachineID), p.Params); err != nil {
						return nil, err
					}
				}
			}
			if err == nil && (method == devicewire.MethodCall || method == devicewire.MethodReadCall) {
				var p devicewire.NodeCall
				if json.Unmarshal(params, &p) == nil {
					if raw, ok := out.(json.RawMessage); ok {
						if p.Method == DeviceSessionItems {
							if hp, ok := views.ParseHighlightRequest(p.Params); ok {
								raw = s.viewsComp().OverlayTimelineHighlights(ctx, d.Canonical(p.MachineID), hp.SessionID, raw)
							}
							raw = s.logicalHistory().OverlayBranches(ctx, d.Canonical(p.MachineID), p.Params, raw)
						}
						out = projectTurnMemory(ctx, p.Method, p.Params, raw)
					}
				}
				out = s.logicalHistory().PlainRewindPreview(ctx, d.Canonical(p.MachineID), p, out)
			}
			if err == nil && commitEffort != nil {
				commitEffort()
			}
			return out, err
		}
	}
	return nil, &rpc.Error{Code: bus.CodeUnknownMethod, Message: "unknown method " + method}
}

// serveHTTP answers an app's request the hub relayed (http.request) with s's routes.
func serveHTTP(ctx context.Context, s http.Handler, p assistantwire.HTTPRequest, fallback func(context.Context) i18n.Lang) (assistantwire.HTTPResponse, error) {
	return managerhost.ServeRelayedHTTP(ctx, s, p, withRequestLang, fallback)
}

// Settle returns once the events received so far are taken (a turn's end may still be running: TurnEnded is its
// own). Tests call it after a round trip to the hub, which comes after the events it sent before.
func (b *BusHub) Settle() {
	for b.pending.Load() > 0 {
		time.Sleep(5 * time.Millisecond)
	}
}

// takeEvents takes the hub's events one at a time, in order, until ctx ends: nothing else waits on the line, so
// nothing is left waiting then. A turn's end runs on its own: naming a conversation asks a model and a task waits
// for its agents to settle, and the events after it must not wait for that.
func (b *BusHub) takeEvents(ctx context.Context) {
	for ctx.Err() == nil {
		ev, ok := b.events.take()
		if !ok {
			select {
			case <-ctx.Done():
				return
			case <-b.events.wake:
			}
			continue
		}
		if f := b.taking; f != nil {
			f(ev)
		}
		b.waitHello(ctx)
		if ev.lost > 0 {
			b.eventsLost(ctx, ev)
			b.pending.Add(-1)
			continue
		}
		if ev.name == assistantwire.EventSessionDelta {
			ev.params = b.takeDelta(ev.params)
		}
		if err := b.event(ctx, ev); err != nil {
			b.opts.Logf("assistant: %s: %v", ev.name, err)
		}
		b.pending.Add(-1)
	}
}

func (b *BusHub) event(ctx context.Context, ev busEvent) error {
	s := b.service()
	decode := func(v any) error { return json.Unmarshal(ev.params, v) }
	switch ev.name {
	case bus.EventCredentialRevoked:
		var p bus.DeviceCredential
		if err := decode(&p); err != nil {
			return err
		}
		if p.ID != "" {
			s.phoneKept.Invalidate()
			s.invalidateDevicesList()
			s.keptMessages().CredentialRevoked(ctx, p.ID)
			if b.opts.Devices != nil {
				b.opts.Devices.Event(ev.name, ev.params)
			}
		}
	case assistantwire.EventUserSpoke:
		var p assistantwire.UserSpokeParams
		if err := decode(&p); err != nil {
			return err
		}
		if p.Source != "" {
			s.noteOwnerInstruction(ctx, p.SessionRef, p.Text, p.Source, p.ClientMsgID.String(), p.At)
			s.noteOwnerAgentInput(p.SessionRef, p.Text, p.Source, p.ClientMsgID.String(), p.At)
		}
		spokeCtx := autonomy.MarkIndirectCtx(taskapp.OwnerSpokeContext(ctx, p.Sender), p.Indirect || !p.CountsAsPersonInput())
		s.UserSpokeMessage(spokeCtx, p.SessionRef, p.Text, p.ClientMsgID.String(), p.CountsAsPersonInput())
	case assistantwire.EventInputQueued: // the hub's report of a send the node answered queued, as the node's own (autonomy/taint)
		s.InputQueued(ev.params)
	case assistantwire.EventUserStopped:
		var p SessionRef
		if err := decode(&p); err != nil {
			return err
		}
		go s.UserStopped(context.WithoutCancel(ctx), p)
	case assistantwire.EventTurnStarted:
		var p SessionRef
		if err := decode(&p); err != nil {
			return err
		}
		s.TurnStarted(ctx, p)
	case assistantwire.EventTurnEnded:
		var p SessionRef
		if err := decode(&p); err != nil {
			return err
		}
		if ev.end != nil {
			obs := *ev.end
			obs.machine = p.MachineID
			ctx = context.WithValue(ctx, endObservationKey{}, obs)
		}
		go s.TurnEnded(s.observeEnd(ctx, p.MachineID, time.Now()), p)
	case assistantwire.EventSessionsChanged:
		var p DeviceSessions
		if err := decode(&p); err != nil {
			return err
		}
		s.SessionsChanged(ctx, p)
	case assistantwire.EventStartEnded:
		var p StartEnded
		if err := decode(&p); err != nil {
			return err
		}
		go s.models().StartEnded(context.WithoutCancel(ctx), p)
		larkxComponent(s).OwnerStartEnded(p) // an app's start answered: under the id it names (larkxdm/visitor_starts.go)
	case assistantwire.EventAgentTabNameStarted:
		var p assistantwire.AgentTabNameStart
		if err := decode(&p); err != nil {
			return err
		}
		s.agentNaming().NameAgentTabLater(p)
	case assistantwire.EventConversationSent:
		var p ConversationSent
		if err := decode(&p); err != nil {
			return err
		}
		go s.ConversationSent(ev.ctx(context.WithoutCancel(ctx)), p) // with the connection it came on (direction_notes.go)
	case assistantwire.EventPushDeliveryFailed:
		var p PushDeliveryFailed
		if err := decode(&p); err != nil {
			return err
		}
		s.pushDeliveryFailedAsync(ev.ctx(context.WithoutCancel(ctx)), p)
	case assistantwire.EventInteractionResolved:
		var p InteractionResolved
		if err := decode(&p); err != nil {
			return err
		}
		s.InteractionResolved(ctx, p)
	case assistantwire.EventInteractionRaised:
		var p InteractionRaised
		if err := decode(&p); err != nil {
			return err
		}
		s.InteractionRaised(ctx, p)
	case assistantwire.EventUpdated:
		var h Hello
		if err := decode(&h); err != nil {
			return err
		}
		if ev.conn != 0 && (ev.conn != b.conns.Load() || !b.waitHelloAfter(ctx, ev.conn-1)) {
			return nil
		}
		b.sourceMu.Lock()
		defer b.sourceMu.Unlock()
		if ev.conn != 0 && ev.conn != b.conns.Load() {
			return nil
		}
		before := b.helloNow().Assistant.Machines
		h, changes := b.mergeHello(ctx, s, h, false)
		b.markHelloed()
		if e := b.opts.Extensions; e != nil && changes.Extensions() {
			if mine, err := json.Marshal(h); err == nil {
				e.Hello(mine)
			}
		}
		if changes.Inventory() {
			s.ownershipMayHaveChanged()
			s.trustChanged(ctx, before, h.Assistant.Machines)
		}
		applySourceChanges(ctx, s, changes)
		if changes.Profile() {
			s.publishSnapshot(ctx, false)
		}
	case assistantwire.EventResync:
		if ev.conn == 0 || ev.conn == b.conns.Load() {
			go s.Resync(ctx)
		}
	case assistantwire.EventFleetSessionsResync, assistantwire.EventFleetArchivedResync:
		if ev.conn == 0 || ev.conn == b.conns.Load() {
			s.FleetEvent(ctx, ev.name, ev.params)
		}
	case assistantwire.EventSessionSeen:
		var p SessionSeen
		if err := decode(&p); err != nil {
			return err
		}
		s.SessionSeen(ctx, p)
	case assistantwire.EventModelUsed: // a typed model id ran (models_custom.go); may ask the node for its list
		var p assistantwire.ModelUsed
		if err := decode(&p); err != nil {
			return err
		}
		go s.models().ModelUsed(context.WithoutCancel(ctx), p)
	case assistantwire.EventTodoSpaceRenamed:
		var p TodoSpaceRenamed
		if err := decode(&p); err != nil {
			return err
		}
		s.TodoSpaceRenamed(ctx, p)
	// The channels' (channels.go, feishu.go).
	case assistantwire.EventInteractionAnnounced:
		var p InteractionAnnounced
		if err := decode(&p); err != nil {
			return err
		}
		s.InteractionAnnounced(ctx, p)
	case assistantwire.EventInteractionEnded:
		var p InteractionEnded
		if err := decode(&p); err != nil {
			return err
		}
		s.InteractionEnded(ctx, p)
	case assistantwire.EventSessionItems: // an item the hub read whole for an app (the manager follows the rest itself)
		var p SessionItems
		if err := decode(&p); err != nil {
			return err
		}
		s.followedItems(p.MachineID, ev.params)
	case assistantwire.EventInlineViewPage:
		var p SessionItems
		if err := decode(&p); err != nil {
			return err
		}
		go s.viewsComp().RepairInlineViewPage(context.WithoutCancel(ctx), p)
	case assistantwire.EventSessionDelta:
		var p SessionDelta
		if err := decode(&p); err != nil {
			return err
		}
		s.SessionDelta(ctx, p)
	case assistantwire.EventFeishuOwner:
		var p FeishuOwner
		if err := decode(&p); err != nil {
			return err
		}
		s.FeishuOwner(ctx, p)
	case assistantwire.EventFeishuRecalled:
		var p FeishuRecalled
		if err := decode(&p); err != nil {
			return err
		}
		s.FeishuRecalled(p)
	case assistantwire.EventChannelNoted:
		var p ChannelNoted
		if err := decode(&p); err != nil {
			return err
		}
		s.ChannelNoted(ctx, p)
	case "managers": // the bus's roster: nothing the assistant needs
	default:
		if s.FleetEvent(ctx, ev.name, ev.params) { // the hub's fleet.* (fleet_events.go)
			return nil
		}
		if ok, err := s.kernel.Event(ctx, ev.name, ev.params); ok { // the modules' (kernel/seam: kb.*)
			return err
		}
		return fmt.Errorf("unknown event")
	}
	return nil
}

// HubBuild is what the running hub says it is: its version and the commit it was built from (GET /api/v1/health).
func (b *BusHub) HubBuild(ctx context.Context) (version, commit string, err error) {
	return managerhost.HubBuild(ctx, b.opts.Hub, b.opts.HTTPClient)
}

// entryDeadline codes err as the bus's CodeDeadline when it is the call's own time running out before the node answered.
func entryDeadline(ctx context.Context, err error) error { return managerhost.EntryDeadline(ctx, err) }

// ServingBuild reads only the configured hub's public health identity, never a caller-supplied URL.
func (b *BusHub) ServingBuild(ctx context.Context) (string, error) {
	return managerhost.ServingBuild(ctx, b.opts.Hub, b.opts.HTTPClient)
}

// recordNotify keeps a notify_user call beside the other north-star records.
func (s *Service) recordNotify(ctx context.Context, machine, session, missed string) {
	s.reactions().Promote(ctx, machine, session)
	s.northStar().RecordNotify(ctx, machine, session, missed)
}

// ConversationSent: how an app's message to one of the assistant's conversations went, as the hub sent it.
func (s *Service) ConversationSent(ctx context.Context, r ConversationSent) {
	s.reactions().Settle(ctx, r)
	outcome := northstar.OutcomeFailed
	switch r.Outcome {
	case assistantwire.ConversationDelivered:
		outcome = northstar.OutcomeOK
	case assistantwire.ConversationUnknown:
		outcome = northstar.OutcomeUnknown
	}
	if outcome == northstar.OutcomeFailed {
		s.availability().AvailOwnerFailed(r.MachineID, r.SessionID) // nothing was sent: no reply to wait for (availability/availability.go)
	}
	// A direction's notes block counts as given only once the node took the send (direction_notes.go).
	s.directions().OwnerNotesOutcome(ctx, hubConnOf(ctx), r.SessionID, r.ClientMsgID, outcome != northstar.OutcomeFailed)
	// Quiet messages kept for this conversation leave only once the node accepted the send (relay_later.go).
	s.relayLaterOwnerOutcome(ctx, r.SessionID, r.ClientMsgID, outcome == northstar.OutcomeOK)
	// An exact decision choice typed in a supervisor conversation settles only once delivered (#13041).
	s.supervisorSettleOutcome(ctx, r)
	s.northStar().RecordSend(ctx, r, outcome)
}

// appSendRefused: the manager refused an app's message to one of its conversations before the hub sent it
// (SendParams), so the hub never tells ConversationSent; it is a failed resume all the same.
func (s *Service) appSendRefused(machine, session string, err error) {
	s.availability().AvailOwnerFailed(machine, session) // availability/availability.go
	s.northStar().RecordSendAsync(machine, session, "resume", northstar.OriginApp, false, northstar.OutcomeFailed, northstar.ErrCode(err), err.Error())
}
