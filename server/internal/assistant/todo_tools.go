package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/briefingadapt"
	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistant/outboundonce"
	"github.com/nwverse/persona/server/internal/assistant/ownercard"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/reworkescalation"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/tododir"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The assistant's tools on Persona's todos (#1683, docs/assistant/todos.md "The assistant's todo tools"): list, read,
// create, change, complete, reopen and delete them, as the apps do through /api/v1/todos. Deleting a to-do is confirmed
// on the phone, and reopening a task or a to-do with Agents is confirmed too. Completing a to-do asks on the phone only
// when it has a real side effect: crossing conversation/supervisor ownership or stopping/closing a live or hanging
// linked Agent (tasks_close.go). Plain to-dos and same-session to-dos with no active Agents complete directly. A health
// conversation still asks before anything leaves its space (outboundGate). In autonomous mode a trusted caller's
// card with no privacy boundary or live work runs audited instead (autonomy/todo_gate.go). Plain todos only: work for
// an agent still goes through task_plan.

// The tools' descriptions and arguments are in prompts/mcp/todo (todo_list … todo_delete; tools.go lists them).

func (s *Service) toolTodo(ctx context.Context, machine, self, name string, args json.RawMessage) (string, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return "", fmt.Errorf("the todos can't be read now (%v): try again later", err)
	}
	switch name {
	case "todo_list":
		return s.listTodoTool(ctx, machine, self, args)
	case "todo_get":
		return s.toolTodoGet(ctx, machine, self, args)
	case "todo_create":
		return s.toolTodoCreate(ctx, machine, self, args)
	case "todo_update":
		return s.toolTodoUpdate(ctx, machine, self, args)
	case "todo_complete", "todo_reopen", "task_complete", "task_reopen":
		return s.toolTodoDone(ctx, machine, self, name, args)
	case "todo_delete":
		return s.toolTodoDelete(ctx, machine, self, args)
	case "todo_split":
		return s.toolTodoSplit(ctx, args)
	case "todo_merge":
		return s.toolTodoMerge(ctx, args)
	case "todo_external_run":
		return s.toolTodoExternalRun(ctx, args)
	}
	return "", fmt.Errorf("unknown tool %s", name)
}

// ---- reading ----

// toolTodoListFor supports compatibility tests for ordinary lists only. Views require a caller machine.
func (s *Service) toolTodoListFor(ctx context.Context, self string, args json.RawMessage) (string, error) {
	return s.listTodoTool(ctx, "", self, args)
}

func (s *Service) listTodoTool(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	now, loc := time.Now(), s.location(ctx)
	a, err := tododir.ParseListQuery(args, self, now, loc, schedule.ReadToolTime)
	if err != nil {
		return "", err
	}
	if a.View() != "" {
		if !s.isMain(ctx, self) || !s.canReadPersonalMemory(ctx, machine, self) {
			return "", errors.New("attention views require the main conversation")
		}
		board := briefTaskPort{s: s}.BoardRows(ctx, string(s.botLang(ctx)), s.webBase(ctx), now)
		open := briefTodoPort{s: s}.OpenProgressTodos(ctx)
		return cmp.Or(briefingadapt.AttentionSummary(s.attentionNow(ctx), now.In(loc), board, open, a.View(), a.Depth(), a.Limit(), true), `{"attention":{}}`), nil
	}
	convID := a.Conversation()
	withAgents, filterAgents := a.AgentFilter()
	project := ""
	if p := a.Project(); p != "" {
		slug, err := s.todoProject(ctx, p)
		if err != nil {
			return "", err
		}
		project = slug
	}

	list, err := projectBookRows(ctx, &s.todos, nil, func(t *Todo) bool {
		return a.MatchesRow(t.Depth, t.WaitingKind, t.DoneAt != nil, t.StartError != "", t.IsConcern()) &&
			(project == "" || t.Project == project) &&
			(t.ItemType != db.ItemTypePersonal || !isOutwardReader(ctx)) // the owner's own: not a visitor's
	}, formatOwnedTodo)
	if err != nil {
		return "", err
	}
	list = slices.DeleteFunc(list, func(t Todo) bool {
		by, hasDue := t.DueBy(loc)
		if !a.MatchesDue(by, hasDue) || a.OverdueOnly() && !t.Overdue(now, loc) || filterAgents && withAgents != todoHasAgents(t) {
			return true
		}
		if convID != "" && !s.todoMatchesConversation(ctx, t, convID) {
			return true
		}
		return !a.MatchesText(t.Title, t.Notes)
	})
	sortTodosByDue(list, loc, prioritizeOwnerRequestsOf(s.settings(ctx)))

	if len(list) == 0 {
		return "No to-dos match.", nil
	}
	var b strings.Builder
	lifecycle := askround.ToolLifecycle(ctx, s, &s.askTodos)
	fmt.Fprintf(&b, "%d to-do(s), times in %s:\n", len(list), loc)
	for i, t := range list {
		if i == a.Limit() {
			fmt.Fprintf(&b, "… and %d more: filter, or raise limit (at most 200).\n", len(list)-a.Limit())
			break
		}
		b.WriteString("- " + todoLine(t, now, loc) + "\n")
		b.WriteString(lifecycle.ListNote(t.ID, t.DoneAt, t.ReopenedAt, now))
		if n := oneLine(t.Notes); n != "" {
			b.WriteString("  notes: " + clip(n, 160) + "\n")
		}
	}
	return b.String(), nil
}

func (s *Service) toolTodoGet(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	t, err := s.toolTodoArg(ctx, args)
	if err != nil {
		return "", err
	}
	now, loc := time.Now(), s.location(ctx)
	var b strings.Builder
	b.WriteString(todoLine(t, now, loc) + "\n")
	if t.DoneAt == nil {
		task, err := s.readinessPlan(ctx, t)
		if err != nil {
			s.logf("todo %s: read placement wait: %v", t.ID, err)
		} else if reason := s.placementWaitReason(ctx, &task); reason != "" {
			fmt.Fprintf(&b, "placement wait: %s\n", reason)
		} else if task.Placement != nil && len(activeTodoAgents(t)) == 0 {
			switch task.Placement.effectiveStatus() {
			case placementStatusPending:
				if target := task.Placement.attemptedMachine(); target != "" {
					fmt.Fprintf(&b, "placement: pending on %s (no session started yet)\n", target)
				}
			case placementStatusFailed:
				if t.StartError == "" && !isOutwardReader(ctx) { // an outward reader's, as task_get: no start errors
					if target := task.Placement.attemptedMachine(); target != "" {
						fmt.Fprintf(&b, "placement: failed on %s (%s)\n", target, firstNonEmpty(task.Placement.Error, task.Placement.Reason, "start failed"))
					} else {
						fmt.Fprintf(&b, "placement: failed (%s)\n", firstNonEmpty(task.Placement.Error, task.Placement.Reason, "start failed"))
					}
				}
			}
		}
	}
	fmt.Fprintf(&b, "created %s, updated %s\n", t.CreatedAt.In(loc).Format(toolTimeLayout), t.UpdatedAt.In(loc).Format(toolTimeLayout))
	if isAskTodo(t.ID) {
		a, ok := s.askTodoOf(ctx, t.ID)
		b.WriteString(askround.AskTodoGetText(a, ok, askround.OpenLifecycle(ctx, s)[t.ID], loc, toolTimeLayout, t.DoneAt, t.ReopenedAt, now))
		b.WriteString(a.CheckNote(machine, self, isOutwardReader(ctx)))
	}
	if t.Audience != "" {
		fmt.Fprintf(&b, "audience: %s\n", t.Audience)
	}
	if brief, ok := s.tbriefs.OfTodo(s, t.ID); ok {
		fmt.Fprintf(&b, "scope_revision: %s\n", brief.ScopeRevision().Format(time.RFC3339Nano))
	}
	if t.FollowUpStartFailed() {
		fmt.Fprintf(&b, "follow-up start failed %s: prior round remains open; task_retry retries the follow-up start, or task_review reviews the prior round\n", t.DoneAt.In(loc).Format(toolTimeLayout))
	} else if t.FailedStart() {
		// Stored done (#1077), but nothing was done: it is open and waits on the owner, as the app shows it (#10365).
		fmt.Fprintf(&b, "did not start %s: not done, it still waits on the owner; task_retry starts it again (optionally with "+
			"another launcher), or task_plan with this todo_id takes it up\n", t.DoneAt.In(loc).Format(toolTimeLayout))
	} else if t.DoneAt != nil {
		fmt.Fprintf(&b, "done %s", t.DoneAt.In(loc).Format(toolTimeLayout))
		if t.DoneBy != "" {
			fmt.Fprintf(&b, " (by %s: %s)", t.DoneBy, clip(oneLine(t.DoneReason), 200))
		}
		b.WriteString("\n")
	}
	if t.StartError != "" && !isOutwardReader(ctx) {
		fmt.Fprintf(&b, "failed to start: %s\n", clip(oneLine(t.StartError), 200))
	}
	if t.ExternalRun != nil {
		fmt.Fprintf(&b, "external run: %s/%s %s", t.ExternalRun.Source, clip(oneLine(string(t.ExternalRun.RunID)), 160), t.ExternalRun.Status)
		if t.ExternalRun.Summary != "" {
			fmt.Fprintf(&b, " — %s", clip(oneLine(t.ExternalRun.Summary), 200))
		}
		if t.ExternalRun.URL != "" {
			fmt.Fprintf(&b, " (%s)", t.ExternalRun.URL)
		}
		fmt.Fprintf(&b, ", updated %s\n", t.ExternalRun.UpdatedAt.In(loc).Format(toolTimeLayout))
	}
	if t.RemindAt != nil && t.RemindedAt != nil {
		fmt.Fprintf(&b, "reminder pushed %s\n", t.RemindedAt.In(loc).Format(toolTimeLayout))
	}
	if t.IsConcern() {
		fmt.Fprintf(&b, "a concern the user raised in conversation %s: it closes only with concern_report\n", t.Origin)
	} else if t.Origin != "" {
		fmt.Fprintf(&b, "a task from conversation %s", t.Origin)
		if t.PlanID != "" {
			fmt.Fprintf(&b, " (plan %s)", t.PlanID)
		}
		b.WriteString("\n")
	}
	if t.ConversationID != "" {
		fmt.Fprintf(&b, "conversation_id: %s\n", t.ConversationID)
	}
	if t.WaitingKind != "" {
		fmt.Fprintf(&b, "waiting: %s", t.WaitingKind)
		if t.WaitingOn != "" {
			fmt.Fprintf(&b, " — %s", clip(oneLine(t.WaitingOn), 200))
		}
		b.WriteString("\n")
	}
	if t.Stage != "" || t.PRURL != "" {
		if _, canonical := s.store().(todoRepositoryStore); canonical {
			fmt.Fprintf(&b, "stage %s\n", cmpOr(t.Stage, "-"))
		} else {
			fmt.Fprintf(&b, "stage %s %s\n", cmpOr(t.Stage, "-"), t.PRURL)
		}
	}
	if t.Phase != "" {
		fmt.Fprintf(&b, "phase: %s\n", t.Phase)
	}
	if t.WaitState != nil {
		if raw, err := json.Marshal(t.WaitState); err == nil {
			fmt.Fprintf(&b, "wait_state: %s\n", raw)
		}
	}
	if t.Supervision != nil {
		fmt.Fprintf(&b, "supervision.state: %s\n", t.Supervision.StateOf(t))
		b.WriteString(s.reworkReceipts(ctx, t, false))
		if t.Supervision.AutoReview != nil {
			b.WriteString(codereview.FormatTodoGetSection(t.Supervision.AutoReview.ViewInput(t.ID, now.UTC()), loc, codereview.BudgetLimits(s.reviewConfig(ctx)).MaxDuration))
		}
		if parked := t.Supervision.ParkedOf(); parked != nil {
			if raw, err := json.Marshal(parked); err == nil {
				fmt.Fprintf(&b, "supervision.parked: %s\n", raw)
			}
		}
	}
	if strings.TrimSpace(t.Notes) != "" {
		b.WriteString("notes:\n" + clip(strings.TrimSpace(t.Notes), 4000) + "\n")
	}
	if n := t.Supervision.UnconfirmedOwnerInstructions(t.Agents); t.DoneAt == nil && n > 0 &&
		s.canReviewLedger(ctx, self, t, t.Supervision) {
		fmt.Fprintf(&b, "unconfirmed_owner_instructions: %d\n", n)
	}
	if received := s.investigationReceivedFindings(t.ID); len(received) > 0 {
		slices.SortFunc(received, func(a, b todobook.ReceivedFinding) int {
			if order := strings.Compare(a.ParentID(), b.ParentID()); order != 0 {
				return order
			}
			return strings.Compare(a.Finding().ID, b.Finding().ID)
		})
		body, err := json.Marshal(received)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "received_investigation_findings: %s\n", body)
		b.WriteString("For explicit owner cancellation, its supervisor may use task_review verdict=cancelled with owner_cancel_decision_id from this follow-up and a note; it must also supervise the sources. This records owner abandonment on each source finding without completion. Otherwise the parent to-do's supervisor must dispose of each received finding with task_review verdict=findings and findings_review (for example, owner_drop_decision_id).\n")
	}
	if t.Supervision != nil {
		if report := t.Supervision.Investigation; !report.UnreportedEmpty() {
			body, err := json.Marshal(report)
			if err != nil {
				return "", err
			}
			fmt.Fprintf(&b, "investigation_findings: %s\n", body)
		}
		b.WriteString("done_when (current reports, not a task acceptance):\n")
		for i, c := range t.Supervision.Criteria {
			fmt.Fprintf(&b, "%d. [%s] %s", i+1, c.State, c.Criterion)
			if c.By != "" {
				fmt.Fprintf(&b, " — %s", c.By)
			}
			if c.At != nil {
				fmt.Fprintf(&b, " at %s", c.At.In(loc).Format(toolTimeLayout))
			}
			if c.Evidence != "" {
				fmt.Fprintf(&b, "\n   %s", c.Evidence)
			}
			if len(c.Artifacts) > 0 {
				artifacts, err := json.Marshal(c.Artifacts)
				if err != nil {
					return "", err
				}
				fmt.Fprintf(&b, "\n   artifacts: %s", artifacts)
			}
			b.WriteString("\n")
		}
	}
	if t.Responsible != nil {
		fmt.Fprintf(&b, "responsible: %s %q", t.Responsible.Kind, clip(oneLine(t.Responsible.Name), 120))
		if hints := todolist.FormatResponsibleHints(t.Responsible); hints != "" {
			fmt.Fprintf(&b, " (%s)", hints)
		}
		b.WriteString("\n")
	}
	if len(t.Agents) > 0 {
		b.WriteString("agents:\n")
		for _, ag := range t.Agents {
			state := "no longer works on it"
			if ag.ReleasedAt == nil {
				state = "works on it"
				if c, ok := s.session(ctx, ag.MachineID, ag.SessionID); ok && c.Status != "" {
					state += ", " + string(c.Status)
				}
			}
			fmt.Fprintf(&b, "- %s/%s %q %s\n", ag.MachineID, ag.SessionID, clip(oneLine(ag.Title), 80), state)
		}
	}
	if a, ok := s.accept.Ask(t.ID); ok && a.Open(taskFacts(t)) && !a.Ended(taskFacts(t), "") &&
		a.RecheckAt.IsZero() && !ownerDecisionReturned(t.Supervision) {
		if dismissed, err := s.dismissals.Dismissed(ctx, t.ID, currentDecisionReview(t)); err == nil && !dismissed {
			fmt.Fprintf(&b, "pending user decision (needs_user, asked_at: %s): %s\n", a.AskedAt.UTC().Format(time.RFC3339Nano), a.Reason)
			if a.Recommend != "" {
				fmt.Fprintf(&b, "  recommended: %s\n", a.Recommend)
			}
			for _, o := range a.Options {
				fmt.Fprintf(&b, "  - %s: %s\n", o.Label, o.LeadsTo)
			}
		}
	}
	if st := s.todoDB(); st != nil && !isOutwardReader(ctx) { // an outward reader's: none of the owner's decisions
		if ds, err := st.ListTodoDecisions(ctx, t.ID, false); err == nil && len(ds) > 0 {
			b.WriteString("decisions in force:\n")
			for _, d := range ds {
				question := d.Question
				if _, earlier := earlierOutcomeSummary(t, d); earlier {
					question = "Earlier phase outcome"
				}
				fmt.Fprintf(&b, "- [%s] %s → %s", d.ID, clip(oneLine(question), 160), clip(oneLine(d.Choice), 160))
				if at, ok := completionOfDecision(d); ok {
					_, earlier := earlierPhase(t, d)
					phase := "current completion"
					if earlier {
						phase = "earlier phase"
					}
					fmt.Fprintf(&b, " [%s: %s; %s/%s]", phase, at.In(loc).Format(toolTimeLayout), d.SourceMachine, d.SourceSession)
				}
				if r := oneLine(d.Reason); r != "" {
					fmt.Fprintf(&b, " (%s)", clip(r, 160))
				}
				b.WriteString("\n")
			}
		}
	}
	if _, ok := s.store().(todoRepositoryStore); ok && !isOutwardReader(ctx) { // nor the repositories and their links
		set, err := s.readTodoRepositoriesForTool(ctx, machine, self, t.ID)
		if err != nil {
			return "", err
		}
		b.WriteString(formatTodoRepositoryContext(set))
	}
	return b.String(), nil
}

// ---- writing ----

func (s *Service) toolTodoCreate(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	var a struct {
		Title              string          `json:"title"`
		Notes              string          `json:"notes"`
		Due                string          `json:"due"`
		Remind             string          `json:"remind"`
		Depth              string          `json:"depth"`
		Priority           string          `json:"priority"`
		Project            string          `json:"project"`
		Kind               string          `json:"kind"`
		Audience           string          `json:"audience"`
		DirectionID        string          `json:"direction_id"`
		ConversationID     string          `json:"conversation_id"`
		WaitingKind        string          `json:"waiting_kind"`
		WaitingOn          string          `json:"waiting_on"`
		ItemType           string          `json:"item_type"`
		PartOf             json.RawMessage `json:"part_of"`
		After              json.RawMessage `json:"after"`
		BlockedByPR        []string        `json:"blocked_by_pr"`
		RepositoryBindings json.RawMessage `json:"repository_bindings"`
		TopicMessageID     string          `json:"topic_message_id"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", fmt.Errorf("arguments: %w", err)
	}
	title := strings.TrimSpace(a.Title)
	if title == "" {
		return "", errors.New("title is required")
	}
	if a.TopicMessageID != "" {
		if a.Due != "" || a.Remind != "" || a.Priority != "" || a.Depth != "" || a.Project != "" || a.Kind != "" ||
			a.Audience != "" || a.DirectionID != "" || a.ConversationID != "" || a.WaitingKind != "" || a.WaitingOn != "" ||
			a.PartOf != nil || a.After != nil || a.RepositoryBindings != nil ||
			len(a.BlockedByPR) > 0 {
			return "", errors.New("creating a Lark topic to-do takes only title, notes and topic_message_id")
		}
		run, ok := s.decidingTopicRun(ctx, machine, self, a.TopicMessageID)
		if !ok {
			return "", errors.New("topic_message_id must identify a pending Lark topic message for this main conversation")
		}
		if ok, outcome, err := s.outboundGate().Confirm(ctx, machine, self, "todo_create", "", title, args); err != nil || !ok {
			return todoNotAllowed(outcome, err)
		}
		id, err := s.larkModule().DecideTopicTodo(ctx, run, title, strings.TrimSpace(a.Notes))
		if t, ok := s.todoNow(id); err == nil && ok {
			return tododir.AppendReceiptLink(id, t.Title, todoLink(s.webBase(ctx), id)), nil
		}
		return id, err
	}

	if err := repository.CheckToolRows(a.RepositoryBindings, "repository_bindings."); err != nil {
		return "", err
	}
	bindings, err := parseCreateBindings(a.RepositoryBindings)
	if err != nil {
		return "", err
	}
	if err := s.resolveCreateBindings(ctx, bindings); err != nil { // before the store, outside todos.writing
		return "", s.taskRepositoryToolError(ctx, err)
	}
	kind, err := tododir.Kind(a.Kind)
	if err != nil {
		return "", err
	}
	if kind == db.KindConcern && !s.isMain(ctx, self) {
		return "", errConcernMain
	}
	now, loc := time.Now(), s.location(ctx)
	saved := func(t Todo, hint string) string {
		base := todoLine(t, now, loc) + tododir.SavedReceipt(s.savedStatus(ctx, t.ID), tododir.UnknownArgs(args, a)) + hint
		return tododir.AppendReceiptLink(base, t.Title, todoLink(s.webBase(ctx), t.ID))
	}
	var plan db.TodoEdit
	if err := schedule.SetToolDue(&plan, a.Due, now, loc); err != nil {
		return "", err
	}
	if err := schedule.SetToolRemind(&plan, a.Remind, now, loc); err != nil {
		return "", err
	}
	pr, err := todoPriority(a.Priority)
	if err != nil {
		return "", err
	}
	if err := assistantwire.ValidateDepth(a.Depth); err != nil {
		return "", err
	}
	plan.Priority, plan.Depth = &pr, &a.Depth
	aud, err := todoAudience(a.Audience)
	if err != nil {
		return "", err
	}
	plan.Audience = &aud
	if dir := strings.TrimSpace(a.DirectionID); dir != "" {
		if err := s.checkTodoDirectionLabel(ctx, dir); err != nil {
			return "", err
		}
		plan.DirectionID = &dir
	}
	if conv, err := tododir.ResolveToolConversationID(a.ConversationID, self); err != nil {
		return "", err
	} else if conv != "" {
		plan.ConversationID = &conv
	}
	if plan.WaitingKind, plan.WaitingOn, err = tododir.WaitingPlan(a.WaitingKind, a.WaitingOn); err != nil {
		return "", err
	}
	blockers, err := parseBlockedByPRURLs(a.BlockedByPR)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(a.ItemType) != "" {
		it, err := todoItemType(a.ItemType)
		if err != nil {
			return "", err
		}
		plan.ItemType = &it
	}
	a.Project = s.inheritedProject(ctx, self, a.Project) // #31854
	if err := s.setTodoProject(ctx, &a.Project, &plan); err != nil {
		return "", err
	}
	pieces, err := pieceArgs(a.PartOf, a.After)
	if err != nil {
		return "", err
	}
	if pieces.set() && kind == db.KindConcern {
		return "", errors.New("a concern is no piece of a request: leave part_of and after out")
	}
	links, err := s.checkPieces("", pieces)
	if err != nil {
		return "", err
	}
	plan.PartOf, plan.After = links.PartOf, links.After
	row := newPlannedTodo(title, strings.TrimSpace(a.Notes), plan)
	row.Kind = kind
	if t, ok := s.openTodoLike(title, kind, plan); ok {
		if err := checkTodoCreateRetry(ctx, s.listTodoBlockers, t, row, bindings, blockers); err != nil {
			return "", err
		}
		return "Already there, not created again: " + saved(t, ""), nil
	}
	leader, piece, replenishTurn := false, false, false
	if kind == db.KindConcern {
		if s.todoDB() == nil {
			return "", fmt.Errorf("the concern could not be saved, nothing changed: %w", errConcernNoStore)
		}
		row.Origin = s.settings(ctx).Main
	} else {
		target := ""
		if aud == "" && plan.DirectionID == nil && (plan.ConversationID == nil || *plan.ConversationID == self) {
			target = machine
		}
		if ok, outcome, err := s.outboundGate().ConfirmTo(ctx, machine, self, target, "", false, "todo_create", "", title, args); err != nil || !ok {
			return todoNotAllowed(outcome, err)
		}
		leader = s.supervisionRoleOf(ctx, self).IsLeader()
		piece = !leader && row.PartOf != "" && self != "" && s.workerRefusal(ctx, machine, self) == nil
		if leader || piece {
			row.Origin, row.Quiet, row.ItemType = self, s.quietTask(ctx, self), tododir.CreatedItemType(row.ItemType, self, "")
		}
		if row.WaitingKind == db.WaitingKindExternal && row.WaitingOn != "" && row.ConversationID == "" {
			row.ConversationID = self
		}
		sameDir := strings.TrimSpace(row.DirectionID) == "" || strings.TrimSpace(row.DirectionID) == self
		if leader && sameDir && s.autopullReplenishTurnActive(machine, self) {
			replenishTurn = true
			row.Notes = appendAutopullReplenishMarker(row.Notes)
		}
	}
	if !replenishTurn && s.verifiedOwnerRequestTurn(ctx, machine, self) {
		row.OwnerRequested = true
		row.OwnerPriorityOverride = row.Priority == db.PriorityLow
	}
	t, duplicate, err := s.insertToolTodo(ctx, row, plan, bindings, blockers)
	if err != nil {
		return "", fmt.Errorf("the to-do could not be saved, nothing changed: %w", err)
	}
	if !leader && !duplicate {
		t = s.reconcileUndispatchedWait(ctx, t, now)
	}
	switch {
	case duplicate:
		return "Already there, not created again: " + saved(t, ""), nil
	case kind == db.KindConcern:
		return "Concern recorded (it stays open until you report its outcome with concern_report): " + saved(t, ""), nil
	case leader:
		t, err = s.assignNewDirectionTodo(ctx, t)
		if err != nil {
			return "", fmt.Errorf("the to-do could not be saved, nothing changed: %w", err)
		}
		if replenishTurn {
			s.recordAutopullReplenishTodoCreated(ctx, self, t.ID)
		}
		t = s.reconcileUndispatchedWait(ctx, t, now)
		return "Created under your direction (you supervise it; to have an Agent do it, use task_plan with todo_id " + t.ID +
			"): " + saved(t, reuseHintText("todo_create", s.activeReuseHints(ctx, self, 3))), nil
	case piece:
		return "Created as a piece of " + t.PartOf + " (to have an Agent do it when its turn comes, use task_plan with todo_id " + t.ID +
			"): " + saved(t, ""), nil
	default:
		return "Created: " + saved(t, reuseHintText("todo_create", s.activeReuseHints(ctx, self, 3))), nil
	}
}

func (s *Service) toolTodoUpdate(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	var a struct {
		assistantwire.TodoUpdateFields
		OutwardReply *outwardAnnotation `json:"outward_reply"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", fmt.Errorf("arguments: %w", err)
	}
	t, ok, readErr := s.todo(ctx, strings.TrimSpace(a.ID.String()))
	if readErr != nil {
		return "", readErr
	}
	if !ok {
		return "", fmt.Errorf("no to-do %q: todo_list has their ids", a.ID)
	}
	if seat, _ := s.activeSupervisor(ctx, self); seat.IsSpace() && supervisorOf(t) != "" && supervisorOf(t) != self && !s.governsSpaceTask(ctx, self, t) {
		return "", errors.New("the task is supervised by another conversation")
	}
	now, loc := time.Now(), s.location(ctx)
	var outward outboundReply
	if a.OutwardReply != nil {
		var err error
		outward, err = a.OutwardReply.reply(t, now)
		if err != nil {
			return "", err
		}
	}
	expected, err := ownercard.ClaimTaskEdit(ctx, machine, self, ownercard.LegacyTodoUpdateTool, args)
	if err != nil {
		return "", err
	}
	e := db.TodoEdit{ExpectedUpdatedAt: expected, Depth: a.Depth.Edit()}
	changed := e.Depth != nil
	for _, f := range []struct {
		name string
		raw  json.RawMessage
		set  func(string) error
	}{
		{"title", a.Title, func(v string) error {
			v = strings.TrimSpace(v)
			if v == "" {
				return errors.New("title can't be empty")
			}
			e.Title = &v
			return nil
		}},
		{"notes", a.Notes, func(v string) error { v = strings.TrimSpace(v); e.Notes = &v; return nil }},
		{"due", a.Due, func(v string) error { e.SetDue = true; return schedule.SetToolDue(&e, v, now, loc) }},
		{"remind", a.Remind, func(v string) error { e.SetRemind = true; return schedule.SetToolRemind(&e, v, now, loc) }},
		{"priority", a.Priority, func(v string) error { pr, err := todoPriority(v); e.Priority = &pr; return err }},
		{"project", a.Project, func(v string) error { return s.setTodoProject(ctx, &v, &e) }},
		{"audience", a.Audience, func(v string) error { aud, err := todoAudience(v); e.Audience = &aud; return err }},
		{"direction_id", a.DirectionID, func(v string) error {
			dir := strings.TrimSpace(v)
			e.DirectionID = &dir
			seat, _ := s.activeSupervisor(ctx, dir)
			if a.TransferSupervision && (seat.IsSpace() || s.isMain(ctx, dir) || s.restoreOriginAllowed(ctx, self, t, dir)) {
				return nil // #33509 live origin-side return
			}
			return s.checkTodoDirectionLabel(ctx, dir)
		}},
		{"conversation_id", a.ConversationID, func(v string) error {
			conv, err := tododir.ResolveToolConversationID(v, self)
			if err == nil {
				e.ConversationID = &conv
			}
			return err
		}},
		{"waiting_kind", a.WaitingKind, func(v string) error { wk, err := tododir.WaitingKind(v); e.WaitingKind = &wk; return err }},
		{"waiting_on", a.WaitingOn, func(v string) error { won := strings.TrimSpace(v); e.WaitingOn = &won; return nil }},
		{"item_type", a.ItemType, func(v string) error {
			it, err := todoItemType(v)
			e.ItemType = &it
			return err
		}},
	} {
		v, set, err := tododir.OptionalText(f.raw, f.name)
		if err == nil && set {
			err = f.set(v)
		}
		if err != nil {
			return "", err
		}
		changed = changed || set
	}
	pieces, err := pieceArgs(a.PartOf, a.After)
	if err != nil {
		return "", err
	}
	if pieces.set() && t.IsConcern() {
		return "", errors.New("a concern is no piece of a request: leave part_of and after out")
	}
	links, err := s.checkPieces(t.ID, pieces)
	if err != nil {
		return "", err
	}
	e.PartOf, e.After = links.PartOf, links.After
	changed = changed || !pieces.empty()
	if !a.SourceCheck() && !changed && !a.TransferSupervision && a.OutwardReply == nil {
		return "", errors.New(tododir.NotSaved(tododir.UnknownArgs(args, a)) + "nothing to change: give title, notes, due, remind, depth, priority, project, audience, direction_id, conversation_id, waiting_kind, waiting_on, part_of, after, transfer_supervision or outward_reply")
	}
	if err := taskapp.ValidateWaitingEdit(t.WaitingKind, t.WaitingOn, e); err != nil {
		return "", err
	}
	if e.WaitingOn != nil && *e.WaitingOn != "" && (e.WaitingKind != nil && *e.WaitingKind == db.WaitingKindExternal || e.WaitingKind == nil && t.WaitingKind == db.WaitingKindExternal) && len(t.Agents) == 0 && t.Origin == "" && t.ConversationID == "" && e.ConversationID == nil {
		e.ConversationID = &self
	}
	var move tododir.MovePlan
	if a.TransferSupervision {
		if move, err = s.planTodoSupervisionMove(ctx, self, t, e.DirectionID); err != nil {
			return "", err
		}
	}
	if e.DirectionID != nil {
		if seat, _ := s.activeSupervisor(ctx, *e.DirectionID); seat.IsSpace() || s.isMain(ctx, *e.DirectionID) {
			*e.DirectionID = ""
		}
	}
	if ok, outcome, err := s.outboundGate().Confirm(ctx, machine, self, "todo_update", "", t.Title, args); err != nil || !ok {
		return todoNotAllowed(outcome, err)
	}
	if a.SourceCheck() {
		if expected != nil || isOutwardReader(ctx) {
			return "", errors.New("only a direct check from the asking conversation is allowed")
		}
		var prior *askTodo
		var runID string
		if !s.isMain(ctx, self) && !s.outwardReader(ctx, machine, self) {
			runID, prior = s.routineChecks(ctx).Report(ctx, s, &s.askTodos, machine, self, t.ID, now, s.privateSeats(ctx, self))
		}
		s.todos.writing.Lock()
		if cur, ok := s.todoNow(t.ID); !ok || cur.ReopenedAt != nil {
			prior = nil
		}
		receipt, err := askround.RecordCheck(ctx, s, &s.askTodos, machine, self, t.ID, args, now, s.snapshotStale, prior, runID)
		s.todos.writing.Unlock()
		if err != nil {
			return "", err
		}
		s.askChanged(ctx)
		if a.AskSuperseded == nil {
			return receipt, nil
		}
		if _, err := s.toolVisibilityRefusal(ctx, machine, self, "todo_complete", true); err != nil || t.ReopenedAt != nil || t.Supervision != nil ||
			s.todoCompleteNeedsConfirm(ctx, t, self) || s.taskCloseActivityError(ctx, t, now) != nil || s.tasks.turns.CloseDeclineError(ctx, t.ID, t.DoneAt != nil) != nil {
			return askround.SupersededPending, nil
		}
		reason := i18n.T(s.lang(ctx), "assistant-todos.ask_superseded")
		return askround.RetireSuperseded(ctx, askerCloseHost{s: s}, machine, self, t.ID, t.Title, now, t.UpdatedAt, reason, s.outboundGate(), func(ectx context.Context, e db.TodoEdit) error {
			_, err := s.editTodoChecked(ectx, t.ID, e, true, todoBlockerBindings{}, func(cur Todo) error {
				if cur.DoneAt != nil || cur.ReopenedAt != nil || !cur.UpdatedAt.Equal(t.UpdatedAt) {
					return errors.New("question changed before retirement")
				}
				return s.tasks.turns.CloseDeclineError(ectx, cur.ID, cur.DoneAt != nil)
			})
			return err
		})
	}
	if e.Priority != nil && t.OwnerRequested && tododir.PriorityDemoted(*e.Priority) && s.verifiedOwnerRequestTurn(ctx, machine, self) {
		override := true
		e.OwnerPriorityOverride = &override
	}
	out := t
	if changed {
		out, err = s.editTodo(ctx, t.ID, e)
		if err != nil {
			return "", fmt.Errorf("the change could not be saved, nothing changed: %w", err)
		}
	}
	notMoved := ""
	if move.Target() != "" {
		if out, notMoved = s.moveTodoSupervision(ctx, out, move); notMoved != "" && changed {
			notMoved = "Fields saved. " + notMoved
		}
	}
	if a.OutwardReply != nil {
		if _, err := s.prepareOutbound(ctx, outward, a.OutwardReply.SentAt); err != nil {
			return "", fmt.Errorf("outward reply receipt not recorded; retry recording it without resending: %w", err)
		}
		if err := s.finishOutbound(ctx, outward, a.OutwardReply.SentAt); err != nil {
			return "", fmt.Errorf("outward reply receipt not recorded; retry recording it without resending: %w", err)
		}
		out, _ = s.todoNow(t.ID)
	}
	out = s.reconcileUndispatchedWait(ctx, out, now)
	receipt := "Updated: " + todoLine(out, now, loc) + tododir.SavedReceipt(s.savedStatus(ctx, out.ID), tododir.UnknownArgs(args, a))
	if notMoved != "" {
		receipt += "\n" + notMoved
	}
	if a.DirectionID != nil || a.ConversationID != nil || a.TransferSupervision {
		for _, line := range s.todoOwnershipNotes(ctx, out, a.TransferSupervision && move.Target() == "", notMoved != "") {
			receipt += "\n" + line
		}
	}
	return receipt, nil
}

func todoDirRef(t Todo) tododir.TodoRef {
	return tododir.NewTodoRef(t.ID, t.Title, t.Origin, t.DirectionID, t.ConversationID, supervisorOf(t), t.Supervision != nil, t.ClosedForGood())
}

func (s *Service) checkTodoDirectionLabel(ctx context.Context, dir string) error {
	return tododir.CheckDirectionLabel(dir, func(id string) bool { return s.isLeader(ctx, id) })
}

func (s *Service) planTodoSupervisionMove(ctx context.Context, self string, t Todo, label *string) (tododir.MovePlan, error) {
	cfg := s.settings(ctx)
	check := func(target string) error {
		if err := s.transferTarget(ctx, cfg, target); err == nil || s.restoreOriginAllowed(ctx, self, t, target) {
			return nil
		}
		return s.transferTarget(ctx, cfg, target)
	}
	var intent string
	if t.Supervision != nil {
		intent = t.Supervision.TransferID
	}
	return tododir.PlanSupervisionMove(self, cfg.Main, todoDirRef(t).WithinScope(s.governsSpaceTask(ctx, self, t)), label,
		func(id string) bool { return s.isMain(ctx, id) },
		func(id string) bool { return s.supervisionRoleOf(ctx, id).IsLeader() },
		func(id string) string { return s.conversationPhrase(ctx, id) }, check, intent)
}

func (s *Service) moveTodoSupervision(ctx context.Context, t Todo, move tododir.MovePlan) (out Todo, notMoved string) {
	s.supervise.routingMu.Lock()
	defer s.supervise.routingMu.Unlock()
	live, ok := s.todoNow(t.ID)
	switch {
	case !ok:
		return t, "Supervision was not transferred: the to-do is gone."
	case live.ClosedForGood():
		return live, "Supervision was not transferred: the to-do is closed."
	case live.Supervision == nil:
		return live, "Supervision was not transferred: the to-do has no supervision ledger any more."
	}
	describe := func(id string) string { return s.conversationPhrase(ctx, id) }
	var err error
	moved, blockedBy := live, ""
	if live.Supervision.Supervisor == move.Target() && live.Supervision.TransferID != "" && move.RequireSupervisor() == move.Target() {
		err = s.transferPendingAsks(ctx, live)
	} else {
		moved, blockedBy, err = s.transferTaskLocked(ctx, live, move.Target(), move.RequireSupervisor())
	}
	if err != nil {
		if cur, ok := s.todoNow(t.ID); ok {
			live = cur
		}
		return live, fmt.Sprintf("Supervision was not transferred: %v.%s", err, tododir.StillSupervisedSuffix(cmp.Or(supervisorOf(live), live.Origin), describe))
	}
	if blockedBy != "" {
		return moved, fmt.Sprintf("Supervision was not transferred: %s took it over in the meantime.%s",
			describe(blockedBy), tododir.StillSupervisedSuffix(cmp.Or(supervisorOf(moved), moved.Origin), describe))
	}
	if cur, ok := s.todoNow(t.ID); ok {
		moved = cur
	}
	return moved, ""
}

func (s *Service) todoOwnershipNotes(ctx context.Context, t Todo, noLedgerAsked, notMoved bool) []string {
	return tododir.OwnershipNotes(todoDirRef(t), noLedgerAsked, notMoved,
		func(id string) bool { return s.isLeader(ctx, id) },
		func(id string) bool {
			d, _, loaded := s.directions().Snapshot(ctx, id)
			return loaded && d.Outside != nil
		},
		func(id string) string { return s.conversationPhrase(ctx, id) })
}

func (s *Service) toolTodoDone(ctx context.Context, machine, self, name string, args json.RawMessage) (string, error) {
	complete := name == "todo_complete" || name == "task_complete"
	reason := ""
	if complete {
		var rerr error
		if reason, rerr = tododir.CompleteReason(args); rerr != nil {
			return "", rerr
		}
	} else {
		req, err := taskapp.ParseReopenArgs(args)
		if err != nil {
			return "", err
		}
		if req.Resume() {
			return s.reopenAndResumeTodo(ctx, machine, self, req)
		}
	}
	t, err := s.toolTodoArg(ctx, args)
	if err != nil {
		return "", err
	}
	now, loc := time.Now(), s.location(ctx)
	if complete == (t.DoneAt != nil) {
		return "Nothing to do, it already is: " + todoLine(t, now, loc), nil
	}
	if complete && t.IsConcern() {
		return "", fmt.Errorf("%s is a concern: it closes only when you report its outcome to the user with concern_report", t.ID)
	}
	approvalTool := "todo_reopen"
	needsConfirm := todoHasWork(t)
	// A question's to-do (#18759): the conversation that asked closes it itself when the user answered in the chat or
	// later work overtook it, and is not told it was dropped; one asked as irreversible is the owner's to confirm. A
	// record that can't be read changes nothing rather than skip that (askround.PlanAskerClose; this is its adapter).
	askerClose, questionCard := false, false
	var askerDecide *db.TodoDecisionRow
	if complete {
		approvalTool = "todo_complete"
		if t.Supervision != nil && !isAskTodo(t.ID) && !isOutsideDecisionTodo(t.ID) {
			brief, _ := s.tbriefs.CommittedOfTodo(s, t.ID)
			links, issues, excluded, _, err := s.todoLinkedDeliveryRefs(ctx, t.ID, t.PRURL)
			if err != nil {
				return "", err
			}
			if taskapp.RequiresDeliveryPR(brief.CompletionModeNow) || len(issues) > 0 || len(deliveryPRURLs(t, links, excluded, s.settings(ctx).PRValidation)) > 0 {
				return "", fmt.Errorf("task %s has a supervised delivery; use task_review to verify it before closing", t.ID)
			}
		}
		if err := s.taskCloseActivityError(ctx, t, now); err != nil {
			return "", s.taskCloseToolError(ctx, err, taskCloseGuideComplete)
		}
		needsConfirm = s.todoCompleteNeedsConfirm(ctx, t, self)
		var decide *db.TodoDecisionRow
		askerClose, questionCard, decide, err = askround.PlanClose(ctx, askerCloseHost{s: s}, machine, self, t.ID, now, reason)
		if err != nil {
			return "", err
		}
		askerClose, askerDecide = askerClose || decide != nil, decide // a decision waiting goes instead (FinishAskerClose relays it)
		needsConfirm = needsConfirm || questionCard
	}
	if needsConfirm {
		key := "assistant-todos.reopen_card"
		if complete {
			key = "assistant-todos.complete_card"
			if questionCard && !todoHasWork(t) {
				key = "assistant-todos.question_close_card"
			}
		}
		said, err := s.confirmTodoCard(ctx, machine, self, approvalTool, i18n.T(s.lang(ctx), key, i18n.Args{"title": clip(t.Title, 80)}), args, t.ID, questionCard)
		if err != nil || said != "" {
			return said, err
		}
	} else if ok, outcome, err := s.outboundGate().Confirm(ctx, machine, self, approvalTool, "", t.Title, args); err != nil || !ok {
		return todoNotAllowed(outcome, err)
	}
	var out Todo
	askerNote := ""
	edit := askround.DoneEdit(complete, reason, complete && askerClose && askerDecide == nil && !needsConfirm)
	if askerClose {
		// Both the asker's close and the owner's waiting decision go through one claim; askround.FinishAskerClose runs
		// the whole sequence (claim, edit under the close mark, then the asker's close, the owner's decision, or the
		// claim given back) and this stays its root adapter.
		note, claimed, finishErr := askround.FinishAskerClose(ctx, askerCloseHost{s: s}, t.ID, t.Title, askerDecide,
			func(ectx context.Context) (bool, error) {
				edited, err := s.editTodoWithCloseActivity(ectx, t.ID, edit, complete)
				if err == nil {
					out = edited
				}
				return err == nil, err
			})
		if !claimed {
			// the record can't be read (an error) or the question is claimed or over (nothing changed: note says so)
			return note, finishErr
		}
		askerNote, err = note, finishErr
	} else {
		out, err = s.editTodoWithCloseActivity(ctx, t.ID, edit, complete)
	}
	if err != nil {
		return "", fmt.Errorf("the change could not be saved, nothing changed: %w", s.taskCloseToolError(ctx, err, taskCloseGuideComplete))
	}
	if complete && s.supervisedTaskRecoveryEnabled(ctx) {
		if recErr := s.ResetSupervisedTaskRecovery(ctx, t.ID); recErr != nil {
			s.logf("todo %s: reset restart recovery: %v", t.ID, recErr)
		}
	}
	if complete {
		return "Completed: " + todoLine(out, now, loc) + askerNote + s.supervisorBacklogHint(ctx, self, out.ID), nil
	}
	return "Reopened: " + todoLine(out, now, loc), nil
}

func (s *Service) toolTodoDelete(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	batch, err := taskapp.ResolveDeleteBatch(args, func(id string) (string, bool) {
		todo, ok := s.todoNow(id)
		return todo.Title, ok
	})
	if err != nil {
		return "", err
	}
	said, err := s.confirmTodoCard(ctx, machine, self, "todo_delete", batch.Confirmation(s.lang(ctx)), args, "", false)
	if err != nil || said != "" {
		return said, err
	}
	return batch.Delete(ctx, s.deleteTodo)
}

// confirmTodoCard asks the phone before a todo change worded as summary: "" when the user allows it, else what the
// model is told (nothing changed).
func (s *Service) confirmTodoCard(ctx context.Context, machine, self, tool, summary string, args json.RawMessage, todoID string, hardProtected bool) (string, error) {
	now := time.Now().UTC()
	class := proto.DecisionDirection
	if tool == "todo_delete" || hardProtected {
		class = proto.DecisionIrreversible
	}
	ix := proto.Interaction{ID: "ix_" + randomHex(6), MachineID: machine, SessionID: self, Kind: proto.IxPermission, ToolName: tool,
		Summary: summary, ToolInput: args, SessionTitle: "Persona", DecisionClass: class, CreatedAt: now, ExpiresAt: now.Add(15 * time.Minute)}
	if conv, ok := s.session(ctx, machine, self); ok {
		ix.Cwd = conv.Cwd
	}
	if autonomy.ExecuteTodoManage(ctx, s.autonomyEngine(), s.store(), s.autonomousCaller(ctx, machine, self), ix, todoID, func() bool { return s.isPrivacySpaceOutbound(ctx, ix) }, s.todoManageGuard(ctx, machine)) {
		return "", nil // autonomous: a trusted caller, no privacy boundary and no live work, audited first (todo_gate.go)
	}
	r, err := s.ask(ctx, ix)
	if errors.Is(err, errUserSpoke) {
		return "The user wrote in the conversation instead of confirming: nothing changed.", nil
	}
	if err != nil {
		return "", err
	}
	if tool == "todo_complete" && r.UserDenied() {
		id := todoID
		turn := s.accept.BeginTurn(id)
		defer turn.End()
		s.tasks.completionMu.Lock()
		defer s.tasks.completionMu.Unlock()
		if cur, ok := s.todoNow(id); ok && cur.DoneAt == nil {
			if err := s.tasks.turns.RecordCloseDecline(context.WithoutCancel(ctx), id, time.Now().UTC()); err != nil {
				return "", fmt.Errorf("the user declined and nothing changed, but the decline could not be saved: %w", err)
			}
		}
	}
	if r.Allow == nil || !*r.Allow {
		return outboundonce.NotDone(r.Outcome(), "The user declined on the phone: nothing changed.", "nothing changed"), nil
	}
	return "", nil
}

// todoNotAllowed is what a health conversation is told when a change did not get out of the space (outcome: how the
// card ended, outboundonce.Gate): the user's decline only when they declined it themselves, else nobody answered.
func todoNotAllowed(outcome string, err error) (string, error) {
	if err != nil {
		return "", err
	}
	return outboundonce.NotDone(outcome, "The user did not allow it on the phone: nothing changed.", "nothing changed"), nil
}

// ---- helpers ----

// toolTodoArg is the todo the arguments' id names.
func (s *Service) toolTodoArg(ctx context.Context, args json.RawMessage) (Todo, error) {
	var a struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return Todo{}, fmt.Errorf("arguments: %w", err)
	}
	t, ok, err := s.todo(ctx, strings.TrimSpace(a.ID))
	if err != nil {
		return Todo{}, err
	}
	if !ok {
		return Todo{}, fmt.Errorf("no to-do %q: todo_list has their ids", a.ID)
	}
	return formatOwnedTodo(*t.Told(ctx, s.taskRunLinks)), nil
}

// openTodoLike is an open todo with this title, the due date of plan and its project: a create retried (or a list of
// to-dos handed in twice) is not made twice.
func (s *Service) openTodoLike(title, kind string, plan db.TodoEdit) (Todo, bool) {
	probe := Todo{}
	probe.SetPlan(db.TodoRow{DueAt: plan.DueAt, DueDate: plan.DueDate})
	if plan.Project != nil {
		probe.Project = *plan.Project
	}
	candidate, ok := s.todos.openTodoLike(title, kind, probe.DueDate, probe.Project, probe.DueAt)
	if !ok {
		return Todo{}, false
	}
	return formatOwnedTodo(candidate), true
}

func (b *todoBook) openTodoLike(title, kind, dueDate, project string, dueAt *time.Time) (Todo, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return todobook.OpenTodoLike(b.todos, title, kind, dueDate, project, dueAt)
}

// todoHasAgents: agents work or worked on t (the ones the user dismissed do not count).
func todoHasAgents(t Todo) bool {
	return slices.ContainsFunc(t.Agents, func(a TodoAgent) bool { return a.DismissedAt == nil })
}

// todoHasWork reports whether reopening t needs confirmation because it has supervised, Agent, or external work.
func todoHasWork(t Todo) bool {
	return t.Origin != "" || t.Supervision != nil || todoHasAgents(t) || externalRunActive(t.ExternalRun)
}

// todoManageGuard is autonomy.TodoGuard over the to-dos now: a to-do todoPolicyBlocked keeps behind the owner is private,
// one with a live Agent is active, one with an active external run sets externalRun, and one that is gone sets all three.
func (s *Service) todoManageGuard(ctx context.Context, hintMachine string) autonomy.TodoGuard {
	return func(id string) (bool, bool, bool) {
		t, ok := s.todoNow(id)
		return !ok || s.todoPolicyBlocked(ctx, hintMachine, t), !ok || s.todoHasActiveAgents(ctx, t), !ok || externalRunActive(t.ExternalRun)
	}
}

// todoCompleteNeedsConfirm reports whether completing t from session self has a real side effect
// requiring owner confirmation: crossing conversation ownership or closing work with a live or hanging
// Agent or an active external run. Health-space outbound confirmation still runs via outboundGate.
func (s *Service) todoCompleteNeedsConfirm(ctx context.Context, t Todo, self string) bool {
	return tododir.CompleteCrossSession(supervisorOf(t), t.Origin, self) || externalRunActive(t.ExternalRun) || s.todoHasActiveAgents(ctx, t)
}

func sortTodosByDue(list []Todo, loc *time.Location, boost ...bool) {
	on := len(boost) > 0 && boost[0]
	slices.SortStableFunc(list, func(a, b Todo) int {
		ad, aok := a.DueBy(loc)
		bd, bok := b.DueBy(loc)
		return tododir.CompareByDueWithOwnerPriority(on, a.DoneAt != nil, b.DoneAt != nil, ad, bd, aok, bok,
			a.OwnerRequested, a.OwnerPriorityOverride, a.Priority, b.OwnerRequested, b.OwnerPriorityOverride, b.Priority, a.CreatedAt, b.CreatedAt)
	})
}

const toolTimeLayout = "2006-01-02 Mon 15:04"

func todoLine(t Todo, now time.Time, loc *time.Location) string {
	active := 0
	for _, a := range t.Agents {
		if a.ReleasedAt == nil && a.DismissedAt == nil {
			active++
		}
	}
	var respKind, respName, extSrc, extRun, extStatus, reviewSuffix string
	if t.Responsible != nil {
		respKind, respName = t.Responsible.Kind, t.Responsible.Name
	}
	if t.ExternalRun != nil {
		extSrc, extRun, extStatus = t.ExternalRun.Source, string(t.ExternalRun.RunID), string(t.ExternalRun.Status)
	}
	if t.Supervision != nil && t.Supervision.AutoReview != nil {
		reviewSuffix = codereview.FormatTodoLineSuffix(t.Supervision.AutoReview.ViewInput(t.ID, now.UTC()), codereview.DefaultMaxDuration)
	}
	if t.Depth != "" {
		reviewSuffix += " [depth=" + t.Depth + "]"
	}
	return tododir.FormatLine(tododir.NewLineInput(
		t.ID, t.Title, t.Priority, t.Project, t.StartError != "", t.DoneAt != nil, t.IsConcern(), t.Origin != "" || t.Supervision != nil,
		pieceLine(t), todoDue(t, now, loc), reviewSuffix, t.RemindAt, t.RemindedAt != nil, active,
		t.Responsible != nil, respKind, respName, t.ConversationID, t.WaitingKind, t.WaitingOn, t.ExternalRun != nil, extSrc, extRun, extStatus,
	), loc, toolTimeLayout, func(s string, max int) string { return clip(oneLine(s), max) })
}

func todoDue(t Todo, now time.Time, loc *time.Location) string {
	by, ok := t.DueBy(loc)
	return tododir.FormatDue(t.DueAt, t.DueDate, by, ok, t.DoneAt != nil, ok && t.Overdue(now, loc), loc, todobook.DayLayout, toolTimeLayout, ago, schedule.Until)
}

func (s *Service) todoMatchesConversation(ctx context.Context, t Todo, convID string) bool {
	if t.ConversationID == convID {
		return true
	}
	if t.ConversationID != "" {
		return false
	}
	if t.Origin == convID || supervisorOf(t) == convID || (supervisorOf(t) == "" && t.DirectionID != "" && t.DirectionID == convID) {
		return true
	}
	if isAskTodo(t.ID) {
		if a, ok := s.askTodoOf(ctx, t.ID); ok && askround.AskTodoMatchesConversation(a, convID) {
			return true
		}
	}
	// Match tasks whose agents are covered by convID's custody chain (e.g. a space lead listing its space's tasks),
	// without matching unrelated tasks via main's global fallback.
	if s.isMain(ctx, convID) {
		return false
	}
	for _, a := range t.Agents {
		if ctx.Err() != nil {
			return false
		}
		if a.MachineID != "" && a.SessionID != "" && s.custodyIsDescendant(ctx, "", convID, a.MachineID, a.SessionID) {
			return true
		}
	}
	return false
}

func (s *Service) reworkReceipts(ctx context.Context, t Todo, warning bool) string {
	if t.Supervision == nil {
		return ""
	}
	var b strings.Builder
	for i, r := range t.Supervision.Reviews {
		retry := i == len(t.Supervision.Reviews)-1 && t.DoneAt == nil && t.Supervision.State == todobook.ReviewRework && r.Round == t.Supervision.Round && (t.ReopenedAt == nil || !r.At.Before(*t.ReopenedAt))
		b.WriteString(reworkescalation.ReworkReceipt(s.lang(ctx), r.Round, r.Delivery, retry, warning))
	}
	return b.String()
}
