package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionlist"
)

// decoratedArchivedSession returns m's archived, non-assistant, non-deleted Agent session sid, stamped with its manager.
func (h *Hub) decoratedArchivedSession(m *Machine, sid string) (proto.Session, bool) {
	if m == nil || sid == "" {
		return proto.Session{}, false
	}
	s, ok := h.decoratedSession(m, sid)
	if !ok || !s.Archived || s.Assistant || s.IsDeleted() {
		return proto.Session{}, false
	}
	if sessionHiddenByDeletion(s, h.deletedAt(m.cfg.ID)) {
		return proto.Session{}, false
	}
	return s, true
}

// archivedListItem builds a sessionlist.Item for an archived Agent row using the same wire encoding as active rows.
func (h *Hub) archivedListItem(mid, owner string, row proto.Session) (sessionlist.Item, bool) {
	row.MachineID = mid
	row.Manager = owner
	raw, err := json.Marshal(&row)
	if err != nil {
		return sessionlist.Item{}, false
	}
	item := indexedRow(mid, runtimeListID(mid, row.SessionID), &row, true, owner, "", "", proto.SessionChildren{}, raw, sessionlist.Item{})
	item.Archived = true
	return item, true
}

// archivedExactRow resolves an exact machine_id + session_id lookup against the hub's archived session cache when
// opts.IncludeArchived is enabled and the active index did not contain the row.
func (h *Hub) archivedExactRow(opts sessionlist.Options, sid string) (any, bool) {
	if !opts.IncludeArchived || opts.Machine == "" || sid == "" {
		return nil, false
	}
	m := h.localMachine(opts.Machine)
	if m == nil {
		return nil, false
	}
	owner := h.machineOwner(m.cfg.ID)
	if opts.Manager != "" && owner != opts.Manager {
		return nil, false
	}
	row, ok := h.decoratedArchivedSession(m, sid)
	if !ok {
		return nil, false
	}
	item, ok := h.archivedListItem(m.cfg.ID, owner, row)
	if !ok || !opts.MatchesExact(item, owner) {
		return nil, false
	}
	if opts.Summary {
		return item.Summary, true
	}
	return item.Full, true
}

// archivedSearchItems collects archived Agent sessions visible to the caller for ranked runtime search when
// include_archived=1 is requested. Authorization and deletion filters run before any search document is decoded.
func (h *Hub) archivedSearchItems(manager string, allowedMachines []string) []sessionlist.ArchivedItem {
	var out []sessionlist.ArchivedItem
	for _, m := range h.machinesNow() {
		mid := m.cfg.ID
		if allowedMachines != nil && !slices.Contains(allowedMachines, mid) {
			continue
		}
		owner := h.machineOwner(mid)
		if manager != "" && owner != manager {
			continue
		}
		list, archived := m.keptWhole()
		del := h.deletedAt(mid)
		seen := map[string]bool{}
		appendArchived := func(rows []proto.Session) {
			for i := range rows {
				row := rows[i]
				if row.SessionID == "" || seen[row.SessionID] || row.Assistant || !row.Archived || row.IsDeleted() {
					continue
				}
				if sessionHiddenByDeletion(row, del) {
					continue
				}
				seen[row.SessionID] = true
				if item, ok := h.archivedListItem(mid, owner, row); ok {
					out = append(out, sessionlist.NewArchivedItem(item, owner))
				}
			}
		}
		appendArchived(archived)
		// Older managers without ArchivedApart keep archived rows inside m.sessions.
		appendArchived(list)
	}
	return out
}

// sessionInfo handles GET /api/v1/sessions/{mid}/{sid}/info: it proxies session.info to the node and overlays
// manager-owned archive metadata (archived, archive_changed_at, archive_source) when the session is archived.
// When the node is offline or no longer holds the session, an archived session still answers from its hub snapshot.
func (h *Hub) sessionInfo(w http.ResponseWriter, r *http.Request, m *Machine) {
	sid := r.PathValue("sid")
	archivedRow, hasArchived := h.decoratedArchivedSession(m, sid)
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	var out json.RawMessage
	err := m.call(ctx, "session.info", map[string]any{"session_id": sid}, &out)
	if err != nil {
		if hasArchived && !errors.Is(r.Context().Err(), context.Canceled) {
			writeJSON(w, archivedRow)
			return
		}
		if h.nodeOutdated(w, r, err, "", nil) {
			return
		}
		readCallErr(w, r, err)
		return
	}
	if !hasArchived {
		writeRawJSON(w, out)
		return
	}
	var obj map[string]any
	if json.Unmarshal(out, &obj) != nil || obj == nil {
		writeRawJSON(w, out)
		return
	}
	setIfEmpty := func(k, v string) {
		if v != "" && (obj[k] == nil || obj[k] == "") {
			obj[k] = v
		}
	}
	obj["archived"] = true
	setIfEmpty("machine_id", m.cfg.ID)
	setIfEmpty("session_id", sid)
	setIfEmpty("title", archivedRow.Title)
	if archivedRow.ArchiveChangedAt != nil && !archivedRow.ArchiveChangedAt.IsZero() {
		obj["archive_changed_at"] = archivedRow.ArchiveChangedAt
	}
	if src := archivedRow.ArchiveSource(); src != nil {
		obj["archive_source"] = src
	}
	setIfEmpty("read_only_reason", archivedRow.ReadOnlyReason)
	writeJSON(w, obj)
}
