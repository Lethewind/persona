package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/lifecycleapi"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/db"
)

func listTodoDecisions(ctx context.Context, s *Service, id string) ([]db.TodoDecisionRow, error) {
	return lifecycleapi.LiveDecisions(ctx, s.todoDB(), id, errNoDecisionStore)
}

func followUpSourceRows(s *Service, id string) ([]db.TodoSupervisionRow, bool) {
	received := s.investigationReceivedFindings(id)
	if len(received) == 0 {
		return nil, false
	}
	pids := make([]string, 0, len(received))
	for _, r := range received {
		pids = append(pids, r.ParentID)
	}
	missing := false
	sources := lifecycleapi.CollectUniqueSourceRows(pids, func(pid string) (db.TodoSupervisionRow, bool) {
		if p, ok := s.todoNow(pid); ok && p.Supervision != nil {
			return p.Supervision.row(p.ID), true
		}
		missing = true
		return db.TodoSupervisionRow{}, false
	})
	return sources, !missing && len(sources) > 0
}

func verifyOwnerCancelIntentScope(s *Service, childID string, d db.TodoDecisionRow) error {
	if !taskapp.HasOwnerCancelIntentPrefix(d) {
		return nil
	}
	sources, ok := followUpSourceRows(s, childID)
	if !ok {
		return taskapp.ErrOwnerCancelRecovery
	}
	return taskapp.VerifyOwnerCancelIntentScope(d, childID, sources)
}

// ownerCancellationDecision verifies an existing owner answer. The supervisor
// supplies the exact decision it interprets as cancelling this follow-up; notes
// and agent-created decisions cannot substitute for the owner's recorded choice.
func (s *Service) ownerCancellationDecision(ctx context.Context, t Todo, id string) (db.TodoDecisionRow, error) {
	rows, err := listTodoDecisions(ctx, s, t.ID)
	if err != nil {
		return db.TodoDecisionRow{}, err
	}
	if d, ok := taskapp.FindOwnerCancellationDecision(rows, t.ID, id, askDecisionPrefix, timeKeyLayout, t.CreatedAt, t.ReopenedAt,
		func(d db.TodoDecisionRow) bool { return s.verifiedChatCancellation(ctx, t, d) },
		func(d db.TodoDecisionRow) bool {
			ask, ok := s.accept.Ask(t.ID)
			return ok && taskapp.OwnerCancelAskMatches(ask.Conclusion, ask.Outcome, ask.AskedAt, ask.AcceptedAt,
				ask.ByDefault, ask.ByAssistant, ask.BySupervisor, ask.Superseded,
				ask.Chosen, ask.Response, string(ask.TextDelivery), ask.Recommend, ask.Reason, ask.Stale(taskFacts(t)), d)
		}); ok {
		if err := verifyOwnerCancelIntentScope(s, t.ID, d); err != nil {
			return db.TodoDecisionRow{}, err
		}
		return d, nil
	}
	return db.TodoDecisionRow{}, errors.New("owner_cancel_decision_id needs a current owner answer on this follow-up; an agent note or an unverified manual entry is not an owner cancellation")
}

func (s *Service) ownerAbandonedFollowUp(ctx context.Context, target Todo, f recordedFinding) bool {
	if d, ok := f.OwnerAbandonments[target.ID]; ok {
		rows, err := listTodoDecisions(ctx, s, target.ID)
		return err == nil && taskapp.OwnerAbandonedDecisionActive(d, rows, f.ReportedAt, target.ReopenedAt)
	}
	return false
}

// setDeletedFollowUpAbandonmentsLocked archives (mark=true) or clears (mark=false) owner abandonment markers under todos.writing and supervise.writeMu.
func setDeletedFollowUpAbandonmentsLocked(ctx context.Context, s *Service, child Todo, mark bool, parents ...string) ([]string, error) {
	if mark {
		for _, r := range s.investigationReceivedFindings(child.ID) {
			parents = append(parents, r.ParentID)
		}
	}
	load := func() ([]db.TodoDecisionRow, error) { return listTodoDecisions(ctx, s, child.ID) }
	return lifecycleapi.ArchiveDeletedFollowUpAbandonments(parents, func(pid string, now time.Time) (bool, error) {
		parentTodo, _ := s.todoNow(pid)
		var verifyErr error
		_, changed, err := s.updateSupervisionGuardedLockedAt(ctx, pid, now, nil, func(v *Supervision) bool {
			if v.Investigation == nil {
				return false
			}
			var mutated bool
			for i := range v.Investigation.Items {
				if f := &v.Investigation.Items[i]; slices.Contains(f.Disposition.followUpIDs(), child.ID) {
					did, aerr := taskapp.UpdateDeletedOwnerAbandonment(&f.DeletedAbandonments, child.ID, mark, f.OwnerAbandonments[child.ID], f.ReportedAt, child.ReopenedAt, findingActionMet(child.Supervision, f.Next) || followUpFact(s, parentTodo, child).CompletedMet(f.Next), load)
					if aerr != nil {
						verifyErr = aerr
						return false
					}
					mutated = mutated || did
				}
			}
			return mutated
		}, nil)
		return changed, cmp.Or(verifyErr, err)
	})
}

func (s *Service) recordFollowUpAbandonment(ctx context.Context, self string, t Todo, decisionID string) error {
	current, ok := s.todoNow(t.ID)
	if !ok || !s.canReviewLedger(ctx, self, current, current.Supervision) {
		return errors.New("only the follow-up's current supervisor may record owner cancellation")
	}
	t = current
	received := s.investigationReceivedFindings(t.ID)
	if len(received) == 0 {
		return errors.New("owner_cancel_decision_id applies to a received investigation follow-up")
	}
	if t.Cancelled() {
		var recorded db.TodoDecisionRow
		allRecorded := true
		for _, r := range received {
			existing := r.Finding.OwnerAbandonments[t.ID]
			if existing.ID == "" {
				allRecorded = false
				continue
			}
			if existing.ID != decisionID || !s.ownerAbandonedFollowUp(ctx, t, r.Finding) {
				return errors.New("the recorded owner cancellation no longer matches this follow-up")
			}
			recorded = existing
		}
		if allRecorded && recorded.ID == decisionID {
			if err := verifyOwnerCancelIntentScope(s, t.ID, recorded); err != nil {
				return err
			}
			return nil
		}
	}
	d, err := s.ownerCancellationDecision(ctx, t, decisionID)
	if err != nil {
		return err
	}
	takeoverParents := map[string]string{}
	for _, r := range received {
		parent, ok := s.todoNow(r.ParentID)
		if !ok {
			return fmt.Errorf("only the supervisor of source to-do %s may record owner abandonment", r.ParentID)
		}
		if !s.canReviewLedger(ctx, self, parent, parent.Supervision) && !(parent.DoneAt != nil && s.canReviewLedger(ctx, self, t, t.Supervision)) {
			sup, allowed := s.findingsTakeoverSupervisor(ctx, self, parent)
			if !allowed {
				return fmt.Errorf("only the supervisor of source to-do %s may record owner abandonment", r.ParentID)
			}
			takeoverParents[r.ParentID] = sup
		}
		if d.CreatedAt.Before(r.Finding.ReportedAt.Truncate(time.Microsecond)) {
			return errors.New("the owner decision predates the received finding")
		}
	}
	for _, r := range received {
		var changed bool
		takeoverSup := takeoverParents[r.ParentID]
		_, _, err := s.updateSupervisionGuarded(ctx, r.ParentID, func(parent Todo) bool {
			child, ok := s.todoNow(t.ID)
			if verifyOwnerCancelIntentScope(s, t.ID, d) != nil {
				return false
			}
			parentAllowed := s.canReviewLedger(ctx, self, parent, parent.Supervision) || parent.DoneAt != nil && s.canReviewLedger(ctx, self, child, child.Supervision) ||
				takeoverSup != "" && s.isMain(ctx, self) && parent.Supervision != nil && parent.Supervision.Supervisor == takeoverSup
			return ok && s.canReviewLedger(ctx, self, child, child.Supervision) && (child.ReopenedAt == nil || !d.CreatedAt.Before(child.ReopenedAt.Truncate(time.Microsecond))) && parentAllowed
		}, func(v *Supervision) bool {
			if v.Investigation == nil {
				return false
			}
			for i := range v.Investigation.Items {
				if f := &v.Investigation.Items[i]; f.ID == r.Finding.ID && f.ReportedAt.Equal(r.Finding.ReportedAt) && f.BindingVersion == r.Finding.BindingVersion && f.investigationFinding == r.Finding.investigationFinding && slices.Equal(f.Disposition.followUpIDs(), r.Finding.Disposition.followUpIDs()) {
					if f.OwnerAbandonments == nil {
						f.OwnerAbandonments = map[string]db.TodoDecisionRow{}
					}
					f.OwnerAbandonments[t.ID], changed = d, true
					delete(f.DeletedAbandonments, t.ID)
					return true
				}
			}
			return false
		})
		if err != nil {
			return err
		}
		if !changed {
			return errors.New("the source finding changed; read its current binding before cancelling")
		}
	}
	return nil
}

func recoverOwnerCancelTodo(ctx context.Context, s *Service, id, reason string, expectedVersion *int64, decisionID string, remove, checkManualClose bool) (Todo, error) {
	var staleChecked []TodoAgent
	var staleGone bool
	return lifecycleapi.RunOwnerCancelRecovery(ctx, s.store(), s.todoDB() != nil, id, reason, expectedVersion, decisionID, askDecisionPrefix, timeKeyLayout, remove, checkManualClose,
		func() (Todo, func(), func(context.Context) error, func(context.Context), func(context.Context), error) {
			if err := cmp.Or(s.ensureTodosLoaded(ctx), s.todos.warm(ctx, id)); err != nil {
				return Todo{}, nil, nil, nil, nil, err
			}
			cur, rel, com, rb, not, err := prepareOutsideCancel(ctx, s, id, remove)
			if err == nil && remove {
				staleChecked, staleGone = s.probeConfirmedStaleWorkers(ctx, cur)
			}
			return cur, rel, com, rb, not, err
		},
		func() (func(), func()) {
			s.todos.writing.Lock()
			s.supervise.writeMu.Lock()
			return s.supervise.writeMu.Unlock, s.todos.writing.Unlock
		},
		func() (Todo, int64, bool, bool, bool) {
			b, ok := s.todoNow(id)
			return b, b.StateRevision, b.isConcern(), b.DoneAt == nil, ok
		},
		func(base Todo) (string, bool, error) { return evalManualClose(ctx, s, id, base, false) },
		func(base Todo) error {
			if err := s.investigationParentDeleteError(ctx, base); err != nil {
				return err
			}
			if base.Supervision != nil && base.Supervision.Investigation != nil && base.Supervision.Investigation.Version != 0 {
				return s.investigationTransitionErrorWithProbe(ctx, base, base.Supervision, nil, staleChecked, staleGone)
			}
			return nil
		},
		func(base Todo) (db.TodoRow, *db.TodoSupervisionRow, []db.TodoDecisionRow, json.RawMessage, []db.TodoSupervisionRow, error) {
			decisions, err := listTodoDecisions(ctx, s, id)
			if err != nil {
				return db.TodoRow{}, nil, nil, nil, nil, err
			}
			ask, askOK := s.accept.Ask(id)
			askRaw, err := lifecycleapi.MarshalOptionalJSON(ask, askOK)
			if err != nil {
				return db.TodoRow{}, nil, nil, nil, nil, err
			}
			var childSup *db.TodoSupervisionRow
			if base.Supervision != nil {
				r := base.Supervision.row(id)
				childSup = &r
			}
			sources, ok := followUpSourceRows(s, id)
			if !ok {
				return db.TodoRow{}, nil, nil, nil, nil, db.ErrTodoSupervisionChanged
			}
			return todoRowOf(base), childSup, decisions, askRaw, sources, nil
		},
		func(cur Todo, row *db.TodoRow, updatedSources []db.TodoSupervisionRow, finalReason string, now time.Time, unlockSup, unlockWrite func()) (Todo, error) {
			mutatedIDs := make([]string, 0, len(updatedSources))
			s.todos.mu.Lock()
			for _, srcRow := range updatedSources {
				if parent := s.todos.todos[srcRow.TodoID]; parent != nil {
					next := supervisionFromRow(srcRow)
					// The audit projection predates the private assignment identity.
					if prior := parent.Supervision; prior != nil && prior.Supervisor == next.Supervisor && prior.SupervisorSource == next.SupervisorSource {
						next.transferID = prior.transferID
					}
					if s.todos.history.Cold(srcRow.TodoID) {
						s.todos.history.SetHandoff(srcRow.TodoID, next.handoffOnly())
					} else {
						if parent.Supervision != nil {
							next.Progress = ownCopy(parent.Supervision.Progress)
						}
						parent.Supervision = next
						parent.resetReopenedUserCheck(time.Time{})
					}
					mutatedIDs = append(mutatedIDs, srcRow.TodoID)
				}
			}
			if remove {
				goneSnap := evictDeletedTodoLocked(s, id)
				s.todos.unlockMutated(mutatedIDs...)
				unlockSup()
				s.deleteRolePipeline(ctx, id)
				unlockWrite()
				afterDeletedTodo(ctx, s, goneSnap, id, true)
				afterTodoRemoved(ctx, s, cur)
				return cur, nil
			}
			s.todos.unlockMutated(mutatedIDs...)
			wasOpen := false
			out, doneKeys, applied := s.setTodoRow(id, *row, func(live *Todo) bool { wasOpen = live.DoneAt == nil; return true })
			unlockSup()
			unlockWrite()
			s.todosChanged(ctx)
			finishCancelledTodo(ctx, s, cur, out, *row, finalReason, doneKeys, applied, wasOpen, now)
			return out, nil
		},
	)
}
