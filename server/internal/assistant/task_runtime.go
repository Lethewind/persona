package assistant

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

var errRuntimeDeliveryAssociation = taskapp.ErrDeliveryAssociation

const unobservedExternalWait = 2 * time.Hour

func waitsForSupervisor(t Todo, w *assistantwire.TaskWaitState) bool {
	sup := ""
	if t.Supervision != nil {
		sup = t.Supervision.Supervisor
	}
	return taskapp.WaitsForSupervisor(sup, w, schedule.ParkPathSegments)
}

func runtimeWaitPR(ref string) (string, bool) { return taskapp.RuntimeWaitPR(ref) }

// Bound PRs and GitHub issues have an existing provider observation path.
func runtimeWaitSource(t Todo, w *assistantwire.TaskWaitState) string {
	ref, _ := runtimeWaitPR(w.Target.Ref)
	for _, u := range polledPRs(t) {
		if sameReplyPR(u, ref) {
			return u
		}
	}
	return githubIssueURL(w.Target.Ref)
}

func (t Todo) hasTaskRuntime() bool { return t.Phase != "" || t.WaitState != nil }

func isObservedRuntimeWait(t Todo, wait *assistantwire.TaskWaitState, observedFlag bool) bool {
	return observedFlag || wait != nil && wait.WaitingOn == assistantwire.WaitExternal &&
		(runtimeWaitSource(t, wait) != "" || runtimeDeploymentWait(wait) != nil)
}

func (st todoStage) hasTaskRuntime() bool { return st.Phase != "" || st.WaitState != nil }

func (st todoStage) applyRuntime(t *Todo) {
	t.Phase, t.WaitState, t.runtimeAt = st.Phase, st.WaitState, st.RuntimeAt
	t.runtimeObservedWait, t.runtimeBlock = st.ObservedWait, st.BlockedReport
	t.mergeTrain = st.MergeTrain
}

func sameTaskRuntime(a, b Todo) bool {
	return a.Phase == b.Phase && a.runtimeObservedWait == b.runtimeObservedWait &&
		a.runtimeAt.Equal(b.runtimeAt) && taskapp.SameTaskWait(a.WaitState, b.WaitState) && sameRuntimeBlock(a.runtimeBlock, b.runtimeBlock)
}

func taskRuntimeWork(t Todo, lang i18n.Lang) *proto.WorkState {
	return taskapp.TaskRuntimeWork(t.Phase, t.WaitState, lang)
}

func (s *Service) recordTaskRuntimeReport(ctx context.Context, t Todo, machine, session, kind string,
	phase assistantwire.TaskPhase, wait *assistantwire.TaskWaitState, deliveryPR string, block *taskRuntimeBlock, at time.Time) error {
	// Goal continuations can keep a wait at turn start. A primary agent reporting
	// resumed or finished work supersedes its declaration, not a provider's wait.
	if phase == "" && wait == nil && t.Phase == assistantwire.TaskPhaseWaiting &&
		!isObservedRuntimeWait(t, t.WaitState, t.runtimeObservedWait) && !s.isSpawnedSubagentWithActivePrimary(t, machine, session) {
		switch kind {
		case upReportProgress:
			phase = assistantwire.TaskPhaseWorking
		case upReportDone:
			phase = assistantwire.TaskPhaseDone
		}
	}
	if phase == "" && deliveryPR == "" && block == nil && t.hasTaskRuntime() {
		return nil
	}
	var initial assistantwire.TaskPhase
	if phase == "" {
		brief, _ := s.committedBriefOfTodo(t.ID)
		if deliveryPR != "" || brief.WorkModeNow.Valid() {
			switch kind {
			case upReportProgress, upReportQuestion, upReportBlocked:
				initial = assistantwire.TaskPhaseWorking
			case upReportDone:
				initial = assistantwire.TaskPhaseDone
			}
		}
		if initial == "" && block == nil {
			return nil
		}
	}
	var pr string
	if deliveryPR != "" {
		var err error
		pr, err = s.reportedRuntimeDeliveryPR(ctx, t, machine, session, deliveryPR)
		if err != nil {
			return err
		}
	}
	in, err := s.runtimeInputs(ctx, t.ID)
	if err != nil {
		return err
	}
	changed, err := s.updateTaskRuntime(ctx, t.ID, func(current Todo, st *todoStage) (bool, error) {
		if linked := taskRepositoryAgentLinkedAt(t, machine, session); linked.IsZero() ||
			!taskRepositoryAgentLinkedAt(current, machine, session).Equal(linked) ||
			current.ReopenedAt != nil && at.Before(*current.ReopenedAt) || at.Before(st.RuntimeAt) {
			return false, errors.New("the task changed while recording the report")
		}
		wasStructured := st.hasTaskRuntime()
		if block != nil || phase != "" {
			if old := st.BlockedReport; block != nil && old != nil && block.sameWait(*old) {
				block.Since = old.Since
				if !block.Due.IsZero() && !old.Due.IsZero() && (wait == nil || wait.Until.IsZero()) {
					block.Due = old.Due
				}
			}
			st.BlockedReport = block
		}
		if phase != "" || !wasStructured && initial != "" {
			p := phase
			if p == "" {
				p = initial
			}
			if block != nil && block.Recheck && wait != nil && wait.Until.IsZero() {
				wait.Until = block.Due
			}
			if wait != nil && wait.WaitingOn == assistantwire.WaitExternal && wait.Until.IsZero() && runtimeWaitSource(current, wait) == "" && runtimeDeploymentWait(wait) == nil && !sameReplyPR(pr, wait.Target.Ref) {
				wait.Until = at.Add(unobservedExternalWait).UTC()
				if old := st.WaitState; old != nil && old.WaitingOn == wait.WaitingOn && old.Target.Ref == wait.Target.Ref {
					if !old.Until.IsZero() {
						wait.Until = old.Until
					} else if !st.RuntimeAt.IsZero() {
						wait.Until = st.RuntimeAt.Add(unobservedExternalWait).UTC()
					}
				}
			}
			if p != assistantwire.TaskPhaseWaiting || wait != nil {
				st.WaitState, st.ObservedWait = wait, false
			}
			st.Phase = p
			st.advanceRuntimeStage()
		} else if pr == "" && block == nil {
			return false, nil
		}
		st.RuntimeAt = at.UTC()
		st.bindPR(pr)
		st.refreshRuntimeFromProviders(at, in, "")
		return true, nil
	})
	if err == nil && changed && wait != nil && (wait.WaitingOn == assistantwire.WaitExternal || wait.WaitingOn == assistantwire.WaitDate) {
		s.retryCloseoutBackfill(t.ID)
	}
	return err
}

// An explicit PR can name a stored delivery link or a PR whose ownership is
// independently established by the existing report importer.
func (s *Service) reportedRuntimeDeliveryPR(ctx context.Context, t Todo, machine, session, raw string) (string, error) {
	_, link, err := repository.ParseTaskLink(raw)
	custom := err != nil || link.Kind != "pull_request"
	pr := raw
	if !custom {
		pr = link.CanonicalURL
	} else if repository.CheckLinkInput(repository.LinkInput{URL: raw}) != nil {
		return "", fmt.Errorf("%w: delivery_pr must be a full pull request URL", errRuntimeDeliveryAssociation)
	}
	rows, ok := s.replyRepositoryBindings(ctx, t.ID)
	if !ok {
		return "", errors.New("task repository links could not be read")
	}
	for _, row := range rows {
		for _, saved := range row.Links {
			if saved.Kind != "pull_request" || saved.CanonicalURL != pr && (custom || !sameReplyPR(saved.CanonicalURL, pr)) {
				continue
			}
			role, _ := repository.NormalizeLinkRole(saved.Role)
			switch role {
			case repository.LinkRoleDelivery:
				return saved.CanonicalURL, nil
			case repository.LinkRoleReference:
				return "", fmt.Errorf("%w: delivery_pr is recorded as a reference", errRuntimeDeliveryAssociation)
			}
		}
	}
	if custom {
		return "", fmt.Errorf("%w: delivery_pr must be a full pull request URL", errRuntimeDeliveryAssociation)
	}
	if sameReplyPR(t.PRURL, pr) {
		return t.PRURL, nil
	}
	links, err := s.importOwnedTaskRepositoryLinks(ctx, t, machine, session, []string{pr}, pr, "", time.Time{}, nil)
	if err != nil {
		return "", err
	}
	if accepted := taskReplyAcceptedPR(pr, links); accepted.canonical != "" {
		return accepted.canonical, nil
	}
	return "", fmt.Errorf("%w: delivery_pr needs a bound delivery link or proof from the Agent's checkout: %w", errRuntimeDeliveryAssociation, taskapp.ErrDeliveryUnbound)
}

func (st *todoStage) advanceRuntimeStage() {
	if stage := taskapp.RuntimeStageForPhase(st.Phase); stageIndex(stage) > stageIndex(st.Stage) {
		st.Stage = stage
	}
}

type runtimeInputs struct {
	gate         func() string
	checksReason string
	bound        []repository.TaskRepository
	excluded     map[string]bool
}

func (s *Service) runtimeInputs(ctx context.Context, id string) (runtimeInputs, error) {
	if err := s.ensureSettingsReadable(ctx); err != nil {
		return runtimeInputs{}, err
	}
	in := runtimeInputs{checksReason: i18n.T(s.lang(ctx), "assistant-reports.pr_checks_pending")}
	in.gate = func() string {
		brief, _ := s.committedBriefOfTodo(id)
		settings, _ := s.cachedSettingsRead()
		return taskapp.EffectiveDeliveryGate(deliveryGateOf(settings), brief.CompletionModeNow)
	}
	var err error
	in.bound, err = s.todoRepositoryBindings(ctx, id)
	if err == nil {
		in.excluded, err = s.prExclusions(ctx, id, in.bound)
	}
	return in, err
}

func prNeedsWork(p TodoPRStatus) bool {
	return p.Draft || p.Conflicts || p.Review == "changes_requested" || p.Checks == "failure" || p.Checks == "failing"
}

func (st todoStage) runtimeFacts(in runtimeInputs) taskapp.RuntimeFacts {
	missing := slices.ContainsFunc(linkedRepoGateInputs(in.bound, nil), func(repo repoGateRepo) bool {
		return repo.IsTarget && len(repo.PRs) == 0
	})
	facts := taskapp.NewRuntimeFacts(in.gate(), missing)
	task := Todo{PRURL: st.PR, PRs: st.PRs, PRStatus: st.PRStatus, OtherPRs: st.otherPRFacts()}
	for _, url := range deliveryPRURLsExcept(task, in.bound, in.excluded) {
		status, _ := todoObservedPRState(task, url)
		watch := st.deployFor(url)
		facts.Observe(url, status.State, status.Checks, prNeedsWork(status), watch.State, watch.Hub, watch.Gate, watch.Merged)
	}
	return facts
}

func (st *todoStage) refreshRuntimeFromProviders(at time.Time, in runtimeInputs, changedPR string) bool {
	facts := st.runtimeFacts(in)
	state, gate, unblock := facts.ResolveRuntimeDelivery()
	wasMerged := st.Delivery != nil && st.Delivery.State == deliveryMerged
	changed := false
	if prev := st.Delivery; state != "" && (prev == nil || prev.State != state || prev.Gate != gate || prev.Unblock != unblock) {
		st.Delivery = &TodoDelivery{State: state, Gate: gate, Unblock: unblock, At: at.UTC()}
		changed = true
	}
	if state == deliveryLive && stageIndex(st.Stage) < stageIndex("deploy") {
		st.Stage, changed = "deploy", true
	}
	if at.Before(st.RuntimeAt) {
		changedPR = ""
	}
	if !st.Phase.Valid() || changedPR == "" && !st.ObservedWait && st.Phase != assistantwire.TaskPhaseReviewing {
		return changed
	}
	excluded := st.WaitState != nil && in.excluded[normalizePRKey(st.WaitState.Target.Ref)]
	if !facts.CanResolveWait(st.WaitState, st.ObservedWait, excluded, changedPR) {
		return changed
	}
	phase, wait := facts.ResolveProviderRuntimeTransition(in.checksReason)
	if phase == "" && st.ObservedWait && (excluded || wasMerged && state == deliveryPR) {
		phase = assistantwire.TaskPhaseReviewing
	}
	if phase != "" && (phase != st.Phase || !taskapp.SameTaskWait(wait, st.WaitState) || st.ObservedWait != (wait != nil)) {
		st.Phase, st.WaitState, st.ObservedWait = phase, wait, wait != nil
		changed = true
	}
	return changed
}

func (s *Service) taskRuntimeWorking(ctx context.Context, t Todo, at time.Time) {
	if !t.hasTaskRuntime() && t.runtimeBlock == nil {
		return
	}
	if _, err := s.updateTaskRuntime(ctx, t.ID, func(_ Todo, st *todoStage) (bool, error) {
		if at.Before(st.RuntimeAt) || !st.Phase.Valid() && st.BlockedReport == nil {
			return false, nil
		}
		st.BlockedReport = nil
		st.WaitState, st.ObservedWait, st.RuntimeAt = nil, false, at.UTC()
		if st.Phase.Valid() {
			st.Phase = assistantwire.TaskPhaseWorking
		}
		st.advanceRuntimeStage()
		return true, nil
	}); err != nil {
		s.logf("task %s: runtime start: %v", t.ID, err)
	}
}

// updateTaskRuntime serializes runtime, delivery and PR changes through the
// stage ledger. Failed writes leave both the published task and its saved row intact.
func (s *Service) updateTaskRuntime(ctx context.Context, id string, update func(Todo, *todoStage) (bool, error)) (bool, error) {
	var progressEv taskapp.TerminalEvent
	defer func() {
		if progressEv.Valid() {
			s.notifyInboxTaskProgress(progressEv)
		}
	}()
	b := &s.reports
	b.stageWriting.Lock()
	defer b.stageWriting.Unlock()
	current, ok := s.todoNow(id)
	if !ok || current.DoneAt != nil {
		return false, errors.New("task is no longer open")
	}
	var st todoStage
	var bHasBlock, bObserved bool
	var bBlockReason, bWaitReason string
	var bWaitOn assistantwire.WaitKind
	changed, err := func() (bool, error) {
		b.mu.Lock()
		defer b.mu.Unlock()
		if !s.loadStagesLocked(ctx) {
			return false, errors.New("task stages could not be read")
		}
		st = b.stages[id]
		beforeTodo := current
		beforeTodo.PRURL, beforeTodo.PRs = st.PR, st.PRs
		bHasBlock, bObserved = st.BlockedReport != nil, isObservedRuntimeWait(beforeTodo, st.WaitState, st.ObservedWait)
		if st.BlockedReport != nil {
			bBlockReason = st.BlockedReport.Reason
		}
		if st.WaitState != nil {
			bWaitOn, bWaitReason = st.WaitState.WaitingOn, st.WaitState.Reason
		}
		ok, err := update(current, &st)
		if ok && err == nil {
			err = s.keepTodoStageLocked(ctx, id, st)
		}
		return ok, err
	}()
	if err != nil || !changed {
		return false, err
	}
	s.publishRuntimeStage(id, st)
	s.todosChanged(ctx)
	if !current.Cancelled() && current.ItemType != db.ItemTypePersonal && !current.isConcern() && !isAskTodo(current.ID) {
		aHasBlock, aBlockReason, aBlockSince := st.BlockedReport != nil, "", time.Time{}
		if st.BlockedReport != nil {
			aBlockReason, aBlockSince = st.BlockedReport.Reason, st.BlockedReport.Since
		}
		var aWaitOn assistantwire.WaitKind
		aWaitReason := ""
		if st.WaitState != nil {
			aWaitOn, aWaitReason = st.WaitState.WaitingOn, st.WaitState.Reason
		}
		afterTodo := current
		afterTodo.PRURL, afterTodo.PRs = st.PR, st.PRs
		aObserved := isObservedRuntimeWait(afterTodo, st.WaitState, st.ObservedWait)
		progressEv = taskapp.RuntimeProgressEvent(current.ID, current.Title, current.InboxItem,
			bHasBlock, bBlockReason, bWaitOn, bWaitReason, bObserved,
			aHasBlock, aBlockReason, aBlockSince, aWaitOn, aWaitReason, aObserved, st.RuntimeAt)
	}
	return true, nil
}

func (s *Service) keepTodoStageLocked(ctx context.Context, id string, st todoStage) error {
	return s.keepTodoStageWithClaimLocked(ctx, id, st, nil)
}

func (s *Service) keepTodoStageWithClaimLocked(ctx context.Context, id string, st todoStage, claim *prStatusClaim) error {
	next := maps.Clone(s.reports.stages)
	next[id] = st
	if store := s.store(); store != nil {
		err := s.tasks.turns.judging.Write(ctx, func(ctx context.Context) error { // the gate of task supervision's writes (putStages)
			if claim == nil {
				return store.PutSetting(ctx, reportStagesKey, next)
			}
			return putPRStatusClaim(ctx, store, *claim, next)
		})
		if err != nil {
			return fmt.Errorf("save task stage: %w", err)
		}
	}
	s.reports.stages = next
	return nil
}

func (s *Service) publishRuntimeStage(id string, st todoStage) {
	s.todos.mu.Lock()
	defer s.todos.mu.Unlock()
	if t := s.todos.todos[id]; t != nil {
		s.todos.indexTodoLocked(t, false)
		st.applyRuntime(t)
		t.Stage, t.StageKind, t.Delivery, t.Check = st.Stage, st.Kind, st.Delivery, st.Check
		t.PRURL, t.PRs, t.PRStatus, t.OtherPRs = st.PR, st.PRs, st.PRStatus, st.otherPRFacts()
		s.todos.indexTodoLocked(t, true)
	}
}

func (t Todo) waitReportedInTurn(items []proto.Item) bool {
	_, last := splitLastTurn(items)
	reply := turnread.ReplyItem(last)
	return taskapp.WaitReportedInTurn(t.Phase, t.WaitState, t.runtimeAt, last, turnread.ReplyText(reply.Text, reply.FullSize > 0), reply.FullSize)
}
