package devices

import (
	"context"
	"errors"
	"maps"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/wireids"
)

var errMachineRevoked = errors.New("machine revoked")

type revokedBook struct {
	mu    sync.RWMutex
	byID  map[wireids.MachineID]bool
	byUID map[devicewire.NodeUID]bool
}

type centerStreamBook struct {
	mu        sync.Mutex
	next      uint64
	byMachine map[wireids.MachineID]map[uint64]context.CancelFunc
}

func (d *Devices) isRevoked(id wireids.MachineID, uid devicewire.NodeUID) bool {
	d.revoked.mu.RLock()
	defer d.revoked.mu.RUnlock()
	if id != "" && d.revoked.byID[id] {
		return true
	}
	if uid != "" && d.revoked.byUID[uid] {
		return true
	}
	return false
}

func (d *Devices) uidOfMachine(id string) devicewire.NodeUID {
	if id == "" {
		return ""
	}
	if m := d.cfgMachine(id); m != nil {
		if uid := m.nodeUID(); uid != "" {
			return devicewire.NodeUID(uid)
		}
	}
	if m := d.machineByID(id); m != nil {
		if uid := m.nodeUID(); uid != "" {
			return devicewire.NodeUID(uid)
		}
	}
	d.fleet.mu.Lock()
	uid := d.fleet.uids["cfg:"+id]
	d.fleet.mu.Unlock()
	return devicewire.NodeUID(uid)
}

func (d *Devices) isMachineRevoked(m *Machine) bool {
	if m == nil {
		return false
	}
	if d.isRevoked(wireids.MachineID(m.cfg.ID), devicewire.NodeUID(m.nodeUID())) {
		return true
	}
	d.fleet.mu.Lock()
	paths := d.fleet.paths[m]
	var checkIDs []wireids.MachineID
	var checkUIDs []devicewire.NodeUID
	if uid := d.fleet.uids["cfg:"+m.cfg.ID]; uid != "" {
		checkUIDs = append(checkUIDs, devicewire.NodeUID(uid))
	}
	for _, p := range paths {
		if p.mid != "" {
			checkIDs = append(checkIDs, wireids.MachineID(p.mid))
		}
		if p.src != nil && p.src != m {
			checkIDs = append(checkIDs, wireids.MachineID(p.src.cfg.ID))
		}
		if uid := d.fleet.uids[p.key]; uid != "" {
			checkUIDs = append(checkUIDs, devicewire.NodeUID(uid))
		}
	}
	d.fleet.mu.Unlock()
	for _, id := range checkIDs {
		if d.isRevoked(id, "") {
			return true
		}
	}
	for _, uid := range checkUIDs {
		if d.isRevoked("", uid) {
			return true
		}
	}
	return false
}

// swapRevokedSetsLocked replaces the local revocation sets while d.mu is held by Configure
// so concurrent Hello and EventConfig handovers cannot drift between d.cfg and d.revoked.
func (d *Devices) swapRevokedSetsLocked(ids []wireids.MachineID, uids []devicewire.NodeUID) (changed, hasAny bool) {
	nextIDs := make(map[wireids.MachineID]bool, len(ids))
	for _, id := range ids {
		if id != "" {
			nextIDs[id] = true
		}
	}
	nextUIDs := make(map[devicewire.NodeUID]bool, len(uids))
	for _, uid := range uids {
		if uid != "" {
			nextUIDs[uid] = true
		}
	}
	d.revoked.mu.Lock()
	prevIDs := d.revoked.byID
	prevUIDs := d.revoked.byUID
	d.revoked.byID = nextIDs
	d.revoked.byUID = nextUIDs
	d.revoked.mu.Unlock()
	return !maps.Equal(prevIDs, nextIDs) || !maps.Equal(prevUIDs, nextUIDs), len(nextIDs) > 0 || len(nextUIDs) > 0
}

func (d *Devices) finishRevokedConfig(changed, hasAny bool) {
	if hasAny {
		d.enforceRevokedMachines(changed)
	}
	// Wake machines whose revocation was lifted so they leave parked "revoked" state
	// (old credentials remain permanently revoked; re-pairing is still required).
	if changed {
		for _, m := range d.allKnownMachines() {
			if !d.isMachineRevoked(m) {
				m.wake()
			}
		}
	}
}

func (d *Devices) applyRevokedConfig(ids []wireids.MachineID, uids []devicewire.NodeUID) {
	changed, hasAny := d.swapRevokedSetsLocked(ids, uids)
	d.finishRevokedConfig(changed, hasAny)
}

// invalidateServiceCreds drops cached kind="service" credentials on Hub-bus reconnect so a revoke+unrevoke
// while this manager was disconnected cannot reuse stale cached connector credentials.
func (d *Devices) invalidateServiceCreds() {
	for _, m := range d.allKnownMachines() {
		if m.cfg.Kind != kindService {
			continue
		}
		m.mu.Lock()
		m.svc.cred = nil
		m.svc.ok = false
		m.svc.pairGen++
		m.svc.probeSeq++
		m.svc.attRev = ""
		m.mu.Unlock()
	}
}

// reportRevokedAlias notifies the Hub when a revoked NodeUID attempts to handshake under a new MachineID alias
// so the Hub can immediately revoke the alias machine's credentials and close its Persona Link.
func (d *Devices) reportRevokedAlias(mid wireids.MachineID, uid devicewire.NodeUID) {
	if mid == "" || uid == "" || d.opts.Hub == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = buswire.Call(ctx, d.opts.Hub, devicewire.RevokeAliasMethod, devicewire.RevokeAliasRequest{
		MachineID:  mid,
		MachineUID: uid,
	})
}

// RevokeMachine handles Hub -> Manager devicewire.MethodRevokeMachine immediately:
// records ID & UID in the local blacklist, aborts active nodeConn / node_resume_v1 retry loops,
// cuts tunnels, closes Persona Links with CloseRevoked (4002), and terminates center streams.
func (d *Devices) RevokeMachine(req devicewire.RevokeMachineRequest) devicewire.RevokeMachineReply {
	d.revoked.mu.Lock()
	if d.revoked.byID == nil {
		d.revoked.byID = map[wireids.MachineID]bool{}
	}
	if d.revoked.byUID == nil {
		d.revoked.byUID = map[devicewire.NodeUID]bool{}
	}
	if req.MachineID != "" {
		d.revoked.byID[req.MachineID] = true
	}
	if req.MachineUID != "" {
		d.revoked.byUID[req.MachineUID] = true
	}
	d.revoked.mu.Unlock()

	disconnected, linksClosed := d.enforceRevokedMachines(true)
	if req.MachineID != "" {
		d.cancelCenterStreams(req.MachineID)
	}
	d.logf("machines: enforced immediate revocation for id=%q uid=%q reason=%q (disconnected=%v links_closed=%d)",
		req.MachineID, req.MachineUID, req.Reason, disconnected, linksClosed)
	return devicewire.RevokeMachineReply{
		Disconnected: disconnected,
		LinksClosed:  linksClosed,
	}
}

func (d *Devices) allKnownMachines() []*Machine {
	seen := map[*Machine]bool{}
	var out []*Machine
	for _, list := range [][]*Machine{d.cfgMachines(), d.fleetAll()} {
		for _, m := range list {
			if m != nil && !seen[m] {
				seen[m] = true
				out = append(out, m)
			}
		}
	}
	return out
}

func (d *Devices) enforceRevokedMachines(forceAll bool) (disconnected bool, linksClosed int) {
	for _, l := range d.links.list() {
		if l.m != nil && d.isMachineRevoked(l.m) {
			l.close(link.CloseRevoked, "machine revoked")
			linksClosed++
		}
	}
	flushPeers := map[*Machine]bool{}
	for _, m := range d.allKnownMachines() {
		if !d.isMachineRevoked(m) {
			continue
		}
		d.cancelCenterStreams(wireids.MachineID(m.cfg.ID))
		for _, peer := range d.netCutMachinePeers(m, nodeproto.NetCutCredentialRevoked) {
			if peer != nil && peer != m && !d.isMachineRevoked(peer) {
				flushPeers[peer] = true
			}
		}
		if forceAll || m.hasActiveRevocableState() {
			if m.forceRevokeDisconnect() {
				disconnected = true
			}
		}
	}
	for peer := range flushPeers {
		peer.waitBulkNotes(netFlushWait)
	}
	return disconnected, linksClosed
}

func (m *Machine) hasActiveRevocableState() bool {
	m.mu.Lock()
	active := len(m.liveConns) > 0 || m.next != nil || m.peer != nil || m.link != nil || m.svc.cred != nil || m.svc.ok
	m.mu.Unlock()
	return active
}

// linkCredentialRevoked closes active Persona Links, tunnels, and nodeConns for a revoked link credential.
func (d *Devices) linkCredentialRevoked(tokenID string) {
	if tokenID == "" {
		return
	}
	for _, l := range d.links.list() {
		if l.tokenID != tokenID {
			continue
		}
		l.close(link.CloseRevoked, "credential revoked")
		if l.m != nil {
			d.netCutMachine(l.m, nodeproto.NetCutCredentialRevoked)
			l.m.forceRevokeDisconnect()
			if owner := d.machineByID(l.m.cfg.ID); owner != nil && owner != l.m {
				d.netCutMachine(owner, nodeproto.NetCutCredentialRevoked)
				owner.forceRevokeDisconnect()
			}
		}
	}
}

func (d *Devices) registerCenterStream(mid wireids.MachineID, cancel context.CancelFunc) func() {
	b := &d.centerStreams
	b.mu.Lock()
	if b.byMachine == nil {
		b.byMachine = map[wireids.MachineID]map[uint64]context.CancelFunc{}
	}
	b.next++
	seq := b.next
	if b.byMachine[mid] == nil {
		b.byMachine[mid] = map[uint64]context.CancelFunc{}
	}
	b.byMachine[mid][seq] = cancel
	b.mu.Unlock()
	return func() {
		b.mu.Lock()
		if set := b.byMachine[mid]; set != nil {
			delete(set, seq)
			if len(set) == 0 {
				delete(b.byMachine, mid)
			}
		}
		b.mu.Unlock()
	}
}

func (d *Devices) cancelCenterStreams(mid wireids.MachineID) {
	b := &d.centerStreams
	b.mu.Lock()
	set := b.byMachine[mid]
	delete(b.byMachine, mid)
	b.mu.Unlock()
	for _, cancel := range set {
		cancel()
	}
}

func (m *Machine) trackConn(c *nodeConn) {
	if c == nil {
		return
	}
	m.mu.Lock()
	if m.liveConns == nil {
		m.liveConns = map[*nodeConn]struct{}{}
	}
	m.liveConns[c] = struct{}{}
	m.mu.Unlock()
}

func (m *Machine) untrackConn(c *nodeConn) {
	if c == nil {
		return
	}
	m.mu.Lock()
	delete(m.liveConns, c)
	m.mu.Unlock()
}

func (m *Machine) learnRevokedUID(uid string) {
	if uid == "" {
		return
	}
	m.mu.Lock()
	m.uid = uid
	m.mu.Unlock()
}

// forceRevokeDisconnect immediately flags every live nodeConn as revoked (aborting any node_resume_v1 retry loop),
// closes all transports/peers/links without blocking on blackholed sockets, wipes cached service credentials,
// and wakes the run loop to park as "revoked".
func (m *Machine) forceRevokeDisconnect() bool {
	m.mu.Lock()
	conns := make([]*nodeConn, 0, len(m.liveConns)+1)
	for c := range m.liveConns {
		conns = append(conns, c)
	}
	if m.next != nil {
		conns = append(conns, m.next)
		m.next = nil
	}
	peer := m.peer
	m.endWarmLocked()
	m.svc.cred = nil
	m.svc.ok = false
	m.svc.pairGen++
	m.svc.probeSeq++
	m.svc.attRev = ""
	m.mu.Unlock()

	hadActive := len(conns) > 0 || peer != nil
	for _, c := range conns {
		// Mark revoked BEFORE closing the transport so OnLost -> resumeConn aborts immediately.
		c.revoked.Store(true)
		c.peer.Close(errMachineRevoked)
		c.cancel()
		if pipe := c.pipe(); pipe != nil {
			go pipe.close()
		}
	}
	if peer != nil {
		peer.Close(errMachineRevoked)
	}
	if l := m.currentLink(); l != nil {
		hadActive = true
		l.close(link.CloseRevoked, "machine revoked")
	}
	m.wake()
	if m.d != nil {
		m.d.changed()
	}
	return hadActive
}
