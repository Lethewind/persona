package fleetinventory

import (
	"sort"
	"sync"

	"github.com/nwverse/persona/server/internal/proto"
)

// TodoIndexSnapshot holds read-only todo indexes derived at one mutation generation.
// Callers must never mutate any returned map or slice.
type TodoIndexSnapshot struct {
	origins           map[string]string
	todoReviewers     map[[2]string]bool
	openOrFailedIDs   []string
	leaderByAgent     map[[2]string][]string
	closedByAgentSess map[string][]string
}

// Origins returns the read-only todo-id -> origin-conversation map.
func (s TodoIndexSnapshot) Origins() map[string]string { return s.origins }

// OpenOrFailedIDs returns the read-only slice of open or failed-start todo IDs.
func (s TodoIndexSnapshot) OpenOrFailedIDs() []string { return s.openOrFailedIDs }

// LeaderTodos returns the todo IDs whose agents include a sourceLeader entry on (machine, sid).
func (s TodoIndexSnapshot) LeaderTodos(machine, sid string) []string {
	return s.leaderByAgent[[2]string{machine, sid}]
}

// HasClosedAgentIndex reports whether any closed todo recorded an agent session.
func (s TodoIndexSnapshot) HasClosedAgentIndex() bool { return len(s.closedByAgentSess) > 0 }

// ClosedTodosForSession returns closed todo IDs that reference sessionID as an agent.
func (s TodoIndexSnapshot) ClosedTodosForSession(sessionID string) []string {
	return s.closedByAgentSess[sessionID]
}

// TodoIndexBuilder accumulates a TodoIndexSnapshot in a single streaming pass over todos.
type TodoIndexBuilder struct {
	snap TodoIndexSnapshot
}

// AddTodo records one todo's origin and open/failed membership into the snapshot.
func (b *TodoIndexBuilder) AddTodo(id, origin string, openOrFailed bool) {
	if origin != "" {
		if b.snap.origins == nil {
			b.snap.origins = map[string]string{}
		}
		b.snap.origins[id] = origin
	}
	if openOrFailed {
		b.snap.openOrFailedIDs = append(b.snap.openOrFailedIDs, id)
	}
}

// AddAgent records one todo agent into reviewer, leader, and closed-session indexes.
func (b *TodoIndexBuilder) AddAgent(todoID, machine, sid string, isReview, isLeader, closedMayHide bool) {
	if isReview {
		if b.snap.todoReviewers == nil {
			b.snap.todoReviewers = map[[2]string]bool{}
		}
		b.snap.todoReviewers[[2]string{machine, sid}] = true
	}
	if isLeader {
		if b.snap.leaderByAgent == nil {
			b.snap.leaderByAgent = map[[2]string][]string{}
		}
		k := [2]string{machine, sid}
		b.snap.leaderByAgent[k] = append(b.snap.leaderByAgent[k], todoID)
	}
	if closedMayHide && sid != "" {
		if b.snap.closedByAgentSess == nil {
			b.snap.closedByAgentSess = map[string][]string{}
		}
		b.snap.closedByAgentSess[sid] = append(b.snap.closedByAgentSess[sid], todoID)
	}
}

// Build finalizes the accumulated snapshot.
func (b *TodoIndexBuilder) Build() TodoIndexSnapshot { return b.snap }

// UpdateCrossEdges updates crossParents[machine] and its reverse index crossChildren, returning
// the newly added and detached parent machines.
func UpdateCrossEdges(crossParents, crossChildren *map[string]map[string]bool, machine string, nextParents map[string]bool) (added, detached []string) {
	old := (*crossParents)[machine]
	for pm := range old {
		if !nextParents[pm] {
			detached = append(detached, pm)
			if ch := (*crossChildren)[pm]; ch != nil {
				delete(ch, machine)
				if len(ch) == 0 {
					delete(*crossChildren, pm)
				}
			}
		}
	}
	if len(nextParents) == 0 {
		delete(*crossParents, machine)
		return added, detached
	}
	if *crossParents == nil {
		*crossParents = map[string]map[string]bool{}
	}
	if *crossChildren == nil {
		*crossChildren = map[string]map[string]bool{}
	}
	cp := make(map[string]bool, len(nextParents))
	for pm := range nextParents {
		if !old[pm] {
			added = append(added, pm)
		}
		cp[pm] = true
		if (*crossChildren)[pm] == nil {
			(*crossChildren)[pm] = map[string]bool{}
		}
		(*crossChildren)[pm][machine] = true
	}
	(*crossParents)[machine] = cp
	return added, detached
}

// CrossComponent returns the connected component of cross-machine-linked machines reachable from seeds.
func CrossComponent(crossParents, crossChildren map[string]map[string]bool, seeds ...string) map[string]bool {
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
		for pm := range crossParents[cur] {
			add(pm)
		}
		for cm := range crossChildren[cur] {
			add(cm)
		}
	}
	return seen
}

// DropRemovedFoldMachines removes machines where keep(m) is false from foldMeta, folds, and cross edges,
// returning remaining machines whose cross-machine parent or child edge was broken.
func DropRemovedFoldMachines(keep func(string) bool, foldMeta map[string][]Entry, folds map[string]Fold,
	crossParents, crossChildren map[string]map[string]bool) []string {
	var affected []string
	for m := range foldMeta {
		if keep(m) {
			continue
		}
		delete(foldMeta, m)
		delete(folds, m)
		for pm := range crossParents[m] {
			if ch := crossChildren[pm]; ch != nil {
				delete(ch, m)
				if len(ch) == 0 {
					delete(crossChildren, pm)
				}
			}
			affected = append(affected, pm)
		}
		delete(crossParents, m)
		for cm := range crossChildren[m] {
			if ps := crossParents[cm]; ps != nil {
				delete(ps, m)
				if len(ps) == 0 {
					delete(crossParents, cm)
				}
			}
			affected = append(affected, cm)
		}
		delete(crossChildren, m)
	}
	return affected
}

// TodoIndexCache memoizes todo-derived read-only snapshots keyed by todo mutation generation
// and (for reviewers) session-review revision. Generation zero bypasses caching so direct
// in-memory test fixtures stay immediately visible.
type TodoIndexCache struct {
	mu sync.RWMutex

	snapValid bool
	snapGen   uint64
	snap      TodoIndexSnapshot

	revValid       bool
	revTodoGen     uint64
	revSessionGen  uint64
	reviewers      map[[2]string]bool
	reviewersByMac map[string]map[string]bool
}

// Snapshot returns the cached TodoIndexSnapshot for gen, invoking withLock only on a cache miss.
func (c *TodoIndexCache) Snapshot(gen uint64, withLock func(func(curGen uint64, build func() TodoIndexSnapshot))) TodoIndexSnapshot {
	if gen != 0 {
		c.mu.RLock()
		if c.snapValid && c.snapGen == gen {
			s := c.snap
			c.mu.RUnlock()
			return s
		}
		c.mu.RUnlock()
	}
	var out TodoIndexSnapshot
	withLock(func(curGen uint64, build func() TodoIndexSnapshot) {
		out = c.SnapshotLocked(curGen, build)
	})
	return out
}

// SnapshotLocked returns the cached TodoIndexSnapshot for curGen while the caller already holds the todo read lock.
func (c *TodoIndexCache) SnapshotLocked(curGen uint64, build func() TodoIndexSnapshot) TodoIndexSnapshot {
	if curGen == 0 {
		return build()
	}
	c.mu.RLock()
	if c.snapValid && c.snapGen == curGen {
		s := c.snap
		c.mu.RUnlock()
		return s
	}
	c.mu.RUnlock()

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.snapValid && c.snapGen == curGen {
		return c.snap
	}
	out := build()
	c.snap = out
	c.snapGen = curGen
	c.snapValid = true
	return out
}

// Reviewers returns the read-only union of todo reviewers and session reviewers for (todoGen, reviewGen),
// invoking withLock only on a cache miss.
func (c *TodoIndexCache) Reviewers(todoGen, reviewGen uint64, reviewKeys map[[2]string]bool,
	withLock func(func(curGen uint64, build func() TodoIndexSnapshot))) map[[2]string]bool {
	if todoGen != 0 && reviewGen != 0 {
		c.mu.RLock()
		if c.revValid && c.revTodoGen == todoGen && c.revSessionGen == reviewGen {
			out := c.reviewers
			c.mu.RUnlock()
			return out
		}
		c.mu.RUnlock()
	}
	var out map[[2]string]bool
	withLock(func(curGen uint64, build func() TodoIndexSnapshot) {
		out = c.ReviewersLocked(curGen, reviewGen, reviewKeys, build)
	})
	return out
}

// ReviewersForMachine returns the read-only session-id set of reviewers on machine,
// invoking withLock only on a cache miss.
func (c *TodoIndexCache) ReviewersForMachine(todoGen, reviewGen uint64, machine string, reviewKeys map[[2]string]bool,
	withLock func(func(curGen uint64, build func() TodoIndexSnapshot))) map[string]bool {
	if todoGen != 0 && reviewGen != 0 {
		c.mu.RLock()
		if c.revValid && c.revTodoGen == todoGen && c.revSessionGen == reviewGen {
			out := c.reviewersByMac[machine]
			c.mu.RUnlock()
			return out
		}
		c.mu.RUnlock()
	}
	var out map[string]bool
	withLock(func(curGen uint64, build func() TodoIndexSnapshot) {
		_, byMac := c.reviewersPairLocked(curGen, reviewGen, reviewKeys, build)
		out = byMac[machine]
	})
	return out
}

// ReviewersLocked returns the read-only union of todo and session reviewers while the caller holds the todo read lock.
func (c *TodoIndexCache) ReviewersLocked(todoGen, reviewGen uint64, reviewKeys map[[2]string]bool,
	build func() TodoIndexSnapshot) map[[2]string]bool {
	all, _ := c.reviewersPairLocked(todoGen, reviewGen, reviewKeys, build)
	return all
}

func (c *TodoIndexCache) reviewersPairLocked(todoGen, reviewGen uint64, reviewKeys map[[2]string]bool,
	build func() TodoIndexSnapshot) (map[[2]string]bool, map[string]map[string]bool) {
	if todoGen != 0 && reviewGen != 0 {
		c.mu.RLock()
		if c.revValid && c.revTodoGen == todoGen && c.revSessionGen == reviewGen {
			all, byMac := c.reviewers, c.reviewersByMac
			c.mu.RUnlock()
			return all, byMac
		}
		c.mu.RUnlock()
	}
	snap := c.SnapshotLocked(todoGen, build)
	all, byMac := mergeReviewerSets(snap.todoReviewers, reviewKeys)
	if todoGen != 0 && reviewGen != 0 {
		c.mu.Lock()
		if c.revValid && c.revTodoGen == todoGen && c.revSessionGen == reviewGen {
			all, byMac = c.reviewers, c.reviewersByMac
			c.mu.Unlock()
			return all, byMac
		}
		c.reviewers = all
		c.reviewersByMac = byMac
		c.revTodoGen = todoGen
		c.revSessionGen = reviewGen
		c.revValid = true
		c.mu.Unlock()
	}
	return all, byMac
}

func mergeReviewerSets(todoReviewers, reviewKeys map[[2]string]bool) (map[[2]string]bool, map[string]map[string]bool) {
	if len(todoReviewers) == 0 && len(reviewKeys) == 0 {
		return nil, nil
	}
	var all map[[2]string]bool
	switch {
	case len(reviewKeys) == 0:
		all = todoReviewers
	case len(todoReviewers) == 0:
		all = reviewKeys
	default:
		all = make(map[[2]string]bool, len(todoReviewers)+len(reviewKeys))
		for k := range todoReviewers {
			all[k] = true
		}
		for k := range reviewKeys {
			all[k] = true
		}
	}
	byMac := make(map[string]map[string]bool)
	for k := range all {
		m := byMac[k[0]]
		if m == nil {
			m = map[string]bool{}
			byMac[k[0]] = m
		}
		m[k[1]] = true
	}
	return all, byMac
}

// AddHeldRows keeps held messages reachable when their Agent is absent from a complete node list.
// Caller holds the mutex protecting heldRows.
func AddHeldRows(heldRows *map[string]map[string]proto.Session, machine string, list []proto.Session,
	held map[string][]proto.UndeliveredMessage, snapshot func(proto.Session) proto.Session) []proto.Session {
	if len(held) == 0 {
		delete(*heldRows, machine)
		return list
	}
	previous := (*heldRows)[machine]
	next := make(map[string]proto.Session, len(held))
	listed := make(map[string]bool, len(list))
	for i := range list {
		sid := list[i].SessionID
		listed[sid] = true
		if len(held[sid]) > 0 {
			next[sid] = snapshot(list[i])
		}
	}
	missing := make([]string, 0, len(held))
	for sid, messages := range held {
		if len(messages) > 0 && !listed[sid] {
			missing = append(missing, sid)
		}
	}
	sort.Strings(missing)
	for _, sid := range missing {
		if row, ok := previous[sid]; ok {
			next[sid] = row
			list = append(list, snapshot(row))
		} else {
			list = append(list, proto.Session{MachineID: machine, SessionID: sid, Status: proto.StatusOffline})
		}
	}
	if len(next) == 0 {
		delete(*heldRows, machine)
	} else {
		if *heldRows == nil {
			*heldRows = map[string]map[string]proto.Session{}
		}
		(*heldRows)[machine] = next
	}
	return list
}

// ExpandDirectionTreeIDs computes the closed subset of todo IDs reachable from open/failed seeds
// through PartOf components, leader-agent references, failed-start superseding relations, and
// parked-interaction session peers. Unrelated historical closed todos are skipped.
func ExpandDirectionTreeIDs(seeds []string, neighbors func(id string, add func(string))) map[string]bool {
	selected := make(map[string]bool, len(seeds))
	queue := make([]string, 0, len(seeds))
	add := func(id string) {
		if id != "" && !selected[id] {
			selected[id] = true
			queue = append(queue, id)
		}
	}
	for _, id := range seeds {
		add(id)
	}
	for head := 0; head < len(queue); head++ {
		neighbors(queue[head], add)
	}
	return selected
}
