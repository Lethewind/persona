package hub

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/federation"
	"github.com/nwverse/persona/server/internal/i18n"
)

// meshGroup is the federation Group wire type alias: the pending/committed
// election value is shared by pointer between the root and federation cores.
type meshGroup = federation.Group

// meshGroupNewer reports whether g is a newer election than old. A higher term
// wins; ties break by the smaller center ID.
func meshGroupNewer(g, old meshGroup) bool {
	return g.Center != "" && (g.Term > old.Term || g.Term == old.Term && (old.Center == "" || g.Center < old.Center))
}

var errCenterOffline = i18n.Err("hub-mesh_group.center_offline")
var errMeshElection = federation.ErrMeshElection

// loadGroup reads the group's center from the database (a hub that never had one is its own, term 0).
func (h *Hub) loadGroup(ctx context.Context) {
	ms := &h.mesh
	ms.groupMu.Lock()
	defer ms.groupMu.Unlock()
	self := h.hubID()
	g := meshGroup{Center: self}
	if cs := h.centerStore(); cs != nil {
		center, term, ok, err := cs.MeshGroup(ctx, self)
		if err != nil {
			ms.mu.Lock()
			ms.groupUnread = true
			ms.mu.Unlock()
			h.logf("mesh: load the group's center: %v", err)
			return
		}
		if ok && center != "" {
			g = meshGroup{Center: center, Term: term}
		}
	}
	ms.mu.Lock()
	recovered := ms.groupUnread
	ms.group, ms.groupUnread = g, false
	ms.mu.Unlock()
	if recovered {
		h.groupChanged("", g.Center)
	} else if g.Center != self {
		h.logf("mesh: a member of the group whose center is %s (term %d)", shortID(g.Center), g.Term)
	}
}

func (h *Hub) group() meshGroup {
	ms := &h.mesh
	ms.mu.Lock()
	defer ms.mu.Unlock()
	if ms.running && ms.groupUnread {
		return meshGroup{}
	}
	g := ms.group
	if !ms.running || g.Center == "" {
		g.Center = h.hubID()
	}
	return g
}

func (h *Hub) centerID() string { return h.group().Center }

func (h *Hub) isCenter() bool { return h.centerID() == h.hubID() }

func (h *Hub) isMember() bool { return !h.isCenter() }

// Adopt a newer remote election and remember a failed durable write for the next refresh.
func (h *Hub) adoptGroup(center string, term int64, why string) bool {
	return h.adoptPeerGroup(nil, meshGroup{Center: center, Term: term}, why)
}

func (h *Hub) adoptPeerGroup(from *peerLink, proposal meshGroup, why string) bool {
	return h.adoptPeerGroupInstance(from, proposal, "", why)
}

func (h *Hub) adoptPeerGroupInstance(from *peerLink, proposal meshGroup, proposalInstance, why string) bool {
	peerID := ""
	if from != nil {
		peerID = from.HubID
	}
	if fence := federation.EvaluateDRFence(h.hubID(), h.drInstance(), h.group(), h.drSelfFenced(), peerID, proposal.Center, proposal.Term, proposalInstance); fence.Action() == federation.DRFenceSelfFence {
		h.enterDRSelfFence(context.Background(), fence.LocalTerm(), fence.ObservedTerm(), fence.ObservedFrom(), fence.Reason())
		return false
	}
	if h.drSelfFenced() {
		return false
	}
	ms := &h.mesh
	ms.groupMu.Lock()
	defer ms.groupMu.Unlock()
	if from != nil && !h.activePeer(from) {
		return false
	}
	_, changed, err := h.changeGroupLocked(proposal.Center, proposal.Term, false, why)
	if err != nil {
		if meshGroupNewer(proposal, ms.pendingGroup) {
			ms.pendingGroup = proposal
			ms.pendingPeer, ms.pendingCredential = "", ""
			if from != nil {
				ms.pendingPeer, ms.pendingCredential = from.HubID, from.Credential
			}
		}
		h.logf("mesh: adopt group: %v", err)
	}
	return changed
}

// setGroup selects a term greater than every term this hub has seen.
func (h *Hub) setGroup(center string, atLeast int64, why string) (meshGroup, error) {
	ms := &h.mesh
	ms.groupMu.Lock()
	defer ms.groupMu.Unlock()
	g, _, err := h.changeGroupLocked(center, atLeast, true, why)
	return g, err
}

func (h *Hub) selectPairedGroupLocked(center string, term int64, why string) (meshGroup, error) {
	cur := h.group()
	g, _, err := h.changeGroupLocked(center, term, true, why)
	if err != nil {
		h.mesh.pendingLocal = meshGroup{Center: center, Term: term}
		if g.Center == center && g.Term > cur.Term {
			// The last peer is already gone. Serve locally while persistence retries.
			h.mesh.pendingLocal = g
			h.installGroup(cur, g, why)
		}
		h.logf("mesh: set group: %v", err)
	}
	return g, err
}

func (h *Hub) proposeGroupLocked(cur, g meshGroup, promote bool) (meshGroup, error) {
	if h.drSelfFenced() {
		return cur, federation.ErrDRSelfFenced
	}
	ms := &h.mesh
	if cur.Center == "" {
		return cur, errors.New("mesh: group has not been loaded")
	}
	if g.Center == "" || !promote && !meshGroupNewer(g, cur) {
		return cur, nil
	}
	if promote {
		ms.mu.Lock()
		g.Term = max(g.Term, cur.Term, ms.pendingGroup.Term)
		for _, r := range ms.records {
			g.Term = max(g.Term, r.Term)
		}
		ms.mu.Unlock()
		if g.Term == math.MaxInt64 {
			return cur, errors.New("mesh: group term exhausted")
		}
		g.Term++
	}
	return g, nil
}

func (h *Hub) changeGroupLocked(center string, term int64, promote bool, why string) (meshGroup, bool, error) {
	ms := &h.mesh
	cur := h.group()
	g, err := h.proposeGroupLocked(cur, meshGroup{Center: center, Term: term}, promote)
	if err != nil || g == cur {
		return cur, false, err
	}
	durable, err := h.persistElection(g, promote)
	if err != nil {
		return g, false, err
	}
	ms.pendingLocal = meshGroup{}
	h.installGroup(cur, durable, why)
	return durable, true, nil
}

func (h *Hub) persistElection(g meshGroup, promote bool) (meshGroup, error) {
	cs := h.centerStore()
	if cs == nil {
		return g, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if pg, ok := cs.(*db.DB); ok {
		return persistGroup(ctx, pg.QueryRow, h.hubID(), g, promote)
	}
	return g, cs.SaveMeshGroup(ctx, h.hubID(), g.Center, g.Term)
}

func (h *Hub) installGroup(cur, next meshGroup, why string) {
	ms := &h.mesh
	ms.mu.Lock()
	ms.group = next
	ms.mu.Unlock()
	if cur != next {
		h.logf("mesh: the center is now %s, term %d (%s)", h.hubLabel(next.Center), next.Term, why)
		h.groupChanged(cur.Center, next.Center)
	}
}

// Concurrent writers of one identity merge by term, then by bytewise center ID.
func persistGroup(ctx context.Context, queryRow func(context.Context, string, ...any) pgx.Row, self string, proposed meshGroup, promote bool) (meshGroup, error) {
	for {
		var winner meshGroup
		err := queryRow(ctx, `INSERT INTO mesh_group (hub_id, center, term) VALUES ($1, $2, $3)
			ON CONFLICT (hub_id) DO UPDATE SET
				center = CASE WHEN EXCLUDED.term > mesh_group.term THEN EXCLUDED.center
					WHEN EXCLUDED.term < mesh_group.term THEN mesh_group.center
					ELSE LEAST(EXCLUDED.center COLLATE "C", mesh_group.center COLLATE "C") END,
				term = GREATEST(EXCLUDED.term, mesh_group.term), updated_at = now()
			RETURNING center, term`, self, proposed.Center, proposed.Term).Scan(&winner.Center, &winner.Term)
		if err != nil || !promote || winner == proposed {
			return winner, err
		}
		if winner.Term == math.MaxInt64 {
			return winner, errors.New("mesh: group term exhausted")
		}
		proposed.Term = winner.Term + 1
	}
}

// Switch local responsibilities and redirect clients to the new center.
func (h *Hub) groupChanged(oldCenter, newCenter string) {
	defer h.assistantUpdated() // a member's assistant stands by
	self := h.hubID()
	switch {
	case oldCenter == self && newCenter != self:
		h.logf("mesh: this hub is a member now: its apps go to the center, its computers too")
		h.dropAppConnections("this hub joined a group: the center serves the apps now")
		h.fleetRegroup()
	case oldCenter != self && newCenter == self:
		h.logf("mesh: this hub is the center now")
		h.dropAppConnections("this hub is the center now")
		h.fleetRegroup()
	case oldCenter != newCenter:
		h.dropAppConnections("the group has another center") // passing on to the old one: reconnect to the new one
	}
	h.mesh.mu.Lock()
	h.mesh.handedTo = meshGroup{}
	h.mesh.stopHandoverRetry()
	h.mesh.peerAuth = nil
	h.mesh.mu.Unlock()
	h.meshPublish(true)
	h.meshRebuild()
	h.sendLinkEndpoints()
}

// Reconnect both local and proxied clients after a center change.
func (h *Hub) dropAppConnections(why string) {
	h.dropProxiedApps()
	h.mu.Lock()
	gone := slices.Collect(maps.Keys(h.clients))
	h.mu.Unlock()
	for _, c := range gone {
		if c.conn != nil {
			go c.conn.Close(websocket.StatusServiceRestart, why)
		}
	}
}

// Promoting a new center while the current center is unreachable requires confirmation.
func (h *Hub) setCenter(ctx context.Context, target string, confirm bool) (meshGroup, error) {
	if h.drSelfFenced() {
		return h.group(), federation.ErrDRSelfFenced
	}
	g := h.group()
	if target == "" {
		target = h.hubID()
	}
	if target == g.Center {
		return g, nil
	}
	v := h.meshView()
	if target != h.hubID() && !v.reachable(target) {
		return g, i18n.Err("hub-mesh_group.target_unreachable", i18n.Args{"id": shortID(target)})
	}
	if g.Center != h.hubID() && !v.reachable(g.Center) && !confirm {
		return g, errCenterOffline
	}
	next, err := h.setGroup(target, g.Term, "set as center in the admin page")
	if err != nil {
		return h.group(), fmt.Errorf("%w: %w", errMeshElection, err)
	}
	return next, nil
}

func (h *Hub) leftGroup() {
	if h.drSelfFenced() {
		return
	}
	ms := &h.mesh
	ms.groupMu.Lock()
	defer ms.groupMu.Unlock()
	ms.mu.Lock()
	alone := len(ms.peers) == 0
	ms.mu.Unlock()
	if !alone {
		return
	}
	cur, remote := h.group(), ms.pendingGroup
	term := max(remote.Term, ms.pendingLocal.Term)
	ms.pendingGroup = meshGroup{}
	if cur.Center != h.hubID() || meshGroupNewer(remote, cur) {
		_, _ = h.selectPairedGroupLocked(h.hubID(), term, "no other hub is paired")
	} else if ms.pendingLocal.Center != h.hubID() {
		ms.pendingLocal = meshGroup{}
	}
}

func (h *Hub) retryGroup() {
	ms := &h.mesh
	ms.groupMu.Lock()
	defer ms.groupMu.Unlock()
	if h.drSelfFenced() {
		return
	}
	if local := ms.pendingLocal; local.Center != "" {
		cur := h.group()
		if cur.Center == "" {
			return
		}
		if cur != local {
			_, _ = h.selectPairedGroupLocked(local.Center, local.Term, "retrying pairing election")
			return
		}
		durable, err := h.persistElection(cur, cur.Center == h.hubID())
		if err != nil {
			return
		}
		ms.pendingLocal = meshGroup{}
		h.installGroup(cur, durable, "retrying pairing election")
	}
	g := ms.pendingGroup
	if g.Center == "" {
		return
	}
	if ms.pendingPeer != "" {
		p, ok := h.pairedWith(ms.pendingPeer)
		if !ok || p.CredentialID != ms.pendingCredential {
			ms.pendingGroup = meshGroup{}
			return
		}
	}
	if _, _, err := h.changeGroupLocked(g.Center, g.Term, false, "retrying a remote election"); err == nil {
		ms.pendingGroup = meshGroup{}
	}
}

// meshSettle: how long a hub that starts with peers waits for a link before driving its computers.
const meshSettle = 10 * time.Second

var credsHandoverRetryEvery = 30 * time.Second

func (ms *meshState) stopHandoverRetry() {
	if ms.handoverRetry != nil {
		ms.handoverRetry.Stop()
		ms.handoverRetry = nil
	}
}

// Hand a member's device credentials to each reachable center once per term.
func (h *Hub) handOverCredentials() {
	if h.drQuarantined() {
		return
	}
	cs := h.centerStore()
	if cs == nil {
		return
	}
	ms := &h.mesh
	ms.mu.Lock()
	g, parent := ms.group, ms.ctx
	if !ms.running || parent == nil || parent.Err() != nil || g.Center == "" ||
		g.Center == h.hubID() || !ms.view.Load().reachable(g.Center) || ms.handedTo == g {
		ms.mu.Unlock()
		return
	}
	ms.handedTo = g
	ms.stopHandoverRetry()
	ms.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(parent, 20*time.Second)
		defer cancel()
		list, err := cs.AppTokens(ctx)
		if err == nil && len(list) > 0 {
			var res struct {
				Added int `json:"added"`
			}
			err = h.meshCall(ctx, g.Center, "creds.import", map[string]any{"tokens": list}, &res)
			if err == nil {
				h.logf("mesh: handed %d device credentials to the center (%d new there)", len(list), res.Added)
			}
		}
		if err != nil {
			h.logf("mesh: hand the device credentials to the center: %v", err)
			ms.mu.Lock()
			if ms.handedTo == g {
				ms.handedTo = meshGroup{}
				if ms.running && parent.Err() == nil {
					ms.handoverRetry = time.AfterFunc(credsHandoverRetryEvery, h.handOverCredentials)
				}
			}
			ms.mu.Unlock()
		}
	}()
}
