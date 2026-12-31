package node

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/errreport"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/bridgehub"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/node/agentexec/remotedriver"
	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/resident"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/runtimepkg"
)

// RuntimeHost serves runtime connections and owns their registrations; a resident starts it once and attaches each manager session, and runtimes can register without a manager.
type RuntimeHost struct {
	// Only the standalone node owned by a local slot can transfer a companion.
	slotRelease func() bool

	reg     *runtimeRegistry
	dataDir string
	path    string
	version string
	logger  *log.Logger
	// pipe is the named pipe runtimes the node starts dial on Windows (runtimepipe_windows.go); "" elsewhere, or
	// when it could not be made. Set before any runtime starts, then fixed.
	pipe          string
	pipePublished bool

	mu                   sync.Mutex
	hub                  sessionexec.ConnectionRef[runtimeEndpoint]
	hubSeq               uint64                          // monotonic attach/detach transition counter
	hubEpoch             uint64                          // monotonic hub-connection epoch incremented on every attach
	keepSeq              uint64                          // monotonic keep_sessions update counter
	keepSessions         []string                        // latest sorted kept session IDs from node.configure keep_sessions
	releaseGates         func([]string)                  // survives gaps between hub connections
	leaseDisconnectGrace time.Duration                   // zero: runtimeLeaseDisconnectGrace (tests doctor.Shorten it)
	pendingReleases      map[string]*pendingLeaseRelease // runtime id -> deferred disconnect release while same instance may reconnect
	closed               bool                            // host stopped; no new deferred timers are armed
	hubGate              runtimereg.HubGate              // when the hub went away, for mcp.call to wait out a switch
	lastCompanionCheck   time.Time                       // batches nearby startup timeouts into one socket check

	// The daemons it dials (daemons.go), by id: their ids are reserved against runtimes on the socket.
	dmu        sync.Mutex
	daemons    map[string]*daemonRun
	daemonsSum [32]byte      // daemons.json as last applied
	dtimes     daemonTimings // zero: defaultDaemonTimings (tests make them quick)

	// Companion and engine bridges run for the lifetime of the local services.
	ctx         context.Context
	socketCheck chan<- struct{}
	// bridges indexes every driver capability bridge by AdapterKey; adding a
	// driver is one bridgeDrivers row, not a RuntimeHost field (bridgehub).
	bridges      bridgehub.Registry
	remoteBridge *remotedriver.Bridge // W7-2c dynamic relay drivers; nil until SetDriverRegistry
	// orcaBots is what the Orca bridge last learned of the computer's bots for the session list (orcabots.go); nil
	// while it runs no bridge or knows of no bot with a listed Home Chat.
	orcaBots atomic.Pointer[orcahost.BotHomes]
	// orcaChats are the Orca chats the bridge lists, Orca session id → Persona session id, for the workers they dispatch
	// (orcaworkers.go); nil while it runs no bridge.
	orcaChats      atomic.Pointer[map[string]string]
	autoCompanions bool
	bgWG           sync.WaitGroup
	closeWait      time.Duration // zero: runtimePipeCloseTimeout (tests doctor.Shorten it)
}

func (rh *RuntimeHost) waitDone() {
	if rh != nil {
		rh.bgWG.Wait()
	}
}

// NewRuntimeHost takes the node's data directory and the runtime endpoint address. Attach starts it.
func NewRuntimeHost(version, dataDir, path string) *RuntimeHost {
	rh := &RuntimeHost{reg: newRuntimeRegistry(), dataDir: dataDir, path: path, version: version, logger: log.New(errreport.Stderr, "node: ", log.LstdFlags|log.Lmsgprefix)}
	rh.reg.logf, rh.reg.cards = rh.logger.Printf, resident.NewCardTimes(dataDir)
	rh.registerBridges()
	return rh
}

// bridgeDriver is one assembly row: family is the stable engine/runtime id on the wire, engine the proto engine id for engine drivers ("" for companions); method expressions keep bespoke lifecycle impls unchanged.
type bridgeDriver struct {
	family   string
	engine   string
	newState func() any
	enable   func(*RuntimeHost, bool)
	stop     func(*RuntimeHost, string)
}

// bridgeDrivers is the single catalog in preserved shutdown order: companions
// (reverse of bridgeCompanionStart), then engines in engine order.
var bridgeDrivers = []bridgeDriver{
	{family: cursor.ECursorACPRuntimeID, newState: func() any { return &cursorACPBridgeState{} }, enable: (*RuntimeHost).setCursorACPBridge, stop: (*RuntimeHost).stopCursorACPBridge},
	{family: agyDesktopRuntimeID, newState: func() any { return &agyDesktopBridge{} }, enable: (*RuntimeHost).setAgyDesktopBridge, stop: func(rh *RuntimeHost, _ string) { rh.setAgyDesktopBridge(false) }},
	{family: kiroRuntimeID, newState: func() any { return &kiroBridge{} }, enable: (*RuntimeHost).setKiroBridge, stop: func(rh *RuntimeHost, _ string) { rh.setKiroBridge(false) }},
	{family: opencodeRuntimeID, newState: func() any { return &opencodeBridge{} }, enable: (*RuntimeHost).setOpencodeBridge, stop: func(rh *RuntimeHost, _ string) { rh.setOpencodeBridge(false) }},
	{family: agyRuntimeID, newState: func() any { return &agyBridge{} }, enable: (*RuntimeHost).setAgyBridge, stop: func(rh *RuntimeHost, _ string) { rh.setAgyBridge(false) }},
	{family: proto.EnginePaseo, engine: proto.EnginePaseo, newState: func() any { return &paseoBridge{} }, enable: (*RuntimeHost).setPaseoBridge, stop: (*RuntimeHost).stopPaseoBridge},
	{family: proto.EngineOrca, engine: proto.EngineOrca, newState: func() any { return &orcaBridgeState{} }, enable: (*RuntimeHost).setOrcaBridge, stop: (*RuntimeHost).stopOrcaBridge},
	{family: proto.EngineCindy, engine: proto.EngineCindy, newState: func() any { return &cindyBridgeState{} }, enable: (*RuntimeHost).setCindyBridge, stop: (*RuntimeHost).stopCindyBridge},
	{family: proto.EngineT3Code, engine: proto.EngineT3Code, newState: func() any { return &t3codeBridgeState{} }, enable: (*RuntimeHost).setT3CodeBridge, stop: (*RuntimeHost).stopT3CodeBridge},
}

// bridgeCompanionStart is the preserved auto-companion startup order.
var bridgeCompanionStart = []string{agyRuntimeID, opencodeRuntimeID, kiroRuntimeID, agyDesktopRuntimeID, cursor.ECursorACPRuntimeID}

func (rh *RuntimeHost) registerBridges() {
	for _, d := range bridgeDrivers {
		rh.bridges.MustRegister(bridgehub.NewEntry(bridgehub.LocalKey(d.family), d.family, d.newState(),
			func(on bool) { d.enable(rh, on) }, func(reason string) { d.stop(rh, reason) }))
	}
}

// Typed accessors return the registry-owned stable state pointer, so callers
// keep their existing lock/state usage. White-box hosts lazily get a zero state.
func (rh *RuntimeHost) paseo() *paseoBridge {
	return bridgehub.StateAs[paseoBridge](&rh.bridges, bridgehub.LocalKey(proto.EnginePaseo))
}
func (rh *RuntimeHost) orca() *orcaBridgeState {
	return bridgehub.StateAs[orcaBridgeState](&rh.bridges, bridgehub.LocalKey(proto.EngineOrca))
}
func (rh *RuntimeHost) cindy() *cindyBridgeState {
	return bridgehub.StateAs[cindyBridgeState](&rh.bridges, bridgehub.LocalKey(proto.EngineCindy))
}
func (rh *RuntimeHost) t3code() *t3codeBridgeState {
	return bridgehub.StateAs[t3codeBridgeState](&rh.bridges, bridgehub.LocalKey(proto.EngineT3Code))
}
func (rh *RuntimeHost) agy() *agyBridge {
	return bridgehub.StateAs[agyBridge](&rh.bridges, bridgehub.LocalKey(agyRuntimeID))
}
func (rh *RuntimeHost) agyDesktop() *agyDesktopBridge {
	return bridgehub.StateAs[agyDesktopBridge](&rh.bridges, bridgehub.LocalKey(agyDesktopRuntimeID))
}
func (rh *RuntimeHost) opencode() *opencodeBridge {
	return bridgehub.StateAs[opencodeBridge](&rh.bridges, bridgehub.LocalKey(opencodeRuntimeID))
}
func (rh *RuntimeHost) kiro() *kiroBridge {
	return bridgehub.StateAs[kiroBridge](&rh.bridges, bridgehub.LocalKey(kiroRuntimeID))
}
func (rh *RuntimeHost) cursorACP() *cursorACPBridgeState {
	return bridgehub.StateAs[cursorACPBridgeState](&rh.bridges, bridgehub.LocalKey(cursor.ECursorACPRuntimeID))
}

// bridgeContext returns the cancellable context a bridge loop runs under,
// defaulting to background for a white-box host without a host context.
func (rh *RuntimeHost) bridgeContext() (context.Context, context.CancelFunc) {
	base := rh.ctx
	if base == nil {
		base = context.Background()
	}
	return context.WithCancel(base)
}

// stopEngineBridge runs the shared ordered shutdown; the unlock/relock around <-done is deliberate so a loop exit taking mu finishes without the stopper holding mu.
func (rh *RuntimeHost) stopEngineBridge(name string, lifecycleMu, mu *sync.Mutex, cancel *context.CancelFunc, done *chan struct{}, reason string) {
	lifecycleMu.Lock()
	defer lifecycleMu.Unlock()
	mu.Lock()
	defer mu.Unlock()
	if *cancel == nil {
		return
	}
	(*cancel)()
	*cancel = nil
	wait := *done
	mu.Unlock()
	<-wait
	mu.Lock()
	if reason != "" && rh.logger != nil {
		rh.logger.Printf("%s bridge: stopped (%s)", name, reason)
	}
}

func (rh *RuntimeHost) current() runtimeEndpoint {
	rh.mu.Lock()
	defer rh.mu.Unlock()
	return rh.hub.Load()
}

// watchesOf is the book of watched sessions of the hub connection binding stands for, nil (an ended book) for none or
// one that was replaced: what was begun for it must not touch the next one's watches.
func (rh *RuntimeHost) watchesOf(binding *sessionexec.Binding[runtimeEndpoint]) *runtimereg.Watches {
	book := rh.reg.watches.Load() // before the look at the binding: attach binds first, then renews the book
	if !binding.Current() {
		return nil
	}
	return book
}

// attach makes n the Node serving the hub: it lists and drives the runtimes' sessions from now on. What the last hub
// connection watched is forgotten (the new one watches afresh); runtimes hear that a hub is there.
func (rh *RuntimeHost) attach(n runtimeEndpoint, keepSessions ...[]string) func() {
	var initialKeep []string
	if len(keepSessions) > 0 {
		initialKeep = keepSessions[0]
	}
	release, peer := n.gateReleaser(), n.runtimePeer()
	rh.mu.Lock()
	n.useRuntimeHost(rh)
	if rh.hub.Load() != n {
		rh.reg.clearAssistantPIDs()
	}
	binding := rh.hub.Bind(n)
	rh.hubGate.Up()
	rh.hubSeq, rh.hubEpoch = rh.hubSeq+1, rh.hubEpoch+1
	seq, epoch := rh.hubSeq, rh.hubEpoch
	var keepSeq uint64
	var keepList []string
	if len(initialKeep) > 0 && !slices.Equal(rh.keepSessions, initialKeep) {
		rh.keepSessions, rh.keepSeq = initialKeep, rh.keepSeq+1
		keepSeq, keepList = rh.keepSeq, slices.Clone(rh.keepSessions)
	}
	rh.reg.setHostOff(n.engineHostOff)
	rh.reg.cards.SetPeer(peer)
	rh.reg.renewWatches()
	if release != nil {
		rh.releaseGates = release
	}
	rh.mu.Unlock()
	rh.reg.cards.Flush(peer)
	rh.notifyHub(seq, epoch, true)
	if keepSeq > 0 {
		rh.notifyKeep(keepSeq, keepList)
	}
	return func() { rh.detach(binding) }
}

// A delayed detach cannot remove a new generation, even on the same endpoint.
func (rh *RuntimeHost) detach(binding *sessionexec.Binding[runtimeEndpoint]) {
	release := binding.Value().gateReleaser()
	rh.mu.Lock()
	if !binding.Release() {
		rh.mu.Unlock()
		return
	}
	if release != nil {
		rh.releaseGates = release
	}
	rh.reg.setHostOff(nil)
	rh.reg.cards.SetPeer(nil)
	rh.hubGate.Down(time.Now())
	rh.hubSeq++
	seq, epoch := rh.hubSeq, rh.hubEpoch
	rh.reg.clearAssistantPIDs()
	rh.reg.renewWatches()
	rh.mu.Unlock()
	rh.notifyHub(seq, epoch, false)
}

// awaitHub returns the serving Node, waiting out a planned hub switch within hubGate's window.
func (rh *RuntimeHost) awaitHub(ctx context.Context) runtimeEndpoint {
	ep, _ := runtimereg.AwaitHub(ctx, func() (runtimeEndpoint, bool, <-chan struct{}, time.Duration) {
		rh.mu.Lock()
		defer rh.mu.Unlock()
		if n := rh.hub.Load(); n != nil {
			return n, true, nil, 0
		}
		back, left := rh.hubGate.WaitState(time.Now())
		return nil, false, back, left
	}, func() (runtimeEndpoint, bool) {
		n := rh.current()
		return n, n != nil
	})
	return ep
}

// runtimeLeaseDisconnectGrace keeps session-scoped gate proxy leases alive across a brief non-overlapping socket
// disconnect so a surviving companion process (runtime-sdk RETRY_PRESENT = 1s) reconnecting with the same instance
// keeps its live Assistant workers' proxy URLs working, while still reclaiming leases if it never returns.
const runtimeLeaseDisconnectGrace = 15 * time.Second

type pendingLeaseRelease struct {
	instance string
	sessions []string
	timer    *time.Timer
}

func (rh *RuntimeHost) leaseGrace() time.Duration {
	if rh.leaseDisconnectGrace > 0 {
		return rh.leaseDisconnectGrace
	}
	return runtimeLeaseDisconnectGrace
}

func (rh *RuntimeHost) releaseSessionGates(sessions []string) {
	if len(sessions) == 0 {
		return
	}
	rh.mu.Lock()
	n, release := rh.hub.Load(), rh.releaseGates
	rh.mu.Unlock()
	if n != nil {
		if current := n.gateReleaser(); current != nil {
			release = current
		}
	}
	if release != nil {
		release(sessions)
	}
}

func (rh *RuntimeHost) scheduleSessionGateRelease(h *runtimeConn, procID osproc.ProcIdentity, released []string) {
	if len(released) == 0 {
		return
	}
	h.mu.Lock()
	id, instance, pid := h.hello.Runtime, h.hello.Instance, h.pid
	h.mu.Unlock()
	dead := pid > 0 && procID.Start != "" && !procID.StillIs(pid)

	var immediate []string
	rh.mu.Lock()
	if id == "" || rh.closed {
		immediate = released
	} else if activeInst, connected := rh.reg.activeInstance(id); connected {
		// Another connection for id is already active: same-instance reconnect preserves leases, and
		// different-instance takeover already handled replacement in onRuntimeHello.
		_ = activeInst
	} else if dead {
		immediate = released
		if prev := rh.pendingReleases[id]; prev != nil {
			prev.timer.Stop()
			delete(rh.pendingReleases, id)
			immediate = runtimeextras.MergeUniqueStrings(prev.sessions, immediate)
		}
	} else {
		if rh.pendingReleases == nil {
			rh.pendingReleases = map[string]*pendingLeaseRelease{}
		}
		sessions := released
		if prev := rh.pendingReleases[id]; prev != nil {
			prev.timer.Stop()
			if prev.instance != "" && instance != "" && prev.instance != instance {
				immediate = prev.sessions
			} else {
				sessions = runtimeextras.MergeUniqueStrings(prev.sessions, sessions)
			}
		}
		entry := &pendingLeaseRelease{instance: instance, sessions: sessions}
		grace := rh.leaseGrace()
		entry.timer = time.AfterFunc(grace, func() { rh.expirePendingLeaseRelease(id, entry) })
		rh.pendingReleases[id] = entry
	}
	rh.mu.Unlock()
	rh.releaseSessionGates(immediate)
}

func (rh *RuntimeHost) expirePendingLeaseRelease(id string, entry *pendingLeaseRelease) {
	rh.mu.Lock()
	if rh.pendingReleases[id] != entry {
		rh.mu.Unlock()
		return
	}
	if activeInst, connected := rh.reg.activeInstance(id); connected && (activeInst == "" || entry.instance == "" || activeInst == entry.instance) {
		delete(rh.pendingReleases, id)
		rh.mu.Unlock()
		return
	}
	delete(rh.pendingReleases, id)
	sessions := rh.reg.unownedSessions(entry.sessions)
	rh.mu.Unlock()
	rh.releaseSessionGates(sessions)
}

func (rh *RuntimeHost) onRuntimeHello(id, instance string, replacedSessions []string) {
	var toRelease []string
	rh.mu.Lock()
	if prev := rh.pendingReleases[id]; prev != nil {
		prev.timer.Stop()
		delete(rh.pendingReleases, id)
		if prev.instance != "" && instance != "" && prev.instance != instance {
			toRelease = append(toRelease, prev.sessions...)
		}
	}
	rh.mu.Unlock()
	toRelease = runtimeextras.MergeUniqueStrings(toRelease, replacedSessions)
	rh.releaseSessionGates(toRelease)
}

func (rh *RuntimeHost) cancelPendingLeaseReleases() {
	rh.mu.Lock()
	rh.closed = true
	for id, entry := range rh.pendingReleases {
		entry.timer.Stop()
		delete(rh.pendingReleases, id)
	}
	rh.mu.Unlock()
}

// setKeepSessions records the node's kept session IDs and pushes runtime.keep to connected local runtimes.
func (rh *RuntimeHost) setKeepSessions(ids []string) {
	rh.mu.Lock()
	if rh.keepSeq > 0 && slices.Equal(rh.keepSessions, ids) {
		rh.mu.Unlock()
		return
	}
	rh.keepSessions = slices.Clone(ids)
	rh.keepSeq++
	seq, list := rh.keepSeq, slices.Clone(rh.keepSessions)
	rh.mu.Unlock()
	rh.notifyKeep(seq, list)
}

func (rh *RuntimeHost) notifyKeep(seq uint64, list []string) {
	for _, h := range rh.reg.ready() {
		if h.isDaemon() {
			continue
		}
		h.enqueueKeep(seq, list)
	}
}

// notifyHub schedules per-connection ordered runtime.hub notifications without blocking
// healthy runtimes behind a slow/wedged peer and without holding rh.mu across writes.
func (rh *RuntimeHost) notifyHub(seq, epoch uint64, connected bool) {
	for _, h := range rh.reg.ready() {
		h.enqueueHub(seq, epoch, connected)
	}
}

// releaseHubAfterHello unblocks per-connection runtime.hub and runtime.keep delivery once the
// runtime.hello reply has been written to the wire, reconciling any update that raced with hello.
func (rh *RuntimeHost) releaseHubAfterHello(h *runtimeConn) {
	rh.mu.Lock()
	seq, epoch, connected := rh.hubSeq, rh.hubEpoch, rh.hub.Load() != nil
	keepSeq, keepList := rh.keepSeq, slices.Clone(rh.keepSessions)
	rh.mu.Unlock()
	h.mu.Lock()
	if h.hubHolders > 0 {
		h.hubHolders--
	}
	var startHub, startKeep bool
	if h.ready && h.hubHolders == 0 {
		if seq > h.hubTargetSeq {
			h.hubTargetSeq = seq
			h.hubTargetEpoch = epoch
			h.hubTargetConn = connected
		}
		startHub = h.tryStartHubDrainLocked()
		if h.daemon == "" && keepSeq > h.keepTargetSeq {
			h.keepTargetSeq = keepSeq
			h.keepTarget = keepList
		}
		startKeep = h.tryStartKeepDrainLocked()
	}
	h.mu.Unlock()
	if startHub {
		go h.drainHubNotifications()
	}
	if startKeep {
		go h.drainKeepNotifications()
	}
}

func (h *runtimeConn) enqueueKeep(seq uint64, list []string) {
	if h == nil || h.peer == nil {
		return
	}
	h.mu.Lock()
	if h.hubClosed || h.daemon != "" || seq <= h.keepTargetSeq {
		h.mu.Unlock()
		return
	}
	h.keepTargetSeq = seq
	h.keepTarget = slices.Clone(list)
	start := h.tryStartKeepDrainLocked()
	h.mu.Unlock()
	if start {
		go h.drainKeepNotifications()
	}
}

func (h *runtimeConn) tryStartKeepDrainLocked() bool {
	if h.keepNotifying || !h.ready || h.hubHolders > 0 || h.hubClosed || h.peer == nil || h.daemon != "" {
		return false
	}
	if h.keepTargetSeq <= h.keepLastSeq {
		return false
	}
	h.keepNotifying = true
	return true
}

func (h *runtimeConn) drainKeepNotifications() {
	done := false
	defer func() {
		if !done {
			h.mu.Lock()
			h.keepNotifying = false
			h.mu.Unlock()
		}
	}()
	for {
		h.mu.Lock()
		if !h.ready || h.hubHolders > 0 || h.hubClosed || h.peer == nil || h.daemon != "" || h.keepTargetSeq <= h.keepLastSeq {
			h.keepNotifying = false
			done = true
			h.mu.Unlock()
			return
		}
		seq := h.keepTargetSeq
		list := slices.Clone(h.keepTarget)
		if list == nil {
			list = []string{}
		}
		peer := h.peer
		h.mu.Unlock()

		if err := peer.Notify("runtime.keep", map[string]any{"sessions": list}); err != nil {
			h.mu.Lock()
			h.keepNotifying = false
			done = true
			h.mu.Unlock()
			return
		}

		h.mu.Lock()
		h.keepLastSeq = seq
		h.mu.Unlock()
	}
}

func (h *runtimeConn) enqueueHub(seq, epoch uint64, connected bool) {
	if h == nil || h.peer == nil {
		return
	}
	h.mu.Lock()
	if h.hubClosed || seq <= h.hubTargetSeq {
		h.mu.Unlock()
		return
	}
	h.hubTargetSeq = seq
	h.hubTargetEpoch = epoch
	h.hubTargetConn = connected
	start := h.tryStartHubDrainLocked()
	h.mu.Unlock()
	if start {
		go h.drainHubNotifications()
	}
}

// nextHubNotificationLocked returns the next runtime.hub boolean; a newer epoch with connected=true after an earlier true emits false first so edge-triggered SDKs see the disconnect edge. Caller holds h.mu.
func (h *runtimeConn) nextHubNotificationLocked() (connected bool, send bool) {
	if !h.ready || h.hubHolders > 0 || h.hubClosed || h.peer == nil {
		return false, false
	}
	if !h.hubStateInit {
		return h.hubTargetConn, true
	}
	if h.hubLastConnected == h.hubTargetConn && (!h.hubLastConnected || h.hubLastEpoch == h.hubTargetEpoch) {
		return false, false
	}
	if h.hubLastConnected && h.hubTargetConn && h.hubLastEpoch != h.hubTargetEpoch {
		return false, true
	}
	return h.hubTargetConn, true
}

func (h *runtimeConn) tryStartHubDrainLocked() bool {
	if h.hubNotifying || !h.ready || h.hubHolders > 0 || h.hubClosed || h.peer == nil {
		return false
	}
	if _, send := h.nextHubNotificationLocked(); !send {
		return false
	}
	h.hubNotifying = true
	return true
}

func (h *runtimeConn) drainHubNotifications() {
	done := false
	defer func() {
		if !done {
			h.mu.Lock()
			h.hubNotifying = false
			h.mu.Unlock()
		}
	}()
	for {
		h.mu.Lock()
		connected, send := h.nextHubNotificationLocked()
		if !send {
			h.hubNotifying = false
			done = true
			h.mu.Unlock()
			return
		}
		sentEpoch := h.hubTargetEpoch
		if !connected && h.hubStateInit && h.hubLastConnected && h.hubTargetConn && h.hubLastEpoch != h.hubTargetEpoch {
			sentEpoch = h.hubLastEpoch
		}
		peer := h.peer
		h.mu.Unlock()

		if err := peer.Notify("runtime.hub", map[string]any{"connected": connected}); err != nil {
			h.mu.Lock()
			h.hubNotifying = false
			done = true
			h.mu.Unlock()
			return
		}

		h.mu.Lock()
		h.hubStateInit = true
		h.hubLastConnected = connected
		h.hubLastEpoch = sentEpoch
		h.mu.Unlock()
	}
}

// RequestSocketCheck queues an early health check with the endpoint owner.
func (rh *RuntimeHost) RequestSocketCheck() {
	select {
	case rh.socketCheck <- struct{}{}:
	default:
	}
}

const (
	companionHelloGrace  = 5 * time.Second
	companionCheckWindow = 250 * time.Millisecond
)

// companionHello belongs to one bridge launch (identified by its hello instance).
// The bridge's mutex protects it, including a hello received before launch returns.
type companionHello struct {
	received bool
	stop     func()
}

func (h *companionHello) receive() {
	h.received = true
	if h.stop != nil {
		h.stop()
		h.stop = nil
	}
}

// watch starts after the child launches or is taken over. A nil exited channel leaves exit
// cancellation to the bridge's reaper. The returned stop function can be called more than once.
func (h *companionHello) watch(ctx context.Context, rh *RuntimeHost, exited <-chan struct{}) func() {
	if h.received || rh.socketCheck == nil || runtime.GOOS == "windows" || rh.pipe != "" {
		return func() {}
	}
	wait, cancel := context.WithCancel(ctx)
	timer := time.AfterFunc(companionHelloGrace, func() {
		rh.mu.Lock()
		defer rh.mu.Unlock()
		if wait.Err() != nil || rh.ctx.Err() != nil || time.Since(rh.lastCompanionCheck) < companionCheckWindow {
			return
		}
		select {
		case <-exited:
			return
		default:
		}
		// A slow hello is normal (for example, while OpenCode probes ACP). Only the
		// socket worker can decide whether the endpoint needs repair.
		rh.lastCompanionCheck = time.Now()
		rh.RequestSocketCheck()
	})
	h.stop = func() {
		cancel()
		timer.Stop()
	}
	return h.stop
}

func (rh *RuntimeHost) start(ctx context.Context, socketCheck chan<- struct{}) {
	rh.ctx, rh.socketCheck = ctx, socketCheck
	rh.listenPipe(ctx)
	rh.startDaemons(ctx)
}

func (rh *RuntimeHost) startAutoCompanions() {
	if !rh.autoCompanions {
		return
	}
	// Record any agy runner expected from a hot upgrade before accepting its hello.
	for _, family := range bridgeCompanionStart {
		rh.bridges.MustResolve(bridgehub.LocalKey(family)).Enable(true)
	}
}

func (rh *RuntimeHost) stop() {
	rh.cancelPendingLeaseReleases()
	rh.stopBridges()
}

// stopBridges stops every companion and engine bridge supervised by rh and waits for each loop to exit.
func (rh *RuntimeHost) stopBridges() {
	// bridgeDrivers is in the preserved shutdown order; dispatch through the same
	// lifecycle methods the per-driver fields used.
	for _, d := range bridgeDrivers {
		d.stop(rh, "runtime host shutting down")
	}
}

// dialPath is where a runtime the node starts connects: the named pipe on Windows, whose Node.js cannot reach a Unix
// socket (runtimepipe_windows.go), else the socket.
func (rh *RuntimeHost) dialPath() string {
	if rh.pipe != "" {
		return rh.pipe
	}
	return rh.path
}

func (rh *RuntimeHost) usesPipeDiscovery() bool {
	return rh != nil && rh.pipe != "" && rh.pipePublished && rh.dataDir != "" && sameDir(filepath.Dir(rh.path), rh.dataDir)
}

// SetDriverRegistry shares the process capability registry with relay drivers.
func (rh *RuntimeHost) SetDriverRegistry(r *agentexec.Registry) {
	rh.remoteBridge = remotedriver.NewBridge(r)
}

// driverBridgeAllowed reports whether a connection may register a dynamic driver.
// Direct drivers must advertise a descriptor or SPI.
func (h *runtimeConn) driverBridgeAllowed() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.daemon == "" && !h.builtinAgy && (h.hello.Driver != nil || h.hello.Caps.DriverSPI)
}

// attachRuntimeDriver bridges a relay-origin hello into the dynamic registry.
// Direct/daemon/builtin conns keep native adapters; the Table gives builtins priority.
func (rh *RuntimeHost) attachRuntimeDriver(h *runtimeConn, hello runtimeHello) {
	// A reconnect marks this conn superseded before its async close; skip a
	// late hello so the older lower-serial Attach cannot preempt the new owner.
	rh.reg.mu.Lock()
	superseded, own := h.superseded, h.driverHello
	rh.reg.mu.Unlock()
	if superseded || !h.driverBridgeAllowed() {
		return
	}
	if _, err := rh.remoteBridge.AttachNode(own); err != nil {
		runtimeextras.LogRuntime(rh.logger.Printf, "driver_attach_failed", hello.Runtime, h.serial, "", err)
	}
}

func (rh *RuntimeHost) mcpConfig() string {
	return filepath.Join(rh.dataDir, "mcp.json")
}

// serve runs one runtime's connection until it ends; its sessions leave the list with it.
func (rh *RuntimeHost) serve(ctx context.Context, c net.Conn) {
	rh.serveConn(ctx, c, "")
}

// serveConn is serve for any stream: a socket connection, or a daemon's link (daemon: its id in daemons.json).
func (rh *RuntimeHost) serveConn(ctx context.Context, c io.ReadWriteCloser, daemon string) {
	ctx, cancel := context.WithCancel(hooks.WithNodeLife(ctx, rh.ctx))
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stop()
	defer c.Close()
	peer := rpc.New("r", c)
	runtimeextras.ApplyRuntimeLimits(peer, "runtime", rh.logger.Printf)
	peer.TrackReplies = true
	peer.Cancels = map[string]bool{"launchers.check": true, "session.start": true, "session.items": true, "session.item": true, "session.image": true, "session.close": true, "session.archive_guarded": true, "driver.invoke": true}
	pid := 0
	sameUser := false
	var procID osproc.ProcIdentity
	if nc, ok := c.(net.Conn); ok {
		pid, _ = peerPID(nc) // 0 where the system does not tell
		sameUser = peerSameUser(nc)
	}
	// This node or an ancestor of it is a relay, not the runtime's own process: the manager's egress proxy leads an
	// extension's sandbox here (extmgr/extension_sandbox.go), and the manager may run this node, so everything the node
	// runs would descend from it.
	if pid > 0 && slices.Contains(nodeLineage(), pid) {
		pid = 0
	}
	if pid > 0 {
		procID = osproc.Identify(pid)
	}
	h := rh.reg.add(peer)
	h.mu.Lock()
	h.drop, h.daemon, h.pid, h.procID, h.proc, h.sameUser = cancel, daemon, pid, procID, nodekit.NewRuntimeProcess(lineage(pid, parentPID)), sameUser
	h.mu.Unlock()
	peer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		return rh.request(ctx, h, method, params)
	}
	peer.OnEvent = func(event string, params json.RawMessage) { rh.event(h, event, params) }
	err := peer.Serve(ctx, c)
	released := rh.reg.remove(h)
	if binding := rh.hub.Snapshot(); binding.Current() {
		if n := binding.Value(); n != nil {
			if inv, ok := n.(interface {
				invalidateRuntimeConnFlights(*runtimeConn)
				purgeRuntimeTrackers(*runtimeConn, uint64)
			}); ok {
				inv.invalidateRuntimeConnFlights(h)
				inv.purgeRuntimeTrackers(h, math.MaxUint64)
			}
		}
	}
	peer.Close(err)
	cancel()
	rh.remoteBridge.DetachPeer(h.peer)
	h.mu.Lock()
	h.hubClosed = true
	h.mu.Unlock()
	h.stopLiveness()
	rh.scheduleSessionGateRelease(h, procID, released)
	if id := h.id(); id != "" {
		relaunched := false
		for _, c := range rh.companions() {
			relaunched = c.left(rh, h) || relaunched
		}
		if relaunched && rh.autoCompanions { // its bridge brings it back: it is restarting, not away (runtime_away)
			rh.reg.rejoins.Left(time.Now(), id, h.label())
		}
		runtimeextras.LogRuntime(rh.logger.Printf, "left", id, h.serial, "", err)
	}
	binding := rh.hub.Snapshot()
	clearedLive := rh.reg.reconcileLive(rh.watchesOf(binding))
	if n := binding.Value(); n != nil {
		for _, sid := range clearedLive {
			n.pushLive(sid, nil)
		}
	}
	if n := rh.current(); n != nil {
		n.notifySessions()
		if rh.autoCompanions && n.runtimePeer() != nil {
			_ = n.runtimePeer().Notify("launchers.changed", map[string]any{})
		}
	}
}

// companionBridge is a bridge that runs a built-in companion, asked about every runtime on the socket: it knows its own.
type companionBridge interface {
	// admit judges h's hello before it is registered. For an external runtime that takes over from the built-in one it
	// first lets that one end what it is at.
	admit(ctx context.Context, rh *RuntimeHost, h *runtimeConn, hello runtimeHello) (companionAdmission, error)
	// joined: h is registered, and the connections it replaced are closed.
	joined(rh *RuntimeHost, h *runtimeConn, hello runtimeHello)
	// left: h ended. True when its bridge brings it back.
	left(rh *RuntimeHost, h *runtimeConn) bool
}

// companions are the bridges with a built-in companion, in the order a hello meets them.
func (rh *RuntimeHost) companions() []companionBridge {
	return []companionBridge{rh.agy(), rh.agyDesktop(), rh.opencode(), rh.kiro()}
}

// companionAdmission is what a companion says about one hello. The zero value has nothing against it.
type companionAdmission struct {
	updateOnly bool                                  // h may only fetch its update
	replaces   func(*runtimeConn, runtimeHello) bool // the connections of the same runtime id h ends
	yielded    *runtimeConn                          // the built-in companion h takes over from
	registered func() (dropped []string)             // runs once h is registered: the sessions that went with yielded
	release    func()                                // ends the take over
}

// takeOver has h take over from a built-in companion, one at a time: that one gets no new call until the admission is
// released, and up to grace to end what it is at.
func (a *companionAdmission) takeOver(ctx context.Context, name string, lock *sync.Mutex, builtin func() (*runtimeConn, bool), grace time.Duration, idle func(*runtimeConn, context.Context)) error {
	if !lock.TryLock() {
		return &rpc.Error{Code: "runtime_conflict", Message: "another " + name + " runtime is taking over"}
	}
	a.release = lock.Unlock
	old, external := builtin()
	if old == nil || external {
		return nil
	}
	old.peer.SuspendCalls()
	a.release = func() {
		old.peer.ResumeCalls()
		lock.Unlock()
	}
	drain, cancel := context.WithTimeout(ctx, grace)
	idle(old, drain)
	cancel()
	a.yielded = old
	return ctx.Err()
}

func replacesInstance(instance string) func(*runtimeConn, runtimeHello) bool {
	return func(old *runtimeConn, _ runtimeHello) bool {
		old.mu.Lock()
		defer old.mu.Unlock()
		return old.hello.Instance == instance
	}
}

// startedAs: the process behind h is spawned or runs under it, as far as the system tells.
func (h *runtimeConn) startedAs(spawned int) bool {
	h.mu.Lock()
	peer := h.pid
	h.mu.Unlock()
	return spawned <= 0 || peer <= 0 || peer == spawned || strictDescendant(peer, spawned, parentPID)
}

func (rh *RuntimeHost) registerRuntime(ctx context.Context, h *runtimeConn, hello runtimeHello) (bool, error) {
	var preempt func(*runtimeConn, runtimeHello) bool
	var admissions []companionAdmission
	for _, c := range rh.companions() {
		a, err := c.admit(ctx, rh, h, hello)
		if a.release != nil {
			defer a.release()
		}
		if err != nil || a.updateOnly {
			return a.updateOnly, err
		}
		if a.replaces != nil {
			preempt = a.replaces
		}
		admissions = append(admissions, a)
	}
	stale, replacedSessions, err := rh.reg.registerHello(h, hello, rh.reservedID, preempt)
	if err != nil {
		return false, err
	}
	for _, a := range admissions {
		if a.registered == nil {
			continue
		}
		for _, sid := range a.registered() {
			if !slices.Contains(replacedSessions, sid) {
				replacedSessions = append(replacedSessions, sid)
			}
		}
	}
	rh.onRuntimeHello(hello.Runtime, hello.Instance, replacedSessions)
	for _, a := range admissions {
		if a.yielded != nil && !slices.Contains(stale, a.yielded) {
			stale = append(stale, a.yielded)
		}
	}
	h.mu.Lock()
	h.updateOnly = false
	h.updatePackage = ""
	h.updateRuntime = ""
	if h.daemon == "" {
		cleaned := cleanHostPIDs(hello.HostPIDs)
		h.hostPIDs = cleaned
		h.hostProcIDs = identifyHostPIDs(cleaned, nil)
	}
	h.mu.Unlock()
	var inv interface {
		invalidateRuntimeConnFlights(*runtimeConn)
		purgeRuntimeTrackers(*runtimeConn, uint64)
	}
	if n := rh.current(); n != nil {
		inv, _ = n.(interface {
			invalidateRuntimeConnFlights(*runtimeConn)
			purgeRuntimeTrackers(*runtimeConn, uint64)
		})
	}
	for _, old := range stale {
		rh.reg.drainWorkersToClosed(old)
		if inv != nil {
			inv.invalidateRuntimeConnFlights(old)
			inv.purgeRuntimeTrackers(old, math.MaxUint64)
		}
		old.mu.Lock()
		drop := old.drop
		old.mu.Unlock()
		old.peer.Close(errors.New("the runtime reconnected"))
		if drop != nil {
			drop()
		}
	}
	for _, c := range rh.companions() {
		c.joined(rh, h, hello)
	}
	return false, nil
}

// request answers a runtime's call.
func (rh *RuntimeHost) request(ctx context.Context, h *runtimeConn, method string, params json.RawMessage) (any, error) {
	if method != runtimeextras.MethodRuntimeHello && method != "runtime.package" && h.isUpdateOnly() {
		return nil, &rpc.Error{Code: "runtime_conflict", Message: "outdated external agy companion; update-only connection"}
	}
	switch method {
	case runtimeextras.MethodRuntimeHello:
		var hello runtimeHello
		if err := json.Unmarshal(params, &hello); err != nil {
			return nil, fmt.Errorf("bad runtime.hello: %w", err)
		}
		hello.Runtime = strings.TrimSpace(hello.Runtime)
		if hello.Runtime == "" || !runtimeIDRe.MatchString(hello.Runtime) {
			return nil, errors.New("runtime.hello needs a runtime id ([A-Za-z0-9][A-Za-z0-9_.-]*)")
		}
		hello.Name = strings.TrimSpace(hello.Name)
		if hello.Agent = strings.TrimSpace(hello.Agent); hello.Agent != "" && !runtimeIDRe.MatchString(hello.Agent) {
			return nil, fmt.Errorf("runtime.hello: bad agent %q", hello.Agent)
		}
		hello.Instance = strings.TrimSpace(hello.Instance)
		hello.Launchers = cleanLaunchers(hello.Launchers)
		h.mu.Lock()
		h.hubHolders++
		h.mu.Unlock()
		updateOnly, err := rh.registerRuntime(ctx, h, hello)
		if err != nil {
			rh.releaseHubAfterHello(h)
			runtimeextras.LogRuntime(rh.logger.Printf, "refused", hello.Runtime, h.serial, "", err)
			return nil, err
		}
		// Features this node speaks beyond the first protocol; each maps to its handler file:
		// prefer_running/resume_argv (runtimes_registry.go, pi.go), handover, transcript (runtimetranscript.go),
		// codex_thread (runtimecodex.go), agy_conversation (runtimeagy.go, socket only), unlisted_transcripts,
		// launchers/start_params/modes, resume (runtimecontrol.go), workspaces (runtimeworkspaces.go), runtime_pools (socket only), codex_claims.
		features := []string{"prefer_running", "resume_argv", "handover", "transcript", "launchers", "start_params", "modes", "resume", "codex_thread", "unlisted_transcripts", "workspaces", "usage", "session_live"}
		var agyReadonlySandbox []string
		enforceReadonlySent := false
		if !h.isDaemon() {
			features = append(features, append([]string{"usage_windows", "leader_tools", "supervision_policy", "a2a_mcp", "remote_agent", "memory_tools", "codex_claims", "input", "runtime_pools", "keep_sessions", "agy_conversation", nodekit.VisitorRunFeature}, rh.remoteBridge.DriverSPIFeatures()...)...)
			if cur, ok := rh.current().(*Node); !updateOnly && ok && cur != nil && h.supportsEnforcedReadonlyMode(false) {
				if sandbox, offered := h.runs().readonlyOffer(cur); offered {
					features, agyReadonlySandbox, enforceReadonlySent = append(features, "enforce_readonly"), sandbox, true
				}
			}
			if hello.Caps.Assistant {
				features = append(features, "assistant_pids")
				if hello.Caps.AssistantEnvironment && !hello.Caps.RemoteAgent {
					features = append(features, "assistant_command_gate", "assistant_write_boundary")
				}
				if !updateOnly && h.inboxPolicy() {
					features = append(features, "inbox_policy")
				}
			}
		}
		offer := rh.packageOffer(h, hello)
		h.mu.Lock()
		h.helloReplied, h.enforceReadonlySent, h.agySandboxSent = true, enforceReadonlySent, len(agyReadonlySandbox) > 0
		h.capGen++
		h.mu.Unlock()
		if updateOnly {
			rh.releaseHubAfterHello(h)
			res := map[string]any{"protocol": RuntimeProtocol, "node_version": rh.version, "hub": false, "features": features}
			if offer != nil {
				res["update"] = offer
			}
			return res, nil
		}
		rh.attachRuntimeDriver(h, hello)
		runtimeextras.LogRuntime(rh.logger.Printf, "connected", hello.Runtime, h.serial, hello.Version, nil)
		rh.claimCodex(h, hello.CodexClaims)
		if cursor.LendsAssistantCap(hello.Runtime) || (rh.autoCompanions || hello.Driver != nil) && (hello.Launcher != "" || len(hello.Launchers) > 0) {
			if n := rh.current(); n != nil && n.runtimePeer() != nil {
				_ = n.runtimePeer().Notify("launchers.changed", map[string]any{})
			}
		}
		rh.mu.Lock()
		helloSeq, helloEpoch, helloHub := rh.hubSeq, rh.hubEpoch, rh.hub.Load() != nil
		helloKeepSeq, helloKeep := rh.keepSeq, slices.Clone(rh.keepSessions)
		rh.mu.Unlock()
		h.mu.Lock()
		builtinAgy := h.builtinAgy
		h.hubStateInit = true
		h.hubLastConnected = helloHub
		h.hubLastEpoch = helloEpoch
		if helloSeq > h.hubTargetSeq {
			h.hubTargetSeq = helloSeq
			h.hubTargetEpoch = helloEpoch
			h.hubTargetConn = helloHub
		}
		if h.daemon == "" {
			h.keepLastSeq = helloKeepSeq
			if helloKeepSeq > h.keepTargetSeq {
				h.keepTargetSeq = helloKeepSeq
				h.keepTarget = helloKeep
			}
		}
		h.helloReplied, h.enforceReadonlySent, h.agySandboxSent = true, enforceReadonlySent, len(agyReadonlySandbox) > 0
		h.capGen++
		h.mu.Unlock()
		afterHello := func() {
			rh.releaseHubAfterHello(h)
			if !h.isDaemon() {
				var onQuarantine func()
				if builtinAgy {
					onQuarantine = rh.wakeAgyBridge
				}
				runner := runtimeextras.NewRuntimeProbeRunner(hello.Runtime, h.serial, h.peer, runtimeextras.LivenessConfigFromEnv(), rh.logger.Printf, onQuarantine)
				h.startLiveness(context.Background(), runner)
			}
		}
		if !rpc.AfterReply(ctx, afterHello) {
			afterHello()
		}
		res := map[string]any{"protocol": RuntimeProtocol, "node_version": rh.version, "hub": helloHub, "features": features}
		if len(agyReadonlySandbox) > 0 {
			res["readonly_sandbox"] = agyReadonlySandbox
		}
		if !h.isDaemon() && len(helloKeep) > 0 {
			res["keep_sessions"] = helloKeep
		}
		if offer != nil {
			res["update"] = offer
		}
		return res, nil
	case "runtime.package":
		return rh.servePackage(h, params)
	case "runtime.a2a_mcp":
		return rh.a2aMCPToken(h, params)
	case "runtime.visitor_run":
		if n := rh.current(); n != nil {
			bin, visitor, loaded := n.visitorCommandSource(ctx)
			return nodekit.VisitorRun(params, bin, loaded, visitor)
		}
		return nil, &rpc.Error{Message: "no hub connected", Code: "node_gone"}
	case "session.attest_origin":
		return rh.attestSessionOrigin(h, params)
	case "session.attest_guest":
		return rh.attestSessionGuest(h, params)
	case "interaction.create":
		n := rh.current()
		if n == nil { // no hub to put it in front of the phone: ask again (same id) once one is connected
			return nil, &rpc.Error{Message: "no hub connected", Code: "node_gone"}
		}
		return n.runtimeAsk(ctx, h, params)
	case "mcp.tools":
		n := rh.current()
		if n == nil || n.runtimePeer() == nil {
			return map[string]any{"tools": []proto.Tool{}}, nil
		}
		return n.runtimeTools(ctx, rh.reg, h, params)
	case "mcp.call":
		var p runtimeToolCall
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, fmt.Errorf("bad mcp.call: %w", err)
		}
		// A hub that went away moments ago is switching (a planned restart or a slot switch): the call waits for the
		// next one instead of failing at once (awaitHub). Nothing was sent yet, so it cannot run twice.
		n := rh.awaitHub(ctx)
		if n == nil || n.runtimePeer() == nil {
			return proto.TextResult("Persona hub is not connected", true), nil
		}
		return n.callRuntimeTool(ctx, rh.reg, h, p)
	}
	return nil, fmt.Errorf("unknown method %s", method)
}

// event takes a runtime's push: its list is kept whether or not a hub is connected; the rest goes to the hub, or
// nowhere between connections.
func (rh *RuntimeHost) event(h *runtimeConn, event string, params json.RawMessage) {
	h.mu.Lock()
	ready := h.ready
	h.mu.Unlock()
	if !ready {
		return // hello first
	}
	if event == "runtime.host_pids" {
		if !h.isDaemon() {
			var p struct {
				PIDs []int `json:"pids"`
			}
			if json.Unmarshal(params, &p) == nil {
				rh.reg.setHostPIDs(h, p.PIDs)
			}
		}
		return
	}
	if event == "runtime.data_dir" {
		if !h.isDaemon() {
			var p struct {
				DataDir string `json:"data_dir"`
			}
			if json.Unmarshal(params, &p) == nil {
				if dir := strings.TrimSpace(p.DataDir); dir != "" && filepath.IsAbs(dir) {
					if rh.reg.invalidateDataDir(h, filepath.Clean(dir)) {
						if binding := rh.hub.Snapshot(); binding.Current() {
							if n := binding.Value(); n != nil {
								if inv, ok := n.(interface{ invalidateRuntimeConnFlights(*runtimeConn) }); ok {
									inv.invalidateRuntimeConnFlights(h)
								}
								n.notifySessionsSoon()
							}
						}
					}
				}
			}
		}
		return
	}
	if event == "runtime.session_pids" {
		if !h.isDaemon() {
			var p struct {
				PIDs map[string]int `json:"pids"`
			}
			if json.Unmarshal(params, &p) == nil {
				rh.reg.setSessionPIDs(h, p.PIDs)
			}
		}
		return
	}
	if event == "runtime.assistant_pids" {
		var p struct {
			PIDs           map[string]int    `json:"pids"`
			WriteSandboxed map[string]bool   `json:"write_sandboxed"`
			WriteProfiles  map[string]string `json:"write_profiles"`
		}
		if json.Unmarshal(params, &p) == nil {
			rh.mu.Lock()
			defer rh.mu.Unlock()
			n := rh.hub.Load()
			if n == nil {
				p.PIDs = nil
			}
			rh.reg.setAssistantPIDs(h, p.PIDs, func(id string) bool { return n != nil && (!n.recordsLoaded() || n.runtimeWorkerBoundToSession(h, id)) })
			if p.WriteSandboxed != nil || p.WriteProfiles != nil {
				node, _ := n.(*Node)
				node.syncRuntimeWriteSandboxed(h, p.PIDs, p.WriteSandboxed, p.WriteProfiles)
			}
		}
		return
	}
	binding := rh.hub.Snapshot()
	n := binding.Value()
	if event == "runtime.launchers" { // its launchers changed (runtimecontrol.go)
		var p struct {
			Launchers []runtimeLauncher `json:"launchers"`
		}
		if json.Unmarshal(params, &p) == nil {
			h.setLaunchers(cleanLaunchers(p.Launchers))
			if rh.autoCompanions && n != nil && n.runtimePeer() != nil {
				_ = n.runtimePeer().Notify("launchers.changed", map[string]any{})
			}
		}
		return
	}
	if event == "session.compaction.settled" || event == "session.compaction.checkpoint" {
		var p struct {
			Generation string `json:"generation"`
			Checkpoint bool   `json:"checkpoint"`
			SessionID  string `json:"session_id"`
			Error      string `json:"error"`
		}
		if json.Unmarshal(params, &p) == nil && p.SessionID != "" {
			if event == "session.compaction.checkpoint" {
				rh.reg.compactionCheckpoint(h, p.SessionID)
			} else {
				rh.reg.settleGeneration(h, p.SessionID, p.Error, p.Generation, p.Checkpoint)
			}
		}
		return
	}
	if event == "runtime.pools" { // its worker pools' limit and occupancy (runtimeunlisted.go)
		var p struct {
			Pools []runtimereg.PoolReport `json:"pools"`
		}
		if !h.isDaemon() && json.Unmarshal(params, &p) == nil {
			h.setPools(runtimereg.CleanPoolReports(p.Pools))
		}
		return
	}
	if event == "runtime.workspaces" { // its own workspaces (runtimeworkspaces.go): only from one that keeps them
		var p struct {
			Workspaces []runtimeWorkspace `json:"workspaces"`
		}
		if h.makesWorkspaces() && json.Unmarshal(params, &p) == nil {
			h.setWorkspaces(cleanWorkspaces(p.Workspaces))
		}
		return
	}
	if event == "runtime.sessions" {
		var p struct {
			Sessions []proto.Session `json:"sessions"`
		}
		// Decoded into one slice the size of the last list (a few rows to spare), which normalizeRuntimeSessions keeps
		// in place: not grown row by row from nil and then copied once more.
		p.Sessions = make([]proto.Session, 0, h.listLen()+4)
		if json.Unmarshal(params, &p) != nil {
			return
		}
		rh.remoteBridge.ObserveSessions(h.peer, p.Sessions)
		var moved []string
		var agy agyRowExtras
		var waits map[runtimeInputKey]runtimeInputReport
		if !h.isDaemon() { // a daemon's offline sessions are not resumed in this machine's terminal engine
			if h.reportsInput() {
				waits = runtimeInputReports(params)
			}
			x := runtimeRowExtras(params, len(p.Sessions))
			if localAgyCompactionRuntime(h) {
				agy = agyRowExtrasFrom(params)
			}
			h.setResume(x.resume)
			// …nor read from this machine's transcripts: a daemon names none (runtimetranscript.go).
			ts := x.transcripts
			if n != nil {
				ts = n.foundTranscripts(ts)
			}
			moved = h.setTranscripts(ts)
			h.setEarlier(x.earlier)
			h.setBackgroundHeld(x.held)
			h.setCodexThreads(x.threads)              // …nor are its Codex threads this machine's (runtimecodex.go)
			h.setAgyConversations(x.agyConversations) // …nor are its Antigravity conversations this machine's (runtimeagy.go)
			if x.unlistedSaid && rh.reg.setUnlisted(h, x.unlisted) {
				forgetOfflineScan() // …nor its past sessions' transcripts (runtimeunlisted.go): the next list reads them again
			}
		}
		var forkDenied map[string]bool
		if bytes.Contains(params, []byte(`"fork"`)) {
			forkDenied = runtimereg.ForkDenied(params)
		}
		list := runtimeRows(n, h, p.Sessions, forkDenied)
		if cap(list) > 2*len(list)+8 { // the list shrank: keep no array of the old size
			list = append(make([]proto.Session, 0, len(list)), list...)
		}
		// Only a connected manager also consumes the snapshot after registration.
		rows := list
		if n != nil {
			rows = slices.Clone(list)
		}
		book := rh.watchesOf(binding)
		rewatch, driven := rh.reg.takeSessionList(h, rows, agy, waits, book)
		rh.maybeWakeAgyPackageDrain(h)
		for _, id := range driven { // started for the hub by another runtime: its cards go to the phone first here too
			if h.peer != nil {
				_ = h.peer.Notify("runtime.driven", map[string]any{"session_id": id})
			}
		}
		if n == nil || !binding.Current() {
			return // book has ended with its hub connection
		}
		n.publishRuntimeList(h, params, list, moved, rewatch, rh.reg.reconcileLive(book))
		return
	}
	if event == "driver.descriptor.changed" { // W7-3b-2: hot descriptor refresh for relay drivers
		// A reconnect marks the old conn superseded before its async close; its
		// buffered event must not reach the bridge and overwrite the new owner.
		rh.reg.mu.Lock()
		superseded := h.superseded
		rh.reg.mu.Unlock()
		if !superseded && rh.remoteBridge != nil && h.peer != nil && h.driverBridgeAllowed() {
			if err := rh.remoteBridge.UpdateDescriptor(h.peer, params); err != nil {
				rh.logger.Printf("runtime %s #%d driver descriptor update rejected: %v", h.id(), h.serial, err)
			} else if n := rh.current(); n != nil && n.runtimePeer() != nil {
				_ = n.runtimePeer().Notify("launchers.changed", map[string]any{})
			}
		}
		return
	}
	if n != nil {
		n.runtimeEvent(h, event, params)
	}
}

// rowExtras is what a runtime.sessions push says beyond the rows the apps see.
type rowExtras struct {
	resume           map[string][]string // session → resume_argv (resumeArgvs)
	transcripts      map[string]string   // session → the Claude transcript its conversation is (runtimeTranscripts)
	earlier          map[string][]string // session → the Claude sessions that conversation ran in before it (earlierTranscripts)
	threads          map[string]string   // session → the Codex thread its conversation is (runtimeCodexThreads)
	agyConversations map[string]string   // session → the Antigravity conversation it runs (runtimeAgyConversations)
	// Claude transcripts of sessions of its own it does not list (unlistedTranscripts), when the push says: one
	// without the field leaves what the runtime named before.
	unlisted     map[string]bool
	unlistedSaid bool
	// held: session with a transcript → the background tasks the runtime still holds for it once its turn is over
	// (background_held, runtimetranscript.go); a row without the field is not in it.
	held map[string][]string
}

func runtimeRowExtras(params json.RawMessage, rows int) rowExtras {
	resume, transcripts, earlier, threads, agyConversations, unlisted, said, held, ok := runtimeextras.ParseSessionRowExtras(params, rows, runtimeIDRe.MatchString, validID, func(u []string) map[string]bool { return runtimereg.UnlistedSet(u, validID) }, namesTranscript, namesCodexThread, parseAgyConversation, cleanBackgroundHeld)
	if ok {
		return rowExtras{resume: resume, transcripts: transcripts, earlier: earlier, threads: threads, agyConversations: agyConversations, unlisted: unlisted, unlistedSaid: said, held: held}
	}
	fallbackUnlisted, fallbackSaid := runtimereg.ParseUnlistedTranscripts(params, validID)
	return rowExtras{resume: resumeArgvs(params), transcripts: runtimeextras.Transcripts(params, namesTranscript), earlier: runtimeextras.EarlierTranscripts(params, namesTranscript, validID), threads: runtimereg.ParseCodexThreads(params, namesCodexThread), agyConversations: runtimeAgyConversations(params), unlisted: fallbackUnlisted, unlistedSaid: fallbackSaid}
}
func resumeArgvs(params json.RawMessage) map[string][]string {
	return runtimeextras.ResumeArgvs(params, runtimeIDRe.MatchString)
}

// packageOffer is the update a runtime gets in its hello reply (docs/integrations/runtimes.md "Auto-update"): this node's package of
// the name the runtime runs, when the hashes differ. A daemon gets none: its code is not this machine's to replace
// (its link does not pass the package on either).
func (rh *RuntimeHost) packageOffer(h *runtimeConn, hello runtimeHello) map[string]any {
	if hello.Package == nil || h.isDaemon() || !runtimepkg.NameRe.MatchString(hello.Package.Name) {
		return nil
	}
	pkg, err := runtimepkg.Load(hello.Package.Name)
	if err != nil {
		rh.logger.Printf("runtime %s: package %s: %v", hello.Runtime, hello.Package.Name, err)
		return nil
	}
	if pkg == nil || pkg.Hash == hello.Package.Hash {
		return nil
	}
	rh.logger.Printf("runtime %s #%d: offering package %s %s (it runs %s)", hello.Runtime, h.serial, pkg.Name, runtimeextras.PkgHash(pkg.Hash), runtimeextras.PkgHash(hello.Package.Hash))
	return map[string]any{"name": pkg.Name, "hash": pkg.Hash, "version": rh.version}
}

// servePackage answers runtime.package {name}: the files of this node's package, base64, with their hash.
func (rh *RuntimeHost) servePackage(h *runtimeConn, params json.RawMessage) (any, error) {
	if h.isDaemon() {
		return nil, errUnsupportedForDaemons("runtime packages")
	}
	id, updatePkg, updateRuntime := h.packageAccess()
	if id == "" && updatePkg == "" {
		return nil, errors.New("runtime.package before runtime.hello")
	}
	var p struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(params, &p)
	if !runtimepkg.NameRe.MatchString(p.Name) {
		return nil, &rpc.Error{Message: fmt.Sprintf("bad package name %q", p.Name), Code: "bad_request"}
	}
	if id == "" && compat.RuntimePackage(p.Name) != compat.RuntimePackage(updatePkg) {
		return nil, &rpc.Error{Message: fmt.Sprintf("package %q is not offered for this update-only connection", p.Name), Code: "bad_request"}
	}
	pkg, err := runtimepkg.Load(p.Name)
	if err != nil {
		return nil, err
	}
	if pkg == nil {
		return nil, &rpc.Error{Message: "this personad carries no package " + p.Name, Code: "not_found"}
	}
	files := runtimeextras.EncodePackageFiles(pkg.Files)
	logID := id
	if logID == "" {
		logID = updateRuntime
	}
	rh.logger.Printf("runtime %s #%d: sent package %s %s", logID, h.serial, pkg.Name, runtimeextras.PkgHash(pkg.Hash))
	return map[string]any{"name": pkg.Name, "hash": pkg.Hash, "version": rh.version, "files": files}, nil
}

func (rh *RuntimeHost) attestSessionOrigin(h *runtimeConn, params json.RawMessage) (any, error) {
	n := rh.current()
	if n == nil {
		return nil, &rpc.Error{Message: "no hub connected", Code: "node_gone"}
	}
	return n.attestSessionOrigin(rh.reg, h, params)
}

func (rh *RuntimeHost) attestSessionGuest(h *runtimeConn, params json.RawMessage) (any, error) {
	n := rh.current()
	if n == nil {
		return nil, &rpc.Error{Message: "no hub connected", Code: "node_gone"}
	}
	return n.attestSessionGuest(rh.reg, h, params)
}
