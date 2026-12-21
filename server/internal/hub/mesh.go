package hub

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/federation"
)

const (
	meshPublishDelay = 150 * time.Millisecond // records changing together go out as one
	meshRecordKeep   = 7 * 24 * time.Hour     // a record not heard of for this long is forgotten
	meshTTL          = 8                      // hops a forwarded message or request may take
)

// Refresh round trips and expire stale records at this interval.
var meshRefreshEvery = 30 * time.Second

type meshState struct {
	mu             sync.Mutex
	running        bool // initMesh ran (a hub in unit tests has no mesh: everything is local)
	ctx            context.Context
	started        time.Time
	epoch, rev     int64
	committedPeers map[string]string      // local credential loaded or read back after commit
	peerReadRetry  map[string]struct{}    // pairings awaiting confirmation
	peersUnread    bool                   // the initial peer list must be retried
	linkSerial     uint64                 // order in which peer handshakes began
	links          map[string]*peerLink   // hub id -> its live link
	records        map[string]*hubRecord  // hub id -> its newest record, this hub's own included
	seenAt         map[string]time.Time   // hub id -> when its record last arrived or it was reachable
	peers          map[string]db.Peer     // the paired hubs (peers table)
	dialers        map[string]*peerDialer // hub id -> the loop dialing it
	built          []byte                 // the last record this hub published, without its rev
	publish        bool                   // a publish is scheduled
	snapshotMu     sync.Mutex             // only one records snapshot may be written at a time
	seenWake       chan struct{}
	seenPending    map[string]db.Peer // changed peer names and endpoints awaiting persistence
	saveAt         time.Time          // records last persisted
	dirty          bool               // records changed since
	saveDeferred   bool               // persist deferred by snapshot pause

	groupMu           sync.Mutex // orders durable elections and the corresponding role changes
	pendingGroup      meshGroup  // retry under groupMu
	pendingPeer       string     // immediate sender of a remote proposal
	pendingCredential string
	pendingLocal      meshGroup // selected by a committed pairing change
	groupUnread       bool      // a failed startup read must not bootstrap a primary
	group             meshGroup // the center and its term (mesh_group.go)
	// handedTo: the center (and term) this hub last handed its device credentials to (mesh_group.go).
	handedTo      meshGroup
	handoverRetry *time.Timer

	view atomic.Pointer[meshView]
	// changed is closed and replaced whenever the view changes (waiters: dialers, the admin page).
	changed chan struct{}
	// kick coalesces work for viewLoop outside the link reader.
	kick chan struct{}

	discovered map[string]discoveredHub // mDNS (mesh_discovery.go)
	dialErr    map[string]peerDialState // hub id -> how dialing it went

	server *peerServer
	ping   [2]time.Duration // tests: heartbeat interval and timeout

	// centerAPI is the API as the center serves it (http.go): the requests members pass on go there.
	centerAPI atomic.Value
	// localAuthedAPI is the post-auth API stack (quiesceGate -> extensionAPIs -> api) used by standby local voice
	// fallback after the caller has been verified by the primary hub over the authenticated mesh link.
	localAuthedAPI atomic.Value
	// peerAuth holds in-memory primary-verified full device principals on a member hub for standby voice fallback
	// during primary outages; peerAuthRevoked fences revoked device IDs and token hashes (never written to store).
	peerAuth        map[string]cachedPeerAuth
	peerAuthRevoked map[string]struct{}
	// proxied: requests this member is passing on to the center now (peer_http.go).
	proxied map[*context.CancelFunc]struct{}
}

// Load durable group membership before the machines reconnect.
func (h *Hub) initMesh(ctx context.Context) {
	ms := &h.mesh
	ms.mu.Lock()
	ms.running, ms.ctx, ms.started, ms.epoch = true, ctx, time.Now(), time.Now().UnixNano()
	// The federation Mesh view holds pointers to these exact fields, so
	// replacing the map/channel headers here is visible to it through the
	// pointers; no map-header reuse workaround is needed.
	ms.links, ms.records, ms.seenAt = map[string]*peerLink{}, map[string]*hubRecord{}, map[string]time.Time{}
	ms.peers, ms.dialers = map[string]db.Peer{}, map[string]*peerDialer{}
	ms.committedPeers = make(map[string]string)
	ms.peerReadRetry = map[string]struct{}{}
	ms.seenPending = map[string]db.Peer{}
	ms.dialErr = map[string]peerDialState{}
	ms.proxied = map[*context.CancelFunc]struct{}{}
	ms.changed, ms.kick = make(chan struct{}), make(chan struct{}, 1)
	ms.seenWake = make(chan struct{}, 1)
	ms.mu.Unlock()
	go h.viewLoop(ctx)
	if h.store != nil {
		// The epoch orders this run's records after the last run's, whatever the clock did meanwhile.
		var last int64
		if _, err := h.store.Setting(ctx, "mesh.epoch", &last); err != nil {
			h.logf("mesh: load epoch: %v", err)
		}
		ms.mu.Lock()
		ms.epoch = max(ms.epoch, last+1)
		epoch := ms.epoch
		ms.mu.Unlock()
		if err := h.store.PutSetting(ctx, "mesh.epoch", epoch); err != nil {
			h.logf("mesh: save epoch: %v", err)
		}
		var kept map[string]keptRecord
		if _, err := h.store.Setting(ctx, "mesh.records", &kept); err != nil {
			h.logf("mesh: load records: %v", err)
		}
		ms.mu.Lock()
		for id, k := range kept {
			if k.Record != nil && k.Record.HubID == id && time.Since(k.Seen) < meshRecordKeep {
				ms.records[id], ms.seenAt[id] = k.Record, k.Seen
			} else {
				ms.dirty = true
			}
		}
		ms.mu.Unlock()
	}
	h.loadGroup(ctx)
	if h.peerStore() != nil {
		go h.peerSeenLoop(ctx)
		h.loadPeers(ctx)
	}
	h.meshRebuild()
}

func (h *Hub) loadPeers(ctx context.Context) {
	ms := &h.mesh
	list, err := h.peerStore().Peers(ctx)
	ms.mu.Lock()
	recovery := ms.peersUnread
	ms.peersUnread = err != nil
	if err != nil {
		ms.mu.Unlock()
		h.logf("mesh: load peers: %v", err)
		return
	}
	for _, p := range list {
		if _, published := ms.peers[p.HubID]; published {
			continue
		}
		ms.peers[p.HubID] = p
		if recovery {
			// A live pairing may have changed during this read. Confirm the
			// candidate on the worker before it can authenticate or dial.
			meshPut(&ms.peerReadRetry, p.HubID, struct{}{})
			meshWake(ms.seenWake)
		} else {
			ms.committedPeers[p.HubID] = p.CredentialID
			h.meshHandleLocked().ReconcilePeerRecord(p)
		}
	}
	ms.mu.Unlock()
	if len(list) == 0 {
		h.leftGroup()
	}
}

// startMesh starts what needs the hub's TLS identity and addresses: the dialers, discovery and the record loop.
func (h *Hub) startMesh(ctx context.Context) {
	h.startPeerServer(ctx)
	h.startLinkTunnelServer(ctx)
	ms := &h.mesh
	ms.mu.Lock()
	peers := slices.AppendSeq(make([]db.Peer, 0, len(ms.peers)), maps.Values(ms.peers))
	ms.mu.Unlock()
	for _, p := range peers {
		h.startPairedDialer(p)
	}
	go h.meshLoop(ctx)
	if h.cfg.Mesh.discovery() {
		go h.runDiscovery(ctx)
	}
	h.meshTouch()
}

type keptRecord struct {
	Record *hubRecord `json:"record"`
	Seen   time.Time  `json:"seen"`
}

// meshView is the current picture; nil while the mesh is not running.
func (h *Hub) meshView() *meshView { return h.mesh.view.Load() }

// meshTouch schedules this hub's record to be built and, when it changed, sent.
func (h *Hub) meshTouch() {
	ms := &h.mesh
	ms.mu.Lock()
	if !ms.running || ms.publish {
		ms.mu.Unlock()
		return
	}
	ms.publish = true
	ms.mu.Unlock()
	time.AfterFunc(meshPublishDelay, func() {
		ms.mu.Lock()
		ms.publish = false
		ms.mu.Unlock()
		h.meshPublish(false)
	})
}

// meshPublish builds this hub's record and floods it when it differs from the last one (or always, when forced).
func (h *Hub) meshPublish(force bool) {
	h.meshPublishRecord(force, h.buildRecord)
}

func (h *Hub) meshPublishRecord(force bool, build func() *hubRecord) {
	if h.drSelfFenced() {
		return
	}
	ms := &h.mesh
	ms.mu.Lock()
	for ms.running {
		base := ms.rev
		ms.mu.Unlock()

		rec := build()
		body, _ := json.Marshal(rec)

		ms.mu.Lock()
		if ms.rev != base {
			// Retry with the current topology before assigning a revision.
			continue
		}
		if !ms.running {
			break
		}
		// Even an unchanged snapshot supersedes an older build that is still in flight.
		ms.rev++
		if !force && bytes.Equal(body, ms.built) {
			break
		}
		ms.built = body
		rec.Epoch, rec.Rev = ms.epoch, ms.rev
		ms.records[rec.HubID], ms.seenAt[rec.HubID] = rec, time.Now()
		links := ms.linkList()
		ms.mu.Unlock()
		for _, l := range links {
			l.SendRecord(rec)
		}
		h.meshRebuild()
		return
	}
	ms.mu.Unlock()
}

// buildRecord is this hub's record as things are now (epoch and rev are set when it is published).
func (h *Hub) buildRecord() *hubRecord {
	port, fp, fpNext := h.tlsPins()
	rec := &hubRecord{HubID: h.hubID(), Name: h.hubName(), Version: h.version, TLSPort: port, FP: fp, FPNext: fpNext, PlainEndpoints: h.plainEndpoints(), Instance: h.drInstance(), CenterInstance: h.drCenterInstance()}
	rec.Endpoints = h.meshEndpoints(false)
	ms := &h.mesh
	ms.mu.Lock()
	for _, l := range ms.linkList() {
		rec.Neighbors = append(rec.Neighbors, recNeighbor{HubID: l.HubID, RTTMS: l.RTTMS()})
	}
	if !ms.groupUnread {
		rec.Center, rec.Term = ms.group.Center, ms.group.Term
	}
	ms.mu.Unlock()
	rec.Machines = h.recordEntries() // how the manager reaches each (devices_link.go)
	rec.AppOrigins = h.localArtifactAppOrigins()
	rec.ShareOrigins = h.localPublicShareOrigins()
	if h.isCenter() {
		if origin, _, dedicated := h.sharingOriginTarget(); origin != "" {
			rec.SharingOrigin = origin
			rec.SharingDedicated = dedicated
		}
		if origin := h.artifactsOrigin(); origin != "" {
			rec.ArtifactsOrigin = origin
			rec.ArtifactsAliasOrigins = h.localArtifactsAliasOrigins()
			rec.ArtifactsAllowIndexing = h.cfg != nil && h.cfg.Artifacts != nil && h.cfg.Artifacts.AllowIndexing
		}
		ctx, cancel := context.WithTimeout(context.Background(), meshSignInTimeout)
		rec.SignIn = h.meshSignInIdentity(ctx)
		cancel()
		rec.RevokedSync = true
		rec.RevokedMachines, rec.RevokedNodeUIDs = h.trust.revocations.Snapshot()
		rec.RevokedEntries = h.trust.revocations.SnapshotEntries(h.machinesWithUID)
	}
	return rec
}

// linkList is the live links (ms.mu held).
func (ms *meshState) linkList() []*peerLink {
	out := slices.AppendSeq(make([]*peerLink, 0, len(ms.links)), maps.Values(ms.links))
	slices.SortFunc(out, func(a, b *peerLink) int { return cmp.Compare(a.HubID, b.HubID) })
	return out
}

// Flood newer records to every link except their sender.
func (h *Hub) meshRecord(from *peerLink, rec *hubRecord) {
	if rec == nil || rec.HubID == "" {
		return
	}
	peerID := rec.HubID
	if from != nil && from.HubID != "" {
		peerID = from.HubID
	}
	if fence := federation.EvaluateDRRecordFence(h.hubID(), h.drInstance(), h.group(), h.drSelfFenced(), peerID, rec); fence.Action() == federation.DRFenceSelfFence {
		h.enterDRSelfFence(context.Background(), fence.LocalTerm(), fence.ObservedTerm(), fence.ObservedFrom(), fence.Reason())
		if from != nil {
			from.Close(websocket.StatusPolicyViolation, "dr self-fenced")
		}
		return
	}
	if rec.HubID == h.hubID() {
		return
	}
	h.admin.dr.RememberInstance(rec.HubID, rec.Instance)
	h.admin.dr.RememberInstance(rec.Center, rec.CenterInstance)
	ms := &h.mesh
	ms.mu.Lock()
	if from != nil && !h.activePeerLocked(from) {
		ms.mu.Unlock()
		return
	}
	fromID := ""
	if from != nil {
		fromID = from.HubID
	}
	cur := ms.records[rec.HubID]
	if !rec.Newer(cur) {
		pinChanged := h.meshHandleLocked().ApplyDirectDuplicatePeerPins(fromID, cur, rec)
		ms.mu.Unlock()
		if cur != nil && rec.Epoch == cur.Epoch && rec.Rev == cur.Rev {
			h.maybeSyncCenterRevocations(from, rec)
		}
		if pinChanged {
			h.meshRebuild()
		}
		return
	}
	ms.records[rec.HubID], ms.seenAt[rec.HubID], ms.dirty = rec, time.Now(), true
	var others []*peerLink
	for _, l := range ms.links {
		if l != from {
			others = append(others, l)
		}
	}
	h.meshHandleLocked().ApplyPeerRecordUpdate(fromID, cur, rec)
	ms.mu.Unlock()
	for _, l := range others {
		l.SendRecord(rec)
	}
	propInst := rec.CenterInstance
	if rec.Center == rec.HubID && rec.Instance != "" {
		propInst = rec.Instance
	}
	h.adoptPeerGroupInstance(from, meshGroup{Center: rec.Center, Term: rec.Term}, propInst, "the record of "+shortID(rec.HubID)) // a larger term elsewhere wins (mesh_group.go)
	h.maybeSyncCenterRevocations(from, rec)
	h.meshRebuild()
}

func (h *Hub) maybeSyncCenterRevocations(from *peerLink, rec *hubRecord) {
	if from != nil && from.HubID == rec.HubID && !h.isCenter() && rec.HubID == h.centerID() && rec.RevokedSync {
		go h.syncCenterMachineRevocations(rec)
	}
}

func meshWake(ch chan<- struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func meshPut[K comparable, V any](m *map[K]V, key K, value V) {
	if *m == nil {
		*m = make(map[K]V)
	}
	(*m)[key] = value
}

// A slow database must not hold up routing, credential handover or failover.
func (h *Hub) peerSeenLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-h.mesh.seenWake:
			ms := &h.mesh
			ms.mu.Lock()
			// Snapshot keys then clear the shared map in place: the federation
			// Mesh handle shares this map header, and deleting while ranging
			// the same map would empty the follow-up iteration.
			retries := make([]string, 0, len(ms.peerReadRetry))
			for id := range ms.peerReadRetry {
				retries = append(retries, id)
				delete(ms.peerReadRetry, id)
			}
			ms.mu.Unlock()
			for _, id := range retries {
				h.confirmPeer(ctx, id)
			}
			h.flushPeerSeen(ctx)
		}
	}
}

// flushPeerSeen runs on the peer metadata worker. A failed write can retry on the next refresh.
func (h *Hub) flushPeerSeen(ctx context.Context) {
	federation.FlushPeerSeen(ctx, h.meshHandleLocked(), h.peerStore())
}

// meshRebuild works the picture out again from the records and acts on what changed.
func (h *Hub) meshRebuild() {
	ms := &h.mesh
	ms.mu.Lock()
	if !ms.running {
		ms.mu.Unlock()
		return
	}
	self := h.hubID()
	own := hubRecord{HubID: self}
	if rec := ms.records[self]; rec != nil {
		own = *rec
	} else {
		own.Name = h.hubName()
	}
	now := time.Now()
	old := ms.view.Load()
	for id, seen := range ms.seenAt {
		if id == self {
			continue
		}
		if ms.records[id] == nil {
			delete(ms.seenAt, id)
		} else if now.Sub(seen) >= meshRecordKeep && !old.reachable(id) {
			// A new live neighbor must not resurrect its long-expired topology.
			ms.forgetRecord(id)
		}
	}
	// Only the published record needs a stable neighbor order. Routes resolve ties by ID.
	own.Neighbors = make([]recNeighbor, 0, len(ms.links))
	for _, l := range ms.links {
		own.Neighbors = append(own.Neighbors, recNeighbor{HubID: l.HubID, RTTMS: l.RTTMS()})
	}
	v := computeView(&own, ms.records)
	for id, vh := range v.hubs {
		if vh.reachable {
			ms.seenAt[id] = now
		} else if now.Sub(ms.seenAt[id]) >= meshRecordKeep {
			delete(v.hubs, id)
			ms.forgetRecord(id)
		}
	}
	ms.view.Store(v)
	close(ms.changed)
	ms.changed = make(chan struct{})
	ms.mu.Unlock()
	meshWake(ms.kick)
}

func (ms *meshState) forgetRecord(id string) {
	delete(ms.records, id)
	delete(ms.seenAt, id)
	ms.dirty = true
}

// Apply the newest topology and periodically resend revocations.
func (h *Hub) viewLoop(ctx context.Context) {
	ms := &h.mesh
	resend := time.NewTicker(revocationResendEvery)
	defer resend.Stop()
	var applied *meshView
	var lastShareOrigin string
	var lastShareDedicated bool
	for {
		select {
		case <-ctx.Done():
			return
		case <-resend.C:
			h.sendRevocations(newlyReachable(nil, ms.view.Load()))
			continue
		case <-ms.kick:
		}
		v := ms.view.Load()
		if reachableHubs(applied) != reachableHubs(v) {
			h.sendLinkEndpoints()
		}
		if h.isCenter() {
			shareOrigin, _, shareDedicated := h.sharingOriginTarget()
			if shareOrigin != lastShareOrigin || shareDedicated != lastShareDedicated {
				lastShareOrigin, lastShareDedicated = shareOrigin, shareDedicated
				h.devicesConfigChanged()
				h.meshTouch()
			}
		}
		h.fleetRegroup()
		h.handOverCredentials()
		h.sendRevocations(newlyReachable(applied, v))
		applied = v
	}
}

// newlyReachable is the other hubs v can reach and old could not.
func newlyReachable(old, v *meshView) []string {
	var out []string
	for id := range v.onlineIDs {
		if id != v.self && !old.reachable(id) {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

// reachableHubs is how many hubs of the group are online, this one included.
func reachableHubs(v *meshView) int {
	n := 0
	for range v.onlineIDs {
		n++
	}
	return max(n, 1)
}

// Retry pending writes and refresh liveness on idle meshes.
func (h *Hub) meshLoop(ctx context.Context) {
	t := time.NewTicker(meshRefreshEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		h.mesh.mu.Lock()
		unread, peersUnread := h.mesh.groupUnread, h.mesh.peersUnread
		pending := len(h.mesh.seenPending) > 0 || len(h.mesh.peerReadRetry) > 0
		h.mesh.mu.Unlock()
		if unread {
			h.loadGroup(ctx)
		}
		if peersUnread {
			h.loadPeers(ctx)
		}
		h.retryGroup()
		if pending {
			meshWake(h.mesh.seenWake)
		}
		h.meshPublish(false)
		h.meshPersist(false)
		h.fleetRegroup()
	}
}

// Persist fresh remote records at most once a minute unless forced.
func (h *Hub) meshPersist(force bool) {
	ms := &h.mesh
	ms.snapshotMu.Lock()
	defer ms.snapshotMu.Unlock()
	ms.mu.Lock()
	now := time.Now()
	self := h.hubID()
	for id, seen := range ms.seenAt {
		if id != self && now.Sub(seen) >= meshRecordKeep {
			ms.mu.Unlock()
			h.meshRebuild() // also ages an idle mesh that has no new records
			ms.mu.Lock()
			break
		}
	}
	if h.store == nil || !force && (!ms.dirty || now.Sub(ms.saveAt) < time.Minute) {
		ms.mu.Unlock()
		return
	}
	kept := make(map[string]keptRecord, len(ms.records))
	for id, r := range ms.records {
		if id != self && (now.Sub(ms.seenAt[id]) < meshRecordKeep || ms.view.Load().reachable(id)) {
			kept[id] = keptRecord{Record: r, Seen: ms.seenAt[id]}
		}
	}
	ms.dirty = false
	ms.mu.Unlock()
	if !h.quiesce.beginOrDefer(func() {
		ms.mu.Lock()
		ms.dirty = true
		ms.saveDeferred = true
		ms.mu.Unlock()
	}) {
		return
	}
	defer h.quiesce.end()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	err := h.store.PutSetting(ctx, "mesh.records", kept)
	ms.mu.Lock()
	if err == nil {
		ms.saveAt = now
	} else {
		ms.dirty = true
	}
	ms.mu.Unlock()
	if err != nil {
		h.logf("mesh: save records: %v", err)
	}
}

func (h *Hub) resumeMeshPersist() {
	if h.store == nil {
		return
	}
	ms := &h.mesh
	ms.mu.Lock()
	deferred := ms.saveDeferred
	ms.saveDeferred = false
	ms.mu.Unlock()
	if !deferred {
		return
	}
	h.nodeWorkers.Add(1)
	go func() {
		defer h.nodeWorkers.Done()
		h.meshPersist(true)
	}()
}

// meshHub is the app's projection of a group member, including offline pairings.
type meshHub struct {
	HubID     string   `json:"hub_id"`
	Name      string   `json:"name"`
	Online    bool     `json:"online"`
	Self      bool     `json:"self,omitempty"`
	Center    bool     `json:"center"`
	Endpoints []string `json:"endpoints"`
	TLSPort   int      `json:"tls_port,omitempty"`
	FP        string   `json:"fp,omitempty"`
	FPNext    string   `json:"fp_next,omitempty"`
}

func (h *Hub) meshEndpoints(includePlain bool) []string {
	var urls []string
	for _, e := range h.endpointList() {
		if includePlain || e.Scheme == "https" {
			urls = append(urls, e.URL)
		}
	}
	return urls
}

func (h *Hub) meshHubs() []meshHub {
	self := h.hubID()
	center := h.centerID()
	port, fp, fpNext := h.tlsPins()
	me := meshHub{HubID: self, Name: h.hubName(), Online: true, Self: true, Center: center == self,
		TLSPort: port, FP: fp, FPNext: fpNext}
	me.Endpoints = nonNilSlice(h.meshEndpoints(port == 0))
	out := []meshHub{me}
	v := h.meshView()
	if v == nil {
		return out
	}
	ms := &h.mesh
	ms.mu.Lock()
	peers := ms.peers
	rest := make([]meshHub, 0, len(peers))
	for id, vh := range v.hubs {
		p, paired := peers[id]
		if id == self || !vh.reachable && !paired && id != center {
			continue
		}
		fp, fpNext := federation.ResolvedMemberPins(p, paired, vh.rec.FP, vh.rec.FPNext)
		mh := meshHub{HubID: id, Name: vh.rec.Name, Online: vh.reachable, Center: id == center,
			Endpoints: append([]string{}, vh.rec.Endpoints...), TLSPort: vh.rec.TLSPort, FP: fp, FPNext: fpNext}
		if paired {
			mh.Name = cmp.Or(mh.Name, p.Name)
			if len(mh.Endpoints) == 0 {
				mh.Endpoints = httpsOnly(p.Endpoints)
			}
		}
		rest = append(rest, mh)
	}
	for id, p := range peers {
		if v.hubs[id] == nil {
			fp, fpNext := federation.ResolvedMemberPins(p, true, "", "")
			rest = append(rest, meshHub{HubID: id, Name: p.Name, Center: id == center, Endpoints: httpsOnly(p.Endpoints), FP: fp, FPNext: fpNext})
		}
	}
	ms.mu.Unlock()
	sort.Slice(rest, func(i, j int) bool {
		if rest[i].Center != rest[j].Center {
			return rest[i].Center
		}
		return cmp.Or(cmp.Compare(rest[i].Name, rest[j].Name), cmp.Compare(rest[i].HubID, rest[j].HubID)) < 0
	})
	return append(out, rest...)
}

// meshWait returns a channel closed at the next change of the picture.
func (h *Hub) meshWait() <-chan struct{} {
	ms := &h.mesh
	ms.mu.Lock()
	defer ms.mu.Unlock()
	if ms.changed == nil {
		ms.changed = make(chan struct{})
	}
	return ms.changed
}

// hubLabel is a hub for the log: its name and the start of its id.
func (h *Hub) hubLabel(id string) string {
	if n := h.hubNameOf(id); n != "" {
		return "\"" + n + "\" (" + shortID(id) + ")"
	}
	return shortID(id)
}

// hubNameOf is what a hub of the group is called ("" when unknown).
func (h *Hub) hubNameOf(id string) string {
	if id == h.hubID() {
		return h.hubName()
	}
	if v := h.meshView(); v != nil {
		if vh := v.hubs[id]; vh != nil && vh.rec != nil && vh.rec.Name != "" {
			return vh.rec.Name
		}
	}
	ms := &h.mesh
	ms.mu.Lock()
	defer ms.mu.Unlock()
	if p, ok := ms.peers[id]; ok {
		return p.Name
	}
	if r := ms.records[id]; r != nil {
		return r.Name
	}
	return ""
}

func (ms *meshState) confirmedPairing(id, credential string) bool {
	// Inline the generation check against the root field directly; the
	// federation pointer-view uses the same map under the same lock.
	current, found := ms.committedPeers[id]
	return ms.committedPeers == nil || found && current == credential
}
