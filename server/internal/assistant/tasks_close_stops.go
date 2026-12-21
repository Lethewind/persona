package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/idleclose"
)

const taskCloseStopsKey = "assistant.completed_task_stops"

type taskCloseStopBook = idleclose.StopBook

func (a doneTaskAgent) stopKey() string { return a.todo + "/" + runtimeListID(a.machine, a.session) }

func sameTaskCompletion(a, b time.Time) bool { return idleclose.SameTaskCompletion(a, b) }

func (s *Service) loadTaskCloseStops(ctx context.Context) error {
	b := &s.taskCloseStops
	if b.Loaded() {
		return nil
	}
	completions := map[string]time.Time{}
	if st := s.store(); st != nil {
		ctx, cancel := context.WithTimeout(ctx, agentArchiveTimeout)
		defer cancel()
		if _, err := st.Setting(ctx, taskCloseStopsKey, &completions); err != nil {
			return err
		}
		// The archive also carries confirmed stops from before this setting existed.
		if s.agentArchives.snapshot.Load() == nil {
			if err := s.agentArchives.lock(ctx); err != nil {
				return err
			}
			err := s.loadAgentArchivesLocked(ctx)
			s.agentArchives.unlock()
			if err != nil {
				return err
			}
		}
	}
	b.SetLoaded(completions)
	return nil
}

func (s *Service) archivedStopAfterTaskDone(a doneTaskAgent) bool {
	defer s.agentArchives.snapshot.Read()()
	archives := s.agentArchives.snapshot.Load()
	return archives != nil && (*archives)[runtimeListID(a.machine, a.session)].ClosedAt.After(a.doneAt)
}

func (s *Service) saveTaskCloseStops(ctx context.Context) {
	b := &s.taskCloseStops
	if !b.Dirty() {
		return
	}
	if st := s.store(); st != nil {
		// Finish recording a confirmed stop even if this manager is shutting down.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), agentArchiveTimeout)
		defer cancel()
		if err := st.PutSetting(ctx, taskCloseStopsKey, b.Completions()); err != nil {
			s.logf("completed task agents: save stop evidence: %v", err)
			return // retry on the next pass
		}
	}
	b.ClearDirty()
}
