// Package devices is the manager's side of the user's computers (docs/server/machines.md "Who connects to computers"): it connects each one —
// the hub machine's own node as a child process, ssh, tailcat, a Persona Link that dialed the hub (relayed to the
// manager as it is), a connector of kind service, a member hub's computer through that hub — keeps it connected, and
// holds what is known of it: online, node.info, its sessions and their revs, warm start across restarts, the engine,
// herdr autostart, the Claude config directories, the sessions it keeps listing, its node updates. The hub never sees
// a computer: it relays the apps' calls and streams here (devices.call / devices.notify), and shows what this package
// reports (devices.state, devices.event). It runs in `personad assistant`, the chief manager; it does not import the
// hub.
package devices

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/secretkey"
	"github.com/nwverse/persona/server/internal/spendcap"
	"github.com/nwverse/persona/server/internal/stoploss"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Host is the manager's connection to the hub (a bus.Client): Call and Notify answer bus.ErrOffline while it is
// down.
type Host interface {
	Call(ctx context.Context, method string, params, out any) error
	Notify(event string, params any) error
}

// Store is what the package keeps in the hub's Postgres (db.DB): settings, and each node's sessions' state.
type Store interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, v any) error
	TakeSetting(ctx context.Context, key string, out any) (bool, error)
}

// nodeStateStore keeps what a node puts aside of its sessions (state.put / state.load, db.DB); a store without it
// keeps nothing.
type nodeStateStore interface {
	PutNodeSession(ctx context.Context, machine, id string, s db.NodeSession) error
	NodeSessions(ctx context.Context, machine string) (map[string]db.NodeSession, error)
}

func (d *Devices) spoolDedupeStore() spoolDedupeStore {
	if d != nil {
		st, _ := d.opts.Store.(spoolDedupeStore)
		return st
	}
	return nil
}

// Options are what Devices needs from the manager it runs in.
type Options struct {
	// Edition is the edition this manager was built as (update.Build.Edition; the zero value is the full build): the
	// only release manifests it reads, and the only edition of node build it fetches (packages.go).
	Edition nodeproto.Edition
	// ProjectState lets the owning manager retain transport identities independently of computers.
	ProjectState func(devicewire.States) devicewire.States
	// UsageOwners snapshots direction membership once per background write batch.
	// Managers without the assistant never ask a node for session identities.
	UsageOwners func(context.Context, map[string][]string) (UsageOwnerLookup, error)
	// OnSessionUsage observes per-session coding-agent usage from live node usage notifications.
	// byModel maps model name to token counts: when incremental is false, counts are cumulative
	// across the node's rolling window for (machine, sessionID); when incremental is true, counts
	// are a single additive delta.
	OnSessionUsage func(ctx context.Context, machine wireids.MachineID, sessionID wireids.SessionID, agent string, byModel map[string]proto.UsageCounts, incremental bool)
	// PackageHub supplies the bound address, TLS transport and manager credential for confirmed development packages.
	PackageHub func() *bus.Client
	Hub        Host
	Store      Store // nil: nothing is kept (tests)
	Logf       func(format string, args ...any)
	// ManagerID is the manager these devices are ("" and "assistant": the built-in one): its health space on a computer
	// is named after it (identity.HealthDirName, healthreports.go).
	ManagerID string
	// Answer answers a node's request that is the manager's own (assistant.model, assistant.context); handled false:
	// not one, it goes to the hub.
	Answer func(ctx context.Context, machine, method string, params json.RawMessage) (out any, handled bool, err error)
	// NodeCalls are the manager's own calls to a node right after the hub's part of its connection (the launchers
	// added in Persona, with their keys: the assistant holds those); nil: none.
	NodeCalls func(ctx context.Context, machine string) []devicewire.NodeCall
	// LocalLaunchers says whether machine has a launcher registered as the computer's own CLI: a node not yet sent it
	// would run its shell launcher of the same name, so a call that runs a launcher waits for the catalog. nil: none.
	LocalLaunchers func(ctx context.Context, machine string) bool
	// DialRelay opens the hub's relay channel (devicewire.RelayPath) with query.
	DialRelay func(ctx context.Context, query string) (Relay, error)
	// Connected says whether the connection to the hub is up now (nil: always).
	Connected func() bool
	// Own is the manager's own part of a node's new connection (the extensions' agent filters, internal/extmgr):
	// added to node.configure beside the hub's, given whether the hub is there or not. OnConnected is told once the
	// node is configured and listed (the extensions' programs, Cua and the connectors start their work there);
	// OnEvent sees each of the node's events before the hub does (handled: not passed on).
	Own         func(ctx context.Context, machine string) map[string]json.RawMessage
	OnConnected func(machine string)
	// OnResumed is told when a previously lost transport becomes usable again.
	OnResumed func(machine string)
	OnEvent   func(machine, event string, params json.RawMessage) (handled bool)
	// DialNode replaces every way to a machine's node with a connection to an in-process one (tests; nil for a
	// machine: its own ways).
	DialNode func(machine string) func(context.Context) (net.Conn, error)
	// LocalNodeExecutable runs a local machine's node when the host binary has no node command.
	LocalNodeExecutable string
	// Event takes a node's event (and a session list the manager passes on again) before the hub would: what is the
	// manager's of it (the interactions, the sessions' states, the pushes: docs/server/machines.md "Who handles computer events"); false:
	// the hub does not get it. nil: every event goes to the hub.
	Event func(machine, event string, params json.RawMessage) (forward bool)
	// Detached: a machine's node connection ended (not for another one taking over): what waited on it ends.
	Detached func(machine string)
	// HiddenAgentDirsChanged is told after a machine's hidden Agent folders changed (agentdirs.go), outside every
	// lock of the devices: the assistant shows the sessions again by the new rules.
	HiddenAgentDirsChanged func(machine string)
	// Location is the user's time zone ("today" of the token usage); nil: the machine's.
	Location func() *time.Location
	// UpdateHandoffGrace bounds how long a node update waits for natural idle before refusing new headless turns.
	// Nil uses the shared default; zero preserves the indefinite natural-idle wait.
	UpdateHandoffGrace func() time.Duration
	// PromptLanguage is the owner language for newly generated node-side prompt wrappers.
	// Nil retains legacy Chinese; it is display policy, never an authority input.
	PromptLanguage func() string
	// ConfigFile is the manager's manager.json (internal/managerconf): its usage section (the account-pool gateways
	// and their keys, usagegateways.go) is read and written there. "": none (tests).
	ConfigFile string
	// MachineAliases maps a legacy/logical machine id to the id that physically carries it. A hub migration can keep
	// conversation rows whose machine_id is an old identity this manager's machine list no longer has; calls naming
	// the old id resolve to the target machine instead of failing with no_device. Resolution only: session ownership
	// and stored data are never rewritten.
	MachineAliases map[string]string
	// LauncherBalances reads the prepaid balances of the provider launchers the manager holds keys for (#11825,
	// usagebalance.go). The assistant owns it, since it owns the launchers and their sealed keys. known false: the
	// launcher list could not be read, so the last samples stay. nil: no balance source.
	LauncherBalances func(ctx context.Context) (accounts []proto.UsageAccount, known bool)
	// UsageExtension asks an extension (contributes.usage) about a launcher's gateway: usage.query, whose answer is the
	// accounts to draw (usagesource.ExtensionAnswer). The extensions are the manager's, so it owns this; it holds the
	// launcher's key and sends the extension's requests with it. nil: extension sources cannot be read.
	UsageExtension     func(ctx context.Context, extension, launcher string) (json.RawMessage, error)
	DirectUsageSources func() []DirectUsageSource
	DirectUsageQuery   func(context.Context, DirectUsageSource) (json.RawMessage, error)
	// TailcatKey is the identity file the computers reached over tailcat trust (tunnel.LoadOrCreateHubKey); "": this
	// machine's data directory's (tunnel.HubKeyPath).
	TailcatKey string
	// SecretKey is the path to the manager's secret.key used to seal share capability tokens at rest
	// (same key file as assistant.Options.SecretKey and extmgr.Options.SecretKey); "": ephemeral in-memory key (tests).
	SecretKey string
	// HeldChanged: what is held for a machine's Agents changed (held.go): its rows are published again, with
	// HeldMessages' read anew (the assistant's publishSessions). nil: nobody draws them.
	HeldChanged func(machine string)
	// NodeUpdateFailed tells the owner that an automatic update of machine (name: what the apps call it) from build
	// from ("" when not known) to build target failed for good (deploy_notice.go): once per machine and target, never
	// for a Redeploy. It must not block. nil: nobody is told.
	NodeUpdateFailed func(machine, name, from, target string)
	// DoctorChecks returns manager-side self-check entries appended to a machine's node.doctor / node.doctor.fix
	// report (for example, mismatches between selectable picker launchers and the execution catalog). nil: none.
	DoctorChecks func(ctx context.Context, machine string, lang i18n.Lang, fix bool) []devicewire.DoctorCheck
	// assistantShareLoader overrides assistant conversation snapshot loading (tests).
	// nil uses the built-in Postgres + live session loader.
	assistantShareLoader func(ctx context.Context, machine, session string) (assistantConversationSnapshot, error)
	// SyncAssistantHistory performs an on-demand catch-up sync of one physical
	// assistant conversation segment into the Manager ledger before sharing reads.
	SyncAssistantHistory func(ctx context.Context, machine, session string)
	// SpendCap overrides the global spending cap limiter used for Agent run
	// admission and node usage accounting (nil uses spendcap.Default()).
	SpendCap *spendcap.Limiter
	// WriterEpoch returns the manager's current writer lease epoch (0 when unleased).
	// Propagated on node.info handshakes and outbound RPC frames (W5-1 Hook #8).
	WriterEpoch func() int64
	// IsProbation reports whether the manager's current writer lease is in Stage-A handover probation.
	IsProbation func() bool
	// SideEffectGate fences outbound side-effecting node calls/notifications when the
	// manager's writer lease is fenced, frozen, or in probation. Nil disables gating.
	SideEffectGate *rpc.SideEffectGate
	// OnStaleManagerEpoch is called when a node rejects an RPC with CodeStaleManagerEpoch.
	OnStaleManagerEpoch func()
	// StopLossSnapshot supplies the authoritative stop-loss snapshot included in state.load replies.
	StopLossSnapshot func(ctx context.Context) (proto.StopLossSnapshot, error)
	// StopLossCheck evaluates active stop-loss directives before replaying held messages or held starts.
	StopLossCheck func(ctx context.Context, target stoploss.Target) stoploss.Decision
}

// Devices is every computer the manager carries.
type Devices struct {
	opts Options
	logf func(format string, args ...any)

	transfers  transfers     // computer to computer file transfers running or just over (transfer.go)
	net        netBridge     // tunnels between computers bridged in memory (net_bridge.go)
	held       heldBook      // the owner's messages held for Agents whose computer is away (held.go)
	heldStarts heldStartBook // the owner's new-Agent starts held while their computer is away (held_starts.go)
	replay     replayBook    // where the nodes' events were read, handed to the next manager (replay.go)

	mu    sync.Mutex
	cfg   devicewire.Config
	got   bool          // a config came from the hub
	gotCh chan struct{} // closed when the first one came
	// early: the machines were started from the manager's own list before the hub's first config (ownlist.go); that
	// one then changes them as any later one does. ownMu keeps the writes of that list one at a time, each the config
	// as it is then.
	early   bool
	ownMu   sync.Mutex
	ownSaid string // the last trouble keeping the list said (ownMu)
	// ownHeld: the list running is the own list, held as its own in manager.json (reported: States.OwnList).
	ownHeld   bool
	ownWait   time.Duration // ownListWait as New found it
	noteStall time.Duration // for this instance only, set before any notes are queued
	// ready is closed once the machines of the first config are made (the hub's, or the own list's: ownlist.go):
	// nothing is reported before (an empty list would have the hub forget them). The hello's config is taken before
	// BusUp reports, so the hub is reported its own list.
	ready     chan struct{}
	readyOnce sync.Once
	ctx       context.Context
	entries   []*Machine // hub.json's, in order
	byID      map[string]*Machine
	warm      *savedWarm // taken at start, for the machines when they come

	fleet fleet
	// fleetUpdates: the automatic node updates waiting for their turn, one machine at a time (fleet_updates.go).
	fleetUpdates fleetUpdates
	tailcat      tailcatDialer
	engines      engineChoices
	// clipboard: the machines the user turned clipboard sharing on for (clipboard.go).
	clipboard clipboardSwitches
	// fileTransfer: the machines the user turned file transfer on for (transfer_settings.go).
	fileTransfer fileTransferSwitches
	// orcaChats: the machines the user turned "Start new Agents as Orca chats" on for (orca_chat_starts.go).
	orcaChats       orcaChatSwitches
	links           linkSet
	revoked         revokedBook      // compromised-node revocation blacklist (revoke.go)
	centerStreams   centerStreamBook // active center-relayed node streams (relay.go, revoke.go)
	shareSecretOnce sync.Once
	shareSecret     *secretkey.Box
	stopping        atomic.Bool
	workers         sync.WaitGroup

	// attention: the assistant's latest "Needs you" summary for Persona Link (attention.go); nil before the first.
	attention atomic.Pointer[link.Attention]

	// nodeSpans: the traces handed to each computer lately and the spans taken from their nodes (node_spans.go).
	nodeSpans nodeSpanRelay

	cfgChanged chan struct{} // closed when the hub's handover changes (meshWait)

	// keep: the sessions each machine's node lists however quiet (the assistant's profile, SetKeep); nil before it
	// said. keepMu: one node.configure keep_sessions at a time.
	keep   map[string][]string
	keepMu sync.Mutex

	reportMu  sync.Mutex
	reportDue chan struct{}
	lastSent  string // the last devices.state sent (stateKey), to send only changes
	// desktopsRep is the desktops reporter (presence.go); ring is closed at the next delivery or confirmation, for
	// LinkRang.
	desktopsRep desktopsReporter
	ringMu      sync.Mutex
	ring        chan struct{}

	// usageTaskCache holds short-TTL read-only task-outcome and coverage replies
	// with singleflight coalescing (usage_task_cache.go). Checked only after
	// usageTaskOutcomesEnabled succeeds.
	usageTaskCache usageTaskCache

	packages nodePackages // the node builds for the machines' platforms (packages.go)
	switches linkSwitches // the switches of ssh computers to Persona Link (link_switch.go)

	metrics  metricsBook  // the machines' monitoring (metrics.go)
	usage    usageBook    // their token usage (metrics.go)
	liveRate liveRateBook // their five-second live-rate rings (liverate.go, #36157)
	// usageWrites: the usage notifications to store, in order (usage.go's usageLoop); usageWait: how long it takes the
	// ones that come after one to store them together (usageGather as New found it).
	usageWrites chan usageWrite
	usageWait   time.Duration
	// metricWrites: the samples to store (metrics.go's writeMetrics); metricsWait: how long it waits for a tick's other
	// samples (metricsGather as New found it).
	metricWrites chan db.MachineSample
	metricsWait  time.Duration

	usageWin    usageWindowsHub // subscription rate-limit windows across machines (usagewindows.go, #2432)
	routeEpochs routeEpochGen   // process-start-scoped session route lease epochs (route_leases.go, #12604)
	usageGW     usageGateways   // the account-pool gateways that add accounts to it (usagegateways.go, #2595)
	usageBal    usageBalances   // the launchers' prepaid balances that add accounts to it (usagebalance.go, #11825)

	// reqPrefix and reqSeq make the nodes' requests' keys for the hub (devices.request), unique across managers.
	reqPrefix     string
	reqSeq        atomic.Uint64
	backfillGate  readPriorityGate // yields bulk history backfills to foreground reads/watches (read_priority.go)
	jitterFn      func(max time.Duration) time.Duration
	resyncGate    resyncGate // bounds concurrent fleet resync handshakes / rehooks (resync_throttle.go)
	stateLoadGate resyncGate // independent leaf gate for state.load DB reads (resync_throttle.go)
}

// New makes the manager's devices; Run connects them once the hub handed over its config.
func New(o Options) *Devices {
	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}
	d := &Devices{opts: o, logf: o.Logf, gotCh: make(chan struct{}), ready: make(chan struct{}), byID: map[string]*Machine{}, ownWait: ownListWait,
		reportDue: make(chan struct{}, 1), usageWrites: make(chan usageWrite, 1024), usageWait: usageGather,
		metricWrites: make(chan db.MachineSample, metricsQueue), metricsWait: metricsGather, reqPrefix: strconv.FormatInt(time.Now().UnixNano(), 36)}
	d.net.token = randomHex(6)
	// The account-pool gateways' usage windows (usagegateways.go, #2595): manager.json's usage section as it is now.
	var usage UsageConfig
	if o.ConfigFile != "" {
		if u, err := d.diskUsage(); err == nil {
			usage = u
		} else if !os.IsNotExist(err) {
			d.logf("manager.json usage: %v", err)
		}
	}
	d.usageWin.gateways = d.usageGW.accounts
	d.usageGW.init(usage, d.usageWin.invalidate, d.logf)
	d.usageWin.balances = d.usageBal.accounts
	d.usageGW.fetchExtension = o.UsageExtension
	d.usageGW.discoverDirect = o.DirectUsageSources
	d.usageGW.fetchDirect = o.DirectUsageQuery
	d.usageBal.init(o.LauncherBalances, d.usageWin.invalidate, d.logf)
	return d
}

// requestKey names a node's request to the hub.
func (d *Devices) requestKey() string {
	return d.reqPrefix + "-" + strconv.FormatUint(d.reqSeq.Add(1), 36)
}

// Run keeps the machines connected until ctx ends; then hands their state to the next manager (warm.go) and lets
// them go.
func (d *Devices) Run(ctx context.Context) error {
	// The machines' connections end only after their state is handed over: ctx ending first would show them offline.
	mctx, stopMachines := context.WithCancel(context.WithoutCancel(ctx))
	defer stopMachines()
	d.closeOpenNetTunnels(ctx)
	d.loadWarm(ctx)
	d.loadPathUIDs(ctx)
	d.restoreRuntimeUsage(ctx, time.Now())
	d.mu.Lock()
	d.ctx = mctx
	d.mu.Unlock()
	go d.reportLoop(mctx)
	go d.probeServices(mctx)
	go d.measureLoop(mctx)
	go d.nodeSpansLoop(mctx)
	go d.metricsLoop(mctx)
	if st := d.metricsStore(); st != nil {
		d.workers.Add(1) // waited for below: what came before the machines stopped is stored
		go func() {
			defer d.workers.Done()
			d.writeMetrics(mctx, st)
		}()
	}
	go d.usageLoop(mctx)
	d.workers.Add(1)
	go func() { defer d.workers.Done(); d.runShareIngestion(mctx) }()
	// The messages held while their computers were away (held.go).
	d.workers.Add(1)
	go func() { defer d.workers.Done(); d.heldLoop(mctx) }()
	go d.usageGW.run(ctx)   // the account-pool gateways (usagegateways.go)
	go d.usageBal.run(mctx) // the launchers' prepaid balances (usagebalance.go, #11825)
	// A switch to Persona Link a restart left (link_switch.go).
	go d.resumeLinkSwitches(mctx)
	// The hub's hand-over, or after ownListWait the manager's own list (ownlist.go) until it comes.
	wait := time.NewTimer(d.ownWait)
	select {
	case <-d.gotCh:
	case <-wait.C:
		d.startOwnList(mctx)
	case <-ctx.Done():
	}
	wait.Stop()
	select {
	case <-d.gotCh:
		d.startMachines(mctx)
		d.fleetRegroup()
	case <-ctx.Done():
	}
	<-ctx.Done()
	d.stopping.Store(true)
	d.netCutAll(nodeproto.NetCutManagerRestart)
	sctx, cancel := context.WithTimeout(mctx, 5*time.Second)
	d.saveWarm(sctx)
	cancel()
	d.links.closeAll("manager stopping")
	stopMachines()
	d.workers.Wait()
	// Every machine's connection ended now (Machine.detach noted where each was read): the next manager asks the
	// nodes for what came after (replay.go).
	rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	d.saveReplay(rctx)
	rcancel()
	d.closeTailcat()
	return ctx.Err()
}

// Configure takes the hub's handover: hello's devices section, devices.config. Entries new to it start connecting;
// those gone stop.
func (d *Devices) Configure(cfg devicewire.Config) {
	d.ownMu.Lock()
	cfg = d.withOwnList(cfg) // a manager that keeps its own list: that one (ownlist.go)
	d.mu.Lock()
	first, early := !d.got, d.early
	wasMember := d.cfg.Mesh != nil && d.cfg.Mesh.Member
	old := d.cfg
	d.cfg, d.got = cfg, true
	revChanged, revAny := d.swapRevokedSetsLocked(cfg.RevokedMachines, cfg.RevokedNodeUIDs)
	ctx := d.ctx
	if d.cfgChanged != nil {
		close(d.cfgChanged)
		d.cfgChanged = nil
	}
	d.mu.Unlock()
	d.keepOwnListLocked() // in manager.json, for a start without the hub (ownlist.go)
	d.ownMu.Unlock()
	d.finishRevokedConfig(revChanged, revAny)
	if first {
		close(d.gotCh) // Run starts them, if it is not running yet
	}
	if first && !early {
		if ctx != nil {
			d.startMachines(ctx)
		}
		return
	}
	if ctx != nil {
		d.startMachines(ctx)
		if first { // after a start from the own list: what its connections could not do without the hub
			d.afterOwnList(ctx)
		}
		if cfg.AutoUpdateNodes && (!old.AutoUpdateNodes || old.HubVersion != cfg.HubVersion) {
			go d.updateNodes(ctx)
		}
		d.fleetRegroup()
	}
	d.netRecheckConfig()
	// Where the hub is, what it is called, whether the computer waits to be confirmed: Persona Link shows them.
	if was := linkSays(old); was != linkSays(cfg) {
		d.links.sendEndpoints(d.linkEndpoints)
	}
	// The summary carries the web address, and a computer gets it only once confirmed and not a work computer
	// (attentionFor: pending, machines[].trust, a member's records), an empty one otherwise. A computer that has
	// the latest gets nothing.
	d.spreadAttention()
	if member := cfg.Mesh != nil && cfg.Mesh.Member; member != wasMember {
		// The hub joined a group (its computers are the center's to connect now: let them go at once) or became its
		// center (connect them again, its own and the members').
		for _, m := range d.fleetAll() {
			if member {
				m.reconnect()
			} else {
				m.wake()
			}
		}
	}
	d.changed()
}

// linkSays is what the links are told of the hub in cfg (linkEndpoints): with its heartbeat, which they follow, and
// what it calls each computer.
func linkSays(cfg devicewire.Config) string {
	b, _ := json.Marshal([]any{cfg.HubName, cfg.HubFP, cfg.HubFPNext, cfg.MeshHubs, cfg.Endpoints, cfg.LinkPingMS, cfg.LinkPingTimeoutMS, cfg.Pending,
		entryNames(cfg), cfg.LinkVia})
	return string(b)
}

// entryNames is what cfg's entries call each computer, by id (an entry that names it nothing: its id).
func entryNames(cfg devicewire.Config) map[string]string {
	out := map[string]string{}
	for _, raw := range cfg.Machines {
		var mc struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}
		if json.Unmarshal(raw, &mc) == nil && mc.ID != "" {
			out[mc.ID] = cmp.Or(mc.Name, mc.ID)
		}
	}
	return out
}

// config is the hub's handover as it is now.
func (d *Devices) config() devicewire.Config {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.cfg
}

func (d *Devices) hubVersion() string { return d.config().HubVersion }

// AdvertisedHubVersion is the last build advertised on the authenticated bus.
// The service watcher also rechecks it after its own bus has shut down.
func (d *Devices) AdvertisedHubVersion() string { return d.hubVersion() }

// errPendingUnknown: the hub has not said which machines wait to be confirmed.
var errPendingUnknown = errors.New("the hub has not said which computers wait to be confirmed")

// PendingMachineIDs are the machines waiting for the user to confirm them, as the hub's handover has them (the hub
// keeps machine_trust); errPendingUnknown before the first handover and while the hub cannot read its list.
func (d *Devices) PendingMachineIDs(context.Context) ([]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.got || d.cfg.PendingUnknown {
		return nil, errPendingUnknown
	}
	return slices.Clone(d.cfg.Pending), nil
}

// startMachines makes a machine for every hub.json entry it has none for and starts its run loop; an entry no
// longer there stops.
func (d *Devices) startMachines(ctx context.Context) {
	type replacedPair struct {
		old  *Machine
		next *Machine
	}
	var started, replaced, renamed []*Machine
	var replacements []replacedPair
	d.mu.Lock()
	cfg := d.cfg // read with the machines it is laid over: an edit meanwhile is never undone by an older list
	seen := map[string]bool{}
	var keep []*Machine
	for _, raw := range cfg.Machines {
		var mc MachineConfig
		if json.Unmarshal(raw, &mc) != nil || mc.ID == "" || seen[mc.ID] {
			continue
		}
		seen[mc.ID] = true
		old := d.byID[mc.ID]
		if old != nil && sameConfig(old.cfg, mc) {
			old.mu.Lock()
			old.raw = raw // keys it does not read may have changed: reported as the hub has them (states)
			old.mu.Unlock()
			if old.setName(mc.Name) { // renamed: the same machine, connected as it is
				renamed = append(renamed, old)
			}
			keep = append(keep, old)
			continue
		}
		// New, or its entry changed (a hub restarted with hub.json edited): a machine of its own, connected afresh
		// (its entry is read without m.mu everywhere, so it never changes under a running machine).
		m := newMachine(d, mc)
		m.raw = raw
		if old != nil {
			m.advanceConnEpoch(old.connEpoch.Load())
			replaced = append(replaced, old)
			replacements = append(replacements, replacedPair{old: old, next: m})
			old.mu.Lock()
			for id := range old.watched { // what the hub watches is watched again on the new connection
				m.watched[id], m.lastSeq[id] = true, old.lastSeq[id]
			}
			// So are the manager's own follows (Follow: a channel's turn), and a follow the old node did not take
			// stays unsettled: the assistant keeps its mark and never asks again.
			for id := range old.followed {
				if m.followed == nil {
					m.followed = map[string]bool{}
				}
				m.followed[id], m.lastSeq[id] = true, old.lastSeq[id]
				if old.unsettled[id] {
					if m.unsettled == nil {
						m.unsettled = map[string]bool{}
					}
					m.unsettled[id] = true
				}
			}
			old.mu.Unlock()
		} else {
			d.applyWarmLocked(m)
		}
		m.ctx, m.stop = context.WithCancel(ctx)
		d.byID[mc.ID] = m
		keep = append(keep, m)
		started = append(started, m)
	}
	var gone []*Machine
	for _, m := range d.entries {
		if !seen[m.cfg.ID] {
			gone = append(gone, m)
			delete(d.byID, m.cfg.ID)
		}
	}
	d.entries = keep
	d.mu.Unlock()
	d.netCutBeforeStop(gone, replaced)
	for _, m := range gone {
		d.logf("[%s] no longer in the list: let go", m.cfg.ID)
		m.stop()
		m.closeLink("no longer in the list") // acceptLink refuses it when it comes back
		d.metrics.raiseEpochFloor(m.cfg.ID, m.connEpoch.Load())
	}
	for _, m := range renamed {
		d.logf("[%s] renamed", m.cfg.ID)
	}
	for _, m := range replaced {
		d.logf("[%s] its entry changed: connected again with it", m.cfg.ID)
		m.stop()
		m.closeLink("its entry changed") // Persona Link comes back to the new machine
		d.metrics.raiseEpochFloor(m.cfg.ID, m.connEpoch.Load())
	}
	if len(started) > 0 || len(gone) > 0 {
		d.fleetRegroup()
	}
	for _, m := range gone {
		d.forgetMachine(m.cfg.ID)
	}
	for _, pair := range replacements {
		pair.next.advanceConnEpoch(max(pair.old.connEpoch.Load(), d.metrics.activeEpochOf(pair.next.cfg.ID)))
	}
	for _, m := range started {
		m.advanceConnEpoch(d.metrics.activeEpochOf(m.cfg.ID))
		d.workers.Add(1)
		go func() {
			defer d.workers.Done()
			m.run(m.ctx)
		}()
		if m.cfg.Kind == kindService {
			d.workers.Add(1)
			go func() {
				defer d.workers.Done()
				m.attentionLoop(m.ctx)
			}()
		}
	}
	d.readyOnce.Do(func() { close(d.ready) })
	d.changed()
}

// cfgMachines is every hub.json entry.
func (d *Devices) cfgMachines() []*Machine {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.entries)
}

// cfgMachine is the hub.json entry with this id.
func (d *Devices) cfgMachine(id string) *Machine {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.byID[id]
}

// changed: what the hub shows of the machines may have changed; a devices.state goes out shortly.
func (d *Devices) changed() {
	select {
	case d.reportDue <- struct{}{}:
	default:
	}
}

// reportLoop sends devices.state when something changed, at most every 50 ms (a run of changes is one message).
func (d *Devices) reportLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-d.reportDue:
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(50 * time.Millisecond):
		}
		d.report(false)
	}
}

// report sends the hub every machine as it is now: only when it changed, unless all.
func (d *Devices) report(all bool) {
	if d.stopping.Load() {
		return // the next manager says it (warm.go); the machines going away now is not news
	}
	select {
	case <-d.ready:
	default:
		return // the machines are not made yet; the first report follows when they are (startMachines)
	}
	defer d.requestDesktops(all) // a change of computers or of who may count goes with it, after it (presence.go)
	d.reportMu.Lock()
	defer d.reportMu.Unlock()
	st := d.states()
	if d.opts.ProjectState != nil {
		st = d.opts.ProjectState(st)
	}
	b, err := json.Marshal(st)
	if err != nil {
		return
	}
	// When a machine was last seen moves with every session list (the hub sees those itself): not news alone.
	key := stateKey(st)
	if !all && key == d.lastSent {
		return
	}
	if err := d.opts.Hub.Notify(devicewire.EventState, json.RawMessage(b)); err == nil {
		d.lastSent = key
	}
}

// stateKey is a report without what changes all the time (last seen), to tell whether it is news.
func stateKey(st devicewire.States) string {
	for i := range st.Machines {
		st.Machines[i].Machine.LastSeen = time.Time{}
	}
	b, _ := json.Marshal(st)
	return string(b)
}

// reportNow sends the state at once (a node just connected: the hub must have it before devices.connected).
func (d *Devices) reportNow() { d.report(false) }

// states is devices.state's params.
func (d *Devices) states() devicewire.States {
	out := devicewire.States{Machines: []devicewire.State{}}
	for _, m := range d.machinesNow() {
		out.Machines = append(out.Machines, m.state())
	}
	d.fleet.mu.Lock()
	for from, to := range d.fleet.absorbed {
		if out.Absorbed == nil {
			out.Absorbed = map[string]string{}
		}
		out.Absorbed[from.cfg.ID] = to.cfg.ID
	}
	d.fleet.mu.Unlock()
	d.mu.Lock()
	out.OwnList = d.ownHeld
	d.mu.Unlock()
	for _, m := range d.cfgMachines() {
		avail, rtt := m.reachableHere()
		// Its entry too, an absorbed one's included: the hub keeps what each manager has (hub machine_entries.go).
		m.mu.Lock()
		raw := m.raw
		m.mu.Unlock()
		out.Entries = append(out.Entries, devicewire.RecMachine{ID: m.cfg.ID, Cfg: raw, Kind: kindOf(m.cfg), Avail: avail, RTTMS: rtt})
	}
	return out
}

// busUp: the connection to the hub is up now.
func (d *Devices) busUp() bool { return d.opts.Connected == nil || d.opts.Connected() }

// BusUp is told once the connection to the hub is up (after every handshake): the hub gets every machine and every
// session list again (it may have restarted and know nothing), and does its part of every live connection again.
func (d *Devices) BusUp() {
	select { // the machines of the first config first (the hello's is taken before this): their report is the hub's list
	case <-d.ready:
	case <-time.After(10 * time.Second):
	}
	d.report(true)
	d.mu.Lock()
	ctx := d.ctx
	d.mu.Unlock()
	if ctx != nil {
		d.rehook(ctx)
	}
	d.heldStartWakeAll() // held Agent starts waiting for the bus to the hub go now (held_starts.go)
	for _, m := range d.machinesNow() {
		m.mu.Lock()
		list := slices.Clone(m.sessions)
		has := m.online || m.warmLocked(time.Now()) || len(list) > 0
		unknown := list == nil && !m.sessionsListed
		complete := m.currentConnectionListCompleteLocked(time.Now())
		m.mu.Unlock()
		if unknown {
			// No snapshot has arrived on the current connection: nil is unknown, not an empty snapshot.
			// The initial forward or an existing refresh path publishes the real list once a call succeeds.
			continue
		}
		if has {
			if list == nil {
				list = []proto.Session{}
			}
			d.forward(m.cfg.ID, "sessions.changed", sessionEventPayload(list, complete))
		}
	}
}

// maxForward bounds one node message passed on to the hub: the bus takes 64 MiB a line, the wrapper included, and a
// line it cannot take would drop the whole connection. The node's own lines have the same limit, so this only cuts
// the last bytes; what is big on purpose (downloads, uploads, node updates, a port's bytes) comes in pieces of 1 MiB
// at most. A var so tests change it.
var maxForward = 60 << 20

var errTooLarge = &rpc.Error{Code: "too_large", Message: "the node's answer is too large to pass on"}

// forward passes a node's event on to the hub, after the manager took what is its own of it (Options.Event).
func (d *Devices) forward(machine, event string, params any) {
	raw, ok := params.(json.RawMessage)
	if !ok {
		raw, _ = json.Marshal(params)
	}
	if f := d.opts.Event; f != nil && !f(machine, event, raw) {
		return
	}
	if len(raw) > maxForward {
		d.logf("[%s] %s of %d bytes not passed on to the hub: too large", machine, event, len(raw))
		return
	}
	if err := d.opts.Hub.Notify(devicewire.EventNode, devicewire.NodeEvent{MachineID: machine, Event: event, Params: raw}); err != nil &&
		d.busUp() {
		d.logf("[%s] %s to the hub: %v", machine, event, err)
	}
}

// Keep admission refusals distinct from a timeout after the RPC began.
// Both the hub relay and direct manager calls pass these checkpoints.
func markNodePreflight(method string, invoked *bool, result *error) {
	if !*invoked && *result != nil && assistantwire.TracksSessionWrite(method) {
		if re, ok := errors.AsType[*rpc.Error](*result); ok {
			switch re.Code {
			case devicewire.CodeHeld, codeHeldAhead, codeHeldFull:
				return // Preserve the queue's explicit acceptance or refusal.
			}
		}
		*result = rpc.NotSent(*result)
	}
}

// Call is devices.call: a call to a machine's node, coded for the hub (no_device, machine_offline, node_closed;
// the node's own coded errors as they are; held for a session.send that may be, held.go). A read of a computer being
// updated says so instead of waiting (deploy_reads.go).
func (d *Devices) Call(ctx context.Context, p devicewire.NodeCall) (json.RawMessage, error) {
	ctx, settle, refused := d.updatingRead(ctx, p)
	if refused != nil {
		return nil, refused
	}
	out, err := d.callNode(ctx, p)
	if err = settle(err); err != nil {
		return nil, buswire.EncodeDispatchError(err, wireError(err))
	}
	return out, nil
}

// callNode is Call with its errors as they are: a held message's delivery tells what wrote nothing apart (held.go).
func (d *Devices) callNode(ctx context.Context, p devicewire.NodeCall) (_ json.RawMessage, resultErr error) {
	invoked := false
	defer markNodePreflight(p.Method, &invoked, &resultErr)
	if strings.HasPrefix(p.Method, "terminal.output.") {
		return nil, errReservedTerminalOutput
	}
	if reservedOwnerControl(p.Method) {
		return nil, errReservedOwnerControl
	}
	switch p.Method {
	case assistantwire.AgyProfilesAddRPC, assistantwire.AgyProfilesPatchRPC, assistantwire.AgyProfilesDeleteRPC:
		return nil, errReservedOwnerControl
	}
	if p.Method == proto.MethodSessionSendUnseen {
		return nil, &rpc.Error{Code: "forbidden", Message: "session.send_unseen is reserved for held-message delivery"}
	}
	if strings.HasPrefix(p.Method, "session.codex.takeover.") {
		return nil, &rpc.Error{Code: "user_confirmation_required", Message: i18n.Err("codex-takeover.user_only").Error()}
	}
	if strings.HasPrefix(p.Method, "session.claude.takeover.") {
		return nil, &rpc.Error{Code: "user_confirmation_required", Message: i18n.Err("claude-takeover.user_only").Error()}
	}
	if strings.HasPrefix(p.Method, "net.") {
		return nil, errReservedNetMethod
	}
	if p.Method == proto.MethodTelemetrySpans {
		return nil, errReservedTelemetrySpans
	}
	if p.Method == proto.MethodDebugTraceQuery {
		return nil, errReservedDebugTraceQuery
	}
	m := d.machineByID(p.MachineID)
	if m == nil {
		return nil, &rpc.Error{Code: devicewire.CodeNoDevice, Message: fmt.Sprintf("no machine %q", p.MachineID)}
	}
	held := d.heldCallOf(ctx, m, p) // the owner's message to an Agent, kept in order or held for its computer (held.go)
	if held != nil {
		if err := d.holdBehind(ctx, held); err != nil {
			return nil, err
		}
	}
	if p.TimeoutMS > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(p.TimeoutMS)*time.Millisecond)
		defer cancel()
	}
	// The trace and lineage the hub's call carried go on to the node (rpc.CallerTrace / causaltrace).
	var handedTP string
	ctx, handedTP = propagateNodeTrace(ctx)
	d.handedTrace(m.cfg.ID, handedTP) // its node may relay spans of that trace (node_spans.go)
	params := p.Params
	if len(params) == 0 {
		params = json.RawMessage(`{}`)
	}
	if p.Method == "session.send" || p.Method == "session.send_once" {
		var err error
		if p.Method == "session.send" {
			params, err = d.prepareSessionSkills(params)
			if err != nil {
				return nil, err
			}
		}
		if params, err = ownerInputParams(p, params); err != nil {
			return nil, err
		}
	} else if carriesOwnerInput(p.Method) {
		var err error
		params, err = rewriteOwnerInput(params, false)
		if err != nil {
			return nil, err
		}
		if p.Method == "session.interrupt" && trustedHumanInput(p) {
			ctx = context.WithValue(ctx, ownerControlKey{}, p.Method)
		}
	}
	if carriesContentTaint(p.Method) {
		var err error
		if params, err = sanitizeContentTaintParams(p, params); err != nil {
			return nil, err
		}
	}
	if refusesHandoff(p.Method, params) {
		return nil, errHandoffRefused
	}
	var languageErr error
	params, languageErr = d.promptLanguageParams(p.Method, params)
	if languageErr != nil {
		return nil, languageErr
	}
	m.noteWatch(p.Method, params)
	if p.Method == "session.unwatch" && m.follows(params) {
		return json.RawMessage(`{}`), nil // the manager still follows it: the node keeps sending its items
	}
	var receipt, preparation string
	var prepareErr error
	params, receipt, preparation, prepareErr = d.prepareShareCall(ctx, p, params)
	if prepareErr != nil {
		d.observeCreationCall(p, nil, nil, preparation, prepareErr)
		return nil, prepareErr
	}
	if carriesContentTaint(p.Method) {
		var err error
		if params, err = sanitizeContentTaintParams(p, params); err != nil {
			return nil, err
		}
	}
	if refusesHandoff(p.Method, params) { // and on what actually goes (prepareShareCall re-marshals it)
		return nil, errHandoffRefused
	}
	if capErr := d.admitAgentRun(ctx, m.cfg.ID, p.Method, trustedHumanInput(p)); capErr != nil {
		return nil, capErr
	}
	var snapshot *sessionSnapshot
	if p.Method == "sessions.list" {
		snapshot = new(sessionSnapshot)
	}
	modeSID, modeFrom, modeTo, recordMode := m.modeSetFrom(p, params) // the record of mode changes (mode_changes.go)
	var out json.RawMessage
	var err error
	var routeMeta routeWriteMeta
	if p.Method == "session.items" && isBackfillItemsParams(params) {
		release, acqErr := d.acquireBackfillRead(ctx, m)
		if acqErr != nil {
			return nil, acqErr
		}
		defer release()
	} else if isForegroundRelayMethod(p.Method, params) {
		defer d.enterForegroundRead(m)()
	}
	if p.Method == devicewire.MethodPortDial {
		var dial devicewire.PortDial
		if err := json.Unmarshal(params, &dial); err != nil {
			return nil, &rpc.Error{Code: "invalid_params", Message: "port.dial: " + err.Error()}
		}
		dial.StreamVersion = 0
		if p.StreamVersion == devicewire.PortStreamHalfCloseV1 {
			dial.StreamVersion = p.StreamVersion
		}
		invoked = true
		err = m.callWithSnapshot(ctx, p.Method, dial, &out, snapshot)
	} else {
		params, routeMeta, err = m.callWithSessionLane(ctx, p.Method, params, func(callParams json.RawMessage) error {
			invoked = true
			out = nil
			return m.callWithSnapshot(ctx, p.Method, callParams, &out, snapshot)
		})
	}
	if try, ok := ctx.Value(heldDeliveryKey{}).(*heldTry); ok {
		try.called, try.err = invoked, err // a held delivery is judged on this call alone (held.go)
	}
	if err == nil && routeMeta.route.Valid() {
		m.recordRouteWriteSuccess(routeMeta.sessionID, routeMeta.route)
	}
	if recordMode && err == nil {
		m.recordModeSet(p.Actor, modeSID, modeFrom, modeTo, out)
	}
	d.observeCreationCall(p, params, out, preparation, err)
	if err != nil && held != nil && held.hold && heldMayHold(err) {
		// Nothing was written: held until the node is back. Its share receipt waits for that delivery.
		if herr := d.hold(ctx, held); herr != nil {
			return nil, herr
		}
	}
	if heldSettles(ctx, err) {
		d.finishShareCall(ctx, p, params, receipt, out, err)
	}
	m.noteOpened(p.Method, params, err)
	if err != nil {
		return nil, err
	}
	d.observeQuotaCheck(p.Method, out)
	if p.Method == "sessions.list" { // the hub had the node list them again (its agent filters): the manager's list
		var list struct {
			Sessions   []proto.Session `json:"sessions"`
			Incomplete bool            `json:"incomplete"`
		}
		if json.Unmarshal(out, &list) == nil && list.Sessions != nil {
			sessions, accepted := m.acceptSessionsListWithCompleteness(snapshot, list.Sessions, !list.Incomplete, true)
			if accepted && m.hasRouteLeaseAnnotations() {
				if raw, merr := json.Marshal(map[string]any{"sessions": sessions}); merr == nil {
					out = raw
				}
			}
		}
	}
	if p.Method == "node.doctor" || p.Method == "node.doctor.fix" {
		out = m.enrichDoctor(ctx, p.Method, params, out)
	}
	if out == nil {
		out = json.RawMessage(`{}`)
	}
	if len(out) > maxForward {
		return nil, errTooLarge
	}
	return out, nil
}

// isTransportError reports whether err is a raw stream/socket/WebSocket I/O failure whose Go type would be lost
// across the manager–hub bus if left uncoded.
func isTransportError(err error) bool {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, io.ErrClosedPipe) || errors.Is(err, io.ErrShortWrite) ||
		errors.Is(err, net.ErrClosed) || errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNABORTED) {
		return true
	}
	var ne net.Error
	if errors.As(err, &ne) {
		return true
	}
	var ce websocket.CloseError
	return errors.As(err, &ce)
}

// wireError codes an error for the bus: what the hub turns back into its own. What may have reached the node (its
// connection dropped with the call out, the time ran out) is coded apart from what never left (offline or reconnecting).
func wireError(err error) error {
	var re *rpc.Error
	switch {
	case errors.As(err, &re):
		return re
	case errors.Is(err, apierr.ErrReconnecting), errors.Is(err, rpc.ErrSuspended):
		return &rpc.Error{
			Code:    devicewire.CodeNodeReconnecting,
			Message: err.Error(),
			Data:    json.RawMessage(`{"delivered":"none","retryable":true}`),
		}
	case errors.Is(err, rpc.ErrDropped): // the request had gone out (or writing started before the link failed)
		return &rpc.Error{Code: devicewire.CodeNodeClosed, Message: err.Error()}
	case errors.Is(err, rpc.ErrNotSent):
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			return &rpc.Error{Code: devicewire.CodeDeadline, Message: err.Error()}
		case errors.Is(err, context.Canceled):
			return &rpc.Error{Code: devicewire.CodeNodeClosed, Message: err.Error()}
		case errors.Is(err, errOffline), errors.Is(err, rpc.ErrClosed), isTransportError(err):
			return &rpc.Error{Code: devicewire.CodeMachineOffline, Message: err.Error()}
		}
	case errors.Is(err, context.Canceled): // cut short (manager stopping, bus connection going)
		return &rpc.Error{Code: devicewire.CodeNodeClosed, Message: err.Error()}
	case errors.Is(err, errOffline), errors.Is(err, rpc.ErrClosed): // closed before it went out
		return &rpc.Error{Code: devicewire.CodeMachineOffline, Message: err.Error()}
	case errors.Is(err, context.DeadlineExceeded):
		return &rpc.Error{Code: devicewire.CodeDeadline, Message: err.Error()}
	case isTransportError(err):
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			return &rpc.Error{Code: devicewire.CodeDeadline, Message: err.Error()}
		}
		// Any raw transport write/stream failure not marked ErrNotSent may have partially reached the node.
		return &rpc.Error{Code: devicewire.CodeNodeClosed, Message: err.Error()}
	}
	return err
}

// Notify is devices.notify: a one-way event to a machine's node, queued for it (notes.go): the bus's read loop goes
// on at once.
func (d *Devices) Notify(p devicewire.NodeEvent) {
	if p.Event == proto.EventMCPWait {
		var update proto.MCPWaitEvent
		if json.Unmarshal(p.Params, &update) != nil || !proto.ValidMCPWaitCallID(update.CallID) {
			return // correlation is optional, but an invalid id must never consume the machine's note budget
		}
	}
	if strings.HasPrefix(p.Event, "session.codex.takeover.") || strings.HasPrefix(p.Event, "session.claude.takeover.") {
		return
	}
	if hubEventBlocked(p.Event, p.Params) {
		d.logf("[%s] dropped hub %s for reserved tunnel namespace", p.MachineID, p.Event)
		return
	}
	m := d.machineByID(p.MachineID)
	if m == nil {
		return
	}
	params := p.Params
	if len(params) == 0 {
		params = json.RawMessage(`{}`)
	}
	m.noteClosed(p.Event, params)
	m.queueNote(p.Event, params)
}

// Reconnect is devices.reconnect / POST …/reconnect.
func (d *Devices) Reconnect(id string) error {
	m := d.machineByID(id)
	if m == nil {
		return &rpc.Error{Code: devicewire.CodeNoDevice, Message: fmt.Sprintf("no machine %q", id)}
	}
	m.reconnect()
	return nil
}

// List is the machines as the assistant's devices.list has them, and whether each takes calls now.
func (d *Devices) List() []Summary {
	out := []Summary{}
	for _, m := range d.machinesNow() {
		out = append(out, d.summaryOf(m))
	}
	return out
}

// ConnectedNodeIDs lists the nodes with a live transport, including those that have yet to report sessions.
func (d *Devices) ConnectedNodeIDs() []string {
	var ids []string
	for _, m := range d.machinesNow() {
		m.mu.Lock()
		peer, id := m.peer, m.cfg.ID
		m.mu.Unlock()
		if peer != nil {
			if _, live := peer.TransportEpoch(); live {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

// summaryOf is one machine as List has it.
func (d *Devices) summaryOf(m *Machine) Summary {
	m.mu.Lock()
	s := Summary{ID: m.cfg.ID, Name: m.name(), Kind: m.cfg.Kind, SSHHost: m.cfg.SSHHost, Home: m.info.Home,
		HomeReal: m.info.HomeReal, DataDir: m.info.DataDir, Executable: m.info.Executable,
		Online:              m.online || m.warmLocked(time.Now()),
		RepoAdapters:        m.online && m.info.Protocol > 0 && slices.Contains(m.info.Capabilities, nodeproto.RepoAdapters),
		TodoCreationID:      m.online && m.info.Protocol > 0 && slices.Contains(m.info.Capabilities, nodeproto.TodoCreationID),
		BoundaryConstraints: m.online && m.info.Protocol > 0 && slices.Contains(m.info.Capabilities, nodeproto.BoundaryConstraints),
		GoalSync:            m.online && m.info.Protocol > 0 && slices.Contains(m.info.Capabilities, nodeproto.GoalSync)}
	m.mu.Unlock()
	s.Reachable = m.reachable()
	s.HubOwn = d.hubOwn(m)
	return s
}

// hubOwn: one of m's paths is a local entry (Summary.HubOwn).
func (d *Devices) hubOwn(m *Machine) bool {
	return slices.ContainsFunc(d.pathsOf(m), func(p *nodePath) bool { return p.via == "local" })
}

// Summary is List's entry for the machine id names (an entry another one absorbed: that one's), false when List has
// none: the first listed machine with Canonical(id) as its id, found without the summaries of the others (their trust
// reads every path's configuration). The fleet asks for one machine on every list a node sends.
func (d *Devices) Summary(id string) (Summary, bool) {
	m := d.listed(d.Canonical(id))
	if m == nil {
		return Summary{}, false
	}
	return d.summaryOf(m), true
}

// listed is the first of machinesNow with this id, read in place rather than from a copy of the list; nil when none
// has it.
func (d *Devices) listed(id string) *Machine {
	f := &d.fleet
	f.mu.Lock()
	order := f.order // replaced whole by a regroup, never written into
	f.mu.Unlock()
	if order == nil {
		d.mu.Lock()
		defer d.mu.Unlock()
		order = d.entries
	}
	for _, m := range order {
		if m.cfg.ID == id {
			return m
		}
	}
	return nil
}

// View is one machine with what its node said of itself (node.info). Its sessions are not in it: the extensions'
// code looks one up on every node event it takes (each port stream's data, ack and close), and copying every
// machine's list for that was 6.3 MB a lookup at 20 machines of 200 sessions (#3197); FindSession reads them.
type View struct {
	Summary
	Info proto.NodeInfo
}

// Views are the machines with their node.info (the extensions' code reads the computers' OS, programs, capabilities).
func (d *Devices) Views() []View {
	machines := d.machinesNow()
	out := make([]View, 0, len(machines))
	for _, m := range machines {
		m.mu.Lock()
		v := View{Summary: Summary{ID: m.cfg.ID, Name: m.name(), Kind: m.cfg.Kind, SSHHost: m.cfg.SSHHost, Home: m.info.Home,
			DataDir: m.info.DataDir, Online: m.online || m.warmLocked(time.Now())}, Info: m.info}
		m.mu.Unlock()
		v.Reachable = m.reachable()
		out = append(out, v)
	}
	return out
}

// FindSession reports whether match accepts one of the sessions of the machine Views lists as id, as its node listed
// them, stopping at the first it accepts; false when Views lists none. match reads each session in place, under the
// machine's lock: it must not change or keep it, nor call the devices.
func (d *Devices) FindSession(id string, match func(*proto.Session) bool) bool {
	m := d.listed(id)
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.sessions { // by index: a range value copies every (large) session it passes
		if match(&m.sessions[i]) {
			return true
		}
	}
	return false
}

// Relist asks a machine's node for its sessions again and passes the list on (what it leaves out changed: the
// extensions' agent filters).
func (d *Devices) Relist(ctx context.Context, id string) error {
	m := d.machineByID(id)
	if m == nil {
		return ErrNoMachine
	}
	var list struct {
		Sessions   []proto.Session `json:"sessions"`
		Incomplete bool            `json:"incomplete"`
	}
	snapshot := new(sessionSnapshot)
	if err := m.callWithSnapshot(ctx, "sessions.list", json.RawMessage(`{}`), &list, snapshot); err != nil {
		return err
	}
	m.acceptSessionsListWithCompleteness(snapshot, list.Sessions, !list.Incomplete, true)
	return nil
}

// Summary is one machine for the assistant (assistantwire.Device).
type Summary struct {
	ID, Name, Kind, SSHHost, Home, DataDir string
	// HomeReal is Home with its links followed, when the node says it is another path (proto.NodeInfo.HomeReal).
	HomeReal string
	// Executable is the file its node runs from (proto.NodeInfo.Executable), as the node.info its connection began with
	// said: the same for as long as that connection lasts. "" from a node that does not say. The assistant names it to
	// the Agents there without asking the node again (assistant/task_handoff.go, nodeExecutable).
	Executable          string
	Online, Reachable   bool
	RepoAdapters        bool // the online node advertised a local repository adapter
	TodoCreationID      bool
	BoundaryConstraints bool
	GoalSync            bool
	// HubOwn: one of the computer's paths is a local entry, so it is the hub's own computer, whatever kind the entry
	// it is listed under has. A link entry whose node reports the local node's machine_uid is merged into the same
	// computer ("Multiple paths to one computer", docs/server/mesh.md), and is listed under its kind when hub.json
	// names it first (#36529).
	HubOwn bool
}

// Shown is how a machine's sessions are shown now, for a reader that takes them as the computer's word (the assistant's
// direction sessions). Listed: the list is one its node gave, on this connection or kept from before it (nil and none
// given on this connection is not known, as report has it). Until: until when the machine is shown as before while
// its node is away (the reconnect grace, a warm start after a restart, a resident's reload); zero when it is not.
type Shown struct {
	// Generation is an opaque, process-local identity. It changes when a
	// new connection takes over even if the wall clock has not advanced.
	Generation *byte `json:"-"`
	Listed     bool
	Until      time.Time
}

// Shown is machine id's Shown; false when there is no such machine.
func (d *Devices) Shown(id string) (Shown, bool) {
	m := d.machineByID(id)
	if m == nil {
		return Shown{}, false
	}
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	s := Shown{Listed: m.sessions != nil || m.sessionsListed, Generation: m.sessionGeneration}
	if m.warmLocked(now) {
		s.Until = m.warmUntil
	}
	if now.Before(m.reloadUntil) && m.reloadUntil.After(s.Until) {
		s.Until = m.reloadUntil
	}
	return s, true
}

// CurrentConnectionListed reports whether id has a live node connection outside
// warm/reload grace that has completed at least one sessions.list on this
// connection (never satisfied by a retained pre-reconnect snapshot).
func (d *Devices) CurrentConnectionListed(id string) bool {
	m := d.machineByID(id)
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.currentConnectionListedLocked(time.Now())
}

// CurrentConnectionListComplete reports whether id has a live node connection
// outside warm/reload grace whose initial sessions.list succeeded and whose
// latest accepted session list is complete.
func (d *Devices) CurrentConnectionListComplete(id string) bool {
	m := d.machineByID(id)
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.currentConnectionListCompleteLocked(time.Now())
}

// Has reports whether id is one of the machines (an entry another one absorbed included).
func (d *Devices) Has(id string) bool { return d.machineByID(id) != nil }

// NodeAnnounced reports whether machine id's node is connected and announced capability in its handshake, never
// assumed for an older node: the assistant checks secret_env before it shows a hand-off card.
func (d *Devices) NodeAnnounced(id, capability string) bool {
	m := d.machineByID(id)
	if m == nil {
		return false
	}
	m.mu.Lock()
	info, connected := m.info, m.peer != nil
	m.mu.Unlock()
	return connected && info.Protocol > 0 && slices.Contains(info.Capabilities, capability)
}

// CallNode is a call to a machine's node from the manager itself (the assistant's device.call): errors as the
// hub's were (apierr.ErrOffline, rpc.ErrClosed, the node's *rpc.Error).
func (d *Devices) CallNode(ctx context.Context, id, method string, params json.RawMessage) (_ json.RawMessage, resultErr error) {
	invoked := false
	defer markNodePreflight(method, &invoked, &resultErr)
	if strings.HasPrefix(method, "terminal.output.") {
		return nil, errReservedTerminalOutput
	}
	if reservedOwnerControl(method) {
		return nil, errReservedOwnerControl
	}
	if strings.HasPrefix(method, "net.") {
		return nil, errReservedNetMethod
	}
	if method == proto.MethodDebugTraceQuery {
		return nil, errReservedDebugTraceQuery
	}
	m := d.machineByID(id)
	if m == nil {
		return nil, ErrNoMachine
	}
	if len(params) == 0 {
		params = json.RawMessage(`{}`)
	}
	if carriesOwnerInput(method) {
		var err error
		params, err = rewriteOwnerInput(params, method == "session.send" && devicewire.IsOwnerAnswer(ctx))
		if err != nil {
			return nil, err
		}
		if method == "codex.answer" && devicewire.IsOwnerAnswer(ctx) {
			ctx = context.WithValue(ctx, ownerControlKey{}, method)
		}
	}
	if carriesContentTaint(method) {
		var err error
		if params, err = sanitizeContentTaintParams(devicewire.NodeCall{Method: method, ContentTaintAttested: true}, params); err != nil {
			return nil, err
		}
	}
	var languageErr error
	params, languageErr = d.promptLanguageParams(method, params)
	if languageErr != nil {
		return nil, languageErr
	}
	var shareNC *devicewire.NodeCall
	var sharePrep string
	if devicewire.IsSessionStart(method) && d.NodeAnnounced(m.cfg.ID, nodeproto.TodoCreationID) {
		nc := devicewire.NodeCall{
			MachineID:            m.cfg.ID,
			Method:               method,
			Params:               params,
			Caller:               &devicewire.Caller{Kind: devicewire.CallerKindSystem},
			AllowTodoCreationID:  true,
			ContentTaintAttested: true,
		}
		if del, ok := devicewire.ShareDelegationOf(ctx); ok &&
			d.shareDB() != nil && d.opts.Hub != nil &&
			d.NodeAnnounced(m.cfg.ID, devicewire.CreationCapability) {
			if _, authOK := d.currentShareAuthority(m.cfg.ID); authOK && !paramsHaveResume(params) {
				vctx, vcancel := context.WithTimeout(ctx, 5*time.Second)
				res, verr := buswire.Call(vctx, d.opts.Hub, devicewire.ShareVerifyDelegationMethod, devicewire.ShareVerifyDelegationParams{
					MachineID:  wireids.MachineID(m.cfg.ID),
					Delegation: del,
				})
				vcancel()
				if verr == nil && res.Verified &&
					res.Caller.Kind == devicewire.CallerKindDevice &&
					res.Caller.OwnerSubject != "" &&
					res.Authority.Machine == m.cfg.ID &&
					res.Mode.Valid() {
					caller := res.Caller
					authority := res.Authority
					nc.Caller = &caller
					nc.Authority = &authority
					nc.ShareMode = res.Mode
					nc.Submission = nil
				}
			}
		}
		var prepareErr error
		params, _, sharePrep, prepareErr = d.prepareShareCall(ctx, nc, params)
		if prepareErr != nil {
			d.observeCreationCall(nc, nil, nil, sharePrep, prepareErr)
			return nil, prepareErr
		}
		shareNC = &nc
	}
	if capErr := d.admitAgentRun(ctx, m.cfg.ID, method, devicewire.IsOwnerAnswer(ctx)); capErr != nil {
		return nil, capErr
	}
	actor := devicewire.ModeActorOf(ctx)
	sid, from, to, record := m.modeSetFrom(devicewire.NodeCall{Method: method, Actor: actor}, params)
	if method == "session.items" && isBackfillItemsParams(params) {
		release, err := d.acquireBackfillRead(ctx, m)
		if err != nil {
			return nil, err
		}
		defer release()
	} else if isForegroundCallNodeRead(method, params) {
		defer d.enterForegroundRead(m)()
	}
	ctx, handedTP := propagateNodeTrace(ctx)
	d.handedTrace(m.cfg.ID, handedTP)
	var out json.RawMessage
	_, routeMeta, err := m.callWithSessionLane(ctx, method, params, func(callParams json.RawMessage) error {
		invoked = true
		out = nil
		return m.call(ctx, method, callParams, &out)
	})
	if shareNC != nil {
		d.observeCreationCall(*shareNC, params, out, sharePrep, err)
	}
	if err != nil {
		return nil, err
	}
	if routeMeta.route.Valid() {
		m.recordRouteWriteSuccess(routeMeta.sessionID, routeMeta.route)
	}
	if record {
		m.recordModeSet(actor, sid, from, to, out)
	}
	d.observeQuotaCheck(method, out)
	if method == "node.doctor" || method == "node.doctor.fix" {
		out = m.enrichDoctor(ctx, method, params, out)
	}
	return out, nil
}

// Both a direct check and one relayed by the hub can publish a new snapshot on this manager's node.
func (d *Devices) observeQuotaCheck(method string, out json.RawMessage) {
	if method != assistantwire.DeviceLaunchersCheck {
		return
	}
	var check proto.LauncherCheck
	if json.Unmarshal(out, &check) == nil && check.QuotaRefreshed {
		d.usageWin.invalidateQuota()
	}
}

// ErrNoMachine: no machine has the id.
var ErrNoMachine = errors.New("no such machine")

// Session is one session as its node listed it.
func (d *Devices) Session(id, session string) (proto.Session, bool) {
	m := d.machineByID(id)
	if m == nil {
		return proto.Session{}, false
	}
	return m.session(session)
}

// Watched says whether the hub watches a machine's session for its apps (session.watch): an app has it open.
func (d *Devices) Watched(id, session string) bool {
	m := d.machineByID(id)
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.watched[session]
}

// Sessions are a machine's sessions as its node listed them; false when there is no such machine.
func (d *Devices) Sessions(id string) ([]proto.Session, bool) {
	m := d.machineByID(id)
	if m == nil {
		return nil, false
	}
	return m.sessionList(), true
}

// SessionDeltaSince returns the merged SessionDelta since sinceRev for machine id; false when no such machine exists.
func (d *Devices) SessionDeltaSince(id string, sinceRev uint64) (SessionDelta, bool) {
	m := d.machineByID(id)
	if m == nil {
		return NewFullSessionDelta(0), false
	}
	return m.sessionDeltaSince(sinceRev), true
}

// SessionsSnapshot returns machine id's sessions together with whether that exact snapshot
// is complete enough to prune absent state marks, read under the same machine lock.
func (d *Devices) SessionsSnapshot(id string) ([]proto.Session, bool, bool) {
	m := d.machineByID(id)
	if m == nil {
		return nil, false, false
	}
	list, complete := m.sessionListSnapshot(time.Now())
	return list, true, complete
}

// AppendSessions is Sessions appended to dst, the rows copied under the machine's lock; false, and dst as it came,
// when there is no such machine. A reader that copies the same machine's list again and again passes its last copy
// as dst[:0] and keeps one array, allocating only when the list outgrew it.
func (d *Devices) AppendSessions(dst []proto.Session, id string) ([]proto.Session, bool) {
	m := d.machineByID(id)
	if m == nil {
		return dst, false
	}
	return m.appendSessions(dst), true
}

// AppendSessionsSnapshot appends machine id's sessions to dst and returns whether that exact
// snapshot is complete enough to prune absent state marks, read under the same machine lock.
func (d *Devices) AppendSessionsSnapshot(dst []proto.Session, id string) ([]proto.Session, bool, bool) {
	m := d.machineByID(id)
	if m == nil {
		return dst, false, false
	}
	list, complete := m.appendSessionListSnapshot(dst, time.Now())
	return list, true, complete
}

// AppendSessionsSnapshotState appends machine id's sessions to dst and returns whether that exact
// snapshot was supplied by the current live connection outside warm/reload grace (listed) and
// whether it is complete enough to prune absent state marks (complete), read under one machine lock.
func (d *Devices) AppendSessionsSnapshotState(dst []proto.Session, id string) ([]proto.Session, bool, bool, bool) {
	m := d.machineByID(id)
	if m == nil {
		return dst, false, false, false
	}
	list, listed, complete := m.appendSessionListState(dst, time.Now())
	return list, true, listed, complete
}

// SessionsWhere are those of a machine's sessions keep accepts, copied out without the rest; false when there is no
// such machine. keep reads each session in place, under the machine's lock: it must not change or keep it, nor call
// the devices.
func (d *Devices) SessionsWhere(id string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	m := d.machineByID(id)
	if m == nil {
		return nil, false
	}
	return m.sessionsWhere(keep), true
}

// Canonical is the id of the machine id names (an entry another one absorbed: that one's); id itself when there is
// none.
func (d *Devices) Canonical(id string) string {
	if m := d.machineByID(id); m != nil {
		return m.cfg.ID
	}
	return id
}

// PhysicalAliases returns the configured identities currently naming the same
// computer. It reads the fleet directly, before projected transport identities.
func (d *Devices) PhysicalAliases(id string) []string {
	m := d.machineByID(id)
	if m == nil {
		return []string{id}
	}
	out := []string{id, m.cfg.ID}
	d.fleet.mu.Lock()
	for from, to := range d.fleet.absorbed {
		if to == m {
			out = append(out, from.cfg.ID)
		}
	}
	d.fleet.mu.Unlock()
	for from := range d.opts.MachineAliases {
		if d.machineByID(from) == m {
			out = append(out, from)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// ConnectedAt is when the machine's node's current connection began (zero: none).
func (d *Devices) ConnectedAt(id string) time.Time {
	m := d.machineByID(id)
	if m == nil {
		return time.Time{}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.connectedAt
}

// follows: the session params names is one the manager follows itself.
func (m *Machine) follows(params json.RawMessage) bool {
	var p struct {
		SessionID string `json:"session_id"`
	}
	if json.Unmarshal(params, &p) != nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.followed[p.SessionID]
}

// Follow has the manager follow a session itself (on: its items and the text it writes come to the manager as they
// are made, a channel's turn) or stop: the node watches it while the hub or the manager does.
func (d *Devices) Follow(ctx context.Context, machine, session string, on bool) error {
	m := d.machineByID(machine)
	if m == nil {
		return ErrNoMachine
	}
	m.mu.Lock()
	if m.followed == nil {
		m.followed = map[string]bool{}
	}
	had, hub, unsettled := m.followed[session], m.watched[session], m.unsettled[session]
	since := m.lastSeq[session]
	// The mark is what the manager wants, whatever the node answers: a new connection watches every followed session
	// again (conn.go), so a follow that failed while the node was away is still repaired there.
	if on {
		m.followed[session] = true
	} else {
		delete(m.followed, session)
		m.forgetSeqLocked(session)
	}
	m.mu.Unlock()
	var err error
	switch {
	case on && (!had || unsettled) && !hub:
		err = m.call(ctx, "session.watch", map[string]any{"session_id": session, "since_seq": since}, nil)
	case !on && (had || unsettled) && !hub:
		err = m.call(ctx, "session.unwatch", map[string]any{"session_id": session}, nil)
	default:
		return nil
	}
	m.settleFollow(session, on, err)
	return err
}

// settleFollow notes whether the node took Follow's watch / unwatch: one it did not take is unsettled, and the next
// Follow of the session asks the node again even when the mark already says so. A later Follow that changed the mark
// meanwhile settles it itself.
func (m *Machine) settleFollow(session string, on bool, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.followed[session] != on {
		return
	}
	if err == nil {
		delete(m.unsettled, session)
		return
	}
	if m.unsettled == nil {
		m.unsettled = map[string]bool{}
	}
	m.unsettled[session] = true
}

// wrapped preserves a catalog message and its cause, including node RPC codes used for retries.
type wrapped struct {
	message error
	err     error
}

func (w *wrapped) Error() string   { return w.message.Error() }
func (w *wrapped) Unwrap() []error { return []error{w.message, w.err} }

func explain(message, err error) error { return &wrapped{message: message, err: err} }

// A hand-off is the manager's own, after its card (CallNode, in this process): never the hub's or another manager's
// to ask for (Devices.Call), so nobody else can stage values or start an Agent with them.
var errHandoffRefused = &rpc.Error{Code: devicewire.CodeHandoffRefused, Message: "secret hand-offs are made only by the manager that connects this computer"}

// refusesHandoff: a hub-relayed call that would stage values or start with a ticket.
func refusesHandoff(method string, params json.RawMessage) bool {
	return method == proto.MethodSecretStage || devicewire.IsSessionStart(method) && startHasSecretTicket(params)
}

// ReportState republishes manager-owned transport aliases after a routing change.
func (d *Devices) ReportState() { d.report(true) }
