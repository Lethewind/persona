package hub

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/hub/machineremove"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Removing a computer (docs/protocol/protocol.md "Removing a computer"): the admin page (DELETE /api/v1/admin/machines/{id})
// and a signed-in full device (DELETE /api/v1/machines/{id}) share one removal, internal/hub/machineremove: member hubs
// that have the computer remove it first, its credentials are revoked, then its entry goes (hub.json: after a restart).
const featureMachineRemove = "machine_remove"

// mayRemoveMachine: whether a computer may be removed by p's request (a signed-in full device, not a pairing stand-in,
// or the master token), matching confirm / reject / rename.
func mayRemoveMachine(p principal) bool { return mayTrust(p) }

// serveMachineRemove removes r's computer for actor via ("admin" | "device"), and answers what waits for a restart.
func (h *Hub) serveMachineRemove(w http.ResponseWriter, r *http.Request, actor, via string) {
	members, err := machineremove.Remove(r.Context(), removePort{h}, r.PathValue("id"), actor, via)
	if err != nil {
		writeAddMachineErr(w, err)
		return
	}
	out := map[string]any{"ok": true, "restart": h.pendingRestart(h.requestLang(r))}
	if len(members) > 0 {
		out["member_restart"] = members
	}
	writeJSON(w, out)
}

// machineRemoveRoutes: a signed-in full device removes or revokes a computer (the apps' machine details).
func (h *Hub) machineRemoveRoutes(api *http.ServeMux) {
	api.HandleFunc("DELETE /api/v1/machines/{id}", func(w http.ResponseWriter, r *http.Request) {
		p := principalOf(r.Context())
		if !mayRemoveMachine(p) {
			writeErrCode(w, http.StatusForbidden, "forbidden", i18n.Err("hub-machine_remove.forbidden"))
			return
		}
		h.serveMachineRemove(w, r, trustActor(p), "device")
	})
	api.HandleFunc("POST /api/v1/machines/{id}/revoke", func(w http.ResponseWriter, r *http.Request) {
		p := principalOf(r.Context())
		if !mayRemoveMachine(p) {
			writeErrCode(w, http.StatusForbidden, "forbidden", i18n.Err("hub-machine_remove.forbidden"))
			return
		}
		httpauth.ServeMachineRevoke(w, r, h.machineRevokeDeps(), trustActor(p), "device")
	})
}

func (h *Hub) machineRevokeDeps() httpauth.MachineRevokeDeps {
	return httpauth.MachineRevokeDeps{
		Revoke: func(ctx context.Context, id wireids.MachineID, reason, actor, via string) (machineremove.RevokeResult, error) {
			return machineremove.RevokeMachine(ctx, revokePort{h}, id, "", reason, actor, via)
		},
		Unrevoke: func(ctx context.Context, id wireids.MachineID, actor, via string) (machineremove.UnrevokeResult, error) {
			return machineremove.UnrevokeMachine(ctx, revokePort{h}, id, actor, via)
		},
		List: func(ctx context.Context) ([]machineremove.RevocationRecord, error) {
			if rs := h.revokeStore(); rs != nil {
				list, err := rs.ListMachineRevocations(ctx)
				return dbRevocationsToBook(list), err
			}
			return h.trust.revocations.List(), nil
		},
	}
}

type revokePort struct{ *Hub }

func (p revokePort) Book() *machineremove.RevokeBook                    { return &p.trust.revocations }
func (p revokePort) ResolveUID(id wireids.MachineID) devicewire.NodeUID { return p.machineUIDOf(id) }
func (p revokePort) MachinesWithUID(u devicewire.NodeUID) []wireids.MachineID {
	return p.machinesWithUID(u)
}
func (p revokePort) RetireShare(ctx context.Context, id wireids.MachineID) error {
	return p.retireShareMachine(ctx, string(id))
}
func (p revokePort) RevokeCredential(id wireids.DeviceID)       { p.revoked(string(id)) }
func (p revokePort) CloseMachineLinks(id wireids.MachineID) int { return p.closeMachineLinks(id) }
func (p revokePort) NotifyManagersRevoke(ctx context.Context, id wireids.MachineID, u devicewire.NodeUID, reason string) {
	p.notifyManagersRevoke(ctx, id, u, reason)
}
func (p revokePort) PushDevicesConfig() { p.pushDevicesConfigForce() }
func (p revokePort) BroadcastChanged()  { p.broadcastMachines() }
func (p revokePort) Audit(ctx context.Context, id wireids.MachineID, action, actor string, d json.RawMessage) {
	p.machineAudit(ctx, string(id), action, actor, d)
}
func (p revokePort) Logf(f string, a ...any) { p.logf(f, a...) }
func (p revokePort) IsCenter() bool          { return p.isCenter() }
func (p revokePort) Primary(id wireids.HubID) bool {
	return !p.isCenter() && string(id) == p.centerID()
}
func (p revokePort) CallMesh(ctx context.Context, hubID wireids.HubID, method string, params, out any) error {
	return p.meshCall(ctx, string(hubID), method, params, out)
}
func (p revokePort) PersistRevoke(ctx context.Context, id wireids.MachineID, u devicewire.NodeUID, reason, actor string) (machineremove.RevocationRecord, []wireids.DeviceID, bool, bool, error) {
	if rs := p.revokeStore(); rs != nil {
		res, err := rs.RevokeMachine(ctx, id, u, reason, actor)
		if err != nil {
			return machineremove.RevocationRecord{}, nil, false, false, err
		}
		return machineremove.RevocationRecord{
			MachineID: res.Record.MachineID, MachineUID: res.Record.MachineUID,
			Reason: res.Record.Reason, RevokedBy: res.Record.RevokedBy, RevokedAt: res.Record.RevokedAt,
		}, res.RevokedTokenIDs, res.ConnectorRevoked, res.AlreadyRevoked, nil
	}
	var creds []wireids.DeviceID
	if cr, ok := p.store.(credentialRevoker); ok {
		raw, err := cr.RevokeMachineCredentials(ctx, string(id))
		if err != nil {
			return machineremove.RevocationRecord{}, nil, false, false, err
		}
		for _, c := range raw {
			creds = append(creds, wireids.DeviceID(c))
		}
	}
	connRev := false
	if cs := p.centerStore(); cs != nil {
		var delErr error
		connRev, delErr = cs.DeleteConnectorCredential(ctx, string(id))
		if delErr != nil {
			return machineremove.RevocationRecord{}, nil, false, false, delErr
		}
	}
	already := p.trust.revocations.IsRevoked(id, "")
	return machineremove.RevocationRecord{MachineID: id, MachineUID: u, Reason: reason, RevokedBy: actor, RevokedAt: time.Now().UTC()}, creds, connRev, already, nil
}
func (p revokePort) PersistUnrevoke(ctx context.Context, id wireids.MachineID) (bool, error) {
	if rs := p.revokeStore(); rs != nil {
		return rs.UnrevokeMachine(ctx, id)
	}
	return p.trust.revocations.IsRevoked(id, ""), nil
}
func (p revokePort) MemberTargets(id wireids.MachineID) []machineremove.MemberRevokeTarget {
	if !p.isCenter() {
		return nil
	}
	byHub := map[wireids.HubID]machineremove.MemberRevokeTarget{}
	self := p.hubID()
	v := p.meshView()
	if m := p.localMachine(string(id)); m != nil {
		for _, pi := range p.pathInfos(m) {
			if pi.Via == "hub" && pi.HubID != "" && pi.HubID != self {
				hid := wireids.HubID(pi.HubID)
				byHub[hid] = machineremove.MemberRevokeTarget{HubID: hid, MachineID: wireids.MachineID(pi.ID), Online: v != nil && v.reachable(pi.HubID)}
			}
		}
	}
	p.mesh.mu.Lock()
	for hid, rec := range p.mesh.records {
		if hid == self || rec == nil || rec.Center != self {
			continue
		}
		whid := wireids.HubID(hid)
		if _, ok := byHub[whid]; !ok {
			byHub[whid] = machineremove.MemberRevokeTarget{HubID: whid, Online: v != nil && v.reachable(hid)}
		}
	}
	for hid := range p.mesh.peers {
		if hid == self {
			continue
		}
		whid := wireids.HubID(hid)
		if _, ok := byHub[whid]; !ok {
			byHub[whid] = machineremove.MemberRevokeTarget{HubID: whid, Online: v != nil && v.reachable(hid)}
		}
	}
	p.mesh.mu.Unlock()
	out := make([]machineremove.MemberRevokeTarget, 0, len(byHub))
	for _, t := range byHub {
		out = append(out, t)
	}
	return out
}

// removePort is the hub as a removal sees it (machineremove.Port): its own parts of one, and the mesh.
type removePort struct{ *Hub }

func (p removePort) HoldLinkSwitch(ctx context.Context, id string) (func(), error) {
	return p.holdLinkSwitch(ctx, id)
}
func (p removePort) Pending(id string) bool { return p.machinePending(id) }
func (p removePort) Reject(ctx context.Context, id, actor string) error {
	return p.rejectMachine(ctx, id, actor, "remove")
}
func (p removePort) KeeperAway(err error) bool { return errors.Is(err, errKeeperAway) }
func (p removePort) NotPending(err error) bool { return errors.Is(err, errNotPending) }
func (p removePort) Revoke(ctx context.Context, id string) (int, error) {
	return p.revokeComputer(ctx, id)
}
func (p removePort) RemoveKept(ctx context.Context, id string) (bool, error) {
	return p.removeKeptMachine(ctx, id)
}
func (p removePort) KeeperRefusal(err error) (int, string)    { return keeperErr(err) }
func (p removePort) RemoveEntry(id string) (bool, error)      { return removeMachineEntry(p.cfg.dir, id) }
func (p removePort) ClearKept(ctx context.Context, id string) { p.clearKept(ctx, id) }
func (p removePort) Gone(id string)                           { p.machineGone(id) }
func (p removePort) Audit(ctx context.Context, id, actor string, detail json.RawMessage) {
	p.machineAudit(ctx, id, "remove", actor, detail)
}
func (p removePort) Logf(format string, args ...any) { p.logf(format, args...) }
func (p removePort) Lang() i18n.Lang                 { return p.userLang() }
func (p removePort) Refuse(status int, code string, err error) error {
	return refuseAdd(status, code, err)
}
func (p removePort) MemberPaths(id string) (string, []pathInfo) {
	if m := p.localMachine(id); p.isCenter() && m != nil && m.cfg.ID == id {
		return p.hubID(), p.pathInfos(m)
	}
	return "", nil
}
func (p removePort) Call(ctx context.Context, hubID, method string, params, out any) error {
	return p.meshCall(ctx, hubID, method, params, out)
}
func (p removePort) Unreachable() error          { return errHubUnreachable }
func (p removePort) HubName(hubID string) string { return cmp.Or(p.hubNameOf(hubID), shortID(hubID)) }
func (p removePort) Lists(hubID, machineID string) bool {
	rec := p.recordOf(hubID)
	return rec != nil && slices.ContainsFunc(rec.Machines, func(rm recMachine) bool { return rm.ID == machineID })
}
func (p removePort) Primary(hubID string) bool { return !p.isCenter() && hubID == p.centerID() }
