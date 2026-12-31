package mainchat

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/entrysources"
	"github.com/nwverse/persona/server/internal/assistant/matter/truth"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/lifecycleapi"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// RollingState narrows the owner's visible records to one main conversation.
// It lives for one handoff or checkpoint and holds no references to the sources.
type RollingState struct {
	machine, sid string
	now          time.Time
	owned        map[string]bool
	preview      truth.MainState
}

// Supervision alone is not proof that Main owns a task. A conflicting
// conversation, bound thread or space link excludes the whole record.
func mainStateTodo(t book.Todo, sid string) bool {
	return t.Origin == sid && t.ID != "" && !askround.IsAskTodo(t.ID) && !t.Cancelled() &&
		(t.ConversationID == "" || t.ConversationID == sid) && (t.LedBy() == "" || t.LedBy() == sid) &&
		t.DirectionID == "" && len(t.Spaces) == 0 && t.Thread == nil && t.Source == nil
}

func NewRollingState(machine, sid string, now time.Time, todos []book.Todo) *RollingState {
	var state truth.MainState
	owned := map[string]bool{}
	for _, t := range todos {
		if !mainStateTodo(t, sid) {
			continue
		}
		owned[t.ID] = true
		if t.DoneAt != nil {
			continue
		}
		if t.IsConcern() {
			state.Concern(t.UpdatedAt, t.ID, t.Title)
		} else {
			phase := cmp.Or(string(t.Phase), t.Stage)
			if phase == "" && t.Supervision != nil {
				phase = t.Supervision.State
			}
			if phase != "" {
				state.Today(now, t.UpdatedAt, t.ID, phase+" - "+t.Title)
			}
		}
	}
	return &RollingState{machine: machine, sid: sid, now: now, owned: owned, preview: state}
}

// ReadDecisions is for handoff only. Recovery already has the relevant rows.
func (s *RollingState) ReadDecisions(ctx context.Context, store interface {
	ListTodoDecisions(context.Context, string, bool) ([]db.TodoDecisionRow, error)
}) {
	ids := make([]string, 0, len(s.owned))
	for id := range s.owned {
		ids = append(ids, id)
	}
	rows, err := lifecycleapi.BatchListDecisions(ctx, store, ids)
	if err == nil {
		for _, id := range ids {
			s.Decisions(rows[id])
		}
	}
}

func (s *RollingState) Decisions(decisions []db.TodoDecisionRow) {
	since := s.now.AddDate(0, 0, -7)
	for _, r := range decisions {
		if !s.owned[r.TodoID] || r.SupersededBy != "" || r.CreatedAt.Before(since) || r.CreatedAt.After(s.now) ||
			(r.Source != db.DecisionCard && r.Source != db.DecisionManual) ||
			(r.SourceSession != "" && r.SourceSession != s.sid) || (r.SourceMachine != "" && r.SourceMachine != s.machine) {
			continue
		}
		s.preview.Decision(r.CreatedAt, r.ID, r.Choice)
	}
}

func (s *RollingState) Ledger(entries []proto.AssistantEntry, sensitive []string) {
	since := s.now.AddDate(0, 0, -7)
	for _, e := range entries {
		if e.Source.Session != s.sid || e.Source.Machine != s.machine || e.OriginSpace != "" || e.Scope.Personal ||
			e.Scope.Executor != "assistant" && e.Scope.Executor != "any" ||
			slices.Contains(sensitive, string(e.ID)) || len(e.Category) != 0 || len(e.Scope.Project) != 0 ||
			len(e.Scope.Machine) > 0 && !slices.Contains(e.Scope.Machine, s.machine) || entrysources.DecisionDirection(e) != "" || len(e.RelayedVia) != 0 ||
			e.At.Before(since) || e.At.After(s.now) {
			continue
		}
		if id := entrysources.DecisionTodo(e); id != "" && !s.owned[id] {
			continue
		}
		s.preview.Decision(e.At, string(e.ID), entrysources.DecisionText(e))
	}
}

func (s *RollingState) Workflows(workflows []proto.Workflow) {
	for _, w := range workflows {
		if w.Running && w.Name != "" {
			s.preview.Today(s.now, w.StartedAt, w.RunID.String(), cmp.Or(w.Phase.String(), "running")+" - "+w.Name)
		}
	}
}

func (s *RollingState) Followups(tasks []schedule.Task) {
	now := s.now
	for _, task := range tasks {
		if task.MachineID != s.machine || task.SessionID != s.sid || !task.ContinuesSource() || task.Space != "" ||
			task.Visitor || task.DMVisitor != "" || task.Internal || task.Owner != nil || task.Delivery != nil ||
			task.WorkoutID != "" || task.Cwd != "" || task.ExecutionMachineID != "" && task.ExecutionMachineID != s.machine ||
			task.Mode != "" && task.Mode != proto.TaskModeAgent ||
			task.TodoID != "" && !s.owned[task.TodoID] || !task.NextRunActive(now, now.Location(), false) {
			continue
		}
		if task.Repeat == schedule.RepeatOnce || task.Repeat == schedule.RepeatInterval {
			s.preview.Followup(task.At.In(now.Location()), task.ID, task.Title)
		}
		if note := task.StateNote; note != nil {
			s.preview.Today(now, note.UpdatedAt, task.ID, note.Text)
		}
	}
}

func (s *RollingState) Summary() string {
	return segmentrotate.SanitizeText(s.preview.Summary())
}
