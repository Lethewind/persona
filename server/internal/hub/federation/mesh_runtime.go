package federation

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"sort"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/db"
)

const (
	meshPublishDelay = 150 * time.Millisecond // records changing together go out as one
	maxMeshRecords   = 512                    // hard bound on retained remote topology records
)

// StartState initializes the live federation runtime state before background
// topology workers begin.
func (h *peer) StartState(ctx context.Context) {
	h.mu.Lock()
	h.running = true
	h.ctx = ctx
	h.started = time.Now()
	h.epoch = time.Now().UnixNano()
	h.links = map[string]*peerLink{}
	h.records = map[string]*Record{}
	h.seenAt = map[string]time.Time{}
	h.peers = map[string]db.Peer{}
	h.dialers = map[string]*peerDialer{}
	h.committedPeers = make(map[string]string)
	h.peerReadRetry = map[string]struct{}{}
	h.seenPending = map[string]db.Peer{}
	h.dialErr = map[string]peerDialState{}
	h.proxied = map[*context.CancelFunc]struct{}{}
	h.changed = make(chan struct{})
	h.seenWake = make(chan struct{}, 1)
	h.mu.Unlock()
}

// Bootstrap loads persisted epoch, topology records, election group, and peers,
// starts the peer metadata worker, and triggers the initial routing rebuild.
func (h *peer) Bootstrap(ctx context.Context) {
	if rs := h.Host.RecordStore(); rs != nil {
		// The epoch orders this run's records after the last run's, whatever the clock did meanwhile.
		var last int64
		if _, err := rs.Setting(ctx, "mesh.epoch", &last); err != nil {
			h.logf("mesh: load epoch: %v", err)
		}
		h.mu.Lock()
		h.epoch = max(h.epoch, last+1)
		epoch := h.epoch
		h.mu.Unlock()
		if err := rs.PutSetting(ctx, "mesh.epoch", epoch); err != nil {
			h.logf("mesh: save epoch: %v", err)
		}
		var kept map[string]KeptRecord
		if _, err := rs.Setting(ctx, "mesh.records", &kept); err != nil {
			h.logf("mesh: load records: %v", err)
		}
		h.mu.Lock()
		now := time.Now()
		type loadedRecord struct {
			id   string
			rec  *Record
			seen time.Time
		}
		valid := make([]loadedRecord, 0, len(kept))
		for id, k := range kept {
			if k.Record != nil && k.Record.HubID == id && !k.Seen.IsZero() && now.Sub(k.Seen) < meshRecordKeep {
				seen := k.Seen
				if seen.After(now) {
					seen = now
					h.dirty = true
				}
				valid = append(valid, loadedRecord{id: id, rec: k.Record, seen: seen})
			} else {
				h.dirty = true
			}
		}
		if len(valid) > maxMeshRecords {
			slices.SortFunc(valid, func(a, b loadedRecord) int {
				if !a.seen.Equal(b.seen) {
					if a.seen.After(b.seen) {
						return -1
					}
					return 1
				}
				return cmp.Compare(a.id, b.id)
			})
			valid = valid[:maxMeshRecords]
			h.dirty = true
		}
		for _, item := range valid {
			meshPut(&h.records, item.id, item.rec)
			meshPut(&h.seenAt, item.id, item.seen)
		}
		h.mu.Unlock()
	}
	h.loadGroup(ctx)
	if h.peerStore() != nil {
		go h.peerSeenLoop(ctx)
		h.loadPeers(ctx)
	}
	h.meshRebuild()
}

// LoadPeers reads durable pairings from the peer store and reconciles live state.
func (h *peer) LoadPeers(ctx context.Context) { h.loadPeers(ctx) }

func (h *peer) loadPeers(ctx context.Context) {
	ps := h.peerStore()
	if ps == nil {
		return
	}
	list, err := ps.Peers(ctx)
	h.mu.Lock()
	recovery := h.peersUnread
	h.peersUnread = err != nil
	if err != nil {
		h.mu.Unlock()
		h.logf("mesh: load peers: %v", err)
		return
	}
	for _, p := range list {
		if _, published := h.peers[p.HubID]; published {
			continue
		}
		meshPut(&h.peers, p.HubID, p)
		if recovery {
			// A live pairing may have changed during this read. Confirm the
			// candidate on the worker before it can authenticate or dial.
			meshPut(&h.peerReadRetry, p.HubID, struct{}{})
			meshWake(h.seenWake)
		} else {
			if h.committedPeers != nil {
				h.committedPeers[p.HubID] = p.CredentialID
			}
			h.reconcilePeerRecordLocked(p)
		}
	}
	h.mu.Unlock()
	if len(list) == 0 {
		h.leftGroup()
	}
}

// StartAllPairedDialers starts dial loops for every currently paired hub.
func (h *peer) StartAllPairedDialers() {
	h.mu.Lock()
	peers := slices.AppendSeq(make([]db.Peer, 0, len(h.peers)), maps.Values(h.peers))
	h.mu.Unlock()
	for _, p := range peers {
		h.startPairedDialer(p)
	}
}

// RefreshTick retries unread startup state, pending elections, pending peer metadata,
// and triggers periodic record publication and snapshot persistence.
func (h *peer) RefreshTick(ctx context.Context) {
	h.mu.Lock()
	unread, peersUnread := h.groupUnread, h.peersUnread
	pending := len(h.seenPending) > 0 || len(h.peerReadRetry) > 0
	wake := h.seenWake
	h.mu.Unlock()
	if unread {
		h.loadGroup(ctx)
	}
	if peersUnread {
		h.loadPeers(ctx)
	}
	h.retryGroup()
	if pending && wake != nil {
		meshWake(wake)
	}
	h.meshPublish(false)
	h.meshPersist(false)
}

// RunPeerSeenLoop runs the coalesced worker that confirms peer pairings and flushes metadata.
func (h *peer) RunPeerSeenLoop(ctx context.Context) { h.peerSeenLoop(ctx) }

func (h *peer) peerSeenLoop(ctx context.Context) {
	h.mu.Lock()
	wake := h.seenWake
	h.mu.Unlock()
	if wake == nil {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-wake:
			h.mu.Lock()
			retries := make([]string, 0, len(h.peerReadRetry))
			for id := range h.peerReadRetry {
				retries = append(retries, id)
				delete(h.peerReadRetry, id)
			}
			h.mu.Unlock()
			for _, id := range retries {
				h.confirmPeer(ctx, id)
			}
			h.flushPeerSeen(ctx)
		}
	}
}

// MeshTouch schedules this hub's record to be built and, when it changed, sent.
func (h *peer) MeshTouch() { h.meshTouch() }

func (h *peer) meshTouch() {
	h.mu.Lock()
	if !h.running || h.publish {
		h.mu.Unlock()
		return
	}
	h.publish = true
	h.mu.Unlock()
	time.AfterFunc(meshPublishDelay, func() {
		h.mu.Lock()
		h.publish = false
		h.mu.Unlock()
		h.meshPublish(false)
	})
}

// MeshPublish builds this hub's record and floods it when it differs from the last one (or always, when forced).
func (h *peer) MeshPublish(force bool) { h.meshPublish(force) }

func (h *peer) meshPublish(force bool) {
	h.meshPublishRecord(force, h.BuildRecord)
}

// MeshPublishRecord builds a record via build, CAS-assigns a monotonic revision under mu,
// floods it to live links, and triggers a topology rebuild.
func (h *peer) MeshPublishRecord(force bool, build func() *Record) {
	h.meshPublishRecord(force, build)
}

func (h *peer) meshPublishRecord(force bool, build func() *Record) {
	if h.drSelfFenced() {
		return
	}
	h.mu.Lock()
	for h.running {
		base := h.rev
		h.mu.Unlock()

		rec := build()
		rec.CenterInstance = h.centerInstance(meshGroup{Center: rec.Center, Term: rec.Term}, rec.CenterInstance)
		body, _ := json.Marshal(rec)

		h.mu.Lock()
		if h.rev != base {
			// Retry with the current topology before assigning a revision.
			continue
		}
		if !h.running {
			break
		}
		// Even an unchanged snapshot supersedes an older build that is still in flight.
		h.rev++
		if !force && bytes.Equal(body, h.built) {
			break
		}
		h.built = body
		rec.Epoch, rec.Rev = h.epoch, h.rev
		meshPut(&h.records, rec.HubID, rec)
		meshPut(&h.seenAt, rec.HubID, time.Now())
		links := h.linkListLocked()
		h.mu.Unlock()
		for _, l := range links {
			l.sendRecord(rec)
		}
		h.meshRebuild()
		return
	}
	h.mu.Unlock()
}

// MeshRecord admits a remote topology record, floods newer records to every link except their sender,
// adopts newer group elections, and notifies root revocation sync.
func (h *peer) MeshRecord(from *Link, rec *Record) { h.meshRecord(from, rec) }

func (h *peer) meshRecord(from *peerLink, rec *Record) {
	if rec == nil || rec.HubID == "" {
		return
	}
	if from != nil && !h.activePeer(from) {
		return
	}
	peerID := rec.HubID
	if from != nil && from.HubID != "" {
		peerID = from.HubID
	}
	if fence := EvaluateDRRecordFence(h.hubID(), h.drInstance(), h.groupState(), h.drSelfFenced(), peerID, rec); fence.Action() == DRFenceSelfFence {
		h.enterDRSelfFence(context.Background(), fence.LocalTerm(), fence.ObservedTerm(), fence.ObservedFrom(), fence.Reason())
		if from != nil {
			from.close(websocket.StatusPolicyViolation, "dr self-fenced")
		}
		return
	}
	if rec.HubID == h.hubID() {
		return
	}
	h.mu.Lock()
	if from != nil && !h.activePeerLocked(from) {
		h.mu.Unlock()
		return
	}
	fromID := ""
	if from != nil {
		fromID = from.HubID
	}
	cur := h.records[rec.HubID]
	if !rec.Newer(cur) {
		pinChanged := h.applyDirectDuplicatePeerPinsLocked(fromID, cur, rec)
		h.mu.Unlock()
		if cur != nil && rec.Epoch == cur.Epoch && rec.Rev == cur.Rev {
			h.maybeSyncCenterRevocations(from, rec)
		}
		if pinChanged {
			h.meshRebuild()
		}
		return
	}
	now := time.Now()
	if cur == nil && !h.admitRecordSlotLocked(rec.HubID, now) {
		h.mu.Unlock()
		return
	}
	meshPut(&h.records, rec.HubID, rec)
	meshPut(&h.seenAt, rec.HubID, now)
	h.dirty = true
	var others []*peerLink
	for _, l := range h.links {
		if l != from {
			others = append(others, l)
		}
	}
	h.applyPeerRecordUpdateLocked(fromID, cur, rec)
	h.mu.Unlock()
	h.rememberDRCenterInstance(rec.HubID, rec.Instance)
	h.rememberDRCenterInstance(rec.Center, rec.CenterInstance)
	for _, l := range others {
		l.sendRecord(rec)
	}
	propInst := rec.CenterInstance
	if rec.Center == rec.HubID && rec.Instance != "" {
		propInst = rec.Instance
	}
	h.adoptPeerGroupInstance(from, meshGroup{Center: rec.Center, Term: rec.Term}, propInst, "the record of "+shortID(rec.HubID))
	h.maybeSyncCenterRevocations(from, rec)
	h.meshRebuild()
}

// admitRecordSlotLocked enforces maxMeshRecords on new remote topology records.
// Expired non-paired records are pruned first; directly paired peers and the
// current center evict the oldest unpaired record if needed. Caller holds h.mu.
func (h *peer) admitRecordSlotLocked(hubID string, now time.Time) bool {
	if len(h.records) < maxMeshRecords {
		return true
	}
	self := h.hubID()
	for id := range h.records {
		if id == self || id == h.group.Center {
			continue
		}
		if _, paired := h.peers[id]; paired {
			continue
		}
		if seen := h.seenAt[id]; seen.IsZero() || now.Sub(seen) >= meshRecordKeep {
			h.forgetRecordLocked(id)
		}
	}
	if len(h.records) < maxMeshRecords {
		return true
	}
	_, paired := h.peers[hubID]
	if !paired && hubID != h.group.Center && hubID != self {
		return false
	}
	victim := ""
	var oldest time.Time
	for id := range h.records {
		if id == self || id == h.group.Center {
			continue
		}
		if _, isPaired := h.peers[id]; isPaired {
			continue
		}
		seen := h.seenAt[id]
		if victim == "" || seen.Before(oldest) || (seen.Equal(oldest) && id < victim) {
			victim, oldest = id, seen
		}
	}
	if victim != "" {
		h.forgetRecordLocked(victim)
	}
	return true
}

// RebuildTopology runs one atomic view-rebuild critical section under mu: expires stale records,
// constructs the local hub record with live neighbors, computes the TopologyView, updates seenAt
// and prunes expired unreachable hubs, publishes the new view, and closes+replaces the wait channel.
func (h *peer) RebuildTopology(old *TopologyView, publish func(*TopologyView)) bool {
	h.mu.Lock()
	if !h.running {
		h.mu.Unlock()
		return false
	}
	self := h.hubID()
	own := Record{HubID: self}
	if rec := h.records[self]; rec != nil {
		own = *rec
	} else {
		own.Name = h.hubName()
	}
	now := time.Now()
	for id, seen := range h.seenAt {
		if id == self {
			continue
		}
		if h.records[id] == nil {
			delete(h.seenAt, id)
		} else if now.Sub(seen) >= meshRecordKeep && !old.Reachable(id) {
			// A new live neighbor must not resurrect its long-expired topology.
			h.forgetRecordLocked(id)
		}
	}
	// Only the published record needs a stable neighbor order. Routes resolve ties by ID.
	own.Neighbors = make([]Neighbor, 0, len(h.links))
	for _, l := range h.links {
		own.Neighbors = append(own.Neighbors, Neighbor{HubID: l.HubID, RTTMS: l.rttMS()})
	}
	v := ComputeView(&own, h.records)
	for id, vh := range v.hubs {
		if vh.Reachable {
			meshPut(&h.seenAt, id, now)
		} else if now.Sub(h.seenAt[id]) >= meshRecordKeep {
			delete(v.hubs, id)
			h.forgetRecordLocked(id)
		}
	}
	if publish != nil {
		publish(v)
	}
	if h.changed != nil {
		close(h.changed)
	}
	h.changed = make(chan struct{})
	h.mu.Unlock()
	return true
}

// MeshPersist persists fresh remote records at most once a minute unless forced.
func (h *peer) MeshPersist(force bool) { h.meshPersist(force) }

func (h *peer) meshPersist(force bool) {
	h.snapshotMu.Lock()
	defer h.snapshotMu.Unlock()
	rs := h.Host.RecordStore()
	h.mu.Lock()
	now := time.Now()
	self := h.hubID()
	for id, seen := range h.seenAt {
		if id != self && now.Sub(seen) >= meshRecordKeep {
			h.mu.Unlock()
			h.meshRebuild() // also ages an idle mesh that has no new records
			h.mu.Lock()
			break
		}
	}
	if rs == nil || !force && (!h.dirty || now.Sub(h.saveAt) < time.Minute) {
		h.mu.Unlock()
		return
	}
	v := h.Host.View()
	kept := make(map[string]KeptRecord, len(h.records))
	for id, r := range h.records {
		if id != self && (now.Sub(h.seenAt[id]) < meshRecordKeep || (v != nil && v.Reachable(id))) {
			kept[id] = KeptRecord{Record: r, Seen: h.seenAt[id]}
		}
	}
	h.dirty = false
	h.mu.Unlock()
	end, ok := h.Host.BeginMeshPersist(func() {
		h.mu.Lock()
		h.dirty = true
		h.saveDeferred = true
		h.mu.Unlock()
	})
	if !ok {
		return
	}
	defer end()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	err := rs.PutSetting(ctx, "mesh.records", kept)
	h.mu.Lock()
	if err == nil {
		h.saveAt = now
	} else {
		h.dirty = true
	}
	h.mu.Unlock()
	if err != nil {
		h.logf("mesh: save records: %v", err)
	}
}

// TakeDeferredPersist reports whether a snapshot save was deferred by quiesce pause
// and clears the flag atomically.
func (h *peer) TakeDeferredPersist() bool {
	h.mu.Lock()
	deferred := h.saveDeferred
	h.saveDeferred = false
	h.mu.Unlock()
	return deferred
}

// Wait returns a channel closed at the next change of the routing picture.
func (h *peer) Wait() <-chan struct{} {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.changed == nil {
		h.changed = make(chan struct{})
	}
	return h.changed
}

// TrackProxied registers a member-forwarded request/tunnel cancel function until
// the returned untrack callback runs or DropProxied cancels all active ones.
func (h *peer) TrackProxied(cancel *context.CancelFunc) func() {
	h.mu.Lock()
	meshPut(&h.proxied, cancel, struct{}{})
	h.mu.Unlock()
	return func() {
		h.mu.Lock()
		delete(h.proxied, cancel)
		h.mu.Unlock()
	}
}

// DropProxied cancels every request or tunnel this member is currently passing on.
func (h *peer) DropProxied() {
	h.mu.Lock()
	proxied := h.proxied
	h.proxied = nil
	h.mu.Unlock()
	for cancel := range proxied {
		(*cancel)()
	}
}

// IsInstalledLink reports whether l is the active installed link for hubID.
func (h *peer) IsInstalledLink(hubID string, l *Link) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.links[hubID] == l
}

// Running reports whether the mesh runtime is active.
func (h *peer) Running() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.running
}

// HandoverTarget returns the committed group, mesh lifecycle context, and running state.
func (h *peer) HandoverTarget() (Group, context.Context, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.group, h.ctx, h.running
}

// RecordHeader returns the sorted live neighbors and (when group has been loaded)
// the committed center and term for building this hub's local topology record.
func (h *peer) RecordHeader() (neighbors []Neighbor, center string, term int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	links := h.linkListLocked()
	if len(links) > 0 {
		neighbors = make([]Neighbor, 0, len(links))
		for _, l := range links {
			neighbors = append(neighbors, Neighbor{HubID: l.HubID, RTTMS: l.rttMS()})
		}
	}
	if !h.groupUnread {
		center, term = h.group.Center, h.group.Term
	}
	return neighbors, center, term
}

// SettleStatus returns whether the mesh is running and the settle deadline when
// paired peers exist but no peer link is up yet.
func (h *peer) SettleStatus(window time.Duration) (running bool, settle time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.running && len(h.peers) > 0 && len(h.links) == 0 {
		settle = h.started.Add(window)
	}
	return h.running, settle
}

// MemberRecords returns the sorted records of other hubs that take this hub for
// their center and have been seen within meshRecordKeep.
func (h *peer) MemberRecords() []*Record {
	self := h.hubID()
	v := h.Host.View()
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.running {
		return nil
	}
	var out []*Record
	for id, r := range h.records {
		if id == self || r == nil || r.Center != self || time.Since(h.seenAt[id]) > meshRecordKeep {
			continue
		}
		if _, paired := h.peers[id]; !paired && (v == nil || !v.Reachable(id)) {
			continue // left the group (no longer paired with anyone here)
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].HubID < out[j].HubID })
	return out
}

// RecordsForCenter returns non-nil records of hubs whose Center equals center (excluding center itself).
func (h *peer) RecordsForCenter(center string) []*Record {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []*Record
	for id, rec := range h.records {
		if id == center || rec == nil || rec.Center != center {
			continue
		}
		out = append(out, rec)
	}
	slices.SortFunc(out, func(a, b *Record) int { return cmp.Compare(a.HubID, b.HubID) })
	return out
}

// MemberAndPeerHubIDs returns the deduplicated hub IDs of other hubs that either
// report self as center or are directly paired with self.
func (h *peer) MemberAndPeerHubIDs(self string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	seen := make(map[string]struct{}, len(h.records)+len(h.peers))
	for hid, rec := range h.records {
		if hid == self || rec == nil || rec.Center != self {
			continue
		}
		seen[hid] = struct{}{}
	}
	for hid := range h.peers {
		if hid == self {
			continue
		}
		seen[hid] = struct{}{}
	}
	out := make([]string, 0, len(seen))
	for hid := range seen {
		out = append(out, hid)
	}
	slices.Sort(out)
	return out
}

// PeersSnapshot returns a shallow clone of the paired peers map.
func (h *peer) PeersSnapshot() map[string]db.Peer {
	h.mu.Lock()
	defer h.mu.Unlock()
	return maps.Clone(h.peers)
}

// HasPairedPeers reports whether any peer hub is paired.
func (h *peer) HasPairedPeers() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.peers) > 0
}

// HasMeshMembers reports whether this hub is the center of a group with at
// least one paired peer or remote member reporting this hub as its center.
func (h *peer) HasMeshMembers() bool {
	if !h.isCenter() {
		return false
	}
	if h.HasPairedPeers() {
		return true
	}
	return h.Host.View().HasCenterMember(h.hubID())
}

// KnownHubName returns a known peer's or record's name for id ("" when unknown).
func (h *peer) KnownHubName(id string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if p, ok := h.peers[id]; ok {
		return p.Name
	}
	if r := h.records[id]; r != nil {
		return r.Name
	}
	return ""
}

// ConfirmedPairing reports whether credential matches the committed pairing generation for id.
func (h *peer) ConfirmedPairing(id, credential string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.confirmedPairingLocked(id, credential)
}

// --- Locked state configuration and inspection helpers (for white-box tests) ---

// SetPing sets custom peer heartbeat interval and timeout.
func (h *peer) SetPing(every, timeout time.Duration) {
	h.mu.Lock()
	h.ping = [2]time.Duration{every, timeout}
	h.mu.Unlock()
}

// SetRunningGroup sets the mesh running flag and committed group atomically.
func (h *peer) SetRunningGroup(running bool, g Group) {
	h.mu.Lock()
	h.running = running
	h.group = g
	h.mu.Unlock()
}

// SetRunning sets the mesh running flag.
func (h *peer) SetRunning(running bool) {
	h.mu.Lock()
	h.running = running
	h.mu.Unlock()
}

// SetGroupState sets the committed group without running election persistence.
func (h *peer) SetGroupState(g Group) {
	h.mu.Lock()
	h.group = g
	h.mu.Unlock()
}

// SetContext sets the mesh lifecycle context.
func (h *peer) SetContext(ctx context.Context) {
	h.mu.Lock()
	h.ctx = ctx
	h.mu.Unlock()
}

// SetStarted sets the mesh startup timestamp used for settle-window calculations.
func (h *peer) SetStarted(t time.Time) {
	h.mu.Lock()
	h.started = t
	h.mu.Unlock()
}

// SetEpoch sets the mesh publication epoch.
func (h *peer) SetEpoch(epoch int64) {
	h.mu.Lock()
	h.epoch = epoch
	h.mu.Unlock()
}

// SetLink installs or removes (when l == nil) a link entry for hubID.
func (h *peer) SetLink(hubID string, l *Link) {
	h.mu.Lock()
	if l == nil {
		delete(h.links, hubID)
	} else {
		meshPut(&h.links, hubID, l)
	}
	h.mu.Unlock()
}

// Link returns the installed link entry for hubID (nil when absent).
func (h *peer) Link(hubID string) *Link {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.links[hubID]
}

// SetPeer stores a paired peer row in memory.
func (h *peer) SetPeer(p db.Peer) {
	h.mu.Lock()
	meshPut(&h.peers, p.HubID, p)
	h.mu.Unlock()
}

// DeletePeer removes a paired peer row from memory.
func (h *peer) DeletePeer(hubID string) {
	h.mu.Lock()
	delete(h.peers, hubID)
	h.mu.Unlock()
}

// SetPeerAndLink atomically updates the paired peer row and installed link for hubID.
func (h *peer) SetPeerAndLink(p db.Peer, l *Link) {
	h.mu.Lock()
	meshPut(&h.peers, p.HubID, p)
	if l == nil {
		delete(h.links, p.HubID)
	} else {
		meshPut(&h.links, p.HubID, l)
	}
	h.mu.Unlock()
}

// SetRecord installs a topology record and optionally its seenAt timestamp (when !seenAt.IsZero()).
func (h *peer) SetRecord(id string, rec *Record, seenAt time.Time) {
	h.mu.Lock()
	if rec == nil {
		delete(h.records, id)
	} else {
		meshPut(&h.records, id, rec)
	}
	if !seenAt.IsZero() {
		meshPut(&h.seenAt, id, seenAt)
	}
	h.mu.Unlock()
}

// SetSeenAt sets the seenAt timestamp for id.
func (h *peer) SetSeenAt(id string, t time.Time) {
	h.mu.Lock()
	meshPut(&h.seenAt, id, t)
	h.mu.Unlock()
}

// SeenAt returns the recorded seenAt timestamp for id.
func (h *peer) SeenAt(id string) time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.seenAt[id]
}

// Dirty reports whether remote topology records have unpersisted changes.
func (h *peer) Dirty() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.dirty
}

// EnableSeenWake ensures the peer metadata worker wake channel is allocated.
func (h *peer) EnableSeenWake() {
	h.mu.Lock()
	if h.seenWake == nil {
		h.seenWake = make(chan struct{}, 1)
	}
	h.mu.Unlock()
}

// QueueSeenPending queues a peer metadata row for flushPeerSeen.
func (h *peer) QueueSeenPending(p db.Peer) {
	h.mu.Lock()
	meshPut(&h.seenPending, p.HubID, p)
	h.mu.Unlock()
}

// SetCommittedPeers replaces the committed peer credential map (preserving nil vs non-nil empty).
func (h *peer) SetCommittedPeers(m map[string]string) {
	h.mu.Lock()
	h.committedPeers = maps.Clone(m)
	h.mu.Unlock()
}

// Dialer returns the active dialer handle for hubID (nil when absent).
func (h *peer) Dialer(hubID string) *Dialer {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.dialers[hubID]
}

// DialerCount returns the number of active dialer handles.
func (h *peer) DialerCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.dialers)
}

// DialErrCount returns the number of recorded dial error states.
func (h *peer) DialErrCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.dialErr)
}

// ResetFixture initializes clean in-memory federation state for tests without database bootstrap.
func (h *peer) ResetFixture(running bool, g Group, peers map[string]db.Peer, records map[string]*Record, seenAt map[string]time.Time) {
	h.mu.Lock()
	h.running = running
	h.group = g
	h.links = map[string]*peerLink{}
	h.dialers = map[string]*peerDialer{}
	if peers != nil {
		h.peers = maps.Clone(peers)
	} else {
		h.peers = map[string]db.Peer{}
	}
	if records != nil {
		h.records = maps.Clone(records)
	} else {
		h.records = map[string]*Record{}
	}
	if seenAt != nil {
		h.seenAt = maps.Clone(seenAt)
	} else {
		h.seenAt = map[string]time.Time{}
	}
	if h.changed == nil {
		h.changed = make(chan struct{})
	}
	h.mu.Unlock()
}

// maybeSyncCenterRevocations judges whether a record relayed directly from the
// center carries revocations this member must apply.
func (h *peer) maybeSyncCenterRevocations(from *Link, rec *Record) {
	if from == nil || rec == nil || from.HubID != rec.HubID {
		return
	}
	if h.IsCenter() || rec.HubID != h.CenterID() || !rec.RevokedSync {
		return
	}
	h.Host.SyncCenterRevocations(rec)
}
