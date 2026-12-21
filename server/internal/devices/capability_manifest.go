package devices

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	capabilityManifestTTL         = 5 * time.Minute
	capabilityManifestCallTimeout = 10 * time.Second
	capabilityManifestBackoffBase = 15 * time.Second
	capabilityManifestBackoffMax  = 5 * time.Minute
)

type capManifestState struct {
	mu              sync.Mutex
	cached          *proto.MachineCapabilityManifest
	fetchedAt       time.Time
	peer            *rpc.Peer
	cachedSeq       uint64
	probeSeq        uint64
	inFlight        *capManifestFlight
	failStreak      int
	retryAfter      time.Time
	failedPeer      *rpc.Peer
	unsupportedPeer *rpc.Peer
	now             func() time.Time // test clock hook; nil uses time.Now
}

type capManifestFlight struct {
	seq      uint64
	peer     *rpc.Peer
	forced   bool
	done     chan struct{}
	manifest *proto.MachineCapabilityManifest
	err      error
}

func (s *capManifestState) clock() time.Time {
	if s.now != nil {
		return s.now().UTC()
	}
	return time.Now().UTC()
}

func (s *capManifestState) suppressedLocked(peer *rpc.Peer, now time.Time) bool {
	if peer == nil {
		return true
	}
	if s.unsupportedPeer == peer {
		return true
	}
	if s.failedPeer == peer && now.Before(s.retryAfter) {
		return true
	}
	return false
}

func capabilityManifestBackoff(streak int) time.Duration {
	if streak <= 1 {
		return capabilityManifestBackoffBase
	}
	shift := min(streak-1, 6)
	d := capabilityManifestBackoffBase << shift
	if d > capabilityManifestBackoffMax || d <= 0 {
		return capabilityManifestBackoffMax
	}
	return d
}

func cloneCapabilityManifest(in *proto.MachineCapabilityManifest) *proto.MachineCapabilityManifest {
	if in == nil {
		return nil
	}
	cp := *in
	cp.CLIs = slices.Clone(in.CLIs)
	cp.Skills.Names = slices.Clone(in.Skills.Names)
	cp.Repos = slices.Clone(in.Repos)
	return &cp
}

func (m *Machine) currentPeer() *rpc.Peer {
	m.mu.Lock()
	peer := m.peer
	m.mu.Unlock()
	return peer
}

// fenceCapabilityManifest advances cachedSeq past any in-flight refresh so late completions
// from an older peer or pre-invalidation call can never write stale data back into the cache.
// Callers must NOT hold m.mu when calling this method.
func (m *Machine) fenceCapabilityManifest(clearCached bool) {
	m.capManifest.mu.Lock()
	m.capManifest.probeSeq++
	m.capManifest.cachedSeq = m.capManifest.probeSeq
	m.capManifest.inFlight = nil
	m.capManifest.failStreak = 0
	m.capManifest.retryAfter = time.Time{}
	m.capManifest.failedPeer = nil
	m.capManifest.unsupportedPeer = nil
	if clearCached {
		m.capManifest.cached = nil
		m.capManifest.fetchedAt = time.Time{}
		m.capManifest.peer = nil
	}
	m.capManifest.mu.Unlock()
}

func (m *Machine) startCapabilityManifestFlight(parent context.Context, peer *rpc.Peer, force bool) *capManifestFlight {
	m.capManifest.mu.Lock()
	now := m.capManifest.clock()
	if !force {
		if m.capManifest.cached != nil && m.capManifest.peer == peer && now.Sub(m.capManifest.fetchedAt) < capabilityManifestTTL {
			done := make(chan struct{})
			close(done)
			flight := &capManifestFlight{done: done, manifest: cloneCapabilityManifest(m.capManifest.cached)}
			m.capManifest.mu.Unlock()
			return flight
		}
		if m.capManifest.suppressedLocked(peer, now) {
			done := make(chan struct{})
			close(done)
			flight := &capManifestFlight{done: done, manifest: cloneCapabilityManifest(m.capManifest.cached)}
			m.capManifest.mu.Unlock()
			return flight
		}
	}
	if m.capManifest.inFlight != nil && m.capManifest.inFlight.peer == peer && (!force || m.capManifest.inFlight.forced) {
		flight := m.capManifest.inFlight
		m.capManifest.mu.Unlock()
		return flight
	}
	m.capManifest.probeSeq++
	flight := &capManifestFlight{
		seq:    m.capManifest.probeSeq,
		peer:   peer,
		forced: force,
		done:   make(chan struct{}),
	}
	m.capManifest.inFlight = flight
	m.capManifest.mu.Unlock()

	callCtx, cancel := context.WithTimeout(context.Background(), capabilityManifestCallTimeout)
	stopParent := func() bool { return false }
	if parent != nil {
		stopParent = context.AfterFunc(parent, cancel)
	}
	go func() {
		defer stopParent()
		defer cancel()
		doneWatch := make(chan struct{})
		defer close(doneWatch)
		go func() {
			select {
			case <-peer.Done():
				cancel()
			case <-doneWatch:
			}
		}()
		rep, err := buswire.Call(callCtx, peer, devicewire.MachineCapabilityManifestMethod, proto.MachineCapabilityManifestParams{Refresh: force})
		var stored *proto.MachineCapabilityManifest
		if err == nil {
			stored = cloneCapabilityManifest(&rep)
		}

		// Check peer currency before taking capManifest.mu to maintain strict lock order (m.mu -> capManifest.mu).
		stillCurrent := m.currentPeer() == peer

		m.capManifest.mu.Lock()
		if stillCurrent && flight.seq > m.capManifest.cachedSeq {
			if err == nil {
				m.capManifest.cached = cloneCapabilityManifest(stored)
				m.capManifest.fetchedAt = m.capManifest.clock()
				m.capManifest.peer = peer
				m.capManifest.cachedSeq = flight.seq
				m.capManifest.failStreak = 0
				m.capManifest.retryAfter = time.Time{}
				m.capManifest.failedPeer = nil
				m.capManifest.unsupportedPeer = nil
			} else if buswire.IsUnknownMethodErr(err) {
				m.capManifest.unsupportedPeer = peer
			} else {
				if m.capManifest.failedPeer != peer {
					m.capManifest.failStreak = 0
				}
				m.capManifest.failedPeer = peer
				m.capManifest.failStreak++
				m.capManifest.retryAfter = m.capManifest.clock().Add(capabilityManifestBackoff(m.capManifest.failStreak))
			}
		}
		flight.manifest = stored
		flight.err = err
		if m.capManifest.inFlight == flight {
			m.capManifest.inFlight = nil
		}
		close(flight.done)
		m.capManifest.mu.Unlock()

		if err != nil && stillCurrent && m.d != nil && (parent == nil || parent.Err() == nil) && !buswire.IsUnknownMethodErr(err) {
			m.d.logf("[%s] capability manifest refresh failed: %v", m.cfg.ID, err)
		}
	}()
	return flight
}

func (m *Machine) triggerCapabilityManifestRefresh(ctx context.Context, peer *rpc.Peer, force bool) {
	if peer == nil {
		return
	}
	m.capManifest.mu.Lock()
	now := m.capManifest.clock()
	fresh := m.capManifest.cached != nil && m.capManifest.peer == peer && now.Sub(m.capManifest.fetchedAt) < capabilityManifestTTL
	suppressed := !force && m.capManifest.suppressedLocked(peer, now)
	busy := m.capManifest.inFlight != nil && m.capManifest.inFlight.peer == peer && (!force || m.capManifest.inFlight.forced)
	m.capManifest.mu.Unlock()
	if (!force && (fresh || suppressed)) || busy {
		return
	}
	_ = m.startCapabilityManifestFlight(ctx, peer, force)
}

func (m *Machine) cachedCapabilityManifestWith(peer *rpc.Peer, info proto.NodeInfo, online bool) (*proto.MachineCapabilityManifest, bool) {
	supported := nodeHas(info, nodeproto.MachineCapabilityManifest)
	if !supported {
		return nil, false
	}
	m.capManifest.mu.Lock()
	now := m.capManifest.clock()
	cached := cloneCapabilityManifest(m.capManifest.cached)
	expired := m.capManifest.cached == nil || (peer != nil && m.capManifest.peer != peer) || now.Sub(m.capManifest.fetchedAt) >= capabilityManifestTTL
	suppressed := m.capManifest.suppressedLocked(peer, now)
	busy := m.capManifest.inFlight != nil && m.capManifest.inFlight.peer == peer
	m.capManifest.mu.Unlock()

	if online && peer != nil && expired && !suppressed && !busy {
		m.triggerCapabilityManifestRefresh(m.ctx, peer, false)
	}
	return cached, true
}

func (m *Machine) cachedCapabilityManifest() (*proto.MachineCapabilityManifest, bool) {
	m.mu.Lock()
	peer, info, online := m.peer, m.info, m.online
	m.mu.Unlock()
	return m.cachedCapabilityManifestWith(peer, info, online)
}

func (m *Machine) refreshCapabilityManifest(ctx context.Context, force bool) (*proto.MachineCapabilityManifest, error) {
	m.mu.Lock()
	peer, info, online := m.peer, m.info, m.online
	m.mu.Unlock()

	if !online || peer == nil {
		return nil, errOffline
	}
	if !nodeHas(info, nodeproto.MachineCapabilityManifest) {
		return nil, nil
	}
	if !force {
		m.capManifest.mu.Lock()
		now := m.capManifest.clock()
		if m.capManifest.cached != nil && m.capManifest.peer == peer && now.Sub(m.capManifest.fetchedAt) < capabilityManifestTTL {
			rep := cloneCapabilityManifest(m.capManifest.cached)
			m.capManifest.mu.Unlock()
			return rep, nil
		}
		if m.capManifest.suppressedLocked(peer, now) {
			rep := cloneCapabilityManifest(m.capManifest.cached)
			m.capManifest.mu.Unlock()
			return rep, nil
		}
		m.capManifest.mu.Unlock()
	}

	flight := m.startCapabilityManifestFlight(m.ctx, peer, force)
	select {
	case <-flight.done:
		return cloneCapabilityManifest(flight.manifest), flight.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// CapabilityManifest returns the cached read-only capability manifest for machine id,
// triggering a best-effort asynchronous refresh when expired on a connected capable node.
func (d *Devices) CapabilityManifest(id string) (*proto.MachineCapabilityManifest, bool) {
	if d == nil {
		return nil, false
	}
	m := d.machineByID(id)
	if m == nil {
		return nil, false
	}
	manifest, _ := m.cachedCapabilityManifest()
	return manifest, manifest != nil
}

// CapabilityManifestSnapshot returns all currently online machine names, cached manifests,
// and feature-support flags for fleet drift computation without blocking on node RPCs.
func (d *Devices) CapabilityManifestSnapshot() (online map[string]string, manifests map[string]proto.MachineCapabilityManifest, supported map[string]bool) {
	online = map[string]string{}
	manifests = map[string]proto.MachineCapabilityManifest{}
	supported = map[string]bool{}
	if d == nil {
		return online, manifests, supported
	}
	for _, m := range d.machinesNow() {
		id := m.cfg.ID
		m.mu.Lock()
		peer, info, isOnline := m.peer, m.info, m.online
		m.mu.Unlock()
		if isOnline {
			online[id] = m.name()
		}
		manifest, sup := m.cachedCapabilityManifestWith(peer, info, isOnline)
		supported[id] = sup
		if manifest != nil {
			manifests[id] = *manifest
		}
	}
	return online, manifests, supported
}

// RefreshCapabilityManifest performs a coalesced single-flight manifest refresh for machine id.
// Older nodes without machine.capability_manifest return (nil, nil) without issuing an RPC.
func (d *Devices) RefreshCapabilityManifest(ctx context.Context, id string, force bool) (*proto.MachineCapabilityManifest, error) {
	if d == nil {
		return nil, errOffline
	}
	m := d.machineByID(id)
	if m == nil {
		return nil, errOffline
	}
	return m.refreshCapabilityManifest(ctx, force)
}

// InvalidateCapabilityManifest fences any in-flight refresh and clears machineID's cached manifest
// so the next read or refresh queries the node cleanly.
func (d *Devices) InvalidateCapabilityManifest(machineID string) {
	if d == nil {
		return
	}
	m := d.machineByID(machineID)
	if m == nil {
		return
	}
	m.fenceCapabilityManifest(true)
}
