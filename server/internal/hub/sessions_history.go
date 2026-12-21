package hub

import (
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/hub/sessioncache"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhistory/historyread"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
	"github.com/nwverse/persona/server/internal/transcript"
)

// GET /api/v1/sessions?include_inactive=1&since=…: sessions active in a time window, archived, finished and offline
// ones too (docs/protocol/protocol.md "Session history"). The hub only relays: each machine's node lists its sources
// (sessions.history) and the hub merges the machines' pages newest first. History rows are only read: they never
// enter the live list, never make anything unread and never wake supervision.

// historyMachineTimeout bounds one machine's answer to one page.
var historyMachineTimeout = 45 * time.Second

// Root aliases keep the response DTO names the handler and tests use; the grant book and its limits live in
// sessioncache.
type historyResponse = sessioncache.HistoryResponse
type historyMeta = sessioncache.HistoryMeta

// historyMode reports whether a list request asks for history; an include_inactive that is neither on nor off is an
// error, as the indexed list refuses a malformed parameter rather than answering something else.
func historyMode(r *http.Request) (bool, error) {
	return sessioncache.HistoryModeValues(r.URL.Query()["include_inactive"])
}

func (h *Hub) historySessions(w http.ResponseWriter, r *http.Request, named string) {
	q, err := sessioncache.ParseHistoryQuery(r.URL.Query(), time.Now())
	if err != nil {
		sessionListErr(w, err)
		return
	}
	window := q.Window
	mid := q.Machine
	em := extensionManager(r) // an extension's token: its manager's machines only
	if em != "" && mid != "" && h.machineOwner(mid) != em {
		writeErrCode(w, http.StatusForbidden, codeOtherManager, errOtherManager)
		return
	}
	noSpaces := h.spacesHidden(r)
	var machines []historyread.Machine
	for _, m := range h.machinesNow() {
		owner := h.machineOwner(m.cfg.ID)
		if mid != "" && m.cfg.ID != mid || em != "" && owner != em || named != "" && owner != named {
			continue
		}
		machines = append(machines, h.historyMachine(m, owner, noSpaces))
	}
	ans := historyread.Machines(r.Context(), window, machines)
	lang := h.requestLang(r)
	for i := range ans.Rows {
		row := &ans.Rows[i].Session
		row.AttentionReason = sessioncache.AttentionReason(lang, row.AttentionReason)
	}
	if restrictedAgentData(r) {
		now := time.Now()
		for _, r := range ans.Rows {
			h.historyReads.Remember(r.Session.MachineID, r.Session.SessionID, now)
		}
	}
	writeJSON(w, historyResponse{Sessions: ans.Rows, History: historyMeta{
		Since: window.Since.UTC().Format(time.RFC3339Nano), Until: window.Until.UTC().Format(time.RFC3339Nano),
		Complete: ans.Complete, NextCursor: ans.NextCursor, Sources: ans.Sources,
	}})
}

// historyMachine applies the caller's visibility rules before paging. Deleted sessions are absent from all history.
// Extensions and scoped clients cannot see space conversations either (extension_private.go).
func (h *Hub) historyMachine(m *Machine, manager string, noSpaces bool) historyread.Machine {
	deleted := h.deletedAt(m.cfg.ID)
	return historyread.NewMachine(m.cfg.ID, func(ctx context.Context, params map[string]any) (historywire.Answer, error) {
		ctx, cancel := context.WithTimeout(ctx, historyMachineTimeout)
		defer cancel()
		var ans historywire.Answer
		if err := m.call(ctx, "sessions.history", params, &ans); err != nil {
			return historywire.Answer{}, err
		}
		ans.Rows = sessioncache.FilterHistoryRows(ans.Rows,
			func(s proto.Session) bool { return sessionHiddenByDeletion(s, deleted) },
			noSpaces, manager, spaceSession, transcript.ListTitle)
		return ans, nil
	})
}
