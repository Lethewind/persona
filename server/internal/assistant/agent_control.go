package assistant

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistant/custody"
	"github.com/nwverse/persona/server/internal/assistant/idleclose"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/matter/gate"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/stallpolicy"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// The main conversation in charge of any agent (#5112, docs/assistant/unified-entry.md"Supervision"): stopping and redirecting one
var agentToolNames = assistantwire.AgentToolNames

// AgentTools are the agents' own tools (mcpTools for an agent). wait_until is deliberately excluded from the static
func (s *Service) AgentTools() []proto.Tool {
	names := slices.DeleteFunc(slices.Clone(agentToolNames), func(name string) bool { return name == assistantwire.WaitUntilTool })
	return toolsNamed(names)
}
func isAgentTool(name string) bool {
	for _, n := range agentToolNames {
		if n == name {
			return true
		}
	}
	return false
}
func (s *Service) externalSessionRefusal(ctx context.Context, self string, am Device, c proto.Session) error {
	if c.SourceKind != proto.SourceRuntime || c.StartedByPersona {
		return nil
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return fmt.Errorf("cannot verify the open task assignment of %s on %s (external runtime session, source_kind=%s): %w. Use agent_read instead", agentLabel(c), am.Name, c.SourceKind, err)
	}
	if t, ok := s.openTodoOfAgent(am.ID, c.SessionID); ok && self != "" && (t.Origin == self || supervisorOf(t) == self || s.backgroundSupervises(ctx, self, t)) {
		return nil
	}
	if self != "" && s.sessionInOwnedTaskWorkspace(ctx, self, am.ID, c) {
		return nil
	}
	return fmt.Errorf("%s on %s is an external runtime session (source_kind=%s) that was not started by Persona "+"and is not assigned to an open task of this conversation. Use agent_read instead", agentLabel(c), am.Name, c.SourceKind)
}

// dedicatedTaskWorkspaceTodo finds the Persona to-do that owns the dedicated
func (s *Service) dedicatedTaskWorkspaceTodo(ctx context.Context, machineID, cwd string) (Todo, bool) {
	t, ok, _ := s.dedicatedTaskWorkspaceTodoScan(ctx, machineID, cwd, nil)
	return t, ok
}

// dedicatedTaskWorkspaceTodoWithKey is dedicatedTaskWorkspaceTodo using an
func (s *Service) dedicatedTaskWorkspaceTodoWithKey(ctx context.Context, machineID, cwd string, dirKey func(string) string) (Todo, bool) {
	t, ok, _ := s.dedicatedTaskWorkspaceTodoScan(ctx, machineID, cwd, dirKey)
	return t, ok
}

// dedicatedTaskWorkspaceTodoScan is the strict variant: a plan-query failure is returned so callers can fail Unknown
func (s *Service) dedicatedTaskWorkspaceTodoScan(ctx context.Context, machineID, cwd string, dirKey func(string) string) (Todo, bool, error) {
	if strings.TrimSpace(machineID) == "" || strings.TrimSpace(cwd) == "" {
		return Todo{}, false, nil
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return Todo{}, false, err
	}
	todos := s.todosOf(ctx, "*")
	if len(todos) == 0 {
		return Todo{}, false, nil
	}
	effMachine := s.effectiveBoardMachine(machineID)
	history := s.planHistoryOnce()
	wantCwd := ""
	var best Todo
	bestFound := false
	bestActive := false
	var queryErr error
	for _, t := range todos {
		p, idx, err := s.currentPlanAssignmentIn(ctx, t, history)
		if err != nil {
			// errTaskNotInPlan is ordinary "no dedicated plan"; a real load failure makes ownership Unknown rather than Standalone.
			if !errors.Is(err, errTaskNotInPlan) && queryErr == nil {
				queryErr = err
			}
			continue
		}
		pt := p.Tasks[idx]
		wsDir, dedicated := pt.dedicatedWorkspaceDir()
		if !dedicated {
			continue
		}
		if s.effectiveBoardMachine(pt.Machine) != effMachine {
			continue
		}
		if dirKey == nil {
			dirKey = s.taskDirKey(ctx, machineID)
		}
		if wantCwd == "" {
			wantCwd = dirKey(cwd)
			if wantCwd == "" {
				return Todo{}, false, nil
			}
		}
		if dirKey(wsDir) != wantCwd {
			continue
		}
		active := t.DoneAt == nil || t.failedStart()
		if !bestFound || (active && !bestActive) || (active == bestActive && t.UpdatedAt.After(best.UpdatedAt)) {
			best = t
			bestFound = true
			bestActive = active
		}
	}
	// A best match beats an unrelated candidate query error; the scan error matters only with no match.
	if bestFound {
		return best, true, nil
	}
	return best, bestFound, queryErr
}

// sessionInOwnedTaskWorkspace reports whether an unlinked runtime session c is running inside a dedicated task
func (s *Service) sessionInOwnedTaskWorkspace(ctx context.Context, self, machineID string, c proto.Session) bool {
	if self == "" || c.Assistant || strings.TrimSpace(c.Cwd) == "" {
		return false
	}
	t, ok := s.dedicatedTaskWorkspaceTodo(ctx, machineID, c.Cwd)
	if !ok {
		return false
	}
	return t.Origin == self || supervisorOf(t) == self || s.backgroundSupervises(ctx, self, t) || s.isMain(ctx, self)
}

// isSupersededWorkspaceOrphan reports whether c is an unlinked non-assistant session running inside a Persona-allocated
func (s *Service) isSupersededWorkspaceOrphan(ctx context.Context, machineID string, c proto.Session) bool {
	return s.isSupersededWorkspaceOrphanWithKey(ctx, machineID, c, nil)
}
func (s *Service) isSupersededWorkspaceOrphanWithKey(ctx context.Context, machineID string, c proto.Session, dirKey func(string) string) bool {
	if c.Assistant || strings.TrimSpace(c.SessionID) == "" || strings.TrimSpace(c.Cwd) == "" {
		return false
	}
	canon := s.canonical(machineID)
	if _, linked := s.taskOf(ctx, canon, c.SessionID); linked {
		return false
	}
	t, ok := s.dedicatedTaskWorkspaceTodoWithKey(ctx, machineID, c.Cwd, dirKey)
	if !ok {
		return false
	}
	for _, a := range t.Agents {
		if s.canonical(a.MachineID) == canon && a.SessionID == c.SessionID {
			return false
		}
	}
	return (t.DoneAt != nil && !t.failedStart()) || len(activeTodoAgents(t)) > 0
}

// ---- agent_interrupt ----
var (
	interruptSettleWait  = 15 * time.Second
	interruptSettleEvery = 500 * time.Millisecond
)

// agentNow re-reads agent c on am after a phone confirmation wait (#10827).
func agentNow(ctx context.Context, sessions func(context.Context, string) ([]proto.Session, error), am Device, c proto.Session) (proto.Session, error) {
	list, err := sessions(ctx, am.ID)
	if err != nil {
		return c, fmt.Errorf("could not read %s again after the phone: nothing was stopped or sent: %w", agentLabel(c), err)
	}
	for _, now := range list {
		if now.SessionID == c.SessionID {
			if stoppedAgent(now) {
				return c, fmt.Errorf("%s stopped while the user was asked: nothing to interrupt, and nothing was sent", agentLabel(now))
			}
			return now, nil
		}
	}
	return c, fmt.Errorf("%s is no longer listed on %s: nothing was stopped or sent", agentLabel(c), am.Name)
}

// toolAgentInterrupt stops an agent's turn (session.interrupt) and, with then, sends it the new instruction right after.
func (s *Service) toolAgentInterrupt(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	var a struct {
		Machine   string `json:"machine"`
		SessionID string `json:"session_id"`
		Then      string `json:"then"`
	}
	_ = json.Unmarshal(args, &a)
	am, c, err := s.findAgentFor(ctx, machine, self, a.Machine, a.SessionID, custody.ActionInterrupt())
	if err != nil {
		return "", err
	}
	then := strings.TrimSpace(a.Then)
	if err := s.interruptRefusal(ctx, self, am, c, then); err != nil {
		return "", err
	}
	ownedFollowUp := then != "" && s.ensureTodosLoaded(ctx) == nil && s.ownedAgentFollowUp(ctx, machine, self, am, c)
	confirmedStop := false
	if ownedFollowUp {
		if c, err = s.ownedInterruptTarget(ctx, machine, self, am, c); err != nil {
			return "", err
		}
		confirmedStop = true
	} else {
		summary := i18n.T(s.lang(ctx), "assistant-tasks.interrupt_summary", i18n.Args{"agent": agentLabel(c), "machine": am.Name})
		if then != "" {
			summary += "\n\n" + then
		}
		if ok, outcome, err := s.confirmOutboundTo(ctx, machine, self, am.ID, c.SessionID, false, "agent_interrupt", then, summary, args); err != nil {
			return "", err
		} else if !ok {
			return outboundNotDone(outcome, "The user declined on the phone: the agent goes on as it was.", "the agent goes on as it was"), nil
		}
		if c, err = agentNow(ctx, s.sessions, am, c); err != nil {
			return "", err
		}
		confirmedStop = true
	}
	// The task assignment can change while the phone is waiting.
	if err := s.interruptRefusal(ctx, self, am, c, then); err != nil {
		return "", err
	}
	rel, err := s.custodyRelease(ctx, custodyReleaseRequest{
		CallerMachine: machine, CallerSession: self, Target: am, Session: c, Mode: custody.ReleaseStop(), Tool: "agent_interrupt", Args: args, SystemAuto: confirmedStop})
	if err != nil {
		return "", err
	}
	if rel.DeclinedText != "" {
		return rel.DeclinedText, nil
	}
	if then == "" && rel.Active && !rel.Over {
		s.convergeInterruptedA2ATask(ctx, am.ID, c.SessionID, machine, self)
	}
	working, stopped, over := rel.Active, rel.Settled, rel.Over
	const overSaid = "%s on %s had already ended its turn: nothing was interrupted, and its background work is still running " + "(it can be stopped in the terminal on that computer). Do not tell the user it stopped."
	if then == "" {
		if over {
			return fmt.Sprintf(overSaid, agentLabel(c), am.Name), nil
		}
		if !working {
			return fmt.Sprintf("%s on %s was not working: nothing to stop.", agentLabel(c), am.Name), nil
		}
		if !stopped {
			return fmt.Sprintf("Asked %s on %s to stop, but its turn has not ended yet: it still reads as working after %s. "+"Do not tell the user it stopped; look again with agent_read before counting on it.", agentLabel(c), am.Name, interruptSettleWait), nil
		}
		return fmt.Sprintf("Stopped %s on %s: its turn was cut off, the session stays (agent_send to go on). What it did already is not undone.", agentLabel(c), am.Name), nil
	}
	// The stop takes a moment to land; session.send queues the text if the agent still reads as working, and a
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
	defer cancel()
	// The task or the target's privacy space can change while the stop lands. The task assignment is checked first, so
	err = s.externalSessionRefusal(sctx, self, am, c)
	if err == nil && ownedFollowUp && working {
		c, err = s.ownedInterruptTarget(sctx, machine, self, am, c)
		if err == nil {
			err = s.externalSessionRefusal(sctx, self, am, c)
		}
	}
	if err != nil {
		if working && !over {
			return "", fmt.Errorf("the stop was requested, but the new instruction was withheld: %w", err)
		}
		return "", err
	}
	var sent struct {
		Queued bool `json:"queued"` // the runtime holds it behind a turn still running
	}
	note, err := s.noteAgentSend(sctx, self, am.ID, c.SessionID, "", then) // more from its task's conversation reopens an accepted task (#6726, #7539)
	if err == nil {
		p := sendParams(c.SessionID, then, false)
		p["message_source"] = prompts.SentSource(self, then)
		err = s.call(sctx, am.ID, DeviceSessionSend, p, &sent)
	}
	note.sent(sctx, err) // an unknown answer counts for the agent's next turn: it may still arrive
	if err != nil {
		if working && !over {
			return "", fmt.Errorf("stopped it, but sending the new instruction failed: %w", err)
		}
		return "", err
	}
	if self != "" {
		s.dismissAgentSendReplyTarget(self, SessionRef{MachineID: am.ID, SessionID: c.SessionID}, time.Now())
	}
	if t, ok := s.taskOf(ctx, am.ID, c.SessionID); ok && (t.Origin == self || t.Supervision != nil && t.Supervision.Supervisor == self) {
		// The conversation shows what it told its task, as for agent_send to a task (routed); marked when it cut in, and
		if _, err := s.appendFeed(ctx, self, feedRouted, t.ID, map[string]any{"text": then, "interrupted": working && !over, "from": routedFromAssistant, "machine_id": am.ID, "session_id": c.SessionID}); err != nil {
			s.logf("task %s: routed feed: %v", t.ID, err)
		}
	}
	if over {
		said := fmt.Sprintf(overSaid, agentLabel(c), am.Name)
		if sent.Queued {
			return said + " The new instruction is queued behind what it is doing now and is read when that ends.", nil
		}
		return said + " The new instruction was sent.", nil
	}
	if !working {
		return fmt.Sprintf("%s on %s was not working: sent the new instruction.", agentLabel(c), am.Name), nil
	}
	if !stopped {
		return fmt.Sprintf("Asked %s on %s to stop, but its turn has not ended yet (it still reads as working after %s): the new "+"instruction is queued and is read only when that turn ends. Do not tell the user it stopped; look again with agent_read.", agentLabel(c), am.Name, interruptSettleWait), nil
	}
	if sent.Queued {
		return fmt.Sprintf("Stopped %s on %s; the new instruction is queued behind what it is doing now and is read when that ends. "+"What it did already is not undone.", agentLabel(c), am.Name), nil
	}
	return fmt.Sprintf("Stopped %s on %s and sent the new instruction. What it did already is not undone.", agentLabel(c), am.Name), nil
}
func (s *Service) interruptRefusal(ctx context.Context, self string, am Device, c proto.Session, then string) error {
	if c.Assistant {
		return fmt.Errorf("that is an assistant conversation, not a coding agent: it is the user's to stop")
	}
	if c.SourceKind != "" && (c.Capabilities == nil || !c.Capabilities.Interrupt || then != "" && !c.Capabilities.Send) {
		return fmt.Errorf("this agent can only be read: %s", c.ReadOnlyReason)
	}
	if err := s.externalSessionRefusal(ctx, self, am, c); err != nil {
		return err
	}
	if stoppedAgent(c) { // read-only (#4754): nothing runs to stop; a resume is agent_send's (#8099)
		return fmt.Errorf("%s has already stopped: nothing to interrupt, and nothing was sent. To go on with it and its "+"context, use agent_send with resume true and resume_why; otherwise start a replacement: for its task, task_plan "+"with continues (the task's todo id) and continues_why; for work on no task, agent_start", agentLabel(c))
	}
	return s.exitAllowed(ctx, self, am, c, then, 0)
}
func (s *Service) ownedInterruptTarget(ctx context.Context, machine, self string, am Device, c proto.Session) (proto.Session, error) {
	current, presence, err := s.sessionState(ctx, am.ID, c.SessionID)
	if presence == sessionPresenceUnknown {
		if err != nil {
			return proto.Session{}, agentListUnavailableErr(am.Name, c.SessionID, err)
		}
		return proto.Session{}, agentStateUnknownErr(am.Name, c.SessionID)
	}
	if presence != sessionPresencePresent || current.Assistant || current.HiddenByDirectory() || current.IsDeleted() || runSpace(current) != runSpace(c) || !s.ownedAgentFollowUp(ctx, machine, self, am, current) {
		return proto.Session{}, errors.New("the Agent's supervision or privacy space changed; nothing was sent")
	}
	return current, nil
}

// A blocked or unknown session still needs evidence that the interrupt landed.
func (s *Service) interruptLanded(ctx context.Context, machine string, target proto.Session) bool {
	deadline := time.Now().Add(interruptSettleWait)
	for {
		c, presence, err := s.sessionState(ctx, machine, target.SessionID)
		if err == nil && (presence == sessionPresenceMissing || presence == sessionPresencePresent && idleclose.InterruptConfirmed(target, c)) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(interruptSettleEvery):
		}
	}
}

// ---- agent_supervise ----
func (s *Service) toolAgentSupervise(ctx context.Context, self string, args json.RawMessage) (string, error) {
	var a struct {
		taskContractInput
		Machine       string   `json:"machine"`
		SessionID     string   `json:"session_id"`
		Title         string   `json:"title"`
		Role          string   `json:"role"`
		DoneWhen      []string `json:"done_when"`
		ExpectMinutes int      `json:"expect_minutes"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", fmt.Errorf("arguments: %v", err)
	}
	contract, err := a.validatedContract()
	if err != nil {
		return "", err
	}
	if !s.supervises(ctx, self) && !s.liveSideSupervisor(ctx, self) {
		return "", fmt.Errorf("only the main conversation and a direction's lead supervise agents: from here, send it without a task")
	}
	if a.Role != "" && a.Role != roleLeader {
		return "", errors.New(`role must be "leader" or omitted for a worker`)
	}
	am, c, err := s.findAgentFor(ctx, "", self, a.Machine, a.SessionID, custody.ActionSupervise())
	if err != nil {
		return "", err
	}
	if c.Assistant {
		return "", fmt.Errorf("that is an assistant conversation, not a coding agent")
	}
	if err := s.externalSessionRefusal(ctx, self, am, c); err != nil {
		return "", err
	}
	if !s.supervises(ctx, self) && !s.sideOwnsAgent(ctx, self, am.ID, c.SessionID) {
		return "", fmt.Errorf("only the main conversation and a direction's lead supervise agents other than those " + "this conversation started or supervises: from here, send it without a task")
	}
	if err := s.leadTakeAllowed(ctx, self, am, c); err != nil {
		return "", fmt.Errorf("%w. Nothing changed", err)
	}
	todo, made, err := s.adoptAgentFor(ctx, self, self, am, c, a.Title, "", i18n.T(s.lang(ctx), "assistant-tasks.adopt_notes", i18n.Args{"agent": agentLabel(c), "machine": am.Name, "cwd": c.Cwd}), a.DoneWhen, a.ExpectMinutes, adoptionOptions{govern: true, update: true, role: a.Role, contract: &contract})
	if err != nil {
		return "", err
	}
	if made {
		s.taskCard(ctx, self, todo.ID, wakeActive)
	}
	if a.Role == roleLeader {
		entry := s.adoptedTaskEntry(ctx, am.ID, c)
		note := strings.Join([]string{prompts.RenderTaskHandoff(entry), prompts.RenderTaskLeader(prompts.TaskLeader{Terminal: entry.Terminal()})}, "\n\n")
		params := map[string]any{"session_id": c.SessionID, "text": note, "client_msg_id": "leader-note:" + todo.ID}
		if err := s.call(ctx, am.ID, DeviceSessionSendOnce, params, nil); err != nil {
			return "", fmt.Errorf("task %s has its leader, but delivery of the leader instructions was not confirmed: %w. Retry agent_supervise with the same role", todo.ID, err)
		}
		return fmt.Sprintf("%s leads task %s (%q), supervised by %s. Its leader instructions were sent. done_when %s.", agentLabel(c), todo.ID, todo.Title, s.conversationWords(ctx, todo.Supervision.Supervisor), criteriaWords(nil, todo.Supervision)), nil
	}
	if !made {
		return fmt.Sprintf("%s already works for your task %s (%q): you supervise it, done_when %s.", agentLabel(c), todo.ID, todo.Title, criteriaWords(nil, todo.Supervision)), nil
	}
	sup := cmp.Or(supervisorOf(todo), self)
	return fmt.Sprintf("%s on %s is now your task %s (%q, its card is in the conversation): %s. done_when %s. The agent was not told: "+"if it should work to these criteria or report to its supervisor (report_to_supervisor), tell it with agent_send.", agentLabel(c), am.Name, todo.ID, todo.Title, s.followUpWords(ctx, self, sup), criteriaWords(nil, todo.Supervision)), nil
}

// Space authority follows the dispatching conversation even when its worker runs elsewhere.
func (s *Service) governsSpaceTask(ctx context.Context, self string, t Todo) bool {
	seat, _ := s.activeSupervisor(ctx, self)
	if !seat.IsSpace() || t.Origin == "" {
		return false
	}
	// A transfer to an authoritative supervisor ends the dispatching space's claim.
	sup := supervisorOf(t)
	if sup != "" && sup != self && (s.supervises(ctx, sup) || s.isBackground(ctx, sup)) {
		return false
	}
	space, _ := s.conversationSpace(ctx, t.Origin)
	return s.canGovern(ctx, self, supervisionstore.NewTarget(space, t.Origin, sup))
}

// sideOwnsAgent reports whether side conversation self owns agent machineID/sessionID: it currently supervises its open
func (s *Service) sideOwnsAgent(ctx context.Context, self, machineID, sessionID string) bool {
	if self == "" || s.ensureTodosLoaded(ctx) != nil {
		return false
	}
	if t, ok := s.openTodoOfAgent(machineID, sessionID); ok {
		return s.canGovern(ctx, self, supervisionstore.NewTarget("", t.Origin, supervisorOf(t))) && cmp.Or(supervisorOf(t), t.Origin) == self
	}
	if prev, ok := s.closedTodoOfAgent(machineID, sessionID); ok {
		return prev.Origin == self || prev.Supervision != nil && prev.Supervision.Supervisor == self
	}
	return false
}

// adoptAgent puts agent c of machine am under conversation self's supervision (agent_supervise, agent_send with a
func (s *Service) adoptAgent(ctx context.Context, self string, am Device, c proto.Session, title, prompt, notes string, doneWhen []string, expect int, update bool) (Todo, bool, error) {
	return s.adoptAgentAs(ctx, self, am, c, title, prompt, notes, doneWhen, expect, update, false)
}

// adoptAgentAs is adoptAgent; with quiet the todo it makes is quiet whatever self's own tasks are (an agent that became
func (s *Service) adoptAgentAs(ctx context.Context, self string, am Device, c proto.Session, title, prompt, notes string, doneWhen []string, expect int, update, quiet bool) (Todo, bool, error) {
	return s.adoptAgentFor(ctx, self, self, am, c, title, prompt, notes, doneWhen, expect, adoptionOptions{update: update, quiet: quiet})
}

type adoptionOptions struct {
	govern        bool
	update, quiet bool
	role          string
	contract      *taskContract // set by agent_supervise, including when both options were omitted
}

// adoptAgentFor is adoptAgentAs with the todo's origin and supervisor kept separate (#5732). A side conversation
func (s *Service) adoptAgentFor(ctx context.Context, self, supervisor string, am Device, c proto.Session, title, prompt, notes string, doneWhen []string, expect int, opts adoptionOptions) (Todo, bool, error) {
	if s.assistantsConversation(ctx, am.ID, c) {
		return Todo{}, false, errors.New("that is an assistant conversation, not a coding agent")
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return Todo{}, false, err
	}
	if seat, _ := s.activeSupervisor(ctx, self); opts.govern && seat.IsSpace() {
		s.supervise.routingMu.Lock()
		defer s.supervise.routingMu.Unlock()
	} else {
		opts.govern = false
	}
	// One adoption at a time: two at once would both find the agent on no task and make two.
	s.adoptMu.Lock()
	defer s.adoptMu.Unlock()
	doneWhen, expect = cleanDoneWhen(doneWhen), max(0, min(expect, 24*60))
	if t, ok := s.openTodoOfAgent(am.ID, c.SessionID); ok {
		take := opts.govern && supervisorOf(t) != self
		if take && !s.governsSpaceTask(ctx, self, t) {
			return Todo{}, false, errors.New("the task is outside this supervisor's authority")
		}
		if err := othersTask(c, t, self); err != nil && !take {
			return Todo{}, false, err
		}
		if opts.role == roleLeader {
			if _, _, leads := s.leaderTask(ctx, am.ID, c.SessionID); !leads {
				return Todo{}, false, fmt.Errorf("the Agent already works on open task %s as a worker; the leader role is assigned when adopting an Agent on no open task", t.ID)
			}
		}
		if opts.contract != nil {
			brief, _ := s.briefOfTodo(t.ID)
			if opts.contract.changesFrom(brief) != (taskContract{}) {
				return Todo{}, false, errors.New("this to-do already has a task contract. Use task_scope to change work_mode or completion_mode")
			}
		}
		if take {
			moved, blocked, err := s.transferTaskLocked(ctx, t, self, cmp.Or(supervisorOf(t), t.Origin))
			if err != nil {
				return Todo{}, false, err
			}
			if blocked != "" {
				return Todo{}, false, s.transferRefused(ctx, c, t, blocked)
			}
			t = moved
		}
		if !opts.update {
			return t, false, nil
		}
		// Its criteria change only through the brief's log (task_brief_scope.go): the same rules as task_scope.
		v, err := s.rescope(ctx, t, self, supervisor, "agent_supervise", doneWhen, expect)
		if err != nil {
			return Todo{}, false, err
		}
		t.Supervision = &v
		s.restage(ctx, t.ID, nil) // by its new criteria; a read-only start still holds
		return t, false, nil
	}
	// Adoption does not start the Agent with a read-only constraint.
	if opts.role == roleLeader && len(doneWhen) == 0 {
		return Todo{}, false, errors.New("a writable task leader needs done_when with at least one checkable result")
	}
	previous, continuing := s.closedTodoOfAgent(am.ID, c.SessionID)
	// Only an explicit adoption/takeover continues the closed card's brief. A newly titled agent_send task is new work,
	continuing = continuing && opts.update
	if continuing {
		if succ, ok := s.openSuccessor(previous.ID); ok {
			return Todo{}, false, errContinued(previous.ID, succ)
		}
		if opts.contract != nil {
			brief, _ := s.briefOfTodo(previous.ID)
			if opts.contract.changesFrom(brief) != (taskContract{}) {
				return Todo{}, false, errors.New("a takeover keeps the previous task contract. Adopt the Agent first, then use task_scope to change work_mode or completion_mode")
			}
		}
	} else if opts.contract != nil {
		if err := taskapp.ValidateDeliveryMode(s.deliveryGate(ctx), "", opts.contract.CompletionMode); err != nil {
			return Todo{}, false, err
		}
	}
	title, retitle := s.adoptedTitle(ctx, c, title, prompt)
	row := s.newTaskTodoRow(ctx, "todo_"+randomHex(8), title, notes, self, "", "", "", "", "")
	row.Quiet = opts.quiet || row.Quiet
	if seat, _ := s.activeSupervisor(ctx, supervisor); seat.IsDirection() {
		row.DirectionID = supervisor
	}
	todo, err := s.insertTodo(ctx, row)
	if err != nil {
		return Todo{}, false, err
	}
	if retitle {
		s.nameTodoLater(ctx, todo.ID, title, cmp.Or(strings.TrimSpace(prompt), title))
	}
	var v Supervision
	var rollback *continuationRollback
	if continuing {
		// A takeover inherits the brief and changes its scope before any ledger or Agent link is committed. A rejected
		v, rollback, err = s.continueBriefFor(ctx, self, supervisor, previous, todo, notes, doneWhen, expect)
		if err != nil {
			s.dropContinuation(ctx, todo.ID, rollback, err)
			return Todo{}, false, fmt.Errorf("continue the previous task: %w", err)
		}
	} else {
		v, _, err = s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool {
			v.Supervisor, v.DoneWhen, v.ExpectMinutes = supervisor, doneWhen, expect
			if s.supervisionRoleOf(ctx, supervisor).IsLeader() || s.liveSideSupervisor(ctx, supervisor) {
				v.SupervisorSource = "plan"
			}
			return true
		})
		if err != nil {
			s.dropAdoption(ctx, todo.ID, err)
			return Todo{}, false, fmt.Errorf("supervise it: %w", err)
		}
		origin := s.callerOrigin(ctx, self)
		if opts.contract != nil {
			origin.taskContract = opts.contract.withDefaultWorkMode(false)
		}
		if err := s.briefFor(ctx, origin, todo, doneWhen, expect); err != nil && opts.contract != nil {
			s.dropAdoption(ctx, todo.ID, err)
			return Todo{}, false, fmt.Errorf("keep the task contract: %w", err)
		}
	}
	s.restage(ctx, todo.ID, nil)
	todo.Supervision = &v
	source, via := (PlanTask{Role: opts.role}).linkSource()
	if err := s.linkTodoAgentWithSource(ctx, todo.ID, am.ID, c.SessionID, title, c.Cwd, c.Agent, "", source, via); err != nil {
		if continuing {
			s.dropContinuation(ctx, todo.ID, rollback, err)
		} else {
			s.dropAdoption(ctx, todo.ID, err)
		}
		return Todo{}, false, fmt.Errorf("link the agent: %w", err)
	}
	s.logf("adopt %s on %s → task %s", short(c.SessionID), am.ID, todo.ID)
	return todo, true, nil
}

// othersTask refuses an open todo t of agent c that is not conversation self's to supervise: the user's own todo, or
func othersTask(c proto.Session, t Todo, self string) error {
	switch {
	case t.Origin == "":
		return fmt.Errorf("%s is on the user's own todo %q (%s): it stays theirs", agentLabel(c), t.Title, t.ID)
	case t.Origin != self && (t.Supervision == nil || t.Supervision.Supervisor != self):
		return fmt.Errorf("%s works for task %q (%s) of another conversation: it stays that conversation's", agentLabel(c), t.Title, t.ID)
	}
	return nil
}

// leadTakeAllowed is the boundary within which conversation self, a direction's lead, takes agent c of machine am
func (s *Service) leadTakeAllowed(ctx context.Context, self string, am Device, c proto.Session) error {
	if s.isMain(ctx, self) || !s.supervisionRoleOf(ctx, self).IsLeader() {
		return nil
	}
	if c.State == proto.StateNeedsYou || c.PendingInteractions > 0 {
		return fmt.Errorf("%s is waiting for the user (a question, plan, permission or dialog): it is theirs to answer first", agentLabel(c))
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return err
	}
	if t, ok := s.openTodoOfAgent(am.ID, c.SessionID); ok {
		if t.Origin == "" {
			return othersTask(c, t, self)
		}
		if sup := cmp.Or(supervisorOf(t), t.Origin); sup != self && t.Origin != self && !s.governsSpaceTask(ctx, self, t) {
			return fmt.Errorf("%s works for task %q (%s), supervised by %s: it stays theirs until that task is closed or "+"its supervisor hands it over", agentLabel(c), t.Title, t.ID, s.conversationWords(ctx, sup))
		}
		return nil
	}
	if seat, _ := s.activeSupervisor(ctx, self); seat.IsSpace() && !s.canGovern(ctx, self, supervisionstore.NewTarget(runSpace(c), "", "")) && !s.sideOwnsAgent(ctx, self, am.ID, c.SessionID) {
		return errors.New("agent is outside this space")
	}
	if !stoppedAgent(c) && c.Status == proto.StatusWorking && !c.StartedByPersona {
		return fmt.Errorf("%s is busy on work no task tracks that Persona did not start (it may be the user's own run): send "+"it without task, or wait until it is idle", agentLabel(c))
	}
	return nil
}

// conversationWords names conversation id in a refusal: the main conversation, a direction's lead, or the conversation.
func (s *Service) conversationWords(ctx context.Context, id string) string {
	switch {
	case s.isMain(ctx, id):
		return "the main conversation (" + id + ")"
	case s.supervisionRoleOf(ctx, id).IsLeader():
		return "the direction lead " + id
	}
	return "conversation " + id
}

// ---- agent_send with a task ----
type sendTask struct {
	Title         string   `json:"title"`
	DoneWhen      []string `json:"done_when"`
	ExpectMinutes int      `json:"expect_minutes"`
}

// givenTask is agent_send's task as sent, nil for a reply (#3386): left out, null, or an object of only title,
func givenTask(raw json.RawMessage) *sendTask {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var t sendTask
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&t); err == nil && t.none() {
		return nil
	}
	return &t
}

// none: task has only blank fields (no title, no non-blank done_when, no expect_minutes above 0); any real value in one
func (t sendTask) none() bool {
	return strings.TrimSpace(t.Title) == "" && len(cleanDoneWhen(t.DoneWhen)) == 0 && t.ExpectMinutes <= 0
}

// handedTask is the task agent_send with a task put the agent on: made now, or self's own that it worked for already
type handedTask struct {
	todo       Todo
	made       bool
	self       string
	supervisor string
	task       sendTask
	// wake: its card's (taskCard), wakeResumed when the agent was closed and the message resumes it
	wake          string
	run           SessionRef // the agent the text goes to, which its routed line names (#10465)
	otherWorkNote string
}

// sendTaskAllowed refuses agent_send's task before anything is sent: an agent working for the user's own todo or
func (s *Service) sendTaskAllowed(ctx context.Context, self string, am Device, c proto.Session, task sendTask, text string) error {
	if exitText(text) {
		return fmt.Errorf("%s closes the agent, it hands it no work: send it without task", strings.TrimSpace(text))
	}
	if err := s.leadTakeAllowed(ctx, self, am, c); err != nil {
		return fmt.Errorf("%w; nothing was sent", err)
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return err
	}
	t, ok := s.openTodoOfAgent(am.ID, c.SessionID)
	if !ok {
		return nil
	}
	if err := othersTask(c, t, self); err != nil && !s.governsSpaceTask(ctx, self, t) {
		return fmt.Errorf("%w; nothing was sent (send it without task to only send it)", err)
	}
	if s.modelLedOrchestration(ctx) {
		return nil
	}
	return otherWork(c, t, task)
}

// exitText: text is only the agents' own command to quit, which the node runs by closing the agent (node exitCommand).
func exitText(text string) bool {
	t := strings.TrimSpace(text)
	return t == "/exit" || t == "/quit"
}

// supervisedElsewhere is the task agent c works for when a conversation other than self supervises it: a reply to it
func (s *Service) supervisedElsewhere(ctx context.Context, self string, am Device, c proto.Session) (Todo, bool, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return Todo{}, false, err
	}
	t, ok := s.taskOf(ctx, am.ID, c.SessionID)
	return t, ok && t.Supervision != nil && t.Supervision.Supervisor != self && !s.backgroundSupervises(ctx, self, t), nil
}

// exitAllowed refuses /exit or /quit to an agent on a task another conversation supervises (#3537): a plain
func (s *Service) exitAllowed(ctx context.Context, self string, am Device, c proto.Session, text string, attachments int) error {
	if !exitText(text) || attachments > 0 {
		return nil
	}
	t, theirs, err := s.supervisedElsewhere(ctx, self, am, c)
	if err != nil || !theirs {
		return err
	}
	return exitRefused(c, t, text, attachments)
}

// exitRefused is exitAllowed's answer once c is known to work for t, a task another conversation supervises: the
func exitRefused(c proto.Session, t Todo, text string, attachments int) error {
	if !exitText(text) || attachments > 0 {
		return nil
	}
	return fmt.Errorf("%s works for task %q (%s) of another conversation: %s asks to close the agent that task runs on, which is "+"not this conversation's to do; nothing was sent or stopped. The user can close it in the app, or with agent_archive "+"and close once it is idle and they confirm on the phone", agentLabel(c), t.Title, t.ID, strings.TrimSpace(text))
}

// otherWork refuses task for agent c on self's own task t when its title is another (other work, not to be filed under
func otherWork(c proto.Session, t Todo, task sendTask) error {
	if title := clip(oneLine(task.Title), 40); title != "" && title != clip(oneLine(t.Title), 40) {
		return fmt.Errorf("%s already works for your task %s (%q), not %q; nothing was sent. More of that task: send it with that "+"title, or without task. Other work: close that task first (task_review), or hand the work to another agent", agentLabel(c), t.ID, t.Title, title)
	}
	return nil
}

// adoptedTitle names the todo of an agent adopted as a task (#3020), as task_plan names its tasks (taskTitle): the
func (s *Service) adoptedTitle(ctx context.Context, c proto.Session, given, prompt string) (title string, retitle bool) {
	if strings.TrimSpace(given) != "" || strings.TrimSpace(prompt) != "" {
		if title, retitle = s.taskTitle(ctx, given, prompt); title != "" {
			return title, retitle
		}
	}
	return cutRunes(oneLine(cmp.Or(strings.TrimSpace(c.Title), agentLabel(c))), todoTitleMax(s.hello(ctx).Locale)), false
}

// handTask puts the agent under self's supervision for task before text is sent to it (adoptAgent): text is the new
func (s *Service) handTask(ctx context.Context, self string, am Device, c proto.Session, task sendTask, text string) (*handedTask, error) {
	// Decided under adoptMu (adoptAgent): another hand-off may have put the agent on a task since sendTaskAllowed.
	supervisor := s.settings(ctx).Main
	if s.supervisionRoleOf(ctx, self).IsLeader() || s.liveSideSupervisor(ctx, self) && s.sideOwnsAgent(ctx, self, am.ID, c.SessionID) {
		supervisor = self
	}
	todo, made, err := s.adoptAgentFor(ctx, self, supervisor, am, c, task.Title, text, text, task.DoneWhen, task.ExpectMinutes, adoptionOptions{govern: true})
	if err != nil {
		return nil, fmt.Errorf("%w; nothing was sent", err)
	}
	if made {
		wake := wakeActive
		if c.Status == proto.StatusOffline || stoppedAgent(c) { // closed: the send (or its resume, #8099) starts it first
			wake = wakeResumed
		}
		return &handedTask{todo: todo, made: true, self: self, supervisor: supervisor, wake: wake, run: SessionRef{MachineID: am.ID, SessionID: c.SessionID}}, nil
	}
	otherWorkNote := ""
	if err := otherWork(c, todo, task); err != nil {
		if !s.modelLedOrchestration(ctx) {
			return nil, err
		}
		otherWorkNote = fmt.Sprintf(" Note: %s is already working on your task %s (%q); your message was routed under that task.", agentLabel(c), todo.ID, todo.Title)
	}
	return &handedTask{todo: todo, self: self, supervisor: supervisor, task: task, run: SessionRef{MachineID: am.ID, SessionID: c.SessionID}, otherWorkNote: otherWorkNote}, nil
}

// sent: the text went. A task made for it gets its card in the conversation; one it was on already gets task's
func (h *handedTask) sent(ctx context.Context, s *Service, text string) string {
	if h == nil {
		return ""
	}
	refused := ""
	if h.made {
		s.taskCard(ctx, h.self, h.todo.ID, h.wake)
		if h.todo.Supervision != nil && h.todo.Supervision.Supervisor != "" && h.todo.Supervision.Supervisor != h.self {
			s.taskCard(ctx, h.todo.Supervision.Supervisor, h.todo.ID, h.wake)
		}
	} else {
		doneWhen, expect := cleanDoneWhen(h.task.DoneWhen), max(0, min(h.task.ExpectMinutes, 24*60))
		s.releaseHold(ctx, h.todo.ID)                                                          // the supervisor sent its agent on: follow-ups go again (decision.go)
		v, err := s.rescope(ctx, h.todo, h.self, h.supervisor, "agent_send", doneWhen, expect) // through the brief's log, as task_scope
		if err != nil {
			s.logf("task %s: supervision: %v", h.todo.ID, err)
			refused = " Its done_when was NOT changed: " + err.Error()
		} else {
			h.todo.Supervision = &v
		}
		_ = s.reopenTodo(ctx, h.todo.ID) // #28527 new work leaves user_check; no-op otherwise
	}
	if _, err := s.appendFeed(ctx, h.self, feedRouted, h.todo.ID, map[string]string{"text": text, "from": routedFromAssistant, "machine_id": h.run.MachineID, "session_id": h.run.SessionID}); err != nil {
		s.logf("task %s: routed feed: %v", h.todo.ID, err)
	}
	if !h.made {
		return fmt.Sprintf(" It already works for your task %s (%q): no new task was made, done_when %s.", h.todo.ID, h.todo.Title, criteriaWords(nil, h.todo.Supervision)) + refused + h.otherWorkNote
	}
	sup := h.supervisor
	if h.todo.Supervision != nil && h.todo.Supervision.Supervisor != "" {
		sup = h.todo.Supervision.Supervisor
	}
	return fmt.Sprintf(" It is now your task %s (%q, its card is in the conversation): %s. done_when %s.", h.todo.ID, h.todo.Title, s.followUpWords(ctx, h.self, sup), criteriaWords(nil, h.todo.Supervision))
}

// sendFailed: the send did not go, so a task made for it is taken back (deleted, its link with it: a closed task's
func (h *handedTask) sendFailed(ctx context.Context, s *Service, err error) error {
	if sendUnknown(err) {
		if h != nil && h.made {
			s.taskCard(ctx, h.self, h.todo.ID, h.wake)
			return fmt.Errorf("%w (task %s stays: the message may have arrived or may still arrive; check with agent_read before sending again)", err, h.todo.ID)
		}
		return fmt.Errorf("%w (the message may have arrived or may still arrive; check with agent_read before sending again)", err)
	}
	if h == nil || !h.made {
		return err
	}
	if rerr := s.removeTodo(context.WithoutCancel(ctx), h.todo.ID); rerr != nil {
		s.logf("agent_send: take back task %s: %v", h.todo.ID, rerr)
		s.dropAdoption(ctx, h.todo.ID, err)
		return fmt.Errorf("%w (task %s was closed again)", err, h.todo.ID)
	}
	return fmt.Errorf("%w (no task was made)", err)
}

// taskCard puts task id's card into conversation self. wake says how the task came to its Agent when it did not start
func (s *Service) taskCard(ctx context.Context, self, id, wake string) {
	var body any
	if wake != "" {
		body = taskCardBody{Wake: wake}
	}
	if _, err := s.appendFeed(ctx, self, feedTask, id, body); err != nil {
		s.logf("task %s: feed: %v", id, err)
	}
}

// A task card's wake (taskCard).
const (
	wakeActive  = "active"
	wakeResumed = "resumed"
)

type taskCardBody = assistantwire.TaskCardBody

// dropContinuation closes an aborted takeover and removes only its own brief link and scope event. Every current or
func (s *Service) dropContinuation(ctx context.Context, id string, rollback *continuationRollback, why error) {
	ctx = context.WithoutCancel(ctx) // the caller may have left exactly when its Agent link failed; cleanup still has to commit
	if rollback == nil {
		s.dropAdoption(ctx, id, why)
		return
	}
	if err := s.unlinkTaskBrief(ctx, id, rollback.eventID); err != nil {
		why = errors.Join(why, fmt.Errorf("take back the continuation: %w", err))
	}
	// A member added after the before snapshot is included too. A member without a ledger still gets none: its later
	targets := map[string]bool{}
	for todoID := range rollback.before {
		targets[todoID] = true
	}
	for _, todoID := range s.briefTodos(rollback.brief) {
		targets[todoID] = true
	}
	for todoID := range targets {
		for {
			brief, revision, ok := s.briefSnapshotByID(rollback.brief)
			if !ok {
				break
			}
			_, _, err := s.updateSupervisionGuarded(ctx, todoID, func(t Todo) bool {
				return t.DoneAt == nil && t.Supervision != nil
			}, func(v *Supervision) bool {
				desired := rollback.restoredLedger(todoID, v, brief, s.supervise.roundEpochs[todoID])
				if reflect.DeepEqual(v, desired) {
					return false
				}
				*v = *desired
				return true
			})
			if err != nil {
				why = errors.Join(why, fmt.Errorf("restore task %s after the continuation: %w", todoID, err))
				break
			}
			_, currentRevision, ok := s.briefSnapshotByID(rollback.brief)
			if !ok || currentRevision == revision {
				break
			}
		}
	}
	s.dropAdoption(ctx, id, why)
}

// dropAdoption closes the todo an adoption made when the agent could not be put on it (why), so no empty task stays.
func (s *Service) dropAdoption(ctx context.Context, id string, why error) {
	s.logf("adopt: task %s: %v", id, why)
	if err := s.failTodo(ctx, id, i18n.T(s.lang(ctx), "assistant-tasks.adopt_failed", i18n.Args{"reason": why.Error()})); err != nil {
		s.logf("adopt: close task %s: %v", id, err)
	}
}

// openTodoOfAgent is the open todo agent mid/sid is active on, whoever opened it (taskOf: only an assistant
func (s *Service) openTodoOfAgent(mid, sid string) (Todo, bool) {
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	t := s.todos.todos[s.todos.activeBySession[[2]string{mid, sid}]]
	if t == nil || t.DoneAt != nil {
		return Todo{}, false
	}
	return copyTodoLocked(t), true
}

// closedTodoOfAgent is the latest assistant task this agent carried before its new card. It supplies the source of a
func (s *Service) closedTodoOfAgent(mid, sid string) (Todo, bool) {
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	var best Todo
	found := false
	for _, t := range s.todos.todos {
		if t.DoneAt == nil || t.Origin == "" {
			continue
		}
		for _, a := range t.Agents {
			if a.MachineID != mid || a.SessionID != sid {
				continue
			}
			if !found || t.DoneAt.After(*best.DoneAt) || t.DoneAt.Equal(*best.DoneAt) && t.UpdatedAt.After(best.UpdatedAt) {
				best, found = copyTodoLocked(t), true
			}
			break
		}
	}
	return best, found
}

// criteriaWords is done_when as the tool's answer says it: the new list, else the ledger's, else that there is none.
func criteriaWords(list []string, v *Supervision) string {
	if len(list) == 0 && v != nil {
		list = v.DoneWhen
	}
	return supervisequeue.CriteriaWords(list)
}

type reportBody = assistantwire.FeedReportBody

const (
	upReportProgress = "progress"
	upReportQuestion = "question"
	upReportBlocked  = "blocked"
	upReportDone     = "done"
	reportLimit      = supervisequeue.WorkerReportLimit
	reportWindow     = supervisequeue.WorkerReportWindow
)

// joinReports folds two queued reports of the same kind in arrival order.
func joinReports(cur, g superviseSignal) superviseSignal {
	g.LatestReportAt = supervisequeue.FoldReportTime(cur.Key, g.Key, cur.LatestReportAt, g.LatestReportAt)
	if g.Key != "" && cur.Key == g.Key {
		return g
	}
	g.At = cur.At
	// A call's permission observation cannot vouch for a report made by another call.
	g.SourcePermission = proto.SourcePermission{}
	g.Detail = supervisequeue.JoinReportDetail(cur.Detail, g.Detail)
	g.Evidence = supervisequeue.JoinReportEvidence(cur.Evidence, g.Evidence)
	if g.Step == 0 {
		g.Step, g.Steps = cur.Step, cur.Steps
	}
	return g
}

var errNoSupervisor = errors.New("no supervisor")

type readonlyStopReportKey struct{}

// agentTool runs one of the agents' own tools for agent session on machine.
func (s *Service) agentTool(ctx context.Context, machine, session, name string, args json.RawMessage) proto.ToolResult {
	switch name {
	case "report_to_supervisor":
		res, err := s.reportToSupervisor(ctx, machine, session, args, time.Now())
		if errors.Is(err, errNoSupervisor) {
			return proto.TextResult(res, false) // not an error: there is nobody to tell, and the agent goes on
		}
		if errors.Is(err, supervisequeue.ErrReportPending) {
			return proto.ErrorResult(proto.ToolErrorUnavailable, supervisequeue.ErrReportPending.Error(), 0)
		}
		var limited supervisequeue.ReportRateLimitError
		if errors.As(err, &limited) {
			return proto.ErrorResult(proto.ToolErrorRateLimited, limited.Error(), limited.RetryAfterSeconds())
		}
		if err != nil {
			return proto.TextResult(err.Error(), true)
		}
		return proto.TextResult(res, false)
	case "todo_decisions", "todo_decision_add", "todo_visual": // todo_decisions.go
		res, err := s.agentDecisionTool(ctx, machine, session, name, args, time.Now())
		if err != nil {
			return proto.TextResult(err.Error(), true)
		}
		return proto.TextResult(res, false)
	case "todo_repositories_get", "todo_repositories_set", "todo_repository_links_set", "todo_repository_links_add":
		res, err := s.agentRepositoryTool(ctx, machine, session, name, args)
		if err != nil {
			return proto.TextResult(err.Error(), true)
		}
		return proto.TextResult(res, false)
	case "todo_bind_thread": // todo_thread.go
		res, err := s.agentThreadTool(ctx, machine, session, args)
		if err != nil {
			return proto.TextResult(err.Error(), true)
		}
		return proto.TextResult(res, false)
	case assistantwire.WaitUntilTool:
		res, err := s.toolWaitUntil(ctx, machine, session, args)
		if err != nil {
			return proto.TextResult(err.Error(), true)
		}
		return proto.TextResult(res, false)
	}
	return proto.TextResult("unknown tool "+name, true)
}

type queuedReportDeliveryKey struct{}

// A feed write can commit before the manager stores its receipt. Use the
func (s *Service) appendReportFeed(ctx context.Context, conversation, todo string, body reportBody) error {
	if key, _ := ctx.Value(queuedReportDeliveryKey{}).(string); key != "" {
		// Keep the feed identity stable if delivery is retried after the write commits.
		_, err := s.appendFeedOnce(ctx, supervisequeue.ReportFeedID(key), conversation, feedReport, todo, body)
		return err
	}
	_, err := s.appendFeed(ctx, conversation, feedReport, todo, body)
	return err
}

func (s *Service) reportToSupervisor(ctx context.Context, machine, session string, args json.RawMessage, now time.Time) (answer string, reportErr error) {
	if err := codereview.RejectWorkerReviewSkip(args); err != nil {
		return "", err
	}
	var a struct {
		assistantwire.WorkerReportBase
		ReportID   string                 `json:"report_id"`
		ReportTask string                 `json:"report_todo_id"`
		ReportedAt time.Time              `json:"reported_at"`
		Criteria   []criterionReport      `json:"criteria"`
		Handoff    *taskHandoffReceipt    `json:"handoff_receipt"`
		Findings   *[]json.RawMessage     `json:"findings"`
		Watch      *agentParkWatchRequest `json:"watch"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", supervisequeue.FormatReportArgsError(err)
	}
	readonlyStop, _ := ctx.Value(readonlyStopReportKey{}).(bool)
	if readonlyStop {
		if a.ReportID == "" || a.ReportTask == "" {
			return "", errNoSupervisor
		}
		a.Kind, a.Text = upReportBlocked, supervisequeue.ReadonlyStopText(s.lang(ctx), a.ReadonlyStopDetails)
	}
	switch a.Kind {
	case upReportProgress, upReportQuestion, upReportBlocked, upReportDone:
	default:
		return "", fmt.Errorf("kind must be progress, question, blocked or done")
	}
	quietNow := now // receipt time, before ReportID replay moves `now` to reported_at

	if a.Kind == upReportBlocked {
		taskapp.FillReportedWaitTime(a.Wait)
	}
	// Only terminal wait reports infer a schedule; ordinary progress can quote dates.
	if a.Wait == nil && (a.Phase == nil || *a.Phase == assistantwire.TaskPhaseWaiting) && (a.Kind == upReportBlocked || a.Kind == upReportDone) {
		waiting := a.Text
		if c, _, ok := closeout.ParseForWait(a.Text); ok {
			waiting = c.Waiting
			if strings.HasSuffix(waiting, "…") {
				waiting = "" // A clipped declaration cannot authorize a wait.
			}
		}
		if at, ok := reportedWaitDeadline(waiting, now, s.location(ctx)); ok && reportedTimedAction(waiting, now, s.location(ctx)) && !closeoutOwnPRWork.MatchString(waiting) && (a.Kind == upReportBlocked || reportedWaitIntent(waiting)) {
			a.Wait = &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitDate, Target: assistantwire.TaskWaitTarget{Kind: assistantwire.WaitTargetTime, Ref: at.Format(time.RFC3339)}, Reason: knowledge.ClipBytes(oneLine(waiting), 600), Until: at}
		} else if deployment := reportedDeploymentWait(waiting); deployment != nil {
			candidate := &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitExternal, Target: assistantwire.TaskWaitTarget{Ref: deployment.Commit}, Reason: knowledge.ClipBytes(oneLine(waiting), 600)}
			if runtimeDeploymentWait(candidate) == nil {
				deploymentNote := " [wait until local_hub nwverse/persona contains commit " + deployment.Commit + "]"
				candidate.Reason = knowledge.ClipBytes(oneLine(waiting), 600-len(deploymentNote)) + deploymentNote
				if runtimeDeploymentWait(candidate) == nil {
					// A byte cut can leave a partial repository token in the prose.
					candidate.Reason = deploymentNote
				}
			}
			a.Wait = candidate
		} else if source := closeoutPRSource(waiting + "\n" + strings.Join(a.Evidence, "\n")); source != "" && upstreamCloseout(waiting) && !closeoutOwnPRWork.MatchString(waiting) && !containsAny(strings.ToLower(waiting), []string{
			"owner decision", "user decision", "owner approval", "user approval", "\u7528\u6237\u51b3\u5b9a", "\u7528\u6237\u6279\u51c6", "\u7528\u6237\u62cd\u677f"}) { // i18n-ignore: literal Agent owner-action inputs.
			a.Wait = &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitExternal, Target: assistantwire.TaskWaitTarget{Kind: assistantwire.WaitTargetPR, Ref: source}, Reason: knowledge.ClipBytes(oneLine(waiting), 600)}
		}
	}
	phase, err := taskapp.ReadTaskRuntimeReport(a.Phase, a.Wait)
	if err != nil {
		return "", err
	}
	a.PR = strings.TrimSpace(a.PR)
	fullReport := strings.TrimSpace(a.Text)
	text := clip(fullReport, 2000)
	if text == "" {
		return "", fmt.Errorf("text is empty")
	}
	if session == "" {
		return "Nobody receives this: the call came from outside an agent session.", errNoSupervisor
	}
	if a.Findings != nil && (a.Handoff != nil || a.Kind != upReportDone && a.Kind != upReportBlocked) {
		return "", errors.New("investigation findings are for the task’s done or blocked report")
	}
	if a.Handoff != nil {
		if phase != "" || a.PR != "" {
			return "", errors.New("task runtime fields belong to the task report, outside a handoff receipt")
		}
		res, err := s.reportTaskHandoff(ctx, machine, session, *a.Handoff, a.Kind, text, a.Evidence, now)
		if err == nil {
			if a.Kind == upReportDone {
				s.noteSpawnedDone(machine, session, now)
			} else {
				s.clearSpawnedDone(machine, session)
			}
		}
		return res, err
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return "", err
	}
	t, ok := s.taskOf(ctx, machine, session)
	supervised := ok && t.Supervision != nil && t.Supervision.Supervisor != ""
	if !supervised {
		// Any open todo's agent has a receiver while agent tasks are on (#3617, agent_tasks.go).
		t, ok = s.superviseOpenTodoOf(ctx, machine, session)
	}
	if !ok {
		return "Nobody receives this: your work is not a task Persona supervises. Ask the user what you need the usual way.", errNoSupervisor
	}

	ctx, err = db.AuthorizeDispatchReport(ctx, s.store(), t.ID, s.canonical(machine), session)
	if err != nil {
		return "", err
	}
	var rejectionKey string
	var reserved bool
	defer func() {
		if reserved && reportErr != nil {
			s.upReports.Release(machine, session, now)
		}
	}()
	if a.ReportID != "" {
		receiptKey, previous, finish, err := supervisequeue.BeginReport(ctx, s.store(), t.ID, machine, session, a.ReportID, a.ReportTask, a.ReportedAt, taskRepositoryAgentLinkedAt(t, machine, session))
		if finish == nil {
			return previous, err
		}
		defer finish(&answer, &reportErr)
		rejectionKey = receiptKey + ".rejection"
		now = a.ReportedAt.UTC()
		ctx = context.WithValue(ctx, queuedReportDeliveryKey{}, receiptKey)
	}
	if readonlyStop {
		return s.reportNowSignal(ctx, t, machine, session, upReportBlocked, text, text, nil, 0, 0, now, true)
	}
	if s.agentSupervised(t) {
		// A leader whose task closed leaves the worker to the conversation above it: rehome it now, so this report is
		if lead, _, _ := s.leaderAbove(t); lead.ID == "" || !s.leaderOpen(lead) {
			var cancelled bool
			if t, cancelled = s.rehomeWorker(ctx, t); cancelled {
				return "Your task leader is gone and nobody is above it, so this task was cancelled. Stop here; the user is not asked.", errNoSupervisor
			}
		}
	}
	if a.Kind == upReportDone {
		readonly, err := s.readonlyStage(ctx, t.ID)
		if err != nil {
			return "", err
		}
		if err := gate.RequireReport(readonly && supervised, t.Supervision != nil && !t.Supervision.Investigation.unreportedEmpty(), a.Findings != nil); err != nil {
			return "", err
		}
	}
	if s.rolePipelineOn(ctx) && (a.Kind == upReportDone || a.Kind == upReportBlocked) {
		// A collaboration pipeline's stage receipt (role_pipeline.go). The stage's contract decides whether this
		out := s.rolePipelineReport(ctx, t, machine, session, a.Kind, a.Head, a.ArtifactRef, a.Verdict, text, a.Evidence, nil, now)
		if out.Handled {
			if out.Refused || out.FollowUpFailed {
				return out.Note, nil
			}
			if out.Note != "" {
				fullReport += "\n" + out.Note
				text = clip(fullReport, 2000)
			}
			if out.WaitReview {
				return out.Note, nil
			}
			if out.Intermediate {
				if err := s.recordRoleStageProgress(ctx, t, machine, session, out.Note, now); err != nil {
					return "", err
				}
				return out.Note + " Continue with the next stage when its prompt arrives; stop if you cannot go on.", nil
			}
			if out.NeedsUser {
				a.Kind = upReportBlocked
			}
		}
	}
	if a.Watch != nil {
		if a.Kind != upReportBlocked {
			return "", errors.New("watch is allowed only on a blocked report")
		}
		return s.parkAgentWatch(ctx, t, machine, session, *a.Watch, text, now)
	}
	reports, err := cleanCriterionReports(a.Criteria, t.Supervision.DoneWhen)
	if err != nil {
		return "", err
	}
	var findings []investigationFinding
	if a.Findings != nil {
		findings, err = cleanInvestigationFindings(*a.Findings)
		if err != nil {
			return "", err
		}
	}
	allowed, retryAfter := s.upReports.AllowRetry(machine, session, now, reportLimit, reportWindow)
	if !allowed {
		return "", supervisequeue.NewReportRateLimitError(reportLimit, reportWindow, supervisequeue.RetryAfterSeconds(retryAfter))
	}
	reserved = true
	// Apply the bounded quiet declaration after validation/rate-limit. An expired or
	// unparseable value is ignored (Apply=false), never rejecting the replayed report.
	if a.QuietUntil != nil && t.Supervision != nil {
		if _, _, err := s.updateSupervision(ctx, t.ID, func(v *Supervision) bool {
			cur := stallpolicy.QuietFromPointers(v.QuietUntil, v.QuietSince)
			r := stallpolicy.ApplyReport(stallpolicy.NewReportInput(true, *a.QuietUntil, quietNow, cur))
			if !r.Apply() {
				return false
			}
			if r.Clear() {
				// Empty declaration ends the window but keeps QuietSince; only a new round clears it.
				if v.QuietUntil == nil {
					return false
				}
				v.QuietUntil = nil
				return true
			}
			st := r.State()
			if v.QuietUntil != nil && v.QuietUntil.Equal(st.Until()) && v.QuietSince != nil && v.QuietSince.Equal(st.Since()) {
				return false
			}
			u, sc := st.Until(), st.Since()
			v.QuietUntil, v.QuietSince = &u, &sc
			return true
		}); err != nil {
			return "", err
		}
	}
	// A blocked update may add findings, but cannot declare a clean completion.
	if a.Findings != nil && (a.Kind == upReportDone || len(findings) != 0) {
		version, err := s.recordInvestigationFindings(ctx, t, SessionRef{MachineID: machine, SessionID: session}, findings, now)
		if err != nil {
			return "", err
		}
		if version > 0 && (len(findings) > 0 || t.Supervision != nil && t.Supervision.Investigation != nil && len(t.Supervision.Investigation.Items) > 0) {
			fullReport = fmt.Sprintf("Investigation findings version %d; review the list on the to-do before parking or closing.\n%s", version, fullReport)
			text = clip(fullReport, 2000)
		}
	}
	if err := s.recordCriterionReports(ctx, t, machine, session, reports, now.UTC()); err != nil {
		return "", err
	}
	if a.Wait != nil && !a.Wait.Until.IsZero() && waitsForSupervisor(t, a.Wait) {
		a.Wait.WaitingOn = assistantwire.WaitDate
	}
	supervisorWait := waitsForSupervisor(t, a.Wait)
	if supervisorWait {
		if text != a.Wait.Reason {
			fullReport = a.Wait.Reason + "\n" + fullReport
			text = clip(a.Wait.Reason+"\n"+text, 2000)
		}
		a.Kind, phase, a.Wait = upReportBlocked, assistantwire.TaskPhaseWorking, nil
	}
	signalText := fullReport
	if a.Kind == upReportDone && phase == assistantwire.TaskPhaseWaiting && a.Wait != nil && a.Wait.WaitingOn == assistantwire.WaitExternal {
		ref, _ := runtimeWaitPR(a.Wait.Target.Ref)
		if !sameReplyPR(a.PR, ref) && !isObservedRuntimeWait(t, a.Wait, false) {
			signalText = a.Wait.Reason + "\n" + a.Wait.Target.Ref + "\n\n" + fullReport
			phase, a.Wait = assistantwire.TaskPhaseDone, nil
		}
	} else if a.Wait == nil && !supervisorWait && (a.Kind == upReportBlocked || a.Kind == upReportDone && reportedWaitIntent(text)) && !taskHasActiveBoundWake(t, now) {
		signalText = prompts.RenderAgentWaitUnscheduled(prompts.AgentWaitUnscheduled{Lang: string(s.botLang(ctx)), Text: fullReport})
	}
	blocked := a.Kind == upReportBlocked && !supervisorWait && (phase == assistantwire.TaskPhaseWaiting || phase == "")
	immediate := supervisorWait
	var block *taskRuntimeBlock
	if blocked {
		block, immediate = newTaskRuntimeBlock(t, SessionRef{MachineID: machine, SessionID: session}, a.Wait, a.PR, text, now)
		if a.Wait == nil && phase == "" && a.PR == "" && taskRepositoryAgentLinkedAt(t, machine, session).IsZero() {
			block = nil // A legacy assignment without a link timestamp still gets the immediate report.
		}
		if a.Wait == nil && (phase == assistantwire.TaskPhaseWaiting || t.Phase == assistantwire.TaskPhaseWaiting) {
			phase = assistantwire.TaskPhaseWorking
		}
	}
	if !blocked && phase == assistantwire.TaskPhaseWaiting && a.Wait != nil && a.Wait.WaitingOn == assistantwire.WaitExternal {
		// Keep the reporter/deadline for progress waits too. The report remains
		block, _ = newTaskRuntimeBlock(t, SessionRef{MachineID: machine, SessionID: session}, a.Wait, a.PR, text, now)
	}
	if err := s.recordTaskRuntimeReport(ctx, t, machine, session, a.Kind, phase, a.Wait, a.PR, block, now); err != nil {
		if a.PR != "" {
			if st := s.store(); rejectionKey != "" && st != nil {
				// Claim the notice under the receipt lock before raising it. The report itself can still succeed
				var notified bool
				found, readErr := st.Setting(ctx, rejectionKey, &notified)
				if readErr != nil {
					return "", errors.Join(err, readErr)
				}
				if found && notified {
					return "", taskapp.DeliveryPRAgentError(err, t.ID, a.PR)
				}
				if writeErr := st.PutSetting(ctx, rejectionKey, true); writeErr != nil {
					return "", errors.Join(err, writeErr)
				}
			}
			detail, associationPR := err.Error(), ""
			if errors.Is(err, errRuntimeDeliveryAssociation) {
				associationPR = a.PR
				if errors.Is(err, taskapp.ErrDeliveryUnbound) {
					detail = i18n.T(s.lang(ctx), "assistant-tasks.delivery_pr_unlinked") + "\n" + clip(a.PR, 2048) + "\n" + err.Error() + "\n" + taskapp.DeliveryPRRepairCommand(t.ID, a.PR)
				}
			}
			if rejectionKey != "" {
				ctx = context.WithValue(ctx, queuedReportDeliveryKey{}, rejectionKey)
			}
			_, signalErr := s.reportNowSignal(ctx, t, machine, session, upReportBlocked, detail, detail, []string{clip(a.PR, 2048)}, 0, 0, now, true, associationPR)
			if signalErr != nil {
				return "", errors.Join(err, signalErr)
			}
		}
		return "", taskapp.DeliveryPRAgentError(err, t.ID, a.PR)
	}
	receipt := ""
	if a.PR != "" {
		if store, ok := s.store().(todoRepositoryStore); ok {
			set, readErr := store.TodoRepositories(ctx, t.ID)
			if readErr != nil {
				return "", readErr
			}
			for _, row := range set.Repositories {
				for _, link := range row.Links {
					role, _ := repository.NormalizeLinkRole(link.Role)
					if link.Kind == "pull_request" && role == repository.LinkRoleDelivery && sameReplyPR(link.CanonicalURL, a.PR) {
						raw, _ := json.Marshal(map[string]any{"todo_id": t.ID, "revision": set.Revision, "delivery_pr": link.CanonicalURL, "role": role})
						receipt = "\ndelivery_pr_binding: " + string(raw)
					}
				}
			}
		}
	}
	evidence := make([]string, 0, len(a.Evidence))
	for _, e := range a.Evidence {
		if e = clip(strings.TrimSpace(e), 300); e != "" && len(evidence) < 8 {
			evidence = append(evidence, e)
		}
	}
	steps := max(0, min(a.Steps, 1000))
	step := max(0, min(a.Step, 1000))
	if steps > 0 {
		step = min(step, steps)
	}
	// A task leader's worker has no owner briefing to wait for: its report goes to the leader at once, urgent or not.
	saidLater := a.Urgent != nil && !*a.Urgent
	byMode := a.Urgent == nil && a.Kind == upReportQuestion && s.attentionDefersQuestion(ctx, t, machine, session)
	notUrgent := (saidLater || byMode) && !s.agentSupervised(t)
	if notUrgent && a.Kind == upReportQuestion {
		answer, queued := s.reportLater(ctx, t, machine, session, text, evidence, byMode, now)
		if queued {
			s.clearSpawnedDone(machine, session)
			return answer + receipt, nil
		}
		prefix := answer // it goes as an urgent one: the answer says so first
		res, err := s.reportNowSignal(ctx, t, machine, session, a.Kind, text, signalText, evidence, step, steps, now, false)
		if err == nil {
			s.clearSpawnedDone(machine, session)
		}
		return prefix + res + receipt, err
	}
	res, err := s.reportNowSignal(ctx, t, machine, session, a.Kind, text, signalText, evidence, step, steps, now, immediate)
	if err == nil {
		if a.Kind == upReportDone {
			s.noteSpawnedDone(machine, session, now)
		} else {
			s.clearSpawnedDone(machine, session)
		}
	}
	if notUrgent {
		res = "urgent only applies to a question (kind question); this was sent as usual. " + res
	}
	return res + receipt, err
}

// reportLater keeps a question the agent said can wait without waking its supervisor. An active reporting conversation
func (s *Service) reportLater(ctx context.Context, t Todo, machine, session, text string, evidence []string, byMode bool, now time.Time) (answer string, queued bool) {
	// notKept is the prefix when the question could not be kept: it goes as an urgent one after all.
	notKept := func(why string) string {
		if byMode {
			return "" // it goes as usual: the agent asked nothing special, so there is nothing to explain
		}
		return "urgent:false was ignored: " + why + ", so it is sent as an urgent question. "
	}
	retry := "If you cannot go on without the answer, ask it again without urgent:false."
	if byMode {
		retry = "The user is in a focus block on other work. If you cannot go on without the answer, ask it again with urgent:true."
	}
	if t.Supervision != nil && t.Supervision.Supervisor == t.Origin {
		if _, reporting := s.reporterOf(ctx, t.Origin); reporting {
			if s.reporterStopped(ctx, t.Origin) {
				return "Nobody receives this: your reporting conversation was stopped. Ask the user what you need the usual way.", true
			}
			body := reportBody{Kind: upReportQuestion, Text: text, Evidence: evidence, Later: true}
			if err := s.appendReportFeed(db.WithDispatchWriter(ctx, t.ID, s.canonical(machine), session), t.Origin, t.ID, body); err != nil {
				s.logf("task %s: reporting question feed: %v", t.ID, err)
				return notKept("the reporting conversation could not keep the question"), false
			}
			s.logf("task %s: %s reports a question deferred in its reporting conversation", t.ID, short(session))
			return "Queued without waking your reporting conversation; it can answer there when it next runs. Go on with other work. " + retry, true
		}
	}
	if !s.laterBriefed(ctx) {
		return notKept("no morning or evening briefing is switched on to list it"), false
	}
	_, ok, again := s.laterQueue(ctx, t.ID, machine, session, text, now)
	if !ok {
		return notKept("the queue of questions that can wait could not take it"), false
	}
	if again {
		return "Already queued: the owner sees this question in the next morning or evening briefing. Go on with other work.", true
	}
	body := reportBody{Kind: upReportQuestion, Text: text, Evidence: evidence, Later: true}
	if err := s.appendReportFeed(db.WithDispatchWriter(ctx, t.ID, s.canonical(machine), session), t.Supervision.Supervisor, t.ID, body); err != nil {
		s.logf("task %s: report feed: %v", t.ID, err)
	}
	s.logf("task %s: %s reports a question that can wait", t.ID, short(session))
	return "Queued: the owner sees it in the next morning or evening briefing, under \"Can wait\", and answers it in your chat when they get to it. " + "Nobody is woken and nobody answers right away: go on with other work. " + retry, true
}

// A spawned worker's completion counts as progress while another primary is active.
func (s *Service) isSpawnedSubagentWithActivePrimary(t Todo, machine, session string) bool {
	machine = s.canonical(machine)
	return spawnedCaller(t, machine, session) && slices.ContainsFunc(t.Agents, func(a TodoAgent) bool {
		return a.active() && a.Source != sourceSpawned && (a.SessionID != session || a.MachineID != machine)
	})
}

// reportNow sends a report to the supervisor of task t as a signal, and shows it in its conversation.
func (s *Service) reportNow(ctx context.Context, t Todo, machine, session, kind, text string, evidence []string, step, steps int, now time.Time, immediate bool) (string, error) {
	return s.reportNowSignal(ctx, t, machine, session, kind, text, text, evidence, step, steps, now, immediate)
}

func (s *Service) reportNowSignal(ctx context.Context, t Todo, machine, session, kind, text, signalText string, evidence []string, step, steps int, now time.Time, immediate bool, associationPR ...string) (string, error) {
	current, _ := s.todoNow(t.ID)
	subagentDone := kind == upReportDone && s.isSpawnedSubagentWithActivePrimary(t, machine, session)
	effectiveKind := kind
	if subagentDone {
		effectiveKind = upReportProgress
	}
	done := effectiveKind == upReportDone && (current.Phase != assistantwire.TaskPhaseWaiting || current.WaitState == nil)
	// A goal continuation can retain the previous wait at turn start. Retire it before waking the supervisor.
	if done && current.Supervision != nil && current.Supervision.Waits != nil {
		if _, _, err := s.updateSupervisionGuardedAt(ctx, t.ID, taskapp.MaxTime(now, current.Supervision.UpdatedAt), func(cur Todo) bool {
			return cur.Phase != assistantwire.TaskPhaseWaiting && !taskRepositoryAgentLinkedAt(cur, machine, session).IsZero() &&
				!spawnedCaller(cur, machine, session) && !s.currentDecisionCardPending(cur) &&
				!taskapp.PendingOwnerQuestion(cur.ID, s.pendingQuestions())
		}, func(v *Supervision) bool {
			w, work := v.Waits, v.ownerSessionWork(machine, session)
			if w == nil || work == nil || v.UpdatedAt.After(current.Supervision.UpdatedAt) ||
				!taskapp.DoneSupersedesOwnerWait(v.State, w.InteractionID, w.At, work.AssignedAt, v.FollowedUpAt, now) {
				return false
			}
			v.Waits = nil
			return true
		}); err != nil {
			return "", err
		}
	}
	if done {
		src := t
		if current.Supervision != nil {
			src = current
		}
		s.recordBriefCompletion(ctx, src, briefCompletionReport, now)
	}
	s.progressReported(machine, session, len(evidence), step, now) // evidence or a later step is progress (supervise_progress.go)
	g := superviseSignal{Todo: t.ID, Kind: sigReport, Key: now.UTC().Format(time.RFC3339Nano), At: now, Machine: machine, Session: session, Report: effectiveKind, Detail: signalText, Evidence: evidence, Step: step, Steps: steps, SourcePermission: devicewire.SourcePermissionFrom(ctx)}
	if stop, _ := ctx.Value(readonlyStopReportKey{}).(bool); stop {
		g.Key, g.To = supervisequeue.ReadonlyStopKey+g.Key, t.Supervision.Supervisor
	}
	if len(associationPR) > 0 {
		g.DeliveryAssociationPR = associationPR[0]
	}
	if !immediate && effectiveKind != upReportProgress && s.reportsMidTurn(ctx, machine, session) {
		g.NotBefore = now.Add(reportStopHold) // it waits for its Agent's stop, to go out with it (releaseReportsLocked)
	}
	autoReviewSuffix := ""
	if effectiveKind == upReportDone && current.Supervision != nil && current.Supervision.AutoReview != nil {
		a := current.Supervision.AutoReview
		fallback := codereview.BudgetLimits(s.reviewConfig(ctx)).MaxDuration
		if codereview.IsActivelyRunning(a.State, a.StartedAt, a.DeadlineAt, now.UTC(), fallback) {
			until := a.DeadlineAt
			if until.IsZero() {
				until = a.StartedAt.Add(fallback)
			}
			if g.NotBefore.Before(until) {
				g.NotBefore = until
			}
			autoReviewSuffix = codereview.FormatReportDoneSuffix(a.viewInput(t.ID, now.UTC()), fallback)
		}
	}
	// Publish the worker and report time before the wake can reach a supervisor
	// that immediately checks whether this turn is settled enough to park.
	progress := TaskProgress{Evidence: append([]string(nil), evidence...), Kind: effectiveKind, Step: step, Steps: steps, Text: clip(oneLine(text), 200), At: now.UTC(), machine: s.canonical(machine), session: session}
	if text != progress.Text {
		progress.Detail = text
	}
	noted := s.noteProgress(ctx, t.ID, progress)
	// Suppressing a wake must still allow the report to update the ledger and feed.
	if !s.deliverReportingReport(ctx, t, g) && s.supervisionAllowed(ctx, g) && !s.reporterStopped(ctx, t.Origin) {
		if ctx.Value(queuedReportDeliveryKey{}) != nil && g.level() != supervisionInfo {
			if !s.signalReplacing(nil, g) && !s.supervisePendingDurably([]superviseSignal{g}) {
				s.supervise.mu.Lock()
				told := s.supervise.sent[g.id()] == g.Key
				s.supervise.mu.Unlock()
				if !told {
					return "", supervisequeue.ErrReportPending
				}
			}
		} else {
			s.signal(g)
		}
	}
	if noted {
		s.goReportLine(t, progress.At, effectiveKind, text) // off the tool call: it answers right away
	}
	if !current.hasTaskRuntime() {
		s.advanceTaskReply(ctx, t, machine, session, strings.Join(append([]string{text}, evidence...), "\n"))
	}
	// What it asks, what blocks it and its finish show in the supervisor's conversation too, so the user can follow
	if effectiveKind != upReportProgress {
		body := reportBody{Kind: effectiveKind, Text: text, Evidence: evidence, Step: step, Steps: steps}
		if err := s.appendReportFeed(db.WithDispatchWriter(ctx, t.ID, s.canonical(machine), session), t.Supervision.Supervisor, t.ID, body); err != nil {
			if errors.Is(err, db.ErrTodoRunChanged) {
				return "", err
			}
			if ctx.Value(queuedReportDeliveryKey{}) != nil {
				return "", errors.Join(supervisequeue.ErrReportPending, err)
			}
			s.logf("task %s: report feed: %v", t.ID, err)
		}
	}
	s.logf("task %s: %s reports %s", t.ID, short(session), effectiveKind)
	if done {
		s.goRecordWorkerReport(ctx, t, machine, session, text, evidence, now)
		if noted {
			s.acceleratePendingTaskSettle(ctx, machine, session)
		}
	}
	if subagentDone {
		return "Noted as subagent progress for your supervisor (the primary agent is still active on this task).", nil
	}
	if effectiveKind == upReportProgress {
		return "Noted for your supervisor: it reads it with its next supervision message. Go on with the work.", nil
	}
	if ctx.Value(queuedReportDeliveryKey{}) != nil {
		return "Report recorded for your supervisor. Delivery to the conversation is not yet confirmed." + autoReviewSuffix, nil
	}
	return "Sent to your supervisor: it reads it within minutes and answers you by message. Don't wait idle for it if there is " + "other work in the task; stop when you cannot go on." + autoReviewSuffix, nil
}

// reportsMidTurn: the Agent that reports is in the middle of a turn, so the turn's end signal follows its report
func (s *Service) reportsMidTurn(ctx context.Context, machine, session string) bool {
	if machine == "" || session == "" || s.noReportHold {
		return false
	}
	c, ok := s.session(ctx, machine, session)
	return ok && c.State == proto.StateWorking
}

// deliverReportingReport sends g to an active reporting conversation through the same notice path as its quiet tasks:
func (s *Service) deliverReportingReport(ctx context.Context, t Todo, g superviseSignal) bool {
	machine, reporting := s.reporterOf(ctx, t.Origin)
	if !reporting || t.Supervision == nil || t.Supervision.Supervisor != t.Origin {
		return false
	}
	if s.reporterStopped(ctx, t.Origin) {
		return true
	}
	if g.level() == supervisionInfo {
		return true // as signal does, progress stays on the card and wakes nobody
	}
	entry, ok := s.digestEntry(ctx, g, s.webBase(ctx))
	if !ok {
		return true
	}
	msg := relayMsg{From: t.ID, FromTitle: i18n.T(s.lang(ctx), "assistant-conversations.supervision_source"), Tool: noticeTool, At: g.At.UTC(), Title: t.Title, ReportKind: g.Report, Text: s.renderQueuedDigest(ctx, t.Origin, []prompts.SuperviseEntry{entry})}
	if g.DeliveryAssociationPR != "" {
		msg.Signals = encodeDigestSignals([]superviseSignal{g})
	}
	queue := func() bool {
		if _, err := s.queueRelayDurable(t.Origin, msg); err != nil {
			s.logf("task %s: reporting report: %v", t.ID, err)
			return false
		}
		s.publish(ctx)
		return true
	}
	c, ok := s.session(ctx, machine, t.Origin)
	if !ok || c.Starting || c.Status == proto.StatusWorking || s.relayWaits(t.Origin, msg) {
		if !queue() {
			return false
		}
		if ok {
			if !c.Starting && c.Status != proto.StatusWorking {
				s.drainRelays(machine, []proto.Session{c})
			} else {
				s.drainIfIdle(ctx, machine, t.Origin)
			}
		}
		return true
	}
	if err := s.tryDirectRelay(ctx, machine, t.Origin, &msg); err != nil {
		if s.refusedDirect(ctx, machine, t.Origin, msg, err) {
			return true
		}
		s.logf("task %s: reporting report: %v; queued", t.ID, err)
		if queue() {
			s.scheduleQueuedRetry(machine, t.Origin, err)
			return true
		}
		return false
	}
	return true
}

// stoppedAgent: c is an agent that has stopped and is read-only (node stopped.go, #4754): its terminal engine keeps its
func stoppedAgent(c proto.Session) bool {
	if c.SourceKind == "codex_history" {
		return c.Capabilities != nil && !c.Capabilities.Send && c.Capabilities.Read && c.Capabilities.Terminal && !c.IsSubagent
	}
	if c.Status != proto.StatusOffline && c.Status != proto.StatusInterrupted {
		return false
	}
	if c.SourceKind == "" {
		return c.Capabilities == nil || !c.Capabilities.Send
	}
	return false
}
