package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/lifecycleapi"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

type todoWriteResponse struct {
	Todo          *Todo                            `json:"todo,omitempty"`
	OK            bool                             `json:"ok,omitempty"`
	CloseWarnings []assistantwire.TodoCloseBlocker `json:"close_warnings,omitempty"`
	assistantwire.TodoWriteDelta
}

type todoWriteObservation struct {
	cfg    Settings
	now    time.Time
	ids    map[string]bool
	counts assistantwire.TodoBoardCounts
	// boardCounts is the FULL-board projection at obs.now (the same totals a GET stamps into its
	// count_revision). The window-scoped counts above drive the bounded delta; these fingerprint the
	// base revision so it names the complete snapshot the client applies the delta to.
	boardCounts assistantwire.TodoBoardCounts
	boardOK     bool
	writes      uint64
	valid       bool
}

// observeTodoWrite observes the rows whose board contribution a write can change. Moving a child includes both
// parents. Closing a prerequisite includes its direct dependents and their parents. Nothing reads the full board.
func (s *Service) observeTodoWrite(ctx context.Context, id, newParent string, completion bool) *todoWriteObservation {
	cfg, _ := s.settingsLastGood(ctx)
	obs := &todoWriteObservation{cfg: cfg, now: s.viewBook.Now(), writes: s.revision.Writes()}
	heads := map[string]bool{id: true}
	if newParent != "" {
		heads[newParent] = true
	}
	if completion {
		if st, ok := s.store().(interface {
			TodoBlockerDependents(context.Context, string) ([]string, error)
		}); ok {
			dependents, err := st.TodoBlockerDependents(ctx, id)
			if err != nil {
				return obs
			}
			for _, dep := range dependents {
				heads[dep] = true
			}
		}
	}
	obs.ids = s.todos.aroundIDs(heads)
	rows, p, err := s.projectTodoWriteWindow(ctx, obs)
	if err == nil && obs.writes == s.revision.Writes() {
		obs.counts = todoWriteCounts(rows, p)
		obs.valid = true
	}
	// The base revision names the full board at the observation clock, including clock-driven
	// reclassifications outside the write window (issue #18901). Best-effort: if the full
	// projection fails the reply omits the delta/revisions and the client refreshes.
	if boardCounts, berr := s.todoBoardCountsAt(ctx, obs.now, cfg); berr == nil {
		obs.boardCounts = boardCounts
		obs.boardOK = true
	}
	return obs
}

func (s *Service) projectTodoWriteWindow(ctx context.Context, obs *todoWriteObservation) ([]listedTodo, todoProjection, error) {
	rows, err := s.collectTodoRows(ctx, false, obs.ids, obs.cfg.Zone.Location())
	if err != nil {
		return nil, todoProjection{}, err
	}
	p := s.projectTodoRows(ctx, rows, obs.now, s.todoSupersededFor(rows, obs.now), obs.cfg, true)
	if p.taskListErr != nil {
		return nil, todoProjection{}, p.taskListErr
	}
	applyTodoProjection(rows, p)
	return rows, p, p.err
}

func (s *Service) todoWriteReply(ctx context.Context, id string, obs *todoWriteObservation, t *Todo) todoWriteResponse {
	out := todoWriteResponse{Todo: t.Told(ctx, s.taskRunLinks), OK: t == nil}
	if obs == nil {
		return out
	}
	if t == nil {
		out.Summary = &assistantwire.TodoWriteSummary{TodoID: wireids.TodoID(id), Deleted: true}
	}
	if obs.ids == nil {
		return out
	}
	writes := s.revision.Writes()
	rows, p, err := s.projectTodoWriteWindow(ctx, obs)
	if err != nil {
		return out
	}
	for _, row := range rows {
		if row.ID == id && t != nil {
			section, _ := classifyBoardSection(row)
			row.View.Rank = 0
			out.Summary = &assistantwire.TodoWriteSummary{TodoID: wireids.TodoID(id), Section: section, View: row.View, PrimaryWait: row.PrimaryWait}
			break
		}
	}
	// A raced snapshot still returns the successful write. Clients apply a count delta only to its named base.
	cfg, _ := s.settingsLastGood(ctx)
	if obs.valid && obs.boardOK && writes == obs.writes+1 && writes == s.revision.Writes() &&
		todoRevisionPrefsOf(cfg) == todoRevisionPrefsOf(obs.cfg) {
		delta := lifecycleapi.SubtractBoardCounts(todoWriteCounts(rows, p), obs.counts)
		out.Counts = &delta
		// The base revision names the full pre-write board at the observation clock (including clock-driven
		// reclassifications outside the write window); the count revision names the full post-write board at the
		// same clock. The delta itself remains the bounded window difference. If the post projection fails, omit
		// the revisions so the client takes its refresh fallback rather than applying a delta to an unnamed base.
		if postBoard, berr := s.todoBoardCountsAt(ctx, obs.now, cfg); berr == nil {
			out.BaseCountRevision = s.todoCountRevision(obs.writes, cfg, obs.boardCounts)
			out.CountRevision = s.todoCountRevision(writes, cfg, postBoard)
		} else {
			out.Counts = nil
		}
	}
	return out
}

func todoWriteCounts(rows []listedTodo, p todoProjection) assistantwire.TodoBoardCounts {
	sections := make(map[string]assistantwire.TodoBoardSectionKey, len(rows))
	byID := make(map[string]listedTodo, len(rows))
	for _, row := range rows {
		sections[row.ID], _ = classifyBoardSection(row)
		byID[row.ID] = row
	}
	counted := make(map[assistantwire.TodoBoardSectionKey]int, len(assistantwire.TodoBoardSectionKeys))
	for _, row := range rows {
		parent, has := byID[row.PartOf]
		if !has || !todoBoardCarried(row, parent, sections[parent.ID]) {
			counted[sections[row.ID]]++
		}
	}
	return boardCountsFromSections(counted, p.counts())
}

func subtractBoardCounts(a, b assistantwire.TodoBoardCounts) assistantwire.TodoBoardCounts {
	return lifecycleapi.SubtractBoardCounts(a, b)
}
