package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhandoff"
	"github.com/nwverse/persona/server/internal/wireids"
)

func (h *Hub) continueInNewChat(w http.ResponseWriter, r *http.Request, m *Machine) {
	if principalOf(r.Context()).Role != roleFull {
		writeErr(w, http.StatusForbidden, i18n.Err("hub-context_handoff.full_device"))
		return
	}
	mid, sid := m.cfg.ID, r.PathValue("sid")
	owner := h.sessionOwner(mid, sid)
	source, ok := m.session(sid)
	if !ok || paneAddress(sid) {
		writeErr(w, http.StatusNotFound, errDeleteUnknown)
		return
	}
	available := func(row *proto.Session) bool {
		return !h.machineUntrusted(mid) && !h.mainOf(mid, sid) && m.ownerOrCarrier() == owner && sessionhandoff.Available(row, mid, owner)
	}
	if !available(&source) {
		writeErr(w, http.StatusConflict, i18n.Err("hub-context_handoff.unavailable"))
		return
	} else if !h.forks(w, r, m, "") { // its conversation goes into the new chat (session_side.go), which starts it
		return
	}
	if !source.Assistant && (source.Cwd == "" || source.Launcher == "") {
		writeErr(w, http.StatusConflict, i18n.Err("hub-context_handoff.target_missing"))
		return
	}
	// Finish the admitted operation after a disconnect. Pin the negotiated connection before sending.
	r = r.Clone(context.WithoutCancel(r.Context()))
	if source.Assistant {
		r.URL.Path, r.URL.RawPath, r.URL.RawQuery = "/api/v1/assistant/conversations", "", ""
		if conn, capable := h.startConnection(owner, assistantwire.CapabilitySessionHandoff); capable {
			ref := &assistantwire.SessionHandoff{ManagerID: assistantwire.ManagerID(owner), MachineID: wireids.MachineID(mid),
				SessionID: wireids.SessionID(sid), Space: sessionhandoff.Space(&source)}
			r.Body, r.ContentLength = http.NoBody, 0
			r = r.WithContext(assistantwire.WithSessionHandoff(r.Context(), ref))
			h.forwardSend(w, withManagerHTTPConnection(r, managerHTTPConnection{conn: conn}), owner)
			return
		}
	}

	// Ordinary Agents and older managers need a prepared prompt at the Hub.
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	var old assistantwire.HandoffContext
	if err := m.call(ctx, assistantwire.DeviceAssistantHandoff, assistantwire.HandoffRead{SessionID: wireids.SessionID(sid)}, &old); err != nil {
		callErr(w, r, err)
		return
	}
	current, found := m.session(sid)
	if !found || h.sessionOwner(mid, sid) != owner || !available(&current) || !sessionhandoff.SameTarget(&source, &current) {
		writeErr(w, http.StatusConflict, i18n.Err("hub-context_handoff.unavailable"))
		return
	}
	prompt := sessionhandoff.Prompt(old)
	if prompt == "" {
		writeErr(w, http.StatusConflict, i18n.Err("hub-context_handoff.empty"))
		return
	}
	if !source.Assistant {
		h.startSessionWith(w, r, sessionStartRequest{
			MachineID: mid, Cwd: source.Cwd, Launcher: source.Launcher,
			AgentType: source.Agent, Host: source.SpaceKind, Prompt: prompt, TabName: source.Title,
		}, true, true)
		return
	}
	body, _ := json.Marshal(assistantwire.ConversationInput{Prompt: prompt, MachineID: wireids.MachineID(mid), Space: sessionhandoff.Space(&source), Via: "handoff"})
	r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	h.forwardSend(w, r, owner)
}
