package devices

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/causaltrace"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

var (
	errReconnect                                            = errors.New("reconnect requested")
	errSwitched, rewatchWait, rewatchTries                  = errors.New("moved to a better path"), time.Second, 8
	lanesWait, lanesFailLimit, lanesFailWithin, lanesOffFor = 10 * time.Second, 3, 10 * time.Minute, time.Hour
	claudeVersionRetry                                      atomic.Pointer[[]time.Duration]
)

func init() {
	w := []time.Duration{time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 30 * time.Minute, time.Hour}
	claudeVersionRetry.Store(&w)
}

func (m *Machine) slog() *slog.Logger {
	return causaltrace.NewLogfAdapter(m.d.logf, "devices")
}

type nodeConn struct {
	routeMu       sync.RWMutex
	path          *nodePath
	via, trigger  string
	routeRev      uint64
	routeStarted  time.Time
	switching     bool
	pipeNow       atomic.Pointer[nodePipe]
	ctx           context.Context
	peer          *rpc.Peer
	info          proto.NodeInfo
	served        chan error
	cancel        context.CancelFunc
	connEpoch     uint64
	restarting    atomic.Bool
	revoked       atomic.Bool
	resumeExpired atomic.Bool
}

func (c *nodeConn) pipe() *nodePipe            { return c.pipeNow.Load() }
func (c *nodeConn) close()                     { c.peer.Close(errors.New("closed")); c.cancel(); c.pipe().close() }
func (c *nodeConn) route() (*nodePath, string) { p, v, _, _ := c.routeState(); return p, v }
func (m *Machine) activePath() *nodePath       { m.mu.Lock(); defer m.mu.Unlock(); return m.active }
func (m *Machine) transportNow() string        { m.mu.Lock(); defer m.mu.Unlock(); return m.transport }
func (m *Machine) nodeUID() string             { m.mu.Lock(); defer m.mu.Unlock(); return m.uid }
func (m *Machine) tellLinks(on bool, e string) { m.tellLinksIf(on, e, nil) }
func (m *Machine) takeNext() *nodeConn {
	m.mu.Lock()
	n := m.next
	m.next = nil
	m.mu.Unlock()
	return n
}
func (c *nodeConn) routeState() (*nodePath, string, uint64, time.Time) {
	c.routeMu.RLock()
	defer c.routeMu.RUnlock()
	return c.path, c.via, c.routeRev, c.routeStarted
}
func (c *nodeConn) claimRouteExit(rev uint64) bool {
	c.routeMu.Lock()
	defer c.routeMu.Unlock()
	return c.claimRouteExitLocked(rev)
}
func (c *nodeConn) claimRouteExitLocked(rev uint64) bool {
	if c.switching || c.routeRev != rev || c.ctx.Err() != nil || c.peer.Err() != nil {
		return false
	}
	c.switching = true
	return true
}
func (m *Machine) wake() {
	select {
	case m.kick <- struct{}{}:
	default:
	}
}
func (m *Machine) waitChange(ctx context.Context, wait time.Duration) {
	if wait <= 0 || wait > time.Minute {
		wait = time.Minute
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-m.kick:
	case <-m.d.fleetChanged():
	case <-m.d.meshWait():
	case <-t.C:
	}
}
func (m *Machine) park(why string) {
	m.firstTried()
	m.mu.Lock()
	changed := m.parked != why
	if m.parked = why; changed {
		m.err = why
	}
	m.mu.Unlock()
	if changed {
		m.d.changed()
	}
}
func (m *Machine) noPath() {
	m.firstTried()
	cfg, why := m.d.config(), ""
	for _, p := range m.d.pathsOf(m) {
		if st := m.d.pathStateWithCfg(cfg, p); st.err != "" {
			why = st.err
			break
		}
	}
	if why != "" {
		m.mu.Lock()
		changed := !m.online && m.err != why
		if changed {
			m.err, m.dialErrAt = why, time.Now()
		}
		m.mu.Unlock()
		if changed {
			m.d.changed()
		}
	}
}
func (m *Machine) run(ctx context.Context) {
	var conn *nodeConn
	var dropAt time.Time
	var dropVia, dropWhy string
	for ctx.Err() == nil {
		if conn == nil {
			if why := m.d.parkReason(m); why == "removed" {
				return
			} else if why != "" {
				m.park(why)
				m.waitChange(ctx, 0)
				continue
			} else if d := m.d.meshSettling(); d > 0 {
				m.park("等组里的其他 Persona 服务器连上")
				m.waitChange(ctx, d)
				continue
			}
			m.mu.Lock()
			if m.parked != "" {
				m.parked, m.err = "", ""
			}
			m.mu.Unlock()
			p, wait := m.d.choosePath(m)
			if p == nil {
				m.noPath()
				m.waitChange(ctx, wait)
				continue
			}
			c, err := m.establish(ctx, p)
			if err != nil {
				if ctx.Err() == nil {
					m.d.pathEnded(p, false, err, 0, false)
					m.markOffline(err)
				}
				continue
			}
			conn = c
			conn.trigger = "first"
			if !dropAt.IsZero() {
				conn.trigger = fmt.Sprintf("reconnect after %s down; the %s connection ended: %s", time.Since(dropAt).Round(time.Second), dropVia, dropWhy)
			}
		}
		start := time.Now()
		err := m.serve(ctx, conn)
		next, lasted := m.takeNext(), time.Since(start)
		planned := next != nil
		connPath, connVia, _, routeStarted := conn.routeState()
		routeLasted := lasted
		if !routeStarted.IsZero() {
			routeLasted = time.Since(routeStarted)
		}
		why := "ended"
		if err != nil {
			why = oneLineErr(err)
		}
		m.slog().Info(fmt.Sprintf("[%s] connection ended: via=%s lasted=%s", m.cfg.ID, connVia, lasted.Round(time.Second)),
			slog.String("event", "connection_ended"),
			slog.String("machine_id", m.cfg.ID),
			slog.String("via", connVia),
			slog.Int64("lasted_ms", lasted.Milliseconds()),
			slog.Bool("planned", planned),
			slog.Bool("restarting", conn.restarting.Load()),
			slog.String("reason", why),
			slog.String("lanes", conn.peer.LaneStats().String()),
			slog.String("resume", strings.TrimSpace(m.resumeCounts())),
		)
		if errors.Is(err, rpc.ErrFrame) {
			m.noteFrameFailure(err)
		}
		// Peer.Close preserves the first cause: a later reconnect cannot hide a real failure.
		m.d.pathEndedWithResume(connPath, true, err, routeLasted, planned || conn.restarting.Load() || conn.revoked.Load() || errors.Is(conn.peer.Err(), errReconnect), conn.resumeExpired.Load())
		conn.close()
		m.untrackConn(conn)
		m.eventRetire.Lock()
		m.detach(err, planned)
		m.eventRetire.Unlock()
		dropAt, dropVia, dropWhy = time.Now(), connVia, why
		if next != nil {
			next.trigger = "switch from " + connVia
		}
		conn = next
	}
	for _, c := range [2]*nodeConn{conn, m.takeNext()} {
		if c != nil {
			c.close()
			m.untrackConn(c)
		}
	}
}
func (m *Machine) establish(ctx context.Context, p *nodePath) (*nodeConn, error) {
	vias := []string{viaHub}
	if p.src != nil {
		vias = p.src.transports()
	}
	var failed []string
	for _, via := range vias {
		c, err := m.establishVia(ctx, p, via)
		if err == nil {
			return c, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		failed = append(failed, via+"："+err.Error())
		if via == "ssh" && p.src != nil && p.src.cfg.TailcatAddr != "" {
			p.src.noteDirectFailed()
		}
	}
	if len(failed) == 1 {
		_, msg, _ := strings.Cut(failed[0], "：")
		return nil, errors.New(msg)
	}
	return nil, errors.New(strings.Join(failed, "；"))
}
func (m *Machine) establishVia(ctx context.Context, p *nodePath, via string) (*nodeConn, error) {
	deadline := time.Now().Add(40 * time.Second)
	for {
		c, err := m.establishViaOnce(ctx, p, via, time.Until(deadline))
		if err == nil || !handshakeInterrupted(err) {
			return c, err
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if rem := time.Until(deadline); rem <= 0 {
			return nil, context.DeadlineExceeded
		} else if !sleepCtx(ctx, min(100*time.Millisecond, rem)) {
			return nil, ctx.Err()
		}
	}
}
func (m *Machine) establishViaOnce(ctx context.Context, p *nodePath, via string, wait time.Duration) (*nodeConn, error) {
	cctx, cancel := context.WithCancel(ctx)
	l, err := m.openPipe(cctx, p, via)
	if err != nil {
		cancel()
		return nil, err
	}
	peer := rpc.New("h", l.w)
	peer.ReadLimit = nodeproto.RPCReadLimit
	peer.Limits = rpc.Limits{FrameBytes: nodeproto.RPCReadLimit, ConcurrentRequests: 128, PendingCalls: 256, ControlReserve: 16,
		Mode: rpc.LimitsModeFromEnv(), ControlMethods: []string{"node.info", "engine.use", proto.MethodDebugTraceQuery, nodeproto.MethodStopLossSync}, OnLimit: rpc.LogLimit("node:"+m.cfg.ID, m.d.logf)}
	peer.EnableLanes(nodeproto.ControlLane, nodeproto.BulkLane)
	peer.Cancels = map[string]bool{proto.MethodModelHTTP: true, proto.MethodModelRun: true, proto.MethodRoutineCheck: true,
		"file.copy": true, "file.zip": true, nodeproto.StopIfIdle: true, nodeproto.RetireGuarded: true, nodeproto.SessionClose: true, nodeproto.SessionArchiveGuarded: true, "usage.windows.refresh": true}
	for _, rm := range devicewire.ReadCallMethods() {
		peer.Cancels[rm] = true
	}
	c := &nodeConn{path: p, via: via, ctx: cctx, peer: peer, served: make(chan error, 1), cancel: cancel, connEpoch: m.connEpoch.Add(1)}
	c.pipeNow.Store(l)
	m.trackConn(c)
	// Register-then-check barrier: prevents TOCTOU zombie nodeConn if RevokeMachine raced with openPipe.
	if m.d.isMachineRevoked(m) {
		c.revoked.Store(true)
		peer.Close(errMachineRevoked)
		cancel()
		go l.close()
		m.untrackConn(c)
		return nil, errMachineRevoked
	}
	peer.OnClose = func(err error, inflight []string) { _, v := c.route(); m.logCutOff(v, err, inflight) }
	peer.OnLost = func(err error) { m.resumeConn(c, err) }
	peer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		if method == assistantwire.NodeMCPTools {
			m.mu.Lock()
			connected := m.peer == peer
			m.mu.Unlock()
			if !connected {
				ctx = assistantwire.WithConnectingDiscovery(ctx)
			}
		} else if method == "state.load" {
			var b struct {
				RestartBarrier *bool `json:"restart_barrier"`
			}
			if json.Unmarshal(params, &b) == nil && b.RestartBarrier != nil {
				if !*b.RestartBarrier {
					c.restarting.Store(false)
				}
				return m.residentRestartBarrier(ctx, peer, *b.RestartBarrier)
			}
		}
		return m.onRequest(ctx, method, params)
	}
	peer.OnEvent = func(event string, params json.RawMessage) {
		if event != nodeproto.EventRestarting {
			m.dispatchPeerEventWithEpoch(peer, c.connEpoch, event, params)
			return
		}
		c.restarting.Store(true)
		m.mu.Lock()
		if m.peer == peer {
			m.reloadUntil = time.Now().Add(m.reconnectGrace)
			peer.SuspendCalls()
			m.nodeUpdateHandoverLocked(params)
		}
		m.mu.Unlock()
	}
	var lanesLate atomic.Int32
	lanesLateLog := func() {
		if lanesLate.CompareAndSwap(1, 2) {
			m.slog().Info(fmt.Sprintf("[%s] lanes over %s: on after all (the node's answer came after the wait)", m.cfg.ID, via),
				slog.String("event", "lanes_late"), slog.String("machine_id", m.cfg.ID), slog.String("via", via))
		}
	}
	peer.OnLanes = lanesLateLog
	go func() { c.served <- peer.Serve(cctx, l.r) }()

	ictx, icancel := context.WithTimeout(cctx, wait)
	if err = m.useEngine(ictx, peer); !handshakeInterrupted(err) {
		peer.CallEpoch = m.d.opts.WriterEpoch
		var mgrEpoch int64
		var mgrScope string
		if m.d.opts.WriterEpoch != nil {
			mgrEpoch = m.d.opts.WriterEpoch()
			if mgrEpoch > 0 {
				mgrScope = cmp.Or(m.d.opts.ManagerID, assistantwire.AssistantID)
			}
		}
		replay := m.d.takeReplay(ictx, m.cfg.ID)
		c.info, err = buswire.Call(ictx, peer, devicewire.NodeInfoMethod, nodeproto.NodeInfoQuery{
			ManagerFeatures:  []string{nodeproto.SourcePermissions, nodeproto.ToolVisibility, nodeproto.NetTunnel, nodeproto.SessionRouteLeases, nodeproto.SessionRouteFencing, nodeproto.SessionListPatch, nodeproto.StopLossSync, assistantwire.NodeGoalWait, assistantwire.ManagerFeatureGoalSync},
			RouteEpochPrefix: m.d.routeEpochs.prefixID(),
			Replay:           replay,
			ManagerEpoch:     mgrEpoch,
			ManagerScope:     mgrScope,
			Probation:        m.d.opts.IsProbation != nil && m.d.opts.IsProbation(),
		})
		if err != nil {
			m.d.putBackReplay(m.cfg.ID, replay) // the node may never have seen it: the next connection asks again
		} else if m.d.isMachineRevoked(m) || m.d.isRevoked(wireids.MachineID(m.cfg.ID), devicewire.NodeUID(c.info.MachineUID)) {
			c.revoked.Store(true)
			m.learnRevokedUID(c.info.MachineUID)
			m.forceRevokeDisconnect()
			if c.info.MachineUID != "" && !m.d.isRevoked(wireids.MachineID(m.cfg.ID), "") {
				go m.d.reportRevokedAlias(wireids.MachineID(m.cfg.ID), devicewire.NodeUID(c.info.MachineUID))
			}
			err = errMachineRevoked
		}
	}
	m.mu.Lock()
	off := m.lanesOffUntil
	m.mu.Unlock()
	if err == nil && nodeHas(c.info, nodeproto.NodeLanes) {
		if time.Now().Before(off) {
			m.slog().Info(fmt.Sprintf("[%s] lanes over %s: not asked until %s (frames broke this computer's connections)", m.cfg.ID, via, off.Format(time.TimeOnly)),
				slog.String("event", "lanes_suppressed"), slog.String("machine_id", m.cfg.ID), slog.String("via", via))
		} else {
			if nodeHas(c.info, nodeproto.NodeResume) {
				peer.EnableResume(resumeWindow)
			}
			lctx, lcancel := context.WithTimeout(ictx, lanesWait)
			if lerr := peer.UpgradeLanes(lctx); lerr != nil && lctx.Err() != nil {
				lanesLate.Store(1)
				m.slog().Warn(fmt.Sprintf("[%s] lanes over %s: timed out (lines unless the node's answer still comes)", m.cfg.ID, via),
					slog.String("event", "lanes_timeout"), slog.String("machine_id", m.cfg.ID), slog.String("via", via), slog.Any("reason", lerr))
				if peer.Framed() {
					lanesLateLog()
				}
			} else if lerr != nil {
				m.slog().Info(fmt.Sprintf("[%s] lanes over %s: staying with lines", m.cfg.ID, via),
					slog.String("event", "lanes_fallback"), slog.String("machine_id", m.cfg.ID), slog.String("via", via), slog.Any("reason", lerr))
			}
			lcancel()
		}
	}
	icancel()
	if err == nil {
		return c, nil
	}
	c.close()
	m.untrackConn(c)
	if via == "tailcat" {
		p.src.tailcatReset()
	}
	if msg := l.lastErr(); msg != "" && restartingError(err) {
		return nil, fmt.Errorf("%s: %w", msg, err)
	} else if msg != "" {
		return nil, errors.New(msg)
	}
	return nil, err
}
func (m *Machine) watchSessionOnce(ctx context.Context, peer *rpc.Peer, id string, since int) error {
	_, err := buswire.Call(ctx, peer, devicewire.SessionWatchMethod, devicewire.SessionWatchParams{SessionID: wireids.SessionID(id), SinceSeq: since})
	if err == nil {
		m.mu.Lock()
		if m.followed[id] {
			delete(m.unsettled, id)
		}
		m.mu.Unlock()
	}
	return err
}
func (m *Machine) serve(ctx context.Context, c *nodeConn) error {
	releaseResync, acqErr := m.d.acquireResync(ctx, c.peer)
	if acqErr != nil {
		if perr := c.peer.Err(); perr != nil {
			return perr
		}
		return acqErr
	}
	resyncReleased := false
	finishResync := func() {
		if !resyncReleased {
			resyncReleased = true
			releaseResync()
		}
	}
	defer finishResync()
	m.loadRoutePins(ctx)
	m.hydrateSpoolDedupe(ctx)
	epoch := c.connEpoch
	if epoch == 0 {
		epoch = m.connEpoch.Add(1)
	}
	m.d.metrics.onConnect(m.cfg.ID, epoch)
	c.routeMu.Lock()
	if c.routeStarted.IsZero() {
		c.routeStarted = time.Now()
	}
	p, via, rev := c.path, c.via, c.routeRev
	m.d.pathConnected(p)
	launchersReady, listed, now := make(chan struct{}), make(chan struct{}), time.Now().UTC()
	m.mu.Lock()
	m.peer, m.info, m.online, m.err, m.lastSeen, m.connectedAt = c.peer, c.info, true, "", now, now
	m.sessionGeneration = new(byte)
	m.launchersReady, m.sessionsListed, m.initialListDone, m.sessionsComplete, m.sessionsReady = launchersReady, false, false, false, listed
	m.sessionsUnforwarded = false
	m.reloadUntil, m.herdrAsked, m.via, m.path = time.Time{}, time.Time{}, via, ""
	m.active, m.transport, m.uid, m.routeRev = p, via, c.info.MachineUID, rev
	m.forgetOpenedLocked()
	m.forgetNetExposedLocked()
	m.endWarmLocked()
	if via == "ssh" && p.src == m {
		m.directFailed = time.Time{}
	}
	rewatch := make(map[string]int, len(m.watched)+len(m.followed))
	for _, set := range [2]map[string]bool{m.watched, m.followed} {
		for id := range set {
			rewatch[id] = m.lastSeq[id]
		}
	}
	for id := range m.unsettled {
		if !m.followed[id] {
			delete(m.unsettled, id)
		}
	}
	m.mu.Unlock()
	c.routeMu.Unlock()
	m.fenceCapabilityManifest(!nodeHas(c.info, nodeproto.MachineCapabilityManifest))
	if via == "ssh" && p.src != nil && p.src != m {
		p.src.mu.Lock()
		p.src.directFailed = time.Time{}
		p.src.mu.Unlock()
	}
	info, where := c.info, via
	m.d.onSystem(m.cfg.ID, info.System)
	if via == viaHub {
		where = "hub " + m.d.hubNameOf(p.hub)
	}
	connAttrs := []any{
		slog.String("event", "connected"),
		slog.String("machine_id", m.cfg.ID),
		slog.String("via", where),
		slog.String("os", info.OS),
		slog.String("arch", info.Arch),
		slog.String("lanes", onOff(c.peer.Framed())),
	}
	if c.peer.Framed() {
		connAttrs = append(connAttrs, slog.String("resume", onOff(c.peer.Resumable())))
	}
	m.slog().Info(fmt.Sprintf("[%s] connected over %s (trigger: %s)", m.cfg.ID, where, cmp.Or(c.trigger, "first")), connAttrs...)
	m.tellLinks(true, "")
	compat := compatOf(info)
	if compat.Incompatible != "" {
		m.d.logf("[%s] node %s speaks node protocol %d (min manager %d, missing %v): this manager speaks %d (min node %d), %s: update it",
			m.cfg.ID, info.Version, info.Protocol, info.ProtocolMin, compat.Missing, nodeproto.Version, nodeproto.MinVersion, compat.Incompatible)
	} else if v := m.d.nodeTarget(info); buildDiffers(v, info.Version) {
		m.d.logf("[%s] node %s is not build %s (node protocol %d): %s", m.cfg.ID, info.Version, v, info.Protocol, nodeVersionMismatchLog(m.cfg.Kind, info))
	}
	m.d.reportNow()
	m.d.learnUID(p, info.MachineUID)
	sctx, scancel := context.WithCancel(ctx)
	defer scancel()
	if via == "tailcat" && p.src == m {
		go m.watchTailcat(sctx, c)
	}
	if c.pipe().activity != nil {
		defer context.AfterFunc(ctx, func() {
			if a := c.pipe().activity; a != nil {
				_ = a.Close()
			}
		})()
	}
	updates := compat.Incompatible != ""
	if compat.Incompatible == "" {
		configuredOK := m.configureConnectedNode(ctx, c.peer, now, true)
		close(launchersReady)
		if nodeHas(info, nodeproto.NetTunnel) {
			m.fetchNetExposed(sctx, c.peer)
		}
		snap := m.beginSessionSnapshot(c.peer)
		// A new connection starts with no filter accounting; the initial sessions.list repopulates it.
		m.clearPersonaFilterCounts()
		lctx, lcancel := context.WithTimeout(ctx, initialListWait)
		list, err := buswire.Call(lctx, c.peer, devicewire.SessionsListMethod, buswire.None{})
		lcancel()
		listedOK := err == nil
		if listedOK {
			m.acceptSessionsListWithCompleteness(snap, list.Sessions, !list.Incomplete, true)
			m.notePersonaFilterCounts(list.PersonaFilter)
			updates = true
		} else if ctx.Err() == nil {
			m.slog().Warn("initial sessions.list failed; will retry", slog.String("event", "initial_list_failed"), slog.String("machine_id", m.cfg.ID), slog.Any("reason", err))
		}
		if !configuredOK || !listedOK {
			go m.retryInitialSessionGate(sctx, c.peer, info, now, configuredOK, listedOK)
		}
	} else {
		close(launchersReady)
		rewatch = nil
	}
	finishResync()
	close(listed)
	m.firstTried()
	if compat.Incompatible == "" && nodeHas(info, nodeproto.MachineCapabilityManifest) {
		m.triggerCapabilityManifestRefresh(sctx, c.peer, true)
	}
	if updates {
		go func() { m.nodeUpdateConnected(ctx, c.peer, info); m.updateOnConnect(ctx) }()
	}
	if f := m.d.opts.OnConnected; f != nil && compat.Incompatible == "" {
		go f(m.cfg.ID)
	}
	var refused []string
	for id, since := range rewatch {
		if m.watchSessionOnce(ctx, c.peer, id, since) != nil && ctx.Err() == nil {
			refused = append(refused, id)
		}
	}
	if len(refused) > 0 {
		m.d.logf("[%s] the new connection refused session.watch for %d session(s); asking again", m.cfg.ID, len(refused))
		go m.rewatchRefused(sctx, c.peer, refused, rewatchWait, rewatchTries)
	}
	go m.watchPaths(sctx, ctx, c)
	if info.ClaudeVersion == "" {
		go m.retryClaudeVersion(sctx, c.peer)
	}
	var err error
	select {
	case err = <-c.served:
	case <-c.peer.Done():
		err = cmp.Or(c.peer.Err(), errors.New("reconnect requested"))
	case <-ctx.Done():
		err = ctx.Err()
	}
	if endPath, endVia, _, endStarted := c.routeState(); endVia == "ssh" && endPath.src != nil && time.Since(endStarted) > 10*time.Minute {
		endPath.src.mu.Lock()
		endPath.src.flaps, endPath.src.switchedBack = 0, time.Time{}
		endPath.src.mu.Unlock()
	}
	if errors.Is(err, io.EOF) {
		if msg := c.pipe().lastErr(); msg != "" {
			return fmt.Errorf("node exited: %s", msg)
		}
		return errors.New("node exited")
	}
	return err
}

func nodeVersionMismatchLog(kind string, info proto.NodeInfo) string {
	if isMacBundleManaged(info) {
		return "managed by Persona Link.app; hub node update skipped"
	}
	if kind == "local" && (runtime.GOOS == "linux" || runtime.GOOS == "darwin") {
		return "the resident node has not switched; the hub retries the idle restart while this executable is still running"
	}
	return "an update is offered"
}

func (m *Machine) rewatchRefused(ctx context.Context, peer *rpc.Peer, ids []string, wait time.Duration, tries int) {
	for try := 0; len(ids) > 0 && sleepCtx(ctx, wait); try++ {
		left := ids[:0]
		for _, id := range ids {
			m.mu.Lock()
			want, since := m.watched[id] || m.followed[id], m.lastSeq[id]
			m.mu.Unlock()
			if err := error(nil); want {
				if err = m.watchSessionOnce(ctx, peer, id, since); err != nil && ctx.Err() != nil {
					return
				} else if err != nil && try+1 >= tries {
					m.d.logf("[%s] session.watch %s on the new connection: %v (gave up)", m.cfg.ID, id, err)
				} else if err != nil {
					left = append(left, id)
				}
			}
		}
		ids, wait = left, min(wait*2, 30*time.Second)
	}
}

// Bounds and backoff for opening the session gate on a new connection.
var (
	initialConfigureWait   = 30 * time.Second
	initialNodeCallWait    = 30 * time.Second
	initialListWait        = 45 * time.Second
	initialConfigRetryWait = 1 * time.Second
	initialListRetryWait   = 10 * time.Second
	initialGateMaxBackoff  = 30 * time.Second
)

// retryInitialSessionGate ensures every new compatible node connection eventually completes
// both a gate-opening node.configure (carrying machine_id) and an initial sessions.list on peer.
// Without this, a transient configure/list error right after manager restart could leave the
// node's sessionListingPending gate closed and the hub stuck on a pre-restart warm snapshot.
func (m *Machine) retryInitialSessionGate(ctx context.Context, peer *rpc.Peer, info proto.NodeInfo, connectedAt time.Time, configuredOK, listedOK bool) {
	wait := initialListRetryWait
	if !configuredOK {
		wait = initialConfigRetryWait
	}
	updatesTriggered := listedOK
	for {
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-peer.Done():
			timer.Stop()
			return
		case <-timer.C:
		}

		m.mu.Lock()
		samePeer := m.peer == peer
		alreadyListed := m.initialListDone
		m.mu.Unlock()
		if !samePeer {
			return
		}
		if alreadyListed {
			listedOK = true
		}
		if configuredOK && listedOK {
			return
		}

		if !configuredOK {
			if m.configureConnectedNode(ctx, peer, connectedAt, true) {
				configuredOK = true
				m.slog().Info("retried node.configure succeeded", slog.String("event", "initial_configure_retry_ok"), slog.String("machine_id", m.cfg.ID))
			}
		}

		if !listedOK {
			m.mu.Lock()
			samePeer = m.peer == peer
			alreadyListed = m.initialListDone
			m.mu.Unlock()
			if !samePeer {
				return
			}
			if alreadyListed {
				listedOK = true
			} else {
				snapshot := m.beginSessionSnapshot(peer)
				lctx, lcancel := context.WithTimeout(ctx, initialListWait)
				list, err := buswire.Call(lctx, peer, devicewire.SessionsListMethod, buswire.None{})
				lcancel()
				if err == nil {
					m.acceptSessionsListWithCompleteness(snapshot, list.Sessions, !list.Incomplete, true)
					m.notePersonaFilterCounts(list.PersonaFilter)
					listedOK = true
					m.slog().Info("retried initial sessions.list succeeded", slog.String("event", "initial_list_retry_ok"), slog.String("machine_id", m.cfg.ID), slog.Int("sessions", len(list.Sessions)))
					if !updatesTriggered {
						updatesTriggered = true
						go func() {
							m.nodeUpdateConnected(ctx, peer, info)
							m.updateOnConnect(ctx)
						}()
					}
				} else if ctx.Err() == nil && peer.Err() == nil {
					m.slog().Warn("retried initial sessions.list failed", slog.String("event", "initial_list_retry_failed"), slog.String("machine_id", m.cfg.ID), slog.Any("reason", err))
				}
			}
		}

		if configuredOK && listedOK {
			return
		}
		if !configuredOK {
			wait = min(wait*2, initialGateMaxBackoff)
		} else {
			wait = min(max(wait*2, initialListRetryWait), initialGateMaxBackoff)
		}
	}
}

func (m *Machine) watchPaths(ctx, runCtx context.Context, c *nodeConn) {
	since, t := map[string]time.Time{}, time.NewTicker(pathCheckEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-m.d.fleetChanged():
		}
		if ctx.Err() != nil {
			return
		}
		p, _, rev, _ := c.routeState()
		membership := m.d.fleetChanged()
		why := m.d.parkReason(m)
		ps := m.d.pathsOf(m)
		if why != "" || !slices.ContainsFunc(ps, func(q *nodePath) bool { return q.key == p.key && q.src == p.src }) {
			c.peer.Close(errors.New(cmp.Or(why, "这条路通向的是另一台电脑")))
			return
		}
		q := m.d.betterPathIn(ps, p, since)
		if q == nil {
			continue
		}
		m.slog().Info("trying a better path", slog.String("event", "path_switch_try"), slog.String("machine_id", m.cfg.ID), slog.String("target", pathName(m.d, q)), slog.String("current", pathName(m.d, p)))
		if m.d.fleetChanged() != membership {
			continue
		}
		ectx, cancel := context.WithCancel(runCtx)
		stop := context.AfterFunc(ctx, cancel)
		next, err := m.establish(ectx, q)
		stop()
		if err != nil {
			cancel()
			if ctx.Err() != nil {
				return
			}
			if m.d.fleetChanged() != membership {
				continue
			}
			m.d.pathEnded(q, false, err, 0, false)
			m.slog().Info("better path attempt failed", slog.String("event", "path_switch_failed"), slog.String("machine_id", m.cfg.ID), slog.Any("reason", err))
			delete(since, q.key)
			continue
		}
		inner := next.cancel
		next.cancel = func() { inner(); cancel() }
		if !m.installPathSwitch(ctx, c, rev, membership, next) {
			next.close()
			m.untrackConn(next)
			if ctx.Err() != nil {
				return
			}
			continue
		}
		c.peer.Close(errSwitched)
		return
	}
}

func (m *Machine) installPathSwitch(ctx context.Context, c *nodeConn, rev uint64, membership <-chan struct{}, next *nodeConn) bool {
	c.routeMu.Lock()
	defer c.routeMu.Unlock()
	f := &m.d.fleet
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.changed != membership || ctx.Err() != nil || !c.claimRouteExitLocked(rev) {
		return false
	}
	m.mu.Lock()
	m.next = next
	m.mu.Unlock()
	return true
}
func (m *Machine) noteFrameFailure(err error) {
	now := time.Now()
	m.mu.Lock()
	m.frameFails = append(slices.DeleteFunc(m.frameFails, func(at time.Time) bool { return now.Sub(at) >= lanesFailWithin }), now)
	off := len(m.frameFails) >= lanesFailLimit
	if off {
		m.lanesOffUntil, m.frameFails = now.Add(lanesOffFor), nil
	}
	m.mu.Unlock()
	if off {
		m.slog().Warn(fmt.Sprintf("[%s] %d connections in %s ended on malformed frames: lanes off for %s", m.cfg.ID, lanesFailLimit, lanesFailWithin, lanesOffFor),
			slog.String("event", "lanes_backoff"), slog.String("machine_id", m.cfg.ID), slog.Int("failures", lanesFailLimit), slog.String("reason", oneLineErr(err)))
	}
}
func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}
func pathName(d *Devices, p *nodePath) string {
	if p.via == viaHub {
		return "hub " + d.hubNameOf(p.hub)
	}
	return p.via + " (" + p.src.cfg.ID + ")"
}
func (m *Machine) detach(err error, planned bool) {
	m.netOnDetach()
	// The connection is gone: drop its filter accounting so a reconnect to an older node that omits the field
	// cannot leave the previous connection's hidden counts on the chip.
	m.clearPersonaFilterCounts()
	stopping := m.d.stopping.Load()
	revoked := m.d.isMachineRevoked(m)
	quiet := stopping || m.stopped()
	m.mu.Lock()
	peer := m.peer
	m.peer, m.active, m.transport = nil, nil, ""
	m.forgetNetExposedLocked()
	if quiet {
		m.mu.Unlock()
		m.fenceCapabilityManifest(false)
		if stopping && m.d.machineByID(m.cfg.ID) == m {
			m.d.noteReplay(m.cfg.ID, peer)
		}
		return
	}
	warm := !planned && m.online && m.reconnectGrace > 0 && m.cfg.Kind != kindLink && !revoked
	var ch chan struct{}
	if !planned {
		m.online = false
		if err != nil {
			m.err = err.Error()
		}
		if warm {
			ch = make(chan struct{})
			m.warmUntil, m.warmed = time.Now().Add(m.reconnectGrace), ch
		} else {
			m.via, m.path = "", ""
			m.clearRouteLeasesLocked()
			for i := range m.sessions {
				if m.sessions[i].Status != proto.StatusOffline {
					m.sessions[i].Status = proto.StatusUnknown
				}
			}
		}
	}
	m.mu.Unlock()
	m.fenceCapabilityManifest(false)
	if warm {
		m.slog().Info("disconnected; holding warm grace", slog.String("event", "warm_disconnect"), slog.String("machine_id", m.cfg.ID), slog.Duration("grace", m.reconnectGrace), slog.Any("reason", err))
		time.AfterFunc(m.reconnectGrace, func() { m.warmExpired(ch) })
	} else if planned {
		m.slog().Info("switched transport path", slog.String("event", "path_switched"), slog.String("machine_id", m.cfg.ID), slog.Any("reason", errSwitched))
	} else {
		m.slog().Warn("machine offline", slog.String("event", "offline"), slog.String("machine_id", m.cfg.ID), slog.Any("reason", err))
		if err != nil {
			m.tellLinks(false, err.Error())
		}
	}
	m.d.changed()
	if f := m.d.opts.Detached; f != nil {
		go f(m.cfg.ID)
	}
}
func (m *Machine) markOffline(err error) {
	defer m.firstTried()
	if m.d.stopping.Load() {
		return
	}
	m.mu.Lock()
	m.online = false
	if err != nil {
		m.err, m.dialErrAt = err.Error(), time.Now()
	}
	m.mu.Unlock()
	m.d.logf("[%s] offline: %v", m.cfg.ID, err)
	if err != nil {
		m.tellLinks(false, err.Error())
	}
	m.d.changed()
}
func (m *Machine) activePathKey() string {
	if p := m.activePath(); p != nil {
		return p.key
	}
	return ""
}
func (m *Machine) tellLinksIf(online bool, err string, still func() bool) {
	for _, p := range m.d.pathsOf(m) {
		if p.src != nil && p.src.cfg.Kind == kindLink {
			p.src.tellLink(online, err, still)
		}
	}
}
func (m *Machine) nodeConnected(peer *rpc.Peer) bool {
	m.mu.Lock()
	cur, online := m.peer, m.online
	m.mu.Unlock()
	return online && cur != nil && (peer == nil || cur == peer) && !cur.Lost()
}
func (m *Machine) reachableHere() (bool, int) {
	if m.dialNode != nil || m.nodeCmd != nil {
		return true, 0
	}
	switch m.cfg.Kind {
	case kindLink:
		if l := m.currentLink(); l != nil {
			return true, int(l.rtt.Load())
		}
		return false, 0
	case kindService:
		return m.serviceReachable()
	}
	return true, 0
}
func (m *Machine) unavailableWhy() string {
	switch m.cfg.Kind {
	case kindLink:
		m.mu.Lock()
		l, down := m.link, m.linkDown
		m.mu.Unlock()
		if l != nil && l.ctx.Err() != nil {
			if c := context.Cause(l.ctx); c != nil {
				return c.Error()
			}
		}
		if down != nil {
			return down.Error()
		}
		return "等这台电脑的 Persona Link 连上来"
	case kindService:
		return m.serviceWhy()
	}
	return ""
}
func (m *Machine) retryClaudeVersion(ctx context.Context, peer *rpc.Peer) {
	waits := *claudeVersionRetry.Load()
	for i := 0; sleepCtx(ctx, waits[min(i, len(waits)-1)]); i++ {
		cctx, cancel := context.WithTimeout(ctx, 40*time.Second)
		info, err := buswire.Call(cctx, peer, devicewire.NodeInfoMethod, nodeproto.NodeInfoQuery{})
		cancel()
		if err == nil && info.ClaudeVersion != "" {
			m.mu.Lock()
			current := m.peer == peer
			if current {
				m.info.ClaudeVersion = info.ClaudeVersion
			}
			m.mu.Unlock()
			if current {
				m.d.logf("[%s] claude %s", m.cfg.ID, info.ClaudeVersion)
				m.d.changed()
			}
			return
		}
	}
}
