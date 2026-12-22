package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

var errOwnerAnswerActiveAgent = errors.New("another Agent is already active on this task")

// resumeForOwnerAnswer tries the task's stopped Agent before an explicit owner answer is handed to its supervisor.
// The second result says the answer was written to the task feed after a successful resume. A returned error may be
// uncertain; the router then stops rather than risking a second start or a successor.
func (s *Service) resumeForOwnerAnswer(ctx context.Context, t Todo, c proto.Session, text string,
	guard func(Todo) bool, answer *ownerDecisionAnswer) (FeedItem, bool, error) {
	link, ok := ownerAnswerLink(t, c)
	if !ok {
		return FeedItem{}, false, agentUnavailable("assistant-tasks.route_no_agent")
	}
	// The listed row may use a companion id while the task link keeps the pane/placeholder id. The node resolves
	// that alias on session.start; keeping the stored id also makes supervision lookup and rollback exact.
	c.SessionID = link.SessionID
	if guard != nil {
		cur, ok := s.todoNow(t.ID)
		if !ok {
			return FeedItem{}, false, db.ErrTodoNotFound
		}
		if !guard(cur) {
			return FeedItem{}, false, db.ErrTodoCompleted
		}
	}
	am, ok := s.device(ctx, c.MachineID)
	if !ok || !am.Reachable {
		return FeedItem{}, false, agentUnavailable("assistant-tasks.route_offline")
	}
	if current, ok := s.openTodoOfAgent(am.ID, c.SessionID); ok && current.ID != t.ID {
		return FeedItem{}, false, answerResumePreflightError{fmt.Errorf("%s is already active on another open task %s", agentLabel(c), current.ID)}
	}
	if current, ok := s.todoNow(t.ID); ok {
		if active := s.otherRunningOwnerAnswerAgent(ctx, current, c); active != nil {
			return FeedItem{}, false, answerResumePreflightError{fmt.Errorf("%w: %s/%s", errOwnerAnswerActiveAgent,
				active.MachineID, active.SessionID)}
		}
	}
	// A stopped row usually retains its task link. A released link must be reactivated before resumeAllowed's
	// open-task supervision check and restored if this start definitely did not happen. The router has already
	// established that this answer is for t and that no linked Agent can receive it, so the explicit agent_send
	// "latest released Agent" restriction does not apply here.
	relinked := false
	if _, open := s.openTodoOfAgent(am.ID, c.SessionID); !open {
		if err := s.relinkAgentForOwnerAnswer(ctx, t, c, link); err != nil {
			return FeedItem{}, false, err
		}
		relinked = true
	}
	why := s.answerResumeWhy(ctx)
	if err := s.resumeAllowed(ctx, t.Origin, am, c, why, nil, resumeReview{}); err != nil {
		if relinked {
			s.rollbackResumeTodo(context.WithoutCancel(ctx), t.ID, am.ID, c.SessionID)
		}
		return FeedItem{}, false, answerResumePreflightError{error: err}
	}
	if guard != nil {
		cur, ok := s.todoNow(t.ID)
		if !ok {
			if relinked {
				s.rollbackResumeTodo(context.WithoutCancel(ctx), t.ID, am.ID, c.SessionID)
			}
			return FeedItem{}, false, db.ErrTodoNotFound
		}
		if !guard(cur) {
			if relinked {
				s.rollbackResumeTodo(context.WithoutCancel(ctx), t.ID, am.ID, c.SessionID)
			}
			return FeedItem{}, false, db.ErrTodoCompleted
		}
	}
	params := map[string]any{"session_id": c.SessionID, "text": text}
	if askedAt, ok := taskDecisionSend(ctx); ok {
		params["client_msg_id"] = decisionSendClientMsgID(t.ID, askedAt, c.SessionID, text)
	}
	_, err := s.resumeAndSend(ctx, t.Origin, am, c, params, why, text, "", nil)
	if err != nil {
		// A full-context resume starts the session without a prompt and sends the answer afterwards. Any error from
		// that second call is post-start even when the node gives a definite refusal. For an ordinary resume the
		// prompt was part of session.start; uncertain writes keep the link, while a definite start refusal may roll
		// back and use the original fallback.
		postStart := answer != nil && answer.startSucceeded
		if relinked && !postStart && !answerResumeUncertain(err) {
			s.rollbackResumeTodo(context.WithoutCancel(ctx), t.ID, am.ID, c.SessionID)
		}
		if postStart {
			err = answerResumeAfterStartError{error: err}
		}
		return FeedItem{}, false, err
	}
	if answer.feedErr != nil {
		return FeedItem{}, true, wordsSent{answer.feedErr}
	}
	return answer.item, true, nil
}

// ownerAnswerSendableAgents keeps only rows that can actually take a direct send for an explicit owner answer.
// Some runtime rows (notably codex_app_server) are offline yet do not satisfy stoppedAgent. They become resume
// candidates instead of going to session.send and failing with agent_stopped. Automatic routes are untouched.
func ownerAnswerSendableAgents(ctx context.Context, live []proto.Session, last proto.Session, relay string,
	guard func(Todo) bool) ([]proto.Session, proto.Session) {
	if _, ok := ownerAnswerContext(ctx); !ok || relay == "" && guard == nil {
		return live, last
	}
	sendable := live[:0]
	for _, c := range live {
		if c.Status == proto.StatusOffline || c.Status == proto.StatusInterrupted ||
			c.Capabilities != nil && !c.Capabilities.Send {
			if last.SessionID == "" || c.UpdatedAt.After(last.UpdatedAt) {
				last = c
			}
			continue
		}
		sendable = append(sendable, c)
	}
	return sendable, last
}

// ownerAnswerResumeCandidate resolves the latest non-dismissed task link even after the active link was released or
// omitted from the machine's list. It never chooses a subagent. The node's own resume guards remain authoritative.
func (s *Service) ownerAnswerResumeCandidate(ctx context.Context, t Todo) (proto.Session, bool) {
	links := slices.Clone(t.Agents)
	slices.SortFunc(links, func(a, b TodoAgent) int { return b.LinkedAt.Compare(a.LinkedAt) })
	pipeline, err := s.loadRolePipeline(ctx, t.ID)
	if err != nil {
		s.logf("task %s: owner answer resume pipeline lookup: %v", t.ID, err)
	}
	for _, a := range links {
		if a.DismissedAt != nil || a.ReleasedAt != nil && rolepipeline.IsReleasedReadonlyStageCandidate(pipeline, a.MachineID, a.SessionID) {
			continue
		}
		c, _, ok := s.resolveTaskSession(ctx, a.MachineID, a.SessionID)
		if !ok || c.IsSubagent {
			continue
		}
		c.MachineID, c.SessionID = a.MachineID, a.SessionID
		c.Cwd = cmp.Or(c.Cwd, a.Cwd)
		c.Agent = cmp.Or(c.Agent, a.Agent)
		return c, true
	}
	return proto.Session{}, false
}

// ownerAnswerLink finds the task link represented by c, including a listed companion/alias row.
func ownerAnswerLink(t Todo, c proto.Session) (TodoAgent, bool) {
	for _, a := range t.Agents {
		if a.DismissedAt == nil && a.MachineID == c.MachineID && sessionNamesID(c, a.SessionID) {
			return a, true
		}
	}
	return TodoAgent{}, false
}

// otherRunningOwnerAnswerAgent returns another linked Agent that can actually receive a send. An unreleased link is
// not proof that its process runs: a successor can leave the stopped predecessor's link active. A list/read failure
// is not treated as a running competitor; the existing node resume guards still reject real conflicts.
func (s *Service) otherRunningOwnerAnswerAgent(ctx context.Context, t Todo, c proto.Session) *TodoAgent {
	for i := range t.Agents {
		a := &t.Agents[i]
		if a.DismissedAt != nil || a.MachineID != c.MachineID || a.SessionID == c.SessionID || sessionNamesID(c, a.SessionID) {
			continue
		}
		row, _, ok := s.resolveTaskSession(ctx, a.MachineID, a.SessionID)
		if !ok || stoppedAgent(row) || row.Status == proto.StatusOffline || row.Status == proto.StatusInterrupted ||
			row.Capabilities != nil && !row.Capabilities.Send {
			continue
		}
		return a
	}
	return nil
}

// relinkAgentForOwnerAnswer reactivates the exact session selected by the router. It deliberately does not revive a
// dismissed link: dismissal is an explicit removal. The normal task-state and ownership guards still apply.
func (s *Service) relinkAgentForOwnerAnswer(ctx context.Context, t Todo, c proto.Session, link TodoAgent) error {
	if err := othersTask(c, t, t.Origin); err != nil {
		return err
	}
	if t.DoneAt != nil {
		return db.ErrTodoCompleted
	}
	if active := s.otherRunningOwnerAnswerAgent(ctx, t, c); active != nil {
		return answerResumePreflightError{fmt.Errorf("%w: %s/%s", errOwnerAnswerActiveAgent,
			active.MachineID, active.SessionID)}
	}
	agentName := c.Agent
	if agentName == "" {
		agentName = link.Agent
	}
	if err := s.linkTodoAgentWithSource(ctx, t.ID, c.MachineID, c.SessionID, link.Title, link.Cwd, agentName,
		"", "answer_resume", "resume"); err != nil {
		return err
	}
	return nil
}

func (s *Service) answerResumeWhy(ctx context.Context) string {
	return i18n.T(s.lang(ctx), "assistant-tasks.answer_resume_why")
}

// noteAnswerTakeover records why the owner's answer could not stay with the original session. The supervisor handoff
// itself remains the existing decisionNotDelivered path; this line only explains the recovery choice in task history.
func (s *Service) noteAnswerTakeover(ctx context.Context, conversation, todoID string, c proto.Session, cause error) {
	lang := s.lang(ctx)
	reason := clip(oneLine(i18n.Localize(cause, lang)), 240)
	if reason == "" {
		reason = "the original session could not be resumed"
	}
	_, _ = s.appendFeed(context.WithoutCancel(ctx), conversation, feedRouted, todoID, map[string]string{
		"text":       i18n.T(lang, "assistant-tasks.answer_takeover_note", i18n.Args{"reason": reason}),
		"from":       routedFromAssistant,
		"delivery":   "supervisor_takeover",
		"machine_id": c.MachineID, "session_id": c.SessionID,
	})
}

// answerResumePreflightError marks a failure before session.start was attempted. Its timeout therefore cannot be an
// uncertain start and may use the original supervisor/successor fallback.
type answerResumePreflightError struct{ error }

func (e answerResumePreflightError) Unwrap() error { return e.error }

// answerResumeAfterStartError marks a failure after session.start succeeded (the optional compaction send). The
// Agent may be running even when this later error is definite, so no successor or link rollback is allowed.
type answerResumeAfterStartError struct{ error }

func (e answerResumeAfterStartError) Unwrap() error { return e.error }

func answerResumePostStartError(err error) bool {
	var afterStart answerResumeAfterStartError
	return errors.As(err, &afterStart)
}

// answerResumeCanTakeOver excludes state/store failures and uncertain writes from the supervisor fallback. A coded
// node refusal is a definite "nothing started" for session.start and is exactly when a replacement may be considered.
func answerResumeUncertain(err error) bool {
	if err == nil {
		return false
	}
	var preflight answerResumePreflightError
	if errors.As(err, &preflight) {
		return false // session.start was never attempted, even when the preflight lookup timed out
	}
	return sendUnknown(err) || startResultUnknown(err)
}

func answerResumeCanTakeOver(err error) bool {
	if err == nil || answerResumeUncertain(err) {
		return false
	}
	var notKept errSendNotKept
	if errors.As(err, &notKept) {
		return false
	}
	var afterStart answerResumeAfterStartError
	if errors.As(err, &afterStart) {
		return false
	}
	if errors.Is(err, db.ErrTodoCompleted) || errors.Is(err, db.ErrTodoNotFound) || errors.Is(err, errAcceptStore) ||
		errors.Is(err, errOwnerAnswerActiveAgent) {
		return false
	}
	return true
}
