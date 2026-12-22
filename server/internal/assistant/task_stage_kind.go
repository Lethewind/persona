package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The kind of work a task's stage strip follows (#3380, #11590, docs/assistant/todos.md "Data model"): code is a change
// on its way to production, drawn as the six steps (plan → develop → review → merge → deploy → verified); general is
// anything else (research, a verification, an errand), whose status already says how it goes, so no strip is drawn.
// Evidence outranks words, and a doubt reads general: a strip drawn for work that changes no code stays on Develop for
// good, while a code task read as general only goes without a strip until its change shows up.

func taskStageKind(readonly bool, goal string, doneWhen []string, changed bool) string {
	return taskapp.TaskStageKind(readonly, goal, doneWhen, changed)
}

func changeSeen(text string) bool { return taskapp.ChangeSeen(text) }

// restage updates the stage kind from the current work mode and delivery evidence. mark supplies a start's
// read-only flag or a reply's change artifact. A repository binding gives execute work a code stage before it
// produces an artifact. Actual code delivery evidence also gives research or coordination work a stage.
func (s *Service) restage(ctx context.Context, id string, mark func(*todoStage)) {
	t, ok := s.todoNow(id)
	if !ok {
		return
	}
	b := &s.reports
	b.stageWriting.Lock()
	defer b.stageWriting.Unlock()
	brief, hasBrief := s.committedBriefOfTodo(id)
	var boundRepository bool
	var repoErr error
	if brief.WorkModeNow == assistantwire.WorkModeExecute {
		if st, ok := s.store().(todoRepositoryStore); ok {
			set, err := st.TodoRepositories(ctx, id)
			boundRepository, repoErr = err == nil && len(set.Repositories) > 0, err
			if err != nil {
				s.logf("task %s: repositories for stage kind: %v", id, err)
			}
		}
	}
	b.mu.Lock()
	if !s.loadStagesLocked(ctx) {
		b.mu.Unlock()
		s.logf("task %s: stage kind not kept: the stages could not be read", id)
		return
	}
	was := b.stages[id]
	cur := was
	if mark != nil {
		mark(&cur)
	}
	changedCode := cur.PR != "" || cur.Change
	switch {
	case changedCode, boundRepository:
		cur.Kind = "code"
	case brief.WorkModeNow == "":
		goal, criteria := brief.Goal, brief.Criteria
		if !hasBrief && t.Supervision != nil {
			criteria = t.Supervision.DoneWhen
		}
		cur.Kind = taskStageKind(cur.Readonly, firstNonEmpty(goal, t.Title), criteria, false)
	case repoErr == nil:
		cur.Kind = "general"
	}
	if cur.Kind == was.Kind && cur.Readonly == was.Readonly && cur.ReadonlyOrigin == was.ReadonlyOrigin &&
		cur.ReadonlyAt.Equal(was.ReadonlyAt) && cur.Change == was.Change {
		b.mu.Unlock()
		return
	}
	b.stages[id] = cur
	if err := s.putStages(ctx, b.stages); err != nil {
		s.logf("task %s: stage kind: %v", id, err)
	}
	b.mu.Unlock()
	if cur.Kind == was.Kind {
		return
	}
	s.todos.mu.Lock()
	if t := s.todos.todos[id]; t != nil {
		t.StageKind = cur.Kind
	}
	s.todos.mu.Unlock()
	s.todosChanged(ctx)
}

// stageDone: task t's work ended where its strip stands, with nothing left to deploy (#11590): it was closed as done
// (not cancelled, not a failed start), its strip is drawn (not general) and short of deploy, and nothing waits to ship:
// no delivery held at a PR, a merge or a switch, and with a PR only a delivery that says nothing ships. The apps end
// the strip with Done after the steps it went through. Work that went out keeps Deploy, or Verified once checked
// (#3240): acceptance alone is no check of a deployment.
func stageDone(t Todo) bool {
	at := stageIndex(t.Stage)
	if t.DoneAt == nil || t.Cancelled() || t.StartError != "" || t.StageKind == "general" || at < 0 || at >= stageIndex("deploy") {
		return false
	}
	if t.Delivery.held() {
		return false
	}
	return t.PRURL == "" || t.Delivery != nil && t.Delivery.State == deliveryNone
}
