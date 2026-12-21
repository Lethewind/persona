package assistant

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func (s *Service) reviewerHiddenFor(machine string) map[string]bool {
	var hidden map[string]bool
	for k := range s.reviewerSessions() {
		if k[0] == machine {
			if hidden == nil {
				hidden = map[string]bool{}
			}
			hidden[k[1]] = true
		}
	}
	return hidden
}

// foldSeedMachine builds lightweight fold entries for another machine that has not yet entered foldMeta (for instance
// when a cross-machine child arrives after its parent machine was already folded via the single-machine fast path).
func (s *Service) foldSeedMachine(machine string, opts ...inventoryOption) []fleetinventory.Entry {
	if !s.fleetOn() {
		return nil
	}
	raw, _ := s.nodeSessions(machine, nil, false)
	if len(raw) == 0 {
		return nil
	}
	rows := s.decorateInventory(machine, raw, false, opts...)
	if snap := s.agentArchives.snapshot.Load(); snap != nil {
		release := s.agentArchives.snapshot.Read()
		archiveread.MarkSessions(machine, rows, *snap, nil, 0)
		release()
	}
	for i := range rows {
		rows[i].SetHiddenByDirectory(s.hiddenByDirectory(machine, rows[i]))
	}
	return fleetinventory.Entries(rows, s.reviewerHiddenFor(machine))
}

// updateCrossEdgesLocked updates crossParents[machine] and its reverse index crossChildren, returning the sets
// of newly added and previously linked (detached) parent machines. Caller holds s.fleet.foldMu.
func (s *Service) updateCrossEdgesLocked(machine string, nextParents map[string]bool) (added, detached []string) {
	f := &s.fleet
	old := f.crossParents[machine]
	if len(old) > 0 {
		for pm := range old {
			if !nextParents[pm] {
				detached = append(detached, pm)
				if ch := f.crossChildren[pm]; ch != nil {
					delete(ch, machine)
					if len(ch) == 0 {
						delete(f.crossChildren, pm)
					}
				}
			}
		}
	}
	if len(nextParents) == 0 {
		delete(f.crossParents, machine)
	} else {
		if f.crossParents == nil {
			f.crossParents = map[string]map[string]bool{}
		}
		if f.crossChildren == nil {
			f.crossChildren = map[string]map[string]bool{}
		}
		cp := make(map[string]bool, len(nextParents))
		for pm := range nextParents {
			if !old[pm] {
				added = append(added, pm)
			}
			cp[pm] = true
			if f.crossChildren[pm] == nil {
				f.crossChildren[pm] = map[string]bool{}
			}
			f.crossChildren[pm][machine] = true
		}
		f.crossParents[machine] = cp
	}
	return added, detached
}

// crossComponentLocked returns the connected component of cross-machine-linked machines reachable from seeds.
// Caller holds s.fleet.foldMu.
func (s *Service) crossComponentLocked(seeds ...string) map[string]bool {
	f := &s.fleet
	seen := make(map[string]bool, len(seeds))
	queue := make([]string, 0, len(seeds))
	add := func(m string) {
		if m != "" && !seen[m] {
			seen[m] = true
			queue = append(queue, m)
		}
	}
	for _, m := range seeds {
		add(m)
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for pm := range f.crossParents[cur] {
			add(pm)
		}
		for cm := range f.crossChildren[cur] {
			add(cm)
		}
	}
	return seen
}

// dropRemovedFoldMachinesLocked removes machines confirmed absent from foldMeta/folds and returns
// the remaining machines whose cross-machine parent or child edge was broken by the removal.
// Caller holds s.fleet.foldMu.
func (s *Service) dropRemovedFoldMachinesLocked() []string {
	if s.devs == nil || len(s.fleet.foldMeta) == 0 {
		return nil
	}
	keep := s.devs.Has
	if d, ok := s.devs.(*logicalhistory.LogicalDevices); ok {
		keep = fleetinventory.FoldMachinePresence(d.Devices.Has, func() ([]db.LogicalConversation, error) {
			rows, _, err := s.logicalHistory().ReadLogicalIndex(true)
			return rows, err
		})
	}
	f := &s.fleet
	var affected []string
	for m := range f.foldMeta {
		if keep(m) {
			continue
		}
		delete(f.foldMeta, m)
		delete(f.folds, m)
		for pm := range f.crossParents[m] {
			if ch := f.crossChildren[pm]; ch != nil {
				delete(ch, m)
				if len(ch) == 0 {
					delete(f.crossChildren, pm)
				}
			}
			affected = append(affected, pm)
		}
		delete(f.crossParents, m)
		for cm := range f.crossChildren[m] {
			if ps := f.crossParents[cm]; ps != nil {
				delete(ps, m)
				if len(ps) == 0 {
					delete(f.crossParents, cm)
				}
			}
			affected = append(affected, cm)
		}
		delete(f.crossChildren, m)
	}
	return affected
}

// pruneRemovedFoldMachines drops any removed machine's cached cross-machine fold entries and republishes any
// remaining machine whose parent rollup or child fold changed as a result.
func (s *Service) pruneRemovedFoldMachines() {
	if !s.fleetOn() {
		return
	}
	s.fleet.foldMu.Lock()
	if len(s.fleet.foldMeta) == 0 {
		s.fleet.foldMu.Unlock()
		return
	}
	affected := s.dropRemovedFoldMachinesLocked()
	if len(affected) == 0 {
		s.fleet.foldMu.Unlock()
		return
	}
	comp := s.crossComponentLocked(affected...)
	sub := make(map[string][]fleetinventory.Entry, len(comp))
	for m := range comp {
		if rows, ok := s.fleet.foldMeta[m]; ok {
			sub[m] = rows
		}
	}
	recomputed := fleetinventory.FoldFleetEntries(sub)
	var changedOthers []string
	var cardChanged map[string]bool
	for m, next := range recomputed {
		prev := s.fleet.folds[m]
		s.fleet.folds[m] = next
		if !fleetinventory.SameRows(prev, next) {
			changedOthers = append(changedOthers, m)
		}
		if !fleetinventory.SamePlacement(prev, next) {
			if cardChanged == nil {
				cardChanged = map[string]bool{}
			}
			cardChanged[m] = true
		}
		if len(s.fleet.crossParents[m]) == 0 && len(s.fleet.crossChildren[m]) == 0 {
			delete(s.fleet.foldMeta, m)
		}
	}
	if len(s.fleet.foldMeta) == 0 {
		s.fleet.foldMeta = nil
	}
	s.fleet.foldMu.Unlock()
	s.notifyFoldDependents(changedOthers, cardChanged)
}

func (s *Service) hasPendingCardOn(machines map[string]bool) bool {
	if len(machines) == 0 {
		return false
	}
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	for _, p := range s.fleet.interactions {
		if !p.claimed && machines[p.ix.MachineID] {
			return true
		}
	}
	return false
}

func (s *Service) notifyFoldDependents(republish []string, cardMachines map[string]bool) {
	if !s.fleetOn() {
		return
	}
	for _, other := range republish {
		other := other
		go s.publishSessions(other)
	}
	if s.hasPendingCardOn(cardMachines) {
		go s.refreshPendingCards()
	}
}

// foldInventory folds machine's complete list: unrelated machines (neither hosting nor referenced by a cross-machine
// subagent) take the single-machine fleetinventory.FoldSessions fast path with zero cross-machine allocations. Participating
// machines fold only their connected cross-machine component, skip recomputation when fold-relevant fields are
// unchanged, prune removed machines, republish affected parent/child machines asynchronously, and refresh pending
// interaction cards whose folded target changed.
func (s *Service) foldInventory(machine string, list []proto.Session, opts ...inventoryOption) {
	s.foldInventoryWithRetained(machine, list, archiveread.Part{}, opts...)
}

// foldInventoryWithRetained folds list (which may exclude archived sessions under Hello.ArchivedApart) while
// keeping archived sessions in the per-machine subagent negative-cache retention set so alternating publish
// and live-refresh rounds do not evict archived entries.
func (s *Service) foldInventoryWithRetained(machine string, list []proto.Session, archived archiveread.Part, opts ...inventoryOption) {
	// Include remembered archive rows added after live inventory decoration, then prune negative
	// lookup cache entries against the machine's full visible + archived retention set.
	s.decorateSubagents(context.Background(), machine, list)
	s.pruneSubagentChecked(machine, list, archived)
	for i := range list {
		list[i].SetHiddenByDirectory(s.hiddenByDirectory(machine, list[i]))
	}
	hidden := s.reviewerHiddenFor(machine)
	crossRefs := fleetinventory.CrossParentMachines(machine, list)
	todoOrigins := s.todoOriginsByID()

	s.fleet.foldMu.Lock()
	participates := len(crossRefs) > 0 || len(s.fleet.crossParents[machine]) > 0 || len(s.fleet.crossChildren[machine]) > 0
	if !participates {
		s.fleet.foldMu.Unlock()
		f := fleetinventory.FoldSessionsWithTodos(list, hidden, todoOrigins)
		s.fleet.foldMu.Lock()
		// Recheck cross-machine membership under foldMu before storing the local fold so we never
		// overwrite a cross-machine child rollup attached concurrently while fleetinventory.FoldSessions ran.
		if len(s.fleet.crossParents[machine]) == 0 && len(s.fleet.crossChildren[machine]) == 0 {
			if s.fleet.folds == nil {
				s.fleet.folds = map[string]fleetinventory.Fold{}
			}
			prev := s.fleet.folds[machine]
			s.fleet.folds[machine] = f
			s.fleet.foldMu.Unlock()
			f.Apply(list)
			if !fleetinventory.SamePlacement(prev, f) && s.fleetOn() && s.hasPendingCardOn(map[string]bool{machine: true}) {
				go s.refreshPendingCards()
			}
			return
		}
		// Membership changed concurrently: stay on foldMu and continue into the cross-machine path.
	}
	var missing []string
	for pm := range crossRefs {
		if pm != machine && s.fleet.foldMeta[pm] == nil {
			missing = append(missing, pm)
		}
	}
	s.fleet.foldMu.Unlock()

	var seeded map[string][]fleetinventory.Entry
	if len(missing) > 0 {
		seeded = make(map[string][]fleetinventory.Entry, len(missing))
		for _, pm := range missing {
			if rows := s.foldSeedMachine(pm, opts...); rows != nil {
				seeded[pm] = rows
			}
		}
	}

	entries := fleetinventory.EntriesWithTodos(list, hidden, todoOrigins)
	s.fleet.foldMu.Lock()
	removedAffected := s.dropRemovedFoldMachinesLocked()
	if s.fleet.foldMeta == nil {
		s.fleet.foldMeta = map[string][]fleetinventory.Entry{}
	}
	seededAny := false
	for pm, rows := range seeded {
		if s.fleet.foldMeta[pm] == nil {
			s.fleet.foldMeta[pm] = rows
			seededAny = true
		}
	}
	prevEntries, hadEntries := s.fleet.foldMeta[machine]
	addedParents, detachedParents := s.updateCrossEdgesLocked(machine, crossRefs)
	s.fleet.foldMeta[machine] = entries

	// Short-circuit only when fold inputs, graph edges (added or detached), and fleet membership are unchanged.
	if hadEntries && !seededAny && len(removedAffected) == 0 && len(addedParents) == 0 && len(detachedParents) == 0 && slices.Equal(prevEntries, entries) {
		cur := s.fleet.folds[machine]
		s.fleet.foldMu.Unlock()
		cur.Apply(list)
		return
	}

	seeds := make([]string, 0, 1+len(detachedParents)+len(removedAffected))
	seeds = append(seeds, machine)
	seeds = append(seeds, detachedParents...)
	seeds = append(seeds, removedAffected...)
	comp := s.crossComponentLocked(seeds...)

	sub := make(map[string][]fleetinventory.Entry, len(comp))
	for m := range comp {
		if rows, ok := s.fleet.foldMeta[m]; ok {
			sub[m] = rows
		}
	}
	recomputed := fleetinventory.FoldFleetEntries(sub)
	if s.fleet.folds == nil {
		s.fleet.folds = map[string]fleetinventory.Fold{}
	}
	var changedOthers []string
	var cardChanged map[string]bool
	for m, next := range recomputed {
		prev := s.fleet.folds[m]
		s.fleet.folds[m] = next
		if m != machine && !fleetinventory.SameRows(prev, next) {
			changedOthers = append(changedOthers, m)
		}
		if !fleetinventory.SamePlacement(prev, next) {
			if cardChanged == nil {
				cardChanged = map[string]bool{}
			}
			cardChanged[m] = true
		}
		if len(s.fleet.crossParents[m]) == 0 && len(s.fleet.crossChildren[m]) == 0 {
			delete(s.fleet.foldMeta, m)
		}
	}
	if len(s.fleet.foldMeta) == 0 {
		s.fleet.foldMeta = nil
	}
	cur := recomputed[machine]
	s.fleet.foldMu.Unlock()
	cur.Apply(list)
	s.notifyFoldDependents(changedOthers, cardChanged)
}

// foldSubset puts on rows decorated without the rest of their machine's list what its last complete list folded them
// as: a single row pushed on its own keeps its folded_under, folded_under_machine_id, folded_as, folded_side and children.
func (s *Service) foldSubset(machine string, list []proto.Session) {
	s.fleet.foldMu.Lock()
	f := s.fleet.folds[machine]
	s.fleet.foldMu.Unlock()
	f.Apply(list)
}

// foldedUnder is the session machine's session sid folded under in its last complete list, why when it is no child
// (proto.FoldedAsWorker, proto.FoldedAsSide) and the side session it belongs to when it folds through one; "" for
// none.
func (s *Service) foldedUnder(machine, sid string) (under, as, side string) {
	_, under, as, side = s.foldedUnderWithMachine(machine, sid)
	return under, as, side
}

// foldedUnderWithMachine is foldedUnder plus the cross-machine parent machine ID ("" when same machine or none).
func (s *Service) foldedUnderWithMachine(machine, sid string) (underMachine, under, as, side string) {
	s.fleet.foldMu.Lock()
	defer s.fleet.foldMu.Unlock()
	f := s.fleet.folds[machine]
	return f.Placement(sid)
}
