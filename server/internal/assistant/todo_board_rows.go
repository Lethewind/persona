package assistant

import (
	"strings"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/workspace"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The board projection's root side (#15774): the section constants, the options a board read passes, the section a
// listed to-do files under, its effective direction, and the listed rows as the board's projection reads them. The
// projection itself is task/workspace's; the functions below keep the names the rest of the root calls it by.

const (
	boardSectionNeedsYou      = assistantwire.TodoBoardSectionKeyNeedsYou
	boardSectionCanWait       = assistantwire.TodoBoardSectionKeyCanWait
	boardSectionInProgress    = assistantwire.TodoBoardSectionKeyInProgress
	boardSectionPendingReview = assistantwire.TodoBoardSectionKeyPendingReview
	boardSectionWaiting       = assistantwire.TodoBoardSectionKeyWaiting
	boardSectionTodo          = assistantwire.TodoBoardSectionKeyTodo
	boardSectionSomeday       = assistantwire.TodoBoardSectionKeySomeday
	boardSectionDone          = assistantwire.TodoBoardSectionKeyDone
	boardSectionCancelled     = assistantwire.TodoBoardSectionKeyCancelled
)

type todoBoardOptions struct {
	foldChildren        bool
	includeOpenChildren bool
	listCounts          *assistantwire.TodoCounts // Legacy rollup. When nil, count all tasks in their own buckets.
}

// buildTodoBoardProjectionWithOptions deterministically computes the complete server-owned board projection tree
// for GET /api/v1/todos under todos_v2=true from the projected rows and their list counts.
func buildTodoBoardProjectionWithOptions(items []listedTodo, directions map[string]string, foldChildren bool, listCounts assistantwire.TodoCounts) *assistantwire.TodoBoardProjection {
	return workspace.Project(listedBoardRows(items), directions, foldChildren, false, &listCounts)
}

func boardCountsFromSections(sections map[assistantwire.TodoBoardSectionKey]int, list assistantwire.TodoCounts) assistantwire.TodoBoardCounts {
	return workspace.SectionCounts(sections, list)
}

func todoBoardCarried(row, parent listedTodo, parentSection assistantwire.TodoBoardSectionKey) bool {
	return workspace.Carried(listedBoardRow{&row}, listedBoardRow{&parent}, parentSection)
}

func isBoardOpenSection(section assistantwire.TodoBoardSectionKey) bool {
	return workspace.OpenSection(section)
}

// classifyBoardSection maps a listedTodo to a board section and a deterministic
// sub-section priority, respecting the server-computed todo_view when present.
func classifyBoardSection(t listedTodo) (section assistantwire.TodoBoardSectionKey, subOrder int) {
	reviewPending := t.Supervision != nil && t.Supervision.State == todobook.ReviewPending
	if sec, sub, ok := workspace.ClassifyViewSection(t.stateSection, t.View, t.Cancelled(), reviewPending); ok {
		return sec, sub
	}
	activeAgent := false
	for _, a := range t.Agents {
		if a.ReleasedAt == nil && a.DismissedAt == nil {
			activeAgent = true
			break
		}
	}
	needsUser := t.StartError != "" || t.Ask != nil || (t.Supervision != nil && t.Supervision.State == todobook.ReviewNeedsUser)
	waiting := (t.Supervision != nil && t.Supervision.State == todobook.ReviewParked) || t.Wait != nil || repoGateOpenNonDraftPR(t.RepoGate)
	return workspace.ClassifyFallbackSection(t.Cancelled(), t.ClosedForGood(), t.SomedayUntil != nil, needsUser, reviewPending, waiting, activeAgent)
}

// populateTodoEffectiveDirections attaches read-only effective_direction_id and
// effective_direction_name onto each listedTodo in items. Callers must invoke this only when
// todos_v2 is enabled.
func (s *Service) populateTodoEffectiveDirections(items []listedTodo, directions map[string]string) {
	if len(items) == 0 {
		return
	}
	resolved := s.directionOwners(items, true).resolveEffectiveDirections(items, directions)
	for i := range items {
		dirID := resolved[items[i].ID]
		items[i].EffectiveDirectionID = dirID
		items[i].EffectiveDirectionName = strings.TrimSpace(directions[dirID])
	}
}

// resolveEffectiveDirections is each of items' effective direction, by to-do id (workspace.EffectiveDirections).
func (tb *treeBuild) resolveEffectiveDirections(items []listedTodo, directions map[string]string) map[string]string {
	rows := make([]workspace.DirectionRow, len(items))
	for i := range items {
		rows[i] = listedDirectionRow{tb, &items[i]}
	}
	return workspace.EffectiveDirections(rows, directions)
}

func listedBoardRows(items []listedTodo) []workspace.Row {
	rows := make([]workspace.Row, len(items))
	for i := range items {
		rows[i] = listedBoardRow{&items[i]}
	}
	return rows
}

// listedBoardRow is a listed to-do as the board's projection reads it (workspace.Row).
type listedBoardRow struct{ t *listedTodo }

func (r listedBoardRow) ID() string     { return r.t.ID }
func (r listedBoardRow) PartOf() string { return r.t.PartOf }
func (r listedBoardRow) Section() (assistantwire.TodoBoardSectionKey, int) {
	return classifyBoardSection(*r.t)
}
func (r listedBoardRow) Stated() bool                     { return r.t.stateSection != "" }
func (r listedBoardRow) View() *assistantwire.TodoSummary { return r.t.View }
func (r listedBoardRow) Quiet() bool                      { return r.t.Quiet }
func (r listedBoardRow) ItemType() string {
	if itemType := strings.TrimSpace(r.t.ItemType); itemType != "" {
		return itemType
	}
	return todobook.EffectiveItemType(r.t.Todo, false)
}
func (r listedBoardRow) Direction() string                             { return r.t.EffectiveDirectionID }
func (r listedBoardRow) DirectionName() string                         { return r.t.EffectiveDirectionName }
func (r listedBoardRow) Project() string                               { return r.t.Project }
func (r listedBoardRow) ChildSummary() *assistantwire.TodoChildSummary { return r.t.ChildSummary }
func (r listedBoardRow) ParentTitle() string                           { return r.t.ParentTitle }
func (r listedBoardRow) CreatedAt() time.Time                          { return r.t.CreatedAt }
func (r listedBoardRow) Carriable() bool {
	return workspace.ViewCarriedByParent(r.t.PartOf, r.t.ID, true, false, false, isOutsideDecisionTodo(r.t.ID))
}

// listedDirectionRow is a listed to-do as its effective direction is resolved (workspace.DirectionRow), its owner as tb
// reads it.
type listedDirectionRow struct {
	tb *treeBuild
	t  *listedTodo
}

func (r listedDirectionRow) ID() string            { return r.t.ID }
func (r listedDirectionRow) PartOf() string        { return r.t.PartOf }
func (r listedDirectionRow) OwnDirection() string  { return r.t.DirectionID }
func (r listedDirectionRow) DirectionStored() bool { return r.t.DirectionStored }
func (r listedDirectionRow) Owner() string         { return r.tb.taskOwner(r.t.Todo) }
func (r listedDirectionRow) Origin() string        { return r.t.Origin }
