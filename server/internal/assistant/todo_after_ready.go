package assistant

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/delivered"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/task/afterwake"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/todo/topology"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

// todo_ready tells the owning supervisor when all after prerequisites are satisfied or a settled round needs a decision.

const todoReadyWakesKey = "assistant.todo_ready_wakes"

func (s *Service) observeWorkspaceMerge(ctx context.Context, todo string, status TodoPRStatus) {
	proof := status.mergeProof
	if status.State != "merged" || proof == nil || (status.URL != proof.PRURL && !(ciPRURL.MatchString(status.URL) && normalizePRKey(status.URL) == proof.PRURL)) {
		return
	}
	if st, ok := s.store().(interface {
		SaveWorkspaceDeliveryMerge(context.Context, string, string, taskworkspace.MergeProof) (bool, error)
	}); ok {
		changed, err := st.SaveWorkspaceDeliveryMerge(ctx, s.managerIdentity(), todo, *proof)
		if err != nil {
			s.logf("task %s: save workspace merge evidence: %v", todo, err)
		} else if changed {
			s.todos.reclaimWake.Notify()
		}
	}
}

// todoReadyWakeMarker records that dependent to-do TodoID was already woken for canonical prerequisite set Key.
type todoReadyWakeMarker struct {
	Key    string    `json:"key"`
	Target string    `json:"target,omitempty"`
	At     time.Time `json:"at"`
}

// todoHasActiveAgent reports whether any Agent is currently active on to-do t.
func todoHasActiveAgent(t Todo) bool {
	return slices.ContainsFunc(t.Agents, func(a TodoAgent) bool { return a.active() })
}

// normalizePRKey is a PR URL's comparison key everywhere (taskapp.NormalizePRURL; a PR's is its taskapp.PRKey).
func normalizePRKey(u string) string { return taskapp.NormalizePRURL(u) }

// prExclusions combines explicit non-delivery roles with removal receipts. Receipts and saved URLs use the same
// normalized comparison so case and trailing slashes cannot turn a retained delivery into a removal. A previously seen
// URL that is no longer saved must not re-enter through the legacy stage fallback.
func (s *Service) prExclusions(ctx context.Context, todoID string, bound []repository.TaskRepository) (map[string]bool, error) {
	var seen []string
	if st, ok := s.store().(todoRepositoryLinkReceiptStore); ok {
		var err error
		if seen, err = st.TodoRepositoryLinkReceipts(ctx, todoID); err != nil && !errors.Is(err, db.ErrTodoNotFound) {
			return nil, err
		}
	}
	return repository.ExcludedPRKeys(bound, seen, normalizePRKey), nil
}

// todoRepositoryBindings treats absent bindings as legacy data. Other errors must not become delivery evidence.
func (s *Service) todoRepositoryBindings(ctx context.Context, todoID string) ([]repository.TaskRepository, error) {
	st, ok := s.store().(todoRepositoryStore)
	if !ok {
		return nil, nil
	}
	set, err := st.TodoRepositories(ctx, todoID)
	var problem repository.Problem
	if errors.Is(err, db.ErrTodoNotFound) || errors.As(err, &problem) && problem == "not_found" {
		return nil, nil
	}
	return set.Repositories, err
}

// todoDeliveryPRs returns the deduplicated set of bound and legacy delivery PR URLs using local state only.
func (s *Service) todoDeliveryPRs(ctx context.Context, t Todo) ([]string, error) {
	bound, err := s.todoRepositoryBindings(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	excluded, err := s.prExclusions(ctx, t.ID, bound)
	if err != nil {
		return nil, err
	}
	return deliveryPRURLsExcept(t, bound, excluded), nil
}

func deliveryPRURLsExcept(t Todo, bound []repository.TaskRepository, excluded map[string]bool) []string {
	links, _, _ := repository.LinkedDeliveryRefs(bound, normalizePRKey)
	return deliveryPRURLs(t, links, excluded)
}

func deliveryPRURLs(t Todo, links []repository.TaskLink, excluded map[string]bool) []string {
	return taskapp.DeliveryPRs(links, append([]string{t.PRURL}, t.PRs...), excluded, normalizePRKey, func(url string) bool {
		return ciPRURL.MatchString(url) || repository.OtherReviewLink(url) || taskapp.PRKey(url) != ""
	})
}

// todoPrerequisiteMergedPRs uses the same repository membership and PR observations as repo_gate.
// Tasks predating repository bindings fall back to their legacy delivery PRs.
func (s *Service) todoPrerequisiteMergedPRs(ctx context.Context, t Todo) ([]string, error) {
	bound, err := s.todoRepositoryBindings(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	excluded, err := s.prExclusions(ctx, t.ID, bound)
	if err != nil {
		return nil, err
	}
	return prerequisiteMergedPRsExcept(t, bound, excluded), nil
}

func prerequisiteMergedPRsExcept(t Todo, bound []repository.TaskRepository, excluded map[string]bool) []string {
	if len(bound) > 0 {
		_, merged := assessRepoDelivery(buildRepoGateInputs(t, bound))
		return merged
	}
	delivery := deliveryPRURLsExcept(t, bound, excluded)
	for _, u := range delivery {
		f, ok := todoObservedPRState(t, u)
		if !ok || !strings.EqualFold(f.State, "merged") {
			return nil
		}
	}
	return delivery
}

// todoObservedPRState finds the latest observed PR status for url on to-do t, matching exact or normalized URLs.
func todoObservedPRState(t Todo, url string) (TodoPRStatus, bool) {
	if f := prFacts(t, url); f != nil {
		return *f, true
	}
	want := normalizePRKey(url)
	if want == "" {
		return TodoPRStatus{}, false
	}
	if t.PRStatus != nil && normalizePRKey(t.PRStatus.URL) == want {
		return *t.PRStatus, true
	}
	for _, f := range t.OtherPRs {
		if normalizePRKey(f.URL) == want {
			return f, true
		}
	}
	return TodoPRStatus{}, false
}

// todoObservedMergedPRs collects historical delivery evidence for display after a prerequisite is otherwise satisfied.
func todoObservedMergedPRs(t Todo, delivery []string, excluded map[string]bool) []string {
	seen := map[string]bool{}
	var out []string
	add := func(u string) {
		key := normalizePRKey(u)
		if key == "" || excluded[key] || seen[key] {
			return
		}
		seen[key] = true
		out = append(out, u)
	}

	for _, u := range delivery {
		if f, ok := todoObservedPRState(t, u); ok && strings.EqualFold(f.State, "merged") {
			add(u)
		}
	}
	if t.PRStatus != nil && strings.EqualFold(t.PRStatus.State, "merged") {
		add(t.PRStatus.URL)
	}
	for _, f := range t.OtherPRs {
		if strings.EqualFold(f.State, "merged") {
			add(f.URL)
		}
	}
	return out
}

func (s *Service) observedMergedPRs(ctx context.Context, t Todo, delivery []string) []string {
	excluded, err := s.stagePRExclusions(ctx, t.ID)
	if err != nil {
		return nil // unavailable role evidence must not turn historical references into delivery display
	}
	return todoObservedMergedPRs(t, delivery, excluded)
}

// prerequisiteSatisfied checks completion or genuine delivery for legacy after edges and acceptance-gated requests.
// The readiness callers still pass the graduated experiment flag.
func (s *Service) prerequisiteSatisfied(ctx context.Context, dep Todo, requireAccepted, _ bool) (prompts.SupervisePrerequisite, bool, error) {
	if dep.Cancelled() || dep.StartError != "" || requireAccepted && !todoPrerequisiteAccepted(dep) {
		return prompts.SupervisePrerequisite{}, false, nil
	}
	p := prompts.SupervisePrerequisite{ID: dep.ID, Title: dep.Title}
	if dep.DoneAt != nil {
		p.Reason = "done"
		p.MergedPRs = s.observedMergedPRs(ctx, dep, nil)
		return p, true, nil
	}
	merged, err := s.todoPrerequisiteMergedPRs(ctx, dep)
	if err != nil || len(merged) == 0 {
		return prompts.SupervisePrerequisite{}, false, err
	}
	p.Reason, p.MergedPRs = "pr_merged", merged
	return p, true, nil
}

func todoPrerequisiteAccepted(t Todo) bool {
	review := triageLatestReview(t.Supervision)
	return t.DoneAt != nil && t.DoneBy == db.DoneByReview && t.Supervision != nil && t.Supervision.state(t) == reviewAccepted && (review == nil || !review.Cannot)
}

func (s *Service) todoAfterOutcomes(result todoReadiness) []prompts.SupervisePrerequisite {
	return taskapp.AfterOutcomes(result.prerequisiteIDs, result.prerequisites, func(id string) prompts.SupervisePrerequisite {
		dep, _ := s.todoNow(id)
		p := prompts.SupervisePrerequisite{ID: id, Title: dep.Title}
		if dep.DoneAt != nil || dep.Cancelled() || dep.StartError != "" {
			p.Reason, _ = parentCloseoutChildOutcome(dep)
		}
		return p
	})
}

// checkTodoAfterReady checks whether candidate is an open, unstarted dependent to-do whose after prerequisites are
// all satisfied, distinguishing a transient store read failure (err != nil) from a genuinely unready/ineligible to-do.
func (s *Service) checkTodoAfterReady(ctx context.Context, candidate Todo) ([]prompts.SupervisePrerequisite, bool, error) {
	prereqs, key, err := s.checkTodoAfterReadyRound(ctx, candidate)
	return prereqs, key != "" && !slices.ContainsFunc(prereqs, prompts.SupervisePrerequisite.NeedsAttention), err
}

func (t Todo) waitingAfter() bool {
	return afterwake.AfterWait(t.After, t.Phase, t.WaitState)
}

func (t Todo) parkedAfter() bool {
	p := t.Supervision.parking()
	if p == nil || p.WaitingOn != parkExternalEvent || p.Evidence == nil || p.Handoff != nil {
		return false
	}
	e := p.Evidence
	return e.Kind == parkExternalEvent && e.Deploy == nil && e.InteractionID == "" && e.PREvent == "" &&
		e.Watch == nil && e.WakeOn == nil && e.Reply == nil && e.Contact == nil &&
		afterwake.AfterPark(t.After, e.Target, e.URL)
}

func (t Todo) busyForAfter() bool {
	return todoHasActiveAgent(t) && !t.waitingAfter() && !t.parkedAfter()
}

func (s *Service) checkTodoAfterReadyRound(ctx context.Context, candidate Todo) ([]prompts.SupervisePrerequisite, string, error) {
	if candidate.DoneAt != nil || candidate.Cancelled() || candidate.StartError != "" ||
		candidate.isConcern() || isAskTodo(candidate.ID) {
		return nil, "", nil
	}
	if candidate.busyForAfter() {
		return nil, "", nil
	}
	task, err := s.readinessPlan(ctx, candidate)
	if err != nil {
		return nil, "", err
	}
	result, err := s.readTodoReadiness(ctx, candidate, task, false)
	if err != nil {
		return nil, "", err
	}
	if !result.ready() || len(result.prerequisites) == 0 {
		outcomes := s.todoAfterOutcomes(result)
		if suffix := taskapp.AfterAttentionKey(outcomes); suffix != "" {
			candidate.After = result.prerequisiteIDs
			return outcomes, s.todoReadyRound(candidate, "") + suffix, nil
		}
		return nil, "", nil
	}
	if task.Queue != nil && (task.RequestGate != "" || task.Queue.Workspace != nil) {
		return nil, "", nil
	}
	if s.todoBlockerDB() != nil {
		candidate.After = make([]string, 0, len(result.prerequisites))
		for _, prerequisite := range result.prerequisites {
			candidate.After = append(candidate.After, prerequisite.ID)
		}
	}
	return result.prerequisites, s.todoReadyRound(candidate, result.blockerRound), nil
}

// todoAfterReadyState is checkTodoAfterReady when callers only need a boolean readiness verdict.
func (s *Service) todoAfterReadyState(ctx context.Context, candidate Todo) ([]prompts.SupervisePrerequisite, bool) {
	prereqs, ready, err := s.checkTodoAfterReady(ctx, candidate)
	return prereqs, ready && err == nil
}

// checkTodoDeliveredRound is the non-strict companion of checkTodoAfterReadyRound (#29998). It reports a dependent
// whose every ORDINARY after prerequisite is either finally closed (DoneAt) or supervisor-accepted and waiting for
// the owner's Pass (user_check), with at least one of the latter. The result is an advisory only: it must not be used
// by dispatch or automatic candidate selection, which keep using ready()/the blocker SQL on terminal closure.
//
// Acceptance-gated edges (request gate, RequireAcceptedAfter, gated part_of) are deliberately excluded: they keep
// requiring a real owner Pass. A prerequisite that is merely open work, cancelled or failed blocks the advisory.
// Merged-PR-but-not-closed prerequisites stay on the strict PR-merge wake path and are conservatively not counted
// here, so this round needs no repository/forge reads and stays cheap on every sweep.
func (s *Service) checkTodoDeliveredRound(ctx context.Context, candidate Todo) ([]prompts.SupervisePrerequisite, string, error) {
	if candidate.DoneAt != nil || candidate.Cancelled() || candidate.StartError != "" ||
		candidate.isConcern() || isAskTodo(candidate.ID) {
		return nil, "", nil
	}
	if todoHasActiveAgent(candidate) {
		return nil, "", nil
	}
	task, err := s.readinessPlan(ctx, candidate)
	if err != nil {
		return nil, "", err
	}
	if task.Queue != nil && (task.RequestGate != "" || task.Queue.Workspace != nil) {
		return nil, "", nil
	}
	if task.RequestGate != "" || candidate.RequireAcceptedAfter {
		return nil, "", nil
	}
	if candidate.PartOf != "" && s.hasRequestGate(candidate.PartOf) {
		return nil, "", nil
	}
	ids := cleanIDs(slices.Concat(candidate.After, task.After))
	if len(ids) == 0 {
		return nil, "", nil
	}
	// Cheap in-memory prefilter: a delivered advisory needs at least one prerequisite currently in user_check. Most
	// open dependents do not, so the periodic sweep skips the per-prerequisite repository reads below for them.
	hasUserCheck := false
	for _, id := range ids {
		if dep, ok := s.todoNow(id); ok && dep.Supervision != nil && dep.Supervision.state(dep) == reviewUserCheck {
			hasUserCheck = true
			break
		}
	}
	if !hasUserCheck {
		return nil, "", nil
	}
	edges := make([]delivered.Edge, 0, len(ids))
	for _, id := range ids {
		dep, ok := s.todoNow(id)
		if !ok {
			return nil, "", nil
		}
		// Edges the strict rule already satisfies (DoneAt or a merged delivery PR) are resolved and must not be
		// listed as delivered: otherwise a user_check prerequisite with a merged PR would emit both levels in the
		// same round. They still enter the key's id set so the round names the whole edge set. This reads only
		// local bindings/observations (no network).
		if _, strictOK, err := s.prerequisiteSatisfied(ctx, dep, false, true); err != nil {
			return nil, "", err
		} else if strictOK {
			edges = append(edges, delivered.NewEdge(dep.ID, dep.Title, delivered.NewFacts(true, false, "", false), time.Time{}))
			continue
		}
		userCheck := dep.Supervision != nil && dep.Supervision.state(dep) == reviewUserCheck
		edges = append(edges, delivered.NewEdge(dep.ID, dep.Title,
			delivered.NewFacts(dep.DoneAt != nil, dep.Cancelled(), dep.StartError, userCheck), todoUserCheckRoundAt(dep)))
	}
	prereqs, key, ok := delivered.Advisory(edges, timeOrZero(candidate.ReopenedAt))
	if !ok {
		return nil, "", nil
	}
	out := make([]prompts.SupervisePrerequisite, 0, len(prereqs))
	for _, p := range prereqs {
		out = append(out, prompts.SupervisePrerequisite{ID: p.ID(), Title: p.Title(), Reason: delivered.ReasonUserCheck})
	}
	return out, key, nil
}

// todoUserCheckRoundAt names the owner-verification round a user_check prerequisite is in: the acceptance review
// that opened it when available, else the supervision ledger's last update.
func todoUserCheckRoundAt(t Todo) time.Time {
	if t.Supervision == nil {
		return time.Time{}
	}
	if r := triageLatestReview(t.Supervision); r != nil && r.Verdict == reviewAccepted && r.UserCheck && !r.At.IsZero() {
		return r.At
	}
	return t.Supervision.UpdatedAt
}

func timeOrZero(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

// clearSentTodoReady removes in-memory sent markers for sigTodoReady signals that were dropped before delivery, so a
// later recovery or re-completion is never permanently suppressed until restart. Delivered wakes remain deduplicated
// by assistant.todo_ready_wakes and assistant.supervision_dedup.
func (s *Service) clearSentTodoReady(list []superviseSignal) {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, g := range list {
		if g.Kind == sigTodoReady && b.sent[g.id()] == g.Key {
			delete(b.sent, g.id())
		}
	}
}

// resetTodoReadyWake clears pending/sent in-memory todo_ready signals, the durable assistant.todo_ready_wakes marker,
// and the task-bound todo_ready supervision dedup fingerprint for todoID when that to-do is reopened, so a subsequent
// readiness transition can wake its owner once.
func (s *Service) resetTodoReadyWake(ctx context.Context, todoID string) {
	todoID = strings.TrimSpace(todoID)
	if todoID == "" {
		return
	}
	sigID := superviseSignal{Todo: todoID, Kind: sigTodoReady}.id()
	b := &s.supervise
	b.mu.Lock()
	delete(b.pending, sigID)
	delete(b.sent, sigID)
	b.mu.Unlock()

	tb := &s.todos
	tb.readyWakeMu.Lock()
	if err := s.loadTodoReadyWakesLocked(ctx); err != nil {
		s.logf("todo_ready: load wake markers for reset (%s): %v", todoID, err)
	} else if _, ok := tb.readyWakes[todoID]; ok {
		next := maps.Clone(tb.readyWakes)
		delete(next, todoID)
		s.saveTodoReadyWakesLocked(ctx, next)
	}
	tb.readyWakeMu.Unlock()

	s.clearTodoReadyDedup(ctx, todoID)
}

func todoReadyKey(candidate Todo) string {
	return afterwake.AfterKey(cleanIDs(candidate.After), candidate.ReopenedAt, nil, "")
}

// A new prerequisite completion or reopen starts a new readiness round.
func (s *Service) todoReadyRound(candidate Todo, blockerRound string) string {
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	return afterwake.AfterKey(cleanIDs(candidate.After), candidate.ReopenedAt, func(id string) *time.Time {
		if dep := s.todos.todos[id]; dep != nil {
			return dep.ReopenedAt
		}
		return nil
	}, blockerRound)
}

// todoReadySupervisor resolves the owning supervisor conversation (Leader or Main chat) for an unstarted dependent
// to-do. A to-do owned by a task leader agent returns "" so leaderRoute delivers to that agent; otherwise Main-owned
// to-dos go directly to cfg.Main (never to the background supervisor).
func (s *Service) todoReadySupervisor(ctx context.Context, cfg Settings, candidate Todo) string {
	isLiveConversation := func(id string) bool {
		if id == "" || id == cfg.Main || id == cfg.BackgroundSupervisor || s.isLeaderRef(id) {
			return false
		}
		if s.supervisionRoleOf(ctx, id).IsLeader() {
			return true
		}
		if m := s.directionMachine(ctx, cfg, id); m != "" {
			if c, ok := s.session(ctx, m, id); ok && c.Assistant {
				return true
			}
		}
		return false
	}

	supervisor := supervisorOf(candidate)
	if supervisor != "" && s.isLeaderRef(supervisor) {
		return "" // leaderRoute delivers to the task leader Agent.
	}
	conversation := ""
	if undispatchedExternalWait(candidate) {
		conversation = candidate.ConversationID
	}
	return afterwake.AfterOwner(cfg.Main, supervisor, candidate.DirectionID, candidate.Origin, conversation, candidate.PartOf, cleanIDs(candidate.After), isLiveConversation, func(id string) string {
		if dep, ok := s.todoNow(id); ok {
			for _, owner := range []string{supervisorOf(dep), dep.Origin} {
				if s.supervisionRoleOf(ctx, owner).IsLeader() {
					return owner
				}
			}
		}
		return ""
	})
}

// loadTodoReadyWakesLocked loads durable wake markers from the settings store once per Service lifetime.
// s.todos.readyWakeMu must be held.
func (s *Service) loadTodoReadyWakesLocked(ctx context.Context) error {
	b := &s.todos
	if st := s.store(); !b.readyWakesLoaded && st != nil {
		var loaded map[string]todoReadyWakeMarker
		if _, err := st.Setting(ctx, todoReadyWakesKey, &loaded); err != nil {
			return err
		}
		b.readyWakes = loaded
	}
	if b.readyWakes == nil {
		b.readyWakes = map[string]todoReadyWakeMarker{}
	}
	b.readyWakesLoaded = true
	return nil
}

// todoReadyWakeRecorded reports whether dependent todoID already has a persisted wake marker for key.
func (s *Service) todoReadyWakeRecorded(ctx context.Context, todoID, key string) (bool, error) {
	b := &s.todos
	b.readyWakeMu.Lock()
	defer b.readyWakeMu.Unlock()
	if err := s.loadTodoReadyWakesLocked(ctx); err != nil {
		return false, err
	}
	m, ok := b.readyWakes[todoID]
	return ok && m.Key == key, nil
}

// End only the wait that was current when the supervisor was notified.
// A newer report, a new park or a decision-only advisory must survive replay.
func (s *Service) releaseAfterWait(ctx context.Context, g superviseSignal, predates func(time.Time) bool) error {
	t, ok := s.todoNow(g.Todo)
	if !ok || (!t.waitingAfter() && !t.parkedAfter()) {
		return nil
	}
	outcomes, key, err := s.checkTodoAfterReadyRound(ctx, t)
	if err != nil || key == "" || key != g.Key || slices.ContainsFunc(outcomes, prompts.SupervisePrerequisite.NeedsAttention) {
		return err
	}
	if t.parkedAfter() && !predates(t.Supervision.parking().At) {
		var changed bool
		_, changed, err = s.updateSupervisionGuardedAt(ctx, t.ID, time.Now().UTC(), func(cur Todo) bool {
			return cur.DoneAt == nil && slices.Equal(cur.After, t.After) && cur.parkedAfter() && cur.Supervision.parking().At.Equal(t.Supervision.parking().At)
		}, func(v *Supervision) bool {
			v.State = ""
			if v.Round > 0 {
				v.State = reviewRework
			}
			return true
		})
		if err == nil && changed {
			s.dropPendingSignals(t.ID, sigParkedDue)
			s.logf("task %s: prerequisites satisfied, dependency park ended", t.ID)
		}
	}
	if err == nil && t.waitingAfter() && !predates(t.runtimeAt) {
		_, err = s.updateTaskRuntime(ctx, t.ID, func(cur Todo, st *todoStage) (bool, error) {
			if !slices.Equal(cur.After, t.After) || !st.RuntimeAt.Equal(t.runtimeAt) || !afterwake.AfterWait(cur.After, st.Phase, st.WaitState) {
				return false, nil
			}
			st.Phase, st.WaitState, st.ObservedWait, st.BlockedReport, st.RuntimeAt = assistantwire.TaskPhasePreparing, nil, false, nil, time.Now().UTC()
			return true, nil
		})
	}
	return err
}

// todoReadyTold persists idempotent wake markers for every sigTodoReady signal that was delivered or durably queued,
// so restarts and repeated sweeps never re-emit duplicate wakes.
func (s *Service) todoReadyTold(ctx context.Context, list []superviseSignal) {
	var ready []superviseSignal
	for _, g := range list {
		if g.Kind != sigTodoReady || g.Todo == "" || g.Key == "" {
			continue
		}
		if err := s.releaseAfterWait(ctx, g, g.At.Before); err != nil {
			s.logf("todo_ready: release wait for %s: %v", g.Todo, err)
		}
		if !hasTodoDelivery(g) {
			ready = append(ready, g)
		}
	}
	if len(ready) == 0 {
		return
	}
	b := &s.todos
	b.readyWakeMu.Lock()
	defer b.readyWakeMu.Unlock()
	if err := s.loadTodoReadyWakesLocked(ctx); err != nil {
		s.logf("todo_ready: load wake markers: %v", err)
		return
	}
	var next map[string]todoReadyWakeMarker
	now := time.Now().UTC()
	for _, g := range ready {
		if b.readyWakes[g.Todo].Key == g.Key {
			continue
		}
		if next == nil {
			next = maps.Clone(b.readyWakes)
		}
		next[g.Todo] = todoReadyWakeMarker{Key: g.Key, Target: g.To, At: now}
	}
	if next != nil {
		s.saveTodoReadyWakesLocked(ctx, next)
	}
}

func (s *Service) saveTodoReadyWakesLocked(ctx context.Context, next map[string]todoReadyWakeMarker) {
	if st := s.store(); st != nil {
		if err := st.PutSetting(ctx, todoReadyWakesKey, next); err != nil {
			s.logf("todo_ready: persist wake markers: %v", err)
			return
		}
	}
	s.todos.readyWakes = next
}

// pruneTodoReadyWakes removes wake markers for to-dos that have been completed or deleted so the stored map stays
// bounded by open dependent to-dos.
func (s *Service) pruneTodoReadyWakes(ctx context.Context) {
	b := &s.todos
	b.readyWakeMu.Lock()
	defer b.readyWakeMu.Unlock()
	if err := s.loadTodoReadyWakesLocked(ctx); err != nil {
		s.logf("todo_ready: load wake markers for prune: %v", err)
		return
	}
	var next map[string]todoReadyWakeMarker
	b.mu.RLock()
	if b.loaded {
		for id := range b.readyWakes {
			if t := b.todos[id]; t == nil || t.DoneAt != nil {
				if next == nil {
					next = maps.Clone(b.readyWakes)
				}
				delete(next, id)
			}
		}
	}
	b.mu.RUnlock()
	if next != nil {
		s.saveTodoReadyWakesLocked(ctx, next)
	}
}

// maybeEmitTodoReady evaluates candidate and, if ready and not already woken for its current after set, queues a
// todo_ready supervision signal for its owning supervisor conversation.
func (s *Service) maybeEmitTodoReady(ctx context.Context, candidate Todo) {
	g, recorded, err := s.todoReadySignal(ctx, candidate)
	if err != nil {
		s.logf("todo_ready: check wake for %s: %v", candidate.ID, err)
		return
	}
	if g.Kind != "" && !recorded {
		if err := s.enqueueTodoWake(ctx, g); err != nil {
			s.logf("todo_ready: queue wake for %s: %v", candidate.ID, err)
		}
	}
}

func (s *Service) todoReadySignal(ctx context.Context, candidate Todo) (superviseSignal, bool, error) {
	prereqs, key, err := s.checkTodoAfterReadyRound(ctx, candidate)
	if err != nil {
		return superviseSignal{}, false, err
	}
	if key == "" {
		// Strict satisfaction is absent. Offer the narrower delivered advisory for ordinary after edges whose
		// prerequisites are closed or supervisor-accepted in user_check (#29998). It is supervisor-only and never
		// feeds dispatch; the key namespace keeps it distinct from the strict round.
		prereqs, key, err = s.checkTodoDeliveredRound(ctx, candidate)
		if err != nil || key == "" {
			return superviseSignal{}, false, err
		}
	}
	if recorded, err := s.todoReadyWakeRecorded(ctx, candidate.ID, key); recorded || err != nil {
		return superviseSignal{}, recorded, err
	}
	// The sweep takes a snapshot before reading the plans and prerequisites. A workspace waiter can
	// finish its automatic dispatch in the meantime. Its cleared queue is no longer a request to start it.
	if s.isWorkspaceDispatching(candidate.ID) {
		return superviseSignal{}, false, nil
	}
	current, ok := s.todoNow(candidate.ID)
	if !ok || current.DoneAt != nil || current.Cancelled() || current.StartError != "" || current.busyForAfter() ||
		!slices.Equal(current.After, candidate.After) || current.DirectionID != candidate.DirectionID ||
		current.PlanID != candidate.PlanID || current.Origin != candidate.Origin ||
		!topology.SameCompletion(todoRowOf(current), todoRowOf(candidate)) {
		return superviseSignal{}, false, nil
	}
	return superviseSignal{
		Todo:   candidate.ID,
		Kind:   sigTodoReady,
		Key:    key,
		To:     s.todoReadySupervisor(ctx, s.settings(ctx), candidate),
		Detail: s.todoReadyDetail(ctx, current, prereqs),
	}, false, nil
}

func (s *Service) todoReadyDetail(ctx context.Context, candidate Todo, prereqs []prompts.SupervisePrerequisite) string {
	var merged []string
	for _, p := range prereqs {
		merged = append(merged, p.MergedPRs...)
	}
	if prs := s.collectUpstreamPRURLs(ctx, candidate.ID, merged); len(prs) > 0 {
		return "upstream PRs: " + strings.Join(prs, ", ")
	}
	return ""
}

// evaluateTodoAfterDependents deterministically checks every open dependent to-do whose after list names prereqID.
func (s *Service) evaluateTodoAfterDependents(ctx context.Context, prereqID string) {
	prereqID = strings.TrimSpace(prereqID)
	if prereqID == "" {
		return
	}
	if s.todoBlockerDB() != nil {
		summary, err := s.ReconcileTodoBlockers(ctx, prereqID)
		if err != nil {
			s.logf("todo %s: observe upstream completion: %v", prereqID, err)
		}
		// Failed and delivered prerequisites leave their blockers active, with no resolution receipt.
		s.evaluateTodoAdvisories(ctx, prereqID, summary.failedDependents)
		return
	}
	s.todos.mu.RLock()
	var prereq Todo
	var hasPrereq bool
	if p, ok := s.todos.todos[prereqID]; ok {
		prereq, hasPrereq = copyTodoLocked(p), true
	}
	var candidates []Todo
	for _, t := range s.todos.todos {
		if t.DoneAt == nil && slices.Contains(t.After, prereqID) {
			candidates = append(candidates, copyTodoLocked(t))
		}
	}
	s.todos.mu.RUnlock()
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].ID < candidates[j].ID })
	for _, c := range candidates {
		s.maybeEmitTodoReady(ctx, c)
		if hasPrereq && needsUserWakeEligible(c) {
			s.todos.mu.RLock()
			requireAccepted := c.PartOf != "" && s.hasRequestGateLocked(c.PartOf)
			s.todos.mu.RUnlock()
			if p, ok, err := s.prerequisiteSatisfied(ctx, prereq, requireAccepted, true); err == nil && ok {
				summary := "Prerequisite " + p.Title + " (" + p.ID + ") is now " + p.Reason
				if len(p.MergedPRs) > 0 {
					summary += " (" + strings.Join(p.MergedPRs, ", ") + ")"
				}
				s.emitNeedsUserExternalInfo(ctx, c, "prerequisite "+p.ID, summary, "prereq:"+p.ID+":"+p.Reason)
			}
		}
	}
}

// sweepTodoAfterReady reconciles open dependent to-dos on startup / supervision sweeps so wakes lost before delivery
// are recovered while already-delivered wakes stay suppressed by their persisted markers.
func (s *Service) sweepTodoAfterReady(ctx context.Context) {
	if s.ensureTodosLoaded(ctx) != nil {
		return
	}
	s.pruneTodoReadyWakes(ctx)
	var failed map[string]bool
	if st := s.todoBlockerDB(); st != nil {
		rows, err := st.ListActiveTodoBlockers(ctx)
		if err != nil {
			s.logf("todo_ready: read active blockers: %v", err)
			return
		}
		failed = s.failedTodoDependents(rows)
	}
	s.evaluateTodoAdvisories(ctx, "", failed)
}

// failedTodoDependents includes canonical edges that are absent from the in-memory After list.
func (s *Service) failedTodoDependents(rows []db.TodoBlockerRow) map[string]bool {
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	failed := make(map[string]bool)
	for _, row := range rows {
		if row.Kind == topology.TodoDone {
			if dep := s.todos.todos[row.TargetRef]; dep != nil && (dep.Cancelled() || dep.StartError != "") {
				failed[row.TodoID] = true
			}
		}
	}
	return failed
}

func (s *Service) evaluateTodoDeliveredDependents(ctx context.Context, prereqID string) {
	s.evaluateTodoAdvisories(ctx, prereqID, nil)
}

// evaluateTodoAdvisories checks each candidate once, including all legacy edges on a full sweep.
func (s *Service) evaluateTodoAdvisories(ctx context.Context, prereqID string, failed map[string]bool) {
	s.todos.mu.RLock()
	var candidates []Todo
	for _, t := range s.todos.todos {
		legacy := len(t.After) > 0 && (prereqID == "" || slices.Contains(t.After, prereqID))
		if t.DoneAt == nil && (legacy || failed[t.ID]) {
			candidates = append(candidates, copyTodoLocked(t))
		}
	}
	s.todos.mu.RUnlock()
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].ID < candidates[j].ID })
	for _, c := range candidates {
		s.maybeEmitTodoReady(ctx, c)
	}
}
