package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/dispatchguard"
	"github.com/nwverse/persona/server/internal/assistant/northstar"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/codexwake"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// resumePrecheck checks stop cause, resume_why, reachability, and compactability without requiring an open to-do yet.
func (s *Service) resumePrecheck(ctx context.Context, self string, am Device, c proto.Session, why string, review resumeReview) error {
	cause := proto.StopUnknown
	if c.Capabilities != nil {
		cause = c.Capabilities.StopCause
	}
	if c.Archived {
		var info struct {
			StopCause proto.StopCause `json:"stop_cause"`
		}
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := s.call(cctx, am.ID, "session.info", map[string]any{"session_id": c.SessionID}, &info)
		cancel()
		if err != nil {
			return resumeFailed(c, am, fmt.Errorf("could not verify the node's stop cause: %w", err))
		}
		cause = info.StopCause
	}
	if review.reviewer != "" {
		s.todos.noteResumeCheck(self, review, am.ID, c, (c.Capabilities == nil && !c.Archived) || c.Archived && !cause.AllowsSupervisorResume() || !cause.SupervisorMayResume())
	}
	d, ok := s.device(ctx, am.ID)
	return taskapp.CheckResumePrecheck(c, agentLabel(c), am.Name, cause, why, ok && d.Reachable, machineOffline(am.Name), codexAppSpace, stoppedAgent(c))
}

type inboxAgentResumeKey struct{}

func withInboxAgentResume(ctx context.Context) context.Context {
	return context.WithValue(ctx, inboxAgentResumeKey{}, true)
}

func inboxAgentResumeAuthorized(ctx context.Context) bool {
	ok, _ := ctx.Value(inboxAgentResumeKey{}).(bool)
	return ok
}

// resumeAllowed checks a resume before anything is asked or started: stop cause, reason, reachability, compactability,
// and a task of self's it will be on (one it is on, or task, which the send's checks go on with).
func (s *Service) resumeAllowed(ctx context.Context, self string, am Device, c proto.Session, why string, task *sendTask, review resumeReview) error {
	if err := s.resumePrecheck(ctx, self, am, c, why, review); err != nil {
		return err
	}
	if task != nil || inboxAgentResumeAuthorized(ctx) {
		return nil // sendTaskAllowed checks task next; owner-confirmed Inbox follow-ups are tracked by the Inbox item
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return err
	}
	t, ok := s.openTodoOfAgent(am.ID, c.SessionID)
	if !ok {
		closedID := ""
		if closed, has := s.closedTodoOfAgent(am.ID, c.SessionID); has && (closed.Origin == self || supervisorOf(closed) == self) {
			if picked, found, otherActive := taskapp.PickResumeTodoAgent(true, resumeTodoCandidates(closed)); found && !otherActive && picked.MachineID() == am.ID && picked.SessionID() == c.SessionID {
				closedID = closed.ID
			}
		}
		if c.Archived && closedID != "" {
			return taskapp.ArchivedClosedTodoResumeRefusal(agentLabel(c), closedID, c.ArchiveSource())
		}
		return taskapp.NoOpenTaskResumeRefusal(agentLabel(c), s.supervises(ctx, self), closedID)
	}
	if err := othersTask(c, t, self); err != nil {
		return fmt.Errorf("%w; it is not yours to resume. Nothing was started or sent", err)
	}
	return nil
}

func resumeTodoCandidates(t Todo) []taskapp.ResumeTodoCandidate {
	out := make([]taskapp.ResumeTodoCandidate, 0, len(t.Agents))
	for _, a := range t.Agents {
		if a.DismissedAt != nil {
			continue
		}
		out = append(out, taskapp.NewResumeTodoCandidate(a.MachineID, a.SessionID, a.Title, a.Cwd, a.Agent, a.LinkedAt, a.active()))
	}
	return out
}

type resumeTodoUndo struct {
	todoID, machineID, sessionID string
	relinked                     bool
	reopened                     *Todo
}

// checkResumeTodo validates a same-session resume onto open or closed to-do id without mutating state.
func (s *Service) checkResumeTodo(ctx context.Context, self string, am Device, c proto.Session, id string) (Todo, taskapp.ResumeTodoCandidate, bool, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return Todo{}, taskapp.ResumeTodoCandidate{}, false, errors.New("todo_id is empty")
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return Todo{}, taskapp.ResumeTodoCandidate{}, false, err
	}
	t, ok := s.todoNow(id)
	if !ok {
		return Todo{}, taskapp.ResumeTodoCandidate{}, false, fmt.Errorf("todo_id %s: there is no such to-do", id)
	}
	otherID := ""
	if other, ok := s.openTodoOfAgent(am.ID, c.SessionID); ok {
		otherID = other.ID
	}
	picked, needsReopen, err := taskapp.CheckResumeTodoAgent(
		t.ID, self, t.Origin, supervisorOf(t), t.DoneAt != nil, c.Archived, c.ArchiveSource(), agentLabel(c), am.ID, c.SessionID,
		c.State == proto.StateNeedsYou || c.PendingInteractions > 0,
		otherID, resumeTodoCandidates(t),
	)
	if err != nil {
		return Todo{}, taskapp.ResumeTodoCandidate{}, false, err
	}
	return t, picked, needsReopen, nil
}

// activateResumeTodo atomically reopens a closed to-do (if needed) via editTodoWithCloseActivity and re-links
// stopped agent c onto it, returning a rollback handle for any later failure before the node confirms a start.
func (s *Service) activateResumeTodo(ctx context.Context, self string, am Device, c proto.Session, id string) (Todo, resumeTodoUndo, error) {
	t, picked, needsReopen, err := s.checkResumeTodo(ctx, self, am, c, id)
	if err != nil {
		return Todo{}, resumeTodoUndo{}, err
	}
	undo := resumeTodoUndo{todoID: t.ID, machineID: am.ID, sessionID: c.SessionID}
	if needsReopen {
		prev := t
		open := false
		if _, err := s.editTodoWithCloseActivity(ctx, t.ID, db.TodoEdit{Done: &open}, false); err != nil {
			return Todo{}, resumeTodoUndo{}, fmt.Errorf("reopen todo_id %s: %w", t.ID, err)
		}
		undo.reopened = &prev
	}
	agentName := c.Agent
	if agentName == "" {
		agentName = picked.Agent()
	}
	if err := s.linkTodoAgentWithSource(ctx, t.ID, am.ID, c.SessionID, picked.Title(), picked.Cwd(), agentName,
		"", "manual", "resume"); err != nil {
		if undo.reopened != nil {
			s.rollbackReopenTodo(context.WithoutCancel(ctx), *undo.reopened)
		}
		return Todo{}, resumeTodoUndo{}, fmt.Errorf("resume it on its to-do: %w", err)
	}
	undo.relinked = !picked.Active()
	relinked, _ := s.todoNow(t.ID)
	s.logf("resume todo %s: re-linked agent %s/%s (reopened=%v)", t.ID, am.ID, short(c.SessionID), needsReopen)
	return formatTodo(relinked), undo, nil
}

func (s *Service) rollbackResumeState(ctx context.Context, undo resumeTodoUndo) {
	if undo.todoID == "" {
		return
	}
	if undo.relinked {
		s.rollbackResumeTodo(ctx, undo.todoID, undo.machineID, undo.sessionID)
	}
	if undo.reopened != nil {
		s.rollbackReopenTodo(ctx, *undo.reopened)
	}
}

func (s *Service) rollbackReopenTodo(ctx context.Context, prev Todo) {
	doneAt := time.Now().UTC()
	if prev.DoneAt != nil {
		doneAt = *prev.DoneAt
	}
	s.todos.writing.Lock()
	var doneKeys [][2]string
	if st := s.todoDB(); st != nil {
		var row *db.TodoRow
		var err error
		if prev.StartError != "" {
			row, err = st.FailTodo(ctx, prev.ID, prev.StartError, doneAt)
		} else {
			done, reason := true, prev.DoneReason
			row, err = st.EditTodo(ctx, prev.ID, db.TodoEdit{Done: &done, DoneReason: &reason}, doneAt)
		}
		if err != nil {
			s.logf("resume todo %s: rollback reopen: %v", prev.ID, err)
		} else if row != nil {
			_, doneKeys, _ = s.setTodoRow(prev.ID, *row, nil)
		}
	} else {
		_, doneKeys, _ = s.setTodoRow(prev.ID, todoRowOf(prev), nil)
	}
	s.todos.writing.Unlock()
	if len(doneKeys) > 0 || s.todoDB() == nil {
		s.todoRowSet(ctx, doneKeys)
	}
	s.logf("resume todo %s: rolled back reopen", prev.ID)
}

func (s *Service) confirmReopenForResume(ctx context.Context, machine, self string, t Todo, am Device, c proto.Session, why, text string, approvalInput json.RawMessage) (string, error) {
	reopenLine := i18n.T(s.lang(ctx), "assistant-todos.reopen_card", i18n.Args{"title": clip(t.Title, 80)})
	summary := taskapp.BuildReopenResumeCardSummary(reopenLine, s.resumeNote(ctx, c, am, why), text)
	return s.confirmTodoCard(ctx, machine, self, "todo_reopen", summary, approvalInput, t.ID)
}

// reopenAndResumeTodo executes todo_reopen/task_reopen with resume=true through agent_send's
// confirmation, reopen+re-link, resumeAndSend, and rollback path.
func (s *Service) reopenAndResumeTodo(ctx context.Context, machine, self string, req taskapp.ReopenRequest) (string, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return "", err
	}
	t, ok := s.todoNow(req.ID())
	if !ok {
		return "", fmt.Errorf("todo_id %s: there is no such to-do", req.ID())
	}
	picked, err := taskapp.CheckReopenResumeTarget(t.ID, self, t.Origin, supervisorOf(t), t.DoneAt != nil, req, resumeTodoCandidates(t))
	if err != nil {
		return "", err
	}
	sendArgs, _ := json.Marshal(map[string]any{
		"machine":    picked.MachineID(),
		"session_id": picked.SessionID(),
		"text":       req.Text(),
		"resume":     true,
		"resume_why": req.ResumeWhy(),
		"todo_id":    t.ID,
	})
	return s.runTool(ctx, machine, self, "agent_send", sendArgs)
}

// rollbackResumeTodo undoes an activateResumeTodo re-link when the send does not happen (a refusal after the link, a
// declined confirmation, or a node start that failed for a known reason): the link is released again so the to-do is
// unassigned as before. A start whose result is unknown keeps the link, as the session may still come up. Best
// effort: a failure here only logs, the caller's original error stands.
func (s *Service) rollbackResumeTodo(ctx context.Context, todoID, mid, sid string) {
	now := time.Now().UTC()
	s.todos.writing.Lock()
	if st, ok := s.todoDB().(todoAgentReleaser); ok {
		if err := st.ReleaseTodoAgent(ctx, todoID, mid, sid, now); err != nil {
			s.logf("resume todo %s: rollback release: %v", todoID, err)
		}
	}
	s.todos.mu.Lock()
	if t, ok := s.todos.todos[todoID]; ok {
		for i := range t.Agents {
			if t.Agents[i].MachineID == mid && t.Agents[i].SessionID == sid && t.Agents[i].ReleasedAt == nil {
				t.Agents[i].ReleasedAt = &now
				t.UpdatedAt = now
			}
		}
	}
	if key := [2]string{mid, sid}; s.todos.activeBySession[key] == todoID {
		delete(s.todos.activeBySession, key)
	}
	s.todos.unlockMutated()
	s.todos.writing.Unlock()
	s.linksChanged(ctx)
	s.todosChanged(ctx)
	s.logf("resume todo %s: rolled back the re-link of %s/%s", todoID, mid, short(sid))
}

func eventMayResume(c proto.Session) error { return taskapp.EventMayResume(c, agentLabel(c)) }

func contextFull(c proto.Session) bool { return taskapp.ContextFull(c) }

func compactable(c proto.Session) bool {
	return taskapp.Compactable(c, codexAppSpace, stoppedAgent(c))
}

const codexAppSpace = "codex_app"

func compactFailed(c proto.Session, am Device, err error, resumed bool) error {
	return taskapp.CompactFailed(agentLabel(c), am.Name, err, resumed, taskapp.AgentQuit(err))
}

const compactSendWait = 15 * time.Minute

func resumeFailed(c proto.Session, am Device, err error) error {
	return taskapp.ResumeFailed(agentLabel(c), am.Name, err)
}

// resumeAndSend resumes stopped agent c of am with params' text as its first message (taskapp.ResumeParams) and says so in
// conversation self: on task's card when the send made or found one, else on the open task of self's it is on.
// handed is what the receipt says of the attachments. The text is noted before it goes, as any agent_send's
// (noteAgentSend, #7539).
func (s *Service) resumeAndSend(ctx context.Context, self string, am Device, c proto.Session, params map[string]any, why, told, handed string,
	task *handedTask) (string, error) {
	text, _ := params["text"].(string)
	wait := 5 * time.Minute // a resume can take minutes
	if contextFull(c) {
		wait += compactSendWait // and then a compaction (#11137)
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), wait)
	defer cancel()
	sendNote, err := s.noteAgentSend(sctx, self, am.ID, c.SessionID, "", text) // more from its task's conversation reopens an accepted task (#6726, #7539)
	if err != nil {
		return "", task.sendFailed(sctx, s, err)
	}
	var res struct {
		Session proto.Session `json:"session"`
	}
	full := contextFull(c) // resumeAllowed let only a compactable one through
	goalBeforeText := c.Agent == "codex" && c.Goal != nil
	if c.Agent == "codex" {
		if t, ok := s.openTodoOfAgent(am.ID, c.SessionID); ok {
			waiting, _ := taskGoalWait(t)
			goalPaused := c.Goal != nil && c.Goal.Status == proto.GoalPaused
			knownPark, knownErr := s.goalSync.wake.Known(sctx, s.wakeStore(), codexwake.Key{Machine: wireids.MachineID(am.ID), Session: wireids.SessionID(c.SessionID)})
			if knownErr != nil {
				return "", task.sendFailed(sctx, s, knownErr)
			}
			goalBeforeText = goalBeforeText || dispatchguard.WakeRequired(waiting, knownPark, goalPaused)
		}
	}
	startParams := taskapp.ResumeParams(c.SessionID, text)
	if full || goalBeforeText {
		// Resumed without a first message, then the text sent with compact_if_full: the node compacts it with its own
		// /compact first and sends once that is done (#11137). A managed Codex wake uses the second send too,
		// because a cached row can lack goal metadata while the node still owns a paused guard goal.
		delete(startParams, "prompt")
	} else {
		// The text goes through Persona's route with its source, as an A2A start's: never the owner typing (#26538).
		id, _ := params["client_msg_id"].(string)
		startParams["client_msg_id"], startParams["message_source"] = cmp.Or(id, "agent-resume:"+randomHex(16)), params["message_source"]
	}
	s.autonomyEngine().ForwardContentTaintParam(startParams, params)
	resumeTodoID := ""
	if task != nil {
		resumeTodoID = task.todo.ID
		sctx = context.WithValue(sctx, placementTaskKey{}, task.todo.ID)
	} else if t, ok := s.openTodoOfAgent(am.ID, c.SessionID); ok {
		resumeTodoID = t.ID
	}
	if err := checkStopLossStart(s, sctx, resumeTodoID, am.ID, cmp.Or(c.Launcher, c.Agent), c.Model); err != nil {
		sendNote.sent(sctx, err)
		return "", task.sendFailed(sctx, s, err)
	}
	err = s.call(sctx, am.ID, DeviceSessionStart, startParams, &res)
	if err != nil {
		if full && sendUnknown(err) {
			// This start carried no prompt. Keep supervision of the possibly resumed agent, but no turn is
			// attributed to text that the second call never sent.
			sendNote.sent(sctx, rpc.NotSent(err))
			if task != nil && task.made {
				s.taskCard(sctx, task.self, task.todo.ID, task.wake)
			}
			return "", rpc.NotSent(fmt.Errorf("%w (the agent may have resumed without a first message; check with agent_read before resuming again)", err))
		}
		sendNote.sent(sctx, err)
		if sendUnknown(err) {
			return "", task.sendFailed(sctx, s, err)
		}
		return "", task.sendFailed(sctx, s, resumeFailed(c, am, err))
	}
	if owner, ok := ownerAnswerContext(ctx); ok {
		owner.startSucceeded = true
	}
	s.autonomyEngine().RecordSessionTaintFromParams(s.canonical(am.ID), c.SessionID, startParams, time.Now())
	compacted := ""
	if full || goalBeforeText {
		send := maps.Clone(params)
		send["session_id"] = c.SessionID
		send["compact_if_full"] = true
		var sent struct {
			Compacted bool `json:"compacted"`
		}
		err = s.call(sctx, am.ID, DeviceSessionSend, send, &sent)
		sendNote.sent(sctx, err)
		if err != nil {
			if sendUnknown(err) {
				return "", task.sendFailed(sctx, s, err)
			}
			if northstar.ErrCode(err) == proto.CodeCompactFailed {
				return "", task.sendFailed(sctx, s, compactFailed(c, am, err, true))
			}
			return "", task.sendFailed(sctx, s, fmt.Errorf("resumed %s on %s, but the text did not go in: %w", agentLabel(c), am.Name, err))
		}
		s.logf("resume %s on %s: context %d of %d, compacted before the text: %v", short(c.SessionID), am.ID, c.ContextTokens, c.ContextWindow, sent.Compacted)
		if sent.Compacted {
			compacted = fmt.Sprintf(" Its context was nearly full (%d of %d tokens), so it compacted it with its own /compact first.", c.ContextTokens, c.ContextWindow)
		}
	} else {
		sendNote.sent(sctx, err)
	}
	s.progressMade(am.ID, c.SessionID, time.Now())
	s.logf("resume %s on %s for %s: %s", short(c.SessionID), am.ID, self, why)
	note := s.resumeNote(sctx, c, am, why)
	said := ""
	if task != nil {
		said = task.sent(sctx, s, told)
		s.noteResume(sctx, self, task.todo.ID, am.ID, c.SessionID, note)
		s.ensureSupervisor(sctx, task.todo.ID) // made or kept by adoptAgent; never left without a supervisor
		if err := s.clearTimedOut(sctx, task.todo.ID); err != nil {
			s.logf("task %s: clear timed_out on resume: %v", task.todo.ID, err)
		}
	} else if t, ok := s.openTodoOfAgent(am.ID, c.SessionID); ok {
		s.ensureSupervisor(sctx, t.ID) // its task goes on with a supervisor, as a successor's does (tasks_successor.go)
		s.releaseHold(sctx, t.ID)      // its supervisor sent it on: follow-ups go again (decision.go)
		if t.Supervision != nil && t.Supervision.state(t) == reviewTimedOut {
			if err := s.clearTimedOut(sctx, t.ID); err != nil {
				s.logf("task %s: clear timed_out on resume: %v", t.ID, err)
			}
		}
		body := map[string]string{"text": told, "from": routedFromAssistant,
			"machine_id": am.ID, "session_id": c.SessionID}
		if owner, ok := ownerAnswerContext(ctx); ok {
			// A relayed owner answer is the hub's line, not Persona's own assistant message. The timeline checks
			// `from` before `relay`, so keeping from=assistant would misclassify it.
			delete(body, "from")
			body["relay"] = owner.relay
			if short := clip(oneLine(owner.answer), cardanswer.LineMax); short != "" {
				body["answer"] = short
			}
			body["delivery"] = "resumed_same_session"
			var feedErr error
			owner.item, feedErr = s.appendFeed(sctx, self, feedRouted, t.ID, body)
			owner.feedErr = feedErr
		} else if _, err := s.appendFeed(sctx, self, feedRouted, t.ID, body); err != nil {
			s.logf("task %s: routed feed: %v", t.ID, err)
		}
		s.noteResume(sctx, self, t.ID, am.ID, c.SessionID, note)
		said = fmt.Sprintf(" It works for your task %s (%q).", t.ID, t.Title)
	}
	return fmt.Sprintf("Resumed %s on %s (same session, with its context, on its own launcher and permission mode) and sent.",
		agentLabel(c), am.Name) + compacted + handed + said, nil
}

// resumeNote is the line the user reads about a resume: which agent, where, and why.
func (s *Service) resumeNote(ctx context.Context, c proto.Session, am Device, why string) string {
	return i18n.T(s.lang(ctx), "assistant-tasks.resume_note", i18n.Args{"agent": agentLabel(c), "machine": am.Name, "why": why})
}

// noteResume puts the resume's note on task id's card in conversation self, as Persona's, naming the run it resumed
// (machine, sid; #10465).
func (s *Service) noteResume(ctx context.Context, self, id, machine, sid, note string) {
	if _, err := s.appendFeed(ctx, self, feedRouted, id, map[string]string{"text": note, "from": routedFromAssistant,
		"machine_id": machine, "session_id": sid}); err != nil {
		s.logf("task %s: resume feed: %v", id, err)
	}
}

func cleanWhy(why string) string { return taskapp.CleanResumeWhy(why) }
