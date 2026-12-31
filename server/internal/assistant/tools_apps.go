package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/cardreceipt"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/assistant/kbtools"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicecontrol"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

// The tools on what the hub keeps: its interaction queue (interaction_answer) and its inbox (inbox_draft), apps that
// take and return data (app.call interactions / inbox). The arguments, the rules and what the model reads are here.
// The tools on the knowledge base (kb_*) are internal/assistant/kbtools's; the root's side of them is here too: toolKB,
// their Host adapter and kb_list's rank of an entry.

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// ---- kb_* (internal/assistant/kbtools) ----

// toolKB runs kb tool name (kb_search, kb_list, kb_get or kb_update) with args (internal/assistant/kbtools); tools.go
// and fleet_events.go call it. The tools hold no state, so each call makes them on the Service, a Service a test builds
// as a literal too.
func (s *Service) toolKB(ctx context.Context, name string, args json.RawMessage) (string, error) {
	return kbtools.NewWithSync(kbToolsHost{s}, s.ext, kbtools.WithSessionPlaces(s.memorySessionPlaces), kbtools.WithCallerAuthority(kbToolsHost{s}), kbtools.WithTodoStoreIf(s.memoryApplicabilityOn(ctx), s.store())).Tool(ctx, name, args)
}

// kbToolsHost is the kb tools' Host: the Service it forwards to, held in a field (platform_host.go says why). It
// answers the two platform.Base methods the Host names itself rather than embedding the whole base.
type kbToolsHost struct{ s *Service }

var _ kbtools.Host = kbToolsHost{}

func (h kbToolsHost) Lang(ctx context.Context) i18n.Lang          { return h.s.lang(ctx) }
func (h kbToolsHost) Location(ctx context.Context) *time.Location { return h.s.location(ctx) }

func (h kbToolsHost) Knowledge(ctx context.Context) (*kb.Engine, error) {
	return h.s.knowledge.Get(ctx)
}

func (h kbToolsHost) OutwardReader(ctx context.Context) bool { return isOutwardReader(ctx) }

// CheckWrite runs kb.WriteCheckOf on the words a knowledge-base write args carry.
func (h kbToolsHost) CheckWrite(ctx context.Context, args json.RawMessage) error {
	if check := kb.WriteCheckOf(ctx); check != nil {
		if text := kbtools.UpdateWriteText(args); text != "" {
			return check(text)
		}
	}
	return nil
}

// RetireCallerFacts gathers the caller's role and bound project for the kbtools retire policy (#33599). The decision
// itself lives in the kbtools component; this is the root's thin fact adapter over its supervision primitives.
func (h kbToolsHost) RetireCallerFacts(ctx context.Context) (kbtools.CallerFacts, error) {
	caller, ok := ctx.Value(toolCallerKey{}).(toolCaller)
	if !ok || caller.conversation == "" {
		return kbtools.CallerFacts{}, nil
	}
	isMain := h.s.isMain(ctx, caller.conversation)
	var isLeader bool
	var bound string
	if h.s.supervisionRoleOf(ctx, caller.conversation).IsLeader() {
		isLeader = true
		bound, _ = h.s.leaderBoundProject(ctx, caller.conversation)
	}
	return kbtools.NewCallerFacts(caller.conversation, isMain, isLeader, bound), nil
}

func (h kbToolsHost) MinutesActionLines(ctx context.Context, id string, m *kb.Minutes) string {
	return h.s.minutesActionLines(ctx, id, m)
}

func (h kbToolsHost) RecapActionLines(ctx context.Context, id string, rc *kb.DayRecap) string {
	return h.s.recapActionLines(ctx, id, rc)
}

func (h kbToolsHost) ListRank(importance string, relevance int) string {
	return kbListRank(importance, relevance)
}

// kbListRank is how kb_list shows an entry's importance and relevance (the Host's ListRank). It stays in this file
// with its Chinese label, which the i18n ratchet counts here (internal/i18n/hardcoded-baseline.json).
func kbListRank(importance string, relevance int) string {
	return fmt.Sprintf("[%s 相关%d]", orDash(importance), relevance)
}

// ---- interaction_answer (prompts/mcp/agents) ----

// toolInteractionAnswer answers another agent's question for the user (docs/assistant/assistant.md). A permission or a
// plan is answered here only by the supervisor it was handed to (ask_route.go): it is the supervisor's call, kept as
// the assistant's (AnsweredBy), never the user's. For a permission or plan, denial executes nothing; only an
// affirmative answer that is the user's alone (userApproval) is refused for ask_escalate. A terminal dialog handed to
// it is answered by answerScreenCard. Any other permission, plan or terminal dialog is the user's to decide, and an
// assistant conversation (this one among them) is never answered by the assistant.
//
// Admission follows the durable route as well as the live routing classification, for permission cards only. A
// scheduled routine runs in its own Assistant conversation and its permission card is handed to the main conversation
// by a durable route (the non-owner route or the task ladder); the live activeInternalCard predicate can flip after
// routing when the latest turn gains owner input or its provenance changes. For such a route-backed unattended-routine
// permission card the call still enters the routed checks below, which re-apply the current unattended proof before an
// Allow and the owner-only refusal in answerApprovalCard; a denial always executes nothing. Screen and question cards
// are deliberately outside this disjunct: their answer branches apply no current unattended-input proof, so after an
// owner-current turn they stay on the activeInternalCard boundary and reach the assistant-conversation refusal below.
// Ordinary task agents without an unattended-routine binding keep the generic app path below, whose ladder authority is
// answerApprovalCard's routedTo check.
//
// A supervising conversation's own permission uses a separate route-backed disjunct. A schedule can be bound to one of
// them, so they stay out of the unattended-routine disjunct above: admitting them there would skip the unattended proof
// and let the reviewer Allow an owner's card (#18719). Their own durable route still names the reviewer after
// activeInternalCard flips false (the latest turn re-reads as owner-started). That call enters the routed checks. An
// Allow of an owner-started supervisor card is refused as the owner's; a denial executes nothing.
func (s *Service) toolInteractionAnswer(ctx context.Context, self string, args json.RawMessage) (string, error) {
	var a struct {
		Machine       string          `json:"machine"`
		SessionID     string          `json:"session_id"`
		InteractionID string          `json:"interaction_id"`
		Answers       json.RawMessage `json:"answers"`
		AnswerItems   json.RawMessage `json:"answer_items"`
		Allow         *bool           `json:"allow"`
		Reason        string          `json:"reason"`
	}
	_ = json.Unmarshal(args, &a)
	if err := cardpolicy.ValidateAnswerForms(a.Answers, a.AnswerItems); err != nil {
		return "", err
	}
	if ix, ok := s.pendingIx(strings.TrimSpace(a.InteractionID)); ok {
		if in, watch := parkWatchReviewInput(ix); watch {
			return s.answerParkWatchCard(ctx, self, ix, in, a.Machine, a.SessionID, a.Allow, a.Reason)
		}
		todo, routed := s.fleet.cards.AnswersFrom(ix.ID, self, s.isMain(ctx, self))

		// The durable route is the reviewer's authority. activeInternalCard is the routing-time classification and can
		// be false at answer time for a scheduled routine's own Assistant conversation even though the route still
		// names this conversation (a later owner turn, or a task-ladder route that did not run the unattended
		// predicate). Admit that route-backed routine *permission* card into the same routed checks; the proof gate and
		// answerApprovalCard re-apply every current decision rule. This disjunct is permission-only on purpose
		// (#19274): the current-unattended-input re-proof below exists only on the permission branch, so a routed
		// terminal screen or ordinary question whose turn the owner has since joined must not enter here — those cards
		// keep the activeInternalCard boundary and fall through to the assistant-conversation refusal. Cards of
		// ordinary task agents stay on the generic path below. Supervisor sources stay out of the routine disjunct:
		// their schedule bindings can match the same conversation predicate, and #18719 keeps an owner-started Allow
		// with the owner. A permission the durable route still names is admitted on its own, so a denial is not
		// reported as an assistant conversation the reviewer cannot answer.
		routeBackedRoutine := routed && ix.Kind == proto.IxPermission && s.internalCard(ix) &&
			!s.supervisorConversation(ctx, ix.SessionID) &&
			s.unattendedAssistantConversation(ctx, ix.MachineID, ix.SessionID)
		// The reviewer was handed this supervisor permission and the route still names them. activeInternalCard is
		// false once the latest turn re-reads as owner-started, the same contradiction #19274 fixed for unattended
		// routines. An Allow of that owner-started card is refused inside the permission branch.
		routeBackedSupervisor := routed && ix.Kind == proto.IxPermission && s.internalCard(ix) &&
			s.supervisorConversation(ctx, ix.SessionID)
		if s.activeInternalCard(ix) || routeBackedRoutine || routeBackedSupervisor {
			if !routed || self == ix.SessionID {
				return "", errors.New("this internal interaction was not handed to you")
			}
			if ix.MachineID != a.Machine || ix.SessionID != a.SessionID || !time.Now().Before(ix.ExpiresAt) {
				return "", errors.New("internal interaction source changed or expired")
			}
			if ix.Kind == proto.IxPermission {
				// Routing also admits an unavailable unattended turn so it can close unanswered. An affirmative
				// decision needs current proof again: the source may have accepted owner input or become unreadable
				// since routing. A designated reviewer's denial still executes nothing. A supervisor source is not
				// re-proved here: an owner-started Allow is refused just below.
				if a.Allow != nil && *a.Allow && s.inputCardSource(ix, false) == cardAgentPermission && !s.supervisorConversation(ctx, ix.SessionID) {
					if unattended, err := s.unattendedAssistantPermission(ctx, ix); err != nil || !unattended {
						return "", errors.New("cannot approve this interaction without its current unattended input")
					}
				}
				// The turn was not owner-started when this card was handed over. If it re-reads as the owner's now,
				// Allow stays theirs (#18719). Denial executes nothing and still closes the card the route named.
				if a.Allow != nil && *a.Allow && s.supervisorConversation(ctx, ix.SessionID) && s.ownerStartedSupervisorPermission(ctx, ix) {
					return "", errors.New("that interaction belongs to an assistant conversation; only the user answers it")
				}
				return s.answerApprovalCard(ctx, self, ix, a.Allow, a.Reason)
			}
			rawAnswers, err := cardpolicy.AnswerRaw(ix, a.Answers, a.AnswerItems)
			if err != nil {
				return "", err
			}
			if ix.Kind == proto.IxScreen {
				return s.answerScreenCard(ctx, self, ix, rawAnswers, a.Allow, a.Reason)
			}
			answers, err := interactionAnswers(ix, rawAnswers)
			if err != nil {
				return "", err
			}
			actor := cardreceipt.ActorAssistant
			if routed {
				actor = s.cardAnswerActor(ctx, ix, self)
			}
			resolution := proto.Resolution{Answers: answers, AnsweredBy: proto.AnsweredByAssistant, Reason: a.Reason}
			cardreceipt.StampAttribution(s.lang(ctx), cardreceipt.KindQuestion, actor, &resolution)
			sent, err := s.resolveAttributed(ctx, ix, resolution, false, true, s.handedTo(self))
			if err != nil {
				return "", err
			}

			s.askAnswered(ctx, todo, self, ix, answers, a.Reason)
			s.workEvent(ix.MachineID, ix.SessionID, "ask_supervisor_answered", map[string]any{"by": self, "card": ix.ID, "kind": ix.Kind})
			delivery := cardreceipt.Delivery(sent)
			return fmt.Sprintf("Answered as your supervising decision, not as the user's own; %s.", delivery), nil
		}
		// The owner is in this turn (#18627, #17771). The main conversation does not answer it for them.
		if s.inputCardSource(ix, false) == cardOwnerTurnQuestion {
			return "", errors.New("the owner is in this turn; only they answer this question")
		}
		// A routed approval is answered from its own pending occurrence where the Agent list cannot vouch for its source: a
		// native child, routed by its parent's dispatch and named only by its exact ID (no lookup by prefix), or a source
		// the list does not show (a desktop runtime's headless child) named by computer and session, unless it is private,
		// unattended or hidden; with hiding rules on, a card without a folder counts as hidden unless supervised. A
		// conversation this manager started is an assistant conversation whatever its folder (#20844): the user's.
		if routed && (ix.Kind == proto.IxPermission || ix.Kind == proto.IxPlan) &&
			!s.supervisorConversation(ctx, ix.SessionID) && !s.directoryHiddenSession(ix.MachineID, ix.SessionID) {
			byName := func(m string) (string, bool) { d, ok := s.machineByName(ctx, m); return d.ID, ok }
			nativeChild := func() bool { dispatch := s.cardDispatch(ctx, ix); return dispatch != "" && dispatch != ix.SessionID }
			row, listed := s.nodeSession(ix.MachineID, ix.SessionID)
			assistant := s.ixInAssistant(ctx, ix) || s.startedAssistantOn(ctx, ix.MachineID, ix.SessionID)
			unlisted := !listed && !ix.Private && !s.meetingHooks().JustMeNow(ix.MachineID, ix.SessionID) && !s.unattendedAssistantConversation(ctx, ix.MachineID, ix.SessionID) &&
				cardpolicy.NamesCardSource(ix, a.Machine, a.SessionID, s.canonical, byName) && !s.hiddenByDirectory(ix.MachineID, proto.Session{SessionID: ix.SessionID, Cwd: ix.Cwd}) &&
				!(ix.Cwd == "" && s.workspaceDirHidden(ctx, ix.MachineID) != nil && !s.directorySessionSupervised(ix.MachineID, ix.SessionID))
			if unlisted && assistant {
				return "", errors.New("that interaction belongs to an assistant conversation; only the user answers it")
			}
			if !assistant && (unlisted || a.SessionID == ix.SessionID && s.canonical(a.Machine) == s.canonical(ix.MachineID) && nativeChild()) {
				if !time.Now().Before(ix.ExpiresAt) {
					return "", fmt.Errorf("interaction %s expired", ix.ID)
				}
				out, err := s.answerApprovalCard(ctx, self, ix, a.Allow, a.Reason)
				if err == nil && listed {
					s.noteAgentSendInteractionAnswered(self, ix.MachineID, ix.SessionID, row, time.Now())
				}
				return out, err
			}
		}
	}
	am, c, err := s.findAgent(ctx, a.Machine, a.SessionID)
	if err != nil {
		return "", err
	}
	if c.Assistant || c.SessionID == self {
		// The card may already be gone because the user resolved it. Say so, with the result, instead of telling the
		// reviewer that only the user can answer it.
		if err := s.reviewerClosedCard(ctx, strings.TrimSpace(a.InteractionID)); err != nil {
			return "", err
		}
		return "", errors.New("that interaction belongs to an assistant conversation; only the user answers it")
	}
	id := strings.TrimSpace(a.InteractionID)
	var got struct {
		Interaction proto.Interaction `json:"interaction"`
		assistantwire.InteractionResolveReceipt
	}
	if err := s.appCall(ctx, AppInteractions, assistantwire.InteractionsGet, map[string]any{"interaction_id": id}, &got); err != nil {
		return "", err
	}
	if !got.OK {
		return "", interactionEnded(id, got.ToolStatus())
	}
	ix := got.Interaction
	approval := ix.Kind == proto.IxPermission || ix.Kind == proto.IxPlan
	if ix.Kind != proto.IxQuestion && ix.Kind != proto.IxScreen && !approval {
		return "", fmt.Errorf("interaction %s is a %s, only the user can answer it in the app", ix.ID, ix.Kind)
	}
	if ix.MachineID != am.ID || ix.SessionID != c.SessionID {
		return "", cardpolicy.OwnershipMismatchError(ix)
	}
	if time.Now().After(ix.ExpiresAt) {
		return "", fmt.Errorf("interaction %s expired", ix.ID)
	}
	if !approval && a.Allow != nil && !*a.Allow && s.chainDeclines(ctx, ix, self) { // M1: withdrawn by a rung, never answered
		if err := s.resolveRemembered(ix.ID, proto.Resolution{Cancel: true, AnsweredBy: proto.AnsweredByAssistant, Reason: clip(oneLine(a.Reason), 120)}, false); err != nil {
			return "", err
		}
		s.workEvent(ix.MachineID, ix.SessionID, "ask_owner_card_withdrawn", map[string]any{"by": self, "card": ix.ID, "kind": ix.Kind})
		return "Withdrawn: the agent's question is closed unanswered, recorded as yours, not the user's.", nil
	}
	if approval {
		out, err := s.answerApprovalCard(ctx, self, ix, a.Allow, a.Reason)
		if err == nil && self != "" {
			s.noteAgentSendInteractionAnswered(self, am.ID, c.SessionID, c, time.Now())
		}
		return out, err
	}
	rawAnswers, err := cardpolicy.AnswerRaw(ix, a.Answers, a.AnswerItems)
	if err != nil {
		return "", err
	}
	if ix.Kind == proto.IxScreen {
		out, err := s.answerScreenCard(ctx, self, ix, rawAnswers, a.Allow, a.Reason)
		if err == nil && self != "" {
			s.noteAgentSendInteractionAnswered(self, am.ID, c.SessionID, c, time.Now())
		}
		return out, err
	}
	answers, err := interactionAnswers(ix, rawAnswers)
	if err != nil {
		return "", err
	}
	// A card handed to this conversation before the user (ask_route.go): its answer is the task's decision.
	todo, routed := s.fleet.cards.AnswersFrom(ix.ID, self, s.isMain(ctx, self))
	var res struct {
		OK              bool   `json:"ok"`
		Status          string `json:"status"`
		AttributionSent bool   `json:"attribution_sent"`
	}
	if err := s.appCall(ctx, AppInteractions, assistantwire.InteractionsAnswer, map[string]any{"machine_id": ix.MachineID,
		"session_id": ix.SessionID, "interaction_id": ix.ID, "answers": answers, "reason": clip(oneLine(a.Reason), 120),
		"source_session": self}, &res); err != nil {
		return "", err
	}
	if !res.OK {
		return "", interactionEnded(ix.ID, res.Status)
	}
	if self != "" {
		s.noteAgentSendInteractionAnswered(self, am.ID, c.SessionID, c, time.Now())
	}
	if res.Status == proto.AnswerQueued {
		return "The answer is queued and will be delivered when the Agent can receive it.", nil
	}
	if routed {
		s.askAnswered(ctx, todo, self, ix, answers, a.Reason)
	}
	var b strings.Builder
	who := "an assistant conversation"
	if routed {
		who = "your supervising conversation"
	}
	delivery := cardreceipt.Delivery(res.AttributionSent)
	fmt.Fprintf(&b, "Answered by %s, not as the user's own answer; %s:\n", who, delivery)
	for _, q := range ix.Questions {
		fmt.Fprintf(&b, "- %s → %s\n", q.Question, answers[q.Question])
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

// answerApprovalCard is interaction_answer on permission or plan card ix: only the conversation supervising its task
// that it was handed to (or the main conversation) may allow or deny it. Denial executes nothing; only allowing one
// that is the user's alone (userApproval) is refused for ask_escalate.
func (s *Service) answerApprovalCard(ctx context.Context, self string, ix proto.Interaction, allow *bool, reason string) (string, error) {
	todo, routed := s.fleet.cards.AnswersFrom(ix.ID, self, s.isMain(ctx, self))
	if routed && effectiveCardsToOwner(ctx, s) {
		if dispatch := s.cardDispatch(ctx, ix); dispatch != "" && dispatch != ix.SessionID {
			routed = false
		}
	}
	handed := s.handedTo(self)
	if allow != nil && !*allow && s.chainDeclines(ctx, ix, self) {
		routed, handed = true, cardbook.Handed{} // M1: any rung of its chain may deny the owner's own card, wherever it waits; only the owner allows it
	}
	if !routed {
		return "", fmt.Errorf("interaction %s is a %s (approval) that was not handed to you as its task's supervisor: only the user can answer it in the app", ix.ID, ix.Kind)
	}
	if allow == nil {
		return "", errors.New("allow is required for a permission or plan card: true allows the tool (approves the plan), false denies it")
	}
	if *allow {
		// A watch command is checked by what it runs: the task's own words on its card (a reply it waits for) are not an
		// action the command takes.
		checked := ix
		if _, ok := parkWatchReviewInput(ix); ok {
			checked.Summary = ""
		}
		why := devicecontrol.OwnerRefusalRequired(checked, userApproval(checked))
		if why == "" && s.ownersOwnCard(ctx, checked) {
			why = "is the owner's own decision"
		}
		// An owner proposal is never allowed by a conversation, an outbound confirmation included (M1).
		if why != "" && !(s.internalCard(ix) && s.inputCardSource(ix, false) == cardConfirmOutbound && !ix.OwnerProposal) {
			if todo == "" {
				return "", fmt.Errorf("interaction %s %s: only the user decides it; hand it to them with ask_escalate (interaction_id %s), with your recommendation", ix.ID, why, ix.ID)
			}
			return "", fmt.Errorf("interaction %s %s: only the user decides it; hand it to them with ask_escalate (todo_id %s), with your recommendation", ix.ID, why, todo)
		}
	}
	reason = clip(oneLine(reason), 120)
	attributionSent, err := s.answeredApproval(ctx, todo, self, ix, *allow, handed, reason)
	if err != nil {
		if errors.Is(err, cardanswer.ErrNotPending) {
			return "", interactionEnded(ix.ID, s.endedStatus(ctx, ix.ID, err))
		}
		return "", err
	}
	return cardreceipt.ApprovalResultForMode(ix.Kind == proto.IxPlan, *allow, attributionSent, s.planApprovalMode(ix), todo), nil
}

// answerScreenCard is interaction_answer on terminal dialog ix (a screen card): only the conversation supervising its
// task that it was handed to (or the main conversation) may pick its option, as it allows a permission
// (answerApprovalCard), and not one that is the user's (ownercard.Screen). The option is named as a question's is (answers:
// the dialog's question → an option's label, or its number), or with allow for a yes/no dialog (its first option
// starting "Yes", or "No").
func (s *Service) answerScreenCard(ctx context.Context, self string, ix proto.Interaction, answers json.RawMessage, allow *bool, reason string) (string, error) {
	if held, ok := s.pendingIx(ix.ID); ok && held.Dialog != nil {
		ix.Dialog = held.Dialog // the dialog as the card read it, its revision the node checks before any key
	}
	todo, routed := s.fleet.cards.AnswersFrom(ix.ID, self, s.isMain(ctx, self))
	if !routed || !supervisedScreen(ix) {
		return "", fmt.Errorf("interaction %s is a screen (a terminal dialog) that was not handed to you as its task's supervisor: only the user can answer it in the app", ix.ID)
	}
	if why := s.userScreenFor(ctx, ix); why != "" {
		return "", fmt.Errorf("interaction %s %s: only the user decides it; hand it to them with ask_escalate (todo_id %s), with your recommendation", ix.ID, why, todo)
	}
	picked, err := screenPick(ix, answers, allow)
	if err != nil {
		return "", err
	}
	reason = clip(oneLine(reason), 120)
	if err := s.answeredScreen(ctx, todo, self, ix, picked, reason); err != nil {
		if errors.Is(err, cardanswer.ErrNotPending) {
			return "", interactionEnded(ix.ID, s.endedStatus(ctx, ix.ID, err))
		}
		return "", err
	}
	return fmt.Sprintf("Picked %q in the agent's terminal, as its supervisor: kept as task %s's decision (yours, not the user's).", picked.Label, todo), nil
}

// reviewerClosedCard tells a reviewer how a card ended when it is no longer pending.
// A user resolution names the user and the result. Any other recorded ending uses
// interactionEnded. nil when the history has no ending, so a still-pending card keeps
// the assistant-conversation refusal.
func (s *Service) reviewerClosedCard(ctx context.Context, id string) error {
	status, res, ended := s.outcome(id)
	if !ended {
		return nil
	}
	if status == "resolved" && res.AnsweredBy == "" && !res.Dismiss && !res.Cancel {
		return fmt.Errorf("interaction %s was already handled by the user: %s", id, cardpolicy.UserHandledResult(res))
	}
	return interactionEnded(id, s.interactionOutcome(ctx, id))
}

var (
	interactionAnswers = cardpolicy.Answers
	interactionEnded   = cardpolicy.InteractionEnded
	checkOptions       = cardpolicy.CheckOptions
	optionLabels       = cardpolicy.OptionLabels
	screenPick         = cardpolicy.ScreenPick
)

// ---- inbox_draft (prompts/mcp/inbox) ----

// toolInboxDraft gives the inbox the draft of the AI twin working in conversation self (docs/assistant/inbox.md, inboxDraft):
// it waits on the item for the user to send.
func (s *Service) toolInboxDraft(ctx context.Context, self string, args json.RawMessage) (string, error) {
	var a struct {
		Text, Note     string
		Changes        []DocChange
		ProcessingTurn string `json:"processing_turn"`
	}
	if err := json.Unmarshal(args, &a); err != nil || strings.TrimSpace(a.Text) == "" {
		return "", errors.New("text is required")
	}
	// The user sends it with one tap: a blank left to fill in (a bracketed "by what time") would go out as it is.
	if p := outboundtext.DraftPlaceholder(a.Text); p != "" {
		return "", fmt.Errorf("the draft leaves %s to fill in, and it goes out as it is: leave out what you could not find (say so in note) and submit again", p)
	}
	itemID, refused, err := s.inboxDraft(ctx, self, strings.TrimSpace(a.Text), clip(strings.TrimSpace(a.Note), 600), a.Changes, a.ProcessingTurn)
	if err != nil { // not kept: the event is back where the turn found it, so the draft can be handed in again
		return "", err
	}
	if itemID == "" {
		return "", errors.New("this conversation was not started for an inbox item")
	}
	// Only moves the item offers (a row it lists, one of the column's values).
	if refused != nil {
		return "", fmt.Errorf("change %+v is not one the item lists (ref, field and one of its values)", *refused)
	}
	return "The draft is in the user's inbox; they will send it. You're done.", nil
}
