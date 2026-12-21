package federation

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/link"
)

// PeerPinSeenStore is the narrow optional persistence surface implemented by *db.DB for
// atomic CAS updates of a peer's observed metadata and verified SPKI pins.
type PeerPinSeenStore interface {
	UpdatePeerSeenWithPins(ctx context.Context, p db.Peer) (bool, error)
}

// ApplyDirectPeerRecordPins applies an incoming mesh record's (fp, fp_next) onto a paired peer ONLY when
// the record arrived directly over that peer's own authenticated TLS-pinned link (fromHubID == recHubID).
// Relayed gossip records (fromHubID != recHubID or empty) never mutate ms.Peers pins.
func ApplyDirectPeerRecordPins(fromHubID, recHubID string, p db.Peer, recFP, recFPNext string) (db.Peer, bool) {
	if fromHubID == "" || fromHubID != recHubID {
		return p, false
	}
	newFP, newFPNext, changed := link.ApplyPinAnnouncement(p.FP, p.FPNext, recFP, recFPNext)
	if !changed {
		return p, false
	}
	p.FP, p.FPNext = newFP, newFPNext
	return p, true
}

// ApplyDirectDuplicatePeerPins authenticates and applies a paired peer's SPKI pin update from a
// same-(Epoch,Rev) duplicate record ONLY when it arrived directly over that peer's TLS-pinned link
// (fromHubID == rec.HubID). Stale older records (different Epoch or Rev) and relayed records are ignored.
// Caller holds ms.Mu.
func (ms *Mesh) ApplyDirectDuplicatePeerPins(fromHubID string, cur, rec *Record) bool {
	if fromHubID == "" || rec == nil || fromHubID != rec.HubID || cur == nil || rec.Epoch != cur.Epoch || rec.Rev != cur.Rev {
		return false
	}
	p, paired := (*ms.Peers)[rec.HubID]
	if !paired {
		return false
	}
	updated, pinChanged := ApplyDirectPeerRecordPins(fromHubID, rec.HubID, p, rec.FP, rec.FPNext)
	if !pinChanged {
		return false
	}
	(*ms.Peers)[rec.HubID] = updated
	ms.queuePeerSeen(updated, rec.Name, rankEndpoints(slices.Concat(rec.Endpoints, rec.PlainEndpoints)))
	return true
}

// ApplyPeerRecordUpdate updates a paired peer's authenticated SPKI pins (only when fromHubID == rec.HubID)
// and queues metadata persistence after rec replaced cur under ms.Mu.
func (ms *Mesh) ApplyPeerRecordUpdate(fromHubID string, cur, rec *Record) {
	p, paired := (*ms.Peers)[rec.HubID]
	if !paired {
		return
	}
	updated, pinChanged := ApplyDirectPeerRecordPins(fromHubID, rec.HubID, p, rec.FP, rec.FPNext)
	if pinChanged {
		p = updated
		(*ms.Peers)[rec.HubID] = p
	}
	if pinChanged || cur == nil || cur.Name != rec.Name ||
		!slices.Equal(cur.Endpoints, rec.Endpoints) || !slices.Equal(cur.PlainEndpoints, rec.PlainEndpoints) {
		ms.queuePeerSeen(p, rec.Name, rankEndpoints(slices.Concat(rec.Endpoints, rec.PlainEndpoints)))
	}
}

// ResolvedMemberPins chooses the authoritative (fp, fp_next) for a mesh member advertised to clients.
// For directly paired peers with a pinned key (paired && p.FP != ""), authenticated ms.Peers pins always win
// over raw gossiped record fields. For unpaired multi-hop members, recFPNext is scrubbed with link.ValidPin.
func ResolvedMemberPins(p db.Peer, paired bool, recFP, recFPNext string) (fp, fpNext string) {
	if paired && strings.TrimSpace(p.FP) != "" {
		fp = strings.TrimSpace(p.FP)
		fpNext = strings.TrimSpace(p.FPNext)
	} else {
		fp = strings.TrimSpace(recFP)
		fpNext = strings.TrimSpace(recFPNext)
	}
	if fp == "" || fpNext == fp || !link.ValidPin(fpNext) {
		fpNext = ""
	}
	return fp, fpNext
}

// FlushPeerSeen persists coalesced peer metadata and verified SPKI pin updates from ms.SeenPending.
// If a newer pending update arrived while the DB write was in flight, the stale update never overwrites
// ms.Peers or ms.SeenPending (preventing a race from reverting a concurrent prepare/commit).
func FlushPeerSeen(ctx context.Context, ms *Mesh, ps PeerStore) {
	ms.Mu.Lock()
	pending := make(map[string]db.Peer, len(*ms.SeenPending))
	for id, update := range *ms.SeenPending {
		pending[id] = update
	}
	clear(*ms.SeenPending)
	ms.Mu.Unlock()
	if ps == nil {
		return
	}
	for id, update := range pending {
		ms.Mu.Lock()
		current, ok := (*ms.Peers)[id]
		ms.Mu.Unlock()
		if !ok || !samePairing(current, update) {
			continue
		}
		writeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		var err error
		changed := true
		if pinStore, ok := ps.(PeerPinSeenStore); ok {
			changed, err = pinStore.UpdatePeerSeenWithPins(writeCtx, update)
		} else {
			changed, err = flushPeerSeenFallback(writeCtx, ps, update)
		}
		cancel()
		if err == nil && !changed {
			continue
		}
		ms.Mu.Lock()
		if p, ok := (*ms.Peers)[id]; ok && samePairing(p, update) {
			if _, newer := (*ms.SeenPending)[id]; !newer {
				if err == nil {
					p.Name, p.Endpoints, p.FP, p.FPNext = update.Name, update.Endpoints, update.FP, update.FPNext
					(*ms.Peers)[id] = p
				} else {
					meshPut(&(*ms.SeenPending), id, update)
				}
			}
		}
		ms.Mu.Unlock()
	}
}

func flushPeerSeenFallback(ctx context.Context, ps PeerStore, update db.Peer) (bool, error) {
	rows, err := ps.Peers(ctx)
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		if row.HubID != update.HubID {
			continue
		}
		if !samePairing(row, update) {
			return false, nil
		}
		if row.FP != update.FP || row.FPNext != update.FPNext {
			return true, ps.SavePeer(ctx, update)
		}
		return true, ps.UpdatePeerSeen(ctx, update.HubID, update.Name, update.Endpoints)
	}
	return false, nil
}

// ReconcilePeerRecord reconciles a topology snapshot with persisted peer metadata under ms.Mu
// without mutating pins from gossiped snapshots.
func (ms *Mesh) ReconcilePeerRecord(p db.Peer) {
	ms.reconcilePeerRecord(p)
}

// reconcilePeerRecord mirrors root meshState.reconcilePeerRecord under the
// caller-held Mesh.Mu. It updates the coalesced seen-pending metadata without mutating pins from gossiped snapshots.
func (ms *Mesh) reconcilePeerRecord(p db.Peer) {
	if r := (*ms.Records)[p.HubID]; r != nil {
		eps := rankEndpoints(slices.Concat(r.Endpoints, r.PlainEndpoints))
		if p.Name != r.Name || !slices.Equal(p.Endpoints, eps) {
			ms.queuePeerSeen(p, r.Name, eps)
		}
	}
}

// queuePeerSeen coalesces peer metadata writes (caller holds Mu).
func (ms *Mesh) queuePeerSeen(p db.Peer, name string, endpoints []string) {
	p.Name, p.Endpoints = name, endpoints
	meshPut(&(*ms.SeenPending), p.HubID, p)
	meshWake((*ms.SeenWake))
}

// forgetRecord removes a topology record (caller holds Mu).
func (ms *Mesh) forgetRecord(id string) {
	delete((*ms.Records), id)
	delete((*ms.SeenAt), id)
	(*ms.Dirty) = true
}

// linkList returns the sorted live links (caller holds Mu).
func (ms *Mesh) linkList() []*Link {
	out := make([]*Link, 0, len((*ms.Links)))
	for _, l := range *ms.Links {
		out = append(out, l)
	}
	return out
}

// ConfirmedPairing is the exported generation check for root tests.
func (ms *Mesh) ConfirmedPairing(id, credential string) bool {
	return ms.confirmedPairing(id, credential)
}
