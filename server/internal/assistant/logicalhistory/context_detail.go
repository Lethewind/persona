package logicalhistory

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The hub relays the public root. Only the manager can resolve its current
// execution, which may be on a different computer after a switch.
func (c *Component) contextDetail(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Header.Get(assistantwire.RoleHeader) != "full" {
		apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-model_pick.err_role"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	machine, id := c.host.Canonical(r.PathValue("mid")), r.PathValue("sid")
	if err := c.host.ConversationAvailable(ctx, machine, id); err != nil {
		apierr.Call(w, err)
		return
	}
	devices := c.host.PhysicalDevices()
	if devices == nil {
		apierr.Call(w, c.host.Refusal(ctx, "unavailable"))
		return
	}
	if st, ok := c.host.Store().(LogicalConversationStore); ok {
		conv, err := c.host.LogicalConversation(ctx, st, machine, id)
		if err != nil {
			apierr.Call(w, err)
			return
		}
		if conv != nil {
			active, ok := conv.Active()
			if !ok || conv.Deleted || conv.MachineID != machine || conv.SessionID != id {
				apierr.Write(w, http.StatusNotFound, errNoSuchConversation)
				return
			}
			machine, id = active.MachineID, active.SessionID
		}
	}
	params, _ := json.Marshal(map[string]string{"session_id": id})
	raw, err := devices.CallNode(ctx, machine, proto.MethodSessionContextDetail, params)
	if err != nil {
		apierr.Call(w, err)
		return
	}
	if len(raw) > proto.ContextDetailLimit || !json.Valid(raw) {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(raw)
}
