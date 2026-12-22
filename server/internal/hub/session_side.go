package hub

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// forkSession is POST /api/v1/sessions/{mid}/{sid}/fork: "Branch to new chat" (node/fork.go), with `side` a side chat
// of the session (#19005, node/fork_side.go) and with `promote_side` that side made a chat of its own. Each carries the
// session's conversation into a new one, so its manager is asked first (forks); a new session the node makes (not a
// promotion: the side keeps its id) is the owner's start under way there until its end is reported with the id the
// node answered (none: refused; a timeout says nothing, as it may come still). A node without session_side would take
// a side request for a plain branch and drop the question: refused with 409 side_unsupported until it is updated.
func (h *Hub) forkSession(w http.ResponseWriter, r *http.Request, m *Machine) {
	p, ok := optionalObject(w, r, 32<<20)
	if !ok {
		return
	}
	p["session_id"] = r.PathValue("sid")
	// Resuming an offline session can take a while (shell + agent startup); a side also starts one.
	method, params, wait := "session.fork", any(p), 90*time.Second
	if promote, _ := p["promote_side"].(bool); promote { // a distinct method lets old nodes refuse it, not make a plain fork
		method, params, wait = "session.side_promote", map[string]any{"session_id": r.PathValue("sid")}, 30*time.Second
	} else if side, _ := p["side"].(bool); side && !m.takesSides() {
		writeErrCode(w, http.StatusConflict, "side_unsupported", i18n.Err("hub-session_side.node_outdated"))
		return
	}
	if out, ok := h.carry(w, r, m, method, params, wait, "", method == "session.fork"); ok {
		writeRawJSON(w, out)
	}
}

// carry calls m's node's method making a new session, from session sid once it may be carried (forks; none: a pane's
// agent; outdated: as callNode); starting (a branch, a cleared session, a pane's agent: the node makes it now) names
// that start to the manager, then reports its end under the session the node answered (its "session_id"). With neither
// a session nor a start, it is callNode.
func (h *Hub) carry(w http.ResponseWriter, r *http.Request, m *Machine, method string, params any, wait time.Duration, outdated string, starting bool) (json.RawMessage, bool) {
	end, ok := h.carrying(w, r, m, starting)
	err := errors.New("refused") // unless callNode reads the node's error
	if ok {
		var made assistantwire.AgentStartResult // the node's answer: {"session_id"}
		out, ok := h.callNode(w, r, m, method, params, wait, outdated, nil, func(e error) bool { err = e; return false })
		_ = json.Unmarshal(out, &made)
		return out, end(ok, made.SessionID, err)
	}
	return nil, false
}

// carrying asks forks before m's node is called from session sid (none: a pane's agent), naming the start (starting) it
// makes a new session under; end reports that start's end with the session the node answered under (none: no
// result ID, no launcher's to count) and says ok.
func (h *Hub) carrying(w http.ResponseWriter, r *http.Request, m *Machine, starting bool) (end func(ok bool, id wireids.SessionID, err error) bool, asked bool) {
	start := map[bool]assistantwire.StartKey{true: assistantwire.StartKey(randomHex(8))}[starting]
	return func(ok bool, id wireids.SessionID, err error) bool {
		if starting {
			h.startEnded(h.sessionOwner(m.cfg.ID, r.PathValue("sid")), nil, assistantwire.StartEnded{MachineID: m.cfg.ID, OK: ok, Start: start,
				Result: &assistantwire.AgentStartResult{SessionID: id}}, map[bool]error{false: err}[ok])
		}
		return ok
	}, !starting && r.PathValue("sid") == "" || h.forks(w, r, m, start)
}

// forks: m's session sid may be carried into a new session, as its manager says (not a private-DM visitor's, nor one
// whose tree cannot be told, #33523), which notes start (one the hub makes now; "" none) as the owner's start under
// way; else, also while no manager can be asked, 409 visitor_session. An older manager, which keeps no visitor's tree
// from these (no agent_forks), is not asked.
func (h *Hub) forks(w http.ResponseWriter, r *http.Request, m *Machine, start assistantwire.StartKey) bool {
	ref := assistantwire.SessionRef{MachineID: m.cfg.ID, SessionID: r.PathValue("sid")}
	if conn, asks := h.startConnection(h.sessionOwner(ref.MachineID, ref.SessionID), assistantwire.CapabilityAgentForks); conn != nil && !asks {
		return true
	}
	res, err := callAssistant(r.Context(), h.asstOf(h.sessionOwner(ref.MachineID, ref.SessionID)), assistantwire.AgentForksMethod,
		assistantwire.AgentForksParams{SessionRef: ref, Start: start})
	if err != nil || !res.Forks {
		writeErrCode(w, http.StatusConflict, "visitor_session", i18n.Err("hub-session_side.visitor_session"))
	}
	return err == nil && res.Forks
}

// takesSides: the machine's node opens side chats (capability session_side), as its manager reported it; not before
// the manager reported the node at all (switchesLaunchers says why).
func (m *Machine) takesSides() bool {
	m.mu.Lock()
	reported := m.info.Protocol > 0 || m.info.Version != ""
	m.mu.Unlock()
	return reported && m.hasCapability(nodeproto.SessionSide)
}
