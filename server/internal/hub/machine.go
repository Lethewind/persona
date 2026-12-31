package hub

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/clientop"
	"github.com/nwverse/persona/server/internal/hub/machinecards"
	"github.com/nwverse/persona/server/internal/hub/sessioncache"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/streams"
	"github.com/nwverse/persona/server/internal/wireids"
)

var errOffline = apierr.ErrOffline

// Machine is what the hub knows of one of the user's computers: what the manager that carries it reports
// (devices.state, devicewire; hub/devices_link.go) and the node's events it passes on, with what is the hub's own
// beside it — the apps watching its sessions, the Cua / ego state, what the hub shows of its sessions. The hub does not
// connect it: the manager does (internal/devices), and a call goes there over the bus (busNode). Tests attach an
// in-process node as peer instead.
type Machine struct {
	cfg MachineConfig
	hub *Hub
	// named is what the computer is called now: cfg.Name until it is renamed (renameMachineLive, the manager's
	// report), which changes nothing else of it; read through name().
	named atomic.Pointer[string]
	// kindNow is how its manager reaches it now: cfg.Kind until a switch to Persona Link, or back, changed it
	// (link_switch.go), as its manager's next report says (applyDeviceStatesFrom); read through kind().
	kindNow atomic.Pointer[string]

	mu sync.Mutex
	// peer is how calls reach the node: the manager over the bus (busNode) for a machine it reported, or a test's
	// rpc.Peer.
	peer    nodeCaller
	streams *streams.Mux // the forwarded ports' connections on the node's current connection (ports.go)
	info    proto.NodeInfo
	online  bool
	// connectedAt: when the node's current connection began, as the manager says (sessions.changed carries it to the
	// assistant).
	connectedAt time.Time
	// engine is the engine the manager handed over at its last stop, shown until it reports (snap has it then).
	engine string
	// engineHosts: the set the last manager handed over (#2576), nil when it handed over none (a single engine then).
	engineHosts *proto.EngineChoice
	// warmUntil: shown as before a restart until then — the hub's, while the manager comes back (calls wait for it in
	// busNode), or the manager's, while the node comes back (its report's) (devices_warm.go).
	warmUntil time.Time
	// Set once before publishing a restored machine. Its runtime can reconnect
	// just after the first report clears warmUntil.
	indexWarmUntil time.Time
	err            string
	lastSeen       time.Time
	// sessions is the manager's last list. A list once kept is never changed in place, only replaced (a change copies
	// it first): keptSessions hands it out without a copy, to be read after m.mu is let go.
	sessions             []proto.Session
	deletedConversations map[string]proto.Session // Permanent manager tombstones, overlaid on delayed inventories; guarded by mu.
	responseMu           sync.Mutex
	responseFences       map[string]*conversationResponseFence
	listedOnce           bool // a list of its sessions came since the hub started (hadList)
	// lists decodes the manager's lists (fleet.sessions), only the sessions whose bytes changed (fleet_link.go).
	lists proto.SessionListDecoder
	// fleetList is the patch base, before local changes such as the deleted-conversation overlay. Its lock orders
	// acceptance of whole lists and patches across bus connections.
	fleetListMu sync.Mutex
	fleetList   sessioncache.FleetList
	exactLookup sessioncache.ExactLookup
	// archived holds archived rows told apart from sessions (fleet.archived / fleet.archived_patch), replaced whole.
	archived     []proto.Session
	archivedAt   map[string]int
	archivedBy   string
	archivedList sessioncache.ArchivedList
	// raws are the bytes each session of the list rawsOf names came in, by id ("" for one named twice, no entry for a
	// deleted one), when that list was decoded from them: a list kept any other way since has none (rawsFor). Never
	// changed: a new list gets a new map.
	raws   map[string]string
	rawsOf keptList
	// kept rows are the sessions' rows as last pushed, by id (encodeKept), in the sessioncache KeptBook; never
	// changed in place.
	kept      sessioncache.KeptBook
	watchers  map[string]int                 // session id -> subscribed clients
	liveTools map[string]proto.LiveToolState // pending invocations for watched sessions, guarded by mu
	// What the node was told about each session's watch (syncWatch): watchMu orders the session.watch /
	// session.unwatch calls per session (a 1-slot channel, so a wait for it can end with the caller's ctx), nodeWatch
	// is what the last of them left (absent: not watched). A slot goes when no call holds or waits for it and the
	// session is neither subscribed nor watched on the node (dropWatchSlot).
	watchMu    map[string]*watchSlot
	nodeWatch  map[string]nodeWatchState
	watchRetry sessioncache.WatchRetry
	// The web panels' open folders on this machine (fswatch.go): fswMu guards the fields below. One worker syncs the
	// node at a time, with fswPending coalescing changes made while it is out; fswForce resends even an empty set on a
	// new connection. fswSent says an empty set must still be sent (the node has a non-empty one, or a forced one
	// failed), fswWarned that a failure was logged.
	fswMu      sync.Mutex
	fswSent    bool
	fswWarned  bool
	fswRunning bool
	fswPending bool
	fswForce   bool

	lastSeq     map[string]int // session id -> latest cursor within its history
	lastHistory map[string]string
	readSched   readPriorityGate // per-machine foreground read/watch priority over bulk backfill
	// derived: a computer only a member hub has in hub.json; the center reaches it through that hub.
	derived bool

	// The manager's report (devices_reports.go): managed is set once one came for this machine (or the hub made it for
	// one the manager will report); snap is the machine as it said; connected, a call would reach the node now;
	// hookedAt, the connection the hub did its part for (devices.connected); paths, its ways for the admin page.
	managed bool
	// owner is the manager that carries it (ownership.go machineOwner) as of its last report or hand-over; "" before
	// either.
	owner     string
	snap      *proto.Machine
	connected bool
	hookedAt  time.Time
	paths     []pathInfo
}

// nodeCaller is how calls reach a node: *rpc.Peer (tests), busNode (the manager).
type nodeCaller interface {
	Call(ctx context.Context, method string, params, out any) error
	Notify(event string, params any) error
	Done() <-chan struct{}
	Close(err error)
}

// ownerID is the manager that reported m; "" before one did.
func (m *Machine) ownerID() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.owner
}

// hasCapability: m's node announced capability c (nodeproto), as its manager reported it; a node from before the
// handshake (protocol 0) has none of the later ones, a test's (no version) all.
func (m *Machine) hasCapability(c string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.info.Protocol > 0 {
		return slices.Contains(m.info.Capabilities, c)
	}
	return m.info.Version == ""
}

// announces: m's node announced capability c, as its manager reported it. Unlike hasCapability, a node the hub has
// no word of (none reported since the hub started, or a test's) has none: for a check an older node would skip.
func (m *Machine) announces(c string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.info.Protocol > 0 && slices.Contains(m.info.Capabilities, c)
}

// nodeReported: m's manager has reported m's node (its version or protocol) since the hub started. A devices manager
// that restarted without its warm file reports a zero node until the node connects again, and a hub that could not
// read its machines' entries has no report until the manager's first: until then announces says nothing of the node.
func (m *Machine) nodeReported() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.info.Protocol > 0 || m.info.Version != ""
}

// hadList: the hub has had a list of m's sessions since it started, its manager's or the one the last hub process
// handed over (startDevices). Before, a session it does not list may be one that list will have.
func (m *Machine) hadList() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.listedOnce
}

// ownerOrCarrier is m's owner, the carrier of hub.json's machines before one reported it; m.mu must not be held.
func (m *Machine) ownerOrCarrier() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return cmp.Or(m.owner, m.hub.devicesOwner())
}

func newMachine(h *Hub, cfg MachineConfig) *Machine {
	m := &Machine{cfg: cfg, hub: h, watchers: map[string]int{}, lastSeq: map[string]int{}, lastHistory: map[string]string{}}
	m.setName(cfg.Name)
	return m
}

// name is what the computer is called now: as renamed, else its entry's name, else its id.
func (m *Machine) name() string {
	if n := m.named.Load(); n != nil && *n != "" {
		return *n
	}
	return cmp.Or(m.cfg.Name, m.cfg.ID)
}

// setName renames the computer; "" leaves the name as it is.
func (m *Machine) setName(name string) {
	if name != "" {
		m.named.Store(&name)
	}
}

// kind is how the computer is reached now (its entry's kind, "" for ssh): cfg.Kind unless a switch changed it.
func (m *Machine) kind() string {
	if k := m.kindNow.Load(); k != nil {
		return *k
	}
	return m.cfg.Kind
}

// setKind takes the computer's entry's new kind (a switch from ssh to Persona Link, or back); nothing else changes.
func (m *Machine) setKind(kind string) { m.kindNow.Store(&kind) }

func (m *Machine) snapshot() proto.Machine {
	computer, browser, iphone := m.hub.extrasOf(m) // before m.mu: it takes it
	desktop := m.hub.desktopOf(m)
	m.mu.Lock()
	defer m.mu.Unlock()
	warm := m.warmLocked(time.Now())
	var s proto.Machine
	if m.snap != nil {
		s = *m.snap
		s.Name = m.name() // renamed since it was reported: as it is called now
	} else {
		// Not reported yet (the hub just started, or a test's machine): what the hub has.
		icon := m.cfg.Icon
		if icon == "" {
			icon = "laptop"
		}
		s = proto.Machine{ID: m.cfg.ID, Name: m.name(), Kind: m.kind(), Icon: icon, SSHHost: m.cfg.SSHHost,
			Hostname: m.info.Hostname, OS: m.info.OS, Arch: m.info.Arch, Home: m.info.Home, HerdrVersion: m.info.HerdrVersion,
			ClaudeVersion: m.info.ClaudeVersion, LastSeen: m.lastSeen, NodeVersion: m.info.Version, Engine: cmp.Or(m.engine, proto.EngineHerdr),
			Tailcat: m.cfg.TailcatAddr != ""}
		s.Engines = []proto.Engine{}
		if m.online || warm {
			s.Engines = append(s.Engines, m.info.Engines...)
		}
		choice := proto.EngineHostsOf(s.Engine)
		if m.engineHosts != nil {
			choice = *m.engineHosts
		}
		s.EngineHosts, s.EngineDefault = choice.Hosts, choice.Default
		s.NodeMismatch = m.online && machinecards.NodeMismatch(m.hub.version, m.info.Version)
		can, why := m.canDeployLocked()
		s.CanDeploy, s.DeployReason = &can, why
	}
	if s.SessionClear == proto.SessionClearUnreported {
		// An older manager still reports the handshake and its reconnect window.
		s.SessionClear = proto.SessionClearSupportOf(m.online && (m.snap == nil || s.Online) && m.warmUntil.IsZero() && s.NodeIncompatible == "" &&
			m.info.Protocol > 0 && slices.Contains(m.info.Capabilities, nodeproto.SessionClear))
	}
	if !m.online {
		s.SessionClear = proto.SessionClearSupportUnsupported
	}
	s.Online, s.Error = m.online || warm, m.err
	s.SessionImagePreview = m.info.Protocol > 0 && slices.Contains(m.info.Capabilities, nodeproto.SessionImagePreview)
	s.PreviewURL = m.info.Protocol > 0 && slices.Contains(m.info.Capabilities, nodeproto.PreviewURL)
	if m.lastSeen.After(s.LastSeen) { // the session lists the hub got since the manager's last report
		s.LastSeen = m.lastSeen
	}
	if s.Engines == nil {
		s.Engines = []proto.Engine{}
	}
	if s.EngineHosts == nil { // a manager older than sets: the set its single engine stands for
		c := proto.EngineHostsOf(cmp.Or(s.Engine, proto.EngineHerdr))
		s.EngineHosts, s.EngineDefault = c.Hosts, c.Default
	}
	s.Computer, s.Browser, s.IPhone = computer, browser, iphone // the system is in the manager's report (its monitoring)
	s.Desktop = desktop
	return s
}

// desktopOf is machine m's Linux or Windows desktop (VNC) as the manager reports it, nil when it reports none.
func (h *Hub) desktopOf(m *Machine) *proto.Desktop {
	d := h.extReport().Machines[m.cfg.ID].Desktop
	if d == nil {
		return nil
	}
	cp := *d
	cp.SecurityTypes = slices.Clone(d.SecurityTypes)
	return &cp
}

// canDeployLocked is whether the manager can update the machine's node from here, before it said (its own rules,
// internal/devices deploy_rpc.go): the hub machine's goes with the hub; one reached over its link or connector needs a
// node that updates itself; an offline one waits.
func (m *Machine) canDeployLocked() (bool, string) {
	if m.cfg.Kind == "local" {
		return false, i18n.T(m.hub.userLang(), "hub-machine.deploy_local")
	}
	if kind := m.kind(); (kind == kindLink || kind == kindService || m.derived) && !m.info.NodeUpdate {
		if m.info.NodeUpdateReason != "" {
			return false, m.info.NodeUpdateReason
		}
		return false, i18n.T(m.hub.userLang(), "hub-machine.deploy_upgrade_first")
	}
	if !m.online {
		return false, i18n.T(m.hub.userLang(), "hub-machine.deploy_offline")
	}
	return true, ""
}

// reconnect has the manager connect the machine's node again.
func (m *Machine) reconnect() {
	caller := m.hub.managerCaller(m.ownerOrCarrier())
	if _, err := buswire.Call(context.Background(), caller, devicewire.ReconnectMethod, devicewire.ReconnectRequest{MachineID: m.cfg.ID}); err != nil {
		m.hub.logf("[%s] reconnect: %v", m.cfg.ID, err)
	}
}

func (m *Machine) call(ctx context.Context, method string, params any, out any) (resultErr error) {
	invoked := false
	defer func() {
		if !invoked && resultErr != nil && assistantwire.TracksSessionWrite(method) {
			resultErr = rpc.NotSent(resultErr)
		}
	}()
	if err := m.deletedCall(method, params); err != nil {
		return err
	}
	m.mu.Lock()
	p := m.peer
	info := m.info
	m.mu.Unlock()
	if info.Version != "" && info.EngineHosts == nil && devicewire.IsSessionStart(method) && proto.StartHost(params) != "" {
		// An older node ignores host and would start in its engine instead (#2576): refused, nothing started.
		return &rpc.Error{Code: proto.CodeNodeOutdated, Message: i18n.T(m.hub.contextLang(ctx), "hub-machine.node_no_engine_hosts")}
	}
	if info.Version != "" && !info.ModelConfiguration && (method == "assistant.send" || method == "assistant.warm" || devicewire.IsSessionStart(method) || method == "session.send") {
		raw, _ := json.Marshal(params)
		var fields struct {
			Model       string `json:"model"`
			Fingerprint string `json:"model_fingerprint"`
		}
		_ = json.Unmarshal(raw, &fields)
		if fields.Model != "" || fields.Fingerprint != "" {
			return &rpc.Error{Code: proto.CodeNodeOutdated, Message: i18n.T(m.hub.contextLang(ctx), "hub-machine.node_no_model_config")}
		}
	}
	if p == nil {
		return fmt.Errorf("%s: %w", m.name(), errOffline)
	}
	if devicewire.IsSessionStart(method) && (info.Protocol == 0 || !slices.Contains(info.Capabilities, nodeproto.StartIdempotency)) &&
		proto.KeyOfStart(params) != "" {
		return &rpc.Error{Code: proto.CodeNodeOutdated, Message: i18n.T(m.hub.contextLang(ctx), "assistant-tasks.start_replay_requires_update")}
	}
	if proto.MissingVisitorCapability(info, params) != "" || !slices.Contains(info.Capabilities, nodeproto.VisitorCodex) && proto.VisitorCodexRequest(params) {
		return &rpc.Error{Code: proto.CodeNodeOutdated, Message: "This computer's Persona needs an update to run visitor sessions."}
	}
	select {
	case <-p.Done(): // closed, a new connection on its way: nothing was sent
		return fmt.Errorf("%s: %w", m.name(), errOffline)
	default:
	}
	invoked = true
	if err := p.Call(ctx, method, params, out); err != nil {
		return err
	}
	return m.deletedCall(method, params)
}

// reachable: a call would go out now (call answers errOffline otherwise).
func (m *Machine) reachable() bool {
	m.mu.Lock()
	p := m.peer
	managed, connected := m.managed, m.connected
	owner := cmp.Or(m.owner, m.hub.devicesOwner())
	m.mu.Unlock()
	if managed {
		return connected && m.hub.devicesUpFor(owner) // its own manager's state (devices_reports.go)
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

// notify sends the node a one-way event; events arrive in the order sent.
func (m *Machine) notify(event string, params any) error {
	m.mu.Lock()
	p := m.peer
	m.mu.Unlock()
	if p == nil {
		return fmt.Errorf("%s: %w", m.name(), errOffline)
	}
	return p.Notify(event, params)
}

// sessionList returns a copy of sessions plus archived rows.
func (m *Machine) sessionList() []proto.Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]proto.Session, 0, len(m.sessions)+len(m.archived))
	return append(append(out, m.sessions...), m.archived...)
}

// keptSessions returns the machine's session slice without copying (read-only).
func (m *Machine) keptSessions() []proto.Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sessions
}

// keptWhole returns keptSessions and archived rows without copying (read-only).
func (m *Machine) keptWhole() (list, archived []proto.Session) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sessions, m.archived
}

// session is session id as the manager listed it: in its list, else among its archived rows (archived).
func (m *Machine) session(id string) (proto.Session, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.sessions { // by index: a range value copies every (large) session it passes
		if m.sessions[i].SessionID == id {
			return m.sessions[i], true
		}
	}
	if i, ok := m.archivedAt[id]; ok {
		return m.archived[i], true
	}
	return proto.Session{}, false
}

func (m *Machine) setArchived(manager string, list []proto.Session) {
	m.takeArchivedList(nil, manager, assistantwire.FleetArchived{Sessions: list})
}
func (m *Machine) setArchivedList(manager string, list []proto.Session, incomplete bool) {
	m.takeArchivedList(nil, manager, assistantwire.FleetArchived{Sessions: list, Incomplete: incomplete})
}
func (m *Machine) takeArchivedList(epoch *byte, manager string, p assistantwire.FleetArchived) {
	m.mu.Lock()
	sessioncache.TakeArchived(&m.archived, &m.archivedAt, &m.archivedBy, &m.archivedList, epoch, manager, p)
	m.mu.Unlock()
}
func (m *Machine) applyArchivedPatch(epoch *byte, manager string, p assistantwire.FleetArchivedPatch) (bool, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return sessioncache.ApplyArchivedPatch(&m.archived, &m.archivedAt, &m.archivedList, epoch, manager, p)
}
func (m *Machine) lostArchivedPatch(epoch *byte, asked bool) {
	m.mu.Lock()
	m.archivedList.Lost(epoch, asked)
	m.mu.Unlock()
}
func (m *Machine) archivedOnlyOf(manager string) {
	m.mu.Lock()
	if m.archivedBy != manager {
		m.archived, m.archivedAt, m.archivedBy = nil, nil, ""
		m.archivedList.Reset()
	}
	m.mu.Unlock()
}

// watcherJoined/watcherLeft count app subscriptions; caller syncs node watch asynchronously (#5915).
func (m *Machine) watcherJoined(id string) {
	m.mu.Lock()
	m.watchers[id]++
	m.mu.Unlock()
}

func (m *Machine) watcherLeft(id string) {
	m.mu.Lock()
	m.watchers[id]--
	if m.watchers[id] <= 0 {
		delete(m.watchers, id)
		delete(m.liveTools, id)
		m.watchRetry.Cancel(id)
	}
	m.mu.Unlock()
}

func (m *Machine) syncUnwatch(id string) {
	ctx, cancel := context.WithTimeout(context.Background(), watchCallTimeout)
	defer cancel()
	m.syncWatch(ctx, id)
}

func (m *Machine) addWatcher(ctx context.Context, id string) {
	m.watcherJoined(id)
	m.syncWatch(ctx, id)
}
func (m *Machine) removeWatcher(id string) { m.watcherLeft(id); m.syncUnwatch(id) }

// setSessionList replaces the machine's session list and retires unsubscribed watch state.
func (m *Machine) setSessionList(list []proto.Session) { m.setSessionListRaws(list, nil) }

// setSessionListRaws is setSessionList of a list the manager's bytes were decoded into: raws[i] are the bytes list[i]
// came in (proto.SessionListDecoder), by which a push tells which sessions' rows it can send again (encodeKept); nil
// for a list that came another way.
func (m *Machine) setSessionListRaws(list []proto.Session, raws []string) {
	m.setSessionListState(list, raws, false)
}

func (m *Machine) setSessionListState(list []proto.Session, raws []string, incomplete bool) []proto.Session {
	list = sessioncache.NormalizeLegacyOrigins(list)
	var newDeletions []string
	for i := range list { // by index: a range value copies every (large) session
		if row := &list[i]; row.IsDeleted() && !m.conversationDeleted(row.SessionID) {
			newDeletions = append(newDeletions, row.SessionID)
		}
	}
	slices.Sort(newDeletions)
	newDeletions = slices.Compact(newDeletions)
	for _, id := range newDeletions {
		defer m.lockConversationResponse(id)()
	}
	m.mu.Lock()
	for i := range list {
		if row := &list[i]; row.IsDeleted() {
			if m.deletedConversations == nil {
				m.deletedConversations = map[string]proto.Session{}
			}
			m.deletedConversations[row.SessionID] = *row
		}
	}
	if incomplete {
		list, raws, m.archived, m.archivedAt = sessioncache.MergeIncompleteMachineLists(list, raws, m.archivedList.Without(m.sessions), m.archived, m.archivedAt)
		m.archivedList.Reset()
	}
	// Before the overlay: a delayed row's original bytes must not bypass its tombstone, the others' stay.
	m.raws = sessioncache.LiveRawsByID(list, raws, m.deletedConversations)
	if len(m.deletedConversations) > 0 {
		list = m.overlayDeletedLocked(list)
	}
	defer m.forgetChats(sessioncache.BotChatsGone(m.sessions, list)) // once m.mu is free
	m.sessions, m.listedOnce, m.rawsOf = list, true, keptList{}
	if m.raws != nil {
		m.rawsOf = keptListOf(list)
	}
	m.lastSeen = time.Now().UTC()
	listed := make(map[string]bool, len(list))
	for i := range list {
		listed[list[i].SessionID] = true
	}
	// An archived row told apart (archived) is still the manager's, as when it came in the list.
	gone := func(id string) bool {
		if listed[id] {
			return false
		}
		_, archived := m.archivedAt[id]
		return !archived
	}
	for id := range m.lastSeq {
		if gone(id) && !m.watchStateInUseLocked(id) {
			delete(m.lastSeq, id)
			delete(m.lastHistory, id)
		}
	}
	var unsettled []string
	for id, state := range m.nodeWatch {
		if state == nodeWatchUnknown && gone(id) && m.watchers[id] <= 0 {
			unsettled = append(unsettled, id)
		}
	}
	m.mu.Unlock()
	for _, id := range unsettled {
		go m.settleEnded(id)
	}
	return list
}

// keptList is a kept list as rawsOf names it: where its sessions are and how many. A list is never changed in place
// (Machine.sessions), so the same first session and length are the same list.
type keptList struct {
	first *proto.Session
	n     int
}

func keptListOf(list []proto.Session) keptList {
	if len(list) == 0 {
		return keptList{}
	}
	return keptList{&list[0], len(list)}
}

// rawsFor is the bytes each session of list came in, by id, when list is the kept list they were recorded for (an
// older or a decorated copy has none); only read.
func (m *Machine) rawsFor(list []proto.Session) map[string]string {
	if !proto.DecodeChangedSessions || len(list) == 0 {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rawsOf != keptListOf(list) {
		return nil
	}
	return m.raws
}

// settleEnded sends the unwatch an ended session's failed call left owed (syncWatch), then drops what the hub keeps
// for the session's watch if the node still does not list it and no app watches it: it is tried once per list that
// leaves the session out, so a node that keeps failing the unwatch of a session it ended does not keep its state for
// good. A call holding or waiting for the session's turn keeps it all (the next list tries again).
func (m *Machine) settleEnded(id string) {
	ctx, cancel := context.WithTimeout(context.Background(), watchCallTimeout)
	defer cancel()
	m.syncWatch(ctx, id)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.watchers[id] > 0 || m.listsLocked(id) {
		return
	}
	if slot := m.watchMu[id]; slot != nil {
		if slot.refs > 0 {
			return
		}
		delete(m.watchMu, id)
	}
	delete(m.nodeWatch, id)
	delete(m.lastSeq, id)
	delete(m.lastHistory, id)
}

// listsLocked reports whether the node's last list has session id, among the archived rows told apart too
// (archived); m.mu is held.
func (m *Machine) listsLocked(id string) bool {
	for i := range m.sessions {
		if m.sessions[i].SessionID == id {
			return true
		}
	}
	_, ok := m.archivedAt[id]
	return ok
}

// watchStateInUseLocked reports whether an app watches session id or the node may be watching it; m.mu is held.
func (m *Machine) watchStateInUseLocked(id string) bool {
	_, told := m.nodeWatch[id]
	return m.watchers[id] > 0 || told
}

// watchCallTimeout bounds each session.watch / session.unwatch call, so a node that never answers holds a session's
// watchLock for at most this long. A variable for the tests.
var watchCallTimeout = 10 * time.Second

// nodeWatchState is what the node was told about a session's watch. The zero value is not watched.
type nodeWatchState int

const (
	nodeUnwatched nodeWatchState = iota
	nodeWatching
	nodeWatchUnknown // the last session.watch / session.unwatch failed: either may hold, the next sync sends again
)

// watchSlot is session id's watchLock: sem is the 1-slot turn, refs the calls holding or waiting for it. The count
// keeps a slot from being dropped while a waiter has it, which would let a second slot give out a concurrent turn.
type watchSlot struct {
	sem  chan struct{}
	refs int
}

// watchLock takes the lock that orders what the node is asked about session id's watch, giving up when ctx ends
// first (false). The returned func releases it.
func (m *Machine) watchLock(ctx context.Context, id string) (func(), bool) {
	m.mu.Lock()
	if m.watchMu == nil {
		m.watchMu = map[string]*watchSlot{}
	}
	slot := m.watchMu[id]
	if slot == nil {
		slot = &watchSlot{sem: make(chan struct{}, 1)}
		m.watchMu[id] = slot
	}
	slot.refs++
	m.mu.Unlock()
	select {
	case slot.sem <- struct{}{}:
		return func() {
			<-slot.sem
			m.dropWatchSlot(id, slot)
		}, true
	case <-ctx.Done():
		m.dropWatchSlot(id, slot)
		return nil, false
	}
}

// dropWatchSlot ends one call's hold on (or wait for) session id's slot, and drops the slot when it was the last and
// the session's watch is idle: no app subscribed and nothing told to the node.
func (m *Machine) dropWatchSlot(id string, slot *watchSlot) {
	m.mu.Lock()
	defer m.mu.Unlock()
	slot.refs--
	if slot.refs == 0 && m.watchMu[id] == slot && !m.watchStateInUseLocked(id) {
		delete(m.watchMu, id)
	}
}

// syncWatch makes the node watch session id when an app is subscribed to it and stop when none is. The calls for one
// session go one at a time, and each looks at the subscriber count when its turn comes: the watch of an app that
// subscribes while the last one's unwatch is on its way goes after it, not before (the node ignores a watch for a
// session it watches, so the unwatch arriving second would leave the subscriber with no live items).
//
// A caller whose ctx ends while another call holds the turn gives up waiting: the holder looks at the count again
// when its call is done and sends what changed meanwhile (syncWatchLocked), so no change is lost.
func (m *Machine) syncWatch(ctx context.Context, id string) { _ = m.syncWatchErr(ctx, id) }

func (m *Machine) syncWatchErr(ctx context.Context, id string) error {
	unlock, ok := m.watchLock(ctx, id)
	if !ok {
		return ctx.Err()
	}
	defer unlock()
	return m.syncWatchLocked(ctx, id)
}

func (m *Machine) syncWatchWithRetry(ctx context.Context, id string) {
	retryable := func(err error) bool { return sessioncache.NodeUnavailable(err) && !errors.Is(err, errOffline) }
	active := func() bool { return (m.hub == nil || !m.hub.stopping.Load()) && m.reachable() }
	if err := m.syncWatchErr(ctx, id); !retryable(err) || !active() {
		return
	}
	m.mu.Lock()
	retry, p := m.watchers[id] > 0 && m.nodeWatch[id] == nodeWatchUnknown, m.peer
	m.mu.Unlock()
	if !retry {
		return
	}
	var parent context.Context
	if m.hub != nil {
		parent = m.hub.deployCtx
	}
	var done <-chan struct{}
	if p != nil {
		done = p.Done()
	}
	m.watchRetry.Schedule(parent, id, done, func(rctx context.Context) bool {
		if !active() {
			return true
		}
		m.mu.Lock()
		want := m.watchers[id] > 0 && m.nodeWatch[id] != nodeWatching
		m.mu.Unlock()
		if !want {
			return true
		}
		rerr := m.syncWatchErr(rctx, id)
		m.mu.Lock()
		settled := m.watchers[id] == 0 || m.nodeWatch[id] == nodeWatching
		m.mu.Unlock()
		return settled || (rerr != nil && !retryable(rerr)) || !active()
	})
}

func (m *Machine) recoverUnknownWatches() {
	if m.hub != nil && m.hub.stopping.Load() {
		return
	}
	m.mu.Lock()
	var ids []string
	for id, state := range m.nodeWatch {
		if state == nodeWatchUnknown && m.watchers[id] > 0 {
			ids = append(ids, id)
		}
	}
	m.mu.Unlock()
	for _, id := range ids {
		ctx := context.Background()
		if m.hub != nil && m.hub.deployCtx != nil {
			ctx = m.hub.deployCtx
		}
		go m.syncWatchWithRetry(ctx, id)
	}
}

func (m *Machine) backlogTip(cache *sessioncache.Cache, key sessioncache.Key, sid string) sessioncache.BacklogTip {
	row, _ := m.session(sid)
	m.mu.Lock()
	seq, hist := m.lastSeq[sid], m.lastHistory[sid]
	m.mu.Unlock()
	return sessioncache.BuildBacklogTip(cache, key, seq, hist, row.Status, row.State, row.Rev)
}

// syncWatchLocked is syncWatch with session id's watchLock held. It sends calls until the node was told what the
// subscriber count wants or a call fails (the next sync sends again then).
func (m *Machine) syncWatchLocked(ctx context.Context, id string) error {
	for first := true; ; first = false {
		if !first {
			// A later round is for subscribers that came or went meanwhile, not for this caller's connection.
			ctx = context.Background()
		}
		if more, err := m.syncWatchOnce(ctx, id); !more {
			return err
		}
	}
}

// syncWatchOnce sends the one call session id's watch needs now, if any, and records what it left. It reports whether
// a call went out and succeeded (another may be needed: the count may have changed while it was on its way).
func (m *Machine) syncWatchOnce(ctx context.Context, id string) (bool, error) {
	m.mu.Lock()
	want := m.watchers[id] > 0
	state := m.nodeWatch[id]
	since, history := m.lastSeq[id], m.lastHistory[id]
	m.mu.Unlock()
	var method string
	var params map[string]any
	switch {
	case want && state != nodeWatching:
		method, params = "session.watch", map[string]any{"session_id": id, "since_seq": since}
		if history != "" {
			params["history"] = history
		}
	case !want && state != nodeUnwatched:
		method, params = "session.unwatch", map[string]any{"session_id": id}
		ctx = context.Background() // not the leaving app's connection
	default:
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, watchCallTimeout)
	defer cancel()
	defer m.hub.enterForegroundRead(m)()
	err := m.call(ctx, method, params, nil)
	next := nodeUnwatched
	switch {
	case err != nil:
		next = nodeWatchUnknown
		if !errors.Is(err, errOffline) {
			m.hub.logf("[%s] %s %s: %v", m.cfg.ID, method, id, err)
		}
	case want:
		next = nodeWatching
	}
	m.mu.Lock()
	if m.nodeWatch == nil {
		m.nodeWatch = map[string]nodeWatchState{}
	}
	if next == nodeUnwatched {
		delete(m.nodeWatch, id)
	} else {
		m.nodeWatch[id] = next
	}
	m.mu.Unlock()
	return err == nil, err
}

// watchAgainFresh syncs session id's watch with a manager that is new: it watches nothing yet, whatever the old one
// was told.
func (m *Machine) watchAgainFresh(ctx context.Context, id string) {
	unlock, ok := m.watchLock(ctx, id)
	if !ok {
		m.hub.logf("[%s] watch %s again: an earlier session.watch / session.unwatch is still on its way", m.cfg.ID, id)
		return
	}
	defer unlock()
	m.mu.Lock()
	delete(m.nodeWatch, id)
	m.mu.Unlock()
	_ = m.syncWatchLocked(ctx, id)
}

func (m *Machine) onEvent(event string, params json.RawMessage) {
	switch event {
	case "fs.changed": // a folder or Git directory a web panel has open changed (fswatch.go)
		var p struct {
			Dirs []string `json:"dirs"`
			Git  []string `json:"git"`
		}
		if json.Unmarshal(params, &p) == nil {
			m.hub.fsChanged(m.cfg.ID, p.Dirs, p.Git)
		}
	case "sessions.revs":
		var p struct {
			Revs map[string]int64 `json:"revs"`
		}
		if json.Unmarshal(params, &p) != nil || len(p.Revs) == 0 {
			return
		}
		m.mu.Lock()
		described := m.rawsOf == keptListOf(m.sessions)
		m.sessions = slices.Clone(m.sessions) // the kept list may be being read (keptSessions)
		for i := range m.sessions {
			if r, ok := p.Revs[m.sessions[i].SessionID]; ok {
				m.sessions[i].Rev = r
			}
		}
		if described {
			// Each session is still what its bytes give but for its rev, which its kept row is checked against too
			// (encodeKept): the sessions whose rev changed are encoded again, the others' rows still hold.
			m.rawsOf = keptListOf(m.sessions)
		}
		// An archived row told apart (archived) takes its rev as it did in the list: a lookup by id reads it.
		cloned := false
		for id, r := range p.Revs {
			if i, ok := m.archivedAt[id]; ok {
				if !cloned {
					m.archived, cloned = slices.Clone(m.archived), true // replaced whole, never changed in place
				}
				m.archived[i].Rev = r
			}
		}
		m.mu.Unlock()
		// Every app, not only those watching: this is what lets them pull a session before it is opened.
		m.hub.broadcast(proto.NewRevsEvent(wireids.MachineID(m.cfg.ID), p.Revs))
		m.hub.reindexSessions(m)
	case "session.items":
		var p struct {
			SessionID string       `json:"session_id"`
			Items     []proto.Item `json:"items"`
			MoreAfter bool         `json:"more_after"`
			BatchMore bool         `json:"batch_more"`
			itemSpan
		}
		// A batch without items still matters when it has a span: it moves the apps' "complete up to" forward.
		if json.Unmarshal(params, &p) != nil || (len(p.Items) == 0 && p.ToSeq == nil) {
			return
		}
		last := 0
		if len(p.Items) > 0 {
			last = p.Items[len(p.Items)-1].Seq
		}
		if p.ToSeq != nil {
			last = max(last, *p.ToSeq)
		}
		if p.CommittedToSeq != nil && *p.CommittedToSeq < last {
			last = max(0, *p.CommittedToSeq)
		}
		m.mu.Lock()
		reset := (p.FromSeq != nil && *p.FromSeq == 0) || (p.History != "" && p.History != m.lastHistory[p.SessionID])
		if reset || last > m.lastSeq[p.SessionID] {
			m.lastSeq[p.SessionID] = last
		}
		if p.History != "" {
			m.lastHistory[p.SessionID] = p.History
		}
		m.mu.Unlock()
		row, listed := m.session(p.SessionID)
		m.hub.sessionCache.ApplyPushFrame(sessioncache.NewKey(m.cfg.ID, p.SessionID),
			sessioncache.NewSession(listed, listed && row.Assistant && row.PaneID == "",
				m.conversationDeleted(p.SessionID) || listed && row.IsDeleted(), row.Rev),
			sessioncache.NewSpan(p.History, p.FromSeq, p.ToSeq, p.ClearFloorSeq), p.MoreAfter, p.BatchMore, p.CommittedToSeq, p.Items)
		p.Items = m.hub.withInjected(p.Items)
		m.hub.ttft.Annotate(m.cfg.ID, p.SessionID, p.Items, true)
		m.hub.itemsToSubscribers(m.cfg.ID, p.SessionID, p.Items, p.itemSpan, p.MoreAfter, p.BatchMore)
	case "session.screen":
		var p struct {
			SessionID string `json:"session_id"`
			Text      string `json:"text"`
			Status    string `json:"status"`
		}
		if json.Unmarshal(params, &p) != nil {
			return
		}
		m.hub.toSubscribers(m.cfg.ID, p.SessionID, screenPush{Type: "screen", MachineID: m.cfg.ID, SessionID: p.SessionID,
			Text: p.Text, Status: p.Status, TS: time.Now().UTC()})
	case "session.live_tools":
		var p struct {
			SessionID string `json:"session_id"`
			proto.LiveToolState
		}
		if json.Unmarshal(params, &p) == nil && p.SessionID != "" && p.Tools != nil {
			m.setLiveTools(p.SessionID, p.LiveToolState)
		}
	case "session.live": // a working Claude's status line as it is now: not kept, not replayed (docs/protocol/protocol.md "Live status")
		var p struct {
			SessionID string             `json:"session_id"`
			Live      *proto.SessionLive `json:"live"`
		}
		if json.Unmarshal(params, &p) == nil && p.SessionID != "" {
			m.hub.toSubscribersWith(m.cfg.ID, p.SessionID, proto.FeatureSessionLive,
				livePush{Type: "live", MachineID: m.cfg.ID, SessionID: p.SessionID, Live: p.Live})
		}
	case "terminal.frame":
		m.hub.onTerminalFrame(m.cfg.ID, params)
	case "herdr.client.data":
		m.hub.onHerdrClientData(m.cfg.ID, params)
	case "herdr.client.end":
		m.hub.onHerdrClientEnd(m.cfg.ID, params)
	case "herdr.focus.changed":
		m.hub.onHerdrFocus(m.cfg.ID, params)
	case "terminal.end":
		var p struct {
			SessionID string `json:"session_id"`
			Error     string `json:"error"`
			Control   bool   `json:"control"`
			Taken     bool   `json:"taken"`
			TakenBack bool   `json:"taken_back"` // someone at the computer took a fitted terminal back
		}
		if json.Unmarshal(params, &p) != nil {
			return
		}
		if p.Control {
			m.hub.terminalControlEndedBy(m.cfg.ID, p.SessionID, p.Error, p.Taken, p.TakenBack)
		} else {
			m.hub.terminalEnded(m.cfg.ID, p.SessionID, p.Error, nil)
		}
	case "session.delta":
		var p struct {
			SessionID string `json:"session_id"`
			Text      string `json:"text"`
			ItemID    string `json:"item_id"`
		}
		if json.Unmarshal(params, &p) == nil {
			if p.Text == "" {
				p.ItemID = ""
			}
			m.hub.ttft.Delta(m.cfg.ID, p.SessionID, p.Text, time.Now())
			m.hub.rememberLiveTextItem(m.cfg.ID, p.SessionID, p.Text, p.ItemID)
			m.hub.toSubscribers(m.cfg.ID, p.SessionID, deltaPush{ItemID: p.ItemID, Type: "delta", MachineID: m.cfg.ID, SessionID: p.SessionID, Text: p.Text})
		}
	case "codex.inventory":
		if !m.codexInventoryHanded() {
			m.hub.logf("[%s] Codex inventory from a connection the hub has not handed its own yet: not kept", m.cfg.ID)
			return
		}
		m.rememberCodexInventory(params)
	case "session.echo":
		m.recordEcho(params)
	case "hook.event": // what it says of the session's turn is the manager's (assistant/fleet.go); the apps see it
		var p map[string]any
		if json.Unmarshal(params, &p) == nil {
			p["type"] = "hook_event"
			p["machine_id"] = m.cfg.ID
			m.hub.broadcast(p)
			if sid, _ := p["session_id"].(string); p["event"] == "Stop" {
				m.hub.ttft.Completed(m.cfg.ID, sid)
				m.hub.agentTurnEnded(m.cfg.ID, sid) // the extensions' agent.changed (agent_changed.go)
			}
		}
	}
}

// onRequest answers what is the hub's of a node's requests (devices.request): personad notify on the machine. The
// interactions, the MCP tools and assistant.lark are the manager's (assistant/fleet.go).
func (m *Machine) onRequest(ctx context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case "session.model_input":
		return clientop.RecordModelInput(ctx, m.hub.store, m.cfg.ID, params)
	case "notify": // personad notify on this machine (node/scriptcli.go)
		return m.scriptNotify(params)
	case assistantwire.MethodViewCheck:
		return m.checkAssistantView(params)
	}
	return nil, fmt.Errorf("unknown method %s", method)
}

func (m *Machine) isOnline() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.online
}
