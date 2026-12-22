package devices

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/update"
)

var errOffline = apierr.ErrOffline

// MachineConfig is what the manager reads of a hub.json machines[] entry (the hub has the rest: launchers, Codex).
type MachineConfig struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Trust is a retired legacy hub.json field ("personal" / "work"); kept so existing configs unmarshal cleanly and are
	// treated as ordinary personal computers.
	Trust string `json:"trust,omitempty"`
	// Kind: local | service (the manager dials the computer's connector, service.go) | link (the computer's
	// Persona Link dials the hub, which relays it here, link.go) | ssh | tailcat (tailcat only, no ssh).
	Kind    string `json:"kind"`
	SSHHost string `json:"ssh_host,omitempty"`
	// Address is a service computer's connector, host:port; Proxy an optional socks5://host:port to dial it through.
	Address     string `json:"address,omitempty"`
	Proxy       string `json:"proxy,omitempty"`
	TailcatAddr string `json:"tailcat_addr,omitempty"`
	Icon        string `json:"icon,omitempty"`
	// RemoteBin is the personad path on the remote machine (default ~/.persona/bin/personad).
	RemoteBin        string   `json:"remote_bin,omitempty"`
	ClaudeConfigDirs []string `json:"claude_config_dirs,omitempty"`
	// CodexHomes are the Codex home directories hub.json names for the machine (hub/config.go); the Codex directory
	// list shows them (codexdirs.go).
	CodexHomes       []string `json:"codex_homes,omitempty"`
	Botmux           *bool    `json:"botmux,omitempty"`
	HerdrAutostart   *bool    `json:"herdr_autostart,omitempty"`
	HerdrAutoinstall bool     `json:"herdr_autoinstall,omitempty"`
	ClaudeStartDir   string   `json:"claude_start_dir,omitempty"`

	PersonaStartedSessionsOnly bool `json:"persona_started_sessions_only,omitempty"`
	// InboxDir is the receive folder transfers put files in (hub/config.go, docs/protocol/file-transfer.md).
	InboxDir string `json:"inbox_dir,omitempty"`
	// ClaudeGlobalHooks: the node puts report-only hooks into its default claude config directory (hub/config.go).
	ClaudeGlobalHooks bool `json:"claude_global_hooks,omitempty"`
	// UsageWindows false: the node does not read the agents' subscription rate-limit windows (hub/config.go, #2432).
	UsageWindows *bool `json:"usage_windows,omitempty"`
	// ExtraPath are directories in front of the node's PATH (hub/config.go, #10127).
	ExtraPath []string `json:"extra_path,omitempty"`
}

// Machine is the manager's connection to one node: a local subprocess, `ssh host personad node --stdio`, a tailcat
// connection to its resident node, a stream on the Persona Link it keeps to the hub (kind link, link.go), a
// connector's stream (kind service), or a stream through a member hub (a derived machine).
type Machine struct {
	callCount atomic.Uint64 // calls that worked, for sampling their log lines (calllog.go)
	// callLogMu guards offlineLogged, offlineSkipped and refusalLog, which track log times and skipped counts.
	callLogMu      sync.Mutex
	offlineLogged  time.Time
	offlineSkipped int
	refusalLog     map[string]callRefusal
	cfg            MachineConfig
	// named is what the computer is called now: cfg.Name until the hub renames it, which changes nothing else of the
	// running machine (startMachines); read through name().
	named atomic.Pointer[string]
	raw   json.RawMessage // the entry as the hub gave it (for a derived machine, the member's)
	d     *Devices
	ctx   context.Context
	stop  context.CancelFunc

	spooled     spoolSeen        // spool_ids of what a resident node replayed (spooldedupe.go)
	readSched   readPriorityGate // per-machine foreground read/watch priority over bulk backfill
	capManifest capManifestState // cached read-only capability manifest (capability_manifest.go)

	mu   sync.Mutex
	peer *rpc.Peer
	info proto.NodeInfo
	// pingPeer is the connection measureNodes' last ping went on, pingMisses how many pings in a row it left
	// unanswered there, pingJudged when the last of them was counted (paths_view.go).
	pingPeer   *rpc.Peer
	pingMisses int
	pingJudged time.Time
	// online: shown online (its node answered on the current connection, or warm); connectedAt: when the node's
	// current connection began.
	online      bool
	connectedAt time.Time
	// launchersReady closes after this peer's initial launcher configuration, before its first session list.
	launchersReady <-chan struct{}
	// warmUntil, warmed: shown as before a restart until then, while its node reconnects (warm.go); warmed is closed
	// when that ends.
	warmUntil time.Time
	warmed    chan struct{}
	err       string
	// dialErrAt: when err last said why connecting failed (markOffline, noPath), not why a connection ended.
	dialErrAt           time.Time
	lastSeen            time.Time
	sessions            []proto.Session
	sessionsListed      bool                     // the current connection has really supplied a snapshot, successful empty ones included
	initialListDone     bool                     // at least one sessions.list RPC succeeded on the current connection
	sessionsComplete    bool                     // the latest accepted session list itself is complete (combined with initialListDone on read)
	sessionGeneration   *byte                    // unique identity of the installed node connection, under mu
	sessionsReady       chan struct{}            // closed once the current connection's first sessions.list has been handled
	lists               proto.SessionListDecoder // decodes the node's lists, only the sessions whose bytes changed (onEvent)
	listBase            listBase                 // the node's last list as it wrote it: what its sessions.patch applies to
	sessionRevision     uint64                   // advanced by sessions.changed, independent of node transcript revisions
	sessionListSeq      uint64                   // allocated in sessions.list request order
	appliedListSeq      uint64                   // greatest request sequence accepted into sessions
	sessionsUnforwarded bool                     // an accepted sessions.list response still needs a forwarding pass
	// sessionsEventMu serializes sessions.list response and sessions.changed cache application and forwarding.
	sessionsEventMu sync.Mutex
	watched         map[string]bool // sessions the hub watches (session.watch): watched again on a new connection
	followed        map[string]bool // sessions the manager itself follows (Follow: a channel's turn): watched as well
	lastSeq         map[string]int  // session id -> highest item seq seen
	// unsettled: sessions whose last Follow the node did not take (the next Follow asks it again; a new connection
	// settles them).
	unsettled map[string]bool
	kick      chan struct{}
	// deploying: the manager is sending this machine the hub's node build (deploy.go); deployErr: why the last try
	// failed. deployRun ties each waiter to one run's outcome, including one the card does not retain.
	deploying            bool
	deployErr            string
	deployFailedInstance proto.NodeInstanceID
	deployPhase          string
	deploySource         string
	deployVersion        string
	deployRun            *deployRun
	deployIdleHeld       bool // an automatic update found the node busy and waits: the fleet update goes on to the others
	deployWatch          *nodeDeployWatch
	switching            switchingQueue // bounded session.send queue during switching handover window (deploy_rpc.go)
	updateHandoff        bool           // grace expired while waiting for idle: no new headless turns until the update settles
	// deployIdleSkip: set while an automatic update of a node that cannot hand over waits for its machine to be idle
	// (deploy.go waitAutoDeployIdle); a manual Redeploy closes it, and the run goes on at once.
	deployIdleSkip chan struct{}
	// deployNotice: the last target a failed automatic update was told to the owner for (deploy_notice.go), under its
	// own lock: deciding reads and writes the Store.
	deployNotice deployNoticeState
	// via is how the connection runs (local | ssh | tailcat | link | service | hub), path how tailcat's packets go.
	via, path                  string
	directFailed, switchedBack time.Time
	flaps                      int
	timings                    tailcatTimings
	deployRetry                time.Duration // how long a node update waits before asking a busy node again (tests: shorter)
	deployIdleCheckTimeout     time.Duration // per-probe sessions.list timeout while waiting for idle (deploy_idle.go; tests: shorter)
	deployIdleLogEvery         time.Duration // how often at most the wait for idle logs a change of what holds it (deploy_idle.go)
	reconnectGrace             time.Duration // shown as it was this long after its node disconnected (warm.go; tests: shorter)
	reloadUntil                time.Time     // a resident announced exec; never extends display/reconnect grace
	storeWait                  time.Duration // how long a node event waits on the store (nodeStoreWait; tests: shorter)
	// stateWriterOnce/stateWriter move state.put Store writes onto one ordered writer goroutine per Machine
	// (machine_state_writer.go), so a stalled Store cannot hold the node's rpc read loop.
	stateWriterOnce sync.Once
	stateWriter     *nodeStateWriter
	stateWriterMu   sync.Mutex // guards stateWriter for state.load, which reads it off the read loop
	// claudeDirsWriterOnce/claudeDirsWriter coalesce claude.dirs writes behind a dirty-bit backoff worker.
	claudeDirsWriterOnce sync.Once
	claudeDirsWriter     *claudeDirsWriter
	claudeDirsWriterMu   sync.Mutex
	// connEpoch advances on every m.serve connection to fence stale metrics and versioned state puts.
	connEpoch atomic.Uint64
	// eventQueueOnce/eventQueue move all non-stream node events off Peer.Serve's read loop onto one
	// ordered worker goroutine per Machine (machine_event_queue.go, #18578).
	eventQueueOnce  sync.Once
	eventQueue      *machineEventQueue
	eventQueueMu    sync.Mutex // guards eventQueue for state.load's flush barrier
	engineMu        sync.Mutex
	configureMu     sync.Mutex // orders relayed node.configure calls with the hub's part of the handshake
	personaFilterMu sync.Mutex // orders live node.configure updates with full handoffs
	// personaFilterCounts is the node's latest sessions.list accounting of the Persona-only filter
	// (total/shown/hidden). It is a lock-free atomic pointer so the filter GET never waits on the
	// personaFilterMu RPC ordering lock; it is cleared when a connection ends or a new one starts.
	personaFilterCounts atomic.Pointer[devicewire.PersonaFilterCounts]
	// countsMu guards the stale-while-revalidate metadata below (separate from personaFilterMu).
	countsMu             sync.Mutex
	countsAt             time.Time // when personaFilterCounts was last populated
	countRefreshInFlight bool      // one coalesced background sessions.list refresh per machine
	// eventRetire admits an ordinary event callback or retires its connection; never lets a retired event follow the replacement.
	eventRetire sync.Mutex
	link        *mgrLink      // kind link: the link Persona Link keeps open, nil while there is none
	linkDown    error         // why the last link went away
	linkUp      chan struct{} // a link arrived
	// presence: what its Persona Link last said about the user (presence.go).
	presence *presence
	// routeLeases holds soft multi-route write leases and owner pins for this computer (route_leases.go, #12604).
	routeLeases    routeLeaseState
	routeNow       func() time.Time  // injectable clock for route lease hold-down tests; nil uses time.Now
	routeHold      time.Duration     // injectable hold-down for tests; 0 uses defaultRouteSwitchHold
	sessionAliases map[string]string // session alias -> canonical SessionID from listed rows (#12604); guarded by m.mu
	lanes          sessionLanes      // per-session message/control/lifecycle write lanes (session_lanes.go, #12604)
	// herdrAsked: when the node last said whether herdr's server answers (herdr.go, its row).
	herdrAsked time.Time
	// herdrInstall: what the node last said of installing herdr (herdr.go).
	herdrInstall struct {
		installing bool
		err        string
	}
	// first is closed once the first try to connect ended (the node answered, or it did not): until then, right after
	// the manager started, a call waits for it instead of failing at once (firstWait).
	first     chan struct{}
	firstOnce sync.Once
	// pending counts the node's questions waiting on the phone (interaction.create): no switching paths meanwhile.
	pending int
	// notes are the hub's one-way events waiting for the node, bulkNotes a forwarded port's bytes (notes.go; their own
	// locks, not m.mu).
	notes, bulkNotes nodeNotes
	noteBytes        atomic.Int64 // what both hold together (maxNoteBytes)
	// frameFails are when recent connections ended on malformed frames; lanesOffUntil, until when lanes are not asked
	// for (conn.go noteFrameFailure). Under mu.
	frameFails    []time.Time
	lanesOffUntil time.Time
	// resumes counts this computer's dropped connections that could resume, and how they ended (resume.go). Under mu.
	resumes resumeCounts
	// opened is what the hub has open on the node through the bus connection of the moment (hubopen.go).
	opened hubOpened
	// netExposed is the last loopback port list reported by the node for tunnels (net_policy.go), ascending;
	// netExposedRev guards against a stale initial net.exposed reply overwriting a newer event. Under mu.
	netExposed    []int
	netExposedRev uint64
	// claudeDirsMu serializes the read-modify-writes of the remembered and blocked Claude config dirs (claudedirs.go).
	claudeDirsMu sync.Mutex
	// hiddenDirs is the machine's hidden Agent folders, cached (agentdirs.go).
	hiddenDirs hiddenDirsCache
	// herdrSessionsBlocked is the machine's blocked named herdr sessions, cached (herdrsessions.go).
	herdrSessionsBlocked herdrSessionsCache
	// nodeCmd replaces the node command (tests).
	nodeCmd func(context.Context) *exec.Cmd
	// localNote is why the last start of a local node passed a program beside it over (localNode), said once until it
	// changes.
	localNote string
	// dialTailcat replaces dialing the node over tailcat, probeDirect checking that ssh works (tests).
	dialTailcat func(context.Context) (net.Conn, error)
	probeDirect func(context.Context) error
	// dialNode replaces every way to the node with a connection to an in-process one (tests).
	dialNode func(context.Context) (net.Conn, error)

	derived   bool
	active    *nodePath
	transport string
	routeRev  uint64 // the serving connection's route generation, for late probes and callbacks
	uid       string
	next      *nodeConn
	liveConns map[*nodeConn]struct{}
	parked    string
	svc       serviceState
	// attWake wakes a service machine's sender of the "Needs you" summary (attentionLoop); one wake waits at most.
	attWake chan struct{}
}

func newMachine(d *Devices, cfg MachineConfig) *Machine {
	m := &Machine{cfg: cfg, d: d, watched: map[string]bool{}, lastSeq: map[string]int{}, kick: make(chan struct{}, 1),
		timings: defaultTailcatTimings, deployRetry: 2 * time.Second, deployIdleLogEvery: deployIdleLogEvery, reconnectGrace: reconnectGrace,
		linkUp: make(chan struct{}, 1), first: make(chan struct{}), attWake: make(chan struct{}, 1), storeWait: nodeStoreWait}
	if d != nil {
		if floor := d.metrics.activeEpochOf(cfg.ID); floor > 0 {
			m.connEpoch.Store(floor)
		}
	}
	m.setName(cfg.Name)
	if dial := d.opts.DialNode; dial != nil {
		m.dialNode = dial(cfg.ID)
	}
	switch cfg.Kind {
	case kindLink:
		m.err = "waiting for Persona Link"
	case kindService:
		m.err = "waiting for the connector"
	}
	return m
}

// advanceConnEpoch raises connEpoch to at least floor so a replacement Machine starts
// strictly ahead of any previously observed connection epoch for the same machine ID.
func (m *Machine) advanceConnEpoch(floor uint64) {
	for {
		cur := m.connEpoch.Load()
		if cur >= floor {
			return
		}
		if m.connEpoch.CompareAndSwap(cur, floor) {
			return
		}
	}
}

// sameConfig: a and b are the same entry but perhaps for the name, which a running machine takes as it is (rename).
func sameConfig(a, b MachineConfig) bool {
	a.Name, b.Name = "", ""
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// name is what the computer is called now: as its entry last named it (renamed or not), else its id.
func (m *Machine) name() string {
	if n := m.named.Load(); n != nil {
		return *n
	}
	return cmp.Or(m.cfg.Name, m.cfg.ID)
}

// setName renames the computer ("": its id); true when that changed its name.
func (m *Machine) setName(name string) bool {
	name = cmp.Or(name, m.cfg.ID)
	if old := m.named.Load(); old != nil && *old == name {
		return false
	}
	m.named.Store(&name)
	return true
}

// snapshot is the machine as the apps get it, but for what the hub adds (computer, browser).
func (m *Machine) snapshot() proto.Machine {
	d := m.d
	engine := d.engineOf(m.cfg.ID) // before m.mu: it may read settings
	choice := d.engineChoiceOf(m.cfg.ID)
	info, online, deploying := m.linkSwitchFacts()
	// Switching to Persona Link (link_switch.go): before m.mu, as it reads the hub's handover.
	linkSwitch := d.linkSwitchView(m, info, online, deploying)
	// The build its platform resolves to (packages.go: the hub's own, or the newest release this manager drives), and
	// why none can be sent; before m.mu, as they read the hub's handover.
	version, pinned, noPackage := d.hubVersion(), false, error(nil)
	// A local stdio process uses the manager's binary. Its resident relay,
	// when present, can run a separate build and needs package lookup.
	if m.cfg.Kind != "local" || info.NodeUpdate && nodeHas(info, nodeproto.NodeUpdate) {
		version, pinned = d.nodeTargetInfo(info)
		noPackage = d.packageBlocked(info)
	}
	clipboardOn := d.clipboardOn(m.cfg.ID)
	fileTransferOn := d.fileTransferOn(m.cfg.ID)
	orcaChats := orcaChatStartsField(choice, d.orcaChatStartsOn(m.cfg.ID))
	m.mu.Lock()
	defer m.mu.Unlock()
	engines := []proto.Engine{} // what the node found: none while offline
	warm := m.warmLocked(time.Now())
	var suggested *proto.EngineChoice
	if m.online || warm {
		engines = append(engines, m.info.Engines...)
		if len(engines) > 0 {
			s := proto.SuggestEngineHosts(engines)
			suggested = &s
		}
	}
	// A node without sets runs the single engine; say so when that is not the set chosen (docs/protocol/protocol.md "Engines").
	setsUnsupported := (m.online || warm) && m.info.EngineHosts == nil && !proto.LegacyExpresses(choice)
	icon := m.cfg.Icon
	if icon == "" {
		icon = "laptop"
	}
	blocked := m.canDeployLocked()
	if blocked == nil && linkSwitch != nil && linkSwitch.Reason == proto.LinkSwitchReasonInProgress {
		blocked = errLinkSwitchDeploy
	}
	onlyPackage := blocked == nil && noPackage != nil // the node could take an update; the hub has none for it
	if blocked == nil {
		blocked = noPackage
	}
	canDeploy, deployReason := blocked == nil, ""
	if blocked != nil {
		deployReason = blocked.Error()
	}
	// A failed update is moot once the node runs the hub's own build (it was updated by hand, or the try that failed
	// was made while the machine was away): the card would keep "Last deploy failed" until another deploy (#2868).
	deployErr := m.deployErr
	incompatible := ""
	if m.online {
		incompatible = compatOf(m.info).Incompatible
	}
	sameFailedInstance := m.deployFailedInstance != "" && m.info.Instance.Valid() && m.info.Instance.ID == m.deployFailedInstance
	if m.online && version != "" && m.info.Version == version && !sameFailedInstance {
		deployErr = ""
	}
	var updateManagedBy proto.UpdateManagedBy
	if (m.online || warm) && isMacBundleManaged(m.info) {
		updateManagedBy = cmp.Or(m.info.UpdateManagedBy, proto.UpdateManagedByPersonaLinkApp)
	}
	var link *proto.MachineLink
	if m.link != nil {
		link = m.link.info()
	}
	source := m.deploySource
	if m.deployVersion != version || !m.deploying && m.info.Version != m.deployVersion && deployErr == "" {
		source = ""
	}
	return proto.Machine{
		ID: m.cfg.ID, Name: m.name(), Kind: m.cfg.Kind, Icon: icon, SSHHost: m.cfg.SSHHost, Online: m.online || warm, Error: m.err,
		Hostname: m.info.Hostname, OS: m.info.OS, Arch: m.info.Arch, Home: m.info.Home,
		HerdrVersion: m.info.HerdrVersion, ClaudeVersion: m.info.ClaudeVersion, LastSeen: m.lastSeen,
		NodeVersion: m.info.Version, NodeMismatch: m.online && nodeMismatch(version, m.info),
		NodePinned:   m.online && pinned,
		NodeProtocol: m.info.Protocol, NodeIncompatible: incompatible,
		SessionClear: proto.SessionClearSupportOf(m.online && m.peer != nil && incompatible == "" && nodeHas(m.info, nodeproto.SessionClear)),
		Deploying:    m.deploying, DeployError: deployErr,
		DeploySource: source, CanDeploy: &canDeploy, DeployReason: deployReason, DeployNoPackage: onlyPackage, DeployPhase: m.deployPhase,
		UpdateManagedBy: updateManagedBy,
		Transport:       m.via, TailcatPath: m.path, Tailcat: m.cfg.TailcatAddr != "",
		Engine: engine, Engines: engines, EngineHosts: choice.Hosts, EngineDefault: choice.Default,
		EngineSuggested: suggested, EngineSetsUnsupported: setsUnsupported, Link: link, System: d.metrics.system(m.cfg.ID),
		Clipboard:      m.clipboardStateLocked(clipboardOn),
		FileTransfer:   m.fileTransferState(fileTransferOn),
		OrcaChatStarts: orcaChats,
		ClaudePlugin:   m.info.ClaudePlugin,
		NodeInstance:   nodeInstanceOf(m.info, m.online || warm),
		LegacyRunners:  legacyRunnerCount(m.info, m.online || warm),
		LinkSwitch:     linkSwitch,
	}
}

// nodeInstanceOf is the machine's node_instance: the process its node said it is (node_instance_v1), only while the
// machine counts as online, and only a well-formed one. A copy, so the snapshot never shares the stored info.
func nodeInstanceOf(info proto.NodeInfo, online bool) *proto.NodeInstance {
	if !online || !info.Instance.Valid() {
		return nil
	}
	i := *info.Instance
	return &i
}

// state is the machine as devices.state reports it.
func (m *Machine) state() devicewire.State {
	s := m.d.decorate(m, m.snapshot())
	paths := m.d.pathInfos(m)
	connected := m.reachable()
	m.mu.Lock()
	defer m.mu.Unlock()
	return devicewire.State{Machine: s, Config: m.raw, Info: m.info, Connected: connected, ConnectedAt: m.connectedAt,
		WarmUntil: m.warmUntil, Derived: m.derived, Paths: paths}
}

func (m *Machine) reconnect() {
	m.mu.Lock()
	p := m.peer
	m.mu.Unlock()
	if p != nil {
		p.Close(errReconnect)
	}
	select {
	case m.kick <- struct{}{}:
	default:
	}
}

// defaultRemoteBin is the program an ssh machine's node runs when its entry names none (remote_bin).
const defaultRemoteBin = "~/.persona/bin/personad"

func (m *Machine) command(ctx context.Context) *exec.Cmd {
	if m.nodeCmd != nil {
		return m.nodeCmd(ctx)
	}
	if m.cfg.Kind == "local" {
		if bin := m.d.opts.LocalNodeExecutable; bin != "" {
			return exec.CommandContext(ctx, bin, "node", "--stdio")
		}
		self, _ := os.Executable()
		return exec.CommandContext(ctx, m.localNode(ctx, self, nil), "node", "--stdio")
	}
	bin := m.cfg.RemoteBin
	if bin == "" {
		bin = defaultRemoteBin
	}
	host := m.cfg.SSHHost
	if host == "" {
		host = m.cfg.ID
	}
	// Compression: the RPC is JSON (transcript pages, screens) and shrinks about 4x. Over a slow link (a machine
	// abroad at ~15 KB/s, 2026-10-31) an 87 KB page took 5.6 s and a 500-item page passed the hub's 30 s deadline;
	// on a LAN it costs next to nothing. Disable SSH ControlMaster multiplexing and port forwardings so a user's
	// ~/.ssh/config cannot share or exhaust MaxSessions on the Hub's persistent node connection.
	return exec.CommandContext(ctx, "ssh", "-T", "-o", "BatchMode=yes", "-o", "ConnectTimeout=15",
		"-o", "ControlMaster=no", "-o", "ControlPath=none", "-o", "ClearAllForwardings=yes",
		"-o", "Compression=yes", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3",
		"--", host, bin+" node --stdio")
}

// localNode prefers a matching persona-node beside self, then the host package published by the Hub, then a matching
// personad beside self, else self. update.SplitEnv 0 keeps self. version is update.BuildOf when nil.
func (m *Machine) localNode(ctx context.Context, self string, version func(context.Context, string) (string, error)) string {
	if update.SplitOff() {
		return self
	}
	p, note := update.SplitBeside(ctx, self, nodeproto.ProgramPersonaNode, version)
	if p == "" {
		p = m.localNodePackage(ctx, self, version)
	}
	name := strings.TrimSuffix(filepath.Base(self), filepath.Ext(self))
	if p == "" && name != nodeproto.ProgramPersonad && name != compat.DaemonBinary {
		var also string
		p, also = update.SplitBeside(ctx, self, nodeproto.ProgramPersonad, version)
		if also != "" {
			note = strings.TrimPrefix(note+"; "+also, "; ")
		}
	}
	if p == "" {
		p = self
	}
	if ctx.Err() != nil {
		// A connection given up while asking (a reconnect) starts no node, so it says nothing about one.
		return p
	}
	m.mu.Lock()
	said := m.localNote
	m.localNote = note
	m.mu.Unlock()
	if note != "" && note != said {
		m.d.logf("[%s] %s: the node runs as %s", m.cfg.ID, note, filepath.Base(p))
	}
	return p
}

func (m *Machine) localNodePackage(ctx context.Context, self string, version func(context.Context, string) (string, error)) string {
	name := nodeBinaryName(nodeproto.ProgramPersonaNode, runtime.GOOS+"-"+runtime.GOARCH)
	pkg := update.PackagePath(nodeBinaryDir(), name)
	if pkg == "" || checkPackagePlatform(pkg, runtime.GOOS, runtime.GOARCH, nodeproto.ProgramPersonaNode) != nil ||
		checkPackageEdition(pkg, m.d.edition()) != nil {
		return ""
	}
	if version == nil {
		version = update.BuildOf
	}
	build, err := version(ctx, pkg)
	if err != nil || build == "" {
		return ""
	}
	if own, err := version(ctx, self); err != nil || own != build {
		return ""
	}
	return pkg
}

// nodePipe is one way to a node: what it says, where to write, and why it failed (ssh's last stderr line). It is an
// ssh (or local) process's stdout and stdin, a tailcat connection, or a stream on a Persona Link (dialLink);
// establish speaks the node protocol over each the same way.
type nodePipe struct {
	r       io.Reader
	w       io.Writer
	lastErr func() string
	close   func() // ends it and waits until it is gone
	// activity is when bytes last moved either way (tailcat only: watchTailcat pings only an idle connection).
	activity *activityConn
}

// shutdownStepTimeout bounds draining a node's pipes once its process is gone.
const shutdownStepTimeout = 2 * time.Second

// localNodeStopGrace is how long this machine's own node gets, once its stdin is closed, to stop the assistant's
// conversations and exit before it is killed: the node's own bound for them (node.stopAndWait: 5 s for SIGTERM, 2 s
// after SIGKILL) and a margin. A variable so tests can shorten it.
var localNodeStopGrace = 10 * time.Second

func (m *Machine) open(ctx context.Context, via string) (*nodePipe, error) {
	if m.dialNode != nil {
		c, err := m.dialNode(ctx)
		if err != nil {
			return nil, err
		}
		return &nodePipe{r: c, w: c, lastErr: func() string { return "" }, close: func() { _ = c.Close() }}, nil
	}
	if via == "link" {
		return m.dialLink(ctx)
	}
	if via == kindService {
		return m.dialService(ctx)
	}
	if via == "tailcat" {
		dctx, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		c, err := m.tailcatDial(dctx)
		if err != nil {
			return nil, err
		}
		ac := &activityConn{Conn: c, now: m.timings.now}
		ac.touch()
		return &nodePipe{r: ac, w: ac, lastErr: func() string { return "" }, close: func() { _ = c.Close() }, activity: ac}, nil
	}
	if via == "ssh" && m.nodeCmd == nil {
		host := m.cfg.SSHHost
		if host == "" {
			host = m.cfg.ID
		}
		if err := validateSSHHost(host); err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	cmd := m.command(ctx)
	if via == "ssh" {
		stopSSHTreeOnCancel(cmd)
	}
	// Bound pipe draining if a node descendant inherits stdout or stderr.
	cmd.WaitDelay = shutdownStepTimeout
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	if m.cfg.Kind == "local" {
		// This machine's node is ended the way a hub that went away ends it, by EOF on its stdin: it stops the
		// assistant's conversations, whose processes lead their own groups, and exits (node.Serve). Killed straight
		// away, as the default Cancel does, it left them running beside the ones the next node started for the same
		// conversations (#4259). A local node's children need this graceful stop. An ssh node's own end instead sees
		// EOF when its process group is killed; its ProxyCommand cannot outlive it either.
		cmd.Cancel = stdin.Close
		cmd.WaitDelay = localNodeStopGrace
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, err
	}
	var lastErr strings.Builder
	var errMu sync.Mutex
	stderrDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			line := sc.Text()
			m.d.logf("[%s] %s", m.cfg.ID, line)
			errMu.Lock()
			lastErr.Reset()
			lastErr.WriteString(line)
			errMu.Unlock()
		}
	}()
	return &nodePipe{r: stdout, w: stdin,
		// Asked once the link has failed: stdout can close before ssh's last stderr line is read, so give the reader a
		// moment to finish (TestBothWaysFailing lost "ssh: connect to host …" that way on a loaded machine).
		lastErr: func() string {
			select {
			case <-stderrDone:
			case <-time.After(2 * time.Second):
			}
			errMu.Lock()
			defer errMu.Unlock()
			return lastErr.String()
		},
		// Wait closes the stderr pipe: let the reader take the line the process wrote as it ended first, or a lastErr
		// asked after close (establish's failed node.info) has lost it (#5254). A descendant holding stderr open
		// bounds the wait.
		close: func() {
			cancel()
			select {
			case <-stderrDone:
			case <-time.After(shutdownStepTimeout):
			}
			_ = cmd.Wait()
			if via == "ssh" {
				sweepSSHProcessTree(cmd.Process.Pid)
			}
		},
	}, nil
}

func (m *Machine) callOnce(ctx context.Context, method string, params any, out any, snapshot *sessionSnapshot) error {
	m.mu.Lock()
	p := m.peer
	info := m.info
	ready := m.sessionsReady
	launchersReady := m.launchersReady
	handoff := m.updateHandoff
	m.mu.Unlock()
	if handoff && (method == "assistant.send" || method == "assistant.warm") {
		return &rpc.Error{Code: nodeproto.CodeRestarting, Message: nodeproto.CodeRestarting}
	}
	if p != nil {
		select {
		case <-p.Done():
			p = nil
		default:
		}
	}
	reconnecting := m.expectedReload()
	if p == nil && ctx.Err() == nil && (m.waitWarm(ctx) || m.waitFirst(ctx)) {
		m.mu.Lock()
		p, info, ready = m.peer, m.info, m.sessionsReady
		launchersReady = m.launchersReady
		m.mu.Unlock()
	}
	if p != nil && devicewire.IsSessionStart(method) && !nodeHas(info, nodeproto.StartIdempotency) && proto.KeyOfStart(params) != "" {
		return &rpc.Error{Code: proto.CodeNodeOutdated, Message: i18n.T(i18n.From(ctx), "assistant-tasks.start_replay_requires_update")}
	}
	if info.Version != "" && info.EngineHosts == nil && devicewire.IsSessionStart(method) && proto.StartHost(params) != "" {
		// An older node ignores host and would start in its engine instead (#2576): refused, nothing started.
		return &rpc.Error{Code: proto.CodeNodeOutdated, Message: i18n.T(i18n.From(ctx), "hub-machine.node_no_engine_hosts")}
	}
	incompatible := compatOf(info).Incompatible
	if method != nodeproto.MethodSessionClear && incompatible != "" && !usableWhileIncompatible(method) {
		return nodeProtocolError(ctx, incompatible)
	}
	if method == "sessions.history" && p != nil && ready != nil {
		// A warm snapshot is already visible while the node is still receiving its policy.
		select {
		case <-ready:
		case <-p.Done():
			return rpc.ErrClosed
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if (method == "session.skills" || method == "session.send") && !nodeHas(info, nodeproto.SessionSkills) {
		var fields struct {
			SkillOwner string `json:"skill_owner"`
		}
		raw, _ := json.Marshal(params)
		_ = json.Unmarshal(raw, &fields)
		if method == "session.skills" || method == "session.send" && strings.HasPrefix(fields.SkillOwner, "agents:") {
			return refusalSessionSkillNode()
		}
	}
	if !nodeHas(info, nodeproto.ModelConfiguration) && (method == "assistant.send" || method == "assistant.warm" || devicewire.IsSessionStart(method) || method == "session.send") {
		raw, _ := json.Marshal(params)
		var fields struct {
			Model       string `json:"model"`
			Fingerprint string `json:"model_fingerprint"`
		}
		_ = json.Unmarshal(raw, &fields)
		if fields.Model != "" || fields.Fingerprint != "" {
			return &rpc.Error{Code: proto.CodeNodeOutdated, Message: i18n.T(i18n.From(ctx), "hub-machine.node_no_model_config")}
		}
	}
	if devicewire.IsSessionStart(method) && !nodeHas(info, nodeproto.Ultracode) {
		raw, _ := json.Marshal(params)
		var fields struct {
			Ultracode *bool `json:"ultracode"`
		}
		_ = json.Unmarshal(raw, &fields)
		if fields.Ultracode != nil && *fields.Ultracode { // off is a new process's default: nothing to refuse
			return &rpc.Error{Code: proto.CodeNodeOutdated, Message: i18n.T(i18n.From(ctx), "hub-ultracode.node_outdated")}
		}
	}
	if !nodeHas(info, nodeproto.TaskInput) || !nodeHas(info, nodeproto.TaskExecution) {
		requires := method == "assistant.content" || method == "fs.task.list"
		if method == "assistant.send" {
			raw, _ := json.Marshal(params)
			var send struct {
				TaskInput bool `json:"task_input"`
			}
			_ = json.Unmarshal(raw, &send)
			requires = send.TaskInput
		}
		if requires {
			return &rpc.Error{Code: proto.CodeNodeOutdated, Message: i18n.T(i18n.From(ctx), "hub-machine.node_no_task_input")}
		}
	}
	if method == "assistant.directory" && !nodeHas(info, nodeproto.TaskExecution) {
		return &rpc.Error{Code: proto.CodeNodeOutdated, Message: i18n.T(i18n.From(ctx), "hub-machine.node_no_task_execution"), Data: json.RawMessage(`{"capability":"task_execution"}`)}
	}
	if method == "assistant.send" {
		next, allowed, legacyFallback := taskExecutionParams(params, nodeHas(info, nodeproto.TaskExecution))
		if !allowed {
			return &rpc.Error{Code: proto.CodeNodeOutdated, Message: i18n.T(i18n.From(ctx), "hub-machine.node_no_task_execution"), Data: json.RawMessage(`{"capability":"task_execution"}`)}
		}
		if legacyFallback {
			devicewire.MarkLegacyTaskExecution(ctx)
		}
		params = next
	}
	if devicewire.IsSessionStart(method) && (!nodeHas(info, nodeproto.SessionStartSpeed) || !nodeHas(info, nodeproto.SessionStartServiceTier)) {
		raw, _ := json.Marshal(params)
		var fields struct {
			Speed       string `json:"speed"`
			ServiceTier string `json:"service_tier"`
		}
		_ = json.Unmarshal(raw, &fields)
		if (fields.ServiceTier != "" && !nodeHas(info, nodeproto.SessionStartServiceTier)) ||
			(proto.FasterSpeed(strings.TrimSpace(fields.Speed)) && !nodeHas(info, nodeproto.SessionStartSpeed)) {
			// An older node would drop the explicit, billable choice and start at the launcher's own speed.
			return &rpc.Error{Code: proto.CodeNodeOutdated, Message: i18n.T(i18n.From(ctx), "hub-machine.node_no_session_start_speed")}
		}
	}
	if devicewire.IsSessionStart(method) && !nodeHas(info, nodeproto.SessionStartModelAliases) {
		raw, _ := json.Marshal(params)
		var fields struct {
			ModelAliases map[string]string `json:"model_aliases"`
		}
		_ = json.Unmarshal(raw, &fields)
		if len(fields.ModelAliases) != 0 {
			// An older node would drop the per-start aliases and run the launcher's models.
			return &rpc.Error{Code: proto.CodeNodeOutdated, Message: i18n.T(i18n.From(ctx), "hub-machine.node_no_model_aliases")}
		}
	}
	if devicewire.IsSessionStart(method) && !nodeHas(info, nodeproto.StartGoal) {
		raw, _ := json.Marshal(params)
		var fields struct {
			Goal string `json:"goal"`
		}
		_ = json.Unmarshal(raw, &fields)
		if strings.TrimSpace(fields.Goal) != "" { // its own code: the caller starts again without the goal
			return &rpc.Error{Code: proto.CodeStartGoalUnsupported, Message: i18n.T(i18n.From(ctx), "hub-machine.node_no_start_goal")}
		}
	}
	if method == "assistant.prepare" && !nodeHas(info, nodeproto.TrackSpaces) {
		raw, _ := json.Marshal(params)
		var fields struct {
			Space json.RawMessage `json:"space"`
		}
		_ = json.Unmarshal(raw, &fields)
		if len(fields.Space) > 0 && string(fields.Space) != "null" {
			// A track's directory (#13472): an older node would write its instructions without the track's SPACE.md
			// or folders. The manager asks only a node it saw announce it; this holds when the node changed since.
			return &rpc.Error{Code: proto.CodeNodeOutdated, Message: i18n.T(i18n.From(ctx), "rpc-errors.node_outdated")}
		}
	}
	if method == "assistant.space_md" && !nodeHas(info, nodeproto.TrackSpaceMD) {
		// A track's SPACE.md (#13472): an older node does not know the method. The manager asks only a node it saw
		// announce it; this holds when the node changed since.
		return &rpc.Error{Code: proto.CodeNodeOutdated, Message: i18n.T(i18n.From(ctx), "rpc-errors.node_outdated")}
	}
	if devicewire.IsSessionStart(method) && !nodeHas(info, nodeproto.ResumeOutsideHealth) {
		raw, _ := json.Marshal(params)
		var fields struct {
			Checked bool `json:"resume_outside_health"`
		}
		_ = json.Unmarshal(raw, &fields)
		if fields.Checked {
			// An extension's resume the hub does not list (#10941): an older node would resume it unchecked, or start
			// a new conversation under an id it has nothing of. The hub asks only a node it saw announce the check;
			// this holds when the node changed since.
			return &rpc.Error{Code: proto.CodeNodeOutdated, Message: i18n.T(i18n.From(ctx), "rpc-errors.node_outdated")}
		}
	}
	if !nodeHas(info, nodeproto.AssistantConfigDir) && (method == "assistant.send" || method == "assistant.warm" || method == "session.send") {
		raw, _ := json.Marshal(params)
		var fields struct {
			ConfigDir string `json:"config_dir"`
		}
		_ = json.Unmarshal(raw, &fields)
		if fields.ConfigDir != "" {
			return &rpc.Error{Code: proto.CodeNodeOutdated, Message: i18n.T(i18n.From(ctx), "hub-machine.node_no_assistant_config_dir")}
		}
	}
	if !nodeHas(info, nodeproto.AssistantSupervisionInstructions) && (method == "assistant.send" || method == "assistant.warm" || method == "session.send") {
		raw, _ := json.Marshal(params)
		var fields struct {
			Instructions string `json:"supervision_instructions"`
		}
		_ = json.Unmarshal(raw, &fields)
		if fields.Instructions != "" {
			return &rpc.Error{Code: proto.CodeNodeOutdated, Message: i18n.T(i18n.From(ctx), "rpc-errors.assistant_supervision_node_outdated")}
		}
	}
	if method == "assistant.send" && !nodeHas(info, nodeproto.AssistantServiceTier) {
		raw, _ := json.Marshal(params)
		var fields struct {
			ServiceTier string `json:"service_tier"`
		}
		_ = json.Unmarshal(raw, &fields)
		if fields.ServiceTier != "" {
			// An older node would start the conversation at Standard and drop an explicit, billable Fast choice.
			return &rpc.Error{Code: proto.CodeNodeOutdated, Message: i18n.T(i18n.From(ctx), "hub-machine.node_no_assistant_service_tier")}
		}
	}
	if method == "session.send" && !nodeHas(info, nodeproto.LauncherSwitchNow) {
		raw, _ := json.Marshal(params)
		var fields struct {
			SwitchNow bool `json:"switch_now"`
		}
		_ = json.Unmarshal(raw, &fields)
		if fields.SwitchNow {
			// An older node would take it as apply_switch alone: typed on the launcher the agent runs on while it is
			// busy, the switch left waiting for the user (the assistant's agent_switch, #5973).
			return &rpc.Error{Code: proto.CodeNodeOutdated, Message: i18n.T(i18n.From(ctx), "hub-machine.node_no_launcher_switch_now")}
		}
	}
	if method == "session.switch" && !nodeHas(info, nodeproto.LauncherSwitchIdle) {
		// An older node answers "unknown method", or would take it as another session call (the batch switch, #6008).
		return &rpc.Error{Code: proto.CodeNodeOutdated, Message: i18n.T(i18n.From(ctx), "hub-machine.node_no_launcher_switch_now")}
	}
	if method == proto.MethodModelHTTP && !nodeHas(info, nodeproto.ModelHTTP) {
		// An older node would answer "unknown method": an API connection that sends through it says to update it.
		return &rpc.Error{Code: proto.CodeNodeOutdated, Message: i18n.T(i18n.From(ctx), "hub-machine.node_no_model_http")}
	}
	if method == proto.MethodModelRun && !nodeHas(info, nodeproto.ModelRun) {
		// The same for an API purpose that runs on a launcher there.
		return &rpc.Error{Code: proto.CodeNodeOutdated, Message: i18n.T(i18n.From(ctx), "hub-machine.node_no_model_run")}
	}
	if method == proto.MethodSecretRun {
		if !nodeHas(info, nodeproto.SecretRun) {
			// An older node would answer "unknown method"; this says what to do about it before the user types anything.
			return &rpc.Error{Code: proto.CodeNodeOutdated, Message: i18n.T(i18n.From(ctx), "hub-machine.node_no_secret_run")}
		}
		if !nodeHas(info, nodeproto.SecretRunEnv) {
			raw, _ := json.Marshal(params)
			var fields struct {
				Delivery string `json:"delivery"`
			}
			_ = json.Unmarshal(raw, &fields)
			if fields.Delivery == proto.SecretRunDeliveryEnv {
				// An older node would ignore delivery and run without the secret the card promised (#11945).
				return &rpc.Error{Code: proto.CodeNodeOutdated, Message: i18n.T(i18n.From(ctx), "hub-machine.node_no_secret_run")}
			}
		}
	}
	if ctx.Err() != nil {
		if reconnecting && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return reconnectingNotSent(ctx.Err())
		}
		return rpc.NotSent(ctx.Err()) // waited for the connection or the resident handover: nothing went out
	}
	if p == nil {
		if m.expectedReload() {
			return rpc.NotSent(fmt.Errorf("%s: %w", m.name(), apierr.ErrReconnecting))
		}
		return rpc.NotSent(fmt.Errorf("%s: %w", m.name(), errOffline))
	}
	if err := secretEnvRefusal(ctx, info, method, params); err != nil { // against the node it has, never one on its way
		return err
	}
	// A peer is reported online for the handshake before it has received its managed launcher catalog.
	if method == assistantwire.DeviceLaunchersModels && launchersReady != nil {
		select {
		case <-launchersReady:
		case <-p.Done():
		case <-ctx.Done():
			return rpc.NotSent(ctx.Err())
		}
	}
	select {
	case <-p.Done(): // closed, a new connection on its way: nothing was sent
		return rpc.NotSent(fmt.Errorf("%s: %w", m.name(), errOffline))
	default:
	}
	if method == devicewire.ProjectionMethod && !slices.Contains(info.Capabilities, devicewire.ProjectionCapability) {
		return &rpc.Error{Code: proto.CodeNodeOutdated, Message: i18n.T(i18n.From(ctx), "sharing.node_outdated")}
	}
	if method == nodeproto.MethodSessionClear {
		if incompatible == incompatibleNodeNew {
			return nodeProtocolError(ctx, incompatible)
		}
		if incompatible == incompatibleNodeOld || !nodeHas(info, nodeproto.SessionClear) {
			data, _ := json.Marshal(map[string]string{"reason": nodeproto.SessionClear, "machine_name": m.name()})
			return &rpc.Error{Code: proto.CodeNodeOutdated, Message: i18n.T(i18n.From(ctx), "rpc-errors.node_outdated"), Data: data}
		}
	}
	if method == nodeproto.MethodConfigure {
		m.configureMu.Lock()
		defer m.configureMu.Unlock()
		params = m.withClaudeDirs(ctx, params)
	}
	if snapshot != nil {
		m.mu.Lock()
		*snapshot = *m.beginSessionSnapshotLocked(p)
		m.mu.Unlock()
	}
	if method == proto.MethodSessionEchoStatus && !nodeHas(info, nodeproto.SessionEchoStatus) {
		return errEchoStatusUnsupported
	}
	if try, ok := ctx.Value(heldDeliveryKey{}).(*heldTry); ok && try.checkUnseen && method == "session.send" {
		if !nodeHas(info, nodeproto.SessionEchoStatus) {
			return errEchoStatusUnsupported
		}
		method = proto.MethodSessionSendUnseen
	}
	if nodeHas(info, nodeproto.OwnerControls) {
		method = ownerControlMethod(ctx, method)
	}
	if method == "session.send" {
		raw, err := json.Marshal(params)
		if err != nil {
			return err
		}
		rebuilt, source, err := sourcePermissionParams(ctx, raw, nodeHas(info, nodeproto.SourcePermissions))
		if err != nil {
			return err
		}
		params = json.RawMessage(rebuilt)
		if source {
			method = nodeproto.SourceSend
		}
	}
	if gate := m.d.opts.SideEffectGate; gate != nil && !isReadOnlyDeviceMethod(method) {
		releaseGate, gerr := gate.Acquire(ctx, "devices:"+method)
		if gerr != nil {
			return rpc.NotSent(gerr)
		}
		defer releaseGate()
	}
	if dial, ok := params.(devicewire.PortDial); method == devicewire.MethodPortDial && ok && dial.ID != "" {
		return m.callPortDial(ctx, p, dial, out)
	}
	err := p.Call(ctx, method, params, out)
	if err != nil && errors.Is(err, rpc.ErrNotSent) && !errors.Is(err, context.Canceled) && (p.Lost() || m.expectedReload()) {
		return reconnectingNotSent(err)
	}
	return err
}

func isReadOnlyDeviceMethod(method string) bool {
	if method == "manager.handover" || strings.HasPrefix(method, "manager.handover.") {
		return false
	}
	if devicewire.IsReadCallMethod(method) {
		return true
	}
	switch method {
	case "ping", proto.MethodDebugTraceQuery, "telemetry.spans",
		"sessions.history", "sessions.exists", "session.item", "session.image",
		"session.skills", "session.echo_status",
		"herdr.server.status", "herdr.sessions.list",
		"launchers.list", "launchers.models", "start.status",
		"machine.diagnose", "machine.storage.usage",
		"fs.list", "fs.read", "fs.stat", "fs.task.list",
		"task.workspace.capabilities", "update.inventory", "usage.windows",
		"agentbot.roster", "agentbot.items", "agentbot.describe", "agentbot.history",
		"clipboard.get", "preview.servers",
		"assistant.segment.check", "assistant.segment.receipt":
		return true
	}
	return false
}

// taskExecutionParams selects the protocol before the first send to the connected node.
// The scheduler alone can attest that a task uses inherited, ordinary execution. The last result reports actual omission.
func taskExecutionParams(params any, supported bool) (any, bool, bool) {
	raw, _ := json.Marshal(params)
	var probe any
	if json.Unmarshal(raw, &probe) != nil {
		return params, true, false
	}
	if _, isObj := probe.(map[string]any); !isObj {
		return params, true, false
	}
	fields, err := decodeUniqueFoldedObject(raw)
	if err != nil {
		return nil, false, false
	}
	legacy, hinted := jsonFieldFold(fields, devicewire.LegacyTaskExecution)
	fallback := false
	taskExecRaw, _ := jsonFieldFold(fields, "task_execution")
	if !supported && strings.TrimSpace(string(taskExecRaw)) == "true" {
		var id, origin string
		if rawID, ok := jsonFieldFold(fields, "session_id"); ok {
			_ = json.Unmarshal(rawID, &id)
		}
		if rawOrigin, ok := jsonFieldFold(fields, "origin"); ok {
			_ = json.Unmarshal(rawOrigin, &origin)
		}
		resumeOnlyRaw, _ := jsonFieldFold(fields, "resume_only")
		originKnownRaw, _ := jsonFieldFold(fields, "origin_known")
		isMainRaw, _ := jsonFieldFold(fields, "is_main")
		publicRaw, _ := jsonFieldFold(fields, "public")
		guestRaw, hasGuest := jsonFieldFold(fields, "guest")
		externalRaw, hasExternal := jsonFieldFold(fields, "external")
		newSIDRaw, hasNewSID := jsonFieldFold(fields, "new_session_id")
		resume := id != "" && strings.TrimSpace(string(resumeOnlyRaw)) == "true"
		if strings.TrimSpace(string(legacy)) != "true" || (origin != "task" && !(origin == "" && resume)) ||
			strings.TrimSpace(string(originKnownRaw)) != "true" ||
			strings.TrimSpace(string(isMainRaw)) == "true" || strings.TrimSpace(string(publicRaw)) == "true" ||
			(hasGuest && strings.TrimSpace(string(guestRaw)) != "null") ||
			(hasExternal && strings.TrimSpace(string(externalRaw)) != "null") ||
			(hasNewSID && strings.TrimSpace(string(newSIDRaw)) != "null") {
			return nil, false, false
		}
		deleteFieldFold(fields, "task_execution")
		if resume {
			deleteFieldFold(fields, "cwd") // the traditional resume leaves the existing process's directory alone
		}
		fallback = true
	}
	if hinted {
		deleteFieldFold(fields, devicewire.LegacyTaskExecution)
		return fields, true, fallback
	}
	return params, true, fallback
}

// firstWait bounds how long a call waits for a machine's first try to connect (the manager just started: an answer
// the hub held for an agent while it was away, a start from the apps).
var firstWait = 20 * time.Second

// firstTried: the first try to connect ended, one way or the other.
func (m *Machine) firstTried() { m.firstOnce.Do(func() { close(m.first) }) }

// firstDone reports whether the machine has finished its first connection try (or has no initial wait channel).
func (m *Machine) firstDone() bool {
	if m.first == nil {
		return true
	}
	select {
	case <-m.first:
		return true
	default:
		return false
	}
}

// waitFirst waits, for a call made before the machine's first try to connect ended, until it did (true: there is a
// connection now), at most firstWait.
func (m *Machine) waitFirst(ctx context.Context) bool {
	if firstWait <= 0 {
		return false
	}
	select {
	case <-m.first:
		return false
	default:
	}
	t := time.NewTimer(firstWait)
	defer t.Stop()
	select {
	case <-m.first:
	case <-t.C:
	case <-ctx.Done():
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.peer != nil
}

// reachable: a call would go out now (call answers errOffline otherwise).
func (m *Machine) reachable() bool {
	m.mu.Lock()
	p := m.peer
	waiting := m.warmLocked(time.Now()) || time.Now().Before(m.reloadUntil)
	m.mu.Unlock()
	if waiting {
		return true // a bounded call waits for the resident handover; scheduling agrees with the apps
	}
	if p == nil {
		return false
	}
	select {
	case <-p.Done():
		return false
	default:
		return true
	}
}

// noteWatch keeps which sessions the hub watches (its apps' subscriptions): a new connection watches them again.
func (m *Machine) noteWatch(method string, params json.RawMessage) {
	if method != "session.watch" && method != "session.unwatch" {
		return
	}
	var p struct {
		SessionID string `json:"session_id"`
	}
	if json.Unmarshal(params, &p) != nil || p.SessionID == "" {
		return
	}
	m.mu.Lock()
	if method == "session.watch" {
		m.watched[p.SessionID] = true
	} else {
		delete(m.watched, p.SessionID)
		m.forgetSeqLocked(p.SessionID)
	}
	m.mu.Unlock()
}

// forgetSeqLocked drops a session's last item seq once neither the hub nor the manager watches it: the seq is only
// read to watch it again, and a later watch catches up from the node's own to_seq. m.mu is held.
func (m *Machine) forgetSeqLocked(id string) {
	if !m.watched[id] && !m.followed[id] {
		delete(m.lastSeq, id)
	}
}

// setSessionsEvent installs a sessions.changed list with its reported completeness without marking initial sessions.list done.
func (m *Machine) setSessionsEvent(list []proto.Session, complete bool) bool {
	return m.setSessionsState(list, false, complete)
}

func (m *Machine) setSessionsState(list []proto.Session, markInitial, complete bool) bool {
	m.takeRows(list)
	m.mu.Lock()
	annotated, fences := m.reconcileRouteLeasesLocked(list)
	m.sessions = list
	m.sessionsListed = true
	if markInitial {
		m.initialListDone = true
	}
	m.sessionsComplete = complete
	m.sessionRevision++
	m.sessionsUnforwarded = false
	m.lastSeen = time.Now().UTC()
	m.mu.Unlock()
	m.lanes.observeSessions(list)
	m.sendRouteFences(fences)
	return annotated
}

// takeRows makes a node's listed rows the manager's, in place, before they are kept: on this machine, and each title
// one a list can carry (transcript.ListTitle, #16343). A node from before that cut sends whatever its agents stored as
// a title, a whole opening prompt among them; every reader of the kept list (the assistant, the archive, the list the
// hub and the apps get) then has the cut one.
func (m *Machine) takeRows(list []proto.Session) {
	for i := range list {
		list[i].MachineID = m.cfg.ID
		list[i].Title = transcript.ListTitle(list[i].Title)
	}
}

func (m *Machine) currentConnectionListCompleteLocked(now time.Time) bool {
	if m.peer == nil || !m.online || !m.sessionsListed || !m.initialListDone || !m.sessionsComplete ||
		now.Before(m.warmUntil) || now.Before(m.reloadUntil) {
		return false
	}
	select {
	case <-m.peer.Done():
		return false
	default:
		return true
	}
}

func (m *Machine) sessionList() []proto.Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.sessions)
}

func (m *Machine) sessionListSnapshot(now time.Time) ([]proto.Session, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.sessions), m.currentConnectionListCompleteLocked(now)
}

// appendSessions appends the machine's sessions to dst (Devices.AppendSessions).
func (m *Machine) appendSessions(dst []proto.Session) []proto.Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append(dst, m.sessions...)
}

func (m *Machine) appendSessionListSnapshot(dst []proto.Session, now time.Time) ([]proto.Session, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append(dst, m.sessions...), m.currentConnectionListCompleteLocked(now)
}

// sessionsWhere copies out the sessions keep accepts (Devices.SessionsWhere).
func (m *Machine) sessionsWhere(keep func(*proto.Session) bool) []proto.Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []proto.Session
	for i := range m.sessions { // by index: a range value copies every (large) session it passes
		if keep(&m.sessions[i]) {
			out = append(out, m.sessions[i])
		}
	}
	return out
}

func (m *Machine) session(id string) (proto.Session, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.sessions { // by index: a range value copies every (large) session it passes
		if m.sessions[i].SessionID == id {
			return m.sessions[i], true
		}
	}
	return proto.Session{}, false
}

// decodeSessions decodes a node's sessions.changed as json.Unmarshal does, false when it does not decode: only the
// sessions whose bytes changed since its last list (proto.SessionListDecoder), unless the event is one
// proto.ScanSessionList leaves to json.Unmarshal. raws are the rows' bytes, nil for a list json.Unmarshal decoded.
func (m *Machine) decodeSessions(params json.RawMessage) (list []proto.Session, raws []string, incomplete bool, ok bool) {
	if rest, rows, scanned := proto.ScanSessionList(params); scanned && proto.DecodeChangedSessions {
		if len(rest) > 2 {
			var meta struct {
				Incomplete bool `json:"incomplete"`
			}
			if err := json.Unmarshal(rest, &meta); err != nil {
				return nil, nil, false, false
			}
			incomplete = meta.Incomplete
		}
		list, raws, err := m.lists.Decode(rows)
		return list, raws, incomplete, err == nil
	}
	var p struct {
		Sessions   []proto.Session `json:"sessions"`
		Incomplete bool            `json:"incomplete"`
	}
	err := json.Unmarshal(params, &p)
	return p.Sessions, nil, p.Incomplete, err == nil
}

// onEvent takes what is the manager's of a node's event, and passes every event on to the hub as it came.
func (m *Machine) onEvent(event string, params json.RawMessage) {
	if m.onNetStreamEvent(event, params) {
		return // tunnel stream events (net-*) stay in the manager bridge (net_bridge.go)
	}
	if event == "hook.event" && m.repeatHookEvent(params) {
		return // replayed twice by a resident node (spooldedupe.go)
	}
	var patchedList []proto.Session
	var patchedRaws []string
	patched := false
	if event == nodeproto.EventSessionsPatch { // the rows that changed: taken as the whole list they make (session_list_patch.go)
		full, list, raws, ask := m.listBase.apply(params)
		if full == nil {
			if ask {
				m.d.logf("[%s] a sessions.patch did not apply to the last list: asking the node for its whole list", m.cfg.ID)
				m.queueNote(nodeproto.EventSessionsResync, json.RawMessage(`{}`))
			}
			return
		}
		event, params, patched, patchedList, patchedRaws = "sessions.changed", full, true, list, raws
	}
	m.noteClosed(event, params)
	switch event {
	case nodeproto.MethodNetExposed:
		var p nodeproto.NetExposed
		if json.Unmarshal(params, &p) == nil {
			m.setNetExposed(nil, 0, p.Ports, true)
		}
		return
	case nodeproto.EventUpdateDraining:
		m.nodeUpdateDraining(params)
		return
	case nodeproto.EventRestarting:
		m.nodeUpdateHandover(params)
		return
	case nodeproto.EventUpdatePreflightFailed:
		m.nodeUpdatePreflightFailed(params)
		return
	case "sessions.changed":
		m.sessionsEventMu.Lock()
		defer m.sessionsEventMu.Unlock() // held through OnEvent and forward below
		var list []proto.Session
		var raws []string
		var incomplete bool
		var ok bool
		if patched && patchedList != nil {
			list, raws, ok = patchedList, patchedRaws, true
		} else {
			list, raws, incomplete, ok = m.decodeSessions(params)
		}
		if !ok {
			m.listBase.forget()
		} else {
			if incomplete {
				m.listBase.forget()
			} else {
				m.listBase.take(list, raws, patched)
			}
			if m.setSessionsEvent(list, !incomplete) {
				if raw, err := json.Marshal(sessionEventPayload(list, !incomplete)); err == nil {
					params = raw
				}
			}
			m.d.heldWake(m.cfg.ID)      // a message held for a session listed now goes (held.go)
			m.d.heldStartWake(m.cfg.ID) // held new-Agent starts for this computer go now (held_starts.go)
		}
	case "sessions.revs":
		var p struct {
			Revs map[string]int64 `json:"revs"`
		}
		if json.Unmarshal(params, &p) == nil {
			m.mu.Lock()
			for i := range m.sessions {
				if r, ok := p.Revs[m.sessions[i].SessionID]; ok {
					m.sessions[i].Rev = r
				}
			}
			m.mu.Unlock()
		}
	case "session.items":
		var p struct {
			SessionID string       `json:"session_id"`
			Items     []proto.Item `json:"items"`
			ToSeq     *int         `json:"to_seq"`
		}
		if json.Unmarshal(params, &p) == nil {
			last := 0
			if len(p.Items) > 0 {
				last = p.Items[len(p.Items)-1].Seq
			}
			if p.ToSeq != nil {
				last = max(last, *p.ToSeq)
			}
			m.mu.Lock()
			// Only a watched session's seq is kept: a late batch after its unwatch must not bring it back.
			if (m.watched[p.SessionID] || m.followed[p.SessionID]) && last > m.lastSeq[p.SessionID] {
				m.lastSeq[p.SessionID] = last
			}
			m.mu.Unlock()
		}
	case "state.put":
		m.onStatePutForEpoch(0, params)
		return // the manager's alone
	case proto.EventModeSet:
		m.onModeSet(params)
		return // the manager keeps the record; no app broadcast
	case proto.EventModeRestart: // what became of a queued restart into a mode (mode_changes.go)
		m.onModeRestart(params)
		return // the manager's alone
	case proto.EventModeObserved: // a runtime observed a mode different from the request (mode_changes.go)
		m.onModeObserved(params)
		return // the manager's alone
	case "claude.dirs":
		m.rememberClaudeDirs(params)
	case proto.EventEnginesChanged: // what the node found of its engines changed since node.info (node/orcaengine.go)
		m.onEnginesChanged(params)
		return
	case "claude.plugin": // the Persona plugin for Claude Code there changed (node/claudeplugin.go)
		var st proto.ClaudePlugin
		if json.Unmarshal(params, &st) == nil && st.State != "" {
			m.mu.Lock()
			m.info.ClaudePlugin = &st
			m.mu.Unlock()
			m.d.changed()
		}
		return
	case "metrics": // the monitoring is the manager's (metrics.go)
		if !m.stopped() { // a late one from a machine let go would bring it back (forgetMachine)
			m.d.onMetrics(m.cfg.ID, params)
			m.forgetIfStopped()
		}
		return
	case "usage":
		if !m.stopped() {
			m.d.onUsage(m.cfg.ID, params, time.Now())
			m.forgetIfStopped()
		}
		return
	case proto.EventLiveRate:
		if !m.stopped() {
			m.d.onLiveRate(m.cfg.ID, params, time.Now())
			m.forgetIfStopped()
		}
		return
	}
	if strings.HasPrefix(event, "net.") {
		return // net.* events belong solely to the manager
	}
	if f := m.d.opts.OnEvent; f != nil && f(m.cfg.ID, event, params) {
		return
	}
	m.d.forward(m.cfg.ID, event, params)
}

func (m *Machine) onStatePutForEpoch(mgrEpoch uint64, params json.RawMessage) {
	var p struct {
		SessionID string         `json:"session_id"`
		State     db.NodeSession `json:"state"`
		Version   uint64         `json:"version,omitempty"`
		ConnEpoch uint64         `json:"conn_epoch,omitempty"`
	}
	if json.Unmarshal(params, &p) != nil || p.SessionID == "" {
		devicewire.ShareCreationLog(m.d.logf, "", "manager_persist", "invalid_state")
		return
	}
	if hasCreationReceiptField(p.State) {
		received := "received_without_receipt"
		if p.State.CreationID != "" && p.State.Incarnation != "" {
			received = "received_with_receipt"
		}
		devicewire.ShareCreationLog(m.d.logf, p.SessionID, "manager_persist", received)
	}
	m.persistNodeStateVersioned(p.SessionID, p.State, mgrEpoch, p.ConnEpoch, p.Version)
}

// nodeStoreWait bounds each Store attempt for node state/claude.dirs persistence and the bare/shutdown inline
// fallback. Live Machines enqueue state.put and claude.dirs onto bounded async dirty-bit writers (with node-side
// reconnect resync) so transient Postgres stalls never block the RPC read loop or silently drop updates. Each machine
// copies it (Machine.storeWait), so tests can shorten it on their own machine.
const nodeStoreWait = 10 * time.Second

// storeCtx is the context of a store call a node event makes: not the machine's (the last put of a machine being let
// go is still kept), only bounded. A Machine not made by newMachine waits nodeStoreWait.
func (m *Machine) storeCtx() (context.Context, context.CancelFunc) {
	wait := m.storeWait
	if wait <= 0 {
		wait = nodeStoreWait
	}
	return context.WithTimeout(context.Background(), wait)
}

// forgetIfStopped closes the window between onEvent's stopped check and its write: a machine is stopped before it
// is forgotten, so a write that raced the stop is either cleared by that forgetMachine or, seen stopped here, by
// this one.
func (m *Machine) forgetIfStopped() {
	if m.stopped() {
		m.d.forgetMachine(m.cfg.ID)
	}
}

// stopped: the machine was let go (no longer in hub.json, its entry replaced, or no longer reachable).
func (m *Machine) stopped() bool {
	return m.ctx != nil && m.ctx.Err() != nil
}

// onRequest answers what is the manager's of a node's requests and passes the rest on to the hub.
func (m *Machine) onRequest(ctx context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case nodeproto.MethodNetDial:
		return m.onNetDial(ctx, params)
	case nodeproto.MethodNetList:
		return m.onNetList(ctx, params)
	case nodeproto.MethodNetAudit:
		return m.onNetAudit(ctx, params)
	case devicewire.MethodSaveAgyIdleQuotas:
		return m.saveAgyIdleQuotas(ctx, params)
	case "state.load":
		m.awaitQueuedEvents(ctx) // flush prior queued events (including state.put) before awaiting stateWriter (#18578)
		m.awaitQueuedStates(ctx) // read what the node put before it (machine_state_writer.go, #17974)
		releaseLoad, acqErr := m.d.acquireStateLoad(ctx, nil)
		if acqErr != nil {
			return nil, acqErr
		}
		defer releaseLoad()
		bgCtx := db.Background(ctx)
		// Older managers ignore this selector and return the same sessions envelope.
		var q struct {
			ID string `json:"stop_session_id"`
		}
		if json.Unmarshal(params, &q) == nil && q.ID != "" {
			if store, ok := m.d.opts.Store.(interface {
				NodeSessionStop(context.Context, string, string) (db.NodeSession, bool, error)
			}); ok {
				row, found, err := store.NodeSessionStop(bgCtx, m.cfg.ID, q.ID)
				if err != nil {
					return nil, err
				}
				rows := map[string]db.NodeSession{}
				if found {
					rows[q.ID] = row
				}
				return map[string]any{"sessions": rows}, nil
			}
		}
		out := map[string]db.NodeSession{}
		if s, ok := m.d.opts.Store.(nodeStateStore); ok {
			var err error
			if out, err = s.NodeSessions(bgCtx, m.cfg.ID); err != nil {
				return nil, err
			}
		}
		slSnap, slErr := m.d.stopLossSnapshotForMachine(bgCtx, m.cfg.ID)
		if slErr != nil {
			return nil, slErr
		}
		answer := map[string]any{"sessions": out, "stop_loss": slSnap}
		var request struct {
			AgyIdleQuotas bool `json:"agy_idle_quotas"`
		}
		if store, ok := m.d.opts.Store.(agyIdleQuotaStore); ok && json.Unmarshal(params, &request) == nil && request.AgyIdleQuotas {
			quotas, err := m.loadAgyIdleQuotas(bgCtx, store)
			if err != nil {
				return nil, err
			}
			answer["agy_idle_quotas"] = quotas
		}
		if m.personaSessionFilter(bgCtx) {
			ids, err := m.olderPersonaStarts(bgCtx)
			if err != nil {
				return nil, err
			}
			answer["older_persona_starts"] = ids
		}
		m.hydrateSpoolDedupe(bgCtx) // hydrate before state.load unblocks node replaySpool
		return answer, nil
	case "usage.features": // what this manager keeps of the usage a node meters (usage_projects.go)
		// temp_dirs: a temporary folder by its path, resolved like any directory (#16827), not only as :temp.
		features := map[string]any{"dirs": true, "temp_dirs": true}
		// The memory-only fallback keeps no membership data.
		if _, ok := m.d.usageStore().(usageBatchStore); ok && m.d.opts.UsageOwners != nil {
			features["sessions"] = true
		}
		return features, nil
	case "usage.resplit.status": // the last week split by directory once (usage_resplit.go)
		return m.d.usageResplitStatus(ctx, m.cfg.ID, params, time.Now())
	case "usage.resplit":
		sctx, cancel := m.storeCtx()
		defer cancel()
		return m.d.putUsageResplit(sctx, m.cfg.ID, params, time.Now())
	case "usage.backfill.status": // the token usage backfill (usage_backfill.go)
		return m.d.usageBackfillStatus(ctx, m.cfg.ID, params, time.Now())
	case "usage.backfill":
		sctx, cancel := m.storeCtx()
		defer cancel()
		return m.d.putUsageBackfill(sctx, m.cfg.ID, params, time.Now())
	}
	if strings.HasPrefix(method, "net.") {
		return nil, &rpc.Error{Code: string(nodeproto.NetCodeBadRequest), Message: fmt.Sprintf("unknown net method %q", method)}
	}
	if method == "notify" {
		if id := spoolID(params); id != "" { // replayed by a resident node (spooldedupe.go)
			return m.handleSpooledNotify(ctx, id, method, params)
		}
	}
	if method == "interaction.create" {
		m.mu.Lock()
		m.pending++
		m.mu.Unlock()
		defer func() {
			m.mu.Lock()
			m.pending--
			m.mu.Unlock()
		}()
	}
	return m.passOn(ctx, method, params)
}

// passOn answers a node's request through the manager's own answers (Options.Answer), else the hub's. A request only a
// manager may read (managerOnly) that the manager did not answer is refused, never passed on.
func (m *Machine) passOn(ctx context.Context, method string, params json.RawMessage) (any, error) {
	if a := m.d.opts.Answer; a != nil {
		if out, ok, err := a(ctx, m.cfg.ID, method, params); ok {
			return out, err
		}
	}
	if managerOnly(method) {
		return nil, &rpc.Error{Code: "unavailable", Message: method + ": this manager does not take it"}
	}
	if len(params) > maxForward {
		return nil, errTooLarge
	}
	key := m.d.requestKey()
	out, err := buswire.Call(ctx, m.d.opts.Hub, devicewire.RequestMethod, devicewire.NodeCall{
		MachineID: m.cfg.ID, Method: method, Params: params, Request: key,
	})
	if err != nil {
		if ctx.Err() != nil { // the node's connection ended (ctx is its): the hub's part ends too
			_ = m.d.opts.Hub.Notify(devicewire.EventRequestEnd, devicewire.RequestEnd{MachineID: m.cfg.ID, Request: key})
		}
		return nil, err
	}
	return out, nil
}

// managerOnly: a node's request that carries what only its manager may read, never the hub: the lines the owner and
// others wrote into the computer's Agent sessions (assistantwire.MethodOwnerLines, #22405). A node sends it only to a
// manager that asked for it; should one come all the same, it stops here.
func managerOnly(method string) bool {
	return method == assistantwire.MethodOwnerLines || method == assistantwire.NodeGoalWait || method == assistantwire.NodeTerminalReclaim
}

// machinePending: a question, plan or permission from this machine is waiting on the phone.
func (m *Machine) machinePending() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.pending > 0
}

func (m *Machine) isOnline() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.online
}

// secretEnvRefusal refuses a hand-off (secret.stage, a session.start with a ticket) to a node that has not announced
// secret_env: an older one would answer "unknown method", or start the Agent without the values the card gave it.
// Announced, never assumed: a node not yet known (no handshake) is refused too.
func secretEnvRefusal(ctx context.Context, info proto.NodeInfo, method string, params any) error {
	if method != proto.MethodSecretStage && (!devicewire.IsSessionStart(method) || !startHasSecretTicket(params)) {
		return nil
	}
	if info.Protocol > 0 && slices.Contains(info.Capabilities, nodeproto.SecretEnv) {
		return nil
	}
	return &rpc.Error{Code: proto.CodeNodeOutdated, Message: i18n.T(i18n.From(ctx), "hub-machine.node_no_secret_env")}
}

// startHasSecretTicket: session.start params carrying a hand-off's ticket: a secret_ticket key in any letter case,
// whatever its value (the node reads it case-insensitively, and a re-marshalled map can reorder duplicates).
func startHasSecretTicket(params any) bool {
	raw, ok := params.(json.RawMessage)
	if !ok {
		b, err := json.Marshal(params)
		if err != nil {
			return true // cannot tell: treated as one, so it is refused rather than run without its values
		}
		raw = b
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return true
	}
	for k := range fields {
		if strings.EqualFold(k, "secret_ticket") {
			return true
		}
	}
	return false
}

// Count conversations, not processes or versions; stale offline inventory is hidden.
func legacyRunnerCount(info proto.NodeInfo, online bool) int {
	if !online || info.Version == "" {
		return 0
	}
	sessions := map[string]bool{}
	for _, r := range info.Runners {
		if r.Session != "" && r.RunnerVersion != "" && r.RunnerVersion != info.Version {
			sessions[r.Session] = true
		}
	}
	return len(sessions)
}
