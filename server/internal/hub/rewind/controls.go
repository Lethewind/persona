// Restore and private delivery share the full-device session port with rewind.
//
//persona:layer library
package rewind

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

type ObjectReader func(http.ResponseWriter, *http.Request, int64) (map[string]any, bool)

// POST /api/v1/sessions/{mid}/{sid}/restore-model (#2528): "back to the configured model" for a session Claude Code
// moved to another model after an upstream refusal. A relay: the node closes the session's idle headless process
// only, so its next start uses the configured model (node/model_restore.go); it sends no message, replays nothing and
// keeps the history, todos and permission mode. No body is read: only the session id reaches the node, which reads
// the configured model itself. Closing a process is a full device's control, as rewinding is: an answer-only device
// and an extension's token are refused here and by the lists of what they may call. The node's answer passes through
// as it is — {restore: "next_start", restore_to: the configured model it read, closed: whether an idle process was
// closed} — which is no proof the configured model runs; its refusals (restore_busy, restore_unsupported,
// restore_nothing, restore_unknown, restore_gone) are 409 with their code and words.

// restoreModelTimeout: the node never waits on the session (it answers busy), only on its file reads and the hub.
const restoreModelTimeout = 30 * time.Second

func RestoreModel(w http.ResponseWriter, r *http.Request, h Port) {
	if !h.FullDevice(r.Context()) {
		h.WriteErr(w, http.StatusForbidden, errors.New("going back to the configured model needs a full device"))
		return
	}
	sid := r.PathValue("sid")
	if h.PaneAddress(sid) {
		h.WriteErr(w, http.StatusBadRequest, errors.New("a terminal opened by pane is not a session"))
		return
	}
	out, ok := h.CallNode(w, r, "session.restore_model", map[string]any{"session_id": sid}, restoreModelTimeout, "hub-restoremodel.outdated", nil)
	if !ok {
		return
	}
	if len(out) == 0 {
		out = json.RawMessage(`{}`)
	}
	h.WriteRawJSON(w, out)
}

// Keep this control separate from send, its retries, transcript and echo cache.
func Focus(w http.ResponseWriter, r *http.Request, h Port, optionalObject ObjectReader) {
	w.Header().Set("Cache-Control", "no-store")
	sid := r.PathValue("sid")
	if !h.FullDevice(r.Context()) || h.PaneAddress(sid) {
		h.WriteErr(w, http.StatusForbidden, errors.New("full device required"))
		return
	}
	p, ok := optionalObject(w, r, 400<<10)
	if !ok {
		return
	}
	action, _ := p["action"].(string)
	valid := false
	id, _ := p["id"].(string)
	text, _ := p["text"].(string)
	rev, _ := p["revision"].(string)
	switch action {
	case "status":
		valid = len(p) == 1
	case "enable", "disable":
		valid = len(p) == 2 && rev != ""
	case "hold":
		valid = len(p) == 4 && id != "" && rev != "" && text != ""
	case "release-once", "cancel", "check":
		valid = len(p) == 3 && id != "" && rev != ""
	}
	if !valid {
		h.WriteErr(w, http.StatusBadRequest, errors.New("invalid outbox request"))
		return
	}
	p["session_id"] = sid
	out, ok := h.CallNode(w, r, "session.focus", p, 30*time.Second, "rpc-errors.node_outdated", nil)
	if ok {
		h.WriteRawJSON(w, out)
	}
}
