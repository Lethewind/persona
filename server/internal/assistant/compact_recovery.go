package assistant

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/autocompact"
	"github.com/nwverse/persona/server/internal/assistant/conversation/mainchat"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/matter/truth"
	"github.com/nwverse/persona/server/internal/assistant/promisecheck"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/compaction"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/prompts"
)

const compactRecoveryBytes = 6 * 1024

type compactRecoveryData = prompts.CompactRecovery

// compactRecoverySource reads only records in this managed conversation's scope. Agent outcomes are deliberately
// excluded from user decisions. Thread/card/manual choices retain their own durable provenance.
func (s *Service) compactRecoverySource(ctx context.Context, p ContextParams) compactRecoveryData {
	out := compactRecoveryData{Unknown: "scope"}
	if p.SessionID == "" || len(p.RecoveryID) > 128 {
		return out
	}
	cfg := s.settings(ctx)
	main := cfg.Main == p.SessionID && cfg.mainRouteMachine() == p.MachineID
	leader := s.runtimeLeadEligible(ctx, p.SessionID) && s.sameMachine(p.MachineID, s.directionMachine(ctx, cfg, p.SessionID))
	loadErr := s.ensureTodosLoaded(ctx)
	worker, isWorker := s.todos.activeTodo([2]string{p.MachineID, p.SessionID})
	// The owner's other conversations read their own scope, as a leader does, once the budget admits them (#24669).
	if !main && !leader && !isWorker && s.compactRecoveryBudget(ctx, p) == 0 {
		return out
	}
	todos, hidden := s.recoveryTodos(ctx, p.SessionID, main, worker, isWorker)
	if hidden == nil {
		out.Unknown = "visibility"
		return out
	}
	slices.SortFunc(todos, func(a, b Todo) int {
		if c := b.UpdatedAt.Compare(a.UpdatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	waits := truth.Read(ctx, waitHost{s, todos, p.MachineID, p.SessionID, loadErr, hidden, nil})
	waits.Apply(&out)
	out.Waits = s.approvalDurable().AppendOwnPendingMessageSendWaits(ctx, out.Waits, p.MachineID, p.SessionID, s.physicalAliases)
	slugs := []string{}
	lead := p.SessionID
	if isWorker {
		if id, _, ok := s.directionForTodo(ctx, worker); ok {
			lead = id
		}
	}
	if d := s.directions().Of(lead); d != nil && d.EndedAt == nil {
		for _, line := range strings.Split(d.Notes, "\n") {
			out.Rules = append(out.Rules, prompts.RecoveryEntry{Source: "direction/" + lead + "/notes", Text: line})
		}
		if d.Project != "" {
			slugs = append(slugs, d.Project)
		}
	}
	if (main || leader) && cfg.Prompt.WorkGuide() {
		out.Rules = append(out.Rules, prompts.RecoveryEntry{
			Source: "protocol/persona-work",
			Text:   segmentrotate.DefaultWorkGuideProtocolSummary(answerLanguage(s.hello(ctx).Locale)),
		})
	}
	// Keep the notes whole so a prepared recovery can use the setting in effect when it renders.
	out.About = s.notes(ctx)
	var decisions []db.TodoDecisionRow
	recentStore, bulk := s.todoDB().(interface {
		TodoDecisionsSince(context.Context, time.Time) ([]db.TodoDecisionRow, error)
	})
	scope := map[string]bool{}
	for _, t := range todos {
		if isAskTodo(t.ID) {
			continue
		}
		scope[t.ID] = true
		if t.DoneAt == nil && t.CancelledAt == nil {
			state := fmt.Sprintf("%s\nstage=%s", t.Title, t.Stage)
			if t.Supervision != nil {
				state += "\ndone_when: " + strings.Join(t.Supervision.DoneWhen, "; ") + "\nstate=" + t.Supervision.State
			}
			for _, a := range t.Agents {
				state += fmt.Sprintf("\nsession=%s/%s", a.MachineID, a.SessionID)
			}
			if notes := truth.Notes(t.Notes); notes != "" {
				state += "\n" + notes
			}
			out.Active = append(out.Active, prompts.RecoveryEntry{Source: "todo/" + t.ID, Text: state})
			if t.Project != "" && !slices.Contains(slugs, t.Project) {
				slugs = append(slugs, t.Project)
			}
		}
		if st := s.todoDB(); st != nil && (isWorker || !bulk) {
			rows, err := st.ListTodoDecisions(ctx, t.ID, false)
			if err != nil {
				s.logf("compact recovery: decisions unavailable for %s", t.ID)
				continue
			}
			for _, r := range rows {
				if isWorker || !r.CreatedAt.Before(time.Now().AddDate(0, 0, -7)) {
					decisions = append(decisions, r)
				}
			}
		}
	}
	if bulk && !isWorker {
		rows, err := recentStore.TodoDecisionsSince(ctx, time.Now().AddDate(0, 0, -7))
		if err == nil {
			for _, r := range rows {
				if scope[r.TodoID] {
					decisions = append(decisions, r)
				}
			}
		} else {
			s.logf("compact recovery: recent decisions unavailable")
		}
	}
	seenDecisions := truth.Decisions(&out, decisions, normalizeMemoryLine)
	if !isWorker {
		projectSlug := ""
		if leader {
			projectSlug, _ = s.leaderBoundProject(ctx, p.SessionID)
		}
		ledger := s.visibleLedgerUserDecisions(ctx, p.MachineID, p.SessionID, main, projectSlug)
		if main && loadErr == nil && s.mainStateAllowed(ctx, p.MachineID, p.SessionID) {
			state := mainchat.NewRollingState(p.MachineID, p.SessionID, time.Now().In(s.location(ctx)), todos)
			state.Decisions(decisions)
			out.MainState = s.mainState(ctx, p.MachineID, p.SessionID, state, ledger)
		}
		for _, entry := range formatLedgerDecisions(ledger.Entries, leaderDecisionsMax) {
			if norm := normalizeMemoryLine(entry.Text); norm != "" && !seenDecisions[norm] {
				seenDecisions[norm] = true
				out.Decisions = append(out.Decisions, entry)
			}
		}
	}
	if leader {
		if _, projectEntries := s.leaderProjectMemoryEntries(ctx, p.MachineID, p.SessionID); len(projectEntries) > 0 {
			out.State = append(out.State, projectEntries...)
		}
		if _, kbEntries := s.leaderKBMemoryEntries(ctx, p.MachineID, p.SessionID); len(kbEntries) > 0 {
			out.State = append(out.State, kbEntries...)
		}
	}
	if e, err := s.knowledge.Get(ctx); err == nil && e != nil {
		for _, slug := range slugs {
			project := e.FindProject(slug)
			if project == nil || !project.Live() {
				continue
			}
			state := e.Store.ProjectSummary(project.Slug, 2000)
			source := "project/" + project.Slug + "/summary.md"
			autocompact.AppendLegacy(&out, project.Slug, e.Store.Path(kb.KindProject, project.Slug, "STATE.md"))
			if state == "" {
				state = project.OneLine
			}
			out.State = append(out.State, prompts.RecoveryEntry{Source: source, Text: state})
		}
	}
	if ctx.Err() != nil {
		out.Unknown = "timeout"
	}
	return out
}

// Platform-owned roles and the owner's other Assistant conversations (not guests) get recovery. A machine/session
// pair must match the recorded owner.
func (s *Service) compactRecoveryBudget(ctx context.Context, p ContextParams) int {
	if p.SessionID == "" || len(p.RecoveryID) > 128 {
		return 0
	}
	cfg := s.settings(ctx)
	if cfg.Main == p.SessionID && cfg.mainRouteMachine() == p.MachineID {
		return compactRecoveryBytes
	}
	if s.runtimeLeadEligible(ctx, p.SessionID) && s.sameMachine(p.MachineID, s.directionMachine(ctx, cfg, p.SessionID)) {
		return compactRecoveryBytes
	}
	if s.ensureTodosLoaded(ctx) == nil {
		if _, ok := s.todos.activeTodo([2]string{p.MachineID, p.SessionID}); ok {
			return 3 * 1024
		}
	}
	if p.MachineID == cfg.MachineID && !s.isGuest(ctx, p.MachineID, p.SessionID) {
		if c, ok := s.session(ctx, p.MachineID, p.SessionID); ok && c.Assistant {
			return compactRecoveryBytes
		}
	}
	return 0
}

type compactRecoveryCache = autocompact.Cache

func (s *Service) prepareCompactRecovery(ctx context.Context, p ContextParams) {
	if s.isGuest(ctx, p.MachineID, p.SessionID) || s.compactRecoveryBudget(ctx, p) == 0 {
		return
	}
	key := [2]string{p.MachineID, p.SessionID}
	caller, _ := ctx.Value(logicalhistory.LogicalAuthenticatedKey{}).(logicalhistory.LogicalAuthenticated)
	s.compactRecovery.Prepare(ctx, key, caller.Epoch, func(ctx context.Context) compactRecoveryData { return s.compactRecoverySource(ctx, p) })
}

func (s *Service) compactRecoveryContext(ctx context.Context, p ContextParams) ContextResult {
	if p.RecoveryID == "" || s.schedule().CleanRoundSession(p.SessionID) || s.isGuest(ctx, p.MachineID, p.SessionID) || s.visitor(ctx, p.MachineID, p.SessionID) != "" {
		return ContextResult{}
	}
	budget := s.compactRecoveryBudget(ctx, p)
	if budget == 0 {
		return ContextResult{}
	}
	var data compactRecoveryData
	cached := false
	if p.RecoveryOnly {
		caller, _ := ctx.Value(logicalhistory.LogicalAuthenticatedKey{}).(logicalhistory.LogicalAuthenticated)
		data, cached = s.compactRecovery.Load([2]string{p.MachineID, p.SessionID}, caller.Epoch)
	}
	if !cached {
		data = s.compactRecoverySource(ctx, p)
	} else if data.MainState != "" && !s.mainStateAllowed(ctx, p.MachineID, p.SessionID) {
		data.MainState = ""
	}
	if p.RecoveryOnly {
		if entry, ok := s.topics().RecoveryEntry(ctx, p); ok {
			state := make([]prompts.RecoveryEntry, 0, len(data.State)+1)
			state = append(state, entry)
			state = append(state, data.State...)
			data.State = state
		}
	}
	if s.promiseCheckEligible(ctx, p.MachineID, p.SessionID) {
		data.Promises = promisecheck.Recovery(ctx, s.store(), p.MachineID, p.SessionID, string(s.lang(ctx)))
	}
	data.Evidence = compaction.Restore(p.Checkpoint, s.compactionProfile(ctx, p))
	cfg := s.settings(ctx)
	return ContextResult{RecoveryID: p.RecoveryID, Recovery: truth.Assemble(answerLanguage(s.hello(ctx).Locale), p.RecoveryID, data, budget, cfg.Prompt.ContextDedup())}
}

type waitHost struct {
	s            *Service
	todos        []Todo
	machine, sid string
	loadErr      error
	hidden       map[string]bool
	lists        machineSessions
}

func (h waitHost) ReadWaits(ctx context.Context, p *truth.Projection) {
	s := h.s
	if h.loadErr != nil {
		p.Missing("todos")
	}
	s.askTodos.Lock()
	if !s.loadAskTodosLocked(ctx) {
		p.Missing("questions")
	}
	questions := slices.Clone(s.askTodos.List())
	s.askTodos.Unlock()
	lists := h.lists
	if lists == nil {
		lists = machineSessions{}
	}
	refs := map[a2aRef][]string{}
	if h.machine != "" && h.sid != "" {
		refs[a2aRef{h.machine, h.sid}] = []string{h.sid}
	}
	cfg := s.settings(ctx)
	if !s.accept.Ready(ctx) {
		p.Missing("acceptance")
		return
	}
	var queued map[string]*PlanTask
	if slices.ContainsFunc(h.todos, func(t Todo) bool { return t.DoneAt == nil && t.CancelledAt == nil }) {
		var err error
		if queued, err = s.queuedTodoTasks(ctx); err != nil {
			p.MissingLaunch()
		}
	}
	for _, t := range h.todos {
		if ctx.Err() != nil {
			return
		}
		if t.CancelledAt != nil {
			continue
		}
		if a, readable, ok := s.accept.Read(t.ID); !readable {
			p.Missing("acceptance")
		} else if ok && a.AcceptedAt.IsZero() && a.Waits(taskFacts(t), cfg.Permissions.SavedPolicy(), false) {
			p.Acceptance(t.ID, a.IsDecision(), a.Held())
		}
		if t.DoneAt != nil {
			continue
		}
		if s.taskStartInFlight(t.ID) || queued[t.ID] != nil && todoWaitsForStart(t, queued[t.ID].Queue.QueuedAt) && truth.QueuedLaunchActive(queued[t.ID].Queue.Key, queued[t.ID].Skipped, queued[t.ID].Error) {
			p.Launching(t.ID)
		}
		if t.Origin != "" && currentDelivery(t).WaitsForOwner() {
			p.Approval(t.ID)
		}
		agents := s.taskAgentsIn(ctx, t, lists)
		if !cardlessAgentsReachable(t, lists) {
			p.Unreachable(t.ID)
		}
		for _, a := range t.Agents {
			if a.ReleasedAt == nil && a.DismissedAt == nil {
				ref := a2aRef{a.MachineID, a.SessionID}
				refs[ref] = append(refs[ref], t.ID)
			}
		}
		for _, c := range agents {
			c.State = c.FoldedState()
			group := snapshotAgentGroup(c, time.Now())
			p.Worker(t.ID, c, group == snapshotAgentAwaiting, group == snapshotAgentUnread)
		}
	}
	// Question to-dos deliberately have no origin. Scope them by the asker
	// recorded in the question book, including workers of visible tasks.
	main := cfg.Main
	open := func(id string) bool {
		t, ok := s.todoNow(id)
		return ok && t.DoneAt == nil && t.CancelledAt == nil
	}
	for _, a := range askround.SnapshotLines(questions, time.UTC, time.Now(), len(questions), open, func(askTodo) bool { return false }) {
		related := refs[a2aRef{a.AskerMachine, a.Asker}]
		if !h.hidden[a.Asker] && (len(related) > 0 || h.sid == main && h.machine == cfg.mainRouteMachine()) {
			p.Ask(a.TodoID, related...)
		}
	}
	plans, err := s.openTaskPlans(ctx)
	if err != nil {
		p.Missing("plans")
	}
	for _, plan := range plans {
		supervisors := planSnapshotRow(plan, time.UTC).Supervisors
		if h.hidden[plan.Conversation] || slices.ContainsFunc(supervisors, func(id string) bool { return h.hidden[id] }) {
			continue
		}
		if h.sid == main || plan.Conversation == h.sid || slices.Contains(supervisors, h.sid) {
			var related []string
			for _, task := range plan.Tasks {
				related = append(related, task.ReuseTodo, task.TodoID)
			}
			p.Plan(plan.ID, related...)
		}
	}
	if len(refs) == 0 {
		return
	}
	if batch, ok := s.store().(truth.ParticipantReader); ok {
		truth.ReadParticipants(ctx, p, batch, refs, func(r a2aRef) db.A2AParticipant {
			return db.A2AParticipant{Owner: a2aSessionCaller(r).Owner, Machine: r.Machine, Session: r.Session}
		})
		return
	}
	st, err := s.a2aStore()
	if err != nil {
		p.Missing("a2a")
		return
	}
	for ref, ids := range refs {
		p.ReadA2A(ctx, st, a2aSessionCaller(ref).Owner, ref.Machine, ref.Session, ids)
	}
}

func (s *Service) recoveryTodos(ctx context.Context, sid string, main bool, worker Todo, isWorker bool) ([]Todo, map[string]bool) {
	todos := s.todos.recoveryTasks(sid, main, worker.ID, isWorker)
	hidden := s.privateSeats(ctx, sid)
	todos = slices.DeleteFunc(todos, func(t Todo) bool {
		return hidden[t.Origin] || hidden[t.DirectionID] || hidden[t.ConversationID] || t.Supervision != nil && hidden[t.Supervision.Supervisor]
	})
	return todos, hidden
}

// RollingState reads the old main conversation while it is still selected.
// Unlike the owner's general recovery view, this crosses a conversation boundary.
func (h mainChatHost) RollingState(ctx context.Context, machine, sid string) string {
	s := h.s
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if !s.mainStateAllowed(ctx, machine, sid) || s.ensureTodosLoaded(ctx) != nil {
		return ""
	}
	hidden := s.privateSeats(ctx, sid)
	if hidden == nil {
		return ""
	}
	state := mainchat.NewRollingState(machine, sid, time.Now().In(s.location(ctx)), s.todos.segmentTasks(sid, hidden))
	state.ReadDecisions(ctx, s.todoDB())
	return s.mainState(ctx, machine, sid, state, s.visibleLedgerUserDecisions(ctx, machine, sid, true, ""))
}

func (s *Service) mainStateAllowed(ctx context.Context, machine, sid string) bool {
	cfg, ok := s.savedSettings(ctx)
	if !ok || sid == "" || sid != cfg.Main || machine != s.effective(ctx, cfg).mainRouteMachine() || !s.canReadPersonalMemory(ctx, machine, sid) {
		return false
	}
	if other, known := s.notOwnerSession(ctx, machine, sid); !known || other {
		return false
	}
	space, known := s.conversationSpace(ctx, sid)
	return known && space == "" && !s.supervisionRoleOf(ctx, sid).IsLeader()
}

func (s *Service) mainState(ctx context.Context, machine, sid string, state *mainchat.RollingState, ledger assembled) string {
	state.Ledger(ledger.Entries, ledger.Sensitive)
	if row, ok := s.session(ctx, machine, sid); ok && row.Assistant && runSpace(row) == "" {
		state.Workflows(row.Workflows)
	}
	if sc, err := s.schedule().LockedSchedule(ctx); err == nil {
		state.Followups(sc.Tasks)
		sc.Mu.Unlock()
	}
	if ctx.Err() != nil {
		return ""
	}
	return state.Summary()
}
