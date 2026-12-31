package assistant

import (
	"slices"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
)

// Membership indexes follow the same lock and write order as the to-do book.
type todoMembership map[string]map[string]struct{}

// indexTodoLocked records or removes the indexed facts of a to-do. The book lock is held.
func (b *todoBook) indexTodoLocked(t *Todo, add bool) {
	b.touched(t.ID)
	index := func(m *todoMembership, key string) {
		records.Membership((*map[string]map[string]struct{})(m), key, t.ID, add)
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
	return records.Neighbors(b.todos, t.ID, t.PartOf, b.childrenByTodo[t.ID])
}

func todoWorkIdentityKeys(t *Todo) []string {
	return projection.WorkIdentityKeys(projection.Facts{Title: t.Title, PRURL: t.PRURL})
}

func todoRelatedKeys(t *Todo) []string {
	return projection.RelatedKeys(projection.Facts{Title: t.Title, PlanID: t.PlanID, PRURL: t.PRURL})
}

// todoSupersededFor maps each superseded failed start in rows to its covering to-do's [id, title].
func (s *Service) todoSupersededFor(rows []listedTodo, now time.Time) map[string][2]string {
	if !slices.ContainsFunc(rows, func(r listedTodo) bool { return r.StartError != "" && !r.Cancelled() }) {
		return nil
	}
	candidates := make([]Todo, len(rows))
	for i := range rows {
		candidates[i] = rows[i].Todo
	}
	out := make(map[string][2]string)
	for _, group := range s.todos.supersededRelatedGroups(candidates) {
		facts := make([]projection.Facts, len(group))
		for i, row := range group {
			facts[i] = supersededFacts(row)
		}
		if target, ok := projection.SupersededTargetsWithSessionsAt(facts, now, s.nodeSession)[facts[0].ID]; ok {
			out[facts[0].ID] = target
		}
	}
	return out
}

func (b *todoBook) supersededRelatedGroups(candidates []Todo) [][]Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return todobook.SupersededRelatedGroups(b.todos, b.byWorkIdentity, b.closedByRelation, candidates)
}

// todoSuperseded reports whether failed start t is already covered by a related active or completed to-do.
func (s *Service) todoSuperseded(t Todo) bool {
	_, ok := s.todoSupersededFor([]listedTodo{{Todo: t}}, s.viewBook.Now())[t.ID]
	return ok
}
