package sessioncache

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
	"github.com/nwverse/persona/server/internal/sessionlist"
)

// ArchivedListItem builds a sessionlist.Item for an archived Agent row using the same wire encoding as active
// rows. The caller has already applied the manager/owner and deletion/assistant/archived filters.
func ArchivedListItem(mid, owner string, row proto.Session) (sessionlist.Item, bool) {
	row.MachineID = mid
	row.Manager = owner
	raw, err := json.Marshal(&row)
	if err != nil {
		return sessionlist.Item{}, false
	}
	item := sessionlist.IndexedRow(mid, sessionlist.ListID(mid, row.SessionID), &row, true, owner, "", "", proto.SessionChildren{}, raw, sessionlist.Item{})
	item.Archived = true
	return item, true
}

// ArchivedRowVisible applies the archived-search/read eligibility predicate: a real archived Agent session that is
// neither an Assistant conversation nor deleted, and not hidden by the hub's deletion ledger.
func ArchivedRowVisible(row proto.Session, hidden func(proto.Session) bool) bool {
	if row.SessionID == "" || row.Assistant || !row.Archived || row.IsDeleted() {
		return false
	}
	return !hidden(row)
}

// ArchiveSource is one machine's archived and kept rows as the hub reads them.
type archiveSource struct {
	MachineID string
	Owner     string
	// Rows reads the machine's archived and kept rows and its deletion ledger's filter (hidden reports whether the
	// ledger hides a row). CollectArchiveRows calls it only for a machine in the caller's scope.
	Rows func() (archived, kept []proto.Session, hidden func(proto.Session) bool)
}

// ArchiveSource is the exported alias the hub root builds.
type ArchiveSource = archiveSource

// archiveKey is the hub identity of one session: the composite (machine_id, session_id). Session ids are only unique
// within a machine, so de-duplication must not collapse the same id on different machines.
type archiveKey struct {
	machine string
	session string
}

// CollectArchiveRows gathers the visible archived Agent rows across machines in visit order, de-duplicated by the
// composite (machine id, session id) key: an archived-then-kept duplicate on one machine collapses, while the same
// session id on different machines is retained. It covers the manager-told archived list first and then the kept
// list (older managers without ArchivedApart keep archived rows inside their sessions). manager/allowedMachines
// scope the machines exactly as the hub's archived search does; a nil allowedMachines means every machine.
func CollectArchiveRows(sources []ArchiveSource, manager string, allowedMachines []string) []proto.Session {
	var out []proto.Session
	seen := map[archiveKey]bool{}
	appendRows := func(mid, owner string, rows []proto.Session, hidden func(proto.Session) bool) {
		for i := range rows {
			row := rows[i]
			key := archiveKey{machine: mid, session: row.SessionID}
			if !ArchivedRowVisible(row, hidden) || seen[key] {
				continue
			}
			seen[key] = true
			row.MachineID = mid
			row.Manager = owner
			out = append(out, row)
		}
	}
	for _, s := range sources {
		if allowedMachines != nil && !containsString(allowedMachines, s.MachineID) {
			continue
		}
		if manager != "" && s.Owner != manager {
			continue
		}
		archived, kept, hidden := s.Rows()
		appendRows(s.MachineID, s.Owner, archived, hidden)
		appendRows(s.MachineID, s.Owner, kept, hidden)
	}
	return out
}

func containsString(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

// FilterHistoryRows applies the history relay's per-row visibility rules and stamps the manager before the merged
// page is returned. Deleted sessions and deletion-ledger-hidden rows are absent; space conversations are dropped for
// extension/scoped callers (noSpaces); titles are cut by the caller-supplied Title function.
func FilterHistoryRows(rows []historywire.Row, deleted func(proto.Session) bool, noSpaces bool,
	manager string, spaceHidden func(*proto.Session) bool, cutTitle func(string) string) []historywire.Row {
	visible := rows[:0]
	for _, r := range rows {
		if r.Session.IsDeleted() || deleted(r.Session) || noSpaces && spaceHidden(&r.Session) {
			continue
		}
		r.Session.Manager = manager
		if cutTitle != nil {
			r.Session.Title = cutTitle(r.Session.Title)
		}
		visible = append(visible, r)
	}
	return visible
}

// MachineDisplayName builds the qualified machine label used by runtime search when the fleet has more than one
// hub: "<hub label> · <machine name>". A single hub (or a machine without a hub) uses the machine's own name,
// falling back to its id.
func MachineDisplayName(name, id, hubName, hubID string, multipleHubs bool) string {
	if name == "" {
		name = id
	}
	if multipleHubs {
		label := hubName
		if label == "" {
			label = hubID
		}
		if label != "" {
			name = label + " · " + name
		}
	}
	return name
}
