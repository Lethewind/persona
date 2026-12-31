package assistant

import (
	"context"
	"fmt"
	"strings"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// directionUnassignedTodos lists the to-dos a direction's leader still has to hand out, as prompt rows. The schedule
// asks for it when a recurring task runs from the leader's own session; the direction owner keeps the tree and
// effective-direction resolution.
func (s *Service) directionUnassignedTodos(ctx context.Context, lead string) string {
	d, _, loaded := s.directions().Snapshot(ctx, lead)
	if !loaded || d.EndedAt != nil || d.Outside != nil || s.ensureTodosLoaded(ctx) != nil {
		return ""
	}
	all := s.treeTodos()
	owners := s.directionOwners(all, true)
	cfg := s.settings(ctx)
	owners.effectiveDirs = owners.resolveEffectiveDirections(all, s.todoDirectionLabels(ctx, cfg))
	l := s.lang(ctx)
	var rows []string
	remaining := 0
	for _, t := range all {
		if owners.effectiveDirs[t.ID] != lead || t.DoneAt != nil || t.Cancelled() || t.DueAt != nil ||
			t.DueDate != "" || t.SomedayUntil != nil || t.Responsible != nil || todobook.TodoHasActiveAgent(t.Todo) {
			continue
		}
		// What the lead marked as waiting, and personal items, are not work to hand out: autopull leaves them too
		// (todobook.AutopullStructurallyReady). The stored item type is read: the listed one is filled only for the API.
		if strings.TrimSpace(t.WaitingKind) != "" || strings.TrimSpace(t.WaitingOn) != "" || t.Todo.ItemType == db.ItemTypePersonal {
			continue
		}
		if len(rows) == 20 {
			remaining++
			continue
		}
		rows = append(rows, fmt.Sprintf("- %s (%s)", clip(oneLine(t.Title), 120), t.ID))
	}
	if len(rows) == 0 {
		return ""
	}
	if remaining != 0 {
		rows = append(rows, i18n.T(l, "assistant-reports.direction_unassigned_more", i18n.Args{"count": remaining}))
	}
	return i18n.T(l, "assistant-reports.direction_unassigned") + "\n" + strings.Join(rows, "\n")
}
