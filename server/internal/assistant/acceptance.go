package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/acceptexpiry"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// Acceptance cards, links and Pass decisions let the owner verify a deployed task; unanswered asks persist for the next morning.

const (
	acceptanceKey       = "assistant.acceptance"
	outsideDecisionsKey = "assistant.outside_decisions"
)

type acceptAsk struct {
	// prepared is the complete conclusion behind an in-flight claim. Saves keep it instead of the empty claim,
	// while this process still excludes the claim from retries and duplicate initial posts.
	prepared  *acceptAsk
	MessageID string   `json:"message_id"`         // the first card ("" while none went out, see NoCard)
	Messages  []string `json:"messages,omitempty"` // every card asking it (the first and the reminders)
	// Earlier are the cards of the task's rounds before this one (#4853): dead, so a press or a reply on one is answered
	// "already handled" and never accepts this round or reaches the chat.
	Earlier    []string     `json:"earlier,omitempty"`
	MachineID  string       `json:"machine_id"`
	SessionID  string       `json:"session_id"`
	Changed    string       `json:"changed"`
	Link       string       `json:"link,omitempty"`
	Links      []visualLink `json:"links,omitempty"`
	How        string       `json:"how"`
	AskedAt    time.Time    `json:"asked_at"`
	RemindedAt time.Time    `json:"reminded_at,omitzero"`
	AcceptedAt time.Time    `json:"accepted_at,omitzero"`
	// BySupervisor: passed by the task's supervisor, whose task_review accepted it having checked the evidence, not by
	// the owner (supervisorVerified, #3240).
	BySupervisor bool `json:"by_supervisor,omitempty"`
	// NoCard: no card is due (the bot is off or not paired, or task reports are off, when the ask was made or when its
	// card was tried again), or its card could not be posted within acceptPostWindow, so MessageID stays empty for good;
	// the owner is asked by the briefing, the board and the web app instead. An empty MessageID without it (and with
	// AskedAt) is a card that did not go out yet: retryAcceptance posts it, also once its supervisor passed it
	// (acceptCardDue).
	NoCard bool `json:"no_card,omitempty"`
	// Conclusion: the ask is a supervised task's conclusion (#1226, conclusion.go), told once its review gives a result: its
	// card says the verdict, one sentence of why and one link instead of the three lines. Outcome is the verdict
	// (outcomeDone, outcomeCannot, outcomeDecide; "" reads as done: a deployed task's ask says that on top of its three
	// lines), Reason the sentence, Recommend the option a decision recommends, which "OK" takes.
	Conclusion     bool   `json:"conclusion,omitempty"`
	Outcome        string `json:"outcome,omitempty"`
	Headline       string `json:"headline,omitempty"`
	Reason         string `json:"reason,omitempty"`
	EvidenceDetail string `json:"evidence_detail,omitempty"`
	Recommend      string `json:"recommend,omitempty"`
	// ResumeTerminal identifies the Agent whose resume was refused before this decision was raised.
	ResumeTerminal *SessionRef `json:"resume_terminal,omitempty"`
	// Deadline: a decision's deadline (#3127, decision_deadline.go); zero: none. Past it unanswered, a Reversible one
	// takes Recommend by default (ByDefault), one that is not is reminded once and keeps waiting; DueAt is when the
	// deadline was handled either way.
	Deadline   time.Time `json:"deadline,omitzero"`
	Reversible bool      `json:"reversible,omitempty"`
	DueAt      time.Time `json:"due_at,omitzero"`
	ByDefault  bool      `json:"by_default,omitempty"`
	// AgentReply pauses the default while the supervisor checks an owner message in the task's Agent chat.
	// A handled reply takes the ask out of the owner's queue and leaves verification to the supervisor.
	AgentReply *decisionAgentReply `json:"agent_reply,omitempty"`
	// ByAssistant: a deployed task the supervising assistant accepted itself, not a big feature (ownerVerifies, #3205).
	ByAssistant bool `json:"by_assistant,omitempty"`
	// A decision's own (#3804, decision.go). WhyOwner: why only the owner can decide; Options: what they choose from, the
	// recommended first, each with what it leads to; CostOfWaiting: what waiting costs. From and Stands are the hub's:
	// where the task came from and where it stood when the decision was asked. RecheckAt: when it went back to its
	// supervisor for having waited long; RaisedAt: when one never taken by default was last raised to the owner again;
	// Response: the fixed answer the owner gave instead of an option (ownerResponses).
	WhyOwner          string                 `json:"why_owner,omitempty"`
	Options           []DecisionOption       `json:"options,omitempty"`
	OptionLeadsFull   []string               `json:"option_leads_full,omitempty"`
	OptionFollowUps   []*compositeBotMessage `json:"option_follow_ups,omitempty"`
	VisualEvidence    *visualEvidence        `json:"visual_evidence,omitempty"`
	CostOfWaiting     string                 `json:"cost_of_waiting,omitempty"`
	CostOfWaitingFull string                 `json:"cost_of_waiting_full,omitempty"`
	From              *askFrom               `json:"from,omitempty"`
	Stands            string                 `json:"stands,omitempty"`
	RecheckAt         time.Time              `json:"recheck_at,omitzero"`
	RaisedAt          time.Time              `json:"raised_at,omitzero"`
	Response          string                 `json:"response,omitempty"`
	// Chosen: the option the owner chose when it was not the recommended one, or their own words (answerDecisionText).
	// A recurring check's decision answered where its Agent works keeps even the recommended one (decisionTold): its
	// card then does not say the Agent was not told.
	Chosen string `json:"chosen,omitempty"`
	// TextDelivery records Agent delivery or recording for supervisor follow-up, saved with the answered round. Empty: an older
	// record or another answer path; the text matching an option label is not evidence of its recipient.
	TextDelivery decisionTextDelivery `json:"text_delivery,omitempty"`
	// OptionTaken distinguishes an explicit option from older Chosen text that may only spell the same label.
	OptionTaken bool `json:"option_taken,omitempty"`
	// Answer is the durable delivery receipt for a round recorded after this change. Its presence makes retries of
	// the same round idempotent; nil on older answered rounds.
	Answer *decisionAnswerReceipt `json:"answer_receipt,omitempty"`
	// Check: the recurring schedule whose progress check raised this decision (schedule_todo.go, #11587). The option
	// the owner takes is about the supervisor's approach, so it goes to the task's supervisor, not its Agent
	// (checkDecided).
	Check string `json:"check,omitempty"`
	// ForBriefing: a decision that can wait (#4930, decision_wait.go), raised without a push and without a card, while
	// it waits for a briefing to bring it to the owner; cleared once one did, or once it was pushed after all, at
	// PushedAt: its card is due from then (retryAcceptance).
	ForBriefing bool      `json:"for_briefing,omitempty"`
	PushedAt    time.Time `json:"pushed_at,omitzero"`
	// RaisedBy: while a decision is held for a briefing, the conversation that raised it when the main conversation is
	// to hear of it once it is pushed after all: the task's leader conversation, or the background supervisor, whose
	// tasks' ledgers name the main conversation (heldEscalates, supervise_background.go).
	RaisedBy string `json:"raised_by,omitempty"`
	// MainToldAt: the main conversation was already told about this held decision because it blocked
	// the direction's only active work (#33596), or by the no-briefing fallback. The later push-time
	// escalation skips an ask with this set, so each decision is told once. Zero on old ledgers.
	MainToldAt time.Time `json:"main_told_at,omitzero"`
	// OutsideID identifies a script or extension's decision. Its durable caller
	// record lives beside this book (outside_decisions.go), so replacing this
	// card cannot erase an answer the caller has not polled yet.
	OutsideID         string         `json:"outside_id,omitempty"`
	OutsideSource     string         `json:"outside_source,omitempty"`
	OutsideKind       string         `json:"outside_kind,omitempty"`
	OutsideBackground string         `json:"outside_background,omitempty"`
	OutsideAnswer     *outsideAnswer `json:"outside_answer,omitempty"`
	DefaultAllowed    bool           `json:"default_allowed,omitempty"`
	WithdrawnAt       time.Time      `json:"withdrawn_at,omitzero"`
	// Superseded marks a pending needs_user decision that supervision cleared via task_review (for example after new
	// external information resolved it), with SupersededReason explaining why in natural language (#13112).
	Superseded       bool   `json:"superseded,omitempty"`
	SupersededReason string `json:"superseded_reason,omitempty"`
}

// acceptPostWindow is how long after an ask its card that did not go out (the bot's status could not be read, the send
// failed or timed out) is tried again, once a tick of acceptLoop. Every try goes under the round's own key
// (acceptCardKey), and Feishu drops a repeated key only for about an hour: a try later than that could post a second
// card, so past the window the ask stays card-less (NoCard) instead. The window, not a count of tries, is what keeps
// that true when ticks come late (a restart in between); with ticks every 10 minutes it is at most six sends (the
// first and five retries).
const acceptPostWindow = 45 * time.Minute

// acceptCardKey is the key (feishu.post's uuid) the card of task id's round asked at goes out under: the same for every
// try of that round, so a try that did land though its answer was lost (a timeout) is not posted again by the next.
func acceptCardKey(id string, asked time.Time) string {
	sum := sha256.Sum256([]byte("accept\x00" + id + "\x00" + strconv.FormatInt(asked.UnixNano(), 10)))
	return "pv:" + hex.EncodeToString(sum[:16])
}

// acceptCardDue says a's card is still to be posted: asked (not a claim in flight), no card and none meant to be, and
// passed by nobody or only by the task's supervisor. The supervisor's pass (BySupervisor: a done or cannot conclusion it
// checked is passed as it is asked, before its card goes out; a "Please verify" it passed while its card waited)
// settles the work, not the telling: the card is how the owner hears of it, so it still goes out, saying the supervisor
// checked it (#9253). The owner's own pass, or a decision settled, leaves nothing to tell.
func acceptCardDue(a *acceptAsk) bool {
	return a != nil && !a.AskedAt.IsZero() && a.MessageID == "" && !a.NoCard && (a.AcceptedAt.IsZero() || a.BySupervisor) &&
		a.RecheckAt.IsZero()
}

type acceptBook struct {
	mu      sync.Mutex
	writing sync.Mutex // serializes outside raises and their caller refs
	loaded  bool
	asks    map[string]*acceptAsk       // by todo id
	outside map[string]*outsideDecision // by outside decision id
}

// loadAcceptLocked reads persisted asks once; failed reads stay unloaded so a later write cannot replace stored cards.
func (s *Service) loadAcceptLocked(ctx context.Context) bool {
	b := &s.accept
	if b.loaded {
		return true
	}
	asks := map[string]*acceptAsk{}
	outside := map[string]*outsideDecision{}
	if st := s.store(); st != nil {
		if _, err := st.Setting(ctx, acceptanceKey, &asks); err != nil {
			s.logf("acceptance: load: %v", err)
			return false
		}
		if _, err := st.Setting(ctx, outsideDecisionsKey, &outside); err != nil {
			s.logf("acceptance: load outside decisions: %v", err)
			return false
		}
		if asks == nil {
			asks = map[string]*acceptAsk{}
		}
		if outside == nil {
			outside = map[string]*outsideDecision{}
		}
	}
	for id, a := range asks {
		if a == nil || a.AskedAt.IsZero() {
			s.logf("acceptance: load: task %s: dropped a claim left in flight", id)
			delete(asks, id)
		}
	}
	b.asks, b.outside, b.loaded = asks, outside, true
	return true
}

// errAcceptStore reports an unavailable acceptance read/save; no acceptance is fabricated.
var errAcceptStore = errors.New("acceptance: the asks could not be read or saved")

// saveAcceptLocked writes the asks, once they were read (see loadAcceptLocked); a failed write is logged.
func (s *Service) saveAcceptLocked(ctx context.Context) {
	if err := s.saveAcceptErrLocked(ctx); err != nil {
		s.logf("acceptance: save: %v", err)
	}
}

// saveAcceptErrLocked is saveAcceptLocked returning the failed write instead of logging it.
func (s *Service) saveAcceptErrLocked(ctx context.Context) error {
	return s.saveOutsideLocked(ctx, "", false)
}

// saveOutsideLocked writes through the gate of task supervision's writes: none once stopped for good (stopTasks).
func (s *Service) saveOutsideLocked(ctx context.Context, decisionID string, create bool) error {
	return s.tasks.turns.judging.Write(ctx, func(ctx context.Context) error { return s.writeOutsideLocked(ctx, decisionID, create) })
}

func (s *Service) writeOutsideLocked(ctx context.Context, decisionID string, create bool) error {
	if !s.accept.loaded {
		return nil
	}
	asks := make(map[string]*acceptAsk, len(s.accept.asks))
	for id, a := range s.accept.asks {
		if a != nil && a.prepared != nil {
			prepared := *a.prepared
			prepared.Earlier = a.Earlier // an earlier round's in-flight retry may have added its card meanwhile
			asks[id] = &prepared
		} else {
			asks[id] = a
		}
	}
	var outsideCopy map[string]*outsideDecision
	if len(s.accept.outside) > 0 {
		outsideCopy = cloneOutsideDecisions(s.accept.outside)
		for id, rec := range outsideCopy {
			if a := asks[rec.AskTodoID]; a != nil && a.OutsideID == id && a.AskedAt.Equal(rec.Ask.AskedAt) {
				rec.Ask = copyAcceptAsk(a)
			}
		}
	}
	st := s.store()
	if rec := outsideCopy[decisionID]; rec != nil && rec.Action != nil {
		if err := s.commitOutsideAction(ctx, rec, create, asks, outsideCopy); err != nil {
			return err
		}
		s.accept.outside = outsideCopy
		return nil
	}
	if st == nil {
		if outsideCopy != nil {
			s.accept.outside = outsideCopy
		}
		return nil
	}
	if fenced, ok := st.(interface {
		PutAcceptanceSettings(context.Context, any, any) error
	}); ok {
		var outside any
		if outsideCopy != nil {
			outside = outsideCopy
		}
		if err := fenced.PutAcceptanceSettings(ctx, asks, outside); err != nil {
			return err
		}
		if outsideCopy != nil {
			s.accept.outside = outsideCopy
		}
		return nil
	}
	if outsideCopy == nil {
		return st.PutSetting(ctx, acceptanceKey, asks)
	}
	batch, ok := st.(interface {
		PutSettings(context.Context, map[string]any) error
	})
	if !ok {
		return errors.New("outside decisions need atomic settings storage")
	}
	if err := batch.PutSettings(ctx, map[string]any{acceptanceKey: asks, outsideDecisionsKey: outsideCopy}); err != nil {
		return err
	}
	s.accept.outside = outsideCopy
	return nil
}

var urlRe = lazyre.New(`https?://[^\s<>()\[\]"'，。；、）]+`)

// acceptEarlierMost is how many cards of earlier rounds a task's ask remembers.
const acceptEarlierMost = 20

// lastOf is list's last n.
func lastOf(list []string, n int) []string { return list[max(0, len(list)-n):] }

// acceptFor finds a card's todo and whether the card belongs to an earlier round.
func (s *Service) acceptFor(ids ...string) (todo string, earlier bool) {
	b := &s.accept
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.loadAcceptLocked(context.Background()) {
		return "", false
	}
	for todo, a := range b.asks {
		for _, id := range ids {
			if id != "" && slices.Contains(a.Messages, id) {
				return todo, false
			}
		}
	}
	for todo, a := range b.asks {
		for _, id := range ids {
			if id != "" && slices.Contains(a.Earlier, id) {
				return todo, true
			}
		}
	}
	return "", false
}

// acceptAskLocked returns a stored ask's immutable AskedAt, or errAcceptStore if the book is unreadable.
func (s *Service) acceptAskLocked(id string) (*acceptAsk, error) {
	b := &s.accept
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.loadAcceptLocked(context.Background()) { // after a restart nothing may have read them yet (a button of an old briefing)
		return nil, errAcceptStore
	}
	return b.asks[id], nil
}

// acceptAskEnded reports whether a's round ended; acceptAskEndedForPolicy also retires closed tasks' rounds past
// acceptexpiry.Window under autonomous orchestration. Auto-closed and review-accepted (#1226) tasks stay waiting
// otherwise; decisions end on close/non-needs_user; supervisor-passed asks end if acceptance fell (#9253).
func acceptAskEnded(a *acceptAsk, t Todo) bool { return acceptAskEndedForPolicy(a, t, "") }

func acceptAskEndedForPolicy(a *acceptAsk, t Todo, policy string) bool {
	if a.OutsideID != "" || t.DoneAt != nil && acceptexpiry.Retired(policy, a.AskedAt, *t.DoneAt, time.Now()) {
		return t.DoneAt != nil
	}
	if t.DoneAt != nil && len(a.Messages) == 0 && !decideAsk(a) && acceptexpiry.CardlessReview(a.NoCard, t.DoneBy == db.DoneByReview, a.MessageID, a.AskedAt, *t.DoneAt, time.Now()) {
		return true
	}
	if a.BySupervisor && t.Supervision.state(t) != reviewAccepted {
		return true
	}
	if a.Conclusion {
		return a.Outcome == outcomeDecide && (t.DoneAt != nil || t.Supervision.state(t) != reviewNeedsUser)
	}
	return t.DoneAt != nil && t.DoneBy != db.DoneByAuto && !(t.DoneBy == db.DoneByReview && t.Supervision.state(t) == reviewAccepted)
}

// decisionOpen says a is a decision still waiting for the owner on task t as the caller read it: asked, not answered,
// not from before the to-do's latest reopen. t may be a moment old (its review state is not asked: the decision's
// review is what made it needs_user).
func decisionOpen(a *acceptAsk, t Todo) bool {
	return decideAsk(a) && !a.AskedAt.IsZero() && a.AcceptedAt.IsZero() && t.DoneAt == nil && !acceptAskStale(a, t)
}

// acceptAskStale says an ask belongs to an earlier round: the todo was reopened (PATCH done:false, change feedback
// on its card, or a failed start's retry) after the ask, so the old card is dead and the next deploy asks fresh.
// A legacy owner-priority park also superseded its old decision: moving that park to needs_user cannot revive the
// old card. A fresh needs_user review replaces that marker. Non-decision verification asks are unaffected.
// A ReopenedAt the auto-judge's second close leaves is harmless (the new ask is younger); zero AskedAt is a claim.
func acceptAskStale(a *acceptAsk, t Todo) bool {
	// A saved rework review supersedes verification even if its work-round write failed.
	if !a.AskedAt.IsZero() && !decideAsk(a) && !a.Conclusion {
		if r := triageLatestReview(t.Supervision); r != nil && (r.Verdict != reviewAccepted || r.Cannot) && r.At.After(a.AskedAt) {
			return true
		}
	}
	return !a.AskedAt.IsZero() && (t.ReopenedAt != nil && a.AskedAt.Before(*t.ReopenedAt) ||
		decideAsk(a) && t.Supervision.legacyOwnerPriorityReview() != nil)
}

func (s *Service) commitOutsideAction(ctx context.Context, rec *outsideDecision, create bool, asks map[string]*acceptAsk, outside map[string]*outsideDecision) error {
	store, ok := s.store().(outsideActionStore)
	if !ok {
		return errOutsideStore
	}
	action := rec.Action
	receipt := &action.Receipt
	final := !rec.Ask.AcceptedAt.IsZero()
	target := ""
	if final {
		receipt.FinishedAt = rec.Ask.AcceptedAt
		answer := rec.Ask.OutsideAnswer
		switch {
		case !rec.Ask.WithdrawnAt.IsZero():
			receipt.Status = "revoked"
		case answer != nil && answer.AnsweredBy == assistantwire.OutsideAnswerOwner && answer.OptionID == "approve" && answer.Response == "" && answer.Text == "":
			target = action.Target
		default:
			receipt.Status = "declined"
		}
	}
	row, err := store.SaveOutsideAction(ctx, db.OutsideActionWrite{
		ID: rec.ID, Caller: rec.Caller, Key: rec.Ref, Create: create, Target: target, Priority: action.Priority, Receipt: receipt,
	}, asks, outside)
	if err != nil {
		return err
	}
	if row != nil {
		s.setTodoRow(row.ID, *row, func(current *Todo) bool { return current.UpdatedAt.UnixMicro() <= row.UpdatedAt.UnixMicro() })
	}
	return nil
}
