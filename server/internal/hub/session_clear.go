package hub

import (
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func (h *Hub) clearSession(w http.ResponseWriter, r *http.Request, m *Machine) {
	if principalOf(r.Context()).Role != roleFull {
		writeErr(w, http.StatusForbidden, i18n.Err("rpc-errors.clear_forbidden"))
		return
	}
	body, ok := optionalObject(w, r, 4<<10)
	if !ok {
		return
	}
	if len(body) != 0 {
		writeErr(w, http.StatusBadRequest, i18n.Err("rpc-errors.clear_bad_request"))
		return
	}
	sid := r.PathValue("sid")
	p := devicewire.SessionClearParams{SessionID: wireids.SessionID(sid)}
	if row, ok := m.session(sid); ok {
		if row.Assistant || row.Archived || m.isAssistant(row) || row.ReadOnlyReason != "" {
			writeErrCode(w, http.StatusConflict, proto.CodeClearUnsupported, i18n.Err("rpc-errors.clear_unsupported"))
			return
		}
		if row.TitleManual || row.TitleSource == proto.TitleSourceManual {
			p.Title = row.Title
		}
	}
	// The manager can have a newer manual title even when the hub's cached row is also marked manual.
	ref := assistantwire.SessionRef{MachineID: m.cfg.ID, SessionID: sid}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	result, err := callAssistant(ctx, h.asstOf(h.sessionOwner(ref.MachineID, ref.SessionID)), assistantwire.AgentManualTitleMethod, ref)
	cancel()
	if err == nil && result.Title != "" {
		p.Title = result.Title
	}
	out, ok := h.carry(w, r, m, nodeproto.MethodSessionClear, p, 7*time.Minute, "rpc-errors.node_outdated", true) // a new session, from this one
	if ok {
		h.sessionCache.Invalidate(m.cfg.ID, sid)
		writeRawJSON(w, out)
	}
}
