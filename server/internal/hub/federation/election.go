package federation

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// meshGroupNewer reports whether g is a newer election than old. A higher term
// wins; ties break by the smaller center ID.
func meshGroupNewer(g, old meshGroup) bool {
	return g.Center != "" && (g.Term > old.Term || g.Term == old.Term && (old.Center == "" || g.Center < old.Center))
}

// loadGroup reads the group's center from the database (a hub that never had one is its own, term 0).
func (h *peer) loadGroup(ctx context.Context) {
	h.groupMu.Lock()
	defer h.groupMu.Unlock()
	self := h.hubID()
	g := meshGroup{Center: self}
	if cs := h.centerStore(); cs != nil {
		center, term, ok, err := cs.MeshGroup(ctx, self)
		if err != nil {
			h.mu.Lock()
			h.groupUnread = true
			h.mu.Unlock()
			h.logf("mesh: load the group's center: %v", err)
			return
		}
		if ok && center != "" {
			g = meshGroup{Center: center, Term: term}
		}
	}
	h.mu.Lock()
	recovered := h.groupUnread
	h.group = g
	h.groupUnread = false
	h.mu.Unlock()
	if recovered {
		h.OnGroupChanged("", g.Center)
	} else if g.Center != self {
		h.logf("mesh: a member of the group whose center is %s (term %d)", shortID(g.Center), g.Term)
	}
}

func (h *peer) groupState() meshGroup {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.running && h.groupUnread {
		return meshGroup{}
	}
	g := h.group
	if !h.running || g.Center == "" {
		g.Center = h.hubID()
	}
	return g
}

func (h *peer) centerID() string { return h.groupState().Center }

func (h *peer) isCenter() bool { return h.centerID() == h.hubID() }

func (h *peer) isMember() bool { return !h.isCenter() }

// Adopt a newer remote election and remember a failed durable write for the next refresh.
func (h *peer) adoptGroup(center string, term int64, why string) bool {
	return h.adoptPeerGroup(nil, meshGroup{Center: center, Term: term}, why)
}

func (h *peer) adoptPeerGroup(from *peerLink, proposal meshGroup, why string) bool {
	return h.adoptPeerGroupInstance(from, proposal, "", why)
}

func (h *peer) adoptPeerGroupInstance(from *peerLink, proposal meshGroup, proposalInstance, why string) bool {
	if from != nil && !h.activePeer(from) {
		return false
	}
	peerID := ""
	if from != nil {
		peerID = from.HubID
	}
	if fence := EvaluateDRFence(h.hubID(), h.drInstance(), h.groupState(), h.drSelfFenced(), peerID, proposal.Center, proposal.Term, proposalInstance); fence.Action() == DRFenceSelfFence {
		h.enterDRSelfFence(context.Background(), fence.LocalTerm(), fence.ObservedTerm(), fence.ObservedFrom(), fence.Reason())
		return false
	}
	if h.drSelfFenced() {
		return false
	}
	h.groupMu.Lock()
	defer h.groupMu.Unlock()
	if from != nil && !h.activePeer(from) {
		return false
	}
	_, changed, err := h.changeGroupLocked(proposal.Center, proposal.Term, false, why)
	if err != nil {
		h.prunePendingGroupLocked()
		if meshGroupNewer(proposal, h.pendingGroup) {
			h.pendingGroup = proposal
			h.pendingPeer, h.pendingCredential = "", ""
			if from != nil {
				h.pendingPeer, h.pendingCredential = from.HubID, from.Credential
			}
		}
		h.logf("mesh: adopt group: %v", err)
	}
	return changed
}

// centerInstance is the instance of g's center as this hub names it to others beside g's term: the one on the center's
// record held here, or known when there is none. A DR promotion keeps the hub ID, gives the hub another instance and
// raises the term by DRPromoteEpochBump, so a record that far behind the term is of the hub that was replaced, and
// naming its instance would make the promoted one fence itself. None is named then, as by a hub that knows none, until
// the promoted hub's own record comes. An election raises the term by one and the promoted hub may start from a backup
// that misses a few, so half the bump tells the two apart.
func (h *peer) centerInstance(g meshGroup, known string) string {
	if g.Center == h.hubID() {
		return known
	}
	held := h.recordOf(g.Center)
	if held == nil || held.Instance == "" {
		return known
	}
	if g.Term-held.Term > db.DRPromoteEpochBump/2 {
		return ""
	}
	return held.Instance
}

// prunePendingGroupLocked drops a queued remote election whose sender was unpaired or re-paired.
// Caller holds h.groupMu.
func (h *peer) prunePendingGroupLocked() {
	if h.pendingGroup.Center == "" || h.pendingPeer == "" {
		return
	}
	p, ok := h.pairedWith(h.pendingPeer)
	if !ok || p.CredentialID != h.pendingCredential {
		h.pendingGroup = meshGroup{}
		h.pendingPeer, h.pendingCredential = "", ""
	}
}

// setGroup selects a term greater than every term this hub has seen.
func (h *peer) setGroup(center string, atLeast int64, why string) (meshGroup, error) {
	h.groupMu.Lock()
	defer h.groupMu.Unlock()
	g, _, err := h.changeGroupLocked(center, atLeast, true, why)
	return g, err
}

func (h *peer) selectPairedGroupLocked(center string, term int64, why string) (meshGroup, error) {
	cur := h.groupState()
	g, _, err := h.changeGroupLocked(center, term, true, why)
	if err != nil {
		h.pendingLocal = meshGroup{Center: center, Term: term}
		if g.Center == center && g.Term > cur.Term {
			// The last peer is already gone. Serve locally while persistence retries.
			h.pendingLocal = g
			h.installGroup(cur, g, why)
		}
		h.logf("mesh: set group: %v", err)
	}
	return g, err
}

func (h *peer) proposeGroupLocked(cur, g meshGroup, promote bool) (meshGroup, error) {
	if h.drSelfFenced() {
		return cur, ErrDRSelfFenced
	}
	if cur.Center == "" {
		return cur, errors.New("mesh: group has not been loaded")
	}
	if g.Center == "" || !promote && !meshGroupNewer(g, cur) {
		return cur, nil
	}
	if promote {
		h.prunePendingGroupLocked()
		h.mu.Lock()
		g.Term = max(g.Term, cur.Term, h.pendingGroup.Term)
		for _, r := range h.records {
			g.Term = max(g.Term, r.Term)
		}
		h.mu.Unlock()
		if g.Term == math.MaxInt64 {
			return cur, errors.New("mesh: group term exhausted")
		}
		g.Term++
	}
	return g, nil
}

func (h *peer) changeGroupLocked(center string, term int64, promote bool, why string) (meshGroup, bool, error) {
	cur := h.groupState()
	g, err := h.proposeGroupLocked(cur, meshGroup{Center: center, Term: term}, promote)
	if err != nil || g == cur {
		return cur, false, err
	}
	durable, err := h.persistElection(g, promote)
	if err != nil {
		return g, false, err
	}
	h.pendingLocal = meshGroup{}
	if h.pendingGroup.Center != "" && !meshGroupNewer(h.pendingGroup, durable) {
		h.pendingGroup = meshGroup{}
		h.pendingPeer, h.pendingCredential = "", ""
	}
	h.installGroup(cur, durable, why)
	return durable, true, nil
}

func (h *peer) persistElection(g meshGroup, promote bool) (meshGroup, error) {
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

func (h *peer) installGroup(cur, next meshGroup, why string) {
	h.mu.Lock()
	h.group = next
	h.mu.Unlock()
	if cur != next {
		h.logf("mesh: the center is now %s, term %d (%s)", h.hubLabel(next.Center), next.Term, why)
		h.OnGroupChanged(cur.Center, next.Center)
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

func (h *peer) viewReachable(id string) bool {
	v := h.Host.View()
	return v != nil && v.Reachable(id)
}

// Promoting a new center while the current center is unreachable requires confirmation.
func (h *peer) setCenter(ctx context.Context, target string, confirm bool) (meshGroup, error) {
	h.groupMu.Lock()
	defer h.groupMu.Unlock()
	if h.drSelfFenced() {
		return h.groupState(), ErrDRSelfFenced
	}
	g := h.groupState()
	if g.Center == "" {
		return g, fmt.Errorf("%w: mesh: group has not been loaded", errMeshElection)
	}
	if target == "" {
		target = h.hubID()
	}
	if target == g.Center {
		return g, nil
	}
	if target != h.hubID() && !h.viewReachable(target) {
		return g, i18n.Err("hub-mesh_group.target_unreachable", i18n.Args{"id": shortID(target)})
	}
	if g.Center != h.hubID() && !h.viewReachable(g.Center) && !confirm {
		return g, errCenterOffline
	}
	next, _, err := h.changeGroupLocked(target, g.Term, true, "set as center in the admin page")
	if err != nil {
		return h.groupState(), fmt.Errorf("%w: %w", errMeshElection, err)
	}
	return next, nil
}

func (h *peer) leftGroup() {
	if h.drSelfFenced() {
		return
	}
	h.groupMu.Lock()
	defer h.groupMu.Unlock()
	h.mu.Lock()
	alone := len(h.peers) == 0
	h.mu.Unlock()
	if !alone {
		return
	}
	// The sender may have been unpaired or rotated its credential while other
	// peers remained; drop its queued election before it seeds the self-promotion.
	h.prunePendingGroupLocked()
	cur, remote := h.groupState(), h.pendingGroup
	term := max(remote.Term, h.pendingLocal.Term)
	h.pendingGroup = meshGroup{}
	h.pendingPeer, h.pendingCredential = "", ""
	if cur.Center != h.hubID() || meshGroupNewer(remote, cur) {
		_, _ = h.selectPairedGroupLocked(h.hubID(), term, "no other hub is paired")
	} else if h.pendingLocal.Center != h.hubID() {
		h.pendingLocal = meshGroup{}
	}
}

func (h *peer) retryGroup() {
	h.groupMu.Lock()
	defer h.groupMu.Unlock()
	if h.drSelfFenced() {
		return
	}
	if local := h.pendingLocal; local.Center != "" {
		cur := h.groupState()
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
		h.pendingLocal = meshGroup{}
		h.installGroup(cur, durable, "retrying pairing election")
	}
	h.prunePendingGroupLocked()
	g := h.pendingGroup
	if g.Center == "" {
		return
	}
	if _, _, err := h.changeGroupLocked(g.Center, g.Term, false, "retrying a remote election"); err == nil {
		h.pendingGroup = meshGroup{}
		h.pendingPeer, h.pendingCredential = "", ""
	}
}
