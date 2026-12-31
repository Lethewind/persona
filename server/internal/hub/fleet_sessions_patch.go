package hub

import (
	"encoding/json"
	"encoding/json/jsontext"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/sessioncache"
	"github.com/nwverse/persona/server/internal/wireids"
)

func (c *busConn) listEpoch() *byte {
	if c == nil {
		return nil
	}
	return c.fleetListEpoch.Load()
}

func (h *Hub) withOwnedFleetMachine(c *busConn, mid wireids.MachineID, fn func(*Machine, *byte)) {
	m := h.localMachine(string(mid))
	if m == nil {
		return
	}
	epoch := c.listEpoch()
	m.fleetListMu.Lock()
	defer m.fleetListMu.Unlock()
	if h.fleetListOwner(c, m, epoch) {
		fn(m, epoch)
	}
}

func (h *Hub) busFleetSessions(c *busConn, params json.RawMessage) {
	p, rows, err := sessioncache.DecodeFleetList(params)
	h.withOwnedFleetMachine(c, p.MachineID, func(m *Machine, epoch *byte) {
		if err != nil || !h.fleetPublisher(c, m, epoch)(p, rows, nil, 0) {
			h.lostFleetList(c, m, epoch, p.MachineID)
		}
	})
}

func (h *Hub) busFleetSessionsPatch(c *busConn, params json.RawMessage) {
	var patch assistantwire.FleetSessionsPatch
	err := json.Unmarshal(params, &patch)
	h.withOwnedFleetMachine(c, patch.MachineID, func(m *Machine, epoch *byte) {
		base := &m.fleetList
		if base.Asked(epoch) {
			return // wait for the whole list already requested
		}
		if err == nil && base.Retold(epoch, patch) {
			h.reported.told.Take(toldHost{h}, m.cfg.ID, c.managerID(), epoch, *patch.TodosTold)()
			return
		}
		if err != nil || !base.PublishPatch(epoch, patch, h.busMaxMessage(), h.fleetPublisher(c, m, epoch)) {
			h.lostFleetList(c, m, epoch, patch.MachineID)
		}
	})
}

func (h *Hub) lostFleetList(c *busConn, m *Machine, epoch *byte, mid wireids.MachineID) {
	if !h.fleetListOwner(c, m, epoch) {
		return
	}
	if m.fleetList.Asked(epoch) {
		m.fleetList.Unknown()
	} else {
		m.fleetList.Lost(epoch, c != nil && c.peer != nil &&
			c.peer.Notify(assistantwire.EventFleetSessionsResync, assistantwire.FleetSessionsResync{MachineID: mid}) == nil)
	}
	h.reported.told.Untell(toldHost{h}, m.cfg.ID)
}

func (h *Hub) busFleetArchived(c *busConn, params json.RawMessage) {
	p, ok := sessioncache.DecodeArchived(params)
	if !ok {
		return
	}
	h.withOwnedFleetMachine(c, p.MachineID, func(m *Machine, epoch *byte) {
		m.takeArchivedList(epoch, c.managerID(), p)
		m.forgetChats(h.listCache.ArchivedTold(m.cfg.ID, p.Sessions, p.Withheld))
	})
}

func (h *Hub) busFleetArchivedPatch(c *busConn, params json.RawMessage) {
	patch, err := sessioncache.DecodeArchivedPatch(params)
	h.withOwnedFleetMachine(c, patch.MachineID, func(m *Machine, epoch *byte) {
		if err == nil {
			if applied, asked := m.applyArchivedPatch(epoch, c.managerID(), patch); applied {
				m.forgetChats(h.listCache.ArchivedTold(m.cfg.ID, patch.Upsert, patch.Withheld))
				return
			} else if asked {
				return
			}
		}
		m.lostArchivedPatch(epoch, c != nil && c.peer != nil &&
			c.peer.Notify(assistantwire.EventFleetArchivedResync, assistantwire.FleetArchivedResync{MachineID: patch.MachineID}) == nil)
	})
}

func (h *Hub) fleetListOwner(c *busConn, m *Machine, epoch *byte) bool {
	// An event may have waited for the machine lock after busEvent checked the connection.
	return epoch == c.listEpoch() && (epoch == nil || h.busCurrent(c)) && h.ownsMachine(c, m.cfg.ID) == nil
}

func (h *Hub) fleetPublisher(c *busConn, m *Machine, epoch *byte) sessioncache.PublishList {
	return func(p assistantwire.FleetSessions, rows []jsontext.Value, order []wireids.SessionID, patches int) bool {
		raws, ok := sessioncache.DecodeRows(&m.lists, &p, rows, order)
		// A large revision can span a replacement handshake or an ownership change.
		if !ok || !h.fleetListOwner(c, m, epoch) {
			return false
		}
		m.fleetList.Take(epoch, p, raws, patches)
		m.archivedOnlyOf(c.managerID())
		taken := h.reported.told.Take(toldHost{h}, m.cfg.ID, c.managerID(), epoch, p.TodosTold)
		h.takeFleetSessionsFrom(m, p, raws)
		taken()
		return true
	}
}
