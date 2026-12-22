package assistant

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
)

// Membership indexes follow the same lock and write order as the to-do book.
type todoMembership map[string]map[string]struct{}

func (m *todoMembership) add(key, id string) {
	if *m == nil {
		*m = make(todoMembership)
	}
	if (*m)[key] == nil {
		(*m)[key] = make(map[string]struct{})
	}
	(*m)[key][id] = struct{}{}
}

func (m todoMembership) remove(key, id string) {
	delete(m[key], id)
	if len(m[key]) == 0 {
		delete(m, key)
	}
}

// indexTodoLocked records or removes the indexed facts of a to-do. The book lock is held.
func (b *todoBook) indexTodoLocked(t *Todo, add bool) {
	b.gen.Add(1)
	index := func(m *todoMembership, key string) {
		if add {
			m.add(key, t.ID)
		} else {
			m.remove(key, t.ID)
		}
	}
	if t.PartOf != "" && t.PartOf != t.ID {
		index(&b.childrenByTodo, t.PartOf)
	}
	for _, key := range todoWorkIdentityKeys(t) {
		index(&b.byWorkIdentity, key)
	}
	if t.DoneAt != nil {
		for _, key := range todoRelatedKeys(t) {
			index(&b.closedByRelation, key)
		}
	}
}

// todoNeighborIDsLocked selects the row, its known parent and its immediate children.
func (b *todoBook) todoNeighborIDsLocked(t *Todo) map[string]bool {
	ids := map[string]bool{t.ID: true}
	for child := range b.childrenByTodo[t.ID] {
		ids[child] = true
	}
	if t.PartOf != "" && b.todos[t.PartOf] != nil {
		ids[t.PartOf] = true
	}
	return ids
}

func todoWorkIdentityKeys(t *Todo) []string {
	return projection.WorkIdentityKeys(projection.Facts{Title: t.Title, PRURL: t.PRURL})
}

func todoRelatedKeys(t *Todo) []string {
	return projection.RelatedKeys(projection.Facts{Title: t.Title, PlanID: t.PlanID, PRURL: t.PRURL})
}

// todoSupersededFor maps each superseded failed start in rows to its covering to-do's [id, title].
func (s *Service) todoSupersededFor(rows []listedTodo, now time.Time) map[string][2]string {
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	out := make(map[string][2]string)
	for i := range rows {
		if row := &rows[i]; row.StartError != "" && !row.Cancelled() {
			if target, ok := s.todos.supersededTargetLocked(&row.Todo, now); ok {
				out[row.ID] = target
			}
		}
	}
	return out
}

func (b *todoBook) collectRelatedLocked(t *Todo, visit func(*Todo)) {
	added := map[string]bool{t.ID: true}
	collect := func(idx todoMembership, keysOf func(*Todo) []string) {
		seen, visited := make(map[string]bool), map[string]bool{t.ID: true}
		for keys := keysOf(t); len(keys) > 0; {
			key := keys[len(keys)-1]
			keys = keys[:len(keys)-1]
			if seen[key] {
				continue
			}
			seen[key] = true
			for id := range idx[key] {
				if visited[id] {
					continue
				}
				visited[id] = true
				if rel := b.todos[id]; rel != nil {
					if !added[id] {
						added[id] = true
						visit(rel)
					}
					keys = append(keys, keysOf(rel)...)
				}
			}
		}
	}
	collect(b.byWorkIdentity, todoWorkIdentityKeys)
	if t.DoneAt != nil {
		collect(b.closedByRelation, todoRelatedKeys)
	}
}

func (b *todoBook) supersededTargetLocked(t *Todo, now time.Time) ([2]string, bool) {
	facts := []projection.Facts{supersededFacts(*t)}
	b.collectRelatedLocked(t, func(rel *Todo) { facts = append(facts, supersededFacts(*rel)) })
	target, ok := projection.SupersededTargetsAt(facts, now)[t.ID]
	return target, ok
}
