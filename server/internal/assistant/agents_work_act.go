package assistant

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/turnrecovery"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modelretry"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// ---- acting ----

const maxRateLimitRetries = 2
const repeatedUpstreamStopReason = "repeated no-progress upstream failures"

func stoppedTransientLine(l i18n.Lang, c proto.Session, errText string, repeatedNoProgress bool) string {
	up := sessionTurnErrorCode(c) == proto.TurnErrorUpstreamUnavailable || c.TurnErrorCode == proto.TurnErrorUpstreamUnavailable ||
		modelretry.GatewayOrUpstreamFailure(c.TurnError)
	return turnrecovery.StoppedTransientLine(l, c.Assistant, transientRateLimited(c), capacityUnavailableTurn(c), up, errText, repeatedNoProgress)
}

// stopTransientRetry applies the same policy when scheduling and before sending a continuation.
func (s *Service) stopTransientRetry(ctx context.Context, machine string, c proto.Session, e *db.SessionWork, cfg assistantwire.TriageConfig) (stopped, tryBackup bool) {
	w := &e.Work
	maxRetries := transientMaxRetries(cfg)
	w.Attempts, w.Max = e.Retries, maxRetries
	limited := transientRateLimited(c)
	if !limited || e.RateLimitLauncher != c.Launcher {
		e.RateLimitRetries, e.RateLimitLauncher = 0, ""
	}
	if limited {
		w.Attempts, w.Max = e.RateLimitRetries, min(maxRateLimitRetries, maxRetries)
	}
	errText, fullErr := cmp.Or(w.Wait, c.TurnError), cmp.Or(c.TurnError, w.Wait)
	var reason string
	switch {
	case modelretry.LocalNetworkFailure(fullErr):
		reason = "local network or DNS failure"
	case !models.AccountPoolRetryAllowed(c, e.Retries, cfg.AccountExhaustionMaxRetries):
		reason = fmt.Sprintf("account pool exhausted (budget %d, sent %d)", cfg.AccountExhaustionMaxRetries, e.Retries)
	case !turnrecovery.DesyncRetryAllowed(c, e.Retries):
		e.WakeAt, w.WakeAt, e.Retries = nil, time.Time{}, 0
		w.Line = turnrecovery.StoppedLine(s.lang(ctx), "runtime_step_desync_stopped", errText)
		s.logf("work %s/%s: not continued: the runtime cancelled its own tool steps again", machine, short(c.SessionID))
		return true, false
	case upstreamInvalidArgument(c):
		auto := s.autonomousOrchestration(ctx) && s.triageSwitches(ctx).transientOn()
		if goOn, _ := turnrecovery.InvalidArgumentContinue(auto, e.Retries, auto && e.Retries == 1 && s.invalidArgumentModel(ctx, machine, c) != ""); !goOn {
			e.WakeAt, w.WakeAt, e.Retries = nil, time.Time{}, 0
			w.Line = turnrecovery.StoppedLine(s.lang(ctx), "upstream_invalid_argument_stopped", errText)
			s.logf("work %s/%s: not continued: the service refused the turn with a bare 400 (sent %d)", machine, short(c.SessionID), w.Attempts)
			return true, false
		}
	case limited && e.RateLimitRetries >= w.Max:
		reason = fmt.Sprintf("rate-limit retry budget exhausted (sent %d, budget %d)", e.RateLimitRetries, w.Max)
	case turnrecovery.EarlyUpstreamStop(sessionTurnErrorCode(c), c.TurnErrorCode, modelretry.AccountExhausted(fullErr), capacityUnavailableTurn(c)):
		// The node's streak survives a new wake and a reset of e.Retries. After two consecutive no-work failures,
		// replaying the same context is more likely to repeat a deterministic rejection than to recover; stop now
		// instead of spending the whole retry budget, and let the configured gateway fallback try another channel.
		reason = repeatedUpstreamStopReason
	case e.Retries >= maxRetries:
		reason = fmt.Sprintf("transient retry budget exhausted (sent %d, budget %d)", e.Retries, maxRetries)
	case c.Launcher != "":
		if h, unusable := s.models().LauncherUnusable(ctx, machine, c.Launcher); unusable {
			reason = fmt.Sprintf("launcher %s unusable (%s)", c.Launcher, cmp.Or(h.Kind, h.State))
		}
	}
	if reason == "" {
		return false, false
	}
	e.WakeAt, w.WakeAt = nil, time.Time{}
	w.Line = stoppedTransientLine(s.lang(ctx), c, errText, reason == repeatedUpstreamStopReason)
	s.logf("work %s/%s: not continued: %s", machine, short(c.SessionID), reason)
	return true, turnrecovery.GatewayBackupAllowed(c.Assistant, modelretry.AccountExhausted(c.TurnError),
		modelretry.LocalNetworkFailure(fullErr), modelretry.GatewayOrUpstreamFailure(c.TurnError), upstreamInvalidArgument(c))
}

// A policy stop keeps its retry budget in the work state. A sent or cancelled
// continuation clears it, so neither is mistaken for a stop that needs recovery.
func stoppedOnTransientRateLimit(c proto.Session, w proto.WorkState) bool {
	return !c.Assistant && w.Phase == proto.WorkBlocked && w.On == proto.WaitTransient && w.ResetsAt.IsZero() &&
		w.WakeAt.IsZero() && w.Max > 0 && w.RetiredAt.IsZero() && !w.Deferred && transientRateLimited(c)
}

// Revisit task settlement after committing the stop. The original turn-end
// timer may already have seen a pending retry or not yet have seen triage.
func (s *Service) settleRateLimitStop(ctx context.Context, c proto.Session, e db.SessionWork) {
	if !stoppedOnTransientRateLimit(c, e.Work) {
		return
	}
	t, linked := s.taskOf(ctx, e.MachineID, e.SessionID)
	if !linked {
		return
	}
	if t.Supervision != nil && hasOtherTaskAgent(t, e.MachineID, e.SessionID) {
		// The task receipt waits for all its Agents. Tell the supervisor about
		// this one through the existing stopped-worker handoff in the meantime.
		key := fmt.Sprintf("rate-limit:%s:%s:%d", e.MachineID, e.SessionID, e.TurnAt.UnixMicro())
		s.signal(superviseSignal{Todo: t.ID, Kind: sigIdle, Handoff: true, Key: key, Machine: e.MachineID, Session: e.SessionID,
			Detail: rateLimitRecoveryText(s.lang(ctx))})
	}
	s.scheduleTaskTurnSettle(context.WithoutCancel(ctx), e.MachineID, e.SessionID) // a settle timer: disarmed by the stop (stopTasks)
}

func hasOtherTaskAgent(t Todo, machine, sid string) bool {
	for _, a := range t.Agents {
		if a.ReleasedAt == nil && a.DismissedAt == nil && (a.MachineID != machine || a.SessionID != sid) {
			return true
		}
	}
	return false
}

func rateLimitRecoveryText(l i18n.Lang) string {
	return workT(l, "rate_limit_switch_launcher") + " " + workT(l, "rate_limit_recovery")
}

// actOn decides what the manager does about e's work state and records it on e (wake_at, a card). It sends nothing:
// the tick sends a wake after checking again, and a backup switch can start after the stopped state is stored.
func (s *Service) actOn(ctx context.Context, v *workView, machine string, c proto.Session, e *db.SessionWork) (tryBackup bool) {
	cfg, sw := s.triageCfg(ctx), s.triageSwitches(ctx)
	l := s.lang(ctx)
	w := &e.Work
	if proto.UnrecoverableTurnErrorCode(c.TurnError) != "" || c.TurnErrorKind == proto.TurnErrorUnrecoverable {
		e.WakeAt, w.WakeAt = nil, time.Time{}
		return // An invalid conversation needs a replacement, not a retry card or a scheduled Continue.
	}
	now := time.Now()
	k := [2]string{e.MachineID, e.SessionID}
	s.workWould(k, "") // of the stop before this one
	if w.Phase != proto.WorkBlocked || c.ReadOnlyReason != "" {
		return // nothing to do, or nothing Persona may send it
	}
	s.approveByTask(ctx, k, w, sw.Wake) // a step its task asked for: no card, the wake below (agents_work_authorized.go)
	switch w.On {
	case proto.WaitTransient:
		if !sw.transientOn() {
			w.Line = stoppedTransientLine(l, c, w.Wait, false)
			return
		}
		if stopped, backup := s.stopTransientRetry(ctx, machine, c, e, cfg); stopped {
			if upstreamInvalidArgument(c) && !c.Assistant {
				*w = turnrecovery.InvalidArgumentStoppedWork(l, cmp.Or(w.Wait, c.TurnError), answerLabel(l, answerHandled), answerLabel(l, answerSkip), w.TurnAt, w.At)
				break
			}
			return backup
		}
		capacityQueued := capacityUnavailableTurn(c)
		after := s.models().TransientWakeDelay(ctx, machine, c, e.Retries, cfg, capacityQueued, now)
		at := now.Add(after).UTC()
		e.WakeAt, w.WakeAt = &at, at
		if capacityQueued {
			w.Line = workT(l, "capacity_queued_until", i18n.Args{"time": turnrecovery.LimitClock(at, now, s.location(ctx))})
		}
		s.logf("work %s/%s: auto-continue: transient model error, attempt %d in %s: %s", e.MachineID, short(e.SessionID),
			e.Retries+1, after, clip(w.Wait, 120))
		return
	case proto.WaitExternal, proto.WaitAgent:
		if !w.ResetsAt.IsZero() {
			autoContinue := sw.AutoContinue
			if !sw.Enabled && s.protectedQuotaWait(ctx, machine, c) {
				autoContinue = sw.transientOn() // mechanical quota recovery is independent of semantic triage
			}
			if !actOnLimit(c, e, autoContinue, l, now) {
				if sw.Enabled && !sw.AutoContinue && !c.TurnErrorResumes {
					s.workWould(k, handAutoContinue) // only the switch kept it from being continued at the reset
				}
				return
			}
			break
		}
		if w.Closeout != nil {
			return // A closeout records the dependency without assigning an automatic next step.
		}
		if w.Wait == "" && w.Agent == nil {
			return // a background task or a /loop: it wakes itself
		}
		s.work.mu.Lock()
		a, approved := s.work.approved[k]
		s.work.mu.Unlock()
		if risky(w.Then) && !(approved && a.covers(w)) {
			return // no automatic external action, and no card for a step the agent did not ask about
		}
		if !sw.Wake {
			if sw.Enabled {
				s.workWould(k, handWake) // a named wait with no risky step: only the switch kept it from being woken
			}
			return
		}
		if e.Wakes >= maxWakes(cfg) {
			*w = proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser, TurnAt: w.TurnAt, At: w.At, By: workByRule, Wait: w.Wait, Then: w.Then,
				Line: clip(oneLine(workT(l, "wakes_line", i18n.Args{"wait": w.Wait, "n": e.Wakes})), 60),
				Questions: []proto.Question{{Question: workT(l, "wakes_ask", i18n.Args{"wait": w.Wait, "n": e.Wakes}), Header: workT(l, "header_wakes"),
					Options: []proto.QuestionOption{{Label: answerLabel(l, answerWait)}, {Label: answerLabel(l, answerStop)}}}}}
			break
		}
		at := now.Add(turnrecovery.WakeAfter(w.Every, e.Wakes)).UTC()
		e.WakeAt, w.WakeAt, w.Attempts, w.Max = &at, at, e.Wakes, maxWakes(cfg)
		return
	}
	// Missing evidence is not a user decision. Authorization links have their own relay and manual card path.
	if unsupportedUserWait(w) {
		return
	}
	// An unlinked orphan session inside a Persona-allocated dedicated task workspace whose
	// to-do is already closed or has another active linked agent must not open Needs-You cards.
	if s.isSupersededWorkspaceOrphan(ctx, machine, c) {
		return
	}
	if s.supervisedWorkerLauncherFailure(ctx, c) {
		return
	}
	// On the user: a card. Without the triage none: the session shows its error and the apps' Retry as before.
	if w.On != proto.WaitUser || !sw.Enabled || !sw.Decide || v.isMuted(machine, c.SessionID) {
		if w.On == proto.WaitUser && sw.Enabled && !sw.Decide && w.Link == nil && !v.isMuted(machine, c.SessionID) {
			s.workWould(k, handDecide) // only the switch kept this stop from being a card
		}
		return
	}
	if len(w.Questions) == 0 {
		w.Questions = []proto.Question{{Question: w.Line, Options: []proto.QuestionOption{{Label: answerLabel(l, answerOK)}, {Label: answerLabel(l, answerSkip)}}}}
	}
	why := ""
	if w.Link != nil {
		var done bool
		if done, why = s.authRelay().Relay(ctx, machine, c, w); done {
			return // authorized with the user's account, and the agent told (internal/assistant/authrelay)
		}
	}
	if w.By == workByModel {
		// The model read the link off the reply's prose: the relay may use it, a card may not (workByModel). The
		// reply itself still shows the link to the user.
		if w.Link != nil {
			s.logf("work %s/%s: sign-in link not relayed, no card: %s", machine, short(c.SessionID), clip(oneLine(why), 120))
		}
		return
	}
	if w.Link != nil {
		w.Questions = append([]proto.Question{{Question: linkQuestion(w, s.location(ctx), l) + why, Header: workT(l, "header_auth"),
			Options: []proto.QuestionOption{{Label: answerLabel(l, answerAuthed)}, {Label: answerLabel(l, answerNotNow)}}}}, w.Questions...)
		if len(w.Questions) > 4 {
			w.Questions = w.Questions[:4]
		}
	}
	e.InteractionID = s.openCard(machine, c, *w)
	w.InteractionID = wireids.InteractionID(e.InteractionID)
	return false
}

// actOnLimit decides about a usage-limit wait (docs/assistant/agent-work.md "Usage limits"): none of a wait's risky
// checks or wakes, nothing its next step could set off — it goes on with what the limit stopped. The CLI that goes on
// by itself at the reset is left to it: typing into it would cancel that. Otherwise, with auto_continue on, the
// manager continues it a minute or so after the reset, up to maxLimitContinues times with no productive turn between
// (a reset read too early is refused again at once); then the user is asked. card: e's work is the user's now.
func actOnLimit(c proto.Session, e *db.SessionWork, autoContinue bool, l i18n.Lang, now time.Time) (card bool) {
	w := &e.Work
	if c.TurnErrorResumes || !autoContinue {
		return false
	}
	if e.Retries >= maxLimitContinues {
		*w = proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser, TurnAt: w.TurnAt, At: w.At, By: workByRule, ResetsAt: w.ResetsAt,
			Line: clip(oneLine(workT(l, "limit_again_line", i18n.Args{"n": e.Retries})), 60),
			Questions: []proto.Question{{Question: workT(l, "limit_again_ask", i18n.Args{"n": e.Retries, "error": clip(oneLine(c.TurnError), 300)}),
				Header: workT(l, "header_limit"), Options: []proto.QuestionOption{{Label: answerLabel(l, answerRetry)}, {Label: answerLabel(l, answerSkip)}}}}}
		return true
	}
	at := limitContinueAt(w.ResetsAt, now)
	e.WakeAt, w.WakeAt, w.Attempts, w.Max = &at, at, e.Retries, maxLimitContinues
	return false
}

func linkQuestion(w *proto.WorkState, loc *time.Location, l i18n.Lang) string {
	if !w.Link.ExpiresAt.IsZero() {
		return workT(l, "auth_link_until", i18n.Args{"url": w.Link.URL, "time": w.Link.ExpiresAt.In(loc).Format("15:04")})
	}
	return workT(l, "auth_link", i18n.Args{"url": w.Link.URL})
}

// workCard is the card asking w's questions about c (shown and pushed like any question, answered with
// manager.action); its answer goes to the agent.
func workCard(machine string, c proto.Session, w proto.WorkState, id string) proto.Interaction {
	ix := proto.Interaction{
		ID: id, MachineID: machine, SessionID: c.SessionID, SessionTitle: agentLabel(c), Cwd: c.Cwd,
		Kind: proto.IxQuestion, ToolName: workCardTool, Summary: w.Line, Questions: w.Questions, CanCancel: true, NoHandBack: true,
		CreatedAt: time.Now().UTC(), ExpiresAt: w.TurnAt.Add(workCardTTL).UTC(),
	}
	if c.Agent != "" && c.Agent != "claude" {
		ix.Agent, ix.AgentLabel = c.Agent, c.AgentLabel
	}
	return markWorkCardDefers(ix)
}

// markWorkCardDefers makes the answers the manager settles without messaging the agent explicit to clients. Built-in
// labels and restored legacy cards predate option actions; marking them here keeps those cards dismissible too.
func markWorkCardDefers(ix proto.Interaction) proto.Interaction {
	ix.Questions = append([]proto.Question(nil), ix.Questions...)
	for i, q := range ix.Questions {
		q.Options = append([]proto.QuestionOption(nil), q.Options...)
		for j, o := range q.Options {
			if o.Action != "" || q.MultiSelect {
				continue
			}
			local := deferredWorkOption(q, o.Label)
			switch canonicalAnswer(o.Label) {
			case answerSkip, answerNotNow, answerStop, answerHold:
				local = true
			}
			if local {
				q.Options[j].Action = proto.QuestionOptionDefer
			}
		}
		ix.Questions[i] = q
	}
	return ix
}

var errModelRouteUnavailable = &rpc.Error{
	Code:    "model_route_unavailable",
	Message: "this session's model is unavailable and cannot process a reply; dismiss this card and switch the model or start a new session",
}

// parseWorkResolution collects non-empty answers paired with ix's questions and their canonical keys.
func parseWorkResolution(ix proto.Interaction, r proto.Resolution) ([]agentAnswerItem, map[string]bool) {
	var items []agentAnswerItem
	only := map[string]bool{}
	for _, q := range ix.Questions {
		a := strings.TrimSpace(r.Answers[q.Question])
		if a == "" {
			continue
		}
		items = append(items, agentAnswerItem{q.Question, a})
		if deferredWorkOption(q, a) {
			only[answerSkip] = true
		} else {
			only[canonicalAnswer(a)] = true
		}
	}
	return items, only
}

// isWorkContinueOnly reports whether only resolves strictly to one of the explicit retry/handled actions.
func isWorkContinueOnly(items []agentAnswerItem, only map[string]bool) bool {
	return len(items) > 0 && len(only) == 1 && (only[answerRetry] || only[answerHandled] || only[answerAuthed])
}

// workResolutionIsContinue reports whether r picks an offered retry/handled option rather than free-text input.
func workResolutionIsContinue(ix proto.Interaction, r proto.Resolution) bool {
	if r.Cancel || r.Dismiss {
		return false
	}
	items, only := parseWorkResolution(ix, r)
	if !isWorkContinueOnly(items, only) {
		return false
	}
	for _, q := range ix.Questions {
		a := strings.TrimSpace(r.Answers[q.Question])
		if a == "" {
			continue
		}
		offered := false
		for _, opt := range q.Options {
			if opt.Label == a || canonicalAnswer(opt.Label) == canonicalAnswer(a) {
				offered = true
				break
			}
		}
		if !offered {
			return false
		}
	}
	return true
}

// brokenModelSession reads the raw node session first so a pending NeedsYou card
// does not mask TurnError, and reports whether the session failed on an unavailable
// model route or refusal fallback.
func (s *Service) brokenModelSession(machine, sid string) (proto.Session, string, bool) {
	sess, ok := s.nodeSession(machine, sid)
	if !ok {
		sess, ok = s.decoratedSession(machine, sid)
	}
	if !ok {
		return proto.Session{}, "", false
	}
	errText, _ := latestTurnError(sess)
	if errText == "" {
		return sess, "", false
	}
	sess.TurnError = errText
	code := sessionTurnErrorCode(sess)
	return sess, code, code == proto.TurnErrorModelRoute || code == proto.TurnErrorModelFallbackUnavailable
}

// canHandoffBrokenModel reports whether ix's session has a broken model route whose
// open Todo has active supervision able to accept a handoff signal.
func (s *Service) canHandoffBrokenModel(ctx context.Context, ix proto.Interaction) (Todo, proto.Session, bool, bool) {
	sess, _, broken := s.brokenModelSession(ix.MachineID, ix.SessionID)
	if !broken {
		return Todo{}, proto.Session{}, false, false
	}
	t, open := s.openTodoOfAgent(ix.MachineID, ix.SessionID)
	if !open || t.Supervision == nil {
		return Todo{}, sess, false, true
	}
	probe := superviseSignal{Todo: t.ID, Kind: sigIdle, Handoff: true}
	if !s.supervisionAllowed(ctx, probe) || s.reporterStopped(ctx, t.Origin) {
		return Todo{}, sess, false, true
	}
	return t, sess, true, true
}

// handoffBrokenModelAnswer intercepts custom replies aimed at a session whose model route failed:
// supervised Todo workers hand the user's replacement instruction off to the Todo's supervisor so it
// can launch a working replacement model/session instead of feeding an infinite 404 popup loop.
func (s *Service) handoffBrokenModelAnswer(ctx context.Context, ix proto.Interaction, summary string) (handedOff bool, broken bool) {
	t, sess, canHandoff, isBroken := s.canHandoffBrokenModel(ctx, ix)
	if !isBroken {
		return false, false
	}
	if !canHandoff {
		return false, true
	}
	sum := sha256.Sum256([]byte(summary))
	key := "model_route_answer|" + ix.ID + "|" + hex.EncodeToString(sum[:6])
	detail := fmt.Sprintf("用户在模型不可用卡片回复了替换指示（未发给失效会话 %s/%s，原错误：%s）：%s。请由你切换可用模型或新建替换会话继续处理。", ix.MachineID, short(ix.SessionID), clip(oneLine(sess.TurnError), 160), clip(oneLine(summary), 300)) // i18n-ignore: supervisor prompt
	sig := superviseSignal{
		Todo:    t.ID,
		Kind:    sigIdle,
		Key:     key,
		Handoff: true,
		Machine: ix.MachineID,
		Session: ix.SessionID,
		Detail:  detail,
		At:      time.Now(),
	}
	if !s.signalReplacing(nil, sig) {
		return false, true
	}
	return true, true
}

func joinWorkAnswerSummary(items []agentAnswerItem) string {
	parts := make([]string, 0, len(items))
	for _, it := range items {
		if a := strings.TrimSpace(it.answer); a != "" {
			parts = append(parts, a)
		}
	}
	return strings.Join(parts, "; ")
}

// workResolutionSends reports whether this answer reaches sendToSession. Dismiss, defer and an external wait finish
// in the manager; continue, retry and custom answers need a running agent. resolveAnswer uses this before claiming a
// card, so a stopped agent refuses only the answers that would send it a message.
func workResolutionSends(ix proto.Interaction, r proto.Resolution) bool {
	if r.Cancel || r.Dismiss {
		return false
	}
	items, only := parseWorkResolution(ix, r)
	return len(items) > 0 && !workDefers(only) && !(len(only) == 1 && only[answerWait])
}

func workDefers(only map[string]bool) bool {
	return len(only) == 1 && (only[answerSkip] || only[answerNotNow] || only[answerStop] || only[answerHold])
}

// openCard puts w's questions on a card for c (the next snapshot carries it). Returns the card's id.
func (s *Service) openCard(machine string, c proto.Session, w proto.WorkState) string {
	ix := workCard(machine, c, w, workCardPrefix+randomHex(6))
	s.work.mu.Lock()
	s.work.init()
	s.work.cards[ix.ID] = ix
	s.work.mu.Unlock()
	s.workEvent(machine, c.SessionID, "asked", map[string]any{"line": w.Line, "questions": len(w.Questions)})
	return ix.ID
}

// workCardPrefix starts the id of every card the manager opens.
const workCardPrefix = "work_"

// errGone is an answer to a card or question that is not there any more (answered, withdrawn, expired): final, the
// hub does not keep it to try again.
func errGone(id string) error {
	return &rpc.Error{Code: CodeGone, Message: "no card or question " + id + " any more"}
}

// workAnswer is manager.action for one of the cards (false: id is none of them). What the agent is to hear goes to it;
// the answers the manager acts on itself ("Not now", "Wait a bit"…) do not. The work is read back first: an answer the hub kept
// while the manager was away comes right after it is back. When the agent cannot be sent the answer (its machine just
// went away) the original card stays available; when its computer no longer has the session, the work card goes
// (sessionNotFound). A repeated callback while an answer is being sent is answered OK
// and delivered once: the send can take until its timeout, and the entry still names the card until it comes back.
func (s *Service) workAnswer(ctx context.Context, id string, r proto.Resolution) (bool, error) {
	return s.workAnswerCommit(ctx, id, r, nil)
}

// workAnswerCommit keeps an app answer in its authenticated request until delivery
// and its durable outcome are confirmed. Legacy Action callers carry no owner proof.
func (s *Service) workAnswerCommit(ctx context.Context, id string, r proto.Resolution, commit func() error) (bool, error) {
	if !strings.HasPrefix(id, workCardPrefix) {
		return false, nil
	}
	if r.Cancel && !r.IsQuestionCancel() {
		return true, errInvalidQuestionCancel
	}
	if r.SelectedSender != "" {
		return true, errInvalidSenderSelection
	}
	if !s.loadWork(ctx) {
		return true, errors.New("the agents' work could not be read yet") // not final: the hub tries again
	}
	s.work.mu.Lock()
	s.work.init()
	if s.work.answering[id] { // this callback's answer is already on its way to the agent
		s.work.mu.Unlock()
		return true, nil
	}
	ix, ok := s.work.cards[id]
	// Keep the card in snapshots while delivery is in flight. With synchronous
	// owner delivery, withdrawing it would cancel its still-pending answer waiter.
	if !ok { // read back but not up again yet (its machine was away): its turn's work still has it
		for _, e := range s.work.entries {
			if e.InteractionID == id {
				ix, ok = workCard(e.MachineID, proto.Session{SessionID: e.SessionID}, e.Work, id), true
				break
			}
		}
	}
	if ok { // claimed until the answer is delivered, so a repeated callback cannot send it again
		s.work.answering[id] = true
	}
	s.work.mu.Unlock()
	if !ok {
		return true, errGone(id)
	}
	defer func() {
		s.work.mu.Lock()
		delete(s.work.answering, id)
		s.work.mu.Unlock()
	}()
	key := [2]string{ix.MachineID, ix.SessionID}
	turn := ix.ExpiresAt.Add(-workCardTTL)
	after := time.Since(turn).Seconds()
	// done takes the card off its turn's work as the work is now (the agent may have gone on meanwhile), with change.
	done := func(change func(e *db.SessionWork)) {
		s.work.mu.Lock()
		delete(s.work.cards, ix.ID) // a tick may have put it back while the answer was on its way to the agent
		s.work.mu.Unlock()
		e, ok := s.workEntry(key)
		if ok && e.InteractionID == ix.ID {
			e.InteractionID, e.Work.InteractionID = "", ""
			if change != nil {
				change(&e)
			}
			s.putWork(ctx, e)
			return
		}
		s.publishSoon() // the card goes from the snapshot all the same
	}
	if r.Cancel || r.Dismiss {
		if err := s.deferWorkCard(ctx, ix, ""); err != nil {
			return true, err
		}
		s.workEvent(ix.MachineID, ix.SessionID, "answered", map[string]any{"after": after, "dismissed": true})
		return true, nil
	}
	items, only := parseWorkResolution(ix, r)
	s.workEvent(ix.MachineID, ix.SessionID, "answered", map[string]any{"after": after, "answers": len(items)})
	render := func() string {
		if r.AnsweredBy == proto.AnsweredByAssistant {
			return renderDelegatedAnswer(items, r.Reason, answerLanguage(s.hello(ctx).Locale))
		}
		return renderAnswer(items, answerLanguage(s.hello(ctx).Locale))
	}
	if !only[answerGo] {
		s.work.mu.Lock()
		delete(s.work.approved, key) // any other answer ("Don't do it yet", "Not now"…) takes an earlier yes back
		s.work.mu.Unlock()
	}
	var text string
	var sent func(e *db.SessionWork)
	_, modelCode, modelBroken := s.brokenModelSession(ix.MachineID, ix.SessionID)
	allowBrokenContinue := modelCode == proto.TurnErrorModelRoute && workResolutionIsContinue(ix, r)
	switch {
	case len(items) == 0:
		done(nil)
		return true, nil
	case workDefers(only):
		line := workT(s.lang(ctx), "you_skipped")
		if err := s.deferWorkCard(ctx, ix, line); err != nil {
			return true, err
		}
		return true, nil
	case len(only) == 1 && only[answerWait]:
		l := s.lang(ctx)
		done(func(e *db.SessionWork) {
			at := time.Now().Add(turnrecovery.WakeAfter(e.Work.Every, 0)).UTC()
			e.Wakes, e.WakeAt = 0, &at
			e.Work.On, e.Work.WakeAt, e.Work.Attempts, e.Work.Questions = proto.WaitExternal, at, 0, nil
			e.Work.Line = clip(oneLine(workT(l, "waiting_on", i18n.Args{"wait": e.Work.Wait})), 60)
		})
		return true, nil
	case isWorkContinueOnly(items, only) && (!modelBroken || allowBrokenContinue):
		text, sent = continueText, func(e *db.SessionWork) { e.Retries = 0 }
	default:
		if modelBroken {
			if handedOff, _ := s.handoffBrokenModelAnswer(ctx, ix, joinWorkAnswerSummary(items)); !handedOff {
				s.work.mu.Lock()
				if e := s.work.entries[key]; e != nil && e.InteractionID == id {
					s.work.cards[id] = ix
				}
				s.work.mu.Unlock()
				return true, errModelRouteUnavailable
			}
			line := workT(s.lang(ctx), "you_skipped")
			if err := s.deferWorkCard(ctx, ix, line); err != nil {
				return true, err
			}
			s.logf("work %s/%s: routed custom answer on broken-model session to supervisor", ix.MachineID, short(ix.SessionID))
			return true, nil
		}
		if only[answerGo] {
			if e, ok := s.workEntry(key); ok {
				s.work.mu.Lock()
				s.work.approved[key] = approval{wait: e.Work.Wait, then: e.Work.Then}
				s.work.mu.Unlock()
			}
		}
		text = render()
	}
	if err := s.sendWorkAnswer(ctx, ix, r, text); err != nil {
		s.workAnswerFailed(ix, err)
		if sessionNotFound(err) {
			// Its computer has no such session any more (deleted there, or listed under another id since): put up again,
			// the card could never be answered. It goes, and the answer with it (#6709).
			s.logf("work %s/%s: the answer did not go, the session is no longer on its computer: the card goes: %v", ix.MachineID, short(ix.SessionID), err)
			s.workEvent(ix.MachineID, ix.SessionID, "answer_failed", map[string]any{"error": clip(err.Error(), 200), "gone": true})
			s.work.mu.Lock()
			delete(s.work.approved, key)
			s.work.mu.Unlock()
			done(nil)
			return true, err
		}
		s.logf("work %s/%s: the answer did not go, the card is up again: %v", ix.MachineID, short(ix.SessionID), err)
		s.workEvent(ix.MachineID, ix.SessionID, "answer_failed", map[string]any{"error": clip(err.Error(), 200)})
		s.work.mu.Lock()
		delete(s.work.approved, key) // the card is asked again: the yes goes with the answer that did not
		s.work.mu.Unlock()
		if e, ok := s.workEntry(key); ok && e.InteractionID == id {
			s.work.mu.Lock()
			s.work.cards[ix.ID] = ix
			s.work.mu.Unlock()
		}
		s.publishSoon()
		return true, err
	}
	if commit != nil {
		if err := commit(); err != nil {
			s.work.mu.Lock()
			if e := s.work.entries[key]; e != nil && e.InteractionID == id {
				s.work.cards[id] = ix
			}
			s.work.mu.Unlock()
			return true, err
		}
	}
	done(sent)
	return true, nil
}

// sendWorkAnswer gives every attempt of this answer the same message identity.
// Only the authenticated owner's card input can enter the owner's delivery path;
// delegated answers retain the ordinary manager provenance.
func (s *Service) sendWorkAnswer(ctx context.Context, ix proto.Interaction, r proto.Resolution, text string) error {
	s.work.mu.Lock()
	s.work.init()
	s.work.sent[[2]string{ix.MachineID, ix.SessionID}] = time.Now()
	s.work.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.workSendWait(ix.MachineID, ix.SessionID))
	defer cancel()
	params := map[string]any{"session_id": ix.SessionID, "text": text, "client_msg_id": fmt.Sprintf("work-answer:%s:%x", ix.ID, sha256.Sum256([]byte(text)))}
	if r.AnsweredBy == proto.AnsweredByAssistant {
		ctx = devicewire.WithoutOwnerAnswer(ctx)
	}
	if devicewire.IsOwnerAnswer(ctx) {
		// Go directly to Devices: manager-generated context must not be promoted
		// into the owner's own input alongside the answer they actually gave. The direct path still crosses the
		// Codex wake-recovery barrier before the write.
		if err := s.goalWakeBeforeSend(ctx, ix.MachineID, DeviceSessionSend, params); err != nil {
			return beforeNodeWrite(DeviceSessionSend, err)
		}
		return s.nodeCall(ctx, ix.MachineID, DeviceSessionSend, params, nil)
	}
	return s.call(ctx, ix.MachineID, DeviceSessionSend, params, nil)
}

type agentAnswerItem struct{ question, answer string }

// codeSessionNotFound is what a node, or the runtime it asks, answers for a session it does not have.
const codeSessionNotFound = "not_found"

// sessionNotFound: err says the session is not on its computer (not that the computer or its engine is away).
func sessionNotFound(err error) bool {
	var re *rpc.Error
	return errors.As(err, &re) && re.Code == codeSessionNotFound
}

// sendToSession sends text to sid as the manager (the next working is its doing, not the user's).
func (s *Service) sendToSession(ctx context.Context, machine, sid, text string) error {
	return s.sendWorkText(ctx, machine, sid, text, false, "")
}

// autoContinueSource distinguishes a hub-generated recovery message from the
// owner's manual Retry or Continue, including after transcript restoration.
func autoContinueSource() *proto.MessageSource {
	return &proto.MessageSource{Kind: proto.SourceAutoContinue}
}

func (s *Service) workSendWait(machine, sid string) time.Duration {
	if row, ok := s.nodeSession(machine, sid); ok {
		if row.CanRefreshTerminalLauncher() {
			return proto.LauncherRefreshSendWait
		}
		if row.Agent == "agy" {
			return 2 * time.Minute
		}
	}
	if strings.HasPrefix(sid, "agy-") {
		return 2 * time.Minute
	}
	return 30 * time.Second
}

// sendWorkText resolves a model only for a quota continuation; ordinary manager messages retain their send path.
func (s *Service) sendWorkText(ctx context.Context, machine, sid, text string, quotaContinuation bool, id string) error {
	s.work.mu.Lock()
	s.work.init()
	s.work.sent[[2]string{machine, sid}] = time.Now()
	s.work.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, s.workSendWait(machine, sid))
	defer cancel()
	method, params := agentdelivery.Request(DeviceSessionSend, DeviceSessionSendOnce, id, sid, text)
	if quotaContinuation {
		params["message_source"] = autoContinueSource()
		if err := s.protectedContinuationModel(ctx, machine, sid, params); err != nil {
			return err
		}
	}
	return s.call(ctx, machine, method, params, nil)
}

// sendModelRetry ties uncertain delivery retries to one message, rather than
// submitting another continuation after a lost acknowledgement.
// model, when given for a bare 400's second continue, overrides only this send and never mutates fixed conversations.
func (s *Service) sendModelRetry(ctx context.Context, e db.SessionWork, text, model string) error {
	s.work.mu.Lock()
	s.work.init()
	s.work.sent[[2]string{e.MachineID, e.SessionID}] = time.Now()
	s.work.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, s.workSendWait(e.MachineID, e.SessionID))
	defer cancel()
	id := agentdelivery.WakeID(e, "continued")
	params := map[string]any{"session_id": e.SessionID, "text": text, "client_msg_id": id, "message_source": autoContinueSource()}
	if err := s.protectedContinuationModel(ctx, e.MachineID, e.SessionID, params); err != nil {
		return err
	} else if model != "" && !s.protectedModelConversation(ctx, e.MachineID, e.SessionID) {
		params["model"] = model
	}
	return s.call(ctx, e.MachineID, DeviceSessionSendOnce, params, nil)
}

// protectedContinuationModel re-resolves owner-facing conversations on a continuation after a quota/service failure.
// Worker sends keep their existing execution. A pre-upgrade observed fallback is never a configured choice.
func (s *Service) protectedContinuationModel(ctx context.Context, machine, sid string, params map[string]any) error {
	if s.protectedModelConversation(ctx, machine, sid) {
		return s.sendModel(ctx, machine, sid, params, s.lang(ctx))
	}
	return nil
}

func (s *Service) protectedModelConversation(ctx context.Context, machine, sid string) bool {
	cfg := s.settings(ctx)
	return cfg.Main != "" && cfg.Main == sid && cfg.mainRouteMachine() == machine || s.supervisionRoleOf(ctx, sid).IsLeader() || s.isBackground(ctx, sid)
}

// protectedQuotaWait admits only mechanical quota waits to assistant work tracking. Other assistant failures never
// enter the worker's semantic triage or automatic actions. A runtime's own continuation must remain undisturbed.
func (s *Service) protectedQuotaWait(ctx context.Context, machine string, c proto.Session) bool {
	if !c.Assistant || c.TurnErrorKind != proto.TurnErrorUsageLimit || !s.protectedModelConversation(ctx, machine, c.SessionID) {
		return false
	}
	_, reset := usageLimitReset(c)
	return reset || c.TurnErrorResumes
}
