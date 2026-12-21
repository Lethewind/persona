package hub

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Each Manager normally uses the same package source as the Hub.
var managerPackageSource = func(h *Hub, _ string) (string, string) { return h.nodePackages() }

// devicesConfigFor is what the hub hands manager id: the machines it carries (ownership.go); the mesh's members
// only to the carrier.
func (h *Hub) devicesConfigFor(id string) devicewire.Config {
	out := devicewire.Config{Machines: []json.RawMessage{}, HubID: h.hubID(), HubName: h.hubName(), HubVersion: h.version}
	if h.cfg != nil && h.publicShareBuildExists() {
		out.SharePublicOrigin = h.sharingOrigin()
	}
	out.ShareAuthorities = map[string]devicewire.ShareAuthority{}
	// Authority follows the trusted roster, including machines a recorded keeper
	// holds out of hub.json. The actual machine-list handover below is unchanged.
	for _, mc := range h.knownEntries() {
		if h.entryOwner(mc.ID) != id || h.isMachineRevoked(wireids.MachineID(mc.ID), "") {
			continue
		}
		if store := h.shareRoutingStore(); store != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			route, err := store.ShareRouting(ctx, h.hubID(), mc.ID, id)
			cancel()
			if err == nil {
				out.ShareRoutingHandle = route.Handle
				out.ShareAuthorities[mc.ID] = route.Authority
			}
		}
	}
	if len(out.ShareRoutingHandle) == 0 {
		if store := h.managerShareHandleStore(); store != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			handle, err := store.EnsureManagerShareHandle(ctx, id)
			cancel()
			if err == nil && len(handle) == 16 {
				out.ShareRoutingHandle = handle
			}
		}
	}
	out.AutoUpdateNodes = h.upd.nodesEnabled() && h.upd.isConfirmed() && !h.drQuarantined()
	for _, mc := range h.cfgEntries() {
		if h.entryOwner(mc.ID) != id {
			continue
		}
		if b, err := json.Marshal(mc); err == nil {
			out.Machines = append(out.Machines, b)
		}
	}
	if h.cfg != nil {
		out.TailcatDERPMapURL = h.cfg.Tailcat.DERPMapURL
		out.PrivateNetwork = h.cfg.Security.PrivateNetworkOnly
		out.WebURL = h.webURL()
		out.LinkSwitch = h.linkPairable() // and it answers devices.link_switch.* (link_switch.go)
	}
	out.NodePackagesURL, out.NodePackagesProxy = managerPackageSource(h, id)
	if h.upd != nil {
		target, hold := h.upd.confirmedDevelopment()
		if id != assistantwire.AssistantID {
			var err error
			out.ManagerFromGeneration, err = managerPredecessor()
			if err != nil {
				h.logf("holding Manager update: %v", err)
				target, hold = nil, true
			} else if publishedManagerPredecessor != nil {
				out.ManagerFromGeneration = publishedManagerPredecessor()
			}
		}
		if !hold && h.managerCan(id, devicewire.PublishedPackagesCapability) {
			out.PublishedTarget = h.upd.publishedBuild()
		}
		if target != nil && id != assistantwire.AssistantID {
			if h.managerCan(id, devicewire.DevelopmentPackagesCapability) {
				out.DevelopmentTarget = target
			} else {
				hold = true
			}
		}
		if hold {
			out.DevelopmentHold = true
			out.AutoUpdateNodes, out.HubVersion, out.NodePackagesURL = false, "", ""
		}
	}
	if every, timeout, set := h.linkPingTimes(); set {
		out.LinkPingMS, out.LinkPingTimeoutMS = int(every.Milliseconds()), int(timeout.Milliseconds())
	}
	msg := h.linkEndpoints()
	out.HubFP, out.HubFPNext = msg.FP, msg.FPNext
	out.MeshHubs, out.LinkVia = msg.MeshHubs, msg.Via
	for _, e := range msg.Endpoints {
		out.Endpoints = append(out.Endpoints, devicewire.LinkEndpoint{URL: e.URL, Kind: e.Kind})
	}
	if id == h.devicesOwner() {
		out.Mesh = h.devicesMesh()
	}
	out.MachinesOwn = h.ownsList(id) // its own list is the list; the hub edits it (machines_kept.go)
	if out.MachinesOwn && h.listHeld(id) {
		// It holds its list as its own: the hand-over carries none. What hub.json stages for it is put to it
		// (settleOwnList); the first hand-over, before it said so, still carries them for it to take over.
		out.Machines = nil
	}
	if !out.MachinesOwn && h.keepsAny(id) {
		// A manager that keeps machines in its own list, on a build that no longer does: its manager.json is not
		// written over with a list without them (a phase-2 build writes every hand-over that has one).
		out.Machines = nil
		h.warnKeeperOld(id)
	}
	out.PendingUnknown = h.trustUnknown()
	for _, mid := range h.pendingMachineIDs() {
		if h.entryOwner(mid) == id {
			out.Pending = append(out.Pending, mid)
		}
	}
	out.RevokedMachines, out.RevokedNodeUIDs = h.trust.revocations.Snapshot()
	return out
}

// webURL is public_url as the web app's address for Persona Link (devicewire.Config.WebURL), as addressOf reads it: an
// https one only, its sub-path kept, without a trailing slash; "" otherwise (a plain http one is how the apps reach
// the hub on the LAN).
func (h *Hub) webURL() string {
	if base, _, ok := h.addressOf(h.cfg.PublicURL); ok && strings.HasPrefix(base, "https://") {
		return base
	}
	return ""
}

// nodePackages is where the manager fetches node builds (hub.json's node_packages): its url, else the hub's update
// source (hub.json's update.url, else the build's: a release hub's, a Docker image built with one), then through
// update.proxy unless node_packages.proxy names one; "off" none.
func (h *Hub) nodePackages() (url, proxy string) {
	if h.cfg != nil {
		url, proxy = h.cfg.NodePackages.URL, h.cfg.NodePackages.Proxy
	}
	switch strings.TrimSpace(url) {
	case "off":
		return "", ""
	case "":
		url = h.updateURL()
		if strings.TrimSpace(proxy) == "" && h.cfg != nil {
			proxy = h.cfg.Update.Proxy // as written: the manager's netproxy refuses one that does not read, never goes around it
		}
	}
	return strings.TrimRight(strings.TrimSpace(url), "/"), proxy
}

// devicesMesh is the mesh as the manager needs it (nil without one).
func (h *Hub) devicesMesh() *devicewire.Mesh {
	ms := &h.mesh
	ms.mu.Lock()
	running := ms.running
	var settle time.Time
	if running && len(ms.peers) > 0 && len(ms.links) == 0 {
		settle = ms.started.Add(meshSettle)
	}
	ms.mu.Unlock()
	if !running {
		if h.drQuarantined() {
			return &devicewire.Mesh{Member: true, Hubs: map[string]devicewire.MeshHub{}}
		}
		return nil
	}
	out := &devicewire.Mesh{Member: h.isMember() || h.drQuarantined(), SettleUntil: settle, Hubs: map[string]devicewire.MeshHub{}}
	if h.cfg != nil {
		out.PathSwitchMS = h.cfg.Mesh.pathSwitch().Milliseconds()
	}
	if out.Member {
		out.CenterName = h.hubNameOf(h.centerID())
	}
	v := h.meshView()
	if v != nil {
		for id, vh := range v.hubs {
			if id == h.hubID() {
				continue
			}
			out.Hubs[id] = devicewire.MeshHub{Name: h.hubNameOf(id), Reachable: vh.reachable, RTTMS: v.rttTo(id)}
		}
	}
	if !out.Member {
		for _, r := range h.memberRecords() {
			mr := devicewire.MemberRecord{HubID: r.HubID}
			for _, rm := range r.Machines {
				cfg, _ := json.Marshal(rm.Cfg)
				mr.Machines = append(mr.Machines, devicewire.RecMachine{ID: rm.ID, Cfg: cfg, Kind: rm.Kind, Avail: rm.Avail, RTTMS: rm.RTTMS})
			}
			out.Members = append(out.Members, mr)
		}
	}
	return out
}

// devicesConfigChanged hands the manager the config again if it changed (a regroup of the mesh, an entry added, the
// hub's addresses), at most every 200 ms.
func (h *Hub) devicesConfigChanged() {
	h.queueDevicesConfig(false)
}

func (h *Hub) devicesPushLock(id string) *sync.Mutex {
	d := &h.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.pushMu == nil {
		d.pushMu = map[string]*sync.Mutex{}
	}
	mu := d.pushMu[id]
	if mu == nil {
		mu = &sync.Mutex{}
		d.pushMu[id] = mu
	}
	return mu
}

// pushDevicesConfigNow hands every connected manager the latest config synchronously when it changed.
func (h *Hub) pushDevicesConfigNow()   { h.pushDevicesConfigAll(false) }
func (h *Hub) pushDevicesConfigForce() { h.pushDevicesConfigAll(true) }

func (h *Hub) pushDevicesConfigAll(force bool) {
	for _, p := range h.busRoster() {
		if p.Role == bus.RoleManager {
			h.pushDevicesConfigFor(p.ID, force)
		}
	}
}

func (h *Hub) pushDevicesConfigFor(id string, force bool) {
	mu := h.devicesPushLock(id)
	mu.Lock()
	defer mu.Unlock()
	c := h.busConnOf(id)
	if c == nil || c.peer == nil || c.devicesHelloPending.Load() > 0 {
		return
	}
	cfg := h.devicesConfigFor(id)
	b, _ := json.Marshal(cfg)
	if h.busConnOf(id) != c || c.devicesHelloPending.Load() > 0 {
		return
	}
	d := &h.devices
	d.mu.Lock()
	if force {
		delete(d.sent, id)
	}
	same := !force && d.sentConn[id] == c && bytes.Equal(b, d.sent[id])
	d.mu.Unlock()
	if same {
		return
	}
	ctx := cmp.Or(c.ctx, context.Background())
	if err := c.peer.NotifyContext(ctx, devicewire.EventConfig, json.RawMessage(b)); err != nil {
		return
	}
	if h.busConnOf(id) != c {
		return
	}
	d.mu.Lock()
	if d.sent == nil {
		d.sent = map[string][]byte{}
	}
	if d.sentConn == nil {
		d.sentConn = map[string]*busConn{}
	}
	d.sent[id] = b
	d.sentConn[id] = c
	d.mu.Unlock()
}

// An explicit policy write can be repeated after the publisher activates its
// immutable packages. It must reach managers even when the config is unchanged.
func (h *Hub) queueDevicesConfig(checkNodes bool) {
	d := &h.devices
	d.mu.Lock()
	d.nodeUpdateDue = d.nodeUpdateDue || checkNodes
	if d.due {
		d.mu.Unlock()
		return
	}
	d.due = true
	d.mu.Unlock()
	time.AfterFunc(200*time.Millisecond, func() {
		d.mu.Lock()
		d.due = false
		checkNodes := d.nodeUpdateDue
		d.nodeUpdateDue = false
		d.mu.Unlock()
		h.pushDevicesConfigNow()
		if checkNodes && h.upd.nodesEnabled() && h.upd.isConfirmed() && !h.drQuarantined() {
			h.updateNodes(context.Background())
		}
	})
}

// devicesHello is the hello's devices section for manager id: the machines it carries (none, for most).
func (h *Hub) devicesHello(id string) *devicewire.Config {
	return h.devicesHelloForConn(id, h.busConnOf(id), false)
}

func (h *Hub) devicesHelloForConn(id string, c *busConn, clearPending bool) *devicewire.Config {
	mu := h.devicesPushLock(id)
	mu.Lock()
	defer mu.Unlock()
	cfg := h.devicesConfigFor(id)
	b, _ := json.Marshal(cfg)
	if c != nil {
		if clearPending {
			c.devicesHelloPending.Add(-1)
		}
		if h.busConnOf(id) != c {
			return &cfg
		}
	}
	d := &h.devices
	d.mu.Lock()
	if d.sent == nil {
		d.sent = map[string][]byte{}
	}
	if d.sentConn == nil {
		d.sentConn = map[string]*busConn{}
	}
	d.sent[id] = b
	d.sentConn[id] = c
	d.mu.Unlock()
	return &cfg
}

func (h *Hub) forgetDevicesSentConn(c *busConn) {
	if c == nil || c.ident.ID == "" {
		return
	}
	d := &h.devices
	d.mu.Lock()
	if d.sentConn[c.ident.ID] == c {
		delete(d.sentConn, c.ident.ID)
	}
	d.mu.Unlock()
}

// cfgEntries is hub.json's machines and those added since it started.
func (h *Hub) cfgEntries() []MachineConfig {
	d := &h.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.started && h.cfg != nil {
		return slices.Clone(h.cfg.Machines)
	}
	return slices.Clone(d.entries)
}

// cfgEntry is the hub.json entry with this id (nil: none).
func (h *Hub) cfgEntry(id string) *MachineConfig {
	for _, mc := range h.cfgEntries() {
		if mc.ID == id {
			return &mc
		}
	}
	return nil
}

// addMachineLive hands the manager a hub.json entry the admin page just added: it connects it now. A hub that is not
// running (tests) reads it at its next start.
func (h *Hub) addMachineLive(mc MachineConfig) {
	d := &h.devices
	d.mu.Lock()
	if !d.started {
		d.mu.Unlock()
		return
	}
	for _, e := range d.entries {
		if e.ID == mc.ID {
			d.mu.Unlock()
			return
		}
	}
	d.entries = append(d.entries, mc)
	d.mu.Unlock()
	h.setLeaving(mc.ID, false) // added again after a reject (machine_trust.go)
	h.logf("[%s] added (%s): the manager connects it", mc.ID, kindOf(mc))
	h.devicesConfigChanged()
	h.meshTouch()
}

// removeMachineLive takes a hub.json entry out of what the manager connects: it lets the computer go now. A hub that
// is not running (tests) does not read it again.
func (h *Hub) removeMachineLive(id string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	_ = h.retireShareMachine(ctx, id)
	cancel()
	d := &h.devices
	d.mu.Lock()
	if !d.started {
		d.mu.Unlock()
		return
	}
	n := len(d.entries)
	d.entries = slices.DeleteFunc(d.entries, func(e MachineConfig) bool { return e.ID == id })
	gone := len(d.entries) != n
	d.mu.Unlock()
	if !gone {
		return
	}
	h.logf("[%s] removed: the manager lets it go", id)
	h.forgetMachineOwner(context.Background(), id) // added again, it starts at the carrier
	h.forgetMachineEntry(id)
	h.devicesConfigChanged()
	h.meshTouch()
}

// addedLive is the entries added while the hub runs (pendingRestart).
func (h *Hub) addedLive() []MachineConfig {
	d := &h.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.started || h.cfg == nil {
		return nil
	}
	var out []MachineConfig
	for _, e := range d.entries {
		if !slices.ContainsFunc(h.cfg.Machines, func(c MachineConfig) bool { return c.ID == e.ID }) {
			out = append(out, e)
		}
	}
	return out
}

func kindOf(c MachineConfig) string { return kindName(c.Kind) }

// kindName is an entry's kind as kindOf says it: "" is ssh.
func kindName(kind string) string {
	if kind == "" {
		return "ssh"
	}
	return kind
}

// withoutName is the entry but for its name, which the running hub takes as it is (machine_rename.go).
func (c MachineConfig) withoutName() MachineConfig {
	c.Name = ""
	return c
}

// forMesh is a hub.json entry as a member tells the center about it: no ssh host, tailcat address or binary path.
func (c MachineConfig) forMesh() MachineConfig {
	c.SSHHost, c.TailcatAddr, c.RemoteBin, c.Address, c.Proxy = "", "", "", "", ""
	return c
}

// linkPingTimes are the heartbeats of the Persona Links the hub relays: hub.json's link section (config_link.go), else
// link.PingEvery and PingTimeout; tests set their own (h.linkPing). set: not the defaults, the manager is told them
// (devicesConfigFor) and tells Persona Link.
func (h *Hub) linkPingTimes() (every, timeout time.Duration, set bool) {
	if h.linkPing[0] > 0 {
		return h.linkPing[0], h.linkPing[1], true
	}
	if h.cfg != nil {
		if every, timeout, ok := h.cfg.Link.pingTimes(); ok {
			return every, timeout, true
		}
	}
	return link.PingEvery, link.PingTimeout, false
}

// memberRecords are the records of the hubs whose computers the center reaches through them: the other hubs that
// take this hub for their center, not seen for too long excluded.
func (h *Hub) memberRecords() []*hubRecord {
	self := h.hubID()
	ms := &h.mesh
	ms.mu.Lock()
	defer ms.mu.Unlock()
	if !ms.running {
		return nil
	}
	var out []*hubRecord
	for id, r := range ms.records {
		if id == self || r.Center != self || time.Since(ms.seenAt[id]) > meshRecordKeep {
			continue
		}
		if _, paired := ms.peers[id]; !paired && !h.meshView().reachable(id) {
			continue // left the group (no longer paired with anyone here)
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].HubID < out[j].HubID })
	return out
}
