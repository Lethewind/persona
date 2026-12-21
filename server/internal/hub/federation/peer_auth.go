package federation

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/machineremove"
)

// meshRelayReq carries a call hop by hop to its destination.
type meshRelayReq struct {
	To     string          `json:"to"`
	From   string          `json:"from"`
	TTL    int             `json:"ttl"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

// meshCall calls method on hub `to` of the group, through the links on the way.
func (h *peer) meshCall(ctx context.Context, to, method string, params any, out any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	self := h.hubID()
	if to == self {
		res, err := h.meshLocalCall(ctx, self, self, method, raw)
		if err != nil || out == nil {
			return err
		}
		b, err := json.Marshal(res)
		if err != nil {
			return err
		}
		return json.Unmarshal(b, out)
	}
	l := h.nextLink(to)
	if l == nil {
		return errHubUnreachable
	}
	return relayCall(ctx, l.RPC, meshRelayReq{To: to, From: self, TTL: meshTTL, Method: method, Params: raw}, out)
}

// Decode a relay reply only when the caller supplied a destination and the peer returned a body.
func relayCall(ctx context.Context, c buswire.Caller, req meshRelayReq, out any) error {
	res, err := buswire.Call(ctx, c, peerRelayMethod, req)
	if err != nil || out == nil || len(res) == 0 {
		return err
	}
	return json.Unmarshal(res, out)
}

// meshRelay answers a relayed call for this hub, or passes it on.
func (h *peer) meshRelay(ctx context.Context, from *peerLink, req meshRelayReq) (any, error) {
	timeout := 15 * time.Second
	if req.Method == meshMethodArtifactsBus {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout) // the caller gives up sooner; nothing here outlives it long
	defer cancel()
	if req.TTL < 1 || req.TTL > meshTTL {
		return nil, errors.New("mesh: invalid hop budget")
	}
	directFrom := ""
	if from != nil {
		directFrom = from.HubID
	}
	checkCaller := func() error {
		if req.From == "" || req.From == h.hubID() {
			return errors.New("mesh: invalid caller")
		}
		if req.TTL == meshTTL && (directFrom == "" || req.From != directFrom) {
			return errors.New("mesh: caller does not match authenticated peer link")
		}
		return nil
	}
	if req.To == h.hubID() {
		if err := checkCaller(); err != nil {
			return nil, err
		}
		return h.meshLocalCall(ctx, req.From, directFrom, req.Method, req.Params)
	}
	if req.TTL <= 1 {
		return nil, errors.New("mesh: too many hops")
	}
	l := h.nextLink(req.To)
	if l == nil || from != nil && l.HubID == from.HubID {
		return nil, errHubUnreachable
	}
	if err := checkCaller(); err != nil {
		return nil, err
	}
	req.TTL--
	return buswire.Call(ctx, l.RPC, peerRelayMethod, req)
}

// meshLocalCall is what another hub may ask this one. directFrom is the authenticated peer link hub ID
// that delivered the call directly (empty when unknown), preventing multi-hop req.From forgery on privileged calls.
func (h *peer) meshLocalCall(ctx context.Context, from, directFrom, method string, params json.RawMessage) (any, error) {
	switch method {
	case "pair.code", "creds.import":
		if !h.isCenter() {
			return nil, errors.New("this hub is not the center")
		}
		if method == "pair.code" {
			return h.newPairCode(ctx, "")
		}
		if r := h.recordOf(from); r == nil || r.Center != h.hubID() {
			return nil, errors.New("that hub is not a member of this hub's group")
		}
	case "creds.revoked":
	case machineremove.Method:
		return h.MachineRemove(ctx, from, params)
	case machineremove.RevokeMethod:
		if directFrom == "" || directFrom != from {
			return nil, errors.New("only a direct authenticated center link may revoke computers")
		}
		return h.MachineRevoke(ctx, directFrom, params)
	case machineremove.UnrevokeMethod:
		if directFrom == "" || directFrom != from {
			return nil, errors.New("only a direct authenticated center link may unrevoke computers")
		}
		return h.MachineUnrevoke(ctx, directFrom, params)
	case meshMethodArtifactsBus:
		return h.MeshHandleArtifactsBus(ctx, from, params)
	case meshMethodArtifactsCardRaise:
		return h.MeshHandleArtifactsCardRaise(ctx, from, params)
	case meshMethodArtifactsCardResolve:
		return h.MeshHandleArtifactsCardResolve(ctx, from, params)
	case meshMethodArtifactsDraftSettled:
		return h.MeshHandleArtifactsDraftSettled(ctx, from, params)
	case meshMethodArtifactsStateSettled:
		return h.MeshHandleArtifactsStateSettled(ctx, from, params)
	default:
		return nil, errors.New("unknown mesh call " + method)
	}
	var p struct {
		Tokens []db.ExportedToken `json:"tokens"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}
	cs := h.centerStore()
	if cs == nil {
		return nil, errors.New("no database")
	}
	keep := p.Tokens[:0]
	for _, t := range p.Tokens {
		if len(t.Hash) == 64 && (t.Role == roleFull || t.Role == roleAnswer) && t.ID != "" {
			if method == "creds.import" {
				t.MachineID = ""
			}
			keep = append(keep, t)
		}
	}
	if method == "creds.import" {
		n, err := cs.ImportDeviceTokens(ctx, keep)
		if err != nil {
			return nil, err
		}
		if n > 0 {
			h.logf("mesh: took over %d device credentials from %q", n, h.hubNameOf(from))
			// An earlier miss on the center must not hide a newly imported credential.
			hashes := make([]string, len(keep))
			for i, t := range keep {
				hashes[i] = t.Hash
			}
			h.forgetUnknownTokens(hashes)
		}
		return map[string]any{"added": n}, nil
	}
	ids, err := cs.ApplyRevokedTokens(ctx, keep)
	if err != nil {
		return nil, err
	}
	h.revokePeerAuth(keep)
	for _, id := range ids {
		h.revoked(id)
	}
	return map[string]any{"revoked": len(ids)}, nil
}

// Retry revocations even when topology stays unchanged.
var revocationResendEvery = 5 * time.Minute

// Send the complete idempotent revocation list to each reachable peer.
func (h *peer) sendRevocations(to []string) {
	cs := h.centerStore()
	if cs == nil || len(to) == 0 {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		list, err := cs.RevokedAppTokens(ctx)
		cancel()
		if err != nil {
			h.logf("mesh: the revoked credentials: %v", err)
			return
		}
		if len(list) == 0 {
			return
		}
		for _, id := range to {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			err := h.meshCall(ctx, id, "creds.revoked", map[string]any{"tokens": list}, nil)
			cancel()
			// A hub from before this cannot take it until it is updated.
			if err != nil && !errors.Is(err, errHubUnreachable) && !strings.Contains(err.Error(), "unknown mesh call") {
				h.logf("mesh: tell %s about the revoked credentials: %v", h.hubLabel(id), err)
			}
		}
	}()
}

// recordOf is the newest record of a hub (nil when none is held).
func (h *peer) recordOf(id string) *Record {
	ms := h.Mesh
	ms.Mu.Lock()
	defer ms.Mu.Unlock()
	return (*ms.Records)[id]
}

// The durable delete and revocation identify a single pairing generation.
func (h *peer) dropPeerGeneration(ctx context.Context, expected db.Peer) (bool, error) {
	if h.peerStore() == nil {
		return true, nil
	}
	var removed bool
	var err error
	if pg := h.StoreDB(); pg != nil {
		err = pg.QueryRow(ctx, `WITH removed AS (
			DELETE FROM peers WHERE hub_id = $1 AND credential_id = $2 AND token = $3 RETURNING credential_id
		), revoked AS (
			UPDATE device_tokens SET revoked_at = now() FROM removed
			WHERE id = removed.credential_id AND kind = 'peer' AND revoked_at IS NULL
		) SELECT EXISTS (SELECT 1 FROM removed)`, expected.HubID, expected.CredentialID, expected.Token).Scan(&removed)
	} else if s, ok := h.Store().(interface {
		DeletePeerIfCurrent(context.Context, db.Peer) (bool, error)
	}); ok {
		removed, err = s.DeletePeerIfCurrent(ctx, expected)
		if err == nil && !removed {
			_, exists, err := h.storedPeer(ctx, expected.HubID)
			if err != nil || exists {
				return false, err
			}
		}
		if err == nil && expected.CredentialID != "" {
			_, err = h.Store().RevokeDeviceToken(ctx, expected.CredentialID)
		}
	} else {
		return false, errors.New("peer store cannot conditionally remove a pairing")
	}
	if err == nil {
		h.forgetToken(expected.CredentialID)
	}
	return removed, err
}
