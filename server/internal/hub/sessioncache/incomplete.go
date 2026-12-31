package sessioncache

import (
	"cmp"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// ArchivedIndex maps each session ID to its first position in list, matching
// sequential lookup order when an ID appears more than once.
func ArchivedIndex(list []proto.Session) map[string]int {
	at := make(map[string]int, len(list))
	for i := range list {
		if _, ok := at[list[i].SessionID]; !ok {
			at[list[i].SessionID] = i
		}
	}
	return at
}

// RawsByID indexes raw encoded session bytes by session ID for a matching list.
// Duplicate IDs map to "" so they are always re-encoded from the decoded struct.
func RawsByID(list []proto.Session, raws []string) map[string]string {
	if len(raws) != len(list) || len(list) == 0 {
		return nil
	}
	byID := make(map[string]string, len(list))
	for i, raw := range raws {
		id := list[i].SessionID
		if _, twice := byID[id]; twice {
			raw = "" // named twice, which no manager does: encoded every time
		}
		byID[id] = raw
	}
	return byID
}

// LiveRawsByID is RawsByID without the deleted sessions: a delayed list still names them with the bytes they had, which
// must never stand for their tombstones. list is the one raws came with, before the tombstones are laid over it.
func LiveRawsByID(list []proto.Session, raws []string, deleted map[string]proto.Session) map[string]string {
	byID := RawsByID(list, raws)
	for id := range deleted {
		delete(byID, id)
	}
	return byID
}

// MergeIncompleteArchived merges an incomplete fleet.archived snapshot into the
// previously known archived rows for the same manager without evicting unlisted
// archived sessions. Incoming rows always win for their session IDs.
func MergeIncompleteArchived(incoming, existing []proto.Session) []proto.Session {
	if len(existing) == 0 {
		return incoming
	}
	seen := make(map[string]struct{}, len(incoming))
	for i := range incoming {
		if id := incoming[i].SessionID; id != "" {
			seen[id] = struct{}{}
		}
	}
	var retained []proto.Session
	for i := range existing {
		id := existing[i].SessionID
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		retained = append(retained, existing[i])
	}
	if len(retained) == 0 {
		return incoming
	}
	merged := make([]proto.Session, 0, len(incoming)+len(retained))
	merged = append(merged, incoming...)
	return append(merged, retained...)
}

// MergeIncompleteMachineLists merges an incomplete fleet.sessions snapshot into
// the hub's existing live and archived lists without evicting previously known
// sessions absent from the partial snapshot. Incoming rows always win for their
// session IDs, any restored or deleted incoming row is removed from preserved
// archived rows, and previously known live rows already archived or tombstoned
// are not resurrected. When any existing row is retained, raws is cleared so
// retained rows encode freshly from their current state (such as unknown).
func MergeIncompleteMachineLists(
	incoming []proto.Session,
	raws []string,
	existing []proto.Session,
	archived []proto.Session,
	archivedAt map[string]int,
) ([]proto.Session, []string, []proto.Session, map[string]int) {
	seen := make(map[string]struct{}, len(incoming))
	var unarchive map[string]struct{}
	for i := range incoming {
		id := incoming[i].SessionID
		if id == "" {
			continue
		}
		seen[id] = struct{}{}
		if len(archivedAt) > 0 && (!incoming[i].Archived || incoming[i].IsDeleted()) {
			if _, wasArchived := archivedAt[id]; wasArchived {
				if unarchive == nil {
					unarchive = make(map[string]struct{})
				}
				unarchive[id] = struct{}{}
			}
		}
	}
	if len(unarchive) > 0 {
		nextArchived := make([]proto.Session, 0, len(archived))
		for i := range archived {
			if _, drop := unarchive[archived[i].SessionID]; !drop {
				nextArchived = append(nextArchived, archived[i])
			}
		}
		archived = nextArchived
		archivedAt = ArchivedIndex(archived)
	}
	var retained []proto.Session
	for i := range existing {
		id := existing[i].SessionID
		if id == "" || existing[i].IsDeleted() {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		if _, isArchived := archivedAt[id]; isArchived {
			continue
		}
		seen[id] = struct{}{}
		retained = append(retained, existing[i])
	}
	if len(retained) == 0 {
		return incoming, raws, archived, archivedAt
	}
	merged := make([]proto.Session, 0, len(incoming)+len(retained))
	merged = append(merged, incoming...)
	merged = append(merged, retained...)
	return merged, nil, archived, archivedAt
}

type retainedSpaceRow struct {
	sessionID string
	group     string
}

type retainedSpaceState struct {
	incoming   []assistantwire.FleetSpace
	candidates []assistantwire.FleetSpace
	rows       []retainedSpaceRow
}

// RetainedSpaces tracks per-machine incomplete-merge space state so pin updates
// can immediately exclude or restore spaces carried for retained omitted rows
// without waiting for a complete snapshot. The zero value is ready to use.
type RetainedSpaces struct {
	byMachine map[string]retainedSpaceState
}

// ReconcilePins re-evaluates carried spaces for every machine currently holding
// retained rows from an incomplete snapshot and reports whether any machine's
// effective space order changed.
func (r *RetainedSpaces) ReconcilePins(spacesByMachine map[string][]assistantwire.FleetSpace, pinnedSessions []string) bool {
	if r == nil || len(r.byMachine) == 0 {
		return false
	}
	changed := false
	for machine, state := range r.byMachine {
		if _, ok := spacesByMachine[machine]; !ok {
			delete(r.byMachine, machine)
			continue
		}
		next := evaluateRetainedSpaces(machine, state, pinnedSessions)
		if !slices.Equal(spacesByMachine[machine], next) {
			spacesByMachine[machine] = next
			changed = true
		}
	}
	return changed
}

// MergeIncompleteMetadata carries forward muted session IDs and space-order
// entries belonging to rows retained across an incomplete fleet.sessions merge,
// while applying incoming metadata for every row present in incoming.
// pinnedSessions holds the hub's pinned session keys ("<machine>/<session id>");
// matching assistant/spaceorder, pinned agents count for no space (though they
// still retain muted push suppression).
func MergeIncompleteMetadata(
	machine string,
	incoming, kept []proto.Session,
	incomingMuted, prevMuted []string,
	incomingSpaces, prevSpaces []assistantwire.FleetSpace,
	pinnedSessions []string,
) ([]string, []assistantwire.FleetSpace) {
	if len(prevMuted) == 0 && len(prevSpaces) == 0 {
		return incomingMuted, incomingSpaces
	}
	retainedIDs, rows := collectRetainedRows(machine, incoming, kept)
	muted := mergeIncompleteMuted(incomingMuted, prevMuted, retainedIDs)
	if len(prevSpaces) == 0 || len(rows) == 0 {
		return muted, incomingSpaces
	}
	state := retainedSpaceState{incoming: incomingSpaces, candidates: prevSpaces, rows: rows}
	return muted, evaluateRetainedSpaces(machine, state, pinnedSessions)
}

func collectRetainedRows(machine string, incoming, kept []proto.Session) (map[string]struct{}, []retainedSpaceRow) {
	incomingIDs := make(map[string]struct{}, len(incoming))
	for i := range incoming {
		if id := incoming[i].SessionID; id != "" {
			incomingIDs[id] = struct{}{}
		}
	}
	var running map[string]bool
	for i := range kept {
		if kept[i].FoldedUnder() != "" {
			running = make(map[string]bool, len(kept))
			for j := range kept {
				if kept[j].State != proto.StateOffline {
					running[kept[j].SessionID] = true
				}
			}
			break
		}
	}
	var retainedIDs map[string]struct{}
	var rows []retainedSpaceRow
	for i := range kept {
		row := &kept[i]
		id := row.SessionID
		if id == "" || row.IsDeleted() {
			continue
		}
		if _, ok := incomingIDs[id]; ok {
			continue
		}
		if retainedIDs == nil {
			retainedIDs = make(map[string]struct{})
		}
		retainedIDs[id] = struct{}{}
		if countsForRetainedSpace(machine, row, running) {
			rows = append(rows, retainedSpaceRow{sessionID: id, group: cmp.Or(row.SpaceID, row.WorkspaceID)})
		}
	}
	return retainedIDs, rows
}

// countsForRetainedSpace mirrors assistant/spaceorder/spaceorderadapt's listing
// and presence rules (excluding pins, which are applied dynamically).
func countsForRetainedSpace(machine string, row *proto.Session, running map[string]bool) bool {
	if row.Assistant || row.Archived || row.IsHidden() || row.State == proto.StateOffline {
		return false
	}
	if under := row.FoldedUnder(); under != "" && (row.FoldedUnderMachineID() == "" || row.FoldedUnderMachineID() == machine) && row.FoldedAs() != proto.FoldedAsWorker && running[under] {
		return false
	}
	return true
}

func pinnedSessionIDs(machine string, pinnedSessions []string) map[string]struct{} {
	if len(pinnedSessions) == 0 || machine == "" {
		return nil
	}
	prefix := machine + "/"
	var pinned map[string]struct{}
	for _, key := range pinnedSessions {
		if id, ok := strings.CutPrefix(key, prefix); ok && id != "" {
			if pinned == nil {
				pinned = make(map[string]struct{})
			}
			pinned[id] = struct{}{}
		}
	}
	return pinned
}

func evaluateRetainedSpaces(machine string, state retainedSpaceState, pinnedSessions []string) []assistantwire.FleetSpace {
	if len(state.candidates) == 0 || len(state.rows) == 0 {
		return state.incoming
	}
	pinned := pinnedSessionIDs(machine, pinnedSessions)
	var retainedGroups map[string]struct{}
	for _, row := range state.rows {
		if _, isPinned := pinned[row.sessionID]; isPinned {
			continue
		}
		if retainedGroups == nil {
			retainedGroups = make(map[string]struct{})
		}
		retainedGroups[row.group] = struct{}{}
	}
	return mergeIncompleteSpaces(state.incoming, state.candidates, retainedGroups)
}

func mergeCandidateSpaces(prevSpaces, priorCandidates []assistantwire.FleetSpace, rows []retainedSpaceRow) []assistantwire.FleetSpace {
	if len(rows) == 0 || (len(prevSpaces) == 0 && len(priorCandidates) == 0) {
		return nil
	}
	needed := make(map[string]struct{}, len(rows))
	for _, row := range rows {
		needed[row.group] = struct{}{}
	}
	seen := make(map[string]struct{}, len(needed))
	var out []assistantwire.FleetSpace
	add := func(list []assistantwire.FleetSpace) {
		for _, sp := range list {
			if _, want := needed[sp.Group]; !want {
				continue
			}
			if _, dup := seen[sp.Group]; dup {
				continue
			}
			seen[sp.Group] = struct{}{}
			out = append(out, sp)
		}
	}
	add(prevSpaces)
	add(priorCandidates)
	return out
}

func mergeIncompleteMuted(incomingMuted, prevMuted []string, retainedIDs map[string]struct{}) []string {
	if len(prevMuted) == 0 || len(retainedIDs) == 0 {
		return incomingMuted
	}
	seen := make(map[string]struct{}, len(incomingMuted))
	for _, id := range incomingMuted {
		seen[id] = struct{}{}
	}
	var carried []string
	for _, id := range prevMuted {
		if _, retained := retainedIDs[id]; !retained {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		carried = append(carried, id)
	}
	if len(carried) == 0 {
		return incomingMuted
	}
	merged := make([]string, 0, len(incomingMuted)+len(carried))
	merged = append(merged, incomingMuted...)
	return append(merged, carried...)
}

func mergeIncompleteSpaces(incomingSpaces, prevSpaces []assistantwire.FleetSpace, retainedGroups map[string]struct{}) []assistantwire.FleetSpace {
	if len(prevSpaces) == 0 || len(retainedGroups) == 0 {
		return incomingSpaces
	}
	seen := make(map[string]struct{}, len(incomingSpaces))
	for _, sp := range incomingSpaces {
		seen[sp.Group] = struct{}{}
	}
	var carried []assistantwire.FleetSpace
	for _, sp := range prevSpaces {
		if _, retained := retainedGroups[sp.Group]; !retained {
			continue
		}
		if _, dup := seen[sp.Group]; dup {
			continue
		}
		seen[sp.Group] = struct{}{}
		carried = append(carried, sp)
	}
	if len(carried) == 0 {
		return incomingSpaces
	}
	merged := make([]assistantwire.FleetSpace, 0, len(incomingSpaces)+len(carried))
	merged = append(merged, incomingSpaces...)
	merged = append(merged, carried...)
	slices.SortFunc(merged, func(a, b assistantwire.FleetSpace) int {
		return cmp.Or(strings.Compare(a.Key, b.Key), strings.Compare(a.Group, b.Group))
	})
	return merged
}

// KeepFleetMetadata updates a machine's reported muted sessions and space order,
// carrying forward metadata for rows retained across an incomplete merge while
// respecting current session pins, and reports whether the machine's space
// order changed.
func KeepFleetMetadata(
	retained *RetainedSpaces,
	mutedByMachine map[string][]string,
	spacesByMachine map[string][]assistantwire.FleetSpace,
	machine string,
	incoming, kept []proto.Session,
	muted []string,
	spaces []assistantwire.FleetSpace,
	pinnedSessions []string,
	incomplete bool,
) (map[string][]string, map[string][]assistantwire.FleetSpace, bool) {
	if incomplete {
		if retained != nil {
			retainedIDs, rows := collectRetainedRows(machine, incoming, kept)
			muted = mergeIncompleteMuted(muted, mutedByMachine[machine], retainedIDs)
			var priorCandidates []assistantwire.FleetSpace
			if prev, ok := retained.byMachine[machine]; ok {
				priorCandidates = prev.candidates
			}
			candidates := mergeCandidateSpaces(spacesByMachine[machine], priorCandidates, rows)
			if len(candidates) > 0 {
				if retained.byMachine == nil {
					retained.byMachine = make(map[string]retainedSpaceState)
				}
				state := retainedSpaceState{incoming: slices.Clone(spaces), candidates: candidates, rows: rows}
				retained.byMachine[machine] = state
				spaces = evaluateRetainedSpaces(machine, state, pinnedSessions)
			} else {
				delete(retained.byMachine, machine)
			}
		} else {
			muted, spaces = MergeIncompleteMetadata(machine, incoming, kept, muted, mutedByMachine[machine], spaces, spacesByMachine[machine], pinnedSessions)
		}
	} else if retained != nil {
		delete(retained.byMachine, machine)
	}
	changed := !slices.Equal(spacesByMachine[machine], spaces)
	if mutedByMachine == nil {
		mutedByMachine = map[string][]string{}
	}
	if spacesByMachine == nil {
		spacesByMachine = map[string][]assistantwire.FleetSpace{}
	}
	mutedByMachine[machine] = muted
	spacesByMachine[machine] = spaces
	return mutedByMachine, spacesByMachine, changed
}
